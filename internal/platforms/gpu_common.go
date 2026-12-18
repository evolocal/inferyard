package platforms

import (
	"context"
	"encoding/csv"
	"errors"
	"math"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/evidence"
)

const (
	nvidiaBaseQuery     = "index,name,driver_version,memory.total,memory.free,utilization.gpu,temperature.gpu,power.draw"
	nvidiaExtendedQuery = nvidiaBaseQuery + ",compute_cap"
	nvidiaCacheTTL      = 5 * time.Second
)

var (
	computeCapRE = regexp.MustCompile(`^\d+\.\d+$`)

	amdPCIArch = map[string]string{
		"0x73bf": "gfx1030",
		"0x73df": "gfx1031",
		"0x744c": "gfx1100",
		"0x7448": "gfx1100",
		"0x747e": "gfx1101",
		"0x7480": "gfx1102",
		"0x7550": "gfx1201",
		"0x7590": "gfx1200",
		"0x1586": "gfx1151",
	}

	gpuVendors = []struct {
		vendor  string
		needles []string
	}{
		{"apple", []string{"apple", "agx"}},
		{"amd", []string{"amd", "radeon", "0x1002"}},
		{"intel", []string{"intel", "0x8086"}},
		{"nvidia", []string{"nvidia", "geforce", "0x10de"}},
	}

	nvidiaCacheMu  sync.Mutex
	nvidiaCacheExe string
	nvidiaCacheAt  time.Time
	nvidiaCacheVal map[string]any
)

func unavailGPU(reason string) map[string]any {
	return map[string]any{
		"status":  "unavailable",
		"reason":  reason,
		"devices": []map[string]any{},
	}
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
	memTotalReason := "not_measured"
	memKind := "unmeasured"
	if unifiedMemory {
		memTotalReason = "shared_host_memory"
		memKind = "shared_host"
	}
	missing := map[string]any{
		"memory_total_bytes": memTotalReason,
		"memory_free_bytes":  "not_measured",
	}
	if vendor == nil {
		missing["vendor"] = "not_reported"
	}
	var coresVal any
	if cores != nil {
		coresVal = *cores
	} else {
		missing["cores"] = "not_reported"
	}
	var supVal any
	if supported != nil {
		supVal = *supported
	} else {
		missing["metal_supported"] = "not_reported"
	}
	return map[string]any{
		"vendor":             vendor,
		"name":               name,
		"cores":              coresVal,
		"metal_supported":    supVal,
		"memory_kind":        memKind,
		"memory_total_bytes": nil,
		"memory_free_bytes":  nil,
		"missing":            missing,
	}
}

