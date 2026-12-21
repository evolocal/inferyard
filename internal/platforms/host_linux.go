//go:build linux

package platforms

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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

type (
	linuxNVMLClient struct {
		mu      sync.Mutex
		isV2    bool
		devices []uintptr
		getProc func(device uintptr, infoCount *uint32, infos unsafe.Pointer) uint32
	}
	LinuxSensors struct {
		root            string
		sources, issues []map[string]any
		lost            map[string]bool
	}
)

var (
	linuxBootIDOnce = sync.OnceValues(func() (string, error) {
		text, ok := readTrimmedFile("/proc/sys/kernel/random/boot_id")
		return pick(ok && text != "", text, ""), pick(ok && text != "", error(nil), errors.New("boot_id_unavailable"))
	})
	policyNameRE     = regexp.MustCompile(`^policy[0-9]+$`)
	cpuListPartRE    = regexp.MustCompile(`^[0-9]+(?:-[0-9]+)?$`)
	pciBusRE         = regexp.MustCompile(`^(?:([0-9a-f]{4}):)?([0-9a-f]{2}:[0-9a-f]{2}\.[0-9a-f])$`)
	cpuPolicyFields  = []string{"scaling_driver", "scaling_governor", "energy_performance_preference", "scaling_min_freq", "scaling_max_freq"}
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
	loadLinuxNVML          = sync.OnceValue(func() *linuxNVMLClient {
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
		var (
			initFn   func() uint32
			countFn  func(*uint32) uint32
			handleFn func(uint32, *uintptr) uint32
		)
		purego.RegisterFunc(&initFn, initSym)
		purego.RegisterFunc(&countFn, countSym)
		purego.RegisterFunc(&handleFn, handleSym)
		devices := nvmlInitDevices(initFn, countFn, handleFn)
		if len(devices) == 0 {
			return nil
		}
		c := &linuxNVMLClient{isV2: procName != "nvmlDeviceGetComputeRunningProcesses", devices: devices}
		purego.RegisterFunc(&c.getProc, procSym)
		return c
	})
)

