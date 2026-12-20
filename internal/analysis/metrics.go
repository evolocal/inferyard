package analysis

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/timing"
)

var (
	timingCodes          = []string{"L01", "L02", "L03", "L04", "L06", "L07"}
	distStats            = []string{"min", "p50", "p95", "max"}
	l05Limits            = []string{"sample_count_is_adjacent_block_intervals", "not_token_itl", "nearest_rank.phase2.v1"}
	nonQualityCategories = []string{"performance", "svg"}
	ThroughputLimits     = []string{"throughput_comparison_gate_pending", "serial_trial_no_concurrency"}

	metricDefsOnce sync.Once
	metricDefsMap  map[string]map[string]any
	metricDefsErr  error
)

func MetricDefinitions() (map[string]map[string]any, error) {
	metricDefsOnce.Do(func() {
		doc, err := bundles.CatalogueMetrics()
		if err != nil {
			metricDefsErr = err
			return
		}
		defs := map[string]map[string]any{}
		for _, m := range asMapSlice(doc["items"]) {
			defs[asString(m["metric_id"])] = m
		}
		metricDefsMap = defs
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
	return &Observations{run, workloadID, nonNilMapSlice(evRefs), complete, defs, []map[string]any{}}, nil
}

func (o *Observations) Add(code, statistic string, value any, opts ObservationOpts) map[string]any {
	defn, lims, comparison := o.Definitions[code], slices.Clone(opts.Limits), opts.Comparison == nil || *opts.Comparison
	if !o.Complete {
		lims = append(lims, "incomplete_trial_subset_only")
	}
	kind := "measurement"
	if strings.HasPrefix(code, "Q") {
		kind = "scoring"
	}
	if asString(asMap(o.Run["definition_versions"])[kind]) != asString(defn["definition_version"]) {
		lims, comparison = append(lims, "frozen_definition_differs_from_reducer"), false
	}
	if strings.HasPrefix(code, "L") {
		lims, comparison = append(lims, "performance_comparison_gate_pending"), false
	}
	source, status := opts.Source, "derived"
	if source == "" {
		source = asString(defn["source"])
	}
	if opts.NotApplicable {
		status = "not_applicable"
	} else if value == nil {
		status = "missing"
	}
	var missReason, numOut, denOut, startNS, endNS any
	if value == nil {
		missReason = opts.Reason
		if missReason == "" {
			missReason = "no_samples"
		}
	}
	if opts.Numerator != nil {
		numOut = *opts.Numerator
	}
	if opts.Denominator != nil {
		denOut = *opts.Denominator
	}
	if opts.Interval != nil {
		startNS, endNS = opts.Interval[0], opts.Interval[1]
	}
	item := map[string]any{
		"schema_version": SchemaVersion, "metric_id": code, "definition_version": defn["definition_version"],
		"run_id": o.Run["run_id"], "trial_id": o.Run["trial_id"], "request_id": strOrNil(opts.RequestID),
		"group":     map[string]any{"workload_id": o.WorkloadID, "category": strOrNil(opts.Category), "error_category": nil},
		"statistic": statistic, "value": normalizeScalar(value), "unit": defn["unit"], "layer": defn["layer"],
		"source": source, "status": status, "missing_reason": missReason, "sample_count": opts.Count,
		"numerator": numOut, "denominator": denOut, "excluded": opts.Excluded,
		"sampled_start_ns": startNS, "sampled_end_ns": endNS, "coverage_ratio": nil,
		"comparison_eligible": value != nil && o.Complete && comparison,
		"limitations":         dedupeStrings(lims), "evidence_refs": o.Evidence,
	}
	o.Items = append(o.Items, item)
	return item
}

func Distribution(values []float64, excluded ...int) map[string]any {
	excl, cp := 0, slices.Clone(values)
	if len(excluded) > 0 {
		excl = excluded[0]
	}
	sort.Float64s(cp)
	n := len(cp)
	var minV, p50V, p95V, maxV, p95Reason any
	if n > 0 {
		minV, p50V, maxV = cp[0], cp[int(math.Ceil(float64(n)*0.5))-1], cp[n-1]
	}
	if n >= 20 {
		p95V = cp[int(math.Ceil(float64(n)*0.95))-1]
	} else {
		p95Reason = "insufficient_samples"
	}
	return map[string]any{
		"sample_count": n, "excluded": excl, "min": minV, "p50": p50V, "p95": p95V, "max": maxV,
		"quantile_method": "nearest_rank.phase2.v1", "p95_reason": p95Reason, "p95_exploratory": n >= 20 && n < 100,
	}
}

func distFromPrecomputed(count int64, minV, p50V, p95V, maxV any) map[string]any {
	if count <= 0 {
		return Distribution(nil)
	}
	var p95Out, p95Reason any
	if count >= 20 {
		if v, ok := strictFiniteFloat(p95V); ok {
			p95Out = v
		}
	} else {
		p95Reason = "insufficient_samples"
	}
	minF, _ := strictFiniteFloat(minV)
	p50F, _ := strictFiniteFloat(p50V)
	maxF, _ := strictFiniteFloat(maxV)
	return map[string]any{
		"sample_count": int(count), "excluded": 0, "min": minF, "p50": p50F, "p95": p95Out, "max": maxF,
		"quantile_method": "nearest_rank.phase2.v1", "p95_reason": p95Reason, "p95_exploratory": count >= 20 && count < 100,
	}
}

func RequestTiming(row map[string]any) map[string]any {
	start, okS := strictInt(row["t_send_ns"])
	end, okE := strictInt(row["t_terminal_ns"])
	valid, res := okS && okE && start >= 0 && start <= end, map[string]any{}
	for _, spec := range [][3]string{{"L01", "t_first_content_ns", "no_content_event"}, {"L02", "t_first_answer_ns", "no_answer_event"}, {"L03", "t_terminal_ns", "evidence_missing"}} {
		rawObs := row[spec[1]]
		obs, okO := strictInt(rawObs)
		var val, reason any
		if valid && okO && start <= obs && obs <= end {
			val = float64(obs-start) / 1e6
		} else if valid && rawObs == nil {
			reason = spec[2]
		} else {
			reason = "invalid_timing"
		}
		res[spec[0]] = map[string]any{"value": val, "unit": "ms", "reason": reason}
	}
	tokens, okT := strictInt(row["completion_tokens"])
	var l04Val, l04Reason any
	if valid && end > start && okT && tokens >= 0 && asString(row["token_source"]) == "endpoint.usage" && asString(row["token_scope"]) == "completion_tokens" {
		l04Val = float64(tokens) * 1e9 / float64(end-start)
	} else {
		l04Reason = "usage_or_positive_duration_missing"
	}
	res["L04"] = map[string]any{"value": l04Val, "unit": "token/s", "reason": l04Reason, "source": row["token_source"], "scope": row["token_scope"]}

	capture := row["arrival_capture"]
	var l05Reason, l05Source any
	if isTruthy(capture) {
		l05Source = "decoded_delta"
	}
	intervals, l05Dist := []any{}, Distribution(nil)
	if capture == nil {
		l05Reason = "evidence_missing"
	} else if !isTruthy(asMap(capture)["streaming"]) {
		l05Reason = "not_streaming"
	} else if bi := asMap(row["block_intervals"]); bi != nil {
		if cnt, _ := strictInt(bi["count"]); cnt <= 0 {
			l05Reason = "insufficient_blocks"
		} else {
			l05Dist = distFromPrecomputed(cnt, bi["min_ms"], bi["p50_ms"], bi["p95_ms"], bi["max_ms"])
		}
	} else if arrivals := asMapSlice(row["block_arrivals"]); len(arrivals) < 2 {
		l05Reason = "insufficient_blocks"
	} else {
		intervals, floats := make([]any, len(arrivals)-1), make([]float64, len(arrivals)-1)
		for i := range len(arrivals) - 1 {
			a, _ := strictInt(arrivals[i]["monotonic_ns"])
			b, _ := strictInt(arrivals[i+1]["monotonic_ns"])
			d := float64(b-a) / 1e6
			intervals[i], floats[i] = d, d
		}
		l05Dist = Distribution(floats)
	}
	res["L05"] = map[string]any{"unit": "ms", "reason": l05Reason, "intervals": intervals, "distribution": l05Dist, "source": l05Source}
	for code, metric := range timing.EngineRates(row) {
		res[code] = metric
	}
	return res
}

func SummarizePerformance(requests []map[string]any) map[string]any {
	byCat := map[string][]map[string]any{}
	for _, r := range requests {
		cat := fmtScalarStr(r["category"])
		byCat[cat] = append(byCat[cat], r)
	}
	groups := make(map[string]any, len(byCat))
	for cat, rows := range byCat {
		var completed, failed []map[string]any
		for _, r := range rows {
			if st := asString(r["execution_state"]); st == "completed" {
				completed = append(completed, r)
			} else if st == "failed" {
				failed = append(failed, r)
			}
		}
		timings := make([]map[string]any, len(completed))
		for i, r := range completed {
			timings[i] = RequestTiming(r)
		}
		metrics := map[string]any{}
		for _, code := range timingCodes {
			vals, reasons := make([]float64, 0, len(timings)), map[string]any{}
			for _, t := range timings {
				m := asMap(t[code])
				if f, ok := strictFiniteFloat(m["value"]); m["value"] != nil && ok {
					vals = append(vals, f)
				}
				if isTruthy(m["reason"]) {
					k := fmtScalarStr(m["reason"])
					prev, _ := reasons[k].(int)
					reasons[k] = prev + 1
				}
			}
			out := Distribution(vals, len(rows)-len(vals))
			out["unit"], out["missing_reasons"] = "ms", reasons
			if code == "L04" || code == "L06" || code == "L07" {
				out["unit"] = "token/s"
			}
			metrics[code] = out
		}
		l05List := make([]map[string]any, len(completed))
		for i, r := range completed {
			entry := shallowCopyMap(asMap(timings[i]["L05"]))
			entry["request_id"] = r["request_id"]
			l05List[i] = entry
		}
		metrics["L05"] = l05List
		timeoutCnt, failCats, failFirst := 0, map[string]any{}, make([]map[string]any, len(failed))
		for i, r := range failed {
			if asString(r["error_category"]) == "total_timeout" {
				timeoutCnt++
			}
			k := fmtScalarStr(r["error_category"])
			prev, _ := failCats[k].(int)
			failCats[k] = prev + 1
			tm := RequestTiming(r)
			failFirst[i] = map[string]any{"request_id": r["request_id"], "L01": tm["L01"], "L02": tm["L02"]}
		}
		groups[cat] = map[string]any{
			"metrics": metrics, "planned": len(rows), "completed": len(completed), "failed": len(failed),
			"timeout_count": timeoutCnt, "failure_categories": failCats, "failed_first_events": failFirst,
		}
	}
	return groups
}

func SummarizeQuality(cases, requests []map[string]any, complete bool) (map[string]any, error) {
	type catCounts struct{ valid, passed, unscorable, excluded int }
	byID, groups := make(map[string]map[string]any, len(cases)), map[string]*catCounts{}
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
		if seen[cid] {
			return nil, &ContractError{Field: "quality.requests", Reason: "duplicate case in a single trial"}
		}
		seen[cid] = true
		c, ok := byID[cid]
		if !ok {
			return nil, &ContractError{Field: "quality.case_id", Reason: "unknown case"}
		}
		cat := asString(c["category"])
		if slices.Contains(nonQualityCategories, cat) {
			continue
		}
		g, st := groups[cat], asString(req["execution_state"])
		if st != "completed" && st != "failed" {
			g.excluded, qualityComplete = g.excluded+1, false
			continue
		}
		g.valid++
		var score map[string]any
		if st == "completed" {
			score, _ = req["score"].(map[string]any)
		}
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
		} else if score != nil && asString(score["quality_state"]) == "pass" {
			g.passed++
		}
	}
	for cid, c := range byID {
		if !seen[cid] {
			if cat := asString(c["category"]); !slices.Contains(nonQualityCategories, cat) {
				groups[cat].excluded, qualityComplete = groups[cat].excluded+1, false
			}
		}
	}
	reason := ""
	if !qualityComplete {
		reason = "incomplete_run"
	}
	q01 := make(map[string]any, len(groups))
	for cat, g := range groups {
		q01[cat] = map[string]any{"valid": g.valid, "passed": g.passed, "unscorable": g.unscorable, "excluded": g.excluded, "rate": Rate(g.passed, g.valid, g.excluded, reason)}
	}
	q06, q07 := Rate(0, 0, 0, ""), Rate(0, 0, 0, "")
	if g := asMap(q01["qa"]); g != nil {
		q06 = asMap(g["rate"])
	}
	if g := asMap(q01["math"]); g != nil {
		q07 = asMap(g["rate"])
	}
	return map[string]any{"Q01": q01, "Q06": q06, "Q07": q07}, nil
}

