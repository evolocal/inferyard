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
	hwAppleRe     = regexp.MustCompile(`\b(?:apple|m[1-9](?:\s*(?:pro|max|ultra))?)\b`)
	hwAppleChipRe = regexp.MustCompile(`\b(m[1-9](?:\s+(?:pro|max|ultra))?)\b`)
	hwNvidiaRe    = regexp.MustCompile(`\b(?:nvidia|rtx|gtx|geforce|tesla|quadro|a100|a6000|h100|h200|l40s?|b200|dgx|jetson)\b`)
	hwNvidiaChip  = regexp.MustCompile(`\b((?:rtx|gtx)\s*\d{3,4}(?:\s*(?:ti|super|laptop|mobile))?|[ahbl]\d{2,3}s?)\b`)
	hwAMDRe       = regexp.MustCompile(`\b(?:amd|radeon|rx\s*\d|instinct|mi\d{3}|ryzen|epyc|strix)\b`)
	hwAMDUnified  = regexp.MustCompile(`\bryzen\s+ai\s+max\b|\bstrix\s+halo\b`)
	hwAMDGPU      = regexp.MustCompile(`\b(?:radeon|rx\s*\d|mi\d{3}|instinct)\b`)
	hwIntelRe     = regexp.MustCompile(`\b(?:intel|core\s*i\d|core\s*ultra|xeon|arc\s*[ab]\d)\b`)
	hwIntelGPU    = regexp.MustCompile(`\barc\s*[ab]\d`)
	hwRAMRe       = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(g|gb|gib|tb|tib)\s*(?:ram|system\s*ram|memory|unified)`)
	hwVRAMRe      = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(g|gb|gib|tb|tib)\s*vram`)
	hwSizeRe      = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(gb|gib|tb|tib)\b`)
	hwSpaceRe     = regexp.MustCompile(`\s+`)
)

func parseMemGB(numText, unit string) *float64 {
	v, err := strconv.ParseFloat(numText, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 65536 {
		return nil
	}
	if strings.HasPrefix(strings.ToLower(unit), "t") {
		v *= 1024
	}
	rounded := math.Round(v*10) / 10
	return &rounded
}

func isUnknownHWText(raw string) bool {
	k := NormalizeHardwareClass(raw)
	return k == "" || k == "unknown" || k == "unknown-hardware"
}

func DeriveHardwareSpec(hardwareLabel, hardwareClass string) *HardwareSpec {
	if isUnknownHWText(hardwareLabel) && isUnknownHWText(hardwareClass) {
		return nil
	}
	lower := strings.ToLower(strings.TrimSpace(hardwareLabel + " " + hardwareClass))
	vendor := "other"
	switch {
	case hwAppleRe.MatchString(lower):
		vendor = "apple"
	case hwNvidiaRe.MatchString(lower):
		vendor = "nvidia"
	case hwAMDRe.MatchString(lower):
		vendor = "amd"
	case hwIntelRe.MatchString(lower):
		vendor = "intel"
	}

	chipFamily := ""
	switch vendor {
	case "apple":
		if m := hwAppleChipRe.FindStringSubmatch(lower); len(m) > 1 {
			chipFamily = "Apple " + strings.ToUpper(m[1])
		}
	case "nvidia":
		if m := hwNvidiaChip.FindStringSubmatch(lower); len(m) > 1 {
			chipFamily = strings.ToUpper(hwSpaceRe.ReplaceAllString(m[1], " "))
		}
	}

	var ramGB, vramGB *float64
	var allSizes []float64
	for _, m := range hwSizeRe.FindAllStringSubmatch(lower, -1) {
		if parsed := parseMemGB(m[1], m[2]); parsed != nil {
			allSizes = append(allSizes, *parsed)
		}
	}
	if m := hwRAMRe.FindStringSubmatch(lower); len(m) > 2 {
		ramGB = parseMemGB(m[1], m[2])
	}
	if m := hwVRAMRe.FindStringSubmatch(lower); len(m) > 2 {
		vramGB = parseMemGB(m[1], m[2])
	}

	accelerator := "cpu"
	switch {
	case vendor == "apple" || (vendor == "amd" && hwAMDUnified.MatchString(lower)):
		accelerator = "unified"
		if ramGB == nil && len(allSizes) > 0 {
			v := allSizes[0]
			ramGB = &v
		}
	case vendor == "nvidia" || (vendor == "amd" && hwAMDGPU.MatchString(lower)) || (vendor == "intel" && hwIntelGPU.MatchString(lower)):
		accelerator = "gpu"
		if vramGB == nil {
			for _, sz := range allSizes {
				if ramGB == nil || math.Abs(sz-*ramGB) > 0.1 {
					v := sz
					vramGB = &v
					break
				}
			}
			if vramGB == nil && len(allSizes) > 0 {
				v := allSizes[0]
				vramGB = &v
			}
		}
	default:
		if ramGB == nil && len(allSizes) > 0 {
			v := allSizes[0]
			ramGB = &v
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
	case "agent-interaction", "agent-interaction-v1":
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
