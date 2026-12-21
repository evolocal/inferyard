package platforms

import (
	"cmp"
	"context"
	"encoding/csv"
	"errors"
	"maps"
	"math"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"inferyard/internal/evidence"
)

const (
	nvidiaBaseQuery                                                          = "index,name,driver_version,memory.total,memory.free,utilization.gpu,temperature.gpu,power.draw"
	nvidiaExtendedQuery                                                      = nvidiaBaseQuery + ",compute_cap"
	nvidiaCacheTTL, nvidiaTreeVRAMFallbackTimeout                            = 5 * time.Second, 1500 * time.Millisecond
	nvmlSuccess, nvmlErrorInsufficientSize                            uint32 = 0, 7
	nvmlValueNotAvailable                                                    = ^uint64(0)
	nvmlInitialProcCapacity, nvmlMaxProcCapacity, nvmlMaxGrowAttempts        = 64, 4096, 4
)

type (
	nvmlProcessInfoV1 struct {
		PID, _        uint32
		UsedGPUMemory uint64
	}
	nvmlProcessInfoV2 struct {
		PID, _                           uint32
		UsedGPUMemory                    uint64
		GPUInstanceID, ComputeInstanceID uint32
	}
	nvmlComputeProc struct {
		PID           int
		UsedGPUMemory uint64
	}
)

var (
	envConstantFields  = []string{"platform", "kernel", "architecture", "cpu_model", "logical_cpus", "memory_total_bytes", "os_release", "cpu_flags", "boot_id", "page_size_bytes", "gpu", "evidence_durability"}
	trackedHWFields    = []string{"cpu_model", "logical_cpus", "physical_cpus", "memory_total_bytes", "memory_available_bytes", "ac_online"}
	benignSecondaryGPU = stringSet("no_amd_devices", "nvidia_smi_not_found", "unsupported_platform")
	computeCapRE       = regexp.MustCompile(`^\d+\.\d+$`)
	amdPCIArch         = map[string]string{"0x73bf": "gfx1030", "0x73df": "gfx1031", "0x744c": "gfx1100", "0x7448": "gfx1100", "0x747e": "gfx1101", "0x7480": "gfx1102", "0x7550": "gfx1201", "0x7590": "gfx1200", "0x1586": "gfx1151"}
	gpuVendors         = []struct {
		vendor  string
		needles []string
	}{{"apple", []string{"apple", "agx"}}, {"amd", []string{"amd", "radeon", "0x1002"}}, {"intel", []string{"intel", "0x8086"}}, {"nvidia", []string{"nvidia", "geforce", "0x10de"}}}
	nvidiaCacheMu  sync.Mutex
	nvidiaCacheExe string
	nvidiaCacheAt  time.Time
	nvidiaCacheVal map[string]any
)

