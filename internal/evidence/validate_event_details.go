package evidence

import "slices"

var (
	validTimingDefs = []string{
		"prism.adfffbe41.timings.v1",
		"llama_cpp.server.timings.v1",
		"strata.server.timings.v1",
		"omlx.server.timings.v1",
	}
	validScoreCategories = []string{
		"instruction", "extraction", "qa", "math", "classification", "structured", "performance", "svg",
		"os_windows", "os_linux", "os_macos",
	}
	validScoreQuality = []string{"pass", "fail", "unscorable", "not_applicable"}
)

func validateEngineTimingsData(data map[string]any) error {
	def, _ := data["definition"].(string)
	_, fOk := data["final"].(bool)
	_, spOk := data["speculative"].(bool)
	if !slices.Contains(validTimingDefs, def) || !fOk || !spOk {
		return NewEvidenceError("invalid_event")
	}
	allowed := map[string]bool{
		"definition": true, "final": true, "speculative": true, "missing_reason": true,
		"cache_n": true, "prompt_n": true, "predicted_n": true, "decode_steps": true,
		"prompt_ms": true, "predicted_ms": true, "prompt_per_second": true, "predicted_per_second": true,
	}
	for k := range data {
		if !allowed[k] {
			return NewEvidenceError("invalid_event")
		}
	}
	for _, req := range []string{"definition", "final", "speculative", "missing_reason", "cache_n", "prompt_n", "predicted_n", "prompt_ms", "predicted_ms"} {
		if _, ok := data[req]; !ok {
			return NewEvidenceError("invalid_event")
		}
	}
	countsOK := true
	for _, k := range []string{"cache_n", "prompt_n", "predicted_n"} {
		if data[k] == nil {
			countsOK = false
			continue
		}
		if _, ok := asNonNegInt(data[k]); !ok {
			return NewEvidenceError("invalid_event")
		}
	}
	if dsRaw, exists := data["decode_steps"]; exists && dsRaw != nil {
		ds, ok := asNonNegInt(dsRaw)
		if !ok {
			countsOK = false
		} else if predN, pOk := asNonNegInt(data["predicted_n"]); pOk && ds > predN {
			countsOK = false
		}
	}
	dursOK := true
	for _, k := range []string{"prompt_ms", "predicted_ms"} {
		if data[k] == nil {
			dursOK = false
			continue
		}
		f, ok := asFloat64(data[k])
		if !ok || f < 0 || f > 1e15 {
			return NewEvidenceError("invalid_event")
		}
	}
	ratesOK := true
	for _, k := range []string{"prompt_per_second", "predicted_per_second"} {
		if v, exists := data[k]; exists && v != nil {
			f, ok := asFloat64(v)
			if !ok || f < 0 || f > 1e15 {
				ratesOK = false
			}
		}
	}
	valid := countsOK && dursOK && ratesOK
	if valid && data["missing_reason"] != nil {
		return NewEvidenceError("invalid_event")
	}
	if !valid && data["missing_reason"] != "invalid_engine_timings" {
		return NewEvidenceError("invalid_event")
	}
	return nil
}

func validateScoreData(data map[string]any) error {
	sv, svOk := asInt64(data["schema_version"])
	cat, _ := data["category"].(string)
	qs, _ := data["quality_state"].(string)
	if !svOk || sv != SchemaVersion || !slices.Contains(validScoreCategories, cat) ||
		!slices.Contains(validScoreQuality, qs) || !isHex(data["scorer_sha256"], 64) {
		return NewEvidenceError("invalid_event")
	}
	if qs == "unscorable" && !isLabel(data["reason"]) {
		return NewEvidenceError("invalid_event")
	}
	isUnscored := cat == "performance" || cat == "svg"
	if isUnscored != (qs == "not_applicable") {
		return NewEvidenceError("invalid_event")
	}
	return nil
}

