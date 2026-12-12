package core

import (
	"context"
	"slices"
	"testing"
)

func comboAssets() ([]EngineAsset, []ModelAsset) {
	engines := []EngineAsset{{Name: "llama", Family: "llama-cpp"}, {Name: "vllm", Family: "vllm"}}
	models := []ModelAsset{
		{Name: "a.gguf", Format: "gguf", Available: true, ContextLength: ptr(int64(4096))},
		{Name: "b.gguf", Format: "gguf", Available: true},
		{Name: "c-hf", Format: "directory", Available: true},
	}
	return engines, models
}

func comboRunnerRecord(id string, contexts ...int64) SweepRecord {
	rec := sweepRunnerRecord(id, contexts...)
	rec.ReasoningMode = ReasoningModeOn
	rec.Mode, rec.Axes, rec.SpeedFloorTPS = SweepModeCombo, nil, 20
	rec.Combo = &SweepCombo{
		Engines: []string{"e"}, Models: []string{"m"}, ContextSize: 8192, PromoteK: 2, TieQuestions: SweepTieQuestions,
		Round2Axes: []SweepFamilyAxes{{Family: "llama-cpp", Axes: []SweepAxis{{Field: RunParamThreads, Values: []string{"1", "2"}}}}},
	}
	for i := range rec.Items {
		rec.Items[i].Round, rec.Items[i].Family = sweepComboRound, "llama-cpp"
	}
	return rec
}

func comboMetrics(passed int64, speed float64) ReportCompareMetrics {
	return ReportCompareMetrics{Passed: ptr(passed), OutputTokensPerSecond: ptr(speed), PeakMemoryBytes: ptr(float64(1 << 30))}
}

func rankItem(idx int, passed int64, speed float64) SweepItem {
	m := comboMetrics(passed, speed)
	return SweepItem{SweepPlanItem: SweepPlanItem{Index: idx, Status: SweepItemDone}, Metrics: &m}
}

func withMemory(it SweepItem, gib float64) SweepItem {
	it.Metrics.PeakMemoryBytes = ptr(gib * (1 << 30))
	return it
}

func withDecode(it SweepItem, tps float64) SweepItem {
	it.Metrics.DecodeTokensPerSecond = ptr(tps)
	return it
}

func TestBuildSweepCombosExcludesIncompatibleAndBoundsRound2(t *testing.T) {
	engines, models := comboAssets()
	req, apiErr := NormalizeSweepComboRequest(SweepComboRequest{
		Engines: []string{"llama", "vllm"}, Models: []string{"a.gguf", "b.gguf", "c-hf"},
		Round2Axes: []SweepFamilyAxes{
			{Family: "llama-cpp", Axes: []SweepAxis{{Field: RunParamThreads, Values: []string{"2", "4"}}}},
			{Family: "vllm", Axes: []SweepAxis{{Field: RunParamGPUMemoryUtil, Values: []string{"0.8", "0.85", "0.9"}}}},
		},
	})
	mustAPI(t, apiErr)
	if req.ContextSize != SweepDefaultComboContext || req.PromoteK != SweepDefaultPromoteK {
		t.Fatalf("defaults %+v", req)
	}
	plan := BuildSweepCombos(req, engines, models)
	if len(plan.Items) != 6 {
		t.Fatalf("items %d", len(plan.Items))
	}
	var pending []string
	for _, it := range plan.Items {
		if it.Status == SweepItemPending {
			pending = append(pending, it.Request.Engine+"/"+it.Request.Model)
		} else if it.Reason != SweepExcludeIncompatible {
			t.Fatalf("unexpected exclusion %+v", it)
		}
	}
	if !slices.Equal(pending, []string{"llama/a.gguf", "llama/b.gguf", "vllm/c-hf"}) ||
		plan.Items[0].Request.ContextSize != 4096 || plan.Items[1].Request.ContextSize != SweepDefaultComboContext || plan.Items[5].Family != "vllm" {
		t.Fatalf("pending=%v items=%+v", pending, plan.Items)
	}
	if err := FinishSweepComboPlan(req, &plan); err != nil || plan.Round2Max != 7 {
		t.Fatalf("round2 max %d err %v", plan.Round2Max, err)
	}
	req.PromoteK = 1
	if err := FinishSweepComboPlan(req, &plan); err != nil || plan.Round2Max != 3 {
		t.Fatalf("round2 max k=1 %d err %v", plan.Round2Max, err)
	}
}

