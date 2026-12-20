package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type sweepLauncher struct {
	mode                           string
	combo                          sweepComboLauncher
	selectionKey                   string
	presetChoice, tier, speedFloor string
	smokeEnabled                   bool
	smokeMinPassRate               string
	baseContext, baseExtraArgs     string
	values                         map[core.RunParamField]map[string]bool
	customValues                   map[core.RunParamField]string
	confirmServices                []string
	plan                           *core.SweepPlan
	planErr                        *core.ApiError
	planKey                        string
}

func (s *viewState) sweepState() *sweepLauncher {
	if s.sweep == nil {
		s.sweep = &sweepLauncher{
			values:           map[core.RunParamField]map[string]bool{},
			customValues:     map[core.RunParamField]string{},
			speedFloor:       strconv.Itoa(core.SweepDefaultSpeedFloorTPS),
			smokeMinPassRate: strconv.Itoa(int(math.Round(core.SweepDefaultSmokeMinPassRate * 100))),
			mode:             sweepModeCombo,
		}
	}
	if s.sweep.values == nil {
		s.sweep.values = map[core.RunParamField]map[string]bool{}
	}
	if s.sweep.customValues == nil {
		s.sweep.customValues = map[core.RunParamField]string{}
	}
	return s.sweep
}

func parseSweepSmokeMinPassRate(raw string) (float64, bool) {
	raw = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "%"))
	if raw == "" {
		return core.SweepDefaultSmokeMinPassRate, true
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > 100 {
		return 0, false
	}
	return f / 100, true
}

func (s *viewState) sweepSmokeStartConfig() (bool, float64, bool) {
	l := s.sweepState()
	if !l.smokeEnabled {
		return false, 0, true
	}
	rate, ok := parseSweepSmokeMinPassRate(l.smokeMinPassRate)
	return true, rate, ok
}

func (s *viewState) renderSweepSmokeSettings() {
	l, t := s.sweepState(), design.TokensOf()
	keyPrefix := pick(l.mode == sweepModeCombo, "sweep-combo-smoke", "sweep-params-smoke")
	ui.Column().Key(keyPrefix).Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
		labeledSwitchRow(tr("sweep.smoke.label"), "", tr("sweep.smoke.label"), &l.smokeEnabled)
		collapseRevealPadded(keyPrefix+"-threshold", l.smokeEnabled, collapseSpacing{Top: t.Space.Inset.NestedY}, func() {
			ui.Box().Style(style.Width(style.Fill), style.MaxWidth(240)).Children(func() {
				monoField(tr("sweep.smoke.min_pass_rate"), "", "75", "", &l.smokeMinPassRate)
			})
		})
	})
}

func (s *viewState) syncSweepSelection() {
	l := s.sweepState()
	if key := s.engine + "\x00" + s.model; l.selectionKey != key {
		l.selectionKey, l.confirmServices = key, nil
	}
	if l.presetChoice == "" {
		return
	}
	for _, p := range s.lookupServicePresets(s.model, s.engine) {
		if strings.TrimSpace(p.PresetName) == l.presetChoice {
			return
		}
	}
	l.presetChoice = ""
}

func (s *viewState) applySweepTier(tier string) {
	l := s.sweepState()
	l.tier = tier
	if tier != "" {
		l.baseContext = ""
		l.baseExtraArgs = stripTierManagedExtraArgs(s.serviceParamsEngineFamily(s.engine), tier, l.baseExtraArgs)
	}
}

func (s *viewState) sweepBaseRequest() core.StandaloneStartRequest {
	s.syncSweepSelection()
	l := s.sweepState()
	rec := int64(8192)
	model, hasModel := s.findModelAsset(s.model)
	if hasModel {
		rec = s.recommendedStandaloneContext(model)
	}
	req := core.StandaloneStartRequest{Model: s.model, Engine: s.engine, ContextSize: rec}
	for _, p := range s.lookupServicePresets(s.model, s.engine) {
		if strings.TrimSpace(p.PresetName) == l.presetChoice {
			req = core.StandaloneStartRequest{
				PresetName: p.PresetName, Model: p.Model, Engine: p.Engine,
				ContextSize: cmp.Or(p.ContextSize, rec), GPULayers: p.GPULayers, Threads: p.Threads,
				ExtraArgs: append([]string(nil), p.ExtraArgs...),
			}
			break
		}
	}
	family := s.serviceParamsEngineFamily(s.engine)
	if l.tier != "" {
		req.ExtraArgs = core.StripTierManagedArgs(family, l.tier, req.ExtraArgs)
		params := core.ParseRunParams(family, req).WithTier(family, l.tier)
		params.ContextSize = s.clampTierContext(model, hasModel, max(rec, core.RunParamsTierMinContext(l.tier)))
		req = params.Apply(family, req)
	}
	if extra, ok := splitExtraArgs(l.baseExtraArgs); ok && len(extra) > 0 {
		req.ExtraArgs = append(append([]string(nil), req.ExtraArgs...), extra...)
	}
	if ctxVal, ok := parseSweepBaseContext(l.baseContext); ok && ctxVal > 0 {
		req.ContextSize = ctxVal
	}
	if cleaned, ok := core.SanitizeExtraArgs(req.ExtraArgs); ok {
		req.ExtraArgs = cleaned
	}
	return core.ParseRunParams(family, req).Apply(family, req)
}

