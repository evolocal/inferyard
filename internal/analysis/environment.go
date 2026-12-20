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
	LinuxFields     = []string{"ac_online", "profile", "governor", "epp", "scaling_driver", "kernel", "architecture", "cpu_model", "logical_cpus", "memory_total_bytes"}
	MacOSFields     = []string{"platform", "ac_online", "profile", "macos_power_policy", "kernel", "architecture", "cpu_model", "logical_cpus", "memory_total_bytes"}
	cpuPolicyFields = []string{"scaling_driver", "scaling_governor", "energy_performance_preference", "scaling_min_freq", "scaling_max_freq"}
	policyIDRe      = regexp.MustCompile(`^policy[0-9]+$`)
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

func assessCPUPolicies(snapshots []any, conditions map[string]any) map[string]any {
	reasonSet := map[string]struct{}{}
	var baseline map[string]any
	for _, rawVal := range snapshots {
		val := asMap(rawVal)
		if val == nil || asString(val["source"]) != "linux.sysfs.cpufreq.policy.v1" {
			reasonSet["cpu_policy_inventory_missing"] = struct{}{}
			continue
		}
		online, okOnline := validCPUList(val["online_cpus"])
		pols, okPol := toAnySlice(val["policies"])
		if !okOnline || !okPol || len(pols) == 0 {
			reasonSet["cpu_policy_inventory_incomplete"] = struct{}{}
			continue
		}
		seen, covered, dicts := map[string]bool{}, map[int64]bool{}, make([]map[string]any, 0, len(pols))
		for _, rawItem := range pols {
			item := asMap(rawItem)
			if item == nil {
				reasonSet["cpu_policy_record_invalid"] = struct{}{}
				continue
			}
			dicts = append(dicts, item)
			name := asString(item["policy_id"])
			if !policyIDRe.MatchString(name) || seen[name] {
				reasonSet["cpu_policy_identity_invalid"] = struct{}{}
				continue
			}
			seen[name] = true
			aff, okA := validCPUList(item["affected_cpus"])
			rel, okR := validCPUList(item["related_cpus"])
			if !okA || !okR {
				reasonSet["cpu_policy_membership_unknown"] = struct{}{}
			} else {
				for _, c := range aff {
					if covered[c] {
						reasonSet["cpu_policy_membership_overlap"] = struct{}{}
					}
					covered[c] = true
					if !slices.Contains(rel, c) {
						reasonSet["cpu_policy_membership_inconsistent"] = struct{}{}
					}
				}
			}
			for _, f := range cpuPolicyFields {
				if n, ok := strictInt(item[f]); (f == "scaling_min_freq" || f == "scaling_max_freq") && (!ok || n <= 0) {
					reasonSet["cpu_policy_unknown:"+f] = struct{}{}
				} else if s, ok := item[f].(string); f != "scaling_min_freq" && f != "scaling_max_freq" && (!ok || s == "") {
					reasonSet["cpu_policy_unknown:"+f] = struct{}{}
				}
			}
			if lo, okL := strictInt(item["scaling_min_freq"]); okL {
				if hi, okH := strictInt(item["scaling_max_freq"]); okH && lo > hi {
					reasonSet["cpu_policy_frequency_limits_invalid"] = struct{}{}
				}
			}
			for _, pair := range [][2]string{{"scaling_governor", "governor"}, {"energy_performance_preference", "epp"}} {
				if fv, exists := conditions[pair[1]]; exists && RequiresEnvMatch(conditions, pair[1]) && !deepEqualJSON(item[pair[0]], fv) {
					reasonSet["cpu_policy_frozen_mismatch:"+pair[1]] = struct{}{}
				}
			}
		}
		if len(covered) != len(online) || slices.ContainsFunc(online, func(c int64) bool { return !covered[c] }) {
			reasonSet["cpu_policy_online_coverage_incomplete"] = struct{}{}
		}
		slices.SortStableFunc(dicts, func(a, b map[string]any) int {
			return strings.Compare(asString(a["policy_id"]), asString(b["policy_id"]))
		})
		if canon := map[string]any{"online_cpus": online, "policies": dicts}; baseline == nil {
			baseline = canon
		} else if !deepEqualJSON(canon, baseline) {
			reasonSet["cpu_policy_changed"] = struct{}{}
		}
	}
	reasons := sortedKeys(reasonSet)
	return map[string]any{"complete_and_stable": len(snapshots) > 0 && len(reasons) == 0, "reasons": reasons, "snapshot_count": len(snapshots)}
}

