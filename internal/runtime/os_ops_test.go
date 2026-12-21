package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/community"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

func osSSE(delta, fr string, cacheN, pN, predN int, pMS, predMS float64, uP, uC int) []string {
	c := fmt.Sprintf(`{"choices":[{"index":0,"delta":%s,"finish_reason":%q}],"timings":{"cache_n":%d,"prompt_n":%d,"prompt_ms":%.1f,"predicted_n":%d,"predicted_ms":%.1f}}`, delta, fr, cacheN, pN, pMS, predN, predMS)
	return []string{c, fmt.Sprintf(`{"choices":[],"usage":{"prompt_tokens":%d,"completion_tokens":%d}}`, uP, uC)}
}

var (
	osTurnChmod    = osSSE(`{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm /var/log/evoworker/stale.tmp && chmod +x /opt/evoworker/bin/run.sh\"}"}}]}`, "tool_calls", 0, 30, 15, 10, 100, 30, 15)
	osTurnFixStart = osSSE(`{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]}`, "tool_calls", 10, 30, 20, 12, 120, 40, 20)
	osTurnDone     = osSSE(`{"content":"已修复。"}`, "stop", 20, 30, 10, 15, 80, 50, 10)
	osTurnLs       = osSSE(`{"tool_calls":[{"index":0,"id":"c0","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"ls /etc/evoworker\"}"}}]}`, "tool_calls", 0, 20, 10, 6, 50, 20, 10)
)

func sseTurns(turns ...[]string) func(http.ResponseWriter, *http.Request, M) {
	var idx atomic.Int32
	return func(w http.ResponseWriter, _ *http.Request, _ M) {
		writeSSE(w, turns[min(int(idx.Add(1))-1, len(turns)-1)]...)
	}
}
func setupNativeOSOpsEnv(t *testing.T, cases []any, onToolChat func(http.ResponseWriter, *http.Request, M)) localLlamaTestEnv {
	t.Helper()
	return setupLocalLlamaTestEnv(t, localLlamaOpts{bundleID: "zh-os-ops-v1", version: "1.0.0", cases: cases, maxTokens: 256, onChat: func(w http.ResponseWriter, r *http.Request, body M) bool {
		if body["tools"] == nil {
			writeSSE(w, osSSE(`{"content":"北京"}`, "stop", 0, 8, 2, 5, 10, 8, 2)...)
		} else {
			onToolChat(w, r, body)
		}
		return true
	}})
}

type cancelAfterToolAdapter struct {
	*adapters.LocalEngineAdapter
	onToolDone func()
}

func (a *cancelAfterToolAdapter) Generate(ctx context.Context, body M, timeout time.Duration, emit adapters.EmitFunc, beforeSend adapters.BeforeSendFunc) (M, error) {
	term, err := a.LocalEngineAdapter.Generate(ctx, body, timeout, emit, beforeSend)
	if err == nil && body["tools"] != nil && a.onToolDone != nil {
		context.AfterFunc(ctx, a.onToolDone)
	}
	return term, err
}

