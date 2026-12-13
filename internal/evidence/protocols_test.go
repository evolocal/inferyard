package evidence

import (
	"bytes"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
)

func TestGenerationDecoderStreamingAndNonStreaming(t *testing.T) {
	// Streaming OpenAI with split multi-byte UTF-8 and reasoning_content
	dec, err := NewGenerationDecoder(zeroHex32, zeroHex32, true, 100, true)
	if err != nil {
		t.Fatal(err)
	}
	sse := "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"思\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"你好\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}}\n\n" +
		"data: [DONE]\n\n"
	raw := []byte(sse)
	// Split right inside multi-byte UTF-8 sequence!
	idx := bytes.Index(raw, []byte("思")) + 1
	if err := dec.Feed(raw[:idx], 110); err != nil {
		t.Fatalf("Feed part1: %v", err)
	}
	if err := dec.Feed(raw[idx:], 120); err != nil {
		t.Fatalf("Feed part2: %v", err)
	}
	res, err := dec.Finish(130)
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if res["content"] != "你好" || res["reasoning"] != "思" || res["finish_reason"] != "stop" || !ValuesEqual(res["completion_tokens"], 2) {
		t.Fatalf("unexpected decoded stream result: %+v", res)
	}

	// Non-streaming lab decoder rejecting instance mismatch
	labID := strings.Repeat("a", 32)
	instID := strings.Repeat("b", 32)
	dec2, err := NewGenerationDecoder(labID, instID, false, 100, false)
	if err != nil {
		t.Fatal(err)
	}
	badPayload := `{"lab_request_id":"` + labID + `","lab_server_instance_id":"` + strings.Repeat("c", 32) + `","choices":[{"index":0,"message":{"content":"ok"},"finish_reason":"stop"}]}`
	_ = dec2.Feed([]byte(badPayload), 105)
	if _, err := dec2.Finish(110); err == nil || err.Error() != "lab_generation_id" {
		t.Fatalf("expected lab_generation_id, got %v", err)
	}
}

func TestLabObservationTrackerAndIdentity(t *testing.T) {
	inst := strings.Repeat("a", 32)
	req := strings.Repeat("b", 32)
	idDoc := map[string]any{
		"protocol":           LabProtocolVersion,
		"server_instance_id": inst,
		"engine":             "kvmem",
		"build_id":           "kvmem-1.0",
		"model":              map[string]any{"kind": "gguf", "sha256": strings.Repeat("1", 64), "bytes": int64(1024)},
		"template_sha256":    strings.Repeat("2", 64),
		"capabilities": map[string]any{
			"lifecycle": true, "request_cancel": true, "request_id": true,
			"token_budget": true, "effective_parameters": true,
		},
	}
	raw, _ := canonicaljson.MarshalCompact(idDoc)
	if _, err := ParseLabIdentity(raw, "kvmem"); err != nil {
		t.Fatalf("ParseLabIdentity failed: %v", err)
	}
	tracker, err := NewLabObservationTracker(inst)
	if err != nil {
		t.Fatal(err)
	}
	life1 := map[string]any{
		"protocol": LabProtocolVersion, "server_instance_id": inst, "snapshot_seq": int64(1),
		"poisoned": false, "active_total": int64(1),
		"stages": map[string]any{
			"accepted_waiting": int64(0), "preparing": int64(0), "prefilling": int64(1),
			"decoding": int64(0), "output_draining": int64(0), "releasing": int64(0),
		},
		"requests": []any{map[string]any{"request_id": req, "phase": "prefilling", "cancel_requested": false}},
	}
	if err := tracker.AcceptLifecycle(life1); err != nil {
		t.Fatalf("AcceptLifecycle 1: %v", err)
	}
	// Regressing phase from prefilling -> preparing must fail
	lifeBad := deepCopyMap(life1)
	lifeBad["snapshot_seq"] = int64(2)
	lifeBad["stages"].(map[string]any)["prefilling"] = int64(0)
	lifeBad["stages"].(map[string]any)["preparing"] = int64(1)
	lifeBad["requests"].([]any)[0].(map[string]any)["phase"] = "preparing"
	if err := tracker.AcceptLifecycle(lifeBad); err == nil || err.Error() != "lab_observation_regressed" {
		t.Fatalf("expected lab_observation_regressed, got %v", err)
	}
}

