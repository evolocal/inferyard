package analysis

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

const (
	TokenSource            = "apply-template+tokenize:add_special,parse_special"
	TokenBudgetsDefinition = "token-budgets.v2"
)

var (
	timingCodes          = []string{"L01", "L02", "L03", "L04", "L06", "L07"}
	distStats            = []string{"min", "p50", "p95", "max"}
	l05Limits            = []string{"sample_count_is_adjacent_block_intervals", "not_token_itl", "nearest_rank.phase2.v1"}
	nonQualityCategories = []string{"performance", "svg"}
	ThroughputLimits     = []string{"throughput_comparison_gate_pending", "serial_trial_no_concurrency"}
	CacheLimitations     = []string{"includes_probe_and_warmup_history_not_independent_cases", "no_os_cache_or_causal_speedup_claim", "counts_are_engine_reported_not_retokenized_text"}

	metricDefsOnce sync.Once
	metricDefsMap  map[string]dict
	metricDefsErr  error
)

func MetricDefinitions() (map[string]map[string]any, error) {
	metricDefsOnce.Do(func() {
		doc, err := bundles.CatalogueMetrics()
		if err != nil {
			metricDefsErr = err
			return
		}
		metricDefsMap = indexMapsBy(asMapSlice(doc["items"]), "metric_id")
	})
	return metricDefsMap, metricDefsErr
}

type ObservationOpts struct {
	Category, RequestID, Reason, Source string
	Count, Excluded                     int
	Numerator, Denominator              *int
	Limits                              []string
	Comparison                          *bool
	Interval                            *[2]int64
	NotApplicable                       bool
}
type Observations struct {
	Run         map[string]any
	WorkloadID  string
	Evidence    []map[string]any
	Complete    bool
	Definitions map[string]map[string]any
	Items       []map[string]any
}

func NewObservations(run map[string]any, workloadID string, evRefs []map[string]any, complete bool) (*Observations, error) {
	defs, err := MetricDefinitions()
	if err != nil {
		return nil, err
	}
	return &Observations{run, workloadID, nonNilSlice(evRefs), complete, defs, []dict{}}, nil
}

func (o *Observations) Add(code, statistic string, value any, opts ObservationOpts) map[string]any {
	defn, lims, comparison := o.Definitions[code], slices.Clone(opts.Limits), opts.Comparison == nil || *opts.Comparison
	defMismatch := asString(asMap(o.Run["definition_versions"])[pick(strings.HasPrefix(code, "Q"), "scoring", "measurement")]) != asString(defn["definition_version"])
	isLatency := strings.HasPrefix(code, "L")
	lims = appendConds(lims,
		condTag{!o.Complete, "incomplete_trial_subset_only"},
		condTag{defMismatch, "frozen_definition_differs_from_reducer"},
		condTag{isLatency, "performance_comparison_gate_pending"},
	)
	var startNS, endNS any
	if opts.Interval != nil {
		startNS, endNS = opts.Interval[0], opts.Interval[1]
	}
	item := dict{
		"schema_version": SchemaVersion, "metric_id": code, "definition_version": defn["definition_version"],
		"run_id": o.Run["run_id"], "trial_id": o.Run["trial_id"], "request_id": strOrNil(opts.RequestID),
		"group":     dict{"workload_id": o.WorkloadID, "category": strOrNil(opts.Category), "error_category": nil},
		"statistic": statistic, "value": normalizeScalar(value), "unit": defn["unit"], "layer": defn["layer"],
		"source":         firstStr(opts.Source, asString(defn["source"])),
		"status":         pick(opts.NotApplicable, "not_applicable", pick(value == nil, "missing", "derived")),
		"missing_reason": pick[any](value == nil, firstStr(opts.Reason, "no_samples"), nil),
		"sample_count":   opts.Count, "numerator": ptrVal(opts.Numerator), "denominator": ptrVal(opts.Denominator),
		"excluded": opts.Excluded, "sampled_start_ns": startNS, "sampled_end_ns": endNS, "coverage_ratio": nil,
		"comparison_eligible": value != nil && o.Complete && comparison && !defMismatch && !isLatency,
		"limitations":         dedupeStrings(lims), "evidence_refs": o.Evidence,
	}
	o.Items = append(o.Items, item)
	return item
}

func makeDist(n, excl int, minV, p50V, p95V, maxV any) dict {
	return dict{
		"sample_count": n, "excluded": excl, "min": minV, "p50": p50V, "p95": p95V, "max": maxV,
		"quantile_method": "nearest_rank.phase2.v1",
		"p95_reason":      pick[any](n < 20, "insufficient_samples", nil),
		"p95_exploratory": n >= 20 && n < 100,
	}
}

func Distribution(values []float64, excluded ...int) map[string]any {
	excl := 0
	if len(excluded) > 0 {
		excl = excluded[0]
	}
	cp := make([]float64, 0, len(values))
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			excl++
			continue
		}
		cp = append(cp, v)
	}
	sort.Float64s(cp)
	n := len(cp)
	var minV, p50V, p95V, maxV any
	if n > 0 {
		minV, p50V, maxV = cp[0], cp[int(math.Ceil(float64(n)*0.5))-1], cp[n-1]
	}
	if n >= 20 {
		p95V = cp[int(math.Ceil(float64(n)*0.95))-1]
	}
	return makeDist(n, excl, minV, p50V, p95V, maxV)
}

func distFromPrecomputed(count int64, minV, p50V, p95V, maxV any) (dict, bool) {
	if count <= 0 || count > math.MaxInt {
		return Distribution(nil), false
	}
	minF, okMin := strictFiniteFloat(minV)
	p50F, okP50 := strictFiniteFloat(p50V)
	maxF, okMax := strictFiniteFloat(maxV)
	if !okMin || !okP50 || !okMax || minF < 0 || p50F < minF || maxF < p50F {
		return Distribution(nil), false
	}
	var p95 any
	if count >= 20 {
		p95F, okP95 := strictFiniteFloat(p95V)
		if !okP95 || p95F < p50F || p95F > maxF {
			return Distribution(nil), false
		}
		p95 = p95F
	}
	return makeDist(int(count), 0, minF, p50F, p95, maxF), true
}

