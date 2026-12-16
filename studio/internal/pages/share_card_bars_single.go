package pages

import (
	"fmt"
	"math"
	"slices"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

type shareCardKPIItem struct {
	label, value, unit, sub string
	accent                  bool
}

func buildShareCardReportKPIs(entry shareCardEntry, loc string) []shareCardKPIItem {
	scoreVal, scoreUnit, scoreSub := "—", "", ""
	hasScoreCounts := entry.Passed != nil && entry.Total != nil && *entry.Total > 0
	if entry.ScorePct != nil {
		scoreVal, scoreUnit = fmt.Sprintf("%.1f", *entry.ScorePct), "%"
		if hasScoreCounts {
			scoreSub = l10n.Tf(loc, "share_card.kpi.passed_of", "passed", *entry.Passed, "total", *entry.Total)
		}
	} else if hasScoreCounts {
		scoreVal = fmt.Sprintf("%d/%d", *entry.Passed, *entry.Total)
	}
	sp, metric := entry.primarySpeed()
	speedLabel, speedSub := l10n.T(loc, pick(metric == "decode", "common.metric.decode_speed", "common.metric.output_throughput")), ""
	if metric == "decode" && entry.OutputTPS != nil {
		speedSub = l10n.Tf(loc, "share_card.kpi.output_sub", "value", fmt.Sprintf("%.1f", *entry.OutputTPS))
	}
	var memSub, latSub string
	if entry.MinAvailGiB != nil {
		memSub = l10n.Tf(loc, "share_card.kpi.min_avail_sub", "value", fmt.Sprintf("%.1f", *entry.MinAvailGiB))
	}
	if entry.LatencyP95Sec != nil {
		latSub = fmt.Sprintf("P95 %.2f s", *entry.LatencyP95Sec)
	} else if entry.CompletionNum != nil && entry.CompletionDen != nil {
		latSub = l10n.Tf(loc, "share_card.kpi.completed_sub", "done", *entry.CompletionNum, "total", *entry.CompletionDen)
	}
	return []shareCardKPIItem{
		{label: l10n.T(loc, "common.metric.score"), value: scoreVal, unit: scoreUnit, sub: scoreSub, accent: true},
		{label: speedLabel, value: fmtShareFloat(sp, "%.1f"), unit: "tok/s", sub: speedSub},
		{label: l10n.T(loc, "common.metric.process_memory"), value: fmtShareFloat(entry.PeakMemGiB, "%.2f"), unit: "GiB", sub: memSub},
		{label: l10n.T(loc, "common.metric.median_latency"), value: fmtShareFloat(entry.LatencyP50Sec, "%.2f"), unit: "s", sub: latSub},
	}
}

func buildShareCardSingleKPIs(spec shareCardSpec, entry shareCardEntry, loc string) []shareCardKPIItem {
	if !spec.IsSpeedCard {
		return buildShareCardReportKPIs(entry, loc)
	}
	return []shareCardKPIItem{
		{label: l10n.T(loc, "share_card.metric.prefill_speed"), value: fmtShareFloat(entry.PrefillTPS, "%.1f"), unit: "tok/s", sub: l10n.T(loc, "share_card.unit.median"), accent: true},
		{label: l10n.T(loc, "common.metric.decode_speed"), value: fmtShareFloat(entry.DecodeTPS, "%.1f"), unit: "tok/s", sub: l10n.T(loc, "share_card.unit.median")},
		{label: l10n.T(loc, "common.metric.input_time"), value: fmtShareFloat(entry.LatencyP50Sec, "%.2f"), unit: "s", sub: shareCardContextLabel(entry.ContextSize)},
	}
}

func renderShareCardKPIGrid(c *ui.Context, pal shareCardPalette, kpis []shareCardKPIItem, portrait bool) {
	t := tokens(c)
	cols, valSize := pick(portrait && len(kpis) == 4, 2, len(kpis)), pick(portrait, float32(27), float32(34))
	if portrait && cols == 3 {
		valSize = 23
	}
	vStack(c, 0, func() {
		ui.Box(c).FillWidth().Height(1).Background(pal.rule)
		ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Rel.Section).Padding(t.Space.Inset.Surface, 0).Children(func() {
			for _, k := range kpis {
				ui.Column(c).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
					ui.Text(c, k.label).FontSize(13).FontWeight(500).TextColor(pal.muted).SingleLine()
					ui.Row(c).AlignItems(ui.End).Gap(t.Space.Rel.Atomic).Children(func() {
						vc := pick(k.value == "—", pal.faint, pick(k.accent, pal.accent, pal.ink))
						ui.Text(c, k.value).FontWeight(800).FontSize(valSize).FontFeatures("tnum").TextColor(vc).SingleLine()
						if k.unit != "" && k.value != "—" {
							ui.Text(c, k.unit).FontWeight(600).FontSize(13).TextColor(pal.muted).Padding(0, 0, t.Space.Inset.ControlY, 0).Shrink(0).SingleLine()
						}
					})
					if k.sub != "" {
						ui.Text(c, k.sub).FontSize(12).FontFeatures("tnum").TextColor(pal.muted).SingleLine()
					}
				})
			}
		})
		ui.Box(c).FillWidth().Height(1).Background(pal.rule)
	})
}

