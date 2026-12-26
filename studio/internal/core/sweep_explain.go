package core

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

const (
	SweepReasonNoQualified    = "no_qualified"
	SweepReasonFastest        = "fastest_speed"
	SweepReasonLowestMemory   = "lowest_memory"
	SweepReasonLargestContext = "largest_context"
)

type SweepRankPreference string

const (
	SweepPrefRecommended    SweepRankPreference = "recommended"
	SweepPrefFastest        SweepRankPreference = "fastest"
	SweepPrefLowestMemory   SweepRankPreference = "lowest_memory"
	SweepPrefLargestContext SweepRankPreference = "largest_context"
)

type SweepRecommendationExplanation struct {
	WinnerIndex      *int                `json:"winner_index,omitempty"`
	RunnerUpIndex    *int                `json:"runner_up_index,omitempty"`
	Preference       SweepRankPreference `json:"preference"`
	ReasonCode       string              `json:"reason_code,omitempty"`
	SpeedMetric      string              `json:"speed_metric,omitempty"`
	Lossy            bool                `json:"lossy,omitempty"`
	QualityDelta     *int64              `json:"quality_delta,omitempty"`
	SpeedDeltaPct    *float64            `json:"speed_delta_pct,omitempty"`
	MemoryDeltaBytes *float64            `json:"memory_delta_bytes,omitempty"`
	ContextDelta     *int64              `json:"context_delta,omitempty"`
}

type SweepPreferenceRanking struct {
	SweepRanking
	Preference  SweepRankPreference            `json:"preference"`
	SpeedMetric string                         `json:"speed_metric,omitempty"`
	Explanation SweepRecommendationExplanation `json:"explanation"`
}

func ParseSweepRankPreference(raw string) SweepRankPreference {
	switch SweepRankPreference(strings.ToLower(strings.TrimSpace(raw))) {
	case SweepPrefFastest:
		return SweepPrefFastest
	case SweepPrefLowestMemory:
		return SweepPrefLowestMemory
	case SweepPrefLargestContext:
		return SweepPrefLargestContext
	default:
		return SweepPrefRecommended
	}
}

func comparePrefEntries(pref SweepRankPreference, a, b sweepRankEntry) int {
	tieBreak := func() int {
		if c := cmp.Compare(b.passed, a.passed); c != 0 {
			return c
		}
		if a.lossy != b.lossy {
			return pick(!a.lossy, -1, 1)
		}
		if c := cmp.Compare(b.speed, a.speed); c != 0 {
			return c
		}
		if c := cmp.Compare(a.memory, b.memory); c != 0 {
			return c
		}
		return cmp.Compare(a.index, b.index)
	}
	switch pref {
	case SweepPrefFastest:
		if c := cmp.Compare(b.speed, a.speed); c != 0 {
			return c
		}
		return tieBreak()
	case SweepPrefLowestMemory:
		if c := cmp.Compare(a.memory, b.memory); c != 0 {
			return c
		}
		return tieBreak()
	case SweepPrefLargestContext:
		if c := cmp.Compare(b.contextSize, a.contextSize); c != 0 {
			return c
		}
		return tieBreak()
	default:
		return tieBreak()
	}
}

func buildSweepExplanation(
	pref SweepRankPreference,
	metric, reasonCode string,
	ordered []sweepRankEntry,
) SweepRecommendationExplanation {
	exp := SweepRecommendationExplanation{
		Preference:  pref,
		SpeedMetric: metric,
		ReasonCode:  reasonCode,
	}
	if len(ordered) == 0 {
		exp.ReasonCode = SweepReasonNoQualified
		return exp
	}
	win := ordered[0]
	exp.WinnerIndex = ptr(win.index)
	exp.Lossy = win.lossy
	if len(ordered) < 2 {
		return exp
	}
	ru := ordered[1]
	exp.RunnerUpIndex = ptr(ru.index)
	exp.QualityDelta = ptr(win.passed - ru.passed)
	if ru.speed > 0 {
		pct := math.Round(((win.speed-ru.speed)/ru.speed)*10000) / 100
		exp.SpeedDeltaPct = &pct
	}
	exp.MemoryDeltaBytes = ptr(win.memory - ru.memory)
	if win.contextSize > 0 || ru.contextSize > 0 {
		exp.ContextDelta = ptr(win.contextSize - ru.contextSize)
	}
	return exp
}

// RankSweepItemsWithPreference ranks sweep items according to the selected preference
// ("recommended" | "fastest" | "lowest_memory" | "largest_context") and returns structured
// white-box tradeoff deltas comparing the winner against the runner-up.
func RankSweepItemsWithPreference(items []SweepItem, floor float64, metric string, pref SweepRankPreference) SweepPreferenceRanking {
	pref = ParseSweepRankPreference(string(pref))
	if strings.TrimSpace(metric) == "" {
		metric = SweepSpeedMetricFor(items)
	}
	lossless, lossy, below, unranked := partitionSweepEntries(items, floor, metric, nil)
	res := SweepPreferenceRanking{
		SweepRanking: SweepRanking{
			Qualified:  []int{},
			BelowFloor: drainFastestEntries(below, 0),
			Unranked:   unranked,
		},
		Preference:  pref,
		SpeedMetric: metric,
	}
	if len(lossless) == 0 && len(lossy) == 0 {
		res.Explanation = buildSweepExplanation(pref, metric, SweepReasonNoQualified, nil)
		return res
	}
	if pref == SweepPrefRecommended {
		var ordered []sweepRankEntry
		reason := ""
		losslessOrig := slices.Clone(lossless)
		lossyOrig := slices.Clone(lossy)
		for _, list := range []*[]sweepRankEntry{&lossless, &lossy} {
			for len(*list) > 0 {
				i, r := pickBestEntry(*list)
				if len(ordered) == 0 {
					reason = r
				}
				ordered = append(ordered, (*list)[i])
				res.Qualified = append(res.Qualified, (*list)[i].index)
				*list = slices.Delete(*list, i, i+1)
			}
		}
		if len(losslessOrig) > 0 && len(lossyOrig) > 0 {
			combined := append(slices.Clone(losslessOrig), lossyOrig...)
			if allBest, allReason := pickBestEntry(combined); combined[allBest].lossy || reason == SweepReasonOnlyQualified {
				reason = SweepReasonLosslessPreferred
			} else if combined[allBest].index == ordered[0].index {
				reason = allReason
			}
		}
		res.Explanation = buildSweepExplanation(pref, metric, reason, ordered)
		return res
	}
	all := append(slices.Clone(lossless), lossy...)
	slices.SortStableFunc(all, func(a, b sweepRankEntry) int {
		return comparePrefEntries(pref, a, b)
	})
	for _, e := range all {
		res.Qualified = append(res.Qualified, e.index)
	}
	reason := SweepReasonOnlyQualified
	if len(all) > 1 {
		switch pref {
		case SweepPrefFastest:
			reason = SweepReasonFastest
		case SweepPrefLowestMemory:
			reason = SweepReasonLowestMemory
		case SweepPrefLargestContext:
			reason = SweepReasonLargestContext
		}
	}
	res.Explanation = buildSweepExplanation(pref, metric, reason, all)
	return res
}

// RankWithPreference ranks the sweep record's items under the requested user preference.
func (rec SweepRecord) RankWithPreference(pref SweepRankPreference) SweepPreferenceRanking {
	return RankSweepItemsWithPreference(rec.Items, rec.SpeedFloorTPS, SweepDisplayMetric(rec), pref)
}
