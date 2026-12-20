package runtime

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/analysis"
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
		diskPath = asString(asMap(cfg["output"])["root"])
	}
	sensors, ownsSensors, skipBoundarySMC := opts.Sensors, false, false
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
		var constsMu sync.Mutex
		var consts map[string]any
		if opts.EnvConstants != nil {
			consts = compactCopyMap(opts.EnvConstants)
		} else if opts.StartEnvironment != nil {
			consts = platforms.CaptureEnvConstants(opts.StartEnvironment)
		}
		envFn = func(ctx context.Context) (map[string]any, error) {
			constsMu.Lock()
			c := consts
			constsMu.Unlock()
			snap, err := baseEnvFn(ctx, c)
			if err != nil {
				return nil, err
			}
			if c == nil && len(snap) > 0 {
				captured := platforms.CaptureEnvConstants(snap)
				constsMu.Lock()
				if consts == nil {
					consts = captured
				}
				constsMu.Unlock()
			}
			return snap, nil
		}
	}
	diskFreeFn, memAvailFn, clockNS, nowUTC := opts.DiskFreeFn, opts.MemAvailableFn, opts.ClockNS, opts.NowUTC
	if diskFreeFn == nil {
		diskFreeFn = platforms.DiskFreeBytes
	}
	if memAvailFn == nil {
		memAvailFn = defaultMemAvailableBytes
	}
	if clockNS == nil {
		clockNS = evidence.MonotonicNS
	}
	if nowUTC == nil {
		nowUTC = func() time.Time { return time.Now().UTC() }
	}
	extFn := opts.ExternalCPUFn
	if extFn == nil && sc.MaxExternalCPUPercent != nil {
		ep := asMap(cfg["endpoint"])
		pid, _ := strictInt64(ep["server_pid"])
		ticks, _ := strictInt64(ep["process_start_ticks"])
		extFn = platforms.NewExternalCPUSampler(platforms.ExternalCPUSamplerOptions{
			ServerPID: int(pid), ProcessStartTicks: ticks, ProcRoot: opts.ProcRoot, ClockNS: clockNS,
		}).SamplePercent
	}
	intervalS := sc.IntervalSeconds
	if intervalS <= 0 {
		intervalS = defaultSafetyIntervalS
	}
	return &SafetyGuard{
		policy: sc, cfg: cfg, journal: journal, diskPath: diskPath, sysRoot: sysRoot,
		sensors: sensors, ownsSensors: ownsSensors, skipBoundarySMC: skipBoundarySMC,
		envFn: envFn, diskFreeFn: diskFreeFn, memAvailFn: memAvailFn, extCPUFn: extFn,
		guardFn: opts.GuardFn, clockNS: clockNS, nowUTC: nowUTC,
		intervalNS: int64(math.Round(intervalS * 1e9)),
	}
}

func (g *SafetyGuard) Metadata() map[string]any {
	return map[string]any{"policy": g.policyMap(), "sensors": g.sensors.Metadata(), "scope": safetyMetadataScope}
}

func (g *SafetyGuard) Last() map[string]any {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	if g.last == nil {
		return nil
	}
	return compactCopyMap(g.last)
}

func (g *SafetyGuard) Close() {
	if g == nil {
		return
	}
	g.Stop()
	if g.ownsSensors && g.sensors != nil {
		g.sensors.Close()
	}
}

func (g *SafetyGuard) StartMonitor(ctx context.Context, onTrip func(error)) {
	if g == nil {
		return
	}
	intervalS := g.policy.IntervalSeconds
	if intervalS <= 0 {
		intervalS = defaultSafetyIntervalS
	}
	mon := NewSafetyMonitor(durationFromSeconds(intervalS), func(runCtx context.Context) error { return g.Check(runCtx, "periodic") }, onTrip)
	g.stateMu.Lock()
	prev := g.monitor
	g.monitor = mon
	g.stateMu.Unlock()
	if prev != nil {
		prev.Stop()
	}
	mon.Start(ctx)
}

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

