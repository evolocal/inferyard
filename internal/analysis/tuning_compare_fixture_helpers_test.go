package analysis

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

func tuningEnvSnapshot(swapIn int64, governor string) map[string]any {
	return map[string]any{
		"platform": "Linux", "architecture": "x86_64", "kernel": "6.8.0-unit",
		"os_release": map[string]any{"ID": "unit", "VERSION_ID": "1"},
		"cpu_flags":  []any{"avx2"}, "scaling_driver": "acpi-cpufreq",
		"cpu_model": "Unit CPU", "logical_cpus": int64(4),
		"memory_total_bytes": int64(16) << 30, "ac_online": true,
		"profile": "balanced", "governor": governor, "epp": "balance_performance",
		"swap_pages": map[string]any{"pswpin": swapIn, "pswpout": int64(0)},
		"cpu_policies": map[string]any{
			"source": "linux.sysfs.cpufreq.policy.v1", "online_cpus": []any{int64(0), int64(1), int64(2), int64(3)},
			"policies": []any{map[string]any{
				"policy_id": "policy0", "affected_cpus": []any{int64(0), int64(1), int64(2), int64(3)},
				"related_cpus":   []any{int64(0), int64(1), int64(2), int64(3)},
				"scaling_driver": "acpi-cpufreq", "scaling_governor": governor,
				"energy_performance_preference": "balance_performance",
				"scaling_min_freq":              int64(2000000), "scaling_max_freq": int64(4000000),
			}},
		},
	}
}

