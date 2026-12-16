package design

import (
	"fmt"
	"math"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func MotionState(c *ui.Context) *MotionConfig {
	if c == nil {
		cfg := DefaultMotionConfig()
		return &cfg
	}
	root := c.Root()
	if !root.Valid() {
		cfg := DefaultMotionConfig()
		return &cfg
	}
	return ui.Local(root, "design.motion.config", DefaultMotionConfig)
}

func SetMotionInstant(c *ui.Context, instant bool) {
	MotionState(c).Instant = instant
}

func MotionInstant(c *ui.Context) bool {
	return MotionState(c).Instant
}

func SetMotionPlayback(c *ui.Context, playback float64) {
	MotionState(c).Playback = playback
}

func BumpMotionEpoch(c *ui.Context, k MotionKind) {
	if k >= 0 && k < MotionKindCount {
		MotionState(c).Epochs[k]++
	}
}

func MotionDuration(c *ui.Context, d time.Duration) time.Duration {
	cfg := MotionState(c)
	if cfg.Instant {
		return time.Millisecond
	}
	if cfg.Playback > 0 {
		return max(time.Duration(float64(d)/cfg.Playback), time.Millisecond)
	}
	return max(d, time.Millisecond)
}

func MotionAnimated(c *ui.Context) bool {
	return !MotionInstant(c) && (c == nil || !c.Preferences().ReduceMotion)
}

func (k MotionKind) Tokens(c *ui.Context) MotionTokenSet {
	return MotionState(c).Tokens[k]
}

func (k MotionKind) TimeScale(c *ui.Context) float64 {
	cfg := MotionState(c)
	if s := cfg.Tokens[k].Speed * cfg.Playback; s > 0 {
		return 1 / s
	}
	return 1
}

func (k MotionKind) Dur(c *ui.Context, d time.Duration) time.Duration {
	return time.Duration(float64(d) * k.TimeScale(c))
}

func (k MotionKind) Curve(c *ui.Context, d time.Duration, ease ui.Easing) ui.Animation {
	return ui.Animation{Duration: max(k.Dur(c, d), time.Millisecond), Ease: ease}
}

func (k MotionKind) Spring(c *ui.Context, stiffness, damping float64) ui.Animation {
	m := k.TimeScale(c)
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

func PanelSpring(c *ui.Context) ui.Animation {
	tk := MotionPanel.Tokens(c)
	k, d := SpringFromRatio(tk.DampingRatio, tk.Duration)
	return MotionPanel.Spring(c, k, d)
}

type ViewSwap struct {
	dir        float32
	horizontal bool
	animate    bool
}

type viewSwapState struct {
	key     string
	order   int
	dir     float32
	animate string
	epoch   int
}

func BeginViewSwap(c *ui.Context, host ui.Element, key string, order int, horizontal bool) ViewSwap {
	cfg := MotionState(c)
	fresh := host.Bounds() == (ui.Rect{})
	st := ui.Local(host, "motion.swap", func() viewSwapState {
		return viewSwapState{key: key, order: order, dir: 1, epoch: cfg.Epochs[MotionPage]}
	})
	if st == nil {
		return ViewSwap{dir: 1, horizontal: horizontal}
	}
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
	m := ui.Motion{Opacity: 0}
	if horizontal {
		m.X = -st.dir * off
	} else {
		m.Y = -st.dir * off
	}
	host.ChildExit(m)
	return ViewSwap{dir: st.dir, horizontal: horizontal, animate: st.animate == key}
}

func (s ViewSwap) Enter(c *ui.Context, el ui.Element) ui.Element {
	k := MotionPage
	tk := k.Tokens(c)
	el.Transition(ExitTransition(c, k, ui.Motion{Opacity: 0}))
	if !s.animate {
		return el
	}
	e := Entrance{Kind: k, Move: k.Curve(c, tk.Duration, MotionEaseOut), Fade: k.Curve(c, tk.Fade, ui.EaseOut)}
	off := s.dir * float32(tk.Offset)
	if s.horizontal {
		e.X = off
	} else {
		e.Y = off
	}
	return e.Play(c, el)
}

func TabPanel(c *ui.Context, key string, index int, gap float32, fn func()) {
	host := ui.Column(c.Key(key + "-panels")).FillWidth().MinWidth(0)
	swap := BeginViewSwap(c, host, fmt.Sprint(index), index, true)
	host.Children(func() {
		panel := ui.Column(c.Key(fmt.Sprintf("%s-panel-%d", key, index))).FillWidth().Gap(gap)
		swap.Enter(c, panel)
		panel.Children(fn)
	})
}

type StaggerList struct {
	c     *ui.Context
	count *int
	fresh bool
	gap   float32
	n     int
}

func BeginStaggerList(c *ui.Context, host ui.Element, gap float32) *StaggerList {
	count := ui.Local(host, "motion.list.count", func() int { return 0 })
	fresh := host.Bounds() == (ui.Rect{}) || count == nil || *count == 0
	return &StaggerList{c: c, count: count, fresh: fresh, gap: gap}
}

func (l *StaggerList) Item(key string, fn func()) {
	if MotionInstant(l.c) {
		el := ui.Column(l.c.Key(key)).FillWidth().Gap(l.gap)
		el.Children(fn)
		l.n++
		return
	}
	k := MotionList
	tk := k.Tokens(l.c)
	tr := ui.ElementTransition{
		Duration: k.Dur(l.c, tk.Duration), Ease: MotionEaseOut, Position: true,
		ExitDuration: k.Dur(l.c, tk.Exit), ExitEase: MotionEaseIn,
		Exit: &ui.Motion{Collapse: true},
	}
	e := Entrance{Kind: k, Move: k.Curve(l.c, tk.Duration, MotionEaseOut), Fade: k.Curve(l.c, tk.Fade, ui.EaseOut)}
	if l.fresh {
		e.Y = float32(tk.Offset)
		e.Delay = time.Duration(min(l.n, 8)) * tk.Stagger
	} else {
		tr.Enter = &ui.Motion{Collapse: true}
		e.Delay = tk.Duration / 2
	}
	el := ui.Column(l.c.Key(key)).FillWidth().Gap(l.gap).Transition(tr)
	e.Play(l.c, el)
	el.Children(fn)
	l.n++
}

func (l *StaggerList) End() {
	if l.count != nil {
		*l.count = l.n
	}
}

func FoldKeyed(c *ui.Context, key, title string, fn func()) {
	FoldKeyedWith(c, key, title, false, false, fn)
}

func FoldKeyedWith(c *ui.Context, key, title string, compact, withDivider bool, fn func()) {
	instant := !MotionAnimated(c)
	container := ui.Column(c.Key(key)).FillWidth().MinWidth(0).Shrink(0).Transition(SizeHeightTransition(c))
	open := ui.Local(container, "open", func() bool { return false })
	container.Children(func() {
		renderFoldTrigger(c, open, title, compact, instant)
		if !*open {
			return
		}
		renderFoldPanel(c, compact, withDivider, instant, fn)
	})
}

func renderFoldTrigger(c *ui.Context, open *bool, title string, compact, instant bool) {
	theme, t := c.Theme(), TokensOf(c)
	k := MotionAccordion
	tk := k.Tokens(c)
	p := ui.CollapsibleBase(c, open)
	trigger := p.Trigger.AlignSelf(ui.Start).MaxWidthPercent(100).MinWidth(0).AlignItems(ui.Center).Label(title)
	if compact {
		trigger.Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact, t.Space.Inset.ControlY, t.Space.Inset.ControlY).Radius(t.Radius.SM)
		if trigger.Hovered() {
			trigger.Background(t.Color.SurfaceHover)
		}
	} else {
		trigger.Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact, t.Space.Inset.ControlY, t.Space.Inset.ControlY).Radius(theme.Radius)
	}
	turn := float32(0)
	if *open {
		turn = 1
	}
	if !instant {
		turn = trigger.AnimateTo("motion.chevron", turn, k.Curve(c, tk.Duration, MotionEaseOut))
	}
	var titleEl ui.Element
	titleSize, titleWeight := t.Type.Body, 400
	trigger.Children(func() {
		if compact {
			fg := t.Color.FgSecondary
			if trigger.Hovered() || *open {
				fg = t.Color.FgPrimary
			}
			titleSize, titleWeight = t.Type.Caption, 500
			titleEl = ui.Text(c, title).FontSize(t.Type.Caption).FontWeight(500).FontFeatures("tnum").TextColor(fg).MinWidth(0).SingleLine()
		} else {
			titleEl = components.Text(c, title).FontFeatures("tnum").MinWidth(0).SingleLine()
		}
		FoldArrow(c, 90*turn)
	})
	TooltipOnParentIfTruncated(c, trigger, titleEl, title, title, TooltipStyleOptions{
		FontSize:   titleSize,
		FontWeight: titleWeight,
	})
}

