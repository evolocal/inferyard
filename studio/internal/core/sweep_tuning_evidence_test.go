package core

import (
	"context"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
	"path/filepath"
	"slices"
	"testing"
)

func TestSweepTuningEvidenceCollectionAndMockFallback(t *testing.T) {
	env := newSweepStoreEnv(t, "", 1, 0)

	// 1. Real local trial directory with sealed startup_parameters observation (mismatch + observed q8_0).
	trialRoot := t.TempDir()
	zeroHash := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: trialRoot,
		RunID:      "trial-obs-1",
		RunMeta: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": "trial-obs-1", "experiment_id": "exp-1",
			"trial_id": "t-1", "kind": "run", "execution_mode": "single", "origin": "measured",
		},
		Plan:      map[string]any{"schema_version": evidence.SchemaVersion, "plan_sha256": zeroHash, "experiment": map[string]any{"experiment_id": "exp-1"}},
		Selection: map[string]any{"schema_version": evidence.SchemaVersion, "run_id": "trial-obs-1", "trial_id": "t-1", "case_ids": []string{"c1"}, "scorer_sha256": zeroHash},
		Config:    map[string]any{"schema_version": evidence.SchemaVersion, "engine": map[string]any{"family": "llama-cpp"}, "conditions": map[string]any{"context_size": int64(8192)}},
		Bundle:    map[string]any{"schema_version": evidence.SchemaVersion, "cases": []any{map[string]any{"case_id": "c1"}}},
	})
	must(t, err)
	must(t, j.Observe("startup_parameters", "pre_idle", "", map[string]any{
		"definition": evidence.StartupParametersDefinition,
		"family":     "llama-cpp",
		"parameters": map[string]any{
			"kv_cache_type_k": map[string]any{"requested": "f16", "observed": "q8_0", "source": "startup_log", "status": "mismatch"},
			"flash_attention": map[string]any{"requested": "on", "observed": nil, "source": nil, "status": "unverified"},
		},
		"summary": map[string]any{"verified_count": 0, "observed_count": 0, "mismatch_count": 1, "unverified_count": 1},
	}))
	_, err = j.Seal(evidence.TrialSealOptions{})
	must(t, err)

	rec := sweepFixture("ev1", "2026-12-17T08:00:00Z")
	item := doneSweepItem(0, 100, 45.0, 8.0, func(it *SweepItem) {
		it.RunPath = j.Dir()
		it.Request.ExtraArgs = []string{"-ctk", "f16", "-ctv", "f16"}
	})
	env.s.collectSweepItemTuning(&rec, &item)
	if item.ParamMismatchCount != 1 || item.ParamUnverifiedCount != 1 {
		t.Fatalf("startup param counts = (%d, %d), want (1, 1)", item.ParamMismatchCount, item.ParamUnverifiedCount)
	}
	if !item.Lossy || !slices.Contains(item.LossyReasons, "kv_cache_quantized:k=q8_0") {
		t.Fatalf("expected observed q8_0 to refine Lossy, got lossy=%v reasons=%v", item.Lossy, item.LossyReasons)
	}

	// 2. Mock/remote without raw trial dir: external exclusivity marks paused; exclusive leaves noise empty.
	mockClean := doneSweepItem(1, 100, 45.0, 8.0, func(it *SweepItem) {
		it.RunPath = "/nonexistent/mock/run-1"
		it.Exclusivity = ExclusivityExclusive
		it.Request.ExtraArgs = []string{"-ctk", "q4_0", "-ctv", "q4_0"}
	})
	env.s.collectSweepItemTuning(&rec, &mockClean)
	if !mockClean.Lossy || mockClean.NoiseStatus != "" || mockClean.ParamMismatchCount != 0 {
		t.Fatalf("mock clean item = %+v", mockClean)
	}

	mockInterfered := doneSweepItem(2, 100, 45.0, 8.0, func(it *SweepItem) {
		it.RunPath = "/nonexistent/mock/run-2"
		it.Exclusivity = ExclusivityExternal
	})
	env.s.collectSweepItemTuning(&rec, &mockInterfered)
	if mockInterfered.NoiseStatus != tuning.NoisePaused || !slices.Equal(mockInterfered.NoiseReasons, []string{"port_interference"}) {
		t.Fatalf("mock interfered item = status=%q reasons=%v", mockInterfered.NoiseStatus, mockInterfered.NoiseReasons)
	}

	// 3. Measurement context noise assessment (noisy vs paused).
	noisyItem := doneSweepItem(3, 100, 45.0, 8.0)
	env.s.applySweepMeasurementNoise(&noisyItem, map[string]any{
		"environment":  map[string]any{"stable_observed_environment": true, "reasons": []string{"system_swap_activity"}},
		"external_cpu": map[string]any{"observed_max_percent": 30.0},
	}, false)
	if noisyItem.NoiseStatus != tuning.NoiseNoisy || !slices.Equal(noisyItem.NoiseReasons, []string{"high_external_cpu", "swap_activity"}) {
		t.Fatalf("noisy measurement context = status=%q reasons=%v", noisyItem.NoiseStatus, noisyItem.NoiseReasons)
	}
	pausedItem := doneSweepItem(4, 100, 45.0, 8.0)
	env.s.applySweepMeasurementNoise(&pausedItem, map[string]any{
		"environment":  map[string]any{"stable_observed_environment": false},
		"external_cpu": map[string]any{"observed_max_percent": 55.0},
	}, true)
	if pausedItem.NoiseStatus != tuning.NoisePaused || !slices.Equal(pausedItem.NoiseReasons, []string{"port_interference", "severe_external_cpu"}) {
		t.Fatalf("paused measurement context = status=%q reasons=%v", pausedItem.NoiseStatus, pausedItem.NoiseReasons)
	}

	// 4. Default Service.noiseAssessor uses tuning.AssessNoise directly; Options.SweepNoiseAssessor
	// overrides only when configured and receives the extracted signals intact.
	unstableHighCPU := map[string]any{
		"environment":  map[string]any{"stable_observed_environment": false},
		"external_cpu": map[string]any{"observed_max_percent": 65.0},
	}
	defaultItem := doneSweepItem(5, 100, 45.0, 8.0)
	env.s.collectSweepItemTuningWithReport(&rec, &defaultItem, &sweepReport{
		HasTuningSnapshot:  true,
		MeasurementContext: unstableHighCPU,
	})
	if defaultItem.NoiseStatus != tuning.NoisePaused || !slices.Equal(defaultItem.NoiseReasons, []string{"severe_external_cpu"}) {
		t.Fatalf("default Service assessor = status=%q reasons=%v, want paused [severe_external_cpu]", defaultItem.NoiseStatus, defaultItem.NoiseReasons)
	}

	var observedPct float64
	optDir := t.TempDir()
	customSvc, err := New(t.Context(), Options{
		SettingsPath:  filepath.Join(optDir, "settings.json"),
		HostStatePath: filepath.Join(optDir, "host-state.json"),
		SweepNoiseAssessor: func(sig tuning.NoiseSignals) tuning.NoiseAssessment {
			if sig.ExternalCPUMaxPct != nil {
				observedPct = *sig.ExternalCPUMaxPct
			}
			sig.ExternalCPUMaxPct = nil
			return tuning.AssessNoise(sig)
		},
	})
	must(t, err)
	t.Cleanup(func() { _ = customSvc.Shutdown(context.Background()) })

	customItem := doneSweepItem(6, 100, 45.0, 8.0)
	customSvc.collectSweepItemTuningWithReport(&rec, &customItem, &sweepReport{
		HasTuningSnapshot:  true,
		MeasurementContext: unstableHighCPU,
	})
	if observedPct != 65.0 {
		t.Fatalf("custom assessor saw ExternalCPUMaxPct=%v, want 65.0", observedPct)
	}
	if customItem.NoiseStatus != tuning.NoiseNoisy || !slices.Equal(customItem.NoiseReasons, []string{"unstable_environment"}) {
		t.Fatalf("custom assessor item = status=%q reasons=%v, want noisy [unstable_environment]", customItem.NoiseStatus, customItem.NoiseReasons)
	}
	customPortItem := doneSweepItem(7, 100, 45.0, 8.0, func(it *SweepItem) {
		it.Exclusivity = ExclusivityExternal
	})
	customSvc.collectSweepItemTuningWithReport(&rec, &customPortItem, &sweepReport{
		HasTuningSnapshot:  true,
		MeasurementContext: unstableHighCPU,
	})
	if customPortItem.NoiseStatus != tuning.NoisePaused || !slices.Equal(customPortItem.NoiseReasons, []string{"port_interference"}) {
		t.Fatalf("custom assessor must keep port_interference pause, got status=%q reasons=%v", customPortItem.NoiseStatus, customPortItem.NoiseReasons)
	}
}

