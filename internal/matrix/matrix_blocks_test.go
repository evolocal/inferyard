package matrix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/hostlock"
)

func TestMatrixSmokeFailurePreflightBlockAndResume(t *testing.T) {
	tmp := t.TempDir()
	smokeCalls := 0
	failSmoke := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		_ = os.MkdirAll(jobDir, 0o755)
		smokeCalls++
		return TrialOutcome{State: "done", Metrics: map[string]any{"passed": 0, "total": 40}}, nil
	})
	code, sum, err := RunMatrix(context.Background(), writeJSONTestFile(t, filepath.Join(tmp, "p-smoke.json"), sampleMatrixPlan(nil)), filepath.Join(tmp, "out-smoke"), MatrixDeps{
		Executor: failSmoke, ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr(),
	})
	if err != nil || code != ExitPartial || sum["status"] != "partial" || smokeCalls != 1 || sum["studio_report"] != nil {
		t.Fatalf("unexpected smoke failure result: code=%d err=%v calls=%d sum=%v", code, err, smokeCalls, sum)
	}

	ramGiB := 16.0
	probes := okProbes(16)
	probes.AvailableRAM = func(context.Context) int64 { return int64(ramGiB * float64(GiB)) }
	var suites []string
	dropExec := TrialFunc(func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
		_ = os.MkdirAll(jobDir, 0o755)
		s := params["bundles"].([]string)[0]
		suites = append(suites, s)
		if s == "zh-core" {
			ramGiB = 1.0
		}
		return TrialOutcome{State: "done", RunPath: filepath.Join(jobDir, "run"), Metrics: map[string]any{"passed": 30, "total": 40, "decode_tokens_per_second": 25.0}}, nil
	})
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "p-resume.json"), sampleMatrixPlan(nil))
	outDir := filepath.Join(tmp, "out-resume")
	deps := MatrixDeps{Executor: dropExec, ExportReport: fakeExporter(t), Probes: probes, SettleDuration: zeroDurationPtr()}
	code, sum, err = RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code != ExitBlocked || sum["blocked_reason"] != "available_ram_below_threshold" {
		t.Fatalf("expected RAM block: code=%d err=%v sum=%v", code, err, sum)
	}
	ramGiB = 16.0
	code, sum, err = RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code != ExitComplete || len(suites) != 3 {
		t.Fatalf("expected clean resume: code=%d err=%v suites=%v", code, err, suites)
	}

	if r := CheckOnce(context.Background(), PreflightPolicy{ForbidProcesses: []string{"llama-server"}}, *okProbes(32, "llama-server.exe")); r != "residual_process" {
		t.Fatalf("expected residual_process, got %q", r)
	}
	dirtyProbes := okProbes(32)
	dirtyProbes.HostDirty = func(context.Context) bool { return true }
	if r := CheckOnce(context.Background(), PreflightPolicy{}, *dirtyProbes); r != "host_lock_dirty" {
		t.Fatalf("expected host_lock_dirty, got %q", r)
	}
	vramMin := 8.0
	if r := CheckOnce(context.Background(), PreflightPolicy{MinFreeVRAMGiB: &vramMin}, *okProbes(32)); r != "vram_unobservable" {
		t.Fatalf("expected vram_unobservable, got %q", r)
	}
	lowVRAM := int64(4) * GiB
	vramProbes := okProbes(32)
	vramProbes.FreeVRAM = func(context.Context) *int64 { return &lowVRAM }
	if r := CheckOnce(context.Background(), PreflightPolicy{MinFreeVRAMGiB: &vramMin}, *vramProbes); r != "free_vram_below_threshold" {
		t.Fatalf("expected free_vram_below_threshold, got %q", r)
	}
}

