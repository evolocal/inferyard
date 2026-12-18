package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
)

func TestSafetyGuardReusesStartupEnvConstants(t *testing.T) {
	dir := t.TempDir()
	journal := openSafetyTestJournal(t, "safety-envconsts")
	cfg := map[string]any{
		"conditions": map[string]any{
			"ac_online": true, "governor": "powersave",
			"profile": "balanced", "epp": "balance_performance",
		},
		"output": map[string]any{"min_disk_bytes": int64(1), "min_available_memory_bytes": int64(1)},
	}
	startEnv := map[string]any{
		"platform":            "Linux",
		"ac_online":           true,
		"governor":            "powersave",
		"profile":             "balanced",
		"epp":                 "balance_performance",
		"cpu_count":           int64(16),
		"cpu_model":           "synthetic-cpu",
		"mem_total_bytes":     int64(64 * 1024 * 1024 * 1024),
		"mem_available_bytes": int64(32 * 1024 * 1024 * 1024),
	}

	var receivedConsts []map[string]any
	sg := NewSafetyGuard(cfg, journal, SafetyOptions{
		Policy:           map[string]any{"check_environment": true},
		StartEnvironment: startEnv,
		DiskPath:         dir,
		DiskFreeFn:       func(string) (int64, error) { return 10 * 1024 * 1024 * 1024, nil },
		EnvironmentWithConst: func(_ context.Context, consts map[string]any) (map[string]any, error) {
			receivedConsts = append(receivedConsts, consts)
			return map[string]any{
				"platform":            "Linux",
				"ac_online":           true,
				"governor":            "powersave",
				"profile":             "balanced",
				"epp":                 "balance_performance",
				"mem_available_bytes": int64(32 * 1024 * 1024 * 1024),
			}, nil
		},
	})

	for i := 0; i < 3; i++ {
		if err := sg.Check(context.Background(), "boundary"); err != nil {
			t.Fatalf("Check #%d: %v", i, err)
		}
	}
	if len(receivedConsts) != 3 {
		t.Fatalf("EnvironmentWithConst called %d times, want 3", len(receivedConsts))
	}
	for i, c := range receivedConsts {
		if c == nil || c["cpu_model"] != "synthetic-cpu" {
			t.Fatalf("call %d did not reuse startup envConsts: %+v", i, c)
		}
	}
}

