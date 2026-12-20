package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/enginekit/fsutil"
	"inferyard/internal/evidence"
)

// Engine-agnostic managed installation filenames and reserved staging names.
const (
	SetupLogName         = ".inferyard-setup.log"
	InstallationFileName = "installation.json"
	RuntimeReceiptName   = ".inferyard-runtime.json"
	ConfigDirName        = ".inferyard-config"
)

var managedReservedNames = map[string]bool{
	strings.ToLower(SetupLogName):         true,
	strings.ToLower(InstallationFileName): true,
	strings.ToLower(RuntimeReceiptName):   true,
	strings.ToLower(ConfigDirName):        true,
}

func managedDefaultDataPath(explicit, fallback string) string {
	if explicit == "" {
		return fallback
	}
	if exp, err := expandUserPath(explicit); err == nil {
		if abs, aErr := evidence.AbsolutePreserveLinks(exp); aErr == nil {
			return abs
		}
	}
	return explicit
}

func managedArchiveKind(filename string, strict bool) (string, error) {
	low := strings.ToLower(filename)
	if strings.HasSuffix(low, ".zip") {
		return "zip", nil
	}
	if strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz") || !strict {
		return "tar_gz", nil
	}
	return "", NewPrepError("invalid_engine_source", 2, nil)
}

func managedResolveArchiveSource(source, defaultURL string, strictKind bool) (*EngineSource, string, string, error) {
	raw := firstNonEmpty(source, defaultURL)
	if strings.TrimSpace(raw) == "" {
		return nil, "", "", NewPrepError("invalid_engine_source", 2, nil)
	}
	if strings.Contains(raw, "://") {
		parsed, err := ParseEngineSource(raw)
		if err != nil {
			return nil, "", "", err
		}
		kind, err := managedArchiveKind(parsed.Filename, strictKind)
		return &parsed, "", kind, err
	}
	expanded, err := expandUserPath(raw)
	if err != nil || !fsutil.IsRegularFile(expanded) {
		return nil, "", "", NewPrepError("invalid_engine_source", 2, nil)
	}
	resolved, err := evidence.ResolvePathStrict(expanded)
	if err != nil {
		return nil, "", "", NewPrepError("invalid_engine_source", 2, nil)
	}
	kind, err := managedArchiveKind(filepath.Base(resolved), strictKind)
	return nil, resolved, kind, err
}

func managedStageArchiveFile(
	ctx context.Context, stagingDir string, remote *EngineSource, localPath, expectedSHA string,
	timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter,
	stage string, step, stepTotal int, dlDetail, localDetail string, localReported *int64,
) (string, int64, string, error) {
	return managedStageArchiveFileWithDigest(
		ctx, stagingDir, remote, localPath, expectedSHA, "", 0,
		timeout, proxyOrigin, client, emitter,
		stage, step, stepTotal, dlDetail, localDetail, localReported,
	)
}

func managedStageArchiveFileWithDigest(
	ctx context.Context, stagingDir string, remote *EngineSource, localPath, expectedSHA, knownDigest string, knownSize int64,
	timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter,
	stage string, step, stepTotal int, dlDetail, localDetail string, localReported *int64,
) (string, int64, string, error) {
	if localPath != "" {
		var (
			size   int64
			digest string
			err    error
		)
		if knownDigest != "" && knownSize > 0 {
			if info, sErr := os.Lstat(localPath); sErr == nil && !isSymlinkOrNonRegular(info) && info.Size() == knownSize {
				size, digest = knownSize, knownDigest
			}
		}
		if digest == "" {
			size, digest, err = hashRegularFile(localPath)
			if err != nil {
				return "", 0, "", diskErr(err)
			}
		}
		if expectedSHA != "" && digest != expectedSHA {
			return "", 0, "", NewPrepError("engine_checksum_mismatch", 2, FailureDetails("verify", "engine_checksum_mismatch"))
		}
		if localDetail != "" && emitter != nil {
			rep := size
			if localReported != nil {
				rep = *localReported
			}
			pct := 100.0
			emitter.Emit(stage, rep, &rep, &step, &stepTotal, &pct, localDetail, true)
		}
		return localPath, size, digest, nil
	}
	dst := filepath.Join(stagingDir, remote.Filename)
	res, err := DownloadFile(ctx, DownloadFileOptions{
		URL: remote.URL, DestPath: dst, ExpectedSHA256: expectedSHA, ProxyOrigin: proxyOrigin,
		Timeout: timeout, Stage: stage, VerifyStage: stage, Detail: dlDetail,
		Step: &step, StepTotal: &stepTotal, Emitter: emitter, Client: client,
		IncompleteReason: "engine_acquire_incomplete", ChecksumMismatchReason: "engine_checksum_mismatch",
	})
	if err != nil {
		return "", 0, "", err
	}
	return dst, res.Bytes, res.SHA256, nil
}

func managedMarshalIndentedJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func managedWriteInstallationFile(target string, payload map[string]any, resume bool) (string, error) {
	validated, err := config.ValidateInstallationDeclaration(payload)
	if err != nil {
		return "", NewPrepError(err.Error(), 2, nil)
	}
	absTarget, err := evidence.AbsolutePreserveLinks(target)
	if err != nil {
		return "", diskErr(err)
	}
	if fsutil.ExistsLstat(absTarget) && (!resume || !fsutil.IsRegularNonSymlink(absTarget)) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	parent, err := evidence.ResolvePath(filepath.Dir(absTarget))
	if err != nil {
		return "", diskErr(err)
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", diskErr(err)
	}
	parentStrict, err := evidence.ResolvePathStrict(parent)
	if err != nil {
		return "", diskErr(err)
	}
	finalPath := filepath.Join(parentStrict, filepath.Base(absTarget))
	raw, err := managedMarshalIndentedJSON(validated)
	if err != nil {
		return "", diskErr(err)
	}
	if err := evidence.AtomicBytesWithOverwrite(finalPath, raw, resume); err != nil {
		if !resume && fsutil.ExistsLstat(finalPath) {
			return "", NewPrepError("output_exists", 2, nil)
		}
		return "", diskErr(err)
	}
	if res, rErr := evidence.ResolvePathStrict(finalPath); rErr == nil {
		return res, nil
	}
	return finalPath, nil
}

func managedDiskBlocker(code string, free, required int64, message string) map[string]any {
	return map[string]any{
		"code":           code,
		"message":        message,
		"fix_command":    nil,
		"required_bytes": required,
		"free_bytes":     free,
	}
}

func managedRaisePreflightBlockers(blockers []map[string]any) error {
	if len(blockers) == 0 {
		return nil
	}
	primary, _ := blockers[0]["code"].(string)
	return NewPrepError(primary, 2, map[string]any{
		"stage": "preflight", "failure_stage": "preflight", "failure_cause": primary, "blockers": blockers,
	})
}

func managedResolveOutputPath(outDir string, resume bool, rejectWithin []string, stage string, createParent, rejectNonEmpty, allowExistingDir bool) (string, error) {
	return psResolveOutputPath(outDir, resume, rejectWithin, stage, createParent, rejectNonEmpty, allowExistingDir)
}

func managedDiskFreeBytes(p string, fn func(string) (int64, error)) (int64, bool) {
	return psDiskFreeBytes(p, fn)
}

func managedPickVenvPython(venvDir, systemPython, system string) string {
	return psPickVenvPython(venvDir, systemPython, system)
}

func managedStripSingleRoot(names []string, requireAny ...string) string {
	return psStripSingleRoot(names, requireAny...)
}

func managedExtractSafeTar(ctx context.Context, archivePath, outDir string, stripFn func([]string) string, isReserved func(string) bool, validate func(map[string]bool) error, forceExec map[string]bool) error {
	return psExtractSafeTar(ctx, archivePath, outDir, stripFn, isReserved, validate, forceExec)
}

func managedExtractSafeZip(ctx context.Context, archivePath, outDir string, stripFn func([]string) string, isReserved func(string) bool, validate func(map[string]bool) error, forceExec map[string]bool) error {
	return psExtractSafeZip(ctx, archivePath, outDir, stripFn, isReserved, validate, forceExec)
}

