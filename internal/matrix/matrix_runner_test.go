package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/evidence"
)

func sampleMatrixPlan(overrides map[string]any) map[string]any {
	plan := map[string]any{
		"schema_version": 3,
		"run_id":         "mx-test",
		"node":           "test-node",
		"suite":          "zh-core",
		"reasoning_mode": "off",
		"smoke":          map[string]any{"suite": "zh-smoke", "min_pass_rate": 0.5},
		"preflight":      map[string]any{"min_available_ram_gib": 4, "forbid_processes": []any{"llama-server"}},
		"groups": []any{
			map[string]any{
				"id":            "g1",
				"engines":       []any{map[string]any{"name": "Prism", "path": "/e/llama-server", "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": "/m/m.gguf"}},
				"context_sizes": []any{4096, 8192},
				"variants":      []any{map[string]any{"label": "q8", "args": []any{"-ctk", "q8_0"}}},
				"min_speed_tps": 20,
			},
		},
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
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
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

func zeroDurationPtr() *time.Duration {
	d := time.Duration(0)
	return &d
}

func fakeExporter(t *testing.T) ReportExporter {
	t.Helper()
	return func(_ context.Context, runs []string, outDir string) (string, error) {
		return writeJSONTestFile(t, filepath.Join(outDir, "studio.json"), runs), nil
	}
}

func TestMatrixPlanExpandAndValidation(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(nil))
	plan, err := LoadPlan(planPath)
	if err != nil {
		t.Fatalf("LoadPlan: %v", err)
	}
	trials, err := Expand(plan)
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if len(trials) != 2 || trials[0].TrialID != "g1--e0m0--c4096--q8" || trials[1].TrialID != "g1--e0m0--c8192--q8" {
		t.Fatalf("unexpected expanded trials: %+v", trials)
	}
	if len(trials[0].ExtraArgs) != 2 || trials[0].ExtraArgs[0] != "-ctk" {
		t.Fatalf("unexpected extra_args: %+v", trials[0].ExtraArgs)
	}

	dup := sampleMatrixPlan(nil)
	groups := dup["groups"].([]any)
	dup["groups"] = append(groups, groups[0])
	if _, err := LoadPlan(writeJSONTestFile(t, filepath.Join(tmp, "dup.json"), dup)); err == nil {
		t.Fatal("expected duplicate group id error")
	}

	dupCtx := sampleMatrixPlan(nil)
	dupCtx["groups"].([]any)[0].(map[string]any)["context_sizes"] = []any{4096, 4096}
	pDupCtx, err := LoadPlan(writeJSONTestFile(t, filepath.Join(tmp, "dup-ctx.json"), dupCtx))
	if err != nil {
		t.Fatalf("LoadPlan dup-ctx: %v", err)
	}
	if _, err := Expand(pDupCtx); err == nil {
		t.Fatal("expected duplicate context size error")
	}

	badPath := filepath.Join(tmp, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"schema_version": 3,}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPlan(badPath); err == nil {
		t.Fatal("expected invalid JSON error")
	}

	credPlan := sampleMatrixPlan(nil)
	credPlan["groups"].([]any)[0].(map[string]any)["variants"] = []any{
		map[string]any{"label": "bad", "args": []any{"--api-key", "sk-secret"}},
	}
	outDir := filepath.Join(tmp, "cred-out")
	_, _, err = RunMatrix(context.Background(), writeJSONTestFile(t, filepath.Join(tmp, "cred.json"), credPlan), outDir, MatrixDeps{
		Executor:       TrialFunc(func(context.Context, string, map[string]any) (TrialOutcome, error) { return TrialOutcome{}, nil }),
		ExportReport:   fakeExporter(t),
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
	})
	var ce *evidence.ContractError
	if !errors.As(err, &ce) {
		t.Fatalf("expected ContractError, got %v", err)
	}
	if strings.Contains(err.Error(), "sk-secret") {
		t.Fatalf("secret leaked in error: %v", err)
	}
	if _, statErr := os.Stat(outDir); !os.IsNotExist(statErr) {
		t.Fatalf("output dir should not exist on rejected plan")
	}
}

func TestMatrixCompleteRunSmokeOnceAndSpeedFallback(t *testing.T) {
	tmp := t.TempDir()
	var calls []map[string]any
	decode := any(30.0)
	execFn := TrialFunc(func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
		if err := os.MkdirAll(jobDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		calls = append(calls, params)
		suite := params["bundles"].([]string)[0]
		passed, total := 100, 120
		if suite == "zh-smoke" {
			passed, total = 30, 40
		}
		return TrialOutcome{
			State:   "done",
			RunPath: filepath.Join(jobDir, "run"),
			Metrics: map[string]any{
				"passed":                   passed,
				"total":                    total,
				"decode_tokens_per_second": decode,
				"output_tokens_per_second": 12.0,
				"peak_rss_bytes":           nil,
			},
		}, nil
	})
	var stderr bytes.Buffer
	deps := MatrixDeps{
		Executor:       execFn,
		ExportReport:   fakeExporter(t),
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
		Stderr:         &stderr,
	}
	outDir := filepath.Join(tmp, "out")
	code, summary, err := RunMatrix(context.Background(), writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), sampleMatrixPlan(nil)), outDir, deps)
	if err != nil || code != ExitComplete || summary["status"] != "complete" {
		t.Fatalf("unexpected run result: code=%d err=%v summary=%v", code, err, summary)
	}
	if len(calls) != 3 || calls[0]["bundles"].([]string)[0] != "zh-smoke" || calls[1]["bundles"].([]string)[0] != "zh-core" {
		t.Fatalf("expected 1 smoke + 2 formal trials, got %d calls", len(calls))
	}
	first := summary["trials"].([]map[string]any)[0]
	if first["speed_metric"] != "decode_tokens_per_second" || first["below_speed_floor"] != false {
		t.Fatalf("unexpected speed fields: %+v", first)
	}
	if !strings.HasSuffix(asString(summary["studio_report"]), "studio.json") {
		t.Fatalf("unexpected studio_report: %v", summary["studio_report"])
	}

	calls = nil
	decode = nil
	defaultPlan := sampleMatrixPlan(map[string]any{"reasoning_mode": nil})
	code2, sum2, err := RunMatrix(context.Background(), writeJSONTestFile(t, filepath.Join(tmp, "plan-def.json"), defaultPlan), filepath.Join(tmp, "out-def"), deps)
	if err != nil || code2 != ExitComplete || sum2["reasoning_mode"] != "on" {
		t.Fatalf("default reasoning run failed: code=%d err=%v", code2, err)
	}
	if calls[1]["reasoning_mode"] != "on" {
		t.Fatalf("expected reasoning_mode=on in trial params, got %v", calls[1]["reasoning_mode"])
	}
	t0 := sum2["trials"].([]map[string]any)[0]
	if t0["speed_metric"] != "output_tokens_per_second" || t0["below_speed_floor"] != true {
		t.Fatalf("expected output_tokens_per_second fallback below floor, got %+v", t0)
	}
}

