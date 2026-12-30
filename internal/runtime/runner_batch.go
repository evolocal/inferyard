package runtime

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	stdruntime "runtime"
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

func runBatch(ctx context.Context, opts BatchRunOptions) (batchOutcome, error) {
	scoringCtx, isResume := scoring.NewContext(), opts.ResumeFrom != ""
	var stderrBuf bytes.Buffer
	stderrWriter := pick(opts.Stderr != nil, opts.Stderr, io.Writer(&stderrBuf))
	lock, err := acquireHostLock(opts.LockPath, opts.StatePath)
	if err != nil {
		return batchOutcome{}, err
	}
	batchRootForLog := opts.OutputRoot
	defer func() {
		if relErr := lock.Release(); relErr != nil {
			logRuntimeWarn("runtime_hostlock_release_failed", nil, relErr, "batch_root", batchRootForLog)
		}
	}()
	sourceID := cmp.Or(opts.SourceIdentity, defaultToolSourceID())
	var state *BatchState
	var hist PlanHistory
	var decision NextTrialDecision
	var g errGate
	g.do(func() error {
		state, err = OpenOrCreateBatchStateWithOptions(BatchOpenOptions{opts.PlanDir, opts.OutputRoot, opts.ResumeFrom, sourceID, opts.Diagnostic})
		if err == nil && state != nil {
			batchRootForLog = state.Root
		}
		return err
	})
	g.do(func() error { return requireExecutionSupport(state.Plan, state.Workloads) })
	g.do(func() error {
		if stdruntime.GOOS == "windows" && opts.AdapterFactory == nil && opts.PreflightFn == nil && opts.SamplerFactory == nil {
			for _, item := range state.Workloads {
				if !slices.Contains(adapters.WindowsBatchAdapters, asString(asMap(item.Config["engine"])["adapter"])) {
					return preflightErr("windows_phase2_live_not_supported")
				}
			}
		}
		return nil
	})
	g.do(func() error { hist, err = LoadPlanHistory(state); return err })
	g.do(func() error {
		decision, err = NextTrialSelection(state.Plan, hist, HandoffOptions{isResume, opts.ResumeFrom, opts.Workload, opts.EndpointURL, opts.APIKeyEnv, opts.ServiceBinding, opts.HandoffNote, opts.ServerPID, state.Workloads})
		return err
	})
	if g.err != nil {
		return batchOutcome{}, g.err
	}
	if decision.State != "ready" {
		return batchOutcome{decision.ExitCode, state.Root, decision.State, stderrBuf.String(), state.Plan, decision.NextTrialPayload, decision.ComparisonStop, hist.Runs}, nil
	}
	bound, binding, source, err := bindBatchWorkload(ctx, state, decision, opts, isResume)
	if err != nil {
		return batchOutcome{}, err
	}
	live, batchID, batchStatus := pick(opts.LiveEvents != nil, opts.LiveEvents, evidence.NewLiveEventEmitter(nil)), filepath.Base(state.Root), "error"
	if opts.WorkspaceDB != nil {
		r, rErr := filepath.EvalSymlinks(state.Root)
		rec := store.BatchRecord{
			BatchID: batchID, BatchPath: pick(rErr == nil, filepath.Clean(r), state.Root),
			Kind:       "benchmark",
			PlanSHA256: planDigestOrHash(state.Plan), ModelName: asString(asMap(bound.Config["model"])["display_name"]), EngineName: asString(asMap(bound.Config["engine"])["adapter"]),
		}
		updateBatch := func(status string) {
			rec.Status = status
			if slices.Contains([]string{"finished", "error", "interrupted", "blocked", "budget_exhausted"}, status) {
				rec.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
			}
			bCtx, bCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if uErr := opts.WorkspaceDB.UpsertBatch(bCtx, rec); uErr != nil {
				logRuntimeWarn("runtime_workspace_db_failed", nil, uErr, "op", "upsert_batch", "batch_id", batchID, "status", status)
			}
			bCancel()
		}
		updateBatch("running")
		defer func() { updateBatch(batchStatus) }()
	}
	recConfirm, recToken, recNote := opts.RecoveryConfirm, opts.RecoveryToken, opts.RecoveryNote
	for _, trial := range decision.SelectedTrials {
		wall, bErr := remainingBudget(state.Plan, hist)
		if bErr != nil {
			return batchOutcome{}, bErr
		}
		if wall <= 0 {
			batchStatus = "budget_exhausted"
			return batchOutcome{3, state.Root, "budget_exhausted", stderrBuf.String(), state.Plan, trial, nil, hist.Runs}, nil
		}
		var parent *analysis.TrialData
		if isResume && source != nil {
			parent = source.Trial
		} else {
			for i := len(hist.Runs) - 1; i >= 0; i-- {
				if r := hist.Runs[i]; r != nil && r.Trial != nil && trialWorkloadID(state.Plan, asString(r.Trial.Run["trial_id"])) == decision.WorkloadID {
					parent = r.Trial
					break
				}
			}
		}
		trialID := asString(trial["trial_id"])
		repIdx, _ := strictInt64(trial["repeat_index"])
		if _, wErr := fmt.Fprintf(stderrWriter, "trial %d: %s\n", repIdx+1, trialID); wErr != nil {
			logRuntimeWarn("runtime_stderr_write_failed", nil, wErr, "batch_id", batchID, "trial_id", trialID)
		}
		outcome, runErr := runTrial(ctx, &trialRun{
			plan: state.Plan, trialID: trialID, loaded: bound, outputRoot: state.RunsDir, parent: parent, resumeCaseIDs: decision.ResumeCaseIDs,
			diagnostic: state.Diagnostic, recoveryConfirm: recConfirm, recoveryToken: recToken, recoveryNote: recNote,
			preflightFn: opts.PreflightFn, adapterFactory: opts.AdapterFactory, samplerFactory: opts.SamplerFactory,
			guardFn: opts.GuardFn, scorerFn: opts.ScorerFn, envFn: opts.EnvironmentFn, processStartTicks: opts.ProcessStartTicksFn,
			lockPath: opts.LockPath, statePath: opts.StatePath, clockNS: adapters.MonotonicNS, hostLock: lock,
			serviceBinding: binding, wallBudgetSeconds: &wall, scoringCtx: scoringCtx, sourceID: sourceID,
			liveEvents: live, engineLogPath: opts.EngineLogPath, workspaceDB: opts.WorkspaceDB, batchID: batchID, memoryOverride: opts.MemoryOverride,
		})
		if runErr != nil {
			return batchOutcome{}, runErr
		}
		hist.Runs = append(hist.Runs, &analysis.BatchRun{Path: outcome.path, Trial: outcome.trial})
		live.Emit("batch_trial_sealed", M{"kind": "batch_trial_sealed", "trial_id": trialID, "completed": len(hist.Runs)})
		scoringPartial := outcome.code == 3 && asBool(outcome.summary["scope_complete"]) && asString(outcome.summary["stop_reason"]) == "plan_finished" && outcome.trial != nil && hasUnscorableRequest(outcome.trial.Requests)
		if outcome.code != 0 && !scoringPartial {
			batchStatus = statusFromCode(outcome.code)
			return batchOutcome{outcome.code, state.Root, batchStatus, stderrBuf.String(), state.Plan, nil, nil, hist.Runs}, nil
		}
		recConfirm, recToken, recNote = false, "", ""
	}
	pending, _ := nextPendingTrial(state.Plan, hist.Runs)
	batchStatus = pick(pending == nil, "finished", pick(isResume, "resumed_subset", "awaiting_handoff"))
	return batchOutcome{pick(pending == nil || isResume, 0, 3), state.Root, batchStatus, stderrBuf.String(), state.Plan, pending, nil, hist.Runs}, nil
}

