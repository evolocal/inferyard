package platforms

import (
	"runtime"
	"time"

	"inferyard/internal/evidence"
)

var monoOrigin = time.Now()

func defaultMonotonicNS() int64 {
	d := time.Since(monoOrigin).Nanoseconds()
	if d < 0 {
		return 0
	}
	return d
}

// HostAvailableMemoryBytes samples current reclaimable/available host RAM in bytes.
func HostAvailableMemoryBytes() (int64, bool) {
	avail, reason := readNativeMemAvailable()
	return avail, reason == "" && avail >= 0
}

// ResourceCollectorID returns the native resource collector ID matching resources.py:resource_collector_id.
func ResourceCollectorID(procRoot string) string {
	if isNativeMacOS(procRoot) {
		return "macos-resource.v1"
	}
	if isNativeWindows(procRoot) {
		return "windows-resource.v1"
	}
	return "linux-resource.v2"
}

// MemoryCollectorID returns the *-memory.v1 collector ID matching registry.py.
func MemoryCollectorID(procRoot string) string {
	if isNativeMacOS(procRoot) {
		return "macos-memory.v1"
	}
	if isNativeWindows(procRoot) {
		return "windows-memory.v1"
	}
	return "linux-memory.v1"
}

// MemorySample constructs an 11-field memory sample row matching telemetry.py:memory_sample.
func MemorySample(
	phase, requestID, metricName string,
	value *int64,
	source string,
	startedNS, finishedNS int64,
	pid *int,
	ticks *int64,
	missingReason string,
) map[string]any {
	var valAny, pidAny, ticksAny any
	if value != nil {
		valAny = *value
	}
	if pid != nil {
		pidAny = *pid
	}
	if ticks != nil {
		ticksAny = *ticks
	}
	return map[string]any{
		"phase":               phase,
		"request_id":          strOrNilSampler(requestID),
		"metric_name":         metricName,
		"value":               valAny,
		"unit":                "bytes",
		"source":              source,
		"read_started_ns":     startedNS,
		"read_finished_ns":    finishedNS,
		"server_pid":          pidAny,
		"process_start_ticks": ticksAny,
		"missing_reason":      strOrNilSampler(missingReason),
	}
}

// BoundWorkers loads and validates worker (pid, start_ticks) bindings from config.endpoint.binding_path.
func BoundWorkers(config map[string]any) ([]BoundWorker, error) {
	endpoint := asMap(config["endpoint"])
	if endpoint == nil {
		return nil, nil
	}
	bindingPath := asString(endpoint["binding_path"])
	bindingSHA := asString(endpoint["binding_sha256"])
	if bindingPath == "" && bindingSHA == "" {
		return nil, nil
	}
	if bindingPath == "" || bindingSHA == "" {
		return nil, preflightErr("local_engine_binding_invalid")
	}
	gotSHA, _, err := evidence.SHA256File(bindingPath)
	if err != nil {
		return nil, preflightErr("local_engine_json_unreadable")
	}
	if gotSHA != bindingSHA {
		return nil, preflightErr("local_engine_binding_invalid")
	}
	binding, err := evidence.ReadJSONObject(bindingPath)
	if err != nil {
		return nil, preflightErr("local_engine_json_unreadable")
	}
	service := asMap(binding["service"])
	rawWorkers, ok := service["workers"].([]any)
	if !ok {
		return nil, preflightErr("local_engine_binding_invalid")
	}
	seen := map[int]bool{}
	if rootPID, okRoot := strictInt(endpoint["server_pid"]); okRoot {
		seen[int(rootPID)] = true
	}
	workers := make([]BoundWorker, 0, len(rawWorkers))
	for _, rawItem := range rawWorkers {
		item, okItem := rawItem.(map[string]any)
		if !okItem {
			return nil, preflightErr("local_engine_binding_invalid")
		}
		wpid, okPID := strictInt(item["pid"])
		wticks, okTicks := strictInt(item["start_ticks"])
		if !okPID || wpid <= 0 || !okTicks || wticks <= 0 {
			return nil, preflightErr("local_engine_binding_invalid")
		}
		if !seen[int(wpid)] {
			seen[int(wpid)] = true
			workers = append(workers, BoundWorker{PID: int(wpid), StartTicks: wticks})
		}
	}
	return workers, nil
}

// ReadRSS sums RSS bytes across root pid and bound workers, verifying start_ticks before & after.
func ReadRSS(pid int, startTicks int64, procRoot string, workers []BoundWorker) (*int64, string) {
	targets := make([]BoundWorker, 0, 1+len(workers))
	targets = append(targets, BoundWorker{PID: pid, StartTicks: startTicks})
	targets = append(targets, workers...)
	native := isNativeProcRoot(procRoot) && (runtime.GOOS == "darwin" || runtime.GOOS == "windows")
	var total int64
	for _, t := range targets {
		var part int64
		var reason string
		if native {
			part, reason, _, _ = readNativeSingleRSS(t.PID, t.StartTicks)
		} else {
			part, reason = readProcSingleRSSFrom(effectiveProcRoot(procRoot), t.PID, t.StartTicks)
		}
		if reason != "" {
			return nil, reason
		}
		total += part
	}
	return &total, ""
}

// SampleMemory collects system_mem_available and service_rss rows matching telemetry.py:sample_memory.
func SampleMemory(
	pid int,
	startTicks int64,
	phase, requestID, procRoot string,
	workers []BoundWorker,
	clock func() int64,
) []map[string]any {
	if clock == nil {
		clock = defaultMonotonicNS
	}
	memSrc := "/proc/meminfo:MemAvailable"
	rssSrc := "/proc/<pid>/status:VmRSS"
	if isNativeWindows(procRoot) {
		memSrc = "GlobalMemoryStatusEx:ullAvailPhys"
		rssSrc = "GetProcessMemoryInfo:WorkingSetSize"
	} else if isNativeMacOS(procRoot) {
		memSrc = "psutil:virtual_memory:available"
		rssSrc = "psutil:Process.memory_info:rss"
	}

	out := make([]map[string]any, 0, 2)
	started := clock()
	var availVal *int64
	var availReason string
	if isNativeProcRoot(procRoot) {
		v, r := readNativeMemAvailable()
		if r == "" {
			availVal = &v
		} else {
			availReason = r
		}
	} else if v, err := readProcMemAvailableFrom(effectiveProcRoot(procRoot)); err == nil {
		availVal = &v
	} else {
		availReason = "sensor_unavailable"
	}
	out = append(out, MemorySample(
		phase, requestID, "system_mem_available", availVal, memSrc, started, clock(), nil, nil, availReason,
	))

	started = clock()
	rssVal, rssReason := ReadRSS(pid, startTicks, procRoot, workers)
	pCopy, tCopy := pid, startTicks
	out = append(out, MemorySample(
		phase, requestID, "service_rss", rssVal, rssSrc, started, clock(), &pCopy, &tCopy, rssReason,
	))
	return out
}

func advanceScheduleNS(dueNS, intervalNS, nowNS int64) int64 {
	if intervalNS <= 0 {
		return nowNS
	}
	dueNS += intervalNS
	if dueNS < nowNS {
		dueNS += ((nowNS-dueNS)/intervalNS + 1) * intervalNS
	}
	return dueNS
}
