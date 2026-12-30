package analysis

import (
	"slices"
	"strings"
)

const (
	ExternalCPUWindowsPDHSource    = "windows.pdh.host_minus_bound_pid.v1"
	ExternalCPUWindowsPsutilSource = "windows.psutil.host_minus_bound_pid.v1"
)

var (
	WindowsFields              = []string{"platform", "ac_online", "kernel", "architecture", "cpu_model", "logical_cpus", "memory_total_bytes"}
	windowsOptionalPowerFields = []string{"power_profile", "power_plan", "profile"}
)

func isWindowsPlatformSnapshot(snapshots []dict) bool {
	return slices.ContainsFunc(snapshots, func(s dict) bool { return strings.EqualFold(asString(s["platform"]), "windows") })
}

func isWindowsExternalCPUSource(source string) bool {
	return source == ExternalCPUWindowsPDHSource || source == ExternalCPUWindowsPsutilSource
}

func isKnownExternalCPUSource(source string) bool {
	return strIn(source, ExternalCPULinuxSource, ExternalCPUMacOSSource, ExternalCPUWindowsPDHSource, ExternalCPUWindowsPsutilSource)
}

func validExternalCPUHostLen(source string, n int) bool {
	switch {
	case source == ExternalCPUMacOSSource:
		return n == 4
	case isWindowsExternalCPUSource(source):
		return n == 3 || n == 4
	default:
		return n == 8
	}
}

func minExternalCPUTicksFor(source string, hz int64) int64 {
	if source == ExternalCPUMacOSSource {
		return minMacOSExternalCPUTicks
	}
	if isWindowsExternalCPUSource(source) {
		if hz >= 1000 {
			return hz / 10
		}
		return minExternalCPUTicks
	}
	return minExternalCPUTicks
}

func extCPUBusyTicks(a, b externalCPUSample, source string, total int64) int64 {
	if source == ExternalCPUMacOSSource {
		return total - (b.host[3] - a.host[3])
	}
	if isWindowsExternalCPUSource(source) {
		idleIdx := len(b.host) - 1
		return total - (b.host[idleIdx] - a.host[idleIdx])
	}
	return total - (b.host[3] - a.host[3]) - (b.host[4] - a.host[4])
}

func extCPUSourceLimitation(source string) string {
	switch {
	case source == ExternalCPUMacOSSource:
		return "darwin_user_nice_system_idle_seconds_converted_to_microseconds"
	case isWindowsExternalCPUSource(source):
		return "windows_host_busy_minus_bound_pid_idle_excluded"
	default:
		return "iowait_excluded_guest_not_double_counted"
	}
}

func isWindowsPlaceholderValue(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	if !ok {
		return false
	}
	t := strings.ToLower(strings.TrimSpace(s))
	return t == "" || t == "unknown" || t == "unavailable"
}

func hasActiveWindowsPowerField(f string, snapshots []dict, conditions dict) bool {
	if !isWindowsPlaceholderValue(conditions[f]) {
		return true
	}
	return slices.ContainsFunc(snapshots, func(s dict) bool { return !isWindowsPlaceholderValue(s[f]) })
}

func environmentFieldsForPlatform(isDarwin, isWindows bool, snapshots []dict, conditions dict) []string {
	if isDarwin {
		return MacOSFields
	}
	if !isWindows {
		return LinuxFields
	}
	fields := append(make([]string, 0, len(WindowsFields)+len(windowsOptionalPowerFields)), WindowsFields...)
	for _, f := range windowsOptionalPowerFields {
		if hasActiveWindowsPowerField(f, snapshots, conditions) {
			fields = append(fields, f)
		}
	}
	return fields
}

func hasAnySwapPages(snapshots []dict) bool {
	return slices.ContainsFunc(snapshots, func(s dict) bool { return len(asMap(s["swap_pages"])) > 0 })
}

func assessDarwinPowerPolicies(snapshots []dict, conditions dict) dict {
	polSnaps := mapSlice(snapshots, func(s dict) any { return s["macos_power_policy"] })
	ps, frozen := strSet{}, conditions["macos_power_policy"]
	ps.addIf(!ValidPowerPolicy(frozen), "macos_power_policy_not_frozen")
	for i, val := range polSnaps {
		valid := ValidPowerPolicy(val)
		ps.addConds(
			condTag{!valid, "macos_power_policy_unavailable"},
			condTag{valid && !deepEqualJSON(val, frozen), "macos_power_policy_frozen_mismatch"},
			condTag{i > 0 && !deepEqualJSON(val, polSnaps[0]), "macos_power_policy_changed"},
		)
	}
	pr := ps.sorted()
	return dict{"complete_and_stable": len(polSnaps) > 0 && len(pr) == 0, "reasons": pr, "snapshot_count": len(polSnaps)}
}

func assessWindowsPowerPolicies(snapshots []dict, conditions dict) dict {
	ps := strSet{}
	for i, s := range snapshots {
		val, ok := s["ac_online"].(bool)
		ps.addConds(
			condTag{!ok, "windows_power_policy_unavailable"},
			condTag{ok && i > 0 && !deepEqualJSON(val, snapshots[0]["ac_online"]), "windows_power_policy_changed"},
		)
		if cv, exists := conditions["ac_online"]; exists {
			ps.addIf(ok && !deepEqualJSON(val, cv), "windows_power_policy_frozen_mismatch")
		}
	}
	for _, f := range windowsOptionalPowerFields {
		if !hasActiveWindowsPowerField(f, snapshots, conditions) {
			continue
		}
		cv := conditions[f]
		hasFrozen := !isWindowsPlaceholderValue(cv)
		for i, s := range snapshots {
			val := s[f]
			missing := isWindowsPlaceholderValue(val)
			ps.addConds(
				condTag{missing, "windows_power_policy_unavailable:" + f},
				condTag{!missing && i > 0 && !deepEqualJSON(val, snapshots[0][f]), "windows_power_policy_changed:" + f},
				condTag{hasFrozen && !missing && !deepEqualJSON(val, cv), "windows_power_policy_frozen_mismatch:" + f},
			)
		}
	}
	pr := ps.sorted()
	return dict{"complete_and_stable": len(snapshots) > 0 && len(pr) == 0, "reasons": pr, "snapshot_count": len(snapshots)}
}
