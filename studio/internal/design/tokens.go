package design

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type ControlSize int

const (
	SizeMD ControlSize = iota
	SizeSM
	SizeLG
)

type Tokens struct {
	Color     ColorTokens
	Space     SpaceTokens
	Type      TypeTokens
	Control   ControlTokens
	Radius    RadiusTokens
	Elevation ElevationTokens
	Card      CardTokens
	Metric    MetricTokens
	State     StateColors
}

type ControlTokens struct {
	XS float32
	SM float32
	MD float32
	LG float32
}

type TypeTokens struct {
	PageTitle   float32
	HeaderTitle float32
	CardTitle   float32
	Section     float32
	Metric      float32
	MetricLarge float32
	Body        float32
	Caption     float32
	ShellLabel  float32
	ShellDetail float32
}

type RadiusTokens struct {
	None     float32
	XS       float32
	SM       float32
	MD       float32
	LG       float32
	XL       float32
	XXL      float32
	Full     float32
	Surface  float32
	Inset    float32
	Control  float32
	Floating float32
	Modal    float32
}

type ShadowSpec struct {
	X, Y, Blur, Spread float32
	Color              style.Color
}

type ElevationTokens struct {
	None ShadowSpec
	XS   ShadowSpec
	MD   ShadowSpec
	LG   ShadowSpec
}

type MaterialKind int

const (
	MaterialCanvas MaterialKind = iota
	MaterialSunken
	MaterialCard
	MaterialInset
	MaterialControl
	MaterialFloating
	MaterialModal
)

type CardTokens struct {
	Padding      float32
	PaddingX     float32
	PaddingY     float32
	Border       float32
	Edge         float32
	EmptyPadding float32
}

type MetricTokens struct {
	PaddingX float32
	PaddingY float32
	Gap      float32
}

type StateKind int

const (
	StateNeutral StateKind = iota
	StateActive
	StateInfo
	StateSuccess
	StateWarning
	StateDanger
)

type StateColors struct {
	Neutral style.Color
	Active  style.Color
	Info    style.Color
	Success style.Color
	Warning style.Color
	Danger  style.Color
}

func (s StateColors) ForKind(kind StateKind) style.Color {
	switch kind {
	case StateActive:
		return s.Active
	case StateInfo:
		return s.Info
	case StateSuccess:
		return s.Success
	case StateWarning:
		return s.Warning
	case StateDanger:
		return s.Danger
	default:
		return s.Neutral
	}
}

type TokensCacheKey struct {
	dark, highContrast          bool
	accent                      string
	rem, space                  float32
	bg, surface, hover, pressed style.Color
	border, text, textMuted     style.Color
	focus, selection            style.Color
	tAccent, accentText         style.Color
	accentHover, accentPressed  style.Color
	success, warning, danger    style.Color
}

type tokensCacheEntry struct {
	valid  bool
	key    TokensCacheKey
	tokens Tokens
}

func CurrentTokensCacheKey() (TokensCacheKey, bool) {
	c := safeCurrentContext()
	if c == nil {
		return TokensCacheKey{}, false
	}
	t := c.Theme()
	return TokensCacheKey{
		dark:          t.Dark,
		highContrast:  c.Preferences().HighContrast,
		accent:        AccentFor(),
		rem:           t.Rem(1),
		space:         t.Space(1),
		bg:            t.Background,
		surface:       t.Surface,
		hover:         t.SurfaceHover,
		pressed:       t.SurfacePressed,
		border:        t.Border,
		text:          t.Text,
		textMuted:     t.TextMuted,
		focus:         t.Focus,
		selection:     t.Selection,
		tAccent:       t.Accent,
		accentText:    t.AccentText,
		accentHover:   t.AccentHover,
		accentPressed: t.AccentPressed,
		success:       t.Success,
		warning:       t.Warning,
		danger:        t.Danger,
	}, true
}

func TokensOf() Tokens {
	key, ok := CurrentTokensCacheKey()
	if ok {
		cache := windowState("design.tokens_cache", func() tokensCacheEntry { return tokensCacheEntry{} })
		if cache != nil && cache.valid && cache.key == key {
			return cache.tokens
		}
		toks := computeTokens()
		if cache != nil {
			cache.valid, cache.key, cache.tokens = true, key, toks
		}
		return toks
	}
	return computeTokens()
}

