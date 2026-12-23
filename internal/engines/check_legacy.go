package engines

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"inferyard/internal/config"
	embeddeddata "inferyard/internal/embedded/data"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

const versionQueryTimeout = 60 * time.Second

var ineligibleReasons = map[string]bool{
	"invalid_library_manifest":                            true,
	"unsupported_engine_build_requires_adapter_validation": true,
	"unsupported_runtime_profile":                         true,
	"runtime_receipt_invalid":                             true,
	"runtime_profile_mismatch":                            true,
	"runtime_asset_mismatch":                              true,
}

type preparationError struct {
	reason  string
	code    int
	details map[string]any
}

func (e *preparationError) Error() string { return e.reason }

type versionOutput struct {
	stdout string
	stderr string
}

type versionCacheKey struct {
	resolved, parent, pattern string
	dev, ino                  uint64
	size, mtimeNS             int64
}

var (
	versionCacheMu    sync.Mutex
	versionCacheOrder []versionCacheKey
	versionCacheMap   = map[versionCacheKey]versionOutput{}
)

type legacyEnv struct {
	platformFn      func() (string, string)
	runVersion      func(ctx context.Context, engine string, timeout time.Duration) (versionOutput, error)
	profileBytesFn  func(name string) ([]byte, error)
	useVersionCache bool
	versionTimeout  time.Duration
}

func defaultLegacyEnv() legacyEnv {
	return legacyEnv{
		platformFn:      currentPlatform,
		runVersion:      runEngineVersionSubprocess,
		profileBytesFn:  func(name string) ([]byte, error) { return fs.ReadFile(embeddeddata.FS(), "community/profile/"+name+".json") },
		useVersionCache: true,
		versionTimeout:  versionQueryTimeout,
	}
}

func checkLegacyWithEnv(ctx context.Context, opts CheckOptions, env legacyEnv) (*CheckExecution, error) {
	if env.versionTimeout <= 0 {
		env.versionTimeout = versionQueryTimeout
	}
	res, err := verifyLegacy(ctx, opts, env)
	if err == nil {
		return checkedExecution(res), nil
	}
	if ctxCancelled(ctx) && errors.Is(err, context.Canceled) {
		return checkCancelledResult(), nil
	}
	var pe *preparationError
	if errors.As(err, &pe) {
		if pe.code == 2 && ineligibleReasons[pe.reason] {
			return checkedExecution(&EngineCheck{
				Eligible:        false,
				Reason:          strPtr(pe.reason),
				ExpectedRelease: Release,
			}), nil
		}
		status := "error"
		if pe.code == 2 {
			status = "blocked"
		}
		return &CheckExecution{
			ExitCode:     pe.code,
			Status:       status,
			Completeness: "incomplete",
			Limitations:  []string{pe.reason},
			Details:      pe.details,
		}, nil
	}
	return &CheckExecution{
		ExitCode:     4,
		Status:       "error",
		Completeness: "incomplete",
		Limitations:  []string{"io_error"},
	}, nil
}

