package pages

import (
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const reportTableSidebarW float32 = 232

type reportTableLayout struct {
	compact, hasActions                                          bool
	padX, colGap, engineW, passW, throughputW, memoryW, actionsW float32
}

func (s *viewState) computeReportTableLayout(reports []core.UnifiedReportSummary, sweepByRef map[string]string, containerW float32) reportTableLayout {
	t, rem := design.TokensOf(), currentTheme().Rem(1)
	padX, colGap := t.Card.Padding, t.Space.Rel.Tight
	colW := func(minW, mult float32) float32 { return max(minW, float32(math.Round(float64(rem*mult)))) }
	hdrW := func(key string) float32 { return tabularSampleWidth(tr(key), t.Type.ShellLabel, 600) }
	bestPassSample := trf("reports.list.best_inline", "value", "120 / 120")
	subRateW := max(float32(72), tabularSampleWidth("120 / 120", t.Type.Caption, 600))
	engineW := max(colW(106, 8.2), max(hdrW("common.engine"), tabularSampleWidth("llama-server", t.Type.Caption, 400)+18))
	passW := max(colW(116, 9.2), max(hdrW("reports.metrics.answer_pass"), max(tabularSampleWidth(bestPassSample, t.Type.Caption, 600)+14, subRateW+42)))
	speedValW := tabularSampleWidth("999.99", t.Type.Caption, 600) + 3 + tabularSampleWidth("tok/s", t.Type.ShellLabel, 400)
	throughputW := max(colW(108, 8.2), max(hdrW("reports.list.col.throughput"), max(tabularSampleWidth(tr("common.metric.output_throughput"), t.Type.ShellLabel, 400), speedValW)))
	memoryW := max(colW(78, 6.2), max(hdrW("common.memory"), tabularSampleWidth("128.45 GiB", t.Type.Caption, 400)))

	maxActions := 0
	for _, rep := range reports {
		secondary := pick(sweepByRef[rep.ReportRef] != "", 1, 0) + pick(rep.IsRemote && rep.SourceOnline, 2, 0)
		if secondary > 2 {
			secondary = 1
		}
		n := pick(!rep.Unreadable && len(rep.RunSummaries) > 1, 1, 0) + secondary
		maxActions = max(maxActions, n)
	}
	actionsW := t.Space.Scale.S6
	if maxActions > 0 {
		actionsW = max(max(float32(56), hdrW("reports.list.col.actions")), float32(maxActions)*squareIconButtonSize()+float32(max(0, maxActions-1))*t.Space.Rel.Tight)
	}
	if containerW <= 0 {
		containerW = estimatedContentWidth()
	}
	availW := max(float32(0), containerW-2*padX)
	fixedW := engineW + passW + throughputW + memoryW + actionsW + 5*colGap
	return reportTableLayout{
		compact:    availW > 0 && availW-fixedW < 210,
		hasActions: maxActions > 0,
		padX:       padX, colGap: colGap, engineW: engineW, passW: passW, throughputW: throughputW, memoryW: memoryW, actionsW: actionsW,
	}
}

func renderReportsTableHeader(layout reportTableLayout) {
	actionsTitle := pick(layout.hasActions, tr("reports.list.col.actions"), "")
	flexTableHeader(layout.padX, layout.colGap, false, []flexTableCol{
		{Title: tr("reports.list.col.model")}, {Title: tr("common.engine"), Width: layout.engineW},
		{Title: tr("reports.metrics.answer_pass"), Width: layout.passW},
		{Title: tr("reports.list.col.throughput"), Width: layout.throughputW, Right: true},
		{Title: tr("common.memory"), Width: layout.memoryW, Right: true},
		{Title: actionsTitle, Width: layout.actionsW, Right: true},
	})
}

func reportRatioBar(ratio float64, width, height float32, color style.Color) {
	t, ratio := design.TokensOf(), max(0, min(1, ratio))
	ui.Box().Style(style.Width(width), style.Height(height), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		rad := r.H / 2
		p.Fill(r, t.Color.BorderDefault, rad)
		if fillW := r.W * float32(ratio); fillW > 0 {
			p.Fill(ui.Rect{X: r.X, Y: r.Y, W: min(r.W, max(r.H, fillW)), H: r.H}, color, rad)
		}
	})
}

