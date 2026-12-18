package platforms

import (
	"context"
	"errors"
	"sync"
)

// SamplerMode identifies the live sampler operating mode.
type SamplerMode string

const (
	SamplerModeMemory          SamplerMode = "memory"
	SamplerModeResource        SamplerMode = "resource"
	SamplerModeResourceOff     SamplerMode = "resource_off"
	SamplerModeEnvironmentOnly SamplerMode = "environment_only"
	SamplerModeBoundaryOnly    SamplerMode = "boundary_only"
)

// TrialSamplerSink receives live telemetry samples, observation JSONL rows, and prepare declarations.
type TrialSamplerSink interface {
	RecordSample(row map[string]any) error
	RecordObservationLog(logName string, row map[string]any) error
	RecordObservation(kind string, stage string, payload map[string]any) error
	FlushDue() error
	ClockNS() int64
}

// LiveSampler is the unified live telemetry/environment/boundary sampler contract.
type LiveSampler interface {
	Start(ctx context.Context) error
	Stop() error
	Alive() bool
	SetPhase(phase string, requestID ...string)
	OnBoundary(stage string, requestID string, extra map[string]any)
	UpdateWorkers(workerPIDs []int)
	Summary() map[string]any
}

// BoundWorker binds one worker PID to its OS-native start_ticks identity.
type BoundWorker struct {
	PID        int
	StartTicks int64
}

// LiveSamplerOptions configures any LiveSampler constructor.
type LiveSamplerOptions struct {
	Sink              TrialSamplerSink
	Config            map[string]any
	ServerPID         int
	ProcessStartTicks int64
	IntervalMS        int64
	Workers           []BoundWorker
	StartEnvironment  map[string]any
	ProcRoot          string
	SysRoot           string
	PageSizeBytes     int64
	TicksPerSecond    int64
	ClockNS           func() int64
	EnvironmentFn     func(ctx context.Context, constants map[string]any) (map[string]any, error)
	StartTicksFn      func(pid int) (int64, error)
	GPUPoller         *NvidiaGPUMemoryPoller
	DisableGPU        bool
	DisableSensors    bool
}

type liveSensors interface {
	Metadata() map[string]any
	Collect(phase any, requestID any) []map[string]any
	Close()
}

type samplerCounts struct {
	samples     int64
	environment int64
	schedule    int64
	externalCPU int64
	boundary    int64
	gpuSamples  int64
}

type liveSampler struct {
	mode         SamplerMode
	collectorID  string
	sink         TrialSamplerSink
	config       map[string]any
	serverPID    int
	startTicks   int64
	intervalMS   int64
	procRoot     string
	sysRoot      string
	clock        func() int64
	envFn        func(ctx context.Context, constants map[string]any) (map[string]any, error)
	startTicksFn func(pid int) (int64, error)
	disableGPU   bool
	disableSens  bool
	explicitPage int64
	explicitHZ   int64

	// Prepared runtime state initialized at Start().
	bootID         string
	hasBootID      bool
	tickRate       int64
	hasTickRate    bool
	pageSize       int64
	hasPageSize    bool
	boundaryGuard  *BoundaryGuard
	sensors        liveSensors
	gpuPoller      *NvidiaGPUMemoryPoller
	gpuPollerOwned bool
	limitations    []string

	// Mutable synchronized state.
	mu            sync.Mutex
	periodicMu    sync.Mutex
	boundaryMu    sync.Mutex
	externalCPUMu sync.Mutex
	phase       string
	requestID   string
	workers     []BoundWorker
	envConsts   map[string]any
	processLost bool
	started     bool
	alive       bool
	stopped     bool
	loopErr     error
	lastEnvNS   int64
	counts      samplerCounts

	stopCh chan struct{}
	doneCh chan struct{}
	cancel context.CancelFunc
}

