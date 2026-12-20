package pages

import (
	"inferyard/studio/internal/design"
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type toastCountdownState struct {
	phase     int
	startedAt time.Time
	elapsed   time.Duration
	lastFrame time.Time
}

func newToastCountdownState(data toastRenderData) *toastCountdownState {
	now := design.FrameNow()
	return &toastCountdownState{phase: data.Phase, startedAt: now, lastFrame: now}
}

func studioCountdownRing(data toastRenderData, pausedFn func() bool, reduced bool, cd *toastCountdownState) {
	c := ui.Current()
	t := design.TokensOf()
	total := data.Duration
	if total <= 0 {
		total = 6 * time.Second
	}
	if cd == nil || cd.phase != data.Phase {
		cd = newToastCountdownState(data)
	}
	paused := ui.Untrack(pausedFn)
	if paused {
		cd.lastFrame = c.Now()
	}
	remainingInit := max(0, total-cd.elapsed)
	secsSig := ui.NewSignal(max(1, int(math.Ceil(remainingInit.Seconds()))))
	var cancelTimer func()
	clearTimer := func() {
		if cancelTimer != nil {
			cancelTimer()
			cancelTimer = nil
		}
	}
	ui.OnCleanup(clearTimer)

	ringSize := max(float32(24), currentTheme().Rem(1.9))
	rad := ringSize/2 - 3.5
	ring := ui.Box().Style(style.Width(ringSize), style.Height(ringSize), style.Align(style.Center), style.Justify(style.Center))

	var scheduleReduced func()
	scheduleReduced = func() {
		clearTimer()
		if !reduced || paused {
			return
		}
		remaining := max(0, total-cd.elapsed)
		if remaining <= 0 {
			return
		}
		secs := max(1, int(math.Ceil(remaining.Seconds())))
		wait := remaining - time.Duration(secs-1)*time.Second + 15*time.Millisecond
		if wait <= 0 {
			wait = 200 * time.Millisecond
		}
		cancelTimer = c.After(wait, func() {
			cancelTimer = nil
			tNow := c.Now()
			if !paused && !cd.lastFrame.IsZero() {
				if delta := tNow.Sub(cd.lastFrame); delta > 0 && delta < 2*time.Second {
					cd.elapsed += delta
				}
			}
			cd.lastFrame = tNow
			rem := max(0, total-cd.elapsed)
			secsSig.Set(max(1, int(math.Ceil(rem.Seconds()))))
			ring.Repaint()
			scheduleReduced()
		})
	}

	ui.Effect(func() {
		nextPaused := pausedFn()
		if nextPaused != paused {
			tNow := c.Now()
			if !paused && !cd.lastFrame.IsZero() {
				if delta := tNow.Sub(cd.lastFrame); delta > 0 && delta < 2*time.Second {
					cd.elapsed += delta
				}
			}
			paused = nextPaused
			cd.lastFrame = tNow
			if paused {
				clearTimer()
			} else {
				scheduleReduced()
				ring.Repaint()
			}
		}
	})
	if reduced {
		scheduleReduced()
	}

	ring.Draw(func(p *ui.Painter, r ui.Rect) {
		pNow := p.Now()
		if !paused && !cd.lastFrame.IsZero() {
			if delta := pNow.Sub(cd.lastFrame); delta > 0 && delta < 2*time.Second {
				cd.elapsed += delta
			}
		}
		cd.lastFrame = pNow
		remaining := max(0, total-cd.elapsed)
		fraction := float64(remaining) / float64(total)
		secs := max(1, int(math.Ceil(remaining.Seconds())))
		if secs != secsSig.Peek() {
			c.Post(func() { secsSig.Set(secs) })
		}
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		p.Border(ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}, t.Color.Active.Solid.Alpha(.18), 1.75, rad)
		if fraction > 0.01 {
			start := -math.Pi / 2
			p.StrokePolyline(arcPoints(cx, cy, rad, start, start+2*math.Pi*fraction, 24), 1.75, t.Color.Active.Solid)
		}
		if !paused && remaining > 0 && !reduced && !p.ReduceMotion() {
			p.RepaintNext()
		}
	}).Children(func() {
		ui.Textf("%d", secsSig).Style(style.FontSize(currentTheme().Rem(.80)), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
	})
}

func arcPoints(cx, cy, radius float32, startAngle, endAngle float64, segments int) [][2]float32 {
	segments = max(2, segments)
	pts := make([][2]float32, 0, segments+1)
	for i := 0; i <= segments; i++ {
		a := startAngle + (endAngle-startAngle)*float64(i)/float64(segments)
		pts = append(pts, [2]float32{cx + radius*float32(math.Cos(a)), cy + radius*float32(math.Sin(a))})
	}
	return pts
}
