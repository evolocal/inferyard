//go:build darwin

package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"

	"inferyard/internal/evidence"
)

const (
	darwinHostVMInfo64                                       = 4
	darwinSwapInSource, darwinSwapOutSource                  = "host_statistics64:swapins", "host_statistics64:swapouts"
	cfEncodingUTF8, ioKitSearchRecurPar               uint32 = 0x08000100, 3
	cfNumberLongLong                                  int32  = 11
	smcExpectedKeyDataSize, smcMaxKeyCount, smcDefLim        = 80, 4096, 128
)

type (
	darwinLibSystemFuncs struct {
		machHostSelf, taskSelfTrap       func() uint32
		hostStatistics, hostStatistics64 func(host uint32, flavor int32, info unsafe.Pointer, count *uint32) int32
		hostPageSize                     func(host uint32, pageSize *uintptr) int32
		machPortDeallocate               func(task, name uint32) int32
		machTimebaseInfo                 func(info unsafe.Pointer) int32
		sysconf                          func(name int32) int64
		errnoPtr                         func() *int32
	}
	darwinCFIKitFuncs struct {
		cfDataCreate                                                                                                            func(alloc uintptr, bytes *byte, length int64) uintptr
		cfPlistCreate                                                                                                           func(alloc, data uintptr, opts uint64, fmtOut, errOut uintptr) uintptr
		cfStringCreateWithCString                                                                                               func(alloc uintptr, cstr string, enc uint32) uintptr
		cfStringGetCString                                                                                                      func(ref uintptr, buf *byte, bufSize int64, enc uint32) uint8
		cfDataGetLength                                                                                                         func(ref uintptr) int64
		cfDataGetBytePtr                                                                                                        func(ref uintptr) *byte
		cfGetTypeID, iopsGetProvidingPowerSourceTyp                                                                             func(ref uintptr) uintptr
		cfStringGetTypeID, cfDataGetTypeID, cfNumberGetTypeID, cfDictGetTypeID, iopsCopyPowerSourcesInfo, iopmCopyPMPreferences func() uintptr
		cfNumberIsFloatType                                                                                                     func(ref uintptr) uint8
		cfNumberGetValue                                                                                                        func(ref uintptr, numType int32, valPtr unsafe.Pointer) uint8
		cfDictGetValue                                                                                                          func(dict, key uintptr) uintptr
		cfRelease                                                                                                               func(ref uintptr)
		ioServiceMatching                                                                                                       func(name string) uintptr
		ioServiceGetMatchingSvc                                                                                                 func(mainPort uint32, matching uintptr) uint32
		ioServiceGetMatchingServices                                                                                            func(mainPort uint32, matching uintptr, existing *uint32) int32
		ioServiceOpen                                                                                                           func(service, owningTask, connType uint32, conn *uint32) int32
		ioServiceClose, ioObjectRelease                                                                                         func(uint32) int32
		ioIteratorNext                                                                                                          func(iter uint32) uint32
		ioRegEntryGetRegistryID                                                                                                 func(entry uint32, entryID *uint64) int32
		ioConnectCallStructMethod                                                                                               func(conn, sel uint32, in unsafe.Pointer, inSize uintptr, out unsafe.Pointer, outSize *uintptr) int32
		ioRegistryEntrySearchCFProperty                                                                                         func(entry uint32, plane string, key, alloc uintptr, opts uint32) uintptr
	}
	vmStatistics64 struct {
		FreeCount, ActiveCount, InactiveCount, WireCount        uint32
		ZeroFillCount, Reactivations, Pageins, Pageouts, Faults uint64
		CowFaults, Lookups, Hits, Purges                        uint64
		PurgeableCount, SpeculativeCount                        uint32
		Decompressions, Compressions, Swapins, Swapouts         uint64
		CompressorPageCount, ThrottledCount, ExternalPageCount  uint32
		InternalPageCount                                       uint32
		TotalUncompressedInCompBuf                              uint64
	}
	smcVersion struct {
		Major, Minor, Build, Reserved uint8
		Release                       uint16
	}
	smcLimits struct {
		Version, Length  uint16
		CPU, GPU, Memory uint32
	}
	smcKeyInfo struct {
		Size, Kind uint32
		Attributes uint8
	}
	smcKeyData struct {
		Key                     uint32
		Version                 smcVersion
		Limits                  smcLimits
		Info                    smcKeyInfo
		Result, Status, Command uint8
		Index                   uint32
		Data                    [32]byte
	}
	smcKeyMeta struct {
		size       uint32
		kind       string
		attributes uint8
	}
	smcClient struct {
		fn            darwinCFIKitFuncs
		service, conn uint32
		entryID       uint64
		infoCache     map[string]smcKeyMeta
		closed        bool
	}
	MacOSSensors struct {
		client  *smcClient
		sources []map[string]any
		issues  []map[string]any
		lost    map[string]bool
	}
)

