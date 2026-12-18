package evidence

// FixedOutputMode is the strict fixed-length output protocol mode.
const FixedOutputMode = "strict_fixed_length"

// FixedOutputEnabled reports whether workload enables strict_fixed_length mode.
func FixedOutputEnabled(workload map[string]any) bool {
	if workload == nil {
		return false
	}
	return workload["output_mode"] == FixedOutputMode
}

// VerifyFixedOutputProbe verifies strict fixed-output probe effective parameters and usage.
func VerifyFixedOutputProbe(effective, response map[string]any, target int64) (map[string]any, error) {
	slots, ok := asSlice(effective["slots"])
	if !ok || len(slots) != 1 {
		return nil, &PreflightError{Code: "strict_output_probe_not_verified"}
	}
	slot0, ok := asMap(slots[0])
	if !ok {
		return nil, &PreflightError{Code: "strict_output_probe_not_verified"}
	}
	params, ok := asMap(slot0["params"])
	maxTok, maxOk := asInt64(params["max_tokens"])
	compTok, compOk := asInt64(response["completion_tokens"])
	if !ok || params["ignore_eos"] != true || !maxOk || maxTok != target ||
		response["execution_state"] != "completed" || response["raw_finish_reason"] != "length" ||
		!compOk || compTok != target || response["token_source"] != "endpoint.usage" ||
		response["token_scope"] != "completion_tokens" {
		return nil, &PreflightError{Code: "strict_output_probe_not_verified"}
	}
	return map[string]any{
		"definition":    "strict_fixed_output.v1",
		"target_tokens": target,
		"ignore_eos":    true,
		"source":        "slots.params+probe.usage",
		"stop_scope":    "empty_request_stop_not_exposed_by_slots",
	}, nil
}

// ExpectedRequestBody computes and memoizes the expected frozen request body for strict/cache proofs.
func ExpectedRequestBody(
	workload, config map[string]any, cases map[string]map[string]any,
	event map[string]any, ordinal int, strict bool, memo map[string]map[string]any,
) (map[string]any, error) {
	reqID, _ := event["request_id"].(string)
	memoKey := reqID + "|0"
	if strict {
		memoKey = reqID + "|1"
	}
	if memo != nil {
		if cached, ok := memo[memoKey]; ok {
			return cached, nil
		}
	}
	prompt, err := ExpectedPrompt(config, cases, event)
	if err != nil {
		return nil, err
	}
	data, _ := asMap(event["data"])
	evBody, _ := asMap(data["body"])
	stream, _ := evBody["stream"].(bool)
	expected, err := RequestBodyForAdapter(config, prompt, stream)
	if err != nil {
		return nil, err
	}
	if strict {
		expected["ignore_eos"] = true
	}
	if _, hasCache := workload["cache_protocol"]; hasCache {
		phase, _ := event["phase"].(string)
		expected["cache_prompt"] = CacheRequestValue(config, phase, ordinal)
		expected["n_cache_reuse"] = int64(0)
	}
	if memo != nil {
		memo[memoKey] = expected
	}
	return expected, nil
}

// VerifyFixedOutputExecution verifies frozen request bodies and probes for strict_fixed_length mode.
func VerifyFixedOutputExecution(
	trial *TrialEvidence, workload, config, bundle map[string]any,
	events []map[string]any, caps *EngineCapabilities, memo map[string]map[string]any,
) error {
	strict := FixedOutputEnabled(workload)
	var starts []map[string]any
	for _, e := range events {
		if e["event_type"] == "request_started" {
			starts = append(starts, e)
		}
	}
	var manifestFiles map[string]any
	if trial.manifest != nil {
		manifestFiles, _ = asMap(trial.manifest["files"])
	}
	cases := bundleCasesMap(bundle)
	if memo == nil {
		memo = map[string]map[string]any{}
	}
	hasFormal := false
	for idx, event := range starts {
		ordinal := idx + 1
		if event["phase"] == "formal" {
			hasFormal = true
		}
		body, err := trial.RequestBody(event)
		if err != nil {
			return err
		}
		if !strict {
			if body != nil && body["ignore_eos"] == true {
				return NewEvidenceError("strict_output_request_without_frozen_mode")
			}
			continue
		}
		if manifestFiles != nil {
			ref, rErr := trial.RequestRef(event)
			if rErr != nil {
				return rErr
			}
			p, _ := ref["path"].(string)
			if _, ok := manifestFiles[p]; !ok {
				return NewEvidenceError("strict_output_request_unsealed")
			}
		}
		expected, err := ExpectedRequestBody(workload, config, cases, event, ordinal, true, memo)
		if err != nil {
			return err
		}
		if !ValuesEqual(body, expected) {
			return NewEvidenceError("strict_output_request_differs_from_frozen_protocol")
		}
	}
	if !strict || !hasFormal {
		return nil
	}
	if err := requirePrismEngine(trial, manifestFiles, caps, "strict_output_engine_evidence_unsealed", "strict_output_engine_unverified"); err != nil {
		return err
	}
	var probes []map[string]any
	for _, e := range starts {
		if e["phase"] == "probe" {
			probes = append(probes, e)
		}
	}
	if len(probes) == 0 {
		return nil
	}
	ends := finishedMap(events)
	target, _ := asInt64(workload["output_budget_tokens"])
	for _, stream := range []bool{false, true} {
		stage := "ordinary"
		if stream {
			stage = "stream"
		}
		var matching []map[string]any
		for _, e := range probes {
			d, _ := asMap(e["data"])
			b, _ := asMap(d["body"])
			if s, ok := b["stream"].(bool); ok && s == stream {
				matching = append(matching, e)
			}
		}
		sealed := true
		if manifestFiles != nil {
			var sErr error
			sealed, sErr = ObservationSealed(trial, "effective_parameters", stage, "", manifestFiles)
			if sErr != nil {
				return sErr
			}
		}
		if len(matching) != 1 || !sealed {
			return NewEvidenceError("strict_output_probe_evidence_missing")
		}
		eff, err := trial.Observation("effective_parameters", stage, "")
		if err != nil {
			return err
		}
		reqID, _ := matching[0]["request_id"].(string)
		if _, err := VerifyFixedOutputProbe(eff, ends[reqID], target); err != nil {
			return NewEvidenceError("strict_output_probe_evidence_invalid")
		}
	}
	return nil
}

