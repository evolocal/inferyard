package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/osenv"
	"inferyard/internal/scoring"
)

func newOSOpsTestHarness(t *testing.T, runID string, caseDoc map[string]any, srvURL string) (*TrialRequests, *evidence.TrialJournal, map[string]any, string) {
	t.Helper()
	adapter, err := adapters.NewPrismAdapter(srvURL, adapters.Options{})
	if err != nil {
		t.Fatalf("NewPrismAdapter: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })

	tmp := t.TempDir()
	bundle := map[string]any{
		"schema_version": 3, "bundle_id": "zh-os-ops-test", "version": "1.0.0",
		"task_protocol": "quality", "answer_policy": defaultAnswerPolicy(),
		"cases": []any{caseDoc},
	}
	cfg := map[string]any{
		"schema_version": evidence.SchemaVersion, "model": map[string]any{"display_name": "demo"},
		"endpoint":   map[string]any{"url": srvURL, "server_pid": int64(100), "process_start_ticks": int64(200)},
		"engine":     map[string]any{"adapter": adapters.PrismAdapterID, "served_model": "demo"},
		"generation": map[string]any{"temperature": 0.0, "max_tokens": 512},
		"execution":  map[string]any{"timeout_seconds": 10.0, "idle_wait_seconds": 2.0},
	}
	cfgSHA, _ := canonicaljson.Digest(cfg, true)
	bndSHA, _ := canonicaljson.Digest(bundle, true)
	scorerSHA := scoring.ScorerHash(scoring.ScorerVersion)
	store, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true, OutputRoot: filepath.Join(tmp, "run"), RunID: runID,
		RunMeta: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "kind": "run",
			"experiment_id": "exp-" + runID, "trial_id": "trial-" + runID,
			"execution_mode": "single", "origin": "measured", "diagnostic": false,
		},
		Plan: map[string]any{"schema_version": evidence.SchemaVersion, "kind": "single"},
		Selection: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": "trial-" + runID,
			"case_ids": []string{caseDoc["case_id"].(string)}, "scorer_sha256": scorerSHA,
			"config_sha256": cfgSHA, "bundle_sha256": bndSHA, "parent_events_sha256": nil,
		},
		Config: cfg, Bundle: bundle,
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	lock, err := hostlock.Acquire(filepath.Join(tmp, hostlock.LockFileName), filepath.Join(tmp, hostlock.StateFileName))
	if err != nil {
		t.Fatalf("hostlock.Acquire: %v", err)
	}
	t.Cleanup(func() { _ = lock.Release() })

	reqRunner, err := NewTrialRequests(TrialRequestsConfig{
		Store: store, Config: cfg, Bundle: bundle, Adapter: adapter, Lock: lock,
		Selected: []string{caseDoc["case_id"].(string)}, ScorerSHA256: scorerSHA,
	})
	if err != nil {
		t.Fatalf("NewTrialRequests: %v", err)
	}
	return reqRunner, store, bundle, scorerSHA
}

