package analysis

import "inferyard/internal/evidence"

var nativeLimits = []string{
	"native_observation_degraded",
	"engine_internal_drain_unavailable",
	"effective_parameters_not_verified",
	"exact_template_budget_unavailable",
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

func buildResourceEvidenceRefs(ev *evidence.TrialEvidence, manifestFiles map[string]any, base []map[string]any) ([]map[string]any, error) {
	refs := append([]map[string]any(nil), base...)
	if exists, err := ev.Exists("memory.jsonl"); err != nil {
		return nil, err
	} else if exists {
		ref, err := ev.LogRef("memory.jsonl")
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	if sealed, err := evidence.ObservationSealed(ev, "collector", "", "", manifestFiles); err != nil {
		return nil, err
	} else if sealed {
		ref, err := ev.ObservationRef("collector", "", "")
		if err != nil {
			return nil, err
		}
		if ref != nil {
			refs = append(refs, ref)
		}
	}
	return refs, nil
}

func buildMeasurementContextInput(
	ev *evidence.TrialEvidence,
	manifestFiles map[string]any,
	config map[string]any,
	requests []map[string]any,
	perfPolicy map[string]any,
) (MeasurementContextInput, error) {
	loadEnvSnap := func(stage string) (SealedArtifact, error) {
		sealed, err := evidence.ObservationSealed(ev, "environment", stage, "", manifestFiles)
		if err != nil {
			return SealedArtifact{}, err
		}
		if !sealed {
			return SealedArtifact{}, nil
		}
		snap, err := ev.Observation("environment", stage, "")
		if err != nil {
			return SealedArtifact{}, err
		}
		ref, err := ev.ObservationRef("environment", stage, "")
		if err != nil {
			return SealedArtifact{}, err
		}
		return SealedArtifact{
			Sealed:          true,
			InvalidSnapshot: snap == nil,
			Snapshot:        snap,
			EvidenceRef:     ref,
		}, nil
	}
	loadLog := func(name string) (SealedArtifact, error) {
		if _, ok := evidence.HasManifestFile(manifestFiles, name); !ok {
			return SealedArtifact{}, nil
		}
		recs, trunc, err := ev.CheckedJSONL(name)
		if err != nil {
			return SealedArtifact{}, err
		}
		ref, err := ev.LogRef(name)
		if err != nil {
			return SealedArtifact{}, err
		}
		return SealedArtifact{
			Sealed:           true,
			Records:          recs,
			TruncationIssues: trunc,
			EvidenceRef:      ref,
		}, nil
	}
	startArt, err := loadEnvSnap("start")
	if err != nil {
		return MeasurementContextInput{}, err
	}
	endArt, err := loadEnvSnap("end")
	if err != nil {
		return MeasurementContextInput{}, err
	}
	envLog, err := loadLog("environment.jsonl")
	if err != nil {
		return MeasurementContextInput{}, err
	}
	schedLog, err := loadLog("schedule.jsonl")
	if err != nil {
		return MeasurementContextInput{}, err
	}
	extLog, err := loadLog("external-cpu.jsonl")
	if err != nil {
		return MeasurementContextInput{}, err
	}
	return MeasurementContextInput{
		Start: startArt, End: endArt, EnvironmentLog: envLog, ScheduleLog: schedLog,
		ExternalCPULog: extLog, Config: config, Requests: requests, PerformancePolicy: perfPolicy,
	}, nil
}

func preloadEvidence(ev *evidence.TrialEvidence, manifestFiles map[string]any) {
	if ev.LayoutVersion() == evidence.LayoutVersionV1 {
		ev.Reads().Preload(manifestFiles)
		return
	}
	_, _ = ev.AllObservations()
	_, _ = ev.PreparedRequestIDs()
	for _, name := range []string{"environment.jsonl", "schedule.jsonl", "external-cpu.jsonl"} {
		if _, ok := evidence.HasManifestFile(manifestFiles, name); ok {
			_, _, _ = ev.JSONL(name)
		}
	}
}

func optionalObservation(ev *evidence.TrialEvidence, kind, stage string) (map[string]any, error) {
	obs, err := ev.Observation(kind, stage, "")
	if err != nil {
		if evidence.IsEvidenceCode(err, "original_evidence_unsealed") {
			return map[string]any{}, nil
		}
		return nil, err
	}
	if obs == nil {
		return map[string]any{}, nil
	}
	return obs, nil
}

func appendRunLimitations(limits []string, run map[string]any, stopped string, engineObs map[string]any) []string {
	if asString(run["kind"]) == "check" {
		limits = append(limits, "check_only_no_formal_cases")
	}
	if asString(run["relation"]) == "resume" {
		limits = append(limits, "resume_is_partial_observation_not_complete_trial")
	}
	if asBool(run["diagnostic"]) {
		limits = append(limits, "diagnostic_run_not_formal")
	}
	if stopped != "plan_finished" {
		limits = append(limits, "run_not_finalized")
	}
	if len(engineObs) > 0 && asString(engineObs["mode"]) == "native" {
		limits = append(limits, nativeLimits...)
	}
	return limits
}
