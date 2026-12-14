package preparation

import "strings"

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

// ApplyFastStartEnvDefaults inserts FastStartEnvDefaults(family) into env only
// when the key is not already set (or blank). It returns env (allocating if nil).
func ApplyFastStartEnvDefaults(family string, env map[string]string) map[string]string {
	defaults := FastStartEnvDefaults(family)
	if len(defaults) == 0 {
		return env
	}
	if env == nil {
		env = make(map[string]string, len(defaults))
	}
	for k, v := range defaults {
		if cur, ok := env[k]; !ok || strings.TrimSpace(cur) == "" {
			env[k] = v
		}
	}
	return env
}
