package analysis

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

const (
	ExternalCPULinuxSource         = "linux.proc.host_minus_bound_pid.v1"
	ExternalCPUMacOSSource         = "macos.psutil.host_minus_bound_pid.v1"
	ExternalCPUMacOSTicksPerSecond = 1_000_000
	minExternalCPUTicks            = int64(10)
	minMacOSExternalCPUTicks       = int64(100_000)
	defaultCoalesceSpanCapNS       = int64(1_000_000_000)
)

var (
	LinuxFields        = []string{"ac_online", "profile", "governor", "epp", "scaling_driver", "kernel", "architecture", "cpu_model", "logical_cpus", "memory_total_bytes"}
	MacOSFields        = []string{"platform", "ac_online", "profile", "macos_power_policy", "kernel", "architecture", "cpu_model", "logical_cpus", "memory_total_bytes"}
	cpuPolicyStrFields = []string{"scaling_driver", "scaling_governor", "energy_performance_preference"}
	policyIDRe         = regexp.MustCompile(`^policy[0-9]+$`)
)

type SealedArtifact struct {
	Sealed, InvalidSnapshot bool
	Snapshot, EvidenceRef   map[string]any
	Records                 []map[string]any
	TruncationIssues        []string
}
type MeasurementContextInput struct {
	Start, End, EnvironmentLog, ScheduleLog, ExternalCPULog SealedArtifact
	Config, PerformancePolicy                               map[string]any
	Requests                                                []map[string]any
}

func RequiresEnvMatch(conditions map[string]any, field string) bool {
	if field != "epp" {
		return true
	}
	raw, exists := conditions["require_epp_match"]
	return !exists || isTruthy(raw)
}

func validCPUList(raw any) ([]int64, bool) {
	items, ok := toAnySlice(raw)
	if !ok || len(items) == 0 {
		return nil, false
	}
	out := make([]int64, len(items))
	for i, item := range items {
		c, okC := strictInt(item)
		if !okC || c < 0 || c > 65535 || (i > 0 && c <= out[i-1]) {
			return nil, false
		}
		out[i] = c
	}
	return out, true
}

func assessCPUPolicies(snapshots []any, conditions dict) dict {
	reasons := strSet{}
	var baseline dict
	for _, rawVal := range snapshots {
		val := asMap(rawVal)
		if val == nil || asString(val["source"]) != "linux.sysfs.cpufreq.policy.v1" {
			reasons.add("cpu_policy_inventory_missing")
			continue
		}
		online, okOnline := validCPUList(val["online_cpus"])
		pols, okPol := toAnySlice(val["policies"])
		if !okOnline || !okPol || len(pols) == 0 {
			reasons.add("cpu_policy_inventory_incomplete")
			continue
		}
		seen, covered, dicts := map[string]bool{}, map[int64]bool{}, make([]dict, 0, len(pols))
		for _, rawItem := range pols {
			item := asMap(rawItem)
			if item == nil {
				reasons.add("cpu_policy_record_invalid")
				continue
			}
			dicts = append(dicts, item)
			name := asString(item["policy_id"])
			if !policyIDRe.MatchString(name) || seen[name] {
				reasons.add("cpu_policy_identity_invalid")
				continue
			}
			seen[name] = true
			aff, okA := validCPUList(item["affected_cpus"])
			rel, okR := validCPUList(item["related_cpus"])
			if !okA || !okR {
				reasons.add("cpu_policy_membership_unknown")
			} else {
				for _, c := range aff {
					reasons.addConds(condTag{covered[c], "cpu_policy_membership_overlap"}, condTag{!slices.Contains(rel, c), "cpu_policy_membership_inconsistent"})
					covered[c] = true
				}
			}
			for _, f := range cpuPolicyStrFields {
				reasons.addIf(asString(item[f]) == "", "cpu_policy_unknown:"+f)
			}
			lo, okL := strictInt(item["scaling_min_freq"])
			hi, okH := strictInt(item["scaling_max_freq"])
			reasons.addConds(
				condTag{!okL || lo <= 0, "cpu_policy_unknown:scaling_min_freq"},
				condTag{!okH || hi <= 0, "cpu_policy_unknown:scaling_max_freq"},
				condTag{okL && okH && lo > hi, "cpu_policy_frequency_limits_invalid"},
			)
			for _, pair := range [2][2]string{{"scaling_governor", "governor"}, {"energy_performance_preference", "epp"}} {
				fv, exists := conditions[pair[1]]
				reasons.addIf(exists && RequiresEnvMatch(conditions, pair[1]) && !deepEqualJSON(item[pair[0]], fv), "cpu_policy_frozen_mismatch:"+pair[1])
			}
		}
		reasons.addIf(len(covered) != len(online) || slices.ContainsFunc(online, func(c int64) bool { return !covered[c] }), "cpu_policy_online_coverage_incomplete")
		slices.SortStableFunc(dicts, func(a, b dict) int { return strings.Compare(asString(a["policy_id"]), asString(b["policy_id"])) })
		canon := dict{"online_cpus": online, "policies": dicts}
		if baseline == nil {
			baseline = canon
		} else {
			reasons.addIf(!deepEqualJSON(canon, baseline), "cpu_policy_changed")
		}
	}
	rs := reasons.sorted()
	return dict{"complete_and_stable": len(snapshots) > 0 && len(rs) == 0, "reasons": rs, "snapshot_count": len(snapshots)}
}

