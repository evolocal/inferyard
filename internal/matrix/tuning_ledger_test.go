package matrix

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/tuning"
)

func TestMatrixTuningLedgerWriteAndResumeDeduplication(t *testing.T) {
	tmp := t.TempDir()
	plan := map[string]any{
		"schema_version": 3,
		"run_id":         "mx-ledger-resume",
		"node":           "test-node",
		"suite":          "zh-core",
		"reasoning_mode": "off",
		"preflight":      map[string]any{"min_available_ram_gib": 4},
		"groups": []any{
			map[string]any{
				"id":            "g1",
				"engines":       []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": "/m/m.gguf"}},
				"context_sizes": []any{4096},
				"variants": []any{
					map[string]any{"label": "baseline", "args": []any{}},
					map[string]any{"label": "crash-var", "args": []any{"-ctk", "q4_0"}},
					map[string]any{"label": "fast-var", "args": []any{"-fa", "on"}},
				},
			},
		},
	}
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), plan)
	outDir := filepath.Join(tmp, "out")

	ramGiB := 16.0
	probes := okProbes(16)
	probes.AvailableRAM = func(context.Context) int64 { return int64(ramGiB * float64(GiB)) }

	clean := tuning.NoiseClean
	exec := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		trialID := filepath.Base(filepath.Dir(jobDir))
		runDir := filepath.Join(jobDir, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		switch {
		case strings.HasSuffix(trialID, "--baseline"):
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 10, "total": 12, "decode_tokens_per_second": 40.0, "peak_rss_bytes": 2048},
				Tuning: &TrialTuningEvidence{
					NoiseStatus:   &clean,
					CaseQualities: map[string]string{"q1": "pass", "q2": "fail"},
				},
			}, nil

		case strings.HasSuffix(trialID, "--crash-var"):
			// Drop RAM after crash-var so fast-var is blocked on the first attempt.
			ramGiB = 1.0
			return TrialOutcome{State: "failed", Reason: "engine_oom"}, nil

		default: // fast-var on resumed run
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 11, "total": 12, "decode_tokens_per_second": 48.0, "peak_rss_bytes": 2100},
				Tuning: &TrialTuningEvidence{
					NoiseStatus:   &clean,
					CaseQualities: map[string]string{"q1": "pass", "q2": "pass"},
				},
			}, nil
		}
	})

	fixedNow := func() time.Time { return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) }
	deps := MatrixDeps{
		Executor:       exec,
		ExportReport:   fakeExporter(t),
		Probes:         probes,
		SettleDuration: zeroDurationPtr(),
		Now:            fixedNow,
	}

	// Pass 1: baseline (done), crash-var (failed), fast-var (pending due to RAM block).
	code1, sum1, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code1 != ExitBlocked || sum1["status"] != "blocked" {
		t.Fatalf("pass 1 unexpected: code=%d err=%v sum=%v", code1, err, sum1)
	}
	ledgerPath := filepath.Join(outDir, "tuning-ledger.jsonl")
	entries1, err := tuning.ReadLedger(ledgerPath)
	if err != nil {
		t.Fatalf("ReadLedger pass 1: %v", err)
	}
	if len(entries1) != 2 {
		t.Fatalf("expected 2 ledger entries after pass 1 (done + failed, skipping pending), got %d: %+v", len(entries1), entries1)
	}
	if entries1[0].Source != "matrix" || entries1[0].RunID != "mx-ledger-resume" || entries1[0].Variant != "baseline" ||
		entries1[0].Family != "llama-cpp" || entries1[0].Verdict != "" || entries1[0].SpeedTPS == nil || *entries1[0].SpeedTPS != 40.0 {
		t.Fatalf("unexpected baseline ledger entry: %+v", entries1[0])
	}
	if entries1[1].Variant != "crash-var" || !entries1[1].Lossy || entries1[1].Verdict != tuning.VerdictFailed ||
		len(entries1[1].VerdictReasons) != 1 || entries1[1].VerdictReasons[0] != "engine_oom" {
		t.Fatalf("unexpected failed ledger entry: %+v", entries1[1])
	}

	// Pass 2: restore RAM and resume. fast-var finishes; baseline/crash-var must not duplicate.
	ramGiB = 16.0
	code2, sum2, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code2 != ExitPartial || sum2["status"] != "partial" {
		t.Fatalf("pass 2 unexpected: code=%d err=%v sum=%v", code2, err, sum2)
	}
	// Cross-resume paired_flips must recover baseline's CaseQualities persisted in state.json.
	fastRow := sum2["trials"].([]map[string]any)[2]
	flips := pairedFlipsFromMap(fastRow["paired_flips"])
	if flips == nil || flips.ComparedCases != 2 || flips.NewPass != 1 || flips.NewFail != 0 || flips.NetDelta != 1 {
		t.Fatalf("expected resumed paired_flips (+1/-0), got %+v", flips)
	}
	if fastRow["verdict"] != tuning.VerdictPassed {
		t.Fatalf("expected fast-var verdict=passed on resume, got %+v", fastRow)
	}

	entries2, err := tuning.ReadLedger(ledgerPath)
	if err != nil {
		t.Fatalf("ReadLedger pass 2: %v", err)
	}
	if len(entries2) != 3 {
		t.Fatalf("expected exactly 3 deduplicated ledger entries after resume, got %d: %+v", len(entries2), entries2)
	}
	if entries2[2].Variant != "fast-var" || entries2[2].Verdict != tuning.VerdictPassed ||
		entries2[2].PairedFlips == nil || entries2[2].PairedFlips.NewPass != 1 ||
		entries2[2].SpeedDeltaPct == nil || *entries2[2].SpeedDeltaPct != 20.0 {
		t.Fatalf("unexpected resumed fast-var ledger entry: %+v", entries2[2])
	}

	// Pass 3: re-entering again (even when partial doesn't hit preserved shortcut) must add 0 rows.
	code3, _, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code3 != ExitPartial {
		t.Fatalf("pass 3 unexpected: code=%d err=%v", code3, err)
	}
	entries3, err := tuning.ReadLedger(ledgerPath)
	if err != nil {
		t.Fatalf("ReadLedger pass 3: %v", err)
	}
	if len(entries3) != 3 {
		t.Fatalf("expected 3 ledger entries after idempotent pass 3, got %d", len(entries3))
	}
}

