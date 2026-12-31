package enginecatalog

import (
	"cmp"
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/embedded"
)

var semverVersionRE = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)(?:\.(\d+))?(?:-([0-9a-zA-Z.-]+)|\.(dev)(\d+)|(a|b|rc)(\d+))?(?:\.post(\d+))?(?:\+[0-9a-zA-Z.-]+)?$`)

type parsedSemver struct {
	major, minor, patch int
	pre                 string
	post                int
}

func parseSemverVersion(raw string) (parsedSemver, bool) {
	m := semverVersionRE.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 3 {
		return parsedSemver{}, false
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
		return parsedSemver{}, false
	}
	pre := m[4]
	if pre == "" && len(m) > 6 && m[5] != "" {
		pre = strings.ToLower(m[5]) + "." + m[6]
	} else if pre == "" && len(m) > 8 && m[7] != "" {
		pre = strings.ToLower(m[7]) + "." + m[8]
	}
	return parsedSemver{major: maj, minor: minV, patch: pat, pre: pre, post: post}, true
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

func compareParsedSemver(a, b parsedSemver) (int, bool) {
	if c := cmp.Or(cmp.Compare(a.major, b.major), cmp.Compare(a.minor, b.minor), cmp.Compare(a.patch, b.patch)); c != 0 {
		return c, true
	}
	if a.pre != b.pre {
		if a.pre == "" {
			return 1, true
		}
		if b.pre == "" {
			return -1, true
		}
		pa, pb := strings.Split(strings.ToLower(a.pre), "."), strings.Split(strings.ToLower(b.pre), ".")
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
	return cmp.Compare(a.post, b.post), true
}

func MinInferYardVersionSatisfied(currentVersion, minVersion string) bool {
	req := strings.TrimSpace(minVersion)
	if req == "" {
		return true
	}
	reqV, reqOK := parseSemverVersion(req)
	if !reqOK {
		return true
	}
	cur := cmp.Or(strings.TrimSpace(currentVersion), embedded.ToolVersion())
	curV, curOK := parseSemverVersion(cur)
	if !curOK {
		return false
	}
	c, ok := compareParsedSemver(curV, reqV)
	return ok && c >= 0
}
