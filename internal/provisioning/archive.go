package provisioning

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/text/cases"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/supervisor/proctree"
)

const (
	zipModeMask = 0o170000
	zipModeReg  = 0o100000
	zipModeDir  = 0o040000
)

var (
	winReservedDeviceRE     = regexp.MustCompile(`(?i)^(?:CON|PRN|AUX|NUL|COM[1-9\x{00b9}\x{00b2}\x{00b3}]|LPT[1-9\x{00b9}\x{00b2}\x{00b3}])(?:\..*)?$`)
	ninferBinaryNames       = map[string]bool{"ninfer-kvmem-server": true, "ninfer-kvmem-server.exe": true, "ninfer-serve": true, "ninfer-serve.exe": true}
	engineReservedBasenames = map[string]bool{"engine-prepare.json": true, "runtime-receipt.json": true, ".inferyard-managed-engine.json": true}
)

func foldCase(s string) string                 { return cases.Fold().String(s) }
func isSymlinkOrNonRegular(i os.FileInfo) bool { return i.Mode()&os.ModeSymlink != 0 || !i.Mode().IsRegular() }
func isNonSymlinkDir(i os.FileInfo) bool       { return i != nil && i.Mode()&os.ModeSymlink == 0 && i.IsDir() }
func isRegularDir(p string) bool               { return !fileio.IsLinkedPath(p) && fileio.IsDir(p) }
func hasASCIIWindowsDrive(s string) bool {
	return len(s) >= 2 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':'
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := proctree.ContextErr(c.ctx); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func SafeArchiveMember(name string, directory bool) (string, error) {
	orig := name
	if directory {
		name = strings.TrimSuffix(name, "/")
	}
	bad := NewPrepError("unsafe_archive_entry", 2, nil)
	if name == "" || strings.HasPrefix(name, "/") || hasASCIIWindowsDrive(name) ||
		strings.ContainsFunc(orig, func(r rune) bool { return r < 32 || strings.ContainsRune("\\:\x00<>\"|?*", r) }) {
		return "", bad
	}
	for seg := range strings.SplitSeq(name, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") || winReservedDeviceRE.MatchString(seg) {
			return "", bad
		}
	}
	return name, nil
}

type pathCollisionSet struct{ dirs, files map[string]string }

func (t *pathCollisionSet) record(safeName string, isDir bool) error {
	bad := NewPrepError("unsafe_archive_entry", 2, nil)
	parts := strings.Split(safeName, "/")
	for i := 1; i < len(parts); i++ {
		p := strings.Join(parts[:i], "/")
		if k := foldCase(p); t.files[k] != "" || (t.dirs[k] != "" && t.dirs[k] != p) {
			return bad
		} else {
			t.dirs[k] = p
		}
	}
	k := foldCase(safeName)
	if isDir {
		if t.files[k] != "" || (t.dirs[k] != "" && t.dirs[k] != safeName) {
			return bad
		}
		t.dirs[k] = safeName
		return nil
	}
	if t.dirs[k] != "" || t.files[k] != "" {
		return bad
	}
	t.files[k] = safeName
	return nil
}

func zipEntries(zr *zip.Reader) (map[string]*zip.File, error) {
	entries, seen := make(map[string]*zip.File, len(zr.File)), pathCollisionSet{map[string]string{}, map[string]string{}}
	for _, f := range zr.File {
		isDir := strings.HasSuffix(f.Name, "/")
		name, err := SafeArchiveMember(f.Name, isDir)
		if err != nil {
			return nil, err
		}
		mode, want := (f.ExternalAttrs>>16)&zipModeMask, uint32(zipModeReg)
		if isDir {
			want = zipModeDir
		}
		if (mode != 0 && mode != want) || f.Flags&1 != 0 || seen.record(name, isDir) != nil {
			return nil, NewPrepError("unsafe_archive_entry", 2, nil)
		}
		if !isDir {
			entries[name] = f
		}
	}
	return entries, nil
}

