package analysis

import (
	"slices"
	"sort"
)

const (
	// EngineComparisonV1Definition matches analysis/engine_blocks.py:DEFINITION.
	EngineComparisonV1Definition = "engine-comparison.v1"
	engineComparisonMinBlocks    = 3
)

type engineMetricSpec struct {
	name            string
	metricID        string
	higherIsBetter  bool
	crossJudged     bool
	crossDisplayMsg string
}

var (
	engineBlockMetrics = []engineMetricSpec{
		{"first_content_ms", "L01", false, false, "display_only_first_output_token_not_aligned"},
		{"first_body_text_ms", "L09", false, true, ""},
		{"e2e_ms", "L03", false, false, "display_only_output_length_unmatched"},
		{"output_tokens_per_second", "L04", true, false, "display_only_output_length_unmatched"},
		{"client_decode_interval_ms", "L08", false, true, ""},
	}
	engineSideScopeKeys = []string{"model", "engine", "generation", "conditions", "execution", "safety"}
	structuralColdCache = map[string]string{
		"mlx-lm": "formal_server_no_prompt_cache_reuse",
		"omlx":   "formal_server_no_prompt_cache_reuse",
	}
)

func blockMedians(pairs [][2]map[string]any) map[string]any {
	medians := make(map[string]any, len(engineBlockMetrics))
	for _, spec := range engineBlockMetrics {
		lefts, rights := []any{}, []any{}
		for _, p := range pairs {
			lv, rv := p[0][spec.name], p[1][spec.name]
			if lv != nil && rv != nil {
				lefts = append(lefts, lv)
				rights = append(rights, rv)
			}
		}
		var lMed, rMed, diff any
		if len(lefts) > 0 {
			lMed = pythonMedian(lefts)
			rMed = pythonMedian(rights)
			diff = subScalar(rMed, lMed)
		}
		medians[spec.name] = map[string]any{"left": lMed, "right": rMed, "difference": diff}
	}
	return medians
}

func blockMetricVerdict(spec engineMetricSpec, deltas []any, eligible bool, families [2]string) string {
	if !eligible {
		return "not_eligible"
	}
	if len(deltas) == 0 {
		return "no_clear_difference"
	}
	seenPos, seenNeg := false, false
	for _, d := range deltas {
		if d == nil {
			return "no_clear_difference"
		}
		f, ok := strictFiniteFloat(d)
		if !ok || f == 0 {
			return "no_clear_difference"
		}
		if f > 0 {
			seenPos = true
		} else {
			seenNeg = true
		}
	}
	if seenPos == seenNeg {
		return "no_clear_difference"
	}
	if seenPos == spec.higherIsBetter {
		return families[1]
	}
	return families[0]
}

func buildBlockVerdicts(blockRows []map[string]any, crossFormat, eligible bool, families [2]string) map[string]any {
	out := make(map[string]any, len(engineBlockMetrics))
	for _, spec := range engineBlockMetrics {
		verdict := spec.crossDisplayMsg
		if !crossFormat || spec.crossJudged {
			deltas := make([]any, len(blockRows))
			for i, row := range blockRows {
				deltas[i] = asMap(asMap(row["medians"])[spec.name])["difference"]
			}
			verdict = blockMetricVerdict(spec, deltas, eligible, families)
		}
		out[spec.name] = map[string]any{
			"metric_id":        spec.metricID,
			"higher_is_better": spec.higherIsBetter,
			"verdict":          verdict,
		}
	}
	return out
}

func summarizeStartupVerification(ordered []*TrialData) (map[string]any, bool) {
	trialsWithObs := 0
	var verifiedTotal, observedTotal, mismatchTotal, unverifiedTotal int64
	mismatchKeys := map[string]struct{}{}
	for _, td := range ordered {
		if td == nil || td.Evidence == nil {
			continue
		}
		obs, err := optionalObservation(td.Evidence, "startup_parameters", "pre_idle")
		if err != nil || len(obs) == 0 {
			continue
		}
		trialsWithObs++
		sum := asMap(obs["summary"])
		if n, ok := strictInt(sum["verified_count"]); ok {
			verifiedTotal += n
		}
		if n, ok := strictInt(sum["observed_count"]); ok {
			observedTotal += n
		}
		if n, ok := strictInt(sum["mismatch_count"]); ok {
			mismatchTotal += n
		}
		if n, ok := strictInt(sum["unverified_count"]); ok {
			unverifiedTotal += n
		}
		for _, k := range stringSlice(sum["mismatches"]) {
			mismatchKeys[k] = struct{}{}
		}
	}
	if trialsWithObs == 0 {
		return nil, false
	}
	mismatches := sortedKeys(mismatchKeys)
	sort.Strings(mismatches)
	return map[string]any{
		"trials_verified":  trialsWithObs,
		"verified_count":   verifiedTotal,
		"observed_count":   observedTotal,
		"mismatch_count":   mismatchTotal,
		"unverified_count": unverifiedTotal,
		"mismatches":       mismatches,
	}, mismatchTotal > 0
}

