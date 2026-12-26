package analysis

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/scoring"
)

func TestQualityMetricDefinitionsMatchScorerVersionAndComparisonEligibility(t *testing.T) {
	defs, err := MetricDefinitions()
	if err != nil {
		t.Fatalf("MetricDefinitions: %v", err)
	}
	qCount := 0
	for id, def := range defs {
		if !strings.HasPrefix(id, "Q") {
			continue
		}
		qCount++
		if got := asString(def["definition_version"]); got != scoring.ScorerVersion {
			t.Errorf("metric %s definition_version = %q, want %q", id, got, scoring.ScorerVersion)
		}
	}
	if qCount == 0 {
		t.Fatal("expected quality metrics in metrics.json")
	}

	sha := strings.Repeat("a", 64)
	cases := []map[string]any{{"case_id": "m1", "category": "math"}}
	reqs := []map[string]any{{
		"case_id": "m1", "request_id": "r1", "category": "math",
		"execution_state": "completed", "quality_state": "pass",
		"score": map[string]any{
			"schema_version": SchemaVersion, "category": "math",
			"scorer_id": "math." + scoring.ScorerVersion, "scorer_version": scoring.ScorerVersion, "scorer_sha256": sha,
			"quality_state": "pass", "format_ok": true, "content_ok": true, "json_parse_ok": nil, "schema_ok": nil,
			"rule_results": []map[string]any{}, "field_results": []map[string]any{}, "constraint_results": []map[string]any{},
			"expected_label": nil, "predicted_label": nil, "explanation": "ok", "reason": nil,
		},
		"t_send_ns": int64(0), "t_terminal_ns": int64(1_000_000_000),
		"completion_tokens": int64(20), "token_source": "endpoint.usage", "token_scope": "completion_tokens",
	}}
	findQ01 := func(t *testing.T, items []map[string]any) map[string]any {
		t.Helper()
		for _, item := range items {
			if item["metric_id"] == "Q01" {
				return item
			}
		}
		t.Fatalf("Q01 observation missing from %#v", items)
		return nil
	}

	currentRun := map[string]any{
		"run_id": "run-v3", "trial_id": "t1",
		"definition_versions": map[string]any{"measurement": "phase2.v1", "scoring": scoring.ScorerVersion, "comparison": "phase2.v1"},
	}
	obsCurrent, err := BuildObservations(currentRun, "w1", cases, reqs, nil, true, false)
	if err != nil {
		t.Fatalf("BuildObservations(current): %v", err)
	}
	q01Current := findQ01(t, obsCurrent)
	if q01Current["definition_version"] != scoring.ScorerVersion || q01Current["comparison_eligible"] != true {
		t.Fatalf("current Q01 = %#v, want definition_version=%q comparison_eligible=true", q01Current, scoring.ScorerVersion)
	}
	if lims, _ := q01Current["limitations"].([]string); slices.Contains(lims, "frozen_definition_differs_from_reducer") {
		t.Fatalf("current Q01 unexpectedly flagged version mismatch: %v", lims)
	}

	for _, badVer := range []string{scoring.LegacyVersion, scoring.RevisionVersion, "phase2.v99", ""} {
		mismatchRun := map[string]any{
			"run_id": "run-mismatch", "trial_id": "t1",
			"definition_versions": map[string]any{"measurement": "phase2.v1", "scoring": badVer, "comparison": "phase2.v1"},
		}
		obsBad, err := BuildObservations(mismatchRun, "w1", cases, reqs, nil, true, false)
		if err != nil {
			t.Fatalf("BuildObservations(%q): %v", badVer, err)
		}
		q01Bad := findQ01(t, obsBad)
		lims, _ := q01Bad["limitations"].([]string)
		if q01Bad["comparison_eligible"] != false || !slices.Contains(lims, "frozen_definition_differs_from_reducer") {
			t.Fatalf("mismatched scoring=%q Q01 = %#v, want comparison_eligible=false and frozen_definition_differs_from_reducer", badVer, q01Bad)
		}
	}

	td, err := ReadTrial(filepath.Join("..", "reporting", "testdata", "sealed_run"), ReadTrialOptions{})
	if err != nil {
		t.Fatalf("ReadTrial(sealed_run): %v", err)
	}
	q01Sealed := findQ01(t, asMapSlice(td.Summary["metric_observations"]))
	if q01Sealed["definition_version"] != scoring.ScorerVersion || q01Sealed["comparison_eligible"] != true {
		t.Fatalf("sealed_run Q01 = %#v, want comparison_eligible=true", q01Sealed)
	}
}
