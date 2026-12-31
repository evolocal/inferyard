package analysis

import (
	"fmt"
	"maps"
	"math"
	"slices"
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
	ParamUnverifiedCount  int64                    `json:"param_unverified_count"`
	ParamMismatches       []string                 `json:"param_mismatches"`
	Thermal               *tuning.ABBAThermalBlock `json:"thermal,omitempty"`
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
	cp.Model, cp.Bundle = nonNilMap(r.Model), nonNilMap(r.Bundle)
	cp.Reasons, cp.Limitations, cp.PairedDeltas = nonNilSlice(r.Reasons), nonNilSlice(r.Limitations), nonNilSlice(r.PairedDeltas)
	cp.ABBA.Reasons, cp.Lossy.Reasons, cp.Noise.Reasons, cp.StartupParameters.Mismatches = nonNilSlice(r.ABBA.Reasons), nonNilSlice(r.Lossy.Reasons), nonNilSlice(r.Noise.Reasons), nonNilSlice(r.StartupParameters.Mismatches)
	if cp.Quality.PairedFlips != nil {
		flips := *cp.Quality.PairedFlips
		flips.NewFailCases = nonNilSlice(flips.NewFailCases)
		cp.Quality.PairedFlips = &flips
	}
	cp.Blocks = mapSlice(r.Blocks, func(b TuningBlockSummary) TuningBlockSummary {
		b.NoiseReasons, b.ParamMismatches = nonNilSlice(b.NoiseReasons), nonNilSlice(b.ParamMismatches)
		return b
	})
	sideA, sideB := r.SideA, r.SideB
	sideA.StartupArgs, sideB.StartupArgs = nonNilSlice(sideA.StartupArgs), nonNilSlice(sideB.StartupArgs)
	out := structToCanonicalMap(cp)
	out["plan"] = dict{"path": r.PlanPath, "sha256": r.PlanSHA256, "experiment_id": r.ExperimentID, "schedule": r.Schedule}
	out["sides"] = structToCanonicalMap(map[string]TuningSideSummary{"a": sideA, "b": sideB})
	return out
}

type extractedTuningBlock struct {
	summary                      TuningBlockSummary
	caseIDs                      map[string]struct{}
	caseDecodeTPS, caseOutputTPS map[string]float64
	caseQualities                map[string]string
	startup                      trialStartupObs
	thermal                      extractedBlockThermal
}

func tuningMedianPtr(vals []float64) *float64 {
	if len(vals) == 0 {
		return nil
	}
	return ptr(tuning.Percentile(vals, 0.50))
}

func hasABBASandwichSlots(slots []config.TuningComparisonSlot) bool {
	want := []string{"a", "b", "b", "a"}
	if len(slots) != len(want) {
		return false
	}
	for i, side := range want {
		if slots[i].Side != side {
			return false
		}
	}
	return true
}

