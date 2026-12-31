package tuning

import (
	"context"
	"math"
	"path"
	"slices"
	"strings"
	"time"

	"inferyard/internal/platforms"
)

const (
	DefaultWashoutQuickMinSeconds      = 5.0
	DefaultWashoutQuickMaxSeconds      = 30.0
	DefaultWashoutThoroughMinSeconds   = 10.0
	DefaultWashoutThoroughMaxSeconds   = 60.0
	DefaultWashoutPollIntervalSeconds  = 2.0
	DefaultWashoutTempToleranceC       = 3.0
	DefaultWashoutFreqDropTolerancePct = 5.0
	DefaultThermalThrottleFreqDropPct  = 10.0

	WashoutStatusSettled       = "settled"
	WashoutStatusFixedCooldown = "fixed_cooldown"
	WashoutStatusTimedOut      = "timed_out"
	WashoutStatusUnsettled     = "unsettled"
	WashoutStatusCarryover     = "thermal_carryover"
	WashoutStatusThrottled     = "thermal_throttled"
	WashoutStatusSkipped       = "skipped"
)

type WashoutPolicy struct {
	MinSeconds           float64 `json:"min_seconds"`
	MaxSeconds           float64 `json:"max_seconds"`
	PollIntervalSeconds  float64 `json:"poll_interval_seconds,omitempty"`
	TempToleranceC       float64 `json:"temp_tolerance_c"`
	FreqDropTolerancePct float64 `json:"freq_drop_tolerance_pct"`
	Disabled             bool    `json:"disabled,omitempty"`
}

