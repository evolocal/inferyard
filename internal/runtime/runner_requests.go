package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

type trialRequests struct {
	Store                                                                     *evidence.TrialJournal
	Config, Bundle, DurationProtocol                                          M
	Adapter                                                                   adapters.Adapter
	Sampler                                                                   platforms.LiveSampler
	Lock                                                                      *hostlock.Lock
	Guard                                                                     requestGuardFunc
	Files                                                                     []config.FileIdentity
	Scoring                                                                   *scoring.Context
	Scorer                                                                    ScorerFunc
	BuiltinScorer, StrictOutput, TrialScopedDirty, Unscorable, FormalStarted  bool
	trialDirtyActive, lastRequestIdleClean                                    bool
	Selected                                                                  []string
	CacheProtocol, ScorerSHA256, Kind, idleConfirmedPhase, cancellationReason string
	Redactor                                                                  *redaction.Redactor
	WorkspaceDB                                                               *store.WorkspaceDB
	TelemetryBuffer                                                           *telemetryBuffer
	Ordinal, NextFormal, pooledBlockRequests                                  int
	cases                                                                     map[string]M
	clockNS                                                                   func() int64
	reasonMu, blockIntervalsMu                                                sync.Mutex
	pooledBlockIntervals                                                      *evidence.BlockIntervalCollector
}

func newTrialRequests(r *trialRequests) (*trialRequests, error) {
	if r.Adapter != nil {
		r.Adapter.SetCaptureArrivals(true)
	}
	r.Scoring, r.BuiltinScorer = pick(r.Scoring != nil, r.Scoring, scoring.NewContext()), r.Scorer == nil
	r.Selected, r.cases = append([]string(nil), r.Selected...), casesByID(r.Bundle)
	var toPrepare []M
	for _, cid := range r.Selected {
		if c := r.cases[cid]; c != nil {
			toPrepare = append(toPrepare, c)
		}
	}
	if r.BuiltinScorer && len(toPrepare) > 0 {
		if err := r.Scoring.Prepare(toPrepare); err != nil {
			return nil, err
		}
	}
	r.clockNS, r.Kind = pick(r.clockNS != nil, r.clockNS, adapters.MonotonicNS), cmp.Or(r.Kind, "run")
	r.cancellationReason, r.pooledBlockIntervals = "user_cancelled", evidence.NewBlockIntervalCollector()
	return r, nil
}

func (r *trialRequests) runID() string {
	if r != nil && r.Store != nil {
		return r.Store.RunID()
	}
	return ""
}

func (r *trialRequests) CleanTrial() error {
	if r == nil || !r.TrialScopedDirty || !r.trialDirtyActive || !r.lastRequestIdleClean || r.Lock == nil {
		return nil
	}
	if r.Lock.State().Dirty {
		if err := r.Lock.MarkClean(); err != nil {
			return err
		}
	}
	r.trialDirtyActive = false
	return nil
}

func (r *trialRequests) TakePooledBlockIntervalsSummary() M {
	if r == nil {
		return nil
	}
	r.blockIntervalsMu.Lock()
	defer r.blockIntervalsMu.Unlock()
	if r.pooledBlockIntervals == nil {
		return evidence.NewBlockIntervalCollector().PooledSummary(0)
	}
	summary := r.pooledBlockIntervals.PooledSummary(r.pooledBlockRequests)
	r.pooledBlockIntervals.Reset()
	r.pooledBlockRequests = 0
	return summary
}

func (r *trialRequests) SetCancellationReason(reason string) {
	r.reasonMu.Lock()
	r.cancellationReason = reason
	r.reasonMu.Unlock()
}

func (r *trialRequests) CancellationReason() string {
	r.reasonMu.Lock()
	defer r.reasonMu.Unlock()
	return r.cancellationReason
}

func (r *trialRequests) Idle(ctx context.Context, phase, key string) (bool, error) {
	idleSec, _ := asFloat64(asMap(r.Config["execution"])["idle_wait_seconds"])
	return observeService(ctx, r.Adapter, idleSec, r.Store, phase, key)
}

func (r *trialRequests) boundary(stage, key, phase string) {
	if r.Sampler != nil {
		r.Sampler.OnBoundary(stage, key, pick(phase != "", M{"phase": phase}, M(nil)))
	}
}