var (
	loadDarwinLibSystem = sync.OnceValues(func() (darwinLibSystemFuncs, error) {
		h, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			return darwinLibSystemFuncs{}, err
		}
		var fn darwinLibSystemFuncs
		for _, r := range []struct {
			dst any
			sym string
		}{
			{&fn.machHostSelf, "mach_host_self"}, {&fn.hostStatistics, "host_statistics"},
			{&fn.hostStatistics64, "host_statistics64"}, {&fn.hostPageSize, "host_page_size"},
			{&fn.machPortDeallocate, "mach_port_deallocate"}, {&fn.machTimebaseInfo, "mach_timebase_info"},
			{&fn.sysconf, "sysconf"}, {&fn.taskSelfTrap, "task_self_trap"}, {&fn.errnoPtr, "__error"},
		} {
			purego.RegisterLibFunc(r.dst, h, r.sym)
		}
		return fn, nil
	})
	loadDarwinCFIOKit = sync.OnceValues(func() (darwinCFIKitFuncs, error) {
		cfH, err1 := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
		ioH, err2 := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err1 != nil || err2 != nil {
			return darwinCFIKitFuncs{}, errors.New("darwin_framework_load_failed")
		}
		var fn darwinCFIKitFuncs
		for _, r := range []struct {
			h   uintptr
			dst any
			sym string
		}{
			{cfH, &fn.cfDataCreate, "CFDataCreate"}, {cfH, &fn.cfPlistCreate, "CFPropertyListCreateWithData"},
			{cfH, &fn.cfStringCreateWithCString, "CFStringCreateWithCString"}, {cfH, &fn.cfStringGetCString, "CFStringGetCString"},
			{cfH, &fn.cfDataGetLength, "CFDataGetLength"}, {cfH, &fn.cfDataGetBytePtr, "CFDataGetBytePtr"},
			{cfH, &fn.cfGetTypeID, "CFGetTypeID"}, {cfH, &fn.cfStringGetTypeID, "CFStringGetTypeID"},
			{cfH, &fn.cfDataGetTypeID, "CFDataGetTypeID"}, {cfH, &fn.cfNumberGetTypeID, "CFNumberGetTypeID"},
			{cfH, &fn.cfDictGetTypeID, "CFDictionaryGetTypeID"}, {cfH, &fn.cfNumberIsFloatType, "CFNumberIsFloatType"},
			{cfH, &fn.cfNumberGetValue, "CFNumberGetValue"}, {cfH, &fn.cfDictGetValue, "CFDictionaryGetValue"},
			{cfH, &fn.cfRelease, "CFRelease"},
			{ioH, &fn.ioServiceMatching, "IOServiceMatching"}, {ioH, &fn.ioServiceGetMatchingSvc, "IOServiceGetMatchingService"},
			{ioH, &fn.ioServiceGetMatchingServices, "IOServiceGetMatchingServices"}, {ioH, &fn.ioServiceOpen, "IOServiceOpen"},
			{ioH, &fn.ioServiceClose, "IOServiceClose"}, {ioH, &fn.ioIteratorNext, "IOIteratorNext"},
			{ioH, &fn.ioObjectRelease, "IOObjectRelease"}, {ioH, &fn.ioRegEntryGetRegistryID, "IORegistryEntryGetRegistryEntryID"},
			{ioH, &fn.ioConnectCallStructMethod, "IOConnectCallStructMethod"}, {ioH, &fn.ioRegistryEntrySearchCFProperty, "IORegistryEntrySearchCFProperty"},
			{ioH, &fn.iopsCopyPowerSourcesInfo, "IOPSCopyPowerSourcesInfo"}, {ioH, &fn.iopsGetProvidingPowerSourceTyp, "IOPSGetProvidingPowerSourceType"},
			{ioH, &fn.iopmCopyPMPreferences, "IOPMCopyPMPreferences"},
		} {
			purego.RegisterLibFunc(r.dst, r.h, r.sym)
		}
		return fn, nil
	})
	darwinBootIDOnce sync.Once
	darwinBootIDVal  string
	darwinBootIDErr  error
	iokitGPUCacheMu  sync.RWMutex
	iokitGPUCache    = map[bool]map[string]any{}
	xcodeCLTMu       sync.Mutex
	xcodeCLTCached   bool
	xcodeCLTOK       *bool
	xcodeCLTReason   string
	cltCandidates    = []string{"/var/db/xcode_select_link", "/Library/Developer/CommandLineTools", "/Applications/Xcode.app/Contents/Developer"}
	macSensorLimits  = []string{"private_smc_abi", "sensor_key_not_core_identity", "no_cross_sensor_aggregation", "no_throttling_inference", "frequency_energy_not_collected"}
)

