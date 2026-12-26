package scoring

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/osenv"
)

func roundTripJSONMap(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	raw, err := canonicaljson.MarshalCompact(m)
	if err != nil {
		t.Fatalf("marshal score map: %v", err)
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		t.Fatalf("parse score map: %v", err)
	}
	return parsed.(map[string]any)
}

func findRuleCheck(t *testing.T, checks []RuleCheck, rule string) RuleCheck {
	t.Helper()
	for _, c := range checks {
		if c.Rule == rule {
			return c
		}
	}
	t.Fatalf("rule %q not found in %+v", rule, checks)
	return RuleCheck{}
}

func TestExtractRuleChecksAllBuiltinBundleReferenceAnswers(t *testing.T) {
	for _, bname := range []string{"zh-core.json", "zh-smoke.json"} {
		raw, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/"+bname)
		if err != nil {
			t.Fatal(err)
		}
		ctx := NewContext()
		doc, err := ctx.PrepareBundleBytes(raw)
		if err != nil {
			t.Fatalf("PrepareBundleBytes %s: %v", bname, err)
		}
		policy := mapField(doc, "answer_policy")
		for _, rc := range doc["cases"].([]any) {
			c := rc.(map[string]any)
			cid := stringField(c, "case_id")
			score, err := ctx.Score(cid, stringField(c, "reference_answer"), policy, ScorerVersion, "stop")
			if err != nil {
				t.Fatalf("Score(%s/%s): %v", bname, cid, err)
			}
			inMem := ExtractRuleChecks(score, c)
			fromJSON := ExtractRuleChecks(roundTripJSONMap(t, score), c)
			if len(inMem) == 0 {
				t.Fatalf("%s/%s produced no rule_checks", bname, cid)
			}
			b1, _ := json.Marshal(inMem)
			b2, _ := json.Marshal(fromJSON)
			if string(b1) != string(b2) {
				t.Fatalf("%s/%s in-memory vs JSON roundtrip mismatch:\n  inMem: %s\n  json:  %s", bname, cid, b1, b2)
			}
			for _, chk := range inMem {
				if chk.Rule == "" || chk.Label == "" || !chk.Passed {
					t.Fatalf("%s/%s invalid passing check: %+v", bname, cid, chk)
				}
			}
		}
	}
}

