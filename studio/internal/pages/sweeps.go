package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	sweepModeCombo  = "combo"
	sweepModeParams = "params"
)

type (
	sweepLauncher struct {
		mode, selectionKey, presetChoice, tier, speedFloor, smokeMinPassRate, baseContext, baseExtraArgs, planKey string
		smokeEnabled                                                                                              bool
		combo                                                                                                     sweepComboLauncher
		values                                                                                                    map[core.RunParamField]map[string]bool
		customValues                                                                                              map[core.RunParamField]string
		confirmServices                                                                                           []string
		plan                                                                                                      *core.SweepPlan
		planErr                                                                                                   *core.ApiError
	}
	sweepComboLauncher struct {
		engines, models            map[string]bool
		context, promoteK, planKey string
		values                     map[string]map[core.RunParamField]map[string]bool
		custom                     map[string]map[core.RunParamField]string
		plan                       *core.SweepComboPlan
		planErr                    *core.ApiError
	}
	sweepAxisOption struct{ value, label string }
	sweepAxisMeta   struct {
		ph   string
		vals []string
	}
	sweepWinKey       struct{ kind, key string }
	sweepPreviewCache struct {
		selectionKey string
		items        []core.SweepPlanItem
		axes         []core.SweepAxis
		round2Max    int
	}
	sweepUniqueIndex struct {
		values    map[string]string
		ambiguous map[string]bool
	}
	sweepItemDisplay struct {
		order                 int
		model, engine, family string
	}
	sweepRunLookup struct {
		partial                                             bool
		byPath, byRunID, byTaskID, byReportPath, byReportID sweepUniqueIndex
		displayByTaskID, displayByPath, displayByRunID      map[string]sweepItemDisplay
	}
)

var (
	sweepContextPresets = []int64{1024, 2048, 4096, 8192, 16384, 32768, 65536, 131072}
	sweepAxisTable      = map[core.RunParamField]sweepAxisMeta{
		core.SweepAxisContextSize:        {ph: "2048, 6144"},
		core.RunParamGPULayers:           {ph: "24, 48"},
		core.RunParamThreads:             {ph: "1, 2"},
		core.RunParamKVCacheType:         {vals: []string{"f16", "q8_0", "q4_0"}},
		core.RunParamBatchSize:           {ph: "256, 8192", vals: []string{"512", "1024", "2048", "4096"}},
		core.RunParamUBatchSize:          {ph: "128, 2048", vals: []string{"256", "512", "1024"}},
		core.RunParamSpecDraftMax:        {ph: "6, 12", vals: []string{"1", "2", "4", "8"}},
		core.RunParamGPUMemoryUtil:       {ph: "0.75, 0.80"},
		core.RunParamKVCacheDtype:        {vals: []string{"auto", "fp8", "fp8_e4m3", "fp8_e5m2"}},
		core.RunParamMLXKVGroupSize:      {ph: "32, 64", vals: []string{"32", "64", "128"}},
		core.RunParamMLXQuantizedKVStart: {ph: "0, 1024", vals: []string{"0", "512", "1024", "2048"}},
		core.RunParamMLXPrefillStepSize:  {ph: "512, 2048", vals: []string{"512", "1024", "2048", "4096"}},
		core.RunParamMLXMaxKVSize:        {ph: "4096, 16384", vals: []string{"4096", "8192", "16384"}},
		core.RunParamOMLXMaxConc:         {ph: "2, 6", vals: []string{"1", "4", "8", "16"}},
	}
)

// --- Shared Sweep Helpers & State ---
func sweepNodeID(raw string) string { return cmp.Or(strings.TrimSpace(raw), core.LocalNodeID) }
func sweepDoIf(cond bool, fn func()) {
	if cond {
		fn()
	}
}
func sweepBadgeIf(cond bool, label string, kind design.StateKind, st badgeStyle) {
	sweepDoIf(cond, func() { smBadge(label, kind, st) })
}
func sweepPtrInt64(p *int64) int64 {
	return pick(p != nil, func() int64 { return *p }, func() int64 { return 0 })()
}
func sweepTimeRangeDuration(from, to string) (time.Duration, bool) {
	a, e1 := time.Parse(time.RFC3339Nano, strings.TrimSpace(from))
	b, e2 := time.Parse(time.RFC3339Nano, strings.TrimSpace(to))
	return pick(e1 == nil && e2 == nil && b.After(a), b.Sub(a), 0), e1 == nil && e2 == nil && b.After(a)
}
func sweepConflictServices(e *core.ApiError) ([]string, bool) {
	if e != nil && e.Code == "conflict" && e.Details["reason"] == "sweep_services_running" {
		svcs, _ := e.Details["services"].([]string)
		return slices.Clone(svcs), true
	}
	return nil, false
}
func sweepConfirmServicesBanner(key string, show bool, services []string, confirmKey string, disabled bool, onCancel, onConfirm func()) {
	collapseReveal(key, show, 0, func() {
		noticeBanner(noticeBannerOptions{
			Key: key + "-notice", Kind: design.StateWarning, Size: bannerCompact, NoTransition: true,
			Message: trf("sweep.confirm.services", "services", strings.Join(services, ", ")),
			Actions: func() {
				outlineButton(tr("common.cancel")).OnClick(onCancel)
				primaryButton(tr(confirmKey)).Disabled(disabled).OnClick(onConfirm)
			},
		})
	})
}
func sweepIcon(icon func() *ui.SVG, sz float32, fg s.Color) ui.Element {
	return design.Icon(icon).Style(s.Width(sz), s.Height(sz), s.TextColor(fg), s.NoShrink(true))
}
func sweepIconBox(icon func() *ui.SVG, sz, iconSz, rad float32, bg, fg s.Color) {
	ui.Box().Style(s.Width(sz), s.Height(sz), s.Radius(rad), s.NoShrink(true), s.AlignSelf(s.Center), s.Background(bg), s.BorderWidth(1), s.BorderColor(design.TokensOf().Color.BorderSubtle), s.Align(s.Center), s.Justify(s.Center)).Children(func() { sweepIcon(icon, iconSz, fg) })
}
func (l *sweepComboLauncher) init() {
	if l.engines == nil {
		l.engines, l.models, l.values, l.custom = map[string]bool{}, map[string]bool{}, map[string]map[core.RunParamField]map[string]bool{}, map[string]map[core.RunParamField]string{}
	}
}
func (l *sweepComboLauncher) familyState(fam string) (map[core.RunParamField]map[string]bool, map[core.RunParamField]string) {
	l.init()
	if l.values[fam] == nil {
		l.values[fam], l.custom[fam] = map[core.RunParamField]map[string]bool{}, map[core.RunParamField]string{}
	}
	return l.values[fam], l.custom[fam]
}
func (vs *viewState) sweepState() *sweepLauncher {
	if vs.sweep == nil {
		vs.sweep = &sweepLauncher{speedFloor: strconv.Itoa(core.SweepDefaultSpeedFloorTPS), smokeMinPassRate: strconv.Itoa(int(math.Round(core.SweepDefaultSmokeMinPassRate * 100))), mode: sweepModeCombo}
	}
	vs.sweep.values, vs.sweep.customValues = pick(vs.sweep.values == nil, map[core.RunParamField]map[string]bool{}, vs.sweep.values), pick(vs.sweep.customValues == nil, map[core.RunParamField]string{}, vs.sweep.customValues)
	return vs.sweep
}

// --- Axes, Parsing & Formatting ---
func isNumericSweepAxis(f core.RunParamField) bool       { return sweepAxisTable[f].ph != "" }
func sweepCustomPlaceholder(f core.RunParamField) string { return sweepAxisTable[f].ph }
func sweepAxisLabelFor(f core.RunParamField) string {
	return l10n.T(design.ContextLocale(), "sweep.axis."+string(f))
}
func sweepAxisOptionsFor(loc string, field core.RunParamField, model core.ModelAsset, hasModel bool) []sweepAxisOption {
	if vals := sweepAxisTable[field].vals; len(vals) > 0 {
		out := make([]sweepAxisOption, len(vals))
		for i, v := range vals {
			out[i] = sweepAxisOption{v, v}
		}
		return out
	}
	switch field {
	case core.SweepAxisContextSize:
		limit := pick(hasModel, max(0, sweepPtrInt64(model.ContextLength)), int64(0))
		vals := slices.DeleteFunc(slices.Clone(sweepContextPresets), func(v int64) bool { return limit > 0 && v > limit })
		sweepDoIf(limit > 0, func() {
			vals = pick(slices.Contains(vals, limit), vals, append(vals, limit))
			vals = pick(len(vals) < 2 && limit/2 >= 256 && !slices.Contains(vals, limit/2), append(vals, limit/2), vals)
			slices.Sort(vals)
		})
		out := make([]sweepAxisOption, len(vals))
		for i, v := range vals {
			out[i] = sweepAxisOption{strconv.FormatInt(v, 10), formatContextTokens(v)}
		}
		return out
	case core.RunParamGPULayers:
		return []sweepAxisOption{{"-1", l10n.T(loc, "services.params.gpu_all")}, {"0", l10n.T(loc, "services.params.gpu_cpu")}, {"16", "16"}, {"32", "32"}, {"64", "64"}}
	case core.RunParamThreads:
		n, half := runtime.NumCPU(), strconv.Itoa(max(1, runtime.NumCPU()/2))
		return pick(n <= 1, []sweepAxisOption{{"1", "1"}}, []sweepAxisOption{{half, half}, {strconv.Itoa(n), strconv.Itoa(n)}})
	case core.RunParamFlashAttn:
		return []sweepAxisOption{{"on", l10n.T(loc, "sweep.value.on")}, {"off", l10n.T(loc, "sweep.value.off")}}
	case core.RunParamGPUMemoryUtil:
		return []sweepAxisOption{{"0.85", "85%"}, {"0.90", "90%"}, {"0.95", "95%"}}
	case core.RunParamMLXKVBits:
		return []sweepAxisOption{{"off", l10n.T(loc, "sweep.value.off") + " (FP16)"}, {"8", "8-bit"}, {"4", "4-bit"}}
	case core.RunParamOMLXMemGuard:
		return []sweepAxisOption{{"safe", l10n.T(loc, "services.params.omlx_mem_guard_safe")}, {"balanced", l10n.T(loc, "services.params.omlx_mem_guard_balanced")}, {"aggressive", l10n.T(loc, "services.params.omlx_mem_guard_aggressive")}}
	}
	return nil
}
func collectSweepAxes(family string, values map[core.RunParamField]map[string]bool, custom map[core.RunParamField]string, model core.ModelAsset, hasModel bool) ([]core.SweepAxis, string) {
	var axes []core.SweepAxis
	for _, field := range core.SweepAxesForFamily(family) {
		seen, picked := map[string]bool{}, []string(nil)
		add := func(v string) {
			if k := core.SweepValueKey(field, v); !seen[k] {
				seen[k], picked = true, append(picked, v)
			}
		}
		for _, opt := range sweepAxisOptionsFor(l10n.CurrentLocale(), field, model, hasModel) {
			if values[field][opt.value] {
				add(opt.value)
			}
		}
		if raw := strings.TrimSpace(custom[field]); isNumericSweepAxis(field) && raw != "" {
			for _, tok := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\uff0c' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }) {
				if !core.ValidSweepValue(field, tok) {
					return nil, l10n.TRf("sweep.block.custom_axis", "axis", sweepAxisLabelFor(field))
				}
				add(core.SweepValueKey(field, tok))
			}
		}
		axes = pick(len(picked) > 0, append(axes, core.SweepAxis{Field: field, Values: picked}), axes)
	}
	return axes, ""
}
func sweepValueSummaryFor(field core.RunParamField, value string) string {
	loc := design.ContextLocale()
	switch field {
	case core.SweepAxisContextSize:
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			return formatContextTokens(n)
		}
	case core.RunParamGPULayers:
		return pick(value == "-1", l10n.T(loc, "services.params.gpu_all"), pick(value == "0", l10n.T(loc, "services.params.gpu_cpu"), value))
	case core.RunParamFlashAttn:
		return l10n.T(loc, "sweep.value."+value)
	case core.RunParamMLXKVBits:
		return pick(value == "off", l10n.T(loc, "sweep.value.off")+" (FP16)", value+"-bit")
	case core.RunParamOMLXMemGuard:
		return pick(value == "safe" || value == "balanced" || value == "aggressive", l10n.T(loc, "services.params.omlx_mem_guard_"+value), value)
	}
	return value
}
func parseSweepOptionalInt(raw string, lo, hi int64) (int64, bool) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return pick(err == nil && n >= lo && n <= hi, n, int64(0)), err == nil && n >= lo && n <= hi
}
func parseSweepSpeedFloor(raw string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	ok := err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0
	return pick(ok, f, 0.0), ok
}
func (vs *viewState) sweepSmokeStartConfig() (bool, float64, bool) {
	l := vs.sweepState()
	if !l.smokeEnabled {
		return false, 0, true
	}
	raw := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(l.smokeMinPassRate), "%"))
	if raw == "" {
		return true, core.SweepDefaultSmokeMinPassRate, true
	}
	f, err := strconv.ParseFloat(raw, 64)
	ok := err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 && f <= 100
	return true, pick(ok, f/100, 0.0), ok
}
func sweepPlanExcludeDetail(status, reason string, estGB, availGB *float64) string {
	if status != core.SweepItemExcluded || reason == "" {
		return ""
	}
	detail := l10n.T(design.ContextLocale(), "sweep.exclude."+reason)
	if estGB != nil && availGB != nil {
		e, a := "", ""
		for _, p := range [5]int{1, 2, 3, 4, -1} {
			if e, a = strconv.FormatFloat(*estGB, 'f', p, 64), strconv.FormatFloat(*availGB, 'f', p, 64); e != a || *estGB <= *availGB {
				break
			}
		}
		detail += " · " + trf("sweep.preview.memory", "estimated", e, "available", a)
	}
	return detail
}
func sweepPendingItems(items []core.SweepPlanItem) (n int) {
	for _, it := range items {
		n += pick(it.Status == core.SweepItemPending, 1, 0)
	}
	return
}

