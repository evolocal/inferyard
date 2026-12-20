package matrix

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"inferyard/internal/bundles"
	_ "inferyard/internal/embedded"
	"inferyard/internal/platforms"
	rt "inferyard/internal/runtime"
)

func writeMinimalTestGGUF(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	writeStr := func(buf *bytes.Buffer, s string) {
		_ = binary.Write(buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	kvs := [][2]any{
		{"general.name", "Fake-Matrix-GGUF"},
		{"general.architecture", "llama"},
		{"general.file_type", uint32(0)},
		{"llama.context_length", uint32(8192)},
		{"llama.block_count", uint32(8)},
		{"tokenizer.chat_template", "{{ messages }}"},
	}
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(12))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	for _, kv := range kvs {
		writeStr(&buf, kv[0].(string))
		switch v := kv[1].(type) {
		case string:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			writeStr(&buf, v)
		case uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		}
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func buildFakeLlamaServer(t *testing.T, outBin string, answersPath string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		outBin += ".exe"
	}
	srcDir := t.TempDir()
	src := `package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func arg(names []string, def string) string {
	for i := 1; i < len(os.Args); i++ {
		for _, n := range names {
			if os.Args[i] == n && i+1 < len(os.Args) {
				return os.Args[i+1]
			}
		}
	}
	return def
}

func main() {
	for _, a := range os.Args[1:] {
		if a == "--version" {
			fmt.Println("version: 12232 (f702476)")
			return
		}
	}
	host := arg([]string{"--host"}, "127.0.0.1")
	port := arg([]string{"--port"}, "8080")
	model := arg([]string{"-m", "--model"}, "")
	alias := arg([]string{"--alias"}, strings.TrimSuffix(filepath.Base(model), filepath.Ext(model)))
	nCtx, _ := strconv.Atoi(arg([]string{"-c", "--ctx-size"}, "4096"))
	answers := map[string]string{}
	if raw, err := os.ReadFile(` + strconv.Quote(answersPath) + `); err == nil {
		_ = json.Unmarshal(raw, &answers)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(` + "`" + `{"status":"ok"}` + "`" + `))
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": alias, "object": "model"}}})
	})
	mux.HandleFunc("/props", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"build_info": "b12232-f702476", "total_slots": 1, "model_path": model,
			"chat_template": "{{ messages }}", "default_generation_settings": map[string]any{"n_ctx": nCtx},
		})
	})
	mux.HandleFunc("/slots", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": 0, "is_processing": false, "n_ctx": nCtx, "params": map[string]any{}}})
	})
	mux.HandleFunc("/apply-template", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		var parts []string
		if msgs, ok := body["messages"].([]any); ok {
			for _, m := range msgs {
				if mm, ok := m.(map[string]any); ok {
					parts = append(parts, fmt.Sprint(mm["content"]))
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"prompt": strings.Join(parts, "\n")})
	})
	mux.HandleFunc("/tokenize", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"tokens": []int{1, 2, 3, 4}})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		var parts []string
		if msgs, ok := body["messages"].([]any); ok {
			for _, m := range msgs {
				if mm, ok := m.(map[string]any); ok {
					parts = append(parts, fmt.Sprint(mm["content"]))
				}
			}
		}
		prompt := strings.TrimSpace(strings.Join(parts, "\n"))
		out := answers[prompt]
		if out == "" {
			if strings.Contains(strings.ToLower(prompt), "svg") || strings.Contains(prompt, "鹈鹕") {
				out = "<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 10 10\"><circle cx=\"5\" cy=\"5\" r=\"4\"/></svg>"
			} else {
				out = "WRONG_ANSWER"
			}
		}
		payload := map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": out}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 8, "completion_tokens": 16},
			"timings": map[string]any{"cache_n": 0, "prompt_n": 8, "prompt_ms": 20.0, "predicted_n": 16, "predicted_ms": 333.3, "predicted_per_second": 48.0},
		}
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			raw, _ := json.Marshal(payload)
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", raw)
			return
		}
		payload["choices"].([]any)[0].(map[string]any)["message"] = map[string]any{"role": "assistant", "content": out}
		_ = json.NewEncoder(w).Encode(payload)
	})
	_ = http.ListenAndServe(host+":"+port, mux)
}
`
	srcFile := filepath.Join(srcDir, "main.go")
	if err := os.WriteFile(srcFile, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(outBin), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", outBin, srcFile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake llama-server: %v\n%s", err, out)
	}
	return outBin
}

func TestMatrixNodeTrialExecutorEndToEndWithFakeServer(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	if runtime.GOOS == "windows" {
		t.Skip("live single run not supported on Windows")
	}
	tmp := t.TempDir()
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
	answersPath := writeJSONTestFile(t, filepath.Join(tmp, "answers.json"), answers)
	modelPath := writeMinimalTestGGUF(t, filepath.Join(tmp, "models", "fake.gguf"))
	engineBin := buildFakeLlamaServer(t, filepath.Join(tmp, "engines", "good", "llama-server"), answersPath)

	plan := map[string]any{
		"schema_version":   3,
		"run_id":           "mx-real-go",
		"node":             "go-ci",
		"expected_version": DefaultVersion,
		"suite":            "zh-svg-pelican",
		"reasoning_mode":   "off",
		"smoke":            map[string]any{"suite": "zh-smoke", "min_pass_rate": 0.5},
		"groups": []any{
			map[string]any{
				"id":            "pass-group",
				"engines":       []any{map[string]any{"name": "Good", "path": engineBin, "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": modelPath}},
				"context_sizes": []any{4096},
				"variants":      []any{map[string]any{"label": "base", "args": []any{"-fa", "on"}}},
				"min_speed_tps": 30,
			},
		},
	}
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), plan)
	outDir := filepath.Join(tmp, "matrix-out")

	exec := NewNodeTrialExecutor(filepath.Join(tmp, "node-state"))
	exec.HostLockPath = filepath.Join(tmp, "host.lock")
	exec.HostStatePath = filepath.Join(tmp, "host-state.json")
	exec.ReadyTimeout = 15 * time.Second
	if runtime.GOOS == "linux" {
		// Linux CI VMs often lack /sys/class/power_supply and cpufreq governor/epp,
		// so CreateCandidate records ac_online=true and "unknown" for missing fields.
		// Mirror those fallbacks in the live snapshot while keeping real
		// StaticPreflight process/listener/file/hostlock checks intact.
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

	code, summary, err := RunMatrix(context.Background(), planPath, outDir, MatrixDeps{
		Executor:       exec,
		ExportReport:   ExportVerifiedReport,
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
	})
	if err != nil {
		t.Fatalf("RunMatrix error: %v", err)
	}
	if code != ExitComplete || summary["status"] != "complete" {
		t.Fatalf("expected complete run, got code=%d summary=%+v", code, summary)
	}
	smokeRows := summary["smoke"].([]map[string]any)
	if len(smokeRows) != 1 || smokeRows[0]["status"] != "passed" || smokeRows[0]["passed"] != int64(24) || smokeRows[0]["total"] != int64(24) {
		t.Fatalf("unexpected smoke rows: %+v", smokeRows)
	}
	trialRow := summary["trials"].([]map[string]any)[0]
	if trialRow["status"] != "done" || trialRow["speed_metric"] != "decode_tokens_per_second" || trialRow["below_speed_floor"] != false {
		t.Fatalf("unexpected trial row: %+v", trialRow)
	}
	reportPath := asString(summary["studio_report"])
	if _, err := os.Stat(reportPath); err != nil {
		t.Fatalf("studio.json missing at %q: %v", reportPath, err)
	}
	for _, svc := range exec.Supervisor.services {
		if processIdentityMatches(svc.pid, svc.startTicks) {
			t.Fatalf("service pid=%d leaked after matrix run", svc.pid)
		}
	}
	if summary["platform"] != runtime.GOOS {
		t.Fatalf("platform mismatch: got %v want %s (PlatformName=%s)", summary["platform"], runtime.GOOS, platforms.PlatformName())
	}
	resumedCalls := 0
	code2, summary2, err := RunMatrix(context.Background(), planPath, outDir, MatrixDeps{
		Executor: TrialFunc(func(context.Context, string, map[string]any) (TrialOutcome, error) {
			resumedCalls++
			return TrialOutcome{}, fmt.Errorf("resume must not re-run terminal trials")
		}),
		ExportReport:   ExportVerifiedReport,
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
	})
	if err != nil || code2 != ExitComplete || summary2["status"] != "complete" || resumedCalls != 0 {
		t.Fatalf("unexpected idempotent resume: code=%d err=%v calls=%d", code2, err, resumedCalls)
	}
}