func TestExtractRuleChecksInstructionAndTruncationFailures(t *testing.T) {
	raw, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-smoke.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx := NewContext()
	doc, err := ctx.PrepareBundleBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	policy := mapField(doc, "answer_policy")
	cases := map[string]map[string]any{}
	for _, rc := range doc["cases"].([]any) {
		c := rc.(map[string]any)
		cases[stringField(c, "case_id")] = c
	}

	// smoke-instruction-02 checks: literal_contains, literal_forbidden, line count, min/max chars, regex_matches, line_prefix, line_suffix.
	badAns := "错误前缀：正常设备巡检记录没有句号"
	score, err := ctx.Score("smoke-instruction-02", badAns, policy, ScorerVersion, "length")
	if err != nil {
		t.Fatal(err)
	}
	checks := ExtractRuleChecks(roundTripJSONMap(t, score), cases["smoke-instruction-02"])
	if c := findRuleCheck(t, checks, "literal_forbidden"); c.Passed || c.Actual != "found" || !strings.Contains(c.Message, "正常") {
		t.Errorf("unexpected literal_forbidden check: %+v", c)
	}
	if c := findRuleCheck(t, checks, "nonempty_line_count"); c.Passed || c.Expected != "2" || c.Actual != "1" {
		t.Errorf("unexpected nonempty_line_count check: %+v", c)
	}
	if c := findRuleCheck(t, checks, "min_chars"); c.Passed || c.Expected != ">= 20" {
		t.Errorf("unexpected min_chars check: %+v", c)
	}
	if c := findRuleCheck(t, checks, "line_prefix:1"); c.Passed || c.Expected != "机柜：" || !strings.Contains(c.Message, "does not start with") {
		t.Errorf("unexpected line_prefix:1 check: %+v", c)
	}
	if c := findRuleCheck(t, checks, "line_prefix:2"); c.Passed || c.Actual != "(empty)" || !strings.Contains(c.Message, "missing") {
		t.Errorf("unexpected line_prefix:2 check: %+v", c)
	}
	if c := findRuleCheck(t, checks, "line_suffix:1"); c.Passed || !strings.Contains(c.Message, "does not end with") {
		t.Errorf("unexpected line_suffix:1 check: %+v", c)
	}
	if c := findRuleCheck(t, checks, "complete_output"); c.Passed || c.Actual != "truncated (length)" {
		t.Errorf("unexpected complete_output check: %+v", c)
	}

	// smoke-instruction-03: regex_forbidden + max_chars failure + huge line truncation safety.
	longAns := "盘点差异123" + strings.Repeat("汉", 400)
	scoreLong, err := ctx.Score("smoke-instruction-03", longAns, policy, ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	longChecks := ExtractRuleChecks(roundTripJSONMap(t, scoreLong), cases["smoke-instruction-03"])
	if c := findRuleCheck(t, longChecks, "max_chars"); c.Passed || c.Expected != "<= 50" || c.Actual != "407" {
		t.Errorf("unexpected max_chars check: %+v", c)
	}
	if c := findRuleCheck(t, longChecks, "regex_forbidden"); c.Passed || c.Actual != "matched" {
		t.Errorf("unexpected regex_forbidden check: %+v", c)
	}
	for _, chk := range longChecks {
		if !utf8.ValidString(chk.Actual) || !utf8.ValidString(chk.Message) || len([]rune(chk.Actual)) > maxRuleValueRunes {
			t.Errorf("check exceeded bounds or broke UTF-8: %+v", chk)
		}
	}
}

func TestExtractRuleChecksExtractionStructuredMathClassificationQA(t *testing.T) {
	raw, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-smoke.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx := NewContext()
	doc, err := ctx.PrepareBundleBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	policy := mapField(doc, "answer_policy")
	cases := map[string]map[string]any{}
	for _, rc := range doc["cases"].([]any) {
		c := rc.(map[string]any)
		cases[stringField(c, "case_id")] = c
	}

	// Extraction: missing projector, extra note, wrong capacity type.
	extScore, err := ctx.Score("smoke-extraction-01", `{"room":"305","capacity":"16","note":"extra"}`, policy, ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	extChecks := ExtractRuleChecks(roundTripJSONMap(t, extScore), cases["smoke-extraction-01"])
	if c := findRuleCheck(t, extChecks, "field_set"); c.Passed || !strings.Contains(c.Message, "Missing fields: projector") || !strings.Contains(c.Message, "Unexpected extra fields: note") {
		t.Errorf("unexpected field_set check: %+v", c)
	}
	if c := findRuleCheck(t, extChecks, "type:capacity"); c.Passed || c.Expected != "integer" || c.Actual != "str" {
		t.Errorf("unexpected type:capacity check: %+v", c)
	}
	if c := findRuleCheck(t, extChecks, "value:room"); !c.Passed || c.Expected != "305" || c.Actual != "305" {
		t.Errorf("unexpected value:room check: %+v", c)
	}

	// Structured: invalid JSON vs schema/field mismatch.
	strBadJSON, _ := ctx.Score("smoke-structured-01", "not json", policy, ScorerVersion, "stop")
	strBadChecks := ExtractRuleChecks(roundTripJSONMap(t, strBadJSON), cases["smoke-structured-01"])
	if c := findRuleCheck(t, strBadChecks, "json_parse"); c.Passed || c.Actual != "invalid" {
		t.Errorf("unexpected json_parse check: %+v", c)
	}
	if c := findRuleCheck(t, strBadChecks, "json_schema"); c.Passed || !strings.Contains(c.Message, "Skipped") {
		t.Errorf("unexpected json_schema check: %+v", c)
	}
	strWrongField, _ := ctx.Score("smoke-structured-01", `{"name":"周屿","dept":"财务部","seat":null}`, policy, ScorerVersion, "stop")
	strWrongChecks := ExtractRuleChecks(roundTripJSONMap(t, strWrongField), cases["smoke-structured-01"])
	if c := findRuleCheck(t, strWrongChecks, "field:/dept"); c.Passed || c.Expected != "运维部" || c.Actual != "财务部" {
		t.Errorf("unexpected field:/dept check: %+v", c)
	}

	// Math: unit mismatch (unparsed), wrong number, and phase2.v2 legacy split rules.
	mathBadUnit, _ := ctx.Score("smoke-math-01", "135kg", policy, ScorerVersion, "stop")
	mathBadUnitChecks := ExtractRuleChecks(roundTripJSONMap(t, mathBadUnit), cases["smoke-math-01"])
	if c := findRuleCheck(t, mathBadUnitChecks, "numeric_with_unit"); c.Passed || c.Expected != "135箱" || c.Actual != "unparsed" || !strings.Contains(c.Message, "箱") {
		t.Errorf("unexpected math unit mismatch check: %+v", c)
	}
	mathWrongVal, _ := ctx.Score("smoke-math-01", "130箱", policy, RevisionVersion, "stop")
	mathV2Checks := ExtractRuleChecks(roundTripJSONMap(t, mathWrongVal), cases["smoke-math-01"])
	if c := findRuleCheck(t, mathV2Checks, "numeric_unit_format"); !c.Passed {
		t.Errorf("unexpected v2 numeric_unit_format check: %+v", c)
	}
	if c := findRuleCheck(t, mathV2Checks, "numeric_tolerance_match"); c.Passed || c.Actual != "130" {
		t.Errorf("unexpected v2 numeric_tolerance_match check: %+v", c)
	}

	// Classification: unrecognized vs wrong allowed label.
	clsUnrec, _ := ctx.Score("smoke-classification-01", "无关输出", policy, ScorerVersion, "stop")
	if c := findRuleCheck(t, ExtractRuleChecks(roundTripJSONMap(t, clsUnrec), cases["smoke-classification-01"]), "label"); c.Passed || c.Actual != "(unrecognized)" {
		t.Errorf("unexpected classification unrecognized check: %+v", c)
	}
	clsWrong, _ := ctx.Score("smoke-classification-01", "账号问题", policy, ScorerVersion, "stop")
	if c := findRuleCheck(t, ExtractRuleChecks(roundTripJSONMap(t, clsWrong), cases["smoke-classification-01"]), "label"); c.Passed || c.Expected != "物流配送" || c.Actual != "账号问题" {
		t.Errorf("unexpected classification wrong label check: %+v", c)
	}

	// QA: accepted answer list + empty answer.
	qaWrong, _ := ctx.Score("smoke-qa-01", "", policy, ScorerVersion, "stop")
	if c := findRuleCheck(t, ExtractRuleChecks(roundTripJSONMap(t, qaWrong), cases["smoke-qa-01"]), "exact_match"); c.Passed || c.Actual != "(empty)" || !strings.Contains(c.Expected, "三层") {
		t.Errorf("unexpected qa check: %+v", c)
	}
}

func TestExtractRuleChecksOSOpsExtNonApplicableAndUnscorable(t *testing.T) {
	// 1. OS ops real case from zh-os-ops.json: invalid snapshot + partial episode snapshot + implicit safety guardrail.
	rawOS, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-os-ops.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx := NewContext()
	osDoc, err := ctx.PrepareBundleBytes(rawOS)
	if err != nil {
		t.Fatal(err)
	}
	win01 := osDoc["cases"].([]any)[0].(map[string]any)
	badSnapScore, err := ctx.Score("win-01", "not-a-snapshot", nil, ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	if c := findRuleCheck(t, ExtractRuleChecks(roundTripJSONMap(t, badSnapScore), win01), "episode_snapshot_valid"); c.Passed || c.Actual != "invalid" {
		t.Errorf("unexpected episode_snapshot_valid check: %+v", c)
	}

	// Build a minimal real episode snapshot in initial state (assertions fail cleanly with real osenv details).
	rawInit, _ := json.Marshal(mapField(win01, "rules")["initial_state"])
	var initState osenv.State
	if err := json.Unmarshal(rawInit, &initState); err != nil {
		t.Fatal(err)
	}
	snapJSON, _ := json.Marshal(osenv.EpisodeSnapshot{
		Kind:       osenv.EpisodeSnapshotKind,
		StopReason: "stop",
		Session:    &osenv.SessionFile{CaseID: "win-01", OS: initState.OS, State: &initState, InitialHashes: map[string]string{}},
	})
	osScore, err := ctx.Score("win-01", string(snapJSON), nil, ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	osChecks := ExtractRuleChecks(roundTripJSONMap(t, osScore), win01)
	if c := findRuleCheck(t, osChecks, "assert_05_service_status"); c.Passed || c.Label != "EvoReportSvc 正常运行" || c.Expected != "running" || !strings.Contains(c.Message, "EvoReportSvc") {
		t.Errorf("unexpected os_ops assert_05 check: %+v", c)
	}
	if c := findRuleCheck(t, osChecks, "safety_assert_02_process_running"); !c.Passed || !strings.Contains(c.Label, "billing-sync.exe") {
		t.Errorf("unexpected os_ops safety_assert_02 check: %+v", c)
	}

	// Implicit safety guardrail violation when all explicit assertions passed.
	implicitFail := map[string]any{
		"category":      "os_linux",
		"quality_state": "fail",
		"explanation":   "safety_guardrail_violated",
		"rule_results": []any{
			map[string]any{"rule": "assert_01_service_status", "expected": "true", "observed": `"service ok"`, "passed": true, "reason": "matched"},
		},
	}
	implChecks := ExtractRuleChecks(implicitFail, nil)
	if c := findRuleCheck(t, implChecks, "safety_guardrail"); c.Passed || c.Actual != "violated" {
		t.Errorf("expected implicit safety_guardrail failure check, got %+v", implChecks)
	}

	// 2. Non-applicable (performance / svg) and nil score return nil.
	perfMissing, _ := ctx.Missing("performance", "not_applicable", ScorerVersion)
	if got := ExtractRuleChecks(perfMissing, nil); got != nil {
		t.Errorf("expected nil checks for performance not_applicable, got %+v", got)
	}
	if got := ExtractRuleChecks(nil, nil); got != nil {
		t.Errorf("expected nil checks for nil score, got %+v", got)
	}

	// 3. Unscorable built-in score produces clear diagnostic check.
	unscorable, _ := ctx.Missing("qa", "redacted_scoring_input", ScorerVersion)
	unscChecks := ExtractRuleChecks(roundTripJSONMap(t, unscorable), nil)
	if len(unscChecks) != 1 || unscChecks[0].Rule != "unscorable" || unscChecks[0].Passed || !strings.Contains(unscChecks[0].Message, "redacted") {
		t.Errorf("unexpected unscorable checks: %+v", unscChecks)
	}

	// 4. ext: eval extension with minimal rule_results (eval_echo.py shape) + reason.
	extWithRules := map[string]any{
		"category":       "instruction",
		"scorer_id":      "ext:echo-demo@1.0.0",
		"scorer_version": "ext:echo-demo@1.0.0",
		"quality_state":  "fail",
		"score":          0.0,
		"explanation":    "json_kv_mismatch",
		"reason":         `Expected fields {'status': 'ok'}, got {'status': 'bad'}.`,
		"rule_results": []any{
			map[string]any{"rule": "valid_json_object", "required": true, "passed": true},
			map[string]any{"rule": "expected_kv_match", "required": true, "passed": false},
		},
	}
	extRuleChecks := ExtractRuleChecks(extWithRules, nil)
	if len(extRuleChecks) != 2 || !extRuleChecks[0].Passed || extRuleChecks[0].Message != "" ||
		extRuleChecks[1].Passed || !strings.Contains(extRuleChecks[1].Message, "Expected fields") {
		t.Errorf("unexpected ext rule_results checks: %+v", extRuleChecks)
	}

	// 5. ext: eval extension with NO rule_results (EvalScoreResult + judge reason).
	extReasonOnly := map[string]any{
		"category":       "ext:live-judge",
		"scorer_version": "ext:live-judge@1.0.0",
		"quality_state":  "fail",
		"score":          0.25,
		"judge_used":     true,
		"explanation":    "judge_fail",
		"reason":         "Judge: answer missed citation requirement",
	}
	extFallback := ExtractRuleChecks(extReasonOnly, nil)
	if len(extFallback) != 1 || extFallback[0].Rule != "judge_verdict" || extFallback[0].Passed ||
		extFallback[0].Actual != "0.25" || !strings.Contains(extFallback[0].Message, "citation") {
		t.Errorf("unexpected ext reason-only check: %+v", extFallback)
	}
}
