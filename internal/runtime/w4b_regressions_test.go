package runtime

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

func TestW4B_SelectWorkloadTrialsContiguousABBA(t *testing.T) {
	plan := map[string]any{
		"trials": []any{
			map[string]any{"trial_id": "a0", "workload_id": "A", "repeat_index": int64(0)},
			map[string]any{"trial_id": "b0", "workload_id": "B", "repeat_index": int64(0)},
			map[string]any{"trial_id": "b1", "workload_id": "B", "repeat_index": int64(1)},
			map[string]any{"trial_id": "a1", "workload_id": "A", "repeat_index": int64(1)},
		},
	}
	trials := asMapSlice(plan["trials"])
	gotA0 := selectWorkloadTrials(plan, trials[0], "A", false, false)
	if len(gotA0) != 1 || gotA0[0]["trial_id"] != "a0" {
		t.Fatalf("expected [a0] for interleaved ABBA, got %+v", gotA0)
	}
	gotB0 := selectWorkloadTrials(plan, trials[1], "B", false, false)
	if len(gotB0) != 2 || gotB0[0]["trial_id"] != "b0" || gotB0[1]["trial_id"] != "b1" {
		t.Fatalf("expected [b0 b1] for contiguous B pair, got %+v", gotB0)
	}
	gotA1 := selectWorkloadTrials(plan, trials[3], "A", false, false)
	if len(gotA1) != 1 || gotA1[0]["trial_id"] != "a1" {
		t.Fatalf("expected [a1] for trailing A, got %+v", gotA1)
	}
}

type contentFilterAdapter struct {
	adapters.Adapter
	last *adapters.ResponseState
}

func (a *contentFilterAdapter) LastState() *adapters.ResponseState { return a.last }
func (a *contentFilterAdapter) ObservationMode() string            { return "idle" }
func (a *contentFilterAdapter) HaltOnFailed() bool                 { return false }
func (a *contentFilterAdapter) WaitIdle(context.Context, time.Duration, adapters.ObserveFunc) (bool, error) {
	return true, nil
}
func (a *contentFilterAdapter) WaitReady(context.Context, time.Duration, adapters.ObserveFunc) (bool, error) {
	return true, nil
}
func (a *contentFilterAdapter) RequestBody(cfg map[string]any, _ string, stream bool) map[string]any {
	return map[string]any{
		"model":      asString(asMap(cfg["engine"])["served_model"]),
		"stream":     stream,
		"generation": cfg["generation"],
	}
}
func (a *contentFilterAdapter) Generate(_ context.Context, _ map[string]any, _ time.Duration, emit adapters.EmitFunc, beforeSend adapters.BeforeSendFunc) (map[string]any, error) {
	sendNS := int64(200)
	if beforeSend != nil && !beforeSend(sendNS) {
		return nil, nil
	}
	ts := int64(250)
	_ = emit("arrival_capture", map[string]any{"streaming": true, "source": "decoded_delta"}, sendNS)
	_ = emit("http_response", map[string]any{"status_code": int64(200)}, sendNS+1)
	_ = emit("usage", map[string]any{"prompt_tokens": int64(10), "completion_tokens": int64(4), "source": "endpoint.usage", "scope": "completion_tokens"}, ts)
	a.last = &adapters.ResponseState{TSendNS: sendNS}
	return map[string]any{
		"execution_state":   "completed",
		"raw_finish_reason": "content_filter",
		"content":           "filtered",
		"t_send_ns":         sendNS,
		"t_terminal_ns":     ts,
		"completion_tokens": int64(4),
		"token_source":      "endpoint.usage",
		"token_scope":       "completion_tokens",
	}, nil
}

