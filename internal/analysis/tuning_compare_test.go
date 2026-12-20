package analysis

import (
	"math"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

func verifiedStartupObs(cfg map[string]any, rawLog string) map[string]any {
	return evidence.VerifyStartupParameters(cfg, nil, rawLog)
}

func sideCfgAndBinding(env frozenTuningFixtureEnv, side string) (map[string]any, map[string]any) {
	if side == "b" {
		return env.frozen.ConfigB, env.bindingB
	}
	return env.frozen.ConfigA, env.bindingA
}

func TestAnalyzeTuningComparisonABBAAndABAB(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	t.Run("abba 4-block robust win passes and groups by frozen side", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(
			t, config.TuningScheduleABBA,
			nil, []string{"-fa", "on"},
			32768, 32768,
		)
		runsRoot := t.TempDir()
		speeds := []float64{50.0, 60.0, 62.0, 50.5}
		dirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			logLine := "llama_context: n_ctx = 32768\n"
			if slot.Side == "b" {
				logLine = "llama_context: n_ctx = 32768\nllama_context: flash_attn = enabled\n"
			}
			dirs[i] = sealTuningTrialFixture(t, runsRoot, env.bundle, tuningTrialFixtureSpec{
				runID:      slot.WorkloadID,
				cfg:        cfg,
				runtimeDoc: env.runtimeDoc,
				bindingDoc: bind,
				decodeTPS:  speeds[i],
				outputTPS:  speeds[i] * 0.8,
				rssBytes:   int64(4+i) << 30,
				startupObs: verifiedStartupObs(cfg, logLine),
			})
		}

		res, err := AnalyzeTuningComparison(env.frozen, dirs, TuningCompareOptions{})
		if err != nil {
			t.Fatalf("AnalyzeTuningComparison(abba): %v", err)
		}
		if res.Definition != TuningComparisonDefinition || res.Schedule != config.TuningScheduleABBA {
			t.Fatalf("unexpected metadata: def=%q schedule=%q", res.Definition, res.Schedule)
		}
		if res.SpeedMetric != "decode_tokens_per_second" {
			t.Fatalf("SpeedMetric = %q, want decode_tokens_per_second", res.SpeedMetric)
		}
		if res.Verdict != tuning.VerdictPassed || !res.ABBA.Stable || !res.ABBA.RobustWin {
			t.Fatalf("expected passed stable robust win, got verdict=%q reasons=%v abba=%+v", res.Verdict, res.Reasons, res.ABBA)
		}
		if len(res.PairedDeltas) != 10 || res.ABBA.PairedSignRate == nil || *res.ABBA.PairedSignRate != 1.0 {
			t.Fatalf("paired deltas=%v sign_rate=%v", res.PairedDeltas, res.ABBA.PairedSignRate)
		}
		if res.SideA.BlockCount != 2 || res.SideB.BlockCount != 2 {
			t.Fatalf("side counts = (%d,%d), want (2,2)", res.SideA.BlockCount, res.SideB.BlockCount)
		}
		if res.Noise.Status != tuning.NoiseClean || res.StartupParameters.MismatchCount != 0 {
			t.Fatalf("unexpected noise=%+v startup=%+v", res.Noise, res.StartupParameters)
		}
		if _, err := canonicaljson.MarshalCompact(res.ToMap()); err != nil {
			t.Fatalf("canonicaljson.MarshalCompact(ToMap): %v", err)
		}
	})

	t.Run("abab 6-block robust win computes 3 paired deltas", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(
			t, config.TuningScheduleABAB,
			nil, []string{"-b", "4096"},
			32768, 32768,
		)
		runsRoot := t.TempDir()
		speeds := []float64{50.0, 58.0, 50.5, 59.0, 51.0, 60.0}
		dirs := make([]string, 6)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			dirs[i] = sealTuningTrialFixture(t, runsRoot, env.bundle, tuningTrialFixtureSpec{
				runID:      slot.WorkloadID,
				cfg:        cfg,
				runtimeDoc: env.runtimeDoc,
				bindingDoc: bind,
				decodeTPS:  speeds[i],
				outputTPS:  speeds[i] * 0.85,
			})
		}

		res, err := AnalyzeTuningComparison(env.frozen, dirs, TuningCompareOptions{})
		if err != nil {
			t.Fatalf("AnalyzeTuningComparison(abab): %v", err)
		}
		if res.Verdict != tuning.VerdictPassed || !res.ABBA.Stable || !res.ABBA.RobustWin {
			t.Fatalf("expected passed abab, got verdict=%q reasons=%v abba=%+v", res.Verdict, res.Reasons, res.ABBA)
		}
		if len(res.PairedDeltas) != 15 {
			t.Fatalf("len(PairedDeltas) = %d, want 15", len(res.PairedDeltas))
		}
		if res.ABBA.BaseMedian == nil || math.Abs(*res.ABBA.BaseMedian-50.5) > 1e-6 {
			got := math.NaN()
			if res.ABBA.BaseMedian != nil {
				got = *res.ABBA.BaseMedian
			}
			t.Fatalf("BaseMedian = %v (metric=%q, blocks=%+v), want 50.5", got, res.SpeedMetric, res.Blocks)
		}
	})
}

