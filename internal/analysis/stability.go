package analysis

import (
	"fmt"
	"sort"
)

// Idle RSS sources and standard stability limitations matching stability_observations.py.
const (
	IdleSource      = "/proc/<pid>/status:VmRSS:cycle_confirmed_idle"
	IdleMacOSSource = "psutil:Process.memory_info:rss:cycle_confirmed_idle"
)

var (
	N03Limits = []string{"throughput_comparison_gate_pending"}
	s01Limits = []string{
		"send_time_cohort_full_terminal_latency",
		"paired_by_case_not_pooled_composition",
		"window_interval_is_send_cohort_not_terminal_cutoff",
		"drift_is_not_causal_throttling_evidence",
	}
	s02Limits = []string{
		"same_probe_cycle_confirmed_idle",
		"not_evidence_of_memory_leak",
		"cache_and_retained_pools_not_excluded",
	}
)

// LatencyDriftObservations reduces S01 duration-window latency drift observations.
func LatencyDriftObservations(
	run map[string]any,
	workloadID string,
	duration map[string]any,
	casesByID map[string]map[string]any,
	evidence []map[string]any,
	complete bool,
) ([]map[string]any, error) {
	output, err := NewObservations(run, workloadID, evidence, complete)
	if err != nil {
		return nil, err
	}
	closed, hasClosed := strictInt(duration["closed_ns"])
	windows := asMapSlice(duration["windows"])
	baselineObs := false
	if len(windows) > 0 && hasClosed {
		if w0End, ok := strictInt(windows[0]["end_ns"]); ok && closed >= w0End {
			baselineObs = true
		}
	}
	for _, window := range windows {
		wStart, _ := strictInt(window["start_ns"])
		wEnd, _ := strictInt(window["end_ns"])
		wIdx, _ := strictInt(window["index"])
		observed := hasClosed && closed >= wEnd
		for _, group := range asMapSlice(window["cases"]) {
			cid := asString(group["case_id"])
			cat := asString(casesByID[cid]["category"])
			src := fmt.Sprintf("events.jsonl:case=%s:window=%d", cid, wIdx)
			enough := group["median_latency_ns"] != nil
			completedInCohort, _ := strictInt(group["completed_in_send_cohort"])
			started, _ := strictInt(group["started"])

			for _, spec := range []struct {
				stat string
				key  string
				unit string
				div  float64
			}{
				{"median_latency", "median_latency_ns", "ms", 1e6},
				{"median_difference_from_first_window", "latency_difference_ns", "ms", 1e6},
				{"relative_change_from_first_window", "latency_drift_ratio", "ratio", 1.0},
			} {
				val := group[spec.key]
				reason := asString(group["missing_reason"])
				if !observed || (spec.stat != "median_latency" && !baselineObs) {
					val = nil
					reason = "window_observation_incomplete"
				}
				var outVal any
				if val != nil {
					f, _ := strictFiniteFloat(val)
					outVal = f / spec.div
				}
				var iv *[2]int64
				if observed && enough {
					pair := [2]int64{wStart, wEnd}
					iv = &pair
				}
				output.Add("S01", spec.stat, outVal, ObservationOpts{
					Category:   cat,
					Source:     src,
					Count:      int(completedInCohort),
					Excluded:   int(started - completedInCohort),
					Unit:       spec.unit,
					Reason:     reason,
					Comparison: boolPtr(false),
					Interval:   iv,
					Limits:     s01Limits,
				})
			}

			valid, _ := strictInt(group["valid_executed"])
			failed, _ := strictInt(group["failed"])
			var failRate any
			if valid > 0 && observed {
				failRate = float64(failed) / float64(valid)
			}
			var numPtr, denPtr *int
			if observed {
				numPtr = intPtr(int(failed))
				denPtr = intPtr(int(valid))
			}
			failReason := "zero_denominator"
			if !observed {
				failReason = "window_observation_incomplete"
			}
			output.Add("S01", "cohort_failure_rate", failRate, ObservationOpts{
				Category:    cat,
				Unit:        "ratio",
				Source:      src,
				Count:       int(valid),
				Numerator:   numPtr,
				Denominator: denPtr,
				Excluded:    int(started - valid),
				Reason:      failReason,
				Comparison:  boolPtr(false),
				Limits:      []string{"failure_denominator_completed_plus_failed"},
			})
		}
	}
	return output.Items, nil
}

