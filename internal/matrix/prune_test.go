package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func seedRawMatrixPayload(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestMatrixRunPruneRawCompleteDeletesRawAndKeepsSummaryAndReport(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(nil))
	outDir := filepath.Join(tmp, "out")
	seedRawMatrixPayload(t, filepath.Join(outDir, MatrixLogFile), 32)
	seedRawMatrixPayload(t, filepath.Join(outDir, NodeStateDir, "services", "svc-1", "engine.log"), 128)

	exec := TrialFunc(func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
		runDir := filepath.Join(jobDir, "results", "run-1")
		seedRawMatrixPayload(t, filepath.Join(runDir, "events.jsonl.gz"), 256)
		return TrialOutcome{
			State:   "done",
			RunPath: runDir,
			Metrics: map[string]any{
				"passed":                   10,
				"total":                    10,
				"decode_tokens_per_second": 45.0,
			},
		}, nil
	})

	var stderr bytes.Buffer
	code, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath: planPath,
		OutDir:   outDir,
		Version:  DefaultVersion,
		Stderr:   &stderr,
		PruneRaw: true,
		Deps: &MatrixDeps{
			Executor:       exec,
			ExportReport:   fakeExporter(t),
			Probes:         okProbes(32),
			SettleDuration: zeroDurationPtr(),
			Version:        DefaultVersion,
			Stderr:         &stderr,
		},
	})
	if err != nil {
		t.Fatalf("ExecuteMatrixRun: %v", err)
	}
	if code != ExitComplete || env.Status != "complete" {
		t.Fatalf("expected complete exit 0, got code=%d env=%+v", code, env)
	}
	if env.Details["pruned_raw"] != true {
		t.Fatalf("expected pruned_raw=true, got details=%+v", env.Details)
	}
	if _, hasReason := env.Details["prune_skipped_reason"]; hasReason {
		t.Fatalf("unexpected prune_skipped_reason on complete prune: %+v", env.Details)
	}
	prunedPaths, ok := env.Details["pruned_paths"].([]string)
	if !ok || len(prunedPaths) != 3 {
		t.Fatalf("expected 3 pruned paths (smoke, trials, .node-state), got %#v", env.Details["pruned_paths"])
	}
	reclaimed, ok := env.Details["reclaimed_bytes"].(int64)
	if !ok || reclaimed < 128+256*3 {
		t.Fatalf("expected reclaimed_bytes >= %d, got %v", 128+256*3, env.Details["reclaimed_bytes"])
	}

	for _, removedName := range []string{"smoke", "trials", NodeStateDir} {
		if _, err := os.Stat(filepath.Join(outDir, removedName)); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", removedName, err)
		}
	}
	for _, keptRel := range []string{
		"matrix-summary.json",
		filepath.Join("report", "studio.json"),
		"matrix-plan.json",
		"state.json",
		MatrixLogFile,
		OutputLockFile,
	} {
		if _, err := os.Stat(filepath.Join(outDir, keptRel)); err != nil {
			t.Fatalf("expected %s preserved: %v", keptRel, err)
		}
	}

	// Ensure matrix-summary.json still strictly validates against matrix_summary.schema.json.
	rawSum, err := os.ReadFile(filepath.Join(outDir, "matrix-summary.json"))
	if err != nil {
		t.Fatalf("read matrix-summary.json: %v", err)
	}
	var sumDoc map[string]any
	if err := json.Unmarshal(rawSum, &sumDoc); err != nil {
		t.Fatalf("unmarshal matrix-summary.json: %v", err)
	}
	if err := ValidateSummaryDocument(sumDoc); err != nil {
		t.Fatalf("matrix-summary.json schema validation failed: %v", err)
	}
}

