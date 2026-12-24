package preparation

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/provisioning"
	"inferyard/internal/tuning"
)

var (
	strataBoolFlags = map[string]bool{
		"--kv-grow": true, "--trim-stage-weights": true, "--no-host-worker": true, "--no-pool": true,
		"--mmap-experts": true, "--resident-experts": true, "--prompt-cache-tail": true, "--prompt-cache-spread": true,
		"--vram-elastic": true, "--split-skip-if-fits": true, "--resident-cpu-experts": true,
		"--no-hit-poke": true, "--expert-cache-per-layer": true, "--batch-mtp": true,
	}
	strataDropLaunchPathFlags = map[string]bool{
		"--pack": true, "--native": true, "--native-dense-gguf": true, "--ple-gguf": true, "--embd-gguf": true,
		"--expert-profile": true, "--loop-adapter": true, "--draft-model": true, "--mmproj": true, "--model": true,
		"--log": true, "--log-file": true,
	}
	strataDropLaunchMetaFlags = map[string]bool{
		"--max-context": true, "--max-ctx": true, "--engine": true, "--config": true,
		"--host": true, "-H": true, "--port": true, "-p": true,
	}
)

// ApplyStrataTuneOverlay sanitizes and materializes overlay into a copy of payload.
func ApplyStrataTuneOverlay(payload map[string]any, overlay tuning.StrataTuneOverlay) (map[string]any, error) {
	sanitized, err := tuning.SanitizeStrataTuneOverlay(overlay)
	if err != nil {
		return nil, provisioning.NewPrepError("strata_tune_overlay_invalid", 2, map[string]any{"detail": err.Error()})
	}
	out := deepCopyMap(payload)
	if out == nil {
		out = map[string]any{}
	}
	if len(sanitized.Args) > 0 {
		args := extractStrataStringArgs(out["args"])
		for _, flag := range sortedAnyKeys(sanitized.Args) {
			args = applyStrataOverlayArg(args, flag, sanitized.Args[flag])
		}
		out["args"] = args
	}
	if len(sanitized.Env) > 0 {
		envMap := copyStringAnyMap(out["env"])
		for _, k := range sortedStrKeys(sanitized.Env) {
			envMap[k] = sanitized.Env[k]
		}
		out["env"] = envMap
	}
	if err := config.CheckNoPlaintextCredentials(out); err != nil {
		return nil, wrapPrepError(err)
	}
	if len(sanitized.PerRequest) > 0 {
		sampling := copyStringAnyMap(out["sampling"])
		stMap := copyStringAnyMap(sampling["strata_tune"])
		for _, k := range sortedAnyKeys(sanitized.PerRequest) {
			stMap[k] = sanitized.PerRequest[k]
		}
		sampling["strata_tune"] = stMap
		out["sampling"] = sampling
	}
	if sanitized.Source != "" {
		out["inferyard_tuning"] = buildStrataProvenanceDoc(sanitized)
	} else {
		delete(out, "inferyard_tuning")
	}
	return out, nil
}

