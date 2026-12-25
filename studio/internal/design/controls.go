package design

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func Icon[T *ui.SVG | func() *ui.SVG](source T) ui.Element {
	if fn, ok := any(source).(func() *ui.SVG); ok {
		var svg *ui.SVG
		if fn != nil {
			svg = fn()
		}
		return ui.Icon(svg)
	}
	svg, _ := any(source).(*ui.SVG)
	return ui.Icon(svg)
}

func Text(value string) ui.Element { return ui.Text(value) }

type (
	ButtonVariant   int
	IconButtonStyle int
	ScrollAxes      uint8
)

const (
	ButtonPrimary ButtonVariant = iota
	ButtonSecondary
	ButtonOutline
	ButtonGhost
	ButtonLink
	IconButtonPlain   IconButtonStyle = 0
	IconButtonCompact IconButtonStyle = 1
	ScrollVertical    ScrollAxes      = 0
	ScrollHorizontal  ScrollAxes      = 1
	ScrollBoth        ScrollAxes      = 2
	switchInset                       = float32(2)
	switchDragSlop                    = float32(3)
	switchDuration                    = 200 * time.Millisecond
)

func Button(label string, variant ButtonVariant) ui.Element {
	if variant == ButtonLink {
		return dimmed(ui.Link(label, ""))
	}
	c := ui.Current()
	b := ui.ButtonBase().Style(s.Dynamic(func() s.Attr {
		t := c.Theme()
		bg := pick(variant == ButtonPrimary, s.Palette.Accent, pick(variant == ButtonSecondary, t.Background.Mix(t.Text, .08), s.Transparent))
		fg := pick(variant == ButtonPrimary, s.Palette.AccentText, s.Palette.Text)
		bdr := pick(variant == ButtonPrimary, s.Palette.Accent, pick(variant == ButtonGhost, s.Transparent, s.Palette.Border))
		attrs := []s.Attr{
			s.Padding(t.Space(1), t.Space(3)), s.Radius(t.Radius), s.Background(bg), s.TextColor(fg), s.BorderWidth(1), s.BorderColor(bdr), s.Y(0),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
			s.Pressed(s.Background(s.Palette.SurfacePressed), s.Y(1)),
			s.Disabled(s.Background(bg), s.BorderColor(bdr), s.TextColor(fg), s.Y(0)),
		}
		if tr := ButtonTransition(true); tr != (s.Attr{}) {
			attrs = append(attrs, tr)
		}
		return s.Of(attrs...)
	}))
	if label != "" {
		b.Label(label).Children(func() { Text(label).Style(s.SingleLine(true)) })
	}
	return dimmed(b)
}

func dimmed(e ui.Element) ui.Element { return e.Style(s.Disabled(s.Opacity(0.45))) }

func IconButton(icon *ui.SVG, label string, st IconButtonStyle) ui.Element {
	c := ui.Current()
	sz := func() float32 {
		return pick(st == IconButtonCompact, max(20, c.Theme().Rem(1.25)), max(32, c.Theme().Rem(2)))
	}
	gsz := func() float32 { return pick(st == IconButtonCompact, c.Theme().Rem(.875), c.Theme().Rem(1.25)) }
	attrs := []s.Attr{
		s.Width(sz), s.Height(sz), s.Radius(func() float32 { return c.Theme().Radius }),
		s.Background(s.Transparent), s.TextColor(s.Palette.TextMuted), s.Y(0),
		s.Hover(s.Background(s.Palette.Text.Alpha(0.08)), s.TextColor(s.Palette.Text)),
		s.Pressed(s.Background(s.Palette.Text.Alpha(0.14)), s.TextColor(s.Palette.Text), s.Y(1)),
		s.Disabled(s.Background(s.Transparent), s.TextColor(s.Palette.TextMuted), s.Opacity(0.45), s.Y(0)),
	}
	if tr := ButtonTransition(true); tr != (s.Attr{}) {
		attrs = append(attrs, tr)
	}
	b := ui.ButtonBase().Style(attrs...).Label(label)
	b.Children(func() {
		if _, ok := kubai.NameOf(icon); ok {
			kubai.IconWithHover(func() *ui.SVG { return icon }, gsz(), s.Palette.TextMuted, s.Palette.Text, b)
		} else {
			Icon(icon).Style(s.Width(gsz), s.Height(gsz))
		}
	})
	Tooltip(b, label)
	return b
}