func TestRunnerOSOps(t *testing.T) {
	t.Run("native_clean_receipt_usage_and_invalid_json", func(t *testing.T) {
		script := sseTurns(
			osSSE(`{"tool_calls":[{"index":0,"id":"c0","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"unclosed"}}]}`, "length", 0, 25, 40, 8, 160, 25, 40),
			osSSE(`{"tool_calls":[{"index":0,"id":"c1a","type":"function","function":{"name":"run_command","arguments":"{\"command\": bad"}}]}`, "tool_calls", 0, 20, 10, 6, 50, 20, 10),
			osTurnChmod, osTurnFixStart, osTurnDone, osTurnChmod, osTurnFixStart,
		)
		env := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "linux-trunc", 6), buildRuntimeOSOpsCase(t, "linux-stop", 6), buildRuntimeOSOpsCase(t, "linux-max", 2)}, func(w http.ResponseWriter, r *http.Request, body M) {
			for _, mRaw := range asMapSlice(body["messages"]) {
				for _, tc := range asMapSlice(mRaw["tool_calls"]) {
					var obj M
					if json.Unmarshal([]byte(asString(asMap(tc["function"])["arguments"])), &obj) != nil {
						http.Error(w, "invalid tool args JSON", http.StatusInternalServerError)
						return
					}
				}
			}
			script(w, r, body)
		})
		res := ExecuteSingleRun(context.Background(), env.runOpts())
		assertT(t, res.ExitCode == 0 && res.Completeness == "complete", "native os_ops: %+v", res)
		wantQ, wantT := map[string]string{"linux-trunc": "fail", "linux-stop": "pass", "linux-max": "pass"}, map[string]string{"linux-trunc": "40", "linux-stop": "55", "linux-max": "35"}
		for _, req := range verifyRunDir(t, *res.EvidenceDir, true).Requests {
			cid := asString(req["case_id"])
			assertT(t, req["execution_state"] == "completed" && req["quality_state"] == wantQ[cid] && fmt.Sprint(req["completion_tokens"]) == wantT[cid], "%s: exec=%v q=%v tok=%v", cid, req["execution_state"], req["quality_state"], req["completion_tokens"])
		}
	})

	t.Run("native_cancel_mid_stream_and_between_turns", func(t *testing.T) {
		ctx1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()
		var n1, turns atomic.Int32
		env1 := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "linux-cmid", 6)}, func(w http.ResponseWriter, r *http.Request, _ M) {
			if n1.Add(1) == 1 {
				writeSSE(w, osTurnLs...)
			} else {
				writeMidStreamCancel(w, r, cancel1)
			}
		})
		r1 := ExecuteSingleRun(ctx1, env1.runOpts())
		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		env2 := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "linux-cbtw", 6)}, func(w http.ResponseWriter, _ *http.Request, _ M) { turns.Add(1); writeSSE(w, osTurnLs...) })
		opts := env2.runOpts()
		baseF := opts.AdapterFactory
		opts.AdapterFactory = func(cfg M, aOpts adapters.Options) (adapters.Adapter, error) {
			raw, err := baseF(cfg, aOpts)
			adp, _ := raw.(*adapters.LocalEngineAdapter)
			return &cancelAfterToolAdapter{adp, cancel2}, err
		}
		r2 := ExecuteSingleRun(ctx2, opts)
		assertT(t, r1.ExitCode == 130 && verifyRunDir(t, *r1.EvidenceDir, false).Requests[0]["execution_state"] == "cancelled" && r2.ExitCode == 130 && turns.Load() == 1 && verifyRunDir(t, *r2.EvidenceDir, false).Requests[0]["execution_state"] == "cancelled", "cancel: r1=%+v r2=%+v turns=%d", r1, r2, turns.Load())
	})
	t.Run("native_turn2_http_500", func(t *testing.T) {
		var n atomic.Int32
		env := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "linux-500", 4)}, func(w http.ResponseWriter, _ *http.Request, _ M) {
			if n.Add(1) == 1 {
				writeSSE(w, osTurnLs...)
			} else {
				http.Error(w, `{"error":"boom"}`, http.StatusInternalServerError)
			}
		})
		row := verifyRunDir(t, *ExecuteSingleRun(context.Background(), env.runOpts()).EvidenceDir, false).Requests[0]
		assertT(t, row["execution_state"] == "failed" && row["error_category"] == "turn_http_error" && row["raw_finish_reason"] == nil, "turn2 500: %+v", row)
	})
	if testing.Short() {
		return
	}
	t.Run("prism_e2e_and_exact_decode_steps_partial_usage", func(t *testing.T) {
		env, ws := setupPrismTestEnv(t, 0), t.TempDir()
		writeJSONFile(t, env.bundlePath, M{"schema_version": int64(3), "bundle_id": "test-prism-v3", "version": "3.1.0", "language": "zh-CN", "license_note": "MIT", "task_protocol": "quality", "answer_policy": testAnswerPolicy, "cases": []any{buildRuntimeOSOpsCase(t, "l-stop", 6), buildRuntimeOSOpsCase(t, "l-max", 2)}})
		pScript := sseTurns(append([]string{`{"choices":[{"index":0,"delta":{"reasoning_content":"inspect"},"finish_reason":null}]}`}, osTurnChmod...), osTurnFixStart, osTurnDone, osTurnChmod, osTurnFixStart)
		env.server.onChat = func(w http.ResponseWriter, r *http.Request, body M) bool {
			if body["tools"] == nil {
				return false
			}
			pScript(w, r, body)
			return true
		}
		wdb, _ := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
		defer func() { _ = wdb.Close() }()
		pr := ExecuteSingleRun(context.Background(), env.singleOpts(func(o *SingleRunOptions) { o.WorkspaceDB = wdb }))
		assertT(t, pr.ExitCode == 0 && len(verifyRunDir(t, *pr.EvidenceDir, true).Requests) == 2, "prism os_ops: %+v", pr)
		envM := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "l-exact", 6)}, sseTurns(osTurnLs, osTurnChmod, osTurnFixStart, osTurnDone))
		rm := ExecuteSingleRun(context.Background(), envM.runOpts())
		row, wantRate := verifyRunDir(t, *rm.EvidenceDir, true).Requests[0], 51.0/0.35
		l07 := asMap(timing.EngineRates(M{"engine_timings": row["engine_timings"], "engine_build_verified": true, "execution_state": row["execution_state"]})["L07"])
		gotRate, _ := asFloat64(l07["value"])
		proj, _ := community.ProjectRunDir(*rm.EvidenceDir, community.ProjectOptions{})
		assertT(t, fmt.Sprint(l07["processed_tokens"]) == "51" && math.Abs(gotRate-wantRate) <= 1e-6 && proj.DecodeTPS != nil && math.Abs(*proj.DecodeTPS-wantRate) <= 1e-6, "exact L07/community: %+v %v", l07, proj.DecodeTPS)
		envP := setupNativeOSOpsEnv(t, []any{buildRuntimeOSOpsCase(t, "l-noprompt", 6)}, sseTurns(osTurnChmod, []string{osTurnFixStart[0], `{"choices":[],"usage":{"completion_tokens":20}}`}, osTurnDone))
		rp := ExecuteSingleRun(context.Background(), envP.runOpts())
		evs, _, _ := evidence.ReadLogJSONL(*rp.EvidenceDir, "events.jsonl", false)
		assertT(t, fmt.Sprint(verifyRunDir(t, *rp.EvidenceDir, false).Requests[0]["completion_tokens"]) == "45", "expected completion_tokens=45")
		for _, e := range evs {
			assertT(t, !(e["phase"] == "formal" && (e["event_type"] == "usage" || e["event_type"] == "lab_usage") && asMap(e["data"])["prompt_tokens"] != nil), "prompt_tokens must stay nil: %+v", e)
		}
	})
}