func bindBatchWorkload(ctx context.Context, state *BatchState, decision NextTrialDecision, opts BatchRunOptions, isResume bool) (*config.LoadedConfig, M, *analysis.BatchRun, error) {
	workloadID, base, source := decision.WorkloadID, state.Workloads[decision.WorkloadID], pick(isResume, decision.InterruptedRun, (*analysis.BatchRun)(nil))
	if refRun := pick(source != nil, source, decision.PreviousRun); source != nil || decision.SameWorkload {
		cfgCopy := compactCopyMap(refRun.Trial.Config)
		cfgCopy["bundle"] = deepCopyAny(base.Config["bundle"])
		if err := config.ValidateRuntimeConfig(cfgCopy); err != nil {
			return nil, nil, nil, err
		}
		copied := *base
		copied.Config = cfgCopy
		base = &copied
	}
	bound, binding, err := bindService(ctx, base, serviceBindOptions{opts.EndpointURL, opts.APIKeyEnv, opts.ServiceBinding, opts.ServerPID, opts.ProcessStartTicksFn})
	if err != nil {
		return nil, nil, nil, err
	}
	binding["previous_run_id"], binding["workload_id"], binding["note"] = nil, workloadID, pick[any](opts.HandoffNote != "", opts.HandoffNote, nil)
	if decision.PreviousRun != nil {
		transition, tErr := validateServiceTransition(decision.PreviousRun.Trial, bound.Config, opts.ProcessStartTicksFn, "handoff_requires_new_service_process", decision.SameWorkload)
		if tErr != nil {
			return nil, nil, nil, tErr
		}
		warmup, _ := strictInt64(asMap(bound.Config["execution"])["warmup_count"])
		binding["transition"], binding["cache_state"], binding["warmup_count"] = transition, "unknown", warmup
		binding["previous_drain"], binding["previous_run_id"] = pick[any](len(decision.PreviousRun.Trial.ServiceDrain) > 0, decision.PreviousRun.Trial.ServiceDrain, nil), decision.PreviousRun.Trial.Run["run_id"]
	}
	return bound, binding, source, nil
}

