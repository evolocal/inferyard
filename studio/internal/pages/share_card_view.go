package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

func renderShareCardView(spec shareCardSpec, opts shareCardOptions, onMeasured func(float32)) {
	dark := resolveShareCardDark(opts.ThemeMode, opts.StudioDark)
	pal, th, portrait := deriveShareCardPalette(opts.Accent, dark), shareCardThemeFor(opts.Accent, dark), opts.Ratio == shareRatioPortrait
	loc := cmp.Or(opts.Locale, l10n.CurrentLocale())
	spec, metric := prepareShareCard(spec, opts, loc)
	themedAttrs := []s.Attr{s.Width(s.Fill), s.Background(pal.bg)}
	if onMeasured == nil {
		themedAttrs = append(themedAttrs, s.Height(s.Fill))
	}
	ui.Themed(th).Style(themedAttrs...).Children(func() {
		t := design.TokensOf()
		padTop := pick(portrait, t.Space.Scale.S7, t.Space.Scale.S8)
		padBottom := pick(portrait, t.Space.Inset.Page, t.Space.Scale.S7)
		padH := pick(portrait, t.Space.Inset.Page, t.Space.Scale.S9)
		rootAttrs := []s.Attr{
			s.Width(s.Fill), s.Background(pal.bg), s.TextColor(pal.ink),
			s.Padding(padTop, padH, padBottom, padH), s.Gap(t.Space.Rel.Chapter),
		}
		if portrait {
			rootAttrs = append(rootAttrs, s.MinHeight(636), s.Justify(s.SpaceBetween))
		}
		root := ui.Column().Lang(loc).Style(rootAttrs...)
		root.Draw(func(_ *ui.Painter, r ui.Rect) {
			if onMeasured != nil && r.H > 0 {
				onMeasured(r.Y + r.H)
			}
		})
		root.Children(func() {
			renderShareCardHeader(pal, spec, opts, loc, portrait)
			switch opts.Template {
			case shareTemplatePareto:
				drawParetoScatterChart(pal, spec.Entries, loc, metric, portrait)
			case shareTemplateSingle:
				renderShareCardSingle(pal, spec, loc, portrait)
			case shareTemplateLeaderboard:
				renderShareCardLeaderboard(pal, spec, metric, portrait)
			default:
				renderShareCardQwenGrid(pal, spec, loc, portrait)
			}
			renderShareCardFooter(pal, spec, loc)
		})
	})
}

func renderShareCardHeader(pal shareCardPalette, spec shareCardSpec, opts shareCardOptions, loc string, portrait bool) {
	t := design.TokensOf()
	titleSize := pick(portrait, float32(22), float32(26))
	showBrand := opts.Template == shareTemplateSingle && len(spec.Entries) > 0
	titleBlock := func() {
		hCenter(t.Space.Rel.Group, func() {
			if showBrand {
				shareCardBrandBox(44, 11, 26, spec.Entries[0].BrandHint, pal)
			}
			ui.Column().Style(s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)).Children(func() {
				if spec.Kicker != "" {
					ui.Text(spec.Kicker).Style(s.FontWeight(700), s.FontSize(12), s.LetterSpacing(0.3), s.TextColor(pal.accent), s.SingleLine(true))
				}
				title, sub := spec.Title, spec.Subtitle
				if showBrand {
					title, sub = spec.Entries[0].Name, cmp.Or(spec.Entries[0].Subtitle, sub)
				}
				balancedText(title).Style(s.FontWeight(750), s.FontSize(titleSize), s.TextColor(pal.ink), s.MaxLines(2)).TruncateMiddle()
				if sub != "" {
					ui.Text(sub).Style(s.FontSize(13), s.FontFeatures("tnum"), s.TextColor(pal.muted), s.SingleLine(true)).TruncateMiddle()
				}
			})
		}).Style(s.MinWidth(0))
	}
	hwText := shareCardHardwareText(spec, opts)
	if portrait {
		vStack(t.Space.Rel.Tight, func() {
			titleBlock()
			if hwText != "" {
				ui.Text(hwText).Style(s.FontSize(12), s.FontWeight(500), s.FontFeatures("tnum"), s.TextColor(pal.muted), s.SingleLine(true)).TruncateMiddle()
			}
		})
		return
	}
	ui.Row().Style(s.Width(s.Fill), s.Align(s.End), s.Justify(s.SpaceBetween), s.Gap(t.Space.Rel.Section)).Children(func() {
		ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(titleBlock)
		if hwText != "" {
			ui.Text(hwText).Style(s.FontSize(12.5), s.FontWeight(500), s.FontFeatures("tnum"), s.TextColor(pal.muted), s.MaxWidth(360), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
		}
	})
}

