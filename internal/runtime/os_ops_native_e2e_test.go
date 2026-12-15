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
	"sync/atomic"
	"testing"

	"inferyard/internal/adapters"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/reporting"
	"inferyard/internal/scoring"
)

func TestRunnerOSOpsNativeLlamaCppCleanReceiptAndUsage(t *testing.T) {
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
	served := "demo-local-qwen4"

	var toolReqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": served}}})
		case "/props":
			_ = json.NewEncoder(w).Encode(map[string]any{"build_info": "b13171-deadbeef"})
		case "/metrics":
			_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "text/event-stream")
			if body["tools"] == nil {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"北京\"},\"finish_reason\":\"stop\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":8,\"prompt_ms\":5.0,\"predicted_n\":2,\"predicted_ms\":10.0}}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"))
				return
			}
			n := toolReqCount.Add(1)
			var chunks []string
			switch n {
			// Case 1: 3 turns ending in "stop", completion tokens = 15 + 20 + 10 = 45.
			case 1:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm /var/log/evoworker/stale.tmp && chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":15}}`,
				}
			case 2:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":10,"prompt_n":30,"prompt_ms":12.0,"predicted_n":20,"predicted_ms":120.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":20}}`,
				}
			case 3:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"content":"已修复。"},"finish_reason":"stop"}],"timings":{"cache_n":20,"prompt_n":30,"prompt_ms":15.0,"predicted_n":10,"predicted_ms":80.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":50,"completion_tokens":10}}`,
				}
			// Case 2: 2 turns hitting max_turns with final finish_reason="tool_calls", completion tokens = 12 + 18 = 30.
			case 4:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c4","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm /var/log/evoworker/stale.tmp && chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":12,"predicted_ms":90.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":12}}`,
				}
			default:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c5","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c6","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":12,"prompt_n":30,"prompt_ms":11.0,"predicted_n":18,"predicted_ms":110.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":42,"completion_tokens":18}}`,
				}
			}
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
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
	const fakePID = 55509
	const fakeTicks int64 = 555009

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

	bundleDoc := map[string]any{
		"schema_version": int64(3), "bundle_id": "zh-os-ops-native", "version": "1.0.0",
		"language": "zh-CN", "task_protocol": "quality", "license_note": "MIT",
		"answer_policy": map[string]any{
			"ignore_empty_lines": true, "instruction_newlines": "crlf_to_lf",
			"reasoning": "separate_channel_excluded_content_unchanged",
			"strip_line_edges": true, "unicode_normalization": "none",
		},
		"cases": []any{
			buildRuntimeOSOpsCase(t, "linux-native-stop", "linux", 6),
			buildRuntimeOSOpsCase(t, "linux-native-maxturns", "linux", 2),
		},
	}
	bBytes, _ := canonicaljson.MarshalCompact(bundleDoc)
	bundlePath := filepath.Join(workDir, "bundle.json")
	_ = os.WriteFile(bundlePath, bBytes, 0o644)

	lockDir := filepath.Join(workDir, "locks")
	_ = os.MkdirAll(lockDir, 0o700)
	startupAny := make([]any, len(startupArgs))
	for i, a := range startupArgs {
		startupAny[i] = a
	}
	cfgBytes, _ := canonicaljson.MarshalCompact(map[string]any{
		"schema_version": int64(3), "definition": evidence.LocalConfigDefinition,
		"device": map[string]any{"id": "LOCAL-64G", "client_position": "same_host_native"},
		"endpoint": map[string]any{
			"url": srv.URL, "server_pid": int64(fakePID), "process_start_ticks": fakeTicks,
			"binding_path": bindPath, "binding_sha256": evidence.SHA256Bytes(bindBytes),
		},
		"model": map[string]any{
			"kind": "gguf", "display_name": served, "repo": "local/demo", "revision": "v1",
			"packing": "IQ4_XS", "local_path": modelPath, "template_path": tmplPath, "template_sha256": tmplSHA,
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
		"generation": map[string]any{"temperature": 0.0, "max_tokens": int64(256), "reasoning_mode": "off"},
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
		"bundle": map[string]any{"path": bundlePath, "version": "1.0.0"},
	})
	cfgPath := filepath.Join(workDir, "local-config.json")
	_ = os.WriteFile(cfgPath, cfgBytes, 0o644)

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
		t.Fatalf("native llama-cpp os_ops run failed: %+v", res)
	}

	// VerifyManifest + ReadTrial (including VerifyNativeProtocol & VerifyCleanReceipts) + WriteStudioReport.
	td := verifyRunDir(t, *res.EvidenceDir, true)
	if len(td.Requests) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(td.Requests))
	}
	wantTokens := map[string]string{"linux-native-stop": "45", "linux-native-maxturns": "30"}
	for _, req := range td.Requests {
		cid := asString(req["case_id"])
		if req["execution_state"] != "completed" || req["quality_state"] != "pass" {
			t.Fatalf("%s expected completed/pass, got exec=%v quality=%v", cid, req["execution_state"], req["quality_state"])
		}
		if got := fmt.Sprint(req["completion_tokens"]); got != wantTokens[cid] {
			t.Fatalf("%s completion_tokens=%s, want %s (must not double-count usage)", cid, got, wantTokens[cid])
		}
	}

	// Offline rescore must also pass on the sealed native run.
	if _, err := reporting.WriteRescore(*res.EvidenceDir, filepath.Join(t.TempDir(), "rescore-native"), scoring.ScorerVersion, "verify native os_ops", "", "test"); err != nil {
		t.Fatalf("WriteRescore failed on sealed native os_ops run: %v", err)
	}
}
