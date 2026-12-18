package preparation

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

type candCommunityBundle struct {
	file string
	raw  []byte
	doc  map[string]any
}

type candCommunityAssets struct {
	selected      map[string]any
	enginePath    string
	engineID      config.FileIdentity
	manifestPath  string
	libraryMap    map[string]string
	engineRelease string
}

func candValidateCommunityPlatformInputs(opts CreateCandidateOptions, system string) error {
	darwinBad := system == "Darwin" && (opts.Engine == "" || opts.RuntimeReceipt != "")
	winBad := system == "Windows" && (opts.RuntimeReceipt == "" || opts.Engine != "")
	if darwinBad || winBad {
		return provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return nil
}

func candValidateCommunityArgs(opts CreateCandidateOptions) (string, string, error) {
	if opts.PromptCache != "" {
		return "", "", provisioning.NewPrepError("local_engine_installation_required", 2, nil)
	}
	if opts.ServedModel != "" || opts.MaxTokens != nil || opts.TimeoutSeconds != nil || opts.ServicePID != nil {
		return "", "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if opts.Profile != "" && opts.Profile != "context-speed" {
		return "", "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if (opts.Profile != "") != (opts.ContextSize != nil) {
		return "", "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if (opts.ModelRepo != "" && strings.TrimSpace(opts.ModelRepo) == "") ||
		(opts.ModelRevision != "" && strings.TrimSpace(opts.ModelRevision) == "") {
		return "", "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	pairs, err := candRequestedTargetPairs(opts)
	if err != nil || len(pairs) != 1 {
		return "", "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return pairs[0][0], pairs[0][1], nil
}

func candAdjustCommunityContextSize(selected, bundle, metadata map[string]any, reasoningMode string) map[string]any {
	targetTokens := min(candBundleTargetMaxTokens(bundle, reasoningMode), MaxGenerationTokens)
	curCtx, _ := strictInt(selected["context_size"])
	if int64(targetTokens) <= curCtx {
		return selected
	}
	arch := strVal(metadata["general.architecture"])
	var modelCtx int64
	if v, ok := strictInt(metadata[arch+".context_length"]); ok && v > 0 {
		modelCtx = v
	}
	raised := int64(targetTokens)
	if modelCtx > 0 {
		clamped := min(int64(targetTokens), modelCtx)
		if curCtx > clamped {
			raised = curCtx
		} else {
			raised = clamped
		}
	}
	out := deepCopyMap(selected)
	out["context_size"] = raised
	return out
}

func candResolveCommunityAssets(
	ctx context.Context, opts CreateCandidateOptions, system string, directMode bool,
	selected map[string]any, out, results string,
) (candCommunityAssets, error) {
	if system == "Darwin" {
		var err error
		if !directMode {
			selected, err = candFreshMacOS(ctx, selected, results, opts)
			if err != nil {
				return candCommunityAssets{}, err
			}
		}
		enginePath, err := evidence.ResolvePathStrict(opts.Engine)
		if err != nil {
			return candCommunityAssets{}, err
		}
		libMap, engID, err := candCollectDarwinLibraries(ctx, enginePath)
		if err != nil {
			return candCommunityAssets{}, err
		}
		if len(libMap) <= 1 || (strVal(selected["mode"]) == "metal" && libMap["libggml-metal.dylib"] == "") {
			return candCommunityAssets{}, provisioning.NewPrepError("invalid_library_manifest", 2, nil)
		}
		stdout, stderr, err := candQueryLlamaVersion(ctx, enginePath, candLlamaServerVerRe, opts)
		if err != nil {
			return candCommunityAssets{}, err
		}
		release, err := candResolveLlamaServerRelease(stdout, stderr)
		if err != nil {
			return candCommunityAssets{}, err
		}
		return candCommunityAssets{
			selected:      selected,
			enginePath:    enginePath,
			engineID:      engID,
			manifestPath:  filepath.Join(out, "engine-sha256.json"),
			libraryMap:    libMap,
			engineRelease: release,
		}, nil
	}
	prof, enginePath, manifestPath, err := candVerifyReceipt(opts.RuntimeReceipt, strVal(selected["mode"]))
	if err != nil {
		return candCommunityAssets{}, err
	}
	if _, _, err := candQueryLlamaVersion(ctx, enginePath, candVersionPatternRe, opts); err != nil {
		return candCommunityAssets{}, err
	}
	return candCommunityAssets{
		selected:      selected,
		enginePath:    enginePath,
		manifestPath:  manifestPath,
		libraryMap:    prof.libraries,
		engineRelease: engines.Release,
	}, nil
}

func candResolveCommunityReasoningMode(opts CreateCandidateOptions) (string, error) {
	rawMode, err := candEffectiveReasoningMode(opts)
	if err != nil {
		return "", err
	}
	defaultMode := "on"
	if opts.Profile == "context-speed" {
		defaultMode = "off"
	}
	mode := rawMode
	if mode == "" {
		mode = defaultMode
	}
	if (mode != "off" && mode != "on") || (opts.Profile == "context-speed" && mode == "on") {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return mode, nil
}

func candBuildCommunityPlatformConfig(
	ctx context.Context, opts CreateCandidateOptions, system string,
	inp candCommunityInputs, assets candCommunityAssets, bundleDoc map[string]any,
) (map[string]any, error) {
	var cfg map[string]any
	if system == "Darwin" {
		cfg = candBuildMacOSConfig(inp, assets.manifestPath, assets.engineRelease, candEnvironmentSnapshot(ctx, opts))
	} else {
		cfg = candBuildWindowsConfig(inp, engines.Release, assets.manifestPath)
	}
	if opts.Profile == "context-speed" {
		if err := candApplyContextSpeedRecipe(cfg, inp.metadata, opts.ContextSize); err != nil {
			return nil, err
		}
		if err := candVerifyContextSpeedExperiment(cfg, bundleDoc); err != nil {
			return nil, err
		}
	} else {
		execSec := cfg["execution"].(map[string]any)
		execSec["timeout_seconds"] = int64(candDefaultBundleTimeoutSeconds(bundleDoc, inp.reasoningMode))
	}
	return cfg, nil
}

func candWriteCommunityCandidateDir(
	ctx context.Context, rawOut, preflight, system string, cfg map[string]any,
	bundle candCommunityBundle, inputs []string, assets candCommunityAssets,
	modelID, engineID config.FileIdentity, templateRaw []byte,
	templatePath, resolvedBundlePath, results string,
) (map[string]any, error) {
	if err := config.ValidateRuntimeConfig(cfg); err != nil {
		return nil, err
	}
	outDir, err := candOpenNewDir(rawOut, append(append([]string(nil), inputs...), modelID.Path))
	if err != nil {
		return nil, err
	}
	defer outDir.close()

	if bundle.raw != nil {
		if _, err := outDir.writeFile(strVal(bundle.doc["bundle_id"])+".json", bundle.raw); err != nil {
			return nil, err
		}
	}
	if _, err := outDir.writeFile("chat-template.jinja", templateRaw); err != nil {
		return nil, err
	}
	tplRec, err := config.HashFile(ctx, templatePath, "")
	if err != nil || tplRec.SHA256 != evidence.SHA256Bytes(templateRaw) {
		return nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	if system == "Darwin" {
		if _, err := outDir.writeJSON("engine-sha256.json", assets.libraryMap); err != nil {
			return nil, err
		}
	}
	candidatePath := filepath.Join(outDir.path, "candidate.toml")
	if err := config.WriteVerifiedTOML(candidatePath, cfg); err != nil {
		return nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	if err := outDir.verifyIdentity(); err != nil {
		return nil, err
	}

	details := candBaseDetails(outDir.path)
	details["candidate"] = candidatePath
	details["template"] = templatePath
	details["runtime_library_manifest"] = assets.manifestPath
	details["bundle"] = resolvedBundlePath
	details["results"] = results
	details["model"] = modelID.Path
	details["engine_sha256"] = engineID.SHA256
	details["mode"] = strVal(assets.selected["mode"])
	details["preparation"] = filepath.Join(outDir.path, "preparation.json")
	details["description"] = config.DescribeLegacyConfig(cfg)
	if preflight != "" {
		if resolvedPF, rErr := evidence.ResolvePath(preflight); rErr == nil {
			details["device_preflight"] = resolvedPF
		}
	}
	return outDir.finish("preparation.json", "config_candidate.v1", details)
}

// CreateCommunityCandidate creates an unbound community / context-speed candidate
// directory matching config/community_candidates.py:create on Darwin arm64 and Windows x64.
func CreateCommunityCandidate(ctx context.Context, opts CreateCandidateOptions) (map[string]any, error) {
	if err := candCheckCtx(ctx); err != nil {
		return nil, err
	}
	plat, err := candRequirePlatform(
		opts,
		provisioning.PlatformPair{System: "Darwin", Arch: "arm64"},
		provisioning.PlatformPair{System: "Windows", Arch: "x64"},
	)
	if err != nil {
		return nil, err
	}
	bundleArg, rawOut, err := candValidateCommunityArgs(opts)
	if err != nil {
		return nil, err
	}
	directMode := opts.Workspace == "" && opts.Preflight == "" && opts.Model != "" && opts.Results != ""
	preflight, bundleFile, resultsRaw := opts.Preflight, bundleArg, opts.Results
	if !directMode {
		preflight, bundleFile, resultsRaw, err = candResolveCommunityInputs(opts)
		if err != nil {
			return nil, err
		}
	}
	if err := candValidateCommunityPlatformInputs(opts, plat.System); err != nil {
		return nil, err
	}

	bundle := candCommunityBundle{file: bundleFile}
	if _, statErr := os.Stat(bundleFile); !filepath.IsAbs(bundleFile) && statErr != nil {
		_, bundle.raw, bundle.doc, err = candResolveRegisteredBundle(bundleFile)
		if err != nil {
			return nil, err
		}
	}
	localBundleInput := ""
	if bundle.raw == nil {
		localBundleInput = bundle.file
	}
	inputs := []string{preflight, localBundleInput, opts.Engine, opts.RuntimeReceipt, opts.ModelSourceRecord}
	out, err := candValidateNewPath(rawOut, inputs)
	if err != nil {
		return nil, err
	}
	results, err := evidence.ResolvePath(resultsRaw)
	if err != nil {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if isRelativeTo(results, out) {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if info, sErr := os.Stat(results); sErr == nil && !info.IsDir() {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}

	var selected map[string]any
	if directMode {
		resolvedModel, rErr := evidence.ResolvePathStrict(opts.Model)
		if rErr != nil {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		selected, err = candDirectModelSelection(ctx, resolvedModel, results, plat.System, opts)
	} else {
		targetCtx, ctxErr := candTargetContextSize(opts)
		if ctxErr != nil {
			return nil, ctxErr
		}
		selected, err = candSelectedPreflight(preflight, plat.System, targetCtx)
	}
	if err != nil {
		return nil, err
	}
	if bundle.raw == nil {
		provisioning.SyncWorkspaceBundlePath(bundle.file)
		resolvedBF, rErr := evidence.ResolvePathStrict(bundle.file)
		if rErr != nil {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		bundle.doc, err = candLoadLocalBundle(resolvedBF)
		if err != nil {
			return nil, err
		}
	}

	assets, err := candResolveCommunityAssets(ctx, opts, plat.System, directMode, selected, out, results)
	if err != nil {
		return nil, err
	}
	engineID := assets.engineID
	if engineID.SHA256 == "" {
		engineID, err = config.HashFile(ctx, assets.enginePath, "")
		if err != nil {
			return nil, wrapPrepError(err)
		}
	}
	modelID, err := candStatIdentity(strVal(assets.selected["model_path"]))
	if err != nil {
		return nil, wrapPrepError(err)
	}
	if _, err := candValidateNewPath(rawOut, append(append([]string(nil), inputs...), modelID.Path)); err != nil {
		return nil, err
	}
	metadata, templateRaw, err := candReadGGUFTemplate(modelID.Path)
	if err != nil {
		return nil, err
	}
	repo, revision, err := candSourceDeclaration(opts.ModelSourceRecord, modelID, opts.ModelRepo, opts.ModelRevision)
	if err != nil {
		return nil, err
	}
	reasoningMode, err := candResolveCommunityReasoningMode(opts)
	if err != nil {
		return nil, err
	}
	finalSelected := assets.selected
	if opts.Profile != "context-speed" {
		finalSelected = candAdjustCommunityContextSize(assets.selected, bundle.doc, metadata, reasoningMode)
	}
	port, err := candEffectivePort(opts)
	if err != nil {
		return nil, err
	}
	selCtx, _ := strictInt(finalSelected["context_size"])
	maxTokens := candResolveBundleMaxTokens(bundle.doc, int(selCtx), nil, reasoningMode)
	resolvedBundlePath := ""
	if bundle.raw != nil {
		resolvedBundlePath = filepath.Join(out, strVal(bundle.doc["bundle_id"])+".json")
	} else {
		resolvedBundlePath, err = evidence.ResolvePathStrict(bundle.file)
		if err != nil {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	templatePath := filepath.Join(out, "chat-template.jinja")
	inp := candCommunityInputs{
		selected:      finalSelected,
		model:         modelID,
		metadata:      metadata,
		templateRaw:   templateRaw,
		templatePath:  templatePath,
		engine:        engineID,
		bundlePath:    resolvedBundlePath,
		bundleVersion: strVal(bundle.doc["version"]),
		results:       results,
		repo:          repo,
		revision:      revision,
		port:          port,
		maxTokens:     maxTokens,
		reasoningMode: reasoningMode,
	}
	cfg, err := candBuildCommunityPlatformConfig(ctx, opts, plat.System, inp, assets, bundle.doc)
	if err != nil {
		return nil, err
	}
	return candWriteCommunityCandidateDir(
		ctx, rawOut, preflight, plat.System, cfg, bundle, inputs, assets,
		modelID, engineID, templateRaw, templatePath, resolvedBundlePath, results,
	)
}

func candTargetContextSize(opts CreateCandidateOptions) (int64, error) {
	if opts.ContextSize == nil {
		return 0, nil
	}
	if opts.Profile == "context-speed" && config.ContextSpeedCases()[*opts.ContextSize] == "" {
		return 0, provisioning.NewPrepError("context_unsupported", 2, nil)
	}
	if *opts.ContextSize <= 0 {
		return 0, nil
	}
	return int64(*opts.ContextSize), nil
}

func candRecommendationBlockedError(rec map[string]any) error {
	if rec != nil {
		if reason := strVal(rec["reason"]); reason != "" {
			return provisioning.NewPrepError(reason, 2, nil)
		}
	}
	return provisioning.NewPrepError("device_preflight_blocked", 2, nil)
}

func candCheckModelsContextCapacity(models []map[string]any, preferredPath string, targetContext int64) error {
	if targetContext <= 0 {
		return nil
	}
	available := make([]map[string]any, 0, len(models))
	var preferred map[string]any
	for _, m := range models {
		if strVal(m["status"]) != "available" || m["chat_template_available"] == false {
			continue
		}
		available = append(available, m)
		if preferredPath != "" && strVal(m["path"]) == preferredPath {
			preferred = m
		}
	}
	if len(available) == 0 {
		return nil
	}
	checkList := available
	if preferred != nil {
		checkList = []map[string]any{preferred}
	}
	bestMax := int64(0)
	for _, m := range checkList {
		maxCtx, ok := strictInt(m["context_length"])
		known := ok && maxCtx > 0
		if !known {
			if p := strVal(m["path"]); p != "" {
				if meta, _, err := candReadGGUFTemplate(p); err == nil {
					known = true
					arch := strVal(meta["general.architecture"])
					if v, okM := strictInt(meta[arch+".context_length"]); okM && v > 0 {
						maxCtx = v
					}
				}
			}
		}
		if !known || maxCtx >= targetContext {
			return nil
		}
		if maxCtx > bestMax {
			bestMax = maxCtx
		}
	}
	if bestMax > 0 {
		return provisioning.NewPrepError("model_context_unsupported", 2, map[string]any{
			"requested_context_size": targetContext,
			"max_context_size":       bestMax,
		})
	}
	return provisioning.NewPrepError("model_context_unsupported", 2, nil)
}
