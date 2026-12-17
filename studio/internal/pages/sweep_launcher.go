package pages

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type sweepPreviewCache struct {
	selectionKey string
	plan         *core.SweepPlan
	axes         []core.SweepAxis
}

func (s *viewState) sweepSelection(c *ui.Context) bool {
	if s.speed == nil || !s.speed.sweep || s.sweepState().mode == sweepModeCombo {
		return false
	}
	s.syncSweepSelection()
	l := s.sweepState()
	family := s.serviceParamsEngineFamily(s.engine)
	if s.engine != "" && len(core.SweepAxesForFamily(family)) == 0 {
		compactNotice(c, stateWarning, tr(c, "sweep.block.engine_unsupported"))
		return true
	}

	previewCache := s.renderSweepBaseBox(c, family)
	model, hasModel := s.findModelAsset(s.model)
	renderSweepAxisSection(c, sweepAxisSectionSpec{
		title: tr(c, "sweep.section.axes"), family: family,
		values: l.values, custom: l.customValues, model: model, hasModel: hasModel,
	})
	s.refreshSweepPlan()
	s.sweepPreview(c, previewCache)
	s.sweepStartRow(c)
	return true
}

func (s *viewState) renderSweepBaseBox(c *ui.Context, family string) *sweepPreviewCache {
	l, t := s.sweepState(), tokens(c)
	baseBox := sweepSectionFrame(c, "sweep-base-box").Transition(sizeHeightTransition(c))
	previewCache := ui.Local(baseBox, "sweep-preview-cache", func() sweepPreviewCache { return sweepPreviewCache{} })
	baseBox.Children(func() {
		sweepSectionHeader(c, tr(c, "sweep.section.base"),
			func() { components.Icon(c, remixicon.Settings).Size(14, 14).TextColor(t.Color.FgSecondary).Shrink(0) },
			func() { s.renderSweepFixedSlotBadge(c, family) })
		cardDivider(c)
		vStack(c, t.Space.Rel.Group, func() {
			prevTier := l.tier
			segmentedField(c, tr(c, "sweep.tier.label"), "", &l.tier, []components.NativeSelectOption[string]{
				{Value: "", Label: tr(c, "sweep.tier.none")},
				{Value: serviceParamsTierBalanced, Label: tr(c, "services.params.tier.balanced")},
				{Value: serviceParamsTierMemory, Label: tr(c, "services.params.tier.memory")},
				{Value: serviceParamsTierThroughput, Label: tr(c, "services.params.tier.throughput")},
			})
			if l.tier != prevTier {
				s.applySweepTier(l.tier)
			}
			s.renderSweepBaseFields(c)
			cardDivider(c)
			s.sweepReasoningModeView(c)
		}).Padding(t.Space.Inset.NestedX)
	})
	return previewCache
}

func (s *viewState) sweepReasoningModeView(c *ui.Context) {
	t := tokens(c)
	ui.Column(c.Key("sweep-reasoning-mode")).FillWidth().Gap(0).Children(func() {
		s.reasoningModeView(c)
		collapseRevealPadded(c, "sweep-reasoning-measure-only", s.effectiveReasoningMode() != core.ReasoningModeOn, collapseSpacing{Top: t.Space.Inset.ControlY}, func() {
			secondaryCaption(c, tr(c, pick(s.sweepState().mode == sweepModeCombo, "sweep.combo.measure_only", "sweep.measure_only")))
		})
	})
}

func (s *viewState) renderSweepFixedSlotBadge(c *ui.Context, family string) {
	t := tokens(c)
	labelKey, fixedVal, ok := sweepFixedSlotInfoFor(contextLocale(c), family, s.sweepBaseRequest())
	if !ok {
		return
	}
	hWrapCenter(c.Key("sweep-fixed-slot"), t.Space.Rel.Atomic, func() {
		fixedText := tr(c, labelKey) + ": " + fixedVal
		fixedEl := captionNum(c, fixedText).MinWidth(0).SingleLine()
		studioTooltipIfTruncated(c, fixedEl, fixedText, fixedText, t.Type.Caption, false)
		smBadge(c, tr(c, "sweep.fixed.readonly_badge"), stateNeutral, badgeOutline)
	}).MaxWidthPercent(100)
}

