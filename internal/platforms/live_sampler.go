package platforms

import (
	"cmp"
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/evidence"
)

const (
	ExternalCPULinuxSource, ExternalCPUMacOSSource                   = "linux.proc.host_minus_bound_pid.v1", "macos.psutil.host_minus_bound_pid.v1"
	MacOSTicksPerSecond                                        int64 = 1_000_000
	NvidiaGPUMemoryCollector, NvidiaGPUMemoryMetric                  = "nvidia-gpu-memory.v1", "service_gpu_memory"
	NvidiaGPUMemorySource                                            = "nvidia-smi:query-compute-apps:used_memory"
	NvidiaGPUMemoryTimeout, DefaultNvidiaSubprocessMinInterval       = 2 * time.Second, 1 * time.Second
)

type (
	TrialSamplerSink interface {
		RecordSample(row map[string]any) error
		RecordObservationLog(logName string, row map[string]any) error
		RecordObservation(kind string, stage string, payload map[string]any) error
		FlushDue() error
		ClockNS() int64
	}
	LiveSampler = *liveSampler
	BoundWorker struct {
		PID        int
		StartTicks int64
	}
	LiveSamplerOptions struct {
		Sink                          TrialSamplerSink
		Config, StartEnvironment      map[string]any
		ServerPID                     int
		ProcessStartTicks, IntervalMS int64
		ProcRoot                      string
		EnvironmentFn                 func(ctx context.Context, constants map[string]any) (map[string]any, error)
		DisableGPU, DisableSensors    bool
	}
	ExternalCPUSamplerOptions struct {
		ServerPID         int
		ProcessStartTicks int64
		ProcRoot          string
		ClockNS           func() int64
	}
	ExternalCPUSampler struct {
		pid              int
		startTicks, hz   int64
		procRoot, bootID string
		clock            func() int64
		mu               sync.Mutex
		prev             map[string]any
	}
	NvidiaGPURunFunc       func(ctx context.Context, executable string, args []string) (string, int, error)
	NvidiaNVMLQueryFunc    func(pids map[int]struct{}) (bytes *int64, reason string, usedNVML bool)
	NvidiaGPUPollerOptions struct {
		Executable                string
		DisableAuto, DisableNVML  bool
		Timeout, MinSubprocessGap time.Duration
		ClockNS                   func() int64
		RunCmd                    NvidiaGPURunFunc
		NVMLQueryFn               NvidiaNVMLQueryFunc
		StartTicksFn              func(pid int) (int64, error)
		ChildrenFn                func(pid int) ([]int, error)
	}
	NvidiaGPUMemoryPoller struct {
		executable             string
		timeout, minSubprocGap time.Duration
		clock                  func() int64
		runCmd                 NvidiaGPURunFunc
		nvmlQuery              NvidiaNVMLQueryFunc
		startTicksFn           func(pid int) (int64, error)
		childrenFn             func(pid int) ([]int, error)
		mu                     sync.Mutex
		nvmlFellBack, hasLast  bool
		lastSubprocNS          int64
	}
	procCPUCounters struct{ userTicks, systemTicks int64 }
	samplerSensors  struct {
		metadata func() map[string]any
		collect  func(phase, requestID any) []map[string]any
		close    func()
	}
	liveSampler struct {
		resourceMode, disableGPU, disableSens, hasSensors                   bool
		collectorID, procRoot, bootID                                       string
		sink                                                                TrialSamplerSink
		config                                                              map[string]any
		serverPID                                                           int
		startTicks, intervalMS, tickRate, pageSize, lastEnvNS, nextSensorNS int64
		clock                                                               func() int64
		envFn                                                               func(ctx context.Context, constants map[string]any) (map[string]any, error)
		sensors                                                             samplerSensors
		gpuPoller                                                           *NvidiaGPUMemoryPoller
		mu, periodicMu, boundaryMu, extCPUMu                                sync.Mutex
		phase, requestID                                                    string
		workers                                                             []BoundWorker
		envConsts                                                           map[string]any
		processLost, started, alive, stopped, hasEnvEmit, hasSensorEmit     bool
		loopErr                                                             error
		stopCh, doneCh                                                      chan struct{}
		cancel                                                              context.CancelFunc
	}
)

var (
	monoOrigin                 = time.Now()
	nvidiaGPUQueryArgs         = []string{"--query-compute-apps=pid,used_memory", "--format=csv,noheader,nounits"}
	periodicEnvOmittedFields   = stringSet("cpu_flags", "os_release", "gpu", "mem_available_bytes", "page_size_bytes")
	windowsUnavailableMetrics  = []string{"service_cpu_ticks", "system_swap_in", "system_swap_out", "temperature", "frequency", "gpu_utilization", "power", "energy"}
	windowsResourceLimitations = []string{"sampled_memory_not_instantaneous_peak", "external_cpu_and_boundary_environment_not_collected", "strict_performance_comparison_not_qualified"}
)

