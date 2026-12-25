package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"inferyard/internal/adapters"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/osenv"
)

var (
	labUsageFieldKeys = [4]string{"prompt_tokens", "completion_tokens", "cached_tokens", "reasoning_tokens"}
	timingIntKeys     = [3]string{"cache_n", "prompt_n", "predicted_n"}
	timingFloatKeys   = [2]string{"prompt_ms", "predicted_ms"}
)

func (r *trialRequests) runOSOpsEpisode(ctx context.Context, phase string, caseDoc M, index *int, stream bool, admissionDeadlineNS *int64) (M, error) {
	sess, maxTurns, err := osenv.SessionFromBundleCase(caseDoc)
	if err != nil {
		return nil, err
	}
	tools := osenv.ToolDefinitions()
	messages := []any{M{"role": "system", "content": osenv.BuildSystemPrompt(sess.OS, sess.AvailableCommands)}, M{"role": "user", "content": asString(caseDoc["prompt"])}}
	pr, admit, err := r.startPreparedRequest(ctx, phase, adapters.BuildToolRequestBody(r.Adapter, r.Config, messages, tools, stream), caseDoc, index, stream, false, admissionDeadlineNS)
	if err != nil || !admit {
		return nil, err
	}
	var episodeSendNS int64
	var lastFinalContent string
	lastFinishReason, stopReason, turnsRun := "stop", "max_turns", 0
	em := newOSOpsEpisodeEmitter(r.Store, phase, pr.key, stream, func() { r.boundary("request_start", pr.key, phase) })

	for turn := 1; turn <= maxTurns; turn++ {
		turnBody, turnBeforeSend := pr.body, adapters.BeforeSendFunc(nil)
		if turn == 1 {
			turnBeforeSend = pr.beforeSend
		} else {
			idleWait := 10.0
			if v, ok := asFloat64(asMap(r.Config["execution"])["idle_wait_seconds"]); ok && v > 0 {
				idleWait = v
			}
			idle, idleErr := false, ctx.Err()
			if idleErr == nil {
				idle, idleErr = observeService(ctx, r.Adapter, idleWait, nil, phase, pr.key)
			}
			if idleErr != nil {
				if ctx.Err() != nil {
					r.handleOSOpsCancelled(phase, pr.key, pr.startedNS, episodeSendNS, em, r.Adapter.LastState(), turn)
					return nil, ctx.Err()
				}
				return nil, idleErr
			}
			if !idle {
				return nil, preflightErr("service_not_idle")
			}
			if turnBody, err = r.Adapter.PrepareRequest(adapters.BuildToolRequestBody(r.Adapter, r.Config, messages, tools, stream)); err != nil {
				return nil, err
			}
		}
		prevState := r.Adapter.LastState()
		term, gErr := r.awaitGenerationWithCancel(ctx, turnBody, em.turnEmit(turn), turnBeforeSend, func(dispatchNS int64) {
			r.handleOSOpsCancelled(phase, pr.key, pr.startedNS, pick(episodeSendNS != 0, episodeSendNS, dispatchNS), em, prevState, turn)
		})
		if err = cmp.Or(pr.startErr, gErr); err != nil {
			return nil, err
		}
		if term == nil {
			return r.finalizeDeclined(ctx, pr.declined, pr.startedNS, prevState)
		}
		turnsRun = turn
		if turn == 1 {
			if v, ok := strictInt64(term["t_send_ns"]); ok {
				episodeSendNS = v
			}
		}
		em.commitTurn(term, pick(r.Adapter.LastState() != prevState, r.Adapter.LastState(), (*adapters.ResponseState)(nil)))
		if asString(term["execution_state"]) != "completed" {
			return r.finalizeOSOpsFailed(ctx, phase, pr.key, caseDoc, pr.startedNS, episodeSendNS, em, turn,
				asString(term["execution_state"]), asString(term["content"]), term["raw_finish_reason"], term["error_category"], index)
		}
		contentText, rawFR := asString(term["content"]), asString(term["raw_finish_reason"])
		lastFinalContent = contentText
		calls := adapters.ParseToolCallMaps(term["tool_calls"])
		if rawFR == "length" {
			stopReason, lastFinishReason = "length", "length"
			break
		}
		if len(calls) == 0 {
			if rawFR != "stop" {
				errCat := pick(rawFR == "tool_calls", "empty_tool_calls", pick(rawFR == "", "missing_or_unexpected_finish_reason", "unexpected_finish_reason"))
				return r.finalizeOSOpsFailed(ctx, phase, pr.key, caseDoc, pr.startedNS, episodeSendNS, em, turn, "failed", contentText, rawFR, errCat, index)
			}
			stopReason, lastFinishReason = "completed", rawFR
			break
		}
		historyCalls, toolMsgs := make([]adapters.ToolCall, len(calls)), make([]any, len(calls))
		for i, c := range calls {
			c.ID = cmp.Or(c.ID, fmt.Sprintf("call_%d", i+1))
			args, res := M{}, osenv.ToolResult{}
			if trimmed := strings.TrimSpace(c.Arguments); trimmed == "" {
				c.Arguments, res = "{}", osenv.ExecuteTool(sess, c.Name, args)
			} else if jErr := json.Unmarshal([]byte(trimmed), &args); jErr != nil {
				if b, mErr := json.Marshal(map[string]string{"_invalid_json": c.Arguments}); mErr != nil {
					logRuntimeWarn("runtime_osops_marshal_failed", r.Redactor, mErr, "run_id", r.runID(), "request_id", pr.key, "tool", c.Name)
				} else {
					c.Arguments = string(b)
				}
				res = osenv.ToolResult{OK: false, ExitCode: 2, Error: fmt.Sprintf("invalid JSON arguments for tool %s: %v", c.Name, jErr), Stderr: fmt.Sprintf("invalid JSON arguments: %v", jErr)}
			} else {
				res = osenv.ExecuteTool(sess, c.Name, args)
			}
			resBytes, mErr := json.Marshal(res)
			if mErr != nil {
				logRuntimeWarn("runtime_osops_marshal_failed", r.Redactor, mErr, "run_id", r.runID(), "request_id", pr.key, "tool", c.Name)
			}
			historyCalls[i], toolMsgs[i] = c, M{"role": "tool", "tool_call_id": c.ID, "name": c.Name, "content": string(resBytes)}
		}
		messages = append(append(messages, M{"role": "assistant", "content": contentText, "tool_calls": adapters.ToolCallsToOpenAIMaps(historyCalls)}), toolMsgs...)
	}
	if episodeSendNS == 0 && pr.startedNS != nil {
		episodeSendNS = *pr.startedNS
	}
	snapJSON, err := osenv.MarshalEpisodeSnapshot(osenv.EpisodeSnapshot{Kind: osenv.EpisodeSnapshotKind, StopReason: stopReason, Turns: turnsRun, MaxTurns: maxTurns, FinalMessage: lastFinalContent, Session: sess})
	if err != nil {
		return nil, err
	}
	closeTS, protoComplete, err := em.emitCompletedClose(r.clockNS(), episodeSendNS, lastFinishReason)
	if err != nil {
		em.blockIntervals.Reset()
		return nil, err
	}
	_, hasUsage, _, _ := em.effectiveUsage()
	return r.finalizeTerminal(ctx, phase, pr.key, caseDoc, em.terminal(episodeSendNS, closeTS, hasUsage, snapJSON, "completed", lastFinishReason, nil, protoComplete), em.blockIntervals, index, nil)
}

