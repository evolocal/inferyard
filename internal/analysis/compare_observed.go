package analysis

import (
	"bytes"
	"slices"
	"sort"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
)

func bundleTasks(td *TrialData) map[string]any {
	byID := map[string]map[string]any{}
	for _, c := range asMapSlice(td.Bundle["cases"]) {
		byID[asString(c["case_id"])] = c
	}
	selIDs := stringSlice(td.Selection["case_ids"])
	cases := make([]map[string]any, 0, len(selIDs))
	for _, cid := range selIDs {
		cases = append(cases, byID[cid])
	}
	return map[string]any{
		"cases":         cases,
		"answer_policy": td.Bundle["answer_policy"],
		"task_protocol": td.Bundle["task_protocol"],
	}
}

func pairedRequests(left, right *TrialData) []map[string]any {
	type caseOcc struct {
		caseID string
		occ    int
	}
	index := func(td *TrialData) map[caseOcc]map[string]any {
		counts := map[string]int{}
		out := map[caseOcc]map[string]any{}
		for _, req := range td.Requests {
			cid := asString(req["case_id"])
			o := counts[cid]
			counts[cid] = o + 1
			out[caseOcc{cid, o}] = req
		}
		return out
	}
	a, b := index(left), index(right)
	keySet := map[caseOcc]struct{}{}
	for k := range a {
		keySet[k] = struct{}{}
	}
	for k := range b {
		keySet[k] = struct{}{}
	}
	keys := make([]caseOcc, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(x, y caseOcc) int {
		if x.caseID != y.caseID {
			return strings.Compare(x.caseID, y.caseID)
		}
		return x.occ - y.occ
	})
	rows := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		ra, rb := a[k], b[k]
		var sA, sB, stA, stB any
		if ra != nil {
			sA, stA = ra["score"], ra["execution_state"]
		}
		if rb != nil {
			sB, stB = rb["score"], rb["execution_state"]
		}
		rows = append(rows, map[string]any{
			"case_id": k.caseID, "occurrence": k.occ,
			"left": sA, "right": sB, "execution_states": []any{stA, stB},
		})
	}
	return rows
}

func observedPerformance(left, right *TrialData) []map[string]any {
	idxL, keysL := indexPerfMetrics(left)
	idxR, keysR := indexPerfMetrics(right)
	allKeys := map[string]perfMetricKey{}
	for k, v := range keysL {
		allKeys[k] = v
	}
	for k, v := range keysR {
		allKeys[k] = v
	}
	sortedK := make([]string, 0, len(allKeys))
	for k := range allKeys {
		sortedK = append(sortedK, k)
	}
	sort.Strings(sortedK)
	rows := []map[string]any{}
	for _, sk := range sortedK {
		gL, gR := idxL[sk], idxR[sk]
		if len(gL) != 1 || len(gR) != 1 {
			continue
		}
		a, b := gL[0], gR[0]
		if !deepEqualJSON(a["definition_version"], b["definition_version"]) ||
			!deepEqualJSON(a["source"], b["source"]) ||
			!deepEqualJSON(a["layer"], b["layer"]) ||
			!deepEqualJSON(a["unit"], b["unit"]) {
			continue
		}
		rows = append(rows, perfRow(
			allKeys[sk], a, b, false, []string{"performance_evidence_not_supplied"},
			map[string]any{"sample_counts": []any{a["sample_count"], b["sample_count"]}},
		))
	}
	return rows
}

func observedDifferences(left, right *TrialData, comparison map[string]any) (map[string]any, error) {
	tL, err := canonicaljson.MarshalCompact(bundleTasks(left))
	if err != nil {
		return nil, err
	}
	tR, err := canonicaljson.MarshalCompact(bundleTasks(right))
	if err != nil {
		return nil, err
	}
	taskMatch := bytes.Equal(tL, tR)
	cL, cR := asMap(left.Summary["counts"]), asMap(right.Summary["counts"])
	denomMatch := deepEqualJSON(cL["planned"], cR["planned"]) &&
		deepEqualJSON(cL["valid_executed"], cR["valid_executed"])
	dL, dR := asMap(left.Run["definition_versions"]), asMap(right.Run["definition_versions"])
	toolMatch := isTruthy(left.Run["tool_version"]) && deepEqualJSON(left.Run["tool_version"], right.Run["tool_version"])
	measurement := deepEqualJSON(dL["measurement"], dR["measurement"])
	scoring := deepEqualJSON(dL["scoring"], dR["scoring"])
	protoMatch := true
	condDiffs := []map[string]any{}
	for _, c := range asMapSlice(comparison["conditions"]) {
		if asString(c["field"]) == "task_protocol" && asString(c["status"]) != "same" {
			protoMatch = false
		}
		if asString(c["status"]) != "same" {
			condDiffs = append(condDiffs, c)
		}
	}
	complete := asString(left.Summary["completeness"]) == "complete" &&
		asString(right.Summary["completeness"]) == "complete"
	compL, compR := asMap(left.Summary["completion_rate"])["value"], asMap(right.Summary["completion_rate"])["value"]
	compOK := taskMatch && protoMatch && toolMatch && measurement && denomMatch && compL != nil && compR != nil
	qualOK := taskMatch && protoMatch && toolMatch && scoring && denomMatch && complete
	var compDiff any
	if compOK {
		compDiff = subScalar(compR, compL)
	}
	reasons := []string{}
	addReason := func(name string, ok bool) {
		if !ok {
			reasons = append(reasons, name)
		}
	}
	addReason("task_content_mismatch", taskMatch)
	addReason("task_protocol_mismatch", protoMatch)
	addReason("denominator_mismatch", denomMatch)
	addReason("tool_version_mismatch", toolMatch)
	addReason("measurement_definition_mismatch", measurement)
	addReason("scoring_identity_mismatch", scoring)
	addReason("quality_incomplete", complete)

	return map[string]any{
		"scope": "observed_samples_only_no_causal_attribution",
		"sample_scope": []map[string]any{
			{
				"run_id": left.Run["run_id"], "case_ids": left.Selection["case_ids"],
				"counts": left.Summary["counts"], "completeness": left.Summary["completeness"],
			},
			{
				"run_id": right.Run["run_id"], "case_ids": right.Selection["case_ids"],
				"counts": right.Summary["counts"], "completeness": right.Summary["completeness"],
			},
		},
		"condition_differences": condDiffs,
		"completion_rate":       map[string]any{"left": compL, "right": compR, "difference": compDiff},
		"quality":               qualityDifferences(left, right, qualOK),
		"per_case":              pairedRequests(left, right),
		"performance":           observedPerformance(left, right),
		"reasons":               reasons,
		"performance_requires_existing_metric_qualification": true,
	}, nil
}
