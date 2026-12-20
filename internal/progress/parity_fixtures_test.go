package progress

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
	iyruntime "inferyard/internal/runtime"
	"inferyard/internal/scoring"
)

func syntheticProgressEnv() map[string]any {
	return map[string]any{
		"platform": "Linux", "architecture": "x86_64", "kernel": "fixture-kernel",
		"os_release": map[string]any{"ID": "fixture", "VERSION_ID": "1"},
		"cpu_flags":  []any{"fixture_flag"}, "scaling_driver": "fixture_driver",
		"cpu_model":  "Fixture CPU 8-Core", "logical_cpus": int64(8),
		"memory_total_bytes": int64(32) << 30, "ac_online": true,
		"profile": "balanced", "governor": "powersave", "epp": "balance_performance",
		"swap_pages": map[string]any{"pswpin": int64(0), "pswpout": int64(0)},
	}
}

func emitProgressTrial(
	t *testing.T,
	outRoot string,
	plan map[string]any,
	trialID, runID, execMode string,
	cfg, bundle map[string]any,
	completedCount int,
	seal bool,
) string {
	t.Helper()
	c := cloneAny(cfg).(map[string]any)
	b := cloneAny(bundle).(map[string]any)
	exp, _ := plan["experiment"].(map[string]any)
	expID, _ := exp["experiment_id"].(string)
	planSHA, _ := plan["plan_sha256"].(string)
	if planSHA == "" {
		planSHA, _ = canonicaljson.Digest(plan, true)
	}
	cases := b["cases"].([]any)
	caseIDs := make([]any, 0, len(cases))
	for _, rc := range cases {
		caseIDs = append(caseIDs, rc.(map[string]any)["case_id"])
	}
	cfgBytes, err := canonicaljson.MarshalCompact(c)
	if err != nil {
		t.Fatal(err)
	}
	runMeta := map[string]any{
		"kind": "run", "execution_mode": execMode, "origin": "measured",
		"schema_version": evidence.SchemaVersion, "run_id": runID,
		"experiment_id": expID, "trial_id": trialID, "plan_sha256": planSHA,
		"parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0",
		"tool_source_sha256":  strings.Repeat("c", 64),
		"definition_versions": exp["definition_versions"],
		"resumed_case_ids":    []any{}, "diagnostic": false,
	}
	selection := map[string]any{
		"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": trialID,
		"case_ids": caseIDs, "scorer_sha256": scoring.ScorerHash(scoring.ScorerVersion),
		"parent_events_sha256": nil,
	}
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: outRoot, RunID: runID, RunMeta: runMeta, Plan: plan,
		Selection: selection, Config: c, Bundle: b,
		ConfigSourceBytes: cfgBytes, ConfigSourceMediaType: "application/json",
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal(%s): %v", runID, err)
	}
	defer func() { _ = j.Close() }()

	if err := j.Observe("environment", "start", "", syntheticProgressEnv()); err != nil {
		t.Fatal(err)
	}
	if err := j.Observe("environment", "end", "", syntheticProgressEnv()); err != nil {
		t.Fatal(err)
	}
	if err := j.Observe("service_properties", "post_idle", "", map[string]any{"build_info": evidence.PrismBuild, "total_slots": int64(1)}); err != nil {
		t.Fatal(err)
	}
	if err := j.Observe("identity", "post_probe", "", map[string]any{"verification": "verified", "source": "fixture"}); err != nil {
		t.Fatal(err)
	}

	limit := len(cases)
	if completedCount >= 0 && completedCount < limit {
		limit = completedCount
	}
	var cursor int64 = 1_000_000_000
	policy, _ := b["answer_policy"].(map[string]any)
	timings := timing.CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 18, "predicted_n": 12, "prompt_ms": 10.0, "predicted_ms": 20.0}, true)
	for idx := range limit {
		cm := cases[idx].(map[string]any)
		reqID := fmt.Sprintf("%s:formal:%d", runID, idx+1)
		body := map[string]any{
			"model":      c["model"].(map[string]any)["display_name"],
			"messages":   []any{map[string]any{"role": "user", "content": cm["prompt"]}},
			"stream":     true,
			"generation": c["generation"],
		}
		if err := j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body}); err != nil {
			t.Fatal(err)
		}
		t0, t1 := cursor, cursor+20_000_000
		cursor = t1 + 50_000_000
		ans, _ := cm["reference_answer"].(string)
		if ans == "" {
			ans = "ok"
		}
		caseRaw, err := canonicaljson.MarshalCompact(cm)
		if err != nil {
			t.Fatal(err)
		}
		scoreDoc, err := scoring.ScoreCaseBytes(caseRaw, ans, policy, scoring.ScorerVersion, "stop")
		if err != nil {
			t.Fatalf("ScoreCaseBytes(%v): %v", cm["case_id"], err)
		}
		for _, ev := range []map[string]any{
			{"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": t0 - 1, "data": map[string]any{"case_id": cm["case_id"], "plan_index": idx, "attempt": 1, "body": body}},
			{"event_type": "arrival_capture", "phase": "formal", "request_id": reqID, "monotonic_ns": t0, "data": map[string]any{"streaming": true, "source": "decoded_delta"}},
			{"event_type": "http_response", "phase": "formal", "request_id": reqID, "monotonic_ns": t0 + 1_000_000, "data": map[string]any{"status_code": 200}},
			{"event_type": "block_arrived", "phase": "formal", "request_id": reqID, "monotonic_ns": t0 + 2_000_000, "data": map[string]any{"index": 1, "channel": "content"}},
			{"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": t0 + 2_000_000, "data": map[string]any{"text": ans}},
			{"event_type": "usage", "phase": "formal", "request_id": reqID, "monotonic_ns": t1 - 3_000_000, "data": map[string]any{"completion_tokens": 12, "prompt_tokens": 18, "source": "endpoint.usage", "scope": "completion_tokens"}},
			{"event_type": "finish", "phase": "formal", "request_id": reqID, "monotonic_ns": t1 - 2_000_000, "data": map[string]any{"raw_finish_reason": "stop"}},
			{"event_type": "engine_timings", "phase": "formal", "request_id": reqID, "monotonic_ns": t1 - 1_000_000, "data": timings},
			{"event_type": "protocol_end", "phase": "formal", "request_id": reqID, "monotonic_ns": t1, "data": map[string]any{}},
			{"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": t1, "data": map[string]any{
				"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false,
				"error_category": nil, "protocol_complete": true,
				"t_send_ns": t0, "t_first_content_ns": t0 + 2_000_000, "t_first_answer_ns": t0 + 2_000_000, "t_terminal_ns": t1,
				"content": ans, "reasoning": "", "completion_tokens": 12,
				"token_source": "endpoint.usage", "token_scope": "completion_tokens",
			}},
			{"event_type": "score", "phase": "scoring", "request_id": reqID, "monotonic_ns": t1 + 1_000_000, "data": scoreDoc},
		} {
			if err := j.AppendEvent(ev); err != nil {
				t.Fatalf("AppendEvent(%v): %v", ev["event_type"], err)
			}
		}
	}
	if err := j.AppendMemory(map[string]any{
		"phase": "formal", "request_id": nil, "metric_name": "system_mem_available",
		"value": int64(8) << 30, "unit": "bytes", "source": "fixture",
		"read_started_ns": int64(1_000_000_010), "read_finished_ns": int64(1_000_000_011),
		"server_pid": nil, "process_start_ticks": nil, "missing_reason": nil,
	}); err != nil {
		t.Fatal(err)
	}
	reason := "plan_finished"
	if limit != len(cases) {
		reason = "interrupted"
	}
	if err := j.AppendEvent(map[string]any{
		"event_type": "run_stopped", "phase": "finalizing", "request_id": nil,
		"monotonic_ns": cursor + 100_000_000, "data": map[string]any{"reason": reason},
	}); err != nil {
		t.Fatal(err)
	}
	if seal {
		if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
			t.Fatalf("Seal(%s): %v", runID, err)
		}
	}
	return j.Dir()
}

