package platforms

import (
	"context"
	"sync"
)

// BoundaryContract returns the outside-request environment observer contract matching
// boundary_observer.py:boundary_contract and internal/reporting/overhead_protocol.go:BoundaryContract.
func BoundaryContract(collector string) (map[string]any, error) {
	if collector == "" {
		collector = "linux-resource.v2"
	}
	if collector != "linux-resource.v2" && collector != "macos-resource.v1" {
		return nil, preflightErr("unsupported_overhead_collector")
	}
	macos := collector == "macos-resource.v1"
	kind := "outside-request-environment.v1"
	if macos {
		kind = "outside-request-environment.macos.v1"
	}
	out := map[string]any{
		"kind":       kind,
		"boundaries": []string{"before_send", "after_terminal"},
		"sources":    []string{"environment_snapshot", "host_minus_bound_pid_cpu"},
		"scope":      "outside_request_timing_shared_guard_not_continuous_monitoring",
	}
	if macos {
		out["collector"] = collector
	}
	return out, nil
}

// BoundaryGuard records shared environment and external CPU observations outside request timing
// ("before_send", "after_terminal") into request-environment.jsonl.
type BoundaryGuard struct {
	sink       TrialSamplerSink
	serverPID  int
	startTicks int64
	procRoot   string
	bootID     string
	tickRate   int64
	clock      func() int64
	envFn      func(ctx context.Context, constants map[string]any) (map[string]any, error)
	collector  string

	mu        sync.Mutex
	envConsts map[string]any
}

// BoundaryGuardOptions configures BoundaryGuard.
type BoundaryGuardOptions struct {
	Sink              TrialSamplerSink
	ServerPID         int
	ProcessStartTicks int64
	ProcRoot          string
	BootID            string
	ClockNS           func() int64
	TicksPerSecond    int64
	EnvironmentFn     func(ctx context.Context, constants map[string]any) (map[string]any, error)
	EnvConstants      map[string]any
	StartEnvironment  map[string]any
}

// NewBoundaryGuard initializes a BoundaryGuard without writing prepare declarations yet.
func NewBoundaryGuard(opts BoundaryGuardOptions) *BoundaryGuard {
	clk := opts.ClockNS
	if clk == nil {
		if opts.Sink != nil {
			clk = opts.Sink.ClockNS
		} else {
			clk = defaultMonotonicNS
		}
	}
	envFn := opts.EnvironmentFn
	if envFn == nil {
		envFn = EnvironmentSnapshot
	}
	hz := opts.TicksPerSecond
	if hz <= 0 {
		if detected, ok := ClockTicksPerSecond(opts.ProcRoot); ok {
			hz = detected
		}
	}
	boot := opts.BootID
	if boot == "" {
		boot, _ = ReadBootID(opts.ProcRoot)
	}
	var envConsts map[string]any
	if opts.EnvConstants != nil {
		envConsts = cloneMap(opts.EnvConstants)
	} else if opts.StartEnvironment != nil {
		envConsts = CaptureEnvConstants(opts.StartEnvironment)
	}
	return &BoundaryGuard{
		sink:       opts.Sink,
		serverPID:  opts.ServerPID,
		startTicks: opts.ProcessStartTicks,
		procRoot:   opts.ProcRoot,
		bootID:     boot,
		tickRate:   hz,
		clock:      clk,
		envFn:      envFn,
		collector:  ResourceCollectorID(opts.ProcRoot),
		envConsts:  envConsts,
	}
}

// SetEnvConstants updates the cached constant environment fields reused across Observe calls.
func (g *BoundaryGuard) SetEnvConstants(consts map[string]any) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.envConsts = cloneMap(consts)
	g.mu.Unlock()
}

// EmitPrepare writes the prepare-stage "boundary_observer" declaration to the sink.
func (g *BoundaryGuard) EmitPrepare() error {
	if g == nil || g.sink == nil {
		return nil
	}
	contract, err := BoundaryContract(g.collector)
	if err != nil {
		return err
	}
	return g.sink.RecordObservation("boundary_observer", "prepare", contract)
}

// Observe captures one outside-request environment + external CPU record into request-environment.jsonl.
func (g *BoundaryGuard) Observe(ctx context.Context, phase, requestID, boundary string) error {
	if g == nil || g.sink == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	started := g.clock()
	envSnap, err := g.envFn(ctx, g.envConsts)
	if err != nil || envSnap == nil {
		envSnap = map[string]any{}
	} else if g.envConsts == nil && len(envSnap) > 0 {
		g.envConsts = CaptureEnvConstants(envSnap)
	}
	cpuRow := CaptureExternalCPU(
		g.serverPID, g.startTicks, g.bootID, g.tickRate, phase, requestID, g.clock, g.procRoot,
	)
	finished := g.clock()
	if finished < started {
		finished = started
	}
	return g.sink.RecordObservationLog("request-environment.jsonl", map[string]any{
		"phase":            phase,
		"request_id":       strOrNilSampler(requestID),
		"boundary":         boundary,
		"read_started_ns":  started,
		"read_finished_ns": finished,
		"environment":      envSnap,
		"cpu":              cpuRow,
	})
}
