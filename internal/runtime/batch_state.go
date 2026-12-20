package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"sync"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

// BatchState holds the opened batch directory layout and verified frozen plan bindings.
type BatchState struct {
	Root       string
	BatchFile  string
	FrozenDir  string
	FrozenPlan *config.FrozenPlan
	RunsDir    string
	Metadata   map[string]any
	Plan       map[string]any
	PlanSHA256 string
	Workloads  map[string]*config.LoadedConfig
	Diagnostic bool
	SourceID   string
	ResumeFrom string
}

// BatchOpenOptions configures OpenOrCreateBatchStateWithOptions.
type BatchOpenOptions struct {
	PlanDir        string
	OutputRoot     string
	ResumeFrom     string
	Diagnostic     bool
	SourceIdentity string
}

// PlanHistory holds ordered verified batch runs, diagnostics, and any comparison-plan stop.
type PlanHistory struct {
	Root           string
	Runs           []*analysis.BatchRun
	Diagnostics    []map[string]any
	ComparisonStop map[string]any
}

// ServiceBindOptions configures BindService endpoint/PID/local-binding overrides.
type ServiceBindOptions struct {
	EndpointURL        string
	ServerPID          *int
	APIKeyEnv          string
	ServiceBindingPath string
	ProcessStartTicks  func(pid int) (int64, error)
}

// HandoffOptions captures operator handoff and resume inputs for NextTrialSelection.
type HandoffOptions struct {
	Resume             bool
	FromRun            string
	WorkloadID         string
	EndpointURL        string
	ServerPID          *int
	APIKeyEnv          string
	ServiceBindingPath string
	HandoffNote        string
	Workloads          map[string]*config.LoadedConfig
}

// NextTrialDecision is the domain decision of one fixed-plan batch step.
type NextTrialDecision struct {
	ExitCode               int
	State                  string
	Trial                  map[string]any
	SelectedTrials         []map[string]any
	WorkloadID             string
	SameWorkload           bool
	FreshProcess           bool
	PreviousRun            *analysis.BatchRun
	InterruptedRun         *analysis.BatchRun
	ResumeCaseIDs          []string
	ComparisonStop         map[string]any
	NextTrialPayload       map[string]any
	RemainingBudgetSeconds float64
}

var requiredHandoffFlags = []string{"--workload", "--endpoint-url", "--server-pid", "--handoff-note"}