func TestMatrixBlocksLocksContentionCancelAndHelpers(t *testing.T) {
	tmp := t.TempDir()
	okExec := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		_ = os.MkdirAll(jobDir, 0o755)
		return TrialOutcome{State: "done", RunPath: filepath.Join(jobDir, "run"), Metrics: map[string]any{"passed": 30, "total": 40}}, nil
	})
	deps := MatrixDeps{Executor: okExec, ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr()}

	out := filepath.Join(tmp, "o1")
	p1 := writeJSONTestFile(t, filepath.Join(tmp, "p1.json"), sampleMatrixPlan(nil))
	if _, _, err := RunMatrix(context.Background(), p1, out, deps); err != nil {
		t.Fatalf("initial run failed: %v", err)
	}
	p2 := writeJSONTestFile(t, filepath.Join(tmp, "p2.json"), sampleMatrixPlan(map[string]any{"node": "other"}))
	if _, _, err := RunMatrix(context.Background(), p2, out, deps); err == nil || func() string { r, _ := IsBlocked(err); return r }() != "matrix_plan_mismatch" {
		t.Fatalf("expected matrix_plan_mismatch, got %v", err)
	}
	pv := writeJSONTestFile(t, filepath.Join(tmp, "pv.json"), sampleMatrixPlan(map[string]any{"expected_version": "0.0.0"}))
	if _, _, err := RunMatrix(context.Background(), pv, filepath.Join(tmp, "ov"), deps); err == nil || func() string { r, _ := IsBlocked(err); return r }() != "version_mismatch" {
		t.Fatalf("expected version_mismatch, got %v", err)
	}
	stray := filepath.Join(tmp, "stray")
	_ = os.MkdirAll(stray, 0o755)
	_ = os.WriteFile(filepath.Join(stray, "x"), []byte("x"), 0o644)
	if _, _, err := RunMatrix(context.Background(), p1, stray, deps); err == nil || func() string { r, _ := IsBlocked(err); return r }() != "output_not_empty" {
		t.Fatalf("expected output_not_empty, got %v", err)
	}

	busy := true
	contended := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		_ = os.MkdirAll(jobDir, 0o755)
		if busy {
			return TrialOutcome{State: "failed", Reason: "host_lock_unavailable"}, nil
		}
		return TrialOutcome{State: "done", RunPath: filepath.Join(jobDir, "run"), Metrics: map[string]any{"passed": 30, "total": 40}}, nil
	})
	outC := filepath.Join(tmp, "out-contend")
	depsC := MatrixDeps{Executor: contended, ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr()}
	code, sum, err := RunMatrix(context.Background(), p1, outC, depsC)
	if err != nil || code != ExitBlocked || sum["blocked_reason"] != "host_lock_unavailable" || len(sum["smoke"].([]map[string]any)) != 0 {
		t.Fatalf("unexpected contention block: code=%d err=%v sum=%v", code, err, sum)
	}
	busy = false
	if code, _, err := RunMatrix(context.Background(), p1, outC, depsC); err != nil || code != ExitComplete {
		t.Fatalf("expected contention resume complete: code=%d err=%v", code, err)
	}

	missingDir := filepath.Join(tmp, "does-not-exist")
	if OutputRunning(missingDir) {
		t.Fatal("missing dir must not report running")
	}
	if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
		t.Fatal("OutputRunning created missing dir")
	}
	lockDir := filepath.Join(tmp, "locked")
	lk, err := AcquireOutputLock(lockDir, 0)
	if err != nil {
		t.Fatalf("AcquireOutputLock: %v", err)
	}
	if !OutputRunning(lockDir) {
		t.Fatal("expected OutputRunning=true while lock held")
	}
	if _, err := AcquireOutputLock(lockDir, 0); err == nil {
		t.Fatal("expected second AcquireOutputLock to block")
	}
	_ = lk.Release()
	if OutputRunning(lockDir) {
		t.Fatal("expected OutputRunning=false after release")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancelExec := TrialFunc(func(_ context.Context, _ string, params map[string]any) (TrialOutcome, error) {
		if params["bundles"].([]string)[0] == "zh-smoke" {
			return TrialOutcome{State: "done", Metrics: map[string]any{"passed": 30, "total": 40}}, nil
		}
		cancel()
		return TrialOutcome{State: "cancelled"}, context.Canceled
	})
	outCancel := filepath.Join(tmp, "out-cancel")
	code, _, err = RunMatrix(ctx, p1, outCancel, MatrixDeps{Executor: cancelExec, ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr()})
	if code != ExitInterrupted || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected ExitInterrupted, got code=%d err=%v", code, err)
	}
	st, err := loadMatrixState(filepath.Join(outCancel, "state.json"))
	if err != nil || st.Trials["g1--e0m0--c4096--q8"]["status"] != "pending" {
		t.Fatalf("expected cancelled trial reset to pending, got err=%v st=%+v", err, st)
	}

	m := MetricsFromReport(map[string]any{
		"runs": []any{map[string]any{
			"dashboard": map[string]any{
				"quality":                map[string]any{"numerator": 0, "denominator": 0},
				"throughput":             map[string]any{"decode_tokens_per_second": nil},
				"sampled_peak_rss_bytes": nil,
			},
		}},
	})
	if m["passed"] != nil || m["total"] != nil || m["decode_tokens_per_second"] != nil {
		t.Fatalf("unexpected MetricsFromReport: %+v", m)
	}

	stateFile := filepath.Join(tmp, "host-state.json")
	lockFile := filepath.Join(tmp, "host.lock")
	hl, err := hostlock.Acquire(lockFile, stateFile)
	if err != nil {
		t.Fatalf("hostlock.Acquire: %v", err)
	}
	tok, err := hl.MarkDirty("run-1", "http://127.0.0.1:48857", 999999, 12345, "req-1", "run")
	if err != nil {
		t.Fatalf("MarkDirty: %v", err)
	}
	_ = hl.Release()
	gotTok, gotNote := RecoveryFields(stateFile, nil, func(int) (int64, error) { return 0, os.ErrNotExist })
	if gotTok != tok || gotNote != dirtyRecoveryNote {
		t.Fatalf("expected recovery fields (%q, %q), got (%q, %q)", tok, dirtyRecoveryNote, gotTok, gotNote)
	}
	aliveTok, _ := RecoveryFields(stateFile, nil, func(int) (int64, error) { return 12345, nil })
	if aliveTok != "" {
		t.Fatalf("expected empty recovery token when old PID still alive, got %q", aliveTok)
	}
}