func sysctlStrDarwin(key string) (string, bool) {
	s, err := unix.Sysctl(key)
	s = strings.TrimSpace(s)
	return s, err == nil && s != ""
}

func sysctlIntDarwin(key string) (int64, bool) {
	if v, err := unix.SysctlUint64(key); err == nil && v <= math.MaxInt64 {
		return int64(v), true
	}
	if v, err := unix.SysctlUint32(key); err == nil {
		return int64(v), true
	}
	return 0, false
}

func BootID() (string, error) {
	darwinBootIDOnce.Do(func() {
		raw, err := unix.Sysctl("kern.bootsessionuuid")
		s := strings.ToLower(strings.TrimSpace(strings.TrimRight(raw, "\x00")))
		valid := err == nil && len(s) == 36
		for i := 0; valid && i < 36; i++ {
			c := s[i]
			if i == 8 || i == 13 || i == 18 || i == 23 {
				valid = c == '-'
			} else {
				valid = (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
			}
		}
		if valid {
			darwinBootIDVal = s
		} else {
			darwinBootIDErr = errors.New("boot_id_unavailable")
		}
	})
	return darwinBootIDVal, darwinBootIDErr
}

func DiskFreeBytes(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	if free := uint64(st.Bavail) * uint64(st.Bsize); free <= math.MaxInt64 {
		return int64(free), nil
	}
	return 0, errors.New("disk_free_overflow")
}

func hostVMSwapDarwin() (pageSize, swapins, swapouts, reclaimable int64, ok bool) {
	fn, err := loadDarwinLibSystem()
	if err != nil {
		return 0, 0, 0, 0, false
	}
	hostPort := fn.machHostSelf()
	if hostPort == 0 {
		return 0, 0, 0, 0, false
	}
	defer fn.machPortDeallocate(fn.taskSelfTrap(), hostPort)
	var stats vmStatistics64
	count, needed := uint32(unsafe.Sizeof(stats)/4), uint32((unsafe.Offsetof(stats.Swapouts)+unsafe.Sizeof(stats.Swapouts))/4)
	var page uintptr
	if fn.hostStatistics64(hostPort, darwinHostVMInfo64, unsafe.Pointer(&stats), &count) != 0 || count < needed || fn.hostPageSize(hostPort, &page) != 0 || page == 0 {
		return 0, 0, 0, 0, false
	}
	reclaimU64 := (uint64(stats.FreeCount) + uint64(stats.InactiveCount)) * uint64(page)
	if page > math.MaxInt64 || stats.Swapins > math.MaxInt64 || stats.Swapouts > math.MaxInt64 || reclaimU64 > math.MaxInt64 {
		return 0, 0, 0, 0, false
	}
	return int64(page), int64(stats.Swapins), int64(stats.Swapouts), int64(reclaimU64), true
}

func VMAvailableBytes() (int64, bool) {
	ps, _, _, r, ok := hostVMSwapDarwin()
	return r, ok && ps > 0 && r >= 0
}

func SwapSnapshot() map[string]any {
	res := map[string]any{"pswpin": nil, "pswpout": nil, "page_size_bytes": nil, "source": map[string]any{"pswpin": darwinSwapInSource, "pswpout": darwinSwapOutSource}}
	if ps, in, out, _, ok := hostVMSwapDarwin(); ok && ps > 0 {
		res["page_size_bytes"] = ps
		if in >= 0 {
			res["pswpin"] = in
		}
		if out >= 0 {
			res["pswpout"] = out
		}
	}
	return res
}

func cfReadCString(fn darwinCFIKitFuncs, ref uintptr, strip bool) (string, bool) {
	var buf [256]byte
	if ref == 0 || fn.cfStringGetCString(ref, &buf[0], int64(len(buf)), cfEncodingUTF8) == 0 {
		return "", false
	}
	end := bytes.IndexByte(buf[:], 0)
	if end < 0 {
		end = len(buf)
	}
	s := string(buf[:end])
	if strip {
		s = strings.TrimSpace(s)
		return s, s != ""
	}
	return s, true
}

func cfDictSection(fn darwinCFIKitFuncs, dict uintptr, name string) (uintptr, bool) {
	if dict == 0 || fn.cfGetTypeID(dict) != fn.cfDictGetTypeID() {
		return 0, false
	}
	key := fn.cfStringCreateWithCString(0, name, cfEncodingUTF8)
	if key == 0 {
		return 0, false
	}
	defer fn.cfRelease(key)
	return fn.cfDictGetValue(dict, key), true
}

func cfIntValue(fn darwinCFIKitFuncs, ref uintptr) (*int64, bool) {
	if ref == 0 {
		return nil, true
	}
	var val int64
	if fn.cfGetTypeID(ref) != fn.cfNumberGetTypeID() || fn.cfNumberIsFloatType(ref) != 0 || fn.cfNumberGetValue(ref, cfNumberLongLong, unsafe.Pointer(&val)) == 0 {
		return nil, false
	}
	return &val, true
}

func ioSearchProperty(fn darwinCFIKitFuncs, entry uint32, name string) any {
	key := fn.cfStringCreateWithCString(0, name, cfEncodingUTF8)
	if key == 0 {
		return nil
	}
	defer fn.cfRelease(key)
	ref := fn.ioRegistryEntrySearchCFProperty(entry, "IOService", key, 0, 0)
	if ref == 0 {
		ref = fn.ioRegistryEntrySearchCFProperty(entry, "IOService", key, 0, ioKitSearchRecurPar)
	}
	if ref == 0 {
		return nil
	}
	defer fn.cfRelease(ref)
	switch fn.cfGetTypeID(ref) {
	case fn.cfStringGetTypeID():
		if s, ok := cfReadCString(fn, ref, true); ok {
			return s
		}
	case fn.cfDataGetTypeID():
		length, ptr := fn.cfDataGetLength(ref), fn.cfDataGetBytePtr(ref)
		if length <= 0 || length > 4096 || ptr == nil {
			return nil
		}
		raw := append([]byte(nil), unsafe.Slice(ptr, int(length))...)
		if name == "gpu-core-count" && (len(raw) == 4 || len(raw) == 8) {
			var v uint64
			if len(raw) == 4 {
				v = uint64(binary.LittleEndian.Uint32(raw))
			} else {
				v = binary.LittleEndian.Uint64(raw)
			}
			if v > 0 && v <= math.MaxInt64 {
				return int64(v)
			}
			return nil
		}
		if trimmed := strings.TrimSpace(strings.TrimRight(string(raw), "\x00")); trimmed != "" {
			return trimmed
		}
	case fn.cfNumberGetTypeID():
		var val int64
		if fn.cfNumberGetValue(ref, cfNumberLongLong, unsafe.Pointer(&val)) != 0 {
			return val
		}
	}
	return nil
}

func AppleGPUSnapshot(_ context.Context, unifiedMemory bool) map[string]any {
	iokitGPUCacheMu.RLock()
	if cached, ok := iokitGPUCache[unifiedMemory]; ok {
		iokitGPUCacheMu.RUnlock()
		return cloneMap(cached)
	}
	iokitGPUCacheMu.RUnlock()
	fn, err := loadDarwinCFIOKit()
	var iter uint32
	if err != nil {
		return unavailGPU("query_failed")
	}
	if m := fn.ioServiceMatching("IOAccelerator"); m == 0 || fn.ioServiceGetMatchingServices(0, m, &iter) != 0 {
		return unavailGPU("query_failed")
	}
	if iter != 0 {
		defer fn.ioObjectRelease(iter)
	}
	devices := []map[string]any{}
	for entry := fn.ioIteratorNext(iter); entry != 0; entry = fn.ioIteratorNext(iter) {
		model, ioClass, metalPlugin, coresRaw := ioSearchProperty(fn, entry, "model"), asString(ioSearchProperty(fn, entry, "IOClass")), ioSearchProperty(fn, entry, "MetalPluginName"), ioSearchProperty(fn, entry, "gpu-core-count")
		fn.ioObjectRelease(entry)
		name := strings.TrimSpace(asString(model))
		if name == "" {
			continue
		}
		pluginStr := strings.TrimSpace(asString(metalPlugin))
		var supPtr *bool
		if !strings.Contains(strings.ToLower(name+" "+ioClass+" "+pluginStr), "paravirt") {
			supPtr = ptrOf(pluginStr != "")
		}
		devices = append(devices, appleDisplayDevice(inferGPUVendor(name, ioClass), name, optPosInt64Ptr(coresRaw), supPtr, unifiedMemory))
	}
	result := unavailGPU("no_accelerator_devices")
	if len(devices) > 0 {
		result = map[string]any{"status": "observed", "source": "iokit:IOAccelerator", "devices": devices}
	}
	iokitGPUCacheMu.Lock()
	iokitGPUCache[unifiedMemory] = cloneMap(result)
	iokitGPUCacheMu.Unlock()
	return result
}

func ReadNativePower() (*bool, map[string]any) {
	fn, err := loadDarwinCFIOKit()
	if err != nil {
		return nil, nil
	}
	blob, prefs := fn.iopsCopyPowerSourcesInfo(), fn.iopmCopyPMPreferences()
	if blob != 0 {
		defer fn.cfRelease(blob)
	}
	if prefs != 0 {
		defer fn.cfRelease(prefs)
	}
	kind, ok := cfReadCString(fn, fn.iopsGetProvidingPowerSourceTyp(blob), false)
	if blob == 0 || prefs == 0 || !ok || (kind != "AC Power" && kind != "Battery Power") {
		return nil, nil
	}
	ac := kind == "AC Power"
	section, ok := cfDictSection(fn, prefs, kind)
	if !ok || section == 0 {
		return &ac, nil
	}
	lowRef, ok1 := cfDictSection(fn, section, "LowPowerMode")
	low, ok2 := cfIntValue(fn, lowRef)
	if !ok1 || !ok2 || low == nil || (*low != 0 && *low != 1) {
		return &ac, nil
	}
	var mode *int64
	for _, k := range []string{"powermode", "PowerMode"} {
		ref, okA := cfDictSection(fn, section, k)
		m, okB := cfIntValue(fn, ref)
		if !okA || !okB {
			return &ac, nil
		}
		if m != nil {
			mode = m
			break
		}
	}
	if mode != nil && (*mode < 0 || *mode > 2) {
		return &ac, nil
	}
	var modeVal any = "unsupported"
	if mode != nil {
		modeVal = *mode
	}
	return &ac, map[string]any{"source": PowerPolicySource, "ac_online": ac, "low_power_mode": *low, "power_mode": modeVal, "power_mode_supported": mode != nil}
}

func XcodeCLTInstalled(ctx context.Context) (*bool, string) {
	xcodeCLTMu.Lock()
	if xcodeCLTCached {
		ok, reason := xcodeCLTOK, xcodeCLTReason
		xcodeCLTMu.Unlock()
		return ok, reason
	}
	xcodeCLTMu.Unlock()
	cache := func(ok *bool, reason string) (*bool, string) {
		xcodeCLTMu.Lock()
		xcodeCLTCached, xcodeCLTOK, xcodeCLTReason = true, ok, reason
		xcodeCLTMu.Unlock()
		return ok, reason
	}
	for _, cand := range cltCandidates {
		if info, err := os.Stat(evidence.JoinRaw(evidence.JoinRaw(cand, "usr"), "bin")); err == nil && info.IsDir() {
			return cache(ptrOf(true), "")
		}
	}
	qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(qCtx, "/usr/bin/xcode-select", "-p").Output()
	if err == nil {
		if text := strings.TrimSpace(string(out)); text != "" {
			if info, err := os.Stat(text); err == nil && info.IsDir() {
				return cache(ptrOf(true), "")
			}
		}
		return cache(ptrOf(false), "xcode_clt_missing")
	}
	if errors.Is(qCtx.Err(), context.DeadlineExceeded) {
		return nil, "probe_timeout"
	}
	if errors.Is(err, exec.ErrNotFound) || os.IsNotExist(err) {
		return nil, "command_not_found"
	}
	if os.IsPermission(err) {
		return nil, "permission_denied"
	}
	return cache(ptrOf(false), "xcode_clt_missing")
}

func hostSnapshotPlatform(ctx context.Context) map[string]any {
	values, sources, missing := map[string]any{}, map[string]any{}, map[string]any{}
	set := func(field string, val any, source string) {
		values[field], sources[field] = val, source
		if val == nil {
			missing[field] = "not_reported"
		}
	}
	var cpuModel, appleSilicon, osVer, avail any
	if s, ok := sysctlStrDarwin("machdep.cpu.brand_string"); ok {
		cpuModel = s
	}
	set("cpu_model", cpuModel, "sysctl:machdep.cpu.brand_string")
	for _, item := range [3][2]string{{"logical_cpus", "hw.logicalcpu"}, {"physical_cpus", "hw.physicalcpu"}, {"memory_total_bytes", "hw.memsize"}} {
		var val any
		if n, ok := sysctlIntDarwin(item[1]); ok && n > 0 {
			val = n
		}
		set(item[0], val, "sysctl:"+item[1])
	}
	if values["logical_cpus"] == nil {
		if n, ok := sysctlIntDarwin("hw.ncpu"); ok && n > 0 {
			values["logical_cpus"], sources["logical_cpus"] = n, "sysctl:hw.ncpu"
			delete(missing, "logical_cpus")
		}
	}
	if arm, ok := sysctlIntDarwin("hw.optional.arm64"); ok && (arm == 0 || arm == 1) {
		appleSilicon = arm == 1
	}
	set("apple_silicon", appleSilicon, "sysctl:hw.optional.arm64")
	if v, ok := sysctlStrDarwin("kern.osproductversion"); ok {
		osVer = v
	}
	set("os_version", osVer, "sw_vers:productVersion")
	acOnline, _ := ReadNativePower()
	set("ac_online", ptrVal(acOnline), "iokit:IOPSCopyPowerSourcesInfo")
	if a, ok := VMAvailableBytes(); ok {
		if total, tok := validBytes(values["memory_total_bytes"]); !tok || a <= total {
			avail = a
		}
	}
	values["mem_available_bytes"], values["memory_available_is_estimate"], sources["memory_available_bytes"] = avail, true, "host_statistics64:free+inactive"
	if avail == nil {
		missing["memory_available_bytes"] = "invalid_output"
	}
	values["apple_gpu"] = AppleGPUSnapshot(ctx, values["apple_silicon"] == true)
	cltOK, cltReason := XcodeCLTInstalled(ctx)
	values["xcode_clt_installed"], sources["xcode_clt_installed"] = ptrVal(cltOK), "xcode-select:-p"
	if cltOK == nil && cltReason != "" {
		missing["xcode_clt_installed"] = cltReason
	}
	values["sources"], values["missing"] = sources, missing
	return values
}

func cpuFeaturesPlatform() (map[string]any, string, map[string]string) {
	if arch := strings.ToLower(ArchitectureName()); arch == "arm64" || arch == "aarch64" {
		return missingCPUFeatures("platform.machine", "not_applicable_arm64")
	}
	features, missing := map[string]any{}, map[string]string{}
	for _, item := range [2][2]string{{"avx2", "hw.optional.avx2_0"}, {"avx512", "hw.optional.avx512f"}} {
		if v, ok := sysctlIntDarwin(item[1]); ok && (v == 0 || v == 1) {
			features[item[0]] = v == 1
		} else {
			features[item[0]], missing[item[0]] = nil, "not_reported"
		}
	}
	return features, "sysctl:hw.optional", missing
}

func amdSnapshotPlatform(_ context.Context, _ bool) map[string]any {
	return unavailGPU("unsupported_platform")
}

func EnvironmentSnapshot(ctx context.Context, constants map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var total, available, profile, powerPolicyAny any
	if n, ok := sysctlIntDarwin("hw.memsize"); ok && n > 0 {
		total = n
	}
	if a, ok := VMAvailableBytes(); ok {
		if t, tok := validBytes(total); !tok || a <= t {
			available = a
		}
	}
	acPtr, powerPolicy := ReadNativePower()
	acSources := map[string]any{}
	if acPtr != nil {
		acSources["iokit:providing-power"] = "0"
		if *acPtr {
			acSources["iokit:providing-power"] = "1"
		}
	}
	if len(powerPolicy) > 0 {
		powerPolicyAny = powerPolicy
		if low, ok := strictInt(powerPolicy["low_power_mode"]); ok {
			profile = fmt.Sprintf("macos-low-power:%d", low)
		}
	}
	swap := SwapSnapshot()
	osRel := constantValue(constants, "os_release", func() any {
		ver, _ := sysctlStrDarwin("kern.osproductversion")
		return map[string]any{"ID": "macOS", "VERSION_ID": ver}
	})
	cpuModel := constantValue(constants, "cpu_model", func() any {
		if s, ok := sysctlStrDarwin("machdep.cpu.brand_string"); ok {
			return s
		}
		return nil
	})
	bootVal := constantValue(constants, "boot_id", func() any {
		if b, err := BootID(); err == nil && b != "" {
			return b
		}
		return nil
	})
	return baseEnvironmentSnapshot(constants, "Darwin", osRel, cpuModel, total, available, map[string]any{
		"boot_id": bootVal, "memory_source": "host_statistics64:free+inactive",
		"ac_sources": acSources, "ac_online": ptrVal(acPtr), "profile": profile, "macos_power_policy": powerPolicyAny,
		"swap_pages": map[string]any{"pswpin": swap["pswpin"], "pswpout": swap["pswpout"]}, "swap_source": swap["source"],
		"page_size_bytes":     swap["page_size_bytes"],
		"evidence_durability": constantValue(constants, "evidence_durability", func() any { return durabilityMeta() }),
		"limitations":         []string{"linux_cpufreq_not_applicable", "power_policy_is_sampled_not_atomic"},
	}), nil
}

// --- AppleSMC temperature sensors (macos-smc.v1) ---

func openSMCClient() (*smcClient, error) {
	fn, err1 := loadDarwinCFIOKit()
	sysFn, err2 := loadDarwinLibSystem()
	if unsafe.Sizeof(smcKeyData{}) != smcExpectedKeyDataSize || err1 != nil || err2 != nil {
		return nil, errors.New("smc_native_abi_unavailable")
	}
	svc := fn.ioServiceGetMatchingSvc(0, fn.ioServiceMatching("AppleSMC"))
	if svc == 0 {
		return nil, errors.New("smc_service_unavailable")
	}
	var conn uint32
	if fn.ioServiceOpen(svc, sysFn.taskSelfTrap(), 0, &conn) != 0 || conn == 0 {
		fn.ioObjectRelease(svc)
		return nil, errors.New("smc_connection_unavailable")
	}
	c := &smcClient{fn: fn, service: svc, conn: conn, infoCache: map[string]smcKeyMeta{}}
	if id, err := c.identity(); err != nil {
		c.close()
		return nil, err
	} else {
		c.entryID = id
	}
	return c, nil
}

func (c *smcClient) close() {
	if c == nil || c.closed {
		return
	}
	c.closed = true
	if c.conn != 0 {
		c.fn.ioServiceClose(c.conn)
	}
	if c.service != 0 {
		c.fn.ioObjectRelease(c.service)
	}
}

func (c *smcClient) identity() (uint64, error) {
	var id uint64
	if c.fn.ioRegEntryGetRegistryID(c.service, &id) != 0 || id == 0 {
		return 0, errors.New("smc_identity_unavailable")
	}
	return id, nil
}

func (c *smcClient) rpc(req smcKeyData) (smcKeyData, error) {
	var resp smcKeyData
	sz := unsafe.Sizeof(resp)
	if c.fn.ioConnectCallStructMethod(c.conn, 2, unsafe.Pointer(&req), unsafe.Sizeof(req), unsafe.Pointer(&resp), &sz) != 0 || resp.Result != 0 || sz != unsafe.Sizeof(resp) {
		return smcKeyData{}, errors.New("smc_read_unavailable")
	}
	return resp, nil
}

func smcEncodeKey(k string) (uint32, error) {
	if len(k) != 4 || (k[0]|k[1]|k[2]|k[3]) >= 0x80 {
		return 0, errors.New("invalid_smc_key")
	}
	return binary.BigEndian.Uint32([]byte(k)), nil
}

func smcDecodeKey(v uint32) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return string(b[:])
}

