// Package version implements pure, dependency-free parsing and comparison for
// Studio/CLI semver strings, llama.cpp build tags, engine family identifiers,
// and Python wheel compatibility tags.
package version

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	buildVersionPattern           = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b(\d{3,})(?:[^0-9]|$)`)
	semverVersionPattern          = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)(?:\.(\d+))?(?:-([0-9a-zA-Z.-]+))?(?:\.post(\d+))?(?:\+[0-9a-zA-Z.-]+)?$`)
	ninferVersionPattern          = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)\.ninfer(\d+)$`)
	llamaServerVersionLinePattern = regexp.MustCompile(`(?i)\bversion:\s*(\d{3,})\b`)
	llamaServerBuildNumberPattern = regexp.MustCompile(`(?i)\bbuild\s+(\d{3,})\b`)
	urlReleaseTagPattern          = regexp.MustCompile(`/releases/download/([^/]+)/`)
)

// Semver holds a parsed semantic version with optional prerelease and PEP 440 post-release components.
type Semver struct {
	Major, Minor, Patch int
	Pre                 string
	Post                int
}

func (v Semver) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

// ParseSemver parses a strict X.Y.Z (optional leading "v") version with no prerelease or build metadata.
func ParseSemver(raw string) (Semver, bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if trimmed == "" || strings.Count(trimmed, ".") != 2 || strings.ContainsAny(trimmed, "-+") {
		return Semver{}, false
	}
	v, ok := ParseSemverVersion(trimmed)
	if !ok || v.Pre != "" || v.Post != 0 {
		return Semver{}, false
	}
	return v, true
}

// ParseCLISemver parses a CLI version string (including PEP 440 prereleases and semver build metadata).
func ParseCLISemver(raw string) (ver Semver, prerelease bool, ok bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if trimmed == "" {
		return Semver{}, false, false
	}
	if base, build, hasBuild := strings.Cut(trimmed, "+"); hasBuild {
		if !validBuildMetadata(build) {
			return Semver{}, false, false
		}
		trimmed = base
	}
	if base, pre, hasPre := strings.Cut(trimmed, "-"); hasPre {
		if pre == "" {
			return Semver{}, false, false
		}
		prerelease, trimmed = true, base
	} else {
		parts := strings.Split(trimmed, ".")
		if len(parts) == 4 && strings.HasPrefix(parts[3], "dev") && allDigits(parts[3][3:]) {
			prerelease, trimmed = true, strings.Join(parts[:3], ".")
		} else if len(parts) == 3 {
			if corePatch, okSuffix := splitPEP440Prerelease(parts[2]); okSuffix {
				prerelease, parts[2] = true, corePatch
				trimmed = strings.Join(parts, ".")
			}
		}
	}
	ver, ok = ParseSemver(trimmed)
	return ver, prerelease, ok
}

func validBuildMetadata(s string) bool {
	if s == "" {
		return false
	}
	for seg := range strings.SplitSeq(s, ".") {
		if seg == "" {
			return false
		}
		for i := range len(seg) {
			c := seg[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-') {
				return false
			}
		}
	}
	return true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func splitPEP440Prerelease(patch string) (string, bool) {
	idx := 0
	for idx < len(patch) && patch[idx] >= '0' && patch[idx] <= '9' {
		idx++
	}
	if idx == 0 || idx == len(patch) {
		return "", false
	}
	suffix := patch[idx:]
	for _, tag := range []string{"rc", "a", "b"} {
		if strings.HasPrefix(suffix, tag) && allDigits(suffix[len(tag):]) {
			return patch[:idx], true
		}
	}
	return "", false
}

// CompareSemver compares major, minor, and patch components of two Semver values.
func CompareSemver(a, b Semver) int {
	return cmp.Or(cmp.Compare(a.Major, b.Major), cmp.Compare(a.Minor, b.Minor), cmp.Compare(a.Patch, b.Patch))
}

// ParseBuildVersion extracts a numeric llama.cpp-style build number (e.g. "b8000").
func ParseBuildVersion(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if _, ok := ParseSemverVersion(s); ok {
		return 0, false
	}
	m := buildVersionPattern.FindStringSubmatch(s)
	if len(m) < 2 {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil && n > 0
}

// ParseSemverVersion parses a flexible semver string (optional leading "v", optional patch, prerelease, .postN, +build).
func ParseSemverVersion(raw string) (Semver, bool) {
	trimmed := strings.TrimSpace(raw)
	if nm := ninferVersionPattern.FindStringSubmatch(trimmed); len(nm) == 4 {
		major, err1 := strconv.Atoi(nm[1])
		minor, err2 := strconv.Atoi(nm[2])
		patch, err3 := strconv.Atoi(nm[3])
		if err1 == nil && err2 == nil && err3 == nil && major >= 0 && minor >= 0 && patch >= 0 {
			return Semver{Major: major, Minor: minor, Patch: patch}, true
		}
	}
	m := semverVersionPattern.FindStringSubmatch(trimmed)
	if len(m) < 3 {
		return Semver{}, false
	}
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	patch, post := 0, 0
	var err3, err4 error
	if m[3] != "" {
		patch, err3 = strconv.Atoi(m[3])
	}
	if len(m) > 5 && m[5] != "" {
		post, err4 = strconv.Atoi(m[5])
	}
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || major < 0 || minor < 0 || patch < 0 || post < 0 {
		return Semver{}, false
	}
	return Semver{Major: major, Minor: minor, Patch: patch, Pre: m[4], Post: post}, true
}

// IsKnownEngineVersion reports whether s parses as either a semver or a build-number engine version.
func IsKnownEngineVersion(s string) bool {
	if _, ok := ParseSemverVersion(s); ok {
		return true
	}
	_, ok := ParseBuildVersion(s)
	return ok
}

// CompareEngineVersions compares two engine version strings (either both semver or both build numbers).
func CompareEngineVersions(installed, latest string) (int, bool) {
	if a, ok := ParseSemverVersion(installed); ok {
		b, okB := ParseSemverVersion(latest)
		if !okB {
			return 0, false
		}
		return compareEngineSemver(a, b)
	}
	if a, ok := ParseBuildVersion(installed); ok {
		b, okB := ParseBuildVersion(latest)
		if !okB {
			return 0, false
		}
		return cmp.Compare(a, b), true
	}
	return 0, false
}

func compareEngineSemver(a, b Semver) (int, bool) {
	if c := CompareSemver(a, b); c != 0 {
		return c, true
	}
	if a.Pre != b.Pre {
		if a.Pre == "" {
			return 1, true
		}
		if b.Pre == "" {
			return -1, true
		}
		if c, ok := comparePrerelease(a.Pre, b.Pre); !ok || c != 0 {
			return c, ok
		}
	}
	return cmp.Compare(a.Post, b.Post), true
}

func comparePrerelease(a, b string) (int, bool) {
	partsA, partsB := strings.Split(strings.ToLower(a), "."), strings.Split(strings.ToLower(b), ".")
	for i := range min(len(partsA), len(partsB)) {
		if partsA[i] == partsB[i] {
			continue
		}
		numA, errA := strconv.Atoi(partsA[i])
		numB, errB := strconv.Atoi(partsB[i])
		if errA == nil && errB == nil {
			return cmp.Compare(numA, numB), true
		}
		return 0, false
	}
	return cmp.Compare(len(partsA), len(partsB)), true
}

// NormalizeCatalogFamilyID maps aliases, paths, and display names onto a canonical engine family ID.
func NormalizeCatalogFamilyID(candidates ...string) string {
	for _, raw := range candidates {
		lower := strings.ToLower(strings.TrimSpace(raw))
		if lower == "" {
			continue
		}
		switch {
		case lower == "llama-cpp" || lower == "llama.cpp" || lower == "llama_cpp" || strings.Contains(lower, "llama"):
			return "llama-cpp"
		case strings.Contains(lower, "polystrata"):
			return "polystrata"
		case strings.Contains(lower, "strata"):
			return "strata"
		case strings.Contains(lower, "omlx"):
			return "omlx"
		case strings.Contains(lower, "mlx"):
			return "mlx-lm"
		case strings.Contains(lower, "vllm"):
			return "vllm"
		case strings.Contains(lower, "ninfer"):
			return "ninfer"
		}
	}
	return ""
}

// DefaultPyMinor normalizes a Python 3 minor version string, falling back to "12".
func DefaultPyMinor(raw string) (string, int) {
	s := cmp.Or(strings.TrimSpace(raw), "12")
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		n = 12
	}
	return s, n
}

// VLLMCacheKey computes the remote release cache key for vLLM on the target platform and Python minor.
func VLLMCacheKey(platform, pyMinor string) string {
	if platform == "darwin/arm64" {
		s, _ := DefaultPyMinor(pyMinor)
		return "vllm:darwin/arm64:cp3" + s
	}
	return "vllm:pypi"
}

// OMLXCacheKey computes the remote release cache key for oMLX on the target platform and Python minor.
func OMLXCacheKey(platform, pyMinor string) string {
	if platform == "darwin/arm64" {
		s, _ := DefaultPyMinor(pyMinor)
		return "omlx:darwin/arm64:cp3" + s
	}
	return ""
}

// ParsePythonMinor extracts the minor version digits from a "3.X" or "3.X.Y" Python version string.
func ParsePythonMinor(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "3.") {
		return ""
	}
	rest := strings.TrimPrefix(trimmed, "3.")
	if idx := strings.IndexByte(rest, '.'); idx > 0 {
		rest = rest[:idx]
	}
	if rest == "" {
		return ""
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return rest
}

// ABI3WheelCompatible reports whether a lowercased wheel filename is an abi3 wheel compatible with Python 3.<targetMinor>.
func ABI3WheelCompatible(lowerName string, targetMinor int) bool {
	idx := strings.Index(lowerName, "-abi3-")
	if idx < 0 {
		return false
	}
	prefix := lowerName[:idx]
	cpIdx := strings.LastIndex(prefix, "cp3")
	if cpIdx < 0 {
		return false
	}
	n, err := strconv.Atoi(prefix[cpIdx+3:])
	return err == nil && n > 0 && n <= targetMinor
}

// WheelsMatchPythonMinor reports whether every wheel URL in urls matches the target Python 3 minor version.
func WheelsMatchPythonMinor(urls []string, pyMinor string) bool {
	if len(urls) == 0 {
		return false
	}
	minorStr, targetMinor := DefaultPyMinor(pyMinor)
	cpDash, cpDot := "cp3"+minorStr+"-", "cp3"+minorStr+"."
	for _, u := range urls {
		lower := strings.ToLower(strings.TrimSpace(u))
		if !strings.Contains(lower, cpDash) && !strings.Contains(lower, cpDot) && !ABI3WheelCompatible(lower, targetMinor) {
			return false
		}
	}
	return true
}

// ExtractRawTagFromReleaseURL extracts the raw tag segment from a GitHub release download URL.
func ExtractRawTagFromReleaseURL(rawURL string) string {
	if m := urlReleaseTagPattern.FindStringSubmatch(strings.TrimSpace(rawURL)); len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// ExtractTagFromReleaseURL extracts a known engine version tag from a GitHub release download URL.
func ExtractTagFromReleaseURL(rawURL string) string {
	if tag := ExtractRawTagFromReleaseURL(rawURL); IsKnownEngineVersion(tag) {
		return tag
	}
	return ""
}

// ParseLlamaServerVersionOutput parses version or build numbers from `llama-server --version` output.
func ParseLlamaServerVersionOutput(output string) string {
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.Contains(strings.ToLower(trimmed), "prism") {
			if _, ok := ParseBuildVersion(trimmed); ok {
				for _, field := range strings.Fields(trimmed) {
					if _, ok2 := ParseBuildVersion(field); ok2 {
						return strings.Trim(field, "(),;:")
					}
				}
			}
		}
		for _, re := range []*regexp.Regexp{llamaServerVersionLinePattern, llamaServerBuildNumberPattern} {
			if m := re.FindStringSubmatch(trimmed); len(m) >= 2 {
				return "b" + m[1]
			}
		}
		for _, field := range strings.Fields(trimmed) {
			if clean := strings.Trim(field, "(),;:"); IsKnownEngineVersion(clean) {
				return clean
			}
		}
	}
	return ""
}
