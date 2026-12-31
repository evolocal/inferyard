package tuning

import (
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	NoiseClean                 = "clean"
	NoiseNoisy                 = "noisy"
	NoisePaused                = "paused"
	VerdictPassed              = "passed"
	VerdictLeaning             = "leaning"
	VerdictFailed              = "failed"
	VerdictBlocked             = "blocked"
	DefaultNoiseBandPct        = 3.0
	DefaultDriftTolP10         = 0.05
	pairedFlipsMaxNewFailCases = 10
	pairedSignTieThreshold     = 0.005
	pairedSignMinRate          = 0.55
)

type PairedFlips struct {
	ComparedCases int      `json:"compared_cases"`
	NewPass       int      `json:"new_pass"`
	NewFail       int      `json:"new_fail"`
	NetDelta      int      `json:"net_delta"`
	NewFailCases  []string `json:"new_fail_cases,omitempty"`
}

func ComputePairedFlips(baseCases, candCases map[string]string) *PairedFlips {
	if len(baseCases) == 0 || len(candCases) == 0 {
		return nil
	}
	var compared, newPass, newFail int
	var newFailCases []string
	for caseID, baseQ := range baseCases {
		candQ, ok := candCases[caseID]
		if !ok {
			continue
		}
		compared++
		bp, cp := strings.EqualFold(strings.TrimSpace(baseQ), "pass"), strings.EqualFold(strings.TrimSpace(candQ), "pass")
		if !bp && cp {
			newPass++
		} else if bp && !cp {
			newFail++
			newFailCases = append(newFailCases, caseID)
		}
	}
	if compared == 0 {
		return nil
	}
	sort.Strings(newFailCases)
	if len(newFailCases) > pairedFlipsMaxNewFailCases {
		newFailCases = newFailCases[:pairedFlipsMaxNewFailCases]
	}
	return &PairedFlips{ComparedCases: compared, NewPass: newPass, NewFail: newFail, NetDelta: newPass - newFail, NewFailCases: newFailCases}
}

