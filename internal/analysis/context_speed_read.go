package analysis

import (
	"context"
	"errors"
	"sort"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

var csHWKeys = []string{"platform", "architecture", "kernel", "cpu_model", "logical_cpus", "memory_total_bytes"}

// NotSpeedError signals that a verified batch is not a context-speed.v1 batch,
// matching cli/src/inferyard/application/context_speed.py:NotSpeed.
type NotSpeedError struct {
	Reason string
}

func (e *NotSpeedError) Error() string {
	if e == nil || e.Reason == "" {
		return "context_speed_batch_required"
	}
	return e.Reason
}

// ContextSpeedInputs holds verified frozen plan, workload configs, and runs for a context-speed batch.
type ContextSpeedInputs struct {
	Root      string
	Plan      map[string]any
	Frozen    *config.FrozenPlan
	Workloads map[string]*config.LoadedConfig
	Runs      []*BatchRun
	Trials    []*TrialData
}

// ContextSpeedExecution captures the exit code, envelope metadata, and projected result document
// of `inferyard speed-results --batch <batch>`.
type ContextSpeedExecution struct {
	ExitCode     int
	Status       string
	Completeness string
	EvidenceDir  string
	Details      map[string]any
	Result       *ContextSpeedResult
}

// CommandPayload returns the exact JSON command envelope matching Python CommandResult for speed-results.
func (e ContextSpeedExecution) CommandPayload() map[string]any {
	return map[string]any{
		"command": "speed-results", "status": e.Status, "completeness": e.Completeness,
		"run_id": nil, "evidence_dir": strOrNil(e.EvidenceDir), "limitations": []string{}, "details": e.Details,
	}
}

// ReadContextSpeedInputs verifies and loads frozen inputs and batch runs for a context-speed batch,
// matching cli/src/inferyard/application/context_speed.py:read_inputs.
func ReadContextSpeedInputs(ctx context.Context, batchRoot string) (*ContextSpeedInputs, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := resolveBatchPath(batchRoot)
	if err != nil {
		return nil, err
	}
	planFile, err := evidence.LocalFile(resolved, "frozen-plan/plan.json")
	if err != nil {
		return nil, err
	}
	frozen, err := config.ReadFrozenPlan(planFile)
	if err != nil {
		return nil, err
	}
	wids := make([]string, 0, len(frozen.Workloads))
	for wid := range frozen.Workloads {
		wids = append(wids, wid)
	}
	sort.Strings(wids)
	anySpeed := false
	for _, wid := range wids {
		item := frozen.Workloads[wid]
		profile, err := config.ClassifyVerifiedInputs(frozen.Plan, item.Config, item.Bundle)
		if err != nil {
			return nil, err
		}
		anySpeed = anySpeed || profile != ""
	}
	if !anySpeed {
		return nil, &NotSpeedError{Reason: "context_speed_batch_required"}
	}
	hist, err := BatchHistory(ctx, resolved, frozen, BatchHistoryOptions{FullVerification: true})
	if err != nil {
		return nil, err
	}
	seenTrials := make(map[string]bool, len(hist.Runs))
	for _, run := range hist.Runs {
		tid := asString(run.Trial.Run["trial_id"])
		if seenTrials[tid] {
			return nil, evidence.NewEvidenceError("context_speed_repeated_trial")
		}
		seenTrials[tid] = true
		if asString(run.Trial.Run["relation"]) == "resume" || len(run.Trial.Requests) != 1 {
			return nil, evidence.NewEvidenceError("context_speed_trial_scope_mismatch")
		}
		if asString(run.Trial.Requests[0]["execution_state"]) == "not_executed" {
			return nil, evidence.NewEvidenceError("context_speed_not_executed_with_run")
		}
	}
	return &ContextSpeedInputs{
		Root: resolved, Plan: frozen.Plan, Frozen: frozen,
		Workloads: frozen.Workloads, Runs: hist.Runs, Trials: hist.Trials,
	}, nil
}

// ReadContextSpeed verifies inputs and projects a context_speed_result.v1 document in one call.
func ReadContextSpeed(ctx context.Context, batchRoot string) (map[string]any, error) {
	inputs, err := ReadContextSpeedInputs(ctx, batchRoot)
	if err != nil {
		return nil, err
	}
	return ProjectContextSpeed(ctx, inputs)
}

// ExecuteContextSpeed runs full offline verification, projection, and response validation for
// `inferyard speed-results --batch <batch>`, matching cli/src/inferyard/application/context_speed.py:execute.
func ExecuteContextSpeed(ctx context.Context, batchRoot string) (ContextSpeedExecution, error) {
	if err := ctx.Err(); err != nil {
		return ContextSpeedExecution{}, err
	}
	resolved, err := resolveBatchPath(batchRoot)
	if err != nil {
		resolved = batchRoot
	}
	exec, runErr := executeContextSpeedInner(ctx, resolved)
	if runErr != nil {
		if ctx.Err() != nil {
			return ContextSpeedExecution{}, ctx.Err()
		}
		if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
			return ContextSpeedExecution{}, runErr
		}
		exec = mapContextSpeedError(runErr)
	}
	raw, err := validateContextSpeedResponseBytes(exec.CommandPayload(), exec.ExitCode)
	if err != nil {
		return ContextSpeedExecution{}, err
	}
	if typed, tErr := decodeContextSpeedExecution(exec, raw); tErr == nil {
		exec.Result = &typed
	}
	return exec, nil
}

