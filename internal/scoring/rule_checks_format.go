package scoring

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func formatKnownRuleCheck(
	rule, rawExp string, hasExp bool,
	rawObs string, hasObs bool,
	passed bool,
	score, caseRules map[string]any,
) RuleCheck {
	switch {
	case rule == "nonempty_final_answer":
		return checkBoolRule(rule, "Non-empty answer", passed, "non-empty", "non-empty", "empty", "Non-empty answer provided", "Answer is empty")
	case rule == "complete_output":
		return checkBoolRule(rule, "Complete output", passed, "complete", "complete", "truncated (length)", "Output completed normally", "Output truncated at max_tokens limit (finish_reason=length)")
	case rule == "literal_contains" && hasExp:
		needle := unquoteOrRaw(rawExp)
		return checkBoolRule(rule, "Must contain text", passed, needle, "found", "missing",
			fmt.Sprintf("Found required text %q", truncateRunes(needle, 80)),
			fmt.Sprintf("Missing required text %q", truncateRunes(needle, 80)))
	case rule == "literal_forbidden" && hasExp:
		needle := unquoteOrRaw(rawExp)
		return checkBoolRule(rule, "Forbidden text", passed, fmt.Sprintf("must not contain %q", truncateRunes(needle, 80)), "absent", "found",
			fmt.Sprintf("Forbidden text %q not present", truncateRunes(needle, 80)),
			fmt.Sprintf("Found forbidden text %q", truncateRunes(needle, 80)))
	case rule == "nonempty_line_count" && hasExp:
		msg := fmt.Sprintf("Matched %s non-empty line(s)", rawExp)
		if !passed {
			msg = fmt.Sprintf("Expected %s non-empty line(s), got %s", rawExp, rawObs)
		}
		return RuleCheck{Rule: rule, Label: "Line count", Passed: passed, Expected: rawExp, Actual: rawObs, Message: msg}
	case rule == "min_chars" && hasExp:
		msg := fmt.Sprintf("Length %s meets minimum %s characters", rawObs, rawExp)
		if !passed {
			msg = fmt.Sprintf("Too short: %s characters (min %s)", rawObs, rawExp)
		}
		return RuleCheck{Rule: rule, Label: "Min characters", Passed: passed, Expected: ">= " + rawExp, Actual: rawObs, Message: msg}
	case rule == "max_chars" && hasExp:
		msg := fmt.Sprintf("Length %s within maximum %s characters", rawObs, rawExp)
		if !passed {
			msg = fmt.Sprintf("Too long: %s characters (max %s)", rawObs, rawExp)
		}
		return RuleCheck{Rule: rule, Label: "Max characters", Passed: passed, Expected: "<= " + rawExp, Actual: rawObs, Message: msg}
	case rule == "regex_matches" && hasExp:
		pat := unquoteOrRaw(rawExp)
		return checkBoolRule(rule, "Regex match", passed, pat, "matched", "not matched",
			"Matched required regex pattern", fmt.Sprintf("Did not match required regex /%s/", truncateRunes(pat, 80)))
	case rule == "regex_forbidden" && hasExp:
		pat := unquoteOrRaw(rawExp)
		return checkBoolRule(rule, "Forbidden regex", passed, fmt.Sprintf("must not match /%s/", truncateRunes(pat, 100)), "not matched", "matched",
			"Did not match forbidden regex pattern", fmt.Sprintf("Matched forbidden regex /%s/", truncateRunes(pat, 80)))
	case strings.HasPrefix(rule, "line_prefix:") && hasExp:
		return checkLineEdge(rule, strings.TrimPrefix(rule, "line_prefix:"), "prefix", rawExp, rawObs, passed)
	case strings.HasPrefix(rule, "line_suffix:") && hasExp:
		return checkLineEdge(rule, strings.TrimPrefix(rule, "line_suffix:"), "suffix", rawExp, rawObs, passed)
	case rule == "json_object":
		failMsg := "Parsed JSON is not an object"
		if jp, ok := score["json_parse_ok"].(bool); ok && !jp {
			failMsg = "Answer is not valid JSON"
		}
		return checkBoolRule(rule, "Valid JSON object", passed, "JSON object", "valid", "invalid", "Parsed as JSON object", failMsg)
	case rule == "field_set" && hasExp:
		msg := "All required fields present"
		if !passed {
			msg = describeFieldSetDiff(rawExp, rawObs, boolField(caseRules, "allow_extra_fields"))
		}
		return RuleCheck{Rule: rule, Label: "Required fields", Passed: passed, Expected: rawExp, Actual: rawObs, Message: msg}
	case strings.HasPrefix(rule, "type:") && hasExp:
		return checkFieldType(rule, strings.TrimPrefix(rule, "type:"), rawExp, rawObs, passed)
	case strings.HasPrefix(rule, "value:") && hasExp:
		return checkFieldValue(rule, strings.TrimPrefix(rule, "value:"), rawExp, rawObs, passed, false)
	case rule == "json_parse":
		return checkBoolRule(rule, "Valid JSON", passed, "valid JSON", "valid", "invalid", "Answer parsed as valid JSON", "Answer is not valid JSON")
	case rule == "json_schema":
		failMsg := "JSON does not satisfy required schema"
		if jp, ok := score["json_parse_ok"].(bool); ok && !jp {
			failMsg = "Skipped because JSON failed to parse"
		}
		return checkBoolRule(rule, "JSON Schema", passed, "matches schema", "valid", "invalid", "JSON matches required schema", failMsg)
	case strings.HasPrefix(rule, "field:") && hasExp:
		return checkFieldValue(rule, strings.TrimPrefix(rule, "field:"), rawExp, rawObs, passed, true)
	case (rule == "numeric_with_unit" || rule == "numeric_tolerance_match") && hasExp:
		return checkNumericRule(rule, rawExp, rawObs, passed, caseRules)
	case rule == "numeric_unit_format":
		exp := "number"
		if u := stringField(caseRules, "unit"); u != "" {
			exp = fmt.Sprintf("number with unit %q", u)
		}
		return checkBoolRule(rule, "Numeric & unit format", passed, exp, "valid", "invalid", "Valid numeric format", "Answer did not match required numeric/unit format")
	case rule == "label" && hasExp:
		return checkClassificationLabel(rule, rawExp, rawObs, passed)
	case rule == "exact_match" && hasExp:
		return checkQAExactMatch(rule, rawExp, rawObs, passed)
	case rule == "episode_snapshot_valid":
		return checkBoolRule(rule, "Episode snapshot", passed, "valid snapshot", "valid", "invalid", "Valid OS episode snapshot", "Invalid or unreadable OS episode snapshot")
	case strings.HasPrefix(rule, "assert_") || strings.HasPrefix(rule, "safety_assert_"):
		return checkOSOpsAssertion(rule, rawObs, passed, caseRules)
	default:
		chk := RuleCheck{Rule: rule, Label: knownExtRuleLabel(rule), Passed: passed}
		if hasExp && rawExp != "" {
			chk.Expected = cleanJSONDisplay(rawExp)
		}
		if hasObs && rawObs != "" {
			chk.Actual = cleanJSONDisplay(rawObs)
		}
		return chk
	}
}

