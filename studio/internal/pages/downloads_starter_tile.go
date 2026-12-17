package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func starterMetricColumnWidths(showScoreCol, showSpeedCol bool, defaultSpeedKey string) starterMetricWidths {
	t := tokens()
	valSize, lblSize := t.Type.Caption, t.Type.ShellDetail
	colW := func(minW float32, sampleVal, labelKey string) float32 {
		w := max(minW, tabularSampleWidth(sampleVal, valSize, 600))
		if labelKey != "" {
			w = max(w, tabularSampleWidth(tr(labelKey), lblSize, 400))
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

func starterRowCompact(rowW float32, onCanvas, showScoreCol, showSpeedCol bool, defaultSpeedKey string) bool {
	if compactLayout() {
		return true
	}
	if rowW <= 0 {
		return false
	}
	t := tokens()
	scale := fontScaleFactor()
	metricsW := starterMetricColumnWidths(showScoreCol, showSpeedCol, defaultSpeedKey).total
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

func styleStarterOptionCard(rowCard ui.Element, selected, onCanvas bool) {
	t := tokens()
	rad := t.Radius.Surface
	bg := pick(onCanvas, t.Color.Surface, t.Color.Sunken)
	border := pick(onCanvas || currentPreferences().HighContrast, t.Color.BorderDefault, t.Color.BorderSubtle)
	if selected {
		bg = pick(currentTheme().Dark, t.Color.Elevated, t.Color.Surface)
		rowCard.Style(style.Background(bg))
		applyAccentBorderOverlay(rowCard, t.Color.Accent, rad)
		applyShadow(rowCard, t.Elevation.MD)
		return
	}
	rowCard.Style(
		style.Background(bg),
		style.BorderWidth(1), style.BorderColor(border),
		style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong)),
		style.Pressed(style.Background(t.Color.SurfacePressed), style.BorderColor(t.Color.BorderStrong)),
	)
	if onCanvas {
		applyShadow(rowCard, t.Elevation.XS)
	}
}

func starterOptionCheckCircle(selected bool) {
	t := tokens()
	attrs := []style.Attr{style.Width(18), style.Height(18), style.Radius(t.Radius.Full), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)}
	if selected {
		attrs = append(attrs, style.Background(t.Color.Accent))
		ui.Box().Style(attrs...).Children(func() {
			design.Icon(remixicon.Check).Style(style.Width(11), style.Height(11), style.TextColor(t.Color.FgOnAccent))
		})
		return
	}
	attrs = append(attrs, style.BorderWidth(1.5), style.BorderColor(t.Color.BorderStrong))
	ui.Box().Style(attrs...)
}

func starterShowRowSummary(rowW float32, summary string, compact, installed, hasFit bool) bool {
	if summary == "" {
		return false
	}
	if !compact && installed && hasFit {
		if rowW > 0 && compactForWidth(rowW, 907) {
			return false
		}
	}
	return true
}

func (s *viewState) renderStarterOptionIdentity(rowW float32, spec starterOptionRowSpec, selected, compact bool, meta starterOptionRowMeta) starterOptionRowEls {
	t, opt := tokens(), spec.opt
	hasFit := opt.FitLevel != "" && opt.FitLevel != "fits"
	showSummary := starterShowRowSummary(rowW, meta.summary, compact, spec.installed, hasFit)
	var els starterOptionRowEls
	ui.Row().Style(style.Grow(1), style.MinWidth(220), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Children(func() {
		starterOptionCheckCircle(selected)
		modelIconBox(opt.ModelTitle+" "+emptyText(opt.Family)+" "+opt.ModelID, 36, t.Radius.Control)
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Overflow(style.ClipX), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				els.title = ui.Text(meta.title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				inlineBadge(starterTierLabel(opt.Tier), starterTierState(opt.Tier), badgeOptions{Style: badgeSoft, Size: sizeSM})
				if _, running := s.findRunningStarterService(opt); running {
					starterInlineStatus(tr("common.state.running"), stateSuccess)
				} else if spec.installed {
					starterInlineStatus(tr("downloads.badge.installed"), stateSuccess)
				}
			})
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				renderBrandEngineIcon(opt.Engine, 12, t.Color.FgSecondary)
				els.engine = secondaryCaption(meta.engineMeta).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				if hasFit {
					starterInlineStatus(deviceLabel(opt.FitLevel), starterFitState(opt.FitLevel))
				}
				if showSummary {
					els.summary = tertiaryCaption(meta.displayedSummary).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.SingleLine(true))
				}
			})
		})
	})
	return els
}

