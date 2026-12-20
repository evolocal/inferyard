package runtime

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

// BatchRunOptions configures ExecuteBatchRun for both `run --plan` and `resume --from-run`.
type BatchRunOptions struct {
	PlanDir         string
	OutputRoot      string
	ResumeFrom      string
	Workload        string
	EndpointURL     string
	ServerPID       *int
	APIKeyEnv       string
	ServiceBinding  string
	HandoffNote     string
	Diagnostic      bool
	RecoveryConfirm bool
	RecoveryToken   string
	RecoveryNote    string
	LiveEvents      *evidence.LiveEventEmitter
	LockPath        string
	StatePath       string
	EngineLogPath   string
	WorkspaceDB     *store.WorkspaceDB

	// Optional test hooks / dependency injection.
	AdapterFactory      AdapterFactoryFunc
	SamplerFactory      SamplerFactoryFunc
	PreflightFn         PreflightFunc
	GuardFn             GuardFunc
	EnvironmentFn       EnvironmentFunc
	ScorerFn            ScorerFunc
	ProcessStartTicksFn func(pid int) (int64, error)
	SourceIdentity      string
	Stderr              io.Writer
}

// BatchOutcome holds the domain outcome of one fixed-plan batch step matching batch_runner.py.
type BatchOutcome struct {
	Code           int
	Root           string
	Plan           map[string]any
	Runs           []*analysis.BatchRun
	State          string
	NextTrial      map[string]any
	ComparisonStop map[string]any
	Stderr         string
}

// ExecuteBatchRun executes `inferyard run --plan` or `inferyard resume --from-run`,
// holding hostlock.Lock across the batch step and looping consecutive trials of the active workload.
func ExecuteBatchRun(ctx context.Context, opts BatchRunOptions) RunResult {
	if ctx == nil {
		ctx = context.Background()
	}
	outcome, err := runBatch(ctx, opts)
	if err != nil {
		return mapTopLevelError(err)
	}
	res, err := formatBatchRunResult(outcome)
	if err != nil {
		return mapTopLevelError(err)
	}
	return res
}

