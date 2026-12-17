package analysis

import (
	"slices"
	"sort"
)

// External CPU source constants matching inferyard.platforms.external_cpu.
const (
	ExternalCPULinuxSource         = "linux.proc.host_minus_bound_pid.v1"
	ExternalCPUMacOSSource         = "macos.psutil.host_minus_bound_pid.v1"
	ExternalCPUMacOSTicksPerSecond = 1_000_000

	// minExternalCPUTicks is the preferred tick accumulation (<= 5% per-tick
	// quantization step on Linux USER_HZ=100) when coalescing adjacent samples.
	minExternalCPUTicks int64 = 20
	// minExternalCPUStandaloneTicks is the minimum tick count required before an
	// uncoalescible Linux interval emits a standalone percentage (<= 10% step),
	// preventing 1..9-tick windows from tripping 25%/50% noise gates while
	// preserving normal 1-vCPU intervals.
	minExternalCPUStandaloneTicks int64 = 10
	// minExternalCPUSpanCapNS caps the minimum coalesced wall-time window at 100ms
	// (or intervalMS/2 for shorter intervals) so rapid request_end bursts average
	// across a meaningful host window while staying within 2*intervalMS.
	minExternalCPUSpanCapNS int64 = 100_000_000
)

type externalCPUSample struct {
	at            int64
	bootID        string
	hz            int64
	host          []int64
	service       int64
	known         bool
	missingReason string
	phase         any
	requestID     any
}

func parseExternalCPURecords(records []map[string]any, endpoint map[string]any) ([]externalCPUSample, string, bool, error) {
	source := ExternalCPULinuxSource
	if len(records) > 0 && records[0] != nil {
		if s, ok := records[0]["source"].(string); ok {
			source = s
		} else {
			source = ""
		}
	}
	macos := source == ExternalCPUMacOSSource
	samples := make([]externalCPUSample, 0, len(records))
	lastStart := int64(-1)

	for _, row := range records {
		if row == nil || (source != ExternalCPULinuxSource && source != ExternalCPUMacOSSource) ||
			asString(row["source"]) != source {
			return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_record"}
		}
		rs, okRS := strictInt(row["read_started_ns"])
		rf, okRF := strictInt(row["read_finished_ns"])
		if !okRS || !okRF || rs < 0 || rf < 0 || rf < rs || rs < lastStart {
			return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_record"}
		}
		lastStart = rs
		if !deepEqualJSON(row["server_pid"], endpoint["server_pid"]) ||
			!deepEqualJSON(row["process_start_ticks"], endpoint["process_start_ticks"]) {
			return nil, "", false, &EvidenceError{Code: "external_cpu_process_binding_mismatch"}
		}

		s := externalCPUSample{
			at:        int64((uint64(rs) + uint64(rf)) >> 1),
			phase:     row["phase"],
			requestID: row["request_id"],
		}
		rawHost := row["host_ticks"]
		rawService := row["service_ticks"]
		if rawHost != nil || rawService != nil {
			expectedLen := 8
			if macos {
				expectedLen = 4
			}
			hostSlice, okSlice := toAnySlice(rawHost)
			if !okSlice || len(hostSlice) != expectedLen {
				return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_counters"}
			}
			host := make([]int64, expectedLen)
			for i, rawV := range hostSlice {
				v, okV := strictInt(rawV)
				if !okV || v < 0 {
					return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_counters"}
				}
				host[i] = v
			}
			svc, okSvc := strictInt(rawService)
			boot, okBoot := row["boot_id"].(string)
			hz, okHZ := strictInt(row["clock_ticks_per_second"])
			if !okSvc || svc < 0 || row["missing_reason"] != nil || !okBoot || boot == "" ||
				!okHZ || hz <= 0 || (macos && hz != ExternalCPUMacOSTicksPerSecond) {
				return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_counters"}
			}
			s.known = true
			s.host = host
			s.service = svc
			s.bootID = boot
			s.hz = hz
		} else {
			s.missingReason = asString(row["missing_reason"])
			if s.missingReason == "" {
				s.missingReason = "source_unavailable"
			}
		}
		samples = append(samples, s)
	}
	return samples, source, macos, nil
}

