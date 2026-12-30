package pages

import (
	"cmp"
	_ "embed"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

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
	"inferyard/studio/internal/pages/widgets"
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
	wFill         = widgets.WFill
	noShrink      = widgets.NoShrink
	maxFill       = widgets.MaxFill
	fillMin0      = widgets.FillMin0
	growMin0      = widgets.GrowMin0
	centerXY      = widgets.CenterXY
	singleMin0    = widgets.SingleMin0
	tnumSingle    = widgets.TNumSingle
	singleEnd     = widgets.SingleEnd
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
func styleIf(cond bool, a ...style.Attr) style.Attr      { return widgets.StyleIf(cond, a...) }
func border1(c style.Color) style.Attr                   { return widgets.Border1(c) }
func tipTrunc(e ui.Element, s string, z float32, b bool) { widgets.TipTrunc(e, s, z, b) }
func emitIf(ok bool, fn func())                          { widgets.EmitIf(ok, fn) }
func pick[T any](cond bool, a, b T) T                    { return widgets.Pick(cond, a, b) }
func firstColor(primary, fallback style.Color) style.Color {
	return widgets.FirstColor(primary, fallback)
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
	return widgets.SVGGlyph(icon, sz, fg)
}
func capTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return widgets.CapTxt(s, fg, a...)
}
func bodyTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return widgets.BodyTxt(s, fg, a...)
}
func shellTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return widgets.ShellTxt(s, fg, a...)
}
func containsCJK(str string) bool { return widgets.ContainsCJK(str) }
func txtOf(s string, sz float32, fg style.Color, a ...style.Attr) ui.Element {
	return widgets.TxtOf(s, sz, fg, a...)
}
func colorDot(sz float32, c style.Color) ui.Element { return widgets.ColorDot(sz, c) }
func siblingSlot(k string, fn func()) {
	ui.Box().Key(k).Style(noShrink, siblingPositionTransition()).Children(fn)
}
func collapseSlot(k string, fn func()) {
	ui.Box().Key(k).Style(noShrink, collapseTransition()).Children(fn)
}
func boxOf(fn func(), a ...style.Attr) ui.Element { return widgets.BoxOf(fn, a...) }
func keyCol(k string, gap float32, fn func(), a ...style.Attr) ui.Element {
	return widgets.KeyCol(k, gap, fn, a...)
}
func keyRow(k string, gap float32, fn func(), a ...style.Attr) ui.Element {
	return widgets.KeyRow(k, gap, fn, a...)
}
func rowOf(gap float32, fn func(), a ...style.Attr) ui.Element { return widgets.RowOf(gap, fn, a...) }
func tipRow(gap float32, fn func(), a ...style.Attr) ui.Element {
	return widgets.TipRow(gap, fn, a...)
}
func insetClipBox(fn func())                              { widgets.InsetClipBox(fn) }
func centeredSlot(w, h float32, fn func()) ui.Element     { return widgets.CenteredSlot(w, h, fn) }
func iconTileBox(sz, rad float32, bg, bdr style.Color, icon func() *ui.SVG, isz float32, fg style.Color) ui.Element {
	return widgets.IconTileBox(sz, rad, bg, bdr, icon, isz, fg)
}
func hcBorderOr(el ui.Element, rad float32, hcColor, bg, bdr style.Color) ui.Element {
	return widgets.HCBorderOr(el, rad, hcColor, bg, bdr)
}
func gridCols(cols int, gap float32, a ...style.Attr) ui.Element {
	return widgets.GridCols(cols, gap, a...)
}
func sunkenBar(gap float32, fn func()) { widgets.SunkenBar(gap, fn) }
func watchDraftSig[T comparable](s *viewState, cur T, onChange func(T)) *ui.Signal[T] {
	sig := ui.NewSignal(cur)
	watchChanges(sig.Get, func(next, _ T) { onChange(next); s.notify() })
	return sig
}
func vStack(gap float32, fn func()) ui.Element      { return widgets.VStack(gap, fn) }
func vGrow(gap float32, fn func()) ui.Element       { return widgets.VGrow(gap, fn) }
func hRow(gap float32, fn func()) ui.Element        { return widgets.HRow(gap, fn) }
func hWrap(gap float32, fn func()) ui.Element       { return widgets.HWrap(gap, fn) }
func hCenter(gap float32, fn func()) ui.Element     { return widgets.HCenter(gap, fn) }
func hShrink(gap float32, fn func()) ui.Element     { return widgets.HShrink(gap, fn) }
func hWrapCenter(gap float32, fn func()) ui.Element { return widgets.HWrapCenter(gap, fn) }
func dialogActionsRow(fn func()) ui.Element         { return widgets.DialogActionsRow(fn) }
func fillRow(gap float32, fn func()) ui.Element     { return widgets.FillRow(gap, fn) }
func toolbarRow(fn func()) ui.Element               { return widgets.ToolbarRow(fn) }
func staggerColumn(key string, gap float32, fn func(*design.StaggerList)) {
	list, items := ui.Column().Key(key).Style(wFill, style.Gap(gap)), design.BeginStaggerListKeyed(key, gap)
	list.Children(func() { fn(items) })
	items.End()
}
func heading(title string, level int) ui.Element { return widgets.Heading(title, level) }
func section(title string, fn func())            { widgets.Section(title, fn) }
func withCardInnerWidth(el ui.Element, padX float32, fn func()) ui.Element {
	return widgets.WithCardInnerWidth(el, padX, fn)
}
func card(title string, fn func())                     { widgets.Card(title, fn) }
func cardColumn(gap float32, fn func()) ui.Element     { return widgets.CardColumn(gap, fn) }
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
	return widgets.SunkenColumn(padY, padX, gap, fn)
}
func cardDivider() ui.Element                          { return widgets.CardDivider() }
func cardVerticalDivider() ui.Element                  { return widgets.CardVerticalDivider() }
func cardInsetWell(el ui.Element) ui.Element           { return widgets.CardInsetWell(el) }
func cardSettingRow(title, description string, control func()) {
	widgets.CardSettingRow(title, description, control)
}
func groupedSection(title string, headerRight func(), body func()) {
	widgets.GroupedSection(title, headerRight, body)
}
func dangerSection(title string, body func()) { widgets.DangerSection(title, body) }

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

