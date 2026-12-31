package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
	"inferyard/internal/tuning"
)

func buildCLITuningFixtures(t *testing.T) (leftCfgPath, rightCfgPath string, runtimeDoc, bindA, bindB, bundleDoc M) {
	t.Helper()
	root := must(evidence.ResolvePath(t.TempDir()))(t)
	writeCanon := func(path string, v any) string {
		b := must(canonicaljson.MarshalCompact(v))(t)
		writeTestFile(t, path, b, 0o644)
		return evidence.SHA256Bytes(b)
	}
	sv := int64(evidence.SchemaVersion)
	workDir, exePath, exeBytes := filepath.Join(root, "engine"), filepath.Join(root, "engine", "llama-server"), []byte("#!/bin/sh\nexit 0\n")
	modelPath, tmplPath, tmplBytes := filepath.Join(root, "model.gguf"), filepath.Join(root, "chat.jinja"), []byte("{{ messages }}")
	writeTestFile(t, exePath, exeBytes, 0o755)
	writeTestFile(t, modelPath, []byte("gguf"), 0o644)
	writeTestFile(t, tmplPath, tmplBytes, 0o644)
	exeSHA, tmplSHA := evidence.SHA256Bytes(exeBytes), evidence.SHA256Bytes(tmplBytes)
	runtimeDoc = M{"schema_version": sv, "definition": "local-engine-runtime.v1", "python": nil, "unresolved_libraries": S{}, "installation": M{"schema_version": sv, "definition": "local-engine-installation.v1", "family": "llama-cpp", "executable": exePath, "working_directory": workDir, "environment": M{}}, "roots": S{M{"path": workDir, "entries": S{M{"path": "llama-server", "sha256": exeSHA, "size": int64(len(exeBytes)), "symlink": nil}}}}}
	instPath := filepath.Join(root, "installation.json")
	instSHA := writeCanon(instPath, runtimeDoc)
	bundleDoc = mustParseCanon(t, fmt.Sprintf(`{"schema_version":%d,"bundle_id":"cli-tuning-qa","version":"cli-v1","language":"zh-CN","task_protocol":"quality","license_note":"synthetic","answer_policy":{"ignore_empty_lines":true,"instruction_newlines":"crlf_to_lf","reasoning":"separate_channel_excluded_content_unchanged","strip_line_edges":true,"unicode_normalization":"none"},"cases":[{"case_id":"qa-01","category":"qa","prompt":"Q1?","reference_answer":"A1","rules":{"answers":["A1"],"normalization":"nfkc_strip"}},{"case_id":"qa-02","category":"qa","prompt":"Q2?","reference_answer":"A2","rules":{"answers":["A2"],"normalization":"nfkc_strip"}},{"case_id":"qa-03","category":"qa","prompt":"Q3?","reference_answer":"A3","rules":{"answers":["A3"],"normalization":"nfkc_strip"}}]}`, sv))
	bundlePath := filepath.Join(root, "bundle.json")
	writeCanon(bundlePath, bundleDoc)

	writeSide := func(name string, extra []string) (string, M) {
		args := append([]string{"-m", modelPath, "-c", "16384", "--host", "127.0.0.1", "--port", "18080"}, extra...)
		var buf bytes.Buffer
		buf.WriteString(exePath + "\x00")
		argsAny := make(S, len(args))
		for i, a := range args {
			buf.WriteString(a + "\x00")
			argsAny[i] = a
		}
		bind := M{"schema_version": sv, "definition": "local-engine-binding.v1", "installation_sha256": instSHA, "service": M{"pid": int64(5151), "start_ticks": int64(6161), "origin": "http://127.0.0.1:18080", "address": "127.0.0.1", "port": int64(18080), "executable_sha256": exeSHA, "argv_sha256": evidence.SHA256Bytes(buf.Bytes()), "cwd_sha256": evidence.SHA256Bytes([]byte(workDir)), "listener_inode": nil, "listener_identity": "tcp://127.0.0.1:18080/pid:5151", "listener_source": "lsof:TCP:LISTEN:pid", "model_binding": M{"engine": "llama-cpp", "path": modelPath, "device": int64(1), "inode": int64(2), "source": "verified_startup_file_identity"}, "workers": S{}}}
		bindPath := filepath.Join(root, name+"-binding.json")
		bindSHA := writeCanon(bindPath, bind)
		cfg := M{"schema_version": sv, "definition": config.LocalConfigDefinition, "device": M{"id": "dev-cli", "client_position": "same_host_native"}, "model": M{"display_name": "CLITuningModel", "repo": "org/cli-model", "revision": "v1", "kind": "gguf", "local_path": modelPath, "packing": "Q4_K_M", "template_path": tmplPath, "template_sha256": tmplSHA}, "engine": M{"adapter": config.LocalAdapter, "family": "llama-cpp", "backend": "metal", "installation_path": instPath, "installation_sha256": instSHA, "startup_args": argsAny, "working_directory": workDir, "environment": M{}, "served_model": "cli-model"}, "endpoint": M{"url": "http://127.0.0.1:18080", "server_pid": int64(5151), "process_start_ticks": int64(6161), "binding_path": bindPath, "binding_sha256": bindSHA}, "bundle": M{"path": bundlePath, "version": "cli-v1"}, "generation": M{"temperature": int64(0), "max_tokens": int64(128), "reasoning_mode": "off"}, "conditions": M{"context_size": int64(16384), "cache_policy": "unknown", "ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance", "model_loaded": true, "background_load": "idle"}, "safety": M{"interval_seconds": 1.0, "check_environment": true}, "output": M{"root": filepath.Join(root, "out")}}
		cfgPath := filepath.Join(root, name+"-config.json")
		writeCanon(cfgPath, cfg)
		return cfgPath, bind
	}
	leftCfgPath, bindA = writeSide("left", nil)
	rightCfgPath, bindB = writeSide("right", []string{"-fa", "on"})
	return
}

