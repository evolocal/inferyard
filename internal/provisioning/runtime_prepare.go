package provisioning

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"time"

	"inferyard/internal/evidence"
)

// RuntimePrepareOptions configures PrepareRuntime (`runtime prepare`), the offline
// pinned Windows archive verification and extraction workflow.
type RuntimePrepareOptions struct {
	Profile        string
	Archive        string
	RuntimeArchive string
	OutDir         string
}

func (d *outputDir) writeStream(rel string, r io.Reader) (string, error) {
	parts, err := splitSafeRelParts(rel)
	if err != nil || len(parts) == 0 {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	parentRoot, cleanup, err := d.descend(parts[:len(parts)-1])
	if err != nil {
		return "", err
	}
	defer cleanup()
	f, err := parentRoot.OpenFile(parts[len(parts)-1], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", mapOutputTreeErr(err)
	}
	_, copyErr := io.CopyBuffer(f, r, d.buf())
	if cErr := f.Close(); copyErr == nil {
		copyErr = cErr
	}
	if copyErr != nil {
		return "", copyErr
	}
	return filepath.Join(d.path, filepath.FromSlash(rel)), d.verifyIdentity()
}

func (d *outputDir) copyVerified(rel string, r io.Reader, expectedBytes int64, expectedSHA string) (string, error) {
	parts, err := splitSafeRelParts(rel)
	if err != nil || len(parts) == 0 {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	parentRoot, cleanup, err := d.descend(parts[:len(parts)-1])
	if err != nil {
		return "", err
	}
	defer cleanup()
	f, err := parentRoot.OpenFile(parts[len(parts)-1], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", mapOutputTreeErr(err)
	}
	h := sha256.New()
	buf := d.buf()
	var total int64
	var writeErr error
	for {
		n, rErr := r.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > expectedBytes {
				writeErr = NewPrepError("runtime_asset_mismatch", 2, nil)
				break
			}
			_, _ = h.Write(buf[:n])
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				writeErr = wErr
				break
			}
		}
		if rErr != nil {
			if !errors.Is(rErr, io.EOF) {
				writeErr = rErr
			}
			break
		}
	}
	if writeErr == nil && (total != expectedBytes || hex.EncodeToString(h.Sum(nil)) != expectedSHA) {
		writeErr = NewPrepError("runtime_asset_mismatch", 2, nil)
	}
	if cErr := f.Close(); writeErr == nil {
		writeErr = cErr
	}
	if writeErr != nil {
		return "", writeErr
	}
	return filepath.Join(d.path, filepath.FromSlash(rel)), d.verifyIdentity()
}

// ExtractEngineZip validates and atomically extracts a .zip engine archive into outDir.
func ExtractEngineZip(ctx context.Context, archivePath, outDir string) (string, error) {
	if err := psContextErr(ctx); err != nil {
		return "", err
	}
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return "", NewPrepError("engine_unpack_failed", 2, nil)
	}
	defer zr.Close()
	entries, err := ZipEntries(&zr.Reader)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(entries))
	for name := range entries {
		if isEngineReservedName(name) {
			return "", NewPrepError("unsafe_archive_entry", 2, nil)
		}
		names = append(names, name)
	}
	engineRel, err := SelectEngineBinary(names)
	if err != nil {
		return "", err
	}
	sort.Strings(names)
	err = withStagedOutput(outDir, func(out *outputDir) error {
		for _, rel := range names {
			if err := psContextErr(ctx); err != nil {
				return err
			}
			zf := entries[rel]
			rc, err := zf.Open()
			if err != nil {
				return NewPrepError("engine_unpack_failed", 2, nil)
			}
			dst, wErr := out.writeStream(rel, ctxReader{ctx: ctx, r: rc})
			_ = rc.Close()
			if wErr != nil {
				return wErr
			}
			if runtime.GOOS != "windows" && ((zf.ExternalAttrs>>16)&0o111 != 0) {
				if err := os.Chmod(dst, 0o755); err != nil {
					return err
				}
			}
		}
		return psContextErr(ctx)
	})
	return engineRel, err
}

func validateEngineProfile(
	profileName string, runtimeSpecs []runtimeArchiveSpec, expectedSHA string,
) (*loadedRuntimeProfile, error) {
	if _, err := requirePlatformFn(PlatformPair{System: "Windows", Arch: "x64"}); err != nil {
		return nil, err
	}
	profile, _, err := loadProfileFn(profileName)
	if err != nil {
		return nil, err
	}
	if profile.mode == "cuda" && len(runtimeSpecs) == 0 {
		return nil, NewPrepError("runtime_archive_required", 2, nil)
	}
	if profile.mode == "cpu" && len(runtimeSpecs) > 0 {
		return nil, NewPrepError("runtime_archive_forbidden", 2, nil)
	}
	byRole := map[string]runtimeProfileArchive{}
	for _, a := range profile.archives {
		byRole[a.role] = a
	}
	if expectedSHA != "" && expectedSHA != byRole["engine"].sha256 {
		return nil, NewPrepError(engineChecksumMismatch, 2, FailureDetails("verify", engineChecksumMismatch))
	}
	if len(runtimeSpecs) > 0 {
		if rtArch, ok := byRole["runtime"]; ok && runtimeSpecs[0].expectedSHA256 != "" && runtimeSpecs[0].expectedSHA256 != rtArch.sha256 {
			return nil, NewPrepError(engineChecksumMismatch, 2, FailureDetails("verify", engineChecksumMismatch))
		}
	}
	return profile, nil
}

