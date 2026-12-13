package design

import "github.com/egoist/mygo/ui"

type ControlSize int

const (
	SizeMD ControlSize = iota
	SizeSM
	SizeLG
)

type Tokens struct {
	Color     ColorTokens
	Density   SpacingTokens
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

type SpacingTokens struct {
	Page     float32
	Section  float32
	CardGap  float32
	Stack    float32
	Row      float32
	Inset    float32
	Tight    float32
	Hairline float32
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
	Color              ui.Color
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
	Neutral ui.Color
	Active  ui.Color
	Info    ui.Color
	Success ui.Color
	Warning ui.Color
	Danger  ui.Color
}

func (s StateColors) ForKind(kind StateKind) ui.Color {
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

func TokensOf(c *ui.Context) Tokens {
	t := c.Theme()
	highContrast := c.Preferences().HighContrast
	colors := ColorTokensFor(t, AccentFor(c), highContrast)
	radius, card, metric := SurfaceTokensFor(t)
	return Tokens{
		Color:     colors,
		Density:   SpacingTokensFor(t),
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

func SpacingTokensFor(t *ui.Theme) SpacingTokens {
	return SpacingTokens{
		Page:     t.Space(6),
		Section:  t.Space(4),
		CardGap:  t.Space(3),
		Stack:    t.Space(3),
		Row:      t.Space(2),
		Inset:    t.Space(2),
		Tight:    t.Space(1),
		Hairline: t.Space(1),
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

func ConcentricRadius(outer, padding float32) float32 {
	if outer <= 8 {
		return max(4, outer-padding)
	}
	floor := min(float32(8), outer-4)
	return max(floor, outer-padding)
}

func SurfaceTokensFor(t *ui.Theme) (RadiusTokens, CardTokens, MetricTokens) {
	cardPad := t.Space(4)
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
		PaddingX:     t.Space(4.5),
		PaddingY:     cardPad,
		Border:       1,
		Edge:         1,
		EmptyPadding: t.Space(8),
	}
	metric := MetricTokens{
		PaddingX: t.Space(4),
		PaddingY: t.Space(3),
		Gap:      t.Space(1),
	}
	return radius, card, metric
}

func ElevationTokensFor(dark bool) ElevationTokens {
	if dark {
		return ElevationTokens{
			XS: ShadowSpec{X: 0, Y: 1, Blur: 3, Spread: 0, Color: ui.RGBA(0, 0, 0, .26)},
			MD: ShadowSpec{X: 0, Y: 6, Blur: 16, Spread: -2, Color: ui.RGBA(0, 0, 0, .36)},
			LG: ShadowSpec{X: 0, Y: 12, Blur: 30, Spread: -4, Color: ui.RGBA(0, 0, 0, .48)},
		}
	}
	return ElevationTokens{
		XS: ShadowSpec{X: 0, Y: 1, Blur: 3, Spread: 0, Color: ui.RGBA(15, 23, 42, .06)},
		MD: ShadowSpec{X: 0, Y: 4, Blur: 14, Spread: -2, Color: ui.RGBA(15, 23, 42, .10)},
		LG: ShadowSpec{X: 0, Y: 12, Blur: 28, Spread: -4, Color: ui.RGBA(15, 23, 42, .16)},
	}
}

func ApplyShadow(el ui.Element, s ShadowSpec) ui.Element {
	if s.Color.A == 0 || (s.Blur == 0 && s.Spread == 0 && s.X == 0 && s.Y == 0) {
		return el.NoShadow()
	}
	return el.Shadow(s.X, s.Y, s.Blur, s.Spread, s.Color)
}

func ApplyMaterial(c *ui.Context, el ui.Element, kind MaterialKind) ui.Element {
	t := TokensOf(c)
	switch kind {
	case MaterialCanvas:
		return el.Background(t.Color.Canvas).Radius(t.Radius.None).NoShadow()
	case MaterialSunken:
		return el.Background(t.Color.Sunken).Radius(t.Radius.Inset).Border(1, t.Color.BorderSubtle).NoShadow()
	case MaterialCard:
		return ApplyShadow(el.Background(t.Color.Surface).Radius(t.Radius.Surface).Border(t.Card.Edge, t.Color.BorderDefault), t.Elevation.XS)
	case MaterialInset:
		return el.Background(t.Color.Surface).Radius(t.Radius.Inset).Border(t.Card.Border, t.Color.BorderSubtle).NoShadow()
	case MaterialControl:
		return el.Background(t.Color.Surface).Radius(t.Radius.Control).Border(1, t.Color.BorderDefault).NoShadow()
	case MaterialFloating:
		return ApplyShadow(el.Background(t.Color.Elevated).Radius(t.Radius.Floating).Border(1, t.Color.BorderDefault), t.Elevation.MD)
	case MaterialModal:
		return ApplyShadow(el.Background(t.Color.Elevated).Radius(t.Radius.Modal).Border(1, t.Color.BorderDefault), t.Elevation.LG)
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

func StateColor(c *ui.Context, kind StateKind) ui.Color {
	return TokensOf(c).State.ForKind(kind)
}

func StateScale(c *ui.Context, kind StateKind) StateColorScale {
	colors := TokensOf(c).Color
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

func Divider(c *ui.Context) ui.Element {
	return ui.Box(c).FillWidth().Height(1).Background(TokensOf(c).Color.BorderSubtle)
}

// ApplyBorderOverlay keeps layout border width fixed at 1px while drawing a
// thicker emphasis stroke in DrawOver so HighContrast or active emphasis never
// shifts element bounds.
func ApplyBorderOverlay(el ui.Element, strokeWidth float32, color ui.Color, radius float32) ui.Element {
	el.Border(1, color)
	if strokeWidth <= 1 || color.A == 0 {
		return el
	}
	half := strokeWidth / 2
	return el.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if r.W <= strokeWidth || r.H <= strokeWidth {
			return
		}
		effRad := min(radius, min(r.W, r.H)/2)
		p.Stroke(
			ui.Rect{X: r.X + half, Y: r.Y + half, W: max(0, r.W-strokeWidth), H: max(0, r.H-strokeWidth)},
			color,
			max(0, effRad-half),
			strokeWidth,
		)
	})
}

func InsetWell(c *ui.Context, el ui.Element) ui.Element {
	t := TokensOf(c)
	border := ui.Color{}
	if c.Preferences().HighContrast {
		border = t.Color.BorderSubtle
	}
	return el.Background(t.Color.Sunken).Radius(t.Radius.Inset).Border(1, border).NoShadow()
}

func CompactLayout(c *ui.Context) bool {
	width, _ := c.Size()
	threshold := float32(1050)
	if FontScaleFactor(c) > 1.05 {
		threshold = 1080
	}
	return width < threshold || c.Preferences().TextScale > 1
}
