package design

import (
	"math"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

// NativeSelectOption describes a selectable option in select menus.
type NativeSelectOption[T comparable] struct {
	Value    T
	Label    string
	Disabled bool
}

// SelectParts composes MyGo's select behavior with a themed popup and search.
type SelectParts[T comparable] struct {
	*ui.SelectParts[T]
	selected *ui.Signal[T]
}

// Popup shows a themed, shadowed panel while the select menu is open.
func (s *SelectParts[T]) Popup(build func(panel ui.Element), place ...ui.Placement) {
	c := ui.Current()
	s.SelectParts.Popup(func(panel ui.Element) {
		panel.Style(style.Dynamic(func() style.Attr {
			t := c.Theme()
			return style.Of(
				style.Padding(t.Space(1)), style.Radius(t.Radius*1.5),
				style.BorderWidth(1), style.BorderColor(style.Palette.Border),
				style.Shadow(style.BoxShadow{Y: t.Space(1), Blur: t.Space(4), Color: style.RGBA(0, 0, 0, 0.14)}),
			)
		})).MaterialFunc(func() ui.Material { return glass.Glass{Tint: c.Theme().Background.Alpha(.92)} })
		if build != nil {
			build(panel)
		}
	}, place...)
}

// Item creates a themed option row inside SelectParts.Popup.
func (s *SelectParts[T]) Item(value T) ui.Element {
	c := ui.Current()
	return s.SelectParts.Item(value).Style(
		style.Padding(func() style.Edges { t := c.Theme(); return style.Pad(t.Space(2), t.Space(3)) }),
		style.Radius(func() float32 { return c.Theme().Radius }),
		style.Background(style.Transparent), style.TextColor(style.Palette.Text),
		style.Hover(style.Background(style.Palette.Text.Alpha(.04))),
		style.Focused(style.Background(style.Palette.Text.Alpha(.04))),
		style.Checked(style.Background(style.Palette.Text.Alpha(.1))),
	)
}

// SearchField adds an optional search input inside Popup.
func (s *SelectParts[T]) SearchField(query *ui.Signal[string]) *ui.TextInputElement {
	c := ui.Current()
	in := ui.TextInputBase(query)
	styleTextBox(in.Element, TextBoxOptions{LeadingIcon: kubai.Search()})
	in.Style(
		style.Width(style.Fill), style.BorderWidth(1), style.BorderColor(style.Palette.Border),
		style.Radius(func() float32 { return c.Theme().Radius }),
		style.Margin(func() style.Edges { return style.Pad(0, 0, c.Theme().Space(2), 0) }),
	).AutoFocus().
		OnShortcut(0, ui.KeyDown, func() { s.Trigger.Focus() }).
		OnShortcut(0, ui.KeyUp, func() { s.Trigger.Focus() })
	return in
}

// Select creates a dropdown choosing selected from options built in Popup.
func Select[T comparable](selected *ui.Signal[T]) *SelectParts[T] {
	return SelectOpen(selected, ui.NewSignal(false))
}

// SelectOpen creates a dropdown whose popup visibility is driven by open.
func SelectOpen[T comparable](selected *ui.Signal[T], open *ui.Signal[bool]) *SelectParts[T] {
	sel := ui.SelectBaseOpen(selected, open)
	styleSelectTrigger(sel.Trigger)
	return &SelectParts[T]{SelectParts: sel, selected: selected}
}

func styleSelectTrigger(b ui.Element) {
	c := ui.Current()
	b.Style(
		style.Padding(func() style.Edges { t := c.Theme(); return style.Pad(t.Space(1), t.Space(6), t.Space(1), t.Space(3)) }),
		style.Radius(func() float32 { return c.Theme().Radius }), style.Justify(style.Start),
		style.Background(style.Palette.Surface), style.TextColor(style.Palette.Text),
		style.BorderWidth(1), style.BorderColor(style.Palette.Border),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Pressed(style.Background(style.Palette.SurfacePressed)),
		style.Disabled(style.Background(style.Palette.Surface)),
	)
	b.DrawOver(func(p *ui.Painter, r ui.Rect) {
		t := p.Theme()
		sz, cx, cy := t.Space(2), r.X+r.W-t.Space(3), r.Y+r.H/2
		var path ui.Path
		path.MoveTo(cx-sz*0.35, cy-sz*0.15).LineTo(cx, cy+sz*0.2).LineTo(cx+sz*0.35, cy-sz*0.15)
		p.StrokePath(&path, 1.5, style.Palette.TextMuted)
	})
	dimmed(b)
}

// TextBoxOptions configures TextBox editing behavior and leading ornaments.
type TextBoxOptions struct {
	Multiline, ReadOnly, Password bool
	LeadingIcon                   *ui.SVG
	LeadingText, Placeholder      string
	OnSubmit                      func()
	OnPaste                       func(string) bool
	OnTextKey                     func(ui.TextKey) bool
	MaxLength                     int
	Lines                         [2]int
}

// TextBox creates a single-line or multiline text input editing value.
func TextBox(value *ui.Signal[string], options TextBoxOptions) ui.Element {
	if options.Multiline {
		ta := ui.TextAreaBase(value).ReadOnly(options.ReadOnly).Placeholder(options.Placeholder).OnSubmit(options.OnSubmit).MaxLength(options.MaxLength)
		if options.OnPaste != nil {
			ta.OnPaste(options.OnPaste)
		}
		if options.OnTextKey != nil {
			ta.OnTextKey(options.OnTextKey)
		}
		if options.Lines[0] > 0 || options.Lines[1] > 0 {
			ta.Lines(options.Lines[0], options.Lines[1])
		}
		return styleTextBox(ta.Element, options)
	}
	ti := ui.TextInputBase(value).ReadOnly(options.ReadOnly).Placeholder(options.Placeholder).OnSubmit(options.OnSubmit).Password(options.Password).MaxLength(options.MaxLength)
	if options.OnPaste != nil {
		ti.OnPaste(options.OnPaste)
	}
	if options.OnTextKey != nil {
		ti.OnTextKey(options.OnTextKey)
	}
	return styleTextBox(ti.Element, options)
}

func styleTextBox(e ui.Element, options TextBoxOptions) ui.Element {
	c := ui.Current()
	e.Style(style.Dynamic(func() style.Attr {
		t := c.Theme()
		bg := t.Surface
		if options.ReadOnly {
			bg = bg.Mix(t.Text, 0.04)
		}
		hoverBorder := t.Border.Mix(t.Text, 0.25)
		focusBorder := style.Palette.Accent
		if options.ReadOnly {
			focusBorder = hoverBorder
		}
		padLeft := t.Space(3)
		if options.LeadingIcon != nil {
			padLeft = t.Space(8)
		}
		if options.LeadingText != "" {
			padLeft += c.ShapeText(options.LeadingText, style.Attr{}, 0).Width + t.Space(2)
		}
		attrs := style.Of(
			style.Padding(t.Space(1), t.Space(3), t.Space(1), padLeft),
			style.Radius(t.Radius), style.Background(bg.Alpha(0.5)),
			style.BorderWidth(1), style.BorderColor(style.Palette.Border),
			style.Hover(style.BorderColor(hoverBorder)),
			style.Focused(style.BorderColor(focusBorder)),
			style.Disabled(style.BorderColor(style.Palette.Border)),
		)
		if options.Multiline {
			attrs = style.Of(attrs, style.MinHeight(t.Space(20)))
		}
		return attrs
	}))
	if options.LeadingIcon != nil || options.LeadingText != "" {
		e.DrawOver(func(p *ui.Painter, r ui.Rect) {
			t := p.Theme()
			left, topY := t.Space(3), r.Y+1+t.Space(1)
			if icon := options.LeadingIcon; icon != nil {
				left = t.Space(8)
				sz, y := t.Space(4), r.Y+(r.H-t.Space(4))/2
				if options.Multiline {
					y = topY
				}
				p.Icon(icon, ui.Rect{X: r.X + t.Space(3), Y: y, W: sz, H: sz}, style.Palette.TextMuted)
			}
			if options.LeadingText != "" {
				layout := p.ShapeText(options.LeadingText, style.Attr{}, 0)
				y := r.Y + (r.H-layout.Height)/2
				if options.Multiline {
					y = topY
				}
				p.Clip(r, t.Radius, func() { p.Text(layout, r.X+1+left, y, style.Palette.TextMuted) })
			}
		})
	}
	return dimmed(e)
}

// Checkbox creates a checkbox toggling checked with an accessible label.
func Checkbox(checked *ui.Signal[bool], label string) ui.Element {
	c := ui.Current()
	row := ui.CheckboxBase(checked).Group().Style(style.Gap(func() float32 { return c.Theme().Space(2) })).FocusRing(false)
	row.Children(func() {
		sz := func() float32 { return c.Theme().Space(4) }
		box := ui.Box().Style(
			style.Width(sz), style.Height(sz), style.Radius(func() float32 { return c.Theme().Space(1) }), style.NoShrink(true),
			style.Dynamic(func() style.Attr {
				if checked.Get() {
					return style.Of(
						style.Background(style.Palette.Accent), style.BorderWidth(1), style.BorderColor(style.Transparent),
						style.GroupHover(style.BorderColor(style.Transparent)),
					)
				}
				t := c.Theme()
				border := t.Border.Mix(t.Text, 0.25)
				return style.Of(
					style.Background(style.Palette.Surface), style.BorderWidth(1), style.BorderColor(border),
					style.GroupHover(style.BorderColor(style.Palette.Accent)), style.Disabled(style.BorderColor(border)),
				)
			}),
		).PassThrough(true)
		var focusVisible bool
		box.DrawOver(func(p *ui.Painter, r ui.Rect) {
			if checked.Peek() {
				var path ui.Path
				path.MoveTo(r.X+r.W*0.22, r.Y+r.H*0.52).LineTo(r.X+r.W*0.42, r.Y+r.H*0.71).LineTo(r.X+r.W*0.78, r.Y+r.H*0.31)
				p.StrokePath(&path, 2, style.Palette.AccentText)
			}
			if focusVisible {
				p.FocusRing(r, p.Theme().Radius)
			}
		})
		ui.Effect(func() { checked.Get(); focusVisible = row.FocusVisible(); box.Repaint() })
		if label != "" {
			row.Label(label)
			Text(label)
		}
	})
	return dimmed(row)
}

// SwitchOptions controls switch label visibility and density.
type SwitchOptions struct {
	HideLabel, Compact bool
}

type switchDrag struct {
	pressed, grab, moved, carry, suppressClick bool
	x, from, pos                               float32
	at                                         time.Time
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
)

func switchTrackGeom(r ui.Rect) (kw, kh, travel float32) {
	kh = r.H - 2*switchInset
	kw = 1.3 * kh
	return kw, kh, r.W - 2*switchInset - kw
}

// Switch creates a toggle switch bound to on with an accessible label.
func Switch(on *ui.Signal[bool], label string, options ...SwitchOptions) ui.Element {
	c := ui.Current()
	var o SwitchOptions
	if len(options) > 0 {
		o = options[0]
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
		knob := ui.NewAnimated(boolToFloat(on.Peek()), ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseInOut})
		held := ui.NewAnimated(0, ui.Animation{Duration: switchLift, Ease: ui.EaseInOut})
		ui.OnCleanup(drag.clearTap)
		ui.Watch(on.Get, func(v, _ bool) {
			if !drag.moved {
				knob.Set(boolToFloat(v))
			}
		})
		ui.Watch(func() bool { knob.Get(); return knob.Settled() }, func(settled, _ bool) {
			if settled && !drag.pressed && drag.carry {
				drag.carry = false
				held.Set(0)
			}
		})
		ui.Effect(func() { knob.Get(); held.Get(); sw.Repaint() })
		sw.OnPointer(func(ev ui.PointerEvent) { handleSwitchPointer(c, on, sw, row, &drag, knob, held, ev) })
		sw.OnClick(func() {
			if drag.suppressClick {
				drag.suppressClick = false
				return
			}
			on.Set(!on.Peek())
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

func handleSwitchPointer(c *ui.Context, on *ui.Signal[bool], sw, row ui.Element, drag *switchDrag, knob, held *ui.Animated, ev ui.PointerEvent) {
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
		*drag = switchDrag{pressed: true, grab: grab, x: ev.X, from: from, pos: from, at: c.Now()}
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
			knob.Jump(drag.pos)
		}
	case ui.PointerRelease, ui.PointerCancel:
		if !drag.pressed {
			return
		}
		drag.clearTap()
		moved, grab, pos, at := drag.moved, drag.grab, drag.pos, drag.at
		drag.pressed, drag.grab, drag.moved = false, false, false
		if ev.Kind == ui.PointerCancel {
			*drag = switchDrag{}
			knob.Set(boolToFloat(on.Peek()))
			held.Set(0)
			return
		}
		inside := ev.X >= 0 && ev.X <= b.W && ev.Y >= 0 && ev.Y <= b.H
		if !moved {
			drag.suppressClick = inside && grab && c.Now().Sub(at) >= switchTap
			held.Set(0)
			return
		}
		drag.suppressClick, drag.carry = inside, true
		next := pos >= 0.5
		if next != on.Peek() {
			on.Set(next)
			sw.SetChanged()
			row.SetChanged()
		}
		knob.Set(boolToFloat(next))
		if knob.Settled() {
			drag.carry = false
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

// SkeletonOptions configures a pulsing placeholder block.
type SkeletonOptions struct {
	Lines  int
	Avatar bool
	Label  string
}

const (
	skeletonPulse   = 1800 * time.Millisecond
	skeletonStagger = 90 * time.Millisecond
)

// Skeleton creates a pulsing placeholder of text lines with a status label.
func Skeleton(options SkeletonOptions) ui.Element {
	c := ui.Current()
	if options.Lines == 0 {
		options.Lines = 3
	}
	lines := max(1, min(options.Lines, 6))
	e := ui.Row().Style(
		style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start),
		style.Gap(func() float32 { return c.Theme().Space(4) }),
	).Role(ui.RoleStatus)
	if options.Label != "" {
		e.Label(options.Label)
	} else {
		e.Label(func() string { return l10n.T(c.Locale(), "common.loading_content") })
	}
	e.Children(func() {
		index := 0
		if options.Avatar {
			avatarSz := func() float32 { return c.Theme().Space(9) }
			skeletonBlock(index, true).Style(style.Width(avatarSz), style.Height(avatarSz), style.NoShrink(true))
			index++
		}
		ui.Column().Style(
			style.Grow(1), style.MinWidth(0), style.Gap(func() float32 { return c.Theme().Space(3) }),
			style.Padding(func() style.Edges { return style.Pad(c.Theme().Space(1), 0, 0, 0) }),
		).Children(func() {
			for i := range lines {
				width, units := float32(100), float32(3)
				if i == 0 {
					width, units = 48, 4
				}
				if i == lines-1 {
					width = 72
				}
				skeletonBlock(index+i, false).Style(
					style.Width(style.Percent(width)), style.Height(func() float32 { return c.Theme().Space(units) }),
				)
			}
		})
	})
	return e
}

func skeletonBlock(index int, round bool) ui.Element {
	return ui.Box().Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		radius := p.Theme().Radius
		if round {
			radius = min(r.W, r.H) / 2
		}
		opacity := float32(1)
		if !p.ReduceMotion() {
			p.RepaintNext()
			opacity = skeletonOpacity(p.Now(), index)
		}
		p.Fill(r, style.Palette.Border.Alpha(opacity), radius)
	})
}

func skeletonOpacity(now time.Time, index int) float32 {
	elapsed := now.UnixMilli() - (time.Duration(index) * skeletonStagger).Milliseconds()
	period := skeletonPulse.Milliseconds()
	phase := float32((elapsed%period+period)%period) / float32(period)
	dim := float32(math.Abs(float64(1 - 2*phase)))
	return 1 - .48*ui.EaseInOut(1-dim)
}
