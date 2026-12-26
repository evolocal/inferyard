package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
)

func sampleMatrixPlan(overrides map[string]any) map[string]any {
	plan := map[string]any{
		"schema_version": 3, "run_id": "mx-test", "node": "test-node",
		"suite": "zh-core", "reasoning_mode": "off",
		"smoke":     map[string]any{"suite": "zh-smoke", "min_pass_rate": 0.5},
		"preflight": map[string]any{"min_available_ram_gib": 4, "forbid_processes": []any{"llama-server"}},
		"groups": []any{map[string]any{
			"id": "g1", "engines": []any{map[string]any{"name": "Prism", "path": "/e/llama-server", "family": "llama-cpp"}},
			"models": []any{map[string]any{"name": "M", "path": "/m/m.gguf"}}, "context_sizes": []any{4096, 8192},
			"variants": []any{map[string]any{"label": "q8", "args": []any{"-ctk", "q8_0"}}}, "min_speed_tps": 20,
		}},
	}
	for k, v := range overrides {
		if v == nil {
			delete(plan, k)
		} else {
			plan[k] = v
		}
	}
	return plan
}

func writeJSONTestFile(t *testing.T, path string, value any) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func okProbes(ramGiB float64, names ...string) *Probes {
	procSet := make(map[string]struct{}, len(names))
	for _, n := range names {
		procSet[normalizeProcessName(n)] = struct{}{}
	}
	return &Probes{
		HostDirty:    func(context.Context) bool { return false },
		AvailableRAM: func(context.Context) int64 { return int64(ramGiB * float64(GiB)) },
		FreeVRAM:     func(context.Context) *int64 { return nil },
		ProcessNames: func(context.Context) map[string]struct{} { return procSet },
		Sleep:        func(context.Context, time.Duration) error { return nil },
	}
}

func zeroDurationPtr() *time.Duration { d := time.Duration(0); return &d }

func fakeExporter(t *testing.T) ReportExporter {
	t.Helper()
	return func(_ context.Context, runs []string, outDir string) (string, error) {
		return writeJSONTestFile(t, filepath.Join(outDir, "studio.json"), runs), nil
	}
}

func TestMatrixPlanExpandValidationAndUnsupportedArgs(t *testing.T) {
	tmp := t.TempDir()
	plan, err := LoadPlan(writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(nil)))
	if err != nil {
		t.Fatalf("LoadPlan: %v", err)
	}
	trials, err := Expand(plan)
	if err != nil || len(trials) != 2 || trials[0].TrialID != "g1--e0m0--c4096--q8" || trials[1].TrialID != "g1--e0m0--c8192--q8" {
		t.Fatalf("Expand: err=%v trials=%+v", err, trials)
	}

	dup := sampleMatrixPlan(nil)
	groups := dup["groups"].([]any)
	dup["groups"] = append(groups, groups[0])
	if _, err := LoadPlan(writeJSONTestFile(t, filepath.Join(tmp, "dup.json"), dup)); err == nil {
		t.Fatal("expected duplicate group id error")
	}
	dupCtx := sampleMatrixPlan(nil)
	dupCtx["groups"].([]any)[0].(map[string]any)["context_sizes"] = []any{4096, 4096}
	if p, err := LoadPlan(writeJSONTestFile(t, filepath.Join(tmp, "dup-ctx.json"), dupCtx)); err != nil {
		t.Fatal(err)
	} else if _, err := Expand(p); err == nil {
		t.Fatal("expected duplicate context size error")
	}

	credPlan := sampleMatrixPlan(nil)
	credPlan["groups"].([]any)[0].(map[string]any)["variants"] = []any{map[string]any{"label": "bad", "args": []any{"--api-key", "sk-secret"}}}
	outDir := filepath.Join(tmp, "cred-out")
	_, _, err = RunMatrix(context.Background(), writeJSONTestFile(t, filepath.Join(tmp, "cred.json"), credPlan), outDir, MatrixDeps{
		RunTrial: func(context.Context, string, map[string]any) (TrialOutcome, error) { return TrialOutcome{}, nil },
		Probes:   okProbes(32), SettleDuration: zeroDurationPtr(),
	})
	var ce *evidence.ContractError
	if !errors.As(err, &ce) || strings.Contains(err.Error(), "sk-secret") {
		t.Fatalf("expected redacted ContractError, got %v", err)
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Fatal("output dir should not exist on rejected plan")
	}

	omlxInst := writeJSONTestFile(t, filepath.Join(tmp, "installation.json"), map[string]any{"family": "omlx"})
	if got := UnsupportedTrialReason(map[string]any{"engine_path": omlxInst, "extra_args": []string{"--memory-guard-gb", "32"}}); got != "omlx_extra_args_unsupported" {
		t.Fatalf("omlx extra_args = %q", got)
	}
	if got := UnsupportedTrialReason(map[string]any{"engine_family": "mlx-lm", "extra_args": []string{"--temp", "0.7"}}); got != "mlx_lm_extra_args_unsupported" {
		t.Fatalf("mlx-lm disallowed flag = %q", got)
	}
	if got := UnsupportedTrialReason(map[string]any{"engine_family": "mlx-lm", "extra_args": []string{"--kv-bits", "4"}}); got != "" {
		t.Fatalf("mlx-lm --kv-bits 4 should be allowed, got %q", got)
	}
}

