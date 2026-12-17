package tuning

import (
	"math"
	"slices"
)

const (
	// DefaultDriftTolP10 is the default ABBA baseline P10 relative drift tolerance.
	DefaultDriftTolP10 = 0.05

	pairedSignTieThreshold = 0.005
	pairedSignMinRate      = 0.55
)

// Percentile computes the linear-interpolated q-quantile (q in [0, 1]) without mutating values.
func Percentile(values []float64, q float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	if len(sorted) == 1 || q <= 0 {
		return sorted[0]
	}
	if q >= 1 {
		return sorted[len(sorted)-1]
	}
	pos := q * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo] + frac*(sorted[hi]-sorted[lo])
}

// ABBASeries holds sample blocks and gates for multi-block ABBA comparison.
// PairedDeltas holds per-case relative deltas where positive values favor candidate
// (e.g. +0.05 for a 5% improvement); values within ±0.5% (0.005) count as ties (0.5).
type ABBASeries struct {
	Base1          []float64
	Cand           []float64
	Base2          []float64
	HigherIsBetter bool
	PairedDeltas   []float64
	DriftTolP10    float64
	NoiseBandPct   float64
	NoiseStatus    string
}

// ABBAResult reports quantiles, drift stability, robust win status, paired sign rate,
// and final tri-state verdict for an ABBA series.
// DeltaPct is always (CandMedian - BaseMedian) / BaseMedian * 100.
type ABBAResult struct {
	Stable         bool     `json:"stable"`
	DriftP10       *float64 `json:"drift_p10,omitempty"`
	BaseMedian     *float64 `json:"base_median,omitempty"`
	CandMedian     *float64 `json:"cand_median,omitempty"`
	BaseP10        *float64 `json:"base_p10,omitempty"`
	BaseP90        *float64 `json:"base_p90,omitempty"`
	CandP10        *float64 `json:"cand_p10,omitempty"`
	CandP90        *float64 `json:"cand_p90,omitempty"`
	DeltaPct       *float64 `json:"delta_pct,omitempty"`
	RobustWin      bool     `json:"robust_win"`
	PairedSignRate *float64 `json:"paired_sign_rate,omitempty"`
	Verdict        string   `json:"verdict"`
	Reasons        []string `json:"reasons,omitempty"`
}

// EvaluateABBA runs stability, quantile separation, paired-sign, and verdict analysis.
func EvaluateABBA(s ABBASeries) ABBAResult {
	band := normalizeNoiseBandPct(s.NoiseBandPct)
	driftTol := s.DriftTolP10
	if driftTol <= 0 || math.IsNaN(driftTol) || math.IsInf(driftTol, 0) {
		driftTol = DefaultDriftTolP10
	}

	base1 := filterFinite(s.Base1)
	base2 := filterFinite(s.Base2)
	cand := filterFinite(s.Cand)
	allBase := make([]float64, 0, len(base1)+len(base2))
	allBase = append(allBase, base1...)
	allBase = append(allBase, base2...)

	var res ABBAResult
	if len(base1) > 0 && len(base2) > 0 {
		b1p10 := Percentile(base1, 0.10)
		b2p10 := Percentile(base2, 0.10)
		mean := (b1p10 + b2p10) / 2.0
		if mean > 0 {
			drift := math.Abs(b2p10-b1p10) / mean
			res.DriftP10 = &drift
			res.Stable = drift <= driftTol
		}
	}

	if len(allBase) > 0 {
		res.BaseP10 = floatPtr(Percentile(allBase, 0.10))
		res.BaseMedian = floatPtr(Percentile(allBase, 0.50))
		res.BaseP90 = floatPtr(Percentile(allBase, 0.90))
	}
	if len(cand) > 0 {
		res.CandP10 = floatPtr(Percentile(cand, 0.10))
		res.CandMedian = floatPtr(Percentile(cand, 0.50))
		res.CandP90 = floatPtr(Percentile(cand, 0.90))
	}

	if res.BaseMedian != nil && res.CandMedian != nil && *res.BaseMedian > 0 {
		d := (*res.CandMedian - *res.BaseMedian) / *res.BaseMedian * 100.0
		res.DeltaPct = &d
	}

	if len(allBase) > 0 && len(cand) > 0 {
		if s.HigherIsBetter {
			threshold := *res.BaseP90
			if len(base1) > 0 && len(base2) > 0 {
				threshold = max(Percentile(base1, 0.90), Percentile(base2, 0.90))
			}
			res.RobustWin = *res.CandP10 > threshold
		} else {
			threshold := *res.BaseP10
			if len(base1) > 0 && len(base2) > 0 {
				threshold = min(Percentile(base1, 0.10), Percentile(base2, 0.10))
			}
			res.RobustWin = *res.CandP90 < threshold
		}
	}

	res.PairedSignRate = computePairedSignRate(s.PairedDeltas)

	if s.NoiseStatus == NoisePaused {
		res.Verdict = VerdictBlocked
		res.Reasons = []string{"noise_paused"}
		return res
	}

	reasonSet := make(map[string]struct{})
	addReason := func(r string) { reasonSet[r] = struct{}{} }

	if res.DeltaPct == nil {
		addReason("insufficient_samples")
		if res.DriftP10 != nil && !res.Stable {
			addReason("baseline_drift")
		}
		if s.NoiseStatus == NoiseNoisy {
			addReason("noisy_environment")
		}
		if res.PairedSignRate != nil && *res.PairedSignRate < pairedSignMinRate {
			addReason("sign_near_half")
		}
		res.Verdict = VerdictLeaning
		res.Reasons = sortedReasonSet(reasonSet)
		return res
	}

	improvePct := *res.DeltaPct
	if !s.HigherIsBetter {
		improvePct = -improvePct
	}

	if improvePct <= -band {
		addReason("performance_regression")
		if res.DriftP10 != nil && !res.Stable {
			addReason("baseline_drift")
		}
		res.Verdict = VerdictFailed
		res.Reasons = sortedReasonSet(reasonSet)
		return res
	}

	if res.DriftP10 != nil && !res.Stable {
		addReason("baseline_drift")
	} else if res.DriftP10 == nil {
		addReason("incomplete_baseline")
	}
	if s.NoiseStatus == NoiseNoisy {
		addReason("noisy_environment")
	}
	if math.Abs(improvePct) < band {
		addReason("within_noise_band")
	}
	if !res.RobustWin {
		addReason("not_robust_win")
	}
	if res.PairedSignRate != nil && *res.PairedSignRate < pairedSignMinRate {
		addReason("sign_near_half")
	}

	if len(reasonSet) > 0 {
		res.Verdict = VerdictLeaning
		res.Reasons = sortedReasonSet(reasonSet)
		return res
	}

	res.Verdict = VerdictPassed
	res.Reasons = []string{"robust_win"}
	return res
}

func computePairedSignRate(deltas []float64) *float64 {
	sum := 0.0
	count := 0
	for _, d := range deltas {
		if math.IsNaN(d) || math.IsInf(d, 0) {
			continue
		}
		count++
		absD := math.Abs(d)
		switch {
		case absD <= pairedSignTieThreshold:
			sum += 0.5
		case d > 0:
			sum += 1.0
		}
	}
	if count == 0 {
		return nil
	}
	rate := sum / float64(count)
	return &rate
}

func filterFinite(values []float64) []float64 {
	out := make([]float64, 0, len(values))
	for _, v := range values {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			out = append(out, v)
		}
	}
	return out
}
