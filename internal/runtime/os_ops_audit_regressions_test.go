package runtime

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/community"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

type cancelAfterFirstToolTurnAdapter struct {
	*adapters.LocalEngineAdapter
	onToolDone func()
}

func (a *cancelAfterFirstToolTurnAdapter) Generate(
	ctx context.Context, body map[string]any, timeout time.Duration, emit adapters.EmitFunc, beforeSend adapters.BeforeSendFunc,
) (map[string]any, error) {
	term, err := a.LocalEngineAdapter.Generate(ctx, body, timeout, emit, beforeSend)
	if err == nil && body["tools"] != nil && a.onToolDone != nil {
		// Fire parent cancel only after awaitGenerationWithCancel returns and defers genCancel().
		context.AfterFunc(ctx, a.onToolDone)
	}
	return term, err
}

func TestOSOpsNativeCancelMidStreamAndBetweenTurns(t *testing.T) {
	t.Run("mid_stream_turn2", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var turn atomic.Int32
		fix := setupNativeOSOpsFixture(t, []any{buildRuntimeOSOpsCase(t, "linux-cancel-mid", "linux", 6)}, func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
			fl, _ := w.(http.Flusher)
			if turn.Add(1) == 1 {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"checking\",\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"run_command\",\"arguments\":\"{\\\"command\\\":\\\"ls /etc/evoworker\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":20,\"prompt_ms\":5.0,\"predicted_n\":10,\"predicted_ms\":50.0}}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":10}}\n\ndata: [DONE]\n\n"))
				return
			}
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial text\"},\"finish_reason\":null}]}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			cancel()
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		})
		res := ExecuteSingleRun(ctx, fix.runOpts(ctx))
		if res.ExitCode != 130 || res.Status != "interrupted" || res.Completeness != "incomplete" {
			t.Fatalf("expected clean 130/interrupted/incomplete, got: %+v", res)
		}
		if res.EvidenceDir == nil {
			t.Fatalf("missing evidence dir: %+v", res)
		}
		td := verifyRunDir(t, *res.EvidenceDir, false)
		if td.Requests[0]["execution_state"] != "cancelled" {
			t.Fatalf("expected cancelled request state, got %v", td.Requests[0]["execution_state"])
		}
	})

	t.Run("between_turn1_and_turn2", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var toolTurns atomic.Int32
		fix := setupNativeOSOpsFixture(t, []any{buildRuntimeOSOpsCase(t, "linux-cancel-between", "linux", 6)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			toolTurns.Add(1)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"run_command\",\"arguments\":\"{\\\"command\\\":\\\"ls /etc/evoworker\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":20,\"prompt_ms\":5.0,\"predicted_n\":10,\"predicted_ms\":50.0}}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":10}}\n\ndata: [DONE]\n\n"))
		})
		opts := fix.runOpts(ctx)
		baseFactory := opts.AdapterFactory
		opts.AdapterFactory = func(cfg map[string]any, aOpts adapters.Options) (adapters.Adapter, error) {
			raw, err := baseFactory(cfg, aOpts)
			if err != nil {
				return nil, err
			}
			return &cancelAfterFirstToolTurnAdapter{
				LocalEngineAdapter: raw.(*adapters.LocalEngineAdapter),
				onToolDone:         cancel,
			}, nil
		}
		res := ExecuteSingleRun(ctx, opts)
		if res.ExitCode != 130 || res.Status != "interrupted" || res.Completeness != "incomplete" {
			t.Fatalf("expected clean 130/interrupted/incomplete, got: %+v", res)
		}
		if toolTurns.Load() != 1 {
			t.Fatalf("expected cancellation strictly between turn 1 and turn 2 (1 tool turn), got %d", toolTurns.Load())
		}
		td := verifyRunDir(t, *res.EvidenceDir, false)
		if td.Requests[0]["execution_state"] != "cancelled" {
			t.Fatalf("expected cancelled request state, got %v", td.Requests[0]["execution_state"])
		}
	})
}

