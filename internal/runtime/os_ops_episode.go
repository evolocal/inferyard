package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"inferyard/internal/adapters"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/osenv"
)

var labUsageFieldKeys = [4]string{"prompt_tokens", "completion_tokens", "cached_tokens", "reasoning_tokens"}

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
		map[string]any{"role": "system", "content": osenv.BuildSystemPrompt(sess.OS, sess.AvailableCommands)},
		map[string]any{"role": "user", "content": asString(caseDoc["prompt"])},
	}
	key, initBody, err := r.prepareRequest(phase, adapters.BuildToolRequestBody(r.Adapter, r.Config, messages, tools, stream), false)
	if err != nil {
		return nil, err
	}
	var startedNS *int64
	var declined bool
	var startErr error
	beforeSend, err := r.makeStartRequest(phase, key, initBody, caseDoc, index, stream, admissionDeadlineNS, &startedNS, &declined, &startErr)
	if err != nil {
		return nil, err
	}

	var episodeSendNS int64
	var lastFinalContent string
	lastFinishReason, stopReason, turnsRun := "stop", "max_turns", 0
	emitter := newOSOpsEpisodeEmitter(r.Store, phase, key, stream, func() { r.boundary("request_start", key, phase) })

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
			if v, ok := asFloat64(asMap(r.Config["execution"])["idle_wait_seconds"]); ok && v > 0 {
				idleWait = v
			}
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
			if turnBody, err = r.Adapter.PrepareRequest(adapters.BuildToolRequestBody(r.Adapter, r.Config, messages, tools, stream)); err != nil {
				return nil, err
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
			stopReason, lastFinishReason = "length", "length"
			break
		}
		if len(calls) == 0 {
			if rawFR == "tool_calls" {
				return r.finalizeOSOpsFailed(ctx, phase, key, caseDoc, startedNS, episodeSendNS, emitter, turn, "failed", contentText, rawFR, "empty_tool_calls", index)
			}
			if rawFR != "stop" {
				errCat := "unexpected_finish_reason"
				if rawFR == "" {
					errCat = "missing_or_unexpected_finish_reason"
				}
				return r.finalizeOSOpsFailed(ctx, phase, key, caseDoc, startedNS, episodeSendNS, emitter, turn, "failed", contentText, rawFR, errCat, index)
			}
			stopReason, lastFinishReason = "completed", rawFR
			break
		}
		historyCalls := sanitizeHistoryToolCalls(calls)
		messages = append(messages, map[string]any{
			"role": "assistant", "content": contentText, "tool_calls": adapters.ToolCallsToOpenAIMaps(historyCalls),
		})
		for i, call := range calls {
			resBytes, _ := json.Marshal(executeParsedOSOpsCall(sess, call))
			messages = append(messages, map[string]any{
				"role": "tool", "tool_call_id": historyCalls[i].ID, "name": call.Name, "content": string(resBytes),
			})
		}
	}

	if episodeSendNS == 0 && startedNS != nil {
		episodeSendNS = *startedNS
	}
	snapJSON, err := osenv.MarshalEpisodeSnapshot(osenv.EpisodeSnapshot{
		Kind: osenv.EpisodeSnapshotKind, StopReason: stopReason, Turns: turnsRun,
		MaxTurns: maxTurns, FinalMessage: lastFinalContent, Session: sess,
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
		episodeSendNS, emitter.firstContentNS, emitter.firstAnswerNS, closeTS,
		compTokens, hasUsage, usageSource, usageScope, emitter.reasoning.String(), snapJSON,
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
		(asString(errCat) == "http_error" || emitter.turn.httpStatus != 0) {
		errCat = "turn_http_error"
	}
	failTS, failContent, emitUsage, fErr := emitter.emitFailedClose(r.clockNS(), episodeSendNS, content, rawFinish)
	if fErr != nil {
		emitter.blockIntervals.Reset()
		return nil, fErr
	}
	if (emitter.emittedHTTP && emitter.httpStatusCode != 200) || emitter.turn.httpStatus != 0 {
		rawFinish = nil
	}
	compTokens, _, usageSource, usageScope := emitter.effectiveUsage()
	failedTerm := buildEpisodeTerminal(
		episodeSendNS, emitter.firstContentNS, emitter.firstAnswerNS, failTS,
		compTokens, emitUsage, usageSource, usageScope, emitter.reasoning.String(), failContent,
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
			sendNS, emitter.firstContentNS, emitter.firstAnswerNS, cancelTS,
			0, false, nil, nil, emitter.reasoning.String(), "",
			"cancelled", nil, errCat, false, emitter.blockIntervalsSummary(),
		)
		eventTS, _ := strictInt64(term["t_terminal_ns"])
		emitter.blockIntervals.Reset()
		_ = appendJournalEvent(r.Store, "request_finished", phase, key, term, &eventTS)
		r.boundary("request_end", key, phase)
	} else {
		emitter.blockIntervals.Reset()
	}
	r.finishCancelResidual(key, startedNS != nil, curState, true)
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
	if trimmed := strings.TrimSpace(call.Arguments); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
			return osenv.ToolResult{
				OK: false, ExitCode: 2,
				Error:  fmt.Sprintf("invalid JSON arguments for tool %s: %v", call.Name, err),
				Stderr: fmt.Sprintf("invalid JSON arguments: %v", err),
			}
		}
	}
	return osenv.ExecuteTool(sess, call.Name, args)
}

