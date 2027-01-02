package pages

import (
	"testing"

	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestSweepResultABBATiebreakHeadlessBilingual(t *testing.T) {
	for _, lang := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run(lang, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(lang))

			eng := core.EngineAsset{Name: t3LlamaBaseReq.Engine, Family: "llama-cpp", Backend: "metal", Path: "/engines/llama/llama-server"}
			s := t3SweepState(eng, t3LlamaModel(32768))
			items := []core.SweepItem{
				t3SweepDoneItem(0, "f16", 95, 50.5, 4.0),
				t3SweepDoneItem(1, "q8_0", 95, 49.8, 4.0),
			}
			items[1].Lossy = false
			rec := t3SweepRecord("sw-abba-ui-1", items, nil)
			rec.Tiebreak = &core.SweepTiebreakABBA{
				State: core.SweepTiebreakDone, ItemAIndex: 0, ItemBIndex: 1,
				CompletedBlocks: 4, TotalBlocks: 4,
				Result: &tuning.ABBATiebreakResult{
					Status: tuning.TiebreakStatusConfirmed, CandidateAID: "0", CandidateBID: "1",
					SpeedMetric: core.SweepSpeedDecode, NoiseBandPct: 3.0,
					WinnerSide: "b", WinnerID: "1", Flipped: true, Verdict: tuning.VerdictPassed,
					Reasons: []string{"robust_win"}, Noise: tuning.NoiseAssessment{Status: tuning.NoiseClean},
					ABBA: tuning.ABBAResult{
						Stable: true, Verdict: tuning.VerdictPassed,
						Washout: &tuning.ABBAWashoutSummary{Status: tuning.WashoutStatusSettled, AllSettled: true},
					},
				},
			}
			rec.Recommendation = rec.EffectiveRecommendation()
			s.sweeps = []core.SweepRecord{rec}
			s.openSweepInOptimize(rec.ID)
			tt := rdRenderShell(t, s, 1740, 950, true)

			requireTexts(t, tt,
				tr("sweep.recommend.tiebreak.confirmed_badge"),
				tr("sweep.recommend.tiebreak.washout_settled"),
				trf("sweep.recommend.tiebreak.summary_flipped", "a", 1, "b", 2, "winner", 2),
			)
			saveWashoutPreviewPNG(t, tt, "sweep-abba-confirmed-"+lang+".png")

			recLeaning := t3SweepRecord("sw-abba-ui-2", items, nil)
			recLeaning.Tiebreak = &core.SweepTiebreakABBA{
				State: core.SweepTiebreakDone, ItemAIndex: 0, ItemBIndex: 1,
				CompletedBlocks: 4, TotalBlocks: 4,
				Result: &tuning.ABBATiebreakResult{
					Status: tuning.TiebreakStatusInconclusive, CandidateAID: "0", CandidateBID: "1",
					SpeedMetric: core.SweepSpeedDecode, NoiseBandPct: 3.0,
					Verdict: tuning.VerdictLeaning, Reasons: []string{"thermal_carryover"},
					Noise: tuning.NoiseAssessment{Status: tuning.NoiseClean},
					ABBA: tuning.ABBAResult{
						Stable: true, Verdict: tuning.VerdictLeaning,
						Washout: &tuning.ABBAWashoutSummary{Status: tuning.WashoutStatusCarryover, CarryoverDetected: true},
					},
				},
			}
			recLeaning.Recommendation = recLeaning.EffectiveRecommendation()
			s.sweeps = []core.SweepRecord{recLeaning}
			s.openSweepInOptimize(recLeaning.ID)
			tt2 := rdRenderShell(t, s, 1740, 950, true)

			requireTexts(t, tt2,
				tr("sweep.recommend.tiebreak.leaning_badge"),
				tr("sweep.recommend.tiebreak.washout_unsettled"),
				trf("sweep.recommend.tiebreak.summary_leaning_thermal", "a", 1, "b", 2),
			)
			saveWashoutPreviewPNG(t, tt2, "sweep-abba-leaning-"+lang+".png")

			recRunning := t3SweepRecord("sw-abba-ui-3", items, nil)
			recRunning.State = core.SweepStateRunning
			recRunning.Tiebreak = &core.SweepTiebreakABBA{
				State: core.SweepTiebreakRunning, Stage: core.SweepStageTiebreakWashout,
				ItemAIndex: 0, ItemBIndex: 1, ActiveBlock: "abba_b_1", ActiveItemIndex: ptr(1),
				CompletedBlocks: 1, TotalBlocks: 4, StartedAt: "2027-01-02T12:00:00Z",
			}
			s.sweeps = []core.SweepRecord{recRunning}
			s.openSweepInOptimize(recRunning.ID)
			tt3 := rdRenderShell(t, s, 1740, 950, true)

			requireTexts(t, tt3, tr("sweep.stage.tiebreak_washout"), trf("sweep.result.progress", "finished", 3, "total", 6, "remaining", 3))
			saveWashoutPreviewPNG(t, tt3, "sweep-abba-washout-live-"+lang+".png")
		})
	}
}
