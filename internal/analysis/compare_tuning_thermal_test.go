package analysis

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
	"inferyard/internal/tuning"
)

type thermalBlockSpec struct {
	startUTC      time.Time
	duration      time.Duration
	decodeTPS     float64
	samples       []map[string]any
	safetyTempC   []float64
}

func buildFrozenTuningThermalPlan(t *testing.T, washMin, washTemp, washFreq *float64) (*config.FrozenTuningPlan, map[string]any, map[string]any, map[string]any, map[string]any) {
	t.Helper()
	root, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeCanon := func(path string, v any) string {
		b, mErr := canonicaljson.MarshalCompact(v)
		if mErr != nil {
			t.Fatal(mErr)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return evidence.SHA256Bytes(b)
	}
	sv := int64(evidence.SchemaVersion)
	workDir := filepath.Join(root, "engine")
	exePath := filepath.Join(workDir, "llama-server")
	exeBytes := []byte("#!/bin/sh\nexit 0\n")
	modelPath, tmplPath := filepath.Join(root, "model.gguf"), filepath.Join(root, "chat.jinja")
	tmplBytes := []byte("{{ messages }}")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		p string
		b []byte
	}{{exePath, exeBytes}, {modelPath, []byte("gguf")}, {tmplPath, tmplBytes}} {
		if err := os.WriteFile(f.p, f.b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	exeSHA, tmplSHA := evidence.SHA256Bytes(exeBytes), evidence.SHA256Bytes(tmplBytes)
	runtimeDoc := map[string]any{
		"schema_version": sv, "definition": "local-engine-runtime.v1", "python": nil, "unresolved_libraries": []any{},
		"installation": map[string]any{"schema_version": sv, "definition": "local-engine-installation.v1", "family": "llama-cpp", "executable": exePath, "working_directory": workDir, "environment": map[string]any{}},
		"roots":        []any{map[string]any{"path": workDir, "entries": []any{map[string]any{"path": "llama-server", "sha256": exeSHA, "size": int64(len(exeBytes)), "symlink": nil}}}},
	}
	instPath := filepath.Join(root, "installation.json")
	instSHA := writeCanon(instPath, runtimeDoc)

	bundleRaw := fmt.Sprintf(`{"schema_version":%d,"bundle_id":"thermal-qa","version":"v1","language":"zh-CN","task_protocol":"quality","license_note":"synthetic","answer_policy":{"ignore_empty_lines":true,"instruction_newlines":"crlf_to_lf","reasoning":"separate_channel_excluded_content_unchanged","strip_line_edges":true,"unicode_normalization":"none"},"cases":[{"case_id":"qa-01","category":"qa","prompt":"Q1?","reference_answer":"A1","rules":{"answers":["A1"],"normalization":"nfkc_strip"}},{"case_id":"qa-02","category":"qa","prompt":"Q2?","reference_answer":"A2","rules":{"answers":["A2"],"normalization":"nfkc_strip"}}]}`, sv)
	parsedBundle, err := canonicaljson.ParseStrict([]byte(bundleRaw))
	if err != nil {
		t.Fatal(err)
	}
	bundleDoc := parsedBundle.(map[string]any)
	bundlePath := filepath.Join(root, "bundle.json")
	writeCanon(bundlePath, bundleDoc)

	writeSide := func(name string, extra []string) (string, map[string]any) {
		args := append([]string{"-m", modelPath, "-c", "8192", "--host", "127.0.0.1", "--port", "18080"}, extra...)
		var buf bytes.Buffer
		buf.WriteString(exePath + "\x00")
		argsAny := make([]any, len(args))
		for i, a := range args {
			buf.WriteString(a + "\x00")
			argsAny[i] = a
		}
		bind := map[string]any{
			"schema_version": sv, "definition": "local-engine-binding.v1", "installation_sha256": instSHA,
			"service": map[string]any{
				"pid": int64(5151), "start_ticks": int64(6161), "origin": "http://127.0.0.1:18080", "address": "127.0.0.1", "port": int64(18080),
				"executable_sha256": exeSHA, "argv_sha256": evidence.SHA256Bytes(buf.Bytes()), "cwd_sha256": evidence.SHA256Bytes([]byte(workDir)),
				"listener_inode": nil, "listener_identity": "tcp://127.0.0.1:18080/pid:5151", "listener_source": "lsof:TCP:LISTEN:pid",
				"model_binding": map[string]any{"engine": "llama-cpp", "path": modelPath, "device": int64(1), "inode": int64(2), "source": "verified_startup_file_identity"},
				"workers":       []any{},
			},
		}
		bindPath := filepath.Join(root, name+"-binding.json")
		bindSHA := writeCanon(bindPath, bind)
		cfg := map[string]any{
			"schema_version": sv, "definition": config.LocalConfigDefinition,
			"device":     map[string]any{"id": "dev-th", "client_position": "same_host_native"},
			"model":      map[string]any{"display_name": "ThermalModel", "repo": "org/th", "revision": "v1", "kind": "gguf", "local_path": modelPath, "packing": "Q4_K_M", "template_path": tmplPath, "template_sha256": tmplSHA},
			"engine":     map[string]any{"adapter": config.LocalAdapter, "family": "llama-cpp", "backend": "metal", "installation_path": instPath, "installation_sha256": instSHA, "startup_args": argsAny, "working_directory": workDir, "environment": map[string]any{}, "served_model": "th-model"},
			"endpoint":   map[string]any{"url": "http://127.0.0.1:18080", "server_pid": int64(5151), "process_start_ticks": int64(6161), "binding_path": bindPath, "binding_sha256": bindSHA},
			"bundle":     map[string]any{"path": bundlePath, "version": "v1"},
			"generation": map[string]any{"temperature": int64(0), "max_tokens": int64(64), "reasoning_mode": "off"},
			"conditions": map[string]any{"context_size": int64(8192), "cache_policy": "unknown", "ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance", "model_loaded": true, "background_load": "idle"},
			"safety":     map[string]any{"interval_seconds": 1.0, "check_environment": true},
			"output":     map[string]any{"root": filepath.Join(root, "out")},
		}
		cfgPath := filepath.Join(root, name+"-config.json")
		writeCanon(cfgPath, cfg)
		return cfgPath, bind
	}
	leftPath, bindA := writeSide("left", nil)
	rightPath, bindB := writeSide("right", []string{"-fa", "on"})
	planDir := filepath.Join(root, "frozen-plan")
	if _, err := config.FreezeTuningComparisonPlan(config.TuningComparisonPlanOptions{
		LeftConfigs:           []string{leftPath},
		RightConfigs:          []string{rightPath},
		Schedule:              config.TuningScheduleABBA,
		Destination:           planDir,
		WashoutMinSeconds:     washMin,
		WashoutMaxTempDeltaC:  washTemp,
		WashoutMaxFreqDropPct: washFreq,
	}); err != nil {
		t.Fatalf("FreezeTuningComparisonPlan: %v", err)
	}
	frozen, err := config.ReadFrozenTuningPlan(planDir)
	if err != nil {
		t.Fatalf("ReadFrozenTuningPlan: %v", err)
	}
	return frozen, runtimeDoc, bindA, bindB, bundleDoc
}

func sealThermalBlock(t *testing.T, runsDir, runID string, cfg, runtimeDoc, bindDoc, bundle map[string]any, spec thermalBlockSpec) string {
	t.Helper()
	sv := int64(evidence.SchemaVersion)
	cfgBytes, _ := canonicaljson.MarshalCompact(cfg)
	bndBytes, _ := canonicaljson.MarshalCompact(bundle)
	rawCases := bundle["cases"].([]any)
	caseIDs := make([]any, len(rawCases))
	for i, rc := range rawCases {
		caseIDs[i] = rc.(map[string]any)["case_id"]
	}
	exp := map[string]any{
		"schema_version": sv, "experiment_id": "exp-" + runID, "name": runID,
		"definition_versions": config.DefaultDefinitionVersions(), "execution": config.FixedSerialExecution(),
		"comparison": map[string]any{"mode": "config", "factor": "tuning"},
		"budget":     map[string]any{"max_requests": int64(20), "max_wall_seconds": int64(3600), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
		"workloads": []any{map[string]any{
			"workload_id": "w1", "purpose": "quality", "repeats": int64(1), "input_target_tokens": nil,
			"output_budget_tokens": int64(64), "timeout_seconds": int64(180), "overhead_budget_seconds": 10.0,
			"config": map[string]any{"path": "config.frozen.json", "sha256": evidence.SHA256Bytes(cfgBytes)},
			"bundle": map[string]any{"path": "bundle.json", "sha256": evidence.SHA256Bytes(bndBytes)},
			"protocol": map[string]any{"kind": "fixed", "case_ids": caseIDs},
		}},
	}
	planObj, err := config.CompilePlan(exp)
	if err != nil {
		t.Fatal(err)
	}
	tid := planObj["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
	clockNow := spec.startUTC
	if clockNow.IsZero() {
		clockNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	}
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true, OutputRoot: runsDir, RunID: runID, ClockID: "boot-th:CLOCK_MONOTONIC",
		Plan: planObj, Config: cfg, Bundle: bundle, Now: func() time.Time { return clockNow },
		RunMeta: map[string]any{
			"kind": "run", "execution_mode": "single", "origin": "measured", "schema_version": sv,
			"run_id": runID, "experiment_id": exp["experiment_id"], "trial_id": tid, "plan_sha256": planObj["plan_sha256"],
			"parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0-test", "tool_source_sha256": strings.Repeat("d", 64),
			"definition_versions": exp["definition_versions"], "resumed_case_ids": []any{}, "diagnostic": false,
		},
		Selection: map[string]any{
			"schema_version": sv, "run_id": runID, "trial_id": tid, "case_ids": caseIDs,
			"scorer_sha256": scoring.ScorerHash(scoring.ScorerVersion), "config_sha256": evidence.SHA256Bytes(cfgBytes),
			"bundle_sha256": evidence.SHA256Bytes(bndBytes), "parent_events_sha256": nil,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()

	rawMetrics := "llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"
	capRaw := fmt.Sprintf(`{"definition":%q,"family":"llama-cpp","mode":"native","engine":%q,"generation":"/v1/chat/completions","request_id_scope":"client_only","native_cancel":{"value":null,"missing_reason":"request_cancel_endpoint_not_discovered"},"process_evidence":"bound_local_process_and_assets_not_engine_drain","endpoints":{"/v1/models":{"available":true,"missing_reason":null,"status_code":200,"body":"{\"data\":[{\"id\":\"th-model\"}]}"},"/props":{"available":true,"missing_reason":null,"status_code":200,"body":"{\"build_info\":\"b11200-deadbeef\"}"},"/metrics":{"available":true,"missing_reason":null,"status_code":200,"body":%q}}}`, evidence.LocalObservationDefinition, config.LocalAdapter, rawMetrics)
	capAny, _ := canonicaljson.ParseStrict([]byte(capRaw))
	capObs := capAny.(map[string]any)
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
	envAny, _ := canonicaljson.ParseStrict([]byte(`{"platform":"Linux","architecture":"x86_64","kernel":"6.8.0-th","os_release":{"ID":"th","VERSION_ID":"1"},"cpu_flags":["avx2"],"scaling_driver":"acpi-cpufreq","cpu_model":"TH CPU","logical_cpus":4,"memory_total_bytes":17179869184,"ac_online":true,"profile":"balanced","governor":"powersave","epp":"balance_performance","swap_pages":{"pswpin":0,"pswpout":0},"cpu_policies":{"source":"linux.sysfs.cpufreq.policy.v1","online_cpus":[0,1,2,3],"policies":[{"policy_id":"policy0","affected_cpus":[0,1,2,3],"related_cpus":[0,1,2,3],"scaling_driver":"acpi-cpufreq","scaling_governor":"powersave","energy_performance_preference":"balance_performance","scaling_min_freq":2000000,"scaling_max_freq":4000000}]}}`))
	envSnap := envAny.(map[string]any)
	_ = j.Observe("environment", "start", "", envSnap)
	_ = j.Observe("environment", "end", "", envSnap)
	queueObs, _ := evidence.VerifyLocalQueue("llama-cpp", "th-model", &rawMetrics, nil)
	nativeObs := map[string]any{
		"scope": "native_endpoints", "missing_reason": "native_lifecycle_unavailable", "cancellation": nil,
		"signals": map[string]any{
			"/metrics": map[string]any{"available": true, "missing_reason": nil, "status_code": int64(200), "body": rawMetrics},
			"queue_snapshot": map[string]any{
				"definition": "local-engine-queue.v1", "family": "llama-cpp", "served_model": "th-model",
				"binding": bindDoc["service"], "source": "/metrics", "raw_metrics": rawMetrics,
				"observation": queueObs, "client_uncertain": false, "missing_reason": nil,
			},
		},
	}

	cur := int64(1_000_000_000)
	_ = j.AppendEnvironment(map[string]any{"monotonic_ns": cur - 5_000_000, "phase": "formal", "snapshot": envSnap})
	_ = j.AppendSchedule(map[string]any{"scheduled_ns": cur - 5_000_000, "actual_ns": cur - 4_900_000, "late_ns": int64(100_000), "collector_work_ns": int64(50_000)})
	for _, s := range spec.samples {
		if err := j.AppendMemory(s); err != nil {
			t.Fatalf("AppendMemory: %v", err)
		}
	}
	for i, tempC := range spec.safetyTempC {
		if err := j.AppendSafetyCheck(map[string]any{
			"definition": "safety_check_trace.v1", "stage": "boundary", "monotonic_ns": cur + int64(i)*1_000_000,
			"observation": map[string]any{
				"temperature_samples": []any{map[string]any{"collector": "macos-smc.v1", "source": "AppleSMC:Tp01", "value": tempC, "missing_reason": nil}},
			},
		}); err != nil {
			t.Fatalf("AppendSafetyCheck: %v", err)
		}
	}

	policy := bundle["answer_policy"].(map[string]any)
	for idx, rc := range rawCases {
		cm := rc.(map[string]any)
		cid, ans := cm["case_id"].(string), cm["reference_answer"].(string)
		reqID, clientID, start, end := fmt.Sprintf("%s:formal:%d", runID, idx+1), fmt.Sprintf("%032x", idx+1), cur, cur+200_000_000
		body, _ := evidence.RequestBodyForAdapter(cfg, cm["prompt"].(string), true)
		_ = j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body})
		_ = j.AppendEnvironment(map[string]any{"monotonic_ns": start + 100_000_000, "phase": "formal", "snapshot": envSnap})
		c1, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": ans}, "finish_reason": nil}}})
		c2, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "usage": map[string]any{"prompt_tokens": 20, "completion_tokens": 20}})
		caseRaw, _ := canonicaljson.MarshalCompact(cm)
		scRes, _ := scoring.ScoreCaseBytes(caseRaw, ans, policy, scoring.ScorerVersion, "stop")
		for _, e := range []struct {
			et, ph string
			rid    any
			ns     int64
			d      map[string]any
		}{
			{"native_observed", "formal", nil, start - 10, nativeObs},
			{"request_started", "formal", reqID, start - 1, map[string]any{"case_id": cid, "plan_index": int64(idx), "attempt": int64(1), "body": map[string]any{"model": "th-model", "messages": body["messages"], "stream": true, "generation": cfg["generation"]}}},
			{"arrival_capture", "formal", reqID, start, map[string]any{"streaming": true, "source": "decoded_delta"}},
			{"http_response", "formal", reqID, start + 100_000, map[string]any{"status_code": int64(200)}},
			{"block_arrived", "formal", reqID, start + 1_000_000, map[string]any{"index": int64(1), "channel": "content"}},
			{"content", "formal", reqID, start + 1_000_000, map[string]any{"text": ans}},
			{"native_wire", "formal", reqID, start + 1_000_000, map[string]any{"client_request_id": clientID, "text": fmt.Sprintf("data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", c1, c2)}},
			{"lab_usage", "formal", reqID, end - 250_000, map[string]any{"prompt_tokens": int64(20), "completion_tokens": int64(20), "cached_tokens": nil, "reasoning_tokens": nil, "usage_missing_reasons": map[string]any{"prompt_tokens": nil, "completion_tokens": nil, "cached_tokens": "not_reported", "reasoning_tokens": "not_reported"}}},
			{"usage", "formal", reqID, end - 200_000, map[string]any{"completion_tokens": int64(20), "prompt_tokens": int64(20), "source": "endpoint.usage", "scope": "completion_tokens"}},
			{"finish", "formal", reqID, end - 150_000, map[string]any{"raw_finish_reason": "stop"}},
			{"engine_timings", "formal", reqID, end - 100_000, timing.CaptureTimings(map[string]any{"cache_n": int64(0), "prompt_n": int64(20), "predicted_n": int64(20), "prompt_ms": 10.0, "predicted_ms": 19.0 * 1000.0 / spec.decodeTPS}, true, timing.ServerDefinition)},
			{"protocol_end", "formal", reqID, end, map[string]any{}},
			{"request_finished", "formal", reqID, end, map[string]any{"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false, "error_category": nil, "protocol_complete": true, "t_send_ns": start, "t_first_content_ns": start + 1_000_000, "t_first_answer_ns": start + 1_000_000, "t_terminal_ns": end, "content": ans, "reasoning": "", "completion_tokens": int64(20), "token_source": "endpoint.usage", "token_scope": "completion_tokens"}},
			{"native_observed", "formal", reqID, end + 50_000, nativeObs},
			{"score", "scoring", reqID, end + 100_000, scRes},
		} {
			_ = j.AppendEvent(map[string]any{"event_type": e.et, "phase": e.ph, "request_id": e.rid, "monotonic_ns": e.ns, "data": e.d})
		}
		_ = j.Observe("native_clean_receipt", "client_complete", reqID, map[string]any{"run_id": runID, "request_id": reqID, "client_request_id": clientID, "dirty_token": strings.Repeat("1", 32), "completion_scope": "client_http", "basis": "validated_http_response_and_closed_context", "finish_reason": "stop", "missing_reason": "native_lifecycle_unavailable"})
		cur = end + 10_000_000
	}
	if spec.duration > 0 {
		clockNow = clockNow.Add(spec.duration)
	}
	_ = j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": cur, "data": map[string]any{"reason": "plan_finished"}})
	if _, err := j.Seal(evidence.TrialSealOptions{EngineObservation: capObs}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	return j.Dir()
}

func TestAnalyzeTuningComparisonThermalWashoutScenarios(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	runBatch := func(t *testing.T, washMin *float64, specs [4]thermalBlockSpec) *TuningComparisonResult {
		t.Helper()
		frozen, rtDoc, bindA, bindB, bundleDoc := buildFrozenTuningThermalPlan(t, washMin, nil, nil)
		runsDir := filepath.Join(t.TempDir(), "runs")
		dirs := make([]string, 4)
		for i, slot := range frozen.Slots {
			isB := slot.Side == "b"
			dirs[i] = sealThermalBlock(t, runsDir, slot.WorkloadID, pick(isB, frozen.ConfigB, frozen.ConfigA), rtDoc, pick(isB, bindB, bindA), bundleDoc, specs[i])
		}
		res, err := AnalyzeTuningComparison(frozen, dirs, TuningCompareOptions{})
		if err != nil {
			t.Fatalf("AnalyzeTuningComparison: %v", err)
		}
		return res
	}

	sensorRow := func(collector, phase, metric, source, unit, semantics string, raw, val any, startNS, endNS int64) map[string]any {
		return map[string]any{
			"collector": collector, "server_pid": nil, "process_start_ticks": nil, "phase": phase, "request_id": nil,
			"metric_name": metric, "source": source, "unit": unit, "semantics": semantics,
			"raw_value": raw, "value": val, "missing_reason": nil,
			"read_started_ns": startNS, "read_finished_ns": endNS,
		}
	}
	macTempSample := func(phase string, val float64, ns int64) map[string]any {
		return sensorRow("macos-smc.v1", phase, "temperature", "AppleSMC:Tp01", "celsius", "smc_key_reported", val, val, ns, ns+100)
	}
	linuxFreqSample := func(phase, src string, hz float64, ns int64) map[string]any {
		return sensorRow("linux-sensors.v2", phase, "frequency", src, "Hz", "hardware_reported", int64(hz/1000), hz, ns, ns+100)
	}

	t.Run("macos_smc_settled_passes", func(t *testing.T) {
		res := runBatch(t, nil, [4]thermalBlockSpec{
			{startUTC: t0, duration: 10 * time.Second, decodeTPS: 50, samples: []map[string]any{macTempSample("probe", 48.0, 1_000_000), macTempSample("formal", 55.0, 2_000_000)}},
			{startUTC: t0.Add(30 * time.Second), duration: 10 * time.Second, decodeTPS: 62, samples: []map[string]any{macTempSample("probe", 49.0, 1_000_000), macTempSample("formal", 56.0, 2_000_000)}},
			{startUTC: t0.Add(60 * time.Second), duration: 10 * time.Second, decodeTPS: 63, samples: []map[string]any{macTempSample("probe", 49.5, 1_000_000), macTempSample("formal", 56.5, 2_000_000)}},
			{startUTC: t0.Add(90 * time.Second), duration: 10 * time.Second, decodeTPS: 50.2, samples: []map[string]any{macTempSample("probe", 48.5, 1_000_000), macTempSample("formal", 55.2, 2_000_000)}},
		})
		if res.Verdict != tuning.VerdictPassed || res.ABBA.Washout == nil || res.ABBA.Washout.Status != tuning.WashoutStatusSettled || !res.ABBA.Washout.SensorsAvailable {
			t.Fatalf("expected settled pass, got verdict=%s washout=%+v", res.Verdict, res.ABBA.Washout)
		}
		if res.Blocks[1].Thermal == nil || res.Blocks[1].Thermal.ObservedGapSeconds == nil || *res.Blocks[1].Thermal.ObservedGapSeconds != 20.0 {
			t.Fatalf("expected 20s observed gap on block 2, got %+v", res.Blocks[1].Thermal)
		}
	})

	t.Run("macos_smc_carryover_downgrades", func(t *testing.T) {
		res := runBatch(t, nil, [4]thermalBlockSpec{
			{startUTC: t0, duration: 10 * time.Second, decodeTPS: 50, samples: []map[string]any{macTempSample("probe", 48.0, 1_000_000)}},
			{startUTC: t0.Add(20 * time.Second), duration: 10 * time.Second, decodeTPS: 62, samples: []map[string]any{macTempSample("probe", 56.0, 1_000_000)}},
			{startUTC: t0.Add(40 * time.Second), duration: 10 * time.Second, decodeTPS: 63, samples: []map[string]any{macTempSample("probe", 57.0, 1_000_000)}},
			{startUTC: t0.Add(60 * time.Second), duration: 10 * time.Second, decodeTPS: 50.1, samples: []map[string]any{macTempSample("probe", 48.5, 1_000_000)}},
		})
		if res.Verdict != tuning.VerdictLeaning || !slices.Contains(res.Reasons, "thermal_carryover") || !slices.Contains(res.Limitations, "thermal_carryover") || !res.ABBA.Washout.CarryoverDetected {
			t.Fatalf("expected carryover downgrade: verdict=%s reasons=%v lim=%v washout=%+v", res.Verdict, res.Reasons, res.Limitations, res.ABBA.Washout)
		}
	})

	t.Run("linux_cpufreq_throttling_and_dedup", func(t *testing.T) {
		hwSrc := "devices/system/cpu/cpufreq/policy0/cpuinfo_cur_freq"
		scSrc := "devices/system/cpu/cpufreq/policy0/scaling_cur_freq"
		normalBlock := []map[string]any{
			linuxFreqSample("formal", scSrc, 2.0e9, 1_900_000),
			linuxFreqSample("formal", hwSrc, 3.95e9, 2_000_000),
		}
		throttledBlock := []map[string]any{
			linuxFreqSample("formal", hwSrc, 3.0e9, 2_000_000),
		}
		res := runBatch(t, nil, [4]thermalBlockSpec{
			{startUTC: t0, duration: 10 * time.Second, decodeTPS: 50, samples: normalBlock},
			{startUTC: t0.Add(30 * time.Second), duration: 10 * time.Second, decodeTPS: 62, samples: throttledBlock},
			{startUTC: t0.Add(60 * time.Second), duration: 10 * time.Second, decodeTPS: 63, samples: normalBlock},
			{startUTC: t0.Add(90 * time.Second), duration: 10 * time.Second, decodeTPS: 50.1, samples: normalBlock},
		})
		if res.Verdict != tuning.VerdictLeaning || res.Noise.Status != tuning.NoiseNoisy || !slices.Contains(res.Noise.Reasons, "thermal_throttled") {
			t.Fatalf("expected throttling wired into NoiseNoisy + leaning: verdict=%s noise=%+v reasons=%v", res.Verdict, res.Noise, res.Reasons)
		}
		if res.Blocks[0].Thermal.Start.FreqSensorCount != 1 || res.Blocks[0].Thermal.Start.MedianFreqHz == nil || *res.Blocks[0].Thermal.Start.MedianFreqHz != 3.95e9 {
			t.Fatalf("expected cpuinfo_cur_freq deduplicated over scaling_cur_freq, got %+v", res.Blocks[0].Thermal.Start)
		}
		if !res.Blocks[1].Thermal.ThermalThrottled || !res.ABBA.Washout.ThermalThrottled {
			t.Fatalf("expected block 2 and summary marked ThermalThrottled: blk=%+v sum=%+v", res.Blocks[1].Thermal, res.ABBA.Washout)
		}

		idleProbeA := []map[string]any{linuxFreqSample("probe", hwSrc, 4.0e9, 1_000_000), linuxFreqSample("formal", hwSrc, 4.0e9, 2_000_000), linuxFreqSample("finalizing", hwSrc, 1.2e9, 3_000_000)}
		idleProbeB := []map[string]any{linuxFreqSample("probe", hwSrc, 2.0e9, 1_000_000), linuxFreqSample("formal", hwSrc, 4.0e9, 2_000_000), linuxFreqSample("finalizing", hwSrc, 1.2e9, 3_000_000)}
		idleRes := runBatch(t, nil, [4]thermalBlockSpec{
			{startUTC: t0, duration: 10 * time.Second, decodeTPS: 50, samples: idleProbeA},
			{startUTC: t0.Add(30 * time.Second), duration: 10 * time.Second, decodeTPS: 62, samples: idleProbeB},
			{startUTC: t0.Add(60 * time.Second), duration: 10 * time.Second, decodeTPS: 63, samples: idleProbeB},
			{startUTC: t0.Add(90 * time.Second), duration: 10 * time.Second, decodeTPS: 50.1, samples: idleProbeA},
		})
		if idleRes.Verdict != tuning.VerdictPassed || idleRes.ABBA.Washout.ThermalThrottled || idleRes.ABBA.Washout.Status != tuning.WashoutStatusSettled {
			t.Fatalf("idle probe/finalizing freq must not trigger false throttling: verdict=%s washout=%+v", idleRes.Verdict, idleRes.ABBA.Washout)
		}

		limitBase := []map[string]any{linuxFreqSample("formal", hwSrc, 4.0e9, 2_000_000)}
		limitCand := []map[string]any{linuxFreqSample("formal", hwSrc, 3.68e9, 2_000_000)}
		limitRes := runBatch(t, nil, [4]thermalBlockSpec{
			{startUTC: t0, duration: 10 * time.Second, decodeTPS: 50, samples: limitBase},
			{startUTC: t0.Add(30 * time.Second), duration: 10 * time.Second, decodeTPS: 62, samples: limitCand},
			{startUTC: t0.Add(60 * time.Second), duration: 10 * time.Second, decodeTPS: 63, samples: limitCand},
			{startUTC: t0.Add(90 * time.Second), duration: 10 * time.Second, decodeTPS: 50.1, samples: limitBase},
		})
		if limitRes.Verdict != tuning.VerdictLeaning || limitRes.ABBA.Washout.ThermalThrottled || !limitRes.ABBA.Washout.FreqDropExceeded || limitRes.ABBA.Washout.Status != tuning.WashoutStatusUnsettled || !slices.Contains(limitRes.Reasons, "freq_below_baseline") || limitRes.Noise.Status != tuning.NoiseClean {
			t.Fatalf("8%% drop vs 5%% limit must downgrade without marking severe throttle: verdict=%s noise=%+v reasons=%v washout=%+v", limitRes.Verdict, limitRes.Noise, limitRes.Reasons, limitRes.ABBA.Washout)
		}

		singleRes := runBatch(t, nil, [4]thermalBlockSpec{
			{startUTC: t0, duration: 10 * time.Second, decodeTPS: 50, samples: limitBase},
			{startUTC: t0.Add(30 * time.Second), duration: 10 * time.Second, decodeTPS: 62},
			{startUTC: t0.Add(60 * time.Second), duration: 10 * time.Second, decodeTPS: 63},
			{startUTC: t0.Add(90 * time.Second), duration: 10 * time.Second, decodeTPS: 50.1},
		})
		if singleRes.Verdict != tuning.VerdictLeaning || singleRes.ABBA.Washout.MaxFreqDropPct != nil || singleRes.ABBA.Washout.AllSettled || singleRes.ABBA.Washout.Status != tuning.WashoutStatusUnsettled || !singleRes.ABBA.Washout.IncompleteEvidence || !slices.Contains(singleRes.Reasons, "incomplete_thermal_evidence") {
			t.Fatalf("single-block sensor must keep nil drop and unsettled/leaning: verdict=%s reasons=%v washout=%+v", singleRes.Verdict, singleRes.Reasons, singleRes.ABBA.Washout)
		}
	})

	t.Run("preregistered_min_gap_enforcement", func(t *testing.T) {
		minGap := 30.0
		shortRes := runBatch(t, &minGap, [4]thermalBlockSpec{
			{startUTC: t0, duration: 10 * time.Second, decodeTPS: 50},
			{startUTC: t0.Add(15 * time.Second), duration: 10 * time.Second, decodeTPS: 62},
			{startUTC: t0.Add(30 * time.Second), duration: 10 * time.Second, decodeTPS: 63},
			{startUTC: t0.Add(45 * time.Second), duration: 10 * time.Second, decodeTPS: 50.1},
		})
		if shortRes.Verdict != tuning.VerdictLeaning || !shortRes.ABBA.Washout.ShortGapDetected || !slices.Contains(shortRes.Reasons, "washout_gap_short") || !slices.Contains(shortRes.Limitations, "washout_gap_short") {
			t.Fatalf("expected short gap downgrade: verdict=%s reasons=%v washout=%+v", shortRes.Verdict, shortRes.Reasons, shortRes.ABBA.Washout)
		}

		okRes := runBatch(t, &minGap, [4]thermalBlockSpec{
			{startUTC: t0, duration: 10 * time.Second, decodeTPS: 50},
			{startUTC: t0.Add(45 * time.Second), duration: 10 * time.Second, decodeTPS: 62},
			{startUTC: t0.Add(90 * time.Second), duration: 10 * time.Second, decodeTPS: 63},
			{startUTC: t0.Add(135 * time.Second), duration: 10 * time.Second, decodeTPS: 50.1},
		})
		if okRes.Verdict != tuning.VerdictPassed || okRes.ABBA.Washout.ShortGapDetected {
			t.Fatalf("expected 35s gap to satisfy 30s policy: verdict=%s washout=%+v", okRes.Verdict, okRes.ABBA.Washout)
		}
	})

	t.Run("safety_checks_fallback_and_sensorless_honesty", func(t *testing.T) {
		safetyRes := runBatch(t, nil, [4]thermalBlockSpec{
			{startUTC: t0, duration: 10 * time.Second, decodeTPS: 50, safetyTempC: []float64{47.0}},
			{startUTC: t0.Add(30 * time.Second), duration: 10 * time.Second, decodeTPS: 62, safetyTempC: []float64{55.0}},
			{startUTC: t0.Add(60 * time.Second), duration: 10 * time.Second, decodeTPS: 63, safetyTempC: []float64{56.0}},
			{startUTC: t0.Add(90 * time.Second), duration: 10 * time.Second, decodeTPS: 50.1, safetyTempC: []float64{47.5}},
		})
		if !safetyRes.ABBA.Washout.SensorsAvailable || !safetyRes.ABBA.Washout.CarryoverDetected || safetyRes.Verdict != tuning.VerdictLeaning {
			t.Fatalf("expected safety-checks.jsonl fallback to detect carryover: verdict=%s washout=%+v", safetyRes.Verdict, safetyRes.ABBA.Washout)
		}

		noSensorRes := runBatch(t, nil, [4]thermalBlockSpec{
			{startUTC: t0, duration: 10 * time.Second, decodeTPS: 50},
			{startUTC: t0.Add(30 * time.Second), duration: 10 * time.Second, decodeTPS: 62},
			{startUTC: t0.Add(60 * time.Second), duration: 10 * time.Second, decodeTPS: 63},
			{startUTC: t0.Add(90 * time.Second), duration: 10 * time.Second, decodeTPS: 50.1},
		})
		if noSensorRes.Verdict != tuning.VerdictPassed || noSensorRes.ABBA.Washout.SensorsAvailable || noSensorRes.ABBA.Washout.MaxTempDeltaC != nil || noSensorRes.ABBA.Washout.CandVsBaseTempDeltaC != nil || noSensorRes.ABBA.Washout.MaxFreqDropPct != nil {
			t.Fatalf("expected honest nil metrics when sensorless: verdict=%s washout=%+v", noSensorRes.Verdict, noSensorRes.ABBA.Washout)
		}
	})
}