// PrepareRuntime verifies and extracts caller-supplied pinned Windows archives without downloading.
func PrepareRuntime(ctx context.Context, opts RuntimePrepareOptions) (map[string]any, error) {
	return prepareWindowsRuntime(ctx, opts, nil, nil)
}

func prepareWindowsRuntime(
	ctx context.Context, opts RuntimePrepareOptions, verifiedArchives map[string]fileRecordDoc, onStaged func(stagedOut, finalOut string) error,
) (map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if _, err := requirePlatformFn(PlatformPair{System: "Windows", Arch: "x64"}); err != nil {
		return nil, err
	}
	inputs := []string{opts.Archive, opts.RuntimeArchive}
	finalOut, err := validateNewPath(opts.OutDir, inputs)
	if err != nil {
		return nil, err
	}
	profile, digest, err := loadProfileFn(opts.Profile)
	if err != nil {
		return nil, err
	}
	if profile.mode == "cuda" && opts.RuntimeArchive == "" {
		return nil, NewPrepError("runtime_archive_required", 2, nil)
	}
	if profile.mode == "cpu" && opts.RuntimeArchive != "" {
		return nil, NewPrepError("runtime_archive_forbidden", 2, nil)
	}

	sources := map[string]string{"engine": opts.Archive, "runtime": opts.RuntimeArchive}
	stageRoot, err := os.MkdirTemp(filepath.Dir(finalOut), ".engine-prepare-*")
	if err != nil {
		return nil, diskErr(err)
	}
	defer func() { _ = os.RemoveAll(stageRoot) }()

	stagedDir := filepath.Join(stageRoot, filepath.Base(finalOut))
	manifest, libraries, err := extractPinnedWindowsArchives(ctx, profile, sources, verifiedArchives, stagedDir, inputs)
	if err != nil {
		return nil, err
	}

	out, err := openAnchoredDir(stagedDir, false)
	if err != nil {
		return nil, err
	}
	defer out.close()

	if _, err := out.writeJSON(manifest, libraries); err != nil {
		return nil, err
	}
	stagedEngine := filepath.Join(out.path, filepath.FromSlash(profile.engineBinary))
	version, err := queryVersionFn(
		ctx, stagedEngine, profile.versionPattern, time.Duration(profile.versionTimeoutSeconds)*time.Second,
	)
	if err != nil {
		return nil, err
	}
	if err := verifyRuntimeFiles(out.path, profile, true); err != nil {
		return nil, err
	}

	engineSHA := libraries[path.Base(profile.engineBinary)]
	receipt := map[string]any{
		"kind": "community_runtime_receipt.v1", "schema_version": evidence.SchemaVersion,
		"profile_sha256": digest, "engine_sha256": engineSHA, "version": version,
		"model_requests_sent": 0, "ready_to_run": false,
		"profile": profile.raw["profile"], "platform": profile.raw["platform"],
		"architecture": profile.raw["architecture"], "mode": profile.raw["mode"],
		"engine_release": profile.raw["engine_release"], "archives": profile.raw["archives"],
		"engine_binary":            profile.raw["engine_binary"],
		"runtime_library_manifest": profile.raw["runtime_library_manifest"],
		"libraries":                profile.raw["libraries"],
	}
	if _, err := out.writeJSON("runtime-receipt.json", receipt); err != nil {
		return nil, err
	}
	out.close()

	if onStaged != nil {
		if err := onStaged(stagedDir, finalOut); err != nil {
			return nil, err
		}
	}
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	if err := PublishStagedDirectory(stagedDir, finalOut); err != nil {
		return nil, err
	}
	return map[string]any{
		"out": finalOut, "model_requests_sent": 0, "ready_to_run": false,
		"profile": profile.profile, "mode": profile.mode,
		"engine":                   filepath.Join(finalOut, filepath.FromSlash(profile.engineBinary)),
		"engine_sha256":            engineSHA,
		"runtime_library_manifest": filepath.Join(finalOut, filepath.FromSlash(manifest)),
		"receipt":                  filepath.Join(finalOut, "runtime-receipt.json"),
	}, nil
}

