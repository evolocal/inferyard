package analysis

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/contracts/schemas"
	"inferyard/internal/contracts/timing"
)

func sampleFixture(idx int, sha string, valid bool) SpeedSample {
	ctx, prompt, zero, outTok := int64(65536), int64(64000), int64(0), int64(ContextSpeedFixedOutputTokens)
	tm, pf, dec := 12.5+float64(idx), 5120.0, 48.0+float64(idx)
	pms, dms := tm*1000.0, 256.0/dec*1000.0
	reqID, stopR, cohort, mSHA := "req-00"+string(rune('1'+idx)), "plan_finished", sha, sha
	ref := SpeedRef{Path: "runs/r/file.json", SHA256: sha}
	s := SpeedSample{
		TrialID: "trial-0" + string(rune('1'+idx)), RepeatIndex: idx, CaseID: "context-speed-64k",
		Run:       &SpeedRunRef{Path: "runs/r", RunID: "run-0" + string(rune('1'+idx)), Inputs: ref, ManifestSHA256: &mSHA, Integrity: "sealed"},
		RequestID: &reqID, ExecutionState: "completed",
		StopReason: speedVal(&stopR, "", []SpeedRef{ref}),
		Columns: SpeedColumns{
			Context:      speedVal(&ctx, "", []SpeedRef{ref}),
			PromptLength: speedVal(&prompt, "", []SpeedRef{ref}),
			Time:         speedVal(&tm, "", []SpeedRef{ref}),
			Prefill:      speedVal(&pf, "", []SpeedRef{ref}),
			Decode:       speedVal(&dec, "", []SpeedRef{ref}),
		},
		Proof: SpeedProof{
			Identity: []SpeedRef{ref}, TokenBudget: &ref, Request: &ref, FixedOutput: []SpeedRef{ref},
			FinalTiming: &struct {
				File     SpeedRef    `json:"file"`
				EventSeq int64       `json:"event_seq"`
				Record   SpeedTiming `json:"record"`
			}{File: ref, EventSeq: 4, Record: SpeedTiming{
				Definition: timing.Definition, Final: true, Speculative: false,
				CacheN: &zero, PromptN: &prompt, PredictedN: &outTok, PromptMS: &pms, PredictedMS: &dms,
			}},
		},
	}
	s.Measurement.Valid, s.Measurement.Reasons, s.Measurement.CohortSHA256 = valid, []string{}, &cohort
	return s
}

func validateContextSpeedSchema(t *testing.T, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal context_speed_result: %v", err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("unmarshal context_speed_result: %v", err)
	}
	sch, err := schemas.Compile("context_speed_result")
	if err != nil {
		t.Fatalf("compile context_speed_result schema: %v", err)
	}
	if err := sch.Validate(generic); err != nil {
		t.Fatalf("context_speed_result schema validation failed: %v\nJSON: %s", err, raw)
	}
}

