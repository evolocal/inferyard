package platforms

import (
	"context"
	"errors"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NVIDIA GPU per-process memory constants matching gpu_memory_nvidia.py.
const (
	NvidiaGPUMemoryCollector           = "nvidia-gpu-memory.v1"
	NvidiaGPUMemoryMetric              = "service_gpu_memory"
	NvidiaGPUMemorySource              = "nvidia-smi:query-compute-apps:used_memory"
	NvidiaGPUMemoryTimeout             = 2 * time.Second
	DefaultNvidiaSubprocessMinInterval = 1 * time.Second
)

var nvidiaGPUQueryArgs = []string{
	"--query-compute-apps=pid,used_memory",
	"--format=csv,noheader,nounits",
}

// NvidiaGPURunFunc executes nvidia-smi and returns (stdout, exitCode, err).
type NvidiaGPURunFunc func(ctx context.Context, executable string, args []string) (string, int, error)

// NvidiaNVMLQueryFunc queries per-process NVIDIA compute VRAM bytes directly via NVML.
// When usedNVML is false, callers fall back to nvidia-smi.
type NvidiaNVMLQueryFunc func(pids map[int]struct{}) (bytes *int64, reason string, usedNVML bool)

// NvidiaGPUPollerOptions configures NvidiaGPUMemoryPoller.
type NvidiaGPUPollerOptions struct {
	Executable       string
	DisableAuto      bool
	DisableNVML      bool
	Timeout          time.Duration
	MinSubprocessGap time.Duration
	ClockNS          func() int64
	RunCmd           NvidiaGPURunFunc
	NVMLQueryFn      NvidiaNVMLQueryFunc
	StartTicksFn     func(pid int) (int64, error)
	ChildrenFn       func(pid int) ([]int, error)
}

type nvidiaGPUQueryReq struct {
	pid        int
	startTicks int64
	workers    []BoundWorker
	phase      string
	requestID  string
}

// NvidiaGPUMemoryPoller runs per-process NVIDIA GPU memory queries asynchronously
// on a single dedicated background goroutine so the main sampling loop never blocks.
// It prefers in-process NVML when available and falls back to throttled nvidia-smi subprocesses.
type NvidiaGPUMemoryPoller struct {
	executable       string
	timeout          time.Duration
	minSubprocessGap time.Duration
	clock            func() int64
	runCmd           NvidiaGPURunFunc
	nvmlQuery        NvidiaNVMLQueryFunc
	startTicksFn     func(pid int) (int64, error)
	childrenFn       func(pid int) ([]int, error)

	mu                 sync.Mutex
	started            bool
	closed             bool
	inFlight           bool
	hasResult          bool
	lastResult         map[string]any
	nvmlFellBack       bool
	hasLastSubprocNS   bool
	lastSubprocSpawnNS int64
	pendingDone        chan struct{}
	cancel             context.CancelFunc
	doneCh             chan struct{}
	reqCh              chan nvidiaGPUQueryReq
}

// NewNvidiaGPUMemoryPoller constructs an async NVIDIA GPU memory poller.
func NewNvidiaGPUMemoryPoller(opts NvidiaGPUPollerOptions) *NvidiaGPUMemoryPoller {
	exe := opts.Executable
	if exe == "" && !opts.DisableAuto {
		exe = FindNVIDIASMI()
	}
	nvmlFn := opts.NVMLQueryFn
	if nvmlFn == nil && !opts.DisableAuto && !opts.DisableNVML && opts.RunCmd == nil && NVMLAvailable() {
		nvmlFn = QueryNVMLComputeProcessMemory
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = NvidiaGPUMemoryTimeout
	}
	minGap := opts.MinSubprocessGap
	if minGap == 0 {
		minGap = DefaultNvidiaSubprocessMinInterval
	} else if minGap < 0 {
		minGap = 0
	}
	clk := opts.ClockNS
	if clk == nil {
		clk = defaultMonotonicNS
	}
	runFn := opts.RunCmd
	if runFn == nil {
		runFn = defaultNvidiaGPURun
	}
	ticksFn := opts.StartTicksFn
	if ticksFn == nil {
		ticksFn = ProcessStartTicks
	}
	kidsFn := opts.ChildrenFn
	if kidsFn == nil {
		kidsFn = listRecursiveChildPIDs
	}
	return &NvidiaGPUMemoryPoller{
		executable:       exe,
		timeout:          timeout,
		minSubprocessGap: minGap,
		clock:            clk,
		runCmd:           runFn,
		nvmlQuery:        nvmlFn,
		startTicksFn:     ticksFn,
		childrenFn:       kidsFn,
		reqCh:            make(chan nvidiaGPUQueryReq, 1),
	}
}

// Enabled reports whether native NVML or an nvidia-smi executable is configured/available.
func (p *NvidiaGPUMemoryPoller) Enabled() bool {
	return p != nil && (p.nvmlQuery != nil || p.executable != "")
}

// ParseNVIDIAComputeApps sums MiB used_memory for attributed PIDs matching gpu_memory_nvidia.py.
func ParseNVIDIAComputeApps(stdout string, pids map[int]struct{}) (*int64, string) {
	var total int64
	for _, line := range strings.Split(stdout, "\n") {
		parts := strings.Split(line, ",")
		if len(parts) != 2 {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			continue
		}
		if _, ok := pids[pid]; !ok {
			continue
		}
		mib, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err != nil {
			return nil, "per_process_memory_unavailable"
		}
		if math.IsNaN(mib) || math.IsInf(mib, 0) || mib < 0 {
			return nil, "invalid_memory_value"
		}
		bytesF := mib * float64(MIB)
		if bytesF > float64(math.MaxInt64) {
			return nil, "invalid_memory_value"
		}
		total += int64(bytesF)
	}
	return &total, ""
}

// Collect returns any sample finished since the last tick and schedules the next async query.
// It never blocks on nvidia-smi.
func (p *NvidiaGPUMemoryPoller) Collect(
	ctx context.Context,
	pid int,
	startTicks int64,
	workers []BoundWorker,
	phase string,
	requestID string,
) []map[string]any {
	if !p.Enabled() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	p.mu.Lock()
	if p.closed || ctx.Err() != nil {
		p.mu.Unlock()
		return nil
	}
	if !p.started {
		runCtx, cancel := context.WithCancel(ctx)
		p.started = true
		p.cancel = cancel
		p.doneCh = make(chan struct{})
		go p.workerLoop(runCtx)
	}
	if p.inFlight {
		p.mu.Unlock()
		return nil
	}
	var samples []map[string]any
	if p.hasResult {
		samples = []map[string]any{p.lastResult}
		p.lastResult = nil
		p.hasResult = false
	}
	usesSubprocess := p.nvmlQuery == nil || p.nvmlFellBack
	if usesSubprocess && p.minSubprocessGap > 0 {
		nowNS := p.clock()
		if p.hasLastSubprocNS && nowNS-p.lastSubprocSpawnNS < int64(p.minSubprocessGap) {
			p.mu.Unlock()
			return samples
		}
		p.lastSubprocSpawnNS = nowNS
		p.hasLastSubprocNS = true
	}
	workersCopy := append([]BoundWorker(nil), workers...)
	p.inFlight = true
	p.pendingDone = make(chan struct{})
	p.reqCh <- nvidiaGPUQueryReq{
		pid:        pid,
		startTicks: startTicks,
		workers:    workersCopy,
		phase:      phase,
		requestID:  requestID,
	}
	p.mu.Unlock()
	return samples
}

// WaitPending waits for the currently in-flight background query (if any) to complete or ctx to cancel.
func (p *NvidiaGPUMemoryPoller) WaitPending(ctx context.Context) bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	ch := p.pendingDone
	inFlight := p.inFlight
	p.mu.Unlock()
	if !inFlight || ch == nil {
		return true
	}
	if ctx == nil {
		<-ch
		return true
	}
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	}
}