func (s *viewState) renderSweepBaseFields(c *ui.Context) {
	l, t := s.sweepState(), tokens(c)
	presetOpts := []components.NativeSelectOption[string]{{Value: "", Label: tr(c, "sweep.base.default")}}
	for _, p := range s.lookupServicePresets(s.model, s.engine) {
		if name := strings.TrimSpace(p.PresetName); name != "" {
			presetOpts = append(presetOpts, components.NativeSelectOption[string]{Value: name, Label: name})
		}
	}
	prevPreset := l.presetChoice
	ui.Grid(c).FillWidth().Columns(pick(compactLayout(c), 1, 2)).Gap(t.Space.Rel.Group).Children(func() {
		selectField(c, tr(c, "sweep.base.label"), "", &l.presetChoice, presetOpts)
		monoField(c, tr(c, "sweep.speed_floor.label"), "", "20", "", &l.speedFloor)
		monoField(c, tr(c, "sweep.base.context_label"), "", tr(c, "sweep.base.context_placeholder"), "", &l.baseContext)
		monoField(c, tr(c, "sweep.base.extra_args_label"), "", tr(c, "sweep.base.extra_args_placeholder"), "", &l.baseExtraArgs)
	})
	if l.presetChoice != prevPreset {
		l.baseContext, l.confirmServices = "", nil
	}
}

func sweepPlanHasItems(plan *core.SweepPlan) bool {
	return plan != nil && len(plan.Items) > 0
}

func (s *viewState) resolveSweepPreviewPlan(cache *sweepPreviewCache) (*core.SweepPlan, []core.SweepAxis, bool) {
	l := s.sweepState()
	if l.planErr == nil && sweepPlanHasItems(l.plan) {
		axes := s.sweepAxes()
		if cache != nil {
			cache.selectionKey, cache.plan, cache.axes = l.selectionKey, l.plan, axes
		}
		return l.plan, axes, false
	}
	if cache == nil {
		return nil, nil, false
	}
	hasInput := hasAnySweepAxisInput(l.values, l.customValues)
	sameSelection := cache.selectionKey == l.selectionKey
	if l.planErr == nil && hasInput && sameSelection && sweepPlanHasItems(cache.plan) {
		return cache.plan, cache.axes, true
	}
	if !sameSelection || !hasInput {
		cache.plan, cache.axes = nil, nil
	}
	return nil, nil, false
}

