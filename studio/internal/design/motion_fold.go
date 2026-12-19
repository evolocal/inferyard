package design

import (
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type foldState struct {
	open         *ui.Signal[bool]
	animatedOpen bool
}

func FoldKeyed(key, title string, fn func()) {
	FoldKeyedWith(key, title, false, false, fn)
}

func FoldKeyedWith(key, title string, compact, withDivider bool, fn func()) {
	instant := !MotionAnimated()
	container := ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.NoShrink(true), SizeHeightTransition())
	st := windowState(foldOpenKey{key: key}, func() foldState {
		return foldState{open: ui.NewSignal(false)}
	})
	if st == nil {
		st = &foldState{open: ui.NewSignal(false)}
	}
	if st.open == nil {
		st.open = ui.NewSignal(false)
	}
	open := st.open
	if !open.Peek() {
		st.animatedOpen = false
	}
	ui.Watch(open.Get, func(isOpen, _ bool) {
		if !isOpen {
			st.animatedOpen = false
		}
	})
	container.Children(func() {
		renderFoldTrigger(open, title, compact, instant)
		ui.Show(open, func() {
			animateEnter := !st.animatedOpen
			st.animatedOpen = true
			renderFoldPanel(compact, withDivider, instant, animateEnter, fn)
		})
	})
}

func renderFoldTrigger(open *ui.Signal[bool], title string, compact, instant bool) {
	c := ui.Current()
	t := TokensOf()
	k := MotionAccordion
	tk := k.Tokens()
	p := ui.CollapsibleBase(open)
	triggerAttrs := []style.Attr{
		style.AlignSelf(style.Start), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center),
		style.Gap(t.Space.Rel.Atomic),
		style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact, t.Space.Inset.ControlY, t.Space.Inset.ControlY),
	}
	if compact {
		triggerAttrs = append(triggerAttrs, style.Radius(t.Radius.SM), style.Hover(style.Background(t.Color.SurfaceHover)))
	} else {
		triggerAttrs = append(triggerAttrs, style.Radius(func() float32 { return c.Theme().Radius }))
	}
	trigger := p.Trigger.Group().Style(triggerAttrs...).Label(title)
	targetDeg := func() float32 {
		if open.Get() {
			return 90
		}
		return 0
	}
	var deg *ui.Animated
	if !instant {
		deg = ui.AnimateTo(targetDeg, k.Curve(tk.Duration, MotionEaseOut))
	}
	var titleEl ui.Element
	titleSize, titleWeight := t.Type.Body, 400
	trigger.Children(func() {
		if compact {
			titleSize, titleWeight = t.Type.Caption, 500
			titleEl = ui.Text(title).Style(
				style.FontSize(t.Type.Caption), style.FontWeight(500), style.FontFeatures("tnum"),
				style.TextColor(t.Color.FgSecondary),
				style.When(open, style.TextColor(t.Color.FgPrimary)),
				style.GroupHover(style.TextColor(t.Color.FgPrimary)),
				style.MinWidth(0), style.SingleLine(true),
			)
		} else {
			titleEl = ui.Text(title).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.SingleLine(true))
		}
		if deg != nil {
			FoldArrow(0).Style(ui.LivePose(ui.AnimatedPose{Rotate: deg}))
		} else {
			FoldArrow(0).Style(style.Rotate(targetDeg))
		}
	})
	TooltipOnParentIfTruncated(trigger, titleEl, title, title, TooltipStyleOptions{FontSize: titleSize, FontWeight: titleWeight})
}

func renderFoldPanel(compact, withDivider, instant, animateEnter bool, fn func()) {
	t := TokensOf()
	k := MotionAccordion
	tk := k.Tokens()
	pad := style.Padding(t.Space.Inset.ControlY, 0, t.Space.Inset.ControlY, t.Space.Inset.ControlY)
	if compact {
		pad = style.Padding(t.Space.Inset.ControlY, 0, 0, 0)
	}
	attrs := []style.Attr{style.Width(style.Fill), pad, style.Gap(t.Space.Rel.Tight)}
	if !instant {
		attrs = append(attrs,
			ui.Animate(&ui.Transition{
				Animation:    ui.Animation{Duration: max(k.Dur(tk.Duration), time.Millisecond), Ease: MotionEaseOut},
				ExitDuration: max(k.Dur(tk.Exit), time.Millisecond),
				ExitEase:     MotionEaseOut,
				Position:     true, Height: true, Opacity: true,
			}),
			style.Exit(style.Collapse(true), style.Opacity(0)),
		)
		if animateEnter {
			attrs = append(attrs, style.Enter(style.Collapse(true)))
		}
	}
	panel := ui.Column().Key("fold-panel").Style(attrs...)
	panel.Children(func() {
		if withDivider {
			Divider()
		}
		body := ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight))
		if animateEnter {
			Entrance{
				Kind: k, Y: -float32(tk.Offset), Delay: tk.Lag,
				Move: k.Curve(tk.Duration-tk.Lag, MotionEaseOut), Fade: k.Curve(tk.Fade, ui.EaseOut),
			}.Play(body)
		}
		body.Children(fn)
	})
}

func Fold(title string, fn func()) {
	FoldKeyed(title, title, fn)
}

func FoldArrow(degrees float32) ui.Element {
	c := ui.Current()
	size := func() float32 { return c.Theme().Space(4) }
	return ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		sin, cos := math.Sincos(float64(degrees) * math.Pi / 180)
		at := func(x, y float32) (float32, float32) {
			return r.X + r.W/2 + x*float32(cos) - y*float32(sin), r.Y + r.H/2 + x*float32(sin) + y*float32(cos)
		}
		d := r.W / 8
		var path ui.Path
		path.MoveTo(at(-d, -2*d)).LineTo(at(d, 0)).LineTo(at(-d, 2*d))
		p.StrokePath(&path, 1.5, style.Palette.TextMuted)
	})
}