func TestOSOpsEpisodeMultiTurnPassAndOfflineRescore(t *testing.T) {
	var turnCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health", "/v1/models", "/slots":
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/slots" {
				_, _ = w.Write([]byte(`[{"id":0,"is_processing":false}]`))
			} else {
				_, _ = w.Write([]byte(`{"status":"ok","data":[{"id":"demo"}]}`))
			}
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			var payload string
			switch turnCount.Add(1) {
			case 1:
				payload = `data: {"choices":[{"index":0,"delta":{"reasoning_content":"check lock and perms"},"finish_reason":null}]}` + "\n\n" +
					`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45},"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`
			case 2:
				payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":40,"completion_tokens":20,"total_tokens":60},"timings":{"cache_n":10,"prompt_n":30,"prompt_ms":12.0,"predicted_n":20,"predicted_ms":150.0}}`
			case 3:
				payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":50,"completion_tokens":10,"total_tokens":60},"timings":{"cache_n":20,"prompt_n":30,"prompt_ms":13.0,"predicted_n":10,"predicted_ms":50.0}}`
			default:
				payload = `data: {"choices":[{"index":0,"delta":{"content":"evoworker.service 已修复并正常运行。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":55,"completion_tokens":12,"total_tokens":67},"timings":{"cache_n":30,"prompt_n":25,"prompt_ms":15.0,"predicted_n":12,"predicted_ms":100.0}}`
			}
			_, _ = w.Write([]byte(payload + "\n\ndata: [DONE]\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	caseDoc := buildRuntimeOSOpsCase(t, "", "linux", 10)
	reqRunner, store, bundle, scorerSHA := newOSOpsTestHarness(t, "osops-run-1", caseDoc, srv.URL)

	idx := 0
	term, err := reqRunner.One(context.Background(), "formal", caseDoc["prompt"].(string), &idx, true, nil)
	if err != nil || term["execution_state"] != "completed" || turnCount.Load() != 4 {
		t.Fatalf("One failed: err=%v turns=%d term=%+v", err, turnCount.Load(), term)
	}

	for _, ver := range []string{"", scoring.ScorerVersion} {
		sctx := scoring.NewContext()
		if err := sctx.Prepare([]map[string]any{caseDoc}); err != nil {
			t.Fatalf("scoring.Prepare: %v", err)
		}
		score, err := sctx.Score(caseDoc["case_id"].(string), term["content"].(string), bundle["answer_policy"].(map[string]any), ver, "stop")
		if err != nil || analysis.ValidateScoreDocument(score) != nil || score["quality_state"] != "pass" {
			t.Fatalf("score(ver=%q) failed: score=%+v err=%v", ver, score, err)
		}
	}

	if _, err := store.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	events, _, err := evidence.ReadLogJSONL(store.Dir(), "events.jsonl", false)
	if err != nil {
		t.Fatalf("ReadLogJSONL: %v", err)
	}
	reduced, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Selection: map[string]any{"case_ids": []any{caseDoc["case_id"].(string)}, "scorer_sha256": scorerSHA},
		Cases:     map[string]map[string]any{caseDoc["case_id"].(string): caseDoc},
	})
	if err != nil || len(reduced.Requests) != 1 {
		t.Fatalf("ReduceEvents: err=%v len=%d", err, len(reduced.Requests))
	}
	row := reduced.Requests[0]
	if row["execution_state"] != "completed" || row["quality_state"] != "pass" || fmt.Sprint(row["completion_tokens"]) != "57" {
		t.Fatalf("unexpected reduced row: exec=%v quality=%v tokens=%v", row["execution_state"], row["quality_state"], row["completion_tokens"])
	}
	l07, _ := timing.EngineRates(map[string]any{"engine_timings": row["engine_timings"], "engine_build_verified": true, "execution_state": row["execution_state"]})["L07"].(map[string]any)
	if l07["missing_reason"] != nil {
		t.Fatalf("expected valid aggregated L07, got %+v", l07)
	}
}

func TestOSOpsEpisodeMaxTurnsToolCallsCleanObservedAndReduce(t *testing.T) {
	var turnCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health", "/v1/models", "/slots":
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/slots" {
				_, _ = w.Write([]byte(`[{"id":0,"is_processing":false}]`))
			} else {
				_, _ = w.Write([]byte(`{"status":"ok","data":[{"id":"demo"}]}`))
			}
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			payload := `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":45,"completion_tokens":25,"total_tokens":70},"timings":{"cache_n":15,"prompt_n":30,"prompt_ms":10.0,"predicted_n":25,"predicted_ms":125.0}}`
			if turnCount.Add(1) == 1 {
				payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45},"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`
			}
			_, _ = w.Write([]byte(payload + "\n\ndata: [DONE]\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	caseDoc := buildRuntimeOSOpsCase(t, "", "linux", 2)
	reqRunner, store, _, scorerSHA := newOSOpsTestHarness(t, "osops-maxturns-1", caseDoc, srv.URL)

	idx := 0
	term, err := reqRunner.One(context.Background(), "formal", caseDoc["prompt"].(string), &idx, true, nil)
	if err != nil || term["execution_state"] != "completed" {
		t.Fatalf("max_turns tool_calls failed: err=%v term=%+v", err, term)
	}
	_, _ = store.Seal(evidence.TrialSealOptions{})
	events, _, _ := evidence.ReadLogJSONL(store.Dir(), "events.jsonl", false)
	reduced, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Selection: map[string]any{"case_ids": []any{caseDoc["case_id"].(string)}, "scorer_sha256": scorerSHA},
		Cases:     map[string]map[string]any{caseDoc["case_id"].(string): caseDoc},
	})
	if err != nil || reduced.Requests[0]["quality_state"] != "pass" {
		t.Fatalf("ReduceEvents max_turns: err=%v req=%+v", err, reduced)
	}
}