func (s *viewState) sweepPreview(c *ui.Context, cache *sweepPreviewCache) {
	t := tokens(c)
	plan, axes, stale := s.resolveSweepPreviewPlan(cache)
	var items []core.SweepPlanItem
	summary := ""
	if sweepPlanHasItems(plan) {
		items = plan.Items
		pending := sweepPendingCount(plan)
		summary = trf(c, "sweep.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending)
		if eta, ok := s.sweepEstimatedDuration(pending); ok {
			summary += " · " + trf(c, "sweep.preview.eta", "duration", formatDurationFor(contextLocale(c), eta))
		}
	}
	renderSweepPreviewBlock(c, sweepPreviewBlockSpec{
		revealKey: "sweep-preview-reveal", previewKey: "sweep-preview", rowKeyPrefix: "sweep-row-",
		summary: summary, stale: stale, items: items,
		bodyFn: func(it core.SweepPlanItem, textColor ui.Color) {
			parts := make([]string, 0, len(axes))
			for _, axis := range axes {
				parts = append(parts, sweepAxisLabelFor(c, axis.Field)+": "+sweepValueSummaryFor(c, axis.Field, it.Values[axis.Field]))
			}
			ui.Text(c, strings.Join(parts, " · ")).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(textColor).Grow(1).MinWidth(120)
		},
	})
}

func (s *viewState) sweepStartRow(c *ui.Context) {
	l, t, active := s.sweepState(), tokens(c), s.activeSweepID()
	reason := ""
	if active == "" {
		reason = pick(l.mode == sweepModeCombo, s.sweepComboBlockReason(), s.sweepStartBlockReason())
	}
	showActive, showConfirm := active != "", active == "" && len(l.confirmServices) > 0
	collapseReveal(c, "sweep-start-active", showActive, 0, func() {
		r := s.sweepResultUI()
		noticeBanner(c, noticeBannerOptions{
			Key: "sweep-start-active-notice", Kind: stateInfo, Size: bannerCompact, Message: tr(c, "sweep.active.running"), NoTransition: true,
			Actions: func() {
				if _, ok := s.findSweepRecord(active); ok {
					outlineButton(c, tr(c, "sweep.action.view_progress")).OnClick(func() { s.openSweep(active) })
				}
				outlineButton(c, tr(c, "sweep.action.cancel")).Disabled(r.cancellingID == active).OnClick(func() { s.cancelSweep(active) })
			},
		})
	})
	compactNoticeReveal(c, "sweep-start-reason", !showActive && reason != "", 0, stateWarning, reason)
	collapseReveal(c, "sweep-start-confirm", showConfirm, 0, func() {
		noticeBanner(c, noticeBannerOptions{
			Key: "sweep-start-confirm-notice", Kind: stateWarning, Size: bannerCompact, NoTransition: true,
			Message: trf(c, "sweep.confirm.services", "services", strings.Join(l.confirmServices, ", ")),
			Actions: func() {
				outlineButton(c, tr(c, "common.cancel")).OnClick(func() { l.confirmServices = nil })
				primaryButton(c, tr(c, "sweep.confirm.stop_and_start")).Disabled(reason != "").OnClick(func() { s.startSweep(true) })
			},
		})
	})
	s.renderBenchmarkProcessInterference(c, "sweep-process-interference", !showActive && !showConfirm)
	collapseReveal(c, "sweep-start-submit", !showActive && !showConfirm, t.Space.Rel.Group, func() {
		cardDivider(c)
		ui.Row(c).FillWidth().Justify(ui.End).AlignItems(ui.Center).Children(func() {
			leadingIconButton(c, components.ButtonPrimary, remixicon.Play, tr(c, "sweep.action.start")).Disabled(reason != "").OnClick(func() { s.startSweep(false) })
		})
	})
}

func (s *viewState) activeSweepID() string {
	if s.service == nil {
		return ""
	}
	return s.service.ActiveSweepID()
}

func (s *viewState) startSweep(stopRunning bool) {
	l := s.sweepState()
	floor, ok := parseSweepSpeedFloor(l.speedFloor)
	if !ok {
		return
	}
	var confirmed []string
	if stopRunning {
		confirmed = slices.Clone(l.confirmServices)
	}
	if l.mode == sweepModeCombo {
		s.startSweepCombo(floor, confirmed, stopRunning)
		return
	}
	axes, axisErr := s.sweepAxesAndError()
	if axisErr != "" || len(axes) == 0 {
		return
	}
	s.submitSweep(core.SweepStartRequest{
		Base: s.sweepBaseRequest(), Axes: axes, ReasoningMode: s.effectiveReasoningMode(),
		SpeedFloorTPS: floor, StopRunningServices: stopRunning, ConfirmedStopServices: confirmed,
	})
}

func (s *viewState) submitSweep(req core.SweepStartRequest) {
	if s.service == nil {
		return
	}
	l := s.sweepState()
	if s.remoteView() {
		req.NodeID = s.activeNodeID()
	}
	ctx := s.ctx
	s.work(func() (string, *core.ApiError) {
		rec, e := s.service.StartSweep(ctx, req)
		if e != nil && e.Code == "conflict" && e.Details["reason"] == "sweep_services_running" {
			services, _ := e.Details["services"].([]string)
			s.updateView(func() { l.confirmServices = slices.Clone(services) })
			return "", nil
		}
		if e == nil {
			s.updateView(func() {
				l.confirmServices = nil
				s.upsertSweepRecord(rec)
				s.openSweep(rec.ID)
			})
			return l10n.TR("sweep.toast.started"), nil
		}
		return "", e
	})
}

type sweepAssetCheckSpec struct {
	key       string
	a11yLabel string
	title     string
	checked   *bool
	leading   func()
	trailing  func()
}

func sweepAssetCheckRow(c *ui.Context, spec sweepAssetCheckSpec) {
	t := tokens(c)
	row := ui.CheckboxBase(c.Key(spec.key), spec.checked).Label(spec.a11yLabel).FillWidth().AlignItems(ui.Center).
		Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.Control)
	applySweepSelectableStyle(c, row, *spec.checked, t.Color.BorderDefault, t.Color.BorderSubtle)
	var txt ui.Element
	row.Children(func() {
		sweepCheckIndicator(c, *spec.checked)
		if spec.leading != nil {
			spec.leading()
		}
		txt = ui.Text(c, spec.title).FontSize(t.Type.Caption).TextColor(pick(*spec.checked, t.Color.FgPrimary, t.Color.FgSecondary)).SingleLine().TruncateMiddle().Grow(1).MinWidth(0)
		if *spec.checked {
			txt.Bold()
		}
		if spec.trailing != nil {
			spec.trailing()
		}
	})
	tooltipOnParentIfTruncated(c, row, txt, spec.title, t.Type.Caption, pick(*spec.checked, 700, 400))
}

