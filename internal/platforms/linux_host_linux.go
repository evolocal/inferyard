//go:build linux

package platforms

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
	"inferyard/internal/evidence"
)

func readTrimmedFile(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(raw)), true
}

func utsFieldToString(buf []byte) string {
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

// ArchitectureName returns the Linux hardware architecture matching Python platform.machine().
func ArchitectureName() string {
	var uts unix.Utsname
	if err := unix.Uname(&uts); err == nil {
		if s := strings.TrimSpace(utsFieldToString(uts.Machine[:])); s != "" {
			return s
		}
	}
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	default:
		return runtime.GOARCH
	}
}

func kernelRelease() string {
	var uts unix.Utsname
	if err := unix.Uname(&uts); err == nil {
		return strings.TrimSpace(utsFieldToString(uts.Release[:]))
	}
	return ""
}

var (
	linuxBootIDOnce sync.Once
	linuxBootIDVal  string
	linuxBootIDErr  error
)

// BootID returns the Linux kernel boot UUID from /proc/sys/kernel/random/boot_id.
func BootID() (string, error) {
	linuxBootIDOnce.Do(func() {
		text, ok := readTrimmedFile("/proc/sys/kernel/random/boot_id")
		if !ok || text == "" {
			linuxBootIDErr = errors.New("boot_id_unavailable")
			return
		}
		linuxBootIDVal = text
	})
	return linuxBootIDVal, linuxBootIDErr
}

// DiskFreeBytes returns available unprivileged bytes on the filesystem containing path.
func DiskFreeBytes(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	blockSize := uint64(st.Frsize)
	if blockSize == 0 {
		blockSize = uint64(st.Bsize)
	}
	free := uint64(st.Bavail) * blockSize
	if free > math.MaxInt64 {
		return 0, errors.New("disk_free_overflow")
	}
	return int64(free), nil
}

// StartTicks returns process start ticks (field 22) from /proc/<pid>/stat.
func StartTicks(pid int) (int64, error) {
	if pid <= 0 {
		return 0, os.ErrNotExist
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	text := string(raw)
	idx := strings.LastIndexByte(text, ')')
	if idx < 0 || idx+1 >= len(text) {
		return 0, errors.New("invalid_proc_stat")
	}
	fields := strings.Fields(text[idx+1:])
	if len(fields) <= 19 {
		return 0, errors.New("invalid_proc_stat")
	}
	return strconv.ParseInt(fields[19], 10, 64)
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
	raw = bytes.TrimRight(raw, "\x00")
	if len(raw) == 0 {
		return nil, errors.New("service_identity_unreadable")
	}
	parts := bytes.Split(raw, []byte{0})
	args := make([]string, len(parts))
	for i, p := range parts {
		args[i] = string(p)
	}
	return args, nil
}

func parseLinuxCPUModel(content string) any {
	lines := strings.Split(content, "\n")
	for _, keyName := range []string{"model name", "Hardware", "Processor"} {
		for _, line := range lines {
			k, v, ok := strings.Cut(line, ":")
			if ok && strings.TrimSpace(k) == keyName {
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return nil
}

func parseLinuxCPUInfo(content string) (model any, physicalCPUs any) {
	lines := strings.Split(content, "\n")
	model = parseLinuxCPUModel(content)

	type coreKey struct{ phys, core string }
	cores := map[coreKey]bool{}
	var curPhys, curCore string
	hasPhys, hasCore := false, false
	flush := func() {
		if hasPhys && hasCore {
			cores[coreKey{curPhys, curCore}] = true
		}
		curPhys, curCore = "", ""
		hasPhys, hasCore = false, false
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "physical id":
			curPhys = strings.TrimSpace(v)
			hasPhys = curPhys != ""
		case "core id":
			curCore = strings.TrimSpace(v)
			hasCore = curCore != ""
		}
	}
	flush()
	if len(cores) > 0 {
		physicalCPUs = int64(len(cores))
	} else if topo := countLinuxTopologyCores("/sys/devices/system/cpu"); topo > 0 {
		physicalCPUs = int64(topo)
	}
	return model, physicalCPUs
}

func countLinuxTopologyCores(cpuRoot string) int {
	entries, err := os.ReadDir(cpuRoot)
	if err != nil {
		return 0
	}
	type coreKey struct{ pkg, core string }
	seen := map[coreKey]bool{}
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasPrefix(name, "cpu") || len(name) <= 3 {
			continue
		}
		if _, err := strconv.Atoi(name[3:]); err != nil {
			continue
		}
		topoDir := evidence.JoinRaw(evidence.JoinRaw(cpuRoot, name), "topology")
		pkg, ok1 := readTrimmedFile(evidence.JoinRaw(topoDir, "physical_package_id"))
		core, ok2 := readTrimmedFile(evidence.JoinRaw(topoDir, "core_id"))
		if ok1 && ok2 && pkg != "" && core != "" {
			seen[coreKey{pkg, core}] = true
		}
	}
	return len(seen)
}

func parseLinuxMemInfo(content string) (memTotal, memAvail any) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[2] != "kB" {
			continue
		}
		if fields[0] != "MemTotal:" && fields[0] != "MemAvailable:" {
			continue
		}
		n, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || n < 0 {
			continue
		}
		if fields[0] == "MemTotal:" {
			memTotal = n * 1024
		} else {
			memAvail = n * 1024
		}
	}
	return memTotal, memAvail
}