func (c *smcClient) info(key string) (smcKeyMeta, error) {
	if cached, ok := c.infoCache[key]; ok {
		return cached, nil
	}
	k, err := smcEncodeKey(key)
	if err != nil {
		return smcKeyMeta{}, err
	}
	resp, err := c.rpc(smcKeyData{Key: k, Command: 9})
	if err != nil {
		return smcKeyMeta{}, err
	}
	meta := smcKeyMeta{resp.Info.Size, smcDecodeKey(resp.Info.Kind), resp.Info.Attributes}
	c.infoCache[key] = meta
	return meta, nil
}

func (c *smcClient) read(key string) (smcKeyMeta, []byte, error) {
	meta, err := c.info(key)
	if err != nil {
		return smcKeyMeta{}, nil, err
	}
	k, e1 := smcEncodeKey(key)
	t, e2 := smcEncodeKey(meta.kind)
	if meta.size == 0 || meta.size > 32 || e1 != nil || e2 != nil {
		return smcKeyMeta{}, nil, errors.New("invalid_smc_payload_size")
	}
	resp, err := c.rpc(smcKeyData{Key: k, Command: 5, Info: smcKeyInfo{meta.size, t, meta.attributes}})
	if err != nil {
		return smcKeyMeta{}, nil, err
	}
	return meta, append([]byte(nil), resp.Data[:meta.size]...), nil
}

