package pages

import (
	_ "embed"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	mygoi18n "github.com/egoist/mygo/i18n"
	_ "github.com/egoist/mygo/locales/zh-Hans"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func init() { l10n.SetLocaleProvider(mygoi18n.Locale) }

const (
	geistFontFamily              = "Geist"
	scrollbarGutter              = design.ScrollbarGutter
	defaultCompactContainerWidth = float32(760)
	loadingDelay                 = design.LoadingDelay
	loadingMinShow               = design.LoadingMinShow
	loadingSlowThreshold         = design.LoadingSlowThreshold
)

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
		for _, data := range [][]byte{geistRegularTTF, geistMediumTTF, geistSemiBoldTTF, geistBoldTTF} {
			_ = ui.RegisterFont(data, geistFontFamily)
		}
	})
}

func studioThemeFor(dark bool) *ui.Theme {
	ensureGeistFont()
	t := design.BasePalette(dark)
	t.Dark = dark
	design.ApplyPalette(t, design.PaletteFor(dark))
	t.Radius, t.Spacing = 8, 4
	t.Font = geistFontFamily
	t.FontSize = design.ApplyFontSizeFor(t.FontSize)
	t.TooltipDelay = design.LabelOpenDelay
	design.ApplyThemePreferences(t)
	return t
}

func studioTheme() *ui.Theme                { return studioThemeFor(ui.Current().Theme().Dark) }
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

func syncNativeTheme(mode string) {
	switch normalizeThemeMode(mode) {
	case core.ThemeLight:
		mygo.Theme.SetSource(mygo.ThemeLight)
	case core.ThemeDark:
		mygo.Theme.SetSource(mygo.ThemeDark)
	default:
		mygo.Theme.SetSource(mygo.ThemeSystem)
	}
}

func uiLang() string                   { return design.ContextLocale() }
func tr(key string) string             { return l10n.T(design.ContextLocale(), key) }
func trf(key string, kv ...any) string { return l10n.Tf(design.ContextLocale(), key, kv...) }
func syncNativeLocale(setting string)  { mygo.App.SetLocale(l10n.LocaleForSetting(setting)) }
func syncStartupNativeLocale(setting string) {
	syncStartupNativeLocaleWith(setting, os.Getenv, syncNativeLocale)
}
func syncStartupNativeLocaleWith(setting string, getenv func(string) string, apply func(string)) {
	if (getenv == nil || strings.TrimSpace(getenv("MYGO_LOCALE")) == "") && apply != nil {
		apply(setting)
	}
}

// --- Generic helpers & layout combinators ---

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}

func firstColor(primary, fallback style.Color) style.Color {
	return pick(primary.A > 0, primary, fallback)
}

func appendNonEmpty(dst []string, items ...string) []string {
	for _, s := range items {
		if s != "" {
			dst = append(dst, s)
		}
	}
	return dst
}

func setMap[K comparable, V any](m *map[K]V, k K, v V) {
	if *m == nil {
		*m = map[K]V{}
	}
	(*m)[k] = v
}

func vStack(gap float32, fn func()) ui.Element {
	return ui.Column().Style(style.Width(style.Fill), style.Gap(gap)).Children(fn)
}
func vGrow(gap float32, fn func()) ui.Element {
	return ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(gap)).Children(fn)
}
func hRow(gap float32, fn func()) ui.Element {
	return ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(gap)).Children(fn)
}
func hWrap(gap float32, fn func()) ui.Element {
	return ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(gap)).Children(fn)
}
func hCenter(gap float32, fn func()) ui.Element {
	return ui.Row().Style(style.Align(style.Center), style.Gap(gap)).Children(fn)
}
func hShrink(gap float32, fn func()) ui.Element {
	return ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(gap)).Children(fn)
}
func hWrapCenter(gap float32, fn func()) ui.Element {
	return ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(gap)).Children(fn)
}
func dialogActionsRow(fn func()) ui.Element {
	return ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Justify(style.End), style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Tight)).Children(fn)
}
func fillRow(gap float32, fn func()) ui.Element {
	return ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(gap)).Children(fn)
}
func toolbarRow(fn func()) ui.Element {
	return hWrap(design.TokensOf().Space.Rel.Tight, fn)
}

func staggerColumn(key string, gap float32, fn func(*design.StaggerList)) {
	list := ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(gap))
	items := design.BeginStaggerListKeyed(key, gap)
	list.Children(func() { fn(items) })
	items.End()
}

func heading(title string, level int) ui.Element {
	scale := design.TokensOf().Type
	size := pick(level == 1, scale.PageTitle, pick(level == 2, scale.CardTitle, scale.Section))
	return ui.Text(title).Style(style.FontWeight(style.Bold), style.FontSize(size), style.Balance(true)).Role(ui.RoleHeading).Level(level)
}

func section(title string, fn func()) {
	ui.Column().Style(style.Gap(design.TokensOf().Space.Rel.Group)).Children(func() { heading(title, 3); fn() })
}

func card(title string, fn func()) {
	t := design.TokensOf()
	col := design.ApplyMaterial(ui.Column().Style(style.MinWidth(0), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
	innerW := max(float32(200), containerWidth(col, 0)-t.Card.PaddingX*2-2)
	col.Children(func() {
		heading(title, 2)
		withContainerWidthHint(innerW, fn)
	})
}

func cardColumn(gap float32, fn func()) ui.Element {
	t := design.TokensOf()
	col := design.ApplyMaterial(ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(gap), style.Padding(t.Card.Padding)), design.MaterialCard)
	innerW := max(float32(200), containerWidth(col, 0)-t.Card.Padding*2-2)
	return col.Children(func() { withContainerWidthHint(innerW, fn) })
}

func compactCard(el ui.Element, pad float32) (ui.Element, float32) {
	t := design.TokensOf()
	outer := t.Radius.LG
	return design.ApplyMaterial(el.Style(style.Padding(pad)), design.MaterialCard).Style(style.Radius(outer)), design.ConcentricRadius(outer, pad)
}

func compactListRowCard(key string, build func(iconR float32) listRowOptions, extra func(rowR float32)) {
	t := design.TokensOf()
	cardEl, rowR := compactCard(ui.Column().Key(key).Style(style.Width(style.Fill)), t.Space.Inset.ControlY)
	iconR := design.ConcentricRadius(rowR, t.Space.Rel.Tight)
	cardEl.Children(func() {
		opts := build(iconR)
		opts.Radius, opts.BoldTitle = rowR, true
		listRow(opts)
		if extra != nil {
			extra(rowR)
		}
	})
}

func sunkenColumn(padY, padX, gap float32, fn func()) ui.Element {
	return cardInsetWell(ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(gap), style.Padding(padY, padX))).Children(fn)
}

func cardDivider() ui.Element { return design.Divider() }
func cardVerticalDivider() ui.Element {
	return ui.Box().Style(style.Width(1), style.Height(style.Fill), style.NoShrink(true), style.Background(design.TokensOf().Color.BorderSubtle))
}
func cardInsetWell(el ui.Element) ui.Element { return design.InsetWell(el) }

func cardSettingRow(title, description string, control func()) {
	t := design.TokensOf()
	ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Section)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			balancedText(title).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
			if description != "" {
				prettyText(description).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			}
		})
		if control != nil {
			hShrink(t.Space.Rel.Tight, control)
		}
	})
}

func groupedSection(title string, headerRight func(), body func()) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Tight, func() {
		if title != "" || headerRight != nil {
			hRow(t.Space.Rel.Tight, func() {
				if title != "" {
					el := ui.Text(title).Style(style.FontWeight(600), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgSecondary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
					design.TooltipIfTruncated(el, title, title, t.Type.Section, true)
				}
				if headerRight != nil {
					headerRight()
				}
			})
		}
		cardColumn(t.Space.Rel.Group, body)
	})
}

func dangerSection(title string, body func()) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Tight, func() {
		if title != "" {
			el := ui.Text(title).Style(style.FontWeight(600), style.FontSize(t.Type.Section), style.TextColor(t.Color.Danger.Fg), style.MinWidth(0), style.SingleLine(true))
			design.TooltipIfTruncated(el, title, title, t.Type.Section, true)
		}
		box := ui.Column().Style(
			style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group),
			style.Padding(t.Card.PaddingY, t.Card.PaddingX), style.Radius(t.Radius.Surface),
			style.Background(t.Color.Surface), style.BorderWidth(t.Card.Edge), style.BorderColor(t.Color.Danger.Border),
			sizeHeightTransition(),
		)
		if currentPreferences().HighContrast {
			design.ApplyBorderOverlay(box, 1.5, t.Color.Danger.Solid, t.Radius.Surface)
		} else {
			design.ApplyShadow(box, t.Elevation.XS)
		}
		innerW := max(float32(200), containerWidth(box, 0)-t.Card.PaddingX*2-2)
		box.Children(func() { withContainerWidthHint(innerW, body) })
	})
}

// --- Responsive width & text helpers ---

func fontScaleFactor() float32                        { return design.FontScaleFactor() }
func estimatedContentWidth() float32                  { return design.EstimatedContentWidth() }
func setContentWidthHint(width float32)               { design.SetContentWidthHint(width) }
func withContainerWidthHint(width float32, fn func()) { design.WithContainerWidthHint(width, fn) }
func containerWidth(el ui.Element, fallback float32) float32 {
	return design.ContainerWidth(el, fallback)
}
func compactForWidth(w, threshold float32) bool { return design.CompactForWidth(w, threshold) }
func gridColumnsForWidth(containerW, minColW, gap float32, maxCols int) int {
	return design.GridColumnsForWidth(containerW, minColW, gap, maxCols)
}
func isCompactContainer(el ui.Element, threshold float32) bool {
	return compactForWidth(containerWidth(el, 0), pick(threshold > 0, threshold, defaultCompactContainerWidth))
}
func isCompactContent(threshold float32) bool {
	return compactForWidth(estimatedContentWidth(), pick(threshold > 0, threshold, defaultCompactContainerWidth))
}
func responsiveColumns(el ui.Element, minColW float32, maxCols int) int {
	return gridColumnsForWidth(containerWidth(el, 0), minColW, design.TokensOf().Space.Rel.Group, maxCols)
}
func contentColumns(minColW float32, maxCols int) int {
	return gridColumnsForWidth(estimatedContentWidth(), minColW, design.TokensOf().Space.Rel.Group, maxCols)
}
func responsiveHost(build func(width float32)) ui.Element {
	host := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
	w := containerWidth(host, 0)
	host.Children(func() {
		if build != nil {
			withContainerWidthHint(w, func() { build(w) })
		}
	})
	return host
}
func truncateCodeGroups(s string, keepHead, keepTail int) string {
	return design.TruncateCodeGroups(s, keepHead, keepTail)
}
func kvLabelWidthFor(containerW float32) float32 { return design.KVLabelWidthFor(containerW) }
func fitCanvasMiddleLine(p *ui.Painter, span ui.Span, maxW float32) (ui.Span, float32) {
	return design.FitCanvasSingleLine(p, span, maxW, true)
}
func singleLineTextHeight(size float32) float32 { return cachedSingleLineHeight(size) }

