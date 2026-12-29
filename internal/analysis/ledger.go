package analysis

import (
	"context"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const (
	ComparisonHistoryIdentityError = "comparison_history_identity_error"
	ComparisonUnplannedTrial       = "comparison_unplanned_trial"
	ComparisonRunPlanMismatch      = "run_plan_mismatch"
	ComparisonDuplicateAttempt     = "comparison_duplicate_trial_attempt"
)

var (
	nativeLimits             = []string{"native_observation_degraded", "engine_internal_drain_unavailable", "effective_parameters_not_verified", "exact_template_budget_unavailable"}
	projectionFields         = []string{"case_id", "execution_state", "category", "quality_state", "score", "t_send_ns", "t_terminal_ns"}
	coreFilesV2              = []string{"inputs.json", "observations.jsonl", "request-bodies.jsonl", "events.jsonl", "memory.jsonl", "environment.jsonl", "schedule.jsonl"}
	sampleMacOSSourceRe      = regexp.MustCompile(`^AppleSMC:T[pg][\x20-\x7e]{2}$`)
	validSamplePhases        = map[string]bool{"probe": true, "warmup": true, "baseline": true, "formal": true, "scoring": true, "residual": true, "finalizing": true}
	validScoreCats           = []string{"instruction", "extraction", "qa", "math", "classification", "structured", "performance", "svg", "os_windows", "os_linux", "os_macos", "vision_ocr", "vision_chart", "vision_struct", "vision_spatial", "vision_dev_multi"}
	validScoreStates         = []string{"pass", "fail", "unscorable", "not_applicable"}
	scoreRequiredKeys        = []string{"schema_version", "category", "scorer_id", "scorer_version", "scorer_sha256", "quality_state", "format_ok", "content_ok", "json_parse_ok", "schema_ok", "rule_results", "field_results", "constraint_results", "expected_label", "predicted_label", "explanation", "reason"}
	runAllowedKeys           = toStrSet("schema_version", "run_id", "kind", "execution_mode", "origin", "experiment_id", "trial_id", "plan_sha256", "parent_run_id", "relation", "tool_version", "tool_source_sha256", "implementation_identity", "definition_versions", "resumed_case_ids", "diagnostic")
	selectionRequiredKeys    = []string{"schema_version", "run_id", "trial_id", "case_ids", "scorer_sha256", "config_sha256", "bundle_sha256", "parent_events_sha256"}
	rejectionClassifications = map[string]bool{ComparisonHistoryIdentityError: true, ComparisonUnplannedTrial: true, ComparisonRunPlanMismatch: true, ComparisonDuplicateAttempt: true}
	immutableDropFlags       = map[string]bool{"--host": true, "--port": true, "-p": true}
	effectiveGenKeys         = []string{"seed", "temperature", "top_k", "top_p", "min_p", "presence_penalty", "repeat_penalty", "max_tokens"}
	runIdentifierRe          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	runRelations             = map[string]bool{"initial": true, "repeat": true, "resume": true, "rerun": true, "derived": true}
)

type validatedInputs struct {
	run, plan, selection, config, bundle, trial, workload dict
}

func indexCasesByID(bundle dict) map[string]dict {
	return indexMapsBy(asMapSlice(bundle["cases"]), "case_id")
}

func reduceTrialEvents(inputs *validatedInputs, events, durEvents []dict, projection bool) (*evidence.ReducedLedger, dict, dict, error) {
	proto := asMap(inputs.workload["protocol"])
	dur := pick[dict](asString(proto["kind"]) == "duration", proto, nil)
	reduced, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Run: inputs.run, Selection: inputs.selection, Cases: indexCasesByID(inputs.bundle), Duration: dur, Projection: projection,
	})
	if err == nil {
		err = evidence.ValidateCapacityStop(asMap(inputs.plan["experiment"]), reduced.Requests, reduced.StopReason)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	var window dict
	if dur != nil {
		window, err = DurationSummary(dur, stringSlice(inputs.selection["case_ids"]), durEvents, reduced.Requests)
	}
	return reduced, window, dur, err
}

func ReadTrial(root string, opts ReadTrialOptions) (*TrialData, error) {
	if opts.Projection {
		if !opts.AllowUnsealed {
			if _, err := evidence.LoadTrialEvidence(root, evidence.LoadOptions{AllowUnsealed: false, Projection: true}); err != nil {
				return nil, err
			}
		}
		return readTrialLight(root, false)
	}
	ev, err := evidence.LoadTrialEvidence(root, evidence.LoadOptions{AllowUnsealed: opts.AllowUnsealed})
	if err != nil {
		return nil, err
	}
	manifestFiles := asMap(asMap(ev.Manifest())["files"])
	_, _ = ev.AllObservations()
	_, prepErr := ev.PreparedRequestIDs()
	for _, name := range []string{"environment.jsonl", "schedule.jsonl", "external-cpu.jsonl"} {
		if _, ok := evidence.HasManifestFile(manifestFiles, name); ok {
			_, _, _ = ev.JSONL(name)
		}
	}
	var g errGuard
	inputs := guard(&g, func() (*validatedInputs, error) { return loadAndValidateInputs(ev.Root(), ev) })
	g.do(ev.CheckInputErrors)
	g.do(func() error { return prepErr })
	events, eventTails := guard2(&g, ev.Events)
	samples, sampleTails := guard2(&g, ev.MemorySamples)
	identityObs := guard(&g, func() (dict, error) { return optionalObservation(ev, "identity", "") })
	envStartObs := guard(&g, func() (dict, error) { return optionalObservation(ev, "environment", "start") })
	var reduced *evidence.ReducedLedger
	var window, duration dict
	if g.err == nil {
		reduced, window, duration, g.err = reduceTrialEvents(inputs, events, events, false)
	}
	caps := guard(&g, func() (evidence.EngineCapabilities, error) {
		return evidence.BoundCapabilities(ev.Root(), manifestFiles, ev)
	})
	g.do(func() error {
		expectedBodies := map[string]dict{}
		return firstErr(
			evidence.VerifyMessageSnapshotsWithEvents(ev, events),
			evidence.VerifyFixedOutputExecution(ev, inputs.workload, inputs.config, inputs.bundle, events, &caps, expectedBodies),
			evidence.VerifyCacheExecution(ev, inputs.workload, inputs.config, inputs.bundle, events, &caps, expectedBodies),
			ValidateSamples(samples, inputs.run, reduced.ClockID, reduced.ClockID != ""),
		)
	})
	labVerified, engineObs := guard2(&g, func() (bool, dict, error) { return evidence.VerifyLab(ev, inputs.config, inputs.bundle, events, false) })
	if g.err != nil {
		return nil, g.err
	}
	engineVerified := caps.Verified()
	for _, req := range reduced.Requests {
		req["engine_build_verified"] = engineVerified
	}
	limits := append(append(append(ev.Limitations(), eventTails...), formatContainerTails(ev.ContainerTails())...), sampleTails...)
	coreSummary := TrialSummary(inputs.run, reduced.Requests, reduced.StopReason, limits, window, duration)
	limits = appendRunLimitations(limits, inputs.run, reduced.StopReason, engineObs)
	if startupObs, sErr := optionalObservation(ev, "startup_parameters", "pre_idle"); sErr == nil && intOf(asMap(startupObs["summary"])["mismatch_count"]) > 0 {
		limits = append(limits, "startup_parameters_mismatch")
	}
	summary, err := buildTrialSummaryDoc(ev, manifestFiles, inputs, events, reduced.Requests, coreSummary, limits, window, duration, engineObs, engineVerified, labVerified)
	if err != nil {
		return nil, err
	}
	if _, err := canonicaljson.MarshalCompact(summary); err != nil {
		return nil, evidence.NewEvidenceError("invalid_summary_document")
	}
	var firstEventUTC any
	if len(events) > 0 {
		firstEventUTC = events[0]["utc"]
	}
	_, sealedEvents := evidence.HasManifestFile(manifestFiles, "events.jsonl")
	manifestSHA, hasManifestSHA := ev.Reads().Hashes()["manifest.json"]
	eventsSHA, hasEventsSHA := ev.LogSHA256("events.jsonl")
	return &TrialData{
		Root: ev.Root(), Run: inputs.run, Plan: inputs.plan, Selection: inputs.selection, Config: inputs.config, Bundle: inputs.bundle,
		Requests: reduced.Requests, Samples: samples, Summary: summary, EventsSHA256: eventsSHA, HasEventsSHA256: hasEventsSHA,
		Evidence: ev, Manifest: ev.Manifest(), ManifestSHA256: manifestSHA, HasManifestSHA256: hasManifestSHA, ManifestSealed: ev.Manifest() != nil,
		FirstEventUTC: firstEventUTC, Identity: identityObs, EnvironmentStart: envStartObs,
		ServiceDrain: evidence.ServiceDrain(events, sealedEvents, len(eventTails) > 0, engineObs),
	}, nil
}

