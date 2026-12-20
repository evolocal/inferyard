package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"inferyard/studio/internal/core"
)

const (
	batchOverviewSortDefault = iota
	batchOverviewSortQuality
	batchOverviewSortSpeed
)

type reportBatchFacets struct {
	multiModel, multiEngine, multiContext, multiBundle, allDecodeSpeed bool
	hasOSOps, allOSOps                                                 bool
	comboCounts                                                        map[string]int
}

func analyzeReportBatch(runs []core.ReportRun) reportBatchFacets {
	f := reportBatchFacets{allDecodeSpeed: len(runs) > 0, comboCounts: make(map[string]int, len(runs))}
	models, engines, contexts, bundles := map[string]bool{}, map[string]bool{}, map[int64]bool{}, map[string]bool{}
	anyOSData := false
	allOSRuns := len(runs) > 0
	for _, run := range runs {
		if m := reportModel(run); m != "" && m != "—" {
			models[m] = true
		}
		if e := reportRunEngine(run); e != "" {
			engines[e] = true
		}
		if run.ContextSize != nil && *run.ContextSize > 0 {
			contexts[*run.ContextSize] = true
		}
		if b := strings.TrimSpace(run.Facets.BundleLabel); b != "" {
			bundles[b] = true
		}
		if run.Dashboard.Throughput == nil || run.Dashboard.Throughput.DecodeTokensPerSecond == nil {
			f.allDecodeSpeed = false
		}
		hasOSData := osOpsBreakdownFromCategories(run.Dashboard.Categories).Any
		if hasOSData {
			anyOSData = true
		}
		if !hasOSData && !isOSOpsSuite(run.Facets.BundleLabel) {
			allOSRuns = false
		}
		f.comboCounts[reportRunComboKey(run)]++
	}
	f.multiModel, f.multiEngine, f.multiContext, f.multiBundle = len(models) > 1, len(engines) > 1, len(contexts) > 1, len(bundles) > 1
	f.hasOSOps = anyOSData
	f.allOSOps = anyOSData && allOSRuns
	return f
}

func reportRunComboKey(run core.ReportRun) string {
	var ctx int64
	if run.ContextSize != nil {
		ctx = *run.ContextSize
	}
	return fmt.Sprintf("%s\x00%s\x00%d\x00%s", reportModel(run), reportRunEngine(run), ctx, strings.TrimSpace(run.Facets.BundleLabel))
}

func reportRunEngine(run core.ReportRun) string { return core.ReportEngineDisplay(run.Profile.Engine) }

func shortRunIDTime(runID string) string {
	trimmed := strings.TrimSpace(runID)
	if trimmed == "" {
		return ""
	}
	prefix, _, _ := strings.Cut(trimmed, "-")
	if ts, err := time.Parse("20060102T150405Z", prefix); err == nil {
		return ts.Local().Format("01-02 15:04:05")
	}
	if len(trimmed) > 16 {
		return trimmed[:12] + "…"
	}
	return trimmed
}

func reportRunDotColor(run core.ReportRun) s.Color {
	q := run.Dashboard.Quality
	if q.Numerator == nil || q.Denominator == nil || *q.Denominator <= 0 {
		return design.TokensOf().Color.BorderStrong
	}
	return reportQualityDotColor(q, float64(*q.Numerator)/float64(*q.Denominator))
}

func reportRunSpeedValue(run core.ReportRun, preferDecode bool) *float64 {
	if tp := run.Dashboard.Throughput; tp != nil {
		return pick(preferDecode, tp.DecodeTokensPerSecond, tp.OutputTokensPerSecond)
	}
	return nil
}

func reportRunQualityRatio(run core.ReportRun) (float64, bool) {
	q := run.Dashboard.Quality
	if !q.Complete || q.Numerator == nil || q.Denominator == nil || *q.Denominator <= 0 {
		return 0, false
	}
	return float64(*q.Numerator) / float64(*q.Denominator), true
}

func reportRunScoreSummaryFor(run core.ReportRun) string {
	q := run.Dashboard.Quality
	if q.Numerator != nil && q.Denominator != nil && *q.Denominator > 0 {
		counts := reportRate(q.StudioCounts)
		if q.Complete {
			return fmt.Sprintf("%.1f%% (%s)", float64(*q.Numerator)*100/float64(*q.Denominator), strings.ReplaceAll(counts, " ", ""))
		}
		return counts
	}
	if run.Dashboard.Latency.P50 != nil {
		return reportScaled(run.Dashboard.Latency.P50, 1000, "s")
	}
	if run.Summary.CompletionRate.Denominator != nil && *run.Summary.CompletionRate.Denominator > 0 {
		return reportRate(run.Summary.CompletionRate)
	}
	return "—"
}

func reportRunCompactMetricFor(run core.ReportRun, preferDecode bool) string {
	var parts []string
	if q := run.Dashboard.Quality; q.Numerator != nil && q.Denominator != nil && *q.Denominator > 0 {
		parts = append(parts, pick(q.Complete, fmt.Sprintf("%.1f%%", float64(*q.Numerator)*100/float64(*q.Denominator)), strings.ReplaceAll(reportRate(q.StudioCounts), " ", "")))
	}
	if speed := reportRunSpeedValue(run, preferDecode); speed != nil {
		parts = append(parts, reportDecimal(*speed)+" tok/s")
	} else if len(parts) == 0 && run.Dashboard.Latency.P50 != nil {
		parts = append(parts, reportScaled(run.Dashboard.Latency.P50, 1000, "s"))
	}
	return strings.Join(parts, " · ")
}

