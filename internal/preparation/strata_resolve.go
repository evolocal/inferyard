package preparation

import (
	"context"
	"errors"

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
		return resolveExistingPolystrataJSON(opts, cfgFile, system, includeVision)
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