func RequestTiming(row map[string]any) map[string]any {
	start, end, okSE := intPair(row, "t_send_ns", "t_terminal_ns")
	valid, res := okSE && start >= 0 && start <= end, dict{}
	for _, spec := range [3][3]string{{"L01", "t_first_content_ns", "no_content_event"}, {"L02", "t_first_answer_ns", "no_answer_event"}, {"L03", "t_terminal_ns", "evidence_missing"}} {
		obs, okO := strictInt(row[spec[1]])
		ok := valid && okO && start <= obs && obs <= end
		res[spec[0]] = dict{"value": pick[any](ok, float64(obs-start)/1e6, nil), "unit": "ms", "reason": pick[any](ok, nil, pick(valid && row[spec[1]] == nil, spec[2], "invalid_timing"))}
	}
	tokens, okT := validCompletionTokens(row)
	okL04 := valid && end > start && okT
	res["L04"] = dict{
		"value": pick[any](okL04, float64(tokens)*1e9/float64(max(int64(1), end-start)), nil), "unit": "token/s",
		"reason": pick[any](okL04, nil, "usage_or_positive_duration_missing"), "source": row["token_source"], "scope": row["token_scope"],
	}
	capture, intervals, l05Dist := row["arrival_capture"], []any{}, Distribution(nil)
	var l05Reason any
	switch {
	case capture == nil:
		l05Reason = "evidence_missing"
	case !isTruthy(asMap(capture)["streaming"]):
		l05Reason = "not_streaming"
	case row["block_intervals"] != nil:
		bi := asMap(row["block_intervals"])
		if bi == nil {
			l05Reason = "invalid_timing"
		} else if cnt, okCnt := strictInt(bi["count"]); !okCnt {
			l05Reason = "invalid_timing"
		} else if cnt <= 0 {
			l05Reason = "insufficient_blocks"
		} else if dist, ok := distFromPrecomputed(cnt, bi["min_ms"], bi["p50_ms"], bi["p95_ms"], bi["max_ms"]); !ok {
			l05Reason = "invalid_timing"
		} else {
			l05Dist = dist
		}
	case row["block_arrivals"] == nil:
		l05Reason = "insufficient_blocks"
	default:
		arrivals, okArr := sliceOfMaps(row["block_arrivals"])
		switch {
		case !okArr:
			l05Reason = "invalid_timing"
		case len(arrivals) < 2:
			l05Reason = "insufficient_blocks"
		default:
			ivs, floats := make([]any, 0, len(arrivals)-1), make([]float64, 0, len(arrivals)-1)
			prev, okPrev := strictInt(arrivals[0]["monotonic_ns"])
			validArr := okPrev && prev >= 0
			for i := 1; validArr && i < len(arrivals); i++ {
				cur, okCur := strictInt(arrivals[i]["monotonic_ns"])
				if !okCur || cur < prev {
					validArr = false
					break
				}
				d := float64(cur-prev) / 1e6
				ivs, floats = append(ivs, d), append(floats, d)
				prev = cur
			}
			if !validArr {
				l05Reason = "invalid_timing"
			} else {
				intervals = ivs
				l05Dist = Distribution(floats)
			}
		}
	}
	res["L05"] = dict{"unit": "ms", "reason": l05Reason, "intervals": intervals, "distribution": l05Dist, "source": pick[any](isTruthy(capture), "decoded_delta", nil)}
	maps.Copy(res, timing.EngineRates(row))
	return res
}

func collectTimingVals(timings []dict, code string) ([]float64, map[string]int) {
	vals, missing := make([]float64, 0, len(timings)), map[string]int{}
	for _, t := range timings {
		m := asMap(t[code])
		if f, ok := strictFiniteFloat(m["value"]); m["value"] != nil && ok {
			vals = append(vals, f)
		}
		if isTruthy(m["reason"]) {
			missing[fmtScalarStr(m["reason"])]++
		}
	}
	return vals, missing
}

func SummarizePerformance(requests []map[string]any) map[string]any {
	byCat := groupMapsBy(requests, func(r dict) string { return fmtScalarStr(r["category"]) })
	groups := make(dict, len(byCat))
	for cat, rows := range byCat {
		completed := filterSlice(rows, func(r dict) bool { return asString(r["execution_state"]) == "completed" })
		failed := filterSlice(rows, func(r dict) bool { return asString(r["execution_state"]) == "failed" })
		timings := mapSlice(completed, RequestTiming)
		metrics := dict{}
		for _, code := range timingCodes {
			vals, missing := collectTimingVals(timings, code)
			reasons := make(dict, len(missing))
			for k, v := range missing {
				reasons[k] = v
			}
			out := Distribution(vals, len(rows)-len(vals))
			out["unit"], out["missing_reasons"] = pick(strIn(code, "L04", "L06", "L07"), "token/s", "ms"), reasons
			metrics[code] = out
		}
		l05List := make([]dict, len(completed))
		for i, r := range completed {
			entry := shallowCopyMap(asMap(timings[i]["L05"]))
			entry["request_id"] = r["request_id"]
			l05List[i] = entry
		}
		metrics["L05"] = l05List
		timeoutCnt, failCats := 0, dict{}
		failFirst := mapSlice(failed, func(r dict) dict {
			if asString(r["error_category"]) == "total_timeout" {
				timeoutCnt++
			}
			incMap(failCats, fmtScalarStr(r["error_category"]))
			tm := RequestTiming(r)
			return dict{"request_id": r["request_id"], "L01": tm["L01"], "L02": tm["L02"]}
		})
		groups[cat] = dict{
			"metrics": metrics, "planned": len(rows), "completed": len(completed), "failed": len(failed),
			"timeout_count": timeoutCnt, "failure_categories": failCats, "failed_first_events": failFirst,
		}
	}
	return groups
}