func appendTuningTrialCaseRecord(
	t *testing.T,
	j *evidence.TrialJournal,
	spec tuningTrialFixtureSpec,
	cm, policy, startEnv, nativeObsPayload, epCfg map[string]any,
	idx int,
	start, end, durNS, compToks, rssVal int64,
) string {
	t.Helper()
	cid := asString(cm["case_id"])
	reqID := fmt.Sprintf("%s:formal:%d", spec.runID, idx+1)
	clientReqID := fmt.Sprintf("%032x", idx+1)
	shouldPass := true
	if spec.passMap != nil {
		if p, ok := spec.passMap[cid]; ok {
			shouldPass = p
		}
	}
	ans := asString(cm["reference_answer"])
	if !shouldPass {
		ans = "WRONG_ANSWER"
	}
	body, err := evidence.RequestBodyForAdapter(spec.cfg, asString(cm["prompt"]), true)
	if err != nil {
		t.Fatalf("RequestBodyForAdapter: %v", err)
	}
	evBody := map[string]any{
		"model": "qwen4-unit", "messages": body["messages"],
		"stream": true, "generation": spec.cfg["generation"],
	}
	mustOK := func(label string, err error) {
		if err != nil {
			t.Fatalf("%s (%s): %v", label, reqID, err)
		}
	}
	mustOK("PrepareRequest", j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body}))
	mustOK("native_observed pre", j.AppendEvent(map[string]any{"event_type": "native_observed", "phase": "formal", "request_id": nil, "monotonic_ns": start - 10, "data": nativeObsPayload}))
	mustOK("AppendEnvironment", j.AppendEnvironment(map[string]any{"monotonic_ns": start + durNS/2, "phase": "formal", "snapshot": startEnv}))
	mustOK("request_started", j.AppendEvent(map[string]any{"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": start - 1, "data": map[string]any{"case_id": cid, "plan_index": int64(idx), "attempt": int64(1), "body": evBody}}))
	mustOK("arrival_capture", j.AppendEvent(map[string]any{"event_type": "arrival_capture", "phase": "formal", "request_id": reqID, "monotonic_ns": start, "data": map[string]any{"streaming": true, "source": "decoded_delta"}}))
	mustOK("http_response", j.AppendEvent(map[string]any{"event_type": "http_response", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 100_000, "data": map[string]any{"status_code": int64(200)}}))
	mustOK("block_arrived", j.AppendEvent(map[string]any{"event_type": "block_arrived", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 1_000_000, "data": map[string]any{"index": int64(1), "channel": "content"}}))
	mustOK("content", j.AppendEvent(map[string]any{"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 1_000_000, "data": map[string]any{"text": ans}}))
	sseChunk1, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": ans}, "finish_reason": nil}}})
	sseChunk2, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "usage": map[string]any{"prompt_tokens": 30, "completion_tokens": compToks}})
	wireText := fmt.Sprintf("data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", sseChunk1, sseChunk2)
	mustOK("native_wire", j.AppendEvent(map[string]any{"event_type": "native_wire", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 1_000_000, "data": map[string]any{"client_request_id": clientReqID, "text": wireText}}))
	mustOK("lab_usage", j.AppendEvent(map[string]any{"event_type": "lab_usage", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 250_000, "data": map[string]any{
		"prompt_tokens": int64(30), "completion_tokens": compToks, "cached_tokens": nil, "reasoning_tokens": nil,
		"usage_missing_reasons": map[string]any{"prompt_tokens": nil, "completion_tokens": nil, "cached_tokens": "not_reported", "reasoning_tokens": "not_reported"},
	}}))
	mustOK("usage", j.AppendEvent(map[string]any{"event_type": "usage", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 200_000, "data": map[string]any{"completion_tokens": compToks, "prompt_tokens": int64(30), "source": "endpoint.usage", "scope": "completion_tokens"}}))
	mustOK("finish", j.AppendEvent(map[string]any{"event_type": "finish", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 150_000, "data": map[string]any{"raw_finish_reason": "stop"}}))
	decodeTPS := spec.decodeTPS
	if spec.caseDecodeTPS != nil {
		if v, ok := spec.caseDecodeTPS[cid]; ok {
			decodeTPS = v
		}
	}
	if decodeTPS > 0 {
		predMS := float64(compToks-1) * 1000.0 / decodeTPS
		timings := timing.CaptureTimings(map[string]any{"cache_n": int64(0), "prompt_n": int64(30), "predicted_n": compToks, "prompt_ms": 15.0, "predicted_ms": predMS}, true, timing.ServerDefinition)
		mustOK("engine_timings", j.AppendEvent(map[string]any{"event_type": "engine_timings", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 100_000, "data": timings}))
	}
	mustOK("protocol_end", j.AppendEvent(map[string]any{"event_type": "protocol_end", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{}}))
	mustOK("request_finished", j.AppendEvent(map[string]any{"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{
		"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false,
		"error_category": nil, "protocol_complete": true,
		"t_send_ns": start, "t_first_content_ns": start + 1_000_000, "t_first_answer_ns": start + 1_000_000,
		"t_terminal_ns": end, "content": ans, "reasoning": "",
		"completion_tokens": compToks, "token_source": "endpoint.usage", "token_scope": "completion_tokens",
	}}))
	mustOK("native_clean_receipt", j.Observe("native_clean_receipt", "client_complete", reqID, map[string]any{
		"run_id": spec.runID, "request_id": reqID, "client_request_id": clientReqID,
		"dirty_token": strings.Repeat("1", 32), "completion_scope": "client_http",
		"basis": "validated_http_response_and_closed_context", "finish_reason": "stop",
		"missing_reason": "native_lifecycle_unavailable",
	}))
	mustOK("native_observed post", j.AppendEvent(map[string]any{"event_type": "native_observed", "phase": "formal", "request_id": reqID, "monotonic_ns": end + 50_000, "data": nativeObsPayload}))
	caseRaw, _ := canonicaljson.MarshalCompact(cm)
	scRes, err := scoring.ScoreCaseBytes(caseRaw, ans, policy, scoring.ScorerVersion, "stop")
	if err != nil {
		t.Fatalf("ScoreCaseBytes(%s): %v", cid, err)
	}
	mustOK("score", j.AppendEvent(map[string]any{"event_type": "score", "phase": "scoring", "request_id": reqID, "monotonic_ns": end + 100_000, "data": scRes}))
	_ = j.AppendMemory(map[string]any{
		"phase": "formal", "request_id": reqID, "metric_name": "service_rss",
		"value": rssVal, "unit": "bytes", "source": "unit_fixture",
		"read_started_ns": start + 2_000_000, "read_finished_ns": start + 3_000_000,
		"server_pid": epCfg["server_pid"], "process_start_ticks": epCfg["process_start_ticks"], "missing_reason": nil,
	})
	return reqID
}
