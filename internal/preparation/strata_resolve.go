package preparation

import (
	"context"
	"errors"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/provisioning"
)

// ResolveStrataModel resolves a Qwen4 GGUF file, strata-*.json config, or pack
// directory exclusively against an official Strata Terminal installation.
func ResolveStrataModel(opts PolystrataResolveOptions) (PolystrataResolvedModel, error) {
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
		return resolveExistingStrataJSON(opts, cfgFile, system, includeVision)
	}
	if isRegularFile(opts.ModelInput) {
		switch lowerSuffix(opts.ModelInput) {
		case ".gguf":
			return resolveDirectStrataGGUF(opts, system, port)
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

func resolveExistingStrataJSON(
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
	modelAsset, existingCtx64, modelFlag, fallbackTok, err := config.InspectStrataPayload(payload, baseTuple, true)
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
			isPoly:         false,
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

func resolveDirectStrataGGUF(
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
	if !ok || arch != "qwen4exp" {
		return PolystrataResolvedModel{}, provisioning.NewPrepError("polystrata_gguf_architecture_unsupported", 2, nil)
	}
	return resolveDirectStrataQwen4GGUF(ctx, opts, md, system, port)
}