func externalCPUCounterRegressed(a, b externalCPUSample) bool {
	if b.service < a.service || len(a.host) != len(b.host) {
		return true
	}
	for i := range b.host {
		if b.host[i] < a.host[i] {
			return true
		}
	}
	return false
}

func computeExternalCPUSpan(a, b externalCPUSample, macos bool) (total int64, pct float64, reason string) {
	if externalCPUCounterRegressed(a, b) {
		return 0, 0, "counter_regression"
	}
	deltas := make([]int64, len(b.host))
	for i := range b.host {
		deltas[i] = b.host[i] - a.host[i]
		total += deltas[i]
	}
	if total == 0 {
		return 0, 0, "zero_host_interval"
	}
	serviceDelta := b.service - a.service
	busy := total - deltas[3]
	if !macos {
		busy -= deltas[4]
	}
	if serviceDelta > busy {
		return total, 0, "host_process_counter_skew"
	}
	return total, float64(busy-serviceDelta) / float64(total) * 100.0, ""
}

func externalCPUSpanBelowResolution(anchor, cur externalCPUSample, total int64, macos bool, minSpanNS int64) bool {
	if !macos && total < minExternalCPUTicks {
		return true
	}
	return minSpanNS > 0 && cur.at-anchor.at < minSpanNS
}

func externalCPUIntervalRow(startNS any, cur externalCPUSample, val any, reason string) map[string]any {
	return map[string]any{
		"start_ns":       startNS,
		"end_ns":         cur.at,
		"value_percent":  val,
		"missing_reason": strOrNil(reason),
		"phase":          cur.phase,
		"request_id":     cur.requestID,
	}
}

