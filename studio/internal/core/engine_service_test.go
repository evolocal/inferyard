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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "local-queue-helper" {
		runLocalQueueHelper(os.Args[2:])
		return
	}
	if os.Getenv("ENGINE_HELPER") == "1" {
		runEngineHelper(os.Args[1:])
		return
	}
	code := m.Run()
	cleanupStageBInferyardd()
	os.Exit(code)
}

func runEngineHelper(args []string) {
	ignoreHelperTermination()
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
	hangMs, _ := strconv.Atoi(os.Getenv("ENGINE_HELPER_HEALTH_HANG_MS"))
	signalFile := os.Getenv("ENGINE_HELPER_HEALTH_SIGNAL_FILE")
	var signalOnce sync.Once
	started := time.Now()
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if hangMs > 0 {
			if signalFile != "" {
				signalOnce.Do(func() { _ = os.WriteFile(signalFile, []byte("1"), 0o600) })
			}
			timer := time.NewTimer(time.Duration(hangMs) * time.Millisecond)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				return
			}
		}
		if os.Getenv("ENGINE_HELPER_NOREADY") == "1" || time.Since(started) < time.Duration(delay)*time.Millisecond {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		if body := os.Getenv("ENGINE_HELPER_HEALTH_BODY"); body != "" {
			_, _ = w.Write([]byte(body))
		}
	})
	mux.HandleFunc("/crash", func(w http.ResponseWriter, r *http.Request) {
		if msg := r.URL.Query().Get("msg"); msg != "" {
			_, _ = os.Stderr.WriteString(msg)
		}
		w.WriteHeader(http.StatusOK)
		go func() { time.Sleep(20 * time.Millisecond); os.Exit(137) }()
	})
	_ = http.ListenAndServe("127.0.0.1:"+strconv.Itoa(port), mux)
	os.Exit(1)
}

func writeTestV3Bundle(t *testing.T, path, bundleID string) {
	t.Helper()
	doc := map[string]any{
		"schema_version": 3,
		"bundle_id":      bundleID,
		"version":        "fixture-v1",
		"language":       "zh-CN",
		"license_note":   "Original synthetic test fixture.",
		"review_records": []any{},
		"answer_policy": map[string]any{
			"instruction_newlines":  "crlf_to_lf",
			"strip_line_edges":      true,
			"ignore_empty_lines":    true,
			"unicode_normalization": "none",
			"reasoning":             "separate_channel_excluded_content_unchanged",
		},
		"cases": []any{
			map[string]any{
				"case_id":          "instruction-01",
				"category":         "instruction",
				"prompt":           "只回答：北京",
				"reference_answer": "北京",
				"rules": map[string]any{
					"literal_contains":    []string{"北京"},
					"literal_forbidden":   []string{"上海"},
					"nonempty_line_count": 1,
				},
			},
		},
		"task_protocol": "quality",
	}
	raw, err := json.Marshal(doc)
	must(t, err)
	mustWriteFile(t, path, raw, 0o600)
}

func formatTOMLStringSlice(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = strconv.Quote(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

const legacyCandidateTOMLTemplate = `schema_version = 3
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
startup_args = %s
backend = "cpu"

[endpoint]
url = "http://127.0.0.1:%d"
server_pid = 12345
process_start_ticks = 67890

[bundle]
path = %q
version = "fixture-v1"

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
`

func writeLegacyCandidateConfig(t *testing.T, candidateDir, binaryPath string, startupArgs []string) {
	t.Helper()
	bundlePath := filepath.Join(candidateDir, "fixture-bundle.json")
	writeTestV3Bundle(t, bundlePath, "fixture-core")
	hash := strings.Repeat("a", 64)
	_, port := startupAddress(startupArgs)
	if port <= 0 {
		port = 8080
	}
	toml := fmt.Sprintf(legacyCandidateTOMLTemplate, hash, binaryPath, hash, formatTOMLStringSlice(startupArgs), port, bundlePath)
	mustWriteFile(t, filepath.Join(candidateDir, "candidate.toml"), []byte(toml), 0o600)
}

func engineWorkspace(t *testing.T, port int) (root, candidate string) {
	t.Helper()
	root = t.TempDir()
	candidate = filepath.Join(root, "candidates", "c1")
	binary, err := os.Executable()
	must(t, err)
	writeLegacyCandidateConfig(t, candidate, binary, []string{"--port", strconv.Itoa(port), "--host", "127.0.0.1"})
	return root, candidate
}

func engineService(t *testing.T, workspace string) *Service {
	t.Helper()
	return engineServiceCtx(t, t.Context(), workspace)
}

func engineServiceCtx(t *testing.T, ctx context.Context, workspace string) *Service {
	t.Helper()
	settings := filepath.Join(t.TempDir(), "settings.json")
	mustWriteFile(t, settings, []byte(`{"workspace_root": `+strconv.Quote(workspace)+`}`), 0o600)
	s, err := New(ctx, Options{SettingsPath: settings, EngineStartTimeout: 3 * time.Second})
	must(t, err)
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := s.Shutdown(c); err != nil {
			t.Error(err)
		}
	})
	return s
}

func pollEngine(t *testing.T, s *Service, want string) EngineState {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if state := s.Engine(); state.State == want {
			return state
		}
	}
	t.Fatalf("engine never reached %q, now %q", want, s.Engine().State)
	return EngineState{}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

func writeFakeEngineHelper(t *testing.T, dir string) string {
	t.Helper()
	mustMkdir(t, dir)
	helperBin, err := os.Executable()
	must(t, err)
	if runtime.GOOS == "windows" {
		dst := filepath.Join(dir, "llama-server.exe")
		in, err := os.Open(helperBin)
		must(t, err)
		defer func() { _ = in.Close() }()
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		must(t, err)
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		must(t, copyErr)
		must(t, closeErr)
		mustWriteFile(t, filepath.Join(dir, "runtime-receipt.json"), []byte(`{"schema_version":1,"engine_binary":"llama-server.exe"}`), 0o600)
		return dst
	}
	dst := filepath.Join(dir, "llama-server")
	mustWriteFile(t, dst, []byte("#!/bin/sh\nexec "+strconv.Quote(helperBin)+" \"$@\"\n"), 0o755)
	return dst
}

func requireSymlink(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		if runtime.GOOS == "windows" && (errors.Is(err, os.ErrPermission) || strings.Contains(strings.ToLower(err.Error()), "required privilege")) {
			t.Skipf("symlink privilege unavailable on windows: %v", err)
		}
		t.Fatal(err)
	}
}
