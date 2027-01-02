package tuning

import (
	"slices"
	"sort"
	"strings"
)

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

	confounders := tiebreakConfounderReasons(noise, evalBOverA, washoutSummary)
	confirm := func(side, id string, flipped bool, baseReasons []string) ABBATiebreakResult {
		reasons := slices.Clone(baseReasons)
		if flips != nil && flips.NewFail > 0 {
			reasons = append(reasons, "has_quality_flips")
		}
		out.Status, out.WinnerSide, out.WinnerID, out.Flipped = TiebreakStatusConfirmed, side, id, flipped
		out.Verdict, out.Reasons = VerdictPassed, sortedUniqueStrings(reasons)
		return out
	}
	inconclusive := func(reasons []string) ABBATiebreakResult {
		if flips != nil && flips.NewFail > 0 {
			reasons = append(reasons, "has_quality_flips")
		}
		out.Status, out.Verdict, out.Reasons = TiebreakStatusInconclusive, VerdictLeaning, sortedUniqueStrings(reasons)
		return out
	}

	if aPassedMed != nil && bPassedMed != nil {
		tol := float64(pol.QualityTieTolerance)
		if *bPassedMed > *aPassedMed+tol || *aPassedMed > *bPassedMed+tol {
			if len(confounders) > 0 {
				return inconclusive(append(slices.Clone(confounders), "abba_quality_win"))
			}
			if *bPassedMed > *aPassedMed+tol {
				return confirm("b", req.CandidateBID, true, []string{"abba_quality_win"})
			}
			return confirm("a", req.CandidateAID, false, []string{"abba_quality_win"})
		}
	}

	completeSpeeds := len(a1) == 1 && len(b1) == 1 && len(b2) == 1 && len(a2) == 1
	if !completeSpeeds {
		return inconclusive(append(slices.Clone(confounders), "insufficient_samples"))
	}
	if len(confounders) == 0 {
		if evalBOverA.Verdict == VerdictPassed {
			return confirm("b", req.CandidateBID, true, evalBOverA.Reasons)
		}
		if evalAOverB.Verdict == VerdictPassed && evalBOverA.Stable {
			return confirm("a", req.CandidateAID, false, evalAOverB.Reasons)
		}
	}

	reasons := slices.Clone(confounders)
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
	return inconclusive(reasons)
}

func tiebreakConfounderReasons(noise NoiseAssessment, evalBOverA ABBAResult, washout *ABBAWashoutSummary) []string {
	var reasons []string
	if noise.Status == NoiseNoisy {
		reasons = append(reasons, "noisy_environment")
	}
	if evalBOverA.DriftP10 != nil && !evalBOverA.Stable {
		reasons = append(reasons, "baseline_drift")
	}
	if washout != nil && !washout.Policy.Disabled {
		reasons = append(reasons, abbaWashoutConfounderReasons(washout)...)
		if washout.Status == WashoutStatusTimedOut || slices.Contains(washout.Reasons, "washout_timed_out") {
			reasons = append(reasons, "washout_timed_out")
		} else if washout.Status != WashoutStatusSettled && washout.Status != WashoutStatusFixedCooldown && washout.Status != WashoutStatusSkipped && len(reasons) == 0 {
			reasons = append(reasons, "washout_unsettled")
		}
	}
	return sortedUniqueStrings(reasons)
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
