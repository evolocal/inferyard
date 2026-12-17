package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func reportRunLineWithMeta(meta reportCardMeta, run core.ReportListRun) string {
	var prefixParts []string
	if run.Model != "" && (meta.multi || reportText(run.Model) != meta.heading) {
		prefixParts = append(prefixParts, reportListRunTitle(run))
	}
	if meta.multi {
		prefixParts = appendNonEmpty(prefixParts, run.Engine)
		if run.ContextSize != nil && *run.ContextSize > 0 && meta.multiContext {
			prefixParts = append(prefixParts, formatContextTokens(*run.ContextSize))
		}
		if !meta.sharedBundle && run.BundleLabel != "" {
			prefixParts = append(prefixParts, displayValue(run.BundleLabel))
		}
	}
	prefix := ""
	if len(prefixParts) > 0 {
		prefix = strings.Join(prefixParts, " · ") + " · "
	}
	q := run.Quality
	if q.Numerator == nil || q.Denominator == nil {
		return prefix + tr("reports.list.pass_unrecorded")
	}
	line := prefix + trf("reports.list.pass_rate", "rate", reportRate(q.StudioCounts))
	if !q.Complete {
		return trf("reports.list.pass_rate_partial", "line", line)
	}
	return line
}

type reportAggregateMetrics struct {
	engine, backend, contextText, passText, speedValue, speedLabel, memText string
	engineCount                                                             int
	hasPass, partialPass, hasSpeed, hasMem, isBest                          bool
	passRatio                                                               float64
	passDot                                                                 s.Color
}

func summarizeReportRowMetrics(report core.ReportSummary) reportAggregateMetrics {
	m := reportAggregateMetrics{passDot: tokens().Color.BorderStrong}
	if len(report.RunSummaries) == 0 {
		return m
	}
	allDecode, single := reportSummaryAllDecode(report), len(report.RunSummaries) == 1
	m.speedLabel, m.isBest = tr(pick(allDecode, "speed.metric.decode", "common.metric.output_throughput")), !single
	engines := map[string]bool{}
	if backends := reportSummaryBackends(report); len(backends) == 1 {
		m.backend = core.ComputeBackendLabel(backends[0])
	}
	if single && report.RunSummaries[0].ContextSize != nil && *report.RunSummaries[0].ContextSize > 0 {
		m.contextText = formatContextTokens(*report.RunSummaries[0].ContextSize)
	}
	var bestPassRatio, bestSpeed, maxMem float64 = -1, -1, -1
	for _, run := range report.RunSummaries {
		if eng := strings.TrimSpace(run.Engine); eng != "" {
			if m.engine == "" {
				m.engine = eng
			}
			engines[eng] = true
		}
		if run.Quality.Numerator != nil && run.Quality.Denominator != nil && *run.Quality.Denominator > 0 {
			ratio := float64(*run.Quality.Numerator) / float64(*run.Quality.Denominator)
			if !m.hasPass || ratio > bestPassRatio {
				m.hasPass, bestPassRatio, m.passRatio = true, ratio, ratio
				m.passText, m.partialPass, m.passDot = reportRate(run.Quality.StudioCounts), single && !run.Quality.Complete, reportQualityDotColor(run.Quality, ratio)
			}
		}
		if speed := reportListRunSpeed(run, allDecode); speed != nil && (!m.hasSpeed || *speed > bestSpeed) {
			m.hasSpeed, bestSpeed, m.speedValue = true, *speed, reportDecimal(*speed)
		}
		if run.PeakRSSBytes != nil && (!m.hasMem || *run.PeakRSSBytes > maxMem) {
			m.hasMem, maxMem, m.memText = true, *run.PeakRSSBytes, fmt.Sprintf("%.2f GiB", *run.PeakRSSBytes/(1<<30))
		}
	}
	m.engineCount = len(engines)
	return m
}