func (r *trialRequests) finalizeOSOpsFailed(ctx context.Context, phase, key string, caseDoc M, startedNS *int64, episodeSendNS int64, em *osOpsEpisodeEmitter, turn int, execState, content string, rawFinish, errCat any, planIdx *int) (M, error) {
	if episodeSendNS == 0 && startedNS != nil {
		episodeSendNS = *startedNS
	}
	if turn > 1 && em.emittedHTTP && em.httpStatusCode == 200 && (asString(errCat) == "http_error" || em.turn.httpStatus != 0) {
		errCat = "turn_http_error"
	}
	ts, failContent, emitUsage := em.clampTS(r.clockNS(), episodeSendNS), content, false
	if em.emittedHTTP && em.httpStatusCode != 200 {
		failContent = ""
	} else if fErr := em.emitUsageAndFinish(ts, asString(rawFinish), false); fErr != nil {
		em.blockIntervals.Reset()
		return nil, fErr
	} else {
		em.noteTS(ts)
		_, emitUsage, _, _ = em.effectiveUsage()
	}
	if (em.emittedHTTP && em.httpStatusCode != 200) || em.turn.httpStatus != 0 {
		rawFinish = nil
	}
	return r.finalizeTerminal(ctx, phase, key, caseDoc, em.terminal(episodeSendNS, ts, emitUsage, failContent, execState, rawFinish, errCat, false), em.blockIntervals, planIdx, nil)
}

