package shell

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

// IconButton creates a transparent header icon button with a tooltip and label.
func IconButton(icon *ui.SVG, label string) ui.Element {
	return design.IconButton(icon, label, design.IconButtonPlain)
}

func iconButton(icon *ui.SVG, label string, iconSize func() float32) ui.Element {
	c := ui.Current()
	sizeFn := func() float32 { return max(32, c.Theme().Rem(2)) }
	b := ui.ButtonBase().Style(
		style.Width(sizeFn),
		style.Height(sizeFn),
		style.Radius(func() float32 { return c.Theme().Radius }),
		style.TextColor(style.Palette.TextMuted),
		style.Hover(style.Background(style.Palette.Text.Alpha(0.08))),
		style.Pressed(style.Background(style.Palette.Text.Alpha(0.14))),
		style.Disabled(style.Background(style.Transparent), style.Opacity(0.45)),
	).Label(label)
	b.Children(func() {
		design.Icon(icon).Style(style.Width(iconSize), style.Height(iconSize))
	})
	design.Tooltip(b, label)
	return b
}

func (s *Shell) resizeHandle(widthFn, maxWidthFn func() float32) {
	c := ui.Current()
	handle := ui.Box().Key("left-resize").Style(
		style.Position(style.Absolute),
		style.Left(func() float32 { return widthFn() - 3 }),
		style.Top(0),
		style.Bottom(0),
		style.Width(6),
		style.Cursor(style.CursorResizeEW),
	).Focusable().Role(ui.RoleSplitter).Label(l10n.T(c.Locale(), "common.shell.resize_sidebar"))

	var dragging bool
	var startX, startW float32
	clamp := func(w float32) float32 {
		return max(float32(s.options.LeftMinWidth), min(w, ui.Untrack(maxWidthFn)))
	}
	handle.OnPointer(func(ev ui.PointerEvent) {
		if ev.Button != 0 {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			handle.Focus()
			if ev.Clicks == 2 {
				dragging = false
				s.leftWidth.Set(clamp(float32(s.options.LeftWidth)))
				return
			}
			dragging = true
			startX = ev.Window.X
			startW = ui.Untrack(widthFn)
		case ui.PointerMove:
			if !dragging {
				return
			}
			s.leftWidth.Set(clamp(startW + (ev.Window.X - startX)))
		case ui.PointerRelease, ui.PointerCancel:
			dragging = false
		}
	})
	handle.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods != 0 {
			return false
		}
		switch ev.Key {
		case ui.KeyLeft:
			s.leftWidth.Set(clamp(ui.Untrack(widthFn) - 10))
			return true
		case ui.KeyRight:
			s.leftWidth.Set(clamp(ui.Untrack(widthFn) + 10))
			return true
		default:
			return false
		}
	})
}

func shellSeparator() {
	ui.Box().Key("separator").Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Bottom(0), style.Width(1), style.Background(style.Palette.Border))
}
