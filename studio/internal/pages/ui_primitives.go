package pages

import (
	"cmp"
	_ "embed"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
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

var (
	geistFontOnce sync.Once
	wFill         = style.Width(style.Fill)
	noShrink      = style.NoShrink(true)
	maxFill       = style.MaxWidth(style.Percent(100))
	fillMin0      = style.Of(wFill, style.MinWidth(0))
	growMin0      = style.Of(style.Grow(1), style.MinWidth(0))
	centerXY      = style.Of(style.Align(style.Center), style.Justify(style.Center))
	singleMin0    = style.Of(style.MinWidth(0), style.SingleLine(true))
	tnumSingle    = style.Of(style.FontFeatures("tnum"), style.SingleLine(true))
	singleEnd     = style.Of(noShrink, style.SingleLine(true))
)

func ensureGeistFont() {
	geistFontOnce.Do(func() {
		for _, data := range [4][]byte{geistRegularTTF, geistMediumTTF, geistSemiBoldTTF, geistBoldTTF} {
			_ = ui.RegisterFont(data, geistFontFamily)
		}
	})
}
func studioThemeFor(dark bool) *ui.Theme {
	ensureGeistFont()
	t := design.BasePalette(dark)
	t.Dark, t.Radius, t.Spacing, t.Font, t.TooltipDelay = dark, 8, 4, geistFontFamily, design.LabelOpenDelay
	design.ApplyPalette(t, design.PaletteFor(dark))
	t.FontSize = design.ApplyFontSizeFor(t.FontSize)
	design.ApplyThemePreferences(t)
	return t
}
func studioTheme() *ui.Theme                { return studioThemeFor(ui.Current().Theme().Dark) }
func normalizeThemeMode(mode string) string { return core.NormalizeTheme(mode) }
func resolveStudioTheme(mode string) *ui.Theme {
	m := normalizeThemeMode(mode)
	return pick(m == core.ThemeLight || m == core.ThemeDark, studioThemeFor(m == core.ThemeDark), studioTheme())
}
func resolveCachedStudioTheme(mode string) *ui.Theme {
	next := resolveStudioTheme(mode)
	slot := pageWindowState("pages.resolved_theme", func() *ui.Theme { return nil })
	if slot == nil {
		return next
	}
	if *slot != nil && **slot == *next {
		return *slot
	}
	*slot = next
	return next
}
func syncNativeTheme(mode string) {
	m := normalizeThemeMode(mode)
	mygo.Theme.SetSource(pick(m == core.ThemeLight, mygo.ThemeLight, pick(m == core.ThemeDark, mygo.ThemeDark, mygo.ThemeSystem)))
}
func uiLang() string                   { return design.ContextLocale() }
func tr(key string) string             { return l10n.T(design.ContextLocale(), key) }
func trf(key string, kv ...any) string { return l10n.Tf(design.ContextLocale(), key, kv...) }
func syncNativeLocale(setting string)  { mygo.App.SetLocale(l10n.LocaleForSetting(setting)) }
func syncStartupNativeLocale(setting string) {
	syncStartupNativeLocaleWith(setting, os.Getenv, syncNativeLocale)
}
func syncStartupNativeLocaleWith(setting string, getenv func(string) string, apply func(string)) {
	emitIf((getenv == nil || strings.TrimSpace(getenv("MYGO_LOCALE")) == "") && apply != nil, func() { apply(setting) })
}

func (s *viewState) withNotify(fn func()) func()         { return func() { fn(); s.notify() } }
func (s *viewState) flagClick(dst *bool, v bool) func()  { return func() { *dst = v; s.notify() } }
func notifyClick(fn func()) func()                       { return func() { fn(); notifyActiveView() } }
func lockDo(mu *sync.Mutex, fn func())                   { mu.Lock(); defer mu.Unlock(); fn() }
func styleIf(cond bool, a ...style.Attr) style.Attr      { return pick(cond, style.Of(a...), style.Of()) }
func border1(c style.Color) style.Attr                   { return style.Of(style.BorderWidth(1), style.BorderColor(c)) }
func tipTrunc(e ui.Element, s string, z float32, b bool) { design.TooltipIfTruncated(e, s, s, z, b) }
func emitIf(ok bool, fn func()) {
	if ok {
		fn()
	}
}
func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func firstColor(primary, fallback style.Color) style.Color {
	return pick(primary.A > 0, primary, fallback)
}
func retainSlice[T any](in []T, ok func(T) bool) (out []T) {
	for _, v := range in {
		if ok(v) {
			out = append(out, v)
		}
	}
	return
}
func pageStateOr[T any](key any, init func() T) *T {
	if st := pageWindowState(key, init); st != nil {
		return st
	}
	v := new(T)
	if init != nil {
		*v = init()
	}
	return v
}
func appendNonEmpty(dst []string, items ...string) []string {
	for _, s := range items {
		emitIf(s != "", func() { dst = append(dst, s) })
	}
	return dst
}
func setMap[K comparable, V any](m *map[K]V, k K, v V) {
	if *m == nil {
		*m = map[K]V{}
	}
	(*m)[k] = v
}
func hoverSelStyle(active bool) style.Attr {
	t, tr := design.TokensOf(), design.ButtonTransition(false)
	return pick(active, style.Of(style.Background(t.Color.AccentSelection), tr), style.Of(style.Background(style.Transparent), style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed)), tr))
}
func sidebarRowSurfaceStyle(active bool) style.Attr {
	t, tr := design.TokensOf(), design.ButtonTransition(false)
	if active {
		return style.Of(style.Background(t.Color.Surface), styleIf(currentPreferences().HighContrast, border1(t.Color.Accent)), tr)
	}
	hoverBg := t.Color.Surface.Mix(t.Color.Sunken, 0.55)
	pressedBg := t.Color.Surface.Mix(t.Color.Sunken, 0.3)
	return style.Of(style.Background(style.Transparent), style.Hover(style.Background(hoverBg)), style.Pressed(style.Background(pressedBg)), tr)
}
func svgGlyph(icon func() *ui.SVG, sz float32, fg style.Color) ui.Element {
	return design.Icon(icon).Style(style.Width(sz), style.Height(sz), noShrink, style.TextColor(fg)).Role(ui.RoleNone)
}
func capTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return txtOf(s, design.TokensOf().Type.Caption, fg, a...)
}
func bodyTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return txtOf(s, design.TokensOf().Type.Body, fg, a...)
}
func shellTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return txtOf(s, design.TokensOf().Type.ShellLabel, fg, a...)
}
func containsCJK(str string) bool {
	for _, r := range str {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}
func txtOf(s string, sz float32, fg style.Color, a ...style.Attr) ui.Element {
	return ui.Text(s).Style(append([]style.Attr{style.FontSize(sz), style.TextColor(fg)}, a...)...)
}
func colorDot(sz float32, c style.Color) ui.Element {
	return ui.Box().Style(style.Width(sz), style.Height(sz), noShrink, style.Radius(design.TokensOf().Radius.Full), style.Background(c))
}
func siblingSlot(k string, fn func()) {
	ui.Box().Key(k).Style(noShrink, siblingPositionTransition()).Children(fn)
}
func collapseSlot(k string, fn func()) {
	ui.Box().Key(k).Style(noShrink, collapseTransition()).Children(fn)
}
func boxOf(fn func(), a ...style.Attr) ui.Element { return ui.Box().Style(a...).Children(fn) }
func keyCol(k string, gap float32, fn func(), a ...style.Attr) ui.Element {
	return ui.Column().Key(k).Style(append([]style.Attr{fillMin0, style.Gap(gap)}, a...)...).Children(fn)
}
func keyRow(k string, gap float32, fn func(), a ...style.Attr) ui.Element {
	return ui.Row().Key(k).Style(append([]style.Attr{style.Align(style.Center), style.Gap(gap)}, a...)...).Children(fn)
}
func rowOf(gap float32, fn func(), a ...style.Attr) ui.Element {
	return ui.Row().Style(append([]style.Attr{style.Align(style.Center), style.Gap(gap)}, a...)...).Children(fn)
}
func tipRow(gap float32, fn func(), a ...style.Attr) ui.Element {
	return design.TooltipGroup(ui.Row().Style(append([]style.Attr{style.Align(style.Center), style.Gap(gap)}, a...)...), fn)
}
func insetClipBox(fn func()) {
	design.ApplyMaterial(ui.Box().Style(fillMin0, style.Overflow(style.Clip)), design.MaterialInset).Children(fn)
}
func centeredSlot(w, h float32, fn func()) ui.Element {
	return ui.Box().Style(style.Width(w), style.Height(h), noShrink, centerXY).Children(fn)
}
func iconTileBox(sz, rad float32, bg, bdr style.Color, icon func() *ui.SVG, isz float32, fg style.Color) ui.Element {
	return centeredSlot(sz, sz, func() { svgGlyph(icon, isz, fg) }).Style(style.Radius(rad), style.Background(bg), styleIf(bdr.IsSet(), border1(bdr)))
}
func hcBorderOr(el ui.Element, rad float32, hcColor, bg, bdr style.Color) ui.Element {
	if currentPreferences().HighContrast {
		return design.ApplyBorderOverlay(el.Style(style.Background(design.TokensOf().Color.Surface)), 1.5, hcColor, rad)
	}
	return el.Style(style.Background(bg), border1(bdr))
}
func gridCols(cols int, gap float32, a ...style.Attr) ui.Element {
	return ui.Box().Style(append([]style.Attr{wFill, style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(gap)}, a...)...)
}
func sunkenBar(gap float32, fn func()) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Row().Style(wFill, style.Wrap(true), style.Align(style.Center), style.Gap(gap), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), design.MaterialSunken).Children(fn)
}
func watchDraftSig[T comparable](s *viewState, cur T, onChange func(T)) *ui.Signal[T] {
	sig := ui.NewSignal(cur)
	watchChanges(sig.Get, func(next, _ T) { onChange(next); s.notify() })
	return sig
}
func vStack(gap float32, fn func()) ui.Element {
	return ui.Column().Style(wFill, style.Gap(gap)).Children(fn)
}
func vGrow(gap float32, fn func()) ui.Element {
	return ui.Column().Style(growMin0, style.Gap(gap)).Children(fn)
}
func hRow(gap float32, fn func()) ui.Element        { return rowOf(gap, fn, wFill) }
func hWrap(gap float32, fn func()) ui.Element       { return rowOf(gap, fn, wFill, style.Wrap(true)) }
func hCenter(gap float32, fn func()) ui.Element     { return rowOf(gap, fn) }
func hShrink(gap float32, fn func()) ui.Element     { return rowOf(gap, fn, noShrink) }
func hWrapCenter(gap float32, fn func()) ui.Element { return rowOf(gap, fn, style.Wrap(true)) }
func dialogActionsRow(fn func()) ui.Element {
	return rowOf(design.TokensOf().Space.Rel.Tight, fn, wFill, style.Wrap(true), style.Justify(style.End))
}
func fillRow(gap float32, fn func()) ui.Element { return rowOf(gap, fn, fillMin0) }
func toolbarRow(fn func()) ui.Element           { return hWrap(design.TokensOf().Space.Rel.Tight, fn) }
func staggerColumn(key string, gap float32, fn func(*design.StaggerList)) {
	list, items := ui.Column().Key(key).Style(wFill, style.Gap(gap)), design.BeginStaggerListKeyed(key, gap)
	list.Children(func() { fn(items) })
	items.End()
}
func heading(title string, level int) ui.Element {
	sc := design.TokensOf().Type
	return ui.Text(title).Style(style.FontWeight(style.Bold), style.FontSize(pick(level == 1, sc.PageTitle, pick(level == 2, sc.CardTitle, sc.Section))), style.Balance(true)).Role(ui.RoleHeading).Level(level)
}
func section(title string, fn func()) {
	ui.Column().Style(style.Gap(design.TokensOf().Space.Rel.Group)).Children(func() { heading(title, 3); fn() })
}
func withCardInnerWidth(el ui.Element, padX float32, fn func()) ui.Element {
	innerW := max(float32(200), containerWidth(el, 0)-padX*2-2)
	return el.Children(func() { withContainerWidthHint(innerW, fn) })
}
func card(title string, fn func()) {
	t := design.TokensOf()
	col := design.ApplyMaterial(ui.Column().Style(style.MinWidth(0), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
	innerW := max(float32(200), containerWidth(col, 0)-t.Card.PaddingX*2-2)
	col.Children(func() { heading(title, 2); withContainerWidthHint(innerW, fn) })
}
func cardColumn(gap float32, fn func()) ui.Element {
	t := design.TokensOf()
	return withCardInnerWidth(design.ApplyMaterial(ui.Column().Style(fillMin0, style.Gap(gap), style.Padding(t.Card.Padding)), design.MaterialCard), t.Card.Padding, fn)
}
func compactListRowCard(key string, build func(iconR float32) listRowOptions, extra func(rowR float32)) {
	t := design.TokensOf()
	outer := t.Radius.Surface
	rowR := design.ConcentricRadius(outer, t.Card.Edge)
	iconR := design.ConcentricRadius(outer, t.Space.Inset.NestedY)
	design.ApplyMaterial(ui.Column().Key(key).Style(wFill, style.Overflow(style.Clip)), design.MaterialCard).Children(func() {
		opts := build(iconR)
		opts.Radius, opts.BoldTitle = rowR, true
		listRow(opts)
		emitIf(extra != nil, func() { extra(rowR) })
	})
}
func sunkenColumn(padY, padX, gap float32, fn func()) ui.Element {
	return cardInsetWell(ui.Column().Style(fillMin0, style.Gap(gap), style.Padding(padY, padX))).Children(fn)
}
func cardDivider() ui.Element { return design.Divider() }
func cardVerticalDivider() ui.Element {
	return ui.Box().Style(style.Width(1), style.Height(style.Fill), noShrink, style.Background(design.TokensOf().Color.BorderSubtle))
}
func cardInsetWell(el ui.Element) ui.Element { return design.InsetWell(el) }
func cardSettingRow(title, description string, control func()) {
	t := design.TokensOf()
	hWrap(t.Space.Rel.Section, func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			balancedText(title).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
			emitIf(description != "", func() {
				prettyText(description).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			})
		})
		emitIf(control != nil, func() { hShrink(t.Space.Rel.Tight, control) })
	})
}
func groupedSection(title string, headerRight func(), body func()) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Tight, func() {
		emitIf(title != "" || headerRight != nil, func() {
			hRow(t.Space.Rel.Tight, func() {
				emitIf(title != "", func() {
					tipTrunc(txtOf(title, t.Type.Section, t.Color.FgSecondary, style.FontWeight(600), growMin0, style.SingleLine(true)), title, t.Type.Section, true)
				})
				emitIf(headerRight != nil, headerRight)
			})
		})
		cardColumn(t.Space.Rel.Group, body)
	})
}
func dangerSection(title string, body func()) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Tight, func() {
		emitIf(title != "", func() {
			tipTrunc(txtOf(title, t.Type.Section, t.Color.Danger.Fg, style.FontWeight(600), singleMin0), title, t.Type.Section, true)
		})
		box := ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX),
			style.Radius(t.Radius.Surface), style.Background(t.Color.Surface), style.BorderWidth(t.Card.Edge), style.BorderColor(t.Color.Danger.Border), sizeHeightTransition())
		if currentPreferences().HighContrast {
			design.ApplyBorderOverlay(box, 1.5, t.Color.Danger.Solid, t.Radius.Surface)
		}
		withCardInnerWidth(box, t.Card.PaddingX, body)
	})
}

