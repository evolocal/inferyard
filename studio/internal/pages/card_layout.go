package pages

import (
	"math"
	"regexp"
	"strings"
	"unicode"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

func cardDivider() ui.Element { return design.Divider() }

func cardVerticalDivider() ui.Element {
	return ui.Box().Style(mygostyle.Width(1), mygostyle.Height(mygostyle.Fill), mygostyle.NoShrink(true), mygostyle.Background(design.TokensOf().Color.BorderSubtle))
}

func cardInsetWell(el ui.Element) ui.Element { return design.InsetWell(el) }

func cardSettingRow(title, description string, control func()) {
	t := design.TokensOf()
	ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(t.Space.Rel.Section)).Children(func() {
		ui.Column().Style(mygostyle.Grow(1), mygostyle.MinWidth(180), mygostyle.Gap(t.Space.Rel.Atomic)).Children(func() {
			balancedText(title).Style(mygostyle.FontWeight(600), mygostyle.FontSize(t.Type.Body), mygostyle.TextColor(t.Color.FgPrimary))
			if description != "" {
				prettyText(description).Style(mygostyle.FontSize(t.Type.Caption), mygostyle.TextColor(t.Color.FgSecondary))
			}
		})
		if control != nil {
			ui.Row().Style(mygostyle.NoShrink(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(t.Space.Rel.Tight)).Children(control)
		}
	})
}

func groupedSection(title string, headerRight func(), body func()) {
	t := design.TokensOf()
	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(t.Space.Rel.Tight)).Children(func() {
		if title != "" || headerRight != nil {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(t.Space.Rel.Tight)).Children(func() {
				if title != "" {
					el := ui.Text(title).Style(mygostyle.FontWeight(600), mygostyle.FontSize(t.Type.Section), mygostyle.TextColor(t.Color.FgSecondary), mygostyle.Grow(1), mygostyle.MinWidth(0), mygostyle.SingleLine(true))
					design.TooltipIfTruncated(el, title, title, t.Type.Section, true)
				}
				if headerRight != nil {
					headerRight()
				}
			})
		}
		cardEl := design.ApplyMaterial(ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinWidth(0), mygostyle.Gap(t.Space.Rel.Group), mygostyle.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
		innerW := max(float32(200), containerWidth(cardEl, 0)-t.Card.PaddingX*2-2)
		cardEl.Children(func() { withContainerWidthHint(innerW, body) })
	})
}

func dangerSection(title string, body func()) {
	t := design.TokensOf()
	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(t.Space.Rel.Tight)).Children(func() {
		if title != "" {
			el := ui.Text(title).Style(mygostyle.FontWeight(600), mygostyle.FontSize(t.Type.Section), mygostyle.TextColor(t.Color.Danger.Fg), mygostyle.MinWidth(0), mygostyle.SingleLine(true))
			design.TooltipIfTruncated(el, title, title, t.Type.Section, true)
		}
		box := ui.Column().Style(
			mygostyle.Width(mygostyle.Fill), mygostyle.MinWidth(0), mygostyle.Gap(t.Space.Rel.Group),
			mygostyle.Padding(t.Card.PaddingY, t.Card.PaddingX), mygostyle.Radius(t.Radius.Surface),
			mygostyle.Background(t.Color.Surface), mygostyle.BorderWidth(t.Card.Edge), mygostyle.BorderColor(t.Color.Danger.Border),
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
	host := ui.Box().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinWidth(0))
	hostW := containerWidth(host, 0)
	cols := gridColumnsForWidth(hostW, 158, t.Space.Rel.Group, len(items))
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
	metricSize := fitMetricScale(valSamples, t.Type.Metric, 600, perTileInner)
	valRowMinH := max(captionLineHeight(), float32(math.Ceil(float64(t.Type.Metric*1.25))))
	host.Children(func() {
		ui.Box().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Columns(mygostyle.Repeat(cols, mygostyle.Fr(1))), mygostyle.Gap(t.Space.Rel.Group)).Children(func() {
			for _, item := range items {
				renderKPIStripTile(item, metricSize, valRowMinH)
			}
		})
	})
}

