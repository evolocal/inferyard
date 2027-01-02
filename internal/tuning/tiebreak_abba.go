package tuning

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"inferyard/internal/platforms"
)

const (
	DefaultCloseWinnerQualityTolerance = int64(2)

	TiebreakStatusConfirmed    = "confirmed"
	TiebreakStatusInconclusive = "inconclusive"
	TiebreakStatusBlocked      = "blocked"
	TiebreakStatusFailed       = "failed"
)

type CloseWinnerPolicy struct {
	Enabled             bool          `json:"enabled"`
	NoiseBandPct        float64       `json:"noise_band_pct,omitempty"`
	QualityTieTolerance int64         `json:"quality_tie_tolerance,omitempty"`
	DriftTolP10         float64       `json:"drift_tol_p10,omitempty"`
	Washout             WashoutPolicy `json:"washout"`
}

func DefaultCloseWinnerPolicy() CloseWinnerPolicy {
	return CloseWinnerPolicy{
		Enabled: true, NoiseBandPct: DefaultNoiseBandPct, QualityTieTolerance: DefaultCloseWinnerQualityTolerance,
		DriftTolP10: DefaultDriftTolP10, Washout: DefaultWashoutPolicy("quick"),
	}
}

func NormalizeCloseWinnerPolicy(p CloseWinnerPolicy) CloseWinnerPolicy {
	p.NoiseBandPct = normalizeNoiseBandPct(p.NoiseBandPct)
	p.QualityTieTolerance = max(p.QualityTieTolerance, int64(0))
	if !isFinite(p.DriftTolP10) || p.DriftTolP10 <= 0 {
		p.DriftTolP10 = DefaultDriftTolP10
	}
	if p.Washout.Disabled {
		p.Washout.MinSeconds, p.Washout.MaxSeconds = 0, 0
	}
	p.Washout = normalizeWashoutPolicy(p.Washout)
	return p
}

type CloseWinnerCandidate struct {
	ID            string
	Passed        *int64
	SpeedTPS      float64
	Lossy         bool
	NoiseStatus   string
	ParamMismatch int
}

func IsCloseTopTwo(a, b CloseWinnerCandidate, policy CloseWinnerPolicy) bool {
	if !policy.Enabled {
		return false
	}
	pol := NormalizeCloseWinnerPolicy(policy)
	if strings.TrimSpace(a.ID) == "" || strings.TrimSpace(b.ID) == "" || a.ID == b.ID ||
		a.Lossy != b.Lossy || a.ParamMismatch > 0 || b.ParamMismatch > 0 ||
		a.NoiseStatus == NoisePaused || b.NoiseStatus == NoisePaused ||
		!isFinite(a.SpeedTPS) || !isFinite(b.SpeedTPS) || a.SpeedTPS <= 0 || b.SpeedTPS <= 0 {
		return false
	}
	if a.Passed != nil && b.Passed != nil {
		diff := *a.Passed - *b.Passed
		if diff < 0 {
			diff = -diff
		}
		if diff > pol.QualityTieTolerance {
			return false
		}
	}
	return SpeedWithinNoiseBand(a.SpeedTPS, b.SpeedTPS, pol.NoiseBandPct)
}

type ABBATiebreakBlockSpec struct {
	Index                   int
	Block, Side, CandidateID string
}

type ABBATiebreakBlockObservation struct {
	RunID, RunPath, ReportPath string
	SpeedTPS, PeakMemory       *float64
	Passed, Total              *int64
	NoiseStatus                string
	NoiseReasons               []string
	ParamMismatch              int
	CaseSpeeds                 map[string]float64
	CaseQualities              map[string]string
}

type ABBATiebreakBlock struct {
	Block         string            `json:"block"`
	Side          string            `json:"side"`
	CandidateID   string            `json:"candidate_id"`
	RunID         string            `json:"run_id,omitempty"`
	RunPath       string            `json:"run_path,omitempty"`
	ReportPath    string            `json:"report_path,omitempty"`
	SpeedTPS      *float64          `json:"speed_tps,omitempty"`
	Passed        *int64            `json:"passed,omitempty"`
	Total         *int64            `json:"total,omitempty"`
	PeakMemory    *float64          `json:"peak_memory_bytes,omitempty"`
	NoiseStatus   string            `json:"noise_status,omitempty"`
	NoiseReasons  []string          `json:"noise_reasons,omitempty"`
	ParamMismatch int               `json:"param_mismatch_count,omitempty"`
	Thermal       *ABBAThermalBlock `json:"thermal,omitempty"`
}