func TestMatrixRunSmokeResumeSQLiteAndPublish(t *testing.T) {
	tmp := t.TempDir()
	ramGiB := 16.0
	probes := okProbes(16)
	probes.AvailableRAM = func(context.Context) int64 { return int64(ramGiB * float64(GiB)) }

	var calls []string
	execFn := func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
		_ = os.MkdirAll(jobDir, 0o755)
		s := params["bundles"].([]string)[0]
		calls = append(calls, s)
		if s == "zh-core" && len(calls) == 2 {
			ramGiB = 1.0 // block before trial 2
		}
		return TrialOutcome{
			State: "done", RunPath: filepath.Join(jobDir, "run"),
			Metrics: map[string]any{"passed": 30, "total": 40, "decode_tokens_per_second": 25.0, "output_tokens_per_second": 12.0},
		}, nil
	}
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(map[string]any{"run_id": "mx-sqlite-resume", "expected_version": "0.0.56"}))
	outDir := filepath.Join(tmp, "out")
	reportsRoot := filepath.Join(tmp, "reports")
	deps := MatrixDeps{RunTrial: execFn, ExportReport: fakeExporter(t), Probes: probes, SettleDuration: zeroDurationPtr(), Version: "0.0.56"}

	code1, sum1, err := RunMatrix(context.Background(), planPath, outDir, deps)
	if err != nil || code1 != ExitBlocked || sum1["blocked_reason"] != "available_ram_below_threshold" {
		t.Fatalf("pass 1: code=%d err=%v sum=%v", code1, err, sum1)
	}
	// Single source of truth: SQLite matrix.db exists, state.json is never written.
	if _, err := os.Stat(matrixDBPath(outDir)); err != nil {
		t.Fatalf("expected matrix.db: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "state.json")); !os.IsNotExist(err) {
		t.Fatalf("state.json must not be written: err=%v", err)
	}

	ramGiB = 16.0
	code2, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath: planPath, OutDir: outDir, Version: "0.0.56", PublishReportsRoot: reportsRoot, Deps: &deps,
	})
	if err != nil || code2 != ExitComplete || len(calls) != 3 {
		t.Fatalf("resume pass 2: code=%d err=%v calls=%v", code2, err, calls)
	}
	wantPub := filepath.Join(reportsRoot, "mx-sqlite-resume", "studio.json")
	if env.Details["published_studio_report"] != wantPub {
		t.Fatalf("published_studio_report = %v, want %q", env.Details["published_studio_report"], wantPub)
	}
	if _, err := os.Stat(wantPub); err != nil {
		t.Fatalf("missing published studio.json: %v", err)
	}
}

