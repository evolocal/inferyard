package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func reportRunLineWithMeta(c *ui.Context, meta reportCardMeta, run core.ReportListRun) string {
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
		return prefix + tr(c, "reports.list.pass_unrecorded")
	}
	line := prefix + trf(c, "reports.list.pass_rate", "rate", reportRate(q.StudioCounts))
	if !q.Complete {
		return trf(c, "reports.list.pass_rate_partial", "line", line)
	}
	return line
}

type reportAggregateMetrics struct {
	engine, backend, contextText, passText, speedValue, speedLabel, memText string
	engineCount                                                             int
	hasPass, partialPass, hasSpeed, hasMem, isBest                          bool
	passRatio                                                               float64
	passDot                                                                 ui.Color
}

func summarizeReportRowMetrics(c *ui.Context, report core.ReportSummary) reportAggregateMetrics {
	m := reportAggregateMetrics{passDot: tokens(c).Color.BorderStrong}
	if len(report.RunSummaries) == 0 {
		return m
	}
	allDecode, single := reportSummaryAllDecode(report), len(report.RunSummaries) == 1
	m.speedLabel, m.isBest = tr(c, pick(allDecode, "speed.metric.decode", "common.metric.output_throughput")), !single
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
				m.passText, m.partialPass, m.passDot = reportRate(run.Quality.StudioCounts), single && !run.Quality.Complete, reportQualityDotColor(c, run.Quality, ratio)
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

func renderReportEngineCell(c *ui.Context, metrics reportAggregateMetrics, width float32) {
	t := tokens(c)
	ui.Column(c).Width(width).Shrink(0).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
		switch {
		case metrics.engineCount > 1:
			engCountText := trf(c, "reports.list.engines_count", "count", metrics.engineCount)
			engCountEl := ui.Text(c, engCountText).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgPrimary).MinWidth(0).SingleLine()
			reportTruncatedTooltip(c, engCountEl, engCountText, engCountText, t.Type.Caption, 400)
			if metrics.backend != "" {
				backEl := ui.Text(c, metrics.backend).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
				studioTooltipIfTruncated(c, backEl, metrics.backend, metrics.backend, t.Type.ShellLabel, false)
			}
		case metrics.engine != "":
			hCenter(c, t.Space.Rel.Atomic, func() {
				renderBrandEngineIcon(c, metrics.engine, 12, t.Color.FgSecondary)
				engEl := ui.Text(c, metrics.engine).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
				reportTruncatedTooltip(c, engEl, metrics.engine, metrics.engine, t.Type.Caption, 400)
			}).FillWidth().MinWidth(0)
			if sub := joinNonEmptyParts(metrics.backend, metrics.contextText); sub != "" {
				subEl := ui.Text(c, sub).FontSize(t.Type.ShellLabel).FontFeatures("tnum").TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine().TruncateMiddle()
				studioTooltipIfTruncated(c, subEl, sub, sub, t.Type.ShellLabel, false)
			}
		case metrics.backend != "":
			backEl := secondaryCaption(c, metrics.backend).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, backEl, metrics.backend, metrics.backend, t.Type.Caption, false)
			if metrics.contextText != "" {
				ctxEl := ui.Text(c, metrics.contextText).FontSize(t.Type.ShellLabel).FontFeatures("tnum").TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
				studioTooltipIfTruncated(c, ctxEl, metrics.contextText, metrics.contextText, t.Type.ShellLabel, false)
			}
		case metrics.contextText != "":
			captionNum(c, metrics.contextText).MinWidth(0).SingleLine()
		default:
			tertiaryCaption(c, "—")
		}
	})
}

