package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/community"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

func setupNativeOSOpsEnv(t *testing.T, cases []any, onToolChat func(w http.ResponseWriter, r *http.Request, body map[string]any)) localLlamaTestEnv {
	t.Helper()
	return setupLocalLlamaTestEnv(t, localLlamaOpts{
		bundleID:  "zh-os-ops-v1",
		version:   "1.0.0",
		cases:     cases,
		maxTokens: 256,
		onChat: func(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
			w.Header().Set("Content-Type", "text/event-stream")
			if body["tools"] == nil {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"北京\"},\"finish_reason\":\"stop\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":8,\"prompt_ms\":5.0,\"predicted_n\":2,\"predicted_ms\":10.0}}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"))
				return true
			}
			onToolChat(w, r, body)
			return true
		},
	})
}

func TestRunnerOSOpsFullVerifyRescoreAndReport(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	env := setupPrismTestEnv(t, 0)
	t.Setenv(hostLockDirEnv, env.lockDir)

	bundleDoc := map[string]any{
		"schema_version": int64(3), "bundle_id": "test-prism-v3", "version": "3.1.0",
		"language": "zh-CN", "license_note": "MIT", "task_protocol": "quality",
		"answer_policy": defaultAnswerPolicy(),
		"cases": []any{
			buildRuntimeOSOpsCase(t, "linux-e2e-stop", "linux", 6),
			buildRuntimeOSOpsCase(t, "linux-e2e-maxturns", "linux", 2),
		},
	}
	bundleBytes, _ := canonicaljson.MarshalCompact(bundleDoc)
	_ = os.WriteFile(env.bundlePath, bundleBytes, 0o644)

	var toolReqCount atomic.Int32
	env.server.onChat = func(w http.ResponseWriter, _ *http.Request, body map[string]any) bool {
		if body["tools"] == nil {
			return false
		}
		w.Header().Set("Content-Type", "text/event-stream")
		var payload string
		switch toolReqCount.Add(1) {
		case 1:
			payload = `data: {"choices":[{"index":0,"delta":{"reasoning_content":"inspecting service"},"finish_reason":null}]}` + "\n\n" +
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45},"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`
		case 2:
			payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":40,"completion_tokens":20,"total_tokens":60},"timings":{"cache_n":10,"prompt_n":30,"prompt_ms":12.0,"predicted_n":20,"predicted_ms":120.0}}`
		case 3:
			payload = `data: {"choices":[{"index":0,"delta":{"content":"已修复并验证通过。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":10,"total_tokens":60},"timings":{"cache_n":20,"prompt_n":30,"prompt_ms":15.0,"predicted_n":10,"predicted_ms":80.0}}`
		case 4:
			payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c4","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":30,"completion_tokens":12,"total_tokens":42},"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":12,"predicted_ms":90.0}}`
		default:
			payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c5","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c6","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":42,"completion_tokens":18,"total_tokens":60},"timings":{"cache_n":12,"prompt_n":30,"prompt_ms":11.0,"predicted_n":18,"predicted_ms":110.0}}`
		}
		_, _ = w.Write([]byte(payload + "\n\ndata: [DONE]\n\n"))
		return true
	}

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	res := ExecuteSingleRun(context.Background(), SingleRunOptions{
		ConfigPath: env.configPath, PreflightFn: env.mockPreflight(),
		SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot, WorkspaceDB: wdb,
	})
	if res.ExitCode != 0 || res.Status != "finished" || res.Completeness != "complete" || res.EvidenceDir == nil || res.RunID == nil {
		t.Fatalf("ExecuteSingleRun failed: %+v", res)
	}
	td := verifyRunDir(t, *res.EvidenceDir, true)
	if len(td.Requests) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(td.Requests))
	}
	for _, req := range td.Requests {
		if req["execution_state"] != "completed" || req["quality_state"] != "pass" {
			t.Fatalf("case %v expected completed/pass, got exec=%v quality=%v", req["case_id"], req["execution_state"], req["quality_state"])
		}
	}
}

