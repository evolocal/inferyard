package design

import (
	"math"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// SwitchOptions controls switch label visibility, density, and persistent animation state key.
type SwitchOptions struct {
	HideLabel, Compact bool
	Key                string
}

type switchAnimKey struct {
	sig *ui.Signal[bool]
	key string
}

type switchAnimState struct {
	inited     bool
	lastPos    float32
	lastTarget bool
	animFrom   float32
	animStart  time.Time
	animDur    time.Duration
	animating  bool
	lastHeld   float32
	carry      bool
}

type switchDrag struct {
	pressed, grab, moved, carry, suppressClick bool
	x, from, pos                               float32
	cancelTap                                  func()
}

func (d *switchDrag) clearTap() {
	if d.cancelTap != nil {
		d.cancelTap()
		d.cancelTap = nil
	}
}

const (
	switchInset    = float32(2)
	switchDragSlop = 3
	switchTap      = 120 * time.Millisecond
	switchLift     = 150 * time.Millisecond
	switchDuration = 200 * time.Millisecond
)

func switchTrackGeom(r ui.Rect) (kw, kh, travel float32) {
	kh = r.H - 2*switchInset
	kw = 1.3 * kh
	return kw, kh, r.W - 2*switchInset - kw
}

func switchCurrentPos(st *switchAnimState, now time.Time) float32 {
	if !st.animating || st.animDur <= 0 || st.animStart.IsZero() {
		return st.lastPos
	}
	elapsed := now.Sub(st.animStart)
	if elapsed <= 0 {
		return st.animFrom
	}
	targetPos := boolToFloat(st.lastTarget)
	if elapsed >= st.animDur {
		return targetPos
	}
	frac := float32(elapsed) / float32(st.animDur)
	return st.animFrom + (targetPos-st.animFrom)*ui.EaseInOut(frac)
}

func startSwitchTransition(st *switchAnimState, from float32, target bool, now time.Time) {
	if st == nil {
		return
	}
	targetPos := boolToFloat(target)
	st.inited = true
	st.lastPos = from
	st.lastTarget = target
	st.animFrom = from
	st.animStart = now
	st.animDur = switchDuration
	st.animating = absDiff(from, targetPos) > 0.001
}

func initSwitchAnimated(st *switchAnimState, curTarget bool, now time.Time) (knob, held *ui.Animated, carry bool) {
	targetPos := boolToFloat(curTarget)
	knobAnim := ui.Animation{Duration: switchDuration, Ease: ui.EaseInOut}
	heldAnim := ui.Animation{Duration: switchLift, Ease: ui.EaseInOut}

	if st == nil || !st.inited {
		if st != nil {
			st.inited = true
			st.lastPos = targetPos
			st.lastTarget = curTarget
			st.animating = false
			st.lastHeld = 0
			st.carry = false
		}
		return ui.NewAnimated(targetPos, knobAnim), ui.NewAnimated(0, heldAnim), false
	}

	startPos := targetPos
	remDur := time.Duration(0)
	if curTarget != st.lastTarget {
		startPos = switchCurrentPos(st, now)
		startSwitchTransition(st, startPos, curTarget, now)
		if st.animating {
			remDur = switchDuration
		}
	} else if st.animating {
		elapsed := now.Sub(st.animStart)
		if elapsed < st.animDur {
			startPos = switchCurrentPos(st, now)
			st.lastPos = startPos
			remDur = max(time.Millisecond, st.animDur-elapsed)
		} else {
			st.animating = false
			st.lastPos = targetPos
		}
	} else {
		st.lastPos = targetPos
	}

	knob = ui.NewAnimated(startPos, knobAnim)
	if remDur > 0 && absDiff(startPos, targetPos) > 0.001 {
		knob.Animate(targetPos, ui.Animation{Duration: remDur, Ease: ui.EaseInOut})
	}

	heldInit := float32(0)
	if st.carry {
		heldInit = st.lastHeld
		carry = true
	}
	held = ui.NewAnimated(heldInit, heldAnim)
	if carry && knob.Settled() {
		carry = false
		st.carry = false
		held.Set(0)
	}
	return knob, held, carry
}

// Switch creates a toggle switch bound to on with an accessible label.
func Switch(on *ui.Signal[bool], label string, options ...SwitchOptions) ui.Element {
	c := ui.Current()
	var o SwitchOptions
	if len(options) > 0 {
		o = options[0]
	}
	var st *switchAnimState
	if on != nil {
		animKey := switchAnimKey{sig: on}
		if o.Key != "" {
			animKey = switchAnimKey{key: o.Key}
		}
		st = windowState(animKey, func() switchAnimState {
			return switchAnimState{}
		})
	}
	row := ui.Row().Style(style.Gap(func() float32 { return c.Theme().Space(2) }))
	row.Children(func() {
		sw := ui.SwitchBase(on).Style(style.Dynamic(func() style.Attr {
			t := c.Theme()
			w, h := t.Space(10), t.Space(5)
			if o.Compact {
				w, h = 30, t.Space(4)
			}
			return style.Of(style.Width(w), style.Height(h), style.Radius(h/2))
		}))
		if label != "" {
			sw.Label(label)
		}
		var drag switchDrag
		knob, held, carry := initSwitchAnimated(st, on.Peek(), FrameNow())
		drag.carry = carry
		ui.OnCleanup(drag.clearTap)
		watchInited := false
		ui.Watch(on.Get, func(v, _ bool) {
			if !watchInited {
				watchInited = true
				return
			}
			if !drag.moved {
				startSwitchTransition(st, knob.Peek(), v, FrameNow())
				knob.Set(boolToFloat(v))
			}
		})
		ui.Watch(func() bool { knob.Get(); return knob.Settled() }, func(settled, _ bool) {
			if settled && !drag.pressed && drag.carry {
				drag.carry = false
				if st != nil {
					st.carry = false
				}
				held.Set(0)
			}
		})
		ui.Effect(func() {
			pos := knob.Get()
			hv := held.Get()
			if st != nil {
				st.lastPos = pos
				st.lastHeld = hv
				if knob.Settled() {
					st.animating = false
				}
			}
			sw.Repaint()
		})
		sw.OnPointer(func(ev ui.PointerEvent) { handleSwitchPointer(c, on, sw, row, &drag, st, knob, held, ev) })
		sw.OnClick(func() {
			if drag.suppressClick {
				drag.suppressClick = false
				return
			}
			next := !on.Peek()
			startSwitchTransition(st, knob.Peek(), next, FrameNow())
			on.Set(next)
			sw.SetChanged()
			row.SetChanged()
		})
		sw.Draw(func(p *ui.Painter, r ui.Rect) {
			t := p.Theme()
			pos, hv := knob.Peek(), held.Peek()
			p.Fill(r, t.Border.Mix(t.Text, 0.15).Mix(t.Accent, pos), r.H/2)
			kw, kh, travel := switchTrackGeom(r)
			lw, lh := kw+(1.75*r.H-kw)*hv, kh+(1.5*r.H-kh)*hv
			cx, cy := r.X+switchInset+kw/2+pos*travel, r.Y+r.H/2
			k := ui.Rect{X: cx - lw/2, Y: cy - lh/2, W: lw, H: lh}
			paintSwitchKnob(p, k, hv, func(rad float32) { paintClearLens(p, k, rad, 0.3*min(lw, lh)) })
		})
		if label != "" && !o.HideLabel {
			Text(label)
		}
	})
	return dimmed(row)
}

func handleSwitchPointer(c *ui.Context, on *ui.Signal[bool], sw, row ui.Element, drag *switchDrag, st *switchAnimState, knob, held *ui.Animated, ev ui.PointerEvent) {
	if ev.Button != 0 {
		return
	}
	b := sw.LayoutBounds()
	kw, _, travel := switchTrackGeom(b)
	switch ev.Kind {
	case ui.PointerPress:
		drag.clearTap()
		from := boolToFloat(on.Peek())
		left := switchInset + from*travel
		grab := travel > 0 && ev.X >= left-switchInset && ev.X <= left+kw+switchInset
		*drag = switchDrag{pressed: true, grab: grab, x: ev.X, from: from, pos: from}
		if grab {
			drag.cancelTap = c.After(switchTap, func() {
				if drag.pressed && drag.grab {
					held.Set(1)
				}
			})
		}
	case ui.PointerMove:
		if !drag.pressed || !drag.grab || travel <= 0 {
			return
		}
		if !drag.moved && max(ev.X-drag.x, drag.x-ev.X) >= switchDragSlop {
			drag.moved = true
			held.Set(1)
		}
		if drag.moved {
			drag.pos = max(0, min(1, drag.from+(ev.X-drag.x)/travel))
			if st != nil {
				st.lastPos = drag.pos
				st.animating = false
			}
			knob.Jump(drag.pos)
		}
	case ui.PointerRelease, ui.PointerCancel:
		if !drag.pressed {
			return
		}
		drag.clearTap()
		moved, pos := drag.moved, drag.pos
		drag.pressed, drag.grab, drag.moved = false, false, false
		if ev.Kind == ui.PointerCancel {
			*drag = switchDrag{}
			startSwitchTransition(st, knob.Peek(), on.Peek(), FrameNow())
			if st != nil {
				st.carry = false
			}
			knob.Set(boolToFloat(on.Peek()))
			held.Set(0)
			return
		}
		if !moved {
			held.Set(0)
			return
		}
		inside := ev.X >= 0 && ev.X <= b.W && ev.Y >= 0 && ev.Y <= b.H
		drag.suppressClick, drag.carry = inside, true
		next := pos >= 0.5
		startSwitchTransition(st, pos, next, FrameNow())
		if st != nil {
			st.carry = true
			st.lastHeld = held.Peek()
		}
		if next != on.Peek() {
			on.Set(next)
			sw.SetChanged()
			row.SetChanged()
		}
		knob.Set(boolToFloat(next))
		if knob.Settled() {
			drag.carry = false
			if st != nil {
				st.carry = false
			}
			held.Set(0)
		}
	}
}

func paintSwitchKnob(p *ui.Painter, k ui.Rect, held float32, lens func(rad float32)) {
	face, drop := style.RGB(255, 255, 255), style.RGBA(0, 0, 0, .14)
	rad := min(k.W, k.H) / 2
	if held > 0 {
		p.Shadow(k, rad, 0, 8, 14, -3, drop.Alpha(held))
	}
	if held < 1 {
		p.Shadow(k, rad, 0, .5, 1, 0, style.RGBA(0, 0, 0, .08*(1-held)))
		p.Shadow(k, rad, 0, 1.5, 7, 0, style.RGBA(0, 0, 0, .1*(1-held)))
	}
	if held > 0 {
		lens(rad)
	}
	if held < 1 {
		p.Fill(k, face.Alpha(1-held), rad)
	}
}

func paintClearLens(p *ui.Painter, k ui.Rect, rad, bezel float32) {
	s := p.Scale()
	p.Effect(glass.Effect, k, [4]float32{rad, rad, rad, rad}, s, [5][4]float32{
		{bezel * s, 1.6 * bezel * s, 0.35, 1}, {}, {0.125, 1.082, 1, 1},
		{float32(math.Cos(math.Pi / 2)), float32(math.Sin(math.Pi / 2))}, {},
	})
}

func boolToFloat(b bool) float32 {
	if b {
		return 1
	}
	return 0
}