func renderShareCardSpeedSamples(c *ui.Context, pal shareCardPalette, entry shareCardEntry, loc string, portrait bool) {
	t := tokens(c)
	bars, maxV := make([]singleBarItem, 0, len(entry.SpeedSamples)), 0.0
	useDecode := slices.ContainsFunc(entry.SpeedSamples, func(s shareCardSpeedSample) bool { return s.Decode != nil })
	for _, smp := range entry.SpeedSamples {
		if value := pick(useDecode, smp.Decode, smp.Prefill); value != nil {
			maxV = max(maxV, *value)
			bars = append(bars, singleBarItem{Label: smp.Label, Value: *value, HasValue: true})
		} else {
			bars = append(bars, singleBarItem{Label: smp.Label})
		}
	}
	ceil, ticks := niceAxisScale(maxV, 10)
	vStack(c, t.Space.Rel.Tight, func() {
		metric := l10n.T(loc, pick(useDecode, "common.metric.decode_speed", "share_card.metric.prefill_speed"))
		balancedText(c, l10n.Tf(loc, "share_card.section.speed_samples", "metric", metric)).FontWeight(700).FontSize(14).TextColor(pal.ink)
		drawSingleVerticalBars(c, singleVerticalBarsSpec{
			pal: pal, bars: bars, maxVal: ceil, ticks: append(ticks, 0),
			loc: loc, portrait: portrait,
		})
	})
}

func renderShareCardCategories(c *ui.Context, pal shareCardPalette, entry shareCardEntry, loc string, portrait bool) {
	t := tokens(c)
	cats := entry.Categories
	total := cats[0].Total
	scale := float64(total)
	note := l10n.Tf(loc, "share_card.section.categories_max", "max", total)
	if slices.ContainsFunc(cats, func(cat shareCardCategory) bool { return cat.Total != total }) {
		scale, note = 100, l10n.T(loc, "share_card.unit.score_pct")
	}
	ticks := []float64{scale, scale * .75, scale * .5, scale * .25, 0}
	cols := min(len(cats), pick(portrait, 3, 6))
	height := pick(portrait, float32(118), float32(180))
	if !slices.ContainsFunc(cats, func(cat shareCardCategory) bool { return cat.Passed > 0 }) {
		height = 0
	}
	const axisWidth, labelHeight = 28, 28
	axisGap := t.Space.Rel.Tight
	vStack(c, t.Space.Rel.Section, func() {
		hRow(c, t.Space.Rel.Group, func() {
			ui.Text(c, l10n.T(loc, "share_card.section.categories")).FontWeight(700).FontSize(16).TextColor(pal.ink)
			ui.Text(c, note).FontSize(12).FontFeatures("tnum").TextColor(pal.muted)
		}).Justify(ui.SpaceBetween)
		for row := range slices.Chunk(cats, cols) {
			grid := ui.Grid(c).FillWidth().Columns(cols)
			if height > 0 {
				grid.Padding(0, 0, 0, axisWidth+axisGap).Draw(func(p *ui.Painter, r ui.Rect) {
					r.H = height + labelHeight
					drawShareCardYAxis(p, r, pal, ticks, scale, loc, 11, axisWidth, axisWidth, axisGap, labelHeight, 0)
				})
			}
			grid.Children(func() {
				for _, cat := range row {
					renderShareCardCategoryColumn(c, pal, cat, height, labelHeight)
				}
			})
		}
	})
}