func fontScaleFactor() float32                        { return design.FontScaleFactor() }
func estimatedContentWidth() float32                  { return design.EstimatedContentWidth() }
func setContentWidthHint(width float32)               { design.SetContentWidthHint(width) }
func withContainerWidthHint(width float32, fn func()) { design.WithContainerWidthHint(width, fn) }
func containerWidth(el ui.Element, fallback float32) float32 {
	return design.ContainerWidth(el, fallback)
}
func compactForWidth(w, threshold float32) bool { return design.CompactForWidth(w, threshold) }
func gridColumnsForWidth(w, minW, gap float32, maxCols int) int {
	return design.GridColumnsForWidth(w, minW, gap, maxCols)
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
	host := ui.Box().Style(fillMin0)
	w := containerWidth(host, 0)
	return host.Children(func() { emitIf(build != nil, func() { withContainerWidthHint(w, func() { build(w) }) }) })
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
		emitIf(sample != "", func() { maxW = max(maxW, cachedMeasureTextWidth(sample, baseSize, weight, true)) })
	}
	return pick(maxW <= availW || maxW <= 0, baseSize, baseSize*max(float32(0.85), availW/max(1, maxW)))
}
func compactTimestamp(full string, fontSize, availW float32) string {
	trimmed := strings.TrimSpace(full)
	if trimmed == "" || ui.Current() == nil || availW <= 0 || cachedMeasureTextWidth(trimmed, fontSize, 0, true) <= availW {
		return trimmed
	}
	if len(trimmed) >= 16 && (trimmed[10] == ' ' || trimmed[10] == 'T') {
		for _, cand := range [3]string{trimmed[:10] + " " + trimmed[11:16], trimmed[5:10] + " " + trimmed[11:16], trimmed[5:10]} {
			if cachedMeasureTextWidth(cand, fontSize, 0, true) <= availW {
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
	emitIf(bound != s, func() { el.Label(s) })
	return el
}
func balancedText(s string) ui.Element { return ui.Text(s).Style(style.Balance(true)) }
func hasDigit(s string) bool           { return strings.IndexFunc(s, unicode.IsDigit) >= 0 }
func captionNum(text string) ui.Element {
	return secondaryCaption(text).Style(style.FontFeatures("tnum"))
}
func mutedNum(text string) ui.Element { return tertiaryCaption(text).Style(style.FontFeatures("tnum")) }
func weightAttr(weight int) style.Attr {
	return pick(weight >= 700, style.FontWeight(style.Bold), styleIf(weight > 0 && weight != 400, style.FontWeight(style.Weight(weight))))
}
func truncTextAttrs(size float32, weight int, color style.Color, tabular bool) []style.Attr {
	return []style.Attr{style.FontSize(size), style.TextColor(color), singleMin0, weightAttr(weight), styleIf(tabular, style.FontFeatures("tnum"))}
}
func truncText(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	el := ui.Text(text).Style(truncTextAttrs(size, weight, color, tabular)...)
	tipTrunc(el, text, size, weight >= 600)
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
	box, natW := ui.Box().Style(growMin0, style.Overflow(style.ClipX)), cachedMeasureTextWidth(text, size, weight, false)
	ui.Effect(func() {
		if boxW := box.Size().Get().Width; boxW > 0 && natW > boxW+1 {
			if g, ok := horizontalFadeMask(false, true, min(float32(0.24), max(float32(0.08), 22/boxW))); ok {
				box.Mask(ui.Mask{Image: g})
				return
			}
		}
		box.Mask()
	})
	boxW := pick(box.LayoutBounds().W > 0, box.LayoutBounds().W, box.Bounds().W)
	var txt ui.Element
	box.Children(func() { txt = txtOf(text, size, fg, style.NoWrap(true), weightAttr(weight)) })
	return txt, boxW > 0 && natW > boxW+1
}
func shapedMultiLineHeight(text string, size, maxW float32) float32 {
	if c := ui.Current(); c != nil && strings.TrimSpace(text) != "" && maxW > 0 {
		if layout := c.ShapeText(bindNoBreakPairs(text), style.FontSize(size), maxW); layout != nil {
			return layout.Height
		}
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
	oneH := singleLineTextHeight(size)
	return maxLines > 0 && oneH > 0 && shapedMultiLineHeight(text, size, maxW) > oneH*float32(maxLines)+2
}

func linearFadeMask(angle float32, canStart, canEnd bool, fadeFrac, endClear, edgeInset, maxFade float32) (ui.LinearGradient, bool) {
	if !canStart && !canEnd {
		return ui.LinearGradient{}, false
	}
	black, clearR, ins := style.RGB(0, 0, 0), max(float32(0), min(float32(0.25), endClear)), max(float32(0), min(float32(0.25), edgeInset))
	sIn, eIn, end, f := pick(canStart, ins, float32(0)), pick(canEnd, ins, float32(0)), 1-clearR, max(float32(0.04), min(maxFade, fadeFrac))
	emitIf(end-sIn-eIn < f*2+0.02, func() { f = max(float32(0.02), (end-sIn-eIn-0.02)/2) })
	stops := make([]ui.GradientStop, 0, 6)
	if canStart {
		stops = append(stops, ui.GradientStop{Color: style.Transparent, At: sIn}, ui.GradientStop{Color: black, At: sIn + f})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 0})
	}
	if canEnd {
		stops = append(stops, ui.GradientStop{Color: black, At: end - eIn - f}, ui.GradientStop{Color: style.Transparent, At: end - eIn})
		emitIf(clearR > 0, func() {
			stops = append(stops, ui.GradientStop{Color: black, At: end}, ui.GradientStop{Color: black, At: 1})
		})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 1})
	}
	return ui.LinearGradient{Angle: angle, Stops: stops}, true
}
func horizontalFadeMask(canLeft, canRight bool, fadeFrac float32) (ui.LinearGradient, bool) {
	return linearFadeMask(90, canLeft, canRight, fadeFrac, 0, 0, 0.18)
}
func horizontalFadeMaskClearRight(canLeft, canRight bool, fadeFrac, rightClearFrac float32) (ui.LinearGradient, bool) {
	return linearFadeMask(90, canLeft, canRight, fadeFrac, rightClearFrac, 0, 0.18)
}
func verticalFadeMask(canTop, canBottom bool, fadeFrac float32) (ui.LinearGradient, bool) {
	return linearFadeMask(180, canTop, canBottom, fadeFrac, 0, 0, 0.16)
}
func drawQuietChevron(left bool, color style.Color) ui.Element {
	return drawQuietChevronDynamic(left, func() style.Color { return color })
}
func drawQuietChevronDynamic(left bool, color func() style.Color) ui.Element {
	return ui.Box().Style(style.Width(12), style.Height(12), noShrink).Draw(func(p *ui.Painter, r ui.Rect) {
		var pt ui.Path
		cx, cy, dx, dy := r.X+r.W/2, r.Y+r.H/2, pick(left, float32(2.2), float32(-2.2)), float32(3.8)
		pt.MoveTo(cx+dx, cy-dy).LineTo(cx-dx, cy).LineTo(cx+dx, cy+dy)
		p.StrokePath(&pt, 1.5, color())
	})
}

