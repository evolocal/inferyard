package platforms

import (
	"slices"
	"strings"
)

const (
	pcRAMTolerance        int64   = 3 * GIB / 2 // 1.5 GiB
	vramTierTolerance     int64   = 512 * MIB
	polyRAMBesideGB       float64 = 10.0
	polyRAMToleranceGB    float64 = 4.0
	gibToGB               float64 = 1.073741824
	macGPUShare           float64 = 0.75
	macResidentLeaveShare float64 = 0.30
	macBigRAMBytes        int64   = 64 * GIB
)

var ninferNameTags = []string{"rtx 20", "rtx 30", "rtx 40", "rtx 50", "gtx 16"}

func stringSliceContains(items []string, target string) bool {
	for _, s := range items {
		if s == target {
			return true
		}
	}
	return false
}

func platformSupportsBackend(platformsVal any, system, backend string) (hasPlatforms bool, supported bool) {
	switch p := platformsVal.(type) {
	case map[string][]string:
		return true, stringSliceContains(p[system], backend)
	case map[string]any:
		return true, stringSliceContains(asStringSlice(p[system]), backend)
	default:
		return false, true
	}
}

func supportsNinfer(dev map[string]any) bool {
	if dev["vendor"] != nil && !strings.EqualFold(asString(dev["vendor"]), "nvidia") {
		return false
	}
	if capVer := parseVersion(dev["compute_capability"], 3); capVer != nil {
		return len(capVer) >= 2 && compareVersionTuple(capVer[:2], MinNVIDIACompute) >= 0
	}
	name := strings.ToLower(asString(dev["name"]))
	return slices.ContainsFunc(ninferNameTags, func(tag string) bool { return strings.Contains(name, tag) })
}

func ninferGPU(hardware map[string]any) map[string]any {
	if asString(hardware["platform"]) != "Windows" {
		return nil
	}
	var bestDev map[string]any
	var bestVRAM int64
	for _, dev := range asMapSlice(asMap(hardware["gpu"])["devices"]) {
		if !supportsNinfer(dev) {
			continue
		}
		vram, _ := validBytes(dev["memory_total_bytes"])
		if vram > bestVRAM {
			bestVRAM = vram
			bestDev = dev
		}
	}
	if bestDev == nil {
		return nil
	}
	return NVIDIAGPUSummary(bestDev, &bestVRAM)
}

func effectiveDisk(hardware map[string]any) (*int64, []string) {
	if rawModelsDisk, exists := hardware["models_disk_free_bytes"]; exists {
		if n, ok := validBytes(rawModelsDisk); ok {
			return &n, []string{}
		}
		if reason := asString(asMap(hardware["missing"])["models_disk_free_bytes"]); reason != "" {
			return nil, []string{reason}
		}
		return nil, []string{}
	}
	if n, ok := validBytes(hardware["disk_free_bytes"]); ok {
		return &n, []string{}
	}
	return nil, []string{}
}

func macMetalBudgetBytes(ramTotal int64) int64 {
	ws := int64(float64(ramTotal) * macGPUShare)
	if ramTotal >= macBigRAMBytes {
		return min(ws, int64(float64(ramTotal)*(1.0-macResidentLeaveShare)))
	}
	return ws
}

func polyRAMNeedGB(model map[string]any, vramBytes *int64) float64 {
	var vramGiB float64
	if vramBytes != nil {
		vramGiB = float64(*vramBytes) / float64(GIB)
	}
	besideGiB := asFloat64Default(model["vram_beside_gib"], 12.0)
	arenaGB := float64(asInt64Default(model["arena_bytes"], 0)) / 1e9
	return arenaGB - min(arenaGB, max(0.0, vramGiB-besideGiB)*gibToGB) + polyRAMBesideGB
}

func estimatedRAMBytes(model map[string]any, backend string, vramBytes *int64) int64 {
	if backend == "metal" {
		return asInt64Default(model["mac_resident_bytes"], 0)
	}
	if asString(model["engine_core"]) == "strata" {
		return asInt64Default(model["ram_needed_bytes"], 0)
	}
	return int64(polyRAMNeedGB(model, vramBytes) * 1e9)
}