func (c *smcClient) keys(limit int) ([]string, error) {
	if id, err := c.identity(); err != nil || id != c.entryID {
		return nil, errors.New("source_changed")
	}
	meta, raw, err := c.read("#KEY")
	if err != nil {
		return nil, err
	}
	if meta.size != 4 || meta.kind != "ui32" {
		return nil, errors.New("smc_key_inventory_invalid")
	}
	count := int(binary.BigEndian.Uint32(raw))
	if count <= 0 || count > limit {
		return nil, errors.New("smc_key_inventory_limit")
	}
	keys, seen := make([]string, 0, count), make(map[string]bool, count)
	for i := range count {
		resp, err := c.rpc(smcKeyData{Command: 8, Index: uint32(i)})
		if err != nil {
			return nil, err
		}
		if k := smcDecodeKey(resp.Key); seen[k] {
			return nil, errors.New("smc_key_inventory_duplicate")
		} else {
			seen[k], keys = true, append(keys, k)
		}
	}
	if id, err := c.identity(); err != nil || id != c.entryID {
		return nil, errors.New("source_changed")
	}
	return keys, nil
}

func NewMacOSSensors() *MacOSSensors {
	s := &MacOSSensors{sources: []map[string]any{}, issues: []map[string]any{}, lost: map[string]bool{}}
	client, err := openSMCClient()
	if err != nil {
		s.issues = append(s.issues, map[string]any{"reason": err.Error()})
		return s
	}
	s.client = client
	allKeys, err := client.keys(smcMaxKeyCount)
	if err != nil {
		s.issues = append(s.issues, map[string]any{"reason": err.Error()})
		return s
	}
	var tempKeys []string
	for _, k := range allKeys {
		if strings.HasPrefix(k, "Tp") || strings.HasPrefix(k, "Tg") {
			tempKeys = append(tempKeys, k)
		}
	}
	sort.Strings(tempKeys)
	if len(tempKeys) == 0 || len(tempKeys) > smcDefLim {
		s.issues = append(s.issues, map[string]any{"reason": "smc_temperature_inventory_unavailable"})
		return s
	}
	for _, key := range tempKeys {
		meta, err := client.info(key)
		if err != nil {
			s.sources, s.issues = []map[string]any{}, append(s.issues, map[string]any{"reason": err.Error()})
			return s
		}
		if meta.kind != "flt " || meta.size != 4 {
			s.issues = append(s.issues, map[string]any{"key": key, "reason": "smc_temperature_encoding_unknown"})
			continue
		}
		s.sources = append(s.sources, map[string]any{
			"source": "AppleSMC:" + key, "metric_name": "temperature", "unit": "celsius",
			"scale": 1, "semantics": "smc_key_reported",
			"identity": map[string]any{"registry_entry_id": client.entryID, "key": key, "size": int64(meta.size), "type": meta.kind, "attributes": int64(meta.attributes)},
		})
	}
	if id, err := client.identity(); err != nil || id != client.entryID {
		s.sources, s.issues = []map[string]any{}, append(s.issues, map[string]any{"reason": "source_changed"})
	}
	return s
}