type ScrollViewOptions struct{ Axes ScrollAxes }

func ScrollView(o ScrollViewOptions) ui.Element {
	switch o.Axes {
	case ScrollHorizontal:
		return ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX))
	case ScrollBoth:
		return ui.ScrollView().Style(s.Overflow(s.ScrollBoth))
	default:
		return ui.ScrollView()
	}
}

type (
	NativeSelectOption[T comparable] struct {
		Value    T
		Label    string
		Disabled bool
	}
	SelectParts[T comparable] struct{ *ui.SelectParts[T] }
	TextBoxOptions            struct {
		Multiline, ReadOnly, Password bool
		LeadingIcon                   *ui.SVG
		LeadingText, Placeholder      string
		OnSubmit                      func()
		OnPaste                       func(string) bool
		OnTextKey                     func(ui.TextKey) bool
		MaxLength                     int
		Lines                         [2]int
	}
	SkeletonOptions struct {
		Lines  int
		Avatar bool
		Label  string
	}
)

func (sp *SelectParts[T]) Popup(build func(ui.Element), place ...ui.Placement) {
	c := ui.Current()
	if len(place) == 0 {
		t := TokensOf()
		place = []ui.Placement{{Offset: t.Space.Rel.Atomic, EdgeMargin: t.Space.Rel.Group}}
	}
	sp.SelectParts.Popup(func(panel ui.Element) {
		panel.Style(s.Dynamic(func() s.Attr {
			t := TokensOf()
			dark, hc := c.Theme().Dark, c.Preferences().HighContrast
			bdr := pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)
			return s.Of(
				s.Padding(t.Space.Inset.ControlY),
				s.Radius(t.Radius.Surface),
				s.Background(t.Color.Elevated),
				s.BorderWidth(1),
				s.BorderColor(bdr),
				s.TextColor(t.Color.FgPrimary),
				FloatingMenuShadow(dark, hc),
			)
		}))
		if build != nil {
			build(panel)
		}
	}, place...)
}

func (sp *SelectParts[T]) Item(value T) ui.Element {
	return sp.SelectParts.Item(value).Style(s.Dynamic(func() s.Attr {
		t := TokensOf()
		itemRad := ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
		attrs := []s.Attr{
			s.MinHeight(t.Control.MD),
			s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
			s.Radius(itemRad),
			s.Background(s.Transparent),
			s.TextColor(t.Color.FgPrimary),
			s.Hover(s.Background(t.Color.SurfaceHover)),
			s.Focused(s.Background(t.Color.SurfaceHover)),
			s.Pressed(s.Background(t.Color.SurfacePressed)),
			s.Checked(s.Background(t.Color.AccentSelection)),
			s.Disabled(s.Background(s.Transparent), s.Opacity(0.45)),
		}
		if !MotionInstant() {
			attrs = append(attrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: ScaledButtonDuration(ButtonColorDuration), Ease: MotionEaseOut}, Colors: true}))
		}
		return s.Of(attrs...)
	}))
}

func (sp *SelectParts[T]) SearchField(query *ui.Signal[string]) *ui.TextInputElement {
	in := ui.TextInputBase(query)
	styleTextBox(in.Element, TextBoxOptions{LeadingIcon: kubai.Search()})
	in.Style(s.Dynamic(func() s.Attr {
		t := TokensOf()
		itemRad := ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
		return s.Of(
			s.Width(s.Fill),
			s.MinHeight(t.Control.SM),
			s.Background(t.Color.Sunken),
			s.BorderWidth(1),
			s.BorderColor(t.Color.BorderSubtle),
			s.Focused(s.BorderColor(t.Color.Accent)),
			s.Radius(itemRad),
			s.Margin(0, 0, t.Space.Rel.Atomic, 0),
		)
	})).
		AutoFocus().OnShortcut(0, ui.KeyDown, func() { sp.Trigger.Focus() }).OnShortcut(0, ui.KeyUp, func() { sp.Trigger.Focus() })
	return in
}

