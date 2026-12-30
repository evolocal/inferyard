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

func isGenericAppleSiliconBrand(brand string) bool {
	return strings.EqualFold(strings.TrimSpace(brand), "apple silicon")
}

func (h HardwareSpec) DarwinHardwareIncompatReason(osVersion, cpuBrand string, strict bool) (string, string) {
	if h.MinAppleSiliconGen > 0 {
		brand := strings.TrimSpace(cpuBrand)
		knownBrand := brand != "" && !isGenericAppleSiliconBrand(brand)
		if knownBrand || strict {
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
