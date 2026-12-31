package analysis

import (
	"fmt"
	"math"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/tuning"
)

type extractedBlockThermal struct {
	block         tuning.ABBAThermalBlock
	startReading  tuning.ThermalReading
	formalReading tuning.ThermalReading
	endReading    tuning.ThermalReading
	startedAt     time.Time
	finishedAt    time.Time
	hasStarted    bool
	hasFinished   bool
}

func parseUTCStamp(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return ts.UTC(), true
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return ts.UTC(), true
	}
	return time.Time{}, false
}

func thermalPhaseRank(phase string) int {
	switch strings.ToLower(strings.TrimSpace(phase)) {
	case "pre_idle", "start", "probe":
		return 1
	case "warmup":
		return 2
	case "baseline":
		return 3
	default:
		return 4
	}
}

func maxFiniteFloatPtr(a, b *float64) *float64 {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if *b > *a {
		return b
	}
	return a
}

func extractTuningBlockThermal(slot config.TuningComparisonSlot, td *TrialData, policy config.TuningWashoutPolicy) extractedBlockThermal {
	out := extractedBlockThermal{
		block: tuning.ABBAThermalBlock{
			Block: firstStr(slot.WorkloadID, fmt.Sprintf("block-%02d", slot.Block)),
			Side:  slot.Side,
		},
	}
	if td == nil {
		return out
	}

	if td.Evidence != nil {
		if events, _, err := td.Evidence.Events(); err == nil {
			for _, ev := range events {
				rawUTC := strings.TrimSpace(asString(ev["utc"]))
				ts, ok := parseUTCStamp(rawUTC)
				if !ok {
					continue
				}
				if !out.hasStarted || ts.Before(out.startedAt) {
					out.startedAt, out.hasStarted, out.block.StartedUTC = ts, true, rawUTC
				}
				if !out.hasFinished || ts.After(out.finishedAt) {
					out.finishedAt, out.hasFinished, out.block.FinishedUTC = ts, true, rawUTC
				}
			}
		}
	}
	if !out.hasStarted {
		if rawUTC := strings.TrimSpace(asString(td.FirstEventUTC)); rawUTC != "" {
			if ts, ok := parseUTCStamp(rawUTC); ok {
				out.startedAt, out.hasStarted, out.block.StartedUTC = ts, true, rawUTC
			}
		}
	}

	collectors := strSet{}
	startTemps, startTempRank, endTemps := map[string]float64{}, map[string]int{}, map[string]float64{}
	var peakTemp *float64

	hasHardwareFreq := map[string]bool{}
	for _, s := range td.Samples {
		if !isActiveSample(s) || s["missing_reason"] != nil || asString(s["metric_name"]) != "frequency" {
			continue
		}
		val, ok := strictFiniteFloat(s["value"])
		if !ok || val <= 0 {
			continue
		}
		if src := strings.TrimSpace(asString(s["source"])); src != "" {
			if key, isHW := tuning.LinuxFreqPolicyKey(src); key != "" && isHW {
				hasHardwareFreq[key] = true
			}
		}
	}

	startFreqs, startFreqRank, endFreqs := map[string]float64{}, map[string]int{}, map[string]float64{}
	formalFreqs := map[string][]float64{}
	var minFreq *float64

	for _, s := range td.Samples {
		if !isActiveSample(s) || s["missing_reason"] != nil {
			continue
		}
		val, ok := strictFiniteFloat(s["value"])
		if !ok {
			continue
		}
		metric := asString(s["metric_name"])
		phase := strings.ToLower(strings.TrimSpace(asString(s["phase"])))
		rank := thermalPhaseRank(phase)
		collector := strings.TrimSpace(asString(s["collector"]))

		switch metric {
		case "temperature":
			if val < -273.15 || val > 200.0 {
				continue
			}
			src := firstStr(strings.TrimSpace(asString(s["source"])), "temperature")
			collectors.add(collector)
			if prevRank, exists := startTempRank[src]; !exists || rank < prevRank {
				startTemps[src], startTempRank[src] = val, rank
			}
			endTemps[src] = val
			if peakTemp == nil || val > *peakTemp {
				v := val
				peakTemp = &v
			}
		case "frequency":
			if val <= 0 {
				continue
			}
			src := strings.TrimSpace(asString(s["source"]))
			if src == "" {
				continue
			}
			key, isHW := tuning.LinuxFreqPolicyKey(src)
			if key == "" || (!isHW && hasHardwareFreq[key]) {
				continue
			}
			collectors.add(collector)
			if prevRank, exists := startFreqRank[key]; !exists || rank < prevRank {
				startFreqs[key], startFreqRank[key] = val, rank
			}
			if phase == "formal" {
				formalFreqs[key] = append(formalFreqs[key], val)
				endFreqs[key] = val
				if minFreq == nil || val < *minFreq {
					v := val
					minFreq = &v
				}
			} else if phase != "finalizing" && phase != "scoring" {
				endFreqs[key] = val
			}
		}
	}

	if len(startTemps) == 0 && td.Evidence != nil {
		if rows, _, err := td.Evidence.JSONL("safety-checks.jsonl"); err == nil {
			for _, row := range rows {
				obs := asMap(row["observation"])
				for _, ts := range asMapSlice(obs["temperature_samples"]) {
					if ts["missing_reason"] != nil {
						continue
					}
					val, ok := strictFiniteFloat(ts["value"])
					if !ok || val < -273.15 || val > 200.0 {
						continue
					}
					src := firstStr(strings.TrimSpace(asString(ts["source"])), "safety_temperature")
					collectors.add(firstStr(strings.TrimSpace(asString(ts["collector"])), "safety-checks"))
					if _, exists := startTemps[src]; !exists {
						startTemps[src] = val
					}
					endTemps[src] = val
					if peakTemp == nil || val > *peakTemp {
						v := val
						peakTemp = &v
					}
				}
			}
		}
	}

	sourceLabel := strings.Join(collectors.sorted(), "+")
	out.startReading = tuning.NewThermalReading(sourceLabel, startTemps, startFreqs)
	out.endReading = tuning.NewThermalReading(sourceLabel, endTemps, endFreqs)

	var formalFreqMap, earlyFormalMap, lateFormalMap map[string]float64
	if len(formalFreqs) > 0 {
		formalFreqMap = make(map[string]float64, len(formalFreqs))
		for k, vals := range formalFreqs {
			formalFreqMap[k] = tuning.Percentile(vals, 0.50)
			if len(vals) >= 2 {
				if earlyFormalMap == nil {
					earlyFormalMap, lateFormalMap = make(map[string]float64, len(formalFreqs)), make(map[string]float64, len(formalFreqs))
				}
				mid := len(vals) / 2
				earlyFormalMap[k] = tuning.Percentile(vals[:mid], 0.50)
				lateFormalMap[k] = tuning.Percentile(vals[mid:], 0.50)
			}
		}
	}
	out.formalReading = tuning.NewThermalReading(sourceLabel, nil, formalFreqMap)
	earlyFormal := tuning.NewThermalReading(sourceLabel, nil, earlyFormalMap)
	lateFormal := tuning.NewThermalReading(sourceLabel, nil, lateFormalMap)
	blockFreqDrop := maxFiniteFloatPtr(
		tuning.FreqDropPct(out.formalReading, out.startReading),
		tuning.FreqDropPct(lateFormal, earlyFormal),
	)

	maxFreqDrop := policy.MaxFreqDropPct
	if math.IsNaN(maxFreqDrop) || math.IsInf(maxFreqDrop, 0) || maxFreqDrop <= 0 {
		maxFreqDrop = tuning.DefaultWashoutFreqDropTolerancePct
	}
	throttleThresh := max(maxFreqDrop*2.0, tuning.DefaultThermalThrottleFreqDropPct)
	out.block.Start = tuning.ThermalSnapshotFromReading(out.startReading)
	out.block.End = tuning.ThermalSnapshotFromReading(out.endReading)
	out.block.PeakTempC = peakTemp
	out.block.MinFreqHz = minFreq
	out.block.FreqDropFromRefPct = blockFreqDrop
	out.block.ThermalThrottled = blockFreqDrop != nil && *blockFreqDrop > throttleThresh
	return out
}