func Select[T comparable](selected *ui.Signal[T]) *SelectParts[T] {
	return SelectOpen(selected, ui.NewSignal(false))
}

func SelectOpen[T comparable](selected *ui.Signal[T], open *ui.Signal[bool]) *SelectParts[T] {
	c := ui.Current()
	sel := ui.SelectBaseOpen(selected, open)
	chev := kubai.ChevronDown()
	chevRot := ui.NewAnimated(pick(open.Peek(), float32(180), float32(0)), ui.Animation{Duration: ScaledButtonDuration(ButtonColorDuration), Ease: MotionEaseOut})
	ui.Watch(open.Get, func(isOpen, _ bool) {
		target := pick(isOpen, float32(180), float32(0))
		if MotionAnimated() {
			chevRot.Set(target)
		} else {
			chevRot.Jump(target)
		}
	})
	ui.Effect(func() {
		_ = chevRot.Get()
		sel.Trigger.Repaint()
	})
	dimmed(sel.Trigger.Style(s.Dynamic(func() s.Attr {
		t := TokensOf()
		hc, isOpen := c.Preferences().HighContrast, open.Get()
		restBdr := pick(isOpen, pick(hc, t.Color.Accent, t.Color.BorderStrong), t.Color.BorderDefault)
		hovBdr := pick(isOpen, restBdr, t.Color.BorderStrong)
		restBg := pick(isOpen && !hc, t.Color.SurfaceHover.Mix(t.Color.Surface, .55), t.Color.Surface)
		sh := s.Shadow(s.BoxShadow{})
		if !hc && t.Elevation.XS.Color.A > 0 {
			sh = s.Shadow(s.BoxShadow{X: t.Elevation.XS.X, Y: t.Elevation.XS.Y, Blur: t.Elevation.XS.Blur, Spread: t.Elevation.XS.Spread, Color: t.Elevation.XS.Color})
		}
		attrs := []s.Attr{
			s.Padding(t.Space.Inset.ControlY, t.Space.Scale.S7, t.Space.Inset.ControlY, t.Space.Inset.ControlX),
			s.Radius(t.Radius.Control),
			s.Justify(s.Start),
			s.Background(restBg),
			s.TextColor(t.Color.FgPrimary),
			s.BorderWidth(1),
			s.BorderColor(restBdr),
			sh,
			s.Hover(s.Background(t.Color.SurfaceHover), s.BorderColor(hovBdr)),
			s.Pressed(s.Background(t.Color.SurfacePressed), s.BorderColor(t.Color.BorderStrong)),
			s.Disabled(s.Background(t.Color.Surface), s.BorderColor(t.Color.BorderSubtle)),
		}
		if !MotionInstant() {
			attrs = append(attrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: ScaledButtonDuration(ButtonColorDuration), Ease: MotionEaseOut}, Colors: true}))
		}
		return s.Of(attrs...)
	})).DrawOver(func(p *ui.Painter, r ui.Rect) {
		if chev == nil || r.W <= 0 || r.H <= 0 {
			return
		}
		th := p.Theme()
		sz := min(float32(14), max(float32(12), th.Rem(1.1)))
		rightPad := th.Space(2)
		iconR := ui.Rect{X: r.X + r.W - rightPad - sz, Y: r.Y + (r.H-sz)/2, W: sz, H: sz}
		fg := pick(p.Disabled(), th.Text.Alpha(.38), pick(open.Peek() || p.Hovered() || p.Pressed(), th.Text, th.TextMuted))
		if deg := chevRot.Peek(); deg > 0.5 {
			p.Transform(ui.Rotation(deg).Around(iconR.X+iconR.W/2, iconR.Y+iconR.H/2), func() {
				p.Icon(chev, iconR, fg)
			})
			return
		}
		p.Icon(chev, iconR, fg)
	}))
	return &SelectParts[T]{SelectParts: sel}
}

