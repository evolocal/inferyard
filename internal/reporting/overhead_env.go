package reporting

import (
	"fmt"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
)

var (
	boundaryEnvLimitations = []string{
		"bracketing_cpu_average_not_instantaneous_external_load",
		"environment_changes_between_boundaries_unknown",
		"guards_outside_latency_can_affect_cache_and_request_spacing",
		"no_periodic_sampler_schedule_claim_for_baseline_arm",
	}
	overheadEnvLimitations = []string{
		"endpoint_agreement_does_not_prove_request_window_stationarity",
		"resource_off_arms_without_observations_remain_unqualified",
		"no_environment_eligibility_inherited_from_other_arms",
		"performance_comparison_requires_other_metric_and_protocol_gates",
	}
)

func groupBoundaryRecords(records []map[string]any) (map[string][]map[string]any, error) {
	byRequest := map[string][]map[string]any{}
	last := int64(-1)
	for _, rec := range records {
		start, okS := strictInt(rec["read_started_ns"])
		end, okE := strictInt(rec["read_finished_ns"])
		boundary, _ := rec["boundary"].(string)
		envMap := asMap(rec["environment"])
		cpuMap := asMap(rec["cpu"])
		minStart := int64(0)
		if last > minStart {
			minStart = last
		}
		if !okS || !okE || start < minStart || end < start ||
			(boundary != "before_send" && boundary != "after_terminal") ||
			envMap == nil || cpuMap == nil {
			return nil, evidence.NewEvidenceError("invalid_boundary_environment_record")
		}
		last = end
		cStart, okCS := strictInt(cpuMap["read_started_ns"])
		cEnd, okCE := strictInt(cpuMap["read_finished_ns"])
		if !evidence.ValuesEqual(cpuMap["phase"], rec["phase"]) ||
			!evidence.ValuesEqual(cpuMap["request_id"], rec["request_id"]) ||
			!okCS || !okCE || cStart < start || cEnd < cStart || cEnd > end {
			return nil, evidence.NewEvidenceError("boundary_cpu_observation_binding_mismatch")
		}
		if reqID, okID := rec["request_id"].(string); okID {
			byRequest[reqID] = append(byRequest[reqID], rec)
		}
	}
	return byRequest, nil
}

