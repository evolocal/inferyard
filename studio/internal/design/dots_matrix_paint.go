package design

import (
	"math"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/dots"
)

type dotPaintConfig struct {
	state        *dotMatrixState
	dotSpec      dots.DotSpec
	shape        dots.DotShape
	pitch        float64
	box          dots.Box
	color        s.Color
	palette      []s.Color
	glow         float64
	floorScale   float64
	speed        float64
	input        float64
	paused       bool
	reduced      bool
	highContrast bool
	dark         bool
}

func paintDotMatrix(p *ui.Painter, r ui.Rect, cfg dotPaintConfig) {
	if r.W <= 0 || r.H <= 0 || cfg.state == nil || cfg.state.display == nil {
		return
	}
	st := cfg.state
	nowMs := dotTimeMs(p.Now())
	if st.morphing && nowMs >= st.morphEndMs && !st.target.Once {
		st.display = st.target
		st.morphing = false
		st.hasStart = false
		st.fromColor = s.Color{}
	}
	tr := st.display
	lat := tr.Lattice

	var prog float64
	ticking := false
	switch {
	case cfg.reduced:
		if tr.Once {
			prog = 1.0
		} else {
			prog = reducedMotionLoopPos
		}
	case cfg.paused:
		prog = st.pausedAt
	default:
		prog = dotTrackProgress(tr, st.hasStart, st.startMs, nowMs, cfg.speed)
		if !tr.Once || prog < 1.0 {
			ticking = true
		}
	}
	if ticking {
		p.AnimationFrame()
	}

	floorAlpha := float32(dots.FloorOf(cfg.pitch, cfg.dark) * cfg.floorScale)
	if cfg.highContrast && cfg.floorScale > 0 && floorAlpha < 0.20 {
		floorAlpha = 0.20
	}
	floorColor := cfg.color.Alpha(floorAlpha)
	baseSide := float32(cfg.pitch * cfg.dotSpec.Fill)

	for dot := 0; dot < lat.Count; dot++ {
		px, py := dots.PlaceOf(lat, dot)
		cx := r.X + float32(px)*r.W
		cy := r.Y + float32(py)*r.H

		if floorAlpha > 0.004 {
			paintDotShape(p, cfg.dotSpec.Form, cx, cy, baseSide, floorColor)
		}

		light := dots.LevelAt(tr, dot, prog, cfg.input)
		if light <= 0.005 {
			continue
		}
		grow := 1.0
		if tr.Scale != nil {
			grow = dots.ValueAt(tr, dots.ChannelScale, dot, prog, cfg.input) * dots.ScaleMax
			if grow <= 0.01 {
				continue
			}
		}
		side := baseSide * float32(grow)
		turn := float32(0)
		if tr.Angle != nil {
			turn = float32(dots.ValueAt(tr, dots.ChannelAngle, dot, prog, cfg.input) * 360)
		}

		dotCol := cfg.color
		if tr.Tint != nil && len(cfg.palette) > 1 {
			tint := dots.ValueAt(tr, dots.ChannelTint, dot, prog, cfg.input)
			dotCol = sampleDotPalette(cfg.palette, tint)
		}
		if tr.Hue != nil && st.fromColor.A > 0 {
			hue := dots.ValueAt(tr, dots.ChannelHue, dot, prog, cfg.input)
			dotCol = st.fromColor.MixOklab(dotCol, float32(hue))
		}

		drawLit := func() {
			if cfg.glow > 0 && !cfg.highContrast && light > 0.08 {
				paintDotGlow(p, cfg.dotSpec.Form, cx, cy, side, cfg.pitch, cfg.glow, light, cfg.dark, dotCol)
			}
			paintDotShape(p, cfg.dotSpec.Form, cx, cy, side, dotCol.Alpha(float32(light)))
			if core := dots.CoreOf(light); core > 0.01 {
				coreCol := dotCoreColor(dotCol, cfg.dark).Alpha(float32(core))
				paintDotShape(p, cfg.dotSpec.Form, cx, cy, side, coreCol)
			}
		}
		if turn != 0 {
			p.Transform(ui.Rotation(turn).Around(cx, cy), drawLit)
		} else {
			drawLit()
		}
	}
}