func computeTokens() Tokens {
	c := ui.Current()
	t := c.Theme()
	highContrast := c.Preferences().HighContrast
	colors := ColorTokensFor(t, AccentFor(), highContrast)
	space := SpaceTokensFor(t)
	radius, card, metric := SurfaceTokensFor(t)
	return Tokens{
		Color:     colors,
		Space:     space,
		Type:      TypeTokensFor(t),
		Control:   ControlTokensFor(t),
		Radius:    radius,
		Elevation: ElevationTokensFor(t.Dark),
		Card:      card,
		Metric:    metric,
		State:     StateColorsFor(colors),
	}
}

func ControlTokensFor(t *ui.Theme) ControlTokens {
	return ControlTokens{
		XS: t.Space(6),
		SM: t.Space(7),
		MD: t.Space(8),
		LG: t.Space(9),
	}
}

func TypeTokensFor(t *ui.Theme) TypeTokens {
	return TypeTokens{
		PageTitle:   t.Rem(1.57),
		HeaderTitle: t.Rem(1.14),
		CardTitle:   t.Rem(1.14),
		Section:     t.Rem(1.0),
		Metric:      t.Rem(1.29),
		MetricLarge: t.Rem(1.71),
		Body:        t.Rem(1.0),
		Caption:     t.Rem(12.0 / (13.0 * 0.96)),
		ShellLabel:  t.Rem(.75),
		ShellDetail: t.Rem(.68),
	}
}

// ConcentricRadius computes an inner corner radius concentric with outer
// (`outer - padding`), floored at Radius.XS (4px) so nested wells inside
// Surface (12px) with 8-16px padding stay genuinely concentric rather than
// clamping too round.
func ConcentricRadius(outer, padding float32) float32 {
	if outer <= 0 {
		return 0
	}
	floor := min(float32(4), outer)
	return max(floor, outer-padding)
}

func SurfaceTokensFor(t *ui.Theme) (RadiusTokens, CardTokens, MetricTokens) {
	space := SpaceTokensFor(t)
	cardPad := space.Inset.Surface
	cardRadius := t.Space(3)
	floatingRadius := t.Space(2.5)
	modalRadius := t.Space(4)
	radius := RadiusTokens{
		None:     0,
		XS:       t.Space(1),
		SM:       t.Space(1.5),
		MD:       t.Space(2),
		LG:       t.Space(2.5),
		XL:       cardRadius,
		XXL:      modalRadius,
		Full:     9999,
		Surface:  cardRadius,
		Inset:    ConcentricRadius(cardRadius, cardPad),
		Control:  t.Space(2),
		Floating: floatingRadius,
		Modal:    modalRadius,
	}
	card := CardTokens{
		Padding:      cardPad,
		PaddingX:     cardPad,
		PaddingY:     cardPad,
		Border:       1,
		Edge:         1,
		EmptyPadding: space.Inset.Empty,
	}
	metric := MetricTokens{
		PaddingX: space.Inset.Surface,
		PaddingY: space.Inset.NestedX,
		Gap:      space.Rel.Atomic,
	}
	return radius, card, metric
}

func ElevationTokensFor(dark bool) ElevationTokens {
	if dark {
		return ElevationTokens{
			XS: ShadowSpec{X: 0, Y: 1, Blur: 3, Spread: 0, Color: style.RGBA(0, 0, 0, .26)},
			MD: ShadowSpec{X: 0, Y: 6, Blur: 16, Spread: -2, Color: style.RGBA(0, 0, 0, .36)},
			LG: ShadowSpec{X: 0, Y: 12, Blur: 30, Spread: -4, Color: style.RGBA(0, 0, 0, .48)},
		}
	}
	return ElevationTokens{
		XS: ShadowSpec{X: 0, Y: 1, Blur: 3, Spread: 0, Color: style.RGBA(15, 23, 42, .06)},
		MD: ShadowSpec{X: 0, Y: 4, Blur: 14, Spread: -2, Color: style.RGBA(15, 23, 42, .10)},
		LG: ShadowSpec{X: 0, Y: 12, Blur: 28, Spread: -4, Color: style.RGBA(15, 23, 42, .16)},
	}
}

