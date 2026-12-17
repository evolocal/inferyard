package design

import "github.com/egoist/mygo/ui"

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
	accent := ui.Hex("#bd481b")
	black := ui.RGB(0, 0, 0)
	t.Background = ui.Hex("#fcfbf9")
	t.Surface = ui.Hex("#fefefd")
	t.SurfaceHover = ui.Hex("#eceae4")
	t.SurfacePressed = ui.Hex("#d9d7d2")
	t.Border = ui.Hex("#deded5")
	t.Text = ui.Hex("#33332f")
	t.TextMuted = ui.Hex("#72726a")
	t.Accent = accent
	t.AccentHover = accent.Mix(black, 0.12)
	t.AccentPressed = accent.Mix(black, 0.25)
	t.AccentText = ui.Hex("#ffffff")
	t.Danger = ui.Hex("#b4444c")
	t.Warning = ui.Hex("#b45309")
	t.Success = ui.Hex("#059669")
	t.Selection = ui.RGBA(230, 101, 43, 0.22)
	t.Focus = ui.RGBA(185, 71, 22, 0.55)
	t.Scrollbar = t.Text.Alpha(.30)
	t.Radius = 8
	return t
}

func darkBasePalette() *ui.Theme {
	t := ui.DarkTheme()
	t.Dark = true
	accent := ui.Hex("#ed986e")
	black := ui.RGB(0, 0, 0)
	white := ui.RGB(255, 255, 255)
	t.Background = ui.Hex("#211f1c")
	t.Surface = ui.Hex("#2b2925")
	t.SurfaceHover = ui.Hex("#36332e")
	t.SurfacePressed = ui.Hex("#403c36")
	t.Border = ui.Hex("#504b43")
	t.Text = ui.Hex("#eeeae2")
	t.TextMuted = ui.Hex("#bdb6aa")
	t.Accent = accent
	t.AccentHover = accent.Mix(white, 0.12)
	t.AccentPressed = accent.Mix(black, 0.12)
	t.AccentText = ui.Hex("#291b14")
	t.Danger = ui.Hex("#e58f95")
	t.Warning = ui.Hex("#e6b567")
	t.Success = ui.Hex("#79bea1")
	t.Selection = accent.Alpha(0.24)
	t.Focus = accent.Alpha(0.8)
	t.Scrollbar = t.Text.Alpha(.35)
	t.Radius = 8
	return t
}
