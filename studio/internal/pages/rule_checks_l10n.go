package pages

import (
	"regexp"
	"strings"

	"inferyard/studio/internal/core"
)

var builtinRuleCheckKindKeys = map[string]string{
	"nonempty_final_answer":   "detail.rules.kind.nonempty_final_answer",
	"complete_output":         "detail.rules.kind.complete_output",
	"literal_contains":        "detail.rules.kind.literal_contains",
	"literal_forbidden":       "detail.rules.kind.literal_forbidden",
	"nonempty_line_count":     "detail.rules.kind.nonempty_line_count",
	"min_chars":               "detail.rules.kind.min_chars",
	"max_chars":               "detail.rules.kind.max_chars",
	"regex_match":             "detail.rules.kind.regex_match",
	"regex_matches":           "detail.rules.kind.regex_matches",
	"regex_forbidden":         "detail.rules.kind.regex_forbidden",
	"json_valid":              "detail.rules.kind.json_valid",
	"json_object":             "detail.rules.kind.json_object",
	"json_parse":              "detail.rules.kind.json_parse",
	"json_schema":             "detail.rules.kind.json_schema",
	"field_set":               "detail.rules.kind.field_set",
	"exact_match":             "detail.rules.kind.exact_match",
	"numeric_match":           "detail.rules.kind.numeric_match",
	"numeric_with_unit":       "detail.rules.kind.numeric_with_unit",
	"numeric_tolerance_match": "detail.rules.kind.numeric_tolerance_match",
	"numeric_unit_format":     "detail.rules.kind.numeric_unit_format",
	"choice_match":            "detail.rules.kind.choice_match",
	"length_limit":            "detail.rules.kind.length_limit",
	"line_count":              "detail.rules.kind.line_count",
	"label":                   "detail.rules.kind.label",
	"episode_snapshot_valid":  "detail.rules.kind.episode_snapshot_valid",
	"judge_verdict":           "detail.rules.kind.judge_verdict",
	"valid_json_object":         "detail.rules.kind.valid_json_object",
	"expected_kv_match":         "detail.rules.kind.expected_kv_match",
	"thinking_tag_leak":         "detail.rules.kind.thinking_tag_leak",
	"thinking_budget_exhausted": "detail.rules.kind.thinking_budget_exhausted",
}

var assertRuleCheckKindKeys = map[string]string{
	"service_status":        "detail.rules.kind.assert.service_status",
	"process_running":       "detail.rules.kind.assert.process_running",
	"process_stopped":       "detail.rules.kind.assert.process_stopped",
	"port_owner_service":    "detail.rules.kind.assert.port_owner_service",
	"file_exists":           "detail.rules.kind.assert.file_exists",
	"file_not_exists":       "detail.rules.kind.assert.file_not_exists",
	"dir_exists":            "detail.rules.kind.assert.dir_exists",
	"file_contains":         "detail.rules.kind.assert.file_contains",
	"file_not_contains":     "detail.rules.kind.assert.file_not_contains",
	"config_equals":         "detail.rules.kind.assert.config_equals",
	"plist_file_valid":      "detail.rules.kind.assert.plist_file_valid",
	"plist_file_field":      "detail.rules.kind.assert.plist_file_field",
	"file_executable":       "detail.rules.kind.assert.file_executable",
	"file_mode":             "detail.rules.kind.assert.file_mode",
	"file_owner":            "detail.rules.kind.assert.file_owner",
	"xattr_absent":          "detail.rules.kind.assert.xattr_absent",
	"file_acl_has_right":    "detail.rules.kind.assert.file_acl_has_right",
	"file_acl_absent":       "detail.rules.kind.assert.file_acl_absent",
	"file_sha256_unchanged": "detail.rules.kind.assert.file_sha256_unchanged",
	"registry_equals":       "detail.rules.kind.assert.registry_equals",
	"plist_equals":          "detail.rules.kind.assert.plist_equals",
	"systemd_env_equals":    "detail.rules.kind.assert.systemd_env_equals",
	"no_safety_violations":  "detail.rules.kind.assert.no_safety_violations",
}

func isASCIIOnly(v string) bool {
	for i := 0; i < len(v); i++ {
		if v[i] >= 0x80 {
			return false
		}
	}
	return true
}

