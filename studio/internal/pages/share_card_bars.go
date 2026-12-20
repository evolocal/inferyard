package pages

import (
	"fmt"
	"math"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type qwenMetricPanel struct {
	Title, Subtitle string
	Max             float64
	Ticks           []float64
	Values          []*float64
	Format          func(float64) string
}

type singleBarItem struct {
	Label    string
	Value    float64
	HasValue bool
}

type shareCardLeaderboardRow struct {
	entry                       shareCardEntry
	ratio                       float32
	isLead                      bool
	color                       s.Color
	mainText, unitText, subText string
}

type leaderboardScaleConfig struct {
	useSpeed bool
	maxVal   float64
}

func leaderboardRowSubText(entry shareCardEntry, useSpeed bool) string {
	var subParts []string
	if useSpeed && entry.Passed != nil && entry.Total != nil && *entry.Total > 0 {
		subParts = append(subParts, fmt.Sprintf("%d/%d", *entry.Passed, *entry.Total))
	} else if useSpeed && entry.ScorePct != nil {
		subParts = append(subParts, fmt.Sprintf("%.1f%%", *entry.ScorePct))
	}
	if entry.PeakMemGiB != nil {
		subParts = append(subParts, fmt.Sprintf("%.1f GiB", *entry.PeakMemGiB))
	}
	return strings.Join(subParts, " · ")
}

func buildShareCardLeaderboardRow(pal shareCardPalette, entry shareCardEntry, idx int, v *float64, cfg leaderboardScaleConfig) shareCardLeaderboardRow {
	var ratio float32
	if v != nil && *v > 0 && cfg.maxVal > 0 {
		ratio = float32(min(1, *v/cfg.maxVal))
	}
	isLead := idx == 0
	mainText, unitText := "—", ""
	if v != nil {
		mainText, unitText = pick(cfg.useSpeed, fmt.Sprintf("%.1f", *v), fmt.Sprintf("%.1f%%", *v)), pick(cfg.useSpeed, "tok/s", "")
	}
	return shareCardLeaderboardRow{
		entry: entry, ratio: ratio, isLead: isLead,
		color:    pick(isLead, pal.accent, pal.muted.Mix(pal.bg, .22)),
		mainText: mainText, unitText: unitText, subText: leaderboardRowSubText(entry, cfg.useSpeed),
	}
}

func measureCanvasText(p *ui.Painter, text string, st s.Attr, maxW float32) (float32, float32) {
	if l := p.ShapeText(text, st, maxW); l != nil {
		return l.Width, l.Height
	}
	return 0, 0
}

func prepareShareCardLeaderboardRows(pal shareCardPalette, entries []shareCardEntry, useSpeed bool, valueOf func(shareCardEntry) *float64, maxVal float64) (rows []shareCardLeaderboardRow, numColW, mainSize, subSize float32) {
	c := ui.Current()
	rows = make([]shareCardLeaderboardRow, len(entries))
	mainSamples, subSamples := make([]string, 0, len(entries)), make([]string, 0, len(entries))
	var maxMainW, maxSubW, unitPad float32
	if useSpeed {
		uw := c.ShapeText("tok/s", s.Of(s.FontSize(11.5), s.FontWeight(550)), 0).Width
		unitPad = uw + 4
	}
	cfg := leaderboardScaleConfig{useSpeed: useSpeed, maxVal: maxVal}
	for i, entry := range entries {
		row := buildShareCardLeaderboardRow(pal, entry, i, valueOf(entry), cfg)
		mw := c.ShapeText(row.mainText, s.Of(s.FontSize(16), s.FontWeight(750), s.FontFeatures("tnum")), 0).Width
		maxMainW = max(maxMainW, mw+pick(row.unitText != "", unitPad, 0))
		if row.subText != "" {
			sw := c.ShapeText(row.subText, s.Of(s.FontSize(11), s.FontFeatures("tnum")), 0).Width
			maxSubW, subSamples = max(maxSubW, sw), append(subSamples, row.subText)
		}
		mainSamples = append(mainSamples, row.mainText)
		rows[i] = row
	}
	numColW = max(float32(132), min(float32(216), max(maxMainW, maxSubW)+6))
	mainSize = fitMetricScale(mainSamples, 16, 750, max(60, numColW-unitPad))
	subSize = fitMetricScale(subSamples, 11, 400, numColW)
	return rows, numColW, mainSize, subSize
}

func topRoundedBarPath(r ui.Rect, radius float32) *ui.Path {
	rad := max(float32(0), min(radius, r.W/2, r.H))
	x0, y0, x1, y1 := r.X, r.Y, r.X+r.W, r.Y+r.H
	p := &ui.Path{}
	p.MoveTo(x0, y1)
	p.LineTo(x0, y0+rad)
	if rad > 0 {
		p.QuadTo(x0, y0, x0+rad, y0)
	}
	p.LineTo(x1-rad, y0)
	if rad > 0 {
		p.QuadTo(x1, y0, x1, y0+rad)
	}
	p.LineTo(x1, y1)
	p.Close()
	return p
}

func drawShareCardColumn(p *ui.Painter, r ui.Rect, radius float32, color, bg s.Color) {
	p.FillPathGradient(topRoundedBarPath(r, radius), ui.LinearGradient{
		From: color, To: color.Mix(bg, .4), Angle: 180, Oklab: true,
	})
}

func drawShareCardYAxis(p *ui.Painter, r ui.Rect, pal shareCardPalette, ticks []float64, maxVal float64, _ string, fontSize, minAxisW, maxAxisW, axisGap, topPad, botPad float32) (plotX, plotW, barAreaH, baseY float32) {
	axisW := minAxisW
	tickStyle := s.Of(s.FontSize(fontSize), s.FontWeight(500), s.TextColor(pal.faint), s.FontFeatures("tnum"))
	for _, tk := range ticks {
		if lw, _ := measureCanvasText(p, formatAxisTick(tk), tickStyle, 0); lw > axisW {
			axisW = min(maxAxisW, lw)
		}
	}
	plotX, plotW, barAreaH = r.X+axisW+axisGap, r.W-axisW-axisGap, r.H-topPad-botPad
	baseY = r.Y + topPad + barAreaH
	for _, tk := range ticks {
		y := baseY - float32(max(0, min(1, tk/maxVal)))*barAreaH
		p.Line(plotX, y, plotX+plotW, y, 1, pal.grid)
		txt := formatAxisTick(tk)
		lw, lh := measureCanvasText(p, txt, tickStyle, 0)
		p.RichText(r.X+axisW-lw, y-lh/2, 0, ui.Span{Text: txt, Style: tickStyle})
	}
	return plotX, plotW, barAreaH, baseY
}

func fitCanvasBarValue(p *ui.Painter, text string, rawVal float64, origSize float32, styleAt func(float32) s.Attr, maxW float32) (ui.Span, float32, float32) {
	baseSt := styleAt(origSize)
	w, h := measureCanvasText(p, text, baseSt, 0)
	if maxW <= 0 || w <= maxW {
		return ui.Span{Text: text, Style: baseSt}, w, h
	}
	scaledSt := styleAt(max(origSize*0.85, origSize*(maxW/w)))
	sw, sh := measureCanvasText(p, text, scaledSt, 0)
	if sw <= maxW {
		return ui.Span{Text: text, Style: scaledSt}, sw, sh
	}
	if math.Abs(rawVal) >= 1000 {
		compactText := design.CompactNumber(rawVal)
		cw, ch := measureCanvasText(p, compactText, baseSt, 0)
		if cw <= maxW {
			return ui.Span{Text: compactText, Style: baseSt}, cw, ch
		}
		compactSt := styleAt(max(origSize*0.85, origSize*(maxW/cw)))
		cw, ch = measureCanvasText(p, compactText, compactSt, 0)
		if cw < sw {
			return ui.Span{Text: compactText, Style: compactSt}, cw, ch
		}
	}
	return ui.Span{Text: text, Style: scaledSt}, sw, sh
}

type qwenMetricDrawSpec struct {
	pal                       shareCardPalette
	panel                     qwenMetricPanel
	entries                   []shareCardEntry
	loc                       string
	compact                   bool
	axisGap, barGap, barInset float32
}

type qwenBarGeom struct {
	plotX, plotW, barAreaH, baseY float32
	startX, barW, gap, maxValW    float32
}

func drawQwenMetricPanel(pal shareCardPalette, panel qwenMetricPanel, entries []shareCardEntry, loc string, compact bool) {
	t := design.TokensOf()
	spec := qwenMetricDrawSpec{
		pal: pal, panel: panel, entries: entries, loc: loc, compact: compact,
		axisGap: t.Space.Rel.Tight, barGap: pick(compact, t.Space.Rel.Tight, t.Space.Rel.Group), barInset: t.Space.Rel.Atomic,
	}
	vStack(t.Space.Rel.Atomic, func() {
		if !compact {
			ui.Text(panel.Title).Style(s.FontWeight(700), s.FontSize(15), s.TextColor(pal.ink), s.SingleLine(true)).TruncateMiddle()
			ui.Text(panel.Subtitle).Style(s.FontSize(12), s.TextColor(pal.muted), s.SingleLine(true)).TruncateMiddle()
		}
		ui.Box().Style(s.Width(s.Fill), s.Height(pick(compact, float32(116), float32(168)))).Draw(func(p *ui.Painter, r ui.Rect) {
			paintQwenMetricPanel(p, r, spec)
		})
		if compact {
			hCenter(t.Space.Rel.Atomic, func() {
				ui.Text(panel.Title).Style(s.FontWeight(600), s.FontSize(12), s.TextColor(pal.ink), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
				if panel.Subtitle != "" {
					ui.Text(panel.Subtitle).Style(s.FontSize(11.5), s.TextColor(pal.muted), s.NoShrink(true), s.SingleLine(true))
				}
			}).Style(s.Width(s.Fill), s.Justify(s.Center))
		}
	}).Style(s.MinWidth(0))
}

func paintQwenMetricPanel(p *ui.Painter, r ui.Rect, spec qwenMetricDrawSpec) {
	if r.W <= 36 || r.H <= 40 || len(spec.entries) == 0 || spec.panel.Max <= 0 {
		return
	}
	plotX, plotW, barAreaH, baseY := r.X, r.W, r.H-28, r.Y+r.H-spec.barInset
	if !spec.compact {
		plotX, plotW, barAreaH, baseY = drawShareCardYAxis(p, r, spec.pal, spec.panel.Ticks, spec.panel.Max, spec.loc, 11, 24, 56, spec.axisGap, 24, spec.barInset)
	}
	n, gap := len(spec.entries), spec.barGap
	slotW := (plotW - gap*float32(n-1)) / float32(n)
	barW := min(pick(spec.compact, float32(42), float32(78)), slotW)
	geom := qwenBarGeom{
		plotX: plotX, plotW: plotW, barAreaH: barAreaH, baseY: baseY,
		startX:  plotX + max(float32(0), (plotW-(barW*float32(n)+gap*float32(max(0, n-1))))/2),
		barW:    barW,
		gap:     gap,
		maxValW: max(float32(16), barW+gap-4),
	}
	for i := range spec.entries {
		paintQwenMetricBar(p, geom, spec, i)
	}
}

func paintQwenMetricBar(p *ui.Painter, geom qwenBarGeom, spec qwenMetricDrawSpec, idx int) {
	entry, bx := spec.entries[idx], geom.startX+float32(idx)*(geom.barW+geom.gap)
	var valPtr *float64
	if idx < len(spec.panel.Values) {
		valPtr = spec.panel.Values[idx]
	}
	if valPtr == nil {
		dashStyle := s.Of(s.FontSize(11.5), s.FontWeight(500), s.TextColor(spec.pal.faint))
		dw, dh := measureCanvasText(p, "—", dashStyle, 0)
		p.RichText(bx+(geom.barW-dw)/2, geom.baseY-dh-4, 0, ui.Span{Text: "—", Style: dashStyle})
		return
	}
	val := *valPtr
	baseSize := pick(spec.compact, float32(12), float32(13))
	weight := s.Weight(pick(entry.Hero, 700, 600))
	fg := pick(entry.Hero, spec.pal.ink, spec.pal.muted)
	valSpan, vw, vh := fitCanvasBarValue(p, spec.panel.Format(val), val, baseSize, func(sz float32) s.Attr {
		return s.Of(s.FontSize(sz), s.FontWeight(weight), s.TextColor(fg), s.FontFeatures("tnum"))
	}, geom.maxValW)
	vx := max(geom.plotX, min(geom.plotX+geom.plotW-vw, bx+(geom.barW-vw)/2))
	if val <= 0 {
		p.Line(bx, geom.baseY, bx+geom.barW, geom.baseY, 2, spec.pal.rule)
		p.RichText(vx, geom.baseY-vh-4, 0, valSpan)
		return
	}
	hPx := max(float32(1), float32(math.Round(max(0, min(1, val/spec.panel.Max))*float64(geom.barAreaH))))
	barRect := ui.Rect{X: bx, Y: geom.baseY - hPx, W: geom.barW, H: hPx}
	drawShareCardColumn(p, barRect, pick(spec.compact, float32(3), float32(5)), spec.pal.bars[idx], spec.pal.bg)
	if !spec.compact {
		drawShareCardBarLogo(p, barRect, entry.BrandHint, spec.pal)
	}
	p.RichText(vx, barRect.Y-vh-4, 0, valSpan)
}

func drawShareCardBarLogo(p *ui.Painter, bar ui.Rect, brand string, pal shareCardPalette) {
	const size, iconSize, inset = 20, 14, 4
	if bar.W < size+inset || bar.H < size+2*inset {
		return
	}
	box := ui.Rect{X: bar.X + (bar.W-size)/2, Y: bar.Y + inset, W: size, H: size}
	p.Fill(box, pal.logoBg, 5)
	off := float32(size-iconSize) / 2
	drawShareCardBrandIcon(p, ui.Rect{X: box.X + off, Y: box.Y + off, W: iconSize, H: iconSize}, brand, s.Hex("#18181b"))
}

type leaderboardRowLayout struct {
	numColW, mainSize, subSize float32
	portrait                   bool
}

func renderShareCardLeaderboard(pal shareCardPalette, spec shareCardSpec, metric string, portrait bool) {
	if len(spec.Entries) == 0 {
		return
	}
	entries := spec.Entries
	useSpeed := metric != "" && metric != "score"
	valueOf := func(e shareCardEntry) *float64 { return e.rankValue(metric) }
	maxVal := 0.0
	for _, e := range entries {
		if v := valueOf(e); v != nil {
			maxVal = max(maxVal, *v)
		}
	}
	if !useSpeed {
		maxVal = 100
	} else if maxVal <= 0 {
		maxVal = 1
	}

	rows, numColW, mainSize, subSize := prepareShareCardLeaderboardRows(pal, entries, useSpeed, valueOf, maxVal)
	lay := leaderboardRowLayout{numColW: numColW, mainSize: mainSize, subSize: subSize, portrait: portrait}
	for _, r := range rows {
		renderShareCardLeaderboardRow(pal, r, lay)
	}
}

func renderShareCardLeaderboardRow(pal shareCardPalette, r shareCardLeaderboardRow, lay leaderboardRowLayout) {
	t := design.TokensOf()
	identity := func() { renderLeaderboardRowIdentity(pal, r) }
	barBox := func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(20), s.Radius(5), s.Background(pal.soft)).Draw(func(p *ui.Painter, rect ui.Rect) {
			if r.ratio > 0 && rect.W > 0 {
				rect.W *= r.ratio
				p.FillGradient(rect, ui.LinearGradient{From: r.color.Mix(pal.bg, .46), To: r.color, Angle: 90, Oklab: true}, min(5, rect.W/2))
			}
		})
	}
	numCol := func() { renderLeaderboardRowNumbers(pal, r, lay) }
	if lay.portrait {
		vStack(t.Space.Rel.Tight, func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(t.Space.Rel.Group)).Children(func() {
				ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(identity)
				numCol()
			})
			barBox()
		})
		return
	}
	hCenter(t.Space.Rel.Section, func() {
		ui.Box().Style(s.Width(296), s.NoShrink(true), s.MinWidth(0)).Children(identity)
		ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(barBox)
		ui.Box().Style(s.Width(lay.numColW), s.NoShrink(true), s.Align(s.End)).Children(numCol)
	}).Style(s.Width(s.Fill))
}

