package provisioning

import (
	"archive/tar"
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/evidence"
)

func psContextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := psContextErr(c.ctx); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func psStripSingleRoot(names []string, requireAny ...string) string {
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

func psStripPrefix(name, prefix string) (string, bool) {
	if name == "" || (prefix != "" && name == strings.TrimSuffix(prefix, "/")) {
		return "", false
	}
	return strings.TrimPrefix(name, prefix), true
}

func psMapTarErr(err error, fallback *PreparationError) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var pe *PreparationError
	if errors.As(err, &pe) {
		return err
	}
	return fallback
}

func psExtractSafeTar(ctx context.Context, archivePath, outDir string, stripFn func([]string) string, isReserved func(string) bool, validate func(map[string]bool) error, forceExec map[string]bool) error {
	if err := psContextErr(ctx); err != nil {
		return err
	}
	unpackErr, unsafeErr := NewPrepError("engine_unpack_failed", 2, nil), NewPrepError("unsafe_archive_entry", 2, nil)
	finalOut, err := validateNewPath(outDir, nil)
	if err != nil {
		return err
	}
	f, gz, tr, err := openTarGz(archivePath)
	if err != nil {
		return unpackErr
	}
	defer func() { _ = gz.Close(); _ = f.Close() }()

	stageRoot, err := os.MkdirTemp(filepath.Dir(finalOut), ".archive-stage-*")
	if err != nil {
		return diskErr(err)
	}
	defer func() { _ = os.RemoveAll(stageRoot) }()

	rawDir := filepath.Join(stageRoot, "raw")
	out, err := openAnchoredDir(rawDir, true)
	if err != nil {
		return err
	}
	defer out.close()

	tracker := newTarPathTracker()
	roots := map[string]bool{}
	var rawNonDirs, rawDirs, rawSymlinkOrder []string
	var rawHardlinks [][2]string
	rawFiles := map[string]bool{}
	rawSymlinks := map[string]string{}

	for {
		if err := psContextErr(ctx); err != nil {
			return err
		}
		h, rErr := tr.Next()
		if errors.Is(rErr, io.EOF) {
			break
		}
		if rErr != nil {
			return unpackErr
		}
		if isTarMetaHeader(h.Typeflag) {
			continue
		}
		isDir := h.Typeflag == tar.TypeDir
		n, skip, nErr := normalizeTarName(h.Name, isDir)
		if nErr != nil {
			return nErr
		}
		if skip {
			continue
		}
		roots[strings.SplitN(n, "/", 2)[0]] = true
		if isDir {
			rawDirs = append(rawDirs, n)
		} else {
			rawNonDirs = append(rawNonDirs, n)
		}
		if cErr := tracker.checkAndRecord(n, isDir); cErr != nil {
			return cErr
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if _, mErr := out.mkdir(n); mErr != nil {
				return psMapTarErr(mErr, unpackErr)
			}
		case tar.TypeReg, tar.TypeRegA:
			rawFiles[n] = true
			dst, wErr := out.writeStream(n, ctxReader{ctx: ctx, r: tr})
			if wErr != nil {
				return psMapTarErr(wErr, unpackErr)
			}
			if !psIsWindowsRuntime() && ((h.Mode&0o111) != 0 || forceExec[strings.ToLower(path.Base(n))]) {
				_ = os.Chmod(dst, 0o755)
			}
		case tar.TypeLink:
			ln, skip2, lErr := normalizeTarName(h.Linkname, false)
			if lErr != nil || skip2 || !rawFiles[ln] {
				return unsafeErr
			}
			rawFiles[n] = true
			rawHardlinks = append(rawHardlinks, [2]string{n, ln})
			src := filepath.Join(out.path, filepath.FromSlash(ln))
			sf, oErr := os.Open(src)
			if oErr != nil {
				return psMapTarErr(oErr, unpackErr)
			}
			si, _ := sf.Stat()
			dst, wErr := out.writeStream(n, ctxReader{ctx: ctx, r: sf})
			_ = sf.Close()
			if wErr != nil {
				return psMapTarErr(wErr, unpackErr)
			}
			if !psIsWindowsRuntime() && si != nil && si.Mode().Perm()&0o111 != 0 {
				_ = os.Chmod(dst, 0o755)
			}
		case tar.TypeSymlink:
			rawSymlinks[n] = h.Linkname
			rawSymlinkOrder = append(rawSymlinkOrder, n)
		default:
			return unsafeErr
		}
	}

	prefix := ""
	if stripFn != nil && len(roots) == 1 {
		prefix = stripFn(rawNonDirs)
	}
	if isReserved != nil {
		for _, n := range rawDirs {
			if safe, keep := psStripPrefix(n, prefix); keep && isReserved(safe) {
				return unsafeErr
			}
		}
		for _, n := range rawNonDirs {
			if safe, keep := psStripPrefix(n, prefix); keep && isReserved(safe) {
				return unsafeErr
			}
		}
	}
	files := make(map[string]bool, len(rawFiles))
	for n := range rawFiles {
		if safe, keep := psStripPrefix(n, prefix); keep {
			files[safe] = true
		}
	}
	for _, hl := range rawHardlinks {
		_, keep1 := psStripPrefix(hl[0], prefix)
		tgt, keep2 := psStripPrefix(hl[1], prefix)
		if !keep1 || !keep2 || !files[tgt] {
			return unsafeErr
		}
	}
	symlinks := make(map[string]string, len(rawSymlinks))
	symlinkOrder := make([]string, 0, len(rawSymlinkOrder))
	for _, n := range rawSymlinkOrder {
		safe, keep := psStripPrefix(n, prefix)
		if !keep {
			continue
		}
		if err := validateTarLink(safe, rawSymlinks[n]); err != nil {
			return err
		}
		symlinks[safe] = rawSymlinks[n]
		symlinkOrder = append(symlinkOrder, safe)
	}
	if err := resolveVirtualSymlinks(symlinks); err != nil {
		return err
	}
	if validate != nil {
		if err := validate(files); err != nil {
			return err
		}
	}
	publishDir := out.path
	if prefix != "" {
		stripRoot := strings.TrimSuffix(prefix, "/")
		if _, mErr := out.mkdir(stripRoot); mErr != nil {
			return psMapTarErr(mErr, unpackErr)
		}
		publishDir = filepath.Join(out.path, filepath.FromSlash(stripRoot))
	}
	for _, safe := range symlinkOrder {
		origName := prefix + safe
		if parent := path.Dir(origName); parent != "." && parent != "" {
			if _, mErr := out.mkdir(parent); mErr != nil {
				return psMapTarErr(mErr, unpackErr)
			}
		}
		if sErr := os.Symlink(symlinks[safe], filepath.Join(out.path, filepath.FromSlash(origName))); sErr != nil {
			return psMapTarErr(sErr, unpackErr)
		}
	}
	if err := out.verifyIdentity(); err != nil {
		return err
	}
	rootRes, err := evidence.ResolvePathStrict(publishDir)
	if err != nil {
		return unsafeErr
	}
	for _, rel := range symlinkOrder {
		if res, rErr := evidence.ResolvePath(filepath.Join(publishDir, filepath.FromSlash(rel))); rErr != nil || !psIsWithinRoot(res, rootRes) {
			return unsafeErr
		}
	}
	if err := psContextErr(ctx); err != nil {
		return err
	}
	out.close()
	return PublishStagedDirectory(publishDir, finalOut)
}

