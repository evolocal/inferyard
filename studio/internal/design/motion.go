package design

import (
	"fmt"
	"math"
	"time"

	s "github.com/egoist/mygo/style"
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
	Squash, Offset, BounceY1, StartScale, DampingRatio, Stiffness, Damping float64
	Duration, Fade, Exit, Lag, Stagger                                     time.Duration
}

const (
	ButtonTransformDuration = 120 * time.Millisecond
	ButtonShadowDuration    = 140 * time.Millisecond
	ButtonColorDuration     = 160 * time.Millisecond
	ToastResizeDuration     = 380 * time.Millisecond
	ToastReducedDuration    = 150 * time.Millisecond
	ToastContentDuration    = 300 * time.Millisecond
	ToastIconExitDuration   = 180 * time.Millisecond
	TabIndicatorDuration    = 180 * time.Millisecond
	StatusDotPulseDuration  = 1400 * time.Millisecond
)

var (
	MotionEaseOut    = ui.CubicBezier(0.22, 1, 0.36, 1)
	MotionEaseIn     = ui.CubicBezier(0.4, 0, 1, 1)
	MotionEaseRecede = ui.CubicBezier(0.2, 0.9, 0.1, 1)
	motionTokens     = [MotionKindCount]MotionTokenSet{
		MotionMenu:      {Squash: 0.86, Offset: 6, BounceY1: 1.45, Duration: 360 * time.Millisecond, Fade: 170 * time.Millisecond, Exit: 150 * time.Millisecond, Lag: 25 * time.Millisecond},
		MotionSubmenu:   {Squash: 0.88, Offset: 8, BounceY1: 1.45, Duration: 360 * time.Millisecond, Fade: 170 * time.Millisecond, Exit: 150 * time.Millisecond, Lag: 25 * time.Millisecond},
		MotionPanel:     {StartScale: 0.94, Offset: 8, DampingRatio: 0.68, Duration: 180 * time.Millisecond, Fade: 80 * time.Millisecond, Exit: 150 * time.Millisecond, Lag: 25 * time.Millisecond},
		MotionPreview:   {StartScale: 0.78, Stiffness: 600, Damping: 26, Fade: 110 * time.Millisecond, Exit: 160 * time.Millisecond, Lag: 60 * time.Millisecond},
		MotionTooltip:   {Offset: 4, StartScale: 0.97, Duration: 140 * time.Millisecond, Fade: 100 * time.Millisecond, Exit: 80 * time.Millisecond},
		MotionAccordion: {Offset: 6, Duration: 280 * time.Millisecond, Fade: 160 * time.Millisecond, Exit: 150 * time.Millisecond, Lag: 40 * time.Millisecond},
		MotionList:      {Offset: 8, Duration: 280 * time.Millisecond, Fade: 160 * time.Millisecond, Exit: 160 * time.Millisecond, Stagger: 30 * time.Millisecond},
		MotionToast:     {Offset: 12, StartScale: 0.96, Stiffness: 600, Damping: 30, Fade: 120 * time.Millisecond, Exit: 160 * time.Millisecond, Lag: 30 * time.Millisecond},
		MotionPage:      {Offset: 8, Duration: 240 * time.Millisecond, Fade: 160 * time.Millisecond, Exit: 120 * time.Millisecond},
		MotionSheet:     {Duration: 240 * time.Millisecond, Fade: 120 * time.Millisecond, Exit: 160 * time.Millisecond, Lag: 30 * time.Millisecond},
	}
)

func SetMotionInstant(instant bool) {
	if st := windowState("design.motion.instant", func() bool { return false }); st != nil {
		*st = instant
	}
}

func MotionInstant() bool {
	if st := windowState("design.motion.instant", func() bool { return false }); st != nil {
		return *st
	}
	return false
}

func MotionDuration(d time.Duration) time.Duration {
	return pick(MotionInstant(), time.Millisecond, max(d, time.Millisecond))
}
func MotionAnimated() bool {
	c := safeCurrentContext()
	return !MotionInstant() && (c == nil || !ui.Untrack(func() bool { return c.Preferences().ReduceMotion }))
}

