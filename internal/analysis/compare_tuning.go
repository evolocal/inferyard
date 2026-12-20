package analysis

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

const (
	TuningComparisonDefinition    = "tuning-comparison.v1"
	DefaultTuningQualityTolerance = int64(2)
)

type TuningCompareOptions struct {
	AllowUnsealed             bool
	DriftTolP10, NoiseBandPct float64
	QualityTieTolerance       *int64
}
type TuningBlockSummary struct {
	Block                 int      `json:"block"`
	Side                  string   `json:"side"`
	WorkloadID            string   `json:"workload_id"`
	RunID                 string   `json:"run_id"`
	Path                  string   `json:"path"`
	ConfigSHA256          string   `json:"config_sha256"`
	ConfigMatch           string   `json:"config_match"`
	DecodeTokensPerSecond *float64 `json:"decode_tokens_per_second"`
	OutputTokensPerSecond *float64 `json:"output_tokens_per_second"`
	SpeedTPS              *float64 `json:"speed_tps"`
	Passed                *int64   `json:"passed"`
	Total                 *int64   `json:"total"`
	PeakRSSBytes          *int64   `json:"peak_rss_bytes"`
	PeakGPUMemoryBytes    *int64   `json:"peak_gpu_memory_bytes"`
	NoiseStatus           string   `json:"noise_status"`
	NoiseReasons          []string `json:"noise_reasons"`
	ParamStatus           string   `json:"param_status"`
	ParamVerifiedCount    int64    `json:"param_verified_count"`
	ParamObservedCount    int64    `json:"param_observed_count"`
	ParamMismatchCount    int64    `json:"param_mismatch_count"`
	ParamUnverifiedCount  int64    `json:"param_unverified_count"`
	ParamMismatches       []string `json:"param_mismatches"`
}
type TuningSideSummary struct {
	Role               string   `json:"role"`
	ConfigSHA256       string   `json:"config_sha256"`
	ContextSize        *int64   `json:"context_size"`
	StartupArgs        []string `json:"startup_args"`
	BlockCount         int      `json:"block_count"`
	PassedMedian       *float64 `json:"passed_median"`
	Total              *int64   `json:"total"`
	PeakRSSBytes       *int64   `json:"peak_rss_bytes"`
	PeakGPUMemoryBytes *int64   `json:"peak_gpu_memory_bytes"`
}
type TuningQualitySummary struct {
	BasePassed  *float64            `json:"base_passed"`
	CandPassed  *float64            `json:"cand_passed"`
	Total       *int64              `json:"total"`
	DeltaPassed *float64            `json:"delta_passed"`
	Tolerance   int64               `json:"tolerance"`
	Regression  bool                `json:"regression"`
	PairedFlips *tuning.PairedFlips `json:"paired_flips"`
}
type TuningStartupSummary struct {
	Status          string   `json:"status"`
	TrialsVerified  int      `json:"trials_verified"`
	VerifiedCount   int64    `json:"verified_count"`
	ObservedCount   int64    `json:"observed_count"`
	MismatchCount   int64    `json:"mismatch_count"`
	UnverifiedCount int64    `json:"unverified_count"`
	Mismatches      []string `json:"mismatches"`
}
type TuningComparisonResult struct {
	SchemaVersion     int                        `json:"schema_version"`
	Definition        string                     `json:"definition"`
	PlanPath          string                     `json:"-"`
	PlanSHA256        string                     `json:"-"`
	ExperimentID      string                     `json:"-"`
	EngineFamily      string                     `json:"engine_family"`
	Model             map[string]any             `json:"model"`
	Bundle            map[string]any             `json:"bundle"`
	Schedule          string                     `json:"schedule"`
	SpeedMetric       string                     `json:"speed_metric"`
	SideA             TuningSideSummary          `json:"-"`
	SideB             TuningSideSummary          `json:"-"`
	Blocks            []TuningBlockSummary       `json:"blocks"`
	PairedDeltas      []float64                  `json:"paired_deltas"`
	ABBA              tuning.ABBAResult          `json:"abba"`
	Quality           TuningQualitySummary       `json:"quality"`
	Lossy             tuning.LossyClassification `json:"lossy"`
	Noise             tuning.NoiseAssessment     `json:"noise"`
	StartupParameters TuningStartupSummary       `json:"startup_parameters"`
	Verdict           string                     `json:"verdict"`
	Reasons           []string                   `json:"reasons"`
	Limitations       []string                   `json:"limitations"`
}

