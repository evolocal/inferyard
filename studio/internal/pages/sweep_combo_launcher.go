package pages

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	sweepModeCombo  = "combo"
	sweepModeParams = "params"
)

type sweepComboLauncher struct {
	engines, models   map[string]bool
	context, promoteK string
	values            map[string]map[core.RunParamField]map[string]bool
	custom            map[string]map[core.RunParamField]string
	plan              *core.SweepComboPlan
	planErr           *core.ApiError
	planKey           string
}

func (l *sweepComboLauncher) init() {
	if l.engines == nil {
		l.engines, l.models = map[string]bool{}, map[string]bool{}
		l.values, l.custom = map[string]map[core.RunParamField]map[string]bool{}, map[string]map[core.RunParamField]string{}
	}
}

func (l *sweepComboLauncher) familyState(family string) (map[core.RunParamField]map[string]bool, map[core.RunParamField]string) {
	l.init()
	if l.values[family] == nil {
		l.values[family], l.custom[family] = map[core.RunParamField]map[string]bool{}, map[core.RunParamField]string{}
	}
	return l.values[family], l.custom[family]
}

func sweepFamilyLabel(family string) string {
	return pick(family == "vllm", "vLLM", starterEngineLabel(family))
}

func (s *viewState) sweepComboEngineAssets() []core.EngineAsset {
	var out []core.EngineAsset
	for _, eng := range s.activeRegistry().Engines {
		if s.isStandaloneEngineUsable(eng) {
			eng.Family = s.serviceParamsEngineFamily(eng.Name)
			out = append(out, eng)
		}
	}
	return out
}

func (s *viewState) sweepComboModelAssets() []core.ModelAsset {
	var out []core.ModelAsset
	for _, m := range s.activeRegistry().Models {
		if m.Available {
			out = append(out, m)
		}
	}
	return out
}

func parseSweepOptionalInt(raw string, lo, hi int64) (int64, bool) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n >= lo && n <= hi
}

func (s *viewState) sweepComboRequest() (core.SweepComboRequest, []core.EngineAsset, []core.ModelAsset, string) {
	l := &s.sweepState().combo
	l.init()
	var req core.SweepComboRequest
	var engines []core.EngineAsset
	var models []core.ModelAsset
	var families []string
	for _, eng := range s.sweepComboEngineAssets() {
		if l.engines[eng.Name] {
			engines = append(engines, eng)
			req.Engines = append(req.Engines, eng.Name)
			if !slices.Contains(families, eng.Family) && len(core.SweepAxesForFamily(eng.Family)) > 0 {
				families = append(families, eng.Family)
			}
		}
	}
	for _, m := range s.sweepComboModelAssets() {
		if l.models[m.Name] {
			models = append(models, m)
			req.Models = append(req.Models, m.Name)
		}
	}
	if len(engines) == 0 || len(models) == 0 {
		return req, engines, models, l10n.TR("sweep.combo.block.pick")
	}
	ctx, ok := parseSweepOptionalInt(l.context, 1, 1<<24)
	if !ok {
		return req, engines, models, l10n.TR("sweep.block.base_context")
	}
	req.ContextSize = ctx
	var reason string
	if s.effectiveReasoningMode() == core.ReasoningModeOn {
		reason = l.configurePromotion(&req, families)
	}
	return req, engines, models, reason
}

func (l *sweepComboLauncher) configurePromotion(req *core.SweepComboRequest, families []string) string {
	k, ok := parseSweepOptionalInt(l.promoteK, 1, core.SweepMaxItems)
	if !ok {
		return l10n.TR("sweep.combo.block.promote_k")
	}
	req.PromoteK = int(k)
	for _, family := range families {
		values, custom := l.familyState(family)
		axes, axisErr := collectSweepAxes(family, values, custom, core.ModelAsset{}, false)
		if axisErr != "" {
			return axisErr
		}
		if len(axes) > 0 {
			req.Round2Axes = append(req.Round2Axes, core.SweepFamilyAxes{Family: family, Axes: axes})
		}
	}
	return ""
}

