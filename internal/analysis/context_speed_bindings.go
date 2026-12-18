package analysis

import (
	"regexp"
	"slices"
)

var (
	csResponseKeys = []string{"command", "status", "completeness", "run_id", "evidence_dir", "limitations", "details"}
	csIdentifierRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	csRunRelations = map[string]bool{"initial": true, "repeat": true, "resume": true, "rerun": true, "derived": true}
)

// ContextSpeedErrorDocument builds a canonical error-branch context_speed_result.v1 document.
func ContextSpeedErrorDocument(code string, sourcePath any) map[string]any {
	return map[string]any{
		"schema_version": SchemaVersion,
		"kind":           ContextSpeedResultKind,
		"read_state":     "error",
		"error":          map[string]any{"code": code, "source_path": sourcePath},
	}
}

// ValidateContextSpeedResultBindings binds a readable result to verified plan and run documents,
// matching cli/src/inferyard/contracts/context_speed.py:validate_result_bindings.
func ValidateContextSpeedResultBindings(data, plan map[string]any, runs map[string]map[string]any) error {
	if err := ValidateContextSpeedResult(data); err != nil {
		return err
	}
	if asString(data["read_state"]) != "readable" {
		return csErr("readable_result_required")
	}
	if err := validateCSPlanCore(plan); err != nil {
		return err
	}
	src, exp := asMap(data["source"]), asMap(plan["experiment"])
	srcPlan, srcExp := asString(src["plan_sha256"]), asString(src["experiment_id"])
	workload, trials := asMapSlice(exp["workloads"])[0], asMapSlice(plan["trials"])
	if err := checkCS([]csCheck{
		{asString(exp["profile"]) == ContextSpeedProfile, "profile_mismatch"},
		{srcPlan == asString(plan["plan_sha256"]) && srcExp == asString(exp["experiment_id"]), "source_plan_mismatch"},
		{asString(src["workload_id"]) == asString(workload["workload_id"]), "source_workload_mismatch"},
		{len(trials) == ContextSpeedSampleCount, "source_trials_mismatch"},
	}); err != nil {
		return err
	}
	for i, s := range asMapSlice(data["samples"]) {
		t := trials[i]
		sRep, _ := strictInt(s["repeat_index"])
		tRep, okT := strictInt(t["repeat_index"])
		ord := stringSlice(t["case_order"])
		if asString(s["trial_id"]) != asString(t["trial_id"]) || !okT || sRep != tRep || len(ord) != 1 || ord[0] != asString(s["case_id"]) {
			return csErr("source_trial_mismatch")
		}
		if runRef := asMap(s["run"]); runRef != nil {
			rid := asString(runRef["run_id"])
			run := runs[rid]
			if run == nil {
				return csErr("source_run_missing")
			}
			if err := validateCSRunCore(run); err != nil {
				return err
			}
			if asString(run["run_id"]) != rid || asString(run["trial_id"]) != asString(s["trial_id"]) ||
				asString(run["plan_sha256"]) != srcPlan || asString(run["experiment_id"]) != srcExp ||
				asString(run["origin"]) != "measured" || asString(run["kind"]) != "run" || !deepEqualJSON(run["definition_versions"], exp["definition_versions"]) {
				return csErr("source_run_mismatch")
			}
		}
	}
	return nil
}

// ValidateContextSpeedResponse validates the CommandResult envelope and its exit-code relationship,
// matching cli/src/inferyard/contracts/context_speed.py:validate_response.
func ValidateContextSpeedResponse(envelope map[string]any, exitCode int) error {
	_, err := validateContextSpeedResponseBytes(envelope, exitCode)
	return err
}

