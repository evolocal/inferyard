package core

import (
	"encoding/json"
	"fmt"
	"inferyard/internal/catalog"
	"math"
	"slices"
	"strings"
)

const (
	SweepTieQuestions    = catalog.TieQuestions
	SweepDefaultPromoteK = 3
	sweepNearestCount    = 3

	SweepReasonOnlyQualified  = "only_qualified"
	SweepReasonBestQuality    = "best_quality"
	SweepReasonTieFaster      = "tie_faster"
	SweepReasonTieLowerMemory = "tie_lower_memory"

	SweepSpeedDecode = CompareSpeedDecode
	SweepSpeedOutput = CompareSpeedOutput
)

type SweepRecommendation struct {
	Index       *int   `json:"index,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Nearest     []int  `json:"nearest,omitempty"`
	SpeedMetric string `json:"speed_metric,omitempty"`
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
}

func sweepEntry(it SweepItem, metric string) (sweepRankEntry, bool) {
	passed, okPassed := sweepPassed(it.Metrics)
	speed := SweepSpeedTPS(it.Metrics, metric)
	if !okPassed || speed == nil || math.IsNaN(*speed) || it.Metrics.PeakMemoryBytes == nil {
		return sweepRankEntry{}, false
	}
	return sweepRankEntry{index: it.Index, passed: passed, speed: *speed, memory: *it.Metrics.PeakMemoryBytes}, true
}

func SweepUnranked(it SweepItem, metric string) bool {
	_, ok := sweepEntry(it, metric)
	return it.Status == SweepItemDone && !ok
}

func fasterOrLighter(a, b sweepRankEntry) bool {
	if a.speed != b.speed {
		return a.speed > b.speed
	}
	if a.memory != b.memory {
		return a.memory < b.memory
	}
	return a.index < b.index
}

func pickBest(es []sweepRankEntry) (int, string) {
	maxPassed := es[0].passed
	for _, e := range es[1:] {
		maxPassed = max(maxPassed, e.passed)
	}
	best, tied := -1, 0
	for i, e := range es {
		if e.passed < maxPassed-SweepTieQuestions {
			continue
		}
		tied++
		if best < 0 || fasterOrLighter(e, es[best]) {
			best = i
		}
	}
	if len(es) == 1 {
		return best, SweepReasonOnlyQualified
	}
	if tied == 1 {
		return best, SweepReasonBestQuality
	}
	for i, e := range es {
		if i != best && e.passed >= maxPassed-SweepTieQuestions && e.speed == es[best].speed {
			return best, SweepReasonTieLowerMemory
		}
	}
	return best, SweepReasonTieFaster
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
	for len(qualified) > 0 {
		i, _ := pickBest(qualified)
		r.Qualified = append(r.Qualified, qualified[i].index)
		qualified = slices.Delete(qualified, i, i+1)
	}
	slices.SortStableFunc(below, func(a, b sweepRankEntry) int {
		if fasterOrLighter(a, b) {
			return -1
		}
		return 1
	})
	for _, e := range below {
		r.BelowFloor = append(r.BelowFloor, e.index)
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
		i, reason := pickBest(qualified)
		return SweepRecommendation{Index: ptr(qualified[i].index), Reason: reason, SpeedMetric: metric}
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
