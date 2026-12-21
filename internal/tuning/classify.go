package tuning

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

type LossyClassification struct {
	Lossy   bool     `json:"lossy"`
	Reasons []string `json:"reasons,omitempty"`
}

type kvRule struct {
	flags    []string
	obsKey   string
	prefix   string
	lossless []string
}

var familyKVRules = map[string][]kvRule{
	"llama-cpp": {
		{[]string{"-ctk", "--cache-type-k"}, "kv_cache_type_k", "kv_cache_quantized:k=", []string{"f16", "bf16", "f32"}},
		{[]string{"-ctv", "--cache-type-v"}, "kv_cache_type_v", "kv_cache_quantized:v=", []string{"f16", "bf16", "f32"}},
	},
	"vllm":   {{[]string{"--kv-cache-dtype"}, "kv_cache_dtype", "kv_cache_quantized:", []string{"auto", "fp16", "bfloat16", "bf16", "float16", "f16", "f32", "float32"}}},
	"mlx-lm": {{[]string{"--kv-bits"}, "kv_bits", "mlx_kv_bits:", nil}},
	"ninfer": {{[]string{"--kv-dtype"}, "kv_dtype", "kv_cache_quantized:", []string{"f16", "fp16", "bf16", "f32"}}},
}

func ClassifyArgs(family string, extraArgs []string) LossyClassification {
	return ClassifyObserved(family, extraArgs, nil)
}

func ClassifyObserved(family string, extraArgs []string, observedParams map[string]any) LossyClassification {
	var reasons []string
	for _, rule := range familyKVRules[normalizeFamily(family)] {
		argVal := lastFlagValue(extraArgs, rule.flags...)
		for _, raw := range []string{argVal, observedParamValue(observedParams, rule.obsKey)} {
			if val := strings.ToLower(strings.TrimSpace(raw)); val != "" && !slices.Contains(rule.lossless, val) {
				reasons = append(reasons, rule.prefix+val)
			}
		}
	}
	reasons = sortedUniqueStrings(reasons)
	return LossyClassification{Lossy: len(reasons) > 0, Reasons: reasons}
}

func normalizeFamily(family string) string {
	switch norm := strings.ToLower(strings.TrimSpace(family)); {
	case norm == "llama-cpp", norm == "llama", norm == "llama.cpp", norm == "llamacpp", norm == "llama_cpp", strings.HasPrefix(norm, "llama-"):
		return "llama-cpp"
	case norm == "mlx-lm", norm == "mlx", norm == "mlx_lm":
		return "mlx-lm"
	default:
		return norm
	}
}

func lastFlagValue(extraArgs []string, names ...string) string {
	val := ""
	for i := 0; i < len(extraArgs); i++ {
		tok := strings.TrimSpace(extraArgs[i])
		flag, inline, hasEq := strings.Cut(tok, "=")
		if !slices.Contains(names, flag) {
			continue
		}
		if hasEq {
			if v := strings.TrimSpace(inline); v != "" {
				val = v
			}
		} else if i+1 < len(extraArgs) {
			if next := strings.TrimSpace(extraArgs[i+1]); next != "" && (!strings.HasPrefix(next, "-") || (len(next) >= 2 && next[1] >= '0' && next[1] <= '9')) {
				val = next
				i++
			}
		}
	}
	return val
}

func observedParamValue(observedParams map[string]any, key string) string {
	if len(observedParams) == 0 {
		return ""
	}
	raw, exists := observedParams[key]
	if !exists {
		if params, ok := observedParams["parameters"].(map[string]any); ok {
			raw, exists = params[key]
		}
	}
	if entry, ok := raw.(map[string]any); ok {
		raw = entry["observed"]
	}
	if !exists || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return strings.TrimSpace(v.String())
	case float32:
		if isFinite(float64(v)) {
			return strconv.FormatFloat(float64(v), 'f', -1, 32)
		}
	default:
		if f, ok := asFiniteFloat64(raw); ok {
			return strconv.FormatFloat(f, 'f', -1, 64)
		}
	}
	return ""
}
