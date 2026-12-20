package preparation

import (
	"path/filepath"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

type rebindCtx struct {
	instRoot     string
	dataDir      string
	runtimeRoots []string
	origBases    []string
	system       string
}

type rebindParams struct {
	modelAsset     string
	modelFlag      string
	existingCtx    *int
	resolvedCtx    int
	contextSize    *int
	jsonModelName  string
	resolvedServed string
	servedModel    string
	isPoly         bool
	includeVision  bool
	managedLogPath string
}

func inRoots(p string, roots []string) bool {
	for _, r := range roots {
		if isRelativeTo(p, r) {
			return true
		}
	}
	return false
}

func extractRuntimeRoots(installation map[string]any) []string {
	var rawList []string
	switch x := installation["runtime_roots"].(type) {
	case []string:
		rawList = x
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				rawList = append(rawList, s)
			}
		}
	}
	var out []string
	for _, raw := range rawList {
		if strings.TrimSpace(raw) == "" || isSymlinkPath(raw) {
			continue
		}
		if res, err := evidence.ResolvePathStrict(raw); err == nil {
			out = append(out, res)
		}
	}
	return out
}

func resolveTargetExe(payload map[string]any, ctx rebindCtx, isPoly bool, instFamily string) (string, bool, error) {
	if instFamily == "strata" {
		return resolveStrataTargetExe(payload, ctx)
	}
	return resolvePolystrataTargetExe(payload, ctx, isPoly)
}

func resolveStrataTargetExe(payload map[string]any, ctx rebindCtx) (string, bool, error) {
	if exeRaw, ok := payload["exe"].(string); ok {
		if trimmed := strings.TrimSpace(exeRaw); trimmed != "" {
			if strings.HasPrefix(trimmed, "component:strata-q4-lite") {
				normBackend := ""
				if b, ok := payload["backend"].(string); ok && strings.TrimSpace(b) != "" {
					normBackend = strings.ToLower(strings.TrimSpace(b))
				}
				comp := resolveQ4LiteReference(ctx.instRoot, trimmed, ctx.system, normBackend)
				if comp != "" && inRoots(comp, ctx.runtimeRoots) {
					return comp, true, nil
				}
				return "", false, provisioning.NewPrepError("local_engine_polystrata_engine_missing", 2, nil)
			}
			if resolved := resolveRef(trimmed, ctx.origBases); resolved != "" && inRoots(resolved, ctx.runtimeRoots) {
				return resolved, false, nil
			}
		}
	}
	bins := config.FindStrataEngineBinaries(ctx.instRoot, ctx.system, "")
	cand := bins["strata"]
	if cand == "" {
		cand = bins["strata_q4"]
	}
	if cand == "" || !inRoots(cand, ctx.runtimeRoots) {
		return "", false, provisioning.NewPrepError("local_engine_polystrata_engine_missing", 2, nil)
	}
	return cand, true, nil
}

func resolvePolystrataTargetExe(payload map[string]any, ctx rebindCtx, isPoly bool) (string, bool, error) {
	if exeRaw, ok := payload["exe"].(string); ok {
		if trimmed := strings.TrimSpace(exeRaw); trimmed != "" {
			if strings.HasPrefix(trimmed, "component:strata-q4-lite") {
				return "", false, provisioning.NewPrepError("local_engine_polystrata_engine_missing", 2, nil)
			}
			if resolved := resolveRef(trimmed, ctx.origBases); resolved != "" && inRoots(resolved, ctx.runtimeRoots) {
				return resolved, false, nil
			}
		}
	}
	bins := config.FindPolystrataOnlyEngineBinaries(ctx.instRoot, ctx.system, "")
	cand := bins["strata"]
	if isPoly {
		cand = bins["poly"]
	}
	if cand == "" && !isPoly {
		cand = bins["poly"]
	}
	if cand == "" || !inRoots(cand, ctx.runtimeRoots) {
		return "", false, provisioning.NewPrepError("local_engine_polystrata_engine_missing", 2, nil)
	}
	return cand, true, nil
}

