package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"inferyard/internal/adapters"
	"inferyard/internal/evidence"
	"inferyard/internal/osenv"
)

func (r *TrialRequests) prepareCustomBody(phase string, body map[string]any) (string, map[string]any, error) {
	r.Ordinal++
	key := fmt.Sprintf("%s-%s-%d", r.Store.RunID(), phase, r.Ordinal)
	if r.CacheProtocol != "" {
		body["cache_prompt"] = evidence.CacheRequestValue(r.Config, phase, r.Ordinal)
		body["n_cache_reuse"] = int64(0)
	}
	if prep, ok := r.Adapter.(prepareRequestAdapter); ok {
		var err error
		body, err = prep.PrepareRequest(body)
		if err != nil {
			return "", nil, err
		}
	}
	if err := r.Store.PrepareRequest(map[string]any{
		"request_id": key, "phase": phase, "ordinal": int64(r.Ordinal), "body": body,
	}); err != nil {
		return "", nil, err
	}
	ep := asMap(r.Config["endpoint"])
	epPID, _ := strictInt64(ep["server_pid"])
	epTicks, _ := strictInt64(ep["process_start_ticks"])
	if _, err := r.Lock.MarkDirty(r.Store.RunID(), asString(ep["url"]), epPID, epTicks, key, r.Kind); err != nil {
		return "", nil, err
	}
	if r.Sampler != nil {
		r.Sampler.SetPhase(phase, key)
		r.boundary("before_request", key, phase)
	}
	return key, body, nil
}

