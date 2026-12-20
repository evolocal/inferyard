package runtime

import (
	"context"
	"errors"
	"os"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
)

func (tr *trialRun) tripSafety(err error) {
	reason := safeErrorCode(err, "runtime_safety_check_failed")
	tr.mu.Lock()
	if tr.safetyReason == "" {
		tr.safetyReason = reason
	}
	exec := tr.execution
	fin := tr.finalizing
	cancel := tr.cancelTrial
	tr.mu.Unlock()
	if exec != nil {
		exec.SetCancellationReason(reason)
	}
	if !fin && cancel != nil {
		cancel()
	}
}

func (tr *trialRun) getSafetyReason() string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.safetyReason
}

func (tr *trialRun) verifyEndService(runCtx context.Context) error {
	idleSec, _ := asFloat64(asMap(tr.cfg["execution"])["idle_wait_seconds"])
	if vs, ok := tr.adapter.(verifyServiceAdapter); ok {
		if err := vs.VerifyService(runCtx, durationFromSeconds(idleSec)); err != nil {
			return err
		}
		if tr.safety != nil {
			return tr.guard(runCtx, tr.cfg, tr.files, false, true)
		}
		return nil
	}
	if tr.preflightPrismBound {
		return tr.guard(runCtx, tr.cfg, tr.files, true, true)
	}
	if tr.safety != nil {
		return tr.guard(runCtx, tr.cfg, tr.files, false, true)
	}
	return nil
}

func (tr *trialRun) runCases(runCtx context.Context, budgets, workload map[string]any) error {
	if tr.single && tr.profile != nil && tr.profile.Kind == "check" {
		var outBudget *int64
		if workload != nil {
			if n, ok := strictInt64(workload["output_budget_tokens"]); ok {
				outBudget = &n
			}
		}
		if err := ProbeService(runCtx, tr.execution, tr.adapter, tr.cfg, tr.store, budgets, tr.identity, outBudget, tr.deadline.Check); err != nil {
			return err
		}
		hasID, err := tr.store.HasObservation("identity", "", "")
		if err != nil {
			return err
		}
		if !hasID {
			if err := tr.store.Observe("identity", "post_probe", "", tr.identity); err != nil {
				return err
			}
		}
		tr.reason = "check_only_no_formal_cases"
		return nil
	}
	if err := WarmupAndBaseline(runCtx, tr.execution, tr.cfg, tr.sampler); err != nil {
		return err
	}
	var (
		cases            []map[string]any
		durationProtocol map[string]any
		capacityStop     string
	)
	if tr.single {
		cases = asMapSlice(tr.bundle["cases"])
	} else {
		byID := map[string]map[string]any{}
		for _, c := range asMapSlice(tr.bundle["cases"]) {
			byID[asString(c["case_id"])] = c
		}
		cases = make([]map[string]any, 0, len(tr.selected))
		for _, cid := range tr.selected {
			cases = append(cases, byID[cid])
		}
		durationProtocol = tr.durationProtocol
		capacityStop = asString(asMap(tr.plan["experiment"])["capacity_stop"])
	}
	if err := RunFormal(runCtx, tr.execution, tr.store, cases, durationProtocol, capacityStop); err != nil {
		return err
	}
	if tr.single {
		if err := tr.deadline.Check(); err != nil {
			return err
		}
		if tr.opts.Diagnostic {
			tr.code = 3
			tr.reason = "diagnostic_run_not_formal"
		}
	}
	return nil
}

