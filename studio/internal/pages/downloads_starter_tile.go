package pages

import (
	"cmp"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func starterAnyBenchmark(opts []starterOption) (hasScore, hasSpeed bool, speedKey string) {
	for _, opt := range opts {
		if starterBenchmarkScoreText(opt.Benchmark) != "" {
			hasScore = true
		}
		if k, v := starterBenchmarkSpeedText(opt.Benchmark); v != "" {
			hasSpeed = true
			speedKey = cmp.Or(speedKey, k)
		}
	}
	return hasScore, hasSpeed, speedKey
}

type starterMetricWidths struct {
	score    float32
	speed    float32
	download float32
	ram      float32
	ctx      float32
	total    float32
}

func starterMetricColumnWidths(c *ui.Context, showScoreCol, showSpeedCol bool, defaultSpeedKey string) starterMetricWidths {
	t := tokens(c)
	valSize, lblSize := t.Type.Caption, t.Type.ShellDetail
	colW := func(minW float32, sampleVal, labelKey string) float32 {
		w := max(minW, tabularSampleWidth(c, sampleVal, valSize, 600))
		if labelKey != "" {
			w = max(w, tabularSampleWidth(c, tr(c, labelKey), lblSize, 400))
		}
		return w
	}
	var w starterMetricWidths
	cols := 3
	if showScoreCol {
		w.score = colW(108, "120/120 (100.0%)", "downloads.starter.metric.zh_core")
		cols++
	}
	if showSpeedCol {
		w.speed = colW(96, "199.9 tok/s", defaultSpeedKey)
		cols++
	}
	w.download = colW(78, "102.4 GiB", "downloads.starter.metric.download")
	w.ram = colW(70, "102.4 GiB", "downloads.starter.metric.ram")
	w.ctx = colW(48, "128K", "common.context")
	w.total = 1 + float32(cols)*12 + w.score + w.speed + w.download + w.ram + w.ctx
	return w
}

func starterRowCompact(c *ui.Context, rowW float32, onCanvas, showScoreCol, showSpeedCol bool, defaultSpeedKey string) bool {
	if compactLayout(c) {
		return true
	}
	if rowW <= 0 {
		return false
	}
	t := tokens(c)
	scale := fontScaleFactor(c)
	metricsW := starterMetricColumnWidths(c, showScoreCol, showSpeedCol, defaultSpeedKey).total
	padX := pick(onCanvas, t.Card.PaddingX, float32(14))
	rowChromeW := padX*2 + 18 + 36 + t.Space.Rel.Group*2 + t.Space.Rel.Section + 2
	minIdentityW := float32(250) * scale
	if scale <= 1.02 {
		minIdentityW = 240
	}
	return rowW-rowChromeW-metricsW < minIdentityW
}

type starterOptionRowSpec struct {
	key             string
	opt             starterOption
	selectedIdx     *int
	idx             int
	installed       bool
	onCanvas        bool
	showScoreCol    bool
	showSpeedCol    bool
	defaultSpeedKey string
}

type starterOptionRowMeta struct {
	title, engineMeta, summary, displayedSummary string
}

type starterOptionRowEls struct {
	title, engine, summary ui.Element
}

func buildStarterOptionRowMeta(opt starterOption) starterOptionRowMeta {
	summary := ""
	if entry, ok := core.CatalogEntryByID(opt.ModelID); ok {
		summary = strings.TrimSpace(entry.Summary)
	}
	engineMeta := starterEngineDisplayLabel(opt.Engine, opt.Backend)
	if opt.Backend != "" {
		engineMeta += " · " + deviceLabel(opt.Backend)
	}
	return starterOptionRowMeta{
		title:            starterOptionTitle(opt),
		engineMeta:       engineMeta,
		summary:          summary,
		displayedSummary: "· " + summary,
	}
}

func styleStarterOptionCard(c *ui.Context, rowCard ui.Element, selected, onCanvas bool) {
	t := tokens(c)
	rad := t.Radius.Surface
	bg := pick(onCanvas, t.Color.Surface, t.Color.Sunken)
	border := pick(onCanvas || c.Preferences().HighContrast, t.Color.BorderDefault, t.Color.BorderSubtle)
	switch {
	case selected:
		bg, border = pick(c.Theme().Dark, t.Color.Elevated, t.Color.Surface), t.Color.Accent
		applyAccentBorderOverlay(rowCard, t.Color.Accent, rad)
	case rowCard.Pressed():
		bg, border = t.Color.SurfacePressed, t.Color.BorderStrong
	case rowCard.Hovered():
		bg, border = t.Color.SurfaceHover, t.Color.BorderStrong
	}
	rowCard.Background(bg)
	if !selected {
		rowCard.Border(1, border)
	}
	if selected {
		applyShadow(rowCard, t.Elevation.MD)
	} else if onCanvas {
		applyShadow(rowCard, t.Elevation.XS)
	}
}

func starterOptionCheckCircle(c *ui.Context, selected bool) {
	t := tokens(c)
	checkCircle := ui.Box(c).Size(18, 18).Radius(t.Radius.Full).AlignItems(ui.Center).Justify(ui.Center).Shrink(0)
	if selected {
		checkCircle.Background(t.Color.Accent).Children(func() {
			components.Icon(c, remixicon.Check).Size(11, 11).TextColor(t.Color.FgOnAccent)
		})
		return
	}
	checkCircle.Border(1.5, t.Color.BorderStrong)
}

func starterShowRowSummary(c *ui.Context, rowW float32, summary string, compact, installed, hasFit bool) bool {
	if summary == "" {
		return false
	}
	if !compact && installed && hasFit {
		if rowW > 0 && compactForWidth(c, rowW, 907) {
			return false
		}
	}
	return true
}

func (s *viewState) renderStarterOptionIdentity(c *ui.Context, rowW float32, spec starterOptionRowSpec, selected, compact bool, meta starterOptionRowMeta) starterOptionRowEls {
	t, opt := tokens(c), spec.opt
	hasFit := opt.FitLevel != "" && opt.FitLevel != "fits"
	showSummary := starterShowRowSummary(c, rowW, meta.summary, compact, spec.installed, hasFit)
	var els starterOptionRowEls
	ui.Row(c).Grow(1).MinWidth(220).AlignItems(ui.Center).Gap(t.Space.Rel.Group).Children(func() {
		starterOptionCheckCircle(c, selected)
		modelIconBox(c, opt.ModelTitle+" "+emptyText(opt.Family)+" "+opt.ModelID, 36, t.Radius.Control)
		ui.Column(c).Grow(1).MinWidth(0).ClipX().Gap(t.Space.Rel.Atomic).Children(func() {
			ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				els.title = ui.Text(c, meta.title).Bold().FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).MinWidth(0).SingleLine().TruncateMiddle()
				inlineBadge(c, starterTierLabel(opt.Tier), starterTierState(opt.Tier), badgeOptions{Style: badgeSoft, Size: sizeSM})
				if _, running := s.findRunningStarterService(opt); running {
					starterInlineStatus(c, tr(c, "common.state.running"), stateSuccess)
				} else if spec.installed {
					starterInlineStatus(c, tr(c, "downloads.badge.installed"), stateSuccess)
				}
			})
			ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
				renderBrandEngineIcon(c, opt.Engine, 12, t.Color.FgSecondary)
				els.engine = secondaryCaption(c, meta.engineMeta).MinWidth(0).SingleLine().TruncateMiddle()
				if hasFit {
					starterInlineStatus(c, deviceLabel(opt.FitLevel), starterFitState(opt.FitLevel))
				}
				if showSummary {
					els.summary = tertiaryCaption(c, meta.displayedSummary).Grow(1).Basis(0).MinWidth(0).SingleLine()
				}
			})
		})
	})
	return els
}

