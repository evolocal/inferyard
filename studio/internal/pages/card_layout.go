package pages

import (
	"math"
	"regexp"
	"strings"
	"unicode"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/icons/kubai"
)

func cardDivider(c *ui.Context) ui.Element { return design.Divider(c) }

func cardVerticalDivider(c *ui.Context) ui.Element {
	return ui.Box(c).Width(1).FillHeight().Shrink(0).Background(tokens(c).Color.BorderSubtle)
}

func cardInsetWell(c *ui.Context, el ui.Element) ui.Element { return design.InsetWell(c, el) }

func cardSettingRow(c *ui.Context, title, description string, control func()) {
	t := tokens(c)
	ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Section).Children(func() {
		ui.Column(c).Grow(1).MinWidth(180).Gap(t.Space.Rel.Atomic).Children(func() {
			balancedText(c, title).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary)
			if description != "" {
				prettyText(c, description).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
			}
		})
		if control != nil {
			ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(control)
		}
	})
}

func groupedSection(c *ui.Context, title string, headerRight func(), body func()) {
	t := tokens(c)
	ui.Column(c).FillWidth().Gap(t.Space.Rel.Tight).Children(func() {
		if title != "" || headerRight != nil {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				if title != "" {
					el := ui.Text(c, title).FontWeight(600).FontSize(t.Type.Section).TextColor(t.Color.FgSecondary).Grow(1).MinWidth(0).SingleLine()
					studioTooltipIfTruncated(c, el, title, title, t.Type.Section, true)
				}
				if headerRight != nil {
					headerRight()
				}
			})
		}
		cardEl := applyMaterial(c, ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Padding(t.Card.PaddingY, t.Card.PaddingX), materialCard)
		innerW := max(float32(200), containerWidth(c, cardEl, 0)-t.Card.PaddingX*2-2)
		cardEl.Children(func() { withContainerWidthHint(c, innerW, body) })
	})
}

func dangerSection(c *ui.Context, title string, body func()) {
	t := tokens(c)
	ui.Column(c).FillWidth().Gap(t.Space.Rel.Tight).Children(func() {
		if title != "" {
			el := ui.Text(c, title).FontWeight(600).FontSize(t.Type.Section).TextColor(t.Color.Danger.Fg).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, el, title, title, t.Type.Section, true)
		}
		box := ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).
			Padding(t.Card.PaddingY, t.Card.PaddingX).
			Radius(t.Radius.Surface).
			Background(t.Color.Surface).
			Border(t.Card.Edge, t.Color.Danger.Border).
			Transition(sizeHeightTransition(c))
		if c.Preferences().HighContrast {
			design.ApplyBorderOverlay(box, 1.5, t.Color.Danger.Solid, t.Radius.Surface)
		} else {
			applyShadow(box, t.Elevation.XS)
		}
		innerW := max(float32(200), containerWidth(c, box, 0)-t.Card.PaddingX*2-2)
		box.Children(func() { withContainerWidthHint(c, innerW, body) })
	})
}

type kpiStripItem struct {
	Icon     func() *ui.SVG
	Label    string
	Value    string
	Unit     string
	Sub      string
	DotKind  stateKind
	ShowDot  bool
	BarRatio float64
	ShowBar  bool
	BarKind  stateKind
}

func kpiStrip(c *ui.Context, items []kpiStripItem) {
	if len(items) == 0 {
		return
	}
	t := tokens(c)
	host := ui.Box(c).FillWidth().MinWidth(0)
	hostW := containerWidth(c, host, 0)
	cols := gridColumnsForWidth(c, hostW, 158, t.Space.Rel.Group, len(items))
	perTileInner := max(float32(110), (hostW-t.Space.Rel.Group*float32(max(0, cols-1)))/float32(cols)-t.Space.Inset.Surface*2-2)
	valSamples := make([]string, 0, len(items)*2)
	for _, it := range items {
		sample := it.Value
		if it.Unit != "" {
			sample = sample + " " + it.Unit
		}
		valSamples = append(valSamples, sample)
		if hasDigit(it.Value) || it.Value == "—" {
			worst := "999.9"
			if it.Unit != "" {
				worst += " " + it.Unit
			}
			valSamples = append(valSamples, worst)
		}
	}
	metricSize := fitMetricScale(c, valSamples, t.Type.Metric, 600, perTileInner)
	valRowMinH := max(captionLineHeight(c), float32(math.Ceil(float64(t.Type.Metric*1.25))))
	host.Children(func() {
		ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Rel.Group).Children(func() {
			for _, item := range items {
				renderKPIStripTile(c, item, metricSize, valRowMinH)
			}
		})
	})
}