func rebindVision(payload map[string]any, targetExe string, ctx rebindCtx) (map[string]any, bool, error) {
	rawVision, ok := payload["vision"].(map[string]any)
	if !ok || rawVision == nil {
		return nil, false, nil
	}
	vdict := deepCopyMap(rawVision)
	for _, key := range []string{"mmproj", "model"} {
		if val, ok := vdict[key].(string); ok && strings.TrimSpace(val) != "" {
			if res := resolveRef(strings.TrimSpace(val), ctx.origBases); res != "" {
				vdict[key] = res
			}
		}
	}
	vexeRaw, ok := vdict["exe"].(string)
	if !ok || strings.TrimSpace(vexeRaw) == "" {
		return vdict, false, nil
	}
	if resolved := resolveRef(strings.TrimSpace(vexeRaw), ctx.origBases); resolved != "" && inRoots(resolved, ctx.runtimeRoots) {
		vdict["exe"] = resolved
		return vdict, false, nil
	}
	vexeName := "strata-vision"
	if ctx.system == "Windows" {
		vexeName = "strata-vision.exe"
	}
	exeDir, _ := splitRawParentBase(targetExe)
	cands := []string{filepath.Join(exeDir, vexeName)}
	for _, r := range ctx.runtimeRoots {
		cands = append(cands, filepath.Join(r, vexeName))
	}
	for _, r := range ctx.runtimeRoots {
		cands = append(cands, filepath.Join(r, "bin", vexeName))
	}
	for _, cand := range cands {
		parent, _ := splitRawParentBase(cand)
		if !isSymlinkPath(parent) && isUsableBinary(cand, ctx.system) {
			if res, err := evidence.ResolvePathStrict(cand); err == nil && inRoots(res, ctx.runtimeRoots) {
				vdict["exe"] = res
				return vdict, true, nil
			}
		}
	}
	return nil, false, provisioning.NewPrepError("local_engine_polystrata_engine_missing", 2, nil)
}

func needsDerivedConfig(
	payload map[string]any, ctx rebindCtx, exeRebound, visionRebound, argVisionStripped, epRebound bool,
	discoveredLibs []string, p rebindParams,
) bool {
	if p.contextSize != nil && (p.existingCtx == nil || *p.existingCtx != *p.contextSize) {
		return true
	}
	if p.servedModel != "" && p.servedModel != p.jsonModelName {
		return true
	}
	if exeRebound || visionRebound || epRebound {
		return true
	}
	_, hasVision := payload["vision"]
	if !p.includeVision && (hasVision || argVisionStripped) {
		return true
	}
	if p.managedLogPath != "" {
		if logVal, ok := payload["log"].(string); !ok || logVal != p.managedLogPath {
			return true
		}
	}
	if cwdOutsideInstall(payload, ctx.instRoot) {
		return true
	}
	return ctx.system == "Windows" && !hasNonEmptyLibDirs(payload) && len(discoveredLibs) > 0
}

func rebindOrKeepPolystrataConfig(
	payload, installation map[string]any, outDir string, origBases []string, system string, p rebindParams,
) (string, map[string]any, string, error) {
	instRoot, err := evidence.ResolvePathStrict(strVal(installation["working_directory"]))
	if err != nil {
		return "", nil, "", provisioning.NewPrepError("local_engine_cwd_invalid", 2, nil)
	}
	dataDir := ""
	if rawDD := strVal(installation["data_dir"]); rawDD != "" && isRealDir(rawDD) {
		if res, rErr := evidence.ResolvePathStrict(rawDD); rErr == nil {
			dataDir = res
		}
	}
	ctx := rebindCtx{
		instRoot:     instRoot,
		dataDir:      dataDir,
		runtimeRoots: extractRuntimeRoots(installation),
		origBases:    origBases,
		system:       system,
	}
	targetExe, exeRebound, err := resolveTargetExe(payload, ctx, p.isPoly, strVal(installation["family"]))
	if err != nil {
		return "", nil, "", err
	}
	if exeRebound {
		if err := checkReboundBackend(payload, ctx, targetExe); err != nil {
			return "", nil, "", err
		}
	}
	var (
		reboundVision map[string]any
		visionRebound bool
	)
	if p.includeVision {
		reboundVision, visionRebound, err = rebindVision(payload, targetExe, ctx)
		if err != nil {
			return "", nil, "", err
		}
	}
	rewrittenArgs, epRebound, argVisionStripped := rewriteConfigArgs(payload, ctx, exeRebound, p.includeVision)
	discoveredLibs := discoverPolystrataLibDirs(
		installation, targetExe, ctx.system, effectiveConfigBackend(payload, instRoot, targetExe, ctx.system),
	)
	if !needsDerivedConfig(payload, ctx, exeRebound, visionRebound, argVisionStripped, epRebound, discoveredLibs, p) {
		return "", nil, targetExe, nil
	}

	derived := buildDerivedPayload(payload, ctx, targetExe, reboundVision, p)
	applyDerivedLibs(derived, payload, ctx, targetExe, discoveredLibs, exeRebound)
	populateDerivedFields(derived, payload, ctx, rewrittenArgs, p)
	return filepath.Join(outDir, "strata-candidate.json"), derived, targetExe, nil
}

