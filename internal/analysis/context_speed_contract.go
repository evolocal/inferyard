package analysis

import (
	"bytes"
	"math"
	"slices"
	"strings"
	"sync"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/contracts/timing"
)

const (
	ContextSpeedProfile           = "context-speed.v1"
	ContextSpeedResultKind        = "context_speed_result.v1"
	ContextSpeedBundleID          = "zh-context-speed"
	ContextSpeedBundleVersion     = "2026.10.1"
	ContextSpeedFixedOutputTokens = 256
	ContextSpeedSampleCount       = 5
)

var (
	ContextSpeedCases = map[int]string{65536: "context-speed-64k", 131072: "context-speed-128k", 262144: "context-speed-256k"}
	csSchemaOnce      sync.Once
	csSchema          *jsonschema.Schema
	csSchemaErr       error
	csInputCols       = []string{"context", "prompt_length"}
	csMetricCols      = []string{"time", "prefill", "decode"}
	csAllCols         = []string{"context", "prompt_length", "time", "prefill", "decode"}
)

type csCheck struct {
	ok     bool
	reason string
}

func csErr(reason string) error             { return &ContractError{Field: "context_speed_result", Reason: reason} }
func colVal(m map[string]any, k string) any { return asMap(m[k])["value"] }
func isStrictInt(v any, nullable bool) bool {
	_, ok := strictInt(v)
	return (nullable && v == nil) || ok
}

func checkCS(checks []csCheck) error {
	for _, c := range checks {
		if !c.ok {
			return csErr(c.reason)
		}
	}
	return nil
}

func checkSchemaV3(doc map[string]any, kind string) error {
	if sv, ok := strictInt(asMap(doc)["schema_version"]); doc == nil || !ok || sv != SchemaVersion {
		return &ContractError{Field: kind + ".schema_version", Reason: "unsupported schema version; explicit migration required"}
	}
	return nil
}

// ContextSpeedSampleReasons returns deterministic protocol defects for one sample.
func ContextSpeedSampleReasons(sample map[string]any, selectedContext int) []string {
	run, proof, cols := asMap(sample["run"]), asMap(sample["proof"]), asMap(sample["columns"])
	actual, hasActual := strictInt(colVal(cols, "prompt_length"))
	ctxVal, hasCtx := strictInt(colVal(cols, "context"))
	reasons := []string{}
	add := func(bad bool, r string) {
		if bad {
			reasons = append(reasons, r)
		}
	}
	add(asString(sample["execution_state"]) != "completed", "request_not_completed")
	add(run == nil || asString(run["integrity"]) != "sealed", "sealed_run_required")
	add(sample["request_id"] == nil, "request_missing")
	add(!isTruthy(proof["identity"]), "identity_evidence_missing")
	add(proof["token_budget"] == nil, "token_budget_evidence_missing")
	add(proof["request"] == nil, "request_evidence_missing")
	add(!isTruthy(proof["fixed_output"]), "fixed_output_evidence_missing")
	add(!hasCtx || ctxVal != int64(selectedContext), "context_unverified")
	add(!hasActual, "actual_input_unknown")
	add(hasActual && actual > int64(selectedContext)-ContextSpeedFixedOutputTokens, "context_budget_exceeded")
	if ft := asMap(proof["final_timing"]); ft == nil {
		reasons = append(reasons, "final_timing_missing")
	} else {
		rec := asMap(ft["record"])
		pN, okP := strictInt(rec["prompt_n"])
		cN, okC := strictInt(rec["cache_n"])
		dN, okD := strictInt(rec["predicted_n"])
		add(!asBool(rec["final"]) || asBool(rec["speculative"]) || isTruthy(rec["missing_reason"]), "final_timing_unqualified")
		add(!okC || cN != 0, "cold_cache_unproven")
		add(!hasActual || !okP || !okC || pN > math.MaxInt64-cN || pN+cN != actual, "input_token_mismatch")
		add(!okD || dN != ContextSpeedFixedOutputTokens, "fixed_output_not_reached")
	}
	add(slices.ContainsFunc(csMetricCols, func(k string) bool { return colVal(cols, k) == nil }), "metric_missing")
	return reasons
}

