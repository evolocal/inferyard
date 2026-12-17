package shell

import (
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

// IconButton creates a transparent header icon button with a tooltip and label.
func IconButton(c *ui.Context, icon *ui.SVG, label string) ui.Element {
	return design.IconButton(c, icon, label, design.IconButtonPlain)
}

func iconButton(c *ui.Context, icon *ui.SVG, label string, iconSize float32) ui.Element {
	t := c.Theme()
	size := max(32, t.Rem(2))
	b := ui.ButtonBase(c).Size(size, size).Radius(t.Radius).
		TextColor(t.TextMuted).Label(label)
	b.Draw(func(p *ui.Painter, r ui.Rect) {
		if b.IsDisabled() {
			return
		}
		if b.Pressed() {
			p.Fill(r, t.Text.Alpha(0.14), t.Radius)
		} else if b.Hovered() {
			p.Fill(r, t.Text.Alpha(0.08), t.Radius)
		}
	}).Children(func() {
		design.Icon(c, icon).Size(iconSize, iconSize)
	})
	design.Tooltip(c, b, label)
	return b
}

func (s *Shell) resizeHandle(c *ui.Context, width, maxWidth float32) {
	handle := ui.Box(c).Key("left-resize").Absolute().Left(width - 3).Top(0).Bottom(0).Width(6).
		Cursor(ui.CursorResizeEW).Focusable().Role(ui.RoleSplitter).Label(l10n.T(c.Locale(), "common.shell.resize_sidebar"))
	next := width
	if dx, _, held := handle.Dragged(); held {
		handle.Focus()
		next += dx
	}
	if handle.Shortcut(0, ui.KeyLeft) {
		next -= 10
	}
	if handle.Shortcut(0, ui.KeyRight) {
		next += 10
	}
	if handle.DoubleClicked() {
		s.leftWidth = float32(s.options.LeftWidth)
		c.Invalidate()
	} else if next != width {
		s.leftWidth = max(float32(s.options.LeftMinWidth), min(next, maxWidth))
		c.Invalidate()
	}
	handle.FocusRing(handle.FocusVisible())
}

func shellSeparator(c *ui.Context) {
	ui.Box(c).Key("separator").Absolute().Left(0).Top(0).Bottom(0).Width(1).Background(c.Theme().Border)
}
