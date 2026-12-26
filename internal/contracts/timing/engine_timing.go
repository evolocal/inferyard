package timing

import (
	"encoding/json"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

const (
	Definition         = "prism.adfffbe41.timings.v1"
	ServerDefinition   = "llama_cpp.server.timings.v1"
	StrataDefinition   = "strata.server.timings.v1"
	OMLXDefinition     = "omlx.server.timings.v1"
	SplashDefinition   = "splash.server.timings.v1"
	maxDurationAndRate = 1e15
)

var (
	Definitions             = []string{Definition, ServerDefinition, StrataDefinition, OMLXDefinition, SplashDefinition}
	nativeDecodeDefinitions = []string{StrataDefinition, OMLXDefinition, SplashDefinition}
	serverDefinitions       = []string{ServerDefinition, StrataDefinition, OMLXDefinition, SplashDefinition}
	Counts                  = []string{"cache_n", "prompt_n", "predicted_n"}
	Durations               = []string{"prompt_ms", "predicted_ms"}
)

// CaptureTimings normalizes a raw engine timing payload into the versioned timing record.
func CaptureTimings(raw any, final bool, definition ...string) map[string]any {
	def := Definition
	if len(definition) > 0 {
		def = definition[0]
	}
	rawMap, isDict := raw.(map[string]any)
	valid := isDict
	if valid {
		for _, k := range Counts {
			if _, ok := nonNegInt(rawMap[k]); !ok {
				valid = false
				break
			}
		}
		for _, k := range Durations {
			if f, ok := finiteFloat(rawMap[k]); !ok || f < 0 || f > maxDurationAndRate {
				valid = false
				break
			}
		}
	}
	speculative := false
	if isDict {
		_, hasDraft := rawMap["draft_n"]
		_, hasAcc := rawMap["draft_n_accepted"]
		speculative = hasDraft || hasAcc
	}
	var missingReason any
	if !valid {
		missingReason = "invalid_engine_timings"
	}
	result := map[string]any{"definition": def, "final": final, "speculative": speculative, "missing_reason": missingReason}
	for _, k := range append(slices.Clone(Counts), Durations...) {
		if valid {
			result[k] = normScalar(rawMap[k])
		} else {
			result[k] = nil
		}
	}
	attachRate := func(field string) {
		var rate any
		if isDict {
			rate = rawMap[field]
		}
		if rate == nil {
			result[field] = nil
		} else if f, ok := finiteFloat(rate); ok && f >= 0 && f <= maxDurationAndRate {
			result[field] = normScalar(rate)
		} else {
			result[field], result["missing_reason"] = nil, "invalid_engine_timings"
		}
	}
	if slices.Contains(nativeDecodeDefinitions, def) {
		attachRate("predicted_per_second")
	}
	if def == OMLXDefinition || def == SplashDefinition {
		attachRate("prompt_per_second")
	}
	return result
}

// EngineRates computes L06 prefill and L07 decode rates (token/s) from a request row.
func EngineRates(row map[string]any) map[string]any {
	var records, finals []map[string]any
	switch s := row["engine_timings"].(type) {
	case []map[string]any:
		records = s
	case []any:
		for _, item := range s {
			if m, ok := item.(map[string]any); ok {
				records = append(records, m)
			}
		}
	}
	for _, r := range records {
		if isTruthy(r["final"]) {
			finals = append(finals, r)
		}
	}
	var rec map[string]any
	if len(finals) == 1 {
		rec = finals[0]
	}
	reason := timingFailureReason(row, records, finals, rec)
	return map[string]any{
		"L06": computeMetricRate("L06", "prompt_n", "prompt_ms", rec, reason),
		"L07": computeMetricRate("L07", "predicted_n", "predicted_ms", rec, reason),
	}
}

func timingFailureReason(row map[string]any, records, finals []map[string]any, rec map[string]any) string {
	if state, _ := row["execution_state"].(string); state != "completed" {
		return "request_not_completed"
	}
	if len(records) == 0 {
		return "evidence_missing"
	}
	def, _ := rec["definition"].(string)
	if !slices.Contains(serverDefinitions, def) && !isTruthy(row["engine_build_verified"]) {
		return "engine_build_unverified"
	}
	if rec == nil {
		if len(finals) == 0 {
			return "final_engine_timings_missing"
		}
		return "ambiguous_engine_timings"
	}
	if !slices.Contains(Definitions, def) {
		return "engine_timing_definition_unknown"
	}
	if mr, ok := rec["missing_reason"].(string); ok && mr != "" {
		return mr
	}
	if isTruthy(rec["speculative"]) && def != StrataDefinition && def != SplashDefinition {
		return "speculative_timing_scope_unverified"
	}
	return ""
}

func computeMetricRate(code, countKey, durKey string, rec map[string]any, reason string) map[string]any {
	var value, count, seconds, missingVal, cacheTokens any
	var source any = Definition
	if rec != nil {
		source, cacheTokens = rec["definition"], normScalar(rec["cache_n"])
	}
	missing := reason
	if missing == "" && rec != nil {
		dur, _ := finiteFloat(rec[durKey])
		sec := dur / 1000.0
		seconds = sec
		value, missing, count = computeRate(code, rec, countKey, sec)
	}
	if missing != "" {
		missingVal = missing
	}
	return map[string]any{
		"value": value, "unit": "token/s", "reason": missingVal, "source": source,
		"processed_tokens": count, "duration_seconds": seconds, "cache_tokens": cacheTokens,
	}
}

func computeRate(code string, rec map[string]any, countKey string, sec float64) (any, string, any) {
	def, _ := rec["definition"].(string)
	posRate := func(field, zeroReason string, count any) (any, string, any, bool) {
		if rate := rec[field]; rate != nil {
			if f, ok := finiteFloat(rate); !ok || f <= 0 {
				return nil, zeroReason, count, true
			} else {
				return f, "", count, true
			}
		}
		return nil, "", nil, false
	}
	if code == "L07" && (def == StrataDefinition || def == SplashDefinition) {
		if v, m, c, ok := posRate("predicted_per_second", "nonpositive_engine_decode_rate", nil); ok {
			return v, m, c
		}
		return nil, "engine_decode_rate_missing", nil
	}
	if code == "L07" && def == OMLXDefinition {
		if v, m, c, ok := posRate("predicted_per_second", "nonpositive_engine_decode_rate", nil); ok {
			return v, m, c
		}
	}
	rawCount := int64(0)
	if rawVal := rec[countKey]; rawVal != nil {
		if i, ok := nonNegInt(rawVal); ok {
			rawCount = i
		} else if f, ok := finiteFloat(rawVal); ok && f >= 0 && math.Trunc(f) == f && f < math.Ldexp(1, 63) {
			rawCount = int64(f)
		} else {
			return nil, "invalid_engine_timings", nil
		}
	}
	count := rawCount
	if code == "L07" && def != OMLXDefinition {
		if rawDS := rec["decode_steps"]; rawDS != nil {
			if ds, ok := nonNegInt(rawDS); ok {
				count = ds
			} else if f, ok := finiteFloat(rawDS); ok && f >= 0 && math.Trunc(f) == f && f < math.Ldexp(1, 63) {
				count = int64(f)
			} else {
				return nil, "invalid_engine_timings", nil
			}
		} else {
			count = max(rawCount-1, 0)
		}
	}
	if count == 0 {
		if code == "L06" {
			return nil, "no_uncached_prompt_tokens", count
		}
		return nil, "no_decode_steps_after_first_token", count
	}
	if code == "L06" && (def == OMLXDefinition || def == SplashDefinition) {
		if v, m, c, ok := posRate("prompt_per_second", "nonpositive_engine_duration", count); ok {
			return v, m, c
		}
	}
	if sec <= 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		return nil, "nonpositive_engine_duration", count
	}
	rate := float64(count) / sec
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 {
		return nil, "nonfinite_engine_rate", count
	}
	return rate, "", count
}

func nonNegInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), n >= 0
	case int64:
		return n, n >= 0
	case int32:
		return int64(n), n >= 0
	case json.Number:
		if s := string(n); !strings.ContainsAny(s, ".eE") {
			if bi, ok := new(big.Int).SetString(s, 10); ok && bi.Sign() >= 0 && bi.IsInt64() {
				return bi.Int64(), true
			}
		}
	}
	return 0, false
}

func finiteFloat(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	case int32:
		f = float64(n)
	case float64:
		f = n
	case float32:
		f = float64(n)
	case json.Number:
		var err error
		if f, err = strconv.ParseFloat(string(n), 64); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0)
}

func normScalar(v any) any {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int32:
		return int64(n)
	case float32:
		return float64(n)
	case json.Number:
		if s := string(n); !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i
			}
		} else if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
	}
	return v
}

func isTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case string:
		return x != ""
	}
	return true
}