func buildTrialSummaryDoc(
	ev *evidence.TrialEvidence, manifestFiles dict, inputs *validatedInputs,
	events, requests []dict, coreSummary dict, limits []string,
	window, duration, engineObs dict, engineVerified, labVerified bool,
) (dict, error) {
	run, cfg, workload, trial := inputs.run, inputs.config, inputs.workload, inputs.trial
	exp, wid, selected := asMap(inputs.plan["experiment"]), asString(trial["workload_id"]), stringSlice(inputs.selection["case_ids"])
	counts, complete, casesMap := asMap(coreSummary["counts"]), asString(coreSummary["completeness"]) == "complete", indexCasesByID(inputs.bundle)
	orderedCases := mapSlice(selected, func(cid string) dict { return casesMap[cid] })
	var g errGuard
	qualityDoc := dict{"status": "repeated_probe_observations_only", "independent_cases": len(selected)}
	if duration == nil {
		qualityDoc = guard(&g, func() (dict, error) { return SummarizeQuality(orderedCases, requests, complete) })
	}
	validCnt := int(intOf(counts["valid_executed"]))
	summary := dict{
		"schema_version": SchemaVersion, "run_id": run["run_id"], "trial_id": run["trial_id"],
		"experiment_id": run["experiment_id"], "protocol_kind": asMap(workload["protocol"])["kind"],
		"execution_parameters": dict{"request_timeout_seconds": normalizeScalar(asMap(cfg["execution"])["timeout_seconds"]), "output_budget_tokens": normalizeScalar(asMap(cfg["generation"])["max_tokens"])},
		"completion_rate":      Rate(int(intOf(counts["completed"])), validCnt, len(requests)-validCnt, ""),
		"quality":              qualityDoc, "performance": SummarizePerformance(requests), "limitations": dedupeStrings(limits),
	}
	maps.Copy(summary, coreSummary)
	setIf(summary, len(engineObs) > 0, "engine_observation", engineObs)
	setIf(summary, window != nil, "duration", window)
	baseRefs := guard(&g, func() ([]dict, error) { return buildBaseEvidenceRefs(ev, engineVerified) })
	obs := guard(&g, func() ([]dict, error) {
		return BuildObservations(run, wid, orderedCases, requests, baseRefs, complete, duration != nil)
	})
	tpObs := guard(&g, func() ([]dict, error) {
		return ThroughputObservations(ThroughputInput{Run: run, WorkloadID: wid, Evidence: baseRefs, Complete: complete, Thresholds: asMap(exp["goodput_thresholds"])}, requests)
	})
	biObs := guard(&g, func() (dict, error) { return optionalObservation(ev, "block_intervals_summary", "finalizing") })
	itlObs := guard(&g, func() ([]dict, error) { return InterTokenObservations(run, wid, requests, baseRefs, complete, biObs) })
	summary["metric_observations"] = append(append(obs, tpObs...), itlObs...)
	templateSource := pick(labVerified, "/lab/v1/token-budget", pick(asString(engineObs["mode"]) == "native", "not_observed:native", TokenSource))
	tokenCounts := map[string]dict{}
	tokenName, budgets := guard2(&g, func() (string, any, error) {
		return evidence.ReadTokenBudgets(ev, cfg, selected, asString(run["kind"]))
	})
	if (engineVerified || labVerified) && tokenName != "" && asString(run["kind"]) == "run" {
		tokenCounts = guard(&g, func() (map[string]dict, error) {
			return BindTokenCounts(selected, budgets, intOf(workload["output_budget_tokens"]), templateSource)
		})
	}
	targetCheck := CheckInputTarget(workload, selected, tokenCounts)
	summary["input_target_check"] = targetCheck
	if (engineVerified || labVerified) && guard(&g, func() (bool, error) {
		return evidence.ObservationSealed(ev, "input_target_check", "", "", manifestFiles)
	}) {
		if recorded := guard(&g, func() (dict, error) { return ev.Observation("input_target_check", "", "") }); g.err == nil && !deepEqualJSON(recorded, targetCheck) {
			g.err = evidence.NewEvidenceError("input_target_check_recomputation_mismatch")
		}
	}
	mcInput := guard(&g, func() (MeasurementContextInput, error) {
		return buildMeasurementContextInput(ev, manifestFiles, cfg, requests, asMap(exp["performance_environment"]))
	})
	summary["measurement_context"] = guard(&g, func() (dict, error) { return MeasurementContext(mcInput) })
	if g.err != nil {
		return nil, g.err
	}
	if _, hasCache := workload["cache_protocol"]; hasCache {
		summary["cache_observations"] = CacheSeries(events, cfg, requests, engineVerified)
	}
	return summary, nil
}

func buildBaseEvidenceRefs(ev *evidence.TrialEvidence, engineVerified bool) ([]dict, error) {
	var g errGuard
	refs := []dict{}
	if guard(&g, func() (bool, error) { return ev.Exists("events.jsonl") }) {
		refs = append(refs, guard(&g, func() (dict, error) { return ev.LogRef("events.jsonl") }))
	}
	for _, kind := range []string{"run", "plan", "selection", "bundle", "config"} {
		refs = append(refs, guard(&g, func() (dict, error) { return ev.InputDocumentRef(kind) }))
	}
	if engineVerified {
		if ref := guard(&g, func() (dict, error) { return ev.ObservationRef("service_properties", "", "") }); ref != nil {
			refs = append(refs, ref)
		}
	}
	return refs, g.err
}