func renderReportPassCell(c *ui.Context, metrics reportAggregateMetrics, width float32) {
	t := tokens(c)
	ui.Column(c).Width(width).Shrink(0).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
		if !metrics.hasPass {
			tertiaryCaption(c, "—")
			return
		}
		passLabel := pick(metrics.isBest, trf(c, "reports.list.best_inline", "value", metrics.passText), metrics.passText)
		hCenter(c, t.Space.Rel.Atomic, func() {
			ui.Box(c).Size(6, 6).Radius(t.Radius.Full).Shrink(0).Background(metrics.passDot)
			ui.Text(c, passLabel).FontSize(t.Type.Caption).FontWeight(600).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
		}).FillWidth()
		reportRatioBar(c, metrics.passRatio, min(width-16, 88), 4, metrics.passDot)
	})
}

func renderReportSpeedCell(c *ui.Context, metrics reportAggregateMetrics, width float32) {
	t := tokens(c)
	cell := ui.Column(c).Width(width).Shrink(0).MinWidth(0).AlignItems(ui.End).Gap(t.Space.Rel.Atomic)
	if metrics.hasSpeed {
		cell.Label(metrics.speedLabel + " " + metrics.speedValue + " tok/s")
	}
	cell.Children(func() {
		if !metrics.hasSpeed {
			tertiaryCaption(c, "—")
			return
		}
		ui.Row(c).Justify(ui.End).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			ui.Text(c, metrics.speedValue).FontSize(t.Type.Caption).FontWeight(600).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
			ui.Text(c, "tok/s").FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).Shrink(0).SingleLine()
		})
		lblEl := ui.Text(c, metrics.speedLabel).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).MinWidth(0).MaxWidth(width).SingleLine()
		studioTooltipIfTruncated(c, lblEl, metrics.speedLabel, metrics.speedLabel, t.Type.ShellLabel, false)
	})
}

func renderReportMemoryCell(c *ui.Context, metrics reportAggregateMetrics, width float32) {
	ui.Row(c).Width(width).Shrink(0).MinWidth(0).Justify(ui.End).Children(func() {
		if metrics.hasMem {
			captionNum(c, metrics.memText).Shrink(0).SingleLine()
		} else {
			tertiaryCaption(c, "—")
		}
	})
}

func renderReportCompactMetrics(c *ui.Context, metrics reportAggregateMetrics) {
	t := tokens(c)
	var engineSummary string
	switch {
	case metrics.engineCount > 1:
		engineSummary = joinNonEmptyParts(trf(c, "reports.list.engines_count", "count", metrics.engineCount), metrics.backend)
	case metrics.engine != "":
		engineSummary = joinNonEmptyParts(metrics.engine, metrics.backend, metrics.contextText)
	default:
		engineSummary = joinNonEmptyParts(metrics.backend, metrics.contextText)
	}
	if engineSummary == "" && !metrics.hasPass && !metrics.hasSpeed && !metrics.hasMem {
		return
	}
	hWrapCenter(c, t.Space.Rel.Group, func() {
		if engineSummary != "" {
			hCenter(c, t.Space.Rel.Atomic, func() {
				if metrics.engineCount <= 1 && metrics.engine != "" {
					renderBrandEngineIcon(c, metrics.engine, 11, t.Color.FgSecondary)
				}
				engSumEl := captionNum(c, engineSummary).MinWidth(0).SingleLine()
				reportTruncatedTooltip(c, engSumEl, engineSummary, engineSummary, t.Type.Caption, 400)
			}).MinWidth(0)
		}
		if metrics.hasPass {
			passLabel := pick(metrics.isBest, trf(c, "reports.list.best_inline", "value", metrics.passText), metrics.passText)
			hCenter(c, t.Space.Rel.Atomic, func() {
				ui.Box(c).Size(6, 6).Radius(t.Radius.Full).Shrink(0).Background(metrics.passDot)
				ui.Text(c, passLabel).FontSize(t.Type.Caption).FontWeight(600).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
				reportRatioBar(c, metrics.passRatio, 44, 4, metrics.passDot)
			})
		}
		if metrics.hasSpeed {
			hCenter(c, t.Space.Rel.Atomic, func() {
				ui.Text(c, metrics.speedValue+" tok/s").FontSize(t.Type.Caption).FontWeight(600).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
				ui.Text(c, metrics.speedLabel).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).Shrink(0).SingleLine()
			}).Label(metrics.speedLabel + " " + metrics.speedValue + " tok/s")
		}
		if metrics.hasMem {
			captionNum(c, metrics.memText).SingleLine()
		}
	}).FillWidth().Padding(t.Space.Inset.ControlY, 0, 0, 0)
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
	dotColor         ui.Color
	rowLine, engMeta string
	speed            *float64
	key              string
	leftPad, numMinW float32
}

