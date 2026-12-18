package platforms

import (
	"inferyard/internal/evidence"
)

var (
	periodicEnvOmittedFields = map[string]bool{
		"cpu_flags":           true,
		"os_release":          true,
		"gpu":                 true,
		"mem_available_bytes": true,
		"page_size_bytes":     true,
	}
	windowsUnavailableMetrics = []string{
		"service_cpu_ticks", "system_swap_in", "system_swap_out", "temperature",
		"frequency", "gpu_utilization", "power", "energy",
	}
	windowsResourceLimitations = []string{
		"sampled_memory_not_instantaneous_peak",
		"external_cpu_and_boundary_environment_not_collected",
		"strict_performance_comparison_not_qualified",
	}
)

// PeriodicEnvironment copies snapshot omitting constant/heavy fields matching environment_constants.py.
func PeriodicEnvironment(snapshot map[string]any) map[string]any {
	if snapshot == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(snapshot))
	for k, v := range snapshot {
		if !periodicEnvOmittedFields[k] {
			out[k] = v
		}
	}
	return out
}

// ObserverContract returns the common environment observer declaration matching
// environment_observer.py:observer_contract and internal/reporting/overhead_protocol.go:ObserverContract.
func ObserverContract(intervalMS int64, collector string) (map[string]any, error) {
	if collector == "" {
		collector = "linux-resource.v2"
	}
	if collector != "linux-resource.v2" && collector != "macos-resource.v1" {
		return nil, preflightErr("unsupported_overhead_collector")
	}
	macos := collector == "macos-resource.v1"
	kind := "linux-environment-observer.v1"
	if macos {
		kind = "macos-environment-observer.v1"
	}
	out := map[string]any{
		"kind":                     kind,
		"environment_interval_ms":  int64(1000),
		"external_cpu_interval_ms": intervalMS,
		"external_cpu_boundary":    "request_end",
		"scope":                    "environment_identity_and_host_minus_bound_pid_cpu",
		"cost_scope":               "present_in_both_arms_not_measured_by_incremental_abba",
	}
	if macos {
		out["collector"] = collector
	}
	return out, nil
}

type noopLinuxSensors struct{}

func newNoopLinuxSensors() liveSensors { return &noopLinuxSensors{} }

func (*noopLinuxSensors) Metadata() map[string]any {
	return map[string]any{
		"sources":          []map[string]any{},
		"discovery_issues": []map[string]any{},
		"limitations": []string{
			"no_throttling_inference",
			"no_cross_sensor_aggregation",
			"hwmon_driver_units_not_verified",
		},
		"missing_metrics": []string{"temperature", "frequency"},
	}
}

func (*noopLinuxSensors) Collect(any, any) []map[string]any { return nil }
func (*noopLinuxSensors) Close()                            {}

func (s *liveSampler) usesEnvironmentObserver() bool {
	if s.mode == SamplerModeEnvironmentOnly {
		return true
	}
	return s.mode == SamplerModeResource && s.collectorID != "windows-resource.v1"
}

func (s *liveSampler) usesResourceCounters() bool {
	return s.mode == SamplerModeResource && (s.collectorID == "linux-resource.v2" || s.collectorID == "macos-resource.v1")
}

func (s *liveSampler) usesGPUMemory() bool {
	if s.disableGPU || !isNativeProcRoot(s.procRoot) {
		return false
	}
	return s.mode == SamplerModeMemory || s.mode == SamplerModeResource
}

func (s *liveSampler) initAndPrepare() error {
	baseCollector := ResourceCollectorID(s.procRoot)
	if s.usesEnvironmentObserver() || s.mode == SamplerModeBoundaryOnly {
		if baseCollector == "macos-resource.v1" && s.explicitHZ != 0 && s.explicitHZ != MacOSTicksPerSecond {
			return preflightErr("invalid_macos_cpu_tick_rate")
		}
		if s.explicitHZ > 0 {
			s.tickRate, s.hasTickRate = s.explicitHZ, true
		} else if hz, ok := ClockTicksPerSecond(s.procRoot); ok && hz > 0 {
			s.tickRate, s.hasTickRate = hz, true
		}
		if b, err := ReadBootID(s.procRoot); err == nil && b != "" {
			s.bootID, s.hasBootID = b, true
		}
		if s.explicitPage > 0 {
			s.pageSize, s.hasPageSize = s.explicitPage, true
		} else if ps, ok := readNativePageSize(); ok && ps > 0 {
			s.pageSize, s.hasPageSize = ps, true
		}
	}

	if s.usesEnvironmentObserver() {
		obsContract, err := ObserverContract(s.intervalMS, baseCollector)
		if err != nil {
			return err
		}
		if s.sink != nil {
			if err := s.sink.RecordObservation("observer", "prepare", obsContract); err != nil {
				return err
			}
		}
	}

	if s.usesEnvironmentObserver() || s.mode == SamplerModeBoundaryOnly {
		s.mu.Lock()
		consts := s.envConsts
		s.mu.Unlock()
		bg := NewBoundaryGuard(BoundaryGuardOptions{
			Sink:              s.sink,
			ServerPID:         s.serverPID,
			ProcessStartTicks: s.startTicks,
			ProcRoot:          s.procRoot,
			BootID:            s.bootID,
			ClockNS:           s.clock,
			TicksPerSecond:    s.tickRate,
			EnvironmentFn:     s.envFn,
			EnvConstants:      consts,
		})
		s.mu.Lock()
		s.boundaryGuard = bg
		s.mu.Unlock()
		if err := bg.EmitPrepare(); err != nil {
			return err
		}
	}

	if s.usesResourceCounters() {
		if s.disableSens {
			s.sensors = newNoopLinuxSensors()
		} else {
			s.sensors = newPlatformSensors(s.collectorID, s.sysRoot)
		}
	}

	if s.usesGPUMemory() && s.gpuPoller == nil {
		s.gpuPoller = NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
			ClockNS:      s.clock,
			StartTicksFn: s.startTicksFn,
		})
		s.gpuPollerOwned = true
	}

	return s.emitCollectorPrepare()
}