// IdleRSSObservations reduces S02 cycle-confirmed idle RSS observations for duration trials.
func IdleRSSObservations(
	run map[string]any,
	workloadID string,
	order []string,
	requests, samples, events []map[string]any,
	config map[string]any,
	evidence []map[string]any,
	complete bool,
) (map[string]any, []map[string]any, error) {
	output, err := NewObservations(run, workloadID, evidence, complete)
	if err != nil {
		return nil, nil, err
	}
	endpoint := asMap(config["endpoint"])
	points := []map[string]any{}
	var baseline any
	baselineSource := ""

	if len(order) > 0 {
		for index := len(order) - 1; index < len(requests); index += len(order) {
			row := requests[index]
			reqID := row["request_id"]
			cands := make([]map[string]any, 0)
			for _, s := range samples {
				src := asString(s["source"])
				if (src == IdleSource || src == IdleMacOSSource) && deepEqualJSON(s["request_id"], reqID) {
					cands = append(cands, s)
				}
			}
			var val any
			reason := "idle_cycle_sample_missing"
			var iv *[2]int64
			source := baselineSource
			if source == "" {
				source = "cycle_confirmed_idle:source_unavailable"
			}
			if len(cands) == 1 {
				s := cands[0]
				source = asString(s["source"])
				rs, _ := strictInt(s["read_started_ns"])
				rf, _ := strictInt(s["read_finished_ns"])
				idle := false
				for _, e := range events {
					mono, okMono := strictInt(e["monotonic_ns"])
					if asString(e["event_type"]) == "idle_observed" &&
						deepEqualJSON(e["request_id"], reqID) &&
						asString(e["phase"]) == "residual" &&
						asString(asMap(e["data"])["state"]) == "idle" &&
						okMono && mono <= rs {
						idle = true
						break
					}
				}
				if idle && asString(s["phase"]) == "residual" &&
					asString(s["metric_name"]) == "service_rss" &&
					deepEqualJSON(s["clock_id"], row["clock_id"]) &&
					deepEqualJSON(s["server_pid"], endpoint["server_pid"]) &&
					deepEqualJSON(s["process_start_ticks"], endpoint["process_start_ticks"]) {
					val = normalizeScalar(s["value"])
					reason = asString(s["missing_reason"])
					pair := [2]int64{rs, rf}
					iv = &pair
				} else {
					reason = "idle_cycle_identity_or_idle_unverified"
				}
			} else if len(cands) > 1 {
				reason = "duplicate_idle_cycle_samples"
			}
			cycle := index / len(order)
			if cycle == 0 {
				baseline = val
			}
			if baselineSource == "" && len(cands) == 1 {
				baselineSource = source
			}
			if baselineSource != "" && source != baselineSource {
				val = nil
				reason = "idle_cycle_source_changed"
			}
			points = append(points, map[string]any{
				"cycle_index":    cycle,
				"request_id":     reqID,
				"rss_bytes":      val,
				"missing_reason": strOrNil(reason),
			})
			count := 0
			if val != nil {
				count = 1
			}
			var diffVal any
			if val != nil && baseline != nil {
				diffVal = subScalar(val, baseline)
			}
			diffReason := reason
			if diffReason == "" && baseline == nil {
				diffReason = "first_cycle_baseline_missing"
			}
			for _, spec := range []struct {
				stat string
				meas any
				miss string
			}{
				{"observed_idle_rss", val, reason},
				{"difference_from_first_cycle", diffVal, diffReason},
			} {
				output.Add("S02", spec.stat, spec.meas, ObservationOpts{
					RequestID:  asString(reqID),
					Source:     source,
					Unit:       "bytes",
					Count:      count,
					Reason:     spec.miss,
					Interval:   iv,
					Comparison: boolPtr(false),
					Limits:     s02Limits,
				})
			}
		}
	}
	if len(points) == 0 {
		output.Add("S02", "observed_idle_rss", nil, ObservationOpts{
			Reason:     "no_complete_probe_cycle",
			Comparison: boolPtr(false),
		})
	}
	return map[string]any{
		"points":                points,
		"first_cycle_rss_bytes": baseline,
	}, output.Items, nil
}

func pooledL05Reason(reasons []string, completedCount, intervalCount int) string {
	if intervalCount > 0 {
		return ""
	}
	if completedCount == 0 {
		return "no_completed_requests"
	}
	captured := make([]string, 0, len(reasons))
	for _, r := range reasons {
		if r != "evidence_missing" {
			captured = append(captured, r)
		}
	}
	if len(captured) == 0 {
		return "arrival_capture_missing"
	}
	allNotStreaming := true
	for _, r := range captured {
		if r != "not_streaming" {
			allNotStreaming = false
			break
		}
	}
	if allNotStreaming {
		return "not_streaming"
	}
	return "insufficient_blocks"
}