func attachStarterOptionTooltips(c *ui.Context, rowCard ui.Element, els starterOptionRowEls, meta starterOptionRowMeta) {
	t := tokens(c)
	var tips []string
	if isElementTextTruncated(c, els.title, meta.title, meta.title, t.Type.Body, 700) {
		tips = append(tips, meta.title)
	}
	if isElementTextTruncated(c, els.engine, meta.engineMeta, meta.engineMeta, t.Type.Caption, 400) {
		tips = append(tips, meta.engineMeta)
	}
	if els.summary.Valid() && isElementTextTruncated(c, els.summary, meta.displayedSummary, meta.summary, t.Type.Caption, 400) {
		tips = append(tips, meta.summary)
	}
	if len(tips) > 0 {
		studioTooltip(c, rowCard, strings.Join(tips, "\n"))
	}
}

func (s *viewState) starterOptionRow(c *ui.Context, spec starterOptionRowSpec) {
	t := tokens(c)
	selected := spec.selectedIdx != nil && *spec.selectedIdx == spec.idx
	padY, padX := pick(spec.onCanvas, t.Space.Inset.NestedX, t.Space.Inset.NestedY), pick(spec.onCanvas, t.Space.Inset.Surface, t.Space.Inset.NestedX)
	meta := buildStarterOptionRowMeta(spec.opt)
	rowCard := ui.RadioBase(c.Key(spec.key), spec.selectedIdx, spec.idx).Column().FillWidth().MinWidth(0).Gap(t.Space.Rel.Tight).
		Padding(padY, padX).Radius(t.Radius.Surface).
		Label(trf(c, "downloads.starter.select_option_label", "id", spec.opt.ModelID)).Description(meta.title)
	fallbackW := estimatedContentWidth(c)
	if !spec.onCanvas && fallbackW > t.Card.PaddingX*2+2 {
		fallbackW -= t.Card.PaddingX*2 + 2
	}
	rowW := containerWidth(c, rowCard, fallbackW)
	compact := starterRowCompact(c, rowW, spec.onCanvas, spec.showScoreCol, spec.showSpeedCol, spec.defaultSpeedKey)
	styleStarterOptionCard(c, rowCard, selected, spec.onCanvas)

	var els starterOptionRowEls
	rowCard.Children(func() {
		hCenter(c, t.Space.Rel.Section, func() {
			els = s.renderStarterOptionIdentity(c, rowW, spec, selected, compact, meta)
			if !compact {
				renderStarterRowMetricColumns(c, spec.opt, spec.showScoreCol, spec.showSpeedCol, spec.defaultSpeedKey)
			}
		}).FillWidth()
		if compact {
			cardDivider(c)
			renderStarterTileMetrics(c, spec.opt)
		}
	})
	attachStarterOptionTooltips(c, rowCard, els, meta)
}