func assessEnvironment(start, end map[string]any, observations []map[string]any, conditions map[string]any, requests []map[string]any) (map[string]any, error) {
	reasonSet := map[string]struct{}{}
	if len(start) == 0 || len(end) == 0 {
		reasonSet["environment_endpoints_missing"] = struct{}{}
	}
	snapshots, times := make([]map[string]any, 0, len(observations)+2), make([]int64, 0, len(observations))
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
	if len(times) == 0 {
		reasonSet["environment_timeline_missing"] = struct{}{}
	}
	isDarwin, envFields := slices.ContainsFunc(snapshots, func(s map[string]any) bool { return asString(s["platform"]) == "Darwin" }), LinuxFields
	if isDarwin {
		envFields = MacOSFields
	}
	for _, f := range envFields {
		anyNil, changed := false, false
		for i, s := range snapshots {
			anyNil = anyNil || s[f] == nil
			changed = changed || (i > 0 && s[f] != nil && snapshots[0][f] != nil && !deepEqualJSON(s[f], snapshots[0][f]))
		}
		if anyNil {
			reasonSet["environment_unknown:"+f] = struct{}{}
		} else if changed {
			reasonSet["environment_changed:"+f] = struct{}{}
		}
		if cv, ok := conditions[f]; ok && RequiresEnvMatch(conditions, f) && slices.ContainsFunc(snapshots, func(s map[string]any) bool { return !deepEqualJSON(s[f], cv) }) {
			reasonSet["frozen_environment_mismatch:"+f] = struct{}{}
		}
	}
	for _, f := range []string{"pswpin", "pswpout"} {
		vals, unknown, reset := make([]int64, len(snapshots)), false, false
		for i, s := range snapshots {
			if v, ok := strictInt(asMap(s["swap_pages"])[f]); !ok || v < 0 {
				unknown = true
				break
			} else {
				vals[i] = v
				reset = reset || (i > 0 && vals[i] < vals[i-1])
			}
		}
		switch {
		case unknown:
			reasonSet["swap_counter_unknown:"+f] = struct{}{}
		case reset:
			reasonSet["swap_counter_reset:"+f] = struct{}{}
		case vals[len(vals)-1] > vals[0]:
			reasonSet["system_swap_activity:"+f] = struct{}{}
		}
	}
	var largestGap any
	var maxGap int64
	hasGap := false
	for _, row := range requests {
		left, okL := strictInt(row["t_send_ns"])
		right, okR := strictInt(row["t_terminal_ns"])
		if !okL || !okR {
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
			if d := pts[i+1] - pts[i]; i == 0 || d > gap {
				gap = d
			}
		}
		if !hasGap || gap > maxGap {
			maxGap, hasGap, largestGap = gap, true, gap
		}
		if inside == 0 && !nearLeft {
			reasonSet["environment_request_window_unobserved"] = struct{}{}
		}
		if gap > 2_000_000_000 {
			reasonSet["environment_sampling_gap"] = struct{}{}
		}
	}
	polKey, polSnaps := "cpu_policies", make([]any, len(snapshots))
	if isDarwin {
		polKey = "macos_power_policy"
	}
	for i, s := range snapshots {
		polSnaps[i] = s[polKey]
	}
	var policies map[string]any
	if isDarwin {
		ps, frozen := map[string]struct{}{}, conditions["macos_power_policy"]
		if !ValidPowerPolicy(frozen) {
			ps["macos_power_policy_not_frozen"] = struct{}{}
		}
		for i, val := range polSnaps {
			if !ValidPowerPolicy(val) {
				ps["macos_power_policy_unavailable"] = struct{}{}
			} else if !deepEqualJSON(val, frozen) {
				ps["macos_power_policy_frozen_mismatch"] = struct{}{}
			}
			if i > 0 && !deepEqualJSON(val, polSnaps[0]) {
				ps["macos_power_policy_changed"] = struct{}{}
			}
		}
		pr := sortedKeys(ps)
		policies = map[string]any{"complete_and_stable": len(polSnaps) > 0 && len(pr) == 0, "reasons": pr, "snapshot_count": len(polSnaps)}
	} else {
		policies = assessCPUPolicies(polSnaps, conditions)
	}
	for _, r := range policies["reasons"].([]string) {
		reasonSet[r] = struct{}{}
	}
	policyLim := "cpu_policies_observed_not_atomic"
	if !asBool(policies["complete_and_stable"]) {
		policyLim = "cpu_policy_inventory_missing_or_incomplete"
	}
	reasons := sortedKeys(reasonSet)
	return map[string]any{
		"cpu_policies": policies, "stable_observed_environment": len(reasons) == 0, "reasons": reasons,
		"observation_count": len(times), "largest_request_gap_ns": largestGap,
		"limitations": []string{"changes_between_observations_unknown", policyLim, "external_load_not_fully_observed"}, "comparison_eligible": false,
	}, nil
}