func TestMatrixTuningLedgerWriteFailureLogsWithoutBlockingSummary(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(map[string]any{"smoke": nil}))
	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	exec := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		runDir := filepath.Join(jobDir, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		// Place a directory at tuning-ledger.jsonl during execution so AppendLedger fails.
		_ = os.MkdirAll(filepath.Join(outDir, "tuning-ledger.jsonl"), 0o755)
		return TrialOutcome{
			State:   "done",
			RunPath: runDir,
			Metrics: map[string]any{"passed": 10, "total": 10, "decode_tokens_per_second": 30.0},
		}, nil
	})

	code, summary, err := RunMatrix(context.Background(), planPath, outDir, MatrixDeps{
		Executor:       exec,
		ExportReport:   fakeExporter(t),
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
		Stderr:         &stderr,
	})
	if err != nil || code != ExitComplete || summary["status"] != "complete" {
		t.Fatalf("ledger write error must not block summary success: code=%d err=%v sum=%v", code, err, summary)
	}
	if _, statErr := os.Stat(filepath.Join(outDir, "matrix-summary.json")); statErr != nil {
		t.Fatalf("expected matrix-summary.json on disk: %v", statErr)
	}
	if !strings.Contains(stderr.String(), "tuning ledger") {
		t.Fatalf("expected warning logged to stderr when ledger path is a directory, got %q", stderr.String())
	}
}
