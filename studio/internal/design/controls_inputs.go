package design

import (
	"math"
	"time"

	"github.com/egoist/mygo/plugins/glass"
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
	ui.SelectParts[T]
	c         *ui.Context
	selected  *T
	searching bool
	options   []selectOption[T]
}

type selectOption[T comparable] struct {
	value T
	item  ui.Element
}

// Popup shows a themed, shadowed panel while the select menu is open.
func (s *SelectParts[T]) Popup(build func(panel ui.Element)) ui.Element {
	t := s.c.Theme()
	s.options = s.options[:0]
	popup := s.SelectParts.Popup(func(panel ui.Element) {
		panel.Padding(t.Space(1)).Radius(t.Radius*1.5).Material(glass.Glass{Tint: t.Background.Alpha(.92)}).Border(1, t.Border).
			Shadow(0, t.Space(1), t.Space(4), 0, ui.RGBA(0, 0, 0, 0.14))
		build(panel)
	})
	if s.searching {
		s.highlightResult()
	}
	return popup
}

func (s *SelectParts[T]) highlightResult() {
	first := -1
	for i, option := range s.options {
		if option.item.Highlighted() {
			return
		}
		if first < 0 && !option.item.IsDisabled() {
			first = i
		}
	}
	if first >= 0 {
		s.Highlight(s.options[first].value)
	}
}

// Item creates a themed option row inside SelectParts.Popup.
func (s *SelectParts[T]) Item(value T) ui.Element {
	t := s.c.Theme()
	item := s.SelectParts.Item(value).Padding(t.Space(2), t.Space(3)).Radius(t.Radius).
		Background(ui.Color{}).TextColor(t.Text)
	s.options = append(s.options, selectOption[T]{value, item})
	if value == *s.selected {
		item.Background(t.Text.Alpha(.1))
	} else if item.Hovered() {
		item.Background(t.Text.Alpha(.04))
	}
	return item
}

// SearchField adds an optional search input inside Popup.
func (s *SelectParts[T]) SearchField(query *string) ui.Element {
	t := s.c.Theme()
	s.searching = true
	input := TextBox(s.c, query, TextBoxOptions{LeadingIcon: kubai.Search()}).
		FillWidth().AutoFocus().Border(1, t.Border).Radius(t.Radius).Margin(0, 0, t.Space(2), 0)
	if input.Shortcut(0, ui.KeyDown) || input.Shortcut(0, ui.KeyUp) {
		s.Trigger.Focus()
	}
	return input
}

// Select creates a dropdown choosing *selected from options built in Popup.
func Select[T comparable](c *ui.Context, selected *T) *SelectParts[T] {
	sel := ui.SelectBase(c, selected)
	styleSelectTrigger(c, sel.Trigger)
	return &SelectParts[T]{SelectParts: sel, c: c, selected: selected}
}

func styleSelectTrigger(c *ui.Context, b ui.Element) {
	t := c.Theme()
	b.Padding(t.Space(1), t.Space(6), t.Space(1), t.Space(3)).Radius(t.Radius)
	b.Justify(ui.Start)
	bg := t.Surface
	if !b.IsDisabled() {
		switch {
		case b.Pressed():
			bg = t.SurfacePressed
		case b.Hovered():
			bg = t.SurfaceHover
		}
	}
	b.Background(bg).TextColor(t.Text).Border(1, t.Border)
	b.DrawOver(func(p *ui.Painter, r ui.Rect) {
		s := t.Space(2)
		cx := r.X + r.W - t.Space(3)
		cy := r.Y + r.H/2
		var path ui.Path
		path.MoveTo(cx-s*0.35, cy-s*0.15).LineTo(cx, cy+s*0.2).LineTo(cx+s*0.35, cy-s*0.15)
		p.StrokePath(&path, 1.5, t.TextMuted)
	})
	dimmed(b)
}

// TextBoxOptions configures TextBox editing behavior and leading ornaments.
type TextBoxOptions struct {
	Multiline   bool
	ReadOnly    bool
	LeadingIcon *ui.SVG
	LeadingText string
}

// TextBox creates a single-line or multiline text input editing *value.
func TextBox(c *ui.Context, value *string, options TextBoxOptions) ui.Element {
	var e ui.Element
	if options.Multiline {
		e = ui.TextAreaBase(c, value)
	} else {
		e = ui.TextInputBase(c, value)
	}
	return styleTextBox(c, e, options)
}