func TestOSOpsNativeMultiTurnMetricsDecodeStepsMissingAndLabUsage(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	t.Run("exact_decode_steps_lab_usage_and_community_projection", func(t *testing.T) {
		var turn atomic.Int32
		fix := setupNativeOSOpsFixture(t, []any{buildRuntimeOSOpsCase(t, "linux-metrics-exact", "linux", 6)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			// 4 turns: predicted_n = 10, 15, 20, 10 (sum=55, per-turn decode steps = 9+14+19+9 = 51);
			// predicted_ms = 50, 100, 120, 80 (sum=350ms => L07 = 51 / 0.35 = 145.7142857...).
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
		res := ExecuteSingleRun(context.Background(), fix.runOpts(context.Background()))
		if res.ExitCode != 0 {
			t.Fatalf("ExecuteSingleRun failed: %+v", res)
		}
		td := verifyRunDir(t, *res.EvidenceDir, true)
		row := td.Requests[0]
		if fmt.Sprint(row["completion_tokens"]) != "55" {
			t.Fatalf("expected completion_tokens=55, got %v", row["completion_tokens"])
		}
		if ud, ok := row["usage_detail"].(map[string]any); ok && ud != nil {
			if fmt.Sprint(ud["completion_tokens"]) != "55" {
				t.Fatalf("expected usage_detail.completion_tokens=55, got %v", ud["completion_tokens"])
			}
		}
		rates := timing.EngineRates(map[string]any{
			"engine_timings":        row["engine_timings"],
			"engine_build_verified": true,
			"execution_state":       row["execution_state"],
		})
		l07, _ := rates["L07"].(map[string]any)
		wantRate := 51.0 / 0.35
		gotRate, _ := toFloat64(l07["value"])
		if fmt.Sprint(l07["processed_tokens"]) != "51" || math.Abs(gotRate-wantRate) > 1e-6 {
			t.Fatalf("L07 expected processed_tokens=51 rate=%.6f, got %+v", wantRate, l07)
		}
		proj, err := community.ProjectRunDir(*res.EvidenceDir, community.ProjectOptions{})
		if err != nil {
			t.Fatalf("ProjectRunDir: %v", err)
		}
		if proj.DecodeTPS == nil || math.Abs(*proj.DecodeTPS-wantRate) > 1e-6 {
			t.Fatalf("community projection DecodeTPS=%v, want %.6f", proj.DecodeTPS, wantRate)
		}
	})

	t.Run("partial_missing_usage_and_timings_stays_null", func(t *testing.T) {
		var turn atomic.Int32
		fix := setupNativeOSOpsFixture(t, []any{buildRuntimeOSOpsCase(t, "linux-partial-missing", "linux", 6)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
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
		res := ExecuteSingleRun(context.Background(), fix.runOpts(context.Background()))
		if res.ExitCode != 0 {
			t.Fatalf("ExecuteSingleRun failed: %+v", res)
		}
		td := verifyRunDir(t, *res.EvidenceDir, true)
		row := td.Requests[0]
		if row["completion_tokens"] != nil {
			t.Fatalf("partial missing usage must stay nil, got %v", row["completion_tokens"])
		}
		rates := timing.EngineRates(map[string]any{
			"engine_timings":        row["engine_timings"],
			"engine_build_verified": true,
			"execution_state":       row["execution_state"],
		})
		l07, _ := rates["L07"].(map[string]any)
		if l07["value"] != nil || l07["reason"] != "evidence_missing" {
			t.Fatalf("partial missing timings must stay null/evidence_missing, got %+v", l07)
		}
	})

	t.Run("empty_tool_calls_with_tool_calls_finish_reason", func(t *testing.T) {
		fix := setupNativeOSOpsFixture(t, []any{buildRuntimeOSOpsCase(t, "linux-empty-tc", "linux", 4)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":20,\"prompt_ms\":5.0,\"predicted_n\":5,\"predicted_ms\":20.0}}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n"))
		})
		res := ExecuteSingleRun(context.Background(), fix.runOpts(context.Background()))
		if res.EvidenceDir == nil {
			t.Fatalf("expected sealed evidence dir, got %+v", res)
		}
		td := verifyRunDir(t, *res.EvidenceDir, false)
		row := td.Requests[0]
		if row["execution_state"] != "failed" || row["error_category"] == nil {
			t.Fatalf("expected failed with error_category, got exec=%v err=%v", row["execution_state"], row["error_category"])
		}
	})

	t.Run("middle_turn_missing_prompt_tokens_stays_null", func(t *testing.T) {
		var turn atomic.Int32
		fix := setupNativeOSOpsFixture(t, []any{buildRuntimeOSOpsCase(t, "linux-missing-prompt", "linux", 6)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			var chunks []string
			switch turn.Add(1) {
			case 1:
				chunks = []string{
					`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm /var/log/evoworker/stale.tmp && chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`,
					`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":15}}`,
				}
			case 2:
				// Omit prompt_tokens on turn 2 while keeping completion_tokens.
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
		res := ExecuteSingleRun(context.Background(), fix.runOpts(context.Background()))
		if res.ExitCode != 0 {
			t.Fatalf("ExecuteSingleRun failed: %+v", res)
		}
		td := verifyRunDir(t, *res.EvidenceDir, true)
		if fmt.Sprint(td.Requests[0]["completion_tokens"]) != "45" {
			t.Fatalf("expected completion_tokens=45, got %v", td.Requests[0]["completion_tokens"])
		}
		events, _, err := evidence.ReadLogJSONL(*res.EvidenceDir, "events.jsonl", false)
		if err != nil {
			t.Fatalf("ReadJSONL: %v", err)
		}
		for _, ev := range events {
			if ev["phase"] != "formal" {
				continue
			}
			if et := asString(ev["event_type"]); et == "usage" || et == "lab_usage" {
				data, _ := ev["data"].(map[string]any)
				if data["prompt_tokens"] != nil {
					t.Fatalf("formal %s prompt_tokens must stay nil when a middle turn omitted it, got %v", et, data["prompt_tokens"])
				}
			}
		}
	})
}