func freezeProgressBatch(t *testing.T, ws, batchDir string, repeats int64, sourceDir string, cfg, bundle map[string]any) map[string]any {
	t.Helper()
	stg := filepath.Join(ws, "_tmp_stage", "stg_"+filepath.Base(batchDir))
	if err := os.MkdirAll(stg, 0o755); err != nil {
		t.Fatal(err)
	}
	c := cloneAny(cfg).(map[string]any)
	c["bundle"].(map[string]any)["path"] = "b.json"
	cr, err := canonicaljson.MarshalCompact(c)
	if err != nil {
		t.Fatal(err)
	}
	br, err := canonicaljson.MarshalCompact(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stg, "c.json"), cr, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stg, "b.json"), br, 0o600); err != nil {
		t.Fatal(err)
	}
	single, err := config.CompileSinglePlan(cfg, bundle, "")
	if err != nil {
		t.Fatalf("CompileSinglePlan: %v", err)
	}
	exp := cloneAny(single["experiment"]).(map[string]any)
	wl0 := exp["workloads"].([]any)[0].(map[string]any)
	wl0["repeats"] = repeats
	budget := exp["budget"].(map[string]any)
	for k, v := range budget {
		if iv, ok := v.(int64); ok {
			budget[k] = iv * repeats
		} else if fv, ok := v.(float64); ok {
			budget[k] = fv * float64(repeats)
		}
	}
	wl0["config"] = map[string]any{"path": "c.json", "sha256": evidence.SHA256Bytes(cr)}
	wl0["bundle"] = map[string]any{"path": "b.json", "sha256": evidence.SHA256Bytes(br)}
	ef := filepath.Join(stg, "e.json")
	writeJSONFile(t, ef, exp)
	pdir := filepath.Join(ws, "_tmp_stage", "plan_"+filepath.Base(batchDir))
	if _, err := config.WritePlan(ef, pdir, sourceDir); err != nil {
		t.Fatalf("WritePlan: %v", err)
	}
	st, err := iyruntime.OpenOrCreateBatchStateWithOptions(iyruntime.BatchOpenOptions{
		PlanDir:        pdir,
		OutputRoot:     batchDir,
		SourceIdentity: strings.Repeat("2", 64),
	})
	if err != nil {
		t.Fatalf("OpenOrCreateBatchStateWithOptions: %v", err)
	}
	return st.Plan
}