func checkBoolRule(rule, label string, passed bool, expected, passAct, failAct, passMsg, failMsg string) RuleCheck {
	actual, msg := passAct, passMsg
	if !passed {
		actual, msg = failAct, failMsg
	}
	return RuleCheck{Rule: rule, Label: label, Passed: passed, Expected: expected, Actual: actual, Message: msg}
}

func checkLineEdge(rule, lineNo, kind, rawExp, rawObs string, passed bool) RuleCheck {
	edge, line := unquoteOrRaw(rawExp), unquoteOrRaw(rawObs)
	actual := line
	if actual == "" {
		actual = "(empty)"
	}
	posVerb, negVerb := "starts with", "start with"
	if kind == "suffix" {
		posVerb, negVerb = "ends with", "end with"
	}
	var msg string
	switch {
	case passed:
		msg = fmt.Sprintf("Line %s %s %q", lineNo, posVerb, truncateRunes(edge, 60))
	case line == "":
		msg = fmt.Sprintf("Line %s is missing (expected %s %q)", lineNo, kind, truncateRunes(edge, 60))
	default:
		msg = fmt.Sprintf("Line %s does not %s %q", lineNo, negVerb, truncateRunes(edge, 60))
	}
	return RuleCheck{Rule: rule, Label: fmt.Sprintf("Line %s %s", lineNo, kind), Passed: passed, Expected: edge, Actual: actual, Message: msg}
}