func TestW4B_OSOpsUnknownFinishReasonAndObserveUsageReset(t *testing.T) {
	ws := t.TempDir()
	runID := "20261220T000000Z-" + strings.Repeat("c", 32)
	zeroHash := strings.Repeat("a", 64)
	caseDoc := buildRuntimeOSOpsCase(t, "linux-cf", "linux", 4)
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		OutputRoot: ws,
		RunID:      runID,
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
			"case_ids": []string{"linux-cf"}, "scorer_sha256": zeroHash,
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
	lock, err := acquireHostLock(filepath.Join(ws, "host.lock"), filepath.Join(ws, "host.json"))
	if err != nil {
		t.Fatalf("acquireHostLock: %v", err)
	}
	defer func() { _ = lock.Release() }()
	now := int64(100)
	rq := &TrialRequests{
		Store: j,
		Lock:  lock,
		Config: map[string]any{
			"engine":     map[string]any{"adapter": "local_openai_v1", "served_model": "m"},
			"endpoint":   map[string]any{"url": "http://127.0.0.1:8080", "server_pid": int64(12345), "process_start_ticks": int64(999)},
			"model":      map[string]any{"display_name": "m"},
			"generation": map[string]any{"max_tokens": int64(16), "temperature": 0.0},
			"execution":  map[string]any{"idle_wait_seconds": 1.0, "request_timeout_seconds": 5.0},
		},
		Adapter:          &contentFilterAdapter{},
		Selected:         []string{"linux-cf"},
		clockNS:          func() int64 { now += 10; return now },
		TrialScopedDirty: true,
	}
	idx := 0
	term, err := rq.runOSOpsEpisode(context.Background(), "formal", caseDoc, &idx, true, nil)
	if err != nil {
		t.Fatalf("runOSOpsEpisode: %v", err)
	}
	if term["raw_finish_reason"] != "content_filter" {
		t.Fatalf("expected content_filter preserved, got %v", term["raw_finish_reason"])
	}
	if term["execution_state"] != "failed" || term["error_category"] != "unexpected_finish_reason" {
		t.Fatalf("expected failed/unexpected_finish_reason, got exec=%v err=%v", term["execution_state"], term["error_category"])
	}
	if term["protocol_complete"] != false {
		t.Fatalf("expected protocol_complete=false for content_filter, got %v", term["protocol_complete"])
	}
	if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	events, _, err := evidence.ReadLogJSONL(j.Dir(), "events.jsonl", false)
	if err != nil {
		t.Fatalf("ReadLogJSONL: %v", err)
	}
	if _, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Run:       map[string]any{"run_id": runID, "experiment_id": "exp", "trial_id": "t1", "kind": "run"},
		Selection: map[string]any{"case_ids": []any{"linux-cf"}, "scorer_sha256": zeroHash},
		Cases:     map[string]map[string]any{"linux-cf": {"case_id": "linux-cf", "category": "os_linux"}},
	}); err != nil {
		t.Fatalf("ReduceEvents failed for content_filter episode: %v", err)
	}

	// observeUsage must clear turnPromptTokens/turnHasPrompt if a later chunk omits prompt_tokens.
	em := newOSOpsEpisodeEmitter(nil, "formal", "k", false, nil)
	em.observeUsage(map[string]any{"prompt_tokens": int64(25), "completion_tokens": int64(3)})
	em.observeUsage(map[string]any{"completion_tokens": int64(7)})
	if em.turnHasPrompt || em.turnPromptTokens != 0 || em.turnCompTokens != 7 {
		t.Fatalf("expected stale prompt_tokens cleared, got has=%v pt=%d ct=%d", em.turnHasPrompt, em.turnPromptTokens, em.turnCompTokens)
	}
}

func TestW4B_OSOpsTurn2Non200HTTPResponsePreservedAsTurnHTTPError(t *testing.T) {
	var turn atomic.Int32
	fix := setupNativeOSOpsFixture(t, []any{buildRuntimeOSOpsCase(t, "linux-t2-500", "linux", 4)}, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		if turn.Add(1) == 1 {
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"run_command\",\"arguments\":\"{\\\"command\\\":\\\"ls /etc/evoworker\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":10,\"prompt_ms\":5.0,\"predicted_n\":5,\"predicted_ms\":20.0}}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n"))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	})
	res := ExecuteSingleRun(context.Background(), fix.runOpts(context.Background()))
	if res.EvidenceDir == nil {
		t.Fatalf("expected evidence dir, got %+v", res)
	}
	td := verifyRunDir(t, *res.EvidenceDir, false)
	row := td.Requests[0]
	if row["execution_state"] != "failed" || row["error_category"] != "turn_http_error" {
		t.Fatalf("expected failed/turn_http_error, got exec=%v err=%v", row["execution_state"], row["error_category"])
	}
	if row["raw_finish_reason"] != nil {
		t.Fatalf("expected raw_finish_reason cleared on turn 2 HTTP error, got %v", row["raw_finish_reason"])
	}
}

func TestW4B_TrialTeardownAndWorkspaceStoreFixes(t *testing.T) {
	tr := &trialRun{}
	rethrow, err := tr.classifyError(context.Background(), &evidence.UnsupportedFormatError{
		Artifact: "bundle", SavedVersion: 99, SupportedVersions: []int{3},
	})
	if !rethrow || err == nil || tr.code != 2 || tr.reason != "unsupported_format" {
		t.Fatalf("expected rethrow with code=2/unsupported_format, got rethrow=%v code=%d reason=%q err=%v", rethrow, tr.code, tr.reason, err)
	}

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	// buildSealParamsFromTrial must pass sealed=false when td == nil.
	runID := "20261220T000000Z-" + strings.Repeat("a", 32)
	zeroHash := strings.Repeat("a", 64)
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		OutputRoot: filepath.Join(ws, "results"),
		RunID:      runID,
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
			"case_ids": []string{"c1"}, "scorer_sha256": zeroHash,
		},
		Config: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"engine":         map[string]any{"adapter": "prism_llama_server_v1"},
			"model":          map[string]any{"display_name": "unit-model"},
			"generation":     map[string]any{"max_tokens": 16, "temperature": 0.0},
		},
		Bundle: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"cases":          []any{map[string]any{"case_id": "c1"}},
		},
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	defer func() { _ = j.Close() }()
	tr2 := &trialRun{store: j, reason: "plan_finished", cfg: map[string]any{}, bundle: map[string]any{}}
	p := buildSealParamsFromTrial(tr2, nil)
	if p.Status != "partial" {
		t.Fatalf("expected partial status when td == nil, got %q", p.Status)
	}

	// persistCaseToWorkspaceDB must call markWriteFailed even with zero telemetry rows.
	// Closing wdb guarantees UpsertRunCaseWithTelemetry fails.
	_ = wdb.Close()
	buf := newTelemetryBuffer(runID)
	rq := &TrialRequests{
		Store:           j,
		WorkspaceDB:     wdb,
		TelemetryBuffer: buf,
	}
	rq.persistCaseToWorkspaceDB(
		map[string]any{"case_id": "c1", "category": "qa"},
		map[string]any{"execution_state": "completed"},
		nil, "req-1", 0, false, nil,
	)
	if !buf.hadWriteFailure() {
		t.Fatal("expected markWriteFailed called when UpsertRunCaseWithTelemetry fails with empty telRows")
	}
}

