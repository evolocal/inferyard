package analysis

import (
	"math"
	"slices"
	"sort"
)

const (
	TokenSource            = "apply-template+tokenize:add_special,parse_special"
	TokenBudgetsDefinition = "token-budgets.v2"
)

func BindTokenCounts(selected []string, budgets any, outputBudget int64, source ...string) (map[string]map[string]any, error) {
	if budgets == nil {
		return map[string]map[string]any{}, nil
	}
	src := TokenSource
	if len(source) > 0 {
		src = source[0]
	}
	m, ok := budgets.(map[string]any)
	def, okDef := asMap(m)["definition"].(string)
	if !ok || !okDef {
		return nil, &EvidenceError{Code: "invalid_artifact_version"}
	}
	if def != TokenBudgetsDefinition {
		return nil, &UnsupportedFormatError{Artifact: "token-budgets", Found: def, Supported: []any{TokenBudgetsDefinition}}
	}
	entries, ok := sliceOfMaps(m["entries"])
	if len(m) != 2 || !ok {
		return nil, &EvidenceError{Code: "token_budget_definition_invalid"}
	}
	type pairKey struct {
		phase, cid string
		hasCID     bool
	}
	seen, formal, formalIDs := map[pairKey]bool{}, make([]map[string]any, 0, len(selected)), make([]string, 0, len(selected))
	for _, entry := range entries {
		b, okB := entry["budget"].(map[string]any)
		phase, okP := entry["phase"].(string)
		if len(entry) != 3 || !okB || !okP || (phase != "probe" && phase != "warmup" && phase != "formal") {
			return nil, &EvidenceError{Code: "token_budget_entry_invalid"}
		}
		pk := pairKey{phase: phase}
		if phase == "formal" {
			cs, okC := entry["case_id"].(string)
			if !okC || cs == "" {
				return nil, &EvidenceError{Code: "token_budget_entry_invalid"}
			}
			pk.hasCID, pk.cid = true, cs
			formal, formalIDs = append(formal, b), append(formalIDs, cs)
		} else if entry["case_id"] != nil {
			return nil, &EvidenceError{Code: "token_budget_entry_invalid"}
		}
		if seen[pk] {
			return nil, &EvidenceError{Code: "token_budget_inventory_mismatch"}
		}
		seen[pk] = true
	}
	if !slices.Equal(formalIDs, selected) {
		return nil, &EvidenceError{Code: "template_token_inventory_mismatch"}
	}
	res := map[string]map[string]any{}
	for i, cid := range selected {
		b := formal[i]
		if b == nil {
			return nil, &EvidenceError{Code: "invalid_template_token_record"}
		}
		inTok, okIn := strictInt(b["input_tokens"])
		outBud, okOut := strictInt(b["output_budget"])
		if asString(b["verification"]) == "verified" && asString(b["source"]) == src && okIn && inTok >= 0 && okOut && outBud == outputBudget && IsHex(b["template_prompt_sha256"], 64) {
			res[cid] = map[string]any{"actual_input_tokens": inTok, "template_prompt_sha256": asString(b["template_prompt_sha256"])}
		}
	}
	return res, nil
}

func CheckInputTarget(workload map[string]any, selected []string, counts map[string]map[string]any) map[string]any {
	target := normalizeScalar(workload["input_target_tokens"])
	tol, _ := strictInt(workload["input_tolerance_tokens"])
	if target == nil {
		return map[string]any{"status": "not_requested", "target_tokens": nil, "tolerance_tokens": tol, "cases": []map[string]any{}}
	}
	targetInt, _ := strictInt(target)
	cases, hasUnv, hasMis := make([]map[string]any, 0, len(selected)), false, false
	for _, cid := range selected {
		var actual any
		status := "unverified"
		if n, okN := strictInt(asMap(counts[cid])["actual_input_tokens"]); okN {
			actual, status = n, "mismatch"
			if diff := n - targetInt; diff >= -tol && diff <= tol {
				status = "matched"
			}
		}
		hasUnv, hasMis = hasUnv || status == "unverified", hasMis || status == "mismatch"
		cases = append(cases, map[string]any{"case_id": cid, "actual_input_tokens": actual, "status": status})
	}
	overall := "matched"
	if hasUnv {
		overall = "unverified"
	} else if hasMis {
		overall = "mismatch"
	}
	return map[string]any{"status": overall, "target_tokens": target, "tolerance_tokens": tol, "cases": cases}
}