func (s *viewState) sweepAxesAndError() ([]core.SweepAxis, string) {
	l := s.sweepState()
	model, hasModel := s.findModelAsset(s.model)
	return collectSweepAxes(s.serviceParamsEngineFamily(s.engine), l.values, l.customValues, model, hasModel)
}

func (s *viewState) sweepAxes() []core.SweepAxis { axes, _ := s.sweepAxesAndError(); return axes }

func (s *viewState) sweepHasOrphanedService() bool {
	hasOrphan := func(eng core.EngineState, svcs []core.EngineState) bool {
		if eng.State == "orphaned" {
			return true
		}
		return slices.ContainsFunc(svcs, func(svc core.EngineState) bool { return svc.State == "orphaned" })
	}
	return hasOrphan(s.engineState, s.managedServices) || (s.service != nil && hasOrphan(s.service.Engine(), s.service.ManagedServices()))
}

func (s *viewState) sweepEnvKey() (capturedAt, snapshot string, services []string) {
	dev, eng, svcs := s.device, s.engineState, s.managedServices
	switch {
	case s.remoteView():
		node := s.activeNode()
		dev, eng, svcs = node.DeviceSnapshot, core.EngineState{}, node.Services
	case s.service != nil:
		dev, eng, svcs = s.service.Device(), s.service.Engine(), s.service.ManagedServices()
	}
	services = make([]string, 0, len(svcs)+1)
	if eng.State != "" {
		services = append(services, fmt.Sprintf("%s:%s:%s:%.2f", eng.ServiceID, eng.State, eng.StartedAt, eng.EstimatedMemoryGB))
	}
	for _, svc := range svcs {
		services = append(services, fmt.Sprintf("%s:%s:%s:%.2f", svc.ServiceID, svc.State, svc.StartedAt, svc.EstimatedMemoryGB))
	}
	slices.Sort(services)
	return emptyText(dev.CapturedAt), string(dev.Snapshot), services
}

func (s *viewState) sweepPlanCacheKey(req core.SweepPlanRequest) string {
	model, hasModel := s.findModelAsset(s.model)
	var ctxLimit, memBytes int64
	if hasModel {
		if model.ContextLength != nil {
			ctxLimit = *model.ContextLength
		}
		if mb := model.EffectiveMemoryBytes(); mb != nil {
			memBytes = *mb
		}
	}
	capturedAt, snapshot, svcStates := s.sweepEnvKey()
	raw, _ := json.Marshal(struct {
		Node       string                `json:"node"`
		Req        core.SweepPlanRequest `json:"req"`
		CapturedAt string                `json:"captured_at"`
		Snapshot   string                `json:"snapshot"`
		Services   []string              `json:"services"`
		CtxLimit   int64                 `json:"ctx_limit"`
		MemBytes   int64                 `json:"mem_bytes"`
	}{s.activeNodeID(), req, capturedAt, snapshot, svcStates, ctxLimit, memBytes})
	return string(raw)
}