// InterTokenObservations returns N03 placeholders and pooled L05 output-block-interval distributions.
// When an optional precomputed block_intervals_summary observation is supplied, its exact pooled
// quantiles are used directly; otherwise legacy per-request block_arrivals intervals are pooled.
func InterTokenObservations(
	run map[string]any,
	workloadID string,
	requests, evidence []map[string]any,
	complete bool,
	pooledSummaries ...map[string]any,
) ([]map[string]any, error) {
	output, err := NewObservations(run, workloadID, evidence, complete)
	if err != nil {
		return nil, err
	}
	type timed struct {
		row     map[string]any
		metrics map[string]any
	}
	timing := make([]timed, 0, len(requests))
	failed := 0
	for _, r := range requests {
		switch asString(r["execution_state"]) {
		case "completed":
			timing = append(timing, timed{row: r, metrics: RequestTiming(r)})
		case "failed":
			failed++
		}
	}
	for _, t := range timing {
		output.Add("N03", "token_itl", nil, ObservationOpts{
			RequestID:  asString(t.row["request_id"]),
			Reason:     "no_token_level_event_source",
			Comparison: boolPtr(false),
			Limits:     N03Limits,
		})
	}
	output.Add("N03", "service_queue_delay", nil, ObservationOpts{
		Reason:     "no_server_side_queue_events",
		Comparison: boolPtr(false),
		Limits:     N03Limits,
	})

	var pooledSummary map[string]any
	if len(pooledSummaries) > 0 && len(pooledSummaries[0]) > 0 {
		if _, hasCnt := pooledSummaries[0]["interval_count"]; hasCnt {
			pooledSummary = pooledSummaries[0]
		}
	}

	reasons := make([]string, len(timing))
	intervals := []float64{}
	hasBatchedZero := false
	missing := map[string]int{}
	var inlineDists []map[string]any
	for i, t := range timing {
		l05 := asMap(t.metrics["L05"])
		r := asString(l05["reason"])
		reasons[i] = r
		if r != "" {
			if r == "evidence_missing" {
				missing["arrival_capture_missing"]++
			} else {
				missing[r]++
			}
		}
		if pooledSummary == nil {
			if rawIvs, ok := l05["intervals"].([]any); ok && len(rawIvs) > 0 {
				for _, rawV := range rawIvs {
					f, _ := strictFiniteFloat(rawV)
					intervals = append(intervals, f)
					if f == 0 {
						hasBatchedZero = true
					}
				}
			} else if r == "" {
				if dist := asMap(l05["distribution"]); dist != nil {
					if sc, ok := strictInt(dist["sample_count"]); ok && sc > 0 {
						inlineDists = append(inlineDists, dist)
					}
				}
			}
		}
	}

	var stats map[string]any
	var intervalCount int
	switch {
	case pooledSummary != nil:
		cnt64, _ := strictInt(pooledSummary["interval_count"])
		intervalCount = int(cnt64)
		if intervalCount > 0 {
			minVal, _ := strictFiniteFloat(pooledSummary["min_ms"])
			p50Val, _ := strictFiniteFloat(pooledSummary["p50_ms"])
			maxVal, _ := strictFiniteFloat(pooledSummary["max_ms"])
			var p95Val, p95Reason any
			if intervalCount >= 20 {
				if v, ok := strictFiniteFloat(pooledSummary["p95_ms"]); ok {
					p95Val = v
				}
			} else {
				p95Reason = "insufficient_samples"
			}
			hasBatchedZero = minVal == 0
			stats = map[string]any{
				"sample_count":    intervalCount,
				"excluded":        0,
				"min":             minVal,
				"p50":             p50Val,
				"p95":             p95Val,
				"max":             maxVal,
				"quantile_method": "nearest_rank.phase2.v1",
				"p95_reason":      p95Reason,
				"p95_exploratory": intervalCount >= 20 && intervalCount < 100,
			}
		} else {
			stats = Distribution(nil)
		}
	case len(intervals) > 0:
		stats = Distribution(intervals)
		intervalCount = len(intervals)
	case len(inlineDists) == 1:
		stats = inlineDists[0]
		cnt64, _ := strictInt(stats["sample_count"])
		intervalCount = int(cnt64)
		if minVal, ok := strictFiniteFloat(stats["min"]); ok && minVal == 0 {
			hasBatchedZero = true
		}
	default:
		stats = Distribution(nil)
		intervalCount = 0
	}
	reason := pooledL05Reason(reasons, len(timing), intervalCount)

	missKeys := make([]string, 0, len(missing))
	for k := range missing {
		missKeys = append(missKeys, k)
	}
	sort.Strings(missKeys)
	baseLimits := []string{"sample_unit_is_block_interval_not_request", "not_token_itl"}
	if hasBatchedZero {
		baseLimits = append(baseLimits, "arrival_timestamps_batched")
	}
	if failed > 0 {
		baseLimits = append(baseLimits, fmt.Sprintf("missing:failed:%d", failed))
	}
	for _, k := range missKeys {
		baseLimits = append(baseLimits, fmt.Sprintf("missing:%s:%d", k, missing[k]))
	}
	exploratory := asBool(stats["p95_exploratory"])
	for _, stat := range distStats {
		miss := reason
		if reason == "" && stat == "p95" && intervalCount < 20 {
			miss = "insufficient_samples"
		}
		var val any
		if intervalCount > 0 {
			val = stats[stat]
		}
		lims := make([]string, len(baseLimits), len(baseLimits)+1)
		copy(lims, baseLimits)
		if stat == "p95" && exploratory {
			lims = append(lims, "exploratory_p95")
		}
		output.Add("L05", "pooled_"+stat, val, ObservationOpts{
			Count:    intervalCount,
			Excluded: 0,
			Reason:   miss,
			Source:   "decoded_delta_arrivals",
			Limits:   lims,
		})
	}
	return output.Items, nil
}