// runOSOpsEpisode executes one formal simulated-OS case as a multi-turn OpenAI tool-calling loop
// while preserving InferYard's single-request journal, lock, and offline rescore invariants.
func (r *TrialRequests) runOSOpsEpisode(
	ctx context.Context,
	phase string,
	caseDoc map[string]any,
	index *int,
	stream bool,
	admissionDeadlineNS *int64,
) (map[string]any, error) {
	admit, err := r.checkPreconditions(ctx, phase, admissionDeadlineNS)
	if err != nil || !admit {
		return nil, err
	}
	sess, maxTurns, err := osenv.SessionFromBundleCase(caseDoc)
	if err != nil {
		return nil, err
	}
	tools := osenv.ToolDefinitions()
	messages := []any{
		map[string]any{
			"role":    "system",
			"content": osenv.BuildSystemPrompt(sess.OS, sess.AvailableCommands),
		},
		map[string]any{
			"role":    "user",
			"content": asString(caseDoc["prompt"]),
		},
	}

	initBody := adapters.BuildToolRequestBody(r.Adapter, r.Config, messages, tools, stream)
	key, initBody, err := r.prepareCustomBody(phase, initBody)
	if err != nil {
		return nil, err
	}

	var (
		startedNS *int64
		declined  bool
		startErr  error
	)
	startRequest := func(sendNS int64) bool {
		if admissionDeadlineNS != nil && sendNS >= *admissionDeadlineNS {
			declined = true
			return false
		}
		msgs := initBody["messages"]
		if r.Redactor != nil && len(r.Redactor.Secrets()) > 0 {
			msgs = r.Redactor.Clean(msgs)
		}
		msgSHA, hErr := evidence.MessagesSHA256(msgs)
		if hErr != nil {
			startErr = hErr
			return false
		}
		var planIdxVal any
		if index != nil {
			planIdxVal = int64(*index)
		}
		evData := map[string]any{
			"case_id": caseDoc["case_id"], "plan_index": planIdxVal, "attempt": int64(1),
			"body": map[string]any{
				"model": initBody["model"], "messages_sha256": msgSHA,
				"stream": stream, "generation": r.Config["generation"],
			},
		}
		if eErr := appendJournalEvent(r.Store, "request_started", phase, key, evData, &sendNS); eErr != nil {
			startErr = eErr
			return false
		}
		ts := sendNS
		startedNS = &ts
		if phase == "formal" {
			r.FormalStarted = true
			r.NextFormal++
		}
		return true
	}

	var beforeSend adapters.BeforeSendFunc
	if admissionDeadlineNS == nil {
		if !startRequest(r.clockNS()) {
			if startErr != nil {
				return nil, startErr
			}
			return nil, evidence.NewEvidenceError("request_terminal_missing")
		}
	} else {
		beforeSend = startRequest
	}

	var (
		episodeSendNS       int64
		episodeFirstContent any
		episodeFirstAnswer  any
		totalCompTokens     int64
		hasCompTokens       bool
		tokenSource         any
		tokenScope          any
		reasoningParts      []string
		lastFinalContent    string
		lastFinishReason    = "stop"
		stopReason          = "max_turns"
		turnsRun            int
		emittedArrival      bool
	)

	makeTurnEmit := func(turn int) adapters.EmitFunc {
		return func(kind string, data map[string]any, ts int64) error {
			// Emit arrival_capture once; defer finish/protocol_end until the entire episode closes.
			if kind == "finish" || kind == "protocol_end" {
				return nil
			}
			if kind == "arrival_capture" {
				if emittedArrival {
					return nil
				}
				emittedArrival = true
			}
			if eErr := appendJournalEvent(r.Store, kind, phase, key, data, &ts); eErr != nil {
				return eErr
			}
			if kind == "arrival_capture" && turn == 1 {
				r.boundary("request_start", key, phase)
			}
			return nil
		}
	}

	for turn := 1; turn <= maxTurns; turn++ {
		turnBody := initBody
		var turnBeforeSend adapters.BeforeSendFunc
		if turn == 1 {
			turnBeforeSend = beforeSend
		} else {
			if err := ctx.Err(); err != nil {
				r.handleCancelled(phase, key, startedNS, episodeSendNS, admissionDeadlineNS != nil, nil)
				return nil, err
			}
			idle, idleErr := r.Idle(ctx, phase, key)
			if idleErr != nil {
				return nil, idleErr
			}
			if !idle {
				return nil, &evidence.PreflightError{Code: "service_not_idle"}
			}
			turnBody = adapters.BuildToolRequestBody(r.Adapter, r.Config, messages, tools, stream)
			if prep, ok := r.Adapter.(prepareRequestAdapter); ok {
				var pErr error
				turnBody, pErr = prep.PrepareRequest(turnBody)
				if pErr != nil {
					return nil, pErr
				}
			}
		}

		prevState := r.Adapter.LastState()
		term, gErr := r.awaitGeneration(
			ctx, phase, key, turnBody, makeTurnEmit(turn), turnBeforeSend,
			&startedNS, admissionDeadlineNS != nil && turn == 1, prevState,
		)
		if startErr != nil {
			return nil, startErr
		}
		if gErr != nil {
			return nil, gErr
		}
		if term == nil {
			return r.finalizeDeclined(ctx, declined, startedNS, prevState)
		}

		turnsRun = turn
		if turn == 1 {
			if v, ok := strictInt64(term["t_send_ns"]); ok {
				episodeSendNS = v
			}
			episodeFirstContent = term["t_first_content_ns"]
			episodeFirstAnswer = term["t_first_answer_ns"]
		}
		if ct, ok := strictInt64(term["completion_tokens"]); ok {
			totalCompTokens += ct
			hasCompTokens = true
			tokenSource = term["token_source"]
			tokenScope = term["token_scope"]
		}
		if rs := asString(term["reasoning"]); rs != "" {
			reasoningParts = append(reasoningParts, rs)
		}

		if asString(term["execution_state"]) != "completed" {
			failedTerm := buildEpisodeTerminal(
				term, episodeSendNS, episodeFirstContent, episodeFirstAnswer,
				r.clockNS(), totalCompTokens, hasCompTokens, tokenSource, tokenScope,
				strings.Join(reasoningParts, "\n"), asString(term["content"]),
				asString(term["execution_state"]), term["raw_finish_reason"], term["error_category"], false,
			)
			return r.finalizeTerminal(ctx, phase, key, caseDoc, failedTerm)
		}

		contentText := asString(term["content"])
		lastFinalContent = contentText
		calls := adapters.ParseToolCallMaps(term["tool_calls"])
		assistantMsg := map[string]any{"role": "assistant", "content": contentText}
		if len(calls) > 0 {
			assistantMsg["tool_calls"] = adapters.ToolCallsToOpenAIMaps(calls)
		}
		messages = append(messages, assistantMsg)

		if len(calls) == 0 {
			stopReason = "completed"
			if fr := asString(term["raw_finish_reason"]); fr == "stop" || fr == "length" {
				lastFinishReason = fr
			}
			break
		}

		for _, call := range calls {
			res := executeParsedOSOpsCall(sess, call)
			resBytes, _ := json.Marshal(res)
			messages = append(messages, map[string]any{
				"role":         "tool",
				"tool_call_id": call.ID,
				"name":         call.Name,
				"content":      string(resBytes),
			})
		}
	}

	now := r.clockNS()
	if episodeSendNS == 0 && startedNS != nil {
		episodeSendNS = *startedNS
	}
	if now < episodeSendNS {
		now = episodeSendNS
	}
	_ = appendJournalEvent(r.Store, "finish", phase, key, map[string]any{"raw_finish_reason": lastFinishReason}, &now)
	_ = appendJournalEvent(r.Store, "protocol_end", phase, key, map[string]any{}, &now)

	snapJSON, err := osenv.MarshalEpisodeSnapshot(osenv.EpisodeSnapshot{
		Kind:         osenv.EpisodeSnapshotKind,
		StopReason:   stopReason,
		Turns:        turnsRun,
		MaxTurns:     maxTurns,
		FinalMessage: lastFinalContent,
		Session:      sess,
	})
	if err != nil {
		return nil, err
	}
	finalTerm := buildEpisodeTerminal(
		nil, episodeSendNS, episodeFirstContent, episodeFirstAnswer,
		now, totalCompTokens, hasCompTokens, tokenSource, tokenScope,
		strings.Join(reasoningParts, "\n"), snapJSON,
		"completed", lastFinishReason, nil, true,
	)
	return r.finalizeTerminal(ctx, phase, key, caseDoc, finalTerm)
}

