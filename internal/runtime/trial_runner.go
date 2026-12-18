package runtime

import (
	"context"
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

// AdapterFactoryFunc builds an inference server Adapter for cfg and opts.
type AdapterFactoryFunc func(cfg map[string]any, opts adapters.Options) (adapters.Adapter, error)

// SamplerFactoryFunc constructs a LiveSampler bound to sink, cfg, and run-start environment.
type SamplerFactoryFunc func(sink platforms.TrialSamplerSink, cfg map[string]any, startEnv map[string]any, batch bool) platforms.LiveSampler

// PreflightFunc executes static host/process/file preflight for cfg.
type PreflightFunc func(ctx context.Context, cfg map[string]any, opts PreflightOptions) (PreflightResult, error)

// GuardFunc verifies bound files and live service process identity.
type GuardFunc func(ctx context.Context, cfg map[string]any, files []config.FileIdentity) error

// EnvironmentFunc captures a live environment snapshot.
type EnvironmentFunc func(ctx context.Context) (map[string]any, error)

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

// TrialOptions configures RunTrial for both single-service and batch trials (and W4b ABBA diagnostic arms).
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

// RunTrial executes one complete trial lifecycle matching runtime/trial_runner.py:run_trial.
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
	opts                TrialOptions
	plan                map[string]any
	trialID             string
	cfg                 map[string]any
	bundle              map[string]any
	single              bool
	profile             *SingleProfile
	deps                TrialDependencies
	defaultPreflight    bool
	defaultGuardUsed    bool
	defaultEnvUsed      bool
	initialGuardChecked bool
	store               *evidence.TrialJournal
	trial               map[string]any
	selected            []string
	durationProtocol    map[string]any
	strictOutput        bool
	cacheProtocol       string
	scorerSHA256        string
	redactor            *redaction.Redactor
	startedAt           time.Time
	allowedSeconds      float64
	secret              string
	clockNS             func() int64
	lock                *hostlock.Lock
	locked              bool
	adapter             adapters.Adapter
	sampler             platforms.LiveSampler
	execution           *TrialRequests
	safety              *SafetyGuard
	preflightRes        PreflightResult
	identity            map[string]any
	files               []config.FileIdentity
	preflightLocalBound bool
	preflightPrismBound bool
	deadline            *TrialDeadline
	idleState           *InitialIdle
	telBuf              *telemetryBuffer
	endServiceFailed    bool
	code                int
	reason              string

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
	if !single && runtime.GOOS == "windows" && opts.Dependencies == nil {
		adapterID := asString(asMap(cfg["engine"])["adapter"])
		if !slices.Contains(adapters.WindowsBatchAdapters, adapterID) {
			return nil, &evidence.PreflightError{Code: "windows_phase2_live_not_supported"}
		}
	}
	deps := TrialDependencies{}
	if opts.Dependencies != nil {
		deps = *opts.Dependencies
	}
	defaultPreflight := deps.Preflight == nil
	if deps.Preflight == nil {
		deps.Preflight = StaticPreflight
	}
	if deps.Adapter == nil {
		deps.Adapter = defaultAdapterFactory
	}
	if deps.Sampler == nil {
		deps.Sampler = defaultSamplerFactory
	}
	defaultGuardUsed := deps.Guard == nil
	if deps.Guard == nil {
		if defaultPreflight {
			deps.Guard = defaultGuard
		} else {
			deps.Guard = filesOnlyGuard
		}
	}
	defaultEnvUsed := deps.Environment == nil
	if deps.Environment == nil {
		deps.Environment = func(ctx context.Context) (map[string]any, error) {
			return platforms.EnvironmentSnapshot(ctx, nil)
		}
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
		tr.store = opts.Profile.Store
		tr.startedAt = opts.Profile.StartedAt
		tr.allowedSeconds = opts.Profile.AllowedSeconds
		tr.secret = opts.Profile.Secret
		tr.selected = append([]string(nil), opts.Profile.Selected...)
		tr.strictOutput = opts.Profile.StrictOutput
		tr.cacheProtocol = opts.Profile.CacheProtocol
		tr.scorerSHA256 = opts.Profile.ScorerSHA256
		tr.redactor = redaction.NewRedactor(opts.Profile.Secret)
		tr.idleState = &InitialIdle{}
	} else {
		opened, allowed, startedAt, secret, err := openBatchTrialStore(opts, cfg, bundle, clk)
		if err != nil {
			return nil, err
		}
		tr.store = opened.journal
		tr.trial = opened.trial
		tr.selected = opened.selected
		tr.durationProtocol = opened.durationProtocol
		tr.strictOutput = opened.strictOutput
		tr.cacheProtocol = opened.cacheProtocol
		tr.scorerSHA256 = opened.scorerSHA256
		tr.redactor = opened.redactor
		tr.startedAt = startedAt
		tr.allowedSeconds = allowed
		tr.secret = secret
	}
	tr.deadline = NewTrialDeadline(tr.startedAt, tr.allowedSeconds, tr.profile)
	return tr, nil
}

func openBatchTrialStore(
	opts TrialOptions,
	cfg, bundle map[string]any,
	clockNS func() int64,
) (*openedTrialStore, float64, time.Time, string, error) {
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
	expProfile := asString(asMap(opts.Plan["experiment"])["profile"])
	if err := config.ValidateWorkloadInputs(workload, cfg, bundle, expProfile); err != nil {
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
