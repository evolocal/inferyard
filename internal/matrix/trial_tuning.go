package matrix

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
	"inferyard/internal/tuning"
)

func collectTrialTuningEvidence(family string, extraArgs []string, runPath string, studioDoc map[string]any) *TrialTuningEvidence {
	startupPayload, noiseStatus, noiseReasons, observedFamily := readTrialEvidenceForTuning(runPath)
	effFamily := strings.TrimSpace(family)
	if effFamily == "" {
		effFamily = strings.TrimSpace(observedFamily)
	}
	if effFamily == "" {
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
		EngineFamily: effFamily, Lossy: &lossyVal, LossyReasons: cloneStrings(cls.Reasons),
		StartupParamsStatus: paramStatus, StartupParamsMismatchCount: paramMismatch,
	}
	if noiseStatus != "" {
		ev.NoiseStatus, ev.NoiseReasons = &noiseStatus, cloneStrings(noiseReasons)
	}
	if studioDoc != nil {
		ev.CaseQualities = tuning.CaseQualitiesFromStudioReport(studioDoc, 0)
	}
	return ev
}

func resolveTrialTuningEvidence(trial Trial, params map[string]any, outcome TrialOutcome) *TrialTuningEvidence {
	if outcome.Tuning != nil && outcome.Tuning.Lossy != nil {
		src := outcome.Tuning
		out := &TrialTuningEvidence{
			EngineFamily: src.EngineFamily, LossyReasons: cloneStrings(src.LossyReasons),
			NoiseReasons: cloneStrings(src.NoiseReasons), CaseQualities: cloneStringMap(src.CaseQualities),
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
	out := *collectTrialTuningEvidence(trialEngineFamily(trial, params), trial.ExtraArgs, outcome.RunPath, nil)
	if src := outcome.Tuning; src != nil {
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
			out.NoiseStatus, out.NoiseReasons = &s, cloneStrings(src.NoiseReasons)
		} else if len(src.NoiseReasons) > 0 {
			out.NoiseReasons = cloneStrings(src.NoiseReasons)
		}
		if len(src.CaseQualities) > 0 {
			out.CaseQualities = cloneStringMap(src.CaseQualities)
		}
	}
	return &out
}

func readTrialEvidenceForTuning(runPath string) (map[string]any, string, []string, string) {
	trimmed := strings.TrimSpace(runPath)
	if info, err := os.Stat(trimmed); trimmed == "" || err != nil || !info.IsDir() {
		return nil, "", nil, ""
	}
	if isRegularNoSymlinkFile(filepath.Join(trimmed, "batch.json")) {
		return readBatchEvidenceForTuning(trimmed)
	}
	td, err := analysis.ReadTrial(trimmed, analysis.ReadTrialOptions{})
	if err != nil && evidence.IsEvidenceCode(err, "manifest_missing_unsealed_run") {
		td, err = analysis.ReadTrial(trimmed, analysis.ReadTrialOptions{AllowUnsealed: true})
	}
	var startupPayload map[string]any
	var noiseStatus, observedFamily string
	var noiseReasons []string
	if err == nil && td != nil {
		if mc := asMap(td.Summary["measurement_context"]); mc != nil {
			assessed := tuning.AssessNoise(tuning.NoiseSignalsFromMeasurementContext(mc))
			noiseStatus, noiseReasons = assessed.Status, assessed.Reasons
		}
		observedFamily = asString(asMap(td.Config["engine"])["family"])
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

func readBatchEvidenceForTuning(batchDir string) (map[string]any, string, []string, string) {
	ctx := context.Background()
	var runs []*analysis.BatchRun
	if inputs, err := analysis.ReadContextSpeedInputs(ctx, batchDir); err == nil && inputs != nil && len(inputs.Runs) > 0 {
		runs = inputs.Runs
		if projected, pErr := analysis.ProjectContextSpeed(ctx, inputs); pErr == nil {
			if validIDs := validContextSpeedTrialIDs(projected); len(validIDs) > 0 {
				var filtered []*analysis.BatchRun
				for _, run := range inputs.Runs {
					if run != nil && run.Trial != nil && validIDs[asString(run.Trial.Run["trial_id"])] {
						filtered = append(filtered, run)
					}
				}
				if len(filtered) > 0 {
					runs = filtered
				}
			}
		}
	}

	var noiseStatuses []string
	noiseReasonSet := map[string]struct{}{}
	var totalMismatch, totalUnverified, totalVerified int64
	var hasObs bool
	var firstParams map[string]any
	var firstObsFamily, observedFamily string

	recordObs := func(obs map[string]any) {
		if obs == nil {
			return
		}
		hasObs = true
		m, u, v, params := extractStartupParamsCounts(obs)
		totalMismatch, totalUnverified, totalVerified = totalMismatch+m, totalUnverified+u, totalVerified+v
		if firstObsFamily == "" {
			firstObsFamily = strings.TrimSpace(asString(obs["family"]))
		}
		if len(firstParams) == 0 && params != nil {
			firstParams = params
		}
	}
	recordTrial := func(td *analysis.TrialData, subPath string) {
		if td != nil {
			if mc := asMap(td.Summary["measurement_context"]); mc != nil {
				assessed := tuning.AssessNoise(tuning.NoiseSignalsFromMeasurementContext(mc))
				if assessed.Status != "" {
					noiseStatuses = append(noiseStatuses, assessed.Status)
				}
				for _, r := range assessed.Reasons {
					if r != "" {
						noiseReasonSet[r] = struct{}{}
					}
				}
			}
			if observedFamily == "" {
				if eng := asMap(td.Config["engine"]); eng != nil {
					observedFamily = strings.TrimSpace(asString(eng["family"]))
					if observedFamily == "" && asString(eng["adapter"]) == preparation.PrismLlamaServerAdapter {
						if ids := engine.IDsByCapability(func(c engine.Capabilities) bool { return c.SupportsContextSpeed }); len(ids) > 0 {
							observedFamily = ids[0]
						}
					}
				}
			}
			if td.Evidence != nil {
				if obs, oErr := td.Evidence.Observation("startup_parameters", "pre_idle", ""); oErr == nil && len(obs) > 0 {
					recordObs(obs)
					return
				}
			}
		}
		if subPath != "" {
			recordObs(scanStartupParamsObservation(subPath))
		}
	}

	if len(runs) > 0 {
		for _, run := range runs {
			if run != nil {
				recordTrial(run.Trial, run.Path)
			}
		}
	} else if entries, err := os.ReadDir(filepath.Join(batchDir, "runs")); err == nil {
		for _, ent := range entries {
			if ent.IsDir() {
				subPath := filepath.Join(batchDir, "runs", ent.Name())
				td, _ := analysis.ReadTrial(subPath, analysis.ReadTrialOptions{AllowUnsealed: true})
				recordTrial(td, subPath)
			}
		}
	}

	var noiseReasons []string
	for r := range noiseReasonSet {
		noiseReasons = append(noiseReasons, r)
	}
	sort.Strings(noiseReasons)
	var startupPayload map[string]any
	if hasObs {
		startupPayload = map[string]any{
			"family": firstObsFamily, "parameters": firstParams,
			"summary": map[string]any{"mismatch_count": totalMismatch, "unverified_count": totalUnverified, "verified_count": totalVerified},
		}
	}
	return startupPayload, tuning.CombineNoiseStatus(noiseStatuses...), noiseReasons, observedFamily
}

func scanStartupParamsObservation(runPath string) map[string]any {
	if _, _, exists, err := evidence.ResolveLogName(runPath, "observations.jsonl"); err != nil || !exists {
		return nil
	}
	rows, _, err := evidence.ReadLogJSONL(runPath, "observations.jsonl", true)
	if err != nil {
		return nil
	}
	var payload map[string]any
	for _, row := range rows {
		if asString(row["kind"]) == "startup_parameters" && asString(row["stage"]) == "pre_idle" {
			if p := asMap(row["payload"]); p != nil {
				payload = p
			}
		}
	}
	return payload
}

func extractStartupParamsCounts(payload map[string]any) (int64, int64, int64, map[string]any) {
	if payload == nil {
		return 0, 0, 0, nil
	}
	params, summary := asMap(payload["parameters"]), asMap(payload["summary"])
	nonNeg := func(k string) (int64, bool) {
		v, ok := optionalInt64(summary[k])
		return v, ok && v >= 0
	}
	m, okM := nonNeg("mismatch_count")
	u, okU := nonNeg("unverified_count")
	v, okV := nonNeg("verified_count")
	if !okM || !okU || !okV {
		var pm, pu, pv int64
		for _, raw := range params {
			switch strings.ToLower(strings.TrimSpace(asString(asMap(raw)["status"]))) {
			case "mismatch":
				pm++
			case "unverified":
				pu++
			case "verified":
				pv++
			}
		}
		if !okM {
			m = pm
		}
		if !okU {
			u = pu
		}
		if !okV {
			v = pv
		}
	}
	return m, u, v, params
}

func extractStartupParamsSummary(payload map[string]any) (*string, *int64, map[string]any) {
	if payload == nil {
		return nil, nil, nil
	}
	m, u, v, params := extractStartupParamsCounts(payload)
	var statusPtr *string
	for _, pair := range []struct {
		ok bool
		s  string
	}{{m > 0, "mismatch"}, {u > 0, "unverified"}, {v > 0, "verified"}} {
		if pair.ok {
			s := pair.s
			statusPtr = &s
			break
		}
	}
	return statusPtr, &m, params
}

func applyTrialTuningEvidence(rec map[string]any, ev *TrialTuningEvidence) {
	if rec == nil || ev == nil {
		return
	}
	if ev.Lossy != nil {
		rec["lossy"] = *ev.Lossy
	}
	setOrDel := func(k string, cond bool, val any) {
		if cond {
			rec[k] = val
		} else {
			delete(rec, k)
		}
	}
	setOrDel("lossy_reasons", len(ev.LossyReasons) > 0, cloneStrings(ev.LossyReasons))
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
	setOrDel("noise_reasons", len(ev.NoiseReasons) > 0, cloneStrings(ev.NoiseReasons))
}
