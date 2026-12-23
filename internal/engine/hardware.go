package engine

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	reLeadingDotVersion = regexp.MustCompile(`^v?(\d+(?:\.\d+)*)`)
	reAppleSiliconGen   = regexp.MustCompile(`(?i)\bapple\s+m(\d+)\b`)
)

// ParseDotVersion parses a leading numeric dot-separated version such as "26.4" or "26.4.1".
func ParseDotVersion(raw string) ([]int, bool) {
	m := reLeadingDotVersion.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 2 {
		return nil, false
	}
	parts := strings.Split(m[1], ".")
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, false
		}
		out[i] = n
	}
	return out, len(out) > 0
}

// CompareDotVersion compares two dot-separated versions numerically, padding trailing zeros.
// Returns (-1/0/1, true) when both versions parse cleanly, or (0, false) otherwise.
func CompareDotVersion(a, b string) (int, bool) {
	va, okA := ParseDotVersion(a)
	vb, okB := ParseDotVersion(b)
	if !okA || !okB {
		return 0, false
	}
	n := max(len(va), len(vb))
	for i := range n {
		ai, bi := 0, 0
		if i < len(va) {
			ai = va[i]
		}
		if i < len(vb) {
			bi = vb[i]
		}
		if ai < bi {
			return -1, true
		}
		if ai > bi {
			return 1, true
		}
	}
	return 0, true
}

// ParseAppleSiliconGen extracts the Apple Silicon M-series generation number from a CPU/GPU brand
// string such as "Apple M3", "Apple M4 Max", or "Apple M5 Pro".
func ParseAppleSiliconGen(brand string) (int, bool) {
	m := reAppleSiliconGen.FindStringSubmatch(strings.TrimSpace(brand))
	if len(m) < 2 {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// DarwinHardwareIncompatReason checks Darwin-specific macOS version and Apple Silicon generation
// requirements declared on HardwareSpec. Empty host fields are skipped unless strict is true.
// Returns ("", "") when compatible, or (reasonCode, humanDetail) when incompatible.
func (h HardwareSpec) DarwinHardwareIncompatReason(osVersion, cpuBrand string, strict bool) (string, string) {
	if h.MinAppleSiliconGen > 0 {
		brand := strings.TrimSpace(cpuBrand)
		if brand != "" || strict {
			gen, ok := ParseAppleSiliconGen(brand)
			if !ok || gen < h.MinAppleSiliconGen {
				return "apple_silicon_gen_unsupported", fmt.Sprintf("Apple M%d+", h.MinAppleSiliconGen)
			}
		}
	}
	if minOS := strings.TrimSpace(h.MinMacOSVersion); minOS != "" {
		ver := strings.TrimSpace(osVersion)
		if ver != "" || strict {
			cmpVal, ok := CompareDotVersion(ver, minOS)
			if !ok || cmpVal < 0 {
				return "macos_version_unsupported", "macOS " + minOS + "+"
			}
		}
	}
	return "", ""
}