func bindNoBreakPairs(s string) string { return widgets.BindNoBreakPairs(s) }
func prettyText(s string) ui.Element   { return widgets.PrettyText(s) }
func balancedText(s string) ui.Element { return widgets.BalancedText(s) }
func hasDigit(s string) bool           { return widgets.HasDigit(s) }
func captionNum(text string) ui.Element {
	return secondaryCaption(text).Style(style.FontFeatures("tnum"))
}
func mutedNum(text string) ui.Element { return tertiaryCaption(text).Style(style.FontFeatures("tnum")) }
func weightAttr(weight int) style.Attr { return widgets.WeightAttr(weight) }
func truncTextAttrs(size float32, weight int, color style.Color, tabular bool) []style.Attr {
	return widgets.TruncTextAttrs(size, weight, color, tabular)
}
func truncText(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	return widgets.TruncText(text, size, weight, color, tabular)
}
func truncTextMiddle(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	return widgets.TruncTextMiddle(text, size, weight, color, tabular)
}
func truncTextNoFocus(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	return widgets.TruncTextNoFocus(text, size, weight, color, tabular)
}
func truncTextMiddleNoFocus(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	return widgets.TruncTextMiddleNoFocus(text, size, weight, color, tabular)
}
func tooltipOnParentIfTruncated(parent, textEl ui.Element, fullText string, fontSize float32, weight int) {
	widgets.TooltipOnParentIfTruncated(parent, textEl, fullText, fontSize, weight)
}
func tooltipOnParentIfCut(parent, textEl ui.Element, displayedText, fullText string, fontSize float32) {
	widgets.TooltipOnParentIfCut(parent, textEl, displayedText, fullText, fontSize)
}
func hoverTooltipIfTruncated(el ui.Element, displayedText, fullText string, fontSize float32, weight int) {
	widgets.HoverTooltipIfTruncated(el, displayedText, fullText, fontSize, weight)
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
	return widgets.LinearFadeMask(angle, canStart, canEnd, fadeFrac, endClear, edgeInset, maxFade)
}
func horizontalFadeMask(canLeft, canRight bool, fadeFrac float32) (ui.LinearGradient, bool) {
	return widgets.HorizontalFadeMask(canLeft, canRight, fadeFrac)
}
func horizontalFadeMaskClearRight(canLeft, canRight bool, fadeFrac, rightClearFrac float32) (ui.LinearGradient, bool) {
	return widgets.HorizontalFadeMaskClearRight(canLeft, canRight, fadeFrac, rightClearFrac)
}
func verticalFadeMask(canTop, canBottom bool, fadeFrac float32) (ui.LinearGradient, bool) {
	return widgets.VerticalFadeMask(canTop, canBottom, fadeFrac)
}
func drawQuietChevron(left bool, color style.Color) ui.Element {
	return widgets.DrawQuietChevron(left, color)
}
func drawQuietChevronDynamic(left bool, color func() style.Color) ui.Element {
	return widgets.DrawQuietChevronDynamic(left, color)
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
	return widgets.IconButton(icon, label, st)
}

type (
	badgeStyle   = widgets.BadgeStyle
	badgeOptions = widgets.BadgeOptions
)

const (
	badgeSoft    = widgets.BadgeSoft
	badgeOutline = widgets.BadgeOutline
	badgeDot     = widgets.BadgeDot
)