func renderReportEngineCell(metrics reportAggregateMetrics, width float32) {
	t := tokens()
	ui.Column().Style(s.Width(width), s.NoShrink(true), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)).Children(func() {
		switch {
		case metrics.engineCount > 1:
			engCountText := trf("reports.list.engines_count", "count", metrics.engineCount)
			engCountEl := ui.Text(engCountText).Style(s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.MinWidth(0), s.SingleLine(true))
			reportTruncatedTooltip(engCountEl, engCountText, engCountText, t.Type.Caption, 400)
			if metrics.backend != "" {
				backEl := ui.Text(metrics.backend).Style(s.FontSize(t.Type.ShellLabel), s.TextColor(t.Color.FgTertiary), s.MinWidth(0), s.SingleLine(true))
				studioTooltipIfTruncated(backEl, metrics.backend, metrics.backend, t.Type.ShellLabel, false)
			}
		case metrics.engine != "":
			hCenter(t.Space.Rel.Atomic, func() {
				renderBrandEngineIcon(metrics.engine, 12, t.Color.FgSecondary)
				engEl := ui.Text(metrics.engine).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgPrimary), s.MinWidth(0), s.Shrink(1), s.SingleLine(true)).TruncateMiddle()
				reportTruncatedTooltip(engEl, metrics.engine, metrics.engine, t.Type.Caption, 400)
			}).Style(s.Width(s.Fill), s.MinWidth(0))
			if sub := joinNonEmptyParts(metrics.backend, metrics.contextText); sub != "" {
				subEl := ui.Text(sub).Style(s.FontSize(t.Type.ShellLabel), s.FontFeatures("tnum"), s.TextColor(t.Color.FgTertiary), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
				studioTooltipIfTruncated(subEl, sub, sub, t.Type.ShellLabel, false)
			}
		case metrics.backend != "":
			backEl := secondaryCaption(metrics.backend).Style(s.MinWidth(0), s.SingleLine(true))
			studioTooltipIfTruncated(backEl, metrics.backend, metrics.backend, t.Type.Caption, false)
			if metrics.contextText != "" {
				ctxEl := ui.Text(metrics.contextText).Style(s.FontSize(t.Type.ShellLabel), s.FontFeatures("tnum"), s.TextColor(t.Color.FgTertiary), s.MinWidth(0), s.SingleLine(true))
				studioTooltipIfTruncated(ctxEl, metrics.contextText, metrics.contextText, t.Type.ShellLabel, false)
			}
		case metrics.contextText != "":
			captionNum(metrics.contextText).Style(s.MinWidth(0), s.SingleLine(true))
		default:
			tertiaryCaption("—")
		}
	})
}

func renderReportPassCell(metrics reportAggregateMetrics, width float32) {
	t := tokens()
	ui.Column().Style(s.Width(width), s.NoShrink(true), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)).Children(func() {
		if !metrics.hasPass {
			tertiaryCaption("—")
			return
		}
		passLabel := pick(metrics.isBest, trf("reports.list.best_inline", "value", metrics.passText), metrics.passText)
		hCenter(t.Space.Rel.Atomic, func() {
			ui.Box().Style(s.Width(6), s.Height(6), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(metrics.passDot))
			ui.Text(passLabel).Style(s.FontSize(t.Type.Caption), s.FontWeight(600), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.NoShrink(true), s.SingleLine(true))
		}).Style(s.Width(s.Fill))
		reportRatioBar(metrics.passRatio, min(width-16, 88), 4, metrics.passDot)
	})
}

func renderReportSpeedCell(metrics reportAggregateMetrics, width float32) {
	t := tokens()
	cell := ui.Column().Style(s.Width(width), s.NoShrink(true), s.MinWidth(0), s.Align(s.End), s.Gap(t.Space.Rel.Atomic))
	if metrics.hasSpeed {
		cell.Label(metrics.speedLabel + " " + metrics.speedValue + " tok/s")
	}
	cell.Children(func() {
		if !metrics.hasSpeed {
			tertiaryCaption("—")
			return
		}
		ui.Row().Style(s.Justify(s.End), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			ui.Text(metrics.speedValue).Style(s.FontSize(t.Type.Caption), s.FontWeight(600), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.NoShrink(true), s.SingleLine(true))
			ui.Text("tok/s").Style(s.FontSize(t.Type.ShellLabel), s.TextColor(t.Color.FgTertiary), s.NoShrink(true), s.SingleLine(true))
		})
		lblEl := ui.Text(metrics.speedLabel).Style(s.FontSize(t.Type.ShellLabel), s.TextColor(t.Color.FgTertiary), s.MinWidth(0), s.MaxWidth(width), s.SingleLine(true))
		studioTooltipIfTruncated(lblEl, metrics.speedLabel, metrics.speedLabel, t.Type.ShellLabel, false)
	})
}

