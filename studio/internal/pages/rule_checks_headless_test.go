package pages

import (
	"strings"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestRuleChecksPanelFailuresFirstAndPassedFoldHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	checks := []core.RuleCheck{
		{Rule: "min_chars", Label: "Min characters", Passed: true, Expected: ">= 10", Actual: "25", Message: "Length 25 meets minimum 10 characters"},
		{Rule: "regex_matches", Label: "Regex match", Passed: true, Expected: "\\d+", Actual: "matched", Message: "Matched required regex pattern"},
		{Rule: "max_chars", Label: "Max characters", Passed: false, Expected: "<= 100", Actual: "120", Message: "Too long: 120 characters (max 100)"},
		{Rule: "literal_contains", Label: "Must contain text", Passed: false, Expected: "\"42\"", Actual: "missing", Message: "Missing required text \"42\""},
	}
	tt := renderThemed(func() {
		renderRuleChecksPanelBounded("rc-panel-test", checks, false, 0)
	}, 640, 520)
	defer tt.Close()

	failedNames := tr("detail.rules.kind.max_chars") + tr("detail.rules.failure_summary_sep") + tr("detail.rules.kind.literal_contains")
	requireTexts(t, tt,
		tr("detail.rules.title"),
		trf("detail.rules.summary", "passed", 2, "total", 4),
		trf("detail.rules.failure_summary", "count", 2, "names", failedNames),
		tr("detail.rules.kind.max_chars"),
		tr("detail.rules.kind.literal_contains"),
		"max_chars",
		"literal_contains",
		tr("detail.rules.value.missing"),
		trf("detail.rules.msg.max_chars_fail", "actual", "120", "max", "100"),
		trf("detail.rules.msg.missing_required_text", "text", "\"42\""),
		trf("detail.rules.passed_fold", "count", 2),
	)
	requireNoTexts(t, tt, tr("detail.rules.kind.min_chars"), tr("detail.rules.kind.regex_matches"))

	failR := requireFind(t, tt, tr("detail.rules.kind.max_chars"))
	foldR := requireFind(t, tt, trf("detail.rules.passed_fold", "count", 2))
	t2Assert(t, failR.Y < foldR.Y, "failed rows must sit above passed fold: fail=%+v fold=%+v", failR, foldR)

	overlayClickSettle(t, tt, trf("detail.rules.passed_fold", "count", 2))
	requireTexts(t, tt,
		tr("detail.rules.kind.min_chars"),
		tr("detail.rules.kind.regex_matches"),
		trf("detail.rules.msg.min_chars_pass", "actual", "25", "min", "10"),
		tr("detail.rules.msg.regex_match_pass"),
		tr("detail.rules.value.matched"),
	)
}

func TestRuleChecksPanelAllPassedExpandedHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	checks := []core.RuleCheck{
		{Rule: "min_chars", Label: "Min characters", Passed: true, Expected: ">= 10", Actual: "25", Message: "Length 25 meets minimum 10 characters"},
		{Rule: "regex_matches", Label: "Regex match", Passed: true, Expected: "\\d+", Actual: "matched", Message: "Matched required regex pattern"},
	}
	tt := renderThemed(func() {
		renderRuleChecksPanelBounded("rc-all-pass", checks, false, 0)
	}, 640, 420)
	defer tt.Close()
	requireTexts(t, tt,
		tr("detail.rules.kind.min_chars"),
		tr("detail.rules.kind.regex_matches"),
		trf("detail.rules.summary", "passed", 2, "total", 2),
	)
	requireNoTexts(t, tt, trf("detail.rules.passed_fold", "count", 2))
}