// ParseNVIDIARows parses csv,noheader,nounits output from nvidia-smi matching device_gpu.py.
func ParseNVIDIARows(stdout string, expectComputeCap bool) ([]map[string]any, error) {
	expectedCols := 8
	if expectComputeCap {
		expectedCols = 9
	}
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
		vals := make([]string, len(row))
		for i, c := range row {
			vals[i] = strings.TrimSpace(c)
		}
		missing := map[string]any{}
		parseNum := func(cell, field string, required bool) (float64, bool, error) {
			f, pErr := strconv.ParseFloat(cell, 64)
			if pErr != nil || math.IsNaN(f) || math.IsInf(f, 0) ||
				(f < 0 && field != "temperature_c") ||
				(field == "utilization_percent" && f > 100) {
				if required {
					return 0, false, errors.New("invalid_nvidia_query")
				}
				if strings.Contains(cell, "N/A") || strings.Contains(cell, "Not Supported") {
					missing[field] = "not_reported"
				} else {
					missing[field] = "invalid_output"
				}
				return 0, false, nil
			}
			return f, true, nil
		}

		totalMiB, _, err := parseNum(vals[3], "memory_total_bytes", true)
		if err != nil {
			return nil, err
		}
		freeMiB, _, err := parseNum(vals[4], "memory_free_bytes", true)
		if err != nil {
			return nil, err
		}
		total := int64(totalMiB * float64(MIB))
		free := int64(freeMiB * float64(MIB))
		idx, err := strconv.Atoi(vals[0])
		if err != nil || idx < 0 || vals[1] == "" || total <= 0 || free > total {
			return nil, errors.New("invalid_nvidia_query")
		}

		var computeCap any
		if expectComputeCap && computeCapRE.MatchString(vals[8]) {
			computeCap = vals[8]
		} else if expectComputeCap {
			rawCap := vals[8]
			if rawCap == "" || strings.Contains(rawCap, "N/A") || strings.Contains(rawCap, "Not Supported") {
				missing["compute_capability"] = "not_reported"
			} else {
				missing["compute_capability"] = "invalid_output"
			}
		} else {
			missing["compute_capability"] = "not_reported"
		}

		utilVal, utilOK, _ := parseNum(vals[5], "utilization_percent", false)
		tempVal, tempOK, _ := parseNum(vals[6], "temperature_c", false)
		pwrVal, pwrOK, _ := parseNum(vals[7], "power_w", false)
		var utilAny, tempAny, pwrAny any
		if utilOK {
			utilAny = utilVal
		}
		if tempOK {
			tempAny = tempVal
		}
		if pwrOK {
			pwrAny = pwrVal
		}

		devices = append(devices, map[string]any{
			"index":               idx,
			"vendor":              "nvidia",
			"name":                vals[1],
			"driver_version":      vals[2],
			"compute_capability":  computeCap,
			"memory_kind":         "dedicated",
			"memory_total_bytes":  total,
			"memory_free_bytes":   free,
			"utilization_percent": utilAny,
			"temperature_c":       tempAny,
			"power_w":             pwrAny,
			"missing":             missing,
		})
	}
	if len(devices) == 0 {
		return nil, errors.New("no_nvidia_devices")
	}
	return devices, nil
}

// FindNVIDIASMI locates nvidia-smi on PATH or standard Windows install directories.
func FindNVIDIASMI() string {
	if found, err := exec.LookPath("nvidia-smi"); err == nil && found != "" {
		return found
	}
	if runtime.GOOS != "windows" {
		return ""
	}
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	progFiles := os.Getenv("ProgramFiles")
	if progFiles == "" {
		progFiles = `C:\Program Files`
	}
	candidates := []string{
		evidence.JoinRaw(evidence.JoinRaw(sysRoot, "System32"), "nvidia-smi.exe"),
		evidence.JoinRaw(evidence.JoinRaw(evidence.JoinRaw(progFiles, "NVIDIA Corporation"), "NVSMI"), "nvidia-smi.exe"),
	}
	for _, cand := range candidates {
		if info, err := os.Stat(cand); err == nil && info.Mode().IsRegular() {
			return cand
		}
	}
	return ""
}

func queryNVIDIASMI(ctx context.Context, executable string) map[string]any {
	queries := []struct {
		query     string
		expectCap bool
	}{
		{nvidiaExtendedQuery, true},
		{nvidiaBaseQuery, false},
	}
	for _, q := range queries {
		if ctx.Err() != nil {
			return unavailGPU("probe_timeout")
		}
		qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		cmd := exec.CommandContext(qCtx, executable, "--query-gpu="+q.query, "--format=csv,noheader,nounits")
		applyNoWindow(cmd)
		out, err := cmd.Output()
		timedOut := errors.Is(qCtx.Err(), context.DeadlineExceeded)
		cancel()
		if err == nil {
			devs, pErr := ParseNVIDIARows(string(out), q.expectCap)
			if pErr != nil {
				return unavailGPU("nvidia_driver_query_failed")
			}
			return map[string]any{
				"status":  "observed",
				"source":  "nvidia-smi",
				"devices": devs,
			}
		}
		if timedOut {
			return unavailGPU("probe_timeout")
		}
	}
	return unavailGPU("nvidia_driver_query_failed")
}

// NVIDIASnapshot queries nvidia-smi with a 5-second TTL cache.
func NVIDIASnapshot(ctx context.Context) map[string]any {
	return nvidiaSnapshot(ctx, false)
}