func renderReportMemoryCell(metrics reportAggregateMetrics, width float32) {
	ui.Row().Style(s.Width(width), s.NoShrink(true), s.MinWidth(0), s.Justify(s.End)).Children(func() {
		if metrics.hasMem {
			captionNum(metrics.memText).Style(s.NoShrink(true), s.SingleLine(true))
		} else {
			tertiaryCaption("—")
		}
	})
}

func renderReportCompactMetrics(metrics reportAggregateMetrics) {
	t := tokens()
	var engineSummary string
	switch {
	case metrics.engineCount > 1:
		engineSummary = joinNonEmptyParts(trf("reports.list.engines_count", "count", metrics.engineCount), metrics.backend)
	case metrics.engine != "":
		engineSummary = joinNonEmptyParts(metrics.engine, metrics.backend, metrics.contextText)
	default:
		engineSummary = joinNonEmptyParts(metrics.backend, metrics.contextText)
	}
	if engineSummary == "" && !metrics.hasPass && !metrics.hasSpeed && !metrics.hasMem {
		return
	}
	hWrapCenter(t.Space.Rel.Group, func() {
		if engineSummary != "" {
			hCenter(t.Space.Rel.Atomic, func() {
				if metrics.engineCount <= 1 && metrics.engine != "" {
					renderBrandEngineIcon(metrics.engine, 11, t.Color.FgSecondary)
				}
				engSumEl := captionNum(engineSummary).Style(s.MinWidth(0), s.SingleLine(true))
				reportTruncatedTooltip(engSumEl, engineSummary, engineSummary, t.Type.Caption, 400)
			}).Style(s.MinWidth(0))
		}
		if metrics.hasPass {
			passLabel := pick(metrics.isBest, trf("reports.list.best_inline", "value", metrics.passText), metrics.passText)
			hCenter(t.Space.Rel.Atomic, func() {
				ui.Box().Style(s.Width(6), s.Height(6), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(metrics.passDot))
				ui.Text(passLabel).Style(s.FontSize(t.Type.Caption), s.FontWeight(600), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.NoShrink(true), s.SingleLine(true))
				reportRatioBar(metrics.passRatio, 44, 4, metrics.passDot)
			})
		}
		if metrics.hasSpeed {
			hCenter(t.Space.Rel.Atomic, func() {
				ui.Text(metrics.speedValue+" tok/s").Style(s.FontSize(t.Type.Caption), s.FontWeight(600), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.NoShrink(true), s.SingleLine(true))
				ui.Text(metrics.speedLabel).Style(s.FontSize(t.Type.ShellLabel), s.TextColor(t.Color.FgTertiary), s.NoShrink(true), s.SingleLine(true))
			}).Label(metrics.speedLabel + " " + metrics.speedValue + " tok/s")
		}
		if metrics.hasMem {
			captionNum(metrics.memText).Style(s.SingleLine(true))
		}
	}).Style(s.Width(s.Fill), s.Padding(t.Space.Inset.ControlY, 0, 0, 0))
}

type reportSubRunRowSpec struct {
	rowKey       string
	idx          int
	totalRuns    int
	cardMeta     reportCardMeta
	allDecode    bool
	multiBackend bool
	layout       reportTableLayout
	run          core.ReportListRun
	openRun      func(int)
}

type reportSubRunVisual struct {
	hasRatio         bool
	ratio            float64
	dotColor         s.Color
	rowLine, engMeta string
	speed            *float64
	key              string
	leftPad, numMinW float32
}