func TestTokenBudgetsFixedOutputAndLocalMetrics(t *testing.T) {
	cfg := map[string]any{
		"execution": map[string]any{"warmup_count": int64(1)},
	}
	planned := PlannedTokenBudgetInputs(cfg, []string{"c1", "c2"}, "run")
	if len(planned) != 3 || planned[0].Phase != "warmup" || planned[1].CaseID != "c1" {
		t.Fatalf("PlannedTokenBudgetInputs = %+v", planned)
	}
	tb := map[string]any{
		"definition": TokenBudgetDefinition,
		"entries": []any{
			map[string]any{"phase": "probe", "case_id": nil, "budget": map[string]any{"input_tokens": int64(5)}},
			map[string]any{"phase": "warmup", "case_id": nil, "budget": map[string]any{"input_tokens": int64(6)}},
			map[string]any{"phase": "formal", "case_id": "c1", "budget": map[string]any{"input_tokens": int64(10)}},
			map[string]any{"phase": "formal", "case_id": "c2", "budget": map[string]any{"input_tokens": int64(12)}},
		},
	}
	if _, err := ValidateTokenBudgetInventory(tb, cfg, []string{"c1", "c2"}, "run"); err != nil {
		t.Fatalf("ValidateTokenBudgetInventory: %v", err)
	}
	if pb, err := ProbeTokenBudget(tb); err != nil || !ValuesEqual(pb["input_tokens"], 5) {
		t.Fatalf("ProbeTokenBudget = %+v, %v", pb, err)
	}
	if fb, err := FormalTokenBudgets(tb, []string{"c1", "c2"}); err != nil || len(fb) != 2 {
		t.Fatalf("FormalTokenBudgets = %d, %v", len(fb), err)
	}

	// Fixed-output probe check
	eff := map[string]any{"slots": []any{map[string]any{"params": map[string]any{"ignore_eos": true, "max_tokens": int64(64)}}}}
	resp := map[string]any{
		"execution_state": "completed", "raw_finish_reason": "length",
		"completion_tokens": int64(64), "token_source": "endpoint.usage", "token_scope": "completion_tokens",
	}
	if proof, err := VerifyFixedOutputProbe(eff, resp, 64); err != nil || proof["definition"] != "strict_fixed_output.v1" {
		t.Fatalf("VerifyFixedOutputProbe = %+v, %v", proof, err)
	}

	// Prometheus idle metrics (llama-cpp + strata + omlx)
	prom := "# HELP llamacpp\nllamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"
	obs, err := ParseLocalIdleMetrics("llama-cpp", prom)
	if err != nil || obs["idle"] != true {
		t.Fatalf("ParseLocalIdleMetrics = %+v, %v", obs, err)
	}
	omlxObs, err := VerifyLocalQueue("omlx", "m", nil, map[string]any{
		"status": "ok", "active_requests": int64(0), "waiting_requests": int64(0), "models_loading": int64(0),
	})
	if err != nil || omlxObs["idle"] != true {
		t.Fatalf("VerifyLocalQueue(omlx) = %+v, %v", omlxObs, err)
	}

	// Startup args & credential hygiene
	localCfg := map[string]any{
		"engine": map[string]any{
			"adapter": LocalAdapter, "family": "llama-cpp", "served_model": "qwen",
			"startup_args": []any{"-m", "/models/a.gguf", "-c", "8192"},
		},
		"model":      map[string]any{"local_path": "/models/a.gguf"},
		"conditions": map[string]any{"context_size": int64(8192)},
	}
	if err := ValidateLocalStartupArguments(localCfg); err != nil {
		t.Fatalf("ValidateLocalStartupArguments valid: %v", err)
	}
	localCfg["engine"].(map[string]any)["startup_args"] = []any{"-m", "/models/a.gguf", "--api-key", "secret"}
	if err := ValidateLocalStartupArguments(localCfg); err == nil || err.Error() != "engine_credentials_forbidden" {
		t.Fatalf("expected engine_credentials_forbidden, got %v", err)
	}

	mlxVLMCfg := map[string]any{
		"engine": map[string]any{
			"adapter": LocalAdapter, "family": "mlx-lm", "served_model": "/models/qwen4",
			"startup_args": []any{"-u", "-m", "mlx_vlm.server", "--model", "/models/qwen4", "--max-model-len", "8192"},
		},
		"model":      map[string]any{"local_path": "/models/qwen4"},
		"conditions": map[string]any{"context_size": int64(8192)},
	}
	if err := ValidateLocalStartupArguments(mlxVLMCfg); err != nil {
		t.Fatalf("ValidateLocalStartupArguments(mlx_vlm.server) failed: %v", err)
	}
	mlxVLMCfg["engine"].(map[string]any)["startup_args"] = []any{"-m", "mlx_vlm.server", "--model", "/models/other"}
	if err := ValidateLocalStartupArguments(mlxVLMCfg); err == nil || err.Error() != "local_engine_model_argument_mismatch" {
		t.Fatalf("expected local_engine_model_argument_mismatch, got %v", err)
	}
	mlxVLMCfg["engine"].(map[string]any)["startup_args"] = []any{"-m", "mlx_vlm", "--model", "/models/qwen4"}
	if err := ValidateLocalStartupArguments(mlxVLMCfg); err == nil || err.Error() != "local_engine_entrypoint_mismatch" {
		t.Fatalf("expected local_engine_entrypoint_mismatch, got %v", err)
	}
}

