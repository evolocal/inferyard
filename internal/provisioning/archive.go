package provisioning

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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
	zipModeMask, zipModeReg, zipModeDir = 0o170000, 0o100000, 0o040000
	splashWrapperScript                 = "#!/bin/sh\nset -eu\nROOT=$(CDPATH= cd -P -- \"$(dirname -- \"$0\")\" && pwd -P)\nexport PYTHONDONTWRITEBYTECODE=1\nexec \"$ROOT/python/bin/python3\" -s -u \"$ROOT/install/launcher.py\" \"$@\"\n"
)

var (
	winReservedDeviceRE     = regexp.MustCompile(`(?i)^(?:CON|PRN|AUX|NUL|COM[1-9\x{00b9}\x{00b2}\x{00b3}]|LPT[1-9\x{00b9}\x{00b2}\x{00b3}])(?:\..*)?$`)
	ninferLegacyBinaryNames = stringSet("ninfer-kvmem-server", "ninfer-kvmem-server.exe")
	engineReservedBasenames = stringSet("engine-prepare.json", "runtime-receipt.json", ".inferyard-managed-engine.json")
)

type (
	ctxReader struct {
		ctx context.Context
		r   io.Reader
	}
	pathCollisionSet struct {
		dirs, files   map[string]string
		caseSensitive bool
	}
	archiveExtractOpts struct {
		stripRoot          func([]string) string
		isReserved         func(string) bool
		validate           func(map[string]bool) error
		forceExec          map[string]bool
		postStage          func(publishDir string) error
		allowCaseSensitive bool
	}
)

