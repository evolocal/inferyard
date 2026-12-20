package runtime

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/adapters"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

type propOSOpsTurnScript struct {
	httpStatus int64
	execState  string
	rawFR      any
	errCat     any
	content    string
	toolCalls  []any
	usage      map[string]any
}

type propOSOpsAdapter struct {
	adapters.Adapter
	turns []propOSOpsTurnScript
	call  int
	last  *adapters.ResponseState
}

func (a *propOSOpsAdapter) ObservationMode() string { return "idle" }
func (a *propOSOpsAdapter) HaltOnFailed() bool      { return false }
func (a *propOSOpsAdapter) SetCaptureArrivals(bool) {}
func (a *propOSOpsAdapter) SetCacheProtocol(string) {}
func (a *propOSOpsAdapter) LastState() *adapters.ResponseState {
	return a.last
}
func (a *propOSOpsAdapter) WaitIdle(context.Context, time.Duration, adapters.ObserveFunc) (bool, error) {
	return true, nil
}
func (a *propOSOpsAdapter) WaitReady(context.Context, time.Duration, adapters.ObserveFunc) (bool, error) {
	return true, nil
}
func (a *propOSOpsAdapter) RequestBody(cfg map[string]any, _ string, stream bool) map[string]any {
	return map[string]any{
		"model":      asString(asMap(cfg["engine"])["served_model"]),
		"stream":     stream,
		"generation": cfg["generation"],
	}
}
func (a *propOSOpsAdapter) Generate(
	_ context.Context,
	_ map[string]any,
	_ time.Duration,
	emit adapters.EmitFunc,
	beforeSend adapters.BeforeSendFunc,
) (map[string]any, error) {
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
	ts := sendNS + 50
	_ = emit("arrival_capture", map[string]any{"streaming": true, "source": "decoded_delta"}, sendNS)
	_ = emit("http_response", map[string]any{"status_code": sc.httpStatus}, sendNS+5)
	if sc.usage != nil {
		_ = emit("usage", sc.usage, ts)
	}
	fc := sendNS + 10
	a.last = &adapters.ResponseState{TSendNS: sendNS, TFirstContentNS: &fc}
	term := map[string]any{
		"execution_state":    sc.execState,
		"raw_finish_reason":  sc.rawFR,
		"error_category":     sc.errCat,
		"content":            sc.content,
		"t_send_ns":          sendNS,
		"t_first_content_ns": fc,
		"t_terminal_ns":      ts,
		"completion_tokens":  int64(4),
		"token_source":       "endpoint.usage",
		"token_scope":        "completion_tokens",
	}
	if len(sc.toolCalls) > 0 {
		term["tool_calls"] = sc.toolCalls
	}
	return term, nil
}

func openPropOSOpsJournal(t *testing.T, root, runID string, caseDoc map[string]any) *evidence.TrialJournal {
	t.Helper()
	zeroHash := strings.Repeat("a", 64)
	cid := asString(caseDoc["case_id"])
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot:         root,
		RunID:              runID,
		RunMeta: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "experiment_id": "exp",
			"trial_id": "t1", "kind": "run", "execution_mode": "single", "origin": "measured",
		},
		Plan: map[string]any{
			"schema_version": evidence.SchemaVersion, "plan_sha256": zeroHash,
			"experiment": map[string]any{"experiment_id": "exp"},
		},
		Selection: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": "t1",
			"case_ids": []string{cid}, "scorer_sha256": zeroHash,
		},
		Config: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"engine":         map[string]any{"adapter": "local_openai_v1", "served_model": "m"},
			"model":          map[string]any{"display_name": "m"},
			"generation":     map[string]any{"max_tokens": int64(16), "temperature": 0.0},
			"execution":      map[string]any{"idle_wait_seconds": 1.0, "request_timeout_seconds": 5.0},
		},
		Bundle: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"cases":          []any{caseDoc},
		},
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	return j
}

