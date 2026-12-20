//go:build windows

package platforms

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"inferyard/internal/evidence"
)

const (
	windowsAVXFeatureMinBuild    uint32 = 19041
	windowsPFAVX2Instructions    uint32 = 40
	windowsPFAVX512FInstructions uint32 = 41
	windowsStillActive           uint32 = 259
	windowsRelationProcessorCore uint32 = 0
	windowsACLineOffline         byte   = 0
	windowsACLineOnline          byte   = 1
	winDisplayClassKey                  = `SYSTEM\CurrentControlSet\Control\Class\{4d36e968-e325-11ce-bfc1-08002be10318}`
)

var (
	modKernel32                   = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx      = modKernel32.NewProc("GlobalMemoryStatusEx")
	procGetSystemPowerStatus      = modKernel32.NewProc("GetSystemPowerStatus")
	procIsProcessorFeaturePresent = modKernel32.NewProc("IsProcessorFeaturePresent")
	procGetLogicalProcessorInfoEx = modKernel32.NewProc("GetLogicalProcessorInformationEx")
	winPCIDevRE                   = regexp.MustCompile(`DEV_([0-9A-F]{4})`)
)

type (
	winMemoryStatusEx struct {
		Length, MemoryLoad                                                                  uint32
		TotalPhys, AvailPhys, TotalPageFile, AvailPageFile, TotalVirtual, AvailVirtual, Ext uint64
	}
	winSystemPowerStatus struct {
		ACLineStatus, BatteryFlag, BatteryLifePercent, SystemStatusFlag byte
		BatteryLifeTime, BatteryFullLifeTime                            uint32
	}
)

// ArchitectureName returns the Windows architecture string.
func ArchitectureName() string {
	switch runtime.GOARCH {
	case "amd64":
		return "AMD64"
	case "arm64":
		return "ARM64"
	case "386":
		return "x86"
	default:
		return runtime.GOARCH
	}
}

func windowsVersionNumbers() (uint32, uint32, uint32) {
	if v := windows.RtlGetVersion(); v != nil {
		return v.MajorVersion, v.MinorVersion, v.BuildNumber
	}
	return 0, 0, 0
}

func kernelRelease() string {
	major, _, build := windowsVersionNumbers()
	if major == 10 && build >= 22000 {
		return "11"
	}
	if major > 0 {
		return fmt.Sprintf("%d", major)
	}
	return ""
}

// BootID is not available as a kernel boot UUID on Windows.
func BootID() (string, error) { return "", errors.ErrUnsupported }

// DiskFreeBytes returns available bytes to the caller via GetDiskFreeSpaceEx.
func DiskFreeBytes(path string) (int64, error) {
	info, statErr := os.Stat(path)
	ptr, err := windows.UTF16PtrFromString(windowsDiskFreeQueryPath(path, statErr == nil && info.IsDir(), statErr, filepath.Dir, filepath.VolumeName))
	if err != nil {
		return 0, err
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &free, &total, &totalFree); err != nil {
		return 0, err
	}
	if free > math.MaxInt64 {
		return 0, errors.New("disk_free_overflow")
	}
	return int64(free), nil
}

// StartTicks returns the exact process creation FILETIME (100ns ticks since 1601).
func StartTicks(pid int) (int64, error) {
	h, err := winOpenLimited(pid)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	var exitCode uint32
	if err := windows.GetExitCodeProcess(h, &exitCode); err != nil {
		return 0, err
	}
	if exitCode != windowsStillActive {
		return 0, os.ErrNotExist
	}
	var ctime, etime, ktime, utime windows.Filetime
	if err := windows.GetProcessTimes(h, &ctime, &etime, &ktime, &utime); err != nil {
		return 0, err
	}
	if ticks := (uint64(ctime.HighDateTime) << 32) | uint64(ctime.LowDateTime); ticks <= math.MaxInt64 {
		return int64(ticks), nil
	}
	return 0, errors.New("invalid_filetime")
}

// ProcessExecutable returns the full executable image path for pid.
func ProcessExecutable(pid int) (string, error) {
	h, err := winOpenLimited(pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 4096)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:size]), nil
}

