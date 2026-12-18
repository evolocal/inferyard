package analysis

import (
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

// ReadTrial performs full offline reduction and verification of a single trial directory,
// matching cli/src/inferyard/analysis/ledger.py:read_trial.
func ReadTrial(root string, opts ReadTrialOptions) (*TrialData, error) {
	if opts.Projection {
		if !opts.AllowUnsealed {
			if _, err := evidence.LoadTrialEvidence(root, evidence.LoadOptions{AllowUnsealed: false, Projection: true}); err != nil {
				return nil, err
			}
		}
		return ReadRunProjection(root)
	}
	ev, err := evidence.LoadTrialEvidence(root, evidence.LoadOptions{AllowUnsealed: opts.AllowUnsealed})
	if err != nil {
		return nil, err
	}
	manifestFiles := asMap(asMap(ev.Manifest())["files"])
	preloadEvidence(ev, manifestFiles)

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

	var firstEventUTC any
	if len(events) > 0 {
		firstEventUTC = events[0]["utc"]
	}
	identityObs, err := optionalObservation(ev, "identity", "")
	if err != nil {
		return nil, err
	}
	envStartObs, err := optionalObservation(ev, "environment", "start")
	if err != nil {
		return nil, err
	}

	casesMap := indexCasesByID(inputs.bundle)
	var duration map[string]any
	if proto := asMap(inputs.workload["protocol"]); asString(proto["kind"]) == "duration" {
		duration = proto
	}
	reduced, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Run: inputs.run, Selection: inputs.selection, Cases: casesMap, Duration: duration,
	})
	if err != nil {
		return nil, err
	}
	if err := evidence.VerifyMessageSnapshotsWithEvents(ev, events); err != nil {
		return nil, err
	}
	caps, err := evidence.BoundCapabilities(ev.Root(), manifestFiles, ev)
	if err != nil {
		return nil, err
	}
	expectedBodies := map[string]map[string]any{}
	if err := evidence.VerifyFixedOutputExecution(ev, inputs.workload, inputs.config, inputs.bundle, events, &caps, expectedBodies); err != nil {
		return nil, err
	}
	if err := evidence.VerifyCacheExecution(ev, inputs.workload, inputs.config, inputs.bundle, events, &caps, expectedBodies); err != nil {
		return nil, err
	}
	labVerified, engineObs, err := evidence.VerifyLab(ev, inputs.config, inputs.bundle, events, false)
	if err != nil {
		return nil, err
	}
	_, sealedEvents := evidence.HasManifestFile(manifestFiles, "events.jsonl")
	drain := evidence.ServiceDrain(events, sealedEvents, len(eventTails) > 0, engineObs)
	if err := evidence.ValidateCapacityStop(asMap(inputs.plan["experiment"]), reduced.Requests, reduced.StopReason); err != nil {
		return nil, err
	}

	selected := stringSlice(inputs.selection["case_ids"])
	var window map[string]any
	if duration != nil {
		window, err = DurationSummary(duration, selected, events, reduced.Requests)
		if err != nil {
			return nil, err
		}
	}
	engineVerified := caps.Verified()
	for _, req := range reduced.Requests {
		req["engine_build_verified"] = engineVerified
	}

	limits := append(ev.Limitations(), eventTails...)
	limits = append(limits, formatContainerTails(ev.ContainerTails())...)
	limits = append(limits, sampleTails...)
	if err := ValidateSamples(samples, inputs.run, reduced.ClockID, reduced.ClockID != ""); err != nil {
		return nil, err
	}
	coreSummary := TrialSummary(inputs.run, reduced.Requests, reduced.StopReason, limits, window, duration)
	limits = appendRunLimitations(limits, inputs.run, reduced.StopReason, engineObs)
	if startupObs, sErr := optionalObservation(ev, "startup_parameters", "pre_idle"); sErr == nil && len(startupObs) > 0 {
		if n, ok := strictInt(asMap(startupObs["summary"])["mismatch_count"]); ok && n > 0 {
			limits = append(limits, "startup_parameters_mismatch")
		}
	}

	summary, err := buildTrialSummaryDoc(trialSummaryParams{
		ev: ev, manifestFiles: manifestFiles, inputs: inputs, selected: selected,
		casesMap: casesMap, events: events, requests: reduced.Requests, samples: samples,
		coreSummary: coreSummary, limits: limits, window: window, duration: duration,
		engineObs: engineObs, engineVerified: engineVerified, labVerified: labVerified,
	})
	if err != nil {
		return nil, err
	}
	if _, err := canonicaljson.MarshalCompact(summary); err != nil {
		return nil, evidence.NewEvidenceError("invalid_summary_document")
	}

	var resCollector map[string]any
	hasCollector := false
	if _, hasRC := asMap(inputs.plan["experiment"])["resource_comparison"]; hasRC {
		if sealed, sErr := evidence.ObservationSealed(ev, "collector", "", "", manifestFiles); sErr != nil {
			return nil, sErr
		} else if sealed {
			resCollector, err = ev.Observation("collector", "", "")
			if err != nil {
				return nil, err
			}
			hasCollector = true
		}
	}
	manifestSHA, hasManifestSHA := ev.Reads().Hashes()["manifest.json"]
	eventsSHA, hasEventsSHA := ev.LogSHA256("events.jsonl")
	return &TrialData{
		Root:                 ev.Root(),
		Run:                  inputs.run,
		Plan:                 inputs.plan,
		Selection:            inputs.selection,
		Config:               inputs.config,
		Bundle:               inputs.bundle,
		ResourceCollector:    resCollector,
		HasResourceCollector: hasCollector,
		Requests:             reduced.Requests,
		Samples:              samples,
		Summary:              summary,
		EventsSHA256:         eventsSHA,
		HasEventsSHA256:      hasEventsSHA,
		Evidence:             ev,
		Manifest:             ev.Manifest(),
		ManifestSHA256:       manifestSHA,
		HasManifestSHA256:    hasManifestSHA,
		ManifestSealed:       ev.Manifest() != nil,
		FirstEventUTC:        firstEventUTC,
		Identity:             identityObs,
		EnvironmentStart:     envStartObs,
		ServiceDrain:         drain,
	}, nil
}