func TestRunnerOSOpsNativeLlamaCppCleanReceiptAndUsage(t *testing.T) {
	var toolReqCount atomic.Int32
	cases := []any{
		buildRuntimeOSOpsCase(t, "linux-native-truncated", "linux", 6),
		buildRuntimeOSOpsCase(t, "linux-native-stop", "linux", 6),
		buildRuntimeOSOpsCase(t, "linux-native-maxturns", "linux", 2),
	}
	env := setupNativeOSOpsEnv(t, cases, func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		if msgs, ok := body["messages"].([]any); ok {
			for _, mRaw := range msgs {
				for _, tcRaw := range asMapSlice(asMap(mRaw)["tool_calls"]) {
					var obj map[string]any
					if err := json.Unmarshal([]byte(asString(asMap(tcRaw["function"])["arguments"])), &obj); err != nil {
						http.Error(w, "Failed to parse tool call arguments as JSON", http.StatusInternalServerError)
						return
					}
				}
			}
		}
		var chunks []string
		switch toolReqCount.Add(1) {
		case 1:
			chunks = []string{
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c0","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"echo unclosed"}}]},"finish_reason":"length"}],"timings":{"cache_n":0,"prompt_n":25,"prompt_ms":8.0,"predicted_n":40,"predicted_ms":160.0}}`,
				`{"choices":[],"usage":{"prompt_tokens":25,"completion_tokens":40}}`,
			}
		case 2:
			chunks = []string{
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1a","type":"function","function":{"name":"run_command","arguments":"{\"command\": bad_json"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":0,"prompt_n":20,"prompt_ms":6.0,"predicted_n":10,"predicted_ms":50.0}}`,
				`{"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":10}}`,
			}
		case 3:
			chunks = []string{
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm /var/log/evoworker/stale.tmp && chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`,
				`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":15}}`,
			}
		case 4:
			chunks = []string{
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":10,"prompt_n":30,"prompt_ms":12.0,"predicted_n":20,"predicted_ms":120.0}}`,
				`{"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":20}}`,
			}
		case 5:
			chunks = []string{
				`{"choices":[{"index":0,"delta":{"content":"已修复。"},"finish_reason":"stop"}],"timings":{"cache_n":20,"prompt_n":30,"prompt_ms":15.0,"predicted_n":10,"predicted_ms":80.0}}`,
				`{"choices":[],"usage":{"prompt_tokens":50,"completion_tokens":10}}`,
			}
		case 6:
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
	})

	res := ExecuteSingleRun(context.Background(), env.runOpts())
	if res.ExitCode != 0 || res.Status != "finished" || res.Completeness != "complete" {
		t.Fatalf("native llama-cpp os_ops run failed: %+v", res)
	}
	td := verifyRunDir(t, *res.EvidenceDir, true)
	if len(td.Requests) != 3 {
		t.Fatalf("expected 3 requests, got %d", len(td.Requests))
	}
	wantQuality := map[string]string{"linux-native-truncated": "fail", "linux-native-stop": "pass", "linux-native-maxturns": "pass"}
	wantTokens := map[string]string{"linux-native-truncated": "40", "linux-native-stop": "55", "linux-native-maxturns": "30"}
	for _, req := range td.Requests {
		cid := asString(req["case_id"])
		if req["execution_state"] != "completed" || req["quality_state"] != wantQuality[cid] || fmt.Sprint(req["completion_tokens"]) != wantTokens[cid] {
			t.Fatalf("%s mismatch: exec=%v quality=%v tokens=%v", cid, req["execution_state"], req["quality_state"], req["completion_tokens"])
		}
		if cid == "linux-native-truncated" && req["raw_finish_reason"] != "length" {
			t.Fatalf("%s expected raw_finish_reason=length, got %v", cid, req["raw_finish_reason"])
		}
	}
}

type cancelAfterFirstToolTurnAdapter struct {
	*adapters.LocalEngineAdapter
	onToolDone func()
}

func (a *cancelAfterFirstToolTurnAdapter) Generate(ctx context.Context, body map[string]any, timeout time.Duration, emit adapters.EmitFunc, beforeSend adapters.BeforeSendFunc) (map[string]any, error) {
	term, err := a.LocalEngineAdapter.Generate(ctx, body, timeout, emit, beforeSend)
	if err == nil && body["tools"] != nil && a.onToolDone != nil {
		context.AfterFunc(ctx, a.onToolDone)
	}
	return term, err
}

