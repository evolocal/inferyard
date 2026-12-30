package preparation

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

const (
	strataQwen4PLETensor     = "per_layer_token_embd.weight"
	strataQwen4TrunkBlocks   = 40
	strataQwen4ExpertCount   = 256
	strataQwen4ProfileSlots  = strataQwen4TrunkBlocks * strataQwen4ExpertCount
	strataQwen4ProfileSize   = 24 + 2*strataQwen4ProfileSlots*4
	strataQwen4PrepStampName = "inferyard-qwen4-prep.json"
)

var (
	strataPrepTmpSeq         atomic.Uint64
	polystrataBuildJSONNames = []string{"BUILD.json", "BUILD-poly.json", "BUILD-q36.json"}
	polystrataEngineRelDirs  = [][]string{{"terminal", "engine-poly"}, {"terminal", "engine"}, {"terminal", "engine-cuda12"}, {"engine", "build-metal"}, {"engine-poly"}, {"build-metal"}, {"engine"}}
	q4LiteRoles              = map[string]string{"component:strata-q4-lite": "strata", "component:strata-q4-lite/strata-q4-lite": "strata_q4"}
	safeDerivedKeys          = []string{
		"engine", "exe", "args", "cwd", "tokenizer", "model_name", "display_name", "port", "parallel", "backend",
		"gpu", "gpus_asked", "hip_ordinal", "layer_split", "split_skip_if_fits", "lib_dirs", "cuda",
		"tool_call_recovery", "sampling", "vision", "env", "reasoning_budget_tokens", "reasoning_close_retry",
		"reasoning_loop_recovery", "effort_position", "anthropic_thinking", "arch", "effort", "thinking",
		"reasoning_effort", "drafting", "shape_title", "qwen4_mtp", "qwen4_mtp_mode", "qwen4_mtp_spec", "qwen4_loop", "loop_direct_t1",
		"inferyard_tuning",
	}
	rebindPathFlags = map[string]bool{"--model": true, "--native": true, "--native-dense-gguf": true, "--loop-adapter": true, "--pack": true, "--ple-gguf": true, "--embd-gguf": true, "--draft-model": true, "--mmproj": true}
	derivedPathKeys = []string{"qwen4_mtp", "qwen4_loop", "gguf", "gguf_path", "model_path", "weights_path", "model_dir", "pack_dir", "weights_dir", "tokenizer", "tokenizer_path", "tokenizer_dir"}
	slugNonAlnumRe  = regexp.MustCompile(`[^a-z0-9]+`)
)

func strataErr(reason string) (PolystrataResolvedModel, error) {
	return PolystrataResolvedModel{}, provisioning.NewPrepError(reason, 2, nil)
}

func ResolvePolystrataModel(opts PolystrataResolveOptions) (PolystrataResolvedModel, error) {
	return resolveStrataOrPolyWithMode(opts, strVal(opts.Installation["family"]) == "strata")
}

func ResolveStrataModel(opts PolystrataResolveOptions) (PolystrataResolvedModel, error) {
	return resolveStrataOrPolyWithMode(opts, true)
}

func inspectStrataOrPoly(isStrata bool, payload map[string]any, bases []string, strict bool) (string, *int64, string, string, error) {
	if isStrata {
		return config.InspectStrataPayload(payload, bases, strict)
	}
	return config.InspectPolystrataPayload(payload, bases, strict)
}

func findStrataEngineBinary(isStrata, isPoly bool, root, system string) string {
	if isStrata {
		bins := config.FindStrataEngineBinaries(root, system, "")
		return firstNonEmpty(bins["strata"], bins["strata_q4"])
	}
	bins := config.FindPolystrataOnlyEngineBinaries(root, system, "")
	return map[bool]string{true: bins["poly"], false: firstNonEmpty(bins["strata"], bins["poly"])}[isPoly]
}

func appendUniqueResolvedDir(dst []string, seen map[string]bool, p string) []string {
	if res := resolveStrictOrEmpty(p); isRealDir(p) && res != "" && !seen[res] {
		seen[res] = true
		return append(dst, res)
	}
	return dst
}

func inRoots(p string, roots []string) bool {
	return slices.ContainsFunc(roots, func(r string) bool { return fileio.IsWithinRoot(p, r) })
}

func resolveStrataOrPolyWithMode(opts PolystrataResolveOptions, isStrata bool) (PolystrataResolvedModel, error) {
	system, includeVision, port := normalizeHostOS(opts.System), opts.IncludeVision == nil || *opts.IncludeVision, opts.Port
	if port == 0 {
		port = DefaultServePort
	}
	if cfgFile := selectPolystrataConfig(opts.ModelInput); cfgFile != "" {
		return resolveExistingStrataOrPolyJSON(opts, cfgFile, system, includeVision, isStrata)
	}
	if fileio.IsRegularFile(opts.ModelInput) && config.IsGGUFPath(opts.ModelInput) {
		return resolveDirectStrataOrPolyGGUF(opts, system, port, isStrata)
	}
	if fileio.IsDir(opts.ModelInput) || (fileio.IsRegularFile(opts.ModelInput) && lowerSuffix(opts.ModelInput) == ".strata") {
		return strataErr("polystrata_config_required")
	}
	return strataErr("polystrata_model_unsupported")
}