func TestStaticPreflightParallelIOAndDeterministicErrors(t *testing.T) {
	cfg, opts, _ := makeNonLocalPreflightFixture(t)
	cfg["engine"].(map[string]any)["backend"] = "cuda"

	// Synchronization barrier across all 4 independent StaticPreflight branches:
	// proc/asset binding, environment snapshot, disk free, and backend GPU probe.
	// If any of these ran sequentially, waiting on the barrier would time out.
	var arrived atomic.Int32
	allArrived := make(chan struct{})
	barrier := func(name string) error {
		if arrived.Add(1) == 4 {
			close(allArrived)
		}
		select {
		case <-allArrived:
			return nil
		case <-time.After(3 * time.Second):
			return fmt.Errorf("static preflight branch %s did not run concurrently (arrived=%d/4)", name, arrived.Load())
		}
	}

	origInspect := opts.InspectLiveProcess
	opts.InspectLiveProcess = func(pid int) (platforms.LiveProcessSnapshot, error) {
		if err := barrier("inspect_live_process"); err != nil {
			return platforms.LiveProcessSnapshot{}, err
		}
		return origInspect(pid)
	}
	origEnv := opts.EnvironmentFn
	opts.EnvironmentFn = func(ctx context.Context, consts map[string]any) (map[string]any, error) {
		if err := barrier("environment"); err != nil {
			return nil, err
		}
		return origEnv(ctx, consts)
	}
	origDisk := opts.DiskFreeFn
	opts.DiskFreeFn = func(path string) (int64, error) {
		if err := barrier("disk_free"); err != nil {
			return 0, err
		}
		return origDisk(path)
	}
	opts.BackendGPUFn = func(_ context.Context, _, _ string) (map[string]any, error) {
		if err := barrier("backend_gpu"); err != nil {
			return nil, err
		}
		return map[string]any{"gpu_probe_marker": "cuda-ok"}, nil
	}

	res, err := StaticPreflight(context.Background(), cfg, opts)
	if err != nil {
		t.Fatalf("parallel StaticPreflight failed: %v", err)
	}
	if res.Environment["gpu_probe_marker"] != "cuda-ok" {
		t.Fatalf("expected merged GPU probe field, got env=%+v", res.Environment)
	}

	// Verify deterministic error precedence: procErr beats envErr/gpuErr/diskErr.
	cfg2, opts2, _ := makeNonLocalPreflightFixture(t)
	cfg2["engine"].(map[string]any)["backend"] = "cuda"
	opts2.InspectLiveProcess = func(int) (platforms.LiveProcessSnapshot, error) {
		return platforms.LiveProcessSnapshot{}, &evidence.PreflightError{Code: "proc_first"}
	}
	opts2.EnvironmentFn = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, &evidence.PreflightError{Code: "env_second"}
	}
	opts2.BackendGPUFn = func(context.Context, string, string) (map[string]any, error) {
		return nil, &evidence.PreflightError{Code: "gpu_third"}
	}
	opts2.DiskFreeFn = func(string) (int64, error) {
		return 0, &evidence.PreflightError{Code: "disk_fourth"}
	}
	var pfe *evidence.PreflightError
	if _, err := StaticPreflight(context.Background(), cfg2, opts2); !errors.As(err, &pfe) || pfe.Code != "proc_first" {
		t.Fatalf("error precedence err = %v, want proc_first", err)
	}
}

