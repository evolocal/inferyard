package design

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	roseUnitBox    = 64.0
	roseRadius     = 26.0
	roseGuideAlpha = 0.18
	roseGuideWidth = 2.4
	roseTrailSteps = 48
	roseGuideSteps = 96
)

// StreamWaitOptions configures the rose wait indicator and shimmer label.
type StreamWaitOptions struct {
	Key       string
	Label     string
	Font      ui.Font
	Ink       s.Color
	Dark      bool
	Reduced   bool
	Buffer    *StreamBuffer
	Overlayed bool // true when cross-fading in the exact spot where text starts
}

// StreamWaitIndicator draws the r = cos 3theta wait figure beside a shimmering
// label in ink alone. It skips completely if the first chunk arrives within
// 300ms, fades in over 280ms from scale 0.9, and fades out over 200ms once
// streaming text begins.
func StreamWaitIndicator(opts StreamWaitOptions) bool {
	c := ui.Current()
	if opts.Buffer == nil {
		return false
	}
	now := c.Now()
	visible, opacity, scale := opts.Buffer.WaitState(now)
	initialShown := visible && opacity > 0.005
	if !initialShown && !opts.Buffer.WaitActive(now) {
		return false
	}

	showSig := ui.NewSignal(initialShown)
	opacitySig := ui.NewSignal(opacity)
	scaleSig := ui.NewSignal(scale)

	var (
		cancelTimer func()
		disposed    bool
		schedule    func(now time.Time)
	)
	ui.OnCleanup(func() {
		disposed = true
		if cancelTimer != nil {
			cancelTimer()
			cancelTimer = nil
		}
	})
	schedule = func(at time.Time) {
		if disposed || !opts.Buffer.WaitActive(at) {
			return
		}
		vis, op, _ := opts.Buffer.WaitState(at)
		var delay time.Duration
		switch {
		case !vis || op <= 0.005:
			// Waiting through the initial 300ms skip window before revealing.
			elapsed := at.Sub(opts.Buffer.StartedAt())
			skipDur := time.Duration(StreamWaitSkipMs) * time.Millisecond
			delay = max(16*time.Millisecond, skipDur-elapsed+2*time.Millisecond)
		case op < 0.995 || !opts.Buffer.firstChunkAt.IsZero():
			// Animating fade-in or fade-out.
			delay = 16 * time.Millisecond
		default:
			return
		}
		cancelTimer = c.After(delay, func() {
			cancelTimer = nil
			if disposed {
				return
			}
			curNow := c.Now()
			vis, op, sc := opts.Buffer.WaitState(curNow)
			shown := vis && op > 0.005
			opacitySig.Set(op)
			scaleSig.Set(sc)
			showSig.Set(shown)
			schedule(curNow)
		})
	}
	schedule(now)

	font := opts.Font
	if font.Size <= 0 {
		font.Size = 13
	}
	if font.Weight == 0 {
		font.Weight = 500
	}
	square := float32(math.Round(float64(font.Size) * 1.5))
	ink := opts.Ink
	if ink.A == 0 {
		ink = s.RGB(0x14, 0x14, 0x14)
	}
	gap := TokensOf().Space.Rel.Tight

	ui.Show(showSig, func() {
		rowAttrs := []s.Attr{
			s.Align(s.Center),
			s.Gap(gap),
			s.Opacity(opacitySig),
		}
		if !opts.Reduced {
			rowAttrs = append(rowAttrs, s.Scale(scaleSig))
		}
		row := ui.Row().Key("stream-wait-" + opts.Key).
			Style(rowAttrs...).
			Role(ui.RoleStatus).
			Label(opts.Label).
			Busy(opts.Buffer.Streaming())
		if opts.Overlayed {
			row.PassThrough(true)
		}

		row.Children(func() {
			ui.Box().Key("stream-wait-rose-"+opts.Key).
				Style(s.Width(square), s.Height(square), s.NoShrink(true)).
				AccessHidden(true).
				Draw(func(p *ui.Painter, r ui.Rect) {
					elapsed := p.Now().Sub(opts.Buffer.StartedAt()).Seconds()
					paintRoseFigure(p, r, ink, elapsed, opts.Reduced)
					if !opts.Reduced && opts.Buffer.WaitActive(p.Now()) {
						p.AnimationFrame()
					}
				})

			labelW, labelH := measureWaitLabel(opts.Label, font)
			ui.Box().Key("stream-wait-lbl-"+opts.Key).
				Style(s.Width(labelW), s.Height(labelH), s.NoShrink(true)).
				AccessHidden(true).
				Draw(func(p *ui.Painter, r ui.Rect) {
					elapsed := p.Now().Sub(opts.Buffer.StartedAt()).Seconds()
					paintShimmerLabel(p, r, opts.Label, font, ink, opts.Dark, elapsed, opts.Reduced)
					if !opts.Reduced && opts.Buffer.WaitActive(p.Now()) {
						p.AnimationFrame()
					}
				})
		})
	})
	return initialShown
}