func sampleDotPalette(palette []s.Color, tint float64) s.Color {
	n := len(palette)
	if n == 0 {
		return s.Color{}
	}
	if n == 1 {
		return palette[0]
	}
	pos := dots.Clamp01(tint) * float64(n-1)
	lo := int(math.Floor(pos))
	hi := min(lo+1, n-1)
	if lo == hi {
		return palette[lo]
	}
	return palette[lo].MixOklab(palette[hi], float32(pos-float64(lo)))
}

func dotCoreColor(color s.Color, dark bool) s.Color {
	if dark {
		return color.MixOklab(s.RGB(255, 255, 255), float32(1-dots.CoreColorDark))
	}
	return color.MixOklab(s.RGB(0, 0, 0), float32(1-dots.CoreColorLight))
}

func paintDotGlow(p *ui.Painter, form dots.DotForm, cx, cy, side float32, pitch, glow, light float64, dark bool, color s.Color) {
	tightAlpha := dots.HaloTightLight
	wideAlpha := dots.HaloWideLight
	if dark {
		tightAlpha = dots.HaloTightDark
		wideAlpha = dots.HaloWideDark
	}
	ta := float32(min(1.0, tightAlpha*glow*light))
	wa := float32(min(1.0, wideAlpha*glow*light))
	tightBlur := float32(pitch * dots.HaloTightReach * glow)
	wideBlur := float32(pitch * dots.HaloWideReach * glow)

	if form.Kind == dots.DotFormBox {
		rect := ui.Rect{X: cx - side/2, Y: cy - side/2, W: side, H: side}
		corner := side * float32(form.Corner)
		if wideBlur > 0.25 && wa > 0.01 {
			p.Shadow(rect, corner, 0, 0, wideBlur, 0, color.Alpha(wa*0.55))
		}
		if tightBlur > 0.2 && ta > 0.01 {
			p.Shadow(rect, corner, 0, 0, tightBlur, 0, color.Alpha(ta*0.75))
		}
		return
	}
	rad := side/2 + wideBlur
	if rad <= side/2 || wa <= 0.01 {
		return
	}
	haloRect := ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}
	p.FillRadialGradient(haloRect, ui.RadialGradient{
		Stops: []ui.GradientStop{
			{Color: color.Alpha(ta * 0.45), At: 0},
			{Color: color.Alpha(wa * 0.22), At: 0.45},
			{Color: color.Alpha(0), At: 1},
		},
		Radius: rad,
	}, rad)
}

func paintDotShape(p *ui.Painter, form dots.DotForm, cx, cy, side float32, color s.Color) {
	if side <= 0 || color.A == 0 {
		return
	}
	half := side / 2
	switch form.Kind {
	case dots.DotFormRing:
		stroke := max(float32(0.75), side*float32(form.Width))
		d := max(float32(0.5), side-stroke)
		rect := ui.Rect{X: cx - d/2, Y: cy - d/2, W: d, H: d}
		p.Border(rect, color, stroke, d/2)
	case dots.DotFormPolygon:
		if len(form.Points) < 3 {
			return
		}
		left, top := cx-half, cy-half
		path := &ui.Path{}
		for i, pt := range form.Points {
			x := left + float32(pt[0])*side
			y := top + float32(pt[1])*side
			if i == 0 {
				path.MoveTo(x, y)
			} else {
				path.LineTo(x, y)
			}
		}
		path.Close()
		p.FillPath(path, color)
	default:
		rect := ui.Rect{X: cx - half, Y: cy - half, W: side, H: side}
		p.Fill(rect, color, side*float32(form.Corner))
	}
}
