package runtime

import (
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"sync"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

type (
	AdapterFactoryFunc func(cfg map[string]any, opts adapters.Options) (adapters.Adapter, error)
	SamplerFactoryFunc func(sink platforms.TrialSamplerSink, cfg map[string]any, startEnv map[string]any, batch bool) platforms.LiveSampler
	PreflightFunc      func(ctx context.Context, cfg map[string]any, opts PreflightOptions) (PreflightResult, error)
	GuardFunc          func(ctx context.Context, cfg map[string]any, files []config.FileIdentity) error
	EnvironmentFunc    func(ctx context.Context) (map[string]any, error)
)

// TrialDependencies bundles injectable execution seams for RunTrial, ExecuteSingleRun, and ExecuteBatchRun.
type TrialDependencies struct {
	Preflight         PreflightFunc
	Adapter           AdapterFactoryFunc
	Sampler           SamplerFactoryFunc
	Guard             GuardFunc
	Scorer            ScorerFunc
	Environment       EnvironmentFunc
	ProcessStartTicks func(pid int) (int64, error)
	LockPath          string
	StatePath         string
	ClockNS           func() int64
}

// TrialOptions configures RunTrial for both single-service and batch trials.
type TrialOptions struct {
	Plan              map[string]any
	TrialID           string
	Loaded            *config.LoadedConfig
	OutputRoot        string
	Parent            *analysis.TrialData
	RerunParent       *analysis.TrialData
	ResumeCaseIDs     []string
	Diagnostic        bool
	RecoveryConfirm   bool
	RecoveryToken     string
	RecoveryNote      string
	Dependencies      *TrialDependencies
	HostLock          *hostlock.Lock
	ServiceBinding    map[string]any
	WallBudgetSeconds *float64
	ScoringContext    *scoring.Context
	SourceIdentity    string
	LiveEvents        *evidence.LiveEventEmitter
	Profile           *SingleProfile
	LockPath          string
	StatePath         string
	EngineLogPath     string
	WorkspaceDB       *store.WorkspaceDB
	BatchID           string
}

// TrialOutcome captures the sealed domain outcome of RunTrial.
type TrialOutcome struct {
	Code        int
	RunID       string
	Path        string
	Summary     map[string]any
	Reason      string
	Observation map[string]any
	Trial       *analysis.TrialData
}

// RunTrial executes one complete trial lifecycle.
func RunTrial(ctx context.Context, opts TrialOptions) (TrialOutcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tr, err := newTrialRun(opts)
	if err != nil {
		return TrialOutcome{}, err
	}
	return tr.execute(ctx)
}

type trialRun struct {
	opts                                                  TrialOptions
	plan, cfg, bundle, trial, identity, durationProtocol  map[string]any
	trialID, cacheProtocol, scorerSHA256, secret, reason  string
	single, defaultPreflight, defaultGuardUsed            bool
	defaultEnvUsed, initialGuardChecked, locked           bool
	strictOutput, preflightLocalBound, preflightPrismBound bool
	endServiceFailed                                      bool
	profile                                               *SingleProfile
	deps                                                  TrialDependencies
	store                                                 *evidence.TrialJournal
	selected                                              []string
	redactor                                              *redaction.Redactor
	startedAt                                             time.Time
	allowedSeconds                                        float64
	clockNS                                               func() int64
	lock                                                  *hostlock.Lock
	adapter                                               adapters.Adapter
	sampler                                               platforms.LiveSampler
	execution                                             *TrialRequests
	safety                                                *SafetyGuard
	preflightRes                                          PreflightResult
	files                                                 []config.FileIdentity
	deadline                                              *TrialDeadline
	idleState                                             *InitialIdle
	telBuf                                                *telemetryBuffer
	code                                                  int

	mu           sync.Mutex
	safetyReason string
	finalizing   bool
	cancelTrial  context.CancelFunc
}

func newTrialRun(opts TrialOptions) (*trialRun, error) {
	if opts.Loaded == nil || opts.Loaded.Config == nil || opts.Loaded.Bundle == nil {
		return nil, evidence.NewEvidenceError("invalid_trial_input")
	}
	cfg, bundle := compactCopyMap(opts.Loaded.Config), compactCopyMap(opts.Loaded.Bundle)
	single := opts.Profile != nil
	if !single && runtime.GOOS == "windows" && opts.Dependencies == nil &&
		!slices.Contains(adapters.WindowsBatchAdapters, asString(asMap(cfg["engine"])["adapter"])) {
		return nil, &evidence.PreflightError{Code: "windows_phase2_live_not_supported"}
	}
	deps := TrialDependencies{}
	if opts.Dependencies != nil {
		deps = *opts.Dependencies
	}
	defaultPreflight := deps.Preflight == nil
	if defaultPreflight {
		deps.Preflight = StaticPreflight
	}
	if deps.Adapter == nil {
		deps.Adapter = defaultAdapterFactory
	}
	if deps.Sampler == nil {
		deps.Sampler = defaultSamplerFactory
	}
	defaultGuardUsed := deps.Guard == nil
	if defaultGuardUsed {
		if defaultPreflight {
			deps.Guard = defaultGuard
		} else {
			deps.Guard = filesOnlyGuard
		}
	}
	defaultEnvUsed := deps.Environment == nil
	if defaultEnvUsed {
		deps.Environment = func(ctx context.Context) (map[string]any, error) { return platforms.EnvironmentSnapshot(ctx, nil) }
	}
	if deps.ProcessStartTicks == nil {
		deps.ProcessStartTicks = platforms.ProcessStartTicks
	}
	if deps.LockPath == "" {
		deps.LockPath = opts.LockPath
	}
	if deps.StatePath == "" {
		deps.StatePath = opts.StatePath
	}
	clk := deps.ClockNS
	if clk == nil {
		clk = adapters.MonotonicNS
	}
	tr := &trialRun{
		opts: opts, plan: opts.Plan, trialID: opts.TrialID, cfg: cfg, bundle: bundle,
		single: single, profile: opts.Profile, deps: deps,
		defaultPreflight: defaultPreflight, defaultGuardUsed: defaultGuardUsed, defaultEnvUsed: defaultEnvUsed,
		clockNS: clk, identity: map[string]any{}, reason: "plan_finished",
	}
	if single {
		tr.store, tr.startedAt, tr.allowedSeconds, tr.secret = opts.Profile.Store, opts.Profile.StartedAt, opts.Profile.AllowedSeconds, opts.Profile.Secret
		tr.selected = append([]string(nil), opts.Profile.Selected...)
		tr.strictOutput, tr.cacheProtocol, tr.scorerSHA256 = opts.Profile.StrictOutput, opts.Profile.CacheProtocol, opts.Profile.ScorerSHA256
		tr.redactor, tr.idleState = redaction.NewRedactor(opts.Profile.Secret), &InitialIdle{}
	} else {
		opened, allowed, startedAt, secret, err := openBatchTrialStore(opts, cfg, bundle, clk)
		if err != nil {
			return nil, err
		}
		tr.store, tr.trial, tr.selected, tr.durationProtocol = opened.journal, opened.trial, opened.selected, opened.durationProtocol
		tr.strictOutput, tr.cacheProtocol, tr.scorerSHA256, tr.redactor = opened.strictOutput, opened.cacheProtocol, opened.scorerSHA256, opened.redactor
		tr.startedAt, tr.allowedSeconds, tr.secret = startedAt, allowed, secret
	}
	tr.deadline = NewTrialDeadline(tr.startedAt, tr.allowedSeconds, tr.profile)
	return tr, nil
}

func openBatchTrialStore(opts TrialOptions, cfg, bundle map[string]any, clockNS func() int64) (*openedTrialStore, float64, time.Time, string, error) {
	trial, err := trialFor(opts.Plan, opts.TrialID)
	if err != nil {
		return nil, 0, time.Time{}, "", err
	}
	allowed, _ := asFloat64(trial["total_budget_seconds"])
	if opts.WallBudgetSeconds != nil && *opts.WallBudgetSeconds < allowed {
		allowed = *opts.WallBudgetSeconds
	}
	if allowed <= 0 {
		return nil, 0, time.Time{}, "", &evidence.PreflightError{Code: "experiment_wall_budget_exhausted"}
	}
	startedAt := time.Now()
	secret, err := resolveSecret(cfg)
	if err != nil {
		return nil, 0, time.Time{}, "", err
	}
	cfgSrc, err := readConfigurationSource(opts.Loaded)
	if err != nil {
		return nil, 0, time.Time{}, "", err
	}
	_, workload, err := trialInputs(opts.Plan, opts.TrialID, cfg, bundle, opts.ResumeCaseIDs, opts.Parent, nil)
	if err != nil {
		return nil, 0, time.Time{}, "", err
	}
	if err := config.ValidateWorkloadInputs(workload, cfg, bundle, asString(asMap(opts.Plan["experiment"])["profile"])); err != nil {
		return nil, 0, time.Time{}, "", err
	}
	opened, err := openTrialStore(openStoreParams{
		outputRoot: opts.OutputRoot, plan: opts.Plan, trialID: opts.TrialID,
		cfg: cfg, bundle: bundle, secret: secret, parent: opts.Parent,
		resumeCaseIDs: opts.ResumeCaseIDs, diagnostic: opts.Diagnostic,
		kind: "run", executionMode: "experiment", scoringCtx: opts.ScoringContext,
		sourceIdentity: opts.SourceIdentity, configSource: cfgSrc,
		liveEvents: opts.LiveEvents, clockNS: clockNS,
	})
	if err != nil {
		return nil, 0, time.Time{}, "", err
	}
	return opened, allowed, startedAt, secret, nil
}

func (tr *trialRun) confirmIncarnation(includeWorkers bool, errCode string) error {
	proc := asMap(tr.identity["process"])
	rows := []map[string]any{proc}
	if includeWorkers {
		rows = append(rows, asMapSlice(proc["workers"])...)
	}
	for _, r := range rows {
		pid, pOK := strictInt64(r["pid"])
		expTicks, tOK := strictInt64(r["start_ticks"])
		if !pOK || !tOK {
			return &evidence.PreflightError{Code: errCode}
		}
		if actual, err := tr.deps.ProcessStartTicks(int(pid)); err != nil || actual != expTicks {
			return &evidence.PreflightError{Code: errCode}
		}
	}
	return nil
}

func (tr *trialRun) checkFilesAndService(ctx context.Context, cfg map[string]any, files []config.FileIdentity, periodic, service bool) error {
	cfg = transportConfig(cfg, tr.adapter)
	if tr.single {
		if err := tr.deadline.Check(); err != nil {
			return err
		}
		if !evidence.IsLocalConfig(cfg) {
			if service {
				if err := tr.deps.Guard(ctx, cfg, files); err != nil {
					return err
				}
			} else if err := filesOnlyGuard(ctx, cfg, files); err != nil {
				return err
			}
			return tr.deadline.Check()
		}
	}
	if tr.safety == nil {
		budget := asMap(asMap(tr.plan["experiment"])["budget"])
		if minDisk, ok := strictInt64(budget["min_disk_bytes"]); ok && minDisk > 0 {
			free, err := platforms.DiskFreeBytes(platforms.ExistingAncestor(tr.store.Dir()))
			if err != nil {
				return err
			}
			if free < minDisk {
				return &evidence.PreflightError{Code: "disk_safety_budget_reached"}
			}
		}
		if minMem, ok := strictInt64(budget["min_available_memory_bytes"]); ok && minMem > 0 {
			avail, err := defaultMemAvailableBytes(ctx)
			if err != nil {
				return &evidence.PreflightError{Code: "system_memory_unavailable", Message: err.Error()}
			}
			if avail < minMem {
				return &evidence.PreflightError{Code: "memory_safety_budget_reached"}
			}
		}
	}
	if !(evidence.IsLocalConfig(cfg) && periodic) {
		if service {
			return tr.deps.Guard(ctx, cfg, files)
		}
		return filesOnlyGuard(ctx, cfg, files)
	}
	return nil
}

func (tr *trialRun) guard(ctx context.Context, cfg map[string]any, files []config.FileIdentity, service, thermal bool) error {
	if err := tr.checkFilesAndService(ctx, cfg, files, false, service); err != nil {
		return err
	}
	if tr.safety == nil {
		return nil
	}
	stage := "boundary"
	if thermal {
		stage = "thermal"
	}
	return tr.safety.Check(ctx, stage)
}

func (tr *trialRun) guardBound(ctx context.Context) error {
	switch {
	case tr.preflightLocalBound:
		if err := tr.confirmIncarnation(true, "local_engine_bound_service_changed"); err != nil {
			return err
		}
		return tr.guard(ctx, tr.cfg, tr.files, false, false)
	case tr.preflightPrismBound:
		if err := tr.confirmIncarnation(false, "service_process_identity_changed"); err != nil {
			return err
		}
		return tr.guard(ctx, tr.cfg, tr.files, false, false)
	default:
		return tr.guard(ctx, tr.cfg, tr.files, true, false)
	}
}

func (tr *trialRun) requestGuard(ctx context.Context, cfg map[string]any, files []config.FileIdentity, service bool) error {
	if tr.preflightPrismBound && service {
		if err := tr.confirmIncarnation(false, "service_process_identity_changed"); err != nil {
			return err
		}
		return tr.guard(ctx, cfg, files, false, false)
	}
	return tr.guard(ctx, cfg, files, service, false)
}

func (tr *trialRun) enterLockAndAdmit() error {
	if tr.opts.HostLock == nil {
		l, err := acquireHostLock(tr.deps.LockPath, tr.deps.StatePath)
		if err != nil {
			return err
		}
		tr.lock, tr.locked = l, true
	} else {
		tr.lock = tr.opts.HostLock
	}
	if !tr.single {
		if tr.opts.ServiceBinding != nil {
			if err := tr.store.Observe("service_binding", "prepare", "", tr.opts.ServiceBinding); err != nil {
				return err
			}
		}
		if !tr.opts.Diagnostic {
			if err := config.RequireBundleReview(tr.bundle); err != nil {
				return err
			}
		}
		if err := RecordServiceReuse(tr.store, tr.opts.Parent, tr.cfg, tr.lock, true); err != nil {
			return err
		}
		if tr.opts.ServiceBinding != nil && tr.opts.Parent == nil &&
			asString(tr.opts.ServiceBinding["transition"]) == "same_process" && tr.lock.State().Dirty {
			return &evidence.PreflightError{Code: "dirty_service_requires_bound_recovery"}
		}
		return nil
	}
	parent := tr.opts.Parent
	if parent == nil {
		parent = tr.opts.RerunParent
	}
	if err := RecordServiceReuse(tr.store, parent, tr.cfg, tr.lock, false); err != nil {
		return err
	}
	if tr.profile.Kind == "run" && !tr.opts.Diagnostic {
		review := tr.profile.Review
		if review == nil {
			review = config.RequireBundleReview
		}
		return review(tr.bundle)
	}
	return nil
}

func (tr *trialRun) setupPreflightAndSafety(runCtx context.Context) error {
	diag := tr.opts.Diagnostic || (tr.single && tr.profile != nil && tr.profile.Kind != "run")
	exp := asMap(tr.plan["experiment"])
	res, err := tr.deps.Preflight(runCtx, tr.cfg, PreflightOptions{
		Diagnostic: diag, EnvironmentPolicy: asMap(exp["environment_admission"]),
		Bundle: tr.bundle, ProcessStartTicks: tr.deps.ProcessStartTicks,
		EnvironmentFn: func(envCtx context.Context, _ map[string]any) (map[string]any, error) {
			return tr.deps.Environment(envCtx)
		},
	})
	if err != nil {
		return err
	}
	tr.preflightRes, tr.identity, tr.files = res, compactCopyMap(res.Identity), res.Files
	localEngine := evidence.IsLocalConfig(tr.cfg)
	hasProc := asMap(tr.identity["process"]) != nil && asMap(tr.identity["process"])["pid"] != nil
	tr.preflightLocalBound = localEngine && tr.defaultPreflight && tr.defaultGuardUsed && hasProc
	tr.preflightPrismBound = !localEngine && tr.defaultPreflight && tr.defaultGuardUsed && hasProc

	var policy map[string]any
	if localEngine {
		if policy, err = LocalSafetyPolicy(tr.plan, tr.cfg); err != nil {
			return err
		}
	} else if !tr.single {
		policy = asMap(exp["safety"])
	}
	if policy != nil {
		safetyOpts := SafetyOptions{
			Policy: policy, Budget: asMap(exp["budget"]), EnvironmentAdmission: asMap(exp["environment_admission"]),
			DiskPath: tr.store.Dir(), StartEnvironment: asMap(tr.identity["environment"]),
			GuardFn: func(checkCtx context.Context, periodic bool) error {
				if !periodic {
					return nil
				}
				return tr.checkFilesAndService(checkCtx, tr.cfg, tr.files, true, true)
			},
			ClockNS: tr.clockNS,
		}
		if !tr.defaultEnvUsed {
			safetyOpts.EnvironmentFn = tr.deps.Environment
		}
		tr.safety = NewSafetyGuard(tr.cfg, tr.store, safetyOpts)
		if err := tr.store.Observe("safety_policy", "prepare", "", tr.safety.Metadata()); err != nil {
			return err
		}
	}
	if !tr.single || localEngine {
		if err := tr.guardBound(runCtx); err != nil {
			return err
		}
		tr.initialGuardChecked = true
	}
	if tr.safety != nil {
		tr.safety.StartMonitor(runCtx, tr.tripSafety)
	}
	tr.identity["files"] = fileIdentitiesToMaps(tr.files)
	if !localEngine {
		if tr.preflightRes.RuntimeLibraryHashes != nil {
			tr.identity["runtime_library_hashes"] = tr.preflightRes.RuntimeLibraryHashes
		} else if rel := asString(asMap(tr.cfg["engine"])["runtime_library_manifest"]); rel != "" {
			obj, rErr := evidence.ReadJSONObject(rel)
			if rErr != nil {
				return rErr
			}
			tr.identity["runtime_library_hashes"] = obj
		} else {
			tr.identity["runtime_library_hashes"] = map[string]any{}
		}
	}
	envSnap := asMap(tr.identity["environment"])
	if envSnap == nil {
		envSnap = map[string]any{}
	}
	if err := tr.store.Observe("environment", "start", "", envSnap); err != nil {
		return err
	}
	if localEngine {
		return AdmitLocalHostWithBundle(tr.lock, tr.cfg, tr.bundle, tr.preflightRes)
	}
	return nil
}

func (tr *trialRun) prepareAdapterAndBudgets(runCtx context.Context) (map[string]any, map[string]any, error) {
	origin := asString(tr.identity["origin"])
	if origin == "" {
		origin = asString(asMap(tr.cfg["endpoint"])["url"])
	}
	adapter, err := tr.deps.Adapter(tr.cfg, adapters.Options{
		Origin: origin, Secret: tr.secret, Clock: tr.clockNS, StartTicks: tr.deps.ProcessStartTicks,
	})
	if err != nil {
		return nil, nil, err
	}
	tr.adapter = adapter
	if tr.preflightLocalBound {
		tr.adapter.SeedVerifiedBinding(tr.cfg, asMap(tr.identity["process"]))
	}
	if !tr.initialGuardChecked {
		if err := tr.guardBound(runCtx); err != nil {
			return nil, nil, err
		}
		tr.initialGuardChecked = true
	}
	if tr.single {
		if err := tr.deadline.Check(); err != nil {
			return nil, nil, err
		}
	} else if tr.cacheProtocol != "" {
		tr.adapter.SetCacheProtocol(tr.cacheProtocol)
	}
	singleKind := ""
	if tr.single && tr.profile != nil {
		singleKind = tr.profile.Kind
	}
	if err := PrepareService(runCtx, tr.adapter, tr.cfg, tr.store, tr.lock, PrepareServiceOptions{
		RecoveryConfirm: tr.opts.RecoveryConfirm, RecoveryToken: tr.opts.RecoveryToken,
		RecoveryNote: tr.opts.RecoveryNote, SingleKind: singleKind,
		IdleState: tr.idleState, ProcessStartTicks: tr.deps.ProcessStartTicks,
		EngineLogPath: tr.opts.EngineLogPath, Redactor: tr.redactor,
	}); err != nil {
		return nil, nil, err
	}
	if tid := tr.adapter.TemplateIdentity(); tid != nil {
		tr.identity["template_identity"] = tid
	}
	budgets, err := CollectBudgets(runCtx, tr.adapter, tr.cfg, tr.bundle, tr.selected, singleKind)
	if err != nil {
		return nil, nil, err
	}
	if tr.single {
		if err := tr.deadline.Check(); err != nil {
			return nil, nil, err
		}
	}
	if err := tr.store.Observe("token_budgets", "prepare", "", budgets); err != nil {
		return nil, nil, err
	}
	if tr.single {
		return budgets, nil, nil
	}
	wid := asString(tr.trial["workload_id"])
	var workload map[string]any
	for _, w := range asMapSlice(asMap(tr.plan["experiment"])["workloads"]) {
		if asString(w["workload_id"]) == wid {
			workload = w
			break
		}
	}
	if workload == nil {
		return nil, nil, evidence.NewEvidenceError("trial_not_in_plan")
	}
	source := analysis.TokenSource
	if id := asString(asMap(tr.cfg["engine"])["adapter"]); id == adapters.KVMemAdapterID || id == adapters.NInferAdapterID {
		source = "/lab/v1/token-budget"
	}
	outBudget, _ := strictInt64(workload["output_budget_tokens"])
	counts, err := analysis.BindTokenCounts(tr.selected, budgets, outBudget, source)
	if err != nil {
		return nil, nil, err
	}
	targetCheck := analysis.CheckInputTarget(workload, tr.selected, counts)
	if err := tr.store.Observe("input_target_check", "prepare", "", targetCheck); err != nil {
		return nil, nil, err
	}
	if status := asString(targetCheck["status"]); status != "not_requested" && status != "matched" {
		return nil, nil, &evidence.PreflightError{Code: "input_length_target_" + status}
	}
	return budgets, workload, nil
}

func (tr *trialRun) tripSafety(err error) {
	reason := safeErrorCode(err, "runtime_safety_check_failed")
	tr.mu.Lock()
	if tr.safetyReason == "" {
		tr.safetyReason = reason
	}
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

func (tr *trialRun) verifyEndService(runCtx context.Context) error {
	idleSec, _ := asFloat64(asMap(tr.cfg["execution"])["idle_wait_seconds"])
	if tr.adapter != nil && tr.adapter.LocalProfile() {
		if err := tr.adapter.VerifyService(runCtx, durationFromSeconds(idleSec)); err != nil {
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

func (tr *trialRun) executeWorkload(runCtx context.Context, budgets, workload map[string]any) error {
	if tr.opts.WorkspaceDB != nil && tr.store != nil {
		tr.telBuf = newTelemetryBuffer(tr.store.RunID())
	}
	tr.sampler = tr.deps.Sampler(&journalSamplerSink{journal: tr.store, clockNS: tr.clockNS, telBuf: tr.telBuf}, tr.cfg, asMap(tr.identity["environment"]), !tr.single)
	if tr.sampler != nil {
		if err := runCtx.Err(); err != nil {
			return err
		}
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
		WorkspaceDB: tr.opts.WorkspaceDB, TelemetryBuffer: tr.telBuf, TrialScopedDirty: true,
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

	if tr.single && tr.profile != nil && tr.profile.Kind == "check" {
		if err := ProbeService(runCtx, tr.execution, tr.adapter, tr.cfg, tr.store, budgets, tr.identity, optInt64Ptr(workload, "output_budget_tokens"), tr.deadline.Check); err != nil {
			return err
		}
		if hasID, err := tr.store.HasObservation("identity", "", ""); err != nil {
			return err
		} else if !hasID {
			if err := tr.store.Observe("identity", "post_probe", "", tr.identity); err != nil {
				return err
			}
		}
		tr.reason = "check_only_no_formal_cases"
	} else {
		if err := WarmupAndBaseline(runCtx, tr.execution, tr.cfg, tr.sampler); err != nil {
			return err
		}
		var cases []map[string]any
		var durProto map[string]any
		var capStop string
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
			durProto, capStop = tr.durationProtocol, asString(asMap(tr.plan["experiment"])["capacity_stop"])
		}
		if err := RunFormal(runCtx, tr.execution, tr.store, cases, durProto, capStop); err != nil {
			return err
		}
		if tr.single {
			if err := tr.deadline.Check(); err != nil {
				return err
			}
			if tr.opts.Diagnostic {
				tr.code, tr.reason = 3, "diagnostic_run_not_formal"
			}
		}
	}
	if err := tr.verifyEndService(runCtx); err != nil {
		tr.endServiceFailed = true
		return err
	}
	return tr.execution.CleanTrial()
}

func (tr *trialRun) classifyError(ctx context.Context, err error) (bool, error) {
	var ufe *evidence.UnsupportedFormatError
	if errors.As(err, &ufe) {
		tr.code, tr.reason = 2, "unsupported_format"
		return true, err
	}
	if tr.getSafetyReason() != "" || tr.deadline.Expired() || errors.Is(err, context.Canceled) || ctx.Err() != nil {
		if sr := tr.getSafetyReason(); sr != "" {
			tr.code, tr.reason = 3, sr
		} else if tr.deadline.Expired() {
			tr.code, tr.reason = 3, tr.deadline.Reason()
		} else {
			tr.code, tr.reason = 130, "user_cancelled"
		}
		if tr.single && tr.idleState != nil && tr.idleState.Pending && tr.lock != nil && !tr.lock.State().Dirty {
			kind := "run"
			if tr.profile != nil && tr.profile.Kind != "" {
				kind = tr.profile.Kind
			}
			ep := asMap(tr.cfg["endpoint"])
			epPID, _ := strictInt64(ep["server_pid"])
			epTicks, _ := strictInt64(ep["process_start_ticks"])
			if _, mErr := tr.lock.MarkDirty(tr.store.RunID(), asString(ep["url"]), epPID, epTicks, "initial_idle_unknown", kind); mErr != nil {
				tr.code, tr.reason = 4, safeErrorCode(mErr, "evidence_io_error")
			}
		}
		return false, nil
	}
	var (
		pe      *evidence.PreflightError
		hl      *hostlock.Error
		ce      *evidence.ContractError
		ev      *evidence.EvidenceError
		pathErr *os.PathError
	)
	if errors.As(err, &pe) || errors.As(err, &hl) || errors.As(err, &ce) {
		tr.code = 2
		if tr.execution != nil && tr.execution.FormalStarted {
			tr.code = 3
		}
		tr.reason = safeErrorCode(err, "preflight_blocked")
		return false, nil
	}
	if errors.As(err, &ev) || errors.As(err, &pathErr) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		tr.code, tr.reason = 4, safeErrorCode(err, "evidence_io_error")
		return false, nil
	}
	tr.code, tr.reason = 4, "tool_internal_error"
	return false, nil
}

func (tr *trialRun) execute(ctx context.Context) (TrialOutcome, error) {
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
			var biSummary map[string]any
			if tr.execution != nil {
				biSummary = tr.execution.TakePooledBlockIntervalsSummary()
			}
			tr.code, tr.reason = FinishTrial(FinishTrialParams{
				Store: tr.store, Adapter: tr.adapter, Sampler: tr.sampler, Identity: tr.identity,
				Environment: tr.deps.Environment, Code: tr.code, Reason: tr.reason,
				Lock: tr.lock, Locked: tr.locked, Safety: tr.safety,
				StartedAt: tr.startedAt, AllowedSeconds: tr.allowedSeconds, Single: tr.single,
				BlockIntervalsSummary: biSummary,
			})
		}()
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
	td, err := analysis.ReadTrial(tr.store.Dir(), analysis.ReadTrialOptions{AllowUnsealed: false})
	if tr.opts.WorkspaceDB != nil {
		tr.sealWorkspaceRun(td)
	}
	var summary map[string]any
	if err != nil {
		if !tr.single {
			return TrialOutcome{}, err
		}
		tr.code, tr.reason = 4, safeErrorCode(err, "evidence_reconstruction_failed")
	} else {
		summary = td.Summary
	}
	if tr.code == 0 && tr.execution != nil && tr.execution.Unscorable {
		tr.code = 3
		if tr.single {
			tr.reason = "unscorable_case"
		}
	}
	return TrialOutcome{
		Code: tr.code, RunID: tr.store.RunID(), Path: tr.store.Dir(),
		Summary: summary, Reason: tr.reason, Observation: ObservationManifest(tr.adapter), Trial: td,
	}, nil
}
