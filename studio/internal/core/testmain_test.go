package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/bundles"
	"inferyard/internal/hostlock"
)

var baselineTestHostLockDir string

func TestMain(m *testing.M) {
	if os.Getenv("ENGINE_HELPER") == "1" {
		runEngineHelper(os.Args[1:])
		return
	}
	var ownedLockDir string
	if envDir := strings.TrimSpace(os.Getenv(hostlock.LockDirEnv)); envDir != "" {
		baselineTestHostLockDir = envDir
	} else if dir, err := os.MkdirTemp("", "inferyard-core-hostlock-*"); err == nil {
		ownedLockDir = dir
		baselineTestHostLockDir = dir
		_ = os.Setenv(hostlock.LockDirEnv, dir)
	}
	code := m.Run()
	if ownedLockDir != "" {
		_ = os.RemoveAll(ownedLockDir)
	}
	os.Exit(code)
}

func runEngineHelper(args []string) {
	if slices.Contains(args, "--version") {
		_, _ = os.Stdout.WriteString("version: 13735 (abcdef1)\n")
		os.Exit(0)
	}
	if os.Getenv("ENGINE_HELPER_EXIT") == "1" {
		if msg := os.Getenv("ENGINE_HELPER_CRASH_LOG"); msg != "" {
			_, _ = os.Stderr.WriteString(msg)
		}
		os.Exit(3)
	}
	_, port := startupAddress(args)
	if port <= 0 {
		os.Exit(2)
	}
	if bootLog := os.Getenv("ENGINE_HELPER_BOOT_LOG"); bootLog != "" {
		_, _ = os.Stderr.WriteString(bootLog)
	}
	delay, _ := strconv.Atoi(os.Getenv("ENGINE_HELPER_DELAY_MS"))
	started := time.Now()
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if os.Getenv("ENGINE_HELPER_NOREADY") == "1" || time.Since(started) < time.Duration(delay)*time.Millisecond {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		if body := os.Getenv("ENGINE_HELPER_HEALTH_BODY"); body != "" {
			_, _ = w.Write([]byte(body))
		}
	})
	servedModel := "qwen3.gguf"
	for i := 0; i < len(args); i++ {
		if (args[i] == "--alias" || args[i] == "-a") && i+1 < len(args) {
			servedModel = args[i+1]
		} else if v, ok := strings.CutPrefix(args[i], "--alias="); ok && v != "" {
			servedModel = v
		}
	}
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []map[string]any{{"id": servedModel, "object": "model"}}})
	})
	mux.HandleFunc("/slots", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":0,"is_processing":false,"n_ctx":8192}]`))
	})
	mux.HandleFunc("/props", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"build_info":"b13735-abcdef1","default_generation_settings":{"n_ctx":8192}}`))
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\nllamacpp:tokens_predicted_total 0\n"))
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.Unmarshal(raw, &req)
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			for _, chunk := range []string{
				`{"choices":[{"index":0,"delta":{"content":"<svg viewBox=\"0 0 100 100\"><circle cx=\"50\" cy=\"50\" r=\"20\"/></svg>"},"finish_reason":null}]}`,
				`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"timings":{"cache_n":0,"prompt_n":10,"prompt_ms":5.0,"predicted_n":12,"predicted_ms":20.0},"usage":{"prompt_tokens":10,"completion_tokens":12}}`,
			} {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
				if fl != nil {
					fl.Flush()
				}
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			if fl != nil {
				fl.Flush()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"}}]}`))
	})
	mux.HandleFunc("/crash", func(w http.ResponseWriter, r *http.Request) {
		if msg := r.URL.Query().Get("msg"); msg != "" {
			_, _ = os.Stderr.WriteString(msg)
		}
		w.WriteHeader(http.StatusOK)
		go func() { time.Sleep(15 * time.Millisecond); os.Exit(137) }()
	})
	_ = http.ListenAndServe("127.0.0.1:"+strconv.Itoa(port), mux)
	os.Exit(1)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustWriteFile(t *testing.T, path string, data []byte, perm os.FileMode) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, data, perm))
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

