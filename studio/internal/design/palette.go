package design

import (
	"sync/atomic"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

type StateColorScale struct {
	Solid    ui.Color
	Fg       ui.Color
	SubtleBg ui.Color
	Border   ui.Color
}

type ColorTokens struct {
	Canvas, Sunken, Surface, SurfaceHover, SurfacePressed, Elevated, Backdrop ui.Color
	BorderSubtle, BorderDefault, BorderStrong, BorderFocus                    ui.Color
	FgPrimary, FgSecondary, FgTertiary, FgDisabled, FgOnAccent                ui.Color
	Accent, AccentHover, AccentPressed, AccentSubtleBg, AccentSelection       ui.Color
	Neutral, Active, Info, Success, Warning, Danger                           StateColorScale
	Chart                                                                     [6]ui.Color
}

type windowAppearancePrefs struct {
	accent   string
	fontSize string
}

var (
	defaultAccentPtr   atomic.Pointer[string]
	defaultFontSizePtr atomic.Pointer[string]
)

func windowAppearanceFor(c *ui.Context) *windowAppearancePrefs {
	if c == nil {
		return nil
	}
	root := c.Root()
	if !root.Valid() {
		return nil
	}
	return ui.Local(root, "design.appearance", func() windowAppearancePrefs { return windowAppearancePrefs{} })
}

func SetDefaultAccent(accent string) {
	normalized := NormalizeAccent(accent)
	defaultAccentPtr.Store(&normalized)
}

func DefaultAccent() string {
	if p := defaultAccentPtr.Load(); p != nil {
		return NormalizeAccent(*p)
	}
	return AccentCobalt
}

func SetWindowAccent(c *ui.Context, accent string) {
	if prefs := windowAppearanceFor(c); prefs != nil {
		prefs.accent = NormalizeAccent(accent)
	}
}

func AccentFor(c *ui.Context) string {
	if prefs := windowAppearanceFor(c); prefs != nil && prefs.accent != "" {
		return NormalizeAccent(prefs.accent)
	}
	return DefaultAccent()
}

func SetDefaultFontSize(size string) {
	normalized := NormalizeFontSize(size)
	defaultFontSizePtr.Store(&normalized)
}

func DefaultFontSize() string {
	if p := defaultFontSizePtr.Load(); p != nil {
		return NormalizeFontSize(*p)
	}
	return FontSizeDefault
}

func SetWindowFontSize(c *ui.Context, size string) {
	if prefs := windowAppearanceFor(c); prefs != nil {
		prefs.fontSize = NormalizeFontSize(size)
	}
}

func FontSizeFor(c *ui.Context) string {
	if prefs := windowAppearanceFor(c); prefs != nil && prefs.fontSize != "" {
		return NormalizeFontSize(prefs.fontSize)
	}
	return DefaultFontSize()
}

func ApplyFontSizeFor(c *ui.Context, paletteFontSize float32) float32 {
	return paletteFontSize * MainFontSizeFactor * FontSizeSpecFor(FontSizeFor(c)).Scale
}

func ApplyFontSize(paletteFontSize float32) float32 {
	return paletteFontSize * MainFontSizeFactor * FontSizeSpecFor(DefaultFontSize()).Scale
}

func PaletteForAccent(accent string, dark bool) PaletteColors {
	spec := AccentSpecFor(accent)
	if dark {
		return spec.Dark
	}
	return spec.Light
}

func PaletteFor(c *ui.Context, dark bool) PaletteColors {
	return PaletteForAccent(AccentFor(c), dark)
}

func ApplyPalette(t *ui.Theme, p PaletteColors) {
	t.Background, t.Surface = p.Background, p.Surface
	t.SurfaceHover, t.SurfacePressed = p.SurfaceHover, p.SurfacePressed
	t.Border, t.Text, t.TextMuted = p.Border, p.Text, p.Muted
	t.Accent, t.AccentText = p.Accent, p.AccentText
	t.AccentHover, t.AccentPressed = p.AccentHover, p.AccentPressed
	if t.Dark {
		t.Selection, t.Focus = p.Accent.Alpha(.14), p.Accent.Alpha(.75)
	} else {
		t.Selection, t.Focus = p.Accent.Alpha(.08), p.Accent.Alpha(.65)
	}
	sb := ScrollbarStyleFor(p.Text, t.Dark, false)
	t.Scrollbar = sb.Thumb
	t.ScrollbarWidth = sb.ThumbWidth
	t.ScrollbarStyle = sb
	if p.Buttons.SelectionBg.A > 0 {
		t.Selection = p.Buttons.SelectionBg
	}
	if p.Buttons.FocusRing.A > 0 {
		t.Focus = p.Buttons.FocusRing
	}
	t.Success, t.Warning, t.Danger = p.Success, p.Warning, p.Danger
}

func ApplyThemePreferences(t *ui.Theme, c *ui.Context) {
	if c == nil {
		return
	}
	p := c.Preferences()
	if p.HighContrast {
		t.Border = t.Border.Mix(t.Text, .45)
		t.TextMuted = t.TextMuted.Mix(t.Text, .4)
		t.Focus.A = 255
		sb := ScrollbarStyleFor(t.Text, t.Dark, true)
		t.Scrollbar = sb.Thumb
		t.ScrollbarWidth = sb.ThumbWidth
		t.ScrollbarStyle = sb
	}
	if s := p.TextScale; s > 0 && s != 1 {
		t.FontSize *= s
	}
}

func StateScaleFor(surface, text, solid ui.Color, dark, highContrast bool) StateColorScale {
	if highContrast {
		return StateColorScale{
			Solid:    solid,
			Fg:       text,
			SubtleBg: surface,
			Border:   solid,
		}
	}
	bgMix, fgMix, borderAlpha := float32(.07), float32(.18), float32(.30)
	if dark {
		bgMix, fgMix, borderAlpha = .12, .10, .42
	}
	return StateColorScale{
		Solid:    solid,
		Fg:       solid.Mix(text, fgMix),
		SubtleBg: surface.Mix(solid, bgMix),
		Border:   solid.Alpha(borderAlpha),
	}
}

func ColorTokensFor(t *ui.Theme, accent string, highContrast bool) ColorTokens {
	p := PaletteForAccent(accent, t.Dark)
	borderSubtle := p.BorderSubtle
	borderDefault := t.Border
	borderStrong := p.BorderStrong
	fgTertiary := p.Tertiary
	subtleBgAlpha := float32(.05)
	backdrop := ui.RGBA(0, 0, 0, .24)
	if t.Dark {
		subtleBgAlpha = .09
		backdrop = ui.RGBA(0, 0, 0, .45)
	}
	accentSubtleBg := p.Accent.Alpha(subtleBgAlpha)
	if highContrast {
		borderSubtle = borderDefault
		borderStrong = t.Text
		fgTertiary = fgTertiary.Mix(t.Text, .25)
		backdrop = ui.RGBA(0, 0, 0, .68)
		accentSubtleBg = t.Surface
	}
	infoScale := StateScaleFor(t.Surface, t.Text, p.Info, t.Dark, highContrast)
	return ColorTokens{
		Canvas:          t.Background,
		Sunken:          p.Sunken,
		Surface:         t.Surface,
		SurfaceHover:    t.SurfaceHover,
		SurfacePressed:  t.SurfacePressed,
		Elevated:        p.Elevated,
		Backdrop:        backdrop,
		BorderSubtle:    borderSubtle,
		BorderDefault:   borderDefault,
		BorderStrong:    borderStrong,
		BorderFocus:     t.Focus,
		FgPrimary:       t.Text,
		FgSecondary:     t.TextMuted,
		FgTertiary:      fgTertiary,
		FgDisabled:      t.Text.Alpha(.38),
		FgOnAccent:      t.AccentText,
		Accent:          t.Accent,
		AccentHover:     t.AccentHover,
		AccentPressed:   t.AccentPressed,
		AccentSubtleBg:  accentSubtleBg,
		AccentSelection: t.Selection,
		Neutral:         StateScaleFor(t.Surface, t.Text, t.TextMuted, t.Dark, highContrast),
		Active:          infoScale,
		Info:            infoScale,
		Success:         StateScaleFor(t.Surface, t.Text, t.Success, t.Dark, highContrast),
		Warning:         StateScaleFor(t.Surface, t.Text, t.Warning, t.Dark, highContrast),
		Danger:          StateScaleFor(t.Surface, t.Text, t.Danger, t.Dark, highContrast),
		Chart:           p.Chart,
	}
}

func ContextLocale(c *ui.Context) string {
	if c != nil {
		if loc := c.Locale(); loc != "" {
			return loc
		}
	}
	return l10n.CurrentLocale()
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