func reportTruncatedTooltip(el ui.Element, displayedText, fullText string, fontSize float32, weight int) {
	design.TooltipIfTruncatedStyled(el, displayedText, fullText, design.TooltipStyleOptions{
		FontSize:   fontSize,
		FontWeight: weight,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func collapseExclusivityBadge(key, status string) {
	trimmed := strings.TrimSpace(status)
	if trimmed != core.ExclusivityExclusive && trimmed != core.ExclusivityExternal {
		return
	}
	ui.Box().Key(key).Style(style.NoShrink(true), collapseTransition()).Children(func() {
		exclusivityBadge(trimmed)
	})
}

type reportRowMetaInfo struct {
	fullBundle, bundleLabel, runCountText, shortTS, fullTS string
}

func collectReportRowMetaInfo(report core.ReportSummary) reportRowMetaInfo {
	var info reportRowMetaInfo
	if len(report.RunSummaries) <= 1 {
		info.fullBundle = reportBundleLabel(report)
	} else {
		if shared, ok := reportSharedBundleLabel(report); ok {
			info.fullBundle = shared
		}
		info.runCountText = trf("reports.list.run_count", "count", len(report.RunIds))
	}
	info.bundleLabel = shortReportBundleLabel(info.fullBundle)
	if report.ModifiedAt != nil {
		info.shortTS, info.fullTS = formatReportListTimestamp(*report.ModifiedAt)
	}
	return info
}

func renderReportMetaSourcePart(spec reportTableRowSpec) {
	c := ui.Current()
	t, maxNodeW := design.TokensOf(), c.Theme().Rem(11)
	if !spec.isRemote {
		localEl := ui.Text(spec.sourceName).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(t.Color.FgSecondary), style.MaxWidth(maxNodeW), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
		reportTruncatedTooltip(localEl, spec.sourceName, spec.sourceName, t.Type.Caption, 500)
		return
	}
	tipParts := []string{trf("nodes.reports.remote", "node", spec.sourceName), tr(pick(spec.verifiedFromRaw, "nodes.reports.verified", "nodes.reports.unverified"))}
	if !spec.sourceOnline {
		tipParts = append(tipParts, tr("nodes.reports.offline"))
	}
	nodeCluster := ui.Row().Style(style.MinWidth(0), style.Shrink(1), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic))
	nodeCluster.Children(func() {
		dotAttrs := []style.Attr{style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.NoShrink(true)}
		if spec.sourceOnline {
			dotAttrs = append(dotAttrs, style.Background(t.Color.Success.Solid))
		} else {
			dotAttrs = append(dotAttrs, style.BorderWidth(1.25), style.BorderColor(t.Color.FgTertiary))
		}
		ui.Box().Style(dotAttrs...)
		ui.Text(spec.sourceName).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(t.Color.FgSecondary), style.MaxWidth(maxNodeW), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
		iconFn := pick(spec.verifiedFromRaw, remixicon.CircleCheck, remixicon.Info)
		iconCol := pick(spec.verifiedFromRaw, semanticAccentColor(t.Color.Success), t.Color.FgTertiary)
		design.Icon(iconFn).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.TextColor(iconCol)).Role(ui.RoleNone)
	})
	design.Tooltip(nodeCluster, strings.Join(tipParts, " · "))
}

func renderReportRowMetaLine(spec reportTableRowSpec) {
	t := design.TokensOf()
	meta := collectReportRowMetaInfo(spec.report)
	showExclusive := spec.exclusivity == core.ExclusivityExclusive
	if !spec.showSource && !showExclusive && meta.bundleLabel == "" && meta.runCountText == "" && meta.shortTS == "" {
		return
	}
	hWrapCenter(t.Space.Rel.Atomic, func() {
		hasPrev := false
		emitPart := func(fn func()) {
			if hasPrev {
				hCenter(t.Space.Rel.Atomic, func() {
					tertiaryCaption("·").Style(style.NoShrink(true), style.SingleLine(true))
					fn()
				}).Style(style.MinWidth(0))
			} else {
				fn()
			}
			hasPrev = true
		}
		if spec.showSource && spec.sourceName != "" {
			emitPart(func() { renderReportMetaSourcePart(spec) })
		}
		if showExclusive {
			emitPart(func() {
				ui.Text(tr("reports.exclusivity.exclusive")).Style(style.FontSize(t.Type.Caption), style.TextColor(semanticAccentColor(t.Color.Success)), style.NoShrink(true), style.SingleLine(true))
			})
		}
		if meta.bundleLabel != "" {
			emitPart(func() {
				bundleEl := secondaryCaption(meta.bundleLabel).Style(style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
				reportTruncatedTooltip(bundleEl, meta.bundleLabel, meta.fullBundle, t.Type.Caption, 400)
			})
		}
		if meta.runCountText != "" {
			emitPart(func() { captionNum(meta.runCountText).Style(style.NoShrink(true), style.SingleLine(true)) })
		}
		if meta.shortTS != "" {
			emitPart(func() {
				tsEl := mutedNum(meta.shortTS).Style(style.NoShrink(true), style.SingleLine(true))
				if meta.fullTS != "" && meta.fullTS != meta.shortTS {
					design.Tooltip(tsEl, meta.fullTS)
				}
			})
		}
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}
