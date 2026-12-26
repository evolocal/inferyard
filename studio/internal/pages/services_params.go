package pages

import (
	"cmp"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/preparation"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	serviceParamsModeNew, serviceParamsModePreset, serviceParamsModeRunning                                  = "new", "preset", "running"
	serviceParamsTierBalanced, serviceParamsTierMemory, serviceParamsTierThroughput, serviceParamsTierCustom = core.RunParamsTierBalanced, core.RunParamsTierMemory, core.RunParamsTierThroughput, core.RunParamsTierCustom
	previewAutoPortSentinel, previewModelSentinel, previewStrataConfigSentinel                               = "\x00placeholder:auto-port\x00", "\x00placeholder:model\x00", "\x00placeholder:strata-serve-config.json\x00"
)

type (
	selectOpt                = design.NativeSelectOption[string]
	serviceParamsDrawerState struct {
		open, savingNamedPreset, lanAccess, flashAttn, omlxNoCache, formal                                           bool
		mode, serviceID, model, engine, lastLookupKey, tier, presetChoice, namedPresetDraft                          string
		portText, contextPreset, customContext, gpuOffloadMode, gpuLayersText, threadsText, extraArgsText, saveError string
		kvCacheType, parallelSlots, vllmMemUtil, vllmTP, vllmKVDtype, vllmMaxSeqs, mlxMaxTokens                      string
		omlxMaxConc, omlxMemGuard, omlxHotCache, omlxSSDCache                                                        string
		splashKVFormat, splashStateFormat, splashWeights, splashActivations, splashVerifyRows                        string
		splashMaxConc, splashMaxMemory                                                                               string
		splashDisableANE, splashLanguageOnly                                                                         bool
		strataTuning                                                                                                 *tuning.StrataTuneOverlay
	}
	previewTokenArgs struct {
		modelArg, servedName, ctxVal, host, portStr string
		modelAsset                                  core.ModelAsset
		engAsset                                    core.EngineAsset
		hasModel, hasEng                            bool
		req                                         core.StandaloneStartRequest
	}
	svcTF struct {
		f, l, d, fl, o string
		s              *string
		b              *bool
	}
)

var (
	engineFamilySubstrings, engineFamilyFormatKeys, engineFamilyPriority = [][2]string{{"vllm", "vllm"}, {"omlx", "omlx"}, {"mlx", "mlx-lm"}, {"splash", "splash"}, {"polystrata", "polystrata"}, {"strata", "strata"}, {"ninfer", "ninfer"}}, map[string]string{"mlx-lm": "services.params.format.mlx", "omlx": "services.params.format.mlx", "splash": "services.params.format.splash", "vllm": "services.params.format.hf", "polystrata": "services.params.format.polystrata", "strata": "services.params.format.strata", "ninfer": "services.params.format.ninfer"}, map[string]int{"": 1, "llama-cpp": 1, "mlx-lm": 2, "omlx": 2, "splash": 2, "vllm": 3, "ninfer": 4, "polystrata": 5, "strata": 6}
	gpuOffloadToLayers, gpuLayersToOffload                               = map[string]string{"default": "", "all": "-1", "cpu": "0"}, map[string]string{"": "default", "-1": "all", "0": "cpu"}
	previewPlaceholders, cmdMetaEscaper                                  = map[string]string{previewAutoPortSentinel: "<auto-port>", previewModelSentinel: "<model>", previewStrataConfigSentinel: "<strata-serve-config.json>"}, strings.NewReplacer("&", "^&", "|", "^|", "<", "^<", ">", "^>", "(", "^(", ")", "^)", "^", "^^", "%", "^%", "!", "^!", `"`, `^"`)
	reWinQuote, rePosixSafe, reArgChunk                                  = regexp.MustCompile(`(\\*)"|(\\+)$`), regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`), regexp.MustCompile(`'[^']*'|"([^"\\]|\\+[^"\\]|(?:\\\\)*\\")*(?:\\\\)*"|[^ \t\n\r'"]+|[ \t\n\r]+`)
)

