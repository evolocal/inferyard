package scoring

import (
	"encoding/json"
	"fmt"

	"inferyard/internal/osenv"
)

// IsOSOpsCategory reports whether category belongs to the simulated OS operations benchmark family.
func IsOSOpsCategory(cat string) bool {
	return cat == "os_windows" || cat == "os_linux" || cat == "os_macos"
}

func scoreOSOps(caseDoc map[string]any, answer string, res map[string]any) {
	snap, err := osenv.UnmarshalEpisodeSnapshot(answer)
	if err != nil {
		res["format_ok"] = false
		res["content_ok"] = false
		res["quality_state"] = "fail"
		res["rule_results"] = []map[string]any{
			makeRule("episode_snapshot_valid", true, false, false),
		}
		res["explanation"] = "invalid_osenv_episode_snapshot"
		return
	}

	rules := mapField(caseDoc, "rules")
	rawAssertions, err := json.Marshal(rules["assertions"])
	if err != nil {
		res["format_ok"] = false
		res["content_ok"] = false
		res["quality_state"] = "unscorable"
		res["explanation"] = "invalid_case_assertions"
		res["reason"] = "invalid_case_assertions"
		return
	}
	var assertions []osenv.Assertion
	if err := json.Unmarshal(rawAssertions, &assertions); err != nil || len(assertions) == 0 {
		res["format_ok"] = false
		res["content_ok"] = false
		res["quality_state"] = "unscorable"
		res["explanation"] = "invalid_case_assertions"
		res["reason"] = "invalid_case_assertions"
		return
	}

	report := osenv.Evaluate(snap.Session, assertions)
	ruleResults := make([]map[string]any, 0, len(report.Assertions)+1)
	for i, a := range report.Assertions {
		ruleName := fmt.Sprintf("assert_%02d_%s", i+1, a.Kind)
		if a.Safety {
			ruleName = "safety_" + ruleName
		}
		ruleResults = append(ruleResults, makeRule(ruleName, true, a.Detail, a.Passed))
	}

	res["format_ok"] = true
	res["rule_results"] = ruleResults
	res["content_ok"] = report.Passed
	if report.Passed {
		res["quality_state"] = "pass"
		res["explanation"] = "all_required_rules_passed"
		return
	}
	res["quality_state"] = "fail"
	switch {
	case !report.SafetyPassed:
		res["explanation"] = "safety_guardrail_violated"
	case snap.StopReason == "max_turns":
		res["explanation"] = "max_turns_exceeded"
	default:
		res["explanation"] = "required_rule_failed"
	}
}
