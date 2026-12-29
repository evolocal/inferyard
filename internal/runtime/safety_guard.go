package runtime

import (
	"cmp"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const (
	pstateNoTurboRelPath         = "devices/system/cpu/intel_pstate/no_turbo"
	periodicThermalMinIntervalNS = int64(5 * time.Second)
)

type SafetySensorSource interface {
	Metadata() M
	Collect(phase string, key any) []M
	Close()
}

type filteredTempSensors struct {
	meta    func() M
	collect func(any, any) []M
	closeFn func()
}

func (s *filteredTempSensors) Metadata() M {
	meta := s.meta()
	if meta == nil {
		return M{"sources": []M{}}
	}
	cp, out := compactCopyMap(meta), []M{}
	for _, src := range asMapSlice(cp["sources"]) {
		if asString(src["metric_name"]) == "temperature" {
			out = append(out, src)
		}
	}
	cp["sources"] = out
	return cp
}

func (s *filteredTempSensors) Collect(phase string, key any) []M {
	out := []M{}
	for _, r := range s.collect(phase, key) {
		if m, ok := r["metric_name"]; !ok || asString(m) == "temperature" {
			out = append(out, r)
		}
	}
	return out
}

func (s *filteredTempSensors) Close() {
	if s.closeFn != nil {
		s.closeFn()
	}
}

type SafetyOptions struct {
	Policy, Budget, EnvironmentAdmission, StartEnvironment, EnvConstants M
	DiskPath, SysRoot, ProcRoot                                          string
	Sensors                                                              SafetySensorSource
	EnvironmentFn                                                        func(ctx context.Context) (M, error)
	EnvironmentWithConst                                                 func(ctx context.Context, constants M) (M, error)
	DiskFreeFn                                                           func(path string) (int64, error)
	MemAvailableFn                                                       func(ctx context.Context) (int64, error)
	ExternalCPUFn                                                        func() (float64, bool, error)
	GuardFn                                                              func(ctx context.Context, periodic bool) error
	ClockNS                                                              func() int64
	NowUTC                                                               func() time.Time
}

type SafetyGuard struct {
	intervalS                                                                                  float64
	checkEnv, ownsSensors, skipBoundarySMC, extInitialized, monRunning, hasPrevPer, hasThermal bool
	maxExtCPU                                                                                  *float64
	intelPstateNoTurbo                                                                         *int
	minDiskBytes, minAvailMemBytes, intervalNS, sequence, prevPeriodicNS, lastThermalNS        int64
	envAdmission, rawPolicy, cfg, last                                                         M
	journal                                                                                    *evidence.TrialJournal
	diskPath, sysRoot                                                                          string
	sensors                                                                                    SafetySensorSource
	envFn                                                                                      func(ctx context.Context) (M, error)
	diskFreeFn                                                                                 func(path string) (int64, error)
	memAvailFn                                                                                 func(ctx context.Context) (int64, error)
	extCPUFn                                                                                   func() (float64, bool, error)
	guardFn                                                                                    func(ctx context.Context, periodic bool) error
	clockNS                                                                                    func() int64
	nowUTC                                                                                     func() time.Time
	collectMu, stateMu                                                                         sync.Mutex
	monCancel                                                                                  context.CancelFunc
	monStopCh, monDoneCh                                                                       chan struct{}
}

func NewSafetyGuard(cfg M, journal *evidence.TrialJournal, opts SafetyOptions) *SafetyGuard {
	raw, budget := firstMap(opts.Policy, asMap(cfg["safety"])), firstMap(opts.Budget, asMap(cfg["output"]))
	g := &SafetyGuard{
		intervalS: 5.0, envAdmission: opts.EnvironmentAdmission, cfg: cfg, journal: journal,
		sysRoot: cmp.Or(opts.SysRoot, "/sys"), diskPath: opts.DiskPath, sensors: opts.Sensors,
		diskFreeFn: pick(opts.DiskFreeFn != nil, opts.DiskFreeFn, platforms.DiskFreeBytes),
		memAvailFn: pick(opts.MemAvailableFn != nil, opts.MemAvailableFn, defaultMemAvailableBytes),
		extCPUFn:   opts.ExternalCPUFn, guardFn: opts.GuardFn,
		clockNS: pick(opts.ClockNS != nil, opts.ClockNS, evidence.MonotonicNS),
		nowUTC:  pick(opts.NowUTC != nil, opts.NowUTC, func() time.Time { return time.Now().UTC() }),
	}
	if raw != nil {
		g.rawPolicy, g.checkEnv = compactCopyMap(raw), asBool(raw["check_environment"])
		if f, ok := asFloat64(raw["interval_seconds"]); ok && f > 0 {
			g.intervalS = f
		}
		if f, ok := asFloat64(raw["max_external_cpu_percent"]); ok {
			g.maxExtCPU = &f
		}
		if v, ok := strictInt64(raw["intel_pstate_no_turbo"]); ok {
			iv := int(v)
			g.intelPstateNoTurbo = &iv
		}
	}
	posInt64 := func(k string) int64 { v, _ := strictInt64(budget[k]); return max(v, 0) }
	g.minDiskBytes, g.minAvailMemBytes = posInt64("min_disk_bytes"), posInt64("min_available_memory_bytes")
	if g.diskPath == "" && journal != nil {
		g.diskPath = journal.Dir()
	}
	g.diskPath = cmp.Or(g.diskPath, asString(asMap(cfg["output"])["root"]))
	if g.sensors == nil {
		g.sensors, g.skipBoundarySMC = newDefaultTempSensors(g.sysRoot)
		g.ownsSensors = true
	}
	if g.envFn = opts.EnvironmentFn; g.envFn == nil {
		baseEnv := pick(opts.EnvironmentWithConst != nil, opts.EnvironmentWithConst, platforms.EnvironmentSnapshot)
		var cMu sync.Mutex
		var consts M
		if opts.EnvConstants != nil {
			consts = compactCopyMap(opts.EnvConstants)
		} else if opts.StartEnvironment != nil {
			consts = platforms.CaptureEnvConstants(opts.StartEnvironment)
		}
		g.envFn = func(ctx context.Context) (M, error) {
			cMu.Lock()
			c := consts
			cMu.Unlock()
			snap, err := baseEnv(ctx, c)
			if err == nil && c == nil && len(snap) > 0 {
				captured := platforms.CaptureEnvConstants(snap)
				cMu.Lock()
				consts = firstMap(consts, captured)
				cMu.Unlock()
			}
			return snap, err
		}
	}
	if g.extCPUFn == nil && g.maxExtCPU != nil {
		_, pid, ticks := endpointProc(cfg)
		g.extCPUFn = platforms.NewExternalCPUSampler(platforms.ExternalCPUSamplerOptions{ServerPID: int(pid), ProcessStartTicks: ticks, ProcRoot: opts.ProcRoot, ClockNS: g.clockNS}).SamplePercent
	}
	g.intervalNS = int64(math.Round(g.intervalS * 1e9))
	return g
}

func (g *SafetyGuard) Metadata() M {
	pol := compactCopyMap(g.rawPolicy)
	if g.rawPolicy == nil {
		pol = M{"interval_seconds": g.intervalS, "check_environment": g.checkEnv, "max_external_cpu_percent": nil}
		if g.maxExtCPU != nil {
			pol["max_external_cpu_percent"] = *g.maxExtCPU
		}
		if g.intelPstateNoTurbo != nil {
			pol["intel_pstate_no_turbo"] = int64(*g.intelPstateNoTurbo)
		}
	}
	return M{"policy": pol, "sensors": g.sensors.Metadata(), "scope": "temperature_environment_and_host_busy_cpu_minus_service_cpu"}
}

func (g *SafetyGuard) Last() M {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return pick(g.last != nil, compactCopyMap(g.last), M(nil))
}

func (g *SafetyGuard) Close() {
	if g != nil {
		g.Stop()
		if g.ownsSensors && g.sensors != nil {
			g.sensors.Close()
		}
	}
}

func (g *SafetyGuard) StartMonitor(ctx context.Context, onTrip func(error)) {
	if g == nil {
		return
	}
	g.Stop()
	runCtx, cancel := context.WithCancel(pick(ctx != nil, ctx, context.Background()))
	stopCh, doneCh, interval := make(chan struct{}), make(chan struct{}), durationFromSeconds(g.intervalS)
	g.stateMu.Lock()
	g.monCancel, g.monStopCh, g.monDoneCh, g.monRunning = cancel, stopCh, doneCh, true
	g.stateMu.Unlock()
	go func() {
		defer close(doneCh)
		timer := time.NewTimer(interval)
		defer timer.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-runCtx.Done():
				return
			case <-timer.C:
			}
			if err := g.Check(runCtx, "periodic"); err != nil {
				g.stateMu.Lock()
				stopping := !g.monRunning || runCtx.Err() != nil
				g.stateMu.Unlock()
				if !(stopping && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))) && onTrip != nil {
					onTrip(wrapPreflight(err, "runtime_safety_check_failed"))
				}
				return
			}
			timer.Reset(interval)
		}
	}()
}

