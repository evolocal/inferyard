package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/engines"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEngineMonitorPreservesLogTailOnStartupTimeoutAndPostHealthCrash(t *testing.T) {
	t.Run("startup timeout attaches log_tail", func(t *testing.T) {
		t.Setenv("ENGINE_HELPER", "1")
		t.Setenv("ENGINE_HELPER_NOREADY", "1")
		t.Setenv("ENGINE_HELPER_BOOT_LOG", "loading model weights...\nggml_cuda_init: waiting on device 0\n")

		workspace, candidate := engineWorkspace(t, freePort(t))
		settingsPath := filepath.Join(t.TempDir(), "settings.json")
		mustWriteFile(t, settingsPath, []byte(`{"workspace_root": `+strconv.Quote(workspace)+`}`), 0o600)
		s := newTestService(t, Options{
			SettingsPath: settingsPath, EngineStartTimeout: 180 * time.Millisecond,
		})
		_, apiErr := s.StartEngine(candidate)
		mustAPI(t, apiErr)
		failed := pollEngine(t, s, "failed")
		tail, _ := failed.Error.Details["log_tail"].(string)
		if failed.Error == nil || failed.Error.Code != "engine_start_timeout" || !strings.Contains(tail, "ggml_cuda_init: waiting on device 0") {
			t.Fatalf("unexpected startup timeout error: %+v", failed.Error)
		}
	})

	t.Run("post-health crash preserves log_tail and exit_hint", func(t *testing.T) {
		t.Setenv("ENGINE_HELPER", "1")
		workspace, candidate := engineWorkspace(t, freePort(t))
		s := engineService(t, workspace)
		_, apiErr := s.StartEngine(candidate)
		mustAPI(t, apiErr)
		running := pollEngine(t, s, "running")
		resp, err := http.Get(running.Endpoint + "/crash?msg=" + url.QueryEscape("llama_kv_cache: failed to allocate KV buffer\nCUDA error: out of memory\n"))
		must(t, err)
		_ = resp.Body.Close()

		failed := pollEngine(t, s, "failed")
		tail, _ := failed.Error.Details["log_tail"].(string)
		if failed.Error == nil || failed.Error.Code != "engine_exited" || !strings.Contains(tail, "CUDA error: out of memory") || failed.Error.Details["exit_hint"] != ExitHintOOM {
			t.Fatalf("unexpected post-health crash error: %+v", failed.Error)
		}
	})
}

func TestVerifyEnginesSurfacesSanitizedErrorDetailInEligibility(t *testing.T) {
	var calls atomic.Int32
	s, _, _, engine := setupStandaloneTestService(t, true, &calls, nil)
	wait(t, func() bool { return !s.Assets().AssetsRefreshing && !s.Device().Refreshing })
	t.Cleanup(SetTestCheckEngine(func(_ context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
		return &engines.CheckExecution{
			ExitCode: 4, Status: "error", Completeness: "incomplete", Limitations: []string{"engine_version_query_failed"},
			Details: map[string]any{
				"exit_code": 127, "stderr_tail": "dyld: Library not loaded: libggml-metal.dylib\n  Reason: image not found (Bearer sk-secret99999)",
			},
		}, nil
	}))
	s.resetEngineChecks()
	s.VerifyEngines()
	wait(t, func() bool {
		ov := s.EngineChecks()
		el, ok := ov.Engines[engine]
		return ok && ov.Checking == 0 && el.State == EngineCheckUnknown
	})
	el := s.EngineChecks().Engines[engine]
	if el.Reason != "engine_version_query_failed" || !strings.Contains(el.Detail, "libggml-metal.dylib") || strings.Contains(el.Detail, "sk-secret99999") || strings.Contains(el.Detail, "\n") {
		t.Fatalf("unexpected eligibility detail: %+v", el)
	}
}

func TestShutdownWaitsForVenvRepairAndEngineChecks(t *testing.T) {
	dir := t.TempDir()
	mlxRoot := filepath.Join(dir, "engines", "mlx-lm-0.32.2")
	pyPath := filepath.Join(mlxRoot, "venv", "bin", "python")
	mustWriteFile(t, pyPath, []byte("#!/bin/sh\n"), 0o755)
	siteDir := filepath.Join(mlxRoot, "venv", "lib", "python3.12", "site-packages")
	mustWriteFile(t, filepath.Join(siteDir, "mlx_lm-0.32.2.dist-info", "METADATA"), []byte("Name: mlx-lm\nVersion: 0.32.2\n"), 0o644)
	instPath := filepath.Join(mlxRoot, "installation.json")
	mustWriteFile(t, instPath, []byte(`{"schema_version":3,"definition":"local-engine-installation.v1","family":"mlx-lm","executable":"`+filepath.ToSlash(pyPath)+`","working_directory":"`+filepath.ToSlash(mlxRoot)+`"}`), 0o644)
	rawSettings, err := json.Marshal(UserSettings{WorkspaceRoot: &dir})
	must(t, err)
	settingsPath := filepath.Join(dir, "settings.json")
	mustWriteFile(t, settingsPath, rawSettings, 0o600)

	checkStarted := make(chan struct{})
	releaseCheck := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCheck) }) }
	t.Cleanup(release)
	var checkFinished atomic.Bool
	var checkCalled atomic.Bool
	t.Cleanup(SetTestCheckEngine(func(_ context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
		if checkCalled.CompareAndSwap(false, true) {
			close(checkStarted)
		}
		<-releaseCheck
		checkFinished.Store(true)
		return &engines.CheckExecution{
			ExitCode: 0, Status: "checked", Completeness: "complete",
			Details: map[string]any{"eligible": true, "family": "mlx-lm", "verification_scope": "installation_runtime_closure_only"},
		}, nil
	}))

	s, err := New(t.Context(), Options{
		SettingsPath: settingsPath,
		EngineUpdate: EngineUpdateOptions{
			Platform: "darwin/arm64",
			ExecUpgrade: func(_ context.Context, _ string, _ ...string) (CommandOutput, error) {
				return CommandOutput{ExitCode: 0}, nil
			},
		},
	})
	must(t, err)

	reg := s.Registry()
	if len(reg.Engines) != 1 || reg.Engines[0].Family != "mlx-lm" {
		t.Fatalf("expected 1 local mlx-lm engine, got %+v", reg.Engines)
	}
	if _, apiErr := s.RepairMLXVLM(reg.Engines[0].Name); apiErr != nil {
		t.Fatalf("RepairMLXVLM failed: %+v", apiErr)
	}
	select {
	case <-checkStarted:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for post-repair VerifyEngines check to start")
	}

	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- s.Shutdown(context.Background())
	}()

	select {
	case err := <-shutdownDone:
		release()
		t.Fatalf("Shutdown returned early (%v) while in-flight engine check was still running (finished=%v)", err, checkFinished.Load())
	case <-time.After(60 * time.Millisecond):
	}

	release()
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatalf("Shutdown failed: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for Shutdown after releasing engine check")
	}
	if !checkFinished.Load() {
		t.Fatal("Shutdown returned before in-flight engine check finished")
	}
}
