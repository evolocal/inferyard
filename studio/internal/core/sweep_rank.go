package core

import (
	"encoding/json"
	"fmt"
	"inferyard/internal/catalog"
	"inferyard/internal/tuning"
	"math"
	"slices"
	"strings"
)

const (
	SweepTieQuestions    = catalog.TieQuestions
	SweepDefaultPromoteK = 3
	sweepNearestCount    = 3

	SweepReasonOnlyQualified     = "only_qualified"
	SweepReasonBestQuality       = "best_quality"
	SweepReasonTieFaster         = "tie_faster"
	SweepReasonTieLowerMemory    = "tie_lower_memory"
	SweepReasonTieWithinNoise    = "tie_within_noise"
	SweepReasonLosslessPreferred = "lossless_preferred"

	SweepSpeedDecode = CompareSpeedDecode
	SweepSpeedOutput = CompareSpeedOutput
)

type SweepRecommendation struct {
	Index       *int   `json:"index,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Nearest     []int  `json:"nearest,omitempty"`
	SpeedMetric string `json:"speed_metric,omitempty"`
	Lossy       bool   `json:"lossy,omitempty"`
}

type SweepRanking struct {
	Qualified  []int `json:"qualified"`
	BelowFloor []int `json:"below_floor"`
	Unranked   []int `json:"unranked"`
}

func SweepSpeedMetricFor(items []SweepItem) string {
	seen := false
	for _, it := range items {
		if it.Status != SweepItemDone || it.Metrics == nil {
			continue
		}
		if it.Metrics.DecodeTokensPerSecond == nil {
			return SweepSpeedOutput
		}
		seen = true
	}
	if !seen {
		return SweepSpeedOutput
	}
	return SweepSpeedDecode
}

func SweepSpeedTPS(m *ReportCompareMetrics, metric string) *float64 { return CompareSpeed(m, metric) }

func sweepPassed(m *ReportCompareMetrics) (int64, bool) {
	if m == nil || m.Passed == nil || (m.QualityComplete != nil && !*m.QualityComplete) {
		return 0, false
	}
	return *m.Passed, true
}

type sweepRankEntry struct {
	index         int
	passed        int64
	speed, memory float64
	lossy         bool
}

func sweepEntry(it SweepItem, metric string) (sweepRankEntry, bool) {
	if it.ParamMismatchCount > 0 || it.NoiseStatus == tuning.NoisePaused {
		return sweepRankEntry{}, false
	}
	passed, okPassed := sweepPassed(it.Metrics)
	speed := SweepSpeedTPS(it.Metrics, metric)
	if !okPassed || speed == nil || math.IsNaN(*speed) || it.Metrics.PeakMemoryBytes == nil {
		return sweepRankEntry{}, false
	}
	return sweepRankEntry{
		index:  it.Index,
		passed: passed,
		speed:  *speed,
		memory: *it.Metrics.PeakMemoryBytes,
		lossy:  it.Lossy,
	}, true
}

func SweepUnranked(it SweepItem, metric string) bool {
	_, ok := sweepEntry(it, metric)
	return it.Status == SweepItemDone && !ok
}

func lighterOrEarlier(a, b sweepRankEntry) bool {
	if a.memory != b.memory {
		return a.memory < b.memory
	}
	return a.index < b.index
}

func speedTiedToMax(speed, maxSpeed float64) bool {
	return speed == maxSpeed || tuning.SpeedWithinNoiseBand(speed, maxSpeed, tuning.DefaultNoiseBandPct)
}

func pickFastest(es []sweepRankEntry) (int, int, bool) {
	maxSpeed := es[0].speed
	for _, e := range es[1:] {
		maxSpeed = max(maxSpeed, e.speed)
	}
	best, speedTied := -1, 0
	allSameSpeed := true
	for i, e := range es {
		if !speedTiedToMax(e.speed, maxSpeed) {
			continue
		}
		speedTied++
		if e.speed != maxSpeed {
			allSameSpeed = false
		}
		if best < 0 || lighterOrEarlier(e, es[best]) {
			best = i
		}
	}
	return best, speedTied, allSameSpeed
}

func splitLossyTrack(entries []sweepRankEntry) (lossless, lossy []sweepRankEntry) {
	for _, e := range entries {
		if e.lossy {
			lossy = append(lossy, e)
		} else {
			lossless = append(lossless, e)
		}
	}
	return lossless, lossy
}

func pickBest(es []sweepRankEntry) (int, string) {
	maxPassed := es[0].passed
	for _, e := range es[1:] {
		maxPassed = max(maxPassed, e.passed)
	}
	qTiedIdx := make([]int, 0, len(es))
	qTied := make([]sweepRankEntry, 0, len(es))
	for i, e := range es {
		if e.passed >= maxPassed-SweepTieQuestions {
			qTiedIdx = append(qTiedIdx, i)
			qTied = append(qTied, e)
		}
	}
	bestLocal, speedTied, allSameSpeed := pickFastest(qTied)
	best := qTiedIdx[bestLocal]

	if len(es) == 1 {
		return best, SweepReasonOnlyQualified
	}
	if len(qTied) == 1 {
		return best, SweepReasonBestQuality
	}
	if speedTied == 1 {
		return best, SweepReasonTieFaster
	}
	if !allSameSpeed {
		return best, SweepReasonTieWithinNoise
	}
	return best, SweepReasonTieLowerMemory
}

func SweepDisplayMetric(rec SweepRecord) string {
	if rec.Recommendation != nil {
		if rec.Recommendation.SpeedMetric != "" {
			return rec.Recommendation.SpeedMetric
		}
		return SweepSpeedOutput
	}
	return SweepSpeedMetricFor(rec.Items)
}

func RankSweepItems(items []SweepItem, floor float64, include func(SweepItem) bool) SweepRanking {
	return RankSweepItemsBy(items, floor, SweepSpeedMetricFor(items), include)
}

func RankSweepItemsBy(items []SweepItem, floor float64, metric string, include func(SweepItem) bool) SweepRanking {
	r := SweepRanking{Qualified: []int{}, BelowFloor: []int{}, Unranked: []int{}}
	var qualified, below []sweepRankEntry
	for _, it := range items {
		if it.Status != SweepItemDone || (include != nil && !include(it)) {
			continue
		}
		e, ok := sweepEntry(it, metric)
		switch {
		case !ok:
			r.Unranked = append(r.Unranked, it.Index)
		case e.speed >= floor:
			qualified = append(qualified, e)
		default:
			below = append(below, e)
		}
	}
	lossless, lossy := splitLossyTrack(qualified)
	for len(lossless) > 0 {
		i, _ := pickBest(lossless)
		r.Qualified = append(r.Qualified, lossless[i].index)
		lossless = slices.Delete(lossless, i, i+1)
	}
	for len(lossy) > 0 {
		i, _ := pickBest(lossy)
		r.Qualified = append(r.Qualified, lossy[i].index)
		lossy = slices.Delete(lossy, i, i+1)
	}
	for len(below) > 0 {
		i, _, _ := pickFastest(below)
		r.BelowFloor = append(r.BelowFloor, below[i].index)
		below = slices.Delete(below, i, i+1)
	}
	return r
}

func SweepPromotion(r SweepRanking, k int) []int {
	all := append(slices.Clone(r.Qualified), r.BelowFloor...)
	return all[:min(k, len(all))]
}

func (rec SweepRecord) CanRecommend() bool {
	return rec.ReasoningMode == catalog.RecommendationReasoningMode
}

// EffectiveRecommendation also covers completed batches saved without a winner.
func (rec SweepRecord) EffectiveRecommendation() *SweepRecommendation {
	if !rec.CanRecommend() {
		return nil
	}
	if rec.Recommendation != nil {
		return rec.Recommendation
	}
	if rec.State != SweepStateCompleted || len(rec.Items) == 0 {
		return nil
	}
	r := recommendSweep(rec.Items, rec.SpeedFloorTPS)
	return &r
}

func recommendSweep(items []SweepItem, floor float64) SweepRecommendation {
	metric := SweepSpeedMetricFor(items)
	var qualified []sweepRankEntry
	for _, it := range items {
		if it.Status == SweepItemDone {
			if e, ok := sweepEntry(it, metric); ok && e.speed >= floor {
				qualified = append(qualified, e)
			}
		}
	}
	if len(qualified) > 0 {
		lossless, lossy := splitLossyTrack(qualified)
		if len(lossless) == 0 {
			i, reason := pickBest(lossy)
			return SweepRecommendation{Index: ptr(lossy[i].index), Reason: reason, SpeedMetric: metric, Lossy: true}
		}
		i, reason := pickBest(lossless)
		win := lossless[i]
		if len(lossy) > 0 {
			allBest, allReason := pickBest(qualified)
			switch {
			case qualified[allBest].lossy:
				reason = SweepReasonLosslessPreferred
			case qualified[allBest].index == win.index:
				reason = allReason
			case reason == SweepReasonOnlyQualified:
				reason = SweepReasonLosslessPreferred
			}
		}
		return SweepRecommendation{Index: ptr(win.index), Reason: reason, SpeedMetric: metric}
	}
	below := RankSweepItems(items, floor, nil).BelowFloor
	return SweepRecommendation{Nearest: slices.Clone(below[:min(sweepNearestCount, len(below))]), SpeedMetric: metric}
}

type sweepHardwareKey struct {
	Memory int64
	GPUs   []string
}

func hardwareKeyOf(raw json.RawMessage) (sweepHardwareKey, bool) {
	var doc struct {
		MemoryTotalBytes int64 `json:"memory_total_bytes"`
		GPU              struct {
			Devices []struct {
				Name             string `json:"name"`
				MemoryTotalBytes int64  `json:"memory_total_bytes"`
			} `json:"devices"`
		} `json:"gpu"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return sweepHardwareKey{}, false
	}
	key := sweepHardwareKey{Memory: doc.MemoryTotalBytes}
	for _, d := range doc.GPU.Devices {
		key.GPUs = append(key.GPUs, fmt.Sprintf("%s|%d", strings.TrimSpace(d.Name), d.MemoryTotalBytes))
	}
	slices.Sort(key.GPUs)
	return key, true
}