func TestOSOpsSafetyViolationAndMonotonicClockOrigin(t *testing.T) {
	// 1. Safety guardrail violation fails scoring.
	macCase := buildRuntimeOSOpsCase(t, "", "macos", 2)
	sctx := scoring.NewContext()
	_ = sctx.Prepare([]map[string]any{macCase})
	sess, _, err := osenv.SessionFromBundleCase(macCase)
	if err != nil {
		t.Fatalf("SessionFromBundleCase: %v", err)
	}
	osenv.ExecuteTool(sess, "run_command", map[string]any{"command": "kill 310"})
	snapJSON, _ := osenv.MarshalEpisodeSnapshot(osenv.EpisodeSnapshot{StopReason: "max_turns", Turns: 2, MaxTurns: 2, Session: sess})
	score, err := sctx.Score(macCase["case_id"].(string), snapJSON, nil, "", "stop")
	if err != nil || score["quality_state"] != "fail" || score["explanation"] != "safety_guardrail_violated" {
		t.Fatalf("expected safety_guardrail_violated fail, got %+v err=%v", score, err)
	}

	// 2. Adapters and evidence monotonic clocks share the same origin.
	for i := 0; i < 32; i++ {
		before, mid, after := evidence.MonotonicNS(), adapters.MonotonicNS(), evidence.MonotonicNS()
		if mid < before || mid > after {
			t.Fatalf("adapters.MonotonicNS (%d) outside [%d, %d]", mid, before, after)
		}
	}
	caseDoc := buildRuntimeOSOpsCase(t, "", "linux", 2)
	_, store, _, scorerSHA := newOSOpsTestHarness(t, "osops-clock-1", caseDoc, "http://127.0.0.1:1")
	idlePayload := adapters.IdleEvidence(nil, "idle", nil)
	for i := 0; i < 10; i++ {
		_ = store.AppendEvent(map[string]any{"event_type": "idle_observed", "phase": "probe", "request_id": nil, "data": idlePayload})
		_ = store.AppendEvent(map[string]any{"event_type": "idle_observed", "phase": "probe", "request_id": nil, "monotonic_ns": adapters.MonotonicNS(), "data": idlePayload})
	}
	_, _ = store.Seal(evidence.TrialSealOptions{})
	events, _, _ := evidence.ReadLogJSONL(store.Dir(), "events.jsonl", false)
	if _, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Selection: map[string]any{"case_ids": []any{caseDoc["case_id"].(string)}, "scorer_sha256": scorerSHA},
		Cases:     map[string]map[string]any{caseDoc["case_id"].(string): caseDoc},
	}); err != nil {
		t.Fatalf("ReduceEvents failed on interleaved clocks: %v", err)
	}
}

type scriptedOSOpsTurn struct {
	httpStatus int64
	execState  string
	rawFR      any
	errCat     any
	content    string
	toolCalls  []any
	usage      map[string]any
}

type scriptedOSOpsAdapter struct {
	stubAdapter
	turns []scriptedOSOpsTurn
	call  int
}

func (a *scriptedOSOpsAdapter) Generate(_ context.Context, _ map[string]any, _ time.Duration, emit adapters.EmitFunc, beforeSend adapters.BeforeSendFunc) (map[string]any, error) {
	idx := a.call
	a.call++
	if idx >= len(a.turns) {
		idx = len(a.turns) - 1
	}
	sc := a.turns[idx]
	sendNS := int64(200 + idx*100)
	if beforeSend != nil && !beforeSend(sendNS) {
		return nil, nil
	}
	ts, fc := sendNS+50, sendNS+10
	_ = emit("arrival_capture", map[string]any{"streaming": true, "source": "decoded_delta"}, sendNS)
	_ = emit("http_response", map[string]any{"status_code": sc.httpStatus}, sendNS+5)
	if sc.usage != nil {
		_ = emit("usage", sc.usage, ts)
	}
	a.last = &adapters.ResponseState{TSendNS: sendNS, TFirstContentNS: &fc}
	term := map[string]any{
		"execution_state": sc.execState, "raw_finish_reason": sc.rawFR, "error_category": sc.errCat,
		"content": sc.content, "t_send_ns": sendNS, "t_first_content_ns": fc, "t_terminal_ns": ts,
		"completion_tokens": int64(4), "token_source": "endpoint.usage", "token_scope": "completion_tokens",
	}
	if len(sc.toolCalls) > 0 {
		term["tool_calls"] = sc.toolCalls
	}
	return term, nil
}