type fadeStripOptions struct {
	MaxWidthPercent, ArrowWidth, FadeWidth float32
	ShowArrows                             bool
	Scroll                                 *ui.ScrollState
}
type fadeStripHostRegistry struct{ byHost map[uint64]*ui.ScrollState }

func fadeStripScrollRegistry() *fadeStripHostRegistry {
	return pageWindowState("pages.fade_strip_scrolls", func() fadeStripHostRegistry { return fadeStripHostRegistry{map[uint64]*ui.ScrollState{}} })
}
func horizontalFadeStrip(key string, opts fadeStripOptions, build func()) ui.Element {
	type fadeKey struct{ key string }
	t := design.TokensOf()
	maxW, arrowW, fadeW := pick(opts.MaxWidthPercent > 0, opts.MaxWidthPercent, float32(100)), pick(opts.ArrowWidth > 0, opts.ArrowWidth, float32(20)), pick(opts.FadeWidth > 0, opts.FadeWidth, float32(24))
	host, st := ui.Box().Key("fade-strip-"+key).Style(style.MinWidth(0), style.MaxWidth(style.Percent(maxW))), opts.Scroll
	if st == nil {
		st = *pageStateOr(fadeKey{key}, ui.NewScrollState)
	}
	if reg := fadeStripScrollRegistry(); reg != nil && host.Valid() {
		id := host.ID()
		reg.byHost[id] = st
		ui.OnCleanup(func() { emitIf(reg.byHost[id] == st, func() { delete(reg.byHost, id) }) })
	}
	stepFor := func() float32 {
		return max(float32(96), pick(host.Bounds().W > 0, host.Bounds().W, host.LayoutBounds().W)*0.62)
	}
	renderArrow := func(akey string, left bool, onClick func()) {
		hovered, chev := false, ui.Element{}
		ui.ButtonBase().Key(akey).Style(style.Position(style.Absolute), pick(left, style.Left(0), style.Right(0)), style.Top(0), style.Bottom(0), style.Width(arrowW), centerXY).
			Label(tr(pick(left, "common.scroll_left", "common.scroll_right"))).OnHover(func(in bool) { hovered = in; chev.Repaint() }).OnClick(onClick).Children(func() {
			chev = drawQuietChevronDynamic(left, func() style.Color { return pick(hovered, t.Color.FgPrimary, t.Color.FgSecondary) })
		})
	}
	host.Children(func() {
		sc := ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.MinWidth(0), maxFill).Key("fade-sc-" + key).TrackScroll(st).Scrollbars(false)
		ui.Effect(func() {
			x, maxX, hostW := st.X(), st.MaxX(), host.Size().Get().Width
			fadeFrac, insFrac := pick(hostW > 0, min(0.18, max(0.05, fadeW/max(1, hostW))), float32(0.10)), pick(opts.ShowArrows, pick(hostW > 0, arrowW/max(1, hostW), float32(0.06)), float32(0))
			g, ok := linearFadeMask(90, x > 1, maxX > 1 && x < maxX-1, fadeFrac, 0, insFrac, 0.18)
			pick(ok, func() { sc.Mask(ui.Mask{Image: g}) }, func() { sc.Mask() })()
		})
		sc.Children(build)
		emitIf(opts.ShowArrows, func() {
			ui.Show(func() bool { return st.X() > 1 }, func() {
				renderArrow("fade-left-"+key, true, func() { st.ScrollTo(max(0, ui.Untrack(st.X)-stepFor()), 0, ui.Smooth) })
			})
			ui.Show(func() bool { maxX := st.MaxX(); return maxX > 1 && st.X() < maxX-1 }, func() {
				renderArrow("fade-right-"+key, false, func() { st.ScrollTo(min(ui.Untrack(st.MaxX), ui.Untrack(st.X)+stepFor()), 0, ui.Smooth) })
			})
		})
	})
	return host
}
func verticalFadeScroll(key string, maxH float32, label string, build func()) ui.Element {
	return verticalFadeScrollBleed(key, maxH, label, 0, build)
}
func menuVerticalFadeScroll(key string, maxH float32, label string, build func()) ui.Element {
	return verticalFadeScrollInternal(key, maxH, label, 0, true, build)
}
func verticalFadeScrollBleed(key string, maxH float32, label string, bleed float32, build func()) ui.Element {
	return verticalFadeScrollInternal(key, maxH, label, bleed, false, build)
}
type vfadeKey struct{ key string }