func selectEngineBinary(relativePaths []string) (string, error) {
	wantExe := runtime.GOOS == "windows"
	var all, pref []string
	for _, rel := range relativePaths {
		if base := strings.ToLower(path.Base(rel)); platforms.EngineBinaryNames[base] {
			all = append(all, rel)
			if strings.HasSuffix(base, ".exe") == wantExe {
				pref = append(pref, rel)
			}
		}
	}
	if len(all) == 0 {
		return "", NewPrepError("engine_binary_missing", 2, nil)
	}
	if len(pref) > 0 {
		all = pref
	}
	sort.Strings(all)
	return all[0], nil
}

func normalizeTarName(rawName string, isDir bool) (string, bool, error) {
	name := rawName
	for strings.HasPrefix(name, "./") {
		name = name[2:]
	}
	if isDir && (name == "" || name == ".") {
		return "", true, nil
	}
	safe, err := SafeArchiveMember(name, isDir)
	return safe, false, err
}

func validateTarLink(memberPath, linkname string) error {
	if linkname == "" || strings.ContainsAny(linkname, "\x00\\") || strings.HasPrefix(linkname, "/") || hasASCIIWindowsDrive(linkname) {
		return NewPrepError("unsafe_archive_entry", 2, nil)
	}
	depth := 0
	if dir := path.Dir(memberPath); dir != "." && dir != "" {
		depth = strings.Count(dir, "/") + 1
	}
	for part := range strings.SplitSeq(linkname, "/") {
		if part == ".." {
			if depth == 0 {
				return NewPrepError("unsafe_archive_entry", 2, nil)
			}
			depth--
		} else if part != "" && part != "." {
			depth++
		}
	}
	return nil
}

func openTarGz(archivePath string) (*os.File, *gzip.Reader, *tar.Reader, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, nil, nil, NewPrepError("engine_unpack_failed", 2, nil)
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, nil, nil, NewPrepError("engine_unpack_failed", 2, nil)
	}
	return f, gz, tar.NewReader(gz), nil
}

type archiveExtractOpts struct {
	stripRoot  func([]string) string
	isReserved func(string) bool
	validate   func(map[string]bool) error
	forceExec  map[string]bool
	postStage  func(publishDir string) error
}

func stripSingleRootDir(names []string, requireAny ...string) string {
	if len(names) == 0 {
		return ""
	}
	root, set := "", make(map[string]bool, len(names))
	for _, n := range names {
		i := strings.IndexByte(n, '/')
		if i <= 0 || (root != "" && root != n[:i]) {
			return ""
		}
		root, set[n] = n[:i], true
	}
	if len(requireAny) == 0 {
		return root + "/"
	}
	for _, m := range requireAny {
		if set[root+"/"+m] {
			return root + "/"
		}
	}
	return ""
}

func mapArchiveErr(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if _, ok := errors.AsType[*PreparationError](err); ok {
		return err
	}
	return NewPrepError("engine_unpack_failed", 2, nil)
}

func extractArchive(ctx context.Context, archivePath, outDir, kind string, opts archiveExtractOpts) error {
	if err := proctree.ContextErr(ctx); err != nil {
		return err
	}
	finalOut, err := validateNewPath(outDir, nil)
	if err != nil {
		return err
	}
	stageRoot, err := os.MkdirTemp(filepath.Dir(finalOut), ".archive-stage-*")
	if err != nil {
		return diskErr(err)
	}
	defer os.RemoveAll(stageRoot)
	rawDir := filepath.Join(stageRoot, "raw")
	root, err := openRootDir(rawDir, true)
	if err != nil {
		return err
	}
	defer root.Close()
	publishDir := rawDir
	if kind == "zip" {
		err = extractZipInto(ctx, archivePath, root, rawDir, opts)
	} else {
		publishDir, err = extractTarInto(ctx, archivePath, root, rawDir, opts)
	}
	if err != nil {
		return err
	}
	if opts.postStage != nil {
		if err := opts.postStage(publishDir); err != nil {
			return err
		}
	}
	if err := proctree.ContextErr(ctx); err != nil {
		return err
	}
	_ = root.Close()
	return publishStagedDirectory(publishDir, finalOut)
}