// NVIDIASnapshotFresh queries nvidia-smi bypassing the 5-second TTL cache and refreshes the cached entry.
func NVIDIASnapshotFresh(ctx context.Context) map[string]any {
	return nvidiaSnapshot(ctx, true)
}

func nvidiaSnapshot(ctx context.Context, bypassCache bool) map[string]any {
	executable := FindNVIDIASMI()
	now := time.Now()
	if !bypassCache {
		nvidiaCacheMu.Lock()
		if nvidiaCacheVal != nil && nvidiaCacheExe == executable && now.Sub(nvidiaCacheAt) < nvidiaCacheTTL {
			cached := cloneMap(nvidiaCacheVal)
			nvidiaCacheMu.Unlock()
			return cached
		}
		nvidiaCacheMu.Unlock()
	}

	var res map[string]any
	if executable == "" {
		res = unavailGPU("nvidia_smi_not_found")
	} else {
		res = queryNVIDIASMI(ctx, executable)
	}
	nvidiaCacheMu.Lock()
	nvidiaCacheExe = executable
	nvidiaCacheAt = time.Now()
	nvidiaCacheVal = cloneMap(res)
	nvidiaCacheMu.Unlock()
	return res
}

// DetectGPUs probes NVIDIA and platform AMD GPUs matching device_gpu.py:detect_gpus.
func DetectGPUs(ctx context.Context, system string) map[string]any {
	var (
		nv  map[string]any
		amd map[string]any
	)
	if system == "Linux" || system == "Windows" {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			// On Linux, allowPowerShell is ignored; on Windows, probe registry first without PowerShell.
			amd = amdSnapshotPlatform(ctx, system == "Linux")
		}()
		nv = NVIDIASnapshot(ctx)
		wg.Wait()
	} else {
		nv = NVIDIASnapshot(ctx)
		amd = unavailGPU("unsupported_platform")
	}
	nvDevs := asMapSlice(nv["devices"])
	nvOK := asString(nv["status"]) == "observed" && len(nvDevs) > 0

	if system == "Windows" && !nvOK && asString(amd["status"]) != "observed" {
		amd = amdSnapshotPlatform(ctx, true)
	}
	amdDevs := asMapSlice(amd["devices"])
	amdOK := asString(amd["status"]) == "observed" && len(amdDevs) > 0

	if nvOK && amdOK {
		combined := make([]map[string]any, 0, len(nvDevs)+len(amdDevs))
		combined = append(combined, nvDevs...)
		combined = append(combined, amdDevs...)
		return map[string]any{
			"status":  "observed",
			"source":  asString(nv["source"]) + "+" + asString(amd["source"]),
			"devices": combined,
		}
	}
	if nvOK || amdOK {
		winner, other, otherName := nv, amd, "amd"
		if !nvOK {
			winner, other, otherName = amd, nv, "nvidia"
		}
		out := cloneMap(winner)
		if r := asString(other["reason"]); r != "" {
			out["vendor_reasons"] = map[string]any{otherName: r}
		}
		return out
	}
	vendorReasons := map[string]any{}
	if r := asString(nv["reason"]); r != "" {
		vendorReasons["nvidia"] = r
	}
	if r := asString(amd["reason"]); r != "" {
		vendorReasons["amd"] = r
	}
	reason := asString(nv["reason"])
	if reason == "" {
		reason = "not_measured"
	}
	res := unavailGPU(reason)
	if len(vendorReasons) > 0 {
		res["vendor_reasons"] = vendorReasons
	}
	return res
}

func missingCPUFeatures(source, reason string) (map[string]any, string, map[string]string) {
	return map[string]any{"avx2": nil, "avx512": nil},
		source,
		map[string]string{"avx2": reason, "avx512": reason}
}

// CPUFeaturesSnapshot returns (features, source, missing) for the host OS.
func CPUFeaturesSnapshot(system string) (map[string]any, string, map[string]string) {
	if system == PlatformName() {
		return cpuFeaturesPlatform()
	}
	return missingCPUFeatures("not_measured", "unsupported_platform")
}