type WashoutClock struct {
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

type ThermalSnapshot struct {
	Source          string   `json:"source,omitempty"`
	PeakTempC       *float64 `json:"peak_temp_c,omitempty"`
	MedianFreqHz    *float64 `json:"median_freq_hz,omitempty"`
	TempSensorCount int      `json:"temp_sensor_count,omitempty"`
	FreqSensorCount int      `json:"freq_sensor_count,omitempty"`
}

type WashoutTransition struct {
	FromBlock          string   `json:"from_block"`
	ToBlock            string   `json:"to_block"`
	Status             string   `json:"status"`
	WaitedSeconds      float64  `json:"waited_seconds"`
	SensorsAvailable   bool     `json:"sensors_available"`
	StartTempC         *float64 `json:"start_temp_c,omitempty"`
	EndTempC           *float64 `json:"end_temp_c,omitempty"`
	BaselineTempC      *float64 `json:"baseline_temp_c,omitempty"`
	DeltaFromBaselineC *float64 `json:"delta_from_baseline_c,omitempty"`
	StartFreqHz        *float64 `json:"start_freq_hz,omitempty"`
	EndFreqHz          *float64 `json:"end_freq_hz,omitempty"`
	BaselineFreqHz     *float64 `json:"baseline_freq_hz,omitempty"`
	FreqDropPct        *float64 `json:"freq_drop_pct,omitempty"`
	Reasons            []string `json:"reasons,omitempty"`
}

type ABBAThermalBlock struct {
	Block              string           `json:"block"`
	Side               string           `json:"side"`
	StartedUTC         string           `json:"started_utc,omitempty"`
	FinishedUTC        string           `json:"finished_utc,omitempty"`
	ObservedGapSeconds *float64         `json:"observed_gap_seconds,omitempty"`
	Start              *ThermalSnapshot `json:"start,omitempty"`
	End                *ThermalSnapshot `json:"end,omitempty"`
	PeakTempC          *float64         `json:"peak_temp_c,omitempty"`
	MinFreqHz          *float64         `json:"min_freq_hz,omitempty"`
	DeltaFromRefTempC  *float64         `json:"delta_from_ref_temp_c,omitempty"`
	FreqDropFromRefPct *float64         `json:"freq_drop_from_ref_pct,omitempty"`
	ThermalThrottled   bool             `json:"thermal_throttled,omitempty"`
}

type ABBAWashoutSummary struct {
	Policy               WashoutPolicy       `json:"policy"`
	ReferenceBaseline    *ThermalSnapshot    `json:"reference_baseline,omitempty"`
	Blocks               []ABBAThermalBlock  `json:"blocks,omitempty"`
	Transitions          []WashoutTransition `json:"transitions,omitempty"`
	TotalWaitedSeconds   float64             `json:"total_waited_seconds"`
	SensorsAvailable     bool                `json:"sensors_available"`
	MaxTempDeltaC        *float64            `json:"max_temp_delta_c,omitempty"`
	BaseToBaseTempDeltaC *float64            `json:"base_to_base_temp_delta_c,omitempty"`
	CandVsBaseTempDeltaC *float64            `json:"cand_vs_base_temp_delta_c,omitempty"`
	MaxFreqDropPct       *float64            `json:"max_freq_drop_pct,omitempty"`
	ThermalThrottled     bool                `json:"thermal_throttled,omitempty"`
	CarryoverDetected    bool                `json:"carryover_detected,omitempty"`
	FreqDropExceeded     bool                `json:"freq_drop_exceeded,omitempty"`
	IncompleteEvidence   bool                `json:"incomplete_evidence,omitempty"`
	ShortGapDetected     bool                `json:"short_gap_detected,omitempty"`
	AllSettled           bool                `json:"all_settled"`
	Status               string              `json:"status"`
	Reasons              []string            `json:"reasons,omitempty"`
}

func DefaultWashoutPolicy(mode string) WashoutPolicy {
	p := WashoutPolicy{
		MinSeconds: DefaultWashoutQuickMinSeconds, MaxSeconds: DefaultWashoutQuickMaxSeconds,
		PollIntervalSeconds: DefaultWashoutPollIntervalSeconds, TempToleranceC: DefaultWashoutTempToleranceC,
		FreqDropTolerancePct: DefaultWashoutFreqDropTolerancePct,
	}
	if strings.EqualFold(strings.TrimSpace(mode), "thorough") {
		p.MinSeconds, p.MaxSeconds = DefaultWashoutThoroughMinSeconds, DefaultWashoutThoroughMaxSeconds
	}
	return p
}

func normalizeWashoutPolicy(p WashoutPolicy) WashoutPolicy {
	if !isFinite(p.MinSeconds) || p.MinSeconds < 0 {
		p.MinSeconds = 0
	}
	if !isFinite(p.MaxSeconds) || p.MaxSeconds < 0 {
		p.MaxSeconds = 0
	}
	if p.MaxSeconds > 0 && p.MaxSeconds < p.MinSeconds {
		p.MaxSeconds = p.MinSeconds
	}
	if !isFinite(p.PollIntervalSeconds) || p.PollIntervalSeconds <= 0 {
		p.PollIntervalSeconds = DefaultWashoutPollIntervalSeconds
	} else if p.PollIntervalSeconds < 0.5 {
		p.PollIntervalSeconds = 0.5
	}
	if !isFinite(p.TempToleranceC) || p.TempToleranceC <= 0 {
		p.TempToleranceC = DefaultWashoutTempToleranceC
	}
	if !isFinite(p.FreqDropTolerancePct) || p.FreqDropTolerancePct <= 0 {
		p.FreqDropTolerancePct = DefaultWashoutFreqDropTolerancePct
	}
	return p
}

func ResolveWashoutPolicy(mode string, opts AutoTuneOptions) WashoutPolicy {
	p := DefaultWashoutPolicy(mode)
	if opts.NoWashout {
		p.Disabled, p.MinSeconds, p.MaxSeconds = true, 0, 0
		return normalizeWashoutPolicy(p)
	}
	if isFinitePtr(opts.WashoutMinSeconds) && *opts.WashoutMinSeconds >= 0 {
		p.MinSeconds = *opts.WashoutMinSeconds
	}
	if isFinitePtr(opts.WashoutMaxSeconds) && *opts.WashoutMaxSeconds >= 0 {
		p.MaxSeconds = *opts.WashoutMaxSeconds
	}
	if isFinitePtr(opts.WashoutTempToleranceC) && *opts.WashoutTempToleranceC > 0 {
		p.TempToleranceC = *opts.WashoutTempToleranceC
	}
	return normalizeWashoutPolicy(p)
}

func normalizeWashoutClock(clock *WashoutClock) WashoutClock {
	out := WashoutClock{
		Now: time.Now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			if d <= 0 {
				return ctx.Err()
			}
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		},
	}
	if clock != nil {
		if clock.Now != nil {
			out.Now = clock.Now
		}
		if clock.Sleep != nil {
			out.Sleep = clock.Sleep
		}
	}
	return out
}