func (r *TuningComparisonResult) ToMap() map[string]any {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Model, cp.Bundle, cp.Reasons, cp.Limitations = nonNilMap(r.Model), nonNilMap(r.Bundle), nonNilStrs(r.Reasons), nonNilStrs(r.Limitations)
	cp.ABBA.Reasons, cp.Lossy.Reasons, cp.Noise.Reasons, cp.StartupParameters.Mismatches =
		nonNilStrs(r.ABBA.Reasons), nonNilStrs(r.Lossy.Reasons), nonNilStrs(r.Noise.Reasons), nonNilStrs(r.StartupParameters.Mismatches)
	if cp.PairedDeltas == nil {
		cp.PairedDeltas = []float64{}
	}
	if cp.Quality.PairedFlips != nil {
		flips := *cp.Quality.PairedFlips
		flips.NewFailCases = nonNilStrs(flips.NewFailCases)
		cp.Quality.PairedFlips = &flips
	}
	cp.Blocks = make([]TuningBlockSummary, len(r.Blocks))
	for i, b := range r.Blocks {
		b.NoiseReasons, b.ParamMismatches = nonNilStrs(b.NoiseReasons), nonNilStrs(b.ParamMismatches)
		cp.Blocks[i] = b
	}
	sideA, sideB := r.SideA, r.SideB
	sideA.StartupArgs, sideB.StartupArgs = nonNilStrs(sideA.StartupArgs), nonNilStrs(sideB.StartupArgs)
	out := structToCanonicalMap(cp)
	out["plan"] = map[string]any{"path": r.PlanPath, "sha256": r.PlanSHA256, "experiment_id": r.ExperimentID, "schedule": r.Schedule}
	out["sides"] = structToCanonicalMap(map[string]TuningSideSummary{"a": sideA, "b": sideB})
	return out
}

type extractedTuningBlock struct {
	summary                      TuningBlockSummary
	caseIDs                      map[string]struct{}
	caseDecodeTPS, caseOutputTPS map[string]float64
	caseQualities                map[string]string
	startup                      trialStartupObs
}