// Stop cancels any active nvidia-smi subprocess and waits for the background goroutine to exit.
func (p *NvidiaGPUMemoryPoller) Stop() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		doneCh := p.doneCh
		started := p.started
		p.mu.Unlock()
		if started && doneCh != nil {
			<-doneCh
		}
		return
	}
	p.closed = true
	cancel := p.cancel
	started := p.started
	doneCh := p.doneCh
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if started && doneCh != nil {
		<-doneCh
	}
}

// Close is an alias for Stop matching Python NvidiaGpuMemory.close.
func (p *NvidiaGPUMemoryPoller) Close() { p.Stop() }

func (p *NvidiaGPUMemoryPoller) workerLoop(runCtx context.Context) {
	defer close(p.doneCh)
	for {
		select {
		case <-runCtx.Done():
			p.mu.Lock()
			if p.inFlight {
				p.inFlight = false
				if p.pendingDone != nil {
					close(p.pendingDone)
				}
			}
			p.mu.Unlock()
			return
		case req := <-p.reqCh:
			row := p.Read(runCtx, req.pid, req.startTicks, req.workers, req.phase, req.requestID)
			p.mu.Lock()
			if !p.closed && runCtx.Err() == nil {
				p.lastResult = row
				p.hasResult = true
			}
			p.inFlight = false
			if p.pendingDone != nil {
				close(p.pendingDone)
			}
			p.mu.Unlock()
		}
	}
}