func styleTextBox(c *ui.Context, e ui.Element, options TextBoxOptions) ui.Element {
	t := c.Theme()
	if options.Multiline {
		e.MinHeight(t.Space(20))
	}
	e.ReadOnly(options.ReadOnly)
	background, border := t.Surface, t.Border
	if options.ReadOnly {
		background = background.Mix(t.Text, 0.04)
	}
	background = background.Alpha(0.5)
	if !e.IsDisabled() {
		switch {
		case e.Focused() && !options.ReadOnly:
			border = t.Accent
		case e.Focused() || e.Hovered():
			border = t.Border.Mix(t.Text, 0.25)
		}
	}
	e.Padding(t.Space(1), t.Space(3)).Radius(t.Radius).Background(background).Border(1, border)
	if options.LeadingIcon != nil || options.LeadingText != "" {
		span := ui.Span{Text: options.LeadingText, Color: t.TextMuted}
		width, height := c.MeasureText(0, span)
		left := t.Space(3)
		if options.LeadingIcon != nil {
			left = t.Space(8)
		}
		inset := left
		if options.LeadingText != "" {
			inset += width + t.Space(2)
		}
		e.Padding(t.Space(1), t.Space(3), t.Space(1), inset)
		e.DrawOver(func(p *ui.Painter, r ui.Rect) {
			if icon := options.LeadingIcon; icon != nil {
				size := t.Space(4)
				y := r.Y + (r.H-size)/2
				if options.Multiline {
					y = r.Y + 1 + t.Space(1)
				}
				p.Icon(icon, ui.Rect{X: r.X + t.Space(3), Y: y, W: size, H: size}, t.TextMuted)
			}
			if options.LeadingText != "" {
				y := r.Y + (r.H-height)/2
				if options.Multiline {
					y = r.Y + 1 + t.Space(1)
				}
				p.Clip(r, t.Radius, func() { p.RichText(r.X+1+left, y, 0, span) })
			}
		})
	}
	return dimmed(e)
}

// Checkbox creates a checkbox toggling *checked with an accessible label.
func Checkbox(c *ui.Context, checked *bool, label string) ui.Element {
	t := c.Theme()
	row := ui.CheckboxBase(c, checked).Gap(t.Space(2)).FocusRing(false)
	on, focus := *checked, row.FocusVisible()
	row.Children(func() {
		box := ui.Box(c).Size(t.Space(4), t.Space(4)).Radius(t.Space(1)).Shrink(0).PassThrough()
		border := t.Border.Mix(t.Text, 0.25)
		if !on && row.Hovered() {
			border = t.Accent
		}
		if on {
			box.Background(t.Accent)
		} else {
			box.Background(t.Surface).Border(1, border)
		}
		box.DrawOver(func(p *ui.Painter, r ui.Rect) {
			if on {
				var path ui.Path
				path.MoveTo(r.X+r.W*0.22, r.Y+r.H*0.52).
					LineTo(r.X+r.W*0.42, r.Y+r.H*0.71).
					LineTo(r.X+r.W*0.78, r.Y+r.H*0.31)
				p.StrokePath(&path, 2, t.AccentText)
			}
			if focus {
				p.FocusRing(r, [4]float32{t.Radius, t.Radius, t.Radius, t.Radius})
			}
		})
		if label != "" {
			row.Label(label)
			Text(c, label)
		}
	})
	return dimmed(row)
}

// SwitchOptions controls switch label visibility and density.
type SwitchOptions struct {
	HideLabel bool
	Compact   bool
}

type switchDrag struct {
	pressed, grab, moved, carry bool
	x, from, pos                float32
	at                          time.Time
}

const (
	switchDragSlop = 3
	switchTap      = 120 * time.Millisecond
	switchLift     = 150 * time.Millisecond
)