func renderKPIStripTile(c *ui.Context, item kpiStripItem, metricSize, valRowMinH float32) {
	t := tokens(c)
	tile := ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface).
		Radius(t.Radius.Floating).
		Background(t.Color.Surface).
		Border(t.Card.Edge, t.Color.BorderSubtle)
	if c.Preferences().HighContrast {
		design.ApplyBorderOverlay(tile, 1.5, t.Color.BorderDefault, t.Radius.Floating)
	}
	tile.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			if item.Icon != nil {
				components.Icon(c, item.Icon).Size(13, 13).Shrink(0).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
			}
			lbl := ui.Text(c, item.Label).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, lbl, item.Label, item.Label, t.Type.Caption, false)
		})
		fullVal := strings.TrimSpace(item.Value + " " + item.Unit)
		valRow := ui.Row(c).FillWidth().MinWidth(0).MinHeight(valRowMinH).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Label(fullVal)
		var valEl ui.Element
		valRow.Children(func() {
			if item.ShowDot {
				ui.Box(c).Size(7, 7).Radius(t.Radius.Full).Shrink(0).Background(stateScale(c, item.DotKind).Solid)
			}
			valEl = ui.Text(c, item.Value).FontWeight(600).FontSize(metricSize).FontFeatures("tnum").
				TextColor(t.Color.FgPrimary).MinWidth(0).SingleLine()
			if item.Unit != "" {
				ui.Text(c, item.Unit).FontSize(t.Type.Caption).FontFeatures("tnum").
					TextColor(t.Color.FgTertiary).Shrink(0).SingleLine()
			}
		})
		if design.ElementTextTruncated(c, valEl, item.Value, item.Value, metricSize, 600) {
			design.TooltipIfTruncatedStyled(c, valEl, item.Value, fullVal, design.TooltipStyleOptions{
				FontSize:   metricSize,
				FontWeight: 600,
				AlignStart: true,
				ShowArrow:  true,
			})
		}
		ui.Row(c).FillWidth().MinHeight(captionLineHeight(c)).AlignItems(ui.Center).Children(func() {
			if item.ShowBar {
				barColor := pick(item.BarKind != stateNeutral, stateScale(c, item.BarKind).Solid, t.Color.Accent)
				miniProgressBar(c, item.BarRatio, barColor, 0)
			} else if item.Sub != "" {
				truncText(c, item.Sub, t.Type.Caption, 400, t.Color.FgTertiary, true)
			}
		})
	})
}

type labeledActionTone int

const (
	labeledActionSecondary labeledActionTone = iota
	labeledActionPrimary
	labeledActionQuietDanger
)

func tactileLabeledButton(c *ui.Context, tone labeledActionTone, icon func() *ui.SVG, text string) ui.Element {
	m := tactileButtonMetricsFor(c, sizeMD)
	variant, vt := components.ButtonSecondary, tactileSecondaryTokens(c.Theme().Dark)
	switch tone {
	case labeledActionPrimary:
		variant, vt = components.ButtonPrimary, tactilePrimaryTokens(c.Theme().Dark)
	case labeledActionQuietDanger:
		variant, vt = components.ButtonOutline, quietDangerButtonTokens(c, .08, .16, .42, .58)
	}
	b := styleButtonSize(c, components.Button(c, "", variant), sizeMD)
	applyButtonOpticalPaddingWithMetrics(b, m, pick(icon != nil, buttonIconLeading, buttonIconNone))
	fg, _, _, _ := applyTactileButtonMaterial(c, b, vt, m)
	var lblEl ui.Element
	b.Label(text).Children(func() {
		ui.Row(c).MinWidth(0).AlignItems(ui.Center).Gap(m.IconGap).Children(func() {
			if icon != nil {
				kubai.Icon(c, icon, m.IconSize, fg, b)
			}
			lblEl = ui.Text(c, text).FontSize(m.LabelSize).FontWeight(600).TextColor(fg).MinWidth(0).SingleLine().Role(ui.RoleNone)
		})
	})
	tooltipOnParentIfTruncated(c, b, lblEl, text, m.LabelSize, 600)
	return b
}

var (
	reNoBreakUnit   = regexp.MustCompile(`(\d)\s+(GiB\+?|MiB\+?|KiB|TiB|GB\+?|MB|KB|TB|tok/s|B/s|ms|s|tokens|token|B)\b`)
	reNoBreakEmDash = regexp.MustCompile(`—\s+(\S)`)
)

func uiLang(c *ui.Context) string { return contextLocale(c) }

func bindNoBreakPairs(s string) string {
	if s == "" || !strings.ContainsRune(s, ' ') {
		return s
	}
	out := reNoBreakUnit.ReplaceAllString(s, "$1\u00a0$2")
	return reNoBreakEmDash.ReplaceAllString(out, "—\u00a0$1")
}

func prettyText(c *ui.Context, s string) ui.Element {
	bound := bindNoBreakPairs(s)
	el := ui.Text(c, bound).Pretty()
	if bound != s {
		el.Label(s)
	}
	return el
}

func balancedText(c *ui.Context, s string) ui.Element { return ui.Text(c, s).Balance() }