// NewMemorySampler constructs a *-memory.v1 LiveSampler (memory + async NVIDIA GPU poller).
func NewMemorySampler(opts LiveSamplerOptions) LiveSampler {
	return newLiveSampler(SamplerModeMemory, opts)
}

// NewResourceSampler constructs a platform resource LiveSampler (linux-resource.v2, macos-resource.v1, or windows-resource.v1).
func NewResourceSampler(opts LiveSamplerOptions) LiveSampler {
	return newLiveSampler(SamplerModeResource, opts)
}

// NewResourceOffSampler constructs a resource_off LiveSampler for ABBA overhead off-arms.
func NewResourceOffSampler(opts LiveSamplerOptions) LiveSampler {
	return newLiveSampler(SamplerModeResourceOff, opts)
}

// NewEnvironmentOnlySampler constructs an environment-only.v1 LiveSampler for ABBA v2 off-arms.
func NewEnvironmentOnlySampler(opts LiveSamplerOptions) LiveSampler {
	return newLiveSampler(SamplerModeEnvironmentOnly, opts)
}

// NewBoundaryOnlySampler constructs a boundary-only.v1 LiveSampler for ABBA v3 off-arms.
func NewBoundaryOnlySampler(opts LiveSamplerOptions) LiveSampler {
	return newLiveSampler(SamplerModeBoundaryOnly, opts)
}

func newLiveSampler(mode SamplerMode, opts LiveSamplerOptions) *liveSampler {
	serverPID := opts.ServerPID
	startTicks := opts.ProcessStartTicks
	intervalMS := opts.IntervalMS
	if opts.Config != nil {
		if ep := asMap(opts.Config["endpoint"]); ep != nil {
			if serverPID == 0 {
				if v, ok := strictInt(ep["server_pid"]); ok {
					serverPID = int(v)
				}
			}
			if startTicks == 0 {
				if v, ok := strictInt(ep["process_start_ticks"]); ok {
					startTicks = v
				}
			}
		}
		if tel := asMap(opts.Config["telemetry"]); tel != nil && intervalMS <= 0 {
			if v, ok := strictInt(tel["interval_ms"]); ok {
				intervalMS = v
			}
		}
	}
	if intervalMS <= 0 {
		intervalMS = 200
	}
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
	ticksFn := opts.StartTicksFn
	if ticksFn == nil {
		ticksFn = ProcessStartTicks
	}

	var collID string
	switch mode {
	case SamplerModeMemory:
		collID = MemoryCollectorID(opts.ProcRoot)
	case SamplerModeResource:
		collID = ResourceCollectorID(opts.ProcRoot)
	case SamplerModeResourceOff:
		collID = "resource_off"
	case SamplerModeEnvironmentOnly:
		collID = "environment-only.v1"
	case SamplerModeBoundaryOnly:
		collID = "boundary-only.v1"
	}

	s := &liveSampler{
		mode:         mode,
		collectorID:  collID,
		sink:         opts.Sink,
		config:       opts.Config,
		serverPID:    serverPID,
		startTicks:   startTicks,
		intervalMS:   intervalMS,
		procRoot:     opts.ProcRoot,
		sysRoot:      opts.SysRoot,
		clock:        clk,
		envFn:        envFn,
		startTicksFn: ticksFn,
		disableGPU:   opts.DisableGPU,
		disableSens:  opts.DisableSensors,
		explicitPage: opts.PageSizeBytes,
		explicitHZ:   opts.TicksPerSecond,
		gpuPoller:    opts.GPUPoller,
		phase:        "probe",
		workers:      append([]BoundWorker(nil), opts.Workers...),
	}
	if opts.StartEnvironment != nil {
		s.envConsts = CaptureEnvConstants(opts.StartEnvironment)
	}
	return s
}

// UseStartEnvironment captures constant fields from the run-start environment snapshot.
func (s *liveSampler) UseStartEnvironment(snapshot map[string]any) {
	consts := CaptureEnvConstants(snapshot)
	s.mu.Lock()
	s.envConsts = consts
	bg := s.boundaryGuard
	s.mu.Unlock()
	if bg != nil {
		bg.SetEnvConstants(consts)
	}
}

