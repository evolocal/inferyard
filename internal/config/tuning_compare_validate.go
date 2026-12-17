package config

import (
	"path/filepath"
	"strings"

	"inferyard/internal/evidence"
)

var ignoredTuningStartupValueFlags = map[string]bool{
	"--host":              true,
	"-H":                  true,
	"--port":              true,
	"-p":                  true,
	"-m":                  true,
	"--model":             true,
	"--model-dir":         true,
	"--model-path":        true,
	"--hf-repo":           true,
	"--served-model-name": true,
}

// ValidateTuningConfigPair validates comparability for a same-engine tuning comparison pair.
// Returns an empty slice when valid, or deterministic blocker codes otherwise.
func ValidateTuningConfigPair(leftCfg, rightCfg map[string]any) []string {
	if !IsLocalConfig(leftCfg) || !IsLocalConfig(rightCfg) {
		return []string{"tuning_mode_requires_local_profile"}
	}
	leftEng := asMapOrEmpty(leftCfg["engine"])
	rightEng := asMapOrEmpty(rightCfg["engine"])
	leftModel := asMapOrEmpty(leftCfg["model"])
	rightModel := asMapOrEmpty(rightCfg["model"])
	leftCond := asMapOrEmpty(leftCfg["conditions"])
	rightCond := asMapOrEmpty(rightCfg["conditions"])
	leftGen := asMapOrEmpty(leftCfg["generation"])
	rightGen := asMapOrEmpty(rightCfg["generation"])
	leftBnd := asMapOrEmpty(leftCfg["bundle"])
	rightBnd := asMapOrEmpty(rightCfg["bundle"])

	blockers := []string{}

	lf := strings.TrimSpace(stringVal(leftEng["family"]))
	rf := strings.TrimSpace(stringVal(rightEng["family"]))
	if lf == "" || rf == "" || lf != rf {
		blockers = append(blockers, "tuning_mode_requires_same_engine_family")
	}

	if !sameTuningModelIdentity(leftModel, rightModel) {
		blockers = append(blockers, "tuning_mode_requires_same_model")
	}

	if lVer, rVer := strings.TrimSpace(stringVal(leftBnd["version"])), strings.TrimSpace(stringVal(rightBnd["version"])); lVer != "" && rVer != "" && lVer != rVer {
		blockers = append(blockers, "config.bundle.version:different")
	}
	if lSuite, rSuite := strings.TrimSpace(stringVal(leftBnd["bundle_id"])), strings.TrimSpace(stringVal(rightBnd["bundle_id"])); lSuite != "" && rSuite != "" && lSuite != rSuite {
		blockers = append(blockers, "config.bundle.suite:different")
	}
	if lSuite, rSuite := strings.TrimSpace(stringVal(leftBnd["suite"])), strings.TrimSpace(stringVal(rightBnd["suite"])); lSuite != "" && rSuite != "" && lSuite != rSuite {
		blockers = append(blockers, "config.bundle.suite:different")
	}

	lRM := strings.ToLower(strings.TrimSpace(stringVal(leftGen["reasoning_mode"])))
	rRM := strings.ToLower(strings.TrimSpace(stringVal(rightGen["reasoning_mode"])))
	if lRM != rRM {
		blockers = append(blockers, "config.generation.reasoning_mode:different")
	}
	if !evidence.ValuesEqual(leftGen["temperature"], rightGen["temperature"]) {
		blockers = append(blockers, "config.generation.temperature:different")
	}
	if !evidence.ValuesEqual(leftGen["max_tokens"], rightGen["max_tokens"]) {
		blockers = append(blockers, "config.generation.max_tokens:different")
	}
	lStop, _ := stringSlice(leftGen["stop"])
	rStop, _ := stringSlice(rightGen["stop"])
	if !sameStringSlice(lStop, rStop) {
		blockers = append(blockers, "config.generation.stop:different")
	}
	lTpl := strings.TrimSpace(stringVal(leftModel["template_sha256"]))
	rTpl := strings.TrimSpace(stringVal(rightModel["template_sha256"]))
	if (lTpl != "" || rTpl != "") && lTpl != rTpl {
		blockers = append(blockers, "config.model.template_sha256:different")
	}

	lArgs, _ := stringSlice(leftEng["startup_args"])
	rArgs, _ := stringSlice(rightEng["startup_args"])
	sameArgs := sameStringSlice(normalizedTuningStartupArgs(lArgs), normalizedTuningStartupArgs(rArgs))
	sameCtx := evidence.ValuesEqual(leftCond["context_size"], rightCond["context_size"])
	if sameArgs && sameCtx {
		blockers = append(blockers, "tuning_did_not_change")
	}
	return blockers
}

func sameTuningModelIdentity(leftModel, rightModel map[string]any) bool {
	lPath := strings.TrimSpace(stringVal(leftModel["local_path"]))
	rPath := strings.TrimSpace(stringVal(rightModel["local_path"]))
	if lPath != "" || rPath != "" {
		if lPath == "" || rPath == "" {
			return false
		}
		return canonicalModelPath(lPath) == canonicalModelPath(rPath)
	}
	lRepo := strings.TrimSpace(stringVal(leftModel["repo"]))
	rRepo := strings.TrimSpace(stringVal(rightModel["repo"]))
	if lRepo == "" || rRepo == "" || strings.EqualFold(lRepo, "local") || lRepo != rRepo {
		return false
	}
	lRev := strings.TrimSpace(stringVal(leftModel["revision"]))
	rRev := strings.TrimSpace(stringVal(rightModel["revision"]))
	lPack := strings.TrimSpace(stringVal(leftModel["packing"]))
	rPack := strings.TrimSpace(stringVal(rightModel["packing"]))
	return lRev == rRev && lPack == rPack
}

func canonicalModelPath(raw string) string {
	cleaned := filepath.Clean(strings.TrimSpace(raw))
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = filepath.Clean(abs)
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func normalizedTuningStartupArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); {
		a := args[i]
		if ignoredTuningStartupValueFlags[a] {
			i += 2
			continue
		}
		if flagName, _, hasEq := strings.Cut(a, "="); hasEq && ignoredTuningStartupValueFlags[flagName] {
			i++
			continue
		}
		out = append(out, a)
		i++
	}
	return out
}