func finishedMap(events []map[string]any) map[string]map[string]any {
	ends := map[string]map[string]any{}
	for _, e := range events {
		if e["event_type"] == "request_finished" {
			if reqID, ok := e["request_id"].(string); ok {
				if d, ok := asMap(e["data"]); ok {
					ends[reqID] = d
				}
			}
		}
	}
	return ends
}

// VerifyCacheExecution verifies the frozen prism_prefix_reuse.v1 request sequence.
func VerifyCacheExecution(
	trial *TrialEvidence, workload, config, bundle map[string]any,
	events []map[string]any, caps *EngineCapabilities, memo map[string]map[string]any,
) error {
	if _, hasCache := workload["cache_protocol"]; !hasCache {
		return nil
	}
	if err := ValidateCacheInputs(workload, config); err != nil {
		return err
	}
	var starts []map[string]any
	for _, e := range events {
		if e["event_type"] == "request_started" {
			starts = append(starts, e)
		}
	}
	if len(starts) == 0 {
		return nil
	}
	var manifestFiles map[string]any
	if trial.manifest != nil {
		manifestFiles, _ = asMap(trial.manifest["files"])
	}
	if err := requirePrismEngine(trial, manifestFiles, caps, "cache_protocol_engine_unsealed", "cache_protocol_engine_unverified"); err != nil {
		return err
	}
	first := starts[0]
	hasProbes := first["phase"] == "probe"
	if hasProbes {
		d, _ := asMap(first["data"])
		b, _ := asMap(d["body"])
		if b["stream"] != false {
			return NewEvidenceError("cache_protocol_initial_probe_missing")
		}
	}
	ends := finishedMap(events)
	if hasProbes && len(starts) > 1 {
		firstID, _ := first["request_id"].(string)
		if ends[firstID]["execution_state"] != "completed" {
			return NewEvidenceError("cache_protocol_initial_probe_not_completed")
		}
	}
	probeCount := 0
	if hasProbes {
		probeCount = 2
	}
	execCfg, _ := asMap(config["execution"])
	warmupCount, _ := asInt64(execCfg["warmup_count"])
	warmupEnd := probeCount + int(warmupCount)
	cases := bundleCasesMap(bundle)
	if memo == nil {
		memo = map[string]map[string]any{}
	}
	strict := FixedOutputEnabled(workload)
	for idx, event := range starts {
		ordinal := idx + 1
		expectedPhase := "formal"
		if ordinal <= probeCount {
			expectedPhase = "probe"
		} else if ordinal <= warmupEnd {
			expectedPhase = "warmup"
		}
		expectedStream := true
		if hasProbes && ordinal == 1 {
			expectedStream = false
		}
		d, _ := asMap(event["data"])
		b, _ := asMap(d["body"])
		if event["phase"] != expectedPhase || b["stream"] != expectedStream {
			return NewEvidenceError("cache_protocol_request_sequence_mismatch")
		}
		reqID, _ := event["request_id"].(string)
		if expectedPhase != "formal" && ordinal < len(starts) && ends[reqID]["execution_state"] != "completed" {
			return NewEvidenceError("cache_protocol_continued_after_unsuccessful_request")
		}
		body, err := VerifySealedRequest(trial, event, manifestFiles, "cache_protocol_request_unsealed")
		if err != nil {
			return err
		}
		phase, _ := event["phase"].(string)
		if body["cache_prompt"] != CacheRequestValue(config, phase, ordinal) {
			return NewEvidenceError("cache_protocol_request_policy_mismatch")
		}
		expected, err := ExpectedRequestBody(workload, config, cases, event, ordinal, strict, memo)
		if err != nil {
			return err
		}
		if !ValuesEqual(body, expected) {
			return NewEvidenceError("cache_protocol_request_differs_from_plan")
		}
	}
	return nil
}