type preparedRequest struct {
	key        string
	body       M
	beforeSend adapters.BeforeSendFunc
	startedNS  *int64
	declined   bool
	startErr   error
}

func (r *trialRequests) startPreparedRequest(ctx context.Context, phase string, rawBody, caseDoc M, index *int, stream, applyStrict bool, admissionDeadlineNS *int64) (*preparedRequest, bool, error) {
	switch {
	case ctx.Err() != nil:
		return nil, false, ctx.Err()
	case r.Lock == nil:
		return nil, false, preflightErr(hostlock.ErrCodeLockNotHeld)
	case r.Guard != nil:
		if err := r.Guard(ctx, r.Config, r.Files, !r.Adapter.LocalProfile()); err != nil {
			return nil, false, err
		}
	}
	if r.Sampler != nil && !r.Sampler.Alive() {
		return nil, false, cmp.Or(r.Sampler.Stop(), error(evidence.NewEvidenceError("sampler_stopped_early")))
	}
	lockClean := !r.Lock.State().Dirty || (r.TrialScopedDirty && r.trialDirtyActive && r.lastRequestIdleClean)
	reusedIdle := r.idleConfirmedPhase != "" && r.idleConfirmedPhase == phase && lockClean && !r.Adapter.NativeUncertain() && (!r.Adapter.LocalProfile() || r.Adapter.QueueReady())
	r.idleConfirmedPhase = ""
	if !reusedIdle {
		if idle, err := r.Idle(ctx, phase, ""); err != nil {
			return nil, false, err
		} else if !idle {
			r.lastRequestIdleClean = false
			return nil, false, cmp.Or(markLockDirty(r.Lock, r.Config, r.Store.RunID(), "pre_request_idle_unknown", r.Kind), preflightErr("service_not_idle"))
		}
	}
	if admissionDeadlineNS != nil && r.clockNS() >= *admissionDeadlineNS {
		return nil, false, nil
	}
	r.Ordinal++
	pr := &preparedRequest{key: fmt.Sprintf("%s-%s-%d", r.Store.RunID(), phase, r.Ordinal)}
	if r.CacheProtocol != "" {
		rawBody["cache_prompt"], rawBody["n_cache_reuse"] = evidence.CacheRequestValue(r.Config, phase, r.Ordinal), int64(0)
	}
	if applyStrict && r.StrictOutput {
		rawBody["ignore_eos"] = true
	}
	var err error
	var g errGate
	g.do(func() error { pr.body, err = r.Adapter.PrepareRequest(rawBody); return err })
	g.do(func() error {
		return r.Store.PrepareRequest(M{"request_id": pr.key, "phase": phase, "ordinal": int64(r.Ordinal), "body": pr.body})
	})
	if g.err != nil {
		return nil, false, g.err
	}
	r.lastRequestIdleClean = false
	if st := r.Lock.State(); !(r.TrialScopedDirty && r.trialDirtyActive && st.Dirty && st.RunID == r.Store.RunID()) {
		if err = markLockDirty(r.Lock, r.Config, r.Store.RunID(), pr.key, r.Kind); err != nil {
			return nil, false, err
		}
		r.trialDirtyActive = r.TrialScopedDirty
	}
	if r.Sampler != nil {
		r.Sampler.SetPhase(phase, pr.key)
		r.boundary("before_request", pr.key, phase)
	}
	startFn := func(sendNS int64) bool {
		if admissionDeadlineNS != nil && sendNS >= *admissionDeadlineNS {
			pr.declined = true
			return false
		}
		msgs := pr.body["messages"]
		if r.Redactor != nil && len(r.Redactor.Secrets()) > 0 {
			msgs = r.Redactor.Clean(msgs)
		}
		msgSHA, hErr := evidence.MessagesSHA256(msgs)
		if hErr != nil {
			pr.startErr = hErr
			return false
		}
		var planIdx any
		if index != nil {
			planIdx = int64(*index)
		}
		if eErr := appendJournalEvent(r.Store, "request_started", phase, pr.key, M{
			"case_id": pick[any](caseDoc != nil, caseDoc["case_id"], nil), "plan_index": planIdx, "attempt": int64(1),
			"body": M{"model": pr.body["model"], "messages_sha256": msgSHA, "stream": stream, "generation": r.Config["generation"]},
		}, &sendNS); eErr != nil {
			pr.startErr = eErr
			return false
		}
		pr.startedNS = &sendNS
		if phase == "formal" {
			r.FormalStarted, r.NextFormal = true, r.NextFormal+1
		}
		return true
	}
	if admissionDeadlineNS != nil {
		pr.beforeSend = startFn
	} else if !startFn(r.clockNS()) {
		return nil, false, cmp.Or(pr.startErr, error(evidence.NewEvidenceError("request_terminal_missing")))
	}
	return pr, true, nil
}