func SummarizeQuality(cases, requests []map[string]any, complete bool) (map[string]any, error) {
	type catCounts struct{ valid, passed, unscorable, excluded int }
	byID, groups := make(map[string]dict, len(cases)), map[string]*catCounts{}
	for _, c := range cases {
		byID[asString(c["case_id"])] = c
		if cat := fmtScalarStr(c["category"]); !slices.Contains(nonQualityCategories, cat) && groups[cat] == nil {
			groups[cat] = &catCounts{}
		}
	}
	if len(byID) != len(cases) {
		return nil, &ContractError{Field: "quality.cases", Reason: "duplicate case_id"}
	}
	seen, qualityComplete := map[string]bool{}, complete
	for _, req := range requests {
		cid := asString(req["case_id"])
		c, ok := byID[cid]
		if seen[cid] || !ok {
			return nil, &ContractError{Field: pick(seen[cid], "quality.requests", "quality.case_id"), Reason: pick(seen[cid], "duplicate case in a single trial", "unknown case")}
		}
		seen[cid] = true
		cat := asString(c["category"])
		if slices.Contains(nonQualityCategories, cat) {
			continue
		}
		g, st := groups[cat], asString(req["execution_state"])
		if !strIn(st, "completed", "failed") {
			g.excluded, qualityComplete = g.excluded+1, false
			continue
		}
		g.valid++
		score := pick[dict](st == "completed", asMap(req["score"]), nil)
		if score != nil {
			if err := ValidateScoreDocument(score); err != nil {
				return nil, err
			}
			if asString(score["category"]) != cat {
				return nil, &ContractError{Field: "quality.score", Reason: "score category differs from frozen task"}
			}
		}
		if st == "completed" && (score == nil || asString(score["quality_state"]) == "unscorable") {
			g.unscorable, qualityComplete = g.unscorable+1, false
		} else if asString(score["quality_state"]) == "pass" {
			g.passed++
		}
	}
	for cid, c := range byID {
		if cat := asString(c["category"]); !seen[cid] && !slices.Contains(nonQualityCategories, cat) {
			groups[cat].excluded, qualityComplete = groups[cat].excluded+1, false
		}
	}
	reason, q01 := pick(qualityComplete, "", "incomplete_run"), make(dict, len(groups))
	for cat, g := range groups {
		q01[cat] = dict{"valid": g.valid, "passed": g.passed, "unscorable": g.unscorable, "excluded": g.excluded, "rate": Rate(g.passed, g.valid, g.excluded, reason)}
	}
	rateOf := func(cat string) dict {
		if g := asMap(q01[cat]); g != nil {
			return asMap(g["rate"])
		}
		return Rate(0, 0, 0, "")
	}
	return dict{"Q01": q01, "Q06": rateOf("qa"), "Q07": rateOf("math")}, nil
}

func appendMissingLimits(lims []string, missing map[string]int) []string {
	for _, k := range sortedKeys(missing) {
		lims = append(lims, fmt.Sprintf("missing:%s:%d", k, missing[k]))
	}
	return lims
}

func addDistObs(out *Observations, code, statPrefix string, stats dict, count, excluded int, baseReason, cat, src string, baseLims []string, nilWhenZero bool) {
	for _, stat := range distStats {
		lims := appendConds(slices.Clone(baseLims), condTag{stat == "p95" && asBool(stats["p95_exploratory"]), "exploratory_p95"})
		miss := pick(stat == "p95" && count < 20 && (baseReason == "" || !nilWhenZero), "insufficient_samples", baseReason)
		out.Add(code, statPrefix+stat, pick(!nilWhenZero || count > 0, stats[stat], nil), ObservationOpts{
			Category: cat, Count: count, Excluded: excluded, Reason: miss, Source: src, Limits: lims,
		})
	}
}

func BuildObservations(run map[string]any, workloadID string, cases, requests, evRefs []map[string]any, complete, repeated bool) ([]map[string]any, error) {
	out, err := NewObservations(run, workloadID, evRefs, complete)
	if err != nil {
		return nil, err
	}
	byID, byCat := indexMapsBy(cases, "case_id"), groupMapsBy(requests, func(r dict) string { return asString(r["category"]) })
	for _, cat := range sortedKeys(byCat) {
		rows := byCat[cat]
		if !repeated && cat != "svg" {
			if cat == "performance" {
				out.Add("Q01", "whole_case_pass_rate", nil, ObservationOpts{Category: cat, Reason: "performance_task_without_quality_score", NotApplicable: true})
			} else {
				quality, err := SummarizeQuality(mapSlice(rows, func(r dict) dict { return byID[asString(r["case_id"])] }), rows, complete)
				if err != nil {
					return nil, err
				}
				rate := asMap(asMap(asMap(quality["Q01"])[cat])["rate"])
				num, den := int(intOf(rate["numerator"])), int(intOf(rate["denominator"]))
				out.Add("Q01", "pass_rate", rate["value"], ObservationOpts{
					Category: cat, Count: den, Excluded: int(intOf(rate["excluded"])),
					Numerator: &num, Denominator: &den, Reason: asString(rate["reason"]),
				})
			}
		}
		addTimingObs(out, rows, cat)
	}
	if repeated {
		for _, item := range out.Items {
			item["limitations"] = append(item["limitations"].([]string), "repeated_probes_not_independent_cases")
		}
	}
	return out.Items, nil
}

func addTimingObs(out *Observations, rows []dict, cat string) {
	var compTimings []dict
	for _, row := range filterSlice(rows, func(r dict) bool { return isTruthy(r["request_id"]) }) {
		tm, success := RequestTiming(row), asString(row["execution_state"]) == "completed"
		if success {
			compTimings = append(compTimings, tm)
		}
		var interval *[2]int64
		if s, e, ok := intPair(row, "t_send_ns", "t_terminal_ns"); ok {
			interval = &[2]int64{s, e}
		}
		block, stats := asMap(tm["L05"]), asMap(asMap(tm["L05"])["distribution"])
		sc := int(intOf(stats["sample_count"]))
		for _, stat := range distStats {
			reason := firstStr(pick(!success, "request_not_completed", ""), asString(block["reason"]), pick(stat == "p95", asString(stats["p95_reason"]), ""))
			out.Add("L05", "within_request_"+stat, pick(success, stats[stat], nil), ObservationOpts{
				Category: cat, RequestID: asString(row["request_id"]), Count: sc, Reason: reason, Interval: interval, Source: "decoded_delta_arrivals", Limits: l05Limits,
			})
		}
	}
	for _, code := range timingCodes {
		vals, missing := collectTimingVals(compTimings, code)
		addDistObs(out, code, "", Distribution(vals), len(vals), len(rows)-len(vals), "no_valid_completed_samples", cat, "",
			appendMissingLimits([]string{"nearest_rank.phase2.v1"}, missing), false)
	}
}

type ThroughputInput struct {
	Run, Thresholds map[string]any
	WorkloadID      string
	Evidence        []map[string]any
	Complete        bool
}

