package reporting

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

type compareReportsFixtures struct {
	LeftRun             string
	RightRun            string
	FailRun             string
	IncompleteRun       string
	UnsealedRight       string
	LeftOverhead   string
	RightOverhead  string
	ExtLiveTotalV2 string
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
		"performance_environment": map[string]any{
			"max_external_cpu_percent":      50.0,
			"max_external_interval_seconds": 10.0,
		},
		"resource_comparison": map[string]any{
			"min_coverage_ratio":           0.5,
			"max_window_offset_difference": 0.2,
			"max_sample_gap_intervals":     2.0,
			"min_baseline_samples":         int64(2),
		},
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

func buildTotalControlAndOverhead(
	t *testing.T,
	base, tag string,
	cfgObj, bundle, planObj map[string]any,
	rawTOML []byte,
	startNS int64,
) (ovDir, tcRoot string, nextNS int64) {
	t.Helper()
	tcRoot, nextNS = buildTotalControlPacket(t, base, "ext_tc_"+tag, tag, cfgObj, bundle, planObj, rawTOML, startNS, true)
	ovDir = filepath.Join(base, "ov_"+tag)
	if err := os.MkdirAll(ovDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", ovDir, err)
	}
	writeTotalBinding(t, ovDir, tcRoot)
	return ovDir, tcRoot, nextNS
}

func buildIncompleteTrial(t *testing.T, runsDir string, cfgR, bundle, planR map[string]any, rawTOML []byte, stopNS int64) string {
	t.Helper()
	exp := asMap(planR["experiment"])
	tid := asString(asMapSlice(planR["trials"])[0]["trial_id"])
	cases := bundle["cases"].([]any)
	caseIDs := make([]any, len(cases))
	for i, rc := range cases {
		caseIDs[i] = asMap(rc)["case_id"]
	}
	runMeta := map[string]any{
		"kind": "run", "execution_mode": "single", "origin": "measured",
		"schema_version": int64(evidence.SchemaVersion), "run_id": "run-incomplete-01",
		"experiment_id": exp["experiment_id"], "trial_id": tid, "plan_sha256": planR["plan_sha256"],
		"parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0-test",
		"tool_source_sha256":  extToolSHA,
		"definition_versions": exp["definition_versions"],
		"resumed_case_ids":    []any{}, "diagnostic": false,
	}
	selection := map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "run_id": "run-incomplete-01", "trial_id": tid,
		"case_ids": caseIDs, "scorer_sha256": scoring.ScorerHash(scoring.ScorerVersion),
		"parent_events_sha256": nil,
	}
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		OutputRoot: runsDir, RunID: "run-incomplete-01", ClockID: extClockID,
		RunMeta: runMeta, Plan: planR, Selection: selection, Config: cfgR, Bundle: bundle,
		ConfigSourceBytes: rawTOML, ConfigSourceMediaType: "application/toml",
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal(incomplete): %v", err)
	}
	defer func() { _ = j.Close() }()
	_ = j.Observe("environment", "start", "", extEnvSnap())
	_ = j.Observe("environment", "end", "", extEnvSnap())
	_ = j.Observe("service_properties", "post_idle", "", map[string]any{"build_info": evidence.PrismBuild, "total_slots": int64(1)})
	_ = j.Observe("identity", "post_probe", "", map[string]any{"verification": "verified", "runtime_library_hashes": map[string]any{"lib": strings.Repeat("a", 64)}})
	_ = j.Observe("collector", "prepare", "", map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "collector": "linux-resource.v2",
		"sensors": map[string]any{"sources": []any{}}, "interval_ms": asMap(cfgR["telemetry"])["interval_ms"],
		"boot_id": extBootID, "clock_ticks_per_second": int64(100), "page_size_bytes": int64(4096),
		"cpu_scope":  "bound_pid_all_threads_excludes_child_processes",
		"swap_scope": "host_including_swap_and_zram_not_model_attribution",
	})
	_ = j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": stopNS, "data": map[string]any{"reason": "user_cancelled"}})
	if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("Seal(incomplete): %v", err)
	}
	return j.Dir()
}

func buildCompareReportsFixtures(t *testing.T) compareReportsFixtures {
	t.Helper()
	base, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatalf("ResolvePath(TempDir): %v", err)
	}
	cfgL, bundle, _, rawTOML := loadBaseOverheadInputs(t, base, "parity-model-left")
	cfgR := deepCopyMap(cfgL)
	asMap(cfgR["model"])["display_name"] = "parity-model-right"
	asMap(cfgR["model"])["repo"] = "fixture/model-right"

	planL := makeCompareModelPlan(t, cfgL, bundle, "exp-cmp-01", 1)
	planR := makeCompareModelPlan(t, cfgR, bundle, "exp-cmp-01", 1)

	ovL, tcL, cur := buildTotalControlAndOverhead(t, base, "left", cfgL, bundle, planL, rawTOML, 1_000_000_000)
	ovR, _, cur := buildTotalControlAndOverhead(t, base, "right", cfgR, bundle, planR, rawTOML, cur+100_000_000)

	runsDir := filepath.Join(base, "runs")
	leftRun, cur := buildOverheadTrial(t, runsDir, "run-left-01", cfgL, bundle, planL, rawTOML, overheadTrialOpts{
		t0: cur + 100_000_000, durNS: 52_000_000, collectorID: "linux-resource.v2",
		withSamples: true, withObserver: true, withBoundary: true, withPeriodic: true, richCollector: true,
	})
	rightRun, cur := buildOverheadTrial(t, runsDir, "run-right-01", cfgR, bundle, planR, rawTOML, overheadTrialOpts{
		t0: cur + 100_000_000, durNS: 48_000_000, collectorID: "linux-resource.v2",
		withSamples: true, withObserver: true, withBoundary: true, withPeriodic: true, richCollector: true,
	})
	failRun, cur := buildOverheadTrial(t, runsDir, "run-fail-01", cfgR, bundle, planR, rawTOML, overheadTrialOpts{
		t0: cur + 100_000_000, durNS: 60_000_000, collectorID: "linux-resource.v2",
		withSamples: true, withObserver: true, withBoundary: true, withPeriodic: true, richCollector: true,
		answerSuffix: " [wrong]",
	})

	unsealedRight := filepath.Join(runsDir, "run-right-unsealed")
	copyDirTree(t, rightRun, unsealedRight)
	if err := os.Remove(filepath.Join(unsealedRight, "manifest.json")); err != nil {
		t.Fatalf("remove unsealed manifest: %v", err)
	}
	incompleteRun := buildIncompleteTrial(t, runsDir, cfgR, bundle, planR, rawTOML, cur+50_000_000)

	return compareReportsFixtures{
		LeftRun: leftRun, RightRun: rightRun, FailRun: failRun, IncompleteRun: incompleteRun,
		UnsealedRight: unsealedRight, LeftOverhead: ovL, RightOverhead: ovR, ExtLiveTotalV2: tcL,
	}
}
