package community

import (
	"math"
	"regexp"
	"sort"
	"strings"
)

var categoryScoreKeyRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

func roundCategoryPassRate(passed, total int) float64 {
	return math.Round(float64(passed)/float64(total)*10000) / 10000
}

func sanitizeCategoryScores(in map[string]CategoryScore, complete bool) map[string]CategoryScore {
	if !complete || len(in) == 0 {
		return nil
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]CategoryScore, min(len(keys), 16))
	for _, rawKey := range keys {
		key := strings.TrimSpace(rawKey)
		if !categoryScoreKeyRE.MatchString(key) {
			continue
		}
		sc := in[rawKey]
		if sc.Passed < 0 || sc.Total < 1 || sc.Total > 100000 || sc.Passed > sc.Total {
			continue
		}
		if _, exists := out[key]; !exists && len(out) >= 16 {
			break
		}
		out[key] = CategoryScore{
			Passed:   sc.Passed,
			Total:    sc.Total,
			PassRate: roundCategoryPassRate(sc.Passed, sc.Total),
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
