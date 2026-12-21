package matrix

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/tuning"
)

func explicitBaselinePlan(runID string, preflight map[string]any) map[string]any {
	p := map[string]any{
		"schema_version": 3, "run_id": runID, "node": "test-node",
		"suite": "zh-core", "reasoning_mode": "off",
		"groups": []any{map[string]any{
			"id": "g1", "engines": []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
			"models": []any{map[string]any{"name": "M", "path": "/m/m.gguf"}}, "context_sizes": []any{4096},
			"variants": []any{
				map[string]any{"label": "default", "args": []any{}},
				map[string]any{"label": "fast", "args": []any{"-fa", "on"}},
				map[string]any{"label": "baseline", "args": []any{}},
			},
		}},
	}
	if preflight != nil {
		p["preflight"] = preflight
	}
	return p
}

func TestMatrixTuningVerdictsLedgerAndResumeDedup(t *testing.T) {
	tmp := t.TempDir()
	plan := map[string]any{
		"schema_version": 3, "run_id": "mx-ledger-resume", "node": "test-node",
		"suite": "zh-core", "reasoning_mode": "off", "preflight": map[string]any{"min_available_ram_gib": 4},
		"groups": []any{map[string]any{
			"id": "g1", "engines": []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
			"models": []any{map[string]any{"name": "M", "path": "/m/m.gguf"}}, "context_sizes": []any{4096},
			"variants": []any{
				map[string]any{"label": "baseline", "args": []any{}},
				map[string]any{"label": "crash-var", "args": []any{"-ctk", "q4_0"}},
				map[string]any{"label": "fast-var", "args": []any{"-fa", "on"}},
			},
		}},
	}
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), plan)
	outDir := filepath.Join(tmp, "out")
	ramGiB := 16.0
	probes := okProbes(16)
	probes.AvailableRAM = func(context.Context) int64 { return int64(ramGiB * float64(GiB)) }
	clean := tuning.NoiseClean

	deps := MatrixDeps{
		RunTrial: func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
			tid := filepath.Base(filepath.Dir(jobDir))
			runDir := filepath.Join(jobDir, "run")
			_ = os.MkdirAll(runDir, 0o755)
			switch {
			case strings.HasSuffix(tid, "--baseline"):
				return TrialOutcome{
					State: "done", RunPath: runDir,
					Metrics: map[string]any{"passed": 10, "total": 12, "decode_tokens_per_second": 40.0, "peak_rss_bytes": 2048},
					Tuning:  &TrialTuningEvidence{NoiseStatus: &clean, CaseQualities: map[string]string{"q1": "pass", "q2": "fail"}},
				}, nil
			case strings.HasSuffix(tid, "--crash-var"):
				ramGiB = 1.0
				return TrialOutcome{State: "failed", Reason: "engine_oom"}, nil
			default:
				return TrialOutcome{
					State: "done", RunPath: runDir,
					Metrics: map[string]any{"passed": 11, "total": 12, "decode_tokens_per_second": 48.0, "peak_rss_bytes": 2100},
					Tuning:  &TrialTuningEvidence{NoiseStatus: &clean, CaseQualities: map[string]string{"q1": "pass", "q2": "pass"}},
				}, nil
			}
		},
		ExportReport: fakeExporter(t), Probes: probes, SettleDuration: zeroDurationPtr(),
		Now: func() time.Time { return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) },
	}

	code1, _, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code1 != ExitBlocked {
		t.Fatalf("pass 1: code=%d err=%v", code1, err)
	}
	ledgerPath := filepath.Join(outDir, tuningLedgerFilename)
	entries1, err := tuning.ReadLedger(ledgerPath)
	if err != nil || len(entries1) != 2 || !entries1[1].Lossy || entries1[1].Verdict != tuning.VerdictFailed {
		t.Fatalf("pass 1 ledger: err=%v entries=%+v", err, entries1)
	}

	// Pass 2: resume recovers baseline CaseQualities from SQLite matrix.db and deduplicates ledger.
	ramGiB = 16.0
	code2, sum2, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code2 != ExitPartial {
		t.Fatalf("pass 2: code=%d err=%v", code2, err)
	}
	fastRow := sum2["trials"].([]map[string]any)[2]
	flips := pairedFlipsFromMap(fastRow["paired_flips"])
	if flips == nil || flips.NewPass != 1 || flips.NetDelta != 1 || fastRow["verdict"] != tuning.VerdictPassed {
		t.Fatalf("resumed fast-var verdict/flips unexpected: row=%+v flips=%+v", fastRow, flips)
	}
	entries2, err := tuning.ReadLedger(ledgerPath)
	if err != nil || len(entries2) != 3 || entries2[2].SpeedDeltaPct == nil || *entries2[2].SpeedDeltaPct != 20.0 {
		t.Fatalf("pass 2 ledger: err=%v entries=%+v", err, entries2)
	}

	// Pass 3: idempotent re-entry adds 0 duplicate ledger rows.
	if _, _, err := RunMatrix(context.Background(), planPath, outDir, deps); err != nil {
		t.Fatal(err)
	}
	if entries3, err := tuning.ReadLedger(ledgerPath); err != nil || len(entries3) != 3 {
		t.Fatalf("pass 3 ledger len=%d err=%v", len(entries3), err)
	}
}

