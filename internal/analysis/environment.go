package analysis

// Environment field lists matching cli/src/inferyard/analysis/environment.py.
var (
	LinuxFields = []string{
		"ac_online", "profile", "governor", "epp", "scaling_driver", "kernel", "architecture",
		"cpu_model", "logical_cpus", "memory_total_bytes",
	}
	MacOSFields = []string{
		"platform", "ac_online", "profile", "macos_power_policy", "kernel", "architecture", "cpu_model",
		"logical_cpus", "memory_total_bytes",
	}
)

// SealedArtifact captures one sealed observation or JSONL log input for MeasurementContext,
// decoupling internal/analysis from internal/evidence.
type SealedArtifact struct {
	Sealed           bool
	InvalidSnapshot  bool
	Snapshot         map[string]any
	Records          []map[string]any
	TruncationIssues []string
	EvidenceRef      map[string]any
}

// MeasurementContextInput bundles all sealed environment/schedule/external-CPU inputs.
type MeasurementContextInput struct {
	Start             SealedArtifact
	End               SealedArtifact
	EnvironmentLog    SealedArtifact
	ScheduleLog       SealedArtifact
	ExternalCPULog    SealedArtifact
	Config            map[string]any
	Requests          []map[string]any
	PerformancePolicy map[string]any
}

// EnvironmentFields selects macOS or Linux environment fields for the given snapshots.
func EnvironmentFields(snapshots []map[string]any, includePolicy bool) []string {
	for _, s := range snapshots {
		if asString(s["platform"]) == "Darwin" {
			return append([]string{}, MacOSFields...)
		}
	}
	out := append([]string{}, LinuxFields...)
	if includePolicy {
		out = append(out, "cpu_policies")
	}
	return out
}

// AssessEnvironment assesses host environment identity, stability, swap activity, and sampling gaps.
func AssessEnvironment(
	start, end map[string]any,
	observations []map[string]any,
	conditions map[string]any,
	requests []map[string]any,
) (map[string]any, error) {
	reasonSet := map[string]struct{}{}
	if len(start) == 0 || len(end) == 0 {
		reasonSet["environment_endpoints_missing"] = struct{}{}
	}
	if start == nil {
		start = map[string]any{}
	}
	if end == nil {
		end = map[string]any{}
	}
	snapshots := make([]map[string]any, 0, len(observations)+2)
	snapshots = append(snapshots, start)
	times := make([]int64, 0, len(observations))
	for _, item := range observations {
		mono, okMono := strictInt(item["monotonic_ns"])
		snap, okSnap := item["snapshot"].(map[string]any)
		if !okMono || mono < 0 || !okSnap || snap == nil {
			return nil, &EvidenceError{Code: "invalid_environment_observation"}
		}
		times = append(times, mono)
		snapshots = append(snapshots, snap)
	}
	snapshots = append(snapshots, end)

	if len(times) == 0 {
		reasonSet["environment_timeline_missing"] = struct{}{}
	}
	for i := 0; i+1 < len(times); i++ {
		if times[i+1] <= times[i] {
			return nil, &EvidenceError{Code: "environment_clock_not_increasing"}
		}
	}

	for _, field := range EnvironmentFields(snapshots, false) {
		anyNil := false
		changed := false
		for i, s := range snapshots {
			v := s[field]
			if v == nil {
				anyNil = true
			} else if i > 0 && snapshots[0][field] != nil && !deepEqualJSON(v, snapshots[0][field]) {
				changed = true
			}
		}
		if anyNil {
			reasonSet["environment_unknown:"+field] = struct{}{}
		} else if changed {
			reasonSet["environment_changed:"+field] = struct{}{}
		}
		if condVal, exists := conditions[field]; exists && RequiresEnvMatch(conditions, field) {
			for _, s := range snapshots {
				if !deepEqualJSON(s[field], condVal) {
					reasonSet["frozen_environment_mismatch:"+field] = struct{}{}
					break
				}
			}
		}
	}

	for _, field := range []string{"pswpin", "pswpout"} {
		vals := make([]int64, len(snapshots))
		unknown := false
		for i, s := range snapshots {
			sp := asMap(s["swap_pages"])
			var raw any
			if sp != nil {
				raw = sp[field]
			}
			v, okV := strictInt(raw)
			if !okV || v < 0 {
				unknown = true
				break
			}
			vals[i] = v
		}
		if unknown {
			reasonSet["swap_counter_unknown:"+field] = struct{}{}
			continue
		}
		reset := false
		for i := 0; i+1 < len(vals); i++ {
			if vals[i+1] < vals[i] {
				reset = true
				break
			}
		}
		if reset {
			reasonSet["swap_counter_reset:"+field] = struct{}{}
		} else if vals[len(vals)-1] > vals[0] {
			reasonSet["system_swap_activity:"+field] = struct{}{}
		}
	}

	gaps := []int64{}
	for _, row := range requests {
		if row["t_send_ns"] == nil || row["t_terminal_ns"] == nil {
			continue
		}
		left, okL := strictInt(row["t_send_ns"])
		right, okR := strictInt(row["t_terminal_ns"])
		if !okL || !okR {
			continue
		}
		inside := []int64{}
		nearLeft := false
		for _, t := range times {
			if t >= left && t <= right {
				inside = append(inside, t)
			}
			diff := t - left
			if diff < 0 {
				diff = -diff
			}
			if diff <= 1_000_000_000 {
				nearLeft = true
			}
		}
		points := make([]int64, 0, len(inside)+2)
		points = append(points, left)
		points = append(points, inside...)
		points = append(points, right)
		var gap int64
		for i := 0; i+1 < len(points); i++ {
			d := points[i+1] - points[i]
			if i == 0 || d > gap {
				gap = d
			}
		}
		gaps = append(gaps, gap)
		if len(inside) == 0 && !nearLeft {
			reasonSet["environment_request_window_unobserved"] = struct{}{}
		}
		if gap > 2_000_000_000 {
			reasonSet["environment_sampling_gap"] = struct{}{}
		}
	}

	isDarwin := false
	for _, s := range snapshots {
		if asString(s["platform"]) == "Darwin" {
			isDarwin = true
			break
		}
	}
	var policies map[string]any
	if isDarwin {
		polSnaps := make([]any, len(snapshots))
		for i, s := range snapshots {
			polSnaps[i] = s["macos_power_policy"]
		}
		policies = AssessPowerPolicy(polSnaps, conditions)
	} else {
		polSnaps := make([]any, len(snapshots))
		for i, s := range snapshots {
			polSnaps[i] = s["cpu_policies"]
		}
		policies = AssessCPUPolicies(polSnaps, conditions)
	}
	for _, r := range policies["reasons"].([]string) {
		reasonSet[r] = struct{}{}
	}

	var largestGap any
	if len(gaps) > 0 {
		m := gaps[0]
		for _, g := range gaps[1:] {
			if g > m {
				m = g
			}
		}
		largestGap = m
	}
	policyLim := "cpu_policies_observed_not_atomic"
	if !asBool(policies["complete_and_stable"]) {
		policyLim = "cpu_policy_inventory_missing_or_incomplete"
	}
	reasons := sortedKeys(reasonSet)
	return map[string]any{
		"cpu_policies":                policies,
		"stable_observed_environment": len(reasons) == 0,
		"reasons":                     reasons,
		"observation_count":           len(times),
		"largest_request_gap_ns":      largestGap,
		"limitations": []string{
			"changes_between_observations_unknown",
			policyLim,
			"external_load_not_fully_observed",
		},
		"comparison_eligible": false,
	}, nil
}