// QualifyBoundaryEnvironment rebuilds outside_request_environment_qualification.v1 for a trial,
// matching cli/src/inferyard/analysis/boundary_environment.py:qualify_boundary_environment.
func QualifyBoundaryEnvironment(
	root string,
	data *analysis.TrialData,
	sealed map[string]any,
	reads *evidence.TrialEvidence,
) (map[string]any, error) {
	if reads == nil {
		var err error
		reads, err = evidence.LoadTrialEvidence(root, evidence.LoadOptions{AllowUnsealed: true})
		if err != nil {
			return nil, err
		}
	}
	boSealed, err := evidence.ObservationSealed(reads, "boundary_observer", "", "", sealed)
	if err != nil {
		return nil, err
	}
	_, reqEnvSealed := evidence.HasManifestFile(sealed, "request-environment.jsonl")
	if !boSealed || !reqEnvSealed {
		return map[string]any{
			"eligible":      false,
			"reasons":       []string{"boundary_environment_evidence_missing"},
			"evidence_refs": []map[string]any{},
		}, nil
	}
	observed, err := reads.Observation("boundary_observer", "", "")
	if err != nil {
		return nil, err
	}
	collector := "linux-resource.v2"
	if rawC, exists := observed["collector"]; exists {
		cStr, okC := rawC.(string)
		if !okC {
			return nil, evidence.NewEvidenceError("boundary_observer_contract_mismatch")
		}
		collector = cStr
	}
	wantContract, cErr := BoundaryContract(collector)
	if cErr != nil || !evidence.ValuesEqual(observed, wantContract) {
		return nil, evidence.NewEvidenceError("boundary_observer_contract_mismatch")
	}
	records, issues, err := reads.CheckedJSONL("request-environment.jsonl")
	if err != nil {
		return nil, err
	}
	if len(issues) > 0 {
		return nil, evidence.NewEvidenceError("invalid_boundary_environment_log")
	}
	obsRef, err := reads.ObservationRef("boundary_observer", "", "")
	if err != nil {
		return nil, err
	}
	logRef, err := reads.LogRef("request-environment.jsonl")
	if err != nil {
		return nil, err
	}
	evidenceRefs := []map[string]any{obsRef, logRef}
	byRequest, err := groupBoundaryRecords(records)
	if err != nil {
		return nil, err
	}

	policy := asMap(asMap(data.Plan["experiment"])["performance_environment"])
	reasons := map[string]struct{}{}
	if policy == nil {
		reasons["performance_environment_policy_missing"] = struct{}{}
	}
	observations := []map[string]any{}
	windows := []map[string]any{}
	if len(data.Requests) == 0 {
		reasons["request_execution_scope_incomplete"] = struct{}{}
	}
	endpoint := asMap(data.Config["endpoint"])
	for _, req := range data.Requests {
		key, okKey := req["request_id"].(string)
		if !okKey || key == "" {
			label := asString(req["case_id"])
			if label == "" {
				label = "not_executed"
			}
			reasons["boundary_window_incomplete:"+label] = struct{}{}
			continue
		}
		pair := byRequest[key]
		left, okL := strictInt(req["t_send_ns"])
		right, okR := strictInt(req["t_terminal_ns"])
		state := asString(req["execution_state"])
		if len(pair) != 2 ||
			pair[0]["boundary"] != "before_send" || pair[1]["boundary"] != "after_terminal" ||
			pair[0]["phase"] != "formal" || pair[1]["phase"] != "formal" ||
			!okL || !okR || right <= left ||
			(state != "completed" && state != "failed") {
			reasons["boundary_window_incomplete:"+key] = struct{}{}
			continue
		}
		p0Fin, _ := strictInt(pair[0]["read_finished_ns"])
		p1Start, _ := strictInt(pair[1]["read_started_ns"])
		if p0Fin > left || p1Start < right {
			reasons["boundary_observation_inside_request:"+key] = struct{}{}
			continue
		}
		for _, r := range pair {
			rs, _ := strictInt(r["read_started_ns"])
			rf, _ := strictInt(r["read_finished_ns"])
			observations = append(observations, map[string]any{
				"monotonic_ns": (rs + rf) / 2,
				"snapshot":     r["environment"],
			})
		}
		if policy != nil {
			maxExtSec, _ := strictFiniteFloat(policy["max_external_interval_seconds"])
			intervalMS := max(int64(1), int64(maxExtSec*500))
			cpuRows := []map[string]any{asMap(pair[0]["cpu"]), asMap(pair[1]["cpu"])}
			reduction, err := analysis.ReduceExternalCPU(cpuRows, endpoint, intervalMS)
			if err != nil {
				return nil, err
			}
			winRes := analysis.AssessExternalCPUWindows(reduction, []map[string]any{req}, policy)
			winList := asMapSlice(winRes["requests"])
			if len(winList) > 0 {
				win := winList[0]
				windows = append(windows, win)
				if !asBool(win["eligible"]) {
					for _, r := range extractStrings(win["reasons"]) {
						reasons[key+":"+r] = struct{}{}
					}
				}
			}
		}
	}

	endpoints := make([]map[string]any, 2)
	for i, stage := range []string{"start", "end"} {
		okStage, err := evidence.ObservationSealed(reads, "environment", stage, "", sealed)
		if err != nil {
			return nil, err
		}
		if okStage {
			obs, err := reads.Observation("environment", stage, "")
			if err != nil {
				return nil, err
			}
			endpoints[i] = obs
		} else {
			endpoints[i] = map[string]any{}
		}
	}
	envRes, err := analysis.AssessEnvironment(endpoints[0], endpoints[1], observations, asMap(data.Config["conditions"]), []map[string]any{})
	if err != nil {
		return nil, err
	}
	for _, r := range extractStrings(envRes["reasons"]) {
		reasons[r] = struct{}{}
	}
	sortedReasons := sortedSetKeys(reasons)
	return map[string]any{
		"definition":      "outside_request_environment_qualification.v1",
		"eligible":        len(sortedReasons) == 0,
		"reasons":         sortedReasons,
		"evidence_refs":   evidenceRefs,
		"request_windows": windows,
		"environment":     envRes,
		"limitations":     append([]string(nil), boundaryEnvLimitations...),
	}, nil
}