func (r *trialRequests) One(ctx context.Context, phase, prompt string, index *int, stream bool, admissionDeadlineNS *int64) (M, error) {
	var caseDoc M
	if phase == "formal" {
		limit := len(r.Selected)
		if mr, ok := strictInt64(r.DurationProtocol["max_requests"]); ok {
			limit = int(mr)
		}
		if index == nil || *index != r.NextFormal || *index >= limit || len(r.Selected) == 0 {
			return nil, evidence.NewEvidenceError("formal_request_out_of_order")
		}
		if caseDoc = r.cases[r.Selected[*index%len(r.Selected)]]; caseDoc == nil || prompt != asString(caseDoc["prompt"]) {
			return nil, evidence.NewEvidenceError("formal_prompt_differs_from_plan")
		}
	} else if (phase != "probe" && phase != "warmup") || index != nil {
		return nil, evidence.NewEvidenceError("invalid_request_phase")
	}
	if caseDoc != nil && scoring.IsOSOpsCategory(asString(caseDoc["category"])) {
		return r.runOSOpsEpisode(ctx, phase, caseDoc, index, stream, admissionDeadlineNS)
	}
	reqBody, err := applyVisionAttachments(r.Adapter.RequestBody(r.Config, prompt, stream), caseDoc, r.Bundle, r.Config, prompt)
	if err != nil {
		return nil, err
	}
	pr, admit, err := r.startPreparedRequest(ctx, phase, reqBody, caseDoc, index, stream, true, admissionDeadlineNS)
	if err != nil || !admit {
		return nil, err
	}
	var reqTimings []M
	emit := func(kind string, data M, ts int64) error {
		switch kind {
		case "content", "reasoning":
			r.Store.EmitLiveDelta(kind, phase, pr.key, data, ts)
			return nil
		case "block_arrived", "native_wire", "lab_wire":
			return nil
		case "engine_timings":
			if r.WorkspaceDB != nil && data != nil {
				reqTimings = append(reqTimings, compactCopyMap(data))
			}
		}
		if eErr := appendJournalEvent(r.Store, kind, phase, pr.key, data, &ts); eErr != nil {
			return eErr
		}
		if kind == "arrival_capture" {
			r.boundary("request_start", pr.key, phase)
		}
		return nil
	}
	prevState := r.Adapter.LastState()
	terminal, gErr := r.awaitGenerationWithCancel(ctx, pr.body, emit, pr.beforeSend, func(dispatchNS int64) {
		curState := pick(r.Adapter.LastState() != prevState, r.Adapter.LastState(), (*adapters.ResponseState)(nil))
		if pr.startedNS != nil {
			state, errCat := curState, r.CancellationReason()
			if state == nil {
				state, errCat = &adapters.ResponseState{TSendNS: pick(admissionDeadlineNS != nil, *pr.startedNS, dispatchNS)}, errCat+"_before_send"
			}
			term := state.Terminal(r.clockNS(), errCat, "cancelled")
			state.BlockIntervals.Reset()
			if jErr := appendJournalEvent(r.Store, "request_finished", phase, pr.key, term, nil); jErr != nil {
				logRuntimeWarn("runtime_cancel_journal_write_failed", r.Redactor, jErr, "run_id", r.runID(), "request_id", pr.key, "phase", phase)
			}
			r.boundary("request_end", pr.key, phase)
		}
		r.finishCancelResidual(pr.key, pr.startedNS != nil, curState, false)
	})
	if err = cmp.Or(pr.startErr, gErr); err != nil {
		return nil, err
	}
	if terminal == nil {
		return r.finalizeDeclined(ctx, pr.declined, pr.startedNS, prevState)
	}
	var reqIntervals *evidence.BlockIntervalCollector
	if curState := r.Adapter.LastState(); curState != nil && curState != prevState {
		reqIntervals = curState.BlockIntervals
	}
	return r.finalizeTerminal(ctx, phase, pr.key, caseDoc, terminal, reqIntervals, index, reqTimings)
}

