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
	if err := r.markRequestDirty(key); err != nil {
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
		episodeSendNS    int64
		lastFinalContent string
		lastFinishReason = "stop"
		stopReason       = "max_turns"
		turnsRun         int
	)
	emitter := newOSOpsEpisodeEmitter(r.Store, phase, key, stream, func() {
		r.boundary("request_start", key, phase)
	})

	for turn := 1; turn <= maxTurns; turn++ {
		turnBody := initBody
		var turnBeforeSend adapters.BeforeSendFunc
		if turn == 1 {
			turnBeforeSend = beforeSend
		} else {
			if err := ctx.Err(); err != nil {
				r.handleOSOpsCancelled(phase, key, startedNS, episodeSendNS, emitter, r.Adapter.LastState(), turn)
				return nil, err
			}
			idleWait := 10.0
			if v, ok := toFloat64(asMap(r.Config["execution"])["idle_wait_seconds"]); ok && v > 0 {
				idleWait = v
			}
			// Wait for engine queue readiness between episode turns without emitting mid-request
			// native_observed/idle_observed events while active == key.
			idle, idleErr := ObserveService(ctx, r.Adapter, idleWait, nil, phase, key)
			if idleErr != nil {
				if ctx.Err() != nil {
					r.handleOSOpsCancelled(phase, key, startedNS, episodeSendNS, emitter, r.Adapter.LastState(), turn)
					return nil, ctx.Err()
				}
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
		term, gErr := r.awaitGenerationWithCancel(ctx, turnBody, emitter.turnEmit(turn), turnBeforeSend, func(dispatchNS int64) {
			sendNS := episodeSendNS
			if sendNS == 0 {
				sendNS = dispatchNS
			}
			r.handleOSOpsCancelled(phase, key, startedNS, sendNS, emitter, prevState, turn)
		})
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
		}
		var turnState *adapters.ResponseState
		if cur := r.Adapter.LastState(); cur != nil && cur != prevState {
			turnState = cur
		}
		emitter.commitTurn(term, turnState)

		if asString(term["execution_state"]) != "completed" {
			return r.finalizeOSOpsFailed(ctx, phase, key, caseDoc, startedNS, episodeSendNS, emitter, turn,
				asString(term["execution_state"]), asString(term["content"]), term["raw_finish_reason"], term["error_category"], index)
		}

		contentText := asString(term["content"])
		lastFinalContent = contentText
		rawFR := asString(term["raw_finish_reason"])
		calls := adapters.ParseToolCallMaps(term["tool_calls"])
		if rawFR == "length" {
			// Truncated turn (may contain unclosed tool_calls JSON): close cleanly and score
			// current state instead of echoing malformed JSON back to the engine.
			stopReason = "length"
			lastFinishReason = "length"
			break
		}
		if len(calls) == 0 {
			if rawFR == "tool_calls" {
				return r.finalizeOSOpsFailed(ctx, phase, key, caseDoc, startedNS, episodeSendNS, emitter, turn,
					"failed", contentText, rawFR, "empty_tool_calls", index)
			}
			if rawFR != "stop" {
				errCat := "unexpected_finish_reason"
				if rawFR == "" {
					errCat = "missing_or_unexpected_finish_reason"
				}
				return r.finalizeOSOpsFailed(ctx, phase, key, caseDoc, startedNS, episodeSendNS, emitter, turn,
					"failed", contentText, rawFR, errCat, index)
			}
			stopReason = "completed"
			lastFinishReason = rawFR
			break
		}

		historyCalls := sanitizeHistoryToolCalls(calls)
		messages = append(messages, map[string]any{
			"role":       "assistant",
			"content":    contentText,
			"tool_calls": adapters.ToolCallsToOpenAIMaps(historyCalls),
		})
		for i, call := range calls {
			res := executeParsedOSOpsCall(sess, call)
			resBytes, _ := json.Marshal(res)
			messages = append(messages, map[string]any{
				"role":         "tool",
				"tool_call_id": historyCalls[i].ID,
				"name":         call.Name,
				"content":      string(resBytes),
			})
		}
	}

	if episodeSendNS == 0 && startedNS != nil {
		episodeSendNS = *startedNS
	}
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
	closeTS, protoComplete, err := emitter.emitCompletedClose(r.clockNS(), episodeSendNS, lastFinishReason)
	if err != nil {
		emitter.blockIntervals.Reset()
		return nil, err
	}
	compTokens, hasUsage, usageSource, usageScope := emitter.effectiveUsage()
	finalTerm := buildEpisodeTerminal(
		nil, episodeSendNS, emitter.firstContentNS, emitter.firstAnswerNS,
		closeTS, compTokens, hasUsage, usageSource, usageScope,
		emitter.reasoning.String(), snapJSON,
		"completed", lastFinishReason, nil, protoComplete, emitter.blockIntervalsSummary(),
	)
	return r.finalizeTerminal(ctx, phase, key, caseDoc, finalTerm, emitter.blockIntervals, index, nil)
}

