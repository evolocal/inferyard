package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/reporting"
)

type fakePrismServer struct {
	srv        *httptest.Server
	modelPath  string
	mu         sync.Mutex
	answers    map[string]string
	onChat     func(w http.ResponseWriter, r *http.Request, body map[string]any) bool
	onSlots    func()
	chatCount  int
	slotsBusy  bool
	promptToks int64
	compToks   int64
	ignoreEOS  bool
	maxTokens  int64
}

func newFakePrismServer(t *testing.T, modelPath string) *fakePrismServer {
	t.Helper()
	fp := &fakePrismServer{
		modelPath:  modelPath,
		answers:    map[string]string{},
		promptToks: 10,
		compToks:   4,
		maxTokens:  64,
	}
	fp.srv = httptest.NewServer(http.HandlerFunc(fp.handle))
	t.Cleanup(fp.srv.Close)
	return fp
}

func (f *fakePrismServer) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/props":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"build_info": evidence.PrismBuild, "total_slots": 1,
			"model_path": f.modelPath, "chat_template": "{{ messages }}",
			"default_generation_settings": map[string]any{"n_ctx": 4096},
		})
	case "/slots":
		f.mu.Lock()
		busy, maxTok, ign, slotsHook := f.slotsBusy, f.maxTokens, f.ignoreEOS, f.onSlots
		f.mu.Unlock()
		if slotsHook != nil {
			slotsHook()
		}
		_ = json.NewEncoder(w).Encode([]any{map[string]any{
			"id": 0, "is_processing": busy,
			"params": map[string]any{
				"seed": 42, "temperature": 0.0, "top_k": 40, "top_p": 1.0,
				"min_p": 0.0, "presence_penalty": 0.0, "repeat_penalty": 1.0,
				"max_tokens": maxTok, "ignore_eos": ign,
			},
		}})
	case "/apply-template":
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		prompt := "rendered"
		if msgs, ok := req["messages"].([]any); ok && len(msgs) > 0 {
			if m, ok := msgs[0].(map[string]any); ok {
				prompt = "rendered:" + asString(m["content"])
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"prompt": prompt})
	case "/tokenize":
		f.mu.Lock()
		n := int(f.promptToks)
		f.mu.Unlock()
		toks := make([]int, n)
		for i := range toks {
			toks[i] = i + 1
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tokens": toks})
	case "/v1/chat/completions":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.chatCount++
		hook, pt, ct, ansMap := f.onChat, f.promptToks, f.compToks, f.answers
		f.mu.Unlock()
		if hook != nil && hook(w, r, body) {
			return
		}
		prompt := ""
		if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
			if m, ok := msgs[0].(map[string]any); ok {
				prompt = asString(m["content"])
			}
		}
		answer := ansMap[prompt]
		if answer == "" {
			answer = "2米"
		}
		stream, _ := body["stream"].(bool)
		timings := map[string]any{"cache_n": 0, "prompt_n": pt, "prompt_ms": 10.0, "predicted_n": ct, "predicted_ms": 20.0}
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			chunks := []map[string]any{
				{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": answer}, "finish_reason": nil}}},
				{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "timings": timings},
				{"choices": []any{}, "usage": map[string]any{"prompt_tokens": pt, "completion_tokens": ct}},
			}
			for _, ch := range chunks {
				b, _ := json.Marshal(ch)
				_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
				if fl != nil {
					fl.Flush()
				}
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"index": 0, "message": map[string]any{"role": "assistant", "content": answer}, "finish_reason": "stop",
			}},
			"usage":   map[string]any{"prompt_tokens": pt, "completion_tokens": ct},
			"timings": timings,
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type prismTestEnv struct {
	dir, configPath, bundlePath, outDir, lockDir, modelPath, binPath, tmplPath string
	server                                                                     *fakePrismServer
	pid                                                                        int
	ticks                                                                      int64
}

func defaultAnswerPolicy() map[string]any {
	return map[string]any{
		"ignore_empty_lines": true, "instruction_newlines": "crlf_to_lf",
		"reasoning": "separate_channel_excluded_content_unchanged",
		"strip_line_edges": true, "unicode_normalization": "none",
	}
}

