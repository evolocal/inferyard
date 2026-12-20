//go:build linux

package platforms

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"

	"inferyard/internal/evidence"
)

var (
	linuxBootIDOnce sync.Once
	linuxBootIDVal  string
	linuxBootIDErr  error

	policyNameRE    = regexp.MustCompile(`^policy[0-9]+$`)
	cpuListPartRE   = regexp.MustCompile(`^[0-9]+(?:-[0-9]+)?$`)
	pciBusRE        = regexp.MustCompile(`^(?:([0-9a-f]{4}):)?([0-9a-f]{2}:[0-9a-f]{2}\.[0-9a-f])$`)
	cpuPolicyFields = []string{"scaling_driver", "scaling_governor", "energy_performance_preference", "scaling_min_freq", "scaling_max_freq"}

	linuxSensorSpecs = []struct {
		pattern, metric, unit string
		scale                 float64
		semantics             string
		identityFields        []string
	}{
		{"class/thermal/thermal_zone*/temp", "temperature", "celsius", 0.001, "thermal_zone_reported", []string{"type"}},
		{"devices/system/cpu/cpufreq/policy*/cpuinfo_cur_freq", "frequency", "Hz", 1000, "hardware_reported", []string{"scaling_driver", "related_cpus"}},
		{"devices/system/cpu/cpufreq/policy*/scaling_cur_freq", "frequency", "Hz", 1000, "requested_or_driver_reported", []string{"scaling_driver", "related_cpus"}},
	}
	linuxSensorLimitations = []string{"no_throttling_inference", "no_cross_sensor_aggregation", "hwmon_driver_units_not_verified"}
)

func readTrimmedFile(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(raw)), true
}

func readOptionalNonEmpty(path string) any {
	if s, ok := readTrimmedFile(path); ok && s != "" {
		return s
	}
	return nil
}

// BootID returns the Linux kernel boot UUID from /proc/sys/kernel/random/boot_id.
func BootID() (string, error) {
	linuxBootIDOnce.Do(func() {
		if text, ok := readTrimmedFile("/proc/sys/kernel/random/boot_id"); ok && text != "" {
			linuxBootIDVal = text
		} else {
			linuxBootIDErr = errors.New("boot_id_unavailable")
		}
	})
	return linuxBootIDVal, linuxBootIDErr
}

// DiskFreeBytes returns available unprivileged bytes on the filesystem containing path.
func DiskFreeBytes(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	bs := uint64(st.Frsize)
	if bs == 0 {
		bs = uint64(st.Bsize)
	}
	if free := uint64(st.Bavail) * bs; free <= math.MaxInt64 {
		return int64(free), nil
	}
	return 0, errors.New("disk_free_overflow")
}

// ProcessExecutable returns the resolved executable symlink target from /proc/<pid>/exe.
func ProcessExecutable(pid int) (string, error) {
	if pid <= 0 {
		return "", os.ErrNotExist
	}
	return os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
}

// ProcessArguments returns argv from /proc/<pid>/cmdline.
func ProcessArguments(pid int) ([]string, error) {
	if pid <= 0 {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil, err
	}
	if raw = bytes.TrimRight(raw, "\x00"); len(raw) == 0 {
		return nil, errors.New("service_identity_unreadable")
	}
	parts := bytes.Split(raw, []byte{0})
	args := make([]string, len(parts))
	for i, p := range parts {
		args[i] = string(p)
	}
	return args, nil
}

