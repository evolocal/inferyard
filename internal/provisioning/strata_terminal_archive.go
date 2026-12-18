package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const (
	StrataPinnedRelease            = "v0.2.26"
	StrataPinnedFeed               = "https://github.com/Niko1221/Strata/releases/download/v0.2.26"
	StrataRuntimeReceiptDefinition = "strata-runtime.v1"
	StrataMinDiskHeadroom    int64 = 2 * 1024 * 1024 * 1024

	PolystrataPinnedTag                = "v0.2.20-poly.5"
	PolystrataPinnedCommit             = "d62dfacbe185dfbb447e79c5fb1091ae189afc64"
	DefaultPolystrataSourceURL         = "https://github.com/simplexai-labs/PolyStrata/archive/d62dfacbe185dfbb447e79c5fb1091ae189afc64.tar.gz"
	DefaultPolystrataSourceBytes int64 = 50443059
	DefaultPolystrataSourceSHA256      = "7618eb62d56daec9b3d4d41155d5e5c1f90f0b3278616e3cc18a38d87c753dbf"
	PolystrataRuntimeReceiptDef        = "polystrata-runtime.v1"
	SetupLogName                       = ".inferyard-setup.log"
	InstallationFileName               = "installation.json"
	RuntimeReceiptName                 = ".inferyard-runtime.json"
	ConfigDirName                      = ".inferyard-config"

	strataSignCheckTimeout = 120 * time.Second
	strataEnsureShapePy    = "import sys\nfrom strata_control import shape_engine\nexe = shape_engine.ensure(sys.argv[1], sys.argv[2], components=sys.argv[3], emit=lambda message: None)\nprint(exe or '')\n"
)

var psPolystrataReservedNames = map[string]bool{
	strings.ToLower(SetupLogName):         true,
	strings.ToLower(InstallationFileName): true,
	strings.ToLower(RuntimeReceiptName):   true,
	strings.ToLower(ConfigDirName):        true,
}

