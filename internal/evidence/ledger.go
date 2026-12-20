package evidence

import (
	"slices"
	"strings"
)

var (
	ProjectionEvents = map[string]bool{
		"request_started": true, "request_finished": true, "score": true,
		"duration_started": true, "duration_closed": true, "run_stopped": true,
		"idle_observed": true, "native_observed": true,
	}
	validPhases          = []string{"probe", "warmup", "baseline", "formal", "scoring", "residual", "finalizing"}
	validExecStates      = []string{"completed", "failed", "cancelled", "invalid"}
	validDurationReasons = []string{"duration_elapsed", "request_limit_reached", "drain_deadline_exceeded", "interrupted"}
	validTimingDefs      = []string{"prism.adfffbe41.timings.v1", "llama_cpp.server.timings.v1", "strata.server.timings.v1", "omlx.server.timings.v1"}
	validScoreCategories = []string{"instruction", "extraction", "qa", "math", "classification", "structured", "performance", "svg", "os_windows", "os_linux", "os_macos"}
	validScoreQuality    = []string{"pass", "fail", "unscorable", "not_applicable"}
	eventBaseKeys        = []string{"schema_version", "experiment_id", "trial_id", "run_id", "seq", "phase", "request_id", "monotonic_ns", "clock_id", "utc", "event_type", "data"}
)

type ReduceOptions struct {
	Run, Selection, Duration map[string]any
	Cases                    map[string]map[string]any
	Projection               bool
}

type ReducedLedger struct {
	Requests            []map[string]any
	ClockID, StopReason string
}

