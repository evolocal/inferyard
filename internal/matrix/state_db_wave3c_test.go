package matrix

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/store"
	"inferyard/internal/tuning"
)

func TestMatrixSQLiteZeroMidRunStateJSONAndLiveMCPProgress(t *testing.T) {
	tmp := t.TempDir()
	plan := sampleMatrixPlan(map[string]any{"smoke": nil})
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), plan)
	outDir := filepath.Join(tmp, "out")

	mcp := NewMCPTools(DefaultVersion)
	seenRunningInDB := 0
	exec := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		// Mid-run invariant: state.json must NOT be written during trial execution!
		if _, err := os.Stat(filepath.Join(outDir, "state.json")); !os.IsNotExist(err) {
			t.Errorf("state.json must not be written mid-run, stat err=%v", err)
		}
		// Live progress must already be queryable via .node-state/matrix.db!
		statusRaw, err := mcp.handleStatus(map[string]any{"out": outDir})
		if err != nil {
			t.Errorf("handleStatus mid-run: %v", err)
		} else {
			statusMap := asMap(statusRaw)
			prog, _ := statusMap["progress"].(map[string]int)
			if prog == nil {
				t.Errorf("expected live progress from matrix.db mid-run, got %#v", statusMap["progress"])
			} else if prog["running"] == 1 {
				seenRunningInDB++
			}
		}

		runDir := filepath.Join(jobDir, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		return TrialOutcome{
			State:   "done",
			RunPath: runDir,
			Metrics: map[string]any{"passed": 5, "total": 5, "decode_tokens_per_second": 42.0},
		}, nil
	})

	code, summary, err := RunMatrix(context.Background(), planPath, outDir, MatrixDeps{
		Executor:       exec,
		ExportReport:   fakeExporter(t),
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
	})
	if err != nil || code != ExitComplete || summary["status"] != "complete" {
		t.Fatalf("RunMatrix failed: code=%d err=%v summary=%v", code, err, summary)
	}
	if seenRunningInDB < 2 {
		t.Fatalf("expected live running=1 observed in matrix.db for all trials, got %d", seenRunningInDB)
	}
	// Final snapshot state.json is written once at completion for external contract compatibility.
	if _, err := os.Stat(filepath.Join(outDir, "state.json")); err != nil {
		t.Fatalf("expected final state.json snapshot after completion: %v", err)
	}
	// Verify SQLite holds all completed trial rows.
	wdb, err := store.OpenWorkspaceDBAt(matrixDBPath(outDir), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("open matrix.db: %v", err)
	}
	defer func() { _ = wdb.Close() }()
	rows, err := wdb.ListMatrixTrials(context.Background(), asString(plan["run_id"]))
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected 2 trial rows in matrix.db, got len=%d err=%v", len(rows), err)
	}
	for _, r := range rows {
		if r.Status != "done" {
			t.Fatalf("expected trial %s done in matrix.db, got %q", r.TrialID, r.Status)
		}
	}
}

func TestMatrixSQLiteCrashResumeWithoutStateJSON(t *testing.T) {
	tmp := t.TempDir()
	plan := sampleMatrixPlan(map[string]any{"smoke": nil})
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), plan)
	outDir := filepath.Join(tmp, "out")

	ctx, cancel := context.WithCancel(context.Background())
	pass1Calls := 0
	exec1 := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		pass1Calls++
		runDir := filepath.Join(jobDir, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		if pass1Calls == 1 {
			// Cancel after first trial finishes so trial 2 stays pending.
			cancel()
		}
		return TrialOutcome{
			State:   "done",
			RunPath: runDir,
			Metrics: map[string]any{"passed": 5, "total": 5, "decode_tokens_per_second": 40.0},
		}, nil
	})
	code1, _, err1 := RunMatrix(ctx, planPath, outDir, MatrixDeps{
		Executor:       exec1,
		ExportReport:   fakeExporter(t),
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
	})
	if code1 != ExitInterrupted || err1 == nil {
		t.Fatalf("expected ExitInterrupted on pass 1, got code=%d err=%v", code1, err1)
	}
	// Simulate hard crash where state.json was never written — ONLY .node-state/matrix.db exists!
	_ = os.Remove(filepath.Join(outDir, "state.json"))

	pass2Calls := 0
	exec2 := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		pass2Calls++
		runDir := filepath.Join(jobDir, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		return TrialOutcome{
			State:   "done",
			RunPath: runDir,
			Metrics: map[string]any{"passed": 5, "total": 5, "decode_tokens_per_second": 45.0},
		}, nil
	})
	code2, sum2, err2 := RunMatrix(context.Background(), planPath, outDir, MatrixDeps{
		Executor:       exec2,
		ExportReport:   fakeExporter(t),
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
	})
	if err2 != nil || code2 != ExitComplete || sum2["status"] != "complete" {
		t.Fatalf("resume from matrix.db failed: code=%d err=%v sum=%v", code2, err2, sum2)
	}
	if pass2Calls != 1 {
		t.Fatalf("expected exactly 1 remaining trial executed on SQLite crash resume, got %d", pass2Calls)
	}
}

