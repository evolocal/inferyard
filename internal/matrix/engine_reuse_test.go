package matrix

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"inferyard/internal/bundles"
	"inferyard/internal/platforms"
	rt "inferyard/internal/runtime"
)

func TestEngineStartupFingerprintSensitivity(t *testing.T) {
	base := map[string]any{
		"engine_path":    "/tmp/e/llama-server",
		"engine_family":  "llama-cpp",
		"model_path":     "/tmp/m/model.gguf",
		"model_name":     "M",
		"context_size":   4096,
		"gpu_layers":     99,
		"extra_args":     []string{"-fa", "on"},
		"reasoning_mode": "off",
		"bundles":        []string{"zh-smoke"},
	}
	sameFormal := map[string]any{
		"engine_path":    "/tmp/e/llama-server",
		"engine_family":  "llama-cpp",
		"model_path":     "/tmp/m/model.gguf",
		"model_name":     "M",
		"context_size":   4096,
		"gpu_layers":     99,
		"extra_args":     []string{"-fa", "on"},
		"reasoning_mode": "off",
		"bundles":        []string{"zh-svg-pelican"},
	}
	fpBase := engineStartupFingerprint(base)
	if fpBase == "" {
		t.Fatal("expected non-empty fingerprint for standard trial")
	}
	if got := engineStartupFingerprint(sameFormal); got != fpBase {
		t.Fatalf("smoke and formal with identical launch params must match: %q vs %q", got, fpBase)
	}

	diffCases := []struct {
		name  string
		patch func(m map[string]any)
	}{
		{"context_size", func(m map[string]any) { m["context_size"] = 8192 }},
		{"gpu_layers", func(m map[string]any) { m["gpu_layers"] = 40 }},
		{"extra_args", func(m map[string]any) { m["extra_args"] = []string{"-fa", "off"} }},
		{"model_path", func(m map[string]any) { m["model_path"] = "/tmp/m/other.gguf" }},
		{"engine_path", func(m map[string]any) { m["engine_path"] = "/tmp/e2/llama-server" }},
		{"reasoning_mode", func(m map[string]any) { m["reasoning_mode"] = "on" }},
	}
	for _, tc := range diffCases {
		m := make(map[string]any, len(base))
		for k, v := range base {
			m[k] = v
		}
		tc.patch(m)
		if got := engineStartupFingerprint(m); got == fpBase {
			t.Fatalf("expected fingerprint change when %s differs", tc.name)
		}
	}

	cs := make(map[string]any, len(base))
	for k, v := range base {
		cs[k] = v
	}
	cs["bundles"] = []string{"zh-context-speed"}
	if got := engineStartupFingerprint(cs); got != "" {
		t.Fatalf("context-speed must never produce reusable fingerprint, got %q", got)
	}

	cold := make(map[string]any, len(base))
	for k, v := range base {
		cold[k] = v
	}
	cold["cold_start"] = true
	if got := engineStartupFingerprint(cold); got != "" {
		t.Fatalf("cold_start must disable reuse, got %q", got)
	}
}

func newTestReuseExecutor(t *testing.T, tmp string) *NodeTrialExecutor {
	t.Helper()
	exec := NewNodeTrialExecutor(filepath.Join(tmp, "node-state"))
	exec.HostLockPath = filepath.Join(tmp, "host.lock")
	exec.HostStatePath = filepath.Join(tmp, "host-state.json")
	exec.ReadyTimeout = 15 * time.Second
	if runtime.GOOS == "linux" {
		linuxEnv := func(ctx context.Context, _ map[string]any) (map[string]any, error) {
			snap, err := platforms.EnvironmentSnapshot(ctx, nil)
			if err != nil {
				return nil, err
			}
			if snap["ac_online"] == nil {
				snap["ac_online"] = true
			}
			for _, key := range []string{"profile", "governor", "epp"} {
				if s, _ := snap[key].(string); s == "" {
					snap[key] = "unknown"
				}
			}
			return snap, nil
		}
		exec.SingleRunOptionsHook = func(opts *rt.SingleRunOptions) {
			opts.PreflightFn = func(ctx context.Context, cfg map[string]any, pOpts rt.PreflightOptions) (rt.PreflightResult, error) {
				pOpts.EnvironmentFn = linuxEnv
				return rt.StaticPreflight(ctx, cfg, pOpts)
			}
			opts.EnvironmentFn = func(ctx context.Context) (map[string]any, error) {
				return linuxEnv(ctx, nil)
			}
		}
	}
	if err := exec.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(exec.Close)
	return exec
}

func smokeAnswersMap(t *testing.T) map[string]string {
	t.Helper()
	smokeBytes, err := bundles.BundleBytes("zh-smoke")
	if err != nil {
		t.Fatalf("BundleBytes zh-smoke: %v", err)
	}
	var smokeDoc map[string]any
	if err := json.Unmarshal(smokeBytes, &smokeDoc); err != nil {
		t.Fatal(err)
	}
	answers := map[string]string{}
	for _, rawCase := range smokeDoc["cases"].([]any) {
		c := rawCase.(map[string]any)
		answers[asString(c["prompt"])] = asString(c["reference_answer"])
	}
	return answers
}