func managedBuildInstallationDecl(family, executable, workingDir, dataDir string, runtimeRoots []string) (map[string]any, error) {
	if !filepath.IsAbs(executable) || !filepath.IsAbs(workingDir) {
		return nil, &evidence.PreflightError{Code: "local_engine_absolute_path_required"}
	}
	if !fsutil.IsRegularFile(executable) {
		return nil, &evidence.PreflightError{Code: "local_engine_executable_invalid"}
	}
	parentRes, err := evidence.ResolvePathStrict(filepath.Dir(executable))
	if err != nil {
		return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
	}
	cwdRes, err := evidence.ResolvePathStrict(workingDir)
	if err != nil || !fsutil.IsDir(cwdRes) {
		return nil, &evidence.PreflightError{Code: "local_engine_cwd_invalid"}
	}
	rootsAny := make([]any, len(runtimeRoots))
	for i, r := range runtimeRoots {
		rootsAny[i] = r
	}
	payload := map[string]any{
		"schema_version":    int64(evidence.SchemaVersion),
		"definition":        "local-engine-installation.v1",
		"family":            family,
		"executable":        filepath.Clean(filepath.Join(parentRes, filepath.Base(executable))),
		"working_directory": cwdRes,
		"runtime_roots":     rootsAny,
		"environment":       map[string]any{},
	}
	if dataDir != "" {
		if !filepath.IsAbs(dataDir) {
			return nil, &evidence.PreflightError{Code: "local_engine_absolute_path_required"}
		}
		if !fsutil.IsDir(dataDir) {
			return nil, &evidence.PreflightError{Code: "local_engine_data_dir_invalid"}
		}
		payload["data_dir"] = filepath.Clean(dataDir)
	}
	return config.ValidateInstallationDeclaration(payload)
}

// Legacy ps* forwarding shims for PolyStrata files still using historical names.
var psPolystrataReservedNames = managedReservedNames

func psExistsLstat(p string) bool          { return fsutil.ExistsLstat(p) }
func psIsRegularFilePath(p string) bool    { return fsutil.IsRegularFile(p) }
func psIsDirPath(p string) bool            { return fsutil.IsDir(p) }
func psIsRegularNonSymlink(p string) bool  { return fsutil.IsRegularNonSymlink(p) }
func psIsWithinRoot(target, root string) bool { return fsutil.IsWithinRoot(target, root) }
func psDefaultDataPath(explicit, fallback string) string {
	return managedDefaultDataPath(explicit, fallback)
}
func psArchiveKind(filename string, strict bool) (string, error) {
	return managedArchiveKind(filename, strict)
}
func psResolveArchiveSource(source, defaultURL string, strictKind bool) (*EngineSource, string, string, error) {
	return managedResolveArchiveSource(source, defaultURL, strictKind)
}
func psStageArchiveFile(
	ctx context.Context, staging string, remote *EngineSource, localPath, expectedSHA string,
	timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter,
	stage string, stepIndex, totalSteps int, downloadDetail, localDetail string, expectedBytes *int64,
) (string, int64, string, error) {
	return managedStageArchiveFile(ctx, staging, remote, localPath, expectedSHA, timeout, proxyOrigin, client, emitter, stage, stepIndex, totalSteps, downloadDetail, localDetail, expectedBytes)
}
func psStageArchiveFileWithDigest(
	ctx context.Context, staging string, remote *EngineSource, localPath, expectedSHA, knownLocalDigest string,
	knownLocalSize int64, timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter,
	stage string, stepIndex, totalSteps int, downloadDetail, localDetail string, expectedBytes *int64,
) (string, int64, string, error) {
	return managedStageArchiveFileWithDigest(ctx, staging, remote, localPath, expectedSHA, knownLocalDigest, knownLocalSize, timeout, proxyOrigin, client, emitter, stage, stepIndex, totalSteps, downloadDetail, localDetail, expectedBytes)
}
func psMarshalIndentedJSON(v any) ([]byte, error) { return managedMarshalIndentedJSON(v) }
func psWriteInstallationFile(target string, payload map[string]any, resume bool) (string, error) {
	return managedWriteInstallationFile(target, payload, resume)
}