// ContextSpeedAggregateReasons computes summary eligibility defects across samples.
func ContextSpeedAggregateReasons(samples []map[string]any) []string {
	reasons := []string{}
	if slices.ContainsFunc(samples, func(s map[string]any) bool { return !asBool(asMap(s["measurement"])["valid"]) }) {
		reasons = append(reasons, "five_valid_samples_required")
	}
	if slices.ContainsFunc(samples, func(s map[string]any) bool { return asMap(s["measurement"])["cohort_sha256"] == nil }) {
		reasons = append(reasons, "cohort_unknown")
	} else if len(samples) == 0 || slices.ContainsFunc(samples[1:], func(s map[string]any) bool {
		return !deepEqualJSON(asMap(s["measurement"])["cohort_sha256"], asMap(samples[0]["measurement"])["cohort_sha256"])
	}) {
		reasons = append(reasons, "cohort_mismatch")
	}
	for _, k := range csInputCols {
		if len(samples) == 0 || slices.ContainsFunc(samples, func(s map[string]any) bool {
			v := colVal(asMap(s["columns"]), k)
			return v == nil || !deepEqualJSON(v, colVal(asMap(samples[0]["columns"]), k))
		}) {
			reasons = append(reasons, "aggregate_"+k+"_mismatch")
		}
	}
	return reasons
}

// ValidateContextSpeedResult validates schema and semantic invariants of context_speed_result.v1.
func ValidateContextSpeedResult(doc map[string]any) error {
	_, err := validateContextSpeedResultBytes(doc)
	return err
}

func validateContextSpeedResultBytes(doc map[string]any) ([]byte, error) {
	if err := checkSchemaV3(doc, "context_speed_result"); err != nil {
		return nil, err
	}
	csSchemaOnce.Do(func() { csSchema, csSchemaErr = schemas.Compile("context_speed_result") })
	if csSchemaErr != nil {
		return nil, csSchemaErr
	}
	raw, err := canonicaljson.Marshal(doc, canonicaljson.Options{})
	if err != nil {
		return nil, csErr("invalid type or non-finite number")
	}
	parsed, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, csErr("invalid JSON")
	}
	if err := csSchema.Validate(parsed); err != nil {
		return nil, csErr("schema validation failed: " + err.Error())
	}
	if err := validateContextSpeedSemantics(doc); err != nil {
		return nil, err
	}
	return raw, nil
}