func ThroughputObservations(inputs ThroughputInput, requests []map[string]any) ([]map[string]any, error) {
	out, err := NewObservations(inputs.Run, inputs.WorkloadID, inputs.Evidence, inputs.Complete)
	if err != nil {
		return nil, err
	}
	var minSend, maxTerm *int64
	var tokenSum int64
	sent, anyNA, missingN, accepted, completedN, indet := 0, false, 0, 0, 0, map[string]int{}
	var maxMS float64
	hasValidThreshold, threshReason := false, ""
	if inputs.Thresholds == nil {
		threshReason = "thresholds_not_preregistered"
	} else if rawMax, exists := inputs.Thresholds["e2e_latency_ms_max"]; !exists || rawMax == nil {
		threshReason = "thresholds_not_preregistered"
	} else if v, ok := strictFiniteFloat(rawMax); !ok || v <= 0 {
		threshReason = "invalid_goodput_threshold"
	} else {
		maxMS, hasValidThreshold = v, true
	}
	for _, r := range requests {
		if s, ok := strictInt(r["t_send_ns"]); ok {
			sent++
			if minSend == nil || s < *minSend {
				minSend = &s
			}
		}
		if t, ok := strictInt(r["t_terminal_ns"]); ok {
			updateMaxInt64(&maxTerm, t)
		}
		anyNA = anyNA || asString(r["quality_state"]) == "not_applicable"
		if asString(r["execution_state"]) != "completed" {
			continue
		}
		completedN++
		if c, ok := validCompletionTokens(r); ok {
			tokenSum += c
		} else {
			missingN++
		}
		if hasValidThreshold {
			st := asString(r["quality_state"])
			if lat, hasLat := strictFiniteFloat(asMap(RequestTiming(r)["L03"])["value"]); st != "fail" && !(hasLat && lat > maxMS) {
				if st == "pass" && hasLat {
					accepted++
				} else {
					indet[pick(st == "pass", "latency_missing", "quality_unscorable")]++
				}
			}
		}
	}
	winReason := ""
	switch {
	case minSend == nil:
		winReason = "no_formal_requests"
	case maxTerm == nil || *minSend < 0 || *maxTerm <= *minSend:
		winReason = "terminal_window_unavailable"
	}
	seconds := float64(deref(maxTerm)-deref(minSend)) / 1e9
	if winReason == "" && (seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0)) {
		winReason = "terminal_window_unavailable"
	}
	out.Add("N01", "requests_per_second", pick[any](winReason == "", float64(completedN)/seconds, nil),
		ObservationOpts{Count: sent, Reason: winReason, Comparison: ptr(false), Limits: ThroughputLimits})
	n04Reason := firstStr(winReason, pick(missingN > 0, "output_token_counts_incomplete", ""), pick(completedN == 0, "no_completed_requests", ""))
	out.Add("N04", "output_tokens_per_second", pick[any](n04Reason == "", float64(tokenSum)/seconds, nil), ObservationOpts{
		Count: completedN - missingN, Excluded: missingN, Reason: n04Reason, Source: "endpoint.usage/completion_tokens_over_batch_window", Comparison: ptr(false),
		Limits: appendConds(slices.Clone(ThroughputLimits), condTag{missingN > 0, "output_token_counts_incomplete"}),
	})
	n02Reason := firstStr(winReason, pick(anyNA, "quality_not_applicable", ""), threshReason, pick(len(indet) > 0, "goodput_indeterminable", ""))
	out.Add("N02", "goodput_per_second", pick[any](n02Reason == "", float64(accepted)/seconds, nil),
		ObservationOpts{Count: sent, Reason: n02Reason, Comparison: ptr(false), Limits: appendMissingLimits(slices.Clone(ThroughputLimits), indet)})
	return out.Items, nil
}

func InterTokenObservations(run map[string]any, workloadID string, requests, evRefs []map[string]any, complete bool, pooledSummaries ...map[string]any) ([]map[string]any, error) {
	out, err := NewObservations(run, workloadID, evRefs, complete)
	if err != nil {
		return nil, err
	}
	var pooled dict
	if len(pooledSummaries) > 0 {
		if _, ok := pooledSummaries[0]["interval_count"]; ok {
			pooled = pooledSummaries[0]
		}
	}
	var reasons []string
	var intervals []float64
	var inlineDists []dict
	failed, hasZero, missing := 0, false, map[string]int{}
	for _, r := range requests {
		if st := asString(r["execution_state"]); st != "completed" {
			if st == "failed" {
				failed++
			}
			continue
		}
		l05 := asMap(RequestTiming(r)["L05"])
		reason := asString(l05["reason"])
		reasons = append(reasons, reason)
		if reason != "" {
			missing[pick(reason == "evidence_missing", "arrival_capture_missing", reason)]++
		}
		if pooled != nil {
			continue
		}
		if rawIvs, ok := l05["intervals"].([]any); ok && len(rawIvs) > 0 {
			for _, rv := range rawIvs {
				if f, okF := strictFiniteFloat(rv); okF && f >= 0 {
					intervals, hasZero = append(intervals, f), hasZero || f == 0
				}
			}
		} else if dist := asMap(l05["distribution"]); reason == "" && intOf(dist["sample_count"]) > 0 {
			inlineDists = append(inlineDists, dist)
		}
	}
	stats, ivCount, pooledInvalid := Distribution(nil), 0, false
	switch {
	case pooled != nil:
		c64, okCnt := strictInt(pooled["interval_count"])
		switch {
		case !okCnt || c64 < 0:
			pooledInvalid = true
		case c64 > 0:
			if dist, ok := distFromPrecomputed(c64, pooled["min_ms"], pooled["p50_ms"], pooled["p95_ms"], pooled["max_ms"]); ok {
				ivCount, stats = int(c64), dist
				mv, okMin := strictFiniteFloat(stats["min"])
				hasZero = hasZero || (okMin && mv == 0)
			} else {
				pooledInvalid = true
			}
		}
	case len(intervals) > 0:
		stats, ivCount = Distribution(intervals), len(intervals)
	case len(inlineDists) == 1:
		stats, ivCount = inlineDists[0], int(intOf(inlineDists[0]["sample_count"]))
		mv, ok := strictFiniteFloat(stats["min"])
		hasZero = hasZero || (ok && mv == 0)
	}
	reason := ""
	if ivCount == 0 {
		if pooledInvalid {
			reason = "invalid_timing"
		} else {
			anyCaptured := slices.ContainsFunc(reasons, func(r string) bool { return r != "evidence_missing" })
			anyOther := slices.ContainsFunc(reasons, func(r string) bool { return r != "evidence_missing" && r != "not_streaming" })
			allInvalid := len(reasons) > 0 && !slices.ContainsFunc(reasons, func(r string) bool { return r != "invalid_timing" })
			reason = pick(len(reasons) == 0, "no_completed_requests", pick(!anyCaptured, "arrival_capture_missing", pick(!anyOther, "not_streaming", pick(allInvalid, "invalid_timing", "insufficient_blocks"))))
		}
	}
	baseLims := appendMissingLimits(appendConds([]string{"sample_unit_is_block_interval_not_request", "not_token_itl"},
		condTag{hasZero, "arrival_timestamps_batched"}, condTag{failed > 0, fmt.Sprintf("missing:failed:%d", failed)},
	), missing)
	addDistObs(out, "L05", "pooled_", stats, ivCount, 0, reason, "", "decoded_delta_arrivals", baseLims, true)
	return out.Items, nil
}

func pyIsSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) || r == 0x2028 || r == 0x2029
}
func trimThinkPrefix(text string) (body, tagOnly bool) {
	const openTag, closeTag = "<think>", "</think>"
	s := strings.TrimLeftFunc(text, pyIsSpace)
	switch {
	case s == "" || s == openTag:
		return false, true
	case strings.HasPrefix(openTag, s):
		return false, false
	case !strings.HasPrefix(s, openTag):
		return true, false
	}
	after := strings.TrimLeftFunc(s[len(openTag):], pyIsSpace)
	switch {
	case after == "" || strings.TrimRightFunc(after, pyIsSpace) == closeTag:
		return false, true
	case strings.HasPrefix(closeTag, after):
		return false, false
	case strings.HasPrefix(after, closeTag):
		return strings.TrimLeftFunc(after[len(closeTag):], pyIsSpace) != "", false
	default:
		return true, false
	}
}

func FirstBodyTimes(events []map[string]any) map[string]int64 {
	texts, found, pending := map[string]string{}, map[string]int64{}, map[string]int64{}
	for _, ev := range events {
		et, key := asString(ev["event_type"]), asString(ev["request_id"])
		if _, done := found[key]; !strIn(et, "content", "reasoning") || key == "" || done {
			continue
		}
		ns := intOf(ev["monotonic_ns"])
		texts[key] += asString(asMap(ev["data"])["text"])
		if body, tagOnly := trimThinkPrefix(texts[key]); body {
			found[key] = ns
			delete(pending, key)
		} else if _, has := pending[key]; !has && !tagOnly {
			pending[key] = ns
		}
	}
	for k, ns := range pending {
		if _, tagOnly := trimThinkPrefix(texts[k]); !tagOnly {
			found[k] = ns
		}
	}
	return found
}

func AttachFirstBody(trial *TrialData, events []map[string]any) {
	if trial == nil {
		return
	}
	found := FirstBodyTimes(events)
	trial.Requests = mapSlice(trial.Requests, func(row dict) dict {
		cp := shallowCopyMap(row)
		ns, ok := found[asString(row["request_id"])]
		cp["t_first_body_ns"] = pick[any](ok, ns, nil)
		return cp
	})
}

func BindTokenCounts(selected []string, budgets any, outputBudget int64, source ...string) (map[string]map[string]any, error) {
	if budgets == nil {
		return map[string]dict{}, nil
	}
	src := TokenSource
	if len(source) > 0 {
		src = source[0]
	}
	m, ok := budgets.(dict)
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
	seen, formal, formalIDs := map[pairKey]bool{}, make([]dict, 0, len(selected)), make([]string, 0, len(selected))
	for _, entry := range entries {
		b, okB := entry["budget"].(dict)
		phase, okP := entry["phase"].(string)
		cs := asString(entry["case_id"])
		if len(entry) != 3 || !okB || !okP || !strIn(phase, "probe", "warmup", "formal") || (phase == "formal" && cs == "") || (phase != "formal" && entry["case_id"] != nil) {
			return nil, &EvidenceError{Code: "token_budget_entry_invalid"}
		}
		pk := pairKey{phase: phase, cid: cs, hasCID: phase == "formal"}
		if seen[pk] {
			return nil, &EvidenceError{Code: "token_budget_inventory_mismatch"}
		}
		seen[pk] = true
		if phase == "formal" {
			formal, formalIDs = append(formal, b), append(formalIDs, cs)
		}
	}
	if !slices.Equal(formalIDs, selected) {
		return nil, &EvidenceError{Code: "template_token_inventory_mismatch"}
	}
	res := map[string]dict{}
	for i, cid := range selected {
		b := formal[i]
		if b == nil {
			return nil, &EvidenceError{Code: "invalid_template_token_record"}
		}
		if inTok, outBud, okIO := intPair(b, "input_tokens", "output_budget"); asString(b["verification"]) == "verified" && asString(b["source"]) == src && okIO && inTok >= 0 && outBud == outputBudget && IsHex(b["template_prompt_sha256"], 64) {
			res[cid] = dict{"actual_input_tokens": inTok, "template_prompt_sha256": asString(b["template_prompt_sha256"])}
		}
	}
	return res, nil
}

func CheckInputTarget(workload map[string]any, selected []string, counts map[string]map[string]any) map[string]any {
	target, tol := normalizeScalar(workload["input_target_tokens"]), intOf(workload["input_tolerance_tokens"])
	if target == nil {
		return dict{"status": "not_requested", "target_tokens": nil, "tolerance_tokens": tol, "cases": []dict{}}
	}
	targetInt, hasUnv, hasMis := intOf(target), false, false
	cases := mapSlice(selected, func(cid string) dict {
		var actual any
		status := "unverified"
		if n, okN := strictInt(asMap(counts[cid])["actual_input_tokens"]); okN {
			diff := n - targetInt
			actual, status = n, pick(diff >= -tol && diff <= tol, "matched", "mismatch")
		}
		hasUnv, hasMis = hasUnv || status == "unverified", hasMis || status == "mismatch"
		return dict{"case_id": cid, "actual_input_tokens": actual, "status": status}
	})
	return dict{"status": pick(hasUnv, "unverified", pick(hasMis, "mismatch", "matched")), "target_tokens": target, "tolerance_tokens": tol, "cases": cases}
}

