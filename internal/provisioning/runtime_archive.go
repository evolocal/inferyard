package provisioning

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"golang.org/x/text/cases"

	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const (
	zipModeMask    = 0o170000
	zipModeReg     = 0o100000
	zipModeDir     = 0o040000
	archiveCopyBuf = 256 * 1024
)

var (
	winReservedDeviceRE = regexp.MustCompile(`(?i)^(?:CON|PRN|AUX|NUL|COM[1-9\x{00b9}\x{00b2}\x{00b3}]|LPT[1-9\x{00b9}\x{00b2}\x{00b3}])(?:\..*)?$`)

	ninferBinaryNames = map[string]bool{
		"ninfer-kvmem-server": true, "ninfer-kvmem-server.exe": true,
		"ninfer-serve": true, "ninfer-serve.exe": true,
	}
	engineReservedBasenames = map[string]bool{
		"engine-prepare.json": true, "runtime-receipt.json": true, ".inferyard-managed-engine.json": true,
	}
)

func foldCase(s string) string           { return cases.Fold().String(s) }
func isNInferBinaryName(n string) bool   { return ninferBinaryNames[strings.ToLower(n)] }
func isEngineReservedName(s string) bool { return engineReservedBasenames[foldCase(path.Base(s))] }
func isEngineBinaryExact(f string) bool {
	return f == "llama-server" || f == "llama-server.exe" || ninferBinaryNames[f]
}
func hasASCIIWindowsDrive(s string) bool {
	return len(s) >= 2 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':'
}

// SafeArchiveMember validates an archive entry path against traversal, absolute paths,
// Windows drive/reserved device names, control chars, and invalid trailing characters.
func SafeArchiveMember(name string, directory bool) (string, error) {
	original := name
	if directory && strings.HasSuffix(name, "/") {
		name = name[:len(name)-1]
	}
	if name == "" || strings.HasPrefix(name, "/") || hasASCIIWindowsDrive(name) {
		return "", NewPrepError("unsafe_archive_entry", 2, nil)
	}
	for _, r := range original {
		if r < 32 || strings.ContainsRune("\\:\x00<>\"|?*", r) {
			return "", NewPrepError("unsafe_archive_entry", 2, nil)
		}
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." ||
			strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") ||
			winReservedDeviceRE.MatchString(seg) {
			return "", NewPrepError("unsafe_archive_entry", 2, nil)
		}
	}
	return name, nil
}

func checkParentCollisions(names []string, blockedFolded map[string]bool) error {
	parents := make(map[string]string, len(names))
	for _, name := range names {
		parts := strings.Split(name, "/")
		for i := 1; i <= len(parts); i++ {
			prefix := strings.Join(parts[:i], "/")
			folded := foldCase(prefix)
			if (i < len(parts) && blockedFolded[folded]) || (parents[folded] != "" && parents[folded] != prefix) {
				return NewPrepError("unsafe_archive_entry", 2, nil)
			}
			parents[folded] = prefix
		}
	}
	return nil
}

// ZipEntries validates all entries in zr and returns regular files keyed by normalized POSIX path.
func ZipEntries(zr *zip.Reader) (map[string]*zip.File, error) {
	entries := make(map[string]*zip.File, len(zr.File))
	names := make(map[string]string, len(zr.File))
	files := make(map[string]bool, len(zr.File))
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
		if (mode != 0 && mode != want) || (f.Flags&1 != 0) {
			return nil, NewPrepError("unsafe_archive_entry", 2, nil)
		}
		folded := foldCase(name)
		if _, dup := names[folded]; dup {
			return nil, NewPrepError("unsafe_archive_entry", 2, nil)
		}
		names[folded] = name
		if !isDir {
			entries[name], files[folded] = f, true
		}
	}
	allNames := make([]string, 0, len(names))
	for _, n := range names {
		allNames = append(allNames, n)
	}
	if err := checkParentCollisions(allNames, files); err != nil {
		return nil, err
	}
	return entries, nil
}

