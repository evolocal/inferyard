package pages

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func saveWashoutPreviewPNG(t *testing.T, tt *ui.Tester, filename string) {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv("INFERYARD_CAPTURE_WASHOUT_UI_DIR"))
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir capture dir: %v", err)
	}
	img := tt.Image()
	if img == nil || img.Bounds().Dx() == 0 || img.Bounds().Dy() == 0 {
		t.Fatalf("empty image for %s", filename)
	}
	p := filepath.Join(dir, filename)
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create %s: %v", p, err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode %s: %v", p, err)
	}
}

func TestAutoTuneWashoutProgressAndThermalLeaningResultUI(t *testing.T) {
	newState := func() (*viewState, core.EngineAsset, core.ModelAsset) {
		eng := core.EngineAsset{Name: "llama.cpp · b5000", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama/llama-server"}
		mod := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}
		s := t3SweepState(eng, mod)
		s.ready.Workspace.Initialized = true
		s.progress = &inferyard.WorkspaceProgress{}
		return s, eng, mod
	}

	for _, tc := range []struct {
		name   string
		locale string
		suffix string
	}{
		{"zh_hans", l10n.LanguageZhHans, "zh"},
		{"en", l10n.LanguageEn, "en"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(tc.locale))
			s, eng, mod := newState()
			st := s.strataTuneState()
			st.job = &core.StrataAutoTuneJob{
				ID: "job-washout-" + tc.suffix, Family: "llama-cpp", State: core.StrataTuneStateRunning,
				Engine: eng.Name, Model: mod.Name, ContextSize: 8192,
				Progress: tuning.AutoTuneProgress{
					Step: 5, TotalSteps: 6, Phase: "confirming", CurrentArm: "flash_attn_on",
					Message: "waiting for thermal washout between ABBA blocks",
				},
			}
			tt := renderSecurityThemed(t, false, func() { _ = s.sweepSelection() }, 1080, 920)
			requireTexts(t, tt, tr("sweep.strata.progress.abba_washout"))
			if tc.locale == l10n.LanguageZhHans {
				requireNoTexts(t, tt, "waiting for thermal washout between ABBA blocks")
			}
			saveWashoutPreviewPNG(t, tt, "studio-abba-washout-progress-"+tc.suffix+".png")

			gain, baseSpd, chosenSpd := 8.4, 52.0, 56.4
			st.job = &core.StrataAutoTuneJob{
				ID: "job-thermal-" + tc.suffix, Family: "llama-cpp", State: core.StrataTuneStateDone,
				Engine: eng.Name, Model: mod.Name, ContextSize: 8192,
				Result: &tuning.AutoTuneResult{
					Supported: true, Outcome: tuning.VerdictLeaning, ErrorCode: "abba_thermal_carryover",
					Message:          "ABBA thermal carryover or throttling exceeded limit; downgraded to leaning",
					GainPct:          &gain,
					BaseDecodeTokS:   &baseSpd,
					ChosenDecodeTokS: &chosenSpd,
					Pairs:            6,
					FasterPairs:      5,
				},
			}
			bumpTestTester(tt)
			settleFrames(tt)
			requireTexts(t, tt,
				tr("sweep.strata.result.leaning_thermal"),
				tr("sweep.strata.result.leaning_thermal_desc"),
			)
			if tc.locale == l10n.LanguageZhHans {
				requireNoTexts(t, tt, "Thermal carryover", "ABBA thermal carryover")
			}
			saveWashoutPreviewPNG(t, tt, "studio-abba-thermal-leaning-"+tc.suffix+".png")
		})
	}
}