func TestNormalizeSweepComboRequestRejectsBadInput(t *testing.T) {
	many := make([]string, 25)
	for i := range many {
		many[i] = string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	for code, req := range map[string]SweepComboRequest{
		"invalid_input":   {Engines: []string{"e", "e"}, Models: []string{"m"}},
		"sweep_too_large": {Engines: []string{"e"}, Models: many},
	} {
		if _, err := NormalizeSweepComboRequest(req); err == nil || err.Code != code {
			t.Errorf("%s: got %v", code, err)
		}
	}
	if _, err := NormalizeSweepComboRequest(SweepComboRequest{
		Engines: []string{"e"}, Models: []string{"m"},
		Round2Axes: []SweepFamilyAxes{{Family: "mlx-lm", Axes: []SweepAxis{{Field: SweepAxisContextSize, Values: []string{"4096"}}}}},
	}); err == nil {
		t.Fatal("round-2 axes accepted for untunable engine family")
	}
}

func TestComboSweepPromotesTopKIntoRound2AndRecommends(t *testing.T) {
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	f.keyFor = func(req StandaloneStartRequest) int64 {
		if req.Threads != nil {
			return req.ContextSize + int64(*req.Threads)
		}
		return req.ContextSize
	}
	f.metrics = map[int64]ReportCompareMetrics{
		1000: comboMetrics(100, 30), 2000: comboMetrics(90, 50), 3000: comboMetrics(119, 10),
		1001: comboMetrics(100, 35), 1002: comboMetrics(99, 45),
	}
	waitSweepDone(t, startFakeSweep(t, env.s, f, comboRunnerRecord("combo", 1000, 2000, 3000)))
	got, apiErr := env.s.LoadSweep("combo")
	mustAPI(t, apiErr)
	if got.State != SweepStateCompleted || !slices.Equal(got.Combo.Promoted, []int{0, 1}) || got.Combo.PromotedAt == "" ||
		!slices.Equal(f.started, []string{"svc-1000", "svc-2000", "svc-3000", "svc-1001", "svc-1002", "svc-2001", "svc-2002"}) {
		t.Fatalf("combo mismatch: state=%s combo=%+v started=%v", got.State, got.Combo, f.started)
	}
	for _, it := range got.Items[3:] {
		if it.Round != sweepParamRound || it.Parent == nil || it.Status != SweepItemDone {
			t.Fatalf("round-2 item %+v", it)
		}
	}
	if *got.Items[3].Parent != 0 || *got.Items[5].Parent != 1 || got.Items[6].Index != 6 ||
		got.Recommendation == nil || got.Recommendation.Index == nil || *got.Recommendation.Index != 4 || got.Recommendation.Reason != SweepReasonTieFaster {
		t.Fatalf("round-2 parents/rec %+v %+v", got.Items[3:], got.Recommendation)
	}
}

func TestComboSweepWithoutQualifiedStillTunesClosestAndReportsNearest(t *testing.T) {
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	f.metrics = map[int64]ReportCompareMetrics{1000: comboMetrics(100, 5), 2000: comboMetrics(100, 15), 3000: comboMetrics(100, 10)}
	rec := comboRunnerRecord("slow", 1000, 2000, 3000)
	rec.Combo.Round2Axes = nil
	waitSweepDone(t, startFakeSweep(t, env.s, f, rec))
	got, _ := env.s.LoadSweep("slow")
	if !slices.Equal(got.Combo.Promoted, []int{1, 2}) || len(got.Items) != 3 ||
		got.Recommendation == nil || got.Recommendation.Index != nil || !slices.Equal(got.Recommendation.Nearest, []int{1, 2, 0}) {
		t.Fatalf("unexpected slow combo result: %+v", got)
	}
}

func TestSweepWithoutThinkingKeepsMeasurementsOnly(t *testing.T) {
	for _, mode := range []string{ReasoningModeOff, ""} {
		env, target := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
		rec := comboRunnerRecord("unranked", 1000, 2000)
		rec.ReasoningMode = mode
		target.metrics = map[int64]ReportCompareMetrics{1000: comboMetrics(119, 45), 2000: comboMetrics(60, 45)}
		waitSweepDone(t, startFakeSweep(t, env.s, target, rec))
		got, err := env.s.LoadSweep(rec.ID)
		mustAPI(t, err)
		if got.State != SweepStateCompleted || len(got.Items) != 2 || len(got.Combo.Promoted) != 0 || hasOpenSweepItems(&got) || got.Recommendation != nil {
			t.Fatalf("mode %q triggered promotion or recommendation: %+v", mode, got.Combo)
		}
		if passed, ok := sweepPassed(got.Items[0].Metrics); !ok || passed != 119 {
			t.Fatalf("mode %q lost the original result", mode)
		}
		got.Mode, got.Combo = "", nil
		completeSweep(&got)
		if got.Recommendation != nil {
			t.Fatalf("parameter sweep with mode %q recommended a configuration", mode)
		}
		got.Recommendation = &SweepRecommendation{Index: ptr(0)}
		mustAPI(t, env.s.saveSweep(&got))
		old, err := env.s.LoadSweep(got.ID)
		mustAPI(t, err)
		if old.Recommendation != nil || old.Items[0].Metrics == nil {
			t.Fatalf("historical mode %q must only expose the measurements", mode)
		}
	}
}

func TestComboSweepAwaitingPromotionCountsAsOpen(t *testing.T) {
	rec := comboRunnerRecord("open", 1000)
	rec.Items[0].Status = SweepItemDone
	if !hasOpenSweepItems(&rec) {
		t.Fatal("unpromoted combo batch must resume as interrupted")
	}
	rec.Combo.PromotedAt = now()
	if hasOpenSweepItems(&rec) {
		t.Fatal("promoted batch with settled items is still open")
	}
}

func TestStartSweepComboPlansRoundOneOnRealRegistry(t *testing.T) {
	const gib = int64(1 << 30)
	s, _, engine := setupMultiServiceTestEnv(t, map[string]int64{"small.gguf": gib, "huge.gguf": 80 * gib}, appleHWJSON(32, 30))
	s.sweepTarget = newFakeSweepTarget()
	rec, apiErr := s.StartSweep(context.Background(), SweepStartRequest{Combo: &SweepComboRequest{
		Engines: []string{engine}, Models: []string{"small.gguf", "huge.gguf"}, ContextSize: 4096, PromoteK: 1,
		Round2Axes: []SweepFamilyAxes{{Family: "llama-cpp", Axes: []SweepAxis{{Field: SweepAxisContextSize, Values: []string{"2048", "4096"}}}}},
	}})
	mustAPI(t, apiErr)
	s.waitSweepDone()
	got, apiErr := s.LoadSweep(rec.ID)
	mustAPI(t, apiErr)
	if !got.IsCombo() || len(got.Hardware.Hardware) == 0 || got.Base.Model != "small.gguf" || got.State != SweepStateCompleted ||
		got.Items[0].Round != sweepComboRound || got.Items[1].Status != SweepItemExcluded || got.Items[1].Reason != SweepExcludeMemoryExceeded ||
		len(got.Items) != 3 || got.Items[2].Request.ContextSize != 2048 || !slices.Equal(got.Combo.Promoted, []int{0}) ||
		got.Recommendation == nil || got.Recommendation.Index == nil {
		t.Fatalf("unexpected combo run record: %+v", got)
	}
}

func TestRecommendSweepAppliesFloorQualityAndTieRules(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		items        []SweepItem
		want         int
	}{
		{"floor gates quality", SweepReasonOnlyQualified, []SweepItem{rankItem(0, 118, 12), rankItem(1, 100, 25)}, 1},
		{"quality first beyond tie window", SweepReasonBestQuality, []SweepItem{rankItem(0, 100, 90), rankItem(1, 103, 21)}, 1},
		{"tie within two questions picks faster", SweepReasonTieFaster, []SweepItem{rankItem(0, 102, 30), rankItem(1, 100, 45)}, 1},
		{"equal speed picks lower memory", SweepReasonTieLowerMemory, []SweepItem{withMemory(rankItem(0, 100, 30), 6), withMemory(rankItem(1, 101, 30), 4)}, 1},
		{"floor is inclusive", SweepReasonOnlyQualified, []SweepItem{rankItem(0, 90, 20), rankItem(1, 119, 19.9)}, 0},
	} {
		if got := recommendSweep(tc.items, 20); got.Index == nil || *got.Index != tc.want || got.Reason != tc.reason {
			t.Errorf("%s: got %+v want #%d %s", tc.name, got, tc.want, tc.reason)
		}
	}
}