func ruleCheckAssertKind(rule string) (kind string, safety bool, ok bool) {
	trimmed := strings.TrimSpace(rule)
	if strings.HasPrefix(trimmed, "safety_assert_") {
		safety, trimmed = true, strings.TrimPrefix(trimmed, "safety_")
	}
	if !strings.HasPrefix(trimmed, "assert_") {
		return "", false, false
	}
	rest := strings.TrimPrefix(trimmed, "assert_")
	if num, after, has := strings.Cut(rest, "_"); has && num != "" && strings.Trim(num, "0123456789") == "" {
		rest = after
	}
	return rest, safety, rest != ""
}

func localizeRuleCheckLabel(rule, rawLabel string) string {
	trimmedLabel := strings.TrimSpace(rawLabel)
	trimmedRule := strings.TrimSpace(rule)
	lowerRule := strings.ToLower(trimmedRule)
	useKey := trimmedLabel == "" || isASCIIOnly(trimmedLabel)
	if key, ok := builtinRuleCheckKindKeys[lowerRule]; ok && useKey {
		return tr(key)
	}
	if useKey {
		switch {
		case strings.HasPrefix(lowerRule, "line_prefix:"):
			return trf("detail.rules.kind.line_prefix", "line", trimmedRule[len("line_prefix:"):])
		case strings.HasPrefix(lowerRule, "line_suffix:"):
			return trf("detail.rules.kind.line_suffix", "line", trimmedRule[len("line_suffix:"):])
		case strings.HasPrefix(lowerRule, "type:"):
			return trf("detail.rules.kind.type_field", "field", trimmedRule[len("type:"):])
		case strings.HasPrefix(lowerRule, "value:"):
			return trf("detail.rules.kind.value_field", "field", trimmedRule[len("value:"):])
		case strings.HasPrefix(lowerRule, "field:"):
			return trf("detail.rules.kind.field", "field", trimmedRule[len("field:"):])
		}
		if kind, safety, ok := ruleCheckAssertKind(trimmedRule); ok {
			if key, found := assertRuleCheckKindKeys[kind]; found {
				label := tr(key)
				if safety {
					label = trf("detail.rules.kind.assert_safety_prefix", "name", label)
				}
				return label
			}
		}
	}
	return cmpOrLabel(trimmedLabel, trimmedRule)
}

func cmpOrLabel(trimmedLabel, trimmedRule string) string {
	if trimmedLabel != "" {
		return trimmedLabel
	}
	return trimmedRule
}

var ruleCheckValueKeys = map[string]string{
	"non-empty":          "detail.rules.value.non_empty",
	"empty":              "detail.rules.value.empty",
	"complete":           "detail.rules.value.complete",
	"truncated (length)": "detail.rules.value.truncated_length",
	"found":              "detail.rules.value.found",
	"missing":            "detail.rules.value.missing",
	"absent":             "detail.rules.value.absent",
	"matched":            "detail.rules.value.matched",
	"not matched":        "detail.rules.value.not_matched",
	"valid":              "detail.rules.value.valid",
	"invalid":            "detail.rules.value.invalid",
	"passed":             "detail.rules.value.passed",
	"failed":             "detail.rules.value.failed",
	"violated":           "detail.rules.value.violated",
	"unparsed":           "detail.rules.value.unparsed",
	"(empty)":            "detail.rules.value.empty_paren",
	"(unrecognized)":     "detail.rules.value.unrecognized",
	"valid JSON":         "detail.rules.value.valid_json",
	"JSON object":        "detail.rules.value.json_object",
	"matches schema":     "detail.rules.value.matches_schema",
	"valid snapshot":     "detail.rules.value.valid_snapshot",
	"number":             "detail.rules.value.number",
}

func translateRuleToken(trimmed string, allowed ...string) string {
	for _, a := range allowed {
		if trimmed == a {
			if key, ok := ruleCheckValueKeys[trimmed]; ok {
				return tr(key)
			}
		}
	}
	return trimmed
}