func (g *SafetyGuard) Check(ctx context.Context, stage string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	periodic := stage == "periodic"
	includeThermal := stage == "thermal" || stage == "end" || stage == "boundary_thermal"
	started := g.clockNS()
	utc := g.nowUTC().UTC().Format("2006-01-02T15:04:05.000000Z")
	var gap *int64
	if periodic {
		g.stateMu.Lock()
		if g.prevPeriodicNS != nil {
			d := started - *g.prevPeriodicNS
			gap = &d
		}
		v := started
		g.prevPeriodicNS = &v
		g.stateMu.Unlock()
	}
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
	g.collectMu.Lock()
	rows := []map[string]any{}
	if !g.skipBoundarySMC || periodic || includeThermal {
		if r := g.sensors.Collect("safety", nil); r != nil {
			rows = r
		}
	}
	env := map[string]any{}
	if g.policy.CheckEnvironment {
		var err error
		if env, err = g.envFn(ctx); err != nil {
			g.collectMu.Unlock()
			return err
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
	var pstateObs *int
	if g.policy.IntelPstateNoTurbo != nil {
		pstateObs = readIntelPstateNoTurbo(g.sysRoot)
	}
	g.collectMu.Unlock()

	obs := map[string]any{"temperature_samples": rows, "environment": env, "external_cpu_percent": nil}
	*obsOut = obs
	if extErr != nil {
		var pe *evidence.PreflightError
		if errors.As(extErr, &pe) {
			return extErr
		}
		return &evidence.PreflightError{Code: "external_cpu_source_unavailable", Message: extErr.Error()}
	}
	if hasExt {
		obs["external_cpu_percent"] = extPct
	}
	if g.policy.IntelPstateNoTurbo != nil {
		var val any
		if pstateObs != nil {
			val = int64(*pstateObs)
		}
		obs["intel_pstate_no_turbo"] = map[string]any{"source": pstateNoTurboRelPath, "value": val}
		if pstateObs == nil {
			return &evidence.PreflightError{Code: "intel_pstate_safety_source_unavailable"}
		}
		if *pstateObs != *g.policy.IntelPstateNoTurbo {
			return &evidence.PreflightError{Code: "intel_pstate_safety_condition_changed"}
		}
	}
	if hasExt && g.policy.MaxExternalCPUPercent != nil && extPct > *g.policy.MaxExternalCPUPercent {
		return &evidence.PreflightError{Code: "external_cpu_safety_threshold_reached"}
	}
	if g.policy.CheckEnvironment {
		adm := EnvironmentAdmission(asMap(g.cfg["conditions"]), env, false, g.policy.EnvironmentAdmission)
		if blockers, _ := adm["blockers"].([]string); len(blockers) > 0 {
			return &evidence.PreflightError{Code: "environment_safety_condition_changed"}
		}
	}
	return nil
}

func (g *SafetyGuard) recordTrace(started int64, utc string, gap *int64, periodic bool, err error, obs map[string]any) error {
	if g.journal == nil {
		return nil
	}
	g.stateMu.Lock()
	g.sequence++
	seq := g.sequence
	g.stateMu.Unlock()
	trigger, outcome := "boundary", "passed"
	if periodic {
		trigger = "periodic"
	}
	var gapVal, errMap, obsVal any
	if gap != nil {
		gapVal = *gap
	}
	if err != nil {
		outcome = "error"
		var pe *evidence.PreflightError
		if errors.As(err, &pe) {
			errMap = map[string]any{"type": "PreflightError", "reason": pe.Code}
		} else {
			errMap = map[string]any{"type": "RuntimeError", "reason": nil}
		}
	}
	if obs != nil {
		obsVal = obs
	}
	return g.journal.AppendSafetyCheck(map[string]any{
		"definition": safetyTraceDefinition, "run_id": g.journal.RunID(), "clock_id": g.journal.ClockID(),
		"sequence": seq, "utc": utc, "check_started_ns": started, "check_finished_ns": g.clockNS(),
		"trigger": trigger, "configured_interval_ns": g.intervalNS, "periodic_start_gap_ns": gapVal,
		"outcome": outcome, "error": errMap, "observation": obsVal,
	})
}

func (g *SafetyGuard) policyMap() map[string]any {
	if g.policy.RawPolicy != nil {
		return compactCopyMap(g.policy.RawPolicy)
	}
	var maxExt any
	if g.policy.MaxExternalCPUPercent != nil {
		maxExt = *g.policy.MaxExternalCPUPercent
	}
	out := map[string]any{
		"interval_seconds": g.policy.IntervalSeconds, "check_environment": g.policy.CheckEnvironment,
		"max_external_cpu_percent": maxExt,
	}
	if g.policy.IntelPstateNoTurbo != nil {
		out["intel_pstate_no_turbo"] = int64(*g.policy.IntelPstateNoTurbo)
	}
	return out
}

// SafetyMonitor runs periodic safety checks in a single goroutine and invokes onTrip at most once.
type SafetyMonitor struct {
	interval time.Duration
	check    func(context.Context) error
	onTrip   func(error)
	mu       sync.Mutex
	started  bool
	stopped  bool
	stopCh   chan struct{}
	doneCh   chan struct{}
	cancel   context.CancelFunc
}

func NewSafetyMonitor(interval time.Duration, check func(context.Context) error, onTrip func(error)) *SafetyMonitor {
	if interval <= 0 {
		interval = durationFromSeconds(defaultSafetyIntervalS)
	}
	return &SafetyMonitor{interval: interval, check: check, onTrip: onTrip}
}

func (m *SafetyMonitor) Start(ctx context.Context) {
	if m == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.started, m.stopped = true, false
	m.stopCh, m.doneCh, m.cancel = make(chan struct{}), make(chan struct{}), cancel
	stopCh, doneCh := m.stopCh, m.doneCh
	m.mu.Unlock()
	go func() {
		defer close(doneCh)
		timer := time.NewTimer(m.interval)
		defer timer.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-runCtx.Done():
				return
			case <-timer.C:
			}
			if err := m.check(runCtx); err != nil {
				m.mu.Lock()
				stopping := m.stopped || runCtx.Err() != nil
				m.mu.Unlock()
				if stopping && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
					return
				}
				if m.onTrip != nil {
					var pe *evidence.PreflightError
					if errors.As(err, &pe) {
						m.onTrip(err)
					} else {
						m.onTrip(&evidence.PreflightError{Code: "runtime_safety_check_failed", Message: err.Error()})
					}
				}
				return
			}
			timer.Reset(m.interval)
		}
	}()
}

