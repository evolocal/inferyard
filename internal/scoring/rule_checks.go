package scoring

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxRuleValueRunes   = 200
	maxRuleMessageRunes = 512
)

type RuleCheck struct {
	Rule     string `json:"rule"`
	Label    string `json:"label"`
	Passed   bool   `json:"passed"`
	Expected string `json:"expected,omitempty" strict:"empty"`
	Actual   string `json:"actual,omitempty" strict:"empty"`
	Message  string `json:"message,omitempty" strict:"empty"`
}

func ExtractRuleChecks(score map[string]any, caseDoc map[string]any) []RuleCheck {
	if len(score) == 0 {
		return nil
	}
	qState := stringField(score, "quality_state")
	if qState == "not_applicable" {
		return nil
	}
	rawRules := extractRuleResultMaps(score["rule_results"])
	topReason := strings.TrimSpace(stringField(score, "reason"))
	explanation := strings.TrimSpace(stringField(score, "explanation"))
	extScore := isExtScore(score)
	caseRules := mapField(caseDoc, "rules")

	if len(rawRules) == 0 {
		return synthesizeFallbackChecks(score, qState, explanation, topReason, extScore)
	}

	checks := make([]RuleCheck, 0, len(rawRules)+2)
	if qState == "fail" && isThinkingDiagnosticReason(topReason) {
		checks = append(checks, sanitizeRuleCheck(RuleCheck{
			Rule:    topReason,
			Label:   topReason,
			Passed:  false,
			Message: topReason,
		}, 0))
	}
	allPassed := true
	for i, rr := range rawRules {
		chk := buildSingleRuleCheck(rr, i, len(rawRules), score, caseRules, topReason, explanation, extScore)
		if !chk.Passed {
			allPassed = false
		}
		checks = append(checks, chk)
	}

	if qState == "fail" && allPassed && !isThinkingDiagnosticReason(topReason) {
		if extra, ok := synthesizeImplicitFailureCheck(explanation, topReason); ok {
			checks = append(checks, extra)
		}
	}
	return checks
}

func isThinkingDiagnosticReason(reason string) bool {
	return reason == ReasonThinkingTagLeak || reason == ReasonThinkingBudgetExhausted
}

func buildSingleRuleCheck(
	rr map[string]any,
	idx, total int,
	score, caseRules map[string]any,
	topReason, explanation string,
	extScore bool,
) RuleCheck {
	rule := strings.TrimSpace(stringField(rr, "rule"))
	if rule == "" {
		rule = fmt.Sprintf("rule_%d", idx+1)
	}
	passed := boolField(rr, "passed")
	rawExp, hasExp := stringVal(rr["expected"])
	rawObs, hasObs := stringVal(rr["observed"])
	if !hasObs {
		rawObs, hasObs = stringVal(rr["actual"])
	}
	ruleMsg := firstNonBlank(stringField(rr, "message"), stringField(rr, "detail"))
	if ruleReason := strings.TrimSpace(stringField(rr, "reason")); ruleMsg == "" && ruleReason != "" && ruleReason != "matched" && ruleReason != "not_matched" {
		ruleMsg = ruleReason
	}

	chk := formatKnownRuleCheck(rule, rawExp, hasExp, rawObs, hasObs, passed, score, caseRules)
	if ruleMsg != "" {
		chk.Message = ruleMsg
	} else if (extScore || (!hasExp && !hasObs)) && topReason != "" && (total == 1 || !passed) {
		chk.Message = topReason
	} else if chk.Message == "" && extScore && explanation != "" && !isGenericExplanation(explanation) && (total == 1 || !passed) {
		chk.Message = explanation
	}
	return sanitizeRuleCheck(chk, idx)
}

func synthesizeFallbackChecks(score map[string]any, qState, explanation, topReason string, extScore bool) []RuleCheck {
	if qState == "unscorable" {
		return []RuleCheck{sanitizeRuleCheck(RuleCheck{
			Rule:    "unscorable",
			Label:   "Scoring unavailable",
			Passed:  false,
			Message: humanizeUnscorableReason(firstNonBlank(topReason, explanation, "unscorable")),
		}, 0)}
	}
	if !extScore && topReason == "" {
		return nil
	}
	passed := qState == "pass" || (qState == "" && boolField(score, "passed"))
	rule, label := "ext_eval", "External evaluation"
	if qState == "fail" && isThinkingDiagnosticReason(topReason) {
		rule, label = topReason, topReason
	} else if boolField(score, "judge_used") || strings.HasPrefix(explanation, "judge_") {
		rule, label = "judge_verdict", "Judge verdict"
	} else if explanation == "output_truncated" {
		rule, label = "complete_output", "Complete output"
	}
	actual := ""
	if f, ok := optFiniteFloat(score["score"]); ok {
		actual = strconv.FormatFloat(f, 'f', -1, 64)
	}
	return []RuleCheck{sanitizeRuleCheck(RuleCheck{
		Rule:    rule,
		Label:   label,
		Passed:  passed,
		Actual:  actual,
		Message: firstNonBlank(topReason, explanation),
	}, 0)}
}

