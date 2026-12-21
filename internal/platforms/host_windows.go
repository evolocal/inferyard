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
)

const (
	windowsAVXFeatureMinBuild, windowsPFAVX2Instructions, windowsPFAVX512FInstructions uint32 = 19041, 40, 41
	windowsStillActive, windowsRelationProcessorCore                                   uint32 = 259, 0
	windowsACLineOffline, windowsACLineOnline                                          byte   = 0, 1
	winDisplayClassKey                                                                        = `SYSTEM\CurrentControlSet\Control\Class\{4d36e968-e325-11ce-bfc1-08002be10318}`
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
	windowsNVMLClient struct {
		mu      sync.Mutex
		isV2    bool
		devices []uintptr
		getProc *windows.LazyProc
	}
)

var (
	modKernel32                   = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx      = modKernel32.NewProc("GlobalMemoryStatusEx")
	procGetSystemPowerStatus      = modKernel32.NewProc("GetSystemPowerStatus")
	procIsProcessorFeaturePresent = modKernel32.NewProc("IsProcessorFeaturePresent")
	procGetLogicalProcessorInfoEx = modKernel32.NewProc("GetLogicalProcessorInformationEx")
	winPCIDevRE                   = regexp.MustCompile(`DEV_([0-9A-F]{4})`)
	winArchMap                    = map[string]string{"amd64": "AMD64", "arm64": "ARM64", "386": "x86"}
	loadWindowsNVML               = sync.OnceValue(func() *windowsNVMLClient {
		var dll *windows.LazyDLL
		for _, cand := range append([]string{"nvml.dll"}, nvidiaWindowsPaths("nvml.dll")...) {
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
		devices := nvmlInitDevices(
			func() uint32 { r, _, _ := initProc.Call(); return uint32(r) },
			func(c *uint32) uint32 {
				r, _, _ := countProc.Call(uintptr(unsafe.Pointer(c)))
				runtime.KeepAlive(c)
				return uint32(r)
			},
			func(i uint32, d *uintptr) uint32 {
				r, _, _ := handleProc.Call(uintptr(i), uintptr(unsafe.Pointer(d)))
				runtime.KeepAlive(d)
				return uint32(r)
			},
		)
		return pick(len(devices) > 0, &windowsNVMLClient{isV2: compName != "nvmlDeviceGetComputeRunningProcesses", devices: devices, getProc: compProc}, nil)
	})
)

func ArchitectureName() string { return firstNonBlankText(winArchMap[runtime.GOARCH], runtime.GOARCH) }
func BootID() (string, error)  { return "", errors.ErrUnsupported }
func windowsVersionNumbers() (uint32, uint32, uint32) {
	if v := windows.RtlGetVersion(); v != nil {
		return v.MajorVersion, v.MinorVersion, v.BuildNumber
	}
	return 0, 0, 0
}
func kernelRelease() string {
	major, _, build := windowsVersionNumbers()
	return pick(major == 10 && build >= 22000, "11", pick(major > 0, fmt.Sprintf("%d", major), ""))
}
func DiskFreeBytes(path string) (int64, error) {
	info, statErr := os.Stat(path)
	var free, total, totalFree uint64
	ptr, err := windows.UTF16PtrFromString(windowsDiskFreeQueryPath(path, statErr == nil && info.IsDir(), statErr, filepath.Dir, filepath.VolumeName))
	tryDo(&err, func() error { return windows.GetDiskFreeSpaceEx(ptr, &free, &total, &totalFree) })
	if err != nil {
		return 0, err
	}
	return pick(free <= math.MaxInt64, int64(free), int64(0)), pick(free <= math.MaxInt64, error(nil), errors.New("disk_free_overflow"))
}
func StartTicks(pid int) (int64, error) {
	h, err := winOpenLimited(pid)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	var exitCode uint32
	var ctime, etime, ktime, utime windows.Filetime
	if err := windows.GetExitCodeProcess(h, &exitCode); err != nil {
		return 0, err
	} else if exitCode != windowsStillActive {
		return 0, os.ErrNotExist
	} else if err := windows.GetProcessTimes(h, &ctime, &etime, &ktime, &utime); err != nil {
		return 0, err
	}
	ticks := winFiletimeU64(ctime)
	return pick(ticks <= math.MaxInt64, int64(ticks), int64(0)), pick(ticks <= math.MaxInt64, error(nil), errors.New("invalid_filetime"))
}
func ProcessExecutable(pid int) (string, error) {
	h, err := winOpenLimited(pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf, size := make([]uint16, 4096), uint32(4096)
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
		if sz := *(*uint32)(unsafe.Pointer(&buf[off+4])); sz < 8 || off+sz > length {
			break
		} else {
			cores, off = cores+1, off+sz
		}
	}
	return cores, cores > 0
}
func readWindowsMemory() (totalPhys, availPhys, pageFileTotal int64, ok bool) {
	ms := winMemoryStatusEx{Length: uint32(unsafe.Sizeof(winMemoryStatusEx{}))}
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))); r == 0 || ms.TotalPhys > math.MaxInt64 || ms.AvailPhys > math.MaxInt64 {
		return 0, 0, 0, false
	}
	pf := pick(ms.TotalPageFile >= ms.TotalPhys, ms.TotalPageFile-ms.TotalPhys, uint64(0))
	return int64(ms.TotalPhys), int64(ms.AvailPhys), pick(pf > math.MaxInt64, int64(-1), int64(pf)), true
}
func readWindowsACOnline() (*bool, bool) {
	var st winSystemPowerStatus
	if r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&st))); r == 0 {
		return nil, false
	}
	return pick(st.ACLineStatus == windowsACLineOnline || st.ACLineStatus == windowsACLineOffline, ptrOf(st.ACLineStatus == windowsACLineOnline), nil), true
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
		values["memory_total_bytes"], values["mem_available_bytes"], values["page_file_total_bytes"] = total, avail, pick[any](pf >= 0, pf, nil)
		setIf(missing, pf < 0, "page_file_total_bytes", "invalid_output")
	} else {
		missing["memory_total_bytes"], missing["memory_available_bytes"], values["page_file_total_bytes"], missing["page_file_total_bytes"] = "query_failed", "query_failed", nil, "query_failed"
	}
	if acPtr, ok := readWindowsACOnline(); ok {
		values["ac_online"] = ptrVal(acPtr)
	} else {
		missing["ac_online"] = "query_failed"
	}
	values["sources"] = map[string]any{"cpu_model": "Windows_registry:ProcessorNameString", "logical_cpus": "os.cpu_count", "physical_cpus": "psutil.cpu_count", "memory_total_bytes": "psutil.virtual_memory", "memory_available_bytes": "psutil.virtual_memory", "page_file_total_bytes": "psutil.swap_memory", "ac_online": "psutil.sensors_battery"}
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
func EnvironmentSnapshot(ctx context.Context, constants map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var total, avail any
	if t, a, _, ok := readWindowsMemory(); ok {
		total, avail = t, a
	}
	acPtr, okAC := readWindowsACOnline()
	osRel := constantValue(constants, "os_release", func() any {
		maj, minV, bld := windowsVersionNumbers()
		return map[string]any{"ID": "Windows", "VERSION_ID": pick(maj > 0, fmt.Sprintf("%d.%d.%d", maj, minV, bld), "")}
	})
	cpuModel := constantValue(constants, "cpu_model", func() any { s, err := readWindowsCPUModel(); return pick[any](err == nil && s != "", s, nil) })
	return baseEnvironmentSnapshot(constants, "Windows", osRel, cpuModel, total, avail, map[string]any{"memory_source": "GlobalMemoryStatusEx:ullAvailPhys", "ac_online": pick[any](okAC, ptrVal(acPtr), nil), "evidence_durability": constantValue(constants, "evidence_durability", func() any { return durabilityMeta() }), "limitations": []string{"windows_thermal_power_policy_and_swap_counters_unavailable"}}), nil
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
		driverAny := nonEmptyAny(drv)
		var pciAny, archAny any
		if m := winPCIDevRE.FindStringSubmatch(pnpUp); len(m) == 2 {
			pciID := "0x" + strings.ToLower(m[1])
			pciAny, archAny = pciID, nonEmptyAny(amdPCIArch[pciID])
		}
		missing := map[string]any{"memory_total_bytes": "windows_wmi_32bit_cap", "memory_free_bytes": "not_measured"}
		markNotReported(missing, map[string]any{"driver_version": driverAny, "pci_device_id": pciAny, "arch_family": archAny})
		devices = append(devices, map[string]any{"index": curIdx, "vendor": "amd", "name": firstNonBlankText(name, "AMD Radeon GPU"), "driver_version": driverAny, "pci_device_id": pciAny, "arch_family": archAny, "memory_kind": "unmeasured", "memory_total_bytes": nil, "memory_free_bytes": nil, "missing": missing})
	}
	return pick(len(devices) > 0, map[string]any{"status": "observed", "source": "winreg_display_class", "devices": devices}, unavailGPU("no_amd_devices"))
}
func amdSnapshotPlatform(ctx context.Context, allowPS bool) map[string]any {
	return AMDWindowsSnapshot(ctx, allowPS)
}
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
