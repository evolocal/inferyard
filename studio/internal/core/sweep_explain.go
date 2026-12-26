package core

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"inferyard/internal/tuning"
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

func (rec SweepRecord) RankWithPreference(pref SweepRankPreference) SweepPreferenceRanking {
	return RankSweepItemsWithPreference(rec.Items, rec.SpeedFloorTPS, SweepDisplayMetric(rec), pref)
}

func SweepSpeedTPS(m *ReportCompareMetrics, metric string) *float64 { return CompareSpeed(m, metric) }
func SweepSpeedMetricFor(items []SweepItem) string {
	seen := false
	for _, it := range items {
		if it.Status == SweepItemDone && it.Metrics != nil {
			if it.Metrics.DecodeTokensPerSecond == nil {
				return SweepSpeedOutput
			}
			seen = true
		}
	}
	return pickStr(seen, SweepSpeedDecode, SweepSpeedOutput)
}
func SweepDisplayMetric(rec SweepRecord) string {
	if rec.Recommendation != nil {
		return cmp.Or(rec.Recommendation.SpeedMetric, SweepSpeedOutput)
	}
	return SweepSpeedMetricFor(rec.Items)
}

type sweepRankEntry struct {
	index         int
	passed        int64
	contextSize   int64
	speed, memory float64
	lossy         bool
}

