package design

import (
	"fmt"
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type MotionKind int

const (
	MotionMenu MotionKind = iota
	MotionSubmenu
	MotionPanel
	MotionPreview
	MotionTooltip
	MotionAccordion
	MotionList
	MotionToast
	MotionPage
	MotionSheet
	MotionKindCount
)

type MotionTokenSet struct {
	Speed        float64
	Squash       float64
	Offset       float64
	BounceY1     float64
	StartScale   float64
	DampingRatio float64
	Stiffness    float64
	Damping      float64
	Duration     time.Duration
	Fade         time.Duration
	Exit         time.Duration
	Lag          time.Duration
	Stagger      time.Duration
}

type MotionConfig struct {
	Tokens   [MotionKindCount]MotionTokenSet
	Playback float64
	Instant  bool
	Epochs   [MotionKindCount]int
}

func DefaultMotionTokens() [MotionKindCount]MotionTokenSet {
	ms := func(v int) time.Duration { return time.Duration(v) * time.Millisecond }
	return [MotionKindCount]MotionTokenSet{
		MotionMenu:      {Speed: 1, Squash: 0.86, Offset: 6, BounceY1: 1.45, Duration: ms(360), Fade: ms(170), Exit: ms(150), Lag: ms(25)},
		MotionSubmenu:   {Speed: 1, Squash: 0.88, Offset: 8, BounceY1: 1.45, Duration: ms(360), Fade: ms(170), Exit: ms(150), Lag: ms(25)},
		MotionPanel:     {Speed: 1, StartScale: 0.94, Offset: 8, DampingRatio: 0.68, Duration: ms(180), Fade: ms(80), Exit: ms(150), Lag: ms(25)},
		MotionPreview:   {Speed: 1, StartScale: 0.78, Stiffness: 600, Damping: 26, Fade: ms(110), Exit: ms(160), Lag: ms(60)},
		MotionTooltip:   {Speed: 1, Offset: 4, StartScale: 0.97, Duration: ms(140), Fade: ms(100), Exit: ms(80)},
		MotionAccordion: {Speed: 1, Offset: 6, Duration: ms(280), Fade: ms(160), Exit: ms(200), Lag: ms(40)},
		MotionList:      {Speed: 1, Offset: 8, Duration: ms(280), Fade: ms(160), Exit: ms(160), Stagger: ms(30)},
		MotionToast:     {Speed: 1, Offset: 12, StartScale: 0.96, Stiffness: 600, Damping: 30, Fade: ms(120), Exit: ms(160), Lag: ms(30)},
		MotionPage:      {Speed: 1, Offset: 8, Duration: ms(240), Fade: ms(160), Exit: ms(120)},
		MotionSheet:     {Speed: 1, Duration: ms(240), Fade: ms(120), Exit: ms(160), Lag: ms(30)},
	}
}

func DefaultMotionConfig() MotionConfig {
	return MotionConfig{
		Tokens:   DefaultMotionTokens(),
		Playback: 1.0,
	}
}

const (
	ButtonTransformDuration   = 120 * time.Millisecond
	ButtonShadowDuration      = 140 * time.Millisecond
	ButtonColorDuration       = 160 * time.Millisecond
	NotifStackCardDuration    = 560 * time.Millisecond
	ToastResizeDuration       = 380 * time.Millisecond
	ToastReducedDuration      = 150 * time.Millisecond
	ToastContentDuration      = 300 * time.Millisecond
	ToastIconExitDuration     = 180 * time.Millisecond
	TabIndicatorDuration      = 180 * time.Millisecond
	StatusDotPulseDuration    = 1400 * time.Millisecond
	InstallBadgePulseDuration = 1800 * time.Millisecond
)

var (
	MotionEaseOut    = ui.CubicBezier(0.22, 1, 0.36, 1)
	MotionEaseIn     = ui.CubicBezier(0.4, 0, 1, 1)
	MotionEaseRecede = ui.CubicBezier(0.2, 0.9, 0.1, 1)
)

func MotionState() *MotionConfig {
	if cfg := windowState("design.motion.config", DefaultMotionConfig); cfg != nil {
		return cfg
	}
	cfg := DefaultMotionConfig()
	return &cfg
}

func SetMotionInstant(instant bool) {
	MotionState().Instant = instant
}

func MotionInstant() bool {
	return MotionState().Instant
}

func SetMotionPlayback(playback float64) {
	MotionState().Playback = playback
}

func BumpMotionEpoch(k MotionKind) {
	if k >= 0 && k < MotionKindCount {
		MotionState().Epochs[k]++
	}
}

func MotionDuration(d time.Duration) time.Duration {
	cfg := MotionState()
	if cfg.Instant {
		return time.Millisecond
	}
	if cfg.Playback > 0 {
		return max(time.Duration(float64(d)/cfg.Playback), time.Millisecond)
	}
	return max(d, time.Millisecond)
}

func MotionAnimated() bool {
	c := ui.Current()
	return !MotionInstant() && (c == nil || !ui.Untrack(func() bool { return c.Preferences().ReduceMotion }))
}

func (k MotionKind) Tokens() MotionTokenSet {
	return MotionState().Tokens[k]
}

func (k MotionKind) TimeScale() float64 {
	cfg := MotionState()
	if s := cfg.Tokens[k].Speed * cfg.Playback; s > 0 {
		return 1 / s
	}
	return 1
}

func (k MotionKind) Dur(d time.Duration) time.Duration {
	return time.Duration(float64(d) * k.TimeScale())
}

func (k MotionKind) Curve(d time.Duration, ease ui.Easing) ui.Animation {
	return ui.Animation{Duration: max(k.Dur(d), time.Millisecond), Ease: ease}
}

func (k MotionKind) Spring(stiffness, damping float64) ui.Animation {
	m := k.TimeScale()
	return ui.Animation{Spring: ui.SpringOptions{Stiffness: stiffness / (m * m), Damping: damping / m}}
}

func MotionBounceEase(y1 float64) ui.Easing { return ui.CubicBezier(0.2, float32(y1), 0.35, 1) }

func SpringFromRatio(ratio float64, land time.Duration) (stiffness, damping float64) {
	ratio = min(max(ratio, 0.05), 0.999)
	root := math.Sqrt(1 - ratio*ratio)
	wd := (math.Pi - math.Atan(root/ratio)) / land.Seconds()
	w := wd / root
	return w * w, 2 * ratio * w
}

func BezierPeak(x1, y1, x2 float64) (peak, at float64) {
	peak, at = 1, 1
	for i := 0; i <= 400; i++ {
		s := float64(i) / 400
		u := 1 - s
		x := 3*u*u*s*x1 + 3*u*s*s*x2 + s*s*s
		y := 3*u*u*s*y1 + 3*u*s*s + s*s*s
		if y > peak {
			peak, at = y, x
		}
	}
	return peak, at
}

func SpringPeak(stiffness, damping float64) (peak float64, at time.Duration) {
	o := ui.SpringOptions{Stiffness: stiffness, Damping: damping}
	peak = 1
	for t := time.Duration(0); t <= 1500*time.Millisecond; t += 2 * time.Millisecond {
		if v := o.Progress(t); v > peak {
			peak, at = v, t
		}
	}
	return peak, at
}

func PanelSpring() ui.Animation {
	tk := MotionPanel.Tokens()
	k, d := SpringFromRatio(tk.DampingRatio, tk.Duration)
	return MotionPanel.Spring(k, d)
}

type ViewSwap struct {
	dir        float32
	horizontal bool
	animate    bool
}

type (
	viewSwapSlotKey    struct{ host ui.Element }
	viewSwapNamedKey   struct{ slot string }
	tabPanelSwapKey    struct{ key string }
	staggerListSlotKey struct{ host ui.Element }
	foldOpenKey        struct{ key string }
)

type viewSwapState struct {
	key     string
	order   int
	dir     float32
	animate string
	epoch   int
	inited  bool
}

func BeginViewSwap(host ui.Element, key string, order int, horizontal bool) ViewSwap {
	slotKey := viewSwapSlotKey{host: host}
	deleteCurrentWindowStateOnCleanup(slotKey)
	return beginViewSwapWithKey(slotKey, host, key, order, horizontal)
}

func BeginViewSwapKeyed(slot string, host ui.Element, key string, order int, horizontal bool) ViewSwap {
	return beginViewSwapWithKey(viewSwapNamedKey{slot: slot}, host, key, order, horizontal)
}

func beginViewSwapWithKey(slotKey any, host ui.Element, key string, order int, horizontal bool) ViewSwap {
	cfg := MotionState()
	st := windowState(slotKey, func() viewSwapState {
		return viewSwapState{key: key, order: order, dir: 1, epoch: cfg.Epochs[MotionPage]}
	})
	if st == nil {
		return ViewSwap{dir: 1, horizontal: horizontal}
	}
	fresh := !st.inited
	st.inited = true
	if st.key != key {
		st.dir = 1
		if order < st.order {
			st.dir = -1
		}
		st.key, st.order = key, order
		if !fresh {
			st.animate = key
		}
	}
	if st.epoch != cfg.Epochs[MotionPage] {
		st.epoch = cfg.Epochs[MotionPage]
		st.animate = key
	}
	off := float32(cfg.Tokens[MotionPage].Offset)
	if horizontal {
		host.ChildExit(style.Opacity(0), style.X(-st.dir*off))
	} else {
		host.ChildExit(style.Opacity(0), style.Y(-st.dir*off))
	}
	return ViewSwap{dir: st.dir, horizontal: horizontal, animate: st.animate == key}
}

func (s ViewSwap) Enter(el ui.Element) ui.Element {
	if !el.Valid() {
		return el
	}
	k := MotionPage
	tk := k.Tokens()
	el.Style(ExitTransition(k, style.Opacity(0)))
	if !s.animate {
		return el
	}
	e := Entrance{Kind: k, Move: k.Curve(tk.Duration, MotionEaseOut), Fade: k.Curve(tk.Fade, ui.EaseOut)}
	off := s.dir * float32(tk.Offset)
	if s.horizontal {
		e.X = off
	} else {
		e.Y = off
	}
	return e.Play(el)
}

func TabPanel(key string, index int, gap float32, fn func()) {
	host := ui.Column().Key(key+"-panels").Style(style.Width(style.Fill), style.MinWidth(0))
	swap := beginViewSwapWithKey(tabPanelSwapKey{key: key}, host, fmt.Sprint(index), index, true)
	host.Children(func() {
		panel := ui.Column().Key(fmt.Sprintf("%s-panel-%d", key, index)).Style(style.Width(style.Fill), style.Gap(gap))
		swap.Enter(panel)
		panel.Children(fn)
	})
}

type StaggerList struct {
	count *int
	fresh bool
	gap   float32
	n     int
}

func BeginStaggerList(host ui.Element, gap float32) *StaggerList {
	slotKey := staggerListSlotKey{host: host}
	count := windowState(slotKey, func() int { return 0 })
	deleteCurrentWindowStateOnCleanup(slotKey)
	fresh := !host.Valid() || host.Bounds() == (ui.Rect{}) || count == nil || *count == 0
	return &StaggerList{count: count, fresh: fresh, gap: gap}
}

func (l *StaggerList) Item(key string, fn func()) {
	if MotionInstant() {
		el := ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(l.gap))
		el.Children(fn)
		l.n++
		return
	}
	k := MotionList
	tk := k.Tokens()
	attrs := []style.Attr{
		style.Width(style.Fill),
		style.Gap(l.gap),
		ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Duration: max(k.Dur(tk.Duration), time.Millisecond), Ease: MotionEaseOut},
			ExitDuration: max(k.Dur(tk.Exit), time.Millisecond),
			ExitEase:     MotionEaseIn,
			Position:     true,
		}),
		style.Exit(style.Collapse(true)),
	}
	e := Entrance{Kind: k, Move: k.Curve(tk.Duration, MotionEaseOut), Fade: k.Curve(tk.Fade, ui.EaseOut)}
	if l.fresh {
		e.Y = float32(tk.Offset)
		e.Delay = time.Duration(min(l.n, 8)) * tk.Stagger
	} else {
		attrs = append(attrs, style.Enter(style.Collapse(true)))
		e.Delay = tk.Duration / 2
	}
	el := ui.Column().Key(key).Style(attrs...)
	e.Play(el)
	el.Children(fn)
	l.n++
}