func hasDigit(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func tooltipOnParentIfTruncated(c *ui.Context, parent, textEl ui.Element, fullText string, fontSize float32, weight int) {
	design.TooltipOnParentIfTruncated(c, parent, textEl, fullText, fullText, design.TooltipStyleOptions{
		FontSize:   fontSize,
		FontWeight: weight,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func tooltipOnParentIfCut(c *ui.Context, parent, textEl ui.Element, displayedText, fullText string, fontSize float32) {
	design.TooltipOnParentIfTruncated(c, parent, textEl, displayedText, fullText, design.TooltipStyleOptions{
		FontSize:   fontSize,
		FontWeight: 400,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func hoverTooltipIfTruncated(c *ui.Context, el ui.Element, displayedText, fullText string, fontSize float32, weight int) {
	design.TooltipOnParentIfTruncated(c, el, el, displayedText, fullText, design.TooltipStyleOptions{
		FontSize:   fontSize,
		FontWeight: weight,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func isCJKOpeningPunctuation(r rune) bool {
	switch r {
	case '（', '「', '『', '《', '【', '〈', '“', '‘', '(', '[', '{':
		return true
	}
	return false
}

func fitCanvasSingleLine(p *ui.Painter, span ui.Span, maxW float32) (ui.Span, float32) {
	return design.FitCanvasSingleLine(p, span, maxW, false)
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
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

func vStack(c *ui.Context, gap float32, fn func()) ui.Element {
	return ui.Column(c).FillWidth().Gap(gap).Children(fn)
}

func vGrow(c *ui.Context, gap float32, fn func()) ui.Element {
	return ui.Column(c).Grow(1).MinWidth(0).Gap(gap).Children(fn)
}

func hRow(c *ui.Context, gap float32, fn func()) ui.Element {
	return ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(gap).Children(fn)
}

func hWrap(c *ui.Context, gap float32, fn func()) ui.Element {
	return ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(gap).Children(fn)
}

func hCenter(c *ui.Context, gap float32, fn func()) ui.Element {
	return ui.Row(c).AlignItems(ui.Center).Gap(gap).Children(fn)
}

func hShrink(c *ui.Context, gap float32, fn func()) ui.Element {
	return ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(gap).Children(fn)
}

func hWrapCenter(c *ui.Context, gap float32, fn func()) ui.Element {
	return ui.Row(c).Wrap().AlignItems(ui.Center).Gap(gap).Children(fn)
}

func dialogActionsRow(c *ui.Context, fn func()) ui.Element {
	return ui.Row(c).FillWidth().Wrap().Justify(ui.End).AlignItems(ui.Center).Gap(tokens(c).Space.Rel.Tight).Children(fn)
}

func staggerColumn(c *ui.Context, key string, gap float32, fn func(*staggerList)) {
	list := ui.Column(c.Key(key)).FillWidth().Gap(gap)
	items := beginStaggerList(c, list, gap)
	list.Children(func() { fn(items) })
	items.end()
}

func cardColumn(c *ui.Context, gap float32, fn func()) ui.Element {
	t := tokens(c)
	col := applyMaterial(c, ui.Column(c).FillWidth().MinWidth(0).Gap(gap).Padding(t.Card.Padding), materialCard)
	innerW := max(float32(200), containerWidth(c, col, 0)-t.Card.Padding*2-2)
	return col.Children(func() { withContainerWidthHint(c, innerW, fn) })
}

func sunkenColumn(c *ui.Context, padY, padX, gap float32, fn func()) ui.Element {
	t := tokens(c)
	return ui.Column(c).FillWidth().Gap(gap).Padding(padY, padX).Radius(t.Radius.Control).
		Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).Children(fn)
}

func smBadge(c *ui.Context, label string, kind stateKind, style badgeStyle) ui.Element {
	return inlineBadge(c, label, kind, badgeOptions{Size: sizeSM, Style: style})
}

func captionNum(c *ui.Context, text string) ui.Element {
	return secondaryCaption(c, text).FontFeatures("tnum")
}

func mutedNum(c *ui.Context, text string) ui.Element {
	return tertiaryCaption(c, text).FontFeatures("tnum")
}

func truncText(c *ui.Context, text string, size float32, weight int, color ui.Color, tabular bool) ui.Element {
	el := ui.Text(c, text).FontSize(size).TextColor(color).MinWidth(0).SingleLine()
	if weight >= 700 {
		el.Bold()
	} else if weight > 0 && weight != 400 {
		el.FontWeight(weight)
	}
	if tabular {
		el.FontFeatures("tnum")
	}
	studioTooltipIfTruncated(c, el, text, text, size, weight >= 600)
	return el
}

func miniProgressBar(c *ui.Context, ratio float64, barColor ui.Color, maxW float32) ui.Element {
	t := tokens(c)
	clamped := max(0, min(1, ratio))
	box := ui.Box(c).FillWidth().Height(4)
	if maxW > 0 {
		box.MaxWidth(maxW)
	}
	return box.Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		rad := r.H / 2
		p.Fill(r, t.Color.BorderSubtle, rad)
		if clamped > 0 {
			fillW := min(r.W, max(r.H, r.W*float32(clamped)))
			p.Fill(ui.Rect{X: r.X, Y: r.Y, W: fillW, H: r.H}, barColor, rad)
		}
	})
}
