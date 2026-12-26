package evidence

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/contracts/timing"
)

func TestReduceEventsStateMachineAndRegressions(t *testing.T) {
	baseEv := func(seq int64, phase, reqID, kind string, mono int64, data map[string]any) map[string]any {
		return map[string]any{
			"schema_version": int64(3), "experiment_id": "exp1", "trial_id": "t1", "run_id": "r1",
			"seq": seq, "phase": phase, "request_id": nilIfEmpty(reqID), "monotonic_ns": mono,
			"clock_id": "clk1", "utc": "2026-10-12T00:00:00Z", "event_type": kind, "data": data,
		}
	}
	startData := func(idx int64, cid string) map[string]any {
		return map[string]any{
			"case_id": cid, "plan_index": idx, "attempt": int64(1),
			"body": map[string]any{"model": "m", "stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "generation": map[string]any{"max_tokens": int64(8), "temperature": 0.0}},
		}
	}
	opts := ReduceOptions{
		Run:       map[string]any{"run_id": "r1", "experiment_id": "exp1", "trial_id": "t1", "kind": "run"},
		Selection: map[string]any{"case_ids": []any{"c0", "c1"}, "scorer_sha256": strings.Repeat("a", 64)},
		Cases:     map[string]map[string]any{"c0": {"case_id": "c0", "category": "qa"}, "c1": {"case_id": "c1", "category": "qa"}},
	}
	labUsage := map[string]any{
		"prompt_tokens": int64(10), "completion_tokens": int64(5), "cached_tokens": nil, "reasoning_tokens": nil,
		"usage_missing_reasons": map[string]any{"prompt_tokens": nil, "completion_tokens": nil, "cached_tokens": "not_reported", "reasoning_tokens": "not_reported"},
	}

	for _, tc := range []struct {
		name   string
		events []map[string]any
		code   string
	}{
		{"overlapping", []map[string]any{baseEv(1, "formal", "req-1", "request_started", 10, startData(0, "c0")), baseEv(2, "formal", "req-2", "request_started", 20, startData(1, "c1"))}, "duplicate_or_overlapping_request"},
		{"clock_reversal", []map[string]any{baseEv(1, "formal", "req-1", "request_started", 20, startData(0, "c0")), baseEv(2, "formal", "req-1", "content", 10, map[string]any{"text": "a"})}, "invalid_event_clock"},
		{"after_stop", []map[string]any{baseEv(1, "finalizing", "", "run_stopped", 10, map[string]any{"reason": "cancelled"}), baseEv(2, "formal", "req-1", "request_started", 20, startData(0, "c0"))}, "event_after_run_stopped"},
		{"dup_lab_usage", []map[string]any{baseEv(1, "formal", "req-1", "request_started", 10, startData(0, "c0")), baseEv(2, "formal", "req-1", "lab_usage", 12, labUsage), baseEv(3, "formal", "req-1", "lab_usage", 13, labUsage)}, "duplicate_lab_usage"},
		{"terminal_text_mismatch", []map[string]any{
			baseEv(1, "formal", "req-1", "request_started", 10, startData(0, "c0")),
			baseEv(2, "formal", "req-1", "content", 12, map[string]any{"text": "hello"}),
			baseEv(3, "formal", "req-1", "finish", 14, map[string]any{"raw_finish_reason": "stop"}),
			baseEv(4, "formal", "req-1", "protocol_end", 15, map[string]any{}),
			baseEv(5, "formal", "req-1", "request_finished", 16, map[string]any{
				"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false, "error_category": nil, "protocol_complete": true,
				"t_send_ns": int64(10), "t_first_content_ns": int64(12), "t_first_answer_ns": int64(12), "t_terminal_ns": int64(16),
				"content": "tampered", "reasoning": "", "completion_tokens": nil, "token_source": nil, "token_scope": nil,
			}),
		}, "terminal_text_differs_from_events"},
	} {
		if _, err := ReduceEvents(tc.events, opts); !IsEvidenceCode(err, tc.code) {
			t.Fatalf("%s: got %v, want %s", tc.name, err, tc.code)
		}
	}

	res, err := ReduceEvents([]map[string]any{
		baseEv(1, "formal", "req-1", "request_started", 10, startData(0, "c0")),
		baseEv(2, "formal", "req-1", "content", 12, map[string]any{"text": "partial"}),
	}, opts)
	if err != nil || res.Requests[0]["execution_state"] != "invalid" || res.Requests[0]["error_category"] != "tool_interrupted" || res.Requests[0]["content"] != "partial" {
		t.Fatalf("interrupted = (%+v, %v)", res, err)
	}

	res2, err := ReduceEvents([]map[string]any{
		baseEv(1, "formal", "req-1", "request_started", 10, startData(0, "c0")),
		baseEv(2, "formal", "req-1", "usage", 11, map[string]any{"completion_tokens": int64(2), "prompt_tokens": int64(10), "source": "endpoint.usage", "scope": "completion_tokens"}),
		baseEv(3, "formal", "req-1", "usage", 12, map[string]any{"completion_tokens": int64(5), "prompt_tokens": int64(10), "source": "endpoint.usage", "scope": "completion_tokens"}),
		baseEv(4, "formal", "req-1", "finish", 14, map[string]any{"raw_finish_reason": "stop"}),
		baseEv(5, "formal", "req-1", "protocol_end", 15, map[string]any{}),
		baseEv(6, "formal", "req-1", "request_finished", 16, map[string]any{
			"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false, "error_category": nil, "protocol_complete": true,
			"t_send_ns": int64(10), "t_first_content_ns": nil, "t_first_answer_ns": nil, "t_terminal_ns": int64(16),
			"content": "snapshot", "reasoning": "thoughts", "completion_tokens": int64(5), "token_source": "endpoint.usage", "token_scope": "completion_tokens",
		}),
	}, opts)
	if err != nil || res2.Requests[0]["completion_tokens"] != int64(5) {
		t.Fatalf("last-write-wins usage = (%+v, %v)", res2, err)
	}

	exp := map[string]any{"capacity_stop": "first_failed_request"}
	if err := ValidateCapacityStop(exp, []map[string]any{{"execution_state": "failed", "request_id": "r1"}, {"execution_state": "completed", "request_id": "r2"}}, "capacity_scan_failed_request"); !IsEvidenceCode(err, "capacity_stop_protocol_violated") {
		t.Fatalf("capacity stop violation got %v", err)
	}
	if err := ValidateCapacityStop(exp, []map[string]any{{"execution_state": "completed", "request_id": "r1"}}, "capacity_scan_failed_request"); !IsEvidenceCode(err, "capacity_stop_without_failed_request") {
		t.Fatalf("capacity stop without failure got %v", err)
	}
}

func TestReduceEventsEngineTimingsDefinitions(t *testing.T) {
	baseEv := func(seq int64, phase, reqID, kind string, mono int64, data map[string]any) map[string]any {
		return map[string]any{
			"schema_version": int64(3), "experiment_id": "exp1", "trial_id": "t1", "run_id": "r1",
			"seq": seq, "phase": phase, "request_id": nilIfEmpty(reqID), "monotonic_ns": mono,
			"clock_id": "clk1", "utc": "2026-10-12T00:00:00Z", "event_type": kind, "data": data,
		}
	}
	startData := map[string]any{
		"case_id": "c0", "plan_index": int64(0), "attempt": int64(1),
		"body": map[string]any{
			"model": "m", "stream": true,
			"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
			"generation": map[string]any{"max_tokens": int64(8), "temperature": 0.0},
		},
	}
	opts := ReduceOptions{
		Run:       map[string]any{"run_id": "r1", "experiment_id": "exp1", "trial_id": "t1", "kind": "run"},
		Selection: map[string]any{"case_ids": []any{"c0"}, "scorer_sha256": strings.Repeat("a", 64)},
		Cases:     map[string]map[string]any{"c0": {"case_id": "c0", "category": "qa"}},
	}
	makeEvents := func(def string) []map[string]any {
		timingsData := timing.CaptureTimings(map[string]any{
			"cache_n": int64(0), "prompt_n": int64(12), "predicted_n": int64(3),
			"prompt_ms": 10.0, "predicted_ms": 20.0,
		}, true, def)
		return []map[string]any{
			baseEv(1, "formal", "req-1", "request_started", 10, startData),
			baseEv(2, "formal", "req-1", "arrival_capture", 11, map[string]any{"streaming": true, "source": "decoded_delta"}),
			baseEv(3, "formal", "req-1", "http_response", 12, map[string]any{"status_code": int64(200)}),
			baseEv(4, "formal", "req-1", "content", 13, map[string]any{"text": "ok"}),
			baseEv(5, "formal", "req-1", "finish", 14, map[string]any{"raw_finish_reason": "stop"}),
			baseEv(6, "formal", "req-1", "engine_timings", 15, timingsData),
			baseEv(7, "formal", "req-1", "protocol_end", 16, map[string]any{}),
			baseEv(8, "formal", "req-1", "request_finished", 17, map[string]any{
				"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false,
				"error_category": nil, "protocol_complete": true,
				"t_send_ns": int64(10), "t_first_content_ns": nil, "t_first_answer_ns": nil, "t_terminal_ns": int64(17),
				"content": "ok", "reasoning": "", "completion_tokens": nil, "token_source": nil, "token_scope": nil,
			}),
		}
	}

	res, err := ReduceEvents(makeEvents(timing.SplashDefinition), opts)
	if err != nil {
		t.Fatalf("ReduceEvents(%s) failed: %v", timing.SplashDefinition, err)
	}
	gotTimings, ok := res.Requests[0]["engine_timings"].([]map[string]any)
	if !ok || len(gotTimings) != 1 || gotTimings[0]["definition"] != timing.SplashDefinition {
		t.Fatalf("unexpected reduced engine_timings: %#v", res.Requests[0]["engine_timings"])
	}

	if _, err := ReduceEvents(makeEvents("unknown.server.timings.v1"), opts); !IsEvidenceCode(err, "invalid_event") {
		t.Fatalf("unknown timing definition got %v, want invalid_event", err)
	}
}

func TestBlockIntervalCollectorQuantilesTurnAndPool(t *testing.T) {
	c := NewBlockIntervalCollector()
	deltas := []int64{0, 500, 12_345_678, 5_000_000_000, 1_200_000, 2_400_000, 3_600_000, 4_800_000, 6_000_000, 7_200_000, 8_400_000, 9_600_000, 10_800_000, 12_000_000, 13_200_000, 14_400_000, 15_600_000, 16_800_000, 18_000_000, 19_200_000, 20_400_000, 21_600_000, 22_800_000, 6_500_000_123}
	cur := int64(1_000_000_000)
	c.Record(cur)
	for _, d := range deltas {
		cur += d
		c.Record(cur)
	}
	if c.IntervalCount() != len(deltas) || len(c.overflowNS) != 2 {
		t.Fatalf("interval=%d overflow=%d", c.IntervalCount(), len(c.overflowNS))
	}
	got := c.RequestSummary()
	if err := validateRequestBlockIntervals(got); err != nil {
		t.Fatalf("validateRequestBlockIntervals: %v", err)
	}
	ref := make([]float64, len(deltas))
	for i, d := range deltas {
		ref[i] = float64(d) / 1e6
	}
	slices.Sort(ref)
	if got["min_ms"] != ref[0] || got["p50_ms"] != ref[int(math.Ceil(float64(len(ref))*0.5))-1] || got["p95_ms"] != ref[int(math.Ceil(float64(len(ref))*0.95))-1] || got["max_ms"] != ref[len(ref)-1] {
		t.Fatalf("quantiles mismatch: %#v", got)
	}
	c.Reset()
	if c.IntervalCount() != 0 {
		t.Fatal("Reset failed")
	}

	t1, t2 := NewBlockIntervalCollector(), NewBlockIntervalCollector()
	t1.Record(1_000_000)
	t1.Record(3_000_000)
	t2.Record(10_000_000)
	t2.Record(15_000_000)
	ep := NewBlockIntervalCollector()
	ep.AppendTurn(t1)
	ep.AppendTurn(t2)
	if s := ep.RequestSummary(); s["count"] != int64(3) || s["min_ms"] != 2.0 || s["p50_ms"] != 5.0 || s["max_ms"] != 7.0 {
		t.Fatalf("episode summary = %#v", s)
	}
	r2 := NewBlockIntervalCollector()
	r2.Record(100_000_000)
	r2.Record(101_000_000)
	pool := NewBlockIntervalCollector()
	pool.MergeIntervals(ep)
	pool.MergeIntervals(r2)
	if ps := pool.PooledSummary(2); validateBlockIntervalsSummaryPayload(ps) != nil || ps["interval_count"] != int64(4) || ps["min_ms"] != 1.0 || ps["max_ms"] != 7.0 {
		t.Fatalf("pooled summary = %#v", ps)
	}
}

func TestLabAndLocalProtocolsAndMLXArgs(t *testing.T) {
	instID, reqID, sha := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 64)

	rawID := []byte(`{"protocol":"lab_observation.v1","server_instance_id":"` + instID + `","engine":"kvmem","build_id":"v1.0","model":{"kind":"gguf","sha256":"` + sha + `","bytes":1024},"template_sha256":null,"capabilities":{"lifecycle":true,"request_cancel":true,"request_id":true,"token_budget":true,"effective_parameters":true}}`)
	if _, err := ParseLabIdentity(rawID, "kvmem"); err != nil {
		t.Fatalf("ParseLabIdentity: %v", err)
	}
	if _, err := ParseLabIdentity(rawID, "ninfer"); err == nil {
		t.Fatal("expected wrong engine rejected")
	}
	tr, err := NewLabObservationTracker(instID)
	if err != nil {
		t.Fatal(err)
	}
	mkLife := func(seq int64, phase string) map[string]any {
		stages := map[string]any{"accepted_waiting": 0, "preparing": 0, "prefilling": 0, "decoding": 0, "output_draining": 0, "releasing": 0}
		reqs := []any{}
		if phase != "" {
			stages[phase] = 1
			reqs = []any{map[string]any{"request_id": reqID, "phase": phase, "cancel_requested": false}}
		}
		return map[string]any{"protocol": LabProtocolVersion, "server_instance_id": instID, "snapshot_seq": seq, "poisoned": false, "active_total": len(reqs), "stages": stages, "requests": reqs}
	}
	if err := tr.AcceptLifecycle(mkLife(1, "prefilling")); err != nil {
		t.Fatalf("AcceptLifecycle(1): %v", err)
	}
	if err := tr.AcceptLifecycle(mkLife(2, "preparing")); err == nil {
		t.Fatal("expected phase regression rejected")
	}
	if err := tr.AcceptRequest(map[string]any{"protocol": LabProtocolVersion, "server_instance_id": instID, "snapshot_seq": int64(3), "request_id": reqID, "phase": "released", "cancel_requested": false, "outcome": "completed"}); err != nil {
		t.Fatalf("AcceptRequest(released): %v", err)
	}

	if err := ValidateLabBudget(map[string]any{"input_tokens": int64(3900), "context_size": int64(4096), "template_sha256": sha, "template_prompt_sha256": sha},
		map[string]any{"conditions": map[string]any{"context_size": int64(4096)}, "generation": map[string]any{"max_tokens": int64(512)}, "model": map[string]any{"template_sha256": sha}}); err == nil || !strings.Contains(err.Error(), "context_budget_exceeded") {
		t.Fatalf("budget exceeded got %v", err)
	}
	localCfg := map[string]any{
		"definition": LocalConfigDefinition,
		"engine":     map[string]any{"adapter": LocalAdapter, "family": "llama-cpp", "served_model": "m1", "installation_sha256": sha},
		"endpoint":   map[string]any{"url": "http://127.0.0.1:8080", "server_pid": int64(100), "process_start_ticks": int64(500)},
		"model":      map[string]any{"local_path": "/models/m.gguf"},
		"conditions": map[string]any{"context_size": int64(8192)},
		"generation": map[string]any{"temperature": 0.0, "max_tokens": int64(64), "reasoning_mode": "off"},
	}
	binding := map[string]any{
		"schema_version": int64(SchemaVersion), "definition": "local-engine-binding.v1", "installation_sha256": sha,
		"service": map[string]any{
			"pid": int64(100), "start_ticks": int64(500), "origin": "http://127.0.0.1:8080", "address": "127.0.0.1", "port": int64(8080),
			"executable_sha256": sha, "argv_sha256": sha, "cwd_sha256": sha, "listener_inode": nil, "listener_identity": "id1", "listener_source": "lsof:TCP:LISTEN:pid",
			"model_binding": map[string]any{"engine": "llama-cpp", "path": "/models/m.gguf"},
			"workers":       []any{map[string]any{"pid": int64(101), "parent_pid": int64(100), "start_ticks": int64(501), "executable_sha256": sha, "argv_sha256": sha, "cwd_sha256": sha}},
		},
	}
	if _, err := ValidateLocalBinding(binding, localCfg); err != nil {
		t.Fatalf("ValidateLocalBinding: %v", err)
	}
	if _, err := ParseLocalService("llama-cpp", map[string]any{"build_info": "b12000-abcdef1"}, localCfg, nil, nil); err != nil {
		t.Fatalf("ParseLocalService(llama-cpp): %v", err)
	}
	metrics := "llamacpp:requests_processing{slot=\"0\"} 0\nllamacpp:requests_deferred{slot=\"0\"} 0\n"
	if q, err := VerifyLocalQueue("llama-cpp", "m1", &metrics, nil); err != nil || q["idle"] != true {
		t.Fatalf("VerifyLocalQueue = (%v, %v)", q, err)
	}
	if _, err := RequestBodyForAdapter(localCfg, "hello", true); err != nil {
		t.Fatalf("RequestBodyForAdapter: %v", err)
	}
	for _, tc := range []struct {
		served, path, mode, want string
	}{
		{"Qwen4-35B-A3B", "/models/qwen4-35b-a3b.gguf", "on", "medium"},
		{"Qwen3-8B", "/models/qwen3-8b.gguf", "on", "medium"},
		{"Qwen4-35B-A3B", "/models/qwen4-35b-a3b.gguf", "off", "none"},
	} {
		reCfg := map[string]any{
			"engine":     map[string]any{"adapter": LocalAdapter, "family": "splash", "served_model": tc.served},
			"model":      map[string]any{"display_name": tc.served, "local_path": tc.path},
			"generation": map[string]any{"temperature": 0.0, "max_tokens": int64(64), "reasoning_mode": tc.mode},
		}
		gotBody, err := RequestBodyForAdapter(reCfg, "hello", true)
		if err != nil || gotBody["reasoning_effort"] != tc.want {
			t.Fatalf("RequestBodyForAdapter(%s/%s) = (%v, %v), want reasoning_effort=%q", tc.served, tc.mode, gotBody, err, tc.want)
		}
	}

	if err := ValidateFormalMLXExtraArgs([]string{"--kv-bits", "8", "--kv-group-size=64", "--prefill-step-size", "2048"}); err != nil {
		t.Fatalf("valid MLX args rejected: %v", err)
	}
	if err := ValidateFormalMLXExtraArgs([]string{"--kv-bits", "4", "--max-kv-size", "4096"}); err == nil {
		t.Fatal("expected --kv-bits + --max-kv-size conflict rejected")
	}
	if err := ValidateFormalMLXStartupFlags([]string{"--model", "foo", "--kv-bits", "8"}); err != nil {
		t.Fatalf("startup flags allow non-KV flags: %v", err)
	}

	splashCfg := map[string]any{
		"definition": LocalConfigDefinition,
		"engine":     map[string]any{"adapter": LocalAdapter, "family": "splash", "served_model": "m-splash", "installation_sha256": sha},
		"endpoint":   map[string]any{"url": "http://127.0.0.1:8080", "server_pid": int64(200), "process_start_ticks": int64(600)},
		"model":      map[string]any{"local_path": "/models/m.gguf"},
		"conditions": map[string]any{"context_size": int64(8192)},
		"generation": map[string]any{"temperature": 0.0, "max_tokens": int64(64), "reasoning_mode": "off"},
	}
	splashPID := int64(200)
	splashStatus := map[string]any{
		"ready":          true,
		"schema_version": int64(1),
		"instance":       map[string]any{"pid": int64(200)},
		"capabilities":   map[string]any{"max_context_tokens": int64(8192)},
	}
	if svc, err := ParseLocalService("splash", splashStatus, splashCfg, nil, &splashPID); err != nil || svc["version"] != "status-v1" {
		t.Fatalf("ParseLocalService(splash) = (%+v, %v)", svc, err)
	}
	badPID := int64(999)
	if _, err := ParseLocalService("splash", splashStatus, splashCfg, nil, &badPID); err == nil {
		t.Fatal("expected ParseLocalService(splash) to reject PID mismatch")
	}
	splashMetrics := "splash_ready 1\nsplash_frontend_active 0\nsplash_frontend_waiting 0\nsplash_scheduler_queued 0\nsplash_scheduler_prefilling 0\nsplash_scheduler_decoding 0\n"
	if q, err := VerifyLocalQueue("splash", "m-splash", &splashMetrics, nil); err != nil || q["idle"] != true {
		t.Fatalf("VerifyLocalQueue(splash) = (%+v, %v)", q, err)
	}
	splashUnready := "splash_ready 0\nsplash_frontend_active 0\nsplash_frontend_waiting 0\nsplash_scheduler_queued 0\nsplash_scheduler_prefilling 0\nsplash_scheduler_decoding 0\n"
	if _, err := VerifyLocalQueue("splash", "m-splash", &splashUnready, nil); err == nil {
		t.Fatal("expected VerifyLocalQueue(splash) to reject splash_ready 0")
	}
	splashStatusQueue := map[string]any{
		"ready":     true,
		"frontend":  map[string]any{"active": int64(0), "waiting": int64(0)},
		"scheduler": map[string]any{"queued": int64(0), "prefilling": int64(0), "decoding": int64(0)},
	}
	if q, err := VerifyLocalQueue("splash", "m-splash", nil, splashStatusQueue); err != nil || q["idle"] != true {
		t.Fatalf("VerifyLocalQueue(splash status fallback) = (%+v, %v)", q, err)
	}
}