func sweepEntry(it SweepItem, metric string) (sweepRankEntry, bool) {
	if it.ParamMismatchCount > 0 || it.NoiseStatus == tuning.NoisePaused || it.Metrics == nil || it.Metrics.Passed == nil || (it.Metrics.QualityComplete != nil && !*it.Metrics.QualityComplete) || it.Metrics.PeakMemoryBytes == nil {
		return sweepRankEntry{}, false
	}
	mem := *it.Metrics.PeakMemoryBytes
	if math.IsNaN(mem) || math.IsInf(mem, 0) || mem < 0 {
		return sweepRankEntry{}, false
	}
	sp := SweepSpeedTPS(it.Metrics, metric)
	if sp == nil || math.IsNaN(*sp) || math.IsInf(*sp, 0) {
		return sweepRankEntry{}, false
	}
	ctxSize := cmp.Or(it.Request.ContextSize, it.Params.ContextSize)
	return sweepRankEntry{it.Index, *it.Metrics.Passed, ctxSize, *sp, mem, it.Lossy}, true
}
func SweepUnranked(it SweepItem, metric string) bool {
	_, ok := sweepEntry(it, metric)
	return it.Status == SweepItemDone && !ok
}
func partitionSweepEntries(items []SweepItem, floor float64, metric string, include func(SweepItem) bool) (lossless, lossy, below []sweepRankEntry, unranked []int) {
	unranked = []int{}
	for _, it := range items {
		if it.Status != SweepItemDone || (include != nil && !include(it)) {
			continue
		}
		switch e, ok := sweepEntry(it, metric); {
		case !ok:
			unranked = append(unranked, it.Index)
		case e.speed >= floor && !e.lossy:
			lossless = append(lossless, e)
		case e.speed >= floor:
			lossy = append(lossy, e)
		default:
			below = append(below, e)
		}
	}
	return lossless, lossy, below, unranked
}
func memoryWithinNoiseBand(a, b, bandPct float64) bool {
	if math.IsNaN(a) || math.IsInf(a, 0) || math.IsNaN(b) || math.IsInf(b, 0) || a < 0 || b < 0 {
		return false
	}
	if a == b {
		return true
	}
	m := max(a, b)
	return m > 0 && math.Abs(a-b)/m*100.0 < bandPct
}
func pickFastestEntry(es []sweepRankEntry) (int, int, bool, int) {
	maxSpeed := es[0].speed
	for _, e := range es[1:] {
		maxSpeed = max(maxSpeed, e.speed)
	}
	var speedBand []int
	allSameSpeed := true
	for i, e := range es {
		if e.speed != maxSpeed && !tuning.SpeedWithinNoiseBand(e.speed, maxSpeed, tuning.DefaultNoiseBandPct) {
			continue
		}
		speedBand = append(speedBand, i)
		if e.speed != maxSpeed {
			allSameSpeed = false
		}
	}
	minMem := es[speedBand[0]].memory
	for _, idx := range speedBand[1:] {
		minMem = min(minMem, es[idx].memory)
	}
	best, memTied := -1, 0
	for _, idx := range speedBand {
		e := es[idx]
		if !memoryWithinNoiseBand(e.memory, minMem, SweepMemoryNoiseBandPct) {
			continue
		}
		memTied++
		if best < 0 || e.index < es[best].index {
			best = idx
		}
	}
	return best, len(speedBand), allSameSpeed, memTied
}
func drainFastestEntries(es []sweepRankEntry, limit int) []int {
	out := []int{}
	for len(es) > 0 && (limit <= 0 || len(out) < limit) {
		i, _, _, _ := pickFastestEntry(es)
		out, es = append(out, es[i].index), slices.Delete(es, i, i+1)
	}
	return out
}
func pickBestEntry(es []sweepRankEntry) (int, string) {
	maxPassed := es[0].passed
	for _, e := range es[1:] {
		maxPassed = max(maxPassed, e.passed)
	}
	var qIdx []int
	var qTied []sweepRankEntry
	for i, e := range es {
		if e.passed >= maxPassed-SweepTieQuestions {
			qIdx, qTied = append(qIdx, i), append(qTied, e)
		}
	}
	bestLocal, speedTied, allSameSpeed, memTied := pickFastestEntry(qTied)
	switch {
	case len(es) == 1:
		return qIdx[bestLocal], SweepReasonOnlyQualified
	case len(qTied) == 1:
		return qIdx[bestLocal], SweepReasonBestQuality
	case speedTied == 1:
		return qIdx[bestLocal], SweepReasonTieFaster
	case !allSameSpeed || memTied > 1:
		return qIdx[bestLocal], SweepReasonTieWithinNoise
	default:
		return qIdx[bestLocal], SweepReasonTieLowerMemory
	}
}
func RankSweepItems(items []SweepItem, floor float64, inc func(SweepItem) bool) SweepRanking {
	return RankSweepItemsBy(items, floor, SweepSpeedMetricFor(items), inc)
}
func RankSweepItemsBy(items []SweepItem, floor float64, metric string, include func(SweepItem) bool) SweepRanking {
	lossless, lossy, below, unranked := partitionSweepEntries(items, floor, metric, include)
	r := SweepRanking{Qualified: []int{}, BelowFloor: drainFastestEntries(below, 0), Unranked: unranked}
	for _, list := range []*[]sweepRankEntry{&lossless, &lossy} {
		for len(*list) > 0 {
			i, _ := pickBestEntry(*list)
			picked := (*list)[i].index
			r.Qualified, *list = append(r.Qualified, picked), slices.Delete(*list, i, i+1)
		}
	}
	return r
}
func (rec SweepRecord) EffectiveRecommendation() *SweepRecommendation {
	switch {
	case !rec.CanRecommend():
		return nil
	case rec.Recommendation != nil:
		return rec.Recommendation
	case rec.State != SweepStateCompleted || len(rec.Items) == 0:
		return nil
	}
	metric := SweepSpeedMetricFor(rec.Items)
	lossless, lossy, below, _ := partitionSweepEntries(rec.Items, rec.SpeedFloorTPS, metric, nil)
	if len(lossless) == 0 && len(lossy) == 0 {
		return &SweepRecommendation{Nearest: drainFastestEntries(below, sweepNearestCount), SpeedMetric: metric}
	}
	if len(lossless) == 0 {
		i, reason := pickBestEntry(lossy)
		return &SweepRecommendation{Index: ptr(lossy[i].index), Reason: reason, SpeedMetric: metric, Lossy: true}
	}
	i, reason := pickBestEntry(lossless)
	win := lossless[i]
	if len(lossy) > 0 {
		qualified := append(slices.Clone(lossless), lossy...)
		if allBest, allReason := pickBestEntry(qualified); qualified[allBest].lossy || reason == SweepReasonOnlyQualified {
			reason = SweepReasonLosslessPreferred
		} else if qualified[allBest].index == win.index {
			reason = allReason
		}
	}
	return &SweepRecommendation{Index: ptr(win.index), Reason: reason, SpeedMetric: metric}
}
