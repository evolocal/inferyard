package pages

import (
	"encoding/json"
	"testing"

	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func makeSweepResultTestRecord(id string, items []core.SweepItem, rec *core.SweepRecommendation) core.SweepRecord {
	return core.SweepRecord{
		SchemaVersion: 1,
		ID:            id,
		NodeID:        core.LocalNodeID,
		State:         core.SweepStateCompleted,
		CreatedAt:     "2026-12-17T08:00:00Z",
		UpdatedAt:     "2026-12-17T08:05:00Z",
		Family:        "llama-cpp",
		Base:          core.StandaloneStartRequest{Model: "Qwen3-8B-Q4_K_M.gguf", Engine: "llama.cpp", ContextSize: 8192},
		Bundle:        core.SweepBundle,
		ReasoningMode: core.ReasoningModeOn,
		SpeedFloorTPS: 20,
		Hardware:      core.SweepHardware{Hardware: json.RawMessage(`{"apple_silicon":true}`), CapturedAt: "2026-12-17T08:00:00Z", OS: "darwin", Arch: "arm64"},
		Items:         items,
		Recommendation: rec,
	}
}

func sweepTestDoneItem(index int, kv string, passed int64, speed, memGiB float64, mutate ...func(*core.SweepItem)) core.SweepItem {
	it := core.SweepItem{
		SweepPlanItem: core.SweepPlanItem{
			Index:   index,
			Status:  core.SweepItemDone,
			Values:  map[core.RunParamField]string{core.RunParamKVCacheType: kv},
			Request: core.StandaloneStartRequest{Model: "Qwen3-8B-Q4_K_M.gguf", Engine: "llama.cpp", ContextSize: 8192},
		},
		Round: 2,
		Metrics: &core.ReportCompareMetrics{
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

func TestSweepResultTuningBadgesFlipsAndRecommendations(t *testing.T) {
	items := []core.SweepItem{
		sweepTestDoneItem(0, "f16", 100, 42.0, 8.0, func(it *core.SweepItem) {
			it.PairedFlips = &tuning.PairedFlips{ComparedCases: 120, NewPass: 0, NewFail: 0, NetDelta: 0}
		}),
		sweepTestDoneItem(1, "q8_0", 101, 56.0, 6.5, func(it *core.SweepItem) {
			it.Lossy = true
			it.LossyReasons = []string{"kv_cache_quantized:k=q8_0"}
			it.NoiseStatus = tuning.NoiseNoisy
			it.NoiseReasons = []string{"swap_activity"}
			it.PairedFlips = &tuning.PairedFlips{ComparedCases: 120, NewPass: 2, NewFail: 1, NetDelta: 1}
		}),
		sweepTestDoneItem(2, "q4_0", 112, 70.0, 5.5, func(it *core.SweepItem) {
			it.ParamMismatchCount = 1
			it.NoiseStatus = tuning.NoisePaused
			it.NoiseReasons = []string{"port_interference"}
		}),
	}
	rec := makeSweepResultTestRecord("sweep-tuning-ui", items, nil)

	for _, loc := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(loc, func(t *testing.T) {
			restore := l10n.SetTestLocale(loc)
			defer restore()

			s := readyState("benchmarks")
			s.sweeps = []core.SweepRecord{rec}
			s.openSweep(rec.ID)

			tt := renderThemed(s.sweepResultView, 1280, 1400)
			requireTexts(t, tt,
				l10n.T(loc, "sweep.recommend.reason.lossless_preferred"),
				l10n.T(loc, "sweep.result.lossy"),
				l10n.T(loc, "sweep.result.noise_noisy"),
				l10n.T(loc, "sweep.result.param_mismatch"),
				l10n.T(loc, "sweep.result.noise_paused"),
				l10n.T(loc, "sweep.result.unranked"),
				"+2 / -1",
			)
			requireNoTexts(t, tt, "+0 / -0")

			// Expand item #2 (index 1) to verify detail header renders Flips pair and badges.
			click(t, tt, l10n.Tf(loc, "sweep.action.expand_row", "index", 2))
			settleFrames(tt)
			requireTexts(t, tt, l10n.T(loc, "sweep.result.paired_flips"), "+2 / -1")
		})
	}
}

func TestSweepResultLossyAndNoiseBandRecommendationCard(t *testing.T) {
	items := []core.SweepItem{
		sweepTestDoneItem(0, "q8_0", 100, 40.0, 6.0, func(it *core.SweepItem) {
			it.Lossy = true
			it.LossyReasons = []string{"kv_cache_quantized:k=q8_0"}
		}),
		sweepTestDoneItem(1, "q4_0", 100, 40.6, 7.0, func(it *core.SweepItem) {
			it.Lossy = true
			it.LossyReasons = []string{"kv_cache_quantized:k=q4_0"}
		}),
	}
	rec := makeSweepResultTestRecord("sweep-lossy-noise", items, nil)

	s := readyState("benchmarks")
	s.sweeps = []core.SweepRecord{rec}
	s.openSweep(rec.ID)

	tt := renderThemed(s.sweepResultView, 1280, 1100)
	requireTexts(t, tt,
		l10n.TR("sweep.recommend.title"),
		l10n.TR("sweep.result.lossy"),
		l10n.TR("sweep.recommend.reason.tie_within_noise"),
	)
}