type ABBATiebreakResult struct {
	Status          string              `json:"status"`
	CandidateAID    string              `json:"candidate_a_id"`
	CandidateBID    string              `json:"candidate_b_id"`
	SpeedMetric     string              `json:"speed_metric"`
	InitialDeltaPct *float64            `json:"initial_delta_pct,omitempty"`
	NoiseBandPct    float64             `json:"noise_band_pct"`
	WinnerSide      string              `json:"winner_side,omitempty"`
	WinnerID        string              `json:"winner_id,omitempty"`
	Flipped         bool                `json:"flipped,omitempty"`
	Verdict         string              `json:"verdict"`
	Reasons         []string            `json:"reasons,omitempty"`
	Noise           NoiseAssessment     `json:"noise"`
	PairedFlips     *PairedFlips        `json:"paired_flips,omitempty"`
	ABBA            ABBAResult          `json:"abba"`
	Blocks          []ABBATiebreakBlock `json:"blocks,omitempty"`
	StartedAt       string              `json:"started_at,omitempty"`
	FinishedAt      string              `json:"finished_at,omitempty"`
}

type ABBATiebreakRequest struct {
	CandidateAID, CandidateBID, SpeedMetric string
	InitialSpeedA, InitialSpeedB            *float64
	Policy                                  CloseWinnerPolicy
	Sampler                                 platforms.HostThermalSampler
	OwnSampler                              bool
	InitialThermal                          ThermalReading
	Clock                                   *WashoutClock
	Deadline                                time.Time
	OnEvent                                 func(stage, block, candidateID string)
	RunBlock                                func(ctx context.Context, spec ABBATiebreakBlockSpec) (ABBATiebreakBlockObservation, error)
}

func ABBATiebreakSchedule(candidateAID, candidateBID string) [4]ABBATiebreakBlockSpec {
	return [4]ABBATiebreakBlockSpec{
		{Index: 0, Block: "abba_a_1", Side: "a", CandidateID: candidateAID},
		{Index: 1, Block: "abba_b_1", Side: "b", CandidateID: candidateBID},
		{Index: 2, Block: "abba_b_2", Side: "b", CandidateID: candidateBID},
		{Index: 3, Block: "abba_a_2", Side: "a", CandidateID: candidateAID},
	}
}

