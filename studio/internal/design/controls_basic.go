package design

import "github.com/egoist/mygo/ui"

// Icon creates an SVG icon from a parsed asset or a named accessor.
func Icon[T *ui.SVG | func() *ui.SVG](c *ui.Context, source T) ui.Element {
	var svg *ui.SVG
	switch value := any(source).(type) {
	case *ui.SVG:
		svg = value
	case func() *ui.SVG:
		if value != nil {
			svg = value()
		}
	}
	return ui.Icon(c, svg)
}

// TextOptions selects inline editing behavior without input chrome.
type TextOptions struct {
	Editable *string
}

// TextControl wraps a display or inline-editable text element.
type TextControl struct {
	ui.Element
	input    ui.Element
	editable bool
}

// Changed reports a user edit to the bound string.
func (t *TextControl) Changed() bool {
	return t.editable && t.input.Changed()
}

// Submitted reports Enter in editable text.
func (t *TextControl) Submitted() bool {
	return t.editable && t.input.Submitted()
}

// Label sets the accessible name of the text or its inline editor.
func (t *TextControl) Label(label string) *TextControl {
	t.Element.Label(label)
	if t.editable {
		t.input.Label(label)
	}
	return t
}

// AutoFocus focuses the editor when inline editing is enabled.
func (t *TextControl) AutoFocus() *TextControl {
	if t.editable {
		t.input.AutoFocus()
	} else {
		t.Element.AutoFocus()
	}
	return t
}

// Text creates text inheriting the active theme and parent typography.
func Text(c *ui.Context, value string, options ...TextOptions) *TextControl {
	if len(options) > 1 {
		panic("design.Text: at most one options value")
	}
	var binding *string
	if len(options) == 1 {
		binding = options[0].Editable
	}
	if binding == nil {
		return &TextControl{Element: ui.Text(c, value)}
	}
	t := &TextControl{Element: ui.Box(c).MinWidth(0), editable: true}
	t.Element.Children(func() {
		ui.Text(c, *binding).SingleLine().MinWidth(1).Opacity(0).Unselectable().Role(ui.RoleNone)
		t.input = ui.TextInputBase(c, binding).Absolute().Top(0).Bottom(0).Left(0).Right(-1).MinWidth(0).FocusRing(false)
	})
	return t
}

// ButtonVariant selects a button's visual weight.
type ButtonVariant int

const (
	ButtonPrimary ButtonVariant = iota
	ButtonSecondary
	ButtonOutline
	ButtonGhost
	ButtonLink
	ButtonToolbar
)

// Button creates a labeled button in Studio's base variant style.
func Button(c *ui.Context, label string, variant ButtonVariant) ui.Element {
	if variant == ButtonLink {
		return dimmed(ui.Link(c, label, ""))
	}
	b := styleBaseButton(c, ui.ButtonBase(c), variant)
	if label != "" {
		b.Label(label)
		b.Children(func() { Text(c, label).SingleLine() })
	}
	return dimmed(b)
}

func styleBaseButton(c *ui.Context, b ui.Element, variant ButtonVariant) ui.Element {
	t := c.Theme()
	b.Padding(t.Space(1), t.Space(3))
	bg, hover, pressed, fg, border := t.Surface, t.SurfaceHover, t.SurfacePressed, t.Text, t.Border
	radius := t.Radius
	var shadow ui.Color
	switch variant {
	case ButtonPrimary:
		bg, hover, pressed, fg, border = t.Accent, t.AccentHover, t.AccentPressed, t.AccentText, ui.Color{}
	case ButtonSecondary:
		bg, fg = t.Background.Mix(t.Text, .08), t.Text
		hover, pressed = t.Background.Mix(t.Text, .12), t.Background.Mix(t.Text, .18)
	case ButtonOutline:
		bg, border = ui.Color{}, t.Border
	case ButtonGhost:
		bg, border = ui.Color{}, ui.Color{}
	case ButtonToolbar:
		bg, hover, pressed, shadow = toolbarFace(t)
		fg, border, radius = t.Text, t.Border.Alpha(0.8), t.Space(20)
	}
	if !b.IsDisabled() {
		switch {
		case b.Pressed():
			bg = pressed
		case b.Hovered():
			bg = hover
		}
	}
	if variant == ButtonPrimary {
		border = bg
	}
	b.Radius(radius).Background(bg).TextColor(fg).Border(1, border)
	if variant == ButtonToolbar {
		b.Shadow(0, 1, 2, 0, shadow.Alpha(0.5))
	}
	return b
}

func toolbarFace(t *ui.Theme) (face, hover, pressed, shadow ui.Color) {
	if t.Dark {
		return t.SurfaceHover, t.SurfaceHover.Mix(t.Text, 0.08), t.SurfacePressed, ui.RGBA(0, 0, 0, 0.4)
	}
	return t.Surface, t.SurfaceHover, t.SurfacePressed, ui.RGBA(0, 0, 0, 0.14)
}

func dimmed(e ui.Element) ui.Element {
	if e.IsDisabled() {
		e.Opacity(0.45)
	}
	return e
}

// IconButtonStyle selects an icon-only button's face and size.
type IconButtonStyle int

const (
	IconButtonPlain IconButtonStyle = iota
	IconButtonToolbar
	IconButtonCompact
)

// IconButton creates an icon-only button with an accessible label and tooltip.
func IconButton(c *ui.Context, icon *ui.SVG, label string, style IconButtonStyle) ui.Element {
	t := c.Theme()
	size, glyph := max(32, t.Rem(2)), t.Rem(1.25)
	if style == IconButtonCompact {
		size, glyph = max(20, t.Rem(1.25)), t.Rem(.875)
	}
	var b ui.Element
	switch style {
	case IconButtonToolbar:
		b = Button(c, "", ButtonToolbar).Label(label).Size(size, size).Padding(0)
		b.Children(func() { Icon(c, icon).Size(t.Rem(1.125), t.Rem(1.125)) })
	default:
		b = ui.ButtonBase(c).Size(size, size).Radius(t.Radius).TextColor(t.TextMuted).Label(label)
		var face ui.Color
		resolved := false
		b.Draw(func(p *ui.Painter, r ui.Rect) {
			if !resolved {
				resolved = true
				switch {
				case b.IsDisabled():
				case b.Pressed():
					face = t.Text.Alpha(0.14)
				case b.Hovered():
					face = t.Text.Alpha(0.08)
				}
			}
			if face.A > 0 {
				p.Fill(r, face, t.Radius)
			}
		}).Children(func() {
			Icon(c, icon).Size(glyph, glyph)
		})
	}
	Tooltip(c, b, label)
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
func ScrollView(c *ui.Context, options ScrollViewOptions) ui.Element {
	switch options.Axes {
	case ScrollHorizontal:
		return ui.ScrollHorizontal(c)
	case ScrollBoth:
		return ui.ScrollBoth(c)
	default:
		return ui.Scroll(c)
	}
}

// DialogOptions controls dismissal and accessible metadata for modal dialogs.
type DialogOptions struct {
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