func (r *trialRequests) handleOSOpsCancelled(phase, key string, startedNS *int64, episodeSendNS int64, em *osOpsEpisodeEmitter, prevState *adapters.ResponseState, turn int) {
	curState := pick(r.Adapter.LastState() != prevState, r.Adapter.LastState(), (*adapters.ResponseState)(nil))
	if curState != nil {
		if em.firstContentNS == nil && curState.TFirstContentNS != nil {
			em.firstContentNS = *curState.TFirstContentNS
		}
		if em.firstAnswerNS == nil && curState.TFirstAnswerNS != nil {
			em.firstAnswerNS = *curState.TFirstAnswerNS
		}
		if curState.BlockIntervals != nil {
			if em.blockIntervals != nil {
				em.blockIntervals.AppendTurn(curState.BlockIntervals)
			}
			curState.BlockIntervals.Reset()
		}
	}
	if startedNS != nil {
		sendNS := pick(episodeSendNS != 0, episodeSendNS, *startedNS)
		term := em.terminal(sendNS, em.clampTS(r.clockNS(), sendNS), false, "", "cancelled", nil, r.CancellationReason()+pick(turn == 1 && curState == nil, "_before_send", ""), false)
		eventTS, _ := strictInt64(term["t_terminal_ns"])
		em.blockIntervals.Reset()
		if jErr := appendJournalEvent(r.Store, "request_finished", phase, key, term, &eventTS); jErr != nil {
			logRuntimeWarn("runtime_cancel_journal_write_failed", r.Redactor, jErr, "run_id", r.runID(), "request_id", key, "phase", phase)
		}
		r.boundary("request_end", key, phase)
	} else {
		em.blockIntervals.Reset()
	}
	r.finishCancelResidual(key, startedNS != nil, curState, true)
}

type osOpsTurnObs struct {
	hasUsage, hasPrompt                  bool
	promptTokens, compTokens, httpStatus int64
	labUsage, timings                    M
}

type osOpsEpisodeEmitter struct {
	store                                                   *evidence.TrialJournal
	phase, key, timingsDef                                  string
	onFirstArrival                                          func()
	emittedArrival, emittedHTTP                             bool
	hasUsage, usageMissing, hasPrompt, promptMissing        bool
	labStarted, labMissing                                  bool
	hasTimings, timingsMissing, timingsInvalid, timingsSpec bool
	timingsHasPredPS, timingsHasPromptPS                    bool
	httpStatusCode, lastTS, totalPrompt, totalComp          int64
	timingsDecodeSteps                                      int64
	timingsInts                                             [3]int64
	timingsFloats                                           [2]float64
	timingsTurns                                            int
	blockIntervals                                          *evidence.BlockIntervalCollector
	firstContentNS, firstAnswerNS, usageSource, usageScope  any
	reasoning                                               strings.Builder
	turn                                                    osOpsTurnObs
	labTotals                                               [4]int64
	labFieldMissing                                         [4]bool
	labFieldReason                                          [4]string
	timingsRawInvalid                                       M
}

func newOSOpsEpisodeEmitter(store *evidence.TrialJournal, phase, key string, streaming bool, onFirstArrival func()) *osOpsEpisodeEmitter {
	e := &osOpsEpisodeEmitter{store: store, phase: phase, key: key, onFirstArrival: onFirstArrival}
	if streaming {
		e.blockIntervals = evidence.NewBlockIntervalCollector()
	}
	return e
}

func (e *osOpsEpisodeEmitter) noteTS(ts int64) { e.lastTS = max(e.lastTS, ts) }

func (e *osOpsEpisodeEmitter) clampTS(now, sendNS int64) int64 {
	return max(now, max(sendNS, e.lastTS))
}

