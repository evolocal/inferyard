package preparation

import (
	"runtime"
	"slices"
	"sort"
	"strings"
)

// FastStartEnvDefaults returns safe, non-intrusive default environment variables
// that eliminate redundant startup work (e.g. llama.cpp auto-fit dry runs,
// HuggingFace Hub network probes on local model directories, and vLLM usage
// telemetry) for local engine launches. Callers should apply these only when
// the key is not already present so user and test overrides always win.
func FastStartEnvDefaults(family string) map[string]string {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "llama-cpp":
		return map[string]string{
			"LLAMA_ARG_FIT": "off",
		}
	case "mlx-lm", "omlx":
		return map[string]string{
			"HF_HUB_OFFLINE":           "1",
			"TRANSFORMERS_OFFLINE":     "1",
			"HF_HUB_DISABLE_TELEMETRY": "1",
		}
	case "vllm":
		return map[string]string{
			"VLLM_NO_USAGE_STATS":      "1",
			"HF_HUB_OFFLINE":           "1",
			"TRANSFORMERS_OFFLINE":     "1",
			"HF_HUB_DISABLE_TELEMETRY": "1",
		}
	case "polystrata", "strata", "polystrata-server":
		return map[string]string{
			"HF_HUB_OFFLINE":           "1",
			"TRANSFORMERS_OFFLINE":     "1",
			"HF_HUB_DISABLE_TELEMETRY": "1",
		}
	default:
		return nil
	}
}

func envKeyMatches(a, b string, caseInsensitive bool) bool {
	if caseInsensitive {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func applyFastStartEnvDefaultsMode(family string, env map[string]string, caseInsensitive bool) map[string]string {
	defaults := FastStartEnvDefaults(family)
	if len(defaults) == 0 {
		return env
	}
	if env == nil {
		env = make(map[string]string, len(defaults))
	}
	for k, v := range defaults {
		matchedKey := ""
		hasNonBlank := false
		for ek, ev := range env {
			if !envKeyMatches(ek, k, caseInsensitive) {
				continue
			}
			matchedKey = ek
			if strings.TrimSpace(ev) != "" {
				hasNonBlank = true
				break
			}
		}
		if hasNonBlank {
			continue
		}
		if matchedKey != "" {
			env[matchedKey] = v
		} else {
			env[k] = v
		}
	}
	return env
}

// ApplyFastStartEnvDefaults inserts FastStartEnvDefaults(family) into env only
// when no matching non-blank key is already set (case-insensitively on Windows).
// It returns env (allocating if nil).
func ApplyFastStartEnvDefaults(family string, env map[string]string) map[string]string {
	return applyFastStartEnvDefaultsMode(family, env, runtime.GOOS == "windows")
}

func applyFastStartEnvSliceMode(family string, env []string, caseInsensitive bool) ([]string, bool) {
	defaults := FastStartEnvDefaults(family)
	if len(defaults) == 0 {
		return env, false
	}
	keys := make([]string, 0, len(defaults))
	for k := range defaults {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out []string
	for _, k := range keys {
		v := defaults[k]
		lastIdx := -1
		for i, pair := range env {
			ek, _, ok := strings.Cut(pair, "=")
			if ok && envKeyMatches(ek, k, caseInsensitive) {
				lastIdx = i
			}
		}
		if lastIdx >= 0 {
			ek, cur, _ := strings.Cut(env[lastIdx], "=")
			if strings.TrimSpace(cur) != "" {
				continue
			}
			if out == nil {
				out = slices.Clone(env)
			}
			out[lastIdx] = ek + "=" + v
			continue
		}
		if out == nil {
			out = slices.Clone(env)
		}
		out = append(out, k+"="+v)
	}
	if out == nil {
		return env, false
	}
	return out, true
}

// ApplyFastStartEnvSlice appends or fills blank FastStartEnvDefaults(family)
// entries in a KEY=VALUE slice without overriding existing non-blank keys
// (case-insensitively on Windows). Returns (result, changed).
func ApplyFastStartEnvSlice(family string, env []string) ([]string, bool) {
	return applyFastStartEnvSliceMode(family, env, runtime.GOOS == "windows")
}