func parseLinuxCPUInfo(content string) (model any, flags []string, phys any) {
	type ck struct{ a, b string }
	cores, modelPrio := map[ck]bool{}, [3]string{}
	var curPhys, curCore string
	flush := func() {
		if curPhys != "" && curCore != "" {
			cores[ck{curPhys, curCore}] = true
		}
		curPhys, curCore = "", ""
	}
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val := strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "model name":
			modelPrio[0] = firstNonBlankText(modelPrio[0], val)
		case "Hardware":
			modelPrio[1] = firstNonBlankText(modelPrio[1], val)
		case "Processor":
			modelPrio[2] = firstNonBlankText(modelPrio[2], val)
		case "flags":
			if flags == nil {
				flags = strings.Fields(v)
			}
		case "physical id":
			curPhys = val
		case "core id":
			curCore = val
		}
	}
	flush()
	if m := firstNonBlankText(modelPrio[0], modelPrio[1], modelPrio[2]); m != "" {
		model = m
	}
	if len(cores) > 0 {
		phys = int64(len(cores))
	}
	return
}

func parseLinuxEnvCPUInfo(content string) (model, flags any) {
	m, f, _ := parseLinuxCPUInfo(content)
	if f != nil {
		return m, f
	}
	return m, nil
}

func linuxSysfsPhysicalCPUs() any {
	entries, err := os.ReadDir("/sys/devices/system/cpu")
	if err != nil {
		return nil
	}
	seen := map[[2]string]bool{}
	for _, ent := range entries {
		if name := ent.Name(); strings.HasPrefix(name, "cpu") && len(name) > 3 && isAllASCIIDigits(name[3:]) {
			topo := filepath.Join("/sys/devices/system/cpu", name, "topology")
			pkg, ok1 := readTrimmedFile(filepath.Join(topo, "physical_package_id"))
			core, ok2 := readTrimmedFile(filepath.Join(topo, "core_id"))
			if ok1 && ok2 && pkg != "" && core != "" {
				seen[[2]string{pkg, core}] = true
			}
		}
	}
	if len(seen) > 0 {
		return int64(len(seen))
	}
	return nil
}

func parseLinuxMemInfo(content string) (memTotal, memAvail any) {
	for _, line := range strings.Split(content, "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[2] == "kB" && (f[0] == "MemTotal:" || f[0] == "MemAvailable:") {
			if n, err := strconv.ParseInt(f[1], 10, 64); err == nil && n >= 0 {
				if f[0] == "MemTotal:" {
					memTotal = n * 1024
				} else {
					memAvail = n * 1024
				}
			}
		}
	}
	return
}

func readLinuxPowerSupply(sysRoot string) (map[string]any, any) {
	dir := evidence.JoinRaw(evidence.JoinRaw(sysRoot, "class"), "power_supply")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return map[string]any{}, nil
	}
	acSources, anyState, anyOnline := map[string]any{}, false, false
	for _, ent := range entries {
		eDir := evidence.JoinRaw(dir, ent.Name())
		if typ, ok := readTrimmedFile(evidence.JoinRaw(eDir, "type")); !ok || (typ != "Mains" && typ != "USB" && typ != "USB_C") {
			continue
		}
		online, ok := readTrimmedFile(evidence.JoinRaw(eDir, "online"))
		if ok && online != "" {
			acSources[ent.Name()] = online
		} else {
			acSources[ent.Name()] = nil
		}
		if online == "0" || online == "1" {
			anyState, anyOnline = true, anyOnline || online == "1"
		}
	}
	if !anyState {
		return acSources, nil
	}
	return acSources, anyOnline
}

func hostSnapshotPlatform(_ context.Context) map[string]any {
	cpuText, _ := readTrimmedFile("/proc/cpuinfo")
	model, _, phys := parseLinuxCPUInfo(cpuText)
	if phys == nil {
		phys = linuxSysfsPhysicalCPUs()
	}
	memText, _ := readTrimmedFile("/proc/meminfo")
	memTotal, memAvail := parseLinuxMemInfo(memText)
	_, acOnline := readLinuxPowerSupply("/sys")
	return map[string]any{
		"cpu_model": model, "logical_cpus": int64(runtime.NumCPU()), "physical_cpus": phys,
		"memory_total_bytes": memTotal, "mem_available_bytes": memAvail, "ac_online": acOnline,
		"sources": map[string]any{
			"cpu_model": "/proc/cpuinfo", "logical_cpus": "os.cpu_count", "physical_cpus": "psutil.cpu_count",
			"memory_total_bytes": "/proc/meminfo:MemTotal", "memory_available_bytes": "/proc/meminfo:MemAvailable", "ac_online": "/sys/class/power_supply",
		},
	}
}