func (s *MacOSSensors) Close() {
	if s != nil && s.client != nil {
		s.client.close()
	}
}

func (s *MacOSSensors) Metadata() map[string]any {
	missing := []string{"frequency"}
	if len(s.sources) == 0 {
		missing = append(missing, "temperature")
	}
	return map[string]any{"sources": s.sources, "discovery_issues": s.issues, "limitations": append([]string(nil), macSensorLimits...), "missing_metrics": missing}
}

func (s *MacOSSensors) Collect(phase, requestID any) []map[string]any {
	samples := make([]map[string]any, 0, len(s.sources))
	batchOK := false
	if s.client != nil && len(s.sources) > 0 {
		if id, err := s.client.identity(); err == nil && id == s.client.entryID {
			batchOK = true
		}
	}
	for _, src := range s.sources {
		started := time.Now().UnixNano()
		ident := asMap(src["identity"])
		key := asString(ident["key"])
		var valAny, reasonAny any
		if s.lost[key] || !batchOK || s.client == nil {
			reasonAny, s.lost[key] = "source_changed", true
		} else if meta, raw, err := s.client.read(key); err != nil {
			reasonAny = err.Error()
		} else if int64(meta.size) != asInt64Default(ident["size"], -1) || meta.kind != asString(ident["type"]) || int64(meta.attributes) != asInt64Default(ident["attributes"], -1) {
			reasonAny, s.lost[key] = "source_changed", true
		} else if len(raw) != 4 {
			reasonAny = "invalid_sensor_value"
		} else if f := float64(math.Float32frombits(binary.LittleEndian.Uint32(raw))); math.IsNaN(f) || math.IsInf(f, 0) || f < -273.15 || f > 200 {
			reasonAny = "invalid_sensor_value"
		} else {
			valAny = f
		}
		samples = append(samples, SensorSample("macos-smc.v1", phase, requestID, "temperature", asString(src["source"]), "celsius", "smc_key_reported", valAny, valAny, reasonAny, started, time.Now().UnixNano()))
	}
	if s.client != nil && batchOK && len(s.sources) > 0 {
		if id, err := s.client.identity(); err != nil || id != s.client.entryID {
			for i, src := range s.sources {
				s.lost[asString(asMap(src["identity"])["key"])] = true
				samples[i]["raw_value"], samples[i]["value"], samples[i]["missing_reason"] = nil, nil, "source_changed"
			}
		}
	}
	return samples
}
