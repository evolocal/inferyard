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
		content := fmt.Sprintf("LLAMA_ARG_FIT=%s\nOPENAI_API_KEY=%s\nHF_TOKEN=%s\nLD_PRELOAD=%s\n",
			os.Getenv("LLAMA_ARG_FIT"), os.Getenv("OPENAI_API_KEY"), os.Getenv("HF_TOKEN"), os.Getenv("LD_PRELOAD"))
		_ = os.WriteFile(envOut, []byte(content), 0o644)
	}
	port, _ := strconv.Atoi(os.Getenv("INFERYARD_TEST_SUPERVISOR_PORT"))
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		os.Exit(2)
	}
	defer func() { _ = ln.Close() }()

	health404 := os.Getenv("INFERYARD_TEST_SUPERVISOR_HEALTH_404") == "1"
	healthMode := os.Getenv("INFERYARD_TEST_SUPERVISOR_HEALTH_MODE")
	healthCountOut := os.Getenv("INFERYARD_TEST_SUPERVISOR_HEALTH_COUNT_OUT")
	unloadOut := os.Getenv("INFERYARD_TEST_SUPERVISOR_UNLOAD_OUT")
	var healthHits, modelsHits atomic.Int64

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
		case "mlx_vlm_preload_fail":
			_, _ = w.Write([]byte(`{"model_ready":false,"preload_failures":["OOM loading model"]}`))
		default:
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		if health404 && modelsHits.Add(1) < 3 {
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
	})
	_ = http.Serve(ln, mux)
	os.Exit(0)
}

func TestMatrixSupervisorLifecycleHealthUnloadAndEnvScrub(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-matrix-secret-123456")
	t.Setenv("HF_TOKEN", "hf_matrixsecret123456")
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("LLAMA_ARG_FIT", "")

	merged := mergeProcessEnv("llama-cpp", map[string]any{"PLAN_SECRET": "drop", "SAFE_VAR": "keep"})
	for _, kv := range merged {
		for _, bad := range []string{"OPENAI_API_KEY=", "HF_TOKEN=", "LD_PRELOAD=", "PLAN_SECRET="} {
			if strings.HasPrefix(kv, bad) {
				t.Fatalf("sensitive env %q leaked", kv)
			}
		}
	}
	if !slices.Contains(merged, "SAFE_VAR=keep") || !slices.Contains(merged, "LLAMA_ARG_FIT=off") {
		t.Fatalf("unexpected merged env: %v", merged)
	}

	stateDir := t.TempDir()
	sup, err := NewServiceSupervisor(stateDir, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer sup.StopOwned()

	startHelper := func(family string, extraEnv map[string]any) (ServiceEndpoint, error) {
		port, err := allocateFreeLoopbackPort()
		if err != nil {
			t.Fatal(err)
		}
		env := map[string]any{"INFERYARD_TEST_SUPERVISOR_SERVER": "1", "INFERYARD_TEST_SUPERVISOR_PORT": strconv.Itoa(port)}
		for k, v := range extraEnv {
			env[k] = v
		}
		return sup.StartAndWait(context.Background(), map[string]any{
			"port": port,
			"plan": map[string]any{
				"argv": []string{os.Args[0], "-test.run=^TestMatrixSupervisorHelperServerProcess$"},
				"environment": env, "endpoint": fmt.Sprintf("http://127.0.0.1:%d", port), "family": family,
			},
		})
	}

	// 1. /health 404 fallback + fast-start env + secret scrubbing + no receipt.json.
	healthCountPath, envOutPath := filepath.Join(stateDir, "hc.txt"), filepath.Join(stateDir, "env.txt")
	ep, err := startHelper("llama-cpp", map[string]any{
		"INFERYARD_TEST_SUPERVISOR_HEALTH_404": "1", "INFERYARD_TEST_SUPERVISOR_HEALTH_COUNT_OUT": healthCountPath,
		"INFERYARD_TEST_SUPERVISOR_ENV_OUT": envOutPath,
	})
	if err != nil || ep.ServedModel != "fake-served-model" {
		t.Fatalf("StartAndWait(404 fallback): ep=%+v err=%v", ep, err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "services", ep.ServiceID, "receipt.json")); !os.IsNotExist(err) {
		t.Fatalf("unexpected receipt.json on disk: %v", err)
	}
	if raw, _ := os.ReadFile(healthCountPath); strings.TrimSpace(string(raw)) != "1" {
		t.Fatalf("/health hit count = %q, want 1", string(raw))
	}
	if !sup.IsHealthy(context.Background(), ep) {
		t.Fatalf("expected IsHealthy=true on 404-fallback server")
	}
	if rawEnv, _ := os.ReadFile(envOutPath); !strings.Contains(string(rawEnv), "LLAMA_ARG_FIT=off\n") || strings.Contains(string(rawEnv), "sk-matrix-secret") {
		t.Fatalf("unexpected child env:\n%s", string(rawEnv))
	}

	// 2. Strata delayed loaded:true + POST /unload on StopOwned.
	strataCountPath, unloadFile := filepath.Join(stateDir, "shc.txt"), filepath.Join(stateDir, "unload.txt")
	epStrata, err := startHelper("strata", map[string]any{
		"INFERYARD_TEST_SUPERVISOR_HEALTH_MODE": "strata_delayed", "INFERYARD_TEST_SUPERVISOR_HEALTH_COUNT_OUT": strataCountPath,
		"INFERYARD_TEST_SUPERVISOR_UNLOAD_OUT": unloadFile,
	})
	if err != nil {
		t.Fatalf("StartAndWait(strata): %v", err)
	}
	if raw, _ := os.ReadFile(strataCountPath); strings.TrimSpace(string(raw)) != "3" {
		t.Fatalf("strata /health hits = %q, want 3", string(raw))
	}
	sup.StopOwned()
	if rawUnload, err := os.ReadFile(unloadFile); err != nil || strings.TrimSpace(string(rawUnload)) != "POST /unload|application/json|{}" {
		t.Fatalf("strata unload failed: %q err=%v", string(rawUnload), err)
	}
	if processIdentityMatches(ep.ServerPID, ep.StartTicks) || processIdentityMatches(epStrata.ServerPID, epStrata.StartTicks) {
		t.Fatal("services still live after StopOwned")
	}

	// 3. MLX-VLM preload_failures fails fast.
	if _, err := startHelper("mlx-lm", map[string]any{"INFERYARD_TEST_SUPERVISOR_HEALTH_MODE": "mlx_vlm_preload_fail"}); err == nil || !strings.Contains(err.Error(), "model_preload_failed") {
		t.Fatalf("expected model_preload_failed, got %v", err)
	}

	// 4. waitProcessGone wakes immediately on closed channel.
	exited := make(chan struct{})
	close(exited)
	if !waitProcessGone(0, 0, exited, time.Second) {
		t.Fatal("waitProcessGone returned false on closed channel")
	}
}