func RunABBATiebreak(ctx context.Context, req ABBATiebreakRequest) (ABBATiebreakResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if req.RunBlock == nil {
		return ABBATiebreakResult{}, errors.New("abba tiebreak block runner is required")
	}
	pol := NormalizeCloseWinnerPolicy(req.Policy)
	clk := normalizeWashoutClock(req.Clock)
	startedUTC := clk.Now().UTC().Format(time.RFC3339Nano)

	activeSampler := req.Sampler
	if activeSampler == nil && req.OwnSampler && !pol.Washout.Disabled {
		owned := platforms.NewHostThermalSampler()
		defer owned.Close()
		activeSampler = owned
	}
	sample := func() ThermalReading {
		if activeSampler == nil {
			return ThermalReading{}
		}
		return thermalReadingFromPlatform(activeSampler.Sample(ctx))
	}

	specs := ABBATiebreakSchedule(req.CandidateAID, req.CandidateBID)
	var transitions []WashoutTransition
	refBaseline := req.InitialThermal
	if !refBaseline.Available {
		refBaseline = sample()
	}
	if !pol.Washout.Disabled {
		if req.OnEvent != nil {
			req.OnEvent("washout", specs[0].Block, specs[0].CandidateID)
		}
		preTr, preEnd, trErr := RunWashoutTransition(ctx, "screen", specs[0].Block, refBaseline, pol.Washout, activeSampler, &clk, req.Deadline)
		if trErr != nil {
			return ABBATiebreakResult{}, trErr
		}
		transitions = append(transitions, preTr)
		if preEnd.Available {
			refBaseline = preEnd
		}
	}

	throttleThresh := max(pol.Washout.FreqDropTolerancePct*2.0, DefaultThermalThrottleFreqDropPct)
	thermalBlocks, blockStartReadings := make([]ABBAThermalBlock, len(specs)), make([]ThermalReading, len(specs))
	observations, blocks := make([]ABBATiebreakBlockObservation, len(specs)), make([]ABBATiebreakBlock, len(specs))

	for i, sp := range specs {
		startR := refBaseline
		if i > 0 {
			if pol.Washout.Disabled {
				startR = sample()
			} else {
				if req.OnEvent != nil {
					req.OnEvent("washout", sp.Block, sp.CandidateID)
				}
				tr, trEnd, trErr := RunWashoutTransition(ctx, specs[i-1].Block, sp.Block, refBaseline, pol.Washout, activeSampler, &clk, req.Deadline)
				if trErr != nil {
					return ABBATiebreakResult{}, trErr
				}
				transitions, startR = append(transitions, tr), trEnd
			}
		}
		if req.OnEvent != nil {
			req.OnEvent("block", sp.Block, sp.CandidateID)
		}
		blockStarted := clk.Now().UTC()
		obs, runErr := req.RunBlock(ctx, sp)
		if runErr != nil {
			return ABBATiebreakResult{}, runErr
		}
		blockFinished, endR := clk.Now().UTC(), sample()
		observations[i], blockStartReadings[i] = obs, startR

		var deltaRef *float64
		freqDrop := FreqDropPct(endR, startR)
		if i > 0 {
			deltaRef = ThermalDeltaC(startR, refBaseline)
			freqDrop = maxOptFloat(maxOptFloat(FreqDropPct(startR, refBaseline), FreqDropPct(endR, refBaseline)), freqDrop)
		}
		tb := ABBAThermalBlock{
			Block: sp.Block, Side: sp.Side, StartedUTC: blockStarted.Format(time.RFC3339Nano), FinishedUTC: blockFinished.Format(time.RFC3339Nano),
			Start: ThermalSnapshotFromReading(startR), End: ThermalSnapshotFromReading(endR),
			PeakTempC: maxOptFloat(startR.PeakTempC, endR.PeakTempC), MinFreqHz: minOptFloat(startR.MedianFreqHz, endR.MedianFreqHz),
			DeltaFromRefTempC: deltaRef, FreqDropFromRefPct: freqDrop, ThermalThrottled: isFinitePtr(freqDrop) && *freqDrop > throttleThresh,
		}
		thermalBlocks[i] = tb
		blocks[i] = ABBATiebreakBlock{
			Block: sp.Block, Side: sp.Side, CandidateID: sp.CandidateID,
			RunID: obs.RunID, RunPath: obs.RunPath, ReportPath: obs.ReportPath,
			SpeedTPS: cloneFloatPtr(obs.SpeedTPS), Passed: cloneInt64Ptr(obs.Passed), Total: cloneInt64Ptr(obs.Total),
			PeakMemory: cloneFloatPtr(obs.PeakMemory), NoiseStatus: strings.TrimSpace(obs.NoiseStatus),
			NoiseReasons: sortedUniqueStrings(obs.NoiseReasons), ParamMismatch: max(obs.ParamMismatch, 0), Thermal: &tb,
		}
	}

	var washoutSummary *ABBAWashoutSummary
	if pol.Washout.Disabled {
		washoutSummary = &ABBAWashoutSummary{Policy: pol.Washout, Blocks: slices.Clone(thermalBlocks), Status: WashoutStatusSkipped, Reasons: []string{"washout_disabled"}}
	} else {
		washoutSummary = SummarizeABBAWashout(pol.Washout, refBaseline, thermalBlocks, blockStartReadings, transitions)
		for i := range blocks {
			if i < len(washoutSummary.Blocks) {
				cp := washoutSummary.Blocks[i]
				blocks[i].Thermal = &cp
			}
		}
	}

	res := EvaluateABBATiebreak(req, pol, observations, blocks, washoutSummary)
	res.StartedAt, res.FinishedAt = startedUTC, clk.Now().UTC().Format(time.RFC3339Nano)
	return res, nil
}