func buildEpisodeTerminal(
	sendNS int64,
	firstContent, firstAnswer any,
	termNS, compTokens int64,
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
	if fc, ok := strictInt64(firstContent); ok && fc > termNS {
		termNS = fc
	}
	if fa, ok := strictInt64(firstAnswer); ok && fa > termNS {
		termNS = fa
	}
	if sendNS > termNS {
		termNS = sendNS
	}
	out := map[string]any{
		"execution_state": execState, "raw_finish_reason": rawFinish,
		"budget_exhausted": asString(rawFinish) == "length", "error_category": errCat,
		"protocol_complete": protoComplete, "t_send_ns": sendNS,
		"t_first_content_ns": firstContent, "t_first_answer_ns": firstAnswer,
		"t_terminal_ns": termNS, "content": content, "reasoning": reasoning,
		"completion_tokens": compOut, "token_source": tokenSource, "token_scope": tokenScope,
	}
	if blockIntervals != nil {
		out["block_intervals"] = blockIntervals
	}
	return out
}

// per-turn staging cleared before each turn in osOpsEpisodeEmitter.
type osOpsTurnObs struct {
	hasUsage, hasPrompt      bool
	promptTokens, compTokens int64
	httpStatus               int64
	labUsage                 map[string]any
	timings                  map[string]any
}

type osOpsEpisodeEmitter struct {
	store          *evidence.TrialJournal
	phase, key     string
	onFirstArrival func()

	emittedArrival, emittedHTTP     bool
	httpStatusCode, lastTS          int64
	blockIntervals                  *evidence.BlockIntervalCollector
	firstContentNS, firstAnswerNS   any
	reasoning                       strings.Builder
	turn                            osOpsTurnObs

	hasUsage, usageMissing, hasPrompt, promptMissing bool
	totalPrompt, totalComp                           int64
	usageSource, usageScope                          any

	labStarted, labMissing bool
	labTotals              [4]int64
	labFieldMissing        [4]bool
	labFieldReason         [4]string

	hasTimings, timingsMissing, timingsInvalid, timingsSpec bool
	timingsTurns                                            int
	timingsDecodeSteps, timingsCacheN, timingsPromptN       int64
	timingsPredN                                            int64
	timingsPromptMS, timingsPredMS                          float64
	timingsDef                                              string
	timingsRawInvalid                                       map[string]any
	timingsHasPredPS, timingsHasPromptPS                    bool
}