var defaultToolSourceID = sync.OnceValue(func() string {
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

func OpenOrCreateBatchState(planDir, outputRoot, resumeFrom string) (*BatchState, error) {
	return OpenOrCreateBatchStateWithOptions(BatchOpenOptions{PlanDir: planDir, OutputRoot: outputRoot, ResumeFrom: resumeFrom})
}

func OpenOrCreateBatchStateWithOptions(opts BatchOpenOptions) (*BatchState, error) {
	resume := opts.ResumeFrom != ""
	var resolvedResume string
	outputRoot := opts.OutputRoot
	if resume {
		res, err := evidence.ResolvePath(opts.ResumeFrom)
		if err != nil {
			return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
		}
		resolvedResume = res
		if outputRoot == "" {
			outputRoot = filepath.Dir(filepath.Dir(resolvedResume))
		}
	}
	if outputRoot == "" {
		return nil, &evidence.PreflightError{Code: "batch_output_root_required"}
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
		if info, statErr := os.Stat(sourcePlan); statErr == nil && info.IsDir() {
			sourcePlan = evidence.JoinRaw(sourcePlan, "plan.json")
		}
	}
	batchFile, err := evidence.LocalFile(root, "batch.json")
	if err != nil {
		return nil, err
	}
	if _, statErr := os.Lstat(batchFile); statErr == nil {
		return openExistingBatch(root, batchFile, sourcePlan, resolvedResume, resume, opts.Diagnostic)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	if resume {
		return nil, evidence.NewEvidenceError("batch_identity_or_tool_changed")
	}
	sourceID := opts.SourceIdentity
	if sourceID == "" {
		sourceID = defaultToolSourceID()
	}
	return createNewBatch(root, sourcePlan, opts.Diagnostic, sourceID)
}

func openExistingBatch(root, batchFile, sourcePlan, resolvedResume string, resume, diagnostic bool) (*BatchState, error) {
	meta, err := evidence.ReadJSONObject(batchFile)
	if err != nil || evidence.ValidateBatchEnvelope(meta, "") != nil {
		return nil, evidence.NewEvidenceError("batch_identity_or_tool_changed")
	}
	if resume {
		diagnostic = asBool(meta["diagnostic"])
	}
	frozenPlanFile, err := evidence.LocalFile(root, "frozen-plan/plan.json")
	if err != nil {
		return nil, err
	}
	frozen, err := config.ReadFrozenPlan(frozenPlanFile)
	if err != nil {
		return nil, err
	}
	for _, item := range frozen.Workloads {
		if cls, cErr := config.ClassifyVerifiedInputs(frozen.Plan, item.Config, item.Bundle); cErr != nil {
			return nil, cErr
		} else if cls != "" {
			return nil, &evidence.PreflightError{Code: "context_speed_requires_new_plan_and_batch"}
		}
	}
	planSHA := asString(frozen.Plan["plan_sha256"])
	if sv, ok := strictInt64(meta["schema_version"]); !ok || sv != evidence.SchemaVersion || asString(meta["plan_sha256"]) != planSHA || asBool(meta["diagnostic"]) != diagnostic {
		return nil, evidence.NewEvidenceError("batch_identity_or_tool_changed")
	}
	if sourcePlan != "" {
		srcFrozen, sErr := config.ReadFrozenPlan(sourcePlan)
		if sErr != nil {
			return nil, sErr
		}
		if asString(srcFrozen.Plan["plan_sha256"]) != planSHA {
			return nil, evidence.NewEvidenceError("batch_plan_mismatch")
		}
	}
	frozenDir, err := evidence.LocalFile(root, "frozen-plan")
	if err != nil {
		return nil, err
	}
	runsDir, err := evidence.LocalFile(root, "runs")
	if err != nil {
		return nil, err
	}
	return &BatchState{
		Root: root, BatchFile: batchFile, FrozenDir: frozenDir, FrozenPlan: frozen, RunsDir: runsDir,
		Metadata: meta, Plan: frozen.Plan, PlanSHA256: planSHA, Workloads: frozen.Workloads,
		Diagnostic: diagnostic, SourceID: asString(meta["tool_source_sha256"]), ResumeFrom: resolvedResume,
	}, nil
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
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	if root, err = evidence.ResolvePath(root); err != nil {
		return nil, err
	}
	frozenDir := evidence.JoinRaw(root, "frozen-plan")
	if err := os.Mkdir(frozenDir, 0o755); err != nil {
		return nil, err
	}
	artifacts := make(map[string][]byte, len(frozen.Artifacts))
	for k, v := range frozen.Artifacts {
		artifacts[k] = v
	}
	if err := collectMissingPlanArtifacts(filepath.Dir(sourcePlan), frozen.Plan, artifacts); err != nil {
		return nil, err
	}
	for rel, raw := range artifacts {
		dst, lErr := evidence.LocalFile(frozenDir, rel)
		if lErr != nil {
			return nil, lErr
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, err
		}
		if err := evidence.AtomicBytes(dst, raw); err != nil {
			return nil, err
		}
	}
	planBytes, err := canonicaljson.MarshalCompact(frozen.Plan)
	if err != nil {
		return nil, err
	}
	planDst, err := evidence.LocalFile(frozenDir, "plan.json")
	if err != nil {
		return nil, err
	}
	if err := evidence.AtomicBytes(planDst, planBytes); err != nil {
		return nil, err
	}
	runsDir := evidence.JoinRaw(root, "runs")
	if err := os.Mkdir(runsDir, 0o755); err != nil {
		return nil, err
	}
	planSHA := asString(frozen.Plan["plan_sha256"])
	meta := map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "plan_sha256": planSHA,
		"diagnostic": diagnostic, "tool_source_sha256": sourceID,
	}
	if err := evidence.ValidateBatchEnvelope(meta, planSHA); err != nil {
		return nil, err
	}
	metaBytes, err := canonicaljson.MarshalCompact(meta)
	if err != nil {
		return nil, err
	}
	batchFile, err := evidence.LocalFile(root, "batch.json")
	if err != nil {
		return nil, err
	}
	if err := evidence.AtomicBytes(batchFile, metaBytes); err != nil {
		return nil, err
	}
	rebound := rebindWorkloads(frozenDir, frozen)
	return &BatchState{
		Root: root, BatchFile: batchFile, FrozenDir: frozenDir,
		FrozenPlan: &config.FrozenPlan{Plan: frozen.Plan, Workloads: rebound, Artifacts: artifacts},
		RunsDir: runsDir, Metadata: meta, Plan: frozen.Plan, PlanSHA256: planSHA,
		Workloads: rebound, Diagnostic: diagnostic, SourceID: sourceID,
	}, nil
}

func collectMissingPlanArtifacts(srcRoot string, plan map[string]any, artifacts map[string][]byte) error {
	var refs []map[string]any
	for _, w := range asMapSlice(asMap(plan["experiment"])["workloads"]) {
		if c := asMap(w["config"]); c != nil {
			refs = append(refs, c)
		}
		if b := asMap(w["bundle"]); b != nil {
			refs = append(refs, b)
		}
	}
	for _, b := range asMapSlice(plan["runtime_bindings"]) {
		if c := asMap(b["config"]); c != nil {
			refs = append(refs, c)
		}
	}
	for _, ref := range refs {
		rel := asString(ref["path"])
		if _, ok := artifacts[rel]; ok {
			continue
		}
		_, raw, err := config.SourceBytes(srcRoot, ref)
		if err != nil {
			return err
		}
		artifacts[rel] = raw
	}
	return nil
}

func rebindWorkloads(frozenDir string, frozen *config.FrozenPlan) map[string]*config.LoadedConfig {
	workloadsByID := map[string]map[string]any{}
	for _, w := range asMapSlice(asMap(frozen.Plan["experiment"])["workloads"]) {
		workloadsByID[asString(w["workload_id"])] = w
	}
	out := make(map[string]*config.LoadedConfig, len(frozen.Workloads))
	for _, binding := range asMapSlice(frozen.Plan["runtime_bindings"]) {
		wid := asString(binding["workload_id"])
		src := frozen.Workloads[wid]
		if src == nil {
			continue
		}
		cfgCopy := compactCopyMap(src.Config)
		if bnd := asMap(cfgCopy["bundle"]); bnd != nil {
			bnd["path"] = filepath.Join(frozenDir, filepath.FromSlash(asString(asMap(workloadsByID[wid]["bundle"])["path"])))
		}
		out[wid] = &config.LoadedConfig{
			Source: filepath.Join(frozenDir, filepath.FromSlash(asString(asMap(binding["config"])["path"]))),
			Config: cfgCopy, Bundle: src.Bundle, SourceData: src.SourceData,
			SourceMediaType: src.SourceMediaType, SourceMissingReason: src.SourceMissingReason,
		}
	}
	return out
}

// LoadPlanHistory replays all runs under state.RunsDir.
func LoadPlanHistory(state *BatchState) (PlanHistory, error) {
	if state == nil || state.FrozenPlan == nil || state.Plan == nil {
		return PlanHistory{}, evidence.NewEvidenceError("invalid_frozen_plan")
	}
	ctx := context.Background()
	if !analysis.IsComparisonPlan(state.Plan) {
		res, err := analysis.BatchHistory(ctx, state.Root, state.FrozenPlan, analysis.BatchHistoryOptions{})
		if err != nil {
			return PlanHistory{}, err
		}
		return PlanHistory{Root: res.Root, Runs: res.Runs, Diagnostics: res.Diagnostics}, nil
	}
	res, err := analysis.HistoryDiagnostics(ctx, state.Root, state.FrozenPlan, analysis.BatchHistoryOptions{})
	if err != nil {
		return PlanHistory{}, err
	}
	runMaps := make([]map[string]any, len(res.Runs))
	for i, r := range res.Runs {
		runMaps[i] = r.Trial.RawMap()
	}
	stop, err := analysis.ComparisonHistoryStop(state.Plan, runMaps, res.Diagnostics)
	if err != nil {
		return PlanHistory{}, err
	}
	return PlanHistory{Root: res.Root, Runs: res.Runs, Diagnostics: res.Diagnostics, ComparisonStop: stop}, nil
}

// RemainingBudget computes remaining experiment wall budget in seconds from sealed execution_budget observations.
func RemainingBudget(plan map[string]any, history PlanHistory) (float64, error) {
	trialsByID := map[string]map[string]any{}
	for _, t := range asMapSlice(plan["trials"]) {
		trialsByID[asString(t["trial_id"])] = t
	}
	var spent float64
	for _, r := range history.Runs {
		if r == nil || r.Trial == nil {
			continue
		}
		trial, ok := trialsByID[asString(r.Trial.Run["trial_id"])]
		if !ok {
			return 0, evidence.NewEvidenceError("batch_run_identity_mismatch")
		}
		ev, err := evidence.LoadTrialEvidence(r.Path, evidence.LoadOptions{AllowUnsealed: true, Projection: true})
		if err != nil {
			return 0, err
		}
		var value map[string]any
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
		if asString(value["run_id"]) != asString(r.Trial.Run["run_id"]) || !secsOK || math.IsNaN(secs) || math.IsInf(secs, 0) || secs < 0 {
			return 0, evidence.NewEvidenceError("invalid_execution_budget_evidence")
		}
		ref, err := ev.ObservationRef("execution_budget", "finalizing", "")
		if err != nil || ref == nil {
			return 0, evidence.NewEvidenceError("budget_evidence_not_sealed")
		}
		if _, sealed := asMap(ev.Manifest()["files"])[asString(ref["path"])]; !sealed {
			return 0, evidence.NewEvidenceError("budget_evidence_not_sealed")
		}
		if err := evidence.VerifyReference(r.Path, ref, nil); err != nil {
			return 0, err
		}
		spent += secs
	}
	maxWall, _ := asFloat64(asMap(asMap(plan["experiment"])["budget"])["max_wall_seconds"])
	return max(maxWall-spent, 0), nil
}

// ApplyLocalBinding verifies a local-engine-binding.v1 JSON file and attaches its path/sha to cfg["endpoint"].
func ApplyLocalBinding(ctx context.Context, cfg map[string]any, bindingPath string) error {
	if !evidence.IsLocalConfig(cfg) {
		return &evidence.PreflightError{Code: "local_engine_profile_required"}
	}
	id, err := config.HashFile(ctx, bindingPath, "")
	if err != nil {
		return err
	}
	binding, _, err := config.ReadBoundJSON(ctx, id.Path, id.SHA256)
	if err != nil {
		return err
	}
	if _, err := evidence.ValidateLocalBinding(binding, cfg); err != nil {
		return err
	}
	ep := asMap(cfg["endpoint"])
	ep["binding_path"], ep["binding_sha256"] = id.Path, id.SHA256
	return nil
}

// BindService returns a copy of loaded with updated endpoint/PID/startup_args/local binding.
func BindService(ctx context.Context, loaded *config.LoadedConfig, opts ServiceBindOptions) (*config.LoadedConfig, map[string]any, error) {
	if loaded == nil || loaded.Config == nil {
		return nil, nil, evidence.NewEvidenceError("invalid_config")
	}
	cfg := compactCopyMap(loaded.Config)
	ep := asMap(cfg["endpoint"])
	original := compactCopyMap(ep)
	if (opts.EndpointURL == "") != (opts.ServerPID == nil) {
		return nil, nil, &evidence.PreflightError{Code: "service_binding_requires_endpoint_and_pid"}
	}
	ticksFn := opts.ProcessStartTicks
	if ticksFn == nil {
		ticksFn = platforms.ProcessStartTicks
	}
	if opts.EndpointURL != "" {
		ticks, err := mapProcessStartTicks(ticksFn, *opts.ServerPID)
		if err != nil {
			return nil, nil, err
		}
		ep["url"], ep["server_pid"], ep["process_start_ticks"] = opts.EndpointURL, int64(*opts.ServerPID), ticks
		parsed, err := url.Parse(opts.EndpointURL)
		if err != nil {
			return nil, nil, &evidence.PreflightError{Code: "invalid_endpoint_url"}
		}
		shortPort := parsed.Port()
		if shortPort == "" {
			shortPort = "80"
		}
		if eng := asMap(cfg["engine"]); eng != nil {
			replaced := engines.ReplaceStartupArguments(toStringSlice(eng["startup_args"]), map[string]string{
				"--host": parsed.Hostname(), "--port": urlPortOrDefault(parsed), "-p": shortPort,
			})
			anyArgs := make([]any, len(replaced))
			for i, a := range replaced {
				anyArgs[i] = a
			}
			eng["startup_args"] = anyArgs
		}
	}
	if opts.APIKeyEnv != "" {
		ep["api_key_env"] = opts.APIKeyEnv
	}
	if opts.ServiceBindingPath != "" {
		if err := ApplyLocalBinding(ctx, cfg, opts.ServiceBindingPath); err != nil {
			return nil, nil, err
		}
	} else if evidence.IsLocalConfig(cfg) && opts.EndpointURL != "" {
		return nil, nil, &evidence.PreflightError{Code: "local_engine_service_binding_required"}
	}
	if err := config.ValidateRuntimeConfig(cfg); err != nil {
		return nil, nil, err
	}
	source := "frozen_configuration"
	if opts.EndpointURL != "" {
		source = "operator_binding"
	}
	nextLoaded := *loaded
	nextLoaded.Config = cfg
	return &nextLoaded, map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "source": source,
		"previous_endpoint": original, "effective_endpoint": ep,
	}, nil
}

func mapProcessStartTicks(fn func(int) (int64, error), pid int) (int64, error) {
	ticks, err := fn(pid)
	if err != nil {
		var pe *evidence.PreflightError
		if errors.As(err, &pe) {
			return 0, err
		}
		if errors.Is(err, os.ErrNotExist) {
			return 0, &evidence.PreflightError{Code: "service_process_unavailable"}
		}
		return 0, &evidence.PreflightError{Code: "service_identity_unreadable", Message: strconv.Itoa(pid) + ": " + err.Error()}
	}
	return ticks, nil
}

// NextTrialSelection evaluates batch stop conditions, resume eligibility, handoff requirements,
// selected workload trials, and remaining wall budget.
func NextTrialSelection(plan map[string]any, history PlanHistory, handoff HandoffOptions) (NextTrialDecision, error) {
	if history.ComparisonStop != nil {
		return NextTrialDecision{ExitCode: 3, State: "comparison_history_stopped", ComparisonStop: history.ComparisonStop}, nil
	}
	if capacityScanStopped(plan, history.Runs) {
		return NextTrialDecision{ExitCode: 3, State: "capacity_scan_stopped"}, nil
	}
	pending, interrupted := nextPendingTrial(plan, history.Runs)
	if interrupted != nil && hasSummaryDuration(interrupted) {
		return NextTrialDecision{ExitCode: 3, State: "duration_requires_new_window", Trial: pending, InterruptedRun: interrupted, NextTrialPayload: pending}, nil
	}
	isResume := handoff.Resume || handoff.FromRun != ""
	var resumeCases []string
	if isResume {
		source, err := resolveResumeSource(history, handoff.FromRun)
		if err != nil {
			return NextTrialDecision{}, err
		}
		if pending == nil || interrupted == nil || asString(source.Trial.Run["run_id"]) != asString(interrupted.Trial.Run["run_id"]) {
			return NextTrialDecision{}, &evidence.PreflightError{Code: "resume_requires_latest_unfinished_run"}
		}
		if resumeCases, err = analysis.ResumeSelection(source.Trial); err != nil {
			return NextTrialDecision{}, err
		}
	} else {
		if pending == nil {
			rem, err := RemainingBudget(plan, history)
			if err != nil {
				return NextTrialDecision{}, err
			}
			return NextTrialDecision{ExitCode: 0, State: "finished", RemainingBudgetSeconds: rem}, nil
		}
		if interrupted != nil {
			st := "resume_required"
			if !hasNotExecutedRequest(interrupted) {
				st = "interrupted"
			}
			return NextTrialDecision{
				ExitCode: 3, State: st, Trial: pending, InterruptedRun: interrupted,
				NextTrialPayload: map[string]any{"trial_id": pending["trial_id"], "from_run": interrupted.Path},
			}, nil
		}
	}
	workloadID := asString(pending["workload_id"])
	if handoff.WorkloadID != "" && handoff.WorkloadID != workloadID {
		return NextTrialDecision{}, &evidence.PreflightError{Code: "workload_is_not_next_in_frozen_plan"}
	}
	if (handoff.EndpointURL == "") != (handoff.ServerPID == nil) {
		return NextTrialDecision{}, &evidence.PreflightError{Code: "service_binding_requires_endpoint_and_pid"}
	}
	var previous *analysis.BatchRun
	if len(history.Runs) > 0 {
		previous = history.Runs[len(history.Runs)-1]
	}
	sameWorkload := isSameWorkload(plan, previous, workloadID)
	freshProcess := workloadRequiresFreshProcess(handoff.Workloads, previous, sameWorkload, workloadID)
	if previous != nil && (!sameWorkload || freshProcess) &&
		(handoff.WorkloadID == "" || handoff.HandoffNote == "" || handoff.ServerPID == nil || handoff.EndpointURL == "") {
		return NextTrialDecision{
			ExitCode: 3, State: "awaiting_handoff", Trial: pending, WorkloadID: workloadID,
			SameWorkload: sameWorkload, FreshProcess: freshProcess, PreviousRun: previous,
			NextTrialPayload: map[string]any{
				"trial_id": pending["trial_id"], "workload_id": workloadID,
				"required": append([]string{}, requiredHandoffFlags...),
			},
		}, nil
	}
	selected := selectWorkloadTrials(plan, pending, workloadID, isResume, freshProcess)
	rem, err := RemainingBudget(plan, history)
	if err != nil {
		return NextTrialDecision{}, err
	}
	if rem <= 0 {
		return NextTrialDecision{
			ExitCode: 3, State: "budget_exhausted", Trial: pending, SelectedTrials: selected,
			WorkloadID: workloadID, SameWorkload: sameWorkload, FreshProcess: freshProcess,
			PreviousRun: previous, NextTrialPayload: pending,
		}, nil
	}
	return NextTrialDecision{
		ExitCode: 0, State: "ready", Trial: pending, SelectedTrials: selected,
		WorkloadID: workloadID, SameWorkload: sameWorkload, FreshProcess: freshProcess,
		PreviousRun: previous, InterruptedRun: interrupted, ResumeCaseIDs: resumeCases,
		RemainingBudgetSeconds: rem,
	}, nil
}

func nextPendingTrial(plan map[string]any, runs []*analysis.BatchRun) (map[string]any, *analysis.BatchRun) {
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
		if isIncompleteDuration(latest) || hasNotExecutedRequest(latest) || hasInterruptedTrial(latest) {
			return trial, latest
		}
	}
	return nil, nil
}

