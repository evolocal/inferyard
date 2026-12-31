package catalog

import (
	"bytes"
	"cmp"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

func optBoolPtr(v any) *bool {
	b, ok := v.(bool)
	if !ok {
		return nil
	}
	return &b
}

func ExtractHardwareProfile(snapshotJSON []byte) HardwareProfile {
	if doc, err := decodeJSONObjectUseNumber(bytes.TrimSpace(snapshotJSON)); err == nil {
		return ExtractHardwareProfileFromMap(doc)
	}
	return HardwareProfile{Platform: "Unknown", Backend: "cpu"}
}

func ExtractHardwareProfileFromMap(doc map[string]any) HardwareProfile {
	hw := unwrapHardwareDoc(doc)
	system, mem, storage := asString(hw["platform"]), asMap(hw["memory"]), asMap(hw["storage"])
	ramTotal := derefInt64(firstBytes(true, hw["memory_total_bytes"], mem["total_bytes"]))
	devices := mapSlice(asMap(hw["gpu"])["devices"])
	backend, vramBytes, gpuLabel, gpuCores, ok := detectAppleMetal(hw, devices, system, ramTotal)
	var freeVRAM *int64
	var computeCap string
	var multiGPU int
	var totalVRAM int64
	appleSilicon := ok || asBool(hw["apple_silicon"])
	if !ok {
		backend, vramBytes, gpuLabel, freeVRAM, computeCap, multiGPU, totalVRAM = detectDiscreteGPU(devices)
	}
	cpuModel := strings.TrimSpace(asString(hw["cpu_model"]))
	cpuFeats := asMap(hw["cpu_features"])
	var logicalCPUs int
	if n := optInt64(hw["logical_cpus"]); n != nil && *n > 0 {
		logicalCPUs = int(*n)
	}
	if multiGPU <= 1 {
		multiGPU, totalVRAM = 0, 0
	}
	return HardwareProfile{
		cpuLabel: cpuModel, CPUModel: cpuModel, LogicalCPUs: logicalCPUs,
		GPUCores: gpuCores, ComputeCapability: computeCap,
		AVX2: optBoolPtr(cpuFeats["avx2"]), AVX512: optBoolPtr(cpuFeats["avx512"]),
		AppleSilicon: appleSilicon, MultiGPUCount: multiGPU, TotalVRAMBytes: totalVRAM,
		Platform: cmp.Or(system, "Unknown"), Backend: backend,
		OSVersion:     strings.TrimSpace(asString(hw["os_version"])),
		RAMTotalBytes: ramTotal, RAMAvailableBytes: firstBytes(false, hw["memory_available_bytes"], mem["available_bytes"]),
		VRAMBytes: vramBytes, VRAMAvailableBytes: freeVRAM, GPULabel: gpuLabel,
		DiskFreeBytes: firstNonnegInt(hw["models_disk_free_bytes"], hw["disk_free_bytes"], storage["models_disk_free_bytes"], storage["disk_free_bytes"]),
	}
}

func detectAppleMetal(hw map[string]any, devices []map[string]any, system string, ramTotal int64) (string, int64, string, int, bool) {
	if system != "Darwin" {
		return "", 0, "", 0, false
	}
	name, cores, found := "", 0, false
	for _, onlyMetal := range []bool{true, false} {
		if onlyMetal && !asBool(hw["apple_silicon"]) {
			continue
		}
		for _, dev := range devices {
			if asBool(dev["metal_supported"]) || (!onlyMetal && strings.ToLower(asString(dev["vendor"])) == "apple") {
				name, found = strings.TrimSpace(asString(dev["name"])), true
				if c := optInt64(dev["cores"]); c != nil && *c > 0 {
					cores = int(*c)
				}
				break
			}
		}
		if found {
			break
		}
	}
	if osVer := parseVersion(hw["os_version"], 3); !found || (osVer != nil && slices.Compare(osVer, []int{MinMacOSMetalMajor, MinMacOSMetalMinor}) < 0) {
		return "", 0, "", 0, false
	}
	return "metal", int64(float64(ramTotal) * 0.75), cmp.Or(name, "Apple Silicon"), cores, true
}

const (
	AcceleratorUnified     = "unified"
	AcceleratorDiscreteGPU = "discrete_gpu"
	AcceleratorCPU         = "cpu"
)

type DeviceCapability struct {
	Platform                 string
	Backend                  string
	AcceleratorKind          string
	AppleSiliconGen          int
	AppleChipTier            string
	UsableMemGB              float64
	HostRAMGB                float64
	VRAMGB                   float64
	BandwidthGBs             float64
	InteractiveSpeedFloorTPS float64
	TargetQuantBits          float64
	LogicalCPUs              int
	GPUCores                 int
	MultiGPUCount            int
	HasAVX2                  bool
	HasAVX512                bool
	Known                    bool
}

type bandwidthPattern struct {
	needle string
	bw     float64
}

var (
	reAppleChipTier = regexp.MustCompile(`(?i)\bapple\s+m(\d+)(?:\s+(pro|max|ultra))?\b`)
	reMemSizeGB     = regexp.MustCompile(`(?i)\b(\d+(?:\.\d+)?)\s*(?:gb|gib)\b`)

	nvidiaBandwidthTable = []bandwidthPattern{
		{"b200", 8000},
		{"h200", 4800},
		{"h100", 3350},
		{"a100", 1935},
		{"rtx 5090 laptop", 896},
		{"rtx 5090", 1792},
		{"rtx 5080 laptop", 672},
		{"rtx 5080", 960},
		{"rtx 5070 ti", 896},
		{"rtx 5070", 672},
		{"rtx 5060", 448},
		{"rtx 6000 ada", 960},
		{"rtx 6000", 960},
		{"l40s", 864},
		{"l40", 864},
		{"a6000", 768},
		{"rtx 4090 laptop", 576},
		{"rtx 4090 d", 1008},
		{"rtx 4090", 1008},
		{"rtx 4080 super", 736},
		{"rtx 4080 laptop", 432},
		{"rtx 4080", 717},
		{"rtx 4070 ti super", 672},
		{"rtx 4070 ti", 504},
		{"rtx 4070 super", 504},
		{"rtx 4070 laptop", 256},
		{"rtx 4070", 504},
		{"rtx 4060 ti", 288},
		{"rtx 4060 laptop", 256},
		{"rtx 4060", 272},
		{"rtx 4050", 192},
		{"rtx 3090 ti", 1008},
		{"rtx 3090", 936},
		{"rtx 3080 ti", 912},
		{"rtx 3080 laptop", 448},
		{"rtx 3080", 760},
		{"rtx 3070 ti", 608},
		{"rtx 3070", 448},
		{"rtx 3060 ti", 448},
		{"rtx 3060 laptop", 336},
		{"rtx 3060", 360},
		{"rtx 3050", 224},
		{"rtx 2080 ti", 616},
		{"rtx 2080", 448},
		{"rtx 2070", 448},
		{"rtx 2060", 336},
		{"a40", 696},
		{"a10g", 600},
		{"a10", 600},
		{"l4", 300},
		{"t4", 300},
	}

	amdBandwidthTable = []bandwidthPattern{
		{"mi300", 5300},
		{"mi250", 3276},
		{"rx 9070 xt", 640},
		{"rx 9070", 640},
		{"rx 7900 xtx", 960},
		{"rx 7900 xt", 800},
		{"rx 7900 gre", 576},
		{"rx 7800 xt", 624},
		{"rx 7700 xt", 432},
		{"rx 7600", 288},
		{"rx 6950 xt", 576},
		{"rx 6900 xt", 512},
		{"rx 6800", 512},
		{"rx 6700", 384},
		{"ryzen ai max", 256},
		{"strix halo", 256},
	}
)

func (hw HardwareProfile) HasCapacity() bool {
	return hw.RAMTotalBytes > 0 || hw.VRAMBytes > 0
}

func parseAppleChipIdentity(label string) (gen int, tier string) {
	m := reAppleChipTier.FindStringSubmatch(strings.TrimSpace(label))
	if len(m) < 2 {
		return 0, ""
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, ""
	}
	tier = strings.ToLower(strings.TrimSpace(m[2]))
	if tier == "" {
		tier = "base"
	}
	return n, tier
}

func estimateAppleSiliconBandwidth(gen int, tier string, gpuCores int, ramGB float64) float64 {
	if tier == "" {
		switch {
		case gpuCores >= 60 || ramGB >= 128:
			tier = "ultra"
		case gpuCores >= 30 || ramGB >= 48:
			tier = "max"
		case gpuCores >= 14 || ramGB >= 24:
			tier = "pro"
		default:
			tier = "base"
		}
	}
	switch tier {
	case "ultra":
		if gen >= 4 {
			return 960
		}
		return 800
	case "max":
		switch {
		case gen >= 5:
			return 614
		case gen == 4:
			return 546
		case gen == 3:
			return 400
		default:
			return 400
		}
	case "pro":
		switch {
		case gen >= 5:
			return 307
		case gen == 4:
			return 273
		case gen == 3:
			return 150
		default:
			return 200
		}
	default:
		switch {
		case gen >= 5:
			return 153
		case gen == 4:
			return 120
		case gen >= 2:
			return 100
		default:
			return 68
		}
	}
}

func lookupBandwidthTable(label string, table []bandwidthPattern) (float64, bool) {
	lower := strings.ToLower(strings.TrimSpace(label))
	if lower == "" {
		return 0, false
	}
	for _, entry := range table {
		if strings.Contains(lower, entry.needle) {
			return entry.bw, true
		}
	}
	return 0, false
}

func estimateDiscreteGPUBandwidth(backend, label string, vramGB float64) float64 {
	switch backend {
	case "cuda":
		if bw, ok := lookupBandwidthTable(label, nvidiaBandwidthTable); ok {
			return bw
		}
	case "hip", "rocm":
		if bw, ok := lookupBandwidthTable(label, amdBandwidthTable); ok {
			return bw
		}
	}
	switch {
	case vramGB >= 72:
		return 2000
	case vramGB >= 40:
		return 960
	case vramGB >= 30:
		return 1400
	case vramGB >= 20:
		return 900
	case vramGB >= 14:
		return 640
	case vramGB >= 10:
		return 420
	case vramGB >= 7:
		return 260
	default:
		return 180
	}
}

func hasLowPowerCPUToken(tokens []string) bool {
	for _, tok := range tokens {
		if len(tok) >= 4 && tok[len(tok)-1] == 'u' && tok[0] >= '0' && tok[0] <= '9' {
			return true
		}
	}
	return false
}

func estimateCPUBandwidth(cpuLabel string, logicalCPUs int, ramGB float64, hasAVX512 bool) float64 {
	tokens := normalizeDeviceTokens(cpuLabel)
	lower := strings.Join(tokens, " ")
	base := 55.0
	switch {
	case strings.Contains(lower, "epyc") || strings.Contains(lower, "threadripper") || strings.Contains(lower, "xeon"):
		base = 170.0
	case strings.Contains(lower, "ryzen 9") || strings.Contains(lower, "core i9") || strings.Contains(lower, "ultra 9"):
		base = 92.0
	case strings.Contains(lower, "ryzen 7") || strings.Contains(lower, "core i7") || strings.Contains(lower, "ultra 7"):
		if hasLowPowerCPUToken(tokens) {
			base = 48.0
		} else {
			base = 76.0
		}
	case strings.Contains(lower, "ryzen 5") || strings.Contains(lower, "core i5") || strings.Contains(lower, "ultra 5"):
		base = 60.0
	case strings.Contains(lower, "apple m"):
		gen, tier := parseAppleChipIdentity(cpuLabel)
		base = estimateAppleSiliconBandwidth(gen, tier, 0, ramGB) * 0.65
	default:
		switch {
		case logicalCPUs >= 48 || ramGB >= 128:
			base = 160.0
		case logicalCPUs >= 24 || ramGB >= 64:
			base = 105.0
		case logicalCPUs >= 12:
			base = 72.0
		default:
			base = 50.0
		}
	}
	if logicalCPUs >= 32 && base < 110 {
		base = 110
	} else if logicalCPUs > 0 && logicalCPUs <= 8 && base > 55 {
		base = 55
	}
	if hasAVX512 {
		base *= 1.15
	}
	return base
}

func targetQuantBitsForCap(usableMemGB float64) float64 {
	switch {
	case usableMemGB >= 120:
		return 8.0
	case usableMemGB >= 64:
		return 6.5
	case usableMemGB >= 32:
		return 4.5
	case usableMemGB >= 16:
		return 4.2
	default:
		return 3.5
	}
}

func DeriveDeviceCapability(hw HardwareProfile) DeviceCapability {
	backend := cmp.Or(strings.ToLower(strings.TrimSpace(hw.Backend)), "cpu")
	if backend == "rocm" {
		backend = "hip"
	}
	ramGB := float64(hw.RAMTotalBytes) / float64(GiB)
	vramGB := float64(hw.VRAMBytes) / float64(GiB)
	cpuLabel := cmp.Or(strings.TrimSpace(hw.CPUModel), strings.TrimSpace(hw.cpuLabel))
	gpuLabel := strings.TrimSpace(hw.GPULabel)
	known := hw.HasCapacity()

	capInfo := DeviceCapability{
		Platform:      hw.Platform,
		Backend:       backend,
		HostRAMGB:     ramGB,
		VRAMGB:        vramGB,
		LogicalCPUs:   hw.LogicalCPUs,
		GPUCores:      hw.GPUCores,
		MultiGPUCount: hw.MultiGPUCount,
		HasAVX2:       hw.AVX2 != nil && *hw.AVX2,
		HasAVX512:     hw.AVX512 != nil && *hw.AVX512,
		Known:         known,
	}

	switch {
	case backend == "metal":
		capInfo.AcceleratorKind = AcceleratorUnified
		usable := ramGB * HostMemoryFraction
		if usable <= 0 {
			usable = vramGB
		}
		capInfo.UsableMemGB = usable
		chipLabel := cmp.Or(gpuLabel, cpuLabel)
		gen, tier := parseAppleChipIdentity(chipLabel)
		capInfo.AppleSiliconGen, capInfo.AppleChipTier = gen, tier
		capInfo.BandwidthGBs = estimateAppleSiliconBandwidth(gen, tier, hw.GPUCores, ramGB)
		if capInfo.BandwidthGBs <= 130 {
			capInfo.InteractiveSpeedFloorTPS = 14.0
		} else {
			capInfo.InteractiveSpeedFloorTPS = float64(DefaultSpeedFloorTPS)
		}
	case (backend == "cuda" || backend == "hip") && vramGB > 0:
		capInfo.AcceleratorKind = AcceleratorDiscreteGPU
		capInfo.UsableMemGB = vramGB * GPUMemoryFraction
		capInfo.BandwidthGBs = estimateDiscreteGPUBandwidth(backend, gpuLabel, vramGB)
		capInfo.InteractiveSpeedFloorTPS = float64(DefaultSpeedFloorTPS)
	default:
		capInfo.AcceleratorKind = AcceleratorCPU
		capInfo.UsableMemGB = ramGB * HostMemoryFraction
		capInfo.BandwidthGBs = estimateCPUBandwidth(cpuLabel, hw.LogicalCPUs, ramGB, capInfo.HasAVX512)
		if hw.LogicalCPUs >= 16 || capInfo.BandwidthGBs >= 100 {
			capInfo.InteractiveSpeedFloorTPS = 8.0
		} else {
			capInfo.InteractiveSpeedFloorTPS = 5.0
		}
	}

	capInfo.TargetQuantBits = targetQuantBitsForCap(capInfo.UsableMemGB)
	return capInfo
}

func EstimateReferenceBandwidthGBs(hardwareLabel string, backends []string) float64 {
	label := strings.TrimSpace(hardwareLabel)
	if label == "" {
		return 0
	}
	lower := strings.ToLower(label)
	var parsedGB float64
	if m := reMemSizeGB.FindStringSubmatch(lower); len(m) >= 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v > 0 && !math.IsNaN(v) {
			parsedGB = v
		}
	}
	if gen, tier := parseAppleChipIdentity(label); gen > 0 {
		return estimateAppleSiliconBandwidth(gen, tier, 0, parsedGB)
	}
	if bw, ok := lookupBandwidthTable(label, nvidiaBandwidthTable); ok {
		return bw
	}
	if bw, ok := lookupBandwidthTable(label, amdBandwidthTable); ok {
		return bw
	}
	for _, b := range backends {
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "metal":
			return estimateAppleSiliconBandwidth(3, "", 0, parsedGB)
		case "cuda":
			return estimateDiscreteGPUBandwidth("cuda", label, parsedGB)
		case "hip", "rocm":
			return estimateDiscreteGPUBandwidth("hip", label, parsedGB)
		}
	}
	return estimateCPUBandwidth(label, 0, parsedGB, false)
}