func validateContextSpeedResponseBytes(envelope map[string]any, exitCode int) ([]byte, error) {
	cmd, okCmd := envelope["command"].(string)
	hasKeys := len(envelope) == len(csResponseKeys) && !slices.ContainsFunc(csResponseKeys, func(k string) bool { _, ok := envelope[k]; return !ok })
	if err := checkCS([]csCheck{
		{hasKeys, "response_fields_mismatch"},
		{okCmd && cmd == "speed-results" && envelope["run_id"] == nil, "response_identity_mismatch"},
		{isStrictStringList(envelope["limitations"]), "response_limitations_invalid"},
	}); err != nil {
		return nil, err
	}
	data, _ := envelope["details"].(map[string]any)
	raw, err := validateContextSpeedResultBytes(data)
	if err != nil {
		return nil, err
	}
	status, okS := envelope["status"].(string)
	comp, okC := envelope["completeness"].(string)
	evDir, okDir := envelope["evidence_dir"].(string)
	if asString(data["read_state"]) == "error" {
		return raw, checkCS([]csCheck{
			{(exitCode == 2 || exitCode == 4) && okS && status == "error" && okC && comp == "incomplete", "error_response_mismatch"},
			{envelope["evidence_dir"] == nil || okDir, "response_path_invalid"},
		})
	}
	if !okDir || evDir == "" {
		return nil, csErr("response_path_invalid")
	}
	if exitCode == 0 {
		allSealed := !slices.ContainsFunc(asMapSlice(data["samples"]), func(s map[string]any) bool {
			st, run := asString(s["execution_state"]), asMap(s["run"])
			return (st != "completed" && st != "failed") || run == nil || asString(run["integrity"]) != "sealed"
		})
		return raw, checkCS([]csCheck{
			{okS && status == "finished" && okC && comp == "complete", "complete_response_mismatch"},
			{allSealed && asString(asMap(asMap(data["execution"])["stop_reason"])["value"]) == "plan_finished", "execution_incomplete"},
		})
	}
	return raw, checkCS([]csCheck{{exitCode == 3 && okS && status == "partial" && okC && comp == "incomplete", "partial_response_mismatch"}})
}

func validateCSPlanCore(plan map[string]any) error {
	if err := checkSchemaV3(plan, "plan"); err != nil {
		return err
	}
	exp := asMap(plan["experiment"])
	workloads, trials := asMapSlice(asMap(exp)["workloads"]), asMapSlice(plan["trials"])
	if rawSV, ok := exp["schema_version"]; ok {
		if sv, isInt := strictInt(rawSV); !isInt || sv != SchemaVersion {
			return &ContractError{Field: "plan.experiment.schema_version", Reason: "must equal the fixed contract value"}
		}
	}
	if !IsHex(plan["plan_sha256"], 64) || exp == nil || !isCSID(exp["experiment_id"]) ||
		!validDefVersions(exp["definition_versions"]) || len(workloads) == 0 || !isCSID(workloads[0]["workload_id"]) || len(trials) == 0 {
		return &ContractError{Field: "plan", Reason: "invalid plan contract"}
	}
	if slices.ContainsFunc(trials, func(t map[string]any) bool {
		ord := stringSlice(t["case_order"])
		return !isCSID(t["trial_id"]) || !IsNonNegInt(t["repeat_index"]) || len(ord) == 0 ||
			slices.ContainsFunc(ord, func(cid string) bool { return !csIdentifierRe.MatchString(cid) })
	}) {
		return &ContractError{Field: "plan.trials", Reason: "invalid trial entry"}
	}
	return nil
}

func validateCSRunCore(run map[string]any) error {
	if err := checkSchemaV3(run, "run"); err != nil {
		return err
	}
	origin, kind := asString(run["origin"]), asString(run["kind"])
	if !isCSID(run["run_id"]) || !isCSID(run["trial_id"]) || !isCSID(run["experiment_id"]) ||
		!IsHex(run["plan_sha256"], 64) || !validDefVersions(run["definition_versions"]) ||
		(origin != "measured" && origin != "migrated") || (kind != "run" && kind != "check") {
		return &ContractError{Field: "run", Reason: "invalid run identity"}
	}
	if rawRel, ok := run["relation"]; ok {
		rel, isStr := rawRel.(string)
		parent, resumed := run["parent_run_id"], stringSlice(run["resumed_case_ids"])
		if !isStr || !csRunRelations[rel] || (rel != "initial") != (parent != nil) || parent == run["run_id"] ||
			(len(resumed) > 0) != (rel == "resume") || hasDupStrings(resumed) {
			return &ContractError{Field: "run", Reason: "invalid run lineage"}
		}
	}
	return nil
}

func isCSID(v any) bool { s, ok := v.(string); return ok && csIdentifierRe.MatchString(s) }

func validDefVersions(v any) bool {
	m := asMap(v)
	return len(m) == 3 && !slices.ContainsFunc([]string{"measurement", "scoring", "comparison"}, func(k string) bool {
		s, ok := m[k].(string)
		return !ok || s == ""
	})
}

func isStrictStringList(v any) bool {
	switch s := v.(type) {
	case []string:
		return s != nil
	case []any:
		return s != nil && !slices.ContainsFunc(s, func(x any) bool { _, ok := x.(string); return !ok })
	default:
		return false
	}
}