func initTestWorkspace(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	for _, sub := range []string{"models", "engines", "results", "reports", "candidates", "bound", "sweeps"} {
		must(t, os.MkdirAll(filepath.Join(ws, sub), 0o755))
	}
	mustWriteFile(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1","schema_version":1}`), 0o600)
	return ws
}

func newTestService(t *testing.T, ws string, opts ...func(*Options)) *Service {
	t.Helper()
	settings := filepath.Join(t.TempDir(), "settings.json")
	if ws != "" {
		mustWriteFile(t, settings, []byte(`{"workspace_root": `+strconv.Quote(ws)+`}`), 0o600)
	}
	o := Options{SettingsPath: settings, EngineStartTimeout: 3 * time.Second}
	if envDir := strings.TrimSpace(os.Getenv(hostlock.LockDirEnv)); envDir == "" || envDir == baselineTestHostLockDir {
		o.HostStatePath = filepath.Join(t.TempDir(), hostlock.StateFileName)
	}
	o.Update.DisableAutoDownload = true
	o.EngineUpdate.DisableBackgroundCheck = true
	for _, fn := range opts {
		fn(&o)
	}
	s, err := New(t.Context(), o)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	return s
}

func writeTestV3Bundle(t *testing.T, path, _ string) string {
	t.Helper()
	raw, err := bundles.BundleBytes("zh-smoke")
	must(t, err)
	var meta struct {
		Version string `json:"version"`
	}
	must(t, json.Unmarshal(raw, &meta))
	mustWriteFile(t, path, raw, 0o600)
	return meta.Version
}

func writeTestCandidate(t *testing.T, candidateDir, binaryPath string, startupArgs []string) {
	t.Helper()
	bundlePath := filepath.Join(candidateDir, "fixture-bundle.json")
	bundleVersion := writeTestV3Bundle(t, bundlePath, "fixture-core")
	hash := strings.Repeat("a", 64)
	_, port := startupAddress(startupArgs)
	if port <= 0 {
		port = 8080
	}
	quoted := make([]string, len(startupArgs))
	for i, s := range startupArgs {
		quoted[i] = strconv.Quote(s)
	}
	tomlBody := fmt.Sprintf(`schema_version = 3
[device]
id = "FIXTURE-LOCAL-001"
client_position = "same_host_native"
[model]
display_name = "Fixture synthetic model"
repo = "fixture/local"
revision = "fixture-v1"
local_path = "fixture.gguf"
packing = "Q4_K_M"
template_path = "fixture.jinja"
template_sha256 = %q
[engine]
adapter = "prism_llama_server_v1"
release = "fixture"
binary_path = %q
binary_sha256 = %q
runtime_library_manifest = "fixture-libraries.json"
startup_args = [%s]
backend = "cpu"
[endpoint]
url = "http://127.0.0.1:%d"
server_pid = 12345
process_start_ticks = 67890
[bundle]
path = %q
version = %q
[generation]
temperature = 0.0
top_p = 1.0
top_k = 0
min_p = 0.0
presence_penalty = 0.0
repeat_penalty = 1.0
seed = 42
seed_support = "unknown"
max_tokens = 32
reasoning_mode = "off"
stop = []
[conditions]
context_size = 4096
threads = 4
threads_batch = 4
slots = 1
cache_policy = "unknown"
ac_online = true
profile = "balanced"
governor = "unknown"
epp = "unknown"
model_loaded = false
background_load = "idle"
[output]
root = "results"
`, hash, binaryPath, hash, strings.Join(quoted, ", "), port, bundlePath, bundleVersion)
	mustWriteFile(t, filepath.Join(candidateDir, "candidate.toml"), []byte(tomlBody), 0o600)
}

func pollUntilCond(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

func requireSymlink(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		if runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) {
			t.Skipf("symlink privilege unavailable on windows: %v", err)
		}
		t.Fatal(err)
	}
}

func writeStudioReportFixture(t *testing.T, dir, runID, model, bundle string, passed, valid int64, decodeTPS, peakRSS float64, reqs []map[string]any) string {
	t.Helper()
	if reqs == nil {
		reqs = []map[string]any{
			{"case_id": "c1", "category_label": "数学计算", "state": "completed", "quality": "pass", "latency_ms": 120, "prompt": "1+1", "response": "2"},
		}
	}
	doc := map[string]any{
		"schema_version": 3,
		"kind":           "studio-report.v1",
		"runs": []any{map[string]any{
			"source":  map[string]any{"run_id": runID, "path": filepath.Join(dir, "runs", runID)},
			"model":   model,
			"threads": 8, "diagnostic": false,
			"facets": map[string]any{"bundle_label": bundle},
			"profile": map[string]any{
				"title":   model,
				"engine":  map[string]any{"binary_path": "/private/engine/llama-server", "adapter": "prism_llama_server_v1", "backend": "metal"},
				"machine": map[string]any{"cpu": "Apple M3", "logical_cpus": 8, "memory_total_bytes": int64(32 << 30)},
			},
			"summary": map[string]any{
				"completion_rate": map[string]any{"numerator": valid, "denominator": valid, "excluded": 0},
				"stop_reason":     "completed",
			},
			"dashboard": map[string]any{
				"quality":                         map[string]any{"numerator": passed, "denominator": valid, "excluded": 0, "complete": true, "reason": nil},
				"categories":                      []any{map[string]any{"id": "math", "label": "数学计算", "rate": map[string]any{"numerator": passed, "denominator": valid, "excluded": 0}}},
				"latency":                         map[string]any{"sample_count": len(reqs), "excluded": 0, "min": 120, "p50": 120, "p95": nil, "max": 120},
				"sampled_peak_rss_bytes":          peakRSS,
				"sampled_peak_rss_reason":         nil,
				"sampled_minimum_available_bytes": float64(8 << 30),
				"minimum_available_reason":        nil,
				"throughput": map[string]any{
					"requests_per_second": 1.0, "requests_per_second_reason": nil,
					"decode_tokens_per_second": decodeTPS, "decode_tokens_per_second_reason": nil,
					"output_tokens_per_second": decodeTPS, "output_tokens_per_second_reason": nil,
					"goodput_per_second": 0.0, "goodput_per_second_reason": nil,
				},
				"output_block_intervals": map[string]any{"interval_count": 20, "request_count": 1, "min": 0, "p50": 10, "p95": 20, "p95_reason": nil, "max": 30, "reason": nil},
			},
			"requests": reqs,
		}},
	}
	raw, err := json.Marshal(doc)
	must(t, err)
	mustWriteFile(t, filepath.Join(dir, "studio.json"), raw, 0o600)
	return dir
}