func TestMatrixResumeDefersUntilExplicitBaselineAndHandlesLedgerError(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), explicitBaselinePlan("mx-defer", map[string]any{"min_available_ram_gib": 4}))
	outDir := filepath.Join(tmp, "out")
	ramGiB := 16.0
	probes := okProbes(16)
	probes.AvailableRAM = func(context.Context) int64 { return int64(ramGiB * float64(GiB)) }
	clean := tuning.NoiseClean

	deps := MatrixDeps{
		RunTrial: func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
			tid := filepath.Base(filepath.Dir(jobDir))
			runDir := filepath.Join(jobDir, "run")
			_ = os.MkdirAll(runDir, 0o755)
			speed := 60.0
			if strings.HasSuffix(tid, "--default") {
				speed = 40.0
			} else if strings.HasSuffix(tid, "--fast") {
				ramGiB, speed = 1.0, 48.0
			}
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 10, "total": 10, "decode_tokens_per_second": speed},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean},
			}, nil
		},
		ExportReport: fakeExporter(t), Probes: probes, SettleDuration: zeroDurationPtr(),
	}

	// Pass 1 blocked before explicit baseline -> defer verdicts & ledger.
	code1, sum1, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code1 != ExitBlocked {
		t.Fatalf("pass 1: code=%d err=%v", code1, err)
	}
	if _, ok := sum1["trials"].([]map[string]any)[1]["verdict"]; ok {
		t.Fatal("verdict must be deferred while explicit baseline is pending")
	}
	if _, err := os.Stat(filepath.Join(outDir, tuningLedgerFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("premature ledger file written: %v", err)
	}

	// Pass 2 completes baseline -> fast fails with -20% speed_regression.
	ramGiB = 16.0
	code2, sum2, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code2 != ExitComplete {
		t.Fatalf("pass 2: code=%d err=%v", code2, err)
	}
	fastRow := sum2["trials"].([]map[string]any)[1]
	delta, _ := asFloat64(fastRow["speed_delta_pct"])
	reasons, _ := asStringSlice(fastRow["verdict_reasons"])
	if fastRow["verdict"] != tuning.VerdictFailed || math.Abs(delta+20.0) > 1e-6 || !slices.Contains(reasons, "speed_regression") {
		t.Fatalf("unexpected pass 2 fast row: %+v", fastRow)
	}

	// Ledger write failure logs warning without blocking complete summary.
	outErr := filepath.Join(tmp, "out-ledger-err")
	var stderr bytes.Buffer
	code, _, err := RunMatrix(context.Background(), writeJSONTestFile(t, filepath.Join(tmp, "p-err.json"), sampleMatrixPlan(map[string]any{"smoke": nil})), outErr, MatrixDeps{
		RunTrial: func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
			runDir := filepath.Join(jobDir, "run")
			_ = os.MkdirAll(runDir, 0o755)
			_ = os.MkdirAll(filepath.Join(outErr, tuningLedgerFilename), 0o755)
			return TrialOutcome{State: "done", RunPath: runDir, Metrics: map[string]any{"passed": 10, "total": 10, "decode_tokens_per_second": 30.0}}, nil
		},
		ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr(), Stderr: &stderr,
	})
	if err != nil || code != ExitComplete || !strings.Contains(stderr.String(), "tuning ledger") {
		t.Fatalf("ledger error path failed: code=%d err=%v stderr=%q", code, err, stderr.String())
	}
}
