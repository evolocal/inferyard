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
	sweepModeCombo, sweepModeParams          = "combo", "params"
	swpSN, swpSS, swpSW, swpSD, swpSI, swpSA = design.StateNeutral, design.StateSuccess, design.StateWarning, design.StateDanger, design.StateInfo, design.StateActive
)

type (
	swpF        = core.RunParamField
	swpValMap   = map[swpF]map[string]bool
	swpCustMap  = map[swpF]string
	swpOpt      = design.NativeSelectOption[string]
	swpRec      = core.SweepRecord
	swpIt       = core.SweepItem
	swpPI       = core.SweepPlanItem
	swpAx       = core.SweepAxis
	swpEA       = core.EngineAsset
	swpMA       = core.ModelAsset
	swpSP       = core.ServicePreset
	swpES       = core.EngineState
	swpRT       = core.RunTask
	swpAE       = core.ApiError
	swpWinKey   [2]string
	swpPickItem struct {
		name, a11y        string
		leading, trailing func()
	}
	swpBadgeSpec struct {
		ok bool
		l  string
		k  design.StateKind
		st badgeStyle
	}
	sweepLauncher struct {
		mode, selectionKey, presetChoice, tier, speedFloor, smokeMinPassRate, baseContext, baseExtraArgs, planKey string
		smokeEnabled                                                                                              bool
		combo                                                                                                     sweepComboLauncher
		values                                                                                                    swpValMap
		customValues                                                                                              swpCustMap
		confirmServices                                                                                           []string
		plan                                                                                                      *core.SweepPlan
		planErr                                                                                                   *swpAE
	}
	sweepComboLauncher struct {
		engines, models            map[string]bool
		context, promoteK, planKey string
		values                     map[string]swpValMap
		custom                     map[string]swpCustMap
		plan                       *core.SweepComboPlan
		planErr                    *swpAE
	}
	sweepPreviewCache struct {
		selectionKey string
		items        []swpPI
		axes         []swpAx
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
	swpWFill, swpNoShr, swp1L, swpMin0, swpMax100 = s.Width(s.Fill), s.NoShrink(true), s.SingleLine(true), s.MinWidth(0), s.MaxWidth(s.Percent(100))
	swpGrow0, swp1LMin0, swpGrow1L, swpFix1L      = s.Of(s.Grow(1), swpMin0), s.Of(swpMin0, swp1L), s.Of(s.Grow(1), swpMin0, swp1L), s.Of(swpNoShr, swp1L)
	swpFmt, swpTrim                               = fmt.Sprintf, strings.TrimSpace
	swpContextPresets                             = []int64{1024, 2048, 4096, 8192, 16384, 32768, 65536, 131072}
	swpAxisTable                                  = map[swpF][2]string{
		core.SweepAxisContextSize: {"2048, 6144", ""}, core.RunParamGPULayers: {"24, 48", "-1 0 16 32 64"}, core.RunParamThreads: {"1, 2", ""}, core.RunParamFlashAttn: {"", "on off"}, core.RunParamKVCacheType: {"", "f16 q8_0 q4_0"}, core.RunParamBatchSize: {"256, 8192", "512 1024 2048 4096"},
		core.RunParamUBatchSize: {"128, 2048", "256 512 1024"}, core.RunParamSpecDraftMax: {"6, 12", "1 2 4 8"}, core.RunParamGPUMemoryUtil: {"0.75, 0.80", ""}, core.RunParamKVCacheDtype: {"", "auto fp8 fp8_e4m3 fp8_e5m2"}, core.RunParamMLXKVBits: {"", "off 8 4"}, core.RunParamMLXKVGroupSize: {"32, 64", "32 64 128"},
		core.RunParamMLXQuantizedKVStart: {"0, 1024", "0 512 1024 2048"}, core.RunParamMLXPrefillStepSize: {"512, 2048", "512 1024 2048 4096"}, core.RunParamMLXMaxKVSize: {"4096, 16384", "4096 8192 16384"}, core.RunParamOMLXMemGuard: {"", "safe balanced aggressive"}, core.RunParamOMLXMaxConc: {"2, 6", "1 4 8 16"},
		core.RunParamSplashKVFormat: {"", "int8 bf16 nvfp4 q4_gs32_zpf16"}, core.RunParamSplashStateFormat: {"", "fp32 bf16"}, core.RunParamSplashWeights: {"", "original auto"}, core.RunParamSplashActivations: {"", "auto bf16"}, core.RunParamSplashVerifyRows: {"", "auto all"}, core.RunParamSplashMaxConc: {"2, 6", "1 2 4 8 16"}, core.RunParamSplashDisableANE: {"", "off on"},
	}
	swpTime   = func(x string) time.Time { t, _ := time.Parse(time.RFC3339Nano, swpTrim(x)); return t }
	swpNodeID = func(raw string) string { return cmp.Or(swpTrim(raw), core.LocalNodeID) }
	swpFn     = func(ok bool, f func()) func() { return pick(ok, f, nil) }
	swpCall   = func(fn func()) { emitIf(fn != nil, fn) }
	swpElse   = func(ok bool, a, b func()) { swpCall(pick(ok, a, b)) }
	swpDiv    = func() { cardDivider() }
	swpRev    = func(k string, ok bool, fn func()) { collapseReveal(k, ok, 0, fn) }
	swpBox    = func(fn func(), a ...s.Attr) ui.Element { return swpEl(ui.Box(), "", fn, a...) }
	swpCol    = func(k string, fn func(), a ...s.Attr) ui.Element { return swpEl(ui.Column(), k, fn, a...) }
	swpRow    = func(k string, fn func(), a ...s.Attr) ui.Element { return swpEl(ui.Row(), k, fn, a...) }
	swpKBox   = func(k string, fn func(), a ...s.Attr) ui.Element { return swpEl(ui.Box(), k, fn, a...) }
	swpMono   = func(lbl, ph string, v *string) { monoField(lbl, "", ph, "", v) }
	swpDo     = func(fns ...func()) func() { return func() { swpEach(fns, swpCall) } }
	swpTxt    = func(tx string, z float32, w s.Weight, fg s.Color, tb bool, a ...s.Attr) ui.Element {
		return ui.Text(tx).Style(append([]s.Attr{scFont(z, w, fg, tb)}, a...)...)
	}
	swpTok = func() (design.Tokens, design.ColorTokens, design.InsetTokens, design.RelationshipTokens) {
		t := design.TokensOf()
		return t, t.Color, t.Space.Inset, t.Space.Rel
	}
	swpTimeRangeDur = func(x, y string) (time.Duration, bool) {
		a, b := swpTime(x), swpTime(y)
		return b.Sub(a), !a.IsZero() && !b.IsZero() && b.After(a)
	}
	swpTip = func(el ui.Element, tip string) {
		emitIf(tip != "", func() { el.Description(tip); design.Tooltip(el, tip) })
	}
	swpBadges = func(bs ...swpBadgeSpec) {
		swpEach(bs, func(b swpBadgeSpec) { emitIf(b.ok, func() { smBadge(b.l, b.k, b.st) }) })
	}
	swpEl = func(el ui.Element, k string, fn func(), a ...s.Attr) ui.Element {
		emitIf(k != "", func() { el.Key(k) })
		el.Style(a...)
		emitIf(fn != nil, func() { el.Children(fn) })
		return el
	}
	swpMapSig = func(m map[string]bool, k string) *ui.Signal[bool] {
		sig := ui.NewSignal(m[k])
		ui.Watch(sig.Get, func(nv, _ bool) { emitIf(m[k] != nv, func() { m[k] = nv; notifyActiveView() }) })
		return sig
	}
	swpIconBox = func(ic func() *ui.SVG, sz, icoSz, rad float32, bg, fg s.Color) {
		centeredSlot(sz, sz, func() { svgGlyph(ic, icoSz, fg) }).Style(s.Radius(rad), s.AlignSelf(s.Center), s.Background(bg), border1(design.TokensOf().Color.BorderSubtle))
	}
	swpConfirmBanner = func(k string, show bool, svcs []string, ck string, dis bool, onCancel, onConfirm func()) {
		a1, a2 := func() { outlineButton(tr("common.cancel")).OnClick(onCancel) }, func() { primaryButton(tr(ck)).Disabled(dis).OnClick(onConfirm) }
		o := noticeBannerOptions{Key: k + "-notice", Kind: swpSW, Size: bannerCompact, NoTransition: true, Message: trf("sweep.confirm.services", "services", strings.Join(svcs, ", ")), Actions: swpDo(a1, a2)}
		swpRev(k, show, func() { noticeBanner(o) })
	}
)

func (v *viewState) swpWorkOp(toastKey string, run func() (swpRec, *swpAE, bool), onCf func([]string), onDone, onDef func()) {
	v.work(func() (string, *swpAE) {
		defer swpCall(onDef)
		rec, e, canceled := run()
		if cf := e != nil && e.Code == "conflict" && e.Details["reason"] == "sweep_services_running"; canceled || cf || e != nil {
			emitIf(cf && !canceled, func() { svcs, _ := e.Details["services"].([]string); v.updateView(func() { onCf(slices.Clone(svcs)) }) })
			return "", pick(canceled || cf, (*swpAE)(nil), e)
		}
		v.updateView(func() { onDone(); v.upsertSweepRecord(rec); v.openSweep(rec.ID) })
		return l10n.TR(toastKey), nil
	})
}
func (l *sweepComboLauncher) init() {
	if l.engines == nil {
		l.engines, l.models, l.values, l.custom = map[string]bool{}, map[string]bool{}, map[string]swpValMap{}, map[string]swpCustMap{}
	}
}
func (l *sweepComboLauncher) familyState(fam string) (swpValMap, swpCustMap) {
	l.init()
	emitIf(l.values[fam] == nil, func() { l.values[fam], l.custom[fam] = swpValMap{}, swpCustMap{} })
	return l.values[fam], l.custom[fam]
}
func (v *viewState) sweepState() *sweepLauncher {
	sf, sm := strconv.Itoa(core.SweepDefaultSpeedFloorTPS), strconv.Itoa(int(math.Round(core.SweepDefaultSmokeMinPassRate*100)))
	emitIf(v.sweep == nil, func() { v.sweep = &sweepLauncher{speedFloor: sf, smokeMinPassRate: sm, mode: sweepModeCombo} })
	v.sweep.values, v.sweep.customValues = pick(v.sweep.values == nil, swpValMap{}, v.sweep.values), pick(v.sweep.customValues == nil, swpCustMap{}, v.sweep.customValues)
	return v.sweep
}
func isNumericSweepAxis(f core.RunParamField) bool       { return swpAxisTable[f][0] != "" }
func sweepCustomPlaceholder(f core.RunParamField) string { return swpAxisTable[f][0] }
func sweepAxisLabelFor(f core.RunParamField) string      { return tr("sweep.axis." + string(f)) }
func sweepValueSummaryFor(f core.RunParamField, x string) string {
	return swpValueSummary(uiLang(), f, x)
}
func swpValueSummary(loc string, f swpF, x string) string {
	if n, err := strconv.ParseInt(x, 10, 64); f == core.SweepAxisContextSize && err == nil {
		return formatContextTokens(n)
	}
	return cmp.Or(map[swpF]string{core.RunParamGPULayers: pick(x == "-1", l10n.T(loc, "services.params.gpu_all"), pick(x == "0", l10n.T(loc, "services.params.gpu_cpu"), x)), core.RunParamFlashAttn: swpIf(f == core.RunParamFlashAttn, func() string { return l10n.T(loc, "sweep.value."+x) }), core.RunParamSplashDisableANE: swpIf(f == core.RunParamSplashDisableANE, func() string { return l10n.T(loc, "sweep.value."+x) }), core.RunParamMLXKVBits: pick(x == "off", l10n.T(loc, "sweep.value.off")+" (FP16)", x+"-bit"), core.RunParamOMLXMemGuard: swpIf(f == core.RunParamOMLXMemGuard && (x == "safe" || x == "balanced" || x == "aggressive"), func() string { return l10n.T(loc, "services.params.omlx_mem_guard_"+x) })}[f], x)
}
func swpAxisOptionsFor(loc string, f swpF, m swpMA, hm bool) [][2]string {
	if raw := swpAxisTable[f][1]; raw != "" {
		return swpSlice(strings.Fields(raw), func(x string) [2]string { return [2]string{x, swpValueSummary(loc, f, x)} })
	}
	if f == core.SweepAxisContextSize {
		lim := swpIf(hm, func() int64 { return max(0, swpPtr(m.ContextLength)) })
		vals := swpKeep(swpContextPresets, func(x int64) bool { return lim <= 0 || x <= lim })
		swpPush(&vals, lim > 0 && !slices.Contains(vals, lim), lim)
		swpPush(&vals, lim > 0 && len(vals) < 2 && lim/2 >= 256 && !slices.Contains(vals, lim/2), lim/2)
		slices.Sort(vals)
		return swpSlice(vals, func(x int64) [2]string { return [2]string{strconv.FormatInt(x, 10), formatContextTokens(x)} })
	}
	n, half := runtime.NumCPU(), strconv.Itoa(max(1, runtime.NumCPU()/2))
	return pick(f == core.RunParamThreads, pick(n <= 1, [][2]string{{"1", "1"}}, [][2]string{{half, half}, {strconv.Itoa(n), strconv.Itoa(n)}}), pick(f == core.RunParamGPUMemoryUtil, [][2]string{{"0.85", "85%"}, {"0.90", "90%"}, {"0.95", "95%"}}, nil))
}
func swpCollectAxes(fam string, values swpValMap, custom swpCustMap, m swpMA, hm bool) (axes []swpAx, errMsg string) {
	isSep := func(r rune) bool { return r == ',' || r == '\uff0c' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }
	for _, f := range core.SweepAxesForFamily(fam) {
		seen, picked := map[string]bool{}, []string(nil)
		add := func(x string) { k := core.SweepValueKey(f, x); swpPush(&picked, !seen[k], x); seen[k] = true }
		swpEach(swpKeep(swpAxisOptionsFor(l10n.CurrentLocale(), f, m, hm), func(o [2]string) bool { return values[f][o[0]] }), func(o [2]string) { add(o[0]) })
		for _, tok := range swpIf(isNumericSweepAxis(f), func() []string { return strings.FieldsFunc(swpTrim(custom[f]), isSep) }) {
			if !core.ValidSweepValue(f, tok) {
				return nil, l10n.TRf("sweep.block.custom_axis", "axis", sweepAxisLabelFor(f))
			}
			add(core.SweepValueKey(f, tok))
		}
		swpPush(&axes, len(picked) > 0, swpAx{Field: f, Values: picked})
	}
	return
}
func swpParseOptInt(raw string, lo, hi int64) (int64, bool) {
	n, err := strconv.ParseInt(swpTrim(raw), 10, 64)
	ok := swpTrim(raw) == "" || (err == nil && n >= lo && n <= hi)
	return pick(swpTrim(raw) != "" && ok, n, int64(0)), ok
}
func swpParseFloatRange(raw string, hi float64) (float64, bool) {
	f, err := strconv.ParseFloat(swpTrim(raw), 64)
	ok := err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 && (hi <= 0 || f <= hi)
	return pick(ok, f, 0.0), ok
}
func (v *viewState) sweepSmokeStartConfig() (bool, float64, bool) {
	l := v.sweepState()
	raw := swpTrim(strings.TrimSuffix(swpTrim(l.smokeMinPassRate), "%"))
	f, ok := swpParseFloatRange(raw, 100)
	return l.smokeEnabled, pick(!l.smokeEnabled, 0.0, pick(raw == "", core.SweepDefaultSmokeMinPassRate, pick(ok, f/100, 0.0))), !l.smokeEnabled || raw == "" || ok
}
func sweepPlanExcludeDetail(status, reason string, estGB, availGB *float64) string {
	if status != core.SweepItemExcluded || reason == "" {
		return ""
	}
	e, a := "", ""
	for _, p := range pick(estGB != nil && availGB != nil, []int{1, 2, 3, 4, -1}, nil) {
		if e, a = strconv.FormatFloat(*estGB, 'f', p, 64), strconv.FormatFloat(*availGB, 'f', p, 64); e != a || *estGB <= *availGB {
			break
		}
	}
	return tr("sweep.exclude."+reason) + pick(e != "", " · "+trf("sweep.preview.memory", "estimated", e, "available", a), "")
}
func (v *viewState) swpSyncSelection() {
	l, sk := v.sweepState(), v.engine+"\x00"+v.model
	emitIf(l.selectionKey != sk, func() { l.selectionKey, l.confirmServices = sk, nil })
	swpSet(&l.presetChoice, l.presetChoice != "" && !swpAny(v.lookupServicePresets(v.model, v.engine), func(p swpSP) bool { return swpTrim(p.PresetName) == l.presetChoice }), "")
}
func (v *viewState) swpBaseRequest() core.StandaloneStartRequest {
	v.swpSyncSelection()
	l, fam := v.sweepState(), v.serviceParamsEngineFamily(v.engine)
	m, ok := v.findModelAsset(v.model)
	rec := pick(ok, func() int64 { return v.recommendedStandaloneContext(m) }, func() int64 { return 8192 })()
	req, ps := core.StandaloneStartRequest{Model: v.model, Engine: v.engine, ContextSize: rec}, v.lookupServicePresets(v.model, v.engine)
	if i := swpIdx(ps, func(p swpSP) bool { return swpTrim(p.PresetName) == l.presetChoice }); i >= 0 {
		p := ps[i]
		req = core.StandaloneStartRequest{PresetName: p.PresetName, Model: p.Model, Engine: p.Engine, ContextSize: cmp.Or(p.ContextSize, rec), GPULayers: p.GPULayers, Threads: p.Threads, ExtraArgs: slices.Clone(p.ExtraArgs)}
	}
	if l.tier != "" {
		req.ExtraArgs = core.StripTierManagedArgs(fam, l.tier, req.ExtraArgs)
		p := core.ParseRunParams(fam, req).WithTier(fam, l.tier)
		p.ContextSize = v.clampTierContext(m, ok, max(rec, core.RunParamsTierMinContext(l.tier)))
		req = p.Apply(fam, req)
	}
	extra, eOK := splitExtraArgs(l.baseExtraArgs)
	swpSet(&req.ExtraArgs, eOK && len(extra) > 0, append(slices.Clone(req.ExtraArgs), extra...))
	ctxVal, cOK := swpParseOptInt(l.baseContext, 1, math.MaxInt64)
	cleaned, sOK := core.SanitizeExtraArgs(req.ExtraArgs)
	req.ContextSize, req.ExtraArgs = pick(cOK && ctxVal > 0, ctxVal, req.ContextSize), pick(sOK, cleaned, req.ExtraArgs)
	return core.ParseRunParams(fam, req).Apply(fam, req)
}
func (v *viewState) swpBaseErr(checkRemote bool) (core.StandaloneStartRequest, string) {
	l := v.sweepState()
	_, ctxOK := swpParseOptInt(l.baseContext, 1, math.MaxInt64)
	extra, extraOK := splitExtraArgs(l.baseExtraArgs)
	if _, cleanOK := core.SanitizeExtraArgs(extra); !ctxOK || !extraOK || !cleanOK {
		return core.StandaloneStartRequest{}, pick(!ctxOK, "sweep.block.base_context", pick(!extraOK, "sweep.block.extra_args", "sweep.block.forbidden_extra_args"))
	}
	base := v.swpBaseRequest()
	return base, pick(pick(checkRemote && v.remoteView(), core.HasForbiddenRemoteExtraArgs(base.ExtraArgs), core.HasForbiddenStandaloneExtraArgs(base.ExtraArgs)), "sweep.block.forbidden_extra_args", "")
}
func (v *viewState) swpAxesAndErr() ([]swpAx, string) {
	m, ok := v.findModelAsset(v.model)
	return swpCollectAxes(v.serviceParamsEngineFamily(v.engine), v.sweepState().values, v.sweepState().customValues, m, ok)
}
func (v *viewState) swpPlanKeyChanged(slot *string, extra ...any) bool {
	dev, eng, svcs := v.device, v.engineState, v.managedServices
	rem, loc := func() { n := v.activeNode(); dev, eng, svcs = n.DeviceSnapshot, swpES{}, n.Services }, swpFn(v.service != nil, func() { dev, eng, svcs = v.service.Device(), v.service.Engine(), v.service.ManagedServices() })
	swpElse(v.remoteView(), rem, loc)
	running := swpSlice(swpKeep(append([]swpES{eng}, svcs...), func(x swpES) bool { return x.State != "" }), func(x swpES) string {
		return swpFmt("%s:%s:%s:%.2f", x.ServiceID, x.State, x.StartedAt, x.EstimatedMemoryGB)
	})
	slices.Sort(running)
	raw, _ := json.Marshal(append([]any{v.activeNodeID(), emptyText(dev.CapturedAt), string(dev.Snapshot), running}, extra...))
	changed := string(raw) != *slot
	*slot = string(raw)
	return changed
}
func (v *viewState) swpComboAssets() ([]swpEA, []swpMA) {
	reg := v.activeRegistry()
	return swpSlice(swpKeep(reg.Engines, v.isStandaloneEngineUsable), func(e swpEA) swpEA { e.Family = v.serviceParamsEngineFamily(e.Name); return e }), swpKeep(reg.Models, func(m swpMA) bool { return m.Available })
}
func (v *viewState) swpComboRequest() (req core.SweepComboRequest, engines []swpEA, models []swpMA, reason string) {
	cl, fams := &v.sweepState().combo, []string(nil)
	cl.init()
	allEng, allMdl := v.swpComboAssets()
	engines, models = swpKeep(allEng, func(e swpEA) bool { return cl.engines[e.Name] }), swpKeep(allMdl, func(m swpMA) bool { return cl.models[m.Name] })
	req.Engines, req.Models = swpSlice(engines, func(e swpEA) string { return e.Name }), swpSlice(models, func(m swpMA) string { return m.Name })
	for _, e := range engines {
		swpPush(&fams, !slices.Contains(fams, e.Family) && len(core.SweepAxesForFamily(e.Family)) > 0, e.Family)
	}
	ctx, ctxOK := swpParseOptInt(cl.context, 1, 1<<24)
	k, kOK := swpParseOptInt(cl.promoteK, 1, core.SweepMaxItems)
	think := v.effectiveReasoningMode() == core.ReasoningModeOn
	if len(engines) == 0 || len(models) == 0 || !ctxOK || (think && !kOK) {
		return req, engines, models, l10n.TR(pick(len(engines) == 0 || len(models) == 0, "sweep.combo.block.pick", pick(!ctxOK, "sweep.block.base_context", "sweep.combo.block.promote_k")))
	}
	req.ContextSize, req.PromoteK = ctx, pick(think, int(k), 0)
	for _, fam := range pick(think, fams, nil) {
		vals, cust := cl.familyState(fam)
		axes, axisErr := swpCollectAxes(fam, vals, cust, swpMA{}, false)
		if axisErr != "" {
			return req, engines, models, axisErr
		}
		swpPush(&req.Round2Axes, len(axes) > 0, core.SweepFamilyAxes{Family: fam, Axes: axes})
	}
	return
}
func (v *viewState) refreshSweepComboPlan() {
	cl := &v.sweepState().combo
	if req, engines, models, reason := v.swpComboRequest(); reason != "" {
		cl.planKey, cl.plan, cl.planErr = "", nil, nil
	} else if v.swpPlanKeyChanged(&cl.planKey, req) {
		if v.service != nil {
			p, e := v.service.PlanSweepCombosOn(v.activeNodeID(), req)
			cl.plan, cl.planErr = &p, e
		} else if norm, e := core.NormalizeSweepComboRequest(req); e != nil {
			cl.plan, cl.planErr = nil, e
		} else {
			p := core.BuildSweepCombos(norm, engines, models)
			cl.plan, cl.planErr = &p, core.FinishSweepComboPlan(norm, &p)
		}
	}
}
func (v *viewState) sweepContinueBlocked(rec core.SweepRecord) bool {
	nid := swpNodeID(rec.NodeID)
	return pick(nid == core.LocalNodeID, v.environmentMissing, func() bool { n, ok := v.findNode(nid); return !ok || !n.Online })()
}
func (v *viewState) sweepOnActiveNode(r core.SweepRecord) bool {
	return swpNodeID(r.NodeID) == v.activeNodeID()
}
func (v *viewState) sweepComboBlockReason() string { return v.swpBlockReason(true) }
func (v *viewState) sweepStartBlockReason() string { return v.swpBlockReason(false) }
func (v *viewState) activeSweepID() string {
	return swpIf(v.service != nil, func() string { return v.service.ActiveSweepID() })
}
func (v *viewState) swpBlockReason(combo bool) string {
	l, isO := v.sweepState(), func(x swpES) bool { return x.State == "orphaned" }
	hasO, errS := func(e swpES, ss []swpES) bool { return isO(e) || swpAny(ss, isO) }, func(e *swpAE) string { return swpMap(e, func(x *swpAE) string { return human(x.Code) }) }
	if k := cmp.Or(pick(v.remoteView() && !v.activeNode().Online, "sweep.block.node_offline", ""), pick(!v.remoteView() && (v.environmentMissing() || !v.preflightReady()), "agent_bench.block.preflight", ""), pick(!v.remoteView() && (hasO(v.engineState, v.managedServices) || (v.service != nil && hasO(v.service.Engine(), v.service.ManagedServices()))), "sweep.block.orphaned", ""), pick(v.busy, "agent_bench.block.busy", "")); k != "" {
		return l10n.TR(k)
	}
	modeErr := pick(combo, func() string {
		_, _, _, r := v.swpComboRequest()
		return cmp.Or(r, pick(l.combo.planErr != nil || l.combo.plan == nil, cmp.Or(errS(l.combo.planErr), l10n.TR("sweep.combo.block.pick")), ""))
	}, func() string {
		m, mOK := v.findModelAsset(v.model)
		_, baseErr := v.swpBaseErr(false)
		axes, axisErr := v.swpAxesAndErr()
		eligErr := swpIf(!v.remoteView() && !v.hasSelectedUsableEngine(), func() string {
			el := v.eligibility(v.engine)
			return pick(el.State == core.EngineCheckChecking, l10n.TR("agent_bench.block.checking"), pick(el.State == core.EngineCheckIneligible, human(el.Reason), l10n.TR("sweep.block.select_model")))
		})
		noPend := l.planErr != nil || l.plan == nil || !swpAny(l.plan.Items, func(it swpPI) bool { return it.Status == core.SweepItemPending })
		return cmp.Or(pick(v.engine == "", l10n.TR("sweep.block.select_model"), ""), eligErr, pick(len(core.SweepAxesForFamily(v.serviceParamsEngineFamily(v.engine))) == 0, l10n.TR("sweep.block.engine_unsupported"), ""), pick(len(v.compatibleModelsForSelectedEngine()) == 0, l10n.TR("dashboard.candidate.no_compatible_models_hint"), ""), pick(v.model == "" || !mOK || !m.Available || !v.compatibleModel(m), l10n.TR("sweep.block.select_model"), ""), swpIf(baseErr != "", func() string { return l10n.TR(baseErr) }), axisErr, pick(len(axes) == 0, l10n.TR("sweep.block.no_axis"), ""), pick(noPend, cmp.Or(errS(l.planErr), l10n.TR("sweep.block.nothing_to_run")), ""))
	})()
	_, floorOK := swpParseFloatRange(l.speedFloor, 0)
	_, _, smokeOK := v.sweepSmokeStartConfig()
	return cmp.Or(modeErr, pick(!floorOK, l10n.TR("sweep.block.speed_floor"), pick(!smokeOK, l10n.TR("sweep.block.smoke_min_pass_rate"), "")))
}
func (v *viewState) swpStart(stopRunning bool) {
	l, ctx := v.sweepState(), v.ctx
	floor, ok := swpParseFloatRange(l.speedFloor, 0)
	if smokeOn, smokeMin, smokeOK := v.sweepSmokeStartConfig(); ok && smokeOK && v.service != nil {
		req := core.SweepStartRequest{NodeID: pick(v.remoteView(), v.activeNodeID(), ""), ReasoningMode: v.effectiveReasoningMode(), SpeedFloorTPS: floor, SmokeEnabled: smokeOn, SmokeMinPassRate: smokeMin, StopRunningServices: stopRunning, ConfirmedStopServices: pick(stopRunning, slices.Clone(l.confirmServices), nil)}
		if l.mode == sweepModeCombo {
			if cr, _, _, reason := v.swpComboRequest(); reason == "" && l.combo.plan != nil && l.combo.planErr == nil {
				req.Combo = &cr
			}
		} else if axes, err := v.swpAxesAndErr(); err == "" && len(axes) > 0 {
			req.Base, req.Axes = v.swpBaseRequest(), axes
		}
		if req.Combo != nil || len(req.Axes) > 0 {
			v.swpWorkOp("sweep.toast.started", func() (swpRec, *swpAE, bool) { r, e := v.service.StartSweep(ctx, req); return r, e, false }, func(svcs []string) { l.confirmServices = svcs }, func() { l.confirmServices = nil }, nil)
		}
	}
}
func swpScrollBox(well bool, hostKey, scKey string, bg s.Color, persist bool, hostA, scA []s.Attr, fn func()) {
	host, scSt := ui.Column().Key(hostKey).Style(hostA...), cmp.Or(swpIf(persist, func() *ui.ScrollState { return swpPtr(pageWindowState(swpWinKey{"scroll", scKey}, ui.NewScrollState)) }), ui.NewScrollState())
	emitIf(well, func() { cardInsetWell(host) })
	o := design.OverlayScrollbarOptions{Key: "sweep-sb-" + scKey, Scroll: scSt, Vertical: true, HitZoneWidth: scrollbarGutter, SurfaceColor: bg}
	host.Children(func() {
		design.RenderOverlayScrollbars(host, design.ScrollView(design.ScrollViewOptions{}).Key("sweep-scroll-"+scKey).Style(scA...).TrackScroll(scSt).Scrollbars(false).Children(fn), o)
	})
}
func swpCheckBox(on bool, sz, icoSz, rad float32) {
	c := design.TokensOf().Color
	ic := func() { emitIf(on, func() { svgGlyph(remixicon.Check, icoSz, solidContrastFg(c.Active.Solid)) }) }
	centeredSlot(sz, sz, ic).Style(s.Radius(rad), pick(on, s.Background(c.Active.Solid), s.Of(s.Background(c.Surface), border1(c.BorderStrong))))
}
func applySweepSelectableStyle(el ui.Element, sel bool, hoverBdr, defBdr s.Color) {
	c, sc := design.TokensOf().Color, design.StateScale(swpSA)
	el.Style(s.BorderWidth(1), pick(sel, s.Of(s.Background(sc.SubtleBg), s.BorderColor(pick(currentPreferences().HighContrast, sc.Solid, sc.Border))), s.Of(s.Background(c.Surface), s.BorderColor(defBdr), s.Hover(s.Background(c.SurfaceHover), s.BorderColor(hoverBdr)), s.Pressed(s.Background(c.SurfacePressed), s.BorderColor(c.BorderStrong)))))
}
func sweepOptionChip(k, l string, c *bool) { swpOptionChipSig(k, l, bindSignal(c, true)) }
func swpOptionChipSig(key, label string, sig *ui.Signal[bool]) {
	t, clr, in, rel := swpTok()
	sc, on, mw := design.StateScale(swpSA), sig.Peek(), s.MinWidth(boldStableWidth(label, t.Type.Caption))
	chip := ui.CheckboxBase(sig).Key(key).Label(label).Style(swpNoShr, s.Align(s.Center), s.Gap(rel.Atomic), s.MinHeight(t.Control.SM), s.Padding(in.ControlY, in.ControlX), s.Radius(t.Radius.Control))
	applySweepSelectableStyle(chip, on, clr.BorderStrong, clr.BorderDefault)
	w, fg := s.Weight(pick(on, 700, 400)), pick(on, sc.Fg, clr.FgPrimary)
	tx := func() { swpTxt(label, t.Type.Caption, w, fg, true, swp1L) }
	chip.Children(swpDo(func() { swpCheckBox(on, 12, 9, t.Radius.XS) }, func() { swpBox(tx, mw) }))
}
func swpSectionHeader(title string, leading, trailing func()) {
	t, clr, in, rel := swpTok()
	lbl := func() { balancedText(title).Style(scFont(t.Type.Caption, s.Bold, clr.FgPrimary, false), swpGrow0) }
	lF, rF := func() { hCenter(rel.Tight, swpDo(leading, lbl)).Style(s.Grow(1), s.MinWidth(120)) }, swpFn(trailing != nil, func() { hWrapCenter(rel.Atomic, trailing).Style(swpMax100) })
	hWrap(rel.Tight, swpDo(lF, rF)).Style(s.PaddingY(in.NestedY))
}
func (v *viewState) sweepModeSwitch() bool { return v.sweepModeSwitchWithParams(nil) }
func (v *viewState) sweepModeSwitchWithParams(paramsBody func()) bool {
	if v.agentBench == nil || !v.agentBench.sweep {
		return false
	}
	l, ml := v.sweepState(), tr("sweep.mode.label")
	t, clr, in, rel := swpTok()
	opts, idx := []swpOpt{{Value: sweepModeCombo, Label: tr("sweep.mode.combo")}, {Value: sweepModeParams, Label: tr("sweep.mode.params")}}, pick(l.mode == sweepModeCombo, 0, 1)
	bt := trf("sweep.bundle.summary", "bundle", core.SweepBundle)
	l1, l2 := func() { secondaryCaption(ml).Style(s.FontWeight(s.Bold), swp1L) }, func() { segmentedControl(ml, &l.mode, opts) }
	var txtEl ui.Element
	pIn, lIn := swpDo(func() { svgGlyph(remixicon.SlidersHorizontal, 13, clr.FgSecondary) }, func() { txtEl = captionNum(bt).Style(swp1LMin0).TruncateMiddle() }), swpDo(l1, l2)
	topIn := swpDo(func() { hWrapCenter(rel.Tight, lIn).Style(swpMax100) }, func() { ui.Box().Style(s.Grow(1)) }, func() {
		hCenter(rel.Atomic, pIn).Style(swpMax100, swpMin0).Label(bt)
		tipTrunc(txtEl, bt, t.Type.Caption, false)
	})
	swap, body, pk, panSt := design.BeginViewSwapKeyed("pages.sweep.mode", strconv.Itoa(idx), idx, true), pick(l.mode == sweepModeCombo, v.swpComboSelection, paramsBody), swpFmt("sweep-mode-panel-%d", idx), s.Of(swpWFill, s.Gap(rel.Group), s.PaddingTop(in.NestedX))
	pFn := swpFn(body != nil, func() { p := ui.Column().Key(pk).Style(panSt); swap.Enter(p); p.Children(body) })
	vStack(0, swpDo(func() { hWrap(rel.Group, topIn) }, func() { swpCol("sweep-mode-panels", pFn, swpWFill, sizeHeightTransition()) }))
	return l.mode == sweepModeCombo || paramsBody != nil
}
func (v *viewState) swpRenderSmokeAndReasoning() {
	l, in, mo := v.sweepState(), design.TokensOf().Space.Inset, v.effectiveReasoningMode() != core.ReasoningModeOn
	kp, sl, ml, moT := pick(l.mode == sweepModeCombo, "sweep-combo-smoke", "sweep-params-smoke"), tr("sweep.smoke.label"), tr("sweep.smoke.min_pass_rate"), tr(pick(l.mode == sweepModeCombo, "sweep.combo.measure_only", "sweep.measure_only"))
	th, moF, sp1, sp2 := func() { swpBox(func() { monoField(ml, tr("sweep.hint.smoke_min_pass_rate"), "75", "", &l.smokeMinPassRate) }, swpWFill, s.MaxWidth(280)) }, func() { secondaryCaption(moT) }, collapseSpacing{Top: in.NestedY}, collapseSpacing{Top: in.ControlY}
	cardDivider()
	swpCol(kp, swpDo(func() { labeledSwitchRow(sl, tr("sweep.hint.smoke"), sl, &l.smokeEnabled) }, func() { collapseRevealPadded(kp+"-threshold", l.smokeEnabled, sp1, th) }), swpWFill, s.Gap(0))
	cardDivider()
	swpCol("sweep-reasoning-mode", swpDo(v.reasoningModeView, func() { collapseRevealPadded("sweep-reasoning-measure-only", mo, sp2, moF) }), swpWFill, s.Gap(0))
}

func sweepStarterPresetApply(fam, preset string, values swpValMap, custom swpCustMap, m swpMA, hasModel bool) {
	clear(values)
	clear(custom)
	setOpt := func(f swpF, opts ...string) {
		if !slices.Contains(core.SweepAxesForFamily(fam), f) {
			return
		}
		avail := swpAxisOptionsFor(l10n.CurrentLocale(), f, m, hasModel)
		for _, want := range opts {
			if slices.ContainsFunc(avail, func(o [2]string) bool { return o[0] == want }) {
				if values[f] == nil {
					values[f] = map[string]bool{}
				}
				values[f][want] = true
			}
		}
	}
	switch preset {
	case "balanced":
		setOpt(core.SweepAxisContextSize, "8192")
		setOpt(core.RunParamFlashAttn, "on")
		setOpt(core.RunParamKVCacheType, "f16", "q8_0")
		setOpt(core.RunParamMLXKVBits, "off", "8")
		setOpt(core.RunParamKVCacheDtype, "auto", "fp8")
		setOpt(core.RunParamOMLXMemGuard, "balanced")
		setOpt(core.RunParamSplashKVFormat, "bf16", "int8")
	case "low_memory":
		setOpt(core.SweepAxisContextSize, "4096", "8192")
		setOpt(core.RunParamFlashAttn, "on")
		setOpt(core.RunParamKVCacheType, "q8_0", "q4_0")
		setOpt(core.RunParamMLXKVBits, "8", "4")
		setOpt(core.RunParamKVCacheDtype, "fp8")
		setOpt(core.RunParamOMLXMemGuard, "safe")
		setOpt(core.RunParamSplashKVFormat, "int8", "q4_gs32_zpf16")
	case "long_context":
		setOpt(core.SweepAxisContextSize, "16384", "32768")
		setOpt(core.RunParamFlashAttn, "on")
		setOpt(core.RunParamKVCacheType, "q8_0")
		setOpt(core.RunParamMLXKVBits, "8")
		setOpt(core.RunParamKVCacheDtype, "fp8")
		setOpt(core.RunParamOMLXMemGuard, "safe", "balanced")
		setOpt(core.RunParamSplashKVFormat, "int8")
	}
}

func (v *viewState) renderSweepStarterPresets(fam string, m swpMA, hasModel bool) {
	if len(core.SweepAxesForFamily(fam)) == 0 {
		return
	}
	t, clr, _, rel := swpTok()
	l := v.sweepState()
	presets := [3][2]string{
		{"balanced", "sweep.starter.balanced"},
		{"low_memory", "sweep.starter.low_memory"},
		{"long_context", "sweep.starter.long_context"},
	}
	hWrapCenter(rel.Tight, func() {
		capTxt(tr("sweep.starter.label"), clr.FgSecondary, s.FontWeight(600), swp1L)
		for _, p := range presets {
			key, label := p[0], tr(p[1])
			sizedButton(design.ButtonOutline, design.SizeSM, label).Key("sweep-starter-" + key).OnClick(v.withNotify(func() {
				sweepStarterPresetApply(fam, key, l.values, l.customValues, m, hasModel)
				l.planKey = ""
			}))
		}
	}).Style(fillMin0, s.PaddingTop(t.Space.Inset.ControlY))
}
func (v *viewState) sweepSelection() bool {
	if v.agentBench == nil || !v.agentBench.sweep || v.sweepState().mode == sweepModeCombo {
		return false
	}
	v.swpSyncSelection()
	l, fam := v.sweepState(), v.serviceParamsEngineFamily(v.engine)
	t, clr, in, rel := swpTok()
	if v.engine != "" && engineSupportsNativeAutoTune(fam) {
		hasManualSweep := len(core.SweepAxesForFamily(fam)) > 0
		active := v.strataAutoTuneActive()
		if !v.remoteView() || !hasManualSweep {
			if hasManualSweep && !active {
				st := v.strataTuneState()
				toggleOpts := []design.NativeSelectOption[bool]{
					{Value: false, Label: tr("sweep.autotune.toggle.auto")},
					{Value: true, Label: tr("sweep.autotune.toggle.manual")},
				}
				swpDiv()
				swpRow("autotune-mode-toggle", func() {
					segmentedControl(tr("sweep.autotune.toggle.label"), &st.useManualSweep, toggleOpts)
				}, swpWFill, s.Align(s.Center), s.PaddingTop(in.ControlY))
			}
			if !hasManualSweep || !v.strataTuneState().useManualSweep || active {
				v.renderStrataAutoTunePanel(v.engine, v.model)
				return true
			}
		}
	}
	if v.engine != "" && len(core.SweepAxesForFamily(fam)) == 0 {
		compactNotice(swpSW, tr("sweep.block.engine_unsupported"))
		return true
	}
	hdrTr := func() {
		p := core.ParseRunParams(fam, v.swpBaseRequest())
		key, val := pick(fam == "" || fam == "llama-cpp", "common.max_concurrency", pick(fam == "vllm", "sweep.fixed.max_num_seqs", "")), pick(fam == "vllm", pick(p.MaxNumSeqs != "", "--max-num-seqs "+p.MaxNumSeqs, tr("common.default")), pick(p.ParallelSlots != "", "-np "+p.ParallelSlots, tr("common.default")))
		ft, rb := swpIf(key != "", func() string { return tr(key) + ": " + val }), tr("sweep.fixed.readonly_badge")
		f1, f2 := func() { tipTrunc(captionNum(ft).Style(swp1LMin0), ft, t.Type.Caption, false) }, func() { smBadge(rb, swpSN, badgeOutline) }
		emitIf(key != "", func() { hWrapCenter(rel.Atomic, swpDo(f1, f2)).Style(swpMax100) })
	}
	tOpts, pOpts := []swpOpt{{Value: "", Label: tr("sweep.tier.none")}, {Value: serviceParamsTierBalanced, Label: tr("services.params.tier.balanced")}, {Value: serviceParamsTierMemory, Label: tr("services.params.tier.memory")}, {Value: serviceParamsTierThroughput, Label: tr("services.params.tier.throughput")}}, []swpOpt{{Value: "", Label: tr("sweep.base.default")}}
	swpEach(v.lookupServicePresets(v.model, v.engine), func(p swpSP) { n := swpTrim(p.PresetName); swpPush(&pOpts, n != "", swpOpt{Value: n, Label: n}) })
	lB, lS, lC, pC, lE, pE, lT, bSec := tr("sweep.base.label"), tr("sweep.speed_floor.label"), tr("sweep.base.context_label"), tr("sweep.base.context_placeholder"), tr("sweep.base.extra_args_label"), tr("sweep.base.extra_args_placeholder"), tr("sweep.tier.label"), tr("sweep.section.base")
	g1, g2, g3, g4 := func() { selectField(lB, "", &l.presetChoice, pOpts) }, func() { monoField(lS, tr("sweep.hint.speed_floor"), "20", "", &l.speedFloor) }, func() { monoField(lC, tr("sweep.hint.base_context"), pC, "", &l.baseContext) }, func() { swpMono(lE, pE, &l.baseExtraArgs) }
	onTier := func(next string) {
		l.tier = next
		emitIf(next != "", func() { l.baseContext, l.baseExtraArgs = "", stripTierManagedExtraArgs(fam, next, l.baseExtraArgs) })
	}
	body := func() {
		bindSignal(&l.tier, true, onTier)
		bindSignal(&l.presetChoice, true, func(string) { l.baseContext, l.confirmServices = "", nil })
		vStack(rel.Group, swpDo(func() { segmentedField(lT, "", &l.tier, tOpts) }, func() { gridCols(contentColumns(260, 2), rel.Group).Children(swpDo(g1, g2, g3, g4)) }, v.swpRenderSmokeAndReasoning)).Style(s.PaddingY(in.NestedY))
	}
	swpCol("sweep-base-box", swpDo(swpDiv, func() { swpSectionHeader(bSec, func() { svgGlyph(remixicon.Settings, 14, clr.FgSecondary) }, hdrTr) }, body), fillMin0, s.Gap(0), sizeHeightTransition())
	m, ok := v.findModelAsset(v.model)
	v.renderSweepStarterPresets(fam, m, ok)
	swpRenderAxisSection("", tr("sweep.section.axes"), nil, fam, l.values, l.customValues, m, ok)
	base, baseErr := v.swpBaseErr(true)
	axes, axisErr := v.swpAxesAndErr()
	if v.model == "" || v.engine == "" || len(core.SweepAxesForFamily(fam)) == 0 || baseErr != "" || axisErr != "" || len(axes) == 0 {
		l.planKey, l.plan, l.planErr = "", nil, nil
	} else if req, ctxL, memB := (core.SweepPlanRequest{Base: base, Axes: axes}), swpIf(ok, func() int64 { return swpPtr(m.ContextLength) }), swpIf(ok, func() int64 { return swpPtr(m.EffectiveMemoryBytes()) }); v.swpPlanKeyChanged(&l.planKey, req, ctxL, memB) {
		on := func() { p, e := v.service.PlanSweepOn(v.activeNodeID(), req); l.plan, l.planErr = &p, e }
		swpElse(v.service != nil, on, func() {
			items, e := core.BuildSweepItems(fam, req.Base, req.Axes, pick(ok, m.ContextLength, nil))
			l.plan, l.planErr = &core.SweepPlan{Family: fam, Items: items}, e
		})
	}
	v.swpRenderPlanPreview(false, 0, 0)
	return true
}
func (v *viewState) swpComboSelection() {
	l := v.sweepState()
	t, _, in, rel := swpTok()
	cl := &l.combo
	cl.init()
	engines, models := v.swpComboAssets()
	engItems := swpSlice(engines, func(e swpEA) swpPickItem {
		b := v.engineComputeBackend(e)
		return swpPickItem{e.Name, computeBackendChoiceLabel(e.Name, b), func() { engineIconBox(v.engineIconHint(e.Name), 22, t.Radius.SM) }, func() { computeBackendBadge(b) }}
	})
	mdlItems := swpSlice(models, func(m swpMA) swpPickItem {
		tag := core.ModelFormatLabel(m.Format)
		return swpPickItem{m.Name, modelLabel(m), func() { modelIconBox(v.modelIconHint(m.Name), 22, t.Radius.SM) }, func() { swpBadges(swpBadgeSpec{tag != "", tag, swpSN, badgeOutline}) }}
	})
	pickedEng, pickedMdl, eT, mT := 0, 0, tr("sweep.combo.engines"), tr("sweep.combo.models")
	pickCols := contentColumns(320, 2)
	titleW := max(cachedMeasureTextWidth(eT, t.Type.Caption, 700, false), cachedMeasureTextWidth(mT, t.Type.Caption, 700, false))
	actW := cachedMeasureTextWidth(tr("common.select_all"), t.Type.Caption, 500, false) + cachedMeasureTextWidth(tr("common.clear_selection"), t.Type.Caption, 500, false) + in.ControlCompact*4 + rel.Atomic
	need1Row := titleW + actW + 14 + rel.Tight*3 + 48 + in.NestedX*2 + 16
	availCardW := (max(float32(200), estimatedContentWidth()-t.Card.Padding*2) - pick(pickCols > 1, rel.Group, float32(0))) / float32(pickCols)
	stackHdr, anyMulti := availCardW < need1Row, len(engItems) > 1 || len(mdlItems) > 1
	gridCols(pickCols, rel.Group).Key("sweep-combo-pick-grid").Children(swpDo(
		func() { pickedEng = swpPick("engines", "eng", eT, remixicon.Server, engItems, cl.engines, stackHdr, anyMulti) },
		func() { pickedMdl = swpPick("models", "mdl", mT, remixicon.Box, mdlItems, cl.models, stackHdr, anyMulti) },
	))
	thinking, cols, sp := v.effectiveReasoningMode() == core.ReasoningModeOn, contentColumns(220, 3), collapseSpacing{Top: in.NestedX}
	cL, cPh, sL, pL, pPh := tr("sweep.combo.context"), strconv.FormatInt(core.SweepDefaultComboContext, 10), tr("sweep.speed_floor.label"), tr("sweep.combo.promote_k"), strconv.Itoa(core.SweepDefaultPromoteK)
	prom := func() { monoField(pL, tr("sweep.hint.promote_k"), pPh, "", &cl.promoteK) }
	f1, f2, f3 := func() { monoField(cL, tr("sweep.hint.combo_context"), cPh, "", &cl.context) }, func() { monoField(sL, tr("sweep.hint.speed_floor"), "20", "", &l.speedFloor) }, swpFn(cols == 3, func() { swpKBox("sweep-combo-promote-slot", swpFn(thinking, prom), fillMin0) })
	r1G, r1C := func() { gridCols(cols, rel.Group).Children(swpDo(f1, f2, f3)) }, func() { collapseRevealPadded("sweep-combo-promote-compact", cols < 3 && thinking, sp, prom) }
	swpCol("sweep-combo-round1-settings", swpDo(swpDiv, func() { swpCol("sweep-combo-r1-fields", swpDo(r1G, r1C), swpWFill, s.Gap(0)) }, v.swpRenderSmokeAndReasoning), fillMin0, s.Gap(rel.Group), sizeHeightTransition())
	seenFam := map[string]bool{}
	for _, eng := range engines {
		if fam := eng.Family; len(core.SweepAxesForFamily(fam)) > 0 && !seenFam[fam] {
			seenFam[fam] = true
			active, r2T, ic := thinking && swpAny(engines, func(e swpEA) bool { return e.Family == fam && cl.engines[e.Name] }), trf("sweep.combo.round2_family", "family", starterEngineLabel(fam)), func() { engineIconBox(fam, 20, t.Radius.SM) }
			swpRev("sweep-combo-r2-"+fam, active, func() {
				vals, cust := cl.familyState(fam)
				swpRenderAxisSection("combo-"+fam+"-", r2T, ic, fam, vals, cust, swpMA{}, false)
			})
		}
	}
	v.refreshSweepComboPlan()
	v.swpRenderPlanPreview(true, pickedEng, pickedMdl)
}
func (v *viewState) swpRenderPlanPreview(combo bool, pickedEng, pickedMdl int) {
	l := v.sweepState()
	t, clr, in, rel := swpTok()
	cl, selKey, planErr := &l.combo, pick(combo, "", l.selectionKey), pick(combo, l.combo.planErr, l.planErr)
	live := pick(combo, swpMap(cl.plan, func(p *core.SweepComboPlan) []swpPI { return p.Items }), swpMap(l.plan, func(p *core.SweepPlan) []swpPI { return p.Items }))
	hasInput := (combo && pickedEng > 0 && pickedMdl > 0) || (!combo && (swpAny(slices.Collect(maps.Values(l.customValues)), func(x string) bool { return swpTrim(x) != "" }) || swpAny(slices.Collect(maps.Values(l.values)), func(m map[string]bool) bool { return slices.Contains(slices.Collect(maps.Values(m)), true) })))
	cache, items, stale, axes := pageWindowState(swpWinKey{"preview", pick(combo, "combo", "params")}, func() sweepPreviewCache { return sweepPreviewCache{} }), ([]swpPI)(nil), false, ([]swpAx)(nil)
	if planErr == nil && len(live) > 0 {
		items = live
		emitIf(!combo, func() { axes, _ = v.swpAxesAndErr() })
		r2m := swpMap(cl.plan, func(p *core.SweepComboPlan) int { return p.Round2Max })
		emitIf(cache != nil, func() { cache.selectionKey, cache.items, cache.axes, cache.round2Max = selKey, live, axes, r2m })
	} else if cache != nil {
		same := selKey == "" || cache.selectionKey == selKey
		emitIf(planErr == nil && hasInput && same && len(cache.items) > 0, func() { items, stale, axes = cache.items, true, cache.axes })
		emitIf(!same || !hasInput, func() { cache.items, cache.axes = nil, nil })
	}
	pKey, pending, summary := pick(combo, "sweep-combo-preview", "sweep-preview"), len(swpKeep(items, func(it swpPI) bool { return it.Status == core.SweepItemPending })), ""
	if len(items) > 0 {
		roughRange := func(trials int) string {
			if trials <= 0 {
				return ""
			}
			minPer := pick(l.smokeEnabled, 3, 6)
			maxPer := pick(l.smokeEnabled, 6, 12)
			return trf("sweep.preview.eta_range", "min", trials*minPer, "max", trials*maxPer)
		}
		if combo && v.effectiveReasoningMode() == core.ReasoningModeOn {
			r2 := pick(stale && cache != nil, swpMap(cache, func(c *sweepPreviewCache) int { return c.round2Max }), swpMap(cl.plan, func(p *core.SweepComboPlan) int { return p.Round2Max }))
			summary = trf("sweep.combo.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending, "round2", r2)
			if rEta := roughRange(pending + r2); rEta != "" {
				summary += " · " + rEta
			}
		} else {
			eta := time.Duration(0)
			if !combo && pending > 0 && v.model != "" && v.engine != "" {
				m, ok := v.findModelAsset(v.model)
				mp, fam, total, n := pick(ok, cleanMatchPath(m.Path), ""), v.serviceParamsEngineFamily(v.engine), time.Duration(0), 0
				for _, r := range v.historyRuns() {
					rp, rf := cleanMatchPath(emptyText(r.ModelPath)), swpTrim(emptyText(r.EngineFamily))
					d, dOK := swpTimeRangeDur(emptyText(r.StartedAt), emptyText(r.FinishedAt))
					emitIf(dOK && (r.Status == "complete" || r.Status == "completed") && emptyText(r.Bundle) == core.SweepBundle && pick(mp != "" && rp != "", rp == mp, emptyText(r.ModelName) == v.model) && pick(rf != "" && fam != "", strings.EqualFold(rf, fam), emptyText(r.Engine) == v.engine), func() { total, n = total+d, n+1 })
				}
				swpSet(&eta, n > 0, (total/time.Duration(max(1, n)))*time.Duration(pending))
			}
			etaSuffix := pick(eta > 0, " · "+trf("sweep.preview.eta", "duration", formatDurationFor(uiLang(), eta)), pick(pending > 0, " · "+roughRange(pending), ""))
			summary = trf("sweep.preview.summary", "total", len(items), "pending", pending, "excluded", len(items)-pending) + etaSuffix
		}
	}
	pTitle, exSz := tr("sweep.section.preview"), currentTheme().Rem(.86)
	h1, h2, h3, h4 := func() { svgGlyph(remixicon.List, 14, clr.FgSecondary) }, func() { swpTxt(pTitle, t.Type.Caption, s.Bold, clr.FgPrimary, false, swpFix1L) }, func() { ui.Box().Style(s.Grow(1)) }, func() { prettyText(summary).Style(scFont(t.Type.Caption, 400, clr.FgSecondary, true)) }
	hdrRow, rowPad := func() { hWrap(rel.Tight, swpDo(h1, h2, h3, h4)).Style(s.PaddingY(in.ControlY)) }, s.Of(s.Padding(in.ControlY, in.NestedY), s.Radius(t.Radius.SM))
	axL, axV := sweepAxisLabelFor, sweepValueSummaryFor
	listBody := func() {
		swpScrollBox(true, "sweep-preview-scroll-host-"+pKey, "preview-"+pKey, clr.Sunken, true, []s.Attr{swpWFill, s.MinHeight(120), s.MaxHeight(220), s.Overflow(s.Clip)}, []s.Attr{swpWFill, s.MaxHeight(220)}, func() {
			vStack(rel.Atomic, func() {
				for _, it := range items {
					excl, fg := it.Status == core.SweepItemExcluded, pick(it.Status == core.SweepItemExcluded, clr.FgTertiary, clr.FgPrimary)
					idxB := func() { swpBox(func() { mutedNum(swpFmt("#%d", it.Index+1)).Style(swp1L) }, s.Width(28), swpNoShr) }
					c1, c2 := func() { engineIconBox(v.engineIconHint(it.Request.Engine), 18, t.Radius.SM) }, func() { capTxt(it.Request.Engine+" · "+it.Request.Model, fg, s.Grow(1), s.MinWidth(120)) }
					axFn := func(a swpAx) string { return axL(a.Field) + ": " + axV(a.Field, it.Values[a.Field]) }
					pTxt, det := strings.Join(swpSlice(axes, axFn), " · "), swpIf(excl, func() string { return sweepPlanExcludeDetail(it.Status, it.Reason, it.EstimatedGB, it.AvailableGB) })
					pB, exF := func() { swpTxt(pTxt, t.Type.Caption, 400, fg, true, s.Grow(1), s.MinWidth(120)) }, func() { prettyText(det).Style(scFont(exSz, 400, clr.FgTertiary, true), swpMin0) }
					hWrap(rel.Tight, swpDo(idxB, pick(combo, swpDo(c1, c2), pB), swpFn(excl, exF))).Style(rowPad)
				}
			}).Style(s.PaddingY(in.ControlY), s.PaddingStart(in.NestedY), s.PaddingEnd(max(in.NestedX, scrollbarGutter)))
		})
	}
	rIn, rSt := swpDo(swpDiv, hdrRow, listBody), s.Of(fillMin0, s.Gap(rel.Tight), s.Opacity(pick(stale, float32(0.55), float32(1))), sizeHeightTransition())
	swpRev(pKey+"-reveal", len(items) > 0, func() { swpCol(pKey, rIn, rSt) })
	active := v.activeSweepID()
	_, hasAct := v.findSweepRecord(active)
	reason, showAct, showConf, cDis := swpIf(active == "", func() string { return v.swpBlockReason(l.mode == sweepModeCombo) }), active != "", active == "" && len(l.confirmServices) > 0, v.sweepResultUI().cancellingID == active
	vpL, caL, stL, bP, onSt := tr("sweep.action.view_progress"), tr("sweep.action.cancel"), tr("sweep.action.start"), design.ButtonPrimary, v.withNotify(func() { v.swpStart(false) })
	actO := noticeBannerOptions{Key: "sweep-start-active-notice", Kind: swpSI, Size: bannerCompact, NoTransition: true, Message: tr("sweep.active.running"), Actions: swpDo(swpFn(hasAct, func() { outlineButton(vpL).OnClick(v.withNotify(func() { v.openSweep(active) })) }), func() { outlineButton(caL).Disabled(cDis).OnClick(v.withNotify(func() { v.cancelSweep(active) })) })}
	swpRev("sweep-start-active", showAct, func() { noticeBanner(actO) })
	v.renderSweepStartReasonBanner(!showAct && reason != "", reason)
	swpConfirmBanner("sweep-start-confirm", showConf, l.confirmServices, "sweep.confirm.stop_and_start", reason != "", v.withNotify(func() { l.confirmServices = nil }), v.withNotify(func() { v.swpStart(true) }))
	v.renderBenchmarkProcessInterference("sweep-process-interference", !showAct && !showConf)
	stBtn := func() { leadingIconButton(bP, remixicon.Play, stL).Disabled(reason != "").OnClick(onSt) }
	collapseReveal("sweep-start-submit", !showAct && !showConf, rel.Group, swpDo(swpDiv, func() { swpRow("", stBtn, swpWFill, s.Justify(s.End), s.Align(s.Center)) }))
}
func swpPick(kind, short, title string, icon func() *ui.SVG, items []swpPickItem, sel map[string]bool, stackHdr, anyMulti bool) int {
	t, clr, in, rel := swpTok()
	cardKey, picked := "sweep-combo-"+kind, 0
	swpEach(items, func(it swpPickItem) { picked += pick(sel[it.name], 1, 0) })
	search := cmp.Or(pageWindowState(swpWinKey{"search", "combo-" + short + "-search"}, func() selectSearchState { return selectSearchState{} }), &selectSearchState{})
	querySig, minW, cnt := bindSignal(&search.query, false), tabularSampleWidth(swpFmt("%d / %d", len(items), len(items)), currentTheme().Rem(.86), 400)+rel.Tight*2+2, swpFmt("%d / %d", picked, len(items))
	selAll := func() {
		q := querySig.Peek()
		swpEach(swpKeep(items, func(it swpPickItem) bool { return selectQueryMatches(q, it.name, it.a11y) }), func(it swpPickItem) { sel[it.name] = true })
		notifyActiveView()
	}
	barK, allOn, noneOn, clrAll, qP := "combo-"+short+"-bar", picked == len(items), picked == 0, func() { clear(sel); notifyActiveView() }, &search.query
	hasSearch := len(items) >= selectSearchThreshold
	panelR := t.Radius.Control
	rowR := design.ConcentricRadius(panelR, in.ControlY)
	actions := func() {
		hShrink(rel.Atomic, func() {
			inlineButton(design.ButtonGhost, tr("common.select_all")).Disabled(allOn).OnClick(selAll)
			inlineButton(design.ButtonGhost, tr("common.clear_selection")).Disabled(noneOn).OnClick(clrAll)
		})
	}
	hdr := func() {
		if !stackHdr {
			swpRow(barK, func() {
				hCenter(rel.Tight, func() {
					svgGlyph(icon, 14, clr.FgSecondary)
					swpTxt(title, t.Type.Caption, s.Bold, clr.FgPrimary, false, swp1LMin0)
					smBadge(cnt, pick(picked > 0, swpSA, swpSN), badgeSoft).Style(s.MinWidth(minW))
				}).Style(swpGrow0)
				emitIf(len(items) > 1, actions)
			}, fillMin0, s.MinHeight(t.Space.Scale.S10), s.Align(s.Center), s.Gap(rel.Tight), s.Padding(in.ControlY, in.NestedX), s.Background(clr.Sunken))
			return
		}
		actRowH := singleLineTextHeight(t.Type.Caption) + in.ControlY*2
		swpCol(barK, func() {
			swpRow("", func() {
				hCenter(rel.Tight, func() {
					svgGlyph(icon, 14, clr.FgSecondary)
					swpTxt(title, t.Type.Caption, s.Bold, clr.FgPrimary, false, swp1LMin0)
				}).Style(swpGrow0)
				smBadge(cnt, pick(picked > 0, swpSA, swpSN), badgeSoft).Style(s.MinWidth(minW), swpNoShr)
			}, fillMin0, s.Align(s.Center), s.Gap(rel.Tight))
			emitIf(anyMulti, func() {
				swpRow("", func() { emitIf(len(items) > 1, actions) }, fillMin0, s.MinHeight(actRowH), s.Align(s.Center), s.Justify(s.End))
			})
		}, fillMin0, s.MinHeight(t.Space.Scale.S10), s.Gap(rel.Atomic), s.Padding(in.NestedY, in.NestedX), s.Background(clr.Sunken))
	}
	searchBar := func() {
		emitIf(hasSearch, func() {
			ph := tr("common.select.search_placeholder")
			swpBox(func() {
				studioTextBox(qP, design.TextBoxOptions{LeadingIcon: remixicon.Search(), Placeholder: ph}).Style(swpWFill).Label(title + " · " + ph)
			}, fillMin0, s.Padding(in.NestedY, in.NestedX))
			cardDivider()
		})
	}
	list := func() {
		swpScrollBox(false, "sweep-combo-scroll-host-"+cardKey, "combo-"+cardKey, clr.Surface, true, []s.Attr{swpWFill, s.Grow(1), s.MinHeight(0), s.Overflow(s.Clip)}, []s.Attr{swpWFill, s.Grow(1), s.MinHeight(0)}, func() {
			ui.Dynamic(func() {
				q, matched := querySig.Get(), 0
				vStack(t.Space.Scale.Zero, func() {
					for _, it := range items {
						if selectQueryMatches(q, it.name, it.a11y) {
							matched++
							on, name, txt := sel[it.name], it.name, ui.Element{}
							w, fg := s.Weight(pick(on, 600, 400)), clr.FgPrimary
							row := ui.CheckboxBase(swpMapSig(sel, name)).Key("combo-"+short+"-"+name).Label(it.a11y).Style(swpWFill, s.Align(s.Center), s.Gap(rel.Tight), s.Padding(in.NestedY, in.NestedY), s.Radius(rowR), s.Background(pick(on, clr.AccentSelection, s.Transparent)), s.Hover(s.Background(pick(on, clr.AccentSelection, clr.SurfaceHover))), s.Pressed(s.Background(clr.SurfacePressed)))
							txF := func() { txt = swpTxt(name, t.Type.Caption, w, fg, false, swpGrow1L).TruncateMiddle() }
							row.Children(swpDo(func() { swpCheckBox(on, 15, 11, t.Radius.XS) }, it.leading, txF, it.trailing))
							tooltipOnParentIfTruncated(row, txt, name, t.Type.Caption, pick(on, 600, 400))
						}
					}
					emitIf(matched == 0, func() { studioSelectNoMatch(q, len(items)) })
				}).Style(s.PaddingTop(in.ControlY), s.PaddingBottom(in.ControlY), s.PaddingStart(in.ControlY), s.PaddingEnd(max(in.ControlY, scrollbarGutter)))
			})
		})
	}
	body := func() {
		swpCol(cardKey+"-body", swpDo(searchBar, list), fillMin0, s.Height(228), s.Overflow(s.Clip), s.Background(clr.Surface))
	}
	bdr := pick(currentPreferences().HighContrast, clr.BorderStrong, clr.BorderSubtle)
	swpCol(cardKey, swpDo(hdr, swpDiv, body), fillMin0, s.Gap(0), s.Radius(panelR), border1(bdr), s.Overflow(s.Clip)).Role(ui.RoleGroup).Label(title)
	return picked
}
func swpRenderAxisSection(kp, title string, leading func(), fam string, values swpValMap, custom swpCustMap, model swpMA, hasModel bool) {
	if fields := core.SweepAxesForFamily(fam); len(fields) > 0 {
		c, compact := ui.Current(), isCompactContent(600)
		t, clr, in, rel := swpTok()
		leading, lblW, chip, ms := pick(leading != nil, leading, func() { svgGlyph(remixicon.SlidersHorizontal, 14, clr.FgSecondary) }), s.Width(currentTheme().Rem(9.2)), swpOptionChipSig, swpMapSig
		tbSt, rowSt := s.Of(s.Radius(t.Radius.Control), s.MinHeight(t.Control.SM), s.Padding(in.ControlY, in.NestedY), s.FontSize(t.Type.Caption), s.Width(240), swpMax100), s.Of(swpGrow0, s.Wrap(true), s.Align(s.Center), s.Gap(rel.Tight))
		swpCol(kp+"sweep-axes-box", func() {
			cardDivider()
			swpSectionHeader(title, leading, nil)
			for idx, f := range fields {
				values[f] = pick(values[f] == nil, map[string]bool{}, values[f])
				vf, axisTitle, lblEl := values[f], sweepAxisLabelFor(f), func() { balancedText(sweepAxisLabelFor(f)).Style(scFont(t.Type.Caption, s.Bold, clr.FgPrimary, false)) }
				optsF := func() {
					swpEach(swpAxisOptionsFor(uiLang(), f, model, hasModel), func(o [2]string) { chip(swpFmt("%s%s-%s-%d", kp, f, o[0], idx), o[1], ms(vf, o[0])) })
					if isNumericSweepAxis(f) {
						curVal, ph := custom[f], trf("sweep.axis.custom_placeholder", "example", sweepCustomPlaceholder(f))
						slot := cmp.Or(pageWindowState(swpWinKey{"custom", kp + string(f)}, func() string { return curVal }), &curVal)
						*slot = curVal
						sig := bindSignal(slot, false, func(val string) { custom[f] = val })
						fix := func() { emitIf(custom[f] == curVal && sig.Peek() != curVal, func() { sig.Set(curVal) }) }
						emitIf(sig.Peek() != curVal, func() { c.Post(fix) })
						design.TextBox(sig, design.TextBoxOptions{Placeholder: ph, OnSubmit: notifyActiveView}).Key(kp + "sweep-custom-" + string(f)).Style(tbSt).Label(axisTitle + " · " + ph)
					}
				}
				axisHint, hasAxisHint := l10nLookupPrefix(design.ContextLocale(), "sweep.axis_hint.", string(f))
				body := swpDo(
					func() { swpElse(compact, lblEl, func() { swpBox(lblEl, lblW, swpNoShr) }) },
					func() {
						vGrow(rel.Atomic, func() {
							swpRow(kp+"sweep-axis-"+string(f), optsF, rowSt).Role(ui.RoleGroup).Label(axisTitle)
							emitIf(hasAxisHint && axisHint != "", func() {
								prettyText(axisHint).Style(s.FontSize(t.Type.ShellDetail), s.TextColor(clr.FgTertiary))
							})
						})
					},
				)
				pick(compact, func() ui.Element { return vStack(rel.Atomic, body) }, func() ui.Element { return hRow(rel.Group, body) })().Style(s.PaddingY(in.NestedY))
			}
		}, fillMin0, s.Gap(0), siblingPositionTransition())
	}
}
func (idx *sweepUniqueIndex) add(key, sweepID string) {
	if key != "" && sweepID != "" && !idx.ambiguous[key] {
		prev, ok := idx.values[key]
		amb := func() { delete(idx.values, key); setMap(&idx.ambiguous, key, true) }
		swpElse(ok && prev != sweepID, amb, func() { setMap(&idx.values, key, sweepID) })
	}
}
func (idx sweepUniqueIndex) get(k string) string {
	return pick(k == "" || idx.ambiguous[k], "", idx.values[k])
}
func (v *viewState) buildSweepRunLookup() sweepRunLookup {
	return v.buildSweepRunLookupForNode(v.activeNodeID())
}
func normalizeReportLookupKey(raw string) string {
	t := swpTrim(raw)
	return pick(t == "" || strings.HasPrefix(t, "remote://"), t, cleanMatchPath(t))
}
func (v *viewState) buildSweepRunLookupForNode(nodeID string) sweepRunLookup {
	targetNode, l, order := swpNodeID(nodeID), sweepRunLookup{partial: v.sweepsPartial || v.sweepsError != nil}, 0
	reg := func(idx *sweepUniqueIndex, dst *map[string]sweepItemDisplay, id string, norm func(string) string, disp sweepItemDisplay, a, b string, extra []string) {
		for i, x := range append([]string{a, b}, extra...) {
			k := norm(x)
			idx.add(k, id)
			emitIf(i < 2 && k != "" && (*dst)[k].order == 0, func() { setMap(dst, k, disp) })
		}
	}
	for _, rec := range v.sweeps {
		for _, it := range pick(rec.ID != "" && swpNodeID(rec.NodeID) == targetNode, rec.Items, nil) {
			order++
			disp := sweepItemDisplay{order, swpTrim(it.Request.Model), swpTrim(it.Request.Engine), cmp.Or(it.Family, rec.Family)}
			reg(&l.byPath, &l.displayByPath, rec.ID, cleanMatchPath, disp, it.RunPath, it.SmokeRunPath, it.PriorRunPaths)
			reg(&l.byRunID, &l.displayByRunID, rec.ID, swpTrim, disp, it.RunID, it.SmokeRunID, it.PriorRunIDs)
			reg(&l.byTaskID, &l.displayByTaskID, rec.ID, swpTrim, disp, it.TaskID, it.SmokeTaskID, it.PriorTaskIDs)
			for _, raw := range [2]string{it.ReportPath, it.SmokeReportPath} {
				k := normalizeReportLookupKey(raw)
				b := filepath.Base(k)
				l.byReportPath.add(k, rec.ID)
				emitIf(k != "" && !strings.HasPrefix(k, "remote://") && b != "" && b != "." && b != "/", func() { l.byReportID.add(b, rec.ID) })
			}
		}
	}
	return l
}
func (l sweepRunLookup) sweepAttributionForRun(r core.RunSummary) (string, bool) {
	id, rid := l.byPath.get(cleanMatchPath(r.Path)), swpTrim(r.RunId)
	amb := id == "" && !l.partial && rid != "" && l.byRunID.ambiguous[rid]
	return cmp.Or(id, pick(!l.partial && !amb, l.byRunID.get(rid), "")), amb
}
func (l sweepRunLookup) sweepIDForRun(r core.RunSummary) string {
	id, _ := l.sweepAttributionForRun(r)
	return id
}
func (l sweepRunLookup) sweepIDForTask(t core.RunTask) string {
	return cmp.Or(l.byPath.get(cleanMatchPath(emptyText(t.RunPath))), pick(!l.partial, l.byRunID.get(swpTrim(emptyText(t.RunId))), ""), l.byTaskID.get(swpTrim(t.TaskId)))
}
func (l sweepRunLookup) sweepIDForReport(rep core.ReportSummary) string {
	n, matched := max(len(rep.RunIds), len(rep.RunPaths), len(rep.RunSummaries)), ""
	if id := pick(n <= 1, cmp.Or(l.byReportPath.get(normalizeReportLookupKey(rep.Path)), pick(!l.partial, l.byReportID.get(swpTrim(rep.ReportId)), "")), ""); id != "" {
		return id
	}
	for i := range n {
		id := cmp.Or(swpIf(i < len(rep.RunPaths), func() string { return l.byPath.get(cleanMatchPath(emptyText(rep.RunPaths[i]))) }), swpIf(!l.partial && i < len(rep.RunIds), func() string { return l.byRunID.get(swpTrim(rep.RunIds[i])) }), swpIf(!l.partial && i < len(rep.RunSummaries), func() string { return l.byRunID.get(swpTrim(rep.RunSummaries[i].RunID)) }))
		if id == "" || (matched != "" && matched != id) {
			return ""
		}
		matched = id
	}
	return matched
}
func (l sweepRunLookup) sweepIDForUnifiedReport(u core.UnifiedReportSummary) string {
	rep := u.ReportSummary
	noP := !swpAny(rep.RunPaths, func(rp *string) bool { return swpTrim(emptyText(rp)) != "" })
	swpSet(&rep.RunPaths, u.IsRemote && len(u.RemoteRunPaths) > 0 && noP, swpSlice(u.RemoteRunPaths, func(p string) *string { return &p }))
	return cmp.Or(l.byReportPath.get(normalizeReportLookupKey(u.ReportRef)), l.sweepIDForReport(rep))
}
func (l sweepRunLookup) enrichTaskForDisplay(t core.RunTask) core.RunTask {
	if swpTrim(t.ModelName) == "" || swpTrim(t.EngineName) == "" {
		var best sweepItemDisplay
		swpEach([]sweepItemDisplay{l.displayByTaskID[swpTrim(t.TaskId)], l.displayByPath[cleanMatchPath(emptyText(t.RunPath))], l.displayByRunID[swpTrim(emptyText(t.RunId))]}, func(c sweepItemDisplay) { swpSet(&best, c.order > 0 && (best.order == 0 || c.order < best.order), c) })
		if best.order > 0 {
			t.ModelName, t.EngineName, t.EngineFamily = cmp.Or(swpTrim(t.ModelName), best.model), cmp.Or(swpTrim(t.EngineName), best.engine), cmp.Or(swpTrim(t.EngineFamily), best.family)
		}
	}
	return t
}
func (v *viewState) enrichTaskForDisplay(t core.RunTask) core.RunTask {
	return pick(swpTrim(t.ModelName) != "" && swpTrim(t.EngineName) != "", func() swpRT { return t }, func() swpRT { return v.buildSweepRunLookup().enrichTaskForDisplay(t) })()
}
func (v *viewState) sweepAttributionForRun(r core.RunSummary) (string, bool) {
	return v.buildSweepRunLookup().sweepAttributionForRun(r)
}
func (v *viewState) openSweepFromHistory(id string, ret bool) {
	emitIf(swpTrim(id) != "", func() { v.historyDetailPath = ""; v.openSweep(id); swpSetRet(v.sweepResultUI(), ret, false, 0, "", 0) })
}
func sweepHistoryBadge(key string, onClick func()) ui.Element {
	t, clr, in, _ := swpTok()
	sc, lbl, sz := design.StateScale(swpSI), tr("sweep.history.badge"), currentTheme().Rem(.86)
	btn := ui.ButtonBase().Key(key).Label(lbl).Style(swpNoShr, s.AlignSelf(s.Center), centerXY, s.Padding(in.ControlY, in.NestedY), s.Radius(t.Radius.Full), s.Background(clr.Surface), s.Hover(s.Background(clr.SurfaceHover)), border1(sc.Border)).Children(func() { swpTxt(lbl, sz, 400, sc.Fg, true, swp1L) })
	emitIf(onClick != nil, func() { btn.OnClick(onClick).OnShortcut(0, ui.KeyEnter, onClick) })
	return btn
}
func (v *viewState) renderHistoryMetadataFooter() {
	root, scanned, t := cmp.Or(swpTrim(emptyText(v.history.ResultsRoot)), swpTrim(emptyText(v.settings.Effective.ResultsRoot))), swpTrim(formatTimestamp(v.history.ScannedAt)), design.TokensOf()
	rD, sD := swpIf(root != "", func() string { return trf("dashboard.history.results_root", "path", root) }), swpIf(scanned != "", func() string { return trf("dashboard.history.meta_scanned", "time", scanned) })
	rF := swpFn(root != "", func() {
		el := tertiaryCaption(rD).Style(swp1LMin0, s.MaxWidth(460)).TruncateMiddle().Selectable()
		design.TooltipIfTruncated(el, rD, root, t.Type.Caption, false)
	})
	hWrap(t.Space.Rel.Tight, swpDo(rF, swpFn(root != "" && scanned != "", func() { tertiaryCaption("·").Style(swpFix1L) }), swpFn(scanned != "", func() { mutedNum(sD).Style(swp1L) }))).Style(s.MinHeight(captionLineHeight()), sizeHeightTransition())
}
func (v *viewState) swpRecentRow(key, badgeKey, sweepID string, sel bool, title, sub string, leading func(float32), trailing, onOpen func()) {
	opened := false
	onB := v.withNotify(func() { opened = true; v.openSweepFromHistory(sweepID, false) })
	badge, click := swpFn(sweepID != "", func() { sweepHistoryBadge(badgeKey, onB) }), func() { emitIf(!opened && v.openedSweepID() == "", v.withNotify(onOpen)) }
	o := listRowOptions{Selected: sel, Title: title, Subtitle: sub, MiddleTruncate: true, Trailing: swpDo(badge, trailing), OnClick: click}
	compactListRowCard(key, func(r float32) listRowOptions { o.Leading = func() { leading(r) }; return o }, nil)
}
func (v *viewState) renderRecentHistoryRunRowWithLookup(r core.RunSummary, lookup sweepRunLookup) {
	loc, mdl, started := uiLang(), historyModel(r), historyStarted(r)
	b1, b2 := swpBadgeSpec{v.canResumeHistoryRun(r), tr("dashboard.history.badge_resumable"), swpSW, badgeSoft}, swpBadgeSpec{true, stateLabelFor(loc, r.Status), historyStatusKind(r.Status), badgeSoft}
	v.swpRecentRow("bench-recent-run-"+r.Path, "bench-recent-sweep-"+r.Path, lookup.sweepIDForRun(r), v.historyDetailPath != "" && v.historyDetailPath == r.Path, joinNonEmptyParts(mdl, swpTrim(emptyText(r.Bundle))), runScore(r)+pick(started != "—", " · "+started, ""), func(rad float32) { modelIconBox(v.modelIconHint(mdl), 32, rad) }, func() { swpBadges(b1, b2) }, func() { v.openHistoryRunDetail(r.Path) })
}
func (v *viewState) renderRecentReportRowWithLookup(rep core.ReportSummary, lookup sweepRunLookup) {
	c, rL := design.TokensOf().Color, tr("common.report")
	trF := swpDo(swpFn(!rep.Unreadable, func() { exclusivityBadge(v.reportExclusivity(rep.ReportId)) }), func() { smBadge(rL, swpSS, badgeSoft) })
	icF := func(rad float32) { swpIconBox(remixicon.FileText, 32, 16, rad, c.Sunken, c.FgSecondary) }
	v.swpRecentRow("bench-recent-rep-"+rep.ReportId, "bench-recent-rep-sweep-"+rep.ReportId, lookup.sweepIDForReport(rep), false, reportHeadingFor(rep), reportSubheadingFor(rep), icF, trF, func() { v.openReport(rep.ReportId) })
}
func (v *viewState) renderSweepListRow(rec core.SweepRecord) { v.swpListRowWithTask(rec, nil) }
func (v *viewState) sweepRecordEngineInfo(rec core.SweepRecord) (string, bool) {
	return cmp.Or(swpTrim(rec.Base.Engine), swpIf(rec.IsCombo() && len(rec.Combo.Engines) == 1, func() string { return swpTrim(rec.Combo.Engines[0]) })), rec.IsCombo() && len(rec.Combo.Engines) > 1
}
func (v *viewState) renderSweepRecordIcon(rec core.SweepRecord, sz, icoSz, rad float32) {
	single, multi := v.sweepRecordEngineInfo(rec)
	fg := design.TokensOf().Color.FgPrimary
	eF, iF := func() { engineIconBox(v.engineIconHint(cmp.Or(single, rec.Family)), sz, rad) }, func() { swpIconBox(remixicon.SlidersHorizontal, sz, icoSz, rad, brandIconTileBg(), fg) }
	swpElse(!multi, eF, iF)
}
func sweepStageLabel(stage string) string {
	switch strings.TrimSpace(stage) {
	case core.SweepStageStartingService:
		return tr("sweep.stage.starting_service")
	case core.SweepStageWaitingReady:
		return tr("sweep.stage.waiting_ready")
	case core.SweepStageSmoke:
		return tr("sweep.stage.smoke")
	case core.SweepStageBenchmark:
		return tr("sweep.stage.benchmark")
	case core.SweepStageReporting:
		return tr("sweep.stage.reporting")
	default:
		return ""
	}
}

func sweepItemLiveProgressFor(it swpIt, lp core.SweepLiveProgress) *core.SweepItemLiveProgress {
	if it.LiveProgress != nil {
		return it.LiveProgress
	}
	if lp.ActiveItem != nil && lp.ActiveItem.ItemIndex == it.Index {
		return lp.ActiveItem
	}
	return nil
}

func (v *viewState) sweepLiveProgressFor(rec swpRec, liveTask *swpRT) core.SweepLiveProgress {
	var lp core.SweepLiveProgress
	if v != nil && v.service != nil {
		lp = v.service.SweepProgressForRecord(rec)
	} else {
		var detail *core.RunTaskDetail
		if liveTask != nil {
			detail = &core.RunTaskDetail{Task: *liveTask, Progress: v.activeTaskProgress(*liveTask)}
		}
		lp = core.BuildSweepLiveProgress(rec, detail, time.Now())
	}
	// Preserve explicitly populated item LiveProgress (including headless snapshots).
	if lp.ActiveItem == nil || (lp.ActiveItem.TotalCases == nil && lp.ActiveItem.EstimatedRemainingMS == nil) {
		for _, it := range rec.Items {
			if it.Status == core.SweepItemRunning && it.LiveProgress != nil {
				cp := *it.LiveProgress
				lp.ActiveItem = &cp
				if cp.TotalCases != nil && *cp.TotalCases > 0 && lp.TotalItems > 0 {
					frac := max(0.0, min(1.0, float64(cp.CompletedCases)/float64(*cp.TotalCases)))
					lp.OverallFraction = max(0.0, min(1.0, (float64(lp.FinishedItems)+frac)/float64(lp.TotalItems)))
				}
				if lp.EstimatedRemainingMS == nil && cp.EstimatedRemainingMS != nil {
					rem := *cp.EstimatedRemainingMS
					lp.EstimatedRemainingMS = &rem
				}
				break
			}
		}
	}
	return lp
}

func (v *viewState) swpListRowWithTask(rec swpRec, liveTask *swpRT) {
	c, loc := safeCurrentContext(), uiLang()
	_, _, in, rel := swpTok()
	done, failed, excluded, skipped, _ := sweepProgressCounts(rec)
	total, finished, title := len(rec.Items), done+failed+excluded+skipped, sweepRecordTitleFor(rec)
	liveProg := v.sweepLiveProgressFor(rec, liveTask)
	single, multi := v.sweepRecordEngineInfo(rec)
	etaSuffix := pick(rec.State == core.SweepStateRunning && liveProg.EstimatedRemainingMS != nil, " · "+trf("sweep.live.eta", "duration", formatCompactDurationMS(swpPtr(liveProg.EstimatedRemainingMS))), "")
	sub, subSig := trf("sweep.list.subtitle", "done", done, "total", total, "elapsed", swpElapsedTextFor(loc, rec, func() time.Time { return pick(!v.currentClock().IsZero(), v.currentClock(), time.Now()) }))+etaSuffix, (*ui.Signal[string])(nil)
	if rec.State == core.SweepStateRunning {
		subSig, _ = liveElapsedSignal(c, rec.CreatedAt, func(d time.Duration) string {
			return l10n.Tf(loc, "sweep.list.subtitle", "done", done, "total", total, "elapsed", formatDurationFor(loc, d)) + etaSuffix
		}, nil)
		swpSet(&sub, subSig != nil, swpMap(subSig, (*ui.Signal[string]).Peek))
	}
	tabL, stL, stK, stW, cL, cDis, bSz := tr("sweep.tab"), sweepStateLabelFor(rec.State), sweepStateKind(rec.State), s.MinWidth(sweepStateBadgeMinWidth()), tr("sweep.action.continue"), v.busy || v.activeSweepID() != "", squareIconButtonSize()
	onCont, onOpen := v.withNotify(func() { v.continueSweep(rec.ID, false) }), v.withNotify(func() { v.openSweep(rec.ID) })
	isRun := rec.State == core.SweepStateRunning
	t1, t2, t3 := swpFn(!multi && single != "", func() { computeBackendBadge(v.engineComputeBackendByName(single)) }), func() { smBadge(tabL, swpSN, badgeOutline) }, func() { inlineBadge(stL, stK, badgeOptions{Size: design.SizeSM, Style: pick(isRun, badgeDot, badgeSoft), Live: isRun}).Style(stW) }
	t4 := pick(rec.State == core.SweepStateInterrupted && !v.sweepContinueBlocked(rec), func() { outlineIconButton(remixicon.Play, cL).Disabled(cDis).OnClick(onCont) }, func() { ui.Box().Style(s.Width(bSz), s.Height(bSz), swpNoShr) })
	baseO := listRowOptions{Title: title, Subtitle: sub, SubtitleSignal: subSig, MiddleTruncate: true, Trailing: swpDo(t1, t2, t3, t4), OnClick: onOpen}
	frac := pick(liveProg.OverallFraction > 0, liveProg.OverallFraction, pick(total > 0, float64(finished)/float64(max(1, total)), 0.0))
	pF := func() { progressBar(frac, title).Style(s.Height(4)) }
	pBar := swpFn(total > 0, func() { swpBox(pF, swpWFill, s.PaddingX(in.NestedX), s.PaddingBottom(in.ControlY)) })
	compactListRowCard("bench-sweep-"+rec.ID, func(rad float32) listRowOptions {
		baseO.Leading = func() { v.renderSweepRecordIcon(rec, 32, 16, rad) }
		return baseO
	}, func(r float32) {
		swpRev("bench-sweep-live-"+rec.ID, rec.State == core.SweepStateRunning, swpDo(pBar, func() { v.swpActiveTrialStrip(rec, liveTask, design.ConcentricRadius(r, rel.Atomic)) }))
	})
}
func (v *viewState) swpActiveTrialStrip(rec swpRec, liveTask *swpRT, rad float32) {
	t, clr, in, rel := swpTok()
	liveProg := v.sweepLiveProgressFor(rec, liveTask)
	tid := swpMap(liveTask, func(tk *swpRT) string { return swpTrim(tk.TaskId) })
	idx := swpIdx(rec.Items, func(it swpIt) bool { return tid != "" && (swpTrim(it.TaskID) == tid || swpTrim(it.SmokeTaskID) == tid) })
	swpSet(&idx, idx < 0, swpIdx(rec.Items, func(it swpIt) bool { return it.Status == core.SweepItemRunning }))
	var eff swpRT
	sub, progV, backend, excl, stLbl, stKind, subSig := tr("common.task.prep.starting_engine"), -1.0, "", "", "", swpSA, (*ui.Signal[string])(nil)
	if liveTask != nil {
		eff = v.effectiveLiveTask(v.enrichTaskForDisplay(*liveTask))
		subSig, sub = v.benchmarkLiveProgressSignal(eff)
		if p := v.activeTaskProgress(eff); p != nil && p.Total != nil && *p.Total > 0 && (p.Done > 0 || p.CurrentCaseId != nil) {
			progV = progressValue(p.Done, p.Total)
		}
		backend, excl, stLbl, stKind = eff.Backend, eff.Exclusivity, taskLabelFor(uiLang(), eff), runTaskStateKind(eff)
	}
	it := swpIf(idx >= 0, func() swpIt { return rec.Items[idx] })
	itemLP := swpIf(idx >= 0, func() *core.SweepItemLiveProgress { return sweepItemLiveProgressFor(it, liveProg) })
	if itemLP != nil {
		stageLbl := sweepStageLabel(itemLP.Stage)
		if itemLP.TotalCases != nil && *itemLP.TotalCases > 0 {
			progV = max(0.0, min(1.0, float64(itemLP.CompletedCases)/float64(*itemLP.TotalCases)))
			if stageLbl != "" {
				stLbl = trf("sweep.live.stage_cases", "stage", stageLbl, "done", itemLP.CompletedCases, "total", *itemLP.TotalCases)
			}
		} else if stageLbl != "" && stLbl == "" {
			stLbl = stageLbl
		}
		if subSig == nil {
			var parts []string
			if stageLbl != "" && (itemLP.TotalCases == nil || *itemLP.TotalCases <= 0) {
				parts = append(parts, stageLbl)
			}
			if itemLP.TotalCases != nil && *itemLP.TotalCases > 0 {
				parts = append(parts, trf("sweep.live.stage_cases", "stage", cmp.Or(stageLbl, tr("sweep.stage.benchmark")), "done", itemLP.CompletedCases, "total", *itemLP.TotalCases))
			}
			if itemLP.ElapsedMS > 0 {
				parts = append(parts, trf("sweep.live.elapsed", "duration", formatCompactDurationMS(itemLP.ElapsedMS)))
			}
			if itemLP.EstimatedRemainingMS != nil {
				parts = append(parts, trf("sweep.live.eta", "duration", formatCompactDurationMS(*itemLP.EstimatedRemainingMS)))
			}
			if len(parts) > 0 {
				sub = strings.Join(parts, " · ")
			}
		}
	}
	pSum := swpIf(idx >= 0 && len(it.Values) > 0, func() string { return sweepItemParamSummary(rec, it) })
	mdl, eng, fam := cmp.Or(swpTrim(eff.ModelName), pick(idx >= 0, swpTrim(it.Request.Model), pick(!rec.IsCombo(), swpTrim(rec.Base.Model), ""))), cmp.Or(swpTrim(eff.EngineName), pick(idx >= 0, swpTrim(it.Request.Engine), pick(!rec.IsCombo(), swpTrim(rec.Base.Engine), ""))), cmp.Or(swpTrim(eff.EngineFamily), it.Family, rec.Family)
	heading := trf("sweep.list.current_trial", "item", cmp.Or(joinNonEmptyParts(mdl, pick(rec.IsCombo() || mdl == "", eng, ""), pSum), emptyText(eff.Bundle), rec.Bundle, core.SweepBundle))
	emitIf(backend == "" && eng != "" && !v.remoteView(), func() { backend = v.engineComputeBackendByName(eng) })
	cardDivider()
	swpBox(func() {
		selF, opF := func() { v.selectTask(liveTask.TaskId) }, func() { v.openSweep(rec.ID) }
		strip := cardInsetWell(ui.Column().Key("bench-sweep-trial-"+rec.ID).Style(fillMin0, s.Gap(rel.Atomic), s.Padding(in.NestedY, in.NestedX))).Style(s.Radius(rad), s.Hover(s.Background(clr.SurfaceHover))).Label(heading).Role(ui.RoleButton).Focusable().OnClick(v.withNotify(func() { swpElse(liveTask != nil, selF, opF) }))
		var headEl, subEl ui.Element
		mw, stW, bH, iR, posT, capSz, fgP := s.MinWidth(pick(compactForWidth(containerWidth(strip, 0), 560), float32(180), float32(140))), s.MinWidth(taskStatusBadgeMinWidth()), s.MinHeight(badgeRowMinHeight()), design.ConcentricRadius(rad, rel.Atomic), siblingPositionTransition(), t.Type.Caption, clr.FgPrimary
		sub1, sub2 := swpFn(subSig != nil, func() { subEl = captionNumSignal(subSig).Style(swp1LMin0) }), swpFn(subSig == nil && sub != "", func() { subEl = captionNum(sub).Style(swp1LMin0) })
		h1, h2 := func() { headEl = swpTxt(heading, capSz, s.Bold, fgP, true, swp1LMin0).TruncateMiddle() }, func() { swpBox(swpDo(sub1, sub2), swpWFill, s.MinHeight(captionLineHeight())) }
		headCol, stSt := func() { swpCol("", swpDo(h1, h2), s.Grow(1), mw, s.Gap(rel.Atomic)) }, s.Of(stW, bH, swpNoShr, s.Align(s.End), s.Justify(s.Center), posT)
		trialLive := rec.State == core.SweepStateRunning && liveTask != nil && !terminal(eff.State) && !eff.Queued && eff.State != "queued"
		beF, stF := func() { computeBackendBadge(backend) }, swpFn(stLbl != "", func() { inlineBadge(stLbl, stKind, badgeOptions{Size: design.SizeSM, Style: pick(trialLive, badgeDot, badgeSoft), Live: trialLive}).Style(stW) })
		bIn := swpDo(swpFn(core.ComputeBackendLabel(backend) != "", func() { swpKBox("sweep-trial-backend-"+rec.ID, beF, swpNoShr, posT) }), func() { collapseExclusivityBadge("sweep-trial-excl-"+rec.ID, excl) }, func() { swpKBox("sweep-trial-status-"+rec.ID, stF, stSt) })
		wIn := swpDo(headCol, func() { hWrapCenter(rel.Atomic, bIn).Style(swpMax100) })
		icF, wrF := func() { engineIconBox(v.engineIconHint(cmp.Or(eng, fam)), 24, iR) }, func() { hWrapCenter(rel.Tight, wIn).Style(swpGrow0) }
		strip.Children(swpDo(func() { hCenter(rel.Tight, swpDo(icF, wrF)).Style(fillMin0) }, func() { progressBar(progV, heading).Style(s.Height(4)) }))
		var tips []string
		appendTruncatedTip(&tips, headEl, heading, capSz, 700)
		emitIf(sub != "", func() { appendTruncatedTip(&tips, subEl, sub, capSz, 400) })
		swpTip(strip, strings.Join(tips, "\n"))
	}, swpWFill, s.Padding(in.ControlY, in.NestedX))
}
func (v *viewState) renderRunningSweeps(items *design.StaggerList, tasks []core.RunTask, lookup sweepRunLookup) (bool, map[string]bool) {
	activeID, found, listed, absorbed, liveBy := v.activeSweepID(), false, false, map[string]bool{}, map[string]*swpRT{}
	for i := range tasks {
		if tk := tasks[i]; !terminal(tk.State) && !tk.Queued && tk.State != "queued" {
			sid := lookup.sweepIDForTask(tk)
			emitIf(sid != "" && liveBy[sid] == nil, func() { liveBy[sid] = &tk })
		}
	}
	for _, rec := range v.sweeps {
		if rec.State == core.SweepStateRunning && v.sweepOnActiveNode(rec) {
			live := liveBy[rec.ID]
			found, listed = true, listed || rec.ID == activeID
			emitIf(live != nil, func() { absorbed[live.TaskId] = true })
			items.Item("sweep-"+rec.ID, func() { v.swpListRowWithTask(rec, live) })
		}
	}
	if activeID != "" && !listed && !v.remoteView() {
		found = true
		pL, cL, dis, onC := tr("sweep.state.preparing"), tr("sweep.action.cancel"), v.sweepResultUI().cancellingID == activeID, v.withNotify(func() { v.cancelSweep(activeID) })
		b1, b2 := func() { inlineBadge(pL, swpSA, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true}) }, func() { outlineIconButton(remixicon.Square, cL).Disabled(dis).OnClick(onC) }
		o := listRowOptions{Title: tr("sweep.tab"), Subtitle: pL, Trailing: func() { hCenter(design.TokensOf().Space.Rel.Atomic, swpDo(b1, b2)) }}
		opt := func(rad float32) listRowOptions {
			o.Leading = func() { engineIconBox(v.engineIconHint(v.engine), 32, rad) }
			return o
		}
		items.Item("sweep-prep-"+activeID, func() { compactListRowCard("bench-sweep-prep-"+activeID, opt, nil) })
	}
	return found, absorbed
}
func sweepNeedsQualityBackfill(rec core.SweepRecord) bool {
	return swpAny(rec.Items, func(it swpIt) bool {
		return it.Metrics != nil && it.Metrics.QualityComplete == nil && swpTrim(it.ReportPath) != ""
	})
}
func preserveSweepQualityBackfill(next *core.SweepRecord, prev core.SweepRecord) {
	if next != nil && next.ID == prev.ID && len(next.Items) == len(prev.Items) {
		for i := range next.Items {
			cur, old := &next.Items[i], prev.Items[i]
			if cur.Metrics != nil && cur.Metrics.QualityComplete == nil && old.Metrics != nil && old.Metrics.QualityComplete != nil && cur.RunID == old.RunID && cur.ReportPath == old.ReportPath {
				v := *old.Metrics.QualityComplete
				cur.Metrics.QualityComplete, cur.Metrics.Rate = &v, pick(!v, nil, pick(cur.Metrics.Rate == nil && old.Metrics.Rate != nil, swpMap(old.Metrics.Rate, func(r *float64) *float64 { cp := *r; return &cp }), cur.Metrics.Rate))
			}
		}
	}
}
func sweepProgressCounts(r core.SweepRecord) (int, int, int, int, int) {
	d, f, b, e, k, a := sweepDetailedCounts(r)
	return d, f, e, k + b, a
}
func sweepDetailedCounts(rec core.SweepRecord) (done, failed, blocked, excluded, skipped, active int) {
	c := map[string]*int{core.SweepItemDone: &done, core.SweepItemFailed: &failed, core.SweepItemSmokeBlocked: &blocked, core.SweepItemExcluded: &excluded, core.SweepItemSkipped: &skipped}
	swpEach(rec.Items, func(it swpIt) { *cmp.Or(c[it.Status], &active)++ })
	return
}
func sweepElapsedText(rec core.SweepRecord, nowFn func() time.Time) string {
	return swpElapsedTextFor(l10n.CurrentLocale(), rec, nowFn)
}
func swpElapsedTextFor(loc string, rec swpRec, nowFn func() time.Time) string {
	start, end := swpTime(rec.CreatedAt), swpIf(rec.State == core.SweepStateRunning, nowFn)
	if !start.IsZero() && rec.State != core.SweepStateRunning {
		end = swpTime(rec.UpdatedAt)
		swpEach(rec.Items, func(it swpIt) { ts := swpTime(it.FinishedAt); swpSet(&end, ts.After(end), ts) })
	}
	return pick(!start.IsZero() && !end.IsZero() && !end.Before(start), formatDurationFor(loc, end.Sub(start)), "—")
}
func formatSweepPassRate(m *core.ReportCompareMetrics) string {
	_, comp, prim, cnt, _ := swpPassParts(m)
	return pick(comp, prim+" ("+cnt+")", prim)
}
func formatSweepSpeed(m *core.ReportCompareMetrics, metric string) string {
	return cmp.Or(swpMap(core.SweepSpeedTPS(m, metric), func(v *float64) string { return reportDecimal(*v) + " tok/s" }), "—")
}
func sweepSpeedTitleFor(metric string) string {
	return tr(pick(metric == core.SweepSpeedDecode, "common.metric.decode_speed", "common.metric.output_throughput"))
}
func formatSweepPeakMemory(m *core.ReportCompareMetrics) string {
	return cmp.Or(swpIf(m != nil && m.PeakMemoryBytes != nil, func() string { return swpFmt("%.2f GiB", *m.PeakMemoryBytes/(1<<30)) }), "—")
}
