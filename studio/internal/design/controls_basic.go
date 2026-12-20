package design

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Icon creates an SVG icon from a parsed asset or a named accessor.
func Icon[T *ui.SVG | func() *ui.SVG](source T) ui.Element {
	var svg *ui.SVG
	switch value := any(source).(type) {
	case *ui.SVG:
		svg = value
	case func() *ui.SVG:
		if value != nil {
			svg = value()
		}
	}
	return ui.Icon(svg)
}

// Text creates text inheriting the active theme and parent typography.
func Text(value string) ui.Element {
	return ui.Text(value)
}

// ButtonVariant selects a button's visual weight.
type ButtonVariant int

const (
	ButtonPrimary ButtonVariant = iota
	ButtonSecondary
	ButtonOutline
	ButtonGhost
	ButtonLink
)

// Button creates a labeled button in Studio's base variant style.
func Button(label string, variant ButtonVariant) ui.Element {
	if variant == ButtonLink {
		return dimmed(ui.Link(label, ""))
	}
	b := styleBaseButton(ui.ButtonBase(), variant)
	if label != "" {
		b.Label(label)
		b.Children(func() { Text(label).Style(s.SingleLine(true)) })
	}
	return dimmed(b)
}

func styleBaseButton(b ui.Element, variant ButtonVariant) ui.Element {
	c := ui.Current()
	return b.Style(s.Dynamic(func() s.Attr {
		t := c.Theme()
		bg, hover, pressed, fg, border := s.Palette.Surface, s.Palette.SurfaceHover, s.Palette.SurfacePressed, s.Palette.Text, s.Palette.Border
		hoverBorder, pressedBorder := border, border
		switch variant {
		case ButtonPrimary:
			bg, hover, pressed, fg = s.Palette.Accent, s.Palette.AccentHover, s.Palette.AccentPressed, s.Palette.AccentText
			border, hoverBorder, pressedBorder = bg, hover, pressed
		case ButtonSecondary:
			bg, fg = t.Background.Mix(t.Text, .08), s.Palette.Text
			hover, pressed = t.Background.Mix(t.Text, .12), t.Background.Mix(t.Text, .18)
		case ButtonOutline:
			bg, border = s.Transparent, s.Palette.Border
			hoverBorder, pressedBorder = border, border
		case ButtonGhost:
			bg, border = s.Transparent, s.Transparent
			hoverBorder, pressedBorder = border, border
		}
		return s.Of(
			s.Padding(t.Space(1), t.Space(3)),
			s.Radius(t.Radius),
			s.Background(bg),
			s.TextColor(fg),
			s.BorderWidth(1),
			s.BorderColor(border),
			s.Hover(s.Background(hover), s.BorderColor(hoverBorder)),
			s.Pressed(s.Background(pressed), s.BorderColor(pressedBorder)),
			s.Disabled(s.Background(bg), s.BorderColor(border)),
		)
	}))
}

func dimmed(e ui.Element) ui.Element {
	return e.Style(s.Disabled(s.Opacity(0.45)))
}

// IconButtonStyle selects an icon-only button's face and size.
type IconButtonStyle int

const (
	IconButtonPlain IconButtonStyle = iota
	IconButtonCompact
)

// IconButton creates an icon-only button with an accessible label and tooltip.
func IconButton(icon *ui.SVG, label string, st IconButtonStyle) ui.Element {
	c := ui.Current()
	sizeFn := func() float32 {
		t := c.Theme()
		if st == IconButtonCompact {
			return max(20, t.Rem(1.25))
		}
		return max(32, t.Rem(2))
	}
	glyphFn := func() float32 {
		t := c.Theme()
		if st == IconButtonCompact {
			return t.Rem(.875)
		}
		return t.Rem(1.25)
	}
	b := ui.ButtonBase().Style(
		s.Width(sizeFn),
		s.Height(sizeFn),
		s.Radius(func() float32 { return c.Theme().Radius }),
		s.TextColor(s.Palette.TextMuted),
		s.Hover(s.Background(s.Palette.Text.Alpha(0.08))),
		s.Pressed(s.Background(s.Palette.Text.Alpha(0.14))),
		s.Disabled(s.Background(s.Transparent), s.Opacity(0.45)),
	).Label(label)
	b.Children(func() {
		Icon(icon).Style(s.Width(glyphFn), s.Height(glyphFn))
	})
	Tooltip(b, label)
	return b
}

// ScrollAxes selects the scrolling directions of ScrollView.
type ScrollAxes uint8

const (
	ScrollVertical ScrollAxes = iota
	ScrollHorizontal
	ScrollBoth
)

// ScrollViewOptions configures a ScrollView.
type ScrollViewOptions struct {
	Axes ScrollAxes
}

// ScrollView creates a scroll container matching the requested axes.
func ScrollView(options ScrollViewOptions) ui.Element {
	switch options.Axes {
	case ScrollHorizontal:
		return ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX))
	case ScrollBoth:
		return ui.ScrollView().Style(s.Overflow(s.ScrollBoth))
	default:
		return ui.ScrollView()
	}
}

// DialogOptions controls dismissal and accessible metadata for modal dialogs.
type DialogOptions struct {
	Key                  string
	DisableBackdropClose bool
	DisableEscapeClose   bool
	Label                string
	Inset                float32
	WindowDragHeight     float32
	DisableWindowDrag    bool
}

// DialogResult reports the user's decision in the frame a dialog resolves.
type DialogResult uint8

const (
	DialogNone DialogResult = iota
	DialogConfirmed
	DialogCancelled
)

// AlertDialogOptions configures a confirmation or notice alert dialog.
type AlertDialogOptions struct {
	DialogOptions
	Title, Message            string
	ConfirmLabel, CancelLabel string
	HideCancel                bool
}