func buildMeasurementContextInput(ev *evidence.TrialEvidence, manifestFiles, cfg dict, requests []dict, perfPolicy dict) (MeasurementContextInput, error) {
	var g errGuard
	loadSnap := func(stage string) SealedArtifact {
		if !guard(&g, func() (bool, error) { return evidence.ObservationSealed(ev, "environment", stage, "", manifestFiles) }) {
			return SealedArtifact{}
		}
		snap := guard(&g, func() (dict, error) { return ev.Observation("environment", stage, "") })
		return SealedArtifact{Sealed: true, InvalidSnapshot: snap == nil, Snapshot: snap, EvidenceRef: guard(&g, func() (dict, error) { return ev.ObservationRef("environment", stage, "") })}
	}
	loadLog := func(name string) SealedArtifact {
		if _, ok := evidence.HasManifestFile(manifestFiles, name); g.err != nil || !ok {
			return SealedArtifact{}
		}
		recs, trunc := guard2(&g, func() ([]dict, []string, error) { return ev.CheckedJSONL(name) })
		return SealedArtifact{Sealed: true, Records: recs, TruncationIssues: trunc, EvidenceRef: guard(&g, func() (dict, error) { return ev.LogRef(name) })}
	}
	return MeasurementContextInput{
		Start: loadSnap("start"), End: loadSnap("end"),
		EnvironmentLog: loadLog("environment.jsonl"), ScheduleLog: loadLog("schedule.jsonl"), ExternalCPULog: loadLog("external-cpu.jsonl"),
		Config: cfg, Requests: requests, PerformancePolicy: perfPolicy,
	}, g.err
}

func optionalObservation(ev *evidence.TrialEvidence, kind, stage string) (dict, error) {
	obs, err := ev.Observation(kind, stage, "")
	if err != nil {
		unsealed := evidence.IsEvidenceCode(err, "original_evidence_unsealed")
		return pick[dict](unsealed, dict{}, nil), pick[error](unsealed, nil, err)
	}
	return nonNilMap(obs), nil
}

func appendRunLimitations(limits []string, run dict, stopped string, engineObs dict) []string {
	limits = appendConds(limits,
		condTag{asString(run["kind"]) == "check", "check_only_no_formal_cases"},
		condTag{asString(run["relation"]) == "resume", "resume_is_partial_observation_not_complete_trial"},
		condTag{asBool(run["diagnostic"]), "diagnostic_run_not_formal"},
		condTag{stopped != "plan_finished", "run_not_finalized"},
	)
	if asString(engineObs["mode"]) == "native" {
		limits = append(limits, nativeLimits...)
	}
	return limits
}

func TrialSummary(run map[string]any, requests []map[string]any, stopped string, limits []string, window, duration map[string]any) map[string]any {
	raw, be, beComp, beOther := map[string]int{}, 0, 0, 0
	for _, r := range requests {
		st := asString(r["execution_state"])
		raw[st]++
		if isTruthy(r["budget_exhausted"]) {
			if st == "completed" {
				be, beComp = be+1, beComp+1
			} else if st == "failed" {
				be++
			} else {
				beOther++
			}
		}
	}
	validExec := raw["completed"] + raw["failed"]
	counts := dict{
		"planned": len(requests), "executed": len(requests) - raw["not_executed"], "valid_executed": validExec,
		"budget_exhausted": be, "budget_exhausted_completed": beComp, "budget_exhausted_other_diagnostic": beOther,
	}
	for _, s := range ExecutionStates {
		counts[s] = raw[s]
	}
	hasTrunc := slices.ContainsFunc(limits, func(s string) bool { return strings.Contains(s, "truncated") })
	hasManifestMissing := slices.ContainsFunc(limits, func(s string) bool { return strings.Contains(s, "manifest_missing") })
	scopeOK := stopped == "plan_finished" && validExec == len(requests) && !hasTrunc &&
		(window == nil || (asBool(window["window_completed"]) && asBool(window["probe_coverage_complete"])))
	if window != nil {
		counts["planned"], counts["request_limit"] = nil, normalizeScalar(asMap(duration)["max_requests"])
	}
	evidenceOK := !hasTrunc && !hasManifestMissing
	complete := scopeOK && evidenceOK && asString(run["relation"]) != "resume" && !asBool(run["diagnostic"]) && asString(run["kind"]) == "run" &&
		!slices.ContainsFunc(requests, func(r dict) bool { return !strIn(asString(r["quality_state"]), "pass", "fail", "not_applicable") })
	out := dict{
		"stop_reason": firstStr(stopped, "run_stop_record_missing"), "counts": counts,
		"completeness": pick(complete, "complete", "incomplete"), "scope_complete": scopeOK, "evidence_complete": evidenceOK,
	}
	setIf(out, window != nil, "duration", window)
	return out
}

func ReadUnsealedTrial(root string) (*TrialData, error) { return readTrialLight(root, true) }
func readTrialLight(root string, unsealedMode bool) (*TrialData, error) {
	var g errGuard
	ev := guard(&g, func() (*evidence.TrialEvidence, error) {
		return evidence.LoadTrialEvidence(root, evidence.LoadOptions{AllowUnsealed: true, Projection: true})
	})
	inputs := guard(&g, func() (*validatedInputs, error) { return loadAndValidateInputs(ev.Root(), ev) })
	if g.err != nil {
		return nil, g.err
	}
	if !unsealedMode && evidence.IsLocalConfig(inputs.config) {
		return ReadTrial(ev.Root(), ReadTrialOptions{AllowUnsealed: true})
	}
	g.do(ev.CheckInputErrors)
	if unsealedMode && ev.LayoutVersion() == evidence.LayoutVersionV2 {
		g.do(func() error { _, err := ev.AllObservations(); return err })
		g.do(func() error { _, err := ev.PreparedRequestIDs(); return err })
	}
	var events []dict
	var tails, memTails []string
	if exists := guard(&g, func() (bool, error) { return ev.Exists("events.jsonl") }); !unsealedMode || exists {
		events, tails = guard2(&g, func() ([]dict, []string, error) { return ev.CheckedJSONL("events.jsonl") })
	}
	retained := filterSlice(events, func(e dict) bool { return evidence.ProjectionEvents[asString(e["event_type"])] })
	var reduced *evidence.ReducedLedger
	var window, duration dict
	if g.err == nil {
		reduced, window, duration, g.err = reduceTrialEvents(inputs, events, retained, true)
	}
	if guard(&g, func() (bool, error) { return ev.Exists("memory.jsonl") }) {
		samples, mt := guard2(&g, func() ([]dict, []string, error) { return ev.CheckedJSONL("memory.jsonl") })
		memTails = mt
		g.do(func() error { return ValidateSamples(samples, inputs.run, reduced.ClockID, reduced.ClockID != "") })
	} else if !unsealedMode && g.err == nil {
		g.err = evidence.NewEvidenceError("corrupt_jsonl_evidence")
	}
	var engineObs dict
	if !unsealedMode {
		_, engineObs = guard2(&g, func() (bool, dict, error) {
			return evidence.VerifyLab(ev, inputs.config, inputs.bundle, retained, true)
		})
	}
	if g.err != nil {
		return nil, g.err
	}
	limits := append(append(ev.Limitations(), tails...), memTails...)
	if unsealedMode {
		limits = append(limits, formatContainerTails(ev.ContainerTails())...)
	}
	projReqs := mapSlice(reduced.Requests, func(row dict) dict {
		m := make(dict, len(projectionFields))
		for _, k := range projectionFields {
			if v, ok := row[k]; ok {
				m[k] = v
			}
		}
		return m
	})
	td := &TrialData{
		Root: ev.Root(), Run: inputs.run, Plan: inputs.plan, Selection: inputs.selection, Config: inputs.config, Bundle: inputs.bundle, Requests: projReqs,
		Summary: TrialSummary(inputs.run, reduced.Requests, reduced.StopReason, limits, window, duration), Evidence: ev, Manifest: ev.Manifest(), ManifestSealed: ev.Manifest() != nil,
	}
	if !unsealedMode {
		_, sealedEvents := evidence.HasManifestFile(asMap(asMap(ev.Manifest())["files"]), "events.jsonl")
		td.EventsSHA256, td.HasEventsSHA256 = ev.LogSHA256("events.jsonl")
		td.ServiceDrain = evidence.ServiceDrain(retained, sealedEvents, len(tails) > 0, engineObs)
	}
	return td, nil
}

