package matrix

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/tuning"
)

type fakeMatrixThermalSampler struct {
	readings []platforms.ThermalReading
	idx      int
}

func (f *fakeMatrixThermalSampler) Sample(context.Context) platforms.ThermalReading {
	if len(f.readings) == 0 {
		return platforms.ThermalReading{}
	}
	pos := f.idx
	if pos >= len(f.readings) {
		pos = len(f.readings) - 1
	}
	f.idx++
	return f.readings[pos]
}

func (f *fakeMatrixThermalSampler) Close() {}

func matrixThermalSample(tempC, freqHz float64) platforms.ThermalReading {
	return platforms.ThermalReading{
		Available: true, Source: "fake",
		SensorTemps: map[string]float64{"gpu": tempC},
		SensorFreqs: map[string]float64{"cpu0": freqHz},
	}
}

func matrixThreeVariantPlan(runID string, tiebreakCfg map[string]any) map[string]any {
	plan := map[string]any{
		"schema_version": 3, "run_id": runID, "node": "test-node", "suite": "zh-core", "reasoning_mode": "on",
		"groups": []any{map[string]any{
			"id": "g1", "engines": []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
			"models": []any{map[string]any{"name": "M", "path": "/m/m.gguf"}}, "context_sizes": []any{8192},
			"variants": []any{
				map[string]any{"label": "baseline", "args": []any{}},
				map[string]any{"label": "fa-on", "args": []any{"-fa", "on"}},
				map[string]any{"label": "slow-var", "args": []any{"-ub", "128"}},
			},
			"min_speed_tps": 20,
		}},
	}
	if tiebreakCfg != nil {
		plan["tiebreak_abba"] = tiebreakCfg
	}
	return plan
}

func TestMatrixFastScreenSkipsABBAWhenWinnerClear(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), matrixThreeVariantPlan("mx-clear-win", nil))
	outDir := filepath.Join(tmp, "out")
	clean := tuning.NoiseClean
	var runs int

	deps := MatrixDeps{
		RunTrial: func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
			runs++
			runDir := filepath.Join(jobDir, "run")
			_ = os.MkdirAll(runDir, 0o755)
			tid := filepath.Base(filepath.Dir(jobDir))
			spd := 40.0
			if strings.HasSuffix(tid, "--fa-on") {
				spd = 52.0
			} else if strings.HasSuffix(tid, "--baseline") {
				spd = 46.0
			}
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 95, "total": 100, "decode_tokens_per_second": spd, "peak_rss_bytes": 4e9},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean},
			}, nil
		},
		ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr(),
	}

	code, summary, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code != ExitComplete {
		t.Fatalf("RunMatrix: code=%d err=%v", code, err)
	}
	if runs != 3 {
		t.Fatalf("expected single-round fast screen (3 runs), got %d", runs)
	}
	if _, hasTB := summary["tiebreaks"]; hasTB {
		t.Fatalf("expected no tiebreaks when gap exceeds noise band, got %+v", summary["tiebreaks"])
	}
}

