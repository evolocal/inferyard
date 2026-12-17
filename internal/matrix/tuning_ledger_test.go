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

func explicitBaselinePlan(runID string, preflight map[string]any) map[string]any {
	p := map[string]any{
		"schema_version": 3, "run_id": runID, "node": "test-node",
		"suite": "zh-core", "reasoning_mode": "off",
		"groups": []any{map[string]any{
			"id":            "g1",
			"engines":       []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
			"models":        []any{map[string]any{"name": "M", "path": "/m/m.gguf"}},
			"context_sizes": []any{4096},
			"variants": []any{
				map[string]any{"label": "default", "args": []any{}},
				map[string]any{"label": "fast", "args": []any{"--x"}},
				map[string]any{"label": "baseline", "args": []any{}},
			},
		}},
	}
	if preflight != nil {
		p["preflight"] = preflight
	}
	return p
}

func TestMatrixResumeDefersVerdictAndLedgerUntilExplicitBaseline(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), explicitBaselinePlan("mx-probe-resume", map[string]any{"min_available_ram_gib": 4}))
	outDir := filepath.Join(tmp, "out")

	ramGiB := 16.0
	probes := okProbes(16)
	probes.AvailableRAM = func(context.Context) int64 { return int64(ramGiB * float64(GiB)) }

	clean := tuning.NoiseClean
	execCalls := map[string]int{}
	exec := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		tid := filepath.Base(filepath.Dir(jobDir))
		execCalls[tid]++
		runDir := filepath.Join(jobDir, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		speed := 60.0
		switch {
		case strings.HasSuffix(tid, "--default"):
			speed = 40.0
		case strings.HasSuffix(tid, "--fast"):
			ramGiB, speed = 1.0, 48.0 // trigger preflight block before baseline on pass 1
		}
		return TrialOutcome{
			State: "done", RunPath: runDir,
			Metrics: map[string]any{"passed": 10, "total": 10, "decode_tokens_per_second": speed},
			Tuning:  &TrialTuningEvidence{NoiseStatus: &clean},
		}, nil
	})
	deps := MatrixDeps{
		Executor: exec, ExportReport: fakeExporter(t), Probes: probes,
		SettleDuration: zeroDurationPtr(),
		Now:            func() time.Time { return time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC) },
	}

	// Pass 1: blocked before explicit baseline -> defer verdicts and ledger rows.
	code1, sum1, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code1 != ExitBlocked || sum1["status"] != "blocked" {
		t.Fatalf("pass 1: code=%d err=%v sum=%v", code1, err, sum1)
	}
	rows1 := sum1["trials"].([]map[string]any)
	for _, idx := range []int{0, 1} {
		for _, f := range []string{"verdict", "verdict_reasons", "speed_delta_pct"} {
			if _, ok := rows1[idx][f]; ok {
				t.Fatalf("pass 1 trial[%d] must defer %s while baseline pending, got %+v", idx, f, rows1[idx])
			}
		}
	}
	if rows1[2]["status"] != "pending" {
		t.Fatalf("expected baseline pending after pass 1, got %+v", rows1[2])
	}
	ledgerPath := filepath.Join(outDir, "tuning-ledger.jsonl")
	if _, statErr := os.Stat(ledgerPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("pass 1 must not write premature ledger file, statErr=%v", statErr)
	}

	// Pass 2: restore RAM and resume -> baseline completes; fast is failed (-20%) in summary & ledger.
	ramGiB = 16.0
	code2, sum2, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code2 != ExitComplete || sum2["status"] != "complete" {
		t.Fatalf("pass 2: code=%d err=%v sum=%v", code2, err, sum2)
	}
	byVar := map[string]map[string]any{}
	for _, row := range sum2["trials"].([]map[string]any) {
		byVar[asString(row["variant"])] = row
	}
	fastSum := byVar["fast"]
	delta, ok := asFloat64(fastSum["speed_delta_pct"])
	reasons, _ := asStringSlice(fastSum["verdict_reasons"])
	if fastSum["verdict"] != tuning.VerdictFailed || !ok || math.Abs(delta+20.0) > 1e-6 || !slices.Contains(reasons, "speed_regression") {
		t.Fatalf("pass 2 summary fast = %+v, want failed -20%% speed_regression", fastSum)
	}
	if _, ok := byVar["baseline"]["verdict"]; ok {
		t.Fatalf("pass 2 baseline must omit verdict, got %+v", byVar["baseline"])
	}

	entries, err := tuning.ReadLedger(ledgerPath)
	if err != nil || len(entries) != 3 {
		t.Fatalf("pass 2 ledger: len=%d err=%v entries=%+v", len(entries), err, entries)
	}
	ledgerByVar := map[string]tuning.LedgerEntry{}
	for _, e := range entries {
		if _, dup := ledgerByVar[e.Variant]; dup {
			t.Fatalf("duplicate ledger row for %q: %+v", e.Variant, entries)
		}
		ledgerByVar[e.Variant] = e
	}
	fl := ledgerByVar["fast"]
	if fl.Verdict != tuning.VerdictFailed || fl.SpeedDeltaPct == nil || math.Abs(*fl.SpeedDeltaPct+20.0) > 1e-6 || !slices.Contains(fl.VerdictReasons, "speed_regression") {
		t.Fatalf("ledger fast = %+v, want failed -20%% speed_regression", fl)
	}
	if dl := ledgerByVar["default"]; dl.Verdict != tuning.VerdictFailed || dl.SpeedDeltaPct == nil || math.Abs(*dl.SpeedDeltaPct+100.0/3.0) > 1e-6 {
		t.Fatalf("ledger default = %+v, want failed -33.33%%", dl)
	}
	if bl := ledgerByVar["baseline"]; bl.Verdict != "" || bl.SpeedDeltaPct != nil || bl.SpeedTPS == nil || *bl.SpeedTPS != 60.0 {
		t.Fatalf("ledger baseline = %+v", bl)
	}

	// Pass 3: idempotent re-run adds 0 rows and re-executes 0 trials.
	if code3, _, err := RunMatrix(context.Background(), planPath, outDir, deps); err != nil || code3 != ExitComplete {
		t.Fatalf("pass 3: code=%d err=%v", code3, err)
	}
	if entries3, err := tuning.ReadLedger(ledgerPath); err != nil || len(entries3) != 3 {
		t.Fatalf("pass 3 ledger: len=%d err=%v", len(entries3), err)
	}
	for tid, n := range execCalls {
		if n != 1 {
			t.Fatalf("trial %s ran %d times, want 1", tid, n)
		}
	}
}