func (tr *trialRun) executeWorkload(runCtx context.Context, budgets, workload map[string]any) error {
	if tr.opts.WorkspaceDB != nil && tr.store != nil {
		tr.telBuf = newTelemetryBuffer(tr.store.RunID())
	}
	sink := &journalSamplerSink{journal: tr.store, clockNS: tr.clockNS, telBuf: tr.telBuf}
	tr.sampler = tr.deps.Sampler(sink, tr.cfg, asMap(tr.identity["environment"]), !tr.single)
	if tr.sampler != nil {
		if err := runCtx.Err(); err != nil {
			return err
		}
		// Keep the sampler running across post-cancel residual observation until FinishTrial stops it.
		if err := tr.sampler.Start(context.Background()); err != nil {
			return err
		}
	}
	kind := "run"
	if tr.single && tr.profile != nil && tr.profile.Kind != "" {
		kind = tr.profile.Kind
	}
	exec, err := NewTrialRequests(TrialRequestsConfig{
		Store: tr.store, Config: tr.cfg, Bundle: tr.bundle, Adapter: tr.adapter,
		Sampler: tr.sampler, Lock: tr.lock, Guard: tr.requestGuard, Files: tr.files,
		Scoring: tr.opts.ScoringContext, Scorer: tr.deps.Scorer, Selected: tr.selected,
		DurationProtocol: tr.durationProtocol, StrictOutput: tr.strictOutput,
		CacheProtocol: tr.cacheProtocol, ScorerSHA256: tr.scorerSHA256,
		Kind: kind, Redactor: tr.redactor, ClockNS: tr.clockNS,
		WorkspaceDB: tr.opts.WorkspaceDB, TelemetryBuffer: tr.telBuf,
		TrialScopedDirty: true,
	})
	if err != nil {
		return err
	}
	tr.mu.Lock()
	tr.execution = exec
	if tr.safetyReason != "" {
		exec.SetCancellationReason(tr.safetyReason)
	}
	tr.mu.Unlock()
	tr.deadline.SetExecution(exec)
	if err := tr.runCases(runCtx, budgets, workload); err != nil {
		return err
	}
	if err := tr.verifyEndService(runCtx); err != nil {
		tr.endServiceFailed = true
		return err
	}
	return tr.execution.CleanTrial()
}

func (tr *trialRun) handleCancelled() {
	if sr := tr.getSafetyReason(); sr != "" {
		tr.code, tr.reason = 3, sr
	} else if tr.deadline.Expired() {
		tr.code, tr.reason = 3, tr.deadline.Reason()
	} else {
		tr.code, tr.reason = 130, "user_cancelled"
	}
	if !(tr.single && tr.idleState != nil && tr.idleState.Pending) || (tr.lock != nil && tr.lock.State().Dirty) || tr.lock == nil {
		return
	}
	kind := "run"
	if tr.profile != nil && tr.profile.Kind != "" {
		kind = tr.profile.Kind
	}
	ep := asMap(tr.cfg["endpoint"])
	epPID, _ := strictInt64(ep["server_pid"])
	epTicks, _ := strictInt64(ep["process_start_ticks"])
	if _, err := tr.lock.MarkDirty(tr.store.RunID(), asString(ep["url"]), epPID, epTicks, "initial_idle_unknown", kind); err != nil {
		tr.code, tr.reason = 4, safeErrorCode(err, "evidence_io_error")
	}
}

func (tr *trialRun) classifyError(ctx context.Context, err error) (bool, error) {
	var ufe *evidence.UnsupportedFormatError
	if errors.As(err, &ufe) {
		tr.code, tr.reason = 2, "unsupported_format"
		return true, err
	}
	if tr.getSafetyReason() != "" || tr.deadline.Expired() || errors.Is(err, context.Canceled) || ctx.Err() != nil {
		tr.handleCancelled()
		return false, nil
	}
	var (
		pe *evidence.PreflightError
		hl *hostlock.Error
		ce *evidence.ContractError
	)
	if errors.As(err, &pe) || errors.As(err, &hl) || errors.As(err, &ce) {
		if tr.execution != nil && tr.execution.FormalStarted {
			tr.code = 3
		} else {
			tr.code = 2
		}
		tr.reason = safeErrorCode(err, "preflight_blocked")
		return false, nil
	}
	var (
		ev      *evidence.EvidenceError
		pathErr *os.PathError
	)
	if errors.As(err, &ev) || errors.As(err, &pathErr) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		tr.code, tr.reason = 4, safeErrorCode(err, "evidence_io_error")
		return false, nil
	}
	tr.code, tr.reason = 4, "tool_internal_error"
	return false, nil
}

