package core

import (
	"context"
	"testing"
	"time"

	"inferyard/internal/tuning"
)

func TestStrataTuneLeaningOutcomeHelpers(t *testing.T) {
	if !IsStrataTuneLeaning(tuning.VerdictLeaning) {
		t.Fatal("expected IsStrataTuneLeaning(leaning) = true")
	}
	if IsStrataTuneImproved(tuning.VerdictLeaning) || IsStrataTuneDefaultConfirmed(tuning.VerdictLeaning) {
		t.Fatal("leaning must not be treated as improved or default_confirmed")
	}
	leaningRes := &tuning.StrataTuneResult{
		Outcome:   tuning.VerdictLeaning,
		Supported: true,
		ErrorCode: "abba_baseline_drift",
		Message:   "ABBA baseline drift exceeded limit; downgraded to leaning",
	}
	if IsStrataTuneBenchmarkable(leaningRes) {
		t.Fatal("leaning auto-tune result must not trigger formal benchmark")
	}
	if IsStrataTuneLeaning("tuned") || IsStrataTuneLeaning("no_gain") {
		t.Fatal("non-leaning outcome falsely matched IsStrataTuneLeaning")
	}
}

func TestStartStrataAutoTuneLeaningSkipsBenchmarkAndTunedConfig(t *testing.T) {
	_, s, engName, modelName, _, _ := setupLlamaCppTestWorkspace(t)
	s.sweepTarget = &fakeSweepTarget{online: true, runPassRate: 0.90, decodeTPS: 100.0}
	benchCalled := false
	restore := s.SetTestStrataAutoTuneHooks(&StrataAutoTuneHooks{
		RunCLI: func(context.Context, tuning.CLITuneRequest, func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error) {
			gain := 7.2
			base := 100.0
			return tuning.AutoTuneResult{
				Outcome:          tuning.VerdictLeaning,
				Supported:        true,
				ErrorCode:        "abba_baseline_drift",
				Message:          "ABBA baseline drift exceeded limit; downgraded to leaning",
				GainPct:          &gain,
				BaseDecodeTokS:   &base,
				ChosenDecodeTokS: &base,
				AnswerClass:      "exact",
				Overlay:          tuning.AutoTuneOverlay{Source: "llama_cpp_auto", Mode: "quick"},
			}, nil
		},
		RunFormalBenchmark: func(context.Context, StrataAutoTuneJob) (string, string, string, *ReportCompareMetrics, *ApiError) {
			benchCalled = true
			return "", "", "", nil, nil
		},
	})
	defer restore()

	started, apiErr := s.StartStrataAutoTune(t.Context(), StrataAutoTuneRequest{
		Engine:        engName,
		Model:         modelName,
		ContextSize:   8192,
		Options:       tuning.AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
		AutoBenchmark: true,
	})
	if apiErr != nil || started.ID == "" {
		t.Fatalf("StartStrataAutoTune: job=%+v err=%+v", started, apiErr)
	}
	final := waitStrataJobTerminal(t, s, 5*time.Second)
	if final.State != StrataTuneStateDone || final.Result == nil || final.Result.Outcome != tuning.VerdictLeaning || final.Result.ErrorCode != "abba_baseline_drift" {
		t.Fatalf("expected done leaning job, got %+v", final)
	}
	if benchCalled || final.TunedConfigPath != "" || final.Result.Overlay.HasChanges() {
		t.Fatalf("leaning result must not run benchmark or emit tuned config: bench=%v job=%+v", benchCalled, final)
	}
}
