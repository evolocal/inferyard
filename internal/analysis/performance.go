package analysis

import (
	"math"
	"slices"
	"sort"

	"inferyard/internal/contracts/timing"
)

// Distribution computes nearest-rank phase2.v1 quantiles for float64 samples.
// p95 is nil when len(values) < 20 and marked exploratory when 20 <= len(values) < 100.
func Distribution(values []float64, excluded ...int) map[string]any {
	excl := 0
	if len(excluded) > 0 {
		excl = excluded[0]
	}
	items := make([]any, len(values))
	for i, v := range values {
		items[i] = v
	}
	return DistributionValues(items, excl)
}

// DistributionValues computes nearest-rank phase2.v1 quantiles while preserving
// exact int64 vs float64 scalar types for canonical JSON parity.
func DistributionValues(values []any, excluded int) map[string]any {
	sorted := make([]any, len(values))
	for i, v := range values {
		sorted[i] = normalizeScalar(v)
	}
	slices.SortStableFunc(sorted, compareNumeric)
	count := len(sorted)
	var minVal, p50Val, p95Val, maxVal any
	var p95Reason any
	if count > 0 {
		minVal = sorted[0]
		p50Idx := int(math.Ceil(float64(count)*0.5)) - 1
		p50Val = sorted[p50Idx]
		maxVal = sorted[count-1]
	}
	if count >= 20 {
		p95Idx := int(math.Ceil(float64(count)*0.95)) - 1
		p95Val = sorted[p95Idx]
	} else {
		p95Reason = "insufficient_samples"
	}
	return map[string]any{
		"sample_count":    count,
		"excluded":        excluded,
		"min":             minVal,
		"p50":             p50Val,
		"p95":             p95Val,
		"max":             maxVal,
		"quantile_method": "nearest_rank.phase2.v1",
		"p95_reason":      p95Reason,
		"p95_exploratory": count >= 20 && count < 100,
	}
}

// RequestTiming extracts L01-L07 timing metrics for a single request row.
func RequestTiming(row map[string]any) map[string]any {
	start, startOK := strictInt(row["t_send_ns"])
	end, endOK := strictInt(row["t_terminal_ns"])
	valid := startOK && endOK && start >= 0 && start <= end

	result := map[string]any{}
	for _, spec := range [][3]string{
		{"L01", "t_first_content_ns", "no_content_event"},
		{"L02", "t_first_answer_ns", "no_answer_event"},
		{"L03", "t_terminal_ns", "evidence_missing"},
	} {
		rawObs := row[spec[1]]
		obs, obsOK := strictInt(rawObs)
		ok := valid && obsOK && start <= obs && obs <= end
		var val, reason any
		if ok {
			val = float64(obs-start) / 1e6
		} else if valid && rawObs == nil {
			reason = spec[2]
		} else {
			reason = "invalid_timing"
		}
		result[spec[0]] = map[string]any{
			"value":  val,
			"unit":   "ms",
			"reason": reason,
		}
	}

	tokens, tokensOK := strictInt(row["completion_tokens"])
	usage := asString(row["token_source"]) == "endpoint.usage" && asString(row["token_scope"]) == "completion_tokens"
	l04OK := valid && end > start && tokensOK && tokens >= 0 && usage
	var l04Val, l04Reason any
	if l04OK {
		l04Val = float64(tokens) * 1e9 / float64(end-start)
	} else {
		l04Reason = "usage_or_positive_duration_missing"
	}
	result["L04"] = map[string]any{
		"value":  l04Val,
		"unit":   "token/s",
		"reason": l04Reason,
		"source": row["token_source"],
		"scope":  row["token_scope"],
	}

	capture := row["arrival_capture"]
	var l05Reason any
	var l05Source any
	if isTruthy(capture) {
		l05Source = "decoded_delta"
	}
	intervals := []any{}
	var l05Dist map[string]any
	if capture == nil {
		l05Reason = "evidence_missing"
		l05Dist = Distribution(nil)
	} else if !isTruthy(asMap(capture)["streaming"]) {
		l05Reason = "not_streaming"
		l05Dist = Distribution(nil)
	} else if bi := asMap(row["block_intervals"]); bi != nil {
		l05Dist, l05Reason = distributionFromBlockIntervals(bi)
	} else {
		arrivals := asMapSlice(row["block_arrivals"])
		if len(arrivals) < 2 {
			l05Reason = "insufficient_blocks"
			l05Dist = Distribution(nil)
		} else {
			intervals = make([]any, 0, len(arrivals)-1)
			floatIntervals := make([]float64, 0, len(arrivals)-1)
			for i := 0; i+1 < len(arrivals); i++ {
				aNS, _ := strictInt(arrivals[i]["monotonic_ns"])
				bNS, _ := strictInt(arrivals[i+1]["monotonic_ns"])
				deltaMS := float64(bNS-aNS) / 1e6
				intervals = append(intervals, deltaMS)
				floatIntervals = append(floatIntervals, deltaMS)
			}
			l05Dist = Distribution(floatIntervals)
		}
	}
	result["L05"] = map[string]any{
		"unit":         "ms",
		"reason":       l05Reason,
		"intervals":    intervals,
		"distribution": l05Dist,
		"source":       l05Source,
	}

	for code, metric := range timing.EngineRates(row) {
		result[code] = metric
	}
	return result
}

