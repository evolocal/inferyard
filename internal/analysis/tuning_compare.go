package analysis

import (
	"fmt"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

const (
	// TuningComparisonDefinition identifies a same-engine ABBA/ABABAB tuning comparison artifact.
	TuningComparisonDefinition = "tuning-comparison.v1"
	// DefaultTuningQualityTolerance is the default allowed passed-case drop before failing quality.
	DefaultTuningQualityTolerance int64 = 2
)

// TuningCompareOptions configures AnalyzeTuningComparison.
type TuningCompareOptions struct {
	AllowUnsealed       bool
	DriftTolP10         float64
	NoiseBandPct        float64
	QualityTieTolerance *int64
}

// TuningBlockSummary reports extracted per-block metrics and gate states in execution order.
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
	NoiseReasons          []string `json:"noise_reasons,omitempty"`
	ParamStatus           string   `json:"param_status"`
	ParamVerifiedCount    int64    `json:"param_verified_count"`
	ParamObservedCount    int64    `json:"param_observed_count"`
	ParamMismatchCount    int64    `json:"param_mismatch_count"`
	ParamUnverifiedCount  int64    `json:"param_unverified_count"`
	ParamMismatches       []string `json:"param_mismatches,omitempty"`
}

// TuningSideSummary summarizes aggregated baseline (a) or candidate (b) properties.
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

// TuningQualitySummary reports cross-block quality counts, regression gate, and paired flips.
type TuningQualitySummary struct {
	BasePassed  *float64            `json:"base_passed"`
	CandPassed  *float64            `json:"cand_passed"`
	Total       *int64              `json:"total"`
	DeltaPassed *float64            `json:"delta_passed"`
	Tolerance   int64               `json:"tolerance"`
	Regression  bool                `json:"regression"`
	PairedFlips *tuning.PairedFlips `json:"paired_flips,omitempty"`
}

// TuningStartupSummary aggregates startup_parameters verification across all blocks.
type TuningStartupSummary struct {
	Status          string   `json:"status"`
	TrialsVerified  int      `json:"trials_verified"`
	VerifiedCount   int64    `json:"verified_count"`
	ObservedCount   int64    `json:"observed_count"`
	MismatchCount   int64    `json:"mismatch_count"`
	UnverifiedCount int64    `json:"unverified_count"`
	Mismatches      []string `json:"mismatches,omitempty"`
}