func extractTarInto(ctx context.Context, archivePath string, root *os.Root, rawDir string, opts archiveExtractOpts) (string, error) {
	unsafeErr := NewPrepError("unsafe_archive_entry", 2, nil)
	f, gz, tr, err := openTarGz(archivePath)
	if err != nil {
		return "", err
	}
	defer func() { _ = gz.Close(); _ = f.Close() }()

	seen, rawFiles := pathCollisionSet{map[string]string{}, map[string]string{}}, map[string]bool{}
	var rawNonDirs []string
	var syms [][2]string
	for {
		if err := proctree.ContextErr(ctx); err != nil {
			return "", err
		}
		h, rErr := tr.Next()
		if errors.Is(rErr, io.EOF) {
			break
		}
		if rErr != nil {
			return "", NewPrepError("engine_unpack_failed", 2, nil)
		}
		if h.Typeflag == tar.TypeXGlobalHeader || h.Typeflag == tar.TypeXHeader {
			continue
		}
		isDir := h.Typeflag == tar.TypeDir
		n, skip, err := normalizeTarName(h.Name, isDir)
		if err != nil || skip {
			if err != nil {
				return "", err
			}
			continue
		}
		if err := seen.record(n, isDir); err != nil {
			return "", err
		}
		if !isDir {
			rawNonDirs = append(rawNonDirs, n)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(n, 0o755); err != nil {
				return "", mapArchiveErr(err)
			}
		case tar.TypeReg, tar.TypeRegA, tar.TypeLink:
			var src io.Reader = tr
			execBit := h.Mode&0o111 != 0 || opts.forceExec[strings.ToLower(path.Base(n))]
			var closeSrc func()
			if h.Typeflag == tar.TypeLink {
				ln, skip2, err := normalizeTarName(h.Linkname, false)
				if err != nil || skip2 || !rawFiles[ln] {
					return "", unsafeErr
				}
				sf, err := root.Open(ln)
				if err != nil {
					return "", mapArchiveErr(err)
				}
				si, _ := sf.Stat()
				src, execBit, closeSrc = sf, si != nil && si.Mode().Perm()&0o111 != 0, func() { _ = sf.Close() }
			}
			rawFiles[n] = true
			dst, wErr := rootWriteStream(root, rawDir, n, ctxReader{ctx, src})
			if closeSrc != nil {
				closeSrc()
			}
			if wErr != nil {
				return "", mapArchiveErr(wErr)
			}
			if !fileio.IsWindowsRuntime() && execBit {
				_ = os.Chmod(dst, 0o755)
			}
		case tar.TypeSymlink:
			syms = append(syms, [2]string{n, h.Linkname})
		default:
			return "", unsafeErr
		}
	}
	prefix := ""
	if opts.stripRoot != nil {
		prefix = opts.stripRoot(rawNonDirs)
	}
	rootSeg, files := strings.TrimSuffix(prefix, "/"), make(map[string]bool, len(rawFiles))
	for _, m := range []map[string]string{seen.dirs, seen.files} {
		for _, n := range m {
			if n == "" || (prefix != "" && n == rootSeg) {
				continue
			}
			s := strings.TrimPrefix(n, prefix)
			if opts.isReserved != nil && opts.isReserved(s) {
				return "", unsafeErr
			}
			if rawFiles[n] {
				files[s] = true
			}
		}
	}
	if opts.validate != nil {
		if err := opts.validate(files); err != nil {
			return "", err
		}
	}
	publishDir := rawDir
	if prefix != "" {
		if err := root.MkdirAll(rootSeg, 0o755); err != nil {
			return "", mapArchiveErr(err)
		}
		publishDir = filepath.Join(rawDir, filepath.FromSlash(rootSeg))
	}
	rootRes, err := evidence.ResolvePathStrict(publishDir)
	if err != nil {
		return "", unsafeErr
	}
	for _, sp := range syms {
		if sp[0] == "" || (prefix != "" && sp[0] == rootSeg) {
			continue
		}
		safe := strings.TrimPrefix(sp[0], prefix)
		if err := validateTarLink(safe, sp[1]); err != nil {
			return "", err
		}
		if p := path.Dir(sp[0]); p != "." && p != "" {
			if err := root.MkdirAll(p, 0o755); err != nil {
				return "", mapArchiveErr(err)
			}
		}
		if err := root.Symlink(sp[1], sp[0]); err != nil {
			return "", mapArchiveErr(err)
		}
		if res, err := evidence.ResolvePath(filepath.Join(publishDir, filepath.FromSlash(safe))); err != nil || !fileio.IsWithinRoot(res, rootRes) {
			return "", unsafeErr
		}
	}
	return publishDir, nil
}

