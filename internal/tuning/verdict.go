package tuning

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
)

const (
	// NoiseClean indicates no observed host or interference noise signals.
	NoiseClean = "clean"
	// NoiseNoisy indicates elevated interference that downgrades wins to leaning.
	NoiseNoisy = "noisy"
	// NoisePaused indicates severe interference that blocks any verdict.
	NoisePaused = "paused"

	// VerdictPassed indicates a clear, unblocked improvement outside noise bounds.
	VerdictPassed = "passed"
	// VerdictLeaning indicates an inconclusive or noise-degraded comparison.
	VerdictLeaning = "leaning"
	// VerdictFailed indicates a quality or speed regression beyond tolerances.
	VerdictFailed = "failed"
	// VerdictBlocked indicates parameter mismatch or severe noise preventing judgment.
	VerdictBlocked = "blocked"

	// DefaultNoiseBandPct is the default relative speed noise band in percent.
	DefaultNoiseBandPct = 3.0

	pairedFlipsMaxNewFailCases = 10
)

// PairedFlips summarizes case-level pass/fail flips between baseline and candidate runs.
type PairedFlips struct {
	ComparedCases int      `json:"compared_cases"`
	NewPass       int      `json:"new_pass"`
	NewFail       int      `json:"new_fail"`
	NetDelta      int      `json:"net_delta"`
	NewFailCases  []string `json:"new_fail_cases,omitempty"`
}

// ComputePairedFlips compares case-level quality outcomes for case IDs present in both maps.
// Only "pass" (case-insensitive) counts as passing. Returns nil if no common cases exist.
func ComputePairedFlips(baseCases, candCases map[string]string) *PairedFlips {
	if len(baseCases) == 0 || len(candCases) == 0 {
		return nil
	}
	compared, newPass, newFail := 0, 0, 0
	var newFailCases []string
	for caseID, baseQ := range baseCases {
		candQ, ok := candCases[caseID]
		if !ok {
			continue
		}
		compared++
		basePass := strings.EqualFold(strings.TrimSpace(baseQ), "pass")
		candPass := strings.EqualFold(strings.TrimSpace(candQ), "pass")
		switch {
		case !basePass && candPass:
			newPass++
		case basePass && !candPass:
			newFail++
			newFailCases = append(newFailCases, caseID)
		}
	}
	if compared == 0 {
		return nil
	}
	if len(newFailCases) > 0 {
		sort.Strings(newFailCases)
		if len(newFailCases) > pairedFlipsMaxNewFailCases {
			newFailCases = newFailCases[:pairedFlipsMaxNewFailCases]
		}
	}
	return &PairedFlips{
		ComparedCases: compared,
		NewPass:       newPass,
		NewFail:       newFail,
		NetDelta:      newPass - newFail,
		NewFailCases:  newFailCases,
	}
}