func (s *viewState) refreshSweepComboPlan() {
	l := &s.sweepState().combo
	req, engines, models, reason := s.sweepComboRequest()
	if reason != "" {
		l.planKey, l.plan, l.planErr = "", nil, nil
		return
	}
	capturedAt, snapshot, services := s.sweepEnvKey()
	raw, _ := json.Marshal([]any{s.activeNodeID(), req, capturedAt, snapshot, services})
	if string(raw) == l.planKey {
		return
	}
	l.planKey = string(raw)
	if s.service == nil {
		norm, e := core.NormalizeSweepComboRequest(req)
		if e != nil {
			l.plan, l.planErr = nil, e
			return
		}
		plan := core.BuildSweepCombos(norm, engines, models)
		l.plan, l.planErr = &plan, core.FinishSweepComboPlan(norm, &plan)
		return
	}
	plan, e := s.service.PlanSweepCombosOn(s.activeNodeID(), req)
	l.plan, l.planErr = &plan, e
}

func (s *viewState) sweepComboBlockReason() string {
	l := s.sweepState()
	if reason := s.sweepNodeBlockReason(); reason != "" {
		return reason
	}
	if s.busy {
		return l10n.TR("speed.block.busy")
	}
	if _, _, _, reason := s.sweepComboRequest(); reason != "" {
		return reason
	}
	switch {
	case l.combo.planErr != nil:
		return human(l.combo.planErr.Code)
	case l.combo.plan == nil:
		return l10n.TR("sweep.combo.block.pick")
	}
	if _, ok := parseSweepSpeedFloor(l.speedFloor); !ok {
		return l10n.TR("sweep.block.speed_floor")
	}
	return ""
}

type sweepComboPreviewCache struct{ plan *core.SweepComboPlan }

func (s *viewState) sweepModeSwitch(c *ui.Context) bool {
	return s.sweepModeSwitchWithParams(c, nil)
}

func (s *viewState) sweepModeSwitchWithParams(c *ui.Context, paramsBody func()) bool {
	if s.speed == nil || !s.speed.sweep {
		return false
	}
	l, t := s.sweepState(), tokens(c)
	vStack(c.Key("sweep-mode-wrap"), 0, func() {
		hWrap(c.Key("sweep-mode-bar"), t.Space.Rel.Group, func() {
			hWrapCenter(c, t.Space.Rel.Tight, func() {
				secondaryCaption(c, tr(c, "sweep.mode.label")).Bold().SingleLine()
				segmentedControl(c, tr(c, "sweep.mode.label"), &l.mode, []components.NativeSelectOption[string]{
					{Value: sweepModeCombo, Label: tr(c, "sweep.mode.combo")},
					{Value: sweepModeParams, Label: tr(c, "sweep.mode.params")},
				})
			}).MaxWidthPercent(100)
			ui.Box(c).Grow(1)
			s.renderSweepBundlePill(c)
		})
		modeIdx := pick(l.mode == sweepModeCombo, 0, 1)
		host := ui.Column(c.Key("sweep-mode-panels")).FillWidth().Transition(sizeHeightTransition(c))
		swap := beginViewSwap(c, host, fmt.Sprint(modeIdx), modeIdx, true)
		host.Children(func() {
			if l.mode == sweepModeCombo {
				panel := ui.Column(c.Key("sweep-mode-panel-0")).FillWidth().Gap(t.Space.Rel.Group).Padding(t.Space.Inset.NestedX, 0, 0, 0)
				swap.Enter(c, panel)
				panel.Children(func() { s.sweepComboSelection(c) })
			} else if paramsBody != nil {
				panel := ui.Column(c.Key("sweep-mode-panel-1")).FillWidth().Gap(t.Space.Rel.Group).Padding(t.Space.Inset.NestedX, 0, 0, 0)
				swap.Enter(c, panel)
				panel.Children(paramsBody)
			}
		})
	})
	return l.mode == sweepModeCombo || paramsBody != nil
}

