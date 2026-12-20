package pages

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) sweepSelection() bool {
	if s.speed == nil || !s.speed.sweep || s.sweepState().mode == sweepModeCombo {
		return false
	}
	s.syncSweepSelection()
	l := s.sweepState()
	family := s.serviceParamsEngineFamily(s.engine)
	if s.engine != "" && len(core.SweepAxesForFamily(family)) == 0 {
		compactNotice(design.StateWarning, tr("sweep.block.engine_unsupported"))
		return true
	}

	previewCache := s.renderSweepBaseBox(family)
	model, hasModel := s.findModelAsset(s.model)
	renderSweepAxisSection(sweepAxisSectionSpec{
		title: tr("sweep.section.axes"), family: family,
		values: l.values, custom: l.customValues, model: model, hasModel: hasModel,
	})
	s.refreshSweepPlan()
	s.sweepPreview(previewCache)
	s.sweepStartRow()
	return true
}

type (
	sweepPreviewCacheKey struct{}
	sweepCustomInputKey  struct {
		prefix string
		field  core.RunParamField
	}
)

func (s *viewState) renderSweepBaseBox(family string) *sweepPreviewCache {
	l, t := s.sweepState(), design.TokensOf()
	baseBox := sweepSectionFrame("sweep-base-box").Style(sizeHeightTransition())
	previewCache := pageWindowState(sweepPreviewCacheKey{}, func() sweepPreviewCache { return sweepPreviewCache{} })
	if previewCache == nil {
		previewCache = &sweepPreviewCache{}
	}
	baseBox.Children(func() {
		cardDivider()
		sweepSectionHeader(tr("sweep.section.base"),
			func() {
				design.Icon(remixicon.Settings).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgSecondary), style.NoShrink(true))
			},
			func() { s.renderSweepFixedSlotBadge(family) })
		vStack(t.Space.Rel.Group, func() {
			bindSignal(&l.tier, true, func(next string) { s.applySweepTier(next) })
			segmentedField(tr("sweep.tier.label"), "", &l.tier, []design.NativeSelectOption[string]{
				{Value: "", Label: tr("sweep.tier.none")},
				{Value: serviceParamsTierBalanced, Label: tr("services.params.tier.balanced")},
				{Value: serviceParamsTierMemory, Label: tr("services.params.tier.memory")},
				{Value: serviceParamsTierThroughput, Label: tr("services.params.tier.throughput")},
			})
			s.renderSweepBaseFields()
			cardDivider()
			s.renderSweepSmokeSettings()
			cardDivider()
			s.sweepReasoningModeView()
		}).Style(style.PaddingY(t.Space.Inset.NestedY))
	})
	return previewCache
}

func (s *viewState) sweepReasoningModeView() {
	t := design.TokensOf()
	ui.Column().Key("sweep-reasoning-mode").Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
		s.reasoningModeView()
		collapseRevealPadded("sweep-reasoning-measure-only", s.effectiveReasoningMode() != core.ReasoningModeOn, collapseSpacing{Top: t.Space.Inset.ControlY}, func() {
			secondaryCaption(tr(pick(s.sweepState().mode == sweepModeCombo, "sweep.combo.measure_only", "sweep.measure_only")))
		})
	})
}

func (s *viewState) renderSweepFixedSlotBadge(family string) {
	t := design.TokensOf()
	labelKey, fixedVal, ok := sweepFixedSlotInfoFor(design.ContextLocale(), family, s.sweepBaseRequest())
	if !ok {
		return
	}
	hWrapCenter(t.Space.Rel.Atomic, func() {
		fixedText := tr(labelKey) + ": " + fixedVal
		fixedEl := captionNum(fixedText).Style(style.MinWidth(0), style.SingleLine(true))
		design.TooltipIfTruncated(fixedEl, fixedText, fixedText, t.Type.Caption, false)
		smBadge(tr("sweep.fixed.readonly_badge"), design.StateNeutral, badgeOutline)
	}).Style(style.MaxWidth(style.Percent(100)))
}

