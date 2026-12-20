package analysis

import (
	"math"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/tuning"
)

func TestAnalyzeTuningComparisonRejectsCaseSetMismatch(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	t.Run("rejects when side A runs 3 cases and side B runs 1 case from same bundle", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(t, config.TuningScheduleABBA, nil, []string{"-fa", "on"}, 32768, 32768)
		runsRoot := t.TempDir()
		dirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			cids := []string{"case-01", "case-02", "case-03"}
			if slot.Side == "b" {
				cids = []string{"case-01"}
			}
			dirs[i] = sealTuningTrialFixture(t, runsRoot, env.bundle, tuningTrialFixtureSpec{
				runID:      slot.WorkloadID,
				cfg:        cfg,
				runtimeDoc: env.runtimeDoc,
				bindingDoc: bind,
				caseIDs:    cids,
				decodeTPS:  50.0 + float64(i)*5.0,
			})
		}

		_, err := AnalyzeTuningComparison(env.frozen, dirs, TuningCompareOptions{})
		if err == nil || !strings.Contains(err.Error(), "tuning_compare_case_set_mismatch") {
			t.Fatalf("expected tuning_compare_case_set_mismatch, got %v", err)
		}
	})

	t.Run("rejects when blocks have same case count but different case_id sets", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(t, config.TuningScheduleABBA, nil, []string{"-fa", "on"}, 32768, 32768)
		runsRoot := t.TempDir()
		dirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			cids := []string{"case-01", "case-02", "case-03"}
			if slot.Side == "b" {
				cids = []string{"case-01", "case-02", "case-04"}
			}
			dirs[i] = sealTuningTrialFixture(t, runsRoot, env.bundle, tuningTrialFixtureSpec{
				runID:      slot.WorkloadID,
				cfg:        cfg,
				runtimeDoc: env.runtimeDoc,
				bindingDoc: bind,
				caseIDs:    cids,
				decodeTPS:  60.0,
			})
		}

		_, err := AnalyzeTuningComparison(env.frozen, dirs, TuningCompareOptions{})
		if err == nil || !strings.Contains(err.Error(), "tuning_compare_case_set_mismatch") {
			t.Fatalf("expected tuning_compare_case_set_mismatch for disjoint sets, got %v", err)
		}
	})

	t.Run("rejects block with zero executed cases", func(t *testing.T) {
		err := validateTuningBlockCaseSets([]*extractedTuningBlock{
			{summary: TuningBlockSummary{Block: 1, Side: "a"}, caseIDs: map[string]struct{}{}},
			{summary: TuningBlockSummary{Block: 2, Side: "b"}, caseIDs: map[string]struct{}{}},
		})
		if err == nil || !strings.Contains(err.Error(), "tuning_compare_case_set_mismatch") {
			t.Fatalf("expected tuning_compare_case_set_mismatch for empty case set, got %v", err)
		}
	})
}

func TestAnalyzeTuningComparisonPerCasePairedSignRate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	t.Run("median improves 150 to 165 while 2 of 3 cases regress downgrades to leaning", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(t, config.TuningScheduleABBA, nil, []string{"-fa", "on"}, 32768, 32768)
		runsRoot := t.TempDir()
		caseIDs := []string{"case-01", "case-02", "case-03"}
		speedsA := map[string]float64{"case-01": 130.0, "case-02": 150.0, "case-03": 180.0}
		speedsB := map[string]float64{"case-01": 129.0, "case-02": 165.0, "case-03": 179.0}
		dirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			perCase := speedsA
			if slot.Side == "b" {
				perCase = speedsB
			}
			dirs[i] = sealTuningTrialFixture(t, runsRoot, env.bundle, tuningTrialFixtureSpec{
				runID:         slot.WorkloadID,
				cfg:           cfg,
				runtimeDoc:    env.runtimeDoc,
				bindingDoc:    bind,
				caseIDs:       caseIDs,
				caseDecodeTPS: perCase,
			})
		}

		res, err := AnalyzeTuningComparison(env.frozen, dirs, TuningCompareOptions{})
		if err != nil {
			t.Fatalf("AnalyzeTuningComparison: %v", err)
		}
		if res.ABBA.BaseMedian == nil || math.Abs(*res.ABBA.BaseMedian-150.0) > 1e-6 {
			t.Fatalf("BaseMedian = %v, want 150", res.ABBA.BaseMedian)
		}
		if res.ABBA.CandMedian == nil || math.Abs(*res.ABBA.CandMedian-165.0) > 1e-6 {
			t.Fatalf("CandMedian = %v, want 165", res.ABBA.CandMedian)
		}
		if len(res.PairedDeltas) != 6 {
			t.Fatalf("len(PairedDeltas) = %d (%v), want 6", len(res.PairedDeltas), res.PairedDeltas)
		}
		if res.ABBA.PairedSignRate == nil || math.Abs(*res.ABBA.PairedSignRate-1.0/3.0) > 1e-6 {
			t.Fatalf("PairedSignRate = %v, want 1/3", res.ABBA.PairedSignRate)
		}
		if res.Verdict != tuning.VerdictLeaning || !slices.Contains(res.Reasons, "sign_near_half") {
			t.Fatalf("verdict=%q reasons=%v, want leaning with sign_near_half", res.Verdict, res.Reasons)
		}
	})

	t.Run("falls back to block medians only when all blocks lack per-case speeds", func(t *testing.T) {
		f := func(v float64) *float64 { return &v }
		extracted := []*extractedTuningBlock{
			{summary: TuningBlockSummary{Block: 1, Side: "a", OutputTokensPerSecond: f(100)}},
			{summary: TuningBlockSummary{Block: 2, Side: "b", OutputTokensPerSecond: f(120)}},
			{summary: TuningBlockSummary{Block: 3, Side: "b", OutputTokensPerSecond: f(122)}},
			{summary: TuningBlockSummary{Block: 4, Side: "a", OutputTokensPerSecond: f(101)}},
		}
		blocks := []TuningBlockSummary{
			{Block: 1, Side: "a", SpeedTPS: f(100)},
			{Block: 2, Side: "b", SpeedTPS: f(120)},
			{Block: 3, Side: "b", SpeedTPS: f(122)},
			{Block: 4, Side: "a", SpeedTPS: f(101)},
		}
		_, _, _, deltas := buildABBASeriesInputs(config.TuningScheduleABBA, "output_tokens_per_second", extracted, blocks)
		if len(deltas) != 2 || math.Abs(deltas[0]-0.20) > 1e-6 || math.Abs(deltas[1]-(122.0-101.0)/101.0) > 1e-6 {
			t.Fatalf("fallback PairedDeltas = %v, want 2 block-median deltas", deltas)
		}
	})
}