func SweepHardwareStale(rec SweepRecord, currentDevice json.RawMessage, engineVersions map[string]string) bool {
	cur := extractHardware(currentDevice)
	if cur == nil {
		return false
	}
	then, okThen := hardwareKeyOf(rec.Hardware.Hardware)
	nowKey, okNow := hardwareKeyOf(cur)
	if !okThen || !okNow {
		return false
	}
	if then.Memory != nowKey.Memory || !slices.Equal(then.GPUs, nowKey.GPUs) {
		return true
	}
	want := rec.Hardware.EngineVersions
	if v := rec.Hardware.EngineVersion; v != "" {
		want = map[string]string{rec.Base.Engine: v}
	}
	for name, v := range want {
		if got, ok := engineVersions[name]; !ok || got != v {
			return true
		}
	}
	return false
}

func (s *Service) SweepHardwareStale(rec SweepRecord) bool {
	var device json.RawMessage
	var engines []EngineAsset
	if isLocalNode(rec.NodeID) {
		device, engines = s.Device().Snapshot, s.Registry().Engines
	} else {
		snap, apiErr := s.Node(rec.NodeID)
		if apiErr != nil {
			return false
		}
		reg, _, _ := projectNodeRegistry(snap)
		device, engines = snap.DeviceSnapshot.Snapshot, reg.Engines
	}
	versions := make(map[string]string, len(engines))
	for _, e := range engines {
		versions[e.Name] = e.Version
	}
	return SweepHardwareStale(rec, device, versions)
}
