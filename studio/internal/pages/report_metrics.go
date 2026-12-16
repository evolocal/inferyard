package pages

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func reportNumber[T ~float64 | ~int64](value *T) string {
	if value == nil {
		return "—"
	}
	return fmt.Sprint(*value)
}

func reportText(value string) string {
	if value == "" {
		return "—"
	}
	return displayValue(value)
}

func reportRate(rate core.ReportCounts) string {
	return reportNumber(rate.Numerator) + " / " + reportNumber(rate.Denominator)
}

func reportScaled[T ~float64 | ~int64](value *T, divisor float64, unit string) string {
	if value == nil {
		return "—"
	}
	return fmt.Sprintf("%.2f %s", float64(*value)/divisor, unit)
}

func reportMemoryReasonFor(c *ui.Context, reason *string) string {
	switch emptyText(reason) {
	case "multiple_sources":
		return tr(c, "reports.metrics.memory_reason.multiple_sources")
	case "resource_samples_missing":
		return tr(c, "reports.metrics.memory_reason.resource_samples_missing")
	case "":
		return ""
	default:
		return *reason
	}
}

func reportExcludedNoteFor(c *ui.Context, v *int64) string {
	if v == nil || *v <= 0 {
		return ""
	}
	return trf(c, "reports.metrics.excluded_count", "count", *v)
}

type reportMetricSpec struct {
	icon                                  func() *ui.SVG
	accentKind, noteKind, ratioKind       stateKind
	label, value, detail, subDetail, note string
	hasRatio                              bool
	ratio                                 float64
}

func reportMetricCell(c *ui.Context, spec reportMetricSpec) {
	t := tokens(c)
	missing := spec.value == "—" || spec.value == "— / —"
	ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.Surface).Children(func() {
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Gap(t.Space.Rel.Atomic).Children(func() {
			if spec.icon != nil {
				iconFg := t.Color.FgTertiary
				if !missing && spec.accentKind != stateNeutral {
					iconFg = semanticAccentColor(c, stateScale(c, spec.accentKind))
				}
				ui.Box(c).Shrink(0).Children(func() {
					components.Icon(c, spec.icon).Size(13, 13).TextColor(iconFg)
				})
			}
			lblEl := secondaryCaption(c, spec.label).Grow(1).MinWidth(0).MaxLines(2)
			studioTooltipIfTruncated(c, lblEl, spec.label, spec.label, t.Type.Caption, false)
		})
		ui.Text(c, spec.value).Bold().FontSize(t.Type.MetricLarge).FontFeatures("tnum").TextColor(pick(missing, t.Color.FgTertiary, t.Color.FgPrimary)).SingleLine().Selectable()
		if spec.hasRatio {
			barColor := stateColor(c, spec.ratioKind)
			ui.Box(c).FillWidth().Height(4).Draw(func(p *ui.Painter, r ui.Rect) {
				if r.W <= 0 || r.H <= 0 {
					return
				}
				rad := r.H / 2
				p.Fill(r, t.Color.BorderDefault, rad)
				if fillW := r.W * float32(max(0, min(1, spec.ratio))); fillW > 0 {
					p.Fill(ui.Rect{X: r.X, Y: r.Y, W: min(r.W, max(r.H, fillW)), H: r.H}, barColor, rad)
				}
			})
		}
		if spec.detail != "" || spec.subDetail != "" || spec.note != "" {
			hWrapCenter(c, t.Space.Rel.Atomic, func() {
				renderDetail := func(text string) {
					el := prettyText(c, text).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
					if hasDigit(text) {
						el.FontFeatures("tnum")
					}
				}
				if spec.detail != "" {
					renderDetail(spec.detail)
				}
				if spec.detail != "" && spec.subDetail != "" {
					tertiaryCaption(c, "·").Shrink(0).SingleLine()
				}
				if spec.subDetail != "" {
					renderDetail(spec.subDetail)
				}
				if spec.note != "" {
					noteW, _ := c.MeasureText(0, ui.Span{Text: spec.note, Size: t.Type.Caption})
					if noteW > 110 {
						fg := t.Color.FgSecondary
						if spec.noteKind != stateNeutral {
							fg = stateScale(c, spec.noteKind).Fg
						}
						noteEl := ui.Text(c, spec.note).FontSize(t.Type.Caption).TextColor(fg).MinWidth(0).MaxLines(2)
						studioTooltipIfTruncated(c, noteEl, spec.note, spec.note, t.Type.Caption, false)
					} else {
						smBadge(c, spec.note, spec.noteKind, badgeSoft)
					}
				}
			}).FillWidth().MinWidth(0)
		}
	})
}

