//go:build linux

package platforms

import (
	"context"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/evidence"
)

var (
	policyNameRE    = regexp.MustCompile(`^policy[0-9]+$`)
	cpuListPartRE   = regexp.MustCompile(`^[0-9]+(?:-[0-9]+)?$`)
	cpuPolicyFields = []string{
		"scaling_driver", "scaling_governor", "energy_performance_preference",
		"scaling_min_freq", "scaling_max_freq",
	}
)

func parseCPUList(text string) []int {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	parts := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	seen := map[int]bool{}
	for _, part := range parts {
		if !cpuListPartRE.MatchString(part) {
			return nil
		}
		loStr, hiStr, hasRange := strings.Cut(part, "-")
		lo, err1 := strconv.Atoi(loStr)
		hi := lo
		var err2 error
		if hasRange {
			hi, err2 = strconv.Atoi(hiStr)
		}
		if err1 != nil || err2 != nil || lo > hi || hi > 65535 {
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

func readOptionalNonEmpty(path string) any {
	if s, ok := readTrimmedFile(path); ok && s != "" {
		return s
	}
	return nil
}

// CPUPolicySnapshot captures Linux sysfs CPUFreq policies matching linux_environment.py.
func CPUPolicySnapshot(sysRoot string) map[string]any {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	root := evidence.JoinRaw(sysRoot, "devices/system/cpu")
	var online any
	if s, ok := readTrimmedFile(evidence.JoinRaw(root, "online")); ok {
		if list := parseCPUList(s); list != nil {
			online = list
		}
	}
	cpufreqDir := evidence.JoinRaw(root, "cpufreq")
	entries, err := os.ReadDir(cpufreqDir)
	policies := []map[string]any{}
	if err == nil {
		for _, ent := range entries {
			if !policyNameRE.MatchString(ent.Name()) {
				continue
			}
			pDir := evidence.JoinRaw(cpufreqDir, ent.Name())
			var affected, related any
			if s, ok := readTrimmedFile(evidence.JoinRaw(pDir, "affected_cpus")); ok {
				if list := parseCPUList(s); list != nil {
					affected = list
				}
			}
			if s, ok := readTrimmedFile(evidence.JoinRaw(pDir, "related_cpus")); ok {
				if list := parseCPUList(s); list != nil {
					related = list
				}
			}
			item := map[string]any{
				"policy_id":     ent.Name(),
				"affected_cpus": affected,
				"related_cpus":  related,
			}
			for _, field := range cpuPolicyFields {
				raw := readOptionalNonEmpty(evidence.JoinRaw(pDir, field))
				if field == "scaling_min_freq" || field == "scaling_max_freq" {
					if s, ok := raw.(string); ok {
						if n, nErr := strconv.ParseInt(s, 10, 64); nErr == nil && n >= 0 {
							item[field] = n
						} else {
							item[field] = nil
						}
					} else {
						item[field] = nil
					}
				} else {
					item[field] = raw
				}
			}
			policies = append(policies, item)
		}
	}
	return map[string]any{
		"source":      "linux.sysfs.cpufreq.policy.v1",
		"online_cpus": online,
		"policies":    policies,
	}
}

func readOSRelease() any {
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		content, ok := readTrimmedFile(p)
		if !ok {
			continue
		}
		out := map[string]any{}
		for _, line := range strings.Split(content, "\n") {
			k, v, has := strings.Cut(line, "=")
			if !has {
				continue
			}
			k = strings.TrimSpace(k)
			if k != "ID" && k != "VERSION_ID" && k != "BUILD_ID" {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if v != "" {
				out[k] = v
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func parseLinuxEnvCPUInfo(content string) (model any, flags any) {
	model = parseLinuxCPUModel(content)
	for _, line := range strings.Split(content, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "flags" {
			flags = strings.Fields(v)
			break
		}
	}
	return model, flags
}

// EnvironmentSnapshot returns the Linux runtime environment snapshot matching linux_environment.py.
func EnvironmentSnapshot(ctx context.Context, constants map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var model, flags, total, osRelease, pageSize any
	if constants != nil {
		model = constants["cpu_model"]
		flags = constants["cpu_flags"]
		total = constants["memory_total_bytes"]
		osRelease = constants["os_release"]
		pageSize = constants["page_size_bytes"]
	} else {
		cpuText, _ := readTrimmedFile("/proc/cpuinfo")
		model, flags = parseLinuxEnvCPUInfo(cpuText)
		memText, _ := readTrimmedFile("/proc/meminfo")
		total, _ = parseLinuxMemInfo(memText)
		osRelease = readOSRelease()
		pageSize = int64(os.Getpagesize())
	}

	memText, _ := readTrimmedFile("/proc/meminfo")
	_, available := parseLinuxMemInfo(memText)
	swap := map[string]any{}
	if vmstat, ok := readTrimmedFile("/proc/vmstat"); ok {
		for _, line := range strings.Split(vmstat, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && (fields[0] == "pswpin" || fields[0] == "pswpout") {
				if n, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
					swap[fields[0]] = n
				}
			}
		}
	}
	acSources, acOnline := readLinuxPowerSupply("/sys")
	cpufreq := "/sys/devices/system/cpu/cpu0/cpufreq"
	overrides := map[string]any{
		"cpu_flags":       flags,
		"scaling_driver":  readOptionalNonEmpty(evidence.JoinRaw(cpufreq, "scaling_driver")),
		"cpu_policies":    CPUPolicySnapshot("/sys"),
		"ac_sources":      acSources,
		"ac_online":       acOnline,
		"profile":         readOptionalNonEmpty("/sys/firmware/acpi/platform_profile"),
		"governor":        readOptionalNonEmpty(evidence.JoinRaw(cpufreq, "scaling_governor")),
		"epp":             readOptionalNonEmpty(evidence.JoinRaw(cpufreq, "energy_performance_preference")),
		"swap_pages":      swap,
		"page_size_bytes": pageSize,
		"gpu":             map[string]any{"backend": "not_used", "reason": "cpu_only_scope"},
	}
	return baseEnvironmentSnapshot(constants, "Linux", osRelease, model, total, available, overrides), nil
}