func AnalyzeTuningComparison(frozen *config.FrozenTuningPlan, blockDirs []string, opts TuningCompareOptions) (*TuningComparisonResult, error) {
	if frozen == nil || frozen.Plan == nil {
		return nil, &ContractError{Field: "tuning_compare.plan", Reason: "frozen tuning plan is required"}
	}
	if frozen.Schedule != config.TuningScheduleABBA || !hasABBASandwichSlots(frozen.Slots) {
		return nil, &ContractError{Field: "tuning_compare.schedule", Reason: fmt.Sprintf("tuning comparison requires abba sandwich schedule (a,b,b,a), got %q with %d slots", frozen.Schedule, len(frozen.Slots))}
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
		slot := frozen.Slots[i]
		if extracted[i], err = extractTuningBlockWithPolicy(slot, pick(slot.Side == "b", frozen.ConfigB, frozen.ConfigA), resolved, td, frozen.Washout); err != nil {
			return nil, err
		}
	}
	if len(extracted[0].caseIDs) == 0 {
		return nil, &ContractError{Field: "tuning_compare.blocks[0].case_ids", Reason: "tuning_compare_case_set_mismatch: block 1 has no executed cases"}
	}
	for _, blk := range extracted[1:] {
		if !maps.Equal(blk.caseIDs, extracted[0].caseIDs) {
			return nil, &ContractError{Field: fmt.Sprintf("tuning_compare.blocks[%d].case_ids", blk.summary.Block-1), Reason: fmt.Sprintf("tuning_compare_case_set_mismatch: block %d (%s) case set differs", blk.summary.Block, blk.summary.Side)}
		}
	}
	useDecode := !slices.ContainsFunc(extracted, func(b *extractedTuningBlock) bool {
		return b.summary.DecodeTokensPerSecond == nil || *b.summary.DecodeTokensPerSecond <= 0
	})
	pausedR, noisyR, hasPaused, hasNoisy, candObs := strSet{}, strSet{}, false, false, dict{}
	blocks := mapSlice(extracted, func(blk *extractedTuningBlock) TuningBlockSummary {
		s := blk.summary
		s.SpeedTPS = pick(useDecode, s.DecodeTokensPerSecond, s.OutputTokensPerSecond)
		if s.NoiseStatus == tuning.NoisePaused {
			hasPaused = true
			pausedR.add(s.NoiseReasons...)
		} else if s.NoiseStatus == tuning.NoiseNoisy {
			hasNoisy = true
			noisyR.add(s.NoiseReasons...)
		}
		if s.Side == "b" {
			for k, v := range blk.startup.params {
				if _, ok := candObs[k]; !ok {
					candObs[k] = v
				}
			}
		}
		return s
	})
	washoutSum := summarizeTuningWashout(frozen, extracted, blocks)
	if washoutSum != nil && washoutSum.ThermalThrottled && !hasPaused {
		hasNoisy = true
		noisyR.add("thermal_throttled")
	}
	noiseAssess := pick(hasPaused, tuning.NoiseAssessment{Status: tuning.NoisePaused, Reasons: pausedR.sorted()},
		pick(hasNoisy, tuning.NoiseAssessment{Status: tuning.NoiseNoisy, Reasons: noisyR.sorted()}, tuning.NoiseAssessment{Status: tuning.NoiseClean}))
	startupSum := aggregateStartupObs(mapSlice(extracted, func(b *extractedTuningBlock) trialStartupObs { return b.startup }))
	isPos := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 }
	collectSpd := func(idxs ...int) (out []float64) {
		for _, idx := range idxs {
			if p := blocks[idx].SpeedTPS; p != nil && isPos(*p) {
				out = append(out, *p)
			}
		}
		return out
	}
	base1, cand, base2 := collectSpd(0), collectSpd(1, 2), collectSpd(3)
	pairs := [][2]int{{0, 1}, {3, 2}}
	var pairedDeltas []float64
	addDelta := func(b, c float64) {
		if isPos(b) && isPos(c) {
			pairedDeltas = append(pairedDeltas, (c-b)/b)
		}
	}
	anyPerCase := false
	for _, pair := range pairs {
		bMap, cMap := pick(useDecode, extracted[pair[0]].caseDecodeTPS, extracted[pair[0]].caseOutputTPS), pick(useDecode, extracted[pair[1]].caseDecodeTPS, extracted[pair[1]].caseOutputTPS)
		anyPerCase = anyPerCase || len(bMap) > 0 || len(cMap) > 0
		for _, cid := range sortedKeys(bMap) {
			if cv, ok := cMap[cid]; ok {
				addDelta(bMap[cid], cv)
			}
		}
	}
	if !anyPerCase {
		for _, pair := range pairs {
			if bv, cv := blocks[pair[0]].SpeedTPS, blocks[pair[1]].SpeedTPS; bv != nil && cv != nil {
				addDelta(*bv, *cv)
			}
		}
	}
	abbaRes := tuning.EvaluateABBA(tuning.ABBASeries{
		Base1: base1, Cand: cand, Base2: base2, HigherIsBetter: true, PairedDeltas: pairedDeltas,
		DriftTolP10: opts.DriftTolP10, NoiseBandPct: opts.NoiseBandPct, NoiseStatus: noiseAssess.Status, Washout: washoutSum,
	})
	tol := pick(opts.QualityTieTolerance != nil && deref(opts.QualityTieTolerance) >= 0, deref(opts.QualityTieTolerance), DefaultTuningQualityTolerance)
	qualSum, family := summarizeTuningQuality(extracted, tol), asString(frozen.Plan["engine_family"])
	lossy := tuning.ClassifyObserved(family, stringSlice(asMap(frozen.ConfigB["engine"])["startup_args"]), candObs)
	verdict, reasonSet := abbaRes.Verdict, toStrSet(abbaRes.Reasons...)
	if startupSum.MismatchCount > 0 {
		verdict, reasonSet = tuning.VerdictBlocked, toStrSet("startup_parameter_mismatch")
		reasonSet.addIf(noiseAssess.Status == tuning.NoisePaused, "noise_paused")
	} else if verdict != tuning.VerdictBlocked && qualSum.Regression {
		verdict = tuning.VerdictFailed
		for _, k := range []string{"robust_win", "within_noise_band", "not_robust_win"} {
			delete(reasonSet, k)
		}
		reasonSet.add("quality_regression")
	}
	reasonSet.addConds(condTag{lossy.Lossy, "lossy_track"}, condTag{qualSum.PairedFlips != nil && qualSum.PairedFlips.NewFail > 0, "has_quality_flips"})
	limSet := toStrSet("same_engine_interleaved_tuning_comparison")
	limSet.addConds(
		condTag{startupSum.MismatchCount > 0, "startup_parameter_mismatch"}, condTag{noiseAssess.Status == tuning.NoisePaused, "noise_paused"},
		condTag{noiseAssess.Status == tuning.NoiseNoisy, "noisy_environment"}, condTag{abbaRes.DriftP10 != nil && !abbaRes.Stable, "baseline_drift"},
		condTag{washoutSum != nil && washoutSum.CarryoverDetected, "thermal_carryover"}, condTag{washoutSum != nil && washoutSum.ThermalThrottled, "thermal_throttled"},
		condTag{washoutSum != nil && washoutSum.FreqDropExceeded && !washoutSum.ThermalThrottled, "freq_below_baseline"}, condTag{washoutSum != nil && washoutSum.IncompleteEvidence, "incomplete_thermal_evidence"},
		condTag{washoutSum != nil && washoutSum.ShortGapDetected, "washout_gap_short"},
		condTag{lossy.Lossy, "lossy_track"}, condTag{verdict == tuning.VerdictBlocked, "comparison_verdict_blocked"},
	)
	return &TuningComparisonResult{
		SchemaVersion: SchemaVersion, Definition: TuningComparisonDefinition, PlanPath: frozen.PlanPath,
		PlanSHA256: asString(frozen.Plan["plan_sha256"]), ExperimentID: asString(frozen.Plan["experiment_id"]),
		EngineFamily: family, Model: asMap(frozen.Plan["model"]), Bundle: asMap(frozen.Plan["bundle"]),
		Schedule: frozen.Schedule, SpeedMetric: pick(useDecode, "decode_tokens_per_second", "output_tokens_per_second"),
		SideA:  buildTuningSide("baseline", frozen.ConfigASHA, frozen.ConfigA, "a", blocks),
		SideB:  buildTuningSide("candidate", frozen.ConfigBSHA, frozen.ConfigB, "b", blocks),
		Blocks: blocks, PairedDeltas: pairedDeltas, ABBA: abbaRes, Quality: qualSum,
		Lossy: lossy, Noise: noiseAssess, StartupParameters: startupSum,
		Verdict: verdict, Reasons: reasonSet.sorted(), Limitations: limSet.sorted(),
	}, nil
}

