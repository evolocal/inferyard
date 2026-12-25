package design

import (
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type (
	SpaceScale         struct{ Zero, S1, S2, S3, S4, S5, S6, S7, S8, S9, S10, S12 float32 }
	RelationshipTokens struct{ Atomic, Tight, Group, Section, Chapter float32 }
	InsetTokens        struct {
		Page, Surface, NestedX, NestedY                   float32
		ControlLargeX, ControlX, ControlCompact, ControlY float32
		MicroX, MicroY, Empty                             float32
	}
	SpaceTokens struct {
		Scale SpaceScale
		Rel   RelationshipTokens
		Inset InsetTokens
	}
	ControlSize   int
	MaterialKind  int
	StateKind     int
	ControlTokens struct{ XS, SM, MD, LG float32 }
	TypeTokens    struct {
		PageTitle, HeaderTitle, CardTitle, Section, Metric, MetricLarge, Body, Caption, ShellLabel, ShellDetail float32
	}
	RadiusTokens struct {
		None, XS, SM, MD, LG, XL, XXL, Full, Surface, Inset, Control, Floating, Modal float32
	}
	ShadowSpec struct {
		X, Y, Blur, Spread float32
		Color              style.Color
	}
	ElevationTokens struct{ None, XS, MD, LG ShadowSpec }
	CardTokens      struct{ Padding, PaddingX, PaddingY, Border, Edge, EmptyPadding float32 }
	MetricTokens    struct{ PaddingX, PaddingY, Gap float32 }
	StateColors     struct{ Neutral, Active, Info, Success, Warning, Danger style.Color }
	Tokens          struct {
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
	TokensCacheKey struct {
		theme        ui.Theme
		highContrast bool
		accent       string
	}
	tokensCacheEntry struct {
		valid  bool
		key    TokensCacheKey
		tokens Tokens
	}
)

const (
	SizeMD ControlSize = iota
	SizeSM
	SizeLG
)

const (
	MaterialCanvas MaterialKind = iota
	MaterialSunken
	MaterialCard
	MaterialInset
	MaterialControl
	MaterialFloating
	MaterialModal
)

const (
	StateNeutral StateKind = iota
	StateActive
	StateInfo
	StateSuccess
	StateWarning
	StateDanger
)

func SpaceTokensFor(t *ui.Theme) SpaceTokens {
	sc := SpaceScale{0, t.Space(1), t.Space(2), t.Space(3), t.Space(4), t.Space(5), t.Space(6), t.Space(7), t.Space(8), t.Space(9), t.Space(10), t.Space(12)}
	return SpaceTokens{
		Scale: sc,
		Rel:   RelationshipTokens{sc.S1, sc.S2, sc.S3, sc.S4, sc.S6},
		Inset: InsetTokens{sc.S6, sc.S4, sc.S3, sc.S2, sc.S4, sc.S3, sc.S2, sc.S1, sc.S2, sc.S1, sc.S8},
	}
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

func CurrentTokensCacheKey() (TokensCacheKey, bool) {
	c := safeCurrentContext()
	if c == nil {
		return TokensCacheKey{}, false
	}
	return TokensCacheKey{theme: *c.Theme(), highContrast: c.Preferences().HighContrast, accent: AccentFor()}, true
}

func TokensOf() Tokens {
	if key, ok := CurrentTokensCacheKey(); ok {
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
	colors := ColorTokensFor(t, AccentFor(), c.Preferences().HighContrast)
	radius, card, metric := SurfaceTokensFor(t)
	return Tokens{
		Color: colors, Space: SpaceTokensFor(t), Type: TypeTokensFor(t), Control: ControlTokensFor(t),
		Radius: radius, Elevation: ElevationTokensFor(t.Dark), Card: card, Metric: metric, State: StateColorsFor(colors),
	}
}

func ControlTokensFor(t *ui.Theme) ControlTokens {
	return ControlTokens{t.Space(6), t.Space(7), t.Space(8), t.Space(9)}
}

func TypeTokensFor(t *ui.Theme) TypeTokens {
	return TypeTokens{t.Rem(1.57), t.Rem(1.14), t.Rem(1.14), t.Rem(1.0), t.Rem(1.29), t.Rem(1.71), t.Rem(1.0), t.Rem(12.0 / (13.0 * 0.96)), t.Rem(.84), t.Rem(.80)}
}

func ConcentricRadius(outer, padding float32) float32 {
	if outer <= 0 {
		return 0
	}
	return max(min(float32(4), outer), outer-padding)
}

func SurfaceTokensFor(t *ui.Theme) (RadiusTokens, CardTokens, MetricTokens) {
	sp := SpaceTokensFor(t)
	cardPad, cardRadius, modalRadius := sp.Inset.Surface, t.Space(3), t.Space(4)
	return RadiusTokens{
			None: 0, XS: t.Space(1), SM: t.Space(1.5), MD: t.Space(2), LG: t.Space(2.5), XL: cardRadius, XXL: modalRadius, Full: 9999,
			Surface: cardRadius, Inset: ConcentricRadius(cardRadius, cardPad), Control: t.Space(2), Floating: t.Space(2.5), Modal: modalRadius,
		},
		CardTokens{cardPad, cardPad, cardPad, 1, 1, sp.Inset.Empty},
		MetricTokens{sp.Inset.Surface, sp.Inset.NestedX, sp.Rel.Atomic}
}

func ElevationTokensFor(dark bool) ElevationTokens {
	if dark {
		return ElevationTokens{MD: ShadowSpec{Y: 4, Blur: 12, Spread: -2, Color: style.RGBA(0, 0, 0, .24)}, LG: ShadowSpec{Y: 8, Blur: 20, Spread: -4, Color: style.RGBA(0, 0, 0, .32)}}
	}
	return ElevationTokens{MD: ShadowSpec{Y: 4, Blur: 12, Spread: -2, Color: style.RGBA(15, 23, 42, .08)}, LG: ShadowSpec{Y: 8, Blur: 20, Spread: -4, Color: style.RGBA(15, 23, 42, .12)}}
}

func ApplyShadow(el ui.Element, s ShadowSpec) ui.Element {
	if !s.Color.IsSet() || s.Color.A == 0 || (s.Blur == 0 && s.Spread == 0 && s.X == 0 && s.Y == 0) {
		return el.Style(style.Shadow(style.BoxShadow{}))
	}
	return el.Style(style.Shadow(style.BoxShadow{X: s.X, Y: s.Y, Blur: s.Blur, Spread: s.Spread, Color: s.Color}))
}

func FloatingMenuShadow(dark, highContrast bool) style.Attr {
	if highContrast {
		return style.Shadow(style.BoxShadow{})
	}
	if dark {
		return style.Shadow(style.BoxShadow{Y: 4, Blur: 14, Spread: -2, Color: style.RGBA(0, 0, 0, .28)})
	}
	return style.Shadow(style.BoxShadow{Y: 4, Blur: 14, Spread: -2, Color: style.RGBA(15, 23, 42, .09)})
}

func ApplyMaterial(el ui.Element, kind MaterialKind) ui.Element {
	c, t := safeCurrentContext(), TokensOf()
	hc := c != nil && ui.Untrack(c.Preferences).HighContrast
	switch kind {
	case MaterialCanvas:
		return el.Style(style.Background(t.Color.Canvas), style.Radius(t.Radius.None), style.Shadow(style.BoxShadow{}))
	case MaterialSunken, MaterialInset:
		return InsetWell(el)
	case MaterialCard:
		bdr := pick(hc, t.Color.BorderDefault, t.Color.BorderSubtle)
		return el.Style(style.Background(t.Color.Surface), style.Radius(t.Radius.Surface), style.BorderWidth(t.Card.Edge), style.BorderColor(bdr), style.Shadow(style.BoxShadow{}))
	case MaterialControl:
		return el.Style(style.Background(t.Color.Surface), style.Radius(t.Radius.Control), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault), style.Shadow(style.BoxShadow{}))
	case MaterialFloating:
		bdr := pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)
		return ApplyShadow(el.Style(style.Background(t.Color.Elevated), style.Radius(t.Radius.Floating), style.BorderWidth(1), style.BorderColor(bdr)), pick(hc, ShadowSpec{}, t.Elevation.MD))
	case MaterialModal:
		bdr := pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)
		return ApplyShadow(el.Style(style.Background(t.Color.Elevated), style.Radius(t.Radius.Modal), style.BorderWidth(1), style.BorderColor(bdr)), pick(hc, ShadowSpec{}, t.Elevation.LG))
	default:
		return el
	}
}

func StateColorsFor(c ColorTokens) StateColors {
	return StateColors{c.Neutral.Solid, c.Active.Solid, c.Info.Solid, c.Success.Solid, c.Warning.Solid, c.Danger.Solid}
}

func StateScale(kind StateKind) StateColorScale {
	c := TokensOf().Color
	switch kind {
	case StateActive:
		return c.Active
	case StateInfo:
		return c.Info
	case StateSuccess:
		return c.Success
	case StateWarning:
		return c.Warning
	case StateDanger:
		return c.Danger
	default:
		return c.Neutral
	}
}

func Divider() ui.Element {
	return ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(TokensOf().Color.BorderSubtle))
}

