package pages

import (
	"cmp"
	"fmt"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

func renderShareCardView(c *ui.Context, spec shareCardSpec, opts shareCardOptions, onMeasured func(float32)) {
	dark := resolveShareCardDark(opts.ThemeMode, opts.StudioDark)
	pal, th, portrait := deriveShareCardPalette(opts.Accent, dark), shareCardThemeFor(opts.Accent, dark), opts.Ratio == shareRatioPortrait
	loc := cmp.Or(opts.Locale, l10n.CurrentLocale())
	spec, metric := prepareShareCard(spec, opts, loc)
	ui.Themed(c, th).FillWidth().Children(func() {
		t := tokens(c)
		padTop := pick(portrait, t.Space.Scale.S7, t.Space.Scale.S8)
		padBottom := pick(portrait, t.Space.Inset.Page, t.Space.Scale.S7)
		padH := pick(portrait, t.Space.Inset.Page, t.Space.Scale.S9)
		root := ui.Column(c).Lang(loc).FillWidth().Background(pal.bg).TextColor(pal.ink).
			Padding(padTop, padH, padBottom, padH).Gap(t.Space.Rel.Chapter)
		if portrait {
			root.MinHeight(636).Justify(ui.SpaceBetween)
		}
		root.Draw(func(_ *ui.Painter, r ui.Rect) {
			if onMeasured != nil && r.H > 0 {
				onMeasured(r.Y + r.H)
			}
		})
		root.Children(func() {
			renderShareCardHeader(c, pal, spec, opts, loc, portrait)
			switch opts.Template {
			case shareTemplatePareto:
				drawParetoScatterChart(c, pal, spec.Entries, loc, metric, portrait)
			case shareTemplateSingle:
				renderShareCardSingle(c, pal, spec, loc, portrait)
			case shareTemplateLeaderboard:
				renderShareCardLeaderboard(c, pal, spec, metric, portrait)
			default:
				renderShareCardQwenGrid(c, pal, spec, loc, portrait)
			}
			renderShareCardFooter(c, pal, spec, loc)
		})
	})
}

func renderShareCardHeader(c *ui.Context, pal shareCardPalette, spec shareCardSpec, opts shareCardOptions, loc string, portrait bool) {
	t := tokens(c)
	titleSize := pick(portrait, float32(22), float32(26))
	showBrand := opts.Template == shareTemplateSingle && len(spec.Entries) > 0
	titleBlock := func() {
		hCenter(c, t.Space.Rel.Group, func() {
			if showBrand {
				shareCardBrandBox(c, 44, 11, 26, spec.Entries[0].BrandHint, pal)
			}
			ui.Column(c).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
				if spec.Kicker != "" {
					ui.Text(c, spec.Kicker).FontWeight(700).FontSize(12).LetterSpacing(0.3).TextColor(pal.accent).SingleLine()
				}
				title, sub := spec.Title, spec.Subtitle
				if showBrand {
					title, sub = spec.Entries[0].Name, cmp.Or(spec.Entries[0].Subtitle, sub)
				}
				balancedText(c, title).FontWeight(750).FontSize(titleSize).TextColor(pal.ink).MaxLines(2).TruncateMiddle()
				if sub != "" {
					ui.Text(c, sub).FontSize(13).FontFeatures("tnum").TextColor(pal.muted).SingleLine().TruncateMiddle()
				}
			})
		}).MinWidth(0)
	}
	hwText := shareCardHardwareText(spec, opts)
	if portrait {
		vStack(c, t.Space.Rel.Tight, func() {
			titleBlock()
			if hwText != "" {
				ui.Text(c, hwText).FontSize(12).FontWeight(500).FontFeatures("tnum").TextColor(pal.muted).SingleLine().TruncateMiddle()
			}
		})
		return
	}
	ui.Row(c).FillWidth().AlignItems(ui.End).Justify(ui.SpaceBetween).Gap(t.Space.Rel.Section).Children(func() {
		ui.Box(c).Grow(1).MinWidth(0).Children(titleBlock)
		if hwText != "" {
			ui.Text(c, hwText).FontSize(12.5).FontWeight(500).FontFeatures("tnum").TextColor(pal.muted).MaxWidth(360).MinWidth(0).SingleLine().TruncateMiddle()
		}
	})
}