func distributionFromBlockIntervals(bi map[string]any) (map[string]any, any) {
	count, _ := strictInt(bi["count"])
	if count <= 0 {
		return Distribution(nil), "insufficient_blocks"
	}
	minVal, _ := strictFiniteFloat(bi["min_ms"])
	p50Val, _ := strictFiniteFloat(bi["p50_ms"])
	maxVal, _ := strictFiniteFloat(bi["max_ms"])
	var p95Val, p95Reason any
	if count >= 20 {
		if v, ok := strictFiniteFloat(bi["p95_ms"]); ok {
			p95Val = v
		}
	} else {
		p95Reason = "insufficient_samples"
	}
	return map[string]any{
		"sample_count":    int(count),
		"excluded":        0,
		"min":             minVal,
		"p50":             p50Val,
		"p95":             p95Val,
		"max":             maxVal,
		"quantile_method": "nearest_rank.phase2.v1",
		"p95_reason":      p95Reason,
		"p95_exploratory": count >= 20 && count < 100,
	}, nil
}

func metricSummary(code string, timings []map[string]any, totalRows int) map[string]any {
	vals := make([]float64, 0, len(timings))
	reasons := map[string]any{}
	for _, t := range timings {
		m := asMap(t[code])
		if m["value"] != nil {
			if f, ok := strictFiniteFloat(m["value"]); ok {
				vals = append(vals, f)
			}
		}
		if isTruthy(m["reason"]) {
			k := pythonStr(m["reason"])
			prev, _ := reasons[k].(int)
			reasons[k] = prev + 1
		}
	}
	out := Distribution(vals, totalRows-len(vals))
	unit := "ms"
	if code == "L04" || code == "L06" || code == "L07" {
		unit = "token/s"
	}
	out["unit"] = unit
	out["missing_reasons"] = reasons
	return out
}

func failedFirstEvents(failed []map[string]any) []map[string]any {
	events := make([]map[string]any, 0, len(failed))
	for _, row := range failed {
		tm := RequestTiming(row)
		events = append(events, map[string]any{
			"request_id": row["request_id"],
			"L01":        tm["L01"],
			"L02":        tm["L02"],
		})
	}
	return events
}

func categoryPerformance(rows []map[string]any) map[string]any {
	completed := make([]map[string]any, 0, len(rows))
	failed := make([]map[string]any, 0)
	for _, r := range rows {
		switch asString(r["execution_state"]) {
		case "completed":
			completed = append(completed, r)
		case "failed":
			failed = append(failed, r)
		}
	}
	timings := make([]map[string]any, len(completed))
	for i, r := range completed {
		timings[i] = RequestTiming(r)
	}
	metrics := map[string]any{}
	for _, code := range []string{"L01", "L02", "L03", "L04", "L06", "L07"} {
		metrics[code] = metricSummary(code, timings, len(rows))
	}
	l05List := make([]map[string]any, len(completed))
	for i, r := range completed {
		entry := map[string]any{"request_id": r["request_id"]}
		for k, v := range asMap(timings[i]["L05"]) {
			entry[k] = v
		}
		l05List[i] = entry
	}
	metrics["L05"] = l05List

	timeoutCount := 0
	failCats := map[string]any{}
	for _, r := range failed {
		if asString(r["error_category"]) == "total_timeout" {
			timeoutCount++
		}
		key := pythonStr(r["error_category"])
		prev, _ := failCats[key].(int)
		failCats[key] = prev + 1
	}
	return map[string]any{
		"metrics":             metrics,
		"planned":             len(rows),
		"completed":           len(completed),
		"failed":              len(failed),
		"timeout_count":       timeoutCount,
		"failure_categories":  failCats,
		"failed_first_events": failedFirstEvents(failed),
	}
}

// SummarizePerformance groups request timing distributions by sorted category
// without pooling failed requests into latency metrics.
func SummarizePerformance(requests []map[string]any) map[string]any {
	catSet := map[string]struct{}{}
	for _, r := range requests {
		catSet[pythonStr(r["category"])] = struct{}{}
	}
	categories := make([]string, 0, len(catSet))
	for cat := range catSet {
		categories = append(categories, cat)
	}
	sort.Strings(categories)

	groups := map[string]any{}
	for _, cat := range categories {
		rows := make([]map[string]any, 0)
		for _, r := range requests {
			if pythonStr(r["category"]) == cat {
				rows = append(rows, r)
			}
		}
		groups[cat] = categoryPerformance(rows)
	}
	return groups
}