func newOSOpsEpisodeEmitter(store *evidence.TrialJournal, phase, key string, streaming bool, onFirstArrival func()) *osOpsEpisodeEmitter {
	e := &osOpsEpisodeEmitter{store: store, phase: phase, key: key, onFirstArrival: onFirstArrival}
	if streaming {
		e.blockIntervals = evidence.NewBlockIntervalCollector()
	}
	return e
}

func (e *osOpsEpisodeEmitter) blockIntervalsSummary() map[string]any {
	if e.blockIntervals == nil {
		return nil
	}
	return e.blockIntervals.RequestSummary()
}

func (e *osOpsEpisodeEmitter) noteTS(ts int64) {
	if ts > e.lastTS {
		e.lastTS = ts
	}
}

func (e *osOpsEpisodeEmitter) turnEmit(turn int) adapters.EmitFunc {
	e.turn = osOpsTurnObs{}
	return func(kind string, data map[string]any, ts int64) error {
		switch kind {
		case "finish", "protocol_end", "content", "block_arrived", "native_wire", "lab_wire":
			return nil
		case "arrival_capture":
			if e.emittedArrival {
				return nil
			}
			e.emittedArrival = true
			e.noteTS(ts)
			if err := appendJournalEvent(e.store, kind, e.phase, e.key, data, &ts); err != nil {
				return err
			}
			if turn == 1 && e.onFirstArrival != nil {
				e.onFirstArrival()
			}
			return nil
		case "http_response":
			code, hasCode := strictInt64(data["status_code"])
			if e.emittedHTTP {
				if hasCode && code != 200 {
					e.turn.httpStatus = code
					e.noteTS(ts)
				}
				return nil
			}
			e.emittedHTTP = true
			if hasCode {
				e.httpStatusCode = code
			}
			e.noteTS(ts)
			return appendJournalEvent(e.store, kind, e.phase, e.key, data, &ts)
		case "reasoning":
			txt := asString(data["text"])
			e.reasoning.WriteString(txt)
			e.noteTS(ts)
			e.store.EmitLiveDelta("reasoning", e.phase, e.key, map[string]any{"text": txt}, ts)
			return nil
		case "usage":
			e.observeUsage(data)
			return nil
		case "lab_usage":
			if data != nil {
				e.turn.labUsage = compactCopyMap(data)
			}
			return nil
		case "engine_timings":
			if data != nil && asBool(data["final"]) {
				e.turn.timings = compactCopyMap(data)
			}
			return nil
		default:
			e.noteTS(ts)
			return appendJournalEvent(e.store, kind, e.phase, e.key, data, &ts)
		}
	}
}

func (e *osOpsEpisodeEmitter) observeUsage(data map[string]any) {
	if data == nil {
		return
	}
	if ct, ok := strictInt64(data["completion_tokens"]); ok {
		e.turn.compTokens, e.turn.hasUsage = ct, true
	}
	if pt, ok := strictInt64(data["prompt_tokens"]); ok {
		e.turn.promptTokens, e.turn.hasPrompt = pt, true
	} else {
		e.turn.promptTokens, e.turn.hasPrompt = 0, false
	}
	if data["source"] != nil {
		e.usageSource = data["source"]
	}
	if data["scope"] != nil {
		e.usageScope = data["scope"]
	}
}