// --- Planning, Validation & Launch ---
func (vs *viewState) syncSweepSelection() {
	l := vs.sweepState()
	if key := vs.engine + "\x00" + vs.model; l.selectionKey != key {
		l.selectionKey, l.confirmServices = key, nil
	}
	if l.presetChoice != "" && !slices.ContainsFunc(vs.lookupServicePresets(vs.model, vs.engine), func(p core.ServicePreset) bool { return strings.TrimSpace(p.PresetName) == l.presetChoice }) {
		l.presetChoice = ""
	}
}
func (vs *viewState) sweepBaseRequest() core.StandaloneStartRequest {
	vs.syncSweepSelection()
	l, family := vs.sweepState(), vs.serviceParamsEngineFamily(vs.engine)
	model, hasModel := vs.findModelAsset(vs.model)
	rec := pick(hasModel, func() int64 { return vs.recommendedStandaloneContext(model) }, func() int64 { return 8192 })()
	req, presets := core.StandaloneStartRequest{Model: vs.model, Engine: vs.engine, ContextSize: rec}, vs.lookupServicePresets(vs.model, vs.engine)
	if idx := slices.IndexFunc(presets, func(p core.ServicePreset) bool { return strings.TrimSpace(p.PresetName) == l.presetChoice }); idx >= 0 {
		p := presets[idx]
		req = core.StandaloneStartRequest{PresetName: p.PresetName, Model: p.Model, Engine: p.Engine, ContextSize: cmp.Or(p.ContextSize, rec), GPULayers: p.GPULayers, Threads: p.Threads, ExtraArgs: slices.Clone(p.ExtraArgs)}
	}
	sweepDoIf(l.tier != "", func() {
		req.ExtraArgs = core.StripTierManagedArgs(family, l.tier, req.ExtraArgs)
		params := core.ParseRunParams(family, req).WithTier(family, l.tier)
		params.ContextSize = vs.clampTierContext(model, hasModel, max(rec, core.RunParamsTierMinContext(l.tier)))
		req = params.Apply(family, req)
	})
	if extra, ok := splitExtraArgs(l.baseExtraArgs); ok && len(extra) > 0 {
		req.ExtraArgs = append(slices.Clone(req.ExtraArgs), extra...)
	}
	if ctxVal, ok := parseSweepOptionalInt(l.baseContext, 1, math.MaxInt64); ok && ctxVal > 0 {
		req.ContextSize = ctxVal
	}
	if cleaned, ok := core.SanitizeExtraArgs(req.ExtraArgs); ok {
		req.ExtraArgs = cleaned
	}
	return core.ParseRunParams(family, req).Apply(family, req)
}
func (vs *viewState) sweepAxesAndError() ([]core.SweepAxis, string) {
	l := vs.sweepState()
	model, hasModel := vs.findModelAsset(vs.model)
	return collectSweepAxes(vs.serviceParamsEngineFamily(vs.engine), l.values, l.customValues, model, hasModel)
}
func (vs *viewState) sweepPlanKeyChanged(slot *string, extra ...any) bool {
	dev, eng, svcs := vs.device, vs.engineState, vs.managedServices
	if vs.remoteView() {
		n := vs.activeNode()
		dev, eng, svcs = n.DeviceSnapshot, core.EngineState{}, n.Services
	} else if vs.service != nil {
		dev, eng, svcs = vs.service.Device(), vs.service.Engine(), vs.service.ManagedServices()
	}
	services := make([]string, 0, len(svcs)+1)
	for _, svc := range append([]core.EngineState{eng}, svcs...) {
		sweepDoIf(svc.State != "", func() {
			services = append(services, fmt.Sprintf("%s:%s:%s:%.2f", svc.ServiceID, svc.State, svc.StartedAt, svc.EstimatedMemoryGB))
		})
	}
	slices.Sort(services)
	raw, _ := json.Marshal(append([]any{vs.activeNodeID(), emptyText(dev.CapturedAt), string(dev.Snapshot), services}, extra...))
	changed := string(raw) != *slot
	*slot = string(raw)
	return changed
}
func (vs *viewState) refreshSweepPlan() {
	l, family := vs.sweepState(), vs.serviceParamsEngineFamily(vs.engine)
	extra, extraOK := splitExtraArgs(l.baseExtraArgs)
	_, ctxOK := parseSweepOptionalInt(l.baseContext, 1, math.MaxInt64)
	_, cleanOK := core.SanitizeExtraArgs(extra)
	base := vs.sweepBaseRequest()
	axes, axisErr := vs.sweepAxesAndError()
	if vs.model == "" || vs.engine == "" || len(core.SweepAxesForFamily(family)) == 0 || !ctxOK || !extraOK || !cleanOK || pick(vs.remoteView(), core.HasForbiddenRemoteExtraArgs(base.ExtraArgs), core.HasForbiddenStandaloneExtraArgs(base.ExtraArgs)) || axisErr != "" || len(axes) == 0 {
		l.planKey, l.plan, l.planErr = "", nil, nil
		return
	}
	req := core.SweepPlanRequest{Base: base, Axes: axes}
	model, hasModel := vs.findModelAsset(vs.model)
	if !vs.sweepPlanKeyChanged(&l.planKey, req, pick(hasModel, sweepPtrInt64(model.ContextLength), int64(0)), pick(hasModel, sweepPtrInt64(model.EffectiveMemoryBytes()), int64(0))) {
		return
	}
	if vs.service == nil {
		items, e := core.BuildSweepItems(family, req.Base, req.Axes, pick(hasModel, model.ContextLength, nil))
		l.plan, l.planErr = &core.SweepPlan{Family: family, Items: items}, e
	} else {
		plan, e := vs.service.PlanSweepOn(vs.activeNodeID(), req)
		l.plan, l.planErr = &plan, e
	}
}
func (vs *viewState) sweepComboAssets() (engines []core.EngineAsset, models []core.ModelAsset) {
	reg := vs.activeRegistry()
	for _, eng := range reg.Engines {
		if vs.isStandaloneEngineUsable(eng) {
			eng.Family = vs.serviceParamsEngineFamily(eng.Name)
			engines = append(engines, eng)
		}
	}
	return engines, slices.DeleteFunc(slices.Clone(reg.Models), func(m core.ModelAsset) bool { return !m.Available })
}
func (vs *viewState) sweepComboRequest() (req core.SweepComboRequest, engines []core.EngineAsset, models []core.ModelAsset, reason string) {
	cl := &vs.sweepState().combo
	cl.init()
	allEng, allMdl := vs.sweepComboAssets()
	var families []string
	for _, eng := range allEng {
		if cl.engines[eng.Name] {
			engines, req.Engines = append(engines, eng), append(req.Engines, eng.Name)
			sweepDoIf(!slices.Contains(families, eng.Family) && len(core.SweepAxesForFamily(eng.Family)) > 0, func() { families = append(families, eng.Family) })
		}
	}
	for _, m := range allMdl {
		sweepDoIf(cl.models[m.Name], func() { models, req.Models = append(models, m), append(req.Models, m.Name) })
	}
	ctx, ctxOK := parseSweepOptionalInt(cl.context, 1, 1<<24)
	if len(engines) == 0 || len(models) == 0 || !ctxOK {
		return req, engines, models, l10n.TR(pick(len(engines) == 0 || len(models) == 0, "sweep.combo.block.pick", "sweep.block.base_context"))
	}
	req.ContextSize = ctx
	if vs.effectiveReasoningMode() == core.ReasoningModeOn {
		k, ok := parseSweepOptionalInt(cl.promoteK, 1, core.SweepMaxItems)
		if !ok {
			return req, engines, models, l10n.TR("sweep.combo.block.promote_k")
		}
		req.PromoteK = int(k)
		for _, fam := range families {
			vals, cust := cl.familyState(fam)
			axes, axisErr := collectSweepAxes(fam, vals, cust, core.ModelAsset{}, false)
			if axisErr != "" {
				return req, engines, models, axisErr
			}
			sweepDoIf(len(axes) > 0, func() { req.Round2Axes = append(req.Round2Axes, core.SweepFamilyAxes{Family: fam, Axes: axes}) })
		}
	}
	return req, engines, models, ""
}
func (vs *viewState) refreshSweepComboPlan() {
	cl := &vs.sweepState().combo
	req, engines, models, reason := vs.sweepComboRequest()
	if reason != "" {
		cl.planKey, cl.plan, cl.planErr = "", nil, nil
		return
	}
	if !vs.sweepPlanKeyChanged(&cl.planKey, req) {
		return
	}
	if vs.service == nil {
		if norm, e := core.NormalizeSweepComboRequest(req); e != nil {
			cl.plan, cl.planErr = nil, e
		} else {
			plan := core.BuildSweepCombos(norm, engines, models)
			cl.plan, cl.planErr = &plan, core.FinishSweepComboPlan(norm, &plan)
		}
	} else {
		plan, e := vs.service.PlanSweepCombosOn(vs.activeNodeID(), req)
		cl.plan, cl.planErr = &plan, e
	}
}
func (vs *viewState) sweepContinueBlocked(rec core.SweepRecord) bool {
	if nodeID := sweepNodeID(rec.NodeID); nodeID != core.LocalNodeID {
		node, ok := vs.findNode(nodeID)
		return !ok || !node.Online
	}
	return vs.environmentMissing()
}
func (vs *viewState) sweepOnActiveNode(rec core.SweepRecord) bool {
	return sweepNodeID(rec.NodeID) == vs.activeNodeID()
}
func (vs *viewState) sweepComboBlockReason() string { return vs.sweepBlockReason(true) }
func (vs *viewState) sweepStartBlockReason() string { return vs.sweepBlockReason(false) }
func (vs *viewState) sweepBlockReason(combo bool) string {
	l, hasOrphan := vs.sweepState(), func(eng core.EngineState, svcs []core.EngineState) bool {
		return eng.State == "orphaned" || slices.ContainsFunc(svcs, func(svc core.EngineState) bool { return svc.State == "orphaned" })
	}
	switch {
	case vs.remoteView() && !vs.activeNode().Online:
		return l10n.TR("sweep.block.node_offline")
	case !vs.remoteView() && (vs.environmentMissing() || !vs.preflightReady()):
		return l10n.TR("speed.block.preflight")
	case !vs.remoteView() && (hasOrphan(vs.engineState, vs.managedServices) || (vs.service != nil && hasOrphan(vs.service.Engine(), vs.service.ManagedServices()))):
		return l10n.TR("sweep.block.orphaned")
	case vs.busy:
		return l10n.TR("speed.block.busy")
	case combo:
		if _, _, _, reason := vs.sweepComboRequest(); reason != "" {
			return reason
		}
		if l.combo.planErr != nil || l.combo.plan == nil {
			return pick(l.combo.planErr != nil, func() string { return human(l.combo.planErr.Code) }, func() string { return l10n.TR("sweep.combo.block.pick") })()
		}
	default:
		model, mOK := vs.findModelAsset(vs.model)
		_, ctxOK := parseSweepOptionalInt(l.baseContext, 1, math.MaxInt64)
		extra, extraOK := splitExtraArgs(l.baseExtraArgs)
		_, cleanOK := core.SanitizeExtraArgs(extra)
		axes, axisErr := vs.sweepAxesAndError()
		switch {
		case vs.engine == "":
			return l10n.TR("sweep.block.select_model")
		case !vs.remoteView() && !vs.hasSelectedUsableEngine():
			el := vs.eligibility(vs.engine)
			return pick(el.State == core.EngineCheckChecking, l10n.TR("speed.block.checking"), pick(el.State == core.EngineCheckIneligible, human(el.Reason), l10n.TR("sweep.block.select_model")))
		case len(core.SweepAxesForFamily(vs.serviceParamsEngineFamily(vs.engine))) == 0:
			return l10n.TR("sweep.block.engine_unsupported")
		case len(vs.compatibleModelsForSelectedEngine()) == 0:
			return l10n.TR("dashboard.candidate.no_compatible_models_hint")
		case vs.model == "" || !mOK || !model.Available || !vs.compatibleModel(model):
			return l10n.TR("sweep.block.select_model")
		case !ctxOK || !extraOK || !cleanOK || core.HasForbiddenStandaloneExtraArgs(vs.sweepBaseRequest().ExtraArgs):
			return l10n.TR(pick(!ctxOK, "sweep.block.base_context", pick(!extraOK, "sweep.block.extra_args", "sweep.block.forbidden_extra_args")))
		case axisErr != "" || len(axes) == 0:
			return cmp.Or(axisErr, l10n.TR("sweep.block.no_axis"))
		case l.planErr != nil || l.plan == nil || sweepPendingItems(l.plan.Items) == 0:
			return pick(l.planErr != nil, func() string { return human(l.planErr.Code) }, func() string { return l10n.TR("sweep.block.nothing_to_run") })()
		}
	}
	_, floorOK := parseSweepSpeedFloor(l.speedFloor)
	_, _, smokeOK := vs.sweepSmokeStartConfig()
	return pick(!floorOK, l10n.TR("sweep.block.speed_floor"), pick(!smokeOK, l10n.TR("sweep.block.smoke_min_pass_rate"), ""))
}
func (vs *viewState) activeSweepID() string {
	return pick(vs.service != nil, func() string { return vs.service.ActiveSweepID() }, func() string { return "" })()
}
func (vs *viewState) startSweep(stopRunning bool) {
	l, ctx := vs.sweepState(), vs.ctx
	floor, ok := parseSweepSpeedFloor(l.speedFloor)
	smokeEnabled, smokeMin, smokeOK := vs.sweepSmokeStartConfig()
	if !ok || !smokeOK || vs.service == nil {
		return
	}
	req := core.SweepStartRequest{NodeID: pick(vs.remoteView(), vs.activeNodeID(), ""), ReasoningMode: vs.effectiveReasoningMode(), SpeedFloorTPS: floor, SmokeEnabled: smokeEnabled, SmokeMinPassRate: smokeMin, StopRunningServices: stopRunning, ConfirmedStopServices: pick(stopRunning, slices.Clone(l.confirmServices), nil)}
	if l.mode == sweepModeCombo {
		comboReq, _, _, reason := vs.sweepComboRequest()
		if reason != "" || l.combo.plan == nil || l.combo.planErr != nil {
			return
		}
		req.Combo = &comboReq
	} else if axes, axisErr := vs.sweepAxesAndError(); axisErr != "" || len(axes) == 0 {
		return
	} else {
		req.Base, req.Axes = vs.sweepBaseRequest(), axes
	}
	vs.work(func() (string, *core.ApiError) {
		rec, e := vs.service.StartSweep(ctx, req)
		if svcs, ok := sweepConflictServices(e); ok {
			vs.updateView(func() { l.confirmServices = svcs })
			return "", nil
		}
		if e != nil {
			return "", e
		}
		vs.updateView(func() { l.confirmServices = nil; vs.upsertSweepRecord(rec); vs.openSweep(rec.ID) })
		return l10n.TR("sweep.toast.started"), nil
	})
}
func (vs *viewState) sweepEstimatedDuration(pending int) (time.Duration, bool) {
	if pending <= 0 || vs.model == "" || vs.engine == "" {
		return 0, false
	}
	model, hasModel := vs.findModelAsset(vs.model)
	modelPath, family, total, count := pick(hasModel, cleanMatchPath(model.Path), ""), vs.serviceParamsEngineFamily(vs.engine), time.Duration(0), 0
	for _, run := range vs.historyRuns() {
		rp, rf := cleanMatchPath(emptyText(run.ModelPath)), strings.TrimSpace(emptyText(run.EngineFamily))
		if (run.Status == "complete" || run.Status == "completed") && emptyText(run.Bundle) == core.SweepBundle && pick(modelPath != "" && rp != "", rp == modelPath, emptyText(run.ModelName) == vs.model) && pick(rf != "" && family != "", strings.EqualFold(rf, family), emptyText(run.Engine) == vs.engine) {
			if d, ok := sweepTimeRangeDuration(emptyText(run.StartedAt), emptyText(run.FinishedAt)); ok {
				total, count = total+d, count+1
			}
		}
	}
	return pick(count > 0, (total/time.Duration(max(1, count)))*time.Duration(pending), 0), count > 0
}

