package evidence

import "slices"

var (
	validPhases     = []string{"probe", "warmup", "baseline", "formal", "scoring", "residual", "finalizing"}
	validExecStates = []string{"completed", "failed", "cancelled", "invalid"}
)

func validateEventDocument(event map[string]any) error {
	return validateEventDocumentWithTrustedIDs(event, false)
}

func validateEventDocumentWithTrustedIDs(event map[string]any, trustedIDs bool) error {
	if event == nil {
		return NewEvidenceError("invalid_event")
	}
	if err := RequireCore(event, "event"); err != nil {
		return err
	}
	requiredBase := []string{
		"schema_version", "experiment_id", "trial_id", "run_id", "seq",
		"phase", "request_id", "monotonic_ns", "clock_id", "utc", "event_type", "data",
	}
	if len(event) != len(requiredBase) {
		return NewEvidenceError("invalid_event")
	}
	for _, k := range requiredBase {
		if _, ok := event[k]; !ok {
			return NewEvidenceError("invalid_event")
		}
	}
	phase, _ := event["phase"].(string)
	kind, _ := event["event_type"].(string)
	data, dataOk := asMap(event["data"])
	idsOK := trustedIDs || (isIdentifier(event["experiment_id"]) && isIdentifier(event["trial_id"]) &&
		isIdentifier(event["run_id"]) && isIdentifier(event["clock_id"]))
	if !idsOK || !isLabel(event["utc"]) || !slices.Contains(validPhases, phase) || !dataOk {
		return NewEvidenceError("invalid_event")
	}
	if _, ok := asPosInt(event["seq"]); !ok {
		return NewEvidenceError("invalid_event")
	}
	if _, ok := asNonNegInt(event["monotonic_ns"]); !ok {
		return NewEvidenceError("invalid_event")
	}
	if event["request_id"] != nil && !isIdentifier(event["request_id"]) {
		return NewEvidenceError("invalid_event")
	}
	if kind == "duration_started" || kind == "duration_closed" {
		if event["request_id"] != nil || phase != "formal" {
			return NewEvidenceError("invalid_event")
		}
		return validateDurationEventPayload(kind, data)
	}
	if kind != "idle_observed" && kind != "native_observed" && kind != "run_stopped" && event["request_id"] == nil {
		return NewEvidenceError("invalid_event")
	}
	return validateEventPayload(kind, phase, event, data)
}

func validateDurationEventPayload(kind string, data map[string]any) error {
	if kind == "duration_started" {
		if len(data) != 4 {
			return NewEvidenceError("invalid_event")
		}
		_, sOk := asNonNegInt(data["start_ns"])
		_, aOk := asNonNegInt(data["admission_deadline_ns"])
		_, dOk := asNonNegInt(data["drain_deadline_ns"])
		_, lOk := asPosInt(data["request_limit"])
		if !sOk || !aOk || !dOk || !lOk {
			return NewEvidenceError("invalid_event")
		}
		return nil
	}
	if len(data) != 4 {
		return NewEvidenceError("invalid_event")
	}
	reason, _ := data["reason"].(string)
	_, rOk := asNonNegInt(data["returned_requests"])
	_, cOk := asNonNegInt(data["completed_requests"])
	_, clOk := asNonNegInt(data["closed_ns"])
	validReasons := []string{"duration_elapsed", "request_limit_reached", "drain_deadline_exceeded", "interrupted"}
	if !slices.Contains(validReasons, reason) || !rOk || !cOk || !clOk {
		return NewEvidenceError("invalid_event")
	}
	return nil
}

func validateEventPayload(kind, phase string, event, data map[string]any) error {
	switch kind {
	case "request_started":
		return validateRequestStartedData(phase, data)
	case "request_finished":
		return validateRequestFinishedData(event, data)
	case "content", "reasoning":
		if _, ok := data["text"].(string); len(data) != 1 || !ok {
			return NewEvidenceError("invalid_event")
		}
	case "usage":
		if len(data) != 4 || !isLabel(data["source"]) ||
			(data["completion_tokens"] != nil && !isNonNeg(data["completion_tokens"])) ||
			(data["prompt_tokens"] != nil && !isNonNeg(data["prompt_tokens"])) ||
			(data["scope"] != nil && !isLabel(data["scope"])) {
			return NewEvidenceError("invalid_event")
		}
	case "finish":
		if len(data) != 1 || !isLabel(data["raw_finish_reason"]) {
			return NewEvidenceError("invalid_event")
		}
	case "protocol_end":
		if len(data) != 0 {
			return NewEvidenceError("invalid_event")
		}
	case "failure":
		if _, mOk := data["message"].(string); len(data) != 2 || !isLabel(data["category"]) || !mOk {
			return NewEvidenceError("invalid_event")
		}
	case "run_stopped":
		if len(data) != 1 || !isLabel(data["reason"]) {
			return NewEvidenceError("invalid_event")
		}
	case "http_response":
		code, ok := asInt64(data["status_code"])
		if len(data) != 1 || !ok || code < 100 || code > 599 {
			return NewEvidenceError("invalid_event")
		}
	case "arrival_capture":
		_, sOk := data["streaming"].(bool)
		if len(data) != 2 || !sOk || data["source"] != "decoded_delta" {
			return NewEvidenceError("invalid_event")
		}
	case "block_arrived":
		_, iOk := asPosInt(data["index"])
		ch, _ := data["channel"].(string)
		if len(data) != 2 || !iOk || (ch != "content" && ch != "reasoning") {
			return NewEvidenceError("invalid_event")
		}
	case "engine_timings":
		return validateEngineTimingsData(data)
	case "score":
		return validateScoreData(data)
	case "idle_observed":
		return validateIdleObservedData(data)
	case "native_observed":
		return validateNativeObservedData(data)
	case "native_wire":
		if _, tOk := data["text"].(string); len(data) != 2 || !isHex(data["client_request_id"], 32) || !tOk {
			return NewEvidenceError("invalid_event")
		}
	case "lab_wire":
		if _, tOk := data["text"].(string); len(data) != 3 || !isHex(data["request_id"], 32) || !isHex(data["server_instance_id"], 32) || !tOk {
			return NewEvidenceError("invalid_event")
		}
	case "lab_usage":
		return validateLabUsageData(data)
	default:
		return NewEvidenceError("invalid_event")
	}
	return nil
}