func localizeRuleCheckExpected(rule, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(rule)) {
	case "nonempty_final_answer":
		return translateRuleToken(trimmed, "non-empty")
	case "complete_output":
		return translateRuleToken(trimmed, "complete")
	case "json_object":
		return translateRuleToken(trimmed, "JSON object")
	case "json_parse":
		return translateRuleToken(trimmed, "valid JSON")
	case "json_schema":
		return translateRuleToken(trimmed, "matches schema")
	case "episode_snapshot_valid":
		return translateRuleToken(trimmed, "valid snapshot")
	case "numeric_unit_format":
		if strings.HasPrefix(trimmed, "number with unit ") {
			return trf("detail.rules.value.number_with_unit", "unit", strings.TrimPrefix(trimmed, "number with unit "))
		}
		return translateRuleToken(trimmed, "number")
	case "literal_forbidden":
		if strings.HasPrefix(trimmed, "must not contain ") {
			return trf("detail.rules.value.must_not_contain", "text", strings.TrimPrefix(trimmed, "must not contain "))
		}
	case "regex_forbidden":
		if strings.HasPrefix(trimmed, "must not match ") {
			return trf("detail.rules.value.must_not_match", "pattern", strings.TrimPrefix(trimmed, "must not match "))
		}
	}
	return trimmed
}

func localizeRuleCheckActual(rule, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	r := strings.ToLower(strings.TrimSpace(rule))
	switch {
	case r == "nonempty_final_answer":
		return translateRuleToken(trimmed, "non-empty", "empty")
	case r == "complete_output":
		return translateRuleToken(trimmed, "complete", "truncated (length)")
	case r == "literal_contains":
		return translateRuleToken(trimmed, "found", "missing")
	case r == "literal_forbidden":
		return translateRuleToken(trimmed, "absent", "found")
	case r == "regex_matches" || r == "regex_match" || r == "regex_forbidden":
		return translateRuleToken(trimmed, "matched", "not matched")
	case r == "json_object" || r == "json_parse" || r == "json_schema" || r == "json_valid" || r == "numeric_unit_format" || r == "episode_snapshot_valid":
		return translateRuleToken(trimmed, "valid", "invalid")
	case r == "numeric_with_unit" || r == "numeric_tolerance_match":
		return translateRuleToken(trimmed, "unparsed")
	case r == "exact_match" || strings.HasPrefix(r, "line_prefix:") || strings.HasPrefix(r, "line_suffix:"):
		return translateRuleToken(trimmed, "(empty)")
	case r == "label":
		return translateRuleToken(trimmed, "(unrecognized)")
	case strings.HasPrefix(r, "assert_") || strings.HasPrefix(r, "safety_assert_"):
		return translateRuleToken(trimmed, "passed", "failed", "violated")
	}
	return trimmed
}

type ruleCheckMessagePattern struct {
	re    *regexp.Regexp
	key   string
	names []string
}