func TestTrialRequestsSkipsBackToBackSamePhaseIdlePoll(t *testing.T) {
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

	var metricsPolls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": served}}})
		case "/props":
			_ = json.NewEncoder(w).Encode(map[string]any{"build_info": "b11200-deadbeef"})
		case "/metrics":
			metricsPolls.Add(1)
			_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
		case "/v1/chat/completions":
			var reqBody map[string]any
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			stream, _ := reqBody["stream"].(bool)
			if !stream {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "2米"}, "finish_reason": "stop"}},
					"usage":   map[string]any{"prompt_tokens": 8, "completion_tokens": 2},
				})
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			chunks := []string{
				`{"choices":[{"index":0,"delta":{"content":"2米"},"finish_reason":null}]}`,
				`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"timings":{"cache_n":0,"prompt_n":8,"prompt_ms":5.0,"predicted_n":2,"predicted_ms":10.0}}`,
				`{"choices":[],"usage":{"prompt_tokens":8,"completion_tokens":2}}`,
			}
			for _, c := range chunks {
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
	defer srv.Close()

	parsed, _ := url.Parse(srv.URL)
	portInt, _ := strconv.Atoi(parsed.Port())
	sys := platforms.PlatformName()
	const fakePID = 55601
	const fakeTicks int64 = 556001

	decl := map[string]any{
		"schema_version": int64(3), "definition": "local-engine-installation.v1",
		"family": "llama-cpp", "executable": exePath, "working_directory": workDir, "environment": map[string]any{},
	}
	runtimeDoc, _, err := config.FreezeInstallation(context.Background(), decl)
	if err != nil {
		t.Fatalf("FreezeInstallation: %v", err)
	}
	instBytes, _ := canonicaljson.MarshalCompact(runtimeDoc)
	instPath := filepath.Join(workDir, "installation.json")
	if err := os.WriteFile(instPath, instBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	instSHA := evidence.SHA256Bytes(instBytes)

	startupArgs := []string{"-m", modelPath, "-c", "4096", "--host", parsed.Hostname(), "--port", parsed.Port()}
	listenerSrc, listenerID := formatLocalListenerIdentity(sys, "llama-cpp", parsed.Hostname(), portInt, fakePID, fmt.Sprintf("tcp://%s:%d/pid:%d", parsed.Hostname(), portInt, fakePID))
	dev, ino, _ := platforms.FileDeviceInode(modelPath)
	svcDoc := map[string]any{
		"pid": int64(fakePID), "start_ticks": fakeTicks,
		"origin": srv.URL, "address": parsed.Hostname(), "port": int64(portInt),
		"executable_sha256": exeSHA,
		"argv_sha256":       engines.CanonicalArgvSHA256(append([]string{exePath}, startupArgs...)),
		"cwd_sha256":        engines.CanonicalPathSHA256(workDir),
		"listener_inode":    nil, "listener_identity": listenerID, "listener_source": listenerSrc,
		"model_binding": map[string]any{
			"engine": "llama-cpp", "path": modelPath,
			"device": int64(dev), "inode": int64(ino), "source": "verified_startup_file_identity",
		},
		"workers": []any{},
	}
	bindDoc := map[string]any{
		"schema_version": int64(3), "definition": "local-engine-binding.v1",
		"installation_sha256": instSHA, "service": svcDoc,
	}
	bindBytes, _ := canonicaljson.MarshalCompact(bindDoc)
	bindPath := filepath.Join(workDir, "binding.json")
	if err := os.WriteFile(bindPath, bindBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	bundleDoc := map[string]any{
		"schema_version": int64(3), "bundle_id": "local-wave2b-v3", "version": "3.1.0",
		"language": "zh-CN", "task_protocol": "quality", "license_note": "synthetic",
		"answer_policy": map[string]any{
			"ignore_empty_lines": true, "instruction_newlines": "crlf_to_lf",
			"reasoning": "separate_channel_excluded_content_unchanged",
			"strip_line_edges": true, "unicode_normalization": "none",
		},
		"cases": []any{
			map[string]any{"case_id": "math-01", "category": "math", "prompt": "计算1+1米", "reference_answer": "2米", "rules": map[string]any{"expected": 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0}},
			map[string]any{"case_id": "math-02", "category": "math", "prompt": "计算2+0米", "reference_answer": "2米", "rules": map[string]any{"expected": 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0}},
			map[string]any{"case_id": "math-03", "category": "math", "prompt": "计算0+2米", "reference_answer": "2米", "rules": map[string]any{"expected": 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0}},
		},
	}
	bBytes, _ := canonicaljson.MarshalCompact(bundleDoc)
	bundlePath := filepath.Join(workDir, "bundle.json")
	if err := os.WriteFile(bundlePath, bBytes, 0o644); err != nil {
		t.Fatal(err)
	}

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
			"kind": "gguf", "display_name": served, "repo": "local/demo",
			"revision": "v1", "packing": "Q4_K_M", "local_path": modelPath,
			"template_path": tmplPath, "template_sha256": tmplSHA,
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
		"generation": map[string]any{"temperature": 0.0, "max_tokens": int64(64), "reasoning_mode": "off"},
		"execution": map[string]any{
			"concurrency": int64(1), "repeats": int64(1), "order": "fixed",
			"timeout_seconds": int64(30), "warmup_count": int64(2),
			"warmup_prompt": "准备就绪", "probe_prompt": "请回答北京", "idle_wait_seconds": int64(5),
		},
		"telemetry": map[string]any{
			"interval_ms": int64(50), "baseline_seconds": int64(0),
			"system_memory_required": true, "service_rss_required": false, "window_definition": "v1",
		},
		"safety":   map[string]any{"interval_seconds": float64(5), "check_environment": false},
		"evidence": map[string]any{"parameter_evidence": []any{}, "service_evidence": []any{}},
		"output": map[string]any{
			"root": filepath.Join(workDir, "runs"), "min_disk_bytes": int64(5 * 1024 * 1024 * 1024),
			"min_available_memory_bytes": int64(1024 * 1024 * 1024),
		},
		"bundle": map[string]any{"path": bundlePath, "version": "3.1.0"},
	}
	cfgBytes, _ := canonicaljson.MarshalCompact(cfgDoc)
	cfgPath := filepath.Join(workDir, "local-config.json")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	res := ExecuteSingleRun(context.Background(), SingleRunOptions{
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
			opts.EnvironmentFn = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
				return mockEnvSnapshot(ctx)
			}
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
	})
	if res.ExitCode != 0 || res.EvidenceDir == nil {
		t.Fatalf("ExecuteSingleRun failed: %+v", res)
	}

	// Expected /metrics polls:
	// - 1 in PrepareService (initial ready)
	// - probe (2 reqs): 1 pre (first probe) + 2 post = 3  (2nd probe reuses 1st probe's post-idle)
	// - warmup (2 reqs): 1 pre (phase transition) + 2 post = 3 (2nd warmup reuses 1st warmup's post-idle)
	// - formal (3 reqs): 1 pre (phase transition) + 3 post = 4 (formal #2 and #3 reuse prior post-idle)
	// Assert offline VerifyLocalQueueEvents passes AND count native_observed events directly.
	trialEv, err := evidence.LoadTrialEvidence(*res.EvidenceDir, evidence.LoadOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("LoadTrialEvidence: %v", err)
	}
	events, _, err := trialEv.Events()
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if _, err := evidence.VerifyLocalQueueEvents(trialEv, cfgDoc, events); err != nil {
		t.Fatalf("VerifyLocalQueueEvents failed after idle poll reuse: %v", err)
	}
	verifyRunDir(t, *res.EvidenceDir, true)
	var preObs, postObs int
	for _, ev := range events {
		if asString(ev["event_type"]) == "native_observed" {
			if ev["request_id"] == nil {
				preObs++
			} else {
				postObs++
			}
		}
	}
	// Expected native_observed counts for local llama-cpp (2 warmup + 3 formal = 5 requests):
	// - 1 in PrepareService (initial ready)
	// - warmup (2 reqs): 1 pre (phase entry) + 2 post  (2nd warmup reuses 1st warmup's post-idle)
	// - formal (3 reqs): 1 pre (phase entry) + 3 post  (2nd & 3rd formal reuse prior post-idle)
	// Total: pre=3, post=5 (instead of pre=6, post=5 without back-to-back reuse!).
	if preObs != 3 || postObs != 5 {
		t.Fatalf("native_observed counts: pre=%d post=%d (metricsPolls=%d), want pre=3 post=5", preObs, postObs, metricsPolls.Load())
	}
}