func TestMatrixLegacyStateJSONOneTimeImportAndMultiModelLedgerDedup(t *testing.T) {
	tmp := t.TempDir()
	// Plan with two models both sharing variant="baseline" to verify tuning_ledger PK does not collide.
	plan := map[string]any{
		"schema_version": 3,
		"run_id":         "mx-legacy-import",
		"node":           "test-node",
		"suite":          "zh-core",
		"reasoning_mode": "off",
		"groups": []any{
			map[string]any{
				"id":      "g1",
				"engines": []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
				"models": []any{
					map[string]any{"name": "ModelA", "path": "/m/a.gguf"},
					map[string]any{"name": "ModelB", "path": "/m/b.gguf"},
				},
				"context_sizes": []any{4096},
				"variants":      []any{map[string]any{"label": "baseline", "args": []any{}}},
			},
		},
	}
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), plan)
	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}

	trials, err := Expand(plan)
	if err != nil || len(trials) != 2 {
		t.Fatalf("Expand: len=%d err=%v", len(trials), err)
	}

	// Seed legacy matrix-plan.json + state.json (NO .node-state/matrix.db!) with trial 0 already done.
	run0Dir := filepath.Join(outDir, "trials", trials[0].TrialID, "attempt-1", "run")
	if err := os.MkdirAll(run0Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSONTestFile(t, filepath.Join(outDir, "matrix-plan.json"), plan)
	rec0 := initialTrialRecord(plan, trials[0])
	rec0["status"] = "done"
	rec0["run_path"] = run0Dir
	rec0["passed"] = 5
	rec0["total"] = 5
	rec0["decode_tokens_per_second"] = 50.0
	rec0["speed_metric"] = "decode_tokens_per_second"
	legacyState := &matrixState{
		StartedAt: "2026-12-18T00:00:00Z",
		Trials: map[string]map[string]any{
			trials[0].TrialID: rec0,
			trials[1].TrialID: initialTrialRecord(plan, trials[1]),
		},
		Smoke:          map[string]map[string]any{},
		CaseQualities:  map[string]map[string]string{},
		LedgerRecorded: map[string]bool{},
	}
	if err := saveMatrixState(outDir, legacyState); err != nil {
		t.Fatal(err)
	}

	// Inject a caller-managed WorkspaceDB to verify deps.Store integration as well.
	wsDB, err := store.OpenWorkspaceDB(filepath.Join(tmp, "ws"), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wsDB.Close() }()

	executed := 0
	exec := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		executed++
		runDir := filepath.Join(jobDir, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		return TrialOutcome{
			State:   "done",
			RunPath: runDir,
			Metrics: map[string]any{"passed": 5, "total": 5, "decode_tokens_per_second": 55.0},
		}, nil
	})
	code, sum, err := RunMatrix(context.Background(), planPath, outDir, MatrixDeps{
		Executor:       exec,
		ExportReport:   fakeExporter(t),
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
		Store:          wsDB,
	})
	if err != nil || code != ExitComplete || sum["status"] != "complete" {
		t.Fatalf("RunMatrix legacy import failed: code=%d err=%v sum=%v", code, err, sum)
	}
	if executed != 1 {
		t.Fatalf("expected only 1 trial executed after legacy state.json import, got %d", executed)
	}
	// Verify BOTH baseline models were recorded into tuning_ledger (both JSONL and SQLite) with zero PK collision!
	entries, err := tuning.ReadLedger(filepath.Join(outDir, tuningLedgerFilename))
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected 2 tuning-ledger.jsonl entries for 2 models sharing variant=baseline, got len=%d err=%v", len(entries), err)
	}
	dbLedger, err := wsDB.ListTuningLedgerRows(context.Background(), store.Budget{})
	if err != nil || len(dbLedger) != 2 {
		t.Fatalf("expected 2 tuning_ledger rows in WorkspaceDB, got len=%d err=%v", len(dbLedger), err)
	}
}