func formatOptInt(v *int) string                     { return pick(v != nil, strconv.Itoa(derefOr(v)), "") }
func formatShellCommand(a []string, win bool) string { return formatCommand(a, pick(win, 1, 0), false) }
func hasSelectOption(o []selectOpt, v string) bool {
	return slices.ContainsFunc(o, func(x selectOpt) bool { return x.Value == v })
}
func (s *viewState) isStandaloneEngineUsable(e core.EngineAsset) bool {
	return s.remoteView() || s.eligibility(e.Name).State == core.EngineCheckEligible
}
func (s *viewState) lookupServicePresets(m, e string) []core.ServicePreset {
	return keepWhere(s.activeRecentServices(), func(p svcSP) bool { return p.Model == m && p.Engine == e })
}
func svcOpt(v, l string) selectOpt { return selectOpt{Value: v, Label: l} }
func (s *viewState) svcEngOpts() []selectOpt {
	return svcFilterMap(orderEnginesWithinTracks(s.activeRegistry().Engines), func(e svcEA) (selectOpt, bool) { return svcOpt(e.Name, e.Name), s.isStandaloneEngineUsable(e) })
}
func (s *viewState) clampTierContext(m core.ModelAsset, hm bool, t int64) int64 {
	return defaultServiceContextSize(pick(hm && derefOr(m.ContextLength) > 0 && t > derefOr(m.ContextLength), derefOr(m.ContextLength), t))
}
func svcRunParams(st *serviceParamsDrawerState, ex []string) core.RunParams {
	return core.RunParams{
		FlashAttn: pick(st.flashAttn, "on", ""), KVCacheType: st.kvCacheType, ParallelSlots: st.parallelSlots,
		GPUMemoryUtil: st.vllmMemUtil, TensorParallel: st.vllmTP, KVCacheDtype: st.vllmKVDtype, MaxNumSeqs: st.vllmMaxSeqs,
		MaxTokens: st.mlxMaxTokens, OMLXMaxConc: st.omlxMaxConc, OMLXMemGuard: st.omlxMemGuard, OMLXHotCache: st.omlxHotCache,
		OMLXSSDCache: st.omlxSSDCache, OMLXNoCache: pick(st.omlxNoCache, "on", ""),
		SplashKVFormat: st.splashKVFormat, SplashStateFormat: st.splashStateFormat, SplashWeights: st.splashWeights,
		SplashActivations: st.splashActivations, SplashVerifyRows: st.splashVerifyRows, SplashMaxConc: st.splashMaxConc,
		SplashMaxMemory: st.splashMaxMemory, SplashDisableANE: pick(st.splashDisableANE, "on", ""),
		SplashLanguageOnly: pick(st.splashLanguageOnly, "on", ""), ExtraArgs: ex,
	}
}
func svcSetTun(st *serviceParamsDrawerState, p core.RunParams) {
	st.flashAttn, st.kvCacheType, st.parallelSlots, st.vllmMemUtil, st.vllmTP, st.vllmKVDtype, st.vllmMaxSeqs, st.mlxMaxTokens, st.omlxMaxConc, st.omlxMemGuard, st.omlxHotCache, st.omlxSSDCache, st.omlxNoCache = p.FlashAttn == "on", p.KVCacheType, p.ParallelSlots, p.GPUMemoryUtil, p.TensorParallel, p.KVCacheDtype, p.MaxNumSeqs, p.MaxTokens, p.OMLXMaxConc, p.OMLXMemGuard, p.OMLXHotCache, p.OMLXSSDCache, p.OMLXNoCache == "on"
	st.splashKVFormat, st.splashStateFormat, st.splashWeights, st.splashActivations, st.splashVerifyRows, st.splashMaxConc, st.splashMaxMemory, st.splashDisableANE, st.splashLanguageOnly = p.SplashKVFormat, p.SplashStateFormat, p.SplashWeights, p.SplashActivations, p.SplashVerifyRows, p.SplashMaxConc, p.SplashMaxMemory, p.SplashDisableANE == "on", p.SplashLanguageOnly == "on"
}
func (s *viewState) svcCompatModels(en string) []svcMA {
	eng, ok := s.findEngineAsset(en)
	return keepWhere(s.activeRegistry().Models, func(m svcMA) bool { return m.Available && (!ok || s.compatibleStandaloneEngine(m, eng)) })
}
func svcFormalMLX(fam string, f bool, ex []string) (bool, []string) {
	ok := f && engineSupportsFormalMode(fam)
	return ok, pick(ok, func() []string { return preparation.StripFormalMLXStandaloneArgs(ex) }, func() []string { return ex })()
}
func (s *viewState) serviceParamsEngineFamily(en string) string {
	t := trim(en)
	eng, ok := s.findEngineAsset(t)
	m, mk := findOne(engineFamilySubstrings, func(m [2]string) bool { return t != "" && strings.Contains(strings.ToLower(t), m[0]) })
	return pick(ok, cmp.Or(trim(eng.Family), "llama-cpp"), pick(mk, m[1], "llama-cpp"))
}
func (s *viewState) svcDefEngChoice(opts []selectOpt) string {
	best, rank := "", 999
	for _, o := range opts {
		r := pick(o.Value == s.engine, 0, cmp.Or(engineFamilyPriority[trim(s.serviceParamsEngineFamily(o.Value))], 7))
		callIf(r < rank && len(s.svcCompatModels(o.Value)) > 0, func() { best, rank = o.Value, r })
	}
	return cmp.Or(best, pick(s.engine != "" && hasSelectOption(opts, s.engine), s.engine, orDefault(opts, nil).Value))
}
func (s *viewState) defaultServiceEngineForModel(mn string) string {
	if m, ok := s.findModelAsset(mn); ok {
		return s.selectedModelEngine(m, s.standaloneEngineOptions(m))
	}
	return orDefault(orderEnginesWithinTracks(s.activeRegistry().Engines), func(e svcEA) bool { return s.engine != "" && e.Name == s.engine }).Name
}
func (s *viewState) openServiceParamsDrawerForNew() {
	callIf(!s.remoteView(), s.verifyTaskEngines)
	s.refreshDrawerMemorySnapshot()
	prefModel, prefEng := s.model, s.engine
	if m, eng, ok := s.latestCompletedLaunchableModel(); ok {
		prefModel, prefEng = m.Name, eng.Name
	}
	if sel := s.selectDefaultRunnableModel(prefModel, prefEng, 0); sel.Found {
		s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: sel.Engine.Name, model: sel.Model.Name}
		s.applyPresetForSelection(sel.Model.Name, sel.Engine.Name)
		return
	}
	eng := s.svcDefEngChoice(s.svcEngOpts())
	model := orDefault(pick(eng != "", s.svcCompatModels(eng), keepWhere(s.activeRegistry().Models, func(m svcMA) bool { return m.Available })), func(m svcMA) bool { return m.Name == s.model }).Name
	s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: cmp.Or(eng, s.defaultServiceEngineForModel(model)), model: model}
	s.applyPresetForSelection(model, s.serviceParams.engine)
}
func (s *viewState) openServiceParamsDrawerForPreset(p core.ServicePreset) {
	s.refreshDrawerMemorySnapshot()
	s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModePreset, model: p.Model, engine: p.Engine, presetChoice: p.PresetName, lastLookupKey: p.Engine + "\x00" + p.Model}
	s.svcPopulatePreset(p)
}
func (s *viewState) openServiceParamsDrawerForService(st core.EngineState) {
	m, ok := s.headerStandaloneModel()
	mn := cmp.Or(trim(st.ModelName), pick(ok, m.Name, displayName(st.Model)))
	en, rp, pn := cmp.Or(trim(st.EngineName), s.defaultServiceEngineForModel(mn)), st.RequestedPort, trim(st.PresetName)
	ps := s.lookupServicePresets(mn, en)
	setIf(&rp, rp == 0 && st.Origin != core.EngineOriginStandalone && len(ps) > 0, orDefault(ps, func(p svcSP) bool { return trim(p.PresetName) == "" }).Port)
	p, hit := findOne(ps, func(p svcSP) bool { return pn == "" && presetMatchesServiceState(p, st, rp) })
	s.openServiceParamsDrawerForPreset(svcSP{PresetName: pick(hit, p.PresetName, pn), Model: mn, Engine: en, Port: rp, LANAccess: st.LANAccess, ContextSize: defaultServiceContextSize(st.ContextSize), GPULayers: cloneIntPtrUI(st.GPULayers), Threads: cloneIntPtrUI(st.Threads), ExtraArgs: append([]string(nil), st.ExtraArgs...), Formal: engineSupportsFormalMode(st.Family) && preparation.IsFormalMLXArgv(st.Command), StrataTuning: cloneStrataOverlayUI(st.StrataTuning)})
	s.serviceParams.mode, s.serviceParams.serviceID = serviceParamsModeRunning, st.ServiceID
}
func (s *viewState) applyPresetForSelection(m, e string) {
	ma, ok := s.findModelAsset(m)
	ps := s.lookupServicePresets(m, e)
	p := pick(len(ps) > 0, orDefault(ps, func(x svcSP) bool { return trim(x.PresetName) == "" }), svcSP{Model: m, Engine: e, ContextSize: pick(ok, s.recommendedStandaloneContext(ma), int64(8192))})
	s.serviceParams.lastLookupKey, s.serviceParams.savingNamedPreset, s.serviceParams.namedPresetDraft, s.serviceParams.presetChoice = e+"\x00"+m, false, "", p.PresetName
	s.svcPopulatePreset(p)
}
func (s *viewState) svcSetCtx(m svcMA, hm bool, v int64) {
	s.serviceParams.customContext = strconv.FormatInt(v, 10)
	s.serviceParams.contextPreset = pick(slices.Contains(standaloneContextPresets, v) && (!hm || derefOr(m.ContextLength) <= 0 || v <= derefOr(m.ContextLength)), s.serviceParams.customContext, standaloneCustomContext)
}
func (s *viewState) svcPopulatePreset(pr svcSP) {
	st, fam := &s.serviceParams, s.serviceParamsEngineFamily(pr.Engine)
	m, hm := s.findModelAsset(pr.Model)
	f, ex := svcFormalMLX(fam, pr.Formal, pr.ExtraArgs)
	p := core.ParseDrawerRunParams(fam, core.StandaloneStartRequest{ExtraArgs: ex})
	st.portText, st.lanAccess, st.gpuLayersText, st.threadsText, st.formal, st.strataTuning = pick(pr.Port > 0, strconv.Itoa(pr.Port), ""), pr.LANAccess, formatOptInt(pr.GPULayers), formatOptInt(pr.Threads), f, cloneStrataOverlayUI(pr.StrataTuning)
	s.svcSetCtx(m, hm, defaultServiceContextSize(pr.ContextSize))
	svcSetTun(st, p)
	st.gpuOffloadMode, st.extraArgsText = cmp.Or(gpuLayersToOffload[trim(st.gpuLayersText)], "custom"), formatCommand(p.ExtraArgs, 2, false)
	st.tier = pick(trim(st.extraArgsText) != "", serviceParamsTierCustom, core.InferRunParamsTier(fam, svcRunParams(st, nil)))
}
func (s *viewState) svcApplyTier(tier string) {
	callIf(tier != serviceParamsTierCustom, func() {
		st, fam, t := &s.serviceParams, s.serviceParamsEngineFamily(s.serviceParams.engine), pick(tier == serviceParamsTierMemory || tier == serviceParamsTierThroughput, tier, serviceParamsTierBalanced)
		m, ok := s.findModelAsset(st.model)
		st.tier, st.extraArgsText = t, stripTierManagedExtraArgs(fam, t, st.extraArgsText)
		s.svcSetCtx(m, ok, s.clampTierContext(m, ok, max(pick(ok, s.recommendedStandaloneContext(m), int64(8192)), core.RunParamsTierMinContext(t))))
		svcSetTun(st, svcRunParams(st, nil).WithTier(fam, t))
	})
}
func (s *viewState) resetServiceParamsToDefault() {
	st := &s.serviceParams
	st.portText, st.lanAccess, st.formal, st.gpuLayersText, st.gpuOffloadMode, st.threadsText, st.extraArgsText, st.strataTuning, st.savingNamedPreset, st.namedPresetDraft, st.saveError, st.presetChoice = "", false, false, "", "default", "", "", nil, false, "", "", pick(st.mode == serviceParamsModePreset, st.presetChoice, "")
	s.svcApplyTier(serviceParamsTierBalanced)
}
func (s *viewState) parseServiceParamsRequest(m core.ModelAsset, hm bool) (core.StandaloneStartRequest, string) {
	st, fam, errMsg := &s.serviceParams, s.serviceParamsEngineFamily(s.serviceParams.engine), ""
	optI := func(raw string, lo, hi int, k string) (o *int) {
		if t := trim(raw); t != "" && errMsg == "" {
			v, e := strconv.Atoi(t)
			svcIf(e == nil && v >= lo && (hi < lo || v <= hi), func() { o = &v }, func() { errMsg = l10n.TR(k) })
		}
		return
	}
	isL, portP, cl := fam == "" || fam == "llama-cpp", optI(st.portText, 0, 65535, "services.params.err.port"), derefOr(m.ContextLength)
	ctxV, ctxE := strconv.ParseInt(pick(st.contextPreset == standaloneCustomContext, trim(st.customContext), st.contextPreset), 10, 64)
	setIf(&errMsg, errMsg == "" && (ctxE != nil || ctxV <= 0 || (hm && cl > 0 && ctxV > cl)), pick(hm && cl > 0, l10n.TRf("models.serve.drawer.context_invalid", "limit", strconv.FormatInt(cl, 10)), l10n.TR("models.serve.drawer.context_invalid_nolimit")))
	gpu, thr := optI(pick(isL, st.gpuLayersText, ""), -1, -2, "services.params.err.gpu_layers"), optI(pick(isL, st.threadsText, ""), 1, 0, "services.params.err.threads")
	ux, ok := splitExtraArgs(st.extraArgsText)
	cln, cok := core.SanitizeExtraArgs(ux)
	setIf(&errMsg, errMsg == "", pick(!ok, l10n.TR("services.params.err.extra_args"), pick(len(ux) > 0 && (!cok || pick(s.remoteView(), core.HasForbiddenRemoteExtraArgs(cln), core.HasForbiddenStandaloneExtraArgs(cln))), l10n.TR("services.params.err.extra_network_flags"), "")))
	f, ex := svcFormalMLX(fam, st.formal, svcRunParams(st, ux).ComposeExtraArgs(fam))
	return pick(errMsg != "", core.StandaloneStartRequest{}, core.StandaloneStartRequest{PresetName: trim(st.presetChoice), Model: st.model, Engine: st.engine, ContextSize: ctxV, Port: derefOr(portP), LANAccess: st.lanAccess, GPULayers: gpu, Threads: thr, ExtraArgs: ex, Formal: f, StrataTuning: cloneStrataOverlayUI(st.strataTuning)}), errMsg
}
func (s *viewState) saveServicePresetWithName(req core.StandaloneStartRequest, pn string) bool {
	f, ex := svcFormalMLX(s.serviceParamsEngineFamily(req.Engine), req.Formal, append([]string(nil), req.ExtraArgs...))
	p, fk := svcSP{PresetName: trim(pn), Model: req.Model, Engine: req.Engine, Port: req.Port, LANAccess: req.LANAccess, ContextSize: req.ContextSize, GPULayers: cloneIntPtrUI(req.GPULayers), Threads: cloneIntPtrUI(req.Threads), ExtraArgs: ex, Formal: f, StrataTuning: cloneStrataOverlayUI(req.StrataTuning)}, l10n.TR("services.params.toast.save_failed")
	if s.service != nil {
		if err := s.service.SaveNodeServicePreset(s.activeNodeID(), p); err != nil {
			ae := asApiErr(err)
			s.serviceParams.saveError = pick(ae != nil, resolveErrorHeadlineText(ae), fk)
			s.enqueueErrorToast(fk)
			return false
		}
		s.refreshActiveRecentServicesCache()
		s.bumpServiceSnapshotSeq()
	}
	callIf(s.service == nil, func() { s.upsertActiveRecentServiceLocal(p) })
	s.serviceParams.saveError, s.serviceParams.presetChoice = "", p.PresetName
	s.enqueueStatusToast(l10n.TR("services.params.toast.saved"))
	return true
}
func svcTuningOpts(st *serviceParamsDrawerState, spec, def string) []selectOpt {
	return mapTo(strings.Split(spec, "|"), func(e string) selectOpt {
		v, l, _ := strings.Cut(e, "=")
		return svcOpt(pick(v == "$f16", pick(st.kvCacheType == "f16", "f16", ""), v), pick(l == "$def", def, pick(strings.HasPrefix(l, "@"), tr(strings.TrimPrefix(l, "@")), l)))
	})
}
func (s *viewState) renderLaunchMemoryRescueCard(
	ma core.ModelAsset,
	hm bool,
	req core.StandaloneStartRequest,
	fam string,
	assess core.DualLayerMemoryAssessment,
	valid bool,
) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	st := &s.serviceParams
	isDanger := assess.Live.Status == core.LiveLaunchExceedsHardwareBudget
	sc := design.StateScale(pick(isDanger, design.StateDanger, design.StateWarning))
	curCtx := defaultServiceContextSize(req.ContextSize)
	lighter := s.findLighterRunnableModel(st.model, st.engine, curCtx)
	nextCtx := nextLowerContextStep(curCtx)
	canLowerCtx := engineSupportsContextTuning(fam) && nextCtx > 0
	reclaimIDs := assess.Live.ReclaimableServiceIDs
	detail := liveLaunchDetailText(assess)

	box := ui.Column().Key("service-params-memory-rescue").Style(
		svcFill0, sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX), sy.Radius(t.Radius.Control),
	)
	hcBorderOr(box, t.Radius.Control, sc.Solid, sc.SubtleBg, sc.Border)
	box.Children(func() {
		hCenter(g.Atomic, func() {
			svgGlyph(remixicon.TriangleAlert, 14, semanticAccentColor(sc))
			txtOf(tr("models.launch.rescue.title"), ty.Caption, sc.Fg, sy.FontWeight(600), growMin0)
		}).Style(svcFill0)
		emitIf(detail != "", func() {
			capTxt(detail, c.FgSecondary, sy.FontFeatures("tnum"), sy.Pretty(true))
		})
		hWrapCenter(g.Atomic, func() {
			if lighter.Found {
				btn := sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Layers, tr("models.launch.rescue.switch_lighter")).
					Key("rescue-switch-lighter").
					OnClick(s.act(func() {
						st.mode = serviceParamsModeNew
						st.engine = lighter.Engine.Name
						st.model = lighter.Model.Name
						s.applyPresetForSelection(lighter.Model.Name, lighter.Engine.Name)
					}))
				design.Tooltip(btn, trf("models.launch.rescue.switch_lighter_tip", "model", lighter.Model.Name))
			} else {
				sizedIconLabelButton(design.ButtonOutline, design.SizeSM, buttonIconLeading, remixicon.Download, tr("models.launch.rescue.browse_lighter")).
					Key("rescue-browse-lighter").
					OnClick(s.act(func() {
						st.open = false
						s.browseModels("all", "")
					}))
			}
			emitIf(canLowerCtx, func() {
				sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.SlidersHorizontal, trf("models.launch.rescue.lower_context", "context", formatContextTokens(nextCtx))).
					Key("rescue-lower-context").
					OnClick(s.act(func() {
						s.svcSetCtx(ma, hm, nextCtx)
						st.tier = serviceParamsTierCustom
					}))
			})
			if len(reclaimIDs) > 0 {
				sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Square, trf("models.launch.rescue.stop_services", "gb", formatMemoryGiB(assess.Live.ReclaimableGB))).
					Key("rescue-stop-services").
					Disabled(s.busy || s.stoppingForHandoff).
					OnClick(s.act(func() { s.reclaimRunningServicesForLaunch(reclaimIDs) }))
			} else {
				forceDis := !valid || s.busy || s.standalone.isPreparing(st.model) || !s.activeCanLaunchService()
				btn := sizedIconLabelButton(design.ButtonOutline, design.SizeSM, buttonIconLeading, remixicon.Play, tr("models.launch.rescue.force_launch")).
					Key("rescue-force-launch").
					Disabled(forceDis).
					OnClick(s.act(func() {
						r, err := s.parseServiceParamsRequest(ma, hm)
						callIf(err == "", func() {
							st.saveError = ""
							s.launchStandaloneRequest(r)
						})
					}))
				design.Tooltip(btn, tr("models.launch.rescue.force_launch_tip"))
			}
		}).Style(svcFill0)
	})
}