func (k MotionKind) Tokens() MotionTokenSet            { return motionTokens[k] }
func (k MotionKind) Dur(d time.Duration) time.Duration { return d }
func (k MotionKind) Curve(d time.Duration, ease ui.Easing) ui.Animation {
	return ui.Animation{Duration: max(d, time.Millisecond), Ease: ease}
}
func (k MotionKind) Spring(stiffness, damping float64) ui.Animation {
	return ui.Animation{Spring: ui.SpringOptions{Stiffness: stiffness, Damping: damping}}
}

func MotionBounceEase(y1 float64) ui.Easing { return ui.CubicBezier(0.2, float32(y1), 0.35, 1) }

func SpringFromRatio(ratio float64, land time.Duration) (stiffness, damping float64) {
	ratio = min(max(ratio, 0.05), 0.999)
	root := math.Sqrt(1 - ratio*ratio)
	w := (math.Pi - math.Atan(root/ratio)) / (land.Seconds() * root)
	return w * w, 2 * ratio * w
}

func PanelSpring() ui.Animation {
	tk := MotionPanel.Tokens()
	k, d := SpringFromRatio(tk.DampingRatio, tk.Duration)
	return MotionPanel.Spring(k, d)
}

func ToastSpring() ui.Animation {
	tk := MotionToast.Tokens()
	return MotionToast.Spring(tk.Stiffness, tk.Damping)
}

type Entrance struct {
	Kind         MotionKind
	X, Y, SX, SY float32
	FadeFrom     float32
	Move, Fade   ui.Animation
	Delay        time.Duration
}

func (e Entrance) Play(el ui.Element) ui.Element {
	c := ui.Current()
	if c == nil || !el.Valid() || MotionInstant() {
		return el
	}
	reduced := ui.Untrack(func() bool { return c.Preferences().ReduceMotion })
	tk, move, fade := motionTokens[e.Kind], e.Move, e.Fade
	if move.Duration == 0 && move.Spring == (ui.SpringOptions{}) {
		move = e.Kind.Curve(tk.Duration, MotionEaseOut)
	}
	if fade.Duration == 0 {
		fade = e.Kind.Curve(tk.Fade, ui.EaseOut)
	}
	if !reduced {
		move.Delay, fade.Delay = move.Delay+e.Delay, fade.Delay+e.Delay
	}
	fade.NonMotion = true
	if e.FadeFrom < 1 {
		o := ui.NewAnimated(max(0, e.FadeFrom), fade)
		o.Set(1)
		el.Style(ui.LiveOpacity(o))
	}
	sx, sy := pick(e.SX == 0, float32(1), e.SX), pick(e.SY == 0, float32(1), e.SY)
	if !reduced && (e.X != 0 || e.Y != 0 || sx != 1 || sy != 1) {
		p := ui.NewAnimated(0, move)
		p.Set(1)
		x, y := e.X, e.Y
		el.Style(ui.LivePose(func() s.Transform {
			q := 1 - p.Get()
			if q == 0 {
				return s.Transform{}
			}
			return s.Transform{X: x * q, Y: y * q, ScaleX: max(float32(1e-4), 1-(1-sx)*q), ScaleY: max(float32(1e-4), 1-(1-sy)*q)}
		}))
	}
	return el
}

func ExitTransition(k MotionKind, exit ...s.Attr) s.Attr {
	if MotionInstant() {
		return s.Attr{}
	}
	dur := max(k.Tokens().Exit, time.Millisecond)
	anim := ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: dur, Ease: MotionEaseIn}, ExitDuration: dur, ExitEase: MotionEaseIn, Colors: true, Opacity: true, Pose: true})
	return pick(len(exit) == 0, anim, s.Of(anim, s.Exit(exit...)))
}

type OpenSide struct{ DX, DY float32 }