func (r *trialRequests) awaitGenerationWithCancel(ctx context.Context, body M, emit adapters.EmitFunc, beforeSend adapters.BeforeSendFunc, onCancel func(int64)) (M, error) {
	dispatchNS := r.clockNS()
	timeoutSec, _ := asFloat64(asMap(r.Config["execution"])["timeout_seconds"])
	genCtx, genCancel := context.WithCancel(ctx)
	defer genCancel()
	type genRes struct {
		term M
		err  error
	}
	genCh, ticker := make(chan genRes, 1), time.NewTicker(50*time.Millisecond)
	defer ticker.Stop()
	go func() {
		t, e := r.Adapter.Generate(genCtx, body, durationFromSeconds(timeoutSec), emit, beforeSend)
		genCh <- genRes{t, e}
	}()
	var res genRes
	for {
		select {
		case res = <-genCh:
		case <-ctx.Done():
			genCancel()
			res = <-genCh
		case <-ticker.C:
			if r.Sampler != nil && !r.Sampler.Alive() {
				genCancel()
				<-genCh
				return nil, evidence.NewEvidenceError("sampler_failed")
			}
			continue
		}
		if ctx.Err() != nil && (res.err == nil || errors.Is(res.err, context.Canceled) || errors.Is(res.err, context.DeadlineExceeded)) {
			if onCancel != nil {
				onCancel(dispatchNS)
			}
			return nil, ctx.Err()
		}
		return res.term, res.err
	}
}

func (r *trialRequests) finalizeDeclined(ctx context.Context, declined bool, startedNS *int64, prevState *adapters.ResponseState) (M, error) {
	if !declined || startedNS != nil || r.Adapter.LastState() != prevState {
		return nil, evidence.NewEvidenceError("request_terminal_missing")
	}
	if r.Sampler != nil {
		r.Sampler.SetPhase("residual")
	}
	idle, err := r.Idle(ctx, "residual", "")
	switch {
	case err != nil:
		return nil, err
	case !idle:
		return nil, preflightErr("service_stop_unconfirmed")
	}
	if _, err = observeRequestClean(r.Lock, r.Adapter, r.Store, r.Store.RunID(), "", nil, r.TrialScopedDirty); err != nil {
		return nil, err
	}
	r.lastRequestIdleClean = true
	return nil, nil
}

func (r *trialRequests) finishCancelResidual(key string, started bool, curState *adapters.ResponseState, quietNativeBetweenTurns bool) {
	residualKey := pick(started, key, "")
	if r.Sampler != nil {
		r.Sampler.SetPhase("residual", residualKey)
	}
	quiet := quietNativeBetweenTurns && adapters.IsNative(r.Adapter) && started && curState == nil && !r.Adapter.NativeUncertain()
	idle, err := false, error(nil)
	if quiet {
		idle, err = observeService(context.Background(), r.Adapter, 5.0, nil, "residual", residualKey)
	} else {
		idle, err = r.Idle(context.Background(), "residual", residualKey)
	}
	if err != nil || !idle {
		logRuntimeWarn("runtime_cancel_residual_failed", r.Redactor, err, "run_id", r.runID(), "request_id", residualKey, "op", "wait_idle", "idle", idle)
		return
	}
	if quiet || (curState == nil && !r.Adapter.NativeUncertain()) {
		r.lastRequestIdleClean = true
		if !r.TrialScopedDirty && r.Lock != nil {
			if mErr := r.Lock.MarkClean(); mErr != nil {
				logRuntimeWarn("runtime_cancel_residual_failed", r.Redactor, mErr, "run_id", r.runID(), "request_id", residualKey, "op", "mark_clean")
			}
		}
	} else if _, cErr := observeRequestClean(r.Lock, r.Adapter, r.Store, r.runID(), residualKey, nil, r.TrialScopedDirty); cErr == nil {
		r.lastRequestIdleClean = true
	} else {
		logRuntimeWarn("runtime_cancel_residual_failed", r.Redactor, cErr, "run_id", r.runID(), "request_id", residualKey, "op", "observe_clean")
	}
}