func cpuFeaturesPlatform() (map[string]any, string, map[string]string) {
	if content, ok := readTrimmedFile("/proc/cpuinfo"); ok {
		if _, flags, _ := parseLinuxCPUInfo(content); flags != nil {
			fset := stringSet(flags...)
			return map[string]any{"avx2": fset["avx2"], "avx512": fset["avx512f"]}, "/proc/cpuinfo:flags", map[string]string{}
		}
	}
	return missingCPUFeatures("/proc/cpuinfo:flags", "not_reported")
}

func parseCPUList(text string) []int {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	seen := map[int]bool{}
	for _, part := range strings.FieldsFunc(trimmed, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }) {
		if !cpuListPartRE.MatchString(part) {
			return nil
		}
		loS, hiS, hasR := strings.Cut(part, "-")
		lo, e1 := strconv.Atoi(loS)
		hi, e2 := lo, error(nil)
		if hasR {
			hi, e2 = strconv.Atoi(hiS)
		}
		if e1 != nil || e2 != nil || lo > hi || hi > 65535 {
			return nil
		}
		for c := lo; c <= hi; c++ {
			seen[c] = true
		}
	}
	out := make([]int, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Ints(out)
	return out
}

// CPUPolicySnapshot captures Linux sysfs CPUFreq policies.
func CPUPolicySnapshot(sysRoot string) map[string]any {
	root := evidence.JoinRaw(firstNonBlankText(sysRoot, "/sys"), "devices/system/cpu")
	readList := func(path string) any {
		if s, ok := readTrimmedFile(path); ok {
			if list := parseCPUList(s); list != nil {
				return list
			}
		}
		return nil
	}
	policies, cpufreqDir := []map[string]any{}, evidence.JoinRaw(root, "cpufreq")
	if entries, err := os.ReadDir(cpufreqDir); err == nil {
		for _, ent := range entries {
			if !policyNameRE.MatchString(ent.Name()) {
				continue
			}
			pDir := evidence.JoinRaw(cpufreqDir, ent.Name())
			item := map[string]any{"policy_id": ent.Name(), "affected_cpus": readList(evidence.JoinRaw(pDir, "affected_cpus")), "related_cpus": readList(evidence.JoinRaw(pDir, "related_cpus"))}
			for _, field := range cpuPolicyFields {
				raw := readOptionalNonEmpty(evidence.JoinRaw(pDir, field))
				if field == "scaling_min_freq" || field == "scaling_max_freq" {
					item[field] = nil
					if s, ok := raw.(string); ok {
						if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 {
							item[field] = n
						}
					}
				} else {
					item[field] = raw
				}
			}
			policies = append(policies, item)
		}
	}
	return map[string]any{"source": "linux.sysfs.cpufreq.policy.v1", "online_cpus": readList(evidence.JoinRaw(root, "online")), "policies": policies}
}