func TestRankSweepItemsKeepsMissingMetricsOutOfRanking(t *testing.T) {
	incomplete, noSpeed, failed, noMemory := rankItem(2, 119, 99), rankItem(3, 110, 0), rankItem(4, 120, 99), rankItem(6, 118, 50)
	incomplete.Metrics.QualityComplete, noSpeed.Metrics.OutputTokensPerSecond, failed.Status, noMemory.Metrics.PeakMemoryBytes = ptr(false), nil, SweepItemFailed, nil
	items := []SweepItem{rankItem(0, 90, 30), rankItem(1, 95, 10), incomplete, noSpeed, failed, rankItem(5, 80, 15), noMemory}
	r := RankSweepItems(items, 20, nil)
	if !slices.Equal(r.Qualified, []int{0}) || !slices.Equal(r.BelowFloor, []int{5, 1}) || !slices.Equal(r.Unranked, []int{2, 3, 6}) || !slices.Equal(SweepPromotion(r, 2), []int{0, 5}) {
		t.Fatalf("ranking %+v", r)
	}
	if r1 := RankSweepItems(items, 20, func(it SweepItem) bool { return it.Index < 2 }); !slices.Equal(r1.Qualified, []int{0}) || !slices.Equal(r1.BelowFloor, []int{1}) {
		t.Fatalf("filtered ranking %+v", r1)
	}
}