func starterInlineStatus(c *ui.Context, label string, kind stateKind) {
	t, scale := tokens(c), stateScale(c, kind)
	ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Padding(0, 0, 0, t.Space.Inset.ControlY).Label(label).Children(func() {
		ui.Box(c).Size(5, 5).Shrink(0).Radius(t.Radius.Full).Background(scale.Solid)
		ui.Text(c, label).FontSize(t.Type.Caption).FontWeight(500).TextColor(scale.Fg).SingleLine()
	})
}

func renderStarterRowMetricColumns(c *ui.Context, opt starterOption, showScoreCol, showSpeedCol bool, defaultSpeedKey string) {
	t := tokens(c)
	widths := starterMetricColumnWidths(c, showScoreCol, showSpeedCol, defaultSpeedKey)
	cellOrDash := func(w float32, label, val string, valColor ui.Color) {
		ui.Column(c).Width(w).Shrink(0).AlignItems(ui.End).Gap(t.Space.Rel.Atomic).Children(func() {
			lblEl := ui.Text(c, label).FontSize(t.Type.ShellDetail).TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
			hoverTooltipIfTruncated(c, lblEl, label, label, t.Type.ShellDetail, 400)
			display := cmp.Or(val, "—")
			weight := pick(val != "", 600, 400)
			valEl := ui.Text(c, display).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(pick(val != "", valColor, t.Color.FgTertiary)).MinWidth(0).SingleLine()
			if val != "" {
				valEl.FontWeight(600)
			}
			hoverTooltipIfTruncated(c, valEl, display, display, t.Type.Caption, weight)
		})
	}
	ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Group).Children(func() {
		ui.Box(c).Width(1).Height(28).Shrink(0).Background(t.Color.BorderDefault)
		if showScoreCol {
			cellOrDash(widths.score, tr(c, "downloads.starter.metric.zh_core"), starterBenchmarkScoreText(opt.Benchmark), t.Color.FgPrimary)
		}
		if showSpeedCol {
			sk, sv := starterBenchmarkSpeedText(opt.Benchmark)
			cellOrDash(widths.speed, tr(c, cmp.Or(sk, defaultSpeedKey)), sv, stateColor(c, stateSuccess))
		}
		cellOrDash(widths.download, tr(c, "downloads.starter.metric.download"), pick(opt.EstimatedDownloadBytes > 0, formatDownloadBytes(opt.EstimatedDownloadBytes), ""), t.Color.FgPrimary)
		cellOrDash(widths.ram, tr(c, "downloads.starter.metric.ram"), pick(opt.EstimatedRAMBytes > 0, formatDownloadBytes(opt.EstimatedRAMBytes), ""), t.Color.FgPrimary)
		cellOrDash(widths.ctx, tr(c, "common.context"), pick(opt.RecommendedContext > 0, starterContextShort(opt.RecommendedContext), ""), t.Color.FgPrimary)
	})
}

