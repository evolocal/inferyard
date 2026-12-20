package preparation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

func contextUnsupportedErr(requested int, maximum *int) error {
	if maximum != nil && *maximum > 0 {
		return provisioning.NewPrepError("model_context_unsupported", 2, map[string]any{
			"requested_context_size": requested,
			"max_context_size":       *maximum,
		})
	}
	return provisioning.NewPrepError("model_context_unsupported", 2, nil)
}

func checkGGUFContext(ctx context.Context, model string, contextSize int, capLimit *int) (map[string]any, error) {
	md, err := config.ReadGGUFMetadataContext(ctx, model)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, provisioning.NewPrepError("invalid_or_unreadable_gguf", 2, nil)
	}
	var tcPtr *int64
	if tc, ok := config.ReadGGUFTensorCount(model); ok {
		tcPtr = &tc
	}
	if config.IsAuxiliaryGGUF(model, md, tcPtr) {
		return nil, provisioning.NewPrepError("auxiliary_gguf_not_standalone", 2, nil)
	}
	if !platforms.HasCompleteGGUFShards(model, md) {
		return nil, provisioning.NewPrepError("split_gguf_incomplete", 2, nil)
	}
	if _, err := resolveLlamaCppPLEPaths(model); err != nil {
		return nil, err
	}
	arch, ok := md["general.architecture"].(string)
	if !ok || arch == "" {
		return nil, provisioning.NewPrepError("model_context_unsupported", 2, nil)
	}
	maxVal, ok := strictInt(md[arch+".context_length"])
	if !ok || maxVal <= 0 {
		return nil, provisioning.NewPrepError("model_context_unsupported", 2, nil)
	}
	effective := int(maxVal)
	if capLimit != nil && *capLimit > 0 && *capLimit < effective {
		effective = *capLimit
	}
	if contextSize > effective {
		return nil, contextUnsupportedErr(contextSize, &effective)
	}
	return md, nil
}

func directoryContextLimit(modelDir string) *int {
	cfgPath := evidence.JoinRaw(modelDir, "config.json")
	if !isRegularFile(cfgPath) {
		return nil
	}
	parsed, err := readStrictJSON(cfgPath, "invalid_input")
	if err != nil {
		return nil
	}
	raw, ok := parsed.(map[string]any)
	if !ok || raw == nil {
		return nil
	}
	candidates := []any{raw["max_position_embeddings"]}
	if tc, ok := raw["text_config"].(map[string]any); ok && tc != nil {
		candidates = append(candidates, tc["max_position_embeddings"], tc["model_max_length"])
	}
	candidates = append(candidates, raw["model_max_length"])
	for _, cand := range candidates {
		if v, ok := strictInt(cand); ok && v > 0 {
			out := int(v)
			return &out
		}
	}
	return nil
}

func checkNinferContext(model string, contextSize int) (map[string]any, error) {
	info := platforms.InspectNinferFile(model, "")
	if strVal(info["status"]) != "available" {
		return nil, provisioning.NewPrepError("invalid_or_unreadable_ninfer", 2, nil)
	}
	if maxVal, ok := strictInt(info["context_length"]); ok && maxVal > 0 && contextSize > int(maxVal) {
		m := int(maxVal)
		return nil, contextUnsupportedErr(contextSize, &m)
	}
	return info, nil
}

func rejectLogicalAuxiliaryGGUF(rawPath, resolved string) error {
	if rawPath == "" {
		return nil
	}
	absRaw, err := evidence.AbsolutePreserveLinks(rawPath)
	if err != nil {
		absRaw = rawPath
	}
	parent, base := splitRawParentBase(absRaw)
	logical := absRaw
	if base != "" && base != "." && base != ".." {
		if rp, rErr := evidence.ResolvePathStrict(parent); rErr == nil {
			logical = filepath.Join(rp, base)
		}
	}
	if logical != resolved && config.IsAuxiliaryGGUF(logical, nil, nil) {
		return provisioning.NewPrepError("auxiliary_gguf_not_standalone", 2, nil)
	}
	return nil
}