func dotBadgeSlotSize(size design.ControlSize) float32 { return widgets.DotBadgeSlotSize(size) }
func dotBadgeChrome(size design.ControlSize) float32   { return widgets.DotBadgeChrome(size) }
func dotBadgeMinWidth(fontSize, extra float32, labels ...string) (maxW float32) {
	for _, label := range labels {
		maxW = max(maxW, tabularSampleWidth(label, fontSize, 400))
	}
	return maxW + extra
}
func pillTextBadge(label string, fontSize, padY, padX float32, bg, bdr, fg style.Color, leading func()) ui.Element {
	return widgets.PillTextBadge(label, fontSize, padY, padX, bg, bdr, fg, leading)
}
func badge(label string, kind design.StateKind, opts badgeOptions) ui.Element {
	return widgets.Badge(label, kind, opts)
}
func inlineBadge(label string, kind design.StateKind, opts badgeOptions) ui.Element {
	return widgets.InlineBadge(label, kind, opts)
}
func smBadge(label string, kind design.StateKind, st badgeStyle) ui.Element {
	return widgets.SMBadge(label, kind, st)
}
func statusBadge(label string, color style.Color) ui.Element {
	return widgets.StatusBadge(label, color)
}
func adaptiveStatusBadge(label string, kind design.StateKind, opts badgeOptions, compactToDot bool) ui.Element {
	return widgets.AdaptiveStatusBadge(label, kind, opts, compactToDot)
}
func overflowBadgeChip(hiddenCount int, tooltip string) ui.Element {
	return widgets.OverflowBadgeChip(hiddenCount, tooltip)
}
func capBadges(badges []func(), maxVisible int, overflowTooltip string) {
	widgets.CapBadges(badges, maxVisible, overflowTooltip)
}
func solidContrastFg(solid style.Color) style.Color { return widgets.SolidContrastFg(solid) }

type (
	bannerSize          = widgets.BannerSize
	noticeBannerOptions = widgets.NoticeBannerOptions
)

const bannerCompact = widgets.BannerCompact

func defaultStateIcon(kind design.StateKind) func() *ui.SVG { return widgets.DefaultStateIcon(kind) }
func semanticAccentColor(scale design.StateColorScale) style.Color {
	return widgets.SemanticAccentColor(scale)
}
func noticeBanner(opts noticeBannerOptions) { widgets.NoticeBanner(opts) }
func infoBanner(msg string)                 { widgets.InfoBanner(msg) }
func warningBanner(msg string)              { widgets.WarningBanner(msg) }
func compactNotice(kind design.StateKind, msg string) {
	widgets.CompactNotice(kind, msg)
}
func compactNoticeReveal(key string, show bool, gap float32, kind design.StateKind, msg string) {
	widgets.CompactNoticeReveal(key, show, gap, kind, msg)
}
func noticeIconBadge(icon func() *ui.SVG, scale design.StateColorScale) {
	widgets.NoticeIconBadge(icon, scale)
}
func applyNeutralNoticeStrip(el ui.Element, scale design.StateColorScale, compact bool) ui.Element {
	return widgets.ApplyNeutralNoticeStrip(el, scale, compact)
}
func errorView(e *core.ApiError) { errorRecoveryBanner(e, nil) }
func apiErrorSummary(e *core.ApiError) string {
	headline, extraLines := resolveErrorBannerCopy(e)
	return strings.Join(appendNonEmpty(nil, append([]string{headline}, extraLines...)...), " · ")
}

type (
	emptyStateSurface = widgets.EmptyStateSurface
	emptyStateOptions = widgets.EmptyStateOptions
	emptyGuideOptions = widgets.EmptyStateOptions
)

const (
	emptySunken = widgets.EmptySunken
	emptyCard   = widgets.EmptyCard
)

func emptyGuideCard(opts emptyGuideOptions) { widgets.EmptyState(opts) }
func emptyState(opts emptyStateOptions)     { widgets.EmptyState(opts) }

type kpiStripItem = widgets.KPIStripItem

func kpiStrip(items []kpiStripItem) {
	widgets.KPIStrip(items, widgets.KPIStripOptions{FitMetricScale: fitMetricScale, CaptionLineHeight: captionLineHeight()})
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
func progressValue(done int64, total *int64) float64 { return widgets.ProgressValue(done, total) }
func progressTotal(total *int64) string              { return widgets.ProgressTotal(total) }
func progressBar(value float64, label string) ui.Element {
	return widgets.ProgressBar(value, label)
}
func miniProgressBar(ratio float64, barColor style.Color, maxW float32) ui.Element {
	return widgets.MiniProgressBar(ratio, barColor, maxW)
}
func skeletonCard(title string, lines int, label string) {
	widgets.SkeletonCard(title, lines, label, captionLineHeight())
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
	return widgets.FormatElapsedDurationFor(locale, d)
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
func formatRate(v float64) string         { return widgets.FormatRate(v) }
func groupedInt(v int64) string           { return widgets.GroupedInt(v) }
func displayName(value string) string     { return widgets.DisplayName(value) }
func displayValue(value string) string    { return widgets.DisplayValue(value) }
func formatBytes(value *int64) string     { return widgets.FormatBytes(value) }
func formatDurationMs(value *float64) string {
	return widgets.FormatDurationMs(value)
}
func formatTimestamp(raw string) string { return widgets.FormatTimestamp(raw) }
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