type scriptedFRAdapter struct {
	*adapters.LocalEngineAdapter
	fr   string
	last *adapters.ResponseState
}

func (a *scriptedFRAdapter) ObservationMode() string            { return "idle" }
func (a *scriptedFRAdapter) HaltOnFailed() bool                 { return false }
func (a *scriptedFRAdapter) LastState() *adapters.ResponseState { return a.last }
func (a *scriptedFRAdapter) WaitIdle(context.Context, time.Duration, adapters.ObserveFunc) (bool, error) {
	return true, nil
}
func (a *scriptedFRAdapter) Generate(_ context.Context, _ M, _ time.Duration, emit adapters.EmitFunc, beforeSend adapters.BeforeSendFunc) (M, error) {
	if beforeSend != nil && !beforeSend(300) {
		return nil, nil
	}
	fc := int64(310)
	_ = emit("arrival_capture", M{"streaming": true, "source": "decoded_delta"}, 300)
	_ = emit("http_response", M{"status_code": int64(200)}, 305)
	_ = emit("usage", M{"prompt_tokens": int64(10), "completion_tokens": int64(4), "source": "endpoint.usage", "scope": "completion_tokens"}, 350)
	a.last = &adapters.ResponseState{TSendNS: 300, TFirstContentNS: &fc}
	return M{"execution_state": "completed", "raw_finish_reason": a.fr, "content": "final", "t_send_ns": int64(300), "t_first_content_ns": fc, "t_terminal_ns": int64(350), "completion_tokens": int64(4), "token_source": "endpoint.usage", "token_scope": "completion_tokens"}, nil
}