func EvaluateABBATiebreak(
	req ABBATiebreakRequest,
	pol CloseWinnerPolicy,
	observations []ABBATiebreakBlockObservation,
	blocks []ABBATiebreakBlock,
	washoutSummary *ABBAWashoutSummary,
) ABBATiebreakResult {
	pol = NormalizeCloseWinnerPolicy(pol)
	var initDelta *float64
	if isFinitePtr(req.InitialSpeedA) && isFinitePtr(req.InitialSpeedB) && *req.InitialSpeedA > 0 {
		if d := (*req.InitialSpeedB - *req.InitialSpeedA) / *req.InitialSpeedA * 100.0; isFinite(d) {
			initDelta = floatPtr(d)
		}
	}
	noise := combineTiebreakNoise(observations, washoutSummary)
	paramMismatches := 0
	for _, obs := range observations {
		paramMismatches += max(obs.ParamMismatch, 0)
	}
	a1, b1, b2, a2 := tiebreakBlockSpeeds(observations)
	deltasBOverA, deltasAOverB := tiebreakPairedDeltas(observations)
	evalBOverA := EvaluateABBA(ABBASeries{
		Base1: a1, Cand: append(slices.Clone(b1), b2...), Base2: a2, HigherIsBetter: true,
		PairedDeltas: deltasBOverA, DriftTolP10: pol.DriftTolP10, NoiseBandPct: pol.NoiseBandPct,
		NoiseStatus: noise.Status, Washout: washoutSummary,
	})
	evalAOverB := EvaluateABBA(ABBASeries{
		Base1: b1, Cand: append(slices.Clone(a1), a2...), Base2: b2, HigherIsBetter: true,
		PairedDeltas: deltasAOverB, DriftTolP10: pol.DriftTolP10, NoiseBandPct: pol.NoiseBandPct,
		NoiseStatus: noise.Status, Washout: washoutSummary,
	})
	aPassedMed, bPassedMed, flips := tiebreakQualitySummary(observations)

	out := ABBATiebreakResult{
		CandidateAID: req.CandidateAID, CandidateBID: req.CandidateBID, SpeedMetric: req.SpeedMetric,
		InitialDeltaPct: initDelta, NoiseBandPct: pol.NoiseBandPct,
		Noise: noise, PairedFlips: flips, ABBA: evalBOverA, Blocks: blocks,
	}
	if paramMismatches > 0 || noise.Status == NoisePaused {
		var reasons []string
		if paramMismatches > 0 {
			reasons = append(reasons, "startup_parameter_mismatch")
		}
		if noise.Status == NoisePaused {
			reasons = append(reasons, "noise_paused")
		}
		out.Status, out.Verdict, out.Reasons = TiebreakStatusBlocked, VerdictBlocked, sortedUniqueStrings(reasons)
		return out
	}
	confirm := func(side, id string, flipped bool, baseReasons []string) ABBATiebreakResult {
		reasons := slices.Clone(baseReasons)
		if flips != nil && flips.NewFail > 0 {
			reasons = append(reasons, "has_quality_flips")
		}
		out.Status, out.WinnerSide, out.WinnerID, out.Flipped = TiebreakStatusConfirmed, side, id, flipped
		out.Verdict, out.Reasons = VerdictPassed, sortedUniqueStrings(reasons)
		return out
	}
	if aPassedMed != nil && bPassedMed != nil {
		tol := float64(pol.QualityTieTolerance)
		if *bPassedMed > *aPassedMed+tol {
			return confirm("b", req.CandidateBID, true, []string{"abba_quality_win"})
		}
		if *aPassedMed > *bPassedMed+tol {
			return confirm("a", req.CandidateAID, false, []string{"abba_quality_win"})
		}
	}
	if evalBOverA.Verdict == VerdictPassed {
		return confirm("b", req.CandidateBID, true, evalBOverA.Reasons)
	}
	if evalAOverB.Verdict == VerdictPassed && evalBOverA.Stable {
		return confirm("a", req.CandidateAID, false, evalAOverB.Reasons)
	}
	var reasons []string
	appendNonReg := func(src []string) {
		for _, r := range src {
			if r != "performance_regression" {
				reasons = append(reasons, r)
			}
		}
	}
	if evalBOverA.Verdict == VerdictFailed {
		appendNonReg(evalAOverB.Reasons)
		appendNonReg(evalBOverA.Reasons)
		if len(reasons) == 0 {
			reasons = append(reasons, "not_robust_win")
		}
	} else {
		appendNonReg(evalBOverA.Reasons)
	}
	if evalBOverA.DriftP10 != nil && !evalBOverA.Stable {
		reasons = append(reasons, "baseline_drift")
	}
	if flips != nil && flips.NewFail > 0 {
		reasons = append(reasons, "has_quality_flips")
	}
	out.Status, out.Verdict, out.Reasons = TiebreakStatusInconclusive, VerdictLeaning, sortedUniqueStrings(reasons)
	return out
}

func cloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func combineTiebreakNoise(obs []ABBATiebreakBlockObservation, washout *ABBAWashoutSummary) NoiseAssessment {
	statuses := make([]string, 0, len(obs)+1)
	var pausedReasons, noisyReasons []string
	for _, o := range obs {
		st := strings.TrimSpace(o.NoiseStatus)
		statuses = append(statuses, st)
		if st == NoisePaused {
			pausedReasons = append(pausedReasons, o.NoiseReasons...)
		} else if st == NoiseNoisy {
			noisyReasons = append(noisyReasons, o.NoiseReasons...)
		}
	}
	if washout != nil && washout.ThermalThrottled {
		statuses = append(statuses, NoiseNoisy)
		noisyReasons = append(noisyReasons, "thermal_throttled")
	}
	switch CombineNoiseStatus(statuses...) {
	case NoisePaused:
		return NoiseAssessment{Status: NoisePaused, Reasons: sortedUniqueStrings(pausedReasons)}
	case NoiseNoisy:
		return NoiseAssessment{Status: NoiseNoisy, Reasons: sortedUniqueStrings(noisyReasons)}
	default:
		return NoiseAssessment{Status: NoiseClean}
	}
}

func tiebreakBlockSpeeds(obs []ABBATiebreakBlockObservation) (a1, b1, b2, a2 []float64) {
	pickPos := func(idx int) []float64 {
		if idx < len(obs) && isFinitePtr(obs[idx].SpeedTPS) && *obs[idx].SpeedTPS > 0 {
			return []float64{*obs[idx].SpeedTPS}
		}
		return nil
	}
	return pickPos(0), pickPos(1), pickPos(2), pickPos(3)
}

func tiebreakPairedDeltas(obs []ABBATiebreakBlockObservation) (bOverA, aOverB []float64) {
	if len(obs) < 4 {
		return nil, nil
	}
	pairs := [][2]int{{0, 1}, {3, 2}}
	addPair := func(aVal, bVal float64) {
		if isFinite(aVal) && isFinite(bVal) && aVal > 0 && bVal > 0 {
			bOverA = append(bOverA, (bVal-aVal)/aVal)
			aOverB = append(aOverB, (aVal-bVal)/bVal)
		}
	}
	anyPerCase := false
	for _, pair := range pairs {
		am, bm := obs[pair[0]].CaseSpeeds, obs[pair[1]].CaseSpeeds
		if len(am) == 0 || len(bm) == 0 {
			continue
		}
		keys := make([]string, 0, len(am))
		for k := range am {
			if _, ok := bm[k]; ok {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			anyPerCase = true
			addPair(am[k], bm[k])
		}
	}
	if !anyPerCase {
		for _, pair := range pairs {
			if isFinitePtr(obs[pair[0]].SpeedTPS) && isFinitePtr(obs[pair[1]].SpeedTPS) {
				addPair(*obs[pair[0]].SpeedTPS, *obs[pair[1]].SpeedTPS)
			}
		}
	}
	return bOverA, aOverB
}

func tiebreakQualitySummary(obs []ABBATiebreakBlockObservation) (aMed, bMed *float64, flips *PairedFlips) {
	if len(obs) < 4 {
		return nil, nil, nil
	}
	var aVals, bVals []float64
	collectPassed := func(dst *[]float64, idxs ...int) {
		for _, idx := range idxs {
			if obs[idx].Passed != nil {
				*dst = append(*dst, float64(*obs[idx].Passed))
			}
		}
	}
	collectPassed(&aVals, 0, 3)
	collectPassed(&bVals, 1, 2)
	if len(aVals) > 0 {
		aMed = floatPtr(Percentile(aVals, 0.50))
	}
	if len(bVals) > 0 {
		bMed = floatPtr(Percentile(bVals, 0.50))
	}
	majority := func(idxs ...int) map[string]string {
		pass, seen := map[string]int{}, map[string]int{}
		for _, idx := range idxs {
			for cid, q := range obs[idx].CaseQualities {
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
	return aMed, bMed, ComputePairedFlips(majority(0, 3), majority(1, 2))
}