func TestMatrixCloseTopTwoTriggersABBAWithWashoutAndFlipsWinner(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), matrixThreeVariantPlan("mx-abba-flip", nil))
	outDir := filepath.Join(tmp, "out")
	clean := tuning.NoiseClean

	cur := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	var slept time.Duration
	clk := &tuning.WashoutClock{
		Now: func() time.Time { return cur },
		Sleep: func(_ context.Context, d time.Duration) error {
			cur = cur.Add(d)
			slept += d
			return nil
		},
	}
	sampler := &fakeMatrixThermalSampler{readings: []platforms.ThermalReading{matrixThermalSample(48.0, 3.0e9)}}

	var order []string
	deps := MatrixDeps{
		RunTrial: func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
			runDir := filepath.Join(jobDir, "run")
			_ = os.MkdirAll(runDir, 0o755)
			parent := filepath.Base(filepath.Dir(jobDir))
			args, _ := asStringSlice(params["extra_args"])
			isFA := slices.Contains(args, "-fa")
			isSlow := slices.Contains(args, "-ub")

			if strings.HasPrefix(parent, "abba_") {
				order = append(order, parent)
				spd := 50.0
				if isFA {
					spd = 54.0
				}
				return TrialOutcome{
					State: "done", RunPath: runDir,
					Metrics: map[string]any{"passed": 95, "total": 100, "decode_tokens_per_second": spd, "peak_rss_bytes": 4e9},
					Tuning:  &TrialTuningEvidence{NoiseStatus: &clean, CaseQualities: map[string]string{"q1": "pass", "q2": "pass"}},
				}, nil
			}
			spd := 50.5
			if isFA {
				spd = 49.8
			} else if isSlow {
				spd = 38.0
			}
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 95, "total": 100, "decode_tokens_per_second": spd, "peak_rss_bytes": 4e9},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean},
			}, nil
		},
		ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr(),
		ThermalSampler: sampler, WashoutClock: clk,
	}

	code, summary, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code != ExitComplete {
		t.Fatalf("RunMatrix: code=%d err=%v", code, err)
	}
	wantOrder := []string{"abba_a_1", "abba_b_1", "abba_b_2", "abba_a_2"}
	if !slices.Equal(order, wantOrder) {
		t.Fatalf("ABBA block order = %v, want %v", order, wantOrder)
	}
	if slept < 20*time.Second {
		t.Fatalf("expected >=20s washout wait across 4 transitions, got %v", slept)
	}
	tbs, ok := asSliceOfMaps(summary["tiebreaks"])
	if !ok || len(tbs) != 1 {
		t.Fatalf("expected 1 tiebreak entry, got %+v", summary["tiebreaks"])
	}
	tb := tbs[0]
	if tb["status"] != tuning.TiebreakStatusConfirmed || tb["winner_side"] != "b" || tb["winner_trial_id"] != "g1--e0m0--c8192--fa-on" || !asBool(tb["flipped"]) || tb["verdict"] != tuning.VerdictPassed {
		t.Fatalf("unexpected tiebreak result: %+v", tb)
	}
	washout := asMap(asMap(tb["abba"])["washout"])
	if washout == nil || washout["status"] != tuning.WashoutStatusSettled || !asBool(washout["all_settled"]) {
		t.Fatalf("expected settled washout in matrix summary, got %+v", washout)
	}
	if err := ValidateSummaryDocument(summary); err != nil {
		t.Fatalf("ValidateSummaryDocument failed: %v", err)
	}
}