func extractZipInto(ctx context.Context, archivePath string, root *os.Root, rawDir string, opts archiveExtractOpts) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return NewPrepError("engine_unpack_failed", 2, nil)
	}
	defer zr.Close()
	entries, err := zipEntries(&zr.Reader)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	prefix := ""
	if opts.stripRoot != nil {
		prefix = opts.stripRoot(keys)
	}
	mapped, fileSet, rels := make(map[string]*zip.File, len(entries)), make(map[string]bool, len(entries)), make([]string, 0, len(entries))
	for name, zf := range entries {
		rel := strings.TrimPrefix(name, prefix)
		if opts.isReserved != nil && opts.isReserved(rel) {
			return NewPrepError("unsafe_archive_entry", 2, nil)
		}
		mapped[rel], fileSet[rel], rels = zf, true, append(rels, rel)
	}
	if opts.validate != nil {
		if err := opts.validate(fileSet); err != nil {
			return err
		}
	}
	sort.Strings(rels)
	for _, rel := range rels {
		if err := proctree.ContextErr(ctx); err != nil {
			return err
		}
		zf := mapped[rel]
		rc, err := zf.Open()
		if err != nil {
			return NewPrepError("engine_unpack_failed", 2, nil)
		}
		dst, wErr := rootWriteStream(root, rawDir, rel, ctxReader{ctx, rc})
		_ = rc.Close()
		if wErr != nil {
			return wErr
		}
		if !fileio.IsWindowsRuntime() && (((zf.ExternalAttrs>>16)&0o111) != 0 || opts.forceExec[strings.ToLower(path.Base(rel))]) {
			_ = os.Chmod(dst, 0o755)
		}
	}
	return nil
}

func extractEngineArchive(ctx context.Context, archivePath, outDir, kind string) (string, error) {
	var engineRel string
	err := extractArchive(ctx, archivePath, outDir, kind, archiveExtractOpts{
		isReserved: func(s string) bool { return engineReservedBasenames[foldCase(path.Base(s))] },
		validate: func(files map[string]bool) error {
			list := make([]string, 0, len(files))
			for f := range files {
				list = append(list, f)
			}
			var err error
			engineRel, err = selectEngineBinary(list)
			return err
		},
	})
	return engineRel, err
}

func openRootDir(resolved string, create bool) (*os.Root, error) {
	if create {
		if err := os.Mkdir(resolved, 0o777); err != nil {
			return nil, mapOutputTreeErr(err)
		}
	}
	if info, err := os.Lstat(resolved); err != nil {
		return nil, mapOutputTreeErr(err)
	} else if !isNonSymlinkDir(info) {
		return nil, NewPrepError("output_exists", 2, nil)
	}
	root, err := os.OpenRoot(resolved)
	return root, mapOutputTreeErr(err)
}

func rootOpenNewFile(root *os.Root, rel string) (*os.File, error) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsAny(rel, "\\\x00") {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	if dir := path.Dir(rel); dir != "." && dir != "" {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return nil, mapOutputTreeErr(err)
		}
	}
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	return f, mapOutputTreeErr(err)
}

func rootWriteStream(root *os.Root, baseDir, rel string, r io.Reader) (string, error) {
	f, err := rootOpenNewFile(root, rel)
	if err != nil {
		return "", err
	}
	bp := ioSliceBufPool.Get().(*[]byte)
	_, err = io.CopyBuffer(f, r, *bp)
	ioSliceBufPool.Put(bp)
	return filepath.Join(baseDir, filepath.FromSlash(rel)), firstNonNilErr(err, f.Close())
}

