package timing

import (
	"encoding/json"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

// Engine timing definition identifiers matching cli/src/inferyard/contracts/engine_timing.py.
const (
	Definition       = "prism.adfffbe41.timings.v1"
	ServerDefinition = "llama_cpp.server.timings.v1"
	StrataDefinition = "strata.server.timings.v1"
	OMLXDefinition   = "omlx.server.timings.v1"
)

var (
	Definitions             = []string{Definition, ServerDefinition, StrataDefinition, OMLXDefinition}
	nativeDecodeDefinitions = []string{StrataDefinition, OMLXDefinition}
	serverDefinitions       = []string{ServerDefinition, StrataDefinition, OMLXDefinition}
	Counts                  = []string{"cache_n", "prompt_n", "predicted_n"}
	Durations               = []string{"prompt_ms", "predicted_ms"}
)

const maxDurationAndRate = 1e15

// CaptureTimings normalizes a raw engine timing payload into the versioned timing record.
// Omitting definition defaults to Definition (prism.adfffbe41.timings.v1).
func CaptureTimings(raw any, final bool, definition ...string) map[string]any {
	def := Definition
	if len(definition) > 0 {
		def = definition[0]
	}
	rawMap, isDict := raw.(map[string]any)
	valid := isDict && validRawTimings(rawMap)

	speculative := false
	if isDict {
		_, hasDraft := rawMap["draft_n"]
		_, hasAccepted := rawMap["draft_n_accepted"]
		speculative = hasDraft || hasAccepted
	}

	var missingReason any
	if !valid {
		missingReason = "invalid_engine_timings"
	}

	result := map[string]any{
		"definition":     def,
		"final":          final,
		"speculative":    speculative,
		"missing_reason": missingReason,
	}
	for _, k := range Counts {
		if valid {
			result[k] = normalizeJSONScalar(rawMap[k])
		} else {
			result[k] = nil
		}
	}
	for _, k := range Durations {
		if valid {
			result[k] = normalizeJSONScalar(rawMap[k])
		} else {
			result[k] = nil
		}
	}
	if slices.Contains(nativeDecodeDefinitions, def) {
		attachOptionalRate(result, rawMap, isDict, "predicted_per_second")
	}
	if def == OMLXDefinition {
		attachOptionalRate(result, rawMap, isDict, "prompt_per_second")
	}
	return result
}

// EngineRates computes L06 prefill and L07 decode rates (token/s) from a request row.
func EngineRates(row map[string]any) map[string]any {
	records := asMapSlice(row["engine_timings"])
	final := make([]map[string]any, 0, len(records))
	for _, r := range records {
		if isTruthy(r["final"]) {
			final = append(final, r)
		}
	}
	var rec map[string]any
	if len(final) == 1 {
		rec = final[0]
	}
	reason := timingFailureReason(row, records, final, rec)
	return map[string]any{
		"L06": computeMetricRate("L06", "prompt_n", "prompt_ms", rec, reason),
		"L07": computeMetricRate("L07", "predicted_n", "predicted_ms", rec, reason),
	}
}

func validRawTimings(raw map[string]any) bool {
	for _, k := range Counts {
		if _, ok := strictNonNegInt(raw[k], math.MaxInt64); !ok {
			return false
		}
	}
	for _, k := range Durations {
		f, ok := strictFiniteNumber(raw[k])
		if !ok || f < 0 || f > maxDurationAndRate {
			return false
		}
	}
	return true
}

func attachOptionalRate(result, raw map[string]any, isDict bool, field string) {
	var rate any
	if isDict {
		rate = raw[field]
	}
	rateOK := rate == nil
	if !rateOK {
		if f, ok := strictFiniteNumber(rate); ok && f >= 0 && f <= maxDurationAndRate {
			rateOK = true
		}
	}
	if rateOK {
		result[field] = normalizeJSONScalar(rate)
	} else {
		result[field] = nil
		result["missing_reason"] = "invalid_engine_timings"
	}
}

func timingRecordReason(rec map[string]any, final []map[string]any) string {
	if rec == nil {
		if len(final) == 0 {
			return "final_engine_timings_missing"
		}
		return "ambiguous_engine_timings"
	}
	def, _ := rec["definition"].(string)
	if !slices.Contains(Definitions, def) {
		return "engine_timing_definition_unknown"
	}
	if mr, ok := rec["missing_reason"].(string); ok && mr != "" {
		return mr
	}
	if isTruthy(rec["speculative"]) && def != StrataDefinition {
		return "speculative_timing_scope_unverified"
	}
	return ""
}

func timingFailureReason(row map[string]any, records, final []map[string]any, rec map[string]any) string {
	if state, _ := row["execution_state"].(string); state != "completed" {
		return "request_not_completed"
	}
	if len(records) == 0 {
		return "evidence_missing"
	}
	isServer := false
	if rec != nil {
		def, _ := rec["definition"].(string)
		isServer = slices.Contains(serverDefinitions, def)
	}
	if !isServer && !isTruthy(row["engine_build_verified"]) {
		return "engine_build_unverified"
	}
	return timingRecordReason(rec, final)
}

func computeStrataDecode(rec map[string]any) (any, string, any) {
	rate := rec["predicted_per_second"]
	if rate == nil {
		return nil, "engine_decode_rate_missing", nil
	}
	f, ok := strictFiniteNumber(rate)
	if !ok || f <= 0 {
		return nil, "nonpositive_engine_decode_rate", nil
	}
	return f, "", nil
}

func computeOMLXDecode(rec map[string]any, countKey string, seconds float64) (any, string, any) {
	if rate := rec["predicted_per_second"]; rate != nil {
		f, ok := strictFiniteNumber(rate)
		if !ok || f <= 0 {
			return nil, "nonpositive_engine_decode_rate", nil
		}
		return f, "", nil
	}
	count := mustInt64(rec[countKey])
	if count == 0 {
		return nil, "no_decode_steps_after_first_token", count
	}
	if seconds <= 0 {
		return nil, "nonpositive_engine_duration", count
	}
	return float64(count) / seconds, "", count
}

func computeStandardRate(code string, rec map[string]any, countKey string, seconds float64) (any, string, any) {
	rawCount := mustInt64(rec[countKey])
	count := rawCount
	if code == "L07" {
		if ds, ok := strictNonNegInt(rec["decode_steps"], math.MaxInt64); ok {
			count = ds
		} else if rawCount > 0 {
			count = rawCount - 1
		} else {
			count = 0
		}
	}
	if count == 0 {
		missing := "no_decode_steps_after_first_token"
		if code == "L06" {
			missing = "no_uncached_prompt_tokens"
		}
		return nil, missing, count
	}
	if seconds <= 0 {
		return nil, "nonpositive_engine_duration", count
	}
	return float64(count) / seconds, "", count
}

func computeOMLXPrefill(rec map[string]any, countKey string, seconds float64) (any, string, any) {
	count := mustInt64(rec[countKey])
	if count == 0 {
		return nil, "no_uncached_prompt_tokens", count
	}
	if rate := rec["prompt_per_second"]; rate != nil {
		f, ok := strictFiniteNumber(rate)
		if !ok || f <= 0 {
			return nil, "nonpositive_engine_duration", count
		}
		return f, "", count
	}
	if seconds <= 0 {
		return nil, "nonpositive_engine_duration", count
	}
	return float64(count) / seconds, "", count
}

func dispatchMetricRate(code string, rec map[string]any, countKey string, seconds float64) (any, string, any) {
	def, _ := rec["definition"].(string)
	if code == "L06" && def == OMLXDefinition {
		return computeOMLXPrefill(rec, countKey, seconds)
	}
	if code == "L07" && def == StrataDefinition {
		return computeStrataDecode(rec)
	}
	if code == "L07" && def == OMLXDefinition {
		return computeOMLXDecode(rec, countKey, seconds)
	}
	return computeStandardRate(code, rec, countKey, seconds)
}

func computeMetricRate(code, countKey, durKey string, rec map[string]any, reason string) map[string]any {
	var value, count, seconds any
	missing := reason
	if missing == "" && rec != nil {
		dur, _ := strictFiniteNumber(rec[durKey])
		sec := dur / 1000.0
		seconds = sec
		value, missing, count = dispatchMetricRate(code, rec, countKey, sec)
	}
	var missingVal any
	if missing != "" {
		missingVal = missing
	}
	var source any = Definition
	var cacheTokens any
	if rec != nil {
		source = rec["definition"]
		cacheTokens = normalizeJSONScalar(rec["cache_n"])
	}
	return map[string]any{
		"value":            value,
		"unit":             "token/s",
		"reason":           missingVal,
		"source":           source,
		"processed_tokens": count,
		"duration_seconds": seconds,
		"cache_tokens":     cacheTokens,
	}
}

func strictNonNegInt(v any, maxVal int64) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), n >= 0 && int64(n) <= maxVal
	case int64:
		return n, n >= 0 && n <= maxVal
	case int32:
		return int64(n), n >= 0 && int64(n) <= maxVal
	case json.Number:
		s := string(n)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		bi, ok := new(big.Int).SetString(s, 10)
		if !ok || bi.Sign() < 0 || !bi.IsInt64() {
			return 0, false
		}
		val := bi.Int64()
		return val, val <= maxVal
	default:
		return 0, false
	}
}

func strictFiniteNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func normalizeJSONScalar(v any) any {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int32:
		return int64(n)
	case float32:
		return float64(n)
	case json.Number:
		s := string(n)
		if !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i
			}
			return n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
		return n
	default:
		return v
	}
}

func mustInt64(v any) int64 {
	if i, ok := strictNonNegInt(v, math.MaxInt64); ok {
		return i
	}
	if f, ok := strictFiniteNumber(v); ok {
		return int64(f)
	}
	return 0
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
	default:
		return true
	}
}

func asMapSlice(v any) []map[string]any {
	switch s := v.(type) {
	case []map[string]any:
		return s
	case []any:
		out := make([]map[string]any, 0, len(s))
		for _, item := range s {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}