func validateLabUsageData(data map[string]any) error {
	reasons, rOk := asMap(data["usage_missing_reasons"])
	if len(data) != 5 || !rOk || len(reasons) != 4 {
		return NewEvidenceError("invalid_event")
	}
	keys := []string{"prompt_tokens", "completion_tokens", "cached_tokens", "reasoning_tokens"}
	vals := map[string]*int64{}
	for _, k := range keys {
		raw, ok := data[k]
		reason, rExists := reasons[k]
		if !ok || !rExists {
			return NewEvidenceError("invalid_event")
		}
		if raw == nil {
			if reason != "not_reported" {
				return NewEvidenceError("invalid_event")
			}
		} else {
			n, nOk := asNonNegInt(raw)
			if !nOk || reason != nil {
				return NewEvidenceError("invalid_event")
			}
			vals[k] = &n
		}
	}
	if vals["cached_tokens"] != nil && vals["prompt_tokens"] != nil && *vals["cached_tokens"] > *vals["prompt_tokens"] {
		return NewEvidenceError("invalid_event")
	}
	if vals["reasoning_tokens"] != nil && vals["completion_tokens"] != nil && *vals["reasoning_tokens"] > *vals["completion_tokens"] {
		return NewEvidenceError("invalid_event")
	}
	return nil
}

func validateIdleObservedData(data map[string]any) error {
	state, _ := data["state"].(string)
	source, _ := data["source"].(string)
	if (state != "idle" && state != "busy" && state != "unknown") || source == "" {
		return NewEvidenceError("invalid_event")
	}
	labRaw, hasLab := data["lab_snapshot"]
	if !hasLab {
		if len(data) != 2 || source == "/lab/v1/lifecycle" {
			return NewEvidenceError("invalid_event")
		}
		return nil
	}
	if len(data) != 3 || source != "/lab/v1/lifecycle" {
		return NewEvidenceError("invalid_event")
	}
	lab, ok := asMap(labRaw)
	if !ok || len(lab) != 3 {
		return NewEvidenceError("invalid_event")
	}
	lifeMap, lOk := asMap(lab["lifecycle"])
	if !lOk {
		return NewEvidenceError("invalid_event")
	}
	inst, _ := lifeMap["server_instance_id"].(string)
	life, err := validateLabLifecycleMap(lifeMap, inst)
	if err != nil {
		return NewEvidenceError("invalid_event")
	}
	reqRaw, reqExists := lab["request"]
	cancelRaw, cancelExists := lab["cancellation"]
	if !reqExists || !cancelExists {
		return NewEvidenceError("invalid_event")
	}
	var reqMap map[string]any
	if reqRaw != nil {
		var rOk bool
		reqMap, rOk = asMap(reqRaw)
		if !rOk {
			return NewEvidenceError("invalid_event")
		}
		reqID, _ := reqMap["request_id"].(string)
		if _, err := validateLabRequestMap(reqMap, inst, reqID); err != nil {
			return NewEvidenceError("invalid_event")
		}
	}
	if cancelRaw != nil {
		if reqMap == nil {
			return NewEvidenceError("invalid_event")
		}
		cancelMap, cOk := asMap(cancelRaw)
		if !cOk {
			return NewEvidenceError("invalid_event")
		}
		reqID, _ := reqMap["request_id"].(string)
		parsed, err := validateLabCancelMap(cancelMap, inst, reqID)
		if err != nil {
			return NewEvidenceError("invalid_event")
		}
		if _, hasErr := parsed["error"]; hasErr {
			return NewEvidenceError("invalid_event")
		}
	}
	idle := isLabIdleMap(life) && (reqMap == nil || reqMap["phase"] == "released")
	if (state == "idle") != idle {
		return NewEvidenceError("invalid_event")
	}
	return nil
}

func validateNativeObservedData(data map[string]any) error {
	if len(data) != 4 {
		return NewEvidenceError("invalid_event")
	}
	if _, sOk := asMap(data["signals"]); !sOk || data["scope"] != "native_endpoints" || !isLabel(data["missing_reason"]) {
		return NewEvidenceError("invalid_event")
	}
	if c := data["cancellation"]; c != nil {
		cm, ok := asMap(c)
		if !ok || len(cm) != 3 || cm["client_action"] != "close_http_response_context" ||
			cm["native_cancel"] != nil || !isLabel(cm["missing_reason"]) {
			return NewEvidenceError("invalid_event")
		}
	}
	return nil
}
