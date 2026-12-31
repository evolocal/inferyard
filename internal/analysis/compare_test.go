package analysis

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

func synthLocalTrial(runID, trialID, family, modelKind, modelPath string, pid, ticks int64, durNS int64, cachedTokens *int64) *TrialData {
	sha := strings.Repeat("c", 64)
	cfg := map[string]any{
		"definition": evidence.LocalConfigDefinition, "device": "mac",
		"model":      map[string]any{"kind": modelKind, "local_path": modelPath, "repo": "r", "revision": "rev", "packing": "q4", "template_sha256": sha},
		"engine":     map[string]any{"adapter": "openai", "family": family, "installation_sha256": sha, "backend": "metal", "startup_args": []string{"--ctx-size", "4096"}},
		"conditions": map[string]any{"context_size": int64(4096)}, "generation": map[string]any{"max_tokens": int64(64)},
		"execution": map[string]any{"require_fresh_process": true}, "telemetry": map[string]any{"interval_ms": int64(500)},
	}
	usage := map[string]any{"prompt_tokens": int64(50)}
	if cachedTokens != nil {
		usage["cached_tokens"] = *cachedTokens
	}
	req := map[string]any{
		"plan_index": int64(0), "case_id": "c1", "request_id": runID + "-r1", "category": "math",
		"execution_state": "completed", "quality_state": "pass", "completion_tokens": int64(20),
		"t_send_ns": int64(0), "t_first_content_ns": int64(10_000_000), "t_first_body_ns": int64(10_000_000), "t_terminal_ns": durNS,
		"usage_detail": usage,
	}
	return &TrialData{
		Run: map[string]any{"run_id": runID, "trial_id": trialID, "experiment_id": "exp-eng", "plan_sha256": sha,
			"tool_version": "0.1", "definition_versions": map[string]any{"measurement": "m1", "scoring": "s1", "comparison": "c1"}},
		Plan: map[string]any{
			"plan_sha256": sha,
			"experiment": map[string]any{
				"experiment_id": "exp-eng", "comparison": map[string]any{"mode": "engine", "factor": nil},
				"workloads": []map[string]any{{"workload_id": "w1", "purpose": "quality", "protocol": map[string]any{"kind": "fixed", "case_ids": []string{"c1"}}, "input_target_tokens": nil, "output_budget_tokens": int64(64), "timeout_seconds": 30.0}},
			},
			"trials": []map[string]any{{"trial_id": trialID, "workload_id": "w1"}},
		},
		Selection:        map[string]any{"bundle_sha256": sha, "case_ids": []string{"c1"}},
		Config:           cfg,
		Bundle:           map[string]any{"cases": []map[string]any{{"case_id": "c1", "category": "math"}}},
		Requests:         []map[string]any{req},
		Summary:          map[string]any{"completeness": "complete", "counts": map[string]any{"planned": 1, "valid_executed": 1}, "completion_rate": Rate(1, 1, 0, ""), "metric_observations": []map[string]any{}},
		Identity:         map[string]any{"verification": "verified", "local_engine": map[string]any{"binding": map[string]any{"service": map[string]any{"pid": pid, "start_ticks": ticks}}}},
		EnvironmentStart: map[string]any{"platform": "Darwin", "architecture": "arm64", "cpu_model": "M3", "kernel": "24"},
	}
}

