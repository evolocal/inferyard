package widgets

import (
	"cmp"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

var (
	WFill      = style.Width(style.Fill)
	NoShrink   = style.NoShrink(true)
	MaxFill    = style.MaxWidth(style.Percent(100))
	FillMin0   = style.Of(WFill, style.MinWidth(0))
	GrowMin0   = style.Of(style.Grow(1), style.MinWidth(0))
	CenterXY   = style.Of(style.Align(style.Center), style.Justify(style.Center))
	SingleMin0 = style.Of(style.MinWidth(0), style.SingleLine(true))
	TNumSingle = style.Of(style.FontFeatures("tnum"), style.SingleLine(true))
	SingleEnd  = style.Of(NoShrink, style.SingleLine(true))

	reNoBreakUnit   = regexp.MustCompile(`(\d)\s+(GiB\+?|MiB\+?|KiB|TiB|GB\+?|MB|KB|TB|tok/s|B/s|ms|s|tokens|token|B)\b`)
	reNoBreakEmDash = regexp.MustCompile(`—\s+(\S)`)
)

func Pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func EmitIf(ok bool, fn func()) {
	if ok {
		fn()
	}
}
func StyleIf(cond bool, a ...style.Attr) style.Attr {
	return Pick(cond, style.Of(a...), style.Of())
}
func Border1(c style.Color) style.Attr {
	return style.Of(style.BorderWidth(1), style.BorderColor(c))
}
func FirstColor(primary, fallback style.Color) style.Color {
	return Pick(primary.A > 0, primary, fallback)
}
func SolidContrastFg(solid style.Color) style.Color {
	return Pick(0.2126*float64(solid.R)+0.7152*float64(solid.G)+0.0722*float64(solid.B) > 152, style.RGB(17, 24, 39), style.RGB(255, 255, 255))
}
func HighContrast() bool {
	c := ui.Current()
	return c != nil && ui.Untrack(c.Preferences).HighContrast
}
func CurrentTheme() *ui.Theme {
	if c := ui.Current(); c != nil {
		return ui.Untrack(c.Theme)
	}
	return &ui.Theme{}
}
func tr(key string) string { return l10n.T(design.ContextLocale(), key) }
func trf(key string, kv ...any) string {
	return l10n.Tf(design.ContextLocale(), key, kv...)
}
func ContainsCJK(str string) bool {
	for _, r := range str {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}
func HasDigit(s string) bool { return strings.IndexFunc(s, unicode.IsDigit) >= 0 }
func BindNoBreakPairs(s string) string {
	if s == "" || !strings.ContainsRune(s, ' ') {
		return s
	}
	return reNoBreakEmDash.ReplaceAllString(reNoBreakUnit.ReplaceAllString(s, "$1\u00a0$2"), "—\u00a0$1")
}
func PrettyText(s string) ui.Element {
	bound := BindNoBreakPairs(s)
	el := ui.Text(bound).Style(style.Pretty(true))
	EmitIf(bound != s, func() { el.Label(s) })
	return el
}
func BalancedText(s string) ui.Element { return ui.Text(s).Style(style.Balance(true)) }
func WeightAttr(weight int) style.Attr {
	return Pick(weight >= 700, style.FontWeight(style.Bold), StyleIf(weight > 0 && weight != 400, style.FontWeight(style.Weight(weight))))
}
func TxtOf(s string, sz float32, fg style.Color, a ...style.Attr) ui.Element {
	return ui.Text(s).Style(append([]style.Attr{style.FontSize(sz), style.TextColor(fg)}, a...)...)
}
func CapTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return TxtOf(s, design.TokensOf().Type.Caption, fg, a...)
}
func BodyTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return TxtOf(s, design.TokensOf().Type.Body, fg, a...)
}
func ShellTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return TxtOf(s, design.TokensOf().Type.ShellLabel, fg, a...)
}
func SVGGlyph(icon func() *ui.SVG, sz float32, fg style.Color) ui.Element {
	return design.Icon(icon).Style(style.Width(sz), style.Height(sz), NoShrink, style.TextColor(fg)).Role(ui.RoleNone)
}
func ColorDot(sz float32, c style.Color) ui.Element {
	return ui.Box().Style(style.Width(sz), style.Height(sz), NoShrink, style.Radius(design.TokensOf().Radius.Full), style.Background(c))
}
func TipTrunc(e ui.Element, s string, z float32, b bool) { design.TooltipIfTruncated(e, s, s, z, b) }
func TruncTextAttrs(size float32, weight int, color style.Color, tabular bool) []style.Attr {
	return []style.Attr{style.FontSize(size), style.TextColor(color), SingleMin0, WeightAttr(weight), StyleIf(tabular, style.FontFeatures("tnum"))}
}
func TruncText(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	el := ui.Text(text).Style(TruncTextAttrs(size, weight, color, tabular)...)
	TipTrunc(el, text, size, weight >= 600)
	return el
}
func TruncTextMiddle(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	el := ui.Text(text).Style(TruncTextAttrs(size, weight, color, tabular)...).TruncateMiddle()
	design.TooltipIfTruncatedStyled(el, text, text, design.TooltipStyleOptions{FontSize: size, FontWeight: weight, AlignStart: true, ShowArrow: true})
	return el
}
func TruncTextNoFocus(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	return ui.Text(text).Style(TruncTextAttrs(size, weight, color, tabular)...)
}
func TruncTextMiddleNoFocus(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	return TruncTextNoFocus(text, size, weight, color, tabular).TruncateMiddle()
}
func TooltipOnParentIfTruncated(parent, textEl ui.Element, fullText string, fontSize float32, weight int) {
	design.TooltipOnParentIfTruncated(parent, textEl, fullText, fullText, design.TooltipStyleOptions{FontSize: fontSize, FontWeight: weight, AlignStart: true, ShowArrow: true})
}
func TooltipOnParentIfCut(parent, textEl ui.Element, displayedText, fullText string, fontSize float32) {
	design.TooltipOnParentIfTruncated(parent, textEl, displayedText, fullText, design.TooltipStyleOptions{FontSize: fontSize, FontWeight: 400, AlignStart: true, ShowArrow: true})
}
func HoverTooltipIfTruncated(el ui.Element, displayedText, fullText string, fontSize float32, weight int) {
	design.TooltipOnParentIfTruncated(el, el, displayedText, fullText, design.TooltipStyleOptions{FontSize: fontSize, FontWeight: weight, AlignStart: true, ShowArrow: true})
}
func BoxOf(fn func(), a ...style.Attr) ui.Element { return ui.Box().Style(a...).Children(fn) }
func KeyCol(k string, gap float32, fn func(), a ...style.Attr) ui.Element {
	return ui.Column().Key(k).Style(append([]style.Attr{FillMin0, style.Gap(gap)}, a...)...).Children(fn)
}
func KeyRow(k string, gap float32, fn func(), a ...style.Attr) ui.Element {
	return ui.Row().Key(k).Style(append([]style.Attr{style.Align(style.Center), style.Gap(gap)}, a...)...).Children(fn)
}
func RowOf(gap float32, fn func(), a ...style.Attr) ui.Element {
	return ui.Row().Style(append([]style.Attr{style.Align(style.Center), style.Gap(gap)}, a...)...).Children(fn)
}
func TipRow(gap float32, fn func(), a ...style.Attr) ui.Element {
	return design.TooltipGroup(ui.Row().Style(append([]style.Attr{style.Align(style.Center), style.Gap(gap)}, a...)...), fn)
}
func InsetClipBox(fn func()) {
	design.ApplyMaterial(ui.Box().Style(FillMin0, style.Overflow(style.Clip)), design.MaterialInset).Children(fn)
}
func CenteredSlot(w, h float32, fn func()) ui.Element {
	return ui.Box().Style(style.Width(w), style.Height(h), NoShrink, CenterXY).Children(fn)
}
func IconTileBox(sz, rad float32, bg, bdr style.Color, icon func() *ui.SVG, isz float32, fg style.Color) ui.Element {
	return CenteredSlot(sz, sz, func() { SVGGlyph(icon, isz, fg) }).Style(style.Radius(rad), style.Background(bg), StyleIf(bdr.IsSet(), Border1(bdr)))
}
func HCBorderOr(el ui.Element, rad float32, hcColor, bg, bdr style.Color) ui.Element {
	if HighContrast() {
		return design.ApplyBorderOverlay(el.Style(style.Background(design.TokensOf().Color.Surface)), 1.5, hcColor, rad)
	}
	return el.Style(style.Background(bg), Border1(bdr))
}
func GridCols(cols int, gap float32, a ...style.Attr) ui.Element {
	return ui.Box().Style(append([]style.Attr{WFill, style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(gap)}, a...)...)
}
func SunkenBar(gap float32, fn func()) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Row().Style(WFill, style.Wrap(true), style.Align(style.Center), style.Gap(gap), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), design.MaterialSunken).Children(fn)
}
func VStack(gap float32, fn func()) ui.Element {
	return ui.Column().Style(WFill, style.Gap(gap)).Children(fn)
}
func VGrow(gap float32, fn func()) ui.Element {
	return ui.Column().Style(GrowMin0, style.Gap(gap)).Children(fn)
}
func HRow(gap float32, fn func()) ui.Element        { return RowOf(gap, fn, WFill) }
func HWrap(gap float32, fn func()) ui.Element       { return RowOf(gap, fn, WFill, style.Wrap(true)) }
func HCenter(gap float32, fn func()) ui.Element     { return RowOf(gap, fn) }
func HShrink(gap float32, fn func()) ui.Element     { return RowOf(gap, fn, NoShrink) }
func HWrapCenter(gap float32, fn func()) ui.Element { return RowOf(gap, fn, style.Wrap(true)) }
func DialogActionsRow(fn func()) ui.Element {
	return RowOf(design.TokensOf().Space.Rel.Tight, fn, WFill, style.Wrap(true), style.Justify(style.End))
}
func FillRow(gap float32, fn func()) ui.Element { return RowOf(gap, fn, FillMin0) }
func ToolbarRow(fn func()) ui.Element           { return HWrap(design.TokensOf().Space.Rel.Tight, fn) }
func ChevronBox(expanded bool) {
	CenteredSlot(20, 20, func() {
		design.Icon(Pick(expanded, remixicon.ChevronDown, remixicon.ChevronRight)).Style(style.Width(14), style.Height(14), style.TextColor(func() style.Color { return design.TokensOf().Color.FgSecondary }))
	}).Style(style.AlignSelf(style.Center))
}
func SidebarIconSlot(fn func()) { CenteredSlot(18, 18, fn).Style(style.AlignSelf(style.Center)) }
func Heading(title string, level int) ui.Element {
	sc := design.TokensOf().Type
	return ui.Text(title).Style(style.FontWeight(style.Bold), style.FontSize(Pick(level == 1, sc.PageTitle, Pick(level == 2, sc.CardTitle, sc.Section))), style.Balance(true)).Role(ui.RoleHeading).Level(level)
}
func Section(title string, fn func()) {
	ui.Column().Style(style.Gap(design.TokensOf().Space.Rel.Group)).Children(func() { Heading(title, 3); fn() })
}
func WithCardInnerWidth(el ui.Element, padX float32, fn func()) ui.Element {
	innerW := max(float32(200), design.ContainerWidth(el, 0)-padX*2-2)
	return el.Children(func() { design.WithContainerWidthHint(innerW, fn) })
}
func Card(title string, fn func()) {
	t := design.TokensOf()
	col := design.ApplyMaterial(ui.Column().Style(style.MinWidth(0), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
	innerW := max(float32(200), design.ContainerWidth(col, 0)-t.Card.PaddingX*2-2)
	col.Children(func() { Heading(title, 2); design.WithContainerWidthHint(innerW, fn) })
}
func CardColumn(gap float32, fn func()) ui.Element {
	t := design.TokensOf()
	return WithCardInnerWidth(design.ApplyMaterial(ui.Column().Style(FillMin0, style.Gap(gap), style.Padding(t.Card.Padding)), design.MaterialCard), t.Card.Padding, fn)
}
func SunkenColumn(padY, padX, gap float32, fn func()) ui.Element {
	return CardInsetWell(ui.Column().Style(FillMin0, style.Gap(gap), style.Padding(padY, padX))).Children(fn)
}
func CardDivider() ui.Element { return design.Divider() }
func CardVerticalDivider() ui.Element {
	return ui.Box().Style(style.Width(1), style.Height(style.Fill), NoShrink, style.Background(design.TokensOf().Color.BorderSubtle))
}
func CardInsetWell(el ui.Element) ui.Element { return design.InsetWell(el) }
func CardSettingRow(title, description string, control func()) {
	t := design.TokensOf()
	HWrap(t.Space.Rel.Section, func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			BalancedText(title).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
			EmitIf(description != "", func() {
				PrettyText(description).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			})
		})
		EmitIf(control != nil, func() { HShrink(t.Space.Rel.Tight, control) })
	})
}
func GroupedSection(title string, headerRight func(), body func()) {
	t := design.TokensOf()
	VStack(t.Space.Rel.Tight, func() {
		EmitIf(title != "" || headerRight != nil, func() {
			HRow(t.Space.Rel.Tight, func() {
				EmitIf(title != "", func() {
					TipTrunc(TxtOf(title, t.Type.Section, t.Color.FgSecondary, style.FontWeight(600), GrowMin0, style.SingleLine(true)), title, t.Type.Section, true)
				})
				EmitIf(headerRight != nil, headerRight)
			})
		})
		CardColumn(t.Space.Rel.Group, body)
	})
}
func DangerSection(title string, body func()) {
	t := design.TokensOf()
	VStack(t.Space.Rel.Tight, func() {
		EmitIf(title != "", func() {
			TipTrunc(TxtOf(title, t.Type.Section, t.Color.Danger.Fg, style.FontWeight(600), SingleMin0), title, t.Type.Section, true)
		})
		box := ui.Column().Style(FillMin0, style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX),
			style.Radius(t.Radius.Surface), style.Background(t.Color.Surface), style.BorderWidth(t.Card.Edge), style.BorderColor(t.Color.Danger.Border), design.SizeHeightTransition())
		if HighContrast() {
			design.ApplyBorderOverlay(box, 1.5, t.Color.Danger.Solid, t.Radius.Surface)
		}
		WithCardInnerWidth(box, t.Card.PaddingX, body)
	})
}
func renderKeyValueRow(key, value string, tabular, singleLinePath bool) {
	t := design.TokensOf()
	row := ui.Row().Style(FillMin0, style.Wrap(true), style.Align(Pick(singleLinePath, style.Center, style.Start)), style.Gap(t.Space.Rel.Section), style.Padding(t.Space.Inset.ControlY, 0))
	labelW := design.KVLabelWidthFor(design.ContainerWidth(row, 0))
	row.Children(func() {
		BoxOf(func() { CapTxt(key, t.Color.FgSecondary) }, style.Width(labelW), NoShrink)
		display, valColor := cmp.Or(value, tr("common.missing")), Pick(value != "", t.Color.FgPrimary, t.Color.FgTertiary)
		val := BodyTxt(display, valColor, style.Grow(1), style.MinWidth(Pick(singleLinePath, float32(0), float32(140))), StyleIf(tabular, style.FontFeatures("tnum")), StyleIf(singleLinePath, style.SingleLine(true))).Selectable()
		EmitIf(singleLinePath, func() {
			val.TruncateMiddle()
			EmitIf(value != "", func() { design.TooltipIfTruncated(val, display, value, t.Type.Body, false) })
		})
	})
}
func KeyValueRow(key, value string, tabular bool) { renderKeyValueRow(key, value, tabular, false) }
func PathKeyValueRow(key, value string)           { renderKeyValueRow(key, value, false, true) }
func KeyValueRowWithIcon(label, value string, mono bool, icon func()) {
	t := design.TokensOf()
	row := ui.Row().Style(FillMin0, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Section), style.Padding(t.Space.Inset.ControlY, 0))
	labelW := design.KVLabelWidthFor(design.ContainerWidth(row, 0))
	row.Children(func() {
		TipTrunc(CapTxt(label, t.Color.FgSecondary, style.Width(labelW), SingleEnd), label, t.Type.Caption, false)
		RowOf(t.Space.Rel.Tight, func() {
			EmitIf(icon != nil, func() { CenteredSlot(16, 16, icon) })
			BodyTxt(value, t.Color.FgPrimary, GrowMin0, StyleIf(mono, style.FontFeatures("tnum"))).Selectable()
		}, style.Grow(1), style.MinWidth(140))
	})
}
func LinearFadeMask(angle float32, canStart, canEnd bool, fadeFrac, endClear, edgeInset, maxFade float32) (ui.LinearGradient, bool) {
	if !canStart && !canEnd {
		return ui.LinearGradient{}, false
	}
	black, clearR, ins := style.RGB(0, 0, 0), max(float32(0), min(float32(0.25), endClear)), max(float32(0), min(float32(0.25), edgeInset))
	sIn, eIn, end, f := Pick(canStart, ins, float32(0)), Pick(canEnd, ins, float32(0)), 1-clearR, max(float32(0.04), min(maxFade, fadeFrac))
	EmitIf(end-sIn-eIn < f*2+0.02, func() { f = max(float32(0.02), (end-sIn-eIn-0.02)/2) })
	stops := make([]ui.GradientStop, 0, 6)
	if canStart {
		stops = append(stops, ui.GradientStop{Color: style.Transparent, At: sIn}, ui.GradientStop{Color: black, At: sIn + f})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 0})
	}
	if canEnd {
		stops = append(stops, ui.GradientStop{Color: black, At: end - eIn - f}, ui.GradientStop{Color: style.Transparent, At: end - eIn})
		EmitIf(clearR > 0, func() {
			stops = append(stops, ui.GradientStop{Color: black, At: end}, ui.GradientStop{Color: black, At: 1})
		})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 1})
	}
	return ui.LinearGradient{Angle: angle, Stops: stops}, true
}
func HorizontalFadeMask(canLeft, canRight bool, fadeFrac float32) (ui.LinearGradient, bool) {
	return LinearFadeMask(90, canLeft, canRight, fadeFrac, 0, 0, 0.18)
}
func HorizontalFadeMaskClearRight(canLeft, canRight bool, fadeFrac, rightClearFrac float32) (ui.LinearGradient, bool) {
	return LinearFadeMask(90, canLeft, canRight, fadeFrac, rightClearFrac, 0, 0.18)
}
func VerticalFadeMask(canTop, canBottom bool, fadeFrac float32) (ui.LinearGradient, bool) {
	return LinearFadeMask(180, canTop, canBottom, fadeFrac, 0, 0, 0.16)
}
func DrawQuietChevron(left bool, color style.Color) ui.Element {
	return DrawQuietChevronDynamic(left, func() style.Color { return color })
}
func DrawQuietChevronDynamic(left bool, color func() style.Color) ui.Element {
	return ui.Box().Style(style.Width(12), style.Height(12), NoShrink).Draw(func(p *ui.Painter, r ui.Rect) {
		var pt ui.Path
		cx, cy, dx, dy := r.X+r.W/2, r.Y+r.H/2, Pick(left, float32(2.2), float32(-2.2)), float32(3.8)
		pt.MoveTo(cx+dx, cy-dy).LineTo(cx-dx, cy).LineTo(cx+dx, cy+dy)
		p.StrokePath(&pt, 1.5, color())
	})
}
func FormatElapsedDurationFor(locale string, d time.Duration) string {
	if d < time.Second {
		return l10n.T(locale, "common.duration.under_second")
	}
	secs := int64(d / time.Second)
	if secs < 60 {
		return l10n.Tf(locale, "common.duration.seconds", "seconds", secs)
	}
	if mins := secs / 60; mins < 60 {
		return l10n.Tf(locale, "common.duration.minutes_seconds", "minutes", mins, "seconds", secs%60)
	}
	return l10n.Tf(locale, "common.duration.hours_minutes", "hours", secs/3600, "minutes", (secs/60)%60)
}
func FormatRate(v float64) string {
	return Pick(v >= 1048576, fmt.Sprintf("%.2f MiB/s", v/1048576), Pick(v >= 1024, fmt.Sprintf("%.1f KiB/s", v/1024), fmt.Sprintf("%d B/s", int64(v))))
}
func GroupedInt(v int64) string {
	s := fmt.Sprintf("%d", v)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	for i := range len(s) {
		EmitIf(i > 0 && (len(s)-i)%3 == 0, func() { b.WriteByte(',') })
		b.WriteByte(s[i])
	}
	return b.String()
}
func DisplayName(value string) string {
	return Pick(value == "", "", path.Base(strings.ReplaceAll(value, "\\", "/")))
}
func DisplayValue(value string) string {
	if filepath.IsAbs(value) || strings.HasPrefix(value, "\\\\") || (len(value) > 2 && value[1] == ':' && (value[2] == '\\' || value[2] == '/')) {
		return DisplayName(value)
	}
	return value
}
func FormatBytes(value *int64) string {
	if value == nil {
		return l10n.TR("common.missing")
	}
	v := *value
	return Pick(v >= 1<<30 || v <= -(1<<30), fmt.Sprintf("%.2f GiB", float64(v)/(1<<30)), Pick(v >= 1<<20 || v <= -(1<<20), fmt.Sprintf("%.2f MiB", float64(v)/(1<<20)), fmt.Sprintf("%d B", v)))
}
func FormatDurationMs(value *float64) string {
	if value == nil {
		return "—"
	}
	return Pick(*value < 1000, fmt.Sprintf("%.0f ms", *value), fmt.Sprintf("%.2f s", *value/1000))
}
func FormatTimestamp(raw string) string {
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.Local().Format("2006-01-02 15:04:05")
	}
	return raw
}
func ProgressValue(done int64, total *int64) float64 {
	if total == nil || *total <= 0 || done < 0 || done > *total {
		return -1
	}
	return float64(done) / float64(*total)
}
func ProgressTotal(total *int64) string {
	if total == nil || *total <= 0 {
		return "—"
	}
	return fmt.Sprint(*total)
}
func IconButton(icon func() *ui.SVG, label string, st design.IconButtonStyle) ui.Element {
	t := design.TokensOf()
	b := design.IconButton(icon(), "", st).Style(style.Radius(Pick(st == design.IconButtonCompact, t.Radius.SM, t.Radius.Control)), StyleIf(st == design.IconButtonCompact, style.MinWidth(t.Control.XS), style.MinHeight(t.Control.XS)))
	EmitIf(label != "", func() { b.Label(label); design.Tooltip(b, label) })
	return b
}
func defaultMeasureTextWidth(text string, size float32, weight int, tabular bool) float32 {
	c := ui.Current()
	if text == "" || c == nil {
		return 0
	}
	return c.ShapeText(text, style.Of(style.FontSize(size), StyleIf(weight > 0, style.FontWeight(style.Weight(weight))), StyleIf(tabular, style.FontFeatures("tnum"))), 0).Width
}
func defaultSingleLineHeight(size, floor float32) float32 {
	c := ui.Current()
	if c == nil {
		return floor
	}
	h := c.ShapeText("Ag", style.FontSize(size), 0).Height
	return max(floor, float32(math.Ceil(float64(h))))
}
