package runtime

import (
	"context"
	"errors"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/evidence"
)

func (r *TrialRequests) awaitGeneration(
	ctx context.Context,
	phase, key string,
	body map[string]any,
	emit adapters.EmitFunc,
	beforeSend adapters.BeforeSendFunc,
	startedRef **int64,
	useStarted bool,
	prevState *adapters.ResponseState,
) (map[string]any, error) {
	return r.awaitGenerationWithCancel(ctx, body, emit, beforeSend, func(dispatchNS int64) {
		r.handleCancelled(phase, key, *startedRef, dispatchNS, useStarted, prevState)
	})
}

func (r *TrialRequests) awaitGenerationWithCancel(
	ctx context.Context,
	body map[string]any,
	emit adapters.EmitFunc,
	beforeSend adapters.BeforeSendFunc,
	onCancel func(dispatchNS int64),
) (map[string]any, error) {
	dispatchNS := r.clockNS()
	timeoutSec, _ := asFloat64(asMap(r.Config["execution"])["timeout_seconds"])
	genCtx, genCancel := context.WithCancel(ctx)
	defer genCancel()

	type genResult struct {
		terminal map[string]any
		err      error
	}
	genCh := make(chan genResult, 1)
	go func() {
		term, err := r.Adapter.Generate(genCtx, body, durationFromSeconds(timeoutSec), emit, beforeSend)
		genCh <- genResult{terminal: term, err: err}
	}()

	var res genResult
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
waitLoop:
	for {
		select {
		case res = <-genCh:
			break waitLoop
		case <-ctx.Done():
			genCancel()
			res = <-genCh
			if res.err != nil && !errors.Is(res.err, context.Canceled) && !errors.Is(res.err, context.DeadlineExceeded) {
				return nil, res.err
			}
			if onCancel != nil {
				onCancel(dispatchNS)
			}
			return nil, ctx.Err()
		case <-ticker.C:
			if r.Sampler != nil && !r.Sampler.Alive() {
				genCancel()
				<-genCh
				return nil, evidence.NewEvidenceError("sampler_failed")
			}
		}
	}
	if res.err != nil {
		if ctx.Err() != nil && (errors.Is(res.err, context.Canceled) || errors.Is(res.err, context.DeadlineExceeded)) {
			if onCancel != nil {
				onCancel(dispatchNS)
			}
			return nil, ctx.Err()
		}
		return nil, res.err
	}
	return res.terminal, nil
}

func (r *TrialRequests) finalizeDeclined(
	ctx context.Context,
	declined bool,
	startedNS *int64,
	prevState *adapters.ResponseState,
) (map[string]any, error) {
	curState := r.Adapter.LastState()
	if curState == prevState {
		curState = nil
	}
	if !declined || startedNS != nil || curState != nil {
		return nil, evidence.NewEvidenceError("request_terminal_missing")
	}
	if r.Sampler != nil {
		r.Sampler.SetPhase("residual")
	}
	idle, err := r.Idle(ctx, "residual", "")
	if err != nil {
		return nil, err
	}
	if !idle {
		return nil, &evidence.PreflightError{Code: "service_stop_unconfirmed"}
	}
	if _, err := observeRequestClean(r.Lock, r.Adapter, r.Store, r.Store.RunID(), "", nil, r.TrialScopedDirty); err != nil {
		return nil, err
	}
	r.lastRequestIdleClean = true
	return nil, nil
}