func buildProgressRunFixture(t *testing.T, ws, extResults, extReports, mode string) {
	t.Helper()
	wsAbs, _ := evidence.ResolvePath(ws)
	extResAbs, _ := evidence.ResolvePath(extResults)
	extRepAbs, _ := evidence.ResolvePath(extReports)

	bundlePath := filepath.Join(wsAbs, "bundles", "zh-smoke.json")
	bndRaw, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := bundles.ValidateBundleBytes(bndRaw)
	if err != nil {
		t.Fatal(err)
	}
	cfg := loadValidProgressConfig(t, bundlePath, bundle["version"].(string))
	cfg["schema_version"] = evidence.SchemaVersion
	cfg["model"].(map[string]any)["display_name"] = "progress-parity-model"
	cfg["generation"].(map[string]any)["seed_support"] = "supported"
	cond := cfg["conditions"].(map[string]any)
	cond["cache_policy"] = "disabled"
	cond["model_loaded"] = true

	caseCount := len(bundle["cases"].([]any))
	switch mode {
	case "single_partial_unsealed":
		c1 := cloneAny(cfg).(map[string]any)
		c1["output"].(map[string]any)["root"] = filepath.Join(wsAbs, "results")
		plan, err := config.CompileSinglePlan(c1, bundle, "")
		if err != nil {
			t.Fatal(err)
		}
		tid := plan["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
		emitProgressTrial(t, filepath.Join(wsAbs, "results"), plan, tid, "20260101T000001Z-single", "single", c1, bundle, 1, false)
	case "single_unsealed_no_events":
		c1 := cloneAny(cfg).(map[string]any)
		c1["output"].(map[string]any)["root"] = filepath.Join(wsAbs, "results")
		plan, err := config.CompileSinglePlan(c1, bundle, "")
		if err != nil {
			t.Fatal(err)
		}
		tid := plan["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
		runDir := emitProgressTrial(t, filepath.Join(wsAbs, "results"), plan, tid, "20260101T000001Z-noev", "single", c1, bundle, 0, false)
		if err := os.Remove(filepath.Join(runDir, "events.jsonl")); err != nil {
			t.Fatal(err)
		}
	case "batch_resumable":
		bdir := filepath.Join(wsAbs, "results", "batch-resumable")
		plan := freezeProgressBatch(t, wsAbs, bdir, 1, filepath.Join(wsAbs, "bound", "zh-smoke-1"), cfg, bundle)
		tid := plan["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
		emitProgressTrial(t, filepath.Join(bdir, "runs"), plan, tid, "20260101T000002Z-resumable", "experiment", cfg, bundle, 1, true)
	case "batch_trial_pending":
		bdir := filepath.Join(wsAbs, "results", "batch-two")
		plan := freezeProgressBatch(t, wsAbs, bdir, 2, filepath.Join(wsAbs, "bound", "zh-smoke-1"), cfg, bundle)
		tid := plan["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
		emitProgressTrial(t, filepath.Join(bdir, "runs"), plan, tid, "20260101T000003Z-trial1", "experiment", cfg, bundle, caseCount, true)
	case "complete_external_and_report":
		c1 := cloneAny(cfg).(map[string]any)
		c1["output"].(map[string]any)["root"] = extResAbs
		plan, err := config.CompileSinglePlan(c1, bundle, "")
		if err != nil {
			t.Fatal(err)
		}
		tid := plan["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
		runPath := emitProgressTrial(t, extResAbs, plan, tid, "20260101T000004Z-complete", "single", c1, bundle, caseCount, true)
		otherCfg := cloneAny(cfg).(map[string]any)
		otherCfg["output"].(map[string]any)["root"] = extResAbs
		otherCfg["bundle"].(map[string]any)["path"] = filepath.Join(extResAbs, "other-ws", "bundles", "zh-smoke.json")
		otherPlan, err := config.CompileSinglePlan(otherCfg, bundle, "")
		if err != nil {
			t.Fatal(err)
		}
		otherTID := otherPlan["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
		emitProgressTrial(t, extResAbs, otherPlan, otherTID, "20260101T000005Z-foreign", "single", otherCfg, bundle, caseCount, true)
		if _, err := reporting.WriteStudioReportContext(context.Background(), []string{runPath}, filepath.Join(extRepAbs, "summary-1")); err != nil {
			t.Fatalf("WriteStudioReportContext: %v", err)
		}
	default:
		t.Fatalf("unknown fixture mode %q", mode)
	}
}