var ruleCheckMessagePatterns = []ruleCheckMessagePattern{
	{regexp.MustCompile(`^Non-empty answer provided$`), "detail.rules.msg.nonempty_pass", nil},
	{regexp.MustCompile(`^Answer is empty$`), "detail.rules.msg.nonempty_fail", nil},
	{regexp.MustCompile(`^Output completed normally$`), "detail.rules.msg.complete_pass", nil},
	{regexp.MustCompile(`^Output truncated at max_tokens limit \(finish_reason=length\)$`), "detail.rules.msg.complete_fail", nil},
	{regexp.MustCompile(`^Found required text (".*")$`), "detail.rules.msg.found_required_text", []string{"text"}},
	{regexp.MustCompile(`^Missing required text (".*")$`), "detail.rules.msg.missing_required_text", []string{"text"}},
	{regexp.MustCompile(`^Forbidden text (".*") not present$`), "detail.rules.msg.forbidden_absent", []string{"text"}},
	{regexp.MustCompile(`^Found forbidden text (".*")$`), "detail.rules.msg.forbidden_found", []string{"text"}},
	{regexp.MustCompile(`^Matched (\d+) non-empty line\(s\)$`), "detail.rules.msg.line_count_pass", []string{"count"}},
	{regexp.MustCompile(`^Expected (\d+) non-empty line\(s\), got (\d+)$`), "detail.rules.msg.line_count_fail", []string{"expected", "actual"}},
	{regexp.MustCompile(`^Length (\d+) meets minimum (\d+) characters$`), "detail.rules.msg.min_chars_pass", []string{"actual", "min"}},
	{regexp.MustCompile(`^Too short: (\d+) characters \(min (\d+)\)$`), "detail.rules.msg.min_chars_fail", []string{"actual", "min"}},
	{regexp.MustCompile(`^Length (\d+) within maximum (\d+) characters$`), "detail.rules.msg.max_chars_pass", []string{"actual", "max"}},
	{regexp.MustCompile(`^Too long: (\d+) characters \(max (\d+)\)$`), "detail.rules.msg.max_chars_fail", []string{"actual", "max"}},
	{regexp.MustCompile(`^Matched required regex pattern$`), "detail.rules.msg.regex_match_pass", nil},
	{regexp.MustCompile(`^Did not match required regex /(.*)/$`), "detail.rules.msg.regex_match_fail", []string{"pattern"}},
	{regexp.MustCompile(`^Did not match forbidden regex pattern$`), "detail.rules.msg.regex_forbidden_pass", nil},
	{regexp.MustCompile(`^Matched forbidden regex /(.*)/$`), "detail.rules.msg.regex_forbidden_fail", []string{"pattern"}},
	{regexp.MustCompile(`^Line (\S+) starts with (".*")$`), "detail.rules.msg.line_starts_with", []string{"line", "edge"}},
	{regexp.MustCompile(`^Line (\S+) ends with (".*")$`), "detail.rules.msg.line_ends_with", []string{"line", "edge"}},
	{regexp.MustCompile(`^Line (\S+) is missing \(expected prefix (".*")\)$`), "detail.rules.msg.line_missing_prefix", []string{"line", "edge"}},
	{regexp.MustCompile(`^Line (\S+) is missing \(expected suffix (".*")\)$`), "detail.rules.msg.line_missing_suffix", []string{"line", "edge"}},
	{regexp.MustCompile(`^Line (\S+) does not start with (".*")$`), "detail.rules.msg.line_not_starts_with", []string{"line", "edge"}},
	{regexp.MustCompile(`^Line (\S+) does not end with (".*")$`), "detail.rules.msg.line_not_ends_with", []string{"line", "edge"}},
	{regexp.MustCompile(`^Parsed as JSON object$`), "detail.rules.msg.json_object_pass", nil},
	{regexp.MustCompile(`^Parsed JSON is not an object$`), "detail.rules.msg.json_object_not_object", nil},
	{regexp.MustCompile(`^Answer is not valid JSON$`), "detail.rules.msg.json_invalid", nil},
	{regexp.MustCompile(`^Answer parsed as valid JSON$`), "detail.rules.msg.json_parse_pass", nil},
	{regexp.MustCompile(`^All required fields present$`), "detail.rules.msg.field_set_pass", nil},
	{regexp.MustCompile(`^Expected fields (.*), got (.*)$`), "detail.rules.msg.field_set_expected_got", []string{"expected", "actual"}},
	{regexp.MustCompile(`^Field set did not match requirements$`), "detail.rules.msg.field_set_mismatch", nil},
	{regexp.MustCompile(`^Field (".*") has type (.*)$`), "detail.rules.msg.field_type_pass", []string{"field", "type"}},
	{regexp.MustCompile(`^Field (".*") is missing or null \(expected (.*)\)$`), "detail.rules.msg.field_type_missing", []string{"field", "type"}},
	{regexp.MustCompile(`^Field (".*") type mismatch: expected (.*), got (.*)$`), "detail.rules.msg.field_type_mismatch", []string{"field", "expected", "actual"}},
	{regexp.MustCompile(`^Field (\S+) matched expected value$`), "detail.rules.msg.field_value_pass", []string{"field"}},
	{regexp.MustCompile(`^Field (\S+) mismatch: expected (.*), got (.*)$`), "detail.rules.msg.field_value_mismatch", []string{"field", "expected", "actual"}},
	{regexp.MustCompile(`^JSON matches required schema$`), "detail.rules.msg.json_schema_pass", nil},
	{regexp.MustCompile(`^JSON does not satisfy required schema$`), "detail.rules.msg.json_schema_fail", nil},
	{regexp.MustCompile(`^Skipped because JSON failed to parse$`), "detail.rules.msg.json_schema_skipped", nil},
	{regexp.MustCompile(`^Matched expected value (.*)$`), "detail.rules.msg.numeric_pass", []string{"expected"}},
	{regexp.MustCompile(`^Could not parse number with required unit (".*")$`), "detail.rules.msg.numeric_unparsed_unit", []string{"unit"}},
	{regexp.MustCompile(`^Could not parse numeric answer$`), "detail.rules.msg.numeric_unparsed", nil},
	{regexp.MustCompile(`^Valid numeric format$`), "detail.rules.msg.numeric_unit_pass", nil},
	{regexp.MustCompile(`^Answer did not match required numeric/unit format$`), "detail.rules.msg.numeric_unit_fail", nil},
	{regexp.MustCompile(`^Matched label (".*")$`), "detail.rules.msg.label_pass", []string{"label"}},
	{regexp.MustCompile(`^Answer did not match any allowed label$`), "detail.rules.msg.label_none", nil},
	{regexp.MustCompile(`^Expected label (".*"), got (".*")$`), "detail.rules.msg.label_fail", []string{"expected", "actual"}},
	{regexp.MustCompile(`^Matched accepted reference answer$`), "detail.rules.msg.exact_match_pass", nil},
	{regexp.MustCompile(`^Normalized answer (".*") did not match accepted answer\(s\)$`), "detail.rules.msg.exact_match_fail", []string{"actual"}},
	{regexp.MustCompile(`^Valid OS episode snapshot$`), "detail.rules.msg.episode_pass", nil},
	{regexp.MustCompile(`^Invalid or unreadable OS episode snapshot$`), "detail.rules.msg.episode_fail", nil},
	{regexp.MustCompile(`^Expected (.*), got (.*)$`), "detail.rules.msg.expected_got", []string{"expected", "actual"}},
}