func TestRankSweepItemsOrdersRepeatedlyByRule(t *testing.T) {
	items := []SweepItem{rankItem(0, 110, 30), rankItem(1, 109, 50), rankItem(2, 100, 80), rankItem(3, 107, 70)}
	if r := RankSweepItems(items, 20, nil); !slices.Equal(r.Qualified, []int{1, 0, 3, 2}) {
		t.Fatalf("order %v", r.Qualified)
	}
}

func TestRecommendSweepWithoutQualifiedListsNearestThree(t *testing.T) {
	items := []SweepItem{rankItem(0, 100, 5), rankItem(1, 100, 18), rankItem(2, 100, 12), rankItem(3, 100, 19), rankItem(4, 100, 1)}
	if got := recommendSweep(items, 20); got.Index != nil || got.Reason != "" || !slices.Equal(got.Nearest, []int{3, 1, 2}) {
		t.Fatalf("no-qualified recommendation %+v", got)
	}
}

func TestSweepRanksByDecodeOnlyWhenEveryItemHasIt(t *testing.T) {
	if got := recommendSweep([]SweepItem{withDecode(rankItem(0, 110, 6), 32), withDecode(rankItem(1, 90, 25), 40)}, 20); got.SpeedMetric != SweepSpeedDecode || got.Index == nil || *got.Index != 0 {
		t.Fatalf("decode batch: %+v", got)
	}
	if mixed := recommendSweep([]SweepItem{withDecode(rankItem(0, 110, 6), 32), rankItem(1, 90, 25)}, 20); mixed.SpeedMetric != SweepSpeedOutput || mixed.Index == nil || *mixed.Index != 1 {
		t.Fatalf("mixed batch must not mix metrics: %+v", mixed)
	}
	if SweepSpeedMetricFor(nil) != SweepSpeedOutput {
		t.Fatal("empty batch should default to output throughput")
	}
}

func TestSweepDisplayMetricHonoursTheSavedRecommendation(t *testing.T) {
	items := []SweepItem{withDecode(rankItem(0, 110, 6), 32)}
	if SweepDisplayMetric(SweepRecord{Items: items}) != SweepSpeedDecode ||
		SweepDisplayMetric(SweepRecord{Items: items, Recommendation: &SweepRecommendation{Nearest: []int{0}}}) != SweepSpeedOutput ||
		SweepDisplayMetric(SweepRecord{Items: items, Recommendation: &SweepRecommendation{SpeedMetric: SweepSpeedDecode}}) != SweepSpeedDecode {
		t.Fatal("SweepDisplayMetric mismatch")
	}
}
