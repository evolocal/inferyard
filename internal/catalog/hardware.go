package catalog

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var versionPartRE = regexp.MustCompile(`\d+`)

// ExtractHardwareProfile parses a raw hardware JSON, device snapshot, or CLI envelope
// into the normalized HardwareProfile matching fit.py:_extract_hardware_profile.
func ExtractHardwareProfile(snapshotJSON []byte) HardwareProfile {
	trimmed := bytes.TrimSpace(snapshotJSON)
	if len(trimmed) == 0 {
		return HardwareProfile{Platform: "Unknown", Backend: "cpu"}
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return HardwareProfile{Platform: "Unknown", Backend: "cpu"}
	}
	return ExtractHardwareProfileFromMap(doc)
}

// ExtractHardwareProfileFromMap normalizes a decoded hardware/device snapshot map.
func ExtractHardwareProfileFromMap(doc map[string]any) HardwareProfile {
	hw := unwrapHardwareDoc(doc)
	system := asString(hw["platform"])
	mem, storage := asMap(hw["memory"]), asMap(hw["storage"])
	ramTotal := firstPosValidBytes(hw["memory_total_bytes"], mem["total_bytes"])
	ramAvail := extractRAMAvailable(hw["memory_available_bytes"], mem["available_bytes"])
	diskFree := firstNonnegInt(
		hw["models_disk_free_bytes"], hw["disk_free_bytes"],
		storage["models_disk_free_bytes"], storage["disk_free_bytes"],
	)
	devices := mapSlice(asMap(hw["gpu"])["devices"])
	backend, vramBytes, gpuLabel, ok := detectAppleMetal(hw, devices, system, ramTotal)
	var freeVRAM *int64
	if !ok {
		backend, vramBytes, gpuLabel, freeVRAM = detectDiscreteGPU(devices)
	}
	platform := system
	if platform == "" {
		platform = "Unknown"
	}
	return HardwareProfile{
		cpuLabel:           asString(hw["cpu_model"]),
		Platform:           platform,
		Backend:            backend,
		RAMTotalBytes:      ramTotal,
		RAMAvailableBytes:  ramAvail,
		VRAMBytes:          vramBytes,
		VRAMAvailableBytes: freeVRAM,
		DiskFreeBytes:      diskFree,
		GPULabel:           gpuLabel,
	}
}

func unwrapHardwareDoc(doc map[string]any) map[string]any {
	if hw := asMap(doc["hardware"]); len(hw) > 0 {
		return hw
	}
	if details := asMap(doc["details"]); len(details) > 0 {
		if hw := asMap(details["hardware"]); len(hw) > 0 {
			return hw
		}
	}
	return doc
}

func parseVersion(raw any, limit int) []int {
	s, ok := raw.(string)
	if !ok {
		return nil
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil
	}
	matches := versionPartRE.FindAllString(trimmed, limit)
	if len(matches) == 0 {
		return nil
	}
	out := make([]int, 0, len(matches))
	for _, part := range matches {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

func compareVersionTuple(a, b []int) int {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

func isEligibleNVIDIA(dev map[string]any) bool {
	capVer := parseVersion(dev["compute_capability"], 3)
	if capVer == nil {
		return true
	}
	return len(capVer) >= 2 && compareVersionTuple(capVer[:2], []int{MinNVIDIAComputeMajor, MinNVIDIAComputeMinor}) >= 0
}

func appleMetalGPUName(hw map[string]any, devices []map[string]any) (string, bool) {
	if asBool(hw["apple_silicon"]) {
		for _, dev := range devices {
			if asBool(dev["metal_supported"]) {
				return asString(dev["name"]), true
			}
		}
	}
	for _, dev := range devices {
		if strings.ToLower(asString(dev["vendor"])) == "apple" || asBool(dev["metal_supported"]) {
			return asString(dev["name"]), true
		}
	}
	return "", false
}

func detectAppleMetal(hw map[string]any, devices []map[string]any, system string, ramTotal int64) (string, int64, string, bool) {
	if system != "Darwin" {
		return "", 0, "", false
	}
	name, found := appleMetalGPUName(hw, devices)
	osVer := parseVersion(hw["os_version"], 3)
	if !found || (osVer != nil && compareVersionTuple(osVer, []int{MinMacOSMetalMajor, MinMacOSMetalMinor}) < 0) {
		return "", 0, "", false
	}
	if name == "" {
		name = "Apple Silicon"
	}
	return "metal", int64(float64(ramTotal) * 0.75), name, true
}

func detectDiscreteGPU(devices []map[string]any) (string, int64, string, *int64) {
	var free *int64
	backend, vramBytes, gpuLabel := "cpu", int64(0), ""
	for _, dev := range devices {
		vram, ok := validBytes(dev["memory_total_bytes"])
		if !ok || vram <= 0 || vram <= vramBytes {
			continue
		}
		vendor := strings.ToLower(asString(dev["vendor"]))
		if vendor == "nvidia" && isEligibleNVIDIA(dev) {
			name := asString(dev["name"])
			if name == "" {
				name = "NVIDIA GPU"
			}
			backend, vramBytes, gpuLabel = "cuda", vram, name
			free = firstNonnegInt(dev["memory_free_bytes"])
		} else if vendor == "amd" && backend != "cuda" {
			name := asString(dev["name"])
			if name == "" {
				name = "AMD GPU"
			}
			backend, vramBytes, gpuLabel = "hip", vram, name
			free = firstNonnegInt(dev["memory_free_bytes"])
		}
	}
	return backend, vramBytes, gpuLabel, free
}

func validBytes(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil && n >= 0
	case int64:
		return x, x >= 0
	case int:
		return int64(x), x >= 0
	case float64:
		if x >= 0 && !math.IsInf(x, 0) && !math.IsNaN(x) && math.Trunc(x) == x {
			return int64(x), true
		}
	}
	return 0, false
}

func firstPosValidBytes(values ...any) int64 {
	for _, v := range values {
		if n, ok := validBytes(v); ok && n > 0 {
			return n
		}
	}
	return 0
}

func extractRAMAvailable(primary, secondary any) *int64 {
	if n, ok := validBytes(primary); ok {
		return &n
	}
	if n, ok := validBytes(secondary); ok {
		return &n
	}
	return nil
}

func nonnegFloat(f float64) (int64, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return int64(f), true
}

func nonnegJSONNumber(raw json.Number) (int64, bool) {
	if n, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		return n, n >= 0
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		return 0, false
	}
	return nonnegFloat(f)
}

func nonnegInt(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		return nonnegJSONNumber(x)
	case int64:
		return x, x >= 0
	case int:
		return int64(x), x >= 0
	case float64:
		return nonnegFloat(x)
	}
	return 0, false
}

func firstNonnegInt(values ...any) *int64 {
	for _, v := range values {
		if n, ok := nonnegInt(v); ok {
			return &n
		}
	}
	return nil
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func mapSlice(v any) []map[string]any {
	if rows, ok := v.([]map[string]any); ok {
		return rows
	}
	raw, _ := v.([]any)
	if len(raw) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}