func (e *osOpsEpisodeEmitter) terminal(sendNS, termNS int64, includeUsage bool, content, execState string, rawFinish, errCat any, protoComplete bool) M {
	var compOut, src, scope any
	if includeUsage {
		compOut, _, src, scope = e.effectiveUsage()
	}
	for _, v := range []any{e.firstContentNS, e.firstAnswerNS} {
		if n, ok := strictInt64(v); ok {
			termNS = max(termNS, n)
		}
	}
	out := M{
		"execution_state": execState, "raw_finish_reason": rawFinish, "budget_exhausted": asString(rawFinish) == "length",
		"error_category": errCat, "protocol_complete": protoComplete, "t_send_ns": sendNS,
		"t_first_content_ns": e.firstContentNS, "t_first_answer_ns": e.firstAnswerNS, "t_terminal_ns": max(termNS, sendNS),
		"content": content, "reasoning": e.reasoning.String(), "completion_tokens": compOut, "token_source": src, "token_scope": scope,
	}
	if e.blockIntervals != nil {
		out["block_intervals"] = e.blockIntervals.RequestSummary()
	}
	return out
}

func (e *osOpsEpisodeEmitter) turnEmit(turn int) adapters.EmitFunc {
	e.turn = osOpsTurnObs{}
	return func(kind string, data M, ts int64) error {
		switch kind {
		case "finish", "protocol_end", "content", "block_arrived", "native_wire", "lab_wire":
		case "arrival_capture":
			if !e.emittedArrival {
				e.emittedArrival = true
				e.noteTS(ts)
				if err := appendJournalEvent(e.store, kind, e.phase, e.key, data, &ts); err != nil {
					return err
				}
				if turn == 1 && e.onFirstArrival != nil {
					e.onFirstArrival()
				}
			}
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
			e.store.EmitLiveDelta("reasoning", e.phase, e.key, M{"text": txt}, ts)
		case "usage":
			e.observeUsage(data)
		case "lab_usage":
			if data != nil {
				e.turn.labUsage = compactCopyMap(data)
			}
		case "engine_timings":
			if data != nil && asBool(data["final"]) {
				e.turn.timings = compactCopyMap(data)
			}
		default:
			e.noteTS(ts)
			return appendJournalEvent(e.store, kind, e.phase, e.key, data, &ts)
		}
		return nil
	}
}

func (e *osOpsEpisodeEmitter) observeUsage(data M) {
	if data == nil {
		return
	}
	if ct, ok := strictInt64(data["completion_tokens"]); ok {
		e.turn.compTokens, e.turn.hasUsage = ct, true
	}
	e.turn.promptTokens, e.turn.hasPrompt = strictInt64(data["prompt_tokens"])
	e.usageSource, e.usageScope = pick(data["source"] != nil, data["source"], e.usageSource), pick(data["scope"] != nil, data["scope"], e.usageScope)
}

func (e *osOpsEpisodeEmitter) commitTurn(term M, turnState *adapters.ResponseState) {
	if term != nil {
		e.firstContentNS = pick(e.firstContentNS == nil && term["t_first_content_ns"] != nil, term["t_first_content_ns"], e.firstContentNS)
		e.firstAnswerNS = pick(e.firstAnswerNS == nil && term["t_first_answer_ns"] != nil, term["t_first_answer_ns"], e.firstAnswerNS)
		if ts, ok := strictInt64(term["t_terminal_ns"]); ok {
			e.noteTS(ts)
		}
		if !e.turn.hasUsage {
			if ct, ok := strictInt64(term["completion_tokens"]); ok {
				e.observeUsage(M{"completion_tokens": ct, "source": term["token_source"], "scope": term["token_scope"]})
			}
		}
	}
	if turnState != nil && turnState.BlockIntervals != nil {
		if e.blockIntervals != nil {
			e.blockIntervals.AppendTurn(turnState.BlockIntervals)
		}
		turnState.BlockIntervals.Reset()
	}
	if e.turn.hasUsage {
		e.totalComp, e.hasUsage = e.totalComp+e.turn.compTokens, true
		if e.turn.hasPrompt {
			e.totalPrompt, e.hasPrompt = e.totalPrompt+e.turn.promptTokens, true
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
			if v, ok := strictInt64(e.turn.labUsage[k]); ok && e.turn.labUsage[k] != nil {
				e.labTotals[i] += v
			} else {
				e.labFieldMissing[i] = true
				if e.turn.labUsage[k] == nil {
					e.labFieldReason[i] = cmp.Or(e.labFieldReason[i], asString(reasons[k]))
				}
			}
		}
	} else {
		e.labMissing = true
	}
	if d := e.turn.timings; d == nil {
		e.timingsMissing = true
	} else if e.hasTimings = true; d["missing_reason"] != nil {
		e.timingsInvalid, e.timingsRawInvalid = true, d
	} else {
		e.timingsTurns++
		e.timingsDef, e.timingsSpec = cmp.Or(e.timingsDef, asString(d["definition"])), e.timingsSpec || asBool(d["speculative"])
		for i, k := range timingIntKeys {
			if v, ok := strictInt64(d[k]); ok {
				e.timingsInts[i] += v
				if i == 2 {
					e.timingsDecodeSteps += max(v-1, 0)
				}
			}
		}
		for i, k := range timingFloatKeys {
			if f, ok := asFloat64(d[k]); ok {
				e.timingsFloats[i] += f
			}
		}
		_, pps := d["predicted_per_second"]
		_, prps := d["prompt_per_second"]
		e.timingsHasPredPS, e.timingsHasPromptPS = e.timingsHasPredPS || pps, e.timingsHasPromptPS || prps
	}
	e.turn = osOpsTurnObs{httpStatus: e.turn.httpStatus}
}

