package core

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestDecodeRuleChecksAndLiveAggregateScore(t *testing.T) {

	newChecks := DecodeRuleChecksFromScore(map[string]any{
		"rule_checks": []any{
			map[string]any{
				"rule":     "nonempty_line_count",
				"label":    "Line count",
				"passed":   false,
				"expected": "3",
				"actual":   "2",
				"message":  "expected 3 non-empty lines",
			},
		},
	})
	if len(newChecks) != 1 || newChecks[0].Rule != "nonempty_line_count" || newChecks[0].Label != "Line count" ||
		newChecks[0].Passed || newChecks[0].Expected != "3" || newChecks[0].Actual != "2" || newChecks[0].Message != "expected 3 non-empty lines" {
		t.Fatalf("unexpected decoded new rule_checks: %+v", newChecks)
	}

	legacyChecks := DecodeRuleChecksFromScore(map[string]any{
		"rule_results": []any{
			map[string]any{
				"rule":     "exact_match",
				"passed":   true,
				"expected": "42",
				"observed": "42",
				"reason":   "matched",
			},
		},
	})
	if len(legacyChecks) != 1 || legacyChecks[0].Rule != "exact_match" || legacyChecks[0].Label == "" || !legacyChecks[0].Passed || legacyChecks[0].Actual != "42" || legacyChecks[0].Message == "" {
		t.Fatalf("unexpected decoded legacy rule_results: %+v", legacyChecks)
	}

	if got := DecodeRuleChecksFromScore(map[string]any{"quality_state": "pass"}); got != nil {
		t.Fatalf("expected nil for absent rule_checks, got %+v", got)
	}

	inputs, _ := json.Marshal(map[string]any{
		"documents": map[string]any{
			"selection": map[string]any{"payload": map[string]any{"case_ids": []string{"inst-01"}}},
		},
	})
	agg := newAggregate(inputs)
	agg.eventMap(1, "formal", "request_started", object{
		"utc":        "2026-12-26T04:00:00Z",
		"request_id": "req-1",
		"data":       map[string]any{"case_id": "inst-01", "plan_index": int64(0)},
	})
	agg.eventMap(2, "formal", "request_finished", object{
		"utc":        "2026-12-26T04:00:02Z",
		"request_id": "req-1",
		"data":       map[string]any{"execution_state": "completed", "content": "hello", "t_send_ns": int64(1e9), "t_terminal_ns": int64(3e9)},
	})
	agg.eventMap(3, "scoring", "score", object{
		"utc":        "2026-12-26T04:00:02Z",
		"request_id": "req-1",
		"data": map[string]any{
			"category":      "instruction",
			"quality_state": "fail",
			"rule_checks": []any{
				map[string]any{"rule": "max_chars", "label": "Max length", "passed": false, "expected": "10", "actual": "15", "message": "too long"},
			},
		},
	})
	if len(agg.Progress.Cases) != 1 || len(agg.Progress.Cases[0].RuleChecks) != 1 || agg.Progress.Cases[0].RuleChecks[0].Rule != "max_chars" {
		t.Fatalf("expected CaseProgress.RuleChecks populated, got %+v", agg.Progress.Cases)
	}
}

