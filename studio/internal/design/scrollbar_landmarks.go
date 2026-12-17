package design

import "github.com/egoist/mygo/ui"

const (
	landmarkStripWidth    float32 = 44
	landmarkRightEdgeDist float32 = 14
	landmarkRestWidth     float32 = 8
	landmarkTickHeight    float32 = 3
)

type resolvedLandmark struct {
	Label   string
	Preview string
	Tag     string
	OffsetY float32
	TickY   float32 // local Y within the vertical scrollbar track
	Active  bool
}

func resolveLandmarks(c *ui.Context, raw []ScrollbarLandmark, scRect ui.Rect, scrollY, viewH, contentH, trackLen float32) []resolvedLandmark {
	if len(raw) == 0 || contentH <= viewH+0.5 || trackLen <= 2*ScrollbarEndInset {
		return nil
	}
	inner := trackLen - 2*ScrollbarEndInset
	out := make([]resolvedLandmark, 0, len(raw))
	activeIdx := -1
	activeLine := scrollY + viewH*0.30

	for _, lm := range raw {
		offY := lm.OffsetY
		if lm.Handle != nil {
			if b := lm.Handle.Bounds(c); b.H > 0 || b.W > 0 {
				offY = max(0, (b.Y-scRect.Y)+scrollY)
			}
		}
		frac := max(0, min(offY/contentH, 1))
		tickY := ScrollbarEndInset + inner*frac
		if offY <= activeLine {
			activeIdx = len(out)
		}
		out = append(out, resolvedLandmark{
			Label:   lm.Label,
			Preview: lm.Preview,
			Tag:     lm.Tag,
			OffsetY: offY,
			TickY:   tickY,
		})
	}
	if activeIdx >= 0 && activeIdx < len(out) {
		out[activeIdx].Active = true
	}
	return out
}

func findHoveredLandmark(landmarks []resolvedLandmark, pointerY float32) int {
	bestIdx := -1
	bestDist := float32(18)
	for i, lm := range landmarks {
		d := absDiff(pointerY, lm.TickY)
		if d < bestDist {
			bestDist = d
			bestIdx = i
		}
	}
	return bestIdx
}

func paintOverlayLandmarks(p *ui.Painter, r ui.Rect, sp overlayPaintSpec) {
	alpha := sp.landmarkAlpha
	rightEdge := r.X + r.W - landmarkRightEdgeDist

	for i, lm := range sp.landmarks {
		w := landmarkRestWidth
		if sp.pointerTracked {
			w = ComputeLandmarkDockWidth(sp.pointerLocalY, lm.TickY)
		}
		tickAlpha := float32(0.22) * alpha
		if lm.Active || i == sp.hoveredLandmark {
			tickAlpha = float32(0.55) * alpha
		}
		if sp.highContrast {
			tickAlpha = min(1, tickAlpha*1.4)
		}
		tickColor := sp.tokens.Color.FgPrimary.Alpha(tickAlpha)
		tickRect := ui.Rect{
			X: rightEdge - w,
			Y: r.Y + lm.TickY - landmarkTickHeight/2,
			W: w,
			H: landmarkTickHeight,
		}
		p.Fill(tickRect, tickColor, landmarkTickHeight/2)
	}

	if sp.hoveredLandmark >= 0 && sp.hoveredLandmark < len(sp.landmarks) {
		paintLandmarkHoverCard(p, r, sp, sp.landmarks[sp.hoveredLandmark])
	}
}

