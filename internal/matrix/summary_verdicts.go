package matrix

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/tuning"
)

type tuningAnchorKey struct {
	group, engine, model string
	contextSize          int64
}

func enrichSummaryTuningVerdicts(trials []Trial, records []map[string]any, caseQualities map[string]map[string]string, studioReportPath string) {
	for i, rec := range records {
		delete(rec, "paired_flips")
		delete(rec, "speed_delta_pct")
		delete(rec, "verdict")
		delete(rec, "verdict_reasons")
		if asString(rec["status"]) == "done" {
			if _, hasLossy := rec["lossy"]; !hasLossy && i < len(trials) {
				extraArgs, _ := asStringSlice(rec["extra_args"])
				cls := tuning.ClassifyArgs(trialEngineFamily(trials[i], nil), extraArgs)
				rec["lossy"] = cls.Lossy
				if len(cls.Reasons) > 0 {
					rec["lossy_reasons"] = cloneStrings(cls.Reasons)
				}
			}
		}
	}

	qualities := mergeCaseQualitiesFromReport(records, caseQualities, studioReportPath)
	anchors := selectTuningAnchors(records)

	for i, rec := range records {
		if asString(rec["status"]) != "done" {
			continue
		}
		key, ok := recordAnchorKey(rec)
		baseIdx, hasBase := anchors[key]
		if !ok || !hasBase || baseIdx == i {
			continue
		}
		baseRec := records[baseIdx]
		flips := tuning.ComputePairedFlips(qualities[asString(baseRec["trial_id"])], qualities[asString(rec["trial_id"])])
		baseSpeed, candSpeed := matchedSpeedValues(baseRec, rec)
		verdict := tuning.EvaluateTrialVerdict(tuning.TrialVerdictInput{
			BaseSpeed:           baseSpeed,
			CandSpeed:           candSpeed,
			BasePassed:          optionalInt64Ptr(baseRec["passed"]),
			CandPassed:          optionalInt64Ptr(rec["passed"]),
			QualityTieTolerance: catalog.TieQuestions,
			NoiseBandPct:        tuning.DefaultNoiseBandPct,
			NoiseStatus:         tuning.CombineNoiseStatus(asString(baseRec["noise_status"]), asString(rec["noise_status"])),
			ParamMismatchCount:  int(max(optionalInt64Val(baseRec["startup_params_mismatch_count"]), optionalInt64Val(rec["startup_params_mismatch_count"]))),
			Lossy:               asBool(rec["lossy"]),
			Flips:               flips,
		})
		if flips != nil {
			out := map[string]any{"compared_cases": flips.ComparedCases, "new_pass": flips.NewPass, "new_fail": flips.NewFail, "net_delta": flips.NetDelta}
			if len(flips.NewFailCases) > 0 {
				out["new_fail_cases"] = cloneStrings(flips.NewFailCases)
			}
			rec["paired_flips"] = out
		}
		if verdict.SpeedDeltaPct != nil && isFiniteFloat(*verdict.SpeedDeltaPct) {
			rec["speed_delta_pct"] = *verdict.SpeedDeltaPct
		}
		if verdict.Verdict != "" {
			rec["verdict"] = verdict.Verdict
		}
		if len(verdict.Reasons) > 0 {
			rec["verdict_reasons"] = cloneStrings(verdict.Reasons)
		}
	}
}

func selectTuningAnchors(records []map[string]any) map[tuningAnchorKey]int {
	hasExplicit := make(map[tuningAnchorKey]bool)
	baseline, emptyArgs := make(map[tuningAnchorKey]int), make(map[tuningAnchorKey]int)
	for i, rec := range records {
		key, ok := recordAnchorKey(rec)
		if !ok {
			continue
		}
		isBase := asString(rec["variant"]) == "baseline"
		if isBase {
			hasExplicit[key] = true
		}
		if asString(rec["status"]) != "done" {
			continue
		}
		if isBase {
			if _, exists := baseline[key]; !exists {
				baseline[key] = i
			}
		} else if extra, okArgs := asStringSlice(rec["extra_args"]); okArgs && len(extra) == 0 {
			if _, exists := emptyArgs[key]; !exists {
				emptyArgs[key] = i
			}
		}
	}
	anchors := make(map[tuningAnchorKey]int, len(baseline)+len(emptyArgs))
	for k, idx := range emptyArgs {
		if !hasExplicit[k] {
			anchors[k] = idx
		}
	}
	for k, idx := range baseline {
		anchors[k] = idx
	}
	return anchors
}

func groupsAwaitingExplicitBaseline(records []map[string]any) map[tuningAnchorKey]bool {
	awaiting := make(map[tuningAnchorKey]bool)
	for _, rec := range records {
		if asString(rec["variant"]) == "baseline" && !terminalStatuses[asString(rec["status"])] {
			if key, ok := recordAnchorKey(rec); ok {
				awaiting[key] = true
			}
		}
	}
	return awaiting
}