func TextBox(value *ui.Signal[string], opts TextBoxOptions) ui.Element {
	if opts.Multiline {
		ta := ui.TextAreaBase(value).ReadOnly(opts.ReadOnly).Placeholder(opts.Placeholder).OnSubmit(opts.OnSubmit).MaxLength(opts.MaxLength)
		if opts.OnPaste != nil {
			ta.OnPaste(opts.OnPaste)
		}
		if opts.OnTextKey != nil {
			ta.OnTextKey(opts.OnTextKey)
		}
		if opts.Lines[0] > 0 || opts.Lines[1] > 0 {
			ta.Lines(opts.Lines[0], opts.Lines[1])
		}
		return styleTextBox(ta.Element, opts)
	}
	ti := ui.TextInputBase(value).ReadOnly(opts.ReadOnly).Placeholder(opts.Placeholder).OnSubmit(opts.OnSubmit).Password(opts.Password).MaxLength(opts.MaxLength)
	if opts.OnPaste != nil {
		ti.OnPaste(opts.OnPaste)
	}
	if opts.OnTextKey != nil {
		ti.OnTextKey(opts.OnTextKey)
	}
	return styleTextBox(ti.Element, opts)
}

func styleTextBox(e ui.Element, opts TextBoxOptions) ui.Element {
	c := ui.Current()
	e.Style(s.Dynamic(func() s.Attr {
		t := c.Theme()
		bg, hb, padL := pick(opts.ReadOnly, t.Surface.Mix(t.Text, 0.04), t.Surface), t.Border.Mix(t.Text, 0.25), pick(opts.LeadingIcon != nil, t.Space(8), t.Space(3))
		if opts.LeadingText != "" {
			padL += c.ShapeText(opts.LeadingText, s.Attr{}, 0).Width + t.Space(2)
		}
		a := s.Of(s.Padding(t.Space(1), t.Space(3), t.Space(1), padL), s.Radius(t.Radius), s.Background(bg.Alpha(0.5)), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Hover(s.BorderColor(hb)), s.Focused(s.BorderColor(pick(opts.ReadOnly, hb, s.Palette.Accent))), s.Disabled(s.BorderColor(s.Palette.Border)))
		return pick(opts.Multiline, s.Of(a, s.MinHeight(t.Space(20))), a)
	}))
	if opts.LeadingIcon != nil || opts.LeadingText != "" {
		e.DrawOver(func(p *ui.Painter, r ui.Rect) {
			t := p.Theme()
			left, topY := t.Space(3), r.Y+1+t.Space(1)
			if opts.LeadingIcon != nil {
				left = t.Space(8)
				sz := t.Space(4)
				p.Icon(opts.LeadingIcon, ui.Rect{X: r.X + t.Space(3), Y: pick(opts.Multiline, topY, r.Y+(r.H-sz)/2), W: sz, H: sz}, s.Palette.TextMuted)
			}
			if opts.LeadingText != "" {
				ly := p.ShapeText(opts.LeadingText, s.Attr{}, 0)
				p.Clip(r, t.Radius, func() { p.Text(ly, r.X+1+left, pick(opts.Multiline, topY, r.Y+(r.H-ly.Height)/2), s.Palette.TextMuted) })
			}
		})
	}
	return dimmed(e)
}