func TestExecuteMatrixRunPublishesStudioReport(t *testing.T) {
	tmp := t.TempDir()
	planDoc := sampleMatrixPlan(map[string]any{"run_id": "cli-studio-share-test", "expected_version": "0.0.56"})
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), planDoc)
	outDir := filepath.Join(tmp, "out")
	reportsRoot := filepath.Join(tmp, "studio-reports")
	deps := MatrixDeps{
		Executor: TrialFunc(func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
			runDir := filepath.Join(jobDir, "run-1")
			return TrialOutcome{
				State:   "done",
				RunPath: runDir,
				Metrics: map[string]any{
					"passed":                   24,
					"total":                    24,
					"decode_tokens_per_second": 30.0,
					"output_tokens_per_second": 25.0,
				},
			}, nil
		}),
		ExportReport:   fakeExporter(t),
		Probes:         okProbes(64),
		SettleDuration: zeroDurationPtr(),
		Version:        "0.0.56",
	}
	code, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath:           planPath,
		OutDir:             outDir,
		Version:            "0.0.56",
		PublishReportsRoot: reportsRoot,
		Deps:               &deps,
	})
	if err != nil || code != ExitComplete {
		t.Fatalf("ExecuteMatrixRun code=%d err=%v", code, err)
	}
	wantPublished := filepath.Join(reportsRoot, "cli-studio-share-test", "studio.json")
	if env.Details["published_studio_report"] != wantPublished {
		t.Fatalf("published_studio_report = %v, want %q", env.Details["published_studio_report"], wantPublished)
	}
	if _, err := os.Stat(wantPublished); err != nil {
		t.Fatalf("expected published studio.json at %q: %v", wantPublished, err)
	}

	// Publish failure on an unusable reports root (regular file) must surface report_publish_failed.
	badRoot := filepath.Join(tmp, "not-a-dir")
	if err := os.WriteFile(badRoot, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var errBuf bytes.Buffer
	deps.Stderr = &errBuf
	code2, env2, err2 := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath:           planPath,
		OutDir:             outDir,
		Version:            "0.0.56",
		Stderr:             &errBuf,
		PublishReportsRoot: badRoot,
		Deps:               &deps,
	})
	if err2 != nil || code2 != ExitComplete {
		t.Fatalf("ExecuteMatrixRun badRoot code=%d err=%v", code2, err2)
	}
	if len(env2.Limitations) != 1 || env2.Limitations[0] != "report_publish_failed" {
		t.Fatalf("expected report_publish_failed limitation, got %v", env2.Limitations)
	}
	if !strings.Contains(errBuf.String(), "report publish failed") {
		t.Fatalf("expected stderr warning on report publish failure, got %q", errBuf.String())
	}
}

func TestUnsupportedTrialReasonRejectsOMLXExtraArgs(t *testing.T) {
	tmp := t.TempDir()
	inst := writeJSONTestFile(t, filepath.Join(tmp, "installation.json"), map[string]any{"family": "omlx"})
	if got := UnsupportedTrialReason(map[string]any{"engine_path": inst, "extra_args": []string{"--memory-guard-gb", "32"}}); got != "omlx_extra_args_unsupported" {
		t.Fatalf("UnsupportedTrialReason(omlx extra_args) = %q, want omlx_extra_args_unsupported", got)
	}
	if got := UnsupportedTrialReason(map[string]any{"engine_path": inst, "extra_args": []string{}}); got != "" {
		t.Fatalf("UnsupportedTrialReason(omlx empty args) = %q, want empty", got)
	}
}
