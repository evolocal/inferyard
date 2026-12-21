package matrix

import (
	"bytes"
	"context"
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
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMatrixRunPruneRawAndIdempotentRerun(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(nil))
	outDir := filepath.Join(tmp, "out")
	seedRawMatrixPayload(t, filepath.Join(outDir, MatrixLogFile), 32)
	seedRawMatrixPayload(t, filepath.Join(outDir, NodeStateDir, "services", "svc-1", "engine.log"), 128)

	execFn := func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		runDir := filepath.Join(jobDir, "results", "run-1")
		seedRawMatrixPayload(t, filepath.Join(runDir, "events.jsonl.gz"), 256)
		return TrialOutcome{State: "done", RunPath: runDir, Metrics: map[string]any{"passed": 10, "total": 10, "decode_tokens_per_second": 45.0}}, nil
	}
	var stderr bytes.Buffer
	code, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath: planPath, OutDir: outDir, Version: DefaultVersion, Stderr: &stderr, PruneRaw: true,
		Deps: &MatrixDeps{RunTrial: execFn, ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr(), Stderr: &stderr},
	})
	if err != nil || code != ExitComplete || env.Details["pruned_raw"] != true {
		t.Fatalf("prune run failed: code=%d err=%v env=%+v", code, err, env)
	}
	if reclaimed, _ := env.Details["reclaimed_bytes"].(int64); reclaimed < 128+256*3 {
		t.Fatalf("reclaimed_bytes = %v", env.Details["reclaimed_bytes"])
	}
	for _, gone := range []string{"smoke", "trials", NodeStateDir} {
		if _, err := os.Stat(filepath.Join(outDir, gone)); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", gone, err)
		}
	}
	for _, kept := range []string{"matrix-summary.json", filepath.Join("report", "studio.json"), "matrix-plan.json", MatrixLogFile, OutputLockFile} {
		if _, err := os.Stat(filepath.Join(outDir, kept)); err != nil {
			t.Fatalf("expected %s preserved: %v", kept, err)
		}
	}

	// Idempotent re-entry on pruned complete run reuses summary/report without recreating matrix.db or calling exporter.
	exportCalled := false
	reCode, reEnv, reErr := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath: planPath, OutDir: outDir, PruneRaw: true,
		Deps: &MatrixDeps{
			RunTrial:       execFn,
			ExportReport:   func(context.Context, []string, string) (string, error) { exportCalled = true; return "", os.ErrNotExist },
			Probes:         okProbes(32),
			SettleDuration: zeroDurationPtr(),
		},
	})
	if reErr != nil || reCode != ExitComplete || reEnv.Status != "complete" || exportCalled {
		t.Fatalf("idempotent re-entry failed: code=%d env=%+v err=%v exportCalled=%v", reCode, reEnv, reErr, exportCalled)
	}
}

func TestPruneRawSkipsPartialBlockedAndSymlinkAndWorkerPassthrough(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(nil))

	// Blocked run skips prune.
	code, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath: planPath, OutDir: filepath.Join(tmp, "out-blocked"), PruneRaw: true,
		Deps: &MatrixDeps{
			RunTrial: func(context.Context, string, map[string]any) (TrialOutcome, error) { return TrialOutcome{}, nil },
			Probes:   okProbes(1), SettleDuration: zeroDurationPtr(),
		},
	})
	if err != nil || code != ExitBlocked || env.Details["pruned_raw"] != false || env.Details["prune_skipped_reason"] != "matrix_incomplete" {
		t.Fatalf("blocked prune unexpected: code=%d err=%v details=%+v", code, err, env.Details)
	}

	// Symlink refused without touching victim.
	if runtime.GOOS != "windows" {
		outSym := t.TempDir()
		victim := filepath.Join(t.TempDir(), "victim")
		seedRawMatrixPayload(t, filepath.Join(victim, "keep.txt"), 32)
		seedRawMatrixPayload(t, filepath.Join(outSym, "matrix-summary.json"), 16)
		seedRawMatrixPayload(t, filepath.Join(outSym, "report", "studio.json"), 16)
		_ = os.Symlink(victim, filepath.Join(outSym, "smoke"))
		if pr := pruneMatrixRawArtifacts(outSym, map[string]any{"status": "complete"}); pr.PrunedRaw || pr.SkippedReason != "symlink_refused" {
			t.Fatalf("expected symlink_refused, got %+v", pr)
		}
		if _, err := os.Stat(filepath.Join(victim, "keep.txt")); err != nil {
			t.Fatal("symlink victim deleted")
		}
	}

	// Worker rejects --prune-raw=false and MCP passes --prune-raw.
	var stdout, stderr bytes.Buffer
	if code := RunMatrixWorker(context.Background(), []string{"--plan", planPath, "--out", filepath.Join(tmp, "w"), "--prune-raw=false"}, DefaultVersion, &stdout, &stderr); code != ExitBlocked {
		t.Fatalf("expected ExitBlocked for --prune-raw=false, got %d", code)
	}
	srv := NewMCPServer(DefaultVersion)
	srv.Tools.PollInterval = 10 * time.Millisecond
	outMCP := filepath.Join(tmp, "mcp-out")
	var spawnedArgv []string
	var heldLock *OutputLock
	srv.Tools.Spawn = func(argv []string, logFile *os.File, token string) (SpawnedProcess, error) {
		spawnedArgv = append([]string(nil), argv...)
		heldLock, _ = AcquireOutputLock(outMCP, 0)
		_, _ = logFile.WriteString(StartedMarker + " token=" + token + " pid=4343\n")
		return &fakeSpawnedChild{pid: 4343}, nil
	}
	defer func() {
		if heldLock != nil {
			_ = heldLock.Release()
		}
	}()
	if bad := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": outMCP, "prune_raw": "yes"}); bad["isError"] != true {
		t.Fatalf("expected non-bool prune_raw error, got %+v", bad)
	}
	if okRes := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": outMCP, "prune_raw": true}); okRes["isError"] == true || !slices.Contains(spawnedArgv, "--prune-raw") {
		t.Fatalf("expected --prune-raw passed: res=%+v argv=%v", okRes, spawnedArgv)
	}
}