func Checkbox(checked *ui.Signal[bool], label string) ui.Element {
	c := ui.Current()
	row := ui.CheckboxBase(checked).Group().Style(s.Gap(func() float32 { return c.Theme().Space(2) })).FocusRing(false)
	row.Children(func() {
		sz := func() float32 { return c.Theme().Space(4) }
		box := ui.Box().Style(s.Width(sz), s.Height(sz), s.Radius(func() float32 { return c.Theme().Space(1) }), s.NoShrink(true), s.Dynamic(func() s.Attr {
			if checked.Get() {
				return s.Of(s.Background(s.Palette.Accent), s.BorderWidth(1), s.BorderColor(s.Transparent), s.GroupHover(s.BorderColor(s.Transparent)))
			}
			b := c.Theme().Border.Mix(c.Theme().Text, 0.25)
			return s.Of(s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(b), s.GroupHover(s.BorderColor(s.Palette.Accent)), s.Disabled(s.BorderColor(b)))
		})).PassThrough(true)
		var fv bool
		box.DrawOver(func(p *ui.Painter, r ui.Rect) {
			if checked.Peek() {
				var path ui.Path
				path.MoveTo(r.X+r.W*0.22, r.Y+r.H*0.52).LineTo(r.X+r.W*0.42, r.Y+r.H*0.71).LineTo(r.X+r.W*0.78, r.Y+r.H*0.31)
				p.StrokePath(&path, 2, s.Palette.AccentText)
			}
			if fv {
				p.FocusRing(r, p.Theme().Radius)
			}
		})
		ui.Effect(func() { checked.Get(); fv = row.FocusVisible(); box.Repaint() })
		if label != "" {
			row.Label(label)
			Text(label)
		}
	})
	return dimmed(row)
}

func Skeleton(opts SkeletonOptions) ui.Element {
	c := ui.Current()
	e := ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Start), s.Gap(func() float32 { return c.Theme().Space(4) })).Role(ui.RoleStatus).
		Label(func() string { return pick(opts.Label != "", opts.Label, l10n.T(c.Locale(), "common.loading_content")) })
	lines := max(1, min(pick(opts.Lines == 0, 3, opts.Lines), 6))
	block := func(idx int, round bool) ui.Element {
		return ui.Box().Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			op := float32(1)
			if !p.ReduceMotion() {
				p.RepaintNext()
				phase := float32(((p.Now().UnixMilli()-int64(idx*90))%1800+1800)%1800) / 1800
				op = 1 - .48*ui.EaseInOut(1-float32(math.Abs(float64(1-2*phase))))
			}
			p.Fill(r, s.Palette.Border.Alpha(op), pick(round, min(r.W, r.H)/2, p.Theme().Radius))
		})
	}
	return e.Children(func() {
		idx := 0
		if opts.Avatar {
			sz := func() float32 { return c.Theme().Space(9) }
			block(idx, true).Style(s.Width(sz), s.Height(sz), s.NoShrink(true))
			idx++
		}
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(func() float32 { return c.Theme().Space(3) }), s.Padding(func() s.Edges { return s.Pad(c.Theme().Space(1), 0, 0, 0) })).Children(func() {
			for i := range lines {
				w, u := pick(i == 0, float32(48), pick(i == lines-1, float32(72), float32(100))), pick(i == 0, float32(4), float32(3))
				block(idx+i, false).Style(s.Width(s.Percent(w)), s.Height(func() float32 { return c.Theme().Space(u) }))
			}
		})
	})
}

type (
	SwitchOptions struct {
		HideLabel, Compact bool
		Key                string
	}
	switchAnimKey struct {
		sig *ui.Signal[bool]
		key string
	}
	switchAnimState struct {
		inited, target, animating bool
		pos, from                 float32
		start                     time.Time
	}
)

func boolToFloat(b bool) float32 { return pick(b, float32(1), float32(0)) }

func switchTrackGeom(r ui.Rect) (kw, kh, travel float32) {
	kh = r.H - 2*switchInset
	kw = 1.3 * kh
	return kw, kh, r.W - 2*switchInset - kw
}