func validateContextSpeedSemantics(doc map[string]any) error {
	if asString(doc["read_state"]) == "error" {
		return nil
	}
	for _, ref := range collectCSRefs(doc) {
		if !isContainedRelativePath(asString(ref["path"])) {
			return csErr("evidence_path_invalid")
		}
		if m := asMap(ref["member"]); asString(m["kind"]) == "observation" && !isStrictInt(m["seq"], false) {
			return csErr("invalid type or non-finite number")
		}
	}
	selectedCtx, okCtx := strictInt(asMap(doc["metadata"])["selected_context_tokens"])
	if !okCtx {
		return csErr("invalid type or non-finite number")
	}
	execMap := asMap(doc["execution"])
	stop := asMap(execMap["stop_reason"])
	if err := validateCSValue(stop); err != nil {
		return err
	}
	samples := asMapSlice(doc["samples"])
	trialIDs := make([]string, len(samples))
	var reqIDs, runIDs, runPaths []string
	counts, allNilRun, validCount := map[string]int{}, true, 0
	for i, s := range samples {
		if rep, ok := strictInt(s["repeat_index"]); !ok || int(rep) != i {
			return csErr("repeat_order_mismatch")
		}
		trialIDs[i] = asString(s["trial_id"])
		if s["request_id"] != nil {
			reqIDs = append(reqIDs, asString(s["request_id"]))
		}
		if r := asMap(s["run"]); r != nil {
			allNilRun = false
			runIDs, runPaths = append(runIDs, asString(r["run_id"])), append(runPaths, asString(r["path"]))
		}
		counts[asString(s["execution_state"])]++
		if asBool(asMap(s["measurement"])["valid"]) {
			validCount++
		}
	}
	if err := checkCS([]csCheck{
		{!hasDupStrings(trialIDs), "duplicate_trial_id"},
		{!hasDupStrings(reqIDs), "duplicate_request_id"},
		{!hasDupStrings(runIDs), "duplicate_run_run_id"},
		{!hasDupStrings(runPaths), "duplicate_run_path"},
	}); err != nil {
		return err
	}
	for _, s := range samples {
		if err := validateCSSample(s, int(selectedCtx)); err != nil {
			return err
		}
	}
	execCounts, meas := asMap(execMap["counts"]), asMap(doc["measurement"])
	vc, okVC := strictInt(meas["valid_count"])
	reasons, declared := ContextSpeedAggregateReasons(samples), stringSlice(meas["reasons"])
	complete := len(declared) == 0
	countsOK := isStrictInt(execCounts["planned"], false) && !slices.ContainsFunc(ExecutionStates, func(k string) bool {
		n, ok := strictInt(execCounts[k])
		return !ok || int(n) != counts[k]
	})
	if err := checkCS([]csCheck{
		{countsOK, "execution_count_mismatch"},
		{!allNilRun || (stop["value"] == nil && asString(stop["missing_reason"]) == "unknown"), "zero_run_stop_unknown"},
		{okVC && int(vc) == validCount, "valid_count_mismatch"},
		{!hasDupStrings(declared), "duplicate_measurement_reason"},
		{!slices.ContainsFunc(reasons, func(r string) bool { return !slices.Contains(declared, r) }), "aggregate_defect_unreported"},
		{(asString(meas["status"]) == "complete") == complete, "measurement_status_mismatch"},
		{(doc["summary"] != nil) == complete, "summary_eligibility_mismatch"},
	}); err != nil || !complete {
		return err
	}
	summary := asMap(doc["summary"])
	if !slices.Equal(stringSlice(summary["trial_ids"]), trialIDs) {
		return csErr("summary_trials_mismatch")
	}
	sumCols := asMap(summary["columns"])
	for _, k := range csInputCols {
		col := asMap(sumCols[k])
		if err := validateCSValue(col); err != nil {
			return err
		}
		if !isStrictInt(col["value"], true) || !deepEqualJSON(col["value"], colVal(asMap(samples[0]["columns"]), k)) {
			return csErr("summary_input_mismatch")
		}
	}
	for _, k := range csMetricCols {
		vals := make([]any, len(samples))
		for i, s := range samples {
			vals[i] = colVal(asMap(s["columns"]), k)
		}
		if !deepEqualJSON(sumCols[k], map[string]any{"median": pythonMedian(vals), "min": extremumScalar(vals, false), "max": extremumScalar(vals, true)}) {
			return csErr("summary_statistics_mismatch")
		}
	}
	return nil
}

func validateCSSample(sample map[string]any, context int) error {
	if err := validateCSValue(asMap(sample["stop_reason"])); err != nil {
		return err
	}
	cols := asMap(sample["columns"])
	for _, k := range csAllCols {
		col := asMap(cols[k])
		if err := validateCSValue(col); err != nil {
			return err
		}
		if slices.Contains(csInputCols, k) && !isStrictInt(col["value"], true) {
			return csErr("invalid type or non-finite number")
		}
	}
	if asString(sample["case_id"]) != ContextSpeedCases[context] {
		return csErr("case_context_mismatch")
	}
	run, proof, req := asMap(sample["run"]), asMap(sample["proof"]), sample["request_id"]
	if run == nil {
		if err := checkCS([]csCheck{
			{asString(sample["execution_state"]) == "not_executed" && req == nil, "run_missing_for_execution"},
			{len(collectCSRefs(proof)) == 0, "proof_without_run"},
			{asMap(sample["measurement"])["cohort_sha256"] == nil, "cohort_without_run"},
			{!slices.ContainsFunc(csAllCols, func(k string) bool { return colVal(cols, k) != nil }), "observations_without_run"},
		}); err != nil {
			return err
		}
	} else {
		runPath := asString(run["path"])
		if err := checkCS([]csCheck{
			{isContainedRelativePath(runPath), "run_path_invalid"},
			{asString(run["integrity"]) != "sealed" || run["manifest_sha256"] != nil, "manifest_integrity_mismatch"},
		}); err != nil {
			return err
		}
		for _, r := range append(append([]map[string]any{asMap(run["inputs"])}, collectCSRefs(proof)...), collectCSRefs(cols)...) {
			if !strings.HasPrefix(asString(r["path"]), runPath+"/") {
				return csErr("run_reference_mismatch")
			}
			if m := asMap(r["member"]); asString(m["kind"]) == "request" && (req == nil || m["request_id"] != req) {
				return csErr("request_reference_mismatch")
			}
		}
		if pr := asMap(proof["request"]); pr != nil {
			if m := asMap(pr["member"]); asString(m["kind"]) != "request" || req == nil || m["request_id"] != req {
				return csErr("request_reference_mismatch")
			}
		}
	}
	if err := validateCSSampleTiming(sample, cols, asMap(proof["final_timing"])); err != nil {
		return err
	}
	defects, validity := ContextSpeedSampleReasons(sample, context), asMap(sample["measurement"])
	declared, valid := stringSlice(validity["reasons"]), asBool(validity["valid"])
	return checkCS([]csCheck{
		{!hasDupStrings(declared), "duplicate_measurement_reason"},
		{valid == (len(declared) == 0), "sample_validity_mismatch"},
		{!slices.ContainsFunc(defects, func(r string) bool { return !slices.Contains(declared, r) }), "sample_defect_unreported"},
		{!valid || len(defects) == 0, "invalid_measurement_claim"},
	})
}