func TestValidateLabBudgetOverflowAndInvalidInputs(t *testing.T) {
	sha := strings.Repeat("a", 64)
	baseVal := func(inTok, ctxSize any) map[string]any {
		return map[string]any{
			"input_tokens":           inTok,
			"context_size":           ctxSize,
			"template_sha256":        sha,
			"template_prompt_sha256": sha,
		}
	}
	baseCfg := func(cfgCtx, maxTok any) map[string]any {
		return map[string]any{
			"conditions": map[string]any{"context_size": cfgCtx},
			"generation": map[string]any{"max_tokens": maxTok},
			"model":      map[string]any{"template_sha256": sha},
		}
	}

	if err := ValidateLabBudget(baseVal(int64(3584), int64(4096)), baseCfg(int64(4096), int64(512))); err != nil {
		t.Fatalf("ValidateLabBudget(exact fit) = %v, want nil", err)
	}
	if err := ValidateLabBudget(baseVal(int64(0), int64(math.MaxInt64)), baseCfg(int64(math.MaxInt64), int64(math.MaxInt64))); err != nil {
		t.Fatalf("ValidateLabBudget(max int64 exact fit) = %v, want nil", err)
	}

	cases := []struct {
		name     string
		val      map[string]any
		cfg      map[string]any
		wantCode string
	}{
		{"signed_overflow_max_tokens", baseVal(int64(15), int64(4096)), baseCfg(int64(4096), int64(math.MaxInt64)), "context_budget_exceeded"},
		{"signed_overflow_input_tokens", baseVal(int64(math.MaxInt64), int64(4096)), baseCfg(int64(4096), int64(16)), "context_budget_exceeded"},
		{"float64_over_budget", baseVal(int64(15), int64(4096)), baseCfg(int64(4096), float64(10000)), "context_budget_exceeded"},
		{"one_over_budget", baseVal(int64(3585), int64(4096)), baseCfg(int64(4096), int64(512)), "context_budget_exceeded"},
		{"missing_max_tokens", baseVal(int64(15), int64(4096)), baseCfg(int64(4096), nil), "context_budget_invalid"},
		{"negative_max_tokens", baseVal(int64(15), int64(4096)), baseCfg(int64(4096), int64(-1)), "context_budget_invalid"},
		{"fractional_max_tokens", baseVal(int64(15), int64(4096)), baseCfg(int64(4096), float64(12.5)), "context_budget_invalid"},
		{"nan_max_tokens", baseVal(int64(15), int64(4096)), baseCfg(int64(4096), math.NaN()), "context_budget_invalid"},
		{"inf_max_tokens", baseVal(int64(15), int64(4096)), baseCfg(int64(4096), math.Inf(1)), "context_budget_invalid"},
		{"string_max_tokens", baseVal(int64(15), int64(4096)), baseCfg(int64(4096), "512"), "context_budget_invalid"},
		{"missing_cfg_context", baseVal(int64(15), int64(4096)), baseCfg(nil, int64(512)), "lab_token_budget_binding_mismatch"},
		{"fractional_cfg_context", baseVal(int64(15), int64(4096)), baseCfg(float64(4096.5), int64(512)), "lab_token_budget_binding_mismatch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateLabBudget(tc.val, tc.cfg)
			var pf *PreflightError
			if !errors.As(err, &pf) || pf.Code != tc.wantCode {
				t.Fatalf("ValidateLabBudget(%s) = %v, want PreflightError(%q)", tc.name, err, tc.wantCode)
			}
		})
	}
}
