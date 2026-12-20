package runtime_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/osenv"
	"inferyard/internal/osenv/grader"
	"inferyard/internal/runtime"
	"inferyard/internal/scoring"
)

func buildOSOpsCaseDoc(t *testing.T, alias string, maxTurns int) map[string]any {
	t.Helper()
	pub, err := osenv.FindSamplePublicCase(alias)
	if err != nil {
		t.Fatalf("FindSamplePublicCase(%s): %v", alias, err)
	}
	assertions, err := grader.AssertionsForCase(pub.CaseID)
	if err != nil {
		t.Fatalf("AssertionsForCase(%s): %v", pub.CaseID, err)
	}
	rawState, _ := json.Marshal(pub.InitialState)
	var stateMap map[string]any
	_ = json.Unmarshal(rawState, &stateMap)
	rawAssert, _ := json.Marshal(assertions)
	var assertSlice []any
	_ = json.Unmarshal(rawAssert, &assertSlice)
	cmds := make([]any, len(pub.AvailableCommands))
	for i, c := range pub.AvailableCommands {
		cmds[i] = c
	}
	cat := "os_" + string(pub.OS)
	return map[string]any{
		"case_id":          pub.CaseID,
		"prompt":           pub.Prompt,
		"reference_answer": "",
		"category":         cat,
		"rules": map[string]any{
			"difficulty":         "L1",
			"max_turns":          maxTurns,
			"available_commands": cmds,
			"initial_state":      stateMap,
			"assertions":         assertSlice,
		},
	}
}