func resolveExistingStrataOrPolyJSON(opts PolystrataResolveOptions, configFile, system string, includeVision, isStrata bool) (PolystrataResolvedModel, error) {
	parsed, err := readStrictJSON(configFile, "polystrata_config_invalid")
	payload, ok := asMap(parsed)
	if err != nil || !ok {
		return strataErr("polystrata_config_invalid")
	}
	baseTuple := polystrataBases(opts.Installation, configFile)
	modelAsset, existingCtx64, modelFlag, fallbackTok, err := inspectStrataOrPoly(isStrata, payload, baseTuple, true)
	if err != nil {
		return PolystrataResolvedModel{}, wrapPrepError(err)
	}
	if modelAsset == "" {
		if modelAsset = firstNonEmpty(map[bool]string{true: opts.ModelInput}[fileio.IsDir(opts.ModelInput)], fallbackConfigDirAsset(configFile)); modelAsset == "" {
			return strataErr("polystrata_config_model_missing")
		}
	}
	if instFam, target := strVal(opts.Installation["family"]), configTargetFamily(payload, configFile); isStrataFamily(instFam) && target != "" && target != instFam {
		return strataErr("polystrata_model_unsupported")
	}
	isPoly := !isStrata && isPolyConfig(payload)
	if isPoly && fileio.IsRegularFile(modelAsset) && config.IsGGUFPath(modelAsset) {
		if md, rErr := config.ReadGGUFMetadata(modelAsset); rErr != nil {
			return strataErr("invalid_input")
		} else if !config.PolystrataSupportedGGUFArchs[strVal(md["general.architecture"])] {
			return strataErr("polystrata_gguf_architecture_unsupported")
		}
	}
	effExisting := UpstreamDefaultContext
	if existingCtx64 != nil {
		effExisting = int(*existingCtx64)
	}
	effOverride := opts.ContextSize
	if effOverride == nil {
		if raised := raiseContextForTarget(effExisting, opts.MinContext, modelAsset); raised > effExisting {
			effOverride = &raised
		}
	}
	resolvedCtx := effExisting
	if effOverride != nil {
		resolvedCtx = *effOverride
	}
	jsonModelName := strings.TrimSpace(strVal(payload["model_name"]))
	if opts.ServedModel != "" && jsonModelName != "" && opts.ServedModel != jsonModelName && config.IsQwen4Payload(payload) {
		return strataErr("polystrata_served_model_alias_unsupported")
	}
	resolvedServed := firstNonEmpty(opts.ServedModel, jsonModelName, "inferyard-local-model")
	instRoot := resolveStrictOrEmpty(strVal(opts.Installation["working_directory"]))
	if instRoot == "" {
		return strataErr("local_engine_cwd_invalid")
	}
	rawDD := strVal(opts.Installation["data_dir"])
	dataDir := map[bool]string{true: resolveStrictOrEmpty(rawDD)}[rawDD != "" && isRealDir(rawDD)]
	runtimeRoots := installationRuntimeRoots(opts.Installation)
	origBases := config.OrderedBases(payload, baseTuple, true)
	targetExe, exeRebound := "", false
	if trimmed := strings.TrimSpace(strVal(payload["exe"])); strings.HasPrefix(trimmed, "component:strata-q4-lite") {
		if comp := resolveQ4LiteReference(instRoot, trimmed, system, strings.ToLower(strings.TrimSpace(strVal(payload["backend"])))); isStrata && comp != "" && inRoots(comp, runtimeRoots) {
			targetExe, exeRebound = comp, true
		} else {
			return strataErr("local_engine_polystrata_engine_missing")
		}
	} else if resolved := resolveRef(trimmed, origBases); resolved != "" && inRoots(resolved, runtimeRoots) {
		targetExe = resolved
	} else if cand := findStrataEngineBinary(isStrata, isPoly, instRoot, system); cand != "" && inRoots(cand, runtimeRoots) {
		targetExe, exeRebound = cand, true
	} else {
		return strataErr("local_engine_polystrata_engine_missing")
	}
	exeDir, _ := splitRawParentBase(targetExe)
	srcBackend := normalizeStrataBackend(strVal(payload["backend"]))
	if exeRebound && srcBackend != "" {
		if expected := map[bool]string{true: "metal", false: readBuildBackend(instRoot, exeDir, system)}[system == "Darwin"]; expected != "" && srcBackend != expected {
			return strataErr("polystrata_backend_unsupported")
		}
	}
	var reboundVision map[string]any
	var visionRebound bool
	if includeVision {
		if reboundVision, visionRebound, err = rebindVision(payload, targetExe, system, runtimeRoots, origBases); err != nil {
			return PolystrataResolvedModel{}, err
		}
	}
	rewrittenArgs, epRebound, argVisionStripped := rewriteConfigArgs(payload, instRoot, dataDir, origBases, exeRebound, includeVision)
	discoveredLibs := discoverPolystrataLibDirs(opts.Installation, targetExe, system, firstNonEmpty(srcBackend, readBuildBackend(instRoot, exeDir, system)))
	existingLibs, _ := stringSliceFromAny(payload["lib_dirs"])
	cwdP := strings.TrimSpace(strVal(payload["cwd"]))
	cwdOutside := cwdP != "" && (!isRealDir(cwdP) || !fileio.IsWithinRoot(resolveStrictOrEmpty(cwdP), instRoot))
	_, hasVision := payload["vision"]
	winNeedsLibs := system == "Windows" && len(existingLibs) == 0 && len(discoveredLibs) > 0
	backend := selectPolystrataBackend(opts.Installation, system, exeDir, strings.ToLower(strings.TrimSpace(strVal(payload["backend"]))), opts.GPUProbe)
	hasStrataTune := opts.StrataTune != nil && !opts.StrataTune.IsEmpty()
	if !((effOverride != nil && (existingCtx64 == nil || int(*existingCtx64) != *effOverride)) ||
		(opts.ServedModel != "" && opts.ServedModel != jsonModelName) || exeRebound || visionRebound || epRebound ||
		(!includeVision && (hasVision || argVisionStripped)) ||
		(opts.ManagedLogPath != "" && strVal(payload["log"]) != opts.ManagedLogPath) || cwdOutside || winNeedsLibs || hasStrataTune) {
		return PolystrataResolvedModel{ModelAsset: modelAsset, ConfigPath: configFile, ContextSize: resolvedCtx, FallbackTokenizer: fallbackTok, ServedModel: resolvedServed, Backend: backend}, nil
	}
	derived := map[string]any{}
	for _, k := range safeDerivedKeys {
		if v, exists := payload[k]; exists {
			derived[k] = deepCopyAny(v)
		}
	}
	logicalExe := strVal(payload["exe"])
	derived["exe"], derived["cwd"], derived["model_name"] = map[bool]string{true: logicalExe, false: targetExe}[strings.HasPrefix(logicalExe, "component:strata-q4-lite")], instRoot, resolvedServed
	if !includeVision {
		delete(derived, "vision")
	} else if reboundVision != nil {
		derived["vision"] = reboundVision
	}
	if opts.ManagedLogPath != "" {
		derived["log"] = opts.ManagedLogPath
	}
	_, hasBuildMeta := readPolystrataBuildJSON(exeDir, false)
	if _, derivedHasLibs := derived["lib_dirs"]; (exeRebound && (derivedHasLibs || hasBuildMeta || len(discoveredLibs) > 0)) || winNeedsLibs {
		newLibs, seenLib := append([]string(nil), discoveredLibs...), make(map[string]bool, len(discoveredLibs))
		for _, s := range newLibs {
			seenLib[s] = true
		}
		origCheckout := ""
		if rawCwd := strings.TrimSpace(strVal(payload["cwd"])); filepath.IsAbs(rawCwd) {
			origCheckout = rawCwd
		} else if rawExe := strings.TrimSpace(strVal(payload["exe"])); filepath.IsAbs(rawExe) {
			p1, _ := splitRawParentBase(rawExe)
			origCheckout, _ = splitRawParentBase(p1)
		}
		origRes, origErr := evidence.ResolvePath(origCheckout)
		for _, entry := range existingLibs {
			trimmed := strings.TrimSpace(entry)
			res := resolveStrictOrEmpty(trimmed)
			if trimmed == "" || !isRealDir(trimmed) || res == "" || seenLib[res] ||
				(origCheckout != "" && origCheckout != instRoot && (fileio.IsWithinRoot(trimmed, origCheckout) || (origErr == nil && fileio.IsWithinRoot(res, origRes)))) {
				continue
			}
			seenLib[res], newLibs = true, append(newLibs, res)
		}
		if len(newLibs) > 0 || derivedHasLibs {
			derived["lib_dirs"] = newLibs
		}
	}
	if rewrittenArgs != nil {
		if strings.HasPrefix(modelFlag, "--") {
			rewrittenArgs = rewriteStartupOption(rewrittenArgs, []string{modelFlag}, modelFlag, modelAsset)
		}
		ctxFlag := map[bool]string{true: "--max-ctx", false: "--max-context"}[slices.ContainsFunc(rewrittenArgs, func(a string) bool { return a == "--max-ctx" || strings.HasPrefix(a, "--max-ctx=") })]
		derived["args"] = rewriteStartupOption(rewrittenArgs, []string{ctxFlag}, ctxFlag, strconv.Itoa(resolvedCtx))
	} else {
		derived["context"] = resolvedCtx
	}
	if strings.HasPrefix(modelFlag, "key:") {
		derived[modelFlag[4:]] = modelAsset
	}
	for _, key := range derivedPathKeys {
		if res := resolveRef(strings.TrimSpace(strVal(payload[key])), origBases); res != "" {
			derived[key] = res
			if (key == "tokenizer" || key == "tokenizer_path" || key == "tokenizer_dir") && derived["tokenizer"] == nil {
				derived["tokenizer"] = res
			}
		}
	}
	if hasStrataTune {
		derived, err = ApplyStrataTuneOverlay(derived, *opts.StrataTune)
		if err != nil {
			return PolystrataResolvedModel{}, wrapPrepError(err)
		}
	}
	return PolystrataResolvedModel{
		ModelAsset: modelAsset, ConfigPath: filepath.Join(opts.OutDir, "strata-candidate.json"), DerivedConfig: derived,
		ContextSize: resolvedCtx, FallbackTokenizer: fallbackTok, ServedModel: resolvedServed, Backend: backend,
	}, nil
}