func AttachedSide(el ui.Element) OpenSide {
	if !el.Valid() {
		return OpenSide{DY: 1}
	}
	switch ui.Untrack(el.AttachedPlacement).Side {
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

func AttachedEntrance(el ui.Element, kind MotionKind, width float32) ui.Element {
	if !el.Valid() {
		return el
	}
	tk, side := kind.Tokens(), AttachedSide(el)
	e := Entrance{Kind: kind, Move: kind.Curve(tk.Duration, MotionBounceEase(1+(tk.BounceY1-1)*float64(min(max((480-width)/240, 0.45), 1))))}
	exitAttrs := []s.Attr{s.Opacity(0), s.Scale(0.96)}
	if kind == MotionSubmenu && side.DX != 0 {
		e.X, e.SX, e.SY, exitAttrs = -side.DX*float32(tk.Offset), float32(tk.Squash), 0.98, append(exitAttrs, s.X(-side.DX*4))
	} else {
		dy := pick(side.DY == 0, float32(1), side.DY)
		e.Y, e.SX, e.SY, exitAttrs = -dy*float32(tk.Offset), 0.96, float32(tk.Squash), append(exitAttrs, s.Y(-dy*4))
	}
	el.Style(ExitTransition(kind, exitAttrs...))
	return e.Play(el)
}

func ContentEntrance(el ui.Element, kind MotionKind, x, y float32) ui.Element {
	tk := kind.Tokens()
	return Entrance{Kind: kind, X: x, Y: y, FadeFrom: 0.72, Delay: tk.Lag, Move: kind.Curve(max(tk.Duration, 240*time.Millisecond)-tk.Lag, MotionEaseOut), Fade: kind.Curve(tk.Fade, ui.EaseOut)}.Play(el)
}

func recedeCountSignal() *ui.Signal[int] {
	if slot := windowState("design.motion.recede", func() *ui.Signal[int] { return ui.NewSignal(0).OwnedWrite() }); slot != nil {
		return *slot
	}
	return nil
}

func RequestRecede() {
	if cnt := recedeCountSignal(); cnt != nil {
		cnt.Set(cnt.Peek() + 1)
		ui.OnCleanup(func() { cnt.Set(max(0, cnt.Peek()-1)) })
	}
}

func ApplyRecede(root ui.Element) {
	c, cnt := ui.Current(), recedeCountSignal()
	if c == nil || !root.Valid() || MotionInstant() || cnt == nil {
		return
	}
	anim := ui.NewAnimated(pick(cnt.Peek() > 0, float32(1), float32(0)), ui.Animation{Duration: MotionDuration(240 * time.Millisecond), Ease: MotionEaseRecede})
	inited := false
	ui.Watch(func() bool { return cnt.Get() > 0 }, func(want, _ bool) {
		if !inited {
			inited = true
			return
		}
		anim.Animate(pick(want, float32(1), float32(0)), ui.Animation{Duration: MotionDuration(pick(want, 360*time.Millisecond, 240*time.Millisecond)), Ease: MotionEaseRecede})
	})
	root.Style(ui.LivePose(func() s.Transform {
		if r := anim.Get(); !c.Preferences().ReduceMotion && r > 0.001 {
			return s.Transform{Scale: 1 - 0.05*r}
		}
		return s.Transform{}
	})).Blur(func() float64 {
		if r := anim.Get(); !c.Preferences().ReduceMotion && r > 0.001 {
			return float64(4 * r)
		}
		return 0
	})
}

func TooltipTransition(reduced bool) s.Attr {
	if MotionInstant() {
		return s.Attr{}
	}
	tk := MotionTooltip.Tokens()
	return s.Of(ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: tk.Duration, Ease: MotionEaseOut}, ExitDuration: tk.Exit, ExitEase: MotionEaseIn, Position: !reduced, Colors: reduced, Opacity: true, Pose: !reduced}), s.Exit(s.Opacity(0), s.Scale(0.97)))
}

