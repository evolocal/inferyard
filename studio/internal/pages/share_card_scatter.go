package pages

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

type paretoPoint struct {
	entry        shareCardEntry
	speed, score float64
	pareto       bool
}

type paretoPlotBounds struct {
	xMax, yMin, yMax float64
}

type paretoPlotFrame struct {
	r            ui.Rect
	plotX, plotY float32
	plotW, plotH float32
	bounds       paretoPlotBounds
	placed       []ui.Rect
}

func computeParetoPoints(entries []shareCardEntry, metric string) []paretoPoint {
	pts := make([]paretoPoint, 0, len(entries))
	for _, e := range entries {
		pts = append(pts, paretoPoint{entry: e, speed: *e.speedForMetric(metric), score: *e.ScorePct})
	}
	for i := range pts {
		pts[i].pareto = !slices.ContainsFunc(pts, func(other paretoPoint) bool {
			return other.speed >= pts[i].speed && other.score >= pts[i].score && (other.speed > pts[i].speed || other.score > pts[i].score)
		})
	}
	return pts
}

func computeParetoBounds(pts []paretoPoint) paretoPlotBounds {
	minScore, maxScore, maxSpeed := pts[0].score, pts[0].score, pts[0].speed
	for _, pt := range pts[1:] {
		minScore, maxScore, maxSpeed = min(minScore, pt.score), max(maxScore, pt.score), max(maxSpeed, pt.speed)
	}
	yMin, yMax := math.Max(0, math.Floor((minScore-3)/2)*2), math.Min(100, math.Ceil((maxScore+3)/2)*2)
	if yMax-yMin < 10 {
		yMin = math.Max(0, yMax-10)
	}
	xMax, _ := niceAxisScale(maxSpeed, 10)
	return paretoPlotBounds{xMax: xMax, yMin: yMin, yMax: yMax}
}

func drawParetoScatterChart(pal shareCardPalette, entries []shareCardEntry, loc, metric string, portrait bool) {
	if len(entries) < 2 {
		return
	}
	pts := computeParetoPoints(entries, metric)
	ui.Box().Style(s.Width(s.Fill), s.Height(pick(portrait, float32(380), float32(430)))).Draw(func(p *ui.Painter, r ui.Rect) {
		paintParetoScatterChart(p, r, pal, pts, loc, metric)
	})
}

func paintParetoScatterChart(p *ui.Painter, r ui.Rect, pal shareCardPalette, pts []paretoPoint, loc, metric string) {
	const padL, padR, padT, padB float32 = 52, 32, 32, 48
	plotW, plotH := r.W-padL-padR, r.H-padT-padB
	if plotW <= 80 || plotH <= 80 {
		return
	}
	frame := &paretoPlotFrame{
		r: r, plotX: r.X + padL, plotY: r.Y + padT,
		plotW: plotW, plotH: plotH, bounds: computeParetoBounds(pts),
	}
	frame.drawGridAndAxes(p, pal, loc, metric)
	frame.reservePointCircles(pts)
	frame.drawFrontier(p, pal, pts, loc)
	frame.drawPointNodes(p, pal, pts)
	frame.drawPointLabels(p, pal, pts, loc)
}

func (f *paretoPlotFrame) sx(v float64) float32 {
	return f.plotX + float32(max(0, min(1, v/f.bounds.xMax)))*f.plotW
}

func (f *paretoPlotFrame) sy(v float64) float32 {
	return f.plotY + float32(max(0, min(1, (f.bounds.yMax-v)/(f.bounds.yMax-f.bounds.yMin))))*f.plotH
}

func (f *paretoPlotFrame) overlapArea(cand ui.Rect) float32 {
	var area float32
	for _, o := range f.placed {
		ox := min(cand.X+cand.W, o.X+o.W) - max(cand.X, o.X)
		oy := min(cand.Y+cand.H, o.Y+o.H) - max(cand.Y, o.Y)
		if ox > 0 && oy > 0 {
			area += ox * oy
		}
	}
	return area
}

func (f *paretoPlotFrame) inPlot(cand ui.Rect) bool {
	return cand.X >= f.plotX+4 && cand.X+cand.W <= f.r.X+f.r.W-4 && cand.Y >= f.plotY && cand.Y+cand.H <= f.plotY+f.plotH
}

func (f *paretoPlotFrame) reservePointCircles(pts []paretoPoint) {
	for _, pt := range pts {
		cx, cy := f.sx(pt.speed), f.sy(pt.score)
		rad := pick(pt.entry.Hero, float32(17), pick(pt.pareto, float32(15.5), float32(14)))
		f.placed = append(f.placed, ui.Rect{X: cx - rad - 4, Y: cy - rad - 4, W: rad*2 + 8, H: rad*2 + 8})
	}
}

