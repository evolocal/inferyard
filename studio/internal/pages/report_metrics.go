package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func reportMemoryReasonFor(reason *string) string {
	switch emptyText(reason) {
	case "multiple_sources":
		return tr("reports.metrics.memory_reason.multiple_sources")
	case "resource_samples_missing":
		return tr("reports.metrics.memory_reason.resource_samples_missing")
	case "":
		return ""
	default:
		return *reason
	}
}

func reportExcludedNoteFor(v *int64) string {
	if v == nil || *v <= 0 {
		return ""
	}
	return trf("reports.metrics.excluded_count", "count", *v)
}

type reportMetricSpec struct {
	icon                                  func() *ui.SVG
	accentKind, noteKind, ratioKind       design.StateKind
	label, value, detail, subDetail, note string
	hasRatio                              bool
	ratio                                 float64
}

func reportMetricCell(spec reportMetricSpec) {
	c := ui.Current()
	t := design.TokensOf()
	missing := spec.value == "—" || spec.value == "— / —"
	ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.Surface)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Start), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			if spec.icon != nil {
				iconFg := t.Color.FgTertiary
				if !missing && spec.accentKind != design.StateNeutral {
					iconFg = semanticAccentColor(design.StateScale(spec.accentKind))
				}
				ui.Box().Style(s.NoShrink(true)).Children(func() {
					design.Icon(spec.icon).Style(s.Width(13), s.Height(13), s.TextColor(iconFg))
				})
			}
			lblEl := secondaryCaption(spec.label).Style(s.Grow(1), s.MinWidth(0), s.MaxLines(2))
			design.TooltipIfTruncated(lblEl, spec.label, spec.label, t.Type.Caption, false)
		})
		ui.Text(spec.value).Style(s.FontWeight(s.Bold), s.FontSize(t.Type.MetricLarge), s.FontFeatures("tnum"), s.TextColor(pick(missing, t.Color.FgTertiary, t.Color.FgPrimary)), s.SingleLine(true)).Selectable()
		if spec.hasRatio {
			barColor := design.TokensOf().State.ForKind(spec.ratioKind)
			ui.Box().Style(s.Width(s.Fill), s.Height(4)).Draw(func(p *ui.Painter, r ui.Rect) {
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
			hWrapCenter(t.Space.Rel.Atomic, func() {
				renderDetail := func(text string) {
					attrs := []s.Attr{s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary)}
					if hasDigit(text) {
						attrs = append(attrs, s.FontFeatures("tnum"))
					}
					prettyText(text).Style(attrs...)
				}
				if spec.detail != "" {
					renderDetail(spec.detail)
				}
				if spec.detail != "" && spec.subDetail != "" {
					tertiaryCaption("·").Style(s.NoShrink(true), s.SingleLine(true))
				}
				if spec.subDetail != "" {
					renderDetail(spec.subDetail)
				}
				if spec.note != "" {
					noteW := c.ShapeText(spec.note, s.FontSize(t.Type.Caption), 0).Width
					if noteW > 110 {
						fg := t.Color.FgSecondary
						if spec.noteKind != design.StateNeutral {
							fg = design.StateScale(spec.noteKind).Fg
						}
						noteEl := ui.Text(spec.note).Style(s.FontSize(t.Type.Caption), s.TextColor(fg), s.MinWidth(0), s.MaxLines(2))
						design.TooltipIfTruncated(noteEl, spec.note, spec.note, t.Type.Caption, false)
					} else {
						smBadge(spec.note, spec.noteKind, badgeSoft)
					}
				}
			}).Style(s.Width(s.Fill), s.MinWidth(0))
		}
	})
}

func reportQualityMetricSpec(quality core.ReportQuality) reportMetricSpec {
	qualityValue, qualityDetail := reportPassRate(quality)
	hasRatio := quality.Complete && quality.Numerator != nil && quality.Denominator != nil && *quality.Denominator > 0
	var ratio float64
	ratioKind := design.StateSuccess
	if hasRatio {
		ratio = float64(*quality.Numerator) / float64(*quality.Denominator)
		if ratio < 0.5 {
			ratioKind = design.StateWarning
		}
	}
	return reportMetricSpec{
		icon: remixicon.CircleCheck, accentKind: ratioKind, label: tr("reports.metrics.answer_pass"),
		value: qualityValue, detail: qualityDetail, note: pick(!quality.Complete, tr("reports.metrics.partial_scoring"), ""),
		noteKind: design.StateWarning, hasRatio: hasRatio, ratio: ratio, ratioKind: ratioKind,
	}
}

