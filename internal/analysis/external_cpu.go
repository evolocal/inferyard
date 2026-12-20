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

	// minExternalCPUTicks requires Linux tick-quantized counters (USER_HZ=100)
	// to accumulate at least 10 host ticks (<= 10% per-tick quantization step)
	// before emitting a standalone interval, preventing 1-tick request_end bursts
	// from spiking to 100% while keeping 1-vCPU 100ms intervals standalone-resolved.
	minExternalCPUTicks int64 = 10
	// minMacOSExternalCPUTicks applies the same 10-tick (0.1 CPU-second) floor to
	// macOS host_statistics(HOST_CPU_LOAD_INFO), whose XNU counters advance in
	// 100Hz (10,000 us) ticks before scaling to microseconds.
	minMacOSExternalCPUTicks int64 = 100_000
	// defaultCoalesceSpanCapNS bounds multi-sample sub-resolution coalescing to at
	// least 1s when no smaller frozen policy window is provided, so short valid
	// telemetry intervals (e.g. intervalMS=20) still accumulate enough ticks to
	// detect sustained external load while adjacent raw gaps remain strictly checked.
	defaultCoalesceSpanCapNS int64 = 1_000_000_000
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

func isCoalescibleSubResolutionReason(reason string) bool {
	return reason == "" || reason == "zero_host_interval" || reason == "host_process_counter_skew"
}

func minExternalCPUSpanTicks(macos bool) int64 {
	if macos {
		return minMacOSExternalCPUTicks
	}
	return minExternalCPUTicks
}

func isZeroHostStep(prev, cur externalCPUSample, rawGapNS int64) bool {
	if !prev.known || !cur.known {
		return false
	}
	if cur.bootID != prev.bootID || cur.hz != prev.hz {
		return false
	}
	if cur.at <= prev.at || cur.at-prev.at > rawGapNS {
		return false
	}
	if externalCPUCounterRegressed(prev, cur) {
		return false
	}
	for i := range cur.host {
		if cur.host[i] != prev.host[i] {
			return false
		}
	}
	return true
}

func macOSZeroHostFlushSpan(
	samples []externalCPUSample,
	zeroStart, zeroEnd int,
	rawGapNS int64,
	maxZeroSpanNS float64,
) (int, float64, string, bool) {
	nextIdx := zeroEnd + 1
	if nextIdx >= len(samples) {
		return 0, 0, "", false
	}
	anchor, tail, next := samples[zeroStart], samples[zeroEnd], samples[nextIdx]
	if !next.known ||
		next.bootID != tail.bootID ||
		next.hz != tail.hz ||
		next.at <= tail.at ||
		next.at-tail.at > rawGapNS ||
		externalCPUCounterRegressed(tail, next) ||
		float64(next.at-anchor.at) > maxZeroSpanNS {
		return 0, 0, "", false
	}
	total, pct, reason := computeExternalCPUSpan(anchor, next, true)
	if total < minMacOSExternalCPUTicks {
		return 0, 0, "", false
	}
	return nextIdx, pct, reason, true
}

func isSubResolutionStep(prev, cur externalCPUSample, rawGapNS int64, macos bool) bool {
	if !prev.known || !cur.known {
		return false
	}
	if cur.bootID != prev.bootID || cur.hz != prev.hz {
		return false
	}
	if cur.at <= prev.at || cur.at-prev.at > rawGapNS {
		return false
	}
	if externalCPUCounterRegressed(prev, cur) {
		return false
	}
	total, _, reason := computeExternalCPUSpan(prev, cur, macos)
	return total < minExternalCPUSpanTicks(macos) && isCoalescibleSubResolutionReason(reason)
}