func assertNoLiveServices(t *testing.T, exec *NodeTrialExecutor) {
	t.Helper()
	if exec.Supervisor == nil {
		return
	}
	exec.Supervisor.mu.Lock()
	defer exec.Supervisor.mu.Unlock()
	for _, svc := range exec.Supervisor.services {
		if processIdentityMatches(svc.pid, svc.startTicks) {
			t.Fatalf("service %s pid=%d leaked live after RunMatrix", svc.id, svc.pid)
		}
	}
}

func TestMatrixSmokeToFormalAndAdjacentReuse(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	if runtime.GOOS == "windows" {
		t.Skip("live single run not supported on Windows")
	}
	tmp := t.TempDir()
	answersPath := writeJSONTestFile(t, filepath.Join(tmp, "answers.json"), smokeAnswersMap(t))
	modelPath := writeMinimalTestGGUF(t, filepath.Join(tmp, "models", "fake.gguf"))
	engineBin := buildFakeLlamaServer(t, filepath.Join(tmp, "engines", "good", "llama-server"), answersPath)

	// 1. Two groups with identical launch params + one third trial with different context_size:
	//    - Group A c=4096: Smoke starts engine #1, Formal reuses engine #1.
	//    - Group B c=4096 (same fingerprint): Formal reuses engine #1 (smoke cached).
	//    - Group B c=8192 (different context_size): engine #1 stopped, engine #2 cold-started.
	//    Total expected: 2 cold starts (instead of 4), 2 reuses.
	plan := map[string]any{
		"schema_version":   3,
		"run_id":           "mx-reuse-e2e",
		"node":             "go-ci",
		"expected_version": DefaultVersion,
		"suite":            "zh-svg-pelican",
		"reasoning_mode":   "off",
		"smoke":            map[string]any{"suite": "zh-smoke", "min_pass_rate": 0.5},
		"preflight":        map[string]any{"forbid_processes": []any{"llama-server"}},
		"groups": []any{
			map[string]any{
				"id":            "g-a",
				"engines":       []any{map[string]any{"name": "Good", "path": engineBin, "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": modelPath}},
				"context_sizes": []any{4096},
				"variants":      []any{map[string]any{"label": "base", "args": []any{"-fa", "on"}}},
			},
			map[string]any{
				"id":            "g-b",
				"engines":       []any{map[string]any{"name": "Good", "path": engineBin, "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": modelPath}},
				"context_sizes": []any{4096, 8192},
				"variants":      []any{map[string]any{"label": "base", "args": []any{"-fa", "on"}}},
			},
		},
	}
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), plan)
	exec := newTestReuseExecutor(t, filepath.Join(tmp, "exec1"))

	code, summary, err := RunMatrix(context.Background(), planPath, filepath.Join(tmp, "out1"), MatrixDeps{
		Executor:       exec,
		ExportReport:   ExportVerifiedReport,
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
	})
	if err != nil || code != ExitComplete || summary["status"] != "complete" {
		t.Fatalf("RunMatrix reuse run failed: code=%d err=%v summary=%+v", code, err, summary)
	}
	if exec.StartCount() != 2 || exec.ReuseCount() != 2 {
		t.Fatalf("expected 2 cold starts and 2 reuses (smoke->formal + identical adjacent formal, restart on c=8192), got starts=%d reuses=%d",
			exec.StartCount(), exec.ReuseCount())
	}
	assertNoLiveServices(t, exec)

	// 2. Smoke failure (wrong answers -> smoke_below_threshold) must stop engine immediately and never reuse.
	emptyAnswers := writeJSONTestFile(t, filepath.Join(tmp, "empty-answers.json"), map[string]string{})
	badEngineBin := buildFakeLlamaServer(t, filepath.Join(tmp, "engines", "bad", "llama-server"), emptyAnswers)
	failPlan := map[string]any{
		"schema_version":   3,
		"run_id":           "mx-smoke-fail-stop",
		"node":             "go-ci",
		"expected_version": DefaultVersion,
		"suite":            "zh-svg-pelican",
		"reasoning_mode":   "off",
		"smoke":            map[string]any{"suite": "zh-smoke", "min_pass_rate": 0.9},
		"groups": []any{
			map[string]any{
				"id":            "g-fail",
				"engines":       []any{map[string]any{"name": "Bad", "path": badEngineBin, "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": modelPath}},
				"context_sizes": []any{4096},
				"variants":      []any{map[string]any{"label": "base", "args": []any{}}},
			},
		},
	}
	failPlanPath := writeJSONTestFile(t, filepath.Join(tmp, "plan-fail.json"), failPlan)
	failExec := newTestReuseExecutor(t, filepath.Join(tmp, "exec2"))

	code2, sum2, err2 := RunMatrix(context.Background(), failPlanPath, filepath.Join(tmp, "out2"), MatrixDeps{
		Executor:       failExec,
		ExportReport:   ExportVerifiedReport,
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
	})
	if err2 != nil || code2 != ExitPartial {
		t.Fatalf("expected ExitPartial on smoke failure, got code=%d err=%v sum=%+v", code2, err2, sum2)
	}
	trialRow := sum2["trials"].([]map[string]any)[0]
	if trialRow["status"] != "smoke_blocked" {
		t.Fatalf("expected smoke_blocked, got %+v", trialRow)
	}
	if failExec.StartCount() != 1 || failExec.ReuseCount() != 0 {
		t.Fatalf("expected 1 start and 0 reuses on smoke failure, got starts=%d reuses=%d",
			failExec.StartCount(), failExec.ReuseCount())
	}
	assertNoLiveServices(t, failExec)
}