type sweepComboPickerSpec[T any] struct {
	cardKey, searchKey, barKey, title string
	icon                              func() *ui.SVG
	items                             []T
	picked                            int
	sel                               map[string]bool
	nameFn                            func(T) string
	matchFn                           func(T, string) bool
	renderRow                         func(T, *bool)
}

func renderSweepComboPickerCard[T any](c *ui.Context, spec sweepComboPickerSpec[T]) {
	t := tokens(c)
	card := sweepSectionFrame(c, spec.cardKey).Role(ui.RoleGroup).Label(spec.title)
	search := ui.Local(card, spec.searchKey, func() selectSearchState { return selectSearchState{} })
	countMinW := tabularSampleWidth(c, fmt.Sprintf("%d / %d", len(spec.items), len(spec.items)), c.Theme().Rem(.86), 400) + t.Space.Rel.Tight*2 + 2
	card.Children(func() {
		sweepSectionHeader(c, spec.title,
			func() { components.Icon(c, spec.icon).Size(14, 14).TextColor(t.Color.FgSecondary).Shrink(0) },
			func() {
				smBadge(c, fmt.Sprintf("%d / %d", spec.picked, len(spec.items)), stateNeutral, badgeSoft).MinWidth(countMinW)
			})
		cardDivider(c)
		multiSelectFilterToolbar(c, spec.barKey, spec.title, &search.query, len(spec.items), spec.picked == len(spec.items), spec.picked == 0,
			func() {
				for _, item := range spec.items {
					if spec.matchFn(item, search.query) {
						spec.sel[spec.nameFn(item)] = true
					}
				}
			},
			func() { clear(spec.sel) })
		matched := 0
		components.ScrollView(c, components.ScrollViewOptions{}).FillWidth().Height(196).Children(func() {
			vStack(c, t.Space.Rel.Atomic, func() {
				for _, item := range spec.items {
					if !spec.matchFn(item, search.query) {
						continue
					}
					matched++
					name := spec.nameFn(item)
					checked := spec.sel[name]
					spec.renderRow(item, &checked)
					spec.sel[name] = checked
				}
				if matched == 0 {
					studioSelectNoMatch(c, search.query, len(spec.items))
				}
			}).Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedY)
		})
	})
}

func (s *viewState) sweepComboSelection(c *ui.Context) {
	cl := &s.sweepState().combo
	cl.init()
	engines, models := s.sweepComboEngineAssets(), s.sweepComboModelAssets()
	pickedEngines, pickedModels := s.renderSweepComboPickGrid(c, engines, models)
	previewCache := s.renderSweepComboRound1Settings(c)
	s.renderSweepComboRound2Axes(c, engines)
	s.refreshSweepComboPlan()
	s.sweepComboPreview(c, previewCache, pickedEngines > 0 && pickedModels > 0)
	s.sweepStartRow(c)
}