func renderFoldPanel(c *ui.Context, compact, withDivider, instant bool, fn func()) {
	t := TokensOf(c)
	k := MotionAccordion
	tk := k.Tokens(c)
	panel := ui.Column(c.Key("fold-panel")).FillWidth()
	if compact {
		panel.Padding(t.Space.Inset.ControlY, 0, 0, 0).Gap(t.Space.Rel.Tight)
	} else {
		panel.Padding(t.Space.Inset.ControlY, 0, t.Space.Inset.ControlY, t.Space.Inset.ControlY).Gap(t.Space.Rel.Tight)
	}
	if !instant {
		panel.Transition(ui.ElementTransition{
			Duration: k.Dur(c, tk.Duration), Ease: MotionEaseOut,
			ExitDuration: k.Dur(c, tk.Exit), ExitEase: MotionEaseOut,
			Position: true, Height: true,
			Enter: &ui.Motion{Collapse: true}, Exit: &ui.Motion{Collapse: true, Opacity: 0},
		})
	}
	panel.Children(func() {
		if withDivider {
			Divider(c)
		}
		body := ui.Column(c).FillWidth().Gap(t.Space.Rel.Tight)
		Entrance{
			Kind: k, Y: -float32(tk.Offset), Delay: tk.Lag,
			Move: k.Curve(c, tk.Duration-tk.Lag, MotionEaseOut), Fade: k.Curve(c, tk.Fade, ui.EaseOut),
		}.Play(c, body)
		body.Children(fn)
	})
}

func Fold(c *ui.Context, title string, fn func()) {
	FoldKeyed(c, title, title, fn)
}

func FoldArrow(c *ui.Context, degrees float32) ui.Element {
	t := c.Theme()
	return ui.Box(c).Size(t.Space(4), t.Space(4)).Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
		sin, cos := math.Sincos(float64(degrees) * math.Pi / 180)
		at := func(x, y float32) (float32, float32) {
			return r.X + r.W/2 + x*float32(cos) - y*float32(sin), r.Y + r.H/2 + x*float32(sin) + y*float32(cos)
		}
		d := r.W / 8
		var path ui.Path
		path.MoveTo(at(-d, -2*d)).LineTo(at(d, 0)).LineTo(at(-d, 2*d))
		p.StrokePath(&path, 1.5, t.TextMuted)
	})
}