func Switch(on *ui.Signal[bool], label string, options ...SwitchOptions) ui.Element {
	c := ui.Current()
	var o SwitchOptions
	if len(options) > 0 {
		o = options[0]
	}
	var st *switchAnimState
	if on != nil {
		st = windowState(pick(o.Key != "", switchAnimKey{key: o.Key}, switchAnimKey{sig: on}), func() switchAnimState { return switchAnimState{} })
	}
	startAnim := func(from float32, target bool, now time.Time) {
		if st != nil {
			*st = switchAnimState{true, target, absDiff(from, boolToFloat(target)) > 0.001, from, from, now}
		}
	}
	row := ui.Row().Style(s.Gap(func() float32 { return c.Theme().Space(2) }))
	row.Children(func() {
		sw := ui.SwitchBase(on).Style(s.Dynamic(func() s.Attr {
			t := c.Theme()
			w, h := pick(o.Compact, t.Space(8), t.Space(10)), pick(o.Compact, t.Space(4), t.Space(5))
			return s.Of(s.Width(w), s.Height(h), s.Radius(h/2))
		})).Label(label)
		now, curTarget, animated := FrameNow(), on != nil && on.Peek(), MotionAnimated()
		targetPos, startPos, rem := boolToFloat(curTarget), boolToFloat(curTarget), time.Duration(0)
		if st != nil {
			if !st.inited || !animated {
				*st = switchAnimState{inited: true, pos: targetPos, target: curTarget}
			} else {
				cur := st.pos
				if st.animating && !st.start.IsZero() {
					cur = st.from + (boolToFloat(st.target)-st.from)*ui.EaseInOut(min(1, max(0, float32(now.Sub(st.start))/float32(switchDuration))))
				}
				if curTarget != st.target {
					startPos, rem = cur, pick(absDiff(cur, targetPos) > 0.001, switchDuration, time.Duration(0))
					startAnim(cur, curTarget, now)
				} else if st.animating && now.Sub(st.start) < switchDuration {
					startPos, st.pos, rem = cur, cur, max(time.Millisecond, switchDuration-now.Sub(st.start))
				} else {
					st.animating, st.pos = false, targetPos
				}
			}
		}
		knob := ui.NewAnimated(startPos, ui.Animation{Duration: MotionDuration(switchDuration), Ease: ui.EaseInOut})
		if animated && rem > 0 && absDiff(startPos, targetPos) > 0.001 {
			knob.Animate(targetPos, ui.Animation{Duration: rem, Ease: ui.EaseInOut})
		}
		var pressed, grab, moved, suppressClick, watchInited bool
		var startX, fromPos, dragPos float32
		moveKnob := func(from float32, next bool) {
			if MotionAnimated() {
				startAnim(from, next, FrameNow())
				knob.Set(boolToFloat(next))
			} else {
				if st != nil {
					*st = switchAnimState{inited: true, target: next, pos: boolToFloat(next)}
				}
				knob.Jump(boolToFloat(next))
			}
		}
		commit := func(from float32, next bool) {
			if next != on.Peek() {
				on.Set(next)
				sw.SetChanged()
				row.SetChanged()
			}
			moveKnob(from, next)
		}
		ui.Watch(on.Get, func(v, _ bool) {
			if !watchInited {
				watchInited = true
			} else if !moved {
				moveKnob(knob.Peek(), v)
			}
		})
		ui.Effect(func() {
			pos := knob.Get()
			if st != nil {
				st.pos = pos
				st.animating = st.animating && !knob.Settled()
			}
			sw.Repaint()
		})
		sw.OnPointer(func(ev ui.PointerEvent) {
			if ev.Button != 0 {
				return
			}
			b := sw.LayoutBounds()
			kw, _, travel := switchTrackGeom(b)
			switch ev.Kind {
			case ui.PointerPress:
				fromPos = boolToFloat(on.Peek())
				left := switchInset + fromPos*travel
				pressed, grab, moved, startX, dragPos = true, travel > 0 && ev.X >= left-switchInset && ev.X <= left+kw+switchInset, false, ev.X, fromPos
			case ui.PointerMove:
				if pressed && grab && travel > 0 && (moved || absDiff(ev.X, startX) >= switchDragSlop) {
					moved = true
					dragPos = max(0, min(1, fromPos+(ev.X-startX)/travel))
					if st != nil {
						st.pos, st.animating = dragPos, false
					}
					knob.Jump(dragPos)
				}
			case ui.PointerRelease, ui.PointerCancel:
				if !pressed {
					return
				}
				wasMoved, pos := moved, dragPos
				pressed, grab, moved = false, false, false
				if ev.Kind == ui.PointerCancel {
					suppressClick = false
					commit(knob.Peek(), on.Peek())
				} else if wasMoved {
					suppressClick = ev.X >= 0 && ev.X <= b.W && ev.Y >= 0 && ev.Y <= b.H
					commit(pos, pos >= 0.5)
				}
			}
		}).OnClick(func() {
			if suppressClick {
				suppressClick = false
				return
			}
			commit(knob.Peek(), !on.Peek())
		}).Draw(func(p *ui.Painter, r ui.Rect) {
			t, pos := p.Theme(), knob.Peek()
			p.Fill(r, t.Border.Mix(t.Text, 0.15).Mix(t.Accent, pos), r.H/2)
			kw, kh, travel := switchTrackGeom(r)
			k := ui.Rect{X: r.X + switchInset + pos*travel, Y: r.Y + switchInset, W: kw, H: kh}
			rad := min(k.W, k.H) / 2
			p.Fill(k, s.RGB(255, 255, 255), rad)
			p.Border(k, s.RGBA(0, 0, 0, pick(t.Dark, float32(.22), float32(.12))), 1, rad)
		})
		if label != "" && !o.HideLabel {
			Text(label)
		}
	})
	return dimmed(row)
}