func TestContextSpeedReasonsSchemaAndNullPreservation(t *testing.T) {
	sha := strings.Repeat("a", 64)
	valid := sampleFixture(0, sha, true)
	if got := speedSampleReasons(valid, 65536); len(got) != 0 {
		t.Fatalf("valid sample reasons = %v, want empty", got)
	}

	// Unexecuted sample preserves explicit nulls and reports expected reasons.
	unexec := emptyContextSpeedSample(map[string]any{"trial_id": "trial-01", "repeat_index": int64(0), "case_order": []string{"context-speed-64k"}})
	if unexec.Columns.Time.Value != nil || unexec.Columns.Prefill.Value != nil || unexec.Columns.Decode.Value != nil || unexec.Run != nil {
		t.Fatalf("unexecuted sample must keep nil values: %+v", unexec)
	}
	gotUnexec := speedSampleReasons(unexec, 65536)
	for _, want := range []string{"request_not_completed", "sealed_run_required", "final_timing_missing", "metric_missing"} {
		if !slices.Contains(gotUnexec, want) {
			t.Fatalf("missing reason %q in %v", want, gotUnexec)
		}
	}

	// Mutated sample catches budget, speculative, cache, input, output, metric issues.
	badPrompt, badCache, badOut := int64(65281), int64(8), int64(128)
	mut := sampleFixture(0, sha, true)
	mut.Columns.PromptLength.Value, mut.Columns.Decode.Value = &badPrompt, nil
	mut.Proof.FinalTiming.Record.Speculative = true
	mut.Proof.FinalTiming.Record.CacheN, mut.Proof.FinalTiming.Record.PredictedN = &badCache, &badOut
	wantMut := []string{"context_budget_exceeded", "final_timing_unqualified", "cold_cache_unproven", "input_token_mismatch", "fixed_output_not_reached", "metric_missing"}
	if got := speedSampleReasons(mut, 65536); !slices.Equal(got, wantMut) {
		t.Fatalf("mutated reasons = %v, want %v", got, wantMut)
	}

	// Aggregate reasons + schema validation of complete readable result & incomplete result with summary=null & error document.
	samples := make([]SpeedSample, ContextSpeedSampleCount)
	for i := range samples {
		samples[i] = sampleFixture(i, sha, true)
	}
	if got := speedAggregateReasons(samples); len(got) != 0 {
		t.Fatalf("valid aggregate reasons = %v", got)
	}
	ref := SpeedRef{Path: "frozen-plan/plan.json", SHA256: sha}
	stopR := "plan_finished"
	res := &ContextSpeedResult{
		SchemaVersion: SchemaVersion, Kind: ContextSpeedResultKind, ReadState: "readable", Profile: ContextSpeedProfile,
		Source:  SpeedSource{BatchMetadata: ref, Plan: ref, Config: ref, Bundle: ref, PlanSHA256: sha, ExperimentID: "exp-cs", WorkloadID: "wl-cs"},
		Samples: samples, Summary: buildSpeedSummary(samples),
		Measurement: SpeedMeasurement{Status: "complete", ValidCount: 5, Reasons: []string{}},
	}
	res.Metadata.Model.DisplayName, res.Metadata.Model.TemplateSHA256 = "qwen", sha
	res.Metadata.Engine.Adapter, res.Metadata.Engine.Release, res.Metadata.Engine.BinarySHA256 = "prism_llama_server_v1", "b1", sha
	res.Metadata.Bundle.BundleID, res.Metadata.Bundle.Version, res.Metadata.SelectedContextTokens = ContextSpeedBundleID, ContextSpeedBundleVersion, 65536
	res.Execution.Counts.Planned, res.Execution.Counts.Completed = 5, 5
	res.Execution.StopReason = speedVal(&stopR, "", []SpeedRef{ref})
	validateContextSpeedSchema(t, res)

	// Partial/incomplete result: summary MUST serialize as explicit null, not omitted or zeroed.
	res.Samples[4] = unexec
	res.Samples[4].TrialID, res.Samples[4].RepeatIndex = "trial-05", 4
	res.Samples[4].Measurement.Reasons = speedSampleReasons(unexec, 65536)
	res.Measurement = SpeedMeasurement{Status: "incomplete", ValidCount: 4, Reasons: speedAggregateReasons(res.Samples)}
	res.Execution.Counts.Completed, res.Execution.Counts.NotExecuted = 4, 1
	res.Summary = nil
	validateContextSpeedSchema(t, res)

	// Error document + ExecuteContextSpeed on invalid dir validates against schema.
	exec, err := ExecuteContextSpeed(context.Background(), t.TempDir())
	if err != nil || exec.ExitCode != 4 || exec.Status != "error" {
		t.Fatalf("ExecuteContextSpeed missing dir = %+v err=%v", exec, err)
	}
	validateContextSpeedSchema(t, exec.Details)
	if typed, err := exec.TypedResult(); err != nil || typed.ReadError == nil || typed.ReadError.Code != "context_speed_evidence_invalid" {
		t.Fatalf("TypedResult = %+v err=%v", typed, err)
	}

	// Cohort determinism across CPU/Metal/CUDA and unknown-field rejection.
	envBase := map[string]any{
		"platform": "Darwin", "architecture": "arm64", "kernel": "24", "cpu_model": "M3",
		"logical_cpus": int64(8), "memory_total_bytes": int64(16e9),
		"gpu": map[string]any{"backend": "metal", "devices": []any{map[string]any{"name": "M3", "metal_supported": true}}},
	}
	cfg := map[string]any{"device": "mac", "model": map[string]any{"local_path": "/m", "template_sha256": sha},
		"engine":     map[string]any{"adapter": "llama-cpp", "release": "r", "binary_sha256": sha, "backend": "metal", "startup_args": []string{}},
		"conditions": map[string]any{"context_size": int64(65536)}, "generation": map[string]any{"max_tokens": int64(256)}}
	tok := map[string]any{"actual_input_tokens": int64(64000), "template_prompt_sha256": sha}
	if d := contextSpeedCohort(cfg, envBase, tok); !IsHex(d, 64) {
		t.Fatalf("expected 64-hex cohort digest, got %q", d)
	}
	envBase["cpu_model"] = "unknown"
	if d := contextSpeedCohort(cfg, envBase, tok); d != "" {
		t.Fatalf("expected empty cohort on unknown cpu_model, got %q", d)
	}
}