func rootWriteJSON(root *os.Root, baseDir, rel string, value any) (string, error) {
	raw, err := marshalIndentedJSON(value)
	if err != nil {
		return "", err
	}
	return rootWriteStream(root, baseDir, rel, bytes.NewReader(raw))
}

func rootCopyVerified(root *os.Root, baseDir, rel string, r io.Reader, expectedBytes int64, expectedSHA string) (string, error) {
	f, err := rootOpenNewFile(root, rel)
	if err != nil {
		return "", err
	}
	h, bp := sha256.New(), ioSliceBufPool.Get().(*[]byte)
	n, err := io.CopyBuffer(io.MultiWriter(f, h), io.LimitReader(r, expectedBytes+1), *bp)
	ioSliceBufPool.Put(bp)
	if err = firstNonNilErr(err, f.Close()); err != nil {
		return "", err
	}
	if n != expectedBytes || hex.EncodeToString(h.Sum(nil)) != expectedSHA {
		return "", NewPrepError("runtime_asset_mismatch", 2, nil)
	}
	return filepath.Join(baseDir, filepath.FromSlash(rel)), nil
}

func SyncDirectory(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return firstNonNilErr(f.Sync(), f.Close())
}

func publishStagedDirectory(stagedDir, targetDir string) error {
	if err := SyncDirectory(stagedDir); err != nil {
		return diskErr(err)
	}
	if _, err := os.Lstat(targetDir); err == nil {
		return NewPrepError("output_exists", 2, nil)
	}
	if err := renamePathWithRetry(stagedDir, targetDir, true); err != nil {
		if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.EEXIST) || errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.ENOTDIR) {
			return NewPrepError("output_exists", 2, nil)
		}
		return diskErr(err)
	}
	if err := SyncDirectory(filepath.Dir(targetDir)); err != nil {
		return diskErr(err)
	}
	return nil
}

func PublishFile(dir, tempName, finalName string) error {
	if err := renamePathWithRetry(filepath.Join(dir, tempName), filepath.Join(dir, finalName), false); err != nil {
		return diskErr(err)
	}
	if err := SyncDirectory(dir); err != nil {
		return diskErr(err)
	}
	return nil
}

func cleanupParts(dir string, names ...string) {
	for _, n := range names {
		if n != "" {
			_ = os.Remove(filepath.Join(dir, n))
		}
	}
}

func mapOutputTreeErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return NewPrepError("output_exists", 2, nil)
	}
	return err
}

func mapPreflightOSErr(err error) *PreparationError {
	if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return NewPrepError("output_exists", 2, nil)
	}
	return NewPrepError("io_error", 4, FailureDetails("preflight", classifyOSError(err)))
}

func resolveTargetDir(raw string, mkdirParent bool) (string, string, error) {
	abs, err := evidence.AbsolutePreserveLinks(raw)
	if err != nil {
		return "", "", err
	}
	clean := filepath.Clean(abs)
	parent, base := filepath.Dir(clean), filepath.Base(clean)
	if parent == clean {
		res, err := evidence.ResolvePathStrict(clean)
		return clean, res, err
	}
	if mkdirParent {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return "", "", err
		}
	}
	resParent, err := evidence.ResolvePathStrict(parent)
	if err != nil {
		return "", "", err
	}
	if info, err := os.Stat(resParent); err != nil {
		return "", "", err
	} else if !info.IsDir() {
		return "", "", &os.PathError{Op: "stat", Path: resParent, Err: syscall.ENOTDIR}
	}
	return clean, filepath.Join(resParent, base), nil
}

func checkInputsOutside(outPath string, inputs []string) error {
	for _, src := range inputs {
		if src != "" {
			if resSrc, err := evidence.ResolvePath(src); err != nil {
				return err
			} else if fileio.IsWithinRoot(resSrc, outPath) {
				return NewPrepError("invalid_input", 2, nil)
			}
		}
	}
	return nil
}

func validateNewPath(rawOut string, inputs []string) (string, error) {
	norm, resolved, err := resolveTargetDir(rawOut, false)
	if err != nil {
		return "", err
	}
	if _, lErr := os.Lstat(norm); lErr == nil {
		return "", NewPrepError("output_exists", 2, nil)
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return "", lErr
	}
	return resolved, checkInputsOutside(resolved, inputs)
}