func validateEventDocumentWithTrustedIDs(event map[string]any, trustedIDs bool) error {
	inv := NewEvidenceError("invalid_event")
	if event == nil {
		return inv
	}
	if err := RequireCore(event, "event"); err != nil {
		return err
	}
	phase, kind := strAt(event, "phase"), strAt(event, "event_type")
	data, dataOk := asMap(event["data"])
	idsOK := trustedIDs || (isIdentifier(event["experiment_id"]) && isIdentifier(event["trial_id"]) && isIdentifier(event["run_id"]) && isIdentifier(event["clock_id"]))
	if !hasExactKeys(event, eventBaseKeys) || !idsOK || !isLabel(event["utc"]) || !slices.Contains(validPhases, phase) ||
		!dataOk || !isPos(event["seq"]) || !isNonNeg(event["monotonic_ns"]) || (event["request_id"] != nil && !isIdentifier(event["request_id"])) {
		return inv
	}
	if kind == "duration_started" || kind == "duration_closed" {
		if event["request_id"] != nil || phase != "formal" || len(data) != 4 ||
			(kind == "duration_started" && (!isNonNeg(data["start_ns"]) || !isNonNeg(data["admission_deadline_ns"]) || !isNonNeg(data["drain_deadline_ns"]) || !isPos(data["request_limit"]))) ||
			(kind == "duration_closed" && (!slices.Contains(validDurationReasons, strAt(data, "reason")) || !isNonNeg(data["returned_requests"]) || !isNonNeg(data["completed_requests"]) || !isNonNeg(data["closed_ns"]))) {
			return inv
		}
		return nil
	}
	if kind != "idle_observed" && kind != "native_observed" && kind != "run_stopped" && event["request_id"] == nil {
		return inv
	}
	valid := false
	switch kind {
	case "request_started":
		att, attOk := asInt64(data["attempt"])
		body := mapAt(data, "body")
		_, hasMsgs := body["messages"]
		_, hasHash := body["messages_sha256"]
		valid = len(data) == 4 && attOk && att == 1 && len(body) == 4 && isLabel(body["model"]) && isBool(body["stream"]) && mapAt(body, "generation") != nil &&
			(data["case_id"] == nil || isIdentifier(data["case_id"])) && (data["plan_index"] == nil || isNonNeg(data["plan_index"])) &&
			(phase != "formal" || (data["case_id"] != nil && data["plan_index"] != nil)) &&
			hasMsgs != hasHash && (!hasMsgs || validateMessagesValue(body["messages"]) == nil) && (!hasHash || isHex(body["messages_sha256"], 64))
	case "request_finished":
		return validateRequestFinishedData(event, data)
	case "content", "reasoning":
		valid = len(data) == 1 && isStr(data["text"])
	case "usage":
		valid = len(data) == 4 && isLabel(data["source"]) && (data["completion_tokens"] == nil || isNonNeg(data["completion_tokens"])) &&
			(data["prompt_tokens"] == nil || isNonNeg(data["prompt_tokens"])) && (data["scope"] == nil || isLabel(data["scope"]))
	case "finish":
		valid = len(data) == 1 && isLabel(data["raw_finish_reason"])
	case "protocol_end":
		valid = len(data) == 0
	case "failure":
		valid = len(data) == 2 && isLabel(data["category"]) && isStr(data["message"])
	case "run_stopped":
		valid = len(data) == 1 && isLabel(data["reason"])
	case "http_response":
		code, ok := asInt64(data["status_code"])
		valid = len(data) == 1 && ok && code >= 100 && code <= 599
	case "arrival_capture":
		valid = len(data) == 2 && isBool(data["streaming"]) && data["source"] == "decoded_delta"
	case "block_arrived":
		ch := strAt(data, "channel")
		valid = len(data) == 2 && isPos(data["index"]) && (ch == "content" || ch == "reasoning")
	case "engine_timings":
		valid = isBool(data["final"]) && isBool(data["speculative"]) && slices.Contains(validTimingDefs, strAt(data, "definition"))
	case "score":
		sv, svOk := asInt64(data["schema_version"])
		cat, qs := strAt(data, "category"), strAt(data, "quality_state")
		valid = svOk && sv == SchemaVersion && slices.Contains(validScoreCategories, cat) && slices.Contains(validScoreQuality, qs) &&
			isHex(data["scorer_sha256"], 64) && (qs != "unscorable" || isLabel(data["reason"])) && ((cat == "performance" || cat == "svg") == (qs == "not_applicable"))
	case "idle_observed":
		return validateIdleObservedData(data)
	case "native_observed":
		valid = len(data) == 4 && mapAt(data, "signals") != nil && data["scope"] == "native_endpoints" && isLabel(data["missing_reason"])
	case "native_wire":
		valid = len(data) == 2 && isHex(data["client_request_id"], 32) && isStr(data["text"])
	case "lab_wire":
		valid = len(data) == 3 && isHex(data["request_id"], 32) && isHex(data["server_instance_id"], 32) && isStr(data["text"])
	case "lab_usage":
		reasons := mapAt(data, "usage_missing_reasons")
		valid = len(data) == 5 && len(reasons) == 4 && !slices.ContainsFunc([]string{"prompt_tokens", "completion_tokens", "cached_tokens", "reasoning_tokens"}, func(k string) bool {
			return (data[k] == nil && reasons[k] != "not_reported") || (data[k] != nil && (!isNonNeg(data[k]) || reasons[k] != nil))
		})
	}
	if !valid {
		return inv
	}
	return nil
}

func validateRequestFinishedData(event, data map[string]any) error {
	inv := NewEvidenceError("invalid_event")
	wantLen := 14
	if bi, hasBI := data["block_intervals"]; hasBI {
		wantLen = 15
		if err := validateRequestBlockIntervals(bi); err != nil {
			return err
		}
	}
	state, rawFinish := strAt(data, "execution_state"), strAt(data, "raw_finish_reason")
	budgetEx, bOk := data["budget_exhausted"].(bool)
	protoComplete, pOk := data["protocol_complete"].(bool)
	start, sOk := asNonNegInt(data["t_send_ns"])
	end, eOk := asNonNegInt(data["t_terminal_ns"])
	mono, _ := asNonNegInt(event["monotonic_ns"])
	if len(data) != wantLen || !slices.Contains(validExecStates, state) || !bOk || !pOk || !sOk || !eOk || !isStr(data["content"]) || !isStr(data["reasoning"]) || end < start || mono < end {
		return inv
	}
	firstC, hasFirstC := asNonNegInt(data["t_first_content_ns"])
	if data["t_first_content_ns"] != nil && (!hasFirstC || firstC < start || firstC > end) {
		return inv
	}
	if v := data["t_first_answer_ns"]; v != nil {
		if n, ok := asNonNegInt(v); !ok || n < start || n > end || !hasFirstC || n < firstC {
			return inv
		}
	}
	if (state == "completed" && (!protoComplete || (rawFinish != "stop" && rawFinish != "length") || data["error_category"] != nil)) ||
		(state != "completed" && data["error_category"] == nil) || budgetEx != (rawFinish == "length") {
		return inv
	}
	return nil
}