func fitMetricScale(samples []string, baseSize float32, weight int, availW float32) float32 {
	if ui.Current() == nil || availW <= 0 || baseSize <= 0 || len(samples) == 0 {
		return baseSize
	}
	var maxW float32
	for _, sample := range samples {
		if sample != "" {
			if w := cachedMeasureTextWidth(sample, baseSize, weight, true); w > maxW {
				maxW = w
			}
		}
	}
	if maxW <= availW || maxW <= 0 {
		return baseSize
	}
	return baseSize * max(float32(0.85), availW/maxW)
}

func compactTimestamp(full string, fontSize, availW float32) string {
	trimmed := strings.TrimSpace(full)
	if trimmed == "" || ui.Current() == nil || availW <= 0 {
		return trimmed
	}
	fits := func(s string) bool { return cachedMeasureTextWidth(s, fontSize, 0, true) <= availW }
	if fits(trimmed) {
		return trimmed
	}
	if len(trimmed) >= 16 && (trimmed[10] == ' ' || trimmed[10] == 'T') {
		for _, cand := range [3]string{trimmed[:10] + " " + trimmed[11:16], trimmed[5:10] + " " + trimmed[11:16], trimmed[5:10]} {
			if fits(cand) {
				return cand
			}
		}
		return trimmed[5:10]
	}
	return trimmed
}

var (
	reNoBreakUnit   = regexp.MustCompile(`(\d)\s+(GiB\+?|MiB\+?|KiB|TiB|GB\+?|MB|KB|TB|tok/s|B/s|ms|s|tokens|token|B)\b`)
	reNoBreakEmDash = regexp.MustCompile(`—\s+(\S)`)
)

func bindNoBreakPairs(s string) string {
	if s == "" || !strings.ContainsRune(s, ' ') {
		return s
	}
	return reNoBreakEmDash.ReplaceAllString(reNoBreakUnit.ReplaceAllString(s, "$1\u00a0$2"), "—\u00a0$1")
}

func prettyText(s string) ui.Element {
	bound := bindNoBreakPairs(s)
	el := ui.Text(bound).Style(style.Pretty(true))
	if bound != s {
		el.Label(s)
	}
	return el
}

func balancedText(s string) ui.Element { return ui.Text(s).Style(style.Balance(true)) }

func hasDigit(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func captionNum(text string) ui.Element {
	return secondaryCaption(text).Style(style.FontFeatures("tnum"))
}
func mutedNum(text string) ui.Element {
	return tertiaryCaption(text).Style(style.FontFeatures("tnum"))
}

func truncTextAttrs(size float32, weight int, color style.Color, tabular bool) []style.Attr {
	attrs := []style.Attr{style.FontSize(size), style.TextColor(color), style.MinWidth(0), style.SingleLine(true)}
	if weight >= 700 {
		attrs = append(attrs, style.FontWeight(style.Bold))
	} else if weight > 0 && weight != 400 {
		attrs = append(attrs, style.FontWeight(style.Weight(weight)))
	}
	if tabular {
		attrs = append(attrs, style.FontFeatures("tnum"))
	}
	return attrs
}

func truncText(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	el := ui.Text(text).Style(truncTextAttrs(size, weight, color, tabular)...)
	design.TooltipIfTruncated(el, text, text, size, weight >= 600)
	return el
}

func truncTextMiddle(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	el := ui.Text(text).Style(truncTextAttrs(size, weight, color, tabular)...).TruncateMiddle()
	design.TooltipIfTruncatedStyled(el, text, text, design.TooltipStyleOptions{FontSize: size, FontWeight: weight, AlignStart: true, ShowArrow: true})
	return el
}

func truncTextNoFocus(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	return ui.Text(text).Style(truncTextAttrs(size, weight, color, tabular)...)
}

func truncTextMiddleNoFocus(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	return truncTextNoFocus(text, size, weight, color, tabular).TruncateMiddle()
}

func tooltipOnParentIfTruncated(parent, textEl ui.Element, fullText string, fontSize float32, weight int) {
	design.TooltipOnParentIfTruncated(parent, textEl, fullText, fullText, design.TooltipStyleOptions{FontSize: fontSize, FontWeight: weight, AlignStart: true, ShowArrow: true})
}

func tooltipOnParentIfCut(parent, textEl ui.Element, displayedText, fullText string, fontSize float32) {
	design.TooltipOnParentIfTruncated(parent, textEl, displayedText, fullText, design.TooltipStyleOptions{FontSize: fontSize, FontWeight: 400, AlignStart: true, ShowArrow: true})
}

func hoverTooltipIfTruncated(el ui.Element, displayedText, fullText string, fontSize float32, weight int) {
	design.TooltipOnParentIfTruncated(el, el, displayedText, fullText, design.TooltipStyleOptions{FontSize: fontSize, FontWeight: weight, AlignStart: true, ShowArrow: true})
}

func fadedMenuText(text string, size float32, weight int, fg style.Color) (ui.Element, bool) {
	box := ui.Box().Style(style.Grow(1), style.MinWidth(0), style.Overflow(style.ClipX))
	natW := cachedMeasureTextWidth(text, size, weight, false)
	ui.Effect(func() {
		if boxW := box.Size().Get().Width; boxW > 0 && natW > boxW+1 {
			if g, ok := horizontalFadeMask(false, true, min(float32(0.24), max(float32(0.08), 22/boxW))); ok {
				box.Mask(ui.Mask{Image: g})
				return
			}
		}
		box.Mask()
	})
	boxW := box.LayoutBounds().W
	if boxW <= 0 {
		boxW = box.Bounds().W
	}
	var txt ui.Element
	box.Children(func() {
		attrs := []style.Attr{style.FontSize(size), style.TextColor(fg), style.NoWrap(true)}
		if weight >= 700 {
			attrs = append(attrs, style.FontWeight(style.Bold))
		} else if weight > 0 && weight != 400 {
			attrs = append(attrs, style.FontWeight(style.Weight(weight)))
		}
		txt = ui.Text(text).Style(attrs...)
	})
	return txt, boxW > 0 && natW > boxW+1
}

func shapedMultiLineHeight(text string, size, maxW float32) float32 {
	c := ui.Current()
	if c == nil || strings.TrimSpace(text) == "" || maxW <= 0 {
		return 0
	}
	if layout := c.ShapeText(bindNoBreakPairs(text), style.FontSize(size), maxW); layout != nil {
		return layout.Height
	}
	return 0
}

func measureMultiLineHeight(text string, size, maxW float32, maxLines int) float32 {
	h := shapedMultiLineHeight(text, size, maxW)
	if h <= 0 {
		return 0
	}
	if maxLines > 0 {
		if oneH := singleLineTextHeight(size); oneH > 0 {
			h = min(h, oneH*float32(maxLines)+2)
		}
	}
	return float32(math.Ceil(float64(h)))
}

func textExceedsMaxLines(text string, size, maxW float32, maxLines int) bool {
	if maxLines <= 0 {
		return false
	}
	oneH := singleLineTextHeight(size)
	return oneH > 0 && shapedMultiLineHeight(text, size, maxW) > oneH*float32(maxLines)+2
}

// --- Fade strips & scroll helpers ---

func horizontalFadeMask(canLeft, canRight bool, fadeFrac float32) (ui.LinearGradient, bool) {
	return horizontalFadeMaskClearRight(canLeft, canRight, fadeFrac, 0)
}

func horizontalFadeMaskClearRight(canLeft, canRight bool, fadeFrac, rightClearFrac float32) (ui.LinearGradient, bool) {
	if !canLeft && !canRight {
		return ui.LinearGradient{}, false
	}
	black := style.RGB(0, 0, 0)
	clearR := max(float32(0), min(float32(0.25), rightClearFrac))
	end := 1 - clearR
	f := max(float32(0.04), min(float32(0.18), fadeFrac))
	if end < f*2+0.02 {
		f = max(float32(0.02), (end-0.02)/2)
	}
	stops := make([]ui.GradientStop, 0, 6)
	if canLeft {
		stops = append(stops, ui.GradientStop{Color: style.Transparent, At: 0}, ui.GradientStop{Color: black, At: f})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 0})
	}
	if canRight {
		stops = append(stops, ui.GradientStop{Color: black, At: end - f}, ui.GradientStop{Color: style.Transparent, At: end})
		if clearR > 0 {
			stops = append(stops, ui.GradientStop{Color: black, At: end}, ui.GradientStop{Color: black, At: 1})
		}
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 1})
	}
	return ui.LinearGradient{Angle: 90, Stops: stops}, true
}

func verticalFadeMask(canTop, canBottom bool, fadeFrac float32) (ui.LinearGradient, bool) {
	if !canTop && !canBottom {
		return ui.LinearGradient{}, false
	}
	black := style.RGB(0, 0, 0)
	f := max(float32(0.04), min(float32(0.16), fadeFrac))
	stops := make([]ui.GradientStop, 0, 4)
	if canTop {
		stops = append(stops, ui.GradientStop{Color: style.Transparent, At: 0}, ui.GradientStop{Color: black, At: f})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 0})
	}
	if canBottom {
		stops = append(stops, ui.GradientStop{Color: black, At: 1 - f}, ui.GradientStop{Color: style.Transparent, At: 1})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 1})
	}
	return ui.LinearGradient{Angle: 180, Stops: stops}, true
}

func drawQuietChevron(left bool, color style.Color) ui.Element {
	return drawQuietChevronDynamic(left, func() style.Color { return color })
}

func drawQuietChevronDynamic(left bool, color func() style.Color) ui.Element {
	return ui.Box().Style(style.Width(12), style.Height(12), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		var pt ui.Path
		cx, cy, dx, dy := r.X+r.W/2, r.Y+r.H/2, float32(2.2), float32(3.8)
		if left {
			pt.MoveTo(cx+dx, cy-dy).LineTo(cx-dx, cy).LineTo(cx+dx, cy+dy)
		} else {
			pt.MoveTo(cx-dx, cy-dy).LineTo(cx+dx, cy).LineTo(cx-dx, cy+dy)
		}
		p.StrokePath(&pt, 1.5, color())
	})
}