func OpenOutputDirectory(outDir string, resume bool, allowedParts map[string]bool) (string, error) {
	return openOutputDirectoryChecked(outDir, resume, allowedParts, nil)
}

func openOutputDirectoryChecked(outDir string, resume bool, allowedParts, finalNames map[string]bool) (string, error) {
	if outDir == "" {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	norm, resolved, err := resolveTargetDir(outDir, false)
	if err != nil {
		return "", mapPreflightOSErr(err)
	}
	if b := filepath.Base(norm); b == "" || b == "." || b == ".." {
		return "", NewPrepError("output_exists", 2, nil)
	}
	info, lErr := os.Lstat(norm)
	if !resume || errors.Is(lErr, os.ErrNotExist) {
		if lErr == nil {
			return "", NewPrepError("output_exists", 2, nil)
		}
		if !errors.Is(lErr, os.ErrNotExist) {
			return "", mapPreflightOSErr(lErr)
		}
		if err := os.Mkdir(resolved, 0o755); err != nil {
			return "", mapPreflightOSErr(err)
		}
		return resolved, nil
	}
	if lErr != nil {
		return "", mapPreflightOSErr(lErr)
	}
	if !isNonSymlinkDir(info) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return "", mapPreflightOSErr(err)
	}
	defer root.Close()
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return "", mapPreflightOSErr(err)
	}
	for _, ent := range entries {
		name := ent.Name()
		if finalNames[name] || !allowedParts[name] {
			return "", NewPrepError("output_exists", 2, nil)
		}
		if eInfo, err := root.Lstat(name); err != nil || isSymlinkOrNonRegular(eInfo) {
			return "", NewPrepError("output_exists", 2, nil)
		}
	}
	return resolved, nil
}

func preflightModelAcquireOutDir(outDir string, resume bool, finalNames ...string) error {
	if outDir == "" {
		return NewPrepError("invalid_input", 2, nil)
	}
	absOut, err := evidence.AbsolutePreserveLinks(outDir)
	if err != nil {
		return mapPreflightOSErr(err)
	}
	info, lErr := os.Lstat(absOut)
	if errors.Is(lErr, os.ErrNotExist) {
		return nil
	}
	if lErr != nil {
		return mapPreflightOSErr(lErr)
	}
	if !resume || !isNonSymlinkDir(info) {
		return NewPrepError("output_exists", 2, nil)
	}
	for _, name := range append([]string{"source.json"}, finalNames...) {
		if name != "" {
			if _, err := os.Lstat(filepath.Join(absOut, name)); err == nil {
				return NewPrepError("output_exists", 2, nil)
			} else if !errors.Is(err, os.ErrNotExist) {
				return mapPreflightOSErr(err)
			}
		}
	}
	return nil
}

func hashRegularFile(p string) (int64, string, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return 0, "", err
	}
	if isSymlinkOrNonRegular(info) {
		return 0, "", NewPrepError("output_exists", 2, nil)
	}
	f, err := os.Open(p)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := fileio.CopyHashFile(nil, h, f, info.Size())
	return n, hex.EncodeToString(h.Sum(nil)), err
}

func marshalIndentedJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func readJSONMap(p string, strict bool) map[string]any {
	if !fileio.IsRegularNonSymlink(p) {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	if strict {
		val, err := canonicaljson.ParseStrict([]byte(strings.TrimPrefix(string(raw), "\xef\xbb\xbf")))
		if err != nil {
			return nil
		}
		m, _ := val.(map[string]any)
		return m
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func readStrictJSONMap(p string) map[string]any { return readJSONMap(p, true) }

func atomicWriteFile(target string, data []byte) error {
	if err := evidence.AtomicBytesWithOverwrite(target, data, true); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(target, 0o600)
	}
	return nil
}

func expandUserPath(p string) (string, error) {
	if p == "~" {
		return os.UserHomeDir()
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		return filepath.Join(home, p[2:]), err
	}
	return p, nil
}