func ComputeRepetitionMetrics(plan map[string]any, trials []*TrialData) ([]map[string]any, error) {
	trialIDs, seen := map[string]bool{}, map[string]bool{}
	for _, t := range asMapSlice(plan["trials"]) {
		trialIDs[asString(t["trial_id"])] = true
	}
	for _, td := range trials {
		if td == nil || td.Run == nil {
			return nil, &EvidenceError{Code: "invalid_repetition_run_binding"}
		}
		rid, tid := asString(td.Run["run_id"]), asString(td.Run["trial_id"])
		if seen[rid] || !trialIDs[tid] || !deepEqualJSON(td.Run["plan_sha256"], plan["plan_sha256"]) {
			return nil, &EvidenceError{Code: "invalid_repetition_run_binding"}
		}
		seen[rid] = true
	}
	groups, allPlanTrials := []map[string]any{}, asMapSlice(plan["trials"])
	for _, w := range asMapSlice(asMap(plan["experiment"])["workloads"]) {
		reps, okRep := strictInt(w["repeats"])
		if asString(asMap(w["protocol"])["kind"]) != "fixed" || !okRep || reps < 2 {
			continue
		}
		var planTrials []map[string]any
		for _, t := range allPlanTrials {
			if deepEqualJSON(t["workload_id"], w["workload_id"]) {
				planTrials = append(planTrials, t)
			}
		}
		selected, reasons := make([]*TrialData, 0, len(planTrials)), []string{}
		for _, pt := range planTrials {
			var cands []*TrialData
			for _, td := range trials {
				if deepEqualJSON(td.Run["trial_id"], pt["trial_id"]) && asString(td.Run["relation"]) != "resume" {
					cands = append(cands, td)
				}
			}
			if len(cands) != 1 {
				reasons, selected = append(reasons, "missing_or_ambiguous_repeat"), append(selected, nil)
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
				return nil, &EvidenceError{Code: "repetition_case_order_mismatch"}
			}
		}
		caseIDs := stringSlice(asMap(w["protocol"])["case_ids"])
		cases := make([]map[string]any, len(caseIDs))
		for ci, cid := range caseIDs {
			qual, lat, allPass := make([]string, len(selected)), make([]any, len(selected)), true
			var firstRow map[string]any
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
				if found == nil {
					qual[i], allPass = "missing", false
					continue
				}
				if firstRow == nil {
					firstRow = found
				}
				qual[i] = asString(found["quality_state"])
				allPass = allPass && qual[i] == "pass"
				if asString(found["execution_state"]) == "completed" {
					if s, okS := strictInt(found["t_send_ns"]); okS {
						if e, okE := strictInt(found["t_terminal_ns"]); okE && e >= s {
							lat[i] = float64(e-s) / 1e6
						}
					}
				}
			}
			diffs := make([]any, len(lat))
			if len(lat) > 0 && len(reasons) == 0 && lat[0] != nil {
				if base, ok := strictFiniteFloat(lat[0]); ok {
					for i, v := range lat {
						if f, okF := strictFiniteFloat(v); v != nil && okF {
							diffs[i] = f - base
						}
					}
				}
			}
			var qApp any
			if firstRow != nil {
				cat := asString(firstRow["category"])
				qApp = cat != "performance" && cat != "svg"
			}
			cases[ci] = map[string]any{
				"case_id": cid, "quality_applicable": qApp, "quality_by_repeat": qual,
				"all_repeats_passed": allPass, "latency_ms_by_repeat": lat, "paired_latency_difference_ms": diffs,
			}
		}
		qCases, qNum, qReady := 0, 0, len(reasons) == 0
		for _, c := range cases {
			if c["quality_applicable"] == false {
				continue
			}
			qCases++
			if asBool(c["all_repeats_passed"]) {
				qNum++
			}
			if slices.ContainsFunc(stringSlice(c["quality_by_repeat"]), func(q string) bool { return q != "pass" && q != "fail" }) {
				qReady = false
			}
		}
		var s03Num, s03Val, s03Reason any
		if qReady && qCases > 0 {
			s03Num, s03Val = qNum, float64(qNum)/float64(qCases)
		} else {
			s03Reason = "incomplete_or_unscorable_repeat_group"
		}
		medians, ordered, allPresent := make([]any, len(planTrials)), make([]float64, 0, len(planTrials)), len(reasons) == 0 && len(planTrials) > 0
		for i := range len(planTrials) {
			vals, miss := make([]any, 0, len(cases)), len(cases) == 0
			for _, c := range cases {
				if lat := c["latency_ms_by_repeat"].([]any)[i]; lat == nil {
					miss = true
				} else {
					vals = append(vals, lat)
				}
			}
			if !miss && len(vals) > 0 {
				m := pythonMedian(vals)
				medians[i] = m
				if mf, ok := strictFiniteFloat(m); ok {
					ordered = append(ordered, mf)
				} else {
					allPresent = false
				}
			} else {
				allPresent = false
			}
		}
		var rangeVal, iqrVal, s04Reason any
		if allPresent && len(ordered) > 0 {
			sort.Float64s(ordered)
			rangeVal = ordered[len(ordered)-1] - ordered[0]
			iqrVal = ordered[max(0, int(math.Ceil(float64(len(ordered))*0.75))-1)] - ordered[max(0, int(math.Ceil(float64(len(ordered))*0.25))-1)]
		} else {
			s04Reason = "incomplete_or_unmatched_completed_cases"
		}
		runIDs := make([]any, len(selected))
		for i, td := range selected {
			if td != nil {
				runIDs[i] = td.Run["run_id"]
			}
		}
		limSet := map[string]struct{}{"repeats_are_not_independent_cases": {}, "observed_variation_not_population_confidence": {}, "environment_comparison_gate_pending": {}}
		for _, r := range reasons {
			limSet[r] = struct{}{}
		}
		groups = append(groups, map[string]any{
			"workload_id": w["workload_id"], "expected_repeats": w["repeats"], "run_ids": runIDs, "cases": cases,
			"S03":         map[string]any{"numerator": s03Num, "denominator": qCases, "value": s03Val, "reason": s03Reason},
			"S04":         map[string]any{"trial_medians_ms": medians, "range_ms": rangeVal, "iqr_ms": iqrVal, "reason": s04Reason, "quantile_definition": "nearest_rank", "comparison_eligible": false},
			"limitations": sortedKeys(limSet),
		})
	}
	return groups, nil
}