func renderShareCardCategoryColumn(c *ui.Context, pal shareCardPalette, cat shareCardCategory, height, labelHeight float32) {
	if cat.Total <= 0 {
		return
	}
	t := tokens(c)
	ratio := min(1, float32(cat.Passed)/float32(cat.Total))
	ui.Column(c).MinWidth(0).Gap(t.Space.Rel.Tight).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Height(height + labelHeight).Gap(t.Space.Rel.Tight).AlignItems(ui.Center).Justify(ui.End).Children(func() {
			ui.Text(c, fmt.Sprintf("%d / %d", cat.Passed, cat.Total)).FontSize(14).FontWeight(650).FontFeatures("tnum").
				TextColor(pal.ink).Background(pal.bg).PaddingX(t.Space.Inset.ControlY).SingleLine()
			ui.Box(c).Width(72).Height(height * ratio).Draw(func(p *ui.Painter, r ui.Rect) {
				drawShareCardColumn(p, r, 6, pal.accent, pal.bg)
			})
		})
		balancedText(c, cat.Label).FontSize(13).FontWeight(550).TextColor(pal.muted).TextAlign(ui.Center).MaxLines(2).TruncateMiddle()
	})
}

func renderShareCardSingle(c *ui.Context, pal shareCardPalette, spec shareCardSpec, loc string, portrait bool) {
	if len(spec.Entries) == 0 {
		return
	}
	entry := spec.Entries[0]
	renderShareCardKPIGrid(c, pal, buildShareCardSingleKPIs(spec, entry, loc), portrait)
	if spec.IsSpeedCard && len(entry.SpeedSamples) > 0 {
		renderShareCardSpeedSamples(c, pal, entry, loc, portrait)
		return
	}
	if len(entry.Categories) == 0 {
		return
	}
	renderShareCardCategories(c, pal, entry, loc, portrait)
}

type singleVerticalBarsSpec struct {
	pal      shareCardPalette
	bars     []singleBarItem
	maxVal   float64
	ticks    []float64
	loc      string
	portrait bool
}

type singleBarLayout struct {
	plotX, plotW, barAreaH, baseY float32
	slotW, barW                   float32
	labelStep                     int
}

func drawSingleVerticalBars(c *ui.Context, spec singleVerticalBarsSpec) {
	if len(spec.bars) == 0 || spec.maxVal <= 0 {
		return
	}
	ui.Box(c).FillWidth().Height(pick(spec.portrait, float32(204), float32(246)) + 28).Draw(func(p *ui.Painter, r ui.Rect) {
		paintSingleVerticalBars(p, r, spec)
	})
}

func computeSingleBarLayout(p *ui.Painter, r ui.Rect, spec singleVerticalBarsSpec) (singleBarLayout, bool) {
	if r.W <= 84 || r.H <= 94 {
		return singleBarLayout{}, false
	}
	plotX, plotW, barAreaH, baseY := drawShareCardYAxis(p, r, spec.pal, spec.ticks, spec.maxVal, spec.loc, 11, 32, 60, 8, 28, 28)
	if plotW <= 40 || barAreaH <= 40 {
		return singleBarLayout{}, false
	}
	slotW := plotW / float32(len(spec.bars))
	barW := min(float32(76), max(float32(6), slotW*0.68))
	if len(spec.bars) <= 12 && slotW > 18 {
		barW = min(float32(76), max(float32(12), slotW*0.58))
	}
	if barW > slotW-2 {
		barW = max(float32(4), slotW-2)
	}
	minTickW := pick(spec.portrait, float32(36), float32(44))
	labelStep := 1
	for len(spec.bars) > 12 && float32(labelStep)*slotW < minTickW && labelStep < len(spec.bars) {
		labelStep++
	}
	return singleBarLayout{
		plotX: plotX, plotW: plotW, barAreaH: barAreaH, baseY: baseY,
		slotW: slotW, barW: barW, labelStep: labelStep,
	}, true
}