func (f *paretoPlotFrame) drawGridAndAxes(p *ui.Painter, pal shareCardPalette, loc, metric string) {
	tickStyle := s.Of(s.FontSize(11), s.FontWeight(500), s.TextColor(pal.faint), s.FontFeatures("tnum"))
	for i := range 6 {
		v := f.bounds.yMin + (f.bounds.yMax-f.bounds.yMin)*float64(i)/5
		xv := f.bounds.xMax * float64(i) / 5
		y, x := f.sy(v), f.sx(xv)
		p.Line(f.plotX, y, f.plotX+f.plotW, y, 1, pal.grid)
		lblText := fmt.Sprintf("%.0f%%", v)
		lw, lh := measureCanvasText(p, lblText, tickStyle, 0)
		p.RichText(f.plotX-lw-8, y-lh/2, 0, ui.Span{Text: lblText, Style: tickStyle})
		p.StrokePath((&ui.Path{}).MoveTo(x, f.plotY).LineTo(x, f.plotY+f.plotH).Dash(0, 3, 4), 1, pal.grid)
		xlblText := formatAxisTick(xv)
		xlw, _ := measureCanvasText(p, xlblText, tickStyle, 0)
		p.RichText(x-xlw/2, f.plotY+f.plotH+8, 0, ui.Span{Text: xlblText, Style: tickStyle})
	}
	capStyle := s.Of(s.FontSize(11.5), s.FontWeight(600), s.TextColor(pal.muted))
	p.RichText(f.plotX+4, f.r.Y+4, 0, ui.Span{Text: l10n.T(loc, "share_card.axis.score"), Style: capStyle})
	xAxisCapText := l10n.Tf(loc, "share_card.axis.speed", "metric", l10n.T(loc, shareCardMetricKey(metric)))
	xw, _ := measureCanvasText(p, xAxisCapText, capStyle, 0)
	p.RichText(f.plotX+(f.plotW-xw)/2, f.r.Y+f.r.H-16, 0, ui.Span{Text: xAxisCapText, Style: capStyle})
}

func (f *paretoPlotFrame) drawFrontier(p *ui.Painter, pal shareCardPalette, pts []paretoPoint, loc string) {
	var frontier []paretoPoint
	for _, pt := range pts {
		if pt.pareto {
			frontier = append(frontier, pt)
		}
	}
	slices.SortFunc(frontier, func(a, b paretoPoint) int { return cmp.Compare(a.speed, b.speed) })
	if len(frontier) < 2 {
		return
	}
	linePath, areaPath := &ui.Path{}, &ui.Path{}
	for i, pt := range frontier {
		x, y := f.sx(pt.speed), f.sy(pt.score)
		if i == 0 {
			linePath.MoveTo(x, y)
			areaPath.MoveTo(x, y)
		} else {
			linePath.LineTo(x, y)
			areaPath.LineTo(x, y)
		}
	}
	areaPath.LineTo(f.sx(frontier[len(frontier)-1].speed), f.sy(f.bounds.yMin))
	areaPath.LineTo(f.sx(frontier[0].speed), f.sy(f.bounds.yMin))
	areaPath.Close()
	p.FillPathGradient(areaPath, ui.LinearGradient{From: pal.accent.Alpha(0.14), To: pal.accent.Alpha(0), Angle: 180})
	p.StrokePath(linePath.Dash(0, 6, 5), 2, pal.accent.Alpha(0.85))
	f.drawFrontierTag(p, pal, frontier, loc)
}

func (f *paretoPlotFrame) drawFrontierTag(p *ui.Painter, pal shareCardPalette, frontier []paretoPoint, loc string) {
	midA, midB := frontier[len(frontier)/2-1], frontier[len(frontier)/2]
	tagStyle := s.Of(s.FontSize(11), s.FontWeight(700), s.TextColor(pal.accent))
	tag := ui.Span{Text: l10n.T(loc, "share_card.frontier"), Style: tagStyle}
	tw, th := measureCanvasText(p, tag.Text, tagStyle, 0)
	baseTX := max(f.plotX+4, min(f.plotX+f.plotW-tw-4, (f.sx(midA.speed)+f.sx(midB.speed))/2-tw/2))
	baseTY := max(f.plotY+4, min(f.sy(midA.score), f.sy(midB.score))-24)
	tagRect := ui.Rect{X: baseTX, Y: baseTY, W: tw, H: th}
	for _, dy := range []float32{0, -16, 16, -32, 32} {
		cand := ui.Rect{X: baseTX, Y: max(f.plotY+4, min(f.plotY+f.plotH-th-4, baseTY+dy)), W: tw, H: th}
		if f.overlapArea(ui.Rect{X: cand.X - 4, Y: cand.Y - 4, W: cand.W + 8, H: cand.H + 8}) == 0 {
			tagRect = cand
			break
		}
	}
	f.placed = append(f.placed, ui.Rect{X: tagRect.X - 4, Y: tagRect.Y - 4, W: tagRect.W + 8, H: tagRect.H + 8})
	p.RichText(tagRect.X, tagRect.Y, 0, tag)
}

