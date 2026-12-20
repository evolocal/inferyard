package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

const hostLockDirEnv = "INFERYARD_HOST_LOCK_DIR"

var backendLabels = []struct{ token, label string }{
	{"cuda", "GPU · CUDA"}, {"rocm", "GPU · HIP"}, {"hip", "GPU · HIP"},
	{"vulkan", "GPU · Vulkan"}, {"sycl", "GPU · SYCL"}, {"metal", "GPU · Metal"},
	{"gpu", "GPU"}, {"cpu", "CPU"},
}

// RunResult is the structured CLI-compatible command execution envelope.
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
	ConfigPath          string
	Loaded              *config.LoadedConfig
	OutputRoot          string
	Kind                string // "run" or "check" (probe)
	Diagnostic          bool
	RecoveryConfirm     bool
	RecoveryToken       string
	RecoveryNote        string
	RerunFrom           string
	EndpointURL         string
	ServerPID           *int
	APIKeyEnv           string
	ServiceBinding      string
	HandoffNote         string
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
}

// ExecuteProbe runs a single-service protocol probe (check).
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
	var loaded *config.LoadedConfig
	var parent *analysis.TrialData
	var parentObs map[string]any
	var err error
	if opts.RerunFrom != "" {
		loaded, parent, parentObs, err = loadRerun(ctx, opts)
	} else {
		loaded, err = loadSingleConfig(ctx, opts)
	}
	if err != nil {
		return TrialOutcome{}, err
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
	if err := config.ValidateWorkloadInputs(workload, cfg, bundle, asString(asMap(plan["experiment"])["profile"])); err != nil {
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
	loadedForTrial := *loaded
	loadedForTrial.Config, loadedForTrial.Bundle = cfg, bundle
	return RunTrial(ctx, TrialOptions{
		Plan: plan, TrialID: trialID, Loaded: &loadedForTrial, OutputRoot: outRoot,
		RerunParent: parent, Diagnostic: opts.Diagnostic, RecoveryConfirm: opts.RecoveryConfirm,
		RecoveryToken: opts.RecoveryToken, RecoveryNote: opts.RecoveryNote,
		Dependencies: &TrialDependencies{
			Preflight: opts.PreflightFn, Adapter: opts.AdapterFactory, Sampler: opts.SamplerFactory,
			Guard: opts.GuardFn, Scorer: opts.ScorerFn, Environment: opts.EnvironmentFn,
			ProcessStartTicks: opts.ProcessStartTicksFn, LockPath: opts.LockPath,
			StatePath: opts.StatePath, ClockNS: clockNS,
		},
		ScoringContext: scoringCtx, SourceIdentity: sourceID, LiveEvents: opts.LiveEvents,
		LockPath: opts.LockPath, StatePath: opts.StatePath, EngineLogPath: opts.EngineLogPath, WorkspaceDB: opts.WorkspaceDB,
		Profile: &SingleProfile{
			Store: opened.journal, Kind: opts.Kind, Secret: secret, StartedAt: startedAt,
			AllowedSeconds: allowedSeconds, Review: config.RequireBundleReview,
			Selected: opened.selected, StrictOutput: opened.strictOutput,
			CacheProtocol: opened.cacheProtocol, ScorerSHA256: opened.scorerSHA256, Redactor: opened.redactor,
		},
	})
}

func loadSingleConfig(ctx context.Context, opts SingleRunOptions) (*config.LoadedConfig, error) {
	var loaded *config.LoadedConfig
	var err error
	if opts.Loaded != nil {
		cp := *opts.Loaded
		cp.Config, cp.Bundle = compactCopyMap(opts.Loaded.Config), compactCopyMap(opts.Loaded.Bundle)
		loaded = &cp
	} else if loaded, err = config.LoadConfigWithBundle(opts.ConfigPath); err != nil {
		return nil, err
	}
	if opts.EndpointURL != "" || opts.ServerPID != nil || opts.ServiceBinding != "" || opts.APIKeyEnv != "" {
		if loaded, _, err = BindService(ctx, loaded, ServiceBindOptions{
			EndpointURL: opts.EndpointURL, ServerPID: opts.ServerPID, APIKeyEnv: opts.APIKeyEnv,
			ServiceBindingPath: opts.ServiceBinding, ProcessStartTicks: opts.ProcessStartTicksFn,
		}); err != nil {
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

func loadRerun(ctx context.Context, opts SingleRunOptions) (*config.LoadedConfig, *analysis.TrialData, map[string]any, error) {
	resolvedRoot, parent, err := validateRerunParent(opts.RerunFrom)
	if err != nil {
		return nil, nil, nil, err
	}
	if opts.EndpointURL == "" || opts.ServerPID == nil {
		return nil, nil, nil, &evidence.PreflightError{Code: "service_binding_requires_endpoint_and_pid"}
	}
	ticksFn := opts.ProcessStartTicksFn
	if ticksFn == nil {
		ticksFn = platforms.ProcessStartTicks
	}
	newStart, err := mapProcessStartTicks(ticksFn, *opts.ServerPID)
	if err != nil {
		return nil, nil, nil, err
	}
	cfg, bundle := compactCopyMap(parent.Config), compactCopyMap(parent.Bundle)
	ep := asMap(cfg["endpoint"])
	oldURL, err := url.Parse(asString(ep["url"]))
	if err != nil {
		return nil, nil, nil, &evidence.PreflightError{Code: "invalid_endpoint_url"}
	}
	newURL, err := url.Parse(opts.EndpointURL)
	if err != nil || newURL.Hostname() == "" {
		return nil, nil, nil, &evidence.PreflightError{Code: "invalid_endpoint_url"}
	}
	if eng := asMap(cfg["engine"]); eng != nil {
		replaced := replaceStartupArgsExpected(
			toStringSlice(eng["startup_args"]),
			map[string]string{"--host": newURL.Hostname(), "--port": urlPortOrDefault(newURL)},
			map[string]string{"--host": oldURL.Hostname()},
		)
		anyArgs := make([]any, len(replaced))
		for i, a := range replaced {
			anyArgs[i] = a
		}
		eng["startup_args"] = anyArgs
	}
	ep["url"], ep["server_pid"], ep["process_start_ticks"] = opts.EndpointURL, int64(*opts.ServerPID), newStart
	if evidence.IsLocalConfig(cfg) {
		if opts.ServiceBinding == "" {
			return nil, nil, nil, &evidence.PreflightError{Code: "local_engine_service_binding_required"}
		}
		if err := ApplyLocalBinding(ctx, cfg, opts.ServiceBinding); err != nil {
			return nil, nil, nil, err
		}
	}
	parentObs, err := buildRerunParentObservation(resolvedRoot, opts.RerunFrom, parent, cfg, ticksFn)
	if err != nil {
		return nil, nil, nil, err
	}
	if opts.OutputRoot != "" {
		resolvedOut, rErr := evidence.ResolvePath(opts.OutputRoot)
		if rErr != nil {
			return nil, nil, nil, rErr
		}
		asMap(cfg["output"])["root"] = resolvedOut
	}
	if opts.APIKeyEnv != "" {
		ep["api_key_env"] = opts.APIKeyEnv
	}
	if err := config.ValidateRuntimeConfig(cfg); err != nil {
		return nil, nil, nil, err
	}
	origSrc, err := parent.Evidence.ConfigurationSource()
	if err != nil {
		return nil, nil, nil, err
	}
	return &config.LoadedConfig{
		Config: cfg, Bundle: bundle, SourceData: origSrc.Data,
		SourceMediaType: origSrc.MediaType, SourceMissingReason: origSrc.MissingReason,
	}, parent, parentObs, nil
}

func urlPortOrDefault(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func replaceStartupArgsExpected(args []string, replacements, expected map[string]string) []string {
	result := append([]string(nil), args...)
	for i, arg := range args {
		opt, inline, hasEq := strings.Cut(arg, "=")
		rep, ok := replacements[opt]
		if !ok {
			continue
		}
		cur, hasVal := inline, hasEq
		if !hasEq && i+1 < len(args) {
			cur, hasVal = args[i+1], true
		}
		if !hasVal {
			continue
		}
		if exp, hasExp := expected[opt]; hasExp && cur != exp {
			continue
		}
		if hasEq {
			result[i] = opt + "=" + rep
		} else {
			result[i+1] = rep
		}
	}
	return result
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
	if c := asString(outcome.Summary["completeness"]); c != "" {
		completeness = c
	}
	lims := []string{}
	if outcome.Reason != "" && outcome.Reason != "plan_finished" {
		lims = append(lims, outcome.Reason)
	}
	if outcome.Summary != nil {
		lims = append(lims, toStringSlice(outcome.Summary["limitations"])...)
	}
	details := map[string]any{
		"evidence_only": true,
		"next_report_command": []string{
			"inferyard", "report", "--runs", outcome.Path,
			"--out", filepath.Join(filepath.Dir(outcome.Path), outcome.RunID+"-report"),
		},
	}
	for k, v := range outcome.Observation {
		details[k] = v
	}
	for k, v := range backendDetailsFromRunDir(outcome.Path) {
		details[k] = v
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

// ResolveHostStatePath resolves the effective host state file path without creating directories.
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
	if lockPath != "" && statePath == "" {
		statePath = filepath.Join(filepath.Dir(lockPath), hostlock.StateFileName)
	} else if statePath != "" && lockPath == "" {
		lockPath = filepath.Join(filepath.Dir(statePath), hostlock.LockFileName)
	} else if lockPath == "" && statePath == "" {
		if dir := os.Getenv(hostLockDirEnv); dir != "" {
			if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
				if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
					return nil, &evidence.PreflightError{Code: hostlock.ErrCodeLockUnavailable, Message: mkErr.Error()}
				}
			}
			lockPath, statePath = filepath.Join(dir, hostlock.LockFileName), filepath.Join(dir, hostlock.StateFileName)
		} else {
			var err error
			if lockPath, err = hostlock.ResolveDefaultLockPath(); err != nil {
				return nil, err
			}
			if statePath, err = hostlock.ResolveDefaultStatePath(); err != nil {
				return nil, err
			}
		}
	}
	return hostlock.Acquire(lockPath, statePath)
}

func safeErrorCode(err error, fallback string) string {
	if err == nil {
		return fallback
	}
	var pe *evidence.PreflightError
	if errors.As(err, &pe) && pe.Code != "" {
		return pe.Code
	}
	var hl *hostlock.Error
	if errors.As(err, &hl) && hl.Code != "" {
		return hl.Code
	}
	var ev *evidence.EvidenceError
	if errors.As(err, &ev) && ev.Code != "" {
		return ev.Code
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) && ce.Reason != "" {
		return ce.Reason
	}
	if errors.Is(err, context.Canceled) {
		return "user_cancelled"
	}
	return fallback
}

func mapTopLevelError(err error) RunResult {
	if err == nil {
		return RunResult{Status: "finished", Completeness: "complete", Limitations: []string{}, Details: map[string]any{}}
	}
	mk := func(code int, status, lim, stderr string, details map[string]any) RunResult {
		if details == nil {
			details = map[string]any{}
		}
		return RunResult{ExitCode: code, Status: status, Completeness: "incomplete", Limitations: []string{lim}, Details: details, Stderr: stderr}
	}
	var ufe *evidence.UnsupportedFormatError
	if errors.As(err, &ufe) {
		var supported any = ufe.SupportedVersions
		if len(ufe.SupportedLabels) > 0 {
			supported = ufe.SupportedLabels
		}
		return mk(2, "blocked", "unsupported_format", "unsupported_format; use the original project for historical data\n",
			map[string]any{"artifact": ufe.Artifact, "saved_version": ufe.SavedVersion, "supported_versions": supported})
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) {
		return mk(2, "blocked", "invalid_input", redaction.RedactSensitiveText(ce.Error())+"\n",
			map[string]any{"field": ce.Field, "reason": redaction.RedactSensitiveText(ce.Reason)})
	}
	var pe *evidence.PreflightError
	if errors.As(err, &pe) {
		lim, stderr := pe.Code, "preflight blocked; verify configuration, identity and service readiness\n"
		if lim == "" {
			lim = "preflight_blocked"
		}
		if lim == "windows_phase2_live_not_supported" {
			stderr = "Windows live experiments are not supported yet\n"
		}
		return mk(2, "blocked", lim, stderr, nil)
	}
	var hl *hostlock.Error
	if errors.As(err, &hl) {
		lim := hl.Code
		if lim == "" {
			lim = "preflight_blocked"
		}
		return mk(2, "blocked", lim, "preflight blocked; verify configuration, identity and service readiness\n", nil)
	}
	var ev *evidence.EvidenceError
	if errors.As(err, &ev) {
		lim := ev.Code
		if lim == "" {
			lim = "evidence_error"
		}
		return mk(4, "error", lim, "evidence integrity or storage error\n", nil)
	}
	if errors.Is(err, context.Canceled) {
		return mk(130, "interrupted", "cancelled", "cancelled\n", nil)
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return mk(4, "error", "io_error", "local input/output error; check file accessibility\n", nil)
	}
	return mk(4, "error", "tool_internal_error", strings.TrimSpace(redaction.RedactSensitiveText(err.Error()))+"\n", nil)
}

func computeBackendLabel(raw string) string {
	val := strings.ToLower(strings.TrimSpace(raw))
	for _, item := range backendLabels {
		if val == item.token {
			return item.label
		}
	}
	for _, item := range backendLabels {
		if strings.Contains(val, item.token) {
			return item.label
		}
	}
	return strings.TrimSpace(raw)
}

func backendDetailsFromRunDir(runPath string) map[string]any {
	if runPath == "" {
		return map[string]any{}
	}
	raw, err := os.ReadFile(evidence.JoinRaw(runPath, "inputs.json"))
	if err != nil {
		return map[string]any{}
	}
	var inputs map[string]any
	if err := json.Unmarshal(raw, &inputs); err != nil {
		return map[string]any{}
	}
	cfg := asMap(asMap(asMap(inputs["documents"])["config"])["payload"])
	if cfg == nil {
		cfg = asMap(inputs["config"])
	}
	lower := strings.ToLower(strings.TrimSpace(asString(asMap(cfg["engine"])["backend"])))
	if lower == "" {
		return map[string]any{}
	}
	return map[string]any{"compute_backend": lower, "compute_backend_label": computeBackendLabel(lower)}
}