func formatBatchRunResult(o batchOutcome) (RunResult, error) {
	if !validBatchStates[o.state] {
		return RunResult{}, evidence.NewEvidenceError("invalid_batch_state")
	}
	trials, runPaths := make([]*analysis.TrialData, 0, len(o.runs)), make([]string, 0, len(o.runs))
	for _, r := range o.runs {
		if r != nil && r.Trial != nil {
			trials, runPaths = append(trials, r.Trial), append(runPaths, r.Path)
		}
	}
	progress, err1 := analysis.PlanProgress(o.plan, trials)
	rem, err2 := remainingBudget(o.plan, PlanHistory{Root: o.root, Runs: o.runs})
	if err := cmp.Or(err1, err2); err != nil {
		return RunResult{}, err
	}
	complete := len(progress) > 0 && !slices.ContainsFunc(progress, func(t M) bool { return asString(t["status"]) != "complete" })
	code := pick(o.code == 0 && slices.ContainsFunc(trials, func(td *analysis.TrialData) bool { return hasUnscorableRequest(td.Requests) }), 3, o.code)
	details := M{"plan_sha256": o.plan["plan_sha256"], "trials": progress, "remaining_wall_budget_seconds": rem, "next_trial": o.nextTrial, "runs": runPaths, "last_stop_reason": nil}
	if rep, rErr := analysis.ComputeRepetitionMetrics(o.plan, trials); rErr != nil {
		return RunResult{}, rErr
	} else {
		details["repetition_metrics"] = rep
	}
	var runIDPtr *string
	if len(o.runs) > 0 {
		if latest := o.runs[len(o.runs)-1]; latest != nil && latest.Trial != nil {
			details["last_stop_reason"] = latest.Trial.Summary["stop_reason"]
			maps.Copy(details, backendDetailsFromRunDir(latest.Path))
			runIDPtr = strPtrNonEmpty(asString(latest.Trial.Run["run_id"]))
		}
	}
	if o.comparisonStop != nil {
		details["comparison_stop"] = o.comparisonStop
	}
	rootCopy := o.root
	return RunResult{
		ExitCode: code, Status: o.state, Completeness: pick(complete, "complete", "incomplete"),
		RunID: runIDPtr, EvidenceDir: &rootCopy, Limitations: pick(complete, []string{}, []string{"experiment_incomplete"}),
		Details: details, Stderr: o.stderr,
	}, nil
}