func capacityScanStopped(plan map[string]any, runs []*analysis.BatchRun) bool {
	if asString(asMap(plan["experiment"])["capacity_stop"]) != "first_failed_request" {
		return false
	}
	for _, r := range runs {
		if r == nil || r.Trial == nil {
			continue
		}
		if asString(r.Trial.Summary["stop_reason"]) != "plan_finished" {
			return true
		}
		for _, req := range r.Trial.Requests {
			if asString(req["execution_state"]) != "completed" {
				return true
			}
		}
	}
	return false
}

func hasSummaryDuration(r *analysis.BatchRun) bool {
	if r == nil || r.Trial == nil || r.Trial.Summary == nil {
		return false
	}
	_, exists := r.Trial.Summary["duration"]
	return exists
}

func isIncompleteDuration(r *analysis.BatchRun) bool {
	return hasSummaryDuration(r) && !asBool(asMap(r.Trial.Summary["duration"])["window_completed"])
}

func hasNotExecutedRequest(r *analysis.BatchRun) bool {
	if r == nil || r.Trial == nil {
		return false
	}
	for _, req := range r.Trial.Requests {
		if asString(req["execution_state"]) == "not_executed" {
			return true
		}
	}
	return false
}

func hasInterruptedTrial(r *analysis.BatchRun) bool {
	if r == nil || r.Trial == nil || hasSummaryDuration(r) {
		return false
	}
	for _, req := range r.Trial.Requests {
		if s := asString(req["execution_state"]); s == "invalid" || s == "cancelled" {
			return true
		}
	}
	sr := asString(r.Trial.Summary["stop_reason"])
	return sr != "" && sr != "plan_finished"
}

