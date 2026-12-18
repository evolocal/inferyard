package preparation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

var (
	ninferBinaryNames = map[string]bool{
		"ninfer-kvmem-server":     true,
		"ninfer-kvmem-server.exe": true,
		"ninfer-serve":            true,
		"ninfer-serve.exe":        true,
	}

	servePlanSchemaOnce sync.Once
	servePlanSchema     *jsonschema.Schema
	servePlanSchemaErr  error
)

func loadServePlanSchema() (*jsonschema.Schema, error) {
	servePlanSchemaOnce.Do(func() {
		servePlanSchema, servePlanSchemaErr = schemas.Compile("serve_plan")
	})
	return servePlanSchema, servePlanSchemaErr
}

func validateServePlanSchema(plan map[string]any) error {
	sch, err := loadServePlanSchema()
	if err != nil {
		return err
	}
	raw, err := canonicaljson.MarshalCompact(plan)
	if err != nil {
		return err
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return &evidence.ContractError{Field: "serve_plan", Reason: err.Error()}
	}
	if err := sch.Validate(inst); err != nil {
		return &evidence.ContractError{Field: "serve_plan", Reason: err.Error()}
	}
	return nil
}

func validatePort(port *int) (int, error) {
	resolved := DefaultServePort
	if port != nil {
		resolved = *port
	}
	if resolved < 1 || resolved > 65535 {
		return 0, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return resolved, nil
}

func resolveExistingFile(raw string) (string, error) {
	if raw == "" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	resolved, err := evidence.ResolvePathStrict(raw)
	if err != nil || !isRegularFile(resolved) {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return resolved, nil
}

func servePlanDoc(
	argv []string, environment map[string]string, workingDir string, port int,
	model, modelKind string, contextSize int, family, adapter string, local bool,
) map[string]any {
	envCopy := make(map[string]any, len(environment))
	for k, v := range environment {
		envCopy[k] = v
	}
	return map[string]any{
		"schema_version":    SchemaVersion,
		"argv":              argv,
		"environment":       envCopy,
		"working_directory": workingDir,
		"endpoint":          fmt.Sprintf("http://127.0.0.1:%d", port),
		"model_path":        model,
		"model_kind":        modelKind,
		"context_size":      contextSize,
		"family":            family,
		"adapter":           adapter,
		"local":             local,
	}
}

func writeAtomicJSON(ctx context.Context, dir, finalName string, value any) (string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return "", err
	}
	finalPath := filepath.Join(dir, finalName)
	if info, lErr := os.Lstat(finalPath); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
			return "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	tmp, err := os.CreateTemp(dir, "."+finalName+".*.tmp")
	if err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return "", err
		}
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	_ = provisioning.SyncDirectory(dir)
	cleanup = false
	return finalPath, nil
}

