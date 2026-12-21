package config

import (
	"fmt"
	"math"
	"path"
	"slices"
	"strings"

	"inferyard/internal/evidence"
)

type fieldRule struct {
	req, nullable bool
	check         func(any) bool
}
type fMap = map[string]fieldRule

func reqF(c func(any) bool) fieldRule { return fieldRule{req: true, check: c} }
func reqN(c func(any) bool) fieldRule { return fieldRule{req: true, nullable: true, check: c} }
func optF(c func(any) bool) fieldRule { return fieldRule{nullable: true, check: c} }
func objOf(rules fMap) func(any) bool { return func(v any) bool { return checkObj(v, rules) } }
func strIn(vals ...string) func(any) bool {
	return func(v any) bool { s, ok := v.(string); return ok && slices.Contains(vals, s) }
}
func intMin(lo int64) func(any) bool {
	return func(v any) bool { n, ok := asInt64(v); return ok && n >= lo }
}
func intIn(vals ...int64) func(any) bool {
	return func(v any) bool { n, ok := asInt64(v); return ok && slices.Contains(vals, n) }
}
func isAnyMap(v any) bool { _, ok := asMap(v); return ok }
func numRange(lo, hi float64, ex bool) func(any) bool {
	return func(v any) bool { f, ok := asFloat64(v); return ok && (f > lo || (!ex && f == lo)) && f <= hi }
}
func sliceOf(elem func(any) bool, nonEmpty bool) func(any) bool {
	return func(v any) bool {
		sl, ok := asSlice(v)
		return ok && (!nonEmpty || len(sl) > 0) && !slices.ContainsFunc(sl, func(x any) bool { return !elem(x) })
	}
}

func checkObj(v any, rules fMap) bool {
	m, ok := asMap(v)
	if !ok {
		return false
	}
	for k := range m {
		if _, allowed := rules[k]; !allowed {
			return false
		}
	}
	for k, r := range rules {
		if val, exists := m[k]; !exists {
			if r.req {
				return false
			}
		} else if (val == nil && !r.nullable) || (val != nil && r.check != nil && !r.check(val)) {
			return false
		}
	}
	return true
}