func extractTuningBlock(slot config.TuningComparisonSlot, slotCfg dict, blockDir string, td *TrialData) (*extractedTuningBlock, error) {
	return extractTuningBlockWithPolicy(slot, slotCfg, blockDir, td, config.DefaultTuningWashoutPolicy())
}

func extractTuningBlockWithPolicy(slot config.TuningComparisonSlot, slotCfg dict, blockDir string, td *TrialData, washoutPolicy config.TuningWashoutPolicy) (*extractedTuningBlock, error) {
	obsCfgSHA := asString(td.Selection["config_sha256"])
	if obsCfgSHA == "" && td.Config != nil {
		if raw, err := canonicaljson.MarshalCompact(td.Config); err == nil {
			obsCfgSHA = evidence.SHA256Bytes(raw)
		}
	}
	if obsBnd := asString(td.Selection["bundle_sha256"]); slot.BundleSHA256 != "" && obsBnd != "" && obsBnd != slot.BundleSHA256 {
		return nil, &ContractError{Field: fmt.Sprintf("tuning_compare.blocks[%d].bundle_sha256", slot.Block-1), Reason: "tuning_block_bundle_mismatch"}
	}
	matchKind := firstCond(
		condTag{slot.ConfigSHA256 != "" && obsCfgSHA == slot.ConfigSHA256, "exact_sha256"},
		condTag{slotCfg != nil && td.Config != nil && deepEqualJSON(ImmutableConfig(td.Config), ImmutableConfig(slotCfg)), "immutable_config"},
	)
	if matchKind == "" {
		return nil, &ContractError{Field: fmt.Sprintf("tuning_compare.blocks[%d].config_sha256", slot.Block-1), Reason: fmt.Sprintf("tuning_block_config_mismatch: block %d expects side %s", slot.Block, slot.Side)}
	}
	caseIDs, decByCase, outByCase, caseQuals := map[string]struct{}{}, map[string][]float64{}, map[string][]float64{}, map[string]string{}
	var l07Vals, l04Vals []float64
	recSpeed := func(cid string, val any, dst *[]float64, byC map[string][]float64) {
		if v := posFloatPtr(val); v != nil {
			*dst = append(*dst, *v)
			if cid != "" {
				byC[cid] = append(byC[cid], *v)
			}
		}
	}
	for _, r := range td.Requests {
		cid, st := strings.TrimSpace(asString(r["case_id"])), asString(r["execution_state"])
		if cid != "" {
			if st != "not_executed" {
				caseIDs[cid] = struct{}{}
			}
			if qs := firstStr(strings.TrimSpace(asString(r["quality_state"])), strings.TrimSpace(asString(asMap(r["score"])["quality_state"]))); qs != "" && qs != "not_applicable" {
				caseQuals[cid] = qs
			}
		}
		if st == "completed" {
			tm := RequestTiming(r)
			recSpeed(cid, asMap(tm["L07"])["value"], &l07Vals, decByCase)
			recSpeed(cid, asMap(tm["L04"])["value"], &l04Vals, outByCase)
		}
	}
	p50Pos := func(vals []float64) *float64 { return pick(len(vals) > 0, posFloatPtr(Distribution(vals)["p50"]), nil) }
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
			if outputTPS = posFloatPtr(obs["value"]); outputTPS != nil {
				break
			}
		}
	}
	if outputTPS == nil {
		outputTPS = p50Pos(l04Vals)
	}
	var pSum, tSum int64
	for _, rawC := range asMap(asMap(td.Summary["quality"])["Q01"]) {
		rate := asMap(asMap(rawC)["rate"])
		pSum, tSum = pSum+intOf(rate["numerator"]), tSum+intOf(rate["denominator"])
	}
	if tSum == 0 {
		for _, qs := range caseQuals {
			tSum++
			if strings.EqualFold(qs, "pass") {
				pSum++
			}
		}
	}
	var maxRSS, maxGPU *int64
	for _, s := range td.Samples {
		if v, ok := strictFiniteFloat(s["value"]); isActiveSample(s) && s["value"] != nil && ok && v >= 0 {
			if mn := asString(s["metric_name"]); mn == "service_rss" || mn == "service_gpu_memory" {
				updateMaxInt64(pick(mn == "service_rss", &maxRSS, &maxGPU), int64(math.Round(v)))
			}
		}
	}
	therm := extractTuningBlockThermal(slot, td, washoutPolicy)
	noiseSig := tuning.NoiseSignalsFromMeasurementContext(asMap(td.Summary["measurement_context"]))
	noiseSig.ThermalThrottled = noiseSig.ThermalThrottled || therm.block.ThermalThrottled
	noiseAssess, sp := tuning.AssessNoise(noiseSig), extractTrialStartupObs(td)
	return &extractedTuningBlock{
		summary: TuningBlockSummary{
			Block: slot.Block, Side: slot.Side, WorkloadID: slot.WorkloadID, RunID: asString(td.Run["run_id"]),
			Path: blockDir, ConfigSHA256: obsCfgSHA, ConfigMatch: matchKind,
			DecodeTokensPerSecond: p50Pos(l07Vals), OutputTokensPerSecond: outputTPS,
			Passed: valPtr(pSum, tSum > 0), Total: valPtr(tSum, tSum > 0), PeakRSSBytes: maxRSS, PeakGPUMemoryBytes: maxGPU,
			NoiseStatus: noiseAssess.Status, NoiseReasons: noiseAssess.Reasons,
			ParamStatus: sp.status, ParamVerifiedCount: sp.verified, ParamObservedCount: sp.observedCnt,
			ParamMismatchCount: sp.mismatchCnt, ParamUnverifiedCount: sp.unverified, ParamMismatches: sp.mismatches,
			Thermal: &therm.block,
		},
		caseIDs: caseIDs, caseDecodeTPS: medByCase(decByCase), caseOutputTPS: medByCase(outByCase), caseQualities: caseQuals, startup: sp, thermal: therm,
	}, nil
}