func extractPinnedWindowsArchives(
	ctx context.Context, profile *loadedRuntimeProfile, sources map[string]string, verifiedArchives map[string]fileRecordDoc, stagedDir string, inputs []string,
) (string, map[string]string, error) {
	opened := make(map[string]*zip.ReadCloser, len(profile.archives))
	entriesByRole := make(map[string]map[string]*zip.File, len(profile.archives))
	defer func() {
		for _, zr := range opened {
			_ = zr.Close()
		}
	}()
	for _, archive := range profile.archives {
		src := sources[archive.role]
		var rec fileRecordDoc
		if pre, ok := verifiedArchives[archive.role]; ok && pre.SHA256 != "" && pre.Path == src {
			stRec, err := statFileRecord(src)
			if err != nil {
				return "", nil, err
			}
			if stRec.Bytes == pre.Bytes {
				rec = fileRecordDoc{Path: stRec.Path, Bytes: stRec.Bytes, SHA256: pre.SHA256}
			}
		}
		if rec.SHA256 == "" {
			var err error
			rec, err = hashFileRecord(ctx, src)
			if err != nil {
				return "", nil, err
			}
		}
		if rec.Bytes != archive.bytes || rec.SHA256 != archive.sha256 {
			return "", nil, NewPrepError("archive_identity_mismatch", 2, nil)
		}
		zr, err := zip.OpenReader(src)
		if err != nil {
			return "", nil, NewPrepError("unsafe_archive_entry", 2, nil)
		}
		opened[archive.role] = zr
		entries, err := ZipEntries(&zr.Reader)
		if err != nil {
			return "", nil, err
		}
		expected := map[string]runtimeProfileMember{}
		for _, m := range profile.members {
			if m.role == archive.role {
				expected[m.path] = m
			}
		}
		if len(entries) != len(expected) {
			return "", nil, NewPrepError("runtime_asset_mismatch", 2, nil)
		}
		for name, m := range expected {
			if zf, ok := entries[name]; !ok || zf.UncompressedSize64 != uint64(m.bytes) {
				return "", nil, NewPrepError("runtime_asset_mismatch", 2, nil)
			}
		}
		entriesByRole[archive.role] = entries
	}

	out, err := createNewDir(stagedDir, inputs)
	if err != nil {
		return "", nil, err
	}
	defer out.close()

	_, manifest, libraries, finalFiles, err := profileOutputFiles(profile.members)
	if err != nil {
		return "", nil, err
	}
	rels := make([]string, 0, len(finalFiles))
	for rel := range finalFiles {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		if err := psContextErr(ctx); err != nil {
			return "", nil, err
		}
		m := finalFiles[rel]
		rc, err := entriesByRole[m.role][m.path].Open()
		if err != nil {
			return "", nil, NewPrepError("unsafe_archive_entry", 2, nil)
		}
		_, cErr := out.copyVerified(rel, ctxReader{ctx: ctx, r: rc}, m.bytes, m.sha256)
		_ = rc.Close()
		if cErr != nil {
			return "", nil, cErr
		}
	}
	if err := psContextErr(ctx); err != nil {
		return "", nil, err
	}
	return manifest, libraries, nil
}

func finalizeWindowsProfileEngine(
	ctx context.Context, source EngineSource, outPath, profileName string,
	profileInfo *loadedRuntimeProfile, staged *stagedEngineArchives, totalBytes int64, emitter *ProgressEmitter,
) (map[string]any, error) {
	emitter.Emit("extracting", totalBytes, &totalBytes, nil, nil, nil, "", false)
	rtArchive := ""
	verifiedArchives := map[string]fileRecordDoc{
		"engine": {Path: staged.archivePath, Bytes: staged.engineBytes, SHA256: staged.engineSHA},
	}
	if len(staged.runtimePaths) > 0 {
		rtArchive = staged.runtimePaths[0]
		if len(staged.runtimeRecords) > 0 {
			rtBytes, _ := staged.runtimeRecords[0]["bytes"].(int64)
			rtSHA, _ := staged.runtimeRecords[0]["sha256"].(string)
			verifiedArchives["runtime"] = fileRecordDoc{Path: rtArchive, Bytes: rtBytes, SHA256: rtSHA}
		}
	}
	winDetails, err := prepareWindowsRuntime(ctx, RuntimePrepareOptions{
		Profile: profileName, Archive: staged.archivePath, RuntimeArchive: rtArchive, OutDir: outPath,
	}, verifiedArchives, func(stagedOut, finalOut string) error {
		emitter.Emit("preparing", totalBytes, &totalBytes, nil, nil, nil, "", false)
		if err := psContextErr(ctx); err != nil {
			return err
		}
		explicitRel := ""
		if profileInfo != nil {
			explicitRel = profileInfo.engineRelease
		}
		_, rErr := WriteManagedEngineReceipt(stagedOut, ManagedEngineReceiptOptions{
			Family: "llama-cpp", InstallMode: ManagedBinaryInstallMode,
			Version: InferManagedVersion("", explicitRel, source.URL, nil, nil, filepath.Base(finalOut)), SourceURL: source.URL,
		})
		return rErr
	})
	if err != nil {
		return nil, err
	}
	winDetails["bytes"], winDetails["sha256"] = staged.engineBytes, staged.engineSHA
	winDetails["runtime_receipt"], winDetails["source_record"] = winDetails["receipt"], nil
	return winDetails, nil
}