func AnalyzeTuningComparison(frozen *config.FrozenTuningPlan, blockDirs []string, opts TuningCompareOptions) (*TuningComparisonResult, error) {
	if frozen == nil || frozen.Plan == nil {
		return nil, &ContractError{Field: "tuning_compare.plan", Reason: "frozen tuning plan is required"}
	}
	if len(blockDirs) != len(frozen.Slots) {
		return nil, &ContractError{Field: "tuning_compare.blocks", Reason: fmt.Sprintf("schedule %s requires %d block directories, got %d", frozen.Schedule, len(frozen.Slots), len(blockDirs))}
	}
	seenPaths, seenRuns, extracted := map[string]bool{}, map[string]bool{}, make([]*extractedTuningBlock, len(blockDirs))
	for i, rawDir := range blockDirs {
		resolved, err := evidence.ResolvePath(rawDir)
		if err != nil {
			return nil, err
		}
		if seenPaths[resolved] {
			return nil, &ContractError{Field: fmt.Sprintf("tuning_compare.blocks[%d]", i), Reason: "duplicate_tuning_block: block directory repeated"}
		}
		seenPaths[resolved] = true
		td, err := ReadTrial(resolved, ReadTrialOptions{AllowUnsealed: opts.AllowUnsealed})
		if err != nil {
			return nil, err
		}
		if rid := asString(td.Run["run_id"]); rid != "" {
			if seenRuns[rid] {
				return nil, &ContractError{Field: fmt.Sprintf("tuning_compare.blocks[%d]", i), Reason: fmt.Sprintf("duplicate_tuning_block: run_id %q repeated", rid)}
			}
			seenRuns[rid] = true
		}
		slot, slotCfg := frozen.Slots[i], frozen.ConfigA
		if slot.Side == "b" {
			slotCfg = frozen.ConfigB
		}
		if extracted[i], err = extractTuningBlock(slot, slotCfg, resolved, td); err != nil {
			return nil, err
		}
	}
	baseSet := extracted[0].caseIDs
	if len(baseSet) == 0 {
		return nil, &ContractError{Field: "tuning_compare.blocks[0].case_ids", Reason: "tuning_compare_case_set_mismatch: block 1 has no executed cases"}
	}
	for _, blk := range extracted[1:] {
		if len(blk.caseIDs) != len(baseSet) {
			return nil, &ContractError{Field: fmt.Sprintf("tuning_compare.blocks[%d].case_ids", blk.summary.Block-1), Reason: fmt.Sprintf("tuning_compare_case_set_mismatch: block %d (%s) case set differs", blk.summary.Block, blk.summary.Side)}
		}
		for cid := range blk.caseIDs {
			if _, ok := baseSet[cid]; !ok {
				return nil, &ContractError{Field: fmt.Sprintf("tuning_compare.blocks[%d].case_ids", blk.summary.Block-1), Reason: fmt.Sprintf("tuning_compare_case_set_mismatch: block %d (%s) case set differs", blk.summary.Block, blk.summary.Side)}
			}
		}
	}

	speedMetric := "decode_tokens_per_second"
	for _, b := range extracted {
		if b.summary.DecodeTokensPerSecond == nil || *b.summary.DecodeTokensPerSecond <= 0 {
			speedMetric = "output_tokens_per_second"
			break
		}
	}
	blocks := make([]TuningBlockSummary, len(extracted))
	pausedR, noisyR, hasPaused, hasNoisy := map[string]struct{}{}, map[string]struct{}{}, false, false
	var startupSum TuningStartupSummary
	misSet, candObs := map[string]struct{}{}, map[string]any{}
	for i, blk := range extracted {
		s := blk.summary
		if speedMetric == "decode_tokens_per_second" {
			s.SpeedTPS = s.DecodeTokensPerSecond
		} else {
			s.SpeedTPS = s.OutputTokensPerSecond
		}
		blocks[i] = s
		if s.NoiseStatus == tuning.NoisePaused {
			hasPaused = true
			for _, r := range s.NoiseReasons {
				if r != "" {
					pausedR[r] = struct{}{}
				}
			}
		} else if s.NoiseStatus == tuning.NoiseNoisy {
			hasNoisy = true
			for _, r := range s.NoiseReasons {
				if r != "" {
					noisyR[r] = struct{}{}
				}
			}
		}
		if blk.startup.observed {
			startupSum.TrialsVerified++
		}
		startupSum.VerifiedCount += blk.startup.verified
		startupSum.ObservedCount += blk.startup.observedCnt
		startupSum.MismatchCount += blk.startup.mismatchCnt
		startupSum.UnverifiedCount += blk.startup.unverified
		for _, m := range blk.startup.mismatches {
			misSet[m] = struct{}{}
		}
		if s.Side == "b" {
			for k, v := range blk.startup.params {
				if _, ok := candObs[k]; !ok {
					candObs[k] = v
				}
			}
		}
	}
	noiseAssess := tuning.NoiseAssessment{Status: tuning.NoiseClean}
	if hasPaused {
		noiseAssess = tuning.NoiseAssessment{Status: tuning.NoisePaused, Reasons: sortedKeys(pausedR)}
	} else if hasNoisy {
		noiseAssess = tuning.NoiseAssessment{Status: tuning.NoiseNoisy, Reasons: sortedKeys(noisyR)}
	}
	startupSum.Mismatches = sortedKeys(misSet)
	startupSum.Status = classifyStartupStatus(startupSum.VerifiedCount, startupSum.ObservedCount, startupSum.MismatchCount, startupSum.UnverifiedCount)

	isPos := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 }
	addSpd := func(dst []float64, p *float64) []float64 {
		if p != nil && isPos(*p) {
			return append(dst, *p)
		}
		return dst
	}
	var base1, cand, base2, pairedDeltas []float64
	var pairs [][2]int
	if frozen.Schedule == config.TuningScheduleABAB && len(blocks) == 6 {
		base1 = addSpd(addSpd(base1, blocks[0].SpeedTPS), blocks[2].SpeedTPS)
		base2 = addSpd(base2, blocks[4].SpeedTPS)
		cand = addSpd(addSpd(addSpd(cand, blocks[1].SpeedTPS), blocks[3].SpeedTPS), blocks[5].SpeedTPS)
		pairs = [][2]int{{0, 1}, {2, 3}, {4, 5}}
	} else if len(blocks) == 4 {
		base1, cand, base2 = addSpd(base1, blocks[0].SpeedTPS), addSpd(addSpd(cand, blocks[1].SpeedTPS), blocks[2].SpeedTPS), addSpd(base2, blocks[3].SpeedTPS)
		pairs = [][2]int{{0, 1}, {3, 2}}
	}
	anyPerCase := false
	for _, pair := range pairs {
		bMap, cMap := extracted[pair[0]].caseOutputTPS, extracted[pair[1]].caseOutputTPS
		if speedMetric == "decode_tokens_per_second" {
			bMap, cMap = extracted[pair[0]].caseDecodeTPS, extracted[pair[1]].caseDecodeTPS
		}
		anyPerCase = anyPerCase || len(bMap) > 0 || len(cMap) > 0
		var common []string
		for cid := range bMap {
			if _, ok := cMap[cid]; ok {
				common = append(common, cid)
			}
		}
		sort.Strings(common)
		for _, cid := range common {
			if isPos(bMap[cid]) && isPos(cMap[cid]) {
				pairedDeltas = append(pairedDeltas, (cMap[cid]-bMap[cid])/bMap[cid])
			}
		}
	}
	if !anyPerCase {
		for _, pair := range pairs {
			if bv, cv := blocks[pair[0]].SpeedTPS, blocks[pair[1]].SpeedTPS; bv != nil && cv != nil && isPos(*bv) && isPos(*cv) {
				pairedDeltas = append(pairedDeltas, (*cv-*bv)/(*bv))
			}
		}
	}
	abbaRes := tuning.EvaluateABBA(tuning.ABBASeries{
		Base1: base1, Cand: cand, Base2: base2, HigherIsBetter: true, PairedDeltas: pairedDeltas,
		DriftTolP10: opts.DriftTolP10, NoiseBandPct: opts.NoiseBandPct, NoiseStatus: noiseAssess.Status,
	})
	tol := DefaultTuningQualityTolerance
	if opts.QualityTieTolerance != nil && *opts.QualityTieTolerance >= 0 {
		tol = *opts.QualityTieTolerance
	}
	qualSum := summarizeTuningQuality(extracted, tol)
	family := asString(frozen.Plan["engine_family"])
	lossy := tuning.ClassifyObserved(family, stringSlice(asMap(frozen.ConfigB["engine"])["startup_args"]), candObs)

	verdict, reasonSet := abbaRes.Verdict, map[string]struct{}{}
	for _, r := range abbaRes.Reasons {
		if r != "" {
			reasonSet[r] = struct{}{}
		}
	}
	if startupSum.MismatchCount > 0 {
		verdict = tuning.VerdictBlocked
		clear(reasonSet)
		reasonSet["startup_parameter_mismatch"] = struct{}{}
		if noiseAssess.Status == tuning.NoisePaused {
			reasonSet["noise_paused"] = struct{}{}
		}
	} else if verdict != tuning.VerdictBlocked && qualSum.Regression {
		verdict = tuning.VerdictFailed
		delete(reasonSet, "robust_win")
		delete(reasonSet, "within_noise_band")
		delete(reasonSet, "not_robust_win")
		reasonSet["quality_regression"] = struct{}{}
	}
	if lossy.Lossy {
		reasonSet["lossy_track"] = struct{}{}
	}
	if qualSum.PairedFlips != nil && qualSum.PairedFlips.NewFail > 0 {
		reasonSet["has_quality_flips"] = struct{}{}
	}
	limSet := map[string]struct{}{"same_engine_interleaved_tuning_comparison": {}}
	for cond, tag := range map[bool]string{
		startupSum.MismatchCount > 0:               "startup_parameter_mismatch",
		noiseAssess.Status == tuning.NoisePaused:   "noise_paused",
		noiseAssess.Status == tuning.NoiseNoisy:    "noisy_environment",
		abbaRes.DriftP10 != nil && !abbaRes.Stable: "baseline_drift",
		lossy.Lossy:                      "lossy_track",
		verdict == tuning.VerdictBlocked: "comparison_verdict_blocked",
	} {
		if cond {
			limSet[tag] = struct{}{}
		}
	}
	return &TuningComparisonResult{
		SchemaVersion: SchemaVersion, Definition: TuningComparisonDefinition, PlanPath: frozen.PlanPath,
		PlanSHA256: asString(frozen.Plan["plan_sha256"]), ExperimentID: asString(frozen.Plan["experiment_id"]),
		EngineFamily: family, Model: asMap(frozen.Plan["model"]), Bundle: asMap(frozen.Plan["bundle"]),
		Schedule: frozen.Schedule, SpeedMetric: speedMetric,
		SideA:  buildTuningSide("baseline", frozen.ConfigASHA, frozen.ConfigA, "a", blocks),
		SideB:  buildTuningSide("candidate", frozen.ConfigBSHA, frozen.ConfigB, "b", blocks),
		Blocks: blocks, PairedDeltas: pairedDeltas, ABBA: abbaRes, Quality: qualSum,
		Lossy: lossy, Noise: noiseAssess, StartupParameters: startupSum,
		Verdict: verdict, Reasons: sortedKeys(reasonSet), Limitations: sortedKeys(limSet),
	}, nil
}