func renderShareCardFooter(pal shareCardPalette, spec shareCardSpec, loc string) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Group, func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(pal.rule))
		ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(t.Space.Rel.Group)).Children(func() {
			hCenter(t.Space.Rel.Tight, func() {
				ui.Box().Style(s.Width(18), s.Height(18), s.NoShrink(true), s.Radius(5), s.Background(pal.ink), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					ui.Text("IY").Style(s.FontWeight(800), s.FontSize(9), s.TextColor(pal.bg), s.SingleLine(true))
				})
				ui.Text(joinNonEmptyParts(l10n.T(loc, "share_card.footer.brand"), spec.BundleLabel)).Style(s.FontWeight(600), s.FontSize(12.5), s.TextColor(pal.muted), s.MinWidth(0), s.Shrink(1), s.SingleLine(true)).TruncateMiddle()
			}).Style(s.MinWidth(0), s.Shrink(1))
			ui.Text(spec.DateLabel).Style(s.FontSize(12.5), s.FontFeatures("tnum"), s.TextColor(pal.faint), s.MinWidth(0), s.Shrink(1), s.SingleLine(true)).TruncateMiddle()
		})
	})
}

func buildQwenPanels(loc string, entries []shareCardEntry) (metrics, categories []qwenMetricPanel) {
	addIfAny := func(panel qwenMetricPanel, minCeil float64, extract func(shareCardEntry) *float64) {
		panel.Values = make([]*float64, len(entries))
		var maxV float64
		var hasValue bool
		for i, e := range entries {
			if v := extract(e); v != nil {
				panel.Values[i], maxV, hasValue = v, max(maxV, *v), true
			}
		}
		if !hasValue {
			return
		}
		if panel.Max == 0 {
			panel.Max, panel.Ticks = niceAxisScale(maxV, minCeil)
		}
		panel.Format = formatQwenDecimal
		metrics = append(metrics, panel)
	}
	speedUnit := l10n.T(loc, "share_card.unit.tps_higher")
	addIfAny(qwenMetricPanel{
		Title: l10n.T(loc, "common.metric.score"), Subtitle: l10n.T(loc, "share_card.unit.score_pct"),
		Max: 100, Ticks: []float64{100, 75, 50, 25},
	}, 0, func(e shareCardEntry) *float64 { return e.ScorePct })
	addIfAny(qwenMetricPanel{Title: l10n.T(loc, "common.metric.decode_speed"), Subtitle: speedUnit},
		10, func(e shareCardEntry) *float64 { return e.DecodeTPS })
	addIfAny(qwenMetricPanel{Title: l10n.T(loc, "common.metric.output_throughput"), Subtitle: speedUnit},
		10, func(e shareCardEntry) *float64 { return e.OutputTPS })
	addIfAny(qwenMetricPanel{Title: l10n.T(loc, "common.metric.process_memory"), Subtitle: l10n.T(loc, "share_card.unit.gib_lower")},
		8, func(e shareCardEntry) *float64 { return e.PeakMemGiB })

	categories = buildQwenCategoryPanels(entries)
	if len(metrics) < 4 || len(categories) == 0 {
		addIfAny(qwenMetricPanel{Title: l10n.T(loc, "common.metric.median_latency"), Subtitle: l10n.T(loc, "share_card.unit.sec_lower")},
			1, func(e shareCardEntry) *float64 { return e.LatencyP50Sec })
	}
	return metrics, categories
}

func formatQwenDecimal(v float64) string { return fmt.Sprintf("%.1f", v) }

func buildQwenCategoryPanels(entries []shareCardEntry) []qwenMetricPanel {
	type group struct {
		label  string
		total  int64
		mixed  bool
		scores []shareCardCategory
	}
	byID := make(map[string]*group)
	var ordered []*group
	for i, e := range entries {
		for _, cat := range e.Categories {
			if cat.Total <= 0 {
				continue
			}
			g := byID[cat.ID]
			if g == nil {
				g = &group{label: cat.Label, total: cat.Total, scores: make([]shareCardCategory, len(entries))}
				byID[cat.ID] = g
				ordered = append(ordered, g)
			}
			g.scores[i] = cat
			g.mixed = g.mixed || cat.Total != g.total
		}
	}
	var panels []qwenMetricPanel
	for _, g := range ordered {
		panel := qwenMetricPanel{
			Title: g.label, Subtitle: fmt.Sprintf("/ %d", g.total), Max: float64(g.total),
			Values: make([]*float64, len(entries)), Format: func(v float64) string { return fmt.Sprintf("%.0f", v) },
		}
		if g.mixed {
			panel.Subtitle, panel.Max, panel.Format = "%", 100, formatQwenDecimal
		}
		for i, cat := range g.scores {
			if cat.Total <= 0 {
				continue
			}
			value := float64(cat.Passed)
			if g.mixed {
				value = value * 100 / float64(cat.Total)
			}
			panel.Values[i] = &value
		}
		panels = append(panels, panel)
	}
	return panels
}