type (
	TableState struct {
		Columns ui.TableLayout
		Sort    *ui.SortOrder
		OnSort  func()
		rev     *ui.Signal[uint64]
	}
	tableScopeKey struct{}
	tableScope    struct {
		state   *TableState
		columns []ui.TableColumn
		rows    []ui.Element
	}
)

func tableColumnID(c *ui.TableColumn) string { return pick(c.ID != "", c.ID, c.Title) }

func (sc *tableScope) colWidth(col *ui.TableColumn) (float32, bool) {
	w := col.Width
	if v, ok := sc.state.Columns.Widths[tableColumnID(col)]; ok && !col.Fixed {
		w = v
	}
	if w <= 0 {
		return 0, false
	}
	if col.MaxWidth > 0 {
		w = min(w, col.MaxWidth)
	}
	return max(w, col.MinWidth, 16), true
}

func (sc *tableScope) cells(role ui.AccessRole, fill func(int)) []ui.Element {
	c, out := ui.Current(), make([]ui.Element, len(sc.columns))
	for j := range sc.columns {
		col, idx := &sc.columns[j], j
		box := ui.Row().Key(tableColumnID(col)).Role(role).Style(s.Dynamic(func() s.Attr {
			sc.state.rev.Get()
			t := c.Theme()
			a := s.Of(s.Padding(t.Space(2), t.Space(3)), s.Align(s.Center), s.MinWidth(0), s.Overflow(s.Clip))
			if w, ok := sc.colWidth(col); ok {
				a = s.Of(a, s.Width(w), s.NoShrink(true))
			} else {
				a = s.Of(a, s.Basis(0), s.Grow(1), s.Shrink(1), s.MinWidth(max(col.MinWidth, t.Space(15))))
			}
			return pick(col.Align == s.Center || col.Align == s.End, s.Of(a, s.Justify(col.Align)), a)
		})).Children(func() {
			if fill != nil {
				fill(idx)
			}
		})
		out[j] = box
	}
	return out
}