func assessEnvironment(start, end dict, observations []dict, conditions dict, requests []dict) (dict, error) {
	reasons := strSet{}
	reasons.addIf(len(start) == 0 || len(end) == 0, "environment_endpoints_missing")
	snapshots, times := make([]dict, 0, len(observations)+2), make([]int64, 0, len(observations))
	snapshots = append(snapshots, nonNilMap(start))
	for _, item := range observations {
		mono, okM := strictInt(item["monotonic_ns"])
		snap := asMap(item["snapshot"])
		if !okM || mono < 0 || snap == nil {
			return nil, &EvidenceError{Code: "invalid_environment_observation"}
		}
		if len(times) > 0 && mono <= times[len(times)-1] {
			return nil, &EvidenceError{Code: "environment_clock_not_increasing"}
		}
		times, snapshots = append(times, mono), append(snapshots, snap)
	}
	snapshots = append(snapshots, nonNilMap(end))
	reasons.addIf(len(times) == 0, "environment_timeline_missing")
	isDarwin := slices.ContainsFunc(snapshots, func(s dict) bool { return asString(s["platform"]) == "Darwin" })
	for _, f := range pick(isDarwin, MacOSFields, LinuxFields) {
		anyNil := slices.ContainsFunc(snapshots, func(s dict) bool { return s[f] == nil })
		cv, ok := conditions[f]
		reasons.addConds(
			condTag{anyNil, "environment_unknown:" + f},
			condTag{!anyNil && slices.ContainsFunc(snapshots[1:], func(s dict) bool { return !deepEqualJSON(s[f], snapshots[0][f]) }), "environment_changed:" + f},
			condTag{ok && RequiresEnvMatch(conditions, f) && slices.ContainsFunc(snapshots, func(s dict) bool { return !deepEqualJSON(s[f], cv) }), "frozen_environment_mismatch:" + f},
		)
	}
	for _, f := range []string{"pswpin", "pswpout"} {
		vals, unknown, reset := make([]int64, len(snapshots)), false, false
		for i, s := range snapshots {
			if v, ok := strictInt(asMap(s["swap_pages"])[f]); !ok || v < 0 {
				unknown = true
				break
			} else {
				vals[i], reset = v, reset || (i > 0 && v < vals[i-1])
			}
		}
		reasons.addConds(
			condTag{unknown, "swap_counter_unknown:" + f},
			condTag{!unknown && reset, "swap_counter_reset:" + f},
			condTag{!unknown && !reset && vals[len(vals)-1] > vals[0], "system_swap_activity:" + f},
		)
	}
	var maxGap *int64
	for _, row := range requests {
		left, right, ok := intPair(row, "t_send_ns", "t_terminal_ns")
		if !ok {
			continue
		}
		pts, nearLeft := []int64{left}, false
		for _, t := range times {
			if t >= left && t <= right {
				pts = append(pts, t)
			}
			nearLeft = nearLeft || (t-left >= -1_000_000_000 && t-left <= 1_000_000_000)
		}
		inside := len(pts) - 1
		pts = append(pts, right)
		var gap int64
		for i := range len(pts) - 1 {
			gap = max(gap, pts[i+1]-pts[i])
		}
		updateMaxInt64(&maxGap, gap)
		reasons.addConds(condTag{inside == 0 && !nearLeft, "environment_request_window_unobserved"}, condTag{gap > 2_000_000_000, "environment_sampling_gap"})
	}
	polSnaps := mapSlice(snapshots, func(s dict) any { return s[pick(isDarwin, "macos_power_policy", "cpu_policies")] })
	var policies dict
	if isDarwin {
		ps, frozen := strSet{}, conditions["macos_power_policy"]
		ps.addIf(!ValidPowerPolicy(frozen), "macos_power_policy_not_frozen")
		for i, val := range polSnaps {
			valid := ValidPowerPolicy(val)
			ps.addConds(
				condTag{!valid, "macos_power_policy_unavailable"},
				condTag{valid && !deepEqualJSON(val, frozen), "macos_power_policy_frozen_mismatch"},
				condTag{i > 0 && !deepEqualJSON(val, polSnaps[0]), "macos_power_policy_changed"},
			)
		}
		pr := ps.sorted()
		policies = dict{"complete_and_stable": len(polSnaps) > 0 && len(pr) == 0, "reasons": pr, "snapshot_count": len(polSnaps)}
	} else {
		policies = assessCPUPolicies(polSnaps, conditions)
	}
	reasons.add(policies["reasons"].([]string)...)
	rs := reasons.sorted()
	return dict{
		"cpu_policies": policies, "stable_observed_environment": len(rs) == 0, "reasons": rs,
		"observation_count": len(times), "largest_request_gap_ns": ptrVal(maxGap),
		"limitations":         []string{"changes_between_observations_unknown", pick(asBool(policies["complete_and_stable"]), "cpu_policies_observed_not_atomic", "cpu_policy_inventory_missing_or_incomplete"), "external_load_not_fully_observed"},
		"comparison_eligible": false,
	}, nil
}