func sealCLITuningBlock(t *testing.T, runsDir, runID string, cfg, runtimeDoc, bindDoc, bundle M, selected []string, perCase map[string]float64, decodeTPS float64, cancel bool) string {
	t.Helper()
	sv := int64(evidence.SchemaVersion)
	cfgBytes, _ := canonicaljson.MarshalCompact(cfg)
	bndBytes, _ := canonicaljson.MarshalCompact(bundle)
	rawCases := bundle["cases"].(S)
	if len(selected) > 0 {
		byID := M{}
		for _, rc := range rawCases {
			byID[rc.(M)["case_id"].(string)] = rc
		}
		rawCases = make(S, len(selected))
		for i, cid := range selected {
			rawCases[i] = byID[cid]
		}
	}
	caseIDs := make(S, len(rawCases))
	for i, rc := range rawCases {
		caseIDs[i] = rc.(M)["case_id"]
	}
	exp := M{"schema_version": sv, "experiment_id": "exp-" + runID, "name": runID, "definition_versions": config.DefaultDefinitionVersions(), "execution": config.FixedSerialExecution(), "comparison": M{"mode": "config", "factor": "tuning"}, "budget": M{"max_requests": int64(50), "max_wall_seconds": int64(3600), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)}, "workloads": S{M{"workload_id": "w1", "purpose": "quality", "repeats": int64(1), "input_target_tokens": nil, "output_budget_tokens": int64(128), "timeout_seconds": int64(180), "overhead_budget_seconds": 10.0, "config": M{"path": "config.frozen.json", "sha256": evidence.SHA256Bytes(cfgBytes)}, "bundle": M{"path": "bundle.json", "sha256": evidence.SHA256Bytes(bndBytes)}, "protocol": M{"kind": "fixed", "case_ids": caseIDs}}}}
	planObj := must(config.CompilePlan(exp))(t)
	tid := planObj["trials"].(S)[0].(M)["trial_id"].(string)
	j := must(evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true, OutputRoot: runsDir, RunID: runID, ClockID: "boot-cli:CLOCK_MONOTONIC", Plan: planObj, Config: cfg, Bundle: bundle,
		RunMeta:   M{"kind": "run", "execution_mode": "single", "origin": "measured", "schema_version": sv, "run_id": runID, "experiment_id": exp["experiment_id"], "trial_id": tid, "plan_sha256": planObj["plan_sha256"], "parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0-cli", "tool_source_sha256": strings.Repeat("d", 64), "definition_versions": exp["definition_versions"], "resumed_case_ids": S{}, "diagnostic": false},
		Selection: M{"schema_version": sv, "run_id": runID, "trial_id": tid, "case_ids": caseIDs, "scorer_sha256": scoring.ScorerHash(scoring.ScorerVersion), "config_sha256": evidence.SHA256Bytes(cfgBytes), "bundle_sha256": evidence.SHA256Bytes(bndBytes), "parent_events_sha256": nil},
	}))(t)
	defer func() { _ = j.Close() }()

	rawMetrics := "llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"
	capObs := mustParseCanon(t, fmt.Sprintf(`{"definition":%q,"family":"llama-cpp","mode":"native","engine":%q,"generation":"/v1/chat/completions","request_id_scope":"client_only","native_cancel":{"value":null,"missing_reason":"request_cancel_endpoint_not_discovered"},"process_evidence":"bound_local_process_and_assets_not_engine_drain","endpoints":{"/v1/models":{"available":true,"missing_reason":null,"status_code":200,"body":"{\"data\":[{\"id\":\"cli-model\"}]}"},"/props":{"available":true,"missing_reason":null,"status_code":200,"body":"{\"build_info\":\"b11200-deadbeef\"}"},"/metrics":{"available":true,"missing_reason":null,"status_code":200,"body":%q}}}`, evidence.LocalObservationDefinition, config.LocalAdapter, rawMetrics))
	parsedProps, _ := evidence.ParseLocalService("llama-cpp", M{"build_info": "b11200-deadbeef"}, cfg, nil, nil)
	rtBytes, _ := canonicaljson.MarshalCompact(runtimeDoc)
	bindBytes, _ := canonicaljson.MarshalCompact(bindDoc)
	engCfg, epCfg, mdlCfg := cfg["engine"].(M), cfg["endpoint"].(M), cfg["model"].(M)
	_ = j.Observe("engine_capabilities", "pre_idle", "", capObs)
	_ = j.Observe("service_properties", "pre_idle", "", M{"service": parsedProps, "observation": capObs})
	_ = j.Observe("identity", "post_probe", "", M{"local_engine": M{"runtime": runtimeDoc, "binding": bindDoc}, "files": S{M{"path": engCfg["installation_path"], "sha256": engCfg["installation_sha256"], "size": int64(len(rtBytes))}, M{"path": epCfg["binding_path"], "sha256": epCfg["binding_sha256"], "size": int64(len(bindBytes))}, M{"path": mdlCfg["template_path"], "sha256": mdlCfg["template_sha256"], "size": int64(14)}}})
	envSnap := mustParseCanon(t, `{"platform":"Linux","architecture":"x86_64","kernel":"6.8.0-cli","os_release":{"ID":"cli","VERSION_ID":"1"},"cpu_flags":["avx2"],"scaling_driver":"acpi-cpufreq","cpu_model":"CLI CPU","logical_cpus":4,"memory_total_bytes":17179869184,"ac_online":true,"profile":"balanced","governor":"powersave","epp":"balance_performance","swap_pages":{"pswpin":0,"pswpout":0},"cpu_policies":{"source":"linux.sysfs.cpufreq.policy.v1","online_cpus":[0,1,2,3],"policies":[{"policy_id":"policy0","affected_cpus":[0,1,2,3],"related_cpus":[0,1,2,3],"scaling_driver":"acpi-cpufreq","scaling_governor":"powersave","energy_performance_preference":"balance_performance","scaling_min_freq":2000000,"scaling_max_freq":4000000}]}}`)
	_ = j.Observe("environment", "start", "", envSnap)
	_ = j.Observe("environment", "end", "", envSnap)
	queueObs, _ := evidence.VerifyLocalQueue("llama-cpp", "cli-model", &rawMetrics, nil)
	nativeObs := M{"scope": "native_endpoints", "missing_reason": "native_lifecycle_unavailable", "cancellation": nil, "signals": M{"/metrics": M{"available": true, "missing_reason": nil, "status_code": int64(200), "body": rawMetrics}, "queue_snapshot": M{"definition": "local-engine-queue.v1", "family": "llama-cpp", "served_model": "cli-model", "binding": bindDoc["service"], "source": "/metrics", "raw_metrics": rawMetrics, "observation": queueObs, "client_uncertain": false, "missing_reason": nil}}}
	cur := int64(1_000_000_000)
	_ = j.AppendEnvironment(M{"monotonic_ns": cur - 5_000_000, "phase": "formal", "snapshot": envSnap})
	_ = j.AppendSchedule(M{"scheduled_ns": cur - 5_000_000, "actual_ns": cur - 4_900_000, "late_ns": int64(100_000), "collector_work_ns": int64(50_000)})
	policy := bundle["answer_policy"].(M)
	type evRow struct {
		et, ph string
		rid    any
		ns     int64
		d      M
	}
	for idx, rc := range pick(cancel, S(nil), rawCases) {
		cm := rc.(M)
		cid, ans := cm["case_id"].(string), cm["reference_answer"].(string)
		reqID, clientID, start, end := fmt.Sprintf("%s:formal:%d", runID, idx+1), fmt.Sprintf("%032x", idx+1), cur, cur+200_000_000
		body, _ := evidence.RequestBodyForAdapter(cfg, cm["prompt"].(string), true)
		_ = j.PrepareRequest(M{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body})
		_ = j.AppendEnvironment(M{"monotonic_ns": start + 100_000_000, "phase": "formal", "snapshot": envSnap})
		c1, _ := json.Marshal(M{"choices": S{M{"index": 0, "delta": M{"content": ans}, "finish_reason": nil}}})
		c2, _ := json.Marshal(M{"choices": S{M{"index": 0, "delta": M{}, "finish_reason": "stop"}}, "usage": M{"prompt_tokens": 20, "completion_tokens": 20}})
		tps := pick(perCase[cid] > 0, perCase[cid], decodeTPS)
		caseRaw, _ := canonicaljson.MarshalCompact(cm)
		scRes, _ := scoring.ScoreCaseBytes(caseRaw, ans, policy, scoring.ScorerVersion, "stop")
		for _, e := range []evRow{
			{"native_observed", "formal", nil, start - 10, nativeObs},
			{"request_started", "formal", reqID, start - 1, M{"case_id": cid, "plan_index": int64(idx), "attempt": int64(1), "body": M{"model": "cli-model", "messages": body["messages"], "stream": true, "generation": cfg["generation"]}}},
			{"arrival_capture", "formal", reqID, start, M{"streaming": true, "source": "decoded_delta"}},
			{"http_response", "formal", reqID, start + 100_000, M{"status_code": int64(200)}},
			{"block_arrived", "formal", reqID, start + 1_000_000, M{"index": int64(1), "channel": "content"}},
			{"content", "formal", reqID, start + 1_000_000, M{"text": ans}},
			{"native_wire", "formal", reqID, start + 1_000_000, M{"client_request_id": clientID, "text": fmt.Sprintf("data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", c1, c2)}},
			{"lab_usage", "formal", reqID, end - 250_000, M{"prompt_tokens": int64(20), "completion_tokens": int64(20), "cached_tokens": nil, "reasoning_tokens": nil, "usage_missing_reasons": M{"prompt_tokens": nil, "completion_tokens": nil, "cached_tokens": "not_reported", "reasoning_tokens": "not_reported"}}},
			{"usage", "formal", reqID, end - 200_000, M{"completion_tokens": int64(20), "prompt_tokens": int64(20), "source": "endpoint.usage", "scope": "completion_tokens"}},
			{"finish", "formal", reqID, end - 150_000, M{"raw_finish_reason": "stop"}},
			{"engine_timings", "formal", reqID, end - 100_000, timing.CaptureTimings(M{"cache_n": int64(0), "prompt_n": int64(20), "predicted_n": int64(20), "prompt_ms": 10.0, "predicted_ms": 19.0 * 1000.0 / tps}, true, timing.ServerDefinition)},
			{"protocol_end", "formal", reqID, end, M{}},
			{"request_finished", "formal", reqID, end, M{"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false, "error_category": nil, "protocol_complete": true, "t_send_ns": start, "t_first_content_ns": start + 1_000_000, "t_first_answer_ns": start + 1_000_000, "t_terminal_ns": end, "content": ans, "reasoning": "", "completion_tokens": int64(20), "token_source": "endpoint.usage", "token_scope": "completion_tokens"}},
			{"native_observed", "formal", reqID, end + 50_000, nativeObs},
			{"score", "scoring", reqID, end + 100_000, scRes},
		} {
			_ = j.AppendEvent(M{"event_type": e.et, "phase": e.ph, "request_id": e.rid, "monotonic_ns": e.ns, "data": e.d})
		}
		_ = j.Observe("native_clean_receipt", "client_complete", reqID, M{"run_id": runID, "request_id": reqID, "client_request_id": clientID, "dirty_token": strings.Repeat("1", 32), "completion_scope": "client_http", "basis": "validated_http_response_and_closed_context", "finish_reason": "stop", "missing_reason": "native_lifecycle_unavailable"})
		cur = end + 10_000_000
	}
	_ = j.AppendEvent(M{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": cur, "data": M{"reason": pick(cancel, "user_cancelled", "plan_finished")}})
	_ = must(j.Seal(evidence.TrialSealOptions{EngineObservation: capObs}))(t)
	return j.Dir()
}

func TestCLIComparePlanAndEnginesTuning(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin := sharedInferyardBin(t)
	leftCfg, rightCfg, runtimeDoc, bindA, bindB, bundleDoc := buildCLITuningFixtures(t)
	c, _, e := runCLICmd(t, bin, nil, "compare-plan", "--left-config", leftCfg, "--right-config", rightCfg, "--schedule", "abba", "--dry-run")
	want(t, c == exitBlocked && strings.Contains(e, "--schedule"), "blocked --schedule: %d %q", c, e)
	c, _, e = runCLICmd(t, bin, nil, "compare-plan", "--mode", "tuning", "--schedule", "abab", "--left-config", leftCfg, "--right-config", rightCfg, "--dry-run")
	want(t, c == exitBlocked && strings.Contains(e, "expected abba"), "rejected non-ABBA schedule: %d %q", c, e)
	planDir := filepath.Join(t.TempDir(), "frozen-tuning-plan")
	c, o, e := runCLICmd(t, bin, nil, "compare-plan", "--mode", "tuning", "--schedule", "abba", "--left-config", leftCfg, "--right-config", rightCfg, "--out", planDir)
	planEnv := decodeJSONEnv(t, o)
	want(t, c == exitOK && planEnv["status"] == "frozen" && planEnv["details"].(M)["definition"] == config.TuningComparisonPlanDefinition && planEnv["details"].(M)["schedule"] == "abba", "freeze plan: %d %q %+v", c, e, planEnv)
	frozen := must(config.ReadFrozenTuningPlan(planDir))(t)
	sealBatch := func(selB []string, perA, perB map[string]float64, speeds []float64, cancelIdx int) (string, []string) {
		batchDir := t.TempDir()
		runsDir := filepath.Join(batchDir, "runs")
		noErr(t, os.MkdirAll(runsDir, 0o755))
		dirs := make([]string, len(frozen.Slots))
		for i, slot := range frozen.Slots {
			isB := slot.Side == "b"
			sel := pick(isB, selB, pick(len(selB) > 0, []string{"qa-01", "qa-02", "qa-03"}, []string(nil)))
			dirs[i] = sealCLITuningBlock(t, runsDir, slot.WorkloadID, pick(isB, frozen.ConfigB, frozen.ConfigA), runtimeDoc, pick(isB, bindB, bindA), bundleDoc, sel, pick(isB, perB, perA), speeds[i], i == cancelIdx)
		}
		return batchDir, dirs
	}
	runCmp := func(args ...string) (int, string, string) {
		return runCLICmd(t, bin, nil, append([]string{"compare-engines"}, args...)...)
	}

	t.Run("e2e_batch_ledger_blocks_and_guard", func(t *testing.T) {
		batchDir, bDirs := sealBatch(nil, nil, nil, []float64{50, 62, 64, 50.2}, -1)
		outDir, ledgerPath := filepath.Join(t.TempDir(), "out"), filepath.Join(t.TempDir(), "ledger", "tuning-ledger.jsonl")
		c, o, e := runCmp("--plan", filepath.Join(planDir, "plan.json"), "--batch", batchDir, "--out", outDir, "--ledger", ledgerPath)
		cmpEnv := decodeJSONEnv(t, o)
		det := cmpEnv["details"].(M)
		want(t, c == exitOK && cmpEnv["status"] == "derived" && det["definition"] == analysis.TuningComparisonDefinition && det["verdict"] == tuning.VerdictPassed, "compare-engines: %d stderr=%q verdict=%v reasons=%v", c, e, det["verdict"], det["reasons"])
		for _, f := range []string{"tuning-comparison.json", "report.md"} {
			_ = must(os.Stat(filepath.Join(outDir, f)))(t)
		}
		entries := must(tuning.ReadLedger(ledgerPath))(t)
		want(t, len(entries) == 1 && entries[0].Source == "tuning-compare" && entries[0].Verdict == tuning.VerdictPassed, "ledger: %+v", entries)
		c, _, e = runCmp("--plan", planDir, "--block", bDirs[0], "--block", bDirs[1], "--block", bDirs[2], "--block", bDirs[3], "--out", filepath.Join(t.TempDir(), "ob"))
		want(t, c == exitOK, "--block mode: %d %q", c, e)
		nonTuning := filepath.Join(t.TempDir(), "engine-plan.json")
		writeTestFile(t, nonTuning, []byte(`{"schema_version":3}`), 0o644)
		c, _, e = runCmp("--plan", nonTuning, "--batch", batchDir, "--out", filepath.Join(t.TempDir(), "x"), "--ledger", ledgerPath)
		want(t, c == exitBlocked && strings.Contains(e, "--ledger"), "non-tuning --ledger guard: %d %q", c, e)
	})

	t.Run("case_set_mismatch_per_case_sign_and_cancelled", func(t *testing.T) {
		batchMis, _ := sealBatch([]string{"qa-01"}, nil, nil, []float64{60, 60, 60, 60}, -1)
		c, _, e := runCmp("--plan", planDir, "--batch", batchMis, "--out", filepath.Join(t.TempDir(), "om"))
		want(t, c != exitOK && strings.Contains(e, "tuning_compare_case_set_mismatch"), "mismatch: %d %q", c, e)
		batchSign, _ := sealBatch(nil, map[string]float64{"qa-01": 130, "qa-02": 150, "qa-03": 180}, map[string]float64{"qa-01": 129, "qa-02": 165, "qa-03": 179}, []float64{150, 150, 150, 150}, -1)
		outSign := filepath.Join(t.TempDir(), "os")
		c, _, e = runCmp("--plan", planDir, "--batch", batchSign, "--out", outSign)
		want(t, c == exitOK, "sign rate: %d %q", c, e)
		doc := decodeJSONEnv(t, string(must(os.ReadFile(filepath.Join(outSign, "tuning-comparison.json")))(t)))
		want(t, math.Abs(doc["abba"].(M)["paired_sign_rate"].(float64)-1.0/3.0) <= 1e-6 && doc["verdict"] == tuning.VerdictLeaning && slices.Contains(stringSliceFromAny(doc["reasons"]), "sign_near_half"), "sign rate doc: %+v", doc)
		batchCan, bDirs := sealBatch(nil, nil, nil, []float64{50, 62, 64, 50.2}, 1)
		ledgerPath := filepath.Join(t.TempDir(), "ledger", "l.jsonl")
		c, _, e = runCmp("--plan", planDir, "--batch", batchCan, "--out", filepath.Join(t.TempDir(), "oc"), "--ledger", ledgerPath)
		want(t, c != exitOK && strings.Contains(e, "tuning_compare_case_set_mismatch"), "cancelled --batch: %d %q", c, e)
		_, err := os.Stat(ledgerPath)
		want(t, os.IsNotExist(err), "ledger written on cancel: %v", err)
		c, _, e = runCmp("--plan", planDir, "--block", bDirs[0], "--block", bDirs[1], "--block", bDirs[2], "--block", bDirs[3], "--out", filepath.Join(t.TempDir(), "ob"))
		want(t, c != exitOK && strings.Contains(e, "tuning_compare_case_set_mismatch"), "cancelled --block: %d %q", c, e)
		batchDrift, _ := sealBatch(nil, nil, nil, []float64{50, 62, 64, 56}, -1)
		outDrift := filepath.Join(t.TempDir(), "od")
		c, _, e = runCmp("--plan", planDir, "--batch", batchDrift, "--out", outDrift)
		want(t, c == exitOK, "drift compare: %d %q", c, e)
		driftDoc := decodeJSONEnv(t, string(must(os.ReadFile(filepath.Join(outDrift, "tuning-comparison.json")))(t)))
		want(t, driftDoc["verdict"] == tuning.VerdictLeaning && driftDoc["abba"].(M)["stable"] == false && slices.Contains(stringSliceFromAny(driftDoc["reasons"]), "baseline_drift"), "drift downgrade doc: %+v", driftDoc)
		batchDriftReg, _ := sealBatch(nil, nil, nil, []float64{50, 48, 49, 60}, -1)
		outDriftReg := filepath.Join(t.TempDir(), "odr")
		c, _, e = runCmp("--plan", planDir, "--batch", batchDriftReg, "--out", outDriftReg)
		want(t, c == exitOK, "drift regression compare: %d %q", c, e)
		driftRegDoc := decodeJSONEnv(t, string(must(os.ReadFile(filepath.Join(outDriftReg, "tuning-comparison.json")))(t)))
		want(t, driftRegDoc["verdict"] == tuning.VerdictLeaning && driftRegDoc["abba"].(M)["stable"] == false && slices.Contains(stringSliceFromAny(driftRegDoc["reasons"]), "baseline_drift") && slices.Contains(stringSliceFromAny(driftRegDoc["reasons"]), "performance_regression"), "drift regression downgrade doc: %+v", driftRegDoc)
	})
}