func BuildObservations(run map[string]any, workloadID string, cases, requests, evRefs []map[string]any, complete, repeated bool) ([]map[string]any, error) {
	out, err := NewObservations(run, workloadID, evRefs, complete)
	if err != nil {
		return nil, err
	}
	byID, byCat := make(map[string]map[string]any, len(cases)), map[string][]map[string]any{}
	for _, c := range cases {
		byID[asString(c["case_id"])] = c
	}
	for _, r := range requests {
		byCat[asString(r["category"])] = append(byCat[asString(r["category"])], r)
	}
	for _, cat := range sortedMapKeys(byCat) {
		rows := byCat[cat]
		if !repeated && cat != "svg" {
			if cat == "performance" {
				out.Add("Q01", "whole_case_pass_rate", nil, ObservationOpts{Category: cat, Reason: "performance_task_without_quality_score", NotApplicable: true})
			} else {
				catCases := make([]map[string]any, len(rows))
				for i, r := range rows {
					catCases[i] = byID[asString(r["case_id"])]
				}
				quality, err := SummarizeQuality(catCases, rows, complete)
				if err != nil {
					return nil, err
				}
				rate := asMap(asMap(asMap(quality["Q01"])[cat])["rate"])
				num, _ := strictInt(rate["numerator"])
				den, _ := strictInt(rate["denominator"])
				excl, _ := strictInt(rate["excluded"])
				out.Add("Q01", "pass_rate", rate["value"], ObservationOpts{
					Category: cat, Count: int(den), Excluded: int(excl),
					Numerator: intPtr(int(num)), Denominator: intPtr(int(den)), Reason: asString(rate["reason"]),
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

func addTimingObs(out *Observations, rows []map[string]any, cat string) {
	type timedRow struct{ row, metrics map[string]any }
	var timings []timedRow
	for _, r := range rows {
		if isTruthy(r["request_id"]) {
			timings = append(timings, timedRow{r, RequestTiming(r)})
		}
	}
	for _, tr := range timings {
		row, success, reqID := tr.row, asString(tr.row["execution_state"]) == "completed", asString(tr.row["request_id"])
		var interval *[2]int64
		if s, okS := strictInt(row["t_send_ns"]); okS && row["t_send_ns"] != nil && row["t_terminal_ns"] != nil {
			if e, okE := strictInt(row["t_terminal_ns"]); okE {
				interval = &[2]int64{s, e}
			}
		}
		block, stats := asMap(tr.metrics["L05"]), asMap(asMap(tr.metrics["L05"])["distribution"])
		sc, _ := strictInt(stats["sample_count"])
		for _, stat := range distStats {
			reason := ""
			if !success {
				reason = "request_not_completed"
			} else if br := asString(block["reason"]); br != "" {
				reason = br
			} else if stat == "p95" {
				reason = asString(stats["p95_reason"])
			}
			var val any
			if success {
				val = stats[stat]
			}
			out.Add("L05", "within_request_"+stat, val, ObservationOpts{
				Category: cat, RequestID: reqID, Count: int(sc), Reason: reason, Interval: interval, Source: "decoded_delta_arrivals", Limits: l05Limits,
			})
		}
	}
	for _, code := range timingCodes {
		vals, missing := []float64{}, map[string]int{}
		for _, tr := range timings {
			if asString(tr.row["execution_state"]) != "completed" {
				continue
			}
			m := asMap(tr.metrics[code])
			if f, ok := strictFiniteFloat(m["value"]); m["value"] != nil && ok {
				vals = append(vals, f)
			}
			if r := asString(m["reason"]); r != "" {
				missing[r]++
			}
		}
		stats, baseLimits := Distribution(vals), []string{"nearest_rank.phase2.v1"}
		for _, k := range sortedMapKeys(missing) {
			baseLimits = append(baseLimits, fmt.Sprintf("missing:%s:%d", k, missing[k]))
		}
		for _, stat := range distStats {
			reason, lims := "no_valid_completed_samples", slices.Clone(baseLimits)
			if stat == "p95" && len(vals) < 20 {
				reason = "insufficient_samples"
			}
			if stat == "p95" && asBool(stats["p95_exploratory"]) {
				lims = append(lims, "exploratory_p95")
			}
			out.Add(code, stat, stats[stat], ObservationOpts{Category: cat, Count: len(vals), Excluded: len(rows) - len(vals), Reason: reason, Limits: lims})
		}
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
	var minSend, maxTerm int64
	hasSend, hasTerm, sent, anyNA, completed := false, false, 0, false, []map[string]any{}
	for _, r := range requests {
		if s, ok := strictInt(r["t_send_ns"]); ok {
			sent++
			if !hasSend || s < minSend {
				minSend, hasSend = s, true
			}
		}
		if t, ok := strictInt(r["t_terminal_ns"]); ok && (!hasTerm || t > maxTerm) {
			maxTerm, hasTerm = t, true
		}
		if asString(r["execution_state"]) == "completed" {
			completed = append(completed, r)
		}
		anyNA = anyNA || asString(r["quality_state"]) == "not_applicable"
	}
	var seconds *float64
	winReason := ""
	if !hasSend {
		winReason = "no_formal_requests"
	} else if !hasTerm || maxTerm <= minSend {
		winReason = "terminal_window_unavailable"
	} else {
		sec := float64(maxTerm-minSend) / 1e9
		seconds = &sec
	}
	var n01Val any
	if seconds != nil && *seconds != 0 {
		n01Val = float64(len(completed)) / *seconds
	}
	out.Add("N01", "requests_per_second", n01Val, ObservationOpts{Count: sent, Reason: winReason, Comparison: boolPtr(false), Limits: ThroughputLimits})

	missingN, tokenSum := 0, int64(0)
	for _, r := range completed {
		if c, ok := strictInt(r["completion_tokens"]); ok && c >= 0 && asString(r["token_source"]) == "endpoint.usage" && asString(r["token_scope"]) == "completion_tokens" {
			tokenSum += c
		} else {
			missingN++
		}
	}
	n04Reason, n04Lims := winReason, slices.Clone(ThroughputLimits)
	if n04Reason == "" && missingN > 0 {
		n04Reason = "output_token_counts_incomplete"
	} else if n04Reason == "" && len(completed) == 0 {
		n04Reason = "no_completed_requests"
	}
	if missingN > 0 {
		n04Lims = append(n04Lims, "output_token_counts_incomplete")
	}
	var n04Val any
	if n04Reason == "" {
		n04Val = float64(tokenSum) / *seconds
	}
	out.Add("N04", "output_tokens_per_second", n04Val, ObservationOpts{
		Count: len(completed) - missingN, Excluded: missingN, Reason: n04Reason,
		Source: "endpoint.usage/completion_tokens_over_batch_window", Comparison: boolPtr(false), Limits: n04Lims,
	})

	accepted, indet := 0, map[string]int{}
	if inputs.Thresholds != nil {
		maxMS, _ := strictFiniteFloat(inputs.Thresholds["e2e_latency_ms_max"])
		for _, row := range completed {
			st := asString(row["quality_state"])
			lat, hasLat := strictFiniteFloat(asMap(RequestTiming(row)["L03"])["value"])
			if st == "fail" || (hasLat && lat > maxMS) {
				continue
			}
			if st == "pass" && hasLat {
				accepted++
			} else if st == "pass" {
				indet["latency_missing"]++
			} else {
				indet["quality_unscorable"]++
			}
		}
	}
	n02Reason, n02Lims := winReason, slices.Clone(ThroughputLimits)
	switch {
	case n02Reason != "":
	case anyNA:
		n02Reason = "quality_not_applicable"
	case inputs.Thresholds == nil:
		n02Reason = "thresholds_not_preregistered"
	case len(indet) > 0:
		n02Reason = "goodput_indeterminable"
	}
	for _, k := range sortedMapKeys(indet) {
		n02Lims = append(n02Lims, fmt.Sprintf("missing:%s:%d", k, indet[k]))
	}
	var n02Val any
	if n02Reason == "" {
		n02Val = float64(accepted) / *seconds
	}
	out.Add("N02", "goodput_per_second", n02Val, ObservationOpts{Count: sent, Reason: n02Reason, Comparison: boolPtr(false), Limits: n02Lims})
	return out.Items, nil
}

func InterTokenObservations(run map[string]any, workloadID string, requests, evRefs []map[string]any, complete bool, pooledSummaries ...map[string]any) ([]map[string]any, error) {
	out, err := NewObservations(run, workloadID, evRefs, complete)
	if err != nil {
		return nil, err
	}
	var pooled map[string]any
	if len(pooledSummaries) > 0 && len(pooledSummaries[0]) > 0 {
		if _, ok := pooledSummaries[0]["interval_count"]; ok {
			pooled = pooledSummaries[0]
		}
	}
	var reasons []string
	var intervals []float64
	var inlineDists []map[string]any
	failed, hasZero, missing := 0, false, map[string]int{}
	for _, r := range requests {
		st := asString(r["execution_state"])
		if st == "failed" {
			failed++
			continue
		}
		if st != "completed" {
			continue
		}
		l05 := asMap(RequestTiming(r)["L05"])
		reason := asString(l05["reason"])
		reasons = append(reasons, reason)
		if reason == "evidence_missing" {
			missing["arrival_capture_missing"]++
		} else if reason != "" {
			missing[reason]++
		}
		if pooled == nil {
			if rawIvs, ok := l05["intervals"].([]any); ok && len(rawIvs) > 0 {
				for _, rv := range rawIvs {
					f, _ := strictFiniteFloat(rv)
					intervals, hasZero = append(intervals, f), hasZero || f == 0
				}
			} else if reason == "" {
				if dist := asMap(l05["distribution"]); dist != nil {
					if sc, ok := strictInt(dist["sample_count"]); ok && sc > 0 {
						inlineDists = append(inlineDists, dist)
					}
				}
			}
		}
	}
	var stats map[string]any
	var ivCount int
	switch {
	case pooled != nil:
		c64, _ := strictInt(pooled["interval_count"])
		ivCount, stats = int(c64), distFromPrecomputed(c64, pooled["min_ms"], pooled["p50_ms"], pooled["p95_ms"], pooled["max_ms"])
		if mv, ok := strictFiniteFloat(pooled["min_ms"]); ivCount > 0 && ok && mv == 0 {
			hasZero = true
		}
	case len(intervals) > 0:
		stats, ivCount = Distribution(intervals), len(intervals)
	case len(inlineDists) == 1:
		stats = inlineDists[0]
		c64, _ := strictInt(stats["sample_count"])
		ivCount = int(c64)
		if mv, ok := strictFiniteFloat(stats["min"]); ok && mv == 0 {
			hasZero = true
		}
	default:
		stats = Distribution(nil)
	}
	reason := ""
	if ivCount == 0 {
		if len(reasons) == 0 {
			reason = "no_completed_requests"
		} else {
			var captured []string
			for _, r := range reasons {
				if r != "evidence_missing" {
					captured = append(captured, r)
				}
			}
			if len(captured) == 0 {
				reason = "arrival_capture_missing"
			} else if !slices.ContainsFunc(captured, func(r string) bool { return r != "not_streaming" }) {
				reason = "not_streaming"
			} else {
				reason = "insufficient_blocks"
			}
		}
	}
	baseLims := []string{"sample_unit_is_block_interval_not_request", "not_token_itl"}
	if hasZero {
		baseLims = append(baseLims, "arrival_timestamps_batched")
	}
	if failed > 0 {
		baseLims = append(baseLims, fmt.Sprintf("missing:failed:%d", failed))
	}
	for _, k := range sortedMapKeys(missing) {
		baseLims = append(baseLims, fmt.Sprintf("missing:%s:%d", k, missing[k]))
	}
	for _, stat := range distStats {
		miss, lims := reason, slices.Clone(baseLims)
		if reason == "" && stat == "p95" && ivCount < 20 {
			miss = "insufficient_samples"
		}
		if stat == "p95" && asBool(stats["p95_exploratory"]) {
			lims = append(lims, "exploratory_p95")
		}
		var val any
		if ivCount > 0 {
			val = stats[stat]
		}
		out.Add("L05", "pooled_"+stat, val, ObservationOpts{Count: ivCount, Reason: miss, Source: "decoded_delta_arrivals", Limits: lims})
	}
	return out.Items, nil
}

func pyIsSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) || r == 0x2028 || r == 0x2029
}
func trimThinkPrefix(text string) (body bool, tagOnly bool) {
	const openTag, closeTag = "<think>", "</think>"
	s := strings.TrimLeftFunc(text, pyIsSpace)
	if s == "" || s == openTag {
		return false, true
	}
	if strings.HasPrefix(openTag, s) {
		return false, false
	}
	if !strings.HasPrefix(s, openTag) {
		return true, false
	}
	after := strings.TrimLeftFunc(s[len(openTag):], pyIsSpace)
	if after == "" || strings.TrimRightFunc(after, pyIsSpace) == closeTag {
		return false, true
	}
	if strings.HasPrefix(closeTag, after) {
		return false, false
	}
	if strings.HasPrefix(after, closeTag) {
		return strings.TrimLeftFunc(after[len(closeTag):], pyIsSpace) != "", false
	}
	return true, false
}

func FirstBodyTimes(events []map[string]any) map[string]int64 {
	texts, found, pending := map[string]string{}, map[string]int64{}, map[string]int64{}
	for _, ev := range events {
		et, key := asString(ev["event_type"]), asString(ev["request_id"])
		if (et != "content" && et != "reasoning") || key == "" {
			continue
		}
		if _, done := found[key]; done {
			continue
		}
		ns, _ := strictInt(ev["monotonic_ns"])
		texts[key] += asString(asMap(ev["data"])["text"])
		body, tagOnly := trimThinkPrefix(texts[key])
		if body {
			found[key] = ns
			delete(pending, key)
		} else if _, has := pending[key]; !has && !tagOnly {
			pending[key] = ns
		}
	}
	for k, ns := range pending {
		if _, done := found[k]; !done {
			if _, tagOnly := trimThinkPrefix(texts[k]); !tagOnly {
				found[k] = ns
			}
		}
	}
	return found
}

func AttachFirstBody(trial *TrialData, events []map[string]any) {
	if trial == nil {
		return
	}
	found, updated := FirstBodyTimes(events), make([]map[string]any, len(trial.Requests))
	for i, row := range trial.Requests {
		cp := shallowCopyMap(row)
		cp["t_first_body_ns"] = nil
		if ns, ok := found[asString(row["request_id"])]; ok {
			cp["t_first_body_ns"] = ns
		}
		updated[i] = cp
	}
	trial.Requests = updated
}
