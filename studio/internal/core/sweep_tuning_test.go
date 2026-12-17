package core

import (
	"encoding/json"
	"inferyard/internal/tuning"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func doneSweepItem(index int, passed int64, speed, memGiB float64, mutate ...func(*SweepItem)) SweepItem {
	it := SweepItem{
		SweepPlanItem: SweepPlanItem{
			Index:   index,
			Status:  SweepItemDone,
			Request: StandaloneStartRequest{Model: "qwen3-8b", Engine: "llama", ContextSize: 8192},
		},
		Round: sweepParamRound,
		Metrics: &ReportCompareMetrics{
			Passed:                ptr(passed),
			Valid:                 ptr(int64(120)),
			QualityComplete:       ptr(true),
			DecodeTokensPerSecond: ptr(speed),
			OutputTokensPerSecond: ptr(speed),
			PeakMemoryBytes:       ptr(memGiB * float64(1<<30)),
		},
	}
	for _, fn := range mutate {
		fn(&it)
	}
	return it
}

func TestSweepRankHardGatesAndDualTrack(t *testing.T) {
	items := []SweepItem{
		doneSweepItem(0, 100, 40.0, 10.0), // clean lossless baseline
		doneSweepItem(1, 100, 62.0, 8.0, func(it *SweepItem) {
			it.Lossy = true
			it.LossyReasons = []string{"kv_cache_quantized:k=q8_0"}
		}),
		doneSweepItem(2, 118, 95.0, 6.0, func(it *SweepItem) {
			it.ParamMismatchCount = 1
		}),
		doneSweepItem(3, 118, 92.0, 6.0, func(it *SweepItem) {
			it.NoiseStatus = tuning.NoisePaused
			it.NoiseReasons = []string{"port_interference"}
		}),
		doneSweepItem(4, 96, 48.0, 9.0, func(it *SweepItem) {
			it.NoiseStatus = tuning.NoiseNoisy
			it.NoiseReasons = []string{"swap_activity"}
		}),
	}

	ranking := RankSweepItems(items, 20.0, nil)
	if !slices.Equal(ranking.Unranked, []int{2, 3}) {
		t.Fatalf("Unranked = %v, want [2 3]", ranking.Unranked)
	}
	if !SweepUnranked(items[2], SweepSpeedDecode) || !SweepUnranked(items[3], SweepSpeedDecode) {
		t.Fatal("param mismatch and paused items must report SweepUnranked == true")
	}
	if SweepUnranked(items[4], SweepSpeedDecode) {
		t.Fatal("noisy item must remain ranked")
	}
	if !slices.Equal(ranking.Qualified, []int{0, 4, 1}) {
		t.Fatalf("Qualified = %v, want [0 4 1] (lossless ahead of lossy)", ranking.Qualified)
	}

	rec := recommendSweep(items, 20.0)
	if rec.Index == nil || *rec.Index != 0 || rec.Lossy || rec.Reason != SweepReasonLosslessPreferred {
		t.Fatalf("recommendSweep lossless preferred = %+v, want index=0 lossy=false reason=%s", rec, SweepReasonLosslessPreferred)
	}

	// When lossless wins even against lossy, keep clear winning reason rather than only_qualified.
	clearWin := recommendSweep([]SweepItem{
		doneSweepItem(0, 100, 55.0, 10.0),
		doneSweepItem(1, 100, 40.0, 8.0, func(it *SweepItem) { it.Lossy = true }),
	}, 20.0)
	if clearWin.Index == nil || *clearWin.Index != 0 || clearWin.Lossy || clearWin.Reason != SweepReasonTieFaster {
		t.Fatalf("clear lossless win = %+v, want index=0 reason=%s", clearWin, SweepReasonTieFaster)
	}

	// When all qualified items are lossy, recommend the best lossy item and mark Lossy=true.
	onlyLossy := recommendSweep([]SweepItem{
		doneSweepItem(0, 100, 12.0, 10.0), // below floor
		doneSweepItem(1, 100, 42.0, 9.0, func(it *SweepItem) { it.Lossy = true }),
		doneSweepItem(2, 99, 52.0, 8.0, func(it *SweepItem) { it.Lossy = true }),
	}, 20.0)
	if onlyLossy.Index == nil || *onlyLossy.Index != 2 || !onlyLossy.Lossy || onlyLossy.Reason != SweepReasonTieFaster {
		t.Fatalf("all-lossy recommendation = %+v, want index=2 lossy=true reason=%s", onlyLossy, SweepReasonTieFaster)
	}
}

func TestSweepRankSpeedNoiseBandAndOrderIndependence(t *testing.T) {
	// Within 3% speed noise band (1.96%): lower peak memory wins with tie_within_noise.
	withinMem := recommendSweep([]SweepItem{
		doneSweepItem(0, 100, 40.0, 10.0),
		doneSweepItem(1, 100, 40.8, 12.0),
	}, 20.0)
	if withinMem.Index == nil || *withinMem.Index != 0 || withinMem.Reason != SweepReasonTieWithinNoise {
		t.Fatalf("within noise lower mem = %+v, want index=0 reason=%s", withinMem, SweepReasonTieWithinNoise)
	}

	// Within 3% and equal memory: earlier index (baseline) wins with tie_within_noise.
	withinBase := recommendSweep([]SweepItem{
		doneSweepItem(0, 100, 40.0, 10.0),
		doneSweepItem(1, 100, 40.8, 10.0),
	}, 20.0)
	if withinBase.Index == nil || *withinBase.Index != 0 || withinBase.Reason != SweepReasonTieWithinNoise {
		t.Fatalf("within noise baseline = %+v, want index=0 reason=%s", withinBase, SweepReasonTieWithinNoise)
	}

	// Exact equal speed and lower memory keeps tie_lower_memory.
	exactTie := recommendSweep([]SweepItem{
		doneSweepItem(0, 100, 40.0, 12.0),
		doneSweepItem(1, 100, 40.0, 10.0),
	}, 20.0)
	if exactTie.Index == nil || *exactTie.Index != 1 || exactTie.Reason != SweepReasonTieLowerMemory {
		t.Fatalf("exact speed tie = %+v, want index=1 reason=%s", exactTie, SweepReasonTieLowerMemory)
	}

	// Clear >= 3% speedup (4.76%) beats lower memory with tie_faster.
	clearFast := recommendSweep([]SweepItem{
		doneSweepItem(0, 100, 40.0, 8.0),
		doneSweepItem(1, 100, 42.0, 12.0),
	}, 20.0)
	if clearFast.Index == nil || *clearFast.Index != 1 || clearFast.Reason != SweepReasonTieFaster {
		t.Fatalf("clear speedup = %+v, want index=1 reason=%s", clearFast, SweepReasonTieFaster)
	}

	// 3-item chain must yield the same winner regardless of input order.
	a := doneSweepItem(0, 100, 100.0, 10.0)
	b := doneSweepItem(1, 100, 102.0, 12.0)
	c := doneSweepItem(2, 100, 104.0, 14.0)
	r1 := recommendSweep([]SweepItem{a, b, c}, 20.0)
	r2 := recommendSweep([]SweepItem{c, b, a}, 20.0)
	if r1.Index == nil || r2.Index == nil || *r1.Index != *r2.Index || *r1.Index != 1 || r1.Reason != SweepReasonTieWithinNoise {
		t.Fatalf("order dependence detected: r1=%+v r2=%+v", r1, r2)
	}
}

func TestSweepLedgerAppendDeduplicatesAndPreservesLegacySweepJSON(t *testing.T) {
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	rec := sweepRunnerRecord("ledger-1", 4096, 8192)
	rec.ReasoningMode = ReasoningModeOn
	rec.SpeedFloorTPS = 20.0
	rec.Items[1].Request.ExtraArgs = []string{"-ctk", "q8_0", "-ctv", "q8_0"}
	f.metrics = map[int64]ReportCompareMetrics{
		4096: {Passed: ptr(int64(100)), Valid: ptr(int64(120)), QualityComplete: ptr(true), DecodeTokensPerSecond: ptr(40.0), OutputTokensPerSecond: ptr(40.0), PeakMemoryBytes: ptr(float64(8 << 30))},
		8192: {Passed: ptr(int64(100)), Valid: ptr(int64(120)), QualityComplete: ptr(true), DecodeTokensPerSecond: ptr(55.0), OutputTokensPerSecond: ptr(55.0), PeakMemoryBytes: ptr(float64(6 << 30))},
	}

	waitSweepDone(t, startFakeSweep(t, env.s, f, rec))
	loaded, apiErr := env.s.LoadSweep("ledger-1")
	mustAPI(t, apiErr)
	if loaded.Recommendation == nil || loaded.Recommendation.Index == nil || *loaded.Recommendation.Index != 0 || loaded.Recommendation.Reason != SweepReasonLosslessPreferred {
		t.Fatalf("expected lossless item 0 recommended, got %+v", loaded.Recommendation)
	}
	if !loaded.Items[1].Lossy {
		t.Fatalf("expected item 1 marked Lossy, got %+v", loaded.Items[1])
	}

	ledgerPath := filepath.Join(env.ws, "sweeps", sweepLedgerFileName)
	entries, err := tuning.ReadLedger(ledgerPath)
	must(t, err)
	if len(entries) != 2 {
		t.Fatalf("expected 2 ledger entries, got %d: %+v", len(entries), entries)
	}
	if entries[0].Source != "sweep" || entries[0].RunID != "ledger-1" || entries[0].Lossy {
		t.Fatalf("unexpected entry 0: %+v", entries[0])
	}
	if entries[1].Source != "sweep" || entries[1].RunID != "ledger-1" || !entries[1].Lossy || entries[1].SpeedDeltaPct == nil {
		t.Fatalf("unexpected entry 1: %+v", entries[1])
	}

	// Re-saving the same completed sweep must not duplicate ledger rows.
	mustAPI(t, env.s.saveSweep(&loaded))
	entriesAfter, err := tuning.ReadLedger(ledgerPath)
	must(t, err)
	if len(entriesAfter) != 2 {
		t.Fatalf("duplicate ledger rows written on resave: got %d, want 2", len(entriesAfter))
	}

	// Backward compatibility: historic sweep.json without any new tuning fields loads cleanly.
	legacyJSON := `{"schema_version":1,"id":"legacy-0","node_id":"local","state":"completed","created_at":"2026-11-30T01:00:00Z","updated_at":"2026-11-30T01:05:00Z","family":"llama-cpp","base":{"model":"m","engine":"e","context_size":8192},"axes":[],"bundle":"zh-core","reasoning_mode":"on","speed_floor_tps":20,"hardware":{"hardware":{"apple_silicon":true},"captured_at":"2026-11-30T01:00:00Z","os":"darwin","arch":"arm64"},"items":[{"index":0,"values":{},"params":{"context_size":8192},"request":{"model":"m","engine":"e","context_size":8192},"status":"done","round":2}],"recommendation":{"index":0,"reason":"only_qualified","speed_metric":"decode"}}`
	legacyPath := filepath.Join(env.ws, "sweeps", "legacy-0", "sweep.json")
	mustWriteFile(t, legacyPath, []byte(legacyJSON), 0o644)
	legacyLoaded, apiErr := env.s.LoadSweep("legacy-0")
	mustAPI(t, apiErr)
	if legacyLoaded.Items[0].Lossy || legacyLoaded.Items[0].ParamMismatchCount != 0 || legacyLoaded.Items[0].NoiseStatus != "" || legacyLoaded.Items[0].PairedFlips != nil || legacyLoaded.Recommendation.Lossy {
		t.Fatalf("unexpected non-zero tuning fields on legacy record: %+v", legacyLoaded)
	}
	rawCheck, err := os.ReadFile(legacyPath)
	must(t, err)
	if !json.Valid(rawCheck) {
		t.Fatal("legacy json invalid")
	}
}

func TestSweepLedgerMergesBaselineNoiseAndParamMismatch(t *testing.T) {
	t.Run("paused baseline blocks faster clean candidate", func(t *testing.T) {
		rec := sweepFixture("probe-paused-base", "2026-12-17T09:00:00Z")
		rec.Items = []SweepItem{
			doneSweepItem(0, 100, 40.0, 8.0, func(it *SweepItem) {
				it.NoiseStatus = tuning.NoisePaused
				it.NoiseReasons = []string{"port_interference"}
			}),
			doneSweepItem(1, 100, 60.0, 8.0, func(it *SweepItem) {
				it.Request.ExtraArgs = []string{"-fa", "on"}
				it.NoiseStatus = tuning.NoiseClean
			}),
		}

		entries := buildSweepLedgerEntries(rec)
		if len(entries) != 2 {
			t.Fatalf("expected 2 entries, got %d", len(entries))
		}
		for idx, e := range entries {
			if e.Verdict != tuning.VerdictBlocked || !slices.Equal(e.VerdictReasons, []string{"noise_paused"}) {
				t.Fatalf("entry[%d] = verdict=%q reasons=%v, want blocked [noise_paused]", idx, e.Verdict, e.VerdictReasons)
			}
		}
	})

	t.Run("param-mismatch baseline blocks faster clean candidate", func(t *testing.T) {
		rec := sweepFixture("probe-mismatch-base", "2026-12-17T09:00:00Z")
		rec.Items = []SweepItem{
			doneSweepItem(0, 100, 40.0, 8.0, func(it *SweepItem) {
				it.ParamMismatchCount = 1
				it.NoiseStatus = tuning.NoiseClean
			}),
			doneSweepItem(1, 100, 60.0, 8.0, func(it *SweepItem) {
				it.Request.ExtraArgs = []string{"-fa", "on"}
				it.NoiseStatus = tuning.NoiseClean
			}),
		}

		entries := buildSweepLedgerEntries(rec)
		if len(entries) != 2 {
			t.Fatalf("expected 2 entries, got %d", len(entries))
		}
		for idx, e := range entries {
			if e.Verdict != tuning.VerdictBlocked || !slices.Equal(e.VerdictReasons, []string{"startup_parameter_mismatch"}) {
				t.Fatalf("entry[%d] = verdict=%q reasons=%v, want blocked [startup_parameter_mismatch]", idx, e.Verdict, e.VerdictReasons)
			}
		}
	})

	t.Run("noisy baseline downgrades faster clean candidate to leaning", func(t *testing.T) {
		rec := sweepFixture("probe-noisy-base", "2026-12-17T09:00:00Z")
		rec.Items = []SweepItem{
			doneSweepItem(0, 100, 40.0, 8.0, func(it *SweepItem) {
				it.NoiseStatus = tuning.NoiseNoisy
				it.NoiseReasons = []string{"swap_activity"}
			}),
			doneSweepItem(1, 100, 60.0, 8.0, func(it *SweepItem) {
				it.Request.ExtraArgs = []string{"-fa", "on"}
				it.NoiseStatus = tuning.NoiseClean
			}),
		}

		entries := buildSweepLedgerEntries(rec)
		if len(entries) != 2 {
			t.Fatalf("expected 2 entries, got %d", len(entries))
		}
		if entries[1].Verdict != tuning.VerdictLeaning || !slices.Equal(entries[1].VerdictReasons, []string{"noisy_environment"}) {
			t.Fatalf("candidate = verdict=%q reasons=%v, want leaning [noisy_environment]", entries[1].Verdict, entries[1].VerdictReasons)
		}
	})

	t.Run("combo paused parent blocks faster child candidate", func(t *testing.T) {
		rec := sweepFixture("probe-combo-paused", "2026-12-17T09:00:00Z")
		rec.Mode = SweepModeCombo
		rec.Combo = &SweepCombo{Engines: []string{"llama"}, Models: []string{"qwen3-8b"}, ContextSize: 8192, PromoteK: 1}
		rec.Items = []SweepItem{
			doneSweepItem(0, 100, 40.0, 8.0, func(it *SweepItem) {
				it.Round = sweepComboRound
				it.NoiseStatus = tuning.NoisePaused
			}),
			doneSweepItem(1, 100, 60.0, 8.0, func(it *SweepItem) {
				it.Round = sweepParamRound
				it.Parent = ptr(0)
				it.Request.ExtraArgs = []string{"-fa", "on"}
				it.NoiseStatus = tuning.NoiseClean
			}),
		}

		entries := buildSweepLedgerEntries(rec)
		if len(entries) != 2 {
			t.Fatalf("expected 2 entries, got %d", len(entries))
		}
		for idx, e := range entries {
			if e.Verdict != tuning.VerdictBlocked || !slices.Equal(e.VerdictReasons, []string{"noise_paused"}) {
				t.Fatalf("combo entry[%d] = verdict=%q reasons=%v, want blocked [noise_paused]", idx, e.Verdict, e.VerdictReasons)
			}
		}
	})
}