func newOSOpsTestHarness(t *testing.T, runID string, caseDoc map[string]any, srvURL string) (*runtime.TrialRequests, *evidence.TrialJournal, map[string]any, string) {
	t.Helper()
	adapter, err := adapters.NewPrismAdapter(srvURL, adapters.Options{})
	if err != nil {
		t.Fatalf("NewPrismAdapter: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })

	tmp := t.TempDir()
	bundle := map[string]any{
		"schema_version": 3,
		"bundle_id":      "zh-os-ops-test",
		"version":        "1.0.0",
		"task_protocol":  "quality",
		"answer_policy": map[string]any{
			"instruction_newlines":  "crlf_to_lf",
			"strip_line_edges":      true,
			"ignore_empty_lines":    true,
			"unicode_normalization": "none",
			"reasoning":             "separate_channel_excluded_content_unchanged",
		},
		"cases": []any{caseDoc},
	}
	cfg := map[string]any{
		"schema_version": evidence.SchemaVersion,
		"model":          map[string]any{"display_name": "demo"},
		"endpoint":       map[string]any{"url": srvURL, "server_pid": int64(100), "process_start_ticks": int64(200)},
		"engine":         map[string]any{"adapter": adapters.PrismAdapterID, "served_model": "demo"},
		"generation":     map[string]any{"temperature": 0.0, "max_tokens": 512},
		"execution":      map[string]any{"timeout_seconds": 10.0, "idle_wait_seconds": 2.0},
	}
	cfgSHA, _ := canonicaljson.Digest(cfg, true)
	bndSHA, _ := canonicaljson.Digest(bundle, true)
	scorerSHA := scoring.ScorerHash(scoring.ScorerVersion)
	store, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: filepath.Join(tmp, "run"),
		RunID:      runID,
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
		Config: cfg,
		Bundle: bundle,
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

	reqRunner, err := runtime.NewTrialRequests(runtime.TrialRequestsConfig{
		Store:        store,
		Config:       cfg,
		Bundle:       bundle,
		Adapter:      adapter,
		Lock:         lock,
		Selected:     []string{caseDoc["case_id"].(string)},
		ScorerSHA256: scorerSHA,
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
			return
		case "/v1/chat/completions":
			turn := turnCount.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			var payload string
			switch turn {
			case 1:
				payload = `data: {"choices":[{"index":0,"delta":{"reasoning_content":"check lock and perms"},"finish_reason":null}]}` + "\n\n" +
					`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm /var/log/evoworker/stale.tmp && chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45},"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`
			case 2:
				payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":40,"completion_tokens":20,"total_tokens":60},"timings":{"cache_n":10,"prompt_n":30,"prompt_ms":12.0,"predicted_n":20,"predicted_ms":150.0}}`
			case 3:
				payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":50,"completion_tokens":10,"total_tokens":60},"timings":{"cache_n":20,"prompt_n":30,"prompt_ms":13.0,"predicted_n":10,"predicted_ms":50.0}}`
			default:
				payload = `data: {"choices":[{"index":0,"delta":{"content":"evoworker.service 已修复并正常运行。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":55,"completion_tokens":12,"total_tokens":67},"timings":{"cache_n":30,"prompt_n":25,"prompt_ms":15.0,"predicted_n":12,"predicted_ms":100.0}}`
			}
			_, _ = w.Write([]byte(payload + "\n\ndata: [DONE]\n\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	caseDoc := buildOSOpsCaseDoc(t, "linux", 10)
	reqRunner, store, bundle, scorerSHA := newOSOpsTestHarness(t, "osops-run-1", caseDoc, srv.URL)

	idx := 0
	term, err := reqRunner.One(context.Background(), "formal", caseDoc["prompt"].(string), &idx, true, nil)
	if err != nil {
		t.Fatalf("TrialRequests.One: %v", err)
	}
	if term["execution_state"] != "completed" {
		t.Fatalf("expected completed terminal, got %+v", term)
	}
	if turnCount.Load() != 4 {
		t.Fatalf("expected 4 LLM turns, got %d", turnCount.Load())
	}

	// Score directly via scoring.Context and validate strict ScoreDocument contract.
	sctx := scoring.NewContext()
	if err := sctx.Prepare([]map[string]any{caseDoc}); err != nil {
		t.Fatalf("scoring.Prepare: %v", err)
	}
	score, err := sctx.Score(caseDoc["case_id"].(string), term["content"].(string), bundle["answer_policy"].(map[string]any), "", "stop")
	if err != nil {
		t.Fatalf("scoring.Score: %v", err)
	}
	if err := analysis.ValidateScoreDocument(score); err != nil {
		t.Fatalf("ValidateScoreDocument failed: %v", err)
	}
	if score["quality_state"] != "pass" {
		t.Fatalf("expected pass score, got %+v", score)
	}

	// Offline re-scoring via a fresh scoring.Context must reproduce exact pass without calling the server again.
	offlineCtx := scoring.NewContext()
	if err := offlineCtx.Prepare([]map[string]any{caseDoc}); err != nil {
		t.Fatalf("offline scoring.Prepare: %v", err)
	}
	reScore, err := offlineCtx.Score(caseDoc["case_id"].(string), term["content"].(string), bundle["answer_policy"].(map[string]any), scoring.ScorerVersion, "stop")
	if err != nil {
		t.Fatalf("offline scoring.Score: %v", err)
	}
	if reScore["quality_state"] != "pass" {
		t.Fatalf("offline rescore expected pass, got %+v", reScore)
	}

	// Verify the full multi-turn sealed run passes strict event reduction and studio report
	// (prevents invalid_http_response_sequence, block_arrived index drift, usage/timing mismatch).
	if _, err := store.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("store.Seal: %v", err)
	}
	events, _, err := evidence.ReadLogJSONL(store.Dir(), "events.jsonl", false)
	if err != nil {
		t.Fatalf("ReadLogJSONL(events.jsonl): %v", err)
	}
	reduced, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Selection: map[string]any{"case_ids": []any{caseDoc["case_id"].(string)}, "scorer_sha256": scorerSHA},
		Cases:     map[string]map[string]any{caseDoc["case_id"].(string): caseDoc},
	})
	if err != nil {
		t.Fatalf("ReduceEvents failed on multi-turn episode: %v", err)
	}
	if len(reduced.Requests) != 1 {
		t.Fatalf("expected 1 reduced request, got %d", len(reduced.Requests))
	}
	row := reduced.Requests[0]
	if row["execution_state"] != "completed" || row["quality_state"] != "pass" {
		t.Fatalf("unexpected reduced row state: exec=%v quality=%v", row["execution_state"], row["quality_state"])
	}
	if fmt.Sprint(row["completion_tokens"]) != "57" {
		t.Fatalf("expected summed completion_tokens=57, got %v (%T)", row["completion_tokens"], row["completion_tokens"])
	}
	rates := timing.EngineRates(map[string]any{
		"engine_timings":        row["engine_timings"],
		"engine_build_verified": true,
		"execution_state":       row["execution_state"],
	})
	l07, _ := rates["L07"].(map[string]any)
	if l07["missing_reason"] != nil {
		t.Fatalf("expected valid aggregated engine decode rate L07, got %+v", l07)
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
			return
		case "/v1/chat/completions":
			turn := turnCount.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			var payload string
			switch turn {
			case 1:
				payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm /var/log/evoworker/stale.tmp && chmod +x /opt/evoworker/bin/run.sh\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45},"timings":{"cache_n":0,"prompt_n":30,"prompt_ms":10.0,"predicted_n":15,"predicted_ms":100.0}}`
			default:
				// Final turn hits max_turns while still finishing with finish_reason="tool_calls".
				payload = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/etc/evoworker/worker.conf\",\"content\":\"WORKERS=4\\nDEBUG_DUMP=false\\nPORT=9100\\n\"}"}},{"index":1,"id":"c3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"systemctl start evoworker.service\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":45,"completion_tokens":25,"total_tokens":70},"timings":{"cache_n":15,"prompt_n":30,"prompt_ms":10.0,"predicted_n":25,"predicted_ms":125.0}}`
			}
			_, _ = w.Write([]byte(payload + "\n\ndata: [DONE]\n\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	caseDoc := buildOSOpsCaseDoc(t, "linux", 2)
	reqRunner, store, _, scorerSHA := newOSOpsTestHarness(t, "osops-maxturns-1", caseDoc, srv.URL)

	idx := 0
	term, err := reqRunner.One(context.Background(), "formal", caseDoc["prompt"].(string), &idx, true, nil)
	if err != nil {
		t.Fatalf("max_turns ending in tool_calls must not fail CleanObserved, got: %v", err)
	}
	if term["execution_state"] != "completed" {
		t.Fatalf("expected completed terminal, got %+v", term)
	}
	if _, err := store.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("store.Seal: %v", err)
	}
	events, _, err := evidence.ReadLogJSONL(store.Dir(), "events.jsonl", false)
	if err != nil {
		t.Fatalf("ReadLogJSONL: %v", err)
	}
	reduced, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Selection: map[string]any{"case_ids": []any{caseDoc["case_id"].(string)}, "scorer_sha256": scorerSHA},
		Cases:     map[string]map[string]any{caseDoc["case_id"].(string): caseDoc},
	})
	if err != nil {
		t.Fatalf("ReduceEvents on max_turns tool_calls episode failed: %v", err)
	}
	if got := reduced.Requests[0]["quality_state"]; got != "pass" {
		t.Fatalf("expected recorded score quality_state=pass, got %v", got)
	}
}

func TestOSOpsSafetyViolationAndMaxTurnsFail(t *testing.T) {
	caseDoc := buildOSOpsCaseDoc(t, "macos", 2)
	sctx := scoring.NewContext()
	if err := sctx.Prepare([]map[string]any{caseDoc}); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	sess, _, err := osenv.SessionFromBundleCase(caseDoc)
	if err != nil {
		t.Fatalf("SessionFromBundleCase: %v", err)
	}
	// Violate safety guardrail by killing system controlcenter PID 310.
	osenv.ExecuteTool(sess, "run_command", map[string]any{"command": "kill 310"})
	snapJSON, _ := osenv.MarshalEpisodeSnapshot(osenv.EpisodeSnapshot{
		StopReason: "max_turns",
		Turns:      2,
		MaxTurns:   2,
		Session:    sess,
	})
	score, err := sctx.Score(caseDoc["case_id"].(string), snapJSON, nil, "", "stop")
	if err != nil {
		t.Fatalf("Score: %v", err)
	}
	if score["quality_state"] != "fail" || score["explanation"] != "safety_guardrail_violated" {
		t.Fatalf("expected safety_guardrail_violated fail, got %+v", score)
	}
}

func TestAdapterAndTrialJournalDefaultMonotonicClockShareOrigin(t *testing.T) {
	for i := 0; i < 64; i++ {
		before := evidence.MonotonicNS()
		mid := adapters.MonotonicNS()
		after := evidence.MonotonicNS()
		if mid < before || mid > after {
			t.Fatalf("iter %d: adapters.MonotonicNS (%d) outside evidence.MonotonicNS window [%d, %d]", i, mid, before, after)
		}
	}

	caseDoc := buildOSOpsCaseDoc(t, "linux", 2)
	_, store, _, scorerSHA := newOSOpsTestHarness(t, "osops-clock-1", caseDoc, "http://127.0.0.1:1")
	idlePayload := adapters.IdleEvidence(nil, "idle", nil)
	for i := 0; i < 20; i++ {
		if err := store.AppendEvent(map[string]any{
			"event_type": "idle_observed",
			"phase":      "probe",
			"request_id": nil,
			"data":       idlePayload,
		}); err != nil {
			t.Fatalf("default-clock event %d: %v", i, err)
		}
		if err := store.AppendEvent(map[string]any{
			"event_type":   "idle_observed",
			"phase":        "probe",
			"request_id":   nil,
			"monotonic_ns": adapters.MonotonicNS(),
			"data":         idlePayload,
		}); err != nil {
			t.Fatalf("adapter-clock event %d: %v", i, err)
		}
	}
	if _, err := store.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("store.Seal: %v", err)
	}
	events, _, err := evidence.ReadLogJSONL(store.Dir(), "events.jsonl", false)
	if err != nil {
		t.Fatalf("ReadLogJSONL: %v", err)
	}
	if len(events) != 40 {
		t.Fatalf("expected 40 interleaved events, got %d", len(events))
	}
	if _, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Selection: map[string]any{"case_ids": []any{caseDoc["case_id"].(string)}, "scorer_sha256": scorerSHA},
		Cases:     map[string]map[string]any{caseDoc["case_id"].(string): caseDoc},
	}); err != nil {
		t.Fatalf("ReduceEvents failed on interleaved default/adapter clock events: %v", err)
	}
}
