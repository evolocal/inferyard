package preparation

import (
	"context"
	"os"
	"path/filepath"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

type candBatchContext struct {
	opts             CreateCandidateOptions
	installation     map[string]any
	runtime          map[string]any
	inferredMode     string
	engineLocator    string
	family           string
	system           string
	modelInput       string
	results          string
	port             int
	reusingManaged   bool
	environment      map[string]any
	resolvedMode     string
	budgetMode       string
	batchContext     int
	polystrataMinCtx *int
}

type candPreparedLaunch struct {
	model                string
	args                 []string
	cwd                  string
	context              int
	served               string
	backend              string
	fallbackTokenizer    string
	polystrataCfgPath    string
	polystrataCfgSHA     string
	derivedPolystrataCfg map[string]any
	polystrataLogPath    string
	omlxBase             string
}

func candResolveModelDefaults(ctx context.Context, bctx *candBatchContext, out string) (candPreparedLaunch, error) {
	if isStrataFamily(bctx.family) {
		candParent, _ := splitRawParentBase(out)
		logRoot := candParent
		if gp, name := splitRawParentBase(candParent); name == "candidates" {
			logRoot = gp
		}
		psLogPath := filepath.Join(logRoot, "logs", "polystrata-engine.log")
		resolveOpts := PolystrataResolveOptions{
			Ctx:            ctx,
			Installation:   bctx.installation,
			ModelInput:     bctx.modelInput,
			OutDir:         out,
			ContextSize:    bctx.opts.ContextSize,
			System:         bctx.system,
			ServedModel:    bctx.opts.ServedModel,
			Port:           bctx.port,
			IncludeVision:  BoolPtr(false),
			ManagedLogPath: psLogPath,
			MinContext:     bctx.polystrataMinCtx,
			GPUProbe:       bctx.opts.GPUProbe,
		}
		var (
			res PolystrataResolvedModel
			err error
		)
		if bctx.family == "strata" {
			res, err = ResolveStrataModel(resolveOpts)
		} else {
			res, err = ResolvePolystrataModel(resolveOpts)
		}
		if err != nil {
			return candPreparedLaunch{}, err
		}
		var cfgBytes []byte
		if res.DerivedConfig != nil {
			cfgBytes, err = canonicaljson.MarshalCompact(res.DerivedConfig)
		} else {
			cfgBytes, err = os.ReadFile(res.ConfigPath)
		}
		if err != nil {
			return candPreparedLaunch{}, provisioning.NewPrepError("polystrata_config_invalid", 2, nil)
		}
		return candPreparedLaunch{
			model:                res.ModelAsset,
			context:              res.ContextSize,
			served:               res.ServedModel,
			backend:              res.Backend,
			fallbackTokenizer:    res.FallbackTokenizer,
			polystrataCfgPath:    res.ConfigPath,
			polystrataCfgSHA:     evidence.SHA256Bytes(cfgBytes),
			derivedPolystrataCfg: res.DerivedConfig,
			polystrataLogPath:    psLogPath,
		}, nil
	}
	served := bctx.opts.ServedModel
	if served == "" {
		if bctx.family == "omlx" {
			served = pathBaseRaw(bctx.modelInput)
		} else {
			served = "inferyard-local-model"
		}
	}
	return candPreparedLaunch{
		model:   bctx.modelInput,
		context: bctx.batchContext,
		served:  served,
		backend: candDefaultNonStrataBackend(ctx, bctx),
	}, nil
}

func candResolveTargetLaunch(
	ctx context.Context, bctx *candBatchContext, out string, cachedAdopted *candAdoptedService,
) (candPreparedLaunch, *candAdoptedService, error) {
	spec, err := candResolveModelDefaults(ctx, bctx, out)
	if err != nil {
		return candPreparedLaunch{}, cachedAdopted, err
	}
	if bctx.reusingManaged {
		if cachedAdopted == nil {
			cachedAdopted, err = candAdoptRunningManagedService(candAdoptTarget{
				pid:               *bctx.opts.ServicePID,
				system:            bctx.system,
				family:            bctx.family,
				installation:      bctx.installation,
				runtime:           bctx.runtime,
				expectedModel:     spec.model,
				context:           spec.context,
				served:            spec.served,
				fallbackTokenizer: spec.fallbackTokenizer,
			}, bctx.opts)
			if err != nil {
				return candPreparedLaunch{}, nil, err
			}
		}
		spec.args = append([]string(nil), cachedAdopted.args...)
		spec.cwd = cachedAdopted.cwd
		spec.context = cachedAdopted.context
		spec.served = cachedAdopted.served
		spec.fallbackTokenizer = cachedAdopted.fallbackTokenizer
		if isStrataFamily(bctx.family) {
			spec.polystrataCfgPath = cachedAdopted.polystrataCfgPath
			spec.polystrataCfgSHA = cachedAdopted.polystrataCfgSHA
			spec.derivedPolystrataCfg = nil
		} else if bctx.family == "llama-cpp" {
			spec.backend = candInferLlamaCppBackend(
				ctx, spec.args, bctx.system, strVal(bctx.installation["executable"]), bctx.opts,
			)
		}
		return spec, cachedAdopted, nil
	}
	if bctx.family == "omlx" {
		spec.omlxBase = filepath.Join(out, "omlx-base")
	}
	var plePaths []string
	if bctx.family == "llama-cpp" {
		var pleErr error
		if plePaths, pleErr = resolveLlamaCppPLEPaths(spec.model); pleErr != nil {
			return candPreparedLaunch{}, cachedAdopted, pleErr
		}
	}
	launch, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation:     bctx.installation,
		ModelPath:        spec.model,
		PLEPaths:         plePaths,
		ServedModel:      spec.served,
		ContextSize:      spec.context,
		Port:             bctx.port,
		PolystrataConfig: spec.polystrataCfgPath,
		OMLXBasePath:     spec.omlxBase,
		Standalone:       false,
		Backend:          spec.backend,
		System:           bctx.system,
		StateDir:         bctx.opts.MLXStateDir,
		DarwinNoMetal:    bctx.opts.DarwinNoMetal,
	})
	if err != nil {
		return candPreparedLaunch{}, cachedAdopted, err
	}
	spec.args = launch.StartupArgs
	if len(bctx.opts.ExtraArgs) > 0 {
		cleaned, cleanErr := SanitizeExtraArgsWithLAN(bctx.opts.ExtraArgs, false)
		if cleanErr != nil {
			return candPreparedLaunch{}, cachedAdopted, provisioning.NewPrepError(cleanErr.Error(), 2, nil)
		}
		if bctx.family == "mlx-lm" {
			if vErr := engines.ValidateFormalMLXExtraArgs(cleaned); vErr != nil {
				return candPreparedLaunch{}, cachedAdopted, provisioning.NewPrepError("mlx_lm_extra_args_unsupported", 2, nil)
			}
		}
		spec.args = MergeExtraServiceFlags(bctx.family, spec.args, cleaned)
	}
	spec.cwd = launch.WorkingDirectory
	return spec, cachedAdopted, nil
}