func executeParsedOSOpsCall(sess *osenv.SessionFile, call adapters.ToolCall) osenv.ToolResult {
	args := map[string]any{}
	trimmed := strings.TrimSpace(call.Arguments)
	if trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
			return osenv.ToolResult{
				OK:       false,
				ExitCode: 2,
				Error:    fmt.Sprintf("invalid JSON arguments for tool %s: %v", call.Name, err),
				Stderr:   fmt.Sprintf("invalid JSON arguments: %v", err),
			}
		}
	}
	return osenv.ExecuteTool(sess, call.Name, args)
}

func buildEpisodeTerminal(
	fallback map[string]any,
	sendNS int64,
	firstContent, firstAnswer any,
	termNS int64,
	compTokens int64,
	hasCompTokens bool,
	tokenSource, tokenScope any,
	reasoning, content, execState string,
	rawFinish, errCat any,
	protoComplete bool,
) map[string]any {
	var compOut any
	if hasCompTokens {
		compOut = compTokens
	}
	if firstContent == nil && fallback != nil {
		firstContent = fallback["t_first_content_ns"]
	}
	if firstAnswer == nil && fallback != nil {
		firstAnswer = fallback["t_first_answer_ns"]
	}
	if fc, ok := strictInt64(firstContent); ok && fc > termNS {
		termNS = fc
	}
	if fa, ok := strictInt64(firstAnswer); ok && fa > termNS {
		termNS = fa
	}
	if sendNS > termNS {
		termNS = sendNS
	}
	frStr, _ := rawFinish.(string)
	return map[string]any{
		"execution_state":    execState,
		"raw_finish_reason":  rawFinish,
		"budget_exhausted":   frStr == "length",
		"error_category":     errCat,
		"protocol_complete":  protoComplete,
		"t_send_ns":          sendNS,
		"t_first_content_ns": firstContent,
		"t_first_answer_ns":  firstAnswer,
		"t_terminal_ns":      termNS,
		"content":            content,
		"reasoning":          reasoning,
		"completion_tokens":  compOut,
		"token_source":       tokenSource,
		"token_scope":        tokenScope,
	}
}