func readWindowsCPUModel() (string, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	val, _, err := k.GetStringValue("ProcessorNameString")
	return strings.TrimSpace(val), err
}

func physicalCPUsWindows() (int64, bool) {
	var length uint32
	if r, _, err := procGetLogicalProcessorInfoEx.Call(uintptr(windowsRelationProcessorCore), 0, uintptr(unsafe.Pointer(&length))); r != 0 || length == 0 || !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		return 0, false
	}
	buf := make([]byte, length)
	if r, _, _ := procGetLogicalProcessorInfoEx.Call(uintptr(windowsRelationProcessorCore), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&length))); r == 0 || length < 8 {
		return 0, false
	}
	var cores int64
	for off := uint32(0); off+8 <= length; {
		sz := *(*uint32)(unsafe.Pointer(&buf[off+4]))
		if sz < 8 || off+sz > length {
			break
		}
		cores, off = cores+1, off+sz
	}
	return cores, cores > 0
}

func readWindowsMemory() (totalPhys, availPhys, pageFileTotal int64, ok bool) {
	ms := winMemoryStatusEx{Length: uint32(unsafe.Sizeof(winMemoryStatusEx{}))}
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))); r == 0 || ms.TotalPhys > math.MaxInt64 || ms.AvailPhys > math.MaxInt64 {
		return 0, 0, 0, false
	}
	var pf uint64
	if ms.TotalPageFile >= ms.TotalPhys {
		pf = ms.TotalPageFile - ms.TotalPhys
	}
	if pf > math.MaxInt64 {
		return int64(ms.TotalPhys), int64(ms.AvailPhys), -1, true
	}
	return int64(ms.TotalPhys), int64(ms.AvailPhys), int64(pf), true
}

func readWindowsACOnline() (*bool, bool) {
	var st winSystemPowerStatus
	if r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&st))); r == 0 {
		return nil, false
	}
	if st.ACLineStatus == windowsACLineOnline || st.ACLineStatus == windowsACLineOffline {
		return boolPtr(st.ACLineStatus == windowsACLineOnline), true
	}
	return nil, true
}

func hostSnapshotPlatform(_ context.Context) map[string]any {
	values, missing := map[string]any{"logical_cpus": int64(runtime.NumCPU())}, map[string]any{}
	if phys, ok := physicalCPUsWindows(); ok {
		values["physical_cpus"] = phys
	} else {
		values["physical_cpus"], missing["physical_cpus"] = nil, "not_reported"
	}
	if cpuModel, err := readWindowsCPUModel(); err == nil {
		values["cpu_model"] = cpuModel
	} else {
		missing["cpu_model"] = "registry_unavailable"
	}
	if total, avail, pf, ok := readWindowsMemory(); ok {
		values["memory_total_bytes"], values["mem_available_bytes"] = total, avail
		if pf >= 0 {
			values["page_file_total_bytes"] = pf
		} else {
			values["page_file_total_bytes"], missing["page_file_total_bytes"] = nil, "invalid_output"
		}
	} else {
		missing["memory_total_bytes"], missing["memory_available_bytes"], values["page_file_total_bytes"], missing["page_file_total_bytes"] = "query_failed", "query_failed", nil, "query_failed"
	}
	if acPtr, ok := readWindowsACOnline(); ok {
		values["ac_online"] = ptrVal(acPtr)
	} else {
		missing["ac_online"] = "query_failed"
	}
	values["sources"] = map[string]any{
		"cpu_model": "Windows_registry:ProcessorNameString", "logical_cpus": "os.cpu_count", "physical_cpus": "psutil.cpu_count",
		"memory_total_bytes": "psutil.virtual_memory", "memory_available_bytes": "psutil.virtual_memory",
		"page_file_total_bytes": "psutil.swap_memory", "ac_online": "psutil.sensors_battery",
	}
	values["missing"] = missing
	return values
}