func TestCollectBudgetsDeduplicatesPromptsAndBracketsLabIdentity(t *testing.T) {
	instanceID := strings.Repeat("1", 32)
	var identityHits atomic.Int32
	var budgetHits atomic.Int32
	var seenMu sync.Mutex
	seenPrompts := map[string]int{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lab/v1/identity":
			identityHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"protocol":           evidence.LabProtocolVersion,
				"server_instance_id": instanceID,
				"engine":             adapters.KVMemAdapterID,
				"build_id":           "lab-v1.2.3",
				"model":              map[string]any{"kind": "gguf", "sha256": strings.Repeat("a", 64), "bytes": 1024},
				"template_sha256":    strings.Repeat("b", 64),
				"capabilities": map[string]any{
					"lifecycle": true, "request_cancel": true, "request_id": true,
					"token_budget": true, "effective_parameters": true,
				},
			})
		case "/lab/v1/lifecycle":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"protocol": evidence.LabProtocolVersion, "server_instance_id": instanceID,
				"snapshot_seq": 1, "poisoned": false, "active_total": 0,
				"stages": map[string]any{
					"accepted_waiting": 0, "preparing": 0, "prefilling": 0,
					"decoding": 0, "output_draining": 0, "releasing": 0,
				},
				"requests": []any{},
			})
		case "/lab/v1/token-budget":
			budgetHits.Add(1)
			var reqBody map[string]any
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			prompt := ""
			if msgs, ok := reqBody["messages"].([]any); ok && len(msgs) > 0 {
				if m, ok := msgs[0].(map[string]any); ok {
					prompt = asString(m["content"])
				}
			}
			seenMu.Lock()
			seenPrompts[prompt]++
			seenMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"protocol":               evidence.LabProtocolVersion,
				"server_instance_id":     instanceID,
				"input_tokens":           len(prompt) + 5,
				"context_size":           4096,
				"template_sha256":        strings.Repeat("b", 64),
				"template_prompt_sha256": strings.Repeat("c", 64),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := map[string]any{
		"engine": map[string]any{
			"adapter":          adapters.KVMemAdapterID,
			"release":          "lab-v1.2.3",
			"observation_mode": "auto",
		},
		"model": map[string]any{
			"display_name":    "demo-lab",
			"kind":            "gguf",
			"sha256":          strings.Repeat("a", 64),
			"bytes":           int64(1024),
			"template_sha256": strings.Repeat("b", 64),
		},
		"conditions": map[string]any{
			"context_size":  int64(4096),
			"threads":       int64(4),
			"threads_batch": int64(8),
			"slots":         int64(1),
			"cache_policy":  "disabled",
		},
		"generation": map[string]any{
			"temperature":      0.0,
			"top_p":            1.0,
			"top_k":            int64(40),
			"min_p":            0.0,
			"presence_penalty": 0.0,
			"repeat_penalty":   1.0,
			"seed":             int64(42),
			"seed_support":     "supported",
			"max_tokens":       int64(128),
			"reasoning_mode":   "off",
			"stop":             []any{"STOP"},
		},
		"execution": map[string]any{
			"idle_wait_seconds": int64(5),
			"warmup_count":      int64(1),
			"probe_prompt":      "shared-probe",
			"warmup_prompt":     "shared-warmup",
		},
	}
	bundle := map[string]any{
		"cases": []any{
			map[string]any{"case_id": "c1", "prompt": "prompt-alpha"},
			map[string]any{"case_id": "c2", "prompt": "prompt-beta"},
			map[string]any{"case_id": "c3", "prompt": "prompt-alpha"},
		},
	}
	// Simulate repeats=2 + duplicate prompt across c1 and c3: 6 formal targets, only 2 unique formal prompts!
	selected := []string{"c1", "c2", "c3", "c1", "c2", "c3"}

	adapter, err := adapters.NewKVMemAdapter(srv.URL, adapters.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	if _, err := adapter.VerifyProperties(context.Background(), cfg); err != nil {
		t.Fatalf("VerifyProperties: %v", err)
	}
	identityHits.Store(0) // Reset after initial discovery/VerifyProperties.

	res, err := CollectBudgets(context.Background(), adapter, cfg, bundle, selected, "run")
	if err != nil {
		t.Fatalf("CollectBudgets: %v", err)
	}

	// PlannedTokenBudgetInputs for kind="run" produces warmup + unique selected cases (c1, c2, c3).
	// Deduplicating identical prompt strings ("prompt-alpha" shared by c1 & c3) leaves 3 unique prompts:
	// shared-warmup, prompt-alpha, prompt-beta => 3 /lab/v1/token-budget calls (instead of 4 or 7).
	if got := budgetHits.Load(); got != 3 {
		t.Fatalf("/lab/v1/token-budget hits = %d, want 3 (seen=%+v)", got, seenPrompts)
	}
	// Bracketed batch identity: 1 pre-batch + 1 post-batch = 2 (instead of 2*N = 16).
	if got := identityHits.Load(); got != 2 {
		t.Fatalf("/lab/v1/identity hits during CollectBudgets = %d, want 2", got)
	}
	entries := asMapSlice(res["entries"])
	// PlannedTokenBudgetInputs includes probe + warmup + deduplicated selected case_ids (c1, c2, c3) => 5 entries.
	// Verify c1 and c3 share equal values yet distinct map instances (deep copy).
	var b1, b3 map[string]any
	for _, e := range entries {
		switch asString(e["case_id"]) {
		case "c1":
			b1 = asMap(e["budget"])
		case "c3":
			b3 = asMap(e["budget"])
		}
	}
	if b1 == nil || b3 == nil {
		t.Fatalf("missing c1/c3 budgets in entries: %+v", entries)
	}
	b1["mutated_sentinel"] = true
	if _, leaked := b3["mutated_sentinel"]; leaked {
		t.Fatal("deduplicated CollectBudgets entries shared underlying map reference instead of deep copy")
	}
}

