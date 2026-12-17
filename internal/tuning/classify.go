package tuning

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
)

// LossyClassification reports whether launch arguments or observed runtime
// parameters enable lossy inference approximations such as quantized KV cache.
type LossyClassification struct {
	Lossy   bool     `json:"lossy"`
	Reasons []string `json:"reasons,omitempty"`
}

// ClassifyArgs classifies engine launch arguments for lossy tuning knobs.
func ClassifyArgs(family string, extraArgs []string) LossyClassification {
	return ClassifyObserved(family, extraArgs, nil)
}

// ClassifyObserved classifies both requested launch arguments and observed
// runtime parameters for lossy tuning knobs, deduplicating and sorting reasons.
func ClassifyObserved(family string, extraArgs []string, observedParams map[string]any) LossyClassification {
	reasonSet := make(map[string]struct{})
	add := func(reason string) {
		if reason != "" {
			reasonSet[reason] = struct{}{}
		}
	}

	switch normalizeFamily(family) {
	case "llama-cpp":
		checkLlamaKVCache(extraArgs, observedParams, add)
	case "vllm":
		checkVLLMKVCache(extraArgs, observedParams, add)
	case "mlx-lm":
		checkMLXKVCache(extraArgs, observedParams, add)
	case "ninfer":
		checkNinferKVCache(extraArgs, observedParams, add)
	}

	if len(reasonSet) == 0 {
		return LossyClassification{Lossy: false}
	}
	reasons := make([]string, 0, len(reasonSet))
	for r := range reasonSet {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	return LossyClassification{
		Lossy:   true,
		Reasons: reasons,
	}
}

func normalizeFamily(family string) string {
	norm := strings.ToLower(strings.TrimSpace(family))
	switch {
	case norm == "llama-cpp", norm == "llama", norm == "llama.cpp", norm == "llamacpp", norm == "llama_cpp", strings.HasPrefix(norm, "llama-"):
		return "llama-cpp"
	case norm == "vllm":
		return "vllm"
	case norm == "mlx-lm", norm == "mlx", norm == "mlx_lm":
		return "mlx-lm"
	case norm == "ninfer":
		return "ninfer"
	default:
		return norm
	}
}

func checkLlamaKVCache(extraArgs []string, observedParams map[string]any, add func(string)) {
	checkAxis := func(axis string, argVal, obsVal string) {
		for _, raw := range []string{argVal, obsVal} {
			val := strings.ToLower(strings.TrimSpace(raw))
			if val == "" || isLosslessLlamaKVDtype(val) {
				continue
			}
			add("kv_cache_quantized:" + axis + "=" + val)
		}
	}
	kArg, _ := lastFlagValue(extraArgs, "-ctk", "--cache-type-k")
	vArg, _ := lastFlagValue(extraArgs, "-ctv", "--cache-type-v")
	checkAxis("k", kArg, observedParamValue(observedParams, "kv_cache_type_k"))
	checkAxis("v", vArg, observedParamValue(observedParams, "kv_cache_type_v"))
}

func checkVLLMKVCache(extraArgs []string, observedParams map[string]any, add func(string)) {
	argVal, _ := lastFlagValue(extraArgs, "--kv-cache-dtype")
	obsVal := observedParamValue(observedParams, "kv_cache_dtype")
	for _, raw := range []string{argVal, obsVal} {
		val := strings.ToLower(strings.TrimSpace(raw))
		if val == "" || isLosslessVLLMKVDtype(val) {
			continue
		}
		add("kv_cache_quantized:" + val)
	}
}

func checkMLXKVCache(extraArgs []string, observedParams map[string]any, add func(string)) {
	argVal, _ := lastFlagValue(extraArgs, "--kv-bits")
	obsVal := observedParamValue(observedParams, "kv_bits")
	for _, raw := range []string{argVal, obsVal} {
		val := strings.ToLower(strings.TrimSpace(raw))
		if val == "" {
			continue
		}
		add("mlx_kv_bits:" + val)
	}
}

func checkNinferKVCache(extraArgs []string, observedParams map[string]any, add func(string)) {
	argVal, _ := lastFlagValue(extraArgs, "--kv-dtype")
	obsVal := observedParamValue(observedParams, "kv_dtype")
	for _, raw := range []string{argVal, obsVal} {
		val := strings.ToLower(strings.TrimSpace(raw))
		if val == "" || isLosslessNinferKVDtype(val) {
			continue
		}
		add("kv_cache_quantized:" + val)
	}
}

func isLosslessLlamaKVDtype(v string) bool {
	switch v {
	case "f16", "bf16", "f32":
		return true
	default:
		return false
	}
}

func isLosslessVLLMKVDtype(v string) bool {
	switch v {
	case "auto", "fp16", "bfloat16", "bf16", "float16", "f16", "f32", "float32":
		return true
	default:
		return false
	}
}

func isLosslessNinferKVDtype(v string) bool {
	switch v {
	case "f16", "fp16", "bf16", "f32":
		return true
	default:
		return false
	}
}

// lastFlagValue returns the last effective value for any of names in extraArgs,
// supporting both "--flag value" and "--flag=value" forms.
func lastFlagValue(extraArgs []string, names ...string) (string, bool) {
	if len(extraArgs) == 0 || len(names) == 0 {
		return "", false
	}
	matchName := func(flag string) bool {
		for _, n := range names {
			if flag == n {
				return true
			}
		}
		return false
	}

	var val string
	found := false
	for i := 0; i < len(extraArgs); i++ {
		tok := strings.TrimSpace(extraArgs[i])
		if tok == "" {
			continue
		}
		flag, inline, hasEq := strings.Cut(tok, "=")
		if !matchName(flag) {
			continue
		}
		if hasEq {
			v := strings.TrimSpace(inline)
			if v != "" {
				val = v
				found = true
			}
			continue
		}
		if i+1 < len(extraArgs) {
			next := strings.TrimSpace(extraArgs[i+1])
			if next != "" && (!strings.HasPrefix(next, "-") || isNumericFlagToken(next)) {
				val = next
				found = true
				i++
			}
		}
	}
	return val, found
}

func isNumericFlagToken(s string) bool {
	return len(s) >= 2 && s[0] == '-' && s[1] >= '0' && s[1] <= '9'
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
	if !exists || raw == nil {
		return ""
	}
	if entry, ok := raw.(map[string]any); ok {
		raw = entry["observed"]
		if raw == nil {
			return ""
		}
	}
	return scalarString(raw)
}

func scalarString(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return strings.TrimSpace(v.String())
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case uint:
		return strconv.FormatUint(uint64(v), 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case uint32:
		return strconv.FormatUint(uint64(v), 10)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return ""
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return ""
		}
		return strconv.FormatFloat(f, 'f', -1, 32)
	default:
		return ""
	}
}
