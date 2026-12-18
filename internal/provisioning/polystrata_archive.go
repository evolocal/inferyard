package provisioning

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
)

func psCheckDefaultPolystrataSHA256(remote *EngineSource, expectedSHA string) (string, error) {
	if remote != nil && remote.URL == DefaultPolystrataSourceURL {
		if expectedSHA != "" && expectedSHA != DefaultPolystrataSourceSHA256 {
			return "", NewPrepError("engine_checksum_mismatch", 2, FailureDetails("verify", "engine_checksum_mismatch"))
		}
		return DefaultPolystrataSourceSHA256, nil
	}
	return expectedSHA, nil
}

func psHasPolystrataArchiveLayout(entries map[string]bool) bool {
	return (entries["setup.py"] && entries["serve/server.py"]) ||
		(entries["terminal/setup.py"] && entries["terminal/serve/server.py"])
}

func psHasExtractedPolystrataFiles(outDir string) bool {
	if psIsRegularNonSymlink(filepath.Join(outDir, "setup.py")) && psIsRegularNonSymlink(filepath.Join(outDir, "serve", "server.py")) {
		return true
	}
	term := filepath.Join(outDir, "terminal")
	return !psIsLinkedPath(term) && psIsDirPath(term) &&
		psIsRegularNonSymlink(filepath.Join(term, "setup.py")) &&
		psIsRegularNonSymlink(filepath.Join(term, "serve", "server.py"))
}

func psReadPolystrataReceipt(outDir string) map[string]any {
	p := filepath.Join(outDir, RuntimeReceiptName)
	if !psIsRegularNonSymlink(p) {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil
	}
	m, ok := val.(map[string]any)
	if !ok || m["definition"] != PolystrataRuntimeReceiptDef {
		return nil
	}
	if _, ok1 := m["source"].(string); !ok1 {
		return nil
	}
	if _, ok2 := m["archive_sha256"].(string); !ok2 {
		return nil
	}
	return m
}

func psTryReusePolystrataRuntime(outDir, sourceID, expectedDigest string, requireReceipt bool, emitter *ProgressEmitter) (bool, error) {
	if !psExistsLstat(outDir) {
		return false, nil
	}
	if psIsLinkedPath(outDir) || !psIsDirPath(outDir) {
		return false, NewPrepError("output_exists", 2, nil)
	}
	receipt := psReadPolystrataReceipt(outDir)
	if receipt == nil {
		if requireReceipt {
			return false, NewPrepError("output_exists", 2, nil)
		}
		return false, nil
	}
	if !psHasExtractedPolystrataFiles(outDir) || receipt["source"] != sourceID {
		return false, NewPrepError("output_exists", 2, nil)
	}
	if expectedDigest != "" && receipt["archive_sha256"] != expectedDigest {
		return false, NewPrepError("engine_checksum_mismatch", 2, FailureDetails("verify", "engine_checksum_mismatch"))
	}
	s2, st, pct := 2, 4, 100.0
	emitter.Emit("downloading_runtime", 0, nil, &s2, &st, &pct, "reusing extracted runtime", true)
	return true, nil
}

func psExtractAndPublishPolystrata(ctx context.Context, archivePath, outDir, kind, sourceID, archiveSHA, stagingDir string) error {
	if err := psContextErr(ctx); err != nil {
		return err
	}
	if psExistsLstat(outDir) {
		return NewPrepError("output_exists", 2, nil)
	}
	extracted := filepath.Join(stagingDir, "extracted")
	stripFn := func(names []string) string { return psStripSingleRoot(names, "setup.py", "terminal/setup.py") }
	isReserved := func(n string) bool { return psPolystrataReservedNames[strings.ToLower(n)] }
	validate := func(entries map[string]bool) error {
		if !psHasPolystrataArchiveLayout(entries) {
			return NewPrepError("polystrata_runtime_invalid", 2, nil)
		}
		return nil
	}
	var err error
	if kind == "tar_gz" {
		err = psExtractSafeTar(ctx, archivePath, extracted, stripFn, isReserved, validate, nil)
	} else {
		err = psExtractSafeZip(ctx, archivePath, extracted, stripFn, isReserved, validate, nil)
	}
	if err != nil {
		return err
	}
	if err := psContextErr(ctx); err != nil {
		return err
	}
	raw, err := psMarshalIndentedJSON(map[string]any{
		"definition": PolystrataRuntimeReceiptDef, "source": sourceID, "archive_sha256": archiveSHA,
	})
	if err != nil {
		return diskErr(err)
	}
	if err := os.WriteFile(filepath.Join(extracted, RuntimeReceiptName), raw, 0o600); err != nil {
		return diskErr(err)
	}
	if err := psContextErr(ctx); err != nil {
		return err
	}
	return PublishStagedDirectory(extracted, outDir)
}

