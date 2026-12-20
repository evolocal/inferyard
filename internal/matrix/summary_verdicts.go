package matrix

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/tuning"
)

type tuningAnchorKey struct {
	group       string
	engine      string
	model       string
	contextSize int64
}

func enrichSummaryTuningVerdicts(
	trials []Trial,
	records []map[string]any,
	caseQualities map[string]map[string]string,
	studioReportPath string,
) {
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
		if !ok {
			continue
		}
		baseIdx, hasBase := anchors[key]
		if !hasBase || baseIdx == i {
			continue
		}
		baseRec := records[baseIdx]
		baseID := asString(baseRec["trial_id"])
		candID := asString(rec["trial_id"])
		flips := tuning.ComputePairedFlips(qualities[baseID], qualities[candID])

		baseSpeed, candSpeed := matchedSpeedValues(baseRec, rec)
		basePassed := optionalInt64Ptr(baseRec["passed"])
		candPassed := optionalInt64Ptr(rec["passed"])
		noiseStatus := tuning.CombineNoiseStatus(asString(baseRec["noise_status"]), asString(rec["noise_status"]))
		mismatchCount := maxInt64(
			optionalInt64Val(baseRec["startup_params_mismatch_count"]),
			optionalInt64Val(rec["startup_params_mismatch_count"]),
		)

		verdict := tuning.EvaluateTrialVerdict(tuning.TrialVerdictInput{
			BaseSpeed:           baseSpeed,
			CandSpeed:           candSpeed,
			BasePassed:          basePassed,
			CandPassed:          candPassed,
			QualityTieTolerance: catalog.TieQuestions,
			NoiseBandPct:        tuning.DefaultNoiseBandPct,
			NoiseStatus:         noiseStatus,
			ParamMismatchCount:  int(mismatchCount),
			Lossy:               asBool(rec["lossy"]),
			Flips:               flips,
		})
		if flips != nil {
			rec["paired_flips"] = pairedFlipsToMap(flips)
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
	hasExplicitBaseline := make(map[tuningAnchorKey]bool)
	baselineAnchors := make(map[tuningAnchorKey]int)
	emptyArgsAnchors := make(map[tuningAnchorKey]int)
	for i, rec := range records {
		key, ok := recordAnchorKey(rec)
		if !ok {
			continue
		}
		isBaseline := asString(rec["variant"]) == "baseline"
		if isBaseline {
			hasExplicitBaseline[key] = true
		}
		if asString(rec["status"]) != "done" {
			continue
		}
		if isBaseline {
			if _, exists := baselineAnchors[key]; !exists {
				baselineAnchors[key] = i
			}
			continue
		}
		if extra, okArgs := asStringSlice(rec["extra_args"]); okArgs && len(extra) == 0 {
			if _, exists := emptyArgsAnchors[key]; !exists {
				emptyArgsAnchors[key] = i
			}
		}
	}
	anchors := make(map[tuningAnchorKey]int, len(baselineAnchors)+len(emptyArgsAnchors))
	for k, idx := range emptyArgsAnchors {
		if !hasExplicitBaseline[k] {
			anchors[k] = idx
		}
	}
	for k, idx := range baselineAnchors {
		anchors[k] = idx
	}
	return anchors
}

func groupsAwaitingExplicitBaseline(records []map[string]any) map[tuningAnchorKey]bool {
	awaiting := make(map[tuningAnchorKey]bool)
	for _, rec := range records {
		if asString(rec["variant"]) != "baseline" {
			continue
		}
		if terminalStatuses[asString(rec["status"])] {
			continue
		}
		if key, ok := recordAnchorKey(rec); ok {
			awaiting[key] = true
		}
	}
	return awaiting
}

func mergeCaseQualitiesFromReport(
	records []map[string]any,
	existing map[string]map[string]string,
	studioReportPath string,
) map[string]map[string]string {
	out := make(map[string]map[string]string, len(existing))
	for tid, qm := range existing {
		if len(qm) > 0 {
			out[tid] = qm
		}
	}
	if strings.TrimSpace(studioReportPath) == "" {
		return out
	}
	doneRecs := make([]map[string]any, 0, len(records))
	missingAny := false
	for _, rec := range records {
		if asString(rec["status"]) == "done" && asString(rec["run_path"]) != "" {
			tid := asString(rec["trial_id"])
			doneRecs = append(doneRecs, rec)
			if len(out[tid]) == 0 {
				missingAny = true
			}
		}
	}
	if !missingAny || len(doneRecs) == 0 {
		return out
	}
	raw, err := os.ReadFile(studioReportPath)
	if err != nil {
		return out
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return out
	}
	runs, ok := asSliceOfMaps(doc["runs"])
	if !ok || len(runs) == 0 {
		return out
	}
	reportDir := filepath.Dir(studioReportPath)
	byRunID := make(map[string]int, len(runs))
	byPath := make(map[string]int, len(runs))
	recordUnique := func(m map[string]int, key string, idx int) {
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
		recordUnique(byRunID, rid, idx)
		rp := asString(src["path"])
		if rp == "" {
			rp = asString(run["path"])
		}
		if rp != "" {
			recordUnique(byPath, normalizeReportRunPath(rp, reportDir), idx)
		}
	}
	for _, rec := range doneRecs {
		tid := asString(rec["trial_id"])
		if len(out[tid]) > 0 {
			continue
		}
		matchIdx := -1
		if rid := asString(rec["run_id"]); rid != "" {
			if idx, ok := byRunID[rid]; ok && idx >= 0 {
				matchIdx = idx
			}
		}
		if matchIdx < 0 {
			if rp := asString(rec["run_path"]); rp != "" {
				if idx, ok := byPath[normalizeReportRunPath(rp, "")]; ok && idx >= 0 {
					matchIdx = idx
				}
			}
		}
		if matchIdx < 0 {
			continue
		}
		if qm := tuning.CaseQualitiesFromStudioReport(doc, matchIdx); len(qm) > 0 {
			out[tid] = qm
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
	return tuningAnchorKey{
		group:       asString(rec["group"]),
		engine:      asString(rec["engine"]),
		model:       asString(rec["model"]),
		contextSize: ctxSize,
	}, true
}

func matchedSpeedValues(baseRec, candRec map[string]any) (*float64, *float64) {
	baseMetric := asString(baseRec["speed_metric"])
	candMetric := asString(candRec["speed_metric"])
	if baseMetric == "" || baseMetric != candMetric {
		return nil, nil
	}
	bv, okB := asFloat64(baseRec[baseMetric])
	cv, okC := asFloat64(candRec[candMetric])
	if !okB || !okC {
		return nil, nil
	}
	return &bv, &cv
}

func pairedFlipsToMap(pf *tuning.PairedFlips) map[string]any {
	if pf == nil {
		return nil
	}
	out := map[string]any{
		"compared_cases": pf.ComparedCases,
		"new_pass":       pf.NewPass,
		"new_fail":       pf.NewFail,
		"net_delta":      pf.NetDelta,
	}
	if len(pf.NewFailCases) > 0 {
		out["new_fail_cases"] = cloneStrings(pf.NewFailCases)
	}
	return out
}

func pairedFlipsFromMap(raw any) *tuning.PairedFlips {
	m := asMap(raw)
	if m == nil {
		return nil
	}
	compared, ok1 := optionalInt64(m["compared_cases"])
	newPass, ok2 := optionalInt64(m["new_pass"])
	newFail, ok3 := optionalInt64(m["new_fail"])
	netDelta, ok4 := optionalInt64(m["net_delta"])
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return nil
	}
	pf := &tuning.PairedFlips{
		ComparedCases: int(compared),
		NewPass:       int(newPass),
		NewFail:       int(newFail),
		NetDelta:      int(netDelta),
	}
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

func extractNonNegInt64(m map[string]any, key string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	v, ok := optionalInt64(m[key])
	if !ok || v < 0 {
		return 0, false
	}
	return v, true
}

func optionalInt64(v any) (int64, bool) {
	if n, ok := strictInt64(v); ok {
		return n, true
	}
	if f, ok := v.(float64); ok && isFiniteFloat(f) && math.Trunc(f) == f &&
		f >= math.MinInt64 && f <= float64(math.MaxInt64) {
		return int64(f), true
	}
	return 0, false
}

func optionalInt64Ptr(v any) *int64 {
	if n, ok := optionalInt64(v); ok {
		return &n
	}
	return nil
}

func optionalInt64Val(v any) int64 {
	if n, ok := optionalInt64(v); ok {
		return n
	}
	return 0
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func isFiniteFloat(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

func maxInt64(a, b int64) int64 {
	if b > a {
		return b
	}
	return a
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