func validateIdleObservedData(data map[string]any) error {
	inv := NewEvidenceError("invalid_event")
	state, source := strAt(data, "state"), strAt(data, "source")
	if (state != "idle" && state != "busy" && state != "unknown") || source == "" {
		return inv
	}
	labRaw, hasLab := data["lab_snapshot"]
	if !hasLab {
		if len(data) != 2 || source == "/lab/v1/lifecycle" {
			return inv
		}
		return nil
	}
	lab := mapAt(map[string]any{"v": labRaw}, "v")
	if len(data) != 3 || source != "/lab/v1/lifecycle" || len(lab) != 3 {
		return inv
	}
	lifeMap := mapAt(lab, "lifecycle")
	inst := strAt(lifeMap, "server_instance_id")
	active, poisoned, err := validateLabLifecycleMap(lifeMap, inst)
	if err != nil {
		return inv
	}
	reqMap := mapAt(lab, "request")
	if lab["request"] != nil {
		if reqMap == nil || validateLabRequestMap(reqMap, inst, strAt(reqMap, "request_id")) != nil {
			return inv
		}
	}
	if lab["cancellation"] != nil {
		if cm, ok := asMap(lab["cancellation"]); reqMap == nil || !ok {
			return inv
		} else if isErr, err := validateLabCancelMap(cm, inst, strAt(reqMap, "request_id")); err != nil || isErr {
			return inv
		}
	}
	if (state == "idle") != (active == 0 && !poisoned && (reqMap == nil || reqMap["phase"] == "released")) {
		return inv
	}
	return nil
}

func ValidateCapacityStop(experiment map[string]any, requests []map[string]any, stopReason string) error {
	if experiment["capacity_stop"] != "first_failed_request" {
		return nil
	}
	for i, r := range requests {
		if r["execution_state"] == "failed" {
			if stopReason == "plan_finished" || slices.ContainsFunc(requests[i+1:], func(a map[string]any) bool { return a["request_id"] != nil }) {
				return NewEvidenceError("capacity_stop_protocol_violated")
			}
			return nil
		}
	}
	if stopReason == "capacity_scan_failed_request" {
		return NewEvidenceError("capacity_stop_without_failed_request")
	}
	return nil
}

func ServiceDrain(events []map[string]any, sealed, truncated bool, observation map[string]any) map[string]any {
	if !sealed || truncated || observation["mode"] == "native" {
		return nil
	}
	var latest any
	var proof map[string]any
	for _, ev := range events {
		kind, data := strAt(ev, "event_type"), mapAt(ev, "data")
		if kind == "request_started" {
			latest, proof = ev["request_id"], nil
		} else if kind == "idle_observed" {
			proof = nil
			if ev["request_id"] == latest && data["state"] == "idle" {
				ok := data["source"] == "/slots:is_processing" && observation == nil
				if !ok && observation["mode"] == "lab" && data["source"] == "/lab/v1/lifecycle" {
					if snap := mapAt(data, "lab_snapshot"); snap != nil {
						req := mapAt(snap, "request")
						ok = isLabIdleMap(mapAt(snap, "lifecycle")) && ((req != nil && req["phase"] == "released") || (req == nil && latest == nil))
					}
				}
				if ok {
					proof = map[string]any{"event_seq": ev["seq"], "request_id": latest, "source": data["source"], "completion_scope": "engine_idle"}
				}
			}
		}
	}
	return proof
}

type requestProtocolState struct {
	finish                                      any
	finishAt                                    *int64
	ended, hasContentEvents, hasReasoningEvents bool
	timestamps                                  []int64
	capture, usage, labUsage, httpResponse      map[string]any
	arrivals, engineTiming                      []map[string]any
	content, reasoning                          strings.Builder
}