const maxDurationWindows = 100_000

func secondsToPositiveNS(raw any) (int64, bool) {
	sec, ok := strictFiniteFloat(raw)
	if !ok || sec <= 0 {
		return 0, false
	}
	ns := sec * 1e9
	if math.IsNaN(ns) || math.IsInf(ns, 0) || ns < 1 || ns >= float64(math.MaxInt64) {
		return 0, false
	}
	v := int64(ns)
	return v, v > 0
}

func secondsToNonNegNS(raw any) (int64, bool) {
	if raw == nil {
		return 0, true
	}
	sec, ok := strictFiniteFloat(raw)
	if !ok || sec < 0 {
		return 0, false
	}
	ns := sec * 1e9
	if math.IsNaN(ns) || math.IsInf(ns, 0) || ns >= float64(math.MaxInt64) {
		return 0, false
	}
	return int64(ns), true
}

func SummarizeWindows(protocol map[string]any, caseOrder []string, startNS int64, requests []map[string]any) (map[string]any, error) {
	width, okW := secondsToPositiveNS(protocol["window_seconds"])
	dur, okD := secondsToPositiveNS(protocol["duration_seconds"])
	if !okW || !okD || startNS < 0 || dur > math.MaxInt64-startNS || len(caseOrder) == 0 || (dur-1)/width+1 > maxDurationWindows {
		return nil, evidence.NewEvidenceError("invalid_duration_window")
	}
	if hasDupStrings(caseOrder) {
		return nil, evidence.NewEvidenceError("duplicate_duration_probe")
	}
	caseSet, reqIDs := toStrSet(caseOrder...), map[any]bool{}
	for _, r := range requests {
		if err := firstEvidenceErr(condTag{reqIDs[r["request_id"]], "duplicate_duration_attempt"}, condTag{!caseSet.has(asString(r["case_id"])), "unknown_duration_probe"}); err != nil {
			return nil, err
		}
		reqIDs[r["request_id"]] = true
	}
	endNS := startNS + dur
	minComp, windows, baseline, idx := intOf(protocol["min_completed_per_case_per_window"]), []dict{}, dict{}, 0
	for left := startNS; left < endNS; {
		right := endNS
		if width < endNS-left {
			right = left + width
		}
		groups := mapSlice(caseOrder, func(cid string) dict {
			cands, rows, failed, validExec, cross, execStates := 0, 0, 0, 0, 0, dict{}
			var durs []any
			for _, r := range requests {
				tSend, okS := strictInt(r["t_send_ns"])
				if asString(r["case_id"]) != cid || !okS || tSend < left || tSend >= right {
					continue
				}
				cands++
				st := asString(r["execution_state"])
				incMap(execStates, st)
				if st == "failed" {
					failed, validExec = failed+1, validExec+1
				} else if st == "completed" {
					validExec++
				}
				if tTerm, okT := strictInt(r["t_terminal_ns"]); okT && tSend <= tTerm {
					rows++
					if st == "completed" {
						durs = append(durs, tTerm-tSend)
						if tTerm > right {
							cross++
						}
					}
				}
			}
			enough := int64(len(durs)) >= minComp
			latency := pick[any](enough, pythonMedian(durs), nil)
			if idx == 0 {
				baseline[cid] = latency
			}
			ref := baseline[cid]
			return dict{
				"case_id": cid, "started": cands, "completed_in_send_cohort": len(durs),
				"unfinished_or_invalid_timing": cands - rows, "cross_boundary_completed": cross,
				"failed": failed, "valid_executed": validExec, "execution_states": execStates,
				"median_latency_ns": latency, "baseline_latency_ns": ref,
				"latency_drift_ratio":   pick[any](latency != nil && isTruthy(ref), floatOf(latency)/max(1e-300, floatOf(ref))-1.0, nil),
				"latency_difference_ns": pick[any](latency != nil && ref != nil, subScalar(latency, ref), nil),
				"missing_reason":        pick[any](!enough, "insufficient_completed_per_case", pick[any](!isTruthy(ref), "initial_window_baseline_unavailable", nil)),
			}
		})
		windows, idx = append(windows, dict{"index": idx, "start_ns": left, "end_ns": right, "full_width": right-left == width, "cases": groups}), idx+1
		if width >= endNS-left {
			break
		}
		left += width
	}
	return dict{
		"windows": windows, "independent_cases": len(caseOrder),
		"limitations": []string{"repeated_probes_are_not_independent_cases", "send_time_cohorts_include_full_cross_window_latency", "observed_latency_drift_is_not_causal_throttling_evidence"},
	}, nil
}

