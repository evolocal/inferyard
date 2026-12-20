package reporting

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

type parityFixtureSet struct {
	ToolVersion string
	V2Sealed    string
	V2Unsealed  string
}

func generateParityFixtures(t *testing.T) parityFixtureSet {
	t.Helper()
	base, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bndPath, bnd, answers := buildStudioFixtureBundle(t, base)
	v2Sealed := buildStudioV2Run(t, filepath.Join(base, "v2-sealed-root"), "parity-v2-sealed", true, "parity-model-v2", bndPath, bnd, answers)
	v2Unsealed := buildStudioV2Run(t, filepath.Join(base, "v2-unsealed-root"), "parity-v2-unsealed", false, "parity-unsealed", bndPath, bnd, answers)
	return parityFixtureSet{
		ToolVersion: "0.1.0-test",
		V2Sealed:    v2Sealed,
		V2Unsealed:  v2Unsealed,
	}
}

func reportingSyntheticEnv() map[string]any {
	return map[string]any{
		"platform": "Linux", "architecture": "x86_64", "kernel": "fixture-kernel",
		"os_release": map[string]any{"ID": "fixture", "VERSION_ID": "1"},
		"cpu_flags":  []any{"fixture_flag"}, "scaling_driver": "fixture_driver",
		"cpu_model":  "Fixture CPU 12-Core", "logical_cpus": int64(12),
		"memory_total_bytes": int64(40) << 30, "ac_online": true, "profile": "balanced",
		"governor": "powersave", "epp": "balance_performance",
		"swap_pages": map[string]any{"pswpin": int64(0), "pswpout": int64(0)},
	}
}

func buildStudioFixtureBundle(t *testing.T, dir string) (string, map[string]any, map[string]string) {
	t.Helper()
	coreRaw, err := bundles.BundleBytes("zh-core")
	if err != nil {
		t.Fatal(err)
	}
	core, err := bundles.ValidateBundleBytes(coreRaw)
	if err != nil {
		t.Fatal(err)
	}
	var inst17, qaCase, extCase, clsCase, strCase map[string]any
	for _, rc := range core["cases"].([]any) {
		c := rc.(map[string]any)
		cid := asString(c["case_id"])
		cat := asString(c["category"])
		if cid == "instruction-17" && inst17 == nil {
			inst17 = cloneAnyTest(c).(map[string]any)
		}
		if cat == "qa" && qaCase == nil {
			qaCase = cloneAnyTest(c).(map[string]any)
		}
		if cat == "extraction" && extCase == nil {
			extCase = cloneAnyTest(c).(map[string]any)
		}
		if cat == "classification" && clsCase == nil {
			clsCase = cloneAnyTest(c).(map[string]any)
		}
		if cat == "structured" && strCase == nil {
			strCase = cloneAnyTest(c).(map[string]any)
		}
	}
	origLines := strings.Split(asString(inst17["reference_answer"]), "\n")
	indentedLines := make([]string, len(origLines))
	for i, l := range origLines {
		indentedLines[i] = "  " + l
	}
	indentedInst17 := strings.Join(indentedLines, "\n")
	mathCase := map[string]any{
		"case_id": "math-decimal-01", "category": "math", "prompt": "计算长度",
		"reference_answer": "10.10米",
		"rules":            map[string]any{"expected": 10.1, "absolute_tolerance": int64(0), "relative_tolerance": int64(0), "unit": "米"},
	}
	svgOKCase := map[string]any{"case_id": "svg-icon-01", "category": "svg", "prompt": "绘制矩形", "reference_answer": "", "rules": map[string]any{}}
	svgBadCase := map[string]any{"case_id": "svg-malformed-02", "category": "svg", "prompt": "损坏 SVG", "reference_answer": "", "rules": map[string]any{}}

	cases := []any{inst17, mathCase, qaCase, extCase, clsCase, strCase, svgOKCase, svgBadCase}
	answers := map[string]string{
		"instruction-17":            indentedInst17,
		"math-decimal-01":           "10.10米",
		asString(qaCase["case_id"]): asString(qaCase["reference_answer"]),
		asString(extCase["case_id"]): asString(extCase["reference_answer"]),
		asString(clsCase["case_id"]): asString(clsCase["reference_answer"]),
		asString(strCase["case_id"]): asString(strCase["reference_answer"]),
		"svg-icon-01":      "<think>plan</think>\n```svg\n<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 16 16\"><rect width=\"16\" height=\"16\"/></svg>\n```",
		"svg-malformed-02": "<svg><rect></svg>",
	}

	bnd := cloneAnyTest(core).(map[string]any)
	bnd["schema_version"] = evidence.SchemaVersion
	bnd["cases"] = cases
	delete(bnd, "review_records")
	cHash, err := bundles.ContentHash(bnd)
	if err != nil {
		t.Fatal(err)
	}
	bnd["review_records"] = []any{
		map[string]any{"reviewer": "fixture", "reviewed_at": "2026-12-08", "content_sha256": cHash, "conclusion": "approved"},
	}
	bndPath := filepath.Join(dir, "fixture-bundle.json")
	writeCanonicalFile(t, bndPath, bnd)
	return bndPath, bnd, answers
}