func MeasurementContext(input MeasurementContextInput) (map[string]any, error) {
	evRefs, missing := []dict{}, []string{}
	addRef := func(ref dict) {
		if ref != nil {
			evRefs = append(evRefs, ref)
		}
	}
	loadEndpoint := func(name string, art SealedArtifact) (dict, error) {
		if !art.Sealed {
			missing = append(missing, "unsealed_or_missing:environment."+name+".json")
			return dict{}, nil
		}
		if art.InvalidSnapshot || art.Snapshot == nil {
			return nil, &EvidenceError{Code: "invalid_environment_snapshot"}
		}
		addRef(art.EvidenceRef)
		return art.Snapshot, nil
	}
	loadLog := func(name string, art SealedArtifact) []dict {
		if !art.Sealed {
			missing = append(missing, "unsealed_or_missing:"+name)
			return nil
		}
		for _, issue := range art.TruncationIssues {
			missing = append(missing, name+":"+issue)
		}
		addRef(art.EvidenceRef)
		return art.Records
	}
	startSnap, err1 := loadEndpoint("start", input.Start)
	endSnap, err2 := loadEndpoint("end", input.End)
	if err := firstErr(err1, err2); err != nil {
		return nil, err
	}
	envRows, schedRows := loadLog("environment.jsonl", input.EnvironmentLog), loadLog("schedule.jsonl", input.ScheduleLog)
	environment, err := assessEnvironment(startSnap, endSnap, envRows, asMap(input.Config["conditions"]), input.Requests)
	if err != nil {
		return nil, err
	}
	merged := toStrSet(environment["reasons"].([]string)...)
	merged.add(missing...)
	environment["reasons"], environment["stable_observed_environment"] = merged.sorted(), asBool(environment["stable_observed_environment"]) && len(missing) == 0
	var extRows []dict
	if input.ExternalCPULog.Sealed {
		if len(input.ExternalCPULog.TruncationIssues) > 0 {
			return nil, &EvidenceError{Code: "invalid_external_cpu_jsonl"}
		}
		extRows = input.ExternalCPULog.Records
		addRef(input.ExternalCPULog.EvidenceRef)
	}
	intervalMS := intOf(asMap(input.Config["telemetry"])["interval_ms"])
	sec, hasPolicyMax := strictFiniteFloat(asMap(input.PerformancePolicy)["max_external_interval_seconds"])
	external, err := reduceExternalCPU(extRows, asMap(input.Config["endpoint"]), intervalMS, sec*1e9, hasPolicyMax)
	if err != nil {
		return nil, err
	}
	externalReqs := AssessExternalCPUWindows(external, input.Requests, input.PerformancePolicy)
	periodic, boundaryCnt, exceeds, boundaryWork := 0, 0, 0, int64(0)
	var maxWork, maxLate *int64
	for _, row := range schedRows {
		if asString(row["kind"]) == "resource_boundary" {
			l, r, ok := intPair(row, "read_started_ns", "read_finished_ns")
			if !ok || l < 0 || r < l {
				return nil, &EvidenceError{Code: "invalid_resource_boundary_schedule"}
			}
			boundaryWork, boundaryCnt = boundaryWork+(r-l), boundaryCnt+1
			continue
		}
		s, a, ok1 := intPair(row, "scheduled_ns", "actual_ns")
		late, work, ok2 := intPair(row, "late_ns", "collector_work_ns")
		if !ok1 || !ok2 || s < 0 || a < 0 || late < 0 || work < 0 {
			return nil, &EvidenceError{Code: "invalid_collector_schedule"}
		}
		updateMaxInt64(&maxWork, work)
		updateMaxInt64(&maxLate, late)
		if work > intervalMS*1_000_000 {
			exceeds++
		}
		periodic++
	}
	schedule := dict{
		"periodic_samples": periodic, "boundary_samples": boundaryCnt, "max_work_ns": ptrVal(maxWork), "max_late_ns": ptrVal(maxLate),
		"work_exceeds_interval_count": exceeds, "boundary_work_ns": boundaryWork, "overhead_gate": "not_verified",
		"limitations": []string{"schedule_cost_is_not_workload_perturbation", "frozen_abba_overhead_experiment_required"},
	}
	qualSet := toStrSet(stringSlice(environment["reasons"])...)
	for _, row := range asMapSlice(externalReqs["requests"]) {
		qualSet.add(stringSlice(row["reasons"])...)
	}
	qualSet.addConds(
		condTag{!asBool(environment["stable_observed_environment"]), "environment_not_stable_and_complete"},
		condTag{!asBool(asMap(environment["cpu_policies"])["complete_and_stable"]), "cpu_policy_qualification_failed"},
		condTag{!asBool(externalReqs["all_requests_eligible"]), "external_load_qualification_failed"},
		condTag{periodic == 0, "collector_schedule_missing"}, condTag{exceeds > 0, "collector_work_exceeds_interval"},
		condTag{maxLate == nil || *maxLate > intervalMS*2_000_000, "collector_schedule_lateness_unknown_or_excessive"},
		condTag{len(input.Requests) == 0 || slices.ContainsFunc(input.Requests, func(r dict) bool { return !strIn(asString(r["execution_state"]), "completed", "failed") }), "request_execution_scope_incomplete"},
	)
	qualReasons := qualSet.sorted()
	return dict{
		"environment_qualification": dict{
			"definition": "observed_environment_qualification.v1", "eligible": len(qualReasons) == 0, "reasons": qualReasons, "request_count": len(input.Requests),
			"limitations": []string{"sampled_conditions_not_proof_of_continuous_stationarity", "external_load_is_bracketing_interval_average", "environment_prerequisite_not_pair_comparison_authorization", "matching_workload_collector_overhead_evidence_still_required"},
		},
		"external_cpu": external, "external_cpu_requests": externalReqs, "environment": environment,
		"collector_schedule": schedule, "evidence_refs": evRefs, "performance_comparison_eligible": false,
	}, nil
}