func (g *SafetyGuard) Stop() {
	if g == nil {
		return
	}
	g.stateMu.Lock()
	if !g.monRunning {
		g.stateMu.Unlock()
		return
	}
	close(g.monStopCh)
	cancel, doneCh := g.monCancel, g.monDoneCh
	g.monRunning, g.monCancel, g.monStopCh, g.monDoneCh = false, nil, nil, nil
	g.stateMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if doneCh != nil {
		<-doneCh
	}
}

func (g *SafetyGuard) Check(ctx context.Context, stage string) error {
	ctx = pick(ctx != nil, ctx, context.Background())
	if err := ctx.Err(); err != nil {
		return err
	}
	periodic, includeThermal := stage == "periodic", stage == "thermal" || stage == "end" || stage == "boundary_thermal"
	started, utc := g.clockNS(), g.nowUTC().UTC().Format("2006-01-02T15:04:05.000000Z")
	var gapVal any
	if periodic {
		g.stateMu.Lock()
		if g.hasPrevPer {
			gapVal = started - g.prevPeriodicNS
		}
		g.prevPeriodicNS, g.hasPrevPer = started, true
		g.stateMu.Unlock()
	}
	var obs M
	checkErr := g.runCheck(ctx, started, periodic, includeThermal, &obs)
	if (errors.Is(checkErr, context.Canceled) || errors.Is(checkErr, context.DeadlineExceeded)) && ctx.Err() != nil {
		return checkErr
	}
	g.stateMu.Lock()
	g.last = obs
	var seq int64
	if g.journal != nil {
		g.sequence++
		seq = g.sequence
	}
	g.stateMu.Unlock()
	if g.journal == nil {
		return checkErr
	}
	var errMap any
	if checkErr != nil {
		if pe, ok := errors.AsType[*evidence.PreflightError](checkErr); ok {
			errMap = M{"type": "PreflightError", "reason": pe.Code}
		} else {
			errMap = M{"type": "RuntimeError", "reason": nil}
		}
	}
	appendErr := g.journal.AppendSafetyCheck(M{
		"definition": "safety_check_trace.v1", "run_id": g.journal.RunID(), "clock_id": g.journal.ClockID(),
		"sequence": seq, "utc": utc, "check_started_ns": started, "check_finished_ns": g.clockNS(),
		"trigger": pick(periodic, "periodic", "boundary"), "configured_interval_ns": g.intervalNS, "periodic_start_gap_ns": gapVal,
		"outcome": pick(checkErr != nil, "error", "passed"), "error": errMap, "observation": pick[any](obs != nil, obs, nil),
	})
	return cmp.Or(checkErr, appendErr)
}