func canonicalResumePath(p string, evalFn func(string) (string, error)) (string, error) {
	resolved, err := evidence.ResolvePath(p)
	if err != nil {
		return "", err
	}
	if evalFn != nil {
		if eval, evalErr := evalFn(resolved); evalErr == nil {
			return filepath.Clean(eval), nil
		}
	}
	return resolved, nil
}

func resolveResumeSource(history PlanHistory, fromRun string) (*analysis.BatchRun, error) {
	return resolveResumeSourceWithEval(history, fromRun, filepath.EvalSymlinks)
}

func resolveResumeSourceWithEval(history PlanHistory, fromRun string, evalFn func(string) (string, error)) (*analysis.BatchRun, error) {
	if fromRun == "" {
		return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
	}
	resolvedFrom, err := canonicalResumePath(fromRun, evalFn)
	if err != nil {
		return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
	}
	if history.Root != "" {
		resolvedRuns, rErr := canonicalResumePath(evidence.JoinRaw(history.Root, "runs"), evalFn)
		if rErr != nil || filepath.Dir(resolvedFrom) != resolvedRuns {
			return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
		}
	}
	for _, r := range history.Runs {
		if r != nil {
			if rp, rErr := canonicalResumePath(r.Path, evalFn); rErr == nil && rp == resolvedFrom {
				return r, nil
			}
		}
	}
	return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
}