// appendSubResolutionExternalCPU partitions a maximal contiguous run of sub-resolution
// tick-quantized steps [runStart..runEnd] into valid bins (total >= minTicks and
// width <= maxCoalesceNS). Backward reachability preserves minimal earlier bins while
// rebalancing trailing boundaries when a full-coverage partition exists, without ever
// crossing into standalone full-resolution intervals, gaps, or counter errors.
func appendSubResolutionExternalCPU(
	intervals []map[string]any,
	samples []externalCPUSample,
	runStart, runEnd int,
	maxCoalesceNS float64,
	macos bool,
) []map[string]any {
	minTicks := minExternalCPUSpanTicks(macos)
	n := runEnd - runStart
	cumTicks := make([]int64, n+1)
	for k := 0; k < n; k++ {
		var stepTotal int64
		for c := range samples[runStart+k+1].host {
			stepTotal += samples[runStart+k+1].host[c] - samples[runStart+k].host[c]
		}
		cumTicks[k+1] = cumTicks[k] + stepTotal
	}

	canCover := make([]bool, n+1)
	nextEnd := make([]int, n+1)
	nextTrue := make([]int, n+2)
	canCover[n] = true
	nextTrue[n] = n
	nextTrue[n+1] = n + 1

	lo := n + 1
	hi := n
	for j := n - 1; j >= 0; j-- {
		for lo-1 > j && cumTicks[lo-1]-cumTicks[j] >= minTicks {
			lo--
		}
		for hi > j && float64(samples[runStart+hi].at-samples[runStart+j].at) > maxCoalesceNS {
			hi--
		}
		if lo <= hi {
			for k := nextTrue[lo]; k <= hi; k = nextTrue[k+1] {
				if _, _, r := computeExternalCPUSpan(samples[runStart+j], samples[runStart+k], macos); r == "" {
					canCover[j] = true
					nextEnd[j] = k
					break
				}
			}
		}
		if canCover[j] {
			nextTrue[j] = j
		} else {
			nextTrue[j] = nextTrue[j+1]
		}
	}

	for j := 0; j < n; {
		endIdx := -1
		if canCover[j] {
			endIdx = nextEnd[j]
		} else {
			for k := j + 1; k <= n; k++ {
				if float64(samples[runStart+k].at-samples[runStart+j].at) > maxCoalesceNS {
					break
				}
				if cumTicks[k]-cumTicks[j] < minTicks {
					continue
				}
				if _, _, r := computeExternalCPUSpan(samples[runStart+j], samples[runStart+k], macos); r == "" {
					endIdx = k
					break
				}
			}
		}
		if endIdx > j {
			for m := j + 1; m < endIdx; m++ {
				intervals = append(intervals, externalCPUIntervalRow(samples[runStart+j].at, samples[runStart+m], nil, "coalesced_sub_resolution"))
			}
			_, pct, _ := computeExternalCPUSpan(samples[runStart+j], samples[runStart+endIdx], macos)
			intervals = append(intervals, externalCPUIntervalRow(samples[runStart+j].at, samples[runStart+endIdx], pct, ""))
			j = endIdx
			continue
		}
		lim := j + 1
		for lim+1 <= n && !canCover[lim] && float64(samples[runStart+lim+1].at-samples[runStart+j].at) <= maxCoalesceNS {
			lim++
		}
		for m := j + 1; m < lim; m++ {
			intervals = append(intervals, externalCPUIntervalRow(samples[runStart+j].at, samples[runStart+m], nil, "coalesced_sub_resolution"))
		}
		_, _, r := computeExternalCPUSpan(samples[runStart+j], samples[runStart+lim], macos)
		if r == "" {
			r = "below_resolution_interval"
		}
		intervals = append(intervals, externalCPUIntervalRow(samples[runStart+j].at, samples[runStart+lim], nil, r))
		j = lim
	}
	return intervals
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

func policyMaxExternalIntervalNS(policy map[string]any) (float64, bool) {
	if policy == nil {
		return 0, false
	}
	sec, ok := strictFiniteFloat(policy["max_external_interval_seconds"])
	if !ok {
		return 0, false
	}
	return sec * 1e9, true
}

// ReduceExternalCPU validates external-cpu.jsonl records and computes interval host-minus-service CPU%.
func ReduceExternalCPU(records []map[string]any, endpoint map[string]any, intervalMS int64) (map[string]any, error) {
	return reduceExternalCPU(records, endpoint, intervalMS, 0, false)
}

func reduceExternalCPU(
	records []map[string]any,
	endpoint map[string]any,
	intervalMS int64,
	policyMaxNS float64,
	hasPolicyMax bool,
) (map[string]any, error) {
	samples, source, macos, err := parseExternalCPURecords(records, endpoint)
	if err != nil {
		return nil, err
	}
	if intervalMS <= 0 && len(samples) > 1 {
		return nil, &EvidenceError{Code: "invalid_telemetry_interval"}
	}
	rawGapNS := intervalMS * 2_000_000
	maxCoalesceNS := float64(max(rawGapNS, defaultCoalesceSpanCapNS))
	maxZeroSpanNS := max(maxCoalesceNS, 2*float64(defaultCoalesceSpanCapNS))
	if hasPolicyMax {
		if policyMaxNS <= 0 {
			maxCoalesceNS = 0
			maxZeroSpanNS = 0
		} else {
			if policyMaxNS < maxCoalesceNS {
				maxCoalesceNS = policyMaxNS
			}
			if policyMaxNS < maxZeroSpanNS {
				maxZeroSpanNS = policyMaxNS
			}
		}
	}

	intervals := make([]map[string]any, 0, len(samples))
	for i := 0; i < len(samples); {
		cur := samples[i]
		if !cur.known {
			intervals = append(intervals, externalCPUIntervalRow(nil, cur, nil, cur.missingReason))
			i++
			continue
		}
		if i == 0 {
			intervals = append(intervals, externalCPUIntervalRow(nil, cur, nil, "baseline_only"))
			i++
			continue
		}
		prev := samples[i-1]
		if !prev.known {
			intervals = append(intervals, externalCPUIntervalRow(prev.at, cur, nil, "previous_sample_missing"))
			i++
			continue
		}
		if cur.bootID != prev.bootID || cur.hz != prev.hz {
			intervals = append(intervals, externalCPUIntervalRow(prev.at, cur, nil, "counter_identity_changed"))
			i++
			continue
		}
		if cur.at <= prev.at {
			intervals = append(intervals, externalCPUIntervalRow(prev.at, cur, nil, "nonpositive_interval"))
			i++
			continue
		}
		if cur.at-prev.at > rawGapNS {
			intervals = append(intervals, externalCPUIntervalRow(prev.at, cur, nil, "sampling_gap"))
			i++
			continue
		}
		if macos && isZeroHostStep(prev, cur, rawGapNS) {
			zeroStart := i - 1
			zeroEnd := i
			for zeroEnd+1 < len(samples) && isZeroHostStep(samples[zeroEnd], samples[zeroEnd+1], rawGapNS) {
				zeroEnd++
			}
			if nextIdx, pct, reason, ok := macOSZeroHostFlushSpan(samples, zeroStart, zeroEnd, rawGapNS, maxZeroSpanNS); ok {
				anchor := samples[zeroStart]
				for m := zeroStart + 1; m <= zeroEnd; m++ {
					intervals = append(intervals, externalCPUIntervalRow(anchor.at, samples[m], nil, "coalesced_sub_resolution"))
				}
				if reason != "" {
					intervals = append(intervals, externalCPUIntervalRow(anchor.at, samples[nextIdx], nil, reason))
				} else {
					intervals = append(intervals, externalCPUIntervalRow(anchor.at, samples[nextIdx], pct, ""))
				}
				i = nextIdx + 1
				continue
			}
		}
		if isSubResolutionStep(prev, cur, rawGapNS, macos) {
			runStart := i - 1
			runEnd := i
			for runEnd+1 < len(samples) && isSubResolutionStep(samples[runEnd], samples[runEnd+1], rawGapNS, macos) {
				runEnd++
			}
			if macos {
				zeroStart := runEnd
				for zeroStart > runStart && isZeroHostStep(samples[zeroStart-1], samples[zeroStart], rawGapNS) {
					zeroStart--
				}
				if zeroStart > runStart && zeroStart < runEnd {
					if _, _, _, ok := macOSZeroHostFlushSpan(samples, zeroStart, runEnd, rawGapNS, maxZeroSpanNS); ok {
						intervals = appendSubResolutionExternalCPU(intervals, samples, runStart, zeroStart, maxCoalesceNS, macos)
						i = zeroStart + 1
						continue
					}
				}
			}
			intervals = appendSubResolutionExternalCPU(intervals, samples, runStart, runEnd, maxCoalesceNS, macos)
			i = runEnd + 1
			continue
		}
		_, pct, reason := computeExternalCPUSpan(prev, cur, macos)
		if reason != "" {
			intervals = append(intervals, externalCPUIntervalRow(prev.at, cur, nil, reason))
		} else {
			intervals = append(intervals, externalCPUIntervalRow(prev.at, cur, pct, ""))
		}
		i++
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
	policyFrozen := false
	if policy != nil {
		sec, okSec := strictFiniteFloat(policy["max_external_interval_seconds"])
		pct, okPct := strictFiniteFloat(policy["max_external_cpu_percent"])
		if okSec && okPct {
			maxIntervalNS = sec * 1e9
			maxCPUPct = pct
			policyFrozen = true
		}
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
		if !policyFrozen {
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
				if policyFrozen && float64(b-a) > maxIntervalNS {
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
			if policyFrozen {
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