func TestSupervisorReopenStopsOwnedServer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("live single run not supported on Windows")
	}
	tmp := t.TempDir()
	answersPath := writeJSONTestFile(t, filepath.Join(tmp, "answers.json"), map[string]string{})
	modelPath := writeMinimalTestGGUF(t, filepath.Join(tmp, "models", "fake.gguf"))
	engineBin := buildFakeLlamaServer(t, filepath.Join(tmp, "engines", "good", "llama-server"), answersPath)
	stateDir := filepath.Join(tmp, "node-state")

	first := NewNodeTrialExecutor(stateDir)
	first.ReadyTimeout = 15 * time.Second
	if err := first.Open(); err != nil {
		t.Fatalf("first Open: %v", err)
	}
	defer first.Close()

	ep, err := first.Supervisor.StartAndWait(context.Background(), map[string]any{
		"engine_path":   engineBin,
		"engine_name":   "Good",
		"engine_family": "llama-cpp",
		"model_path":    modelPath,
		"model_name":    "M",
		"context_size":  4096,
	})
	if err != nil {
		t.Fatalf("StartAndWait: %v", err)
	}
	if !processIdentityMatches(ep.ServerPID, ep.StartTicks) {
		t.Fatalf("expected live server pid=%d ticks=%d before reopen", ep.ServerPID, ep.StartTicks)
	}

	reopened := NewNodeTrialExecutor(stateDir)
	reopened.ReadyTimeout = 15 * time.Second
	if err := reopened.Open(); err != nil {
		t.Fatalf("reopened Open: %v", err)
	}
	defer reopened.Close()

	svc, ok := reopened.Supervisor.services[ep.ServiceID]
	if !ok {
		t.Fatalf("expected service %q in reopened supervisor", ep.ServiceID)
	}
	if svc.pid != ep.ServerPID || svc.startTicks != ep.StartTicks || svc.port <= 0 {
		t.Fatalf("expected restored identity pid=%d ticks=%d port>0, got pid=%d ticks=%d port=%d",
			ep.ServerPID, ep.StartTicks, svc.pid, svc.startTicks, svc.port)
	}
	if svc.status != "stopped" {
		t.Fatalf("expected status=stopped after reopen cleanup, got %q", svc.status)
	}
	if processIdentityMatches(ep.ServerPID, ep.StartTicks) {
		t.Fatalf("server pid=%d still alive after reopen StopOwned", ep.ServerPID)
	}
}