func finalizeDirectStrataDerived(opts PolystrataResolveOptions, md map[string]any, modelAsset, binPath, tokDir, system string, derived map[string]any, setHipOnly bool) PolystrataResolvedModel {
	exeDir, _ := splitRawParentBase(binPath)
	backend := selectPolystrataBackend(opts.Installation, system, exeDir, "", opts.GPUProbe)
	resolvedCtx := raiseContextForTarget(DefaultContextSize, opts.MinContext, modelAsset)
	if opts.ContextSize != nil && *opts.ContextSize > 0 {
		resolvedCtx = *opts.ContextSize
	}
	resolvedServed := firstNonEmpty(opts.ServedModel, strVal(md["general.name"]), pathStem(opts.ModelInput))
	derived["model_name"] = resolvedServed
	if args, ok := derived["args"].([]string); ok {
		derived["args"] = append(args, "--max-context", strconv.Itoa(resolvedCtx))
	}
	for k, v := range map[string]string{"log": opts.ManagedLogPath, "tokenizer": tokDir} {
		if v != "" {
			derived[k] = v
		}
	}
	if libDirs := discoverPolystrataLibDirs(opts.Installation, binPath, system, backend); len(libDirs) > 0 {
		derived["lib_dirs"] = libDirs
	}
	if !setHipOnly || backend == "hip" {
		derived["backend"] = backend
	}
	return PolystrataResolvedModel{
		ModelAsset: modelAsset, ConfigPath: filepath.Join(opts.OutDir, "strata-candidate.json"),
		DerivedConfig: derived, ContextSize: resolvedCtx, FallbackTokenizer: tokDir, ServedModel: resolvedServed, Backend: backend,
	}
}

func resolveDirectStrataOrPolyGGUF(opts PolystrataResolveOptions, system string, port int, isStrata bool) (PolystrataResolvedModel, error) {
	ctx := opts.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	md, err := config.ReadGGUFMetadataContext(ctx, opts.ModelInput, "qwen4exp.block_count", "qwen4exp.nextn_predict_layers", "qwen4exp.expert_count", "split.count", "split.no")
	if err != nil {
		if cerr, ok := unwrapContextErr(ctx, err); ok {
			return PolystrataResolvedModel{}, cerr
		}
		return strataErr("invalid_input")
	}
	arch := strVal(md["general.architecture"])
	if isStrata {
		if arch != "qwen4exp" {
			return strataErr("polystrata_gguf_architecture_unsupported")
		}
		return resolveDirectStrataQwen4GGUF(ctx, opts, md, system, port)
	}
	if !config.PolystrataSupportedGGUFArchs[arch] {
		return strataErr("polystrata_gguf_architecture_unsupported")
	}
	if arch == "qwen4exp" {
		return strataErr("polystrata_config_required")
	}
	root := strVal(opts.Installation["working_directory"])
	polyExe := config.FindPolystrataOnlyEngineBinaries(root, system, "")["poly"]
	if polyExe == "" {
		return strataErr("local_engine_polystrata_engine_missing")
	}
	derived := map[string]any{"exe": polyExe, "args": []string{"--model", opts.ModelInput}, "cwd": root, "port": port}
	if opts.IncludeVision == nil || *opts.IncludeVision {
		if comp := config.ResolveModelCompanions(opts.ModelInput); comp.HasMissingMMProj() {
			return strataErr("mmproj_companion_missing")
		} else if len(comp.MMProjPaths) > 0 {
			if vexe := findStrataVisionBinary(polyExe, system, installationRuntimeRoots(opts.Installation)); vexe != "" {
				derived["vision"] = map[string]any{"exe": vexe, "mmproj": comp.MMProjPaths[0], "model": opts.ModelInput}
			}
		}
	}
	return finalizeDirectStrataDerived(opts, md, opts.ModelInput, polyExe, discoverPolystrataTokenizerDir(opts.Installation, opts.ModelInput), system,
		derived, true), nil
}