func paintSingleVerticalBars(p *ui.Painter, r ui.Rect, spec singleVerticalBarsSpec) {
	lay, ok := computeSingleBarLayout(p, r, spec)
	if !ok {
		return
	}
	p.Line(lay.plotX, lay.baseY, lay.plotX+lay.plotW, lay.baseY, 1, spec.pal.rule)
	lastValRight := lay.plotX - 100
	for i := range spec.bars {
		paintSingleBarTick(p, lay, spec, i)
		paintSingleBarItem(p, lay, spec, i, &lastValRight)
	}
}

func paintSingleBarTick(p *ui.Painter, lay singleBarLayout, spec singleVerticalBarsSpec, idx int) {
	n := len(spec.bars)
	showTick := lay.labelStep == 1 || idx%lay.labelStep == 0 || (idx == n-1 && (n-1)%lay.labelStep >= max(1, lay.labelStep/2))
	if !showTick {
		return
	}
	item := spec.bars[idx]
	cx := lay.plotX + (float32(idx)+0.5)*lay.slotW
	lblSpan := ui.Span{Text: item.Label, Size: pick(spec.portrait, float32(10.5), float32(11.5)), Weight: 600, Color: spec.pal.muted, Lang: spec.loc}
	if hasDigit(item.Label) {
		lblSpan.Features = "tnum"
	}
	fitSpan, lw := fitCanvasMiddleLine(p, lblSpan, max(16, lay.slotW*float32(lay.labelStep)-4))
	lx := max(lay.plotX, min(lay.plotX+lay.plotW-lw, cx-lw/2))
	p.RichText(lx, lay.baseY+8, 0, fitSpan)
}

func paintSingleBarItem(p *ui.Painter, lay singleBarLayout, spec singleVerticalBarsSpec, idx int, lastValRight *float32) {
	item := spec.bars[idx]
	cx := lay.plotX + (float32(idx)+0.5)*lay.slotW
	if !item.HasValue {
		if lay.labelStep == 1 || idx%lay.labelStep == 0 {
			dash := ui.Span{Text: "—", Size: 12, Weight: 500, Color: spec.pal.faint}
			dw, dh := p.MeasureText(0, dash)
			p.RichText(cx-dw/2, lay.baseY-dh-4, 0, dash)
		}
		return
	}
	valText := fmt.Sprintf("%.1f", item.Value)
	valSpan := ui.Span{Text: valText, Size: pick(spec.portrait, float32(11.5), float32(13)), Weight: 750, Color: spec.pal.ink, Features: "tnum"}
	valSpan, vw, vh := fitCanvasBarValue(p, valSpan, item.Value, max(14, lay.slotW-2))
	vx := max(lay.plotX, min(lay.plotX+lay.plotW-vw, cx-vw/2))
	if item.Value <= 0 {
		if vx >= *lastValRight+4 {
			p.RichText(vx, lay.baseY-vh-4, 0, valSpan)
			*lastValRight = vx + vw
		}
		return
	}
	hPx := max(float32(1), float32(math.Round(max(0, min(1, item.Value/spec.maxVal))*float64(lay.barAreaH))))
	barRect := ui.Rect{X: cx - lay.barW/2, Y: lay.baseY - hPx, W: lay.barW, H: hPx}
	drawShareCardColumn(p, barRect, 6, spec.pal.accent, spec.pal.bg)
	if vx >= *lastValRight+4 {
		p.RichText(vx, barRect.Y-vh-4, 0, valSpan)
		*lastValRight = vx + vw
	}
}