func renderShareCardFooter(c *ui.Context, pal shareCardPalette, spec shareCardSpec, loc string) {
	t := tokens(c)
	vStack(c, t.Space.Rel.Group, func() {
		ui.Box(c).FillWidth().Height(1).Background(pal.rule)
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(t.Space.Rel.Group).Children(func() {
			hCenter(c, t.Space.Rel.Tight, func() {
				ui.Box(c).Size(18, 18).Shrink(0).Radius(5).Background(pal.ink).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					ui.Text(c, "IY").FontWeight(800).FontSize(9).TextColor(pal.bg).SingleLine()
				})
				ui.Text(c, joinNonEmptyParts(l10n.T(loc, "share_card.footer.brand"), spec.BundleLabel)).FontWeight(600).FontSize(12.5).TextColor(pal.muted).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
			}).MinWidth(0).Shrink(1)
			ui.Text(c, spec.DateLabel).FontSize(12.5).FontFeatures("tnum").
				TextColor(pal.faint).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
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

func renderShareCardQwenGrid(c *ui.Context, pal shareCardPalette, spec shareCardSpec, loc string, portrait bool) {
	t := tokens(c)
	entries := spec.Entries
	if len(entries) == 0 {
		return
	}
	if len(entries) == 2 {
		pal.bars[1] = pal.bars[3]
	}
	if portrait {
		renderShareCardLegend(c, pal, entries, portrait)
	}
	metrics, categories := buildQwenPanels(loc, entries)
	if len(metrics) > 0 {
		cols := len(metrics)
		if portrait {
			cols = min(2, cols)
		}
		ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Rel.Chapter).Children(func() {
			for _, panel := range metrics {
				drawQwenMetricPanel(c, pal, panel, entries, loc, false)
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
		vStack(c, t.Space.Rel.Section, func() {
			ui.Box(c).FillWidth().Height(1).Background(pal.rule)
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, l10n.T(loc, "share_card.section.categories")).FontSize(16).FontWeight(700).TextColor(pal.ink)
				if commonMax {
					ui.Text(c, l10n.Tf(loc, "share_card.section.categories_max", "max", int64(first.Max))).FontSize(12).TextColor(pal.muted)
				}
			})
			ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Scale.S5).Children(func() {
				for _, panel := range categories {
					if commonMax {
						panel.Subtitle = ""
					}
					drawQwenMetricPanel(c, pal, panel, entries, loc, true)
				}
			})
		})
	}
	if !portrait {
		renderShareCardLegend(c, pal, entries, portrait)
	}
}

func renderShareCardLegend(c *ui.Context, pal shareCardPalette, entries []shareCardEntry, portrait bool) {
	t := tokens(c)
	cols := min(len(entries), pick(portrait, 2, 4))
	ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Rel.Section).Children(func() {
		for i, e := range entries {
			ui.Row(c).Gap(t.Space.Rel.Tight).MinWidth(0).Children(func() {
				ui.Box(c).Size(18, 9).Margin(t.Space.Rel.Atomic, 0, 0, 0).Radius(3).Shrink(0).Background(pal.bars[i])
				ui.Column(c).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
					balancedText(c, e.Name).FontSize(13.5).FontWeight(pick(e.Hero, 700, 600)).TextColor(pal.ink).MaxLines(3).TruncateMiddle()
					if e.Subtitle != "" {
						ui.Text(c, e.Subtitle).FontSize(11.5).TextColor(pal.muted).MaxLines(2).TruncateMiddle()
					}
				})
			})
		}
	})
}

func drawShareCardBrandIcon(p *ui.Painter, iconRect ui.Rect, brandHint string, monoColor ui.Color) {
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

func shareCardBrandBox(c *ui.Context, size, radius, iconSize float32, brandHint string, pal shareCardPalette) {
	ui.Box(c).Size(size, size).Radius(radius).Background(pal.soft).Shrink(0).
		AlignItems(ui.Center).Justify(ui.Center).Draw(func(p *ui.Painter, r ui.Rect) {
		ox := (r.W - iconSize) / 2
		oy := (r.H - iconSize) / 2
		drawShareCardBrandIcon(p, ui.Rect{X: r.X + ox, Y: r.Y + oy, W: iconSize, H: iconSize}, brandHint, pal.ink)
	})
}