func summarizeTuningWashout(frozen *config.FrozenTuningPlan, extracted []*extractedTuningBlock, blocks []TuningBlockSummary) *tuning.ABBAWashoutSummary {
	pol := tuning.WashoutPolicy{
		MinSeconds:           frozen.Washout.MinSeconds,
		TempToleranceC:       frozen.Washout.MaxTempDeltaC,
		FreqDropTolerancePct: frozen.Washout.MaxFreqDropPct,
	}
	if pol.TempToleranceC <= 0 {
		pol.TempToleranceC = tuning.DefaultWashoutTempToleranceC
	}
	if pol.FreqDropTolerancePct <= 0 {
		pol.FreqDropTolerancePct = tuning.DefaultWashoutFreqDropTolerancePct
	}

	thermalBlocks := make([]tuning.ABBAThermalBlock, len(extracted))
	startReadings := make([]tuning.ThermalReading, len(extracted))
	var ref, refFormal tuning.ThermalReading
	for _, ex := range extracted {
		if !refFormal.Available && ex.thermal.formalReading.Available {
			refFormal = ex.thermal.formalReading
		}
	}
	for i, ex := range extracted {
		tb := ex.thermal.block
		if i > 0 && extracted[i-1].thermal.hasFinished && ex.thermal.hasStarted {
			gap := ex.thermal.startedAt.Sub(extracted[i-1].thermal.finishedAt).Seconds()
			if !math.IsNaN(gap) && !math.IsInf(gap, 0) && gap >= 0 {
				tb.ObservedGapSeconds = ptr(gap)
			}
		}
		if refFormal.Available && ex.thermal.formalReading.Available {
			tb.FreqDropFromRefPct = maxFiniteFloatPtr(tb.FreqDropFromRefPct, tuning.FreqDropPct(ex.thermal.formalReading, refFormal))
		}
		thermalBlocks[i] = tb
		startReadings[i] = ex.thermal.startReading
		if !ref.Available && ex.thermal.startReading.Available {
			ref = ex.thermal.startReading
		}
	}

	sum := tuning.SummarizeABBAWashout(pol, ref, thermalBlocks, startReadings, nil)
	for i := range blocks {
		if i < len(sum.Blocks) {
			cp := sum.Blocks[i]
			blocks[i].Thermal = &cp
		}
	}
	return sum
}
