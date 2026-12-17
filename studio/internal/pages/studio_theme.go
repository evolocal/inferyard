package pages

import (
	_ "embed"
	"os"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
	_ "inferyard/studio/internal/mygol10n"
)

type (
	buttonPalette    = design.ButtonPalette
	paletteColors    = design.PaletteColors
	stateColorScale  = design.StateColorScale
	colorTokens      = design.ColorTokens
	studioAccentSpec = design.AccentSpec
)

func paletteFor(dark bool) paletteColors { return design.PaletteFor(dark) }

func studioThemeFor(dark bool) *ui.Theme {
	ensureGeistFont()
	t := design.BasePalette(dark)
	t.Dark = dark
	applyPalette(t, paletteFor(dark))
	t.Radius, t.Spacing = 8, 4
	t.Font = geistFontFamily
	t.FontSize = design.ApplyFontSizeFor(t.FontSize)
	t.TooltipDelay = labelOpenDelay
	applyThemePreferences(t)
	return t
}

func studioTheme() *ui.Theme                { c := ui.Current(); return studioThemeFor(c.Theme().Dark) }
func normalizeThemeMode(mode string) string { return core.NormalizeTheme(mode) }

func resolveStudioTheme(mode string) *ui.Theme {
	switch normalizeThemeMode(mode) {
	case core.ThemeLight:
		return studioThemeFor(false)
	case core.ThemeDark:
		return studioThemeFor(true)
	default:
		return studioTheme()
	}
}

func nativeThemeSource(mode string) mygo.ThemeSource {
	switch normalizeThemeMode(mode) {
	case core.ThemeLight:
		return mygo.ThemeLight
	case core.ThemeDark:
		return mygo.ThemeDark
	default:
		return mygo.ThemeSystem
	}
}

func syncNativeTheme(mode string) { mygo.Theme.SetSource(nativeThemeSource(mode)) }

func applyPalette(t *ui.Theme, p paletteColors) { design.ApplyPalette(t, p) }
func applyThemePreferences(t *ui.Theme)         { design.ApplyThemePreferences(t) }

const geistFontFamily = "Geist"

//go:embed fonts/Geist-Regular.ttf
var geistRegularTTF []byte

//go:embed fonts/Geist-Medium.ttf
var geistMediumTTF []byte

//go:embed fonts/Geist-SemiBold.ttf
var geistSemiBoldTTF []byte

//go:embed fonts/Geist-Bold.ttf
var geistBoldTTF []byte

var geistFontOnce sync.Once

func ensureGeistFont() {
	geistFontOnce.Do(func() {
		for _, data := range [][]byte{
			geistRegularTTF,
			geistMediumTTF,
			geistSemiBoldTTF,
			geistBoldTTF,
		} {
			_ = ui.RegisterFont(data, geistFontFamily)
		}
	})
}

func contextLocale() string            { return design.ContextLocale() }
func tr(key string) string             { return l10n.T(contextLocale(), key) }
func trf(key string, kv ...any) string { return l10n.Tf(contextLocale(), key, kv...) }
func syncNativeLocale(setting string)  { mygo.App.SetLocale(l10n.LocaleForSetting(setting)) }
func syncStartupNativeLocale(setting string) {
	syncStartupNativeLocaleWith(setting, os.Getenv, syncNativeLocale)
}

func syncStartupNativeLocaleWith(setting string, getenv func(string) string, apply func(string)) {
	if getenv != nil && strings.TrimSpace(getenv("MYGO_LOCALE")) != "" {
		return
	}
	if apply != nil {
		apply(setting)
	}
}

func setActiveAccent(accent string)                  { design.SetDefaultAccent(accent) }
func activeAccent() string                           { return design.DefaultAccent() }
func activeAccentFor() string                        { return design.AccentFor() }
func studioAccentSpecs() []studioAccentSpec          { return design.AllAccentSpecs() }
func studioAccentSpecFor(id string) studioAccentSpec { return design.AccentSpecFor(id) }
func paletteForAccent(accent string, dark bool) paletteColors {
	return design.PaletteForAccent(accent, dark)
}
func colorTokensFor(t *ui.Theme, highContrast bool) colorTokens {
	return design.ColorTokensFor(t, activeAccentFor(), highContrast)
}
