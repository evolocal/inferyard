package community

import (
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type HardwareSpec struct {
	Vendor      string   `json:"vendor"`
	Accelerator string   `json:"accelerator"`
	ChipFamily  string   `json:"chip_family,omitempty"`
	RAMGB       *float64 `json:"ram_gb,omitempty"`
	VRAMGB      *float64 `json:"vram_gb,omitempty"`
}

var (
	hwAppleRe        = regexp.MustCompile(`\b(?:apple|m[1-9](?:[\s-]*(?:pro|max|ultra))?)\b`)
	hwAppleChipRe    = regexp.MustCompile(`\b(m[1-9](?:[\s-]+(?:pro|max|ultra))?)\b`)
	hwNvidiaRe       = regexp.MustCompile(`\b(?:nvidia|rtx|gtx|geforce|tesla|quadro|a100|a6000|h100|h200|l40s?|b200|dgx|jetson)\b`)
	hwNvidiaChip     = regexp.MustCompile(`\b((?:rtx|gtx)\s*\d{3,4}(?:\s*(?:ti|super|laptop|mobile))?|[ahbl]\d{2,3}s?)\b`)
	hwAMDRe          = regexp.MustCompile(`\b(?:amd|radeon|rx\s*\d{3,4}(?:\s*(?:xtx|xt|x|m))?|instinct|mi\d{2,4}x?|ryzen|epyc|strix)\b`)
	hwAMDUnified     = regexp.MustCompile(`\bryzen\s+ai\s+max\b|\bstrix\s+halo\b`)
	hwAMDGPU         = regexp.MustCompile(`\b(?:radeon|rx\s*\d{3,4}(?:\s*(?:xtx|xt|x|m))?|mi\d{2,4}x?|instinct)\b`)
	hwAMDChip        = regexp.MustCompile(`\b((?:rx|mi)\s*\d{3,4}(?:\s*(?:xtx|xt|x|m))?|ryzen\s+ai\s+max\+?\s*\d{3})\b`)
	hwIntelRe        = regexp.MustCompile(`\b(?:intel|core\s*i\d|core\s*ultra|xeon|arc\s*[ab]\d{3}m?)\b`)
	hwIntelGPU       = regexp.MustCompile(`\barc\s*[ab]\d{3}m?\b`)
	hwIntelChip      = regexp.MustCompile(`\b(arc\s*[ab]\d{3}m?)\b`)
	hwRAMRe          = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(g|gb|gib|tb|tib)\s*(?:ram|system\s*ram|memory|unified)\b`)
	hwVRAMRe         = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(g|gb|gib|tb|tib)\s*vram\b`)
	hwStandaloneMem  = regexp.MustCompile(`^\s*(\d+(?:\.\d+)?)\s*(gb|gib|tb|tib)\s*$`)
	hwSizeRe         = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(gb|gib|tb|tib)\b`)
	hwSegmentSplitRe = regexp.MustCompile(`[·+,]`)
	hwSpaceRe        = regexp.MustCompile(`\s+`)
)

func parseMemGB(numText, unit string) *float64 {
	v, err := strconv.ParseFloat(numText, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return nil
	}
	if strings.HasPrefix(strings.ToLower(unit), "t") {
		v *= 1024
	}
	if v > 65536 {
		return nil
	}
	rounded := math.Round(v*10) / 10
	if rounded <= 0 || rounded > 65536 {
		return nil
	}
	return &rounded
}

func titleCaseASCIIWords(s string) string {
	parts := strings.Fields(strings.ReplaceAll(s, "-", " "))
	for i, p := range parts {
		parts[i] = strings.ToUpper(p[:1]) + strings.ToLower(p[1:])
	}
	return strings.Join(parts, " ")
}

func isUnknownHWText(raw string) bool {
	k := NormalizeHardwareClass(raw)
	return k == "" || k == "unknown" || k == "unknown-hardware"
}

func isDiscreteGPUSegment(seg string) bool {
	return hwNvidiaRe.MatchString(seg) || hwAMDGPU.MatchString(seg) || hwIntelGPU.MatchString(seg)
}

func DeriveHardwareSpec(hardwareLabel, hardwareClass string) *HardwareSpec {
	if isUnknownHWText(hardwareLabel) && isUnknownHWText(hardwareClass) {
		return nil
	}
	primary := strings.ToLower(strings.TrimSpace(hardwareLabel))
	if isUnknownHWText(hardwareLabel) {
		primary = strings.ToLower(strings.TrimSpace(hardwareClass))
	}
	combined := strings.ToLower(strings.TrimSpace(hardwareLabel + " " + hardwareClass))

	vendor := "other"
	accelerator := "cpu"
	switch {
	case hwAppleRe.MatchString(combined):
		vendor = "apple"
		accelerator = "unified"
	case hwNvidiaRe.MatchString(combined):
		vendor = "nvidia"
		accelerator = "gpu"
	case hwAMDUnified.MatchString(combined):
		vendor = "amd"
		accelerator = "unified"
	case hwAMDGPU.MatchString(combined):
		vendor = "amd"
		accelerator = "gpu"
	case hwIntelGPU.MatchString(combined):
		vendor = "intel"
		accelerator = "gpu"
	case hwAMDRe.MatchString(combined):
		vendor = "amd"
	case hwIntelRe.MatchString(combined):
		vendor = "intel"
	}

	chipFamily := ""
	switch vendor {
	case "apple":
		if m := hwAppleChipRe.FindStringSubmatch(primary); len(m) > 1 {
			chipFamily = "Apple " + titleCaseASCIIWords(m[1])
		}
	case "nvidia":
		if m := hwNvidiaChip.FindStringSubmatch(primary); len(m) > 1 {
			chipFamily = strings.ToUpper(hwSpaceRe.ReplaceAllString(m[1], " "))
		}
	case "amd":
		if m := hwAMDChip.FindStringSubmatch(primary); len(m) > 1 {
			chipFamily = strings.ToUpper(hwSpaceRe.ReplaceAllString(m[1], " "))
		}
	case "intel":
		if m := hwIntelChip.FindStringSubmatch(primary); len(m) > 1 {
			chipFamily = "Intel " + strings.ToUpper(hwSpaceRe.ReplaceAllString(m[1], " "))
		}
	}

	var ramGB, vramGB *float64
	if m := hwRAMRe.FindStringSubmatch(primary); len(m) > 2 {
		ramGB = parseMemGB(m[1], m[2])
	}
	if m := hwVRAMRe.FindStringSubmatch(primary); len(m) > 2 {
		vramGB = parseMemGB(m[1], m[2])
	}

	segments := hwSegmentSplitRe.Split(primary, -1)
	if accelerator == "gpu" {
		for _, rawSeg := range segments {
			seg := strings.TrimSpace(rawSeg)
			if seg == "" {
				continue
			}
			if m := hwStandaloneMem.FindStringSubmatch(seg); len(m) > 2 {
				if ramGB == nil {
					ramGB = parseMemGB(m[1], m[2])
				}
				continue
			}
			if vramGB == nil && isDiscreteGPUSegment(seg) {
				stripped := hwRAMRe.ReplaceAllString(seg, "")
				if m := hwSizeRe.FindStringSubmatch(stripped); len(m) > 2 {
					vramGB = parseMemGB(m[1], m[2])
				}
			}
		}
	} else if ramGB == nil {
		if m := hwSizeRe.FindStringSubmatch(primary); len(m) > 2 {
			ramGB = parseMemGB(m[1], m[2])
		}
	}

	return &HardwareSpec{
		Vendor:      vendor,
		Accelerator: accelerator,
		ChipFamily:  chipFamily,
		RAMGB:       ramGB,
		VRAMGB:      vramGB,
	}
}

func BenchmarksTrackWebURL(suite, hardwareClass string) string {
	base := WebsiteURL()
	s := strings.ToLower(strings.TrimSpace(suite))
	path := "/benchmarks"
	switch s {
	case "zh-core", "zh-core-v3":
		path = "/benchmarks/core"
	case "zh-vision", "zh-vision-v1":
		path = "/benchmarks/vision"
	case "zh-os-ops", "zh-os-ops-v1":
		path = "/benchmarks/os-ops"
	case "agent-interaction", "agent-interaction-v1", "agent-interaction-v2":
		path = "/benchmarks/agent"
	case "zh-svg-pelican", "zh-svg-pelican-v1":
		return base + "/benchmarks/pelican"
	}
	hw := NormalizeHardwareClass(hardwareClass)
	if hw != "" && hw != "all" && hw != "unknown" && hw != "unknown-hardware" {
		if path == "/benchmarks" {
			return base + "/benchmarks/hardware?hw=" + url.QueryEscape(hw)
		}
		return base + path + "?hw=" + url.QueryEscape(hw)
	}
	return base + path
}
