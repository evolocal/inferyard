package pages

import (
	"encoding/json"
	"fmt"
	"inferyard/studio/internal/design"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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
	if _, _, ok := s.sweepSmokeStartConfig(); !ok {
		return l10n.TR("sweep.block.smoke_min_pass_rate")
	}
	return ""
}

type sweepComboPreviewCache struct{ plan *core.SweepComboPlan }

type sweepComboPreviewCacheKey struct{}

func (s *viewState) sweepModeSwitch() bool {
	return s.sweepModeSwitchWithParams(nil)
}

func (s *viewState) sweepModeSwitchWithParams(paramsBody func()) bool {
	if s.speed == nil || !s.speed.sweep {
		return false
	}
	l, t := s.sweepState(), design.TokensOf()
	vStack(0, func() {
		hWrap(t.Space.Rel.Group, func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				secondaryCaption(tr("sweep.mode.label")).Style(style.FontWeight(style.Bold), style.SingleLine(true))
				segmentedControl(tr("sweep.mode.label"), &l.mode, []design.NativeSelectOption[string]{
					{Value: sweepModeCombo, Label: tr("sweep.mode.combo")},
					{Value: sweepModeParams, Label: tr("sweep.mode.params")},
				})
			}).Style(style.MaxWidth(style.Percent(100)))
			ui.Box().Style(style.Grow(1))
			s.renderSweepBundlePill()
		})
		modeIdx := pick(l.mode == sweepModeCombo, 0, 1)
		host := ui.Column().Key("sweep-mode-panels").Style(style.Width(style.Fill), sizeHeightTransition())
		swap := design.BeginViewSwapKeyed("pages.sweep.mode", fmt.Sprint(modeIdx), modeIdx, true)
		host.Children(func() {
			if l.mode == sweepModeCombo {
				panel := ui.Column().Key("sweep-mode-panel-0").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), style.PaddingTop(t.Space.Inset.NestedX))
				swap.Enter(panel)
				panel.Children(func() { s.sweepComboSelection() })
			} else if paramsBody != nil {
				panel := ui.Column().Key("sweep-mode-panel-1").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), style.PaddingTop(t.Space.Inset.NestedX))
				swap.Enter(panel)
				panel.Children(paramsBody)
			}
		})
	})
	return l.mode == sweepModeCombo || paramsBody != nil
}

func (s *viewState) sweepComboSelection() {
	cl := &s.sweepState().combo
	cl.init()
	engines, models := s.sweepComboEngineAssets(), s.sweepComboModelAssets()
	pickedEngines, pickedModels := s.renderSweepComboPickGrid(engines, models)
	previewCache := s.renderSweepComboRound1Settings()
	s.renderSweepComboRound2Axes(engines)
	s.refreshSweepComboPlan()
	s.sweepComboPreview(previewCache, pickedEngines > 0 && pickedModels > 0)
	s.sweepStartRow()
}