func executeContextSpeedInner(ctx context.Context, resolvedBatch string) (ContextSpeedExecution, error) {
	if _, _, err := VerifyBatch(ctx, resolvedBatch); err != nil {
		return ContextSpeedExecution{}, err
	}
	inputs, err := ReadContextSpeedInputs(ctx, resolvedBatch)
	if err != nil {
		return ContextSpeedExecution{}, err
	}
	details, err := ProjectContextSpeed(ctx, inputs)
	if err != nil {
		return ContextSpeedExecution{}, err
	}
	progress, err := PlanProgress(inputs.Plan, inputs.Trials)
	if err != nil {
		return ContextSpeedExecution{}, err
	}
	complete := len(inputs.Runs) > 0
	for _, r := range inputs.Runs {
		complete = complete && r.Trial.ManifestSealed
	}
	for _, t := range progress {
		complete = complete && asString(t["status"]) == "complete"
	}
	if complete {
		return ContextSpeedExecution{ExitCode: 0, Status: "finished", Completeness: "complete", EvidenceDir: resolvedBatch, Details: details}, nil
	}
	return ContextSpeedExecution{ExitCode: 3, Status: "partial", Completeness: "incomplete", EvidenceDir: resolvedBatch, Details: details}, nil
}

func mapContextSpeedError(err error) ContextSpeedExecution {
	var (
		notSpeed *NotSpeedError
		ufe1     *evidence.UnsupportedFormatError
		ufe2     *UnsupportedFormatError
	)
	switch {
	case errors.As(err, &notSpeed):
		return contextSpeedErrorExec(2, "context_speed_batch_required")
	case errors.As(err, &ufe1), errors.As(err, &ufe2):
		return contextSpeedErrorExec(2, "unsupported_format")
	default:
		return contextSpeedErrorExec(4, "context_speed_evidence_invalid")
	}
}

func contextSpeedErrorExec(code int, reason string) ContextSpeedExecution {
	return ContextSpeedExecution{
		ExitCode: code, Status: "error", Completeness: "incomplete",
		Details: ContextSpeedErrorDocument(reason, nil),
	}
}

func emptyContextSpeedSample(trial map[string]any) map[string]any {
	caseOrder := stringSlice(trial["case_order"])
	caseID := ""
	if len(caseOrder) > 0 {
		caseID = caseOrder[0]
	}
	return map[string]any{
		"trial_id": trial["trial_id"], "repeat_index": normalizeScalar(trial["repeat_index"]), "case_id": caseID,
		"run": nil, "request_id": nil, "execution_state": "not_executed", "error_category": nil,
		"stop_reason": csValue(nil, "unknown", nil),
		"columns": map[string]any{
			"context": csValue(nil, "not_executed", nil), "prompt_length": csValue(nil, "not_executed", nil),
			"time": csValue(nil, "not_executed", nil), "prefill": csValue(nil, "not_executed", nil), "decode": csValue(nil, "not_executed", nil),
		},
		"proof": map[string]any{
			"identity": []map[string]any{}, "token_budget": nil, "request": nil, "final_timing": nil, "fixed_output": []map[string]any{},
		},
		"measurement": map[string]any{"valid": false, "reasons": []string{}, "cohort_sha256": nil},
	}
}

func buildContextSpeedSummary(samples []map[string]any) map[string]any {
	trialIDs := make([]string, len(samples))
	for i, s := range samples {
		trialIDs[i] = asString(s["trial_id"])
	}
	cols := map[string]any{}
	for _, k := range csInputCols {
		refs := []map[string]any{}
		for _, s := range samples {
			refs = append(refs, asMapSlice(asMap(asMap(s["columns"])[k])["evidence_refs"])...)
		}
		cols[k] = csValue(colVal(asMap(samples[0]["columns"]), k), "unknown", refs)
	}
	for _, k := range csMetricCols {
		nums := make([]any, len(samples))
		for i, s := range samples {
			nums[i] = colVal(asMap(s["columns"]), k)
		}
		cols[k] = map[string]any{"median": pythonMedian(nums), "min": extremumScalar(nums, false), "max": extremumScalar(nums, true)}
	}
	return map[string]any{"trial_ids": trialIDs, "columns": cols}
}