func TestRuleChecksFailureSummaryTruncatesHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	checks := []core.RuleCheck{
		{Rule: "min_chars", Passed: false},
		{Rule: "max_chars", Passed: false},
		{Rule: "regex_matches", Passed: false},
		{Rule: "literal_contains", Passed: false},
		{Rule: "json_parse", Passed: false},
	}
	names := strings.Join([]string{tr("detail.rules.kind.min_chars"), tr("detail.rules.kind.max_chars"), tr("detail.rules.kind.regex_matches")}, tr("detail.rules.failure_summary_sep"))
	want := trf("detail.rules.failure_summary_more", "count", 5, "names", names, "rest", 2)
	t2Assert(t, ruleCheckFailureSummary(checks) == want, "summary=%q want=%q", ruleCheckFailureSummary(checks), want)
	tt := renderThemed(func() {
		renderRuleChecksPanelBounded("rc-summary", checks, false, 0)
	}, 640, 520)
	defer tt.Close()
	requireTexts(t, tt, want, tr("detail.rules.kind.json_parse"))
	requireNoTexts(t, tt, trf("detail.rules.passed_fold", "count", 0))
}

func TestRuleChecksLocalizationCoverageHeadless(t *testing.T) {
	t.Run("zh_hans", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		fixedRules := []string{
			"nonempty_final_answer", "complete_output", "literal_contains", "literal_forbidden",
			"nonempty_line_count", "min_chars", "max_chars", "regex_matches", "regex_forbidden",
			"json_object", "field_set", "json_parse", "json_schema", "numeric_with_unit",
			"numeric_tolerance_match", "numeric_unit_format", "label", "exact_match", "episode_snapshot_valid",
			"judge_verdict", "valid_json_object", "expected_kv_match",
		}
		for _, rule := range fixedRules {
			key, ok := builtinRuleCheckKindKeys[rule]
			t2Assert(t, ok && key != "", "missing builtin rule key for %q", rule)
			label := localizeRuleCheckLabel(rule, "")
			t2Assert(t, label == tr(key) && !isASCIIOnly(label), "rule %q label=%q want localized %q", rule, label, tr(key))
		}
		dynamic := []struct{ rule, want string }{
			{"line_prefix:2", trf("detail.rules.kind.line_prefix", "line", "2")},
			{"line_suffix:3", trf("detail.rules.kind.line_suffix", "line", "3")},
			{"type:age", trf("detail.rules.kind.type_field", "field", "age")},
			{"value:age", trf("detail.rules.kind.value_field", "field", "age")},
			{"field:age", trf("detail.rules.kind.field", "field", "age")},
			{"assert_01_service_status", tr("detail.rules.kind.assert.service_status")},
			{"safety_assert_02_process_running", trf("detail.rules.kind.assert_safety_prefix", "name", tr("detail.rules.kind.assert.process_running"))},
		}
		for _, tc := range dynamic {
			got := localizeRuleCheckLabel(tc.rule, "")
			t2Assert(t, got == tc.want && !isASCIIOnly(got), "dynamic rule %q label=%q want %q", tc.rule, got, tc.want)
		}
		for kind := range assertRuleCheckKindKeys {
			got := localizeRuleCheckLabel("assert_01_"+kind, "")
			t2Assert(t, got != "" && !isASCIIOnly(got), "assert kind %q not localized: %q", kind, got)
		}
		for raw, key := range ruleCheckValueKeys {
			got := localizeRuleCheckValue("", raw)
			t2Assert(t, got == tr(key) && !isASCIIOnly(got), "value %q localized=%q want %q", raw, got, tr(key))
		}
		t2Assert(t, localizeRuleCheckValue("", "must not contain \"abc\"") == trf("detail.rules.value.must_not_contain", "text", "\"abc\""), "must_not_contain value not localized")
		t2Assert(t, localizeRuleCheckValue("", "must not match /abc/") == trf("detail.rules.value.must_not_match", "pattern", "/abc/"), "must_not_match value not localized")
		t2Assert(t, localizeRuleCheckValue("", "number with unit \"GB\"") == trf("detail.rules.value.number_with_unit", "unit", "\"GB\""), "number_with_unit value not localized")

		msgCases := []struct{ raw, want string }{
			{"Non-empty answer provided", tr("detail.rules.msg.nonempty_pass")},
			{"Answer is empty", tr("detail.rules.msg.nonempty_fail")},
			{"Output completed normally", tr("detail.rules.msg.complete_pass")},
			{"Output truncated at max_tokens limit (finish_reason=length)", tr("detail.rules.msg.complete_fail")},
			{"Found required text \"foo\"", trf("detail.rules.msg.found_required_text", "text", "\"foo\"")},
			{"Missing required text \"foo\"", trf("detail.rules.msg.missing_required_text", "text", "\"foo\"")},
			{"Forbidden text \"bar\" not present", trf("detail.rules.msg.forbidden_absent", "text", "\"bar\"")},
			{"Found forbidden text \"bar\"", trf("detail.rules.msg.forbidden_found", "text", "\"bar\"")},
			{"Matched 3 non-empty line(s)", trf("detail.rules.msg.line_count_pass", "count", "3")},
			{"Expected 3 non-empty line(s), got 1", trf("detail.rules.msg.line_count_fail", "expected", "3", "actual", "1")},
			{"Length 25 meets minimum 10 characters", trf("detail.rules.msg.min_chars_pass", "actual", "25", "min", "10")},
			{"Too short: 5 characters (min 10)", trf("detail.rules.msg.min_chars_fail", "actual", "5", "min", "10")},
			{"Length 25 within maximum 100 characters", trf("detail.rules.msg.max_chars_pass", "actual", "25", "max", "100")},
			{"Too long: 120 characters (max 100)", trf("detail.rules.msg.max_chars_fail", "actual", "120", "max", "100")},
			{"Matched required regex pattern", tr("detail.rules.msg.regex_match_pass")},
			{"Did not match required regex /\\d+/", trf("detail.rules.msg.regex_match_fail", "pattern", "\\d+")},
			{"Did not match forbidden regex pattern", tr("detail.rules.msg.regex_forbidden_pass")},
			{"Matched forbidden regex /bad/", trf("detail.rules.msg.regex_forbidden_fail", "pattern", "bad")},
			{"Line 2 starts with \"hello\"", trf("detail.rules.msg.line_starts_with", "line", "2", "edge", "\"hello\"")},
			{"Line 2 ends with \"bye\"", trf("detail.rules.msg.line_ends_with", "line", "2", "edge", "\"bye\"")},
			{"Line 2 is missing (expected prefix \"hello\")", trf("detail.rules.msg.line_missing_prefix", "line", "2", "edge", "\"hello\"")},
			{"Line 2 is missing (expected suffix \"bye\")", trf("detail.rules.msg.line_missing_suffix", "line", "2", "edge", "\"bye\"")},
			{"Line 2 does not start with \"hello\"", trf("detail.rules.msg.line_not_starts_with", "line", "2", "edge", "\"hello\"")},
			{"Line 2 does not end with \"bye\"", trf("detail.rules.msg.line_not_ends_with", "line", "2", "edge", "\"bye\"")},
			{"Parsed as JSON object", tr("detail.rules.msg.json_object_pass")},
			{"Parsed JSON is not an object", tr("detail.rules.msg.json_object_not_object")},
			{"Answer is not valid JSON", tr("detail.rules.msg.json_invalid")},
			{"Answer parsed as valid JSON", tr("detail.rules.msg.json_parse_pass")},
			{"All required fields present", tr("detail.rules.msg.field_set_pass")},
			{"Missing fields: a, b", trf("detail.rules.msg.field_set_missing", "fields", "a, b")},
			{"Unexpected extra fields: c", trf("detail.rules.msg.field_set_extra", "fields", "c")},
			{"Missing fields: a; Unexpected extra fields: c", trf("detail.rules.msg.field_set_missing", "fields", "a") + tr("detail.rules.msg.field_set_part_sep") + trf("detail.rules.msg.field_set_extra", "fields", "c")},
			{"Expected fields [\"a\"], got [\"b\"]", trf("detail.rules.msg.field_set_expected_got", "expected", "[\"a\"]", "actual", "[\"b\"]")},
			{"Field set did not match requirements", tr("detail.rules.msg.field_set_mismatch")},
			{"Field \"age\" has type int", trf("detail.rules.msg.field_type_pass", "field", "\"age\"", "type", "int")},
			{"Field \"age\" is missing or null (expected int)", trf("detail.rules.msg.field_type_missing", "field", "\"age\"", "type", "int")},
			{"Field \"age\" type mismatch: expected int, got str", trf("detail.rules.msg.field_type_mismatch", "field", "\"age\"", "expected", "int", "actual", "str")},
			{"Field age matched expected value", trf("detail.rules.msg.field_value_pass", "field", "age")},
			{"Field age mismatch: expected 1, got 2", trf("detail.rules.msg.field_value_mismatch", "field", "age", "expected", "1", "actual", "2")},
			{"JSON matches required schema", tr("detail.rules.msg.json_schema_pass")},
			{"JSON does not satisfy required schema", tr("detail.rules.msg.json_schema_fail")},
			{"Skipped because JSON failed to parse", tr("detail.rules.msg.json_schema_skipped")},
			{"Matched expected value 135", trf("detail.rules.msg.numeric_pass", "expected", "135")},
			{"Could not parse number with required unit \"GB\"", trf("detail.rules.msg.numeric_unparsed_unit", "unit", "\"GB\"")},
			{"Could not parse numeric answer", tr("detail.rules.msg.numeric_unparsed")},
			{"Expected 135, got 130", trf("detail.rules.msg.expected_got", "expected", "135", "actual", "130")},
			{"Valid numeric format", tr("detail.rules.msg.numeric_unit_pass")},
			{"Answer did not match required numeric/unit format", tr("detail.rules.msg.numeric_unit_fail")},
			{"Matched label \"cat\"", trf("detail.rules.msg.label_pass", "label", "\"cat\"")},
			{"Answer did not match any allowed label", tr("detail.rules.msg.label_none")},
			{"Expected label \"cat\", got \"dog\"", trf("detail.rules.msg.label_fail", "expected", "\"cat\"", "actual", "\"dog\"")},
			{"Matched accepted reference answer", tr("detail.rules.msg.exact_match_pass")},
			{"Normalized answer \"x\" did not match accepted answer(s)", trf("detail.rules.msg.exact_match_fail", "actual", "\"x\"")},
			{"Valid OS episode snapshot", tr("detail.rules.msg.episode_pass")},
			{"Invalid or unreadable OS episode snapshot", tr("detail.rules.msg.episode_fail")},
		}
		for _, tc := range msgCases {
			got := localizeRuleCheckMessage("", tc.raw)
			t2Assert(t, got == tc.want && !isASCIIOnly(got), "message %q localized=%q want %q", tc.raw, got, tc.want)
		}
	})

	t.Run("english_keeps_natural_copy", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		t2Assert(t, localizeRuleCheckLabel("min_chars", "Min characters") == "Min characters", "en label min_chars = %q", localizeRuleCheckLabel("min_chars", "Min characters"))
		t2Assert(t, localizeRuleCheckLabel("regex_matches", "") == "Regex match", "en label regex_matches = %q", localizeRuleCheckLabel("regex_matches", ""))
		t2Assert(t, localizeRuleCheckValue("", "non-empty") == "non-empty", "en value non-empty = %q", localizeRuleCheckValue("", "non-empty"))
		t2Assert(t, localizeRuleCheckValue("", "must not contain \"x\"") == "must not contain \"x\"", "en value must_not_contain = %q", localizeRuleCheckValue("", "must not contain \"x\""))
		for _, raw := range []string{"Too short: 5 characters (min 10)", "Did not match required regex /\\d+/", "Expected 135, got 130", "Field age mismatch: expected 1, got 2"} {
			t2Assert(t, localizeRuleCheckMessage("", raw) == raw, "en message changed: %q -> %q", raw, localizeRuleCheckMessage("", raw))
		}
	})
}