func psExistsLstat(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func psIsRegularFilePath(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func psIsDirPath(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func psIsRegularNonSymlink(p string) bool {
	return !psIsLinkedPath(p) && psIsRegularFilePath(p)
}

func psIsWithinRoot(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

func psDefaultDataPath(explicit, fallback string) string {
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

func psArchiveKind(filename string, strict bool) (string, error) {
	low := strings.ToLower(filename)
	if strings.HasSuffix(low, ".zip") {
		return "zip", nil
	}
	if strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz") || !strict {
		return "tar_gz", nil
	}
	return "", NewPrepError("invalid_engine_source", 2, nil)
}

func psResolveArchiveSource(source, defaultURL string, strictKind bool) (*EngineSource, string, string, error) {
	raw := firstNonEmpty(source, defaultURL)
	if strings.TrimSpace(raw) == "" {
		return nil, "", "", NewPrepError("invalid_engine_source", 2, nil)
	}
	if strings.Contains(raw, "://") {
		parsed, err := ParseEngineSource(raw)
		if err != nil {
			return nil, "", "", err
		}
		kind, err := psArchiveKind(parsed.Filename, strictKind)
		return &parsed, "", kind, err
	}
	expanded, err := expandUserPath(raw)
	if err != nil || !psIsRegularFilePath(expanded) {
		return nil, "", "", NewPrepError("invalid_engine_source", 2, nil)
	}
	resolved, err := evidence.ResolvePathStrict(expanded)
	if err != nil {
		return nil, "", "", NewPrepError("invalid_engine_source", 2, nil)
	}
	kind, err := psArchiveKind(filepath.Base(resolved), strictKind)
	return nil, resolved, kind, err
}

func psStageArchiveFile(
	ctx context.Context, stagingDir string, remote *EngineSource, localPath, expectedSHA string,
	timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter,
	stage string, step, stepTotal int, dlDetail, localDetail string, localReported *int64,
) (string, int64, string, error) {
	return psStageArchiveFileWithDigest(
		ctx, stagingDir, remote, localPath, expectedSHA, "", 0,
		timeout, proxyOrigin, client, emitter,
		stage, step, stepTotal, dlDetail, localDetail, localReported,
	)
}

func psStageArchiveFileWithDigest(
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

func strataReadReceipt(outPath string) map[string]any {
	p := filepath.Join(outPath, RuntimeReceiptName)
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
	if m, ok := val.(map[string]any); ok && m["definition"] == StrataRuntimeReceiptDefinition {
		return m
	}
	return nil
}

func strataErr(stage, reason, outputText string) *PreparationError {
	details := FailureDetails(stage, reason)
	if clean := SanitizePolystrataLogLine(strings.TrimSpace(outputText)); clean != "" {
		if len(clean) > 300 {
			clean = clean[len(clean)-300:]
		}
		details["detail"] = clean
	}
	return NewPrepError(reason, 2, details)
}

func strataCheckFeed(ctx context.Context, terminalPath, feedURL string, timeout time.Duration, proxyOrigin string, runner func(context.Context, []string) (int, string, error)) error {
	names := []string{"strata"}
	if psIsWindowsRuntime() {
		names = []string{"strata.cmd", "strata.exe", "strata"}
	}
	binary := ""
	for _, n := range names {
		if cand := filepath.Join(terminalPath, "bin", n); psIsRegularFilePath(cand) {
			binary = cand
			break
		}
	}
	if binary == "" {
		return strataErr("verifying", "strata_terminal_invalid", "")
	}
	cmdArgs := []string{binary, "update", "--check", "--no-engine", "--feed", feedURL}
	var rc int
	var outText string
	if runner != nil {
		var err error
		if rc, outText, err = runner(ctx, cmdArgs); err != nil {
			return strataErr("verifying", "strata_feed_check_failed", "")
		}
	} else {
		if err := psContextErr(ctx); err != nil {
			return err
		}
		cCtx, cancel := context.WithTimeout(ctx, min(timeout, strataSignCheckTimeout))
		defer cancel()
		cmd := exec.CommandContext(cCtx, cmdArgs[0], cmdArgs[1:]...)
		psConfigureProcGroup(cmd)
		cmd.Cancel = func() error {
			psTerminateProcessGroup(cmd, 0)
			return nil
		}
		cmd.WaitDelay = 200 * time.Millisecond
		env, err := ApplySubprocessProxyEnv(os.Environ(), proxyOrigin, feedURL)
		if err != nil {
			return err
		}
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if runErr := cmd.Run(); runErr != nil {
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) && cCtx.Err() == nil {
				rc = exitErr.ExitCode()
			} else {
				return strataErr("verifying", "strata_feed_check_failed", "")
			}
		}
		outText = firstNonEmpty(stderr.String(), stdout.String())
	}
	if rc != 0 {
		return strataErr("verifying", "strata_feed_signature_invalid", outText)
	}
	return nil
}

func strataInstallShapeEngine(ctx context.Context, outPath, terminalPath, pyExec, feedURL string, timeout time.Duration, proxyOrigin string) (string, error) {
	if err := psContextErr(ctx); err != nil {
		return "", err
	}
	components := filepath.Join(outPath, "components")
	if err := os.MkdirAll(components, 0o755); err != nil {
		return "", diskErr(err)
	}
	cCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cCtx, pyExec, "-c", strataEnsureShapePy, "q4_lite", feedURL, components)
	cmd.Dir = terminalPath
	psConfigureProcGroup(cmd)
	cmd.Cancel = func() error {
		psTerminateProcessGroup(cmd, 0)
		return nil
	}
	cmd.WaitDelay = 200 * time.Millisecond
	env, err := ApplySubprocessProxyEnv(os.Environ(), proxyOrigin, feedURL)
	if err != nil {
		return "", err
	}
	cmd.Env = append(env, "STRATA_COMPONENTS_DIR="+components, "PYTHONPATH="+terminalPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if runErr := cmd.Run(); runErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return "", ctx.Err()
		}
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) || cCtx.Err() != nil {
			return "", strataErr("setup_engine", "strata_engine_install_failed", "")
		}
		return "", strataErr("setup_engine", "strata_engine_install_failed", firstNonEmpty(stdout.String(), stderr.String()))
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	exe := strings.TrimSpace(lines[len(lines)-1])
	if exe == "" {
		return "", strataErr("setup_engine", "strata_engine_install_failed", firstNonEmpty(stdout.String(), stderr.String()))
	}
	resolved, err := evidence.ResolvePathStrict(exe)
	if err != nil {
		return "", strataErr("setup_engine", "strata_engine_install_failed", exe)
	}
	return filepath.Dir(resolved), nil
}

func strataLinkCurrent(outPath, termVer, system string) {
	if psIsWindowsRuntime() || system == "Windows" {
		return
	}
	link := filepath.Join(outPath, "terminal", "current")
	staged := filepath.Join(outPath, "terminal", ".current-"+strconv.Itoa(os.Getpid()))
	_ = os.Remove(staged)
	if os.Symlink(termVer, staged) == nil && os.Rename(staged, link) != nil {
		_ = os.Remove(staged)
	}
}

func strataWriteReceipt(path string, receipt map[string]any, overwrite bool) error {
	if psExistsLstat(path) && (psIsLinkedPath(path) || !overwrite) {
		return NewPrepError("output_exists", 2, nil)
	}
	raw, err := psMarshalIndentedJSON(receipt)
	if err != nil {
		return NewPrepError("io_error", 4, FailureDetails("disk_write", "io_error"))
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return NewPrepError("io_error", 4, FailureDetails("disk_write", "io_error"))
	}
	_ = os.Chmod(path, 0o600)
	return nil
}

func psMarshalIndentedJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func psWriteInstallationFile(target string, payload map[string]any, resume bool) (string, error) {
	validated, err := config.ValidateInstallationDeclaration(payload)
	if err != nil {
		return "", NewPrepError(err.Error(), 2, nil)
	}
	absTarget, err := evidence.AbsolutePreserveLinks(target)
	if err != nil {
		return "", diskErr(err)
	}
	if psExistsLstat(absTarget) && (!resume || !psIsRegularNonSymlink(absTarget)) {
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
	raw, err := psMarshalIndentedJSON(validated)
	if err != nil {
		return "", diskErr(err)
	}
	if err := evidence.AtomicBytesWithOverwrite(finalPath, raw, resume); err != nil {
		if !resume && psExistsLstat(finalPath) {
			return "", NewPrepError("output_exists", 2, nil)
		}
		return "", diskErr(err)
	}
	if res, rErr := evidence.ResolvePathStrict(finalPath); rErr == nil {
		return res, nil
	}
	return finalPath, nil
}
