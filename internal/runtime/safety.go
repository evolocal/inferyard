package runtime

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const (
	safetyTraceDefinition  = "safety_check_trace.v1"
	safetyMetadataScope    = "temperature_environment_and_host_busy_cpu_minus_service_cpu"
	pstateNoTurboRelPath   = "devices/system/cpu/intel_pstate/no_turbo"
	defaultSafetyIntervalS = 5.0
)

// SafetySensorSource provides temperature sensor metadata and readings for SafetyGuard.
type SafetySensorSource interface {
	Metadata() map[string]any
	Collect(phase string, key any) []map[string]any
	Close()
}

// SafetyConfig declares the frozen safety policy and resource thresholds checked by SafetyGuard.
type SafetyConfig struct {
	IntervalSeconds         float64
	CheckEnvironment        bool
	MaxExternalCPUPercent   *float64
	IntelPstateNoTurbo      *int
	MinDiskBytes            int64
	MinAvailableMemoryBytes int64
	EnvironmentAdmission    map[string]any
	RawPolicy               map[string]any
}

// SafetyOptions configures optional overrides and test seams for NewSafetyGuard.
type SafetyOptions struct {
	Policy               map[string]any
	Config               *SafetyConfig
	Budget               map[string]any
	EnvironmentAdmission map[string]any
	DiskPath             string
	SysRoot              string
	ProcRoot             string
	Sensors              SafetySensorSource
	StartEnvironment     map[string]any
	EnvConstants         map[string]any
	EnvironmentFn        func(ctx context.Context) (map[string]any, error)
	EnvironmentWithConst func(ctx context.Context, constants map[string]any) (map[string]any, error)
	DiskFreeFn           func(path string) (int64, error)
	MemAvailableFn       func(ctx context.Context) (int64, error)
	ExternalCPUFn        func() (float64, bool, error)
	GuardFn              func(ctx context.Context, periodic bool) error
	ClockNS              func() int64
	NowUTC               func() time.Time
}

type safetyReadings struct {
	rows           []map[string]any
	environment    map[string]any
	hasExternal    bool
	externalPct    float64
	externalErr    error
	hasPstate      bool
	pstateObserved *int
}

// SafetyGuard enforces opt-in frozen runtime safety checks and records safety-checks.jsonl traces.
type SafetyGuard struct {
	policy          SafetyConfig
	cfg             map[string]any
	journal         *evidence.TrialJournal
	diskPath        string
	sysRoot         string
	sensors         SafetySensorSource
	ownsSensors     bool
	skipBoundarySMC bool
	envFn           func(ctx context.Context) (map[string]any, error)
	diskFreeFn      func(path string) (int64, error)
	memAvailFn      func(ctx context.Context) (int64, error)
	extCPUFn        func() (float64, bool, error)
	guardFn         func(ctx context.Context, periodic bool) error
	clockNS         func() int64
	nowUTC          func() time.Time
	intervalNS      int64

	collectMu      sync.Mutex
	extInitialized bool
	stateMu        sync.Mutex
	last           map[string]any
	sequence       int64
	prevPeriodicNS *int64
	monitor        *SafetyMonitor
}

