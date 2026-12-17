package design

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type Entrance struct {
	Kind     MotionKind
	X, Y     float32
	SX, SY   float32
	FadeFrom float32
	Move     ui.Animation
	Fade     ui.Animation
	Delay    time.Duration
}

func (e Entrance) Play(el ui.Element) ui.Element {
	c := ui.Current()
	cfg := MotionState()
	if c == nil || !el.Valid() || cfg.Instant {
		return el
	}
	reduced := ui.Untrack(func() bool { return c.Preferences().ReduceMotion })
	move, fade := e.Move, e.Fade
	if move.Duration == 0 && move.Spring == (ui.SpringOptions{}) {
		move = e.Kind.Curve(cfg.Tokens[e.Kind].Duration, MotionEaseOut)
	}
	if fade.Duration == 0 {
		fade = e.Kind.Curve(cfg.Tokens[e.Kind].Fade, ui.EaseOut)
	}
	if !reduced {
		move.Delay += e.Kind.Dur(e.Delay)
		fade.Delay += e.Kind.Dur(e.Delay)
	}
	fade.NonMotion = true
	if e.FadeFrom < 1 {
		o := ui.NewAnimated(max(0, e.FadeFrom), fade)
		o.Set(1)
		el.Style(ui.LiveOpacity(o))
	}
	sx, sy := e.SX, e.SY
	if sx == 0 {
		sx = 1
	}
	if sy == 0 {
		sy = 1
	}
	if !reduced && (e.X != 0 || e.Y != 0 || sx != 1 || sy != 1) {
		p := ui.NewAnimated(0, move)
		p.Set(1)
		x, y := e.X, e.Y
		el.Style(ui.LivePose(func() style.Transform {
			q := 1 - p.Get()
			if q == 0 {
				return style.Transform{}
			}
			return style.Transform{
				X:      x * q,
				Y:      y * q,
				ScaleX: max(float32(1e-4), 1-(1-sx)*q),
				ScaleY: max(float32(1e-4), 1-(1-sy)*q),
			}
		}))
	}
	return el
}

func ExitTransition(k MotionKind, exit ...style.Attr) style.Attr {
	if MotionInstant() {
		return style.Attr{}
	}
	exitDur := max(k.Dur(k.Tokens().Exit), time.Millisecond)
	anim := ui.Animate(&ui.Transition{
		Animation:    ui.Animation{Duration: exitDur, Ease: MotionEaseIn},
		ExitDuration: exitDur,
		ExitEase:     MotionEaseIn,
		Colors:       true,
		Opacity:      true,
		Pose:         true,
	})
	if len(exit) == 0 {
		return anim
	}
	return style.Of(anim, style.Exit(exit...))
}

type OpenSide struct{ DX, DY float32 }

func AttachedSide(el ui.Element) OpenSide {
	if !el.Valid() {
		return OpenSide{DY: 1}
	}
	pl := ui.Untrack(el.AttachedPlacement)
	switch pl.Side {
	case ui.SideTop:
		return OpenSide{DY: -1}
	case ui.SideRight:
		return OpenSide{DX: 1}
	case ui.SideLeft:
		return OpenSide{DX: -1}
	default:
		return OpenSide{DY: 1}
	}
}

func BounceForWidth(y1 float64, width float32) float64 {
	f := float64(min(max((480-width)/240, 0.45), 1))
	return 1 + (y1-1)*f
}

func AttachedEntrance(el ui.Element, kind MotionKind, width float32) ui.Element {
	if !el.Valid() {
		return el
	}
	tk := kind.Tokens()
	side := AttachedSide(el)
	e := Entrance{Kind: kind}
	e.Move = kind.Curve(tk.Duration, MotionBounceEase(BounceForWidth(tk.BounceY1, width)))
	exitAttrs := []style.Attr{style.Opacity(0), style.Scale(0.96)}
	if kind == MotionSubmenu && side.DX != 0 {
		e.X, e.SX, e.SY = -side.DX*float32(tk.Offset), float32(tk.Squash), 0.98
		exitAttrs = append(exitAttrs, style.X(-side.DX*4))
	} else {
		dy := side.DY
		if dy == 0 {
			dy = 1
		}
		e.Y, e.SX, e.SY = -dy*float32(tk.Offset), 0.96, float32(tk.Squash)
		exitAttrs = append(exitAttrs, style.Y(-dy*4))
	}
	el.Style(ExitTransition(kind, exitAttrs...))
	return e.Play(el)
}

func ContentEntrance(el ui.Element, kind MotionKind, x, y float32) ui.Element {
	tk := kind.Tokens()
	return Entrance{
		Kind: kind, X: x, Y: y, FadeFrom: 0.72, Delay: tk.Lag,
		Move: kind.Curve(max(tk.Duration, 240*time.Millisecond)-tk.Lag, MotionEaseOut),
		Fade: kind.Curve(tk.Fade, ui.EaseOut),
	}.Play(el)
}

type recedeState struct {
	count *ui.Signal[int]
}

func recedeStateFor() *recedeState {
	return windowState("design.motion.recede", func() recedeState {
		return recedeState{count: ui.NewSignal(0).OwnedWrite()}
	})
}

func RequestRecede() {
	st := recedeStateFor()
	if st == nil || st.count == nil {
		return
	}
	st.count.Set(st.count.Peek() + 1)
	ui.OnCleanup(func() {
		st.count.Set(max(0, st.count.Peek()-1))
	})
}

