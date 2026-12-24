package runtime

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/osenv"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

type M = map[string]any

const hostLockDirEnv = "INFERYARD_HOST_LOCK_DIR"

var (
	backendLabels = [][2]string{
		{"cuda", "GPU · CUDA"}, {"rocm", "GPU · HIP"}, {"hip", "GPU · HIP"}, {"vulkan", "GPU · Vulkan"},
		{"sycl", "GPU · SYCL"}, {"metal", "GPU · Metal"}, {"gpu", "GPU"}, {"cpu", "CPU"},
	}
	validBatchStates = map[string]bool{
		"finished": true, "resumed_subset": true, "awaiting_handoff": true, "resume_required": true,
		"duration_requires_new_window": true, "budget_exhausted": true, "capacity_scan_stopped": true,
		"comparison_history_stopped": true, "interrupted": true, "blocked": true, "error": true,
	}
	requiredHandoffFlags = []string{"--workload", "--endpoint-url", "--server-pid", "--handoff-note"}
	defaultToolSourceID  = sync.OnceValue(func() string {
		h := sha256.New()
		if info, ok := debug.ReadBuildInfo(); ok && info != nil {
			_, _ = h.Write([]byte(info.Main.Path + "\x00" + info.Main.Version))
			for _, s := range info.Settings {
				if s.Key == "vcs.revision" || s.Key == "vcs.time" || s.Key == "vcs.modified" {
					_, _ = h.Write([]byte("\x00" + s.Key + "=" + s.Value))
				}
			}
		} else {
			_, _ = h.Write([]byte("inferyard-go-runtime"))
		}
		return hex.EncodeToString(h.Sum(nil))
	})
)

type RunResult struct {
	ExitCode                     int
	Status, Completeness, Stderr string
	RunID, EvidenceDir           *string
	Limitations                  []string
	Details                      M
}
type SingleRunOptions struct {
	ConfigPath, OutputRoot, Kind, RecoveryToken, RecoveryNote, RerunFrom string
	EndpointURL, APIKeyEnv, ServiceBinding, HandoffNote                  string
	LockPath, StatePath, EngineLogPath, SourceIdentity                   string
	Loaded                                                               *config.LoadedConfig
	ServerPID                                                            *int
	Diagnostic, RecoveryConfirm                                          bool
	LiveEvents                                                           *evidence.LiveEventEmitter
	WorkspaceDB                                                          *store.WorkspaceDB
	AdapterFactory                                                       AdapterFactoryFunc
	SamplerFactory                                                       SamplerFactoryFunc
	PreflightFn                                                          PreflightFunc
	GuardFn                                                              GuardFunc
	EnvironmentFn                                                        EnvironmentFunc
	ScorerFn                                                             ScorerFunc
	ProcessStartTicksFn                                                  func(pid int) (int64, error)
}
type BatchRunOptions struct {
	PlanDir, OutputRoot, ResumeFrom, Workload, EndpointURL, APIKeyEnv string
	ServiceBinding, HandoffNote, RecoveryToken, RecoveryNote          string
	LockPath, StatePath, EngineLogPath, SourceIdentity                string
	ServerPID                                                         *int
	Diagnostic, RecoveryConfirm                                       bool
	LiveEvents                                                        *evidence.LiveEventEmitter
	WorkspaceDB                                                       *store.WorkspaceDB
	AdapterFactory                                                    AdapterFactoryFunc
	SamplerFactory                                                    SamplerFactoryFunc
	PreflightFn                                                       PreflightFunc
	GuardFn                                                           GuardFunc
	EnvironmentFn                                                     EnvironmentFunc
	ScorerFn                                                          ScorerFunc
	ProcessStartTicksFn                                               func(pid int) (int64, error)
	Stderr                                                            io.Writer
}
type BatchState struct {
	Root, BatchFile, FrozenDir, RunsDir, PlanSHA256, SourceID, ResumeFrom string
	FrozenPlan                                                            *config.FrozenPlan
	Metadata, Plan                                                        M
	Workloads                                                             map[string]*config.LoadedConfig
	Diagnostic                                                            bool
}
type BatchOpenOptions struct {
	PlanDir, OutputRoot, ResumeFrom, SourceIdentity string
	Diagnostic                                      bool
}
type PlanHistory struct {
	Root           string
	Runs           []*analysis.BatchRun
	Diagnostics    []M
	ComparisonStop M
}
type HandoffOptions struct {
	Resume                                                                       bool
	FromRun, WorkloadID, EndpointURL, APIKeyEnv, ServiceBindingPath, HandoffNote string
	ServerPID                                                                    *int
	Workloads                                                                    map[string]*config.LoadedConfig
}
type NextTrialDecision struct {
	ExitCode                                int
	State, WorkloadID                       string
	Trial, ComparisonStop, NextTrialPayload M
	SelectedTrials                          []M
	SameWorkload, FreshProcess              bool
	PreviousRun, InterruptedRun             *analysis.BatchRun
	ResumeCaseIDs                           []string
	RemainingBudgetSeconds                  float64
}
type batchOutcome struct {
	code                            int
	root, state, stderr             string
	plan, nextTrial, comparisonStop M
	runs                            []*analysis.BatchRun
}
type serviceBindOptions struct {
	endpointURL, apiKeyEnv, serviceBindingPath string
	serverPID                                  *int
	processStartTicks                          func(pid int) (int64, error)
}

func ExecuteProbe(ctx context.Context, opts SingleRunOptions) RunResult {
	opts.Kind = "check"
	return ExecuteSingleRun(ctx, opts)
}

func ExecuteSingleRun(ctx context.Context, opts SingleRunOptions) RunResult {
	opts.Kind, ctx = cmp.Or(opts.Kind, "run"), pick(ctx != nil, ctx, context.Background())
	outcome, err := runSingle(ctx, opts)
	if err != nil {
		return mapTopLevelError(err)
	}
	lims := []string{}
	if outcome.reason != "" && outcome.reason != "plan_finished" {
		lims = append(lims, outcome.reason)
	}
	if outcome.summary != nil {
		lims = append(lims, toStringSlice(outcome.summary["limitations"])...)
	}
	details := M{"evidence_only": true, "next_report_command": []string{"inferyard", "report", "--runs", outcome.path, "--out", filepath.Join(filepath.Dir(outcome.path), outcome.runID+"-report")}}
	maps.Copy(details, outcome.observation)
	maps.Copy(details, backendDetailsFromRunDir(outcome.path))
	return RunResult{
		ExitCode: outcome.code, Status: statusFromCode(outcome.code), Completeness: cmp.Or(asString(outcome.summary["completeness"]), "incomplete"),
		RunID: strPtrNonEmpty(outcome.runID), EvidenceDir: strPtrNonEmpty(outcome.path), Limitations: lims, Details: details,
	}
}

func ExecuteBatchRun(ctx context.Context, opts BatchRunOptions) RunResult {
	outcome, err := runBatch(pick(ctx != nil, ctx, context.Background()), opts)
	if err == nil {
		var res RunResult
		if res, err = formatBatchRunResult(outcome); err == nil {
			return res
		}
	}
	return mapTopLevelError(err)
}

func runSingle(ctx context.Context, opts SingleRunOptions) (trialOutcome, error) {
	loaded, parent, parentObs, err := (*config.LoadedConfig)(nil), (*analysis.TrialData)(nil), M(nil), error(nil)
	if opts.RerunFrom != "" {
		loaded, parent, parentObs, err = loadRerun(ctx, opts)
	} else {
		if opts.Loaded != nil {
			cp := *opts.Loaded
			cp.Config, cp.Bundle = compactCopyMap(opts.Loaded.Config), compactCopyMap(opts.Loaded.Bundle)
			loaded = &cp
		} else {
			loaded, err = config.LoadConfigWithBundle(opts.ConfigPath)
		}
		if err == nil && (opts.EndpointURL != "" || opts.ServerPID != nil || opts.ServiceBinding != "" || opts.APIKeyEnv != "") {
			loaded, _, err = bindService(ctx, loaded, serviceBindOptions{opts.EndpointURL, opts.APIKeyEnv, opts.ServiceBinding, opts.ServerPID, opts.ProcessStartTicksFn})
		}
		if err == nil {
			err = setOutputRoot(loaded.Config, opts.OutputRoot)
		}
	}
	if err != nil {
		return trialOutcome{}, err
	}
	cfg, bundle := compactCopyMap(loaded.Config), compactCopyMap(loaded.Bundle)
	if opts.Kind == "run" && bundles.IsContextSpeedBundle(bundle, "") {
		return trialOutcome{}, preflightErr("context_speed_requires_new_plan_and_batch")
	}
	plan, err := config.CompileSinglePlan(cfg, bundle, "")
	if err != nil {
		return trialOutcome{}, err
	}
	trials := asMapSlice(plan["trials"])
	if len(trials) == 0 {
		return trialOutcome{}, evidence.NewEvidenceError("trial_not_in_plan")
	}
	lc := *loaded
	lc.Config, lc.Bundle = cfg, bundle
	allowedSec, _ := asFloat64(asMap(asMap(plan["experiment"])["budget"])["max_wall_seconds"])
	return runTrial(ctx, &trialRun{
		plan: plan, trialID: asString(trials[0]["trial_id"]), loaded: &lc, outputRoot: asString(asMap(cfg["output"])["root"]),
		rerunParent: parent, parentObs: parentObs, diagnostic: opts.Diagnostic, recoveryConfirm: opts.RecoveryConfirm,
		recoveryToken: opts.RecoveryToken, recoveryNote: opts.RecoveryNote, preflightFn: opts.PreflightFn,
		adapterFactory: opts.AdapterFactory, samplerFactory: opts.SamplerFactory, guardFn: opts.GuardFn, scorerFn: opts.ScorerFn,
		envFn: opts.EnvironmentFn, processStartTicks: opts.ProcessStartTicksFn, lockPath: opts.LockPath, statePath: opts.StatePath,
		clockNS: adapters.MonotonicNS, scoringCtx: scoring.NewContext(), sourceID: cmp.Or(opts.SourceIdentity, defaultToolSourceID()),
		liveEvents: opts.LiveEvents, engineLogPath: opts.EngineLogPath, workspaceDB: opts.WorkspaceDB,
		single: true, singleKind: opts.Kind, allowedSeconds: allowedSec,
	})
}

func setOutputRoot(cfg M, outputRoot string) error {
	if outputRoot == "" {
		return nil
	}
	resolved, err := evidence.ResolvePath(outputRoot)
	if err == nil {
		if asMap(cfg["output"]) == nil {
			cfg["output"] = M{}
		}
		asMap(cfg["output"])["root"] = resolved
	}
	return err
}

func applyEndpointRebind(ctx context.Context, cfg M, opts serviceBindOptions, rerun bool) error {
	ep := asMap(cfg["endpoint"])
	ticksFn := pick(opts.processStartTicks != nil, opts.processStartTicks, platforms.ProcessStartTicks)
	if opts.endpointURL != "" {
		ticks, err := mapProcessStartTicks(ticksFn, *opts.serverPID)
		if err != nil {
			return err
		}
		newURL, err := url.Parse(opts.endpointURL)
		oldURL, oldErr := url.Parse(asString(ep["url"]))
		if err != nil || (rerun && (oldErr != nil || newURL.Hostname() == "")) {
			return preflightErr("invalid_endpoint_url")
		}
		port := cmp.Or(newURL.Port(), pick(newURL.Scheme == "https", "443", "80"))
		if eng := asMap(cfg["engine"]); eng != nil {
			args := toStringSlice(eng["startup_args"])
			if rerun {
				eng["startup_args"] = stringSliceToAny(replaceStartupArgsExpected(args, map[string]string{"--host": newURL.Hostname(), "--port": port}, map[string]string{"--host": oldURL.Hostname()}))
			} else {
				eng["startup_args"] = stringSliceToAny(engines.ReplaceStartupArguments(args, map[string]string{"--host": newURL.Hostname(), "--port": port, "-p": cmp.Or(newURL.Port(), "80")}))
			}
		}
		ep["url"], ep["server_pid"], ep["process_start_ticks"] = opts.endpointURL, int64(*opts.serverPID), ticks
	}
	if opts.apiKeyEnv != "" && !rerun {
		ep["api_key_env"] = opts.apiKeyEnv
	}
	if opts.serviceBindingPath != "" {
		if !evidence.IsLocalConfig(cfg) {
			return preflightErr("local_engine_profile_required")
		}
		id, err := config.HashFile(ctx, opts.serviceBindingPath, "")
		if err != nil {
			return err
		}
		binding, _, err := config.ReadBoundJSON(ctx, id.Path, id.SHA256)
		if err != nil {
			return err
		}
		if _, err = evidence.ValidateLocalBinding(binding, cfg); err != nil {
			return err
		}
		ep["binding_path"], ep["binding_sha256"] = id.Path, id.SHA256
		return nil
	}
	return pick(evidence.IsLocalConfig(cfg) && opts.endpointURL != "", preflightErr("local_engine_service_binding_required"), error(nil))
}

