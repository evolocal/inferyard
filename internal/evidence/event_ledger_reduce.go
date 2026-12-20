package evidence

import "strings"

type requestProtocolState struct {
	finish             any
	finishAt           *int64
	ended              bool
	timestamps         []int64
	capture            map[string]any
	arrivals           []map[string]any
	engineTiming       []map[string]any
	usage              map[string]any
	labUsage           map[string]any
	httpResponse       map[string]any
	content            strings.Builder
	reasoning          strings.Builder
	hasContentEvents   bool
	hasReasoningEvents bool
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
		startData, _ := asMap(startEv["data"])
		startBody, _ := asMap(startData["body"])
		if data["streaming"] != startBody["stream"] {
			return NewEvidenceError("arrival_stream_mode_mismatch")
		}
		p.capture = data
	case "http_response":
		if p.capture == nil || p.httpResponse != nil || len(p.timestamps) != 2 {
			return NewEvidenceError("invalid_http_response_sequence")
		}
		p.httpResponse = data
	default:
		if p.httpResponse != nil {
			if code, _ := asInt64(p.httpResponse["status_code"]); code != 200 {
				return NewEvidenceError("response_payload_after_http_error")
			}
		}
		switch kind {
		case "block_arrived":
			idx, _ := asPosInt(data["index"])
			if p.capture == nil || p.finish != nil || int(idx) != len(p.arrivals)+1 {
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
			// Adapters intentionally emit cumulative usage updates across chunks and stream close
			// (prism_stream.go:172, lab_generate.go:82,312), so the latest usage event wins.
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
			p.finish = data["raw_finish_reason"]
			t := mono
			p.finishAt = &t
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
	if (p.hasContentEvents && data["content"] != p.content.String()) ||
		(p.hasReasoningEvents && data["reasoning"] != p.reasoning.String()) {
		return NewEvidenceError("terminal_text_differs_from_events")
	}
	tSend, _ := asNonNegInt(data["t_send_ns"])
	tTerm, _ := asNonNegInt(data["t_terminal_ns"])
	if data["protocol_complete"] != p.ended || !ValuesEqual(data["raw_finish_reason"], p.finish) {
		return NewEvidenceError("terminal_protocol_differs_from_events")
	}
	for _, ts := range p.timestamps {
		if ts < tSend || ts > tTerm {
			return NewEvidenceError("terminal_protocol_differs_from_events")
		}
	}
	if p.httpResponse != nil {
		status, _ := asInt64(p.httpResponse["status_code"])
		if (status != 200 && (data["execution_state"] != "failed" || data["error_category"] != "http_error")) ||
			(status == 200 && data["error_category"] == "http_error") {
			return NewEvidenceError("http_response_terminal_mismatch")
		}
	}
	if p.capture != nil {
		if len(p.arrivals) > 0 {
			first := p.arrivals[0]["monotonic_ns"]
			var answer any
			for _, a := range p.arrivals {
				if a["channel"] == "content" {
					answer = a["monotonic_ns"]
					break
				}
			}
			if !ValuesEqual(first, data["t_first_content_ns"]) || !ValuesEqual(answer, data["t_first_answer_ns"]) {
				return NewEvidenceError("arrival_first_timestamp_mismatch")
			}
		} else if bi, hasBI := asMap(data["block_intervals"]); hasBI {
			if cnt, ok := asNonNegInt(bi["count"]); ok && cnt > 0 && data["t_first_content_ns"] == nil {
				return NewEvidenceError("arrival_first_timestamp_mismatch")
			}
		}
	}
	for _, r := range p.engineTiming {
		if r["final"] == true {
			rMono, _ := asNonNegInt(r["monotonic_ns"])
			if p.finishAt == nil || rMono < *p.finishAt {
				return NewEvidenceError("engine_timings_final_before_finish")
			}
		}
	}
	var expTokens, expSource, expScope any
	if p.usage != nil && p.usage["completion_tokens"] != nil {
		expTokens = p.usage["completion_tokens"]
		expSource = p.usage["source"]
		expScope = p.usage["scope"]
	}
	if !ValuesEqual(data["completion_tokens"], expTokens) ||
		!ValuesEqual(data["token_source"], expSource) ||
		!ValuesEqual(data["token_scope"], expScope) {
		return NewEvidenceError("terminal_usage_differs_from_events")
	}
	return nil
}

func buildReducedRows(
	opts ReduceOptions, selected []string, formal map[int]string, formalCaseOrder []string,
	terminals, scores map[string]map[string]any, protoMap map[string]*requestProtocolState,
	clock string, hasClock bool,
) []map[string]any {
	var sequence []string
	if opts.Selection == nil {
		sequence = formalCaseOrder
	} else if opts.Duration != nil {
		sequence = make([]string, len(formal))
		for i := range sequence {
			sequence[i] = selected[i%len(selected)]
		}
	} else {
		sequence = selected
	}
	rows := make([]map[string]any, 0, len(sequence))
	var clockVal any
	if hasClock {
		clockVal = clock
	}
	for offset, cid := range sequence {
		var cat string
		if opts.Cases != nil {
			if c, ok := opts.Cases[cid]; ok {
				cat, _ = c["category"].(string)
			}
		}
		key, hasReq := formal[offset]
		var reqIDVal any
		if hasReq {
			reqIDVal = key
		}
		row := map[string]any{
			"case_id":         cid,
			"category":        cat,
			"plan_index":      offset,
			"request_id":      reqIDVal,
			"clock_id":        clockVal,
			"execution_state": "not_executed",
			"quality_state":   "not_scored",
			"error_category":  "not_started",
			"content":         "",
			"reasoning":       "",
			"score":           nil,
		}
		if hasReq {
			p := protoMap[key]
			if !opts.Projection {
				arrivals := p.arrivals
				if arrivals == nil {
					arrivals = []map[string]any{}
				}
				timings := p.engineTiming
				if timings == nil {
					timings = []map[string]any{}
				}
				row["http_response"] = p.httpResponse
				row["arrival_capture"] = p.capture
				row["block_arrivals"] = arrivals
				row["engine_timings"] = timings
				row["usage_detail"] = p.labUsage
			}
			term, hasTerm := terminals[key]
			if !hasTerm {
				row["execution_state"] = "invalid"
				row["error_category"] = "tool_interrupted"
				row["content"] = p.content.String()
				row["reasoning"] = p.reasoning.String()
			} else {
				for k, v := range term {
					row[k] = v
				}
				sc, hasScore := scores[key]
				if hasScore {
					row["score"] = sc
				} else {
					row["score"] = nil
				}
				switch {
				case cat == "performance" || cat == "svg":
					row["quality_state"] = "not_applicable"
				case hasScore:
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