func (s *viewState) renderSweepBaseFields() {
	l, t := s.sweepState(), design.TokensOf()
	presetOpts := []design.NativeSelectOption[string]{{Value: "", Label: tr("sweep.base.default")}}
	for _, p := range s.lookupServicePresets(s.model, s.engine) {
		if name := strings.TrimSpace(p.PresetName); name != "" {
			presetOpts = append(presetOpts, design.NativeSelectOption[string]{Value: name, Label: name})
		}
	}
	bindSignal(&l.presetChoice, true, func(string) { l.baseContext, l.confirmServices = "", nil })
	cols := contentColumns(260, 2)
	ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
		selectField(tr("sweep.base.label"), "", &l.presetChoice, presetOpts)
		monoField(tr("sweep.speed_floor.label"), "", "20", "", &l.speedFloor)
		monoField(tr("sweep.base.context_label"), "", tr("sweep.base.context_placeholder"), "", &l.baseContext)
		monoField(tr("sweep.base.extra_args_label"), "", tr("sweep.base.extra_args_placeholder"), "", &l.baseExtraArgs)
	})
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

func (s *viewState) sweepPreview(cache *sweepPreviewCache) {
	t := design.TokensOf()
	plan, axes, stale := s.resolveSweepPreviewPlan(cache)
	var items []core.SweepPlanItem
	summary := ""
	if sweepPlanHasItems(plan) {
		items = plan.Items
		pending := sweepPendingCount(plan)
		summary = trf("sweep.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending)
		if eta, ok := s.sweepEstimatedDuration(pending); ok {
			summary += " · " + trf("sweep.preview.eta", "duration", formatDurationFor(design.ContextLocale(), eta))
		}
	}
	renderSweepPreviewBlock(sweepPreviewBlockSpec{
		revealKey: "sweep-preview-reveal", previewKey: "sweep-preview", rowKeyPrefix: "sweep-row-",
		summary: summary, stale: stale, items: items,
		bodyFn: func(it core.SweepPlanItem, textColor style.Color) {
			parts := make([]string, 0, len(axes))
			for _, axis := range axes {
				parts = append(parts, sweepAxisLabelFor(axis.Field)+": "+sweepValueSummaryFor(axis.Field, it.Values[axis.Field]))
			}
			ui.Text(strings.Join(parts, " · ")).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(textColor), style.Grow(1), style.MinWidth(120))
		},
	})
}

