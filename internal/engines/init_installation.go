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
)

var errOutputExists = errors.New("output_exists")

var safeInitReasons = map[string]bool{
	"local_engine_absolute_path_required":    true,
	"local_engine_cwd_invalid":               true,
	"local_engine_data_dir_invalid":          true,
	"local_engine_data_dir_polystrata_only":  true,
	"local_engine_direct_family_invalid":     true,
	"local_engine_directory_symlink":         true,
	"local_engine_executable_invalid":        true,
	"local_engine_installation_unreadable":   true,
	"local_engine_json_unreadable":           true,
	"local_engine_locator_missing":           true,
	"local_engine_non_regular_asset":         true,
	"local_engine_platform_unsupported":      true,
	"local_engine_polystrata_engine_missing": true,
	"local_engine_polystrata_layout_invalid": true,
	"local_engine_polystrata_server_missing": true,
	"local_engine_python_entrypoint_invalid": true,
	"local_engine_python_entrypoint_missing": true,
	"local_engine_python_venv_required":      true,
	"local_engine_requires_darwin_arm64":     true,
	"local_engine_runtime_changed":           true,
	"local_engine_runtime_invalid":           true,
	"local_engine_runtime_root_invalid":      true,
	"local_engine_runtime_unreadable":        true,
	"identity_file_changed":                  true,
	"identity_file_changed_during_hash":      true,
	"identity_file_unreadable":               true,
	"identity_hash_mismatch":                 true,
	"identity_not_regular_file":              true,
}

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
	if ctx != nil && ctx.Err() != nil {
		return &InitInstallationExecution{
			ExitCode:     130,
			Status:       "interrupted",
			Completeness: "incomplete",
			Limitations:  []string{"cancelled"},
		}, nil
	}
	if opts.Family == "" || opts.Executable == "" || opts.OutPath == "" {
		return initBlocked("invalid_input"), nil
	}
	absOut, err := evidence.AbsolutePreserveLinks(opts.OutPath)
	if err != nil {
		return initIOError(), nil
	}
	if lexists(absOut) {
		return initBlocked("output_exists"), nil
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

func initBlocked(limitation string) *InitInstallationExecution {
	return &InitInstallationExecution{
		ExitCode:     2,
		Status:       "blocked",
		Completeness: "incomplete",
		Limitations:  []string{limitation},
		Details:      nil,
	}
}

func initIOError() *InitInstallationExecution {
	return &InitInstallationExecution{
		ExitCode:     4,
		Status:       "error",
		Completeness: "incomplete",
		Limitations:  []string{"io_error"},
		Details:      nil,
	}
}

func mapInitError(ctx context.Context, err error) *InitInstallationExecution {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return &InitInstallationExecution{
			ExitCode:     130,
			Status:       "interrupted",
			Completeness: "incomplete",
			Limitations:  []string{"cancelled"},
		}
	}
	if errors.Is(err, errOutputExists) || errors.Is(err, os.ErrExist) {
		return initBlocked("output_exists")
	}
	var pe *evidence.PreflightError
	if errors.As(err, &pe) {
		return initBlocked(safeInitReason(pe.Error(), "preflight_blocked"))
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) {
		return initBlocked("invalid_input")
	}
	return initIOError()
}

func safeInitReason(raw, fallback string) string {
	if safeInitReasons[raw] {
		return raw
	}
	if idx := strings.IndexByte(raw, ':'); idx > 0 {
		prefix := strings.TrimSpace(raw[:idx])
		if safeInitReasons[prefix] {
			return prefix
		}
	}
	return fallback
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
	if workingDir == "" {
		var inferred string
		switch family {
		case "strata":
			inferred = inferStrataRoot(exePath, system)
		case "polystrata":
			inferred = inferPolystrataRoot(exePath, system)
		}
		var cwdResolved string
		if inferred != "" {
			cwdResolved = inferred
		} else {
			parentRaw, _ := splitParentBaseRaw(exePath)
			if res, ok := safeResolve(parentRaw); ok {
				cwdResolved = res
			}
		}
		if cwdResolved == "" || !isDir(cwdResolved) {
			return "", &evidence.PreflightError{Code: "local_engine_cwd_invalid"}
		}
		return cwdResolved, nil
	}
	cwdPath, err := requireAbsPath(workingDir, "local_engine_cwd_invalid")
	if err != nil {
		return "", err
	}
	if family == "strata" || family == "polystrata" {
		if res, ok := safeResolve(cwdPath); ok {
			cwdPath = res
		}
		var norm string
		if family == "strata" {
			norm = normalizeStrataRoot(cwdPath)
		} else {
			norm = normalizePolystrataRoot(cwdPath)
		}
		if res, ok := safeResolve(norm); ok {
			cwdPath = res
		} else {
			cwdPath = norm
		}
	}
	return filepath.Clean(cwdPath), nil
}

func resolveDeclaredRuntimeRoots(
	family, exePath, declaredCWD string,
	runtimeRoots []string,
	isPythonDirFamily bool,
	system string,
) ([]string, error) {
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
		isVenv := isRegularFile(filepath.Join(grandParent, "pyvenv.cfg")) || base == "bin" || base == "Scripts"
		target := parent
		if isVenv {
			target = grandParent
		}
		rootResolved, ok := safeResolve(target)
		if !ok || !isDir(rootResolved) {
			return nil, &evidence.PreflightError{Code: "local_engine_runtime_root_invalid"}
		}
		return []string{rootResolved}, nil
	}
	switch family {
	case "strata":
		return strataRuntimeRoots(declaredCWD, exePath, system), nil
	case "polystrata":
		return polystrataRuntimeRoots(declaredCWD, exePath, system), nil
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
	if !isRegularFile(exePath) {
		return nil, &evidence.PreflightError{Code: "local_engine_executable_invalid"}
	}

	parentRaw, exeBase := splitParentBaseRaw(exePath)
	isPythonDirFamily := isDirectoryFamily(opts.Family) &&
		(opts.Family != "omlx" || isPythonBinaryName(strings.ToLower(exeBase)))
	var declaredExecutable string
	if isPythonDirFamily || isStrataFamily(opts.Family) {
		parentResolved, ok := safeResolve(parentRaw)
		if !ok {
			return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
		}
		declaredExecutable = filepath.Clean(filepath.Join(parentResolved, exeBase))
	} else {
		declaredExecutable = filepath.Clean(exePath)
	}

	declaredCWD, err := resolveDeclaredCWD(opts.Family, exePath, opts.WorkingDirectory, system)
	if err != nil {
		return nil, err
	}
	declaredRoots, err := resolveDeclaredRuntimeRoots(
		opts.Family, exePath, declaredCWD, opts.RuntimeRoots, isPythonDirFamily, system,
	)
	if err != nil {
		return nil, err
	}
	if opts.DataDir != "" && !isStrataFamily(opts.Family) {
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
	if lexists(target) {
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
	if !isDir(parent) {
		return "", os.ErrInvalid
	}
	finalTarget := evidence.JoinRaw(parent, baseName)
	if lexists(finalTarget) {
		return "", errOutputExists
	}
	encoded, err := marshalPrettyJSON(validated)
	if err != nil {
		return "", err
	}
	if err := atomicWriteExclusive(parent, finalTarget, encoded); err != nil {
		return "", err
	}
	return finalTarget, nil
}

func marshalPrettyJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