func prepareReportSubRunVisual(spec reportSubRunRowSpec) reportSubRunVisual {
	t, q := tokens(), spec.run.Quality
	vis := reportSubRunVisual{
		hasRatio: q.Numerator != nil && q.Denominator != nil && *q.Denominator > 0,
		dotColor: t.Color.BorderStrong,
		rowLine:  reportRunLineWithMeta(spec.cardMeta, spec.run),
		speed:    reportListRunSpeed(spec.run, spec.allDecode),
		engMeta:  strings.TrimSpace(spec.run.Engine),
		key:      fmt.Sprintf("%s-run-%d", spec.rowKey, spec.idx),
		leftPad:  spec.layout.padX + 36,
		numMinW:  max(float32(26), tabularSampleWidth(fmt.Sprintf("#%d", max(100, spec.totalRuns)), t.Type.Caption, 400)),
	}
	if vis.hasRatio {
		vis.ratio = float64(*q.Numerator) / float64(*q.Denominator)
		vis.dotColor = reportQualityDotColor(q, vis.ratio)
	}
	if vis.engMeta == "" && !spec.multiBackend {
		vis.engMeta = core.ComputeBackendLabel(spec.run.Backend)
	}
	if spec.run.ContextSize != nil && *spec.run.ContextSize > 0 {
		vis.engMeta = joinNonEmptyParts(vis.engMeta, formatContextTokens(*spec.run.ContextSize))
	}
	return vis
}

func setupReportSubRunRow(el ui.Element, spec reportSubRunRowSpec, rowLine string) {
	t := tokens()
	guideX, guideColor := spec.layout.padX+14, t.Color.BorderDefault
	if spec.openRun != nil {
		el.Role(ui.RoleButton).Focusable().Label(rowLine).OnClick(func() { spec.openRun(spec.idx) })
		applyHoverPressBg(el, s.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	}
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		y0, h := r.Y, r.H
		if spec.idx == 0 {
			y0, h = y0+6, h-6
		}
		if spec.idx == spec.totalRuns-1 {
			h -= 6
		}
		if h > 0 {
			p.Fill(ui.Rect{X: r.X + guideX, Y: y0, W: 2, H: h}, guideColor, 1)
		}
	})
}

func renderReportSubRunRow(spec reportSubRunRowSpec) {
	vis := prepareReportSubRunVisual(spec)
	if spec.layout.compact {
		renderReportSubRunCompactRow(spec, vis)
		return
	}
	renderReportSubRunWideRow(spec, vis)
}

func renderReportSubRunCompactRow(spec reportSubRunRowSpec, vis reportSubRunVisual) {
	t, run := tokens(), spec.run
	row := ui.Column().Key(vis.key).Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.NestedY, spec.layout.padX, t.Space.Inset.NestedY, vis.leftPad))
	setupReportSubRunRow(row, spec, vis.rowLine)
	row.Children(func() {
		hCenter(t.Space.Rel.Tight, func() {
			mutedNum(fmt.Sprintf("#%d", spec.idx+1)).Style(s.MinWidth(vis.numMinW), s.NoShrink(true), s.SingleLine(true))
			title := reportListRunTitle(run)
			titleEl := ui.Text(title).Style(s.FontSize(t.Type.Caption), s.FontWeight(500), s.TextColor(t.Color.FgPrimary), s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
			tooltipOnParentIfTruncated(row, titleEl, title, t.Type.Caption, 500)
			design.Icon(remixicon.ChevronRight).Style(s.Width(14), s.Height(14), s.TextColor(t.Color.FgTertiary), s.NoShrink(true)).Role(ui.RoleNone)
		}).Style(s.Width(s.Fill), s.MinWidth(0))
		hWrapCenter(t.Space.Rel.Tight, func() {
			if spec.multiBackend {
				computeBackendBadge(run.Backend)
			}
			if vis.engMeta != "" {
				captionNum(vis.engMeta).Style(s.MinWidth(0), s.SingleLine(true))
			}
			if vis.hasRatio {
				hCenter(t.Space.Rel.Atomic, func() {
					ui.Box().Style(s.Width(5), s.Height(5), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(vis.dotColor))
					ui.Text(reportRate(run.Quality.StudioCounts)).Style(s.FontSize(t.Type.Caption), s.FontWeight(500), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.NoShrink(true), s.SingleLine(true))
				})
			}
			if vis.speed != nil {
				ui.Text(reportDecimal(*vis.speed)+" tok/s").Style(s.FontSize(t.Type.Caption), s.FontWeight(500), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.NoShrink(true), s.SingleLine(true))
			}
			if run.PeakRSSBytes != nil {
				captionNum(fmt.Sprintf("%.2f GiB", *run.PeakRSSBytes/(1<<30))).Style(s.NoShrink(true), s.SingleLine(true))
			}
		}).Style(s.Width(s.Fill), s.Padding(0, 0, 0, t.Space.Scale.S7))
	})
}

