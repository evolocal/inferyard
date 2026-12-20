package preparation

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/provisioning"
)

func checkPolystrataGGUFArch(ggufPath string) (map[string]any, error) {
	md, err := config.ReadGGUFMetadata(ggufPath)
	if err != nil {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	arch, ok := md["general.architecture"].(string)
	if !ok || !config.PolystrataSupportedGGUFArchs[arch] {
		return nil, provisioning.NewPrepError("polystrata_gguf_architecture_unsupported", 2, nil)
	}
	return md, nil
}

func splitCrossPlatformParts(raw string) []string {
	norm := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	var parts []string
	for _, seg := range strings.Split(norm, "/") {
		if seg != "" {
			parts = append(parts, strings.ToLower(seg))
		}
	}
	return parts
}

func isPolyConfig(payload map[string]any) bool {
	if payload["engine"] == "strata-poly" {
		return true
	}
	exe, ok := payload["exe"].(string)
	if !ok || strings.TrimSpace(exe) == "" {
		return false
	}
	trimmed := strings.TrimSpace(exe)
	parts := splitCrossPlatformParts(trimmed)
	for _, p := range parts {
		if p == "engine-poly" {
			return true
		}
	}
	stem := strings.ToLower(pathStem(strings.ReplaceAll(trimmed, `\`, "/")))
	return stem == "strata-poly" || stem == "strata-glm"
}

func pathFamilyHint(raw string) string {
	parts := splitCrossPlatformParts(raw)
	hasComponents, hasQ4Lite := false, false
	for _, p := range parts {
		if p == "polystrata" || p == "polystrata-data" || strings.HasPrefix(p, "polystrata-") {
			return "polystrata"
		}
		if p == "strata-data" || strings.HasPrefix(p, "strata-v") {
			return "strata"
		}
		if p == "components" {
			hasComponents = true
		}
		if p == "q4_lite" {
			hasQ4Lite = true
		}
	}
	if hasComponents && hasQ4Lite {
		return "strata"
	}
	return ""
}

func configTargetFamily(payload map[string]any, configFile string) string {
	if config.IsQwen4Payload(payload) {
		return "strata"
	}
	if exe, ok := payload["exe"].(string); ok && strings.HasPrefix(strings.TrimSpace(exe), "component:strata-q4-lite") {
		return "strata"
	}
	if isPolyConfig(payload) {
		return "polystrata"
	}
	var cands []string
	for _, key := range []string{"exe", "cwd"} {
		if val, ok := payload[key].(string); ok && strings.TrimSpace(val) != "" {
			cands = append(cands, val)
		}
	}
	if configFile != "" {
		cands = append(cands, configFile)
	}
	if args, ok := payload["args"].([]any); ok {
		for _, flag := range []string{"--pack", "--native", "--model"} {
			if rawVal, found := config.ExtractArgValue(args, flag); found && strings.TrimSpace(rawVal) != "" {
				cands = append(cands, rawVal)
			}
		}
	}
	for _, raw := range cands {
		if hint := pathFamilyHint(raw); hint != "" {
			return hint
		}
	}
	return ""
}

func validateConfigFamily(installation, payload map[string]any, configFile string) error {
	instFamily := strVal(installation["family"])
	targetFamily := configTargetFamily(payload, configFile)
	if isStrataFamily(instFamily) && targetFamily != "" && targetFamily != instFamily {
		return provisioning.NewPrepError("polystrata_model_unsupported", 2, nil)
	}
	return nil
}

func polystrataDeclaredContext(installation map[string]any, modelInput string) (*int, error) {
	cfgFile := selectPolystrataConfig(modelInput)
	if cfgFile == "" {
		return nil, nil
	}
	parsed, err := readStrictJSON(cfgFile, "polystrata_config_invalid")
	if err != nil {
		return nil, err
	}
	payload, ok := parsed.(map[string]any)
	if !ok || payload == nil {
		return nil, nil
	}
	var existingCtx *int64
	if strVal(installation["family"]) == "strata" {
		_, existingCtx, _, _, err = config.InspectStrataPayload(payload, polystrataBases(installation, cfgFile), true)
	} else {
		_, existingCtx, _, _, err = config.InspectPolystrataPayload(payload, polystrataBases(installation, cfgFile), true)
	}
	if err != nil {
		return nil, wrapPrepError(err)
	}
	if existingCtx == nil {
		return nil, nil
	}
	v := int(*existingCtx)
	return &v, nil
}

func resolveExistingPolystrataJSON(
	opts PolystrataResolveOptions, configFile, system string, includeVision bool,
) (PolystrataResolvedModel, error) {
	parsed, err := readStrictJSON(configFile, "polystrata_config_invalid")
	if err != nil {
		return PolystrataResolvedModel{}, err
	}
	payload, ok := parsed.(map[string]any)
	if !ok || payload == nil {
		return PolystrataResolvedModel{}, provisioning.NewPrepError("polystrata_config_invalid", 2, nil)
	}
	baseTuple := polystrataBases(opts.Installation, configFile)
	origBases := config.OrderedBases(payload, baseTuple, true)
	modelAsset, existingCtx64, modelFlag, fallbackTok, err := config.InspectPolystrataPayload(payload, baseTuple, true)
	if err != nil {
		return PolystrataResolvedModel{}, wrapPrepError(err)
	}
	if modelAsset == "" {
		if isDir(opts.ModelInput) {
			modelAsset = opts.ModelInput
		} else {
			modelAsset = fallbackConfigDirAsset(configFile)
		}
		if modelAsset == "" {
			return PolystrataResolvedModel{}, provisioning.NewPrepError("polystrata_config_model_missing", 2, nil)
		}
	}
	if err := validateConfigFamily(opts.Installation, payload, configFile); err != nil {
		return PolystrataResolvedModel{}, err
	}
	isPoly := isPolyConfig(payload)
	if isRegularFile(modelAsset) && lowerSuffix(modelAsset) == ".gguf" && isPoly {
		if _, err := checkPolystrataGGUFArch(modelAsset); err != nil {
			return PolystrataResolvedModel{}, err
		}
	}

	var existingCtx *int
	if existingCtx64 != nil {
		v := int(*existingCtx64)
		existingCtx = &v
	}
	explicitBackend := ""
	if b, ok := payload["backend"].(string); ok && strings.TrimSpace(b) != "" {
		explicitBackend = strings.ToLower(strings.TrimSpace(b))
	}
	effectiveExisting := UpstreamDefaultContext
	if existingCtx != nil {
		effectiveExisting = *existingCtx
	}
	effectiveOverride := opts.ContextSize
	if effectiveOverride == nil {
		if raised := raiseContextForTarget(effectiveExisting, opts.MinContext, modelAsset); raised > effectiveExisting {
			effectiveOverride = &raised
		}
	}
	resolvedContext := effectiveExisting
	if effectiveOverride != nil {
		resolvedContext = *effectiveOverride
	}

	jsonModelName := ""
	if mn, ok := payload["model_name"].(string); ok && strings.TrimSpace(mn) != "" {
		jsonModelName = strings.TrimSpace(mn)
	}
	if opts.ServedModel != "" && jsonModelName != "" && opts.ServedModel != jsonModelName && config.IsQwen4Payload(payload) {
		return PolystrataResolvedModel{}, provisioning.NewPrepError("polystrata_served_model_alias_unsupported", 2, nil)
	}
	resolvedServed := opts.ServedModel
	if resolvedServed == "" {
		resolvedServed = jsonModelName
	}
	if resolvedServed == "" {
		resolvedServed = "inferyard-local-model"
	}

	derivedPath, derivedPayload, targetExe, err := rebindOrKeepPolystrataConfig(
		payload, opts.Installation, opts.OutDir, origBases, system, rebindParams{
			modelAsset:     modelAsset,
			modelFlag:      modelFlag,
			existingCtx:    existingCtx,
			resolvedCtx:    resolvedContext,
			contextSize:    effectiveOverride,
			jsonModelName:  jsonModelName,
			resolvedServed: resolvedServed,
			servedModel:    opts.ServedModel,
			isPoly:         isPoly,
			includeVision:  includeVision,
			managedLogPath: opts.ManagedLogPath,
		},
	)
	if err != nil {
		return PolystrataResolvedModel{}, err
	}
	finalCfg := configFile
	if derivedPath != "" {
		finalCfg = derivedPath
	}
	exeDir, _ := splitRawParentBase(targetExe)
	backend := selectPolystrataBackend(opts.Installation, system, exeDir, explicitBackend, opts.GPUProbe)
	return PolystrataResolvedModel{
		ModelAsset:        modelAsset,
		ConfigPath:        finalCfg,
		DerivedConfig:     derivedPayload,
		ContextSize:       resolvedContext,
		FallbackTokenizer: fallbackTok,
		ServedModel:       resolvedServed,
		Backend:           backend,
	}, nil
}

func resolveDirectPolystrataGGUF(
	opts PolystrataResolveOptions, system string, port int,
) (PolystrataResolvedModel, error) {
	ctx := opts.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	md, err := config.ReadGGUFMetadataContext(
		ctx, opts.ModelInput,
		"qwen4exp.block_count",
		"qwen4exp.nextn_predict_layers",
		"qwen4exp.expert_count",
		"split.count",
		"split.no",
	)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return PolystrataResolvedModel{}, err
		}
		if ctx.Err() != nil {
			return PolystrataResolvedModel{}, ctx.Err()
		}
		return PolystrataResolvedModel{}, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	arch, ok := md["general.architecture"].(string)
	if !ok || !config.PolystrataSupportedGGUFArchs[arch] {
		return PolystrataResolvedModel{}, provisioning.NewPrepError("polystrata_gguf_architecture_unsupported", 2, nil)
	}
	if arch == "qwen4exp" {
		return PolystrataResolvedModel{}, provisioning.NewPrepError("polystrata_config_required", 2, nil)
	}
	root := strVal(opts.Installation["working_directory"])
	polyExe := config.FindPolystrataOnlyEngineBinaries(root, system, "")["poly"]
	if polyExe == "" {
		return PolystrataResolvedModel{}, provisioning.NewPrepError("local_engine_polystrata_engine_missing", 2, nil)
	}
	exeDir, _ := splitRawParentBase(polyExe)
	backend := selectPolystrataBackend(opts.Installation, system, exeDir, "", opts.GPUProbe)
	resolvedContext := raiseContextForTarget(DefaultContextSize, opts.MinContext, opts.ModelInput)
	if opts.ContextSize != nil && *opts.ContextSize > 0 {
		resolvedContext = *opts.ContextSize
	}
	resolvedServed := opts.ServedModel
	if resolvedServed == "" {
		resolvedServed = strVal(md["general.name"])
	}
	if resolvedServed == "" {
		resolvedServed = pathStem(opts.ModelInput)
	}
	tokDir := discoverPolystrataTokenizerDir(opts.Installation, opts.ModelInput)
	libDirs := discoverPolystrataLibDirs(opts.Installation, polyExe, system, backend)
	derived := map[string]any{
		"exe":        polyExe,
		"args":       []string{"--model", opts.ModelInput, "--max-context", strconv.Itoa(resolvedContext)},
		"cwd":        root,
		"model_name": resolvedServed,
		"port":       port,
	}
	if opts.ManagedLogPath != "" {
		derived["log"] = opts.ManagedLogPath
	}
	if tokDir != "" {
		derived["tokenizer"] = tokDir
	}
	if len(libDirs) > 0 {
		derived["lib_dirs"] = libDirs
	}
	if backend == "hip" {
		derived["backend"] = "hip"
	}
	return PolystrataResolvedModel{
		ModelAsset:        opts.ModelInput,
		ConfigPath:        filepath.Join(opts.OutDir, "strata-candidate.json"),
		DerivedConfig:     derived,
		ContextSize:       resolvedContext,
		FallbackTokenizer: tokDir,
		ServedModel:       resolvedServed,
		Backend:           backend,
	}, nil
}

// ResolvePolystrataModel resolves a GGUF file, strata-*.json config, or pack directory
// against a PolyStrata installation. Official Strata installations delegate to ResolveStrataModel.
func ResolvePolystrataModel(opts PolystrataResolveOptions) (PolystrataResolvedModel, error) {
	if strVal(opts.Installation["family"]) == "strata" {
		return ResolveStrataModel(opts)
	}
	system := normalizeHostOS(opts.System)
	includeVision := true
	if opts.IncludeVision != nil {
		includeVision = *opts.IncludeVision
	}
	port := opts.Port
	if port == 0 {
		port = DefaultServePort
	}
	if cfgFile := selectPolystrataConfig(opts.ModelInput); cfgFile != "" {
		return resolveExistingPolystrataJSON(opts, cfgFile, system, includeVision)
	}
	if isRegularFile(opts.ModelInput) {
		switch lowerSuffix(opts.ModelInput) {
		case ".gguf":
			return resolveDirectPolystrataGGUF(opts, system, port)
		case ".strata":
			return PolystrataResolvedModel{}, provisioning.NewPrepError("polystrata_config_required", 2, nil)
		default:
			return PolystrataResolvedModel{}, provisioning.NewPrepError("polystrata_model_unsupported", 2, nil)
		}
	}
	if isDir(opts.ModelInput) {
		return PolystrataResolvedModel{}, provisioning.NewPrepError("polystrata_config_required", 2, nil)
	}
	return PolystrataResolvedModel{}, provisioning.NewPrepError("polystrata_model_unsupported", 2, nil)
}