func resetMenuVerticalFadeScroll(key string) { (*pageStateOr(vfadeKey{key}, ui.NewScrollState)).ScrollTo(0, 0) }
func verticalFadeScrollInternal(key string, maxH float32, label string, bleed float32, dynamicGutter bool, build func()) ui.Element {
	bleeding, st := bleed >= scrollbarGutter, *pageStateOr(vfadeKey{key}, ui.NewScrollState)
	host := ui.Column().Key("vfade-host-"+key).Style(style.MinWidth(0), pick(bleeding, style.Of(style.AlignSelf(style.Stretch), style.Margin(0, -bleed, 0, 0)), wFill), styleIf(maxH > 0, style.MaxHeight(maxH)))
	rightPad := pick(bleeding, bleed, scrollbarGutter)
	padAttr := pick(dynamicGutter && !bleeding,
		style.Padding(func() style.Edges { return pick(st.MaxY() > 0.5, style.Pad(0, rightPad, 0, 0), style.Edges{}) }),
		style.Padding(0, rightPad, 0, 0),
	)
	host.Children(func() {
		sv := design.ScrollView(design.ScrollViewOptions{}).Key("vfade-sv-"+key).Style(fillMin0, style.MinHeight(0), padAttr, styleIf(maxH > 0, style.MaxHeight(maxH))).TrackScroll(st).Scrollbars(false)
		emitIf(label != "", func() { sv.Label(label) })
		ui.Effect(func() {
			y, maxY, hostH := st.Y(), st.MaxY(), pick(host.Size().Get().Height > 0, host.Size().Get().Height, maxH)
			if g, ok := verticalFadeMask(y > 1, maxY > 1 && y < maxY-1, pick(hostH > 0, min(0.14, max(0.04, 18/max(1, hostH))), float32(0.08))); ok {
				sv.Mask(ui.Mask{Image: g})
			} else {
				sv.Mask()
			}
		})
		sv.Children(build)
		design.RenderOverlayScrollbars(host, sv, design.OverlayScrollbarOptions{
			Key: "vfade-" + key, Scroll: st, Vertical: true, HitZoneWidth: min(design.ScrollbarHitZoneWidth, rightPad), SurfaceColor: design.TokensOf().Color.Elevated,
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
	reg := fadeStripScrollRegistry()
	if !stripHost.Valid() || !listEl.Valid() || !activeEl.Valid() || reg == nil {
		return
	}
	scrollSt := reg.byHost[stripHost.ID()]
	if scrollSt == nil {
		return
	}
	st := pageWindowState(selScrollKey{scrollSt, key}, func() selScrollState { return selScrollState{last: selected} })
	if st == nil {
		return
	}
	ui.Effect(func() {
		vpW, itemW, _, maxX := stripHost.Size().Get().Width, activeEl.Size().Get().Width, listEl.Size().Get(), scrollSt.MaxX()
		if vpW <= 0 || itemW <= 0 {
			return
		}
		itemB, listB := pick(activeEl.LayoutBounds().W > 0, activeEl.LayoutBounds(), activeEl.Bounds()), pick(listEl.LayoutBounds().W > 0, listEl.LayoutBounds(), listEl.Bounds())
		if itemB.W <= 0 || (!st.initialized && listB.W > vpW+1 && maxX <= 1) {
			return
		}
		if !st.initialized || math.Abs(float64(vpW-st.lastVpW)) > 1 || st.last != selected {
			st.initialized, st.last, st.lastVpW = true, selected, vpW
			if ui.Untrack(scrollSt.MaxX) > 1 {
				if curX, relX := ui.Untrack(scrollSt.X), itemB.X-listB.X; relX < curX+28 || relX+itemB.W > curX+vpW-28 {
					scrollSt.ScrollTo(max(float32(0), min(ui.Untrack(scrollSt.MaxX), relX+itemB.W/2-vpW/2)), 0, pick(design.MotionAnimated(), ui.Smooth, ui.Animation{}))
				}
			}
		}
	})
}

type buttonIconSide int

const (
	buttonIconNone buttonIconSide = iota
	buttonIconLeading
	buttonIconTrailing
)

func applyTactileButtonMaterial(b ui.Element, vt design.TactileVariantTokens, m design.TactileButtonMetrics) (labelColor, underlineColor style.Color, hovered, pressed bool) {
	labelColor, underlineColor, hovered, pressed = design.ApplyTactileButtonMaterial(b, vt, m)
	guardElementPress(b)
	return
}
func styleButtonSize(b ui.Element, size design.ControlSize) ui.Element {
	m := design.TactileButtonMetricsFor(size)
	return b.Style(noShrink, style.MinHeight(m.Height), style.Padding(0, m.PaddingX), style.Radius(m.Radius), maxFill, style.AlignSelf(style.Start), style.FontSize(m.LabelSize), style.FontWeight(600))
}
func applyButtonVariantStyle(b ui.Element, variant design.ButtonVariant, size design.ControlSize) ui.Element {
	applyTactileButtonMaterial(b, design.TactileButtonTokensFor(variant, ui.Current().Theme().Dark), design.TactileButtonMetricsFor(size))
	return b.Style(styleIf(variant == design.ButtonLink, style.Padding(0, design.TokensOf().Space.Rel.Atomic, 0, 0), style.Cursor(style.CursorPointer)))
}
func applyButtonOpticalPaddingWithMetrics(b ui.Element, m design.TactileButtonMetrics, side buttonIconSide) ui.Element {
	return b.Style(pick(side == buttonIconLeading, style.Padding(0, m.PaddingX, 0, m.IconPaddingX), pick(side == buttonIconTrailing, style.Padding(0, m.IconPaddingX, 0, m.PaddingX), style.Padding(0, m.PaddingX))))
}
func buildLinkButton(size design.ControlSize, leadingIcon func() *ui.SVG, label string) ui.Element {
	m, vt := design.TactileButtonMetricsFor(size), design.TactileButtonTokensFor(design.ButtonLink, ui.Current().Theme().Dark)
	b := styleButtonSize(ui.ButtonBase().Role(ui.RoleButton).Style(style.Cursor(style.CursorPointer)), size).Style(style.Padding(0, design.TokensOf().Space.Rel.Atomic, 0, 0))
	emitIf(label != "", func() { b.Label(label) })
	labelColor, underlineColor, _, _ := applyTactileButtonMaterial(b, vt, m)
	if label != "" {
		b.Group()
		var labelEl ui.Element
		b.Children(func() {
			rowOf(m.ArrowGap, func() {
				emitIf(leadingIcon != nil, func() {
					centeredSlot(m.IconSize, m.IconSize, func() { remixicon.IconWithHover(leadingIcon, m.IconSize, labelColor, vt.Hover.Label, b) }).Style(style.Padding(0, 0, m.UnderlineOffset, 0))
				})
				boxOf(func() {
					labelEl = ui.Text(label).Style(style.FontSize(m.LabelSize), style.FontWeight(600), singleMin0)
					emitIf(underlineColor.A > 0, func() {
						ui.Box().Style(
							style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(0), style.Height(m.UnderlineThickness),
							style.Background(underlineColor),
							style.GroupHover(style.Background(vt.UnderlineHover)),
							style.GroupPressed(style.Background(vt.UnderlinePressed)),
							design.ButtonTransition(false),
						).PassThrough(true).Role(ui.RoleNone)
					})
				}, style.MinWidth(0), style.Padding(0, 0, m.UnderlineOffset, 0))
				centeredSlot(m.ArrowSize, m.ArrowSize, func() { svgGlyph(remixicon.ArrowRight, m.ArrowSize, labelColor) }).Style(
					style.Margin(0, 0, m.UnderlineOffset, 0), style.GroupHover(style.X(m.ArrowNudgeX), style.TextColor(vt.Hover.Label)), style.GroupPressed(style.TextColor(vt.Pressed.Label)),
					styleIf(!design.MotionInstant(), ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonTransformDuration), Ease: design.MotionEaseOut}, Colors: true, Pose: true})),
				)
			}, style.MinWidth(0))
		})
		tooltipOnParentIfTruncated(b, labelEl, label, m.LabelSize, 600)
	}
	return b
}
func sizedButton(variant design.ButtonVariant, size design.ControlSize, label string) ui.Element {
	if variant == design.ButtonLink {
		return buildLinkButton(size, nil, label)
	}
	b := applyButtonVariantStyle(styleButtonSize(design.Button(label, variant), size), variant, size)
	emitIf(label != "", func() { tooltipOnParentIfTruncated(b, b, label, design.TactileButtonMetricsFor(size).LabelSize, 600) })
	return b
}
func renderCustomTactileButton(variant design.ButtonVariant, vt design.TactileVariantTokens, size design.ControlSize, side buttonIconSide, icon func() *ui.SVG, label string, truncTip bool) ui.Element {
	m := design.TactileButtonMetricsFor(size)
	b := applyButtonOpticalPaddingWithMetrics(styleButtonSize(design.Button("", variant), size).Label(label), m, side)
	fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
	var lblEl ui.Element
	b.Children(func() {
		rowOf(m.IconGap, func() {
			emitIf(side == buttonIconLeading && icon != nil, func() { remixicon.IconWithHover(icon, m.IconSize, fg, vt.Hover.Label, b) })
			lblEl = ui.Text(label).Style(style.FontSize(m.LabelSize), style.FontWeight(600), singleMin0)
			emitIf(truncTip, func() { lblEl.Role(ui.RoleNone) })
			emitIf(side == buttonIconTrailing && icon != nil, func() { remixicon.IconWithHover(icon, m.IconSize, fg, vt.Hover.Label, b) })
		}, style.MinWidth(0))
	})
	emitIf(truncTip, func() { tooltipOnParentIfTruncated(b, lblEl, label, m.LabelSize, 600) })
	return b
}
func sizedIconLabelButton(variant design.ButtonVariant, size design.ControlSize, side buttonIconSide, icon func() *ui.SVG, label string) ui.Element {
	if variant == design.ButtonLink {
		return buildLinkButton(size, pick(side == buttonIconLeading, icon, nil), label)
	}
	return renderCustomTactileButton(variant, design.TactileButtonTokensFor(variant, ui.Current().Theme().Dark), size, side, icon, label, false)
}
func leadingIconButton(v design.ButtonVariant, icon func() *ui.SVG, label string) ui.Element {
	return sizedIconLabelButton(v, design.SizeMD, buttonIconLeading, icon, label)
}
func trailingIconButton(v design.ButtonVariant, label string, icon func() *ui.SVG) ui.Element {
	return sizedIconLabelButton(v, design.SizeMD, buttonIconTrailing, icon, label)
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
func inlineButton(v design.ButtonVariant, label string) ui.Element {
	return sizedButton(v, design.SizeSM, label).Style(style.AlignSelf(style.Center))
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
	restBg, hovBg, prsBg, bdr, fg := theme.Surface.Mix(danger, .10), theme.Surface.Mix(danger, .18), theme.Surface.Mix(danger, .28), danger.Alpha(.7), danger.Mix(theme.Text, .2)
	if bp.DangerBg.A > 0 && !c.Preferences().HighContrast {
		restBg, hovBg, prsBg, bdr, fg = bp.DangerBg, bp.DangerHover, bp.DangerPressed, bp.DangerBorder, bp.DangerFg
	}
	applyTactileButtonMaterial(b, design.TactileLightTintedTokens(restBg, hovBg, prsBg, bdr, bdr, bdr, fg, theme.Dark), design.TactileButtonMetricsFor(size))
	return b
}
func solidDangerButton(label string) ui.Element {
	t, dark := design.TokensOf(), ui.Current().Theme().Dark
	bp := design.PaletteFor(dark).Buttons
	bg := firstColor(bp.DangerSolid, t.Color.Danger.Solid)
	b := styleButtonSize(design.Button(label, design.ButtonPrimary), design.SizeMD)
	applyTactileButtonMaterial(b, design.TactileSolidVariantTokens(bg, firstColor(bp.DangerSolidHover, bg), firstColor(bp.DangerSolidPressed, bg), style.Hex("#ffffff"), dark), design.TactileButtonMetricsFor(design.SizeMD))
	return b
}
func quietDangerButtonTokens(hovMix, prsMix, hovBdrA, prsBdrA float32) design.TactileVariantTokens {
	c := ui.Current()
	theme, danger, hc := c.Theme(), design.TokensOf().State.Danger, c.Preferences().HighContrast
	bp, baseSec := design.PaletteFor(theme.Dark).Buttons, design.TactileSecondaryTokens(theme.Dark)
	fg, hovBg, prsBg, hovBdr, prsBdr := danger.Mix(theme.Text, .18), theme.Surface.Mix(danger, hovMix), theme.Surface.Mix(danger, prsMix), danger.Alpha(hovBdrA), danger.Alpha(prsBdrA)
	if !hc {
		fg = firstColor(bp.DangerFg, fg)
		emitIf(bp.DangerBg.A > 0, func() { hovBg, hovBdr = bp.DangerBg, bp.DangerBorder })
		emitIf(bp.DangerPressed.A > 0, func() { prsBg, prsBdr = bp.DangerPressed, bp.DangerBorder })
	}
	vt := design.TactileLightTintedTokens(baseSec.Rest.FaceTo, hovBg, prsBg, baseSec.Rest.Edge, hovBdr, prsBdr, fg, theme.Dark)
	vt.Rest.FaceFrom, vt.Rest.FaceTo = baseSec.Rest.FaceFrom, baseSec.Rest.FaceTo
	emitIf(hc, func() { vt.Rest.Edge, vt.Hover.Edge, vt.Pressed.Edge = danger, danger, danger })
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
	dark := ui.Current().Theme().Dark
	variant, vt := design.ButtonSecondary, design.TactileSecondaryTokens(dark)
	if tone == labeledActionPrimary {
		variant, vt = design.ButtonPrimary, design.TactilePrimaryTokens(dark)
	} else if tone == labeledActionQuietDanger {
		variant, vt = design.ButtonOutline, quietDangerButtonTokens(.08, .16, .42, .58)
	}
	return renderCustomTactileButton(variant, vt, design.SizeMD, pick(icon != nil, buttonIconLeading, buttonIconNone), icon, text, true)
}
func iconButton(icon func() *ui.SVG, label string, st design.IconButtonStyle) ui.Element {
	t := design.TokensOf()
	b := design.IconButton(icon(), "", st).Style(style.Radius(pick(st == design.IconButtonCompact, t.Radius.SM, t.Radius.Control)), styleIf(st == design.IconButtonCompact, style.MinWidth(t.Control.XS), style.MinHeight(t.Control.XS)))
	emitIf(label != "", func() { b.Label(label); design.Tooltip(b, label) })
	return b
}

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
func dotBadgeMinWidth(fontSize, extra float32, labels ...string) (maxW float32) {
	for _, label := range labels {
		maxW = max(maxW, tabularSampleWidth(label, fontSize, 400))
	}
	return maxW + extra
}
func pillTextBadge(label string, fontSize, padY, padX float32, bg, bdr, fg style.Color, leading func()) ui.Element {
	t, txtEl := design.TokensOf(), ui.Element{}
	el := rowOf(0, func() {
		emitIf(leading != nil, leading)
		txtEl = txtOf(label, fontSize, fg, style.FontWeight(500), tnumSingle, style.MinWidth(0))
	}, noShrink, maxFill, style.MinWidth(0), style.AlignSelf(style.Start), centerXY,
		styleIf(leading != nil, style.Gap(t.Space.Rel.Atomic)), style.Padding(padY, padX), style.Radius(t.Radius.XS), style.Background(bg), border1(bdr)).Label(label)
	tooltipOnParentIfTruncated(el, txtEl, label, fontSize, 500)
	return el
}
func badge(label string, kind design.StateKind, opts badgeOptions) ui.Element {
	c, t, scale := ui.Current(), design.TokensOf(), design.StateScale(kind)
	fontSize, padY, padX := pick(opts.Size == design.SizeSM, c.Theme().Rem(.86), t.Type.Caption), max(float32(1), t.Space.Inset.MicroY/2), pick(opts.Size == design.SizeSM, t.Space.Inset.MicroX, t.Space.Inset.ControlCompact)
	if opts.Style == badgeDot {
		pat := pick(opts.LivePattern != "", opts.LivePattern, dots.PatternOrbit)
		slotSize, txtEl := pick(opts.Live && pat == dots.PatternRadar, max(dotBadgeSlotSize(opts.Size), float32(14)), dotBadgeSlotSize(opts.Size)), ui.Element{}
		txtFg := pick(kind == design.StateNeutral, t.Color.FgSecondary, scale.Fg)
		row := rowOf(t.Space.Rel.Atomic, func() {
			centeredSlot(slotSize, slotSize, func() {
				if opts.Live {
					design.DotLoader(pat, slotSize, scale.Solid, "")
				} else {
					colorDot(pick(opts.Size == design.SizeSM, float32(5), float32(6)), scale.Solid)
				}
			})
			txtEl = txtOf(label, fontSize, txtFg, style.FontWeight(pick(kind == design.StateNeutral, 500, 600)), tnumSingle, style.MinWidth(0))
		}, noShrink, maxFill, style.MinWidth(0)).Label(label)
		tooltipOnParentIfTruncated(row, txtEl, label, fontSize, 600)
		return row
	}
	outlined := opts.Style == badgeOutline || c.Preferences().HighContrast
	bdrCol := pick(c.Preferences().HighContrast, scale.Border, pick(outlined, t.Color.BorderDefault, pick(kind == design.StateNeutral, t.Color.BorderSubtle, scale.Border.Alpha(.65))))
	return pillTextBadge(label, fontSize, padY, padX, pick(outlined, t.Color.Surface, scale.SubtleBg), bdrCol, scale.Fg, nil)
}
func inlineBadge(label string, kind design.StateKind, opts badgeOptions) ui.Element {
	return badge(label, kind, opts).Style(style.AlignSelf(style.Center))
}
func smBadge(label string, kind design.StateKind, st badgeStyle) ui.Element {
	return inlineBadge(label, kind, badgeOptions{Size: design.SizeSM, Style: st})
}
func statusBadge(label string, color style.Color) ui.Element {
	theme, t, hc := currentTheme(), design.TokensOf(), currentPreferences().HighContrast
	return pillTextBadge(label, t.Type.Caption, t.Space.Inset.MicroY, t.Space.Inset.ControlCompact, pick(hc, style.Palette.Surface, theme.Surface.Mix(color, .12)), pick(hc, color, color.Alpha(.28)), color.Mix(theme.Text, .3), nil)
}
func adaptiveStatusBadge(label string, kind design.StateKind, opts badgeOptions, compactToDot bool) ui.Element {
	if !compactToDot {
		return inlineBadge(label, kind, opts)
	}
	t, scale := design.TokensOf(), design.StateScale(kind)
	slot := centeredSlot(18, 18, func() {
		if opts.Live {
			pat := pick(opts.LivePattern != "", opts.LivePattern, dots.PatternOrbit)
			design.DotLoader(pat, pick(pat == dots.PatternRadar, float32(14), float32(12)), scale.Solid, "")
		} else {
			colorDot(7, scale.Solid)
		}
	}).Style(style.Radius(t.Radius.Full)).Role(ui.RoleStatus).Label(label).Focusable()
	design.Tooltip(slot, label)
	return slot
}
func overflowBadgeChip(hiddenCount int, tooltip string) ui.Element {
	if hiddenCount <= 0 {
		return ui.Element{}
	}
	el := smBadge(fmt.Sprintf("+%d", hiddenCount), design.StateNeutral, badgeSoft)
	emitIf(tooltip != "", func() { design.Tooltip(el, tooltip) })
	return el
}
func capBadges(badges []func(), maxVisible int, overflowTooltip string) {
	for i := range min(len(badges), max(0, maxVisible)) {
		emitIf(badges[i] != nil, badges[i])
	}
	emitIf(len(badges) > max(0, maxVisible), func() { overflowBadgeChip(len(badges)-max(0, maxVisible), overflowTooltip) })
}
func solidContrastFg(solid style.Color) style.Color {
	return pick(0.2126*float64(solid.R)+0.7152*float64(solid.G)+0.0722*float64(solid.B) > 152, style.Hex("#111827"), style.Hex("#ffffff"))
}

type bannerSize int

const (
	_ bannerSize = iota
	bannerCompact
)

type noticeBannerOptions struct {
	Key, Title, Message string
	Kind                design.StateKind
	Size                bannerSize
	Icon                func() *ui.SVG
	Actions, Details    func()
	NoTransition        bool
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
	return pick(c.Preferences().HighContrast, design.TokensOf().Color.FgPrimary, pick(c.Theme().Dark, scale.Fg, scale.Solid))
}
func renderNoticeBodyText(opts noticeBannerOptions, compact, quietInfo bool) {
	t := design.TokensOf()
	emitIf(opts.Title != "", func() {
		balancedText(opts.Title).Style(style.FontWeight(600), style.FontSize(pick(compact, t.Type.Caption, t.Type.Body)), style.TextColor(t.Color.FgPrimary))
	})
	emitIf(opts.Message != "", func() {
		size, fg, weight := t.Type.Body, t.Color.FgPrimary, 400
		switch {
		case opts.Title != "" || quietInfo:
			size, fg = t.Type.Caption, t.Color.FgSecondary
		case compact:
			size = t.Type.Caption
		case opts.Details != nil:
			weight = 500
		}
		prettyText(opts.Message).Style(style.FontSize(size), style.TextColor(fg), weightAttr(weight)).Role(ui.RoleStatus)
	})
}
func noticeBanner(opts noticeBannerOptions) {
	if opts.Title == "" && opts.Message == "" && opts.Actions == nil && opts.Details == nil {
		return
	}
	c, t, scale := ui.Current(), design.TokensOf(), design.StateScale(opts.Kind)
	icon := opts.Icon
	if icon == nil {
		icon = defaultStateIcon(opts.Kind)
	}
	compact, hasDetails, hasKey := opts.Size == bannerCompact, opts.Details != nil, opts.Key != ""
	transAttr := styleIf(!opts.NoTransition, pick(hasKey, collapseTransition(), sizeHeightTransition()))
	if opts.Actions == nil && !hasDetails && opts.Kind != design.StateWarning && opts.Kind != design.StateDanger {
		row := ui.Row().Style(wFill, style.Align(pick(opts.Title != "", style.Start, style.Center)), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, 0), transAttr)
		emitIf(hasKey, func() { row.Key(opts.Key) })
		row.Children(func() {
			if opts.Kind == design.StateSuccess || opts.Icon != nil {
				boxOf(func() { svgGlyph(icon, 14, semanticAccentColor(scale)) }, noShrink)
			}
			vGrow(t.Space.Rel.Atomic, func() { renderNoticeBodyText(opts, compact, opts.Kind != design.StateSuccess) })
		})
		return
	}
	col := ui.Column().Style(wFill, style.Gap(pick(hasDetails, t.Space.Rel.Group, t.Space.Rel.Tight)), transAttr)
	emitIf(hasKey, func() { col.Key(opts.Key) })
	isAlert := opts.Kind == design.StateDanger || opts.Kind == design.StateWarning
	if hasDetails {
		col.Style(style.Padding(t.Card.PaddingY, t.Card.PaddingX), style.Radius(t.Radius.Surface))
		if c.Preferences().HighContrast {
			design.ApplyBorderOverlay(col.Style(style.Background(t.Color.Surface)), 1.5, scale.Solid, t.Radius.Surface)
		} else {
			col.Style(style.Background(t.Color.Surface), style.BorderWidth(t.Card.Edge), style.BorderColor(pick(opts.Kind == design.StateDanger, scale.Border, t.Color.BorderSubtle)))
		}
	} else {
		padY, padX, rad := pick(compact, t.Space.Inset.NestedY, t.Space.Inset.NestedX), pick(compact, t.Space.Inset.NestedX, t.Space.Inset.Surface), pick(compact, t.Radius.Control, t.Radius.Inset)
		hcBorderOr(col.Style(style.Padding(padY, padX), style.Radius(rad)), rad, scale.Solid, pick(isAlert, scale.SubtleBg, t.Color.Sunken), pick(opts.Kind == design.StateDanger, scale.Border, style.Transparent))
	}
	boxedIcon := hasDetails || (!compact && opts.Title != "")
	col.Children(func() {
		ui.Row().Style(wFill, style.Align(pick(!boxedIcon && opts.Title != "" && opts.Actions == nil, style.Start, style.Center)), style.Wrap(true), style.Gap(pick(compact, t.Space.Rel.Tight, t.Space.Rel.Group))).Children(func() {
			if boxedIcon {
				noticeIconBadge(icon, scale)
			} else {
				boxOf(func() { svgGlyph(icon, 15, semanticAccentColor(scale)) }, noShrink)
			}
			ui.Column().Style(style.Grow(1), style.MinWidth(140), style.Gap(t.Space.Rel.Atomic)).Children(func() { renderNoticeBodyText(opts, compact, false) })
			emitIf(opts.Actions != nil, func() { hWrapCenter(t.Space.Rel.Tight, opts.Actions).Style(maxFill) })
		})
		emitIf(hasDetails, func() { ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Group)).Children(opts.Details) })
	})
}
func infoBanner(msg string) {
	emitIf(msg != "", func() { noticeBanner(noticeBannerOptions{Kind: design.StateInfo, Message: msg}) })
}
func warningBanner(msg string) {
	emitIf(msg != "", func() { noticeBanner(noticeBannerOptions{Kind: design.StateWarning, Message: msg}) })
}
func compactNotice(kind design.StateKind, msg string) {
	noticeBanner(noticeBannerOptions{Kind: kind, Size: bannerCompact, Message: msg})
}
func compactNoticeReveal(key string, show bool, gap float32, kind design.StateKind, msg string) {
	collapseReveal(key, show, gap, func() {
		noticeBanner(noticeBannerOptions{Key: key + "-notice", Kind: kind, Size: bannerCompact, Message: msg, NoTransition: true})
	})
}
func noticeIconBadge(icon func() *ui.SVG, scale design.StateColorScale) {
	boxOf(func() { svgGlyph(icon, 16, semanticAccentColor(scale)) }, noShrink)
}
func applyNeutralNoticeStrip(el ui.Element, scale design.StateColorScale, compact bool) ui.Element {
	t := design.TokensOf()
	return hcBorderOr(el.Style(style.Padding(pick(compact, t.Space.Inset.NestedY, t.Space.Inset.NestedX), pick(compact, t.Space.Inset.NestedX, t.Space.Inset.Surface)), style.Radius(t.Radius.Inset)), t.Radius.Inset, scale.Solid, t.Color.Sunken, style.Transparent)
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
	Icon               func() *ui.SVG
	Title, Description string
	Surface            emptyStateSurface
	Action             func()
}
type emptyGuideOptions = emptyStateOptions

