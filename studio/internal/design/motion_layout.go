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
	viewSwapNamedKey struct{ slot string }
	tabPanelSwapKey  struct{ key string }
	staggerListKey   struct{ key string }
	foldOpenKey      struct{ key string }
)

type viewSwapState struct {
	key    string
	order  int
	dir    float32
	epoch  int
	inited bool
}

func BeginViewSwapKeyed(slot, key string, order int, horizontal bool) ViewSwap {
	return beginViewSwapWithKey(viewSwapNamedKey{slot: slot}, key, order, horizontal)
}

func beginViewSwapWithKey(slotKey any, key string, order int, horizontal bool) ViewSwap {
	cfg := MotionState()
	st := windowState(slotKey, func() viewSwapState {
		return viewSwapState{key: key, order: order, dir: 1, epoch: cfg.Epochs[MotionPage]}
	})
	if st == nil {
		return ViewSwap{dir: 1, horizontal: horizontal}
	}
	fresh := !st.inited
	st.inited = true
	animate := false
	if st.key != key {
		st.dir = 1
		if order < st.order {
			st.dir = -1
		}
		st.key, st.order = key, order
		if !fresh {
			animate = true
		}
	}
	if st.epoch != cfg.Epochs[MotionPage] {
		st.epoch = cfg.Epochs[MotionPage]
		animate = true
	}
	return ViewSwap{dir: st.dir, horizontal: horizontal, animate: animate}
}

func (s ViewSwap) Enter(el ui.Element) ui.Element {
	if !el.Valid() || !s.animate {
		return el
	}
	k := MotionPage
	tk := k.Tokens()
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
	swap := beginViewSwapWithKey(tabPanelSwapKey{key: key}, fmt.Sprint(index), index, true)
	host.Children(func() {
		panel := ui.Column().Key(fmt.Sprintf("%s-panel-%d", key, index)).Style(style.Width(style.Fill), style.Gap(gap))
		swap.Enter(panel)
		panel.Children(fn)
	})
}

type staggerListState struct {
	mounted  bool
	seenKeys map[string]struct{}
}

type StaggerList struct {
	state       *staggerListState
	fresh       bool
	settledOnly bool
	gap         float32
	n           int
	curKeys     map[string]struct{}
}

func BeginStaggerListKeyed(key string, gap float32) *StaggerList {
	if key == "" {
		return &StaggerList{gap: gap, settledOnly: true}
	}
	st := windowState(staggerListKey{key: key}, func() staggerListState {
		return staggerListState{}
	})
	if st == nil {
		return &StaggerList{gap: gap, settledOnly: true}
	}
	fresh := !st.mounted || len(st.seenKeys) == 0
	return &StaggerList{
		state:   st,
		fresh:   fresh,
		gap:     gap,
		curKeys: make(map[string]struct{}),
	}
}

func (l *StaggerList) Item(key string, fn func()) {
	if l.curKeys != nil {
		l.curKeys[key] = struct{}{}
	}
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
	if l.settledOnly {
		el := ui.Column().Key(key).Style(attrs...)
		el.Children(fn)
		l.n++
		return
	}
	if l.state != nil && !l.fresh {
		if _, seen := l.state.seenKeys[key]; seen {
			el := ui.Column().Key(key).Style(attrs...)
			el.Children(fn)
			l.n++
			return
		}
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
	if l.state == nil {
		return
	}
	if len(l.curKeys) == 0 {
		l.state.mounted = false
		l.state.seenKeys = nil
	} else {
		l.state.mounted = true
		l.state.seenKeys = l.curKeys
	}
}
