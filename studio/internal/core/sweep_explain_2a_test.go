package core

import (
	"testing"
	"time"

	"inferyard/internal/catalog"
)

func permuteInts(n int) [][]int {
	base := make([]int, n)
	for i := range n {
		base[i] = i
	}
	var res [][]int
	var gen func(k int)
	gen = func(k int) {
		if k == n {
			cp := make([]int, n)
			copy(cp, base)
			res = append(res, cp)
			return
		}
		for i := k; i < n; i++ {
			base[k], base[i] = base[i], base[k]
			gen(k + 1)
			base[k], base[i] = base[i], base[k]
		}
	}
	gen(0)
	return res
}

func makeRule2AItem(idx int, ctxSize int64, passed int64, speed, memGiB float64, kv string) SweepItem {
	it := makeDoneSweepItem(idx, ctxSize, passed, speed, memGiB, false)
	if kv != "" {
		it.Values = map[RunParamField]string{RunParamKVCacheType: kv}
	}
	return it
}

func TestSweepRule2ALargerContextTieBreakerAndPermutationInvariance(t *testing.T) {
	t.Run("larger_context_wins_across_all_24_permutations", func(t *testing.T) {
		base := []SweepItem{
			makeRule2AItem(0, 2048, 100, 50.5, 6.00, "f16"),
			makeRule2AItem(1, 4096, 100, 50.2, 6.02, "f16"),
			makeRule2AItem(2, 8192, 100, 50.0, 6.03, "f16"),
			makeRule2AItem(3, 16384, 100, 49.8, 6.04, "f16"),
		}
		for _, perm := range permuteInts(len(base)) {
			items := make([]SweepItem, len(base))
			wantIdx := -1
			for pos, orig := range perm {
				it := base[orig]
				it.Index = pos
				items[pos] = it
				if orig == 3 {
					wantIdx = pos
				}
			}
			rec := SweepRecord{
				State:         SweepStateCompleted,
				ReasoningMode: catalog.RecommendationReasoningMode,
				SpeedFloorTPS: 20.0,
				Items:         items,
			}
			eff := rec.EffectiveRecommendation()
			if eff == nil || eff.Index == nil || *eff.Index != wantIdx || eff.Reason != SweepReasonTieWithinNoise {
				t.Fatalf("perm %v: EffectiveRecommendation = %+v, want idx=%d reason=%q", perm, eff, wantIdx, SweepReasonTieWithinNoise)
			}
			ranked := RankSweepItemsWithPreference(items, 20.0, SweepSpeedDecode, SweepPrefRecommended)
			if ranked.Explanation.WinnerIndex == nil || *ranked.Explanation.WinnerIndex != wantIdx {
				t.Fatalf("perm %v: WinnerIndex = %+v, want %d", perm, ranked.Explanation.WinnerIndex, wantIdx)
			}
			if ranked.Explanation.TieBreaker != SweepTieBreakerLargerContext {
				t.Fatalf("perm %v: TieBreaker = %q, want %q", perm, ranked.Explanation.TieBreaker, SweepTieBreakerLargerContext)
			}
			if ranked.Explanation.WinnerContext == nil || *ranked.Explanation.WinnerContext != 16384 {
				t.Fatalf("perm %v: WinnerContext = %+v, want 16384", perm, ranked.Explanation.WinnerContext)
			}
		}
	})

	t.Run("genuine_lower_memory_outside_1pct_band_beats_larger_context", func(t *testing.T) {
		base := []SweepItem{
			makeRule2AItem(0, 2048, 100, 50.0, 6.00, "f16"),
			makeRule2AItem(1, 8192, 100, 50.2, 7.20, "f16"),
		}
		for _, perm := range permuteInts(2) {
			items := []SweepItem{base[perm[0]], base[perm[1]]}
			items[0].Index, items[1].Index = 0, 1
			wantIdx := 0
			if perm[1] == 0 {
				wantIdx = 1
			}
			ranked := RankSweepItemsWithPreference(items, 20.0, SweepSpeedDecode, SweepPrefRecommended)
			if ranked.Explanation.WinnerIndex == nil || *ranked.Explanation.WinnerIndex != wantIdx {
				t.Fatalf("perm %v: expected low-mem idx=%d, got %+v", perm, wantIdx, ranked.Explanation)
			}
			if ranked.Explanation.ReasonCode != SweepReasonTieWithinNoise || ranked.Explanation.TieBreaker != SweepTieBreakerLowerMemory {
				t.Fatalf("perm %v: expected tie_within_noise/lower_memory, got %+v", perm, ranked.Explanation)
			}
		}
	})

	t.Run("equal_context_breaks_tie_by_higher_speed_then_lower_memory_then_stable_key", func(t *testing.T) {
		speedBase := []SweepItem{
			makeRule2AItem(0, 8192, 100, 50.0, 6.00, "f16"),
			makeRule2AItem(1, 8192, 100, 50.8, 6.03, "f16"),
		}
		for _, perm := range permuteInts(2) {
			items := []SweepItem{speedBase[perm[0]], speedBase[perm[1]]}
			items[0].Index, items[1].Index = 0, 1
			wantIdx := 0
			if perm[1] == 1 {
				wantIdx = 1
			}
			ranked := RankSweepItemsWithPreference(items, 20.0, SweepSpeedDecode, SweepPrefRecommended)
			if ranked.Explanation.WinnerIndex == nil || *ranked.Explanation.WinnerIndex != wantIdx || ranked.Explanation.TieBreaker != SweepTieBreakerHigherSpeed {
				t.Fatalf("speed tie perm %v: got %+v, want idx=%d", perm, ranked.Explanation, wantIdx)
			}
		}

		memBase := []SweepItem{
			makeRule2AItem(0, 8192, 100, 50.0, 6.04, "f16"),
			makeRule2AItem(1, 8192, 100, 50.0, 6.00, "f16"),
		}
		for _, perm := range permuteInts(2) {
			items := []SweepItem{memBase[perm[0]], memBase[perm[1]]}
			items[0].Index, items[1].Index = 0, 1
			wantIdx := 0
			if perm[1] == 1 {
				wantIdx = 1
			}
			ranked := RankSweepItemsWithPreference(items, 20.0, SweepSpeedDecode, SweepPrefRecommended)
			if ranked.Explanation.WinnerIndex == nil || *ranked.Explanation.WinnerIndex != wantIdx || ranked.Explanation.TieBreaker != SweepTieBreakerLowerMemory {
				t.Fatalf("mem tie perm %v: got %+v, want idx=%d", perm, ranked.Explanation, wantIdx)
			}
		}

		keyBase := []SweepItem{
			makeRule2AItem(0, 8192, 100, 50.0, 6.00, "q8_0"),
			makeRule2AItem(1, 8192, 100, 50.0, 6.00, "f16"),
		}
		for _, perm := range permuteInts(2) {
			items := []SweepItem{keyBase[perm[0]], keyBase[perm[1]]}
			items[0].Index, items[1].Index = 0, 1
			wantIdx := 0
			if perm[1] == 1 {
				wantIdx = 1
			}
			ranked := RankSweepItemsWithPreference(items, 20.0, SweepSpeedDecode, SweepPrefRecommended)
			if ranked.Explanation.WinnerIndex == nil || *ranked.Explanation.WinnerIndex != wantIdx || ranked.Explanation.TieBreaker != SweepTieBreakerStableKey {
				t.Fatalf("stable key perm %v: got %+v, want idx=%d", perm, ranked.Explanation, wantIdx)
			}
		}
	})

	t.Run("context_extracted_from_axis_values_when_request_context_empty", func(t *testing.T) {
		a := makeRule2AItem(0, 0, 100, 50.2, 6.00, "f16")
		a.Values[SweepAxisContextSize] = "4096"
		b := makeRule2AItem(1, 0, 100, 50.0, 6.02, "f16")
		b.Values[SweepAxisContextSize] = "16384"
		ranked := RankSweepItemsWithPreference([]SweepItem{a, b}, 20.0, SweepSpeedDecode, SweepPrefRecommended)
		if ranked.Explanation.WinnerIndex == nil || *ranked.Explanation.WinnerIndex != 1 || ranked.Explanation.TieBreaker != SweepTieBreakerLargerContext {
			t.Fatalf("axis value context tie-break failed: %+v", ranked.Explanation)
		}
	})
}