func buildStudioV2Run(t *testing.T, root, runID string, seal bool, modelName, bndPath string, bnd map[string]any, answers map[string]string) string {
	t.Helper()
	cfg, rawTOML := loadValidReportingConfig(t, bndPath, asString(bnd["version"]))
	cfg["schema_version"] = evidence.SchemaVersion
	asMap(cfg["model"])["display_name"] = modelName
	asMap(cfg["generation"])["seed_support"] = "supported"
	cond := asMap(cfg["conditions"])
	cond["cache_policy"] = "disabled"
	cond["model_loaded"] = true
	asMap(cfg["output"])["root"] = root

	plan, err := config.CompileSinglePlan(cfg, bnd, "")
	if err != nil {
		t.Fatalf("CompileSinglePlan(%s): %v", runID, err)
	}
	exp := asMap(plan["experiment"])
	tid := asString(asMapSlice(plan["trials"])[0]["trial_id"])
	cases := bnd["cases"].([]any)
	caseIDs := make([]any, len(cases))
	for i, rc := range cases {
		caseIDs[i] = rc.(map[string]any)["case_id"]
	}
	runMeta := map[string]any{
		"kind": "run", "execution_mode": "single", "origin": "measured",
		"schema_version": evidence.SchemaVersion, "run_id": runID,
		"experiment_id": exp["experiment_id"], "trial_id": tid, "plan_sha256": plan["plan_sha256"],
		"parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0-test",
		"tool_source_sha256":  strings.Repeat("c", 64),
		"definition_versions": exp["definition_versions"],
		"resumed_case_ids":    []any{}, "diagnostic": false,
	}
	selection := map[string]any{
		"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": tid,
		"case_ids": caseIDs, "scorer_sha256": scoring.ScorerHash(scoring.ScorerVersion),
		"parent_events_sha256": nil,
	}
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: root, RunID: runID, RunMeta: runMeta, Plan: plan,
		Selection: selection, Config: cfg, Bundle: bnd,
		ConfigSourceBytes: rawTOML, ConfigSourceMediaType: "application/toml",
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal(%s): %v", runID, err)
	}
	defer func() { _ = j.Close() }()

	_ = j.Observe("environment", "start", "", reportingSyntheticEnv())
	_ = j.Observe("environment", "end", "", reportingSyntheticEnv())
	_ = j.Observe("service_properties", "post_idle", "", map[string]any{"build_info": evidence.PrismBuild, "total_slots": int64(1)})
	_ = j.Observe("identity", "post_probe", "", map[string]any{"verification": "verified", "source": "parity_fixture"})

	var cursor int64 = 1_000_000_000
	ep := asMap(cfg["endpoint"])
	policy := asMap(bnd["answer_policy"])
	for idx, rc := range cases {
		cm := rc.(map[string]any)
		cid := asString(cm["case_id"])
		reqID := fmt.Sprintf("%s:formal:%d", runID, idx+1)
		body := map[string]any{
			"model":      asMap(cfg["model"])["display_name"],
			"messages":   []any{map[string]any{"role": "user", "content": cm["prompt"]}},
			"stream":     true,
			"generation": cfg["generation"],
		}
		_ = j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body})
		start := cursor
		end := cursor + int64(idx+1)*50_000_000
		cursor = end + 100_000_000
		ans := answers[cid]
		runes := []rune(ans)
		mid := len(runes) / 2
		part1, part2 := string(runes[:mid]), string(runes[mid:])
		timings := timing.CaptureTimings(map[string]any{
			"cache_n": 0, "prompt_n": 20 + idx, "predicted_n": 10 + idx,
			"prompt_ms": 12.5 + float64(idx), "predicted_ms": 40.0 + float64(idx)*5.0,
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
			{"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 2_000_000, "data": map[string]any{"text": part1}},
			{"event_type": "block_arrived", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 12_000_000, "data": map[string]any{"index": 2, "channel": "content"}},
			{"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 12_000_000, "data": map[string]any{"text": part2}},
			{"event_type": "block_arrived", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 25_000_000, "data": map[string]any{"index": 3, "channel": "content"}},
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
		_ = j.AppendMemory(map[string]any{
			"phase": "formal", "request_id": reqID, "metric_name": "system_mem_available",
			"value": (int64(8) << 30) - int64(idx)*(1<<20), "unit": "bytes", "source": "parity_fixture",
			"read_started_ns": start + 5_000_000, "read_finished_ns": start + 6_000_000,
			"server_pid": nil, "process_start_ticks": nil, "missing_reason": nil,
		})
		_ = j.AppendMemory(map[string]any{
			"phase": "formal", "request_id": reqID, "metric_name": "service_rss",
			"value": (int64(6) << 30) + int64(idx)*2*(1<<20), "unit": "bytes", "source": "parity_fixture",
			"read_started_ns": start + 7_000_000, "read_finished_ns": start + 8_000_000,
			"server_pid": ep["server_pid"], "process_start_ticks": ep["process_start_ticks"], "missing_reason": nil,
		})
	}
	_ = j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": cursor + 100_000_000, "data": map[string]any{"reason": "plan_finished"}})
	if seal {
		if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
			t.Fatalf("Seal(%s): %v", runID, err)
		}
	}
	return j.Dir()
}