// NewSafetyGuard constructs a SafetyGuard bound to cfg and an optional TrialJournal.
func NewSafetyGuard(cfg map[string]any, journal *evidence.TrialJournal, opts SafetyOptions) *SafetyGuard {
	sc := resolveSafetyConfig(cfg, opts)
	sysRoot := opts.SysRoot
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	diskPath := opts.DiskPath
	if diskPath == "" && journal != nil {
		diskPath = journal.Dir()
	}
	if diskPath == "" {
		if out := asMap(cfg["output"]); out != nil {
			diskPath = asString(out["root"])
		}
	}
	sensors := opts.Sensors
	ownsSensors := false
	skipBoundarySMC := false
	if sensors == nil {
		sensors, skipBoundarySMC = newDefaultTempSensors(sysRoot)
		ownsSensors = true
	}
	envFn := opts.EnvironmentFn
	if envFn == nil {
		baseEnvFn := opts.EnvironmentWithConst
		if baseEnvFn == nil {
			baseEnvFn = platforms.EnvironmentSnapshot
		}
		var envConstsMu sync.Mutex
		var envConsts map[string]any
		if opts.EnvConstants != nil {
			envConsts, _ = deepCopyAny(opts.EnvConstants).(map[string]any)
		} else if opts.StartEnvironment != nil {
			envConsts = platforms.CaptureEnvConstants(opts.StartEnvironment)
		}
		envFn = func(ctx context.Context) (map[string]any, error) {
			envConstsMu.Lock()
			consts := envConsts
			envConstsMu.Unlock()
			snap, err := baseEnvFn(ctx, consts)
			if err != nil {
				return nil, err
			}
			if consts == nil && len(snap) > 0 {
				captured := platforms.CaptureEnvConstants(snap)
				envConstsMu.Lock()
				if envConsts == nil {
					envConsts = captured
				}
				envConstsMu.Unlock()
			}
			return snap, nil
		}
	}
	diskFreeFn := opts.DiskFreeFn
	if diskFreeFn == nil {
		diskFreeFn = platforms.DiskFreeBytes
	}
	memAvailFn := opts.MemAvailableFn
	if memAvailFn == nil {
		memAvailFn = defaultMemAvailableBytes
	}
	clockNS := opts.ClockNS
	if clockNS == nil {
		start := time.Now()
		base := start.UnixNano()
		clockNS = func() int64 { return base + time.Since(start).Nanoseconds() }
	}
	nowUTC := opts.NowUTC
	if nowUTC == nil {
		nowUTC = func() time.Time { return time.Now().UTC() }
	}
	extFn := opts.ExternalCPUFn
	if extFn == nil && sc.MaxExternalCPUPercent != nil {
		var pid int
		var ticks int64
		if ep := asMap(cfg["endpoint"]); ep != nil {
			if p, ok := strictInt64(ep["server_pid"]); ok {
				pid = int(p)
			}
			if t, ok := strictInt64(ep["process_start_ticks"]); ok {
				ticks = t
			}
		}
		sampler := platforms.NewExternalCPUSampler(platforms.ExternalCPUSamplerOptions{
			ServerPID:         pid,
			ProcessStartTicks: ticks,
			ProcRoot:          opts.ProcRoot,
			ClockNS:           clockNS,
		})
		extFn = sampler.SamplePercent
	}
	intervalS := sc.IntervalSeconds
	if intervalS <= 0 {
		intervalS = defaultSafetyIntervalS
	}
	return &SafetyGuard{
		policy:          sc,
		cfg:             cfg,
		journal:         journal,
		diskPath:        diskPath,
		sysRoot:         sysRoot,
		sensors:         sensors,
		ownsSensors:     ownsSensors,
		skipBoundarySMC: skipBoundarySMC,
		envFn:           envFn,
		diskFreeFn:      diskFreeFn,
		memAvailFn:      memAvailFn,
		extCPUFn:        extFn,
		guardFn:         opts.GuardFn,
		clockNS:         clockNS,
		nowUTC:          nowUTC,
		intervalNS:      int64(math.Round(intervalS * 1e9)),
	}
}

// Metadata returns the safety_policy prepare observation payload matching safety.py:metadata.
func (g *SafetyGuard) Metadata() map[string]any {
	return map[string]any{
		"policy":  g.policyMap(),
		"sensors": g.sensors.Metadata(),
		"scope":   safetyMetadataScope,
	}
}

// Last returns a defensive copy of the most recent safety observation map, or nil.
func (g *SafetyGuard) Last() map[string]any {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	if g.last == nil {
		return nil
	}
	cp, _ := deepCopyAny(g.last).(map[string]any)
	return cp
}

// Close stops any active monitor and closes owned sensor handles.
func (g *SafetyGuard) Close() {
	if g == nil {
		return
	}
	g.Stop()
	if g.ownsSensors && g.sensors != nil {
		g.sensors.Close()
	}
}

// StartMonitor starts an async periodic monitor goroutine at policy.IntervalSeconds.
func (g *SafetyGuard) StartMonitor(ctx context.Context, onTrip func(error)) {
	if g == nil {
		return
	}
	intervalS := g.policy.IntervalSeconds
	if intervalS <= 0 {
		intervalS = defaultSafetyIntervalS
	}
	mon := NewSafetyMonitor(
		time.Duration(intervalS*float64(time.Second)),
		func(runCtx context.Context) error { return g.Check(runCtx, "periodic") },
		onTrip,
	)
	g.stateMu.Lock()
	prev := g.monitor
	g.monitor = mon
	g.stateMu.Unlock()
	if prev != nil {
		prev.Stop()
	}
	mon.Start(ctx)
}

// Stop stops any running periodic monitor goroutine and waits for exit.
func (g *SafetyGuard) Stop() {
	if g == nil {
		return
	}
	g.stateMu.Lock()
	mon := g.monitor
	g.monitor = nil
	g.stateMu.Unlock()
	if mon != nil {
		mon.Stop()
	}
}

// Check runs one safety check pass (stage "periodic" for monitor ticks, "thermal"/"end" to force
// thermal reads on macOS boundaries, or any other stage for standard boundary checks) and records
// the trace row via journal.AppendSafetyCheck.
func (g *SafetyGuard) Check(ctx context.Context, stage string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	periodic := stage == "periodic"
	includeThermal := stage == "thermal" || stage == "end" || stage == "boundary_thermal"

	started, utc, gap := g.beginTrace(periodic)
	var obs map[string]any
	checkErr := g.runCheck(ctx, periodic, includeThermal, &obs)
	if (errors.Is(checkErr, context.Canceled) || errors.Is(checkErr, context.DeadlineExceeded)) && ctx.Err() != nil {
		return checkErr
	}
	g.stateMu.Lock()
	g.last = obs
	g.stateMu.Unlock()

	if recErr := g.recordTrace(started, utc, gap, periodic, checkErr, obs); recErr != nil && checkErr == nil {
		return recErr
	}
	return checkErr
}