func checkStrataContext(ctx context.Context, asset string, contextSize int, declaredLimit *int) error {
	if isRegularFile(asset) && lowerSuffix(asset) == ".gguf" {
		if _, err := checkGGUFContext(ctx, asset, contextSize, declaredLimit); err != nil {
			return err
		}
		if declaredLimit != nil && contextSize > *declaredLimit {
			return contextUnsupportedErr(contextSize, declaredLimit)
		}
		return nil
	}
	var limits []int
	if declaredLimit != nil {
		limits = append(limits, *declaredLimit)
	}
	if isDir(asset) {
		if dirLimit := directoryContextLimit(asset); dirLimit != nil {
			limits = append(limits, *dirLimit)
		}
	}
	if len(limits) > 0 {
		minCtx := limits[0]
		for _, v := range limits[1:] {
			if v < minCtx {
				minCtx = v
			}
		}
		if contextSize > minCtx {
			return contextUnsupportedErr(contextSize, &minCtx)
		}
	}
	return nil
}

func ensureMLXHubCacheEnv(env map[string]string, outDir string) (map[string]string, error) {
	var cands []string
	for _, raw := range []string{env["HF_HUB_CACHE"], os.Getenv("HF_HUB_CACHE")} {
		if raw != "" {
			cands = append(cands, raw)
		}
	}
	for _, raw := range []string{env["HF_HOME"], os.Getenv("HF_HOME")} {
		if raw != "" {
			cands = append(cands, evidence.JoinRaw(raw, "hub"))
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands, filepath.Join(home, ".cache", "huggingface", "hub"))
	}
	for _, cand := range cands {
		if isDir(cand) {
			return env, nil
		}
	}
	if outDir == "" {
		return env, nil
	}
	cacheDir := filepath.Join(outDir, "hf-hub-cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return nil, provisioning.NewPrepError("io_error", 4, nil)
	}
	out := make(map[string]string, len(env)+1)
	for k, v := range env {
		out[k] = v
	}
	out["HF_HUB_CACHE"] = cacheDir
	return out, nil
}

func prepareStrataModel(
	ctx context.Context, installation map[string]any, model, outDir string, contextSize, port int, system string, opts ServePrepareOptions,
) (asset, cfgPath, served, modelKind string, err error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", "", "", "", err
		}
	}
	resolveOpts := PolystrataResolveOptions{
		Ctx:            ctx,
		Installation:   installation,
		ModelInput:     model,
		OutDir:         outDir,
		ContextSize:    &contextSize,
		System:         system,
		Port:           port,
		IncludeVision:  BoolPtr(true),
		ManagedLogPath: filepath.Join(outDir, "strata-engine.log"),
		GPUProbe:       opts.GPUProbe,
	}
	var resolved PolystrataResolvedModel
	if strVal(installation["family"]) == "strata" {
		resolved, err = ResolveStrataModel(resolveOpts)
	} else {
		resolved, err = ResolvePolystrataModel(resolveOpts)
	}
	if err != nil {
		return "", "", "", "", err
	}
	declCtx, err := polystrataDeclaredContext(installation, model)
	if err != nil {
		return "", "", "", "", err
	}
	if err := checkStrataContext(ctx, resolved.ModelAsset, contextSize, declCtx); err != nil {
		return "", "", "", "", err
	}
	modelKind = "strata_pack"
	if isRegularFile(model) && lowerSuffix(model) == ".gguf" {
		modelKind = "gguf"
	}
	cfgPath = resolved.ConfigPath
	if resolved.DerivedConfig != nil {
		if outDir == "" {
			return "", "", "", "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
		digest, dErr := canonicaljson.Digest(resolved.DerivedConfig, true)
		if dErr != nil {
			return "", "", "", "", dErr
		}
		fname := fmt.Sprintf("strata-serve-%s.json", digest[:12])
		written, wErr := writeAtomicJSON(ctx, outDir, fname, resolved.DerivedConfig)
		if wErr != nil {
			return "", "", "", "", wErr
		}
		cfgPath = written
	}
	return resolved.ModelAsset, cfgPath, resolved.ServedModel, modelKind, nil
}