func writeCaseQualityStudioReport(t *testing.T, dir, runID string, cases map[string]string) {
	t.Helper()
	reqs := make([]map[string]any, 0, len(cases))
	for id, q := range cases {
		reqs = append(reqs, map[string]any{"case_id": id, "quality": q, "state": "completed"})
	}
	mustWriteJSON(t, filepath.Join(dir, "studio.json"), map[string]any{
		"schema_version": 3,
		"kind":           "studio-report.v1",
		"runs": []map[string]any{{
			"source":   map[string]any{"run_id": runID},
			"requests": reqs,
		}},
	}, 0o644)
}

func TestSweepPairedFlipsSingleAndCombo(t *testing.T) {
	env := newSweepStoreEnv(t, "", 1, 0)
	rep0 := filepath.Join(env.ws, "reports", "r0")
	rep1 := filepath.Join(env.ws, "reports", "r1")
	rep2 := filepath.Join(env.ws, "reports", "r2")
	writeCaseQualityStudioReport(t, rep0, "run-0", map[string]string{"c1": "pass", "c2": "fail", "c3": "pass"})
	writeCaseQualityStudioReport(t, rep1, "run-1", map[string]string{"c1": "fail", "c2": "pass", "c3": "pass"})
	writeCaseQualityStudioReport(t, rep2, "run-2", map[string]string{"c1": "pass", "c2": "pass", "c3": "pass"})

	// Single mode: item 0 is baseline, item 1 gets +1/-1 flips.
	single := sweepFixture("flips-single", "2026-12-17T08:00:00Z")
	single.Items = []SweepItem{
		doneSweepItem(0, 2, 40.0, 8.0, func(it *SweepItem) { it.RunID, it.ReportPath = "run-0", rep0 }),
		doneSweepItem(1, 2, 50.0, 7.0, func(it *SweepItem) {
			it.RunID, it.ReportPath = "run-1", rep1
			it.Request.ExtraArgs = []string{"-ctk", "q8_0"}
		}),
	}
	env.s.refreshSweepPairedFlips(&single)
	if single.Items[0].PairedFlips != nil {
		t.Fatalf("baseline item should not have PairedFlips, got %+v", single.Items[0].PairedFlips)
	}
	pf := single.Items[1].PairedFlips
	if pf == nil || pf.ComparedCases != 3 || pf.NewPass != 1 || pf.NewFail != 1 || pf.NetDelta != 0 || !slices.Equal(pf.NewFailCases, []string{"c1"}) {
		t.Fatalf("unexpected single paired flips: %+v", pf)
	}

	// Combo mode: aligns Round 2 item to same (engine, model) parent; skips unmatched (engine, model).
	combo := sweepFixture("flips-combo", "2026-12-17T08:00:00Z")
	combo.Mode = SweepModeCombo
	combo.Combo = &SweepCombo{Engines: []string{"llama", "vllm"}, Models: []string{"m1"}, ContextSize: 8192, PromoteK: 1}
	combo.Items = []SweepItem{
		doneSweepItem(0, 2, 40.0, 8.0, func(it *SweepItem) {
			it.Round, it.RunID, it.ReportPath = sweepComboRound, "run-0", rep0
			it.Request.Engine, it.Request.Model = "llama", "m1"
		}),
		doneSweepItem(1, 3, 48.0, 7.0, func(it *SweepItem) {
			it.Round, it.Parent, it.RunID, it.ReportPath = sweepParamRound, ptr(0), "run-2", rep2
			it.Request.Engine, it.Request.Model = "llama", "m1"
		}),
		doneSweepItem(2, 2, 52.0, 7.0, func(it *SweepItem) {
			it.Round, it.RunID, it.ReportPath = sweepParamRound, "run-1", rep1
			it.Request.Engine, it.Request.Model = "vllm", "m1"
		}),
	}
	env.s.refreshSweepPairedFlips(&combo)
	if combo.Items[0].PairedFlips != nil {
		t.Fatalf("combo round 1 baseline should have nil flips, got %+v", combo.Items[0].PairedFlips)
	}
	if pf := combo.Items[1].PairedFlips; pf == nil || pf.NewPass != 1 || pf.NewFail != 0 || pf.NetDelta != 1 {
		t.Fatalf("combo round 2 matched parent flips = %+v, want +1/-0", pf)
	}
	if combo.Items[2].PairedFlips != nil {
		t.Fatalf("combo unmatched (engine, model) should have nil flips, got %+v", combo.Items[2].PairedFlips)
	}
}