func TestCompareTrialsAndPairedEngineBlocks(t *testing.T) {
	leftTD, err := ReadTrial(filepath.Join("..", "reporting", "testdata", "sealed_run"), ReadTrialOptions{})
	if err != nil {
		t.Fatalf("ReadTrial left: %v", err)
	}
	rightTD, err := ReadTrial(filepath.Join("..", "reporting", "testdata", "sealed_run_b"), ReadTrialOptions{})
	if err != nil {
		t.Fatalf("ReadTrial right: %v", err)
	}
	comp, err := CompareTrials(leftTD, rightTD, CompareTrialsOptions{})
	if err != nil || comp["mode"] != "side-by-side" || comp["observed_differences"] == nil {
		t.Fatalf("CompareTrials auto unexpected: err=%v comp=%#v", err, comp)
	}
	if _, err := CompareTrials(leftTD, rightTD, CompareTrialsOptions{Mode: "bogus"}); err == nil {
		t.Fatal("expected unsupported_comparison_mode error")
	}

	zero := int64(0)
	var blocks []*TrialData
	for i := range 6 {
		fam, dur := "mlx-lm", int64(200_000_000)
		if i%2 == 1 {
			fam, dur = "omlx", int64(100_000_000)
		}
		blocks = append(blocks, synthLocalTrial("r-"+string(rune('a'+i)), "t-"+string(rune('a'+i)), fam, "directory", "/models/m", int64(100+i), int64(1000+i), dur, &zero))
	}
	res, err := ComparePairedBlocks(blocks)
	if err != nil || res["eligible"] != true {
		t.Fatalf("ComparePairedBlocks err=%v eligible=%v blockers=%v", err, res["eligible"], res["blockers"])
	}
	verdicts := asMap(res["verdicts"])
	if asMap(verdicts["e2e_ms"])["verdict"] != "omlx" || asMap(verdicts["output_tokens_per_second"])["verdict"] != "omlx" {
		t.Fatalf("unexpected verdicts: %#v", verdicts)
	}

	blocks[1].Identity = blocks[0].Identity
	blocked, err := ComparePairedBlocks(blocks)
	if err != nil || blocked["eligible"] != false || !slices.Contains(blocked["blockers"].([]string), "block_service_not_replaced") {
		t.Fatalf("expected service reuse blocker: %#v", blocked["blockers"])
	}
}

func TestComparisonPlanSlotsRunSetAndHistoryStop(t *testing.T) {
	sha := strings.Repeat("d", 64)
	var workloads, trials, runs []map[string]any
	for b := 1; b <= ComparisonBlocks; b++ {
		side := "b"
		if b%2 == 1 {
			side = "a"
		}
		wid := "block-0" + string(rune('0'+b)) + "-" + side + "-core"
		tid := "trial-0" + string(rune('0'+b))
		workloads = append(workloads, map[string]any{"workload_id": wid, "repeats": int64(1), "protocol": map[string]any{"kind": "fixed"}, "bundle": map[string]any{"sha256": sha}})
		trials = append(trials, map[string]any{"trial_id": tid, "workload_id": wid, "repeat_index": int64(0), "requires_service_handoff": true})
		var prev any
		if b > 1 {
			prev = "run-0" + string(rune('0'+b-1))
		}
		runs = append(runs, map[string]any{
			"path":            "/runs/" + tid,
			"run":             map[string]any{"run_id": "run-0" + string(rune('0'+b)), "trial_id": tid, "experiment_id": "exp-1", "plan_sha256": sha, "definition_versions": map[string]any{"measurement": "m", "scoring": "s", "comparison": "c"}},
			"summary":         map[string]any{"stop_reason": "plan_finished", "scope_complete": true, "evidence_complete": true},
			"requests":        []map[string]any{{"execution_state": "completed"}},
			"identity":        map[string]any{"local_engine": map[string]any{"binding": map[string]any{"service": map[string]any{"pid": int64(10 + b), "start_ticks": int64(100 + b)}}}},
			"service_binding": map[string]any{"previous_run_id": prev},
		})
	}
	plan := map[string]any{
		"plan_sha256": sha,
		"experiment":  map[string]any{"experiment_id": "exp-1", "comparison": map[string]any{"mode": "engine", "factor": nil}, "definition_versions": map[string]any{"measurement": "m", "scoring": "s", "comparison": "c"}, "workloads": workloads},
		"trials":      trials,
	}
	if !IsComparisonPlan(plan) {
		t.Fatal("expected IsComparisonPlan=true")
	}
	eval := EvaluateEngineComparison(plan, runs, "plan.json", true, nil)
	if eval["eligible"] != true || len(asMapSlice(eval["diagnostics"])) != 0 {
		t.Fatalf("expected eligible comparison: %#v", eval["diagnostics"])
	}
	runs[1]["service_binding"] = map[string]any{"previous_run_id": "wrong-run"}
	asMap(runs[2]["summary"])["stop_reason"] = "user_cancelled"
	badEval := EvaluateEngineComparison(plan, runs, "plan.json", false, nil)
	if badEval["eligible"] != false || asMap(badEval["history_stop"])["reason"] != ComparisonHistoryCancelled {
		t.Fatalf("expected cancelled history_stop + blocked eval: %#v", badEval)
	}
}