func readOptionalNonEmpty(path string) any {
	s, ok := readTrimmedFile(path)
	return pick[any](ok && s != "", s, nil)
}
func BootID() (string, error) { return linuxBootIDOnce() }
func DiskFreeBytes(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	free := uint64(st.Bavail) * pick(st.Frsize != 0, uint64(st.Frsize), uint64(st.Bsize))
	return pick(free <= math.MaxInt64, int64(free), int64(0)), pick(free <= math.MaxInt64, error(nil), errors.New("disk_free_overflow"))
}
func ProcessExecutable(pid int) (string, error) {
	if pid <= 0 {
		return "", os.ErrNotExist
	}
	return os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
}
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
	cores, modelPrio, curPhys, curCore := map[[2]string]bool{}, [3]string{}, "", ""
	flush := func() {
		if curPhys != "" && curCore != "" {
			cores[[2]string{curPhys, curCore}] = true
		}
		curPhys, curCore = "", ""
	}
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == "" {
			flush()
		} else if k, v, ok := strings.Cut(line, ":"); ok {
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
	}
	flush()
	return nonEmptyAny(firstNonBlankText(modelPrio[0], modelPrio[1], modelPrio[2])), flags, posAny(int64(len(cores)))
}
func parseLinuxEnvCPUInfo(content string) (any, any) {
	m, f, _ := parseLinuxCPUInfo(content)
	return m, pick[any](f != nil, f, nil)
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
	return posAny(int64(len(seen)))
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
		acSources[ent.Name()] = pick[any](ok && online != "", online, nil)
		if online == "0" || online == "1" {
			anyState, anyOnline = true, anyOnline || online == "1"
		}
	}
	return acSources, pick[any](anyState, anyOnline, nil)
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
	return map[string]any{"cpu_model": model, "logical_cpus": int64(runtime.NumCPU()), "physical_cpus": phys, "memory_total_bytes": memTotal, "mem_available_bytes": memAvail, "ac_online": acOnline, "sources": map[string]any{"cpu_model": "/proc/cpuinfo", "logical_cpus": "os.cpu_count", "physical_cpus": "psutil.cpu_count", "memory_total_bytes": "/proc/meminfo:MemTotal", "memory_available_bytes": "/proc/meminfo:MemAvailable", "ac_online": "/sys/class/power_supply"}}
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
		if cmp.Or(e1, e2) != nil || lo > hi || hi > 65535 {
			return nil
		}
		for c := lo; c <= hi; c++ {
			seen[c] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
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
		if content, ok := readTrimmedFile(p); ok {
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
	}
	return nil
}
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
	return baseEnvironmentSnapshot(constants, "Linux", osRelease, model, total, available, map[string]any{"cpu_flags": flags, "scaling_driver": readOptionalNonEmpty(evidence.JoinRaw(cpufreq, "scaling_driver")), "cpu_policies": CPUPolicySnapshot("/sys"), "ac_sources": acSources, "ac_online": acOnline, "profile": readOptionalNonEmpty("/sys/firmware/acpi/platform_profile"), "governor": readOptionalNonEmpty(evidence.JoinRaw(cpufreq, "scaling_governor")), "epp": readOptionalNonEmpty(evidence.JoinRaw(cpufreq, "energy_performance_preference")), "swap_pages": swap, "page_size_bytes": pageSize, "gpu": map[string]any{"backend": "not_used", "reason": "cpu_only_scope"}}), nil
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
	slices.Sort(cards)
	var devices []map[string]any
	for _, cardName := range cards {
		devDir := evidence.JoinRaw(evidence.JoinRaw(drmDir, cardName), "device")
		if vendor, ok := readTrimmedFile(evidence.JoinRaw(devDir, "vendor")); !ok || strings.ToLower(vendor) != "0x1002" {
			continue
		}
		rawPCI, _ := readTrimmedFile(evidence.JoinRaw(devDir, "device"))
		pciID := strings.ToLower(rawPCI)
		pciAny, archAny := nonEmptyAny(pciID), nonEmptyAny(amdPCIArch[pciID])
		totalPtr, usedPtr := boundedIntFromFile(evidence.JoinRaw(devDir, "mem_info_vram_total"), 1), boundedIntFromFile(evidence.JoinRaw(devDir, "mem_info_vram_used"), 0)
		var totalAny, freeAny any
		memKind := "unmeasured"
		if totalPtr != nil {
			totalAny, memKind = *totalPtr, "dedicated"
			if usedPtr != nil && *usedPtr <= *totalPtr {
				freeAny = *totalPtr - *usedPtr
			}
		}
		missing := map[string]any{}
		markNotReported(missing, map[string]any{"pci_device_id": pciAny, "memory_total_bytes": totalAny, "memory_free_bytes": freeAny, "arch_family": archAny})
		prodFile, _ := readTrimmedFile(evidence.JoinRaw(devDir, "product_name"))
		productName := firstNonBlankText(rocmNames[sysfsPCIBus(devDir)], prodFile, pick(pciID != "", fmt.Sprintf("AMD Radeon (%s)", pciID), "AMD Radeon GPU"))
		idx, _ := strconv.Atoi(cardName[4:])
		devices = append(devices, map[string]any{"index": idx, "vendor": "amd", "name": productName, "pci_device_id": pciAny, "arch_family": archAny, "memory_kind": memKind, "memory_total_bytes": totalAny, "memory_free_bytes": freeAny, "missing": missing})
	}
	return pick(len(devices) > 0, map[string]any{"status": "observed", "source": "sysfs_drm", "devices": devices}, unavailGPU("no_amd_devices"))
}
func amdSnapshotPlatform(ctx context.Context, _ bool) map[string]any {
	return AMDLinuxSnapshot(ctx, "", nil)
}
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
func NewLinuxSensors(sysRoot string, limit int) *LinuxSensors {
	resolvedRoot, limit := resolveOrRaw(firstNonBlankText(sysRoot, "/sys")), posOr(limit, 256)
	ls := &LinuxSensors{root: resolvedRoot, sources: []map[string]any{}, issues: []map[string]any{}, lost: map[string]bool{}}
	for _, spec := range linuxSensorSpecs {
		matches, _ := filepath.Glob(evidence.JoinRaw(resolvedRoot, spec.pattern))
		slices.Sort(matches)
		for _, path := range matches {
			if len(ls.sources) >= limit {
				ls.issues = append(ls.issues, map[string]any{"reason": "discovery_limit_reached", "pattern": spec.pattern})
				break
			}
			rel, err := filepath.Rel(resolvedRoot, path)
			if err != nil {
				continue
			}
			src := map[string]any{"source": filepath.ToSlash(rel), "metric_name": spec.metric, "unit": spec.unit, "scale": spec.scale, "semantics": spec.semantics, "identity_fields": slices.Clone(spec.identityFields), "identity": nil, "missing_reason": nil}
			if ident, err := ls.identity(path, spec.identityFields); err != nil {
				src["missing_reason"] = classifyLinuxSensorErr(err)
			} else {
				src["identity"] = ident
			}
			ls.sources = append(ls.sources, src)
		}
	}
	slices.SortFunc(ls.sources, func(a, b map[string]any) int { return cmp.Compare(asString(a["source"]), asString(b["source"])) })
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
	var err error
	resolved := tryGet(&err, func() (string, error) { return ls.safePath(path) })
	f := tryGet(&err, func() (*os.File, error) { return os.Open(resolved) })
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, 4097)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return "", err
	}
	val := strings.TrimSpace(string(buf[:n]))
	ok := val != "" && len(val) <= 4096
	return pick(ok, val, ""), pick(ok, error(nil), errors.New("invalid_sensor_attribute"))
}
func (ls *LinuxSensors) identity(path string, fields []string) (map[string]any, error) {
	var err error
	resolved := tryGet(&err, func() (string, error) { return ls.safePath(path) })
	info := tryGet(&err, func() (os.FileInfo, error) { return os.Stat(resolved) })
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	rel, rErr := filepath.Rel(ls.root, resolved)
	if !ok || rErr != nil {
		return nil, errors.New("source_unavailable")
	}
	attrs, parent := map[string]any{}, filepath.Dir(path)
	for _, field := range fields {
		if v, err := ls.readAttr(evidence.JoinRaw(parent, field)); err != nil {
			return nil, err
		} else {
			attrs[field] = v
		}
	}
	return map[string]any{"path": filepath.ToSlash(rel), "inode": int64(st.Ino), "device": int64(st.Dev), "attributes": attrs}, nil
}
func sameLinuxIdentity(a, b map[string]any) bool {
	return a != nil && b != nil && a["path"] == b["path"] && a["inode"] == b["inode"] && a["device"] == b["device"] && maps.Equal(asMap(a["attributes"]), asMap(b["attributes"]))
}
func classifyLinuxSensorErr(err error) string {
	if errors.Is(err, os.ErrPermission) {
		return "permission_denied"
	}
	switch err.Error() {
	case "source_outside_sysfs", "invalid_sensor_attribute", "source_changed", "invalid_sensor_value":
		return err.Error()
	}
	return "source_unavailable"
}
func (ls *LinuxSensors) Metadata() map[string]any {
	has, missing := map[string]bool{}, []string{}
	for _, s := range ls.sources {
		has[asString(s["metric_name"])] = true
	}
	for _, m := range []string{"temperature", "frequency"} {
		missing = appendIf(missing, !has[m], m)
	}
	return map[string]any{"sources": ls.sources, "discovery_issues": ls.issues, "limitations": slices.Clone(linuxSensorLimitations), "missing_metrics": missing}
}
func (ls *LinuxSensors) Collect(phase, requestID any) []map[string]any {
	samples := make([]map[string]any, 0, len(ls.sources))
	for _, src := range ls.sources {
		started, srcName, metric := time.Now().UnixNano(), asString(src["source"]), asString(src["metric_name"])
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
			} else if rawInt, pErr := strconv.ParseInt(rawText, 10, 64); pErr != nil || (metric == "frequency" && rawInt <= 0) || (metric == "temperature" && rawInt < -273150) {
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