func (p *NvidiaGPUMemoryPoller) attributedPIDs(pid int, startTicks int64, workers []BoundWorker) (map[int]struct{}, error) {
	cur, err := p.startTicksFn(pid)
	if err != nil || cur != startTicks {
		return nil, preflightErr("source_changed")
	}
	pids := map[int]struct{}{pid: {}}
	for _, w := range workers {
		if w.PID <= 0 || w.StartTicks <= 0 {
			continue
		}
		if wt, wErr := p.startTicksFn(w.PID); wErr == nil && wt == w.StartTicks {
			pids[w.PID] = struct{}{}
		}
	}
	if kids, err := p.childrenFn(pid); err == nil {
		for _, k := range kids {
			if k > 0 {
				pids[k] = struct{}{}
			}
		}
	}
	return pids, nil
}

// Read executes one synchronous nvidia-smi query and returns one service_gpu_memory sample row.
func (p *NvidiaGPUMemoryPoller) Read(
	ctx context.Context,
	pid int,
	startTicks int64,
	workers []BoundWorker,
	phase string,
	requestID string,
) map[string]any {
	if ctx == nil {
		ctx = context.Background()
	}
	started := p.clock()
	var valPtr *int64
	reason := ""

	if !p.Enabled() {
		reason = "source_unavailable"
	} else if pids, err := p.attributedPIDs(pid, startTicks, workers); err != nil {
		reason = "source_changed"
	} else {
		usedNVML := false
		if p.nvmlQuery != nil {
			valPtr, reason, usedNVML = p.nvmlQuery(pids)
			p.mu.Lock()
			p.nvmlFellBack = !usedNVML
			if !usedNVML && p.executable != "" && !p.hasLastSubprocNS {
				p.lastSubprocSpawnNS = started
				p.hasLastSubprocNS = true
			}
			p.mu.Unlock()
		}
		if !usedNVML {
			if p.executable == "" {
				reason = "source_unavailable"
			} else {
				qCtx, cancel := context.WithTimeout(ctx, p.timeout)
				stdout, exitCode, runErr := p.runCmd(qCtx, p.executable, nvidiaGPUQueryArgs)
				timedOut := errors.Is(qCtx.Err(), context.DeadlineExceeded) || errors.Is(runErr, context.DeadlineExceeded)
				cancel()
				switch {
				case timedOut:
					reason = "source_timeout"
				case runErr != nil || exitCode != 0:
					reason = "source_unavailable"
				default:
					valPtr, reason = ParseNVIDIAComputeApps(stdout, pids)
				}
			}
		}
		if cur, tErr := p.startTicksFn(pid); tErr != nil || cur != startTicks {
			valPtr = nil
			reason = "source_changed"
		}
	}

	var valAny any
	if reason == "" && valPtr != nil {
		valAny = *valPtr
	}
	return map[string]any{
		"phase":               phase,
		"request_id":          strOrNilSampler(requestID),
		"metric_name":         NvidiaGPUMemoryMetric,
		"value":               valAny,
		"unit":                "bytes",
		"source":              NvidiaGPUMemorySource,
		"read_started_ns":     started,
		"read_finished_ns":    p.clock(),
		"server_pid":          pid,
		"process_start_ticks": startTicks,
		"missing_reason":      strOrNilSampler(reason),
		"collector":           NvidiaGPUMemoryCollector,
	}
}

func defaultNvidiaGPURun(ctx context.Context, executable string, args []string) (string, int, error) {
	cmd := exec.CommandContext(ctx, executable, args...)
	applyNoWindow(cmd)
	out, err := cmd.Output()
	if err == nil {
		return string(out), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return string(out), exitErr.ExitCode(), nil
	}
	return "", -1, err
}