func extractTuningBlock(slot config.TuningComparisonSlot, slotCfg map[string]any, blockDir string, td *TrialData) (*extractedTuningBlock, error) {
	obsCfgSHA := asString(td.Selection["config_sha256"])
	if obsCfgSHA == "" && td.Config != nil {
		if raw, err := canonicaljson.MarshalCompact(td.Config); err == nil {
			obsCfgSHA = evidence.SHA256Bytes(raw)
		}
	}
	if obsBnd := asString(td.Selection["bundle_sha256"]); slot.BundleSHA256 != "" && obsBnd != "" && obsBnd != slot.BundleSHA256 {
		return nil, &ContractError{Field: fmt.Sprintf("tuning_compare.blocks[%d].bundle_sha256", slot.Block-1), Reason: "tuning_block_bundle_mismatch"}
	}
	matchKind := ""
	if slot.ConfigSHA256 != "" && obsCfgSHA == slot.ConfigSHA256 {
		matchKind = "exact_sha256"
	} else if slotCfg != nil && td.Config != nil && deepEqualJSON(ImmutableConfig(td.Config), ImmutableConfig(slotCfg)) {
		matchKind = "immutable_config"
	} else {
		return nil, &ContractError{Field: fmt.Sprintf("tuning_compare.blocks[%d].config_sha256", slot.Block-1), Reason: fmt.Sprintf("tuning_block_config_mismatch: block %d expects side %s", slot.Block, slot.Side)}
	}

	caseIDs, decByCase, outByCase, caseQuals := map[string]struct{}{}, map[string][]float64{}, map[string][]float64{}, map[string]string{}
	var l07Vals, l04Vals []float64
	for _, r := range td.Requests {
		cid, st := strings.TrimSpace(asString(r["case_id"])), asString(r["execution_state"])
		if st != "not_executed" && cid != "" {
			caseIDs[cid] = struct{}{}
		}
		if cid != "" {
			qs := strings.TrimSpace(asString(r["quality_state"]))
			if qs == "" {
				qs = strings.TrimSpace(asString(asMap(r["score"])["quality_state"]))
			}
			if qs != "" && qs != "not_applicable" {
				caseQuals[cid] = qs
			}
		}
		if st != "completed" {
			continue
		}
		tm := RequestTiming(r)
		if v, ok := strictFiniteFloat(asMap(tm["L07"])["value"]); ok && v > 0 {
			l07Vals = append(l07Vals, v)
			if cid != "" {
				decByCase[cid] = append(decByCase[cid], v)
			}
		}
		if v, ok := strictFiniteFloat(asMap(tm["L04"])["value"]); ok && v > 0 {
			l04Vals = append(l04Vals, v)
			if cid != "" {
				outByCase[cid] = append(outByCase[cid], v)
			}
		}
	}
	p50Pos := func(vals []float64) *float64 {
		if len(vals) > 0 {
			if p, ok := strictFiniteFloat(Distribution(vals)["p50"]); ok && p > 0 {
				return &p
			}
		}
		return nil
	}
	medByCase := func(m map[string][]float64) map[string]float64 {
		if len(m) == 0 {
			return nil
		}
		out := make(map[string]float64, len(m))
		for k, v := range m {
			out[k] = tuning.Percentile(v, 0.50)
		}
		return out
	}
	var outputTPS *float64
	for _, obs := range asMapSlice(td.Summary["metric_observations"]) {
		if asString(obs["metric_id"]) == "N04" && asString(obs["statistic"]) == "output_tokens_per_second" {
			if v, ok := strictFiniteFloat(obs["value"]); ok && v > 0 {
				outputTPS = &v
				break
			}
		}
	}
	if outputTPS == nil {
		outputTPS = p50Pos(l04Vals)
	}
	var passedPtr, totalPtr *int64
	var pSum, tSum int64
	for _, rawC := range asMap(asMap(td.Summary["quality"])["Q01"]) {
		rate := asMap(asMap(rawC)["rate"])
		n, _ := strictInt(rate["numerator"])
		d, _ := strictInt(rate["denominator"])
		pSum, tSum = pSum+n, tSum+d
	}
	if tSum > 0 {
		passedPtr, totalPtr = &pSum, &tSum
	} else if len(caseQuals) > 0 {
		for _, qs := range caseQuals {
			tSum++
			if strings.EqualFold(qs, "pass") {
				pSum++
			}
		}
		passedPtr, totalPtr = &pSum, &tSum
	}
	var maxRSS, maxGPU *int64
	for _, s := range td.Samples {
		if asString(s["phase"]) == "residual" || strings.HasSuffix(asString(s["source"]), ":cycle_confirmed_idle") || s["value"] == nil {
			continue
		}
		if v, ok := strictFiniteFloat(s["value"]); ok && v >= 0 {
			r := int64(math.Round(v))
			if mn := asString(s["metric_name"]); mn == "service_rss" && (maxRSS == nil || r > *maxRSS) {
				maxRSS = &r
			} else if mn == "service_gpu_memory" && (maxGPU == nil || r > *maxGPU) {
				maxGPU = &r
			}
		}
	}
	noiseAssess := tuning.AssessNoise(tuning.NoiseSignalsFromMeasurementContext(asMap(td.Summary["measurement_context"])))
	sp := extractTrialStartupObs(td)
	return &extractedTuningBlock{
		summary: TuningBlockSummary{
			Block: slot.Block, Side: slot.Side, WorkloadID: slot.WorkloadID, RunID: asString(td.Run["run_id"]),
			Path: blockDir, ConfigSHA256: obsCfgSHA, ConfigMatch: matchKind,
			DecodeTokensPerSecond: p50Pos(l07Vals), OutputTokensPerSecond: outputTPS,
			Passed: passedPtr, Total: totalPtr, PeakRSSBytes: maxRSS, PeakGPUMemoryBytes: maxGPU,
			NoiseStatus: noiseAssess.Status, NoiseReasons: noiseAssess.Reasons,
			ParamStatus: sp.status, ParamVerifiedCount: sp.verified, ParamObservedCount: sp.observedCnt,
			ParamMismatchCount: sp.mismatchCnt, ParamUnverifiedCount: sp.unverified, ParamMismatches: sp.mismatches,
		},
		caseIDs: caseIDs, caseDecodeTPS: medByCase(decByCase), caseOutputTPS: medByCase(outByCase), caseQualities: caseQuals, startup: sp,
	}, nil
}

