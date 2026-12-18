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
	"runtime"
	"sort"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

func isSharedLibFilename(name string) bool {
	return strings.HasPrefix(name, "lib") && (strings.HasSuffix(name, ".so") || strings.Contains(name, ".so."))
}

type runtimeLibSig struct {
	size      int64
	link      string
	isSymlink bool
}

type runtimeLibInstaller struct {
	ctx     context.Context
	out     *outputDir
	parent  string
	seen    map[string]runtimeLibSig
	written map[string]bool
}

func (inst *runtimeLibInstaller) relFor(name string) string {
	if inst.parent == "." || inst.parent == "" {
		return name
	}
	return inst.parent + "/" + name
}

func (inst *runtimeLibInstaller) recordSig(basename string, sig runtimeLibSig) error {
	if prev, ok := inst.seen[basename]; ok && prev != sig {
		return NewPrepError("runtime_library_collision", 2, nil)
	}
	inst.seen[basename] = sig
	return nil
}

func (inst *runtimeLibInstaller) writeRegular(basename string, size int64, r io.Reader) error {
	if err := psContextErr(inst.ctx); err != nil {
		return err
	}
	if err := inst.recordSig(basename, runtimeLibSig{size: size}); err != nil {
		return err
	}
	if inst.written[basename] {
		return nil
	}
	relTarget := inst.relFor(basename)
	dest := filepath.Join(inst.out.path, filepath.FromSlash(relTarget))
	if _, err := os.Lstat(dest); err == nil {
		return NewPrepError("runtime_library_collision", 2, nil)
	}
	if _, err := inst.out.writeStream(relTarget, ctxReader{ctx: inst.ctx, r: r}); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dest, 0o755); err != nil {
			return err
		}
	}
	inst.written[basename] = true
	return nil
}

func (inst *runtimeLibInstaller) writeSymlink(basename, target string) error {
	if inst.written[basename] {
		return nil
	}
	relTarget := inst.relFor(basename)
	dest := filepath.Join(inst.out.path, filepath.FromSlash(relTarget))
	if _, err := os.Lstat(dest); err == nil {
		return NewPrepError("runtime_library_collision", 2, nil)
	}
	if err := os.Symlink(target, dest); err != nil {
		return err
	}
	inst.written[basename] = true
	return nil
}

func installRuntimeSharedLibsFromArchives(ctx context.Context, archivePaths []string, out *outputDir, engineRel string) ([]string, error) {
	if len(archivePaths) == 0 {
		return nil, nil
	}
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	inst := &runtimeLibInstaller{
		ctx:     ctx,
		out:     out,
		parent:  path.Dir(engineRel),
		seen:    map[string]runtimeLibSig{},
		written: map[string]bool{},
	}
	for _, archivePath := range archivePaths {
		if err := psContextErr(ctx); err != nil {
			return nil, err
		}
		if err := extractRuntimeLibArchive(archivePath, inst); err != nil {
			return nil, err
		}
	}
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	if err := out.verifyIdentity(); err != nil {
		return nil, err
	}
	rootResolved, err := evidence.ResolvePathStrict(out.path)
	if err != nil {
		return nil, NewPrepError("unsafe_archive_entry", 2, nil)
	}
	sorted := make([]string, 0, len(inst.written))
	for name := range inst.written {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	for _, name := range sorted {
		cand := filepath.Join(out.path, filepath.FromSlash(inst.relFor(name)))
		if info, err := os.Lstat(cand); err == nil && info.Mode()&os.ModeSymlink != 0 {
			if resolved, rErr := evidence.ResolvePath(cand); rErr != nil || !isRelativeTo(resolved, rootResolved) {
				return nil, NewPrepError("unsafe_archive_entry", 2, nil)
			}
		}
	}
	return sorted, nil
}

func extractRuntimeLibArchive(archivePath string, inst *runtimeLibInstaller) error {
	lower := strings.ToLower(filepath.Base(archivePath))
	switch {
	case strings.HasSuffix(lower, ".whl") || strings.HasSuffix(lower, ".zip"):
		return extractZipRuntimeLibs(archivePath, inst)
	case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz"):
		return extractTarRuntimeLibs(archivePath, inst)
	default:
		return NewPrepError("engine_unpack_failed", 2, nil)
	}
}

func extractZipRuntimeLibs(archivePath string, inst *runtimeLibInstaller) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return NewPrepError("engine_unpack_failed", 2, nil)
	}
	defer zr.Close()
	entries, err := ZipEntries(&zr.Reader)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	found := 0
	for _, name := range names {
		if err := psContextErr(inst.ctx); err != nil {
			return err
		}
		base := path.Base(name)
		if !isSharedLibFilename(base) {
			continue
		}
		found++
		zf := entries[name]
		if err := inst.recordSig(base, runtimeLibSig{size: int64(zf.UncompressedSize64)}); err != nil {
			return err
		}
		if inst.written[base] {
			continue
		}
		rc, oErr := zf.Open()
		if oErr != nil {
			return NewPrepError("engine_unpack_failed", 2, nil)
		}
		wErr := inst.writeRegular(base, int64(zf.UncompressedSize64), rc)
		_ = rc.Close()
		if wErr != nil {
			return wErr
		}
	}
	if found == 0 {
		return NewPrepError("runtime_asset_mismatch", 2, nil)
	}
	return nil
}