func paintLandmarkHoverCard(p *ui.Painter, r ui.Rect, sp overlayPaintSpec, lm resolvedLandmark) {
	alpha := sp.landmarkAlpha
	t := sp.tokens
	const (
		cardMaxW float32 = 300
		padX     float32 = 14
		padY     float32 = 10
		gap      float32 = 5
	)
	innerMaxW := cardMaxW - padX*2

	var tagW, tagH, pillW, pillH float32
	var tagSpan ui.Span
	if lm.Tag != "" {
		tagSpan = ui.Span{
			Text:   lm.Tag,
			Size:   max(10, t.Type.ShellDetail),
			Weight: 600,
			Color:  t.Color.Accent.Alpha(alpha),
		}
		tagW, tagH = p.MeasureText(112, tagSpan)
		pillW = tagW + 12
		pillH = max(float32(18), tagH+4)
	}

	titleAvailW := innerMaxW
	if pillW > 0 {
		titleAvailW = max(80, innerMaxW-pillW-8)
	}
	titleSpan := ui.Span{
		Text:   lm.Label,
		Size:   t.Type.Caption,
		Weight: 600,
		Color:  t.Color.FgPrimary.Alpha(alpha),
	}
	titleW, titleH := p.MeasureText(titleAvailW, titleSpan)
	titleH = min(titleH, t.Type.Caption*3.2)

	var prevW, prevH float32
	var prevSpan ui.Span
	if lm.Preview != "" {
		prevSpan = ui.Span{
			Text:  lm.Preview,
			Size:  t.Type.ShellDetail,
			Color: t.Color.FgSecondary.Alpha(alpha),
		}
		prevW, prevH = p.MeasureText(innerMaxW, prevSpan)
		prevH = min(prevH, t.Type.ShellDetail*3.2)
	}

	headW := titleW
	if pillW > 0 {
		headW += pillW + 8
	}
	cardW := max(float32(132), min(cardMaxW, max(headW, prevW)+padX*2))
	titleBoxW := cardW - padX*2
	if pillW > 0 {
		titleBoxW = max(80, titleBoxW-pillW-8)
	}
	// Re-measure title height against final card width so multi-line titles never clip.
	_, titleH = p.MeasureText(titleBoxW, titleSpan)
	titleH = max(pillH, min(titleH, t.Type.Caption*3.2))
	if prevH > 0 {
		_, prevH = p.MeasureText(cardW-padX*2, prevSpan)
		prevH = min(prevH, t.Type.ShellDetail*3.2)
	}

	cardH := padY*2 + titleH
	if prevH > 0 {
		cardH += gap + prevH
	}

	cardX := r.X + r.W - landmarkRightEdgeDist - 32 - cardW
	cardY := max(r.Y+8, min(r.Y+r.H-cardH-8, r.Y+lm.TickY-cardH/2))
	cardRect := ui.Rect{X: cardX, Y: cardY, W: cardW, H: cardH}

	bg := t.Color.Elevated
	bg.A = uint8(float32(bg.A) * alpha)
	border := t.Color.BorderDefault
	border.A = uint8(float32(border.A) * alpha)

	p.Shadow(cardRect, t.Radius.Control, 0, 4, 14, 0, ui.RGBA(0, 0, 0, 0.16*alpha))
	p.Fill(cardRect, bg, t.Radius.Control)
	p.Stroke(cardRect, border, t.Radius.Control, 1)

	if pillW > 0 {
		pillX := cardX + cardW - padX - pillW
		pillY := cardY + padY
		pillBg := t.Color.AccentSubtleBg
		pillBg.A = uint8(float32(pillBg.A) * alpha)
		p.Fill(ui.Rect{X: pillX, Y: pillY, W: pillW, H: pillH}, pillBg, pillH/2)
		p.RichText(pillX+6, pillY+(pillH-tagH)/2, tagW+2, tagSpan)
	}
	p.Clip(ui.Rect{X: cardX + padX, Y: cardY + padY, W: titleBoxW, H: titleH + 2}, 0, func() {
		p.RichText(cardX+padX, cardY+padY, titleBoxW, titleSpan)
	})
	if prevH > 0 {
		p.Clip(ui.Rect{X: cardX + padX, Y: cardY + padY + titleH + gap, W: cardW - padX*2, H: prevH + 2}, 0, func() {
			p.RichText(cardX+padX, cardY+padY+titleH+gap, cardW-padX*2, prevSpan)
		})
	}
}