func TestMatrixTiebreakThermalCarryoverDowngradesAndOptOutWorks(t *testing.T) {
	tmp := t.TempDir()
	planOptOut := writeJSONTestFile(t, filepath.Join(tmp, "optout.json"), matrixThreeVariantPlan("mx-optout", map[string]any{"enabled": false}))
	runs := 0
	clean := tuning.NoiseClean
	code, sum, err := RunMatrix(context.Background(), planOptOut, filepath.Join(tmp, "out-optout"), MatrixDeps{
		RunTrial: func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
			runs++
			runDir := filepath.Join(jobDir, "run")
			_ = os.MkdirAll(runDir, 0o755)
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 95, "total": 100, "decode_tokens_per_second": 50.0, "peak_rss_bytes": 4e9},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean},
			}, nil
		},
		ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr(),
	})
	if err != nil || code != ExitComplete || runs != 3 || sum["tiebreaks"] != nil {
		t.Fatalf("opt-out failed: code=%d err=%v runs=%d tiebreaks=%+v", code, err, runs, sum["tiebreaks"])
	}

	planHot := writeJSONTestFile(t, filepath.Join(tmp, "hot.json"), matrixThreeVariantPlan("mx-hot", map[string]any{
		"washout": map[string]any{"min_seconds": 5, "max_seconds": 5, "temp_tolerance_c": 3},
	}))
	cur := time.Date(2027, 1, 2, 13, 0, 0, 0, time.UTC)
	clk := &tuning.WashoutClock{
		Now:   func() time.Time { return cur },
		Sleep: func(_ context.Context, d time.Duration) error { cur = cur.Add(d); return nil },
	}
	sampler := &fakeMatrixThermalSampler{readings: []platforms.ThermalReading{
		matrixThermalSample(50.0, 3.0e9),
		matrixThermalSample(50.0, 3.0e9),
		matrixThermalSample(50.0, 3.0e9),
		matrixThermalSample(50.0, 3.0e9),
		matrixThermalSample(62.0, 3.0e9),
		matrixThermalSample(62.0, 3.0e9),
		matrixThermalSample(62.0, 3.0e9),
		matrixThermalSample(62.0, 3.0e9),
		matrixThermalSample(62.0, 3.0e9),
		matrixThermalSample(62.0, 3.0e9),
		matrixThermalSample(50.0, 3.0e9),
		matrixThermalSample(50.0, 3.0e9),
		matrixThermalSample(50.0, 3.0e9),
	}}
	codeHot, sumHot, err := RunMatrix(context.Background(), planHot, filepath.Join(tmp, "out-hot"), MatrixDeps{
		RunTrial: func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
			runDir := filepath.Join(jobDir, "run")
			_ = os.MkdirAll(runDir, 0o755)
			args, _ := asStringSlice(params["extra_args"])
			isFA := slices.Contains(args, "-fa")
			isSlow := slices.Contains(args, "-ub")
			parent := filepath.Base(filepath.Dir(jobDir))
			spd := 50.0
			if strings.HasPrefix(parent, "abba_") && isFA {
				spd = 56.0
			} else if isFA {
				spd = 49.8
			} else if isSlow {
				spd = 35.0
			}
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 95, "total": 100, "decode_tokens_per_second": spd, "peak_rss_bytes": 4e9},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean},
			}, nil
		},
		ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr(),
		ThermalSampler: sampler, WashoutClock: clk,
	})
	if err != nil || codeHot != ExitComplete {
		t.Fatalf("hot matrix failed: code=%d err=%v", codeHot, err)
	}
	tbs, _ := asSliceOfMaps(sumHot["tiebreaks"])
	if len(tbs) != 1 || tbs[0]["status"] != tuning.TiebreakStatusInconclusive || tbs[0]["verdict"] != tuning.VerdictLeaning {
		t.Fatalf("expected thermal carryover leaning tiebreak, got %+v", tbs)
	}
	reasons, _ := asStringSlice(tbs[0]["reasons"])
	if !slices.Contains(reasons, "thermal_carryover") {
		t.Fatalf("expected thermal_carryover reason, got %v", reasons)
	}

	planUnscored := matrixThreeVariantPlan("mx-unscored", nil)
	planUnscored["suite"] = "zh-svg-pelican"
	unscoredRuns := 0
	codeU, sumU, err := RunMatrix(context.Background(), writeJSONTestFile(t, filepath.Join(tmp, "unscored.json"), planUnscored), filepath.Join(tmp, "out-unscored"), MatrixDeps{
		RunTrial: func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
			unscoredRuns++
			runDir := filepath.Join(jobDir, "run")
			_ = os.MkdirAll(runDir, 0o755)
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": nil, "total": nil, "decode_tokens_per_second": 50.0, "peak_rss_bytes": 4e9},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean},
			}, nil
		},
		ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr(),
	})
	if err != nil || codeU != ExitComplete || unscoredRuns != 3 || sumU["tiebreaks"] != nil {
		t.Fatalf("unscored suite must not trigger tiebreak: code=%d err=%v runs=%d tb=%+v", codeU, err, unscoredRuns, sumU["tiebreaks"])
	}
}