func readOSRelease() any {
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		content, ok := readTrimmedFile(p)
		if !ok {
			continue
		}
		out := map[string]any{}
		for _, line := range strings.Split(content, "\n") {
			if k, v, has := strings.Cut(line, "="); has {
				if k = strings.TrimSpace(k); k == "ID" || k == "VERSION_ID" || k == "BUILD_ID" {
					if v = strings.Trim(strings.TrimSpace(v), `"'`); v != "" {
						out[k] = v
					}
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

// EnvironmentSnapshot returns the Linux runtime environment snapshot.
func EnvironmentSnapshot(ctx context.Context, constants map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	memText, _ := readTrimmedFile("/proc/meminfo")
	memTotal, available := parseLinuxMemInfo(memText)
	var model, flags, total, osRelease, pageSize any
	if constants != nil {
		model, flags, total, osRelease, pageSize = constants["cpu_model"], constants["cpu_flags"], constants["memory_total_bytes"], constants["os_release"], constants["page_size_bytes"]
	} else {
		cpuText, _ := readTrimmedFile("/proc/cpuinfo")
		model, flags = parseLinuxEnvCPUInfo(cpuText)
		total, osRelease, pageSize = memTotal, readOSRelease(), int64(os.Getpagesize())
	}
	swap := map[string]any{}
	if vm, err := readProcSwapFrom("/proc"); err == nil {
		for k, v := range vm {
			swap[k] = v
		}
	}
	acSources, acOnline := readLinuxPowerSupply("/sys")
	cpufreq := "/sys/devices/system/cpu/cpu0/cpufreq"
	return baseEnvironmentSnapshot(constants, "Linux", osRelease, model, total, available, map[string]any{
		"cpu_flags": flags, "scaling_driver": readOptionalNonEmpty(evidence.JoinRaw(cpufreq, "scaling_driver")),
		"cpu_policies": CPUPolicySnapshot("/sys"), "ac_sources": acSources, "ac_online": acOnline,
		"profile":    readOptionalNonEmpty("/sys/firmware/acpi/platform_profile"),
		"governor":   readOptionalNonEmpty(evidence.JoinRaw(cpufreq, "scaling_governor")),
		"epp":        readOptionalNonEmpty(evidence.JoinRaw(cpufreq, "energy_performance_preference")),
		"swap_pages": swap, "page_size_bytes": pageSize, "gpu": map[string]any{"backend": "not_used", "reason": "cpu_only_scope"},
	}), nil
}

func normalizePCIBus(raw string) string {
	if m := pciBusRE.FindStringSubmatch(strings.ToLower(strings.TrimSpace(raw))); len(m) == 3 {
		return firstNonBlankText(m[1], "0000") + ":" + m[2]
	}
	return ""
}

func sysfsPCIBus(devDir string) string {
	if uevent, ok := readTrimmedFile(evidence.JoinRaw(devDir, "uevent")); ok {
		for _, line := range strings.Split(uevent, "\n") {
			if k, v, has := strings.Cut(line, "="); has && strings.TrimSpace(k) == "PCI_SLOT_NAME" {
				if bus := normalizePCIBus(v); bus != "" {
					return bus
				}
			}
		}
	}
	if resolved, err := evidence.ResolvePath(devDir); err == nil {
		return normalizePCIBus(filepath.Base(resolved))
	}
	return ""
}

func boundedIntFromFile(path string, minimum int64) *int64 {
	if text, ok := readTrimmedFile(path); ok && text != "" {
		if v, err := strconv.ParseInt(text, 10, 64); err == nil && v >= minimum {
			return &v
		}
	}
	return nil
}

// AMDLinuxSnapshot probes /sys/class/drm/card*/device for AMD GPUs (0x1002).
func AMDLinuxSnapshot(_ context.Context, sysfsRoot string, rocmNames map[string]string) map[string]any {
	drmDir := evidence.JoinRaw(evidence.JoinRaw(firstNonBlankText(sysfsRoot, "/sys"), "class"), "drm")
	if info, err := os.Stat(drmDir); err != nil || !info.IsDir() {
		return unavailGPU("drm_sysfs_unavailable")
	}
	entries, err := os.ReadDir(drmDir)
	if err != nil {
		return unavailGPU("drm_sysfs_unreadable")
	}
	var cards []string
	for _, ent := range entries {
		if name := ent.Name(); strings.HasPrefix(name, "card") && len(name) > 4 && isAllASCIIDigits(name[4:]) {
			cards = append(cards, name)
		}
	}
	sort.Strings(cards)

	var devices []map[string]any
	for _, cardName := range cards {
		devDir := evidence.JoinRaw(evidence.JoinRaw(drmDir, cardName), "device")
		if vendor, ok := readTrimmedFile(evidence.JoinRaw(devDir, "vendor")); !ok || strings.ToLower(vendor) != "0x1002" {
			continue
		}
		rawPCI, _ := readTrimmedFile(evidence.JoinRaw(devDir, "device"))
		pciID := strings.ToLower(rawPCI)
		var pciAny, archAny, totalAny, freeAny any
		if pciID != "" {
			pciAny = pciID
			if arch, ok := amdPCIArch[pciID]; ok {
				archAny = arch
			}
		}
		totalPtr, usedPtr, memKind := boundedIntFromFile(evidence.JoinRaw(devDir, "mem_info_vram_total"), 1), boundedIntFromFile(evidence.JoinRaw(devDir, "mem_info_vram_used"), 0), "unmeasured"
		if totalPtr != nil {
			totalAny, memKind = *totalPtr, "dedicated"
			if usedPtr != nil && *usedPtr <= *totalPtr {
				freeAny = *totalPtr - *usedPtr
			}
		}
		missing := map[string]any{}
		for k, v := range map[string]any{"pci_device_id": pciAny, "memory_total_bytes": totalAny, "memory_free_bytes": freeAny, "arch_family": archAny} {
			if v == nil {
				missing[k] = "not_reported"
			}
		}
		prodFile, _ := readTrimmedFile(evidence.JoinRaw(devDir, "product_name"))
		productName := firstNonBlankText(rocmNames[sysfsPCIBus(devDir)], prodFile)
		if productName == "" {
			productName = "AMD Radeon GPU"
			if pciID != "" {
				productName = fmt.Sprintf("AMD Radeon (%s)", pciID)
			}
		}
		idx, _ := strconv.Atoi(cardName[4:])
		devices = append(devices, map[string]any{
			"index": idx, "vendor": "amd", "name": productName, "pci_device_id": pciAny, "arch_family": archAny,
			"memory_kind": memKind, "memory_total_bytes": totalAny, "memory_free_bytes": freeAny, "missing": missing,
		})
	}
	if len(devices) == 0 {
		return unavailGPU("no_amd_devices")
	}
	return map[string]any{"status": "observed", "source": "sysfs_drm", "devices": devices}
}

func amdSnapshotPlatform(ctx context.Context, _ bool) map[string]any {
	return AMDLinuxSnapshot(ctx, "", nil)
}

// --- Linux NVML loader (purego) ---

type linuxNVMLClient struct {
	mu      sync.Mutex
	isV2    bool
	devices []uintptr
	getProc func(device uintptr, infoCount *uint32, infos unsafe.Pointer) uint32
}

var loadLinuxNVML = sync.OnceValue(func() *linuxNVMLClient {
	var handle uintptr
	for _, name := range []string{"libnvidia-ml.so.1", "libnvidia-ml.so"} {
		if h, err := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_LOCAL); err == nil && h != 0 {
			handle = h
			break
		}
	}
	if handle == 0 {
		return nil
	}
	lookup := func(names ...string) (uintptr, string) {
		for _, n := range names {
			if sym, err := purego.Dlsym(handle, n); err == nil && sym != 0 {
				return sym, n
			}
		}
		return 0, ""
	}
	initSym, _ := lookup("nvmlInit_v2", "nvmlInit")
	countSym, _ := lookup("nvmlDeviceGetCount_v2", "nvmlDeviceGetCount")
	handleSym, _ := lookup("nvmlDeviceGetHandleByIndex_v2", "nvmlDeviceGetHandleByIndex")
	procSym, procName := lookup("nvmlDeviceGetComputeRunningProcesses_v3", "nvmlDeviceGetComputeRunningProcesses_v2", "nvmlDeviceGetComputeRunningProcesses")
	if initSym == 0 || countSym == 0 || handleSym == 0 || procSym == 0 {
		return nil
	}
	var initFn func() uint32
	var getCountFn func(*uint32) uint32
	var getHandleFn func(uint32, *uintptr) uint32
	purego.RegisterFunc(&initFn, initSym)
	purego.RegisterFunc(&getCountFn, countSym)
	purego.RegisterFunc(&getHandleFn, handleSym)
	var count uint32
	if initFn() != nvmlSuccess || getCountFn(&count) != nvmlSuccess || count == 0 || count > 256 {
		return nil
	}
	devices := make([]uintptr, count)
	for i := uint32(0); i < count; i++ {
		if getHandleFn(i, &devices[i]) != nvmlSuccess || devices[i] == 0 {
			return nil
		}
	}
	c := &linuxNVMLClient{isV2: procName != "nvmlDeviceGetComputeRunningProcesses", devices: devices}
	purego.RegisterFunc(&c.getProc, procSym)
	return c
})

func nvmlAvailablePlatform() bool { return loadLinuxNVML() != nil }

func queryNVMLComputeProcessesPlatform() ([]nvmlComputeProc, bool) {
	c := loadLinuxNVML()
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return queryNVMLDevices(c.devices, c.isV2, c.getProc)
}

// --- Linux sysfs sensors (linux-sensors.v2) ---

// LinuxSensors reads identity-bound thermal-zone and CPUFreq sysfs sensors (linux-sensors.v2).
type LinuxSensors struct {
	root    string
	sources []map[string]any
	issues  []map[string]any
	lost    map[string]bool
}

// NewLinuxSensors discovers thermal_zone and cpufreq sensors under sysRoot.
func NewLinuxSensors(sysRoot string, limit int) *LinuxSensors {
	sysRoot = firstNonBlankText(sysRoot, "/sys")
	if limit < 1 {
		limit = 256
	}
	resolvedRoot, err := evidence.ResolvePath(sysRoot)
	if err != nil {
		resolvedRoot = sysRoot
	}
	ls := &LinuxSensors{root: resolvedRoot, sources: []map[string]any{}, issues: []map[string]any{}, lost: map[string]bool{}}
	for _, spec := range linuxSensorSpecs {
		matches, _ := filepath.Glob(evidence.JoinRaw(resolvedRoot, spec.pattern))
		sort.Strings(matches)
		for _, path := range matches {
			if len(ls.sources) >= limit {
				ls.issues = append(ls.issues, map[string]any{"reason": "discovery_limit_reached", "pattern": spec.pattern})
				break
			}
			rel, err := filepath.Rel(resolvedRoot, path)
			if err != nil {
				continue
			}
			src := map[string]any{
				"source": filepath.ToSlash(rel), "metric_name": spec.metric, "unit": spec.unit, "scale": spec.scale,
				"semantics": spec.semantics, "identity_fields": append([]string(nil), spec.identityFields...), "identity": nil, "missing_reason": nil,
			}
			if ident, err := ls.identity(path, spec.identityFields); err != nil {
				src["missing_reason"] = classifyLinuxSensorErr(err)
			} else {
				src["identity"] = ident
			}
			ls.sources = append(ls.sources, src)
		}
	}
	sort.Slice(ls.sources, func(i, j int) bool { return asString(ls.sources[i]["source"]) < asString(ls.sources[j]["source"]) })
	return ls
}

func (ls *LinuxSensors) safePath(path string) (string, error) {
	resolved, err := evidence.ResolvePathStrict(path)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(ls.root, resolved); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("source_outside_sysfs")
	}
	return resolved, nil
}

func (ls *LinuxSensors) readAttr(path string) (string, error) {
	resolved, err := ls.safePath(path)
	if err != nil {
		return "", err
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, 4097)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return "", err
	}
	if val := strings.TrimSpace(string(buf[:n])); val != "" && len(val) <= 4096 {
		return val, nil
	}
	return "", errors.New("invalid_sensor_attribute")
}

func (ls *LinuxSensors) identity(path string, fields []string) (map[string]any, error) {
	resolved, err := ls.safePath(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.New("source_unavailable")
	}
	rel, err := filepath.Rel(ls.root, resolved)
	if err != nil {
		return nil, err
	}
	attrs, parent := map[string]any{}, filepath.Dir(path)
	for _, field := range fields {
		v, err := ls.readAttr(evidence.JoinRaw(parent, field))
		if err != nil {
			return nil, err
		}
		attrs[field] = v
	}
	return map[string]any{"path": filepath.ToSlash(rel), "inode": int64(st.Ino), "device": int64(st.Dev), "attributes": attrs}, nil
}

func sameLinuxIdentity(a, b map[string]any) bool {
	if a == nil || b == nil || a["path"] != b["path"] || a["inode"] != b["inode"] || a["device"] != b["device"] {
		return false
	}
	aa, ba := asMap(a["attributes"]), asMap(b["attributes"])
	if len(aa) != len(ba) {
		return false
	}
	for k, v := range aa {
		if ba[k] != v {
			return false
		}
	}
	return true
}

func classifyLinuxSensorErr(err error) string {
	if errors.Is(err, os.ErrPermission) {
		return "permission_denied"
	}
	switch err.Error() {
	case "source_outside_sysfs", "invalid_sensor_attribute", "source_changed", "invalid_sensor_value":
		return err.Error()
	default:
		return "source_unavailable"
	}
}

// Metadata returns Linux sensor discovery metadata.
func (ls *LinuxSensors) Metadata() map[string]any {
	has, missing := map[string]bool{}, []string{}
	for _, s := range ls.sources {
		has[asString(s["metric_name"])] = true
	}
	for _, m := range []string{"temperature", "frequency"} {
		if !has[m] {
			missing = append(missing, m)
		}
	}
	return map[string]any{"sources": ls.sources, "discovery_issues": ls.issues, "limitations": append([]string(nil), linuxSensorLimitations...), "missing_metrics": missing}
}

// Collect samples all discovered Linux sysfs sensors.
func (ls *LinuxSensors) Collect(phase, requestID any) []map[string]any {
	samples := make([]map[string]any, 0, len(ls.sources))
	for _, src := range ls.sources {
		started := time.Now().UnixNano()
		srcName, metric := asString(src["source"]), asString(src["metric_name"])
		scale, fields, reasonAny := asFloat64Default(src["scale"], 1), asStringSlice(src["identity_fields"]), src["missing_reason"]
		var rawAny, valAny any
		if reasonAny == nil {
			path := evidence.JoinRaw(ls.root, srcName)
			if ls.lost[srcName] {
				reasonAny = "source_changed"
			} else if before, err := ls.identity(path, fields); err != nil {
				reasonAny = classifyLinuxSensorErr(err)
			} else if !sameLinuxIdentity(before, asMap(src["identity"])) {
				reasonAny = "source_changed"
			} else if rawText, err := ls.readAttr(path); err != nil {
				reasonAny = classifyLinuxSensorErr(err)
			} else if rawInt, pErr := strconv.ParseInt(rawText, 10, 64); pErr != nil ||
				(metric == "frequency" && rawInt <= 0) || (metric == "temperature" && rawInt < -273150) {
				reasonAny = "invalid_sensor_value"
			} else if after, err := ls.identity(path, fields); err != nil || !sameLinuxIdentity(after, before) {
				reasonAny = "source_changed"
			} else {
				rawAny, valAny = rawInt, float64(rawInt)*scale
			}
			if r := asString(reasonAny); r == "source_changed" || r == "source_unavailable" {
				ls.lost[srcName] = true
			}
		}
		if reasonAny != nil {
			rawAny, valAny = nil, nil
		}
		samples = append(samples, SensorSample("linux-sensors.v2", phase, requestID, metric, srcName, asString(src["unit"]), asString(src["semantics"]), rawAny, valAny, reasonAny, started, time.Now().UnixNano()))
	}
	return samples
}
