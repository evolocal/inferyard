package matrix

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	rt "inferyard/internal/runtime"
)

type fakeCSBatchSpec struct {
	ContextSize    int
	PromptTokens   int
	PromptMS       float64
	PredictedMS    float64
	PeakRSSByRun   []int64 // optional per-repeat service_rss bytes; empty -> omit service_rss
	ExtraStartup   []string
	StartupLog     string
	UnstableEnv    bool
	FailAfterRuns  int // optional: return HTTP 500 after N formal requests to produce incomplete batch
}

type fakeCSPrismServer struct {
	srv           *httptest.Server
	modelPath     string
	nCtx          int
	promptTokens  int
	promptMS      float64
	predictedMS   float64
	failAfterRuns int
	mu            sync.Mutex
	formalCount   int
	params        map[string]any
}

func newFakeCSPrismServer(t *testing.T, modelPath string, spec fakeCSBatchSpec) *fakeCSPrismServer {
	t.Helper()
	p := &fakeCSPrismServer{
		modelPath:     modelPath,
		nCtx:          spec.ContextSize,
		promptTokens:  spec.PromptTokens,
		promptMS:      spec.PromptMS,
		predictedMS:   spec.PredictedMS,
		failAfterRuns: spec.FailAfterRuns,
		params:        map[string]any{},
	}
	p.srv = httptest.NewServer(http.HandlerFunc(p.handle))
	t.Cleanup(p.srv.Close)
	return p
}