func TestMatrixLedgerFlushesCandidatesWhenExplicitBaselineFails(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), explicitBaselinePlan("mx-failed-base", nil))
	outDir := filepath.Join(tmp, "out")

	exec := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		tid := filepath.Base(filepath.Dir(jobDir))
		if strings.HasSuffix(tid, "--baseline") {
			return TrialOutcome{State: "failed", Reason: "engine_crash"}, nil
		}
		runDir := filepath.Join(jobDir, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		speed := 40.0
		if strings.HasSuffix(tid, "--fast") {
			speed = 48.0
		}
		return TrialOutcome{State: "done", RunPath: runDir, Metrics: map[string]any{"passed": 10, "total": 10, "decode_tokens_per_second": speed}}, nil
	})

	code, sum, err := RunMatrix(context.Background(), planPath, outDir, MatrixDeps{
		Executor: exec, ExportReport: fakeExporter(t), Probes: okProbes(16), SettleDuration: zeroDurationPtr(),
	})
	if err != nil || code != ExitPartial || sum["status"] != "partial" {
		t.Fatalf("unexpected result: code=%d err=%v sum=%v", code, err, sum)
	}
	entries, err := tuning.ReadLedger(filepath.Join(outDir, "tuning-ledger.jsonl"))
	if err != nil || len(entries) != 3 || entries[0].Verdict != "" || entries[1].Verdict != "" || entries[2].Verdict != tuning.VerdictFailed {
		t.Fatalf("unexpected ledger after terminal failed baseline: err=%v entries=%+v", err, entries)
	}
}