func Table(state *TableState, columns []ui.TableColumn, rows func()) ui.Element {
	if state == nil {
		state = &TableState{}
	}
	if state.rev == nil {
		state.rev = ui.NewSignal(uint64(0))
	}
	c, sc := ui.Current(), &tableScope{state: state, columns: columns}
	e := ui.Column().Style(s.Width(s.Fill), s.MinWidth(func() float32 {
		state.rev.Get()
		var tot float32
		for j := range columns {
			if w, ok := sc.colWidth(&columns[j]); ok {
				tot += w
			} else {
				tot += max(columns[j].MinWidth, c.Theme().Space(15))
			}
		}
		return tot
	}), s.Overflow(s.Clip)).Role(ui.RoleTable)
	slot := windowState(tableScopeKey{}, func() *tableScope { return nil })
	prev := *slot
	*slot = sc
	defer func() { *slot = prev }()
	e.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(func() float32 { return c.Theme().Space(8) }), s.NoShrink(true), s.Align(s.Stretch), s.Overflow(s.Clip)).Role(ui.RoleRow).Children(func() {
			for j, box := range sc.cells(ui.RoleColumnHeader, func(j int) {
				col, id := &columns[j], tableColumnID(&columns[j])
				sorted := func() bool { state.rev.Get(); return state.Sort != nil && col.Sortable && state.Sort.Column == id }
				Text(col.Title).Style(s.SingleLine(true), s.FontWeight(s.Semibold), s.TextColor(func() s.Color { return pick(sorted(), s.Palette.Text, s.Palette.TextMuted) }))
				ui.Show(sorted, func() {
					var desc bool
					arr := ui.Box().Style(s.Width(10), s.Height(10), s.NoShrink(true), s.Margin(func() s.Edges { return s.Pad(0, 0, 0, c.Theme().Space(1)) })).Role(ui.RoleNone).Draw(func(p *ui.Painter, r ui.Rect) {
						var path ui.Path
						y0, y1 := pick(desc, r.Y+r.H*.3, r.Y+r.H*.7), pick(desc, r.Y+r.H*.7, r.Y+r.H*.3)
						path.MoveTo(r.X+r.W*.1, y0).LineTo(r.X+r.W*.5, y1).LineTo(r.X+r.W*.9, y0)
						p.StrokePath(&path, 1.5, s.Palette.TextMuted)
					})
					ui.Effect(func() { state.rev.Get(); desc = state.Sort != nil && state.Sort.Descending; arr.Repaint() })
				})
			}) {
				col, id := &columns[j], tableColumnID(&columns[j])
				if state.Sort != nil && col.Sortable {
					box.OnClick(func() {
						if state.Sort.Column == id {
							state.Sort.Descending = !state.Sort.Descending
						} else {
							*state.Sort = ui.SortOrder{Column: id}
						}
						state.rev.Set(state.rev.Peek() + 1)
						if state.OnSort != nil {
							state.OnSort()
						}
					})
				}
			}
		})
		ui.Box().Style(s.Width(s.Fill), s.Height(1), s.NoShrink(true), s.Background(s.Palette.Border)).Role(ui.RoleNone)
		if rows != nil {
			rows()
		}
	})
	for i, row := range sc.rows {
		idx := i
		goRow := func(j int) {
			if j >= 0 && j < len(sc.rows) {
				sc.rows[j].Focus()
				sc.rows[j].ScrollIntoView(ui.ScrollIntoViewOptions{})
			}
		}
		row.OnShortcut(0, ui.KeyUp, func() { goRow(idx - 1) }).OnShortcut(0, ui.KeyDown, func() { goRow(idx + 1) }).OnShortcut(0, ui.KeyHome, func() { goRow(0) }).OnShortcut(0, ui.KeyEnd, func() { goRow(len(sc.rows) - 1) })
	}
	return e
}

func TableRow(key any, label string, selected bool, cell func(int)) ui.Element {
	c := ui.Current()
	slot := windowState(tableScopeKey{}, func() *tableScope { return nil })
	if slot == nil || *slot == nil {
		panic("design.TableRow: outside Table")
	}
	sc := *slot
	bg := pick(selected, s.Palette.Selection, s.Transparent)
	hovBg := pick(selected, s.Palette.Selection, s.Palette.SurfaceHover)
	e := ui.ButtonBase().Key(key).Label(label).Role(ui.RoleRow).Style(
		s.Width(s.Fill), s.MinWidth(0), s.MinHeight(func() float32 { return c.Theme().Space(8) }),
		s.Justify(s.Start), s.Align(s.Stretch), s.Gap(0), s.Radius(0),
		s.Background(bg), s.TextColor(s.Palette.Text),
		s.Hover(s.Background(hovBg)),
		s.Pressed(s.Background(s.Palette.SurfacePressed)),
	).FocusRing(true).FocusRingOffset(-2).AccessSelected(selected)
	e.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if selected && r.H > 0 {
			p.Fill(ui.Rect{X: r.X, Y: r.Y, W: 2, H: r.H}, s.Palette.Accent, 0)
		}
	})
	sc.rows = append(sc.rows, e)
	e.Children(func() { sc.cells(ui.RoleCell, cell) })
	return e
}