func TestMatrixRunPruneRawSkipsOnPartialAndBlocked(t *testing.T) {
	t.Run("partial run skips prune and keeps raw artifacts for resume", func(t *testing.T) {
		tmp := t.TempDir()
		planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(nil))
		outDir := filepath.Join(tmp, "out-partial")
		seedRawMatrixPayload(t, filepath.Join(outDir, NodeStateDir, "services", "svc-fail", "engine.log"), 64)

		calls := 0
		exec := TrialFunc(func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
			calls++
			runDir := filepath.Join(jobDir, "results", "run-1")
			seedRawMatrixPayload(t, filepath.Join(runDir, "events.jsonl.gz"), 128)
			if calls == 3 {
				return TrialOutcome{State: "failed", Reason: "engine_exited"}, nil
			}
			return TrialOutcome{
				State:   "done",
				RunPath: runDir,
				Metrics: map[string]any{"passed": 8, "total": 10, "decode_tokens_per_second": 30.0},
			}, nil
		})

		var stderr bytes.Buffer
		code, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
			PlanPath: planPath,
			OutDir:   outDir,
			Version:  DefaultVersion,
			Stderr:   &stderr,
			PruneRaw: true,
			Deps: &MatrixDeps{
				Executor:       exec,
				ExportReport:   fakeExporter(t),
				Probes:         okProbes(32),
				SettleDuration: zeroDurationPtr(),
				Version:        DefaultVersion,
				Stderr:         &stderr,
			},
		})
		if err != nil {
			t.Fatalf("ExecuteMatrixRun: %v", err)
		}
		if code != ExitPartial || env.Status != "partial" {
			t.Fatalf("expected partial exit 3, got code=%d env=%+v", code, env)
		}
		if env.Details["pruned_raw"] != false || env.Details["prune_skipped_reason"] != "matrix_incomplete" {
			t.Fatalf("expected prune skipped with matrix_incomplete, got %+v", env.Details)
		}
		for _, kept := range []string{"smoke", "trials", NodeStateDir} {
			if _, err := os.Stat(filepath.Join(outDir, kept)); err != nil {
				t.Fatalf("expected %s preserved on partial run: %v", kept, err)
			}
		}
	})

	t.Run("blocked run skips prune and keeps raw artifacts", func(t *testing.T) {
		tmp := t.TempDir()
		planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(nil))
		outDir := filepath.Join(tmp, "out-blocked")
		seedRawMatrixPayload(t, filepath.Join(outDir, NodeStateDir, "services", "svc-1", "engine.log"), 64)

		var stderr bytes.Buffer
		code, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
			PlanPath: planPath,
			OutDir:   outDir,
			Version:  DefaultVersion,
			Stderr:   &stderr,
			PruneRaw: true,
			Deps: &MatrixDeps{
				Executor:       TrialFunc(func(context.Context, string, map[string]any) (TrialOutcome, error) { return TrialOutcome{}, nil }),
				ExportReport:   fakeExporter(t),
				Probes:         okProbes(1), // Below min_available_ram_gib=4 -> blocked.
				SettleDuration: zeroDurationPtr(),
				Version:        DefaultVersion,
				Stderr:         &stderr,
			},
		})
		if err != nil {
			t.Fatalf("ExecuteMatrixRun: %v", err)
		}
		if code != ExitBlocked || env.Status != "blocked" {
			t.Fatalf("expected blocked exit 2, got code=%d env=%+v", code, env)
		}
		if env.Details["pruned_raw"] != false || env.Details["prune_skipped_reason"] != "matrix_incomplete" {
			t.Fatalf("expected prune skipped with matrix_incomplete, got %+v", env.Details)
		}
		if _, err := os.Stat(filepath.Join(outDir, NodeStateDir)); err != nil {
			t.Fatalf("expected .node-state preserved on blocked run: %v", err)
		}
	})
}

func TestPruneMatrixRawRefusesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test requires unix permissions")
	}
	outDir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim")
	seedRawMatrixPayload(t, filepath.Join(victim, "keep.txt"), 32)
	seedRawMatrixPayload(t, filepath.Join(outDir, "matrix-summary.json"), 16)
	seedRawMatrixPayload(t, filepath.Join(outDir, "report", "studio.json"), 16)
	seedRawMatrixPayload(t, filepath.Join(outDir, "trials", "t1", "attempt-1", "results", "a.json"), 64)
	if err := os.Symlink(victim, filepath.Join(outDir, "smoke")); err != nil {
		t.Fatal(err)
	}

	pr := pruneMatrixRawArtifacts(outDir, map[string]any{"status": "complete"})
	if pr.PrunedRaw || pr.SkippedReason != "symlink_refused" {
		t.Fatalf("expected symlink_refused, got %+v", pr)
	}
	if _, err := os.Stat(filepath.Join(victim, "keep.txt")); err != nil {
		t.Fatalf("symlink victim must never be deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "trials", "t1")); err != nil {
		t.Fatalf("trials must remain untouched when smoke symlink fails pre-check: %v", err)
	}
}