type starterOptionTileSpec struct {
	st              *downloadsUIState
	idx             int
	opt             starterOption
	onCanvas        bool
	showScoreCol    bool
	showSpeedCol    bool
	defaultSpeedKey string
}

func (s *viewState) starterOptionTile(c *ui.Context, spec starterOptionTileSpec) {
	s.starterOptionRow(c, starterOptionRowSpec{
		key:             "starter-option-" + spec.opt.ModelID,
		opt:             spec.opt,
		selectedIdx:     &spec.st.starterChoice,
		idx:             spec.idx,
		installed:       s.isStarterOptionInstalled(spec.opt),
		onCanvas:        spec.onCanvas,
		showScoreCol:    spec.showScoreCol,
		showSpeedCol:    spec.showSpeedCol,
		defaultSpeedKey: spec.defaultSpeedKey,
	})
}

func renderStarterTileMetrics(c *ui.Context, opt starterOption) {
	t := tokens(c)
	metric := func(label, value string) {
		if value == "" {
			return
		}
		ui.Column(c).Gap(t.Space.Rel.Atomic).Children(func() {
			ui.Text(c, label).FontSize(t.Type.ShellDetail).TextColor(t.Color.FgTertiary).SingleLine()
			ui.Text(c, value).FontSize(t.Type.Caption).Bold().FontFeatures("tnum").TextColor(t.Color.FgPrimary).SingleLine()
		})
	}
	hWrap(c, t.Space.Rel.Group, func() {
		metric(tr(c, "downloads.starter.metric.zh_core"), starterBenchmarkScoreText(opt.Benchmark))
		if speedKey, speedVal := starterBenchmarkSpeedText(opt.Benchmark); speedVal != "" {
			metric(tr(c, speedKey), speedVal)
		}
		if opt.EstimatedDownloadBytes > 0 {
			metric(tr(c, "downloads.starter.metric.download"), formatDownloadBytes(opt.EstimatedDownloadBytes))
		}
		if opt.EstimatedRAMBytes > 0 {
			metric(tr(c, "downloads.starter.metric.ram"), formatDownloadBytes(opt.EstimatedRAMBytes))
		}
		if opt.RecommendedContext > 0 {
			metric(tr(c, "common.context"), starterContextShort(opt.RecommendedContext))
		}
	})
}

func (s *viewState) renderStarterRecommendedArgsStrip(c *ui.Context, key string, chosen starterOption) {
	collapseReveal(c, key+"-reveal", len(chosen.RecommendedArgs) > 0, 0, func() {
		t, argsText := tokens(c), strings.Join(chosen.RecommendedArgs, " ")
		applyMaterial(c, ui.Row(c.Key(key)).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY), materialInset).Children(func() {
			inlineBadge(c, tr(c, "downloads.starter.recommended_args"), stateInfo, badgeOptions{Style: badgeSoft, Size: sizeSM})
			ui.Text(c, argsText).Selectable().FontSize(t.Type.Caption).FontFeatures("tnum").Grow(1).MinWidth(160)
			outlineButton(c, tr(c, "common.copy")).Label(tr(c, "downloads.starter.copy_recommended_args_label")).OnClick(func() {
				s.copyDownloadText(c, tr(c, "downloads.copy_subject.recommended_args"), argsText)
			})
		})
	})
}
