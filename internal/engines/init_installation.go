package engines

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

var errOutputExists = errors.New("output_exists")

// InitInstallationOptions configures engine init-installation.
type InitInstallationOptions struct {
	Family           string
	Executable       string
	OutPath          string
	WorkingDirectory string
	RuntimeRoots     []string
	DataDir          string
}

// InitInstallationExecution holds the structured command result for engine init-installation.
type InitInstallationExecution struct {
	ExitCode     int
	Status       string
	Completeness string
	Limitations  []string
	Details      map[string]any
	Result       *InitInstallationResult
}

// InitInstallation builds, validates, conditionally freezes, and atomically writes a
// local-engine-installation.v1 declaration without overwriting an existing output path.
func InitInstallation(ctx context.Context, opts InitInstallationOptions) (*InitInstallationExecution, error) {
	if ctxCancelled(ctx) {
		return initIncomplete(130, "interrupted", "cancelled"), nil
	}
	if opts.Family == "" || opts.Executable == "" || opts.OutPath == "" {
		return initIncomplete(2, "blocked", "invalid_input"), nil
	}
	absOut, err := evidence.AbsolutePreserveLinks(opts.OutPath)
	if err != nil {
		return initIncomplete(4, "error", "io_error"), nil
	}
	if fileio.ExistsLstat(absOut) {
		return initIncomplete(2, "blocked", "output_exists"), nil
	}

	sys, _ := currentPlatform()
	declaration, err := buildInstallation(opts, sys)
	if err != nil {
		return mapInitError(ctx, err), nil
	}

	verified := false
	if _, _, platErr := config.CheckFamilyPlatform(opts.Family); platErr == nil {
		if _, _, freezeErr := config.FreezeInstallation(ctx, declaration); freezeErr != nil {
			return mapInitError(ctx, freezeErr), nil
		}
		verified = true
	}

	written, err := writeInstallation(opts.OutPath, declaration)
	if err != nil {
		return mapInitError(ctx, err), nil
	}
	fam, _ := declaration["family"].(string)
	var declRaw json.RawMessage
	if encoded, mErr := canonicaljson.Marshal(declaration, canonicaljson.Options{}); mErr == nil {
		declRaw = encoded
	}
	return &InitInstallationExecution{
		ExitCode:     0,
		Status:       "prepared",
		Completeness: "complete",
		Limitations:  []string{},
		Details: map[string]any{
			"definition":          initDefinition,
			"out":                 written,
			"family":              declaration["family"],
			"installation":        declaration,
			"verified":            verified,
			"model_requests_sent": 0,
		},
		Result: &InitInstallationResult{
			Definition:        initDefinition,
			Out:               written,
			Family:            fam,
			Installation:      declRaw,
			Verified:          verified,
			ModelRequestsSent: 0,
		},
	}, nil
}

func initIncomplete(code int, status, limitation string) *InitInstallationExecution {
	return &InitInstallationExecution{
		ExitCode: code, Status: status, Completeness: "incomplete", Limitations: []string{limitation},
	}
}

func mapInitError(ctx context.Context, err error) *InitInstallationExecution {
	if ctxCancelled(ctx) || errors.Is(err, context.Canceled) {
		return initIncomplete(130, "interrupted", "cancelled")
	}
	if errors.Is(err, errOutputExists) || errors.Is(err, os.ErrExist) {
		return initIncomplete(2, "blocked", "output_exists")
	}
	var pe *evidence.PreflightError
	if errors.As(err, &pe) {
		code, _, _ := strings.Cut(pe.Error(), ":")
		code = strings.TrimSpace(code)
		if !strings.HasPrefix(code, "local_engine_") && !strings.HasPrefix(code, "identity_") {
			code = "preflight_blocked"
		}
		return initIncomplete(2, "blocked", code)
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) {
		return initIncomplete(2, "blocked", "invalid_input")
	}
	return initIncomplete(4, "error", "io_error")
}

func requireAbsPath(raw, dirError string) (string, error) {
	if !filepath.IsAbs(raw) {
		return "", &evidence.PreflightError{Code: "local_engine_absolute_path_required"}
	}
	info, err := os.Stat(raw)
	if err != nil {
		return "", &evidence.PreflightError{Code: "local_engine_locator_missing"}
	}
	if dirError != "" && !info.IsDir() {
		return "", &evidence.PreflightError{Code: dirError}
	}
	return raw, nil
}

func resolveDeclaredCWD(family, exePath, workingDir, system string) (string, error) {
	fl, isStrata := flavorForFamily(family)
	if workingDir == "" {
		var cwdResolved string
		if isStrata {
			cwdResolved = fl.inferRoot(exePath, system)
		}
		if cwdResolved == "" {
			parentRaw, _ := splitParentBaseRaw(exePath)
			cwdResolved, _ = safeResolve(parentRaw)
		}
		if cwdResolved == "" || !fileio.IsDir(cwdResolved) {
			return "", &evidence.PreflightError{Code: "local_engine_cwd_invalid"}
		}
		return cwdResolved, nil
	}
	cwdPath, err := requireAbsPath(workingDir, "local_engine_cwd_invalid")
	if err != nil {
		return "", err
	}
	if isStrata {
		if res, ok := safeResolve(cwdPath); ok {
			cwdPath = res
		}
		norm := fl.normalizeRoot(cwdPath)
		if res, ok := safeResolve(norm); ok {
			cwdPath = res
		} else {
			cwdPath = norm
		}
	}
	return filepath.Clean(cwdPath), nil
}

