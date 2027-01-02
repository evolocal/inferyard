package version

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/engine"
)

var (
	buildVersionPattern           = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b(\d{3,})(?:[^0-9]|$)`)
	semverVersionPattern          = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)(?:\.(\d+))?(?:-([0-9a-zA-Z.-]+?)|\.(dev)(\d+)|(a|b|rc)(\d+))?(?:\.post(\d+))?(?:\+[0-9a-zA-Z.-]+)?$`)
	ninferVersionPattern          = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)\.ninfer(\d+)$`)
	calverVersionPattern          = regexp.MustCompile(`(?i)^(?:ninfer-serve\s+)?v?(\d{4})-(\d{2})-(\d{2})(?:\.(\d+))?(?:\+[0-9a-zA-Z.-]+)?$`)
	llamaServerVersionLinePattern = regexp.MustCompile(`(?i)\bversion:\s*(\d{3,})\b`)
	llamaServerBuildNumberPattern = regexp.MustCompile(`(?i)\bbuild\s+(\d{3,})\b`)
	urlReleaseTagPattern          = regexp.MustCompile(`/releases/download/([^/]+)/`)
)

type Semver struct {
	Major, Minor, Patch int
	Pre                 string
	Post                int
}

func (v Semver) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

func ParseSemver(raw string) (Semver, bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if trimmed == "" || strings.Count(trimmed, ".") != 2 || strings.ContainsAny(trimmed, "-+") {
		return Semver{}, false
	}
	v, ok := ParseSemverVersion(trimmed)
	return v, ok && v.Pre == "" && v.Post == 0
}

func allDigits(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}

func ParseCLISemver(raw string) (ver Semver, prerelease bool, ok bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if trimmed == "" {
		return Semver{}, false, false
	}
	if base, build, hasBuild := strings.Cut(trimmed, "+"); hasBuild {
		if build == "" {
			return Semver{}, false, false
		}
		for seg := range strings.SplitSeq(build, ".") {
			if seg == "" || strings.ContainsFunc(seg, func(r rune) bool {
				return !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '-')
			}) {
				return Semver{}, false, false
			}
		}
		trimmed = base
	}
	if base, pre, hasPre := strings.Cut(trimmed, "-"); hasPre {
		if pre == "" {
			return Semver{}, false, false
		}
		prerelease, trimmed = true, base
	} else if parts := strings.Split(trimmed, "."); len(parts) == 4 && strings.HasPrefix(parts[3], "dev") && allDigits(parts[3][3:]) {
		prerelease, trimmed = true, strings.Join(parts[:3], ".")
	} else if len(parts) == 3 {
		idx := 0
		for idx < len(parts[2]) && parts[2][idx] >= '0' && parts[2][idx] <= '9' {
			idx++
		}
		if idx > 0 && idx < len(parts[2]) {
			for _, tag := range []string{"rc", "a", "b"} {
				if rest, matched := strings.CutPrefix(parts[2][idx:], tag); matched && allDigits(rest) {
					prerelease, parts[2] = true, parts[2][:idx]
					trimmed = strings.Join(parts, ".")
					break
				}
			}
		}
	}
	ver, ok = ParseSemver(trimmed)
	return ver, prerelease, ok
}

func CompareSemver(a, b Semver) int {
	return cmp.Or(cmp.Compare(a.Major, b.Major), cmp.Compare(a.Minor, b.Minor), cmp.Compare(a.Patch, b.Patch))
}

func ParseBuildVersion(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if _, ok := ParseSemverVersion(s); s == "" || ok {
		return 0, false
	}
	if m := buildVersionPattern.FindStringSubmatch(s); len(m) >= 2 {
		n, err := strconv.Atoi(m[1])
		return n, err == nil && n > 0
	}
	return 0, false
}

func ParseSemverVersion(raw string) (Semver, bool) {
	trimmed := strings.TrimSpace(raw)
	if cm := calverVersionPattern.FindStringSubmatch(trimmed); len(cm) == 5 {
		yr, e1 := strconv.Atoi(cm[1])
		mo, e2 := strconv.Atoi(cm[2])
		dy, e3 := strconv.Atoi(cm[3])
		rev, e4 := 0, error(nil)
		if cm[4] != "" {
			rev, e4 = strconv.Atoi(cm[4])
		}
		if e1 == nil && e2 == nil && e3 == nil && e4 == nil && mo >= 1 && mo <= 12 && dy >= 1 && dy <= 31 && rev >= 0 {
			return Semver{Major: yr*10000 + mo*100 + dy, Minor: rev, Patch: 0}, true
		}
	}
	if nm := ninferVersionPattern.FindStringSubmatch(trimmed); len(nm) == 4 {
		maj, e1 := strconv.Atoi(nm[1])
		minV, e2 := strconv.Atoi(nm[2])
		pat, e3 := strconv.Atoi(nm[3])
		if e1 == nil && e2 == nil && e3 == nil && maj >= 0 && minV >= 0 && pat >= 0 {
			return Semver{Major: maj, Minor: minV, Patch: pat}, true
		}
	}
	m := semverVersionPattern.FindStringSubmatch(trimmed)
	if len(m) < 3 {
		return Semver{}, false
	}
	maj, e1 := strconv.Atoi(m[1])
	minV, e2 := strconv.Atoi(m[2])
	pat, post := 0, 0
	var e3, e4 error
	if m[3] != "" {
		pat, e3 = strconv.Atoi(m[3])
	}
	if len(m) > 9 && m[9] != "" {
		post, e4 = strconv.Atoi(m[9])
	}
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || maj < 0 || minV < 0 || pat < 0 || post < 0 {
		return Semver{}, false
	}
	pre := m[4]
	if pre == "" && len(m) > 6 && m[5] != "" {
		pre = strings.ToLower(m[5]) + "." + m[6]
	} else if pre == "" && len(m) > 8 && m[7] != "" {
		pre = strings.ToLower(m[7]) + "." + m[8]
	}
	return Semver{Major: maj, Minor: minV, Patch: pat, Pre: pre, Post: post}, true
}

func IsKnownEngineVersion(s string) bool {
	_, okS := ParseSemverVersion(s)
	_, okB := ParseBuildVersion(s)
	return okS || okB
}

func CompareEngineVersions(installed, latest string) (int, bool) {
	if a, ok := ParseSemverVersion(installed); ok {
		b, okB := ParseSemverVersion(latest)
		if !okB {
			return 0, false
		}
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
			pa, pb := strings.Split(strings.ToLower(a.Pre), "."), strings.Split(strings.ToLower(b.Pre), ".")
			for i := range min(len(pa), len(pb)) {
				if pa[i] == pb[i] {
					continue
				}
				na, ea := strconv.Atoi(pa[i])
				nb, eb := strconv.Atoi(pb[i])
				if ea == nil && eb == nil {
					return cmp.Compare(na, nb), true
				}
				if ra, rb := prereleaseStageRank(pa[i]), prereleaseStageRank(pb[i]); ra > 0 && rb > 0 {
					if ra == rb {
						continue
					}
					return cmp.Compare(ra, rb), true
				}
				return 0, false
			}
			if c := cmp.Compare(len(pa), len(pb)); c != 0 {
				return c, true
			}
		}
		return cmp.Compare(a.Post, b.Post), true
	}
	if a, ok := ParseBuildVersion(installed); ok {
		if b, okB := ParseBuildVersion(latest); okB {
			return cmp.Compare(a, b), true
		}
	}
	return 0, false
}

func prereleaseStageRank(tok string) int {
	switch tok {
	case "dev":
		return 1
	case "a", "alpha":
		return 2
	case "b", "beta":
		return 3
	case "rc":
		return 4
	default:
		return 0
	}
}

func NormalizeCatalogFamilyID(candidates ...string) string {
	type tokenEntry struct {
		token string
		id    string
	}
	var tokens []tokenEntry
	for _, raw := range candidates {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if d, ok := engine.Lookup(trimmed); ok {
			return d.ID()
		}
		if fam, ok := engine.InferFamilyFromBinary(trimmed); ok {
			return fam
		}
		if tokens == nil {
			for _, d := range engine.All() {
				id := d.ID()
				add := func(s string) {
					if t := strings.ToLower(strings.TrimSpace(s)); t != "" {
						tokens = append(tokens, tokenEntry{token: t, id: id})
					}
				}
				add(id)
				add(d.Meta().DisplayName)
				for _, a := range d.Aliases() {
					add(a)
				}
			}
			slices.SortStableFunc(tokens, func(a, b tokenEntry) int {
				if len(a.token) != len(b.token) {
					return len(b.token) - len(a.token)
				}
				return strings.Compare(a.token, b.token)
			})
		}
		lower := strings.ToLower(trimmed)
		for _, tok := range tokens {
			if strings.Contains(lower, tok.token) {
				return tok.id
			}
		}
	}
	return ""
}

func DefaultPyMinor(raw string) (string, int) {
	s := cmp.Or(strings.TrimSpace(raw), "12")
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		n = 12
	}
	return s, n
}

func VLLMCacheKey(platform, pyMinor string) string {
	if platform == "darwin/arm64" {
		s, _ := DefaultPyMinor(pyMinor)
		return "vllm:darwin/arm64:cp3" + s
	}
	return "vllm:pypi"
}

func OMLXCacheKey(platform, pyMinor string) string {
	if platform == "darwin/arm64" {
		s, _ := DefaultPyMinor(pyMinor)
		return "omlx:darwin/arm64:cp3" + s
	}
	return ""
}

func ParsePythonMinor(raw string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(raw), "3.")
	if !ok {
		return ""
	}
	if idx := strings.IndexByte(rest, '.'); idx > 0 {
		rest = rest[:idx]
	}
	if !allDigits(rest) {
		return ""
	}
	return rest
}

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

func ExtractRawTagFromReleaseURL(rawURL string) string {
	if m := urlReleaseTagPattern.FindStringSubmatch(strings.TrimSpace(rawURL)); len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func ExtractTagFromReleaseURL(rawURL string) string {
	if tag := ExtractRawTagFromReleaseURL(rawURL); IsKnownEngineVersion(tag) {
		return tag
	}
	return ""
}

func ParseLlamaServerVersionOutput(output string) string {
	for line := range strings.SplitSeq(output, "\n") {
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