type fadeStripOptions struct {
	MaxWidthPercent float32
	ShowArrows      bool
	ArrowWidth      float32
	FadeWidth       float32
	Scroll          *ui.ScrollState
}

type fadeStripHostRegistry struct{ byHost map[uint64]*ui.ScrollState }

func fadeStripScrollRegistry() *fadeStripHostRegistry {
	return pageWindowState("pages.fade_strip_scrolls", func() fadeStripHostRegistry {
		return fadeStripHostRegistry{byHost: map[uint64]*ui.ScrollState{}}
	})
}

func horizontalFadeStrip(key string, opts fadeStripOptions, build func()) ui.Element {
	type fadeKey struct{ key string }
	t := design.TokensOf()
	maxW, arrowW, fadeW := pick(opts.MaxWidthPercent > 0, opts.MaxWidthPercent, float32(100)), pick(opts.ArrowWidth > 0, opts.ArrowWidth, float32(20)), pick(opts.FadeWidth > 0, opts.FadeWidth, float32(24))
	host := ui.Box().Key("fade-strip-"+key).Style(style.MinWidth(0), style.MaxWidth(style.Percent(maxW)))
	st := opts.Scroll
	if st == nil {
		if slot := pageWindowState(fadeKey{key: key}, ui.NewScrollState); slot != nil {
			st = *slot
		}
		if st == nil {
			st = ui.NewScrollState()
		}
	}
	if reg := fadeStripScrollRegistry(); reg != nil && host.Valid() {
		id := host.ID()
		reg.byHost[id] = st
		ui.OnCleanup(func() {
			if reg.byHost[id] == st {
				delete(reg.byHost, id)
			}
		})
	}
	stepFor := func() float32 {
		w := host.Bounds().W
		if w <= 0 {
			w = host.LayoutBounds().W
		}
		return max(float32(96), w*0.62)
	}
	renderArrow := func(akey string, left bool, onClick func()) {
		hovered := false
		var chev ui.Element
		btn := ui.ButtonBase().Key(akey).Style(
			style.Position(style.Absolute), pick(left, style.Left(0), style.Right(0)), style.Top(0), style.Bottom(0),
			style.Width(arrowW), style.Align(style.Center), style.Justify(style.Center),
		).Label(tr(pick(left, "common.scroll_left", "common.scroll_right")))
		btn.OnHover(func(in bool) { hovered = in; chev.Repaint() })
		btn.Children(func() {
			chev = drawQuietChevronDynamic(left, func() style.Color { return pick(hovered, t.Color.FgPrimary, t.Color.FgSecondary) })
		})
		btn.OnClick(onClick)
	}
	host.Children(func() {
		sc := ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.MinWidth(0), style.MaxWidth(style.Percent(100))).
			Key("fade-sc-" + key).TrackScroll(st).Scrollbars(false)
		ui.Effect(func() {
			x, maxX := st.X(), st.MaxX()
			fadeFrac := float32(0.10)
			if hostW := host.Size().Get().Width; hostW > 0 {
				fadeFrac = min(0.18, max(0.05, fadeW/hostW))
			}
			if g, ok := horizontalFadeMask(x > 1, maxX > 1 && x < maxX-1, fadeFrac); ok {
				sc.Mask(ui.Mask{Image: g})
			} else {
				sc.Mask()
			}
		})
		sc.Children(build)
		if opts.ShowArrows {
			ui.Show(func() bool { return st.X() > 1 }, func() {
				renderArrow("fade-left-"+key, true, func() { st.ScrollTo(max(0, ui.Untrack(st.X)-stepFor()), 0, ui.Smooth) })
			})
			ui.Show(func() bool { maxX := st.MaxX(); return maxX > 1 && st.X() < maxX-1 }, func() {
				renderArrow("fade-right-"+key, false, func() { st.ScrollTo(min(ui.Untrack(st.MaxX), ui.Untrack(st.X)+stepFor()), 0, ui.Smooth) })
			})
		}
	})
	return host
}

func verticalFadeScroll(key string, maxH float32, label string, build func()) ui.Element {
	return verticalFadeScrollBleed(key, maxH, label, 0, build)
}

func verticalFadeScrollBleed(key string, maxH float32, label string, bleed float32, build func()) ui.Element {
	type vfadeKey struct{ key string }
	bleeding := bleed >= scrollbarGutter
	hostAttrs := []style.Attr{style.MinWidth(0)}
	if bleeding {
		hostAttrs = append(hostAttrs, style.AlignSelf(style.Stretch), style.Margin(0, -bleed, 0, 0))
	} else {
		hostAttrs = append(hostAttrs, style.Width(style.Fill))
	}
	if maxH > 0 {
		hostAttrs = append(hostAttrs, style.MaxHeight(maxH))
	}
	host := ui.Column().Key("vfade-host-" + key).Style(hostAttrs...)
	var st *ui.ScrollState
	if slot := pageWindowState(vfadeKey{key: key}, ui.NewScrollState); slot != nil {
		st = *slot
	}
	if st == nil {
		st = ui.NewScrollState()
	}
	rightPad := pick(bleeding, bleed, scrollbarGutter)
	host.Children(func() {
		svAttrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), style.MinHeight(0), style.Padding(0, rightPad, 0, 0)}
		if maxH > 0 {
			svAttrs = append(svAttrs, style.MaxHeight(maxH))
		}
		sv := design.ScrollView(design.ScrollViewOptions{}).Key("vfade-sv-" + key).Style(svAttrs...).TrackScroll(st).Scrollbars(false)
		if label != "" {
			sv.Label(label)
		}
		ui.Effect(func() {
			y, maxY := st.Y(), st.MaxY()
			hostH := host.Size().Get().Height
			if hostH <= 0 {
				hostH = maxH
			}
			fadeFrac := float32(0.08)
			if hostH > 0 {
				fadeFrac = min(0.14, max(0.04, 18/hostH))
			}
			if g, ok := verticalFadeMask(y > 1, maxY > 1 && y < maxY-1, fadeFrac); ok {
				sv.Mask(ui.Mask{Image: g})
			} else {
				sv.Mask()
			}
		})
		sv.Children(build)
		design.RenderOverlayScrollbars(host, sv, design.OverlayScrollbarOptions{
			Key: "vfade-" + key, Scroll: st, Vertical: true,
			HitZoneWidth: min(design.ScrollbarHitZoneWidth, rightPad), SurfaceColor: design.TokensOf().Color.Elevated,
		})
	})
	return host
}

func ensureSelectedVisible[T comparable](stripHost, listEl, activeEl ui.Element, key string, selected T) {
	type selScrollKey struct {
		scroll *ui.ScrollState
		key    string
	}
	type selScrollState struct {
		last        T
		lastVpW     float32
		initialized bool
	}
	if !stripHost.Valid() || !listEl.Valid() || !activeEl.Valid() {
		return
	}
	reg := fadeStripScrollRegistry()
	if reg == nil {
		return
	}
	scrollSt := reg.byHost[stripHost.ID()]
	if scrollSt == nil {
		return
	}
	st := pageWindowState(selScrollKey{scroll: scrollSt, key: key}, func() selScrollState { return selScrollState{last: selected} })
	if st == nil {
		return
	}
	ui.Effect(func() {
		vpW, itemW := stripHost.Size().Get().Width, activeEl.Size().Get().Width
		_ = listEl.Size().Get()
		maxX := scrollSt.MaxX()
		if vpW <= 0 || itemW <= 0 {
			return
		}
		itemB, listB := activeEl.LayoutBounds(), listEl.LayoutBounds()
		if itemB.W <= 0 {
			itemB = activeEl.Bounds()
		}
		if listB.W <= 0 {
			listB = listEl.Bounds()
		}
		if itemB.W <= 0 || (!st.initialized && listB.W > vpW+1 && maxX <= 1) {
			return
		}
		if !st.initialized || math.Abs(float64(vpW-st.lastVpW)) > 1 || st.last != selected {
			st.initialized, st.last, st.lastVpW = true, selected, vpW
			if ui.Untrack(scrollSt.MaxX) > 1 {
				curX, relX := ui.Untrack(scrollSt.X), itemB.X-listB.X
				if relX < curX+28 || relX+itemB.W > curX+vpW-28 {
					targetX := max(float32(0), min(ui.Untrack(scrollSt.MaxX), relX+itemB.W/2-vpW/2))
					scrollSt.ScrollTo(targetX, 0, pick(design.MotionAnimated(), ui.Smooth, ui.Animation{}))
				}
			}
		}
	})
}

// --- Buttons ---

type buttonIconSide int

const (
	buttonIconNone buttonIconSide = iota
	buttonIconLeading
	buttonIconTrailing
)

func applyTactileButtonMaterial(b ui.Element, vt design.TactileVariantTokens, m design.TactileButtonMetrics) (labelColor, underlineColor style.Color, hovered, pressed bool) {
	labelColor, underlineColor, hovered, pressed = design.ApplyTactileButtonMaterial(b, vt, m)
	guardElementPress(b)
	return labelColor, underlineColor, hovered, pressed
}

func styleButtonSize(b ui.Element, size design.ControlSize) ui.Element {
	m := design.TactileButtonMetricsFor(size)
	return b.Style(
		style.NoShrink(true), style.MinHeight(m.Height), style.Padding(0, m.PaddingX),
		style.Radius(m.Radius), style.MaxWidth(style.Percent(100)), style.AlignSelf(style.Start),
		style.FontSize(m.LabelSize), style.FontWeight(600),
	)
}

func applyButtonVariantStyle(b ui.Element, variant design.ButtonVariant, size design.ControlSize) ui.Element {
	m := design.TactileButtonMetricsFor(size)
	applyTactileButtonMaterial(b, design.TactileButtonTokensFor(variant, ui.Current().Theme().Dark), m)
	if variant == design.ButtonLink {
		b.Style(style.Padding(0, design.TokensOf().Space.Rel.Atomic, 0, 0), style.Cursor(style.CursorPointer))
	}
	return b
}