// AssessSchedule validates collector schedule.jsonl rows and summarizes periodic/boundary work.
func AssessSchedule(records []map[string]any, intervalMS int64) (map[string]any, error) {
	periodic := make([]map[string]any, 0, len(records))
	var boundaryWork int64
	boundaryCount := 0
	var maxWork, maxLate int64
	exceeds := 0

	for _, row := range records {
		if asString(row["kind"]) == "resource_boundary" {
			left, okL := strictInt(row["read_started_ns"])
			right, okR := strictInt(row["read_finished_ns"])
			if !okL || !okR || left < 0 || right < left {
				return nil, &EvidenceError{Code: "invalid_resource_boundary_schedule"}
			}
			boundaryWork += right - left
			boundaryCount++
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
		late, work := vals[2], vals[3]
		if len(periodic) == 0 || work > maxWork {
			maxWork = work
		}
		if len(periodic) == 0 || late > maxLate {
			maxLate = late
		}
		if work > intervalMS*1_000_000 {
			exceeds++
		}
		periodic = append(periodic, row)
	}
	var maxWorkOut, maxLateOut any
	if len(periodic) > 0 {
		maxWorkOut = maxWork
		maxLateOut = maxLate
	}
	return map[string]any{
		"periodic_samples":            len(periodic),
		"boundary_samples":            boundaryCount,
		"max_work_ns":                 maxWorkOut,
		"max_late_ns":                 maxLateOut,
		"work_exceeds_interval_count": exceeds,
		"boundary_work_ns":            boundaryWork,
		"overhead_gate":               "not_verified",
		"limitations": []string{
			"schedule_cost_is_not_workload_perturbation",
			"frozen_abba_overhead_experiment_required",
		},
	}, nil
}

// EnvironmentQualification computes observed_environment_qualification.v1 eligibility.
func EnvironmentQualification(
	environment, externalRequests, schedule map[string]any,
	requests []map[string]any,
	intervalMS int64,
) map[string]any {
	reasonSet := map[string]struct{}{}
	if rawR, ok := toAnySlice(environment["reasons"]); ok {
		for _, r := range rawR {
			reasonSet[asString(r)] = struct{}{}
		}
	}
	if !asBool(environment["stable_observed_environment"]) {
		reasonSet["environment_not_stable_and_complete"] = struct{}{}
	}
	if !asBool(asMap(environment["cpu_policies"])["complete_and_stable"]) {
		reasonSet["cpu_policy_qualification_failed"] = struct{}{}
	}
	if !asBool(externalRequests["all_requests_eligible"]) {
		reasonSet["external_load_qualification_failed"] = struct{}{}
	}
	scopeIncomplete := len(requests) == 0
	for _, r := range requests {
		st := asString(r["execution_state"])
		if st != "completed" && st != "failed" {
			scopeIncomplete = true
			break
		}
	}
	if scopeIncomplete {
		reasonSet["request_execution_scope_incomplete"] = struct{}{}
	}
	if ps, _ := strictInt(schedule["periodic_samples"]); ps == 0 {
		reasonSet["collector_schedule_missing"] = struct{}{}
	}
	if we, _ := strictInt(schedule["work_exceeds_interval_count"]); we > 0 {
		reasonSet["collector_work_exceeds_interval"] = struct{}{}
	}
	maxLate, okLate := strictInt(schedule["max_late_ns"])
	if !okLate || maxLate > intervalMS*2_000_000 {
		reasonSet["collector_schedule_lateness_unknown_or_excessive"] = struct{}{}
	}
	for _, row := range asMapSlice(externalRequests["requests"]) {
		if rawR, ok := toAnySlice(row["reasons"]); ok {
			for _, r := range rawR {
				reasonSet[asString(r)] = struct{}{}
			}
		}
	}
	reasons := sortedKeys(reasonSet)
	return map[string]any{
		"definition":    "observed_environment_qualification.v1",
		"eligible":      len(reasons) == 0,
		"reasons":       reasons,
		"request_count": len(requests),
		"limitations": []string{
			"sampled_conditions_not_proof_of_continuous_stationarity",
			"external_load_is_bracketing_interval_average",
			"environment_prerequisite_not_pair_comparison_authorization",
			"matching_workload_collector_overhead_evidence_still_required",
		},
	}
}

// MeasurementContext reduces sealed environment, schedule, and external CPU artifacts.
func MeasurementContext(input MeasurementContextInput) (map[string]any, error) {
	evidence := []map[string]any{}
	missing := []string{}

	loadEndpoint := func(name string, art SealedArtifact) (map[string]any, error) {
		if !art.Sealed {
			missing = append(missing, "unsealed_or_missing:environment."+name+".json")
			return map[string]any{}, nil
		}
		if art.InvalidSnapshot || art.Snapshot == nil {
			return nil, &EvidenceError{Code: "invalid_environment_snapshot"}
		}
		if art.EvidenceRef != nil {
			evidence = append(evidence, art.EvidenceRef)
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
			evidence = append(evidence, art.EvidenceRef)
		}
		return art.Records
	}

	startSnap, err := loadEndpoint("start", input.Start)
	if err != nil {
		return nil, err
	}
	endSnap, err := loadEndpoint("end", input.End)
	if err != nil {
		return nil, err
	}
	envRows := loadLog("environment.jsonl", input.EnvironmentLog)
	schedRows := loadLog("schedule.jsonl", input.ScheduleLog)

	environment, err := AssessEnvironment(startSnap, endSnap, envRows, asMap(input.Config["conditions"]), input.Requests)
	if err != nil {
		return nil, err
	}
	mergedReasons := map[string]struct{}{}
	for _, r := range environment["reasons"].([]string) {
		mergedReasons[r] = struct{}{}
	}
	for _, m := range missing {
		mergedReasons[m] = struct{}{}
	}
	environment["reasons"] = sortedKeys(mergedReasons)
	environment["stable_observed_environment"] = asBool(environment["stable_observed_environment"]) && len(missing) == 0

	var extRows []map[string]any
	if input.ExternalCPULog.Sealed {
		if len(input.ExternalCPULog.TruncationIssues) > 0 {
			return nil, &EvidenceError{Code: "invalid_external_cpu_jsonl"}
		}
		extRows = input.ExternalCPULog.Records
		if input.ExternalCPULog.EvidenceRef != nil {
			evidence = append(evidence, input.ExternalCPULog.EvidenceRef)
		}
	}
	intervalMS, _ := strictInt(asMap(input.Config["telemetry"])["interval_ms"])
	policyMaxNS, hasPolicyMax := policyMaxExternalIntervalNS(input.PerformancePolicy)
	external, err := reduceExternalCPU(extRows, asMap(input.Config["endpoint"]), intervalMS, policyMaxNS, hasPolicyMax)
	if err != nil {
		return nil, err
	}
	externalReqs := AssessExternalCPUWindows(external, input.Requests, input.PerformancePolicy)
	schedule, err := AssessSchedule(schedRows, intervalMS)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"environment_qualification":       EnvironmentQualification(environment, externalReqs, schedule, input.Requests, intervalMS),
		"external_cpu":                    external,
		"external_cpu_requests":           externalReqs,
		"environment":                     environment,
		"collector_schedule":              schedule,
		"evidence_refs":                   evidence,
		"performance_comparison_eligible": false,
	}, nil
}