func (r *trialRequests) finalizeTerminal(ctx context.Context, phase, key string, caseDoc, terminal M, intervals *evidence.BlockIntervalCollector, planIdx *int, reqTimings []M) (M, error) {
	termNS, _ := strictInt64(terminal["t_terminal_ns"])
	if err := appendJournalEvent(r.Store, "request_finished", phase, key, terminal, &termNS); err != nil {
		intervals.Reset()
		return nil, err
	}
	execState := asString(terminal["execution_state"])
	if intervals != nil {
		if phase == "formal" && execState == "completed" && intervals.IntervalCount() > 0 {
			r.blockIntervalsMu.Lock()
			if r.pooledBlockIntervals == nil {
				r.pooledBlockIntervals = evidence.NewBlockIntervalCollector()
			}
			r.pooledBlockIntervals.MergeIntervals(intervals)
			r.pooledBlockRequests++
			r.blockIntervalsMu.Unlock()
		}
		intervals.Reset()
	}
	r.boundary("request_end", key, phase)
	if r.Sampler != nil {
		r.Sampler.SetPhase("residual", key)
	}
	idle, err := r.Idle(ctx, "residual", key)
	switch {
	case err != nil:
		return nil, err
	case adapters.IsNative(r.Adapter) && execState == "failed":
		return nil, preflightErr("native_generation_failed:" + asString(terminal["error_category"]))
	case !idle:
		return nil, preflightErr("service_stop_unconfirmed")
	}
	if _, err = observeRequestClean(r.Lock, r.Adapter, r.Store, r.Store.RunID(), key, nil, r.TrialScopedDirty); err != nil {
		return nil, err
	}
	r.lastRequestIdleClean = true
	if phase == "formal" && r.DurationProtocol != nil && len(r.Selected) > 0 && r.NextFormal%len(r.Selected) == 0 {
		r.boundary("idle_cycle_rss", key, "residual")
	}
	r.boundary("idle", key, "residual")
	if r.Sampler != nil {
		r.Sampler.SetPhase("scoring", key)
	}
	var score M
	if caseDoc != nil && execState == "completed" {
		cat, lastState := asString(caseDoc["category"]), r.Adapter.LastState()
		if (lastState != nil && lastState.Redacted) || (r.Redactor != nil && r.Redactor.ContainsSecret(caseDoc)) {
			score, err = r.Scoring.Missing(cat, "redacted_scoring_input", "")
		} else {
			policy := asMap(r.Bundle["answer_policy"])
			if r.BuiltinScorer {
				score, err = r.Scoring.Score(asString(caseDoc["case_id"]), asString(terminal["content"]), policy, "", asString(terminal["raw_finish_reason"]))
			} else {
				score, err = r.Scorer(caseDoc, asString(terminal["content"]), policy)
			}
			if err != nil && !isErr[*evidence.EvidenceError](err) {
				score, err = r.Scoring.Missing(cat, "scorer_exception", "")
			} else if err == nil && (asString(score["category"]) != cat || asString(score["scorer_sha256"]) != r.ScorerSHA256) {
				err = evidence.NewEvidenceError("scorer_identity_mismatch")
			}
		}
		if err != nil {
			return nil, err
		}
		if err = appendJournalEvent(r.Store, "score", "scoring", key, score, nil); err != nil {
			return nil, err
		}
	}
	if phase == "formal" && caseDoc != nil && r.WorkspaceDB != nil {
		ord := max(r.NextFormal-1, 0)
		if planIdx != nil {
			ord = *planIdx
		}
		lastState := r.Adapter.LastState()
		r.persistCaseToWorkspaceDB(caseDoc, terminal, score, key, ord, (lastState != nil && lastState.Redacted) || (r.Redactor != nil && r.Redactor.ContainsSecret(caseDoc)), reqTimings)
	}
	if r.Adapter.HaltOnFailed() && execState == "failed" {
		return nil, preflightErr("lab_generation_failed")
	}
	if score != nil && asString(score["quality_state"]) == "unscorable" {
		r.Unscorable = true
	}
	if execState == "completed" {
		r.idleConfirmedPhase = phase
	}
	return terminal, nil
}
