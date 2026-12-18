package analysis

import (
	"fmt"
	"strings"
)

// EnvironmentGPUSummary extracts a concise human-readable GPU summary from an
// environment snapshot's "gpu" field (either a legacy string or a structured
// snapshot map containing backend/status/devices). Returns "" when no active
// GPU was observed.
func EnvironmentGPUSummary(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		return summarizeEnvironmentGPUMap(v)
	default:
		return ""
	}
}

func summarizeEnvironmentGPUMap(m map[string]any) string {
	switch strings.ToLower(strings.TrimSpace(asString(m["backend"]))) {
	case "not_observed", "not_used", "none":
		return ""
	}
	if status := strings.ToLower(strings.TrimSpace(asString(m["status"]))); status != "" && status != "observed" {
		return ""
	}
	devices := asMapSlice(m["devices"])
	names := make([]string, 0, len(devices))
	for _, dev := range devices {
		if name := extractGPUDeviceName(dev); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		if _, hasDevices := m["devices"]; !hasDevices {
			return extractGPUDeviceName(m)
		}
		return ""
	}
	return formatGPUDeviceList(names)
}

func extractGPUDeviceName(m map[string]any) string {
	for _, key := range []string{"name", "model", "chipset"} {
		if name := strings.TrimSpace(asString(m[key])); name != "" {
			return name
		}
	}
	return ""
}

func formatGPUDeviceList(names []string) string {
	type gpuEntry struct {
		name  string
		count int
	}
	entries := make([]gpuEntry, 0, len(names))
	indexByKey := make(map[string]int, len(names))
	for _, name := range names {
		key := strings.ToLower(name)
		if idx, exists := indexByKey[key]; exists {
			entries[idx].count++
			continue
		}
		indexByKey[key] = len(entries)
		entries = append(entries, gpuEntry{name: name, count: 1})
	}
	parts := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.count > 1 {
			parts = append(parts, fmt.Sprintf("%dx %s", entry.count, entry.name))
		} else {
			parts = append(parts, entry.name)
		}
	}
	return strings.Join(parts, " + ")
}