func emptyGuideCard(opts emptyGuideOptions) { emptyState(opts) }
func emptyState(opts emptyStateOptions) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Column().Style(wFill, centerXY, style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.EmptyPadding, t.Space.Inset.Surface)), pick(opts.Surface == emptyCard, design.MaterialCard, design.MaterialSunken)).Children(func() {
		emitIf(opts.Icon != nil, func() { svgGlyph(opts.Icon, 28, t.Color.FgTertiary) })
		emitIf(opts.Title != "", func() {
			balancedText(opts.Title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgPrimary))
		})
		emitIf(opts.Description != "", func() {
			prettyText(opts.Description).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		})
		emitIf(opts.Action != nil, func() { ui.Row().Style(style.Padding(t.Space.Inset.ControlY, 0, 0, 0)).Children(opts.Action) })
	})
}

type kpiStripItem struct {
	Icon                    func() *ui.SVG
	Label, Value, Unit, Sub string
	DotKind, BarKind        design.StateKind
	ShowDot, ShowBar        bool
	BarRatio                float64
}

func kpiStrip(items []kpiStripItem) {
	if len(items) == 0 {
		return
	}
	t, host := design.TokensOf(), ui.Box().Style(fillMin0)
	hostW := containerWidth(host, 0)
	cols := gridColumnsForWidth(hostW, 158, t.Space.Rel.Group, len(items))
	perTileInner := max(float32(110), (hostW-t.Space.Rel.Group*float32(max(0, cols-1)))/float32(cols)-t.Space.Inset.Surface*2-2)
	valSamples := make([]string, 0, len(items)*2)
	for _, it := range items {
		valSamples = append(valSamples, strings.TrimSpace(it.Value+" "+it.Unit))
		emitIf(hasDigit(it.Value) || it.Value == "—", func() { valSamples = append(valSamples, strings.TrimSpace("999.9 "+it.Unit)) })
	}
	metricSize, valRowMinH := fitMetricScale(valSamples, t.Type.Metric, 600, perTileInner), max(captionLineHeight(), float32(math.Ceil(float64(t.Type.Metric*1.25))))
	host.Children(func() {
		gridCols(cols, t.Space.Rel.Group).Children(func() {
			for _, item := range items {
				tile := design.ApplyMaterial(ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)), design.MaterialCard)
				emitIf(currentPreferences().HighContrast, func() { design.ApplyBorderOverlay(tile, 1.5, t.Color.BorderDefault, t.Radius.Surface) })
				tile.Children(func() {
					hRow(t.Space.Rel.Atomic, func() {
						tipTrunc(capTxt(item.Label, t.Color.FgSecondary, singleMin0), item.Label, t.Type.Caption, false)
					})
					fullVal, valEl := strings.TrimSpace(item.Value+" "+item.Unit), ui.Element{}
					ui.Row().Style(fillMin0, style.MinHeight(valRowMinH), style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Label(fullVal).Children(func() {
						valEl = txtOf(item.Value, metricSize, t.Color.FgPrimary, style.FontWeight(600), tnumSingle, style.MinWidth(0))
						emitIf(item.Unit != "", func() { capTxt(item.Unit, t.Color.FgTertiary, tnumSingle, noShrink) })
					})
					design.TooltipIfTruncatedStyled(valEl, item.Value, fullVal, design.TooltipStyleOptions{FontSize: metricSize, FontWeight: 600, AlignStart: true, ShowArrow: true})
					rowOf(0, func() {
						if item.ShowBar {
							miniProgressBar(item.BarRatio, pick(item.BarKind != design.StateNeutral, design.StateScale(item.BarKind).Solid, t.Color.Accent), 0)
						} else if item.Sub != "" {
							truncText(item.Sub, t.Type.Caption, 400, t.Color.FgTertiary, true)
						}
					}, wFill, style.MinHeight(captionLineHeight()))
				})
			}
		})
	})
}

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
	emitIf(math.IsNaN(value) || math.IsInf(value, 0) || value > 1, func() { value = -1 })
	fillColor := pick(value >= 1, t.Color.Success.Solid, t.Color.Active.Solid)
	sheenColor := fillColor.Mix(style.RGB(255, 255, 255), .24)
	return ui.Box().Style(style.Height(c.Theme().Space(2)), wFill).Role(ui.RoleProgress).Range(0, 1, value).Label(label).Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		rad := min(float32(2), r.H/2)
		p.Fill(r, t.Color.BorderSubtle, rad)
		if r.H >= 5 {
			inner := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: max(0, r.W-2), H: max(0, r.H-2)}
			p.Fill(inner, t.Color.Sunken, min(float32(1.5), inner.H/2))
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
					phase, bandW := float32(p.Now().UnixMilli()%1800)/1800, max(18, w*0.35)
					p.Clip(fillRect, rad, func() { p.Fill(ui.Rect{X: x - bandW + (w+bandW*2)*phase, Y: r.Y, W: bandW, H: r.H}, sheenColor, rad) })
				}
			})
		}
	})
}
func miniProgressBar(ratio float64, barColor style.Color, maxW float32) ui.Element {
	t, clamped := design.TokensOf(), max(0, min(1, ratio))
	return ui.Box().Style(wFill, style.Height(4), styleIf(maxW > 0, style.MaxWidth(maxW))).Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W > 0 && r.H > 0 {
			rad := min(float32(2), r.H/2)
			p.Fill(r, t.Color.BorderSubtle, rad)
			if clamped > 0 {
				p.Fill(ui.Rect{X: r.X, Y: r.Y, W: min(r.W, max(r.H, r.W*float32(clamped))), H: r.H}, barColor, rad)
			}
		}
	})
}
func skeletonCard(title string, lines int, label string) {
	t := design.TokensOf()
	minH := float32(lines)*max(float32(20), captionLineHeight()+8) + t.Card.Padding*2 + t.Space.Rel.Group + pick(title != "", max(float32(24), t.Type.Section*1.6), float32(0))
	design.ApplyMaterial(ui.Column().Style(style.MinWidth(0), style.MinHeight(minH), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.Padding)), design.MaterialCard).Children(func() {
		emitIf(title != "", func() { heading(title, 2) })
		design.Skeleton(design.SkeletonOptions{Lines: lines, Label: label})
	})
}
func pageLoadingSkeleton() { pageLoadingSkeletonFor("") }
func pageLoadingSkeletonFor(page string) {
	t, prim, det := design.TokensOf(), tr("common.loading.primary_content"), tr("common.loading.detail_content")
	switch page {
	case "overview":
		skeletonCard("", 2, prim)
		sides := func() {
			for i := range 2 {
				boxOf(func() { skeletonCard("", 2, det) }, wFill).Key("ov-skel-" + string(rune('0'+i)))
			}
		}
		ui.Show(func() bool { return estimatedContentWidth() >= 560*fontScaleFactor() }, func() {
			ui.Row().Style(fillMin0, style.Align(style.Stretch), style.Gap(t.Space.Rel.Group)).Children(func() {
				ui.Column().Key("ov-skel-primary").Style(style.Grow(3), style.MinWidth(280)).Children(func() { skeletonCard("", 4, prim) })
				ui.Column().Key("ov-skel-sides").Style(style.Grow(2), style.MinWidth(240), style.Gap(t.Space.Rel.Tight)).Children(sides)
			})
		}, func() { skeletonCard("", 4, prim); sides() })
	case "services":
		boxOf(func() {
			for range 3 {
				skeletonCard("", 2, prim)
			}
		}, wFill, style.Columns(func() style.TrackList {
			return style.Repeat(gridColumnsForWidth(estimatedContentWidth(), 158, design.TokensOf().Space.Rel.Group, 3), style.Fr(1))
		}), style.Gap(t.Space.Rel.Group))
		skeletonCard("", 4, det)
	case "models":
		cols := modelCardGridColumns(4)
		gridCols(cols, t.Space.Rel.Group).Children(func() {
			for range cols * 2 {
				skeletonCard("", 3, prim)
			}
		})
	default:
		skeletonCard("", 4, prim)
		skeletonCard("", 5, det)
	}
}
func detailLoadingSkeleton() {
	skeletonCard(tr("common.loading.task_summary_title"), 4, tr("common.loading.task_summary_label"))
	skeletonCard(tr("common.loading.live_progress_title"), 6, tr("common.loading.case_progress_label"))
	skeletonCard(tr("common.loading.resource_chart_title"), 5, tr("common.loading.resource_samples_label"))
}