func TestAnalyzeTuningComparisonFallbackAndGates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	t.Run("falls back uniformly to output_tokens_per_second when any block lacks decode", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(t, config.TuningScheduleABBA, nil, []string{"-fa", "on"}, 32768, 32768)
		runsRoot := t.TempDir()
		outSpeeds := []float64{40.0, 50.0, 51.0, 40.2}
		dirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			dec := outSpeeds[i] * 1.2
			if i == 2 {
				dec = 0
			}
			dirs[i] = sealTuningTrialFixture(t, runsRoot, env.bundle, tuningTrialFixtureSpec{
				runID: slot.WorkloadID, cfg: cfg, runtimeDoc: env.runtimeDoc, bindingDoc: bind,
				decodeTPS: dec, outputTPS: outSpeeds[i],
			})
		}
		res, err := AnalyzeTuningComparison(env.frozen, dirs, TuningCompareOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.SpeedMetric != "output_tokens_per_second" || res.Verdict != tuning.VerdictPassed {
			t.Fatalf("SpeedMetric=%q Verdict=%q (%v), want output_tokens_per_second/passed", res.SpeedMetric, res.Verdict, res.Reasons)
		}
	})

	t.Run("baseline drift above 5pct marks unstable and leaning", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(t, config.TuningScheduleABBA, nil, []string{"-fa", "on"}, 32768, 32768)
		runsRoot := t.TempDir()
		speeds := []float64{50.0, 65.0, 66.0, 56.0}
		dirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			dirs[i] = sealTuningTrialFixture(t, runsRoot, env.bundle, tuningTrialFixtureSpec{
				runID: slot.WorkloadID, cfg: cfg, runtimeDoc: env.runtimeDoc, bindingDoc: bind, decodeTPS: speeds[i],
			})
		}
		res, err := AnalyzeTuningComparison(env.frozen, dirs, TuningCompareOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.ABBA.Stable || res.Verdict != tuning.VerdictLeaning || !slices.Contains(res.Reasons, "baseline_drift") {
			t.Fatalf("expected leaning baseline_drift, got stable=%v verdict=%q reasons=%v", res.ABBA.Stable, res.Verdict, res.Reasons)
		}
	})

	t.Run("startup parameter mismatch forces blocked verdict", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(t, config.TuningScheduleABBA, nil, []string{"-fa", "on"}, 32768, 32768)
		runsRoot := t.TempDir()
		speeds := []float64{50.0, 65.0, 66.0, 50.0}
		dirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			var obs map[string]any
			if slot.Side == "b" && i == 1 {
				obs = verifiedStartupObs(cfg, "llama_context: n_ctx = 32768\nllama_context: flash_attn = disabled\n")
			}
			dirs[i] = sealTuningTrialFixture(t, runsRoot, env.bundle, tuningTrialFixtureSpec{
				runID: slot.WorkloadID, cfg: cfg, runtimeDoc: env.runtimeDoc, bindingDoc: bind,
				decodeTPS: speeds[i], startupObs: obs,
			})
		}
		res, err := AnalyzeTuningComparison(env.frozen, dirs, TuningCompareOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.StartupParameters.MismatchCount == 0 || res.Verdict != tuning.VerdictBlocked || !slices.Contains(res.Reasons, "startup_parameter_mismatch") {
			t.Fatalf("expected blocked startup_parameter_mismatch, got verdict=%q reasons=%v startup=%+v", res.Verdict, res.Reasons, res.StartupParameters)
		}
	})

	t.Run("noise paused blocks and noisy downgrades to leaning", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(t, config.TuningScheduleABBA, nil, []string{"-fa", "on"}, 32768, 32768)
		speeds := []float64{50.0, 65.0, 66.0, 50.0}

		pausedRoot := t.TempDir()
		pausedDirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			pausedDirs[i] = sealTuningTrialFixture(t, pausedRoot, env.bundle, tuningTrialFixtureSpec{
				runID: slot.WorkloadID, cfg: cfg, runtimeDoc: env.runtimeDoc, bindingDoc: bind,
				decodeTPS: speeds[i], unstableEnv: i == 2, highExtCPU: i == 2,
			})
		}
		resPaused, err := AnalyzeTuningComparison(env.frozen, pausedDirs, TuningCompareOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if resPaused.Noise.Status != tuning.NoisePaused || resPaused.Verdict != tuning.VerdictBlocked || !slices.Contains(resPaused.Reasons, "noise_paused") {
			t.Fatalf("expected blocked noise_paused, got noise=%+v verdict=%q reasons=%v", resPaused.Noise, resPaused.Verdict, resPaused.Reasons)
		}

		noisyRoot := t.TempDir()
		noisyDirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			swapEnd := int64(0)
			if i == 1 {
				swapEnd = 10
			}
			noisyDirs[i] = sealTuningTrialFixture(t, noisyRoot, env.bundle, tuningTrialFixtureSpec{
				runID: slot.WorkloadID, cfg: cfg, runtimeDoc: env.runtimeDoc, bindingDoc: bind,
				decodeTPS: speeds[i], swapEnd: swapEnd,
			})
		}
		resNoisy, err := AnalyzeTuningComparison(env.frozen, noisyDirs, TuningCompareOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if resNoisy.Noise.Status != tuning.NoiseNoisy || resNoisy.Verdict != tuning.VerdictLeaning || !slices.Contains(resNoisy.Reasons, "noisy_environment") {
			t.Fatalf("expected leaning noisy_environment, got noise=%+v verdict=%q reasons=%v", resNoisy.Noise, resNoisy.Verdict, resNoisy.Reasons)
		}
	})

	t.Run("quality regression fails and lossy KV quantization annotates lossy_track", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(t, config.TuningScheduleABBA, nil, []string{"-ctk", "q8_0", "-ctv", "q8_0"}, 32768, 32768)
		runsRoot := t.TempDir()
		speeds := []float64{50.0, 65.0, 66.0, 50.0}
		candPass := map[string]bool{"case-01": true, "case-02": true, "case-03": false, "case-04": false, "case-05": false}
		dirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			cfg, bind := sideCfgAndBinding(env, slot.Side)
			var pm map[string]bool
			if slot.Side == "b" {
				pm = candPass
			}
			dirs[i] = sealTuningTrialFixture(t, runsRoot, env.bundle, tuningTrialFixtureSpec{
				runID: slot.WorkloadID, cfg: cfg, runtimeDoc: env.runtimeDoc, bindingDoc: bind,
				decodeTPS: speeds[i], passMap: pm,
			})
		}
		res, err := AnalyzeTuningComparison(env.frozen, dirs, TuningCompareOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Verdict != tuning.VerdictFailed || !res.Quality.Regression || !slices.Contains(res.Reasons, "quality_regression") {
			t.Fatalf("expected failed quality_regression, got verdict=%q reasons=%v quality=%+v", res.Verdict, res.Reasons, res.Quality)
		}
		if !res.Lossy.Lossy || !slices.Contains(res.Reasons, "lossy_track") {
			t.Fatalf("expected lossy_track classification, got lossy=%+v reasons=%v", res.Lossy, res.Reasons)
		}
		if res.Quality.PairedFlips == nil || res.Quality.PairedFlips.NewFail != 3 || !slices.Equal(res.Quality.PairedFlips.NewFailCases, []string{"case-03", "case-04", "case-05"}) {
			t.Fatalf("unexpected paired flips: %+v", res.Quality.PairedFlips)
		}
	})

	t.Run("swapped block config fails frozen slot hash check", func(t *testing.T) {
		env := makeFrozenTuningPlanFixture(t, config.TuningScheduleABBA, nil, []string{"-fa", "on"}, 32768, 32768)
		runsRoot := t.TempDir()
		dirs := make([]string, 4)
		for i, slot := range env.frozen.Slots {
			dirs[i] = sealTuningTrialFixture(t, runsRoot, env.bundle, tuningTrialFixtureSpec{
				runID: slot.WorkloadID, cfg: env.frozen.ConfigA, runtimeDoc: env.runtimeDoc, bindingDoc: env.bindingA, decodeTPS: 50.0,
			})
		}
		_, err := AnalyzeTuningComparison(env.frozen, dirs, TuningCompareOptions{})
		if err == nil || !strings.Contains(err.Error(), "tuning_block_config_mismatch") {
			t.Fatalf("expected tuning_block_config_mismatch, got %v", err)
		}
	})
}