func TestMatrixBlocksLocksCancelRecoveryAndFloatResume(t *testing.T) {
	tmp := t.TempDir()
	okExec := func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
		_ = os.MkdirAll(jobDir, 0o755)
		return TrialOutcome{State: "done", RunPath: filepath.Join(jobDir, "run"), Metrics: map[string]any{"passed": 30, "total": 40}}, nil
	}
	deps := MatrixDeps{RunTrial: okExec, ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr()}

	// Plan mismatch, version mismatch, non-empty output.
	out := filepath.Join(tmp, "o1")
	p1 := writeJSONTestFile(t, filepath.Join(tmp, "p1.json"), sampleMatrixPlan(nil))
	if _, _, err := RunMatrix(context.Background(), p1, out, deps); err != nil {
		t.Fatal(err)
	}
	p2 := writeJSONTestFile(t, filepath.Join(tmp, "p2.json"), sampleMatrixPlan(map[string]any{"node": "other"}))
	if _, _, err := RunMatrix(context.Background(), p2, out, deps); func() string { r, _ := IsBlocked(err); return r }() != "matrix_plan_mismatch" {
		t.Fatalf("expected matrix_plan_mismatch, got %v", err)
	}
	pv := writeJSONTestFile(t, filepath.Join(tmp, "pv.json"), sampleMatrixPlan(map[string]any{"expected_version": "0.0.0"}))
	if _, _, err := RunMatrix(context.Background(), pv, filepath.Join(tmp, "ov"), deps); func() string { r, _ := IsBlocked(err); return r }() != "version_mismatch" {
		t.Fatalf("expected version_mismatch, got %v", err)
	}
	stray := filepath.Join(tmp, "stray")
	_ = os.MkdirAll(stray, 0o755)
	_ = os.WriteFile(filepath.Join(stray, "x"), []byte("x"), 0o644)
	if _, _, err := RunMatrix(context.Background(), p1, stray, deps); func() string { r, _ := IsBlocked(err); return r }() != "output_not_empty" {
		t.Fatalf("expected output_not_empty, got %v", err)
	}

	// Output lock acquire, probe, contention, release.
	missingDir := filepath.Join(tmp, "absent")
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
		t.Fatal("expected OutputRunning=true")
	}
	if _, err := AcquireOutputLock(lockDir, 0); err == nil {
		t.Fatal("expected contention block")
	}
	_ = lk.Release()
	if OutputRunning(lockDir) {
		t.Fatal("expected OutputRunning=false after release")
	}

	// Cancel resets in-flight trial to pending in SQLite matrix.db, and float-formatted plan resumes cleanly.
	rawPlan := `{"schema_version":3,"run_id":"resume-float","node":"n1","suite":"zh-core","reasoning_mode":"on","smoke":{"suite":"zh-smoke","min_pass_rate":0.90},"preflight":{"min_available_ram_gib":16.0},"groups":[{"id":"g1","engines":[{"name":"e1","path":"/e1","family":"llama-cpp"}],"models":[{"name":"m1","path":"/m1.gguf"}],"context_sizes":[4096],"variants":[{"label":"q8","args":[]}]}]}`
	floatPlan := filepath.Join(tmp, "plan-float.json")
	_ = os.WriteFile(floatPlan, []byte(rawPlan), 0o644)
	outCancel := filepath.Join(tmp, "out-cancel")
	ctx, cancel := context.WithCancel(context.Background())
	code, _, err := RunMatrix(ctx, floatPlan, outCancel, MatrixDeps{
		RunTrial: func(_ context.Context, _ string, params map[string]any) (TrialOutcome, error) {
			if params["bundles"].([]string)[0] == "zh-smoke" {
				return TrialOutcome{State: "done", Metrics: map[string]any{"passed": 24, "total": 24}}, nil
			}
			cancel()
			return TrialOutcome{State: "cancelled"}, context.Canceled
		},
		ExportReport: fakeExporter(t), Probes: okProbes(32), SettleDuration: zeroDurationPtr(),
	})
	if code != ExitInterrupted || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected ExitInterrupted, got code=%d err=%v", code, err)
	}
	if code, _, err := RunMatrix(context.Background(), floatPlan, outCancel, deps); err != nil || code != ExitComplete {
		t.Fatalf("float resume failed: code=%d err=%v", code, err)
	}

	// Dirty host-state recovery token validation.
	stateFile, lockFile := filepath.Join(tmp, "host-state.json"), filepath.Join(tmp, "host.lock")
	hl, err := hostlock.Acquire(lockFile, stateFile)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := hl.MarkDirty("run-1", "http://127.0.0.1:48857", 999999, 12345, "req-1", "run")
	if err != nil {
		t.Fatal(err)
	}
	_ = hl.Release()
	if gotTok, gotNote := RecoveryFields(stateFile, nil, func(int) (int64, error) { return 0, os.ErrNotExist }); gotTok != tok || gotNote != dirtyRecoveryNote {
		t.Fatalf("RecoveryFields gone: got (%q, %q)", gotTok, gotNote)
	}
	if aliveTok, _ := RecoveryFields(stateFile, nil, func(int) (int64, error) { return 12345, nil }); aliveTok != "" {
		t.Fatalf("RecoveryFields alive should be empty, got %q", aliveTok)
	}
}

func TestPublishStudioReportConcurrentNoCollision(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.json")
	payload := []byte(strings.Repeat(`{"key":"value"}`, 2048))
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	reportsRoot := filepath.Join(dir, "reports")

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	start := make(chan struct{})
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 10 {
				if _, err := publishStudioReport(src, "same-run", reportsRoot); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent publishStudioReport failed: %v", err)
	}
	dstDir := filepath.Join(reportsRoot, "same-run")
	got, err := os.ReadFile(filepath.Join(dstDir, "studio.json"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("published studio.json mismatch: err=%v len=%d", err, len(got))
	}
	entries, err := os.ReadDir(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "studio.json" {
		t.Fatalf("unexpected leftover files in %s: %v", dstDir, entries)
	}
}