func ApplyBorderOverlay(el ui.Element, strokeWidth float32, color style.Color, radius float32) ui.Element {
	el.Style(style.BorderWidth(1), style.BorderColor(color))
	if strokeWidth <= 1 || color.A == 0 {
		return el
	}
	half := strokeWidth / 2
	return el.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if r.W > strokeWidth && r.H > strokeWidth {
			effRad := min(radius, min(r.W, r.H)/2)
			p.Border(ui.Rect{X: r.X + half, Y: r.Y + half, W: r.W - strokeWidth, H: r.H - strokeWidth}, color, strokeWidth, max(0, effRad-half))
		}
	})
}

func InsetWell(el ui.Element) ui.Element {
	c, t := safeCurrentContext(), TokensOf()
	if c != nil && ui.Untrack(c.Preferences).HighContrast {
		return ApplyBorderOverlay(el.Style(style.Background(t.Color.Sunken), style.Radius(t.Radius.Inset), style.Shadow(style.BoxShadow{})), 1.5, t.Color.BorderStrong, t.Radius.Inset)
	}
	return el.Style(style.Background(t.Color.Sunken), style.Radius(t.Radius.Inset), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Shadow(style.BoxShadow{}))
}

func CompactLayout() bool {
	c := ui.Current()
	return c.Size().Get().Width < pick(FontScaleFactor() > 1.05, float32(1080), float32(1050)) || c.Preferences().TextScale > 1
}