func polystrataDeclaredContext(installation map[string]any, modelInput string) (*int, error) {
	cfgFile := selectPolystrataConfig(modelInput)
	if cfgFile == "" {
		return nil, nil
	}
	parsed, err := readStrictJSON(cfgFile, "polystrata_config_invalid")
	payload, ok := asMap(parsed)
	if err != nil || !ok {
		return nil, err
	}
	_, existingCtx, _, _, err := inspectStrataOrPoly(strVal(installation["family"]) == "strata", payload, polystrataBases(installation, cfgFile), true)
	if err != nil || existingCtx == nil {
		return nil, wrapPrepError(err)
	}
	return IntPtr(int(*existingCtx)), nil
}

func selectPolystrataConfig(modelInput string) string {
	if fileio.IsRegularFile(modelInput) {
		return map[bool]string{true: resolveStrictOrEmpty(modelInput)}[lowerSuffix(modelInput) == ".json"]
	}
	match := ""
	for _, e := range readDirEntries(modelInput) {
		if n := e.Name(); strings.HasPrefix(n, "strata") && lowerSuffix(n) == ".json" {
			if cand := evidence.JoinRaw(modelInput, n); fileio.IsRegularFile(cand) {
				if match != "" {
					return ""
				}
				match = cand
			}
		}
	}
	return resolveStrictOrEmpty(match)
}

func resolveRef(raw string, bases []string) string {
	if raw == "" {
		return ""
	}
	if filepath.IsAbs(raw) {
		return resolveStrictOrEmpty(raw)
	}
	for _, base := range bases {
		if res := resolveStrictOrEmpty(evidence.JoinRaw(base, raw)); res != "" {
			return res
		}
	}
	return ""
}

func polystrataBases(installation map[string]any, configFile string) []string {
	parent, _ := splitRawParentBase(configFile)
	if dd := strVal(installation["data_dir"]); dd != "" {
		return []string{strVal(installation["working_directory"]), parent, dd}
	}
	return []string{strVal(installation["working_directory"]), parent}
}

func fallbackConfigDirAsset(configFile string) string {
	parent, _ := splitRawParentBase(configFile)
	if fileio.IsRegularFile(evidence.JoinRaw(parent, "tokenizer_config.json")) || fileio.IsRegularFile(evidence.JoinRaw(parent, "chat_template.jinja")) {
		return resolveStrictOrEmpty(parent)
	}
	return ""
}

func slugName(text string) string {
	return strings.Trim(slugNonAlnumRe.ReplaceAllString(strings.ToLower(text), "-"), "-")
}