func RecedeRequested() bool {
	if st := recedeStateFor(); st != nil && st.count != nil {
		return st.count.Peek() > 0
	}
	return false
}

func ApplyRecede(root ui.Element) {
	c := ui.Current()
	if c == nil || !root.Valid() || MotionInstant() {
		return
	}
	st := recedeStateFor()
	if st == nil || st.count == nil {
		return
	}
	anim := ui.NewAnimated(0, ui.Animation{
		Duration: MotionDuration(240 * time.Millisecond),
		Ease:     MotionEaseRecede,
	})
	if st.count.Peek() > 0 {
		anim.Animate(1, ui.Animation{
			Duration: MotionDuration(360 * time.Millisecond),
			Ease:     MotionEaseRecede,
		})
	}
	ui.Watch(func() bool { return st.count.Get() > 0 }, func(want, _ bool) {
		target := float32(0)
		d := 240 * time.Millisecond
		if want {
			target, d = 1, 360*time.Millisecond
		}
		anim.Animate(target, ui.Animation{
			Duration: MotionDuration(d),
			Ease:     MotionEaseRecede,
		})
	})
	root.Style(ui.LivePose(func() style.Transform {
		if c.Preferences().ReduceMotion {
			return style.Transform{}
		}
		r := anim.Get()
		if r <= 0.001 {
			return style.Transform{}
		}
		return style.Transform{Scale: 1 - 0.05*r}
	}))
	root.Blur(func() float64 {
		r := anim.Get()
		if r <= 0.001 {
			return 0
		}
		return float64(4 * r)
	})
}

func TooltipTransition(reduced bool) style.Attr {
	if MotionInstant() {
		return style.Attr{}
	}
	k := MotionTooltip
	tk := k.Tokens()
	return style.Of(
		ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Duration: max(k.Dur(tk.Duration), time.Millisecond), Ease: MotionEaseOut},
			ExitDuration: max(k.Dur(tk.Exit), time.Millisecond),
			ExitEase:     MotionEaseIn,
			Position:     !reduced,
			Colors:       reduced,
			Opacity:      true,
			Pose:         !reduced,
		}),
		style.Exit(style.Opacity(0), style.Scale(0.97)),
	)
}

func TooltipEntrance(tip ui.Element) ui.Element {
	if !tip.Valid() {
		return tip
	}
	tk := MotionTooltip.Tokens()
	side := AttachedSide(tip)
	s := float32(tk.StartScale)
	return Entrance{
		Kind: MotionTooltip,
		X:    -side.DX * float32(tk.Offset), Y: -side.DY * float32(tk.Offset),
		SX: s, SY: s,
		Move: MotionTooltip.Curve(tk.Duration, MotionEaseOut),
		Fade: MotionTooltip.Curve(tk.Fade, ui.EaseOut),
	}.Play(tip)
}

func ScrimTransition(k MotionKind) style.Attr {
	if MotionInstant() {
		return style.Attr{}
	}
	tk := k.Tokens()
	return style.Of(
		ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Duration: max(k.Dur(max(2*tk.Fade, 180*time.Millisecond)), time.Millisecond), Ease: MotionEaseOut},
			ExitDuration: max(k.Dur(tk.Exit), time.Millisecond),
			ExitEase:     MotionEaseIn,
			Colors:       true,
			Opacity:      true,
		}),
		style.Enter(style.Opacity(0)),
		style.Exit(style.Opacity(0)),
	)
}

func PreviewEntrance(panel ui.Element) ui.Element {
	if !panel.Valid() {
		return panel
	}
	k := MotionPreview
	tk := k.Tokens()
	panel.Style(ExitTransition(k, style.Opacity(0), style.Scale(0.96)))
	s := float32(tk.StartScale)
	return Entrance{
		Kind: k, SX: s, SY: s,
		Move: k.Spring(tk.Stiffness, tk.Damping),
		Fade: k.Curve(tk.Fade, ui.EaseOut),
	}.Play(panel)
}

func PreviewControlsEntrance(el ui.Element) ui.Element {
	k := MotionPreview
	tk := k.Tokens()
	return Entrance{
		Kind: k, SX: 0.7, SY: 0.7, Delay: tk.Lag,
		Move: k.Spring(640, 38), Fade: k.Curve(tk.Fade, ui.EaseOut),
	}.Play(el)
}

func SheetEntrance(panel ui.Element, width float32) ui.Element {
	if !panel.Valid() {
		return panel
	}
	k := MotionSheet
	tk := k.Tokens()
	panel.Style(ExitTransition(k, style.Opacity(1), style.X(width)))
	return Entrance{
		Kind: k, X: width, FadeFrom: 0.4,
		Move: k.Curve(tk.Duration, MotionEaseOut), Fade: k.Curve(tk.Fade, ui.EaseOut),
	}.Play(panel)
}

func EdgeEntrance(el ui.Element, dir float32) ui.Element {
	k := MotionToast
	tk := k.Tokens()
	s := float32(tk.StartScale)
	return Entrance{
		Kind: k, Y: dir * float32(tk.Offset), SX: s, SY: s,
		Move: ToastSpring(), Fade: k.Curve(tk.Fade, ui.EaseOut),
	}.Play(el)
}

func ToastSpring() ui.Animation {
	tk := MotionToast.Tokens()
	return MotionToast.Spring(tk.Stiffness, tk.Damping)
}
