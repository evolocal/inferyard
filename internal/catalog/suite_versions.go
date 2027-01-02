package catalog

import (
	"math"
	"strings"
)

func IsSupportedSuiteMajor(suite, major string) bool {
	if suite == "agent-interaction" {
		return major == "2"
	}
	wantMajor, ok := loadSuiteMajors()[suite]
	return ok && major == wantMajor
}

func IsSupportedSuiteBundleVersion(suite, bundleVersion string) bool {
	major, _, _ := strings.Cut(strings.TrimSpace(bundleVersion), ".")
	return IsSupportedSuiteMajor(suite, major)
}

func IsRetiredAgentScenario(scenarioID string) bool {
	return strings.TrimSpace(scenarioID) == "agent-repo-debug-v1"
}

func IsEligibleAgentInteractionOutcome(status string, passed, total *int, passRate *float64) bool {
	switch strings.TrimSpace(status) {
	case "completed", "task_failed":
	default:
		return false
	}
	if passed == nil || total == nil || passRate == nil {
		return false
	}
	if *passed <= 0 || *total <= 0 || *passed > *total {
		return false
	}
	return !math.IsNaN(*passRate) && !math.IsInf(*passRate, 0) && *passRate > 0 && *passRate <= 1
}

func validateAgentInteractionEvidenceEntry(p string, entry map[string]any, errs *errList) {
	am := asMap(entry["agent_metrics"])
	if scenarioID := asString(am["scenario_id"]); IsRetiredAgentScenario(scenarioID) {
		errs.addf("%s.agent_metrics.scenario_id: retired scenario %q", p, scenarioID)
	}
	if strings.TrimSpace(asString(entry["suite"])) != "agent-interaction" && len(am) == 0 {
		return
	}
	var passedPtr, totalPtr *int
	if v := optInt64(entry["passed"]); v != nil {
		n := int(*v)
		passedPtr = &n
	}
	if v := optInt64(entry["total"]); v != nil {
		n := int(*v)
		totalPtr = &n
	}
	var passRatePtr *float64
	if f, ok := optFloat64(entry["pass_rate"]); ok {
		passRatePtr = &f
	}
	status := asString(am["completion_status"])
	if !IsEligibleAgentInteractionOutcome(status, passedPtr, totalPtr, passRatePtr) {
		errs.addf("%s: ineligible agent-interaction outcome (status=%q)", p, status)
	}
}