func reportCompletionMetricSpec(comp core.ReportCounts) reportMetricSpec {
	hasRatio := comp.Numerator != nil && comp.Denominator != nil && *comp.Denominator > 0
	var ratio float64
	ratioKind := design.StateInfo
	if hasRatio {
		ratio = float64(*comp.Numerator) / float64(*comp.Denominator)
		if *comp.Numerator == *comp.Denominator {
			ratioKind = design.StateSuccess
		} else if ratio < 0.5 {
			ratioKind = design.StateWarning
		}
	}
	return reportMetricSpec{
		icon: remixicon.Activity, accentKind: ratioKind, label: tr("reports.metrics.request_completion"),
		value: reportRate(comp), detail: tr("reports.metrics.request_completion_detail"),
		note: reportExcludedNoteFor(comp.Excluded), noteKind: design.StateNeutral,
		hasRatio: hasRatio, ratio: ratio, ratioKind: ratioKind,
	}
}

func reportMetricsSpecs(run core.ReportRun) []reportMetricSpec {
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
		reportQualityMetricSpec(d.Quality),
		reportCompletionMetricSpec(run.Summary.CompletionRate),
		{
			icon: remixicon.Clock, accentKind: design.StateInfo, label: tr("common.metric.median_latency"),
			value: reportScaled(d.Latency.P50, 1000, "s"), detail: trf("reports.metrics.valid_samples", "count", latencyCount),
			subDetail: latencyP95Sub, note: reportExcludedNoteFor(d.Latency.Excluded), noteKind: design.StateNeutral,
		},
		{
			icon: remixicon.HardDrive, accentKind: design.StateActive, label: tr("reports.metrics.peak_rss"),
			value:  reportScaled(d.SampledPeakRSSBytes, 1<<30, "GiB"),
			detail: trf("reports.metrics.min_system_available_detail", "value", strings.ReplaceAll(available, " ", "\u00a0")),
			note:   reportMemoryReasonFor(d.SampledPeakRSSReason), noteKind: design.StateNeutral,
		},
	}
}

func renderReportMetricsGrid(metrics []reportMetricSpec, osOps osOpsBreakdown, qualityComplete bool) {
	card := design.ApplyMaterial(ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(0)), design.MaterialCard)
	columns := gridColumnsForWidth(containerWidth(card, 0), 185, 1, 4)
	if columns == 3 {
		columns = 2
	}
	card.Children(func() {
		for row := 0; row < len(metrics); row += columns {
			if row > 0 {
				cardDivider()
			}
			if columns == 1 {
				reportMetricCell(metrics[row])
				continue
			}
			end := min(len(metrics), row+columns)
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Stretch), s.Gap(0)).Children(func() {
				for i := row; i < end; i++ {
					if i > row {
						cardVerticalDivider()
					}
					reportMetricCell(metrics[i])
				}
			})
		}
		if osOps.Any {
			cardDivider()
			renderReportOSOpsSummaryBand(osOps, qualityComplete)
		}
	})
}

func reportMetrics(run core.ReportRun) {
	renderReportMetricsGrid(
		reportMetricsSpecs(run),
		osOpsBreakdownFromCategories(run.Dashboard.Categories),
		run.Dashboard.Quality.Complete,
	)
	if reason := reportMemoryReasonFor(run.Dashboard.MinimumAvailableReason); reason != "" {
		infoBanner(trf("reports.metrics.system_available_memory_note", "reason", reason))
	}
	reportFactSummary(run)
}

func reportPassRate(quality core.ReportQuality) (value, detail string) {
	counts, detail := reportRate(quality.StudioCounts), tr("reports.metrics.answer_pass_detail")
	if !quality.Complete || quality.Numerator == nil || quality.Denominator == nil || *quality.Denominator <= 0 {
		return counts, detail
	}
	return fmt.Sprintf("%.1f%%", float64(*quality.Numerator)*100/float64(*quality.Denominator)), counts + " · " + detail
}

func reportFactSummary(run core.ReportRun) {
	d := run.Dashboard
	if d.Quality.Numerator == nil && d.Quality.Denominator == nil && run.Summary.CompletionRate.Numerator == nil &&
		run.Summary.CompletionRate.Denominator == nil && d.Latency.P50 == nil && d.SampledPeakRSSBytes == nil {
		prettyText(tr("reports.metrics.no_summary")).Style(s.TextColor(s.Palette.TextMuted))
	}
}

func reportStatRow(label, value string, muted bool) {
	c := ui.Current()
	t := design.TokensOf()
	isMuted := muted || value == "" || value == "—"
	lblNatW := c.ShapeText(label, s.FontSize(t.Type.Caption), 0).Width
	lblMinW := min(float32(160), float32(math.Ceil(float64(lblNatW)))+2)
	ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
		lblEl := secondaryCaption(label).Style(s.Grow(1), s.MinWidth(lblMinW), s.SingleLine(true))
		design.TooltipIfTruncated(lblEl, label, label, t.Type.Caption, false)
		valAttrs := []s.Attr{s.FontFeatures("tnum"), s.TextColor(pick(isMuted, t.Color.FgTertiary, t.Color.FgPrimary)), s.MinWidth(0)}
		if !isMuted {
			valAttrs = append(valAttrs, s.FontWeight(s.Bold))
		}
		ui.Text(value).Style(valAttrs...).Selectable().
			Label(trf("device.row.aria_label", "label", label, "value", value))
	})
}