func reportRunPerfSummary(run core.ReportRun, preferDecode bool) string {
	var parts []string
	if speed := reportRunSpeedValue(run, preferDecode); speed != nil {
		parts = append(parts, reportDecimal(*speed)+" tok/s")
	}
	if run.Dashboard.SampledPeakRSSBytes != nil {
		parts = append(parts, reportScaled(run.Dashboard.SampledPeakRSSBytes, 1<<30, "GiB"))
	}
	return strings.Join(parts, " · ")
}

func reportRunSubtitleParts(run core.ReportRun, facets reportBatchFacets) []string {
	parts := appendNonEmpty(nil, cmp.Or(reportRunEngine(run), core.ComputeBackendLabel(run.Profile.Engine.Backend)))
	if run.ContextSize != nil && *run.ContextSize > 0 {
		parts = append(parts, formatContextTokens(*run.ContextSize))
	}
	if facets.multiBundle && strings.TrimSpace(run.Facets.BundleLabel) != "" {
		parts = append(parts, displayValue(run.Facets.BundleLabel))
	}
	if facets.comboCounts[reportRunComboKey(run)] > 1 || len(parts) == 0 {
		parts = appendNonEmpty(parts, shortRunIDTime(run.Source.RunID))
	}
	return parts
}

func reportRunTriggerTitle(run core.ReportRun, facets reportBatchFacets) string {
	parts := []string{reportModel(run)}
	if eng := reportRunEngine(run); eng != "" && (facets.multiEngine || !facets.multiModel) {
		parts = append(parts, eng)
	}
	if run.ContextSize != nil && *run.ContextSize > 0 && facets.multiContext {
		parts = append(parts, formatContextTokens(*run.ContextSize))
	}
	if facets.multiBundle && strings.TrimSpace(run.Facets.BundleLabel) != "" {
		parts = append(parts, displayValue(run.Facets.BundleLabel))
	}
	if facets.comboCounts[reportRunComboKey(run)] > 1 {
		parts = appendNonEmpty(parts, shortRunIDTime(run.Source.RunID))
	}
	return strings.Join(parts, " · ")
}

func reportRunLabelFor(index int, run core.ReportRun, facets reportBatchFacets) string {
	var parts []string
	if index >= 0 {
		parts = append(parts, fmt.Sprintf("#%d", index+1))
	}
	parts = append(parts, reportModel(run))
	parts = append(parts, reportRunSubtitleParts(run, facets)...)
	return strings.Join(appendNonEmpty(parts, reportRunCompactMetricFor(run, facets.allDecodeSpeed)), " · ")
}

func reportRunMatchesQuery(index int, run core.ReportRun, query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	fields := []string{fmt.Sprintf("#%d", index+1), reportModel(run), run.Model, reportRunEngine(run), run.Facets.BundleLabel, run.Source.RunID, run.Profile.Engine.Backend}
	if run.ContextSize != nil && *run.ContextSize > 0 {
		fields = append(fields, formatContextTokens(*run.ContextSize))
	}
	return slices.ContainsFunc(fields, func(f string) bool { return f != "" && strings.Contains(strings.ToLower(f), q) })
}

func orderedBatchRunIndices(runs []core.ReportRun, sortMode int, preferDecode bool) []int {
	indices := make([]int, len(runs))
	for i := range runs {
		indices[i] = i
	}
	if sortMode == batchOverviewSortDefault {
		return indices
	}
	compareQuality := func(a, b int) int {
		ra, oka := reportRunQualityRatio(runs[a])
		rb, okb := reportRunQualityRatio(runs[b])
		if oka != okb {
			return pick(oka, -1, 1)
		}
		if !oka {
			return 0
		}
		return cmp.Compare(rb, ra)
	}
	compareSpeed := func(a, b int) int {
		return cmpDescFloatPtr(reportRunSpeedValue(runs[a], preferDecode), reportRunSpeedValue(runs[b], preferDecode))
	}
	slices.SortStableFunc(indices, func(a, b int) int {
		first, second := compareQuality, compareSpeed
		if sortMode == batchOverviewSortSpeed {
			first, second = compareSpeed, compareQuality
		}
		return cmp.Or(first(a, b), second(a, b), cmp.Compare(a, b))
	})
	return indices
}

func batchSortOptionLabel(mode int) string {
	switch mode {
	case batchOverviewSortQuality:
		return tr("reports.batch.sort_quality")
	case batchOverviewSortSpeed:
		return tr("reports.batch.sort_speed")
	default:
		return tr("reports.batch.sort_default")
	}
}

func stopReasonStateKind(raw string) design.StateKind {
	switch raw {
	case "plan_finished", "completed":
		return design.StateSuccess
	case "run_in_progress":
		return design.StateActive
	case "user_cancelled", "cancelled", "interrupted_checkpoint", "diagnostic_run_not_formal", "unscorable_case", "service_stop_unconfirmed":
		return design.StateWarning
	default:
		return design.StateNeutral
	}
}

func stopReasonLabelFor(raw string) string {
	switch raw {
	case "":
		return "—"
	case "plan_finished", "completed":
		return tr("common.state.completed")
	case "cancelled":
		return tr("reports.stop_reason.user_cancelled")
	}
	if msg, ok := l10nLookupPrefix(design.ContextLocale(), "reports.stop_reason.", raw); ok {
		return msg
	}
	return raw
}

func reportModel(run core.ReportRun) string {
	if run.Profile.Title != nil && *run.Profile.Title != "" {
		return displayValue(*run.Profile.Title)
	}
	return reportText(run.Model)
}