func defaultMonotonicNS() int64         { return max(time.Since(monoOrigin).Nanoseconds(), 0) }
func isNativeProcRoot(p string) bool    { return p == "" || p == "/proc" }
func isNativeMacOS(p string) bool       { return runtime.GOOS == "darwin" && isNativeProcRoot(p) }
func isNativeWindows(p string) bool     { return runtime.GOOS == "windows" && isNativeProcRoot(p) }
func effectiveProcRoot(p string) string { return firstNonBlankText(p, "/proc") }
func HostAvailableMemoryBytes() (int64, bool) {
	a, r := readNativeMemAvailable()
	return a, r == "" && a >= 0
}
func NewMemorySampler(opts LiveSamplerOptions) LiveSampler   { return newLiveSampler(false, opts) }
func NewResourceSampler(opts LiveSamplerOptions) LiveSampler { return newLiveSampler(true, opts) }
func ResourceCollectorID(procRoot string) string {
	return pick(isNativeMacOS(procRoot), "macos-resource.v1", pick(isNativeWindows(procRoot), "windows-resource.v1", "linux-resource.v2"))
}
func noopSamplerSensors() samplerSensors {
	return samplerSensors{metadata: func() map[string]any {
		return map[string]any{"sources": []map[string]any{}, "discovery_issues": []map[string]any{}, "limitations": []string{"no_throttling_inference", "no_cross_sensor_aggregation", "hwmon_driver_units_not_verified"}, "missing_metrics": []string{"temperature", "frequency"}}
	}}
}
func ClockTicksPerSecond(procRoot string) (int64, bool) {
	if isNativeMacOS(procRoot) {
		return MacOSTicksPerSecond, true
	}
	if !isNativeProcRoot(procRoot) {
		return 100, true
	}
	return readNativeClockTicksPerSecond()
}
func ReadBootID(procRoot string) (string, error) {
	var val string
	var err error
	if isNativeMacOS(procRoot) {
		val, err = readNativeBootID()
	} else if raw, ok := readTrimmedFile(filepath.Join(effectiveProcRoot(procRoot), "sys", "kernel", "random", "boot_id")); ok {
		val = raw
	} else {
		err = os.ErrNotExist
	}
	if err != nil {
		return "", err
	}
	ok := val != "" && len(val) <= 128
	return pick(ok, val, ""), pick(ok, error(nil), errors.New("boot_identity_unavailable"))
}
func newLiveSampler(resourceMode bool, opts LiveSamplerOptions) *liveSampler {
	ep, clk := asMap(opts.Config["endpoint"]), defaultMonotonicNS
	if opts.Sink != nil {
		clk = opts.Sink.ClockNS
	}
	collID := pick(resourceMode, ResourceCollectorID(opts.ProcRoot), pick(isNativeMacOS(opts.ProcRoot), "macos-memory.v1", pick(isNativeWindows(opts.ProcRoot), "windows-memory.v1", "linux-memory.v1")))
	return &liveSampler{
		resourceMode: resourceMode, collectorID: collID, sink: opts.Sink, config: opts.Config,
		serverPID: cmp.Or(opts.ServerPID, int(asInt64Default(ep["server_pid"], 0))), startTicks: cmp.Or(opts.ProcessStartTicks, asInt64Default(ep["process_start_ticks"], 0)),
		intervalMS: posOr(posOr(opts.IntervalMS, asInt64Default(asMap(opts.Config["telemetry"])["interval_ms"], 0)), int64(200)),
		procRoot:   opts.ProcRoot, clock: clk, envFn: pick(opts.EnvironmentFn != nil, opts.EnvironmentFn, EnvironmentSnapshot),
		disableGPU: opts.DisableGPU, disableSens: opts.DisableSensors, phase: "probe", envConsts: CaptureEnvConstants(opts.StartEnvironment),
	}
}
func (s *liveSampler) usesUnixResource() bool {
	return s.resourceMode && (s.collectorID == "linux-resource.v2" || s.collectorID == "macos-resource.v1")
}
func (s *liveSampler) Alive() bool { return withMu(&s.mu, func() bool { return s.alive }) }
func (s *liveSampler) SetPhase(phase string, requestID ...string) {
	reqID := ""
	if len(requestID) > 0 {
		reqID = requestID[0]
	}
	withMu(&s.mu, func() bool { s.phase, s.requestID = phase, reqID; return true })
}
func (s *liveSampler) Start(ctx context.Context) error {
	ctx = ctxOrBg(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if withMu(&s.mu, func() bool { return s.started }) {
		return errors.New("live_sampler_already_started")
	}
	if s.config != nil {
		var err error
		if s.workers, err = boundWorkers(s.config); err != nil {
			return err
		}
	}
	if err := s.initAndPrepare(); err != nil {
		s.cleanupResources()
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	withMu(&s.mu, func() bool {
		s.started, s.alive, s.stopped, s.stopCh, s.doneCh, s.cancel = true, true, false, make(chan struct{}), make(chan struct{}), cancel
		return true
	})
	go s.runLoop(runCtx)
	return nil
}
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
	doneCh, cancel := s.doneCh, s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if doneCh != nil {
		<-doneCh
	}
	return withMu(&s.mu, func() error { return s.loopErr })
}
func (s *liveSampler) initAndPrepare() error {
	if s.usesUnixResource() {
		if hz, ok := ClockTicksPerSecond(s.procRoot); ok && hz > 0 {
			s.tickRate = hz
		}
		s.bootID, _ = ReadBootID(s.procRoot)
		if ps, ok := readNativePageSize(); ok && ps > 0 {
			s.pageSize = ps
		}
		if s.sink != nil {
			macos := s.collectorID == "macos-resource.v1"
			obs := map[string]any{"kind": pick(macos, "macos-environment-observer.v1", "linux-environment-observer.v1"), "environment_interval_ms": int64(1000), "external_cpu_interval_ms": s.intervalMS, "external_cpu_boundary": "request_end", "scope": "environment_identity_and_host_minus_bound_pid_cpu", "cost_scope": "present_in_both_arms_not_measured_by_incremental_abba"}
			bnd := map[string]any{"kind": pick(macos, "outside-request-environment.macos.v1", "outside-request-environment.v1"), "boundaries": []string{"before_send", "after_terminal"}, "sources": []string{"environment_snapshot", "host_minus_bound_pid_cpu"}, "scope": "outside_request_timing_shared_guard_not_continuous_monitoring"}
			setIf(obs, macos, "collector", s.collectorID)
			setIf(bnd, macos, "collector", s.collectorID)
			if err := cmp.Or(s.sink.RecordObservation("observer", "prepare", obs), s.sink.RecordObservation("boundary_observer", "prepare", bnd)); err != nil {
				return err
			}
		}
		s.sensors, s.hasSensors = noopSamplerSensors(), true
		if !s.disableSens {
			s.sensors = newPlatformSensors(s.collectorID, "")
		}
	}
	if !s.disableGPU && isNativeProcRoot(s.procRoot) {
		s.gpuPoller = NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{ClockNS: s.clock})
	}
	if s.sink == nil || !s.resourceMode {
		return nil
	}
	if s.collectorID == "windows-resource.v1" {
		unavail := make(map[string]any, len(windowsUnavailableMetrics))
		for _, m := range windowsUnavailableMetrics {
			unavail[m] = map[string]any{"value": nil, "missing_reason": "windows_resource_metric_not_collected"}
		}
		return s.sink.RecordObservation("collector", "prepare", map[string]any{"schema_version": evidence.SchemaVersion, "collector": "windows-resource.v1", "interval_ms": s.intervalMS, "sources": map[string]any{"system_mem_available": "psutil:virtual_memory:available", "service_rss": "psutil:Process.memory_info:rss"}, "rss_scope": "bound_pid_excludes_child_processes_and_gpu_memory", "process_start_source": "GetProcessTimes:creation_FILETIME_100ns_since_1601", "sensors": map[string]any{"sources": []map[string]any{}, "discovery_issues": []map[string]any{{"reason": "windows_resource_sensors_not_collected"}}, "missing_metrics": []string{"temperature", "frequency", "power", "energy"}}, "unavailable_metrics": unavail, "limitations": slices.Clone(windowsResourceLimitations)})
	}
	var sensorMeta any
	if s.hasSensors && s.sensors.metadata != nil {
		sensorMeta = s.sensors.metadata()
	}
	payload := map[string]any{"schema_version": evidence.SchemaVersion, "collector": s.collectorID, "sensors": sensorMeta, "clock_ticks_per_second": posAny(s.tickRate), "page_size_bytes": posAny(s.pageSize), "interval_ms": s.intervalMS, "boot_id": nonEmptyAny(s.bootID), "cpu_scope": "bound_pid_all_threads_excludes_child_processes", "counter_timestamp": "read_interval_midpoint", "boundary_samples": "not_interpolated", "swap_scope": "host_including_swap_and_zram_not_model_attribution"}
	if s.collectorID == "macos-resource.v1" {
		payload["boot_source"], payload["process_start_source"], payload["swap_scope"] = "sysctl:kern.bootsessionuuid", "psutil:macos:raw_kernel_starttime:microseconds", "host_swap_excludes_compression_not_model_attribution"
	}
	return s.sink.RecordObservation("collector", "prepare", payload)
}
func (s *liveSampler) cleanupResources() {
	if s.hasSensors && s.sensors.close != nil {
		s.sensors.close()
	}
}
func (s *liveSampler) recordError(err error) {
	if err != nil {
		withMu(&s.mu, func() bool { s.loopErr = cmp.Or(s.loopErr, err); return true })
	}
}
func (s *liveSampler) snapshotState() (string, string, []BoundWorker, map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.phase, s.requestID, slices.Clone(s.workers), s.envConsts
}
func (s *liveSampler) recordSample(row map[string]any) error {
	if s.sink != nil {
		return s.sink.RecordSample(row)
	}
	return nil
}
func (s *liveSampler) recordLog(name string, row map[string]any) error {
	if s.sink != nil {
		return s.sink.RecordObservationLog(name, row)
	}
	return nil
}
func (s *liveSampler) runLoopStep(ctx context.Context, intervalNS int64, dueNS, envDueNS *int64) error {
	actualNS, err := s.clock(), error(nil)
	resourceDue := !s.resourceMode || actualNS >= *dueNS
	var sched map[string]any
	if resourceDue {
		sched = map[string]any{"scheduled_ns": *dueNS, "actual_ns": actualNS, "late_ns": max(actualNS-*dueNS, 0)}
		err = s.runPeriodicTick(ctx)
	}
	if err == nil && actualNS >= *envDueNS {
		phase, _, _, consts := s.snapshotState()
		out := map[string]any{}
		if envRaw, e := s.envFn(ctx, consts); e == nil {
			for k, v := range envRaw {
				setIf(out, !periodicEnvOmittedFields[k], k, v)
			}
		}
		monoNS := withMu(&s.mu, func() int64 {
			m := s.clock()
			m = pick(s.hasEnvEmit && m <= s.lastEnvNS, s.lastEnvNS+1, m)
			s.lastEnvNS, s.hasEnvEmit = m, true
			return m
		})
		if err = s.recordLog("environment.jsonl", map[string]any{"monotonic_ns": monoNS, "phase": phase, "snapshot": out}); err == nil {
			*envDueNS = pick(!s.resourceMode, actualNS+int64(time.Second), advanceScheduleNS(*envDueNS, int64(time.Second), s.clock()))
		}
	}
	if s.sink != nil {
		tryDo(&err, s.sink.FlushDue)
	}
	if err == nil && resourceDue {
		sched["collector_work_ns"] = max(s.clock()-actualNS, 0)
		if err = s.recordLog("schedule.jsonl", sched); err == nil {
			*dueNS = advanceScheduleNS(*dueNS, intervalNS, s.clock())
		}
	}
	return err
}
func (s *liveSampler) runLoop(ctx context.Context) {
	defer func() {
		s.cleanupResources()
		withMu(&s.mu, func() bool { s.alive = false; return true })
		close(s.doneCh)
	}()
	intervalNS, dueNS, envDueNS := s.intervalMS*int64(time.Millisecond), s.clock(), s.clock()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ctx.Done():
			return
		default:
		}
		if err := s.runLoopStep(ctx, intervalNS, &dueNS, &envDueNS); err != nil {
			s.recordError(err)
			return
		}
		if dur := time.Duration(pick(s.resourceMode && envDueNS < dueNS, envDueNS, dueNS) - s.clock()); dur > 0 {
			timer := time.NewTimer(dur)
			select {
			case <-s.stopCh:
				timer.Stop()
				return
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}
func (s *liveSampler) emitExternalCPU(phase, reqID string) error {
	s.extCPUMu.Lock()
	defer s.extCPUMu.Unlock()
	return s.recordLog("external-cpu.jsonl", CaptureExternalCPU(s.serverPID, s.startTicks, s.bootID, s.tickRate, phase, reqID, s.clock, s.procRoot))
}
func (s *liveSampler) runPeriodicTick(ctx context.Context) error {
	s.periodicMu.Lock()
	phase, reqID, workers, _ := s.snapshotState()
	rows := s.sampleMemoryRows(phase, reqID, workers)
	if s.usesUnixResource() {
		if err := s.emitExternalCPU(phase, reqID); err != nil {
			s.periodicMu.Unlock()
			return err
		}
		rows = append(rows, s.collectCounters(phase, reqID, "periodic")...)
	}
	if s.gpuPoller != nil {
		rows = append(rows, s.gpuPoller.Collect(ctx, s.serverPID, s.startTicks, workers, phase, reqID)...)
	}
	s.periodicMu.Unlock()
	if s.usesUnixResource() && s.hasSensors && s.sensors.collect != nil {
		if batchStart := s.clock(); s.collectorID != "macos-resource.v1" || !s.hasSensorEmit || batchStart >= s.nextSensorNS {
			s.nextSensorNS, s.hasSensorEmit = batchStart+max(s.intervalMS*int64(time.Millisecond), int64(2*time.Second)), true
			if sensorRows := s.sensors.collect(phase, nonEmptyAny(reqID)); len(sensorRows) > 0 {
				wall0, _ := strictInt(sensorRows[0]["read_started_ns"])
				span := max(s.clock(), batchStart) - batchStart
				for _, row := range sensorRows {
					origS, _ := strictInt(row["read_started_ns"])
					origE, _ := strictInt(row["read_finished_ns"])
					relS := min(max(origS-wall0, 0), span)
					row["read_started_ns"], row["read_finished_ns"] = batchStart+relS, batchStart+min(max(origE-wall0, relS), span)
				}
				rows = append(rows, sensorRows...)
			}
		}
	}
	for _, row := range rows {
		if err := s.recordSample(row); err != nil {
			return err
		}
	}
	return nil
}
func (s *liveSampler) OnBoundary(stage, requestID string, extra map[string]any) {
	s.mu.Lock()
	if requestID != "" && (stage == "before_request" || stage == "before_send" || stage == "request_start") {
		s.requestID = requestID
	}
	phase, reqID := firstNonBlankText(extra["phase"], s.phase), firstNonBlankText(requestID, s.requestID)
	s.mu.Unlock()
	if !s.usesUnixResource() {
		return
	}
	s.boundaryMu.Lock()
	defer s.boundaryMu.Unlock()
	observe := func(boundary string) {
		if s.sink == nil {
			return
		}
		_, _, _, consts := s.snapshotState()
		started := s.clock()
		envSnap, err := s.envFn(context.Background(), consts)
		if err != nil || envSnap == nil {
			envSnap = map[string]any{}
		} else if consts == nil && len(envSnap) > 0 {
			withMu(&s.mu, func() bool { s.envConsts = CaptureEnvConstants(envSnap); return true })
		}
		s.recordError(s.recordLog("request-environment.jsonl", map[string]any{"phase": phase, "request_id": nonEmptyAny(reqID), "boundary": boundary, "read_started_ns": started, "read_finished_ns": max(s.clock(), started), "environment": envSnap, "cpu": CaptureExternalCPU(s.serverPID, s.startTicks, s.bootID, s.tickRate, phase, reqID, s.clock, s.procRoot)}))
	}
	emitIdleRSS := func() {
		started := s.clock()
		_, _, workers, _ := s.snapshotState()
		val, reason, _ := readRSS(s.serverPID, s.startTicks, s.procRoot, workers, false)
		src := pick(s.collectorID == "macos-resource.v1", "psutil:Process.memory_info:rss:cycle_confirmed_idle", "/proc/<pid>/status:VmRSS:cycle_confirmed_idle")
		s.recordError(s.recordSample(memorySample("residual", reqID, "service_rss", val, src, started, max(s.clock(), started), &s.serverPID, &s.startTicks, reason)))
	}
	switch stage {
	case "before_request", "before_send":
		observe("before_send")
	case "after_terminal":
		observe("after_terminal")
	case "idle_cycle_rss":
		emitIdleRSS()
	case "request_start", "request_end", "idle":
		if stage == "idle" && (extra["idle_cycle_rss"] == true || extra["cycle_rss"] == true) {
			emitIdleRSS()
		}
		started := s.clock()
		if stage == "request_end" {
			s.recordError(s.emitExternalCPU(phase, reqID))
			observe("after_terminal")
		}
		for _, row := range s.collectCounters(phase, reqID, stage) {
			s.recordError(s.recordSample(row))
		}
		s.recordError(s.recordLog("schedule.jsonl", map[string]any{"phase": phase, "request_id": nonEmptyAny(reqID), "capture": stage, "read_started_ns": started, "read_finished_ns": max(s.clock(), started), "kind": "resource_boundary"}))
	}
}
func (s *liveSampler) counterRow(phase, reqID, metric, source string, value *int64, reason string, startedNS, finishedNS int64, capture string, rawCPU map[string]any) map[string]any {
	isCPU := metric == "service_cpu_ticks"
	return map[string]any{"phase": phase, "request_id": nonEmptyAny(reqID), "metric_name": metric, "value": pick[any](reason == "", ptrVal(value), nil), "unit": pick(isCPU, "ticks", "pages"), "source": source, "read_started_ns": startedNS, "read_finished_ns": finishedNS, "server_pid": pick[any](isCPU, s.serverPID, nil), "process_start_ticks": pick[any](isCPU, s.startTicks, nil), "missing_reason": nonEmptyAny(reason), "collector": s.collectorID, "boot_id": nonEmptyAny(s.bootID), "clock_ticks_per_second": pick[any](isCPU, posAny(s.tickRate), nil), "page_size_bytes": pick[any](!isCPU, posAny(s.pageSize), nil), "raw_cpu": pick[any](isCPU && reason == "" && rawCPU != nil, rawCPU, nil), "capture": capture}
}
func (s *liveSampler) collectCounters(phase, reqID, capture string) []map[string]any {
	macos, started, reason := s.collectorID == "macos-resource.v1", s.clock(), ""
	var valPtr *int64
	var rawCPU map[string]any
	switch {
	case s.bootID == "":
		reason = "boot_identity_unavailable"
	case !macos && s.tickRate <= 0:
		reason = "counter_scale_unavailable"
	case withMu(&s.mu, func() bool { return s.processLost }):
		reason = "source_changed"
	default:
		var c procCPUCounters
		if macos {
			c, reason = readNativeProcessCPU(s.serverPID, s.startTicks)
		} else {
			c, reason = readProcCPUFrom(effectiveProcRoot(s.procRoot), s.serverPID, s.startTicks)
		}
		if reason == "" {
			valPtr, rawCPU = ptrOf(c.userTicks+c.systemTicks), map[string]any{"user_ticks": c.userTicks, "system_ticks": c.systemTicks}
		} else if reason == "source_changed" {
			withMu(&s.mu, func() bool { s.processLost = true; return true })
		}
	}
	rows := []map[string]any{s.counterRow(phase, reqID, "service_cpu_ticks", pick(macos, "psutil:Process.cpu_times:user+system", "/proc/<pid>/stat:utime+stime"), valPtr, reason, started, max(s.clock(), started), capture, rawCPU)}
	started, commonReason := s.clock(), ""
	specs := pick(macos, [2][3]string{{"system_swap_in", "host_statistics64:swapins", "pswpin"}, {"system_swap_out", "host_statistics64:swapouts", "pswpout"}}, [2][3]string{{"system_swap_in", "/proc/vmstat:pswpin", "pswpin"}, {"system_swap_out", "/proc/vmstat:pswpout", "pswpout"}})
	var snap map[string]int64
	switch {
	case s.bootID == "":
		commonReason = "boot_identity_unavailable"
	case s.pageSize <= 0:
		commonReason = "counter_scale_unavailable"
	case macos:
		snap, commonReason = readNativeSwap(s.pageSize)
	default:
		if v, err := readProcSwapFrom(effectiveProcRoot(s.procRoot)); err != nil {
			commonReason = pick(errors.Is(err, os.ErrPermission), "permission_denied", "source_unavailable")
		} else {
			snap = v
		}
	}
	finished := max(s.clock(), started)
	for _, spec := range specs {
		var sv *int64
		sr := commonReason
		if sr == "" {
			if v, ok := snap[spec[2]]; !ok {
				sr = pick(macos, "source_unavailable", "invalid_counter")
			} else if v < 0 {
				sr = "invalid_counter"
			} else {
				sv = &v
			}
		}
		rows = append(rows, s.counterRow(phase, reqID, spec[0], spec[1], sv, sr, started, finished, capture, nil))
	}
	return rows
}
func (s *liveSampler) sampleMemoryRows(phase, reqID string, workers []BoundWorker) []map[string]any {
	winRes := s.collectorID == "windows-resource.v1"
	memSrc, rssSrc := "/proc/meminfo:MemAvailable", "/proc/<pid>/status:VmRSS"
	if winRes || isNativeMacOS(s.procRoot) {
		memSrc, rssSrc = "psutil:virtual_memory:available", "psutil:Process.memory_info:rss"
	} else if isNativeWindows(s.procRoot) {
		memSrc, rssSrc = "GlobalMemoryStatusEx:ullAvailPhys", "GetProcessMemoryInfo:WorkingSetSize"
	}
	started, availReason := s.clock(), ""
	var availVal *int64
	if isNativeProcRoot(s.procRoot) {
		if v, r := readNativeMemAvailable(); r == "" {
			availVal = &v
		} else {
			availReason = pick(winRes, "source_unavailable", r)
		}
	} else if v, err := readProcMemAvailableFrom(effectiveProcRoot(s.procRoot)); err == nil {
		availVal = &v
	} else {
		availReason = "sensor_unavailable"
	}
	out := []map[string]any{memorySample(phase, reqID, "system_mem_available", availVal, memSrc, started, max(s.clock(), started), nil, nil, availReason)}
	started, rssReason := s.clock(), ""
	var rssVal *int64
	if withMu(&s.mu, func() bool { return winRes && s.processLost }) {
		rssReason = "source_changed"
	} else if v, r, markLost := readRSS(s.serverPID, s.startTicks, s.procRoot, workers, winRes); true {
		rssVal, rssReason = v, r
		if markLost {
			withMu(&s.mu, func() bool { s.processLost = true; return true })
		}
	}
	return append(out, memorySample(phase, reqID, "service_rss", rssVal, rssSrc, started, max(s.clock(), started), &s.serverPID, &s.startTicks, rssReason))
}
func memorySample(phase, requestID, metricName string, value *int64, source string, startedNS, finishedNS int64, pid *int, ticks *int64, missingReason string) map[string]any {
	return map[string]any{"phase": phase, "request_id": nonEmptyAny(requestID), "metric_name": metricName, "value": ptrVal(value), "unit": "bytes", "source": source, "read_started_ns": startedNS, "read_finished_ns": finishedNS, "server_pid": ptrVal(pid), "process_start_ticks": ptrVal(ticks), "missing_reason": nonEmptyAny(missingReason)}
}
func readRSS(pid int, startTicks int64, procRoot string, workers []BoundWorker, winRes bool) (*int64, string, bool) {
	native := winRes || (isNativeProcRoot(procRoot) && (runtime.GOOS == "darwin" || runtime.GOOS == "windows"))
	var total int64
	for _, t := range append([]BoundWorker{{pid, startTicks}}, workers...) {
		var part int64
		var reason string
		var perm, gone bool
		if native {
			part, reason, perm, gone = readNativeSingleRSS(t.PID, t.StartTicks)
		} else {
			part, reason = readProcSingleRSSFrom(effectiveProcRoot(procRoot), t.PID, t.StartTicks)
		}
		if reason != "" {
			if !winRes {
				return nil, reason, false
			}
			return nil, pick(perm, "permission_denied", pick(reason == "source_changed", "source_changed", "source_unavailable")), pick(perm, false, pick(reason == "source_changed", true, gone))
		}
		total += part
	}
	return &total, "", false
}
func boundWorkers(config map[string]any) ([]BoundWorker, error) {
	ep := asMap(config["endpoint"])
	bp, bsha := asString(ep["binding_path"]), asString(ep["binding_sha256"])
	if bp == "" && bsha == "" {
		return nil, nil
	}
	if bp == "" || bsha == "" {
		return nil, preflightErr("local_engine_binding_invalid")
	}
	if gotSHA, _, err := evidence.SHA256File(bp); err != nil {
		return nil, preflightErr("local_engine_json_unreadable")
	} else if gotSHA != bsha {
		return nil, preflightErr("local_engine_binding_invalid")
	}
	binding, err := evidence.ReadJSONObject(bp)
	if err != nil {
		return nil, preflightErr("local_engine_json_unreadable")
	}
	rawWorkers, ok := asMap(binding["service"])["workers"].([]any)
	if !ok {
		return nil, preflightErr("local_engine_binding_invalid")
	}
	seen := map[int]bool{}
	if rootPID, ok := strictInt(ep["server_pid"]); ok {
		seen[int(rootPID)] = true
	}
	workers := make([]BoundWorker, 0, len(rawWorkers))
	for _, rawItem := range rawWorkers {
		item := asMap(rawItem)
		wpid, okP := strictInt(item["pid"])
		wticks, okT := strictInt(item["start_ticks"])
		if item == nil || !okP || wpid <= 0 || !okT || wticks <= 0 {
			return nil, preflightErr("local_engine_binding_invalid")
		}
		if !seen[int(wpid)] {
			seen[int(wpid)], workers = true, append(workers, BoundWorker{int(wpid), wticks})
		}
	}
	return workers, nil
}
func advanceScheduleNS(dueNS, intervalNS, nowNS int64) int64 {
	if intervalNS <= 0 {
		return nowNS
	}
	if dueNS += intervalNS; dueNS < nowNS {
		dueNS += ((nowNS-dueNS)/intervalNS + 1) * intervalNS
	}
	return dueNS
}
func CaptureExternalCPU(pid int, startTicks int64, bootID string, hz int64, phase, requestID string, clock func() int64, procRoot string) map[string]any {
	clock = pick(clock != nil, clock, defaultMonotonicNS)
	started, src, reason := clock(), ExternalCPULinuxSource, ""
	var host []int64
	var svc *int64
	if isNativeMacOS(procRoot) {
		src = ExternalCPUMacOSSource
		if bootID == "" {
			reason = "boot_identity_changed"
		} else if hz != MacOSTicksPerSecond {
			reason = "invalid_counter"
		} else if h, hr := readNativeHostCPU(); hr != "" {
			reason = hr
		} else if c, cr := readNativeProcessCPU(pid, startTicks); cr != "" {
			reason = cr
		} else {
			host, svc = h, ptrOf(c.userTicks+c.systemTicks)
		}
	} else if root := effectiveProcRoot(procRoot); true {
		if h, err := readProcHostCPUFrom(root); bootID == "" || hz <= 0 || err != nil {
			reason = "external_cpu_source_unavailable_or_changed"
		} else if c, cr := readProcCPUFrom(root, pid, startTicks); cr != "" {
			reason = "external_cpu_source_unavailable_or_changed"
		} else {
			host, svc = h, ptrOf(c.userTicks+c.systemTicks)
		}
	}
	return map[string]any{"source": src, "phase": phase, "request_id": nonEmptyAny(requestID), "read_started_ns": started, "read_finished_ns": clock(), "server_pid": pid, "process_start_ticks": startTicks, "boot_id": nonEmptyAny(bootID), "clock_ticks_per_second": posAny(hz), "host_ticks": pick[any](reason == "" && host != nil, slices.Clone(host), nil), "service_ticks": pick[any](reason == "", ptrVal(svc), nil), "missing_reason": nonEmptyAny(reason)}
}
func NewExternalCPUSampler(opts ExternalCPUSamplerOptions) *ExternalCPUSampler {
	hz, _ := ClockTicksPerSecond(opts.ProcRoot)
	bootID, _ := ReadBootID(opts.ProcRoot)
	return &ExternalCPUSampler{pid: opts.ServerPID, startTicks: opts.ProcessStartTicks, hz: hz, procRoot: opts.ProcRoot, bootID: bootID, clock: pick(opts.ClockNS != nil, opts.ClockNS, defaultMonotonicNS)}
}
func (s *ExternalCPUSampler) SamplePercent() (float64, bool, error) {
	row := CaptureExternalCPU(s.pid, s.startTicks, s.bootID, s.hz, "safety", "", s.clock, s.procRoot)
	if mr := asString(row["missing_reason"]); mr != "" {
		return 0, false, preflightErr("external_cpu_source_unavailable:" + mr)
	}
	prev := withMu(&s.mu, func() map[string]any { p := s.prev; s.prev = row; return p })
	if prev == nil {
		return 0, false, nil
	}
	fail := func(code string) (float64, bool, error) {
		return 0, false, preflightErr("external_cpu_counter_changed:" + code)
	}
	prevHost, okP := prev["host_ticks"].([]int64)
	currHost, okC := row["host_ticks"].([]int64)
	if !okP || !okC || len(prevHost) != len(currHost) || (len(currHost) != 4 && len(currHost) != 8) {
		return fail("invalid_counter")
	}
	if prev["boot_id"] != row["boot_id"] || prev["clock_ticks_per_second"] != row["clock_ticks_per_second"] {
		return fail("counter_identity_changed")
	}
	prevSvc, _ := strictInt(prev["service_ticks"])
	currSvc, _ := strictInt(row["service_ticks"])
	var total int64
	deltas := make([]int64, len(currHost))
	for i := range currHost {
		if deltas[i] = currHost[i] - prevHost[i]; deltas[i] < 0 {
			return fail("counter_regression")
		}
		total += deltas[i]
	}
	if svcDelta := currSvc - prevSvc; svcDelta < 0 {
		return fail("counter_regression")
	} else if total == 0 {
		return fail("zero_host_interval")
	} else {
		busy := total - deltas[3]
		if len(currHost) == 8 {
			busy -= deltas[4]
		}
		if svcDelta > busy {
			return fail("host_process_counter_skew")
		}
		if pct := float64(busy-svcDelta) / float64(total) * 100.0; !math.IsNaN(pct) && !math.IsInf(pct, 0) {
			return pct, true, nil
		}
	}
	return fail("invalid_counter")
}
func readProcStartTicksFrom(procRoot string, pid int) (int64, error) {
	if pid <= 0 {
		return 0, os.ErrNotExist
	}
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, err
	}
	st, ok := parseLinuxProcStatBytes(raw)
	return pick(ok, st.startTicks, int64(0)), pick(ok, error(nil), errors.New("invalid_proc_stat"))
}
func readProcKBField(path, field string) (int64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[0] == field && f[2] == "kB" {
			if kb, err := strconv.ParseInt(f[1], 10, 64); err == nil && kb >= 0 {
				return kb * 1024, nil
			}
		}
	}
	return -1, nil
}
func readProcSingleRSSFrom(procRoot string, pid int, startTicks int64) (int64, string) {
	val, reason, _ := readWithStableTicks(pid, startTicks, func(p int) (int64, error) { return readProcStartTicksFrom(procRoot, p) }, func() (int64, error) {
		return readProcKBField(filepath.Join(procRoot, strconv.Itoa(pid), "status"), "VmRSS:")
	})
	if reason != "" {
		return 0, reason
	}
	return pick(val >= 0, val, int64(0)), pick(val >= 0, "", "sensor_unavailable")
}
func readProcMemAvailableFrom(procRoot string) (int64, error) {
	val, err := readProcKBField(filepath.Join(procRoot, "meminfo"), "MemAvailable:")
	if err != nil {
		return 0, err
	}
	return pick(val >= 0, val, int64(0)), pick(val >= 0, error(nil), preflightErr("system_memory_unavailable"))
}
func readProcCPUFrom(procRoot string, pid int, startTicks int64) (procCPUCounters, string) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return procCPUCounters{}, pick(errors.Is(err, os.ErrPermission), "permission_denied", "source_unavailable")
	}
	if st, ok := parseLinuxProcStatBytes(raw); !ok || !st.hasCPU {
		return procCPUCounters{}, "invalid_counter"
	} else if st.startTicks != startTicks {
		return procCPUCounters{}, "source_changed"
	} else if after, err := readProcStartTicksFrom(procRoot, pid); err != nil {
		return procCPUCounters{}, "source_unavailable"
	} else if after != startTicks {
		return procCPUCounters{}, "source_changed"
	} else {
		return procCPUCounters{st.utime, st.stime}, ""
	}
}
func readProcHostCPUFrom(procRoot string) ([]int64, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, "stat"))
	if err != nil {
		return nil, err
	}
	firstLine, _, _ := strings.Cut(string(raw), "\n")
	fields := strings.Fields(firstLine)
	if len(fields) < 9 || fields[0] != "cpu" {
		return nil, errors.New("invalid_host_cpu_counters")
	}
	out := make([]int64, 8)
	for i := range 8 {
		if v, err := strconv.ParseInt(fields[i+1], 10, 64); err != nil || v < 0 {
			return nil, errors.New("invalid_host_cpu_counters")
		} else {
			out[i] = v
		}
	}
	return out, nil
}
func readProcSwapFrom(procRoot string) (map[string]int64, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, "vmstat"))
	if err != nil {
		return nil, err
	}
	counts, vals, out := map[string]int{}, map[string]int64{}, map[string]int64{}
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) == 2 && (f[0] == "pswpin" || f[0] == "pswpout") {
			counts[f[0]]++
			v, err := strconv.ParseInt(f[1], 10, 64)
			vals[f[0]] = pick(err == nil && v >= 0, v, int64(-1))
		}
	}
	for _, k := range []string{"pswpin", "pswpout"} {
		if counts[k] == 1 && vals[k] >= 0 {
			out[k] = vals[k]
		}
	}
	return out, nil
}
func NewNvidiaGPUMemoryPoller(opts NvidiaGPUPollerOptions) *NvidiaGPUMemoryPoller {
	exe, nvmlFn := opts.Executable, opts.NVMLQueryFn
	if exe == "" && !opts.DisableAuto {
		exe = FindNVIDIASMI()
	}
	if nvmlFn == nil && !opts.DisableAuto && !opts.DisableNVML && opts.RunCmd == nil && NVMLAvailable() {
		nvmlFn = QueryNVMLComputeProcessMemory
	}
	return &NvidiaGPUMemoryPoller{
		executable: exe, timeout: posOr(opts.Timeout, NvidiaGPUMemoryTimeout),
		minSubprocGap: pick(opts.MinSubprocessGap == 0, DefaultNvidiaSubprocessMinInterval, max(opts.MinSubprocessGap, 0)),
		clock:         pick(opts.ClockNS != nil, opts.ClockNS, defaultMonotonicNS), runCmd: pick(opts.RunCmd != nil, opts.RunCmd, defaultNvidiaGPURun), nvmlQuery: nvmlFn,
		startTicksFn: pick(opts.StartTicksFn != nil, opts.StartTicksFn, ProcessStartTicks), childrenFn: pick(opts.ChildrenFn != nil, opts.ChildrenFn, listRecursiveChildPIDs),
	}
}
func (p *NvidiaGPUMemoryPoller) Enabled() bool {
	return p != nil && (p.nvmlQuery != nil || p.executable != "")
}
func ParseNVIDIAComputeApps(stdout string, pids map[int]struct{}) (*int64, string) {
	var total int64
	for _, line := range strings.Split(stdout, "\n") {
		parts := strings.Split(line, ",")
		if len(parts) != 2 {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(parts[0])); err != nil {
			continue
		} else if _, ok := pids[pid]; !ok {
			continue
		} else if mib, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64); err != nil {
			return nil, "per_process_memory_unavailable"
		} else if math.IsNaN(mib) || math.IsInf(mib, 0) || mib < 0 || mib*float64(MIB) > float64(math.MaxInt64) {
			return nil, "invalid_memory_value"
		} else {
			total += int64(mib * float64(MIB))
		}
	}
	return &total, ""
}
func (p *NvidiaGPUMemoryPoller) Collect(ctx context.Context, pid int, startTicks int64, workers []BoundWorker, phase, requestID string) []map[string]any {
	if !p.Enabled() || (ctx != nil && ctx.Err() != nil) || !withMu(&p.mu, func() bool {
		if (p.nvmlQuery == nil || p.nvmlFellBack) && p.minSubprocGap > 0 {
			if nowNS := p.clock(); p.hasLast && nowNS-p.lastSubprocNS < int64(p.minSubprocGap) {
				return false
			} else {
				p.lastSubprocNS, p.hasLast = nowNS, true
			}
		}
		return true
	}) {
		return nil
	}
	return []map[string]any{p.Read(ctx, pid, startTicks, workers, phase, requestID)}
}
func (p *NvidiaGPUMemoryPoller) Read(ctx context.Context, pid int, startTicks int64, workers []BoundWorker, phase, requestID string) map[string]any {
	ctx, started, reason := ctxOrBg(ctx), p.clock(), ""
	var valPtr *int64
	if !p.Enabled() {
		reason = "source_unavailable"
	} else if cur, err := p.startTicksFn(pid); err != nil || cur != startTicks {
		reason = "source_changed"
	} else {
		pids := map[int]struct{}{pid: {}}
		for _, w := range workers {
			if w.PID > 0 && w.StartTicks > 0 {
				if wt, err := p.startTicksFn(w.PID); err == nil && wt == w.StartTicks {
					pids[w.PID] = struct{}{}
				}
			}
		}
		if kids, err := p.childrenFn(pid); err == nil {
			for _, k := range kids {
				if k > 0 {
					pids[k] = struct{}{}
				}
			}
		}
		usedNVML := false
		if p.nvmlQuery != nil {
			valPtr, reason, usedNVML = p.nvmlQuery(pids)
			withMu(&p.mu, func() bool {
				p.nvmlFellBack = !usedNVML
				if !usedNVML && p.executable != "" && !p.hasLast {
					p.lastSubprocNS, p.hasLast = started, true
				}
				return true
			})
		}
		if !usedNVML {
			if p.executable == "" {
				reason = "source_unavailable"
			} else {
				qCtx, cancel := context.WithTimeout(ctx, p.timeout)
				stdout, exitCode, runErr := p.runCmd(qCtx, p.executable, nvidiaGPUQueryArgs)
				timedOut := errors.Is(qCtx.Err(), context.DeadlineExceeded) || errors.Is(runErr, context.DeadlineExceeded)
				cancel()
				if timedOut {
					reason = "source_timeout"
				} else if runErr != nil || exitCode != 0 {
					reason = "source_unavailable"
				} else {
					valPtr, reason = ParseNVIDIAComputeApps(stdout, pids)
				}
			}
		}
		if cur, err := p.startTicksFn(pid); err != nil || cur != startTicks {
			valPtr, reason = nil, "source_changed"
		}
	}
	return map[string]any{"phase": phase, "request_id": nonEmptyAny(requestID), "metric_name": NvidiaGPUMemoryMetric, "value": pick[any](reason == "", ptrVal(valPtr), nil), "unit": "bytes", "source": NvidiaGPUMemorySource, "read_started_ns": started, "read_finished_ns": p.clock(), "server_pid": pid, "process_start_ticks": startTicks, "missing_reason": nonEmptyAny(reason), "collector": NvidiaGPUMemoryCollector}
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