func reportQualityMetricSpec(c *ui.Context, quality core.ReportQuality) reportMetricSpec {
	qualityValue, qualityDetail := reportPassRate(c, quality)
	hasRatio := quality.Complete && quality.Numerator != nil && quality.Denominator != nil && *quality.Denominator > 0
	var ratio float64
	ratioKind := stateSuccess
	if hasRatio {
		ratio = float64(*quality.Numerator) / float64(*quality.Denominator)
		if ratio < 0.5 {
			ratioKind = stateWarning
		}
	}
	return reportMetricSpec{
		icon: remixicon.CircleCheck, accentKind: ratioKind, label: tr(c, "reports.metrics.answer_pass"),
		value: qualityValue, detail: qualityDetail, note: pick(!quality.Complete, tr(c, "reports.metrics.partial_scoring"), ""),
		noteKind: stateWarning, hasRatio: hasRatio, ratio: ratio, ratioKind: ratioKind,
	}
}

func reportCompletionMetricSpec(c *ui.Context, comp core.ReportCounts) reportMetricSpec {
	hasRatio := comp.Numerator != nil && comp.Denominator != nil && *comp.Denominator > 0
	var ratio float64
	ratioKind := stateInfo
	if hasRatio {
		ratio = float64(*comp.Numerator) / float64(*comp.Denominator)
		if *comp.Numerator == *comp.Denominator {
			ratioKind = stateSuccess
		} else if ratio < 0.5 {
			ratioKind = stateWarning
		}
	}
	return reportMetricSpec{
		icon: remixicon.Activity, accentKind: ratioKind, label: tr(c, "reports.metrics.request_completion"),
		value: reportRate(comp), detail: tr(c, "reports.metrics.request_completion_detail"),
		note: reportExcludedNoteFor(c, comp.Excluded), noteKind: stateNeutral,
		hasRatio: hasRatio, ratio: ratio, ratioKind: ratioKind,
	}
}

func reportMetricsSpecs(c *ui.Context, run core.ReportRun) []reportMetricSpec {
	d := run.Dashboard
	latencyP95Sub := ""
	if d.Latency.P95 != nil {
		latencyP95Sub = "P95 " + reportScaled(d.Latency.P95, 1000, "s")
	}
	available := reportScaled(d.SampledMinimumAvailableBytes, 1<<30, "GiB")
	var latencyCount any = reportNumber(d.Latency.SampleCount)
	if d.Latency.SampleCount != nil {
		latencyCount = *d.Latency.SampleCount
	}
	return []reportMetricSpec{
		reportQualityMetricSpec(c, d.Quality),
		reportCompletionMetricSpec(c, run.Summary.CompletionRate),
		{
			icon: remixicon.Clock, accentKind: stateInfo, label: tr(c, "common.metric.median_latency"),
			value: reportScaled(d.Latency.P50, 1000, "s"), detail: trf(c, "reports.metrics.valid_samples", "count", latencyCount),
			subDetail: latencyP95Sub, note: reportExcludedNoteFor(c, d.Latency.Excluded), noteKind: stateNeutral,
		},
		{
			icon: remixicon.HardDrive, accentKind: stateActive, label: tr(c, "reports.metrics.peak_rss"),
			value:  reportScaled(d.SampledPeakRSSBytes, 1<<30, "GiB"),
			detail: trf(c, "reports.metrics.min_system_available_detail", "value", strings.ReplaceAll(available, " ", "\u00a0")),
			note:   reportMemoryReasonFor(c, d.SampledPeakRSSReason), noteKind: stateNeutral,
		},
	}
}

