package shell

import (
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type shellCaptionWindow interface {
	Minimize()
	ToggleMaximize()
	IsMaximized() bool
	Close()
}

var (
	panelLeftOnce sync.Once
	panelLeftIcon *ui.SVG
	minusOnce     sync.Once
	minusIcon     *ui.SVG
)

func panelLeftSVG() *ui.SVG {
	panelLeftOnce.Do(func() {
		panelLeftIcon = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="18" height="18" x="3" y="3" rx="2"/><path d="M9 3v18"/></svg>`))
	})
	return panelLeftIcon
}

func minusSVG() *ui.SVG {
	minusOnce.Do(func() {
		minusIcon = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12h14"/></svg>`))
	})
	return minusIcon
}

func (s *Shell) captionButtons() {
	c := ui.Current()
	w := s.host
	loc := c.Locale()
	iconSizeFn := func() float32 { return c.Theme().Rem(0.875) }
	ui.Row().Key("window-controls").Style(style.NoShrink(true), style.Gap(4), style.Align(style.Center)).Children(func() {
		iconButton(minusSVG(), l10n.T(loc, "common.shell.minimize_window"), iconSizeFn).
			Style(style.Padding(func() style.Edges { return style.Pad(c.Theme().Space(1), 0, 0, 0) })).
			OnClick(func() {
				if w != nil {
					w.Minimize()
				}
			})

		maxLabel := func() string {
			if s.maximized.Get() {
				return l10n.T(c.Locale(), "common.shell.restore_window")
			}
			return l10n.T(c.Locale(), "common.shell.maximize_window")
		}
		sizeFn := func() float32 { return max(32, c.Theme().Rem(2)) }
		maxBtn := ui.ButtonBase().Style(
			style.Width(sizeFn),
			style.Height(sizeFn),
			style.Radius(func() float32 { return c.Theme().Radius }),
			style.TextColor(style.Palette.TextMuted),
			style.Hover(style.Background(style.Palette.Text.Alpha(0.08))),
			style.Pressed(style.Background(style.Palette.Text.Alpha(0.14))),
			style.Disabled(style.Background(style.Transparent), style.Opacity(0.45)),
		).Label(maxLabel).MaximizeButton().OnClick(func() {
			if w != nil {
				w.ToggleMaximize()
			}
		})
		maxBtn.Children(func() {
			ui.Icon(func() *ui.SVG {
				if s.maximized.Get() {
					return kubai.Copy()
				}
				return kubai.Square()
			}).Style(style.Width(iconSizeFn), style.Height(iconSizeFn))
		})
		design.Tooltip(maxBtn, l10n.T(loc, "common.shell.maximize_window"))

		iconButton(kubai.X(), l10n.T(loc, "common.shell.close_window"), iconSizeFn).Style(
			style.Hover(style.Background(style.RGB(232, 17, 35)), style.TextColor(style.RGB(255, 255, 255))),
			style.Pressed(style.Background(style.RGB(196, 43, 28)), style.TextColor(style.RGB(255, 255, 255))),
			style.Disabled(style.Background(style.Transparent), style.TextColor(style.Palette.TextMuted)),
		).OnClick(func() {
			if w != nil {
				w.Close()
			}
		})
	})
}

func captionWidth() float32 {
	c := ui.Current()
	return 3*max(32, c.Theme().Rem(2)) + 2*4
}