func applyButtonOpticalPaddingWithMetrics(b ui.Element, m design.TactileButtonMetrics, side buttonIconSide) ui.Element {
	switch side {
	case buttonIconLeading:
		return b.Style(style.Padding(0, m.PaddingX, 0, m.IconPaddingX))
	case buttonIconTrailing:
		return b.Style(style.Padding(0, m.IconPaddingX, 0, m.PaddingX))
	default:
		return b.Style(style.Padding(0, m.PaddingX))
	}
}

func renderTactileTextButtonContent(b ui.Element, m design.TactileButtonMetrics, label string, leadingIcon func() *ui.SVG, labelColor, underlineColor style.Color) {
	b.Group()
	var labelEl ui.Element
	b.Children(func() {
		ui.Row().Style(style.MinWidth(0), style.Align(style.Center), style.Gap(m.ArrowGap)).Children(func() {
			if leadingIcon != nil {
				ui.Box().Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.Padding(0, 0, m.UnderlineOffset, 0), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					design.Icon(leadingIcon).Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.TextColor(labelColor)).Role(ui.RoleNone)
				})
			}
			labelWrap := ui.Box().Style(style.MinWidth(0), style.Padding(0, 0, m.UnderlineOffset, 0))
			labelWrap.Draw(func(p *ui.Painter, r ui.Rect) {
				if underlineColor.A > 0 && r.W > 0 {
					p.Fill(ui.Rect{X: r.X, Y: r.Y + r.H - m.UnderlineThickness, W: r.W, H: m.UnderlineThickness}, underlineColor, 0)
				}
			})
			labelWrap.Children(func() {
				labelEl = ui.Text(label).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.MinWidth(0), style.SingleLine(true))
			})
			arrowAttrs := []style.Attr{
				style.Width(m.ArrowSize), style.Height(m.ArrowSize), style.NoShrink(true),
				style.Margin(0, 0, m.UnderlineOffset, 0), style.Align(style.Center), style.Justify(style.Center),
				style.GroupHover(style.X(m.ArrowNudgeX)),
			}
			if !design.MotionInstant() {
				arrowAttrs = append(arrowAttrs, ui.Animate(&ui.Transition{
					Animation: ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonTransformDuration), Ease: design.MotionEaseOut},
					Pose:      true,
				}))
			}
			ui.Box().Style(arrowAttrs...).Children(func() {
				design.Icon(remixicon.ArrowRight).Style(style.Width(m.ArrowSize), style.Height(m.ArrowSize), style.TextColor(labelColor)).Role(ui.RoleNone)
			})
		})
	})
	if label != "" {
		tooltipOnParentIfTruncated(b, labelEl, label, m.LabelSize, 600)
	}
}

func sizedButton(variant design.ButtonVariant, size design.ControlSize, label string) ui.Element {
	if variant == design.ButtonLink {
		m := design.TactileButtonMetricsFor(size)
		vt := design.TactileButtonTokensFor(variant, ui.Current().Theme().Dark)
		b := styleButtonSize(ui.ButtonBase().Role(ui.RoleButton).Style(style.Cursor(style.CursorPointer)), size).
			Style(style.Padding(0, design.TokensOf().Space.Rel.Atomic, 0, 0))
		if label != "" {
			b.Label(label)
		}
		labelColor, underlineColor, _, _ := applyTactileButtonMaterial(b, vt, m)
		if label != "" {
			renderTactileTextButtonContent(b, m, label, nil, labelColor, underlineColor)
		}
		return b
	}
	b := applyButtonVariantStyle(styleButtonSize(design.Button(label, variant), size), variant, size)
	if label != "" {
		tooltipOnParentIfTruncated(b, b, label, design.TactileButtonMetricsFor(size).LabelSize, 600)
	}
	return b
}

func sizedIconLabelButton(variant design.ButtonVariant, size design.ControlSize, side buttonIconSide, icon func() *ui.SVG, label string) ui.Element {
	m := design.TactileButtonMetricsFor(size)
	dark := ui.Current().Theme().Dark
	if variant == design.ButtonLink {
		b := styleButtonSize(ui.ButtonBase().Role(ui.RoleButton).Style(style.Cursor(style.CursorPointer)), size).
			Style(style.Padding(0, design.TokensOf().Space.Rel.Atomic, 0, 0)).Label(label)
		labelColor, underlineColor, _, _ := applyTactileButtonMaterial(b, design.TactileButtonTokensFor(variant, dark), m)
		renderTactileTextButtonContent(b, m, label, pick(side == buttonIconLeading, icon, nil), labelColor, underlineColor)
		return b
	}
	b := styleButtonSize(design.Button("", variant), size).Label(label)
	fg, _, _, _ := applyTactileButtonMaterial(b, design.TactileButtonTokensFor(variant, dark), m)
	applyButtonOpticalPaddingWithMetrics(b, m, side)
	iconSlot := func() {
		design.Icon(icon).Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
	}
	b.Children(func() {
		hCenter(m.IconGap, func() {
			if side == buttonIconLeading {
				iconSlot()
			}
			ui.Text(label).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.SingleLine(true))
			if side == buttonIconTrailing {
				iconSlot()
			}
		})
	})
	return b
}

func iconLabelButton(variant design.ButtonVariant, side buttonIconSide, icon func() *ui.SVG, label string) ui.Element {
	return sizedIconLabelButton(variant, design.SizeMD, side, icon, label)
}
func leadingIconButton(variant design.ButtonVariant, icon func() *ui.SVG, label string) ui.Element {
	return iconLabelButton(variant, buttonIconLeading, icon, label)
}
func trailingIconButton(variant design.ButtonVariant, label string, icon func() *ui.SVG) ui.Element {
	return iconLabelButton(variant, buttonIconTrailing, icon, label)
}
func button(label string) ui.Element {
	return sizedButton(design.ButtonSecondary, design.SizeMD, label)
}
func primaryButton(label string) ui.Element {
	return sizedButton(design.ButtonPrimary, design.SizeMD, label)
}
func outlineButton(label string) ui.Element {
	return sizedButton(design.ButtonOutline, design.SizeMD, label)
}
func ghostButton(label string) ui.Element {
	return sizedButton(design.ButtonGhost, design.SizeMD, label)
}
func textButton(label string) ui.Element { return sizedButton(design.ButtonLink, design.SizeMD, label) }
func inlineButton(variant design.ButtonVariant, label string) ui.Element {
	return sizedButton(variant, design.SizeSM, label).Style(style.AlignSelf(style.Center))
}
func primaryActionButton(label string, active bool) ui.Element {
	return busyHoldButton(design.ButtonPrimary, label, active)
}
func secondaryActionButton(label string, active bool) ui.Element {
	return busyHoldButton(design.ButtonSecondary, label, active)
}
func dangerButton(label string) ui.Element { return dangerButtonSized(design.SizeMD, label) }

func dangerButtonSized(size design.ControlSize, label string) ui.Element {
	c := ui.Current()
	theme, danger, bp := c.Theme(), design.TokensOf().State.Danger, design.PaletteFor(c.Theme().Dark).Buttons
	b := styleButtonSize(design.Button(label, design.ButtonOutline), size)
	restBg, hovBg, prsBg := theme.Surface.Mix(danger, .10), theme.Surface.Mix(danger, .18), theme.Surface.Mix(danger, .28)
	bdr, fg := danger.Alpha(.7), danger.Mix(theme.Text, .2)
	if bp.DangerBg.A > 0 && !c.Preferences().HighContrast {
		restBg, hovBg, prsBg, bdr, fg = bp.DangerBg, bp.DangerHover, bp.DangerPressed, bp.DangerBorder, bp.DangerFg
	}
	applyTactileButtonMaterial(b, design.TactileLightTintedTokens(restBg, hovBg, prsBg, bdr, bdr, bdr, fg, theme.Dark), design.TactileButtonMetricsFor(size))
	return b
}

func solidDangerButton(label string) ui.Element {
	c := ui.Current()
	t, dark := design.TokensOf(), c.Theme().Dark
	bp := design.PaletteFor(dark).Buttons
	b := styleButtonSize(design.Button(label, design.ButtonPrimary), design.SizeMD)
	bg := firstColor(bp.DangerSolid, t.Color.Danger.Solid)
	applyTactileButtonMaterial(b, design.TactileSolidVariantTokens(bg, firstColor(bp.DangerSolidHover, bg), firstColor(bp.DangerSolidPressed, bg), style.Hex("#ffffff"), dark), design.TactileButtonMetricsFor(design.SizeMD))
	return b
}

func quietDangerButtonTokens(hovMix, prsMix, hovBdrA, prsBdrA float32) design.TactileVariantTokens {
	c := ui.Current()
	theme, danger := c.Theme(), design.TokensOf().State.Danger
	bp, baseSec := design.PaletteFor(theme.Dark).Buttons, design.TactileSecondaryTokens(theme.Dark)
	fg := danger.Mix(theme.Text, .18)
	hovBg, prsBg := theme.Surface.Mix(danger, hovMix), theme.Surface.Mix(danger, prsMix)
	hovBorder, prsBorder := danger.Alpha(hovBdrA), danger.Alpha(prsBdrA)
	if !c.Preferences().HighContrast {
		fg = firstColor(bp.DangerFg, fg)
		if bp.DangerBg.A > 0 {
			hovBg, hovBorder = bp.DangerBg, bp.DangerBorder
		}
		if bp.DangerPressed.A > 0 {
			prsBg, prsBorder = bp.DangerPressed, bp.DangerBorder
		}
	}
	vt := design.TactileLightTintedTokens(baseSec.Rest.FaceTo, hovBg, prsBg, baseSec.Rest.Edge, hovBorder, prsBorder, fg, theme.Dark)
	vt.Rest.FaceFrom, vt.Rest.FaceTo = baseSec.Rest.FaceFrom, baseSec.Rest.FaceTo
	if c.Preferences().HighContrast {
		vt.Rest.Edge, vt.Hover.Edge, vt.Pressed.Edge = danger, danger, danger
	}
	return vt
}

func quietDangerButton(label string) ui.Element {
	b := styleButtonSize(design.Button(label, design.ButtonOutline), design.SizeMD)
	applyTactileButtonMaterial(b, quietDangerButtonTokens(.08, .16, .42, .58), design.TactileButtonMetricsFor(design.SizeMD))
	return b
}

type labeledActionTone int

const (
	labeledActionSecondary labeledActionTone = iota
	labeledActionPrimary
	labeledActionQuietDanger
)