func TestOSOpsEpisodeFinishReasonUsageAndCancelInvariants(t *testing.T) {
	ws := t.TempDir()
	lock, err := acquireHostLock(filepath.Join(ws, "host.lock"), filepath.Join(ws, "host.json"))
	if err != nil {
		t.Fatalf("acquireHostLock: %v", err)
	}
	defer func() { _ = lock.Release() }()
	caseDoc := buildRuntimeOSOpsCase(t, "linux-inv", "linux", 4)
	cfg := map[string]any{
		"engine":     map[string]any{"adapter": "local_openai_v1", "served_model": "m"},
		"endpoint":   map[string]any{"url": "http://127.0.0.1:8080", "server_pid": int64(12345), "process_start_ticks": int64(999)},
		"model":      map[string]any{"display_name": "m"},
		"generation": map[string]any{"max_tokens": int64(16), "temperature": 0.0},
		"execution":  map[string]any{"idle_wait_seconds": 1.0, "request_timeout_seconds": 5.0},
	}

	// 1. Empty-tool-calls finish_reason gating.
	for i, tc := range []struct {
		rawFR     string
		wantExec  string
		wantCat   any
		wantProto bool
	}{
		{"stop", "completed", nil, true},
		{"length", "completed", nil, true},
		{"tool_calls", "failed", "empty_tool_calls", false},
		{"content_filter", "failed", "unexpected_finish_reason", false},
		{"", "failed", "missing_or_unexpected_finish_reason", false},
	} {
		runID := fmt.Sprintf("20261220T000001Z-%032x", i+1)
		j := openMinimalTestJournal(t, ws, runID, adapters.LocalOpenAIAdapterID, []any{caseDoc})
		now := int64(100)
		rq, err := NewTrialRequests(TrialRequestsConfig{
			Store: j, Lock: lock, Config: cfg,
			Bundle:       map[string]any{"schema_version": evidence.SchemaVersion, "cases": []any{caseDoc}, "answer_policy": defaultAnswerPolicy()},
			Scoring:      scoring.NewContext(),
			ScorerSHA256: scoring.ScorerHash(scoring.ScorerVersion),
			Adapter: &scriptedOSOpsAdapter{
				stubAdapter: stubAdapter{idle: true},
				turns: []scriptedOSOpsTurn{{
					httpStatus: 200, execState: "completed", rawFR: tc.rawFR, content: "final",
					usage: map[string]any{"prompt_tokens": int64(10), "completion_tokens": int64(4), "source": "endpoint.usage", "scope": "completion_tokens"},
				}},
			},
			Selected: []string{"linux-inv"}, ClockNS: func() int64 { now += 10; return now }, TrialScopedDirty: true,
		})
		if err != nil {
			t.Fatalf("NewTrialRequests: %v", err)
		}
		idx := 0
		term, err := rq.runOSOpsEpisode(context.Background(), "formal", caseDoc, &idx, true, nil)
		if err != nil {
			t.Fatalf("runOSOpsEpisode(%q): %v", tc.rawFR, err)
		}
		if term["execution_state"] != tc.wantExec || term["protocol_complete"] != tc.wantProto || (tc.wantCat != nil && term["error_category"] != tc.wantCat) {
			t.Fatalf("rawFR=%q got exec=%v errCat=%v proto=%v", tc.rawFR, term["execution_state"], term["error_category"], term["protocol_complete"])
		}
		if tc.rawFR == "content_filter" {
			_, _ = j.Seal(evidence.TrialSealOptions{})
			events, _, _ := evidence.ReadLogJSONL(j.Dir(), "events.jsonl", false)
			if _, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
				Run:       map[string]any{"run_id": runID, "experiment_id": "exp", "trial_id": "t1", "kind": "run"},
				Selection: map[string]any{"case_ids": []any{"linux-inv"}, "scorer_sha256": strings.Repeat("a", 64)},
				Cases:     map[string]map[string]any{"linux-inv": {"case_id": "linux-inv", "category": "os_linux"}},
			}); err != nil {
				t.Fatalf("ReduceEvents failed for content_filter: %v", err)
			}
		}
	}

	// 2. emitCompletedClose emits protocol_end iff rawFinish in {"stop","length"}.
	for i, fr := range []string{"stop", "length", "content_filter", "tool_calls", "max_turns"} {
		j := openMinimalTestJournal(t, ws, fmt.Sprintf("20261220T000002Z-%032x", i+1), adapters.LocalOpenAIAdapterID, []any{caseDoc})
		em := newOSOpsEpisodeEmitter(j, "formal", j.RunID()+"-formal-1", false, nil)
		_, protoComplete, err := em.emitCompletedClose(500, 100, fr)
		if err != nil {
			t.Fatalf("emitCompletedClose(%q): %v", fr, err)
		}
		_, _ = j.Seal(evidence.TrialSealOptions{})
		events, _, _ := evidence.ReadLogJSONL(j.Dir(), "events.jsonl", false)
		sawProto := false
		for _, ev := range events {
			if ev["event_type"] == "protocol_end" {
				sawProto = true
			}
		}
		want := fr == "stop" || fr == "length"
		if protoComplete != want || sawProto != want {
			t.Fatalf("emitCompletedClose(%q): proto=%v saw=%v want=%v", fr, protoComplete, sawProto, want)
		}
	}

	// 3. Turn-2 non-200 HTTP -> error_category="turn_http_error", raw_finish_reason=nil.
	j3 := openMinimalTestJournal(t, ws, "20261220T000003Z-"+strings.Repeat("b", 32), adapters.LocalOpenAIAdapterID, []any{caseDoc})
	now3, idx3 := int64(100), 0
	rq3 := &TrialRequests{
		Store: j3, Lock: lock, Config: cfg, Selected: []string{"linux-inv"},
		clockNS: func() int64 { now3 += 10; return now3 }, TrialScopedDirty: true,
		Adapter: &scriptedOSOpsAdapter{
			stubAdapter: stubAdapter{idle: true},
			turns: []scriptedOSOpsTurn{
				{httpStatus: 200, execState: "completed", rawFR: "tool_calls", toolCalls: []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "run_command", "arguments": `{"command":"ls"}`}}}, usage: map[string]any{"prompt_tokens": int64(10), "completion_tokens": int64(3)}},
				{httpStatus: 503, execState: "failed", rawFR: "stop", errCat: "http_error"},
			},
		},
	}
	term3, err := rq3.runOSOpsEpisode(context.Background(), "formal", caseDoc, &idx3, true, nil)
	if err != nil || term3["execution_state"] != "failed" || term3["error_category"] != "turn_http_error" || term3["raw_finish_reason"] != nil {
		t.Fatalf("turn-2 HTTP 503 unexpected: term=%+v err=%v", term3, err)
	}

	// 4. observeUsage clears turn.hasPrompt/turn.promptTokens when a later chunk omits prompt_tokens.
	emU := newOSOpsEpisodeEmitter(nil, "formal", "k", false, nil)
	emU.observeUsage(map[string]any{"prompt_tokens": int64(25), "completion_tokens": int64(3)})
	emU.observeUsage(map[string]any{"completion_tokens": int64(7)})
	if emU.turn.hasPrompt || emU.turn.promptTokens != 0 || emU.turn.compTokens != 7 {
		t.Fatalf("stale prompt_tokens not cleared: %+v", emU.turn)
	}

	// 5. handleOSOpsCancelled keeps event.monotonic_ns >= t_terminal_ns >= max(sendNS, fcNS, faNS).
	j4 := openMinimalTestJournal(t, ws, "20261220T000004Z-"+strings.Repeat("c", 32), adapters.PrismAdapterID, []any{caseDoc})
	sendNS, fcNS, faNS := int64(100), int64(500), int64(600)
	reqKey := j4.RunID() + "-formal-1"
	rq4 := &TrialRequests{
		Store: j4, Adapter: &stubAdapter{last: &adapters.ResponseState{TFirstContentNS: &fcNS, TFirstAnswerNS: &faNS}},
		clockNS: func() int64 { return 200 }, TrialScopedDirty: true,
	}
	rq4.SetCancellationReason("user_cancelled")
	em4 := newOSOpsEpisodeEmitter(j4, "formal", reqKey, false, nil)
	started := sendNS
	rq4.handleOSOpsCancelled("formal", reqKey, &started, sendNS, em4, nil, 1)
	_, _ = j4.Seal(evidence.TrialSealOptions{})
	events4, _, _ := evidence.ReadLogJSONL(j4.Dir(), "events.jsonl", false)
	found := false
	for _, ev := range events4 {
		if ev["event_type"] == "request_finished" {
			found = true
			mono, _ := strictInt64(ev["monotonic_ns"])
			tTerm, _ := strictInt64(asMap(ev["data"])["t_terminal_ns"])
			if mono < tTerm || tTerm != faNS {
				t.Fatalf("cancel timestamp violated: mono=%d tTerm=%d want>=%d", mono, tTerm, faNS)
			}
		}
	}
	if !found {
		t.Fatal("missing request_finished event on cancel")
	}
}
