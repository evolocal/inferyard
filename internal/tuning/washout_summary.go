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
		fromBlock := strings.TrimSpace(tr.FromBlock)
		if !strings.EqualFold(fromBlock, "explore") && !strings.EqualFold(fromBlock, "screen") {
			anyTimedOut = anyTimedOut || tr.Status == WashoutStatusTimedOut
			sum.MaxFreqDropPct = maxOptFloat(sum.MaxFreqDropPct, tr.FreqDropPct)
		}
	}

	throttleThreshold := max(pol.FreqDropTolerancePct*2.0, DefaultThermalThrottleFreqDropPct)
	refTempIdx, refFreqIdx := -1, -1
	for i := range sum.Blocks {
		blk := &sum.Blocks[i]
		hasTemp := (i < len(blockStartReadings) && (len(blockStartReadings[i].SensorTemps) > 0 || isFinitePtr(blockStartReadings[i].PeakTempC))) ||
			(blk.Start != nil && isFinitePtr(blk.Start.PeakTempC))
		hasFreq := (i < len(blockStartReadings) && (len(blockStartReadings[i].SensorFreqs) > 0 || isFinitePtr(blockStartReadings[i].MedianFreqHz))) ||
			(blk.Start != nil && isFinitePtr(blk.Start.MedianFreqHz))
		if refTempIdx < 0 && hasTemp {
			refTempIdx = i
		}
		if refFreqIdx < 0 && hasFreq {
			refFreqIdx = i
		}
	}
	refTempReading, refFreqReading := ref, ref
	if len(refTempReading.SensorTemps) == 0 && !isFinitePtr(refTempReading.PeakTempC) && refTempIdx >= 0 && refTempIdx < len(blockStartReadings) {
		refTempReading = blockStartReadings[refTempIdx]
	}
	if len(refFreqReading.SensorFreqs) == 0 && !isFinitePtr(refFreqReading.MedianFreqHz) && refFreqIdx >= 0 && refFreqIdx < len(blockStartReadings) {
		refFreqReading = blockStartReadings[refFreqIdx]
	}
	var aIdx []int
	var aDeltas, bDeltas, aPeaks, bPeaks []float64
	aTempCount, bTempCount, aFreqCount, bFreqCount := 0, 0, 0, 0
	for i := range sum.Blocks {
		blk := &sum.Blocks[i]
		var blockTempDelta *float64
		if i < len(blockStartReadings) && blockStartReadings[i].Available {
			sr := blockStartReadings[i]
			sensorsAvailable = true
			if blk.Start == nil {
				blk.Start = ThermalSnapshotFromReading(sr)
			}
			if refTempReading.Available && i != refTempIdx {
				if blk.DeltaFromRefTempC == nil {
					blk.DeltaFromRefTempC = ThermalDeltaC(sr, refTempReading)
				}
				blockTempDelta = blk.DeltaFromRefTempC
			} else if refTempReading.Available && i == refTempIdx && (len(sr.SensorTemps) > 0 || isFinitePtr(sr.PeakTempC)) {
				blockTempDelta = floatPtr(0)
			}
			if refFreqReading.Available && i != refFreqIdx {
				blk.FreqDropFromRefPct = maxOptFloat(blk.FreqDropFromRefPct, FreqDropPct(sr, refFreqReading))
			}
		}
		sensorsAvailable = sensorsAvailable || blk.Start != nil || blk.End != nil || blk.PeakTempC != nil || blk.MinFreqHz != nil
		if blk.DeltaFromRefTempC == nil && i != refTempIdx && blk.Start != nil && isFinitePtr(blk.Start.PeakTempC) && sum.ReferenceBaseline != nil && isFinitePtr(sum.ReferenceBaseline.PeakTempC) {
			blk.DeltaFromRefTempC = floatPtr(*blk.Start.PeakTempC - *sum.ReferenceBaseline.PeakTempC)
			blockTempDelta = blk.DeltaFromRefTempC
		} else if blockTempDelta == nil && i == refTempIdx && blk.Start != nil && isFinitePtr(blk.Start.PeakTempC) {
			blockTempDelta = floatPtr(0)
		}
		if i != refFreqIdx && blk.Start != nil && isFinitePtr(blk.Start.MedianFreqHz) && sum.ReferenceBaseline != nil && isFinitePtr(sum.ReferenceBaseline.MedianFreqHz) && *sum.ReferenceBaseline.MedianFreqHz > 0 {
			if drop := (*sum.ReferenceBaseline.MedianFreqHz - *blk.Start.MedianFreqHz) / *sum.ReferenceBaseline.MedianFreqHz * 100.0; isFinite(drop) {
				blk.FreqDropFromRefPct = maxOptFloat(blk.FreqDropFromRefPct, floatPtr(drop))
			}
		}
		blk.ThermalThrottled = blk.ThermalThrottled || (isFinitePtr(blk.FreqDropFromRefPct) && *blk.FreqDropFromRefPct > throttleThreshold)
		if i != refTempIdx {
			sum.MaxTempDeltaC = maxOptFloat(sum.MaxTempDeltaC, blk.DeltaFromRefTempC)
		}
		sum.MaxFreqDropPct = maxOptFloat(sum.MaxFreqDropPct, blk.FreqDropFromRefPct)
		sum.ThermalThrottled = sum.ThermalThrottled || blk.ThermalThrottled
		if !pol.Disabled && pol.MinSeconds > 0 && isFinitePtr(blk.ObservedGapSeconds) && *blk.ObservedGapSeconds < pol.MinSeconds {
			sum.ShortGapDetected = true
		}
		hasStartTemp := blk.Start != nil && isFinitePtr(blk.Start.PeakTempC)
		hasStartFreq := blk.Start != nil && isFinitePtr(blk.Start.MedianFreqHz)
		switch strings.ToLower(strings.TrimSpace(blk.Side)) {
		case "a":
			aIdx = append(aIdx, i)
			if hasStartTemp {
				aTempCount++
				aPeaks = append(aPeaks, *blk.Start.PeakTempC)
			}
			if hasStartFreq {
				aFreqCount++
			}
			if isFinitePtr(blockTempDelta) {
				aDeltas = append(aDeltas, *blockTempDelta)
			}
		case "b":
			if hasStartTemp {
				bTempCount++
				bPeaks = append(bPeaks, *blk.Start.PeakTempC)
			}
			if hasStartFreq {
				bFreqCount++
			}
			if isFinitePtr(blockTempDelta) {
				bDeltas = append(bDeltas, *blockTempDelta)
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
	if aTempCount > 0 && bTempCount > 0 {
		if am, bm := meanFloats(aDeltas), meanFloats(bDeltas); am != nil && bm != nil {
			sum.CandVsBaseTempDeltaC = floatPtr(*bm - *am)
		} else if am, bm := meanFloats(aPeaks), meanFloats(bPeaks); am != nil && bm != nil {
			sum.CandVsBaseTempDeltaC = floatPtr(*bm - *am)
		}
	}

	sum.ThermalThrottled = sum.ThermalThrottled || (isFinitePtr(sum.MaxFreqDropPct) && *sum.MaxFreqDropPct > throttleThreshold)
	if !pol.Disabled {
		sum.CarryoverDetected = (isFinitePtr(sum.CandVsBaseTempDeltaC) && math.Abs(*sum.CandVsBaseTempDeltaC) > pol.TempToleranceC) ||
			(isFinitePtr(sum.BaseToBaseTempDeltaC) && math.Abs(*sum.BaseToBaseTempDeltaC) > pol.TempToleranceC*2.0)
		sum.FreqDropExceeded = isFinitePtr(sum.MaxFreqDropPct) && *sum.MaxFreqDropPct > pol.FreqDropTolerancePct
		totalBlocks := len(sum.Blocks)
		tempComparable := totalBlocks > 0 && aTempCount > 0 && bTempCount > 0 && aTempCount+bTempCount == totalBlocks
		freqComparable := totalBlocks > 0 && aFreqCount > 0 && bFreqCount > 0 && aFreqCount+bFreqCount == totalBlocks
		sum.IncompleteEvidence = sensorsAvailable && !tempComparable && !freqComparable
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
	case sum.FreqDropExceeded || sum.ShortGapDetected || sum.IncompleteEvidence:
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
	return washout != nil && (washout.ThermalThrottled || washout.CarryoverDetected || washout.FreqDropExceeded || washout.ShortGapDetected || washout.IncompleteEvidence)
}

func abbaWashoutConfounderReasons(washout *ABBAWashoutSummary) []string {
	if washout == nil {
		return nil
	}
	var out []string
	if washout.ThermalThrottled {
		out = append(out, "thermal_throttled")
	} else if washout.FreqDropExceeded {
		out = append(out, "freq_below_baseline")
	}
	if washout.CarryoverDetected {
		out = append(out, "thermal_carryover")
	}
	if washout.ShortGapDetected {
		out = append(out, "washout_gap_short")
	}
	if washout.IncompleteEvidence {
		out = append(out, "incomplete_thermal_evidence")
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