func (s *viewState) renderSweepComboPickGrid(engines []core.EngineAsset, models []core.ModelAsset) (int, int) {
	cl, t := &s.sweepState().combo, design.TokensOf()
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
	pickCols := contentColumns(320, 2)
	ui.Box().Key("sweep-combo-pick-grid").Style(style.Width(style.Fill), style.Columns(style.Repeat(pickCols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
		renderSweepComboPickerCard(sweepComboPickerSpec[core.EngineAsset]{
			cardKey: "sweep-combo-engines", searchKey: "combo-eng-search", barKey: "combo-eng-bar",
			title: tr("sweep.combo.engines"), icon: remixicon.Server,
			items: engines, picked: pickedEngines, sel: cl.engines,
			nameFn: func(e core.EngineAsset) string { return e.Name },
			matchFn: func(e core.EngineAsset, q string) bool {
				return selectQueryMatches(q, e.Name, computeBackendChoiceLabel(e.Name, s.engineComputeBackend(e)))
			},
			renderRow: func(e core.EngineAsset, checked bool, onChange func(bool)) {
				backend := s.engineComputeBackend(e)
				sweepAssetCheckRow(sweepAssetCheckSpec{
					key: "combo-eng-" + e.Name, a11yLabel: computeBackendChoiceLabel(e.Name, backend), title: e.Name, checked: checked, onChange: onChange,
					leading:  func() { engineIconBox(s.engineIconHint(e.Name), 22, t.Radius.SM) },
					trailing: func() { computeBackendBadge(backend) },
				})
			},
		})
		renderSweepComboPickerCard(sweepComboPickerSpec[core.ModelAsset]{
			cardKey: "sweep-combo-models", searchKey: "combo-mdl-search", barKey: "combo-mdl-bar",
			title: tr("sweep.combo.models"), icon: remixicon.Box,
			items: models, picked: pickedModels, sel: cl.models,
			nameFn:  func(m core.ModelAsset) string { return m.Name },
			matchFn: func(m core.ModelAsset, q string) bool { return selectQueryMatches(q, m.Name, modelLabel(m)) },
			renderRow: func(m core.ModelAsset, checked bool, onChange func(bool)) {
				fmtTag := core.ModelFormatLabel(m.Format)
				sweepAssetCheckRow(sweepAssetCheckSpec{
					key: "combo-mdl-" + m.Name, a11yLabel: modelLabel(m), title: m.Name, checked: checked, onChange: onChange,
					leading: func() { modelIconBox(s.modelIconHint(m.Name), 22, t.Radius.SM) },
					trailing: func() {
						if fmtTag != "" {
							smBadge(fmtTag, design.StateNeutral, badgeOutline)
						}
					},
				})
			},
		})
	})
	return pickedEngines, pickedModels
}

func (s *viewState) renderSweepComboRound1Settings() *sweepComboPreviewCache {
	l, t := s.sweepState(), design.TokensOf()
	cl := &l.combo
	round1Box := sweepSectionFrame("sweep-combo-round1-settings").Style(style.Gap(t.Space.Rel.Group), sizeHeightTransition())
	previewCache := pageWindowState(sweepComboPreviewCacheKey{}, func() sweepComboPreviewCache { return sweepComboPreviewCache{} })
	if previewCache == nil {
		previewCache = &sweepComboPreviewCache{}
	}
	round1Box.Children(func() {
		cardDivider()
		thinking, cols := s.effectiveReasoningMode() == core.ReasoningModeOn, contentColumns(220, 3)
		ui.Column().Key("sweep-combo-r1-fields").Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
			ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
				monoField(tr("sweep.combo.context"), "", strconv.Itoa(core.SweepDefaultComboContext), "", &cl.context)
				monoField(tr("sweep.speed_floor.label"), "", "20", "", &l.speedFloor)
				if cols == 3 {
					ui.Box().Key("sweep-combo-promote-slot").Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
						if thinking {
							monoField(tr("sweep.combo.promote_k"), "", strconv.Itoa(core.SweepDefaultPromoteK), "", &cl.promoteK)
						}
					})
				}
			})
			collapseRevealPadded("sweep-combo-promote-compact", cols < 3 && thinking, collapseSpacing{Top: t.Space.Inset.NestedX}, func() {
				monoField(tr("sweep.combo.promote_k"), "", strconv.Itoa(core.SweepDefaultPromoteK), "", &cl.promoteK)
			})
		})
		cardDivider()
		s.renderSweepSmokeSettings()
		cardDivider()
		s.sweepReasoningModeView()
	})
	return previewCache
}

func (s *viewState) renderSweepComboRound2Axes(engines []core.EngineAsset) {
	cl, t := &s.sweepState().combo, design.TokensOf()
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
		collapseReveal("sweep-combo-r2-"+fam, thinking && slices.Contains(activeFamilies, fam), 0, func() {
			values, custom := cl.familyState(fam)
			renderSweepAxisSection(sweepAxisSectionSpec{
				keyPrefix: "combo-" + fam + "-",
				title:     trf("sweep.combo.round2_family", "family", sweepFamilyLabel(fam)),
				leading:   func() { engineIconBox(fam, 20, t.Radius.SM) },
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

func (s *viewState) sweepComboPreview(cache *sweepComboPreviewCache, hasPicks bool) {
	t := design.TokensOf()
	plan, stale := s.resolveSweepComboPreviewPlan(cache, hasPicks)
	var items []core.SweepPlanItem
	summary := ""
	if sweepComboPlanHasItems(plan) {
		items = plan.Items
		pending := sweepComboPendingCount(items)
		if s.effectiveReasoningMode() == core.ReasoningModeOn {
			summary = trf("sweep.combo.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending, "round2", plan.Round2Max)
		} else {
			summary = trf("sweep.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending)
		}
	}
	renderSweepPreviewBlock(sweepPreviewBlockSpec{
		revealKey: "sweep-combo-preview-reveal", previewKey: "sweep-combo-preview", rowKeyPrefix: "sweep-combo-row-",
		summary: summary, stale: stale, items: items,
		bodyFn: func(it core.SweepPlanItem, textColor style.Color) {
			engineIconBox(s.engineIconHint(it.Request.Engine), 18, t.Radius.SM)
			ui.Text(it.Request.Engine+" · "+it.Request.Model).Style(style.FontSize(t.Type.Caption), style.TextColor(textColor), style.Grow(1), style.MinWidth(120))
		},
	})
}

func (s *viewState) startSweepCombo(floor float64, confirmed []string, stopRunning bool) {
	req, _, _, reason := s.sweepComboRequest()
	cl := &s.sweepState().combo
	smokeEnabled, smokeMin, smokeOK := s.sweepSmokeStartConfig()
	if reason != "" || cl.plan == nil || cl.planErr != nil || !smokeOK {
		return
	}
	s.submitSweep(core.SweepStartRequest{
		Combo: &req, ReasoningMode: s.effectiveReasoningMode(), SpeedFloorTPS: floor,
		SmokeEnabled: smokeEnabled, SmokeMinPassRate: smokeMin,
		StopRunningServices: stopRunning, ConfirmedStopServices: confirmed,
	})
}