func (f *paretoPlotFrame) drawPointNodes(p *ui.Painter, pal shareCardPalette, pts []paretoPoint) {
	for _, pt := range pts {
		cx, cy := f.sx(pt.speed), f.sy(pt.score)
		rad := pick(pt.entry.Hero, float32(17), pick(pt.pareto, float32(15.5), float32(14)))
		ringCol := pick(pt.entry.Hero || pt.pareto, pal.accent, pal.faint)
		ringW := pick(pt.entry.Hero, float32(2.5), pick(pt.pareto, float32(1.8), float32(1.3)))
		circle := ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}
		p.Fill(circle, pal.logoBg, rad)
		p.Border(circle, ringCol, ringW, rad)
		iconSz := rad * 1.1
		drawShareCardBrandIcon(p, ui.Rect{X: cx - iconSz/2, Y: cy - iconSz/2, W: iconSz, H: iconSz}, pt.entry.BrandHint, s.Hex("#18181b"))
	}
}

func (f *paretoPlotFrame) drawPointLabels(p *ui.Painter, pal shareCardPalette, pts []paretoPoint, loc string) {
	maxLblW := min(float32(180), max(float32(120), f.plotW*0.46))
	for _, pt := range pts {
		f.drawSinglePointLabel(p, pal, pt, loc, maxLblW)
	}
}

func (f *paretoPlotFrame) drawSinglePointLabel(p *ui.Painter, pal shareCardPalette, pt paretoPoint, loc string, maxLblW float32) {
	cx, cy, rad := f.sx(pt.speed), f.sy(pt.score), pick(pt.entry.Hero, float32(18), float32(15))
	nameW := pick(pt.entry.Hero, 750, pick(pt.pareto, 700, 550))
	nameCol := pick(pt.entry.Hero || pt.pareto, pal.ink, pal.muted)
	subText := fmt.Sprintf("%.1f%% · %.1f\u00a0tok/s", pt.score, pt.speed)
	if pt.entry.PeakMemGiB != nil {
		subText += fmt.Sprintf(" · %.1f\u00a0GiB", *pt.entry.PeakMemGiB)
	}
	nameStyle := s.Of(s.FontSize(11.5), s.FontWeight(s.Weight(nameW)), s.TextColor(nameCol))
	subStyle := s.Of(s.FontSize(10), s.FontWeight(500), s.TextColor(pal.faint), s.FontFeatures("tnum"))
	nameSpan := ui.Span{Text: pt.entry.Name, Style: nameStyle}
	subSpan := ui.Span{Text: subText, Style: subStyle}
	nw, nh := measureCanvasText(p, nameSpan.Text, nameStyle, maxLblW)
	sw, sh := measureCanvasText(p, subSpan.Text, subStyle, maxLblW)
	chosen := f.choosePointLabelRect(cx, cy, rad, max(nw, sw), nh+sh+4)
	bgRect := ui.Rect{X: chosen.X - 4, Y: chosen.Y - 4, W: chosen.W + 8, H: chosen.H + 8}
	nearX, nearY := max(bgRect.X, min(cx, bgRect.X+bgRect.W)), max(bgRect.Y, min(cy, bgRect.Y+bgRect.H))
	dx, dy := nearX-cx, nearY-cy
	if dist := float32(math.Hypot(float64(dx), float64(dy))); dist > rad+12 {
		p.Line(cx+dx/dist*(rad+4), cy+dy/dist*(rad+4), nearX, nearY, 1, pal.faint.Alpha(0.65))
	}
	f.placed = append(f.placed, bgRect)
	p.Fill(bgRect, pal.bg.Alpha(0.86), 4)
	p.RichText(chosen.X, chosen.Y, maxLblW, nameSpan)
	p.RichText(chosen.X, chosen.Y+nh+4, maxLblW, subSpan)
}

func (f *paretoPlotFrame) choosePointLabelRect(cx, cy, rad, lw, lh float32) ui.Rect {
	var candidates []ui.Rect
	for _, step := range []float32{0, 16, 32} {
		g, v := rad+8+step, rad+8+step
		for _, off := range [][2]float32{
			{g, -lh / 2}, {-g - lw, -lh / 2}, {-lw / 2, -v - lh}, {-lw / 2, v},
			{g, -v - lh}, {-g - lw, -v - lh}, {g, v}, {-g - lw, v},
		} {
			candidates = append(candidates, ui.Rect{X: cx + off[0], Y: cy + off[1], W: lw, H: lh})
		}
	}
	chosen := ui.Rect{
		X: max(f.plotX+4, min(f.r.X+f.r.W-lw-4, cx+rad+8)),
		Y: max(f.plotY, min(f.plotY+f.plotH-lh, cy-lh/2)),
		W: lw, H: lh,
	}
	bestArea := float32(math.MaxFloat32)
	for _, cand := range candidates {
		if !f.inPlot(cand) {
			continue
		}
		area := f.overlapArea(ui.Rect{X: cand.X - 4, Y: cand.Y - 4, W: cand.W + 8, H: cand.H + 8})
		if area == 0 {
			return cand
		}
		if area < bestArea {
			chosen, bestArea = cand, area
		}
	}
	return chosen
}