// ReduceExternalCPU validates external-cpu.jsonl records and computes interval host-minus-service CPU%.
func ReduceExternalCPU(records []map[string]any, endpoint map[string]any, intervalMS int64) (map[string]any, error) {
	samples, source, macos, err := parseExternalCPURecords(records, endpoint)
	if err != nil {
		return nil, err
	}
	maxSpanNS := intervalMS * 2_000_000
	minSpanNS := int64(0)
	if intervalMS > 0 {
		minSpanNS = min(intervalMS*500_000, minExternalCPUSpanCapNS)
	}

	intervals := make([]map[string]any, 0, len(samples))
	var (
		hasPrev         bool
		prev            externalCPUSample
		hasAnchor       bool
		anchor          externalCPUSample
		hasLastValid    bool
		lastValidIdx    int
		lastValidAnchor externalCPUSample
	)

	for i, cur := range samples {
		if !cur.known {
			intervals = append(intervals, externalCPUIntervalRow(nil, cur, nil, cur.missingReason))
			hasAnchor, hasLastValid = false, false
			prev, hasPrev = cur, true
			continue
		}
		if !hasPrev {
			intervals = append(intervals, externalCPUIntervalRow(nil, cur, nil, "baseline_only"))
			anchor, hasAnchor, hasLastValid = cur, true, false
			prev, hasPrev = cur, true
			continue
		}
		if !prev.known || !hasAnchor {
			intervals = append(intervals, externalCPUIntervalRow(prev.at, cur, nil, "previous_sample_missing"))
			anchor, hasAnchor, hasLastValid = cur, true, false
			prev = cur
			continue
		}
		if cur.bootID != anchor.bootID || cur.hz != anchor.hz {
			intervals = append(intervals, externalCPUIntervalRow(anchor.at, cur, nil, "counter_identity_changed"))
			anchor, hasLastValid, prev = cur, false, cur
			continue
		}
		if cur.at <= prev.at || cur.at <= anchor.at {
			intervals = append(intervals, externalCPUIntervalRow(prev.at, cur, nil, "nonpositive_interval"))
			anchor, hasLastValid, prev = cur, false, cur
			continue
		}
		if cur.at-anchor.at > maxSpanNS {
			intervals = append(intervals, externalCPUIntervalRow(anchor.at, cur, nil, "sampling_gap"))
			anchor, hasLastValid, prev = cur, false, cur
			continue
		}
		if externalCPUCounterRegressed(prev, cur) {
			intervals = append(intervals, externalCPUIntervalRow(anchor.at, cur, nil, "counter_regression"))
			anchor, hasLastValid, prev = cur, false, cur
			continue
		}

		total, pct, reason := computeExternalCPUSpan(anchor, cur, macos)
		coalescible := (reason == "" || reason == "zero_host_interval" || reason == "host_process_counter_skew") &&
			externalCPUSpanBelowResolution(anchor, cur, total, macos, minSpanNS)
		if coalescible {
			canCoalesceForward := i+1 < len(samples) &&
				samples[i+1].known &&
				samples[i+1].bootID == anchor.bootID &&
				samples[i+1].hz == anchor.hz &&
				samples[i+1].at > cur.at &&
				samples[i+1].at-anchor.at <= maxSpanNS
			if canCoalesceForward {
				intervals = append(intervals, externalCPUIntervalRow(anchor.at, cur, nil, "coalesced_sub_resolution"))
				prev = cur
				continue
			}
			canMergeBackward := hasLastValid &&
				cur.at-lastValidAnchor.at <= maxSpanNS &&
				cur.bootID == lastValidAnchor.bootID &&
				cur.hz == lastValidAnchor.hz
			if canMergeBackward {
				mergedTotal, mergedPct, mergedReason := computeExternalCPUSpan(lastValidAnchor, cur, macos)
				if mergedReason == "" && (macos || mergedTotal >= minExternalCPUStandaloneTicks) {
					intervals[lastValidIdx]["value_percent"] = nil
					intervals[lastValidIdx]["missing_reason"] = "coalesced_sub_resolution"
					intervals = append(intervals, externalCPUIntervalRow(lastValidAnchor.at, cur, mergedPct, ""))
					lastValidIdx = len(intervals) - 1
					anchor, prev = cur, cur
					continue
				}
			}
			if reason == "" && !macos && total < minExternalCPUStandaloneTicks {
				intervals = append(intervals, externalCPUIntervalRow(anchor.at, cur, nil, "below_resolution_interval"))
				anchor, hasLastValid, prev = cur, false, cur
				continue
			}
		}

		if reason != "" {
			intervals = append(intervals, externalCPUIntervalRow(anchor.at, cur, nil, reason))
			anchor, hasLastValid, prev = cur, false, cur
			continue
		}
		intervals = append(intervals, externalCPUIntervalRow(anchor.at, cur, pct, ""))
		hasLastValid = true
		lastValidIdx = len(intervals) - 1
		lastValidAnchor = anchor
		anchor, prev = cur, cur
	}

	validCount := 0
	var maxPct any
	for _, iv := range intervals {
		if v, ok := strictFiniteFloat(iv["value_percent"]); ok {
			validCount++
			if maxPct == nil || v > maxPct.(float64) {
				maxPct = v
			}
		}
	}
	thirdLimit := "iowait_excluded_guest_not_double_counted"
	if macos {
		thirdLimit = "darwin_user_nice_system_idle_seconds_converted_to_microseconds"
	}
	return map[string]any{
		"source":               source,
		"intervals":            intervals,
		"sample_count":         len(records),
		"valid_intervals":      validCount,
		"observed_max_percent": maxPct,
		"comparison_eligible":  false,
		"limitations": []string{
			"host_capacity_percent_not_single_core_percent",
			"host_busy_minus_bound_pid_includes_collector_kernel_and_other_work",
			thirdLimit,
			"service_children_not_subtracted",
			"sequential_reads_not_atomic_no_negative_clamping",
			"request_coverage_and_frozen_threshold_assessed_separately",
		},
	}, nil
}

