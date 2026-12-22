package tuning

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/engine"
)

type LossyClassification struct {
	Lossy   bool     `json:"lossy"`
	Reasons []string `json:"reasons,omitempty"`
}

func ClassifyArgs(family string, extraArgs []string) LossyClassification {
	return ClassifyObserved(family, extraArgs, nil)
}

func ClassifyObserved(family string, extraArgs []string, observedParams map[string]any) LossyClassification {
	spec, ok := engine.TuningSpecOf(engine.CanonicalID(family))
	if !ok {
		return LossyClassification{}
	}
	var reasons []string
	for _, rule := range spec.KVQuantRules {
		argVal := lastFlagValue(extraArgs, rule.Flags...)
		for _, raw := range []string{argVal, observedParamValue(observedParams, rule.ObservedKey)} {
			if val := strings.ToLower(strings.TrimSpace(raw)); val != "" && !slices.Contains(rule.LosslessValues, val) {
				reasons = append(reasons, rule.ReasonPrefix+val)
			}
		}
	}
	reasons = sortedUniqueStrings(reasons)
	return LossyClassification{Lossy: len(reasons) > 0, Reasons: reasons}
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