func validateCSSampleTiming(sample, cols, ft map[string]any) error {
	if ft == nil {
		return checkCS([]csCheck{{!slices.ContainsFunc(csMetricCols, func(k string) bool { return colVal(cols, k) != nil }), "timing_evidence_missing"}})
	}
	if !isStrictInt(ft["event_seq"], false) {
		return csErr("invalid type or non-finite number")
	}
	rec := asMap(ft["record"])
	norm := timing.CaptureTimings(rec, asBool(rec["final"]))
	norm["speculative"] = asBool(rec["speculative"])
	if !deepEqualJSON(rec, norm) {
		return csErr("timing_record_inconsistent")
	}
	rates := timing.EngineRates(map[string]any{"engine_timings": []map[string]any{rec}, "engine_build_verified": true, "execution_state": sample["execution_state"]})
	pms, okP := strictFiniteFloat(rec["prompt_ms"])
	tVal, pVal, dVal := colVal(cols, "time"), colVal(cols, "prefill"), colVal(cols, "decode")
	return checkCS([]csCheck{
		{pVal == nil || rateClose(pVal, asMap(rates["L06"])["value"]), "timing_value_mismatch"},
		{dVal == nil || rateClose(dVal, asMap(rates["L07"])["value"]), "timing_value_mismatch"},
		{tVal == nil || (asBool(rec["final"]) && !asBool(rec["speculative"]) && rec["prompt_ms"] != nil && okP && pms > 0 && rateClose(tVal, pms/1000.0)), "timing_value_mismatch"},
	})
}

func validateCSValue(v map[string]any) error {
	return checkCS([]csCheck{
		{(v["value"] == nil) == (v["missing_reason"] != nil), "value_missing_reason_mismatch"},
		{v["value"] == nil || isTruthy(v["evidence_refs"]), "value_evidence_missing"},
	})
}

func collectCSRefs(node any) (out []map[string]any) {
	if m, ok := node.(map[string]any); ok {
		if _, p := m["path"]; p {
			if _, s := m["sha256"]; s {
				return []map[string]any{m}
			}
		}
		for _, child := range m {
			out = append(out, collectCSRefs(child)...)
		}
	} else if items, ok := toAnySlice(node); ok {
		for _, child := range items {
			out = append(out, collectCSRefs(child)...)
		}
	}
	return out
}

func isContainedRelativePath(p string) bool {
	return p != "" && !strings.HasPrefix(p, "/") && !strings.ContainsAny(p, `\:`) &&
		!slices.ContainsFunc(strings.Split(p, "/"), func(s string) bool { return s == "" || strings.HasPrefix(s, ".") })
}

func rateClose(got, want any) bool {
	if want == nil {
		return false
	}
	a, okA := strictFiniteFloat(got)
	b, okB := strictFiniteFloat(want)
	return okA && okB && (a == b || math.Abs(a-b) <= 1e-12*math.Max(math.Abs(a), math.Abs(b)))
}
