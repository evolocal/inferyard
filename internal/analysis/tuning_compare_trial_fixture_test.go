package analysis

import (
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

func sealTuningTrialFixture(t *testing.T, root string, bundle map[string]any, spec tuningTrialFixtureSpec) string {
	t.Helper()
	const bootID = "boot-tuning-unit"
	const clockID = bootID + ":CLOCK_MONOTONIC"
	toolSHA := strings.Repeat("d", 64)

	cfgBytes, _ := canonicaljson.MarshalCompact(spec.cfg)
	bndBytes, _ := canonicaljson.MarshalCompact(bundle)
	allCases := asMapSlice(bundle["cases"])
	cases := allCases
	if len(spec.caseIDs) > 0 {
		byID := make(map[string]map[string]any, len(allCases))
		for _, cm := range allCases {
			byID[asString(cm["case_id"])] = cm
		}
		cases = make([]map[string]any, 0, len(spec.caseIDs))
		for _, cid := range spec.caseIDs {
			cm, ok := byID[cid]
			if !ok {
				t.Fatalf("unknown case_id %q in tuning fixture", cid)
			}
			cases = append(cases, cm)
		}
	}
	caseIDs := make([]any, len(cases))
	for i, cm := range cases {
		caseIDs[i] = cm["case_id"]
	}
	exp := map[string]any{
		"schema_version":      int64(evidence.SchemaVersion),
		"experiment_id":       "exp-" + spec.runID,
		"name":                "Tuning block " + spec.runID,
		"definition_versions": config.DefaultDefinitionVersions(),
		"execution":           config.FixedSerialExecution(),
		"comparison":          map[string]any{"mode": "config", "factor": "tuning"},
		"budget": map[string]any{
			"max_requests": int64(100), "max_wall_seconds": int64(3600),
			"min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024),
		},
		"workloads": []any{map[string]any{
			"workload_id": "w1", "purpose": "quality",
			"config":                  map[string]any{"path": "config.frozen.json", "sha256": evidence.SHA256Bytes(cfgBytes)},
			"bundle":                  map[string]any{"path": "bundle.json", "sha256": evidence.SHA256Bytes(bndBytes)},
			"protocol":                map[string]any{"kind": "fixed", "case_ids": caseIDs},
			"repeats":                 int64(1),
			"input_target_tokens":     nil,
			"output_budget_tokens":    asMap(spec.cfg["generation"])["max_tokens"],
			"timeout_seconds":         asMap(spec.cfg["execution"])["timeout_seconds"],
			"overhead_budget_seconds": 10.0,
		}},
	}
	planObj, err := config.CompilePlan(exp)
	if err != nil {
		t.Fatalf("CompilePlan(%s): %v", spec.runID, err)
	}
	tid := asString(asMapSlice(planObj["trials"])[0]["trial_id"])
	runMeta := map[string]any{
		"kind": "run", "execution_mode": "single", "origin": "measured",
		"schema_version": int64(evidence.SchemaVersion), "run_id": spec.runID,
		"experiment_id": exp["experiment_id"], "trial_id": tid, "plan_sha256": planObj["plan_sha256"],
		"parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0-unit",
		"tool_source_sha256": toolSHA, "definition_versions": exp["definition_versions"],
		"resumed_case_ids": []any{}, "diagnostic": false,
	}
	selection := map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "run_id": spec.runID, "trial_id": tid,
		"case_ids": caseIDs, "scorer_sha256": scoring.ScorerHash(scoring.ScorerVersion),
		"config_sha256": evidence.SHA256Bytes(cfgBytes), "bundle_sha256": evidence.SHA256Bytes(bndBytes),
		"parent_events_sha256": nil,
	}
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: root, RunID: spec.runID, ClockID: clockID,
		RunMeta: runMeta, Plan: planObj, Selection: selection, Config: spec.cfg, Bundle: bundle,
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal(%s): %v", spec.runID, err)
	}
	defer func() { _ = j.Close() }()

	rawMetrics := "llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"
	propsBody := `{"build_info":"b11200-deadbeef"}`
	modelsBody := `{"data":[{"id":"qwen4-unit"}]}`
	capObs := map[string]any{
		"definition":       evidence.LocalObservationDefinition,
		"family":           "llama-cpp",
		"mode":             "native",
		"engine":           config.LocalAdapter,
		"generation":       "/v1/chat/completions",
		"request_id_scope": "client_only",
		"native_cancel":    map[string]any{"value": nil, "missing_reason": "request_cancel_endpoint_not_discovered"},
		"process_evidence": "bound_local_process_and_assets_not_engine_drain",
		"endpoints": map[string]any{
			"/v1/models": map[string]any{"available": true, "missing_reason": nil, "status_code": int64(200), "body": modelsBody},
			"/props":     map[string]any{"available": true, "missing_reason": nil, "status_code": int64(200), "body": propsBody},
			"/metrics":   map[string]any{"available": true, "missing_reason": nil, "status_code": int64(200), "body": rawMetrics},
		},
	}
	parsedProps, err := evidence.ParseLocalService("llama-cpp", map[string]any{"build_info": "b11200-deadbeef"}, spec.cfg, nil, nil)
	if err != nil {
		t.Fatalf("ParseLocalService: %v", err)
	}
	rtBytes, _ := canonicaljson.MarshalCompact(spec.runtimeDoc)
	bindBytes, _ := canonicaljson.MarshalCompact(spec.bindingDoc)
	engCfg := asMap(spec.cfg["engine"])
	epCfg := asMap(spec.cfg["endpoint"])
	mdlCfg := asMap(spec.cfg["model"])
	identityObs := map[string]any{
		"local_engine": map[string]any{"runtime": spec.runtimeDoc, "binding": spec.bindingDoc},
		"files": []any{
			map[string]any{"path": engCfg["installation_path"], "sha256": engCfg["installation_sha256"], "size": int64(len(rtBytes))},
			map[string]any{"path": epCfg["binding_path"], "sha256": epCfg["binding_sha256"], "size": int64(len(bindBytes))},
			map[string]any{"path": mdlCfg["template_path"], "sha256": mdlCfg["template_sha256"], "size": int64(16)},
		},
	}
	_ = j.Observe("engine_capabilities", "pre_idle", "", capObs)
	_ = j.Observe("service_properties", "pre_idle", "", map[string]any{"service": parsedProps, "observation": capObs})
	_ = j.Observe("identity", "post_probe", "", identityObs)
	if spec.startupObs != nil {
		_ = j.Observe("startup_parameters", "pre_idle", "", spec.startupObs)
	}

	startEnv := tuningEnvSnapshot(0, "powersave")
	endGov := "powersave"
	if spec.unstableEnv {
		endGov = "performance"
	}
	endEnv := tuningEnvSnapshot(spec.swapEnd, endGov)
	_ = j.Observe("environment", "start", "", startEnv)
	_ = j.Observe("environment", "end", "", endEnv)

	queueObs, err := evidence.VerifyLocalQueue("llama-cpp", "qwen4-unit", &rawMetrics, nil)
	if err != nil {
		t.Fatalf("VerifyLocalQueue: %v", err)
	}
	nativeObsPayload := map[string]any{
		"scope":          "native_endpoints",
		"missing_reason": "native_lifecycle_unavailable",
		"cancellation":   nil,
		"signals": map[string]any{
			"/metrics": map[string]any{"available": true, "missing_reason": nil, "status_code": int64(200), "body": rawMetrics},
			"queue_snapshot": map[string]any{
				"definition":       "local-engine-queue.v1",
				"family":           "llama-cpp",
				"served_model":     "qwen4-unit",
				"binding":          asMap(spec.bindingDoc["service"]),
				"source":           "/metrics",
				"raw_metrics":      rawMetrics,
				"observation":      queueObs,
				"client_uncertain": false,
				"missing_reason":   nil,
			},
		},
	}

	cur := int64(1_000_000_000)
	_ = j.AppendEnvironment(map[string]any{"monotonic_ns": cur - 5_000_000, "phase": "formal", "snapshot": startEnv})
	_ = j.AppendSchedule(map[string]any{"scheduled_ns": cur - 5_000_000, "actual_ns": cur - 4_900_000, "late_ns": int64(100_000), "collector_work_ns": int64(50_000)})

	var hostBusy, hostIdle, svcTicks int64 = 100, 10000, 10
	cpuRow := func(rs, rf int64, reqID any) map[string]any {
		return map[string]any{
			"source": ExternalCPULinuxSource, "phase": "formal", "request_id": reqID,
			"read_started_ns": rs, "read_finished_ns": rf,
			"server_pid": epCfg["server_pid"], "process_start_ticks": epCfg["process_start_ticks"],
			"boot_id": bootID, "clock_ticks_per_second": int64(100),
			"host_ticks":    []any{hostBusy, int64(0), int64(0), hostIdle, int64(0), int64(0), int64(0), int64(0)},
			"service_ticks": svcTicks, "missing_reason": nil,
		}
	}
	_ = j.AppendExternalCPU(cpuRow(cur-8_000_000, cur-7_000_000, nil))

	outTPS := spec.outputTPS
	if outTPS <= 0 {
		outTPS = 40.0
	}
	compToks := int64(20)
	durNS := max(int64(float64(compToks)*1e9/outTPS), int64(50_000_000))
	policy := asMap(bundle["answer_policy"])
	rssVal := spec.rssBytes
	if rssVal <= 0 {
		rssVal = int64(4) << 30
	}

	for idx, cm := range cases {
		start, end := cur, cur+durNS
		reqID := appendTuningTrialCaseRecord(t, j, spec, cm, policy, startEnv, nativeObsPayload, epCfg, idx, start, end, durNS, compToks, rssVal)
		if spec.highExtCPU {
			hostBusy += 700
			hostIdle += 300
			svcTicks += 5
		} else {
			hostBusy += 10
			hostIdle += 990
			svcTicks += 5
		}
		_ = j.AppendExternalCPU(cpuRow(end+10_000, end+50_000, reqID))
		cur = end + 10_000_000
	}

	_ = j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": cur, "data": map[string]any{"reason": "plan_finished"}})
	if _, err := j.Seal(evidence.TrialSealOptions{EngineObservation: capObs}); err != nil {
		t.Fatalf("Seal(%s): %v", spec.runID, err)
	}
	return j.Dir()
}