func attachStarterOptionTooltips(rowCard ui.Element, els starterOptionRowEls, meta starterOptionRowMeta) {
	t := tokens()
	var tips []string
	if isElementTextTruncated(els.title, meta.title, meta.title, t.Type.Body, 700) {
		tips = append(tips, meta.title)
	}
	if isElementTextTruncated(els.engine, meta.engineMeta, meta.engineMeta, t.Type.Caption, 400) {
		tips = append(tips, meta.engineMeta)
	}
	if els.summary.Valid() && isElementTextTruncated(els.summary, meta.displayedSummary, meta.summary, t.Type.Caption, 400) {
		tips = append(tips, meta.summary)
	}
	if len(tips) > 0 {
		studioTooltip(rowCard, strings.Join(tips, "\n"))
	}
}

func (s *viewState) starterOptionRow(spec starterOptionRowSpec) {
	t := tokens()
	selected := spec.selectedIdx != nil && *spec.selectedIdx == spec.idx
	padY, padX := pick(spec.onCanvas, t.Space.Inset.NestedX, t.Space.Inset.NestedY), pick(spec.onCanvas, t.Space.Inset.Surface, t.Space.Inset.NestedX)
	meta := buildStarterOptionRowMeta(spec.opt)
	rowCard := ui.RadioBase(bindSignal(spec.selectedIdx, true), spec.idx).Key(spec.key).Style(style.Direction(style.Vertical), style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), style.Padding(padY, padX), style.Radius(t.Radius.Surface)).
		Label(trf("downloads.starter.select_option_label", "id", spec.opt.ModelID)).Description(meta.title)
	fallbackW := estimatedContentWidth()
	if !spec.onCanvas && fallbackW > t.Card.PaddingX*2+2 {
		fallbackW -= t.Card.PaddingX*2 + 2
	}
	rowW := containerWidth(rowCard, fallbackW)
	compact := starterRowCompact(rowW, spec.onCanvas, spec.showScoreCol, spec.showSpeedCol, spec.defaultSpeedKey)
	styleStarterOptionCard(rowCard, selected, spec.onCanvas)

	var els starterOptionRowEls
	rowCard.Children(func() {
		hCenter(t.Space.Rel.Section, func() {
			els = s.renderStarterOptionIdentity(rowW, spec, selected, compact, meta)
			if !compact {
				renderStarterRowMetricColumns(spec.opt, spec.showScoreCol, spec.showSpeedCol, spec.defaultSpeedKey)
			}
		}).Style(style.Width(style.Fill))
		if compact {
			cardDivider()
			renderStarterTileMetrics(spec.opt)
		}
	})
	attachStarterOptionTooltips(rowCard, els, meta)
}

func starterInlineStatus(label string, kind stateKind) {
	t, scale := tokens(), stateScale(kind)
	ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(0, 0, 0, t.Space.Inset.ControlY)).Label(label).Children(func() {
		ui.Box().Style(style.Width(5), style.Height(5), style.NoShrink(true), style.Radius(t.Radius.Full), style.Background(scale.Solid))
		ui.Text(label).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(scale.Fg), style.SingleLine(true))
	})
}