func ReduceEvents(events []map[string]any, opts ReduceOptions) (*ReducedLedger, error) {
	selected, _ := stringSliceField(opts.Selection, "case_ids")
	starts, terminals, scores := map[string]map[string]any{}, map[string]map[string]any{}, map[string]map[string]any{}
	formal, protoMap := map[int]string{}, map[string]*requestProtocolState{}
	var formalOrder []string
	var active, clock, stopped string
	var prevTime int64
	hasClock := false
	for idx, ev := range events {
		evType := strAt(ev, "event_type")
		if opts.Projection && !ProjectionEvents[evType] {
			continue
		}
		if err := validateEventDocumentWithTrustedIDs(ev, false); err != nil {
			return nil, err
		}
		if seq, _ := asInt64(ev["seq"]); seq != int64(idx+1) {
			return nil, NewEvidenceError("invalid_event_sequence")
		}
		if opts.Run != nil && (ev["run_id"] != opts.Run["run_id"] || ev["experiment_id"] != opts.Run["experiment_id"] || ev["trial_id"] != opts.Run["trial_id"]) {
			return nil, NewEvidenceError("event_trial_identity_mismatch")
		}
		evClock := strAt(ev, "clock_id")
		mono, _ := asNonNegInt(ev["monotonic_ns"])
		if !hasClock {
			clock, hasClock = evClock, true
		}
		if evClock != clock || mono < prevTime {
			return nil, NewEvidenceError("invalid_event_clock")
		}
		prevTime = mono
		if stopped != "" {
			return nil, NewEvidenceError("event_after_run_stopped")
		}
		key, hasKey, phase, data := strAt(ev, "request_id"), ev["request_id"] != nil, strAt(ev, "phase"), mapAt(ev, "data")
		switch evType {
		case "request_started":
			if starts[key] != nil || active != "" {
				return nil, NewEvidenceError("duplicate_or_overlapping_request")
			}
			if phase != "probe" && phase != "warmup" && phase != "formal" {
				return nil, NewEvidenceError("invalid_request_phase")
			}
			if phase == "formal" {
				if opts.Run["kind"] == "check" {
					return nil, NewEvidenceError("check_cannot_execute_formal_cases")
				}
				offset, caseID := len(formal), strAt(data, "case_id")
				planIdx, _ := asNonNegInt(data["plan_index"])
				if opts.Selection != nil {
					maxReqs := len(selected)
					if mr, ok := asPosInt(opts.Duration["max_requests"]); opts.Duration != nil && ok {
						maxReqs = int(mr)
					}
					if len(selected) == 0 || offset >= maxReqs || int(planIdx) != offset || caseID != selected[offset%len(selected)] {
						return nil, NewEvidenceError("formal_plan_identity_mismatch")
					}
				} else if int(planIdx) != offset {
					return nil, NewEvidenceError("formal_plan_identity_mismatch")
				}
				formal[offset], formalOrder = key, append(formalOrder, caseID)
			} else if data["case_id"] != nil || data["plan_index"] != nil {
				return nil, NewEvidenceError("nonformal_case_identity")
			}
			starts[key], active, protoMap[key] = ev, key, &requestProtocolState{}
		case "request_finished":
			startEv := starts[key]
			if !hasKey || key != active || startEv == nil || terminals[key] != nil {
				return nil, NewEvidenceError("invalid_request_terminal")
			}
			tSend, _ := asNonNegInt(data["t_send_ns"])
			startMono, _ := asNonNegInt(startEv["monotonic_ns"])
			if phase != startEv["phase"] || tSend < startMono {
				return nil, NewEvidenceError("terminal_binding_mismatch")
			}
			if !opts.Projection {
				if err := verifyTerminalAgainstProtocol(data, protoMap[key]); err != nil {
					return nil, err
				}
			}
			terminals[key], active = data, ""
		case "score":
			term := terminals[key]
			if active != "" || term == nil || scores[key] != nil || starts[key]["phase"] != "formal" || phase != "scoring" || term["execution_state"] != "completed" {
				return nil, NewEvidenceError("invalid_score_sequence")
			}
			cid := strAt(mapAt(starts[key], "data"), "case_id")
			if (opts.Cases != nil && (opts.Cases[cid] == nil || data["category"] != opts.Cases[cid]["category"])) ||
				(opts.Selection != nil && data["scorer_sha256"] != opts.Selection["scorer_sha256"]) {
				return nil, NewEvidenceError("score_identity_mismatch")
			}
			scores[key] = data
		case "duration_started", "duration_closed":
			if opts.Duration == nil || hasKey || phase != "formal" {
				return nil, NewEvidenceError("unexpected_duration_event")
			}
			if active != "" && (evType == "duration_started" || data["reason"] == "duration_elapsed") {
				return nil, NewEvidenceError("duration_boundary_with_active_request")
			}
		case "run_stopped":
			if hasKey || phase != "finalizing" {
				return nil, NewEvidenceError("invalid_run_stop")
			}
			if stopped = strAt(data, "reason"); stopped == "plan_finished" && active != "" {
				return nil, NewEvidenceError("success_with_inflight_request")
			}
		case "idle_observed", "native_observed":
			if hasKey && starts[key] == nil {
				return nil, NewEvidenceError("idle_observation_unknown_request")
			}
		default:
			startEv := starts[key]
			if !hasKey || key != active || startEv == nil || phase != startEv["phase"] {
				return nil, NewEvidenceError("response_outside_active_request")
			}
			if err := applyActiveResponseEvent(evType, mono, startEv, data, protoMap[key]); err != nil {
				return nil, err
			}
		}
	}
	return &ReducedLedger{buildReducedRows(opts, selected, formal, formalOrder, terminals, scores, protoMap, clock, hasClock), clock, stopped}, nil
}