func runBatch(ctx context.Context, opts BatchRunOptions) (BatchOutcome, error) {
	scoringCtx := scoring.NewContext()
	isResume := opts.ResumeFrom != ""
	var stderrBuf bytes.Buffer
	stderrWriter := opts.Stderr
	if stderrWriter == nil {
		stderrWriter = &stderrBuf
	}

	lock, err := acquireHostLock(opts.LockPath, opts.StatePath)
	if err != nil {
		return BatchOutcome{}, err
	}
	defer func() { _ = lock.Release() }()

	invocationSourceID := opts.SourceIdentity
	if invocationSourceID == "" {
		invocationSourceID = defaultToolSourceID()
	}
	state, err := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{
		PlanDir: opts.PlanDir, OutputRoot: opts.OutputRoot, ResumeFrom: opts.ResumeFrom,
		Diagnostic: opts.Diagnostic, SourceIdentity: invocationSourceID,
	})
	if err != nil {
		return BatchOutcome{}, err
	}
	if err := requireExecutionSupport(state.Plan, state.Workloads); err != nil {
		return BatchOutcome{}, err
	}
	hasCustomHooks := opts.AdapterFactory != nil || opts.PreflightFn != nil || opts.SamplerFactory != nil
	if runtime.GOOS == "windows" && !hasCustomHooks {
		for _, item := range state.Workloads {
			adapterID := asString(asMap(item.Config["engine"])["adapter"])
			if !slices.Contains(adapters.WindowsBatchAdapters, adapterID) {
				return BatchOutcome{}, &evidence.PreflightError{Code: "windows_phase2_live_not_supported"}
			}
		}
	}

	hist, err := LoadPlanHistory(state)
	if err != nil {
		return BatchOutcome{}, err
	}
	decision, err := NextTrialSelection(state.Plan, hist, HandoffOptions{
		Resume: isResume, FromRun: opts.ResumeFrom, WorkloadID: opts.Workload,
		EndpointURL: opts.EndpointURL, ServerPID: opts.ServerPID, APIKeyEnv: opts.APIKeyEnv,
		ServiceBindingPath: opts.ServiceBinding, HandoffNote: opts.HandoffNote, Workloads: state.Workloads,
	})
	if err != nil {
		return BatchOutcome{}, err
	}
	if decision.State != "ready" {
		return BatchOutcome{
			Code: decision.ExitCode, Root: state.Root, Plan: state.Plan, Runs: hist.Runs,
			State: decision.State, NextTrial: decision.NextTrialPayload,
			ComparisonStop: decision.ComparisonStop, Stderr: stderrBuf.String(),
		}, nil
	}

	bound, binding, source, err := bindBatchWorkload(ctx, state, decision, opts, isResume)
	if err != nil {
		return BatchOutcome{}, err
	}
	deps := &TrialDependencies{
		Preflight: opts.PreflightFn, Adapter: opts.AdapterFactory, Sampler: opts.SamplerFactory,
		Guard: opts.GuardFn, Scorer: opts.ScorerFn, Environment: opts.EnvironmentFn,
		ProcessStartTicks: opts.ProcessStartTicksFn, LockPath: opts.LockPath,
		StatePath: opts.StatePath, ClockNS: adapters.MonotonicNS,
	}
	live := opts.LiveEvents
	if live == nil {
		live = evidence.NewLiveEventEmitter(nil)
	}

	batchID := filepath.Base(state.Root)
	batchPath := state.Root
	if resolvedRoot, rErr := filepath.EvalSymlinks(state.Root); rErr == nil {
		batchPath = filepath.Clean(resolvedRoot)
	}
	planSHA := asString(state.Plan["plan_sha256"])
	if planSHA == "" {
		if rawPlan, mErr := canonicaljson.MarshalCompact(state.Plan); mErr == nil {
			planSHA = evidence.SHA256Bytes(rawPlan)
		}
	}
	batchKind := "benchmark"
	if asString(asMap(state.Plan["experiment"])["profile"]) == "context-speed.v1" {
		batchKind = "context_speed"
	}
	modelName := asString(asMap(bound.Config["model"])["display_name"])
	engineName := asString(asMap(bound.Config["engine"])["adapter"])
	batchStatus := "error"
	updateBatch := func(status string) {
		if opts.WorkspaceDB == nil {
			return
		}
		finishedAt := ""
		switch status {
		case "finished", "error", "interrupted", "blocked", "budget_exhausted":
			finishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
		bCtx, bCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = opts.WorkspaceDB.UpsertBatch(bCtx, store.BatchRecord{
			BatchID:    batchID,
			BatchPath:  batchPath,
			Kind:       batchKind,
			PlanSHA256: planSHA,
			ModelName:  modelName,
			EngineName: engineName,
			Status:     status,
			FinishedAt: finishedAt,
		})
		bCancel()
	}
	if opts.WorkspaceDB != nil {
		updateBatch("running")
		defer func() {
			updateBatch(batchStatus)
		}()
	}

	recConfirm, recToken, recNote := opts.RecoveryConfirm, opts.RecoveryToken, opts.RecoveryNote
	for _, trial := range decision.SelectedTrials {
		wall, bErr := RemainingBudget(state.Plan, hist)
		if bErr != nil {
			batchStatus = "error"
			return BatchOutcome{}, bErr
		}
		if wall <= 0 {
			batchStatus = "budget_exhausted"
			return BatchOutcome{
				Code: 3, Root: state.Root, Plan: state.Plan, Runs: hist.Runs,
				State: "budget_exhausted", NextTrial: trial, Stderr: stderrBuf.String(),
			}, nil
		}
		var parent *analysis.TrialData
		if isResume && source != nil {
			parent = source.Trial
		} else {
			parent = latestWorkloadTrial(state.Plan, hist.Runs, decision.WorkloadID)
		}
		trialID := asString(trial["trial_id"])
		repIdx, _ := strictInt64(trial["repeat_index"])
		_, _ = fmt.Fprintf(stderrWriter, "trial %d: %s\n", repIdx+1, trialID)

		outcome, runErr := RunTrial(ctx, TrialOptions{
			Plan: state.Plan, TrialID: trialID, Loaded: bound, OutputRoot: state.RunsDir,
			Parent: parent, ResumeCaseIDs: decision.ResumeCaseIDs, Diagnostic: state.Diagnostic,
			RecoveryConfirm: recConfirm, RecoveryToken: recToken, RecoveryNote: recNote,
			Dependencies: deps, HostLock: lock, ServiceBinding: binding,
			WallBudgetSeconds: &wall, ScoringContext: scoringCtx,
			SourceIdentity: invocationSourceID, LiveEvents: live,
			EngineLogPath: opts.EngineLogPath,
			WorkspaceDB:   opts.WorkspaceDB,
			BatchID:       batchID,
		})
		if runErr != nil {
			batchStatus = "error"
			return BatchOutcome{}, runErr
		}
		hist.Runs = append(hist.Runs, &analysis.BatchRun{Path: outcome.Path, Trial: outcome.Trial})
		live.Emit("batch_trial_sealed", map[string]any{
			"kind": "batch_trial_sealed", "trial_id": trialID, "completed": len(hist.Runs),
		})
		scoringPartial := outcome.Code == 3 &&
			asBool(outcome.Summary["scope_complete"]) &&
			asString(outcome.Summary["stop_reason"]) == "plan_finished" &&
			outcome.Trial != nil &&
			hasUnscorableRequest(outcome.Trial.Requests)
		if outcome.Code != 0 && !scoringPartial {
			st := "error"
			switch outcome.Code {
			case 130:
				st = "interrupted"
			case 2:
				st = "blocked"
			}
			batchStatus = st
			return BatchOutcome{
				Code: outcome.Code, Root: state.Root, Plan: state.Plan, Runs: hist.Runs,
				State: st, Stderr: stderrBuf.String(),
			}, nil
		}
		recConfirm, recToken, recNote = false, "", ""
	}

	pending, _ := nextPendingTrial(state.Plan, hist.Runs)
	status, code := "awaiting_handoff", 3
	if pending == nil {
		status, code = "finished", 0
	} else if isResume {
		status, code = "resumed_subset", 0
	}
	batchStatus = status
	return BatchOutcome{
		Code: code, Root: state.Root, Plan: state.Plan, Runs: hist.Runs,
		State: status, NextTrial: pending, Stderr: stderrBuf.String(),
	}, nil
}