type externalCPUSample struct {
	at, hz, service int64
	bootID, miss    string
	host            []int64
	known           bool
	phase, reqID    any
}

func parseExternalCPURecords(records []dict, endpoint dict) ([]externalCPUSample, string, bool, error) {
	source := ExternalCPULinuxSource
	if len(records) > 0 {
		source = asString(records[0]["source"])
	}
	macos, samples, lastStart := source == ExternalCPUMacOSSource, make([]externalCPUSample, 0, len(records)), int64(-1)
	for _, row := range records {
		rs, rf, okT := intPair(row, "read_started_ns", "read_finished_ns")
		if row == nil || !strIn(source, ExternalCPULinuxSource, ExternalCPUMacOSSource) || asString(row["source"]) != source || !okT || rs < 0 || rf < rs || rs < lastStart {
			return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_record"}
		}
		lastStart = rs
		if !deepEqualJSON(row["server_pid"], endpoint["server_pid"]) || !deepEqualJSON(row["process_start_ticks"], endpoint["process_start_ticks"]) {
			return nil, "", false, &EvidenceError{Code: "external_cpu_process_binding_mismatch"}
		}
		s := externalCPUSample{at: int64((uint64(rs) + uint64(rf)) >> 1), phase: row["phase"], reqID: row["request_id"]}
		if row["host_ticks"] != nil || row["service_ticks"] != nil {
			hs, okH := toAnySlice(row["host_ticks"])
			host := make([]int64, len(hs))
			for i, rv := range hs {
				v, ok := strictInt(rv)
				if !ok || v < 0 {
					return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_counters"}
				}
				host[i] = v
			}
			svc, hz, okSH := intPair(row, "service_ticks", "clock_ticks_per_second")
			boot, okBoot := row["boot_id"].(string)
			if !okH || len(hs) != pick(macos, 4, 8) || !okSH || svc < 0 || hz <= 0 || row["missing_reason"] != nil || !okBoot || boot == "" || (macos && hz != ExternalCPUMacOSTicksPerSecond) {
				return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_counters"}
			}
			s.known, s.host, s.service, s.bootID, s.hz = true, host, svc, boot, hz
		} else {
			s.miss = firstStr(asString(row["missing_reason"]), "source_unavailable")
		}
		samples = append(samples, s)
	}
	return samples, source, macos, nil
}