func mergeCaseQualitiesFromReport(records []map[string]any, existing map[string]map[string]string, studioReportPath string) map[string]map[string]string {
	out := make(map[string]map[string]string, len(existing))
	for tid, qm := range existing {
		if len(qm) > 0 {
			out[tid] = qm
		}
	}
	if strings.TrimSpace(studioReportPath) == "" {
		return out
	}
	var missing []map[string]any
	for _, rec := range records {
		if asString(rec["status"]) == "done" && asString(rec["run_path"]) != "" && len(out[asString(rec["trial_id"])]) == 0 {
			missing = append(missing, rec)
		}
	}
	if len(missing) == 0 {
		return out
	}
	raw, err := os.ReadFile(studioReportPath)
	if err != nil {
		return out
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return out
	}
	runs, ok := asSliceOfMaps(doc["runs"])
	if !ok || len(runs) == 0 {
		return out
	}
	reportDir := filepath.Dir(studioReportPath)
	byRunID, byPath := make(map[string]int, len(runs)), make(map[string]int, len(runs))
	markUnique := func(m map[string]int, key string, idx int) {
		if key == "" {
			return
		}
		if prev, exists := m[key]; !exists {
			m[key] = idx
		} else if prev != idx {
			m[key] = -1
		}
	}
	for idx, run := range runs {
		src := asMap(run["source"])
		rid := asString(src["run_id"])
		if rid == "" {
			rid = asString(run["run_id"])
		}
		markUnique(byRunID, rid, idx)
		rp := asString(src["path"])
		if rp == "" {
			rp = asString(run["path"])
		}
		if rp != "" {
			markUnique(byPath, normalizeReportRunPath(rp, reportDir), idx)
		}
	}
	for _, rec := range missing {
		matchIdx := -1
		if idx, ok := byRunID[asString(rec["run_id"])]; ok && idx >= 0 {
			matchIdx = idx
		} else if rp := asString(rec["run_path"]); rp != "" {
			if idx, ok := byPath[normalizeReportRunPath(rp, "")]; ok && idx >= 0 {
				matchIdx = idx
			}
		}
		if matchIdx >= 0 {
			if qm := tuning.CaseQualitiesFromStudioReport(doc, matchIdx); len(qm) > 0 {
				out[asString(rec["trial_id"])] = qm
			}
		}
	}
	return out
}

func normalizeReportRunPath(p, baseDir string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if !filepath.IsAbs(trimmed) && baseDir != "" {
		trimmed = filepath.Join(baseDir, trimmed)
	}
	cleaned := filepath.Clean(trimmed)
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = filepath.Clean(abs)
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func recordAnchorKey(rec map[string]any) (tuningAnchorKey, bool) {
	ctxSize, ok := optionalInt64(rec["context_size"])
	if !ok {
		return tuningAnchorKey{}, false
	}
	return tuningAnchorKey{asString(rec["group"]), asString(rec["engine"]), asString(rec["model"]), ctxSize}, true
}

func matchedSpeedValues(baseRec, candRec map[string]any) (*float64, *float64) {
	bm := asString(baseRec["speed_metric"])
	if bm == "" || bm != asString(candRec["speed_metric"]) {
		return nil, nil
	}
	bv, okB := asFloat64(baseRec[bm])
	cv, okC := asFloat64(candRec[bm])
	if !okB || !okC {
		return nil, nil
	}
	return &bv, &cv
}

func pairedFlipsFromMap(raw any) *tuning.PairedFlips {
	m := asMap(raw)
	compared, ok1 := optionalInt64(m["compared_cases"])
	newPass, ok2 := optionalInt64(m["new_pass"])
	newFail, ok3 := optionalInt64(m["new_fail"])
	netDelta, ok4 := optionalInt64(m["net_delta"])
	if m == nil || !ok1 || !ok2 || !ok3 || !ok4 {
		return nil
	}
	pf := &tuning.PairedFlips{ComparedCases: int(compared), NewPass: int(newPass), NewFail: int(newFail), NetDelta: int(netDelta)}
	if cases, ok := asStringSlice(m["new_fail_cases"]); ok && len(cases) > 0 {
		pf.NewFailCases = cases
	}
	return pf
}

func trialEngineFamily(trial Trial, params map[string]any) string {
	if fam := strings.TrimSpace(trial.Engine.Family); fam != "" {
		return fam
	}
	if params != nil {
		if fam := resolveEngineFamily(params); fam != "" {
			return fam
		}
	}
	return resolveEngineFamily(map[string]any{"engine_path": trial.Engine.Path})
}
