package reporting

import "inferyard/internal/scoring"

type RuleCheck = scoring.RuleCheck

func extractRequestRuleChecks(req, caseDoc map[string]any) []RuleCheck {
	score := asMap(req["score"])
	if len(score) == 0 {
		return nil
	}
	return scoring.ExtractRuleChecks(score, caseDoc)
}

func studioCountsFromMap(m map[string]any) (StudioCounts, bool) {
	c := StudioCounts{
		Numerator:   reqInt64Ptr(m["numerator"]),
		Denominator: reqInt64Ptr(m["denominator"]),
		Excluded:    reqInt64Ptr(m["excluded"]),
	}
	return c, c.Numerator != nil && c.Denominator != nil && c.Excluded != nil
}