func isSameWorkload(plan map[string]any, previous *analysis.BatchRun, workloadID string) bool {
	if previous == nil || previous.Trial == nil {
		return false
	}
	prevTID := asString(previous.Trial.Run["trial_id"])
	for _, t := range asMapSlice(plan["trials"]) {
		if asString(t["trial_id"]) == prevTID && asString(t["workload_id"]) == workloadID {
			return true
		}
	}
	return false
}

func workloadRequiresFreshProcess(workloads map[string]*config.LoadedConfig, previous *analysis.BatchRun, sameWorkload bool, workloadID string) bool {
	if loaded := workloads[workloadID]; loaded != nil && loaded.Config != nil {
		return asBool(asMap(loaded.Config["execution"])["require_fresh_process"])
	}
	if sameWorkload && previous != nil && previous.Trial != nil && previous.Trial.Config != nil {
		return asBool(asMap(previous.Trial.Config["execution"])["require_fresh_process"])
	}
	return false
}

func selectWorkloadTrials(plan, pending map[string]any, workloadID string, isResume, freshProcess bool) []map[string]any {
	if isResume {
		return []map[string]any{pending}
	}
	pendingID := asString(pending["trial_id"])
	trials := asMapSlice(plan["trials"])
	start := -1
	for i, t := range trials {
		if asString(t["trial_id"]) == pendingID {
			start = i
			break
		}
	}
	if start < 0 {
		return []map[string]any{pending}
	}
	var selected []map[string]any
	for i := start; i < len(trials) && asString(trials[i]["workload_id"]) == workloadID; i++ {
		selected = append(selected, trials[i])
	}
	if len(selected) == 0 {
		return []map[string]any{pending}
	}
	if freshProcess && len(selected) > 1 {
		return selected[:1]
	}
	return selected
}
