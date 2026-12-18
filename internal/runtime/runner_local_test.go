package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"inferyard/internal/adapters"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
)

func TestRunnerLocalEngineLlamaCppParity(t *testing.T) {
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

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": served}}})
		case "/props":
			_ = json.NewEncoder(w).Encode(map[string]any{"build_info": "b11200-deadbeef"})
		case "/metrics":
			_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
		case "/v1/chat/completions":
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

	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	portInt, _ := strconv.Atoi(parsed.Port())
	sys := platforms.PlatformName()
	const fakePID = 55501
	const fakeTicks int64 = 555001

	decl := map[string]any{
		"schema_version":    int64(3),
		"definition":        "local-engine-installation.v1",
		"family":            "llama-cpp",
		"executable":        exePath,
		"working_directory": workDir,
		"environment":       map[string]any{},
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
		"schema_version": int64(3), "bundle_id": "local-test-v3", "version": "3.1.0",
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
	if res.ExitCode != 0 || res.Status != "finished" || res.Completeness != "complete" {
		t.Fatalf("local_openai_v1 run failed: %+v", res)
	}
	ev, err := evidence.LoadTrialEvidence(*res.EvidenceDir, evidence.LoadOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatal(err)
	}
	if obs, err := ev.Observation("engine_capabilities", "pre_idle", ""); err != nil || obs == nil {
		t.Fatalf("engine_capabilities pre_idle missing: err=%v", err)
	}
	if obs, err := ev.Observation("safety_policy", "prepare", ""); err != nil || obs == nil {
		t.Fatalf("safety_policy missing: err=%v", err)
	}
	if obs, err := ev.Observation("block_intervals_summary", "finalizing", ""); err != nil || obs == nil {
		t.Fatalf("block_intervals_summary missing: err=%v", err)
	}
	events, _, err := ev.Events()
	if err != nil {
		t.Fatalf("ev.Events: %v", err)
	}
	for _, e := range events {
		switch e["event_type"] {
		case "native_wire", "lab_wire", "block_arrived", "content", "reasoning":
			t.Fatalf("local_openai_v1 cold events.jsonl must not contain %v", e["event_type"])
		}
	}
	verifyRunDir(t, *res.EvidenceDir, true)
}