func summarizeTuningQuality(blocks []*extractedTuningBlock, tol int64) TuningQualitySummary {
	var baseP, candP []float64
	var totalVal *int64
	for _, b := range blocks {
		if b.summary.Passed != nil {
			if b.summary.Side == "a" {
				baseP = append(baseP, float64(*b.summary.Passed))
			} else if b.summary.Side == "b" {
				candP = append(candP, float64(*b.summary.Passed))
			}
		}
		if b.summary.Total != nil && totalVal == nil {
			t := *b.summary.Total
			totalVal = &t
		}
	}
	medPtr := func(vals []float64) *float64 {
		if len(vals) == 0 {
			return nil
		}
		v := tuning.Percentile(vals, 0.50)
		return &v
	}
	baseMed, candMed := medPtr(baseP), medPtr(candP)
	var delta *float64
	regressed := false
	if baseMed != nil && candMed != nil {
		d := *candMed - *baseMed
		delta, regressed = &d, *candMed < *baseMed-float64(tol)
	}
	majority := func(side string) map[string]string {
		pass, seen := map[string]int{}, map[string]int{}
		for _, b := range blocks {
			if b.summary.Side != side {
				continue
			}
			for cid, q := range b.caseQualities {
				seen[cid]++
				if strings.EqualFold(strings.TrimSpace(q), "pass") {
					pass[cid]++
				}
			}
		}
		if len(seen) == 0 {
			return nil
		}
		out := make(map[string]string, len(seen))
		for cid, n := range seen {
			if pass[cid]*2 > n {
				out[cid] = "pass"
			} else {
				out[cid] = "fail"
			}
		}
		return out
	}
	return TuningQualitySummary{
		BasePassed: baseMed, CandPassed: candMed, Total: totalVal, DeltaPassed: delta,
		Tolerance: tol, Regression: regressed, PairedFlips: tuning.ComputePairedFlips(majority("a"), majority("b")),
	}
}