func extractTarRuntimeLibs(archivePath string, inst *runtimeLibInstaller) error {
	f, gz, tr, err := openTarGz(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close(); _ = f.Close() }()
	type pendingLink struct{ base, target string }
	symlinks := map[string]string{}
	var pendingLinks []pendingLink
	found := 0
	for {
		if err := psContextErr(inst.ctx); err != nil {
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
		if skip || isDir {
			continue
		}
		base := path.Base(safeName)
		if hdr.Typeflag == tar.TypeSymlink {
			if vErr := validateTarLink(safeName, hdr.Linkname); vErr != nil {
				return vErr
			}
			symlinks[safeName] = hdr.Linkname
			if isSharedLibFilename(base) && !strings.Contains(hdr.Linkname, "/") {
				target := path.Base(hdr.Linkname)
				if err := inst.recordSig(base, runtimeLibSig{size: -1, link: target, isSymlink: true}); err != nil {
					return err
				}
				pendingLinks = append(pendingLinks, pendingLink{base: base, target: target})
				found++
			}
		} else if (hdr.Typeflag == tar.TypeReg || hdr.Typeflag == tar.TypeRegA) && isSharedLibFilename(base) {
			found++
			if wErr := inst.writeRegular(base, hdr.Size, tr); wErr != nil {
				return wErr
			}
		}
	}
	if err := resolveVirtualSymlinks(symlinks); err != nil {
		return err
	}
	if found == 0 {
		return NewPrepError("runtime_asset_mismatch", 2, nil)
	}
	for _, pl := range pendingLinks {
		if err := psContextErr(inst.ctx); err != nil {
			return err
		}
		if err := inst.writeSymlink(pl.base, pl.target); err != nil {
			return err
		}
	}
	return nil
}

func remapStagedPath(raw, stagedRoot, finalOut string) string {
	if isRelativeTo(raw, stagedRoot) {
		if rel, err := filepath.Rel(stagedRoot, raw); err == nil {
			if rel == "." {
				return finalOut
			}
			return filepath.Join(finalOut, rel)
		}
	}
	return raw
}

func copyNInferRuntimeLib(src, dst string, mode os.FileMode, buf []byte) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return err
	}
	_, cErr := io.CopyBuffer(out, in, buf)
	if clErr := out.Close(); cErr == nil {
		cErr = clErr
	}
	return cErr
}

// finalizeNInferBundle copies bundled runtime/cuda shared libraries alongside the NInfer binary
// and writes installation.json (family: "ninfer") with paths remapped to finalOut.
func finalizeNInferBundle(out *outputDir, stagedEngine, finalOut string) error {
	cudaDirs := []string{filepath.Join(out.path, "runtime", "cuda")}
	if entries, err := os.ReadDir(out.path); err == nil {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, ent := range entries {
			child := filepath.Join(out.path, ent.Name())
			if isRegularDir(child) {
				cudaDirs = append(cudaDirs, filepath.Join(child, "runtime", "cuda"))
			}
		}
	}
	engineDir := filepath.Dir(stagedEngine)
	for _, cudaDir := range cudaDirs {
		if !isRegularDir(cudaDir) {
			continue
		}
		libs, err := os.ReadDir(cudaDir)
		if err != nil {
			continue
		}
		sort.Slice(libs, func(i, j int) bool { return libs[i].Name() < libs[j].Name() })
		for _, ent := range libs {
			low := strings.ToLower(ent.Name())
			if !strings.HasSuffix(low, ".dll") && !strings.Contains(low, ".so") {
				continue
			}
			src := filepath.Join(cudaDir, ent.Name())
			info, lErr := os.Lstat(src)
			if lErr != nil || isLinkedInfo(info) || !info.Mode().IsRegular() {
				continue
			}
			dst := filepath.Join(engineDir, ent.Name())
			if _, sErr := os.Stat(dst); sErr == nil {
				continue
			}
			if err := copyNInferRuntimeLib(src, dst, info.Mode(), out.buf()); err != nil {
				return err
			}
		}
	}

	resolvedCWD, err := evidence.ResolvePathStrict(engineDir)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"schema_version":    int64(evidence.SchemaVersion),
		"definition":        "local-engine-installation.v1",
		"family":            "ninfer",
		"executable":        filepath.Clean(stagedEngine),
		"working_directory": resolvedCWD,
		"runtime_roots":     []any{resolvedCWD},
		"environment":       map[string]any{},
	}
	installation, err := config.ValidateInstallationDeclaration(payload)
	if err != nil {
		return err
	}
	if finalOut != "" {
		stagedRoot, err := evidence.ResolvePathStrict(out.path)
		if err != nil {
			return err
		}
		if exe, ok := installation["executable"].(string); ok {
			installation["executable"] = remapStagedPath(exe, stagedRoot, finalOut)
		}
		if wd, ok := installation["working_directory"].(string); ok {
			installation["working_directory"] = remapStagedPath(wd, stagedRoot, finalOut)
		}
		if rawRoots, ok := installation["runtime_roots"].([]any); ok {
			remapped := make([]any, len(rawRoots))
			for i, item := range rawRoots {
				if s, ok := item.(string); ok {
					remapped[i] = remapStagedPath(s, stagedRoot, finalOut)
				} else {
					remapped[i] = item
				}
			}
			installation["runtime_roots"] = remapped
		}
	}
	_, err = out.writeJSON("installation.json", installation)
	return err
}
