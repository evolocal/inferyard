package matrix

import (
	"os"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

func collectTrialTuningEvidence(
	family string,
	extraArgs []string,
	runPath string,
	studioDoc map[string]any,
) *TrialTuningEvidence {
	startupPayload, noiseStatus, noiseReasons, observedFamily := readTrialEvidenceForTuning(runPath)

	effFamily := strings.TrimSpace(family)
	if effFamily == "" {
		effFamily = strings.TrimSpace(observedFamily)
	}
	if effFamily == "" && startupPayload != nil {
		effFamily = strings.TrimSpace(asString(startupPayload["family"]))
	}

	paramStatus, paramMismatch, paramsMap := extractStartupParamsSummary(startupPayload)
	var cls tuning.LossyClassification
	if startupPayload != nil && paramsMap != nil {
		cls = tuning.ClassifyObserved(effFamily, extraArgs, paramsMap)
	} else {
		cls = tuning.ClassifyArgs(effFamily, extraArgs)
	}
	lossyVal := cls.Lossy

	ev := &TrialTuningEvidence{
		EngineFamily:               effFamily,
		Lossy:                      &lossyVal,
		LossyReasons:               cloneStrings(cls.Reasons),
		StartupParamsStatus:        paramStatus,
		StartupParamsMismatchCount: paramMismatch,
	}
	if noiseStatus != "" {
		ns := noiseStatus
		ev.NoiseStatus = &ns
		ev.NoiseReasons = cloneStrings(noiseReasons)
	}
	if studioDoc != nil {
		ev.CaseQualities = tuning.CaseQualitiesFromStudioReport(studioDoc, 0)
	}
	return ev
}

func resolveTrialTuningEvidence(trial Trial, params map[string]any, outcome TrialOutcome) *TrialTuningEvidence {
	if outcome.Tuning != nil && outcome.Tuning.Lossy != nil {
		return cloneTrialTuningEvidence(outcome.Tuning)
	}
	family := trialEngineFamily(trial, params)
	collected := collectTrialTuningEvidence(family, trial.ExtraArgs, outcome.RunPath, nil)
	if outcome.Tuning == nil {
		return collected
	}
	src := outcome.Tuning
	out := *collected
	if strings.TrimSpace(src.EngineFamily) != "" {
		out.EngineFamily = strings.TrimSpace(src.EngineFamily)
	}
	if len(src.LossyReasons) > 0 {
		out.LossyReasons = cloneStrings(src.LossyReasons)
	}
	if src.StartupParamsStatus != nil {
		s := *src.StartupParamsStatus
		out.StartupParamsStatus = &s
	}
	if src.StartupParamsMismatchCount != nil {
		n := *src.StartupParamsMismatchCount
		out.StartupParamsMismatchCount = &n
	}
	if src.NoiseStatus != nil {
		s := *src.NoiseStatus
		out.NoiseStatus = &s
		out.NoiseReasons = cloneStrings(src.NoiseReasons)
	} else if len(src.NoiseReasons) > 0 {
		out.NoiseReasons = cloneStrings(src.NoiseReasons)
	}
	if len(src.CaseQualities) > 0 {
		out.CaseQualities = cloneStringMap(src.CaseQualities)
	}
	return &out
}

func cloneTrialTuningEvidence(src *TrialTuningEvidence) *TrialTuningEvidence {
	if src == nil {
		return nil
	}
	out := &TrialTuningEvidence{
		EngineFamily:  src.EngineFamily,
		LossyReasons:  cloneStrings(src.LossyReasons),
		NoiseReasons:  cloneStrings(src.NoiseReasons),
		CaseQualities: cloneStringMap(src.CaseQualities),
	}
	if src.Lossy != nil {
		v := *src.Lossy
		out.Lossy = &v
	}
	if src.StartupParamsStatus != nil {
		s := *src.StartupParamsStatus
		out.StartupParamsStatus = &s
	}
	if src.StartupParamsMismatchCount != nil {
		n := *src.StartupParamsMismatchCount
		out.StartupParamsMismatchCount = &n
	}
	if src.NoiseStatus != nil {
		s := *src.NoiseStatus
		out.NoiseStatus = &s
	}
	return out
}

func readTrialEvidenceForTuning(runPath string) (
	startupPayload map[string]any,
	noiseStatus string,
	noiseReasons []string,
	observedFamily string,
) {
	trimmed := strings.TrimSpace(runPath)
	if trimmed == "" {
		return nil, "", nil, ""
	}
	info, err := os.Stat(trimmed)
	if err != nil || !info.IsDir() {
		return nil, "", nil, ""
	}

	td, rErr := analysis.ReadTrial(trimmed, analysis.ReadTrialOptions{})
	if rErr != nil && evidence.IsEvidenceCode(rErr, "manifest_missing_unsealed_run") {
		td, rErr = analysis.ReadTrial(trimmed, analysis.ReadTrialOptions{AllowUnsealed: true})
	}
	if rErr == nil && td != nil {
		if mc := asMap(td.Summary["measurement_context"]); mc != nil {
			assessed := tuning.AssessNoise(tuning.NoiseSignalsFromMeasurementContext(mc))
			noiseStatus = assessed.Status
			noiseReasons = assessed.Reasons
		}
		if eng := asMap(td.Config["engine"]); eng != nil {
			observedFamily = asString(eng["family"])
		}
		if td.Evidence != nil {
			if obs, oErr := td.Evidence.Observation("startup_parameters", "pre_idle", ""); oErr == nil && len(obs) > 0 {
				startupPayload = obs
			}
		}
	}
	if startupPayload == nil {
		startupPayload = scanStartupParamsObservation(trimmed)
	}
	return startupPayload, noiseStatus, noiseReasons, observedFamily
}

func scanStartupParamsObservation(runPath string) map[string]any {
	_, _, exists, err := evidence.ResolveLogName(runPath, "observations.jsonl")
	if err != nil || !exists {
		return nil
	}
	rows, _, err := evidence.ReadLogJSONL(runPath, "observations.jsonl", true)
	if err != nil {
		return nil
	}
	var payload map[string]any
	for _, row := range rows {
		if asString(row["kind"]) != "startup_parameters" || asString(row["stage"]) != "pre_idle" {
			continue
		}
		if p := asMap(row["payload"]); p != nil {
			payload = p
		}
	}
	return payload
}

func extractStartupParamsSummary(payload map[string]any) (*string, *int64, map[string]any) {
	if payload == nil {
		return nil, nil, nil
	}
	params := asMap(payload["parameters"])
	summary := asMap(payload["summary"])

	mismatchCount, hasMismatch := extractNonNegInt64(summary, "mismatch_count")
	unverifiedCount, hasUnverified := extractNonNegInt64(summary, "unverified_count")
	verifiedCount, hasVerified := extractNonNegInt64(summary, "verified_count")

	if !hasMismatch || !hasUnverified || !hasVerified {
		var pm, pu, pv int64
		for _, raw := range params {
			entry := asMap(raw)
			if entry == nil {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(asString(entry["status"]))) {
			case "mismatch":
				pm++
			case "unverified":
				pu++
			case "verified":
				pv++
			}
		}
		if !hasMismatch {
			mismatchCount = pm
		}
		if !hasUnverified {
			unverifiedCount = pu
		}
		if !hasVerified {
			verifiedCount = pv
		}
	}

	mc := mismatchCount
	var statusPtr *string
	switch {
	case mismatchCount > 0:
		s := "mismatch"
		statusPtr = &s
	case unverifiedCount > 0:
		s := "unverified"
		statusPtr = &s
	case verifiedCount > 0:
		s := "verified"
		statusPtr = &s
	}
	return statusPtr, &mc, params
}

func applyTrialTuningEvidence(rec map[string]any, ev *TrialTuningEvidence) {
	if rec == nil || ev == nil {
		return
	}
	if ev.Lossy != nil {
		rec["lossy"] = *ev.Lossy
	}
	if len(ev.LossyReasons) > 0 {
		rec["lossy_reasons"] = cloneStrings(ev.LossyReasons)
	} else {
		delete(rec, "lossy_reasons")
	}
	if ev.StartupParamsStatus != nil && *ev.StartupParamsStatus != "" {
		rec["startup_params_status"] = *ev.StartupParamsStatus
	} else {
		delete(rec, "startup_params_status")
	}
	if ev.StartupParamsMismatchCount != nil {
		rec["startup_params_mismatch_count"] = *ev.StartupParamsMismatchCount
	} else {
		delete(rec, "startup_params_mismatch_count")
	}
	if ev.NoiseStatus != nil && *ev.NoiseStatus != "" {
		rec["noise_status"] = *ev.NoiseStatus
	} else {
		delete(rec, "noise_status")
	}
	if len(ev.NoiseReasons) > 0 {
		rec["noise_reasons"] = cloneStrings(ev.NoiseReasons)
	} else {
		delete(rec, "noise_reasons")
	}
}