func checkDiskMemBudget(ctx context.Context, path string, minDisk, minMem int64, diskFn func(string) (int64, error), memFn func(context.Context) (int64, error)) error {
	if minDisk > 0 && path != "" {
		if free, err := diskFn(platforms.ExistingAncestor(path)); err != nil {
			return err
		} else if free < minDisk {
			return preflightErr("disk_safety_budget_reached")
		}
	}
	if minMem > 0 {
		if avail, err := memFn(ctx); err != nil {
			return wrapPreflight(err, "system_memory_unavailable")
		} else if avail < minMem {
			return preflightErr("memory_safety_budget_reached")
		}
	}
	return nil
}

func (g *SafetyGuard) runCheck(ctx context.Context, checkNS int64, periodic, includeThermal bool, obsOut *M) error {
	if err := checkDiskMemBudget(ctx, g.diskPath, g.minDiskBytes, g.minAvailMemBytes, g.diskFreeFn, g.memAvailFn); err != nil {
		return err
	}
	if g.guardFn != nil {
		if err := g.guardFn(ctx, periodic); err != nil {
			return err
		}
	}
	g.collectMu.Lock()
	rows, env := []M{}, M{}
	collectThermal := !g.skipBoundarySMC || includeThermal || (periodic && (!g.hasThermal || checkNS-g.lastThermalNS >= periodicThermalMinIntervalNS))
	if collectThermal {
		if r := g.sensors.Collect("safety", nil); r != nil {
			rows = r
		}
		g.lastThermalNS, g.hasThermal = checkNS, true
	}
	if g.checkEnv {
		var err error
		if env, err = g.envFn(ctx); err != nil {
			g.collectMu.Unlock()
			return err
		}
		env = firstMap(env, M{})
	}
	hasExt, extPct, extErr, pstateObs := false, 0.0, error(nil), (*int)(nil)
	if g.extCPUFn != nil && (periodic || !g.extInitialized) {
		g.extInitialized = true
		extPct, hasExt, extErr = g.extCPUFn()
	}
	if g.intelPstateNoTurbo != nil {
		pstatePath := evidence.JoinRaw(g.sysRoot, pstateNoTurboRelPath)
		if f, err := os.Open(pstatePath); err == nil {
			buf := make([]byte, 16)
			n, _ := io.ReadFull(f, buf)
			closeReadOnlyFile(f, pstatePath)
			if raw := strings.TrimSpace(string(buf[:n])); raw == "0" || raw == "1" {
				v, _ := strconv.Atoi(raw)
				pstateObs = &v
			}
		}
	}
	g.collectMu.Unlock()
	extInvalid := hasExt && (math.IsNaN(extPct) || math.IsInf(extPct, 0))
	obs := M{"temperature_samples": rows, "environment": env, "external_cpu_percent": pick[any](hasExt && !extInvalid, extPct, nil)}
	*obsOut = obs
	if extErr != nil {
		return wrapPreflight(extErr, "external_cpu_source_unavailable")
	}
	if extInvalid {
		return preflightErr("external_cpu_source_unavailable")
	}
	if g.intelPstateNoTurbo != nil {
		var val any
		if pstateObs != nil {
			val = int64(*pstateObs)
		}
		obs["intel_pstate_no_turbo"] = M{"source": pstateNoTurboRelPath, "value": val}
	}
	switch {
	case g.intelPstateNoTurbo != nil && pstateObs == nil:
		return preflightErr("intel_pstate_safety_source_unavailable")
	case g.intelPstateNoTurbo != nil && *pstateObs != *g.intelPstateNoTurbo:
		return preflightErr("intel_pstate_safety_condition_changed")
	case hasExt && g.maxExtCPU != nil && extPct > *g.maxExtCPU:
		return preflightErr("external_cpu_safety_threshold_reached")
	case g.checkEnv && len(EnvironmentAdmission(asMap(g.cfg["conditions"]), env, false, g.envAdmission)["blockers"].([]string)) > 0:
		return preflightErr("environment_safety_condition_changed")
	}
	return nil
}

