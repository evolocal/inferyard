package design

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// BasePalette returns Studio's base light or dark ui.Theme before accent
// overrides from ApplyPalette are applied.
func BasePalette(dark bool) *ui.Theme {
	if dark {
		return darkBasePalette()
	}
	return lightBasePalette()
}

func lightBasePalette() *ui.Theme {
	t := ui.LightTheme()
	accent := s.Hex("#bd481b")
	black := s.RGB(0, 0, 0)
	t.Background = s.Hex("#fcfbf9")
	t.Surface = s.Hex("#fefefd")
	t.SurfaceHover = s.Hex("#eceae4")
	t.SurfacePressed = s.Hex("#d9d7d2")
	t.Border = s.Hex("#deded5")
	t.Text = s.Hex("#33332f")
	t.TextMuted = s.Hex("#72726a")
	t.Accent = accent
	t.AccentHover = accent.Mix(black, 0.12)
	t.AccentPressed = accent.Mix(black, 0.25)
	t.AccentText = s.Hex("#ffffff")
	t.Danger = s.Hex("#b4444c")
	t.Warning = s.Hex("#b45309")
	t.Success = s.Hex("#059669")
	t.Selection = s.RGBA(230, 101, 43, 0.22)
	t.Focus = s.RGBA(185, 71, 22, 0.55)
	t.Scrollbar = t.Text.Alpha(.30)
	t.Radius = 8
	return t
}

func darkBasePalette() *ui.Theme {
	t := ui.DarkTheme()
	t.Dark = true
	accent := s.Hex("#ed986e")
	black := s.RGB(0, 0, 0)
	white := s.RGB(255, 255, 255)
	t.Background = s.Hex("#211f1c")
	t.Surface = s.Hex("#2b2925")
	t.SurfaceHover = s.Hex("#36332e")
	t.SurfacePressed = s.Hex("#403c36")
	t.Border = s.Hex("#504b43")
	t.Text = s.Hex("#eeeae2")
	t.TextMuted = s.Hex("#bdb6aa")
	t.Accent = accent
	t.AccentHover = accent.Mix(white, 0.12)
	t.AccentPressed = accent.Mix(black, 0.12)
	t.AccentText = s.Hex("#291b14")
	t.Danger = s.Hex("#e58f95")
	t.Warning = s.Hex("#e6b567")
	t.Success = s.Hex("#79bea1")
	t.Selection = accent.Alpha(0.24)
	t.Focus = accent.Alpha(0.8)
	t.Scrollbar = t.Text.Alpha(.35)
	t.Radius = 8
	return t
}