func describeFieldSetDiff(rawExp, rawObs string, allowExtra bool) string {
	var expKeys, obsKeys []string
	if json.Unmarshal([]byte(rawExp), &expKeys) != nil || json.Unmarshal([]byte(rawObs), &obsKeys) != nil {
		return fmt.Sprintf("Expected fields %s, got %s", truncateRunes(rawExp, 80), truncateRunes(rawObs, 80))
	}
	var missing, extra []string
	for _, k := range expKeys {
		if !slices.Contains(obsKeys, k) {
			missing = append(missing, k)
		}
	}
	if !allowExtra {
		for _, k := range obsKeys {
			if !slices.Contains(expKeys, k) {
				extra = append(extra, k)
			}
		}
	}
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "Missing fields: "+strings.Join(missing, ", "))
	}
	if len(extra) > 0 {
		parts = append(parts, "Unexpected extra fields: "+strings.Join(extra, ", "))
	}
	if len(parts) == 0 {
		return "Field set did not match requirements"
	}
	return strings.Join(parts, "; ")
}

func checkFieldType(rule, field, rawExp, rawObs string, passed bool) RuleCheck {
	expType, actType := unquoteOrRaw(rawExp), unquoteOrRaw(rawObs)
	var msg string
	switch {
	case passed:
		msg = fmt.Sprintf("Field %q has type %s", field, expType)
	case actType == "NoneType":
		msg = fmt.Sprintf("Field %q is missing or null (expected %s)", field, expType)
	default:
		msg = fmt.Sprintf("Field %q type mismatch: expected %s, got %s", field, expType, actType)
	}
	return RuleCheck{Rule: rule, Label: fmt.Sprintf("Field %s type", field), Passed: passed, Expected: expType, Actual: actType, Message: msg}
}

func checkFieldValue(rule, target, rawExp, rawObs string, passed, isPointer bool) RuleCheck {
	expVal, actVal := cleanJSONDisplay(rawExp), cleanJSONDisplay(rawObs)
	label := fmt.Sprintf("Field %s value", target)
	if isPointer {
		label = fmt.Sprintf("Field %s", target)
	}
	msg := fmt.Sprintf("Field %s matched expected value", target)
	if !passed {
		msg = fmt.Sprintf("Field %s mismatch: expected %s, got %s", target, truncateRunes(expVal, 60), truncateRunes(actVal, 60))
	}
	return RuleCheck{Rule: rule, Label: label, Passed: passed, Expected: expVal, Actual: actVal, Message: msg}
}

func checkNumericRule(rule, rawExp, rawObs string, passed bool, caseRules map[string]any) RuleCheck {
	unit := stringField(caseRules, "unit")
	expDisplay := cleanJSONDisplay(rawExp) + unit
	if tol := formatToleranceNote(caseRules); tol != "" {
		expDisplay += " " + tol
	}
	label := "Numeric answer"
	if rule == "numeric_with_unit" && unit != "" {
		label = "Numeric answer & unit"
	} else if rule == "numeric_tolerance_match" {
		label = "Numeric value"
	}
	actual := "unparsed"
	if rawObs != "" && rawObs != "null" {
		actual = unquoteOrRaw(rawObs)
	}
	var msg string
	switch {
	case passed:
		msg = fmt.Sprintf("Matched expected value %s", expDisplay)
	case rawObs == "" || rawObs == "null":
		if unit != "" {
			msg = fmt.Sprintf("Could not parse number with required unit %q", unit)
		} else {
			msg = "Could not parse numeric answer"
		}
	default:
		msg = fmt.Sprintf("Expected %s, got %s", expDisplay, actual)
	}
	return RuleCheck{Rule: rule, Label: label, Passed: passed, Expected: expDisplay, Actual: actual, Message: msg}
}