func psExtractSafeZip(ctx context.Context, archivePath, outDir string, stripFn func([]string) string, isReserved func(string) bool, validate func(map[string]bool) error, forceExec map[string]bool) error {
	if err := psContextErr(ctx); err != nil {
		return err
	}
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return NewPrepError("engine_unpack_failed", 2, nil)
	}
	defer zr.Close()
	entries, err := ZipEntries(&zr.Reader)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	prefix := ""
	if stripFn != nil {
		prefix = stripFn(keys)
	}
	mapped, fileSet := make(map[string]*zip.File, len(entries)), make(map[string]bool, len(entries))
	for name, zf := range entries {
		rel := strings.TrimPrefix(name, prefix)
		if isReserved != nil && isReserved(rel) {
			return NewPrepError("unsafe_archive_entry", 2, nil)
		}
		mapped[rel], fileSet[rel] = zf, true
	}
	if validate != nil {
		if err := validate(fileSet); err != nil {
			return err
		}
	}
	return withStagedOutput(outDir, func(out *outputDir) error {
		rels := make([]string, 0, len(mapped))
		for rel := range mapped {
			rels = append(rels, rel)
		}
		sort.Strings(rels)
		for _, rel := range rels {
			if err := psContextErr(ctx); err != nil {
				return err
			}
			zf := mapped[rel]
			rc, oErr := zf.Open()
			if oErr != nil {
				return NewPrepError("engine_unpack_failed", 2, nil)
			}
			dst, wErr := out.writeStream(rel, ctxReader{ctx: ctx, r: rc})
			_ = rc.Close()
			if wErr != nil {
				return wErr
			}
			if !psIsWindowsRuntime() && (((zf.ExternalAttrs>>16)&0o111) != 0 || forceExec[strings.ToLower(path.Base(rel))]) {
				_ = os.Chmod(dst, 0o755)
			}
		}
		if err := psContextErr(ctx); err != nil {
			return err
		}
		return out.verifyIdentity()
	})
}
