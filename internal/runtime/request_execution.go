package runtime

import (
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

type (
	ScorerFunc       func(caseDoc map[string]any, answer string, policy map[string]any) (map[string]any, error)
	RequestGuardFunc func(ctx context.Context, cfg map[string]any, files []config.FileIdentity, checkService bool) error
)

// TrialRequestsConfig configures NewTrialRequests.
type TrialRequestsConfig struct {
	Store            *evidence.TrialJournal
	Config           map[string]any
	Bundle           map[string]any
	Adapter          adapters.Adapter
	Sampler          platforms.LiveSampler
	Lock             *hostlock.Lock
	Guard            RequestGuardFunc
	Files            []config.FileIdentity
	Scoring          *scoring.Context
	Scorer           ScorerFunc
	Selected         []string
	DurationProtocol map[string]any
	StrictOutput     bool
	CacheProtocol    string
	ScorerSHA256     string
	Kind             string
	Redactor         *redaction.Redactor
	ClockNS          func() int64
	WorkspaceDB      *store.WorkspaceDB
	TelemetryBuffer  *telemetryBuffer
	TrialScopedDirty bool
}

// TrialRequests drives one serial request lifecycle with fsynced evidence boundaries.
type TrialRequests struct {
	Store            *evidence.TrialJournal
	Config           map[string]any
	Bundle           map[string]any
	Adapter          adapters.Adapter
	Sampler          platforms.LiveSampler
	Lock             *hostlock.Lock
	Guard            RequestGuardFunc
	Files            []config.FileIdentity
	Scoring          *scoring.Context
	Scorer           ScorerFunc
	BuiltinScorer    bool
	Selected         []string
	DurationProtocol map[string]any
	StrictOutput     bool
	CacheProtocol    string
	ScorerSHA256     string
	Kind             string
	Redactor         *redaction.Redactor
	WorkspaceDB      *store.WorkspaceDB
	TelemetryBuffer  *telemetryBuffer
	TrialScopedDirty bool
	Unscorable       bool
	Ordinal          int
	FormalStarted    bool
	NextFormal       int

	cases                map[string]map[string]any
	clockNS              func() int64
	idleConfirmedPhase   string
	trialDirtyActive     bool
	lastRequestIdleClean bool

	reasonMu           sync.Mutex
	cancellationReason string

	blockIntervalsMu     sync.Mutex
	pooledBlockIntervals *evidence.BlockIntervalCollector
	pooledBlockRequests  int
}

// NewTrialRequests initializes TrialRequests, enables adapter arrival capture, and prepares builtin scoring cases.
func NewTrialRequests(cfg TrialRequestsConfig) (*TrialRequests, error) {
	if cfg.Adapter != nil {
		cfg.Adapter.SetCaptureArrivals(true)
	}
	sctx := cfg.Scoring
	if sctx == nil {
		sctx = scoring.NewContext()
	}
	builtin := cfg.Scorer == nil
	cases := make(map[string]map[string]any)
	selectedSet := make(map[string]bool, len(cfg.Selected))
	for _, cid := range cfg.Selected {
		selectedSet[cid] = true
	}
	var toPrepare []map[string]any
	for _, c := range asMapSlice(cfg.Bundle["cases"]) {
		cid := asString(c["case_id"])
		cases[cid] = c
		if selectedSet[cid] {
			toPrepare = append(toPrepare, c)
		}
	}
	if builtin && len(toPrepare) > 0 {
		if err := sctx.Prepare(toPrepare); err != nil {
			return nil, err
		}
	}
	clk := cfg.ClockNS
	if clk == nil {
		clk = adapters.MonotonicNS
	}
	kind := cfg.Kind
	if kind == "" {
		kind = "run"
	}
	return &TrialRequests{
		Store: cfg.Store, Config: cfg.Config, Bundle: cfg.Bundle, Adapter: cfg.Adapter,
		Sampler: cfg.Sampler, Lock: cfg.Lock, Guard: cfg.Guard, Files: cfg.Files,
		Scoring: sctx, Scorer: cfg.Scorer, BuiltinScorer: builtin,
		Selected: append([]string(nil), cfg.Selected...), DurationProtocol: cfg.DurationProtocol,
		StrictOutput: cfg.StrictOutput, CacheProtocol: cfg.CacheProtocol, ScorerSHA256: cfg.ScorerSHA256,
		Kind: kind, Redactor: cfg.Redactor, WorkspaceDB: cfg.WorkspaceDB,
		TelemetryBuffer: cfg.TelemetryBuffer, TrialScopedDirty: cfg.TrialScopedDirty,
		cases: cases, clockNS: clk, cancellationReason: "user_cancelled",
		pooledBlockIntervals: evidence.NewBlockIntervalCollector(),
	}, nil
}

// CleanTrial executes the single end-of-trial MarkClean write when TrialScopedDirty is enabled.
func (r *TrialRequests) CleanTrial() error {
	if r == nil || !r.TrialScopedDirty || !r.trialDirtyActive || !r.lastRequestIdleClean || r.Lock == nil {
		return nil
	}
	if !r.Lock.State().Dirty {
		r.trialDirtyActive = false
		return nil
	}
	if err := r.Lock.MarkClean(); err != nil {
		return err
	}
	r.trialDirtyActive = false
	return nil
}

func (r *TrialRequests) markRequestDirty(key string) error {
	r.lastRequestIdleClean = false
	if r.TrialScopedDirty && r.trialDirtyActive && r.Lock != nil {
		if st := r.Lock.State(); st.Dirty && st.RunID == r.Store.RunID() {
			return nil
		}
	}
	ep := asMap(r.Config["endpoint"])
	epPID, _ := strictInt64(ep["server_pid"])
	epTicks, _ := strictInt64(ep["process_start_ticks"])
	if _, err := r.Lock.MarkDirty(r.Store.RunID(), asString(ep["url"]), epPID, epTicks, key, r.Kind); err != nil {
		return err
	}
	if r.TrialScopedDirty {
		r.trialDirtyActive = true
	}
	return nil
}

func (r *TrialRequests) recordPooledBlockIntervals(c *evidence.BlockIntervalCollector) {
	if r == nil || c == nil || c.IntervalCount() == 0 {
		return
	}
	r.blockIntervalsMu.Lock()
	if r.pooledBlockIntervals == nil {
		r.pooledBlockIntervals = evidence.NewBlockIntervalCollector()
	}
	r.pooledBlockIntervals.MergeIntervals(c)
	r.pooledBlockRequests++
	r.blockIntervalsMu.Unlock()
}

func (r *TrialRequests) TakePooledBlockIntervalsSummary() map[string]any {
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

func (r *TrialRequests) SetCancellationReason(reason string) {
	r.reasonMu.Lock()
	r.cancellationReason = reason
	r.reasonMu.Unlock()
}

func (r *TrialRequests) CancellationReason() string {
	r.reasonMu.Lock()
	defer r.reasonMu.Unlock()
	return r.cancellationReason
}

func (r *TrialRequests) Idle(ctx context.Context, phase, key string) (bool, error) {
	idleSec, _ := asFloat64(asMap(r.Config["execution"])["idle_wait_seconds"])
	return ObserveService(ctx, r.Adapter, idleSec, r.Store, phase, key)
}

func (r *TrialRequests) boundary(stage, key, phase string) {
	if r.Sampler == nil {
		return
	}
	var extra map[string]any
	if phase != "" {
		extra = map[string]any{"phase": phase}
	}
	r.Sampler.OnBoundary(stage, key, extra)
}

func (r *TrialRequests) resolveCase(phase, prompt string, index *int) (map[string]any, error) {
	if phase == "formal" {
		limit := len(r.Selected)
		if r.DurationProtocol != nil {
			if mr, ok := strictInt64(r.DurationProtocol["max_requests"]); ok {
				limit = int(mr)
			}
		}
		if index == nil || *index != r.NextFormal || *index >= limit || len(r.Selected) == 0 {
			return nil, evidence.NewEvidenceError("formal_request_out_of_order")
		}
		caseDoc := r.cases[r.Selected[*index%len(r.Selected)]]
		if caseDoc == nil || prompt != asString(caseDoc["prompt"]) {
			return nil, evidence.NewEvidenceError("formal_prompt_differs_from_plan")
		}
		return caseDoc, nil
	}
	if (phase != "probe" && phase != "warmup") || index != nil {
		return nil, evidence.NewEvidenceError("invalid_request_phase")
	}
	return nil, nil
}

func (r *TrialRequests) checkPreconditions(ctx context.Context, phase string, admissionDeadlineNS *int64) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if r.Lock == nil {
		return false, &evidence.PreflightError{Code: hostlock.ErrCodeLockNotHeld}
	}
	if r.Guard != nil {
		if err := r.Guard(ctx, r.Config, r.Files, !r.Adapter.LocalProfile()); err != nil {
			return false, err
		}
	}
	if r.Sampler != nil && !r.Sampler.Alive() {
		if err := r.Sampler.Stop(); err != nil {
			return false, err
		}
		return false, evidence.NewEvidenceError("sampler_stopped_early")
	}
	lockClean := !r.Lock.State().Dirty || (r.TrialScopedDirty && r.trialDirtyActive && r.lastRequestIdleClean)
	reusedIdle := r.idleConfirmedPhase != "" && r.idleConfirmedPhase == phase && lockClean &&
		!r.Adapter.NativeUncertain() && (!r.Adapter.LocalProfile() || r.Adapter.QueueReady())
	r.idleConfirmedPhase = ""
	if !reusedIdle {
		idle, err := r.Idle(ctx, phase, "")
		if err != nil {
			return false, err
		}
		if !idle {
			r.lastRequestIdleClean = false
			ep := asMap(r.Config["endpoint"])
			epPID, _ := strictInt64(ep["server_pid"])
			epTicks, _ := strictInt64(ep["process_start_ticks"])
			if _, mErr := r.Lock.MarkDirty(r.Store.RunID(), asString(ep["url"]), epPID, epTicks, "pre_request_idle_unknown", r.Kind); mErr != nil {
				return false, mErr
			}
			return false, &evidence.PreflightError{Code: "service_not_idle"}
		}
	}
	return admissionDeadlineNS == nil || r.clockNS() < *admissionDeadlineNS, nil
}

func (r *TrialRequests) prepareRequest(phase string, body map[string]any, applyStrictOutput bool) (string, map[string]any, error) {
	r.Ordinal++
	key := fmt.Sprintf("%s-%s-%d", r.Store.RunID(), phase, r.Ordinal)
	if r.CacheProtocol != "" {
		body["cache_prompt"] = evidence.CacheRequestValue(r.Config, phase, r.Ordinal)
		body["n_cache_reuse"] = int64(0)
	}
	if applyStrictOutput && r.StrictOutput {
		body["ignore_eos"] = true
	}
	var err error
	body, err = r.Adapter.PrepareRequest(body)
	if err != nil {
		return "", nil, err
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

func (r *TrialRequests) makeStartRequest(
	phase, key string,
	body, caseDoc map[string]any,
	index *int,
	stream bool,
	admissionDeadlineNS *int64,
	startedNS **int64,
	declined *bool,
	startErr *error,
) (adapters.BeforeSendFunc, error) {
	startFn := func(sendNS int64) bool {
		if admissionDeadlineNS != nil && sendNS >= *admissionDeadlineNS {
			*declined = true
			return false
		}
		msgs := body["messages"]
		if r.Redactor != nil && len(r.Redactor.Secrets()) > 0 {
			msgs = r.Redactor.Clean(msgs)
		}
		msgSHA, hErr := evidence.MessagesSHA256(msgs)
		if hErr != nil {
			*startErr = hErr
			return false
		}
		var caseIDVal, planIdxVal any
		if caseDoc != nil {
			caseIDVal = caseDoc["case_id"]
		}
		if index != nil {
			planIdxVal = int64(*index)
		}
		evData := map[string]any{
			"case_id": caseIDVal, "plan_index": planIdxVal, "attempt": int64(1),
			"body": map[string]any{
				"model": body["model"], "messages_sha256": msgSHA,
				"stream": stream, "generation": r.Config["generation"],
			},
		}
		if eErr := appendJournalEvent(r.Store, "request_started", phase, key, evData, &sendNS); eErr != nil {
			*startErr = eErr
			return false
		}
		ts := sendNS
		*startedNS = &ts
		if phase == "formal" {
			r.FormalStarted = true
			r.NextFormal++
		}
		return true
	}
	if admissionDeadlineNS != nil {
		return startFn, nil
	}
	if !startFn(r.clockNS()) {
		if *startErr != nil {
			return nil, *startErr
		}
		return nil, evidence.NewEvidenceError("request_terminal_missing")
	}
	return nil, nil
}

// One executes one serial request (probe, warmup, or formal) end-to-end with fsynced evidence boundaries.
func (r *TrialRequests) One(ctx context.Context, phase, prompt string, index *int, stream bool, admissionDeadlineNS *int64) (map[string]any, error) {
	caseDoc, err := r.resolveCase(phase, prompt, index)
	if err != nil {
		return nil, err
	}
	if caseDoc != nil && scoring.IsOSOpsCategory(asString(caseDoc["category"])) {
		return r.runOSOpsEpisode(ctx, phase, caseDoc, index, stream, admissionDeadlineNS)
	}
	admit, err := r.checkPreconditions(ctx, phase, admissionDeadlineNS)
	if err != nil || !admit {
		return nil, err
	}
	key, body, err := r.prepareRequest(phase, r.Adapter.RequestBody(r.Config, prompt, stream), true)
	if err != nil {
		return nil, err
	}
	var startedNS *int64
	var declined bool
	var startErr error
	beforeSend, err := r.makeStartRequest(phase, key, body, caseDoc, index, stream, admissionDeadlineNS, &startedNS, &declined, &startErr)
	if err != nil {
		return nil, err
	}
	var reqTimings []map[string]any
	emit := func(kind string, data map[string]any, ts int64) error {
		switch kind {
		case "content", "reasoning":
			r.Store.EmitLiveDelta(kind, phase, key, data, ts)
			return nil
		case "block_arrived", "native_wire", "lab_wire":
			return nil
		case "engine_timings":
			if r.WorkspaceDB != nil && data != nil {
				reqTimings = append(reqTimings, compactCopyMap(data))
			}
		}
		if eErr := appendJournalEvent(r.Store, kind, phase, key, data, &ts); eErr != nil {
			return eErr
		}
		if kind == "arrival_capture" {
			r.boundary("request_start", key, phase)
		}
		return nil
	}
	prevState := r.Adapter.LastState()
	terminal, gErr := r.awaitGenerationWithCancel(ctx, body, emit, beforeSend, func(dispatchNS int64) {
		r.handleCancelled(phase, key, startedNS, dispatchNS, admissionDeadlineNS != nil, prevState)
	})
	if startErr != nil {
		return nil, startErr
	}
	if gErr != nil {
		return nil, gErr
	}
	if terminal == nil {
		return r.finalizeDeclined(ctx, declined, startedNS, prevState)
	}
	var reqIntervals *evidence.BlockIntervalCollector
	if curState := r.Adapter.LastState(); curState != nil && curState != prevState {
		reqIntervals = curState.BlockIntervals
	}
	return r.finalizeTerminal(ctx, phase, key, caseDoc, terminal, reqIntervals, index, reqTimings)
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

func (r *TrialRequests) finalizeDeclined(ctx context.Context, declined bool, startedNS *int64, prevState *adapters.ResponseState) (map[string]any, error) {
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

func (r *TrialRequests) handleCancelled(phase, key string, startedNS *int64, dispatchNS int64, useStarted bool, prevState *adapters.ResponseState) {
	curState := r.Adapter.LastState()
	if curState == prevState {
		curState = nil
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
	r.finishCancelResidual(key, startedNS != nil, curState, false)
}

func (r *TrialRequests) finishCancelResidual(key string, started bool, curState *adapters.ResponseState, quietNativeBetweenTurns bool) {
	residualKey := ""
	if started {
		residualKey = key
	}
	if r.Sampler != nil {
		r.Sampler.SetPhase("residual", residualKey)
	}
	if quietNativeBetweenTurns && IsNative(r.Adapter) && started && curState == nil && !r.Adapter.NativeUncertain() {
		if idle, err := ObserveService(context.Background(), r.Adapter, 5.0, nil, "residual", residualKey); err == nil && idle {
			r.lastRequestIdleClean = true
			if !r.TrialScopedDirty {
				_ = r.Lock.MarkClean()
			}
		}
		return
	}
	if idle, err := r.Idle(context.Background(), "residual", residualKey); err == nil && idle {
		if curState == nil && !r.Adapter.NativeUncertain() {
			r.lastRequestIdleClean = true
			if !r.TrialScopedDirty {
				_ = r.Lock.MarkClean()
			}
		} else if _, cErr := observeRequestClean(r.Lock, r.Adapter, r.Store, r.Store.RunID(), residualKey, nil, r.TrialScopedDirty); cErr == nil {
			r.lastRequestIdleClean = true
		}
	}
}

func (r *TrialRequests) scoreCompleted(caseDoc, terminal map[string]any) (map[string]any, error) {
	cat := asString(caseDoc["category"])
	lastState := r.Adapter.LastState()
	if (lastState != nil && lastState.Redacted) || (r.Redactor != nil && r.Redactor.ContainsSecret(caseDoc)) {
		return r.Scoring.Missing(cat, "redacted_scoring_input", "")
	}
	policy := asMap(r.Bundle["answer_policy"])
	var score map[string]any
	var err error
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
		ord := max(r.NextFormal-1, 0)
		if planIdx != nil {
			ord = *planIdx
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