func openServeOutDir(rawOut string) (string, error) {
	if rawOut == "" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	absOut, err := evidence.AbsolutePreserveLinks(rawOut)
	if err != nil {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	parent, base := splitRawParentBase(absOut)
	target := ""
	if base == "" || base == "." || base == ".." {
		resolved, rErr := evidence.ResolvePath(absOut)
		if rErr != nil {
			return "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
		target = resolved
	} else {
		resolvedParent, rErr := evidence.ResolvePath(parent)
		if rErr != nil {
			return "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
		target = filepath.Join(resolvedParent, base)
	}
	if info, lErr := os.Lstat(target); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	if mkErr := os.MkdirAll(target, 0o755); mkErr != nil {
		if errors.Is(mkErr, syscall.ENOTDIR) || errors.Is(mkErr, os.ErrExist) {
			return "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	if info, lErr := os.Lstat(target); lErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	resolved, err := evidence.ResolvePathStrict(target)
	if err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	return resolved, nil
}

func prepareCommunityNinfer(opts ServePrepareOptions, model string, port int, system string) (map[string]any, error) {
	executable, err := resolveExistingFile(opts.EnginePath)
	if err != nil {
		return nil, err
	}
	if !ninferBinaryNames[strings.ToLower(pathBaseRaw(executable))] {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	info, err := checkNinferContext(model, opts.ContextSize)
	if err != nil {
		return nil, err
	}
	served := strVal(info["name"])
	if served == "" {
		served = pathStem(model)
	}
	exeDir, _ := splitRawParentBase(executable)
	spec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{
			"family":            "ninfer",
			"executable":        executable,
			"working_directory": exeDir,
		},
		ModelPath:   model,
		ServedModel: served,
		ContextSize: opts.ContextSize,
		Port:        port,
		Standalone:  true,
		System:      system,
	})
	if err != nil {
		return nil, err
	}
	return servePlanDoc(
		spec.Argv, map[string]string{}, spec.WorkingDirectory, port,
		model, "ninfer", opts.ContextSize, "ninfer", LocalAdapter, false,
	), nil
}

func prepareCommunity(ctx context.Context, opts ServePrepareOptions, model string, port int, system string) (map[string]any, error) {
	if opts.RuntimeReceiptPath == "" && isRegularFile(model) && lowerSuffix(model) == ".ninfer" {
		return prepareCommunityNinfer(opts, model, port, system)
	}
	if !isRegularFile(model) || lowerSuffix(model) != ".gguf" {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if err := rejectLogicalAuxiliaryGGUF(opts.ModelPath, model); err != nil {
		return nil, err
	}
	md, err := checkGGUFContext(ctx, model, opts.ContextSize, nil)
	if err != nil {
		return nil, err
	}
	var (
		executable string
		ngl        string
	)
	if opts.RuntimeReceiptPath != "" {
		var mode string
		executable, mode, err = resolveReceiptEngine(opts.RuntimeReceiptPath)
		if err != nil {
			return nil, err
		}
		if mode == "cuda" {
			ngl = "auto"
		} else {
			ngl = "0"
		}
	} else {
		executable, err = resolveExistingFile(opts.EnginePath)
		if err != nil {
			return nil, err
		}
		backend := defaultLlamaCppBackend(ctx, executable, system, opts)
		switch {
		case backend == "cpu":
			ngl = "0"
		case system == "Darwin":
			ngl = "99"
		default:
			ngl = "auto"
		}
	}
	plePaths, err := resolveLlamaCppPLEPaths(model)
	if err != nil {
		return nil, err
	}
	alias := strVal(md["general.name"])
	if alias == "" {
		alias = pathStem(model)
	}
	argv := []string{executable, "-m", model}
	for _, p := range plePaths {
		argv = append(argv, "--ple", p)
	}
	argv = append(argv,
		"-ngl", ngl, "-c", strconv.Itoa(opts.ContextSize),
		"--metrics", "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--jinja", "--alias", alias,
	)
	exeDir, _ := splitRawParentBase(executable)
	return servePlanDoc(
		argv, map[string]string{}, exeDir, port,
		model, "gguf", opts.ContextSize, "llama-cpp", PrismLlamaServerAdapter, false,
	), nil
}

// PrepareServePlan builds, schema-validates, and atomically writes <out>/serve-plan.json,
// matching config/serve_plan.py:prepare across community and all 7 local engine families.
func PrepareServePlan(ctx context.Context, opts ServePrepareOptions) (map[string]any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if opts.ContextSize <= 0 {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	port, err := validatePort(opts.Port)
	if err != nil {
		return nil, err
	}
	if opts.ModelPath == "" {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	model, err := evidence.ResolvePathStrict(opts.ModelPath)
	if err != nil {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	var outDir string
	if opts.OutDir != "" && (!opts.SkipWritePlan || opts.InstallationPath != "") {
		outDir, err = openServeOutDir(opts.OutDir)
		if err != nil {
			return nil, err
		}
	}
	system := normalizeHostOS(opts.System)
	var plan map[string]any
	if opts.InstallationPath != "" {
		plan, err = prepareInstallation(ctx, opts, model, outDir, port, system)
	} else {
		plan, err = prepareCommunity(ctx, opts, model, port, system)
	}
	if err != nil {
		return nil, err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if err := validateServePlanSchema(plan); err != nil {
		return nil, err
	}
	result := deepCopyMap(plan)
	if !opts.SkipWritePlan && outDir != "" {
		planFile := "serve-plan.json"
		if opts.Formal {
			planFile = "serve-plan-formal.json"
		}
		planPath, err := writeAtomicJSON(ctx, outDir, planFile, plan)
		if err != nil {
			return nil, err
		}
		result["plan_path"] = planPath
	}
	return result, nil
}