func (m *SafetyMonitor) Stop() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if !m.started {
		m.stopped = true
		m.mu.Unlock()
		return
	}
	if !m.stopped {
		m.stopped = true
		close(m.stopCh)
	}
	cancel, doneCh := m.cancel, m.doneCh
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if doneCh != nil {
		<-doneCh
	}
}

// EnvironmentAdmission evaluates frozen environment conditions against a live snapshot.
func EnvironmentAdmission(conditions, environment map[string]any, diagnostic bool, policy map[string]any) map[string]any {
	legacy := environmentMismatches(conditions, environment)
	source := "plan"
	if policy == nil {
		source = "config"
		policy = asMap(conditions["environment_admission"])
	}
	diffs := []string{}
	for _, f := range []string{"ac_online", "profile", "governor", "epp", "macos_power_policy"} {
		if condVal, exists := conditions[f]; exists {
			if envVal := environment[f]; envVal == nil || !evidence.ValuesEqual(envVal, condVal) {
				diffs = append(diffs, f)
			}
		}
	}
	var required, blockers []string
	if policy == nil {
		required, blockers = append([]string{}, legacy...), append([]string{}, legacy...)
	} else {
		required, blockers = toStringSlice(policy["required_fields"]), []string{}
		for _, f := range required {
			if envVal := environment[f]; envVal == nil || !evidence.ValuesEqual(envVal, conditions[f]) {
				blockers = append(blockers, f)
			}
		}
	}
	policySource := "legacy"
	if policy != nil {
		policySource = source
	}
	if diagnostic {
		blockers = []string{}
	}
	var policyVal any
	if policy != nil {
		policyVal = policy
	}
	return map[string]any{
		"definition": "environment-admission.v2", "diagnostic": diagnostic,
		"policy_source": policySource, "policy": policyVal,
		"differences": diffs, "required_fields": required, "blockers": blockers,
	}
}