func TestMatrixWorkerAndMCPPruneRawPassthrough(t *testing.T) {
	tmp := t.TempDir()
	plan := mcpSamplePlan(nil)
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), plan)

	// 1. Worker rejects --prune-raw=false.
	var stdout, stderr bytes.Buffer
	code := RunMatrixWorker(context.Background(), []string{
		"--plan", planPath, "--out", filepath.Join(tmp, "w-out"), "--prune-raw=false",
	}, DefaultVersion, &stdout, &stderr)
	if code != ExitBlocked {
		t.Fatalf("expected exit 2 for --prune-raw=false, got %d (%s)", code, stdout.String())
	}

	// 2. MCP matrix_start passes --prune-raw when prune_raw=true and rejects non-bool.
	srv := NewMCPServer(DefaultVersion)
	srv.Tools.PollInterval = 10 * time.Millisecond
	outDir := filepath.Join(tmp, "mcp-out")
	var spawnedArgv []string
	var heldLock *OutputLock
	srv.Tools.Spawn = func(argv []string, logFile *os.File, token string) (SpawnedProcess, error) {
		spawnedArgv = append([]string(nil), argv...)
		var err error
		heldLock, err = AcquireOutputLock(outDir, 0)
		if err != nil {
			return nil, err
		}
		_, _ = logFile.WriteString(StartedMarker + " token=" + token + " pid=4343\n")
		_ = logFile.Sync()
		return &fakeSpawnedChild{pid: 4343}, nil
	}
	defer func() {
		if heldLock != nil {
			_ = heldLock.Release()
		}
	}()

	bad := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": outDir, "prune_raw": "yes"})
	if bad["isError"] != true {
		t.Fatalf("expected error for non-bool prune_raw, got %+v", bad)
	}

	started := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": outDir, "prune_raw": true})
	if started["isError"] == true {
		t.Fatalf("expected matrix_start with prune_raw=true to succeed, got %+v", started)
	}
	if !slices.Contains(spawnedArgv, "--prune-raw") {
		t.Fatalf("expected --prune-raw in spawned argv, got %v", spawnedArgv)
	}
}

func TestMatrixRerunAfterPruneOrManualCleanPreservesReportAndSummary(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pruneAuto bool
	}{
		{name: "after_auto_prune_raw", pruneAuto: true},
		{name: "after_manual_clean", pruneAuto: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(nil))
			outDir := filepath.Join(tmp, "out")
			seedExec := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
				runPath := filepath.Join(jobDir, "results", "run-1")
				seedRawMatrixPayload(t, filepath.Join(runPath, "events.jsonl.gz"), 64)
				return TrialOutcome{
					State:   "done",
					RunPath: runPath,
					Metrics: map[string]any{"passed": 1, "total": 1, "decode_tokens_per_second": 42.0},
				}, nil
			})
			code, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
				PlanPath: planPath,
				OutDir:   outDir,
				PruneRaw: tc.pruneAuto,
				Deps: &MatrixDeps{
					Executor:       seedExec,
					ExportReport:   fakeExporter(t),
					Probes:         okProbes(32),
					SettleDuration: zeroDurationPtr(),
				},
			})
			if err != nil || code != ExitComplete || env.Status != "complete" {
				t.Fatalf("initial ExecuteMatrixRun failed: code=%d env=%+v err=%v", code, env, err)
			}
			if !tc.pruneAuto {
				for _, rel := range []string{"smoke", "trials", NodeStateDir} {
					_ = os.RemoveAll(filepath.Join(outDir, rel))
				}
			}
			reportPath := filepath.Join(outDir, "report", "studio.json")
			summaryPath := filepath.Join(outDir, "matrix-summary.json")
			reportBefore, err := os.ReadFile(reportPath)
			if err != nil || len(reportBefore) == 0 {
				t.Fatalf("read initial studio.json: err=%v len=%d", err, len(reportBefore))
			}
			summaryBefore, err := os.ReadFile(summaryPath)
			if err != nil || len(summaryBefore) == 0 {
				t.Fatalf("read initial matrix-summary.json: err=%v len=%d", err, len(summaryBefore))
			}

			// Re-entering with the same plan must reuse the completed summary/report without
			// calling the exporter (raw evidence was pruned) or wiping report/studio.json.
			exportCalled := false
			reCode, reEnv, reErr := ExecuteMatrixRun(context.Background(), ExecuteOptions{
				PlanPath: planPath,
				OutDir:   outDir,
				PruneRaw: true,
				Deps: &MatrixDeps{
					Executor: seedExec,
					ExportReport: func(context.Context, []string, string) (string, error) {
						exportCalled = true
						return "", os.ErrNotExist
					},
					Probes:         okProbes(32),
					SettleDuration: zeroDurationPtr(),
				},
			})
			if reErr != nil || reCode != ExitComplete || reEnv.Status != "complete" {
				t.Fatalf("re-entry failed: code=%d env=%+v err=%v", reCode, reEnv, reErr)
			}
			if exportCalled {
				t.Fatal("re-entry on completed pruned matrix must not re-run exporter")
			}
			reportAfter, err := os.ReadFile(reportPath)
			if err != nil || !bytes.Equal(reportBefore, reportAfter) {
				t.Fatalf("report/studio.json was modified or deleted on re-entry: err=%v", err)
			}
			summaryAfter, err := os.ReadFile(summaryPath)
			if err != nil || !bytes.Equal(summaryBefore, summaryAfter) {
				t.Fatalf("matrix-summary.json was modified on re-entry: err=%v", err)
			}
		})
	}
}