// --- Shared Launcher Controls & Views ---
func attachSweepScroll(host ui.Element, key string, surface s.Color, persist bool, scAttrs []s.Attr, content func()) {
	var scState *ui.ScrollState
	if persist {
		if slot := pageWindowState(sweepWinKey{"scroll", key}, ui.NewScrollState); slot != nil {
			scState = *slot
		}
	}
	scState = cmp.Or(scState, ui.NewScrollState())
	host.Children(func() {
		sc := design.ScrollView(design.ScrollViewOptions{}).Key("sweep-scroll-" + key).Style(scAttrs...).TrackScroll(scState).Scrollbars(false)
		sc.Children(content)
		design.RenderOverlayScrollbars(host, sc, design.OverlayScrollbarOptions{Key: "sweep-sb-" + key, Scroll: scState, Vertical: true, HitZoneWidth: scrollbarGutter, SurfaceColor: surface})
	})
}
func sweepCheckIndicatorSized(checked bool, boxSize, iconSize, rad float32) {
	t := design.TokensOf()
	ui.Box().Style(s.Width(boxSize), s.Height(boxSize), s.Radius(rad), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center), pick(checked, s.Background(t.Color.Active.Solid), s.Of(s.Background(t.Color.Surface), s.BorderWidth(1), s.BorderColor(t.Color.BorderStrong)))).Children(func() {
		sweepDoIf(checked, func() { sweepIcon(remixicon.Check, iconSize, solidContrastFg(t.Color.Active.Solid)).Role(ui.RoleNone) })
	})
}
func applySweepSelectableStyle(el ui.Element, selected bool, hoverBorder, defaultBorder s.Color) {
	t, sc := design.TokensOf(), design.StateScale(design.StateActive)
	el.Style(s.BorderWidth(1), pick(selected, s.Of(s.Background(sc.SubtleBg), s.BorderColor(pick(currentPreferences().HighContrast, sc.Solid, sc.Border))), s.Of(s.Background(t.Color.Surface), s.BorderColor(defaultBorder), s.Hover(s.Background(t.Color.SurfaceHover), s.BorderColor(hoverBorder)), s.Pressed(s.Background(t.Color.SurfacePressed), s.BorderColor(t.Color.BorderStrong)))))
}
func sweepOptionChip(key, label string, checked *bool) {
	sweepOptionChipSig(key, label, bindSignal(checked, true))
}
func sweepOptionChipSig(key, label string, sig *ui.Signal[bool]) {
	t, scale, checked := design.TokensOf(), design.StateScale(design.StateActive), sig.Peek()
	chip := ui.CheckboxBase(sig).Key(key).Label(label).Style(s.NoShrink(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.MinHeight(28), s.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlX), s.Radius(t.Radius.Control))
	applySweepSelectableStyle(chip, checked, t.Color.BorderStrong, t.Color.BorderDefault)
	chip.Children(func() {
		sweepCheckIndicatorSized(checked, 12, 9, 3)
		ui.Box().Style(s.MinWidth(boldStableWidth(label, t.Type.Caption))).Children(func() {
			ui.Text(label).Style(scFont(t.Type.Caption, s.Weight(pick(checked, 700, 400)), pick(checked, scale.Fg, t.Color.FgPrimary), true), s.SingleLine(true))
		})
	})
}
func sweepSectionHeader(title string, leading, trailing func()) {
	t := design.TokensOf()
	hWrap(t.Space.Rel.Tight, func() {
		hCenter(t.Space.Rel.Tight, func() {
			sweepDoIf(leading != nil, leading)
			balancedText(title).Style(scFont(t.Type.Caption, s.Bold, t.Color.FgPrimary, false), s.Grow(1), s.MinWidth(0))
		}).Style(s.Grow(1), s.MinWidth(120))
		sweepDoIf(trailing != nil, func() { hWrapCenter(t.Space.Rel.Atomic, trailing).Style(s.MaxWidth(s.Percent(100))) })
	}).Style(s.PaddingY(t.Space.Inset.NestedY))
}
func (vs *viewState) sweepModeSwitch() bool { return vs.sweepModeSwitchWithParams(nil) }
func (vs *viewState) sweepModeSwitchWithParams(paramsBody func()) bool {
	if vs.speed == nil || !vs.speed.sweep {
		return false
	}
	l, t := vs.sweepState(), design.TokensOf()
	vStack(0, func() {
		hWrap(t.Space.Rel.Group, func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				secondaryCaption(tr("sweep.mode.label")).Style(s.FontWeight(s.Bold), s.SingleLine(true))
				segmentedControl(tr("sweep.mode.label"), &l.mode, []design.NativeSelectOption[string]{{Value: sweepModeCombo, Label: tr("sweep.mode.combo")}, {Value: sweepModeParams, Label: tr("sweep.mode.params")}})
			}).Style(s.MaxWidth(s.Percent(100)))
			ui.Box().Style(s.Grow(1))
			bt := trf("sweep.bundle.summary", "bundle", core.SweepBundle)
			var txtEl ui.Element
			hCenter(t.Space.Rel.Atomic, func() {
				sweepIcon(remixicon.SlidersHorizontal, 13, t.Color.FgSecondary)
				txtEl = captionNum(bt).Style(s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
			}).Style(s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedX), s.Radius(t.Radius.Full), s.Background(t.Color.Sunken), pick(currentPreferences().HighContrast, s.Of(s.BorderWidth(1), s.BorderColor(t.Color.BorderStrong)), s.Of())).Label(bt)
			design.TooltipIfTruncated(txtEl, bt, bt, t.Type.Caption, false)
		})
		modeIdx := pick(l.mode == sweepModeCombo, 0, 1)
		swap := design.BeginViewSwapKeyed("pages.sweep.mode", fmt.Sprint(modeIdx), modeIdx, true)
		ui.Column().Key("sweep-mode-panels").Style(s.Width(s.Fill), sizeHeightTransition()).Children(func() {
			if body := pick(l.mode == sweepModeCombo, vs.sweepComboSelection, paramsBody); body != nil {
				panel := ui.Column().Key(fmt.Sprintf("sweep-mode-panel-%d", modeIdx)).Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Group), s.PaddingTop(t.Space.Inset.NestedX))
				swap.Enter(panel)
				panel.Children(body)
			}
		})
	})
	return l.mode == sweepModeCombo || paramsBody != nil
}
func (vs *viewState) renderSweepSmokeAndReasoning() {
	l, t := vs.sweepState(), design.TokensOf()
	kp := pick(l.mode == sweepModeCombo, "sweep-combo-smoke", "sweep-params-smoke")
	cardDivider()
	ui.Column().Key(kp).Style(s.Width(s.Fill), s.Gap(0)).Children(func() {
		labeledSwitchRow(tr("sweep.smoke.label"), "", tr("sweep.smoke.label"), &l.smokeEnabled)
		collapseRevealPadded(kp+"-threshold", l.smokeEnabled, collapseSpacing{Top: t.Space.Inset.NestedY}, func() {
			ui.Box().Style(s.Width(s.Fill), s.MaxWidth(240)).Children(func() { monoField(tr("sweep.smoke.min_pass_rate"), "", "75", "", &l.smokeMinPassRate) })
		})
	})
	cardDivider()
	ui.Column().Key("sweep-reasoning-mode").Style(s.Width(s.Fill), s.Gap(0)).Children(func() {
		vs.reasoningModeView()
		collapseRevealPadded("sweep-reasoning-measure-only", vs.effectiveReasoningMode() != core.ReasoningModeOn, collapseSpacing{Top: t.Space.Inset.ControlY}, func() {
			secondaryCaption(tr(pick(l.mode == sweepModeCombo, "sweep.combo.measure_only", "sweep.measure_only")))
		})
	})
}
func (vs *viewState) sweepSelection() bool {
	if vs.speed == nil || !vs.speed.sweep || vs.sweepState().mode == sweepModeCombo {
		return false
	}
	vs.syncSweepSelection()
	l, t, family := vs.sweepState(), design.TokensOf(), vs.serviceParamsEngineFamily(vs.engine)
	if vs.engine != "" && len(core.SweepAxesForFamily(family)) == 0 {
		compactNotice(design.StateWarning, tr("sweep.block.engine_unsupported"))
		return true
	}
	ui.Column().Key("sweep-base-box").Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(0), sizeHeightTransition()).Children(func() {
		cardDivider()
		sweepSectionHeader(tr("sweep.section.base"), func() { sweepIcon(remixicon.Settings, 14, t.Color.FgSecondary) }, func() {
			p, loc := core.ParseRunParams(family, vs.sweepBaseRequest()), design.ContextLocale()
			key, val := pick(family == "" || family == "llama-cpp", "common.max_concurrency", pick(family == "vllm", "sweep.fixed.max_num_seqs", "")), pick(family == "vllm", pick(p.MaxNumSeqs != "", "--max-num-seqs "+p.MaxNumSeqs, l10n.T(loc, "common.default")), pick(p.ParallelSlots != "", "-np "+p.ParallelSlots, l10n.T(loc, "common.default")))
			if key != "" {
				hWrapCenter(t.Space.Rel.Atomic, func() {
					ft := tr(key) + ": " + val
					design.TooltipIfTruncated(captionNum(ft).Style(s.MinWidth(0), s.SingleLine(true)), ft, ft, t.Type.Caption, false)
					smBadge(tr("sweep.fixed.readonly_badge"), design.StateNeutral, badgeOutline)
				}).Style(s.MaxWidth(s.Percent(100)))
			}
		})
		vStack(t.Space.Rel.Group, func() {
			bindSignal(&l.tier, true, func(next string) {
				if l.tier = next; next != "" {
					l.baseContext, l.baseExtraArgs = "", stripTierManagedExtraArgs(vs.serviceParamsEngineFamily(vs.engine), next, l.baseExtraArgs)
				}
			})
			segmentedField(tr("sweep.tier.label"), "", &l.tier, []design.NativeSelectOption[string]{{Value: "", Label: tr("sweep.tier.none")}, {Value: serviceParamsTierBalanced, Label: tr("services.params.tier.balanced")}, {Value: serviceParamsTierMemory, Label: tr("services.params.tier.memory")}, {Value: serviceParamsTierThroughput, Label: tr("services.params.tier.throughput")}})
			presetOpts := []design.NativeSelectOption[string]{{Value: "", Label: tr("sweep.base.default")}}
			for _, p := range vs.lookupServicePresets(vs.model, vs.engine) {
				if name := strings.TrimSpace(p.PresetName); name != "" {
					presetOpts = append(presetOpts, design.NativeSelectOption[string]{Value: name, Label: name})
				}
			}
			bindSignal(&l.presetChoice, true, func(string) { l.baseContext, l.confirmServices = "", nil })
			ui.Box().Style(s.Width(s.Fill), s.Columns(s.Repeat(contentColumns(260, 2), s.Fr(1))), s.Gap(t.Space.Rel.Group)).Children(func() {
				selectField(tr("sweep.base.label"), "", &l.presetChoice, presetOpts)
				monoField(tr("sweep.speed_floor.label"), "", "20", "", &l.speedFloor)
				monoField(tr("sweep.base.context_label"), "", tr("sweep.base.context_placeholder"), "", &l.baseContext)
				monoField(tr("sweep.base.extra_args_label"), "", tr("sweep.base.extra_args_placeholder"), "", &l.baseExtraArgs)
			})
			vs.renderSweepSmokeAndReasoning()
		}).Style(s.PaddingY(t.Space.Inset.NestedY))
	})
	model, hasModel := vs.findModelAsset(vs.model)
	renderSweepAxisSection("", tr("sweep.section.axes"), nil, family, l.values, l.customValues, model, hasModel)
	vs.refreshSweepPlan()
	hasInput := slices.ContainsFunc(slices.Collect(maps.Values(l.customValues)), func(v string) bool { return strings.TrimSpace(v) != "" }) || slices.ContainsFunc(slices.Collect(maps.Values(l.values)), func(m map[string]bool) bool { return slices.Contains(slices.Collect(maps.Values(m)), true) })
	var axes []core.SweepAxis
	vs.renderSweepPlanPreview(false, l.selectionKey, l.planErr, pick(l.plan != nil, func() []core.SweepPlanItem { return l.plan.Items }, func() []core.SweepPlanItem { return nil })(), hasInput,
		func(cache *sweepPreviewCache) { axes, _ = vs.sweepAxesAndError(); cache.axes = axes },
		func(items []core.SweepPlanItem, pending int, stale bool, cache *sweepPreviewCache) string {
			sweepDoIf(stale && cache != nil, func() { axes = cache.axes })
			eta, ok := vs.sweepEstimatedDuration(pending)
			return trf("sweep.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending) + pick(ok, " · "+trf("sweep.preview.eta", "duration", formatDurationFor(design.ContextLocale(), eta)), "")
		},
		func(it core.SweepPlanItem, fg s.Color) {
			parts := make([]string, len(axes))
			for i, ax := range axes {
				parts[i] = sweepAxisLabelFor(ax.Field) + ": " + sweepValueSummaryFor(ax.Field, it.Values[ax.Field])
			}
			ui.Text(strings.Join(parts, " · ")).Style(scFont(t.Type.Caption, 400, fg, true), s.Grow(1), s.MinWidth(120))
		})
	return true
}
func (vs *viewState) sweepComboSelection() {
	l, t := vs.sweepState(), design.TokensOf()
	cl := &l.combo
	cl.init()
	engines, models := vs.sweepComboAssets()
	var pickedEngines, pickedModels int
	ui.Box().Key("sweep-combo-pick-grid").Style(s.Width(s.Fill), s.Columns(s.Repeat(contentColumns(320, 2), s.Fr(1))), s.Gap(t.Space.Rel.Group)).Children(func() {
		pickedEngines = renderSweepComboPickerCard("sweep-combo-engines", "eng", tr("sweep.combo.engines"), remixicon.Server, engines, cl.engines,
			func(e core.EngineAsset) string { return e.Name },
			func(e core.EngineAsset, q string) bool {
				return selectQueryMatches(q, e.Name, computeBackendChoiceLabel(e.Name, vs.engineComputeBackend(e)))
			},
			func(e core.EngineAsset, checked bool, onChange func(bool)) {
				b := vs.engineComputeBackend(e)
				sweepAssetCheckRow("combo-eng-"+e.Name, computeBackendChoiceLabel(e.Name, b), e.Name, checked, onChange, func() { engineIconBox(vs.engineIconHint(e.Name), 22, t.Radius.SM) }, func() { computeBackendBadge(b) })
			})
		pickedModels = renderSweepComboPickerCard("sweep-combo-models", "mdl", tr("sweep.combo.models"), remixicon.Box, models, cl.models,
			func(m core.ModelAsset) string { return m.Name },
			func(m core.ModelAsset, q string) bool { return selectQueryMatches(q, m.Name, modelLabel(m)) },
			func(m core.ModelAsset, checked bool, onChange func(bool)) {
				tag := core.ModelFormatLabel(m.Format)
				sweepAssetCheckRow("combo-mdl-"+m.Name, modelLabel(m), m.Name, checked, onChange, func() { modelIconBox(vs.modelIconHint(m.Name), 22, t.Radius.SM) }, func() { sweepBadgeIf(tag != "", tag, design.StateNeutral, badgeOutline) })
			})
	})
	thinking, cols := vs.effectiveReasoningMode() == core.ReasoningModeOn, contentColumns(220, 3)
	promoteField := func() {
		monoField(tr("sweep.combo.promote_k"), "", strconv.Itoa(core.SweepDefaultPromoteK), "", &cl.promoteK)
	}
	ui.Column().Key("sweep-combo-round1-settings").Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
		cardDivider()
		ui.Column().Key("sweep-combo-r1-fields").Style(s.Width(s.Fill), s.Gap(0)).Children(func() {
			ui.Box().Style(s.Width(s.Fill), s.Columns(s.Repeat(cols, s.Fr(1))), s.Gap(t.Space.Rel.Group)).Children(func() {
				monoField(tr("sweep.combo.context"), "", strconv.FormatInt(core.SweepDefaultComboContext, 10), "", &cl.context)
				monoField(tr("sweep.speed_floor.label"), "", "20", "", &l.speedFloor)
				sweepDoIf(cols == 3, func() {
					ui.Box().Key("sweep-combo-promote-slot").Style(s.Width(s.Fill), s.MinWidth(0)).Children(func() { sweepDoIf(thinking, promoteField) })
				})
			})
			collapseRevealPadded("sweep-combo-promote-compact", cols < 3 && thinking, collapseSpacing{Top: t.Space.Inset.NestedX}, promoteField)
		})
		vs.renderSweepSmokeAndReasoning()
	})
	seenFam := map[string]bool{}
	for _, eng := range engines {
		if fam := eng.Family; len(core.SweepAxesForFamily(fam)) > 0 && !seenFam[fam] {
			seenFam[fam] = true
			active := thinking && slices.ContainsFunc(engines, func(e core.EngineAsset) bool { return e.Family == fam && cl.engines[e.Name] })
			collapseReveal("sweep-combo-r2-"+fam, active, 0, func() {
				vals, cust := cl.familyState(fam)
				renderSweepAxisSection("combo-"+fam+"-", trf("sweep.combo.round2_family", "family", pick(fam == "vllm", "vLLM", starterEngineLabel(fam))), func() { engineIconBox(fam, 20, t.Radius.SM) }, fam, vals, cust, core.ModelAsset{}, false)
			})
		}
	}
	vs.refreshSweepComboPlan()
	liveItems, round2Max := pick(cl.plan != nil, func() []core.SweepPlanItem { return cl.plan.Items }, func() []core.SweepPlanItem { return nil })(), pick(cl.plan != nil, func() int { return cl.plan.Round2Max }, func() int { return 0 })()
	vs.renderSweepPlanPreview(true, "", cl.planErr, liveItems, pickedEngines > 0 && pickedModels > 0,
		func(cache *sweepPreviewCache) { cache.round2Max = round2Max },
		func(items []core.SweepPlanItem, pending int, stale bool, cache *sweepPreviewCache) string {
			r2 := pick(stale && cache != nil, func() int { return cache.round2Max }, func() int { return round2Max })()
			return pick(thinking, trf("sweep.combo.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending, "round2", r2), trf("sweep.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending))
		},
		func(it core.SweepPlanItem, fg s.Color) {
			engineIconBox(vs.engineIconHint(it.Request.Engine), 18, t.Radius.SM)
			ui.Text(it.Request.Engine+" · "+it.Request.Model).Style(s.FontSize(t.Type.Caption), s.TextColor(fg), s.Grow(1), s.MinWidth(120))
		})
}
func (vs *viewState) renderSweepPlanPreview(combo bool, selKey string, planErr *core.ApiError, live []core.SweepPlanItem, hasInput bool, onFresh func(*sweepPreviewCache), summaryFn func([]core.SweepPlanItem, int, bool, *sweepPreviewCache) string, bodyFn func(core.SweepPlanItem, s.Color)) {
	cache, items, stale := pageWindowState(sweepWinKey{"preview", pick(combo, "combo", "params")}, func() sweepPreviewCache { return sweepPreviewCache{} }), ([]core.SweepPlanItem)(nil), false
	if planErr == nil && len(live) > 0 {
		if items = live; cache != nil {
			cache.selectionKey, cache.items = selKey, live
			onFresh(cache)
		}
	} else if cache != nil {
		if sameSel := selKey == "" || cache.selectionKey == selKey; planErr == nil && hasInput && sameSel && len(cache.items) > 0 {
			items, stale = cache.items, true
		} else if !sameSel || !hasInput {
			cache.items, cache.axes = nil, nil
		}
	}
	t, pKey := design.TokensOf(), pick(combo, "sweep-combo-preview", "sweep-preview")
	summary := pick(len(items) > 0, func() string { return summaryFn(items, sweepPendingItems(items), stale, cache) }, func() string { return "" })()
	collapseReveal(pKey+"-reveal", len(items) > 0, 0, func() {
		ui.Column().Key(pKey).Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Tight), s.Opacity(pick(stale, float32(0.55), float32(1))), sizeHeightTransition()).Children(func() {
			cardDivider()
			hWrap(t.Space.Rel.Tight, func() {
				sweepIcon(remixicon.List, 14, t.Color.FgSecondary)
				ui.Text(tr("sweep.section.preview")).Style(scFont(t.Type.Caption, s.Bold, t.Color.FgPrimary, false), s.NoShrink(true), s.SingleLine(true))
				ui.Box().Style(s.Grow(1))
				prettyText(summary).Style(scFont(t.Type.Caption, 400, t.Color.FgSecondary, true))
			}).Style(s.PaddingY(t.Space.Inset.ControlY))
			host := cardInsetWell(ui.Column().Key("sweep-preview-scroll-host-"+pKey).Style(s.Width(s.Fill), s.MinHeight(120), s.MaxHeight(220), s.Overflow(s.Clip)))
			attachSweepScroll(host, "preview-"+pKey, t.Color.Sunken, true, []s.Attr{s.Width(s.Fill), s.MaxHeight(220)}, func() {
				vStack(t.Space.Rel.Atomic, func() {
					for _, it := range items {
						excluded := it.Status == core.SweepItemExcluded
						hWrap(t.Space.Rel.Tight, func() {
							ui.Box().Style(s.Width(28), s.NoShrink(true)).Children(func() { mutedNum(fmt.Sprintf("#%d", it.Index+1)).Style(s.SingleLine(true)) })
							bodyFn(it, pick(excluded, t.Color.FgTertiary, t.Color.FgPrimary))
							if excluded {
								ui.Box().Style(s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), s.Radius(t.Radius.Control), s.Background(t.Color.Surface), pick(currentPreferences().HighContrast, s.Of(s.BorderWidth(1), s.BorderColor(t.Color.BorderStrong)), s.Of())).Children(func() {
									prettyText(sweepPlanExcludeDetail(it.Status, it.Reason, it.EstimatedGB, it.AvailableGB)).Style(scFont(currentTheme().Rem(.86), 400, t.Color.FgSecondary, true), s.MinWidth(0))
								})
							} else {
								smBadge(tr("sweep.item.status.pending"), design.StateActive, badgeDot)
							}
						}).Style(s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), s.Radius(t.Radius.SM))
					}
				}).Style(s.PaddingY(t.Space.Inset.ControlY), s.PaddingStart(t.Space.Inset.NestedY), s.PaddingEnd(max(t.Space.Inset.NestedX, scrollbarGutter)))
			})
		})
	})
	vs.sweepStartRow()
}
func sweepAssetCheckRow(key, a11y, title string, checked bool, onChange func(bool), leading, trailing func()) {
	t, sig := design.TokensOf(), ui.NewSignal(checked)
	ui.Watch(sig.Get, func(v, _ bool) { sweepDoIf(onChange != nil && v != checked, func() { onChange(v) }) })
	row := ui.CheckboxBase(sig).Key(key).Label(a11y).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), s.Radius(t.Radius.None), s.Background(pick(checked, t.Color.AccentSelection, s.Transparent)), s.Hover(s.Background(pick(checked, t.Color.AccentSelection, t.Color.SurfaceHover))), s.Pressed(s.Background(t.Color.SurfacePressed)))
	var txt ui.Element
	row.Children(func() {
		sweepCheckIndicatorSized(checked, 15, 11, max(float32(4), t.Radius.SM-1))
		leading()
		txt = ui.Text(title).Style(scFont(t.Type.Caption, s.Weight(pick(checked, 700, 400)), pick(checked, t.Color.FgPrimary, t.Color.FgSecondary), false), s.SingleLine(true), s.Grow(1), s.MinWidth(0)).TruncateMiddle()
		trailing()
	})
	tooltipOnParentIfTruncated(row, txt, title, t.Type.Caption, pick(checked, 700, 400))
}
func renderSweepComboPickerCard[T any](cardKey, short, title string, icon func() *ui.SVG, items []T, sel map[string]bool, nameFn func(T) string, matchFn func(T, string) bool, renderRow func(T, bool, func(bool))) int {
	t, picked := design.TokensOf(), 0
	for _, it := range items {
		picked += pick(sel[nameFn(it)], 1, 0)
	}
	search := cmp.Or(pageWindowState(sweepWinKey{"search", "combo-" + short + "-search"}, func() selectSearchState { return selectSearchState{} }), &selectSearchState{})
	querySig, countMinW := bindSignal(&search.query, false), tabularSampleWidth(fmt.Sprintf("%d / %d", len(items), len(items)), currentTheme().Rem(.86), 400)+t.Space.Rel.Tight*2+2
	ui.Column().Key(cardKey).Role(ui.RoleGroup).Label(title).Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Tight)).Children(func() {
		sweepSectionHeader(title, func() { sweepIcon(icon, 14, t.Color.FgSecondary) }, func() {
			smBadge(fmt.Sprintf("%d / %d", picked, len(items)), design.StateNeutral, badgeSoft).Style(s.MinWidth(countMinW))
		})
		multiSelectFilterToolbar("combo-"+short+"-bar", title, &search.query, len(items), picked == len(items), picked == 0, func() {
			for q, i := querySig.Peek(), 0; i < len(items); i++ {
				sweepDoIf(matchFn(items[i], q), func() { sel[nameFn(items[i])] = true })
			}
			notifyActiveView()
		}, func() { clear(sel); notifyActiveView() })
		host := cardInsetWell(ui.Column().Key("sweep-combo-scroll-host-"+cardKey).Style(s.Width(s.Fill), s.Height(196), s.Overflow(s.Clip)))
		attachSweepScroll(host, "combo-"+cardKey, t.Color.Sunken, true, []s.Attr{s.Width(s.Fill), s.Grow(1), s.MinHeight(0)}, func() {
			ui.Dynamic(func() {
				q, matched := querySig.Get(), 0
				vStack(0, func() {
					for _, item := range items {
						if matchFn(item, q) {
							sweepDoIf(matched > 0, func() { cardDivider() })
							matched++
							name := nameFn(item)
							renderRow(item, sel[name], func(next bool) { sel[name] = next; notifyActiveView() })
						}
					}
					sweepDoIf(matched == 0, func() { studioSelectNoMatch(q, len(items)) })
				}).Style(s.PaddingEnd(max(t.Space.Inset.ControlY, scrollbarGutter)))
			})
		})
	})
	return picked
}
func renderSweepAxisSection(keyPrefix, title string, leading func(), family string, values map[core.RunParamField]map[string]bool, custom map[core.RunParamField]string, model core.ModelAsset, hasModel bool) {
	fields := core.SweepAxesForFamily(family)
	if len(fields) == 0 {
		return
	}
	c, t, compact := ui.Current(), design.TokensOf(), isCompactContent(600)
	leading = pick(leading != nil, leading, func() { sweepIcon(remixicon.SlidersHorizontal, 14, t.Color.FgSecondary) })
	ui.Column().Key(keyPrefix+"sweep-axes-box").Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(0), siblingPositionTransition()).Children(func() {
		cardDivider()
		sweepSectionHeader(title, leading, nil)
		for idx, field := range fields {
			sweepDoIf(idx > 0, func() { cardDivider() })
			values[field] = pick(values[field] == nil, map[string]bool{}, values[field])
			axisTitle := sweepAxisLabelFor(field)
			body := func() {
				lblEl := func() { balancedText(axisTitle).Style(scFont(t.Type.Caption, s.Bold, t.Color.FgPrimary, false)) }
				pick(compact, lblEl, func() { ui.Box().Style(s.Width(currentTheme().Rem(9.2)), s.NoShrink(true)).Children(lblEl) })()
				ui.Row().Key(keyPrefix+"sweep-axis-"+string(field)).Style(s.Grow(1), s.MinWidth(0), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Role(ui.RoleGroup).Label(axisTitle).Children(func() {
					for _, opt := range sweepAxisOptionsFor(design.ContextLocale(), field, model, hasModel) {
						sig := ui.NewSignal(values[field][opt.value])
						ui.Watch(sig.Get, func(v, _ bool) {
							sweepDoIf(values[field][opt.value] != v, func() { values[field][opt.value] = v; notifyActiveView() })
						})
						sweepOptionChipSig(fmt.Sprintf("%s%s-%s-%d", keyPrefix, field, opt.value, idx), opt.label, sig)
					}
					if isNumericSweepAxis(field) {
						curVal, ph := custom[field], trf("sweep.axis.custom_placeholder", "example", sweepCustomPlaceholder(field))
						slot := cmp.Or(pageWindowState(sweepWinKey{"custom", keyPrefix + string(field)}, func() string { return curVal }), &curVal)
						*slot = curVal
						sig := bindSignal(slot, false, func(val string) { custom[field] = val })
						sweepDoIf(sig.Peek() != curVal, func() {
							c.Post(func() { sweepDoIf(custom[field] == curVal && sig.Peek() != curVal, func() { sig.Set(curVal) }) })
						})
						design.TextBox(sig, design.TextBoxOptions{Placeholder: ph, OnSubmit: notifyActiveView}).Key(keyPrefix+"sweep-custom-"+string(field)).Style(s.Radius(t.Radius.Control), s.MinHeight(28), s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), s.FontSize(t.Type.Caption), s.Width(240), s.MaxWidth(s.Percent(100))).Label(axisTitle + " · " + ph)
					}
				})
			}
			pick(compact, func() ui.Element { return vStack(t.Space.Rel.Atomic, body) }, func() ui.Element { return hRow(t.Space.Rel.Group, body) })().Style(s.PaddingY(t.Space.Inset.NestedY))
		}
	})
}
func (vs *viewState) sweepStartRow() {
	l, t, active := vs.sweepState(), design.TokensOf(), vs.activeSweepID()
	reason := pick(active == "", func() string { return vs.sweepBlockReason(l.mode == sweepModeCombo) }, func() string { return "" })()
	showActive, showConfirm := active != "", active == "" && len(l.confirmServices) > 0
	collapseReveal("sweep-start-active", showActive, 0, func() {
		noticeBanner(noticeBannerOptions{
			Key: "sweep-start-active-notice", Kind: design.StateInfo, Size: bannerCompact, Message: tr("sweep.active.running"), NoTransition: true,
			Actions: func() {
				_, ok := vs.findSweepRecord(active)
				sweepDoIf(ok, func() {
					outlineButton(tr("sweep.action.view_progress")).OnClick(func() { vs.openSweep(active); vs.notify() })
				})
				outlineButton(tr("sweep.action.cancel")).Disabled(vs.sweepResultUI().cancellingID == active).OnClick(func() { vs.cancelSweep(active); vs.notify() })
			},
		})
	})
	vs.renderSweepStartReasonBanner(!showActive && reason != "", reason)
	sweepConfirmServicesBanner("sweep-start-confirm", showConfirm, l.confirmServices, "sweep.confirm.stop_and_start", reason != "", func() { l.confirmServices = nil; vs.notify() }, func() { vs.startSweep(true); vs.notify() })
	vs.renderBenchmarkProcessInterference("sweep-process-interference", !showActive && !showConfirm)
	collapseReveal("sweep-start-submit", !showActive && !showConfirm, t.Space.Rel.Group, func() {
		cardDivider()
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Align(s.Center)).Children(func() {
			leadingIconButton(design.ButtonPrimary, remixicon.Play, tr("sweep.action.start")).Disabled(reason != "").OnClick(func() { vs.startSweep(false); vs.notify() })
		})
	})
}