func (f *fakeCSPrismServer) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/health":
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	case "/slots":
		f.mu.Lock()
		cp := make(map[string]any, len(f.params))
		for k, v := range f.params {
			cp[k] = v
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id": 0, "is_processing": false, "params": cp, "n_ctx": f.nCtx,
		}})
	case "/props":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"build_info":                  evidence.PrismBuild,
			"total_slots":                 1,
			"default_generation_settings": map[string]any{"n_ctx": f.nCtx},
			"model_path":                  f.modelPath,
			"chat_template":               "fixture-template",
		})
	case "/apply-template":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		prompt := "probe-rendered"
		if len(csFirstMsg(body)) > 1000 {
			prompt = "formal-rendered"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"prompt": prompt})
	case "/tokenize":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := 1
		if asString(body["content"]) == "formal-rendered" {
			n = f.promptTokens
		}
		toks := make([]int, n)
		for i := range toks {
			toks[i] = i
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tokens": toks})
	case "/v1/chat/completions":
		f.handleChat(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeCSPrismServer) handleChat(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	formal := len(csFirstMsg(body)) > 1000
	f.mu.Lock()
	for k, v := range body {
		f.params[k] = v
	}
	if formal {
		f.formalCount++
		if f.failAfterRuns > 0 && f.formalCount > f.failAfterRuns {
			f.mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"simulated_failure"}`))
			return
		}
	}
	f.mu.Unlock()

	promptN := 1
	if formal {
		promptN = f.promptTokens
	}
	const outN = 256
	stream, _ := body["stream"].(bool)
	choice := map[string]any{"index": 0, "finish_reason": "length"}
	if stream {
		choice["delta"] = map[string]any{"content": "ok"}
	} else {
		choice["message"] = map[string]any{"role": "assistant", "content": "ok"}
	}
	resp := map[string]any{
		"choices": []map[string]any{choice},
		"usage":   map[string]any{"prompt_tokens": promptN, "completion_tokens": outN},
		"timings": map[string]any{
			"cache_n": 0, "prompt_n": promptN, "prompt_ms": f.promptMS,
			"predicted_n": outN, "predicted_ms": f.predictedMS,
		},
	}
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
		raw, _ := json.Marshal(resp)
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(raw))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func csFirstMsg(body map[string]any) string {
	msgs, ok := asSliceOfMaps(body["messages"])
	if !ok || len(msgs) == 0 {
		return ""
	}
	return asString(msgs[0]["content"])
}

func writeCSGGUF(t *testing.T, p string, ctxLen uint32) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	writeStr := func(buf *bytes.Buffer, s string) {
		_ = binary.Write(buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	kvs := [][2]any{
		{"general.name", "Fake-Speed-Model"},
		{"general.architecture", "llama"},
		{"llama.context_length", ctxLen},
		{"tokenizer.chat_template", "fixture-template"},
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

type rssOverrideSink struct {
	platforms.TrialSamplerSink
	rssBytes int64
}

func (s *rssOverrideSink) RecordSample(row map[string]any) error {
	if asString(row["metric_name"]) == "service_rss" && asString(row["phase"]) != "residual" {
		cp := make(map[string]any, len(row))
		for k, v := range row {
			cp[k] = v
		}
		if s.rssBytes > 0 {
			cp["value"] = s.rssBytes
			cp["missing_reason"] = nil
		} else {
			cp["value"] = nil
			cp["missing_reason"] = "unavailable"
		}
		return s.TrialSamplerSink.RecordSample(cp)
	}
	return s.TrialSamplerSink.RecordSample(row)
}

func createSealedContextSpeedBatch(t *testing.T, workDir string, spec fakeCSBatchSpec) string {
	t.Helper()
	if spec.ContextSize == 0 {
		spec.ContextSize = 65536
	}
	if spec.PromptTokens == 0 {
		spec.PromptTokens = 100
	}
	if spec.PromptMS == 0 {
		spec.PromptMS = 400.0
	}
	if spec.PredictedMS == 0 {
		spec.PredictedMS = 500.0
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if resolved, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
		workDir = resolved
	}
	rawBundle, err := bundles.BundleBytes(bundles.ContextSpeedBundleID)
	if err != nil {
		t.Fatalf("BundleBytes: %v", err)
	}
	bundlePath := filepath.Join(workDir, "zh-context-speed.json")
	if err := os.WriteFile(bundlePath, rawBundle, 0o644); err != nil {
		t.Fatal(err)
	}
	modelPath := writeCSGGUF(t, filepath.Join(workDir, "fixture-model.gguf"), uint32(spec.ContextSize))
	tmplPath := filepath.Join(workDir, "chat-template.jinja")
	if err := os.WriteFile(tmplPath, []byte("fixture-template"), 0o644); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(workDir, "llama-server")
	if err := os.WriteFile(binPath, []byte("synthetic-prism-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	shaOf := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(b)
		return hex.EncodeToString(h[:])
	}
	binSHA, tmplSHA := shaOf(binPath), shaOf(tmplPath)
	manifestPath := writeJSONTestFile(t, filepath.Join(workDir, "engine-sha256.json"), map[string]string{
		filepath.Base(binPath): binSHA,
	})

	srv := newFakeCSPrismServer(t, modelPath, spec)
	parsedURL, err := url.Parse(srv.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	startupArgs := []string{
		"--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0",
		"-m", modelPath, "--host", parsedURL.Hostname(), "--port", parsedURL.Port(),
		"-ngl", "0", "-t", "6", "-tb", "6",
		"-c", fmt.Sprintf("%d", spec.ContextSize), "-np", "1", "--reasoning", "off",
	}
	startupArgs = append(startupArgs, spec.ExtraStartup...)
	argsJSON, _ := json.Marshal(startupArgs)

	batchDir := filepath.Join(workDir, "batch")
	cfgPath := filepath.Join(workDir, "speed.toml")
	cfgTOML := fmt.Sprintf(`schema_version = 3
[device]
id = "LAB-LOCAL-001"
client_position = "same_host_native"
[model]
display_name = "synthetic-speed-model"
repo = "fixture/local"
revision = "fixture-v1"
packing = "Q4_K_M"
local_path = %q
template_path = %q
template_sha256 = %q
[engine]
adapter = "prism_llama_server_v1"
release = %q
backend = "cpu"
binary_path = %q
binary_sha256 = %q
runtime_library_manifest = %q
startup_args = %s
[endpoint]
url = %q
server_pid = %d
process_start_ticks = 67890
[bundle]
path = %q
version = %q
[conditions]
context_size = %d
threads = 6
threads_batch = 6
slots = 1
cache_policy = "disabled"
ac_online = true
profile = "balanced"
governor = "powersave"
epp = "balance_performance"
model_loaded = true
background_load = "synthetic"
[generation]
temperature = 0
top_p = 1
top_k = 1
min_p = 0
presence_penalty = 0
repeat_penalty = 1
seed = 0
seed_support = "supported"
reasoning_mode = "off"
max_tokens = 256
stop = []
[execution]
repeats = 1
concurrency = 1
warmup_count = 0
order = "fixed"
timeout_seconds = 3
[telemetry]
service_rss_required = false
[output]
root = %q
min_available_memory_bytes = 1073741824
min_disk_bytes = 5368709120
`, modelPath, tmplPath, tmplSHA, "prism-"+evidence.PrismBuild, binPath, binSHA, manifestPath,
		string(argsJSON), srv.srv.URL, os.Getpid(), bundlePath, config.ContextSpeedBundleVersion, spec.ContextSize, batchDir)
	if err := os.WriteFile(cfgPath, []byte(cfgTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	planDir := filepath.Join(workDir, "plan")
	if _, err := config.WriteContextSpeedPlan(config.ContextSpeedPlanOptions{
		ConfigPath: cfgPath,
		OutDir:     planDir,
	}); err != nil {
		t.Fatalf("WriteContextSpeedPlan: %v", err)
	}

	baseEnv := func(acOnline bool) map[string]any {
		return map[string]any{
			"platform": "Linux", "architecture": "x86_64", "kernel": "6.8.0-unit",
			"os_release": map[string]any{"ID": "unit", "VERSION_ID": "1"},
			"cpu_flags":  []any{"avx2"}, "scaling_driver": "acpi-cpufreq",
			"cpu_model": "synthetic", "logical_cpus": int64(4),
			"memory_total_bytes": int64(16) << 30, "mem_available_bytes": int64(8) << 30,
			"ac_online": acOnline, "profile": "balanced", "governor": "powersave", "epp": "balance_performance",
			"swap_pages": map[string]any{"pswpin": int64(0), "pswpout": int64(0)},
			"gpu":        map[string]any{"backend": "not_used", "reason": "cpu_only_scope"},
			"cpu_policies": map[string]any{
				"source":      "linux.sysfs.cpufreq.policy.v1",
				"online_cpus": []any{int64(0), int64(1), int64(2), int64(3)},
				"policies": []any{map[string]any{
					"policy_id":                     "policy0",
					"affected_cpus":                 []any{int64(0), int64(1), int64(2), int64(3)},
					"related_cpus":                  []any{int64(0), int64(1), int64(2), int64(3)},
					"scaling_driver":                "acpi-cpufreq",
					"scaling_governor":              "powersave",
					"energy_performance_preference": "balance_performance",
					"scaling_min_freq":              int64(2000000),
					"scaling_max_freq":              int64(4000000),
				}},
			},
		}
	}
	var runIdxMu sync.Mutex
	runIdx := 0

	lockDir := filepath.Join(workDir, "lock")
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	engineLogPath := ""
	if spec.StartupLog != "" {
		engineLogPath = filepath.Join(workDir, "engine.log")
		if err := os.WriteFile(engineLogPath, []byte(spec.StartupLog), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	res := rt.ExecuteBatchRun(context.Background(), rt.BatchRunOptions{
		PlanDir:       filepath.Join(planDir, "plan.json"),
		OutputRoot:    batchDir,
		LockPath:      filepath.Join(lockDir, "host.lock"),
		StatePath:     filepath.Join(lockDir, "host-state.json"),
		EngineLogPath: engineLogPath,
		PreflightFn: func(ctx context.Context, cfg map[string]any, _ rt.PreflightOptions) (rt.PreflightResult, error) {
			ep := asMap(cfg["endpoint"])
			pid, _ := strictInt64(ep["server_pid"])
			ticks, _ := strictInt64(ep["process_start_ticks"])
			model := asMap(cfg["model"])
			engine := asMap(cfg["engine"])
			tmplID, err := config.HashFile(ctx, asString(model["template_path"]), asString(model["template_sha256"]))
			if err != nil {
				return rt.PreflightResult{}, err
			}
			binID, err := config.HashFile(ctx, asString(engine["binary_path"]), asString(engine["binary_sha256"]))
			if err != nil {
				return rt.PreflightResult{}, err
			}
			envSnap := baseEnv(true)
			proc := map[string]any{"pid": pid, "start_ticks": ticks, "binary": "verified", "endpoint": "verified"}
			return rt.PreflightResult{
				Identity: map[string]any{
					"origin": srv.srv.URL, "process": proc, "environment": envSnap,
					"verification": "verified",
					"files": []any{
						map[string]any{"path": tmplID.Path, "sha256": tmplID.SHA256},
						map[string]any{"path": binID.Path, "sha256": binID.SHA256},
					},
				},
				Files: []config.FileIdentity{tmplID, binID}, Origin: srv.srv.URL,
				Process: proc, Environment: envSnap, RuntimeLibraryHashes: map[string]any{},
			}, nil
		},
		EnvironmentFn: func(_ context.Context) (map[string]any, error) {
			return baseEnv(true), nil
		},
		SamplerFactory: func(sink platforms.TrialSamplerSink, cfg map[string]any, startEnv map[string]any, _ bool) platforms.LiveSampler {
			runIdxMu.Lock()
			idx := runIdx
			runIdx++
			runIdxMu.Unlock()
			var rss int64
			if idx < len(spec.PeakRSSByRun) {
				rss = spec.PeakRSSByRun[idx]
			}
			wrappedSink := &rssOverrideSink{TrialSamplerSink: sink, rssBytes: rss}
			return platforms.NewResourceSampler(platforms.LiveSamplerOptions{
				Sink: wrappedSink, Config: cfg, StartEnvironment: startEnv,
				DisableGPU: true, DisableSensors: true,
				EnvironmentFn: func(_ context.Context, _ map[string]any) (map[string]any, error) {
					return baseEnv(!spec.UnstableEnv), nil
				},
			})
		},
	})
	if spec.FailAfterRuns == 0 && (res.ExitCode != 0 || res.Status != "finished") {
		t.Fatalf("createSealedContextSpeedBatch failed: %+v", res)
	}
	return batchDir
}