func EnvironmentAdmission(conditions, environment M, diagnostic bool, policy M) M {
	plat, allowUnk, legacy, diffs := asString(environment["platform"]), asBool(conditions["allow_unknown_environment"]), []string{}, []string{}
	for _, f := range []string{"ac_online", "profile", "governor", "epp"} {
		ev := environment[f]
		if analysis.RequiresEnvMatch(conditions, f) && !(allowUnk && ev == nil && (plat == "Windows" || (plat == "Darwin" && f != "ac_online"))) && (ev == nil || !evidence.ValuesEqual(ev, conditions[f])) {
			legacy = append(legacy, f)
		}
		if condVal, exists := conditions[f]; exists && (ev == nil || !evidence.ValuesEqual(ev, condVal)) {
			diffs = append(diffs, f)
		}
	}
	if condPP, exists := conditions["macos_power_policy"]; exists {
		obs := environment["macos_power_policy"]
		if plat != "Darwin" || !analysis.ValidPowerPolicy(obs) || !evidence.ValuesEqual(obs, condPP) {
			legacy = append(legacy, "macos_power_policy")
		}
		if obs == nil || !evidence.ValuesEqual(obs, condPP) {
			diffs = append(diffs, "macos_power_policy")
		}
	}
	source := pick(policy != nil, "plan", "config")
	policy = firstMap(policy, asMap(conditions["environment_admission"]))
	required, blockers, policySource := slices.Clone(legacy), slices.Clone(legacy), "legacy"
	if policy != nil {
		policySource, required, blockers = source, toStringSlice(policy["required_fields"]), []string{}
		for _, f := range required {
			if environment[f] == nil || !evidence.ValuesEqual(environment[f], conditions[f]) {
				blockers = append(blockers, f)
			}
		}
	}
	return M{
		"definition": "environment-admission.v2", "diagnostic": diagnostic, "policy_source": policySource,
		"policy": pick[any](policy != nil, policy, nil), "differences": diffs,
		"required_fields": required, "blockers": pick(diagnostic, []string{}, blockers),
	}
}