func extCPURegressed(a, b externalCPUSample) bool {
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
func extCPUSpan(a, b externalCPUSample, macos bool) (total int64, pct float64, reason string) {
	if extCPURegressed(a, b) {
		return 0, 0, "counter_regression"
	}
	for i := range b.host {
		total += b.host[i] - a.host[i]
	}
	if total == 0 {
		return 0, 0, "zero_host_interval"
	}
	busy := total - (b.host[3] - a.host[3])
	if !macos {
		busy -= b.host[4] - a.host[4]
	}
	if svcDelta := b.service - a.service; svcDelta > busy {
		return total, 0, "host_process_counter_skew"
	} else {
		return total, float64(busy-svcDelta) / float64(total) * 100.0, ""
	}
}
func extCPUStepValid(prev, cur externalCPUSample, rawGapNS int64) bool {
	return prev.known && cur.known && cur.bootID == prev.bootID && cur.hz == prev.hz && cur.at > prev.at && cur.at-prev.at <= rawGapNS && !extCPURegressed(prev, cur)
}
func isZeroHostStep(prev, cur externalCPUSample, rawGapNS int64) bool {
	return extCPUStepValid(prev, cur, rawGapNS) && slices.Equal(cur.host, prev.host)
}
func isSubResStep(prev, cur externalCPUSample, rawGapNS int64, macos bool) bool {
	if !extCPUStepValid(prev, cur, rawGapNS) {
		return false
	}
	total, _, r := extCPUSpan(prev, cur, macos)
	return total < pick(macos, minMacOSExternalCPUTicks, minExternalCPUTicks) && strIn(r, "", "zero_host_interval", "host_process_counter_skew")
}
func macOSZeroFlush(samples []externalCPUSample, zStart, zEnd int, rawGapNS int64, maxZeroSpanNS float64) (int, float64, string, bool) {
	if nextIdx := zEnd + 1; nextIdx < len(samples) && extCPUStepValid(samples[zEnd], samples[nextIdx], rawGapNS) && float64(samples[nextIdx].at-samples[zStart].at) <= maxZeroSpanNS {
		total, pct, reason := extCPUSpan(samples[zStart], samples[nextIdx], true)
		return nextIdx, pct, reason, total >= minMacOSExternalCPUTicks
	}
	return 0, 0, "", false
}
func extRow(startNS any, cur externalCPUSample, val any, reason string) dict {
	return dict{"start_ns": startNS, "end_ns": cur.at, "value_percent": val, "missing_reason": strOrNil(reason), "phase": cur.phase, "request_id": cur.reqID}
}
func appendCoalesced(intervals []dict, samples []externalCPUSample, startIdx, from, to int) []dict {
	for m := from; m < to; m++ {
		intervals = append(intervals, extRow(samples[startIdx].at, samples[m], nil, "coalesced_sub_resolution"))
	}
	return intervals
}

func appendSubResExternalCPU(intervals []dict, samples []externalCPUSample, runStart, runEnd int, maxCoalesceNS float64, macos bool) []dict {
	minTicks, n := pick(macos, minMacOSExternalCPUTicks, minExternalCPUTicks), runEnd-runStart
	cumTicks := make([]int64, n+1)
	for k := range n {
		var step int64
		for c := range samples[runStart+k+1].host {
			step += samples[runStart+k+1].host[c] - samples[runStart+k].host[c]
		}
		cumTicks[k+1] = cumTicks[k] + step
	}
	canCover, nextEnd, nextTrue := make([]bool, n+1), make([]int, n+1), make([]int, n+2)
	canCover[n], nextTrue[n], nextTrue[n+1] = true, n, n+1
	lo, hi := n+1, n
	for j := n - 1; j >= 0; j-- {
		for lo-1 > j && cumTicks[lo-1]-cumTicks[j] >= minTicks {
			lo--
		}
		for hi > j && float64(samples[runStart+hi].at-samples[runStart+j].at) > maxCoalesceNS {
			hi--
		}
		for k := nextTrue[min(lo, n+1)]; lo <= hi && k <= hi; k = nextTrue[k+1] {
			if _, _, r := extCPUSpan(samples[runStart+j], samples[runStart+k], macos); r == "" {
				canCover[j], nextEnd[j] = true, k
				break
			}
		}
		nextTrue[j] = pick(canCover[j], j, nextTrue[j+1])
	}
	emit := func(j, to int, val any, r string) {
		intervals = append(appendCoalesced(intervals, samples, runStart+j, runStart+j+1, runStart+to), extRow(samples[runStart+j].at, samples[runStart+to], val, r))
	}
	for j := 0; j < n; {
		endIdx := -1
		if canCover[j] {
			endIdx = nextEnd[j]
		} else {
			for k := j + 1; k <= n && float64(samples[runStart+k].at-samples[runStart+j].at) <= maxCoalesceNS; k++ {
				if cumTicks[k]-cumTicks[j] >= minTicks {
					if _, _, r := extCPUSpan(samples[runStart+j], samples[runStart+k], macos); r == "" {
						endIdx = k
						break
					}
				}
			}
		}
		if endIdx > j {
			_, pct, _ := extCPUSpan(samples[runStart+j], samples[runStart+endIdx], macos)
			emit(j, endIdx, pct, "")
			j = endIdx
			continue
		}
		lim := j + 1
		for lim+1 <= n && !canCover[lim] && float64(samples[runStart+lim+1].at-samples[runStart+j].at) <= maxCoalesceNS {
			lim++
		}
		_, _, r := extCPUSpan(samples[runStart+j], samples[runStart+lim], macos)
		emit(j, lim, nil, firstStr(r, "below_resolution_interval"))
		j = lim
	}
	return intervals
}

func reduceExternalCPU(records []dict, endpoint dict, intervalMS int64, policyMaxNS float64, hasPolicyMax bool) (dict, error) {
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
		maxCoalesceNS, maxZeroSpanNS = min(maxCoalesceNS, max(0, policyMaxNS)), min(maxZeroSpanNS, max(0, policyMaxNS))
	}
	intervals := make([]dict, 0, len(samples))
	for i := 0; i < len(samples); {
		cur := samples[i]
		if !cur.known || i == 0 {
			intervals, i = append(intervals, extRow(nil, cur, nil, pick(cur.known, "baseline_only", cur.miss))), i+1
			continue
		}
		prev := samples[i-1]
		if errReason := firstCond(
			condTag{!prev.known, "previous_sample_missing"},
			condTag{cur.bootID != prev.bootID || cur.hz != prev.hz, "counter_identity_changed"},
			condTag{cur.at <= prev.at, "nonpositive_interval"},
			condTag{cur.at-prev.at > rawGapNS, "sampling_gap"},
		); errReason != "" {
			intervals, i = append(intervals, extRow(prev.at, cur, nil, errReason)), i+1
			continue
		}
		if macos && isZeroHostStep(prev, cur, rawGapNS) {
			zStart, zEnd := i-1, i
			for zEnd+1 < len(samples) && isZeroHostStep(samples[zEnd], samples[zEnd+1], rawGapNS) {
				zEnd++
			}
			if nextIdx, pct, r, ok := macOSZeroFlush(samples, zStart, zEnd, rawGapNS, maxZeroSpanNS); ok {
				intervals = append(appendCoalesced(intervals, samples, zStart, zStart+1, zEnd+1), extRow(samples[zStart].at, samples[nextIdx], pick[any](r == "", pct, nil), r))
				i = nextIdx + 1
				continue
			}
		}
		if isSubResStep(prev, cur, rawGapNS, macos) {
			rStart, rEnd := i-1, i
			for rEnd+1 < len(samples) && isSubResStep(samples[rEnd], samples[rEnd+1], rawGapNS, macos) {
				rEnd++
			}
			if macos {
				zStart := rEnd
				for zStart > rStart && isZeroHostStep(samples[zStart-1], samples[zStart], rawGapNS) {
					zStart--
				}
				if zStart > rStart && zStart < rEnd {
					if _, _, _, ok := macOSZeroFlush(samples, zStart, rEnd, rawGapNS, maxZeroSpanNS); ok {
						intervals, i = appendSubResExternalCPU(intervals, samples, rStart, zStart, maxCoalesceNS, macos), zStart+1
						continue
					}
				}
			}
			intervals, i = appendSubResExternalCPU(intervals, samples, rStart, rEnd, maxCoalesceNS, macos), rEnd+1
			continue
		}
		_, pct, r := extCPUSpan(prev, cur, macos)
		intervals, i = append(intervals, extRow(prev.at, cur, pick[any](r == "", pct, nil), r)), i+1
	}
	validCnt := 0
	var maxPct *float64
	for _, iv := range intervals {
		if v, ok := strictFiniteFloat(iv["value_percent"]); ok {
			validCnt++
			if maxPct == nil || v > *maxPct {
				maxPct = &v
			}
		}
	}
	return dict{
		"source": source, "intervals": intervals, "sample_count": len(records), "valid_intervals": validCnt,
		"observed_max_percent": ptrVal(maxPct), "comparison_eligible": false,
		"limitations": []string{
			"host_capacity_percent_not_single_core_percent", "host_busy_minus_bound_pid_includes_collector_kernel_and_other_work",
			pick(macos, "darwin_user_nice_system_idle_seconds_converted_to_microseconds", "iowait_excluded_guest_not_double_counted"),
			"service_children_not_subtracted", "sequential_reads_not_atomic_no_negative_clamping", "request_coverage_and_frozen_threshold_assessed_separately",
		},
	}, nil
}

