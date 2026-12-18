package engines

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"inferyard/internal/config"
	embeddeddata "inferyard/internal/embedded/data"
	"inferyard/internal/evidence"
)

const versionQueryTimeout = 30 * time.Second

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
		profileBytesFn:  readEmbeddedProfileBytes,
		useVersionCache: true,
		versionTimeout:  versionQueryTimeout,
	}
}

func readEmbeddedProfileBytes(name string) ([]byte, error) {
	return fs.ReadFile(embeddeddata.FS(), "community/profile/"+name+".json")
}

func checkLegacyWithEnv(ctx context.Context, opts CheckOptions, env legacyEnv) (*CheckExecution, error) {
	if env.versionTimeout <= 0 {
		env.versionTimeout = versionQueryTimeout
	}
	details, err := verifyLegacy(ctx, opts, env)
	if err == nil {
		execRes := &CheckExecution{
			ExitCode:     0,
			Status:       "checked",
			Completeness: "complete",
			Limitations:  []string{},
			Details:      details,
		}
		if typed, tErr := checkResultFromMap(details); tErr == nil {
			execRes.Result = &typed
		}
		return execRes, nil
	}
	if ctx != nil && ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return checkCancelledResult(), nil
	}
	var pe *preparationError
	if errors.As(err, &pe) {
		if pe.code == 2 && ineligibleReasons[pe.reason] {
			reason := pe.reason
			return &CheckExecution{
				ExitCode:     0,
				Status:       "checked",
				Completeness: "complete",
				Limitations:  []string{},
				Details: map[string]any{
					"eligible":         false,
					"reason":           reason,
					"reported_version": nil,
					"expected_release": Release,
					"modes":            nil,
					"mode":             nil,
				},
				Result: &EngineCheck{
					Eligible:        false,
					Reason:          &reason,
					ExpectedRelease: Release,
					Limitations:     []string{},
					Status:          "checked",
				},
			}, nil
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
		Details:      nil,
	}, nil
}

func verifyLegacy(ctx context.Context, opts CheckOptions, env legacyEnv) (map[string]any, error) {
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
		return map[string]any{
			"eligible":         true,
			"reason":           nil,
			"reported_version": reportedVersionLine(ver),
			"expected_release": expectedRelease,
			"modes":            map[string]any{"cpu": true, "metal": hasMetal},
			"mode":             nil,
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
	return map[string]any{
		"eligible":         true,
		"reason":           nil,
		"reported_version": reportedVersionLine(ver),
		"expected_release": profile.engineRelease,
		"modes":            nil,
		"mode":             profile.mode,
	}, nil
}

func isInputMissingErr(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EISDIR)
}

func isNotExistOrLoop(err error) bool {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) {
		return true
	}
	return strings.Contains(err.Error(), "too many levels of symbolic links")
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
		if !isWithinDir(resolved, engineDir) || !info.Mode().IsRegular() || names[folded] {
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