func ResumeSelection(parent *TrialData) ([]string, error) {
	if parent != nil {
		if sel := mapSlice(filterSlice(parent.Requests, func(r dict) bool { return asString(r["execution_state"]) == "not_executed" }), func(r dict) string { return asString(r["case_id"]) }); len(sel) > 0 {
			return sel, nil
		}
	}
	return nil, evidence.NewEvidenceError("no_unexecuted_cases_to_resume")
}

func PlanProgress(plan map[string]any, trials []*TrialData) ([]map[string]any, error) {
	order := mapSlice(asMapSlice(plan["trials"]), func(t dict) string { return asString(t["trial_id"]) })
	byTrial, seen := make(map[string][]dict, len(order)), map[string]bool{}
	for _, tid := range order {
		byTrial[tid] = []dict{}
	}
	for _, td := range trials {
		rid, tid := asString(td.Run["run_id"]), asString(td.Run["trial_id"])
		if _, ok := byTrial[tid]; seen[rid] || td.Run["plan_sha256"] != plan["plan_sha256"] || !ok {
			return nil, evidence.NewEvidenceError("invalid_plan_run_history")
		}
		seen[rid], byTrial[tid] = true, append(byTrial[tid], dict{"run_id": rid, "relation": td.Run["relation"], "completeness": td.Summary["completeness"], "counts": td.Summary["counts"]})
	}
	return mapSlice(order, func(tid string) dict {
		runs := byTrial[tid]
		hasComp := slices.ContainsFunc(runs, func(r dict) bool { return asString(r["completeness"]) == "complete" })
		return dict{"trial_id": tid, "runs": runs, "status": pick(len(runs) == 0, "not_started", pick(hasComp, "complete", "incomplete"))}
	}), nil
}

func formatContainerTails(tails map[string][]string) (out []string) {
	if len(tails) == 0 {
		return nil
	}
	order := []string{"observations.jsonl", "request-bodies.jsonl"}
	for _, name := range append(order, filterSlice(sortedKeys(tails), func(k string) bool { return !slices.Contains(order, k) })...) {
		for _, tail := range tails[name] {
			out = append(out, name+":"+tail)
		}
	}
	return out
}

func loadAndValidateInputs(root string, ev *evidence.TrialEvidence) (*validatedInputs, error) {
	docs := make(map[string]dict, len(evidence.InputKinds))
	for _, kind := range evidence.InputKinds {
		doc, err := ev.Input(kind)
		if err == nil {
			err = evidence.RequireCore(doc, kind)
		}
		if err != nil {
			return nil, err
		}
		docs[kind] = doc
	}
	if _, err := os.Lstat(filepath.Join(root, "migration.json")); err == nil {
		return nil, &evidence.UnsupportedFormatError{Artifact: "run.source", SavedVersion: "migration.json", SupportedLabels: []string{"measured"}, Message: "unsupported_format"}
	}
	run, plan, sel, cfg, bnd := docs["run"], docs["plan"], docs["selection"], docs["config"], docs["bundle"]
	exp := asMap(plan["experiment"])
	trial := findMapBy(asMapSlice(plan["trials"]), "trial_id", asString(run["trial_id"]))
	workload := findMapBy(asMapSlice(exp["workloads"]), "workload_id", asString(trial["workload_id"]))
	if err := firstEvidenceErr(
		condTag{!samePlanIdentity(run, plan), "trial_plan_binding_mismatch"},
		condTag{sel["run_id"] != run["run_id"] || sel["trial_id"] != run["trial_id"], "trial_selection_identity_mismatch"},
		condTag{trial == nil, "trial_not_in_plan"}, condTag{workload == nil, "trial_plan_binding_mismatch"},
		condTag{asString(asMap(workload["protocol"])["kind"]) == "duration" && asString(run["relation"]) == "resume", "duration_resume_requires_new_window"},
	); err != nil {
		return nil, err
	}
	if err := config.ValidateWorkloadInputs(workload, cfg, bnd, asString(exp["profile"])); err != nil {
		return nil, err
	}
	selected, caseOrder := stringSlice(sel["case_ids"]), stringSlice(trial["case_order"])
	inSel, singleMode := toStrSet(selected...), asString(run["execution_mode"]) == "single"
	if err := firstEvidenceErr(
		condTag{singleMode && (len(asMapSlice(plan["trials"])) != 1 || len(asMapSlice(exp["workloads"])) != 1 || asString(asMap(workload["protocol"])["kind"]) != "fixed" || intOf(workload["repeats"]) != 1), "single_execution_requires_one_fixed_trial"},
		condTag{singleMode && (asMap(workload["config"])["sha256"] != sel["config_sha256"] || asMap(workload["bundle"])["sha256"] != sel["bundle_sha256"]), "single_plan_input_hash_mismatch"},
		condTag{!slices.Equal(selected, pick(asString(run["relation"]) == "resume", stringSlice(run["resumed_case_ids"]), caseOrder)) || !slices.Equal(selected, filterSlice(caseOrder, inSel.has)), "trial_selection_mismatch"},
		condTag{(run["parent_run_id"] == nil) != (sel["parent_events_sha256"] == nil), "parent_evidence_binding_missing"},
	); err != nil {
		return nil, err
	}
	for _, k := range []string{"config", "bundle"} {
		if dig, err := ev.InputDigest(k); err != nil {
			return nil, err
		} else if sel[k+"_sha256"] != dig {
			return nil, evidence.NewEvidenceError("trial_input_hash_mismatch")
		}
	}
	if m := ev.Manifest(); m != nil {
		files := asMap(m["files"])
		if err := firstEvidenceErr(
			condTag{slices.ContainsFunc([]string{"run_id", "experiment_id", "trial_id", "origin", "kind", "execution_mode"}, func(k string) bool { mv, ok := m[k]; return ok && mv != run[k] }), "manifest_run_identity_mismatch"},
			condTag{m["run_id"] != run["run_id"] || slices.ContainsFunc(coreFilesV2, func(f string) bool { _, ok := evidence.HasManifestFile(files, f); return !ok }), "manifest_missing_core_identity"},
		); err != nil {
			return nil, err
		}
	}
	return &validatedInputs{run, plan, sel, cfg, bnd, trial, workload}, nil
}

