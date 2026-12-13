package core

import (
	"context"
	"inferyard/internal/engines"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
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