func renderStarterRowMetricColumns(opt starterOption, showScoreCol, showSpeedCol bool, defaultSpeedKey string) {
	t := tokens()
	widths := starterMetricColumnWidths(showScoreCol, showSpeedCol, defaultSpeedKey)
	cellOrDash := func(w float32, label, val string, valColor style.Color) {
		ui.Column().Style(style.Width(w), style.NoShrink(true), style.Align(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			lblEl := ui.Text(label).Style(style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
			hoverTooltipIfTruncated(lblEl, label, label, t.Type.ShellDetail, 400)
			display := cmp.Or(val, "—")
			weight := pick(val != "", 600, 400)
			valAttrs := []style.Attr{
				style.FontSize(t.Type.Caption), style.FontFeatures("tnum"),
				style.TextColor(pick(val != "", valColor, t.Color.FgTertiary)),
				style.MinWidth(0), style.SingleLine(true),
			}
			if val != "" {
				valAttrs = append(valAttrs, style.FontWeight(600))
			}
			valEl := ui.Text(display).Style(valAttrs...)
			hoverTooltipIfTruncated(valEl, display, display, t.Type.Caption, weight)
		})
	}
	ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Children(func() {
		ui.Box().Style(style.Width(1), style.Height(28), style.NoShrink(true), style.Background(t.Color.BorderDefault))
		if showScoreCol {
			cellOrDash(widths.score, tr("downloads.starter.metric.zh_core"), starterBenchmarkScoreText(opt.Benchmark), t.Color.FgPrimary)
		}
		if showSpeedCol {
			sk, sv := starterBenchmarkSpeedText(opt.Benchmark)
			cellOrDash(widths.speed, tr(cmp.Or(sk, defaultSpeedKey)), sv, stateColor(stateSuccess))
		}
		cellOrDash(widths.download, tr("downloads.starter.metric.download"), pick(opt.EstimatedDownloadBytes > 0, formatDownloadBytes(opt.EstimatedDownloadBytes), ""), t.Color.FgPrimary)
		cellOrDash(widths.ram, tr("downloads.starter.metric.ram"), pick(opt.EstimatedRAMBytes > 0, formatDownloadBytes(opt.EstimatedRAMBytes), ""), t.Color.FgPrimary)
		cellOrDash(widths.ctx, tr("common.context"), pick(opt.RecommendedContext > 0, starterContextShort(opt.RecommendedContext), ""), t.Color.FgPrimary)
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

func (s *viewState) starterOptionTile(spec starterOptionTileSpec) {
	s.starterOptionRow(starterOptionRowSpec{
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

func renderStarterTileMetrics(opt starterOption) {
	t := tokens()
	metric := func(label, value string) {
		if value == "" {
			return
		}
		ui.Column().Style(style.Gap(t.Space.Rel.Atomic)).Children(func() {
			ui.Text(label).Style(style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
			ui.Text(value).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
		})
	}
	hWrap(t.Space.Rel.Group, func() {
		metric(tr("downloads.starter.metric.zh_core"), starterBenchmarkScoreText(opt.Benchmark))
		if speedKey, speedVal := starterBenchmarkSpeedText(opt.Benchmark); speedVal != "" {
			metric(tr(speedKey), speedVal)
		}
		if opt.EstimatedDownloadBytes > 0 {
			metric(tr("downloads.starter.metric.download"), formatDownloadBytes(opt.EstimatedDownloadBytes))
		}
		if opt.EstimatedRAMBytes > 0 {
			metric(tr("downloads.starter.metric.ram"), formatDownloadBytes(opt.EstimatedRAMBytes))
		}
		if opt.RecommendedContext > 0 {
			metric(tr("common.context"), starterContextShort(opt.RecommendedContext))
		}
	})
}

func (s *viewState) renderStarterRecommendedArgsStrip(key string, chosen starterOption) {
	collapseReveal(key+"-reveal", len(chosen.RecommendedArgs) > 0, 0, func() {
		t, argsText := tokens(), strings.Join(chosen.RecommendedArgs, " ")
		applyMaterial(ui.Row().Key(key).Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY)), materialInset).Children(func() {
			inlineBadge(tr("downloads.starter.recommended_args"), stateInfo, badgeOptions{Style: badgeSoft, Size: sizeSM})
			ui.Text(argsText).Selectable().Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.Grow(1), style.MinWidth(160))
			outlineButton(tr("common.copy")).Label(tr("downloads.starter.copy_recommended_args_label")).OnClick(func() {
				s.copyDownloadText(tr("downloads.copy_subject.recommended_args"), argsText)
				s.notify()
			})
		})
	})
}