func ValidateSamples(samples []map[string]any, run map[string]any, clock string, hasClock bool) error {
	for i, s := range samples {
		if err := evidence.RequireCore(s, "sample"); err != nil {
			if isErrType[*evidence.UnsupportedFormatError](err) {
				return err
			}
			return evidence.NewEvidenceError("invalid_sample")
		}
		sv, seq, okInt := intPair(s, "schema_version", "seq")
		if err := firstEvidenceErr(
			condTag{!validSampleDoc(s), "invalid_sample"},
			condTag{!okInt || sv != SchemaVersion || seq != int64(i+1) || s["run_id"] != run["run_id"] || s["trial_id"] != run["trial_id"] || s["experiment_id"] != run["experiment_id"] || (hasClock && asString(s["clock_id"]) != clock), "sample_trial_identity_mismatch"},
		); err != nil {
			return err
		}
	}
	return nil
}

func validSampleDoc(s dict) bool {
	if s == nil || !validSamplePhases[asString(s["phase"])] ||
		anyEmptyStr(s, "experiment_id", "trial_id", "run_id", "clock_id", "utc", "phase", "metric_name", "unit", "source") ||
		slices.ContainsFunc([]string{"request_id", "missing_reason"}, func(k string) bool { return s[k] != nil && asString(s[k]) == "" }) ||
		slices.ContainsFunc([]string{"server_pid", "process_start_ticks"}, func(k string) bool { n, ok := strictInt(s[k]); return s[k] != nil && (!ok || n < 1) }) {
		return false
	}
	seq, okSeq := strictInt(s["seq"])
	st, en, okSE := intPair(s, "read_started_ns", "read_finished_ns")
	if !okSeq || seq < 1 || !okSE || st < 0 || en < st || (s["value"] == nil) != (s["missing_reason"] != nil) {
		return false
	}
	mn, coll := asString(s["metric_name"]), asString(s["collector"])
	hasPID, noPID := s["server_pid"] != nil && s["process_start_ticks"] != nil, s["server_pid"] == nil && s["process_start_ticks"] == nil
	if s["collector"] == nil {
		return len(s) == 18 && strIn(mn, "system_mem_available", "service_rss") && asString(s["unit"]) == "bytes" &&
			(s["value"] == nil || IsNonNegInt(s["value"])) && (mn != "service_rss" || s["value"] == nil || hasPID)
	}
	switch coll {
	case "nvidia-gpu-memory.v1":
		return mn == "service_gpu_memory" && asString(s["source"]) == "nvidia-smi:query-compute-apps:used_memory" &&
			asString(s["unit"]) == "bytes" && (s["value"] == nil || IsNonNegInt(s["value"])) && hasPID
	case "linux-resource.v2", "macos-resource.v1":
		cpu := mn == "service_cpu_ticks"
		if (!cpu && !strIn(mn, "system_swap_in", "system_swap_out")) || (s["value"] != nil && !IsNonNegInt(s["value"])) ||
			(s["value"] == nil && s["raw_cpu"] != nil) || asString(s["unit"]) != pick(cpu, "ticks", "pages") {
			return false
		}
		if coll == "macos-resource.v1" {
			src := asString(s["source"])
			okSrc := (cpu && src == "psutil:Process.cpu_times:user+system") ||
				(mn == "system_swap_in" && strIn(src, "vm_stat:Swapins", "host_statistics64:swapins")) ||
				(mn == "system_swap_out" && strIn(src, "vm_stat:Swapouts", "host_statistics64:swapouts"))
			if hz, okHZ := strictInt(s["clock_ticks_per_second"]); !okSrc || (cpu && s["clock_ticks_per_second"] != nil && (!okHZ || hz != 1_000_000)) {
				return false
			}
		}
		if s["value"] != nil {
			if s["boot_id"] == nil {
				return false
			}
			if cpu {
				rc := asMap(s["raw_cpu"])
				u, sys, okCPU := intPair(rc, "user_ticks", "system_ticks")
				if !hasPID || s["clock_ticks_per_second"] == nil || rc == nil || !okCPU || u < 0 || sys < 0 || intOf(s["value"]) != u+sys {
					return false
				}
			} else if s["page_size_bytes"] == nil {
				return false
			}
		}
		return (cpu && s["page_size_bytes"] == nil) || (!cpu && noPID && s["raw_cpu"] == nil && s["clock_ticks_per_second"] == nil)
	case "linux-sensors.v2", "macos-smc.v1":
		thermal, macos, sem := mn == "temperature", coll == "macos-smc.v1", asString(s["semantics"])
		if (!thermal && mn != "frequency") || asString(s["unit"]) != pick(thermal, "celsius", "Hz") ||
			(macos && (!thermal || sem != "smc_key_reported" || !sampleMacOSSourceRe.MatchString(asString(s["source"])))) ||
			(!macos && ((sem == "thermal_zone_reported") != thermal || sem == "smc_key_reported")) ||
			!noPID || (s["raw_value"] == nil) != (s["value"] == nil) {
			return false
		}
		if raw := s["raw_value"]; raw != nil {
			rawF, okR := strictFiniteFloat(raw)
			valF, okV := strictFiniteFloat(s["value"])
			_, okI := strictInt(raw)
			scale := pick(macos, 1.0, pick(thermal, 0.001, 1000.0))
			return okR && okV && (macos || okI) && (!macos || (rawF >= -273.15 && rawF <= 200)) && (macos || !thermal || rawF >= -273150) && (macos || thermal || rawF > 0) && math.Abs(valF-rawF*scale) <= 1e-12
		}
		return true
	}
	return false
}