func tactileLabeledButton(tone labeledActionTone, icon func() *ui.SVG, text string) ui.Element {
	c := ui.Current()
	m := design.TactileButtonMetricsFor(design.SizeMD)
	variant, vt := design.ButtonSecondary, design.TactileSecondaryTokens(c.Theme().Dark)
	if tone == labeledActionPrimary {
		variant, vt = design.ButtonPrimary, design.TactilePrimaryTokens(c.Theme().Dark)
	} else if tone == labeledActionQuietDanger {
		variant, vt = design.ButtonOutline, quietDangerButtonTokens(.08, .16, .42, .58)
	}
	b := styleButtonSize(design.Button("", variant), design.SizeMD)
	applyButtonOpticalPaddingWithMetrics(b, m, pick(icon != nil, buttonIconLeading, buttonIconNone))
	fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
	var lblEl ui.Element
	b.Label(text).Children(func() {
		ui.Row().Style(style.MinWidth(0), style.Align(style.Center), style.Gap(m.IconGap)).Children(func() {
			if icon != nil {
				design.Icon(icon).Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
			}
			lblEl = ui.Text(text).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.TextColor(fg), style.MinWidth(0), style.SingleLine(true)).Role(ui.RoleNone)
		})
	})
	tooltipOnParentIfTruncated(b, lblEl, text, m.LabelSize, 600)
	return b
}

func iconButton(icon func() *ui.SVG, label string, st design.IconButtonStyle) ui.Element {
	t := design.TokensOf()
	b := design.IconButton(icon(), "", st).Style(style.Radius(pick(st == design.IconButtonCompact, t.Radius.SM, t.Radius.Control)))
	if st == design.IconButtonCompact {
		b.Style(style.MinWidth(t.Control.XS), style.MinHeight(t.Control.XS))
	}
	if label != "" {
		b.Label(label)
		design.Tooltip(b, label)
	}
	return b
}

// --- Badges ---

type badgeStyle int

const (
	badgeSoft badgeStyle = iota
	badgeOutline
	badgeDot
)

type badgeOptions struct {
	Size        design.ControlSize
	Style       badgeStyle
	Live        bool
	LivePattern dots.PatternName
}

func dotBadgeSlotSize(size design.ControlSize) float32 {
	return pick(size == design.SizeSM, float32(12), float32(14))
}
func dotBadgeChrome(size design.ControlSize) float32 {
	return dotBadgeSlotSize(size) + design.TokensOf().Space.Rel.Atomic
}

func dotBadgeMinWidth(fontSize, extra float32, labels ...string) float32 {
	var maxW float32
	for _, label := range labels {
		if w := tabularSampleWidth(label, fontSize, 400); w > maxW {
			maxW = w
		}
	}
	return maxW + extra
}

func badge(label string, kind design.StateKind, opts badgeOptions) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	scale := design.StateScale(kind)
	fontSize, padY, padX := t.Type.Caption, t.Space.Inset.MicroY, t.Space.Inset.NestedX
	if opts.Size == design.SizeSM {
		fontSize, padX = c.Theme().Rem(.86), t.Space.Inset.MicroX
	}
	if opts.Style == badgeDot {
		slotSize := dotBadgeSlotSize(opts.Size)
		row := ui.Row().Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Label(label)
		var txtEl ui.Element
		row.Children(func() {
			ui.Box().Style(style.Width(slotSize), style.Height(slotSize), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				if opts.Live {
					design.DotLoader(pick(opts.LivePattern != "", opts.LivePattern, dots.PatternOrbit), slotSize, scale.Solid, "")
				} else {
					ds := pick(opts.Size == design.SizeSM, float32(5), float32(6))
					ui.Box().Style(style.Width(ds), style.Height(ds), style.NoShrink(true), style.Radius(t.Radius.Full), style.Background(scale.Solid))
				}
			})
			txtEl = ui.Text(label).Style(style.FontSize(fontSize), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true))
		})
		tooltipOnParentIfTruncated(row, txtEl, label, fontSize, 400)
		return row
	}
	el := ui.Box().Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.AlignSelf(style.Start), style.Align(style.Center), style.Justify(style.Center), style.Padding(padY, padX), style.Radius(t.Radius.Full)).Label(label)
	if opts.Style == badgeOutline || c.Preferences().HighContrast {
		el.Style(style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(scale.Border))
	} else {
		el.Style(style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(style.Transparent))
	}
	var txtEl ui.Element
	el.Children(func() {
		txtEl = ui.Text(label).Style(style.FontSize(fontSize), style.FontFeatures("tnum"), style.TextColor(scale.Fg), style.MinWidth(0), style.SingleLine(true))
	})
	tooltipOnParentIfTruncated(el, txtEl, label, fontSize, 400)
	return el
}

func inlineBadge(label string, kind design.StateKind, opts badgeOptions) ui.Element {
	return badge(label, kind, opts).Style(style.AlignSelf(style.Center))
}
func smBadge(label string, kind design.StateKind, st badgeStyle) ui.Element {
	return inlineBadge(label, kind, badgeOptions{Size: design.SizeSM, Style: st})
}

func statusBadge(label string, color style.Color) ui.Element {
	theme, t := currentTheme(), design.TokensOf()
	bg, fg, bdr := theme.Surface.Mix(color, .12), color.Mix(theme.Text, .3), style.Transparent
	if currentPreferences().HighContrast {
		bg, bdr = style.Palette.Surface, color
	}
	el := ui.Box().Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.AlignSelf(style.Start), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Radius(t.Radius.Full), style.Background(bg), style.BorderWidth(1), style.BorderColor(bdr)).Label(label)
	var txtEl ui.Element
	el.Children(func() {
		txtEl = ui.Text(label).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(fg), style.MinWidth(0), style.SingleLine(true))
	})
	tooltipOnParentIfTruncated(el, txtEl, label, t.Type.Caption, 400)
	return el
}

func adaptiveStatusBadge(label string, kind design.StateKind, opts badgeOptions, compactToDot bool) ui.Element {
	if !compactToDot {
		return inlineBadge(label, kind, opts)
	}
	t, scale := design.TokensOf(), design.StateScale(kind)
	slot := ui.Box().Style(style.Width(18), style.Height(18), style.NoShrink(true), style.Radius(t.Radius.Full), style.Align(style.Center), style.Justify(style.Center)).
		Role(ui.RoleStatus).Label(label).Focusable()
	slot.Children(func() {
		if opts.Live {
			design.DotLoader(pick(opts.LivePattern != "", opts.LivePattern, dots.PatternOrbit), 12, scale.Solid, "")
		} else {
			ui.Box().Style(style.Width(7), style.Height(7), style.NoShrink(true), style.Radius(t.Radius.Full), style.Background(scale.Solid))
		}
	})
	design.Tooltip(slot, label)
	return slot
}

func overflowBadgeChip(hiddenCount int, tooltip string) ui.Element {
	if hiddenCount <= 0 {
		return ui.Element{}
	}
	el := smBadge(fmt.Sprintf("+%d", hiddenCount), design.StateNeutral, badgeSoft)
	if tooltip != "" {
		design.Tooltip(el, tooltip)
	}
	return el
}

func capBadges(badges []func(), maxVisible int, overflowTooltip string) {
	limit := min(len(badges), max(0, maxVisible))
	for i := range limit {
		if badges[i] != nil {
			badges[i]()
		}
	}
	if hidden := len(badges) - limit; hidden > 0 {
		overflowBadgeChip(hidden, overflowTooltip)
	}
}

func capBadgeLabels(labels []string, maxVisible int, kind design.StateKind, st badgeStyle) {
	limit := min(len(labels), max(0, maxVisible))
	for i := range limit {
		smBadge(labels[i], kind, st)
	}
	if hidden := len(labels) - limit; hidden > 0 {
		overflowBadgeChip(hidden, strings.Join(labels[limit:], tr("common.list_separator")))
	}
}

func solidContrastFg(solid style.Color) style.Color {
	lum := 0.2126*float64(solid.R) + 0.7152*float64(solid.G) + 0.0722*float64(solid.B)
	return pick(lum > 152, style.Hex("#111827"), style.Hex("#ffffff"))
}

// --- Unified Notice Banner, Empty State, KPI Strip & Skeletons ---

type bannerSize int

const (
	bannerStandard bannerSize = iota
	bannerCompact
)

type noticeBannerOptions struct {
	Key          string
	Kind         design.StateKind
	Size         bannerSize
	Icon         func() *ui.SVG
	Title        string
	Message      string
	Actions      func()
	Details      func()
	NoTransition bool
}

func defaultStateIcon(kind design.StateKind) func() *ui.SVG {
	switch kind {
	case design.StateSuccess:
		return remixicon.CircleCheck
	case design.StateWarning:
		return remixicon.TriangleAlert
	case design.StateDanger:
		return remixicon.CircleAlert
	default:
		return remixicon.Info
	}
}

func semanticAccentColor(scale design.StateColorScale) style.Color {
	c := ui.Current()
	if c.Preferences().HighContrast {
		return design.TokensOf().Color.FgPrimary
	}
	return pick(c.Theme().Dark, scale.Fg, scale.Solid)
}

func renderNoticeBodyText(opts noticeBannerOptions, compact, quietInfo bool) {
	t := design.TokensOf()
	if opts.Title != "" {
		balancedText(opts.Title).Style(style.FontWeight(600), style.FontSize(pick(compact, t.Type.Caption, t.Type.Body)), style.TextColor(t.Color.FgPrimary))
	}
	if opts.Message != "" {
		size, fg, weight := t.Type.Body, t.Color.FgPrimary, 400
		switch {
		case opts.Title != "" || quietInfo:
			size, fg = t.Type.Caption, t.Color.FgSecondary
		case compact:
			size = t.Type.Caption
		case opts.Details != nil:
			weight = 500
		}
		el := prettyText(opts.Message).Style(style.FontSize(size), style.TextColor(fg)).Role(ui.RoleStatus)
		if weight != 400 {
			el.Style(style.FontWeight(weight))
		}
	}
}