func (e *osOpsEpisodeEmitter) commitTurn(term map[string]any, turnState *adapters.ResponseState) {
	if term != nil {
		if e.firstContentNS == nil && term["t_first_content_ns"] != nil {
			e.firstContentNS = term["t_first_content_ns"]
		}
		if e.firstAnswerNS == nil && term["t_first_answer_ns"] != nil {
			e.firstAnswerNS = term["t_first_answer_ns"]
		}
		if ts, ok := strictInt64(term["t_terminal_ns"]); ok {
			e.noteTS(ts)
		}
	}
	if turnState != nil && turnState.BlockIntervals != nil {
		if e.blockIntervals != nil {
			e.blockIntervals.AppendTurn(turnState.BlockIntervals)
		}
		turnState.BlockIntervals.Reset()
	}
	if !e.turn.hasUsage && term != nil {
		if ct, ok := strictInt64(term["completion_tokens"]); ok {
			e.observeUsage(map[string]any{"completion_tokens": ct, "source": term["token_source"], "scope": term["token_scope"]})
		}
	}
	if e.turn.hasUsage {
		e.totalComp += e.turn.compTokens
		e.hasUsage = true
		if e.turn.hasPrompt {
			e.totalPrompt += e.turn.promptTokens
			e.hasPrompt = true
		} else {
			e.promptMissing = true
		}
	} else {
		e.usageMissing = true
	}
	if e.turn.labUsage != nil {
		e.labStarted = true
		reasons := asMap(e.turn.labUsage["usage_missing_reasons"])
		for i, k := range labUsageFieldKeys {
			if raw := e.turn.labUsage[k]; raw == nil {
				e.labFieldMissing[i] = true
				if r := asString(reasons[k]); r != "" && e.labFieldReason[i] == "" {
					e.labFieldReason[i] = r
				}
			} else if v, ok := strictInt64(raw); ok {
				e.labTotals[i] += v
			} else {
				e.labFieldMissing[i] = true
			}
		}
	} else {
		e.labMissing = true
	}
	if d := e.turn.timings; d != nil {
		e.hasTimings = true
		if d["missing_reason"] != nil {
			e.timingsInvalid, e.timingsRawInvalid = true, d
		} else {
			e.timingsTurns++
			if e.timingsDef == "" {
				e.timingsDef = asString(d["definition"])
			}
			if asBool(d["speculative"]) {
				e.timingsSpec = true
			}
			if v, ok := strictInt64(d["cache_n"]); ok {
				e.timingsCacheN += v
			}
			if v, ok := strictInt64(d["prompt_n"]); ok {
				e.timingsPromptN += v
			}
			if v, ok := strictInt64(d["predicted_n"]); ok {
				e.timingsPredN += v
				if v > 1 {
					e.timingsDecodeSteps += v - 1
				}
			}
			if f, ok := asFloat64(d["prompt_ms"]); ok {
				e.timingsPromptMS += f
			}
			if f, ok := asFloat64(d["predicted_ms"]); ok {
				e.timingsPredMS += f
			}
			if _, ok := d["predicted_per_second"]; ok {
				e.timingsHasPredPS = true
			}
			if _, ok := d["prompt_per_second"]; ok {
				e.timingsHasPromptPS = true
			}
		}
	} else {
		e.timingsMissing = true
	}
	httpStatus := e.turn.httpStatus
	e.turn = osOpsTurnObs{httpStatus: httpStatus}
}

func (e *osOpsEpisodeEmitter) buildLabUsagePayload() map[string]any {
	if !e.labStarted || e.labMissing {
		return nil
	}
	out, reasons := make(map[string]any, 5), make(map[string]any, 4)
	for i, k := range labUsageFieldKeys {
		if e.labFieldMissing[i] {
			out[k] = nil
			if r := e.labFieldReason[i]; r != "" {
				reasons[k] = r
			} else {
				reasons[k] = "not_reported"
			}
		} else {
			out[k], reasons[k] = e.labTotals[i], nil
		}
	}
	out["usage_missing_reasons"] = reasons
	return out
}

func (e *osOpsEpisodeEmitter) buildAggregatedTimings() map[string]any {
	if !e.hasTimings || !e.emittedArrival || e.timingsMissing {
		return nil
	}
	if e.timingsInvalid && e.timingsRawInvalid != nil {
		return e.timingsRawInvalid
	}
	def := e.timingsDef
	if def == "" {
		def = timing.ServerDefinition
	}
	rec := map[string]any{
		"definition": def, "final": true, "speculative": e.timingsSpec, "missing_reason": nil,
		"cache_n": e.timingsCacheN, "prompt_n": e.timingsPromptN, "predicted_n": e.timingsPredN,
		"prompt_ms": e.timingsPromptMS, "predicted_ms": e.timingsPredMS,
	}
	if e.timingsTurns > 1 && def != timing.StrataDefinition && def != timing.OMLXDefinition {
		rec["decode_steps"] = e.timingsDecodeSteps
	}
	if e.timingsHasPredPS || def == timing.StrataDefinition || def == timing.OMLXDefinition {
		if e.timingsPredMS > 0 {
			rec["predicted_per_second"] = float64(e.timingsPredN) / (e.timingsPredMS / 1000.0)
		} else {
			rec["predicted_per_second"] = nil
		}
	}
	if e.timingsHasPromptPS || def == timing.OMLXDefinition {
		if e.timingsPromptMS > 0 {
			rec["prompt_per_second"] = float64(e.timingsPromptN) / (e.timingsPromptMS / 1000.0)
		} else {
			rec["prompt_per_second"] = nil
		}
	}
	return rec
}

