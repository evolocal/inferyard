package matrix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"inferyard/internal/platforms"
	rt "inferyard/internal/runtime"
)

func TestMatrixTrialCleanupSuccessAndFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("live single run not supported on Windows")
	}
	tmp := t.TempDir()
	answersPath := writeJSONTestFile(t, filepath.Join(tmp, "answers.json"), map[string]string{})
	modelPath := writeMinimalTestGGUF(t, filepath.Join(tmp, "models", "fake.gguf"))
	engineBin := buildFakeLlamaServer(t, filepath.Join(tmp, "engines", "good", "llama-server"), answersPath)

	stateDir := filepath.Join(tmp, "node-state")
	exec := NewNodeTrialExecutor(stateDir)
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
	defer exec.Close()

	params := map[string]any{
		"engine_path":    engineBin,
		"engine_name":    "Good",
		"engine_family":  "llama-cpp",
		"model_path":     modelPath,
		"model_name":     "M",
		"context_size":   4096,
		"reasoning_mode": "off",
		"bundles":        []string{"zh-svg-pelican"},
	}

	// 1. Successful trial cleans ops/, .node-state/reports/report-<jobID>, and .node-state/services/<sid>.
	okJobDir := filepath.Join(tmp, "trials", "t-ok", "attempt-1")
	outcome, err := exec.RunTrial(context.Background(), okJobDir, params)
	if err != nil {
		t.Fatalf("RunTrial success path error: %v", err)
	}
	if outcome.State != "done" || outcome.RunPath == "" {
		t.Fatalf("expected done outcome with RunPath, got %+v", outcome)
	}
	if _, err := os.Stat(outcome.RunPath); err != nil {
		t.Fatalf("expected raw evidence preserved at %q: %v", outcome.RunPath, err)
	}
	if _, err := os.Stat(filepath.Join(okJobDir, "ops")); !os.IsNotExist(err) {
		t.Fatalf("expected ops dir removed after successful trial, stat err=%v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(stateDir, "reports")); err == nil && len(entries) != 0 {
		t.Fatalf("expected single-trial intermediate report dir removed, found %d entries", len(entries))
	}
	if entries, err := os.ReadDir(filepath.Join(stateDir, "services")); err == nil && len(entries) != 0 {
		t.Fatalf("expected service dir removed after successful trial, found %d entries", len(entries))
	}

	// 2. Failed trial cleans ops/ but preserves .node-state/services/<sid>/engine.log for troubleshooting.
	exec.SingleRunOptionsHook = func(opts *rt.SingleRunOptions) {
		opts.PreflightFn = func(context.Context, map[string]any, rt.PreflightOptions) (rt.PreflightResult, error) {
			return rt.PreflightResult{}, errors.New("forced_preflight_failure")
		}
	}
	failJobDir := filepath.Join(tmp, "trials", "t-fail", "attempt-1")
	failOutcome, err := exec.RunTrial(context.Background(), failJobDir, params)
	if err != nil {
		t.Fatalf("RunTrial failure path returned unexpected error: %v", err)
	}
	if failOutcome.State != "failed" {
		t.Fatalf("expected failed outcome, got %+v", failOutcome)
	}
	if _, err := os.Stat(filepath.Join(failJobDir, "ops")); !os.IsNotExist(err) {
		t.Fatalf("expected ops dir removed after failed trial, stat err=%v", err)
	}
	svcEntries, err := os.ReadDir(filepath.Join(stateDir, "services"))
	if err != nil || len(svcEntries) != 1 {
		t.Fatalf("expected 1 preserved service dir after failed trial for debugging, got entries=%v err=%v", svcEntries, err)
	}
	preservedDir := filepath.Join(stateDir, "services", svcEntries[0].Name())
	if _, err := os.Stat(filepath.Join(preservedDir, "engine.log")); err != nil {
		t.Fatalf("expected preserved engine.log in %q: %v", preservedDir, err)
	}
	if _, err := os.Stat(filepath.Join(preservedDir, "receipt.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no transient receipt.json in %q, got stat err=%v", preservedDir, err)
	}
}

func TestMatrixServiceSupervisorRemoveStoppedGuards(t *testing.T) {
	stateDir := t.TempDir()
	sup, err := NewServiceSupervisor(stateDir, 10*time.Second)
	if err != nil {
		t.Fatalf("NewServiceSupervisor: %v", err)
	}
	defer sup.StopOwned()

	port, err := allocateFreeLoopbackPort()
	if err != nil {
		t.Fatalf("allocateFreeLoopbackPort: %v", err)
	}
	plan := map[string]any{
		"argv": []string{
			os.Args[0],
			"-test.run=^TestMatrixSupervisorHelperServerProcess$",
		},
		"environment": map[string]any{
			"INFERYARD_TEST_SUPERVISOR_SERVER": "1",
			"INFERYARD_TEST_SUPERVISOR_PORT":   strconv.Itoa(port),
		},
		"endpoint": fmt.Sprintf("http://127.0.0.1:%d", port),
		"family":   "llama-cpp",
	}
	ep, err := sup.StartAndWait(context.Background(), map[string]any{"plan": plan, "port": port})
	if err != nil {
		t.Fatalf("StartAndWait: %v", err)
	}
	svcDir := filepath.Join(stateDir, "services", ep.ServiceID)
	if _, err := os.Stat(svcDir); err != nil {
		t.Fatalf("expected service dir %q: %v", svcDir, err)
	}
	if err := sup.RemoveStopped(ep.ServiceID); err == nil {
		t.Fatal("RemoveStopped must refuse to remove a running service")
	}
	if _, err := os.Stat(svcDir); err != nil {
		t.Fatalf("service dir must remain while running: %v", err)
	}
	if err := sup.Stop(ep.ServiceID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := sup.RemoveStopped(ep.ServiceID); err != nil {
		t.Fatalf("RemoveStopped after Stop: %v", err)
	}
	if _, err := os.Stat(svcDir); !os.IsNotExist(err) {
		t.Fatalf("expected service dir removed after RemoveStopped, stat err=%v", err)
	}
	sup.mu.Lock()
	_, stillTracked := sup.services[ep.ServiceID]
	sup.mu.Unlock()
	if stillTracked {
		t.Fatalf("expected service %q removed from supervisor map", ep.ServiceID)
	}
}