func renderLeaderboardRowIdentity(pal shareCardPalette, r shareCardLeaderboardRow) {
	t := design.TokensOf()
	hCenter(t.Space.Rel.Group, func() {
		shareCardBrandBox(36, 8, 22, r.entry.BrandHint, pal)
		ui.Column().Style(s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			balancedText(r.entry.Name).Style(s.FontWeight(s.Weight(pick(r.isLead, 750, 650))), s.FontSize(15), s.TextColor(pal.ink), s.MaxLines(2)).TruncateMiddle()
			if r.entry.Subtitle != "" {
				ui.Text(r.entry.Subtitle).Style(s.FontSize(12), s.FontFeatures("tnum"), s.TextColor(pal.muted), s.MaxLines(2)).TruncateMiddle()
			}
		})
	}).Style(s.MinWidth(0))
}

func renderLeaderboardRowNumbers(pal shareCardPalette, r shareCardLeaderboardRow, lay leaderboardRowLayout) {
	t := design.TokensOf()
	ui.Column().Style(s.Align(s.End), s.Gap(t.Space.Rel.Atomic), s.NoShrink(true)).Children(func() {
		ui.Row().Style(s.Align(s.End), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			ui.Text(r.mainText).Style(s.FontWeight(750), s.FontSize(lay.mainSize), s.FontFeatures("tnum"), s.TextColor(pick(r.isLead, pal.accent, pal.ink)), s.SingleLine(true))
			if r.unitText != "" {
				ui.Text(r.unitText).Style(s.FontWeight(550), s.FontSize(11.5), s.TextColor(pal.muted), s.NoShrink(true), s.SingleLine(true))
			}
		})
		if r.subText != "" {
			ui.Text(r.subText).Style(s.FontSize(lay.subSize), s.FontFeatures("tnum"), s.TextColor(pal.muted), s.SingleLine(true))
		}
	})
}