func verifyLegacy(ctx context.Context, opts CheckOptions, env legacyEnv) (*EngineCheck, error) {
	sys, arch := env.platformFn()
	if !((sys == "Darwin" && arch == "arm64") || (sys == "Windows" && arch == "x64")) {
		return nil, &preparationError{reason: "unsupported_platform", code: 2}
	}
	if (sys == "Darwin" && (opts.EnginePath == "" || opts.RuntimeReceiptPath != "")) ||
		(sys == "Windows" && (opts.RuntimeReceiptPath == "" || opts.EnginePath != "")) {
		return nil, &preparationError{reason: "invalid_input", code: 2}
	}
	if sys == "Darwin" {
		enginePath, err := inputFile(opts.EnginePath, true)
		if err != nil {
			return nil, err
		}
		fam, okFam := engine.InferFamilyFromBinary(opts.EnginePath)
		if !okFam {
			fam, okFam = engine.InferFamilyFromBinary(enginePath)
		}
		if okFam {
			if hw, okHW := engine.HardwareOf(fam); okHW && hw.AppleSiliconOnly {
				ver, err := queryVersion(ctx, enginePath, splashVersionRe, env)
				if err != nil {
					return nil, err
				}
				relVer, okVer := ParseSplashVersion(ver.stdout + "\n" + ver.stderr)
				if !okVer {
					return nil, &preparationError{reason: "unsupported_engine_build_requires_adapter_validation", code: 2}
				}
				return &EngineCheck{
					Eligible:        true,
					ReportedVersion: strPtr(reportedVersionLine(ver)),
					ExpectedRelease: relVer,
					Modes:           &EngineCheckModes{CPU: false, Metal: true},
				}, nil
			}
		}
		libMap, err := collectLibraries(ctx, enginePath, []string{"*.dylib"})
		if err != nil {
			return nil, err
		}
		if len(libMap) <= 1 {
			return nil, &preparationError{reason: "invalid_library_manifest", code: 2}
		}
		ver, err := queryVersion(ctx, enginePath, llamaServerVersionRe, env)
		if err != nil {
			return nil, err
		}
		expectedRelease, err := resolveLlamaServerRelease(ver)
		if err != nil {
			return nil, err
		}
		_, hasMetal := libMap["libggml-metal.dylib"]
		return &EngineCheck{
			Eligible:        true,
			ReportedVersion: strPtr(reportedVersionLine(ver)),
			ExpectedRelease: expectedRelease,
			Modes:           &EngineCheckModes{CPU: true, Metal: hasMetal},
		}, nil
	}
	receiptInput, err := inputFile(opts.RuntimeReceiptPath, false)
	if err != nil {
		return nil, err
	}
	profile, enginePath, err := verifyReceipt(receiptInput, env)
	if err != nil {
		return nil, err
	}
	ver, err := queryVersion(ctx, enginePath, versionPatternRe, env)
	if err != nil {
		return nil, err
	}
	return &EngineCheck{
		Eligible:        true,
		ReportedVersion: strPtr(reportedVersionLine(ver)),
		ExpectedRelease: profile.engineRelease,
		Mode:            strPtr(profile.mode),
	}, nil
}

func isInputMissingErr(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EISDIR)
}

func isNotExistOrLoop(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) ||
		strings.Contains(err.Error(), "too many levels of symbolic links")
}

func inputFile(rawPath string, resolve bool) (string, error) {
	resolved, err := evidence.ResolvePathStrict(rawPath)
	if err != nil {
		if isInputMissingErr(err) {
			return "", &preparationError{reason: "invalid_input", code: 2}
		}
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if isInputMissingErr(err) {
			return "", &preparationError{reason: "invalid_input", code: 2}
		}
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", &preparationError{reason: "invalid_input", code: 2}
	}
	if resolve {
		return resolved, nil
	}
	return rawPath, nil
}

func collectLibraries(ctx context.Context, enginePath string, patterns []string) (map[string]string, error) {
	resolvedEngine, err := evidence.ResolvePathStrict(enginePath)
	if err != nil {
		return nil, err
	}
	engineID, err := config.HashFileCached(ctx, resolvedEngine, "")
	if err != nil {
		return nil, err
	}
	engineName := filepath.Base(resolvedEngine)
	engineDir := filepath.Dir(resolvedEngine)
	result := map[string]string{engineName: engineID.SHA256}
	names := map[string]bool{caseFold(engineName): true}

	entries, err := os.ReadDir(engineDir)
	if err != nil {
		return nil, err
	}
	matched := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		for _, pat := range patterns {
			if ok, _ := filepath.Match(pat, name); ok {
				matched = append(matched, name)
				break
			}
		}
	}
	sort.Strings(matched)
	for _, name := range matched {
		full := filepath.Join(engineDir, name)
		resolved, err := evidence.ResolvePathStrict(full)
		if err != nil {
			if isNotExistOrLoop(err) {
				return nil, &preparationError{reason: "invalid_library_manifest", code: 2}
			}
			return nil, err
		}
		info, err := os.Stat(resolved)
		if err != nil {
			if isNotExistOrLoop(err) {
				return nil, &preparationError{reason: "invalid_library_manifest", code: 2}
			}
			return nil, err
		}
		folded := caseFold(name)
		if !fileio.IsWithinRoot(resolved, engineDir) || !info.Mode().IsRegular() || names[folded] {
			return nil, &preparationError{reason: "invalid_library_manifest", code: 2}
		}
		names[folded] = true
		id, err := config.HashFileCached(ctx, full, "")
		if err != nil {
			return nil, err
		}
		result[name] = id.SHA256
	}
	return result, nil
}