func foldCase(s string) string { return cases.Fold().String(s) }
func isSymlinkOrNonRegular(i os.FileInfo) bool {
	return i.Mode()&os.ModeSymlink != 0 || !i.Mode().IsRegular()
}
func isNonSymlinkDir(i os.FileInfo) bool {
	return i != nil && i.Mode()&os.ModeSymlink == 0 && i.IsDir()
}
func isRegularDir(p string) bool { return !fileio.IsLinkedPath(p) && fileio.IsDir(p) }
func hasASCIIWindowsDrive(s string) bool {
	return len(s) >= 2 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':'
}
func (c ctxReader) Read(p []byte) (int, error) {
	if err := proctree.ContextErr(c.ctx); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
func SafeArchiveMember(name string, directory bool) (string, error) {
	orig, clean := name, pick(directory, strings.TrimSuffix(name, "/"), name)
	if clean == "" || strings.HasPrefix(clean, "/") || hasASCIIWindowsDrive(clean) ||
		strings.ContainsFunc(orig, func(r rune) bool { return r < 32 || strings.ContainsRune("\\:\x00<>\"|?*", r) }) ||
		slices.ContainsFunc(strings.Split(clean, "/"), func(seg string) bool {
			return seg == "" || seg == "." || seg == ".." || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") || winReservedDeviceRE.MatchString(seg)
		}) {
		return "", prepErr("unsafe_archive_entry")
	}
	return clean, nil
}
func isCaseInsensitiveDir(dir string) bool {
	p1, p2 := filepath.Join(dir, ".iy-case-probe-a"), filepath.Join(dir, ".iy-case-probe-A")
	f, err := os.OpenFile(p1, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return true
	}
	_ = f.Close()
	defer os.Remove(p1)
	_, statErr := os.Lstat(p2)
	return statErr == nil
}
func (t *pathCollisionSet) record(safeName string, isDir bool) error {
	keyOf := foldCase
	if t.caseSensitive {
		keyOf = func(s string) string { return s }
	}
	parts := strings.Split(safeName, "/")
	for i := 1; i < len(parts); i++ {
		p := strings.Join(parts[:i], "/")
		k := keyOf(p)
		if t.files[k] != "" || (t.dirs[k] != "" && t.dirs[k] != p) {
			return prepErr("unsafe_archive_entry")
		}
		t.dirs[k] = p
	}
	k := keyOf(safeName)
	if (isDir && (t.files[k] != "" || (t.dirs[k] != "" && t.dirs[k] != safeName))) || (!isDir && (t.dirs[k] != "" || t.files[k] != "")) {
		return prepErr("unsafe_archive_entry")
	}
	pick(isDir, t.dirs, t.files)[k] = safeName
	return nil
}
func openZipEntries(archivePath, openErrReason string) (*zip.ReadCloser, map[string]*zip.File, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, nil, prepErr(openErrReason)
	}
	entries, seen := make(map[string]*zip.File, len(zr.File)), pathCollisionSet{dirs: map[string]string{}, files: map[string]string{}}
	for _, f := range zr.File {
		isDir := strings.HasSuffix(f.Name, "/")
		name, err := SafeArchiveMember(f.Name, isDir)
		mode, want := (f.ExternalAttrs>>16)&zipModeMask, pick(isDir, uint32(zipModeDir), uint32(zipModeReg))
		if err != nil || (mode != 0 && mode != want) || f.Flags&1 != 0 || seen.record(name, isDir) != nil {
			_ = zr.Close()
			return nil, nil, cmp.Or(err, error(prepErr("unsafe_archive_entry")))
		}
		if !isDir {
			entries[name] = f
		}
	}
	return zr, entries, nil
}
func selectEngineBinary(relativePaths []string) (string, error) {
	wantExe := runtime.GOOS == "windows"
	var all, pref []string
	for _, rel := range relativePaths {
		if base := strings.ToLower(path.Base(rel)); platforms.EngineBinaryNames[base] {
			all, pref = append(all, rel), appendIf(pref, strings.HasSuffix(base, ".exe") == wantExe, rel)
		}
	}
	if len(all) == 0 {
		return "", prepErr("engine_binary_missing")
	}
	chosen := pick(len(pref) > 0, pref, all)
	sort.Slice(chosen, func(i, j int) bool {
		di, dj := strings.Count(chosen[i], "/"), strings.Count(chosen[j], "/")
		if di != dj {
			return di < dj
		}
		return chosen[i] < chosen[j]
	})
	return chosen[0], nil
}
func hasSplashPythonMember(members []string, prefix string) bool {
	exact := prefix + "python/bin/python3"
	verPrefix := exact + "."
	return slices.ContainsFunc(members, func(m string) bool {
		return m == exact || strings.HasPrefix(m, verPrefix)
	})
}
func stripSplashSingleRootDir(names []string) string {
	prefix := stripSingleRootDir(names, "install/launcher.py")
	if prefix == "" {
		return ""
	}
	if !slices.Contains(names, prefix+"engine/splash") || !hasSplashPythonMember(names, prefix) {
		return ""
	}
	return prefix
}
func isSplashRuntimeFiles(files map[string]bool) bool {
	if !files["install/launcher.py"] || !files["engine/splash"] {
		return false
	}
	if files["python/bin/python3"] {
		return true
	}
	for name := range files {
		if strings.HasPrefix(name, "python/bin/python3.") {
			return true
		}
	}
	return false
}
func writeSplashWrapper(publishDir string) error {
	pyPath := filepath.Join(publishDir, "python", "bin", "python3")
	launcherPath := filepath.Join(publishDir, "install", "launcher.py")
	if !fileio.IsRegularFile(pyPath) || !fileio.IsRegularFile(launcherPath) {
		return prepErr("engine_binary_missing")
	}
	wrapperPath := filepath.Join(publishDir, "splash")
	if _, err := os.Lstat(wrapperPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(wrapperPath, []byte(splashWrapperScript), 0o755); err != nil {
			return wrapDiskErr(err)
		}
		chmodPosix(wrapperPath, 0o755)
	} else if err != nil {
		return wrapDiskErr(err)
	}
	chmodPosix(pyPath, 0o755)
	chmodPosix(filepath.Join(publishDir, "engine", "splash"), 0o755)
	return nil
}
func normalizeTarName(rawName string, isDir bool) (string, bool, error) {
	for strings.HasPrefix(rawName, "./") {
		rawName = rawName[2:]
	}
	if isDir && (rawName == "" || rawName == ".") {
		return "", true, nil
	}
	safe, err := SafeArchiveMember(rawName, isDir)
	return safe, false, err
}
func validateTarLink(memberPath, linkname string) error {
	if linkname == "" || strings.ContainsAny(linkname, "\x00\\") || strings.HasPrefix(linkname, "/") || hasASCIIWindowsDrive(linkname) {
		return prepErr("unsafe_archive_entry")
	}
	dir := path.Dir(memberPath)
	depth := pick(dir != "." && dir != "", strings.Count(dir, "/")+1, 0)
	for part := range strings.SplitSeq(linkname, "/") {
		switch part {
		case "..":
			if depth == 0 {
				return prepErr("unsafe_archive_entry")
			}
			depth--
		case "", ".":
		default:
			depth++
		}
	}
	return nil
}
func walkTarGz(ctx context.Context, archivePath string, fn func(*tar.Header, *tar.Reader) error) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return prepErr("engine_unpack_failed")
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return prepErr("engine_unpack_failed")
	}
	defer gz.Close()
	for tr := tar.NewReader(gz); ; {
		if err := proctree.ContextErr(ctx); err != nil {
			return err
		}
		h, rErr := tr.Next()
		if errors.Is(rErr, io.EOF) {
			// Drain to gzip EOF so compress/gzip validates the CRC32 and ISIZE trailer.
			if _, err := io.Copy(io.Discard, gz); err != nil {
				return prepErr("engine_unpack_failed")
			}
			if err := gz.Close(); err != nil {
				return prepErr("engine_unpack_failed")
			}
			return nil
		}
		if rErr != nil {
			return prepErr("engine_unpack_failed")
		}
		if h.Typeflag != tar.TypeXGlobalHeader && h.Typeflag != tar.TypeXHeader {
			if err := fn(h, tr); err != nil {
				return err
			}
		}
	}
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
	return pick(len(requireAny) == 0 || slices.ContainsFunc(requireAny, func(m string) bool { return set[root+"/"+m] }), root+"/", "")
}
func mapArchiveErr(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || isPrepErr(err) {
		return err
	}
	return prepErr("engine_unpack_failed")
}
func extractArchive(ctx context.Context, archivePath, outDir, kind string, opts archiveExtractOpts) error {
	err := proctree.ContextErr(ctx)
	finalOut := tryGet(&err, func() (string, error) { return validateNewPath(outDir, nil) })
	stageRoot := tryGet(&err, func() (string, error) {
		s, e := os.MkdirTemp(filepath.Dir(finalOut), ".archive-stage-*")
		return s, wrapDiskErr(e)
	})
	if stageRoot != "" {
		defer os.RemoveAll(stageRoot)
	}
	rawDir := filepath.Join(stageRoot, "raw")
	root := tryGet(&err, func() (*os.Root, error) { return openRootDir(rawDir, true) })
	if err != nil {
		return err
	}
	defer root.Close()
	publishDir := rawDir
	switch kind {
	case "zip":
		err = extractZipInto(ctx, archivePath, root, rawDir, opts)
	case "sevenzip":
		err = extractSevenZipInto(ctx, archivePath, root, rawDir, opts)
	default:
		publishDir, err = extractTarInto(ctx, archivePath, root, rawDir, opts)
	}
	if err == nil && opts.postStage != nil {
		err = opts.postStage(publishDir)
	}
	if err = cmp.Or(err, proctree.ContextErr(ctx)); err != nil {
		return err
	}
	_ = root.Close()
	return publishStagedDirectory(publishDir, finalOut)
}
func extractTarInto(ctx context.Context, archivePath string, root *os.Root, rawDir string, opts archiveExtractOpts) (string, error) {
	seen := pathCollisionSet{
		dirs:          map[string]string{},
		files:         map[string]string{},
		caseSensitive: opts.allowCaseSensitive && runtime.GOOS == "linux" && !isCaseInsensitiveDir(rawDir),
	}
	rawFiles := map[string]bool{}
	rawNonDirs, syms := []string(nil), [][2]string(nil)
	if err := walkTarGz(ctx, archivePath, func(h *tar.Header, tr *tar.Reader) error {
		isDir := h.Typeflag == tar.TypeDir
		n, skip, err := normalizeTarName(h.Name, isDir)
		if err != nil || skip {
			return err
		}
		if err := seen.record(n, isDir); err != nil {
			return err
		}
		rawNonDirs = appendIf(rawNonDirs, !isDir, n)
		switch h.Typeflag {
		case tar.TypeDir:
			return mapArchiveErr(root.MkdirAll(n, 0o755))
		case tar.TypeReg, tar.TypeRegA, tar.TypeLink:
			var src io.Reader = tr
			execBit, closeSrc := h.Mode&0o111 != 0 || opts.forceExec[strings.ToLower(path.Base(n))], func() {}
			if h.Typeflag == tar.TypeLink {
				ln, skip2, err := normalizeTarName(h.Linkname, false)
				if err != nil || skip2 || !rawFiles[ln] {
					return prepErr("unsafe_archive_entry")
				}
				sf, err := root.Open(ln)
				if err != nil {
					return mapArchiveErr(err)
				}
				si, _ := sf.Stat()
				src, execBit, closeSrc = sf, si != nil && si.Mode().Perm()&0o111 != 0, func() { _ = sf.Close() }
			}
			rawFiles[n] = true
			dst, wErr := rootWriteStream(root, rawDir, n, ctxReader{ctx, src})
			closeSrc()
			if wErr != nil {
				return mapArchiveErr(wErr)
			}
			if execBit {
				chmodPosix(dst, 0o755)
			}
		case tar.TypeSymlink:
			syms = append(syms, [2]string{n, h.Linkname})
		default:
			return prepErr("unsafe_archive_entry")
		}
		return nil
	}); err != nil {
		return "", err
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
				return "", prepErr("unsafe_archive_entry")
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
		return "", prepErr("unsafe_archive_entry")
	}
	for _, sp := range syms {
		if sp[0] == "" || (prefix != "" && sp[0] == rootSeg) {
			continue
		}
		safe := strings.TrimPrefix(sp[0], prefix)
		err := validateTarLink(safe, sp[1])
		if p := path.Dir(sp[0]); p != "." && p != "" {
			tryDo(&err, func() error { return mapArchiveErr(root.MkdirAll(p, 0o755)) })
		}
		tryDo(&err, func() error { return mapArchiveErr(root.Symlink(sp[1], sp[0])) })
		if err != nil {
			return "", err
		}
		if res, err := evidence.ResolvePath(filepath.Join(publishDir, filepath.FromSlash(safe))); err != nil || !fileio.IsWithinRoot(res, rootRes) {
			return "", prepErr("unsafe_archive_entry")
		}
	}
	return publishDir, nil
}
func extractZipInto(ctx context.Context, archivePath string, root *os.Root, rawDir string, opts archiveExtractOpts) error {
	zr, entries, err := openZipEntries(archivePath, "engine_unpack_failed")
	if err != nil {
		return err
	}
	defer zr.Close()
	prefix := ""
	if opts.stripRoot != nil {
		prefix = opts.stripRoot(slices.Collect(maps.Keys(entries)))
	}
	mapped, fileSet := make(map[string]*zip.File, len(entries)), make(map[string]bool, len(entries))
	for name, zf := range entries {
		rel := strings.TrimPrefix(name, prefix)
		if opts.isReserved != nil && opts.isReserved(rel) {
			return prepErr("unsafe_archive_entry")
		}
		mapped[rel], fileSet[rel] = zf, true
	}
	if opts.validate != nil {
		if err := opts.validate(fileSet); err != nil {
			return err
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(mapped)) {
		if err := proctree.ContextErr(ctx); err != nil {
			return err
		}
		zf := mapped[rel]
		rc, err := zf.Open()
		if err != nil {
			return prepErr("engine_unpack_failed")
		}
		dst, wErr := rootWriteStream(root, rawDir, rel, ctxReader{ctx, rc})
		_ = rc.Close()
		if wErr != nil {
			return wErr
		}
		if ((zf.ExternalAttrs>>16)&0o111) != 0 || opts.forceExec[strings.ToLower(path.Base(rel))] {
			chmodPosix(dst, 0o755)
		}
	}
	return nil
}
func openRootDir(resolved string, create bool) (*os.Root, error) {
	if create {
		if err := os.Mkdir(resolved, 0o777); err != nil {
			return nil, mapOutputTreeErr(err)
		}
	}
	if info, err := os.Lstat(resolved); err != nil || !isNonSymlinkDir(info) {
		return nil, cmp.Or(mapOutputTreeErr(err), error(prepErr("output_exists")))
	}
	root, err := os.OpenRoot(resolved)
	return root, mapOutputTreeErr(err)
}
func rootOpenNewFile(root *os.Root, rel string) (*os.File, error) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsAny(rel, "\\\x00") {
		return nil, prepErr("invalid_input")
	}
	if dir := path.Dir(rel); dir != "." && dir != "" {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return nil, mapOutputTreeErr(err)
		}
	}
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	return f, mapOutputTreeErr(err)
}
func copyWithBuf(dst io.Writer, src io.Reader) (int64, error) {
	bp := ioSliceBufPool.Get().(*[]byte)
	defer ioSliceBufPool.Put(bp)
	return io.CopyBuffer(dst, src, *bp)
}
func rootWriteStream(root *os.Root, baseDir, rel string, r io.Reader) (string, error) {
	f, err := rootOpenNewFile(root, rel)
	if err != nil {
		return "", err
	}
	_, err = copyWithBuf(f, r)
	return filepath.Join(baseDir, filepath.FromSlash(rel)), cmp.Or(err, f.Close())
}
func rootWriteJSON(root *os.Root, baseDir, rel string, value any) (string, error) {
	raw, err := marshalIndentedJSON(value)
	if err != nil {
		return "", err
	}
	return rootWriteStream(root, baseDir, rel, bytes.NewReader(raw))
}
func SyncDirectory(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return cmp.Or(f.Sync(), f.Close())
}
func syncDirDisk(dir string) error { return wrapDiskErr(SyncDirectory(dir)) }
func mkdirDisk(dir string) error   { return wrapDiskErr(os.MkdirAll(dir, 0o755)) }
func publishStagedDirectory(stagedDir, targetDir string) error {
	if err := syncDirDisk(stagedDir); err != nil {
		return err
	}
	if _, err := os.Lstat(targetDir); err == nil {
		return prepErr("output_exists")
	}
	if err := renamePathWithRetry(stagedDir, targetDir, true); err != nil {
		if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.EEXIST) || errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.ENOTDIR) {
			return prepErr("output_exists")
		}
		return diskErr(err)
	}
	return syncDirDisk(filepath.Dir(targetDir))
}
func PublishFile(dir, tempName, finalName string) error {
	if err := renamePathWithRetry(filepath.Join(dir, tempName), filepath.Join(dir, finalName), false); err != nil {
		return diskErr(err)
	}
	return syncDirDisk(dir)
}
func cleanupParts(dir string, names ...string) {
	for _, n := range names {
		if n != "" {
			_ = os.Remove(filepath.Join(dir, n))
		}
	}
}
func isOutputExistsOSErr(err error) bool {
	return errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR)
}
func mapOutputTreeErr(err error) error {
	return pick(err != nil && isOutputExistsOSErr(err), error(prepErr("output_exists")), err)
}
func mapPreflightOSErr(err error) *PreparationError {
	return pick(isOutputExistsOSErr(err), prepErr("output_exists"), NewPrepError("io_error", 4, FailureDetails("preflight", classifyOSError(err))))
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
		err = os.MkdirAll(parent, 0o755)
	}
	resParent := tryGet(&err, func() (string, error) { return evidence.ResolvePathStrict(parent) })
	info := tryGet(&err, func() (os.FileInfo, error) { return os.Stat(resParent) })
	if err != nil {
		return "", "", err
	}
	if !info.IsDir() {
		return "", "", &os.PathError{Op: "stat", Path: resParent, Err: syscall.ENOTDIR}
	}
	return clean, filepath.Join(resParent, base), nil
}
func checkInputsOutside(outPath string, inputs []string) error {
	for _, src := range inputs {
		if src != "" {
			if resSrc, err := evidence.ResolvePath(src); err != nil || fileio.IsWithinRoot(resSrc, outPath) {
				return cmp.Or(err, error(prepErr("invalid_input")))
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
	if _, lErr := os.Lstat(norm); lErr == nil || !errors.Is(lErr, os.ErrNotExist) {
		return "", cmp.Or(lErr, error(prepErr("output_exists")))
	}
	return resolved, checkInputsOutside(resolved, inputs)
}
func OpenOutputDirectory(outDir string, resume bool, allowedParts map[string]bool) (string, error) {
	return openOutputDirectoryChecked(outDir, resume, allowedParts, nil)
}
func openOutputDirectoryChecked(outDir string, resume bool, allowedParts, finalNames map[string]bool) (string, error) {
	if outDir == "" {
		return "", prepErr("invalid_input")
	}
	norm, resolved, err := resolveTargetDir(outDir, false)
	if err != nil {
		return "", mapPreflightOSErr(err)
	}
	if b := filepath.Base(norm); b == "" || b == "." || b == ".." {
		return "", prepErr("output_exists")
	}
	info, lErr := os.Lstat(norm)
	if errors.Is(lErr, os.ErrNotExist) {
		if err := os.Mkdir(resolved, 0o755); err != nil {
			return "", mapPreflightOSErr(err)
		}
		return resolved, nil
	}
	if lErr != nil {
		return "", mapPreflightOSErr(lErr)
	}
	if !resume || !isNonSymlinkDir(info) {
		return "", prepErr("output_exists")
	}
	root, err := os.OpenRoot(resolved)
	entries := tryGet(&err, func() ([]os.DirEntry, error) { return os.ReadDir(resolved) })
	if err != nil {
		if root != nil {
			_ = root.Close()
		}
		return "", mapPreflightOSErr(err)
	}
	defer root.Close()
	for _, ent := range entries {
		name := ent.Name()
		if eInfo, err := root.Lstat(name); finalNames[name] || !allowedParts[name] || err != nil || isSymlinkOrNonRegular(eInfo) {
			return "", prepErr("output_exists")
		}
	}
	return resolved, nil
}
func preflightModelAcquireOutDir(outDir string, resume bool, finalNames ...string) error {
	if outDir == "" {
		return prepErr("invalid_input")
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
		return prepErr("output_exists")
	}
	for _, name := range append([]string{"source.json"}, finalNames...) {
		if name != "" {
			if _, err := os.Lstat(filepath.Join(absOut, name)); err == nil {
				return prepErr("output_exists")
			} else if !errors.Is(err, os.ErrNotExist) {
				return mapPreflightOSErr(err)
			}
		}
	}
	return nil
}
func hashRegularFile(p string) (int64, string, error) {
	info, err := os.Lstat(p)
	if err != nil || isSymlinkOrNonRegular(info) {
		return 0, "", cmp.Or(err, error(prepErr("output_exists")))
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
	err := enc.Encode(value)
	return buf.Bytes(), err
}
func writeJSONAtomic(target string, value any) error {
	raw, err := marshalIndentedJSON(value)
	if err != nil {
		return err
	}
	return atomicWriteFile(target, raw)
}
func writeRuntimeReceipt(target string, doc map[string]any) error {
	raw, err := marshalIndentedJSON(doc)
	if err == nil {
		err = os.WriteFile(target, raw, 0o600)
	}
	if err != nil {
		return diskErr(err)
	}
	_ = os.Chmod(target, 0o600)
	return nil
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
		m, _ := val.(map[string]any)
		return pick(err == nil, m, nil)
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
	chmodPosix(target, 0o600)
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