func prepareReportSubRunVisual(c *ui.Context, spec reportSubRunRowSpec) reportSubRunVisual {
	t, q := tokens(c), spec.run.Quality
	vis := reportSubRunVisual{
		hasRatio: q.Numerator != nil && q.Denominator != nil && *q.Denominator > 0,
		dotColor: t.Color.BorderStrong,
		rowLine:  reportRunLineWithMeta(c, spec.cardMeta, spec.run),
		speed:    reportListRunSpeed(spec.run, spec.allDecode),
		engMeta:  strings.TrimSpace(spec.run.Engine),
		key:      fmt.Sprintf("%s-run-%d", spec.rowKey, spec.idx),
		leftPad:  spec.layout.padX + 36,
		numMinW:  max(float32(26), tabularSampleWidth(c, fmt.Sprintf("#%d", max(100, spec.totalRuns)), t.Type.Caption, 400)),
	}
	if vis.hasRatio {
		vis.ratio = float64(*q.Numerator) / float64(*q.Denominator)
		vis.dotColor = reportQualityDotColor(c, q, vis.ratio)
	}
	if vis.engMeta == "" && !spec.multiBackend {
		vis.engMeta = core.ComputeBackendLabel(spec.run.Backend)
	}
	if spec.run.ContextSize != nil && *spec.run.ContextSize > 0 {
		vis.engMeta = joinNonEmptyParts(vis.engMeta, formatContextTokens(*spec.run.ContextSize))
	}
	return vis
}

func setupReportSubRunRow(c *ui.Context, el ui.Element, spec reportSubRunRowSpec, rowLine string) {
	t := tokens(c)
	guideX, guideColor := spec.layout.padX+14, t.Color.BorderDefault
	if spec.openRun != nil {
		el.Role(ui.RoleButton).Focusable().Label(rowLine).OnClick(func() { spec.openRun(spec.idx) })
		applyHoverPressBg(el, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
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

func renderReportSubRunRow(c *ui.Context, spec reportSubRunRowSpec) {
	vis := prepareReportSubRunVisual(c, spec)
	if spec.layout.compact {
		renderReportSubRunCompactRow(c, spec, vis)
		return
	}
	renderReportSubRunWideRow(c, spec, vis)
}

func renderReportSubRunCompactRow(c *ui.Context, spec reportSubRunRowSpec, vis reportSubRunVisual) {
	t, run := tokens(c), spec.run
	row := ui.Column(c.Key(vis.key)).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY, spec.layout.padX, t.Space.Inset.NestedY, vis.leftPad)
	setupReportSubRunRow(c, row, spec, vis.rowLine)
	row.Children(func() {
		hCenter(c, t.Space.Rel.Tight, func() {
			mutedNum(c, fmt.Sprintf("#%d", spec.idx+1)).MinWidth(vis.numMinW).Shrink(0).SingleLine()
			title := reportListRunTitle(run)
			titleEl := ui.Text(c, title).FontSize(t.Type.Caption).FontWeight(500).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
			tooltipOnParentIfTruncated(c, row, titleEl, title, t.Type.Caption, 500)
			components.Icon(c, remixicon.ChevronRight).Size(14, 14).TextColor(t.Color.FgTertiary).Shrink(0).Role(ui.RoleNone)
		}).FillWidth().MinWidth(0)
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			if spec.multiBackend {
				computeBackendBadge(c, run.Backend)
			}
			if vis.engMeta != "" {
				captionNum(c, vis.engMeta).MinWidth(0).SingleLine()
			}
			if vis.hasRatio {
				hCenter(c, t.Space.Rel.Atomic, func() {
					ui.Box(c).Size(5, 5).Radius(t.Radius.Full).Shrink(0).Background(vis.dotColor)
					ui.Text(c, reportRate(run.Quality.StudioCounts)).FontSize(t.Type.Caption).FontWeight(500).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
				})
			}
			if vis.speed != nil {
				ui.Text(c, reportDecimal(*vis.speed)+" tok/s").FontSize(t.Type.Caption).FontWeight(500).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
			}
			if run.PeakRSSBytes != nil {
				captionNum(c, fmt.Sprintf("%.2f GiB", *run.PeakRSSBytes/(1<<30))).Shrink(0).SingleLine()
			}
		}).FillWidth().Padding(0, 0, 0, t.Space.Scale.S7)
	})
}