func TooltipEntrance(tip ui.Element) ui.Element {
	if !tip.Valid() {
		return tip
	}
	tk, side := MotionTooltip.Tokens(), AttachedSide(tip)
	sc := float32(tk.StartScale)
	return Entrance{Kind: MotionTooltip, X: -side.DX * float32(tk.Offset), Y: -side.DY * float32(tk.Offset), SX: sc, SY: sc, Move: MotionTooltip.Curve(tk.Duration, MotionEaseOut), Fade: MotionTooltip.Curve(tk.Fade, ui.EaseOut)}.Play(tip)
}

func ScrimTransition(k MotionKind) s.Attr {
	if MotionInstant() {
		return s.Attr{}
	}
	tk := k.Tokens()
	return s.Of(ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: max(2*tk.Fade, 180*time.Millisecond), Ease: MotionEaseOut}, ExitDuration: tk.Exit, ExitEase: MotionEaseIn, Colors: true, Opacity: true}), s.Enter(s.Opacity(0)), s.Exit(s.Opacity(0)))
}

func PreviewControlsEntrance(el ui.Element) ui.Element {
	tk := MotionPreview.Tokens()
	return Entrance{Kind: MotionPreview, SX: 0.7, SY: 0.7, Delay: tk.Lag, Move: MotionPreview.Spring(640, 38), Fade: MotionPreview.Curve(tk.Fade, ui.EaseOut)}.Play(el)
}

func SheetEntrance(panel ui.Element, width float32) ui.Element {
	if !panel.Valid() {
		return panel
	}
	tk := MotionSheet.Tokens()
	if MotionAnimated() {
		panel.Style(ExitTransition(MotionSheet, s.Opacity(1), s.X(width)))
	} else {
		panel.Style(ExitTransition(MotionSheet, s.Opacity(0)))
	}
	return Entrance{Kind: MotionSheet, X: width, FadeFrom: 0.4, Move: MotionSheet.Curve(tk.Duration, MotionEaseOut), Fade: MotionSheet.Curve(tk.Fade, ui.EaseOut)}.Play(panel)
}

func EdgeEntrance(el ui.Element, dir float32) ui.Element {
	tk := MotionToast.Tokens()
	sc := float32(tk.StartScale)
	return Entrance{Kind: MotionToast, Y: dir * float32(tk.Offset), SX: sc, SY: sc, Move: ToastSpring(), Fade: MotionToast.Curve(tk.Fade, ui.EaseOut)}.Play(el)
}

type (
	ViewSwap struct {
		dir                 float32
		horizontal, animate bool
	}
	viewSwapKey struct {
		kind, slot string
	}
	viewSwapState struct {
		key    string
		order  int
		dir    float32
		inited bool
	}
	staggerListKey   struct{ key string }
	staggerListState struct {
		mounted  bool
		seenKeys map[string]struct{}
	}
	StaggerList struct {
		state              *staggerListState
		fresh, settledOnly bool
		gap                float32
		n                  int
		curKeys            map[string]struct{}
	}
	foldOpenKey struct{ key string }
	foldState   struct {
		open         *ui.Signal[bool]
		animatedOpen bool
	}
)

func BeginViewSwapKeyed(slot, key string, order int, horizontal bool) ViewSwap {
	return beginViewSwap(viewSwapKey{"swap", slot}, key, order, horizontal)
}

func beginViewSwap(slotKey viewSwapKey, key string, order int, horizontal bool) ViewSwap {
	st := windowState(slotKey, func() viewSwapState { return viewSwapState{key: key, order: order, dir: 1} })
	if st == nil {
		return ViewSwap{dir: 1, horizontal: horizontal}
	}
	fresh, animate := !st.inited, false
	st.inited = true
	if st.key != key {
		st.dir, st.key, st.order, animate = pick(order < st.order, float32(-1), float32(1)), key, order, !fresh
	}
	return ViewSwap{dir: st.dir, horizontal: horizontal, animate: animate}
}

