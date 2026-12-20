package analysis

import (
	"slices"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

var (
	nativeLimits     = []string{"native_observation_degraded", "engine_internal_drain_unavailable", "effective_parameters_not_verified", "exact_template_budget_unavailable"}
	projectionFields = []string{"case_id", "execution_state", "category", "quality_state", "score", "t_send_ns", "t_terminal_ns"}
)

func durationProtocol(workload map[string]any) map[string]any {
	if proto := asMap(workload["protocol"]); asString(proto["kind"]) == "duration" {
		return proto
	}
	return nil
}

func reduceTrialEvents(inputs *validatedInputs, events, durEvents []map[string]any, projection bool) (*evidence.ReducedLedger, map[string]any, map[string]any, error) {
	dur := durationProtocol(inputs.workload)
	reduced, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Run: inputs.run, Selection: inputs.selection, Cases: indexCasesByID(inputs.bundle), Duration: dur, Projection: projection,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	if err := evidence.ValidateCapacityStop(asMap(inputs.plan["experiment"]), reduced.Requests, reduced.StopReason); err != nil {
		return nil, nil, nil, err
	}
	var window map[string]any
	if dur != nil {
		if window, err = DurationSummary(dur, stringSlice(inputs.selection["case_ids"]), durEvents, reduced.Requests); err != nil {
			return nil, nil, nil, err
		}
	}
	return reduced, window, dur, nil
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
	_, _ = ev.PreparedRequestIDs()
	for _, name := range []string{"environment.jsonl", "schedule.jsonl", "external-cpu.jsonl"} {
		if _, ok := evidence.HasManifestFile(manifestFiles, name); ok {
			_, _, _ = ev.JSONL(name)
		}
	}
	inputs, err := loadAndValidateInputs(ev.Root(), ev)
	if err != nil {
		return nil, err
	}
	if err := ev.CheckInputErrors(); err != nil {
		return nil, err
	}
	events, eventTails, err := ev.Events()
	if err != nil {
		return nil, err
	}
	samples, sampleTails, err := ev.MemorySamples()
	if err != nil {
		return nil, err
	}
	identityObs, err1 := optionalObservation(ev, "identity", "")
	envStartObs, err2 := optionalObservation(ev, "environment", "start")
	if err1 != nil {
		return nil, err1
	}
	if err2 != nil {
		return nil, err2
	}
	reduced, window, duration, err := reduceTrialEvents(inputs, events, events, false)
	if err != nil {
		return nil, err
	}
	caps, err := evidence.BoundCapabilities(ev.Root(), manifestFiles, ev)
	if err != nil {
		return nil, err
	}
	expectedBodies := map[string]map[string]any{}
	for _, err := range []error{
		evidence.VerifyMessageSnapshotsWithEvents(ev, events),
		evidence.VerifyFixedOutputExecution(ev, inputs.workload, inputs.config, inputs.bundle, events, &caps, expectedBodies),
		evidence.VerifyCacheExecution(ev, inputs.workload, inputs.config, inputs.bundle, events, &caps, expectedBodies),
		ValidateSamples(samples, inputs.run, reduced.ClockID, reduced.ClockID != ""),
	} {
		if err != nil {
			return nil, err
		}
	}
	labVerified, engineObs, err := evidence.VerifyLab(ev, inputs.config, inputs.bundle, events, false)
	if err != nil {
		return nil, err
	}
	engineVerified := caps.Verified()
	for _, req := range reduced.Requests {
		req["engine_build_verified"] = engineVerified
	}
	limits := append(append(append(ev.Limitations(), eventTails...), formatContainerTails(ev.ContainerTails())...), sampleTails...)
	coreSummary := TrialSummary(inputs.run, reduced.Requests, reduced.StopReason, limits, window, duration)
	limits = appendRunLimitations(limits, inputs.run, reduced.StopReason, engineObs)
	if startupObs, sErr := optionalObservation(ev, "startup_parameters", "pre_idle"); sErr == nil && len(startupObs) > 0 {
		if n, ok := strictInt(asMap(startupObs["summary"])["mismatch_count"]); ok && n > 0 {
			limits = append(limits, "startup_parameters_mismatch")
		}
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
	ev *evidence.TrialEvidence, manifestFiles map[string]any, inputs *validatedInputs,
	events, requests []map[string]any, coreSummary map[string]any, limits []string,
	window, duration, engineObs map[string]any, engineVerified, labVerified bool,
) (map[string]any, error) {
	run, cfg, workload, trial := inputs.run, inputs.config, inputs.workload, inputs.trial
	exp, wid, selected := asMap(inputs.plan["experiment"]), asString(trial["workload_id"]), stringSlice(inputs.selection["case_ids"])
	counts, complete, casesMap := asMap(coreSummary["counts"]), asString(coreSummary["completeness"]) == "complete", indexCasesByID(inputs.bundle)
	completedCnt, _ := strictInt(counts["completed"])
	validCnt, _ := strictInt(counts["valid_executed"])
	orderedCases := make([]map[string]any, len(selected))
	for i, cid := range selected {
		orderedCases[i] = casesMap[cid]
	}
	qualityDoc := map[string]any{"status": "repeated_probe_observations_only", "independent_cases": len(selected)}
	if duration == nil {
		var err error
		if qualityDoc, err = SummarizeQuality(orderedCases, requests, complete); err != nil {
			return nil, err
		}
	}
	summary := map[string]any{
		"schema_version": SchemaVersion, "run_id": run["run_id"], "trial_id": run["trial_id"],
		"experiment_id": run["experiment_id"], "protocol_kind": asMap(workload["protocol"])["kind"],
		"execution_parameters": map[string]any{
			"request_timeout_seconds": normalizeScalar(asMap(cfg["execution"])["timeout_seconds"]),
			"output_budget_tokens":    normalizeScalar(asMap(cfg["generation"])["max_tokens"]),
		},
		"completion_rate": Rate(int(completedCnt), int(validCnt), len(requests)-int(validCnt), ""),
		"quality":         qualityDoc, "performance": SummarizePerformance(requests), "limitations": dedupeStrings(limits),
	}
	for k, v := range coreSummary {
		summary[k] = v
	}
	if len(engineObs) > 0 {
		summary["engine_observation"] = engineObs
	}
	if window != nil {
		summary["duration"] = window
	}
	baseRefs, err := buildBaseEvidenceRefs(ev, engineVerified)
	if err != nil {
		return nil, err
	}
	obs, err := BuildObservations(run, wid, orderedCases, requests, baseRefs, complete, duration != nil)
	if err != nil {
		return nil, err
	}
	tpObs, err := ThroughputObservations(ThroughputInput{Run: run, WorkloadID: wid, Evidence: baseRefs, Complete: complete, Thresholds: asMap(exp["goodput_thresholds"])}, requests)
	if err != nil {
		return nil, err
	}
	biObs, err := optionalObservation(ev, "block_intervals_summary", "finalizing")
	if err != nil {
		return nil, err
	}
	itlObs, err := InterTokenObservations(run, wid, requests, baseRefs, complete, biObs)
	if err != nil {
		return nil, err
	}
	summary["metric_observations"] = append(append(obs, tpObs...), itlObs...)

	templateSource := TokenSource
	if labVerified {
		templateSource = "/lab/v1/token-budget"
	} else if len(engineObs) > 0 && asString(engineObs["mode"]) == "native" {
		templateSource = "not_observed:native"
	}
	tokenCounts := map[string]map[string]any{}
	tokenName, budgets, err := evidence.ReadTokenBudgets(ev, cfg, selected, asString(run["kind"]))
	if err != nil {
		return nil, err
	}
	if (engineVerified || labVerified) && tokenName != "" && asString(run["kind"]) == "run" {
		outBudget, _ := strictInt(workload["output_budget_tokens"])
		if tokenCounts, err = BindTokenCounts(selected, budgets, outBudget, templateSource); err != nil {
			return nil, err
		}
	}
	targetCheck := CheckInputTarget(workload, selected, tokenCounts)
	summary["input_target_check"] = targetCheck
	if engineVerified || labVerified {
		if sealed, sErr := evidence.ObservationSealed(ev, "input_target_check", "", "", manifestFiles); sErr != nil {
			return nil, sErr
		} else if sealed {
			if recorded, oErr := ev.Observation("input_target_check", "", ""); oErr != nil {
				return nil, oErr
			} else if !deepEqualJSON(recorded, targetCheck) {
				return nil, evidence.NewEvidenceError("input_target_check_recomputation_mismatch")
			}
		}
	}
	mcInput, err := buildMeasurementContextInput(ev, manifestFiles, cfg, requests, asMap(exp["performance_environment"]))
	if err != nil {
		return nil, err
	}
	if summary["measurement_context"], err = MeasurementContext(mcInput); err != nil {
		return nil, err
	}
	if _, hasCache := workload["cache_protocol"]; hasCache {
		summary["cache_observations"] = CacheSeries(events, cfg, requests, engineVerified)
	}
	return summary, nil
}

func buildBaseEvidenceRefs(ev *evidence.TrialEvidence, engineVerified bool) ([]map[string]any, error) {
	refs := []map[string]any{}
	if exists, err := ev.Exists("events.jsonl"); err != nil {
		return nil, err
	} else if exists {
		ref, err := ev.LogRef("events.jsonl")
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	for _, kind := range []string{"run", "plan", "selection", "bundle", "config"} {
		ref, err := ev.InputDocumentRef(kind)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	if engineVerified {
		ref, err := ev.ObservationRef("service_properties", "", "")
		if err != nil {
			return nil, err
		}
		if ref != nil {
			refs = append(refs, ref)
		}
	}
	return refs, nil
}

func buildMeasurementContextInput(ev *evidence.TrialEvidence, manifestFiles, cfg map[string]any, requests []map[string]any, perfPolicy map[string]any) (MeasurementContextInput, error) {
	var loadErr error
	loadSnap := func(stage string) SealedArtifact {
		if loadErr != nil {
			return SealedArtifact{}
		}
		sealed, err := evidence.ObservationSealed(ev, "environment", stage, "", manifestFiles)
		if err != nil || !sealed {
			loadErr = err
			return SealedArtifact{}
		}
		snap, err := ev.Observation("environment", stage, "")
		if err != nil {
			loadErr = err
			return SealedArtifact{}
		}
		ref, err := ev.ObservationRef("environment", stage, "")
		loadErr = err
		return SealedArtifact{Sealed: true, InvalidSnapshot: snap == nil, Snapshot: snap, EvidenceRef: ref}
	}
	loadLog := func(name string) SealedArtifact {
		if loadErr != nil {
			return SealedArtifact{}
		}
		if _, ok := evidence.HasManifestFile(manifestFiles, name); !ok {
			return SealedArtifact{}
		}
		recs, trunc, err := ev.CheckedJSONL(name)
		if err != nil {
			loadErr = err
			return SealedArtifact{}
		}
		ref, err := ev.LogRef(name)
		loadErr = err
		return SealedArtifact{Sealed: true, Records: recs, TruncationIssues: trunc, EvidenceRef: ref}
	}
	return MeasurementContextInput{
		Start: loadSnap("start"), End: loadSnap("end"),
		EnvironmentLog: loadLog("environment.jsonl"), ScheduleLog: loadLog("schedule.jsonl"), ExternalCPULog: loadLog("external-cpu.jsonl"),
		Config: cfg, Requests: requests, PerformancePolicy: perfPolicy,
	}, loadErr
}

func optionalObservation(ev *evidence.TrialEvidence, kind, stage string) (map[string]any, error) {
	obs, err := ev.Observation(kind, stage, "")
	if err != nil {
		if evidence.IsEvidenceCode(err, "original_evidence_unsealed") {
			return map[string]any{}, nil
		}
		return nil, err
	}
	return nonNilMap(obs), nil
}

func appendRunLimitations(limits []string, run map[string]any, stopped string, engineObs map[string]any) []string {
	for cond, tag := range map[bool]string{
		asString(run["kind"]) == "check":      "check_only_no_formal_cases",
		asString(run["relation"]) == "resume": "resume_is_partial_observation_not_complete_trial",
		asBool(run["diagnostic"]):             "diagnostic_run_not_formal",
		stopped != "plan_finished":            "run_not_finalized",
	} {
		if cond {
			limits = append(limits, tag)
		}
	}
	if len(engineObs) > 0 && asString(engineObs["mode"]) == "native" {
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
	counts := map[string]any{
		"planned": len(requests), "executed": len(requests) - raw["not_executed"], "valid_executed": validExec,
		"budget_exhausted": be, "budget_exhausted_completed": beComp, "budget_exhausted_other_diagnostic": beOther,
	}
	for _, s := range ExecutionStates {
		counts[s] = raw[s]
	}
	hasTrunc, hasManifestMissing := false, false
	for _, item := range limits {
		hasTrunc, hasManifestMissing = hasTrunc || strings.Contains(item, "truncated"), hasManifestMissing || strings.Contains(item, "manifest_missing")
	}
	scopeOK := stopped == "plan_finished" && validExec == len(requests) && !hasTrunc &&
		(window == nil || (asBool(window["window_completed"]) && asBool(window["probe_coverage_complete"])))
	if window != nil {
		counts["planned"], counts["request_limit"] = nil, normalizeScalar(asMap(duration)["max_requests"])
	}
	evidenceOK := !hasTrunc && !hasManifestMissing
	complete := scopeOK && evidenceOK && asString(run["relation"]) != "resume" && !asBool(run["diagnostic"]) && asString(run["kind"]) == "run" &&
		!slices.ContainsFunc(requests, func(r map[string]any) bool {
			qs := asString(r["quality_state"])
			return qs != "pass" && qs != "fail" && qs != "not_applicable"
		})
	stopReason, comp := stopped, "incomplete"
	if stopReason == "" {
		stopReason = "run_stop_record_missing"
	}
	if complete {
		comp = "complete"
	}
	out := map[string]any{"stop_reason": stopReason, "counts": counts, "completeness": comp, "scope_complete": scopeOK, "evidence_complete": evidenceOK}
	if window != nil {
		out["duration"] = window
	}
	return out
}

func ReadUnsealedTrial(root string) (*TrialData, error) { return readTrialLight(root, true) }

func readTrialLight(root string, unsealedMode bool) (*TrialData, error) {
	ev, err := evidence.LoadTrialEvidence(root, evidence.LoadOptions{AllowUnsealed: true, Projection: true})
	if err != nil {
		return nil, err
	}
	inputs, err := loadAndValidateInputs(ev.Root(), ev)
	if err != nil {
		return nil, err
	}
	if !unsealedMode && evidence.IsLocalConfig(inputs.config) {
		return ReadTrial(ev.Root(), ReadTrialOptions{AllowUnsealed: true})
	}
	if err := ev.CheckInputErrors(); err != nil {
		return nil, err
	}
	if unsealedMode && ev.LayoutVersion() == evidence.LayoutVersionV2 {
		if _, err := ev.AllObservations(); err != nil {
			return nil, err
		}
		if _, err := ev.PreparedRequestIDs(); err != nil {
			return nil, err
		}
	}
	var events []map[string]any
	var tails, memTails []string
	if exists, eErr := ev.Exists("events.jsonl"); eErr != nil {
		return nil, eErr
	} else if !unsealedMode || exists {
		if events, tails, err = ev.CheckedJSONL("events.jsonl"); err != nil {
			return nil, err
		}
	}
	retained := make([]map[string]any, 0, len(events))
	for _, e := range events {
		if evidence.ProjectionEvents[asString(e["event_type"])] {
			retained = append(retained, e)
		}
	}
	reduced, window, duration, err := reduceTrialEvents(inputs, events, retained, true)
	if err != nil {
		return nil, err
	}
	if exists, eErr := ev.Exists("memory.jsonl"); eErr != nil {
		return nil, eErr
	} else if exists {
		if samples, mt, sErr := ev.CheckedJSONL("memory.jsonl"); sErr != nil {
			return nil, sErr
		} else {
			memTails, err = mt, ValidateSamples(samples, inputs.run, reduced.ClockID, reduced.ClockID != "")
		}
	} else if !unsealedMode {
		err = evidence.NewEvidenceError("corrupt_jsonl_evidence")
	}
	if err != nil {
		return nil, err
	}
	limits := append(append(ev.Limitations(), tails...), memTails...)
	if unsealedMode {
		limits = append(limits, formatContainerTails(ev.ContainerTails())...)
	}
	projReqs := make([]map[string]any, len(reduced.Requests))
	for i, row := range reduced.Requests {
		m := make(map[string]any, len(projectionFields))
		for _, k := range projectionFields {
			if v, ok := row[k]; ok {
				m[k] = v
			}
		}
		projReqs[i] = m
	}
	td := &TrialData{
		Root: ev.Root(), Run: inputs.run, Plan: inputs.plan, Selection: inputs.selection,
		Config: inputs.config, Bundle: inputs.bundle, Requests: projReqs,
		Summary:  TrialSummary(inputs.run, reduced.Requests, reduced.StopReason, limits, window, duration),
		Evidence: ev, Manifest: ev.Manifest(), ManifestSealed: ev.Manifest() != nil,
	}
	if !unsealedMode {
		_, engineObs, err := evidence.VerifyLab(ev, inputs.config, inputs.bundle, retained, true)
		if err != nil {
			return nil, err
		}
		_, sealedEvents := evidence.HasManifestFile(asMap(asMap(ev.Manifest())["files"]), "events.jsonl")
		td.EventsSHA256, td.HasEventsSHA256 = ev.LogSHA256("events.jsonl")
		td.ServiceDrain = evidence.ServiceDrain(retained, sealedEvents, len(tails) > 0, engineObs)
	}
	return td, nil
}

func ResumeSelection(parent *TrialData) ([]string, error) {
	var selected []string
	if parent != nil {
		for _, r := range parent.Requests {
			if asString(r["execution_state"]) == "not_executed" {
				selected = append(selected, asString(r["case_id"]))
			}
		}
	}
	if len(selected) == 0 {
		return nil, evidence.NewEvidenceError("no_unexecuted_cases_to_resume")
	}
	return selected, nil
}

func PlanProgress(plan map[string]any, trials []*TrialData) ([]map[string]any, error) {
	planTrials := asMapSlice(plan["trials"])
	byTrial, order := make(map[string][]map[string]any, len(planTrials)), make([]string, len(planTrials))
	for i, t := range planTrials {
		tid := asString(t["trial_id"])
		byTrial[tid], order[i] = []map[string]any{}, tid
	}
	seen := map[string]bool{}
	for _, td := range trials {
		rid, tid := asString(td.Run["run_id"]), asString(td.Run["trial_id"])
		if _, ok := byTrial[tid]; seen[rid] || td.Run["plan_sha256"] != plan["plan_sha256"] || !ok {
			return nil, evidence.NewEvidenceError("invalid_plan_run_history")
		}
		seen[rid] = true
		byTrial[tid] = append(byTrial[tid], map[string]any{"run_id": rid, "relation": td.Run["relation"], "completeness": td.Summary["completeness"], "counts": td.Summary["counts"]})
	}
	out := make([]map[string]any, len(order))
	for i, tid := range order {
		runs, status := byTrial[tid], "not_started"
		if len(runs) > 0 {
			status = "incomplete"
			if slices.ContainsFunc(runs, func(r map[string]any) bool { return asString(r["completeness"]) == "complete" }) {
				status = "complete"
			}
		}
		out[i] = map[string]any{"trial_id": tid, "runs": runs, "status": status}
	}
	return out, nil
}

func indexCasesByID(bundle map[string]any) map[string]map[string]any {
	cases := asMapSlice(bundle["cases"])
	out := make(map[string]map[string]any, len(cases))
	for _, c := range cases {
		out[asString(c["case_id"])] = c
	}
	return out
}

func formatContainerTails(tails map[string][]string) []string {
	if len(tails) == 0 {
		return nil
	}
	order, extra := []string{"observations.jsonl", "request-bodies.jsonl"}, []string{}
	for k := range tails {
		if !slices.Contains(order, k) {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	var out []string
	for _, name := range append(order, extra...) {
		for _, tail := range tails[name] {
			out = append(out, name+":"+tail)
		}
	}
	return out
}