var (
	reqStr, reqID, reqHex   = reqF(isNonEmpty), reqF(isIdent), reqF(isHex64)
	reqPosInt, reqNonNegInt = reqF(intMin(1)), reqF(intMin(0))
	numPos                  = numRange(0, math.MaxFloat64, true)
	reqPosNum, reqBool      = reqF(numPos), reqF(isBoolVal)
	isRefObj                = objOf(fMap{"path": reqStr, "sha256": reqHex})
	namedArtListRule        = reqF(sliceOf(objOf(fMap{"name": reqStr, "sha256": reqHex}), true))
	rawRecRule              = objOf(fMap{"sha256": reqHex, "text": reqF(func(v any) bool { s, ok := v.(string); return ok && len(s) > 0 && len(s) <= 1_000_000 })})
	durProtoKeys            = []string{"duration_seconds", "max_requests", "window_seconds", "min_completed_per_case_per_window", "drain_timeout_seconds"}
	experimentRules         = fMap{
		"schema_version": reqF(intIn(SchemaVersion)), "experiment_id": reqID, "name": reqStr,
		"definition_versions": reqF(objOf(fMap{"measurement": reqStr, "scoring": reqStr, "comparison": reqStr})),
		"execution":           reqF(objOf(fMap{"concurrency": reqF(intIn(1)), "automatic_retries": reqF(intIn(0)), "order": reqF(strIn("fixed", "seeded")), "seed": reqN(intMin(0)), "service_transition": reqF(strIn("operator_verified"))})),
		"comparison":          reqF(objOf(fMap{"mode": reqF(strIn("model", "config", "side-by-side", "engine")), "factor": reqN(isNonEmpty)})),
		"budget":              reqF(objOf(fMap{"max_requests": reqPosInt, "max_wall_seconds": reqPosNum, "min_disk_bytes": reqPosInt, "min_available_memory_bytes": reqPosInt})),
		"workloads":           reqF(sliceOf(isAnyMap, true)),
		"profile":             optF(strIn(ContextSpeedProfile)), "capacity_stop": optF(strIn("first_failed_request")),
		"environment_admission":   optF(objOf(fMap{"definition": reqF(strIn("environment-admission.v2")), "required_fields": reqF(sliceOf(strIn("ac_online", "profile", "governor", "epp", "macos_power_policy"), false))})),
		"performance_environment": optF(objOf(fMap{"max_external_cpu_percent": reqF(numRange(0, 100, false)), "max_external_interval_seconds": reqF(numRange(0.1, 60, false))})),
		"goodput_thresholds":      optF(objOf(fMap{"quality_state": reqF(strIn("pass")), "e2e_latency_ms_max": reqPosNum})),
		"resource_comparison":     optF(objOf(fMap{"min_coverage_ratio": reqF(numRange(0, 1, true)), "max_window_offset_difference": reqF(numRange(0, 1, false)), "max_sample_gap_intervals": reqF(numRange(1, 10, false)), "min_baseline_samples": reqF(intMin(2))})),
		"safety":                  optF(objOf(fMap{"interval_seconds": reqF(numRange(0.1, 60, false)), "max_external_cpu_percent": reqN(numRange(0, 100, false)), "check_environment": reqBool, "intel_pstate_no_turbo": optF(intIn(0, 1))})),
	}
	workloadRules = fMap{
		"workload_id": reqID, "purpose": reqF(strIn("quality", "performance", "position", "stability")), "config": reqF(isRefObj), "bundle": reqF(isRefObj),
		"protocol": reqF(objOf(fMap{
			"kind": reqF(strIn("fixed", "duration")), "case_ids": reqF(sliceOf(isIdent, true)),
			"duration_seconds": optF(numPos), "max_requests": optF(intMin(1)), "window_seconds": optF(numPos),
			"min_completed_per_case_per_window": optF(intMin(1)), "drain_timeout_seconds": optF(numPos),
		})),
		"repeats": reqPosInt, "timeout_seconds": reqPosNum, "overhead_budget_seconds": reqF(numRange(0, math.MaxFloat64, false)),
		"input_target_tokens": reqN(intMin(1)), "output_budget_tokens": reqPosInt, "input_tolerance_tokens": optF(intMin(0)),
		"output_mode": optF(strIn(FixedOutputMode)), "cache_protocol": optF(strIn("prism_prefix_reuse.v1")),
		"model_lineage": optF(objOf(fMap{
			"definition": reqF(strIn("declared_quantization_lineage.v1")), "base_repo": reqStr, "base_revision": reqF(isRevision),
			"base_artifacts": namedArtListRule, "tokenizer_sha256": reqHex, "conversion_tool_sha256": reqHex, "conversion_recipe_sha256": reqHex,
			"quantization_tool_sha256": reqHex, "quantization_recipe_sha256": reqHex, "output_sha256": reqHex, "packing": reqStr,
		})),
		"model_lineage_records": optF(objOf(fMap{"conversion": reqF(rawRecRule), "quantization": reqF(rawRecRule)})),
		"repeat_case_orders":    optF(sliceOf(sliceOf(isIdent, true), true)),
		"position_cases": optF(sliceOf(objOf(fMap{
			"case_id": reqID, "family_id": reqID, "task_kind": reqF(strIn("retrieval", "dual_evidence")),
			"prompt_sha256": reqHex, "body_start": reqNonNegInt, "body_end": reqPosInt,
			"evidence_spans": reqF(sliceOf(objOf(fMap{"start": reqNonNegInt, "end": reqPosInt, "sha256": reqHex}), true)),
		}), true)),
	}
	planRules = fMap{
		"schema_version": reqF(intIn(SchemaVersion)), "plan_sha256": reqHex, "experiment": reqF(isAnyMap),
		"runtime_bindings": reqF(sliceOf(objOf(fMap{"workload_id": reqID, "source_directory": reqStr, "config": reqF(isRefObj)}), false)),
		"trials": reqF(sliceOf(objOf(fMap{
			"trial_id": reqID, "workload_id": reqID, "repeat_index": reqNonNegInt, "case_order": reqF(sliceOf(isIdent, true)),
			"request_limit": reqPosInt, "request_budget_seconds": reqPosNum, "total_budget_seconds": reqPosNum, "requires_service_handoff": reqBool,
		}), true)),
		"request_limit": reqPosInt, "request_budget_seconds": reqPosNum, "total_budget_seconds": reqPosNum, "limitations": reqF(sliceOf(isNonEmpty, false)),
	}
)

func checkSchemaVer(data map[string]any, root string) error {
	if sv, ok := asInt64(data["schema_version"]); !ok || sv != SchemaVersion {
		return planContractErr(root+".schema_version", "unsupported schema version; explicit migration required")
	}
	return nil
}

func validateExperimentDocument(data map[string]any) error {
	return firstErr(checkSchemaVer(data, "experiment"), rejectNonJSONValue(data, "experiment"), checkExperiment(data))
}