type staticStateAdapter struct {
	adapters.Adapter
	state *adapters.ResponseState
}

func (a *staticStateAdapter) LastState() *adapters.ResponseState { return a.state }
func (a *staticStateAdapter) ObservationMode() string            { return "idle" }
func (a *staticStateAdapter) WaitIdle(context.Context, time.Duration, adapters.ObserveFunc) (bool, error) {
	return false, nil
}
func (a *staticStateAdapter) WaitReady(context.Context, time.Duration, adapters.ObserveFunc) (bool, error) {
	return false, nil
}

func TestW4B_HandleOSOpsCancelledEventMonotonicGEQTerminal(t *testing.T) {
	ws := t.TempDir()
	runID := "20261220T000000Z-" + strings.Repeat("b", 32)
	zeroHash := strings.Repeat("a", 64)
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		OutputRoot: ws,
		RunID:      runID,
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
			"case_ids": []string{"c1"}, "scorer_sha256": zeroHash,
		},
		Config: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"engine":         map[string]any{"adapter": "prism_llama_server_v1"},
			"model":          map[string]any{"display_name": "unit-model"},
			"generation":     map[string]any{"max_tokens": 16, "temperature": 0.0},
		},
		Bundle: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"cases":          []any{map[string]any{"case_id": "c1"}},
		},
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	defer func() { _ = j.Close() }()
	sendNS := int64(100)
	fcNS := int64(500)
	faNS := int64(600)
	clockVal := int64(200) // earlier than curState.TFirstContentNS / TFirstAnswerNS
	reqKey := runID + "-formal-1"
	msgs := []any{map[string]any{"role": "user", "content": "hi"}}
	msgSHA, err := evidence.MessagesSHA256(msgs)
	if err != nil {
		t.Fatalf("MessagesSHA256: %v", err)
	}
	if err := j.PrepareRequest(map[string]any{
		"request_id": reqKey, "phase": "formal", "ordinal": int64(1),
		"body": map[string]any{"model": "m", "messages": msgs, "stream": true, "generation": map[string]any{}},
	}); err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	if err := appendJournalEvent(j, "request_started", "formal", reqKey, map[string]any{
		"case_id": "c1", "plan_index": int64(0), "attempt": int64(1),
		"body": map[string]any{"model": "m", "messages_sha256": msgSHA, "stream": true, "generation": map[string]any{}},
	}, &sendNS); err != nil {
		t.Fatalf("append request_started: %v", err)
	}
	rq := &TrialRequests{
		Store:            j,
		Adapter:          &staticStateAdapter{state: &adapters.ResponseState{TFirstContentNS: &fcNS, TFirstAnswerNS: &faNS}},
		clockNS:          func() int64 { return clockVal },
		TrialScopedDirty: true,
	}
	rq.SetCancellationReason("user_cancelled")
	em := newOSOpsEpisodeEmitter(j, "formal", reqKey, false, nil)
	started := sendNS
	rq.handleOSOpsCancelled("formal", reqKey, &started, sendNS, em, nil, 1)
	if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	events, _, err := evidence.ReadLogJSONL(j.Dir(), "events.jsonl", false)
	if err != nil {
		t.Fatalf("ReadLogJSONL: %v", err)
	}
	found := false
	for _, ev := range events {
		if ev["event_type"] == "request_finished" {
			found = true
			mono, _ := strictInt64(ev["monotonic_ns"])
			data, _ := ev["data"].(map[string]any)
			tTerm, _ := strictInt64(data["t_terminal_ns"])
			if mono < tTerm || tTerm != faNS {
				t.Fatalf("expected event.monotonic_ns >= t_terminal_ns (%d), got mono=%d tTerm=%d", faNS, mono, tTerm)
			}
		}
	}
	if !found {
		t.Fatal("missing request_finished event")
	}
}