func loadRerun(ctx context.Context, opts SingleRunOptions) (*config.LoadedConfig, *analysis.TrialData, M, error) {
	resolvedRoot, parent, err := validateRerunParent(opts.RerunFrom)
	if err != nil {
		return nil, nil, nil, err
	}
	if opts.EndpointURL == "" || opts.ServerPID == nil {
		return nil, nil, nil, preflightErr("service_binding_requires_endpoint_and_pid")
	}
	cfg, bundle, ticksFn := compactCopyMap(parent.Config), compactCopyMap(parent.Bundle), pick(opts.ProcessStartTicksFn != nil, opts.ProcessStartTicksFn, platforms.ProcessStartTicks)
	var parentObs M
	var origSrc *evidence.ConfigurationSource
	var g errGate
	g.do(func() error {
		return applyEndpointRebind(ctx, cfg, serviceBindOptions{opts.EndpointURL, "", opts.ServiceBinding, opts.ServerPID, ticksFn}, true)
	})
	g.do(func() error {
		parentObs, err = buildRerunParentObservation(resolvedRoot, opts.RerunFrom, parent, cfg, ticksFn)
		return err
	})
	g.do(func() error {
		if opts.APIKeyEnv != "" {
			asMap(cfg["endpoint"])["api_key_env"] = opts.APIKeyEnv
		}
		return setOutputRoot(cfg, opts.OutputRoot)
	})
	g.do(func() error { return config.ValidateRuntimeConfig(cfg) })
	g.do(func() error { origSrc, err = parent.Evidence.ConfigurationSource(); return err })
	if g.err != nil {
		return nil, nil, nil, g.err
	}
	return &config.LoadedConfig{Config: cfg, Bundle: bundle, SourceData: origSrc.Data, SourceMediaType: origSrc.MediaType, SourceMissingReason: origSrc.MissingReason}, parent, parentObs, nil
}