func queryVersion(ctx context.Context, engine string, pattern *regexp.Regexp, env legacyEnv) (versionOutput, error) {
	var cacheKey versionCacheKey
	hasCacheKey := false
	if env.useVersionCache {
		if dev, ino, size, mtimeNS, ok := fileio.StatInodeMeta(engine); ok {
			if resExe, err1 := evidence.ResolvePathStrict(engine); err1 == nil {
				if resParent, err2 := evidence.ResolvePathStrict(filepath.Dir(engine)); err2 == nil {
					cacheKey = versionCacheKey{
						resolved: resExe, parent: resParent, pattern: pattern.String(),
						dev: dev, ino: ino, size: size, mtimeNS: mtimeNS,
					}
					hasCacheKey = true
					versionCacheMu.Lock()
					cached, found := versionCacheMap[cacheKey]
					versionCacheMu.Unlock()
					if found {
						return cached, nil
					}
				}
			}
		}
	}
	out, err := env.runVersion(ctx, engine, env.versionTimeout)
	if err != nil {
		return versionOutput{}, err
	}
	if !pattern.MatchString(out.stdout + out.stderr) {
		return versionOutput{}, &preparationError{reason: "unsupported_engine_build_requires_adapter_validation", code: 2}
	}
	if hasCacheKey {
		versionCacheMu.Lock()
		if _, exists := versionCacheMap[cacheKey]; !exists {
			versionCacheOrder = append(versionCacheOrder, cacheKey)
			if len(versionCacheOrder) > 16 {
				delete(versionCacheMap, versionCacheOrder[0])
				versionCacheOrder = versionCacheOrder[1:]
			}
		}
		versionCacheMap[cacheKey] = out
		versionCacheMu.Unlock()
	}
	return out, nil
}

func runEngineVersionSubprocess(ctx context.Context, engine string, timeout time.Duration) (versionOutput, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, engine, "--version")
	cmd.Dir = filepath.Dir(engine)
	cmd.WaitDelay = 200 * time.Millisecond
	proctree.ApplyNoWindow(cmd)
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdoutBuf, &stderrBuf

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return versionOutput{}, ctx.Err()
		}
		var details map[string]any
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			details = map[string]any{"exit_code": nil, "timed_out": true}
		} else if exitErr := (*exec.ExitError)(nil); errors.As(err, &exitErr) {
			details = map[string]any{"exit_code": exitErr.ExitCode()}
		} else {
			return versionOutput{}, err
		}
		if tail := redaction.SanitizeBytes(stderrBuf.Bytes(), 512, false); tail != "" {
			details["stderr_tail"] = tail
		}
		return versionOutput{}, &preparationError{reason: "engine_version_query_failed", code: 4, details: details}
	}
	return versionOutput{
		stdout: strings.ToValidUTF8(stdoutBuf.String(), "\ufffd"),
		stderr: strings.ToValidUTF8(stderrBuf.String(), "\ufffd"),
	}, nil
}

func reportedVersionLine(ver versionOutput) string {
	for _, raw := range []string{ver.stdout, ver.stderr} {
		norm := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
		for _, line := range strings.Split(norm, "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// ParseSplashVersion parses a `Splash <version>` output string (e.g., "Splash 1.9.1").
func ParseSplashVersion(output string) (string, bool) {
	if m := splashVersionRe.FindStringSubmatch(output); len(m) >= 2 {
		return strings.TrimSpace(m[1]), true
	}
	return "", false
}

func resolveLlamaServerRelease(ver versionOutput) (string, error) {
	if versionPatternRe.MatchString(ver.stdout + ver.stderr) {
		return Release, nil
	}
	text := ver.stdout + "\n" + ver.stderr
	if m := prismReleaseRe.FindStringSubmatch(text); m != nil {
		return m[1], nil
	}
	for _, re := range []*regexp.Regexp{upstreamVersionRe, buildCommitRe} {
		if m := re.FindStringSubmatch(text); m != nil {
			return "b" + m[1] + "-" + m[2], nil
		}
	}
	if m := buildTagRe.FindStringSubmatch(text); m != nil {
		return m[1], nil
	}
	return "", &preparationError{reason: "unsupported_engine_build_requires_adapter_validation", code: 2}
}