func TestOSOpsEpisodeUnitInvariants(t *testing.T) {
	for range 8 {
		b, m, a := evidence.MonotonicNS(), adapters.MonotonicNS(), evidence.MonotonicNS()
		assertT(t, m >= b && m <= a, "monotonic drift: %d not in [%d,%d]", m, b, a)
	}
	baseAdp, err := adapters.NewLocalEngineAdapter("http://127.0.0.1:8080", adapters.Options{})
	mustNoErr(t, err)
	defer baseAdp.Close()
	caseDoc, ws, sSHA := buildRuntimeOSOpsCase(t, "linux-inv", 4), t.TempDir(), scoring.ScorerHash(scoring.ScorerVersion)
	lk, _ := hostlock.Acquire(filepath.Join(ws, hostlock.LockFileName), filepath.Join(ws, hostlock.StateFileName))
	defer lk.Release()
	cfg := M{"engine": M{"adapter": adapters.LocalOpenAIAdapterID, "served_model": "m"}, "endpoint": M{"url": "http://127.0.0.1:8080", "server_pid": int64(12345), "process_start_ticks": int64(999)}, "model": M{"display_name": "m"}, "generation": M{"max_tokens": int64(16), "temperature": 0.0}, "execution": M{"idle_wait_seconds": 1.0, "request_timeout_seconds": 5.0}}
	for i, tc := range []struct {
		fr, exec string
		cat      any
		proto    bool
	}{
		{"stop", "completed", nil, true}, {"length", "completed", nil, true},
		{"tool_calls", "failed", "empty_tool_calls", false}, {"content_filter", "failed", "unexpected_finish_reason", false},
		{"", "failed", "missing_or_unexpected_finish_reason", false},
	} {
		j := openMinimalTestJournal(t, ws, fmt.Sprintf("20261220T000001Z-%032x", i+1), adapters.LocalOpenAIAdapterID, []any{caseDoc})
		now, pIdx := int64(100), 0
		rq, _ := newTrialRequests(&trialRequests{Store: j, Lock: lk, Config: cfg, Bundle: M{"cases": []any{caseDoc}, "answer_policy": testAnswerPolicy}, ScorerSHA256: sSHA, Selected: []string{"linux-inv"}, clockNS: func() int64 { now += 10; return now }, TrialScopedDirty: true, Adapter: &scriptedFRAdapter{LocalEngineAdapter: baseAdp, fr: tc.fr}})
		term, err := rq.runOSOpsEpisode(context.Background(), "formal", caseDoc, &pIdx, true, nil)
		assertT(t, err == nil && term["execution_state"] == tc.exec && term["protocol_complete"] == tc.proto && (tc.cat == nil || term["error_category"] == tc.cat), "fr=%q got=%+v err=%v", tc.fr, term, err)
		jC := openMinimalTestJournal(t, ws, fmt.Sprintf("20261220T000002Z-%032x", i+1), adapters.LocalOpenAIAdapterID, []any{caseDoc})
		_, proto, _ := newOSOpsEpisodeEmitter(jC, "formal", jC.RunID()+"-f-1", false, nil).emitCompletedClose(500, 100, tc.fr)
		assertT(t, proto == (tc.fr == "stop" || tc.fr == "length"), "emitCompletedClose(%q) proto=%v", tc.fr, proto)
	}
	emU := newOSOpsEpisodeEmitter(nil, "formal", "k", false, nil)
	emU.observeUsage(M{"prompt_tokens": int64(25), "completion_tokens": int64(3)})
	emU.observeUsage(M{"completion_tokens": int64(7)})
	assertT(t, !emU.turn.hasPrompt && emU.turn.promptTokens == 0 && emU.turn.compTokens == 7, "stale prompt_tokens: %+v", emU.turn)
	j4 := openMinimalTestJournal(t, ws, "20261220T000004Z-"+strings.Repeat("c", 32), adapters.PrismAdapterID, []any{caseDoc})
	sendNS, fcNS, faNS := int64(100), int64(500), int64(600)
	rq4 := &trialRequests{Store: j4, Adapter: &scriptedFRAdapter{LocalEngineAdapter: baseAdp, last: &adapters.ResponseState{TFirstContentNS: &fcNS, TFirstAnswerNS: &faNS}}, clockNS: func() int64 { return 200 }, TrialScopedDirty: true}
	rq4.SetCancellationReason("user_cancelled")
	rq4.handleOSOpsCancelled("formal", j4.RunID()+"-f-1", &sendNS, sendNS, newOSOpsEpisodeEmitter(j4, "formal", j4.RunID()+"-f-1", false, nil), nil, 1)
	_, _ = j4.Seal(evidence.TrialSealOptions{})
	evs4, _, _ := evidence.ReadLogJSONL(j4.Dir(), "events.jsonl", false)
	for _, e := range evs4 {
		if e["event_type"] == "request_finished" {
			mono, _ := strictInt64(e["monotonic_ns"])
			tTerm, _ := strictInt64(asMap(e["data"])["t_terminal_ns"])
			assertT(t, mono >= tTerm && tTerm == faNS, "cancel clamp: mono=%d tTerm=%d want=%d", mono, tTerm, faNS)
		}
	}
}