func OpenOrCreateBatchStateWithOptions(opts BatchOpenOptions) (*BatchState, error) {
	resume, outputRoot, resolvedResume := opts.ResumeFrom != "", opts.OutputRoot, ""
	if resume {
		res, err := evidence.ResolvePath(opts.ResumeFrom)
		if err != nil {
			return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
		}
		resolvedResume, outputRoot = res, cmp.Or(outputRoot, filepath.Dir(filepath.Dir(res)))
	}
	if outputRoot == "" {
		return nil, preflightErr("batch_output_root_required")
	}
	root, err := evidence.ResolvePath(outputRoot)
	if err != nil {
		return nil, err
	}
	sourcePlan := ""
	if !resume && opts.PlanDir != "" {
		if sourcePlan, err = evidence.ResolvePath(opts.PlanDir); err != nil {
			return nil, err
		}
		if info, sErr := os.Stat(sourcePlan); sErr == nil && info.IsDir() {
			sourcePlan = evidence.JoinRaw(sourcePlan, "plan.json")
		}
	}
	batchFile, err := evidence.LocalFile(root, "batch.json")
	if err != nil {
		return nil, err
	}
	if _, sErr := os.Lstat(batchFile); sErr == nil {
		meta, rErr := evidence.ReadJSONObject(batchFile)
		if rErr != nil || evidence.ValidateBatchEnvelope(meta, "") != nil {
			return nil, evidence.NewEvidenceError("batch_identity_or_tool_changed")
		}
		diag := pick(resume, asBool(meta["diagnostic"]), opts.Diagnostic)
		fp, e1 := evidence.LocalFile(root, "frozen-plan/plan.json")
		frozenDir, e2 := evidence.LocalFile(root, "frozen-plan")
		runsDir, e3 := evidence.LocalFile(root, "runs")
		if err = cmp.Or(e1, e2, e3); err != nil {
			return nil, err
		}
		frozen, err := config.ReadFrozenPlan(fp)
		if err != nil {
			return nil, err
		}
		planSHA := asString(frozen.Plan["plan_sha256"])
		if sv, ok := strictInt64(meta["schema_version"]); !ok || sv != evidence.SchemaVersion || asString(meta["plan_sha256"]) != planSHA || asBool(meta["diagnostic"]) != diag {
			return nil, evidence.NewEvidenceError("batch_identity_or_tool_changed")
		}
		if sourcePlan != "" {
			if src, sErr := config.ReadFrozenPlan(sourcePlan); sErr != nil {
				return nil, sErr
			} else if asString(src.Plan["plan_sha256"]) != planSHA {
				return nil, evidence.NewEvidenceError("batch_plan_mismatch")
			}
		}
		return &BatchState{root, batchFile, frozenDir, runsDir, planSHA, asString(meta["tool_source_sha256"]), resolvedResume, frozen, meta, frozen.Plan, frozen.Workloads, diag}, nil
	} else if !errors.Is(sErr, os.ErrNotExist) {
		return nil, sErr
	}
	if resume {
		return nil, evidence.NewEvidenceError("batch_identity_or_tool_changed")
	}
	return createNewBatch(root, sourcePlan, opts.Diagnostic, cmp.Or(opts.SourceIdentity, defaultToolSourceID()))
}

func createNewBatch(root, sourcePlan string, diagnostic bool, sourceID string) (*BatchState, error) {
	if sourcePlan == "" {
		return nil, evidence.NewEvidenceError("batch_source_plan_required")
	}
	frozen, err := config.ReadFrozenPlan(sourcePlan)
	if err != nil {
		return nil, err
	}
	if entries, rErr := os.ReadDir(root); rErr == nil && len(entries) > 0 {
		return nil, evidence.NewEvidenceError("new_batch_requires_empty_output_directory")
	}
	var g errGate
	g.do(func() error { return os.MkdirAll(root, 0o755) })
	g.do(func() error { root, err = evidence.ResolvePath(root); return err })
	if g.err != nil {
		return nil, g.err
	}
	frozenDir, runsDir := evidence.JoinRaw(root, "frozen-plan"), evidence.JoinRaw(root, "runs")
	artifacts := pick(frozen.Artifacts != nil, maps.Clone(frozen.Artifacts), map[string][]byte{})
	var refs []M
	wls := asMapSlice(asMap(frozen.Plan["experiment"])["workloads"])
	for _, w := range wls {
		refs = append(refs, asMap(w["config"]), asMap(w["bundle"]))
	}
	for _, b := range asMapSlice(frozen.Plan["runtime_bindings"]) {
		refs = append(refs, asMap(b["config"]))
	}
	for _, ref := range refs {
		if rel := asString(ref["path"]); ref != nil && artifacts[rel] == nil {
			_, raw, sErr := config.SourceBytes(filepath.Dir(sourcePlan), ref)
			if sErr != nil {
				return nil, sErr
			}
			artifacts[rel] = raw
		}
	}
	writeAtom := func(dir, rel string, raw []byte) error {
		dst, e := evidence.LocalFile(dir, rel)
		if e == nil {
			if e = os.MkdirAll(filepath.Dir(dst), 0o755); e == nil {
				e = evidence.AtomicBytes(dst, raw)
			}
		}
		return e
	}
	g.do(func() error { return os.Mkdir(frozenDir, 0o755) })
	for rel, raw := range artifacts {
		g.do(func() error { return writeAtom(frozenDir, rel, raw) })
	}
	planSHA := asString(frozen.Plan["plan_sha256"])
	meta := M{"schema_version": int64(evidence.SchemaVersion), "plan_sha256": planSHA, "diagnostic": diagnostic, "tool_source_sha256": sourceID}
	planRaw, err1 := canonicaljson.MarshalCompact(frozen.Plan)
	metaRaw, err2 := canonicaljson.MarshalCompact(meta)
	g.do(func() error { return cmp.Or(err1, err2, evidence.ValidateBatchEnvelope(meta, planSHA)) })
	g.do(func() error { return writeAtom(frozenDir, "plan.json", planRaw) })
	g.do(func() error { return os.Mkdir(runsDir, 0o755) })
	g.do(func() error { return writeAtom(root, "batch.json", metaRaw) })
	if g.err != nil {
		return nil, g.err
	}
	batchFile, _ := evidence.LocalFile(root, "batch.json")
	rebound := make(map[string]*config.LoadedConfig, len(frozen.Workloads))
	for _, b := range asMapSlice(frozen.Plan["runtime_bindings"]) {
		wid := asString(b["workload_id"])
		if src := frozen.Workloads[wid]; src != nil {
			cfgCopy := compactCopyMap(src.Config)
			if bnd := asMap(cfgCopy["bundle"]); bnd != nil {
				bnd["path"] = filepath.Join(frozenDir, filepath.FromSlash(asString(asMap(findByKey(wls, "workload_id", wid)["bundle"])["path"])))
			}
			rebound[wid] = &config.LoadedConfig{Source: filepath.Join(frozenDir, filepath.FromSlash(asString(asMap(b["config"])["path"]))), Config: cfgCopy, Bundle: src.Bundle, SourceData: src.SourceData, SourceMediaType: src.SourceMediaType, SourceMissingReason: src.SourceMissingReason}
		}
	}
	return &BatchState{root, batchFile, frozenDir, runsDir, planSHA, sourceID, "", &config.FrozenPlan{Plan: frozen.Plan, Workloads: rebound, Artifacts: artifacts}, meta, frozen.Plan, rebound, diagnostic}, nil
}