func runBatch(ctx context.Context, opts BatchRunOptions) (batchOutcome, error) {
	scoringCtx, isResume := scoring.NewContext(), opts.ResumeFrom != ""
	var stderrBuf bytes.Buffer
	stderrWriter := pick(opts.Stderr != nil, opts.Stderr, io.Writer(&stderrBuf))
	lock, err := acquireHostLock(opts.LockPath, opts.StatePath)
	if err != nil {
		return batchOutcome{}, err
	}
	defer func() { _ = lock.Release() }()
	sourceID := cmp.Or(opts.SourceIdentity, defaultToolSourceID())
	var state *BatchState
	var hist PlanHistory
	var decision NextTrialDecision
	var g errGate
	g.do(func() error {
		state, err = OpenOrCreateBatchStateWithOptions(BatchOpenOptions{opts.PlanDir, opts.OutputRoot, opts.ResumeFrom, sourceID, opts.Diagnostic})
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
			Kind:       pick(asString(asMap(state.Plan["experiment"])["profile"]) == "context-speed.v1", "context_speed", "benchmark"),
			PlanSHA256: planDigestOrHash(state.Plan), ModelName: asString(asMap(bound.Config["model"])["display_name"]), EngineName: asString(asMap(bound.Config["engine"])["adapter"]),
		}
		updateBatch := func(status string) {
			rec.Status = status
			if slices.Contains([]string{"finished", "error", "interrupted", "blocked", "budget_exhausted"}, status) {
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
		_, _ = fmt.Fprintf(stderrWriter, "trial %d: %s\n", repIdx+1, trialID)
		outcome, runErr := runTrial(ctx, &trialRun{
			plan: state.Plan, trialID: trialID, loaded: bound, outputRoot: state.RunsDir, parent: parent, resumeCaseIDs: decision.ResumeCaseIDs,
			diagnostic: state.Diagnostic, recoveryConfirm: recConfirm, recoveryToken: recToken, recoveryNote: recNote,
			preflightFn: opts.PreflightFn, adapterFactory: opts.AdapterFactory, samplerFactory: opts.SamplerFactory,
			guardFn: opts.GuardFn, scorerFn: opts.ScorerFn, envFn: opts.EnvironmentFn, processStartTicks: opts.ProcessStartTicksFn,
			lockPath: opts.LockPath, statePath: opts.StatePath, clockNS: adapters.MonotonicNS, hostLock: lock,
			serviceBinding: binding, wallBudgetSeconds: &wall, scoringCtx: scoringCtx, sourceID: sourceID,
			liveEvents: live, engineLogPath: opts.EngineLogPath, workspaceDB: opts.WorkspaceDB, batchID: batchID,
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
	if asString(asMap(o.plan["experiment"])["profile"]) == "context-speed.v1" {
		details["next_results_command"] = []string{"inferyard", "speed-results", "--batch", o.root}
	} else if rep, rErr := analysis.ComputeRepetitionMetrics(o.plan, trials); rErr != nil {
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

// Batch state, history, budget, binding, and trial selection.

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
		for _, item := range frozen.Workloads {
			if cls, cErr := config.ClassifyVerifiedInputs(frozen.Plan, item.Config, item.Bundle); cErr != nil {
				return nil, cErr
			} else if cls != "" {
				return nil, preflightErr("context_speed_requires_new_plan_and_batch")
			}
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

func bindService(ctx context.Context, loaded *config.LoadedConfig, opts serviceBindOptions) (*config.LoadedConfig, M, error) {
	switch {
	case loaded == nil || loaded.Config == nil:
		return nil, nil, evidence.NewEvidenceError("invalid_config")
	case (opts.endpointURL == "") != (opts.serverPID == nil):
		return nil, nil, preflightErr("service_binding_requires_endpoint_and_pid")
	}
	cfg, original := compactCopyMap(loaded.Config), compactCopyMap(asMap(loaded.Config["endpoint"]))
	if err := applyEndpointRebind(ctx, cfg, opts, false); err != nil {
		return nil, nil, err
	}
	if err := config.ValidateRuntimeConfig(cfg); err != nil {
		return nil, nil, err
	}
	nextLoaded := *loaded
	nextLoaded.Config = cfg
	return &nextLoaded, M{"schema_version": int64(evidence.SchemaVersion), "source": pick(opts.endpointURL != "", "operator_binding", "frozen_configuration"), "previous_endpoint": original, "effective_endpoint": asMap(cfg["endpoint"])}, nil
}

func mapProcessStartTicks(fn func(int) (int64, error), pid int) (int64, error) {
	ticks, err := fn(pid)
	switch {
	case err == nil:
		return ticks, nil
	case errors.Is(err, os.ErrNotExist):
		return 0, preflightErr("service_process_unavailable")
	case isErr[*evidence.PreflightError](err):
		return 0, err
	}
	return 0, &evidence.PreflightError{Code: "service_identity_unreadable", Message: strconv.Itoa(pid) + ": " + err.Error()}
}

func NextTrialSelection(plan M, history PlanHistory, handoff HandoffOptions) (NextTrialDecision, error) {
	if history.ComparisonStop != nil {
		return NextTrialDecision{ExitCode: 3, State: "comparison_history_stopped", ComparisonStop: history.ComparisonStop}, nil
	}
	if asString(asMap(plan["experiment"])["capacity_stop"]) == "first_failed_request" && slices.ContainsFunc(history.Runs, func(r *analysis.BatchRun) bool {
		return r != nil && r.Trial != nil && (asString(r.Trial.Summary["stop_reason"]) != "plan_finished" || slices.ContainsFunc(r.Trial.Requests, func(req M) bool { return asString(req["execution_state"]) != "completed" }))
	}) {
		return NextTrialDecision{ExitCode: 3, State: "capacity_scan_stopped"}, nil
	}
	pending, interrupted := nextPendingTrial(plan, history.Runs)
	if interrupted != nil && interrupted.Trial != nil && interrupted.Trial.Summary != nil {
		if _, hasDur := interrupted.Trial.Summary["duration"]; hasDur {
			return NextTrialDecision{ExitCode: 3, State: "duration_requires_new_window", Trial: pending, InterruptedRun: interrupted, NextTrialPayload: pending}, nil
		}
	}
	isResume := handoff.Resume || handoff.FromRun != ""
	var resumeCases []string
	if isResume {
		source, err := resolveResumeSource(history, handoff.FromRun)
		if err != nil {
			return NextTrialDecision{}, err
		}
		if pending == nil || interrupted == nil || asString(source.Trial.Run["run_id"]) != asString(interrupted.Trial.Run["run_id"]) {
			return NextTrialDecision{}, preflightErr("resume_requires_latest_unfinished_run")
		}
		if resumeCases, err = analysis.ResumeSelection(source.Trial); err != nil {
			return NextTrialDecision{}, err
		}
	} else if pending == nil {
		rem, err := remainingBudget(plan, history)
		return NextTrialDecision{ExitCode: 0, State: "finished", RemainingBudgetSeconds: rem}, err
	} else if interrupted != nil {
		hasNotExec := slices.ContainsFunc(interrupted.Trial.Requests, func(req M) bool { return asString(req["execution_state"]) == "not_executed" })
		return NextTrialDecision{ExitCode: 3, State: pick(hasNotExec, "resume_required", "interrupted"), Trial: pending, InterruptedRun: interrupted, NextTrialPayload: M{"trial_id": pending["trial_id"], "from_run": interrupted.Path}}, nil
	}
	workloadID := asString(pending["workload_id"])
	switch {
	case handoff.WorkloadID != "" && handoff.WorkloadID != workloadID:
		return NextTrialDecision{}, preflightErr("workload_is_not_next_in_frozen_plan")
	case (handoff.EndpointURL == "") != (handoff.ServerPID == nil):
		return NextTrialDecision{}, preflightErr("service_binding_requires_endpoint_and_pid")
	}
	var previous *analysis.BatchRun
	if n := len(history.Runs); n > 0 {
		previous = history.Runs[n-1]
	}
	sameWorkload := previous != nil && previous.Trial != nil && trialWorkloadID(plan, asString(previous.Trial.Run["trial_id"])) == workloadID
	var execCfg M
	if loaded := handoff.Workloads[workloadID]; loaded != nil && loaded.Config != nil {
		execCfg = asMap(loaded.Config["execution"])
	} else if sameWorkload && previous != nil && previous.Trial != nil {
		execCfg = asMap(previous.Trial.Config["execution"])
	}
	freshProcess := asBool(execCfg["require_fresh_process"])
	dec := NextTrialDecision{Trial: pending, WorkloadID: workloadID, SameWorkload: sameWorkload, FreshProcess: freshProcess, PreviousRun: previous}
	if previous != nil && (!sameWorkload || freshProcess) && (handoff.WorkloadID == "" || handoff.HandoffNote == "" || handoff.ServerPID == nil || handoff.EndpointURL == "") {
		dec.ExitCode, dec.State, dec.NextTrialPayload = 3, "awaiting_handoff", M{"trial_id": pending["trial_id"], "workload_id": workloadID, "required": slices.Clone(requiredHandoffFlags)}
		return dec, nil
	}
	dec.SelectedTrials = selectWorkloadTrials(plan, pending, workloadID, isResume, freshProcess)
	rem, err := remainingBudget(plan, history)
	if err != nil {
		return NextTrialDecision{}, err
	}
	if rem <= 0 {
		dec.ExitCode, dec.State, dec.NextTrialPayload = 3, "budget_exhausted", pending
		return dec, nil
	}
	dec.State, dec.InterruptedRun, dec.ResumeCaseIDs, dec.RemainingBudgetSeconds = "ready", interrupted, resumeCases, rem
	return dec, nil
}

func trialWorkloadID(plan M, trialID string) string {
	return asString(findByKey(asMapSlice(plan["trials"]), "trial_id", trialID)["workload_id"])
}

func nextPendingTrial(plan M, runs []*analysis.BatchRun) (M, *analysis.BatchRun) {
	for _, trial := range asMapSlice(plan["trials"]) {
		tid := asString(trial["trial_id"])
		var latest *analysis.BatchRun
		for _, r := range runs {
			if r != nil && r.Trial != nil && asString(r.Trial.Run["trial_id"]) == tid {
				latest = r
			}
		}
		if latest == nil {
			return trial, nil
		}
		_, hasDur := latest.Trial.Summary["duration"]
		sr := asString(latest.Trial.Summary["stop_reason"])
		if (hasDur && !asBool(asMap(latest.Trial.Summary["duration"])["window_completed"])) ||
			slices.ContainsFunc(latest.Trial.Requests, func(req M) bool {
				s := asString(req["execution_state"])
				return s == "not_executed" || (!hasDur && (s == "invalid" || s == "cancelled"))
			}) || (!hasDur && sr != "" && sr != "plan_finished") {
			return trial, latest
		}
	}
	return nil, nil
}

func resolveResumeSource(history PlanHistory, fromRun string) (*analysis.BatchRun, error) {
	return resolveResumeSourceWithEval(history, fromRun, filepath.EvalSymlinks)
}

func resolveResumeSourceWithEval(history PlanHistory, fromRun string, evalFn func(string) (string, error)) (*analysis.BatchRun, error) {
	canon := func(p string) (string, error) {
		resolved, err := evidence.ResolvePath(p)
		if err == nil && evalFn != nil {
			if eval, eErr := evalFn(resolved); eErr == nil {
				return filepath.Clean(eval), nil
			}
		}
		return resolved, err
	}
	resolvedFrom, err := canon(fromRun)
	if fromRun == "" || err != nil {
		return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
	}
	if history.Root != "" {
		if resolvedRuns, rErr := canon(evidence.JoinRaw(history.Root, "runs")); rErr != nil || filepath.Dir(resolvedFrom) != resolvedRuns {
			return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
		}
	}
	for _, r := range history.Runs {
		if r != nil {
			if rp, rErr := canon(r.Path); rErr == nil && rp == resolvedFrom {
				return r, nil
			}
		}
	}
	return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
}

func selectWorkloadTrials(plan, pending M, workloadID string, isResume, freshProcess bool) []M {
	pendingID, trials := asString(pending["trial_id"]), asMapSlice(plan["trials"])
	start := slices.IndexFunc(trials, func(t M) bool { return asString(t["trial_id"]) == pendingID })
	if isResume || start < 0 {
		return []M{pending}
	}
	var selected []M
	for i := start; i < len(trials) && asString(trials[i]["workload_id"]) == workloadID; i++ {
		selected = append(selected, trials[i])
	}
	return pick(len(selected) == 0, []M{pending}, pick(freshProcess && len(selected) > 1, selected[:1], selected))
}

// Host lock, error mapping, and shared helpers.

func ResolveHostStatePath(statePath string) (string, error) {
	if statePath != "" {
		return statePath, nil
	}
	if dir := os.Getenv(hostLockDirEnv); dir != "" {
		return filepath.Join(dir, hostlock.StateFileName), nil
	}
	return hostlock.ResolveDefaultStatePath()
}

func acquireHostLock(lockPath, statePath string) (*hostlock.Lock, error) {
	switch {
	case lockPath != "" && statePath == "":
		statePath = filepath.Join(filepath.Dir(lockPath), hostlock.StateFileName)
	case statePath != "" && lockPath == "":
		lockPath = filepath.Join(filepath.Dir(statePath), hostlock.LockFileName)
	case lockPath == "" && statePath == "":
		if dir := os.Getenv(hostLockDirEnv); dir != "" {
			if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
				if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
					return nil, &evidence.PreflightError{Code: hostlock.ErrCodeLockUnavailable, Message: mkErr.Error()}
				}
			}
			lockPath, statePath = filepath.Join(dir, hostlock.LockFileName), filepath.Join(dir, hostlock.StateFileName)
		} else {
			var err1, err2 error
			lockPath, err1 = hostlock.ResolveDefaultLockPath()
			statePath, err2 = hostlock.ResolveDefaultStatePath()
			if err := cmp.Or(err1, err2); err != nil {
				return nil, err
			}
		}
	}
	return hostlock.Acquire(lockPath, statePath)
}

func markLockDirty(lock *hostlock.Lock, cfg M, runID, reqID, kind string) error {
	u, pid, ticks := endpointProc(cfg)
	_, err := lock.MarkDirty(runID, u, pid, ticks, reqID, kind)
	return err
}

func safeErrorCode(err error, fallback string) string {
	if err == nil {
		return fallback
	}
	if pe, ok := errors.AsType[*evidence.PreflightError](err); ok && pe.Code != "" {
		return pe.Code
	}
	if hl, ok := errors.AsType[*hostlock.Error](err); ok && hl.Code != "" {
		return hl.Code
	}
	if ev, ok := errors.AsType[*evidence.EvidenceError](err); ok && ev.Code != "" {
		return ev.Code
	}
	if ce, ok := errors.AsType[*evidence.ContractError](err); ok && ce.Reason != "" {
		return ce.Reason
	}
	return pick(errors.Is(err, context.Canceled), "user_cancelled", fallback)
}

func mapTopLevelError(err error) RunResult {
	if err == nil {
		return RunResult{Status: "finished", Completeness: "complete", Limitations: []string{}, Details: M{}}
	}
	mk := func(code int, status, lim, stderr string, details M) RunResult {
		return RunResult{ExitCode: code, Status: status, Completeness: "incomplete", Limitations: []string{lim}, Details: firstMap(details, M{}), Stderr: stderr}
	}
	if ufe, ok := errors.AsType[*evidence.UnsupportedFormatError](err); ok {
		return mk(2, "blocked", "unsupported_format", "unsupported_format; use the original project for historical data\n", M{"artifact": ufe.Artifact, "saved_version": ufe.SavedVersion, "supported_versions": pick[any](len(ufe.SupportedLabels) > 0, ufe.SupportedLabels, ufe.SupportedVersions)})
	}
	if ce, ok := errors.AsType[*evidence.ContractError](err); ok {
		return mk(2, "blocked", "invalid_input", redaction.RedactSensitiveText(ce.Error())+"\n", M{"field": ce.Field, "reason": redaction.RedactSensitiveText(ce.Reason)})
	}
	if pe, ok := errors.AsType[*evidence.PreflightError](err); ok {
		lim := cmp.Or(pe.Code, "preflight_blocked")
		return mk(2, "blocked", lim, pick(lim == "windows_phase2_live_not_supported", "Windows live experiments are not supported yet\n", "preflight blocked; verify configuration, identity and service readiness\n"), nil)
	}
	if hl, ok := errors.AsType[*hostlock.Error](err); ok {
		return mk(2, "blocked", cmp.Or(hl.Code, "preflight_blocked"), "preflight blocked; verify configuration, identity and service readiness\n", nil)
	}
	if ev, ok := errors.AsType[*evidence.EvidenceError](err); ok {
		return mk(4, "error", cmp.Or(ev.Code, "evidence_error"), "evidence integrity or storage error\n", nil)
	}
	if errors.Is(err, context.Canceled) {
		return mk(130, "interrupted", "cancelled", "cancelled\n", nil)
	}
	if _, ok := errors.AsType[*os.PathError](err); ok || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return mk(4, "error", "io_error", "local input/output error; check file accessibility\n", nil)
	}
	return mk(4, "error", "tool_internal_error", strings.TrimSpace(redaction.RedactSensitiveText(err.Error()))+"\n", nil)
}

func hasUnscorableRequest(reqs []M) bool {
	return slices.ContainsFunc(reqs, func(req M) bool {
		return asString(req["quality_state"]) == "unscorable" || asString(asMap(req["score"])["quality_state"]) == "unscorable"
	})
}

func backendDetailsFromRunDir(runPath string) M {
	raw, err := os.ReadFile(evidence.JoinRaw(runPath, "inputs.json"))
	var inputs M
	if runPath == "" || err != nil || json.Unmarshal(raw, &inputs) != nil {
		return nil
	}
	cfg := firstMap(asMap(asMap(asMap(inputs["documents"])["config"])["payload"]), asMap(inputs["config"]))
	lower := strings.ToLower(strings.TrimSpace(asString(asMap(cfg["engine"])["backend"])))
	if lower == "" {
		return nil
	}
	for _, exact := range []bool{true, false} {
		if i := slices.IndexFunc(backendLabels, func(it [2]string) bool {
			return (exact && lower == it[0]) || (!exact && strings.Contains(lower, it[0]))
		}); i >= 0 {
			return M{"compute_backend": lower, "compute_backend_label": backendLabels[i][1]}
		}
	}
	return M{"compute_backend": lower, "compute_backend_label": lower}
}

func replaceStartupArgsExpected(args []string, replacements, expected map[string]string) []string {
	res := slices.Clone(args)
	for i, arg := range args {
		opt, inline, hasEq := strings.Cut(arg, "=")
		rep, ok := replacements[opt]
		if !ok || (!hasEq && i+1 >= len(args)) {
			continue
		}
		if exp, hasExp := expected[opt]; hasExp && pick(hasEq, inline, args[min(i+1, len(args)-1)]) != exp {
			continue
		}
		res[pick(hasEq, i, i+1)] = pick(hasEq, opt+"="+rep, rep)
	}
	return res
}

func planDigestOrHash(plan M) string {
	if sha := asString(plan["plan_sha256"]); sha != "" {
		return sha
	}
	if raw, err := canonicaljson.MarshalCompact(plan); err == nil {
		return evidence.SHA256Bytes(raw)
	}
	return ""
}

type errGate struct{ err error }

func (g *errGate) do(fn func() error) {
	if g.err == nil {
		g.err = fn()
	}
}
func (g *errGate) obs(j *evidence.TrialJournal, k, s, id string, v M) {
	if g.err == nil {
		g.err = j.Observe(k, s, id, v)
	}
}
func (g *errGate) ev(j *evidence.TrialJournal, t, p, id string, d M, ns *int64) {
	if g.err == nil {
		g.err = appendJournalEvent(j, t, p, id, d, ns)
	}
}

func findByKey(items []M, key, val string) M {
	if i := slices.IndexFunc(items, func(m M) bool { return asString(m[key]) == val }); i >= 0 {
		return items[i]
	}
	return nil
}
func firstMap(ms ...M) M {
	for _, m := range ms {
		if m != nil {
			return m
		}
	}
	return nil
}
func casesByID(bundle M) map[string]M {
	cases := asMapSlice(bundle["cases"])
	out := make(map[string]M, len(cases))
	for _, c := range cases {
		out[asString(c["case_id"])] = c
	}
	return out
}
func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func preflightErr(code string) error  { return &evidence.PreflightError{Code: code} }
func strPtrNonEmpty(s string) *string { return pick(s != "", &s, (*string)(nil)) }
func asMap(v any) M                   { m, _ := v.(M); return m }
func asString(v any) string           { s, _ := v.(string); return s }
func asBool(v any) bool               { b, _ := v.(bool); return b }
func statusFromCode(code int) string {
	return pick(code == 0, "finished", pick(code == 130, "interrupted", pick(code == 2, "blocked", "error")))
}
func durationFromSeconds(s float64) time.Duration {
	return pick(s > 0, time.Duration(s*float64(time.Second)), time.Duration(0))
}
func isErr[E error](err error) bool { _, ok := errors.AsType[E](err); return ok }
func wrapPreflight(err error, code string) error {
	return pick(isErr[*evidence.PreflightError](err), err, error(&evidence.PreflightError{Code: code, Message: err.Error()}))
}
func endpointProc(cfg M) (string, int64, int64) {
	ep := asMap(cfg["endpoint"])
	pid, _ := strictInt64(ep["server_pid"])
	ticks, _ := strictInt64(ep["process_start_ticks"])
	return asString(ep["url"]), pid, ticks
}
func stringSliceToAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
func strictInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint64:
		return int64(x), x <= math.MaxInt64
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case float64:
		return int64(x), !math.IsNaN(x) && !math.IsInf(x, 0) && x == math.Trunc(x) && x >= math.MinInt64 && x <= math.MaxInt64
	}
	return 0, false
}
func optInt64Ptr(m M, key string) *int64 {
	if v, ok := strictInt64(m[key]); ok {
		return &v
	}
	return nil
}
func asFloat64(v any) (float64, bool) {
	if n, ok := strictInt64(v); ok {
		return float64(n), true
	}
	switch x := v.(type) {
	case float32:
		f := float64(x)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case json.Number:
		f, err := x.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}
func sliceOf[T any](v any) []T {
	if s, ok := v.([]T); ok {
		return slices.Clone(s)
	}
	items, _ := v.([]any)
	out := make([]T, 0, len(items))
	for _, it := range items {
		if x, ok := it.(T); ok {
			out = append(out, x)
		}
	}
	return out
}
func toStringSlice(v any) []string { return sliceOf[string](v) }
func asMapSlice(v any) []M         { return sliceOf[M](v) }
func deepCopyAny(v any) any {
	switch x := v.(type) {
	case M:
		out := make(M, len(x))
		for k, val := range x {
			out[k] = deepCopyAny(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = deepCopyAny(val)
		}
		return out
	case []string:
		return slices.Clone(x)
	case []M:
		out := make([]M, len(x))
		for i, val := range x {
			out[i], _ = deepCopyAny(val).(M)
		}
		return out
	}
	return v
}
func compactCopyMap(m M) M { cp, _ := deepCopyAny(m).(M); return pick(cp != nil, cp, M{}) }
func hasDup(ss []string) bool {
	return len(slices.Compact(slices.Sorted(slices.Values(ss)))) != len(ss)
}

type (
	AdapterFactoryFunc func(cfg M, opts adapters.Options) (adapters.Adapter, error)
	SamplerFactoryFunc func(sink platforms.TrialSamplerSink, cfg M, startEnv M, batch bool) platforms.LiveSampler
	PreflightFunc      func(ctx context.Context, cfg M, opts PreflightOptions) (PreflightResult, error)
	GuardFunc          func(ctx context.Context, cfg M, files []config.FileIdentity) error
	EnvironmentFunc    func(ctx context.Context) (M, error)
	ScorerFunc         func(caseDoc M, answer string, policy M) (M, error)
)

var runtimeToolVersion = embedded.ToolVersion()

type trialOutcome struct {
	code                 int
	runID, path, reason  string
	summary, observation M
	trial                *analysis.TrialData
}

type trialRun struct {
	plan, serviceBinding, parentObs, cfg, bundle, trial, workload, identity, durationProtocol M
	trialID, outputRoot, sourceID, singleKind, batchID, relation, parentRunID                 string
	lockPath, statePath, engineLogPath, recoveryToken, recoveryNote                           string
	cacheProtocol, scorerSHA256, secret, reason, safetyReason                                 string
	loaded                                                                                    *config.LoadedConfig
	parent, rerunParent                                                                       *analysis.TrialData
	resumeCaseIDs, selected                                                                   []string
	diagnostic, recoveryConfirm, single, strictOutput, locked, finalizing                     bool
	defaultPreflight, defaultGuardUsed, defaultEnvUsed, initialGuardChecked                   bool
	preflightLocalBound, preflightPrismBound, idlePending, endServiceFail                     bool
	allowedSeconds                                                                            float64
	wallBudgetSeconds                                                                         *float64
	hostLock, lock                                                                            *hostlock.Lock
	scoringCtx                                                                                *scoring.Context
	liveEvents                                                                                *evidence.LiveEventEmitter
	workspaceDB                                                                               *store.WorkspaceDB
	preflightFn                                                                               PreflightFunc
	adapterFactory                                                                            AdapterFactoryFunc
	samplerFactory                                                                            SamplerFactoryFunc
	guardFn                                                                                   GuardFunc
	scorerFn                                                                                  ScorerFunc
	envFn                                                                                     EnvironmentFunc
	processStartTicks                                                                         func(pid int) (int64, error)
	clockNS                                                                                   func() int64
	nowFn                                                                                     func() time.Time
	store                                                                                     *evidence.TrialJournal
	redactor                                                                                  *redaction.Redactor
	startedAt                                                                                 time.Time
	adapter                                                                                   adapters.Adapter
	sampler                                                                                   platforms.LiveSampler
	execution                                                                                 *trialRequests
	safety                                                                                    *SafetyGuard
	preflightRes                                                                              PreflightResult
	files                                                                                     []config.FileIdentity
	deadline                                                                                  *trialDeadline
	telBuf                                                                                    *telemetryBuffer
	code                                                                                      int
	mu                                                                                        sync.Mutex
	cancelTrial                                                                               context.CancelFunc
}

func runTrial(ctx context.Context, tr *trialRun) (trialOutcome, error) {
	if err := tr.init(); err != nil {
		return trialOutcome{}, err
	}
	return tr.execute(pick(ctx != nil, ctx, context.Background()))
}
func (tr *trialRun) effectiveKind() string {
	return pick(tr.single, cmp.Or(tr.singleKind, "run"), "run")
}

func (tr *trialRun) init() error {
	if tr.loaded == nil || tr.loaded.Config == nil || tr.loaded.Bundle == nil {
		return evidence.NewEvidenceError("invalid_trial_input")
	}
	tr.cfg, tr.bundle = compactCopyMap(tr.loaded.Config), compactCopyMap(tr.loaded.Bundle)
	noCustom := tr.preflightFn == nil && tr.adapterFactory == nil && tr.samplerFactory == nil && tr.guardFn == nil && tr.scorerFn == nil && tr.envFn == nil && tr.processStartTicks == nil
	if !tr.single && stdruntime.GOOS == "windows" && noCustom && !slices.Contains(adapters.WindowsBatchAdapters, asString(asMap(tr.cfg["engine"])["adapter"])) {
		return preflightErr("windows_phase2_live_not_supported")
	}
	tr.defaultPreflight, tr.defaultGuardUsed, tr.defaultEnvUsed = tr.preflightFn == nil, tr.guardFn == nil, tr.envFn == nil
	tr.preflightFn = pick(tr.defaultPreflight, PreflightFunc(StaticPreflight), tr.preflightFn)
	tr.adapterFactory = pick(tr.adapterFactory == nil, AdapterFactoryFunc(adapters.BuildAdapter), tr.adapterFactory)
	if tr.samplerFactory == nil {
		tr.samplerFactory = func(sink platforms.TrialSamplerSink, cfg, startEnv M, batch bool) platforms.LiveSampler {
			opts, name := platforms.LiveSamplerOptions{Sink: sink, Config: cfg, StartEnvironment: startEnv}, asString(asMap(cfg["engine"])["adapter"])
			if name == adapters.KVMemAdapterID || name == adapters.NInferAdapterID || (platforms.ResourceCollectorID("") == "windows-resource.v1" && !batch) {
				return platforms.NewMemorySampler(opts)
			}
			return platforms.NewResourceSampler(opts)
		}
	}
	tr.guardFn = pick(tr.defaultGuardUsed, pick(tr.defaultPreflight, GuardFunc(defaultGuard), GuardFunc(filesOnlyGuard)), tr.guardFn)
	if tr.defaultEnvUsed {
		tr.envFn = func(ctx context.Context) (M, error) { return platforms.EnvironmentSnapshot(ctx, nil) }
	}
	tr.processStartTicks, tr.clockNS = pick(tr.processStartTicks == nil, platforms.ProcessStartTicks, tr.processStartTicks), pick(tr.clockNS == nil, adapters.MonotonicNS, tr.clockNS)
	if tr.rerunParent != nil && (tr.parent != nil || len(tr.resumeCaseIDs) > 0) {
		return evidence.NewEvidenceError("rerun_parent_conflicts_with_trial_parent")
	}
	trial, err := trialFor(tr.plan, tr.trialID)
	var g errGate
	g.err = err
	g.do(func() error { return config.ValidateRuntimeConfig(tr.cfg) })
	g.do(func() error { return config.RequireBundleReview(tr.bundle) })
	if g.err != nil {
		return g.err
	}
	exp := asMap(tr.plan["experiment"])
	workload := findByKey(asMapSlice(exp["workloads"]), "workload_id", asString(trial["workload_id"]))
	switch {
	case workload == nil:
		return evidence.NewEvidenceError("trial_not_in_plan")
	case asString(asMap(workload["protocol"])["kind"]) == "duration" && len(tr.resumeCaseIDs) > 0:
		return evidence.NewEvidenceError("duration_resume_requires_new_window")
	}
	if !tr.single {
		tr.allowedSeconds, _ = asFloat64(trial["total_budget_seconds"])
		if tr.wallBudgetSeconds != nil {
			tr.allowedSeconds = min(tr.allowedSeconds, *tr.wallBudgetSeconds)
		}
		if tr.allowedSeconds <= 0 {
			return preflightErr("experiment_wall_budget_exhausted")
		}
	}
	tr.startedAt = time.Now()
	if keyName := asString(asMap(tr.cfg["endpoint"])["api_key_env"]); keyName != "" {
		if tr.secret = os.Getenv(keyName); tr.secret == "" {
			return preflightErr("credential_reference_unavailable")
		}
	}
	srcData, srcMedia, srcMissing := tr.loaded.SourceData, tr.loaded.SourceMediaType, ""
	switch {
	case srcData == nil:
		srcMedia, srcMissing = "", cmp.Or(tr.loaded.SourceMissingReason, "not_persisted")
	case srcMedia != "application/toml" && srcMedia != "application/json":
		return preflightErr("configuration_source_media_type_invalid")
	case !utf8.Valid(srcData):
		return preflightErr("configuration_source_utf8_invalid")
	}
	g.do(func() error {
		return config.ValidateWorkloadInputs(workload, tr.cfg, tr.bundle, asString(exp["profile"]))
	})
	g.do(func() error {
		tr.selected, err = validateTrialSelection(tr.plan, trial, tr.bundle, tr.trialID, tr.resumeCaseIDs, tr.parent)
		return err
	})
	g.do(func() error {
		tr.redactor = redaction.NewRedactor(tr.secret)
		return pick(tr.redactor.ContainsSecret(tr.cfg) || tr.redactor.ContainsSecret(tr.bundle), error(evidence.NewEvidenceError("sensitive_frozen_input")), nil)
	})
	g.do(func() error {
		tr.scorerSHA256, err = pick(tr.scoringCtx != nil, tr.scoringCtx, scoring.NewContext()).Identity("")
		return err
	})
	if g.err != nil {
		return g.err
	}
	ancestor := pick(tr.parent != nil, tr.parent, tr.rerunParent)
	tr.relation = pick(tr.rerunParent != nil, "rerun", pick(len(tr.resumeCaseIDs) > 0, "resume", pick(tr.parent != nil, "repeat", "initial")))
	var parentRunID, parentEventsSHA any
	if ancestor != nil {
		tr.parentRunID = asString(ancestor.Run["run_id"])
		parentRunID, parentEventsSHA = ancestor.Run["run_id"], pick[any](ancestor.HasEventsSHA256, ancestor.EventsSHA256, nil)
	}
	tr.store, err = evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		OutputRoot: tr.outputRoot,
		RunMeta: M{
			"kind": cmp.Or(tr.singleKind, "run"), "execution_mode": pick(tr.single, "single", "experiment"), "origin": "measured",
			"schema_version": int64(evidence.SchemaVersion), "experiment_id": exp["experiment_id"], "trial_id": tr.trialID, "plan_sha256": tr.plan["plan_sha256"],
			"parent_run_id": parentRunID, "relation": tr.relation, "tool_version": runtimeToolVersion,
			"tool_source_sha256": cmp.Or(tr.sourceID, defaultToolSourceID()), "definition_versions": exp["definition_versions"],
			"resumed_case_ids": stringSliceToAny(tr.resumeCaseIDs), "diagnostic": tr.diagnostic,
		},
		Plan:      tr.plan,
		Selection: M{"schema_version": int64(evidence.SchemaVersion), "trial_id": tr.trialID, "case_ids": stringSliceToAny(tr.selected), "scorer_sha256": tr.scorerSHA256, "parent_events_sha256": parentEventsSHA},
		Config:    tr.cfg, Bundle: tr.bundle, ConfigSourceBytes: srcData, ConfigSourceMediaType: srcMedia, ConfigSourceMissingReason: srcMissing,
		Redactor: tr.redactor, LiveEvents: tr.liveEvents, MonotonicNS: tr.clockNS,
	})
	if err != nil {
		return err
	}
	if tr.rerunParent != nil && tr.parentObs != nil {
		if err = tr.store.Observe("parent", "prepare", "", tr.parentObs); err != nil {
			_ = tr.store.Close()
			return err
		}
	}
	tr.trial, tr.workload, tr.strictOutput, tr.cacheProtocol = trial, workload, evidence.FixedOutputEnabled(workload), asString(workload["cache_protocol"])
	if proto := asMap(workload["protocol"]); asString(proto["kind"]) == "duration" {
		tr.durationProtocol = proto
	}
	tr.identity, tr.reason, tr.deadline = M{}, "plan_finished", newTrialDeadline(tr.startedAt, tr.allowedSeconds, tr.single, tr.nowFn)
	return nil
}

func (tr *trialRun) checkFilesAndService(ctx context.Context, cfg M, files []config.FileIdentity, periodic, service bool) error {
	if tr.adapter != nil && tr.adapter.Origin() != "" {
		cfg = compactCopyMap(cfg)
		if ep := asMap(cfg["endpoint"]); ep != nil {
			ep["url"] = tr.adapter.Origin()
		}
	}
	runGuard := func() error { return pick(service, tr.guardFn, GuardFunc(filesOnlyGuard))(ctx, cfg, files) }
	if tr.single {
		if err := tr.deadline.Check(); err != nil {
			return err
		}
		if !evidence.IsLocalConfig(cfg) {
			if err := runGuard(); err != nil {
				return err
			}
			return tr.deadline.Check()
		}
	}
	if tr.safety == nil {
		budget := asMap(asMap(tr.plan["experiment"])["budget"])
		minDisk, _ := strictInt64(budget["min_disk_bytes"])
		minMem, _ := strictInt64(budget["min_available_memory_bytes"])
		if err := checkDiskMemBudget(ctx, tr.store.Dir(), minDisk, minMem, platforms.DiskFreeBytes, defaultMemAvailableBytes); err != nil {
			return err
		}
	}
	if evidence.IsLocalConfig(cfg) && periodic {
		return nil
	}
	return runGuard()
}

func (tr *trialRun) guard(ctx context.Context, cfg M, files []config.FileIdentity, service, thermal bool) error {
	if err := tr.checkFilesAndService(ctx, cfg, files, false, service); err != nil {
		return err
	}
	if tr.safety != nil {
		return tr.safety.Check(ctx, pick(thermal, "thermal", "boundary"))
	}
	return nil
}
func (tr *trialRun) checkBound(ctx context.Context, cfg M, files []config.FileIdentity, service bool) error {
	if service && (tr.preflightLocalBound || tr.preflightPrismBound) {
		proc, errCode := asMap(tr.identity["process"]), pick(tr.preflightLocalBound, "local_engine_bound_service_changed", "service_process_identity_changed")
		for _, r := range append([]M{proc}, pick(tr.preflightLocalBound, asMapSlice(proc["workers"]), []M(nil))...) {
			pid, pOK := strictInt64(r["pid"])
			expTicks, tOK := strictInt64(r["start_ticks"])
			if !pOK || !tOK {
				return preflightErr(errCode)
			}
			if actual, err := tr.processStartTicks(int(pid)); err != nil || actual != expTicks {
				return preflightErr(errCode)
			}
		}
		return tr.guard(ctx, cfg, files, false, false)
	}
	return tr.guard(ctx, cfg, files, service, false)
}
func (tr *trialRun) enterLockAndAdmit() error {
	if tr.hostLock == nil {
		l, err := acquireHostLock(tr.lockPath, tr.statePath)
		if err != nil {
			return err
		}
		tr.lock, tr.locked = l, true
	} else {
		tr.lock = tr.hostLock
	}
	var g errGate
	if tr.single {
		g.do(func() error {
			return recordServiceReuse(tr.store, pick(tr.parent != nil, tr.parent, tr.rerunParent), tr.cfg, tr.lock, false)
		})
		if tr.singleKind == "run" && !tr.diagnostic {
			g.do(func() error { return config.RequireBundleReview(tr.bundle) })
		}
		return g.err
	}
	if tr.serviceBinding != nil {
		g.obs(tr.store, "service_binding", "prepare", "", tr.serviceBinding)
	}
	if !tr.diagnostic {
		g.do(func() error { return config.RequireBundleReview(tr.bundle) })
	}
	g.do(func() error { return recordServiceReuse(tr.store, tr.parent, tr.cfg, tr.lock, true) })
	if g.err == nil && tr.serviceBinding != nil && tr.parent == nil && asString(tr.serviceBinding["transition"]) == "same_process" && tr.lock.State().Dirty {
		return preflightErr("dirty_service_requires_bound_recovery")
	}
	return g.err
}

func (tr *trialRun) setupPreflightAndSafety(runCtx context.Context) error {
	exp := asMap(tr.plan["experiment"])
	res, err := tr.preflightFn(runCtx, tr.cfg, PreflightOptions{
		Diagnostic: tr.diagnostic || (tr.single && tr.singleKind != "run"), EnvironmentPolicy: asMap(exp["environment_admission"]),
		Bundle: tr.bundle, ProcessStartTicks: tr.processStartTicks,
		EnvironmentFn: func(envCtx context.Context, _ M) (M, error) { return tr.envFn(envCtx) },
	})
	if err != nil {
		return err
	}
	tr.preflightRes, tr.identity, tr.files = res, compactCopyMap(res.Identity), res.Files
	localEngine, hasProc := evidence.IsLocalConfig(tr.cfg), asMap(tr.identity["process"])["pid"] != nil
	tr.preflightLocalBound = localEngine && tr.defaultPreflight && tr.defaultGuardUsed && hasProc
	tr.preflightPrismBound = !localEngine && tr.defaultPreflight && tr.defaultGuardUsed && hasProc
	var policy M
	if localEngine {
		if policy, err = localSafetyPolicy(tr.plan, tr.cfg); err != nil {
			return err
		}
	} else if !tr.single {
		policy = asMap(exp["safety"])
	}
	var g errGate
	if policy != nil {
		sOpts := SafetyOptions{
			Policy: policy, Budget: asMap(exp["budget"]), EnvironmentAdmission: asMap(exp["environment_admission"]),
			DiskPath: tr.store.Dir(), StartEnvironment: asMap(tr.identity["environment"]), ClockNS: tr.clockNS,
			GuardFn: func(c context.Context, periodic bool) error {
				if !periodic {
					return nil
				}
				return tr.checkFilesAndService(c, tr.cfg, tr.files, true, true)
			},
		}
		if !tr.defaultEnvUsed {
			sOpts.EnvironmentFn = tr.envFn
		}
		tr.safety = NewSafetyGuard(tr.cfg, tr.store, sOpts)
		g.obs(tr.store, "safety_policy", "prepare", "", tr.safety.Metadata())
	}
	if !tr.single || localEngine {
		tr.initialGuardChecked = true
		g.do(func() error { return tr.checkBound(runCtx, tr.cfg, tr.files, true) })
	}
	if g.err != nil {
		return g.err
	}
	if tr.safety != nil {
		tr.safety.StartMonitor(runCtx, tr.tripSafety)
	}
	filesAny := make([]any, len(tr.files))
	for i, f := range tr.files {
		filesAny[i] = M{"path": f.Path, "sha256": f.SHA256, "size": f.Size, "device": int64(f.Device), "inode": int64(f.Inode), "mtime_ns": f.MtimeNS}
	}
	tr.identity["files"] = filesAny
	if !localEngine {
		rlh := tr.preflightRes.RuntimeLibraryHashes
		if rlh == nil {
			if rel := asString(asMap(tr.cfg["engine"])["runtime_library_manifest"]); rel != "" {
				if rlh, err = evidence.ReadJSONObject(rel); err != nil {
					return err
				}
			} else {
				rlh = M{}
			}
		}
		tr.identity["runtime_library_hashes"] = rlh
	}
	g.obs(tr.store, "environment", "start", "", firstMap(asMap(tr.identity["environment"]), M{}))
	if localEngine {
		g.do(func() error { return admitLocalHostWithBundle(tr.lock, tr.cfg, tr.bundle, tr.preflightRes) })
	}
	return g.err
}

func (tr *trialRun) prepareAdapterAndBudgets(runCtx context.Context) (M, error) {
	origin := cmp.Or(asString(tr.identity["origin"]), asString(asMap(tr.cfg["endpoint"])["url"]))
	var err error
	if tr.adapter, err = tr.adapterFactory(tr.cfg, adapters.Options{Origin: origin, Secret: tr.secret, Clock: tr.clockNS, StartTicks: tr.processStartTicks}); err != nil {
		return nil, err
	}
	if tr.preflightLocalBound {
		tr.adapter.SeedVerifiedBinding(tr.cfg, asMap(tr.identity["process"]))
	}
	var g errGate
	if !tr.initialGuardChecked {
		tr.initialGuardChecked = true
		g.do(func() error { return tr.checkBound(runCtx, tr.cfg, tr.files, true) })
	}
	if tr.single {
		g.do(tr.deadline.Check)
	} else if tr.cacheProtocol != "" {
		tr.adapter.SetCacheProtocol(tr.cacheProtocol)
	}
	g.do(func() error { return tr.prepareService(runCtx) })
	var budgets M
	g.do(func() error {
		if tid := tr.adapter.TemplateIdentity(); tid != nil {
			tr.identity["template_identity"] = tid
		}
		budgets, err = CollectBudgets(runCtx, tr.adapter, tr.cfg, tr.bundle, tr.selected, tr.effectiveKind())
		return err
	})
	if tr.single {
		g.do(tr.deadline.Check)
	}
	g.obs(tr.store, "token_budgets", "prepare", "", budgets)
	if g.err != nil || tr.single {
		return budgets, g.err
	}
	id := asString(asMap(tr.cfg["engine"])["adapter"])
	outBudget, _ := strictInt64(tr.workload["output_budget_tokens"])
	counts, err := analysis.BindTokenCounts(tr.selected, budgets, outBudget, pick(id == adapters.KVMemAdapterID || id == adapters.NInferAdapterID, "/lab/v1/token-budget", analysis.TokenSource))
	if err != nil {
		return nil, err
	}
	targetCheck := analysis.CheckInputTarget(tr.workload, tr.selected, counts)
	if err = tr.store.Observe("input_target_check", "prepare", "", targetCheck); err != nil {
		return nil, err
	}
	if status := asString(targetCheck["status"]); status != "not_requested" && status != "matched" {
		return nil, preflightErr("input_length_target_" + status)
	}
	return budgets, nil
}

func (tr *trialRun) prepareService(ctx context.Context) error {
	adapterID := asString(asMap(tr.cfg["engine"])["adapter"])
	var preIdleProps M
	var g errGate
	if adapters.ObservesBeforeIdle(adapterID) {
		var err error
		if preIdleProps, err = tr.adapter.VerifyProperties(ctx, tr.cfg); err != nil {
			return err
		}
		capEv := tr.adapter.CapabilityEvidence()
		g.obs(tr.store, "service_properties", "pre_idle", "", preIdleProps)
		g.obs(tr.store, "engine_capabilities", "pre_idle", "", capEv)
		g.do(func() error { return tr.observeStartupParameters(adapterID, capEv) })
		if g.err != nil {
			return g.err
		}
	}
	_, epPID, epTicks := endpointProc(tr.cfg)
	oldState := tr.lock.State()
	var recovery M
	if tr.recoveryToken != "" || tr.recoveryConfirm {
		token := pick(tr.recoveryToken == "" && tr.recoveryConfirm && oldState.Dirty, oldState.DirtyToken, tr.recoveryToken)
		note := pick(strings.TrimSpace(tr.recoveryNote) == "" && tr.recoveryConfirm && tr.recoveryToken == "", "manual_recovery_confirmed", tr.recoveryNote)
		if err := tr.lock.VerifyManualRecovery(token, note, epPID, epTicks, func(pid, ticks int64) (bool, error) {
			return isProcessAlive(tr.processStartTicks, int(pid), ticks)
		}); err != nil {
			return err
		}
		recovery = M{"dirty_token": token, "note": note, "old_process_gone": true, "old_run_id": oldState.RunID}
	}
	if oldState.Dirty && recovery == nil && (oldState.ServerPID != epPID || oldState.ProcessStartTicks != epTicks) {
		return preflightErr("dirty_service_requires_bound_recovery")
	}
	tr.idlePending = true
	idleSec, _ := asFloat64(asMap(tr.cfg["execution"])["idle_wait_seconds"])
	ready, err := observeService(ctx, tr.adapter, idleSec, tr.store, "probe", "")
	if err != nil {
		return err
	}
	if !ready {
		if !oldState.Dirty {
			if mErr := markLockDirty(tr.lock, tr.cfg, tr.store.RunID(), "initial_idle_unknown", tr.effectiveKind()); mErr != nil {
				return mErr
			}
		}
		return preflightErr("initial_service_not_idle")
	}
	cleared, err := observeRequestClean(tr.lock, tr.adapter, tr.store, "", "", recovery, false)
	if err != nil {
		return err
	}
	tr.idlePending, recovery = false, firstMap(cleared, recovery)
	if recovery != nil {
		g.obs(tr.store, "recovery", "post_idle", "", recovery)
	}
	if g.err != nil || preIdleProps != nil {
		return g.err
	}
	props, err := tr.adapter.VerifyProperties(ctx, tr.cfg)
	if err != nil {
		return err
	}
	if err = tr.store.Observe("service_properties", "post_idle", "", props); err != nil || adapterID != adapters.PrismAdapterID {
		return err
	}
	capEv := tr.adapter.CapabilityEvidence()
	if capEv == nil && len(props) > 0 {
		if raw, mErr := json.Marshal(props); mErr == nil && len(raw) > 0 {
			capEv = M{"endpoints": M{"/props": M{"available": true, "body": string(raw)}}}
		}
	}
	return tr.observeStartupParameters(adapterID, capEv)
}

func (tr *trialRun) observeStartupParameters(adapterID string, capabilities M) error {
	rawLog := ""
	if excerpt, ok := evidence.ReadStartupLogExcerpt(tr.engineLogPath); ok {
		rawLog = excerpt
		if tr.redactor != nil {
			rawLog = tr.redactor.Text(excerpt)
		}
	}
	verifyCfg := tr.cfg
	if adapterID == adapters.PrismAdapterID && strings.TrimSpace(asString(asMap(tr.cfg["engine"])["family"])) == "" {
		verifyCfg = compactCopyMap(tr.cfg)
		if eng := asMap(verifyCfg["engine"]); eng != nil {
			eng["family"] = "llama-cpp"
		}
	}
	return tr.store.Observe("startup_parameters", "pre_idle", "", evidence.VerifyStartupParameters(verifyCfg, capabilities, rawLog))
}

func CollectBudgets(ctx context.Context, adapter adapters.Adapter, cfg, bundle M, selected []string, kind string) (M, error) {
	cases, planned, execCfg := casesByID(bundle), evidence.PlannedTokenBudgetInputs(cfg, selected, cmp.Or(kind, "run")), asMap(cfg["execution"])
	uniquePrompts, promptIdx, targetIdx := make([]string, 0, len(planned)), make(map[string]int, len(planned)), make([]int, len(planned))
	for i, t := range planned {
		p := pick(t.CaseID != "", asString(cases[t.CaseID]["prompt"]), asString(execCfg[t.Phase+"_prompt"]))
		idx, seen := promptIdx[p]
		if !seen {
			idx = len(uniquePrompts)
			promptIdx[p], uniquePrompts = idx, append(uniquePrompts, p)
		}
		targetIdx[i] = idx
	}
	uniqueBudgets, err := adapter.TokenBudgets(ctx, cfg, uniquePrompts)
	if err != nil {
		return nil, err
	}
	entries, used := make([]any, len(planned)), make([]bool, len(uniquePrompts))
	for i, t := range planned {
		ui := targetIdx[i]
		entries[i] = M{"phase": t.Phase, "case_id": pick[any](t.CaseID != "", t.CaseID, nil), "budget": pick(used[ui], compactCopyMap(uniqueBudgets[ui]), uniqueBudgets[ui])}
		used[ui] = true
	}
	return M{"definition": evidence.TokenBudgetDefinition, "entries": entries}, nil
}

func (tr *trialRun) tripSafety(err error) {
	reason := safeErrorCode(err, "runtime_safety_check_failed")
	tr.mu.Lock()
	tr.safetyReason = cmp.Or(tr.safetyReason, reason)
	exec, fin, cancel := tr.execution, tr.finalizing, tr.cancelTrial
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

func (tr *trialRun) executeWorkload(runCtx context.Context, budgets M) error {
	if tr.workspaceDB != nil && tr.store != nil {
		tr.telBuf = &telemetryBuffer{runID: tr.store.RunID()}
	}
	tr.sampler = tr.samplerFactory(&journalSamplerSink{tr.store, tr.clockNS, tr.telBuf}, tr.cfg, asMap(tr.identity["environment"]), !tr.single)
	if tr.sampler != nil {
		if err := runCtx.Err(); err != nil {
			return err
		}
		if err := tr.sampler.Start(context.Background()); err != nil {
			return err
		}
	}
	exec, err := newTrialRequests(&trialRequests{
		Store: tr.store, Config: tr.cfg, Bundle: tr.bundle, Adapter: tr.adapter, Sampler: tr.sampler,
		Lock: tr.lock, Guard: tr.checkBound, Files: tr.files, Scoring: tr.scoringCtx, Scorer: tr.scorerFn,
		Selected: tr.selected, DurationProtocol: tr.durationProtocol, StrictOutput: tr.strictOutput,
		CacheProtocol: tr.cacheProtocol, ScorerSHA256: tr.scorerSHA256, Kind: tr.effectiveKind(),
		Redactor: tr.redactor, clockNS: tr.clockNS, WorkspaceDB: tr.workspaceDB, TelemetryBuffer: tr.telBuf, TrialScopedDirty: true,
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
	tr.deadline.mu.Lock()
	tr.deadline.execution = exec
	tr.deadline.mu.Unlock()
	if tr.deadline.Expired() {
		exec.SetCancellationReason(tr.deadline.reason)
	}

	if tr.single && tr.singleKind == "check" {
		pb, pErr := evidence.ProbeTokenBudget(budgets)
		if pErr != nil {
			return pErr
		}
		probePrompt, expectedIn, outBudget := asString(asMap(tr.cfg["execution"])["probe_prompt"]), optInt64Ptr(pb, "input_tokens"), optInt64Ptr(tr.workload, "output_budget_tokens")
		for _, stream := range []bool{false, true} {
			resp, rErr := tr.execution.One(runCtx, "probe", probePrompt, nil, stream, nil)
			if rErr != nil {
				return rErr
			}
			if asString(resp["execution_state"]) != "completed" {
				return preflightErr("protocol_probe_failed")
			}
			eff, eErr := tr.adapter.VerifyEffective(runCtx, tr.cfg, expectedIn, tr.adapter.LastState())
			if eErr == nil && outBudget != nil && tr.execution.StrictOutput {
				eff["strict_output"], eErr = evidence.VerifyFixedOutputProbe(eff, resp, *outBudget)
			}
			if eErr == nil {
				tr.identity["effective_parameters"] = eff
				eErr = tr.store.Observe("effective_parameters", pick(stream, "stream", "ordinary"), "", eff)
			}
			if eErr == nil {
				eErr = tr.deadline.Check()
			}
			if eErr != nil {
				return eErr
			}
		}
		if hasID, hErr := tr.store.HasObservation("identity", "", ""); hErr != nil {
			return hErr
		} else if !hasID {
			if err = tr.store.Observe("identity", "post_probe", "", tr.identity); err != nil {
				return err
			}
		}
		tr.reason = "check_only_no_formal_cases"
	} else {
		execCfg := asMap(tr.cfg["execution"])
		warmupCount, _ := strictInt64(execCfg["warmup_count"])
		for i := int64(0); i < warmupCount; i++ {
			if resp, wErr := tr.execution.One(runCtx, "warmup", asString(execCfg["warmup_prompt"]), nil, true, nil); wErr != nil {
				return wErr
			} else if asString(resp["execution_state"]) != "completed" {
				return preflightErr("warmup_failed")
			}
		}
		if tr.sampler != nil {
			tr.sampler.SetPhase("baseline")
		}
		cases, byID, durProto, capStop := asMapSlice(tr.bundle["cases"]), casesByID(tr.bundle), M(nil), ""
		if !tr.single {
			cases = make([]M, len(tr.selected))
			for i, cid := range tr.selected {
				cases[i] = byID[cid]
			}
			durProto, capStop = tr.durationProtocol, asString(asMap(tr.plan["experiment"])["capacity_stop"])
		}
		if durProto != nil {
			window, dErr := runDuration(runCtx, durProto, tr.execution.Selected,
				func(reqCtx context.Context, index int, cid string, deadlineNS int64) (M, error) {
					tr.execution.SetCancellationReason("duration_window_interrupted")
					return tr.execution.One(reqCtx, "formal", asString(byID[cid]["prompt"]), &index, true, &deadlineNS)
				},
				func(kind string, data M) error {
					ts, _ := strictInt64(data[pick(kind == "duration_started", "start_ns", "closed_ns")])
					return appendJournalEvent(tr.store, kind, "formal", "", data, &ts)
				}, tr.execution.clockNS)
			if dErr != nil {
				return dErr
			}
			if !asBool(window["window_completed"]) {
				return preflightErr(asString(window["reason"]))
			}
		} else {
			for i, c := range cases {
				term, fErr := tr.execution.One(runCtx, "formal", asString(c["prompt"]), &i, true, nil)
				if fErr != nil {
					return fErr
				}
				if capStop == "first_failed_request" && asString(term["execution_state"]) == "failed" {
					return preflightErr("capacity_scan_failed_request")
				}
			}
		}
		if tr.single {
			if err = tr.deadline.Check(); err != nil {
				return err
			}
			if tr.diagnostic {
				tr.code, tr.reason = 3, "diagnostic_run_not_formal"
			}
		}
	}
	idleSec, _ := asFloat64(asMap(tr.cfg["execution"])["idle_wait_seconds"])
	var endErr error
	if tr.adapter != nil && tr.adapter.LocalProfile() {
		endErr = tr.adapter.VerifyService(runCtx, durationFromSeconds(idleSec))
		if endErr == nil && tr.safety != nil {
			endErr = tr.guard(runCtx, tr.cfg, tr.files, false, true)
		}
	} else if tr.preflightPrismBound || tr.safety != nil {
		endErr = tr.guard(runCtx, tr.cfg, tr.files, tr.preflightPrismBound, true)
	}
	if endErr != nil {
		tr.endServiceFail = true
		return endErr
	}
	return tr.execution.CleanTrial()
}

func runDuration(ctx context.Context, protocol M, caseOrder []string, request func(context.Context, int, string, int64) (M, error), emit func(string, M) error, clock func() int64) (M, error) {
	clock = pick(clock != nil, clock, adapters.MonotonicNS)
	protoIDs := toStringSlice(protocol["case_ids"])
	durSec, _ := asFloat64(protocol["duration_seconds"])
	drainSec, _ := asFloat64(protocol["drain_timeout_seconds"])
	maxReqs, _ := strictInt64(protocol["max_requests"])
	start := clock()
	deadline, drainDeadline := start+int64(durSec*1e9), start+int64((durSec+drainSec)*1e9)
	switch {
	case asString(protocol["kind"]) != "duration" || len(caseOrder) == 0:
		return nil, evidence.NewEvidenceError("duration_protocol_required")
	case hasDup(caseOrder) || len(caseOrder) != len(protoIDs) || slices.ContainsFunc(protoIDs, func(y string) bool { return !slices.Contains(caseOrder, y) }):
		return nil, evidence.NewEvidenceError("duration_case_order_mismatch")
	case deadline <= start || drainDeadline <= deadline:
		return nil, evidence.NewEvidenceError("duration_below_clock_resolution")
	}
	state := M{"start_ns": start, "admission_deadline_ns": deadline, "drain_deadline_ns": drainDeadline, "request_limit": maxReqs}
	if err := emit("duration_started", state); err != nil {
		return nil, err
	}
	completed, started, reason := int64(0), int64(0), "interrupted"
	var runErr error
	func() {
		defer func() {
			if cErr := emit("duration_closed", M{"reason": reason, "returned_requests": started, "completed_requests": completed, "closed_ns": clock()}); runErr == nil && cErr != nil {
				runErr = cErr
			}
		}()
		for clock() < deadline {
			if started >= maxReqs {
				reason = "request_limit_reached"
				return
			}
			reqCtx, reqCancel := context.WithTimeout(ctx, time.Duration(max(drainDeadline-clock(), 0)))
			res, err := request(reqCtx, int(started), caseOrder[int(started)%len(caseOrder)], deadline)
			reqCancel()
			switch {
			case err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded):
				reason = "drain_deadline_exceeded"
				return
			case err != nil:
				runErr = err
				return
			case res == nil && clock() < deadline:
				runErr = evidence.NewEvidenceError("duration_request_skipped_before_deadline")
				return
			case res == nil:
				reason = "duration_elapsed"
				return
			}
			started++
			if asString(res["execution_state"]) == "completed" {
				completed++
			}
			if clock() > drainDeadline {
				reason = "drain_deadline_exceeded"
				return
			}
		}
		reason = "duration_elapsed"
	}()
	if runErr != nil {
		return nil, runErr
	}
	out := compactCopyMap(state)
	out["reason"], out["returned_requests"], out["completed_requests"], out["window_completed"] = reason, started, completed, reason == "duration_elapsed" && clock() >= deadline
	return out, nil
}

func (tr *trialRun) classifyError(ctx context.Context, err error) (bool, error) {
	if isErr[*evidence.UnsupportedFormatError](err) {
		tr.code, tr.reason = 2, "unsupported_format"
		return true, err
	}
	if sr := tr.getSafetyReason(); sr != "" || tr.deadline.Expired() || errors.Is(err, context.Canceled) || ctx.Err() != nil {
		tr.code, tr.reason = pick(sr != "" || tr.deadline.Expired(), 3, 130), pick(sr != "", sr, pick(tr.deadline.Expired(), tr.deadline.reason, "user_cancelled"))
		if tr.single && tr.idlePending && tr.lock != nil && !tr.lock.State().Dirty {
			if mErr := markLockDirty(tr.lock, tr.cfg, tr.store.RunID(), "initial_idle_unknown", tr.effectiveKind()); mErr != nil {
				tr.code, tr.reason = 4, safeErrorCode(mErr, "evidence_io_error")
			}
		}
		return false, nil
	}
	switch {
	case isErr[*evidence.PreflightError](err) || isErr[*hostlock.Error](err) || isErr[*evidence.ContractError](err):
		tr.code, tr.reason = pick(tr.execution != nil && tr.execution.FormalStarted, 3, 2), safeErrorCode(err, "preflight_blocked")
	case isErr[*evidence.EvidenceError](err) || isErr[*os.PathError](err) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission):
		tr.code, tr.reason = 4, safeErrorCode(err, "evidence_io_error")
	default:
		tr.code, tr.reason = 4, "tool_internal_error"
	}
	return false, nil
}

func (tr *trialRun) execute(ctx context.Context) (trialOutcome, error) {
	trialCtx, stopDeadline := tr.deadline.Start(ctx)
	runCtx, cancelRun := context.WithCancel(trialCtx)
	tr.mu.Lock()
	tr.cancelTrial = cancelRun
	tr.mu.Unlock()
	var rethrowErr error
	func() {
		defer func() {
			tr.mu.Lock()
			tr.finalizing = true
			tr.mu.Unlock()
			stopDeadline()
			cancelRun()
			if tr.safety != nil {
				tr.safety.Close()
			}
			if sr := tr.getSafetyReason(); tr.code == 0 && sr != "" {
				tr.code, tr.reason = 3, sr
			}
			if !tr.endServiceFail && tr.execution != nil {
				if err := tr.execution.CleanTrial(); err != nil && tr.code == 0 {
					tr.code, tr.reason = 4, safeErrorCode(err, "evidence_io_error")
				}
			}
			var biSummary M
			if tr.execution != nil {
				biSummary = tr.execution.TakePooledBlockIntervalsSummary()
			}
			tr.finishAndSeal(biSummary)
		}()
		var budgets M
		var err error
		if err = tr.enterLockAndAdmit(); err == nil {
			tr.beginWorkspaceRun(ctx)
			if err = tr.setupPreflightAndSafety(runCtx); err == nil {
				if budgets, err = tr.prepareAdapterAndBudgets(runCtx); err == nil {
					err = tr.executeWorkload(runCtx, budgets)
				}
			}
		}
		if err != nil {
			if rethrow, rErr := tr.classifyError(ctx, err); rethrow {
				rethrowErr = rErr
			}
		}
	}()
	if rethrowErr != nil {
		return trialOutcome{}, rethrowErr
	}
	td, err := analysis.ReadTrial(tr.store.Dir(), analysis.ReadTrialOptions{AllowUnsealed: false})
	if tr.workspaceDB != nil {
		tr.sealWorkspaceRun(td)
	}
	var summary M
	if err != nil {
		if !tr.single {
			return trialOutcome{}, err
		}
		tr.code, tr.reason = 4, safeErrorCode(err, "evidence_reconstruction_failed")
	} else {
		summary = td.Summary
	}
	if tr.code == 0 && tr.execution != nil && tr.execution.Unscorable {
		tr.code, tr.reason = 3, pick(tr.single, "unscorable_case", tr.reason)
	}
	obs := M{}
	if tr.adapter != nil && tr.adapter.CapabilityEvidence() != nil {
		obs["engine_observation"] = compactCopyMap(tr.adapter.CapabilityEvidence())
	}
	return trialOutcome{tr.code, tr.store.RunID(), tr.store.Dir(), tr.reason, summary, obs, td}, nil
}

func (tr *trialRun) finishAndSeal(biSummary M) {
	defer func() {
		if tr.store != nil {
			if err := tr.store.Close(); err != nil && tr.code == 0 {
				tr.code, tr.reason = 4, safeErrorCode(err, "evidence_io_error")
			}
		}
		if tr.locked && tr.lock != nil {
			_ = tr.lock.Release()
		}
	}()
	if tr.sampler != nil {
		if !tr.single {
			tr.sampler.SetPhase("finalizing")
		}
		if err := tr.sampler.Stop(); err != nil && tr.code == 0 {
			tr.code, tr.reason = 4, "sampler_failed"
		}
	}
	if tr.adapter != nil {
		if err := tr.adapter.Close(); err != nil && tr.code == 0 {
			tr.code, tr.reason = 4, "adapter_cleanup_failed"
		}
	}
	if tr.store == nil || (tr.single && tr.store.Sealed()) {
		return
	}
	var g errGate
	if tr.safety != nil {
		last := tr.safety.Last()
		g.obs(tr.store, "safety_check", "finalizing", "", M{"stop_reason": pick[any](tr.reason != "plan_finished", tr.reason, nil), "last": pick[any](last != nil, last, nil)})
	}
	g.do(func() error {
		if hasID, err := tr.store.HasObservation("identity", "", ""); err != nil || hasID {
			return err
		}
		return tr.store.Observe("identity", "finalizing", "", firstMap(tr.identity, M{}))
	})
	g.do(func() error {
		if tr.single {
			if hasEnd, err := tr.store.HasObservation("environment", "end", ""); err != nil || hasEnd {
				return err
			}
		}
		if snap, err := tr.envFn(context.Background()); err != nil {
			return err
		} else {
			return tr.store.Observe("environment", "end", "", firstMap(snap, M{}))
		}
	})
	if !tr.single {
		g.obs(tr.store, "execution_budget", "finalizing", "", M{
			"schema_version": int64(evidence.SchemaVersion), "run_id": tr.store.RunID(),
			"allocated_seconds": tr.allowedSeconds, "elapsed_seconds": max(time.Since(tr.startedAt).Seconds(), 0),
			"includes": "preflight_through_cleanup_excludes_final_seal",
		})
	}
	if biSummary != nil {
		g.obs(tr.store, "block_intervals_summary", "finalizing", "", biSummary)
	}
	g.ev(tr.store, "run_stopped", "finalizing", "", M{"reason": pick(tr.single && tr.reason == "", "tool_interrupted", tr.reason)}, nil)
	g.do(func() error {
		var sealOpts evidence.TrialSealOptions
		if tr.adapter != nil && tr.adapter.CapabilityEvidence() != nil {
			sealOpts.EngineObservation = compactCopyMap(tr.adapter.CapabilityEvidence())
		}
		_, err := tr.store.Seal(sealOpts)
		return err
	})
	if g.err != nil && tr.code == 0 {
		tr.code, tr.reason = 4, safeErrorCode(g.err, "evidence_io_error")
	}
}

type trialDeadline struct {
	startedAt      time.Time
	allowedSeconds float64
	reason         string
	nowFn          func() time.Time
	expired        atomic.Bool
	mu             sync.Mutex
	execution      *trialRequests
	cancel         context.CancelFunc
}

func newTrialDeadline(startedAt time.Time, allowedSeconds float64, single bool, nowFn func() time.Time) *trialDeadline {
	return &trialDeadline{startedAt: startedAt, allowedSeconds: allowedSeconds, reason: pick(single, "single_wall_budget_exhausted", "trial_wall_budget_exhausted"), nowFn: pick(nowFn != nil, nowFn, time.Now)}
}
func (d *trialDeadline) Expired() bool { return d.expired.Load() }
func (d *trialDeadline) Expire() {
	d.expired.Store(true)
	d.mu.Lock()
	exec, cancel := d.execution, d.cancel
	d.mu.Unlock()
	if exec != nil {
		exec.SetCancellationReason(d.reason)
	}
	if cancel != nil {
		cancel()
	}
}
func (d *trialDeadline) Check() error {
	if d.nowFn().Sub(d.startedAt).Seconds() >= d.allowedSeconds {
		d.Expire()
		return context.Canceled
	}
	return nil
}
func (d *trialDeadline) Start(ctx context.Context) (context.Context, func()) {
	trialCtx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.cancel = cancel
	d.mu.Unlock()
	rem, stopCh, doneCh := durationFromSeconds(max(d.allowedSeconds-d.nowFn().Sub(d.startedAt).Seconds(), 0)), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(doneCh)
		timer := time.NewTimer(rem)
		defer timer.Stop()
		select {
		case <-stopCh:
		case <-ctx.Done():
		case <-timer.C:
			if ctx.Err() == nil {
				d.Expire()
			}
		}
	}()
	var once sync.Once
	return trialCtx, func() { once.Do(func() { close(stopCh); cancel(); <-doneCh }) }
}

type journalSamplerSink struct {
	journal *evidence.TrialJournal
	clockNS func() int64
	telBuf  *telemetryBuffer
}

func (s *journalSamplerSink) RecordSample(row M) error {
	s.telBuf.appendRow(row)
	return s.journal.AppendMemory(row)
}
func (s *journalSamplerSink) RecordObservation(k, st string, p M) error {
	return s.journal.Observe(k, st, "", p)
}
func (s *journalSamplerSink) FlushDue() error { return s.journal.FlushDue() }
func (s *journalSamplerSink) ClockNS() int64 {
	return pick(s.clockNS != nil, s.clockNS, adapters.MonotonicNS)()
}
func (s *journalSamplerSink) RecordObservationLog(logName string, row M) error {
	if fn := map[string]func(M) error{
		"environment.jsonl": s.journal.AppendEnvironment, "schedule.jsonl": s.journal.AppendSchedule,
		"external-cpu.jsonl": s.journal.AppendExternalCPU, "request-environment.jsonl": s.journal.AppendRequestEnvironment,
		"safety-checks.jsonl": s.journal.AppendSafetyCheck,
	}[logName]; fn != nil {
		return fn(row)
	}
	return evidence.NewEvidenceError("invalid_observation_log")
}

func defaultGuard(ctx context.Context, cfg M, files []config.FileIdentity) error {
	if err := filesOnlyGuard(ctx, cfg, files); err != nil {
		return err
	}
	if evidence.IsLocalConfig(cfg) {
		_, err := adapters.VerifyBoundLocalService(ctx, cfg, files)
		return err
	}
	if len(files) < 2 {
		return preflightErr("identity_file_unreadable")
	}
	_, address, port, err := adapters.ServiceOrigin(asString(asMap(cfg["endpoint"])["url"]), nil)
	if err != nil {
		return err
	}
	_, err = verifyNonLocalProcess(cfg, files[0], files[1], address, port, platforms.PlatformName(), files, PreflightOptions{})
	return err
}
func filesOnlyGuard(_ context.Context, _ M, files []config.FileIdentity) error {
	return pick(slices.ContainsFunc(files, func(it config.FileIdentity) bool { return !it.Unchanged() }), preflightErr("identity_file_changed"), error(nil))
}
func requireExecutionSupport(plan M, workloads map[string]*config.LoadedConfig) error {
	exp := asMap(plan["experiment"])
	if !evidence.ValuesEqual(asMap(exp["definition_versions"]), M{"measurement": "phase2.v1", "scoring": scoring.ScorerVersion, "comparison": "phase2.v1"}) {
		return &evidence.ContractError{Field: "experiment.definition_versions", Reason: "unsupported execution definitions"}
	}
	supported := adapters.SupportedAdapters()
	for _, w := range asMapSlice(exp["workloads"]) {
		if loaded := workloads[asString(w["workload_id"])]; loaded == nil || loaded.Config == nil || !slices.Contains(supported, asString(asMap(loaded.Config["engine"])["adapter"])) {
			return &evidence.ContractError{Field: "config.engine.adapter", Reason: "adapter is not implemented"}
		}
	}
	return nil
}
func trialFor(plan M, trialID string) (M, error) {
	if t := findByKey(asMapSlice(plan["trials"]), "trial_id", trialID); t != nil {
		return t, nil
	}
	return nil, evidence.NewEvidenceError("trial_not_in_plan")
}

func validateTrialSelection(plan, trial, bundle M, trialID string, resumeCaseIDs []string, parent *analysis.TrialData) ([]string, error) {
	caseOrder, bundleCases := toStringSlice(trial["case_order"]), casesByID(bundle)
	selected := pick(len(resumeCaseIDs) > 0, append([]string(nil), resumeCaseIDs...), caseOrder)
	ordered := make([]string, 0, len(selected))
	for _, cid := range caseOrder {
		if slices.Contains(selected, cid) {
			ordered = append(ordered, cid)
		}
	}
	switch {
	case len(selected) == 0 || hasDup(selected):
		return nil, evidence.NewEvidenceError("invalid_trial_selection")
	case !slices.Equal(selected, ordered):
		return nil, evidence.NewEvidenceError("selection_changes_frozen_order")
	case slices.ContainsFunc(selected, func(cid string) bool { return bundleCases[cid] == nil }):
		return nil, evidence.NewEvidenceError("selection_case_absent")
	case len(resumeCaseIDs) > 0 && parent == nil:
		return nil, evidence.NewEvidenceError("resume_requires_parent_evidence")
	case parent != nil && asString(parent.Run["plan_sha256"]) != asString(plan["plan_sha256"]):
		return nil, evidence.NewEvidenceError("parent_plan_mismatch")
	}
	if len(resumeCaseIDs) > 0 {
		var unexecuted []string
		for _, req := range parent.Requests {
			if asString(req["execution_state"]) == "not_executed" {
				unexecuted = append(unexecuted, asString(req["case_id"]))
			}
		}
		switch {
		case asString(parent.Run["trial_id"]) != trialID:
			return nil, evidence.NewEvidenceError("resume_trial_mismatch")
		case !slices.Equal(selected, unexecuted):
			return nil, evidence.NewEvidenceError("resume_must_select_all_and_only_unexecuted")
		}
	} else if parent != nil {
		prev, err := trialFor(plan, asString(parent.Run["trial_id"]))
		if err != nil {
			return nil, err
		}
		prevRep, _ := strictInt64(prev["repeat_index"])
		curRep, _ := strictInt64(trial["repeat_index"])
		if asString(prev["workload_id"]) != asString(trial["workload_id"]) || prevRep+1 != curRep {
			return nil, evidence.NewEvidenceError("repeat_parent_mismatch")
		}
	}
	return selected, nil
}

// WorkspaceDB live telemetry buffering and run persistence.

type telemetryBuffer struct {
	mu          sync.Mutex
	runID       string
	nextSeq     int64
	rows        []store.RunTelemetryRecord
	writeFailed atomic.Bool
}

func (b *telemetryBuffer) appendRow(row M) {
	if b != nil && len(row) > 0 {
		b.mu.Lock()
		b.rows, b.nextSeq = append(b.rows, analysis.BuildRunTelemetryRecord(b.runID, b.nextSeq, row)), b.nextSeq+1
		b.mu.Unlock()
	}
}
func (b *telemetryBuffer) drain() (out []store.RunTelemetryRecord) {
	if b != nil {
		b.mu.Lock()
		out, b.rows = b.rows, nil
		b.mu.Unlock()
	}
	return out
}
func marshalCompactOr(v any, fallback string) string {
	if v != nil {
		if raw, err := canonicaljson.MarshalCompact(v); err == nil {
			return string(raw)
		}
	}
	return fallback
}

func (tr *trialRun) beginWorkspaceRun(ctx context.Context) {
	if tr.workspaceDB == nil || tr.store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = store.ReleaseMemoryForModel(bgCtx, tr.workspaceDB.DB())
	bundleSHA := ""
	if rawBundle, err := canonicaljson.MarshalCompact(tr.bundle); err == nil && len(rawBundle) > 0 {
		bundleSHA, _ = tr.workspaceDB.UpsertBundle(bgCtx, store.BundleRecord{BundleID: asString(tr.bundle["bundle_id"]), Version: asString(tr.bundle["version"]), CaseCount: len(asMapSlice(tr.bundle["cases"])), PayloadJSON: rawBundle})
	}
	runDir := tr.store.Dir()
	if abs, err := filepath.Abs(runDir); err == nil {
		r, rErr := filepath.EvalSymlinks(abs)
		runDir = filepath.Clean(pick(rErr == nil, r, abs))
	}
	eng, model, gen, cond := asMap(tr.cfg["engine"]), asMap(tr.cfg["model"]), asMap(tr.cfg["generation"]), asMap(tr.cfg["conditions"])
	ctxSize, _ := strictInt64(cond["context_size"])
	_ = tr.workspaceDB.BeginRun(bgCtx, store.RunRecord{
		RunID: tr.store.RunID(), BatchID: tr.batchID, RunPath: runDir, BundleID: asString(tr.bundle["bundle_id"]),
		BundleVersion: asString(tr.bundle["version"]), BundleSHA256: bundleSHA, ModelName: asString(model["display_name"]),
		ModelPath: asString(model["local_path"]), ServedModel: asString(eng["served_model"]), EngineName: asString(eng["adapter"]),
		EngineFamily: asString(eng["family"]), Backend: asString(eng["backend"]), ContextSize: ctxSize,
		ReasoningMode: strings.TrimSpace(asString(gen["reasoning_mode"])), Kind: tr.effectiveKind(), Relation: cmp.Or(tr.relation, "initial"),
		ParentRunID: tr.parentRunID, TrialID: tr.trialID, PlanSHA256: planDigestOrHash(tr.plan), ExecutionMode: pick(tr.single, "single", "experiment"),
		Diagnostic: tr.diagnostic, ScorerVersion: scoring.ScorerVersion, Status: "running", TotalCases: int64(len(tr.selected)),
		StartedAt: tr.startedAt.UTC().Format(time.RFC3339Nano), ConfigSnapshotJSON: marshalCompactOr(tr.cfg, "{}"),
		PlanTrialsJSON: analysis.MarshalCompactPlanMeta(tr.plan), IsContextSpeed: asString(asMap(tr.plan["experiment"])["profile"]) == "context-speed.v1",
	})
}

func (r *trialRequests) persistCaseToWorkspaceDB(caseDoc, terminal, score M, key string, ord int, redacted bool, timings []M) {
	if r == nil || r.WorkspaceDB == nil || caseDoc == nil || r.Store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cat, execState := asString(caseDoc["category"]), asString(terminal["execution_state"])
	rec := store.RunCaseRecord{
		RunID: r.Store.RunID(), Ord: ord, CaseID: asString(caseDoc["case_id"]), RequestID: key, Category: cat,
		ExecutionState: execState, TokenSource: asString(terminal["token_source"]), TokenScope: asString(terminal["token_scope"]),
		RawFinishReason: asString(terminal["raw_finish_reason"]), ErrorCategory: asString(terminal["error_category"]),
		ResponseText: asString(terminal["content"]), ReasoningText: asString(terminal["reasoning"]),
		CompletionTokens: optInt64Ptr(terminal, "completion_tokens"), TSendNS: optInt64Ptr(terminal, "t_send_ns"),
		TFirstContentNS: optInt64Ptr(terminal, "t_first_content_ns"), TFirstAnswerNS: optInt64Ptr(terminal, "t_first_answer_ns"),
		TTerminalNS: optInt64Ptr(terminal, "t_terminal_ns"), Redacted: redacted, ScoreDetailJSON: marshalCompactOr(score, "{}"),
		QualityState: cmp.Or(asString(score["quality_state"]), pick(cat == "performance" || cat == "svg", "not_applicable", pick(execState == "failed", "fail", "not_scored"))),
	}
	msDelta := func(a, b *int64) *float64 {
		if a == nil || b == nil || *b < *a {
			return nil
		}
		v := float64(*b-*a) / 1e6
		return &v
	}
	rec.DurationMS, rec.TTFTMS = msDelta(rec.TSendNS, rec.TTerminalNS), msDelta(rec.TSendNS, rec.TFirstContentNS)
	if rec.DurationMS != nil && *rec.DurationMS > 0 && rec.CompletionTokens != nil && *rec.CompletionTokens > 0 {
		tps := float64(*rec.CompletionTokens) / (*rec.DurationMS / 1000.0)
		rec.OutputTPS = &tps
	}
	if rec.QualityState == "pass" || rec.QualityState == "fail" {
		b := rec.QualityState == "pass"
		rec.Passed = &b
	}
	if len(timings) > 0 {
		rec.TimingsJSON = marshalCompactOr(timings, "")
		for _, t := range timings {
			if asBool(t["final"]) {
				if pn := optInt64Ptr(t, "prompt_n"); pn != nil {
					rec.PromptTokens = pn
				}
			}
		}
		if v, ok := asFloat64(asMap(timing.EngineRates(M{"engine_timings": timings, "engine_build_verified": false, "execution_state": execState})["L07"])["value"]); ok && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			rec.DecodeTPS = &v
		}
	}
	if bi := asMap(terminal["block_intervals"]); len(bi) > 0 {
		rec.PayloadJSON = marshalCompactOr(M{"block_intervals": bi}, "")
	}
	if err := r.WorkspaceDB.UpsertRunCaseWithTelemetry(bgCtx, rec, r.TelemetryBuffer.drain()); err != nil && r.TelemetryBuffer != nil {
		r.TelemetryBuffer.writeFailed.Store(true)
	}
}

func (tr *trialRun) sealWorkspaceRun(td *analysis.TrialData) {
	if tr.workspaceDB == nil || tr.store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if td != nil {
		_, _ = analysis.BackfillTrialToStore(bgCtx, tr.workspaceDB, td, tr.store.Dir(), tr.batchID)
	} else {
		telOK := true
		if tr.telBuf != nil {
			if rem := tr.telBuf.drain(); (len(rem) > 0 && tr.workspaceDB.AppendRunTelemetry(bgCtx, tr.store.RunID(), rem) != nil) || tr.telBuf.writeFailed.Load() {
				telOK = false
			}
		}
		_, _ = tr.workspaceDB.SealRun(bgCtx, store.RunSealParams{
			RunID: tr.store.RunID(), Completeness: "incomplete", StopReason: tr.reason,
			Status: evidence.RunStatus(false, "incomplete", tr.reason, false), FinishedAt: time.Now().UTC().Format(time.RFC3339Nano),
			ScorerVersion: scoring.ScorerVersion, BundleVersion: asString(tr.bundle["version"]),
			TotalCases: int64(len(tr.selected)), SourceMTimeNS: analysis.RunDirSignatureMTime(tr.store.Dir()),
			ConfigSnapshotJSON: marshalCompactOr(tr.cfg, ""), TelemetryIndexed: telOK,
		})
	}
	_ = store.ReleaseMemoryForModel(bgCtx, tr.workspaceDB.DB())
}

var (
	labUsageFieldKeys = [4]string{"prompt_tokens", "completion_tokens", "cached_tokens", "reasoning_tokens"}
	timingIntKeys     = [3]string{"cache_n", "prompt_n", "predicted_n"}
	timingFloatKeys   = [2]string{"prompt_ms", "predicted_ms"}
)

func hasLiveQueue(family string) bool {
	caps, ok := engine.CapabilitiesOf(family)
	return ok && caps.SupportsLiveQueue
}

type requestGuardFunc func(ctx context.Context, cfg M, files []config.FileIdentity, checkService bool) error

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
	if eng := asMap(r.Config["engine"]); asString(asMap(r.Config["conditions"])["cache_policy"]) == "disabled" {
		if caps, ok := engine.CapabilitiesOf(asString(eng["family"])); ok && caps.UsesLocalContextSpeed {
			rawBody["cache_salt"] = "inferyard-" + pr.key
		}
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
	pr, admit, err := r.startPreparedRequest(ctx, phase, r.Adapter.RequestBody(r.Config, prompt, stream), caseDoc, index, stream, true, admissionDeadlineNS)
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
			_ = appendJournalEvent(r.Store, "request_finished", phase, pr.key, term, nil)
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
		return
	}
	if quiet || (curState == nil && !r.Adapter.NativeUncertain()) {
		r.lastRequestIdleClean = true
		if !r.TrialScopedDirty {
			_ = r.Lock.MarkClean()
		}
	} else if _, cErr := observeRequestClean(r.Lock, r.Adapter, r.Store, r.Store.RunID(), residualKey, nil, r.TrialScopedDirty); cErr == nil {
		r.lastRequestIdleClean = true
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

// OS-Ops multi-turn tool-calling episode execution.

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
				b, _ := json.Marshal(map[string]string{"_invalid_json": c.Arguments})
				c.Arguments = string(b)
				res = osenv.ToolResult{OK: false, ExitCode: 2, Error: fmt.Sprintf("invalid JSON arguments for tool %s: %v", c.Name, jErr), Stderr: fmt.Sprintf("invalid JSON arguments: %v", jErr)}
			} else {
				res = osenv.ExecuteTool(sess, c.Name, args)
			}
			resBytes, _ := json.Marshal(res)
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
		_ = appendJournalEvent(r.Store, "request_finished", phase, key, term, &eventTS)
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

// Service observation & journal helpers.

func observeService(ctx context.Context, adapter adapters.Adapter, seconds float64, store *evidence.TrialJournal, phase, key string) (bool, error) {
	phase, timeout, emitErr := cmp.Or(phase, "probe"), durationFromSeconds(seconds), error(nil)
	evFn := func(kind string, payload M) {
		if emitErr == nil && store != nil {
			emitErr = appendJournalEvent(store, kind, phase, key, payload, nil)
		}
	}
	var ok bool
	var err error
	if adapters.IsNative(adapter) {
		ok, err = adapter.WaitReady(ctx, timeout, func(_ string, data any) { p, _ := data.(M); evFn("native_observed", firstMap(p, M{})) })
	} else {
		ok, err = adapter.WaitIdle(ctx, timeout, func(state string, data any) { evFn("idle_observed", adapters.IdleEvidence(adapter, state, data)) })
	}
	return pick(err == nil, ok, false), cmp.Or(err, emitErr)
}

func observeRequestClean(lock *hostlock.Lock, adapter adapters.Adapter, store *evidence.TrialJournal, runID, key string, recovery M, deferMarkClean bool) (M, error) {
	if lock == nil {
		return nil, preflightErr(hostlock.ErrCodeLockNotHeld)
	}
	st, isNative := lock.State(), adapters.IsNative(adapter)
	switch {
	case !st.Dirty || (!isNative && deferMarkClean):
		return nil, nil
	case !isNative || asBool(recovery["old_process_gone"]):
		return nil, lock.MarkClean()
	case runID == "" && adapter.LocalProfile() && adapter.QueueReady() && !adapter.NativeUncertain() && hasLiveQueue(asString(adapter.CapabilityEvidence()["family"])):
		return M{"dirty_token": st.DirtyToken, "old_run_id": st.RunID, "old_process_gone": false, "completion_scope": "native_queue_idle"}, lock.MarkClean()
	}
	state := adapter.LastState()
	if runID != "" && st.RunID == runID && (st.RequestID == key || (deferMarkClean && key != "")) &&
		state != nil && state.Done && adapters.AllowedFinishReason(state.FinishReason, true) &&
		!adapter.NativeUncertain() && (!adapter.LocalProfile() || adapter.QueueReady()) {
		if store != nil {
			if err := store.Observe("native_clean_receipt", "client_complete", key, M{
				"run_id": runID, "request_id": key, "client_request_id": state.RequestID, "dirty_token": st.DirtyToken,
				"completion_scope": "client_http", "basis": "validated_http_response_and_closed_context",
				"finish_reason": state.FinishReason, "missing_reason": "native_lifecycle_unavailable",
			}); err != nil {
				return nil, err
			}
		}
		if deferMarkClean {
			return nil, nil
		}
		return nil, lock.MarkClean()
	}
	return nil, preflightErr("native_dirty_requires_bound_recovery")
}

func appendJournalEvent(store *evidence.TrialJournal, eventType, phase, reqID string, data M, monoNS *int64) error {
	ev := M{"event_type": eventType, "phase": phase, "request_id": pick[any](reqID != "", reqID, nil), "data": data}
	if monoNS != nil {
		ev["monotonic_ns"] = *monoNS
	}
	return store.AppendEvent(ev)
}