func (s *viewState) serviceParamsDrawer() {
	st, ma, req, hm, valid, canStart := &s.serviceParams, svcMA{}, core.StandaloneStartRequest{}, false, false, false
	var assess core.DualLayerMemoryAssessment
	var rescueFam string
	needsRescue := false
	runK := pick(st.mode == serviceParamsModeRunning, "services.params.action.save_restart", "common.action.start_service")
	sub := func(goRun bool) func() {
		return s.act(func() {
			r, err := s.parseServiceParamsRequest(ma, hm)
			id := pick(st.mode == serviceParamsModeRunning, st.serviceID, "")
			callIf(err == "" && goRun, func() { st.saveError = ""; s.launchOrRestartService(r, id) })
			callIf(err == "" && !goRun, func() { st.open = !s.saveServicePresetWithName(r, st.presetChoice) })
		})
	}
	hdrT := func() {
		fn := s.drawerMemoryRefreshAction()
		svcIconBtn(fn != nil, cardGhostIconButton, remixicon.RefreshCw, "services.params.memory.refresh", false, s.act(fn))
		svcIconBtn(true, cardGhostIconButton, remixicon.Copy, "services.params.cmd_copy", false, func() { s.copyUsageText(s.buildServiceParamsCommandPreview(ma, hm, req)) })
	}
	ftr := func() {
		t := design.TokensOf()
		ui.Column().Style(svcFill0, sy.Gap(t.Space.Rel.Tight)).Children(func() {
			emitIf(needsRescue, func() {
				s.renderLaunchMemoryRescueCard(ma, hm, req, rescueFam, assess, valid)
			})
			dialogActionsRow(svcDo(
				func() { svcLblBtn(true, ghostButton, "common.cancel", false, s.act(func() { st.open = false })) },
				func() { svcLblBtn(true, outlineButton, "services.params.action.save_only", !valid, sub(false)) },
				func() { svcLblBtn(true, primaryButton, runK, !canStart, sub(true)) },
			))
		})
	}
	dOpt := drawerOptions{Title: tr(pick(st.mode == serviceParamsModePreset, "services.params.title.preset", pick(st.mode == serviceParamsModeRunning, "services.params.title.running", "common.action.start_model_service"))), Width: currentTheme().Space(142), ScrollKey: "service-params-scroll", HeaderTools: hdrT, Footer: ftr}
	drawer(&st.open, dOpt, func(_ ui.Element) {
		t, eOpts, valErr := design.TokensOf(), s.svcEngOpts(), ""
		g, c, ty, fgO := t.Space.Rel, t.Color, t.Type, factGridOptions{MaxCols: 2, MinColWidth: 180}
		cols, gT := sy.Columns(sy.Repeat(contentColumns(210, 2), sy.Fr(1))), sy.Gap(g.Tight)
		twoCol := func(fn func()) { svcBox("", fn, svcFill0, gT, cols) }
		callIf(!s.remoteView(), s.verifyTaskEngines)
		if m, ok := s.findModelAsset(st.model); st.mode == serviceParamsModePreset && ok && m.Available {
			eOpts = s.standaloneEngineOptions(m)
		}
		vStack(g.Section, func() {
			vStack(g.Group, func() {
				mf := factGridItem{Label: tr("common.model"), Value: st.model, SingleLine: true, FullWidth: st.mode == serviceParamsModePreset, Leading: func() { renderBrandModelIcon(s.modelIconHint(st.model), 14) }}
				if st.mode == serviceParamsModeRunning {
					ef := factGridItem{Label: tr("common.engine"), Value: st.engine, SingleLine: true, Leading: func() { renderBrandEngineIcon(s.engineIconHint(st.engine), 14, c.FgPrimary) }}
					svcBox("service-params-cascade", func() { factGridWell([]factGridItem{ef, mf}, fgO) }, svcFill0, sizeHeightTransition())
				} else {
					warn := func(k, m, lk string, ic func() *ui.SVG, fn func()) {
						goA, lbl, o, sm := s.act(func() { st.open = false; fn() }), tr(lk), design.ButtonOutline, design.SizeSM
						mk := pick(ic == nil, func() ui.Element { return sizedButton(o, sm, lbl) }, func() ui.Element { return sizedIconLabelButton(o, sm, buttonIconLeading, ic, lbl) })
						noticeBanner(noticeBannerOptions{Key: k, Kind: svcSW, Size: bannerCompact, Message: m, Actions: func() { mk().OnClick(goA) }})
					}
					svcCol("service-params-cascade", g.Tight, func() {
						if len(eOpts) == 0 {
							st.engine = ""
							if !s.remoteView() && s.checks.Checking > 0 {
								hCenter(g.Tight, func() {
									design.DotLoader(dots.PatternOrbit, 12, c.Active.Solid, "")
									prettyText(trf("dashboard.candidate.verifying_engines", "count", s.checks.Checking)).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary), svcTNum)
								})
							} else if s.remoteView() || !s.engineVerifyPending {
								warn("service-params-no-engine", tr("models.serve.drawer.no_engine"), "services.params.go_engines", nil, func() { s.navigateTo("engines", "") })
							}
							return
						}
						setIf(&st.engine, !hasSelectOption(eOpts, st.engine), cmp.Or(s.svcDefEngChoice(eOpts), eOpts[0].Value))
						fh := tr(cmp.Or(engineFamilyFormatKeys[trim(s.serviceParamsEngineFamily(st.engine))], "services.params.format.gguf"))
						s.engineSelectField("service-params-engine-select", tr("common.engine"), fh, &st.engine, eOpts)
						if st.mode == serviceParamsModePreset {
							factGrid([]factGridItem{mf}, fgO)
							return
						}
						ms := s.svcCompatModels(st.engine)
						if len(ms) == 0 {
							st.model = ""
							warn("service-params-no-compat-models", trf("services.params.no_compat_models", "format", fh), "downloads.action.download_compatible_models", remixicon.Download, func() { s.browseModelsForEngine(st.engine, s.modelsReturnToServiceDrawer()) })
							return
						}
						engAsset, hasEngAsset := s.findEngineAsset(st.engine)
						mOpts := mapTo(ms, func(m svcMA) selectOpt { return svcOpt(m.Name, modelLabel(m)) })
						if !hasSelectOption(mOpts, st.model) {
							if hasEngAsset {
								if sel := s.selectDefaultRunnableModelForEngine(engAsset, s.model, 0); sel.Found {
									st.model = sel.Model.Name
								}
							}
							setIf(&st.model, !hasSelectOption(mOpts, st.model), orDefault(ms, func(m svcMA) bool { return m.Name == s.model }).Name)
						}
						m, ok := s.findModelAsset(st.model)
						ps := appendNonEmpty([]string{pick(len(mOpts) == 1, tr("services.params.compat_models_one"), trf("services.params.compat_models_many", "count", strconv.Itoa(len(mOpts))))}, pick(ok && derefOr(m.EffectiveMemoryBytes()) > 0, strconv.FormatFloat(float64(derefOr(m.EffectiveMemoryBytes()))/uiBytesPerGiB, 'f', 1, 64)+" GiB", ""), pick(ok && derefOr(m.ContextLength) > 0, l10n.TRf("models.serve.drawer.context_limit", "limit", formatContextTokens(derefOr(m.ContextLength))), ""))
						engLbl := pick(hasEngAsset, modelEngineLabel(engAsset), st.engine)
						richOpts := make([]richModelOption, 0, len(ms))
						for _, cm := range ms {
							cmCtx := defaultServiceContextSize(s.recommendedStandaloneContext(cm))
							cmAssess := s.assessDualLayerMemoryFor(cm, st.engine, cmCtx, nil, nil, core.ServiceIDFor(cm.Name, st.engine))
							richOpts = append(richOpts, buildRichModelOption(cm, engLbl, cmAssess, s.isModelEngineServiceRunning(cm.Name, st.engine)))
						}
						ui.Field(tr("common.model"), func() {
							renderRichModelPicker("service-params-model-select", &st.model, richOpts, tr("common.model"), func(next string) {
								st.model = next
								s.notify()
							})
						}).Description(joinParts(ps))
					}, sizeHeightTransition())
				}
				ma, hm = s.findModelAsset(st.model)
				hm = hm && ma.Available
				compactNoticeReveal("service-params-model-missing", st.mode != serviceParamsModeNew && st.model != "" && !hm, g.Atomic, svcSW, tr("services.params.model_missing"))
				callIf(st.engine != "" && st.model != "" && st.engine+"\x00"+st.model != st.lastLookupKey, func() { s.applyPresetForSelection(st.model, st.engine) })
				req, valErr = s.parseServiceParamsRequest(ma, hm)
				svcRev("service-params-preset-bar", hm && st.engine != "", func() {
					ps, ch, pLbl := s.lookupServicePresets(st.model, st.engine), trim(st.presetChoice), tr("services.params.preset.label")
					opts := append([]selectOpt{svcOpt("", tr("services.params.preset.default"))}, svcFilterMap(ps, func(p svcSP) (selectOpt, bool) { n := trim(p.PresetName); return svcOpt(n, n), n != "" })...)
					pushIf(&opts, ch != "" && !hasSelectOption(opts, ch), svcOpt(ch, ch))
					st.presetChoice = pick(hasSelectOption(opts, ch), ch, "")
					bindSignal(&st.presetChoice, true, func(ch string) {
						p, ok := findOne(ps, func(x svcSP) bool { return trim(x.PresetName) == ch })
						svcIf(ok, func() { s.svcPopulatePreset(p); st.presetChoice = ch }, s.resetServiceParamsToDefault)
					})
					barA := func() {
						svcIconBtn(true, outlineIconButton, remixicon.Plus, "services.params.preset.save_as", false, s.act(func() { st.savingNamedPreset = !st.savingNamedPreset }))
						svcIconBtn(true, outlineIconButton, remixicon.RotateCw, "services.params.action.reset_defaults", false, s.act(s.resetServiceParamsToDefault))
					}
					selF, tipF := func() { vGrow(0, func() { selectField(pLbl, "", &st.presetChoice, opts) }) }, func() { svcTipRow(g.Atomic, barA, svcNoShr) }
					saveF := func() {
						sig, nLbl, sLbl, nk := bindSignal(&st.namedPresetDraft, false), tr("common.preset_name"), tr("common.save"), "service-params-named-preset"
						save := s.act(func() {
							r, err := s.parseServiceParamsRequest(ma, hm)
							callIf(valErr == "" && err == "" && trim(sig.Peek()) != "" && s.saveServicePresetWithName(r, sig.Peek()), func() { st.savingNamedPreset, st.namedPresetDraft = false, "" })
						})
						nOpt, disF := design.TextBoxOptions{Placeholder: tr("services.params.preset.name_placeholder"), OnSubmit: save}, func() bool { return valErr != "" || trim(sig.Get()) == "" }
						nb, sb := func() { studioTextBox(&st.namedPresetDraft, nOpt).Key(nk).Style(svcGrow0).Label(nLbl) }, func() { sizedButton(design.ButtonSecondary, design.SizeMD, sLbl).Disabled(disF).OnClick(save) }
						svcH(g.Tight, nb, sb)
					}
					svcV(g.Atomic, func() { ui.Row().Style(svcWFill, sy.Align(sy.End), gT).Children(svcDo(selF, tipF)) }, func() { svcRev("service-params-save-named", st.savingNamedPreset, saveF) }).Key("service-params-preset-bar-box")
				})
				req.PresetName = trim(st.presetChoice)
			})
			fam := s.serviceParamsEngineFamily(st.engine)
			vStack(g.Group, func() {
				bindSignal(&st.tier, true, s.svcApplyTier)
				bindSignal(&st.contextPreset, true, func(string) { st.tier = serviceParamsTierCustom })
				tLbl, pLbl, pDesc, cLbl, ctxL, lanL, lanD, lanW := tr("services.params.tier.label"), tr("services.params.port_label"), tr("services.params.port_desc"), tr("common.context_length"), tr("models.serve.drawer.context_custom_label"), tr("services.params.lan_label"), tr("services.params.lan_desc"), tr("services.params.lan_warning")
				tOpts, pOpt, ch, cOpts, tk, stS := svcTuningOpts(st, serviceParamsTierBalanced+"=@services.params.tier.balanced|"+serviceParamsTierMemory+"=@services.params.tier.memory|"+serviceParamsTierThroughput+"=@services.params.tier.throughput", ""), design.TextBoxOptions{Placeholder: tr("services.params.port_placeholder")}, pick(hm && derefOr(ma.ContextLength) > 0, trf("models.serve.drawer.context_limit", "limit", formatContextTokens(derefOr(ma.ContextLength))), ""), standaloneContextOptions(ma), "service-params-tier", sy.AlignSelf(sy.Start)
				t1, tS, pBox := func() { secondaryCaption(tLbl).Style(sy.FontWeight(500), svcNoShr, svc1L) }, func() { segmentedControlNoClamp(tk, tLbl, &st.tier, tOpts).Style(stS) }, func() { studioTextBox(&st.portText, pOpt).Style(svcTNum) }
				optBtn := func() {
					emitIf(hm && st.engine != "" && engineSupportsOptimization(fam, s.remoteView()), func() {
						ui.Spacer()
						optLbl := pick(!s.remoteView() && engineSupportsNativeAutoTune(fam), trf("sweep.entry.params_drawer_strata", "engine", autoTuneEngineDisplayName(fam)), tr("sweep.entry.params_drawer_sweep"))
						trailingIconButton(design.ButtonGhost, optLbl, remixicon.ArrowRight).Key("service-params-open-optimize").Style(svcNoShr).OnClick(s.act(func() {
							s.openOptimizePage(st.engine, st.model, true)
						}))
					})
				}
				svcV(g.Atomic, func() { ui.Row().Style(svcWFill, sy.Align(sy.Center), sy.Gap(g.Tight)).Children(svcDo(t1, optBtn)) }, tS)
				twoCol(svcDo(func() { selectFieldStableHint(cLbl, ch, &st.contextPreset, cOpts) }, func() { ui.Field(pLbl, pBox).Description(pDesc) }))
				svcRev("service-params-custom-ctx", st.contextPreset == standaloneCustomContext, func() { ui.Field(ctxL, func() { studioTextBox(&st.customContext).Style(svcTNum) }) })
				svcV(g.Atomic, func() { labeledCheckboxRow(lanL, lanD, &st.lanAccess) }, func() { compactNoticeReveal("service-params-lan-warn", st.lanAccess, g.Atomic, svcSW, lanW) })
			})
			fields := []svcTF{
				{"llama-cpp", "services.params.kv_cache_label", "", "-ctk -ctv --cache-type-k --cache-type-v --kv-cache-dtype", "$f16=@services.params.kv_f16|q8_0=@services.params.kv_q8|q4_0=@services.params.kv_q4", &st.kvCacheType, nil}, {"llama-cpp", "services.params.gpu_layers_label", "", "-ngl --gpu-layers --n-gpu-layers", "default=$def|all=@services.params.gpu_all|cpu=@services.params.gpu_cpu|custom=@services.params.gpu_custom", &st.gpuOffloadMode, nil}, {"llama-cpp", "common.max_concurrency", "", "-np --parallel --max-num-seqs --max-concurrent-requests", "=@services.params.parallel_1|2=2|4=@services.params.parallel_4", &st.parallelSlots, nil}, {"llama-cpp", "common.flash_attn", "services.params.flash_attn_desc", "-fa --flash-attn", "", nil, &st.flashAttn}, {"llama-cpp", "services.params.threads_label", "", "-t --threads", "", nil, nil},
				{"vllm", "services.params.vllm_mem_label", "", "--gpu-memory-utilization", "=$def|0.85=85%|0.90=90%|0.95=95%", &st.vllmMemUtil, nil}, {"vllm", "services.params.vllm_tp_label", "", "-tp --tensor-parallel-size", "=@services.params.vllm_tp_1|2=@services.params.vllm_tp_2|4=@services.params.vllm_tp_4", &st.vllmTP, nil}, {"vllm", "services.params.kv_cache_label", "", "", "=$def|fp8=@services.params.kv_fp8", &st.vllmKVDtype, nil}, {"vllm", "common.max_concurrency", "", "", "=$def|16=16|64=64|256=256", &st.vllmMaxSeqs, nil}, {"mlx-lm", "services.params.mlx_max_tokens_label", "", "--max-tokens", "=$def|4096=4K|8192=8K|16384=16K", &st.mlxMaxTokens, nil},
				{"omlx", "common.max_concurrency", "", "", "=$def|1=1|4=4|8=8|16=16", &st.omlxMaxConc, nil}, {"omlx", "services.params.omlx_mem_guard_label", "", "--memory-guard", "=$def|safe=@services.params.omlx_mem_guard_safe|balanced=@services.params.omlx_mem_guard_balanced|aggressive=@services.params.omlx_mem_guard_aggressive", &st.omlxMemGuard, nil}, {"omlx", "services.params.omlx_hot_cache_label", "", "--hot-cache-max-size", "=$def|2GB=2GB|4GB=4GB|8GB=8GB|16GB=16GB", &st.omlxHotCache, nil}, {"omlx", "services.params.omlx_ssd_cache_label", "", "--paged-ssd-cache-max-size", "=$def|0=@services.params.omlx_ssd_cache_off|10GB=10GB|20GB=20GB|50GB=50GB", &st.omlxSSDCache, nil}, {"omlx", "services.params.omlx_no_cache_label", "services.params.omlx_no_cache_desc", "--no-cache", "", nil, &st.omlxNoCache},
				{"splash", "services.params.splash_kv_format_label", "", "--kv-format", "=$def|int8=INT8|bf16=BF16|nvfp4=NVFP4 (4-bit)|q4_gs32_zpf16=Q4 (Muse)", &st.splashKVFormat, nil},
				{"splash", "services.params.splash_state_format_label", "", "--state-format", "=$def|fp32=FP32|bf16=BF16", &st.splashStateFormat, nil},
				{"splash", "services.params.splash_weights_label", "", "--weights", "=$def|original=@services.params.splash_opt_original|auto=@services.params.splash_opt_auto", &st.splashWeights, nil},
				{"splash", "services.params.splash_activations_label", "", "--activations", "=$def|auto=@services.params.splash_opt_auto|bf16=BF16", &st.splashActivations, nil},
				{"splash", "services.params.splash_verify_rows_label", "", "--verify-rows", "=$def|auto=@services.params.splash_opt_auto|all=@services.params.splash_opt_all", &st.splashVerifyRows, nil},
				{"splash", "common.max_concurrency", "", "", "=$def|1=1|2=2|4=4|8=8|16=16|32=32|64=64", &st.splashMaxConc, nil},
				{"splash", "services.params.splash_max_memory_label", "", "--max-memory", "=$def|16G=16 GiB|24G=24 GiB|32G=32 GiB|48G=48 GiB|64G=64 GiB|96G=96 GiB|128G=128 GiB", &st.splashMaxMemory, nil},
				{"splash", "services.params.splash_disable_ane_label", "services.params.splash_disable_ane_desc", "--disable-ane", "", nil, &st.splashDisableANE},
				{"splash", "services.params.splash_language_only_label", "services.params.splash_language_only_desc", "--language-only", "", nil, &st.splashLanguageOnly},
			}
			ux, _ := splitExtraArgs(st.extraArgsText)
			composedExtra := svcRunParams(st, ux).ComposeExtraArgs(fam)
			b, wGB, kvGB := s.estimateLocalMemoryBudgetWithFactor(st.model, st.engine, defaultServiceContextSize(req.ContextSize), req.GPULayers, core.ExtraArgsKVFactor(fam, composedExtra))
			b.Known = b.Known && hm
			exclID := pick(st.mode == serviceParamsModeRunning, st.serviceID, core.ServiceIDFor(st.model, st.engine))
			assess = s.assessDualLayerMemoryFor(ma, st.engine, defaultServiceContextSize(req.ContextSize), req.GPULayers, composedExtra, exclID)
			if !hm {
				assess.Live.Known = false
			}
			rescueFam = fam
			needsRescue = hm && assess.Live.Known && (assess.Live.Status == core.LiveLaunchExceedsLiveFree || assess.Live.Status == core.LiveLaunchRunnableAfterStop || assess.Live.Status == core.LiveLaunchExceedsHardwareBudget)
			svcRev("service-memory-budget-reveal", hm && (assess.Live.Known || assess.Hardware.Known || b.Known), func() {
				ui.Column().Key("service-memory-budget-card").Style(svcFill0, sy.Gap(g.Tight), sy.Padding(t.Space.Inset.NestedY, 0), sizeHeightTransition()).Children(func() {
					renderDualLayerMemoryBadges(assess)
					if assess.Hardware.TotalGB > 0 || assess.Budget.TotalGB > 0 {
						renderLiveMemoryBar(assess)
					}
					if wGB > 0 || kvGB > 0 {
						captionNum(trf("services.params.memory.breakdown", "weights", svcFmt("%.1f", wGB), "kv", svcFmt("%.1f", kvGB), "est", svcFmt("%.1f", pick(assess.Live.EstimatedGB > 0, assess.Live.EstimatedGB, b.EstimatedGB)), "remaining", svcFmt("%.1f", pick(assess.Live.Known, assess.Live.LiveFreeGB, b.RemainingGB))))
					}
				})
			})
			hasStrataTune := st.strataTuning != nil && !st.strataTuning.IsEmpty()
			collapseReveal("service-strata-tuning", hasStrataTune, g.Group, func() {
				svcCol("service-strata-tuning-card", g.Tight, func() {
					hWrap(g.Tight, func() {
						balancedText(tr("services.params.strata_tuning.title")).Style(sy.FontWeight(sy.Bold), sy.FontSize(ty.Section), sy.TextColor(c.FgPrimary))
						renderStrataAnswerClassBadge(st.strataTuning.AnswerClass)
						if st.strataTuning.GainPct != nil && *st.strataTuning.GainPct > 0 {
							smBadge(swpFmt("+%.1f%%", *st.strataTuning.GainPct), swpSS, badgeSoft)
						}
						ui.Spacer()
						sizedButton(design.ButtonGhost, design.SizeSM, tr("services.params.strata_tuning.clear")).Key("service-params-clear-strata-tuning").OnClick(s.act(func() { st.strataTuning = nil }))
					})
					renderStrataOverlayChips(st.strataTuning)
				}, sizeHeightTransition())
			})
			tuningSpec, _ := engine.TuningSpecOf(fam)
			collapseReveal("service-engine-tuning", tuningSpec.Supported && !(tuningSpec.HideInFormalMode && st.formal), g.Group, func() {
				svcCol("service-engine-tuning-card", g.Tight, func() {
					balancedText(tr(cmp.Or(tuningSpec.SectionTitleKey, "services.params.tuning.llama_title"))).Style(sy.FontWeight(sy.Bold), sy.FontSize(ty.Section), sy.TextColor(c.FgPrimary))
					tf, def, off, gl, gd := pick(fam == "vllm" || fam == "omlx" || fam == "mlx-lm" || fam == "splash", fam, "llama-cpp"), tr("services.params.opt.engine_default"), cmp.Or(gpuLayersToOffload[trim(st.gpuLayersText)], "custom"), tr("services.params.gpu_custom_layers_label"), tr("services.params.gpu_layers_desc")
					setIf(&st.gpuOffloadMode, tf == "llama-cpp" && (st.gpuOffloadMode != "custom" || off != "default"), off)
					setCus, setCusB, mkSel, gF := func(string) { st.tier = serviceParamsTierCustom }, func(bool) { st.tier = serviceParamsTierCustom }, pick(tf == "llama-cpp" || tf == "splash", selectField[string], segmentedField[string]), func() { ui.Field(gl, func() { studioTextBox(&st.gpuLayersText).Style(svcTNum) }).Description(gd) }
					onOff := func(nx string) {
						st.tier, st.gpuOffloadMode, st.gpuLayersText = serviceParamsTierCustom, nx, pick(nx != "custom", gpuOffloadToLayers[nx], pick(gpuLayersToOffload[st.gpuLayersText] != "", "32", st.gpuLayersText))
					}
					emit := func(want int) {
						for _, f := range keepWhere(fields, func(f svcTF) bool { return f.f == tf }) {
							callIf(want != 1 && f.b != nil, func() { bindSignal(f.b, true, setCusB); labeledCheckboxRow(tr(f.l), tr(f.d), f.b) })
							callIf(want != 2 && f.s != nil, func() {
								bindSignal(f.s, true, pick(f.s == &st.gpuOffloadMode, onOff, setCus))
								mkSel(tr(f.l), "", f.s, svcTuningOpts(st, f.o, def))
							})
						}
					}
					svcIf(tf == "llama-cpp" || tf == "splash", svcDo(func() { twoCol(func() { emit(1) }) }, func() { emit(2) }, func() { svcRev("service-params-gpu-custom", tf == "llama-cpp" && st.gpuOffloadMode == "custom", gF) }), func() { vStack(g.Tight, func() { emit(0) }) })
				}, sizeHeightTransition())
			})
			vStack(g.Group, func() {
				tl, td, el, ed, exOpt, advL := tr("services.params.threads_label"), tr("services.params.threads_desc"), tr("services.params.extra_args_label"), tr("services.params.extra_args_desc"), design.TextBoxOptions{Placeholder: "--temp 0.6"}, tr("services.params.advanced_fold")
				cmdToks, cmdWin := s.buildServiceParamsCommandTokens(ma, hm, req)
				cmd, cmdDisp, cmdL := formatCommand(cmdToks, pick(cmdWin, 1, 0), true), formatShellCommandMultiline(cmdToks, cmdWin, true), tr("services.params.cmd_preview_label")
				tF, exF, thOn := func() { ui.Field(tl, func() { studioTextBox(&st.threadsText).Style(svcTNum) }).Description(td) }, func() { ui.Field(el, func() { studioTextBox(&st.extraArgsText, exOpt) }).Description(ed) }, fam == "" || fam == "llama-cpp"
				thF := func() { svcRev("service-params-threads", thOn, tF) }
				design.FoldKeyed("service-params-advanced", advL, func() { svcV(g.Group, thF, exF) })
				s.studioCodeBlock(studioCodeBlockOptions{
					Key:       "service-params-cmd-preview",
					Title:     cmdL,
					Lang:      pick(cmdWin, "cmd", "sh"),
					Code:      cmdDisp,
					CopyText:  cmd,
					CopyLabel: tr("common.copy"),
					OnCopy:    s.copyUsageText,
					MinHeight: 80,
					MaxHeight: 240,
					Compact:   true,
				}).Key("service-params-cmd-preview")
				confs, memErr := svcFilterMap(fields, func(f svcTF) (string, bool) {
					return l10n.TR(f.l), slices.ContainsFunc(ux, func(tk string) bool { return slices.Contains(strings.Fields(f.fl), strings.Split(tk, "=")[0]) })
				}), pick(hm && !b.Known, s.standaloneMemoryShortfall(ma), "")
				compactNoticeReveal("service-params-conflicts", len(confs) > 0, g.Atomic, svcSW, trf("services.params.conflict_warning", "fields", strings.Join(confs, " / ")))
				compactNoticeReveal("service-params-validation", valErr != "", g.Atomic, svcSW, valErr)
				compactNoticeReveal("service-params-mem-err", memErr != "", g.Atomic, svcSW, memErr)
				compactNoticeReveal("service-params-save-err", st.saveError != "", g.Atomic, svcSD, st.saveError)
				ea, he := s.findEngineAsset(st.engine)
				valid = valErr == "" && hm && (!he || s.compatibleStandaloneEngine(ma, ea)) && st.model != "" && st.engine != "" && hasSelectOption(eOpts, st.engine)
				canStart = valid && (!b.Known || b.Enough) && (!assess.Live.Known || assess.Live.RunnableNow) && memErr == "" && !s.standalone.isPreparing(st.model) && s.activeCanLaunchService()
			})
		})
	})
}
func presetMatchesServiceState(p core.ServicePreset, st core.EngineState, rp int) bool {
	eq := func(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	return !(engineSupportsFormalMode(st.Family) && len(st.Command) > 1 && p.Formal != preparation.IsFormalMLXArgv(st.Command)) && defaultServiceContextSize(p.ContextSize) == defaultServiceContextSize(st.ContextSize) && p.Port == rp && p.LANAccess == st.LANAccess && eq(p.GPULayers, st.GPULayers) && eq(p.Threads, st.Threads) && slices.Equal(p.ExtraArgs, st.ExtraArgs) && reflect.DeepEqual(p.StrataTuning, st.StrataTuning)
}
func stripTierManagedExtraArgs(fam, tier, raw string) string {
	toks, ok := splitExtraArgs(raw)
	cln, cok := core.SanitizeExtraArgs(toks)
	kept := core.StripTierManagedArgs(fam, tier, cln)
	return pick(ok && cok && len(toks) > 0 && !slices.Equal(kept, cln), formatCommand(kept, 2, false), raw)
}
func expandCommandPreviewPrefix(fam, modelArg, configArg, exeOverride string) []string {
	det, ok := engine.DetectionOf(fam)
	if !ok || len(det.CommandPreviewPrefix) == 0 {
		return nil
	}
	out := make([]string, len(det.CommandPreviewPrefix))
	for i, tok := range det.CommandPreviewPrefix {
		switch tok {
		case "<model>":
			out[i] = modelArg
		case "<config>":
			out[i] = configArg
		default:
			out[i] = tok
		}
	}
	if exeOverride != "" && len(out) > 0 {
		out[0] = exeOverride
	}
	return out
}
func buildLlamaPreviewTokens(p previewTokenArgs) []string {
	loc := p.hasEng && p.engAsset.Kind == "local_installation"
	exe := pick(p.hasEng && !loc && trim(p.engAsset.Path) != "", p.engAsset.Path, "")
	toks := expandCommandPreviewPrefix("llama-cpp", p.modelArg, "", exe)
	if len(toks) == 0 {
		toks = []string{cmp.Or(exe, "llama-server"), "-m", p.modelArg}
	}
	for _, ple := range pick(p.hasModel, func() []string { return config.ResolveModelCompanions(p.modelAsset.Path).PLEPaths }, func() []string { return nil })() {
		toks = append(toks, "--ple", ple)
	}
	toks = append(appendNonEmpty(append(toks, "--n-gpu-layers", pick(p.req.GPULayers != nil, formatOptInt(p.req.GPULayers), "99"), "-c", p.ctxVal, "--metrics"), pick(!loc, "--jinja", "")), "--alias", p.servedName)
	return append(append(toks, pick(p.req.Threads != nil, []string{"--threads", formatOptInt(p.req.Threads)}, nil)...), "--host", p.host, "--port", p.portStr)
}
func (s *viewState) buildServiceParamsCommandTokens(m core.ModelAsset, hm bool, req core.StandaloneStartRequest) ([]string, bool) {
	st, fam := &s.serviceParams, s.serviceParamsEngineFamily(s.serviceParams.engine)
	ea, he := s.findEngineAsset(st.engine)
	ux, _ := splitExtraArgs(st.extraArgsText)
	ma, ps, sn, rp := cmp.Or(pick(hm, trim(m.Path), ""), st.model, previewModelSentinel), previewAutoPortSentinel, "", trim(st.portText)
	if svc, ok := s.findManagedServiceByID(st.serviceID); st.mode == serviceParamsModeRunning && ok {
		ps, sn = pick(svc.Port > 0, strconv.Itoa(svc.Port), ps), pick(svc.ModelName == st.model, trim(svc.ServedModel), "")
	}
	ps, b := cmp.Or(pick(req.Port > 0, strconv.Itoa(req.Port), ""), pick(rp != "0", rp, ""), ps), pick(ma == previewModelSentinel, "", remotePathBase(ma))
	ext := filepath.Ext(b)
	b = pick(strings.EqualFold(ext, ".gguf") || strings.EqualFold(ext, ".ninfer"), b[:len(b)-len(ext)], b)
	p := previewTokenArgs{ma, cmp.Or(sn, pick(b == "" || b == "." || b == "/" || b == string(filepath.Separator), "model", b)), strconv.FormatInt(defaultServiceContextSize(req.ContextSize), 10), pick(st.lanAccess, "0.0.0.0", "127.0.0.1"), ps, m, ea, hm, he, req}
	var toks []string
	caps, _ := engine.CapabilitiesOf(fam)
	switch {
	case caps.SupportsFormalMode:
		vlm := engines.ModelNeedsMLXVLMByMeta("", cmp.Or(pick(hm, trim(m.Name), ""), req.Model), pick(hm, trim(m.Architecture), ""))
		if _, _, ok := engines.ReadDirectoryModelType(p.modelArg); !p.req.Formal && p.modelArg != "" && p.modelArg != previewModelSentinel && ok {
			pl := engines.ResolveMLXStandaloneServer(p.modelArg, pick(he, trim(ea.Path), ""))
			vlm = pl.Module == "mlx_vlm.server" || pl.NeedsVLM
		}
		if p.req.Formal {
			toks = []string{"python", "mlx_server.py", "--model", p.modelArg, "--max-model-len", p.ctxVal, "--served-model-name", p.servedName}
		} else if vlm {
			toks = []string{"python", "-m", "mlx_vlm.server", "--model", p.modelArg}
		} else {
			toks = expandCommandPreviewPrefix(fam, p.modelArg, previewStrataConfigSentinel, "")
		}
	case caps.RequiresRuntimeConfig:
		toks = expandCommandPreviewPrefix(fam, p.modelArg, previewStrataConfigSentinel, "")
	case fam == "vllm":
		toks = append(expandCommandPreviewPrefix(fam, p.modelArg, previewStrataConfigSentinel, ""), "--max-model-len", p.ctxVal, "--gpu-memory-utilization", "0.40", "--served-model-name", p.servedName)
	case fam == "omlx":
		toks = expandCommandPreviewPrefix(fam, p.modelArg, previewStrataConfigSentinel, "")
	case fam == "splash":
		exe := pick(he && ea.Kind != "local_installation" && trim(ea.Path) != "", ea.Path, "")
		modelID, needAlias := engine.ResolveSplashModelArgs(p.servedName)
		toks = append(expandCommandPreviewPrefix(fam, modelID, previewStrataConfigSentinel, exe), "--model-dir", p.modelArg)
		if needAlias {
			toks = append(toks, engine.SplashServedModelNameArgs(engine.SanitizeSplashServedModelName(p.servedName))...)
			toks = append(toks, "--announce-served-name")
		}
		toks = append(toks, "--max-context", p.ctxVal)
	case fam == "ninfer":
		exe := pick(he && ea.Kind != "local_installation" && trim(ea.Path) != "", ea.Path, "")
		toks = append(expandCommandPreviewPrefix(fam, p.modelArg, previewStrataConfigSentinel, exe), "--max-context", p.ctxVal, "--model-id", p.servedName, "--kv-dtype", "int8")
	default:
		toks = buildLlamaPreviewTokens(p)
	}
	callIf(len(toks) >= 2 && toks[len(toks)-2] != "--port", func() { toks = append(toks, "--host", p.host, "--port", p.portStr) })
	_, ex := svcFormalMLX(fam, req.Formal, svcRunParams(st, ux).ComposeExtraArgs(fam))
	callIf(len(ex) > 0 && len(toks) > 0, func() { toks = append([]string{toks[0]}, core.MergeExtraFlags(fam, toks[1:], ex)...) })
	return toks, strings.HasPrefix(strings.ToLower(nodeTargetPlatform(s.activeNode())), "windows")
}
func (s *viewState) buildServiceParamsCommandPreview(m core.ModelAsset, hm bool, req core.StandaloneStartRequest) string {
	toks, isWin := s.buildServiceParamsCommandTokens(m, hm, req)
	return formatCommand(toks, pick(isWin, 1, 0), true)
}
func svcWinEsc(m string, unq bool) string {
	q, n := m[len(m)-1] == '"', len(m)
	return strings.Repeat(`\`, pick(unq, (n-pick(q, 1, 0))/2, 2*n-pick(q, 1, 0))) + pick(q, `"`, "")
}
func formatCommandToken(a string, mode int, ph bool) string { // 0=posix, 1=win, 2=extraArgs
	if pv := previewPlaceholders[a]; (ph && pv != "") || mode == 0 {
		return pick(ph && pv != "", pv, pick(rePosixSafe.MatchString(a), a, "'"+strings.ReplaceAll(a, "'", `'\''`)+"'"))
	}
	q := `"` + reWinQuote.ReplaceAllStringFunc(a, func(m string) string { return svcWinEsc(m, false) }) + `"`
	return pick(a != "" && !strings.ContainsAny(a, pick(mode == 2, " \t\n\r\"'", " \t\n\r\"'&|<>()^%!;,")) && !strings.HasSuffix(a, `\`), a, pick(mode == 1 && strings.ContainsAny(a, `"%`), cmdMetaEscaper.Replace(q), q))
}
func formatCommand(args []string, mode int, ph bool) string { // 0=posix, 1=win, 2=extraArgs
	return strings.Join(mapTo(args, func(a string) string { return formatCommandToken(a, mode, ph) }), " ")
}
func splitExtraArgs(raw string) ([]string, bool) {
	s, pos, inTok, tok, out, cur := trim(raw), 0, false, "", []string(nil), strings.Builder{}
	for _, m := range reArgChunk.FindAllStringIndex(s, -1) {
		if m[0] != pos {
			return nil, false
		}
		tok, pos = s[m[0]:m[1]], m[1]
		if strings.ContainsAny(tok[:1], " \t\n\r") {
			out, inTok = append(out, cur.String()), false
			cur.Reset()
		} else {
			inTok = true
			cur.WriteString(pick(tok[0] == '"', reWinQuote.ReplaceAllStringFunc(tok[1:max(1, len(tok)-1)], func(x string) string { return svcWinEsc(x, true) }), pick(tok[0] == '\'', tok[1:max(1, len(tok)-1)], tok)))
		}
	}
	return pick(pos == len(s), pick(inTok, append(out, cur.String()), out), nil), pos == len(s)
}
