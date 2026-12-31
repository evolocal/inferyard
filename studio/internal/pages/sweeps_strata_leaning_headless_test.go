package pages

import (
	"testing"

	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestStrataAutoTuneLeaningDriftCardHeadless(t *testing.T) {
	for _, lang := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(lang, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(lang))
			eng := core.EngineAsset{Name: "llama.cpp · b5000", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama/llama-server"}
			mod := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}
			s := t3SweepState(eng, mod)
			s.ready.Workspace.Initialized = true
			s.strataTuneState().job = &core.StrataAutoTuneJob{
				ID:          "job-leaning-drift",
				State:       core.StrataTuneStateDone,
				Engine:      eng.Name,
				Family:      eng.Family,
				Model:       mod.Name,
				ContextSize: 8192,
				Result: &tuning.StrataTuneResult{
					Outcome:     tuning.VerdictLeaning,
					Supported:   true,
					ErrorCode:   "abba_baseline_drift",
					Message:     "ABBA baseline drift exceeded limit; downgraded to leaning",
					AnswerClass: "exact",
				},
			}
			tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1400)
			requireTexts(t, tt, tr("sweep.strata.result.leaning_drift"), tr("sweep.strata.result.leaning_drift_desc"))
			requireNoTexts(t, tt, tr("sweep.strata.result.default_confirmed"), tr("sweep.action.save_preset"))
			if got := countText(tt, tr("sweep.strata.action.benchmark")); got != 0 {
				t.Fatalf("leaning card must not show formal benchmark button, count=%d", got)
			}

			gotProg := localizedAutoTuneProgressDetail(tuning.StrataTuneProgress{
				Message: "ABBA baseline drift exceeded limit; downgraded to leaning",
			})
			if gotProg != tr("sweep.strata.progress.abba_baseline_drift") {
				t.Fatalf("localizedAutoTuneProgressDetail(%s) = %q, want %q", lang, gotProg, tr("sweep.strata.progress.abba_baseline_drift"))
			}

			gain := 8.5
			strataJob := &core.StrataAutoTuneJob{
				ID: "job-leaning-strata", State: core.StrataTuneStateDone, Engine: "strata", Family: "strata", Model: mod.Name, ContextSize: 8192,
				Result: &tuning.StrataTuneResult{
					Outcome: tuning.VerdictLeaning, Supported: true, ErrorCode: "abba_baseline_drift", GainPct: &gain,
					Overlay: tuning.StrataTuneOverlay{Source: "strata_auto", GainPct: &gain},
				},
			}
			preset := s.buildPresetFromStrataTuneJob(strataJob, "")
			if preset.StrataTuning != nil || len(preset.ExtraArgs) != 0 {
				t.Fatalf("leaning launch preset must not carry unconfirmed tuning overlay: %+v", preset)
			}
		})
	}
}