func (s *viewState) renderSweepComboPickGrid(c *ui.Context, engines []core.EngineAsset, models []core.ModelAsset) (int, int) {
	cl, t := &s.sweepState().combo, tokens(c)
	pickedEngines, pickedModels := 0, 0
	for _, eng := range engines {
		if cl.engines[eng.Name] {
			pickedEngines++
		}
	}
	for _, m := range models {
		if cl.models[m.Name] {
			pickedModels++
		}
	}
	ui.Grid(c.Key("sweep-combo-pick-grid")).FillWidth().Columns(pick(compactLayout(c), 1, 2)).Gap(t.Space.Rel.Group).Children(func() {
		renderSweepComboPickerCard(c, sweepComboPickerSpec[core.EngineAsset]{
			cardKey: "sweep-combo-engines", searchKey: "combo-eng-search", barKey: "combo-eng-bar",
			title: tr(c, "sweep.combo.engines"), icon: remixicon.Server,
			items: engines, picked: pickedEngines, sel: cl.engines,
			nameFn: func(e core.EngineAsset) string { return e.Name },
			matchFn: func(e core.EngineAsset, q string) bool {
				return selectQueryMatches(q, e.Name, computeBackendChoiceLabel(e.Name, s.engineComputeBackend(e)))
			},
			renderRow: func(e core.EngineAsset, checked *bool) {
				backend := s.engineComputeBackend(e)
				sweepAssetCheckRow(c, sweepAssetCheckSpec{
					key: "combo-eng-" + e.Name, a11yLabel: computeBackendChoiceLabel(e.Name, backend), title: e.Name, checked: checked,
					leading:  func() { engineIconBox(c, s.engineIconHint(e.Name), 22, t.Radius.SM) },
					trailing: func() { computeBackendBadge(c, backend) },
				})
			},
		})
		renderSweepComboPickerCard(c, sweepComboPickerSpec[core.ModelAsset]{
			cardKey: "sweep-combo-models", searchKey: "combo-mdl-search", barKey: "combo-mdl-bar",
			title: tr(c, "sweep.combo.models"), icon: remixicon.Box,
			items: models, picked: pickedModels, sel: cl.models,
			nameFn:  func(m core.ModelAsset) string { return m.Name },
			matchFn: func(m core.ModelAsset, q string) bool { return selectQueryMatches(q, m.Name, modelLabel(m)) },
			renderRow: func(m core.ModelAsset, checked *bool) {
				fmtTag := core.ModelFormatLabel(m.Format)
				sweepAssetCheckRow(c, sweepAssetCheckSpec{
					key: "combo-mdl-" + m.Name, a11yLabel: modelLabel(m), title: m.Name, checked: checked,
					leading: func() { modelIconBox(c, s.modelIconHint(m.Name), 22, t.Radius.SM) },
					trailing: func() {
						if fmtTag != "" {
							smBadge(c, fmtTag, stateNeutral, badgeOutline)
						}
					},
				})
			},
		})
	})
	return pickedEngines, pickedModels
}

func (s *viewState) renderSweepComboRound1Settings(c *ui.Context) *sweepComboPreviewCache {
	l, t := s.sweepState(), tokens(c)
	cl := &l.combo
	round1Box := sweepSectionFrame(c, "sweep-combo-round1-settings").Padding(t.Space.Inset.NestedX).Gap(t.Space.Rel.Group).Transition(sizeHeightTransition(c))
	previewCache := ui.Local(round1Box, "sweep-combo-preview-cache", func() sweepComboPreviewCache { return sweepComboPreviewCache{} })
	round1Box.Children(func() {
		thinking, compact := s.effectiveReasoningMode() == core.ReasoningModeOn, compactLayout(c)
		ui.Column(c.Key("sweep-combo-r1-fields")).FillWidth().Gap(0).Children(func() {
			ui.Grid(c).FillWidth().Columns(pick(compact, 1, 3)).Gap(t.Space.Rel.Group).Children(func() {
				monoField(c, tr(c, "sweep.combo.context"), "", strconv.Itoa(core.SweepDefaultComboContext), "", &cl.context)
				monoField(c, tr(c, "sweep.speed_floor.label"), "", "20", "", &l.speedFloor)
				if !compact {
					ui.Box(c.Key("sweep-combo-promote-slot")).FillWidth().MinWidth(0).Children(func() {
						if thinking {
							monoField(c, tr(c, "sweep.combo.promote_k"), "", strconv.Itoa(core.SweepDefaultPromoteK), "", &cl.promoteK)
						}
					})
				}
			})
			collapseRevealPadded(c, "sweep-combo-promote-compact", compact && thinking, collapseSpacing{Top: t.Space.Inset.NestedX}, func() {
				monoField(c, tr(c, "sweep.combo.promote_k"), "", strconv.Itoa(core.SweepDefaultPromoteK), "", &cl.promoteK)
			})
		})
		cardDivider(c)
		s.sweepReasoningModeView(c)
	})
	return previewCache
}