func TestMatrixResumeAcceptsEquivalentJSONNumberFormatting(t *testing.T) {
	tmp := t.TempDir()
	rawPlan := `{
  "schema_version": 3,
  "run_id": "resume-float-format",
  "node": "n1",
  "suite": "zh-core",
  "reasoning_mode": "on",
  "smoke": {
    "suite": "zh-smoke",
    "min_pass_rate": 0.90
  },
  "preflight": {
    "min_available_ram_gib": 16.0
  },
  "groups": [
    {
      "id": "g1",
      "engines": [{"name": "e1", "path": "/e1", "family": "llama-cpp"}],
      "models": [{"name": "m1", "path": "/m1.gguf"}],
      "context_sizes": [4096],
      "variants": [{"label": "q8", "args": []}]
    }
  ]
}
`
	planPath := filepath.Join(tmp, "plan-float.json")
	if err := os.WriteFile(planPath, []byte(rawPlan), 0o644); err != nil {
		t.Fatalf("write plan: %v", err)
	}
	outDir := filepath.Join(tmp, "out-float")

	// First run blocks after freezing matrix-plan.json (encoding/json writes 16 and 0.9).
	ctx, cancel := context.WithCancel(context.Background())
	cancelAfterSmoke := TrialFunc(func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
		_ = os.MkdirAll(jobDir, 0o755)
		if params["bundles"].([]string)[0] == "zh-smoke" {
			return TrialOutcome{State: "done", Metrics: map[string]any{"passed": 24, "total": 24}}, nil
		}
		cancel()
		return TrialOutcome{State: "cancelled"}, context.Canceled
	})
	code, _, err := RunMatrix(ctx, planPath, outDir, MatrixDeps{
		Executor: cancelAfterSmoke, ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr(),
	})
	if code != ExitInterrupted || !errors.Is(err, context.Canceled) {
		t.Fatalf("initial run expected ExitInterrupted, got code=%d err=%v", code, err)
	}

	// Resuming with the exact same source plan (16.0 / 0.90) must not fail with matrix_plan_mismatch.
	okExec := TrialFunc(func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		_ = os.MkdirAll(jobDir, 0o755)
		return TrialOutcome{State: "done", RunPath: filepath.Join(jobDir, "run"), Metrics: map[string]any{"passed": 120, "total": 120}}, nil
	})
	deps := MatrixDeps{Executor: okExec, ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr()}
	code, _, err = RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code != ExitComplete {
		t.Fatalf("resume with equivalent float formatting failed: code=%d err=%v", code, err)
	}

	// A genuine numeric change (16.5 vs 16.0) must still be rejected as matrix_plan_mismatch.
	changedPlan := filepath.Join(tmp, "plan-changed.json")
	if err := os.WriteFile(changedPlan, []byte(strings.Replace(rawPlan, "16.0", "16.5", 1)), 0o644); err != nil {
		t.Fatalf("write changed plan: %v", err)
	}
	if _, _, err := RunMatrix(context.Background(), changedPlan, outDir, deps); err == nil || func() string { r, _ := IsBlocked(err); return r }() != "matrix_plan_mismatch" {
		t.Fatalf("expected matrix_plan_mismatch for numeric value change, got %v", err)
	}
}