func renderReportSubRunWideRow(spec reportSubRunRowSpec, vis reportSubRunVisual) {
	t, run, layout := tokens(), spec.run, spec.layout
	row := ui.Row().Key(vis.key).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(layout.colGap), s.Padding(t.Space.Inset.NestedY, layout.padX, t.Space.Inset.NestedY, vis.leftPad))
	setupReportSubRunRow(row, spec, vis.rowLine)
	row.Children(func() {
		ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
			mutedNum(fmt.Sprintf("#%d", spec.idx+1)).Style(s.MinWidth(vis.numMinW), s.NoShrink(true), s.SingleLine(true))
			title := reportListRunTitle(run)
			titleEl := ui.Text(title).Style(s.FontSize(t.Type.Caption), s.FontWeight(500), s.TextColor(t.Color.FgPrimary), s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
			tooltipOnParentIfTruncated(row, titleEl, title, t.Type.Caption, 500)
		})
		ui.Row().Style(s.Width(layout.engineW), s.NoShrink(true), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			if hasBadge := spec.multiBackend && computeBackendBadge(run.Backend); vis.engMeta != "" || !hasBadge {
				engText := nonEmptyOrMissing(vis.engMeta)
				engEl := captionNum(engText).Style(s.MinWidth(0), s.Shrink(1), s.SingleLine(true)).TruncateMiddle()
				if vis.engMeta != "" {
					tooltipOnParentIfTruncated(row, engEl, vis.engMeta, t.Type.Caption, 400)
				}
			}
		})
		ui.Row().Style(s.Width(layout.passW), s.NoShrink(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			if vis.hasRatio {
				rateW := max(float32(72), tabularSampleWidth("120 / 120", t.Type.Caption, 600))
				ui.Box().Style(s.Width(6), s.Height(6), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(vis.dotColor))
				ui.Text(reportRate(run.Quality.StudioCounts)).Style(s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.Width(rateW), s.NoShrink(true), s.SingleLine(true))
				reportRatioBar(vis.ratio, max(20, layout.passW-rateW-18), 4, vis.dotColor)
			} else {
				tertiaryCaption("—")
			}
		})
		ui.Row().Style(s.Width(layout.throughputW), s.NoShrink(true), s.Justify(s.End), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			if vis.speed != nil {
				ui.Text(reportDecimal(*vis.speed)).Style(s.FontSize(t.Type.Caption), s.FontWeight(600), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.SingleLine(true))
				ui.Text("tok/s").Style(s.FontSize(t.Type.ShellLabel), s.TextColor(t.Color.FgTertiary), s.SingleLine(true))
			} else {
				tertiaryCaption("—")
			}
		})
		ui.Row().Style(s.Width(layout.memoryW), s.NoShrink(true), s.Justify(s.End)).Children(func() {
			if run.PeakRSSBytes != nil {
				captionNum(fmt.Sprintf("%.2f GiB", *run.PeakRSSBytes/(1<<30))).Style(s.SingleLine(true))
			} else {
				tertiaryCaption("—")
			}
		})
		ui.Row().Style(s.Width(layout.actionsW), s.NoShrink(true), s.Justify(s.End), s.Padding(0, t.Space.Inset.NestedY, 0, 0)).Children(func() {
			design.Icon(remixicon.ChevronRight).Style(s.Width(14), s.Height(14), s.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
		})
	})
}