func noticeBanner(opts noticeBannerOptions) {
	if opts.Title == "" && opts.Message == "" && opts.Actions == nil && opts.Details == nil {
		return
	}
	c, t := ui.Current(), design.TokensOf()
	scale := design.StateScale(opts.Kind)
	icon := opts.Icon
	if icon == nil {
		icon = defaultStateIcon(opts.Kind)
	}
	compact, hasDetails, hasKey := opts.Size == bannerCompact, opts.Details != nil, opts.Key != ""
	trans := func(el ui.Element) {
		if !opts.NoTransition {
			el.Style(pick(hasKey, collapseTransition(), sizeHeightTransition()))
		}
	}
	// Quiet inline info/success notice without actions or details.
	if opts.Actions == nil && !hasDetails && opts.Kind != design.StateWarning && opts.Kind != design.StateDanger {
		row := ui.Row().Style(style.Width(style.Fill), style.Align(pick(opts.Title != "", style.Start, style.Center)), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, 0))
		if hasKey {
			row.Key(opts.Key)
		}
		trans(row)
		row.Children(func() {
			if opts.Kind == design.StateSuccess || opts.Icon != nil {
				ui.Box().Style(style.NoShrink(true)).Children(func() {
					design.Icon(icon).Style(style.Width(14), style.Height(14), style.TextColor(semanticAccentColor(scale)))
				})
			} else {
				ui.Box().Style(style.Padding(pick(opts.Title != "", t.Space.Inset.ControlY, float32(0)), 0, 0, 0), style.NoShrink(true)).Children(func() {
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(t.Radius.Full), style.Background(scale.Solid))
				})
			}
			vGrow(t.Space.Rel.Atomic, func() { renderNoticeBodyText(opts, compact, opts.Kind != design.StateSuccess) })
		})
		return
	}
	col := ui.Column().Style(style.Width(style.Fill), style.Gap(pick(hasDetails, t.Space.Rel.Group, t.Space.Rel.Tight)))
	if hasKey {
		col.Key(opts.Key)
	}
	trans(col)
	switch {
	case hasDetails:
		col.Style(style.Padding(t.Card.PaddingY, t.Card.PaddingX), style.Radius(t.Radius.Surface))
		if c.Preferences().HighContrast {
			design.ApplyBorderOverlay(col.Style(style.Background(t.Color.Surface)), 1.5, scale.Solid, t.Radius.Surface)
		} else {
			bdr := pick(opts.Kind == design.StateDanger || opts.Kind == design.StateWarning, scale.Border, t.Color.BorderDefault)
			design.ApplyShadow(col.Style(style.Background(t.Color.Surface), style.BorderWidth(t.Card.Edge), style.BorderColor(bdr)), t.Elevation.XS)
		}
	default:
		padY, padX, rad := t.Space.Inset.NestedX, t.Space.Inset.Surface, t.Radius.Inset
		if compact {
			padY, padX, rad = t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Radius.Control
		}
		col.Style(style.Padding(padY, padX), style.Radius(rad))
		if c.Preferences().HighContrast {
			design.ApplyBorderOverlay(col.Style(style.Background(t.Color.Surface)), 1.5, scale.Solid, rad)
		} else if opts.Kind == design.StateDanger || opts.Kind == design.StateWarning {
			col.Style(style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(scale.Border))
		} else {
			col.Style(style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle))
		}
	}
	boxedIcon := hasDetails || (!compact && opts.Title != "")
	col.Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(pick(!boxedIcon && opts.Title != "" && opts.Actions == nil, style.Start, style.Center)), style.Wrap(true), style.Gap(pick(compact, t.Space.Rel.Tight, t.Space.Rel.Group))).Children(func() {
			if boxedIcon {
				ui.Box().Style(style.Width(28), style.Height(28), style.NoShrink(true), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center), style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(pick(c.Preferences().HighContrast, scale.Solid, style.Transparent))).Children(func() {
					design.Icon(icon).Style(style.Width(15), style.Height(15), style.TextColor(semanticAccentColor(scale))).Role(ui.RoleNone)
				})
			} else {
				ui.Box().Style(style.NoShrink(true)).Children(func() {
					design.Icon(icon).Style(style.Width(15), style.Height(15), style.TextColor(semanticAccentColor(scale))).Role(ui.RoleNone)
				})
			}
			ui.Column().Style(style.Grow(1), style.MinWidth(140), style.Gap(t.Space.Rel.Atomic)).Children(func() { renderNoticeBodyText(opts, compact, false) })
			if opts.Actions != nil {
				ui.Row().Style(style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(opts.Actions)
			}
		})
		if opts.Details != nil {
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group)).Children(opts.Details)
		}
	})
}

func infoBanner(message string) {
	if message != "" {
		noticeBanner(noticeBannerOptions{Kind: design.StateInfo, Message: message})
	}
}
func warningBanner(message string) {
	if message != "" {
		noticeBanner(noticeBannerOptions{Kind: design.StateWarning, Message: message})
	}
}
func compactNotice(kind design.StateKind, message string) {
	noticeBanner(noticeBannerOptions{Kind: kind, Size: bannerCompact, Message: message})
}
func compactNoticeReveal(key string, show bool, gap float32, kind design.StateKind, message string) {
	collapseReveal(key, show, gap, func() {
		noticeBanner(noticeBannerOptions{Key: key + "-notice", Kind: kind, Size: bannerCompact, Message: message, NoTransition: true})
	})
}
func noticeIconBadge(icon func() *ui.SVG, scale design.StateColorScale) {
	t := design.TokensOf()
	ui.Box().Style(style.Width(28), style.Height(28), style.NoShrink(true), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center), style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(pick(currentPreferences().HighContrast, scale.Solid, style.Transparent))).Children(func() {
		design.Icon(icon).Style(style.Width(15), style.Height(15), style.TextColor(semanticAccentColor(scale))).Role(ui.RoleNone)
	})
}

func applyNeutralNoticeStrip(el ui.Element, scale design.StateColorScale, compact bool) ui.Element {
	t := design.TokensOf()
	padY, padX := pick(compact, t.Space.Inset.NestedY, t.Space.Inset.NestedX), pick(compact, t.Space.Inset.NestedX, t.Space.Inset.Surface)
	el.Style(style.Padding(padY, padX), style.Radius(t.Radius.Inset))
	if currentPreferences().HighContrast {
		return design.ApplyBorderOverlay(el.Style(style.Background(t.Color.Surface)), 1.5, scale.Solid, t.Radius.Inset)
	}
	return el.Style(style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle))
}

func stateBannerKeyed(key string, kind design.StateKind, icon func() *ui.SVG, fn func(foreground style.Color)) {
	t, scale := design.TokensOf(), design.StateScale(kind)
	col := ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Radius(t.Radius.Inset), pick(key != "", collapseTransition(), sizeHeightTransition()))
	if key != "" {
		col.Key(key)
	}
	if currentPreferences().HighContrast {
		design.ApplyBorderOverlay(col.Style(style.Background(t.Color.Surface)), 1.5, scale.Solid, t.Radius.Inset)
	} else {
		col.Style(style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle))
	}
	col.Children(func() {
		ui.Row().Style(style.Align(style.Start), style.Gap(t.Space.Rel.Group)).Children(func() {
			ui.Box().Style(style.NoShrink(true)).Children(func() {
				design.Icon(icon).Style(style.Width(15), style.Height(15), style.TextColor(semanticAccentColor(scale)))
			})
			vGrow(t.Space.Rel.Atomic, func() { fn(t.Color.FgPrimary) })
		})
	})
}
func errorView(e *core.ApiError) { errorRecoveryBanner(e, nil) }
func apiErrorSummary(e *core.ApiError) string {
	headline, extraLines := resolveErrorBannerCopy(e)
	return strings.Join(appendNonEmpty(nil, append([]string{headline}, extraLines...)...), " · ")
}

type emptyStateSurface int

const (
	emptySunken emptyStateSurface = iota
	emptyCard
)

type emptyStateOptions struct {
	Icon        func() *ui.SVG
	Title       string
	Description string
	Surface     emptyStateSurface
	Action      func()
}
type emptyGuideOptions = emptyStateOptions

func emptyGuideCard(opts emptyGuideOptions) { emptyState(opts) }

func emptyState(opts emptyStateOptions) {
	t := design.TokensOf()
	col := ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.EmptyPadding, t.Space.Inset.Surface))
	design.ApplyMaterial(col, pick(opts.Surface == emptyCard, design.MaterialCard, design.MaterialSunken))
	col.Children(func() {
		if opts.Icon != nil {
			design.Icon(opts.Icon).Style(style.Width(28), style.Height(28), style.TextColor(t.Color.FgTertiary))
		}
		if opts.Title != "" {
			balancedText(opts.Title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgPrimary))
		}
		if opts.Description != "" {
			prettyText(opts.Description).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		}
		if opts.Action != nil {
			ui.Row().Style(style.Padding(t.Space.Inset.ControlY, 0, 0, 0)).Children(opts.Action)
		}
	})
}

type kpiStripItem struct {
	Icon     func() *ui.SVG
	Label    string
	Value    string
	Unit     string
	Sub      string
	DotKind  design.StateKind
	ShowDot  bool
	BarRatio float64
	ShowBar  bool
	BarKind  design.StateKind
}

func kpiStrip(items []kpiStripItem) {
	if len(items) == 0 {
		return
	}
	t := design.TokensOf()
	host := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
	hostW := containerWidth(host, 0)
	cols := gridColumnsForWidth(hostW, 158, t.Space.Rel.Group, len(items))
	perTileInner := max(float32(110), (hostW-t.Space.Rel.Group*float32(max(0, cols-1)))/float32(cols)-t.Space.Inset.Surface*2-2)
	valSamples := make([]string, 0, len(items)*2)
	for _, it := range items {
		valSamples = append(valSamples, strings.TrimSpace(it.Value+" "+it.Unit))
		if hasDigit(it.Value) || it.Value == "—" {
			valSamples = append(valSamples, strings.TrimSpace("999.9 "+it.Unit))
		}
	}
	metricSize := fitMetricScale(valSamples, t.Type.Metric, 600, perTileInner)
	valRowMinH := max(captionLineHeight(), float32(math.Ceil(float64(t.Type.Metric*1.25))))
	host.Children(func() {
		ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
			for _, item := range items {
				tile := ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Radius(t.Radius.Floating), style.Background(t.Color.Surface), style.BorderWidth(t.Card.Edge), style.BorderColor(t.Color.BorderSubtle))
				if currentPreferences().HighContrast {
					design.ApplyBorderOverlay(tile, 1.5, t.Color.BorderDefault, t.Radius.Floating)
				}
				tile.Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
						if item.Icon != nil {
							design.Icon(item.Icon).Style(style.Width(13), style.Height(13), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
						}
						lbl := ui.Text(item.Label).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true))
						design.TooltipIfTruncated(lbl, item.Label, item.Label, t.Type.Caption, false)
					})
					fullVal := strings.TrimSpace(item.Value + " " + item.Unit)
					valRow := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(valRowMinH), style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Label(fullVal)
					var valEl ui.Element
					valRow.Children(func() {
						if item.ShowDot {
							ui.Box().Style(style.Width(7), style.Height(7), style.Radius(t.Radius.Full), style.NoShrink(true), style.AlignSelf(style.Center), style.Background(design.StateScale(item.DotKind).Solid))
						}
						valEl = ui.Text(item.Value).Style(style.FontWeight(600), style.FontSize(metricSize), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true))
						if item.Unit != "" {
							ui.Text(item.Unit).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.NoShrink(true), style.SingleLine(true))
						}
					})
					design.TooltipIfTruncatedStyled(valEl, item.Value, fullVal, design.TooltipStyleOptions{FontSize: metricSize, FontWeight: 600, AlignStart: true, ShowArrow: true})
					ui.Row().Style(style.Width(style.Fill), style.MinHeight(captionLineHeight()), style.Align(style.Center)).Children(func() {
						if item.ShowBar {
							miniProgressBar(item.BarRatio, pick(item.BarKind != design.StateNeutral, design.StateScale(item.BarKind).Solid, t.Color.Accent), 0)
						} else if item.Sub != "" {
							truncText(item.Sub, t.Type.Caption, 400, t.Color.FgTertiary, true)
						}
					})
				})
			}
		})
	})
}

