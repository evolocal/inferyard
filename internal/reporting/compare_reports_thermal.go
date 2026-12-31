package reporting

import (
	"fmt"
	"math"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/tuning"
)

func fmtOptFloat(p *float64, layout string, scale float64) string {
	if p == nil || math.IsNaN(*p) || math.IsInf(*p, 0) {
		return "—"
	}
	return fmt.Sprintf(layout, *p*scale)
}

func sideMeanStartTempC(w *tuning.ABBAWashoutSummary, side string) *float64 {
	if w == nil {
		return nil
	}
	sum, n := 0.0, 0
	for _, blk := range w.Blocks {
		if strings.EqualFold(blk.Side, side) && blk.Start != nil && blk.Start.PeakTempC != nil {
			sum += *blk.Start.PeakTempC
			n++
		}
	}
	if n == 0 {
		return nil
	}
	v := sum / float64(n)
	return &v
}

func appendTuningThermalSummaryRow(b *strings.Builder, res *analysis.TuningComparisonResult) {
	if res == nil || res.ABBA.Washout == nil {
		return
	}
	w := res.ABBA.Washout
	baseCell := fmtOptFloat(sideMeanStartTempC(w, "a"), "%.1f°C", 1)
	candCell := fmtOptFloat(sideMeanStartTempC(w, "b"), "%.1f°C", 1)
	assess := fmt.Sprintf("status=`%s`, cand_vs_base=%s, base_drift=%s, max_freq_drop=%s, throttled=%t",
		w.Status,
		fmtOptFloat(w.CandVsBaseTempDeltaC, "%+.1f°C", 1),
		fmtOptFloat(w.BaseToBaseTempDeltaC, "%.1f°C", 1),
		fmtOptFloat(w.MaxFreqDropPct, "%.1f%%", 1),
		w.ThermalThrottled,
	)
	fmt.Fprintf(b, "| Thermal / Washout | %s | %s | %s |\n", baseCell, candCell, assess)
}

func appendTuningThermalSection(b *strings.Builder, res *analysis.TuningComparisonResult) {
	if res == nil || res.ABBA.Washout == nil {
		return
	}
	w := res.ABBA.Washout
	b.WriteString("\n## Thermal & Washout\n\n")
	fmt.Fprintf(b, "- **Status**: `%s` (sensors_available=%t, carryover=%t, throttled=%t, short_gap=%t)\n",
		w.Status, w.SensorsAvailable, w.CarryoverDetected, w.ThermalThrottled, w.ShortGapDetected)
	fmt.Fprintf(b, "- **Policy**: min_gap=%.1fs, temp_tolerance=%.1f°C, freq_drop_tolerance=%.1f%%\n",
		w.Policy.MinSeconds, w.Policy.TempToleranceC, w.Policy.FreqDropTolerancePct)
	fmt.Fprintf(b, "- **Deltas**: cand_vs_base=%s, base_to_base=%s, max_temp_delta=%s, max_freq_drop=%s\n",
		fmtOptFloat(w.CandVsBaseTempDeltaC, "%+.1f°C", 1),
		fmtOptFloat(w.BaseToBaseTempDeltaC, "%.1f°C", 1),
		fmtOptFloat(w.MaxTempDeltaC, "%+.1f°C", 1),
		fmtOptFloat(w.MaxFreqDropPct, "%.1f%%", 1))
	if len(w.Reasons) > 0 {
		fmt.Fprintf(b, "- **Reasons**: `%s`\n", strings.Join(w.Reasons, "`, `"))
	}
	if len(w.Blocks) == 0 {
		return
	}
	b.WriteString("\n| Block | Side | Gap (s) | Start Temp (°C) | Peak Temp (°C) | Delta vs Ref (°C) | Min Freq (MHz) | Freq Drop (%) | Throttled |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, blk := range w.Blocks {
		var startTemp *float64
		if blk.Start != nil {
			startTemp = blk.Start.PeakTempC
		}
		fmt.Fprintf(b, "| `%s` | %s | %s | %s | %s | %s | %s | %s | %t |\n",
			blk.Block, blk.Side,
			fmtOptFloat(blk.ObservedGapSeconds, "%.1f", 1),
			fmtOptFloat(startTemp, "%.1f", 1),
			fmtOptFloat(blk.PeakTempC, "%.1f", 1),
			fmtOptFloat(blk.DeltaFromRefTempC, "%+.1f", 1),
			fmtOptFloat(blk.MinFreqHz, "%.0f", 1e-6),
			fmtOptFloat(blk.FreqDropFromRefPct, "%.1f%%", 1),
			blk.ThermalThrottled,
		)
	}
}