func CaseQualitiesFromStudioReport(doc map[string]any, runIndex int) map[string]string {
	if doc == nil || runIndex < 0 {
		return nil
	}
	var run map[string]any
	if rawRuns, hasRuns := doc["runs"]; hasRuns {
		runs := asMapSlice(rawRuns)
		if runIndex >= len(runs) {
			return nil
		}
		run = runs[runIndex]
	} else if runIndex == 0 {
		run = doc
	} else {
		return nil
	}
	out := map[string]string{}
	for _, req := range asMapSlice(run["requests"]) {
		cid, q := strings.TrimSpace(strOf(req["case_id"])), strings.TrimSpace(strOf(req["quality"]))
		if cid != "" && q != "" {
			out[cid] = q
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

type NoiseSignals struct {
	PreemptRatio      *float64
	ExternalCPUMaxPct *float64
	SwapActivity      bool
	StableEnvironment *bool
	PortInterfered    bool
	ThermalThrottled  bool
}

type NoiseAssessment struct {
	Status  string   `json:"status"`
	Reasons []string `json:"reasons,omitempty"`
}

func CombineNoiseStatus(statuses ...string) string {
	best, rank := "", 0
	for _, raw := range statuses {
		switch strings.TrimSpace(raw) {
		case NoisePaused:
			return NoisePaused
		case NoiseNoisy:
			best, rank = NoiseNoisy, 2
		case NoiseClean:
			if rank < 1 {
				best, rank = NoiseClean, 1
			}
		}
	}
	return best
}

func AssessNoise(s NoiseSignals) NoiseAssessment {
	unstable := s.StableEnvironment != nil && !*s.StableEnvironment
	var paused, noisy []string
	if isFinitePtr(s.PreemptRatio) && *s.PreemptRatio > 0.20 {
		paused = append(paused, "preempt_above_20pct")
	}
	if s.PortInterfered {
		paused = append(paused, "port_interference")
	}
	if isFinitePtr(s.ExternalCPUMaxPct) && *s.ExternalCPUMaxPct >= 50.0 && unstable {
		paused = append(paused, "severe_external_cpu")
	}
	if len(paused) > 0 {
		sort.Strings(paused)
		return NoiseAssessment{Status: NoisePaused, Reasons: paused}
	}
	if isFinitePtr(s.PreemptRatio) && *s.PreemptRatio > 0.10 {
		noisy = append(noisy, "preempt_above_10pct")
	}
	if s.SwapActivity {
		noisy = append(noisy, "swap_activity")
	}
	if s.ThermalThrottled {
		noisy = append(noisy, "thermal_throttled")
	}
	if isFinitePtr(s.ExternalCPUMaxPct) && *s.ExternalCPUMaxPct >= 25.0 {
		noisy = append(noisy, "high_external_cpu")
	}
	if unstable {
		noisy = append(noisy, "unstable_environment")
	}
	if len(noisy) > 0 {
		sort.Strings(noisy)
		return NoiseAssessment{Status: NoiseNoisy, Reasons: noisy}
	}
	return NoiseAssessment{Status: NoiseClean}
}

func NoiseSignalsFromMeasurementContext(mc map[string]any) NoiseSignals {
	var sig NoiseSignals
	if env, ok := mc["environment"].(map[string]any); ok {
		if stable, ok := env["stable_observed_environment"].(bool); ok {
			sig.StableEnvironment = &stable
		}
		sig.SwapActivity = sig.SwapActivity || hasSwapActivityReason(env["reasons"])
	}
	if qual, ok := mc["environment_qualification"].(map[string]any); ok {
		sig.SwapActivity = sig.SwapActivity || hasSwapActivityReason(qual["reasons"])
	}
	if ext, ok := mc["external_cpu"].(map[string]any); ok {
		if maxPct, ok := asFiniteFloat64(ext["observed_max_percent"]); ok {
			sig.ExternalCPUMaxPct = &maxPct
		}
	}
	return sig
}

type TrialVerdictInput struct {
	BaseSpeed           *float64
	CandSpeed           *float64
	BasePassed          *int64
	CandPassed          *int64
	QualityTieTolerance int64
	NoiseBandPct        float64
	NoiseStatus         string
	ParamMismatchCount  int
	Lossy               bool
	Flips               *PairedFlips
}

type TrialVerdict struct {
	Verdict       string   `json:"verdict"`
	SpeedDeltaPct *float64 `json:"speed_delta_pct,omitempty"`
	Lossy         bool     `json:"lossy,omitempty"`
	Reasons       []string `json:"reasons,omitempty"`
}

func EvaluateTrialVerdict(in TrialVerdictInput) TrialVerdict {
	band, tol := normalizeNoiseBandPct(in.NoiseBandPct), max(in.QualityTieTolerance, int64(0))
	var speedDelta *float64
	nonFiniteDelta := false
	if isFinitePtr(in.BaseSpeed) && isFinitePtr(in.CandSpeed) && *in.BaseSpeed > 0 {
		if delta := (*in.CandSpeed - *in.BaseSpeed) / *in.BaseSpeed * 100.0; isFinite(delta) {
			speedDelta = floatPtr(delta)
		} else {
			nonFiniteDelta = true
		}
	}
	var verdict string
	var reasons []string
	switch {
	case in.ParamMismatchCount > 0:
		verdict, reasons = VerdictBlocked, []string{"startup_parameter_mismatch"}
	case in.NoiseStatus == NoisePaused:
		verdict, reasons = VerdictBlocked, []string{"noise_paused"}
	case in.BasePassed != nil && in.CandPassed != nil && *in.CandPassed < *in.BasePassed-tol:
		verdict, reasons = VerdictFailed, []string{"quality_regression"}
	case nonFiniteDelta:
		verdict, reasons = VerdictLeaning, []string{"nonfinite_speed_delta"}
	case speedDelta == nil:
		verdict, reasons = VerdictLeaning, []string{"missing_speed"}
	case *speedDelta <= -band:
		verdict, reasons = VerdictFailed, []string{"speed_regression"}
	case in.NoiseStatus == NoiseNoisy:
		verdict, reasons = VerdictLeaning, []string{"noisy_environment"}
	case math.Abs(*speedDelta) < band:
		verdict, reasons = VerdictLeaning, []string{"within_noise_band"}
	default:
		verdict, reasons = VerdictPassed, []string{"clear_speedup"}
	}
	if in.Lossy {
		reasons = append(reasons, "lossy_track")
	}
	if in.Flips != nil && in.Flips.NewFail > 0 {
		reasons = append(reasons, "has_quality_flips")
	}
	return TrialVerdict{Verdict: verdict, SpeedDeltaPct: speedDelta, Lossy: in.Lossy, Reasons: sortedUniqueStrings(reasons)}
}

func SpeedWithinNoiseBand(a, b, bandPct float64) bool {
	if !isFinite(a) || !isFinite(b) || math.IsNaN(bandPct) {
		return false
	}
	m := max(a, b)
	if m <= 0 {
		return false
	}
	rel := math.Abs(a-b) / m * 100.0
	return isFinite(rel) && rel < normalizeNoiseBandPct(bandPct)
}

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
	lo, hi := int(math.Floor(pos)), int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	return sorted[lo] + (pos-float64(lo))*(sorted[hi]-sorted[lo])
}

type ABBASeries struct {
	Base1          []float64
	Cand           []float64
	Base2          []float64
	HigherIsBetter bool
	PairedDeltas   []float64
	DriftTolP10    float64
	NoiseBandPct   float64
	NoiseStatus    string
	Washout        *ABBAWashoutSummary
}

type ABBAResult struct {
	Stable         bool                `json:"stable"`
	DriftP10       *float64            `json:"drift_p10,omitempty"`
	BaseMedian     *float64            `json:"base_median,omitempty"`
	CandMedian     *float64            `json:"cand_median,omitempty"`
	BaseP10        *float64            `json:"base_p10,omitempty"`
	BaseP90        *float64            `json:"base_p90,omitempty"`
	CandP10        *float64            `json:"cand_p10,omitempty"`
	CandP90        *float64            `json:"cand_p90,omitempty"`
	DeltaPct       *float64            `json:"delta_pct,omitempty"`
	RobustWin      bool                `json:"robust_win"`
	PairedSignRate *float64            `json:"paired_sign_rate,omitempty"`
	Washout        *ABBAWashoutSummary `json:"washout,omitempty"`
	Verdict        string              `json:"verdict"`
	Reasons        []string            `json:"reasons,omitempty"`
}

func EvaluateABBA(s ABBASeries) ABBAResult {
	band, driftTol := normalizeNoiseBandPct(s.NoiseBandPct), s.DriftTolP10
	if !isFinite(driftTol) || driftTol <= 0 {
		driftTol = DefaultDriftTolP10
	}
	base1, base2, cand := filterFinite(s.Base1), filterFinite(s.Base2), filterFinite(s.Cand)
	allBase := append(slices.Clone(base1), base2...)
	var res ABBAResult
	if len(base1) > 0 && len(base2) > 0 {
		b1p10, b2p10 := Percentile(base1, 0.10), Percentile(base2, 0.10)
		if mean := b1p10/2.0 + b2p10/2.0; mean > 0 && isFinite(mean) {
			if drift := math.Abs(b2p10-b1p10) / mean; isFinite(drift) {
				res.DriftP10, res.Stable = &drift, drift <= driftTol
			}
		}
	}
	if len(allBase) > 0 {
		res.BaseP10, res.BaseMedian, res.BaseP90 = floatPtr(Percentile(allBase, 0.10)), floatPtr(Percentile(allBase, 0.50)), floatPtr(Percentile(allBase, 0.90))
	}
	if len(cand) > 0 {
		res.CandP10, res.CandMedian, res.CandP90 = floatPtr(Percentile(cand, 0.10)), floatPtr(Percentile(cand, 0.50)), floatPtr(Percentile(cand, 0.90))
	}
	if res.BaseMedian != nil && res.CandMedian != nil && *res.BaseMedian > 0 {
		if delta := (*res.CandMedian - *res.BaseMedian) / *res.BaseMedian * 100.0; isFinite(delta) {
			res.DeltaPct = floatPtr(delta)
		}
	}
	if len(allBase) > 0 && len(cand) > 0 {
		if s.HigherIsBetter {
			thresh := *res.BaseP90
			if len(base1) > 0 && len(base2) > 0 {
				thresh = max(Percentile(base1, 0.90), Percentile(base2, 0.90))
			}
			res.RobustWin = *res.CandP10 > thresh
		} else {
			thresh := *res.BaseP10
			if len(base1) > 0 && len(base2) > 0 {
				thresh = min(Percentile(base1, 0.10), Percentile(base2, 0.10))
			}
			res.RobustWin = *res.CandP90 < thresh
		}
	}
	sum, count := 0.0, 0
	for _, d := range s.PairedDeltas {
		if !isFinite(d) {
			continue
		}
		count++
		if !s.HigherIsBetter {
			d = -d
		}
		if math.Abs(d) <= pairedSignTieThreshold {
			sum += 0.5
		} else if d > 0 {
			sum += 1.0
		}
	}
	if count > 0 {
		res.PairedSignRate = floatPtr(sum / float64(count))
	}
	res.Washout = s.Washout
	if s.NoiseStatus == NoisePaused {
		res.Verdict, res.Reasons = VerdictBlocked, []string{"noise_paused"}
		return res
	}
	var reasons []string
	if res.DeltaPct != nil {
		imp := *res.DeltaPct
		if !s.HigherIsBetter {
			imp = -imp
		}
		if imp <= -band {
			reasons = append(reasons, "performance_regression")
			if res.DriftP10 != nil && !res.Stable {
				reasons = append(reasons, "baseline_drift")
			}
			applyABBAWashoutGate(&res, s.Washout, &reasons)
			if (res.DriftP10 != nil && !res.Stable) || hasABBAThermalConfounder(s.Washout) {
				res.Verdict, res.Reasons = VerdictLeaning, sortedUniqueStrings(reasons)
				return res
			}
			res.Verdict, res.Reasons = VerdictFailed, sortedUniqueStrings(reasons)
			return res
		}
		if res.DriftP10 == nil {
			reasons = append(reasons, "incomplete_baseline")
		}
		if math.Abs(imp) < band {
			reasons = append(reasons, "within_noise_band")
		}
		if !res.RobustWin {
			reasons = append(reasons, "not_robust_win")
		}
	} else {
		reasons = append(reasons, "insufficient_samples")
	}
	if res.DriftP10 != nil && !res.Stable {
		reasons = append(reasons, "baseline_drift")
	}
	if s.NoiseStatus == NoiseNoisy {
		reasons = append(reasons, "noisy_environment")
	}
	if res.PairedSignRate != nil && *res.PairedSignRate < pairedSignMinRate {
		reasons = append(reasons, "sign_near_half")
	}
	applyABBAWashoutGate(&res, s.Washout, &reasons)
	if len(reasons) > 0 {
		res.Verdict, res.Reasons = VerdictLeaning, sortedUniqueStrings(reasons)
		return res
	}
	res.Verdict, res.Reasons = VerdictPassed, []string{"robust_win"}
	return res
}

func normalizeNoiseBandPct(b float64) float64 {
	if !isFinite(b) || b <= 0 {
		return DefaultNoiseBandPct
	}
	return b
}

func isFinite(v float64) bool     { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func isFinitePtr(v *float64) bool { return v != nil && isFinite(*v) }
func floatPtr(v float64) *float64 { return &v }
func strOf(v any) string          { s, _ := v.(string); return s }

func filterFinite(values []float64) []float64 {
	out := make([]float64, 0, len(values))
	for _, v := range values {
		if isFinite(v) {
			out = append(out, v)
		}
	}
	return out
}

func asMapSlice(raw any) []map[string]any {
	switch s := raw.(type) {
	case []map[string]any:
		return s
	case []any:
		out := make([]map[string]any, 0, len(s))
		for _, item := range s {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func hasSwapActivityReason(raw any) bool {
	isSwap := func(s string) bool {
		return s == "system_swap_activity" || strings.HasPrefix(s, "system_swap_activity:")
	}
	switch s := raw.(type) {
	case []string:
		return slices.ContainsFunc(s, isSwap)
	case []any:
		return slices.ContainsFunc(s, func(x any) bool { s, ok := x.(string); return ok && isSwap(s) })
	}
	return false
}

func asFiniteFloat64(raw any) (float64, bool) {
	var f float64
	switch v := raw.(type) {
	case float64:
		f = v
	case float32:
		f = float64(v)
	case int:
		f = float64(v)
	case int64:
		f = float64(v)
	case int32:
		f = float64(v)
	case uint:
		f = float64(v)
	case uint64:
		f = float64(v)
	case uint32:
		f = float64(v)
	case json.Number:
		var err error
		if f, err = strconv.ParseFloat(v.String(), 64); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return f, isFinite(f)
}