func (g *SafetyGuard) runCheck(ctx context.Context, periodic, includeThermal bool, obsOut *map[string]any) error {
	if g.policy.MinDiskBytes > 0 && g.diskPath != "" {
		free, err := g.diskFreeFn(platforms.ExistingAncestor(g.diskPath))
		if err != nil {
			return err
		}
		if free < g.policy.MinDiskBytes {
			return &evidence.PreflightError{Code: "disk_safety_budget_reached"}
		}
	}
	if g.policy.MinAvailableMemoryBytes > 0 {
		avail, err := g.memAvailFn(ctx)
		if err != nil {
			var pe *evidence.PreflightError
			if errors.As(err, &pe) {
				return err
			}
			return &evidence.PreflightError{Code: "system_memory_unavailable", Message: err.Error()}
		}
		if avail < g.policy.MinAvailableMemoryBytes {
			return &evidence.PreflightError{Code: "memory_safety_budget_reached"}
		}
	}
	if g.guardFn != nil {
		if err := g.guardFn(ctx, periodic); err != nil {
			return err
		}
	}
	readings, err := g.collectReadings(ctx, periodic, includeThermal)
	if err != nil {
		return err
	}
	obs, applyErr := g.applyReadings(readings)
	*obsOut = obs
	return applyErr
}

func (g *SafetyGuard) collectReadings(ctx context.Context, periodic, includeThermal bool) (safetyReadings, error) {
	g.collectMu.Lock()
	defer g.collectMu.Unlock()

	var rows []map[string]any
	if g.skipBoundarySMC && !periodic && !includeThermal {
		rows = []map[string]any{}
	} else {
		rows = g.sensors.Collect("safety", nil)
		if rows == nil {
			rows = []map[string]any{}
		}
	}
	env := map[string]any{}
	if g.policy.CheckEnvironment {
		var err error
		env, err = g.envFn(ctx)
		if err != nil {
			return safetyReadings{}, err
		}
		if env == nil {
			env = map[string]any{}
		}
	}
	var hasExt bool
	var extPct float64
	var extErr error
	if g.extCPUFn != nil && (periodic || !g.extInitialized) {
		g.extInitialized = true
		extPct, hasExt, extErr = g.extCPUFn()
	}
	hasPstate := g.policy.IntelPstateNoTurbo != nil
	var pstateObs *int
	if hasPstate {
		pstateObs = readIntelPstateNoTurbo(g.sysRoot)
	}
	return safetyReadings{
		rows: rows, environment: env,
		hasExternal: hasExt, externalPct: extPct, externalErr: extErr,
		hasPstate: hasPstate, pstateObserved: pstateObs,
	}, nil
}

func (g *SafetyGuard) applyReadings(r safetyReadings) (map[string]any, error) {
	obs := map[string]any{
		"temperature_samples":  r.rows,
		"environment":          r.environment,
		"external_cpu_percent": nil,
	}
	if r.externalErr != nil {
		var pe *evidence.PreflightError
		if errors.As(r.externalErr, &pe) {
			return obs, r.externalErr
		}
		return obs, &evidence.PreflightError{Code: "external_cpu_source_unavailable", Message: r.externalErr.Error()}
	}
	if r.hasExternal {
		obs["external_cpu_percent"] = r.externalPct
	}
	if r.hasPstate {
		var val any
		if r.pstateObserved != nil {
			val = int64(*r.pstateObserved)
		}
		obs["intel_pstate_no_turbo"] = map[string]any{"source": pstateNoTurboRelPath, "value": val}
		if r.pstateObserved == nil {
			return obs, &evidence.PreflightError{Code: "intel_pstate_safety_source_unavailable"}
		}
		if *r.pstateObserved != *g.policy.IntelPstateNoTurbo {
			return obs, &evidence.PreflightError{Code: "intel_pstate_safety_condition_changed"}
		}
	}
	if r.hasExternal && g.policy.MaxExternalCPUPercent != nil && r.externalPct > *g.policy.MaxExternalCPUPercent {
		return obs, &evidence.PreflightError{Code: "external_cpu_safety_threshold_reached"}
	}
	if g.policy.CheckEnvironment {
		adm := EnvironmentAdmission(asMap(g.cfg["conditions"]), r.environment, false, g.policy.EnvironmentAdmission)
		if blockers, _ := adm["blockers"].([]string); len(blockers) > 0 {
			return obs, &evidence.PreflightError{Code: "environment_safety_condition_changed"}
		}
	}
	return obs, nil
}