func (vs ViewSwap) Enter(el ui.Element) ui.Element {
	if !el.Valid() || !vs.animate {
		return el
	}
	tk := MotionPage.Tokens()
	e := Entrance{Kind: MotionPage, Move: MotionPage.Curve(tk.Duration, MotionEaseOut), Fade: MotionPage.Curve(tk.Fade, ui.EaseOut)}
	if vs.horizontal {
		e.X = vs.dir * float32(tk.Offset)
	} else {
		e.Y = vs.dir * float32(tk.Offset)
	}
	return e.Play(el)
}

func TabPanel(key string, index int, gap float32, fn func()) {
	swap := beginViewSwap(viewSwapKey{"tab", key}, fmt.Sprint(index), index, true)
	ui.Column().Key(key+"-panels").Style(s.Width(s.Fill), s.MinWidth(0)).Children(func() {
		panel := ui.Column().Key(fmt.Sprintf("%s-panel-%d", key, index)).Style(s.Width(s.Fill), s.Gap(gap))
		swap.Enter(panel).Children(fn)
	})
}

func BeginStaggerListKeyed(key string, gap float32) *StaggerList {
	if key == "" {
		return &StaggerList{gap: gap, settledOnly: true}
	}
	st := windowState(staggerListKey{key}, func() staggerListState { return staggerListState{} })
	if st == nil {
		return &StaggerList{gap: gap, settledOnly: true}
	}
	return &StaggerList{state: st, fresh: !st.mounted || len(st.seenKeys) == 0, gap: gap, curKeys: map[string]struct{}{}}
}

func (l *StaggerList) Item(key string, fn func()) {
	if l.curKeys != nil {
		l.curKeys[key] = struct{}{}
	}
	l.n++
	if MotionInstant() {
		ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(l.gap)).Children(fn)
		return
	}
	tk, animated := MotionList.Tokens(), MotionAnimated()
	attrs := []s.Attr{s.Width(s.Fill), s.Gap(l.gap)}
	if animated {
		attrs = append(attrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: tk.Duration, Ease: MotionEaseOut}, ExitDuration: tk.Exit, ExitEase: MotionEaseIn, Position: true}), s.Exit(s.Collapse(true)))
	}
	if l.settledOnly || (l.state != nil && !l.fresh && func() bool { _, ok := l.state.seenKeys[key]; return ok }()) {
		ui.Column().Key(key).Style(attrs...).Children(fn)
		return
	}
	e := Entrance{Kind: MotionList, Move: MotionList.Curve(tk.Duration, MotionEaseOut), Fade: MotionList.Curve(tk.Fade, ui.EaseOut)}
	if l.fresh {
		e.Y, e.Delay = float32(tk.Offset), time.Duration(min(l.n-1, 8))*tk.Stagger
	} else if animated {
		attrs, e.Delay = append(attrs, s.Enter(s.Collapse(true))), tk.Duration/2
	}
	e.Play(ui.Column().Key(key).Style(attrs...)).Children(fn)
}

func (l *StaggerList) End() {
	if l.state != nil {
		l.state.mounted = len(l.curKeys) > 0
		l.state.seenKeys = pick(l.state.mounted, l.curKeys, nil)
	}
}

