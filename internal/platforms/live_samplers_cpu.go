package platforms

import (
	"errors"
	"math"
	"runtime"
	"sync"
)

// External CPU source and tick-rate constants matching external_cpu.py and internal/analysis/external_cpu.go.
const (
	ExternalCPULinuxSource       = "linux.proc.host_minus_bound_pid.v1"
	ExternalCPUMacOSSource       = "macos.psutil.host_minus_bound_pid.v1"
	MacOSTicksPerSecond    int64 = 1_000_000
)

type procCPUCounters struct {
	userTicks   int64
	systemTicks int64
}

func isNativeProcRoot(procRoot string) bool {
	return procRoot == "" || procRoot == "/proc"
}

func effectiveProcRoot(procRoot string) string {
	if procRoot == "" {
		return "/proc"
	}
	return procRoot
}

func isNativeMacOS(procRoot string) bool {
	return runtime.GOOS == "darwin" && isNativeProcRoot(procRoot)
}

func isNativeWindows(procRoot string) bool {
	return runtime.GOOS == "windows" && isNativeProcRoot(procRoot)
}

func strOrNilSampler(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ClockTicksPerSecond returns the host CPU tick rate for procRoot matching external_cpu.py:clock_ticks_per_second.
func ClockTicksPerSecond(procRoot string) (int64, bool) {
	if isNativeMacOS(procRoot) {
		return MacOSTicksPerSecond, true
	}
	if !isNativeProcRoot(procRoot) {
		return 100, true
	}
	return readNativeClockTicksPerSecond()
}

// ReadBootID reads the host boot UUID from macOS kern.bootsessionuuid or <procRoot>/sys/kernel/random/boot_id.
func ReadBootID(procRoot string) (string, error) {
	var value string
	var err error
	if isNativeMacOS(procRoot) {
		value, err = readNativeBootID()
	} else {
		value, err = readProcBootIDFrom(effectiveProcRoot(procRoot))
	}
	if err != nil {
		return "", err
	}
	if value == "" || len(value) > 128 {
		return "", errors.New("boot_identity_unavailable")
	}
	return value, nil
}

// ExternalCPURow builds one external-cpu.jsonl record matching external_cpu.py:external_cpu_row.
func ExternalCPURow(
	source, phase, requestID string,
	startedNS, finishedNS int64,
	pid int,
	startTicks int64,
	bootID string,
	hasBootID bool,
	hz int64,
	hasHZ bool,
	hostTicks []int64,
	serviceTicks *int64,
	missingReason string,
) map[string]any {
	var bootVal, hzVal, hostVal, svcVal any
	if hasBootID && bootID != "" {
		bootVal = bootID
	}
	if hasHZ && hz > 0 {
		hzVal = hz
	}
	if hostTicks != nil {
		cp := make([]int64, len(hostTicks))
		copy(cp, hostTicks)
		hostVal = cp
	}
	if serviceTicks != nil {
		svcVal = *serviceTicks
	}
	return map[string]any{
		"source":                 source,
		"phase":                  phase,
		"request_id":             strOrNilSampler(requestID),
		"read_started_ns":        startedNS,
		"read_finished_ns":       finishedNS,
		"server_pid":             pid,
		"process_start_ticks":    startTicks,
		"boot_id":                bootVal,
		"clock_ticks_per_second": hzVal,
		"host_ticks":             hostVal,
		"service_ticks":          svcVal,
		"missing_reason":         strOrNilSampler(missingReason),
	}
}

// CaptureExternalCPU captures one host-minus-service CPU sample matching external_cpu.py:capture.
func CaptureExternalCPU(
	pid int,
	startTicks int64,
	bootID string,
	hz int64,
	phase string,
	requestID string,
	clock func() int64,
	procRoot string,
) map[string]any {
	if clock == nil {
		clock = defaultMonotonicNS
	}
	if isNativeMacOS(procRoot) {
		return captureExternalCPUMacOS(pid, startTicks, bootID, hz, phase, requestID, clock)
	}
	return captureExternalCPULinux(pid, startTicks, bootID, hz, phase, requestID, clock, effectiveProcRoot(procRoot))
}

func captureExternalCPUMacOS(
	pid int,
	startTicks int64,
	bootID string,
	hz int64,
	phase string,
	requestID string,
	clock func() int64,
) map[string]any {
	started := clock()
	var host []int64
	var svc *int64
	reason := ""

	switch {
	case bootID == "":
		reason = "boot_identity_changed"
	case hz != MacOSTicksPerSecond:
		reason = "invalid_counter"
	default:
		h, hReason := readNativeHostCPU()
		if hReason != "" {
			reason = hReason
		} else {
			c, cReason := readNativeProcessCPU(pid, startTicks)
			if cReason != "" {
				reason = cReason
			} else {
				sum := c.userTicks + c.systemTicks
				host = h
				svc = &sum
			}
		}
	}
	if reason != "" {
		host = nil
		svc = nil
	}
	return ExternalCPURow(
		ExternalCPUMacOSSource, phase, requestID, started, clock(),
		pid, startTicks, bootID, bootID != "", hz, hz > 0, host, svc, reason,
	)
}

func captureExternalCPULinux(
	pid int,
	startTicks int64,
	bootID string,
	hz int64,
	phase string,
	requestID string,
	clock func() int64,
	procRoot string,
) map[string]any {
	started := clock()
	var host []int64
	var svc *int64
	reason := ""

	if bootID == "" || hz <= 0 {
		reason = "external_cpu_source_unavailable_or_changed"
	} else if h, hErr := readProcHostCPUFrom(procRoot); hErr != nil {
		reason = "external_cpu_source_unavailable_or_changed"
	} else if c, cReason := readProcCPUFrom(procRoot, pid, startTicks); cReason != "" {
		reason = "external_cpu_source_unavailable_or_changed"
	} else {
		sum := c.userTicks + c.systemTicks
		host = h
		svc = &sum
	}
	return ExternalCPURow(
		ExternalCPULinuxSource, phase, requestID, started, clock(),
		pid, startTicks, bootID, bootID != "", hz, hz > 0, host, svc, reason,
	)
}

// ExternalCPUSamplerOptions configures ExternalCPUSampler.
type ExternalCPUSamplerOptions struct {
	ServerPID         int
	ProcessStartTicks int64
	ProcRoot          string
	ClockNS           func() int64
	TicksPerSecond    int64
}

// ExternalCPUSampler captures external-cpu.jsonl rows and incremental non-service CPU%.
type ExternalCPUSampler struct {
	pid         int
	startTicks  int64
	procRoot    string
	bootID      string
	hasBootID   bool
	tickRate    int64
	hasTickRate bool
	clock       func() int64

	mu   sync.Mutex
	prev map[string]any
}

// NewExternalCPUSampler initializes boot identity and tick scale for external CPU observations.
func NewExternalCPUSampler(opts ExternalCPUSamplerOptions) *ExternalCPUSampler {
	clk := opts.ClockNS
	if clk == nil {
		clk = defaultMonotonicNS
	}
	s := &ExternalCPUSampler{
		pid:        opts.ServerPID,
		startTicks: opts.ProcessStartTicks,
		procRoot:   opts.ProcRoot,
		clock:      clk,
	}
	if opts.TicksPerSecond > 0 {
		s.tickRate, s.hasTickRate = opts.TicksPerSecond, true
	} else if hz, ok := ClockTicksPerSecond(opts.ProcRoot); ok && hz > 0 {
		s.tickRate, s.hasTickRate = hz, true
	}
	if b, err := ReadBootID(opts.ProcRoot); err == nil && b != "" {
		s.bootID, s.hasBootID = b, true
	}
	return s
}

// BootID returns the initial boot identity captured by this sampler.
func (s *ExternalCPUSampler) BootID() (string, bool) { return s.bootID, s.hasBootID }

// TickRate returns the clock tick rate per second captured by this sampler.
func (s *ExternalCPUSampler) TickRate() (int64, bool) { return s.tickRate, s.hasTickRate }

// Capture reads one external-cpu.jsonl row with the sampler's bound identity.
func (s *ExternalCPUSampler) Capture(phase, requestID string) map[string]any {
	return CaptureExternalCPU(
		s.pid, s.startTicks, s.bootID, s.tickRate, phase, requestID, s.clock, s.procRoot,
	)
}

// SamplePercent captures one reading and computes host-minus-service CPU% since the prior reading.
// Returns (0, false, nil) on the baseline first call.
func (s *ExternalCPUSampler) SamplePercent() (float64, bool, error) {
	row := s.Capture("safety", "")
	if mr := asString(row["missing_reason"]); mr != "" {
		return 0, false, preflightErr("external_cpu_source_unavailable:" + mr)
	}
	s.mu.Lock()
	prev := s.prev
	s.prev = row
	s.mu.Unlock()
	if prev == nil {
		return 0, false, nil
	}
	return computeExternalCPUPercent(prev, row)
}

func computeExternalCPUPercent(prev, curr map[string]any) (float64, bool, error) {
	prevHost, okP := prev["host_ticks"].([]int64)
	currHost, okC := curr["host_ticks"].([]int64)
	if !okP || !okC || len(prevHost) != len(currHost) || (len(currHost) != 4 && len(currHost) != 8) {
		return 0, false, preflightErr("external_cpu_counter_changed:invalid_counter")
	}
	if prev["boot_id"] != curr["boot_id"] || prev["clock_ticks_per_second"] != curr["clock_ticks_per_second"] {
		return 0, false, preflightErr("external_cpu_counter_changed:counter_identity_changed")
	}
	prevSvc, _ := strictInt(prev["service_ticks"])
	currSvc, _ := strictInt(curr["service_ticks"])
	var total int64
	deltas := make([]int64, len(currHost))
	for i := range currHost {
		deltas[i] = currHost[i] - prevHost[i]
		if deltas[i] < 0 {
			return 0, false, preflightErr("external_cpu_counter_changed:counter_regression")
		}
		total += deltas[i]
	}
	svcDelta := currSvc - prevSvc
	if svcDelta < 0 {
		return 0, false, preflightErr("external_cpu_counter_changed:counter_regression")
	}
	if total == 0 {
		return 0, false, preflightErr("external_cpu_counter_changed:zero_host_interval")
	}
	busy := total - deltas[3]
	if len(currHost) == 8 {
		busy -= deltas[4]
	}
	if svcDelta > busy {
		return 0, false, preflightErr("external_cpu_counter_changed:host_process_counter_skew")
	}
	pct := float64(busy-svcDelta) / float64(total) * 100.0
	if math.IsNaN(pct) || math.IsInf(pct, 0) {
		return 0, false, preflightErr("external_cpu_counter_changed:invalid_counter")
	}
	return pct, true, nil
}
