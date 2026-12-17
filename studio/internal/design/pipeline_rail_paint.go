package design

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	pipelineRailGap  float32 = 4
	pipelineRailBarH float32 = 12
)

func (r *pipelineRailRender) insetRingColor() s.Color {
	if r.dark {
		return s.RGBA(255, 255, 255, .12)
	}
	return s.RGBA(255, 255, 255, .18)
}

func (r *pipelineRailRender) sheenColor() s.Color {
	if r.dark {
		return r.activeScale.Solid.Mix(s.RGB(255, 255, 255), .20)
	}
	return r.activeScale.Solid.Mix(s.RGB(255, 255, 255), .26)
}

func (r *pipelineRailRender) paintRail(p *ui.Painter, rect ui.Rect) {
	if rect.W <= 0 || rect.H <= 0 || len(r.spec.Steps) == 0 {
		return
	}
	now := p.Now()
	alpha := r.stepAnimAlpha(now)
	val, stillMoving := r.advanceAnimState(alpha)
	targetPtrX := r.paintSegments(p, rect, now, val)

	lineY := rect.Y + rect.H - 1
	p.Fill(ui.Rect{X: rect.X, Y: lineY, W: rect.W, H: 1}, r.t.Color.BorderSubtle, 0)
	if targetPtrX >= 0 && r.paintPointer(p, rect, targetPtrX, alpha) {
		stillMoving = true
	}
	if stillMoving && !r.reduced {
		p.AnimationFrame()
	}
}

func (r *pipelineRailRender) stepAnimAlpha(now time.Time) float32 {
	dt := float32(0.016)
	if !r.anim.lastAt.IsZero() {
		if elapsed := float32(now.Sub(r.anim.lastAt).Seconds()); elapsed > 0 && elapsed < 0.2 {
			dt = elapsed
		}
	}
	r.anim.lastAt = now
	if r.reduced {
		return 1
	}
	return float32(1 - math.Exp(float64(-12*dt)))
}

func (r *pipelineRailRender) advanceAnimState(alpha float32) (float64, bool) {
	stillMoving := false
	val := r.spec.Progress.Value
	if math.IsNaN(val) || math.IsInf(val, 0) || val > 1 {
		val = -1
	}
	if !r.spec.Progress.Active {
		r.anim.fillValue = 0
		return val, stillMoving
	}
	if val >= 0 {
		targetFill := float32(val)
		diff := targetFill - r.anim.fillValue
		if float32(math.Abs(float64(diff))) > 0.002 {
			r.anim.fillValue += diff * alpha
			stillMoving = true
		} else {
			r.anim.fillValue = targetFill
		}
	}
	return val, stillMoving
}

func (r *pipelineRailRender) paintSegments(p *ui.Painter, rect ui.Rect, now time.Time, val float64) float32 {
	n := len(r.spec.Steps)
	barY := rect.Y + 1
	rad := pipelineRailBarH / 2
	totalW := float32(0)
	for i := range n {
		totalW += r.weightAt(i)
	}
	avail := max(0, rect.W-pipelineRailGap*float32(n-1))
	x := rect.X
	targetPtrX := float32(-1)
	for i := range n {
		segW := avail * (r.weightAt(i) / totalW)
		seg := ui.Rect{X: x, Y: barY, W: max(6, segW), H: pipelineRailBarH}
		inner := ui.Rect{X: seg.X + 1, Y: seg.Y + 1, W: max(0, seg.W-2), H: max(0, seg.H-2)}
		switch {
		case i < r.spec.Current:
			r.paintCompletedSegment(p, seg, inner, rad)
		case i == r.spec.Current:
			targetPtrX = seg.X + seg.W/2
			r.paintCurrentSegment(p, seg, inner, now, val)
		default:
			r.paintPendingSegment(p, seg, inner, rad)
		}
		x += segW + pipelineRailGap
	}
	return targetPtrX
}

func (r *pipelineRailRender) paintCompletedSegment(p *ui.Painter, seg, inner ui.Rect, rad float32) {
	p.Fill(seg, r.t.Color.Success.Solid, rad)
	if !r.highContrast {
		p.Border(inner, r.insetRingColor(), 1, inner.H/2)
	}
}

func (r *pipelineRailRender) paintPendingSegment(p *ui.Painter, seg, inner ui.Rect, rad float32) {
	trackBorder := r.t.Color.BorderSubtle
	if r.highContrast {
		trackBorder = r.t.Color.BorderDefault
	}
	p.Fill(seg, trackBorder, rad)
	p.Fill(inner, r.t.Color.Sunken, inner.H/2)
}

