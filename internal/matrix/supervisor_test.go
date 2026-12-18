package matrix

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMatrixSupervisorHelperServerProcess(t *testing.T) {
	if os.Getenv("INFERYARD_TEST_SUPERVISOR_SERVER") != "1" {
		return
	}
	if envOut := os.Getenv("INFERYARD_TEST_SUPERVISOR_ENV_OUT"); envOut != "" {
		content := fmt.Sprintf(
			"LLAMA_ARG_FIT=%s\nHF_HUB_OFFLINE=%s\nOPENAI_API_KEY=%s\nHF_TOKEN=%s\nLD_PRELOAD=%s\n",
			os.Getenv("LLAMA_ARG_FIT"),
			os.Getenv("HF_HUB_OFFLINE"),
			os.Getenv("OPENAI_API_KEY"),
			os.Getenv("HF_TOKEN"),
			os.Getenv("LD_PRELOAD"),
		)
		_ = os.WriteFile(envOut, []byte(content), 0o644)
	}
	port, _ := strconv.Atoi(os.Getenv("INFERYARD_TEST_SUPERVISOR_PORT"))
	if port <= 0 {
		for i := 1; i < len(os.Args); i++ {
			if os.Args[i] == "--port" && i+1 < len(os.Args) {
				port, _ = strconv.Atoi(os.Args[i+1])
			}
		}
	}
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		os.Exit(2)
	}
	defer func() { _ = ln.Close() }()

	health404 := os.Getenv("INFERYARD_TEST_SUPERVISOR_HEALTH_404") == "1"
	healthMode := os.Getenv("INFERYARD_TEST_SUPERVISOR_HEALTH_MODE")
	healthCountOut := os.Getenv("INFERYARD_TEST_SUPERVISOR_HEALTH_COUNT_OUT")
	unloadOut := os.Getenv("INFERYARD_TEST_SUPERVISOR_UNLOAD_OUT")
	var healthHits atomic.Int64
	var modelsHits atomic.Int64

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		n := healthHits.Add(1)
		if healthCountOut != "" {
			_ = os.WriteFile(healthCountOut, []byte(strconv.FormatInt(n, 10)), 0o644)
		}
		if health404 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch healthMode {
		case "strata_delayed":
			if n < 3 {
				_, _ = w.Write([]byte(`{"service":"strata","loaded":false}`))
				return
			}
			_, _ = w.Write([]byte(`{"service":"strata","loaded":true}`))
			return
		case "mlx_vlm_preload_fail":
			_, _ = w.Write([]byte(`{"model_ready":false,"preload_failures":["OOM loading model"]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		m := modelsHits.Add(1)
		if health404 && m < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"fake-served-model"}]}`))
	})
	mux.HandleFunc("/unload", func(w http.ResponseWriter, r *http.Request) {
		if unloadOut != "" {
			body, _ := io.ReadAll(r.Body)
			_ = os.WriteFile(unloadOut, []byte(r.Method+" "+r.URL.Path+"|"+r.Header.Get("Content-Type")+"|"+string(body)), 0o644)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"unloaded"}`))
	})
	_ = http.Serve(ln, mux)
	os.Exit(0)
}

func TestMatrixSupervisorStartProbeAndCleanStop(t *testing.T) {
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
	if ep.ServedModel != "fake-served-model" || ep.ServerPID <= 0 || ep.StartTicks <= 0 {
		t.Fatalf("unexpected endpoint: %+v", ep)
	}
	if !processIdentityMatches(ep.ServerPID, ep.StartTicks) {
		t.Fatalf("expected live server process identity to match")
	}
	if _, err := os.Stat(ep.LogPath); err != nil {
		t.Fatalf("missing engine.log: %v", err)
	}
	receiptPath := filepath.Join(stateDir, "services", ep.ServiceID, "receipt.json")
	if _, err := os.Stat(receiptPath); !os.IsNotExist(err) {
		t.Fatalf("expected no transient receipt.json on disk, got stat err=%v", err)
	}
	if err := sup.Stop(ep.ServiceID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if processIdentityMatches(ep.ServerPID, ep.StartTicks) {
		t.Fatalf("expected server process pid=%d to be stopped", ep.ServerPID)
	}
}

func TestMatrixSupervisorHealthUnsupportedAndFastStartEnv(t *testing.T) {
	t.Setenv("LLAMA_ARG_FIT", "")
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
	healthCountPath := filepath.Join(stateDir, "health-count.txt")
	envOutPath := filepath.Join(stateDir, "env-out.txt")
	plan := map[string]any{
		"argv": []string{
			os.Args[0],
			"-test.run=^TestMatrixSupervisorHelperServerProcess$",
		},
		"environment": map[string]any{
			"INFERYARD_TEST_SUPERVISOR_SERVER":           "1",
			"INFERYARD_TEST_SUPERVISOR_PORT":             strconv.Itoa(port),
			"INFERYARD_TEST_SUPERVISOR_HEALTH_404":       "1",
			"INFERYARD_TEST_SUPERVISOR_HEALTH_COUNT_OUT": healthCountPath,
			"INFERYARD_TEST_SUPERVISOR_ENV_OUT":          envOutPath,
		},
		"endpoint": fmt.Sprintf("http://127.0.0.1:%d", port),
		"family":   "llama-cpp",
	}
	ep, err := sup.StartAndWait(context.Background(), map[string]any{"plan": plan, "port": port})
	if err != nil {
		t.Fatalf("StartAndWait: %v", err)
	}
	if ep.ServedModel != "fake-served-model" {
		t.Fatalf("ServedModel = %q, want fake-served-model", ep.ServedModel)
	}
	rawCount, err := os.ReadFile(healthCountPath)
	if err != nil {
		t.Fatalf("read health count: %v", err)
	}
	if strings.TrimSpace(string(rawCount)) != "1" {
		t.Fatalf("/health hit count = %q, want 1 (should skip /health after 404)", string(rawCount))
	}
	rawEnv, err := os.ReadFile(envOutPath)
	if err != nil {
		t.Fatalf("read env out: %v", err)
	}
	if !strings.Contains(string(rawEnv), "LLAMA_ARG_FIT=off\n") {
		t.Fatalf("expected LLAMA_ARG_FIT=off in spawned llama-cpp env, got:\n%s", string(rawEnv))
	}

	// Explicit override in applied environment must win over fast-start defaults.
	merged := mergeProcessEnv("vllm", map[string]any{"HF_HUB_OFFLINE": "0"})
	if !slices.Contains(merged, "HF_HUB_OFFLINE=0") {
		t.Fatalf("explicit HF_HUB_OFFLINE=0 override not preserved")
	}
	if !slices.Contains(merged, "VLLM_NO_USAGE_STATS=1") {
		t.Fatalf("expected default VLLM_NO_USAGE_STATS=1")
	}
}

func TestMatrixSupervisorStrataUnloadAndParallelStopOwned(t *testing.T) {
	stateDir := t.TempDir()
	sup, err := NewServiceSupervisor(stateDir, 10*time.Second)
	if err != nil {
		t.Fatalf("NewServiceSupervisor: %v", err)
	}

	startHelper := func(family, unloadOut string) ServiceEndpoint {
		t.Helper()
		port, err := allocateFreeLoopbackPort()
		if err != nil {
			t.Fatalf("allocateFreeLoopbackPort: %v", err)
		}
		env := map[string]any{
			"INFERYARD_TEST_SUPERVISOR_SERVER": "1",
			"INFERYARD_TEST_SUPERVISOR_PORT":   strconv.Itoa(port),
		}
		if unloadOut != "" {
			env["INFERYARD_TEST_SUPERVISOR_UNLOAD_OUT"] = unloadOut
		}
		plan := map[string]any{
			"argv": []string{
				os.Args[0],
				"-test.run=^TestMatrixSupervisorHelperServerProcess$",
			},
			"environment": env,
			"endpoint":    fmt.Sprintf("http://127.0.0.1:%d", port),
			"family":      family,
		}
		ep, err := sup.StartAndWait(context.Background(), map[string]any{"plan": plan, "port": port})
		if err != nil {
			t.Fatalf("StartAndWait(%s): %v", family, err)
		}
		return ep
	}

	unloadFile := filepath.Join(stateDir, "strata-unload.txt")
	epStrata := startHelper("strata", unloadFile)
	epLlama := startHelper("llama-cpp", "")

	sup.StopOwned()

	rawUnload, err := os.ReadFile(unloadFile)
	if err != nil {
		t.Fatalf("expected POST /unload before SIGTERM for strata service: %v", err)
	}
	if strings.TrimSpace(string(rawUnload)) != "POST /unload|application/json|{}" {
		t.Fatalf("unload record = %q, want %q", string(rawUnload), "POST /unload|application/json|{}")
	}
	if processIdentityMatches(epStrata.ServerPID, epStrata.StartTicks) {
		t.Fatalf("strata pid=%d still running after StopOwned", epStrata.ServerPID)
	}
	if processIdentityMatches(epLlama.ServerPID, epLlama.StartTicks) {
		t.Fatalf("llama pid=%d still running after StopOwned", epLlama.ServerPID)
	}
}

func TestMatrixSupervisorScrubsEnvAndDetectsStrataAndMLXVLMHealth(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-matrix-secret-123456")
	t.Setenv("HF_TOKEN", "hf_matrixsecret123456")
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("LLAMA_ARG_FIT", "")

	merged := mergeProcessEnv("llama-cpp", map[string]any{
		"PLAN_SECRET": "drop-me",
		"SAFE_VAR":    "keep-me",
	})
	for _, kv := range merged {
		for _, badPrefix := range []string{"OPENAI_API_KEY=", "HF_TOKEN=", "LD_PRELOAD=", "PLAN_SECRET="} {
			if strings.HasPrefix(kv, badPrefix) {
				t.Fatalf("sensitive env %q leaked into matrix mergeProcessEnv", kv)
			}
		}
	}
	if !slices.Contains(merged, "SAFE_VAR=keep-me") {
		t.Fatal("expected SAFE_VAR=keep-me preserved")
	}

	stateDir := t.TempDir()
	sup, err := NewServiceSupervisor(stateDir, 10*time.Second)
	if err != nil {
		t.Fatalf("NewServiceSupervisor: %v", err)
	}
	defer sup.StopOwned()

	// 1. Strata health must wait until loaded: true (3rd /health hit), and spawned child must not receive parent secrets.
	port1, err := allocateFreeLoopbackPort()
	if err != nil {
		t.Fatalf("allocateFreeLoopbackPort: %v", err)
	}
	healthCountPath := filepath.Join(stateDir, "strata-health-count.txt")
	envOutPath := filepath.Join(stateDir, "strata-env.txt")
	ep, err := sup.StartAndWait(context.Background(), map[string]any{
		"port": port1,
		"plan": map[string]any{
			"argv": []string{os.Args[0], "-test.run=^TestMatrixSupervisorHelperServerProcess$"},
			"environment": map[string]any{
				"INFERYARD_TEST_SUPERVISOR_SERVER":           "1",
				"INFERYARD_TEST_SUPERVISOR_PORT":             strconv.Itoa(port1),
				"INFERYARD_TEST_SUPERVISOR_HEALTH_MODE":      "strata_delayed",
				"INFERYARD_TEST_SUPERVISOR_HEALTH_COUNT_OUT": healthCountPath,
				"INFERYARD_TEST_SUPERVISOR_ENV_OUT":          envOutPath,
			},
			"endpoint": fmt.Sprintf("http://127.0.0.1:%d", port1),
			"family":   "polystrata",
		},
	})
	if err != nil {
		t.Fatalf("StartAndWait(strata_delayed): %v", err)
	}
	if rawCount, rErr := os.ReadFile(healthCountPath); rErr != nil || strings.TrimSpace(string(rawCount)) != "3" {
		t.Fatalf("expected strata readiness after 3 /health probes, got %q err=%v", string(rawCount), rErr)
	}
	if rawEnv, rErr := os.ReadFile(envOutPath); rErr != nil {
		t.Fatalf("read env out: %v", rErr)
	} else if strings.Contains(string(rawEnv), "sk-matrix-secret") || strings.Contains(string(rawEnv), "hf_matrixsecret") || strings.Contains(string(rawEnv), "/tmp/evil.so") {
		t.Fatalf("parent secrets leaked into spawned matrix child env:\n%s", string(rawEnv))
	}
	_ = sup.Stop(ep.ServiceID)

	// 2. MLX-VLM preload_failures must fail fast instead of treating HTTP 200 as ready.
	port2, err := allocateFreeLoopbackPort()
	if err != nil {
		t.Fatalf("allocateFreeLoopbackPort: %v", err)
	}
	_, err = sup.StartAndWait(context.Background(), map[string]any{
		"port": port2,
		"plan": map[string]any{
			"argv": []string{os.Args[0], "-test.run=^TestMatrixSupervisorHelperServerProcess$"},
			"environment": map[string]any{
				"INFERYARD_TEST_SUPERVISOR_SERVER":      "1",
				"INFERYARD_TEST_SUPERVISOR_PORT":        strconv.Itoa(port2),
				"INFERYARD_TEST_SUPERVISOR_HEALTH_MODE": "mlx_vlm_preload_fail",
			},
			"endpoint": fmt.Sprintf("http://127.0.0.1:%d", port2),
			"family":   "mlx-lm",
		},
	})
	if err == nil || !strings.Contains(err.Error(), "model_preload_failed") || !strings.Contains(err.Error(), "OOM loading model") {
		t.Fatalf("expected immediate model_preload_failed error, got %v", err)
	}
}