// EnvironmentRecord extracts endpoint identity snapshots and environment qualification for one trial,
// matching cli/src/inferyard/analysis/engine_overhead.py:environment_record.
func EnvironmentRecord(
	root string,
	data *analysis.TrialData,
	requireBoundary bool,
	reads *evidence.TrialEvidence,
) (map[string]any, error) {
	if reads == nil {
		var err error
		reads, err = evidence.LoadTrialEvidence(root, evidence.LoadOptions{AllowUnsealed: true})
		if err != nil {
			return nil, err
		}
	}
	if reads.Manifest() == nil {
		return nil, evidence.NewEvidenceError("invalid_json_evidence")
	}
	sealed := asMap(reads.Manifest()["files"])
	endpoints := make([]map[string]any, 0, 2)
	evidenceRefs := []map[string]any{}
	reasons := []string{}
	for _, stage := range []string{"start", "end"} {
		okStage, err := evidence.ObservationSealed(reads, "environment", stage, "", sealed)
		if err != nil {
			return nil, err
		}
		if !okStage {
			reasons = append(reasons, fmt.Sprintf("environment_endpoint_unsealed_or_missing:environment.%s.json", stage))
			endpoints = append(endpoints, map[string]any{})
		} else {
			obs, err := reads.Observation("environment", stage, "")
			if err != nil {
				return nil, err
			}
			ref, err := reads.ObservationRef("environment", stage, "")
			if err != nil {
				return nil, err
			}
			endpoints = append(endpoints, obs)
			evidenceRefs = append(evidenceRefs, ref)
		}
	}
	qual := asMap(asMap(data.Summary["measurement_context"])["environment_qualification"])
	collSealed, err := evidence.ObservationSealed(reads, "collector", "", "", sealed)
	if err != nil {
		return nil, err
	}
	boundaryOnly := false
	if collSealed {
		collObs, err := reads.Observation("collector", "", "")
		if err != nil {
			return nil, err
		}
		boundaryOnly = asString(collObs["collector"]) == "boundary-only.v1"
	}
	if boundaryOnly || requireBoundary {
		bracketed, err := QualifyBoundaryEnvironment(root, data, sealed, reads)
		if err != nil {
			return nil, err
		}
		evidenceRefs = append(evidenceRefs, asMapSlice(bracketed["evidence_refs"])...)
		if boundaryOnly {
			qual = bracketed
		} else {
			merged := map[string]struct{}{}
			for _, r := range extractStrings(qual["reasons"]) {
				merged[r] = struct{}{}
			}
			for _, r := range extractStrings(bracketed["reasons"]) {
				merged[r] = struct{}{}
			}
			lims := append(extractStrings(qual["limitations"]), extractStrings(bracketed["limitations"])...)
			qual = map[string]any{
				"definition":  "periodic_and_outside_request_environment.v1",
				"eligible":    asBool(qual["eligible"]) && asBool(bracketed["eligible"]),
				"reasons":     sortedSetKeys(merged),
				"limitations": lims,
			}
		}
	}
	return map[string]any{
		"run_id":           data.Run["run_id"],
		"endpoints":        endpoints,
		"evidence_refs":    evidenceRefs,
		"endpoint_reasons": reasons,
		"qualification":    qual,
	}, nil
}

// AssessEnvironments evaluates environment identity and qualification across ABBA arms and a target run,
// matching cli/src/inferyard/analysis/engine_overhead.py:assess_environments.
func AssessEnvironments(arms []map[string]any, target map[string]any) map[string]any {
	records := make([]map[string]any, 0, len(arms)+1)
	records = append(records, arms...)
	records = append(records, target)

	reasons := map[string]struct{}{}
	if len(arms) != 4 {
		reasons["four_arm_environments_required"] = struct{}{}
	}
	allEndpoints := []map[string]any{}
	for _, r := range records {
		allEndpoints = append(allEndpoints, asMapSlice(r["endpoints"])...)
	}
	fields := analysis.EnvironmentFields(allEndpoints, true)

	var baseline map[string]any
	details := make([]map[string]any, 0, len(records))
	for index, record := range records {
		label := fmt.Sprintf("arm_%d", index+1)
		if index == len(arms) {
			label = "target"
		}
		local := map[string]struct{}{}
		for _, r := range extractStrings(record["endpoint_reasons"]) {
			local[r] = struct{}{}
		}
		for _, endpoint := range asMapSlice(record["endpoints"]) {
			identity := make(map[string]any, len(fields))
			for _, f := range fields {
				v := endpoint[f]
				identity[f] = v
				if v == nil {
					local["environment_identity_unknown:"+f] = struct{}{}
				}
			}
			if baseline == nil {
				baseline = identity
			} else {
				for _, f := range fields {
					if !evidence.ValuesEqual(identity[f], baseline[f]) {
						local["environment_identity_changed:"+f] = struct{}{}
					}
				}
			}
		}
		qual := asMap(record["qualification"])
		if !asBool(qual["eligible"]) {
			local["request_window_environment_not_qualified"] = struct{}{}
			for _, r := range extractStrings(qual["reasons"]) {
				local[r] = struct{}{}
			}
		}
		sortedLocal := sortedSetKeys(local)
		for _, r := range sortedLocal {
			reasons[label+":"+r] = struct{}{}
		}
		refs := asMapSlice(record["evidence_refs"])
		if refs == nil {
			refs = []map[string]any{}
		}
		details = append(details, map[string]any{
			"role":                     label,
			"run_id":                   record["run_id"],
			"eligible":                 len(sortedLocal) == 0,
			"reasons":                  sortedLocal,
			"evidence_refs":            refs,
			"qualification_definition": qual["definition"],
			"limitations":              extractStrings(qual["limitations"]),
		})
	}
	sortedReasons := sortedSetKeys(reasons)
	return map[string]any{
		"definition":  "abba_target_environment_qualification.v1",
		"eligible":    len(sortedReasons) == 0,
		"reasons":     sortedReasons,
		"runs":        details,
		"limitations": append([]string(nil), overheadEnvLimitations...),
	}
}

func extractStrings(v any) []string {
	if v == nil {
		return []string{}
	}
	if ss, ok := v.([]string); ok {
		if ss == nil {
			return []string{}
		}
		return append([]string(nil), ss...)
	}
	if sl, ok := v.([]any); ok {
		out := make([]string, 0, len(sl))
		for _, item := range sl {
			if s, sOk := item.(string); sOk {
				out = append(out, s)
			}
		}
		return out
	}
	return []string{}
}