func AssessExternalCPUWindows(reduction map[string]any, requests []map[string]any, policy map[string]any) map[string]any {
	intervals, allEligible := asMapSlice(reduction["intervals"]), len(requests) > 0
	sec, okS := strictFiniteFloat(asMap(policy)["max_external_interval_seconds"])
	maxCPUPct, okP := strictFiniteFloat(asMap(policy)["max_external_cpu_percent"])
	maxIntervalNS, policyFrozen := sec*1e9, okS && okP
	type span struct{ a, b int64 }
	rows := mapSlice(requests, func(req dict) dict {
		left, right, okT := intPair(req, "t_send_ns", "t_terminal_ns")
		reasonSet, values, spans := strSet{}, []float64{}, []span{}
		reasonSet.addIf(!policyFrozen, "external_load_tolerance_not_frozen")
		var coverage int64
		var durationOut, covRatioOut, maxObs any
		if !okT || right <= left {
			reasonSet.add("request_interval_unavailable")
		} else {
			dur := right - left
			durationOut = dur
			for _, iv := range intervals {
				if iv["start_ns"] == nil || iv["value_percent"] == nil {
					continue
				}
				a, b := intOf(iv["start_ns"]), intOf(iv["end_ns"])
				if b <= left || a >= right {
					continue
				}
				if policyFrozen && float64(b-a) > maxIntervalNS {
					reasonSet.add("external_load_interval_too_wide")
					continue
				}
				values, spans = append(values, floatOf(iv["value_percent"])), append(spans, span{max(a, left), min(b, right)})
			}
			slices.SortFunc(spans, func(x, y span) int { return cmp.Or(cmp.Compare(x.a, y.a), cmp.Compare(x.b, y.b)) })
			cursor := left
			for _, sp := range spans {
				coverage, cursor = coverage+max(int64(0), sp.b-max(cursor, sp.a)), max(cursor, sp.b)
			}
			reasonSet.addConds(
				condTag{coverage != dur, "external_load_request_coverage_incomplete"},
				condTag{policyFrozen && slices.ContainsFunc(values, func(v float64) bool { return v > maxCPUPct }), "external_load_frozen_tolerance_exceeded"},
			)
			covRatioOut = float64(coverage) / float64(dur)
		}
		reasons := reasonSet.sorted()
		eligible := len(reasons) == 0
		allEligible = allEligible && eligible
		if len(values) > 0 {
			maxObs = slices.Max(values)
		}
		return dict{
			"request_id": req["request_id"], "execution_state": req["execution_state"], "covered_ns": coverage,
			"duration_ns": durationOut, "coverage_ratio": covRatioOut, "observed_max_percent": maxObs,
			"observed_intervals": len(values), "eligible": eligible, "reasons": reasons,
		}
	})
	return dict{
		"policy": pick[any](policy != nil, policy, nil), "requests": rows, "all_requests_eligible": allEligible,
		"limitations": []string{
			"threshold_applies_to_bracketing_interval_averages_not_instantaneous_load",
			"cross_request_intervals_are_not_independent_observations",
			"not_full_environment_or_performance_comparison_authorization",
		},
	}
}