// Switch creates a toggle switch bound to *on with an accessible label.
func Switch(c *ui.Context, on *bool, label string, options ...SwitchOptions) ui.Element {
	var o SwitchOptions
	if len(options) > 0 {
		o = options[0]
	}
	t := c.Theme()
	row := ui.Row(c).Gap(t.Space(2))
	row.Children(func() {
		w, h := t.Space(10), t.Space(5)
		if o.Compact {
			w, h = 30, t.Space(4)
		}
		in := float32(2)
		kh := h - 2*in
		kw := 1.3 * kh
		travel := w - 2*in - kw
		value := *on
		sw := ui.SwitchBase(c, &value).Size(w, h).Radius(h / 2)
		if label != "" {
			sw.Label(label)
		}
		drag := ui.Local(sw, "switch-drag", func() switchDrag { return switchDrag{} })
		_, _, pressed := sw.Dragged()
		pressed = pressed && !sw.IsDisabled()
		x, _, _ := sw.PointerPosition()
		switch {
		case pressed:
			if !drag.pressed {
				from := boolToFloat(*on)
				left := in + from*travel
				*drag = switchDrag{pressed: true, x: x, from: from, at: c.Now(), grab: x >= left-in && x <= left+kw+in}
				if drag.grab {
					c.After(switchTap)
				}
			}
			if drag.grab && !drag.moved && max(x-drag.x, drag.x-x) >= switchDragSlop {
				drag.moved = true
			}
			if drag.moved {
				drag.pos = max(0, min(1, drag.from+(x-drag.x)/travel))
			}
		case drag.pressed:
			switch {
			case drag.moved:
				value = drag.pos >= 0.5
			case drag.grab && c.Now().Sub(drag.at) >= switchTap:
				value = *on
			}
			*drag = switchDrag{carry: drag.moved}
		}
		if value != *on {
			*on = value
			sw.SetChanged()
		}
		sw.Checked(*on)
		var pos float32
		if drag.moved {
			pos = sw.Jump("knob", drag.pos)
		} else {
			pos = sw.AnimateTo("knob", boolToFloat(*on), ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseInOut})
		}
		if !pressed && sw.Settled("knob") {
			drag.carry = false
		}
		lifted := pressed && drag.grab && (drag.moved || c.Now().Sub(drag.at) >= switchTap)
		held := sw.Animate("held", boolToFloat(lifted || drag.carry), switchLift)
		off := t.Border.Mix(t.Text, 0.15)
		sw.Background(off.Mix(t.Accent, pos))
		sw.Draw(func(p *ui.Painter, r ui.Rect) {
			lw, lh := kw+(1.75*r.H-kw)*held, kh+(1.5*r.H-kh)*held
			cx, cy := r.X+in+kw/2+pos*travel, r.Y+r.H/2
			k := ui.Rect{X: cx - lw/2, Y: cy - lh/2, W: lw, H: lh}
			paintSwitchKnob(p, k, held, func(rad float32) { paintClearLens(p, k, rad, 0.3*min(lw, lh)) })
		})
		if label != "" && !o.HideLabel {
			Text(c, label)
		}
	})
	return dimmed(row)
}

func paintSwitchKnob(p *ui.Painter, k ui.Rect, held float32, lens func(rad float32)) {
	face, drop := ui.RGB(255, 255, 255), ui.RGBA(0, 0, 0, .14)
	rad := min(k.W, k.H) / 2
	if held > 0 {
		p.Shadow(k, rad, 0, 8, 14, -3, drop.Alpha(held))
	}
	if held < 1 {
		p.Shadow(k, rad, 0, .5, 1, 0, ui.RGBA(0, 0, 0, .08*(1-held)))
		p.Shadow(k, rad, 0, 1.5, 7, 0, ui.RGBA(0, 0, 0, .1*(1-held)))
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
		{bezel * s, 1.6 * bezel * s, 0.35, 1},
		{},
		{0.125, 1.082, 1, 1},
		{float32(math.Cos(math.Pi / 2)), float32(math.Sin(math.Pi / 2))},
		{},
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
func Skeleton(c *ui.Context, options SkeletonOptions) ui.Element {
	t := c.Theme()
	reduced := c.Preferences().ReduceMotion
	lines := options.Lines
	if lines == 0 {
		lines = 3
	}
	lines = max(1, min(lines, 6))
	label := options.Label
	if label == "" {
		label = l10n.T(c.Locale(), "common.loading_content")
	}
	e := ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Gap(t.Space(4)).
		Role(ui.RoleStatus).Label(label)
	e.Children(func() {
		index := 0
		if options.Avatar {
			skeletonBlock(c, index, reduced, true).Size(t.Space(9), t.Space(9)).Shrink(0)
			index++
		}
		ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space(3)).Padding(t.Space(1), 0, 0, 0).Children(func() {
			for i := range lines {
				width, height := float32(100), t.Space(3)
				if i == 0 {
					width, height = 48, t.Space(4)
				}
				if i == lines-1 {
					width = 72
				}
				skeletonBlock(c, index+i, reduced, false).WidthPercent(width).Height(height)
			}
		})
	})
	return e
}

func skeletonBlock(c *ui.Context, index int, reduced, round bool) ui.Element {
	t := c.Theme()
	return ui.Box(c).Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		radius := t.Radius
		if round {
			radius = min(r.W, r.H) / 2
		}
		opacity := float32(1)
		if !reduced {
			p.AnimationFrame()
			opacity = skeletonOpacity(p.Now(), index)
		}
		p.Fill(r, t.Border.Alpha(opacity), radius)
	})
}

func skeletonOpacity(now time.Time, index int) float32 {
	elapsed := now.UnixMilli() - (time.Duration(index) * skeletonStagger).Milliseconds()
	period := skeletonPulse.Milliseconds()
	phase := float32((elapsed%period+period)%period) / float32(period)
	dim := 1 - 2*phase
	if dim < 0 {
		dim = -dim
	}
	return 1 - .48*ui.EaseInOut(1-dim)
}