func (s *viewState) refreshSweepPlan() {
	l := s.sweepState()
	clearPlan := func() { l.planKey, l.plan, l.planErr = "", nil, nil }
	if s.model == "" || s.engine == "" || len(core.SweepAxesForFamily(s.serviceParamsEngineFamily(s.engine))) == 0 {
		clearPlan()
		return
	}
	if _, ok := parseSweepBaseContext(l.baseContext); !ok {
		clearPlan()
		return
	}
	extra, extraOK := splitExtraArgs(l.baseExtraArgs)
	if !extraOK {
		clearPlan()
		return
	}
	if _, cleanOK := core.SanitizeExtraArgs(extra); !cleanOK {
		clearPlan()
		return
	}
	base := s.sweepBaseRequest()
	if (s.remoteView() && core.HasForbiddenRemoteExtraArgs(base.ExtraArgs)) || (!s.remoteView() && core.HasForbiddenStandaloneExtraArgs(base.ExtraArgs)) {
		clearPlan()
		return
	}
	axes, axisErr := s.sweepAxesAndError()
	if axisErr != "" || len(axes) == 0 {
		clearPlan()
		return
	}
	req := core.SweepPlanRequest{Base: base, Axes: axes}
	key := s.sweepPlanCacheKey(req)
	if key == l.planKey {
		return
	}
	l.planKey, l.plan, l.planErr = key, nil, nil
	if s.service == nil {
		family := s.serviceParamsEngineFamily(s.engine)
		model, hasModel := s.findModelAsset(s.model)
		var limit *int64
		if hasModel {
			limit = model.ContextLength
		}
		items, e := core.BuildSweepItems(family, req.Base, req.Axes, limit)
		l.plan, l.planErr = &core.SweepPlan{Family: family, Items: items}, e
		return
	}
	plan, e := s.service.PlanSweepOn(s.activeNodeID(), req)
	l.plan, l.planErr = &plan, e
}

func sweepPendingCount(plan *core.SweepPlan) int {
	n := 0
	if plan != nil {
		for _, it := range plan.Items {
			if it.Status == core.SweepItemPending {
				n++
			}
		}
	}
	return n
}

func (s *viewState) sweepNodeBlockReason() string {
	switch {
	case s.remoteView() && !s.activeNode().Online:
		return l10n.TR("sweep.block.node_offline")
	case s.remoteView():
		return ""
	case s.environmentMissing() || !s.preflightReady():
		return l10n.TR("speed.block.preflight")
	case s.sweepHasOrphanedService():
		return l10n.TR("sweep.block.orphaned")
	}
	return ""
}

func (s *viewState) sweepContinueBlocked(rec core.SweepRecord) bool {
	if nodeID := cmp.Or(rec.NodeID, core.LocalNodeID); nodeID != core.LocalNodeID {
		node, ok := s.findNode(nodeID)
		return !ok || !node.Online
	}
	return s.environmentMissing()
}

func (s *viewState) sweepOnActiveNode(rec core.SweepRecord) bool {
	return cmp.Or(rec.NodeID, core.LocalNodeID) == s.activeNodeID()
}

func (s *viewState) sweepStartBlockReason() string {
	l := s.sweepState()
	if reason := s.sweepNodeBlockReason(); reason != "" {
		return reason
	}
	switch {
	case s.busy:
		return l10n.TR("speed.block.busy")
	case s.engine == "":
		return l10n.TR("sweep.block.select_model")
	case !s.remoteView() && !s.hasSelectedUsableEngine():
		el := s.eligibility(s.engine)
		switch el.State {
		case core.EngineCheckChecking:
			return l10n.TR("speed.block.checking")
		case core.EngineCheckIneligible:
			return human(el.Reason)
		default:
			return l10n.TR("sweep.block.select_model")
		}
	case len(core.SweepAxesForFamily(s.serviceParamsEngineFamily(s.engine))) == 0:
		return l10n.TR("sweep.block.engine_unsupported")
	case len(s.compatibleModelsForSelectedEngine()) == 0:
		return l10n.TR("dashboard.candidate.no_compatible_models_hint")
	case s.model == "":
		return l10n.TR("sweep.block.select_model")
	}
	if model, ok := s.findModelAsset(s.model); !ok || !model.Available || !s.compatibleModel(model) {
		return l10n.TR("sweep.block.select_model")
	}
	if _, ok := parseSweepBaseContext(l.baseContext); !ok {
		return l10n.TR("sweep.block.base_context")
	}
	extra, ok := splitExtraArgs(l.baseExtraArgs)
	if !ok {
		return l10n.TR("sweep.block.extra_args")
	}
	if _, cleanOK := core.SanitizeExtraArgs(extra); !cleanOK || core.HasForbiddenStandaloneExtraArgs(s.sweepBaseRequest().ExtraArgs) {
		return l10n.TR("sweep.block.forbidden_extra_args")
	}
	axes, axisErr := s.sweepAxesAndError()
	switch {
	case axisErr != "":
		return axisErr
	case len(axes) == 0:
		return l10n.TR("sweep.block.no_axis")
	case l.planErr != nil:
		return human(l.planErr.Code)
	case sweepPendingCount(l.plan) == 0:
		return l10n.TR("sweep.block.nothing_to_run")
	}
	if _, ok := parseSweepSpeedFloor(l.speedFloor); !ok {
		return l10n.TR("sweep.block.speed_floor")
	}
	if _, _, ok := s.sweepSmokeStartConfig(); !ok {
		return l10n.TR("sweep.block.smoke_min_pass_rate")
	}
	return ""
}
