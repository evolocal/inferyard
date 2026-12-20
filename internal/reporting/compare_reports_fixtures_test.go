package reporting

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

type compareReportsFixtures struct {
	LeftRun       string
	RightRun      string
	UnsealedRight string
}

func makeCompareModelPlan(t *testing.T, cfgObj, bndObj map[string]any, expID string, repeats int64) map[string]any {
	t.Helper()
	cfgBytes, err := canonicaljson.MarshalCompact(cfgObj)
	if err != nil {
		t.Fatalf("marshal cfg: %v", err)
	}
	bndBytes, err := canonicaljson.MarshalCompact(bndObj)
	if err != nil {
		t.Fatalf("marshal bundle: %v", err)
	}
	cases := bndObj["cases"].([]any)
	caseIDs := make([]any, len(cases))
	for i, rc := range cases {
		caseIDs[i] = asMap(rc)["case_id"]
	}
	outCfg := asMap(cfgObj["output"])
	exp := map[string]any{
		"schema_version":      int64(evidence.SchemaVersion),
		"experiment_id":       expID,
		"name":                "Compare reports fixture",
		"definition_versions": config.DefaultDefinitionVersions(),
		"execution":           config.FixedSerialExecution(),
		"comparison":          map[string]any{"mode": "model", "factor": nil},
		"budget": map[string]any{
			"max_requests":               int64(100),
			"max_wall_seconds":           int64(3600),
			"min_disk_bytes":             outCfg["min_disk_bytes"],
			"min_available_memory_bytes": outCfg["min_available_memory_bytes"],
		},
		"workloads": []any{map[string]any{
			"workload_id":             "w1",
			"purpose":                 "performance",
			"config":                  map[string]any{"path": "config.frozen.json", "sha256": evidence.SHA256Bytes(cfgBytes)},
			"bundle":                  map[string]any{"path": "bundle.json", "sha256": evidence.SHA256Bytes(bndBytes)},
			"protocol":                map[string]any{"kind": "fixed", "case_ids": caseIDs},
			"repeats":                 repeats,
			"input_target_tokens":     nil,
			"output_budget_tokens":    asMap(cfgObj["generation"])["max_tokens"],
			"timeout_seconds":         asMap(cfgObj["execution"])["timeout_seconds"],
			"overhead_budget_seconds": 10.0,
		}},
	}
	plan, err := config.CompilePlan(exp)
	if err != nil {
		t.Fatalf("CompilePlan(%s): %v", expID, err)
	}
	return plan
}