// SelectEngineBinary chooses the best llama-server/ninfer binary relative path from an archive.
func SelectEngineBinary(relativePaths []string) (string, error) {
	wantExe := runtime.GOOS == "windows"
	var candidates, preferred []string
	for _, rel := range relativePaths {
		base := strings.ToLower(path.Base(rel))
		if !platforms.EngineBinaryNames[base] {
			continue
		}
		candidates = append(candidates, rel)
		if strings.HasSuffix(base, ".exe") == wantExe {
			preferred = append(preferred, rel)
		}
	}
	if len(candidates) == 0 {
		return "", NewPrepError("engine_binary_missing", 2, nil)
	}
	if len(preferred) > 0 {
		sort.Strings(preferred)
		return preferred[0], nil
	}
	sort.Strings(candidates)
	return candidates[0], nil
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
	if linkname == "" || strings.ContainsRune(linkname, '\x00') || strings.Contains(linkname, `\`) ||
		strings.HasPrefix(linkname, "/") || hasASCIIWindowsDrive(linkname) {
		return NewPrepError("unsafe_archive_entry", 2, nil)
	}
	var stack []string
	if dir := path.Dir(memberPath); dir != "." && dir != "" {
		stack = strings.Split(dir, "/")
	}
	for _, part := range strings.Split(linkname, "/") {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			if len(stack) == 0 {
				return NewPrepError("unsafe_archive_entry", 2, nil)
			}
			stack = stack[:len(stack)-1]
		} else {
			stack = append(stack, part)
		}
	}
	return nil
}

func resolveVirtualSymlinks(symlinks map[string]string) error {
	foldedMap := make(map[string]string, len(symlinks))
	for p, target := range symlinks {
		foldedMap[foldCase(p)] = target
	}
	for start := range symlinks {
		current, pending, hops := []string{}, strings.Split(start, "/"), 0
		for len(pending) > 0 {
			part := pending[0]
			pending = pending[1:]
			if part == "" || part == "." {
				continue
			}
			if part == ".." {
				if len(current) == 0 {
					return NewPrepError("unsafe_archive_entry", 2, nil)
				}
				current = current[:len(current)-1]
				continue
			}
			current = append(current, part)
			if target, ok := foldedMap[foldCase(strings.Join(current, "/"))]; ok {
				if hops++; hops > 40 {
					return NewPrepError("unsafe_archive_entry", 2, nil)
				}
				current = current[:len(current)-1]
				pending = append(strings.Split(target, "/"), pending...)
			}
		}
	}
	return nil
}

func isTarMetaHeader(typeflag byte) bool {
	return typeflag == tar.TypeXGlobalHeader || typeflag == tar.TypeXHeader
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

type tarPathTracker struct {
	ancestors map[string]string
	nonDirs   map[string]string
}

func newTarPathTracker() *tarPathTracker {
	return &tarPathTracker{
		ancestors: map[string]string{},
		nonDirs:   map[string]string{},
	}
}

func (t *tarPathTracker) checkAndRecord(safeName string, isDir bool) error {
	parts := strings.Split(safeName, "/")
	for i := 1; i < len(parts); i++ {
		prefix := strings.Join(parts[:i], "/")
		folded := foldCase(prefix)
		if t.nonDirs[folded] != "" || (t.ancestors[folded] != "" && t.ancestors[folded] != prefix) {
			return NewPrepError("unsafe_archive_entry", 2, nil)
		}
		t.ancestors[folded] = prefix
	}
	folded := foldCase(safeName)
	if isDir {
		if t.nonDirs[folded] != "" || (t.ancestors[folded] != "" && t.ancestors[folded] != safeName) {
			return NewPrepError("unsafe_archive_entry", 2, nil)
		}
		t.ancestors[folded] = safeName
		return nil
	}
	if t.ancestors[folded] != "" || t.nonDirs[folded] != "" {
		return NewPrepError("unsafe_archive_entry", 2, nil)
	}
	t.nonDirs[folded] = safeName
	return nil
}

// ExtractEngineTar validates and atomically extracts a .tar.gz/.tgz engine archive into outDir in a single pass.
func ExtractEngineTar(ctx context.Context, archivePath, outDir string) (string, error) {
	if err := psContextErr(ctx); err != nil {
		return "", err
	}
	f, gz, tr, err := openTarGz(archivePath)
	if err != nil {
		return "", err
	}
	defer func() { _ = gz.Close(); _ = f.Close() }()

	var engineRel string
	err = withStagedOutput(outDir, func(out *outputDir) error {
		tracker := newTarPathTracker()
		files := map[string]bool{}
		symlinks := map[string]string{}
		var symlinkOrder []string
		for {
			if err := psContextErr(ctx); err != nil {
				return err
			}
			hdr, rErr := tr.Next()
			if errors.Is(rErr, io.EOF) {
				break
			}
			if rErr != nil {
				return NewPrepError("engine_unpack_failed", 2, nil)
			}
			if isTarMetaHeader(hdr.Typeflag) {
				continue
			}
			isDir := hdr.Typeflag == tar.TypeDir
			safeName, skip, nErr := normalizeTarName(hdr.Name, isDir)
			if nErr != nil {
				return nErr
			}
			if skip {
				continue
			}
			if isEngineReservedName(safeName) {
				return NewPrepError("unsafe_archive_entry", 2, nil)
			}
			if cErr := tracker.checkAndRecord(safeName, isDir); cErr != nil {
				return cErr
			}
			switch hdr.Typeflag {
			case tar.TypeDir:
				if _, mErr := out.mkdir(safeName); mErr != nil {
					return mErr
				}
			case tar.TypeReg, tar.TypeRegA:
				files[safeName] = true
				dst, wErr := out.writeStream(safeName, ctxReader{ctx: ctx, r: tr})
				if wErr != nil {
					return wErr
				}
				if runtime.GOOS != "windows" && hdr.Mode&0o111 != 0 {
					if cErr := os.Chmod(dst, 0o755); cErr != nil {
						return cErr
					}
				}
			case tar.TypeLink:
				target, skipLink, lErr := normalizeTarName(hdr.Linkname, false)
				if lErr != nil || skipLink || !files[target] {
					return NewPrepError("unsafe_archive_entry", 2, nil)
				}
				files[safeName] = true
				if hErr := extractTarHardlink(ctx, out, safeName, target); hErr != nil {
					return hErr
				}
			case tar.TypeSymlink:
				if vErr := validateTarLink(safeName, hdr.Linkname); vErr != nil {
					return vErr
				}
				symlinks[safeName] = hdr.Linkname
				symlinkOrder = append(symlinkOrder, safeName)
			default:
				return NewPrepError("unsafe_archive_entry", 2, nil)
			}
		}
		if err := resolveVirtualSymlinks(symlinks); err != nil {
			return err
		}
		fileList := make([]string, 0, len(files))
		for name := range files {
			fileList = append(fileList, name)
		}
		var selErr error
		engineRel, selErr = SelectEngineBinary(fileList)
		if selErr != nil {
			return selErr
		}
		for _, rel := range symlinkOrder {
			if sErr := extractTarSymlink(out, rel, symlinks[rel]); sErr != nil {
				return sErr
			}
		}
		if err := out.verifyIdentity(); err != nil {
			return err
		}
		rootResolved, err := evidence.ResolvePathStrict(out.path)
		if err != nil {
			return NewPrepError("unsafe_archive_entry", 2, nil)
		}
		for _, rel := range symlinkOrder {
			if resolved, rErr := evidence.ResolvePath(filepath.Join(out.path, filepath.FromSlash(rel))); rErr != nil || !isRelativeTo(resolved, rootResolved) {
				return NewPrepError("unsafe_archive_entry", 2, nil)
			}
		}
		return psContextErr(ctx)
	})
	return engineRel, err
}

func extractTarHardlink(ctx context.Context, out *outputDir, safeName, target string) error {
	srcPath := filepath.Join(out.path, filepath.FromSlash(target))
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	dst, wErr := out.writeStream(safeName, ctxReader{ctx: ctx, r: srcFile})
	_ = srcFile.Close()
	if wErr != nil {
		return wErr
	}
	if runtime.GOOS != "windows" {
		if st, sErr := os.Stat(srcPath); sErr == nil && st.Mode()&0o111 != 0 {
			return os.Chmod(dst, 0o755)
		}
	}
	return nil
}

func extractTarSymlink(out *outputDir, safeName, linkname string) error {
	if parent := path.Dir(safeName); parent != "." && parent != "" {
		if _, err := out.mkdir(parent); err != nil {
			return err
		}
	}
	return os.Symlink(linkname, filepath.Join(out.path, filepath.FromSlash(safeName)))
}
