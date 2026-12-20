package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

func (r *reportViewState) renderBatchOverviewCell(cols batchOverviewCols, facets reportBatchFacets, idx, col int) {
	t, run := design.TokensOf(), r.index.Runs[idx]
	switch col {
	case 0:
		hCenter(t.Space.Rel.Atomic, func() {
			ui.Box().Style(s.Width(6), s.Height(6), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(reportRunDotColor(run)))
			captionNum(fmt.Sprintf("#%d", idx+1)).Style(s.SingleLine(true))
		})
	case 1:
		renderBatchModelCell(run, idx == r.run, facets)
	case 2:
		renderBatchEngineCell(run, facets.multiContext)
	case cols.bundle:
		renderBatchBundleCell(run)
	case cols.quality:
		renderBatchQualityCell(run, facets.multiBundle && facets.hasOSOps && !facets.allOSOps)
	case cols.osWin:
		renderBatchOSOpsCell(osOpsBreakdownFromCategories(run.Dashboard.Categories).Items[0], run.Dashboard.Quality.Complete)
	case cols.osLin:
		renderBatchOSOpsCell(osOpsBreakdownFromCategories(run.Dashboard.Categories).Items[1], run.Dashboard.Quality.Complete)
	case cols.osMac:
		renderBatchOSOpsCell(osOpsBreakdownFromCategories(run.Dashboard.Categories).Items[2], run.Dashboard.Quality.Complete)
	case cols.speed:
		renderBatchSpeedCell(run, facets.allDecodeSpeed)
	case cols.latency:
		lat := reportScaled(run.Dashboard.Latency.P50, 1000, "s")
		ui.Text(lat).Style(s.FontFeatures("tnum"), s.TextColor(pick(lat == "—", t.Color.FgTertiary, t.Color.FgPrimary)), s.SingleLine(true))
	case cols.mem:
		mem := reportScaled(run.Dashboard.SampledPeakRSSBytes, 1<<30, "GiB")
		ui.Text(mem).Style(s.FontFeatures("tnum"), s.TextColor(pick(mem == "—", t.Color.FgTertiary, t.Color.FgPrimary)), s.SingleLine(true))
	}
}

func renderBatchModelCell(run core.ReportRun, active bool, facets reportBatchFacets) {
	t, baseModel := design.TokensOf(), reportModel(run)
	modelName := baseModel
	if facets.comboCounts[reportRunComboKey(run)] > 1 {
		if ts := shortRunIDTime(run.Source.RunID); ts != "" {
			modelName += " · " + ts
		}
	}
	hCenter(t.Space.Rel.Tight, func() {
		ui.Box().Style(s.Width(15), s.Height(15), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() { renderBrandModelIcon(baseModel, 14) })
		attrs := []s.Attr{s.FontFeatures("tnum"), s.Grow(1), s.MinWidth(0), s.SingleLine(true)}
		if active {
			attrs = append(attrs, s.FontWeight(s.Bold))
		}
		el := ui.Text(modelName).Style(attrs...).TruncateMiddle()
		design.TooltipIfTruncated(el, modelName, modelName, t.Type.Body, active)
	}).Style(s.Width(s.Fill), s.MinWidth(0))
}

func renderBatchEngineCell(run core.ReportRun, multiContext bool) {
	t, rawEng := design.TokensOf(), reportRunEngine(run)
	eng := cmp.Or(rawEng, core.ComputeBackendLabel(run.Profile.Engine.Backend))
	if run.ContextSize != nil && *run.ContextSize > 0 && multiContext {
		eng = strings.Join(appendNonEmpty(nil, eng, formatContextTokens(*run.ContextSize)), " · ")
	}
	colFg, hasEng := pick(eng == "", t.Color.FgTertiary, t.Color.FgSecondary), eng != ""
	eng = cmp.Or(eng, "—")
	renderText := func() {
		engEl := ui.Text(eng).Style(s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(colFg), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
		if hasEng {
			design.TooltipIfTruncated(engEl, eng, eng, t.Type.Caption, false)
		}
	}
	if rawEng != "" {
		hCenter(t.Space.Rel.Atomic, func() {
			renderBrandEngineIcon(rawEng, 13, colFg)
			renderText()
		}).Style(s.Width(s.Fill), s.MinWidth(0))
		return
	}
	renderText()
}

func renderBatchBundleCell(run core.ReportRun) {
	t, b := design.TokensOf(), reportText(run.Facets.BundleLabel)
	bEl := ui.Text(b).Style(s.FontSize(t.Type.Caption), s.TextColor(pick(b == "—", t.Color.FgTertiary, t.Color.FgSecondary)), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
	if b != "—" {
		design.TooltipIfTruncated(bEl, b, b, t.Type.Caption, false)
	}
}

func renderBatchQualityCell(run core.ReportRun, showInlineOSOps bool) {
	t, q := design.TokensOf(), run.Dashboard.Quality
	if q.Numerator == nil || q.Denominator == nil || *q.Denominator <= 0 {
		ui.Text("—").Style(s.TextColor(t.Color.FgTertiary), s.SingleLine(true))
		return
	}
	ratio := float64(*q.Numerator) / float64(*q.Denominator)
	barColor := pick(!q.Complete, t.Color.Active.Solid, pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid))
	hCenter(t.Space.Rel.Tight, func() {
		ui.Text(reportRunScoreSummaryFor(run)).Style(s.FontFeatures("tnum"), s.NoShrink(true), s.SingleLine(true))
		if showInlineOSOps {
			if inline := formatOSOpsInlineText(osOpsBreakdownFromCategories(run.Dashboard.Categories)); inline != "" {
				el := captionNum(inline).Style(s.MinWidth(0), s.Shrink(1), s.SingleLine(true)).TruncateMiddle()
				design.TooltipIfTruncated(el, inline, inline, t.Type.Caption, false)
				return
			}
		}
		reportRatioBar(ratio, 34, 4, barColor)
	}).Style(s.Width(s.Fill), s.MinWidth(0), s.Justify(s.End))
}

func renderBatchOSOpsCell(item osOpsScoreItem, complete bool) {
	t := design.TokensOf()
	val := formatBatchOSOpsCell(item, complete)
	ui.Text(val).Style(
		s.FontFeatures("tnum"),
		s.TextColor(pick(!item.HasValue || val == "—", t.Color.FgTertiary, t.Color.FgPrimary)),
		s.SingleLine(true),
	)
}

func renderBatchSpeedCell(run core.ReportRun, allDecode bool) {
	speed := reportRunSpeedValue(run, allDecode)
	if speed == nil {
		ui.Text("—").Style(s.TextColor(design.TokensOf().Color.FgTertiary), s.SingleLine(true))
		return
	}
	ui.Text(reportDecimal(*speed)).Style(s.FontFeatures("tnum"), s.SingleLine(true))
}