func buildDerivedPayload(
	payload map[string]any, ctx rebindCtx, targetExe string, reboundVision map[string]any, p rebindParams,
) map[string]any {
	derived := map[string]any{}
	for _, k := range safeDerivedKeys {
		if v, exists := payload[k]; exists {
			derived[k] = deepCopyAny(v)
		}
	}
	logicalExe, _ := payload["exe"].(string)
	if strings.HasPrefix(logicalExe, "component:strata-q4-lite") {
		derived["exe"] = logicalExe
	} else {
		derived["exe"] = targetExe
	}
	derived["cwd"] = ctx.instRoot
	derived["model_name"] = p.resolvedServed
	if !p.includeVision {
		delete(derived, "vision")
	} else if reboundVision != nil {
		derived["vision"] = reboundVision
	}
	if p.managedLogPath != "" {
		derived["log"] = p.managedLogPath
	}
	return derived
}

func applyDerivedLibs(
	derived, payload map[string]any, ctx rebindCtx, targetExe string, discovered []string, exeRebound bool,
) {
	exeDir, _ := splitRawParentBase(targetExe)
	hasBuildMeta := false
	for _, n := range polystrataBuildJSONNames {
		if isRegularFile(evidence.JoinRaw(exeDir, n)) {
			hasBuildMeta = true
			break
		}
	}
	winMissing := ctx.system == "Windows" && !hasNonEmptyLibDirs(payload) && len(discovered) > 0
	_, derivedHasLibs := derived["lib_dirs"]
	if (exeRebound && (derivedHasLibs || hasBuildMeta || len(discovered) > 0)) || winMissing {
		newLibs := rebindLibDirs(payload, discovered, ctx.instRoot)
		if len(newLibs) > 0 || derivedHasLibs {
			derived["lib_dirs"] = newLibs
		}
	}
}

func populateDerivedFields(
	derived, payload map[string]any, ctx rebindCtx, rewrittenArgs []string, p rebindParams,
) {
	if rewrittenArgs != nil {
		newArgs := append([]string(nil), rewrittenArgs...)
		if strings.HasPrefix(p.modelFlag, "--") {
			newArgs = setArgValue(newArgs, p.modelFlag, p.modelAsset)
		}
		ctxFlag := "--max-context"
		for _, a := range newArgs {
			if a == "--max-ctx" || strings.HasPrefix(a, "--max-ctx=") {
				ctxFlag = "--max-ctx"
				break
			}
		}
		derived["args"] = setArgValue(newArgs, ctxFlag, strconv.Itoa(p.resolvedCtx))
	} else {
		derived["context"] = p.resolvedCtx
	}
	if strings.HasPrefix(p.modelFlag, "key:") {
		derived[p.modelFlag[4:]] = p.modelAsset
	}
	pathKeys := append([]string{"qwen4_mtp", "qwen4_loop"}, legacyModelPathKeys...)
	pathKeys = append(pathKeys, tokenizerPathKeys...)
	tokSet := map[string]bool{"tokenizer": true, "tokenizer_path": true, "tokenizer_dir": true}
	for _, key := range pathKeys {
		if val, ok := payload[key].(string); ok && strings.TrimSpace(val) != "" {
			if res := resolveRef(strings.TrimSpace(val), ctx.origBases); res != "" {
				derived[key] = res
				if tokSet[key] {
					if _, hasTok := derived["tokenizer"]; !hasTok {
						derived["tokenizer"] = res
					}
				}
			}
		}
	}
}