// --- Progress, Spinners, Pipeline & Skeletons ---

func delayedElapsed(host ui.Element, key string, active bool) (bool, time.Duration) {
	return design.DelayedElapsed(host, key, active)
}
func delayedVisible(host ui.Element, key string, active bool) bool {
	return design.DelayedVisible(host, key, active)
}
func activitySpinner(label string) ui.Element {
	return design.DotLoader(dots.PatternOrbit, 16, design.TokensOf().Color.Active.Solid, label)
}
func pipelineCard(spec design.PipelineCardOptions) {
	if spec.StepBadge == nil && spec.StepCount != "" {
		spec.StepBadge = func() { inlineBadge(spec.StepCount, spec.StepKind, badgeOptions{Size: design.SizeSM}) }
	}
	design.PipelineCard(spec)
}

func progressValue(done int64, total *int64) float64 {
	if total == nil || *total <= 0 || done < 0 || done > *total {
		return -1
	}
	return float64(done) / float64(*total)
}

func progressTotal(total *int64) string {
	if total == nil || *total <= 0 {
		return "—"
	}
	return fmt.Sprint(*total)
}

func progressBar(value float64, label string) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	if math.IsNaN(value) || math.IsInf(value, 0) || value > 1 {
		value = -1
	}
	fillColor := pick(value >= 1, t.Color.Success.Solid, t.Color.Active.Solid)
	sheenColor := fillColor.Mix(style.RGB(255, 255, 255), .24)
	e := ui.Box().Style(style.Height(c.Theme().Space(2)), style.Width(style.Fill)).Role(ui.RoleProgress).Range(0, 1, value).Label(label)
	e.Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		rad := r.H / 2
		p.Fill(r, t.Color.BorderSubtle, rad)
		if r.H >= 5 {
			inner := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: max(0, r.W-2), H: max(0, r.H-2)}
			p.Fill(inner, t.Color.Sunken, inner.H/2)
		}
		x, w := r.X, r.W*float32(value)
		if value < 0 {
			phase := 0.25
			if !p.ReduceMotion() {
				p.RepaintNext()
				phase = float64(p.Now().UnixMilli()%1400) / 1400
			}
			w = r.W * 0.32
			x = r.X + (r.W-w)*float32((1-math.Cos(phase*2*math.Pi))/2)
		} else if value > 0 && value < 1 {
			w = min(r.W, max(r.H, w))
		}
		if w > 0 {
			p.Clip(r, rad, func() {
				fillRect := ui.Rect{X: x, Y: r.Y, W: w, H: r.H}
				p.Fill(fillRect, fillColor, rad)
				if !p.ReduceMotion() && value > 0 && value < 1 && w >= 24 {
					p.RepaintNext()
					phase := float32(p.Now().UnixMilli()%1800) / 1800
					bandW := max(18, w*0.35)
					p.Clip(fillRect, rad, func() {
						p.Fill(ui.Rect{X: x - bandW + (w+bandW*2)*phase, Y: r.Y, W: bandW, H: r.H}, sheenColor, rad)
					})
				}
			})
		}
	})
	return e
}

func miniProgressBar(ratio float64, barColor style.Color, maxW float32) ui.Element {
	t := design.TokensOf()
	clamped := max(0, min(1, ratio))
	box := ui.Box().Style(style.Width(style.Fill), style.Height(4))
	if maxW > 0 {
		box.Style(style.MaxWidth(maxW))
	}
	return box.Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		rad := r.H / 2
		p.Fill(r, t.Color.BorderSubtle, rad)
		if clamped > 0 {
			p.Fill(ui.Rect{X: r.X, Y: r.Y, W: min(r.W, max(r.H, r.W*float32(clamped))), H: r.H}, barColor, rad)
		}
	})
}

func skeletonCard(title string, lines int, label string) {
	t := design.TokensOf()
	minH := float32(lines)*max(float32(20), captionLineHeight()+8) + t.Card.Padding*2 + t.Space.Rel.Group
	if title != "" {
		minH += max(float32(24), t.Type.Section*1.6)
	}
	design.ApplyMaterial(ui.Column().Style(style.MinWidth(0), style.MinHeight(minH), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.Padding)), design.MaterialCard).
		Children(func() {
			if title != "" {
				heading(title, 2)
			}
			design.Skeleton(design.SkeletonOptions{Lines: lines, Label: label})
		})
}

func pageLoadingSkeleton() { pageLoadingSkeletonFor("") }

func pageLoadingSkeletonFor(page string) {
	t := design.TokensOf()
	switch page {
	case "overview":
		skeletonCard("", 2, tr("common.loading.primary_content"))
		sides := func() {
			for i := range 2 {
				ui.Box().Key("ov-skel-" + string(rune('0'+i))).Style(style.Width(style.Fill)).Children(func() {
					skeletonCard("", 2, tr("common.loading.detail_content"))
				})
			}
		}
		ui.Show(func() bool { return estimatedContentWidth() >= 560*fontScaleFactor() }, func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Stretch), style.Gap(t.Space.Rel.Group)).Children(func() {
				ui.Column().Key("ov-skel-primary").Style(style.Grow(3), style.MinWidth(280)).Children(func() { skeletonCard("", 4, tr("common.loading.primary_content")) })
				ui.Column().Key("ov-skel-sides").Style(style.Grow(2), style.MinWidth(240), style.Gap(t.Space.Rel.Tight)).Children(sides)
			})
		}, func() {
			skeletonCard("", 4, tr("common.loading.primary_content"))
			sides()
		})
	case "services":
		ui.Box().Style(style.Width(style.Fill), style.Columns(func() style.TrackList {
			return style.Repeat(gridColumnsForWidth(estimatedContentWidth(), 158, design.TokensOf().Space.Rel.Group, 3), style.Fr(1))
		}), style.Gap(t.Space.Rel.Group)).Children(func() {
			for range 3 {
				skeletonCard("", 2, tr("common.loading.primary_content"))
			}
		})
		skeletonCard("", 4, tr("common.loading.detail_content"))
	case "models":
		cols := modelCardGridColumns(4)
		ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
			for range cols * 2 {
				skeletonCard("", 3, tr("common.loading.primary_content"))
			}
		})
	default:
		skeletonCard("", 4, tr("common.loading.primary_content"))
		skeletonCard("", 5, tr("common.loading.detail_content"))
	}
}

func detailLoadingSkeleton() {
	skeletonCard(tr("common.loading.task_summary_title"), 4, tr("common.loading.task_summary_label"))
	skeletonCard(tr("common.loading.live_progress_title"), 6, tr("common.loading.case_progress_label"))
	skeletonCard(tr("common.loading.resource_chart_title"), 5, tr("common.loading.resource_samples_label"))
}

// --- Shared formatting, clipboard, backend & announcement helpers ---

func (s *viewState) currentClock() time.Time {
	if c := safeCurrentContext(); c != nil {
		return c.Now()
	}
	return time.Now()
}

func (s *viewState) formatTaskElapsed(startedAt string) string {
	started, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(startedAt))
	if err != nil {
		return ""
	}
	return trf("common.elapsed.running", "duration", formatElapsedDurationFor(design.ContextLocale(), max(time.Duration(0), s.currentClock().Sub(started))))
}

func formatElapsedDurationFor(locale string, d time.Duration) string {
	if d < time.Second {
		return l10n.T(locale, "common.duration.under_second")
	}
	secs := int64(d / time.Second)
	if secs < 60 {
		return l10n.Tf(locale, "common.duration.seconds", "seconds", secs)
	}
	mins := secs / 60
	if mins < 60 {
		return l10n.Tf(locale, "common.duration.minutes_seconds", "minutes", mins, "seconds", secs%60)
	}
	return l10n.Tf(locale, "common.duration.hours_minutes", "hours", mins/60, "minutes", mins%60)
}

func (s *viewState) copyToClipboard(text, copiedMsg, failedMsg string, onCopied func()) {
	if strings.TrimSpace(text) == "" {
		return
	}
	ui.Current().WriteClipboardThen(text, func(err error) {
		if err != nil {
			s.enqueueErrorToast(failedMsg)
			return
		}
		if onCopied != nil {
			onCopied()
			s.notify()
		}
		s.enqueueStatusToast(copiedMsg)
	})
}

func (s *viewState) copyToClipboardKeys(text, copiedKey, failedKey string) {
	s.copyToClipboard(text, tr(copiedKey), tr(failedKey), nil)
}

var conflictReasonAliases = map[string]string{
	"run_active":             "common.conflict.run_or_engine_active",
	"engine_active":          "common.conflict.run_or_engine_active",
	"workspace_busy":         "err.workspace_busy",
	"sweep_active":           "sweep.conflict.active",
	"sweep_services_running": "sweep.conflict.services_running",
	"sweep_not_interrupted":  "sweep.conflict.not_interrupted",
}

func conflictReasonLabel(reason string) string { return conflictReasonLabelFor("", reason) }
func conflictReasonLabelFor(locale, reason string) string {
	if key, ok := conflictReasonAliases[reason]; ok {
		return l10n.T(locale, key)
	}
	msg, _ := l10nLookupPrefix(locale, "common.conflict.", reason)
	return msg
}

