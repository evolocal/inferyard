package runtime

import (
	"context"
	"path/filepath"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

// RunResult is the structured CLI-compatible command execution envelope matching application/execution.py.
type RunResult struct {
	ExitCode     int
	Status       string
	Completeness string
	RunID        *string
	EvidenceDir  *string
	Limitations  []string
	Details      map[string]any
	Stderr       string
}

// SingleRunOptions configures ExecuteProbe and ExecuteSingleRun (including --rerun-from).
type SingleRunOptions struct {
	ConfigPath      string
	Loaded          *config.LoadedConfig
	OutputRoot      string
	Kind            string // "run" or "check" (probe)
	Diagnostic      bool
	RecoveryConfirm bool
	RecoveryToken   string
	RecoveryNote    string
	RerunFrom       string
	EndpointURL     string
	ServerPID       *int
	APIKeyEnv       string
	ServiceBinding  string
	HandoffNote     string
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
}

// ExecuteProbe runs a single-service protocol probe (check): 1 non-streaming + 1 streaming
// request using config.execution.probe_prompt, verifying effective_parameters and sealing
// with reason="check_only_no_formal_cases".
func ExecuteProbe(ctx context.Context, opts SingleRunOptions) RunResult {
	opts.Kind = "check"
	return executeSingle(ctx, opts)
}

// ExecuteSingleRun executes `inferyard run --config` or `inferyard run --rerun-from`.
func ExecuteSingleRun(ctx context.Context, opts SingleRunOptions) RunResult {
	if opts.Kind == "" {
		opts.Kind = "run"
	}
	return executeSingle(ctx, opts)
}

func executeSingle(ctx context.Context, opts SingleRunOptions) RunResult {
	if ctx == nil {
		ctx = context.Background()
	}
	outcome, err := runSingle(ctx, opts)
	if err != nil {
		return mapTopLevelError(err)
	}
	return formatSingleRunResult(outcome)
}

func runSingle(ctx context.Context, opts SingleRunOptions) (TrialOutcome, error) {
	scoringCtx := scoring.NewContext()
	sourceID := opts.SourceIdentity
	if sourceID == "" {
		sourceID = defaultToolSourceID()
	}
	var (
		loaded    *config.LoadedConfig
		parent    *analysis.TrialData
		parentObs map[string]any
		err       error
	)
	if opts.RerunFrom != "" {
		loaded, parent, parentObs, err = loadRerun(ctx, opts)
		if err != nil {
			return TrialOutcome{}, err
		}
	} else {
		loaded, err = loadSingleConfig(ctx, opts)
		if err != nil {
			return TrialOutcome{}, err
		}
	}

	cfg, bundle := compactCopyMap(loaded.Config), compactCopyMap(loaded.Bundle)
	if opts.Kind == "run" && bundles.IsContextSpeedBundle(bundle, "") {
		return TrialOutcome{}, &evidence.PreflightError{Code: "context_speed_requires_new_plan_and_batch"}
	}
	secret, err := resolveSecret(cfg)
	if err != nil {
		return TrialOutcome{}, err
	}
	plan, err := config.CompileSinglePlan(cfg, bundle, "")
	if err != nil {
		return TrialOutcome{}, err
	}
	trials := asMapSlice(plan["trials"])
	if len(trials) == 0 {
		return TrialOutcome{}, evidence.NewEvidenceError("trial_not_in_plan")
	}
	trialID := asString(trials[0]["trial_id"])
	allowedSeconds, _ := asFloat64(asMap(asMap(plan["experiment"])["budget"])["max_wall_seconds"])
	startedAt := time.Now()
	cfgSrc, err := readConfigurationSource(loaded)
	if err != nil {
		return TrialOutcome{}, err
	}
	_, workload, err := trialInputs(plan, trialID, cfg, bundle, nil, nil, parent)
	if err != nil {
		return TrialOutcome{}, err
	}
	expProfile := asString(asMap(plan["experiment"])["profile"])
	if err := config.ValidateWorkloadInputs(workload, cfg, bundle, expProfile); err != nil {
		return TrialOutcome{}, err
	}
	outRoot := asString(asMap(cfg["output"])["root"])
	clockNS := adapters.MonotonicNS
	opened, err := openTrialStore(openStoreParams{
		outputRoot: outRoot, plan: plan, trialID: trialID, cfg: cfg, bundle: bundle,
		secret: secret, rerunParent: parent, diagnostic: opts.Diagnostic,
		kind: opts.Kind, executionMode: "single", scoringCtx: scoringCtx,
		sourceIdentity: sourceID, configSource: cfgSrc, liveEvents: opts.LiveEvents, clockNS: clockNS,
	})
	if err != nil {
		return TrialOutcome{}, err
	}
	if parent != nil && parentObs != nil {
		if err := opened.journal.Observe("parent", "prepare", "", parentObs); err != nil {
			_ = opened.journal.Close()
			return TrialOutcome{}, err
		}
	}
	deps := &TrialDependencies{
		Preflight: opts.PreflightFn, Adapter: opts.AdapterFactory, Sampler: opts.SamplerFactory,
		Guard: opts.GuardFn, Scorer: opts.ScorerFn, Environment: opts.EnvironmentFn,
		ProcessStartTicks: opts.ProcessStartTicksFn, LockPath: opts.LockPath,
		StatePath: opts.StatePath, ClockNS: clockNS,
	}
	loadedForTrial := *loaded
	loadedForTrial.Config = cfg
	loadedForTrial.Bundle = bundle
	return RunTrial(ctx, TrialOptions{
		Plan: plan, TrialID: trialID, Loaded: &loadedForTrial, OutputRoot: outRoot,
		RerunParent: parent, Diagnostic: opts.Diagnostic, RecoveryConfirm: opts.RecoveryConfirm,
		RecoveryToken: opts.RecoveryToken, RecoveryNote: opts.RecoveryNote,
		Dependencies: deps, ScoringContext: scoringCtx, SourceIdentity: sourceID,
		LiveEvents: opts.LiveEvents, LockPath: opts.LockPath, StatePath: opts.StatePath,
		EngineLogPath: opts.EngineLogPath, WorkspaceDB: opts.WorkspaceDB,
		Profile: &SingleProfile{
			Store: opened.journal, Kind: opts.Kind, Secret: secret, StartedAt: startedAt,
			AllowedSeconds: allowedSeconds, Review: config.RequireBundleReview,
			Selected: opened.selected, StrictOutput: opened.strictOutput,
			CacheProtocol: opened.cacheProtocol, ScorerSHA256: opened.scorerSHA256, Redactor: opened.redactor,
		},
	})
}

func loadSingleConfig(ctx context.Context, opts SingleRunOptions) (*config.LoadedConfig, error) {
	var (
		loaded *config.LoadedConfig
		err    error
	)
	if opts.Loaded != nil {
		cp := *opts.Loaded
		cp.Config = compactCopyMap(opts.Loaded.Config)
		cp.Bundle = compactCopyMap(opts.Loaded.Bundle)
		loaded = &cp
	} else {
		loaded, err = config.LoadConfigWithBundle(opts.ConfigPath)
		if err != nil {
			return nil, err
		}
	}
	if opts.EndpointURL != "" || opts.ServerPID != nil || opts.ServiceBinding != "" || opts.APIKeyEnv != "" {
		loaded, _, err = BindService(ctx, loaded, ServiceBindOptions{
			EndpointURL: opts.EndpointURL, ServerPID: opts.ServerPID,
			APIKeyEnv: opts.APIKeyEnv, ServiceBindingPath: opts.ServiceBinding,
			ProcessStartTicks: opts.ProcessStartTicksFn,
		})
		if err != nil {
			return nil, err
		}
	}
	if opts.OutputRoot != "" {
		resolvedOut, rErr := evidence.ResolvePath(opts.OutputRoot)
		if rErr != nil {
			return nil, rErr
		}
		outMap := asMap(loaded.Config["output"])
		if outMap == nil {
			outMap = map[string]any{}
			loaded.Config["output"] = outMap
		}
		outMap["root"] = resolvedOut
	}
	return loaded, nil
}

func formatSingleRunResult(outcome TrialOutcome) RunResult {
	status := "error"
	switch outcome.Code {
	case 0:
		status = "finished"
	case 130:
		status = "interrupted"
	case 2:
		status = "blocked"
	}
	completeness := "incomplete"
	if outcome.Summary != nil {
		if c := asString(outcome.Summary["completeness"]); c != "" {
			completeness = c
		}
	}
	lims := []string{}
	if outcome.Reason != "" && outcome.Reason != "plan_finished" {
		lims = append(lims, outcome.Reason)
	}
	if outcome.Summary != nil {
		lims = append(lims, toStringSlice(outcome.Summary["limitations"])...)
	}
	details := map[string]any{}
	for k, v := range outcome.Observation {
		details[k] = v
	}
	for k, v := range backendDetailsFromRunDir(outcome.Path) {
		details[k] = v
	}
	details["evidence_only"] = true
	details["next_report_command"] = []string{
		"inferyard", "report", "--runs", outcome.Path,
		"--out", filepath.Join(filepath.Dir(outcome.Path), outcome.RunID+"-report"),
	}
	var runIDPtr, evDirPtr *string
	if outcome.RunID != "" {
		id := outcome.RunID
		runIDPtr = &id
	}
	if outcome.Path != "" {
		p := outcome.Path
		evDirPtr = &p
	}
	return RunResult{
		ExitCode: outcome.Code, Status: status, Completeness: completeness,
		RunID: runIDPtr, EvidenceDir: evDirPtr, Limitations: lims, Details: details,
	}
}