func (tr *trialRun) finalize(stopDeadline func(), cancelRun context.CancelFunc) {
	tr.mu.Lock()
	tr.finalizing = true
	tr.mu.Unlock()
	if stopDeadline != nil {
		stopDeadline()
	}
	if cancelRun != nil {
		cancelRun()
	}
	if tr.safety != nil {
		tr.safety.Close()
	}
	if tr.code == 0 {
		if sr := tr.getSafetyReason(); sr != "" {
			tr.code, tr.reason = 3, sr
		}
	}
	if !tr.endServiceFailed && tr.execution != nil {
		if err := tr.execution.CleanTrial(); err != nil && tr.code == 0 {
			tr.code, tr.reason = 4, safeErrorCode(err, "evidence_io_error")
		}
	}
	var blockIntervalsSummary map[string]any
	if tr.execution != nil {
		blockIntervalsSummary = tr.execution.TakePooledBlockIntervalsSummary()
	}
	tr.code, tr.reason = FinishTrial(FinishTrialParams{
		Store: tr.store, Adapter: tr.adapter, Sampler: tr.sampler, Identity: tr.identity,
		Environment: tr.deps.Environment, Code: tr.code, Reason: tr.reason,
		Lock: tr.lock, Locked: tr.locked, Safety: tr.safety,
		StartedAt: tr.startedAt, AllowedSeconds: tr.allowedSeconds, Single: tr.single,
		BlockIntervalsSummary: blockIntervalsSummary,
	})
}

func (tr *trialRun) buildOutcome() (TrialOutcome, error) {
	td, err := analysis.ReadTrial(tr.store.Dir(), analysis.ReadTrialOptions{AllowUnsealed: false})
	if tr.opts.WorkspaceDB != nil {
		tr.sealWorkspaceRun(td)
	}
	if tr.single {
		var summary map[string]any
		if err != nil {
			tr.code, tr.reason, summary = 4, safeErrorCode(err, "evidence_reconstruction_failed"), nil
		} else {
			summary = td.Summary
		}
		if tr.code == 0 && tr.execution != nil && tr.execution.Unscorable {
			tr.code, tr.reason = 3, "unscorable_case"
		}
		return TrialOutcome{
			Code: tr.code, RunID: tr.store.RunID(), Path: tr.store.Dir(),
			Summary: summary, Reason: tr.reason, Observation: ObservationManifest(tr.adapter), Trial: td,
		}, nil
	}
	if err != nil {
		return TrialOutcome{}, err
	}
	if tr.code == 0 && tr.execution != nil && tr.execution.Unscorable {
		tr.code = 3
	}
	return TrialOutcome{
		Code: tr.code, RunID: tr.store.RunID(), Path: tr.store.Dir(),
		Summary: td.Summary, Reason: tr.reason, Observation: ObservationManifest(tr.adapter), Trial: td,
	}, nil
}

func (tr *trialRun) execute(ctx context.Context) (TrialOutcome, error) {
	trialCtx, stopDeadline := tr.deadline.Start(ctx)
	runCtx, cancelRun := context.WithCancel(trialCtx)
	tr.mu.Lock()
	tr.cancelTrial = cancelRun
	tr.mu.Unlock()

	var rethrowErr error
	func() {
		defer tr.finalize(stopDeadline, cancelRun)
		err := tr.enterLockAndAdmit()
		if err == nil {
			tr.beginWorkspaceRun(ctx)
			err = tr.setupPreflightAndSafety(runCtx)
		}
		var budgets, workload map[string]any
		if err == nil {
			budgets, workload, err = tr.prepareAdapterAndBudgets(runCtx)
		}
		if err == nil {
			err = tr.executeWorkload(runCtx, budgets, workload)
		}
		if err != nil {
			if rethrow, rErr := tr.classifyError(ctx, err); rethrow {
				rethrowErr = rErr
			}
		}
	}()
	if rethrowErr != nil {
		return TrialOutcome{}, rethrowErr
	}
	return tr.buildOutcome()
}