func TestAnalyzeTuningComparison(t *testing.T) {
	dirA := filepath.Join("..", "reporting", "testdata", "sealed_run")
	dirB := filepath.Join("..", "reporting", "testdata", "sealed_run_b")
	tdA, err := ReadTrial(dirA, ReadTrialOptions{})
	if err != nil {
		t.Fatalf("ReadTrial A: %v", err)
	}
	tdB, err := ReadTrial(dirB, ReadTrialOptions{})
	if err != nil {
		t.Fatalf("ReadTrial B: %v", err)
	}
	shaA, shaB, bndSHA := asString(tdA.Selection["config_sha256"]), asString(tdB.Selection["config_sha256"]), asString(tdA.Selection["bundle_sha256"])
	frozen := &config.FrozenTuningPlan{
		PlanPath: "plan.json", Schedule: config.TuningScheduleABBA,
		Plan:    map[string]any{"plan_sha256": strings.Repeat("e", 64), "experiment_id": "exp-tune", "engine_family": "llama-cpp", "model": tdA.Config["model"], "bundle": map[string]any{"bundle_id": tdA.Bundle["bundle_id"]}},
		ConfigA: tdA.Config, ConfigB: tdB.Config, ConfigASHA: shaA, ConfigBSHA: shaB, Bundle: tdA.Bundle, BundleSHA256: bndSHA,
		Slots: []config.TuningComparisonSlot{
			{Block: 1, Side: "a", WorkloadID: "block-01-a", ConfigSHA256: shaA, BundleSHA256: bndSHA},
			{Block: 2, Side: "b", WorkloadID: "block-02-b", ConfigSHA256: shaB, BundleSHA256: bndSHA},
			{Block: 3, Side: "b", WorkloadID: "block-03-b", ConfigSHA256: shaB, BundleSHA256: bndSHA},
			{Block: 4, Side: "a", WorkloadID: "block-04-a", ConfigSHA256: shaA, BundleSHA256: bndSHA},
		},
	}
	if _, err := AnalyzeTuningComparison(frozen, []string{dirA, dirB, dirB, dirA}, TuningCompareOptions{}); err == nil {
		t.Fatal("expected duplicate_tuning_block error")
	}
	if _, err := AnalyzeTuningComparison(frozen, []string{dirA, dirB}, TuningCompareOptions{}); err == nil {
		t.Fatal("expected slot count mismatch error")
	}
	badSched := *frozen
	badSched.Schedule = "abab"
	if _, err := AnalyzeTuningComparison(&badSched, []string{dirA, dirB, dirB, dirA}, TuningCompareOptions{}); err == nil {
		t.Fatal("expected non-ABBA schedule error")
	}
	badOrder := *frozen
	badOrder.Slots = []config.TuningComparisonSlot{frozen.Slots[0], frozen.Slots[1], frozen.Slots[3], frozen.Slots[2]}
	if _, err := AnalyzeTuningComparison(&badOrder, []string{dirA, dirB, dirA, dirB}, TuningCompareOptions{}); err == nil {
		t.Fatal("expected non-sandwich ABAB slot order error")
	}
	blkA, err := extractTuningBlock(frozen.Slots[0], tdA.Config, dirA, tdA)
	blkB, err := extractTuningBlock(frozen.Slots[1], tdB.Config, dirB, tdB)
	if err != nil || blkA == nil || blkB == nil || blkA.summary.ConfigMatch != "exact_sha256" {
		t.Fatalf("extractTuningBlock err=%v blkA=%+v", err, blkA)
	}
	qs := summarizeTuningQuality([]*extractedTuningBlock{blkA, blkB}, DefaultTuningQualityTolerance)
	if qs.Total == nil || *qs.Total == 0 {
		t.Fatalf("summarizeTuningQuality unexpected: %+v", qs)
	}
	res := &TuningComparisonResult{
		SchemaVersion: SchemaVersion, Definition: TuningComparisonDefinition, PlanPath: "plan.json",
		Schedule: config.TuningScheduleABBA, SpeedMetric: "decode_tokens_per_second",
		Blocks: []TuningBlockSummary{blkA.summary, blkB.summary}, Quality: qs, Verdict: tuning.VerdictLeaning,
	}
	m := res.ToMap()
	if asMap(m["plan"])["schedule"] != "abba" || asMap(m["sides"])["a"] == nil || m["verdict"] != tuning.VerdictLeaning {
		t.Fatalf("ToMap unexpected: %#v", m)
	}
}