func (e *osOpsEpisodeEmitter) effectiveUsage() (int64, bool, any, any) {
	if !e.hasUsage || e.usageMissing {
		return 0, false, nil, nil
	}
	return e.totalComp, true, pick[any](asString(e.usageSource) != "", e.usageSource, "response_usage"), e.usageScope
}

func (e *osOpsEpisodeEmitter) emitUsageAndFinish(ts int64, rawFinish string, alwaysFinish bool) error {
	var g errGate
	if comp, ok, src, scope := e.effectiveUsage(); ok {
		g.ev(e.store, "usage", e.phase, e.key, M{"completion_tokens": comp, "prompt_tokens": pick[any](e.hasPrompt && !e.promptMissing, e.totalPrompt, nil), "source": src, "scope": scope}, &ts)
	}
	if e.labStarted && !e.labMissing {
		out, reasons := make(M, 5), make(M, 4)
		for i, k := range labUsageFieldKeys {
			if e.labFieldMissing[i] {
				out[k], reasons[k] = nil, cmp.Or(e.labFieldReason[i], "not_reported")
			} else {
				out[k], reasons[k] = e.labTotals[i], nil
			}
		}
		out["usage_missing_reasons"] = reasons
		g.ev(e.store, "lab_usage", e.phase, e.key, out, &ts)
	}
	if alwaysFinish || rawFinish != "" {
		g.ev(e.store, "finish", e.phase, e.key, M{"raw_finish_reason": rawFinish}, &ts)
	}
	return g.err
}

func (e *osOpsEpisodeEmitter) emitCompletedClose(now, sendNS int64, rawFinish string) (int64, bool, error) {
	ts, protoComplete := e.clampTS(now, sendNS), rawFinish == "stop" || rawFinish == "length"
	var g errGate
	g.do(func() error { return e.emitUsageAndFinish(ts, rawFinish, true) })
	if e.hasTimings && e.emittedArrival && !e.timingsMissing {
		rec := e.timingsRawInvalid
		if !e.timingsInvalid || rec == nil {
			def := cmp.Or(e.timingsDef, timing.ServerDefinition)
			rec = M{
				"definition": def, "final": true, "speculative": e.timingsSpec, "missing_reason": nil,
				"cache_n": e.timingsInts[0], "prompt_n": e.timingsInts[1], "predicted_n": e.timingsInts[2],
				"prompt_ms": e.timingsFloats[0], "predicted_ms": e.timingsFloats[1],
			}
			if e.timingsTurns > 1 && def != timing.StrataDefinition && def != timing.OMLXDefinition && def != timing.SplashDefinition {
				rec["decode_steps"] = e.timingsDecodeSteps
			}
			rate := func(n int64, ms float64) any { return pick[any](ms > 0, float64(n)/(ms/1000.0), nil) }
			if e.timingsHasPredPS || def == timing.StrataDefinition || def == timing.OMLXDefinition || def == timing.SplashDefinition {
				rec["predicted_per_second"] = rate(e.timingsInts[2], e.timingsFloats[1])
			}
			if e.timingsHasPromptPS || def == timing.OMLXDefinition || def == timing.SplashDefinition {
				rec["prompt_per_second"] = rate(e.timingsInts[1], e.timingsFloats[0])
			}
		}
		g.ev(e.store, "engine_timings", e.phase, e.key, rec, &ts)
	}
	if protoComplete {
		g.ev(e.store, "protocol_end", e.phase, e.key, M{}, &ts)
	}
	if g.err != nil {
		return ts, false, g.err
	}
	e.noteTS(ts)
	return ts, protoComplete, nil
}