func buildContextSpeedSource(root string, plan, workload map[string]any) (map[string]any, error) {
	batchRef, err := evidence.FileReference(root, "batch.json")
	if err != nil {
		return nil, err
	}
	planRef, err := evidence.FileReference(root, "frozen-plan/plan.json")
	if err != nil {
		return nil, err
	}
	bindings := asMapSlice(plan["runtime_bindings"])
	if len(bindings) == 0 {
		return nil, evidence.NewEvidenceError("plan_runtime_bindings_missing")
	}
	cfgRef, err := evidence.FileReference(root, "frozen-plan/"+asString(asMap(bindings[0]["config"])["path"]))
	if err != nil {
		return nil, err
	}
	bndRef, err := evidence.FileReference(root, "frozen-plan/"+asString(asMap(workload["bundle"])["path"]))
	if err != nil {
		return nil, err
	}
	exp := asMap(plan["experiment"])
	return map[string]any{
		"batch_metadata": batchRef, "plan": planRef, "config": cfgRef, "bundle": bndRef,
		"plan_sha256": plan["plan_sha256"], "experiment_id": exp["experiment_id"], "workload_id": workload["workload_id"],
	}, nil
}

func csValue(number any, reason string, refs []map[string]any) map[string]any {
	var miss any
	if number == nil {
		if reason == "" {
			reason = "unknown"
		}
		miss = reason
	}
	return map[string]any{"value": number, "missing_reason": miss, "evidence_refs": nonNilEvidence(refs)}
}

func csKnown(v any) bool {
	if v == nil {
		return false
	}
	if s, ok := v.(string); ok {
		return s != "" && s != "unknown" && s != "not_observed" && s != "unavailable"
	}
	return true
}

func anyMapOrNil(m map[string]any) any {
	if m == nil {
		return nil
	}
	return m
}

func buildSampleColumns(row, timingObj map[string]any, contextSize int64, contextVerified bool, actual any, identityRefs []map[string]any, tokenRef, logRef map[string]any) map[string]any {
	rates, rec := timing.EngineRates(row), asMap(timingObj["record"])
	var timeVal, ctxVal any
	if rec != nil && asBool(row["engine_build_verified"]) && asString(row["execution_state"]) == "completed" &&
		!isTruthy(rec["missing_reason"]) && !asBool(rec["speculative"]) {
		if pms, ok := strictFiniteFloat(rec["prompt_ms"]); ok && pms > 0 {
			timeVal = pms / 1000.0
		}
	}
	ctxRefs, promptRefs, timeRefs := []map[string]any{}, []map[string]any{}, []map[string]any{}
	if contextVerified {
		ctxVal, ctxRefs = contextSize, identityRefs
	}
	if actual != nil && tokenRef != nil {
		promptRefs = []map[string]any{tokenRef}
	}
	if timeVal != nil && logRef != nil {
		timeRefs = []map[string]any{logRef}
	}
	cols := map[string]any{
		"context":       csValue(ctxVal, "context_unverified", ctxRefs),
		"prompt_length": csValue(actual, "actual_input_unknown", promptRefs),
		"time":          csValue(timeVal, "final_timing_unqualified", timeRefs),
	}
	for _, spec := range []struct{ name, code string }{{"prefill", "L06"}, {"decode", "L07"}} {
		r := asMap(rates[spec.code])
		refs := []map[string]any{}
		if r["value"] != nil && logRef != nil {
			refs = []map[string]any{logRef}
		}
		cols[spec.name] = csValue(r["value"], asString(r["reason"]), refs)
	}
	return cols
}

func contextSpeedCohort(cfg, environment, token map[string]any) any {
	hardware := make(map[string]any, len(csHWKeys)+1)
	for _, k := range csHWKeys {
		if !csKnown(environment[k]) {
			return nil
		}
		hardware[k] = environment[k]
	}
	gpu, engCfg := asMap(environment["gpu"]), asMap(cfg["engine"])
	backend := asString(engCfg["backend"])
	if backend == "cpu" {
		hardware["gpu"] = map[string]any{"backend": "not_used"}
	} else {
		rawDevs, okDevs := toAnySlice(gpu["devices"])
		if asString(gpu["backend"]) != backend || !okDevs || len(rawDevs) == 0 {
			return nil
		}
		keys := []string{"name", "metal_supported"}
		if backend == "cuda" {
			keys = []string{"index", "name", "driver_version", "memory_total_bytes"}
		}
		devices := make([]map[string]any, 0, len(rawDevs))
		for _, item := range rawDevs {
			dm, ok := item.(map[string]any)
			if !ok {
				return nil
			}
			rec := make(map[string]any, len(keys))
			for _, k := range keys {
				if !csKnown(dm[k]) {
					return nil
				}
				rec[k] = dm[k]
			}
			devices = append(devices, rec)
		}
		hardware["gpu"] = map[string]any{"backend": backend, "devices": devices}
	}
	modelCfg := asMap(cfg["model"])
	dig, err := canonicaljson.Digest(map[string]any{
		"definition": timing.Definition, "hardware": hardware, "device": cfg["device"],
		"model":  map[string]any{"local_path": modelCfg["local_path"], "template_sha256": modelCfg["template_sha256"]},
		"engine": map[string]any{"adapter": engCfg["adapter"], "release": engCfg["release"], "binary_sha256": engCfg["binary_sha256"], "backend": engCfg["backend"], "startup_args": engCfg["startup_args"]},
		"conditions": cfg["conditions"], "generation": cfg["generation"], "input": token, "output_mode": "strict_fixed_length",
	}, true)
	if err != nil {
		return nil
	}
	return dig
}