func bindBatchWorkload(
	ctx context.Context,
	state *BatchState,
	decision NextTrialDecision,
	opts BatchRunOptions,
	isResume bool,
) (*config.LoadedConfig, map[string]any, *analysis.BatchRun, error) {
	workloadID := decision.WorkloadID
	base := state.Workloads[workloadID]
	var source *analysis.BatchRun
	if isResume {
		source = decision.InterruptedRun
	}
	if source != nil || decision.SameWorkload {
		refRun := source
		if refRun == nil {
			refRun = decision.PreviousRun
		}
		cfgCopy := compactCopyMap(refRun.Trial.Config)
		cfgCopy["bundle"] = deepCopyAny(base.Config["bundle"])
		if err := config.ValidateRuntimeConfig(cfgCopy); err != nil {
			return nil, nil, nil, err
		}
		copiedLoaded := *base
		copiedLoaded.Config = cfgCopy
		base = &copiedLoaded
	}
	bound, binding, err := BindService(ctx, base, ServiceBindOptions{
		EndpointURL: opts.EndpointURL, ServerPID: opts.ServerPID, APIKeyEnv: opts.APIKeyEnv,
		ServiceBindingPath: opts.ServiceBinding, ProcessStartTicks: opts.ProcessStartTicksFn,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	if decision.PreviousRun != nil {
		transition, tErr := ValidateServiceTransition(
			decision.PreviousRun.Trial, bound.Config, opts.ProcessStartTicksFn,
			"handoff_requires_new_service_process", decision.SameWorkload,
		)
		if tErr != nil {
			return nil, nil, nil, tErr
		}
		warmup, _ := strictInt64(asMap(bound.Config["execution"])["warmup_count"])
		var prevDrain any
		if len(decision.PreviousRun.Trial.ServiceDrain) > 0 {
			prevDrain = decision.PreviousRun.Trial.ServiceDrain
		}
		binding["transition"] = transition
		binding["cache_state"] = "unknown"
		binding["warmup_count"] = warmup
		binding["previous_drain"] = prevDrain
	}
	binding["workload_id"] = workloadID
	if opts.HandoffNote != "" {
		binding["note"] = opts.HandoffNote
	} else {
		binding["note"] = nil
	}
	if decision.PreviousRun != nil {
		binding["previous_run_id"] = decision.PreviousRun.Trial.Run["run_id"]
	} else {
		binding["previous_run_id"] = nil
	}
	return bound, binding, source, nil
}