func TestSweepProgressPopulatesCurrentCaseStartedAtAndSkipInfo(t *testing.T) {
	base := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
	itemStart := base.Format(time.RFC3339Nano)
	caseStart := base.Add(15 * time.Second).Format(time.RFC3339Nano)
	rec := SweepRecord{
		ID:        "sweep-live-startat",
		State:     SweepStateRunning,
		CreatedAt: itemStart,
		Items: []SweepItem{
			{
				SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemRunning},
				TaskID:        "task-live-0",
				RunID:         "run-live-0",
				StartedAt:     itemStart,
			},
		},
	}
	detail := &RunTaskDetail{
		Task: RunTask{TaskId: "task-live-0", State: "running", RunId: ptr("run-live-0"), StartedAt: &itemStart},
		Progress: &RunProgress{
			Phase:              ptr("formal"),
			Done:               1,
			Total:              ptr(int64(10)),
			CurrentCaseId:      ptr("zh-math-02"),
			CanSkipCurrentCase: true,
			Cases: []CaseProgress{
				{CaseId: "zh-math-01", State: "completed", DurationMs: ptr(15000.0)},
				{CaseId: "zh-math-02", State: "running", StartedAt: &caseStart},
			},
		},
	}
	prog := BuildSweepItemLiveProgress(rec, rec.Items[0], detail, base.Add(22*time.Second))
	if prog == nil || prog.TaskID != "task-live-0" || prog.RunID != "run-live-0" || !prog.CanSkipCurrentCase {
		t.Fatalf("unexpected live progress metadata: %+v", prog)
	}
	if prog.CurrentCaseStartedAt == nil || *prog.CurrentCaseStartedAt != caseStart {
		t.Fatalf("expected CurrentCaseStartedAt=%q, got %+v", caseStart, prog.CurrentCaseStartedAt)
	}
	if prog.CurrentCaseElapsedMS == nil || *prog.CurrentCaseElapsedMS != 7000 {
		t.Fatalf("expected CurrentCaseElapsedMS=7000, got %+v", prog.CurrentCaseElapsedMS)
	}
}