func validatePlanDocument(data map[string]any) error {
	if err := firstErr(checkSchemaVer(data, "plan"), rejectNonJSONValue(data, "plan")); err != nil {
		return err
	}
	if !checkObj(data, planRules) {
		return planContractErr("plan", "missing or invalid plan field")
	}
	exp := mapAt(data, "experiment")
	if err := checkExperiment(exp); err != nil {
		return err
	}
	trials, _ := asSlice(data["trials"])
	if exp["profile"] == ContextSpeedProfile {
		for i, rt := range trials {
			if len(trials) != 5 || intAt(asMapOrEmpty(rt), "repeat_index") != int64(i) {
				return planContractErr("plan.trials", "context speed requires frozen repeat order")
			}
		}
	}
	rawWLs, _ := asSlice(exp["workloads"])
	workloads, repeats := make(map[string]map[string]any, len(rawWLs)), make(map[string][]int64, len(rawWLs))
	for _, rw := range rawWLs {
		w := asMapOrEmpty(rw)
		wid := strAt(w, "workload_id")
		workloads[wid], repeats[wid] = w, nil
	}
	bindings, _ := asSlice(data["runtime_bindings"])
	bIDs := make([]string, len(bindings))
	for i, rb := range bindings {
		b := asMapOrEmpty(rb)
		bIDs[i] = strAt(b, "workload_id")
		orig := strAt(b, "source_directory")
		if err := evidence.ValidateArtifactReference(mapAt(b, "config"), "plan.runtime_bindings.config"); err != nil {
			return err
		}
		if !strings.HasPrefix(orig, "/") && !isWindowsAbsPath(orig) && !path.IsAbs(orig) {
			return planContractErr("plan.runtime_bindings.source_directory", "requires absolute origin")
		}
	}
	if err := checkUniqueStrings(bIDs, "plan.runtime_bindings"); err != nil {
		return err
	}
	if len(bindings) > 0 && (len(bIDs) != len(workloads) || slices.ContainsFunc(bIDs, func(w string) bool { _, ok := workloads[w]; return !ok })) {
		return planContractErr("plan.runtime_bindings", "bindings must cover every workload")
	}
	orderMode, trialIDs := strAt(mapAt(exp, "execution"), "order"), make([]string, len(trials))
	var totalLimit int64
	var totalReqSec, totalAllSec float64
	for i, rt := range trials {
		tr, tPath := asMapOrEmpty(rt), fmt.Sprintf("plan.trials[%d]", i)
		wid := strAt(tr, "workload_id")
		trialIDs[i] = strAt(tr, "trial_id")
		w, exists := workloads[wid]
		if !exists {
			return planContractErr(tPath+".workload_id", "unknown workload")
		}
		repeats[wid] = append(repeats[wid], intAt(tr, "repeat_index"))
		trCases, _ := stringSlice(tr["case_order"])
		wlCases, _ := stringSlice(mapAt(w, "protocol")["case_ids"])
		if err := checkUniqueStrings(trCases, tPath+".case_order"); err != nil {
			return err
		}
		limit, reqNum, totNum, err := workloadBudgetNums(w)
		if err != nil {
			return err
		}
		trLim, trReq, trTot := intAt(tr, "request_limit"), floatAt(tr, "request_budget_seconds"), floatAt(tr, "total_budget_seconds")
		if err := runChecks([]contractCheck{
			{sameStringSet(trCases, wlCases), tPath + ".case_order", "does not match frozen case set"},
			{orderMode != "fixed" || slices.Equal(trCases, wlCases), tPath + ".case_order", "fixed order changed"},
			{trLim == limit, tPath + ".request_limit", "inconsistent request limit"},
			{mathIsClose(trReq, reqNum.f), tPath + ".request_budget_seconds", "inconsistent budget"},
			{mathIsClose(trTot, totNum.f), tPath + ".total_budget_seconds", "inconsistent total budget"},
		}); err != nil {
			return err
		}
		totalLimit, totalReqSec, totalAllSec = totalLimit+trLim, totalReqSec+trReq, totalAllSec+trTot
	}
	if err := checkUniqueStrings(trialIDs, "plan.trials"); err != nil {
		return err
	}
	for wid, indices := range repeats {
		slices.Sort(indices)
		if int64(len(indices)) != intAt(workloads[wid], "repeats") {
			return planContractErr("plan.trials", "missing or duplicate repetition")
		}
		for idx, val := range indices {
			if val != int64(idx) {
				return planContractErr("plan.trials", "missing or duplicate repetition")
			}
		}
	}
	docTot, bud := floatAt(data, "total_budget_seconds"), mapAt(exp, "budget")
	wantHash, hErr := PlanHash(data)
	return runChecks([]contractCheck{
		{intAt(data, "request_limit") == totalLimit && mathIsClose(floatAt(data, "request_budget_seconds"), totalReqSec), "plan", "totals do not match trials"},
		{mathIsClose(docTot, totalAllSec), "plan.total_budget_seconds", "totals do not match trials"},
		{totalLimit <= intAt(bud, "max_requests") && docTot <= floatAt(bud, "max_wall_seconds"), "plan", "exceeds frozen budget"},
		{hErr == nil && data["plan_sha256"] == wantHash, "plan.plan_sha256", "content hash mismatch"},
	})
}