func cloneFloatPtr(v *float64) *float64 {
	if !isFinitePtr(v) {
		return nil
	}
	return floatPtr(*v)
}

type ThermalReading struct {
	Available       bool               `json:"available"`
	Source          string             `json:"source,omitempty"`
	PeakTempC       *float64           `json:"peak_temp_c,omitempty"`
	SensorTemps     map[string]float64 `json:"sensor_temps,omitempty"`
	TempSensorCount int                `json:"temp_sensor_count,omitempty"`
	MedianFreqHz    *float64           `json:"median_freq_hz,omitempty"`
	SensorFreqs     map[string]float64 `json:"sensor_freqs,omitempty"`
	FreqSensorCount int                `json:"freq_sensor_count,omitempty"`
}

func LinuxFreqPolicyKey(source string) (string, bool) {
	clean := strings.TrimSpace(strings.ReplaceAll(source, `\`, "/"))
	if strings.HasSuffix(clean, "/cpuinfo_cur_freq") {
		return path.Dir(clean), true
	}
	if strings.HasSuffix(clean, "/scaling_cur_freq") {
		return path.Dir(clean), false
	}
	return clean, true
}

func NewThermalReading(source string, temps map[string]float64, freqs map[string]float64) ThermalReading {
	var cleanTemps map[string]float64
	var peakTemp *float64
	for rawKey, val := range temps {
		key := strings.TrimSpace(rawKey)
		if key == "" || !isFinite(val) || val < -273.15 || val > 200.0 {
			continue
		}
		if cleanTemps == nil {
			cleanTemps = make(map[string]float64, len(temps))
		}
		cleanTemps[key] = val
		if peakTemp == nil || val > *peakTemp {
			peakTemp = floatPtr(val)
		}
	}
	var cleanFreqs map[string]float64
	var freqVals []float64
	for rawKey, val := range freqs {
		key := strings.TrimSpace(rawKey)
		if key == "" || !isFinite(val) || val <= 0 {
			continue
		}
		if cleanFreqs == nil {
			cleanFreqs = make(map[string]float64, len(freqs))
		}
		cleanFreqs[key] = val
		freqVals = append(freqVals, val)
	}
	var medianFreq *float64
	if len(freqVals) > 0 {
		slices.Sort(freqVals)
		mid := len(freqVals) / 2
		if len(freqVals)%2 == 1 {
			medianFreq = floatPtr(freqVals[mid])
		} else {
			medianFreq = floatPtr((freqVals[mid-1] + freqVals[mid]) / 2.0)
		}
	}
	if len(cleanTemps) == 0 && len(cleanFreqs) == 0 {
		return ThermalReading{}
	}
	return ThermalReading{
		Available:       true,
		Source:          strings.TrimSpace(source),
		PeakTempC:       peakTemp,
		SensorTemps:     cleanTemps,
		TempSensorCount: len(cleanTemps),
		MedianFreqHz:    medianFreq,
		SensorFreqs:     cleanFreqs,
		FreqSensorCount: len(cleanFreqs),
	}
}

func thermalReadingFromPlatform(r platforms.ThermalReading) ThermalReading {
	if !r.Available {
		return ThermalReading{}
	}
	return NewThermalReading(r.Source, r.SensorTemps, r.SensorFreqs)
}

func ThermalSnapshotFromReading(r ThermalReading) *ThermalSnapshot {
	if !r.Available {
		return nil
	}
	return &ThermalSnapshot{
		Source: r.Source, PeakTempC: cloneFloatPtr(r.PeakTempC), MedianFreqHz: cloneFloatPtr(r.MedianFreqHz),
		TempSensorCount: r.TempSensorCount, FreqSensorCount: r.FreqSensorCount,
	}
}

func sensorTempDelta(current, baseline ThermalReading, absVal bool) *float64 {
	var best *float64
	for k, cur := range current.SensorTemps {
		base, ok := baseline.SensorTemps[k]
		if !ok || !isFinite(cur) || !isFinite(base) {
			continue
		}
		d := cur - base
		if absVal {
			d = math.Abs(d)
		}
		if isFinite(d) && (best == nil || d > *best) {
			best = floatPtr(d)
		}
	}
	if best != nil {
		return best
	}
	if isFinitePtr(current.PeakTempC) && isFinitePtr(baseline.PeakTempC) {
		d := *current.PeakTempC - *baseline.PeakTempC
		if absVal {
			d = math.Abs(d)
		}
		if isFinite(d) {
			return floatPtr(d)
		}
	}
	return nil
}

func ThermalDeltaC(current, baseline ThermalReading) *float64 {
	return sensorTempDelta(current, baseline, false)
}

func FreqDropPct(current, baseline ThermalReading) *float64 {
	var drops []float64
	for k, cur := range current.SensorFreqs {
		base, ok := baseline.SensorFreqs[k]
		if !ok || !isFinite(cur) || !isFinite(base) || base <= 0 || cur <= 0 {
			continue
		}
		if drop := (base - cur) / base * 100.0; isFinite(drop) {
			drops = append(drops, drop)
		}
	}
	if len(drops) > 0 {
		return floatPtr(Percentile(drops, 0.50))
	}
	if isFinitePtr(current.MedianFreqHz) && isFinitePtr(baseline.MedianFreqHz) && *baseline.MedianFreqHz > 0 && *current.MedianFreqHz > 0 {
		if drop := (*baseline.MedianFreqHz - *current.MedianFreqHz) / *baseline.MedianFreqHz * 100.0; isFinite(drop) {
			return floatPtr(drop)
		}
	}
	return nil
}

func RunWashoutTransition(
	ctx context.Context,
	fromBlock, toBlock string,
	baseline ThermalReading,
	policy WashoutPolicy,
	sampler platforms.HostThermalSampler,
	clock *WashoutClock,
	deadline time.Time,
) (WashoutTransition, ThermalReading, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	clk, pol := normalizeWashoutClock(clock), normalizeWashoutPolicy(policy)
	sample := func() ThermalReading {
		if sampler == nil {
			return ThermalReading{}
		}
		return thermalReadingFromPlatform(sampler.Sample(ctx))
	}
	if err := ctx.Err(); err != nil {
		return WashoutTransition{FromBlock: fromBlock, ToBlock: toBlock}, ThermalReading{}, err
	}
	build := func(status string, waited float64, startR, endR ThermalReading, delta, fDrop *float64, reasons []string) WashoutTransition {
		if waited < 0 || !isFinite(waited) {
			waited = 0
		}
		return WashoutTransition{
			FromBlock: fromBlock, ToBlock: toBlock, Status: status, WaitedSeconds: waited,
			SensorsAvailable: startR.Available || endR.Available || baseline.Available,
			StartTempC: cloneFloatPtr(startR.PeakTempC), EndTempC: cloneFloatPtr(endR.PeakTempC), BaselineTempC: cloneFloatPtr(baseline.PeakTempC),
			DeltaFromBaselineC: cloneFloatPtr(delta), StartFreqHz: cloneFloatPtr(startR.MedianFreqHz), EndFreqHz: cloneFloatPtr(endR.MedianFreqHz),
			BaselineFreqHz: cloneFloatPtr(baseline.MedianFreqHz), FreqDropPct: cloneFloatPtr(fDrop), Reasons: sortedUniqueStrings(reasons),
		}
	}
	if pol.Disabled || (pol.MinSeconds <= 0 && pol.MaxSeconds <= 0) {
		cur := sample()
		return build(WashoutStatusSkipped, 0, cur, cur, ThermalDeltaC(cur, baseline), FreqDropPct(cur, baseline), []string{"washout_disabled"}), cur, nil
	}

	t0, startR := clk.Now(), sample()
	minDur := time.Duration(pol.MinSeconds * float64(time.Second))
	maxDur := time.Duration(max(pol.MinSeconds, pol.MaxSeconds) * float64(time.Second))
	pollDur := time.Duration(pol.PollIntervalSeconds * float64(time.Second))
	budgetLimited := false
	if !deadline.IsZero() {
		rem := max(deadline.Sub(t0), time.Duration(0))
		if rem < maxDur {
			maxDur, budgetLimited = rem, true
		}
		if rem < minDur {
			minDur, budgetLimited = rem, true
		}
	}
	sleepAndSample := func(d time.Duration) (ThermalReading, error) {
		if d > 0 {
			if err := clk.Sleep(ctx, d); err != nil {
				return startR, err
			}
		}
		cur := sample()
		return cur, ctx.Err()
	}
	noSensorResult := func(cur ThermalReading) WashoutTransition {
		reasons := []string{"sensors_unavailable"}
		if budgetLimited {
			reasons = append(reasons, "budget_limited")
		}
		return build(WashoutStatusFixedCooldown, clk.Now().Sub(t0).Seconds(), startR, cur, nil, nil, reasons)
	}
	eval := func(r ThermalReading) (*float64, *float64, bool, bool) {
		delta, fDrop := ThermalDeltaC(r, baseline), FreqDropPct(r, baseline)
		return delta, fDrop, delta == nil || *delta <= pol.TempToleranceC, fDrop == nil || *fDrop <= pol.FreqDropTolerancePct
	}

	cur, err := sleepAndSample(minDur)
	if err != nil {
		return build(WashoutStatusUnsettled, clk.Now().Sub(t0).Seconds(), startR, cur, nil, nil, []string{"cancelled"}), cur, err
	}
	if !cur.Available {
		return noSensorResult(cur), cur, nil
	}
	delta, fDrop, tempOK, freqOK := eval(cur)
	for !(tempOK && freqOK) {
		step := min(pollDur, maxDur-clk.Now().Sub(t0))
		if step <= 0 {
			break
		}
		if cur, err = sleepAndSample(step); err != nil {
			return build(WashoutStatusUnsettled, clk.Now().Sub(t0).Seconds(), startR, cur, delta, fDrop, []string{"cancelled"}), cur, err
		}
		if !cur.Available {
			return noSensorResult(cur), cur, nil
		}
		delta, fDrop, tempOK, freqOK = eval(cur)
	}
	waited := clk.Now().Sub(t0).Seconds()
	if tempOK && freqOK {
		return build(WashoutStatusSettled, waited, startR, cur, delta, fDrop, nil), cur, nil
	}
	var reasons []string
	if !tempOK {
		reasons = append(reasons, "temp_above_baseline")
	}
	if !freqOK {
		reasons = append(reasons, "freq_below_baseline")
	}
	if budgetLimited {
		reasons = append(reasons, "budget_limited")
	}
	return build(WashoutStatusTimedOut, waited, startR, cur, delta, fDrop, reasons), cur, nil
}