func isNonNeg(v any) bool {
	_, ok := asNonNegInt(v)
	return ok
}

func validateRequestStartedData(phase string, data map[string]any) error {
	if len(data) != 4 {
		return NewEvidenceError("invalid_event")
	}
	att, attOk := asInt64(data["attempt"])
	body, bodyOk := asMap(data["body"])
	if !attOk || att != 1 || !bodyOk {
		return NewEvidenceError("invalid_event")
	}
	if data["case_id"] != nil && !isIdentifier(data["case_id"]) {
		return NewEvidenceError("invalid_event")
	}
	if data["plan_index"] != nil && !isNonNeg(data["plan_index"]) {
		return NewEvidenceError("invalid_event")
	}
	if phase == "formal" && (data["case_id"] == nil || data["plan_index"] == nil) {
		return NewEvidenceError("invalid_event")
	}
	_, streamOk := body["stream"].(bool)
	_, genOk := asMap(body["generation"])
	if len(body) != 4 || !isLabel(body["model"]) || !streamOk || !genOk {
		return NewEvidenceError("invalid_event")
	}
	msgs, hasMsgs := body["messages"]
	hash, hasHash := body["messages_sha256"]
	if hasMsgs == hasHash {
		return NewEvidenceError("invalid_event")
	}
	if hasMsgs && validateMessagesValue(msgs) != nil {
		return NewEvidenceError("invalid_event")
	}
	if hasHash && !isHex(hash, 64) {
		return NewEvidenceError("invalid_event")
	}
	return nil
}

func validateRequestFinishedData(event, data map[string]any) error {
	bi, hasBI := data["block_intervals"]
	wantLen := 14
	if hasBI {
		wantLen = 15
	}
	if len(data) != wantLen {
		return NewEvidenceError("invalid_event")
	}
	if hasBI {
		if err := validateRequestBlockIntervals(bi); err != nil {
			return err
		}
	}
	state, _ := data["execution_state"].(string)
	budgetEx, bOk := data["budget_exhausted"].(bool)
	protoComplete, pOk := data["protocol_complete"].(bool)
	start, sOk := asNonNegInt(data["t_send_ns"])
	end, eOk := asNonNegInt(data["t_terminal_ns"])
	mono, _ := asNonNegInt(event["monotonic_ns"])
	_, cOk := data["content"].(string)
	_, rOk := data["reasoning"].(string)
	if !slices.Contains(validExecStates, state) || !bOk || !pOk || !sOk || !eOk || !cOk || !rOk {
		return NewEvidenceError("invalid_event")
	}
	if data["raw_finish_reason"] != nil {
		if _, ok := data["raw_finish_reason"].(string); !ok {
			return NewEvidenceError("invalid_event")
		}
	}
	if data["error_category"] != nil && !isLabel(data["error_category"]) {
		return NewEvidenceError("invalid_event")
	}
	if data["completion_tokens"] != nil && !isNonNeg(data["completion_tokens"]) {
		return NewEvidenceError("invalid_event")
	}
	if data["token_source"] != nil && !isLabel(data["token_source"]) {
		return NewEvidenceError("invalid_event")
	}
	if data["token_scope"] != nil && !isLabel(data["token_scope"]) {
		return NewEvidenceError("invalid_event")
	}
	if end < start || mono < end {
		return NewEvidenceError("invalid_event")
	}
	var firstContent, firstAnswer *int64
	if data["t_first_content_ns"] != nil {
		v, ok := asNonNegInt(data["t_first_content_ns"])
		if !ok || v < start || v > end {
			return NewEvidenceError("invalid_event")
		}
		firstContent = &v
	}
	if data["t_first_answer_ns"] != nil {
		v, ok := asNonNegInt(data["t_first_answer_ns"])
		if !ok || v < start || v > end {
			return NewEvidenceError("invalid_event")
		}
		firstAnswer = &v
	}
	if firstAnswer != nil && (firstContent == nil || *firstAnswer < *firstContent) {
		return NewEvidenceError("invalid_event")
	}
	rawFinish, _ := data["raw_finish_reason"].(string)
	completed := state == "completed"
	if completed && (!protoComplete || (rawFinish != "stop" && rawFinish != "length") || data["error_category"] != nil) {
		return NewEvidenceError("invalid_event")
	}
	if !completed && data["error_category"] == nil {
		return NewEvidenceError("invalid_event")
	}
	if budgetEx != (rawFinish == "length") {
		return NewEvidenceError("invalid_event")
	}
	return nil
}