func renderReportMetricsGrid(c *ui.Context, metrics []reportMetricSpec) {
	card := applyMaterial(c, ui.Column(c).FillWidth().MinWidth(0).Gap(0), materialCard)
	columns := gridColumnsForWidth(c, containerWidth(c, card, 0), 185, 1, 4)
	if columns == 3 {
		columns = 2
	}
	card.Children(func() {
		for row := 0; row < len(metrics); row += columns {
			if row > 0 {
				cardDivider(c)
			}
			if columns == 1 {
				reportMetricCell(c, metrics[row])
				continue
			}
			end := min(len(metrics), row+columns)
			ui.Row(c).FillWidth().AlignItems(ui.Stretch).Gap(0).Children(func() {
				for i := row; i < end; i++ {
					if i > row {
						cardVerticalDivider(c)
					}
					reportMetricCell(c, metrics[i])
				}
			})
		}
	})
}

func reportMetrics(c *ui.Context, run core.ReportRun) {
	renderReportMetricsGrid(c, reportMetricsSpecs(c, run))
	if reason := reportMemoryReasonFor(c, run.Dashboard.MinimumAvailableReason); reason != "" {
		infoBanner(c, trf(c, "reports.metrics.system_available_memory_note", "reason", reason))
	}
	reportFactSummary(c, run)
}

func reportPassRate(c *ui.Context, quality core.ReportQuality) (value, detail string) {
	counts, detail := reportRate(quality.StudioCounts), tr(c, "reports.metrics.answer_pass_detail")
	if !quality.Complete || quality.Numerator == nil || quality.Denominator == nil || *quality.Denominator <= 0 {
		return counts, detail
	}
	return fmt.Sprintf("%.1f%%", float64(*quality.Numerator)*100/float64(*quality.Denominator)), counts + " · " + detail
}

func reportFactSummary(c *ui.Context, run core.ReportRun) {
	d := run.Dashboard
	if d.Quality.Numerator == nil && d.Quality.Denominator == nil && run.Summary.CompletionRate.Numerator == nil &&
		run.Summary.CompletionRate.Denominator == nil && d.Latency.P50 == nil && d.SampledPeakRSSBytes == nil {
		prettyText(c, tr(c, "reports.metrics.no_summary")).TextColor(c.Theme().TextMuted)
	}
}

func reportStatRow(c *ui.Context, label, value string, muted bool) {
	t := tokens(c)
	isMuted := muted || value == "" || value == "—"
	lblNatW, _ := c.MeasureText(0, ui.Span{Text: label, Size: t.Type.Caption})
	lblMinW := min(float32(160), float32(math.Ceil(float64(lblNatW)))+2)
	ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.ControlY, 0).Children(func() {
		lblEl := secondaryCaption(c, label).Grow(1).MinWidth(lblMinW).SingleLine()
		studioTooltipIfTruncated(c, lblEl, label, label, t.Type.Caption, false)
		el := ui.Text(c, value).FontFeatures("tnum").TextColor(pick(isMuted, t.Color.FgTertiary, t.Color.FgPrimary)).MinWidth(0).Selectable().
			Label(trf(c, "device.row.aria_label", "label", label, "value", value))
		if !isMuted {
			el.Bold()
		}
	})
}

func reportTelemetryBand(c *ui.Context, run core.ReportRun) {
	t := tokens(c)
	renderPane := func(icon func() *ui.SVG, title string, body func()) {
		ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Tight).Padding(t.Card.PaddingY, t.Card.PaddingX).Children(func() {
			hCenter(c, t.Space.Rel.Tight, func() {
				components.Icon(c, icon).Size(14, 14).TextColor(t.Color.FgTertiary).Shrink(0)
				heading(c, title, 3)
			}).FillWidth()
			body()
		})
	}
	left := func() {
		renderPane(remixicon.Gauge, tr(c, "reports.throughput.title"), func() { reportThroughputBody(c, run) })
	}
	right := func() {
		renderPane(remixicon.Clock, tr(c, "reports.intervals.title"), func() { reportOutputIntervalsBody(c, run) })
	}
	applyMaterial(c, ui.Column(c).FillWidth().MinWidth(0).Gap(0), materialCard).Children(func() {
		if compactLayout(c) {
			left()
			cardDivider(c)
			right()
			return
		}
		ui.Row(c).FillWidth().AlignItems(ui.Stretch).Gap(0).Children(func() {
			left()
			cardVerticalDivider(c)
			right()
		})
	})
}