func prepareDirectoryModel(family, model string, contextSize int, system, executable string) (string, string, error) {
	if !isDir(model) {
		return "", "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	hasMetal := system == "Darwin"
	if hasMetal && executable != "" {
		hasMetal = vllmVenvSupportsMetal(executable) != "cpu"
	}
	if err := CheckDirectoryEngineCompat(family, model, system, hasMetal); err != nil {
		return "", "", err
	}
	maximum := directoryContextLimit(model)
	if maximum == nil || contextSize > *maximum {
		return "", "", contextUnsupportedErr(contextSize, maximum)
	}
	return pathBaseRaw(model), "directory", nil
}

type serveInstallRequest struct {
	opts   ServePrepareOptions
	model  string
	outDir string
	port   int
	system string
}

type preparedServeModel struct {
	resolvedModel string
	plePaths      []string
	polystrataCfg string
	served        string
	modelKind     string
	backend       string
}

func resolveLlamaCppPLEPaths(modelPath string) ([]string, error) {
	comp := config.ResolveModelCompanions(modelPath)
	if comp.HasMissingPLE() {
		return nil, provisioning.NewPrepError("ple_companion_missing", 2, nil)
	}
	return comp.PLEPaths, nil
}

func loadServeInstallation(instTarget string) (string, map[string]any, error) {
	if instTarget == "" {
		return "", nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	instPath := instTarget
	if isDir(instTarget) {
		instPath = evidence.JoinRaw(instTarget, "installation.json")
	}
	installation, err := engines.ReadInstallation(instPath)
	if err != nil {
		return "", nil, wrapPrepError(err)
	}
	return instPath, installation, nil
}

func prepareLlamaCppServeModel(
	ctx context.Context, installation map[string]any, req serveInstallRequest,
) (preparedServeModel, error) {
	if !isRegularFile(req.model) || lowerSuffix(req.model) != ".gguf" {
		return preparedServeModel{}, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if err := rejectLogicalAuxiliaryGGUF(req.opts.ModelPath, req.model); err != nil {
		return preparedServeModel{}, err
	}
	md, err := checkGGUFContext(ctx, req.model, req.opts.ContextSize, nil)
	if err != nil {
		return preparedServeModel{}, err
	}
	plePaths, err := resolveLlamaCppPLEPaths(req.model)
	if err != nil {
		return preparedServeModel{}, err
	}
	served := strVal(md["general.name"])
	if served == "" {
		served = pathStem(req.model)
	}
	backend := ""
	if req.system == "Darwin" {
		backend = defaultLlamaCppBackend(ctx, strVal(installation["executable"]), "Darwin", req.opts)
	}
	return preparedServeModel{resolvedModel: req.model, plePaths: plePaths, served: served, modelKind: "gguf", backend: backend}, nil
}

func prepareNinferServeModel(model string, contextSize int) (preparedServeModel, error) {
	if !isRegularFile(model) || lowerSuffix(model) != ".ninfer" {
		return preparedServeModel{}, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	info, err := checkNinferContext(model, contextSize)
	if err != nil {
		return preparedServeModel{}, err
	}
	served := strVal(info["name"])
	if served == "" {
		served = pathStem(model)
	}
	return preparedServeModel{resolvedModel: model, served: served, modelKind: "ninfer"}, nil
}

func resolveInstallationModel(
	ctx context.Context, family string, installation map[string]any, req serveInstallRequest,
) (preparedServeModel, error) {
	switch {
	case isStrataFamily(family):
		asset, cfgPath, served, kind, err := prepareStrataModel(
			ctx, installation, req.model, req.outDir, req.opts.ContextSize, req.port, req.system, req.opts,
		)
		return preparedServeModel{resolvedModel: asset, polystrataCfg: cfgPath, served: served, modelKind: kind}, err
	case family == "llama-cpp":
		return prepareLlamaCppServeModel(ctx, installation, req)
	case family == "ninfer":
		return prepareNinferServeModel(req.model, req.opts.ContextSize)
	case isDirectoryFamily(family):
		served, kind, err := prepareDirectoryModel(family, req.model, req.opts.ContextSize, req.system, strVal(installation["executable"]))
		return preparedServeModel{resolvedModel: req.model, served: served, modelKind: kind}, err
	default:
		return preparedServeModel{}, provisioning.NewPrepError("serve_family_unsupported", 2, nil)
	}
}

func ensureOMLXBaseDir(family, outDir string) (string, error) {
	if family != "omlx" {
		return "", nil
	}
	if outDir == "" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	omlxBase := filepath.Join(outDir, "omlx-base")
	if err := os.MkdirAll(omlxBase, 0o755); err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	return omlxBase, nil
}

func withMLXRuntimeRoot(installation map[string]any, instPath string) map[string]any {
	instDir := filepath.Dir(instPath)
	if instDir == "" {
		return installation
	}
	roots, _ := stringSliceFromAny(installation["runtime_roots"])
	if slices.Contains(roots, instDir) {
		return installation
	}
	copied := make(map[string]any, len(installation)+1)
	for k, v := range installation {
		copied[k] = v
	}
	copied["runtime_roots"] = append(roots, instDir)
	return copied
}

func prepareInstallationEnv(family string, installation map[string]any, outDir string) (map[string]string, error) {
	envMap := map[string]string{}
	if rawEnv, ok := installation["environment"].(map[string]any); ok {
		for k, v := range rawEnv {
			envMap[k] = anyToString(v)
		}
	} else if rawEnvStr, ok := installation["environment"].(map[string]string); ok {
		for k, v := range rawEnvStr {
			envMap[k] = v
		}
	}
	if family == "mlx-lm" || family == "omlx" {
		return ensureMLXHubCacheEnv(envMap, outDir)
	}
	return envMap, nil
}

func prepareInstallation(
	ctx context.Context, opts ServePrepareOptions, model, outDir string, port int, system string,
) (ServePlan, error) {
	instPath, installation, err := loadServeInstallation(opts.InstallationPath)
	if err != nil {
		return ServePlan{}, err
	}
	family := strVal(installation["family"])
	formalMLX := opts.Formal && family == "mlx-lm"
	if formalMLX && opts.ContextSize > MaxGenerationTokens {
		limit := MaxGenerationTokens
		return ServePlan{}, contextUnsupportedErr(opts.ContextSize, &limit)
	}
	var formalExtra []string
	if formalMLX && len(opts.ExtraArgs) > 0 {
		sanitized, sErr := SanitizeExtraArgs(opts.ExtraArgs)
		if sErr != nil {
			return ServePlan{}, provisioning.NewPrepError(sErr.Error(), 2, nil)
		}
		formalExtra, err = PrepareFormalMLXExtraArgs(sanitized)
		if err != nil {
			return ServePlan{}, err
		}
	}
	req := serveInstallRequest{opts: opts, model: model, outDir: outDir, port: port, system: system}
	prep, err := resolveInstallationModel(ctx, family, installation, req)
	if err != nil {
		return ServePlan{}, err
	}
	omlxBase, err := ensureOMLXBaseDir(family, outDir)
	if err != nil {
		return ServePlan{}, err
	}
	launchInstallation := installation
	if family == "mlx-lm" {
		launchInstallation = withMLXRuntimeRoot(installation, instPath)
	}
	spec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation:     launchInstallation,
		ModelPath:        prep.resolvedModel,
		PLEPaths:         prep.plePaths,
		ServedModel:      prep.served,
		ContextSize:      opts.ContextSize,
		Port:             port,
		PolystrataConfig: prep.polystrataCfg,
		OMLXBasePath:     omlxBase,
		Standalone:       !formalMLX,
		Backend:          prep.backend,
		System:           system,
		StateDir:         opts.StateDir,
		DarwinNoMetal:    opts.DarwinNoMetal,
	})
	if err != nil {
		return ServePlan{}, err
	}
	argv := spec.Argv
	if len(formalExtra) > 0 {
		argv = MergeExtraServiceFlags(family, argv, formalExtra)
	}
	envMap, err := prepareInstallationEnv(family, installation, outDir)
	if err != nil {
		return ServePlan{}, err
	}
	return newServePlan(
		argv, envMap, spec.WorkingDirectory, port,
		model, prep.modelKind, opts.ContextSize, family, LocalAdapter, true,
	), nil
}