func setupPrismTestEnv(t *testing.T, warmupCount int64) *prismTestEnv {
	t.Helper()
	dir := t.TempDir()
	modelPath, _ := writeTempRegularFile(t, dir, "model.gguf", "gguf-data")
	binPath, binSHA := writeTempRegularFile(t, dir, "bin/llama-server", "#!/bin/sh\n")
	tmplPath, tmplSHA := writeTempRegularFile(t, dir, "chat.jinja", "{{ messages }}\n")

	srv := newFakePrismServer(t, modelPath)
	parsed, err := url.Parse(srv.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	ticks, err := platforms.ProcessStartTicks(pid)
	if err != nil || ticks <= 0 {
		ticks = 777001
	}

	bundleDoc := map[string]any{
		"schema_version": int64(3), "bundle_id": "test-prism-v3", "version": "3.1.0",
		"language": "zh-CN", "task_protocol": "quality", "license_note": "synthetic unit test bundle",
		"answer_policy": defaultAnswerPolicy(),
		"cases": []any{
			map[string]any{"case_id": "math-01", "category": "math", "prompt": "计算1+1米", "reference_answer": "2米", "rules": map[string]any{"expected": 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0}},
			map[string]any{"case_id": "math-02", "category": "math", "prompt": "计算2+2米", "reference_answer": "4米", "rules": map[string]any{"expected": 4, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0}},
		},
	}
	srv.answers["计算1+1米"] = "2米"
	srv.answers["计算2+2米"] = "4米"
	srv.answers["请回答北京"] = "北京"
	srv.answers["准备就绪"] = "准备就绪"

	bundleBytes, _ := canonicaljson.MarshalCompact(bundleDoc)
	bundlePath := filepath.Join(dir, "bundle.json")
	if err := os.WriteFile(bundlePath, bundleBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "runs")
	lockDir := filepath.Join(dir, "locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgDoc := map[string]any{
		"schema_version": int64(3),
		"device":         map[string]any{"id": "TEST-HOST-1", "client_position": "same_host_native"},
		"endpoint":       map[string]any{"url": srv.srv.URL, "server_pid": int64(pid), "process_start_ticks": ticks},
		"model": map[string]any{
			"display_name": "demo-prism", "repo": "test/demo", "revision": "v1", "packing": "Q4_K_M",
			"local_path": modelPath, "template_path": tmplPath, "template_sha256": tmplSHA,
		},
		"engine": map[string]any{
			"adapter": adapters.PrismAdapterID, "release": "prism-" + evidence.PrismBuild,
			"backend": "cpu", "binary_path": binPath, "binary_sha256": binSHA,
			"startup_args": []any{
				"-m", modelPath, "--host", parsed.Hostname(), "--port", parsed.Port(),
				"-ngl", "0", "-t", "4", "-tb", "8", "--reasoning", "off",
				"--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0",
			},
		},
		"conditions": map[string]any{
			"context_size": int64(4096), "threads": int64(4), "threads_batch": int64(8),
			"slots": int64(1), "cache_policy": "disabled", "model_loaded": true,
			"ac_online": true, "profile": "balanced", "governor": "powersave",
			"epp": "balance_performance", "background_load": "synthetic",
		},
		"generation": map[string]any{
			"seed": int64(42), "seed_support": "supported", "temperature": 0.0,
			"top_k": int64(40), "top_p": 1.0, "min_p": 0.0, "presence_penalty": 0.0,
			"repeat_penalty": 1.0, "max_tokens": int64(64), "reasoning_mode": "off", "stop": []any{},
		},
		"execution": map[string]any{
			"concurrency": int64(1), "repeats": int64(1), "order": "fixed",
			"timeout_seconds": int64(30), "warmup_count": warmupCount,
			"warmup_prompt": "准备就绪", "probe_prompt": "请回答北京", "idle_wait_seconds": int64(5),
		},
		"telemetry": map[string]any{
			"interval_ms": int64(50), "baseline_seconds": int64(0),
			"system_memory_required": true, "service_rss_required": false, "window_definition": "v1",
		},
		"evidence": map[string]any{"parameter_evidence": []any{}, "service_evidence": []any{}},
		"output":   map[string]any{"root": outDir, "min_disk_bytes": int64(5 * 1024 * 1024 * 1024), "min_available_memory_bytes": int64(1024 * 1024 * 1024)},
		"bundle":   map[string]any{"path": bundlePath, "version": "3.1.0"},
	}
	cfgBytes, _ := canonicaljson.MarshalCompact(cfgDoc)
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	return &prismTestEnv{
		dir: dir, configPath: cfgPath, bundlePath: bundlePath, outDir: outDir,
		lockDir: lockDir, modelPath: modelPath, binPath: binPath, tmplPath: tmplPath,
		server: srv, pid: pid, ticks: ticks,
	}
}

func (e *prismTestEnv) mockPreflight() PreflightFunc {
	return func(_ context.Context, cfg map[string]any, _ PreflightOptions) (PreflightResult, error) {
		ep := asMap(cfg["endpoint"])
		origin := asString(ep["url"])
		pid, _ := strictInt64(ep["server_pid"])
		ticks, _ := strictInt64(ep["process_start_ticks"])
		env := map[string]any{
			"platform": "Linux", "ac_online": true, "profile": "balanced",
			"governor": "powersave", "epp": "balance_performance",
			"mem_available_bytes": int64(8 * 1024 * 1024 * 1024),
		}
		proc := map[string]any{"pid": pid, "start_ticks": ticks, "binary": "verified", "endpoint": "verified"}
		return PreflightResult{
			Identity: map[string]any{"origin": origin, "process": proc, "environment": env, "verification": "verified"},
			Origin:   origin, Process: proc, Environment: env, RuntimeLibraryHashes: map[string]any{},
		}, nil
	}
}

func mockEnvSnapshot(_ context.Context) (map[string]any, error) {
	return map[string]any{
		"platform": "Linux", "ac_online": true, "profile": "balanced",
		"governor": "powersave", "epp": "balance_performance",
		"mem_available_bytes": int64(8 * 1024 * 1024 * 1024),
	}, nil
}

func mockMemorySampler(sink platforms.TrialSamplerSink, cfg map[string]any, startEnv map[string]any, _ bool) platforms.LiveSampler {
	return platforms.NewMemorySampler(platforms.LiveSamplerOptions{
		Sink: sink, Config: cfg, StartEnvironment: startEnv,
		DisableGPU: true, DisableSensors: true,
		EnvironmentFn: func(_ context.Context, _ map[string]any) (map[string]any, error) {
			return mockEnvSnapshot(context.Background())
		},
	})
}

func writeTestBatchPlanFromEnv(t *testing.T, env *prismTestEnv, repeatsA int64, twoWorkloads bool, wallSeconds ...float64) string {
	t.Helper()
	srcDir := t.TempDir()
	cfgRaw, err := os.ReadFile(env.configPath)
	if err != nil {
		t.Fatal(err)
	}
	bndRaw, err := os.ReadFile(env.bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	bdoc, err := bundles.ValidateBundleBytes(bndRaw)
	if err != nil {
		t.Fatal(err)
	}
	if _, hasRev := bdoc["review_records"]; !hasRev {
		if ch, err := bundles.ContentHash(bdoc); err == nil {
			bdoc["review_records"] = []any{
				map[string]any{"reviewer": "test", "reviewed_at": "2026-12-20", "content_sha256": ch, "conclusion": "approved"},
			}
			bndRaw, _ = canonicaljson.MarshalCompact(bdoc)
		}
	}
	if parsedCfg, err := canonicaljson.ParseStrict(cfgRaw); err == nil {
		if cfgMap, ok := parsedCfg.(map[string]any); ok {
			asMap(cfgMap["bundle"])["path"] = "bundle.json"
			cfgRaw, _ = canonicaljson.MarshalCompact(cfgMap)
		}
	}
	_ = os.WriteFile(filepath.Join(srcDir, "config.json"), cfgRaw, 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "bundle.json"), bndRaw, 0o644)
	cfgSHA := evidence.SHA256Bytes(cfgRaw)
	bndSHA := evidence.SHA256Bytes(bndRaw)
	caseIDs := []any{"math-01", "math-02"}
	maxWall := any(int64(5000))
	overhead := int64(60)
	if len(wallSeconds) > 0 && wallSeconds[0] > 0 {
		maxWall = wallSeconds[0]
		overhead = 5
		caseIDs = []any{"math-01"}
	}
	workloads := []any{
		map[string]any{
			"workload_id": "wl-a", "purpose": "quality",
			"config": map[string]any{"path": "config.json", "sha256": cfgSHA},
			"bundle": map[string]any{"path": "bundle.json", "sha256": bndSHA},
			"protocol": map[string]any{"kind": "fixed", "case_ids": caseIDs},
			"repeats": repeatsA, "timeout_seconds": int64(30),
			"overhead_budget_seconds": overhead, "input_target_tokens": nil, "output_budget_tokens": int64(64),
		},
	}
	if twoWorkloads {
		workloads = append(workloads, map[string]any{
			"workload_id": "wl-b", "purpose": "quality",
			"config": map[string]any{"path": "config.json", "sha256": cfgSHA},
			"bundle": map[string]any{"path": "bundle.json", "sha256": bndSHA},
			"protocol": map[string]any{"kind": "fixed", "case_ids": caseIDs},
			"repeats": int64(1), "timeout_seconds": int64(30),
			"overhead_budget_seconds": overhead, "input_target_tokens": nil, "output_budget_tokens": int64(64),
		})
	}
	exp := map[string]any{
		"schema_version": int64(3), "experiment_id": "exp-w4a-batch", "name": "W4a Batch Test",
		"definition_versions": map[string]any{"measurement": "phase2.v1", "scoring": "phase2.v3", "comparison": "phase2.v1"},
		"execution":           map[string]any{"concurrency": int64(1), "automatic_retries": int64(0), "order": "fixed", "seed": nil, "service_transition": "operator_verified"},
		"comparison":          map[string]any{"mode": "model", "factor": nil},
		"budget":              map[string]any{"max_requests": int64(50), "max_wall_seconds": maxWall, "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
		"workloads":           workloads,
	}
	expBytes, _ := canonicaljson.MarshalCompact(exp)
	expPath := filepath.Join(srcDir, "experiment.json")
	_ = os.WriteFile(expPath, expBytes, 0o644)
	planDir := filepath.Join(t.TempDir(), "frozen-plan")
	if _, err := config.WritePlan(expPath, planDir, ""); err != nil {
		t.Fatalf("WritePlan: %v", err)
	}
	return planDir
}

func verifyRunDir(t *testing.T, runDir string, checkStudioReport bool) *analysis.TrialData {
	t.Helper()
	reasons, err := evidence.VerifyManifest(runDir)
	if err != nil || len(reasons) != 0 {
		t.Fatalf("VerifyManifest(%s) err=%v reasons=%v", runDir, err, reasons)
	}
	td, err := analysis.ReadTrial(runDir, analysis.ReadTrialOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("ReadTrial(%s): %v", runDir, err)
	}
	if checkStudioReport {
		repDir := filepath.Join(t.TempDir(), "studio-report")
		if _, err := reporting.WriteStudioReportContext(context.Background(), []string{runDir}, repDir); err != nil {
			t.Fatalf("WriteStudioReportContext(%s): %v", runDir, err)
		}
		if _, err := os.Stat(filepath.Join(repDir, "studio.json")); err != nil {
			t.Fatalf("studio.json missing: %v", err)
		}
	}
	if ver, err := analysis.VerifyRun(runDir); err != nil || ver.ExitCode != 0 || ver.Status != "verified" {
		t.Fatalf("VerifyRun(%s) err=%v res=%#v", runDir, err, ver)
	}
	return td
}

type localLlamaOpts struct {
	bundleID    string
	version     string
	cases       []any
	warmupCount int64
	maxTokens   int64
	onRequest   func()
	onMetrics   func()
	onChat      func(w http.ResponseWriter, r *http.Request, body map[string]any) bool
}

type localLlamaTestEnv struct {
	cfgPath string
	cfgDoc  map[string]any
	lockDir string
	svcDoc  map[string]any
	runOpts func() SingleRunOptions
}

func setupLocalLlamaTestEnv(t *testing.T, opt localLlamaOpts) localLlamaTestEnv {
	t.Helper()
	if _, _, err := config.CheckFamilyPlatform("llama-cpp"); err != nil {
		t.Skipf("platform does not support local llama-cpp: %v", err)
	}
	workDir, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exePath, exeSHA := writeTempRegularFile(t, workDir, "llama-server", "#!/bin/sh\necho local\n")
	modelPath, _ := writeTempRegularFile(t, workDir, "model.gguf", "gguf-local")
	tmplPath, tmplSHA := writeTempRegularFile(t, workDir, "chat.jinja", "{{ messages }}\n")
	served := "demo-local-llama"
	if opt.bundleID == "" {
		opt.bundleID = "local-test-v3"
	}
	if opt.version == "" {
		opt.version = "3.1.0"
	}
	if opt.maxTokens <= 0 {
		opt.maxTokens = 64
	}
	if len(opt.cases) == 0 {
		opt.cases = []any{map[string]any{
			"case_id": "math-01", "category": "math", "prompt": "计算1+1米", "reference_answer": "2米",
			"rules": map[string]any{"expected": 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0},
		}}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opt.onRequest != nil {
			opt.onRequest()
		}
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": served}}})
		case "/props":
			_ = json.NewEncoder(w).Encode(map[string]any{"build_info": "b13171-deadbeef"})
		case "/metrics":
			if opt.onMetrics != nil {
				opt.onMetrics()
			}
			_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if opt.onChat != nil && opt.onChat(w, r, body) {
				return
			}
			if stream, _ := body["stream"].(bool); !stream {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "2米"}, "finish_reason": "stop"}},
					"usage":   map[string]any{"prompt_tokens": 8, "completion_tokens": 2},
				})
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			for _, c := range []string{
				`{"choices":[{"index":0,"delta":{"content":"2米"},"finish_reason":null}]}`,
				`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"timings":{"cache_n":0,"prompt_n":8,"prompt_ms":5.0,"predicted_n":2,"predicted_ms":10.0}}`,
				`{"choices":[],"usage":{"prompt_tokens":8,"completion_tokens":2}}`,
			} {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
				if fl != nil {
					fl.Flush()
				}
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	parsed, _ := url.Parse(srv.URL)
	portInt, _ := strconv.Atoi(parsed.Port())
	sys := platforms.PlatformName()
	const fakePID = 55501
	const fakeTicks int64 = 555001

	runtimeDoc, _, err := config.FreezeInstallation(context.Background(), map[string]any{
		"schema_version": int64(3), "definition": "local-engine-installation.v1",
		"family": "llama-cpp", "executable": exePath, "working_directory": workDir, "environment": map[string]any{},
	})
	if err != nil {
		t.Fatalf("FreezeInstallation: %v", err)
	}
	instBytes, _ := canonicaljson.MarshalCompact(runtimeDoc)
	instPath := filepath.Join(workDir, "installation.json")
	_ = os.WriteFile(instPath, instBytes, 0o644)
	instSHA := evidence.SHA256Bytes(instBytes)

	startupArgs := []string{"-m", modelPath, "-c", "4096", "--host", parsed.Hostname(), "--port", parsed.Port()}
	listenerSrc, listenerID := formatLocalListenerIdentity(sys, "llama-cpp", parsed.Hostname(), portInt, fakePID, fmt.Sprintf("tcp://%s:%d/pid:%d", parsed.Hostname(), portInt, fakePID))
	dev, ino, _ := platforms.FileDeviceInode(modelPath)
	svcDoc := map[string]any{
		"pid": int64(fakePID), "start_ticks": fakeTicks,
		"origin": srv.URL, "address": parsed.Hostname(), "port": int64(portInt),
		"executable_sha256": exeSHA, "argv_sha256": engines.CanonicalArgvSHA256(append([]string{exePath}, startupArgs...)),
		"cwd_sha256": engines.CanonicalPathSHA256(workDir), "listener_inode": nil,
		"listener_identity": listenerID, "listener_source": listenerSrc,
		"model_binding": map[string]any{
			"engine": "llama-cpp", "path": modelPath, "device": int64(dev), "inode": int64(ino), "source": "verified_startup_file_identity",
		},
		"workers": []any{},
	}
	bindBytes, _ := canonicaljson.MarshalCompact(map[string]any{
		"schema_version": int64(3), "definition": "local-engine-binding.v1",
		"installation_sha256": instSHA, "service": svcDoc,
	})
	bindPath := filepath.Join(workDir, "binding.json")
	_ = os.WriteFile(bindPath, bindBytes, 0o644)

	bBytes, _ := canonicaljson.MarshalCompact(map[string]any{
		"schema_version": int64(3), "bundle_id": opt.bundleID, "version": opt.version,
		"language": "zh-CN", "task_protocol": "quality", "license_note": "synthetic",
		"answer_policy": defaultAnswerPolicy(), "cases": opt.cases,
	})
	bundlePath := filepath.Join(workDir, "bundle.json")
	_ = os.WriteFile(bundlePath, bBytes, 0o644)

	lockDir := filepath.Join(workDir, "locks")
	_ = os.MkdirAll(lockDir, 0o700)
	startupAny := make([]any, len(startupArgs))
	for i, a := range startupArgs {
		startupAny[i] = a
	}
	cfgDoc := map[string]any{
		"schema_version": int64(3), "definition": evidence.LocalConfigDefinition,
		"device": map[string]any{"id": "LOCAL-1", "client_position": "same_host_native"},
		"endpoint": map[string]any{
			"url": srv.URL, "server_pid": int64(fakePID), "process_start_ticks": fakeTicks,
			"binding_path": bindPath, "binding_sha256": evidence.SHA256Bytes(bindBytes),
		},
		"model": map[string]any{
			"kind": "gguf", "display_name": served, "repo": "local/demo", "revision": "v1",
			"packing": "Q4_K_M", "local_path": modelPath, "template_path": tmplPath, "template_sha256": tmplSHA,
		},
		"engine": map[string]any{
			"adapter": adapters.LocalOpenAIAdapterID, "family": "llama-cpp", "served_model": served,
			"backend": "cpu", "installation_path": instPath, "installation_sha256": instSHA,
			"working_directory": workDir, "environment": map[string]any{}, "startup_args": startupAny,
		},
		"conditions": map[string]any{
			"context_size": int64(4096), "cache_policy": "unknown", "model_loaded": true,
			"ac_online": true, "profile": "balanced", "governor": "powersave",
			"epp": "balance_performance", "background_load": "synthetic",
		},
		"generation": map[string]any{"temperature": 0.0, "max_tokens": opt.maxTokens, "reasoning_mode": "off"},
		"execution": map[string]any{
			"concurrency": int64(1), "repeats": int64(1), "order": "fixed",
			"timeout_seconds": int64(30), "warmup_count": opt.warmupCount,
			"warmup_prompt": "准备就绪", "probe_prompt": "请回答北京", "idle_wait_seconds": int64(5),
		},
		"telemetry": map[string]any{
			"interval_ms": int64(50), "baseline_seconds": int64(0),
			"system_memory_required": true, "service_rss_required": false, "window_definition": "v1",
		},
		"safety":   map[string]any{"interval_seconds": float64(5), "check_environment": false},
		"evidence": map[string]any{"parameter_evidence": []any{}, "service_evidence": []any{}},
		"output":   map[string]any{"root": filepath.Join(workDir, "runs"), "min_disk_bytes": int64(5 * 1024 * 1024 * 1024), "min_available_memory_bytes": int64(1024 * 1024 * 1024)},
		"bundle":   map[string]any{"path": bundlePath, "version": opt.version},
	}
	cfgBytes, _ := canonicaljson.MarshalCompact(cfgDoc)
	cfgPath := filepath.Join(workDir, "local-config.json")
	_ = os.WriteFile(cfgPath, cfgBytes, 0o644)

	return localLlamaTestEnv{
		cfgPath: cfgPath, cfgDoc: cfgDoc, lockDir: lockDir, svcDoc: svcDoc,
		runOpts: func() SingleRunOptions {
			return SingleRunOptions{
				ConfigPath: cfgPath,
				LockPath:   filepath.Join(lockDir, hostlock.LockFileName),
				StatePath:  filepath.Join(lockDir, hostlock.StateFileName),
				PreflightFn: func(ctx context.Context, cfg map[string]any, opts PreflightOptions) (PreflightResult, error) {
					opts.PlatformSystem = sys
					opts.ProcessStartTicks = func(int) (int64, error) { return fakeTicks, nil }
					opts.InspectLiveProcess = func(int) (platforms.LiveProcessSnapshot, error) {
						return platforms.LiveProcessSnapshot{
							PID: fakePID, StartTicks: fakeTicks, Executable: exePath,
							Argv: append([]string{exePath}, startupArgs...), CWD: workDir, SameUser: true,
						}, nil
					}
					opts.VerifyListener = func(h string, p, rp int, _ bool) (int, string, error) {
						return rp, fmt.Sprintf("tcp://%s:%d/pid:%d", h, p, rp), nil
					}
					opts.ObserveWorkers = func(int) ([]map[string]any, error) { return []map[string]any{}, nil }
					opts.EnvironmentFn = func(ctx context.Context, _ map[string]any) (map[string]any, error) { return mockEnvSnapshot(ctx) }
					opts.DiskFreeFn = func(string) (int64, error) { return 20 * 1024 * 1024 * 1024, nil }
					return StaticPreflight(ctx, cfg, opts)
				},
				AdapterFactory: func(_ map[string]any, opts adapters.Options) (adapters.Adapter, error) {
					opts.BindingVerifier = func(context.Context, map[string]any) (map[string]any, error) { return svcDoc, nil }
					opts.StartTicks = func(int) (int64, error) { return fakeTicks, nil }
					return adapters.NewLocalEngineAdapter(opts.Origin, opts)
				},
				SamplerFactory:      mockMemorySampler,
				EnvironmentFn:       mockEnvSnapshot,
				ProcessStartTicksFn: func(int) (int64, error) { return fakeTicks, nil },
			}
		},
	}
}