func LoadPlanHistory(state *BatchState) (PlanHistory, error) {
	if state == nil || state.FrozenPlan == nil || state.Plan == nil {
		return PlanHistory{}, evidence.NewEvidenceError("invalid_frozen_plan")
	}
	if !analysis.IsComparisonPlan(state.Plan) {
		res, err := analysis.BatchHistory(context.Background(), state.Root, state.FrozenPlan, analysis.BatchHistoryOptions{})
		return PlanHistory{Root: res.Root, Runs: res.Runs, Diagnostics: res.Diagnostics}, err
	}
	res, err := analysis.HistoryDiagnostics(context.Background(), state.Root, state.FrozenPlan, analysis.BatchHistoryOptions{})
	if err != nil {
		return PlanHistory{}, err
	}
	runMaps := make([]M, len(res.Runs))
	for i, r := range res.Runs {
		runMaps[i] = r.Trial.RawMap()
	}
	stop, err := analysis.ComparisonHistoryStop(state.Plan, runMaps, res.Diagnostics)
	return PlanHistory{Root: res.Root, Runs: res.Runs, Diagnostics: res.Diagnostics, ComparisonStop: stop}, err
}

func remainingBudget(plan M, history PlanHistory) (float64, error) {
	trials := asMapSlice(plan["trials"])
	var spent float64
	for _, r := range history.Runs {
		if r == nil || r.Trial == nil {
			continue
		}
		trial := findByKey(trials, "trial_id", asString(r.Trial.Run["trial_id"]))
		if trial == nil {
			return 0, evidence.NewEvidenceError("batch_run_identity_mismatch")
		}
		ev, err := evidence.LoadTrialEvidence(r.Path, evidence.LoadOptions{AllowUnsealed: true, Projection: true})
		if err != nil {
			return 0, err
		}
		var value M
		if ev.Manifest() != nil {
			if value, err = ev.Observation("execution_budget", "finalizing", ""); err != nil {
				return 0, err
			}
		}
		if value == nil {
			tb, _ := asFloat64(trial["total_budget_seconds"])
			spent += tb
			continue
		}
		secs, secsOK := asFloat64(value["elapsed_seconds"])
		ref, rErr := ev.ObservationRef("execution_budget", "finalizing", "")
		switch {
		case asString(value["run_id"]) != asString(r.Trial.Run["run_id"]) || !secsOK || math.IsNaN(secs) || math.IsInf(secs, 0) || secs < 0:
			return 0, evidence.NewEvidenceError("invalid_execution_budget_evidence")
		case rErr != nil || ref == nil || asMap(ev.Manifest()["files"])[asString(ref["path"])] == nil:
			return 0, evidence.NewEvidenceError("budget_evidence_not_sealed")
		}
		if err = evidence.VerifyReference(r.Path, ref, nil); err != nil {
			return 0, err
		}
		spent += secs
	}
	maxWall, _ := asFloat64(asMap(asMap(plan["experiment"])["budget"])["max_wall_seconds"])
	return max(maxWall-spent, 0), nil
}