func summarizeTuningQuality(blocks []*extractedTuningBlock, tol int64) TuningQualitySummary {
	var baseP, candP []float64
	var totalVal *int64
	for _, b := range blocks {
		if b.summary.Passed != nil && (b.summary.Side == "a" || b.summary.Side == "b") {
			dst := pick(b.summary.Side == "a", &baseP, &candP)
			*dst = append(*dst, float64(*b.summary.Passed))
		}
		if b.summary.Total != nil && totalVal == nil {
			totalVal = ptr(*b.summary.Total)
		}
	}
	baseMed, candMed := tuningMedianPtr(baseP), tuningMedianPtr(candP)
	var delta *float64
	regressed := false
	if baseMed != nil && candMed != nil {
		delta, regressed = ptr(*candMed-*baseMed), *candMed < *baseMed-float64(tol)
	}
	majority := func(side string) map[string]string {
		pass, seen := map[string]int{}, map[string]int{}
		for _, b := range blocks {
			if b.summary.Side == side {
				for cid, q := range b.caseQualities {
					seen[cid]++
					if strings.EqualFold(strings.TrimSpace(q), "pass") {
						pass[cid]++
					}
				}
			}
		}
		if len(seen) == 0 {
			return nil
		}
		out := make(map[string]string, len(seen))
		for cid, n := range seen {
			out[cid] = pick(pass[cid]*2 > n, "pass", "fail")
		}
		return out
	}
	return TuningQualitySummary{
		BasePassed: baseMed, CandPassed: candMed, Total: totalVal, DeltaPassed: delta,
		Tolerance: tol, Regression: regressed, PairedFlips: tuning.ComputePairedFlips(majority("a"), majority("b")),
	}
}

func buildTuningSide(role, cfgSHA string, cfg dict, side string, blocks []TuningBlockSummary) TuningSideSummary {
	var totalPtr, maxRSS, maxGPU *int64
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
			totalPtr = ptr(*b.Total)
		}
		if b.PeakRSSBytes != nil {
			updateMaxInt64(&maxRSS, *b.PeakRSSBytes)
		}
		if b.PeakGPUMemoryBytes != nil {
			updateMaxInt64(&maxGPU, *b.PeakGPUMemoryBytes)
		}
	}
	return TuningSideSummary{
		Role: role, ConfigSHA256: cfgSHA, ContextSize: intPtrOf(asMap(cfg["conditions"])["context_size"]),
		StartupArgs: stringSlice(asMap(cfg["engine"])["startup_args"]), BlockCount: cnt,
		PassedMedian: tuningMedianPtr(passedVals), Total: totalPtr, PeakRSSBytes: maxRSS, PeakGPUMemoryBytes: maxGPU,
	}
}