func DurationSummary(protocol map[string]any, order []string, events, requests []map[string]any) (map[string]any, error) {
	var starts, ends, admissions []dict
	for _, e := range events {
		switch asString(e["event_type"]) {
		case "duration_started":
			starts = append(starts, e)
		case "duration_closed":
			ends = append(ends, e)
		case "request_started":
			if asString(e["phase"]) == "formal" {
				admissions = append(admissions, e)
			}
		}
	}
	if len(starts) > 1 || len(ends) > 1 || ((len(ends) > 0 || len(admissions) > 0) && len(starts) == 0) {
		return nil, evidence.NewEvidenceError("invalid_duration_window_sequence")
	}
	if len(starts) == 0 {
		return dict{"window_completed": false, "reason": "window_not_started", "windows": []dict{}}, nil
	}
	startEv, startData := starts[0], asMap(starts[0]["data"])
	left, okLeft := strictInt(startData["start_ns"])
	durNS, okDur := secondsToPositiveNS(protocol["duration_seconds"])
	drainNS, okDrain := secondsToNonNegNS(protocol["drain_timeout_seconds"])
	if !okLeft || left < 0 || !okDur || !okDrain || durNS > math.MaxInt64-left || drainNS > math.MaxInt64-(left+durNS) {
		return nil, evidence.NewEvidenceError("invalid_duration_window")
	}
	maxReq, startSeq := intOf(protocol["max_requests"]), intOf(startEv["seq"])
	deadline, drain := left+durNS, left+durNS+drainNS
	if err := firstEvidenceErr(
		condTag{intOf(startEv["monotonic_ns"]) != left || intOf(startData["admission_deadline_ns"]) != deadline || intOf(startData["drain_deadline_ns"]) != drain || intOf(startData["request_limit"]) != maxReq, "duration_window_differs_from_protocol"},
		condTag{int64(len(admissions)) > maxReq, "duration_request_limit_exceeded"},
		condTag{slices.ContainsFunc(admissions, func(e dict) bool {
			m := intOf(e["monotonic_ns"])
			return intOf(e["seq"]) <= startSeq || m < left || m >= deadline
		}), "duration_admission_outside_window"},
	); err != nil {
		return nil, err
	}
	winSum, err := SummarizeWindows(protocol, order, left, requests)
	if err != nil {
		return nil, err
	}
	res := dict{"admitted_requests": len(admissions), "window_completed": false, "reason": "window_close_missing"}
	for k, v := range startData {
		res[k] = normalizeScalar(v)
	}
	maps.Copy(res, winSum)
	wins := asMapSlice(res["windows"])
	res["probe_coverage_complete"] = len(wins) > 0 && !slices.ContainsFunc(wins, func(w dict) bool {
		return slices.ContainsFunc(asMapSlice(w["cases"]), func(c dict) bool { return c["median_latency_ns"] == nil })
	})
	if len(ends) == 0 {
		return res, nil
	}
	endEv, endData := ends[0], asMap(ends[0]["data"])
	endSeq, closedNS, retReqs, compReqs := intOf(endEv["seq"]), intOf(endData["closed_ns"]), intOf(endData["returned_requests"]), intOf(endData["completed_requests"])
	if endSeq <= startSeq || closedNS != intOf(endEv["monotonic_ns"]) || retReqs > int64(len(admissions)) || compReqs > retReqs ||
		slices.ContainsFunc(admissions, func(e dict) bool { return intOf(e["seq"]) >= endSeq }) {
		return nil, evidence.NewEvidenceError("invalid_duration_close")
	}
	reason := asString(endData["reason"])
	res["reason"], res["closed_ns"] = reason, closedNS
	if reason == "duration_elapsed" {
		keys := make(map[any]bool, len(admissions))
		for _, e := range admissions {
			keys[e["request_id"]] = true
		}
		actualComp := int64(len(filterSlice(requests, func(r dict) bool { return asString(r["execution_state"]) == "completed" })))
		allValid := !slices.ContainsFunc(requests, func(r dict) bool { return !strIn(asString(r["execution_state"]), "completed", "failed") })
		if err := firstEvidenceErr(
			condTag{slices.ContainsFunc(events, func(e dict) bool { return keys[e["request_id"]] && intOf(e["seq"]) >= endSeq }), "duration_response_after_close"},
			condTag{closedNS < deadline || closedNS > drain || retReqs != int64(len(admissions)) || compReqs != actualComp || !allValid, "duration_success_without_complete_window"},
		); err != nil {
			return nil, err
		}
		res["window_completed"] = true
	}
	return res, nil
}

func ObserveCache(records []map[string]any, state string, buildVerified, requested bool) map[string]any {
	final := filterSlice(records, func(r dict) bool { return asBool(r["final"]) })
	var rec dict
	if len(final) == 1 {
		rec = final[0]
	}
	specBool, okSpec := rec["speculative"].(bool)
	reason := firstCond(
		condTag{state != "completed", "request_not_completed"},
		condTag{!buildVerified, "engine_build_unverified"},
		condTag{len(final) == 0, "final_engine_timings_missing"},
		condTag{len(final) != 1, "ambiguous_engine_timings"},
		condTag{asString(rec["definition"]) != timing.Definition, "engine_timing_definition_unknown"},
		condTag{isTruthy(rec["missing_reason"]), asString(rec["missing_reason"])},
		condTag{!okSpec || specBool, "speculative_timing_scope_unverified"},
		condTag{!IsNonNegInt(rec["cache_n"], math.MaxInt64) || !IsNonNegInt(rec["prompt_n"], math.MaxInt64), "invalid_engine_counts"},
	)
	c, p, ok := intOf(rec["cache_n"]), intOf(rec["prompt_n"]), reason == ""
	return dict{
		"requested_reuse": requested, "cached_prompt_tokens": pick[any](ok, c, nil), "processed_prompt_tokens": pick[any](ok, p, nil),
		"reuse_observed": pick[any](ok, c > 0, nil), "policy_consistent": pick[any](ok, requested || c == 0, nil),
		"missing_reason": strOrNil(reason), "source": timing.Definition,
	}
}

func CacheSeries(events []map[string]any, cfg map[string]any, requests []map[string]any, buildVerified bool) map[string]any {
	var starts []dict
	ends, timings := map[string]dict{}, map[string][]dict{}
	for _, ev := range events {
		switch asString(ev["event_type"]) {
		case "request_started":
			starts = append(starts, ev)
		case "request_finished":
			ends[asString(ev["request_id"])] = asMap(ev["data"])
		case "engine_timings":
			rid := asString(ev["request_id"])
			timings[rid] = append(timings[rid], asMap(ev["data"]))
		}
	}
	enabled, rows := asString(asMap(cfg["conditions"])["cache_policy"]) == "enabled", make([]dict, 0, len(starts)+len(requests))
	addRow := func(recs []dict, st string, reqReuse bool, ord, rid, phase, cid any) {
		row := ObserveCache(recs, st, buildVerified, reqReuse)
		row["ordinal"], row["request_id"], row["phase"], row["case_id"], row["execution_state"] = ord, rid, phase, cid, st
		rows = append(rows, row)
	}
	for i, ev := range starts {
		rid := asString(ev["request_id"])
		addRow(timings[rid], firstStr(asString(ends[rid]["execution_state"]), "unfinished"), enabled && i != 0, i+1, ev["request_id"], ev["phase"], asMap(ev["data"])["case_id"])
	}
	for _, req := range filterSlice(requests, func(r dict) bool { return asString(r["execution_state"]) == "not_executed" }) {
		addRow(nil, "not_executed", enabled, nil, req["request_id"], "formal", req["case_id"])
	}
	knownCnt := len(filterSlice(rows, func(r dict) bool { return r["missing_reason"] == nil }))
	anyIncons := slices.ContainsFunc(rows, func(r dict) bool { b, ok := r["policy_consistent"].(bool); return ok && !b })
	var initNoReuse any
	if len(starts) > 0 && rows[0]["missing_reason"] == nil {
		initNoReuse = intOf(rows[0]["cached_prompt_tokens"]) == 0
	}
	return dict{
		"definition": "observed_prefix_reuse_sequence.v1", "rows": rows, "planned_formal_requests": len(requests),
		"started_requests": len(starts), "observed_requests": knownCnt, "missing_requests": len(rows) - knownCnt,
		"policy_consistent":         pick[any](anyIncons, false, pick[any](len(rows) > 0 && knownCnt == len(rows), true, nil)),
		"initial_no_reuse_observed": initNoReuse, "comparison_eligible": false, "limitations": slices.Clone(CacheLimitations),
	}
}