func ValidateScoreDocument(score map[string]any) error {
	if err := checkSchemaV3(score, "score"); err != nil {
		return err
	}
	cat, okC := score["category"].(string)
	qState, okQ := score["quality_state"].(string)
	_, okExp := score["explanation"].(string)
	if !hasExactMapKeys(score, scoreRequiredKeys...) || !okC || !slices.Contains(validScoreCats, cat) || !okQ || !slices.Contains(validScoreStates, qState) || !IsHex(score["scorer_sha256"], 64) || !okExp || anyEmptyStr(score, "scorer_id", "scorer_version") {
		return &ContractError{Field: "score", Reason: "invalid score identity"}
	}
	if slices.ContainsFunc([]string{"format_ok", "content_ok", "json_parse_ok", "schema_ok"}, func(k string) bool { _, ok := score[k].(bool); return score[k] != nil && !ok }) ||
		slices.ContainsFunc([]string{"expected_label", "predicted_label", "reason"}, func(k string) bool { return score[k] != nil && asString(score[k]) == "" }) {
		return &ContractError{Field: "score", Reason: "invalid score field"}
	}
	if rules, ok := sliceOfMaps(score["rule_results"]); !ok || slices.ContainsFunc(rules, func(m dict) bool {
		_, okP := m["passed"].(bool)
		return len(m) != 5 || asString(m["rule"]) == "" || !okP || slices.ContainsFunc([]string{"expected", "observed", "reason"}, func(k string) bool { _, ok := m[k].(string); return !ok })
	}) {
		return &ContractError{Field: "score.rule_results", Reason: "invalid rule result"}
	}
	for _, sp := range [2]struct {
		field, key string
		allowEmpty bool
	}{{"field_results", "path", true}, {"constraint_results", "rule", false}} {
		if items, ok := sliceOfMaps(score[sp.field]); !ok || slices.ContainsFunc(items, func(m dict) bool {
			s, okS := m[sp.key].(string)
			_, okP := m["passed"].(bool)
			return len(m) != 2 || !okS || (!sp.allowEmpty && s == "") || !okP
		}) {
			return &ContractError{Field: "score." + sp.field, Reason: "invalid entry"}
		}
	}
	if (qState == "unscorable" && asString(score["reason"]) == "") || (slices.Contains(nonQualityCategories, cat) != (qState == "not_applicable")) {
		return &ContractError{Field: "score.quality_state", Reason: "invalid quality state"}
	}
	return nil
}

type BatchHistoryOptions struct{ FullVerification, RetainBinding bool }
type BatchRun struct {
	Path                 string
	Trial                *TrialData
	ServiceBinding       map[string]any
	ServiceBindingSealed bool
}
type BatchHistoryResult struct {
	Root        string
	Metadata    map[string]any
	Runs        []*BatchRun
	Trials      []*TrialData
	Diagnostics []map[string]any
}

func ImmutableConfig(cfg map[string]any) map[string]any {
	if cfg == nil {
		return nil
	}
	copied, _ := deepCopyAny(cfg).(dict)
	delete(copied, "endpoint")
	if eng := asMap(copied["engine"]); eng != nil {
		if rawArgs, ok := eng["startup_args"]; ok {
			eng["startup_args"] = stripFlags(stringSlice(rawArgs), immutableDropFlags)
		}
	}
	if bnd := asMap(copied["bundle"]); bnd != nil {
		delete(bnd, "path")
	}
	return copied
}

func loadFrozenPlanFromBatch(ctx context.Context, batchRoot string) (string, *config.FrozenPlan, error) {
	var g errGuard
	g.do(ctx.Err)
	resolved := guard(&g, func() (string, error) { return evidence.ResolvePath(batchRoot) })
	planFile := guard(&g, func() (string, error) { return evidence.LocalFile(resolved, "frozen-plan/plan.json") })
	frozen := guard(&g, func() (*config.FrozenPlan, error) { return config.ReadFrozenPlan(planFile) })
	return resolved, frozen, g.err
}

func BatchHistory(ctx context.Context, batchRoot string, frozen *config.FrozenPlan, opts BatchHistoryOptions) (*BatchHistoryResult, error) {
	return loadBatchHistory(ctx, batchRoot, frozen, opts, false)
}
func HistoryDiagnostics(ctx context.Context, batchRoot string, frozen *config.FrozenPlan, opts ...BatchHistoryOptions) (*BatchHistoryResult, error) {
	o := BatchHistoryOptions{FullVerification: true, RetainBinding: true}
	if len(opts) > 0 {
		o.FullVerification = opts[0].FullVerification
	}
	return loadBatchHistory(ctx, batchRoot, frozen, o, true)
}

func VerifyBatch(ctx context.Context, batchRoot string) (map[string]any, bool, error) {
	var g errGuard
	resolved, frozen := guard2(&g, func() (string, *config.FrozenPlan, error) { return loadFrozenPlanFromBatch(ctx, batchRoot) })
	hist := guard(&g, func() (*BatchHistoryResult, error) {
		return BatchHistory(ctx, resolved, frozen, BatchHistoryOptions{FullVerification: true})
	})
	g.do(func() error {
		return evidence.ValidateBatchEnvelope(hist.Metadata, asString(frozen.Plan["plan_sha256"]))
	})
	if g.err != nil {
		return nil, false, g.err
	}
	seen, allVer, allComp := map[string]bool{}, len(hist.Runs) > 0, true
	trials := mapSlice(hist.Runs, func(r *BatchRun) dict {
		sealed := r.Trial.ManifestSealed
		seen[asString(r.Trial.Run["trial_id"])] = true
		allVer, allComp = allVer && sealed, allComp && asString(r.Trial.Summary["completeness"]) == "complete"
		return dict{
			"verified": sealed, "sealed": sealed, "integrity": pick(sealed, "sealed", "unsealed"), "semantic_validation": true,
			"execution_completeness": r.Trial.Summary["completeness"], "stop_reason": r.Trial.Summary["stop_reason"],
			"run_id": r.Trial.Run["run_id"], "summary": r.Trial.Summary, "requests": nonNilSlice(r.Trial.Requests),
		}
	})
	planTrials := asMapSlice(frozen.Plan["trials"])
	missing := filterSlice(mapSlice(planTrials, func(t dict) string { return asString(t["trial_id"]) }), func(tid string) bool { return !seen[tid] })
	slices.Sort(missing)
	return dict{
		"verified": allVer, "sealed": false, "integrity": "frozen_inputs_and_trial_seals", "semantic_validation": true,
		"execution_completeness": pick(len(missing) == 0 && allComp, "complete", "incomplete"),
		"trials":                 trials, "planned_trials": len(planTrials), "missing_trials": missing,
	}, allVer, nil
}

type runRead struct {
	path, code, trialID, runID, classification, detail string
	hasTrialID, hasRunID                               bool
	data                                               *BatchRun
	err                                                error
}