// AssessExternalCPUWindows evaluates external CPU coverage and tolerances over each request window.
func AssessExternalCPUWindows(reduction map[string]any, requests []map[string]any, policy map[string]any) map[string]any {
	intervals := asMapSlice(reduction["intervals"])
	rows := make([]map[string]any, 0, len(requests))
	allEligible := len(requests) > 0

	var maxIntervalNS float64
	var maxCPUPct float64
	if policy != nil {
		sec, _ := strictFiniteFloat(policy["max_external_interval_seconds"])
		maxIntervalNS = sec * 1e9
		maxCPUPct, _ = strictFiniteFloat(policy["max_external_cpu_percent"])
	}

	type span struct {
		a, b int64
	}
	for _, req := range requests {
		left, okL := strictInt(req["t_send_ns"])
		right, okR := strictInt(req["t_terminal_ns"])
		reasonSet := map[string]struct{}{}
		values := []float64{}
		spans := []span{}
		if policy == nil {
			reasonSet["external_load_tolerance_not_frozen"] = struct{}{}
		}
		var coverage int64
		var durationOut, covRatioOut any
		if !okL || !okR || right <= left {
			reasonSet["request_interval_unavailable"] = struct{}{}
		} else {
			dur := right - left
			durationOut = dur
			for _, iv := range intervals {
				if iv["start_ns"] == nil || iv["value_percent"] == nil {
					continue
				}
				a, _ := strictInt(iv["start_ns"])
				b, _ := strictInt(iv["end_ns"])
				if b <= left || a >= right {
					continue
				}
				if policy != nil && float64(b-a) > maxIntervalNS {
					reasonSet["external_load_interval_too_wide"] = struct{}{}
					continue
				}
				pct, _ := strictFiniteFloat(iv["value_percent"])
				values = append(values, pct)
				sa := a
				if left > sa {
					sa = left
				}
				sb := b
				if right < sb {
					sb = right
				}
				spans = append(spans, span{a: sa, b: sb})
			}
			slices.SortFunc(spans, func(x, y span) int {
				if x.a != y.a {
					if x.a < y.a {
						return -1
					}
					return 1
				}
				if x.b < y.b {
					return -1
				}
				if x.b > y.b {
					return 1
				}
				return 0
			})
			cursor := left
			for _, sp := range spans {
				start := cursor
				if sp.a > start {
					start = sp.a
				}
				if sp.b > start {
					coverage += sp.b - start
				}
				if sp.b > cursor {
					cursor = sp.b
				}
			}
			if coverage != dur {
				reasonSet["external_load_request_coverage_incomplete"] = struct{}{}
			}
			if policy != nil {
				for _, v := range values {
					if v > maxCPUPct {
						reasonSet["external_load_frozen_tolerance_exceeded"] = struct{}{}
						break
					}
				}
			}
			covRatioOut = float64(coverage) / float64(dur)
		}
		reasons := make([]string, 0, len(reasonSet))
		for r := range reasonSet {
			reasons = append(reasons, r)
		}
		sort.Strings(reasons)
		eligible := len(reasons) == 0
		if !eligible {
			allEligible = false
		}
		var maxObs any
		if len(values) > 0 {
			m := values[0]
			for _, v := range values[1:] {
				if v > m {
					m = v
				}
			}
			maxObs = m
		}
		rows = append(rows, map[string]any{
			"request_id":           req["request_id"],
			"execution_state":      req["execution_state"],
			"covered_ns":           coverage,
			"duration_ns":          durationOut,
			"coverage_ratio":       covRatioOut,
			"observed_max_percent": maxObs,
			"observed_intervals":   len(values),
			"eligible":             eligible,
			"reasons":              reasons,
		})
	}
	var polOut any
	if policy != nil {
		polOut = policy
	}
	return map[string]any{
		"policy":                polOut,
		"requests":              rows,
		"all_requests_eligible": allEligible,
		"limitations": []string{
			"threshold_applies_to_bracketing_interval_averages_not_instantaneous_load",
			"cross_request_intervals_are_not_independent_observations",
			"not_full_environment_or_performance_comparison_authorization",
		},
	}
}