// CaseQualitiesFromStudioReport safely extracts case_id -> quality mappings from
// runs[runIndex].requests[] in a studio-report.v1 / studio.json document.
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
	requests := asMapSlice(run["requests"])
	if len(requests) == 0 {
		return nil
	}
	out := make(map[string]string, len(requests))
	for _, req := range requests {
		caseID, okID := req["case_id"].(string)
		quality, okQ := req["quality"].(string)
		caseID = strings.TrimSpace(caseID)
		quality = strings.TrimSpace(quality)
		if !okID || !okQ || caseID == "" || quality == "" {
			continue
		}
		out[caseID] = quality
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NoiseSignals bundles host-environment and runtime interference observations.
type NoiseSignals struct {
	PreemptRatio      *float64
	ExternalCPUMaxPct *float64
	SwapActivity      bool
	StableEnvironment *bool
	PortInterfered    bool
	ThermalThrottled  bool
}

// NoiseAssessment is the tri-state interference classification with sorted reasons.
type NoiseAssessment struct {
	Status  string   `json:"status"`
	Reasons []string `json:"reasons,omitempty"`
}

// CombineNoiseStatus returns the most severe recognized noise status among
// statuses (paused > noisy > clean), or "" when none is set.
func CombineNoiseStatus(statuses ...string) string {
	best := ""
	bestRank := 0
	for _, raw := range statuses {
		s := strings.TrimSpace(raw)
		rank := 0
		switch s {
		case NoisePaused:
			return NoisePaused
		case NoiseNoisy:
			rank = 2
		case NoiseClean:
			rank = 1
		}
		if rank > bestRank {
			bestRank = rank
			best = s
		}
	}
	return best
}

// AssessNoise classifies interference signals into clean, noisy, or paused.
func AssessNoise(s NoiseSignals) NoiseAssessment {
	unstableEnv := s.StableEnvironment != nil && !*s.StableEnvironment

	var pausedReasons []string
	if isFinitePtr(s.PreemptRatio) && *s.PreemptRatio > 0.20 {
		pausedReasons = append(pausedReasons, "preempt_above_20pct")
	}
	if s.PortInterfered {
		pausedReasons = append(pausedReasons, "port_interference")
	}
	if isFinitePtr(s.ExternalCPUMaxPct) && *s.ExternalCPUMaxPct >= 50.0 && unstableEnv {
		pausedReasons = append(pausedReasons, "severe_external_cpu")
	}
	if len(pausedReasons) > 0 {
		sort.Strings(pausedReasons)
		return NoiseAssessment{Status: NoisePaused, Reasons: pausedReasons}
	}

	var noisyReasons []string
	if isFinitePtr(s.PreemptRatio) && *s.PreemptRatio > 0.10 {
		noisyReasons = append(noisyReasons, "preempt_above_10pct")
	}
	if s.SwapActivity {
		noisyReasons = append(noisyReasons, "swap_activity")
	}
	if s.ThermalThrottled {
		noisyReasons = append(noisyReasons, "thermal_throttled")
	}
	if isFinitePtr(s.ExternalCPUMaxPct) && *s.ExternalCPUMaxPct >= 25.0 {
		noisyReasons = append(noisyReasons, "high_external_cpu")
	}
	if unstableEnv {
		noisyReasons = append(noisyReasons, "unstable_environment")
	}
	if len(noisyReasons) > 0 {
		sort.Strings(noisyReasons)
		return NoiseAssessment{Status: NoiseNoisy, Reasons: noisyReasons}
	}
	return NoiseAssessment{Status: NoiseClean}
}

// NoiseSignalsFromMeasurementContext extracts NoiseSignals from an
// internal/analysis.MeasurementContext JSON map without guessing undocumented keys.
func NoiseSignalsFromMeasurementContext(mc map[string]any) NoiseSignals {
	var sig NoiseSignals
	if mc == nil {
		return sig
	}
	if env, ok := mc["environment"].(map[string]any); ok {
		if stable, okBool := env["stable_observed_environment"].(bool); okBool {
			v := stable
			sig.StableEnvironment = &v
		}
		if hasSwapActivityReason(env["reasons"]) {
			sig.SwapActivity = true
		}
	}
	if qual, ok := mc["environment_qualification"].(map[string]any); ok {
		if hasSwapActivityReason(qual["reasons"]) {
			sig.SwapActivity = true
		}
	}
	if ext, ok := mc["external_cpu"].(map[string]any); ok {
		if maxPct, okFloat := asFiniteFloat64(ext["observed_max_percent"]); okFloat {
			v := maxPct
			sig.ExternalCPUMaxPct = &v
		}
	}
	return sig
}

// TrialVerdictInput configures a single candidate-vs-baseline verdict evaluation.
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

// TrialVerdict is the evaluated outcome of a single tuning candidate against baseline.
type TrialVerdict struct {
	Verdict       string   `json:"verdict"`
	SpeedDeltaPct *float64 `json:"speed_delta_pct,omitempty"`
	Lossy         bool     `json:"lossy,omitempty"`
	Reasons       []string `json:"reasons,omitempty"`
}

// EvaluateTrialVerdict applies gated single-variant vs baseline decision rules.
func EvaluateTrialVerdict(in TrialVerdictInput) TrialVerdict {
	band := normalizeNoiseBandPct(in.NoiseBandPct)
	tol := max(in.QualityTieTolerance, int64(0))

	var speedDelta *float64
	if isFinitePtr(in.BaseSpeed) && isFinitePtr(in.CandSpeed) && *in.BaseSpeed > 0 {
		d := (*in.CandSpeed - *in.BaseSpeed) / *in.BaseSpeed * 100.0
		speedDelta = &d
	}

	reasonSet := make(map[string]struct{})
	addReason := func(r string) {
		if r != "" {
			reasonSet[r] = struct{}{}
		}
	}

	var verdict string
	switch {
	case in.ParamMismatchCount > 0:
		verdict = VerdictBlocked
		addReason("startup_parameter_mismatch")
	case in.NoiseStatus == NoisePaused:
		verdict = VerdictBlocked
		addReason("noise_paused")
	case in.BasePassed != nil && in.CandPassed != nil && *in.CandPassed < *in.BasePassed-tol:
		verdict = VerdictFailed
		addReason("quality_regression")
	case speedDelta == nil:
		verdict = VerdictLeaning
		addReason("missing_speed")
	case *speedDelta <= -band:
		verdict = VerdictFailed
		addReason("speed_regression")
	case in.NoiseStatus == NoiseNoisy:
		verdict = VerdictLeaning
		addReason("noisy_environment")
	case math.Abs(*speedDelta) < band:
		verdict = VerdictLeaning
		addReason("within_noise_band")
	default:
		verdict = VerdictPassed
		addReason("clear_speedup")
	}

	if in.Lossy {
		addReason("lossy_track")
	}
	if in.Flips != nil && in.Flips.NewFail > 0 {
		addReason("has_quality_flips")
	}

	return TrialVerdict{
		Verdict:       verdict,
		SpeedDeltaPct: speedDelta,
		Lossy:         in.Lossy,
		Reasons:       sortedReasonSet(reasonSet),
	}
}

// SpeedWithinNoiseBand reports whether two speeds lie within bandPct percent of their maximum.
func SpeedWithinNoiseBand(a, b, bandPct float64) bool {
	if math.IsNaN(a) || math.IsNaN(b) || math.IsInf(a, 0) || math.IsInf(b, 0) || math.IsNaN(bandPct) {
		return false
	}
	band := normalizeNoiseBandPct(bandPct)
	m := max(a, b)
	if m <= 0 {
		return false
	}
	return math.Abs(a-b)/m*100.0 < band
}

func normalizeNoiseBandPct(bandPct float64) float64 {
	if bandPct <= 0 || math.IsNaN(bandPct) || math.IsInf(bandPct, 0) {
		return DefaultNoiseBandPct
	}
	return bandPct
}

func isFinitePtr(v *float64) bool {
	return v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0)
}

func floatPtr(v float64) *float64 {
	return &v
}

func sortedReasonSet(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for r := range set {
		out = append(out, r)
	}
	sort.Strings(out)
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
	default:
		return nil
	}
}

func hasSwapActivityReason(raw any) bool {
	isSwap := func(s string) bool {
		return s == "system_swap_activity" || strings.HasPrefix(s, "system_swap_activity:")
	}
	switch s := raw.(type) {
	case []string:
		for _, item := range s {
			if isSwap(item) {
				return true
			}
		}
	case []any:
		for _, item := range s {
			if str, ok := item.(string); ok && isSwap(str) {
				return true
			}
		}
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
		parsed, err := strconv.ParseFloat(v.String(), 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}