func renderShareCardQwenGrid(pal shareCardPalette, spec shareCardSpec, loc string, portrait bool) {
	t := design.TokensOf()
	entries := spec.Entries
	if len(entries) == 0 {
		return
	}
	if len(entries) == 2 {
		pal.bars[1] = pal.bars[3]
	}
	if portrait {
		renderShareCardLegend(pal, entries, portrait)
	}
	metrics, categories := buildQwenPanels(loc, entries)
	if len(metrics) > 0 {
		cols := len(metrics)
		if portrait {
			cols = min(2, cols)
		}
		ui.Box().Style(s.Width(s.Fill), s.Columns(s.Repeat(cols, s.Fr(1))), s.Gap(t.Space.Rel.Chapter)).Children(func() {
			for _, panel := range metrics {
				drawQwenMetricPanel(pal, panel, entries, loc, false)
			}
		})
	}
	if len(categories) > 0 {
		cols := min(len(categories), pick(portrait, 3, 6))
		first := categories[0]
		commonMax := first.Subtitle != "%"
		for _, panel := range categories[1:] {
			commonMax = commonMax && panel.Subtitle == first.Subtitle
		}
		vStack(t.Space.Rel.Section, func() {
			ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(pal.rule))
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Text(l10n.T(loc, "share_card.section.categories")).Style(s.FontSize(16), s.FontWeight(700), s.TextColor(pal.ink))
				if commonMax {
					ui.Text(l10n.Tf(loc, "share_card.section.categories_max", "max", int64(first.Max))).Style(s.FontSize(12), s.TextColor(pal.muted))
				}
			})
			ui.Box().Style(s.Width(s.Fill), s.Columns(s.Repeat(cols, s.Fr(1))), s.Gap(t.Space.Scale.S5)).Children(func() {
				for _, panel := range categories {
					if commonMax {
						panel.Subtitle = ""
					}
					drawQwenMetricPanel(pal, panel, entries, loc, true)
				}
			})
		})
	}
	if !portrait {
		renderShareCardLegend(pal, entries, portrait)
	}
}

func renderShareCardLegend(pal shareCardPalette, entries []shareCardEntry, portrait bool) {
	t := design.TokensOf()
	cols := min(len(entries), pick(portrait, 2, 4))
	ui.Box().Style(s.Width(s.Fill), s.Columns(s.Repeat(cols, s.Fr(1))), s.Gap(t.Space.Rel.Section)).Children(func() {
		for i, e := range entries {
			ui.Row().Style(s.Gap(t.Space.Rel.Tight), s.MinWidth(0)).Children(func() {
				ui.Box().Style(s.Width(18), s.Height(9), s.Margin(t.Space.Rel.Atomic, 0, 0, 0), s.Radius(3), s.NoShrink(true), s.Background(pal.bars[i]))
				ui.Column().Style(s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)).Children(func() {
					balancedText(e.Name).Style(s.FontSize(13.5), s.FontWeight(s.Weight(pick(e.Hero, 700, 600))), s.TextColor(pal.ink), s.MaxLines(3)).TruncateMiddle()
					if e.Subtitle != "" {
						ui.Text(e.Subtitle).Style(s.FontSize(11.5), s.TextColor(pal.muted), s.MaxLines(2)).TruncateMiddle()
					}
				})
			})
		}
	})
}

func drawShareCardBrandIcon(p *ui.Painter, iconRect ui.Rect, brandHint string, monoColor s.Color) {
	svg, mono := resolveBrandModelIcon(brandHint)
	if svg == nil {
		return
	}
	if mono {
		p.Icon(svg, iconRect, monoColor)
		return
	}
	p.Image(svg, iconRect, ui.Contain)
}

func shareCardBrandBox(size, radius, iconSize float32, brandHint string, pal shareCardPalette) {
	ui.Box().Style(s.Width(size), s.Height(size), s.Radius(radius), s.Background(pal.soft), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Draw(func(p *ui.Painter, r ui.Rect) {
		ox := (r.W - iconSize) / 2
		oy := (r.H - iconSize) / 2
		drawShareCardBrandIcon(p, ui.Rect{X: r.X + ox, Y: r.Y + oy, W: iconSize, H: iconSize}, brandHint, pal.ink)
	})
}