func (r *TrialRequests) handleCancelled(
	phase, key string,
	startedNS *int64,
	dispatchNS int64,
	useStarted bool,
	prevState *adapters.ResponseState,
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
	if startedNS != nil {
		fallbackNS := dispatchNS
		if useStarted {
			fallbackNS = *startedNS
		}
		state := curState
		errCat := r.CancellationReason()
		if state == nil {
			state = &adapters.ResponseState{TSendNS: fallbackNS}
			errCat += "_before_send"
		}
		term := state.Terminal(r.clockNS(), errCat, "cancelled")
		state.BlockIntervals.Reset()
		_ = appendJournalEvent(r.Store, "request_finished", phase, key, term, nil)
		r.boundary("request_end", key, phase)
	}
	residualKey := ""
	if startedNS != nil {
		residualKey = key
	}
	if r.Sampler != nil {
		r.Sampler.SetPhase("residual", residualKey)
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

func adapterSelfCancels(adapter adapters.Adapter) bool {
	switch adapter.(type) {
	case *adapters.LabAdapter, *adapters.KVMemAdapter, *adapters.NInferAdapter, *adapters.LocalEngineAdapter:
		return true
	default:
		return false
	}
}

func (r *TrialRequests) scoreCompleted(caseDoc, terminal map[string]any) (map[string]any, error) {
	cat := asString(caseDoc["category"])
	lastState := r.Adapter.LastState()
	if (lastState != nil && lastState.Redacted) || (r.Redactor != nil && r.Redactor.ContainsSecret(caseDoc)) {
		return r.Scoring.Missing(cat, "redacted_scoring_input", "")
	}
	policy := asMap(r.Bundle["answer_policy"])
	var (
		score map[string]any
		err   error
	)
	if r.BuiltinScorer {
		score, err = r.Scoring.Score(asString(caseDoc["case_id"]), asString(terminal["content"]), policy, "", asString(terminal["raw_finish_reason"]))
	} else {
		score, err = r.Scorer(caseDoc, asString(terminal["content"]), policy)
	}
	if err != nil {
		var evErr *evidence.EvidenceError
		if errors.As(err, &evErr) {
			return nil, err
		}
		return r.Scoring.Missing(cat, "scorer_exception", "")
	}
	if asString(score["category"]) != cat || asString(score["scorer_sha256"]) != r.ScorerSHA256 {
		return nil, evidence.NewEvidenceError("scorer_identity_mismatch")
	}
	return score, nil
}

func (r *TrialRequests) finalizeTerminal(
	ctx context.Context,
	phase, key string,
	caseDoc, terminal map[string]any,
	intervals *evidence.BlockIntervalCollector,
	planIdx *int,
	reqTimings []map[string]any,
) (map[string]any, error) {
	termNS, _ := strictInt64(terminal["t_terminal_ns"])
	if err := appendJournalEvent(r.Store, "request_finished", phase, key, terminal, &termNS); err != nil {
		intervals.Reset()
		return nil, err
	}
	if intervals != nil {
		if phase == "formal" && asString(terminal["execution_state"]) == "completed" && intervals.IntervalCount() > 0 {
			r.recordPooledBlockIntervals(intervals)
		}
		intervals.Reset()
	}
	r.boundary("request_end", key, phase)
	if r.Sampler != nil {
		r.Sampler.SetPhase("residual", key)
	}
	idle, err := r.Idle(ctx, "residual", key)
	if err != nil {
		return nil, err
	}
	if IsNative(r.Adapter) && asString(terminal["execution_state"]) == "failed" {
		return nil, &evidence.PreflightError{Code: "native_generation_failed:" + asString(terminal["error_category"])}
	}
	if !idle {
		return nil, &evidence.PreflightError{Code: "service_stop_unconfirmed"}
	}
	if _, err := observeRequestClean(r.Lock, r.Adapter, r.Store, r.Store.RunID(), key, nil, r.TrialScopedDirty); err != nil {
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
	var score map[string]any
	if caseDoc != nil && asString(terminal["execution_state"]) == "completed" {
		score, err = r.scoreCompleted(caseDoc, terminal)
		if err != nil {
			return nil, err
		}
		if err := appendJournalEvent(r.Store, "score", "scoring", key, score, nil); err != nil {
			return nil, err
		}
	}
	if phase == "formal" && caseDoc != nil && r.WorkspaceDB != nil {
		ord := r.NextFormal - 1
		if planIdx != nil {
			ord = *planIdx
		}
		if ord < 0 {
			ord = 0
		}
		lastState := r.Adapter.LastState()
		redacted := (lastState != nil && lastState.Redacted) || (r.Redactor != nil && r.Redactor.ContainsSecret(caseDoc))
		r.persistCaseToWorkspaceDB(caseDoc, terminal, score, key, ord, redacted, reqTimings)
	}
	if r.Adapter.HaltOnFailed() && asString(terminal["execution_state"]) == "failed" {
		return nil, &evidence.PreflightError{Code: "lab_generation_failed"}
	}
	if score != nil && asString(score["quality_state"]) == "unscorable" {
		r.Unscorable = true
	}
	if asString(terminal["execution_state"]) == "completed" {
		r.idleConfirmedPhase = phase
	}
	return terminal, nil
}