func loadBatchHistory(ctx context.Context, batchRoot string, frozen *config.FrozenPlan, opts BatchHistoryOptions, diagMode bool) (*BatchHistoryResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if frozen == nil || frozen.Plan == nil {
		return nil, evidence.NewEvidenceError("invalid_frozen_plan")
	}
	var g errGuard
	resolved := guard(&g, func() (string, error) { return evidence.ResolvePath(batchRoot) })
	batchFile := guard(&g, func() (string, error) { return evidence.LocalFile(resolved, "batch.json") })
	meta := guard(&g, func() (dict, error) { return evidence.ReadJSONObject(batchFile) })
	g.do(func() error { return evidence.ValidateBatchEnvelope(meta, "") })
	runsDir := guard(&g, func() (string, error) { return evidence.LocalFile(resolved, "runs") })
	entries := guard(&g, func() ([]os.DirEntry, error) { return os.ReadDir(runsDir) })
	if g.err != nil {
		return nil, g.err
	}
	planTrials := asMapSlice(frozen.Plan["trials"])
	trialOrder := mapSlice(planTrials, func(t dict) string { return asString(t["trial_id"]) })
	planned := indexMapsBy(planTrials, "trial_id")
	diagnostics := []dict{}
	onError := func(o runRead) error {
		if !diagMode {
			return firstErr(o.err, evidence.NewEvidenceError(o.code))
		}
		reason := firstStr(o.classification, o.code)
		diagnostics = append(diagnostics, dict{
			"reason": pick(rejectionClassifications[reason], reason, ComparisonHistoryIdentityError), "path": o.path,
			"trial_id": pick[any](o.hasTrialID, o.trialID, nil), "run_id": pick[any](o.hasRunID, o.runID, nil),
			"error": errReasonMap(o.err), "detail": strOrNil(firstStr(o.detail, o.code)),
		})
		return nil
	}
	byID, groups, seen, reportedDups := map[string]*BatchRun{}, make(map[string][]*BatchRun, len(planTrials)), map[string]runRead{}, map[string]bool{}
	registerID := func(id runRead) (bool, error) {
		if !id.hasRunID {
			return false, nil
		}
		prev, exists := seen[id.runID]
		if !exists {
			seen[id.runID] = id
			return false, nil
		}
		report := []runRead{id}
		if !reportedDups[id.runID] {
			reportedDups[id.runID], report = true, []runRead{prev, id}
		}
		for _, item := range report {
			rm := dict{"run_id": item.runID}
			setIf(rm, item.hasTrialID, "trial_id", item.trialID)
			if err := onError(rejectedRead(item.path, "batch_run_identity_mismatch", rm, ComparisonDuplicateAttempt, "duplicate_run_id")); err != nil {
				return true, err
			}
		}
		return true, nil
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := filepath.Join(runsDir, e.Name())
		outcome, rErr := readBatchRun(p, frozen.Plan, frozen.Workloads, meta, planned, opts)
		if rErr != nil {
			if ident := failureIdentity(p, frozen.Plan, planned); ident != nil {
				ident.err, outcome = rErr, *ident
				if outcome.classification == ComparisonHistoryIdentityError && rErr.Error() != "" {
					outcome.detail = rErr.Error()
				}
			} else {
				outcome = runRead{path: p, err: rErr}
			}
		} else if outcome.code == "" && outcome.err == nil && outcome.data == nil {
			outcome = runRead{path: p, err: evidence.NewEvidenceError("invalid_run_projection")}
		}
		if outcome.code != "" || outcome.err != nil {
			if _, err := registerID(outcome); err != nil {
				return nil, err
			}
			if err := onError(outcome); err != nil {
				return nil, err
			}
			continue
		}
		rid, tid := asString(outcome.data.Trial.Run["run_id"]), asString(outcome.data.Trial.Run["trial_id"])
		dup, err := registerID(runRead{path: p, runID: rid, trialID: tid, hasRunID: true, hasTrialID: true})
		if err != nil {
			return nil, err
		}
		if !dup {
			byID[rid], groups[tid] = outcome.data, append(groups[tid], outcome.data)
		}
	}
	ordered := []*BatchRun{}
	for _, tid := range trialOrder {
		if group := groups[tid]; len(group) == 0 {
			continue
		} else if groupOrd, code := orderedTrialGroup(tid, group, byID); code == "" {
			ordered = append(ordered, groupOrd...)
		} else if err := onError(runRead{
			path: group[0].Path, code: code, trialID: tid, hasTrialID: true, runID: asString(group[0].Trial.Run["run_id"]), hasRunID: true,
			classification: pick(code == "trial_history_has_multiple_or_missing_roots", ComparisonDuplicateAttempt, ComparisonHistoryIdentityError), detail: code,
		}); err != nil {
			return nil, err
		}
	}
	return &BatchHistoryResult{resolved, meta, ordered, mapSlice(ordered, func(r *BatchRun) *TrialData { return r.Trial }), diagnostics}, nil
}

func rejectedRead(path, code string, run dict, cls, detail string) runRead {
	r := runRead{path: path, code: code, classification: firstStr(cls, code), detail: firstStr(detail, code)}
	r.trialID, r.hasTrialID = asMap(run)["trial_id"].(string)
	r.runID, r.hasRunID = asMap(run)["run_id"].(string)
	return r
}

func identityClassification(run, plan dict, planned map[string]dict) (string, string) {
	if _, ok := planned[asString(run["trial_id"])]; !ok {
		return ComparisonUnplannedTrial, ""
	}
	if !samePlanIdentity(run, plan) {
		return ComparisonRunPlanMismatch, ComparisonRunPlanMismatch
	}
	return "", ""
}

func failureIdentity(path string, plan dict, planned map[string]dict) *runRead {
	var g errGuard
	resolved := guard(&g, func() (string, error) { return evidence.ResolvePath(path) })
	ev := guard(&g, func() (*evidence.TrialEvidence, error) {
		return evidence.LoadTrialEvidence(resolved, evidence.LoadOptions{AllowUnsealed: true, Projection: true})
	})
	if g.err != nil || ev.LayoutVersion() != evidence.LayoutVersionV2 {
		return nil
	}
	run := guard(&g, func() (dict, error) { return ev.Input("run") })
	guard(&g, func() (dict, error) { return ev.Input("selection") })
	if g.err != nil || run == nil {
		return nil
	}
	cls, detail := identityClassification(run, plan, planned)
	cls = firstStr(cls, ComparisonHistoryIdentityError)
	return ptr(rejectedRead(path, cls, run, cls, detail))
}