// --- History Lookup, Recent Rows & List Rows ---
func (idx *sweepUniqueIndex) add(key, sweepID string) {
	if key == "" || sweepID == "" || idx.ambiguous[key] {
		return
	}
	if prev, ok := idx.values[key]; ok && prev != sweepID {
		delete(idx.values, key)
		setMap(&idx.ambiguous, key, true)
		return
	}
	setMap(&idx.values, key, sweepID)
}
func (idx sweepUniqueIndex) get(key string) string {
	return pick(key == "" || idx.ambiguous[key], "", idx.values[key])
}
func normalizeReportLookupKey(raw string) string {
	t := strings.TrimSpace(raw)
	return pick(t == "" || strings.HasPrefix(t, "remote://"), t, cleanMatchPath(t))
}
func (vs *viewState) buildSweepRunLookup() sweepRunLookup {
	return vs.buildSweepRunLookupForNode(vs.activeNodeID())
}
func (vs *viewState) buildSweepRunLookupForNode(nodeID string) sweepRunLookup {
	targetNode, lookup, order := sweepNodeID(nodeID), sweepRunLookup{partial: vs.sweepsPartial || vs.sweepsError != nil}, 0
	reg := func(idx *sweepUniqueIndex, dst *map[string]sweepItemDisplay, id string, norm func(string) string, disp sweepItemDisplay, a, b string, extra []string) {
		for _, k := range [2]string{norm(a), norm(b)} {
			idx.add(k, id)
			if _, ok := (*dst)[k]; k != "" && !ok {
				setMap(dst, k, disp)
			}
		}
		for _, v := range extra {
			idx.add(norm(v), id)
		}
	}
	for _, rec := range vs.sweeps {
		if rec.ID == "" || sweepNodeID(rec.NodeID) != targetNode {
			continue
		}
		for _, it := range rec.Items {
			order++
			disp := sweepItemDisplay{order, strings.TrimSpace(it.Request.Model), strings.TrimSpace(it.Request.Engine), cmp.Or(it.Family, rec.Family)}
			reg(&lookup.byPath, &lookup.displayByPath, rec.ID, cleanMatchPath, disp, it.RunPath, it.SmokeRunPath, it.PriorRunPaths)
			reg(&lookup.byRunID, &lookup.displayByRunID, rec.ID, strings.TrimSpace, disp, it.RunID, it.SmokeRunID, it.PriorRunIDs)
			reg(&lookup.byTaskID, &lookup.displayByTaskID, rec.ID, strings.TrimSpace, disp, it.TaskID, it.SmokeTaskID, it.PriorTaskIDs)
			for _, rawRep := range [2]string{it.ReportPath, it.SmokeReportPath} {
				repKey := normalizeReportLookupKey(rawRep)
				lookup.byReportPath.add(repKey, rec.ID)
				if base := filepath.Base(repKey); repKey != "" && !strings.HasPrefix(repKey, "remote://") && base != "" && base != "." && base != "/" {
					lookup.byReportID.add(base, rec.ID)
				}
			}
		}
	}
	return lookup
}
func (l sweepRunLookup) sweepAttributionForRun(r core.RunSummary) (string, bool) {
	if id := l.byPath.get(cleanMatchPath(r.Path)); id != "" || l.partial {
		return id, false
	}
	rid := strings.TrimSpace(r.RunId)
	return pick(rid != "" && l.byRunID.ambiguous[rid], "", l.byRunID.get(rid)), rid != "" && l.byRunID.ambiguous[rid]
}
func (l sweepRunLookup) sweepIDForRun(r core.RunSummary) string {
	id, _ := l.sweepAttributionForRun(r)
	return id
}
func (l sweepRunLookup) sweepIDForTask(task core.RunTask) string {
	return cmp.Or(l.byPath.get(cleanMatchPath(emptyText(task.RunPath))), pick(!l.partial, l.byRunID.get(strings.TrimSpace(emptyText(task.RunId))), ""), l.byTaskID.get(strings.TrimSpace(task.TaskId)))
}
func (l sweepRunLookup) sweepIDForReport(rep core.ReportSummary) string {
	runCount, matched := max(len(rep.RunIds), len(rep.RunPaths), len(rep.RunSummaries)), ""
	if runCount <= 1 {
		if id := cmp.Or(l.byReportPath.get(normalizeReportLookupKey(rep.Path)), pick(!l.partial, l.byReportID.get(strings.TrimSpace(rep.ReportId)), "")); id != "" {
			return id
		}
	}
	for i := range runCount {
		id := cmp.Or(pick(i < len(rep.RunPaths), func() string { return l.byPath.get(cleanMatchPath(emptyText(rep.RunPaths[i]))) }, func() string { return "" })(), pick(!l.partial && i < len(rep.RunIds), func() string { return l.byRunID.get(strings.TrimSpace(rep.RunIds[i])) }, func() string { return "" })(), pick(!l.partial && i < len(rep.RunSummaries), func() string { return l.byRunID.get(strings.TrimSpace(rep.RunSummaries[i].RunID)) }, func() string { return "" })())
		if id == "" || (matched != "" && matched != id) {
			return ""
		}
		matched = id
	}
	return matched
}
func (l sweepRunLookup) sweepIDForUnifiedReport(urep core.UnifiedReportSummary) string {
	if id := l.byReportPath.get(normalizeReportLookupKey(urep.ReportRef)); id != "" {
		return id
	}
	rep := urep.ReportSummary
	if urep.IsRemote && len(urep.RemoteRunPaths) > 0 && !slices.ContainsFunc(rep.RunPaths, func(rp *string) bool { return strings.TrimSpace(emptyText(rp)) != "" }) {
		rep.RunPaths = make([]*string, len(urep.RemoteRunPaths))
		for i := range urep.RemoteRunPaths {
			rep.RunPaths[i] = &urep.RemoteRunPaths[i]
		}
	}
	return l.sweepIDForReport(rep)
}
func (l sweepRunLookup) enrichTaskForDisplay(task core.RunTask) core.RunTask {
	if strings.TrimSpace(task.ModelName) != "" && strings.TrimSpace(task.EngineName) != "" {
		return task
	}
	var best sweepItemDisplay
	check := func(m map[string]sweepItemDisplay, k string) {
		if d, ok := m[k]; k != "" && ok && (best.order == 0 || d.order < best.order) {
			best = d
		}
	}
	check(l.displayByTaskID, strings.TrimSpace(task.TaskId))
	check(l.displayByPath, cleanMatchPath(emptyText(task.RunPath)))
	check(l.displayByRunID, strings.TrimSpace(emptyText(task.RunId)))
	sweepDoIf(best.order > 0, func() {
		task.ModelName, task.EngineName, task.EngineFamily = cmp.Or(strings.TrimSpace(task.ModelName), best.model), cmp.Or(strings.TrimSpace(task.EngineName), best.engine), cmp.Or(strings.TrimSpace(task.EngineFamily), best.family)
	})
	return task
}
func (vs *viewState) enrichTaskForDisplay(task core.RunTask) core.RunTask {
	if strings.TrimSpace(task.ModelName) != "" && strings.TrimSpace(task.EngineName) != "" {
		return task
	}
	return vs.buildSweepRunLookup().enrichTaskForDisplay(task)
}
func (vs *viewState) sweepAttributionForRun(r core.RunSummary) (string, bool) {
	return vs.buildSweepRunLookup().sweepAttributionForRun(r)
}
func (vs *viewState) openSweepFromHistory(sweepID string, returnToHistory bool) {
	if strings.TrimSpace(sweepID) != "" {
		vs.historyDetailPath = ""
		vs.openSweep(sweepID)
		r := vs.sweepResultUI()
		r.returnToHistory, r.returnToReports, r.returnReportRef, r.returnReportRun = returnToHistory, false, "", 0
	}
}
func sweepHistoryBadge(key string, onClick func()) ui.Element {
	t, scale, label := design.TokensOf(), design.StateScale(design.StateInfo), tr("sweep.history.badge")
	btn := ui.ButtonBase().Key(key).Label(label).Style(s.NoShrink(true), s.AlignSelf(s.Center), s.Align(s.Center), s.Justify(s.Center), s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), s.Radius(t.Radius.Full), s.Background(t.Color.Surface), s.Hover(s.Background(t.Color.SurfaceHover)), s.BorderWidth(1), s.BorderColor(scale.Border))
	btn.Children(func() { ui.Text(label).Style(scFont(currentTheme().Rem(.86), 400, scale.Fg, true), s.SingleLine(true)) })
	sweepDoIf(onClick != nil, func() { btn.OnClick(onClick).OnShortcut(0, ui.KeyEnter, onClick) })
	return btn
}
func (vs *viewState) renderHistoryMetadataFooter() {
	root, scanned, t := cmp.Or(strings.TrimSpace(emptyText(vs.history.ResultsRoot)), strings.TrimSpace(emptyText(vs.settings.Effective.ResultsRoot))), strings.TrimSpace(formatTimestamp(vs.history.ScannedAt)), design.TokensOf()
	hWrap(t.Space.Rel.Tight, func() {
		sweepDoIf(root != "", func() {
			disp := trf("dashboard.history.results_root", "path", root)
			design.TooltipIfTruncated(tertiaryCaption(disp).Style(s.MinWidth(0), s.MaxWidth(460), s.SingleLine(true)).TruncateMiddle().Selectable(), disp, root, t.Type.Caption, false)
		})
		sweepDoIf(root != "" && scanned != "", func() { tertiaryCaption("·").Style(s.NoShrink(true), s.SingleLine(true)) })
		sweepDoIf(scanned != "", func() { mutedNum(trf("dashboard.history.meta_scanned", "time", scanned)).Style(s.SingleLine(true)) })
	}).Style(s.MinHeight(captionLineHeight()), sizeHeightTransition())
}
func (vs *viewState) renderRecentSweepRow(key, badgeKey, sweepID string, selected bool, title, sub string, leading func(float32), trailing, onOpen func()) {
	opened := false
	compactListRowCard(key, func(iconR float32) listRowOptions {
		return listRowOptions{
			Selected: selected, Title: title, Subtitle: sub, MiddleTruncate: true, Leading: func() { leading(iconR) },
			Trailing: func() {
				sweepDoIf(sweepID != "", func() {
					sweepHistoryBadge(badgeKey, func() { opened = true; vs.openSweepFromHistory(sweepID, false); vs.notify() })
				})
				trailing()
			},
			OnClick: func() { sweepDoIf(!opened && vs.openedSweepID() == "", func() { onOpen(); vs.notify() }) },
		}
	}, nil)
}
func (vs *viewState) renderRecentHistoryRunRowWithLookup(r core.RunSummary, lookup sweepRunLookup) {
	loc, modelTitle, started := design.ContextLocale(), historyModel(r), historyStarted(r)
	vs.renderRecentSweepRow("bench-recent-run-"+r.Path, "bench-recent-sweep-"+r.Path, lookup.sweepIDForRun(r), vs.historyDetailPath != "" && vs.historyDetailPath == r.Path, joinNonEmptyParts(modelTitle, strings.TrimSpace(emptyText(r.Bundle))), runScore(r)+pick(started != "—", " · "+started, ""),
		func(iconR float32) { modelIconBox(vs.modelIconHint(modelTitle), 32, iconR) },
		func() {
			sweepBadgeIf(vs.canResumeHistoryRun(r), tr("dashboard.history.badge_resumable"), design.StateWarning, badgeSoft)
			smBadge(stateLabelFor(loc, r.Status), historyStatusKind(r.Status), badgeDot)
		},
		func() { vs.openHistoryRunDetail(r.Path) })
}
func (vs *viewState) renderRecentReportRowWithLookup(rep core.ReportSummary, lookup sweepRunLookup) {
	t := design.TokensOf()
	vs.renderRecentSweepRow("bench-recent-rep-"+rep.ReportId, "bench-recent-rep-sweep-"+rep.ReportId, lookup.sweepIDForReport(rep), false, reportHeadingFor(rep), reportSubheadingFor(rep),
		func(iconR float32) {
			sweepIconBox(remixicon.FileText, 32, 16, iconR, t.Color.Sunken, t.Color.FgSecondary)
		},
		func() {
			sweepDoIf(!rep.Unreadable, func() { exclusivityBadge(vs.reportExclusivity(rep.ReportId)) })
			smBadge(tr("common.report"), design.StateSuccess, badgeSoft)
		},
		func() { vs.openReport(rep.ReportId) })
}