func readLinuxPowerSupply(sysRoot string) (map[string]any, any) {
	dir := evidence.JoinRaw(evidence.JoinRaw(sysRoot, "class"), "power_supply")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return map[string]any{}, nil
	}
	acSources := map[string]any{}
	var states []bool
	for _, ent := range entries {
		entryDir := evidence.JoinRaw(dir, ent.Name())
		typ, ok := readTrimmedFile(evidence.JoinRaw(entryDir, "type"))
		if !ok || (typ != "Mains" && typ != "USB" && typ != "USB_C") {
			continue
		}
		online, hasOnline := readTrimmedFile(evidence.JoinRaw(entryDir, "online"))
		if hasOnline && online != "" {
			acSources[ent.Name()] = online
		} else {
			acSources[ent.Name()] = nil
		}
		if online == "0" || online == "1" {
			states = append(states, online == "1")
		}
	}
	if len(states) == 0 {
		return acSources, nil
	}
	for _, on := range states {
		if on {
			return acSources, true
		}
	}
	return acSources, false
}

func hostSnapshotPlatform(_ context.Context) map[string]any {
	cpuText, _ := readTrimmedFile("/proc/cpuinfo")
	model, physCPUs := parseLinuxCPUInfo(cpuText)
	memText, _ := readTrimmedFile("/proc/meminfo")
	memTotal, memAvail := parseLinuxMemInfo(memText)
	_, acOnline := readLinuxPowerSupply("/sys")
	return map[string]any{
		"cpu_model":           model,
		"logical_cpus":        int64(runtime.NumCPU()),
		"physical_cpus":       physCPUs,
		"memory_total_bytes":  memTotal,
		"mem_available_bytes": memAvail,
		"ac_online":           acOnline,
		"sources": map[string]any{
			"cpu_model":              "/proc/cpuinfo",
			"logical_cpus":           "os.cpu_count",
			"physical_cpus":          "psutil.cpu_count",
			"memory_total_bytes":     "/proc/meminfo:MemTotal",
			"memory_available_bytes": "/proc/meminfo:MemAvailable",
			"ac_online":              "/sys/class/power_supply",
		},
	}
}

func cpuFeaturesPlatform() (map[string]any, string, map[string]string) {
	content, ok := readTrimmedFile("/proc/cpuinfo")
	if !ok {
		return missingCPUFeatures("/proc/cpuinfo:flags", "not_reported")
	}
	for _, line := range strings.Split(content, "\n") {
		k, v, has := strings.Cut(line, ":")
		if has && strings.TrimSpace(k) == "flags" {
			flags := map[string]bool{}
			for _, f := range strings.Fields(v) {
				flags[f] = true
			}
			return map[string]any{
				"avx2":   flags["avx2"],
				"avx512": flags["avx512f"],
			}, "/proc/cpuinfo:flags", map[string]string{}
		}
	}
	return missingCPUFeatures("/proc/cpuinfo:flags", "not_reported")
}
