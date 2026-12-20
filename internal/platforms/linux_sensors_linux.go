//go:build linux

package platforms

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"inferyard/internal/evidence"
)

type linuxSensorSpec struct {
	pattern        string
	metric         string
	unit           string
	scale          float64
	semantics      string
	identityFields []string
}

var (
	linuxSensorSpecs = []linuxSensorSpec{
		{"class/thermal/thermal_zone*/temp", "temperature", "celsius", 0.001, "thermal_zone_reported", []string{"type"}},
		{"devices/system/cpu/cpufreq/policy*/cpuinfo_cur_freq", "frequency", "Hz", 1000, "hardware_reported", []string{"scaling_driver", "related_cpus"}},
		{"devices/system/cpu/cpufreq/policy*/scaling_cur_freq", "frequency", "Hz", 1000, "requested_or_driver_reported", []string{"scaling_driver", "related_cpus"}},
	}
	linuxSensorLimitations = []string{
		"no_throttling_inference",
		"no_cross_sensor_aggregation",
		"hwmon_driver_units_not_verified",
	}
)

// LinuxSensors reads identity-bound thermal-zone and CPUFreq sysfs sensors (linux-sensors.v2).
type LinuxSensors struct {
	root    string
	sources []map[string]any
	issues  []map[string]any
	lost    map[string]bool
}

// NewLinuxSensors discovers thermal_zone and cpufreq sensors under sysRoot.
func NewLinuxSensors(sysRoot string, limit int) *LinuxSensors {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	if limit < 1 {
		limit = 256
	}
	resolvedRoot, err := evidence.ResolvePath(sysRoot)
	if err != nil {
		resolvedRoot = sysRoot
	}
	ls := &LinuxSensors{
		root:    resolvedRoot,
		sources: []map[string]any{},
		issues:  []map[string]any{},
		lost:    map[string]bool{},
	}
	for _, spec := range linuxSensorSpecs {
		matches, _ := filepath.Glob(evidence.JoinRaw(resolvedRoot, spec.pattern))
		sort.Strings(matches)
		for _, path := range matches {
			if len(ls.sources) >= limit {
				ls.issues = append(ls.issues, map[string]any{"reason": "discovery_limit_reached", "pattern": spec.pattern})
				break
			}
			rel, rErr := filepath.Rel(resolvedRoot, path)
			if rErr != nil {
				continue
			}
			src := map[string]any{
				"source":          filepath.ToSlash(rel),
				"metric_name":     spec.metric,
				"unit":            spec.unit,
				"scale":           spec.scale,
				"semantics":       spec.semantics,
				"identity_fields": append([]string(nil), spec.identityFields...),
				"identity":        nil,
				"missing_reason":  nil,
			}
			ident, iErr := ls.identity(path, spec.identityFields)
			if iErr != nil {
				src["missing_reason"] = classifyLinuxSensorErr(iErr)
			} else {
				src["identity"] = ident
			}
			ls.sources = append(ls.sources, src)
		}
	}
	sort.Slice(ls.sources, func(i, j int) bool {
		return asString(ls.sources[i]["source"]) < asString(ls.sources[j]["source"])
	})
	return ls
}

func (ls *LinuxSensors) safePath(path string) (string, error) {
	resolved, err := evidence.ResolvePathStrict(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(ls.root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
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
	val := strings.TrimSpace(string(buf[:n]))
	if val == "" || len(val) > 4096 {
		return "", errors.New("invalid_sensor_attribute")
	}
	return val, nil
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
	attrs := map[string]any{}
	parent := filepath.Dir(path)
	for _, field := range fields {
		v, err := ls.readAttr(evidence.JoinRaw(parent, field))
		if err != nil {
			return nil, err
		}
		attrs[field] = v
	}
	return map[string]any{
		"path":       filepath.ToSlash(rel),
		"inode":      int64(st.Ino),
		"device":     int64(st.Dev),
		"attributes": attrs,
	}, nil
}

func sameLinuxIdentity(a, b map[string]any) bool {
	if a == nil || b == nil {
		return false
	}
	if a["path"] != b["path"] || a["inode"] != b["inode"] || a["device"] != b["device"] {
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
	msg := err.Error()
	switch msg {
	case "source_outside_sysfs", "invalid_sensor_attribute", "source_changed", "invalid_sensor_value":
		return msg
	default:
		return "source_unavailable"
	}
}

// Metadata returns Linux sensor discovery metadata matching sensors_linux.py.
func (ls *LinuxSensors) Metadata() map[string]any {
	hasTemp, hasFreq := false, false
	for _, s := range ls.sources {
		switch asString(s["metric_name"]) {
		case "temperature":
			hasTemp = true
		case "frequency":
			hasFreq = true
		}
	}
	missing := []string{}
	if !hasTemp {
		missing = append(missing, "temperature")
	}
	if !hasFreq {
		missing = append(missing, "frequency")
	}
	return map[string]any{
		"sources":          ls.sources,
		"discovery_issues": ls.issues,
		"limitations":      append([]string(nil), linuxSensorLimitations...),
		"missing_metrics":  missing,
	}
}

// Collect samples all discovered Linux sysfs sensors matching sensors_linux.py.
func (ls *LinuxSensors) Collect(phase any, requestID any) []map[string]any {
	samples := make([]map[string]any, 0, len(ls.sources))
	for _, src := range ls.sources {
		started := time.Now().UnixNano()
		srcName := asString(src["source"])
		metric := asString(src["metric_name"])
		scale := asFloat64Default(src["scale"], 1)
		fields := asStringSlice(src["identity_fields"])
		var rawAny, valAny any
		reasonAny := src["missing_reason"]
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
				rawAny = rawInt
				valAny = float64(rawInt) * scale
			}
			if r := asString(reasonAny); r == "source_changed" || r == "source_unavailable" {
				ls.lost[srcName] = true
			}
		}
		if reasonAny != nil {
			rawAny, valAny = nil, nil
		}
		samples = append(samples, SensorSample(
			"linux-sensors.v2", phase, requestID, metric, srcName,
			asString(src["unit"]), asString(src["semantics"]),
			rawAny, valAny, reasonAny, started, time.Now().UnixNano(),
		))
	}
	return samples
}
