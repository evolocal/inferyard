package analysis

import (
	"math"
	"slices"
	"sort"
)

func validateRepeatRuns(plan map[string]any, trials []*TrialData) error {
	trialIDs := map[string]bool{}
	for _, t := range asMapSlice(plan["trials"]) {
		trialIDs[asString(t["trial_id"])] = true
	}
	seen := map[string]bool{}
	for _, td := range trials {
		if td == nil || td.Run == nil {
			return &EvidenceError{Code: "invalid_repetition_run_binding"}
		}
		rid, tid := asString(td.Run["run_id"]), asString(td.Run["trial_id"])
		if seen[rid] || !trialIDs[tid] || !deepEqualJSON(td.Run["plan_sha256"], plan["plan_sha256"]) {
			return &EvidenceError{Code: "invalid_repetition_run_binding"}
		}
		seen[rid] = true
	}
	return nil
}

func selectRepeatTrials(planTrials []map[string]any, trials []*TrialData) ([]*TrialData, []string, error) {
	selected, reasons := make([]*TrialData, 0, len(planTrials)), []string{}
	for _, pt := range planTrials {
		cands := []*TrialData{}
		for _, td := range trials {
			if deepEqualJSON(td.Run["trial_id"], pt["trial_id"]) && asString(td.Run["relation"]) != "resume" {
				cands = append(cands, td)
			}
		}
		if len(cands) != 1 {
			reasons = append(reasons, "missing_or_ambiguous_repeat")
			selected = append(selected, nil)
			continue
		}
		td := cands[0]
		selected = append(selected, td)
		if asString(td.Summary["completeness"]) != "complete" {
			reasons = append(reasons, "incomplete_repeat")
		}
		order := make([]string, len(td.Requests))
		for i, r := range td.Requests {
			order[i] = asString(r["case_id"])
		}
		if !slices.Equal(order, stringSlice(pt["case_order"])) {
			return nil, nil, &EvidenceError{Code: "repetition_case_order_mismatch"}
		}
	}
	return selected, reasons, nil
}

func repeatCaseLatencyMS(row map[string]any) (float64, bool) {
	if row == nil || asString(row["execution_state"]) != "completed" {
		return 0, false
	}
	start, okS := strictInt(row["t_send_ns"])
	end, okE := strictInt(row["t_terminal_ns"])
	if !okS || !okE || end < start {
		return 0, false
	}
	return float64(end-start) / 1e6, true
}

func pairedLatencyDiffs(latencies []any, reasons []string) []any {
	out := make([]any, len(latencies))
	if len(latencies) == 0 || len(reasons) > 0 || latencies[0] == nil {
		return out
	}
	base, ok := strictFiniteFloat(latencies[0])
	if !ok {
		return out
	}
	for i, val := range latencies {
		if f, okF := strictFiniteFloat(val); val != nil && okF {
			out[i] = f - base
		}
	}
	return out
}

func repeatCaseRow(cid string, selected []*TrialData, reasons []string) map[string]any {
	quality, latency := make([]string, len(selected)), make([]any, len(selected))
	var firstRow map[string]any
	allPassed := true
	for i, td := range selected {
		var found map[string]any
		if td != nil {
			for _, r := range td.Requests {
				if asString(r["case_id"]) == cid {
					found = r
					break
				}
			}
		}
		if found != nil {
			if firstRow == nil {
				firstRow = found
			}
			q := asString(found["quality_state"])
			quality[i] = q
			allPassed = allPassed && q == "pass"
		} else {
			quality[i], allPassed = "missing", false
		}
		if ms, ok := repeatCaseLatencyMS(found); ok {
			latency[i] = ms
		}
	}
	var qApp any
	if firstRow != nil {
		cat := asString(firstRow["category"])
		qApp = cat != "performance" && cat != "svg"
	}
	return map[string]any{
		"case_id": cid, "quality_applicable": qApp, "quality_by_repeat": quality,
		"all_repeats_passed": allPassed, "latency_ms_by_repeat": latency,
		"paired_latency_difference_ms": pairedLatencyDiffs(latency, reasons),
	}
}