func renderReportSubRunWideRow(c *ui.Context, spec reportSubRunRowSpec, vis reportSubRunVisual) {
	t, run, layout := tokens(c), spec.run, spec.layout
	row := ui.Row(c.Key(vis.key)).FillWidth().AlignItems(ui.Center).Gap(layout.colGap).Padding(t.Space.Inset.NestedY, layout.padX, t.Space.Inset.NestedY, vis.leftPad)
	setupReportSubRunRow(c, row, spec, vis.rowLine)
	row.Children(func() {
		ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			mutedNum(c, fmt.Sprintf("#%d", spec.idx+1)).MinWidth(vis.numMinW).Shrink(0).SingleLine()
			title := reportListRunTitle(run)
			titleEl := ui.Text(c, title).FontSize(t.Type.Caption).FontWeight(500).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
			reportTruncatedTooltip(c, titleEl, title, title, t.Type.Caption, 500)
		})
		ui.Row(c).Width(layout.engineW).Shrink(0).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			if hasBadge := spec.multiBackend && computeBackendBadge(c, run.Backend); vis.engMeta != "" || !hasBadge {
				engText := nonEmptyOrMissing(c, vis.engMeta)
				engEl := captionNum(c, engText).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
				if vis.engMeta != "" {
					studioTooltipIfTruncated(c, engEl, vis.engMeta, vis.engMeta, t.Type.Caption, false)
				}
			}
		})
		ui.Row(c).Width(layout.passW).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			if vis.hasRatio {
				rateW := max(float32(72), tabularSampleWidth(c, "120 / 120", t.Type.Caption, 600))
				ui.Box(c).Size(6, 6).Radius(t.Radius.Full).Shrink(0).Background(vis.dotColor)
				ui.Text(c, reportRate(run.Quality.StudioCounts)).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Width(rateW).Shrink(0).SingleLine()
				reportRatioBar(c, vis.ratio, max(20, layout.passW-rateW-18), 4, vis.dotColor)
			} else {
				tertiaryCaption(c, "—")
			}
		})
		ui.Row(c).Width(layout.throughputW).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			if vis.speed != nil {
				ui.Text(c, reportDecimal(*vis.speed)).FontSize(t.Type.Caption).FontWeight(600).FontFeatures("tnum").TextColor(t.Color.FgPrimary).SingleLine()
				ui.Text(c, "tok/s").FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).SingleLine()
			} else {
				tertiaryCaption(c, "—")
			}
		})
		ui.Row(c).Width(layout.memoryW).Shrink(0).Justify(ui.End).Children(func() {
			if run.PeakRSSBytes != nil {
				captionNum(c, fmt.Sprintf("%.2f GiB", *run.PeakRSSBytes/(1<<30))).SingleLine()
			} else {
				tertiaryCaption(c, "—")
			}
		})
		ui.Row(c).Width(layout.actionsW).Shrink(0).Justify(ui.End).Padding(0, t.Space.Inset.NestedY, 0, 0).Children(func() {
			components.Icon(c, remixicon.ChevronRight).Size(14, 14).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
		})
	})
}