// TuningComparisonResult is the structured output of a tuning-comparison.v1 analysis.
type TuningComparisonResult struct {
	SchemaVersion     int                        `json:"schema_version"`
	Definition        string                     `json:"definition"`
	PlanPath          string                     `json:"plan_path"`
	PlanSHA256        string                     `json:"plan_sha256"`
	ExperimentID      string                     `json:"experiment_id"`
	EngineFamily      string                     `json:"engine_family"`
	Model             map[string]any             `json:"model"`
	Bundle            map[string]any             `json:"bundle"`
	Schedule          string                     `json:"schedule"`
	SpeedMetric       string                     `json:"speed_metric"`
	SideA             TuningSideSummary          `json:"side_a"`
	SideB             TuningSideSummary          `json:"side_b"`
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

// AnalyzeTuningComparisonFromPaths reads a frozen tuning-comparison-plan.v1 and evaluates
// ordered block trial directories.
func AnalyzeTuningComparisonFromPaths(
	planPath string,
	blockDirs []string,
	opts TuningCompareOptions,
) (*TuningComparisonResult, error) {
	frozen, err := config.ReadFrozenTuningPlan(planPath)
	if err != nil {
		return nil, err
	}
	return AnalyzeTuningComparison(frozen, blockDirs, opts)
}

// AnalyzeTuningComparison reads each ordered block directory via ReadTrial, verifies it against
// its frozen slot, and computes ABBA/ABABAB statistics, gates, flips, and lossy classification.
func AnalyzeTuningComparison(
	frozen *config.FrozenTuningPlan,
	blockDirs []string,
	opts TuningCompareOptions,
) (*TuningComparisonResult, error) {
	if frozen == nil || frozen.Plan == nil {
		return nil, &ContractError{Field: "tuning_compare.plan", Reason: "frozen tuning plan is required"}
	}
	if len(blockDirs) != len(frozen.Slots) {
		return nil, &ContractError{
			Field:  "tuning_compare.blocks",
			Reason: fmt.Sprintf("schedule %s requires %d block directories, got %d", frozen.Schedule, len(frozen.Slots), len(blockDirs)),
		}
	}

	seenPaths := make(map[string]bool, len(blockDirs))
	seenRuns := make(map[string]bool, len(blockDirs))
	extracted := make([]*extractedTuningBlock, len(blockDirs))
	for i, rawDir := range blockDirs {
		resolved, err := evidence.ResolvePath(rawDir)
		if err != nil {
			return nil, err
		}
		if seenPaths[resolved] {
			return nil, &ContractError{
				Field:  fmt.Sprintf("tuning_compare.blocks[%d]", i),
				Reason: "duplicate_tuning_block: block directory repeated",
			}
		}
		seenPaths[resolved] = true

		td, err := ReadTrial(resolved, ReadTrialOptions{AllowUnsealed: opts.AllowUnsealed})
		if err != nil {
			return nil, err
		}
		if rid := asString(td.Run["run_id"]); rid != "" {
			if seenRuns[rid] {
				return nil, &ContractError{
					Field:  fmt.Sprintf("tuning_compare.blocks[%d]", i),
					Reason: fmt.Sprintf("duplicate_tuning_block: run_id %q repeated", rid),
				}
			}
			seenRuns[rid] = true
		}

		slot := frozen.Slots[i]
		slotCfg := frozen.ConfigA
		if slot.Side == "b" {
			slotCfg = frozen.ConfigB
		}
		blk, err := extractTuningBlock(slot, slotCfg, resolved, td)
		if err != nil {
			return nil, err
		}
		extracted[i] = blk
	}
	if err := validateTuningBlockCaseSets(extracted); err != nil {
		return nil, err
	}

	return evaluateExtractedTuningBlocks(frozen, extracted, opts), nil
}

func evaluateExtractedTuningBlocks(
	frozen *config.FrozenTuningPlan,
	extracted []*extractedTuningBlock,
	opts TuningCompareOptions,
) *TuningComparisonResult {
	speedMetric := selectUnifiedSpeedMetric(extracted)
	blocks := make([]TuningBlockSummary, len(extracted))
	for i, blk := range extracted {
		s := blk.summary
		if speedMetric == "decode_tokens_per_second" {
			s.SpeedTPS = s.DecodeTokensPerSecond
		} else {
			s.SpeedTPS = s.OutputTokensPerSecond
		}
		blocks[i] = s
	}

	noiseAssess := aggregateBlockNoise(blocks)
	startupSummary, candObsParams := aggregateBlockStartupParams(extracted)
	base1, cand, base2, pairedDeltas := buildABBASeriesInputs(frozen.Schedule, speedMetric, extracted, blocks)

	abbaRes := tuning.EvaluateABBA(tuning.ABBASeries{
		Base1:          base1,
		Cand:           cand,
		Base2:          base2,
		HigherIsBetter: true,
		PairedDeltas:   pairedDeltas,
		DriftTolP10:    opts.DriftTolP10,
		NoiseBandPct:   opts.NoiseBandPct,
		NoiseStatus:    noiseAssess.Status,
	})

	qualityTol := DefaultTuningQualityTolerance
	if opts.QualityTieTolerance != nil && *opts.QualityTieTolerance >= 0 {
		qualityTol = *opts.QualityTieTolerance
	}
	qualitySummary := summarizeTuningQuality(extracted, qualityTol)

	family := asString(frozen.Plan["engine_family"])
	candArgs := stringSlice(asMap(frozen.ConfigB["engine"])["startup_args"])
	lossy := tuning.ClassifyObserved(family, candArgs, candObsParams)

	verdict, reasons := applyTuningGates(abbaRes, startupSummary, noiseAssess, qualitySummary, lossy)
	lims := buildTuningLimitations(verdict, startupSummary, noiseAssess, abbaRes, lossy)

	return &TuningComparisonResult{
		SchemaVersion:     SchemaVersion,
		Definition:        TuningComparisonDefinition,
		PlanPath:          frozen.PlanPath,
		PlanSHA256:        asString(frozen.Plan["plan_sha256"]),
		ExperimentID:      asString(frozen.Plan["experiment_id"]),
		EngineFamily:      family,
		Model:             asMap(frozen.Plan["model"]),
		Bundle:            asMap(frozen.Plan["bundle"]),
		Schedule:          frozen.Schedule,
		SpeedMetric:       speedMetric,
		SideA:             buildSideSummary("baseline", frozen.ConfigASHA, frozen.ConfigA, "a", blocks),
		SideB:             buildSideSummary("candidate", frozen.ConfigBSHA, frozen.ConfigB, "b", blocks),
		Blocks:            blocks,
		PairedDeltas:      pairedDeltas,
		ABBA:              abbaRes,
		Quality:           qualitySummary,
		Lossy:             lossy,
		Noise:             noiseAssess,
		StartupParameters: startupSummary,
		Verdict:           verdict,
		Reasons:           reasons,
		Limitations:       lims,
	}
}

func selectUnifiedSpeedMetric(blocks []*extractedTuningBlock) string {
	if len(blocks) == 0 {
		return "output_tokens_per_second"
	}
	for _, b := range blocks {
		if b.summary.DecodeTokensPerSecond == nil || *b.summary.DecodeTokensPerSecond <= 0 {
			return "output_tokens_per_second"
		}
	}
	return "decode_tokens_per_second"
}

func buildABBASeriesInputs(
	schedule, speedMetric string,
	extracted []*extractedTuningBlock,
	blocks []TuningBlockSummary,
) (base1, cand, base2, pairedDeltas []float64) {
	appendSpeed := func(dst []float64, v *float64) []float64 {
		if v != nil && isValidPositiveSpeed(*v) {
			return append(dst, *v)
		}
		return dst
	}
	appendPairDelta := func(dst []float64, candV, baseV *float64) []float64 {
		if candV == nil || baseV == nil || !isValidPositiveSpeed(*candV) || !isValidPositiveSpeed(*baseV) {
			return dst
		}
		return append(dst, (*candV-*baseV)/(*baseV))
	}

	var pairs [][2]int
	switch schedule {
	case config.TuningScheduleABAB:
		if len(blocks) == 6 && len(extracted) == 6 {
			base1 = appendSpeed(base1, blocks[0].SpeedTPS)
			base1 = appendSpeed(base1, blocks[2].SpeedTPS)
			base2 = appendSpeed(base2, blocks[4].SpeedTPS)
			cand = appendSpeed(cand, blocks[1].SpeedTPS)
			cand = appendSpeed(cand, blocks[3].SpeedTPS)
			cand = appendSpeed(cand, blocks[5].SpeedTPS)
			pairs = [][2]int{{0, 1}, {2, 3}, {4, 5}}
		}
	default:
		if len(blocks) == 4 && len(extracted) == 4 {
			base1 = appendSpeed(base1, blocks[0].SpeedTPS)
			cand = appendSpeed(cand, blocks[1].SpeedTPS)
			cand = appendSpeed(cand, blocks[2].SpeedTPS)
			base2 = appendSpeed(base2, blocks[3].SpeedTPS)
			pairs = [][2]int{{0, 1}, {3, 2}}
		}
	}

	anyPerCase := false
	for _, pair := range pairs {
		baseMap := blockCaseSpeeds(extracted[pair[0]], speedMetric)
		candMap := blockCaseSpeeds(extracted[pair[1]], speedMetric)
		if len(baseMap) > 0 || len(candMap) > 0 {
			anyPerCase = true
		}
		pairedDeltas = appendPerCasePairDeltas(pairedDeltas, baseMap, candMap)
	}
	if !anyPerCase {
		for _, pair := range pairs {
			pairedDeltas = appendPairDelta(pairedDeltas, blocks[pair[1]].SpeedTPS, blocks[pair[0]].SpeedTPS)
		}
	}
	return base1, cand, base2, pairedDeltas
}

func summarizeTuningQuality(blocks []*extractedTuningBlock, tol int64) TuningQualitySummary {
	var basePassed, candPassed []float64
	var totalVal *int64
	for _, b := range blocks {
		if b.summary.Passed != nil {
			if b.summary.Side == "a" {
				basePassed = append(basePassed, float64(*b.summary.Passed))
			} else if b.summary.Side == "b" {
				candPassed = append(candPassed, float64(*b.summary.Passed))
			}
		}
		if b.summary.Total != nil && totalVal == nil {
			t := *b.summary.Total
			totalVal = &t
		}
	}

	var baseMed, candMed, delta *float64
	regressed := false
	if len(basePassed) > 0 {
		v := tuning.Percentile(basePassed, 0.50)
		baseMed = &v
	}
	if len(candPassed) > 0 {
		v := tuning.Percentile(candPassed, 0.50)
		candMed = &v
	}
	if baseMed != nil && candMed != nil {
		d := *candMed - *baseMed
		delta = &d
		if *candMed < *baseMed-float64(tol) {
			regressed = true
		}
	}

	baseCases := majorityCaseQualities(blocks, "a")
	candCases := majorityCaseQualities(blocks, "b")
	flips := tuning.ComputePairedFlips(baseCases, candCases)

	return TuningQualitySummary{
		BasePassed:  baseMed,
		CandPassed:  candMed,
		Total:       totalVal,
		DeltaPassed: delta,
		Tolerance:   tol,
		Regression:  regressed,
		PairedFlips: flips,
	}
}

func majorityCaseQualities(blocks []*extractedTuningBlock, side string) map[string]string {
	passCounts := map[string]int{}
	seenCounts := map[string]int{}
	for _, b := range blocks {
		if b.summary.Side != side {
			continue
		}
		for cid, q := range b.caseQualities {
			seenCounts[cid]++
			if strings.EqualFold(strings.TrimSpace(q), "pass") {
				passCounts[cid]++
			}
		}
	}
	if len(seenCounts) == 0 {
		return nil
	}
	out := make(map[string]string, len(seenCounts))
	for cid, total := range seenCounts {
		if passCounts[cid]*2 > total {
			out[cid] = "pass"
		} else {
			out[cid] = "fail"
		}
	}
	return out
}

func applyTuningGates(
	abba tuning.ABBAResult,
	startup TuningStartupSummary,
	noise tuning.NoiseAssessment,
	quality TuningQualitySummary,
	lossy tuning.LossyClassification,
) (string, []string) {
	verdict := abba.Verdict
	reasonSet := map[string]struct{}{}
	for _, r := range abba.Reasons {
		if r != "" {
			reasonSet[r] = struct{}{}
		}
	}

	if startup.MismatchCount > 0 {
		verdict = tuning.VerdictBlocked
		clear(reasonSet)
		reasonSet["startup_parameter_mismatch"] = struct{}{}
		if noise.Status == tuning.NoisePaused {
			reasonSet["noise_paused"] = struct{}{}
		}
	} else if verdict != tuning.VerdictBlocked && quality.Regression {
		verdict = tuning.VerdictFailed
		delete(reasonSet, "robust_win")
		delete(reasonSet, "within_noise_band")
		delete(reasonSet, "not_robust_win")
		reasonSet["quality_regression"] = struct{}{}
	}

	if lossy.Lossy {
		reasonSet["lossy_track"] = struct{}{}
	}
	if quality.PairedFlips != nil && quality.PairedFlips.NewFail > 0 {
		reasonSet["has_quality_flips"] = struct{}{}
	}
	return verdict, sortedKeys(reasonSet)
}
