package stream

import "inferyard/internal/contracts/timing"

const (
	omlxKeyPromptTokens       = "prompt_tokens"
	omlxKeyCompletionTokens   = "completion_tokens"
	omlxKeyPromptDetails      = "prompt_tokens_details"
	omlxKeyCachedTokens       = "cached_tokens"
	omlxKeyPromptEvalDuration = "prompt_eval_duration"
	omlxKeyGenerationDuration = "generation_duration"
	omlxKeyPromptTPS          = "prompt_tokens_per_second"
	omlxKeyGenerationTPS      = "generation_tokens_per_second"
)

type EngineTimings struct {
	Definition         string   `json:"definition,omitempty"`
	Speculative        bool     `json:"speculative"`
	CacheN             *int64   `json:"cache_n"`
	PromptN            *int64   `json:"prompt_n"`
	PredictedN         *int64   `json:"predicted_n"`
	PromptMS           *float64 `json:"prompt_ms"`
	PredictedMS        *float64 `json:"predicted_ms"`
	PromptPerSecond    *float64 `json:"prompt_per_second"`
	PredictedPerSecond *float64 `json:"predicted_per_second"`
}

func (t *EngineTimings) Clone() *EngineTimings {
	if t == nil {
		return nil
	}
	cp := *t
	cp.CacheN = cloneInt64Ptr(t.CacheN)
	cp.PromptN = cloneInt64Ptr(t.PromptN)
	cp.PredictedN = cloneInt64Ptr(t.PredictedN)
	cp.PromptMS = cloneFloat64Ptr(t.PromptMS)
	cp.PredictedMS = cloneFloat64Ptr(t.PredictedMS)
	cp.PromptPerSecond = cloneFloat64Ptr(t.PromptPerSecond)
	cp.PredictedPerSecond = cloneFloat64Ptr(t.PredictedPerSecond)
	return &cp
}

func ExtractEngineTimings(obj map[string]any) *EngineTimings {
	if obj == nil {
		return nil
	}
	if raw, ok := asMap(obj["timings"]); ok {
		return parseDirectTimings(raw)
	}
	if usage, ok := asMap(obj["usage"]); ok {
		return parseOMLXUsageTimings(usage)
	}
	return nil
}

func ExtractRawTimings(obj map[string]any) map[string]any {
	if obj == nil {
		return nil
	}
	if rawTimings, ok := asMap(obj["timings"]); ok {
		return rawTimings
	}
	if usage, ok := asMap(obj["usage"]); ok {
		return ExtractOMLXRawTimings(usage)
	}
	return nil
}

func hasOMLXUsageTimingKeys(usage map[string]any) bool {
	if usage == nil {
		return false
	}
	_, hasGenDur := usage[omlxKeyGenerationDuration]
	_, hasGenTPS := usage[omlxKeyGenerationTPS]
	_, hasPromptTPS := usage[omlxKeyPromptTPS]
	return hasGenDur || hasGenTPS || hasPromptTPS
}

func optNonNegFloat(m map[string]any, key string) (float64, bool, bool) {
	raw := m[key]
	if raw == nil {
		return 0, false, true
	}
	f, ok := AsNonNegFloat(raw)
	return f, true, ok
}

func ExtractOMLXRawTimings(usage map[string]any) map[string]any {
	if !hasOMLXUsageTimingKeys(usage) {
		return nil
	}
	promptTokens, pOK := AsNonNegIntStrict(usage[omlxKeyPromptTokens])
	completionTokens, cOK := AsNonNegIntStrict(usage[omlxKeyCompletionTokens])
	if !pOK || !cOK {
		return nil
	}
	var cached int64
	if details := usage[omlxKeyPromptDetails]; details != nil {
		m, ok := asMap(details)
		if !ok {
			return nil
		}
		if raw := m[omlxKeyCachedTokens]; raw != nil {
			v, ok := AsNonNegIntStrict(raw)
			if !ok {
				return nil
			}
			cached = v
		}
	}
	promptDur, _, pdOK := optNonNegFloat(usage, omlxKeyPromptEvalDuration)
	genDur, _, gdOK := optNonNegFloat(usage, omlxKeyGenerationDuration)
	promptTPS, hasPTPS, ptOK := optNonNegFloat(usage, omlxKeyPromptTPS)
	genTPS, hasGTPS, gtOK := optNonNegFloat(usage, omlxKeyGenerationTPS)
	if !pdOK || !gdOK || !ptOK || !gtOK {
		return nil
	}
	promptN := max(promptTokens-cached, 0)
	var pTPSAny, gTPSAny any
	if hasPTPS {
		pTPSAny = promptTPS
	}
	if hasGTPS {
		gTPSAny = genTPS
	}
	return map[string]any{
		"cache_n":              cached,
		"prompt_n":             promptN,
		"predicted_n":          completionTokens,
		"prompt_ms":            promptDur * 1000.0,
		"predicted_ms":         genDur * 1000.0,
		"prompt_per_second":    pTPSAny,
		"predicted_per_second": gTPSAny,
	}
}