func cpuFeaturesPlatform() (map[string]any, string, map[string]string) {
	const src = "kernel32:IsProcessorFeaturePresent"
	if _, _, build := windowsVersionNumbers(); build == 0 {
		return missingCPUFeatures(src, "windows_build_unavailable")
	} else if build < windowsAVXFeatureMinBuild {
		return missingCPUFeatures(src, "unsupported_windows_build")
	}
	avx2, _, _ := procIsProcessorFeaturePresent.Call(uintptr(windowsPFAVX2Instructions))
	avx512, _, _ := procIsProcessorFeaturePresent.Call(uintptr(windowsPFAVX512FInstructions))
	return map[string]any{"avx2": avx2 != 0, "avx512": avx512 != 0}, src, map[string]string{}
}

// EnvironmentSnapshot returns the Windows runtime environment snapshot.
func EnvironmentSnapshot(ctx context.Context, constants map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var total, avail, acVal any
	if t, a, _, ok := readWindowsMemory(); ok {
		total, avail = t, a
	}
	if acPtr, ok := readWindowsACOnline(); ok && acPtr != nil {
		acVal = *acPtr
	}
	osRel := constantValue(constants, "os_release", func() any {
		maj, minV, bld := windowsVersionNumbers()
		ver := ""
		if maj > 0 {
			ver = fmt.Sprintf("%d.%d.%d", maj, minV, bld)
		}
		return map[string]any{"ID": "Windows", "VERSION_ID": ver}
	})
	cpuModel := constantValue(constants, "cpu_model", func() any {
		if s, err := readWindowsCPUModel(); err == nil && s != "" {
			return s
		}
		return nil
	})
	return baseEnvironmentSnapshot(constants, "Windows", osRel, cpuModel, total, avail, map[string]any{
		"memory_source": "GlobalMemoryStatusEx:ullAvailPhys", "ac_online": acVal,
		"evidence_durability": constantValue(constants, "evidence_durability", func() any { return durabilityMeta() }),
		"limitations":         []string{"windows_thermal_power_policy_and_swap_counters_unavailable"},
	}), nil
}

func queryWinRegStr(k registry.Key, name string) string {
	if s, _, err := k.GetStringValue(name); err == nil {
		return strings.TrimSpace(s)
	}
	if multi, _, err := k.GetStringsValue(name); err == nil {
		return strings.TrimSpace(strings.Join(multi, " "))
	}
	return ""
}

