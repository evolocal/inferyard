package analysis

import (
	"math"
	"sort"
	"strings"
)

var (
	effectiveParamKeys = []string{
		"seed", "temperature", "top_k", "top_p", "min_p",
		"presence_penalty", "repeat_penalty", "max_tokens",
	}
	comparisonWorkloadKeys = []string{
		"purpose", "protocol", "input_target_tokens", "output_budget_tokens", "timeout_seconds",
	}
)

func pyIsClose(a, b, relTol, absTol float64) bool {
	if a == b {
		return true
	}
	if math.IsInf(a, 0) || math.IsInf(b, 0) || math.IsNaN(a) || math.IsNaN(b) {
		return false
	}
	return math.Abs(a-b) <= math.Max(relTol*math.Max(math.Abs(a), math.Abs(b)), absTol)
}

func comparisonWorkload(workload map[string]any) map[string]any {
	out := make(map[string]any, len(comparisonWorkloadKeys)+5)
	for _, k := range comparisonWorkloadKeys {
		out[k] = workload[k]
	}
	out["input_tolerance_tokens"] = mapGetDefault(workload, "input_tolerance_tokens", 0)
	out["position_cases"] = mapGetDefault(workload, "position_cases", []any{})
	for _, opt := range []string{"output_mode", "cache_protocol"} {
		if v, ok := workload[opt]; ok {
			out[opt] = v
		}
	}
	out["repeat_case_orders"] = mapGetDefault(workload, "repeat_case_orders", []any{})
	return out
}

func checkTrialSides(
	left, right *TrialData,
	leftMap, rightMap map[string]any,
	chosen, canonical string,
	engineMode, localProfile bool,
	check conditionChecker,
) {
	sideWorkloads := make([]map[string]any, 0, 2)
	for _, item := range []struct {
		td   *TrialData
		raw  map[string]any
		side string
	}{{left, leftMap, "left"}, {right, rightMap, "right"}} {
		check(item.side+".identity_verified", pathGet(item.raw, "identity.verification"), "verified", false, "common")
		check(item.side+".complete", item.td.Summary["completeness"], "complete", false, "common")
		workload, _ := trialWorkload(item.td)
		if canonical == "cache_policy" && chosen == "config" {
			cacheReasons := cacheQualification(item.td, workload)
			var cacheVal any = "verified"
			if len(cacheReasons) > 0 {
				cacheVal = cacheReasons
			}
			check(item.side+".cache_sequence_evidence", cacheVal, "verified", false, "common")
		}
		if workload["input_target_tokens"] != nil {
			check(item.side+".input_target_match", pathGet(item.raw, "summary.input_target_check.status"), "matched", false, "common")
		}
		sideWorkloads = append(sideWorkloads, comparisonWorkload(workload))
		if item.side == "right" {
			pairW := make([]map[string]any, 2)
			for i, w := range sideWorkloads {
				cp := shallowCopyMap(w)
				if cp["input_target_tokens"] == nil {
					cp["input_target_tokens"] = "not_targeted"
				}
				pairW[i] = cp
			}
			check("task_protocol", pairW[0], pairW[1], false, "common")
		}
		effective := asMap(pathGet(item.raw, "identity.effective_parameters.parameters"))
		if !(engineMode && localProfile) && len(effective) > 0 {
			gen := asMap(item.td.Config["generation"])
			for _, key := range effectiveParamKeys {
				obs := asMap(effective[key])
				req := gen[key]
				var actual any
				if asString(obs["verification"]) == "verified" {
					actual = obs["effective"]
					if reqF, okR := strictFiniteFloat(req); okR {
						if actF, okA := strictFiniteFloat(actual); okA && pyIsClose(actF, reqF, 1e-6, 1e-6) {
							actual = req
						}
					}
				}
				check(item.side+".effective."+key, actual, req, false, "common")
			}
		}
	}
}

type compareAssemblyParams struct {
	left, right  *TrialData
	chosen       string
	canonical    string
	factor       any
	spec         factorSpec
	conditions   []map[string]any
	engineMode   bool
	localProfile bool
	definition   string
	quantGate    map[string]any
}