func applyActiveResponseEvent(kind string, mono int64, startEv, data map[string]any, p *requestProtocolState) error {
	if p.ended {
		return NewEvidenceError("response_after_protocol_end")
	}
	p.timestamps = append(p.timestamps, mono)
	switch kind {
	case "arrival_capture":
		if p.capture != nil || len(p.timestamps) != 1 {
			return NewEvidenceError("invalid_arrival_capture_sequence")
		}
		if data["streaming"] != mapAt(mapAt(startEv, "data"), "body")["stream"] {
			return NewEvidenceError("arrival_stream_mode_mismatch")
		}
		p.capture = data
	case "http_response":
		if p.capture == nil || p.httpResponse != nil || len(p.timestamps) != 2 {
			return NewEvidenceError("invalid_http_response_sequence")
		}
		p.httpResponse = data
	default:
		if code, _ := asInt64(p.httpResponse["status_code"]); p.httpResponse != nil && code != 200 {
			return NewEvidenceError("response_payload_after_http_error")
		}
		switch kind {
		case "block_arrived":
			if idx, _ := asPosInt(data["index"]); p.capture == nil || p.finish != nil || int(idx) != len(p.arrivals)+1 {
				return NewEvidenceError("invalid_arrival_sequence")
			}
			row := deepCopyMap(data)
			row["monotonic_ns"] = mono
			p.arrivals = append(p.arrivals, row)
		case "engine_timings":
			if p.capture == nil {
				return NewEvidenceError("engine_timings_without_capture")
			}
			row := deepCopyMap(data)
			row["monotonic_ns"] = mono
			p.engineTiming = append(p.engineTiming, row)
		case "usage":
			p.usage = data
		case "lab_usage":
			if p.labUsage != nil {
				return NewEvidenceError("duplicate_lab_usage")
			}
			p.labUsage = data
		case "content":
			p.hasContentEvents = true
			p.content.WriteString(data["text"].(string))
		case "reasoning":
			p.hasReasoningEvents = true
			p.reasoning.WriteString(data["text"].(string))
		case "finish":
			if p.finish != nil {
				return NewEvidenceError("duplicate_finish")
			}
			t := mono
			p.finish, p.finishAt = data["raw_finish_reason"], &t
		case "protocol_end":
			if p.finish != "stop" && p.finish != "length" {
				return NewEvidenceError("protocol_end_without_finish")
			}
			p.ended = true
		}
	}
	return nil
}

