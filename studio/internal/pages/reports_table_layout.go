package pages

import (
	"math"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const reportTableSidebarW float32 = 232

type reportTableLayout struct {
	compact                                                      bool
	padX, colGap, engineW, passW, throughputW, memoryW, actionsW float32
}

func (s *viewState) computeReportTableLayout(c *ui.Context, reports []core.UnifiedReportSummary, sweepByRef map[string]string) reportTableLayout {
	t, rem := tokens(c), c.Theme().Rem(1)
	padX, colGap := t.Card.Padding, t.Space.Rel.Tight
	colW := func(minW, mult float32) float32 { return max(minW, float32(math.Round(float64(rem*mult)))) }
	hdrW := func(key string) float32 { return tabularSampleWidth(c, tr(c, key), t.Type.ShellLabel, 600) }
	bestPassSample := trf(c, "reports.list.best_inline", "value", "120 / 120")
	subRateW := max(float32(72), tabularSampleWidth(c, "120 / 120", t.Type.Caption, 600))
	engineW := max(colW(106, 8.2), max(hdrW("common.engine"), tabularSampleWidth(c, "llama-server", t.Type.Caption, 400)+18))
	passW := max(colW(116, 9.2), max(hdrW("reports.metrics.answer_pass"), max(tabularSampleWidth(c, bestPassSample, t.Type.Caption, 600)+14, subRateW+42)))
	speedValW := tabularSampleWidth(c, "999.99", t.Type.Caption, 600) + 3 + tabularSampleWidth(c, "tok/s", t.Type.ShellLabel, 400)
	throughputW := max(colW(108, 8.2), max(hdrW("reports.list.col.throughput"), max(tabularSampleWidth(c, tr(c, "common.metric.output_throughput"), t.Type.ShellLabel, 400), speedValW)))
	memoryW := max(colW(78, 6.2), max(hdrW("common.memory"), tabularSampleWidth(c, "128.45 GiB", t.Type.Caption, 400)))

	maxActions := 1
	for _, rep := range reports {
		n := 1 + pick(!rep.Unreadable && len(rep.RunSummaries) > 1, 1, 0) + pick(sweepByRef[rep.ReportRef] != "", 1, 0) + pick(rep.IsRemote, 2, 0)
		maxActions = max(maxActions, n)
	}
	actionsW := max(max(float32(56), hdrW("reports.list.col.actions")), float32(maxActions)*squareIconButtonSize(c)+float32(max(0, maxActions-1))*6)
	availW, _ := c.Size()
	if availW > 0 {
		if s.shell != nil && s.shell.LeftExpanded() {
			availW -= reportTableSidebarW
		}
		availW -= 2*t.Space.Inset.Page + 2*padX
	}
	fixedW := engineW + passW + throughputW + memoryW + actionsW + 5*colGap
	return reportTableLayout{
		compact: compactLayout(c) || (availW > 0 && availW-fixedW < 210),
		padX:    padX, colGap: colGap, engineW: engineW, passW: passW, throughputW: throughputW, memoryW: memoryW, actionsW: actionsW,
	}
}

func renderReportsTableHeader(c *ui.Context, layout reportTableLayout) {
	flexTableHeader(c, layout.padX, layout.colGap, false, []flexTableCol{
		{Title: tr(c, "reports.list.col.model")}, {Title: tr(c, "common.engine"), Width: layout.engineW},
		{Title: tr(c, "reports.metrics.answer_pass"), Width: layout.passW},
		{Title: tr(c, "reports.list.col.throughput"), Width: layout.throughputW, Right: true},
		{Title: tr(c, "common.memory"), Width: layout.memoryW, Right: true},
		{Title: tr(c, "reports.list.col.actions"), Width: layout.actionsW, Right: true},
	})
}

func reportRatioBar(c *ui.Context, ratio float64, width, height float32, color ui.Color) {
	t, ratio := tokens(c), max(0, min(1, ratio))
	ui.Box(c).Width(width).Height(height).Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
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

func reportTruncatedTooltip(c *ui.Context, el ui.Element, displayedText, fullText string, fontSize float32, weight int) {
	design.TooltipIfTruncatedStyled(c, el, displayedText, fullText, design.TooltipStyleOptions{
		FontSize:   fontSize,
		FontWeight: weight,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func collapseExclusivityBadge(c *ui.Context, key, status string) {
	trimmed := strings.TrimSpace(status)
	if trimmed != core.ExclusivityExclusive && trimmed != core.ExclusivityExternal {
		return
	}
	ui.Box(c.Key(key)).Shrink(0).Transition(collapseTransition(c)).Children(func() {
		exclusivityBadge(c, trimmed)
	})
}

type reportRowMetaInfo struct {
	fullBundle, bundleLabel, runCountText, shortTS, fullTS string
}

func collectReportRowMetaInfo(c *ui.Context, report core.ReportSummary) reportRowMetaInfo {
	var info reportRowMetaInfo
	if len(report.RunSummaries) <= 1 {
		info.fullBundle = reportBundleLabel(report)
	} else {
		if shared, ok := reportSharedBundleLabel(report); ok {
			info.fullBundle = shared
		}
		info.runCountText = trf(c, "reports.list.run_count", "count", len(report.RunIds))
	}
	info.bundleLabel = shortReportBundleLabel(info.fullBundle)
	if report.ModifiedAt != nil {
		info.shortTS, info.fullTS = formatReportListTimestamp(*report.ModifiedAt)
	}
	return info
}

func renderReportMetaSourcePart(c *ui.Context, spec reportTableRowSpec) {
	t, maxNodeW := tokens(c), c.Theme().Rem(11)
	if !spec.isRemote {
		localEl := ui.Text(c, spec.sourceName).FontSize(t.Type.Caption).FontWeight(500).TextColor(t.Color.FgSecondary).
			MaxWidth(maxNodeW).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
		reportTruncatedTooltip(c, localEl, spec.sourceName, spec.sourceName, t.Type.Caption, 500)
		return
	}
	tipParts := []string{trf(c, "nodes.reports.remote", "node", spec.sourceName), tr(c, pick(spec.verifiedFromRaw, "nodes.reports.verified", "nodes.reports.unverified"))}
	if !spec.sourceOnline {
		tipParts = append(tipParts, tr(c, "nodes.reports.offline"))
	}
	nodeCluster := ui.Row(c).MinWidth(0).Shrink(1).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic)
	nodeCluster.Children(func() {
		dot := ui.Box(c).Size(6, 6).Radius(t.Radius.Full).Shrink(0)
		if spec.sourceOnline {
			dot.Background(t.Color.Success.Solid)
		} else {
			dot.Border(1.25, t.Color.FgTertiary)
		}
		ui.Text(c, spec.sourceName).FontSize(t.Type.Caption).FontWeight(500).TextColor(t.Color.FgSecondary).
			MaxWidth(maxNodeW).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
		iconFn := pick(spec.verifiedFromRaw, remixicon.CircleCheck, remixicon.Info)
		iconCol := pick(spec.verifiedFromRaw, semanticAccentColor(c, t.Color.Success), t.Color.FgTertiary)
		components.Icon(c, iconFn).Size(12, 12).Shrink(0).TextColor(iconCol).Role(ui.RoleNone)
	})
	studioTooltip(c, nodeCluster, strings.Join(tipParts, " · "))
}

func renderReportRowMetaLine(c *ui.Context, spec reportTableRowSpec) {
	t := tokens(c)
	meta := collectReportRowMetaInfo(c, spec.report)
	showExclusive := spec.exclusivity == core.ExclusivityExclusive
	if !spec.showSource && !showExclusive && meta.bundleLabel == "" && meta.runCountText == "" && meta.shortTS == "" {
		return
	}
	hWrapCenter(c, t.Space.Rel.Atomic, func() {
		hasPrev := false
		emitPart := func(fn func()) {
			if hasPrev {
				hCenter(c, t.Space.Rel.Atomic, func() {
					tertiaryCaption(c, "·").Shrink(0).SingleLine()
					fn()
				}).MinWidth(0)
			} else {
				fn()
			}
			hasPrev = true
		}
		if spec.showSource && spec.sourceName != "" {
			emitPart(func() { renderReportMetaSourcePart(c, spec) })
		}
		if showExclusive {
			emitPart(func() {
				ui.Text(c, tr(c, "reports.exclusivity.exclusive")).FontSize(t.Type.Caption).TextColor(semanticAccentColor(c, t.Color.Success)).Shrink(0).SingleLine()
			})
		}
		if meta.bundleLabel != "" {
			emitPart(func() {
				bundleEl := secondaryCaption(c, meta.bundleLabel).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
				reportTruncatedTooltip(c, bundleEl, meta.bundleLabel, meta.fullBundle, t.Type.Caption, 400)
			})
		}
		if meta.runCountText != "" {
			emitPart(func() { captionNum(c, meta.runCountText).Shrink(0).SingleLine() })
		}
		if meta.shortTS != "" {
			emitPart(func() {
				tsEl := mutedNum(c, meta.shortTS).Shrink(0).SingleLine()
				if meta.fullTS != "" && meta.fullTS != meta.shortTS {
					studioTooltip(c, tsEl, meta.fullTS)
				}
			})
		}
	}).FillWidth().MinWidth(0)
}