func TestTrialRunnerEliminatesDuplicateInitialGuardBound(t *testing.T) {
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
	served := "demo-local-guard"

	var prePrepareGuards atomic.Int32
	var prepareStarted atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prepareStarted.Store(true)
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": served}}})
		case "/props":
			_ = json.NewEncoder(w).Encode(map[string]any{"build_info": "b11200-deadbeef"})
		case "/metrics":
			_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
		case "/v1/chat/completions":
			var reqBody map[string]any
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			if stream, _ := reqBody["stream"].(bool); !stream {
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
	defer srv.Close()

	parsed, _ := url.Parse(srv.URL)
	portInt, _ := strconv.Atoi(parsed.Port())
	sys := platforms.PlatformName()
	const fakePID = 55701
	const fakeTicks int64 = 557001

	decl := map[string]any{
		"schema_version": int64(3), "definition": "local-engine-installation.v1",
		"family": "llama-cpp", "executable": exePath, "working_directory": workDir, "environment": map[string]any{},
	}
	runtimeDoc, _, err := config.FreezeInstallation(context.Background(), decl)
	if err != nil {
		t.Fatalf("FreezeInstallation: %v", err)
	}
	instBytes, _ := canonicaljson.MarshalCompact(runtimeDoc)
	instPath := filepath.Join(workDir, "installation.json")
	if err := os.WriteFile(instPath, instBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	instSHA := evidence.SHA256Bytes(instBytes)

	startupArgs := []string{"-m", modelPath, "-c", "4096", "--host", parsed.Hostname(), "--port", parsed.Port()}
	listenerSrc, listenerID := formatLocalListenerIdentity(sys, "llama-cpp", parsed.Hostname(), portInt, fakePID, fmt.Sprintf("tcp://%s:%d/pid:%d", parsed.Hostname(), portInt, fakePID))
	dev, ino, _ := platforms.FileDeviceInode(modelPath)
	svcDoc := map[string]any{
		"pid": int64(fakePID), "start_ticks": fakeTicks,
		"origin": srv.URL, "address": parsed.Hostname(), "port": int64(portInt),
		"executable_sha256": exeSHA,
		"argv_sha256":       engines.CanonicalArgvSHA256(append([]string{exePath}, startupArgs...)),
		"cwd_sha256":        engines.CanonicalPathSHA256(workDir),
		"listener_inode":    nil, "listener_identity": listenerID, "listener_source": listenerSrc,
		"model_binding": map[string]any{
			"engine": "llama-cpp", "path": modelPath,
			"device": int64(dev), "inode": int64(ino), "source": "verified_startup_file_identity",
		},
		"workers": []any{},
	}
	bindDoc := map[string]any{
		"schema_version": int64(3), "definition": "local-engine-binding.v1",
		"installation_sha256": instSHA, "service": svcDoc,
	}
	bindBytes, _ := canonicaljson.MarshalCompact(bindDoc)
	bindPath := filepath.Join(workDir, "binding.json")
	if err := os.WriteFile(bindPath, bindBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	bundleDoc := map[string]any{
		"schema_version": int64(3), "bundle_id": "local-guard-v3", "version": "3.1.0",
		"language": "zh-CN", "task_protocol": "quality", "license_note": "synthetic",
		"answer_policy": map[string]any{
			"ignore_empty_lines": true, "instruction_newlines": "crlf_to_lf",
			"reasoning": "separate_channel_excluded_content_unchanged",
			"strip_line_edges": true, "unicode_normalization": "none",
		},
		"cases": []any{map[string]any{
			"case_id": "math-01", "category": "math", "prompt": "计算1+1米", "reference_answer": "2米",
			"rules": map[string]any{"expected": 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0},
		}},
	}
	bBytes, _ := canonicaljson.MarshalCompact(bundleDoc)
	bundlePath := filepath.Join(workDir, "bundle.json")
	if err := os.WriteFile(bundlePath, bBytes, 0o644); err != nil {
		t.Fatal(err)
	}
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
			"kind": "gguf", "display_name": served, "repo": "local/demo",
			"revision": "v1", "packing": "Q4_K_M", "local_path": modelPath,
			"template_path": tmplPath, "template_sha256": tmplSHA,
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
		"generation": map[string]any{"temperature": 0.0, "max_tokens": int64(64), "reasoning_mode": "off"},
		"execution": map[string]any{
			"concurrency": int64(1), "repeats": int64(1), "order": "fixed",
			"timeout_seconds": int64(30), "warmup_count": int64(0),
			"warmup_prompt": "准备就绪", "probe_prompt": "请回答北京", "idle_wait_seconds": int64(5),
		},
		"telemetry": map[string]any{
			"interval_ms": int64(50), "baseline_seconds": int64(0),
			"system_memory_required": true, "service_rss_required": false, "window_definition": "v1",
		},
		"safety":   map[string]any{"interval_seconds": float64(5), "check_environment": false},
		"evidence": map[string]any{"parameter_evidence": []any{}, "service_evidence": []any{}},
		"output": map[string]any{
			"root": filepath.Join(workDir, "runs"), "min_disk_bytes": int64(5 * 1024 * 1024 * 1024),
			"min_available_memory_bytes": int64(1024 * 1024 * 1024),
		},
		"bundle": map[string]any{"path": bundlePath, "version": "3.1.0"},
	}
	cfgBytes, _ := canonicaljson.MarshalCompact(cfgDoc)
	cfgPath := filepath.Join(workDir, "local-guard-config.json")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	res := ExecuteSingleRun(context.Background(), SingleRunOptions{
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
			opts.EnvironmentFn = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
				return mockEnvSnapshot(ctx)
			}
			opts.DiskFreeFn = func(string) (int64, error) { return 20 * 1024 * 1024 * 1024, nil }
			return StaticPreflight(ctx, cfg, opts)
		},
		AdapterFactory: func(_ map[string]any, opts adapters.Options) (adapters.Adapter, error) {
			opts.BindingVerifier = func(context.Context, map[string]any) (map[string]any, error) { return svcDoc, nil }
			opts.StartTicks = func(int) (int64, error) { return fakeTicks, nil }
			return adapters.NewLocalEngineAdapter(opts.Origin, opts)
		},
		GuardFn: func(ctx context.Context, cfg map[string]any, files []config.FileIdentity) error {
			if !prepareStarted.Load() {
				prePrepareGuards.Add(1)
			}
			return nil
		},
		SamplerFactory:      mockMemorySampler,
		EnvironmentFn:       mockEnvSnapshot,
		ProcessStartTicksFn: func(int) (int64, error) { return fakeTicks, nil },
	})
	if res.ExitCode != 0 {
		t.Fatalf("ExecuteSingleRun failed: %+v", res)
	}
	// Before Wave 2B, setupPreflightAndSafety (startSafety) and prepareAdapterAndBudgets invoked
	// guardBound twice back-to-back (<1ms apart) on localEngine/batch trials before PrepareService.
	if got := prePrepareGuards.Load(); got != 1 {
		t.Fatalf("guard calls before PrepareService = %d, want 1", got)
	}
}
