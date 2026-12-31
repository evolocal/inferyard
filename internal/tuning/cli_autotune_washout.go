package tuning

import (
	"context"
	"slices"
	"time"

	"inferyard/internal/platforms"
)

func shouldRunCLIWashout(req CLITuneRequest) bool {
	if req.Options.NoWashout {
		return false
	}
	return req.ProbeFn == nil ||
		req.ThermalSampler != nil ||
		req.WashoutClock != nil ||
		req.Options.WashoutMinSeconds != nil ||
		req.Options.WashoutMaxSeconds != nil ||
		req.Options.WashoutTempToleranceC != nil
}

func shouldRecordSkippedCLIWashout(req CLITuneRequest) bool {
	if !req.Options.NoWashout {
		return false
	}
	return req.ProbeFn == nil || req.ThermalSampler != nil || req.WashoutClock != nil
}

func openCLIWashoutSession(ctx context.Context, req CLITuneRequest) (platforms.HostThermalSampler, ThermalReading, func()) {
	if !shouldRunCLIWashout(req) {
		return nil, ThermalReading{}, func() {}
	}
	if req.ThermalSampler != nil {
		return req.ThermalSampler, thermalReadingFromPlatform(req.ThermalSampler.Sample(ctx)), func() {}
	}
	s := platforms.NewHostThermalSampler()
	return s, thermalReadingFromPlatform(s.Sample(ctx)), s.Close
}

func minOptFloat(a, b *float64) *float64 {
	if !isFinitePtr(a) {
		return cloneFloatPtr(b)
	}
	if !isFinitePtr(b) {
		return cloneFloatPtr(a)
	}
	if *b < *a {
		return cloneFloatPtr(b)
	}
	return cloneFloatPtr(a)
}

