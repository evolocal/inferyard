package shell

import (
	"sync"

	"github.com/egoist/mygo/ui"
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

func (s *Shell) captionButtons(c *ui.Context) {
	w, _ := s.host.(shellCaptionWindow)
	loc := c.Locale()
	iconSize := c.Theme().Rem(0.875)
	ui.Row(c).Key("window-controls").Shrink(0).Gap(4).AlignItems(ui.Center).Children(func() {
		minimize := iconButton(c, minusSVG(), l10n.T(loc, "common.shell.minimize_window"), iconSize).
			Padding(c.Theme().Space(1), 0, 0, 0)
		if minimize.Clicked() && w != nil {
			w.Minimize()
		}
		icon, label := kubai.Square(), l10n.T(loc, "common.shell.maximize_window")
		if w != nil && w.IsMaximized() {
			icon, label = kubai.Copy(), l10n.T(loc, "common.shell.restore_window")
		}
		if iconButton(c, icon, label, iconSize).MaximizeButton().Clicked() && w != nil {
			w.ToggleMaximize()
		}
		closeButton := iconButton(c, kubai.X(), l10n.T(loc, "common.shell.close_window"), iconSize)
		if closeButton.Hovered() || closeButton.Pressed() {
			closeButton.TextColor(ui.RGB(255, 255, 255))
		}
		closeButton.Draw(func(p *ui.Painter, r ui.Rect) {
			if closeButton.IsDisabled() {
				return
			}
			if closeButton.Pressed() {
				p.Fill(r, ui.RGB(196, 43, 28), c.Theme().Radius)
			} else if closeButton.Hovered() {
				p.Fill(r, ui.RGB(232, 17, 35), c.Theme().Radius)
			}
		})
		if closeButton.Clicked() && w != nil {
			w.Close()
		}
	})
}

func captionWidth(c *ui.Context) float32 {
	return 3*max(32, c.Theme().Rem(2)) + 2*4
}