func renderKPIStripTile(item kpiStripItem, metricSize, valRowMinH float32) {
	t := design.TokensOf()
	tile := ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinWidth(0), mygostyle.Gap(t.Space.Rel.Tight), mygostyle.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), mygostyle.Radius(t.Radius.Floating), mygostyle.Background(t.Color.Surface), mygostyle.BorderWidth(t.Card.Edge), mygostyle.BorderColor(t.Color.BorderSubtle))
	if currentPreferences().HighContrast {
		design.ApplyBorderOverlay(tile, 1.5, t.Color.BorderDefault, t.Radius.Floating)
	}
	tile.Children(func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(t.Space.Rel.Atomic)).Children(func() {
			if item.Icon != nil {
				design.Icon(item.Icon).Style(mygostyle.Width(13), mygostyle.Height(13), mygostyle.NoShrink(true), mygostyle.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
			}
			lbl := ui.Text(item.Label).Style(mygostyle.FontSize(t.Type.Caption), mygostyle.TextColor(t.Color.FgSecondary), mygostyle.MinWidth(0), mygostyle.SingleLine(true))
			design.TooltipIfTruncated(lbl, item.Label, item.Label, t.Type.Caption, false)
		})
		fullVal := strings.TrimSpace(item.Value + " " + item.Unit)
		valRow := ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinWidth(0), mygostyle.MinHeight(valRowMinH), mygostyle.Align(mygostyle.Baseline), mygostyle.Gap(t.Space.Rel.Atomic)).Label(fullVal)
		var valEl ui.Element
		valRow.Children(func() {
			if item.ShowDot {
				ui.Box().Style(mygostyle.Width(7), mygostyle.Height(7), mygostyle.Radius(t.Radius.Full), mygostyle.NoShrink(true), mygostyle.AlignSelf(mygostyle.Center), mygostyle.Background(design.StateScale(item.DotKind).Solid))
			}
			valEl = ui.Text(item.Value).Style(mygostyle.FontWeight(600), mygostyle.FontSize(metricSize), mygostyle.FontFeatures("tnum"), mygostyle.TextColor(t.Color.FgPrimary), mygostyle.MinWidth(0), mygostyle.SingleLine(true))
			if item.Unit != "" {
				ui.Text(item.Unit).Style(mygostyle.FontSize(t.Type.Caption), mygostyle.FontFeatures("tnum"), mygostyle.TextColor(t.Color.FgTertiary), mygostyle.NoShrink(true), mygostyle.SingleLine(true))
			}
		})
		design.TooltipIfTruncatedStyled(valEl, item.Value, fullVal, design.TooltipStyleOptions{
			FontSize:   metricSize,
			FontWeight: 600,
			AlignStart: true,
			ShowArrow:  true,
		})
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(captionLineHeight()), mygostyle.Align(mygostyle.Center)).Children(func() {
			if item.ShowBar {
				barColor := pick(item.BarKind != design.StateNeutral, design.StateScale(item.BarKind).Solid, t.Color.Accent)
				miniProgressBar(item.BarRatio, barColor, 0)
			} else if item.Sub != "" {
				truncText(item.Sub, t.Type.Caption, 400, t.Color.FgTertiary, true)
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

func tactileLabeledButton(tone labeledActionTone, icon func() *ui.SVG, text string) ui.Element {
	c := ui.Current()
	m := design.TactileButtonMetricsFor(design.SizeMD)
	variant, vt := design.ButtonSecondary, design.TactileSecondaryTokens(c.Theme().Dark)
	switch tone {
	case labeledActionPrimary:
		variant, vt = design.ButtonPrimary, design.TactilePrimaryTokens(c.Theme().Dark)
	case labeledActionQuietDanger:
		variant, vt = design.ButtonOutline, quietDangerButtonTokens(.08, .16, .42, .58)
	}
	b := styleButtonSize(design.Button("", variant), design.SizeMD)
	applyButtonOpticalPaddingWithMetrics(b, m, pick(icon != nil, buttonIconLeading, buttonIconNone))
	fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
	var lblEl ui.Element
	b.Label(text).Children(func() {
		ui.Row().Style(mygostyle.MinWidth(0), mygostyle.Align(mygostyle.Center), mygostyle.Gap(m.IconGap)).Children(func() {
			if icon != nil {
				design.Icon(icon).Style(mygostyle.Width(m.IconSize), mygostyle.Height(m.IconSize), mygostyle.NoShrink(true), mygostyle.TextColor(fg)).Role(ui.RoleNone)
			}
			lblEl = ui.Text(text).Style(mygostyle.FontSize(m.LabelSize), mygostyle.FontWeight(600), mygostyle.TextColor(fg), mygostyle.MinWidth(0), mygostyle.SingleLine(true)).Role(ui.RoleNone)
		})
	})
	tooltipOnParentIfTruncated(b, lblEl, text, m.LabelSize, 600)
	return b
}

var (
	reNoBreakUnit   = regexp.MustCompile(`(\d)\s+(GiB\+?|MiB\+?|KiB|TiB|GB\+?|MB|KB|TB|tok/s|B/s|ms|s|tokens|token|B)\b`)
	reNoBreakEmDash = regexp.MustCompile(`—\s+(\S)`)
)

func uiLang() string { return design.ContextLocale() }

func bindNoBreakPairs(s string) string {
	if s == "" || !strings.ContainsRune(s, ' ') {
		return s
	}
	out := reNoBreakUnit.ReplaceAllString(s, "$1\u00a0$2")
	return reNoBreakEmDash.ReplaceAllString(out, "—\u00a0$1")
}

func prettyText(s string) ui.Element {
	bound := bindNoBreakPairs(s)
	el := ui.Text(bound).Style(mygostyle.Pretty(true))
	if bound != s {
		el.Label(s)
	}
	return el
}

func balancedText(s string) ui.Element { return ui.Text(s).Style(mygostyle.Balance(true)) }

func hasDigit(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func tooltipOnParentIfTruncated(parent, textEl ui.Element, fullText string, fontSize float32, weight int) {
	design.TooltipOnParentIfTruncated(parent, textEl, fullText, fullText, design.TooltipStyleOptions{
		FontSize:   fontSize,
		FontWeight: weight,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func tooltipOnParentIfCut(parent, textEl ui.Element, displayedText, fullText string, fontSize float32) {
	design.TooltipOnParentIfTruncated(parent, textEl, displayedText, fullText, design.TooltipStyleOptions{
		FontSize:   fontSize,
		FontWeight: 400,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func hoverTooltipIfTruncated(el ui.Element, displayedText, fullText string, fontSize float32, weight int) {
	design.TooltipOnParentIfTruncated(el, el, displayedText, fullText, design.TooltipStyleOptions{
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

func vStack(gap float32, fn func()) ui.Element {
	return ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(gap)).Children(fn)
}

func vGrow(gap float32, fn func()) ui.Element {
	return ui.Column().Style(mygostyle.Grow(1), mygostyle.MinWidth(0), mygostyle.Gap(gap)).Children(fn)
}

func hRow(gap float32, fn func()) ui.Element {
	return ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(gap)).Children(fn)
}

func hWrap(gap float32, fn func()) ui.Element {
	return ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(gap)).Children(fn)
}

func hCenter(gap float32, fn func()) ui.Element {
	return ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(gap)).Children(fn)
}

func hShrink(gap float32, fn func()) ui.Element {
	return ui.Row().Style(mygostyle.NoShrink(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(gap)).Children(fn)
}

func hWrapCenter(gap float32, fn func()) ui.Element {
	return ui.Row().Style(mygostyle.Wrap(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(gap)).Children(fn)
}

func dialogActionsRow(fn func()) ui.Element {
	return ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Justify(mygostyle.End), mygostyle.Align(mygostyle.Center), mygostyle.Gap(design.TokensOf().Space.Rel.Tight)).Children(fn)
}

func staggerColumn(key string, gap float32, fn func(*design.StaggerList)) {
	list := ui.Column().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(gap))
	items := design.BeginStaggerListKeyed(key, gap)
	list.Children(func() { fn(items) })
	items.End()
}

func cardColumn(gap float32, fn func()) ui.Element {
	t := design.TokensOf()
	col := design.ApplyMaterial(ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinWidth(0), mygostyle.Gap(gap), mygostyle.Padding(t.Card.Padding)), design.MaterialCard)
	innerW := max(float32(200), containerWidth(col, 0)-t.Card.Padding*2-2)
	return col.Children(func() { withContainerWidthHint(innerW, fn) })
}

func sunkenColumn(padY, padX, gap float32, fn func()) ui.Element {
	col := cardInsetWell(ui.Column().Style(
		mygostyle.Width(mygostyle.Fill),
		mygostyle.MinWidth(0),
		mygostyle.Gap(gap),
		mygostyle.Padding(padY, padX),
	))
	return col.Children(fn)
}

func smBadge(label string, kind design.StateKind, style badgeStyle) ui.Element {
	return inlineBadge(label, kind, badgeOptions{Size: design.SizeSM, Style: style})
}

func captionNum(text string) ui.Element {
	return secondaryCaption(text).Style(mygostyle.FontFeatures("tnum"))
}

func mutedNum(text string) ui.Element {
	return tertiaryCaption(text).Style(mygostyle.FontFeatures("tnum"))
}

func truncText(text string, size float32, weight int, color mygostyle.Color, tabular bool) ui.Element {
	attrs := []mygostyle.Attr{mygostyle.FontSize(size), mygostyle.TextColor(color), mygostyle.MinWidth(0), mygostyle.SingleLine(true)}
	if weight >= 700 {
		attrs = append(attrs, mygostyle.FontWeight(mygostyle.Bold))
	} else if weight > 0 && weight != 400 {
		attrs = append(attrs, mygostyle.FontWeight(mygostyle.Weight(weight)))
	}
	if tabular {
		attrs = append(attrs, mygostyle.FontFeatures("tnum"))
	}
	el := ui.Text(text).Style(attrs...)
	design.TooltipIfTruncated(el, text, text, size, weight >= 600)
	return el
}

func miniProgressBar(ratio float64, barColor mygostyle.Color, maxW float32) ui.Element {
	t := design.TokensOf()
	clamped := max(0, min(1, ratio))
	box := ui.Box().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(4))
	if maxW > 0 {
		box.Style(mygostyle.MaxWidth(maxW))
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