func CaptureEnvConstants(snapshot map[string]any) map[string]any {
	if snapshot == nil {
		return nil
	}
	out := make(map[string]any, len(envConstantFields))
	for _, k := range envConstantFields {
		if val, ok := snapshot[k]; ok {
			out[k] = cloneAny(val)
		}
	}
	return out
}
func constantValue(constants map[string]any, key string, read func() any) any {
	if constants != nil {
		return constants[key]
	}
	return read()
}
func baseEnvironmentSnapshot(constants map[string]any, platformValue string, osRelease, cpuModel, memoryTotal, memAvailable any, overrides map[string]any) map[string]any {
	res := map[string]any{"platform": platformValue, "architecture": constantValue(constants, "architecture", func() any { return ArchitectureName() }), "kernel": constantValue(constants, "kernel", func() any { return kernelRelease() }), "os_release": osRelease, "cpu_flags": nil, "scaling_driver": nil, "cpu_policies": map[string]any{"policies": []any{}, "status": "unavailable"}, "cpu_model": cpuModel, "memory_total_bytes": memoryTotal, "logical_cpus": constantValue(constants, "logical_cpus", func() any { return runtime.NumCPU() }), "mem_available_bytes": memAvailable, "ac_sources": map[string]any{}, "ac_online": nil, "profile": nil, "governor": nil, "epp": nil, "swap_pages": map[string]any{}, "page_size_bytes": nil, "gpu": map[string]any{"backend": "not_observed", "reason": "backend_requires_service_binding"}}
	maps.Copy(res, overrides)
	if constants != nil {
		for _, k := range envConstantFields {
			if val, ok := constants[k]; ok {
				res[k] = cloneAny(val)
			} else {
				delete(res, k)
			}
		}
	}
	return res
}
func SensorSample(collector string, phase, requestID any, metricName, source, unit, semantics string, rawValue, value, missingReason any, startedNS, finishedNS int64) map[string]any {
	return map[string]any{"collector": collector, "server_pid": nil, "process_start_ticks": nil, "phase": phase, "request_id": requestID, "metric_name": metricName, "source": source, "unit": unit, "semantics": semantics, "raw_value": rawValue, "value": value, "missing_reason": missingReason, "read_started_ns": startedNS, "read_finished_ns": finishedNS}
}
func windowsDiskFreeQueryPath(path string, isDir bool, statErr error, dirFn, volFn func(string) string) string {
	target := pick(statErr == nil && !isDir, dirFn(path), path)
	if vol := volFn(target); vol != "" && target == vol && len(target) >= 2 && (target[0] == '\\' || target[0] == '/') && (target[1] == '\\' || target[1] == '/') && !strings.HasSuffix(target, `\`) && !strings.HasSuffix(target, `/`) {
		target += `\`
	}
	return target
}
func diskFreeWithReason(path string) (any, string) {
	free, err := DiskFreeBytes(path)
	return pick[any](err == nil, free, nil), pick(err == nil, "", "disk_usage_unavailable")
}
func HardwareSnapshot(ctx context.Context, diskPath string) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if diskPath == "" {
		var err error
		if diskPath, err = os.Getwd(); err != nil {
			return nil, err
		}
	}
	system, env := PlatformName(), hostSnapshotPlatform(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sources, missing := cloneMap(asMap(env["sources"])), cloneMap(asMap(env["missing"]))
	sources, missing = pick(sources != nil, sources, map[string]any{}), pick(missing != nil, missing, map[string]any{})
	resolvedDisk := resolveOrRaw(diskPath)
	diskFree, diskErr := diskFreeWithReason(resolvedDisk)
	setIf(missing, diskErr != "", "disk_free_bytes", diskErr)
	cpuFeatures, featSource, featMissing := CPUFeaturesSnapshot(system)
	osVersion := env["os_version"]
	if osVersion == nil && system != "Darwin" {
		osVersion = nonEmptyAny(kernelRelease())
		if _, exists := sources["os_version"]; !exists {
			sources["os_version"] = "platform.release"
		}
	}
	gpu := asMap(env["apple_gpu"])
	if system != "Darwin" {
		gpu = DetectGPUs(ctx, system)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	gpu = pick(gpu != nil, gpu, unavailGPU("not_measured"))
	logicalCPUs := env["logical_cpus"]
	if logicalCPUs == nil {
		if n := runtime.NumCPU(); n > 0 {
			logicalCPUs, sources["logical_cpus"] = int64(n), "os.cpu_count"
		}
	}
	memAvailEst, _ := env["memory_available_is_estimate"].(bool)
	res := map[string]any{"observed_at": nowISO(), "platform": system, "os_version": osVersion, "architecture": ArchitectureName(), "cpu_model": env["cpu_model"], "cpu_features": cpuFeatures, "logical_cpus": logicalCPUs, "physical_cpus": env["physical_cpus"], "memory_total_bytes": env["memory_total_bytes"], "memory_available_bytes": env["mem_available_bytes"], "memory_available_is_estimate": memAvailEst, "page_file_total_bytes": pick[any](system == "Windows", env["page_file_total_bytes"], nil), "ac_online": env["ac_online"], "disk_free_bytes": diskFree, "disk_path": resolvedDisk, "gpu": gpu}
	if system == "Darwin" {
		res["apple_silicon"], res["xcode_clt_installed"] = env["apple_silicon"], env["xcode_clt_installed"]
	}
	tracked := append(make([]string, 0, len(trackedHWFields)+1), trackedHWFields...)
	if system == "Windows" {
		tracked = append(tracked, "page_file_total_bytes")
	} else {
		sources["page_file_total_bytes"], missing["page_file_total_bytes"] = "platform.system", "not_applicable_non_windows"
	}
	for _, f := range tracked {
		if _, exists := sources[f]; !exists {
			sources[f] = "not_measured"
		}
	}
	for _, f := range append(tracked, "os_version") {
		if res[f] == nil {
			if _, exists := missing[f]; !exists {
				missing[f] = "not_reported"
			}
		} else {
			delete(missing, f)
		}
	}
	sources["cpu_features"], sources["disk_free_bytes"], sources["gpu"] = featSource, "shutil.disk_usage", gpu["source"]
	for k, r := range featMissing {
		missing["cpu_features."+k] = r
	}
	setIf(missing, asString(gpu["status"]) == "unavailable", "gpu", firstNonBlankText(gpu["reason"], "not_reported"))
	for vendor, rawReason := range asMap(gpu["vendor_reasons"]) {
		setIf(missing, !(asString(gpu["status"]) == "unavailable" && vendor == "nvidia") && !benignSecondaryGPU[asString(rawReason)], "gpu."+vendor, asString(rawReason))
	}
	res["sources"], res["missing"] = sources, missing
	return res, nil
}
func unavailGPU(reason string) map[string]any {
	return map[string]any{"status": "unavailable", "reason": reason, "devices": []map[string]any{}}
}
func inferGPUVendor(texts ...string) any {
	combined := strings.ToLower(strings.Join(texts, " "))
	for _, entry := range gpuVendors {
		for _, needle := range entry.needles {
			if strings.Contains(combined, needle) {
				return entry.vendor
			}
		}
	}
	return nil
}
func appleDisplayDevice(vendor any, name string, cores *int64, supported *bool, unifiedMemory bool) map[string]any {
	missing := map[string]any{"memory_total_bytes": pick(unifiedMemory, "shared_host_memory", "not_measured"), "memory_free_bytes": "not_measured"}
	markNotReported(missing, map[string]any{"vendor": vendor, "cores": ptrVal(cores), "metal_supported": ptrVal(supported)})
	return map[string]any{"vendor": vendor, "name": name, "cores": ptrVal(cores), "metal_supported": ptrVal(supported), "memory_kind": pick(unifiedMemory, "shared_host", "unmeasured"), "memory_total_bytes": nil, "memory_free_bytes": nil, "missing": missing}
}
func ParseNVIDIARows(stdout string, expectComputeCap bool) ([]map[string]any, error) {
	expectedCols := pick(expectComputeCap, 9, 8)
	r := csv.NewReader(strings.NewReader(stdout))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		return nil, errors.New("invalid_nvidia_query")
	}
	devices := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if len(row) != expectedCols {
			return nil, errors.New("invalid_nvidia_query")
		}
		for i := range row {
			row[i] = strings.TrimSpace(row[i])
		}
		missing := map[string]any{}
		parseOpt := func(cell, field string) any {
			if f, err := strconv.ParseFloat(cell, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && (f >= 0 || field == "temperature_c") && (field != "utilization_percent" || f <= 100) {
				return f
			}
			missing[field] = pick(strings.Contains(cell, "N/A") || strings.Contains(cell, "Not Supported"), "not_reported", "invalid_output")
			return nil
		}
		totalMiB, e1 := strconv.ParseFloat(row[3], 64)
		freeMiB, e2 := strconv.ParseFloat(row[4], 64)
		idx, e3 := strconv.Atoi(row[0])
		if cmp.Or(e1, e2, e3) != nil || idx < 0 || row[1] == "" || math.IsNaN(totalMiB) || math.IsInf(totalMiB, 0) || totalMiB <= 0 || math.IsNaN(freeMiB) || math.IsInf(freeMiB, 0) || freeMiB < 0 {
			return nil, errors.New("invalid_nvidia_query")
		}
		total, free := int64(totalMiB*float64(MIB)), int64(freeMiB*float64(MIB))
		if total <= 0 || free > total {
			return nil, errors.New("invalid_nvidia_query")
		}
		var computeCap any
		if expectComputeCap && computeCapRE.MatchString(row[8]) {
			computeCap = row[8]
		} else {
			missing["compute_capability"] = pick(!expectComputeCap || row[8] == "" || strings.Contains(row[8], "N/A") || strings.Contains(row[8], "Not Supported"), "not_reported", "invalid_output")
		}
		devices = append(devices, map[string]any{"index": idx, "vendor": "nvidia", "name": row[1], "driver_version": row[2], "compute_capability": computeCap, "memory_kind": "dedicated", "memory_total_bytes": total, "memory_free_bytes": free, "utilization_percent": parseOpt(row[5], "utilization_percent"), "temperature_c": parseOpt(row[6], "temperature_c"), "power_w": parseOpt(row[7], "power_w"), "missing": missing})
	}
	return devices, pick(len(devices) > 0, error(nil), errors.New("no_nvidia_devices"))
}
func nvidiaWindowsPaths(leaf string) []string {
	sysRoot, progFiles := firstNonBlankText(os.Getenv("SystemRoot"), `C:\Windows`), firstNonBlankText(os.Getenv("ProgramFiles"), `C:\Program Files`)
	return []string{evidence.JoinRaw(evidence.JoinRaw(sysRoot, "System32"), leaf), evidence.JoinRaw(evidence.JoinRaw(evidence.JoinRaw(progFiles, "NVIDIA Corporation"), "NVSMI"), leaf)}
}
func FindNVIDIASMI() string {
	if found, err := exec.LookPath("nvidia-smi"); err == nil && found != "" {
		return found
	}
	if runtime.GOOS == "windows" {
		for _, cand := range nvidiaWindowsPaths("nvidia-smi.exe") {
			if _, ok := isRegFile(cand); ok {
				return cand
			}
		}
	}
	return ""
}
func queryNVIDIASMI(ctx context.Context, executable string) map[string]any {
	for i, q := range []string{nvidiaExtendedQuery, nvidiaBaseQuery} {
		if ctx.Err() != nil {
			return unavailGPU("probe_timeout")
		}
		qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		cmd := exec.CommandContext(qCtx, executable, "--query-gpu="+q, "--format=csv,noheader,nounits")
		applyNoWindow(cmd)
		out, err := cmd.Output()
		timedOut := errors.Is(qCtx.Err(), context.DeadlineExceeded)
		cancel()
		if err == nil {
			if devs, pErr := ParseNVIDIARows(string(out), i == 0); pErr == nil {
				return map[string]any{"status": "observed", "source": "nvidia-smi", "devices": devs}
			}
			return unavailGPU("nvidia_driver_query_failed")
		}
		if timedOut {
			return unavailGPU("probe_timeout")
		}
	}
	return unavailGPU("nvidia_driver_query_failed")
}
func NVIDIASnapshot(ctx context.Context) map[string]any      { return nvidiaSnapshot(ctx, false) }
func NVIDIASnapshotFresh(ctx context.Context) map[string]any { return nvidiaSnapshot(ctx, true) }
func nvidiaSnapshot(ctx context.Context, bypassCache bool) map[string]any {
	executable := FindNVIDIASMI()
	if !bypassCache {
		if cached := withMu(&nvidiaCacheMu, func() map[string]any {
			if nvidiaCacheVal != nil && nvidiaCacheExe == executable && time.Since(nvidiaCacheAt) < nvidiaCacheTTL {
				return cloneMap(nvidiaCacheVal)
			}
			return nil
		}); cached != nil {
			return cached
		}
	}
	res := unavailGPU("nvidia_smi_not_found")
	if executable != "" {
		res = queryNVIDIASMI(ctx, executable)
	}
	withMu(&nvidiaCacheMu, func() bool {
		nvidiaCacheExe, nvidiaCacheAt, nvidiaCacheVal = executable, time.Now(), cloneMap(res)
		return true
	})
	return res
}
func DetectGPUs(ctx context.Context, system string) map[string]any {
	var nv, amd map[string]any
	if system == "Linux" || system == "Windows" {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); amd = amdSnapshotPlatform(ctx, false) }()
		nv = NVIDIASnapshot(ctx)
		wg.Wait()
	} else {
		nv, amd = NVIDIASnapshot(ctx), unavailGPU("unsupported_platform")
	}
	nvDevs, amdDevs := asMapSlice(nv["devices"]), asMapSlice(amd["devices"])
	nvOK, amdOK := asString(nv["status"]) == "observed" && len(nvDevs) > 0, asString(amd["status"]) == "observed" && len(amdDevs) > 0
	if nvOK && amdOK {
		return map[string]any{"status": "observed", "source": asString(nv["source"]) + "+" + asString(amd["source"]), "devices": append(append(make([]map[string]any, 0, len(nvDevs)+len(amdDevs)), nvDevs...), amdDevs...)}
	}
	if nvOK || amdOK {
		winner, other, otherName := pick(nvOK, nv, amd), pick(nvOK, amd, nv), pick(nvOK, "amd", "nvidia")
		out := cloneMap(winner)
		setIf(out, asString(other["reason"]) != "", "vendor_reasons", map[string]any{otherName: other["reason"]})
		return out
	}
	vr, res := map[string]any{}, unavailGPU(firstNonBlankText(nv["reason"], "not_measured"))
	for k, m := range map[string]map[string]any{"nvidia": nv, "amd": amd} {
		setIf(vr, asString(m["reason"]) != "", k, m["reason"])
	}
	setIf(res, len(vr) > 0, "vendor_reasons", vr)
	return res
}
func missingCPUFeatures(source, reason string) (map[string]any, string, map[string]string) {
	return map[string]any{"avx2": nil, "avx512": nil}, source, map[string]string{"avx2": reason, "avx512": reason}
}
func CPUFeaturesSnapshot(system string) (map[string]any, string, map[string]string) {
	if system == PlatformName() {
		return cpuFeaturesPlatform()
	}
	return missingCPUFeatures("not_measured", "unsupported_platform")
}
func nvmlInitDevices(initFn func() uint32, countFn func(*uint32) uint32, handleFn func(uint32, *uintptr) uint32) []uintptr {
	var count uint32
	if initFn() != nvmlSuccess || countFn(&count) != nvmlSuccess || count == 0 || count > 256 {
		return nil
	}
	devices := make([]uintptr, count)
	for i := range count {
		if handleFn(i, &devices[i]) != nvmlSuccess || devices[i] == 0 {
			return nil
		}
	}
	return devices
}
func decodeNVMLProcessInfoV1(entries []nvmlProcessInfoV1) []nvmlComputeProc {
	out := make([]nvmlComputeProc, 0, len(entries))
	for _, e := range entries {
		out = appendIf(out, e.PID != 0, nvmlComputeProc{int(e.PID), e.UsedGPUMemory})
	}
	return out
}
func decodeNVMLProcessInfoV2(entries []nvmlProcessInfoV2) []nvmlComputeProc {
	out := make([]nvmlComputeProc, 0, len(entries))
	for _, e := range entries {
		out = appendIf(out, e.PID != 0, nvmlComputeProc{int(e.PID), e.UsedGPUMemory})
	}
	return out
}
func queryNVMLDevice[T any](dev uintptr, call func(uintptr, *uint32, unsafe.Pointer) uint32, decode func([]T) []nvmlComputeProc) ([]nvmlComputeProc, bool) {
	for attempt, capacity := 0, uint32(nvmlInitialProcCapacity); attempt < nvmlMaxGrowAttempts && capacity <= nvmlMaxProcCapacity; attempt++ {
		count, buf := capacity, make([]T, capacity)
		if ret := call(dev, &count, unsafe.Pointer(&buf[0])); ret == nvmlSuccess {
			return decode(buf[:min(count, capacity)]), true
		} else if ret != nvmlErrorInsufficientSize {
			return nil, false
		}
		capacity = max(count, capacity*2)
	}
	return nil, false
}
func queryNVMLDevices(devices []uintptr, isV2 bool, call func(dev uintptr, count *uint32, buf unsafe.Pointer) uint32) ([]nvmlComputeProc, bool) {
	var all []nvmlComputeProc
	for _, dev := range devices {
		var (
			procs []nvmlComputeProc
			ok    bool
		)
		if isV2 {
			procs, ok = queryNVMLDevice(dev, call, decodeNVMLProcessInfoV2)
		} else {
			procs, ok = queryNVMLDevice(dev, call, decodeNVMLProcessInfoV1)
		}
		if !ok {
			return nil, false
		}
		all = append(all, procs...)
	}
	return all, true
}
func sumNVMLProcessMemory(procs []nvmlComputeProc, pids map[int]struct{}) (*int64, string) {
	var total uint64
	for _, proc := range procs {
		if _, ok := pids[proc.PID]; !ok {
			continue
		}
		if proc.UsedGPUMemory == nvmlValueNotAvailable {
			return nil, "per_process_memory_unavailable"
		}
		if proc.UsedGPUMemory > math.MaxInt64 || total > uint64(math.MaxInt64)-proc.UsedGPUMemory {
			return nil, "invalid_memory_value"
		}
		total += proc.UsedGPUMemory
	}
	return ptrOf(int64(total)), ""
}
func NVMLAvailable() bool     { return nvmlAvailablePlatform() }
func HasNvidiaGPUQuery() bool { return NVMLAvailable() || FindNVIDIASMI() != "" }
func QueryNVMLComputeProcessMemory(pids map[int]struct{}) (*int64, string, bool) {
	procs, ok := queryNVMLComputeProcessesPlatform()
	if !ok {
		return nil, "", false
	}
	val, reason := sumNVMLProcessMemory(procs, pids)
	return val, reason, true
}
func queryNVIDIAComputeAppsText(ctx context.Context, timeout time.Duration) (string, bool) {
	smi := FindNVIDIASMI()
	if smi == "" {
		return "", false
	}
	qCtx, cancel := context.WithTimeout(ctxOrBg(ctx), timeout)
	defer cancel()
	stdout, code, err := defaultNvidiaGPURun(qCtx, smi, nvidiaGPUQueryArgs)
	return stdout, err == nil && code == 0
}
func QueryNvidiaProcessTreeVRAMBytes(ctx context.Context, pids []int) int64 {
	pidSet := make(map[int]struct{}, len(pids))
	for _, p := range pids {
		if p > 0 {
			pidSet[p] = struct{}{}
		}
	}
	if len(pidSet) == 0 {
		return 0
	}
	if val, reason, used := QueryNVMLComputeProcessMemory(pidSet); used {
		return pick(reason == "" && val != nil && *val > 0, asInt64Default(ptrVal(val), 0), int64(0))
	}
	if stdout, ok := queryNVIDIAComputeAppsText(ctx, nvidiaTreeVRAMFallbackTimeout); ok {
		if val, reason := ParseNVIDIAComputeApps(stdout, pidSet); reason == "" && val != nil && *val > 0 {
			return *val
		}
	}
	return 0
}