func taskLabel(t core.RunTask) string { return taskLabelFor("", t) }
func taskLabelFor(locale string, t core.RunTask) string {
	if !terminal(t.State) && t.PreparationStage != "" {
		if msg, ok := l10nLookupPrefix(locale, "common.task.prep.", t.PreparationStage); ok {
			return msg
		}
	}
	if t.Exit != nil {
		switch t.Exit.ExitCode {
		case inferyard.ExitComplete:
			return l10n.T(locale, "common.task.exit.complete")
		case inferyard.ExitBlocked:
			return l10n.T(locale, "common.task.exit.blocked")
		case inferyard.ExitIncomplete:
			return l10n.T(locale, "common.task.exit.incomplete")
		case inferyard.ExitToolError:
			return l10n.T(locale, "common.task.exit.tool_error")
		case inferyard.ExitCancelled:
			return l10n.T(locale, "common.state.cancelled")
		}
	}
	if t.State == "starting" && t.Queued {
		return l10n.T(locale, "common.task.queued")
	}
	return stateLabelFor(locale, t.State)
}

func stateLabel(v string) string { return stateLabelFor("", v) }
func stateLabelFor(locale, v string) string {
	if v == "" {
		return l10n.T(locale, "common.missing")
	}
	if msg, ok := l10nLookupPrefix(locale, "common.state.", v); ok {
		return msg
	}
	return v
}

func (s *viewState) historyRuns() []core.RunSummary {
	capHint := len(s.history.StandaloneRuns) + len(s.history.Batches)*2
	runs, seen := make([]core.RunSummary, 0, capHint), make(map[string]bool, capHint)
	add := func(r core.RunSummary) {
		if !seen[r.Path] {
			seen[r.Path] = true
			runs = append(runs, r)
		}
	}
	for _, b := range s.history.Batches {
		for _, r := range b.Runs {
			add(r)
		}
	}
	for _, r := range s.history.StandaloneRuns {
		add(r)
	}
	return runs
}

func formatRate(v float64) string {
	switch {
	case v >= 1048576:
		return fmt.Sprintf("%.2f MiB/s", v/1048576)
	case v >= 1024:
		return fmt.Sprintf("%.1f KiB/s", v/1024)
	default:
		return fmt.Sprintf("%d B/s", int64(v))
	}
}

func groupedInt(v int64) string {
	s := fmt.Sprintf("%d", v)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	for i := range len(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func displayName(value string) string {
	if value == "" {
		return ""
	}
	return path.Base(strings.ReplaceAll(value, "\\", "/"))
}

func displayValue(value string) string {
	if filepath.IsAbs(value) || strings.HasPrefix(value, "\\\\") || (len(value) > 2 && value[1] == ':' && (value[2] == '\\' || value[2] == '/')) {
		return displayName(value)
	}
	return value
}

func formatBytes(value *int64) string {
	if value == nil {
		return l10n.TR("common.missing")
	}
	switch v := *value; {
	case v >= 1073741824 || v <= -1073741824:
		return fmt.Sprintf("%.2f GiB", float64(v)/1073741824)
	case v >= 1048576 || v <= -1048576:
		return fmt.Sprintf("%.2f MiB", float64(v)/1048576)
	default:
		return fmt.Sprintf("%d B", v)
	}
}

func formatDurationMs(value *float64) string {
	if value == nil {
		return "—"
	}
	if *value < 1000 {
		return fmt.Sprintf("%.0f ms", *value)
	}
	return fmt.Sprintf("%.2f s", *value/1000)
}

func formatTimestamp(raw string) string {
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.Local().Format("2006-01-02 15:04:05")
	}
	return raw
}

func computeBackendStateKind(backend string) design.StateKind {
	switch core.ComputeBackendClass(backend) {
	case "gpu":
		return design.StateInfo
	case "cpu":
		return design.StateWarning
	default:
		return design.StateNeutral
	}
}

func computeBackendBadge(backend string) bool { return computeBackendBadgeWithSize(backend, false) }
func computeBackendBadgeCompact(backend string) bool {
	return computeBackendBadgeWithSize(backend, true)
}

func computeBackendBadgeWithSize(backend string, compact bool) bool {
	c, label := ui.Current(), core.ComputeBackendLabel(backend)
	if label == "" {
		return false
	}
	t, kind := design.TokensOf(), computeBackendStateKind(backend)
	padY, padX := pick(compact, float32(0), t.Space.Inset.MicroY), t.Space.Inset.MicroX
	if svg, _ := resolveBrandBackendIcon(backend); svg == nil {
		b := inlineBadge(label, kind, badgeOptions{Style: badgeSoft, Size: design.SizeSM})
		if compact {
			b.Style(style.Padding(padY, padX))
		}
		return true
	}
	scale, fontSize := design.StateScale(kind), c.Theme().Rem(.86)
	pill := ui.Row().Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.AlignSelf(style.Center), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(padY, padX), style.Radius(t.Radius.Full)).Label(label)
	if c.Preferences().HighContrast {
		pill.Style(style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(scale.Border))
	} else {
		pill.Style(style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(style.Transparent))
	}
	var txtEl ui.Element
	pill.Children(func() {
		renderBrandBackendIcon(backend, 12, scale.Fg)
		txtEl = ui.Text(label).Style(style.FontSize(fontSize), style.FontFeatures("tnum"), style.TextColor(scale.Fg), style.MinWidth(0), style.SingleLine(true))
	})
	tooltipOnParentIfTruncated(pill, txtEl, label, fontSize, 400)
	return true
}

func computeBackendChoiceLabel(name, backend string) string {
	label := core.ComputeBackendLabel(backend)
	if label == "" || strings.HasPrefix(name, "["+label+"]") {
		return name
	}
	return "[" + label + "] " + name
}

func (s *viewState) engineComputeBackend(eng core.EngineAsset) string {
	if !s.remoteView() {
		if b := core.BackendFromEligibility(s.eligibility(eng.Name)); b != "" {
			return b
		}
	}
	if b := core.NormalizeComputeBackend(eng.Backend); b != "" {
		return b
	}
	return core.DetectEngineBackend(core.EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution})
}

func (s *viewState) engineComputeBackendByName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	for _, eng := range s.activeRegistry().Engines {
		if eng.Name == trimmed {
			return s.engineComputeBackend(eng)
		}
	}
	return core.NormalizeComputeBackend(trimmed)
}

func (s *viewState) serviceComputeBackend(state core.EngineState) string {
	var asset *core.EngineAsset
	for i := range s.activeRegistry().Engines {
		eng := &s.activeRegistry().Engines[i]
		if (state.EngineName != "" && eng.Name == state.EngineName) || (state.Executable != "" && cleanMatchPath(eng.Path) == cleanMatchPath(state.Executable)) {
			asset = eng
			break
		}
	}
	var el *core.EngineEligibility
	if !s.remoteView() && asset != nil {
		v := s.eligibility(asset.Name)
		el = &v
	}
	return core.DetectServiceBackend(state, asset, el)
}

func reportSummaryBackends(report core.ReportSummary) []string {
	seen, out := map[string]bool{}, []string(nil)
	for _, run := range report.RunSummaries {
		if b := core.NormalizeComputeBackend(run.Backend); b != "" && !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	return out
}

func (s *viewState) speedTaskBackend(r *speedTask) string {
	if r == nil {
		return ""
	}
	if r.backend != "" {
		return r.backend
	}
	if r.selectionEngine != "" {
		if b := s.engineComputeBackendByName(r.selectionEngine); b != "" {
			return b
		}
	}
	if r.engine != "" {
		return s.engineComputeBackendByName(r.engine)
	}
	return ""
}

func errorAnnouncement(e *core.ApiError) string        { return resolveErrorHeadlineText(e) }
func (s *viewState) submissionFailed(e *core.ApiError) { s.submissionFailedOnPage(s.selected, e) }
func (s *viewState) submissionFailedOnPage(originPage string, e *core.ApiError) {
	s.failure, s.failurePage = e, originPage
	delete(s.announcedErrors, errorAnnouncement(e))
}

func (s *viewState) consumeFeedback() {
	s.flushToasts()
	s.announceChanges()
}

func (s *viewState) announceChanges() {
	c := ui.Current()
	cur := canonicalPageID(s.selected)
	page := pick(cur == "benchmarks" && s.detailID != "", cur+"/"+s.detailID, cur)
	if page != s.announcedPage {
		title := tr("shell.page.run_detail")
		if s.detailID == "" || cur != "benchmarks" {
			switch cur {
			case "settings":
				title = tr("nav.settings")
			case "space":
				title = tr("community.space.title")
			default:
				for _, n := range navigation {
					if n.id == cur {
						title = tr(n.labelKey)
					}
				}
			}
		}
		c.Announce(title)
		s.announcedPage = page
	}
	var errs []string
	add := func(e *core.ApiError) {
		if e != nil {
			errs = append(errs, errorAnnouncement(e))
		}
	}
	if s.showsRefreshFailure() {
		add(s.refreshFailure)
	}
	add(s.failure)
	add(s.envErrorForAnnouncement())
	switch cur {
	case "services":
		add(s.engineState.Error)
	case "overview", "models", "engines":
		if !s.suppressOutdatedCLIError(s.device.LastError) {
			add(s.device.LastError)
		}
		if _, err := parseDeviceSnapshot(s.device.Snapshot); err != nil {
			errs = append(errs, tr("shell.announce.device_snapshot_unreadable"))
		}
		for _, d := range s.downloads {
			add(d.Error)
		}
	case "benchmarks":
		if s.detailID != "" {
			add(s.detailError)
			if s.detail != nil {
				add(s.detail.Task.Error)
			}
		} else {
			add(s.historyError)
			for _, task := range s.tasks {
				add(task.Error)
			}
		}
	case "reports":
		add(s.historyError)
		add(s.reportsError)
	}
	if s.progress != nil && cur == "benchmarks" && s.detailID == "" {
		for _, bundle := range s.progress.Bundles {
			if bundle.BlockedReason != nil && bundle.Phase != "run_incomplete" {
				errs = append(errs, trf("shell.announce.bundle_blocked", "bundle", bundle.Bundle, "reason", human(*bundle.BlockedReason)))
			}
		}
	}
	current := map[string]bool{}
	for _, msg := range errs {
		if msg == "" || current[msg] {
			continue
		}
		current[msg] = true
		if !s.announcedErrors[msg] {
			c.Announce(msg)
		}
	}
	s.announcedErrors = current
}