func isPolyConfig(payload map[string]any) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(strVal(payload["exe"])), `\`, "/"))
	return payload["engine"] == "strata-poly" || (norm != "" && (strings.Contains("/"+norm+"/", "/engine-poly/") || pathStem(norm) == "strata-poly" || pathStem(norm) == "strata-glm"))
}

func configTargetFamily(payload map[string]any, configFile string) string {
	if config.IsQwen4Payload(payload) || strings.HasPrefix(strings.TrimSpace(strVal(payload["exe"])), "component:strata-q4-lite") {
		return "strata"
	}
	if isPolyConfig(payload) {
		return "polystrata"
	}
	cands := []string{strVal(payload["exe"]), strVal(payload["cwd"]), configFile}
	if args, ok := payload["args"].([]any); ok {
		for _, flag := range []string{"--pack", "--native", "--model"} {
			if v, ok := config.ExtractArgValue(args, flag); ok {
				cands = append(cands, v)
			}
		}
	}
	for _, raw := range cands {
		parts := strings.Split(strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")), "/")
		if slices.ContainsFunc(parts, func(p string) bool {
			return p == "polystrata" || p == "polystrata-data" || strings.HasPrefix(p, "polystrata-")
		}) {
			return "polystrata"
		}
		if slices.ContainsFunc(parts, func(p string) bool { return p == "strata-data" || strings.HasPrefix(p, "strata-v") }) ||
			(slices.Contains(parts, "components") && slices.Contains(parts, "q4_lite")) {
			return "strata"
		}
	}
	return ""
}

func validTokenizerDir(p string) string {
	if p == "" || fileio.IsLinkedPath(p) {
		return ""
	}
	if fileio.IsRegularFile(p) && pathBaseRaw(p) == "vocab.json" {
		p, _ = splitRawParentBase(p)
	}
	return map[bool]string{true: resolveStrictOrEmpty(p)}[fileio.IsDir(p) && fileio.IsRegularFile(evidence.JoinRaw(p, "vocab.json"))]
}

func discoverPolystrataTokenizerDir(installation map[string]any, modelInput string) string {
	root, dataDir, modelResolved := strVal(installation["working_directory"]), strVal(installation["data_dir"]), resolveStrictOrEmpty(modelInput)
	if modelResolved == "" {
		return ""
	}
	searchDirs := []string{root, filepath.Join(root, "install"), firstNonEmpty(config.VersionedTerminal(root), filepath.Join(root, "terminal"))}
	if dataDir != "" && fileio.IsDir(dataDir) {
		mSub := filepath.Join(dataDir, "models")
		searchDirs = append(searchDirs, dataDir, mSub)
		for _, e := range readDirEntries(mSub) {
			if child := filepath.Join(mSub, e.Name()); isRealDir(child) {
				searchDirs = append(searchDirs, child)
			}
		}
	}
	seenCfg, cfgFiles := map[string]bool{}, []string(nil)
	for _, dir := range searchDirs {
		if !isRealDir(dir) && dir != root && dir != dataDir {
			continue
		}
		for _, name := range listMatchingDirNames(dir, "strata-*.json", false) {
			if res := resolveStrictOrEmpty(filepath.Join(dir, name)); res != "" && fileio.IsRegularFile(res) && !seenCfg[res] {
				seenCfg[res], cfgFiles = true, append(cfgFiles, res)
			}
		}
	}
	sort.Strings(cfgFiles)
	isStrata := strVal(installation["family"]) == "strata"
	for _, cfgFile := range cfgFiles {
		if parsed, rErr := readStrictJSON(cfgFile, "polystrata_config_invalid"); rErr == nil {
			if payload, ok := asMap(parsed); ok {
				if asset, _, _, tok, iErr := inspectStrataOrPoly(isStrata, payload, polystrataBases(installation, cfgFile), false); iErr == nil && asset == modelResolved {
					if res := validTokenizerDir(tok); res != "" {
						return res
					}
				}
			}
		}
	}
	modelParent, _ := splitRawParentBase(modelInput)
	if res := validTokenizerDir(evidence.JoinRaw(modelParent, "tokenizer")); res != "" {
		return res
	}
	bestRank, bestNegLen, bestRes, sl, ss := 99, 0, "", strings.ToLower(pathStem(modelInput)), slugName(pathStem(modelInput))
	for _, packsDir := range []string{filepath.Join(dataDir, "packs"), filepath.Join(root, "terminal", "data", "packs"), filepath.Join(root, "data", "packs")} {
		if packsDir == "packs" {
			continue
		}
		for _, e := range readDirEntries(packsDir) {
			child, res := filepath.Join(packsDir, e.Name()), validTokenizerDir(filepath.Join(packsDir, e.Name(), "tokenizer"))
			if !isRealDir(child) || res == "" {
				continue
			}
			nl, ns, rank := strings.ToLower(e.Name()), slugName(e.Name()), 99
			if nl == sl || (ss != "" && ns == ss) {
				rank = 0
			} else if strings.HasSuffix(nl, "-"+sl) || (ss != "" && strings.HasSuffix(ns, "-"+ss)) {
				rank = 1
			} else if len(ns) >= 3 && (strings.Contains(sl, nl) || strings.Contains(ss, ns)) {
				rank = 2
			}
			if negLen := -len(ns); rank < bestRank || (rank == bestRank && (negLen < bestNegLen || (negLen == bestNegLen && (bestRes == "" || res < bestRes)))) {
				bestRank, bestNegLen, bestRes = rank, negLen, res
			}
		}
	}
	return bestRes
}

func raiseContextForTarget(baseCtx int, targetTokens *int, modelPath string) int {
	if targetTokens == nil || *targetTokens <= baseCtx {
		return baseCtx
	}
	needed, modelCtx := min(*targetTokens, MaxGenerationTokens), 0
	if fileio.IsRegularFile(modelPath) && config.IsGGUFPath(modelPath) {
		if md, err := config.ReadGGUFMetadata(modelPath); err == nil {
			modelCtx = int(ggufMaxContext(md))
		}
	} else if lim := directoryContextLimit(modelPath); fileio.IsDir(modelPath) && lim != nil {
		modelCtx = *lim
	}
	if modelCtx > 0 {
		return max(baseCtx, min(needed, modelCtx))
	}
	return needed
}

func readPolystrataBuildJSON(dir string, rejectSymlink bool) (map[string]any, bool) {
	for _, fname := range polystrataBuildJSONNames {
		p := evidence.JoinRaw(dir, fname)
		info, err := os.Stat(p)
		if (rejectSymlink && !fileio.IsRegularNonSymlink(p)) || err != nil || !info.Mode().IsRegular() || info.Size() > 64*1024 {
			continue
		}
		if val, ok := decodeJSONValueFile(p); ok {
			if data, okM := asMap(val); okM {
				return data, true
			}
		}
		if rejectSymlink {
			return nil, true
		}
	}
	return nil, false
}

func discoverPolystrataLibDirs(installation map[string]any, targetExe, system, backend string) []string {
	var result []string
	seen, isCUDA := map[string]bool{}, backend == "" || backend == "cuda"
	exeDir, _ := splitRawParentBase(targetExe)
	if meta, _ := readPolystrataBuildJSON(exeDir, true); meta != nil {
		for _, key := range map[bool][]string{true: {"lib_dirs", "cuda_dirs"}, false: {"lib_dirs"}}[isCUDA] {
			items, _ := stringSliceFromAny(meta[key])
			for _, rel := range items {
				if rel = strings.TrimSpace(rel); rel != "" {
					result = appendUniqueResolvedDir(result, seen, evidence.JoinRaw(exeDir, rel))
				}
			}
		}
	}
	if (system != "Windows" && system != "Linux") || !isCUDA {
		return result
	}
	instRoot, seenVenvs := strVal(installation["working_directory"]), map[string]bool{}
	venvCands := []string{filepath.Join(instRoot, ".venv"), filepath.Join(instRoot, "terminal", ".venv")}
	if exeRaw := strings.TrimSpace(strVal(installation["executable"])); exeRaw != "" {
		exeParent, _ := splitRawParentBase(exeRaw)
		if vp, name := splitRawParentBase(exeParent); fileio.IsRegularFile(evidence.JoinRaw(vp, "pyvenv.cfg")) || strings.EqualFold(name, "scripts") || strings.EqualFold(name, "bin") {
			venvCands = append([]string{vp}, venvCands...)
		}
	}
	for _, venvDir := range venvCands {
		venvReal := resolveStrictOrEmpty(venvDir)
		if !isRealDir(venvDir) || venvReal == "" || seenVenvs[venvReal] {
			continue
		}
		seenVenvs[venvReal] = true
		var nvRoots []string
		if system == "Windows" {
			nvRoots = []string{filepath.Join(venvReal, "Lib", "site-packages", "nvidia")}
		} else {
			for _, e := range readDirEntries(filepath.Join(venvReal, "lib")) {
				if p := filepath.Join(venvReal, "lib", e.Name()); strings.HasPrefix(e.Name(), "python") && isRealDir(p) {
					nvRoots = append(nvRoots, filepath.Join(p, "site-packages", "nvidia"))
				}
			}
			sort.Strings(nvRoots)
		}
		for _, nvDir := range nvRoots {
			if !isRealDir(nvDir) {
				continue
			}
			pkgEnts := readDirEntries(nvDir)
			sort.Slice(pkgEnts, func(i, j int) bool { return pkgEnts[i].Name() < pkgEnts[j].Name() })
			for _, pkgEnt := range pkgEnts {
				pkgDir := filepath.Join(nvDir, pkgEnt.Name())
				for _, sub := range map[bool][]string{true: {filepath.Join(pkgDir, "bin", "x86_64"), filepath.Join(pkgDir, "bin")}, false: {filepath.Join(pkgDir, "lib")}}[system == "Windows"] {
					if isRealDir(pkgDir) && isRealDir(sub) && slices.ContainsFunc(readDirEntries(sub), func(f os.DirEntry) bool {
						ext := filepath.Ext(f.Name())
						return fileio.IsRegularNonSymlink(filepath.Join(sub, f.Name())) &&
							((system == "Windows" && strings.EqualFold(ext, ".dll")) || (system != "Windows" && (ext == ".so" || strings.Contains(f.Name(), ".so."))))
					}) {
						result = appendUniqueResolvedDir(result, seen, sub)
					}
				}
			}
		}
	}
	return result
}

func readBuildBackend(root, engineDir, system string) string {
	dirs := append([]string{engineDir}, config.Q4LiteEngineDirs(root, system)...)
	for _, rel := range polystrataEngineRelDirs {
		dirs = append(dirs, filepath.Join(append([]string{root}, rel...)...))
	}
	for _, dir := range append(dirs, root) {
		if dir != "" {
			if data, found := readPolystrataBuildJSON(dir, false); found {
				return normalizeStrataBackend(strVal(data["backend"]))
			}
		}
	}
	return ""
}

func resolveQ4LiteReference(root, reference, system, backend string) string {
	role, ok := q4LiteRoles[reference]
	if !ok {
		return ""
	}
	backend = firstNonEmpty(backend, map[bool]string{true: "metal", false: "cuda"}[system == "Darwin"])
	binName := map[bool]string{true: "strata-q4-lite", false: "strata"}[role == "strata_q4"] + map[bool]string{true: ".exe"}[system == "Windows"]
	for _, p := range config.Q4LiteEngineDirs(root, system) {
		if name := filepath.Base(p); strings.HasSuffix(name, "-"+backend) || strings.Contains(name, "-"+backend+"-") {
			if cand := filepath.Join(p, binName); !fileio.IsLinkedPath(cand) && isUsableBinary(cand, system) {
				return resolveStrictOrEmpty(cand)
			}
			return ""
		}
	}
	return ""
}

func selectPolystrataBackend(installation map[string]any, system, engineDir, explicitBackend string, gpuProbe func(context.Context, string) map[string]any) string {
	if system == "Darwin" {
		return "metal"
	}
	if explicitBackend == "cuda" || explicitBackend == "hip" || explicitBackend == "cpu" {
		return explicitBackend
	}
	root := strVal(installation["working_directory"])
	if engineDir == "" {
		isStrata := strVal(installation["family"]) == "strata"
		if chosen := findStrataEngineBinary(isStrata, !isStrata, root, system); chosen != "" {
			engineDir, _ = splitRawParentBase(chosen)
		}
	}
	if d := readBuildBackend(root, engineDir, system); d == "cuda" || d == "hip" || d == "cpu" {
		return d
	}
	if gpuProbe == nil {
		gpuProbe = platforms.DetectGPUs
	}
	if gpu := gpuProbe(context.Background(), system); strVal(gpu["status"]) == "observed" {
		for _, vendor := range [][2]string{{"nvidia", "cuda"}, {"amd", "hip"}} {
			if slices.ContainsFunc(mapSliceFromAny(gpu["devices"]), func(d map[string]any) bool { return strings.EqualFold(strVal(d["vendor"]), vendor[0]) }) {
				return vendor[1]
			}
		}
	}
	return "cpu"
}

func installationRuntimeRoots(installation map[string]any) []string {
	rawRoots, _ := stringSliceFromAny(installation["runtime_roots"])
	var runtimeRoots []string
	for _, raw := range rawRoots {
		if res := resolveStrictOrEmpty(raw); strings.TrimSpace(raw) != "" && !fileio.IsLinkedPath(raw) && res != "" {
			runtimeRoots = append(runtimeRoots, res)
		}
	}
	return runtimeRoots
}

func findStrataVisionBinary(targetExe, system string, runtimeRoots []string) string {
	vexeName := "strata-vision" + map[bool]string{true: ".exe"}[system == "Windows"]
	exeDir, _ := splitRawParentBase(targetExe)
	cands := []string{filepath.Join(exeDir, vexeName)}
	for _, r := range runtimeRoots {
		cands = append(cands, filepath.Join(r, vexeName), filepath.Join(r, "bin", vexeName))
	}
	for _, cand := range cands {
		parent, _ := splitRawParentBase(cand)
		if res := resolveStrictOrEmpty(cand); !fileio.IsLinkedPath(parent) && isUsableBinary(cand, system) && res != "" && inRoots(res, runtimeRoots) {
			return res
		}
	}
	return ""
}

func rebindVision(payload map[string]any, targetExe, system string, runtimeRoots, origBases []string) (map[string]any, bool, error) {
	rawVision, ok := asMap(payload["vision"])
	if !ok {
		return nil, false, nil
	}
	vdict := deepCopyMap(rawVision)
	for _, key := range []string{"mmproj", "model"} {
		if res := resolveRef(strings.TrimSpace(strVal(vdict[key])), origBases); res != "" {
			vdict[key] = res
		}
	}
	vexeRaw := strings.TrimSpace(strVal(vdict["exe"]))
	if vexeRaw == "" {
		return vdict, false, nil
	}
	if resolved := resolveRef(vexeRaw, origBases); resolved != "" && inRoots(resolved, runtimeRoots) {
		vdict["exe"] = resolved
		return vdict, false, nil
	}
	if vexe := findStrataVisionBinary(targetExe, system, runtimeRoots); vexe != "" {
		vdict["exe"] = vexe
		return vdict, true, nil
	}
	return nil, false, provisioning.NewPrepError("local_engine_polystrata_engine_missing", 2, nil)
}

func rewriteConfigArgs(payload map[string]any, instRoot, dataDir string, origBases []string, exeRebound, includeVision bool) ([]string, bool, bool) {
	out, ok := stringSliceFromAny(payload["args"])
	if !ok {
		raw, okAny := payload["args"].([]any)
		if !okAny {
			return nil, false, false
		}
		out = make([]string, len(raw))
		for i, item := range raw {
			out[i] = anyToString(item)
		}
	}
	epRebound := false
	for idx := 0; idx < len(out); idx++ {
		flag, val, hasSep := strings.Cut(out[idx], "=")
		if !hasSep {
			if idx+1 >= len(out) {
				continue
			}
			val = out[idx+1]
		}
		trimmed := strings.TrimSpace(val)
		_, isInt := strconv.ParseInt(trimmed, 10, 64)
		newVal, consumed := "", false
		if rebindPathFlags[flag] || (flag == "--mtp" && isInt != nil) {
			newVal, consumed = resolveRef(trimmed, origBases), true
		} else if flag == "--expert-profile" {
			consumed = true
			if trimmed != "" {
				resolvedEP, instEP := resolveRef(trimmed, origBases), ""
				for _, dir := range []string{filepath.Join(config.VersionedTerminal(instRoot), "data"), filepath.Join(instRoot, "terminal", "data"), filepath.Join(instRoot, "data")} {
					if cand := filepath.Join(dir, pathBaseRaw(trimmed)); dir != "data" && !fileio.IsLinkedPath(dir) && fileio.IsRegularNonSymlink(cand) {
						if instEP = resolveStrictOrEmpty(cand); instEP != "" {
							break
						}
					}
				}
				epParent, _ := splitRawParentBase(resolvedEP)
				inInst := resolvedEP != "" && (fileio.IsWithinRoot(resolvedEP, instRoot) || (dataDir != "" && fileio.IsWithinRoot(resolvedEP, dataDir)))
				if resolvedEP == "" || (!inInst && exeRebound && pathBaseRaw(epParent) == "data" && instEP != "") {
					newVal, epRebound = instEP, epRebound || instEP != ""
				} else {
					newVal = resolvedEP
				}
			}
		}
		if consumed && newVal != "" {
			if hasSep {
				out[idx] = flag + "=" + newVal
			} else {
				out[idx+1] = newVal
			}
		}
		if consumed && !hasSep {
			idx++
		}
	}
	if includeVision {
		return out, epRebound, false
	}
	origLen := len(out)
	out = slices.DeleteFunc(out, func(a string) bool { return a == "--vision" || strings.HasPrefix(a, "--vision=") })
	return out, epRebound, len(out) != origLen
}

func strataQwen4SourceDigest(modelPath string) (string, int64, error) {
	canon := canonicalizeExistingPath(modelPath)
	f, err := os.Open(canon)
	if err != nil {
		return "", 0, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", 0, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	size, h := st.Size(), sha256.New()
	_, _ = h.Write(append([]byte(canon), 0))
	_ = binary.Write(h, binary.LittleEndian, uint64(size))
	const chunk = int64(64 * 1024)
	for _, seg := range [][2]int64{{0, min(size, chunk)}, {size - chunk, chunk}} {
		if seg[1] > 0 && seg[0] >= 0 && (seg[0] == 0 || size > chunk) {
			if (seg[0] > 0 && func() bool { _, e := f.Seek(seg[0], io.SeekStart); return e != nil }()) ||
				func() bool { _, e := io.CopyN(h, f, seg[1]); return e != nil }() {
				return "", 0, provisioning.NewPrepError("io_error", 4, nil)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

func strataQwen4PrepCacheValid(prepDir, sourceDigest string, sourceSize int64) bool {
	val, ok := decodeJSONValueFile(filepath.Join(prepDir, strataQwen4PrepStampName))
	s, okM := asMap(val)
	v, okV := strictInt(s["version"])
	sz, okS := strictInt(s["source_size"])
	trunkInfo, err1 := os.Stat(filepath.Join(prepDir, "trunk40.gguf"))
	profInfo, err2 := os.Stat(filepath.Join(prepDir, "expert-profile-40x256.bin"))
	return ok && okM && okV && okS && v == 1 && sz == sourceSize && strVal(s["source_digest"]) == sourceDigest &&
		err1 == nil && trunkInfo.Mode().IsRegular() && trunkInfo.Size() > 0 &&
		err2 == nil && profInfo.Mode().IsRegular() && profInfo.Size() == strataQwen4ProfileSize &&
		fileio.IsRegularFile(filepath.Join(prepDir, "pack", "native_experts.txt")) &&
		fileio.IsRegularFile(filepath.Join(prepDir, "pack", "tokenizer", "vocab.json"))
}

func MatchesStrataQwen4PrepTrunk(sourceModelPath, candidateTrunkPath string) bool {
	if strings.TrimSpace(sourceModelPath) == "" || !filepath.IsAbs(candidateTrunkPath) || filepath.Base(candidateTrunkPath) != "trunk40.gguf" {
		return false
	}
	digest, size, err := strataQwen4SourceDigest(sourceModelPath)
	return err == nil && strataQwen4PrepCacheValid(filepath.Dir(candidateTrunkPath), digest, size)
}

func resolveStrataQwen4PLEPath(ctx context.Context, modelPath string) (string, error) {
	if comp := config.ResolveModelCompanions(modelPath); comp.HasMissingPLE() {
		return "", provisioning.NewPrepError("ple_companion_missing", 2, nil)
	} else if len(comp.PLEPaths) > 0 {
		return canonicalizeExistingPath(comp.PLEPaths[0]), nil
	}
	var cands []string
	if prefix, idx, total, isShard := platforms.ParseGGUFShardFilename(filepath.Base(modelPath)); isShard && idx == 1 {
		parent, siblings := filepath.Dir(modelPath), make([]string, total+1)
		for _, ent := range readDirEntries(parent) {
			if p, i, t, ok := platforms.ParseGGUFShardFilename(ent.Name()); ok && p == prefix && t == total && i >= 2 && i <= total {
				siblings[i] = evidence.JoinRaw(parent, ent.Name())
			}
		}
		cands = slices.DeleteFunc(siblings[2:], func(s string) bool { return s == "" })
	}
	for _, p := range append(cands, modelPath) {
		has, err := config.GGUFHasTensor(ctx, p, strataQwen4PLETensor)
		if cerr, isCtx := unwrapContextErr(ctx, err); isCtx {
			return "", cerr
		}
		if err == nil && has {
			return canonicalizeExistingPath(p), nil
		}
	}
	return "", provisioning.NewPrepError("ple_companion_missing", 2, nil)
}

func resolveDirectStrataQwen4GGUF(ctx context.Context, opts PolystrataResolveOptions, md map[string]any, system string, port int) (PolystrataResolvedModel, error) {
	if err := checkCtx(ctx); err != nil {
		return PolystrataResolvedModel{}, err
	}
	bc, okBC := strictInt(md["qwen4exp.block_count"])
	nMTP, _ := strictInt(md["qwen4exp.nextn_predict_layers"])
	ec, okEC := strictInt(md["qwen4exp.expert_count"])
	if (okBC && bc > 0 && bc-nMTP != strataQwen4TrunkBlocks) || (md["qwen4exp.expert_count"] != nil && (!okEC || ec != strataQwen4ExpertCount)) {
		return strataErr("polystrata_gguf_architecture_unsupported")
	}
	if !platforms.HasCompleteGGUFShards(opts.ModelInput, md) {
		return strataErr("split_gguf_incomplete")
	}
	plePath, err := resolveStrataQwen4PLEPath(ctx, opts.ModelInput)
	if err != nil {
		return PolystrataResolvedModel{}, err
	}
	root := strVal(opts.Installation["working_directory"])
	resolvedBin, termDir := resolveQ4LiteReference(root, "component:strata-q4-lite", system, ""), ""
	if root != "" {
		termDir = canonicalizeExistingPath(firstNonEmpty(config.VersionedTerminal(root), map[bool]string{true: filepath.Join(root, "terminal")}[fileio.IsDir(filepath.Join(root, "terminal", "tools"))], root))
	}
	splitTool, packTool := filepath.Join(termDir, "tools", "qwen4_split_gguf.py"), filepath.Join(termDir, "tools", "iq_pack.py")
	if resolvedBin == "" || termDir == "" || !fileio.IsRegularFile(splitTool) || !fileio.IsRegularFile(packTool) {
		return strataErr("local_engine_polystrata_engine_missing")
	}
	pythonExe := strings.TrimSpace(strVal(opts.Installation["executable"]))
	if pythonExe == "" || (!isUsableBinary(pythonExe, system) && func() bool { _, e := exec.LookPath(pythonExe); return e != nil }()) {
		return strataErr("local_engine_executable_invalid")
	}
	sourceDigest, sourceSize, err := strataQwen4SourceDigest(opts.ModelInput)
	if err != nil {
		return PolystrataResolvedModel{}, err
	}
	stem := slugName(pathStem(opts.ModelInput))
	if len(stem) > 64 {
		stem = strings.TrimRight(stem[:64], "-")
	}
	cacheKey, dd := firstNonEmpty(stem, "qwen4")+"-"+sourceDigest[:12], strings.TrimSpace(strVal(opts.Installation["data_dir"]))
	prepDir := firstNonEmpty(
		map[bool]string{true: filepath.Join(dd, "packs", "inferyard-gguf", cacheKey)}[dd != ""],
		map[bool]string{true: filepath.Join(root, "Strata-data", "packs", "inferyard-gguf", cacheKey)}[root != ""],
		map[bool]string{true: filepath.Join(opts.OutDir, "strata-qwen4-prep", cacheKey)}[opts.OutDir != ""],
	)
	if prepDir == "" {
		return strataErr("invalid_input")
	}
	if fileio.IsDir(prepDir) {
		prepDir = canonicalizeExistingPath(prepDir)
	}
	if _, err := os.Stat(filepath.Join(prepDir, strataQwen4PrepStampName)); err != nil || !strataQwen4PrepCacheValid(prepDir, sourceDigest, sourceSize) {
		if os.MkdirAll(prepDir, 0o755) != nil {
			return PolystrataResolvedModel{}, provisioning.NewPrepError("io_error", 4, nil)
		}
		prepDir = canonicalizeExistingPath(prepDir)
		buf := make([]byte, strataQwen4ProfileSize)
		copy(buf, "STRP")
		for i, v := range []uint32{1, strataQwen4TrunkBlocks, strataQwen4ExpertCount, strataQwen4ProfileSlots, strataQwen4ProfileSlots} {
			binary.LittleEndian.PutUint32(buf[4+i*4:], v)
		}
		for e := uint32(0); e < strataQwen4ExpertCount; e++ {
			for l := uint32(0); l < strataQwen4TrunkBlocks; l++ {
				binary.LittleEndian.PutUint32(buf[24+(e*strataQwen4TrunkBlocks+l)*4:], (e<<16)|l)
				binary.LittleEndian.PutUint32(buf[24+(strataQwen4ProfileSlots+l*strataQwen4ExpertCount+e)*4:], e*strataQwen4TrunkBlocks+l)
			}
		}
		if _, err := writeAtomicFile(ctx, prepDir, "expert-profile-40x256.bin", buf, false); err != nil {
			return PolystrataResolvedModel{}, err
		}
		sep, instEnv, env := string(os.PathListSeparator), envMapFromInstallation(opts.Installation), os.Environ()
		for k, v := range instEnv {
			env = append(env, k+"="+v)
		}
		env = append(env, "PYTHONPATH="+strings.TrimRight(termDir+sep+filepath.Join(termDir, "tools")+sep+strings.TrimSpace(firstNonEmpty(instEnv["PYTHONPATH"], os.Getenv("PYTHONPATH"))), sep))
		nonce := fmt.Sprintf("%d-%d-%d", os.Getpid(), time.Now().UnixNano(), strataPrepTmpSeq.Add(1))
		trunkPath, trunkTmp := filepath.Join(prepDir, "trunk40.gguf"), filepath.Join(prepDir, ".trunk40-"+nonce+".tmp.gguf")
		packDir, packTmp := filepath.Join(prepDir, "pack"), filepath.Join(prepDir, ".pack-"+nonce+".tmp")
		defer func() { _ = os.Remove(trunkTmp); _ = os.RemoveAll(packTmp) }()
		for _, stg := range []struct {
			name, tmp, dst string
			rmDst          bool
			args           []string
		}{
			{"split", trunkTmp, trunkPath, runtime.GOOS == "windows", []string{splitTool, "--gguf", opts.ModelInput, "--out", trunkTmp, "--iq1s-as-iq1m"}},
			{"pack", packTmp, packDir, true, []string{packTool, "--gguf", trunkPath, "--out", packTmp, "--compat-bf16"}},
		} {
			cmd := exec.CommandContext(ctx, pythonExe, stg.args...)
			cmd.Dir, cmd.Env = termDir, env
			if out, rErr := cmd.CombinedOutput(); rErr != nil {
				if cerr, isCtx := unwrapContextErr(ctx, rErr); isCtx {
					return PolystrataResolvedModel{}, cerr
				}
				detail := strings.TrimSpace(string(out))
				if len(detail) > 2048 {
					detail = detail[len(detail)-2048:]
				}
				return PolystrataResolvedModel{}, &provisioning.PreparationError{Reason: "strata_qwen4_prep_failed", Code: 4, Details: map[string]any{"stage": stg.name, "detail": detail}, Err: rErr}
			}
			if (stg.rmDst && os.RemoveAll(stg.dst) != nil) || os.Rename(stg.tmp, stg.dst) != nil {
				return PolystrataResolvedModel{}, provisioning.NewPrepError("io_error", 4, nil)
			}
		}
		if trunkInfo, sErr := os.Stat(trunkPath); sErr != nil || !trunkInfo.Mode().IsRegular() || trunkInfo.Size() <= 0 || !fileio.IsDir(filepath.Join(packDir, "tokenizer")) {
			return PolystrataResolvedModel{}, provisioning.NewPrepError("strata_qwen4_prep_failed", 4, map[string]any{"stage": "verify"})
		}
		if _, err := writeAtomicJSON(ctx, prepDir, strataQwen4PrepStampName, map[string]any{"version": 1, "source_digest": sourceDigest, "source_size": sourceSize}); err != nil {
			return PolystrataResolvedModel{}, err
		}
	}
	trunkPath, packDir := filepath.Join(prepDir, "trunk40.gguf"), filepath.Join(prepDir, "pack")
	res := finalizeDirectStrataDerived(opts, md, trunkPath, resolvedBin, filepath.Join(packDir, "tokenizer"), system,
		buildDirectStrataQwen4Config(termDir, packDir, trunkPath, plePath, prepDir, port, opts.Standalone != nil && *opts.Standalone), false)
	if opts.StrataTune != nil && !opts.StrataTune.IsEmpty() {
		tuned, tErr := ApplyStrataTuneOverlay(res.DerivedConfig, *opts.StrataTune)
		if tErr != nil {
			return PolystrataResolvedModel{}, wrapPrepError(tErr)
		}
		res.DerivedConfig = tuned
	}
	return res, nil
}