func readBatchRun(path string, plan dict, loaded map[string]*config.LoadedConfig, meta dict, planned map[string]dict, opts BatchHistoryOptions) (runRead, error) {
	if !isRegularDirNoSymlink(path) {
		return rejectedRead(path, "unexpected_batch_entry", nil, "", ""), nil
	}
	td, err := pick(opts.FullVerification, func() (*TrialData, error) { return ReadTrial(path, ReadTrialOptions{AllowUnsealed: true}) }, func() (*TrialData, error) { return readTrialLight(path, false) })()
	if err != nil {
		return runRead{}, err
	}
	if !validRunAndSelection(td.Run, td.Selection) {
		return runRead{}, evidence.NewEvidenceError("invalid_trial_input")
	}
	run := td.Run
	reject := func(code string) (runRead, error) { return rejectedRead(path, code, run, "", ""), nil }
	if code := firstCond(
		condTag{meta["plan_sha256"] != plan["plan_sha256"], "batch_plan_identity_mismatch"},
		condTag{!samePlanIdentity(run, plan) || planned[asString(run["trial_id"])] == nil, "batch_run_identity_mismatch"},
		condTag{asBool(run["diagnostic"]) != asBool(meta["diagnostic"]), "batch_diagnostic_mode_changed"},
	); code != "" {
		cls, det := identityClassification(run, plan, planned)
		return rejectedRead(path, code, run, cls, det), nil
	}
	ev := td.Evidence
	if ev == nil || !opts.FullVerification {
		if ev, err = evidence.LoadTrialEvidence(path, evidence.LoadOptions{AllowUnsealed: true, Projection: true}); err != nil {
			return runRead{}, err
		}
	}
	binding, err := ev.Observation("service_binding", "prepare", "")
	if err != nil {
		return runRead{}, err
	}
	sealed := false
	if binding != nil {
		if !deepEqualJSON(binding["effective_endpoint"], td.Config["endpoint"]) {
			return reject("service_binding_differs_from_execution")
		}
		ref, err := ev.ObservationRef("service_binding", "prepare", "")
		if err != nil {
			return runRead{}, err
		}
		if ev.Manifest() != nil {
			if ref == nil || asMap(ev.Manifest()["files"])[asString(ref["path"])] == nil {
				return reject("service_binding_not_sealed")
			}
			if err := evidence.VerifyReference(path, ref, pick[*evidence.TrialEvidence](opts.FullVerification && !ev.Projection(), ev, nil)); err != nil {
				return runRead{}, err
			}
			sealed = true
		}
	} else if intOf(asMap(td.Summary["counts"])["executed"]) != 0 || ev.Manifest() != nil {
		return reject("service_binding_missing")
	}
	base := loaded[asString(planned[asString(run["trial_id"])]["workload_id"])]
	if base == nil || !deepEqualJSON(ImmutableConfig(td.Config), ImmutableConfig(base.Config)) || !deepEqualJSON(td.Bundle, base.Bundle) {
		return reject("batch_frozen_inputs_changed")
	}
	rec := &BatchRun{Path: path, Trial: td}
	if opts.RetainBinding {
		rec.ServiceBinding, rec.ServiceBindingSealed = pick[dict](sealed, binding, nil), sealed
	}
	return runRead{path: path, data: rec}, nil
}

func orderedTrialGroup(tid string, group []*BatchRun, byID map[string]*BatchRun) ([]*BatchRun, string) {
	roots := filterSlice(group, func(d *BatchRun) bool { return asString(d.Trial.Run["relation"]) != "resume" })
	if len(roots) != 1 {
		return nil, "trial_history_has_multiple_or_missing_roots"
	}
	ordered, visited, cur := make([]*BatchRun, 0, len(group)), map[string]bool{}, roots[0]
	for cur != nil {
		rid := asString(cur.Trial.Run["run_id"])
		if visited[rid] {
			return nil, "cyclic_resume_history"
		}
		visited[rid] = true
		if parID := cur.Trial.Run["parent_run_id"]; parID != nil {
			parent := byID[asString(parID)]
			if parent == nil || !parent.Trial.HasEventsSHA256 || asString(cur.Trial.Selection["parent_events_sha256"]) != parent.Trial.EventsSHA256 {
				return nil, "parent_events_changed_or_missing"
			}
			if expected, _ := ResumeSelection(parent.Trial); asString(cur.Trial.Run["relation"]) == "resume" &&
				(asString(parent.Trial.Run["trial_id"]) != tid || !slices.Equal(stringSlice(cur.Trial.Selection["case_ids"]), expected)) {
				return nil, "resume_replaces_attempted_cases"
			}
		}
		children := filterSlice(group, func(d *BatchRun) bool {
			return d.Trial.Run["parent_run_id"] != nil && asString(d.Trial.Run["parent_run_id"]) == rid
		})
		if len(children) > 1 {
			return nil, "branched_resume_history"
		}
		ordered, cur = append(ordered, cur), nil
		if len(children) == 1 {
			cur = children[0]
		}
	}
	return pick(len(visited) == len(group), ordered, nil), pick(len(visited) == len(group), "", "disconnected_resume_history")
}

func isRegularDirNoSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

func validRunAndSelection(run, sel dict) bool {
	if validateRunCore(run) != nil || checkSchemaV3(sel, "selection") != nil || !hasExactMapKeys(sel, selectionRequiredKeys...) {
		return false
	}
	for k := range run {
		if !runAllowedKeys.has(k) {
			return false
		}
	}
	em, okEM := run["execution_mode"].(string)
	tv, okTV := run["tool_version"].(string)
	_, okDiag := run["diagnostic"].(bool)
	_, hasRel := run["relation"]
	_, hasPar := run["parent_run_id"]
	resumed, okRes := toAnySlice(run["resumed_case_ids"])
	srcVal, hasSrc := run["tool_source_sha256"]
	implVal, hasImpl := run["implementation_identity"]
	rawIDs, okIDs := toAnySlice(sel["case_ids"])
	return okEM && strIn(em, "single", "experiment") && okTV && tv != "" && okDiag && hasRel && hasPar && okRes &&
		!slices.ContainsFunc(resumed, func(v any) bool { return !isRunIdentifier(v) }) && (run["parent_run_id"] == nil || isRunIdentifier(run["parent_run_id"])) &&
		(hasSrc || hasImpl) && (!hasSrc || IsHex(srcVal, 64)) && (!hasImpl || asMap(implVal) != nil) &&
		isRunIdentifier(sel["run_id"]) && isRunIdentifier(sel["trial_id"]) && IsHex(sel["scorer_sha256"], 64) && IsHex(sel["config_sha256"], 64) && IsHex(sel["bundle_sha256"], 64) &&
		(sel["parent_events_sha256"] == nil || IsHex(sel["parent_events_sha256"], 64)) && okIDs && len(rawIDs) > 0 &&
		!slices.ContainsFunc(rawIDs, func(v any) bool { return !isRunIdentifier(v) }) && !hasDupStrings(stringSlice(rawIDs))
}

func checkSchemaV3(doc dict, kind string) error {
	if sv, ok := strictInt(asMap(doc)["schema_version"]); doc == nil || !ok || sv != SchemaVersion {
		return &ContractError{Field: kind + ".schema_version", Reason: "unsupported schema version; explicit migration required"}
	}
	return nil
}

func validateRunCore(run dict) error {
	if err := checkSchemaV3(run, "run"); err != nil {
		return err
	}
	if !isRunIdentifier(run["run_id"]) || !isRunIdentifier(run["trial_id"]) || !isRunIdentifier(run["experiment_id"]) || !IsHex(run["plan_sha256"], 64) ||
		!validDefVersions(run["definition_versions"]) || !strIn(asString(run["origin"]), "measured", "migrated") || !strIn(asString(run["kind"]), "run", "check") {
		return &ContractError{Field: "run", Reason: "invalid run identity"}
	}
	if rawRel, ok := run["relation"]; ok {
		rel, isStr := rawRel.(string)
		parent, resumed := run["parent_run_id"], stringSlice(run["resumed_case_ids"])
		if !isStr || !runRelations[rel] || (rel != "initial") != (parent != nil) || parent == run["run_id"] || (len(resumed) > 0) != (rel == "resume") || hasDupStrings(resumed) {
			return &ContractError{Field: "run", Reason: "invalid run lineage"}
		}
	}
	return nil
}

func isRunIdentifier(v any) bool { s, ok := v.(string); return ok && runIdentifierRe.MatchString(s) }

func validDefVersions(v any) bool {
	m := asMap(v)
	return len(m) == 3 && !anyEmptyStr(m, "measurement", "scoring", "comparison")
}