type (
	ctxStateEntry struct {
		val      any
		lastUsed uint64
	}
	ctxStateBucket struct {
		mu     sync.Mutex
		seq    uint64
		values map[any]ctxStateEntry
	}
)

var (
	ctxBucketsMu sync.Mutex
	ctxBuckets   = map[weak.Pointer[ui.Context]]*ctxStateBucket{}
)

func safeCurrentContext() (c *ui.Context) {
	defer func() { _ = recover() }()
	return ui.Current()
}

func windowState[T any](key any, init func() T) *T {
	c := safeCurrentContext()
	if c == nil {
		return nil
	}
	wp := weak.Make(c)
	ctxBucketsMu.Lock()
	b, ok := ctxBuckets[wp]
	if !ok {
		b = &ctxStateBucket{values: map[any]ctxStateEntry{}}
		ctxBuckets[wp] = b
		runtime.AddCleanup(c, func(k weak.Pointer[ui.Context]) {
			ctxBucketsMu.Lock()
			delete(ctxBuckets, k)
			ctxBucketsMu.Unlock()
		}, wp)
	}
	ctxBucketsMu.Unlock()

	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	if e, ok := b.values[key]; ok {
		e.lastUsed = b.seq
		b.values[key] = e
		return e.val.(*T)
	}
	if len(b.values) >= 256 {
		type cand struct {
			k any
			u uint64
		}
		var cands []cand
		for k, e := range b.values {
			s, isStr := k.(string)
			rt := reflect.TypeOf(k)
			if !(isStr && (strings.HasPrefix(s, "design.") || strings.HasPrefix(s, "studio-"))) && !(rt != nil && rt.Kind() == reflect.Struct && rt.NumField() == 0) {
				cands = append(cands, cand{k, e.lastUsed})
			}
		}
		slices.SortFunc(cands, func(a, b cand) int { return pick(a.u < b.u, -1, pick(a.u > b.u, 1, 0)) })
		for i := range min(len(cands), max(1, len(cands)/4)) {
			delete(b.values, cands[i].k)
		}
	}
	val := new(T)
	if init != nil {
		*val = init()
	}
	b.values[key] = ctxStateEntry{val, b.seq}
	return val
}