func psAcquirePolystrataRuntimeTree(
	ctx context.Context, outDir string, remote *EngineSource, localArchive, kind, expectedSHA string,
	resume bool, timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter,
) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(outDir), 0o755); err != nil {
		return false, diskErr(err)
	}
	sourceID := "local:" + localArchive
	if remote != nil {
		sourceID = remote.URL
	}
	if localArchive != "" {
		staging, err := os.MkdirTemp(filepath.Dir(outDir), ".polystrata-prepare-")
		if err != nil {
			return false, diskErr(err)
		}
		defer os.RemoveAll(staging)
		stagedArchive, localSize, localDigest, err := psStageArchiveFile(
			ctx, staging, nil, localArchive, expectedSHA, timeout, proxyOrigin, client, emitter,
			"downloading_runtime", 2, 4, "", "", nil,
		)
		if err != nil {
			return false, err
		}
		if resume {
			if reused, rErr := psTryReusePolystrataRuntime(outDir, sourceID, localDigest, true, emitter); rErr != nil || reused {
				return reused, rErr
			}
		}
		if err := psContextErr(ctx); err != nil {
			return false, err
		}
		s2, st, pct := 2, 4, 100.0
		emitter.Emit("downloading_runtime", localSize, &localSize, &s2, &st, &pct, "extracting local archive", true)
		return false, psExtractAndPublishPolystrata(ctx, stagedArchive, outDir, kind, sourceID, localDigest, staging)
	}
	if resume {
		if reused, rErr := psTryReusePolystrataRuntime(outDir, sourceID, expectedSHA, false, emitter); rErr != nil || reused {
			return reused, rErr
		}
	}
	s2, st := 2, 4
	emitter.Emit("downloading_runtime", 0, nil, &s2, &st, nil, "downloading PolyStrata runtime", true)
	staging, err := os.MkdirTemp(filepath.Dir(outDir), ".polystrata-prepare-")
	if err != nil {
		return false, diskErr(err)
	}
	defer os.RemoveAll(staging)
	archivePath := filepath.Join(staging, remote.Filename)
	var archiveDigest string
	var size int64
	if resume {
		partName := remote.Filename + ".part"
		partDir, oErr := openOutputDirectoryChecked(outDir, true, map[string]bool{partName: true}, map[string]bool{
			"setup.py": true, "polystrata.py": true, InstallationFileName: true, RuntimeReceiptName: true,
		})
		if oErr != nil {
			return false, oErr
		}
		dlRes, dErr := DownloadFile(ctx, DownloadFileOptions{
			URL: remote.URL, DestPath: filepath.Join(partDir, partName), ExpectedSHA256: expectedSHA,
			ProxyOrigin: proxyOrigin, Resume: true, Timeout: timeout, Stage: "downloading_runtime",
			VerifyStage: "downloading_runtime", Detail: "downloading PolyStrata runtime",
			Step: &s2, StepTotal: &st, Emitter: emitter, Client: client,
			IncompleteReason: "engine_acquire_incomplete", ChecksumMismatchReason: "engine_checksum_mismatch",
		})
		if dErr != nil {
			var pe *PreparationError
			if errors.As(dErr, &pe) && pe.Reason == "engine_checksum_mismatch" {
				_ = os.Remove(partDir)
			}
			return false, dErr
		}
		if err := os.Rename(filepath.Join(partDir, partName), archivePath); err != nil {
			return false, diskErr(err)
		}
		_ = os.Remove(partDir)
		size, archiveDigest = dlRes.Bytes, dlRes.SHA256
	} else {
		_, size, archiveDigest, err = psStageArchiveFile(
			ctx, staging, remote, "", expectedSHA, timeout, proxyOrigin, client, emitter,
			"downloading_runtime", 2, 4, "downloading PolyStrata runtime", "", nil,
		)
		if err != nil {
			return false, err
		}
	}
	if err := psContextErr(ctx); err != nil {
		return false, err
	}
	pct := 100.0
	emitter.Emit("downloading_runtime", size, &size, &s2, &st, &pct, "extracting PolyStrata runtime", true)
	return false, psExtractAndPublishPolystrata(ctx, archivePath, outDir, kind, sourceID, archiveDigest, staging)
}