func buildTuningSide(role, cfgSHA string, cfg map[string]any, side string, blocks []TuningBlockSummary) TuningSideSummary {
	var ctxPtr, totalPtr, maxRSS, maxGPU *int64
	if n, ok := strictInt(asMap(cfg["conditions"])["context_size"]); ok {
		ctxPtr = &n
	}
	var passedVals []float64
	cnt := 0
	for _, b := range blocks {
		if b.Side != side {
			continue
		}
		cnt++
		if b.Passed != nil {
			passedVals = append(passedVals, float64(*b.Passed))
		}
		if b.Total != nil && totalPtr == nil {
			t := *b.Total
			totalPtr = &t
		}
		if b.PeakRSSBytes != nil && (maxRSS == nil || *b.PeakRSSBytes > *maxRSS) {
			v := *b.PeakRSSBytes
			maxRSS = &v
		}
		if b.PeakGPUMemoryBytes != nil && (maxGPU == nil || *b.PeakGPUMemoryBytes > *maxGPU) {
			v := *b.PeakGPUMemoryBytes
			maxGPU = &v
		}
	}
	var passedMed *float64
	if len(passedVals) > 0 {
		v := tuning.Percentile(passedVals, 0.50)
		passedMed = &v
	}
	return TuningSideSummary{
		Role: role, ConfigSHA256: cfgSHA, ContextSize: ctxPtr, StartupArgs: stringSlice(asMap(cfg["engine"])["startup_args"]),
		BlockCount: cnt, PassedMedian: passedMed, Total: totalPtr, PeakRSSBytes: maxRSS, PeakGPUMemoryBytes: maxGPU,
	}
}