func (s *viewState) currentClock() time.Time {
	if c := safeCurrentContext(); c != nil {
		return c.Now()
	}
	return time.Now()
}
func formatElapsedDurationFor(locale string, d time.Duration) string {
	if d < time.Second {
		return l10n.T(locale, "common.duration.under_second")
	}
	secs := int64(d / time.Second)
	if secs < 60 {
		return l10n.Tf(locale, "common.duration.seconds", "seconds", secs)
	}
	if mins := secs / 60; mins < 60 {
		return l10n.Tf(locale, "common.duration.minutes_seconds", "minutes", mins, "seconds", secs%60)
	} else {
		return l10n.Tf(locale, "common.duration.hours_minutes", "hours", mins/60, "minutes", mins%60)
	}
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
		emitIf(onCopied != nil, func() { onCopied(); s.notify() })
		s.enqueueStatusToast(copiedMsg)
	})
}
func (s *viewState) copyToClipboardKeys(text, copiedKey, failedKey string) {
	s.copyToClipboard(text, tr(copiedKey), tr(failedKey), nil)
}

var (
	conflictReasonAliases = map[string]string{
		"run_active": "common.conflict.run_or_engine_active", "engine_active": "common.conflict.run_or_engine_active",
		"workspace_busy": "err.workspace_busy", "sweep_active": "sweep.conflict.active",
		"sweep_services_running": "sweep.conflict.services_running", "sweep_not_interrupted": "sweep.conflict.not_interrupted",
	}
	exitCodeKeys = map[int]string{
		inferyard.ExitComplete: "common.task.exit.complete", inferyard.ExitBlocked: "common.task.exit.blocked",
		inferyard.ExitIncomplete: "common.task.exit.incomplete", inferyard.ExitToolError: "common.task.exit.tool_error",
		inferyard.ExitCancelled: "common.state.cancelled",
	}
)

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
		if key, ok := exitCodeKeys[int(t.Exit.ExitCode)]; ok {
			return l10n.T(locale, key)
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
	add := func(r core.RunSummary) { emitIf(!seen[r.Path], func() { seen[r.Path], runs = true, append(runs, r) }) }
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
	return pick(v >= 1048576, fmt.Sprintf("%.2f MiB/s", v/1048576), pick(v >= 1024, fmt.Sprintf("%.1f KiB/s", v/1024), fmt.Sprintf("%d B/s", int64(v))))
}
func groupedInt(v int64) string {
	s := fmt.Sprintf("%d", v)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	for i := range len(s) {
		emitIf(i > 0 && (len(s)-i)%3 == 0, func() { b.WriteByte(',') })
		b.WriteByte(s[i])
	}
	return b.String()
}
func displayName(value string) string {
	return pick(value == "", "", path.Base(strings.ReplaceAll(value, "\\", "/")))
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
	v := *value
	return pick(v >= 1<<30 || v <= -(1<<30), fmt.Sprintf("%.2f GiB", float64(v)/(1<<30)), pick(v >= 1<<20 || v <= -(1<<20), fmt.Sprintf("%.2f MiB", float64(v)/(1<<20)), fmt.Sprintf("%d B", v)))
}
func formatDurationMs(value *float64) string {
	if value == nil {
		return "—"
	}
	return pick(*value < 1000, fmt.Sprintf("%.0f ms", *value), fmt.Sprintf("%.2f s", *value/1000))
}
func formatTimestamp(raw string) string {
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.Local().Format("2006-01-02 15:04:05")
	}
	return raw
}
func computeBackendStateKind(backend string) design.StateKind {
	c := core.ComputeBackendClass(backend)
	return pick(c == "gpu", design.StateInfo, pick(c == "cpu", design.StateWarning, design.StateNeutral))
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
		inlineBadge(label, kind, badgeOptions{Style: badgeSoft, Size: design.SizeSM}).Style(styleIf(compact, style.Padding(padY, padX)))
		return true
	}
	scale, hc := design.StateScale(kind), c.Preferences().HighContrast
	pillTextBadge(label, c.Theme().Rem(.86), padY, padX, pick(hc, t.Color.Surface, scale.SubtleBg), pick(hc, scale.Border, scale.Border.Alpha(.65)), scale.Fg, func() {
		renderBrandBackendIcon(backend, 12, scale.Fg)
	}).Style(style.AlignSelf(style.Center))
	return true
}
func computeBackendChoiceLabel(name, backend string) string {
	label := core.ComputeBackendLabel(backend)
	return pick(label == "" || strings.HasPrefix(name, "["+label+"]"), name, "["+label+"] "+name)
}
func (s *viewState) engineComputeBackend(eng core.EngineAsset) string {
	if !s.remoteView() {
		if b := core.BackendFromEligibility(s.eligibility(eng.Name)); b != "" {
			return b
		}
	}
	return cmp.Or(core.NormalizeComputeBackend(eng.Backend), core.DetectEngineBackend(core.EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution}))
}
func (s *viewState) engineComputeBackendByName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	if idx := slices.IndexFunc(s.activeRegistry().Engines, func(e core.EngineAsset) bool { return e.Name == trimmed }); idx >= 0 {
		return s.engineComputeBackend(s.activeRegistry().Engines[idx])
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
func reportSummaryBackends(report core.ReportSummary) (out []string) {
	seen := map[string]bool{}
	for _, run := range report.RunSummaries {
		if b := core.NormalizeComputeBackend(run.Backend); b != "" && !seen[b] {
			seen[b], out = true, append(out, b)
		}
	}
	return
}
func (s *viewState) agentBenchTaskBackend(r *agentTask) string {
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
	return pick(r.engine != "", s.engineComputeBackendByName(r.engine), "")
}
func errorAnnouncement(e *core.ApiError) string        { return resolveErrorHeadlineText(e) }
func (s *viewState) submissionFailed(e *core.ApiError) { s.submissionFailedOnPage(s.selected, e) }
func (s *viewState) submissionFailedOnPage(originPage string, e *core.ApiError) {
	s.failure, s.failurePage = e, originPage
	delete(s.announcedErrors, errorAnnouncement(e))
}
func (s *viewState) consumeFeedback() { s.flushToasts(); s.announceChanges() }
func (s *viewState) announceChanges() {
	c, cur := ui.Current(), canonicalPageID(s.selected)
	page := pick(cur == "benchmarks" && s.detailID != "", cur+"/"+s.detailID, cur)
	if page != s.announcedPage {
		title := tr("shell.page.run_detail")
		if s.detailID == "" || cur != "benchmarks" {
			title = pick(cur == "settings", tr("nav.settings"), pick(cur == "space", tr("community.space.title"), title))
			if idx := slices.IndexFunc(navigation, func(n navItem) bool { return n.id == cur }); idx >= 0 {
				title = tr(navigation[idx].labelKey)
			}
		}
		c.Announce(title)
		s.announcedPage = page
	}
	var errs []string
	add := func(e *core.ApiError) { emitIf(e != nil, func() { errs = append(errs, errorAnnouncement(e)) }) }
	emitIf(s.showsRefreshFailure(), func() { add(s.refreshFailure) })
	add(s.failure)
	add(s.envErrorForAnnouncement())
	switch cur {
	case "services":
		add(s.engineState.Error)
	case "overview", "models", "engines":
		emitIf(!s.suppressOutdatedCLIError(s.device.LastError), func() { add(s.device.LastError) })
		if _, err := parseDeviceSnapshot(s.device.Snapshot); err != nil {
			errs = append(errs, tr("shell.announce.device_snapshot_unreadable"))
		}
		s.collectVisibleDownloadErrors(cur, add)
	case "benchmarks":
		if s.detailID != "" {
			add(s.detailError)
			emitIf(s.detail != nil, func() { add(s.detail.Task.Error) })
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
			emitIf(bundle.BlockedReason != nil && bundle.Phase != "run_incomplete", func() {
				errs = append(errs, trf("shell.announce.bundle_blocked", "bundle", bundle.Bundle, "reason", human(*bundle.BlockedReason)))
			})
		}
	}
	current := map[string]bool{}
	for _, msg := range errs {
		if msg != "" && !current[msg] {
			current[msg] = true
			emitIf(!s.announcedErrors[msg], func() { c.Announce(msg) })
		}
	}
	s.announcedErrors = current
}