func candWriteLocalCandidateDir(
	ctx context.Context, bctx *candBatchContext, target candBundleTarget,
	cfg map[string]any, spec candPreparedLaunch, runtimeBytes, templateRaw []byte, declSHA string,
) (map[string]any, map[string]any, error) {
	roots := []string{bctx.engineLocator, bctx.modelInput}
	if target.bundleRaw == nil {
		roots = append(roots, target.resolvedPath)
	}
	outDir, err := candOpenNewDir(target.rawOut, roots)
	if err != nil {
		return nil, nil, err
	}
	defer outDir.close()

	if target.bundleRaw != nil {
		if _, err := outDir.writeFile(pathBaseRaw(target.resolvedPath), target.bundleRaw); err != nil {
			return nil, nil, err
		}
	}
	if _, err := outDir.writeFile("installation.json", runtimeBytes); err != nil {
		return nil, nil, err
	}
	if _, err := outDir.writeFile("chat-template.jinja", templateRaw); err != nil {
		return nil, nil, err
	}
	if spec.omlxBase != "" {
		if _, err := outDir.mkdir("omlx-base"); err != nil {
			return nil, nil, err
		}
	}
	if spec.derivedPolystrataCfg != nil {
		if spec.polystrataLogPath != "" {
			if err := os.MkdirAll(filepath.Dir(spec.polystrataLogPath), 0o700); err != nil {
				return nil, nil, provisioning.NewPrepError("io_error", 4, nil)
			}
		}
		derivedBytes, err := canonicaljson.MarshalCompact(spec.derivedPolystrataCfg)
		if err != nil {
			return nil, nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
		}
		if _, err := outDir.writeFile("strata-candidate.json", derivedBytes); err != nil {
			return nil, nil, err
		}
	}
	candidatePath := filepath.Join(outDir.path, "candidate.toml")
	if err := config.WriteVerifiedTOML(candidatePath, cfg); err != nil {
		return nil, nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	if err := outDir.verifyIdentity(); err != nil {
		return nil, nil, err
	}

	details := candBaseDetails(outDir.path)
	details["candidate"] = candidatePath
	details["installation"] = filepath.Join(target.out, "installation.json")
	details["declaration_sha256"] = declSHA
	details["family"] = bctx.family
	details["model"] = spec.model
	details["bundle"] = target.resolvedPath
	if spec.polystrataCfgPath != "" {
		details["polystrata_config"] = spec.polystrataCfgPath
	}
	savedDetails, err := outDir.finish("preparation.json", "local-engine-candidate.v1", details)
	if err != nil {
		return nil, nil, err
	}
	desc, err := config.DescribeCandidate(ctx, candidatePath, config.DescribeOptions{StateDir: bctx.opts.MLXStateDir})
	if err != nil {
		return nil, nil, wrapPrepError(err)
	}
	bundleID := strVal(target.bundle["bundle_id"])
	if bundleID == "" {
		bundleID = pathStem(target.resolvedPath)
	}
	prepared := map[string]any{
		"bundle":      target.resolvedPath,
		"bundle_id":   bundleID,
		"out":         outDir.path,
		"candidate":   candidatePath,
		"description": desc,
	}
	return savedDetails, prepared, nil
}

func candBuildBatchContext(ctx context.Context, opts CreateCandidateOptions) (*candBatchContext, []candBundleTarget, error) {
	rawMode, err := candValidateLocalOpts(opts)
	if err != nil {
		return nil, nil, err
	}
	inst, rt, inferredMode, engineLocator, err := candResolveEngineSource(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	family := strVal(inst["family"])
	allowed := []provisioning.PlatformPair{{System: "Darwin", Arch: "arm64"}}
	switch {
	case isStrataFamily(family) || family == "llama-cpp":
		allowed = []provisioning.PlatformPair{
			{System: "Darwin", Arch: "arm64"},
			{System: "Linux", Arch: "x64"},
			{System: "Windows", Arch: "x64"},
		}
	case family == "vllm":
		allowed = []provisioning.PlatformPair{
			{System: "Darwin", Arch: "arm64"},
			{System: "Linux", Arch: "x64"},
		}
	}
	plat, err := candRequirePlatform(opts, allowed...)
	if err != nil {
		return nil, nil, err
	}
	modelInput, err := evidence.ResolvePathStrict(opts.Model)
	if err != nil {
		return nil, nil, provisioning.NewPrepError("local_engine_model_unreadable", 2, nil)
	}
	results, err := evidence.ResolvePath(opts.Results)
	if err != nil {
		return nil, nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if info, sErr := os.Stat(results); sErr == nil && !info.IsDir() {
		return nil, nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	targets, err := candExtractBundleTargets(opts, engineLocator, modelInput, results)
	if err != nil {
		return nil, nil, err
	}
	port, err := candEffectivePort(opts)
	if err != nil {
		return nil, nil, err
	}
	reusingManaged := opts.ServicePID != nil
	resolvedMode, budgetMode := candReasoningModes(family, rawMode, modelInput)
	batchCtx := DefaultContextSize
	if opts.ContextSize != nil {
		batchCtx = *opts.ContextSize
	} else if !reusingManaged {
		batchCtx = candDefaultBatchContext(targets, budgetMode, modelInput)
	}
	var psMinCtx *int
	if opts.ContextSize == nil && !reusingManaged {
		v := candBatchTargetMaxTokens(targets, budgetMode)
		psMinCtx = &v
	}
	return &candBatchContext{
		opts:             opts,
		installation:     inst,
		runtime:          rt,
		inferredMode:     inferredMode,
		engineLocator:    engineLocator,
		family:           family,
		system:           plat.System,
		modelInput:       modelInput,
		results:          results,
		port:             port,
		reusingManaged:   reusingManaged,
		environment:      candEnvironmentSnapshot(ctx, opts),
		resolvedMode:     resolvedMode,
		budgetMode:       budgetMode,
		batchContext:     batchCtx,
		polystrataMinCtx: psMinCtx,
	}, targets, nil
}

// CreateLocalCandidates creates one or more unbound local-engine candidate directories
// (batch 1:1 --bundle/--out pairs, optional --service-pid live adoption, and inline
// local-engine-description.v2), matching config/local_engines/candidate.py:create.
func CreateLocalCandidates(ctx context.Context, opts CreateCandidateOptions) (map[string]any, error) {
	if err := candCheckCtx(ctx); err != nil {
		return nil, err
	}
	bctx, targets, err := candBuildBatchContext(ctx, opts)
	if err != nil {
		return nil, err
	}
	var (
		cachedDisplayName string
		cachedTemplateRaw []byte
		cachedTemplateSHA string
		cachedAdopted     *candAdoptedService
		firstDetails      map[string]any
		preparedList      = make([]any, 0, len(targets))
	)
	for _, target := range targets {
		if err := candCheckCtx(ctx); err != nil {
			return nil, err
		}
		var spec candPreparedLaunch
		spec, cachedAdopted, err = candResolveTargetLaunch(ctx, bctx, target.out, cachedAdopted)
		if err != nil {
			return nil, err
		}
		if cachedTemplateRaw == nil {
			cachedDisplayName, cachedTemplateRaw, err = candReadModelTemplate(spec.model, spec.fallbackTokenizer)
			if err != nil {
				return nil, err
			}
			cachedTemplateSHA = evidence.SHA256Bytes(cachedTemplateRaw)
		}
		cfg, runtimeBytes, declSHA, err := candBuildLocalConfig(bctx, target, spec, cachedDisplayName, cachedTemplateSHA)
		if err != nil {
			return nil, err
		}
		savedDetails, prepared, err := candWriteLocalCandidateDir(
			ctx, bctx, target, cfg, spec, runtimeBytes, cachedTemplateRaw, declSHA,
		)
		if err != nil {
			return nil, err
		}
		if firstDetails == nil {
			firstDetails = deepCopyMap(savedDetails)
		}
		preparedList = append(preparedList, prepared)
	}
	firstDetails["candidates"] = preparedList
	return firstDetails, nil
}