func ApplyShadow(el ui.Element, s ShadowSpec) ui.Element {
	if !s.Color.IsSet() || s.Color.A == 0 || (s.Blur == 0 && s.Spread == 0 && s.X == 0 && s.Y == 0) {
		return el.Style(style.Shadow(style.BoxShadow{}))
	}
	return el.Style(style.Shadow(style.BoxShadow{X: s.X, Y: s.Y, Blur: s.Blur, Spread: s.Spread, Color: s.Color}))
}

func ApplyMaterial(el ui.Element, kind MaterialKind) ui.Element {
	t := TokensOf()
	switch kind {
	case MaterialCanvas:
		return el.Style(style.Background(t.Color.Canvas), style.Radius(t.Radius.None), style.Shadow(style.BoxShadow{}))
	case MaterialSunken, MaterialInset:
		// Borderless pale-fill wells inside cards, drawers, and dialogs avoid
		// box-in-box hairlines; HighContrast restores a crisp BorderStrong stroke.
		return InsetWell(el)
	case MaterialCard:
		return ApplyShadow(el.Style(style.Background(t.Color.Surface), style.Radius(t.Radius.Surface), style.BorderWidth(t.Card.Edge), style.BorderColor(t.Color.BorderDefault)), t.Elevation.XS)
	case MaterialControl:
		return el.Style(style.Background(t.Color.Surface), style.Radius(t.Radius.Control), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault), style.Shadow(style.BoxShadow{}))
	case MaterialFloating:
		return ApplyShadow(el.Style(style.Background(t.Color.Elevated), style.Radius(t.Radius.Floating), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault)), t.Elevation.MD)
	case MaterialModal:
		return ApplyShadow(el.Style(style.Background(t.Color.Elevated), style.Radius(t.Radius.Modal), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault)), t.Elevation.LG)
	default:
		return el
	}
}

func StateColorsFor(colors ColorTokens) StateColors {
	return StateColors{
		Neutral: colors.Neutral.Solid,
		Active:  colors.Active.Solid,
		Info:    colors.Info.Solid,
		Success: colors.Success.Solid,
		Warning: colors.Warning.Solid,
		Danger:  colors.Danger.Solid,
	}
}

func StateScale(kind StateKind) StateColorScale {
	colors := TokensOf().Color
	switch kind {
	case StateActive:
		return colors.Active
	case StateInfo:
		return colors.Info
	case StateSuccess:
		return colors.Success
	case StateWarning:
		return colors.Warning
	case StateDanger:
		return colors.Danger
	default:
		return colors.Neutral
	}
}

func Divider() ui.Element {
	return ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(TokensOf().Color.BorderSubtle))
}

// ApplyBorderOverlay keeps layout border width fixed at 1px while drawing a
// thicker emphasis stroke in DrawOver so HighContrast or active emphasis never
// shifts element bounds.
func ApplyBorderOverlay(el ui.Element, strokeWidth float32, color style.Color, radius float32) ui.Element {
	el.Style(style.BorderWidth(1), style.BorderColor(color))
	if strokeWidth <= 1 || color.A == 0 {
		return el
	}
	half := strokeWidth / 2
	return el.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if r.W <= strokeWidth || r.H <= strokeWidth {
			return
		}
		effRad := min(radius, min(r.W, r.H)/2)
		p.Border(
			ui.Rect{X: r.X + half, Y: r.Y + half, W: max(0, r.W-strokeWidth), H: max(0, r.H-strokeWidth)},
			color,
			strokeWidth, max(0, effRad-half),
		)
	})
}

func InsetWell(el ui.Element) ui.Element {
	c := safeCurrentContext()
	t := TokensOf()
	if c != nil && ui.Untrack(c.Preferences).HighContrast {
		return ApplyBorderOverlay(
			el.Style(style.Background(t.Color.Sunken), style.Radius(t.Radius.Inset), style.Shadow(style.BoxShadow{})),
			1.5, t.Color.BorderStrong, t.Radius.Inset,
		)
	}
	return el.Style(style.Background(t.Color.Sunken), style.Radius(t.Radius.Inset), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Shadow(style.BoxShadow{}))
}

func CompactLayout() bool {
	c := ui.Current()
	width := c.Size().Get().Width
	threshold := float32(1050)
	if FontScaleFactor() > 1.05 {
		threshold = 1080
	}
	return width < threshold || c.Preferences().TextScale > 1
}