func TestOSOpsNativeCancelMidStreamAndBetweenTurns(t *testing.T) {
	t.Run("mid_stream_turn2", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var turn atomic.Int32
		env := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "linux-cancel-mid", "linux", 6)}, func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
			if turn.Add(1) == 1 {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"checking\",\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"run_command\",\"arguments\":\"{\\\"command\\\":\\\"ls /etc/evoworker\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":20,\"prompt_ms\":5.0,\"predicted_n\":10,\"predicted_ms\":50.0}}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":10}}\n\ndata: [DONE]\n\n"))
				return
			}
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial text\"},\"finish_reason\":null}]}\n\n"))
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			cancel()
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		})
		res := ExecuteSingleRun(ctx, env.runOpts())
		if res.ExitCode != 130 || res.Status != "interrupted" || res.Completeness != "incomplete" || res.EvidenceDir == nil {
			t.Fatalf("expected 130/interrupted/incomplete, got: %+v", res)
		}
		if td := verifyRunDir(t, *res.EvidenceDir, false); td.Requests[0]["execution_state"] != "cancelled" {
			t.Fatalf("expected cancelled state, got %v", td.Requests[0]["execution_state"])
		}
	})

	t.Run("between_turn1_and_turn2", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var toolTurns atomic.Int32
		env := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "linux-cancel-between", "linux", 6)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			toolTurns.Add(1)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"run_command\",\"arguments\":\"{\\\"command\\\":\\\"ls /etc/evoworker\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":20,\"prompt_ms\":5.0,\"predicted_n\":10,\"predicted_ms\":50.0}}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":10}}\n\ndata: [DONE]\n\n"))
		})
		opts := env.runOpts()
		baseFactory := opts.AdapterFactory
		opts.AdapterFactory = func(cfg map[string]any, aOpts adapters.Options) (adapters.Adapter, error) {
			raw, err := baseFactory(cfg, aOpts)
			if err != nil {
				return nil, err
			}
			return &cancelAfterFirstToolTurnAdapter{LocalEngineAdapter: raw.(*adapters.LocalEngineAdapter), onToolDone: cancel}, nil
		}
		res := ExecuteSingleRun(ctx, opts)
		if res.ExitCode != 130 || res.Status != "interrupted" || toolTurns.Load() != 1 {
			t.Fatalf("expected 130/interrupted after 1 turn, got res=%+v turns=%d", res, toolTurns.Load())
		}
		if td := verifyRunDir(t, *res.EvidenceDir, false); td.Requests[0]["execution_state"] != "cancelled" {
			t.Fatalf("expected cancelled state, got %v", td.Requests[0]["execution_state"])
		}
	})
}