func buildCompareTrial(
	t *testing.T,
	runsDir, runID string,
	cfgObj, bndObj, planObj map[string]any,
	rawTOML []byte,
	answers map[string]string,
	startNS int64,
) string {
	t.Helper()
	exp := asMap(planObj["experiment"])
	tid := asString(asMapSlice(planObj["trials"])[0]["trial_id"])
	cases := bndObj["cases"].([]any)
	caseIDs := make([]any, len(cases))
	for i, rc := range cases {
		caseIDs[i] = asMap(rc)["case_id"]
	}
	runMeta := map[string]any{
		"kind": "run", "execution_mode": "single", "origin": "measured",
		"schema_version": int64(evidence.SchemaVersion), "run_id": runID,
		"experiment_id": exp["experiment_id"], "trial_id": tid, "plan_sha256": planObj["plan_sha256"],
		"parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0-test",
		"tool_source_sha256":  strings.Repeat("c", 64),
		"definition_versions": exp["definition_versions"],
		"resumed_case_ids":    []any{}, "diagnostic": false,
	}
	selection := map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "run_id": runID, "trial_id": tid,
		"case_ids": caseIDs, "scorer_sha256": scoring.ScorerHash(scoring.ScorerVersion),
		"parent_events_sha256": nil,
	}
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: runsDir, RunID: runID, RunMeta: runMeta, Plan: planObj,
		Selection: selection, Config: cfgObj, Bundle: bndObj,
		ConfigSourceBytes: rawTOML, ConfigSourceMediaType: "application/toml",
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal(%s): %v", runID, err)
	}
	defer func() { _ = j.Close() }()

	_ = j.Observe("environment", "start", "", reportingSyntheticEnv())
	_ = j.Observe("environment", "end", "", reportingSyntheticEnv())
	_ = j.Observe("service_properties", "post_idle", "", map[string]any{"build_info": evidence.PrismBuild, "total_slots": int64(1)})
	_ = j.Observe("identity", "post_probe", "", map[string]any{"verification": "verified", "runtime_library_hashes": map[string]any{"lib": strings.Repeat("a", 64)}})

	cursor := startNS
	policy := asMap(bndObj["answer_policy"])
	for idx, rc := range cases {
		cm := asMap(rc)
		cid := asString(cm["case_id"])
		reqID := fmt.Sprintf("%s:formal:%d", runID, idx+1)
		body := map[string]any{
			"model":      asMap(cfgObj["model"])["display_name"],
			"messages":   []any{map[string]any{"role": "user", "content": cm["prompt"]}},
			"stream":     true,
			"generation": cfgObj["generation"],
		}
		_ = j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body})
		start := cursor
		end := cursor + 50_000_000
		cursor = end + 100_000_000
		ans := answers[cid]
		timings := timing.CaptureTimings(map[string]any{
			"cache_n": 0, "prompt_n": 20 + idx, "predicted_n": 10 + idx,
			"prompt_ms": 12.5, "predicted_ms": 40.0,
		}, true)
		caseRaw, _ := canonicaljson.MarshalCompact(cm)
		scRes, err := scoring.ScoreCaseBytes(caseRaw, ans, policy, scoring.ScorerVersion, "stop")
		if err != nil {
			t.Fatalf("ScoreCaseBytes(%s): %v", cid, err)
		}
		for _, ev := range []map[string]any{
			{"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": start - 1, "data": map[string]any{"case_id": cid, "plan_index": idx, "attempt": 1, "body": body}},
			{"event_type": "arrival_capture", "phase": "formal", "request_id": reqID, "monotonic_ns": start, "data": map[string]any{"streaming": true, "source": "decoded_delta"}},
			{"event_type": "http_response", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 1_000_000, "data": map[string]any{"status_code": 200}},
			{"event_type": "block_arrived", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 2_000_000, "data": map[string]any{"index": 1, "channel": "content"}},
			{"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 2_000_000, "data": map[string]any{"text": ans}},
			{"event_type": "usage", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 3_000_000, "data": map[string]any{"completion_tokens": 10 + idx, "prompt_tokens": 20 + idx, "source": "endpoint.usage", "scope": "completion_tokens"}},
			{"event_type": "finish", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 2_000_000, "data": map[string]any{"raw_finish_reason": "stop"}},
			{"event_type": "engine_timings", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 1_000_000, "data": timings},
			{"event_type": "protocol_end", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{}},
			{"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{
				"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false,
				"error_category": nil, "protocol_complete": true,
				"t_send_ns": start, "t_first_content_ns": start + 2_000_000, "t_first_answer_ns": start + 2_000_000,
				"t_terminal_ns": end, "content": ans, "reasoning": "",
				"completion_tokens": 10 + idx, "token_source": "endpoint.usage", "token_scope": "completion_tokens",
			}},
			{"event_type": "score", "phase": "scoring", "request_id": reqID, "monotonic_ns": end + 1_000_000, "data": scRes},
			{"event_type": "idle_observed", "phase": "formal", "request_id": reqID, "monotonic_ns": end + 2_000_000, "data": map[string]any{"state": "idle", "source": "/slots:is_processing"}},
		} {
			if err := j.AppendEvent(ev); err != nil {
				t.Fatalf("AppendEvent(%v): %v", ev["event_type"], err)
			}
		}
	}
	_ = j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": cursor + 50_000_000, "data": map[string]any{"reason": "plan_finished"}})
	if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("Seal(%s): %v", runID, err)
	}
	return j.Dir()
}

func buildCompareReportsFixtures(t *testing.T) compareReportsFixtures {
	t.Helper()
	base, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatalf("ResolvePath(TempDir): %v", err)
	}
	bndPath, bundle, answers := buildStudioFixtureBundle(t, base)
	cfgL, rawTOML := loadValidReportingConfig(t, bndPath, asString(bundle["version"]))
	cfgL["schema_version"] = int64(evidence.SchemaVersion)
	asMap(cfgL["model"])["display_name"] = "parity-model-left"
	asMap(cfgL["generation"])["seed_support"] = "supported"
	asMap(cfgL["conditions"])["cache_policy"] = "disabled"
	asMap(cfgL["conditions"])["model_loaded"] = true

	cfgR := deepCopyMap(cfgL)
	asMap(cfgR["model"])["display_name"] = "parity-model-right"
	asMap(cfgR["model"])["repo"] = "fixture/model-right"

	planL := makeCompareModelPlan(t, cfgL, bundle, "exp-cmp-01", 1)
	planR := makeCompareModelPlan(t, cfgR, bundle, "exp-cmp-01", 1)

	runsDir := filepath.Join(base, "runs")
	leftRun := buildCompareTrial(t, runsDir, "run-left-01", cfgL, bundle, planL, rawTOML, answers, 1_000_000_000)
	rightRun := buildCompareTrial(t, runsDir, "run-right-01", cfgR, bundle, planR, rawTOML, answers, 5_000_000_000)

	unsealedRight := filepath.Join(runsDir, "run-right-unsealed")
	copyDirTree(t, rightRun, unsealedRight)
	if err := os.Remove(filepath.Join(unsealedRight, "manifest.json")); err != nil {
		t.Fatalf("remove unsealed manifest: %v", err)
	}
	return compareReportsFixtures{
		LeftRun:       leftRun,
		RightRun:      rightRun,
		UnsealedRight: unsealedRight,
	}
}