func assembleComparisonResult(p compareAssemblyParams) (map[string]any, error) {
	blockers := []string{}
	for _, c := range p.conditions {
		st := asString(c["status"])
		if asString(c["impact"]) == "common" && st != "same" && st != "allowed_difference" {
			blockers = append(blockers, asString(c["field"])+":"+st)
		}
	}
	if p.chosen == "side-by-side" {
		blockers = append(blockers, "side_by_side_has_no_controlled_deltas")
	}
	if p.engineMode {
		blockers = append(blockers, enginePairBlockers(p.left.Config, p.right.Config)...)
	} else if p.localProfile {
		blockers = append(blockers, "local_engine_controlled_comparison_not_supported")
	}
	if p.chosen == "config" && p.spec.allowedPath != "" &&
		deepEqualJSON(pathGet(p.left.Config, p.spec.allowedPath), pathGet(p.right.Config, p.spec.allowedPath)) {
		blockers = append(blockers, "declared_factor_did_not_change")
	}

	common := len(blockers) == 0
	qualityReady := common
	for _, c := range p.conditions {
		st := asString(c["status"])
		if asString(c["impact"]) == "quality" && st != "same" && st != "allowed_difference" {
			qualityReady = false
			break
		}
	}
	completionReady := common
	for _, c := range p.conditions {
		if asString(c["field"]) == "run.definition_versions.measurement" && asString(c["status"]) != "same" {
			completionReady = false
			break
		}
	}
	compA := asMap(p.left.Summary["completion_rate"])["value"]
	compB := asMap(p.right.Summary["completion_rate"])["value"]
	var compDiff any
	if completionReady && compA != nil && compB != nil {
		compDiff = subScalar(compB, compA)
	}

	result := map[string]any{
		"quality_differences": qualityDifferences(p.left, p.right, qualityReady),
		"mode":                p.chosen,
		"factor":              p.factor,
		"conditions":          p.conditions,
		"eligibility": map[string]any{
			"completion": completionReady, "quality": qualityReady, "performance": false,
		},
		"completion_rate_difference": compDiff,
		"blockers":                   blockers,
		"limitations": []string{
			"performance_environment_and_overhead_binding_pending",
			"no_automatic_winner_or_causal_attribution",
		},
	}
	if p.quantGate != nil {
		result["quantization_qualification"] = p.quantGate
	}
	if p.chosen == "config" && p.canonical == "cache_policy" {
		lims := append([]string(nil), stringSlice(result["limitations"])...)
		lims = append(lims,
			"cache_policy_difference_does_not_require_cache_hits",
			"ordered_probe_warmup_and_request_sequence_scope_only",
		)
		result["limitations"] = lims
	}
	result["definition"] = p.definition
	obsDiff, err := observedDifferences(p.left, p.right, result)
	if err != nil {
		return nil, err
	}
	result["observed_differences"] = obsDiff
	result["calibration_status"] = []map[string]any{
		{"status": "not_supplied", "reasons": []string{"performance_evidence_not_supplied"}},
		{"status": "not_supplied", "reasons": []string{"performance_evidence_not_supplied"}},
	}
	return result, nil
}

type qualityKey struct {
	metricID, statistic string
	category            any
}

func indexQualityMetrics(td *TrialData) map[string]struct {
	key qualityKey
	row map[string]any
} {
	out := map[string]struct {
		key qualityKey
		row map[string]any
	}{}
	for _, m := range asMapSlice(td.Summary["metric_observations"]) {
		mid := asString(m["metric_id"])
		if !strings.HasPrefix(mid, "Q") || m["request_id"] != nil {
			continue
		}
		stat, cat := asString(m["statistic"]), asMap(m["group"])["category"]
		sk := pythonTupleRepr(mid, stat, cat)
		out[sk] = struct {
			key qualityKey
			row map[string]any
		}{key: qualityKey{metricID: mid, statistic: stat, category: cat}, row: m}
	}
	return out
}

func qualityDifferences(left, right *TrialData, eligible bool) []map[string]any {
	a, b := indexQualityMetrics(left), indexQualityMetrics(right)
	keysMap := map[string]qualityKey{}
	for k, v := range a {
		keysMap[k] = v.key
	}
	for k, v := range b {
		keysMap[k] = v.key
	}
	sorted := make([]string, 0, len(keysMap))
	for k := range keysMap {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	rows := make([]map[string]any, 0, len(sorted))
	for _, sk := range sorted {
		key, first, second := keysMap[sk], a[sk].row, b[sk].row
		same := first != nil && second != nil &&
			deepEqualJSON(first["definition_version"], second["definition_version"]) &&
			deepEqualJSON(first["unit"], second["unit"]) &&
			deepEqualJSON(first["source"], second["source"]) &&
			deepEqualJSON(first["layer"], second["layer"])
		known := same && first["value"] != nil && second["value"] != nil
		allowed := eligible && known && first["comparison_eligible"] == true && second["comparison_eligible"] == true
		var leftVal, rightVal, diffVal, unitVal any
		if first != nil {
			leftVal = first["value"]
		}
		if second != nil {
			rightVal = second["value"]
		}
		if allowed {
			diffVal = subScalar(second["value"], first["value"])
		}
		if same {
			unitVal = first["unit"]
		}
		rows = append(rows, map[string]any{
			"metric_id": key.metricID, "statistic": key.statistic, "category": key.category,
			"left": leftVal, "right": rightVal, "difference": diffVal, "eligible": allowed, "unit": unitVal,
		})
	}
	return rows
}
