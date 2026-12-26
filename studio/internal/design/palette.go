package design

import (
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

const (
	AccentCobalt     = "cobalt"
	AccentIndigo     = "indigo"
	AccentTeal       = "teal"
	AccentTerracotta = "terracotta"
	AccentMono       = "mono"

	FontSizeSmaller = "smaller"
	FontSizeSmall   = "small"
	FontSizeDefault = "default"
	FontSizeLarge   = "large"
	FontSizeLarger  = "larger"

	MainFontSizeFactor = float32(1.0)
	FontSizeStepScale  = float32(0.05)
)

func NormalizeAccent(raw string) string {
	switch v := strings.ToLower(strings.TrimSpace(raw)); v {
	case AccentIndigo, AccentTeal, AccentTerracotta, AccentMono:
		return v
	default:
		return AccentCobalt
	}
}

func NormalizeFontSize(raw string) string {
	switch v := strings.ToLower(strings.TrimSpace(raw)); v {
	case FontSizeSmaller, FontSizeSmall, FontSizeLarge, FontSizeLarger:
		return v
	default:
		return FontSizeDefault
	}
}

type ButtonPalette struct {
	SecondaryBg, SecondaryHover, SecondaryPressed, SecondaryBorder, SecondaryBorderHover style.Color
	DangerBg, DangerHover, DangerPressed, DangerBorder, DangerFg                         style.Color
	DangerSolid, DangerSolidHover, DangerSolidPressed                                    style.Color
	EngineRunning, EngineRunningPressed, SelectionBg, FocusRing                          style.Color
}

type PaletteColors struct {
	Background, Sunken, Surface, SurfaceHover, SurfacePressed, Elevated style.Color
	BorderSubtle, Border, BorderStrong                                  style.Color
	Text, Muted, Tertiary                                               style.Color
	Accent, AccentHover, AccentPressed, AccentText, AccentFg            style.Color
	Info, Success, Warning, Danger                                      style.Color
	Chart                                                               [6]style.Color
	Buttons                                                             ButtonPalette
}

type AccentSpec struct {
	ID, LabelKey, DescKey string
	Light, Dark           PaletteColors
}
type FontSizeSpec struct {
	ID, LabelKey string
	Scale        float32
}
type StateColorScale struct{ Solid, Fg, SubtleBg, Border style.Color }

type ColorTokens struct {
	Canvas, Sunken, Surface, SurfaceHover, SurfacePressed, Elevated, Backdrop style.Color
	BorderSubtle, BorderDefault, BorderStrong, BorderFocus                    style.Color
	FgPrimary, FgSecondary, FgTertiary, FgDisabled, FgOnAccent                style.Color
	Accent, AccentHover, AccentPressed, AccentFg, AccentSubtleBg, AccentSelection style.Color
	Neutral, Active, Info, Success, Warning, Danger                           StateColorScale
	Chart                                                                     [6]style.Color
}

type rawPalette struct {
	hexes               string
	dngBdrA, selA, focA float32
	accentFg            string
}

func (r rawPalette) build() PaletteColors {
	fs := strings.Fields(r.hexes)
	h := func(i int) style.Color { return style.Hex(fs[i]) }
	dng, acc := h(19), h(12)
	accFg := acc
	if r.accentFg != "" {
		accFg = style.Hex(r.accentFg)
	}
	return PaletteColors{
		Background: h(0), Sunken: h(1), Surface: h(2), SurfaceHover: h(3), SurfacePressed: h(4), Elevated: h(5),
		BorderSubtle: h(6), Border: h(7), BorderStrong: h(8),
		Text: h(9), Muted: h(10), Tertiary: h(11),
		Accent: acc, AccentHover: h(13), AccentPressed: h(14), AccentText: h(15), AccentFg: accFg,
		Info: h(16), Success: h(17), Warning: h(18), Danger: dng,
		Chart: [6]style.Color{h(20), h(21), h(22), h(23), h(24), h(25)},
		Buttons: ButtonPalette{
			SecondaryBg: h(26), SecondaryHover: h(27), SecondaryPressed: h(28), SecondaryBorder: h(29), SecondaryBorderHover: h(30),
			DangerBg: h(31), DangerHover: h(32), DangerPressed: h(33), DangerBorder: dng.Alpha(r.dngBdrA), DangerFg: h(34),
			DangerSolid: h(35), DangerSolidHover: h(36), DangerSolidPressed: h(37), EngineRunning: h(38), EngineRunningPressed: h(39),
			SelectionBg: h(40).Alpha(r.selA), FocusRing: h(41).Alpha(r.focA),
		},
	}
}

func makeAccentSpec(id string, light, dark rawPalette) AccentSpec {
	return AccentSpec{ID: id, LabelKey: "settings.appearance.accent." + id, DescKey: "settings.appearance.accent." + id + "_desc", Light: light.build(), Dark: dark.build()}
}

var (
	accentSpecs = [...]AccentSpec{
		makeAccentSpec(AccentCobalt,
			rawPalette{"#f5f7fa #edf0f5 #ffffff #f1f4f9 #e5eaf2 #ffffff #eaedf3 #dce1ea #bfc8d8 #111827 #505e73 #5f6e84 #1d5bbf #174da6 #123f8a #ffffff #1d5bbf #157a4c #9a5b08 #c42336 #1d5bbf #157a4c #c26d0a #6d4cd1 #c42336 #64748b #ffffff #f8fafc #f1f4f9 #dadfe8 #c2cad8 #fff6f7 #fee9ec #fdd8de #b41f31 #c42336 #a81c2d #8e1624 #157a4c #0f5c39 #1d5bbf #1d5bbf", .34, .10, .70, ""},
			rawPalette{"#15181e #0f1217 #1d2129 #262b36 #2f3643 #242934 #2e3442 #343b49 #4b5568 #f1f5f9 #9ca7b8 #8894a6 #2563eb #2f6ef0 #1d4ed8 #ffffff #60a5fa #4ade80 #fbbf24 #f87171 #60a5fa #4ade80 #fbbf24 #a78bfa #f87171 #94a3b8 #262b35 #303643 #3a4252 #3e4656 #535e73 #371f24 #47252b #582c34 #fda4af #c22b3d #d13648 #a62131 #1c8050 #15663f #3b82f6 #60a5fa", .48, .18, .82, "#60a5fa"},
		),
		makeAccentSpec(AccentIndigo,
			rawPalette{"#f7f7fb #eeeef6 #ffffff #f3f3fa #e8e8f4 #ffffff #ececf4 #dedfe9 #c3c5d9 #141521 #555870 #656982 #4338ca #3730a3 #2e278c #ffffff #2563a8 #147a52 #9a5b08 #c4233a #4338ca #147a52 #2563a8 #c26d0a #c4233a #6e7187 #ffffff #f8f8fc #f1f1f8 #dcdde8 #c4c6da #fff6f7 #fee9ec #fdd8de #b41f35 #c4233a #a81c30 #8d1627 #147a52 #0e5c3d #4338ca #4338ca", .34, .10, .70, ""},
			rawPalette{"#12131a #0c0d12 #1b1c26 #242634 #2d3042 #222432 #2c2f42 #33364a #4a4f6b #f2f3fa #a0a4bd #8a8ea8 #4f46e5 #5b54ee #4338ca #ffffff #60a5fa #34d399 #fbbf24 #fb7185 #818cf8 #34d399 #60a5fa #fbbf24 #fb7185 #9498b3 #242634 #2e3142 #393d52 #3e4259 #555a78 #371e26 #47242f #582c39 #fda4af #c22943 #d1344e #a61f36 #198057 #136645 #6366f1 #818cf8", .48, .20, .82, "#818cf8"},
		),
		makeAccentSpec(AccentTeal,
			rawPalette{"#f5f8f8 #ebf0f0 #ffffff #f0f5f5 #e3ebeb #ffffff #e7eeee #d7e1e1 #b8c8c8 #121b1b #4e6060 #5e6f6f #0f766e #0c625b #094f4a #ffffff #1f639c #16794b #9a5b08 #c02636 #0f766e #1f639c #c26d0a #704cc7 #c02636 #657878 #ffffff #f6fafa #eef4f4 #d5e0e0 #bccdcd #fff6f7 #fee9ec #fdd8dd #ad2030 #c02636 #a51e2c #8b1724 #15784d #0e5b3a #0f766e #0f766e", .34, .11, .70, ""},
			rawPalette{"#141819 #0e1112 #1d2224 #262c2f #30383b #242a2c #2d363a #343e42 #4b595e #eef4f4 #99abab #849696 #14b8a6 #2dd4bf #0d9488 #071a18 #60a5fa #4ade80 #fbbf24 #f87171 #2dd4bf #60a5fa #fbbf24 #a78bfa #f87171 #8fa3a3 #252c2e #2f383b #3a4448 #3e4a4e #536368 #372024 #47262b #582d34 #fda4af #c22b3d #d13648 #a62131 #1b8052 #146641 #14b8a6 #2dd4bf", .48, .17, .82, "#2dd4bf"},
		),
		makeAccentSpec(AccentTerracotta,
			rawPalette{"#f8f6f2 #eeeae2 #fdfcfa #f3efe8 #e8e3d9 #ffffff #ece7de #dfd9ce #c7bfb1 #24211d #635c52 #6f675c #b8441e #a13a18 #882f12 #ffffff #2b5e8f #1c7852 #9d5b10 #b42d38 #b8441e #1c7852 #2b5e8f #b57416 #7b5399 #7d7569 #fdfcfa #f8f5f0 #f0ebe2 #ded8cd #c7bfb1 #fff6f6 #fce8e9 #f8d5d7 #9f232e #b42d38 #99242e #7f1d25 #1c7852 #145b3e #b8441e #b8441e", .34, .10, .70, ""},
			rawPalette{"#1b1917 #131210 #24211e #2e2a26 #38332e #2c2824 #37332d #403b34 #595248 #f2eee7 #b3aba0 #999186 #e07b4f #ea8e66 #cd693e #1c120d #79addc #69c69d #e6b25c #e88088 #e07b4f #69c69d #79addc #e6b25c #bc9be0 #a69e92 #2d2925 #37322d #423c36 #49433b #61594e #392223 #48292a #573132 #f4a4aa #bc303c #ca3a46 #a12530 #217e58 #196446 #e07b4f #e07b4f", .48, .17, .82, "#ea8e66"},
		),
		makeAccentSpec(AccentMono,
			rawPalette{"#f6f6f7 #ededf0 #ffffff #f2f2f5 #e7e7ec #ffffff #ececef #dedee3 #c4c4cc #141518 #595c66 #666a77 #1f2228 #323640 #111317 #ffffff #235ea6 #16794b #94590a #be2436 #235ea6 #16794b #c26d0a #6d4aa6 #be2436 #6b7280 #ffffff #f7f7f9 #efeff3 #dcdde4 #c4c6d0 #fff6f7 #fee9ec #fdd8dd #ae1f30 #be2436 #a31c2c #891624 #16794b #0f5434 #141518 #2563eb", .36, .08, .72, ""},
			rawPalette{"#17181b #101114 #202227 #292c33 #333740 #272a30 #31353e #393d46 #525763 #f2f3f5 #a3a7b0 #8e939e #e4e7ec #f3f4f7 #cfd4dd #14161a #70aef2 #56cf96 #edb84d #f78c94 #70aef2 #56cf96 #edb84d #b59be8 #f78c94 #9aa0ab #2a2d34 #343841 #3f444f #434854 #596070 #392125 #49272d #592e36 #fba4ab #c22b3d #d13648 #a62131 #1e8253 #176842 #e4e7ec #60a5fa", .48, .13, .82, "#e4e7ec"},
		),
	}
	fontSizeSpecs = [...]FontSizeSpec{
		{FontSizeSmaller, "settings.appearance.font_size.smaller", 1 - 2*FontSizeStepScale},
		{FontSizeSmall, "settings.appearance.font_size.small", 1 - FontSizeStepScale},
		{FontSizeDefault, "common.default", 1},
		{FontSizeLarge, "settings.appearance.font_size.large", 1 + FontSizeStepScale},
		{FontSizeLarger, "settings.appearance.font_size.larger", 1 + 2*FontSizeStepScale},
	}
	defaultAccentPtr, defaultFontSizePtr atomic.Pointer[string]
)

func AllAccentSpecs() []AccentSpec     { return append([]AccentSpec(nil), accentSpecs[:]...) }
func AllFontSizeSpecs() []FontSizeSpec { return append([]FontSizeSpec(nil), fontSizeSpecs[:]...) }
func AccentSpecFor(id string) AccentSpec {
	n := NormalizeAccent(id)
	for _, spec := range accentSpecs {
		if spec.ID == n {
			return spec
		}
	}
	return accentSpecs[0]
}
func FontSizeSpecFor(id string) FontSizeSpec {
	n := NormalizeFontSize(id)
	for _, spec := range fontSizeSpecs {
		if spec.ID == n {
			return spec
		}
	}
	return fontSizeSpecs[2]
}

func BasePalette(dark bool) *ui.Theme {
	black, white := style.RGB(0, 0, 0), style.RGB(255, 255, 255)
	if dark {
		t, ac := ui.DarkTheme(), style.Hex("#ed986e")
		t.Dark, t.Radius = true, 8
		t.Background, t.Surface, t.SurfaceHover, t.SurfacePressed = style.Hex("#211f1c"), style.Hex("#2b2925"), style.Hex("#36332e"), style.Hex("#403c36")
		t.Border, t.Text, t.TextMuted = style.Hex("#504b43"), style.Hex("#eeeae2"), style.Hex("#bdb6aa")
		t.Accent, t.AccentHover, t.AccentPressed, t.AccentText = ac, ac.Mix(white, .12), ac.Mix(black, .12), style.Hex("#291b14")
		t.Danger, t.Warning, t.Success, t.Selection, t.Focus, t.Scrollbar = style.Hex("#e58f95"), style.Hex("#e6b567"), style.Hex("#79bea1"), ac.Alpha(.24), ac.Alpha(.8), t.Text.Alpha(.35)
		return t
	}
	t, ac := ui.LightTheme(), style.Hex("#bd481b")
	t.Radius = 8
	t.Background, t.Surface, t.SurfaceHover, t.SurfacePressed = style.Hex("#fcfbf9"), style.Hex("#fefefd"), style.Hex("#eceae4"), style.Hex("#d9d7d2")
	t.Border, t.Text, t.TextMuted = style.Hex("#deded5"), style.Hex("#33332f"), style.Hex("#72726a")
	t.Accent, t.AccentHover, t.AccentPressed, t.AccentText = ac, ac.Mix(black, .12), ac.Mix(black, .25), style.Hex("#ffffff")
	t.Danger, t.Warning, t.Success, t.Selection, t.Focus, t.Scrollbar = style.Hex("#b4444c"), style.Hex("#b45309"), style.Hex("#059669"), style.RGBA(230, 101, 43, .22), style.RGBA(185, 71, 22, .55), t.Text.Alpha(.30)
	return t
}

type windowAppearancePrefs struct{ accent, fontSize string }

func windowAppearanceFor() *windowAppearancePrefs {
	return windowState("design.appearance", func() windowAppearancePrefs { return windowAppearancePrefs{} })
}

func SetDefaultAccent(a string) { n := NormalizeAccent(a); defaultAccentPtr.Store(&n) }
func DefaultAccent() string {
	if p := defaultAccentPtr.Load(); p != nil {
		return NormalizeAccent(*p)
	}
	return AccentCobalt
}
func SetWindowAccent(a string) {
	if p := windowAppearanceFor(); p != nil {
		p.accent = NormalizeAccent(a)
	}
}
func AccentFor() string {
	if p := windowAppearanceFor(); p != nil && p.accent != "" {
		return NormalizeAccent(p.accent)
	}
	return DefaultAccent()
}

func SetDefaultFontSize(sz string) { n := NormalizeFontSize(sz); defaultFontSizePtr.Store(&n) }
func DefaultFontSize() string {
	if p := defaultFontSizePtr.Load(); p != nil {
		return NormalizeFontSize(*p)
	}
	return FontSizeDefault
}
func SetWindowFontSize(sz string) {
	if p := windowAppearanceFor(); p != nil {
		p.fontSize = NormalizeFontSize(sz)
	}
}
func FontSizeFor() string {
	if p := windowAppearanceFor(); p != nil && p.fontSize != "" {
		return NormalizeFontSize(p.fontSize)
	}
	return DefaultFontSize()
}

func ApplyFontSizeFor(base float32) float32 {
	return base * MainFontSizeFactor * FontSizeSpecFor(FontSizeFor()).Scale
}
func ApplyFontSize(base float32) float32 {
	return base * MainFontSizeFactor * FontSizeSpecFor(DefaultFontSize()).Scale
}
func PaletteForAccent(accent string, dark bool) PaletteColors {
	spec := AccentSpecFor(accent)
	return pick(dark, spec.Dark, spec.Light)
}
func PaletteFor(dark bool) PaletteColors { return PaletteForAccent(AccentFor(), dark) }

func ApplyPalette(t *ui.Theme, p PaletteColors) {
	t.Background, t.Surface, t.SurfaceHover, t.SurfacePressed = p.Background, p.Surface, p.SurfaceHover, p.SurfacePressed
	t.Border, t.Text, t.TextMuted, t.Success, t.Warning, t.Danger = p.Border, p.Text, p.Muted, p.Success, p.Warning, p.Danger
	t.Accent, t.AccentText, t.AccentHover, t.AccentPressed = p.Accent, p.AccentText, p.AccentHover, p.AccentPressed
	t.Selection = pick(p.Buttons.SelectionBg.A > 0, p.Buttons.SelectionBg, p.Accent.Alpha(pick(t.Dark, float32(.14), float32(.08))))
	t.Focus = pick(p.Buttons.FocusRing.A > 0, p.Buttons.FocusRing, p.Accent.Alpha(pick(t.Dark, float32(.75), float32(.65))))
	sb := ScrollbarStyleFor(p.Text, t.Dark, false)
	t.Scrollbar, t.ScrollbarWidth, t.ScrollbarStyle = sb.Thumb, sb.ThumbWidth, sb
}

func ApplyThemePreferences(t *ui.Theme) {
	c := safeCurrentContext()
	if c == nil {
		return
	}
	if p := c.Preferences(); p.HighContrast {
		t.Border, t.TextMuted, t.Focus.A = t.Border.Mix(t.Text, .45), t.TextMuted.Mix(t.Text, .4), 255
		sb := ScrollbarStyleFor(t.Text, t.Dark, true)
		t.Scrollbar, t.ScrollbarWidth, t.ScrollbarStyle = sb.Thumb, sb.ThumbWidth, sb
	}
	if sc := c.Preferences().TextScale; sc > 0 && sc != 1 {
		t.FontSize *= sc
	}
}

func StateScaleFor(surface, text, solid style.Color, dark, highContrast bool) StateColorScale {
	if highContrast {
		return StateColorScale{Solid: solid, Fg: text, SubtleBg: surface, Border: solid}
	}
	return StateColorScale{Solid: solid, Fg: solid.Mix(text, pick(dark, float32(.10), float32(.18))), SubtleBg: surface.Mix(solid, pick(dark, float32(.12), float32(.07))), Border: solid.Alpha(pick(dark, float32(.42), float32(.30)))}
}

func ColorTokensFor(t *ui.Theme, accent string, highContrast bool) ColorTokens {
	p := PaletteForAccent(accent, t.Dark)
	bSub, bStr, fgT, accFg := p.BorderSubtle, p.BorderStrong, p.Tertiary, p.AccentFg
	backdrop, accBg := style.RGBA(0, 0, 0, pick(t.Dark, float32(.45), float32(.24))), p.Accent.Alpha(pick(t.Dark, float32(.09), float32(.05)))
	if highContrast {
		bSub, bStr, fgT, accFg, backdrop, accBg = t.Border, t.Text, fgT.Mix(t.Text, .25), accFg.Mix(t.Text, .25), style.RGBA(0, 0, 0, .68), t.Surface
	}
	info := StateScaleFor(t.Surface, t.Text, p.Info, t.Dark, highContrast)
	return ColorTokens{
		Canvas: t.Background, Sunken: p.Sunken, Surface: t.Surface, SurfaceHover: t.SurfaceHover, SurfacePressed: t.SurfacePressed, Elevated: p.Elevated, Backdrop: backdrop,
		BorderSubtle: bSub, BorderDefault: t.Border, BorderStrong: bStr, BorderFocus: t.Focus,
		FgPrimary: t.Text, FgSecondary: t.TextMuted, FgTertiary: fgT, FgDisabled: t.Text.Alpha(.38), FgOnAccent: t.AccentText,
		Accent: t.Accent, AccentHover: t.AccentHover, AccentPressed: t.AccentPressed, AccentFg: accFg, AccentSubtleBg: accBg, AccentSelection: t.Selection,
		Neutral: StateScaleFor(t.Surface, t.Text, t.TextMuted, t.Dark, highContrast), Active: info, Info: info,
		Success: StateScaleFor(t.Surface, t.Text, t.Success, t.Dark, highContrast),
		Warning: StateScaleFor(t.Surface, t.Text, t.Warning, t.Dark, highContrast),
		Danger:  StateScaleFor(t.Surface, t.Text, t.Danger, t.Dark, highContrast), Chart: p.Chart,
	}
}

func ContextLocale() string {
	if c := safeCurrentContext(); c != nil && c.Locale() != "" {
		return c.Locale()
	}
	return l10n.CurrentLocale()
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