func MeasurementContext(input MeasurementContextInput) (map[string]any, error) {
	evRefs, missing := []map[string]any{}, []string{}
	loadEndpoint := func(name string, art SealedArtifact) (map[string]any, error) {
		if !art.Sealed {
			missing = append(missing, "unsealed_or_missing:environment."+name+".json")
			return map[string]any{}, nil
		}
		if art.InvalidSnapshot || art.Snapshot == nil {
			return nil, &EvidenceError{Code: "invalid_environment_snapshot"}
		}
		if art.EvidenceRef != nil {
			evRefs = append(evRefs, art.EvidenceRef)
		}
		return art.Snapshot, nil
	}
	loadLog := func(name string, art SealedArtifact) []map[string]any {
		if !art.Sealed {
			missing = append(missing, "unsealed_or_missing:"+name)
			return nil
		}
		for _, issue := range art.TruncationIssues {
			missing = append(missing, name+":"+issue)
		}
		if art.EvidenceRef != nil {
			evRefs = append(evRefs, art.EvidenceRef)
		}
		return art.Records
	}
	startSnap, err1 := loadEndpoint("start", input.Start)
	endSnap, err2 := loadEndpoint("end", input.End)
	if err1 != nil {
		return nil, err1
	}
	if err2 != nil {
		return nil, err2
	}
	envRows, schedRows := loadLog("environment.jsonl", input.EnvironmentLog), loadLog("schedule.jsonl", input.ScheduleLog)
	environment, err := assessEnvironment(startSnap, endSnap, envRows, asMap(input.Config["conditions"]), input.Requests)
	if err != nil {
		return nil, err
	}
	merged := map[string]struct{}{}
	for _, r := range append(environment["reasons"].([]string), missing...) {
		merged[r] = struct{}{}
	}
	environment["reasons"], environment["stable_observed_environment"] = sortedKeys(merged), asBool(environment["stable_observed_environment"]) && len(missing) == 0

	var extRows []map[string]any
	if input.ExternalCPULog.Sealed {
		if len(input.ExternalCPULog.TruncationIssues) > 0 {
			return nil, &EvidenceError{Code: "invalid_external_cpu_jsonl"}
		}
		extRows = input.ExternalCPULog.Records
		if input.ExternalCPULog.EvidenceRef != nil {
			evRefs = append(evRefs, input.ExternalCPULog.EvidenceRef)
		}
	}
	intervalMS, _ := strictInt(asMap(input.Config["telemetry"])["interval_ms"])
	policyMaxNS, hasPolicyMax := float64(0), false
	if sec, ok := strictFiniteFloat(asMap(input.PerformancePolicy)["max_external_interval_seconds"]); ok {
		policyMaxNS, hasPolicyMax = sec*1e9, true
	}
	external, err := reduceExternalCPU(extRows, asMap(input.Config["endpoint"]), intervalMS, policyMaxNS, hasPolicyMax)
	if err != nil {
		return nil, err
	}
	externalReqs := AssessExternalCPUWindows(external, input.Requests, input.PerformancePolicy)
	periodic, boundaryCnt, exceeds, boundaryWork, maxWork, maxLate := 0, 0, 0, int64(0), int64(0), int64(0)
	for _, row := range schedRows {
		if asString(row["kind"]) == "resource_boundary" {
			l, okL := strictInt(row["read_started_ns"])
			r, okR := strictInt(row["read_finished_ns"])
			if !okL || !okR || l < 0 || r < l {
				return nil, &EvidenceError{Code: "invalid_resource_boundary_schedule"}
			}
			boundaryWork, boundaryCnt = boundaryWork+(r-l), boundaryCnt+1
			continue
		}
		var vals [4]int64
		for i, k := range []string{"scheduled_ns", "actual_ns", "late_ns", "collector_work_ns"} {
			v, ok := strictInt(row[k])
			if !ok || v < 0 {
				return nil, &EvidenceError{Code: "invalid_collector_schedule"}
			}
			vals[i] = v
		}
		if periodic == 0 || vals[3] > maxWork {
			maxWork = vals[3]
		}
		if periodic == 0 || vals[2] > maxLate {
			maxLate = vals[2]
		}
		if vals[3] > intervalMS*1_000_000 {
			exceeds++
		}
		periodic++
	}
	var maxWorkOut, maxLateOut any
	if periodic > 0 {
		maxWorkOut, maxLateOut = maxWork, maxLate
	}
	schedule := map[string]any{
		"periodic_samples": periodic, "boundary_samples": boundaryCnt, "max_work_ns": maxWorkOut, "max_late_ns": maxLateOut,
		"work_exceeds_interval_count": exceeds, "boundary_work_ns": boundaryWork, "overhead_gate": "not_verified",
		"limitations": []string{"schedule_cost_is_not_workload_perturbation", "frozen_abba_overhead_experiment_required"},
	}

	qualSet := map[string]struct{}{}
	for _, r := range stringSlice(environment["reasons"]) {
		qualSet[r] = struct{}{}
	}
	for _, row := range asMapSlice(externalReqs["requests"]) {
		for _, r := range stringSlice(row["reasons"]) {
			qualSet[r] = struct{}{}
		}
	}
	for cond, tag := range map[bool]string{
		!asBool(environment["stable_observed_environment"]):                "environment_not_stable_and_complete",
		!asBool(asMap(environment["cpu_policies"])["complete_and_stable"]): "cpu_policy_qualification_failed",
		!asBool(externalReqs["all_requests_eligible"]):                     "external_load_qualification_failed",
		periodic == 0: "collector_schedule_missing",
		exceeds > 0:   "collector_work_exceeds_interval",
		periodic == 0 || maxLate > intervalMS*2_000_000: "collector_schedule_lateness_unknown_or_excessive",
		len(input.Requests) == 0 || slices.ContainsFunc(input.Requests, func(r map[string]any) bool {
			st := asString(r["execution_state"])
			return st != "completed" && st != "failed"
		}): "request_execution_scope_incomplete",
	} {
		if cond {
			qualSet[tag] = struct{}{}
		}
	}
	qualReasons := sortedKeys(qualSet)
	return map[string]any{
		"environment_qualification": map[string]any{
			"definition": "observed_environment_qualification.v1", "eligible": len(qualReasons) == 0,
			"reasons": qualReasons, "request_count": len(input.Requests),
			"limitations": []string{
				"sampled_conditions_not_proof_of_continuous_stationarity", "external_load_is_bracketing_interval_average",
				"environment_prerequisite_not_pair_comparison_authorization", "matching_workload_collector_overhead_evidence_still_required",
			},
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

func parseExternalCPURecords(records []map[string]any, endpoint map[string]any) ([]externalCPUSample, string, bool, error) {
	source := ExternalCPULinuxSource
	if len(records) > 0 {
		source = asString(records[0]["source"])
	}
	macos, samples, lastStart := source == ExternalCPUMacOSSource, make([]externalCPUSample, 0, len(records)), int64(-1)
	for _, row := range records {
		if row == nil || (source != ExternalCPULinuxSource && source != ExternalCPUMacOSSource) || asString(row["source"]) != source {
			return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_record"}
		}
		rs, okRS := strictInt(row["read_started_ns"])
		rf, okRF := strictInt(row["read_finished_ns"])
		if !okRS || !okRF || rs < 0 || rf < rs || rs < lastStart {
			return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_record"}
		}
		lastStart = rs
		if !deepEqualJSON(row["server_pid"], endpoint["server_pid"]) || !deepEqualJSON(row["process_start_ticks"], endpoint["process_start_ticks"]) {
			return nil, "", false, &EvidenceError{Code: "external_cpu_process_binding_mismatch"}
		}
		s := externalCPUSample{at: int64((uint64(rs) + uint64(rf)) >> 1), phase: row["phase"], reqID: row["request_id"]}
		if row["host_ticks"] != nil || row["service_ticks"] != nil {
			wantLen := 8
			if macos {
				wantLen = 4
			}
			hs, okH := toAnySlice(row["host_ticks"])
			if !okH || len(hs) != wantLen {
				return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_counters"}
			}
			host := make([]int64, wantLen)
			for i, rv := range hs {
				if v, ok := strictInt(rv); !ok || v < 0 {
					return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_counters"}
				} else {
					host[i] = v
				}
			}
			svc, okSvc := strictInt(row["service_ticks"])
			boot, okBoot := row["boot_id"].(string)
			hz, okHZ := strictInt(row["clock_ticks_per_second"])
			if !okSvc || svc < 0 || row["missing_reason"] != nil || !okBoot || boot == "" || !okHZ || hz <= 0 || (macos && hz != ExternalCPUMacOSTicksPerSecond) {
				return nil, "", false, &EvidenceError{Code: "invalid_external_cpu_counters"}
			}
			s.known, s.host, s.service, s.bootID, s.hz = true, host, svc, boot, hz
		} else if s.miss = asString(row["missing_reason"]); s.miss == "" {
			s.miss = "source_unavailable"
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
	var idle, iowait int64
	for i := range b.host {
		d := b.host[i] - a.host[i]
		total += d
		if i == 3 {
			idle = d
		} else if i == 4 {
			iowait = d
		}
	}
	if total == 0 {
		return 0, 0, "zero_host_interval"
	}
	busy := total - idle
	if !macos {
		busy -= iowait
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
func extMinTicks(macos bool) int64 {
	if macos {
		return minMacOSExternalCPUTicks
	}
	return minExternalCPUTicks
}
func isZeroHostStep(prev, cur externalCPUSample, rawGapNS int64) bool {
	return extCPUStepValid(prev, cur, rawGapNS) && slices.Equal(cur.host, prev.host)
}
func isSubResStep(prev, cur externalCPUSample, rawGapNS int64, macos bool) bool {
	if !extCPUStepValid(prev, cur, rawGapNS) {
		return false
	}
	total, _, r := extCPUSpan(prev, cur, macos)
	return total < extMinTicks(macos) && (r == "" || r == "zero_host_interval" || r == "host_process_counter_skew")
}
func macOSZeroFlush(samples []externalCPUSample, zStart, zEnd int, rawGapNS int64, maxZeroSpanNS float64) (int, float64, string, bool) {
	nextIdx := zEnd + 1
	if nextIdx >= len(samples) || !extCPUStepValid(samples[zEnd], samples[nextIdx], rawGapNS) || float64(samples[nextIdx].at-samples[zStart].at) > maxZeroSpanNS {
		return 0, 0, "", false
	}
	total, pct, reason := extCPUSpan(samples[zStart], samples[nextIdx], true)
	return nextIdx, pct, reason, total >= minMacOSExternalCPUTicks
}
func extRow(startNS any, cur externalCPUSample, val any, reason string) map[string]any {
	return map[string]any{"start_ns": startNS, "end_ns": cur.at, "value_percent": val, "missing_reason": strOrNil(reason), "phase": cur.phase, "request_id": cur.reqID}
}

func appendSubResExternalCPU(intervals []map[string]any, samples []externalCPUSample, runStart, runEnd int, maxCoalesceNS float64, macos bool) []map[string]any {
	minTicks, n := extMinTicks(macos), runEnd-runStart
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
			for m := j + 1; m < endIdx; m++ {
				intervals = append(intervals, extRow(samples[runStart+j].at, samples[runStart+m], nil, "coalesced_sub_resolution"))
			}
			_, pct, _ := extCPUSpan(samples[runStart+j], samples[runStart+endIdx], macos)
			intervals, j = append(intervals, extRow(samples[runStart+j].at, samples[runStart+endIdx], pct, "")), endIdx
			continue
		}
		lim := j + 1
		for lim+1 <= n && !canCover[lim] && float64(samples[runStart+lim+1].at-samples[runStart+j].at) <= maxCoalesceNS {
			lim++
		}
		for m := j + 1; m < lim; m++ {
			intervals = append(intervals, extRow(samples[runStart+j].at, samples[runStart+m], nil, "coalesced_sub_resolution"))
		}
		_, _, r := extCPUSpan(samples[runStart+j], samples[runStart+lim], macos)
		if r == "" {
			r = "below_resolution_interval"
		}
		intervals, j = append(intervals, extRow(samples[runStart+j].at, samples[runStart+lim], nil, r)), lim
	}
	return intervals
}

func reduceExternalCPU(records []map[string]any, endpoint map[string]any, intervalMS int64, policyMaxNS float64, hasPolicyMax bool) (map[string]any, error) {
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
	intervals := make([]map[string]any, 0, len(samples))
	for i := 0; i < len(samples); {
		cur := samples[i]
		if !cur.known || i == 0 {
			reason := cur.miss
			if cur.known {
				reason = "baseline_only"
			}
			intervals, i = append(intervals, extRow(nil, cur, nil, reason)), i+1
			continue
		}
		prev := samples[i-1]
		switch {
		case !prev.known:
			intervals, i = append(intervals, extRow(prev.at, cur, nil, "previous_sample_missing")), i+1
		case cur.bootID != prev.bootID || cur.hz != prev.hz:
			intervals, i = append(intervals, extRow(prev.at, cur, nil, "counter_identity_changed")), i+1
		case cur.at <= prev.at:
			intervals, i = append(intervals, extRow(prev.at, cur, nil, "nonpositive_interval")), i+1
		case cur.at-prev.at > rawGapNS:
			intervals, i = append(intervals, extRow(prev.at, cur, nil, "sampling_gap")), i+1
		default:
			if macos && isZeroHostStep(prev, cur, rawGapNS) {
				zStart, zEnd := i-1, i
				for zEnd+1 < len(samples) && isZeroHostStep(samples[zEnd], samples[zEnd+1], rawGapNS) {
					zEnd++
				}
				if nextIdx, pct, r, ok := macOSZeroFlush(samples, zStart, zEnd, rawGapNS, maxZeroSpanNS); ok {
					for m := zStart + 1; m <= zEnd; m++ {
						intervals = append(intervals, extRow(samples[zStart].at, samples[m], nil, "coalesced_sub_resolution"))
					}
					var val any
					if r == "" {
						val = pct
					}
					intervals, i = append(intervals, extRow(samples[zStart].at, samples[nextIdx], val, r)), nextIdx+1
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
			var val any
			if r == "" {
				val = pct
			}
			intervals, i = append(intervals, extRow(prev.at, cur, val, r)), i+1
		}
	}
	validCnt := 0
	var maxPct any
	for _, iv := range intervals {
		if v, ok := strictFiniteFloat(iv["value_percent"]); ok {
			validCnt++
			if maxPct == nil || v > maxPct.(float64) {
				maxPct = v
			}
		}
	}
	thirdLim := "iowait_excluded_guest_not_double_counted"
	if macos {
		thirdLim = "darwin_user_nice_system_idle_seconds_converted_to_microseconds"
	}
	return map[string]any{
		"source": source, "intervals": intervals, "sample_count": len(records), "valid_intervals": validCnt,
		"observed_max_percent": maxPct, "comparison_eligible": false,
		"limitations": []string{
			"host_capacity_percent_not_single_core_percent", "host_busy_minus_bound_pid_includes_collector_kernel_and_other_work",
			thirdLim, "service_children_not_subtracted", "sequential_reads_not_atomic_no_negative_clamping", "request_coverage_and_frozen_threshold_assessed_separately",
		},
	}, nil
}

func AssessExternalCPUWindows(reduction map[string]any, requests []map[string]any, policy map[string]any) map[string]any {
	intervals, rows, allEligible := asMapSlice(reduction["intervals"]), make([]map[string]any, 0, len(requests)), len(requests) > 0
	var maxIntervalNS, maxCPUPct float64
	policyFrozen := false
	if sec, okS := strictFiniteFloat(asMap(policy)["max_external_interval_seconds"]); okS {
		if pct, okP := strictFiniteFloat(asMap(policy)["max_external_cpu_percent"]); okP {
			maxIntervalNS, maxCPUPct, policyFrozen = sec*1e9, pct, true
		}
	}
	type span struct{ a, b int64 }
	for _, req := range requests {
		left, okL := strictInt(req["t_send_ns"])
		right, okR := strictInt(req["t_terminal_ns"])
		reasonSet, values, spans := map[string]struct{}{}, []float64{}, []span{}
		if !policyFrozen {
			reasonSet["external_load_tolerance_not_frozen"] = struct{}{}
		}
		var coverage int64
		var durationOut, covRatioOut, maxObs any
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
				values, spans = append(values, pct), append(spans, span{max(a, left), min(b, right)})
			}
			slices.SortFunc(spans, func(x, y span) int { return cmp.Or(cmp.Compare(x.a, y.a), cmp.Compare(x.b, y.b)) })
			cursor := left
			for _, sp := range spans {
				if st := max(cursor, sp.a); sp.b > st {
					coverage += sp.b - st
				}
				cursor = max(cursor, sp.b)
			}
			if coverage != dur {
				reasonSet["external_load_request_coverage_incomplete"] = struct{}{}
			}
			if policyFrozen && slices.ContainsFunc(values, func(v float64) bool { return v > maxCPUPct }) {
				reasonSet["external_load_frozen_tolerance_exceeded"] = struct{}{}
			}
			covRatioOut = float64(coverage) / float64(dur)
		}
		reasons := sortedKeys(reasonSet)
		eligible := len(reasons) == 0
		allEligible = allEligible && eligible
		if len(values) > 0 {
			maxObs = slices.Max(values)
		}
		rows = append(rows, map[string]any{
			"request_id": req["request_id"], "execution_state": req["execution_state"], "covered_ns": coverage,
			"duration_ns": durationOut, "coverage_ratio": covRatioOut, "observed_max_percent": maxObs,
			"observed_intervals": len(values), "eligible": eligible, "reasons": reasons,
		})
	}
	var polOut any
	if policy != nil {
		polOut = policy
	}
	return map[string]any{
		"policy": polOut, "requests": rows, "all_requests_eligible": allEligible,
		"limitations": []string{
			"threshold_applies_to_bracketing_interval_averages_not_instantaneous_load",
			"cross_request_intervals_are_not_independent_observations",
			"not_full_environment_or_performance_comparison_authorization",
		},
	}
}
