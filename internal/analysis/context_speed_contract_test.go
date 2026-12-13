package analysis

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestContextSpeedSampleReasons(t *testing.T) {
	golden := loadGoldenCSCases(t)
	validSample := asMapSlice(asMap(golden["five_complete"].response["details"])["samples"])[0]
	if got := ContextSpeedSampleReasons(validSample, 65536); len(got) != 0 {
		t.Fatalf("valid sample reasons = %v, want empty", got)
	}
	unexecSample := asMapSlice(asMap(golden["zero_runs"].response["details"])["samples"])[0]
	wantUnexec := []string{
		"request_not_completed", "sealed_run_required", "request_missing",
		"identity_evidence_missing", "token_budget_evidence_missing",
		"request_evidence_missing", "fixed_output_evidence_missing",
		"context_unverified", "actual_input_unknown", "final_timing_missing", "metric_missing",
	}
	if got := ContextSpeedSampleReasons(unexecSample, 65536); !slices.Equal(got, wantUnexec) {
		t.Fatalf("unexec reasons = %v, want %v", got, wantUnexec)
	}
	mut := cloneAny(validSample).(map[string]any)
	asMap(asMap(mut["columns"])["prompt_length"])["value"] = 65281
	rec := asMap(asMap(asMap(mut["proof"])["final_timing"])["record"])
	rec["speculative"], rec["cache_n"], rec["prompt_n"], rec["predicted_n"] = true, 10, 65200, 128
	asMap(asMap(mut["columns"])["decode"])["value"] = nil
	wantMut := []string{
		"context_budget_exceeded", "final_timing_unqualified", "cold_cache_unproven",
		"input_token_mismatch", "fixed_output_not_reached", "metric_missing",
	}
	if got := ContextSpeedSampleReasons(mut, 65536); !slices.Equal(got, wantMut) {
		t.Fatalf("mutated reasons = %v, want %v", got, wantMut)
	}
}

func TestContextSpeedAggregateReasons(t *testing.T) {
	samples := asMapSlice(asMap(loadGoldenCSCases(t)["five_complete"].response["details"])["samples"])
	if got := ContextSpeedAggregateReasons(samples); len(got) != 0 {
		t.Fatalf("valid aggregate reasons = %v, want empty", got)
	}
	if got := ContextSpeedAggregateReasons(nil); !slices.Equal(got, []string{"cohort_mismatch", "aggregate_context_mismatch", "aggregate_prompt_length_mismatch"}) {
		t.Fatalf("empty aggregate reasons = %v", got)
	}
	sList := asMapSlice(cloneAny(samples))
	asMap(sList[0]["measurement"])["valid"] = false
	asMap(sList[1]["measurement"])["cohort_sha256"] = strings.Repeat("b", 64)
	asMap(asMap(sList[2]["columns"])["context"])["value"] = 131072
	asMap(asMap(sList[3]["columns"])["prompt_length"])["value"] = 1001
	want := []string{"five_valid_samples_required", "cohort_mismatch", "aggregate_context_mismatch", "aggregate_prompt_length_mismatch"}
	if got := ContextSpeedAggregateReasons(sList); !slices.Equal(got, want) {
		t.Fatalf("mutated aggregate reasons = %v, want %v", got, want)
	}
	asMap(sList[4]["measurement"])["cohort_sha256"] = nil
	want[1] = "cohort_unknown"
	if got := ContextSpeedAggregateReasons(sList); !slices.Equal(got, want) {
		t.Fatalf("null cohort reasons = %v, want %v", got, want)
	}
}

func TestContextSpeedGoldenContractResponses(t *testing.T) {
	cases := loadGoldenCSCaseList(t)
	if len(cases) < 20 {
		t.Fatalf("expected >= 20 golden cases, got %d", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateContextSpeedResponse(tc.response, tc.exitCode)
			if tc.valid && err != nil {
				t.Fatalf("expected valid, got: %v", err)
			}
			if !tc.valid {
				var ce *ContractError
				if !errors.As(err, &ce) {
					t.Fatalf("expected *ContractError, got %T: %v", err, err)
				}
			}
		})
	}
}
