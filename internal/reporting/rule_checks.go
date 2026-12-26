package reporting

import "inferyard/internal/scoring"

// RuleCheck is a structured per-rule grading check exposed in studio.json requests.
type RuleCheck = scoring.RuleCheck

func extractRequestRuleChecks(req, caseDoc map[string]any) []RuleCheck {
	score := asMap(req["score"])
	if len(score) == 0 {
		return nil
	}
	return scoring.ExtractRuleChecks(score, caseDoc)
}