func (s *viewState) sweepStartRow() {
	l, t, active := s.sweepState(), design.TokensOf(), s.activeSweepID()
	reason := ""
	if active == "" {
		reason = pick(l.mode == sweepModeCombo, s.sweepComboBlockReason(), s.sweepStartBlockReason())
	}
	showActive, showConfirm := active != "", active == "" && len(l.confirmServices) > 0
	collapseReveal("sweep-start-active", showActive, 0, func() {
		r := s.sweepResultUI()
		noticeBanner(noticeBannerOptions{
			Key: "sweep-start-active-notice", Kind: design.StateInfo, Size: bannerCompact, Message: tr("sweep.active.running"), NoTransition: true,
			Actions: func() {
				if _, ok := s.findSweepRecord(active); ok {
					outlineButton(tr("sweep.action.view_progress")).OnClick(func() { s.openSweep(active); s.notify() })
				}
				outlineButton(tr("sweep.action.cancel")).Disabled(r.cancellingID == active).OnClick(func() { s.cancelSweep(active); s.notify() })
			},
		})
	})
	s.renderSweepStartReasonBanner(!showActive && reason != "", reason)
	collapseReveal("sweep-start-confirm", showConfirm, 0, func() {
		noticeBanner(noticeBannerOptions{
			Key: "sweep-start-confirm-notice", Kind: design.StateWarning, Size: bannerCompact, NoTransition: true,
			Message: trf("sweep.confirm.services", "services", strings.Join(l.confirmServices, ", ")),
			Actions: func() {
				outlineButton(tr("common.cancel")).OnClick(func() { l.confirmServices = nil; s.notify() })
				primaryButton(tr("sweep.confirm.stop_and_start")).Disabled(reason != "").OnClick(func() { s.startSweep(true); s.notify() })
			},
		})
	})
	s.renderBenchmarkProcessInterference("sweep-process-interference", !showActive && !showConfirm)
	collapseReveal("sweep-start-submit", !showActive && !showConfirm, t.Space.Rel.Group, func() {
		cardDivider()
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Align(style.Center)).Children(func() {
			leadingIconButton(design.ButtonPrimary, remixicon.Play, tr("sweep.action.start")).Disabled(reason != "").OnClick(func() { s.startSweep(false); s.notify() })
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
	smokeEnabled, smokeMin, smokeOK := s.sweepSmokeStartConfig()
	if !smokeOK {
		return
	}
	s.submitSweep(core.SweepStartRequest{
		Base: s.sweepBaseRequest(), Axes: axes, ReasoningMode: s.effectiveReasoningMode(),
		SpeedFloorTPS: floor, SmokeEnabled: smokeEnabled, SmokeMinPassRate: smokeMin,
		StopRunningServices: stopRunning, ConfirmedStopServices: confirmed,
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
	checked   bool
	onChange  func(bool)
	leading   func()
	trailing  func()
}

func sweepAssetCheckRow(spec sweepAssetCheckSpec) {
	t := design.TokensOf()
	sig := ui.NewSignal(spec.checked)
	ui.Watch(sig.Get, func(v, _ bool) {
		if spec.onChange != nil && v != spec.checked {
			spec.onChange(v)
		}
	})
	rowAttrs := []style.Attr{
		style.Width(style.Fill),
		style.Align(style.Center),
		style.Gap(t.Space.Rel.Tight),
		style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
		style.Radius(t.Radius.None),
		style.Background(pick(spec.checked, t.Color.AccentSelection, style.Transparent)),
		style.Hover(style.Background(pick(spec.checked, t.Color.AccentSelection, t.Color.SurfaceHover))),
		style.Pressed(style.Background(t.Color.SurfacePressed)),
	}
	row := ui.CheckboxBase(sig).Key(spec.key).Label(spec.a11yLabel).Style(rowAttrs...)
	var txt ui.Element
	row.Children(func() {
		sweepCheckIndicator(spec.checked)
		if spec.leading != nil {
			spec.leading()
		}
		txtAttrs := []style.Attr{style.FontSize(t.Type.Caption), style.TextColor(pick(spec.checked, t.Color.FgPrimary, t.Color.FgSecondary)), style.SingleLine(true), style.Grow(1), style.MinWidth(0)}
		if spec.checked {
			txtAttrs = append(txtAttrs, style.FontWeight(style.Bold))
		}
		txt = ui.Text(spec.title).Style(txtAttrs...).TruncateMiddle()
		if spec.trailing != nil {
			spec.trailing()
		}
	})
	tooltipOnParentIfTruncated(row, txt, spec.title, t.Type.Caption, pick(spec.checked, 700, 400))
}

type sweepPreviewBlockSpec struct {
	revealKey    string
	previewKey   string
	rowKeyPrefix string
	summary      string
	stale        bool
	items        []core.SweepPlanItem
	bodyFn       func(core.SweepPlanItem, style.Color)
}

func renderSweepPreviewBlock(spec sweepPreviewBlockSpec) {
	t := design.TokensOf()
	collapseReveal(spec.revealKey, len(spec.items) > 0, 0, func() {
		render := func() {
			renderSweepPlanPreview(spec.previewKey, spec.summary, len(spec.items), func(i int) {
				it := spec.items[i]
				excluded := it.Status == core.SweepItemExcluded
				hWrap(t.Space.Rel.Tight, func() {
					ui.Box().Style(style.Width(28), style.NoShrink(true)).Children(func() { mutedNum(fmt.Sprintf("#%d", it.Index+1)).Style(style.SingleLine(true)) })
					spec.bodyFn(it, pick(excluded, t.Color.FgTertiary, t.Color.FgPrimary))
					if excluded {
						detail := sweepPlanExcludeDetail(it.Status, it.Reason, it.EstimatedGB, it.AvailableGB)
						excludeAttrs := []style.Attr{
							style.MaxWidth(style.Percent(100)), style.MinWidth(0),
							style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
							style.Radius(t.Radius.Control), style.Background(t.Color.Surface),
						}
						if currentPreferences().HighContrast {
							excludeAttrs = append(excludeAttrs, style.BorderWidth(1), style.BorderColor(t.Color.BorderStrong))
						}
						ui.Box().Style(excludeAttrs...).Children(func() {
							prettyText(detail).Style(style.FontSize(currentTheme().Rem(.86)), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0))
						})
					} else {
						smBadge(tr("sweep.item.status.pending"), design.StateActive, badgeDot)
					}
				}).Style(style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.SM))
			})
		}
		if spec.stale {
			ui.Box().Style(style.Width(style.Fill), style.Opacity(0.55)).Children(render)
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

func renderSweepAxisSection(spec sweepAxisSectionSpec) {
	fields := core.SweepAxesForFamily(spec.family)
	if len(fields) == 0 {
		return
	}
	t, compact := design.TokensOf(), isCompactContent(600)
	sweepSectionFrame(spec.keyPrefix + "sweep-axes-box").Style(siblingPositionTransition()).Children(func() {
		cardDivider()
		leading := spec.leading
		if leading == nil {
			leading = func() {
				design.Icon(remixicon.SlidersHorizontal).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgSecondary), style.NoShrink(true))
			}
		}
		sweepSectionHeader(spec.title, leading, nil)
		for idx, field := range fields {
			if idx > 0 {
				cardDivider()
			}
			renderSweepAxisRow(spec, field, idx, compact)
		}
	})
}

func renderSweepAxisRow(spec sweepAxisSectionSpec, field core.RunParamField, idx int, compact bool) {
	c := ui.Current()
	t := design.TokensOf()
	axisTitle := sweepAxisLabelFor(field)
	renderOptions := func() {
		ui.Row().Key(spec.keyPrefix+"sweep-axis-"+string(field)).Style(style.Grow(1), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Role(ui.RoleGroup).Label(axisTitle).Children(func() {
			for _, opt := range sweepAxisOptionsFor(design.ContextLocale(), field, spec.model, spec.hasModel) {
				if spec.values[field] == nil {
					spec.values[field] = map[string]bool{}
				}
				optVal := opt.value
				sig := ui.NewSignal(spec.values[field][optVal])
				ui.Watch(sig.Get, func(v, _ bool) {
					if spec.values[field][optVal] != v {
						spec.values[field][optVal] = v
						notifyActiveView()
					}
				})
				sweepOptionChipSig(fmt.Sprintf("%s%s-%s-%d", spec.keyPrefix, field, optVal, idx), opt.label, sig)
			}
			if isNumericSweepAxis(field) {
				curVal, placeholder := spec.custom[field], trf("sweep.axis.custom_placeholder", "example", sweepCustomPlaceholder(field))
				slot := pageWindowState(sweepCustomInputKey{prefix: spec.keyPrefix, field: field}, func() string { return curVal })
				if slot == nil {
					v := curVal
					slot = &v
				}
				*slot = curVal
				sig := bindSignal(slot, false, func(v string) { spec.custom[field] = v })
				if sig.Peek() != curVal {
					c.Post(func() {
						if spec.custom[field] == curVal && sig.Peek() != curVal {
							sig.Set(curVal)
						}
					})
				}
				design.TextBox(sig, design.TextBoxOptions{Placeholder: placeholder, OnSubmit: notifyActiveView}).
					Key(spec.keyPrefix+"sweep-custom-"+string(field)).
					Style(style.Radius(t.Radius.Control), style.MinHeight(28), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.FontSize(t.Type.Caption), style.Width(240), style.MaxWidth(style.Percent(100))).
					Label(axisTitle + " · " + placeholder)
			}
		})
	}
	if compact {
		vStack(t.Space.Rel.Atomic, func() {
			balancedText(axisTitle).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary))
			renderOptions()
		}).Style(style.PaddingY(t.Space.Inset.NestedY))
		return
	}
	hRow(t.Space.Rel.Group, func() {
		ui.Box().Style(style.Width(currentTheme().Rem(9.2)), style.NoShrink(true)).Children(func() {
			balancedText(axisTitle).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary))
		})
		renderOptions()
	}).Style(style.PaddingY(t.Space.Inset.NestedY))
}
