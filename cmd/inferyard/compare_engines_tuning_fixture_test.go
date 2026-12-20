package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

func sealCLITuningBlock(
	t *testing.T,
	runsDir, runID string,
	cfg, runtimeDoc, bindDoc, bundle map[string]any,
	decodeTPS float64,
) string {
	t.Helper()
	return sealCLITuningBlockCases(t, runsDir, runID, cfg, runtimeDoc, bindDoc, bundle, nil, nil, decodeTPS)
}

func sealCLITuningBlockCases(
	t *testing.T,
	runsDir, runID string,
	cfg, runtimeDoc, bindDoc, bundle map[string]any,
	selectedCaseIDs []string,
	caseDecodeTPS map[string]float64,
	decodeTPS float64,
) string {
	t.Helper()
	return sealCLITuningBlockWithCancel(t, runsDir, runID, cfg, runtimeDoc, bindDoc, bundle, selectedCaseIDs, caseDecodeTPS, decodeTPS, false)
}

func sealCLITuningBlockWithCancel(
	t *testing.T,
	runsDir, runID string,
	cfg, runtimeDoc, bindDoc, bundle map[string]any,
	selectedCaseIDs []string,
	caseDecodeTPS map[string]float64,
	decodeTPS float64,
	cancelBeforeFirst bool,
) string {
	t.Helper()
	const bootID = "boot-cli"
	const clockID = bootID + ":CLOCK_MONOTONIC"
	cfgBytes, _ := canonicaljson.MarshalCompact(cfg)
	bndBytes, _ := canonicaljson.MarshalCompact(bundle)
	allRawCases := bundle["cases"].([]any)
	rawCases := allRawCases
	if len(selectedCaseIDs) > 0 {
		byID := make(map[string]any, len(allRawCases))
		for _, rc := range allRawCases {
			byID[rc.(map[string]any)["case_id"].(string)] = rc
		}
		rawCases = make([]any, 0, len(selectedCaseIDs))
		for _, cid := range selectedCaseIDs {
			rc, ok := byID[cid]
			if !ok {
				t.Fatalf("unknown case_id %q in CLI tuning fixture", cid)
			}
			rawCases = append(rawCases, rc)
		}
	}
	caseIDs := make([]any, len(rawCases))
	for i, rc := range rawCases {
		caseIDs[i] = rc.(map[string]any)["case_id"]
	}
	exp := map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "experiment_id": "exp-" + runID, "name": runID,
		"definition_versions": config.DefaultDefinitionVersions(), "execution": config.FixedSerialExecution(),
		"comparison": map[string]any{"mode": "config", "factor": "tuning"},
		"budget":     map[string]any{"max_requests": int64(50), "max_wall_seconds": int64(3600), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
		"workloads": []any{map[string]any{
			"workload_id": "w1", "purpose": "quality",
			"config":   map[string]any{"path": "config.frozen.json", "sha256": evidence.SHA256Bytes(cfgBytes)},
			"bundle":   map[string]any{"path": "bundle.json", "sha256": evidence.SHA256Bytes(bndBytes)},
			"protocol": map[string]any{"kind": "fixed", "case_ids": caseIDs}, "repeats": int64(1),
			"input_target_tokens": nil, "output_budget_tokens": int64(128), "timeout_seconds": int64(180), "overhead_budget_seconds": 10.0,
		}},
	}
	planObj, err := config.CompilePlan(exp)
	if err != nil {
		t.Fatal(err)
	}
	tid := planObj["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: runsDir, RunID: runID, ClockID: clockID,
		RunMeta: map[string]any{
			"kind": "run", "execution_mode": "single", "origin": "measured", "schema_version": int64(evidence.SchemaVersion),
			"run_id": runID, "experiment_id": exp["experiment_id"], "trial_id": tid, "plan_sha256": planObj["plan_sha256"],
			"parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0-cli", "tool_source_sha256": strings.Repeat("d", 64),
			"definition_versions": exp["definition_versions"], "resumed_case_ids": []any{}, "diagnostic": false,
		},
		Plan: planObj,
		Selection: map[string]any{
			"schema_version": int64(evidence.SchemaVersion), "run_id": runID, "trial_id": tid, "case_ids": caseIDs,
			"scorer_sha256": scoring.ScorerHash(scoring.ScorerVersion),
			"config_sha256": evidence.SHA256Bytes(cfgBytes), "bundle_sha256": evidence.SHA256Bytes(bndBytes), "parent_events_sha256": nil,
		},
		Config: cfg, Bundle: bundle,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()

	rawMetrics := "llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"
	capObs := map[string]any{
		"definition": evidence.LocalObservationDefinition, "family": "llama-cpp", "mode": "native", "engine": config.LocalAdapter,
		"generation": "/v1/chat/completions", "request_id_scope": "client_only",
		"native_cancel":    map[string]any{"value": nil, "missing_reason": "request_cancel_endpoint_not_discovered"},
		"process_evidence": "bound_local_process_and_assets_not_engine_drain",
		"endpoints": map[string]any{
			"/v1/models": map[string]any{"available": true, "missing_reason": nil, "status_code": int64(200), "body": `{"data":[{"id":"cli-model"}]}`},
			"/props":     map[string]any{"available": true, "missing_reason": nil, "status_code": int64(200), "body": `{"build_info":"b11200-deadbeef"}`},
			"/metrics":   map[string]any{"available": true, "missing_reason": nil, "status_code": int64(200), "body": rawMetrics},
		},
	}
	parsedProps, _ := evidence.ParseLocalService("llama-cpp", map[string]any{"build_info": "b11200-deadbeef"}, cfg, nil, nil)
	rtBytes, _ := canonicaljson.MarshalCompact(runtimeDoc)
	bindBytes, _ := canonicaljson.MarshalCompact(bindDoc)
	engCfg, epCfg, mdlCfg := cfg["engine"].(map[string]any), cfg["endpoint"].(map[string]any), cfg["model"].(map[string]any)
	_ = j.Observe("engine_capabilities", "pre_idle", "", capObs)
	_ = j.Observe("service_properties", "pre_idle", "", map[string]any{"service": parsedProps, "observation": capObs})
	_ = j.Observe("identity", "post_probe", "", map[string]any{
		"local_engine": map[string]any{"runtime": runtimeDoc, "binding": bindDoc},
		"files": []any{
			map[string]any{"path": engCfg["installation_path"], "sha256": engCfg["installation_sha256"], "size": int64(len(rtBytes))},
			map[string]any{"path": epCfg["binding_path"], "sha256": epCfg["binding_sha256"], "size": int64(len(bindBytes))},
			map[string]any{"path": mdlCfg["template_path"], "sha256": mdlCfg["template_sha256"], "size": int64(14)},
		},
	})
	envSnap := map[string]any{
		"platform": "Linux", "architecture": "x86_64", "kernel": "6.8.0-cli",
		"os_release": map[string]any{"ID": "cli", "VERSION_ID": "1"},
		"cpu_flags":  []any{"avx2"}, "scaling_driver": "acpi-cpufreq",
		"cpu_model": "CLI CPU", "logical_cpus": int64(4), "memory_total_bytes": int64(16) << 30,
		"ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance",
		"swap_pages": map[string]any{"pswpin": int64(0), "pswpout": int64(0)},
		"cpu_policies": map[string]any{
			"source": "linux.sysfs.cpufreq.policy.v1", "online_cpus": []any{int64(0), int64(1), int64(2), int64(3)},
			"policies": []any{map[string]any{
				"policy_id": "policy0", "affected_cpus": []any{int64(0), int64(1), int64(2), int64(3)},
				"related_cpus":   []any{int64(0), int64(1), int64(2), int64(3)},
				"scaling_driver": "acpi-cpufreq", "scaling_governor": "powersave",
				"energy_performance_preference": "balance_performance",
				"scaling_min_freq":              int64(2000000), "scaling_max_freq": int64(4000000),
			}},
		},
	}
	_ = j.Observe("environment", "start", "", envSnap)
	_ = j.Observe("environment", "end", "", envSnap)
	queueObs, _ := evidence.VerifyLocalQueue("llama-cpp", "cli-model", &rawMetrics, nil)
	nativeObs := map[string]any{
		"scope": "native_endpoints", "missing_reason": "native_lifecycle_unavailable", "cancellation": nil,
		"signals": map[string]any{
			"/metrics": map[string]any{"available": true, "missing_reason": nil, "status_code": int64(200), "body": rawMetrics},
			"queue_snapshot": map[string]any{
				"definition": "local-engine-queue.v1", "family": "llama-cpp", "served_model": "cli-model",
				"binding": bindDoc["service"], "source": "/metrics", "raw_metrics": rawMetrics,
				"observation": queueObs, "client_uncertain": false, "missing_reason": nil,
			},
		},
	}
	cur := int64(1_000_000_000)
	_ = j.AppendEnvironment(map[string]any{"monotonic_ns": cur - 5_000_000, "phase": "formal", "snapshot": envSnap})
	_ = j.AppendSchedule(map[string]any{"scheduled_ns": cur - 5_000_000, "actual_ns": cur - 4_900_000, "late_ns": int64(100_000), "collector_work_ns": int64(50_000)})
	policy := bundle["answer_policy"].(map[string]any)
	execCases, stopReason := rawCases, "plan_finished"
	if cancelBeforeFirst {
		execCases, stopReason = nil, "user_cancelled"
	}
	for idx, rc := range execCases {
		cm := rc.(map[string]any)
		cid, ans := cm["case_id"].(string), cm["reference_answer"].(string)
		reqID, clientID := fmt.Sprintf("%s:formal:%d", runID, idx+1), fmt.Sprintf("%032x", idx+1)
		body, _ := evidence.RequestBodyForAdapter(cfg, cm["prompt"].(string), true)
		evBody := map[string]any{"model": "cli-model", "messages": body["messages"], "stream": true, "generation": cfg["generation"]}
		start, end := cur, cur+200_000_000
		_ = j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body})
		_ = j.AppendEvent(map[string]any{"event_type": "native_observed", "phase": "formal", "request_id": nil, "monotonic_ns": start - 10, "data": nativeObs})
		_ = j.AppendEnvironment(map[string]any{"monotonic_ns": start + 100_000_000, "phase": "formal", "snapshot": envSnap})
		_ = j.AppendEvent(map[string]any{"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": start - 1, "data": map[string]any{"case_id": cid, "plan_index": int64(idx), "attempt": int64(1), "body": evBody}})
		_ = j.AppendEvent(map[string]any{"event_type": "arrival_capture", "phase": "formal", "request_id": reqID, "monotonic_ns": start, "data": map[string]any{"streaming": true, "source": "decoded_delta"}})
		_ = j.AppendEvent(map[string]any{"event_type": "http_response", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 100_000, "data": map[string]any{"status_code": int64(200)}})
		_ = j.AppendEvent(map[string]any{"event_type": "block_arrived", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 1_000_000, "data": map[string]any{"index": int64(1), "channel": "content"}})
		_ = j.AppendEvent(map[string]any{"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 1_000_000, "data": map[string]any{"text": ans}})
		c1, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": ans}, "finish_reason": nil}}})
		c2, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "usage": map[string]any{"prompt_tokens": 20, "completion_tokens": 20}})
		_ = j.AppendEvent(map[string]any{"event_type": "native_wire", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 1_000_000, "data": map[string]any{"client_request_id": clientID, "text": fmt.Sprintf("data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", c1, c2)}})
		_ = j.AppendEvent(map[string]any{"event_type": "lab_usage", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 250_000, "data": map[string]any{"prompt_tokens": int64(20), "completion_tokens": int64(20), "cached_tokens": nil, "reasoning_tokens": nil, "usage_missing_reasons": map[string]any{"prompt_tokens": nil, "completion_tokens": nil, "cached_tokens": "not_reported", "reasoning_tokens": "not_reported"}}})
		_ = j.AppendEvent(map[string]any{"event_type": "usage", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 200_000, "data": map[string]any{"completion_tokens": int64(20), "prompt_tokens": int64(20), "source": "endpoint.usage", "scope": "completion_tokens"}})
		_ = j.AppendEvent(map[string]any{"event_type": "finish", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 150_000, "data": map[string]any{"raw_finish_reason": "stop"}})
		caseTPS := decodeTPS
		if caseDecodeTPS != nil {
			if v, ok := caseDecodeTPS[cid]; ok {
				caseTPS = v
			}
		}
		predMS := 19.0 * 1000.0 / caseTPS
		_ = j.AppendEvent(map[string]any{"event_type": "engine_timings", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 100_000, "data": timing.CaptureTimings(map[string]any{"cache_n": int64(0), "prompt_n": int64(20), "predicted_n": int64(20), "prompt_ms": 10.0, "predicted_ms": predMS}, true, timing.ServerDefinition)})
		_ = j.AppendEvent(map[string]any{"event_type": "protocol_end", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{}})
		_ = j.AppendEvent(map[string]any{"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false, "error_category": nil, "protocol_complete": true, "t_send_ns": start, "t_first_content_ns": start + 1_000_000, "t_first_answer_ns": start + 1_000_000, "t_terminal_ns": end, "content": ans, "reasoning": "", "completion_tokens": int64(20), "token_source": "endpoint.usage", "token_scope": "completion_tokens"}})
		_ = j.Observe("native_clean_receipt", "client_complete", reqID, map[string]any{"run_id": runID, "request_id": reqID, "client_request_id": clientID, "dirty_token": strings.Repeat("1", 32), "completion_scope": "client_http", "basis": "validated_http_response_and_closed_context", "finish_reason": "stop", "missing_reason": "native_lifecycle_unavailable"})
		_ = j.AppendEvent(map[string]any{"event_type": "native_observed", "phase": "formal", "request_id": reqID, "monotonic_ns": end + 50_000, "data": nativeObs})
		caseRaw, _ := canonicaljson.MarshalCompact(cm)
		scRes, _ := scoring.ScoreCaseBytes(caseRaw, ans, policy, scoring.ScorerVersion, "stop")
		_ = j.AppendEvent(map[string]any{"event_type": "score", "phase": "scoring", "request_id": reqID, "monotonic_ns": end + 100_000, "data": scRes})
		cur = end + 10_000_000
	}
	_ = j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": cur, "data": map[string]any{"reason": stopReason}})
	if _, err := j.Seal(evidence.TrialSealOptions{EngineObservation: capObs}); err != nil {
		t.Fatal(err)
	}
	return j.Dir()
}