func verifyTerminalAgainstProtocol(data map[string]any, p *requestProtocolState) error {
	if (p.hasContentEvents && data["content"] != p.content.String()) || (p.hasReasoningEvents && data["reasoning"] != p.reasoning.String()) {
		return NewEvidenceError("terminal_text_differs_from_events")
	}
	tSend, _ := asNonNegInt(data["t_send_ns"])
	tTerm, _ := asNonNegInt(data["t_terminal_ns"])
	if data["protocol_complete"] != p.ended || !ValuesEqual(data["raw_finish_reason"], p.finish) ||
		slices.ContainsFunc(p.timestamps, func(ts int64) bool { return ts < tSend || ts > tTerm }) {
		return NewEvidenceError("terminal_protocol_differs_from_events")
	}
	if p.httpResponse != nil {
		status, _ := asInt64(p.httpResponse["status_code"])
		if (status != 200 && (data["execution_state"] != "failed" || data["error_category"] != "http_error")) || (status == 200 && data["error_category"] == "http_error") {
			return NewEvidenceError("http_response_terminal_mismatch")
		}
	}
	if p.capture != nil {
		if len(p.arrivals) > 0 {
			var answer any
			for _, a := range p.arrivals {
				if a["channel"] == "content" {
					answer = a["monotonic_ns"]
					break
				}
			}
			if !ValuesEqual(p.arrivals[0]["monotonic_ns"], data["t_first_content_ns"]) || !ValuesEqual(answer, data["t_first_answer_ns"]) {
				return NewEvidenceError("arrival_first_timestamp_mismatch")
			}
		} else if cnt, ok := asNonNegInt(mapAt(data, "block_intervals")["count"]); ok && cnt > 0 && data["t_first_content_ns"] == nil {
			return NewEvidenceError("arrival_first_timestamp_mismatch")
		}
	}
	for _, r := range p.engineTiming {
		if rMono, _ := asNonNegInt(r["monotonic_ns"]); r["final"] == true && (p.finishAt == nil || rMono < *p.finishAt) {
			return NewEvidenceError("engine_timings_final_before_finish")
		}
	}
	var expTok, expSrc, expScope any
	if p.usage != nil && p.usage["completion_tokens"] != nil {
		expTok, expSrc, expScope = p.usage["completion_tokens"], p.usage["source"], p.usage["scope"]
	}
	if !ValuesEqual(data["completion_tokens"], expTok) || !ValuesEqual(data["token_source"], expSrc) || !ValuesEqual(data["token_scope"], expScope) {
		return NewEvidenceError("terminal_usage_differs_from_events")
	}
	return nil
}

func buildReducedRows(opts ReduceOptions, selected []string, formal map[int]string, formalOrder []string, terminals, scores map[string]map[string]any, protoMap map[string]*requestProtocolState, clock string, hasClock bool) []map[string]any {
	seq := selected
	if opts.Selection == nil {
		seq = formalOrder
	} else if opts.Duration != nil {
		seq = make([]string, len(formal))
		for i := range seq {
			seq[i] = selected[i%len(selected)]
		}
	}
	var clockVal any
	if hasClock {
		clockVal = clock
	}
	rows := make([]map[string]any, 0, len(seq))
	for offset, cid := range seq {
		cat := strAt(opts.Cases[cid], "category")
		key, hasReq := formal[offset]
		row := map[string]any{
			"case_id": cid, "category": cat, "plan_index": offset, "request_id": nilIfEmpty(key), "clock_id": clockVal,
			"execution_state": "not_executed", "quality_state": "not_scored", "error_category": "not_started",
			"content": "", "reasoning": "", "score": nil,
		}
		if hasReq {
			p := protoMap[key]
			if !opts.Projection {
				arrivals, timings := p.arrivals, p.engineTiming
				if arrivals == nil {
					arrivals = []map[string]any{}
				}
				if timings == nil {
					timings = []map[string]any{}
				}
				row["http_response"], row["arrival_capture"], row["block_arrivals"], row["engine_timings"], row["usage_detail"] =
					p.httpResponse, p.capture, arrivals, timings, p.labUsage
			}
			if term := terminals[key]; term == nil {
				row["execution_state"], row["error_category"] = "invalid", "tool_interrupted"
				row["content"], row["reasoning"] = p.content.String(), p.reasoning.String()
			} else {
				for k, v := range term {
					row[k] = v
				}
				sc := scores[key]
				row["score"] = sc
				switch {
				case cat == "performance" || cat == "svg":
					row["quality_state"] = "not_applicable"
				case sc != nil:
					row["quality_state"] = sc["quality_state"]
				case row["execution_state"] == "failed":
					row["quality_state"] = "fail"
				case row["execution_state"] == "completed":
					row["quality_state"] = "unscorable"
				default:
					row["quality_state"] = "not_scored"
				}
			}
		}
		rows = append(rows, row)
	}
	return rows
}
