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

var validBatchStates = map[string]bool{
	"finished": true, "resumed_subset": true, "awaiting_handoff": true, "resume_required": true,
	"duration_requires_new_window": true, "budget_exhausted": true, "capacity_scan_stopped": true,
	"comparison_history_stopped": true, "interrupted": true, "blocked": true, "error": true,
}

// BatchRunOptions configures ExecuteBatchRun for both `run --plan` and `resume --from-run`.
type BatchRunOptions struct {
	PlanDir             string
	OutputRoot          string
	ResumeFrom          string
	Workload            string
	EndpointURL         string
	ServerPID           *int
	APIKeyEnv           string
	ServiceBinding      string
	HandoffNote         string
	Diagnostic          bool
	RecoveryConfirm     bool
	RecoveryToken       string
	RecoveryNote        string
	LiveEvents          *evidence.LiveEventEmitter
	LockPath            string
	StatePath           string
	EngineLogPath       string
	WorkspaceDB         *store.WorkspaceDB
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

// BatchOutcome holds the domain outcome of one fixed-plan batch step.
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

// ExecuteBatchRun executes `inferyard run --plan` or `inferyard resume --from-run`.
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

	sourceID := opts.SourceIdentity
	if sourceID == "" {
		sourceID = defaultToolSourceID()
	}
	state, err := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{
		PlanDir: opts.PlanDir, OutputRoot: opts.OutputRoot, ResumeFrom: opts.ResumeFrom,
		Diagnostic: opts.Diagnostic, SourceIdentity: sourceID,
	})
	if err != nil {
		return BatchOutcome{}, err
	}
	if err := requireExecutionSupport(state.Plan, state.Workloads); err != nil {
		return BatchOutcome{}, err
	}
	if runtime.GOOS == "windows" && opts.AdapterFactory == nil && opts.PreflightFn == nil && opts.SamplerFactory == nil {
		for _, item := range state.Workloads {
			if !slices.Contains(adapters.WindowsBatchAdapters, asString(asMap(item.Config["engine"])["adapter"])) {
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

	batchID, batchStatus := filepath.Base(state.Root), "error"
	if opts.WorkspaceDB != nil {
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
		rec := store.BatchRecord{
			BatchID: batchID, BatchPath: batchPath, Kind: batchKind, PlanSHA256: planSHA,
			ModelName: asString(asMap(bound.Config["model"])["display_name"]),
			EngineName: asString(asMap(bound.Config["engine"])["adapter"]),
		}
		updateBatch := func(status string) {
			rec.Status = status
			switch status {
			case "finished", "error", "interrupted", "blocked", "budget_exhausted":
				rec.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
			}
			bCtx, bCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = opts.WorkspaceDB.UpsertBatch(bCtx, rec)
			bCancel()
		}
		updateBatch("running")
		defer func() { updateBatch(batchStatus) }()
	}

	recConfirm, recToken, recNote := opts.RecoveryConfirm, opts.RecoveryToken, opts.RecoveryNote
	for _, trial := range decision.SelectedTrials {
		wall, bErr := RemainingBudget(state.Plan, hist)
		if bErr != nil {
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
			WallBudgetSeconds: &wall, ScoringContext: scoringCtx, SourceIdentity: sourceID,
			LiveEvents: live, EngineLogPath: opts.EngineLogPath, WorkspaceDB: opts.WorkspaceDB, BatchID: batchID,
		})
		if runErr != nil {
			return BatchOutcome{}, runErr
		}
		hist.Runs = append(hist.Runs, &analysis.BatchRun{Path: outcome.Path, Trial: outcome.Trial})
		live.Emit("batch_trial_sealed", map[string]any{"kind": "batch_trial_sealed", "trial_id": trialID, "completed": len(hist.Runs)})
		scoringPartial := outcome.Code == 3 && asBool(outcome.Summary["scope_complete"]) &&
			asString(outcome.Summary["stop_reason"]) == "plan_finished" &&
			outcome.Trial != nil && hasUnscorableRequest(outcome.Trial.Requests)
		if outcome.Code != 0 && !scoringPartial {
			st := "error"
			if outcome.Code == 130 {
				st = "interrupted"
			} else if outcome.Code == 2 {
				st = "blocked"
			}
			batchStatus = st
			return BatchOutcome{Code: outcome.Code, Root: state.Root, Plan: state.Plan, Runs: hist.Runs, State: st, Stderr: stderrBuf.String()}, nil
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
	return BatchOutcome{Code: code, Root: state.Root, Plan: state.Plan, Runs: hist.Runs, State: status, NextTrial: pending, Stderr: stderrBuf.String()}, nil
}

func bindBatchWorkload(ctx context.Context, state *BatchState, decision NextTrialDecision, opts BatchRunOptions, isResume bool) (*config.LoadedConfig, map[string]any, *analysis.BatchRun, error) {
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
		copied := *base
		copied.Config = cfgCopy
		base = &copied
	}
	bound, binding, err := BindService(ctx, base, ServiceBindOptions{
		EndpointURL: opts.EndpointURL, ServerPID: opts.ServerPID, APIKeyEnv: opts.APIKeyEnv,
		ServiceBindingPath: opts.ServiceBinding, ProcessStartTicks: opts.ProcessStartTicksFn,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	if decision.PreviousRun != nil {
		transition, tErr := ValidateServiceTransition(decision.PreviousRun.Trial, bound.Config, opts.ProcessStartTicksFn, "handoff_requires_new_service_process", decision.SameWorkload)
		if tErr != nil {
			return nil, nil, nil, tErr
		}
		warmup, _ := strictInt64(asMap(bound.Config["execution"])["warmup_count"])
		var prevDrain any
		if len(decision.PreviousRun.Trial.ServiceDrain) > 0 {
			prevDrain = decision.PreviousRun.Trial.ServiceDrain
		}
		binding["transition"], binding["cache_state"], binding["warmup_count"], binding["previous_drain"] = transition, "unknown", warmup, prevDrain
		binding["previous_run_id"] = decision.PreviousRun.Trial.Run["run_id"]
	} else {
		binding["previous_run_id"] = nil
	}
	binding["workload_id"] = workloadID
	if opts.HandoffNote != "" {
		binding["note"] = opts.HandoffNote
	} else {
		binding["note"] = nil
	}
	return bound, binding, source, nil
}

func latestWorkloadTrial(plan map[string]any, runs []*analysis.BatchRun, workloadID string) *analysis.TrialData {
	for i := len(runs) - 1; i >= 0; i-- {
		if r := runs[i]; r != nil && r.Trial != nil {
			tid := asString(r.Trial.Run["trial_id"])
			for _, t := range asMapSlice(plan["trials"]) {
				if asString(t["trial_id"]) == tid && asString(t["workload_id"]) == workloadID {
					return r.Trial
				}
			}
		}
	}
	return nil
}

func hasUnscorableRequest(reqs []map[string]any) bool {
	for _, req := range reqs {
		if asString(req["quality_state"]) == "unscorable" || asString(asMap(req["score"])["quality_state"]) == "unscorable" {
			return true
		}
	}
	return false
}

func formatBatchRunResult(outcome BatchOutcome) (RunResult, error) {
	if !validBatchStates[outcome.State] {
		return RunResult{}, evidence.NewEvidenceError("invalid_batch_state")
	}
	trials := make([]*analysis.TrialData, 0, len(outcome.Runs))
	runPaths := make([]string, 0, len(outcome.Runs))
	for _, r := range outcome.Runs {
		if r != nil && r.Trial != nil {
			trials = append(trials, r.Trial)
			runPaths = append(runPaths, r.Path)
		}
	}
	progress, err := analysis.PlanProgress(outcome.Plan, trials)
	if err != nil {
		return RunResult{}, err
	}
	complete := len(progress) > 0
	for _, t := range progress {
		if asString(t["status"]) != "complete" {
			complete = false
			break
		}
	}
	code := outcome.Code
	if code == 0 {
		for _, td := range trials {
			if hasUnscorableRequest(td.Requests) {
				code = 3
				break
			}
		}
	}
	rem, err := RemainingBudget(outcome.Plan, PlanHistory{Root: outcome.Root, Runs: outcome.Runs})
	if err != nil {
		return RunResult{}, err
	}
	details := map[string]any{
		"plan_sha256": outcome.Plan["plan_sha256"], "trials": progress,
		"remaining_wall_budget_seconds": rem, "next_trial": outcome.NextTrial,
		"runs": runPaths, "last_stop_reason": nil,
	}
	if asString(asMap(outcome.Plan["experiment"])["profile"]) == "context-speed.v1" {
		details["next_results_command"] = []string{"inferyard", "speed-results", "--batch", outcome.Root}
	} else {
		rep, rErr := analysis.ComputeRepetitionMetrics(outcome.Plan, trials)
		if rErr != nil {
			return RunResult{}, rErr
		}
		details["repetition_metrics"] = rep
	}
	var runIDPtr *string
	if len(outcome.Runs) > 0 {
		if latest := outcome.Runs[len(outcome.Runs)-1]; latest != nil && latest.Trial != nil {
			details["last_stop_reason"] = latest.Trial.Summary["stop_reason"]
			for k, v := range backendDetailsFromRunDir(latest.Path) {
				details[k] = v
			}
			if rid := asString(latest.Trial.Run["run_id"]); rid != "" {
				runIDPtr = &rid
			}
		}
	}
	if outcome.ComparisonStop != nil {
		details["comparison_stop"] = outcome.ComparisonStop
	}
	rootCopy, completeness, lims := outcome.Root, "incomplete", []string{"experiment_incomplete"}
	if complete {
		completeness, lims = "complete", []string{}
	}
	return RunResult{
		ExitCode: code, Status: outcome.State, Completeness: completeness,
		RunID: runIDPtr, EvidenceDir: &rootCopy, Limitations: lims, Details: details, Stderr: outcome.Stderr,
	}, nil
}
