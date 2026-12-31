package reporting

import (
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/tuning"
)

func TestTuningComparisonMarkdownThermalAndSensorlessRendering(t *testing.T) {
	baseSpd, candSpd, deltaPct := 50.0, 62.0, 24.0
	baseRes := func(w *tuning.ABBAWashoutSummary) *analysis.TuningComparisonResult {
		return &analysis.TuningComparisonResult{
			SchemaVersion: analysis.SchemaVersion, Definition: analysis.TuningComparisonDefinition,
			ExperimentID: "exp-thermal-md", EngineFamily: "llama-cpp", Schedule: "abba", SpeedMetric: "decode_tokens_per_second",
			Model: map[string]any{"display_name": "Qwen3-8B"}, Bundle: map[string]any{"bundle_id": "zh-core"},
			ABBA:              tuning.ABBAResult{BaseMedian: &baseSpd, CandMedian: &candSpd, DeltaPct: &deltaPct, RobustWin: true, Stable: true, Washout: w},
			Noise:             tuning.NoiseAssessment{Status: tuning.NoiseClean},
			StartupParameters: analysis.TuningStartupSummary{Status: "verified"},
			Blocks:            []analysis.TuningBlockSummary{{Block: 1, Side: "a", RunID: "r1", SpeedTPS: &baseSpd, NoiseStatus: tuning.NoiseClean, ParamStatus: "verified"}},
			Verdict:           tuning.VerdictPassed, Reasons: []string{"robust_win"},
		}
	}

	sensorless := &tuning.ABBAWashoutSummary{
		Policy:           tuning.WashoutPolicy{MinSeconds: 0, TempToleranceC: 3, FreqDropTolerancePct: 5},
		SensorsAvailable: false,
		Status:           tuning.WashoutStatusFixedCooldown,
		Reasons:          []string{"sensors_unavailable"},
		Blocks:           []tuning.ABBAThermalBlock{{Block: "block-01-a", Side: "a"}},
	}
	mdAbsent := renderTuningComparisonMarkdown(baseRes(sensorless))
	for _, want := range []string{
		"| Thermal / Washout | — | — | status=`fixed_cooldown`, cand_vs_base=—, base_drift=—, max_freq_drop=—, throttled=false |",
		"## Thermal & Washout",
		"| `block-01-a` | a | — | — | — | — | — | — | false |",
	} {
		if !strings.Contains(mdAbsent, want) {
			t.Fatalf("sensorless markdown missing %q:\n%s", want, mdAbsent)
		}
	}

	startA, startB, peakB, deltaB, minFreq, freqDrop, gap := 48.0, 56.5, 64.0, 8.5, 3.2e9, 20.0, 12.5
	withSensors := &tuning.ABBAWashoutSummary{
		Policy:               tuning.WashoutPolicy{MinSeconds: 10, TempToleranceC: 3, FreqDropTolerancePct: 5},
		SensorsAvailable:     true,
		CandVsBaseTempDeltaC: &deltaB,
		BaseToBaseTempDeltaC: ptr(0.5),
		MaxTempDeltaC:        &deltaB,
		MaxFreqDropPct:       &freqDrop,
		CarryoverDetected:    true,
		ThermalThrottled:     true,
		Status:               tuning.WashoutStatusThrottled,
		Reasons:              []string{"thermal_carryover", "thermal_throttled"},
		Blocks: []tuning.ABBAThermalBlock{
			{Block: "block-01-a", Side: "a", Start: &tuning.ThermalSnapshot{PeakTempC: &startA}, PeakTempC: &startA},
			{Block: "block-02-b", Side: "b", ObservedGapSeconds: &gap, Start: &tuning.ThermalSnapshot{PeakTempC: &startB}, PeakTempC: &peakB, DeltaFromRefTempC: &deltaB, MinFreqHz: &minFreq, FreqDropFromRefPct: &freqDrop, ThermalThrottled: true},
		},
	}
	mdPresent := renderTuningComparisonMarkdown(baseRes(withSensors))
	for _, want := range []string{
		"| Thermal / Washout | 48.0°C | 56.5°C | status=`thermal_throttled`, cand_vs_base=+8.5°C, base_drift=0.5°C, max_freq_drop=20.0%, throttled=true |",
		"| `block-02-b` | b | 12.5 | 56.5 | 64.0 | +8.5 | 3200 | 20.0% | true |",
	} {
		if !strings.Contains(mdPresent, want) {
			t.Fatalf("thermal markdown missing %q:\n%s", want, mdPresent)
		}
	}
}