type trialSummaryParams struct {
	ev             *evidence.TrialEvidence
	manifestFiles  map[string]any
	inputs         *validatedInputs
	selected       []string
	casesMap       map[string]map[string]any
	events         []map[string]any
	requests       []map[string]any
	samples        []map[string]any
	coreSummary    map[string]any
	limits         []string
	window         map[string]any
	duration       map[string]any
	engineObs      map[string]any
	engineVerified bool
	labVerified    bool
}

func buildTrialSummaryDoc(p trialSummaryParams) (map[string]any, error) {
	run, config, workload, trial := p.inputs.run, p.inputs.config, p.inputs.workload, p.inputs.trial
	exp := asMap(p.inputs.plan["experiment"])
	wid := asString(trial["workload_id"])
	counts := asMap(p.coreSummary["counts"])
	complete := asString(p.coreSummary["completeness"]) == "complete"
	completedCnt, _ := strictInt(counts["completed"])
	validCnt, _ := strictInt(counts["valid_executed"])

	orderedCases := make([]map[string]any, len(p.selected))
	for i, cid := range p.selected {
		orderedCases[i] = p.casesMap[cid]
	}
	var qualityDoc map[string]any
	if p.duration != nil {
		qualityDoc = map[string]any{
			"status":            "repeated_probe_observations_only",
			"independent_cases": len(p.selected),
		}
	} else {
		var err error
		qualityDoc, err = SummarizeQuality(orderedCases, p.requests, complete)
		if err != nil {
			return nil, err
		}
	}

	summary := map[string]any{
		"schema_version": SchemaVersion,
		"run_id":         run["run_id"],
		"trial_id":       run["trial_id"],
		"experiment_id":  run["experiment_id"],
		"protocol_kind":  asMap(workload["protocol"])["kind"],
		"execution_parameters": map[string]any{
			"request_timeout_seconds": normalizeScalar(asMap(config["execution"])["timeout_seconds"]),
			"output_budget_tokens":    normalizeScalar(asMap(config["generation"])["max_tokens"]),
		},
		"completion_rate": Rate(int(completedCnt), int(validCnt), len(p.requests)-int(validCnt), ""),
		"quality":         qualityDoc,
		"performance":     SummarizePerformance(p.requests),
		"limitations":     dedupeStrings(p.limits),
	}
	for k, v := range p.coreSummary {
		summary[k] = v
	}
	if len(p.engineObs) > 0 {
		summary["engine_observation"] = p.engineObs
	}

	baseRefs, err := buildBaseEvidenceRefs(p.ev, p.engineVerified)
	if err != nil {
		return nil, err
	}
	obs, err := BuildObservations(run, wid, orderedCases, p.requests, baseRefs, complete, p.duration != nil)
	if err != nil {
		return nil, err
	}
	allCases := asMapSlice(p.inputs.bundle["cases"])
	obObs, err := OutputBudgetObservations(run, workload, allCases, p.requests, baseRefs, complete)
	if err != nil {
		return nil, err
	}
	obs = append(obs, obObs...)
	if p.window != nil {
		summary["duration"] = p.window
		driftObs, err := LatencyDriftObservations(run, wid, p.window, p.casesMap, baseRefs, complete)
		if err != nil {
			return nil, err
		}
		obs = append(obs, driftObs...)
	}

	resRefs, err := buildResourceEvidenceRefs(p.ev, p.manifestFiles, baseRefs)
	if err != nil {
		return nil, err
	}
	resSummary, resObs, err := BuildResourceObservations(run, wid, p.requests, p.samples, config, resRefs, complete)
	if err != nil {
		return nil, err
	}
	summary["resources"] = resSummary
	obs = append(obs, resObs...)

	if p.duration != nil {
		idleSummary, idleObs, err := IdleRSSObservations(run, wid, p.selected, p.requests, p.samples, p.events, config, resRefs, complete)
		if err != nil {
			return nil, err
		}
		summary["idle_rss"] = idleSummary
		obs = append(obs, idleObs...)
	}

	tpObs, err := ThroughputObservations(ThroughputInput{
		Run: run, WorkloadID: wid, Evidence: baseRefs, Complete: complete,
		Thresholds: asMap(exp["goodput_thresholds"]),
	}, p.requests)
	if err != nil {
		return nil, err
	}
	obs = append(obs, tpObs...)

	blockIntervalsObs, err := optionalObservation(p.ev, "block_intervals_summary", "finalizing")
	if err != nil {
		return nil, err
	}
	itlObs, err := InterTokenObservations(run, wid, p.requests, baseRefs, complete, blockIntervalsObs)
	if err != nil {
		return nil, err
	}
	obs = append(obs, itlObs...)

	if err := attachTokenAndPositionMetrics(&p, summary, baseRefs, resObs, &obs, complete); err != nil {
		return nil, err
	}
	summary["metric_observations"] = obs

	mcInput, err := buildMeasurementContextInput(p.ev, p.manifestFiles, config, p.requests, asMap(exp["performance_environment"]))
	if err != nil {
		return nil, err
	}
	mc, err := MeasurementContext(mcInput)
	if err != nil {
		return nil, err
	}
	summary["measurement_context"] = mc

	if _, hasCache := workload["cache_protocol"]; hasCache {
		summary["cache_observations"] = CacheSeries(p.events, config, p.requests, p.engineVerified)
	}
	return summary, nil
}