func rosePoint(theta, cx, cy, unitScale float64) (float32, float32) {
	rad := roseRadius * math.Cos(3*theta) * unitScale
	return float32(cx + rad*math.Cos(theta)), float32(cy + rad*math.Sin(theta))
}

// paintRoseFigure draws r = cos 3theta inside a 64-unit square scaled to r.
func paintRoseFigure(p *ui.Painter, r ui.Rect, ink s.Color, elapsedSec float64, reduced bool) {
	side := float64(min(r.W, r.H))
	if side <= 0 {
		return
	}
	unitScale := side / roseUnitBox
	cx := float64(r.X) + float64(r.W)/2
	cy := float64(r.Y) + float64(r.H)/2

	// Full rose curve guide in ink at 18% opacity, 2.4 units wide.
	var guide ui.Path
	for i := 0; i <= roseGuideSteps; i++ {
		theta := math.Pi * float64(i) / roseGuideSteps
		x, y := rosePoint(theta, cx, cy, unitScale)
		if i == 0 {
			guide.MoveTo(x, y)
		} else {
			guide.LineTo(x, y)
		}
	}
	guide.Close()
	guideAlpha := float32(roseGuideAlpha)
	if reduced {
		// Under reduced motion show the still rose clearly without motion.
		guideAlpha = 0.55
	}
	p.StrokePath(&guide, float32(roseGuideWidth*unitScale), ink.Alpha(guideAlpha))

	if reduced {
		return
	}

	// Single tapered line tracing at 2 rad/s with a 1.6 rad trail, round caps.
	// From tail (s=0) to head (s=1): opacity s^1.8, width 0.4 + 7*s^0.9 units.
	head := elapsedSec * StreamWaitRoseSpeedRad
	tail := head - StreamWaitRoseTrailRad
	for i := 0; i < roseTrailSteps; i++ {
		s0 := float64(i) / roseTrailSteps
		s1 := float64(i+1) / roseTrailSteps
		sMid := (s0 + s1) * 0.5

		t0 := tail + s0*StreamWaitRoseTrailRad
		t1 := tail + s1*StreamWaitRoseTrailRad
		x0, y0 := rosePoint(t0, cx, cy, unitScale)
		x1, y1 := rosePoint(t1, cx, cy, unitScale)

		var seg ui.Path
		if i == 0 || i == roseTrailSteps-1 {
			seg.Cap(ui.RoundCap)
		} else {
			seg.Cap(ui.ButtCap)
		}
		seg.MoveTo(x0, y0)
		seg.LineTo(x1, y1)

		alpha := float32(math.Pow(sMid, 1.8))
		width := float32((0.4 + 7.0*math.Pow(sMid, 0.9)) * unitScale)
		if alpha > 0.004 && width > 0.1 {
			p.StrokePath(&seg, width, ink.Alpha(alpha))
		}
	}
}

func measureWaitLabel(label string, font ui.Font) (float32, float32) {
	gs := ui.Shape(label, font)
	var w float32
	for _, g := range gs {
		w = max(w, g.X+g.Advance)
	}
	m := font.Metrics()
	h := max(font.Size*1.35, m.Ascent+m.Descent)
	return float32(math.Ceil(float64(w))) + 2, float32(math.Ceil(float64(h)))
}

// paintShimmerLabel draws the wait label in ink alone with a brighter band
// crossing left-to-right every 1.6s.
func paintShimmerLabel(p *ui.Painter, r ui.Rect, label string, font ui.Font, ink s.Color, dark bool, elapsedSec float64, reduced bool) {
	gs := ui.Shape(label, font)
	if len(gs) == 0 {
		return
	}
	m := font.Metrics()
	baseline := r.Y + (r.H-(m.Ascent+m.Descent))/2 + m.Ascent
	baseAlpha := float32(0.55)
	if reduced {
		p.Glyphs(gs, r.X, baseline, ink.Alpha(0.72))
		return
	}

	var totalW float32
	for _, g := range gs {
		totalW = max(totalW, g.X+g.Advance)
	}
	if totalW <= 0 {
		totalW = r.W
	}
	phase := math.Mod(max(0, elapsedSec), StreamWaitShimmerSec) / StreamWaitShimmerSec
	bandHalf := max(float32(18), totalW*0.32)
	centerX := -bandHalf + float32(phase)*(totalW+bandHalf*2)

	bright := ink
	if dark {
		bright = ink.MixOklab(s.RGB(255, 255, 255), 0.25)
	}

	for i := range gs {
		g := gs[i]
		gx := g.X + g.Advance*0.5
		dist := float32(math.Abs(float64(gx - centerX)))
		boost := float32(0)
		if dist < bandHalf {
			boost = 0.5 * (1 + float32(math.Cos(math.Pi*float64(dist/bandHalf))))
		}
		col := ink.Alpha(baseAlpha + (1-baseAlpha)*boost)
		if boost > 0.05 && dark {
			col = col.MixOklab(bright, boost*0.5)
		}
		p.Glyphs(gs[i:i+1], r.X, baseline, col)
	}
}