func ComputeRepetitionMetrics(plan map[string]any, trials []*TrialData) ([]map[string]any, error) {
	allPlanTrials := asMapSlice(plan["trials"])
	trialIDs, seen := toStrSet(mapSlice(allPlanTrials, func(t dict) string { return asString(t["trial_id"]) })...), map[string]bool{}
	for _, td := range trials {
		if td == nil || td.Run == nil {
			return nil, &EvidenceError{Code: "invalid_repetition_run_binding"}
		}
		rid, tid := asString(td.Run["run_id"]), asString(td.Run["trial_id"])
		if seen[rid] || !trialIDs.has(tid) || !deepEqualJSON(td.Run["plan_sha256"], plan["plan_sha256"]) {
			return nil, &EvidenceError{Code: "invalid_repetition_run_binding"}
		}
		seen[rid] = true
	}
	groups := []dict{}
	for _, w := range asMapSlice(asMap(plan["experiment"])["workloads"]) {
		if reps, okRep := strictInt(w["repeats"]); asString(asMap(w["protocol"])["kind"]) != "fixed" || !okRep || reps < 2 {
			continue
		}
		planTrials := filterSlice(allPlanTrials, func(t dict) bool { return deepEqualJSON(t["workload_id"], w["workload_id"]) })
		selected, byCase, reasons := make([]*TrialData, 0, len(planTrials)), make([]map[string]dict, 0, len(planTrials)), []string{}
		for _, pt := range planTrials {
			cands := filterSlice(trials, func(td *TrialData) bool {
				return deepEqualJSON(td.Run["trial_id"], pt["trial_id"]) && asString(td.Run["relation"]) != "resume"
			})
			if len(cands) != 1 {
				reasons, selected, byCase = append(reasons, "missing_or_ambiguous_repeat"), append(selected, nil), append(byCase, nil)
				continue
			}
			td := cands[0]
			selected, byCase = append(selected, td), append(byCase, indexMapsBy(td.Requests, "case_id"))
			if asString(td.Summary["completeness"]) != "complete" {
				reasons = append(reasons, "incomplete_repeat")
			}
			if !slices.Equal(mapSlice(td.Requests, func(r dict) string { return asString(r["case_id"]) }), stringSlice(pt["case_order"])) {
				return nil, &EvidenceError{Code: "repetition_case_order_mismatch"}
			}
		}
		cases := mapSlice(stringSlice(asMap(w["protocol"])["case_ids"]), func(cid string) dict {
			qual, lat, allPass := make([]string, len(selected)), make([]any, len(selected)), true
			var firstRow dict
			for i, m := range byCase {
				found := m[cid]
				if found == nil {
					qual[i], allPass = "missing", false
					continue
				}
				if firstRow == nil {
					firstRow = found
				}
				qual[i] = asString(found["quality_state"])
				allPass = allPass && qual[i] == "pass"
				if s, e, ok := intPair(found, "t_send_ns", "t_terminal_ns"); asString(found["execution_state"]) == "completed" && ok && e >= s {
					lat[i] = float64(e-s) / 1e6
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
			return dict{
				"case_id": cid, "quality_applicable": pick[any](firstRow != nil, !strIn(asString(firstRow["category"]), "performance", "svg"), nil),
				"quality_by_repeat": qual, "all_repeats_passed": allPass, "latency_ms_by_repeat": lat, "paired_latency_difference_ms": diffs,
			}
		})
		qCases, qNum, qReady := 0, 0, len(reasons) == 0
		for _, c := range cases {
			if c["quality_applicable"] != false {
				qCases++
				if asBool(c["all_repeats_passed"]) {
					qNum++
				}
				qReady = qReady && !slices.ContainsFunc(stringSlice(c["quality_by_repeat"]), func(q string) bool { return !strIn(q, "pass", "fail") })
			}
		}
		s03OK := qReady && qCases > 0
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
			m := pythonMedian(vals)
			if mf, ok := strictFiniteFloat(m); !miss && len(vals) > 0 && ok {
				medians[i], ordered = m, append(ordered, mf)
			} else {
				if !miss && len(vals) > 0 {
					medians[i] = m
				}
				allPresent = false
			}
		}
		var rangeVal, iqrVal any
		s04OK := allPresent && len(ordered) > 0
		if s04OK {
			sort.Float64s(ordered)
			rangeVal = ordered[len(ordered)-1] - ordered[0]
			iqrVal = ordered[max(0, int(math.Ceil(float64(len(ordered))*0.75))-1)] - ordered[max(0, int(math.Ceil(float64(len(ordered))*0.25))-1)]
		}
		limSet := toStrSet("repeats_are_not_independent_cases", "observed_variation_not_population_confidence", "environment_comparison_gate_pending")
		limSet.add(reasons...)
		groups = append(groups, dict{
			"workload_id": w["workload_id"], "expected_repeats": w["repeats"],
			"run_ids": mapSlice(selected, func(td *TrialData) any {
				if td == nil {
					return nil
				}
				return td.Run["run_id"]
			}),
			"cases":       cases,
			"S03":         dict{"numerator": pick[any](s03OK, qNum, nil), "denominator": qCases, "value": pick[any](s03OK, float64(qNum)/float64(max(1, qCases)), nil), "reason": pick[any](s03OK, nil, "incomplete_or_unscorable_repeat_group")},
			"S04":         dict{"trial_medians_ms": medians, "range_ms": rangeVal, "iqr_ms": iqrVal, "reason": pick[any](s04OK, nil, "incomplete_or_unmatched_completed_cases"), "quantile_definition": "nearest_rank", "comparison_eligible": false},
			"limitations": limSet.sorted(),
		})
	}
	return groups, nil
}