func openMinimalTestJournal(t *testing.T, root, runID, adapterID string, cases []any) *evidence.TrialJournal {
	t.Helper()
	if root == "" {
		root = t.TempDir()
	}
	if adapterID == "" {
		adapterID = adapters.PrismAdapterID
	}
	if len(cases) == 0 {
		cases = []any{map[string]any{"case_id": "c1"}}
	}
	var cids []string
	for _, raw := range cases {
		if m, ok := raw.(map[string]any); ok {
			cids = append(cids, asString(m["case_id"]))
		}
	}
	h := strings.Repeat("a", 64)
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true, OutputRoot: root, RunID: runID,
		RunMeta: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "experiment_id": "exp",
			"trial_id": "t1", "kind": "run", "execution_mode": "single", "origin": "measured",
		},
		Plan:      map[string]any{"schema_version": evidence.SchemaVersion, "plan_sha256": h, "experiment": map[string]any{"experiment_id": "exp"}},
		Selection: map[string]any{"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": "t1", "case_ids": cids, "scorer_sha256": h},
		Config: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"engine":         map[string]any{"adapter": adapterID, "served_model": "m"},
			"model":          map[string]any{"display_name": "m"},
			"generation":     map[string]any{"max_tokens": int64(16), "temperature": 0.0},
			"execution":      map[string]any{"idle_wait_seconds": 1.0, "request_timeout_seconds": 5.0},
		},
		Bundle: map[string]any{"schema_version": evidence.SchemaVersion, "cases": cases},
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j
}