func attachTokenAndPositionMetrics(
	p *trialSummaryParams,
	summary map[string]any,
	baseRefs, resObs []map[string]any,
	obs *[]map[string]any,
	complete bool,
) error {
	run, config, workload := p.inputs.run, p.inputs.config, p.inputs.workload
	templateSource := TokenSource
	if p.labVerified {
		templateSource = "/lab/v1/token-budget"
	} else if len(p.engineObs) > 0 && asString(p.engineObs["mode"]) == "native" {
		templateSource = "not_observed:native"
	}
	tokenCounts := map[string]map[string]any{}
	tokenRefs := append([]map[string]any(nil), baseRefs...)
	tokenName, budgets, err := evidence.ReadTokenBudgets(p.ev, config, p.selected, asString(run["kind"]))
	if err != nil {
		return err
	}
	if (p.engineVerified || p.labVerified) && tokenName != "" {
		if asString(run["kind"]) == "run" {
			outBudget, _ := strictInt(workload["output_budget_tokens"])
			tokenCounts, err = BindTokenCounts(p.selected, budgets, outBudget, templateSource)
			if err != nil {
				return err
			}
		}
		tbRef, err := p.ev.ObservationRef("token_budgets", "", "")
		if err != nil {
			return err
		}
		if tbRef != nil {
			tokenRefs = append(tokenRefs, tbRef)
		}
	}
	targetCheck := CheckInputTarget(workload, p.selected, tokenCounts)
	summary["input_target_check"] = targetCheck
	if p.engineVerified || p.labVerified {
		if sealed, sErr := evidence.ObservationSealed(p.ev, "input_target_check", "", "", p.manifestFiles); sErr != nil {
			return sErr
		} else if sealed {
			recorded, oErr := p.ev.Observation("input_target_check", "", "")
			if oErr != nil {
				return oErr
			}
			if !deepEqualJSON(recorded, targetCheck) {
				return evidence.NewEvidenceError("input_target_check_recomputation_mismatch")
			}
		}
	}
	inLengths, lenObs, err := InputLengthSummary(run, workload, p.requests, tokenCounts, tokenRefs, complete, resObs, templateSource)
	if err != nil {
		return err
	}
	summary["input_lengths"] = inLengths
	*obs = append(*obs, lenObs...)

	positions, posObs, err := PositionSummary(run, workload, p.requests, tokenCounts, tokenRefs, complete)
	if err != nil {
		return err
	}
	if positions != nil {
		summary["positions"] = positions
		*obs = append(*obs, posObs...)
	}
	return nil
}