func (s *viewState) renderSweepComboRound2Axes(c *ui.Context, engines []core.EngineAsset) {
	cl, t := &s.sweepState().combo, tokens(c)
	var familyOrder, activeFamilies []string
	for _, eng := range engines {
		if len(core.SweepAxesForFamily(eng.Family)) == 0 {
			continue
		}
		if !slices.Contains(familyOrder, eng.Family) {
			familyOrder = append(familyOrder, eng.Family)
		}
		if cl.engines[eng.Name] && !slices.Contains(activeFamilies, eng.Family) {
			activeFamilies = append(activeFamilies, eng.Family)
		}
	}
	thinking := s.effectiveReasoningMode() == core.ReasoningModeOn
	for _, fam := range familyOrder {
		collapseReveal(c, "sweep-combo-r2-"+fam, thinking && slices.Contains(activeFamilies, fam), 0, func() {
			values, custom := cl.familyState(fam)
			renderSweepAxisSection(c, sweepAxisSectionSpec{
				keyPrefix: "combo-" + fam + "-",
				title:     trf(c, "sweep.combo.round2_family", "family", sweepFamilyLabel(fam)),
				leading:   func() { engineIconBox(c, fam, 20, t.Radius.SM) },
				family:    fam, values: values, custom: custom,
			})
		})
	}
}

func sweepComboPlanHasItems(plan *core.SweepComboPlan) bool {
	return plan != nil && len(plan.Items) > 0
}

func (s *viewState) resolveSweepComboPreviewPlan(cache *sweepComboPreviewCache, hasPicks bool) (*core.SweepComboPlan, bool) {
	cl := &s.sweepState().combo
	if cl.planErr == nil && sweepComboPlanHasItems(cl.plan) {
		if cache != nil {
			cache.plan = cl.plan
		}
		return cl.plan, false
	}
	if cache == nil {
		return nil, false
	}
	if cl.planErr == nil && hasPicks && sweepComboPlanHasItems(cache.plan) {
		return cache.plan, true
	}
	if !hasPicks {
		cache.plan = nil
	}
	return nil, false
}

func sweepComboPendingCount(items []core.SweepPlanItem) int {
	pending := 0
	for _, it := range items {
		if it.Status == core.SweepItemPending {
			pending++
		}
	}
	return pending
}

func (s *viewState) sweepComboPreview(c *ui.Context, cache *sweepComboPreviewCache, hasPicks bool) {
	t := tokens(c)
	plan, stale := s.resolveSweepComboPreviewPlan(cache, hasPicks)
	var items []core.SweepPlanItem
	summary := ""
	if sweepComboPlanHasItems(plan) {
		items = plan.Items
		pending := sweepComboPendingCount(items)
		if s.effectiveReasoningMode() == core.ReasoningModeOn {
			summary = trf(c, "sweep.combo.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending, "round2", plan.Round2Max)
		} else {
			summary = trf(c, "sweep.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending)
		}
	}
	renderSweepPreviewBlock(c, sweepPreviewBlockSpec{
		revealKey: "sweep-combo-preview-reveal", previewKey: "sweep-combo-preview", rowKeyPrefix: "sweep-combo-row-",
		summary: summary, stale: stale, items: items,
		bodyFn: func(it core.SweepPlanItem, textColor ui.Color) {
			engineIconBox(c, s.engineIconHint(it.Request.Engine), 18, t.Radius.SM)
			ui.Text(c, it.Request.Engine+" · "+it.Request.Model).FontSize(t.Type.Caption).TextColor(textColor).Grow(1).MinWidth(120)
		},
	})
}

func (s *viewState) startSweepCombo(floor float64, confirmed []string, stopRunning bool) {
	req, _, _, reason := s.sweepComboRequest()
	cl := &s.sweepState().combo
	if reason != "" || cl.plan == nil || cl.planErr != nil {
		return
	}
	s.submitSweep(core.SweepStartRequest{Combo: &req, ReasoningMode: s.effectiveReasoningMode(), SpeedFloorTPS: floor, StopRunningServices: stopRunning, ConfirmedStopServices: confirmed})
}