func runCLIABBAWithWashout(
	ctx context.Context,
	req CLITuneRequest,
	probe CLITuneProbeFunc,
	winner cliEvaluatedArm,
	refBase CLITuneProbeResult,
	use string,
	roomGoal bool,
	pairsPerProbe int,
	mode string,
	deadline time.Time,
	sampler platforms.HostThermalSampler,
	initialReading ThermalReading,
	emit func(phase, currentArm, msg string),
) (
	confirmed bool,
	baseDecode float64,
	candDecode float64,
	gainPct float64,
	memSavedPct float64,
	candMemMiB float64,
	totalPairs int,
	fasterPairs int,
	abbaRes ABBAResult,
	err error,
) {
	specs := []struct {
		name string
		side string
		args map[string]any
	}{
		{"abba_base_1", "a", nil},
		{"abba_cand_1", "b", winner.args},
		{"abba_cand_2", "b", winner.args},
		{"abba_base_2", "a", nil},
	}

	var probeResults [4]CLITuneProbeResult
	var washoutSummary *ABBAWashoutSummary
	var noiseStatus string

	if !shouldRunCLIWashout(req) {
		for i, sp := range specs {
			r, pErr := probe(ctx, req, sp.name, sp.args, pairsPerProbe)
			if pErr != nil {
				return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, pErr
			}
			probeResults[i] = r
		}
		if shouldRecordSkippedCLIWashout(req) {
			pol := ResolveWashoutPolicy(mode, req.Options)
			washoutSummary = &ABBAWashoutSummary{
				Policy:  pol,
				Status:  WashoutStatusSkipped,
				Reasons: []string{"washout_disabled"},
			}
		}
	} else {
		pol := ResolveWashoutPolicy(mode, req.Options)
		clk := normalizeWashoutClock(req.WashoutClock)
		activeSampler := sampler
		if activeSampler == nil {
			if req.ThermalSampler != nil {
				activeSampler = req.ThermalSampler
			} else {
				owned := platforms.NewHostThermalSampler()
				defer owned.Close()
				activeSampler = owned
			}
		}

		var transitions []WashoutTransition
		var refBaseline ThermalReading
		if initialReading.Available {
			if emit != nil {
				emit("confirming", winner.name, "waiting for thermal washout between ABBA blocks")
			}
			preTr, preEnd, trErr := RunWashoutTransition(ctx, "explore", specs[0].name, initialReading, pol, activeSampler, &clk, deadline)
			if trErr != nil {
				return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, trErr
			}
			transitions = append(transitions, preTr)
			if preEnd.Available {
				refBaseline = preEnd
			} else {
				refBaseline = initialReading
			}
		} else {
			refBaseline = thermalReadingFromPlatform(activeSampler.Sample(ctx))
		}

		throttleThresh := max(pol.FreqDropTolerancePct*2.0, DefaultThermalThrottleFreqDropPct)
		thermalBlocks := make([]ABBAThermalBlock, len(specs))
		blockStartReadings := make([]ThermalReading, len(specs))
		for i, sp := range specs {
			var startR ThermalReading
			if i == 0 {
				startR = refBaseline
			} else {
				if emit != nil {
					emit("confirming", winner.name, "waiting for thermal washout between ABBA blocks")
				}
				tr, trEnd, trErr := RunWashoutTransition(ctx, specs[i-1].name, sp.name, refBaseline, pol, activeSampler, &clk, deadline)
				if trErr != nil {
					return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, trErr
				}
				transitions = append(transitions, tr)
				startR = trEnd
			}
			startedAt := clk.Now().UTC()
			r, pErr := probe(ctx, req, sp.name, sp.args, pairsPerProbe)
			if pErr != nil {
				return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, pErr
			}
			finishedAt := clk.Now().UTC()
			endR := thermalReadingFromPlatform(activeSampler.Sample(ctx))
			probeResults[i] = r
			blockStartReadings[i] = startR

			peakTemp := maxOptFloat(startR.PeakTempC, endR.PeakTempC)
			minFreq := minOptFloat(startR.MedianFreqHz, endR.MedianFreqHz)
			var deltaRef, freqDrop *float64
			if i > 0 {
				deltaRef = ThermalDeltaC(startR, refBaseline)
				freqDrop = maxOptFloat(
					maxOptFloat(FreqDropPct(startR, refBaseline), FreqDropPct(endR, refBaseline)),
					FreqDropPct(endR, startR),
				)
			} else {
				freqDrop = FreqDropPct(endR, startR)
			}
			throttled := isFinitePtr(freqDrop) && *freqDrop > throttleThresh
			thermalBlocks[i] = ABBAThermalBlock{
				Block:              sp.name,
				Side:               sp.side,
				StartedUTC:         startedAt.Format(time.RFC3339Nano),
				FinishedUTC:        finishedAt.Format(time.RFC3339Nano),
				Start:              ThermalSnapshotFromReading(startR),
				End:                ThermalSnapshotFromReading(endR),
				PeakTempC:          peakTemp,
				MinFreqHz:          minFreq,
				DeltaFromRefTempC:  deltaRef,
				FreqDropFromRefPct: freqDrop,
				ThermalThrottled:   throttled,
			}
		}

		washoutSummary = SummarizeABBAWashout(pol, refBaseline, thermalBlocks, blockStartReadings, transitions)
		noiseStatus = AssessNoise(NoiseSignals{ThermalThrottled: washoutSummary.ThermalThrottled}).Status
	}

	b1 := normalizeCLIProbeResult(probeResults[0], pairsPerProbe)
	c1 := normalizeCLIProbeResult(probeResults[1], pairsPerProbe)
	c2 := normalizeCLIProbeResult(probeResults[2], pairsPerProbe)
	b2 := normalizeCLIProbeResult(probeResults[3], pairsPerProbe)

	base1Primary := cliPrimarySamples(refBase, b1, use)
	cand1Primary := cliPrimarySamples(refBase, c1, use)
	cand2Primary := cliPrimarySamples(refBase, c2, use)
	base2Primary := cliPrimarySamples(refBase, b2, use)
	allCandPrimary := append(slices.Clone(cand1Primary), cand2Primary...)

	var pairedDeltas []float64
	pairAndRecord := func(bSamples, cSamples []float64) {
		n := min(len(bSamples), len(cSamples))
		for i := range n {
			if bSamples[i] <= 0 || !isFinite(bSamples[i]) || !isFinite(cSamples[i]) {
				continue
			}
			totalPairs++
			if cSamples[i] > bSamples[i] {
				fasterPairs++
			}
			pairedDeltas = append(pairedDeltas, (cSamples[i]-bSamples[i])/bSamples[i])
		}
	}
	pairAndRecord(base1Primary, cand1Primary)
	pairAndRecord(base2Primary, cand2Primary)

	abbaNoiseBand := cliSpeedMinGainPct
	if roomGoal && winner.isRoomSaver {
		abbaNoiseBand = (1.0 - cliRoomMinSpeedRatio) * 100.0
	}
	abbaRes = EvaluateABBA(ABBASeries{
		Base1:          base1Primary,
		Cand:           allCandPrimary,
		Base2:          base2Primary,
		HigherIsBetter: true,
		PairedDeltas:   pairedDeltas,
		NoiseBandPct:   abbaNoiseBand,
		NoiseStatus:    noiseStatus,
		Washout:        washoutSummary,
	})

	allBaseDecode := append(slices.Clone(b1.DecodeSamples), b2.DecodeSamples...)
	allCandDecode := append(slices.Clone(c1.DecodeSamples), c2.DecodeSamples...)
	baseDecode = Percentile(allBaseDecode, 0.50)
	candDecode = Percentile(allCandDecode, 0.50)

	if abbaRes.DeltaPct != nil {
		gainPct = *abbaRes.DeltaPct
	} else if baseDecode > 0 {
		gainPct = (candDecode - baseDecode) / baseDecode * 100.0
	}

	baseMem := maxPositiveFloat(b1.PeakMemoryMiB, b2.PeakMemoryMiB)
	candMemMiB = maxPositiveFloat(c1.PeakMemoryMiB, c2.PeakMemoryMiB)
	if baseMem > 0 && candMemMiB > 0 {
		memSavedPct = (baseMem - candMemMiB) / baseMem * 100.0
	}

	if roomGoal && memSavedPct >= cliRoomMinSavedPct && baseDecode > 0 && candDecode/baseDecode >= cliRoomMinSpeedRatio &&
		abbaRes.Verdict != VerdictFailed && abbaRes.Verdict != VerdictBlocked && abbaRes.Stable && !hasABBAThermalConfounder(abbaRes.Washout) {
		confirmed = true
	} else if abbaRes.Verdict == VerdictPassed && gainPct >= cliSpeedMinGainPct {
		confirmed = true
	}
	return confirmed, baseDecode, candDecode, gainPct, memSavedPct, candMemMiB, totalPairs, fasterPairs, abbaRes, nil
}
