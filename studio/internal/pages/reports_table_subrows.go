package pages

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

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
	t, q := design.TokensOf(), spec.run.Quality
	vis := reportSubRunVisual{
		hasRatio: q.Numerator != nil && q.Denominator != nil && *q.Denominator > 0,
		dotColor: t.Color.BorderStrong,
		rowLine:  reportRunLineWithMeta(spec.cardMeta, spec.run),
		speed:    reportListRunSpeed(spec.run, spec.allDecode),
		engMeta:  strings.TrimSpace(spec.run.Engine),
		key:      fmt.Sprintf("%s-run-%d", spec.rowKey, spec.idx),
		leftPad:  spec.layout.padX + t.Space.Scale.S9,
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
	t := design.TokensOf()
	guideX, guideColor := spec.layout.padX+14, t.Color.BorderDefault
	rtl := ui.Current().Direction() == ui.RightToLeft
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
			gx := r.X + guideX
			if rtl {
				gx = r.X + r.W - guideX - 2
			}
			p.Fill(ui.Rect{X: gx, Y: y0, W: 2, H: h}, guideColor, 1)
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
	t, run := design.TokensOf(), spec.run
	row := ui.Column().Key(vis.key).Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Atomic), s.PaddingY(t.Space.Inset.NestedY), s.PaddingEnd(spec.layout.padX), s.PaddingStart(vis.leftPad))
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
		}).Style(s.Width(s.Fill), s.PaddingStart(t.Space.Scale.S7))
		if osOps := osOpsBreakdownFromCategories(run.Categories); osOps.Any {
			ui.Box().Style(s.Width(s.Fill), s.PaddingStart(t.Space.Scale.S7)).Children(func() {
				renderOSOpsInlineStrip(osOps, true)
			})
		}
	})
}

func renderReportSubRunWideRow(spec reportSubRunRowSpec, vis reportSubRunVisual) {
	t, run, layout := design.TokensOf(), spec.run, spec.layout
	row := ui.Row().Key(vis.key).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(layout.colGap), s.PaddingY(t.Space.Inset.NestedY), s.PaddingEnd(layout.padX), s.PaddingStart(vis.leftPad))
	setupReportSubRunRow(row, spec, vis.rowLine)
	osOps := osOpsBreakdownFromCategories(run.Categories)
	row.Children(func() {
		renderTitleRow := func() {
			ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
				mutedNum(fmt.Sprintf("#%d", spec.idx+1)).Style(s.MinWidth(vis.numMinW), s.NoShrink(true), s.SingleLine(true))
				title := reportListRunTitle(run)
				titleEl := ui.Text(title).Style(s.FontSize(t.Type.Caption), s.FontWeight(500), s.TextColor(t.Color.FgPrimary), s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
				tooltipOnParentIfTruncated(row, titleEl, title, t.Type.Caption, 500)
			})
		}
		if osOps.Any {
			vGrow(t.Space.Rel.Atomic, func() {
				renderTitleRow()
				ui.Box().Style(s.Width(s.Fill), s.PaddingStart(t.Space.Scale.S7)).Children(func() {
					renderOSOpsInlineStrip(osOps, true)
				})
			})
		} else {
			ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
				mutedNum(fmt.Sprintf("#%d", spec.idx+1)).Style(s.MinWidth(vis.numMinW), s.NoShrink(true), s.SingleLine(true))
				title := reportListRunTitle(run)
				titleEl := ui.Text(title).Style(s.FontSize(t.Type.Caption), s.FontWeight(500), s.TextColor(t.Color.FgPrimary), s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
				tooltipOnParentIfTruncated(row, titleEl, title, t.Type.Caption, 500)
			})
		}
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
		ui.Row().Style(s.Width(layout.throughputW), s.NoShrink(true), s.Justify(s.End), s.Align(s.Center)).Children(func() {
			if vis.speed != nil {
				ui.Row().Style(s.Align(s.Baseline), s.Gap(t.Space.Rel.Atomic)).Children(func() {
					ui.Text(reportDecimal(*vis.speed)).Style(s.FontSize(t.Type.Caption), s.FontWeight(600), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.SingleLine(true))
					ui.Text("tok/s").Style(s.FontSize(t.Type.ShellLabel), s.TextColor(t.Color.FgTertiary), s.SingleLine(true))
				})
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
		ui.Row().Style(s.Width(layout.actionsW), s.NoShrink(true), s.Justify(s.End), s.PaddingEnd(t.Space.Inset.NestedY)).Children(func() {
			design.Icon(remixicon.ChevronRight).Style(s.Width(14), s.Height(14), s.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
		})
	})
}
