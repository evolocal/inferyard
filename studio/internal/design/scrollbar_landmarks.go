package design

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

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

func resolveLandmarks(raw []ScrollbarLandmark, scRect ui.Rect, scrollY, viewH, contentH, trackLen float32) []resolvedLandmark {
	if len(raw) == 0 || contentH <= viewH+0.5 || trackLen <= 2*ScrollbarEndInset {
		return nil
	}
	inner := trackLen - 2*ScrollbarEndInset
	out := make([]resolvedLandmark, 0, len(raw))
	activeIdx := -1
	activeLine := scrollY + viewH*0.30

	for _, lm := range raw {
		offY := lm.OffsetY
		if lm.Target.Valid() {
			if b := elementRect(lm.Target); b.H > 0 || b.W > 0 {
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

func measureSpan(p *ui.Painter, maxW float32, span ui.Span) (float32, float32) {
	layout := p.ShapeText(span.Text, span.Style, maxW)
	if layout == nil {
		return 0, 0
	}
	return layout.Width, layout.Height
}

func fitSpanHeight(p *ui.Painter, maxW, maxH float32, span ui.Span) (ui.Span, float32, float32) {
	w, h := measureSpan(p, maxW, span)
	if maxH <= 0 || h <= maxH+0.5 || span.Text == "" {
		return span, w, h
	}
	runes := []rune(span.Text)
	lo, hi := 1, len(runes)
	best := span
	best.Text = "…"
	bestW, bestH := measureSpan(p, maxW, best)
	for lo <= hi {
		mid := (lo + hi) / 2
		cand := span
		cand.Text = string(runes[:mid]) + "…"
		cw, ch := measureSpan(p, maxW, cand)
		if ch <= maxH+0.5 {
			best, bestW, bestH = cand, cw, ch
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return best, bestW, bestH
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
			Text: lm.Tag,
			Style: s.Of(s.FontSize(max(10, t.Type.ShellDetail)),
				s.FontWeight(600),
				s.TextColor(t.Color.Accent.Alpha(alpha))),
		}
		tagW, tagH = measureSpan(p, 112, tagSpan)
		pillW = tagW + 12
		pillH = max(float32(18), tagH+4)
	}

	titleAvailW := innerMaxW
	if pillW > 0 {
		titleAvailW = max(80, innerMaxW-pillW-8)
	}
	titleMaxH := t.Type.Caption * 3.4
	prevMaxH := t.Type.ShellDetail * 3.4

	titleSpan := ui.Span{
		Text: lm.Label,
		Style: s.Of(s.FontSize(t.Type.Caption),
			s.FontWeight(600),
			s.TextColor(t.Color.FgPrimary.Alpha(alpha))),
	}
	titleSpan, titleW, titleH := fitSpanHeight(p, titleAvailW, titleMaxH, titleSpan)

	var prevW, prevH float32
	var prevSpan ui.Span
	if lm.Preview != "" {
		prevSpan = ui.Span{
			Text: lm.Preview,
			Style: s.Of(s.FontSize(t.Type.ShellDetail),
				s.TextColor(t.Color.FgSecondary.Alpha(alpha))),
		}
		prevSpan, prevW, prevH = fitSpanHeight(p, innerMaxW, prevMaxH, prevSpan)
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
	// Fit and measure against final card width so rendered text never overflows its clip box.
	titleSpan, _, titleH = fitSpanHeight(p, titleBoxW, titleMaxH, titleSpan)
	titleH = max(pillH, titleH)
	if lm.Preview != "" {
		prevSpan, _, prevH = fitSpanHeight(p, cardW-padX*2, prevMaxH, prevSpan)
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

	p.Shadow(cardRect, t.Radius.Control, 0, 4, 14, 0, s.RGBA(0, 0, 0, 0.16*alpha))
	p.Fill(cardRect, bg, t.Radius.Control)
	p.Border(cardRect, border, 1, t.Radius.Control)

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

func thumbStartForLen(trackLen, thumbLen, offset, maxOff, endInset float32) float32 {
	inner := max(trackLen-2*endInset, 0)
	travel := max(inner-thumbLen, 0)
	frac := float32(0)
	if maxOff > 0 {
		frac = max(0, min(offset/maxOff, 1))
	}
	return endInset + travel*frac
}

func computeVisibilityAlpha(mode ScrollbarVisibilityMode, active bool, lastActivity, now time.Time, reduced bool) (alpha float32, animating bool) {
	if mode == ScrollbarModeAlways {
		return 1, false
	}
	if active {
		return 1, false
	}
	if lastActivity.IsZero() {
		return 0, false
	}
	elapsed := now.Sub(lastActivity)
	if elapsed < ScrollbarFadeDelay {
		return 1, false
	}
	if reduced {
		return 0, false
	}
	fadeElapsed := elapsed - ScrollbarFadeDelay
	if fadeElapsed >= ScrollbarFadeDuration {
		return 0, false
	}
	return 1 - float32(fadeElapsed)/float32(ScrollbarFadeDuration), true
}

func frameDeltaSeconds(st *overlayAxisState, now time.Time) float32 {
	if st.lastFrameTime.IsZero() {
		st.lastFrameTime = now
		return 0.016
	}
	dt := float32(now.Sub(st.lastFrameTime).Seconds())
	st.lastFrameTime = now
	if dt <= 0 {
		return 0.001
	}
	if dt > 0.1 {
		return 0.1
	}
	return dt
}

func stepToward(current, target, dt, rate float32, reduced bool) (float32, bool) {
	if reduced {
		return target, false
	}
	if absDiff(current, target) < 0.01 {
		return target, false
	}
	alpha := float32(1 - math.Exp(float64(-rate*dt)))
	next := current + (target-current)*alpha
	if absDiff(next, target) < 0.01 {
		return target, false
	}
	return next, true
}

func elementRect(el ui.Element) ui.Rect {
	if r := el.Bounds(); r.W > 0 && r.H > 0 {
		return r
	}
	return el.LayoutBounds()
}

func absDiff(a, b float32) float32 {
	if a > b {
		return a - b
	}
	return b - a
}

func overlayTokensForTheme(th *ui.Theme, accent string, highContrast bool) Tokens {
	colors := ColorTokensFor(th, accent, highContrast)
	space := SpaceTokensFor(th)
	radius, card, metric := SurfaceTokensFor(th)
	return Tokens{
		Color:     colors,
		Space:     space,
		Type:      TypeTokensFor(th),
		Control:   ControlTokensFor(th),
		Radius:    radius,
		Elevation: ElevationTokensFor(th.Dark),
		Card:      card,
		Metric:    metric,
		State:     StateColorsFor(colors),
	}
}