func reportTelemetryBand(run core.ReportRun) {
	t := design.TokensOf()
	renderPane := func(icon func() *ui.SVG, title string, body func()) {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(t.Space.Rel.Tight), s.Padding(t.Card.PaddingY, t.Card.PaddingX)).Children(func() {
			hCenter(t.Space.Rel.Tight, func() {
				design.Icon(icon).Style(s.Width(14), s.Height(14), s.TextColor(t.Color.FgTertiary), s.NoShrink(true))
				heading(title, 3)
			}).Style(s.Width(s.Fill))
			body()
		})
	}
	left := func() {
		renderPane(remixicon.Gauge, tr("reports.throughput.title"), func() { reportThroughputBody(run) })
	}
	right := func() {
		renderPane(remixicon.Clock, tr("reports.intervals.title"), func() { reportOutputIntervalsBody(run) })
	}
	card := design.ApplyMaterial(ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(0)), design.MaterialCard)
	compact := isCompactContainer(card, 0)
	card.Children(func() {
		if compact {
			left()
			cardDivider()
			right()
			return
		}
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Stretch), s.Gap(0)).Children(func() {
			left()
			cardVerticalDivider()
			right()
		})
	})
}

func reportThroughputBody(run core.ReportRun) {
	throughput := run.Dashboard.Throughput
	if throughput == nil {
		tertiaryCaption(tr("reports.metrics.not_measured"))
		return
	}
	vStack(0, func() {
		if throughput.DecodeTokensPerSecond != nil {
			reportStatRow(tr("reports.throughput.decode_tokens_per_sec"), reportPerSecondFor(throughput.DecodeTokensPerSecond, throughput.DecodeTokensPerSecondReason), false)
			reportKVDivider()
		}
		reportStatRow(tr("reports.throughput.requests_per_sec"), reportPerSecondFor(throughput.RequestsPerSecond, throughput.RequestsPerSecondReason), throughput.RequestsPerSecond == nil)
		reportKVDivider()
		reportStatRow(tr("reports.throughput.output_tokens_per_sec"), reportPerSecondFor(throughput.OutputTokensPerSecond, throughput.OutputTokensPerSecondReason), throughput.OutputTokensPerSecond == nil)
		reportKVDivider()
		reportStatRow(tr("reports.throughput.goodput_per_sec"), reportPerSecondFor(throughput.GoodputPerSecond, throughput.GoodputPerSecondReason), throughput.GoodputPerSecond == nil)
	})
}

func reportPerSecondFor(value *float64, reason *string) string {
	if value == nil {
		return reportThroughputReasonFor(reason)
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

func reportThroughputReasonFor(reason *string) string {
	raw := emptyText(reason)
	if raw == "" {
		return "—"
	}
	if msg, ok := l10nLookupPrefix(design.ContextLocale(), "reports.throughput.reason.", raw); ok {
		return msg
	}
	return raw
}

func reportOutputIntervalsBody(run core.ReportRun) {
	intervals := run.Dashboard.OutputBlockIntervals
	if intervals == nil {
		tertiaryCaption(tr("reports.metrics.not_measured"))
		return
	}
	vStack(0, func() {
		reportStatRow(tr("reports.intervals.median"), reportMilliseconds(intervals.P50), intervals.P50 == nil)
		reportKVDivider()
		reportStatRow("P95", reportIntervalP95For(intervals), intervals.P95 == nil)
	})
	if reason := reportIntervalReasonFor(intervals.Reason); reason != "" {
		secondaryCaption(reason)
	}
}

func reportIntervalP95For(intervals *core.ReportOutputBlockIntervals) string {
	if intervals.P95 == nil {
		if emptyText(intervals.P95Reason) == "insufficient_samples" {
			return trf("reports.intervals.p95_insufficient_value", "value", "—")
		}
		return "—"
	}
	value := reportMilliseconds(intervals.P95)
	if intervals.IntervalCount >= 20 && intervals.IntervalCount < 100 {
		return trf("reports.intervals.p95_with_n", "value", value, "count", intervals.IntervalCount)
	}
	return value
}

func reportMilliseconds(value *float64) string {
	if value == nil {
		return "—"
	}
	return fmt.Sprintf("%.2f ms", *value)
}

func reportIntervalReasonFor(reason *string) string {
	raw, loc := emptyText(reason), design.ContextLocale()
	if msg, ok := l10nLookupPrefix(loc, "reports.intervals.reason.", raw); ok {
		return msg
	}
	if msg, ok := l10nLookupPrefix(loc, "reports.throughput.reason.", raw); ok {
		return msg
	}
	return raw
}