// --- Sweep List Rows, Running Sweeps & Metrics ---
func (vs *viewState) renderSweepListRow(rec core.SweepRecord) {
	vs.renderSweepListRowWithTask(rec, nil)
}
func (vs *viewState) sweepRecordEngineInfo(rec core.SweepRecord) (string, bool) {
	single := cmp.Or(strings.TrimSpace(rec.Base.Engine), pick(rec.IsCombo() && len(rec.Combo.Engines) == 1, func() string { return strings.TrimSpace(rec.Combo.Engines[0]) }, func() string { return "" })())
	return single, rec.IsCombo() && len(rec.Combo.Engines) > 1
}
func (vs *viewState) renderSweepRecordIcon(rec core.SweepRecord, boxSize, iconSize, radius float32) {
	if single, multi := vs.sweepRecordEngineInfo(rec); !multi {
		engineIconBox(vs.engineIconHint(cmp.Or(single, rec.Family)), boxSize, radius)
	} else {
		sweepIconBox(remixicon.SlidersHorizontal, boxSize, iconSize, radius, brandIconTileBg(), design.TokensOf().Color.FgPrimary)
	}
}
func (vs *viewState) renderSweepListRowWithTask(rec core.SweepRecord, liveTask *core.RunTask) {
	c, t, loc := safeCurrentContext(), design.TokensOf(), design.ContextLocale()
	done, failed, excluded, skipped, _ := sweepProgressCounts(rec)
	total, finished, title := len(rec.Items), done+failed+excluded+skipped, sweepRecordTitleFor(rec)
	single, multi := vs.sweepRecordEngineInfo(rec)
	sub, subSig := trf("sweep.list.subtitle", "done", done, "total", total, "elapsed", sweepElapsedTextFor(loc, rec, func() time.Time { return pick(!vs.currentClock().IsZero(), vs.currentClock(), time.Now()) })), (*ui.Signal[string])(nil)
	if rec.State == core.SweepStateRunning {
		if subSig, _ = liveElapsedSignal(c, rec.CreatedAt, func(d time.Duration) string {
			return l10n.Tf(loc, "sweep.list.subtitle", "done", done, "total", total, "elapsed", formatDurationFor(loc, d))
		}, nil); subSig != nil {
			sub = subSig.Peek()
		}
	}
	compactListRowCard("bench-sweep-"+rec.ID, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading: func() { vs.renderSweepRecordIcon(rec, 32, 16, iconR) }, Title: title, Subtitle: sub, SubtitleSignal: subSig, MiddleTruncate: true,
			Trailing: func() {
				sweepDoIf(!multi && single != "", func() { computeBackendBadge(vs.engineComputeBackendByName(single)) })
				smBadge(tr("sweep.tab"), design.StateNeutral, badgeOutline)
				smBadge(sweepStateLabelFor(rec.State), sweepStateKind(rec.State), badgeDot).Style(s.MinWidth(sweepStateBadgeMinWidth()))
				if rec.State == core.SweepStateInterrupted && !vs.sweepContinueBlocked(rec) {
					outlineIconButton(remixicon.Play, tr("sweep.action.continue")).Disabled(vs.busy || vs.activeSweepID() != "").OnClick(func() { vs.continueSweep(rec.ID, false); vs.notify() })
				} else {
					ui.Box().Style(s.Width(squareIconButtonSize()), s.Height(squareIconButtonSize()), s.NoShrink(true))
				}
			},
			OnClick: func() { vs.openSweep(rec.ID); vs.notify() },
		}
	}, func(rowR float32) {
		collapseReveal("bench-sweep-live-"+rec.ID, rec.State == core.SweepStateRunning, 0, func() {
			sweepDoIf(total > 0, func() {
				ui.Box().Style(s.Width(s.Fill), s.PaddingX(t.Space.Inset.NestedX), s.PaddingBottom(t.Space.Inset.ControlY)).Children(func() { progressBar(float64(finished)/float64(total), title).Style(s.Height(4)) })
			})
			vs.renderSweepActiveTrialStrip(rec, liveTask, design.ConcentricRadius(rowR, t.Space.Rel.Atomic))
		})
	})
}
func (vs *viewState) renderSweepActiveTrialStrip(rec core.SweepRecord, liveTask *core.RunTask, radius float32) {
	t, tid := design.TokensOf(), pick(liveTask != nil, func() string { return strings.TrimSpace(liveTask.TaskId) }, func() string { return "" })()
	idx := slices.IndexFunc(rec.Items, func(it core.SweepItem) bool {
		return tid != "" && (strings.TrimSpace(it.TaskID) == tid || strings.TrimSpace(it.SmokeTaskID) == tid)
	})
	sweepDoIf(idx < 0, func() {
		idx = slices.IndexFunc(rec.Items, func(it core.SweepItem) bool { return it.Status == core.SweepItemRunning })
	})
	var effTask core.RunTask
	sub, liveProg, taskBackend, excl, statusLbl, statusKind, subSig := tr("common.task.prep.starting_engine"), -1.0, "", "", "", design.StateActive, (*ui.Signal[string])(nil)
	if liveTask != nil {
		effTask = vs.effectiveLiveTask(vs.enrichTaskForDisplay(*liveTask))
		subSig, sub = vs.benchmarkLiveProgressSignal(effTask)
		if prog := vs.activeTaskProgress(effTask); prog != nil && prog.Total != nil && *prog.Total > 0 && (prog.Done > 0 || prog.CurrentCaseId != nil) {
			liveProg = progressValue(prog.Done, prog.Total)
		}
		taskBackend, excl, statusLbl, statusKind = effTask.Backend, effTask.Exclusivity, taskLabelFor(design.ContextLocale(), effTask), runTaskStateKind(effTask)
	}
	model, engine, family, pSum := strings.TrimSpace(effTask.ModelName), strings.TrimSpace(effTask.EngineName), strings.TrimSpace(effTask.EngineFamily), ""
	if idx >= 0 {
		it := rec.Items[idx]
		model, engine, family, pSum = cmp.Or(model, strings.TrimSpace(it.Request.Model)), cmp.Or(engine, strings.TrimSpace(it.Request.Engine)), cmp.Or(family, it.Family, rec.Family), pick(len(it.Values) > 0, sweepItemParamSummary(rec, it), "")
	} else {
		model, engine, family = pick(!rec.IsCombo(), cmp.Or(model, strings.TrimSpace(rec.Base.Model)), model), pick(!rec.IsCombo(), cmp.Or(engine, strings.TrimSpace(rec.Base.Engine)), engine), cmp.Or(family, rec.Family)
	}
	heading := trf("sweep.list.current_trial", "item", cmp.Or(strings.Join(appendNonEmpty(nil, model, pick(rec.IsCombo() || model == "", engine, ""), pSum), " · "), emptyText(effTask.Bundle), rec.Bundle, core.SweepBundle))
	taskBackend = pick(taskBackend == "" && engine != "" && !vs.remoteView(), func() string { return vs.engineComputeBackendByName(engine) }, func() string { return taskBackend })()
	cardDivider()
	ui.Box().Style(s.Width(s.Fill), s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedX)).Children(func() {
		strip := cardInsetWell(ui.Column().Key("bench-sweep-trial-"+rec.ID).Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Style(s.Radius(radius), s.Hover(s.Background(t.Color.SurfaceHover))).Label(heading).Role(ui.RoleButton).Focusable().OnClick(func() {
			pick(liveTask != nil, func() { vs.selectTask(liveTask.TaskId) }, func() { vs.openSweep(rec.ID) })()
			vs.notify()
		})
		var headEl, subEl ui.Element
		strip.Children(func() {
			hCenter(t.Space.Rel.Tight, func() {
				engineIconBox(vs.engineIconHint(cmp.Or(engine, family)), 24, design.ConcentricRadius(radius, t.Space.Rel.Atomic))
				hWrapCenter(t.Space.Rel.Tight, func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(pick(compactForWidth(containerWidth(strip, 0), 560), float32(180), float32(140))), s.Gap(t.Space.Rel.Atomic)).Children(func() {
						headEl = ui.Text(heading).Style(scFont(t.Type.Caption, s.Bold, t.Color.FgPrimary, false), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
						ui.Box().Style(s.Width(s.Fill), s.MinHeight(captionLineHeight())).Children(func() {
							sweepDoIf(subSig != nil, func() { subEl = captionNumSignal(subSig).Style(s.MinWidth(0), s.SingleLine(true)) })
							sweepDoIf(subSig == nil && sub != "", func() { subEl = captionNum(sub).Style(s.MinWidth(0), s.SingleLine(true)) })
						})
					})
					hWrapCenter(t.Space.Rel.Atomic, func() {
						sweepDoIf(core.ComputeBackendLabel(taskBackend) != "", func() {
							ui.Box().Key("sweep-trial-backend-"+rec.ID).Style(s.NoShrink(true), siblingPositionTransition()).Children(func() { computeBackendBadge(taskBackend) })
						})
						collapseExclusivityBadge("sweep-trial-excl-"+rec.ID, excl)
						ui.Box().Key("sweep-trial-status-"+rec.ID).Style(s.MinWidth(taskStatusBadgeMinWidth()), s.MinHeight(badgeRowMinHeight()), s.NoShrink(true), s.Align(s.End), s.Justify(s.Center), siblingPositionTransition()).Children(func() {
							sweepDoIf(statusLbl != "", func() { smBadge(statusLbl, statusKind, badgeDot).Style(s.MinWidth(taskStatusBadgeMinWidth())) })
						})
					}).Style(s.MaxWidth(s.Percent(100)))
				}).Style(s.Grow(1), s.MinWidth(0))
			}).Style(s.Width(s.Fill), s.MinWidth(0))
			progressBar(liveProg, heading).Style(s.Height(3))
		})
		if tips := appendNonEmpty(nil, pick(isElementTextTruncated(headEl, heading, heading, t.Type.Caption, 700), heading, ""), pick(sub != "" && isElementTextTruncated(subEl, sub, sub, t.Type.Caption, 400), sub, "")); len(tips) > 0 {
			fullTip := strings.Join(tips, "\n")
			strip.Description(fullTip)
			design.Tooltip(strip, fullTip)
		}
	})
}
func (vs *viewState) renderRunningSweeps(items *design.StaggerList, tasks []core.RunTask, lookup sweepRunLookup) (bool, map[string]bool) {
	activeID, found, listedActive, absorbed, liveBySweep := vs.activeSweepID(), false, false, map[string]bool{}, map[string]*core.RunTask{}
	for i := range tasks {
		if tk := tasks[i]; !terminal(tk.State) && !tk.Queued && tk.State != "queued" {
			sid := lookup.sweepIDForTask(tk)
			sweepDoIf(sid != "" && liveBySweep[sid] == nil, func() { liveBySweep[sid] = &tk })
		}
	}
	for _, rec := range vs.sweeps {
		if rec.State == core.SweepStateRunning && vs.sweepOnActiveNode(rec) {
			found, listedActive = true, listedActive || rec.ID == activeID
			live := liveBySweep[rec.ID]
			sweepDoIf(live != nil, func() { absorbed[live.TaskId] = true })
			items.Item("sweep-"+rec.ID, func() { vs.renderSweepListRowWithTask(rec, live) })
		}
	}
	sweepDoIf(activeID != "" && !listedActive && !vs.remoteView(), func() {
		found = true
		items.Item("sweep-prep-"+activeID, func() {
			compactListRowCard("bench-sweep-prep-"+activeID, func(iconR float32) listRowOptions {
				return listRowOptions{Leading: func() { engineIconBox(vs.engineIconHint(vs.engine), 32, iconR) }, Title: tr("sweep.tab"), Subtitle: tr("sweep.state.preparing"), Trailing: func() {
					hCenter(design.TokensOf().Space.Rel.Atomic, func() {
						inlineBadge(tr("sweep.state.preparing"), design.StateActive, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true})
						outlineIconButton(remixicon.Square, tr("sweep.action.cancel")).Disabled(vs.sweepResultUI().cancellingID == activeID).OnClick(func() { vs.cancelSweep(activeID); vs.notify() })
					})
				}}
			}, nil)
		})
	})
	return found, absorbed
}
func sweepNeedsQualityBackfill(rec core.SweepRecord) bool {
	return slices.ContainsFunc(rec.Items, func(it core.SweepItem) bool {
		return it.Metrics != nil && it.Metrics.QualityComplete == nil && strings.TrimSpace(it.ReportPath) != ""
	})
}
func preserveSweepQualityBackfill(next *core.SweepRecord, prev core.SweepRecord) {
	if next == nil || next.ID != prev.ID || len(next.Items) != len(prev.Items) {
		return
	}
	for i := range next.Items {
		cur, old := &next.Items[i], prev.Items[i]
		if cur.Metrics == nil || cur.Metrics.QualityComplete != nil || old.Metrics == nil || old.Metrics.QualityComplete == nil || cur.RunID != old.RunID || cur.ReportPath != old.ReportPath {
			continue
		}
		v := *old.Metrics.QualityComplete
		cur.Metrics.QualityComplete = &v
		cur.Metrics.Rate = pick(!v, nil, pick(cur.Metrics.Rate == nil && old.Metrics.Rate != nil, func() *float64 { r := *old.Metrics.Rate; return &r }, func() *float64 { return cur.Metrics.Rate })())
	}
}
func sweepProgressCounts(rec core.SweepRecord) (done, failed, excluded, skipped, active int) {
	done, failed, blocked, excluded, skipped, active := sweepDetailedCounts(rec)
	return done, failed, excluded, skipped + blocked, active
}
func sweepDetailedCounts(rec core.SweepRecord) (done, failed, blocked, excluded, skipped, active int) {
	c := map[string]*int{core.SweepItemDone: &done, core.SweepItemFailed: &failed, core.SweepItemSmokeBlocked: &blocked, core.SweepItemExcluded: &excluded, core.SweepItemSkipped: &skipped}
	for _, it := range rec.Items {
		*cmp.Or(c[it.Status], &active)++
	}
	return
}
func sweepElapsedText(rec core.SweepRecord, nowFn func() time.Time) string {
	return sweepElapsedTextFor(l10n.CurrentLocale(), rec, nowFn)
}
func sweepElapsedTextFor(loc string, rec core.SweepRecord, nowFn func() time.Time) string {
	start, err := time.Parse(time.RFC3339Nano, rec.CreatedAt)
	if err != nil {
		return "—"
	}
	end := nowFn()
	if rec.State != core.SweepStateRunning {
		end, _ = time.Parse(time.RFC3339Nano, rec.UpdatedAt)
		for _, it := range rec.Items {
			if ts, err := time.Parse(time.RFC3339Nano, it.FinishedAt); err == nil && ts.After(end) {
				end = ts
			}
		}
	}
	return pick(!end.Before(start) && !end.IsZero(), formatDurationFor(loc, end.Sub(start)), "—")
}
func formatSweepPassRate(m *core.ReportCompareMetrics) string {
	if m == nil || (m.Passed == nil && m.Valid == nil) {
		return "—"
	}
	if m.QualityComplete != nil && *m.QualityComplete && m.Passed != nil && m.Valid != nil && *m.Valid > 0 {
		return fmt.Sprintf("%.1f%% (%d/%d)", float64(*m.Passed)*100/float64(*m.Valid), *m.Passed, *m.Valid)
	}
	return reportNumber(m.Passed) + " / " + reportNumber(m.Valid)
}
func formatSweepSpeed(m *core.ReportCompareMetrics, metric string) string {
	return pick(core.SweepSpeedTPS(m, metric) != nil, func() string { return reportDecimal(*core.SweepSpeedTPS(m, metric)) + " tok/s" }, func() string { return "—" })()
}
func sweepSpeedTitleFor(metric string) string {
	return l10n.T(design.ContextLocale(), pick(metric == core.SweepSpeedDecode, "common.metric.decode_speed", "common.metric.output_throughput"))
}
func formatSweepPeakMemory(m *core.ReportCompareMetrics) string {
	return pick(m != nil && m.PeakMemoryBytes != nil, func() string { return fmt.Sprintf("%.2f GiB", *m.PeakMemoryBytes/(1<<30)) }, func() string { return "—" })()
}