func TestOSOpsNativeMultiTurnMetricsAndTurnHTTPError(t *testing.T) {
	t.Run("turn2_non200_http_error", func(t *testing.T) {
		var turn atomic.Int32
		env := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "linux-t2-500", "linux", 4)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			if turn.Add(1) == 1 {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"run_command\",\"arguments\":\"{\\\"command\\\":\\\"ls /etc/evoworker\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":10,\"prompt_ms\":5.0,\"predicted_n\":5,\"predicted_ms\":20.0}}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n"))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
		})
		res := ExecuteSingleRun(context.Background(), env.runOpts())
		if res.EvidenceDir == nil {
			t.Fatalf("expected evidence dir: %+v", res)
		}
		row := verifyRunDir(t, *res.EvidenceDir, false).Requests[0]
		if row["execution_state"] != "failed" || row["error_category"] != "turn_http_error" || row["raw_finish_reason"] != nil {
			t.Fatalf("expected failed/turn_http_error/nil, got exec=%v err=%v fr=%v", row["execution_state"], row["error_category"], row["raw_finish_reason"])
		}
	})

	if testing.Short() {
		return
	}

	t.Run("exact_decode_steps_and_community_projection", func(t *testing.T) {
		var turn atomic.Int32
		env := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "linux-metrics-exact", "linux", 6)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			// 4 turns: predicted_n = 10,15,20,10 (decode steps = 9+14+19+9 = 51), predicted_ms = 350ms => 51/0.35.
			var chunks []string
			switch turn.Add(1) {
			case 1:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"ls /etc/evoworker\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":0,"prompt_n":20,"prompt_ms":6.0,"predicted_n":10,"predicted_ms":50.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":10}}`,
				}
			case 2:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm /var/log/evoworker/stale.tmp && chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":15}}`,
				}
			case 3:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c3","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c4","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":10,"prompt_n":30,"prompt_ms":12.0,"predicted_n":20,"predicted_ms":120.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":20}}`,
				}
			default:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}],"timings":{"cache_n":20,"prompt_n":30,"prompt_ms":15.0,"predicted_n":10,"predicted_ms":80.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":50,"completion_tokens":10}}`,
				}
			}
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		})
		res := ExecuteSingleRun(context.Background(), env.runOpts())
		if res.ExitCode != 0 {
			t.Fatalf("ExecuteSingleRun failed: %+v", res)
		}
		row := verifyRunDir(t, *res.EvidenceDir, true).Requests[0]
		if fmt.Sprint(row["completion_tokens"]) != "55" {
			t.Fatalf("expected completion_tokens=55, got %v", row["completion_tokens"])
		}
		l07, _ := timing.EngineRates(map[string]any{"engine_timings": row["engine_timings"], "engine_build_verified": true, "execution_state": row["execution_state"]})["L07"].(map[string]any)
		wantRate := 51.0 / 0.35
		gotRate, _ := asFloat64(l07["value"])
		if fmt.Sprint(l07["processed_tokens"]) != "51" || math.Abs(gotRate-wantRate) > 1e-6 {
			t.Fatalf("L07 expected 51/%.6f, got %+v", wantRate, l07)
		}
		proj, err := community.ProjectRunDir(*res.EvidenceDir, community.ProjectOptions{})
		if err != nil || proj.DecodeTPS == nil || math.Abs(*proj.DecodeTPS-wantRate) > 1e-6 {
			t.Fatalf("community DecodeTPS=%v err=%v want=%.6f", proj.DecodeTPS, err, wantRate)
		}
	})

	t.Run("partial_missing_usage_timings_and_prompt_tokens", func(t *testing.T) {
		var turn atomic.Int32
		env := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "linux-partial-missing", "linux", 6)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			var chunks []string
			switch turn.Add(1) {
			case 1:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm /var/log/evoworker/stale.tmp && chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":15}}`,
				}
			case 2:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}]}`,
				}
			default:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}],"timings":{"cache_n":20,"prompt_n":30,"prompt_ms":15.0,"predicted_n":10,"predicted_ms":80.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":50,"completion_tokens":10}}`,
				}
			}
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		})
		res := ExecuteSingleRun(context.Background(), env.runOpts())
		if res.ExitCode != 0 {
			t.Fatalf("ExecuteSingleRun failed: %+v", res)
		}
		row := verifyRunDir(t, *res.EvidenceDir, true).Requests[0]
		if row["completion_tokens"] != nil {
			t.Fatalf("partial missing usage must stay nil, got %v", row["completion_tokens"])
		}
		l07, _ := timing.EngineRates(map[string]any{"engine_timings": row["engine_timings"], "engine_build_verified": true, "execution_state": row["execution_state"]})["L07"].(map[string]any)
		if l07["value"] != nil || l07["reason"] != "evidence_missing" {
			t.Fatalf("partial missing timings must stay null/evidence_missing, got %+v", l07)
		}

		// Middle turn omitting only prompt_tokens keeps completion_tokens sum but null prompt_tokens.
		var turn2 atomic.Int32
		env2 := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "linux-missing-prompt", "linux", 6)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			var chunks []string
			switch turn2.Add(1) {
			case 1:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm /var/log/evoworker/stale.tmp && chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":15}}`,
				}
			case 2:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":10,"prompt_n":30,"prompt_ms":12.0,"predicted_n":20,"predicted_ms":120.0}}`,
					`{"choices":[],"usage":{"completion_tokens":20}}`,
				}
			default:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}],"timings":{"cache_n":20,"prompt_n":30,"prompt_ms":15.0,"predicted_n":10,"predicted_ms":80.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":50,"completion_tokens":10}}`,
				}
			}
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		})
		res2 := ExecuteSingleRun(context.Background(), env2.runOpts())
		if res2.ExitCode != 0 {
			t.Fatalf("ExecuteSingleRun2 failed: %+v", res2)
		}
		if fmt.Sprint(verifyRunDir(t, *res2.EvidenceDir, true).Requests[0]["completion_tokens"]) != "45" {
			t.Fatalf("expected completion_tokens=45")
		}
		events, _, _ := evidence.ReadLogJSONL(*res2.EvidenceDir, "events.jsonl", false)
		for _, ev := range events {
			if ev["phase"] == "formal" && (ev["event_type"] == "usage" || ev["event_type"] == "lab_usage") {
				if asMap(ev["data"])["prompt_tokens"] != nil {
					t.Fatalf("formal %v prompt_tokens must stay nil when middle turn omitted it", ev["event_type"])
				}
			}
		}
	})
}