// SetPhase updates the active trial phase and optional request_id (clearing request_id if omitted or empty).
func (s *liveSampler) SetPhase(phase string, requestID ...string) {
	reqID := ""
	if len(requestID) > 0 {
		reqID = requestID[0]
	}
	s.mu.Lock()
	s.phase = phase
	s.requestID = reqID
	s.mu.Unlock()
}

// UpdateWorkers refreshes tracked worker PIDs while preserving known start_ticks bindings.
func (s *liveSampler) UpdateWorkers(workerPIDs []int) {
	s.mu.Lock()
	existing := make(map[int]int64, len(s.workers))
	for _, w := range s.workers {
		existing[w.PID] = w.StartTicks
	}
	rootPID := s.serverPID
	ticksFn := s.startTicksFn
	s.mu.Unlock()

	seen := map[int]bool{rootPID: true}
	next := make([]BoundWorker, 0, len(workerPIDs))
	for _, pid := range workerPIDs {
		if pid <= 0 || seen[pid] {
			continue
		}
		seen[pid] = true
		ticks, ok := existing[pid]
		if !ok || ticks <= 0 {
			if probed, err := ticksFn(pid); err == nil && probed > 0 {
				ticks = probed
			}
		}
		next = append(next, BoundWorker{PID: pid, StartTicks: ticks})
	}

	s.mu.Lock()
	s.workers = next
	s.mu.Unlock()
}

// Alive reports whether the background sampling loop is currently running.
func (s *liveSampler) Alive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.alive
}

// Start validates configuration, emits prepare declarations, and starts the sampling goroutine.
func (s *liveSampler) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("live_sampler_already_started")
	}
	s.mu.Unlock()

	if len(s.workers) == 0 && s.config != nil {
		bound, err := BoundWorkers(s.config)
		if err != nil {
			return err
		}
		if len(bound) > 0 {
			s.mu.Lock()
			s.workers = bound
			s.mu.Unlock()
		}
	}
	if err := s.initAndPrepare(); err != nil {
		s.cleanupResources()
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.started = true
	s.alive = true
	s.stopped = false
	s.stopCh = make(chan struct{})
	s.doneCh = make(chan struct{})
	s.cancel = cancel
	s.mu.Unlock()

	go s.runLoop(runCtx)
	return nil
}

// Stop signals the sampling loop to stop, waits for completion, releases resources, and returns any loop error.
func (s *liveSampler) Stop() error {
	s.mu.Lock()
	if !s.started {
		s.stopped = true
		err := s.loopErr
		s.mu.Unlock()
		s.cleanupResources()
		return err
	}
	if !s.stopped {
		s.stopped = true
		close(s.stopCh)
	}
	doneCh := s.doneCh
	cancel := s.cancel
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if doneCh != nil {
		<-doneCh
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loopErr
}

// Summary returns sampler identity, counts, liveness, limitations, and any error.
func (s *liveSampler) Summary() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errVal any
	if s.loopErr != nil {
		errVal = s.loopErr.Error()
	}
	lims := append([]string(nil), s.limitations...)
	if lims == nil {
		lims = []string{}
	}
	return map[string]any{
		"collector":          s.collectorID,
		"mode":               string(s.mode),
		"alive":              s.alive,
		"stopped":            s.stopped,
		"phase":              s.phase,
		"sample_count":       s.counts.samples,
		"environment_count":  s.counts.environment,
		"schedule_count":     s.counts.schedule,
		"external_cpu_count": s.counts.externalCPU,
		"boundary_count":     s.counts.boundary,
		"gpu_sample_count":   s.counts.gpuSamples,
		"worker_count":       len(s.workers),
		"process_lost":       s.processLost,
		"error":              errVal,
		"limitations":        lims,
	}
}