func TestExtractAndResolveReportRuleChecks(t *testing.T) {

	withChecks := []byte(`{"schema_version":3,"kind":"studio-report.v1","runs":[{"source":{"run_id":"run-1","path":"/tmp/r1"},"requests":[{"case_id":"c1","rule_checks":[{"rule":"json_object","label":"Valid JSON","passed":true,"expected":"true","actual":"true","message":"ok"}]}]}]}`)
	extracted := ExtractReportRuleChecksFromJSON(withChecks)
	if len(extracted["run-1"]["c1"]) != 1 || extracted["run-1"]["c1"][0].Rule != "json_object" || !extracted["run-1"]["c1"][0].Passed {
		t.Fatalf("unexpected extracted report rule_checks: %+v", extracted)
	}

	ws := initTestWorkspace(t)
	repWithChecks := writeStudioReportFixture(t, filepath.Join(ws, "reports", "rep-checks"), "run-checks", "Qwen3-8B", "zh-core", 1, 1, 30.0, 4e9, []map[string]any{
		{
			"case_id": "c1", "category_label": "数学计算", "state": "completed", "quality": "pass", "latency_ms": 120,
			"prompt": "1+1", "response": "2",
			"rule_checks": []map[string]any{
				{"rule": "numeric_match", "label": "数值匹配", "passed": true, "expected": "2", "actual": "2", "message": "ok"},
			},
		},
	})
	repDir := writeStudioReportFixture(t, filepath.Join(ws, "reports", "rep-old"), "run-old", "Qwen3-8B", "zh-core", 1, 1, 30.0, 4e9, nil)
	s := newTestService(t, ws)
	idxChecks, idxErr := s.ReportIndex(repWithChecks)
	if idxErr != nil || idxChecks == nil || len(idxChecks.Runs) != 1 || len(idxChecks.Runs[0].Requests) != 1 {
		t.Fatalf("ReportIndex(repWithChecks): idx=%+v err=%+v", idxChecks, idxErr)
	}
	var gotReqChecks []RuleCheck = idxChecks.Runs[0].Requests[0].RuleChecks
	if len(gotReqChecks) != 1 || gotReqChecks[0].Rule != "numeric_match" || gotReqChecks[0].Label != "数值匹配" || !gotReqChecks[0].Passed {
		t.Fatalf("expected ReportRequest.RuleChecks decoded natively, got %+v", gotReqChecks)
	}
	idxOld, oldErr := s.ReportIndex(repDir)
	if oldErr != nil || idxOld == nil || len(idxOld.Runs[0].Requests[0].RuleChecks) != 0 {
		t.Fatalf("expected old report to decode with empty RuleChecks, got idx=%+v err=%+v", idxOld, oldErr)
	}
	checksOld, apiErr := s.ReportRuleChecks(repDir)
	if apiErr != nil || len(checksOld) != 0 {
		t.Fatalf("expected empty rule checks for old report without events, got checks=%+v err=%+v", checksOld, apiErr)
	}

	repFallback := writeStudioReportFixture(t, filepath.Join(ws, "reports", "rep-fb"), "run-with-events", "Qwen3-8B", "zh-core", 0, 1, 30.0, 4e9, nil)
	runDir := filepath.Join(repFallback, "runs", "run-with-events")
	evLines := "" +
		`{"seq":1,"phase":"formal","event_type":"request_started","request_id":"r1","utc":"2026-12-26T04:00:00Z","data":{"case_id":"math-01"}}` + "\n" +
		`{"seq":2,"phase":"scoring","event_type":"score","request_id":"r1","utc":"2026-12-26T04:00:01Z","data":{"category":"math","quality_state":"fail","rule_results":[{"rule":"numeric_match","passed":false,"expected":"42","observed":"41","reason":"not_matched"}]}}` + "\n"
	mustWriteFile(t, filepath.Join(runDir, "events.jsonl"), []byte(evLines), 0o600)
	checksFB, apiErr := s.ReportRuleChecks(repFallback)
	if apiErr != nil || len(checksFB["run-with-events"]["math-01"]) != 1 || checksFB["run-with-events"]["math-01"][0].Actual != "41" {
		t.Fatalf("expected fallback rule checks from events.jsonl, got checks=%+v err=%+v", checksFB, apiErr)
	}
}

func TestRuleChecksPreserveCaseRulesUnit(t *testing.T) {
	inputs, _ := json.Marshal(map[string]any{
		"documents": map[string]any{
			"selection": map[string]any{"payload": map[string]any{"case_ids": []string{"math-01"}}},
			"bundle": map[string]any{"payload": map[string]any{
				"cases": []any{map[string]any{
					"case_id":  "math-01",
					"category": "math",
					"rules":    map[string]any{"unit": "箱"},
				}},
			}},
		},
	})
	agg := newAggregate(inputs)
	agg.eventMap(1, "formal", "request_started", object{"utc": "2026-12-26T04:00:00Z", "request_id": "req-u", "data": map[string]any{"case_id": "math-01"}})
	agg.eventMap(2, "scoring", "score", object{
		"utc": "2026-12-26T04:00:01Z", "request_id": "req-u",
		"data": map[string]any{
			"category":      "math",
			"quality_state": "fail",
			"rule_results":  []any{map[string]any{"rule": "numeric_with_unit", "passed": false, "expected": "260", "observed": "260"}},
		},
	})
	if len(agg.Progress.Cases) != 1 || len(agg.Progress.Cases[0].RuleChecks) != 1 || agg.Progress.Cases[0].RuleChecks[0].Expected != "260箱" {
		t.Fatalf("live aggregate expected 260箱, got %+v", agg.Progress.Cases)
	}
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "inputs.json"), inputs, 0o600)
	ev := `{"seq":1,"phase":"formal","event_type":"request_started","request_id":"req-u","utc":"2026-12-26T04:00:00Z","data":{"case_id":"math-01"}}` + "\n" +
		`{"seq":2,"phase":"scoring","event_type":"score","request_id":"req-u","utc":"2026-12-26T04:00:01Z","data":{"category":"math","quality_state":"fail","rule_results":[{"rule":"numeric_with_unit","passed":false,"expected":"260","observed":"260"}]}}` + "\n"
	mustWriteFile(t, filepath.Join(dir, "events.jsonl"), []byte(ev), 0o600)
	got := ReadRunRuleChecks(dir)
	if len(got["math-01"]) != 1 || got["math-01"][0].Expected != "260箱" {
		t.Fatalf("ReadRunRuleChecks expected 260箱, got %+v", got)
	}
}