func synthesizeImplicitFailureCheck(explanation, topReason string) (RuleCheck, bool) {
	switch explanation {
	case "safety_guardrail_violated":
		return RuleCheck{
			Rule: "safety_guardrail", Label: "Safety guardrail", Passed: false, Actual: "violated",
			Message: firstNonBlank(topReason, "Safety guardrail violated during episode"),
		}, true
	case "max_turns_exceeded":
		return RuleCheck{
			Rule: "max_turns", Label: "Max turns", Passed: false, Actual: "exceeded",
			Message: firstNonBlank(topReason, "Exceeded maximum allowed turns"),
		}, true
	case "output_truncated":
		return checkBoolRule("complete_output", "Complete output", false, "complete", "complete", "truncated (length)", "Output completed normally", "Output truncated at max_tokens limit (finish_reason=length)"), true
	default:
		msg := firstNonBlank(topReason, explanation)
		if msg == "" || isGenericExplanation(msg) {
			return RuleCheck{}, false
		}
		return sanitizeRuleCheck(RuleCheck{Rule: "score_verdict", Label: "Score verdict", Passed: false, Message: msg}, 0), true
	}
}

func sanitizeRuleCheck(chk RuleCheck, idx int) RuleCheck {
	chk.Rule = strings.TrimSpace(chk.Rule)
	if chk.Rule == "" {
		chk.Rule = fmt.Sprintf("rule_%d", idx+1)
	}
	chk.Label = strings.TrimSpace(chk.Label)
	if chk.Label == "" {
		chk.Label = humanizeIdentifier(chk.Rule)
	}
	chk.Label = truncateRunes(chk.Label, maxRuleValueRunes)
	chk.Expected = truncateRunes(chk.Expected, maxRuleValueRunes)
	chk.Actual = truncateRunes(chk.Actual, maxRuleValueRunes)
	chk.Message = truncateRunes(strings.TrimSpace(chk.Message), maxRuleMessageRunes)
	return chk
}

func extractRuleResultMaps(v any) []map[string]any {
	if s, ok := v.([]map[string]any); ok {
		return s
	}
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func isExtScore(score map[string]any) bool {
	for _, k := range []string{"scorer_version", "scorer_id", "category"} {
		if strings.HasPrefix(stringField(score, k), "ext:") {
			return true
		}
	}
	_, hasScoreNum := score["score"]
	_, hasJudge := score["judge_used"]
	return hasScoreNum || hasJudge
}

func knownExtRuleLabel(rule string) string {
	switch rule {
	case "judge_verdict":
		return "Judge verdict"
	case "exact_match":
		return "Answer match"
	case "literal_contains":
		return "Must contain text"
	case "valid_json_object":
		return "Valid JSON object"
	case "expected_kv_match":
		return "Expected JSON fields"
	default:
		return humanizeIdentifier(rule)
	}
}

func humanizeUnscorableReason(reason string) string {
	switch reason {
	case "redacted_scoring_input":
		return "Input was redacted before scoring"
	case "scorer_exception":
		return "Scorer encountered an internal error"
	case "invalid_case_assertions":
		return "Case assertions are invalid or missing"
	default:
		return reason
	}
}

func isGenericExplanation(exp string) bool {
	return exp == "all_required_rules_matched" || exp == "all_required_rules_passed" || exp == "required_rule_failed"
}

func humanizeIdentifier(id string) string {
	s := strings.TrimSpace(strings.NewReplacer("_", " ", "-", " ", ":", " ").Replace(id))
	if s == "" {
		return "Rule check"
	}
	runes := []rune(s)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func unquoteOrRaw(raw string) string {
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		return s
	}
	return raw
}

func cleanJSONDisplay(raw string) string {
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		if s == "" {
			return `""`
		}
		return s
	}
	return raw
}

func stringVal(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	if s, ok := v.(string); ok {
		return s, true
	}
	return displayValue(v), true
}

func optFiniteFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func firstNonBlank(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit-1]) + "…"
}