func checkExperiment(raw map[string]any) error {
	if !checkObj(raw, experimentRules) {
		return planContractErr("experiment", "missing or invalid experiment field")
	}
	rawWLs, _ := asSlice(raw["workloads"])
	wids := make([]string, len(rawWLs))
	for i, rw := range rawWLs {
		w := asMapOrEmpty(rw)
		if err := checkWorkload(w, fmt.Sprintf("experiment.workloads[%d]", i)); err != nil {
			return err
		}
		wids[i] = strAt(w, "workload_id")
	}
	ex, comp := mapAt(raw, "execution"), mapAt(raw, "comparison")
	return firstErr(
		ValidateExperimentProfile(raw),
		validateEnvironmentAdmission(raw, "experiment.environment_admission"),
		runChecks([]contractCheck{
			{(ex["order"] == "seeded") == (ex["seed"] != nil), "experiment.execution.seed", "required exactly for seeded order"},
			{(comp["mode"] == "config") == (comp["factor"] != nil), "experiment.comparison.factor", "required exactly for config mode"},
		}),
		checkUniqueStrings(wids, "experiment.workloads"),
	)
}

func checkWorkload(raw map[string]any, f string) error {
	if !checkObj(raw, workloadRules) {
		return planContractErr(f, "invalid workload field")
	}
	proto := mapAt(raw, "protocol")
	cases, _ := stringSlice(proto["case_ids"])
	tol, purpose, kind := intAt(raw, "input_tolerance_tokens"), strAt(raw, "purpose"), strAt(proto, "kind")
	target, hasTarget := asInt64(raw["input_target_tokens"])
	if err := firstErr(
		checkUniqueStrings(cases, f+".protocol.case_ids"),
		evidence.ValidateArtifactReference(mapAt(raw, "config"), f+".config.path"),
		evidence.ValidateArtifactReference(mapAt(raw, "bundle"), f+".bundle.path"),
		runChecks([]contractCheck{
			{!((raw["input_target_tokens"] == nil && tol != 0) || (hasTarget && tol >= target)), f + ".input_tolerance_tokens", "requires target and a positive lower bound"},
			{raw["output_mode"] == nil || (purpose == "performance" && kind == "fixed"), f + ".output_mode", "requires fixed performance workload"},
		}),
	); err != nil {
		return err
	}
	if kind == "fixed" {
		return runChecks([]contractCheck{
			{!slices.ContainsFunc(durProtoKeys, func(k string) bool { return proto[k] != nil }), f + ".protocol", "unexpected duration field in fixed protocol"},
			{purpose != "stability", f + ".protocol.kind", "stability requires duration protocol"},
		})
	}
	if slices.ContainsFunc(durProtoKeys, func(k string) bool { return proto[k] == nil }) {
		return planContractErr(f+".protocol", "invalid duration protocol")
	}
	dur, win, drain := floatAt(proto, "duration_seconds"), floatAt(proto, "window_seconds"), floatAt(proto, "drain_timeout_seconds")
	return runChecks([]contractCheck{
		{dur >= 1e-9 && win >= 1e-9 && drain >= 1e-9, f + ".protocol", "duration below clock resolution"},
		{dur/win <= 100_000, f + ".protocol", "window expansion limit exceeded"},
		{purpose == "stability", f + ".purpose", "duration requires stability purpose"},
		{win <= dur, f + ".protocol.window_seconds", "exceeds duration"},
		{drain >= floatAt(raw, "timeout_seconds"), f + ".protocol.drain_timeout_seconds", "below deadline"},
	})
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, s := range a {
		set[s] = true
	}
	return !slices.ContainsFunc(b, func(s string) bool { return !set[s] })
}