func (r *pipelineRailRender) paintCurrentSegment(p *ui.Painter, seg, inner ui.Rect, now time.Time, val float64) {
	borderCol := r.activeScale.Border
	if r.highContrast {
		borderCol = r.activeScale.Solid
	}
	innerR := inner.H / 2
	p.Fill(seg, borderCol, pipelineRailBarH/2)
	p.Fill(inner, r.t.Color.Sunken, innerR)

	if r.spec.Failed {
		p.Fill(inner, r.t.Color.Danger.Solid, innerR)
		return
	}
	if !r.spec.Progress.Active {
		p.Fill(inner, r.activeScale.SubtleBg, innerR)
		anchorW := min(inner.W*0.26, 40)
		p.Fill(ui.Rect{X: inner.X, Y: inner.Y, W: max(inner.H, anchorW), H: inner.H}, r.activeScale.Solid, innerR)
		return
	}
	if val < 0 {
		r.paintIndeterminateFill(p, inner, innerR, now)
	} else if r.anim.fillValue > 0 {
		r.paintDeterminateFill(p, inner, innerR, now)
	}
}

func (r *pipelineRailRender) paintIndeterminateFill(p *ui.Painter, inner ui.Rect, innerR float32, now time.Time) {
	phase := 0.25
	if !r.reduced && !r.spec.Progress.Static {
		p.AnimationFrame()
		phase = float64(now.UnixMilli()%1400) / 1400
	}
	fillW := inner.W * 0.34
	fx := inner.X + (inner.W-fillW)*float32((1-math.Cos(phase*2*math.Pi))/2)
	p.Clip(inner, innerR, func() {
		p.Fill(ui.Rect{X: fx, Y: inner.Y, W: fillW, H: inner.H}, r.activeScale.Solid, innerR)
	})
}

func (r *pipelineRailRender) paintDeterminateFill(p *ui.Painter, inner ui.Rect, innerR float32, now time.Time) {
	fillW := min(inner.W, max(inner.H, inner.W*r.anim.fillValue))
	fillRect := ui.Rect{X: inner.X, Y: inner.Y, W: fillW, H: inner.H}
	p.Clip(inner, innerR, func() {
		p.Fill(fillRect, r.activeScale.Solid, innerR)
		if !r.highContrast {
			p.Border(fillRect, r.insetRingColor(), 1, innerR)
		}
		if r.anim.fillValue < 0.995 && !r.reduced && !r.spec.Progress.Static && fillW >= 24 {
			r.paintDeterminateSheen(p, inner, fillRect, innerR, now)
		}
	})
}

func (r *pipelineRailRender) paintDeterminateSheen(p *ui.Painter, inner, fillRect ui.Rect, innerR float32, now time.Time) {
	p.AnimationFrame()
	phase := float32(now.UnixMilli()%1800) / 1800
	bandW := max(18, fillRect.W*0.35)
	bandX := inner.X - bandW + (fillRect.W+bandW*2)*phase
	sheen := r.sheenColor()
	p.Clip(fillRect, innerR, func() {
		p.Fill(ui.Rect{X: bandX, Y: inner.Y, W: bandW, H: inner.H}, sheen, innerR)
	})
}

func (r *pipelineRailRender) paintPointer(p *ui.Painter, rect ui.Rect, targetPtrX, alpha float32) bool {
	stillMoving := false
	if !r.anim.hasPointer || r.reduced {
		r.anim.pointerX = targetPtrX
		r.anim.hasPointer = true
	} else {
		diff := targetPtrX - r.anim.pointerX
		if float32(math.Abs(float64(diff))) > 0.5 {
			r.anim.pointerX += diff * alpha
			stillMoving = true
		} else {
			r.anim.pointerX = targetPtrX
		}
	}
	cx := r.anim.pointerX
	lineY := rect.Y + rect.H - 1
	neckTop := rect.Y + 1 + pipelineRailBarH + 1
	neckH := max(2, lineY-neckTop)
	p.Fill(ui.Rect{X: cx - 1, Y: neckTop, W: 2, H: neckH}, r.activeScale.Solid.Alpha(.45), 1)
	footW := float32(28)
	if r.highContrast {
		footW = 36
	}
	p.Fill(ui.Rect{X: cx - footW/2, Y: lineY - 1, W: footW, H: 2.5}, r.activeScale.Solid, 1.25)
	return stillMoving
}