func resolveDeclaredRuntimeRoots(family, exePath, declaredCWD string, runtimeRoots []string, isPythonDirFamily bool, system string) ([]string, error) {
	if runtimeRoots != nil {
		cleaned := make([]string, len(runtimeRoots))
		for i, item := range runtimeRoots {
			cleaned[i] = filepath.Clean(item)
		}
		return cleaned, nil
	}
	if isPythonDirFamily {
		parentRaw, _ := splitParentBaseRaw(exePath)
		parent, ok := safeResolve(parentRaw)
		if !ok {
			return nil, &evidence.PreflightError{Code: "local_engine_runtime_root_invalid"}
		}
		grandParent := filepath.Dir(parent)
		base := filepath.Base(parent)
		target := parent
		if fileio.IsRegularFile(filepath.Join(grandParent, "pyvenv.cfg")) || base == "bin" || base == "Scripts" {
			target = grandParent
		}
		if rootResolved, ok := safeResolve(target); ok && fileio.IsDir(rootResolved) {
			return []string{rootResolved}, nil
		}
		return nil, &evidence.PreflightError{Code: "local_engine_runtime_root_invalid"}
	}
	if fl, ok := flavorForFamily(family); ok {
		return fl.runtimeRoots(declaredCWD, exePath, system), nil
	}
	resolvedExe, ok := safeResolve(exePath)
	if !ok {
		return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
	}
	return binaryRuntimeRoots(exePath, resolvedExe), nil
}

func buildInstallation(opts InitInstallationOptions, system string) (map[string]any, error) {
	if !isLocalFamily(opts.Family) {
		return nil, &evidence.PreflightError{Code: "local_engine_direct_family_invalid"}
	}
	if opts.Executable == "" {
		return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
	}
	exePath, err := requireAbsPath(opts.Executable, "")
	if err != nil {
		return nil, err
	}
	if !fileio.IsRegularFile(exePath) {
		return nil, &evidence.PreflightError{Code: "local_engine_executable_invalid"}
	}

	parentRaw, exeBase := splitParentBaseRaw(exePath)
	isPythonDirFamily := isDirectoryFamily(opts.Family) &&
		(!hasStandardStandalonePaths(opts.Family) || isPythonBinaryName(strings.ToLower(exeBase)))
	declaredExecutable := filepath.Clean(exePath)
	if isPythonDirFamily || isStrataFamily(opts.Family) {
		parentResolved, ok := safeResolve(parentRaw)
		if !ok {
			return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
		}
		declaredExecutable = filepath.Clean(filepath.Join(parentResolved, exeBase))
	}

	declaredCWD, err := resolveDeclaredCWD(opts.Family, exePath, opts.WorkingDirectory, system)
	if err != nil {
		return nil, err
	}
	declaredRoots, err := resolveDeclaredRuntimeRoots(opts.Family, exePath, declaredCWD, opts.RuntimeRoots, isPythonDirFamily, system)
	if err != nil {
		return nil, err
	}
	if opts.DataDir != "" && !supportsDataDir(opts.Family) {
		return nil, &evidence.PreflightError{Code: "local_engine_data_dir_polystrata_only"}
	}

	payload := map[string]any{
		"schema_version":    int64(evidence.SchemaVersion),
		"definition":        installationDef,
		"family":            opts.Family,
		"executable":        declaredExecutable,
		"working_directory": declaredCWD,
		"runtime_roots":     stringsToAny(declaredRoots),
		"environment":       map[string]any{},
	}
	if opts.DataDir != "" {
		dd, err := requireAbsPath(opts.DataDir, "local_engine_data_dir_invalid")
		if err != nil {
			return nil, err
		}
		payload["data_dir"] = filepath.Clean(dd)
	}
	return config.ValidateInstallationDeclaration(payload)
}

func writeInstallation(outPath string, payload map[string]any) (string, error) {
	validated, err := config.ValidateInstallationDeclaration(payload)
	if err != nil {
		return "", err
	}
	target, err := evidence.AbsolutePreserveLinks(outPath)
	if err != nil {
		return "", err
	}
	if fileio.ExistsLstat(target) {
		return "", errOutputExists
	}
	parentRaw, baseName := splitParentBaseRaw(target)
	if baseName == "" || baseName == "." || baseName == ".." {
		return "", os.ErrInvalid
	}
	resolvedParent, err := evidence.ResolvePath(parentRaw)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(resolvedParent, 0o755); err != nil {
		return "", err
	}
	parent, err := evidence.ResolvePathStrict(resolvedParent)
	if err != nil {
		return "", err
	}
	if !fileio.IsDir(parent) {
		return "", os.ErrInvalid
	}
	finalTarget := evidence.JoinRaw(parent, baseName)
	if fileio.ExistsLstat(finalTarget) {
		return "", errOutputExists
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(validated); err != nil {
		return "", err
	}
	if err := evidence.AtomicBytesWithOverwrite(finalTarget, buf.Bytes(), false); err != nil {
		if fileio.ExistsLstat(finalTarget) {
			return "", errOutputExists
		}
		return "", err
	}
	return finalTarget, nil
}