func TestConditionalEventsAndCapacityStop(t *testing.T) {
	spec := map[string]any{"definition": "conditional_events.v1", "clock_id": "clk-1"}
	rows := []map[string]any{
		{
			"kind": "tokens", "source_semantics": "verified_per_token_events", "usage_tokens": int64(3),
			"events": []any{
				map[string]any{"clock_id": "clk-1", "monotonic_ns": int64(1_000_000), "token_index": int64(0), "token_id": int64(10)},
				map[string]any{"clock_id": "clk-1", "monotonic_ns": int64(3_000_000), "token_index": int64(1), "token_id": int64(11)},
				map[string]any{"clock_id": "clk-1", "monotonic_ns": int64(7_000_000), "token_index": int64(2), "token_id": int64(12)},
			},
		},
		{
			"kind": "queue", "source_semantics": "verified_server_queue_events",
			"events": []any{
				map[string]any{"clock_id": "clk-1", "monotonic_ns": int64(1_000_000), "event": "enqueued", "request_id": "r1"},
				map[string]any{"clock_id": "clk-1", "monotonic_ns": int64(2_500_000), "event": "execution_started", "request_id": "r1"},
			},
		},
		{
			"kind": "startup", "source_semantics": "verified_process_lifecycle_events",
			"start_kind": "cold_process", "os_cache_state": "cold",
			"events": []any{
				map[string]any{"clock_id": "clk-1", "monotonic_ns": int64(0), "event": "process_started", "pid": int64(10), "process_start_ticks": int64(50)},
				map[string]any{"clock_id": "clk-1", "monotonic_ns": int64(1_000_000_000), "event": "ready", "pid": int64(10), "process_start_ticks": int64(50)},
				map[string]any{"clock_id": "clk-1", "monotonic_ns": int64(2_000_000_000), "event": "first_valid_answer", "pid": int64(10), "process_start_ticks": int64(50), "protocol_complete": true},
			},
		},
	}
	out, err := ReduceConditionalEventImport(spec, rows, "fixture")
	if err != nil {
		t.Fatalf("ReduceConditionalEventImport: %v", err)
	}
	obs := out["observations"].([]map[string]any)
	if !ValuesEqual(obs[0]["value"], 3.0) || !ValuesEqual(obs[1]["value"], 1.5) || !ValuesEqual(obs[2]["ready_seconds"], 1.0) {
		t.Fatalf("unexpected conditional results: %+v", obs)
	}

	exp := map[string]any{"capacity_stop": "first_failed_request"}
	reqs := []map[string]any{
		{"execution_state": "failed", "request_id": "r1"},
		{"execution_state": "completed", "request_id": "r2"},
	}
	if err := ValidateCapacityStop(exp, reqs, "capacity_scan_failed_request"); !IsEvidenceCode(err, "capacity_stop_protocol_violated") {
		t.Fatalf("expected capacity_stop_protocol_violated, got %v", err)
	}
	reqs[1]["request_id"] = nil
	if err := ValidateCapacityStop(exp, reqs, "capacity_scan_failed_request"); err != nil {
		t.Fatalf("expected valid capacity stop, got %v", err)
	}
}