func reportThroughputBody(c *ui.Context, run core.ReportRun) {
	throughput := run.Dashboard.Throughput
	if throughput == nil {
		tertiaryCaption(c, tr(c, "reports.metrics.not_measured"))
		return
	}
	vStack(c, 0, func() {
		if throughput.DecodeTokensPerSecond != nil {
			reportStatRow(c, tr(c, "reports.throughput.decode_tokens_per_sec"), reportPerSecondFor(c, throughput.DecodeTokensPerSecond, throughput.DecodeTokensPerSecondReason), false)
			reportKVDivider(c)
		}
		reportStatRow(c, tr(c, "reports.throughput.requests_per_sec"), reportPerSecondFor(c, throughput.RequestsPerSecond, throughput.RequestsPerSecondReason), throughput.RequestsPerSecond == nil)
		reportKVDivider(c)
		reportStatRow(c, tr(c, "reports.throughput.output_tokens_per_sec"), reportPerSecondFor(c, throughput.OutputTokensPerSecond, throughput.OutputTokensPerSecondReason), throughput.OutputTokensPerSecond == nil)
		reportKVDivider(c)
		reportStatRow(c, tr(c, "reports.throughput.goodput_per_sec"), reportPerSecondFor(c, throughput.GoodputPerSecond, throughput.GoodputPerSecondReason), throughput.GoodputPerSecond == nil)
	})
}

func reportPerSecondFor(c *ui.Context, value *float64, reason *string) string {
	if value == nil {
		return reportThroughputReasonFor(c, reason)
	}
	if *value == 0 {
		return "0"
	}
	return reportDecimal(*value)
}

func reportDecimal(value float64) string {
	if value >= 0.01 || value <= -0.01 {
		return fmt.Sprintf("%.2f", value)
	}
	return strconv.FormatFloat(value, 'f', 4, 64)
}

func reportThroughputReasonFor(c *ui.Context, reason *string) string {
	raw := emptyText(reason)
	if raw == "" {
		return "—"
	}
	if msg, ok := l10nLookupPrefix(contextLocale(c), "reports.throughput.reason.", raw); ok {
		return msg
	}
	return raw
}

func reportOutputIntervalsBody(c *ui.Context, run core.ReportRun) {
	intervals := run.Dashboard.OutputBlockIntervals
	if intervals == nil {
		tertiaryCaption(c, tr(c, "reports.metrics.not_measured"))
		return
	}
	vStack(c, 0, func() {
		reportStatRow(c, tr(c, "reports.intervals.median"), reportMilliseconds(intervals.P50), intervals.P50 == nil)
		reportKVDivider(c)
		reportStatRow(c, "P95", reportIntervalP95For(c, intervals), intervals.P95 == nil)
	})
	if reason := reportIntervalReasonFor(c, intervals.Reason); reason != "" {
		secondaryCaption(c, reason)
	}
}

func reportIntervalP95For(c *ui.Context, intervals *core.ReportOutputBlockIntervals) string {
	if intervals.P95 == nil {
		if emptyText(intervals.P95Reason) == "insufficient_samples" {
			return trf(c, "reports.intervals.p95_insufficient_value", "value", "—")
		}
		return "—"
	}
	value := reportMilliseconds(intervals.P95)
	if intervals.IntervalCount >= 20 && intervals.IntervalCount < 100 {
		return trf(c, "reports.intervals.p95_with_n", "value", value, "count", intervals.IntervalCount)
	}
	return value
}

func reportMilliseconds(value *float64) string {
	if value == nil {
		return "—"
	}
	return fmt.Sprintf("%.2f ms", *value)
}

func reportIntervalReasonFor(c *ui.Context, reason *string) string {
	raw, loc := emptyText(reason), contextLocale(c)
	if msg, ok := l10nLookupPrefix(loc, "reports.intervals.reason.", raw); ok {
		return msg
	}
	if msg, ok := l10nLookupPrefix(loc, "reports.throughput.reason.", raw); ok {
		return msg
	}
	return raw
}
