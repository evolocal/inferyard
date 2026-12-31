package tuning

import (
	"math"
	"slices"
	"strings"
)

func maxOptFloat(a, b *float64) *float64 {
	if !isFinitePtr(a) {
		return cloneFloatPtr(b)
	}
	if !isFinitePtr(b) || *a >= *b {
		return cloneFloatPtr(a)
	}
	return cloneFloatPtr(b)
}

func meanFloats(vals []float64) *float64 {
	if len(vals) == 0 {
		return nil
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	if m := sum / float64(len(vals)); isFinite(m) {
		return floatPtr(m)
	}
	return nil
}

func SummarizeABBAWashout(
	policy WashoutPolicy,
	ref ThermalReading,
	blocks []ABBAThermalBlock,
	blockStartReadings []ThermalReading,
	transitions []WashoutTransition,
) *ABBAWashoutSummary {
	pol := normalizeWashoutPolicy(policy)
	sum := &ABBAWashoutSummary{
		Policy: pol, ReferenceBaseline: ThermalSnapshotFromReading(ref),
		Blocks: slices.Clone(blocks), Transitions: slices.Clone(transitions),
	}
	sensorsAvailable, anyTimedOut := ref.Available, false
	for _, tr := range sum.Transitions {
		if isFinite(tr.WaitedSeconds) && tr.WaitedSeconds > 0 {
			sum.TotalWaitedSeconds += tr.WaitedSeconds
		}
		sensorsAvailable = sensorsAvailable || tr.SensorsAvailable
		if !strings.EqualFold(strings.TrimSpace(tr.FromBlock), "explore") {
			anyTimedOut = anyTimedOut || tr.Status == WashoutStatusTimedOut
			sum.MaxFreqDropPct = maxOptFloat(sum.MaxFreqDropPct, tr.FreqDropPct)
		}
	}

	throttleThreshold := max(pol.FreqDropTolerancePct*2.0, DefaultThermalThrottleFreqDropPct)
	var aIdx []int
	var aDeltas, bDeltas, aPeaks, bPeaks []float64
	for i := range sum.Blocks {
		blk := &sum.Blocks[i]
		if i < len(blockStartReadings) && blockStartReadings[i].Available {
			sr := blockStartReadings[i]
			sensorsAvailable = true
			if blk.Start == nil {
				blk.Start = ThermalSnapshotFromReading(sr)
			}
			if blk.DeltaFromRefTempC == nil && ref.Available {
				blk.DeltaFromRefTempC = ThermalDeltaC(sr, ref)
			}
			if ref.Available {
				blk.FreqDropFromRefPct = maxOptFloat(blk.FreqDropFromRefPct, FreqDropPct(sr, ref))
			}
		}
		sensorsAvailable = sensorsAvailable || blk.Start != nil || blk.End != nil || blk.PeakTempC != nil || blk.MinFreqHz != nil
		if blk.DeltaFromRefTempC == nil && blk.Start != nil && isFinitePtr(blk.Start.PeakTempC) && sum.ReferenceBaseline != nil && isFinitePtr(sum.ReferenceBaseline.PeakTempC) {
			blk.DeltaFromRefTempC = floatPtr(*blk.Start.PeakTempC - *sum.ReferenceBaseline.PeakTempC)
		}
		if blk.Start != nil && isFinitePtr(blk.Start.MedianFreqHz) && sum.ReferenceBaseline != nil && isFinitePtr(sum.ReferenceBaseline.MedianFreqHz) && *sum.ReferenceBaseline.MedianFreqHz > 0 {
			if drop := (*sum.ReferenceBaseline.MedianFreqHz - *blk.Start.MedianFreqHz) / *sum.ReferenceBaseline.MedianFreqHz * 100.0; isFinite(drop) {
				blk.FreqDropFromRefPct = maxOptFloat(blk.FreqDropFromRefPct, floatPtr(drop))
			}
		}
		blk.ThermalThrottled = blk.ThermalThrottled || (isFinitePtr(blk.FreqDropFromRefPct) && *blk.FreqDropFromRefPct > throttleThreshold)
		sum.MaxTempDeltaC = maxOptFloat(sum.MaxTempDeltaC, blk.DeltaFromRefTempC)
		sum.MaxFreqDropPct = maxOptFloat(sum.MaxFreqDropPct, blk.FreqDropFromRefPct)
		sum.ThermalThrottled = sum.ThermalThrottled || blk.ThermalThrottled
		if !pol.Disabled && pol.MinSeconds > 0 && isFinitePtr(blk.ObservedGapSeconds) && *blk.ObservedGapSeconds < pol.MinSeconds {
			sum.ShortGapDetected = true
		}
		switch strings.ToLower(strings.TrimSpace(blk.Side)) {
		case "a":
			aIdx = append(aIdx, i)
			if isFinitePtr(blk.DeltaFromRefTempC) {
				aDeltas = append(aDeltas, *blk.DeltaFromRefTempC)
			}
			if blk.Start != nil && isFinitePtr(blk.Start.PeakTempC) {
				aPeaks = append(aPeaks, *blk.Start.PeakTempC)
			}
		case "b":
			if isFinitePtr(blk.DeltaFromRefTempC) {
				bDeltas = append(bDeltas, *blk.DeltaFromRefTempC)
			}
			if blk.Start != nil && isFinitePtr(blk.Start.PeakTempC) {
				bPeaks = append(bPeaks, *blk.Start.PeakTempC)
			}
		}
	}

	if len(aIdx) >= 2 {
		i1, i2 := aIdx[0], aIdx[len(aIdx)-1]
		if i1 < len(blockStartReadings) && i2 < len(blockStartReadings) {
			sum.BaseToBaseTempDeltaC = sensorTempDelta(blockStartReadings[i2], blockStartReadings[i1], true)
		}
		if sum.BaseToBaseTempDeltaC == nil && sum.Blocks[i1].Start != nil && sum.Blocks[i2].Start != nil &&
			isFinitePtr(sum.Blocks[i1].Start.PeakTempC) && isFinitePtr(sum.Blocks[i2].Start.PeakTempC) {
			sum.BaseToBaseTempDeltaC = floatPtr(math.Abs(*sum.Blocks[i2].Start.PeakTempC - *sum.Blocks[i1].Start.PeakTempC))
		}
	}
	if am, bm := meanFloats(aDeltas), meanFloats(bDeltas); am != nil && bm != nil {
		sum.CandVsBaseTempDeltaC = floatPtr(*bm - *am)
	} else if am, bm := meanFloats(aPeaks), meanFloats(bPeaks); am != nil && bm != nil {
		sum.CandVsBaseTempDeltaC = floatPtr(*bm - *am)
	}

	sum.ThermalThrottled = sum.ThermalThrottled || (isFinitePtr(sum.MaxFreqDropPct) && *sum.MaxFreqDropPct > throttleThreshold)
	if !pol.Disabled {
		sum.CarryoverDetected = (isFinitePtr(sum.CandVsBaseTempDeltaC) && math.Abs(*sum.CandVsBaseTempDeltaC) > pol.TempToleranceC) ||
			(isFinitePtr(sum.BaseToBaseTempDeltaC) && math.Abs(*sum.BaseToBaseTempDeltaC) > pol.TempToleranceC*2.0)
	}
	sum.SensorsAvailable = sensorsAvailable
	if pol.Disabled {
		sum.Status, sum.Reasons = WashoutStatusSkipped, []string{"washout_disabled"}
		return sum
	}
	reasons := abbaWashoutConfounderReasons(sum)
	if anyTimedOut {
		reasons = append(reasons, "washout_timed_out")
	}
	if !sensorsAvailable {
		reasons = append(reasons, "sensors_unavailable")
	}
	switch {
	case sum.ThermalThrottled:
		sum.Status = WashoutStatusThrottled
	case sum.CarryoverDetected:
		sum.Status = WashoutStatusCarryover
	case sum.ShortGapDetected:
		sum.Status = WashoutStatusUnsettled
	case anyTimedOut:
		sum.Status = WashoutStatusTimedOut
	case !sensorsAvailable:
		sum.Status = WashoutStatusFixedCooldown
	default:
		sum.Status, sum.AllSettled = WashoutStatusSettled, true
	}
	sum.Reasons = sortedUniqueStrings(reasons)
	return sum
}

func hasABBAThermalConfounder(washout *ABBAWashoutSummary) bool {
	return washout != nil && (washout.ThermalThrottled || washout.CarryoverDetected || washout.ShortGapDetected)
}

func abbaWashoutConfounderReasons(washout *ABBAWashoutSummary) []string {
	if washout == nil {
		return nil
	}
	var out []string
	if washout.ThermalThrottled {
		out = append(out, "thermal_throttled")
	}
	if washout.CarryoverDetected {
		out = append(out, "thermal_carryover")
	}
	if washout.ShortGapDetected {
		out = append(out, "washout_gap_short")
	}
	return out
}

func applyABBAWashoutGate(res *ABBAResult, washout *ABBAWashoutSummary, reasons *[]string) {
	if washout == nil {
		return
	}
	res.Washout = washout
	if reasons != nil {
		*reasons = append(*reasons, abbaWashoutConfounderReasons(washout)...)
	}
}