func blockComparisonLimitations(scope string, crossFormat bool, hasStartupMismatch bool) []string {
	lims := []string{
		"client_timings_include_measurement_overhead",
		"effective_parameters_not_verified_native",
		"engine_reported_timings_not_used_for_verdict",
	}
	if hasStartupMismatch {
		lims = append(lims, "startup_parameters_mismatch")
	}
	if scope != "engine_implementation" {
		lims = append(lims, "engine_defaults_not_controlled")
	}
	if crossFormat {
		lims = append(lims,
			"model_format_differs_not_attributable_to_engine",
			"decode_interval_not_matched_by_output_length",
			"first_content_token_not_aligned_across_formats",
		)
	}
	return lims
}

// CompareBlocks orders verified trials by first_event_utc and evaluates engine-comparison.v1,
// matching cli/src/inferyard/analysis/engine_blocks.py:compare_blocks.
func CompareBlocks(blocks []*TrialData) (map[string]any, error) {
	blockers := []string{}
	ordered := append([]*TrialData(nil), blocks...)
	unknownStart := false
	for _, d := range ordered {
		if _, ok := d.FirstEventUTC.(string); !ok {
			unknownStart = true
			break
		}
	}
	if unknownStart {
		blockers = append(blockers, "block_start_time_unknown")
	} else {
		slices.SortStableFunc(ordered, func(a, b *TrialData) int {
			sa, sb := asString(a.FirstEventUTC), asString(b.FirstEventUTC)
			if sa < sb {
				return -1
			}
			if sa > sb {
				return 1
			}
			return 0
		})
	}
	return compareOrderedBlocks(ordered, blockers)
}

// ComparePairedBlocks evaluates engine-comparison.v1 over blocks already in frozen pair order,
// matching cli/src/inferyard/analysis/engine_blocks.py:compare_paired_blocks.
func ComparePairedBlocks(blocks []*TrialData) (map[string]any, error) {
	return compareOrderedBlocks(append([]*TrialData(nil), blocks...), []string{})
}

func compareOrderedBlocks(ordered []*TrialData, blockers []string) (map[string]any, error) {
	left, right := partitionBlockStructure(ordered, &blockers)
	if len(left) == 0 || len(right) == 0 {
		return nil, &EvidenceError{Code: "engine_comparison_requires_two_families"}
	}
	famL := asString(asMap(left[0].Config["engine"])["family"])
	famR := asString(asMap(right[0].Config["engine"])["family"])
	families := [2]string{famL, famR}
	crossFormat := isCrossFormatPair(famL, famR)

	var conditions any
	pairCount := min(len(left), len(right))
	blockRows := make([]map[string]any, 0, pairCount)
	mismatches := []map[string]any{}
	cacheEvidence := map[string]map[string]struct{}{"left": {}, "right": {}}

	for i := range pairCount {
		a, b := left[i], right[i]
		identity, err := CompareTrials(a, b, CompareTrialsOptions{Mode: "engine"})
		if err != nil {
			return nil, err
		}
		if conditions == nil {
			conditions = identity["conditions"]
		}
		for _, blk := range stringSlice(identity["blockers"]) {
			if blk != engineComparisonPending {
				blockers = append(blockers, blk)
			}
		}
		pairs, excluded, unmatched := pairBlockRequests(a, b, &blockers, &mismatches, cacheEvidence, crossFormat)
		row := map[string]any{
			"block": i + 1, "run_ids": []any{a.Run["run_id"], b.Run["run_id"]},
			"paired_requests": len(pairs), "excluded": excluded, "medians": blockMedians(pairs),
		}
		if crossFormat {
			row["output_length_unmatched"] = unmatched
		}
		blockRows = append(blockRows, row)
		if len(pairs) == 0 {
			blockers = append(blockers, "block_without_paired_requests")
		}
	}
	blockers = dedupeStrings(blockers)
	tuning, scope, err := blockTuningComparison(left[0], right[0])
	if err != nil {
		return nil, err
	}
	if crossFormat {
		scope = "engine_and_model_format"
	}
	eligible := len(blockers) == 0
	if conditions == nil {
		conditions = []map[string]any{}
	}
	blockOrder := make([]any, len(ordered))
	for i, d := range ordered {
		blockOrder[i] = d.Run["run_id"]
	}
	leftCache, rightCache := sortedKeys(cacheEvidence["left"]), sortedKeys(cacheEvidence["right"])
	sort.Strings(leftCache)
	sort.Strings(rightCache)
	startupVerif, hasStartupMismatch := summarizeStartupVerification(ordered)
	result := map[string]any{
		"definition":              EngineComparisonV1Definition,
		"families":                []string{famL, famR},
		"difference_direction":    "right_minus_left",
		"block_order":             blockOrder,
		"conditions":              conditions,
		"tuning":                  tuning,
		"scope":                   scope,
		"cache_evidence":          map[string]any{"left": leftCache, "right": rightCache},
		"blocks":                  blockRows,
		"prompt_token_mismatches": mismatches,
		"verdicts":                buildBlockVerdicts(blockRows, crossFormat, eligible, families),
		"eligible":                eligible,
		"blockers":                blockers,
		"limitations":             blockComparisonLimitations(scope, crossFormat, hasStartupMismatch),
	}
	if startupVerif != nil {
		result["startup_parameters_verification"] = startupVerif
	}
	return result, nil
}