func (e *osOpsEpisodeEmitter) effectiveUsage() (int64, bool, any, any) {
	if !e.hasUsage || e.usageMissing {
		return 0, false, nil, nil
	}
	src := e.usageSource
	if asString(src) == "" {
		src = "response_usage"
	}
	return e.totalComp, true, src, e.usageScope
}

func (e *osOpsEpisodeEmitter) buildUsagePayload() map[string]any {
	comp, ok, src, scope := e.effectiveUsage()
	if !ok {
		return nil
	}
	var pt any
	if e.hasPrompt && !e.promptMissing {
		pt = e.totalPrompt
	}
	return map[string]any{"completion_tokens": comp, "prompt_tokens": pt, "source": src, "scope": scope}
}

func (e *osOpsEpisodeEmitter) clampTS(now, sendNS int64) int64 {
	return max(now, max(sendNS, e.lastTS))
}

func (e *osOpsEpisodeEmitter) emitCompletedClose(now, sendNS int64, rawFinish string) (int64, bool, error) {
	ts := e.clampTS(now, sendNS)
	if u := e.buildUsagePayload(); u != nil {
		if err := appendJournalEvent(e.store, "usage", e.phase, e.key, u, &ts); err != nil {
			return ts, false, err
		}
	}
	if lu := e.buildLabUsagePayload(); lu != nil {
		if err := appendJournalEvent(e.store, "lab_usage", e.phase, e.key, lu, &ts); err != nil {
			return ts, false, err
		}
	}
	if err := appendJournalEvent(e.store, "finish", e.phase, e.key, map[string]any{"raw_finish_reason": rawFinish}, &ts); err != nil {
		return ts, false, err
	}
	if rec := e.buildAggregatedTimings(); rec != nil {
		if err := appendJournalEvent(e.store, "engine_timings", e.phase, e.key, rec, &ts); err != nil {
			return ts, false, err
		}
	}
	protoComplete := rawFinish == "stop" || rawFinish == "length"
	if protoComplete {
		if err := appendJournalEvent(e.store, "protocol_end", e.phase, e.key, map[string]any{}, &ts); err != nil {
			return ts, false, err
		}
	}
	e.noteTS(ts)
	return ts, protoComplete, nil
}

func (e *osOpsEpisodeEmitter) emitFailedClose(now, sendNS int64, content string, rawFinish any) (int64, string, bool, error) {
	ts := e.clampTS(now, sendNS)
	if e.emittedHTTP && e.httpStatusCode != 200 {
		return ts, "", false, nil
	}
	if u := e.buildUsagePayload(); u != nil {
		if err := appendJournalEvent(e.store, "usage", e.phase, e.key, u, &ts); err != nil {
			return ts, content, false, err
		}
	}
	if lu := e.buildLabUsagePayload(); lu != nil {
		if err := appendJournalEvent(e.store, "lab_usage", e.phase, e.key, lu, &ts); err != nil {
			return ts, content, false, err
		}
	}
	if fr := asString(rawFinish); fr != "" {
		if err := appendJournalEvent(e.store, "finish", e.phase, e.key, map[string]any{"raw_finish_reason": fr}, &ts); err != nil {
			return ts, content, false, err
		}
	}
	e.noteTS(ts)
	_, ok, _, _ := e.effectiveUsage()
	return ts, content, ok, nil
}