func (s *liveSampler) emitCollectorPrepare() error {
	if s.sink == nil || s.mode == SamplerModeMemory {
		return nil
	}
	var payload map[string]any
	switch {
	case s.mode == SamplerModeResourceOff:
		payload = map[string]any{
			"schema_version": evidence.SchemaVersion,
			"collector":      "resource_off",
			"scope":          "periodic_and_boundary_collection_disabled",
		}
	case s.mode == SamplerModeEnvironmentOnly:
		payload = map[string]any{
			"schema_version": evidence.SchemaVersion,
			"collector":      "environment-only.v1",
			"scope":          "resource_metrics_disabled_common_environment_observer_enabled",
		}
	case s.mode == SamplerModeBoundaryOnly:
		payload = map[string]any{
			"schema_version": evidence.SchemaVersion,
			"collector":      "boundary-only.v1",
			"scope":          "outside_request_guards_only_no_periodic_collection",
		}
	case s.collectorID == "windows-resource.v1":
		s.limitations = append([]string(nil), windowsResourceLimitations...)
		payload = s.windowsCollectorPayload()
	default:
		payload = s.unixResourceCollectorPayload()
	}
	return s.sink.RecordObservation("collector", "prepare", payload)
}

func (s *liveSampler) unixResourceCollectorPayload() map[string]any {
	var tickVal, pageVal, bootVal any
	if s.hasTickRate {
		tickVal = s.tickRate
	}
	if s.hasPageSize {
		pageVal = s.pageSize
	}
	if s.hasBootID {
		bootVal = s.bootID
	}
	var sensorMeta map[string]any
	if s.sensors != nil {
		sensorMeta = s.sensors.Metadata()
	}
	out := map[string]any{
		"schema_version":         evidence.SchemaVersion,
		"collector":              s.collectorID,
		"sensors":                sensorMeta,
		"clock_ticks_per_second": tickVal,
		"page_size_bytes":        pageVal,
		"interval_ms":            s.intervalMS,
		"boot_id":                bootVal,
		"cpu_scope":              "bound_pid_all_threads_excludes_child_processes",
		"counter_timestamp":      "read_interval_midpoint",
		"boundary_samples":       "not_interpolated",
	}
	if s.collectorID == "macos-resource.v1" {
		out["boot_source"] = "sysctl:kern.bootsessionuuid"
		out["process_start_source"] = "psutil:macos:raw_kernel_starttime:microseconds"
		out["swap_scope"] = "host_swap_excludes_compression_not_model_attribution"
	} else {
		out["swap_scope"] = "host_including_swap_and_zram_not_model_attribution"
	}
	return out
}

func (s *liveSampler) windowsCollectorPayload() map[string]any {
	unavail := make(map[string]any, len(windowsUnavailableMetrics))
	for _, m := range windowsUnavailableMetrics {
		unavail[m] = map[string]any{
			"value":          nil,
			"missing_reason": "windows_resource_metric_not_collected",
		}
	}
	return map[string]any{
		"schema_version":       evidence.SchemaVersion,
		"collector":            "windows-resource.v1",
		"interval_ms":          s.intervalMS,
		"sources":              map[string]any{"system_mem_available": "psutil:virtual_memory:available", "service_rss": "psutil:Process.memory_info:rss"},
		"rss_scope":            "bound_pid_excludes_child_processes_and_gpu_memory",
		"process_start_source": "GetProcessTimes:creation_FILETIME_100ns_since_1601",
		"sensors": map[string]any{
			"sources":          []map[string]any{},
			"discovery_issues": []map[string]any{{"reason": "windows_resource_sensors_not_collected"}},
			"missing_metrics":  []string{"temperature", "frequency", "power", "energy"},
		},
		"unavailable_metrics": unavail,
		"limitations":         append([]string(nil), windowsResourceLimitations...),
	}
}

func (s *liveSampler) cleanupResources() {
	if s.gpuPoller != nil && s.gpuPollerOwned {
		s.gpuPoller.Close()
	}
	if s.sensors != nil {
		s.sensors.Close()
	}
}