func buildRuntimeOSOpsCase(t *testing.T, id, alias string, maxTurns int) map[string]any {
	t.Helper()
	caseIDs := map[string]string{"windows": "win-01", "linux": "linux-01", "macos": "macos-01"}
	cid := caseIDs[alias]
	if cid == "" {
		cid = alias
	}
	raw, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-os-ops.json")
	if err != nil {
		t.Fatalf("read zh-os-ops.json: %v", err)
	}
	var doc struct {
		Cases []map[string]any `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal zh-os-ops.json: %v", err)
	}
	for _, c := range doc.Cases {
		if c["case_id"] == cid {
			if id != "" {
				c["case_id"] = id
			}
			if rules, ok := c["rules"].(map[string]any); ok {
				rules["max_turns"] = maxTurns
				if cid == "linux-01" && id != "" {
					if st, ok := rules["initial_state"].(map[string]any); ok {
						if files, ok := st["files"].(map[string]any); ok {
							files["/var/log/evoworker/stale.tmp"] = map[string]any{"content": "stale\n", "mode": "0644", "owner": "root"}
						}
					}
				}
			}
			return c
		}
	}
	t.Fatalf("case %q not found in zh-os-ops.json", cid)
	return nil
}

// stubAdapter provides safe no-op defaults for every adapters.Adapter method in unit tests.
type stubAdapter struct {
	last *adapters.ResponseState
	idle bool
}

func (s *stubAdapter) AdapterID() string                                        { return adapters.LocalOpenAIAdapterID }
func (s *stubAdapter) Origin() string                                           { return "http://127.0.0.1:8080" }
func (s *stubAdapter) IdleSource() string                                       { return "/slots:is_processing" }
func (s *stubAdapter) ObservationMode() string                                  { return "idle" }
func (s *stubAdapter) LocalProfile() bool                                       { return false }
func (s *stubAdapter) HaltOnFailed() bool                                       { return false }
func (s *stubAdapter) QueueReady() bool                                         { return false }
func (s *stubAdapter) NativeUncertain() bool                                    { return false }
func (s *stubAdapter) Redactor() *redaction.Redactor                            { return nil }
func (s *stubAdapter) LastState() *adapters.ResponseState                       { return s.last }
func (s *stubAdapter) CapabilityEvidence() map[string]any                       { return nil }
func (s *stubAdapter) TemplateIdentity() map[string]any                         { return nil }
func (s *stubAdapter) SetCaptureArrivals(bool)                                  {}
func (s *stubAdapter) SetCacheProtocol(string)                                  {}
func (s *stubAdapter) SeedVerifiedBinding(map[string]any, map[string]any)       {}
func (s *stubAdapter) VerifyService(context.Context, time.Duration) error       { return nil }
func (s *stubAdapter) PrepareRequest(body map[string]any) (map[string]any, error) { return body, nil }
func (s *stubAdapter) VerifyProperties(context.Context, map[string]any) (map[string]any, error) {
	return nil, nil
}
func (s *stubAdapter) TokenBudget(context.Context, map[string]any, string) (map[string]any, error) {
	return nil, nil
}
func (s *stubAdapter) TokenBudgets(context.Context, map[string]any, []string) ([]map[string]any, error) {
	return nil, nil
}
func (s *stubAdapter) VerifyEffective(context.Context, map[string]any, *int64, *adapters.ResponseState) (map[string]any, error) {
	return nil, nil
}
func (s *stubAdapter) RequestBody(cfg map[string]any, _ string, stream bool) map[string]any {
	return map[string]any{
		"model":      asString(asMap(cfg["engine"])["served_model"]),
		"stream":     stream,
		"generation": cfg["generation"],
	}
}
func (s *stubAdapter) Generate(context.Context, map[string]any, time.Duration, adapters.EmitFunc, adapters.BeforeSendFunc) (map[string]any, error) {
	return nil, nil
}
func (s *stubAdapter) WaitIdle(context.Context, time.Duration, adapters.ObserveFunc) (bool, error) {
	return s.idle, nil
}
func (s *stubAdapter) WaitReady(context.Context, time.Duration, adapters.ObserveFunc) (bool, error) {
	return s.idle, nil
}
func (s *stubAdapter) Close() error { return nil }