type sweepPreviewBlockSpec struct {
	revealKey    string
	previewKey   string
	rowKeyPrefix string
	summary      string
	stale        bool
	items        []core.SweepPlanItem
	bodyFn       func(core.SweepPlanItem, ui.Color)
}

func renderSweepPreviewBlock(c *ui.Context, spec sweepPreviewBlockSpec) {
	t := tokens(c)
	collapseReveal(c, spec.revealKey, len(spec.items) > 0, 0, func() {
		render := func() {
			renderSweepPlanPreview(c, spec.previewKey, spec.summary, len(spec.items), func(i int) {
				it := spec.items[i]
				excluded := it.Status == core.SweepItemExcluded
				hWrap(c.Key(fmt.Sprintf("%s%d", spec.rowKeyPrefix, it.Index)), t.Space.Rel.Tight, func() {
					ui.Box(c).Width(28).Shrink(0).Children(func() { mutedNum(c, fmt.Sprintf("#%d", it.Index+1)).SingleLine() })
					spec.bodyFn(it, pick(excluded, t.Color.FgTertiary, t.Color.FgPrimary))
					if excluded {
						detail := sweepPlanExcludeDetail(c, it.Status, it.Reason, it.EstimatedGB, it.AvailableGB)
						ui.Box(c).MaxWidthPercent(100).MinWidth(0).Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).
							Radius(t.Radius.Control).Background(t.Color.Surface).Border(1, t.Color.BorderDefault).Children(func() {
							prettyText(c, detail).FontSize(c.Theme().Rem(.86)).FontFeatures("tnum").TextColor(t.Color.FgSecondary).MinWidth(0)
						})
					} else {
						smBadge(c, tr(c, "sweep.item.status.pending"), stateActive, badgeDot)
					}
				}).Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).Radius(t.Radius.SM)
			})
		}
		if spec.stale {
			ui.Box(c).FillWidth().Opacity(0.55).Children(render)
			return
		}
		render()
	})
}

type sweepAxisSectionSpec struct {
	keyPrefix string
	title     string
	leading   func()
	family    string
	values    map[core.RunParamField]map[string]bool
	custom    map[core.RunParamField]string
	model     core.ModelAsset
	hasModel  bool
}

func renderSweepAxisSection(c *ui.Context, spec sweepAxisSectionSpec) {
	fields := core.SweepAxesForFamily(spec.family)
	if len(fields) == 0 {
		return
	}
	t, compact := tokens(c), compactLayout(c)
	sweepSectionFrame(c, spec.keyPrefix+"sweep-axes-box").Transition(siblingPositionTransition(c)).Children(func() {
		leading := spec.leading
		if leading == nil {
			leading = func() {
				components.Icon(c, remixicon.SlidersHorizontal).Size(14, 14).TextColor(t.Color.FgSecondary).Shrink(0)
			}
		}
		sweepSectionHeader(c, spec.title, leading, nil)
		for idx, field := range fields {
			cardDivider(c)
			renderSweepAxisRow(c, spec, field, idx, compact)
		}
	})
}