// INF-696-runtime-03: os_ops_episode_finish_reason_turn_http_usage_and_cancel_monotonicity
func TestPropOSOpsEpisodeFinishReasonTurnHTTPUsageAndCancelMonotonicity(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	lock, err := acquireHostLock(filepath.Join(ws, "host.lock"), filepath.Join(ws, "host.json"))
	if err != nil {
		t.Fatalf("acquireHostLock: %v", err)
	}
	defer func() { _ = lock.Release() }()

	finishReasons := []string{"stop", "length", "content_filter", "tool_calls", "", "unknown"}
	non200Codes := []int64{400, 401, 403, 429, 500, 502, 503}
	caseDoc := buildRuntimeOSOpsCase(t, "linux-prop", "linux", 4)
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		iterRoot := filepath.Join(ws, fmt.Sprintf("i%d", iter))

		// (1) Empty-tool-calls final turn finish_reason gating in runOSOpsEpisode.
		rawFR := rapid.SampledFrom(finishReasons).Draw(rt, "rawFR")
		runID1 := fmt.Sprintf("20261220T000001Z-%032x", iter*3+1)
		j1 := openPropOSOpsJournal(t, iterRoot, runID1, caseDoc)
		scorerSHA := scoring.ScorerHash(scoring.ScorerVersion)
		now := int64(100)
		rq1, nErr := NewTrialRequests(TrialRequestsConfig{
			Store: j1,
			Lock:  lock,
			Bundle: map[string]any{
				"schema_version": evidence.SchemaVersion,
				"cases":          []any{caseDoc},
				"answer_policy": map[string]any{
					"unicode_normalization": "none",
					"instruction_newlines":  "crlf_to_lf",
					"strip_line_edges":      true,
					"ignore_empty_lines":    true,
					"reasoning":             "separate_channel_excluded_content_unchanged",
				},
			},
			Scoring:      scoring.NewContext(),
			ScorerSHA256: scorerSHA,
			Config: map[string]any{
				"engine":     map[string]any{"adapter": "local_openai_v1", "served_model": "m"},
				"endpoint":   map[string]any{"url": "http://127.0.0.1:8080", "server_pid": int64(12345), "process_start_ticks": int64(999)},
				"model":      map[string]any{"display_name": "m"},
				"generation": map[string]any{"max_tokens": int64(16), "temperature": 0.0},
				"execution":  map[string]any{"idle_wait_seconds": 1.0, "request_timeout_seconds": 5.0},
			},
			Adapter: &propOSOpsAdapter{turns: []propOSOpsTurnScript{{
				httpStatus: 200,
				execState:  "completed",
				rawFR:      rawFR,
				content:    "final answer",
				usage:      map[string]any{"prompt_tokens": int64(10), "completion_tokens": int64(4), "source": "endpoint.usage", "scope": "completion_tokens"},
			}}},
			Selected:         []string{"linux-prop"},
			ClockNS:          func() int64 { now += 10; return now },
			TrialScopedDirty: true,
		})
		if nErr != nil {
			_ = j1.Close()
			rt.Fatalf("NewTrialRequests: %v", nErr)
		}
		idx := 0
		term1, err1 := rq1.runOSOpsEpisode(context.Background(), "formal", caseDoc, &idx, true, nil)
		_ = j1.Close()
		if err1 != nil {
			rt.Fatalf("runOSOpsEpisode(rawFR=%q) err=%v", rawFR, err1)
		}
		switch rawFR {
		case "stop", "length":
			if term1["execution_state"] != "completed" || term1["protocol_complete"] != true {
				rt.Fatalf("rawFR=%q expected completed/protoComplete=true, got exec=%v proto=%v", rawFR, term1["execution_state"], term1["protocol_complete"])
			}
		case "tool_calls":
			if term1["execution_state"] != "failed" || term1["error_category"] != "empty_tool_calls" || term1["protocol_complete"] != false {
				rt.Fatalf("rawFR=tool_calls expected failed/empty_tool_calls, got exec=%v errCat=%v proto=%v", term1["execution_state"], term1["error_category"], term1["protocol_complete"])
			}
		default:
			wantCat := "unexpected_finish_reason"
			if rawFR == "" {
				wantCat = "missing_or_unexpected_finish_reason"
			}
			if term1["execution_state"] != "failed" || term1["error_category"] != wantCat || term1["protocol_complete"] != false {
				rt.Fatalf("rawFR=%q expected failed/%s/proto=false, got exec=%v errCat=%v proto=%v", rawFR, wantCat, term1["execution_state"], term1["error_category"], term1["protocol_complete"])
			}
		}

		// (2) emitCompletedClose emits protocol_end and returns protoComplete==true iff rawFinish in {"stop","length"}.
		closeFR := rapid.SampledFrom([]string{"stop", "length", "content_filter", "tool_calls", "max_turns", "unknown"}).Draw(rt, "closeFR")
		runID2 := fmt.Sprintf("20261220T000002Z-%032x", iter*3+2)
		j2 := openPropOSOpsJournal(t, iterRoot, runID2, caseDoc)
		em2 := newOSOpsEpisodeEmitter(j2, "formal", runID2+"-formal-1", false, nil)
		_, protoComplete, cErr := em2.emitCompletedClose(500, 100, closeFR)
		if cErr != nil {
			_ = j2.Close()
			rt.Fatalf("emitCompletedClose(%q): %v", closeFR, cErr)
		}
		_, _ = j2.Seal(evidence.TrialSealOptions{})
		events2, _, rErr2 := evidence.ReadLogJSONL(j2.Dir(), "events.jsonl", false)
		if rErr2 != nil {
			rt.Fatalf("ReadLogJSONL j2: %v", rErr2)
		}
		sawProtoEnd := false
		for _, ev := range events2 {
			if ev["event_type"] == "protocol_end" {
				sawProtoEnd = true
			}
		}
		wantProto := closeFR == "stop" || closeFR == "length"
		if protoComplete != wantProto || sawProtoEnd != wantProto {
			rt.Fatalf("emitCompletedClose(%q): protoComplete=%v sawProtoEnd=%v, want %v", closeFR, protoComplete, sawProtoEnd, wantProto)
		}

		// (3) Non-200 HTTP on turn > 1 after turn-1 200 yields error_category=="turn_http_error" and raw_finish_reason==nil.
		t2Status := rapid.SampledFrom(non200Codes).Draw(rt, "t2Status")
		runID3 := fmt.Sprintf("20261220T000003Z-%032x", iter*3+3)
		j3 := openPropOSOpsJournal(t, iterRoot, runID3, caseDoc)
		now3 := int64(100)
		rq3 := &TrialRequests{
			Store: j3,
			Lock:  lock,
			Config: map[string]any{
				"engine":     map[string]any{"adapter": "local_openai_v1", "served_model": "m"},
				"endpoint":   map[string]any{"url": "http://127.0.0.1:8080", "server_pid": int64(12345), "process_start_ticks": int64(999)},
				"model":      map[string]any{"display_name": "m"},
				"generation": map[string]any{"max_tokens": int64(16), "temperature": 0.0},
				"execution":  map[string]any{"idle_wait_seconds": 1.0, "request_timeout_seconds": 5.0},
			},
			Adapter: &propOSOpsAdapter{turns: []propOSOpsTurnScript{
				{
					httpStatus: 200,
					execState:  "completed",
					rawFR:      "tool_calls",
					toolCalls: []any{map[string]any{
						"id":   "call_1",
						"type": "function",
						"function": map[string]any{
							"name":      "run_command",
							"arguments": `{"command":"ls"}`,
						},
					}},
					usage: map[string]any{"prompt_tokens": int64(10), "completion_tokens": int64(3)},
				},
				{
					httpStatus: t2Status,
					execState:  "failed",
					rawFR:      "stop",
					errCat:     "http_error",
				},
			}},
			Selected:         []string{"linux-prop"},
			clockNS:          func() int64 { now3 += 10; return now3 },
			TrialScopedDirty: true,
		}
		term3, err3 := rq3.runOSOpsEpisode(context.Background(), "formal", caseDoc, &idx, true, nil)
		_ = j3.Close()
		if err3 != nil {
			rt.Fatalf("turn-2 HTTP %d runOSOpsEpisode err=%v", t2Status, err3)
		}
		if term3["execution_state"] != "failed" || term3["error_category"] != "turn_http_error" || term3["raw_finish_reason"] != nil {
			rt.Fatalf("turn-2 HTTP %d got exec=%v errCat=%v rawFR=%v, want failed/turn_http_error/nil",
				t2Status, term3["execution_state"], term3["error_category"], term3["raw_finish_reason"])
		}

		// (4) observeUsage clears turnHasPrompt/turnPromptTokens whenever prompt_tokens is absent.
		emUsage := newOSOpsEpisodeEmitter(nil, "formal", "k", false, nil)
		nUsage := rapid.IntRange(1, 5).Draw(rt, "nUsage")
		var wantHasPrompt bool
		var wantPT int64
		for u := 0; u < nUsage; u++ {
			ct := rapid.Int64Range(1, 200).Draw(rt, fmt.Sprintf("ct_%d", u))
			ev := map[string]any{"completion_tokens": ct}
			if rapid.Bool().Draw(rt, fmt.Sprintf("hasPT_%d", u)) {
				pt := rapid.Int64Range(1, 2000).Draw(rt, fmt.Sprintf("pt_%d", u))
				ev["prompt_tokens"] = pt
				wantHasPrompt = true
				wantPT = pt
			} else {
				wantHasPrompt = false
				wantPT = 0
			}
			emUsage.observeUsage(ev)
		}
		if emUsage.turnHasPrompt != wantHasPrompt || emUsage.turnPromptTokens != wantPT {
			rt.Fatalf("observeUsage prompt state got (has=%v, pt=%d), want (has=%v, pt=%d)",
				emUsage.turnHasPrompt, emUsage.turnPromptTokens, wantHasPrompt, wantPT)
		}

		// (5) handleOSOpsCancelled writes request_finished event timestamp >= term["t_terminal_ns"].
		sendNS := rapid.Int64Range(100, 1000).Draw(rt, "sendNS")
		fcNS := sendNS + rapid.Int64Range(0, 500).Draw(rt, "fcDelta")
		faNS := fcNS + rapid.Int64Range(0, 500).Draw(rt, "faDelta")
		clockVal := rapid.Int64Range(0, faNS+500).Draw(rt, "clockVal")

		runID4 := fmt.Sprintf("20261220T000004Z-%032x", iter*3+4)
		j4 := openPropOSOpsJournal(t, iterRoot, runID4, caseDoc)
		reqKey := runID4 + "-formal-1"
		rq4 := &TrialRequests{
			Store:            j4,
			Adapter:          &staticStateAdapter{state: &adapters.ResponseState{TFirstContentNS: &fcNS, TFirstAnswerNS: &faNS}},
			clockNS:          func() int64 { return clockVal },
			TrialScopedDirty: true,
		}
		rq4.SetCancellationReason("user_cancelled")
		em4 := newOSOpsEpisodeEmitter(j4, "formal", reqKey, false, nil)
		started := sendNS
		rq4.handleOSOpsCancelled("formal", reqKey, &started, sendNS, em4, nil, 1)
		_, _ = j4.Seal(evidence.TrialSealOptions{})
		events4, _, rErr4 := evidence.ReadLogJSONL(j4.Dir(), "events.jsonl", false)
		if rErr4 != nil {
			rt.Fatalf("ReadLogJSONL j4: %v", rErr4)
		}
		foundFinished := false
		for _, ev := range events4 {
			if ev["event_type"] == "request_finished" {
				foundFinished = true
				mono, _ := strictInt64(ev["monotonic_ns"])
				data, _ := ev["data"].(map[string]any)
				tTerm, _ := strictInt64(data["t_terminal_ns"])
				if mono < tTerm || tTerm < faNS || tTerm < sendNS {
					rt.Fatalf("handleOSOpsCancelled timestamp monotonicity violated: mono=%d tTerm=%d send=%d fa=%d clock=%d",
						mono, tTerm, sendNS, faNS, clockVal)
				}
			}
		}
		if !foundFinished {
			rt.Fatalf("handleOSOpsCancelled did not emit request_finished")
		}
	})
}