func (l *StaggerList) End() {
	if l.count != nil {
		*l.count = l.n
	}
}

func FoldKeyed(key, title string, fn func()) {
	FoldKeyedWith(key, title, false, false, fn)
}

func FoldKeyedWith(key, title string, compact, withDivider bool, fn func()) {
	instant := !MotionAnimated()
	container := ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.NoShrink(true), SizeHeightTransition())
	open := ui.NewSignal(false)
	if slot := windowState(foldOpenKey{key: key}, func() *ui.Signal[bool] { return ui.NewSignal(false) }); slot != nil {
		open = *slot
	}
	container.Children(func() {
		renderFoldTrigger(open, title, compact, instant)
		ui.Show(open, func() { renderFoldPanel(compact, withDivider, instant, fn) })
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

func renderFoldPanel(compact, withDivider, instant bool, fn func()) {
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
			style.Enter(style.Collapse(true)),
			style.Exit(style.Collapse(true), style.Opacity(0)),
		)
	}
	panel := ui.Column().Key("fold-panel").Style(attrs...)
	panel.Children(func() {
		if withDivider {
			Divider()
		}
		body := ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight))
		Entrance{
			Kind: k, Y: -float32(tk.Offset), Delay: tk.Lag,
			Move: k.Curve(tk.Duration-tk.Lag, MotionEaseOut), Fade: k.Curve(tk.Fade, ui.EaseOut),
		}.Play(body)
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