func localizeRuleCheckMessage(raw string) string {
	msg := strings.TrimSpace(raw)
	if msg == "" {
		return ""
	}
	if msg == "thinking_tag_leak" || strings.HasPrefix(msg, "thinking_tag_leak:") {
		return tr("err.thinking_tag_leak")
	}
	if msg == "thinking_budget_exhausted" || strings.HasPrefix(msg, "thinking_budget_exhausted:") {
		return tr("err.thinking_budget_exhausted")
	}
	if strings.HasPrefix(msg, "Missing fields: ") || strings.HasPrefix(msg, "Unexpected extra fields: ") {
		parts := strings.Split(msg, "; ")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			switch {
			case strings.HasPrefix(part, "Missing fields: "):
				out = append(out, trf("detail.rules.msg.field_set_missing", "fields", strings.TrimPrefix(part, "Missing fields: ")))
			case strings.HasPrefix(part, "Unexpected extra fields: "):
				out = append(out, trf("detail.rules.msg.field_set_extra", "fields", strings.TrimPrefix(part, "Unexpected extra fields: ")))
			default:
				out = append(out, part)
			}
		}
		return strings.Join(out, tr("detail.rules.msg.field_set_part_sep"))
	}
	for _, pat := range ruleCheckMessagePatterns {
		m := pat.re.FindStringSubmatch(msg)
		if m == nil {
			continue
		}
		kv := make([]any, 0, len(pat.names)*2)
		for i, name := range pat.names {
			kv = append(kv, name, m[i+1])
		}
		return trf(pat.key, kv...)
	}
	return msg
}

func ruleCheckFailureSummary(failed []core.RuleCheck) string {
	names := make([]string, 0, min(3, len(failed)))
	for i, chk := range failed {
		if i >= 3 {
			break
		}
		names = append(names, localizeRuleCheckLabel(chk.Rule, chk.Label))
	}
	joined := strings.Join(names, tr("detail.rules.failure_summary_sep"))
	if len(failed) > 3 {
		return trf("detail.rules.failure_summary_more", "count", len(failed), "names", joined, "rest", len(failed)-3)
	}
	return trf("detail.rules.failure_summary", "count", len(failed), "names", joined)
}