// AMDWindowsSnapshot probes Windows Registry display class adapters for AMD GPUs.
func AMDWindowsSnapshot(_ context.Context, _ bool) map[string]any {
	root, err := registry.OpenKey(registry.LOCAL_MACHINE, winDisplayClassKey, registry.READ)
	if err != nil {
		return unavailGPU("no_amd_devices")
	}
	defer root.Close()
	names, err := root.ReadSubKeyNames(256)
	if err != nil && len(names) == 0 {
		return unavailGPU("no_amd_devices")
	}
	devices, idx := []map[string]any{}, 0
	for _, subName := range names {
		if len(subName) != 4 || !isAllASCIIDigits(subName) {
			continue
		}
		sub, err := registry.OpenKey(root, subName, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		name, pnp, drv := queryWinRegStr(sub, "DriverDesc"), firstNonBlankText(queryWinRegStr(sub, "MatchingDeviceId"), queryWinRegStr(sub, "ComponentId")), queryWinRegStr(sub, "DriverVersion")
		_ = sub.Close()
		if name == "" && pnp == "" {
			continue
		}
		curIdx := idx
		idx++
		pnpUp, low := strings.ToUpper(pnp), strings.ToLower(name)
		if !strings.Contains(pnpUp, "VEN_1002") && !strings.Contains(low, "amd") && !strings.Contains(low, "radeon") {
			continue
		}
		var driverAny, pciAny, archAny any
		if drv != "" {
			driverAny = drv
		}
		if m := winPCIDevRE.FindStringSubmatch(pnpUp); len(m) == 2 {
			pciID := "0x" + strings.ToLower(m[1])
			pciAny = pciID
			if arch, ok := amdPCIArch[pciID]; ok {
				archAny = arch
			}
		}
		missing := map[string]any{"memory_total_bytes": "windows_wmi_32bit_cap", "memory_free_bytes": "not_measured"}
		for k, v := range map[string]any{"driver_version": driverAny, "pci_device_id": pciAny, "arch_family": archAny} {
			if v == nil {
				missing[k] = "not_reported"
			}
		}
		devices = append(devices, map[string]any{
			"index": curIdx, "vendor": "amd", "name": firstNonBlankText(name, "AMD Radeon GPU"),
			"driver_version": driverAny, "pci_device_id": pciAny, "arch_family": archAny,
			"memory_kind": "unmeasured", "memory_total_bytes": nil, "memory_free_bytes": nil, "missing": missing,
		})
	}
	if len(devices) == 0 {
		return unavailGPU("no_amd_devices")
	}
	return map[string]any{"status": "observed", "source": "winreg_display_class", "devices": devices}
}

func amdSnapshotPlatform(ctx context.Context, allowPS bool) map[string]any {
	return AMDWindowsSnapshot(ctx, allowPS)
}

// --- Windows NVML loader ---

type windowsNVMLClient struct {
	mu      sync.Mutex
	isV2    bool
	devices []uintptr
	getProc *windows.LazyProc
}

var loadWindowsNVML = sync.OnceValue(func() *windowsNVMLClient {
	sysRoot, progFiles := firstNonBlankText(os.Getenv("SystemRoot"), `C:\Windows`), firstNonBlankText(os.Getenv("ProgramFiles"), `C:\Program Files`)
	var dll *windows.LazyDLL
	for _, cand := range []string{"nvml.dll", evidence.JoinRaw(evidence.JoinRaw(sysRoot, "System32"), "nvml.dll"), evidence.JoinRaw(evidence.JoinRaw(evidence.JoinRaw(progFiles, "NVIDIA Corporation"), "NVSMI"), "nvml.dll")} {
		if d := windows.NewLazyDLL(cand); d.Load() == nil {
			dll = d
			break
		}
	}
	if dll == nil {
		return nil
	}
	findProc := func(names ...string) (*windows.LazyProc, string) {
		for _, n := range names {
			if p := dll.NewProc(n); p.Find() == nil {
				return p, n
			}
		}
		return nil, ""
	}
	initProc, _ := findProc("nvmlInit_v2", "nvmlInit")
	countProc, _ := findProc("nvmlDeviceGetCount_v2", "nvmlDeviceGetCount")
	handleProc, _ := findProc("nvmlDeviceGetHandleByIndex_v2", "nvmlDeviceGetHandleByIndex")
	compProc, compName := findProc("nvmlDeviceGetComputeRunningProcesses_v3", "nvmlDeviceGetComputeRunningProcesses_v2", "nvmlDeviceGetComputeRunningProcesses")
	if initProc == nil || countProc == nil || handleProc == nil || compProc == nil {
		return nil
	}
	if r1, _, _ := initProc.Call(); uint32(r1) != nvmlSuccess {
		return nil
	}
	var count uint32
	r1, _, _ := countProc.Call(uintptr(unsafe.Pointer(&count)))
	runtime.KeepAlive(&count)
	if uint32(r1) != nvmlSuccess || count == 0 || count > 256 {
		return nil
	}
	devices := make([]uintptr, count)
	for i := uint32(0); i < count; i++ {
		r1, _, _ = handleProc.Call(uintptr(i), uintptr(unsafe.Pointer(&devices[i])))
		runtime.KeepAlive(&devices[i])
		if uint32(r1) != nvmlSuccess || devices[i] == 0 {
			return nil
		}
	}
	return &windowsNVMLClient{isV2: compName != "nvmlDeviceGetComputeRunningProcesses", devices: devices, getProc: compProc}
})

func nvmlAvailablePlatform() bool { return loadWindowsNVML() != nil }

func queryNVMLComputeProcessesPlatform() ([]nvmlComputeProc, bool) {
	c := loadWindowsNVML()
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return queryNVMLDevices(c.devices, c.isV2, func(dev uintptr, count *uint32, buf unsafe.Pointer) uint32 {
		r1, _, _ := c.getProc.Call(dev, uintptr(unsafe.Pointer(count)), uintptr(buf))
		runtime.KeepAlive(count)
		runtime.KeepAlive(buf)
		return uint32(r1)
	})
}