func parseDirectTimings(raw map[string]any) *EngineTimings {
	et := &EngineTimings{Definition: timing.ServerDefinition}
	if def, ok := raw["definition"].(string); ok && def != "" {
		et.Definition = def
	}
	if spec, ok := raw["speculative"].(bool); ok && spec {
		et.Speculative = true
	}
	if _, hasDraft := raw["draft_n"]; hasDraft {
		et.Speculative = true
	}
	if _, hasAcc := raw["draft_n_accepted"]; hasAcc {
		et.Speculative = true
	}
	hasAny := false
	if v, ok := AsNonNegInt(raw["cache_n"]); ok {
		et.CacheN = int64Ptr(v)
		hasAny = true
	}
	if v, ok := AsNonNegInt(raw["prompt_n"]); ok {
		et.PromptN = int64Ptr(v)
		hasAny = true
	}
	if v, ok := AsNonNegInt(raw["predicted_n"]); ok {
		et.PredictedN = int64Ptr(v)
		hasAny = true
	}
	if v, ok := AsNonNegFloat(raw["prompt_ms"]); ok {
		et.PromptMS = float64Ptr(v)
		hasAny = true
	}
	if v, ok := AsNonNegFloat(raw["predicted_ms"]); ok {
		et.PredictedMS = float64Ptr(v)
		hasAny = true
	}
	if v, ok := AsNonNegFloat(raw["prompt_per_second"]); ok {
		et.PromptPerSecond = float64Ptr(v)
		hasAny = true
	}
	if v, ok := AsNonNegFloat(raw["predicted_per_second"]); ok {
		et.PredictedPerSecond = float64Ptr(v)
		hasAny = true
	}
	if !hasAny {
		return nil
	}
	return et
}

func parseOMLXUsageTimings(usage map[string]any) *EngineTimings {
	if !hasOMLXUsageTimingKeys(usage) {
		return nil
	}
	et := &EngineTimings{Definition: timing.OMLXDefinition}
	if promptTokens, ok := AsNonNegInt(usage[omlxKeyPromptTokens]); ok {
		if det, dOK := asMap(usage[omlxKeyPromptDetails]); dOK {
			if c, cOK := AsNonNegInt(det[omlxKeyCachedTokens]); cOK {
				et.CacheN = int64Ptr(c)
				et.PromptN = int64Ptr(max(promptTokens-c, 0))
			}
		}
	}
	if comp, ok := AsNonNegInt(usage[omlxKeyCompletionTokens]); ok {
		et.PredictedN = int64Ptr(comp)
	}
	if v, ok := AsNonNegFloat(usage[omlxKeyPromptEvalDuration]); ok {
		et.PromptMS = float64Ptr(v * 1000.0)
	}
	if v, ok := AsNonNegFloat(usage[omlxKeyGenerationDuration]); ok {
		et.PredictedMS = float64Ptr(v * 1000.0)
	}
	if v, ok := AsNonNegFloat(usage[omlxKeyPromptTPS]); ok {
		et.PromptPerSecond = float64Ptr(v)
	}
	if v, ok := AsNonNegFloat(usage[omlxKeyGenerationTPS]); ok {
		et.PredictedPerSecond = float64Ptr(v)
	}
	return et
}