func checkClassificationLabel(rule, rawExp, rawObs string, passed bool) RuleCheck {
	expLabel := unquoteOrRaw(rawExp)
	actual := "(unrecognized)"
	if rawObs != "" && rawObs != "null" {
		actual = unquoteOrRaw(rawObs)
	}
	var msg string
	switch {
	case passed:
		msg = fmt.Sprintf("Matched label %q", expLabel)
	case rawObs == "" || rawObs == "null":
		msg = "Answer did not match any allowed label"
	default:
		msg = fmt.Sprintf("Expected label %q, got %q", expLabel, actual)
	}
	return RuleCheck{Rule: rule, Label: "Classification label", Passed: passed, Expected: expLabel, Actual: actual, Message: msg}
}

func checkQAExactMatch(rule, rawExp, rawObs string, passed bool) RuleCheck {
	expDisplay := unquoteOrRaw(rawExp)
	var answers []string
	if json.Unmarshal([]byte(rawExp), &answers) == nil && len(answers) > 0 {
		expDisplay = strings.Join(answers, " | ")
	}
	actual := unquoteOrRaw(rawObs)
	if actual == "" {
		actual = "(empty)"
	}
	msg := "Matched accepted reference answer"
	if !passed {
		msg = fmt.Sprintf("Normalized answer %q did not match accepted answer(s)", truncateRunes(actual, 80))
	}
	return RuleCheck{Rule: rule, Label: "Answer match", Passed: passed, Expected: expDisplay, Actual: actual, Message: msg}
}

func checkOSOpsAssertion(rule, rawObs string, passed bool, caseRules map[string]any) RuleCheck {
	safety := strings.HasPrefix(rule, "safety_")
	rest := strings.TrimPrefix(strings.TrimPrefix(rule, "safety_"), "assert_")
	numStr, kind, ok := strings.Cut(rest, "_")
	idx := -1
	if ok {
		if n, err := strconv.Atoi(numStr); err == nil && n >= 1 {
			idx = n - 1
		}
	} else {
		kind = rest
	}
	label := humanizeIdentifier(kind)
	if safety {
		label = "[Safety] " + label
	}
	expected := ""
	if assertions := extractRuleResultMaps(caseRules["assertions"]); idx >= 0 && idx < len(assertions) {
		a := assertions[idx]
		if desc := strings.TrimSpace(stringField(a, "description")); desc != "" {
			label = desc
		}
		if exp := strings.TrimSpace(stringField(a, "expected")); exp != "" {
			expected = exp
		}
	}
	actual := "passed"
	if !passed {
		actual = "failed"
		if safety {
			actual = "violated"
		}
	}
	return RuleCheck{Rule: rule, Label: label, Passed: passed, Expected: expected, Actual: actual, Message: strings.TrimSpace(unquoteOrRaw(rawObs))}
}

func formatToleranceNote(caseRules map[string]any) string {
	if caseRules == nil {
		return ""
	}
	absF, okA := optFiniteFloat(caseRules["absolute_tolerance"])
	relF, okR := optFiniteFloat(caseRules["relative_tolerance"])
	switch {
	case okA && absF > 0 && okR && relF > 0:
		return fmt.Sprintf("(±%s, rel ±%s%%)", strconv.FormatFloat(absF, 'f', -1, 64), strconv.FormatFloat(relF*100, 'f', -1, 64))
	case okA && absF > 0:
		return fmt.Sprintf("(±%s)", strconv.FormatFloat(absF, 'f', -1, 64))
	case okR && relF > 0:
		return fmt.Sprintf("(rel ±%s%%)", strconv.FormatFloat(relF*100, 'f', -1, 64))
	default:
		return ""
	}
}