func repeatS03Summary(cases []map[string]any, reasons []string) map[string]any {
	qCases := []map[string]any{}
	for _, c := range cases {
		if c["quality_applicable"] != false {
			qCases = append(qCases, c)
		}
	}
	qReady := len(qCases) > 0 && len(reasons) == 0
	num := 0
	for _, c := range qCases {
		if asBool(c["all_repeats_passed"]) {
			num++
		}
		for _, q := range stringSlice(c["quality_by_repeat"]) {
			if q != "pass" && q != "fail" {
				qReady = false
			}
		}
	}
	var numOut, valOut, reasonOut any
	if qReady {
		numOut, valOut = num, float64(num)/float64(len(qCases))
	} else {
		reasonOut = "incomplete_or_unscorable_repeat_group"
	}
	return map[string]any{
		"numerator": numOut, "denominator": len(qCases), "value": valOut, "reason": reasonOut,
	}
}

func repeatS04Summary(cases []map[string]any, trialCount int, reasons []string) map[string]any {
	medians := make([]any, trialCount)
	allPresent := len(reasons) == 0 && trialCount > 0
	ordered := make([]float64, 0, trialCount)
	for i := range trialCount {
		vals, missing := make([]any, 0, len(cases)), len(cases) == 0
		for _, c := range cases {
			lat := c["latency_ms_by_repeat"].([]any)[i]
			if lat == nil {
				missing = true
				break
			}
			vals = append(vals, lat)
		}
		if missing {
			medians[i], allPresent = nil, false
			continue
		}
		med := pythonMedian(vals)
		medians[i] = med
		if f, ok := strictFiniteFloat(med); ok {
			ordered = append(ordered, f)
		} else {
			allPresent = false
		}
	}
	var rangeVal, iqrVal, reasonVal any
	if allPresent && len(ordered) > 0 {
		sort.Float64s(ordered)
		rangeVal = ordered[len(ordered)-1] - ordered[0]
		p75 := max(0, int(math.Ceil(float64(len(ordered))*0.75))-1)
		p25 := max(0, int(math.Ceil(float64(len(ordered))*0.25))-1)
		iqrVal = ordered[p75] - ordered[p25]
	} else {
		reasonVal = "incomplete_or_unmatched_completed_cases"
	}
	return map[string]any{
		"trial_medians_ms": medians, "range_ms": rangeVal, "iqr_ms": iqrVal,
		"reason": reasonVal, "quantile_definition": "nearest_rank", "comparison_eligible": false,
	}
}

// ComputeRepetitionMetrics computes frozen repeat groups and cross-run S03/S04 summaries,
// matching cli/src/inferyard/analysis/repetition_metrics.py:repetition_metrics.
func ComputeRepetitionMetrics(plan map[string]any, trials []*TrialData) ([]map[string]any, error) {
	if err := validateRepeatRuns(plan, trials); err != nil {
		return nil, err
	}
	groups, allPlanTrials := []map[string]any{}, asMapSlice(plan["trials"])
	for _, w := range asMapSlice(asMap(plan["experiment"])["workloads"]) {
		reps, okRep := strictInt(w["repeats"])
		if asString(asMap(w["protocol"])["kind"]) != "fixed" || !okRep || reps < 2 {
			continue
		}
		planTrials := []map[string]any{}
		for _, t := range allPlanTrials {
			if deepEqualJSON(t["workload_id"], w["workload_id"]) {
				planTrials = append(planTrials, t)
			}
		}
		selected, reasons, err := selectRepeatTrials(planTrials, trials)
		if err != nil {
			return nil, err
		}
		caseIDs := stringSlice(asMap(w["protocol"])["case_ids"])
		cases := make([]map[string]any, len(caseIDs))
		for i, cid := range caseIDs {
			cases[i] = repeatCaseRow(cid, selected, reasons)
		}
		runIDs := make([]any, len(selected))
		for i, td := range selected {
			if td != nil {
				runIDs[i] = td.Run["run_id"]
			}
		}
		limSet := map[string]struct{}{
			"repeats_are_not_independent_cases": {}, "observed_variation_not_population_confidence": {},
			"environment_comparison_gate_pending": {},
		}
		for _, r := range reasons {
			limSet[r] = struct{}{}
		}
		groups = append(groups, map[string]any{
			"workload_id": w["workload_id"], "expected_repeats": w["repeats"],
			"run_ids": runIDs, "cases": cases, "S03": repeatS03Summary(cases, reasons),
			"S04": repeatS04Summary(cases, len(planTrials), reasons), "limitations": sortedKeys(limSet),
		})
	}
	return groups, nil
}