func renderSweepAxisRow(c *ui.Context, spec sweepAxisSectionSpec, field core.RunParamField, idx int, compact bool) {
	t := tokens(c)
	axisTitle := sweepAxisLabelFor(c, field)
	renderOptions := func() {
		ui.Row(c.Key(spec.keyPrefix + "sweep-axis-" + string(field))).Grow(1).MinWidth(0).Wrap().AlignItems(ui.Center).
			Gap(t.Space.Rel.Tight).Role(ui.RoleGroup).Label(axisTitle).Children(func() {
			for _, opt := range sweepAxisOptionsFor(contextLocale(c), field, spec.model, spec.hasModel) {
				if spec.values[field] == nil {
					spec.values[field] = map[string]bool{}
				}
				checked := spec.values[field][opt.value]
				sweepOptionChip(c, fmt.Sprintf("%s%s-%s-%d", spec.keyPrefix, field, opt.value, idx), opt.label, &checked)
				spec.values[field][opt.value] = checked
			}
			if isNumericSweepAxis(field) {
				v, placeholder := spec.custom[field], trf(c, "sweep.axis.custom_placeholder", "example", sweepCustomPlaceholder(field))
				components.TextBox(c.Key(spec.keyPrefix+"sweep-custom-"+string(field)), &v, components.TextBoxOptions{}).
					Radius(t.Radius.Control).MinHeight(28).Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).
					FontSize(t.Type.Caption).Width(240).MaxWidthPercent(100).
					Placeholder(placeholder).Label(axisTitle + " · " + placeholder)
				spec.custom[field] = v
			}
		})
	}
	if compact {
		vStack(c, t.Space.Rel.Atomic, func() {
			balancedText(c, axisTitle).Bold().FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary)
			renderOptions()
		}).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)
		return
	}
	hRow(c, t.Space.Rel.Group, func() {
		ui.Box(c).Width(c.Theme().Rem(9.2)).Shrink(0).Children(func() {
			balancedText(c, axisTitle).Bold().FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary)
		})
		renderOptions()
	}).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)
}

func renderSweepPlanPreview(c *ui.Context, key, summary string, count int, rowFn func(i int)) {
	if count == 0 {
		return
	}
	t := tokens(c)
	ui.Column(c.Key(key)).FillWidth().MinHeight(120).Transition(sizeHeightTransition(c)).
		Radius(t.Radius.Inset).Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).Clip().Children(func() {
		hWrap(c, t.Space.Rel.Tight, func() {
			components.Icon(c, remixicon.List).Size(14, 14).TextColor(t.Color.FgSecondary).Shrink(0)
			ui.Text(c, tr(c, "sweep.section.preview")).Bold().FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
			ui.Box(c).Grow(1)
			prettyText(c, summary).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary)
		}).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Background(t.Color.Surface)
		cardDivider(c)
		previewHost := ui.Column(c.Key("sweep-preview-scroll-host-" + key)).FillWidth().MaxHeight(220)
		previewScroll := ui.Local(previewHost, "scroll", func() ui.ScrollState { return ui.ScrollState{} })
		previewHost.Children(func() {
			sc := components.ScrollView(c.Key("sweep-preview-scroll-"+key), components.ScrollViewOptions{}).
				FillWidth().MaxHeight(220).TrackScroll(previewScroll).Scrollbars(false)
			sc.Children(func() {
				vStack(c, t.Space.Rel.Atomic, func() {
					for i := range count {
						rowFn(i)
					}
				}).Padding(t.Space.Inset.ControlY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.ControlY, t.Space.Inset.NestedY)
			})
			design.RenderOverlayScrollbars(c, previewHost, sc, design.OverlayScrollbarOptions{
				Key:          "sweep-preview-" + key,
				Scroll:       previewScroll,
				Vertical:     true,
				HitZoneWidth: scrollbarGutter,
				SurfaceColor: t.Color.Sunken,
			})
		})
	})
}