func (r *TrialRequests) finalizeOSOpsFailed(
	ctx context.Context,
	phase, key string,
	caseDoc map[string]any,
	startedNS *int64,
	episodeSendNS int64,
	emitter *osOpsEpisodeEmitter,
	turn int,
	execState, content string,
	rawFinish, errCat any,
	planIdx *int,
) (map[string]any, error) {
	if episodeSendNS == 0 && startedNS != nil {
		episodeSendNS = *startedNS
	}
	if turn > 1 && emitter.emittedHTTP && emitter.httpStatusCode == 200 &&
		(asString(errCat) == "http_error" || emitter.turnHTTPStatus != 0) {
		errCat = "turn_http_error"
	}
	failTS, failContent, emitUsage, fErr := emitter.emitFailedClose(r.clockNS(), episodeSendNS, content, rawFinish)
	if fErr != nil {
		emitter.blockIntervals.Reset()
		return nil, fErr
	}
	if (emitter.emittedHTTP && emitter.httpStatusCode != 200) || emitter.turnHTTPStatus != 0 {
		rawFinish = nil
	}
	compTokens, _, usageSource, usageScope := emitter.effectiveUsage()
	failedTerm := buildEpisodeTerminal(
		nil, episodeSendNS, emitter.firstContentNS, emitter.firstAnswerNS,
		failTS, compTokens, emitUsage, usageSource, usageScope,
		emitter.reasoning.String(), failContent,
		execState, rawFinish, errCat, false, emitter.blockIntervalsSummary(),
	)
	return r.finalizeTerminal(ctx, phase, key, caseDoc, failedTerm, emitter.blockIntervals, planIdx, nil)
}

func (r *TrialRequests) handleOSOpsCancelled(
	phase, key string,
	startedNS *int64,
	episodeSendNS int64,
	emitter *osOpsEpisodeEmitter,
	prevState *adapters.ResponseState,
	turn int,
) {
	curState := r.Adapter.LastState()
	if curState == prevState {
		curState = nil
	}
	if curState != nil && !adapterSelfCancels(r.Adapter) {
		if ca, ok := r.Adapter.(cancellableAdapter); ok {
			_, _ = ca.Cancel(context.Background(), curState.RequestID)
		}
	}
	if curState != nil {
		if emitter.firstContentNS == nil && curState.TFirstContentNS != nil {
			emitter.firstContentNS = *curState.TFirstContentNS
		}
		if emitter.firstAnswerNS == nil && curState.TFirstAnswerNS != nil {
			emitter.firstAnswerNS = *curState.TFirstAnswerNS
		}
		if curState.BlockIntervals != nil {
			if emitter.blockIntervals != nil {
				emitter.blockIntervals.AppendTurn(curState.BlockIntervals)
			}
			curState.BlockIntervals.Reset()
		}
	}
	if startedNS != nil {
		sendNS := episodeSendNS
		if sendNS == 0 {
			sendNS = *startedNS
		}
		cancelTS := emitter.clampTS(r.clockNS(), sendNS)
		errCat := r.CancellationReason()
		if turn == 1 && curState == nil {
			errCat += "_before_send"
		}
		term := buildEpisodeTerminal(
			nil, sendNS, emitter.firstContentNS, emitter.firstAnswerNS,
			cancelTS, 0, false, nil, nil,
			emitter.reasoning.String(), "",
			"cancelled", nil, errCat, false, emitter.blockIntervalsSummary(),
		)
		eventTS := cancelTS
		if v, ok := strictInt64(term["t_terminal_ns"]); ok {
			eventTS = v
		}
		emitter.blockIntervals.Reset()
		_ = appendJournalEvent(r.Store, "request_finished", phase, key, term, &eventTS)
		r.boundary("request_end", key, phase)
	} else {
		emitter.blockIntervals.Reset()
	}
	residualKey := ""
	if startedNS != nil {
		residualKey = key
	}
	if r.Sampler != nil {
		r.Sampler.SetPhase("residual", residualKey)
	}
	if IsNative(r.Adapter) && startedNS != nil && curState == nil && !adapterNativeUncertain(r.Adapter) {
		// Cancellation occurred cleanly between completed turns; avoid emitting a
		// non-uncertain native_observed event after request_finished(cancelled).
		if idle, err := ObserveService(context.Background(), r.Adapter, 5.0, nil, "residual", residualKey); err == nil && idle {
			r.lastRequestIdleClean = true
			if !r.TrialScopedDirty {
				_ = r.Lock.MarkClean()
			}
		}
		return
	}
	if idle, err := r.Idle(context.Background(), "residual", residualKey); err == nil && idle {
		if curState == nil && !adapterNativeUncertain(r.Adapter) {
			r.lastRequestIdleClean = true
			if !r.TrialScopedDirty {
				_ = r.Lock.MarkClean()
			}
		} else {
			if _, cErr := observeRequestClean(r.Lock, r.Adapter, r.Store, r.Store.RunID(), residualKey, nil, r.TrialScopedDirty); cErr == nil {
				r.lastRequestIdleClean = true
			}
		}
	}
}

func sanitizeHistoryToolCalls(calls []adapters.ToolCall) []adapters.ToolCall {
	out := make([]adapters.ToolCall, len(calls))
	for i, c := range calls {
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d", i+1)
		}
		trimmed := strings.TrimSpace(c.Arguments)
		if trimmed == "" {
			c.Arguments = "{}"
		} else {
			var obj map[string]any
			if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
				wrapped, _ := json.Marshal(map[string]string{"_invalid_json": c.Arguments})
				c.Arguments = string(wrapped)
			}
		}
		out[i] = c
	}
	return out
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
	blockIntervals map[string]any,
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
	out := map[string]any{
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
	if blockIntervals != nil {
		out["block_intervals"] = blockIntervals
	}
	return out
}