// WriteTunedStrataConfig reads baseConfigPath, applies overlay, and atomically writes outPath.
func WriteTunedStrataConfig(ctx context.Context, baseConfigPath, outPath string, overlay tuning.StrataTuneOverlay) (string, error) {
	if err := checkCtx(ctx); err != nil {
		return "", err
	}
	if strings.TrimSpace(outPath) == "" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	parsed, err := readStrictJSON(baseConfigPath, "polystrata_config_invalid")
	payload, ok := asMap(parsed)
	if err != nil || !ok {
		return "", provisioning.NewPrepError("polystrata_config_invalid", 2, nil)
	}
	if err := config.CheckNoPlaintextCredentials(payload); err != nil {
		return "", wrapPrepError(err)
	}
	tuned, err := ApplyStrataTuneOverlay(payload, overlay)
	if err != nil {
		return "", err
	}
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	parent, base := splitRawParentBase(absOut)
	if base == "" || base == "." || base == ".." {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	return writeAtomicJSON(ctx, parent, base, tuned)
}

// ExtractStrataLaunchArtifacts extracts sanitized, path-free engine args, env, per-request params,
// and tuning provenance from a Strata runtime JSON config payload.
func ExtractStrataLaunchArtifacts(payload map[string]any) (engineArgs []string, env map[string]string, reqParams map[string]any, tune *tuning.StrataTuneOverlay) {
	if len(payload) == 0 {
		return nil, nil, nil, nil
	}
	engineArgs = filterStrataLaunchArgs(extractStrataStringArgs(payload["args"]))

	if rawEnv := copyStringMap(payload["env"]); len(rawEnv) > 0 {
		safeEnv := make(map[string]string, min(len(rawEnv), 8))
		for _, k := range sortedStrKeys(rawEnv) {
			if len(safeEnv) >= 8 {
				break
			}
			v := strings.TrimSpace(rawEnv[k])
			if v == "" || looksLikeLocalFilePath(v) {
				continue
			}
			if cleaned, err := tuning.SanitizeStrataTuneEnv(map[string]string{k: v}, false); err == nil {
				for ck, cv := range cleaned {
					safeEnv[ck] = cv
				}
			}
		}
		if len(safeEnv) > 0 {
			env = safeEnv
		}
	}

	if sampling, ok := asMap(payload["sampling"]); ok {
		if st, ok := asMap(sampling["strata_tune"]); ok && len(st) > 0 {
			safeReq := make(map[string]any, min(len(st), 8))
			for _, k := range sortedAnyKeys(st) {
				if len(safeReq) >= 8 {
					break
				}
				if s, isStr := st[k].(string); isStr && looksLikeLocalFilePath(s) {
					continue
				}
				if cleaned, err := tuning.SanitizeStrataTunePerRequest(map[string]any{k: st[k]}, false); err == nil {
					for ck, cv := range cleaned {
						safeReq[ck] = cv
					}
				}
			}
			if len(safeReq) > 0 {
				reqParams = safeReq
			}
		}
	}

	if rawTune, ok := asMap(payload["inferyard_tuning"]); ok && len(rawTune) > 0 {
		tune = parseStrataProvenance(rawTune)
	}
	return engineArgs, env, reqParams, tune
}

func extractStrataStringArgs(raw any) []string {
	if ss, ok := stringSliceFromAny(raw); ok {
		return ss
	}
	if items, ok := raw.([]any); ok {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, anyToString(it))
		}
		return out
	}
	return nil
}

func applyStrataOverlayArg(args []string, flag string, val any) []string {
	isBoolFlag := strataBoolFlags[flag]
	switch v := val.(type) {
	case nil:
		return removeStrataFlag(args, flag, isBoolFlag)
	case bool:
		if v {
			return append(removeStrataFlag(args, flag, true), flag)
		}
		return removeStrataFlag(args, flag, isBoolFlag)
	default:
		valStr := formatOverlayScalar(v)
		if valStr == "" {
			return removeStrataFlag(args, flag, isBoolFlag)
		}
		return replaceOrAppendStrataValueFlag(args, flag, valStr)
	}
}

func removeStrataFlag(args []string, flag string, isBool bool) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		tok := args[i]
		key, _, hasEq := strings.Cut(tok, "=")
		if tok != flag && !(hasEq && key == flag) {
			out = append(out, tok)
			continue
		}
		if hasEq {
			continue
		}
		if isBool {
			if i+1 < len(args) {
				low := strings.ToLower(strings.TrimSpace(args[i+1]))
				if low == "true" || low == "false" {
					i++
				}
			}
			continue
		}
		if i+1 < len(args) && isValueToken(args[i+1]) {
			i++
		}
	}
	return out
}

func replaceOrAppendStrataValueFlag(args []string, flag, valStr string) []string {
	out := make([]string, 0, len(args)+2)
	replaced := false
	for i := 0; i < len(args); i++ {
		tok := args[i]
		key, _, hasEq := strings.Cut(tok, "=")
		if tok != flag && !(hasEq && key == flag) {
			out = append(out, tok)
			continue
		}
		if !replaced {
			out = append(out, flag, valStr)
			replaced = true
		}
		if !hasEq && i+1 < len(args) && isValueToken(args[i+1]) {
			i++
		}
	}
	if !replaced {
		out = append(out, flag, valStr)
	}
	return out
}

func filterStrataLaunchArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		if tok == "" {
			continue
		}
		if isCred, err := isCredentialArg(tok); err != nil || isCred {
			if _, _, hasEq := strings.Cut(tok, "="); !hasEq && i+1 < len(args) && isValueToken(args[i+1]) {
				i++
			}
			continue
		}
		key, val, hasEq := strings.Cut(tok, "=")
		lowKey := strings.ToLower(key)
		if strataDropLaunchPathFlags[lowKey] || strataDropLaunchMetaFlags[lowKey] {
			if !hasEq && i+1 < len(args) {
				i++
			}
			continue
		}
		if lowKey == "--mtp" {
			next := val
			if !hasEq && i+1 < len(args) {
				next = strings.TrimSpace(args[i+1])
			}
			if _, err := strconv.ParseInt(next, 10, 64); err != nil {
				if !hasEq && i+1 < len(args) {
					i++
				}
				continue
			}
		}
		if looksLikeLocalFilePath(tok) || (hasEq && looksLikeLocalFilePath(val)) {
			continue
		}
		out = append(out, tok)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func buildStrataProvenanceDoc(ov tuning.StrataTuneOverlay) map[string]any {
	doc := map[string]any{"source": ov.Source}
	for k, v := range map[string]string{
		"answer_class": ov.AnswerClass, "mode": ov.Mode, "use": ov.Use, "goal": ov.Goal,
	} {
		if v != "" {
			doc[k] = v
		}
	}
	if ov.GainPct != nil {
		doc["gain_pct"] = *ov.GainPct
	}
	if ov.BaseDecodeTokS != nil && config.IsValidTuningSpeedTPS(*ov.BaseDecodeTokS) {
		doc["base_decode_tok_s"] = *ov.BaseDecodeTokS
	}
	if ov.ChosenDecodeTokS != nil && config.IsValidTuningSpeedTPS(*ov.ChosenDecodeTokS) {
		doc["chosen_decode_tok_s"] = *ov.ChosenDecodeTokS
	}
	if len(ov.Args) > 0 {
		doc["args"] = deepCopyMap(ov.Args)
	}
	if len(ov.Env) > 0 {
		envAny := make(map[string]any, len(ov.Env))
		for k, v := range ov.Env {
			envAny[k] = v
		}
		doc["env"] = envAny
	}
	if len(ov.PerRequest) > 0 {
		doc["per_request"] = deepCopyMap(ov.PerRequest)
	}
	return doc
}

func parseStrataProvenance(raw map[string]any) *tuning.StrataTuneOverlay {
	src := strings.TrimSpace(strVal(raw["source"]))
	if src == "" {
		return nil
	}
	ov := tuning.StrataTuneOverlay{
		Source: src, AnswerClass: strVal(raw["answer_class"]),
		Mode: strVal(raw["mode"]), Use: strVal(raw["use"]), Goal: strVal(raw["goal"]),
	}
	if g, ok := asFloat64(raw["gain_pct"]); ok {
		ov.GainPct = &g
	}
	if b, ok := firstValidPositiveFloat(raw, "base_decode_tok_s", "base_tps"); ok {
		ov.BaseDecodeTokS = &b
	}
	if c, ok := firstValidPositiveFloat(raw, "chosen_decode_tok_s", "tuned_tps"); ok {
		ov.ChosenDecodeTokS = &c
	}
	if argsM, ok := asMap(raw["args"]); ok && len(argsM) > 0 {
		ov.Args = deepCopyMap(argsM)
	}
	if envM := copyStringMap(raw["env"]); len(envM) > 0 {
		ov.Env = envM
	}
	if reqM, ok := asMap(raw["per_request"]); ok && len(reqM) > 0 {
		ov.PerRequest = deepCopyMap(reqM)
	}
	sanitized, err := tuning.SanitizeStrataTuneOverlay(ov)
	if err != nil || sanitized.IsEmpty() {
		return nil
	}
	return &sanitized
}

func formatOverlayScalar(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return ""
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return strings.TrimSpace(x.String())
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func firstValidPositiveFloat(raw map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		if f, ok := asFloat64(raw[k]); ok && config.IsValidTuningSpeedTPS(f) {
			return f, true
		}
	}
	return 0, false
}

func asFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func copyStringAnyMap(raw any) map[string]any {
	if m, ok := asMap(raw); ok {
		return deepCopyMap(m)
	}
	if ms, ok := raw.(map[string]string); ok {
		out := make(map[string]any, len(ms))
		for k, v := range ms {
			out[k] = v
		}
		return out
	}
	return map[string]any{}
}

func copyStringMap(raw any) map[string]string {
	if ms, ok := raw.(map[string]string); ok {
		out := make(map[string]string, len(ms))
		for k, v := range ms {
			out[k] = v
		}
		return out
	}
	if m, ok := asMap(raw); ok {
		out := make(map[string]string, len(m))
		for k, v := range m {
			if s, ok := v.(string); ok {
				out[k] = s
			} else if v != nil {
				out[k] = fmt.Sprint(v)
			}
		}
		return out
	}
	return nil
}

func looksLikeLocalFilePath(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" || t == "<model>" || t == "<config>" {
		return false
	}
	if strings.HasPrefix(t, "/") || strings.HasPrefix(t, "~/") || strings.HasPrefix(t, `\\`) {
		return true
	}
	if len(t) >= 3 && t[1] == ':' && (t[2] == '\\' || t[2] == '/') {
		return true
	}
	return strings.Contains(t, `\`) || strings.Count(t, "/") >= 2
}

func sortedStrKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedAnyKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