func Fold(title string, fn func())           { FoldKeyed(title, title, fn) }
func FoldKeyed(key, title string, fn func()) { FoldKeyedWith(key, title, false, false, fn) }
func FoldKeyedWith(key, title string, compact, withDivider bool, fn func()) {
	c, t, instant := ui.Current(), TokensOf(), !MotionAnimated()
	tk := MotionAccordion.Tokens()
	st := windowState(foldOpenKey{key}, func() foldState { return foldState{open: ui.NewSignal(false)} })
	if st == nil {
		st = &foldState{open: ui.NewSignal(false)}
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
	ui.Column().Key(key).Style(s.Width(s.Fill), s.MinWidth(0), s.NoShrink(true), SizeHeightTransition()).Children(func() {
		ta := []s.Attr{s.AlignSelf(s.Start), s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)}
		if compact {
			ta = append(ta, s.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact, t.Space.Inset.ControlY, t.Space.Inset.ControlY), s.Margin(0, 0, 0, -t.Space.Inset.ControlY), s.Radius(t.Radius.SM), s.Hover(s.Background(t.Color.SurfaceHover)))
		} else {
			ta = append(ta, s.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact, t.Space.Inset.ControlY, 0), s.Radius(func() float32 { return c.Theme().Radius }))
		}
		trigger := ui.CollapsibleBase(open).Trigger.Group().Style(ta...).Label(title)
		targetDeg := func() float32 { return pick(open.Get(), float32(90), float32(0)) }
		var deg *ui.Animated
		if !instant {
			deg = ui.AnimateTo(targetDeg, MotionAccordion.Curve(tk.Duration, MotionEaseOut))
		}
		var titleEl ui.Element
		trigger.Children(func() {
			if compact {
				titleEl = ui.Text(title).Style(s.FontSize(t.Type.Caption), s.FontWeight(500), s.FontFeatures("tnum"), s.TextColor(t.Color.FgSecondary), s.When(open, s.TextColor(t.Color.FgPrimary)), s.GroupHover(s.TextColor(t.Color.FgPrimary)), s.MinWidth(0), s.SingleLine(true))
			} else {
				titleEl = ui.Text(title).Style(s.FontFeatures("tnum"), s.MinWidth(0), s.SingleLine(true))
			}
			if deg != nil {
				FoldArrow(0).Style(ui.LivePose(ui.AnimatedPose{Rotate: deg}))
			} else {
				FoldArrow(0).Style(s.Rotate(targetDeg))
			}
		})
		TooltipOnParentIfTruncated(trigger, titleEl, title, title, TooltipStyleOptions{FontSize: pick(compact, t.Type.Caption, t.Type.Body), FontWeight: pick(compact, 500, 400)})
		ui.Show(open, func() {
			animEnter := !st.animatedOpen
			st.animatedOpen = true
			attrs := []s.Attr{s.Width(s.Fill), s.Overflow(s.Clip), pick(compact, s.Padding(t.Space.Inset.ControlY, 0, 0, 0), s.Padding(t.Space.Inset.ControlY, 0, t.Space.Inset.ControlY, t.Space.Inset.ControlY)), s.Gap(t.Space.Rel.Tight)}
			if !instant {
				attrs = append(attrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: tk.Duration, Ease: MotionEaseOut}, ExitDuration: tk.Exit, ExitEase: MotionEaseIn, Position: true, Height: true, Opacity: true}), s.Exit(s.Collapse(true), s.Opacity(0)))
				if animEnter {
					attrs = append(attrs, s.Enter(s.Collapse(true)))
				}
			}
			ui.Column().Key("fold-panel").Style(attrs...).Children(func() {
				if withDivider {
					Divider()
				}
				body := ui.Column().Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Tight))
				if animEnter {
					Entrance{Kind: MotionAccordion, Y: -float32(tk.Offset), Delay: tk.Lag, Move: MotionAccordion.Curve(tk.Duration-tk.Lag, MotionEaseOut), Fade: MotionAccordion.Curve(tk.Fade, ui.EaseOut)}.Play(body)
				}
				body.Children(fn)
			})
		})
	})
}

func FoldArrow(degrees float32) ui.Element {
	sz := func() float32 { return ui.Current().Theme().Space(4) }
	return ui.Box().Style(s.Width(sz), s.Height(sz), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		sin, cos := math.Sincos(float64(degrees) * math.Pi / 180)
		at := func(x, y float32) (float32, float32) {
			return r.X + r.W/2 + x*float32(cos) - y*float32(sin), r.Y + r.H/2 + x*float32(sin) + y*float32(cos)
		}
		d := r.W / 8
		var path ui.Path
		path.MoveTo(at(-d, -2*d)).LineTo(at(d, 0)).LineTo(at(-d, 2*d))
		p.StrokePath(&path, 1.5, s.Palette.TextMuted)
	})
}