func environmentMismatches(conditions, environment map[string]any) []string {
	allowedUnknown := map[string]bool{}
	if asBool(conditions["allow_unknown_environment"]) {
		switch asString(environment["platform"]) {
		case "Windows":
			allowedUnknown = map[string]bool{"ac_online": true, "profile": true, "governor": true, "epp": true}
		case "Darwin":
			allowedUnknown = map[string]bool{"profile": true, "governor": true, "epp": true}
		}
	}
	res := []string{}
	for _, f := range []string{"ac_online", "profile", "governor", "epp"} {
		if !analysis.RequiresEnvMatch(conditions, f) {
			continue
		}
		if envVal := environment[f]; !(allowedUnknown[f] && envVal == nil) && (envVal == nil || !evidence.ValuesEqual(envVal, conditions[f])) {
			res = append(res, f)
		}
	}
	if condPP, exists := conditions["macos_power_policy"]; exists {
		obs := environment["macos_power_policy"]
		if asString(environment["platform"]) != "Darwin" || !analysis.ValidPowerPolicy(obs) || !evidence.ValuesEqual(obs, condPP) {
			res = append(res, "macos_power_policy")
		}
	}
	return res
}

func resolveSafetyConfig(cfg map[string]any, opts SafetyOptions) SafetyConfig {
	if opts.Config != nil {
		sc := *opts.Config
		if sc.EnvironmentAdmission == nil {
			sc.EnvironmentAdmission = opts.EnvironmentAdmission
		}
		return sc
	}
	raw := opts.Policy
	if raw == nil && cfg != nil {
		raw = asMap(cfg["safety"])
	}
	sc := SafetyConfig{IntervalSeconds: defaultSafetyIntervalS, EnvironmentAdmission: opts.EnvironmentAdmission}
	if raw != nil {
		sc.RawPolicy = compactCopyMap(raw)
		if f, ok := asFloat64(raw["interval_seconds"]); ok && f > 0 {
			sc.IntervalSeconds = f
		}
		sc.CheckEnvironment = asBool(raw["check_environment"])
		if f, ok := asFloat64(raw["max_external_cpu_percent"]); ok {
			sc.MaxExternalCPUPercent = &f
		}
		if v, ok := strictInt64(raw["intel_pstate_no_turbo"]); ok {
			iv := int(v)
			sc.IntelPstateNoTurbo = &iv
		}
	}
	budget := opts.Budget
	if budget == nil && cfg != nil {
		budget = asMap(cfg["output"])
	}
	if v, ok := strictInt64(budget["min_disk_bytes"]); ok && v > 0 {
		sc.MinDiskBytes = v
	}
	if v, ok := strictInt64(budget["min_available_memory_bytes"]); ok && v > 0 {
		sc.MinAvailableMemoryBytes = v
	}
	return sc
}

func readIntelPstateNoTurbo(sysRoot string) *int {
	f, err := os.Open(evidence.JoinRaw(sysRoot, pstateNoTurboRelPath))
	if err != nil {
		return nil
	}
	defer f.Close()
	buf := make([]byte, 16)
	n, _ := io.ReadFull(f, buf)
	raw := strings.TrimSpace(string(buf[:n]))
	if raw != "0" && raw != "1" {
		return nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return nil
	}
	return &v
}
