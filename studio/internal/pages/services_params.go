package pages

import (
	"cmp"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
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
	}
	previewTokenArgs struct {
		modelArg, servedName, ctxVal, host, portStr string
		modelAsset                                  core.ModelAsset
		engAsset                                    core.EngineAsset
		hasModel, hasEng                            bool
		req                                         core.StandaloneStartRequest
	}
	tuningField struct {
		family, label, desc, flags, opts string
		kind                             byte // 'S' select, 'G' segmented, 'T' toggle, 'C' conflict-only
		str                              *string
		flag                             *bool
	}
)

var (
	engineFamilySubstrings = [][2]string{{"vllm", "vllm"}, {"omlx", "omlx"}, {"mlx", "mlx-lm"}, {"polystrata", "polystrata"}, {"strata", "strata"}, {"ninfer", "ninfer"}}
	engineFamilyFormatKeys = map[string]string{"mlx-lm": "services.params.format.mlx", "omlx": "services.params.format.mlx", "vllm": "services.params.format.hf", "polystrata": "services.params.format.polystrata", "strata": "services.params.format.strata", "ninfer": "services.params.format.ninfer"}
	engineFamilyPriority   = map[string]int{"": 1, "llama-cpp": 1, "mlx-lm": 2, "omlx": 2, "vllm": 3, "ninfer": 4, "polystrata": 5, "strata": 6}
	gpuOffloadToLayers     = map[string]string{"default": "", "all": "-1", "cpu": "0"}
	gpuLayersToOffload     = map[string]string{"": "default", "-1": "all", "0": "cpu"}
	previewPlaceholders    = map[string]string{previewAutoPortSentinel: "<auto-port>", previewModelSentinel: "<model>", previewStrataConfigSentinel: "<strata-serve-config.json>"}
	cmdMetaEscaper         = strings.NewReplacer("&", "^&", "|", "^|", "<", "^<", ">", "^>", "(", "^(", ")", "^)", "^", "^^", "%", "^%", "!", "^!", `"`, `^"`)
	reWinQuote             = regexp.MustCompile(`(\\*)"|(\\+)$`)
	rePosixSafe            = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)
	reArgChunk             = regexp.MustCompile(`'[^']*'|"([^"\\]|\\+[^"\\]|(?:\\\\)*\\")*(?:\\\\)*"|[^ \t\n\r'"]+|[ \t\n\r]+`)
)

func formatOptInt(v *int) string                     { return pick(v != nil, strconv.Itoa(deref(v)), "") }
func formatShellCommand(a []string, win bool) string { return formatCommand(a, pick(win, 1, 0), false) }
func hasSelectOption(o []selectOpt, v string) bool {
	return slices.ContainsFunc(o, func(x selectOpt) bool { return x.Value == v })
}
func (s *viewState) isStandaloneEngineUsable(e core.EngineAsset) bool {
	return s.remoteView() || s.eligibility(e.Name).State == core.EngineCheckEligible
}
func (s *viewState) lookupServicePresets(m, e string) []core.ServicePreset {
	return filterSlice(s.activeRecentServices(), func(p core.ServicePreset) bool { return p.Model == m && p.Engine == e })
}
func (s *viewState) availableStandaloneEngineOptions() []selectOpt {
	return filterMap(orderEnginesWithinTracks(s.activeRegistry().Engines), func(e core.EngineAsset) (selectOpt, bool) {
		return selectOpt{Value: e.Name, Label: e.Name}, s.isStandaloneEngineUsable(e)
	})
}
func (s *viewState) clampTierContext(m core.ModelAsset, hasM bool, t int64) int64 {
	return defaultServiceContextSize(pick(hasM && deref(m.ContextLength) > 0 && t > deref(m.ContextLength), deref(m.ContextLength), t))
}
func drawerRunParams(st *serviceParamsDrawerState, extra []string) core.RunParams {
	return core.RunParams{FlashAttn: pick(st.flashAttn, "on", ""), KVCacheType: st.kvCacheType, ParallelSlots: st.parallelSlots, GPUMemoryUtil: st.vllmMemUtil, TensorParallel: st.vllmTP, KVCacheDtype: st.vllmKVDtype, MaxNumSeqs: st.vllmMaxSeqs, MaxTokens: st.mlxMaxTokens, OMLXMaxConc: st.omlxMaxConc, OMLXMemGuard: st.omlxMemGuard, OMLXHotCache: st.omlxHotCache, OMLXSSDCache: st.omlxSSDCache, OMLXNoCache: pick(st.omlxNoCache, "on", ""), ExtraArgs: extra}
}
func setDrawerTuning(st *serviceParamsDrawerState, p core.RunParams) {
	st.flashAttn, st.kvCacheType, st.parallelSlots, st.vllmMemUtil, st.vllmTP, st.vllmKVDtype, st.vllmMaxSeqs, st.mlxMaxTokens, st.omlxMaxConc, st.omlxMemGuard, st.omlxHotCache, st.omlxSSDCache, st.omlxNoCache = p.FlashAttn == "on", p.KVCacheType, p.ParallelSlots, p.GPUMemoryUtil, p.TensorParallel, p.KVCacheDtype, p.MaxNumSeqs, p.MaxTokens, p.OMLXMaxConc, p.OMLXMemGuard, p.OMLXHotCache, p.OMLXSSDCache, p.OMLXNoCache == "on"
}
func (s *viewState) compatibleModelsForStandaloneEngine(engName string) []core.ModelAsset {
	eng, hasEng := s.findEngineAsset(engName)
	return filterSlice(s.activeRegistry().Models, func(m core.ModelAsset) bool { return m.Available && (!hasEng || s.compatibleStandaloneEngine(m, eng)) })
}
func normalizeFormalMLX(fam string, formal bool, extra []string) (bool, []string) {
	if formal && fam == "mlx-lm" {
		return true, preparation.StripFormalMLXStandaloneArgs(extra)
	}
	return false, extra
}
func (s *viewState) serviceParamsEngineFamily(engineName string) string {
	target := strings.TrimSpace(engineName)
	if eng, ok := s.findEngineAsset(target); ok {
		return cmp.Or(strings.TrimSpace(eng.Family), "llama-cpp")
	}
	if i := slices.IndexFunc(engineFamilySubstrings, func(m [2]string) bool { return strings.Contains(strings.ToLower(target), m[0]) }); target != "" && i >= 0 {
		return engineFamilySubstrings[i][1]
	}
	return "llama-cpp"
}
func (s *viewState) defaultServiceEngineChoice(opts []selectOpt) string {
	if len(opts) == 0 {
		return ""
	}
	best, rank := "", 999
	for _, o := range opts {
		if r := pick(o.Value == s.engine, 0, cmp.Or(engineFamilyPriority[strings.TrimSpace(s.serviceParamsEngineFamily(o.Value))], 7)); r < rank && len(s.compatibleModelsForStandaloneEngine(o.Value)) > 0 {
			best, rank = o.Value, r
		}
	}
	return cmp.Or(best, pick(s.engine != "" && hasSelectOption(opts, s.engine), s.engine, opts[0].Value))
}
func (s *viewState) defaultServiceEngineForModel(modelName string) string {
	if m, ok := s.findModelAsset(modelName); ok {
		return s.selectedModelEngine(m, s.standaloneEngineOptions(m))
	}
	if ord := orderEnginesWithinTracks(s.activeRegistry().Engines); len(ord) > 0 {
		return ord[max(0, slices.IndexFunc(ord, func(e core.EngineAsset) bool { return s.engine != "" && e.Name == s.engine }))].Name
	}
	return ""
}
func (s *viewState) openServiceParamsDrawerForNew() {
	if !s.remoteView() {
		s.verifyTaskEngines()
	}
	s.refreshDrawerMemorySnapshot()
	eng := s.defaultServiceEngineChoice(s.availableStandaloneEngineOptions())
	ms := pick(eng != "", s.compatibleModelsForStandaloneEngine(eng), filterSlice(s.activeRegistry().Models, func(m core.ModelAsset) bool { return m.Available }))
	model := ""
	if len(ms) > 0 {
		model = ms[max(0, slices.IndexFunc(ms, func(m core.ModelAsset) bool { return m.Name == s.model }))].Name
	}
	eng = cmp.Or(eng, s.defaultServiceEngineForModel(model))
	s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: eng, model: model}
	s.applyPresetForSelection(model, eng)
}
func (s *viewState) openServiceParamsDrawerForPreset(p core.ServicePreset) {
	s.refreshDrawerMemorySnapshot()
	s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModePreset, model: p.Model, engine: p.Engine, presetChoice: p.PresetName}
	s.populateServiceParamsFromPreset(p)
	s.serviceParams.lastLookupKey = p.Engine + "\x00" + p.Model
}
func (s *viewState) openServiceParamsDrawerForService(st core.EngineState) {
	m, ok := s.headerStandaloneModel()
	modelName := cmp.Or(strings.TrimSpace(st.ModelName), pick(ok, m.Name, displayName(st.Model)))
	engName, reqPort, presetName := cmp.Or(strings.TrimSpace(st.EngineName), s.defaultServiceEngineForModel(modelName)), st.RequestedPort, strings.TrimSpace(st.PresetName)
	ps := s.lookupServicePresets(modelName, engName)
	if reqPort == 0 && st.Origin != core.EngineOriginStandalone && len(ps) > 0 {
		reqPort = ps[max(0, slices.IndexFunc(ps, func(p core.ServicePreset) bool { return strings.TrimSpace(p.PresetName) == "" }))].Port
	}
	if p, ok := findFirst(ps, func(p core.ServicePreset) bool { return presetMatchesServiceState(p, st, reqPort) }); presetName == "" && ok {
		presetName = p.PresetName
	}
	s.openServiceParamsDrawerForPreset(core.ServicePreset{PresetName: presetName, Model: modelName, Engine: engName, Port: reqPort, LANAccess: st.LANAccess, ContextSize: defaultServiceContextSize(st.ContextSize), GPULayers: cloneIntPtrUI(st.GPULayers), Threads: cloneIntPtrUI(st.Threads), ExtraArgs: append([]string(nil), st.ExtraArgs...), Formal: strings.TrimSpace(st.Family) == "mlx-lm" && preparation.IsFormalMLXArgv(st.Command)})
	s.serviceParams.mode, s.serviceParams.serviceID = serviceParamsModeRunning, st.ServiceID
}
func (s *viewState) applyPresetForSelection(model, engine string) {
	s.serviceParams.lastLookupKey, s.serviceParams.savingNamedPreset, s.serviceParams.namedPresetDraft = engine+"\x00"+model, false, ""
	m, ok := s.findModelAsset(model)
	p := core.ServicePreset{Model: model, Engine: engine, ContextSize: pick(ok, s.recommendedStandaloneContext(m), int64(8192))}
	if ps := s.lookupServicePresets(model, engine); len(ps) > 0 {
		p = ps[max(0, slices.IndexFunc(ps, func(x core.ServicePreset) bool { return strings.TrimSpace(x.PresetName) == "" }))]
	}
	s.serviceParams.presetChoice = p.PresetName
	s.populateServiceParamsFromPreset(p)
}
func (s *viewState) populateServiceParamsFromPreset(preset core.ServicePreset) {
	st, fam := &s.serviceParams, s.serviceParamsEngineFamily(preset.Engine)
	st.portText, st.lanAccess, st.gpuLayersText, st.threadsText = pick(preset.Port > 0, strconv.Itoa(preset.Port), ""), preset.LANAccess, formatOptInt(preset.GPULayers), formatOptInt(preset.Threads)
	st.gpuOffloadMode = cmp.Or(gpuLayersToOffload[strings.TrimSpace(st.gpuLayersText)], "custom")
	m, hasM := s.findModelAsset(preset.Model)
	s.setServiceContextValue(m, hasM, defaultServiceContextSize(preset.ContextSize))
	var extra []string
	st.formal, extra = normalizeFormalMLX(fam, preset.Formal, preset.ExtraArgs)
	p := core.ParseDrawerRunParams(fam, core.StandaloneStartRequest{ExtraArgs: extra})
	setDrawerTuning(st, p)
	st.extraArgsText = formatCommand(p.ExtraArgs, 2, false)
	st.tier = pick(strings.TrimSpace(st.extraArgsText) != "", serviceParamsTierCustom, core.InferRunParamsTier(fam, drawerRunParams(st, nil)))
}
func (s *viewState) setServiceContextValue(m core.ModelAsset, hasM bool, ctxVal int64) {
	s.serviceParams.customContext = strconv.FormatInt(ctxVal, 10)
	s.serviceParams.contextPreset = pick(slices.Contains(standaloneContextPresets, ctxVal) && (!hasM || deref(m.ContextLength) <= 0 || ctxVal <= deref(m.ContextLength)), s.serviceParams.customContext, standaloneCustomContext)
}
func (s *viewState) applyServiceParamsTier(tier string) {
	if tier == serviceParamsTierCustom {
		return
	}
	st, fam := &s.serviceParams, s.serviceParamsEngineFamily(s.serviceParams.engine)
	st.tier = pick(tier == serviceParamsTierMemory || tier == serviceParamsTierThroughput, tier, serviceParamsTierBalanced)
	st.extraArgsText = stripTierManagedExtraArgs(fam, st.tier, st.extraArgsText)
	m, ok := s.findModelAsset(st.model)
	s.setServiceContextValue(m, ok, s.clampTierContext(m, ok, max(pick(ok, s.recommendedStandaloneContext(m), int64(8192)), core.RunParamsTierMinContext(st.tier))))
	setDrawerTuning(st, drawerRunParams(st, nil).WithTier(fam, st.tier))
}
func (s *viewState) resetServiceParamsToDefault() {
	st := &s.serviceParams
	st.portText, st.lanAccess, st.formal, st.gpuLayersText, st.gpuOffloadMode, st.threadsText, st.extraArgsText, st.savingNamedPreset, st.namedPresetDraft, st.saveError = "", false, false, "", "default", "", "", false, "", ""
	st.presetChoice = pick(st.mode == serviceParamsModePreset, st.presetChoice, "")
	s.applyServiceParamsTier(serviceParamsTierBalanced)
}

func (s *viewState) parseServiceParamsRequest(model core.ModelAsset, hasModel bool) (core.StandaloneStartRequest, string) {
	st, fam, errMsg := &s.serviceParams, s.serviceParamsEngineFamily(s.serviceParams.engine), ""
	optInt := func(raw string, lo, hi int, k string) *int {
		if t := strings.TrimSpace(raw); t != "" && errMsg == "" {
			if v, err := strconv.Atoi(t); err == nil && v >= lo && (hi < lo || v <= hi) {
				return &v
			}
			errMsg = l10n.TR(k)
		}
		return nil
	}
	portPtr := optInt(st.portText, 0, 65535, "services.params.err.port")
	ctxVal, ctxErr := strconv.ParseInt(pick(st.contextPreset == standaloneCustomContext, strings.TrimSpace(st.customContext), st.contextPreset), 10, 64)
	if cl := deref(model.ContextLength); errMsg == "" && (ctxErr != nil || ctxVal <= 0 || (hasModel && cl > 0 && ctxVal > cl)) {
		errMsg = pick(hasModel && cl > 0, l10n.TRf("models.serve.drawer.context_invalid", "limit", strconv.FormatInt(cl, 10)), l10n.TR("models.serve.drawer.context_invalid_nolimit"))
	}
	var gpuLayers, threads *int
	if fam == "" || fam == "llama-cpp" {
		gpuLayers, threads = optInt(st.gpuLayersText, -1, -2, "services.params.err.gpu_layers"), optInt(st.threadsText, 1, 0, "services.params.err.threads")
	}
	userExtra, ok := splitExtraArgs(st.extraArgsText)
	if cleaned, cok := core.SanitizeExtraArgs(userExtra); errMsg == "" {
		errMsg = pick(!ok, l10n.TR("services.params.err.extra_args"), pick(len(userExtra) > 0 && (!cok || pick(s.remoteView(), core.HasForbiddenRemoteExtraArgs(cleaned), core.HasForbiddenStandaloneExtraArgs(cleaned))), l10n.TR("services.params.err.extra_network_flags"), ""))
	}
	if errMsg != "" {
		return core.StandaloneStartRequest{}, errMsg
	}
	formal, extra := normalizeFormalMLX(fam, st.formal, drawerRunParams(st, userExtra).ComposeExtraArgs(fam))
	return core.StandaloneStartRequest{PresetName: strings.TrimSpace(st.presetChoice), Model: st.model, Engine: st.engine, ContextSize: ctxVal, Port: deref(portPtr), LANAccess: st.lanAccess, GPULayers: gpuLayers, Threads: threads, ExtraArgs: extra, Formal: formal}, ""
}
func (s *viewState) saveServicePresetWithName(req core.StandaloneStartRequest, presetName string) bool {
	formal, extra := normalizeFormalMLX(s.serviceParamsEngineFamily(req.Engine), req.Formal, append([]string(nil), req.ExtraArgs...))
	preset := core.ServicePreset{PresetName: strings.TrimSpace(presetName), Model: req.Model, Engine: req.Engine, Port: req.Port, LANAccess: req.LANAccess, ContextSize: req.ContextSize, GPULayers: cloneIntPtrUI(req.GPULayers), Threads: cloneIntPtrUI(req.Threads), ExtraArgs: extra, Formal: formal}
	if s.service == nil {
		s.upsertActiveRecentServiceLocal(preset)
	} else if err := s.service.SaveNodeServicePreset(s.activeNodeID(), preset); err != nil {
		apiErr := asApiErr(err)
		s.serviceParams.saveError = pick(apiErr != nil, resolveErrorHeadlineText(apiErr), l10n.TR("services.params.toast.save_failed"))
		s.enqueueErrorToast(l10n.TR("services.params.toast.save_failed"))
		return false
	} else {
		s.refreshActiveRecentServicesCache()
		s.bumpServiceSnapshotSeq()
	}
	s.serviceParams.saveError, s.serviceParams.presetChoice = "", preset.PresetName
	s.enqueueStatusToast(l10n.TR("services.params.toast.saved"))
	return true
}
func parseTuningOpts(st *serviceParamsDrawerState, spec, defOpt string) (out []selectOpt) {
	for _, e := range strings.Split(spec, "|") {
		v, l, _ := strings.Cut(e, "=")
		out = append(out, selectOpt{Value: pick(v == "$f16", pick(st.kvCacheType == "f16", "f16", ""), v), Label: pick(l == "$def", defOpt, pick(strings.HasPrefix(l, "@"), tr(strings.TrimPrefix(l, "@")), l))})
	}
	return
}

func (s *viewState) serviceParamsDrawer() {
	st := &s.serviceParams
	var modelAsset core.ModelAsset
	var req core.StandaloneStartRequest
	var hasModel, valid, canStart bool
	twoCol := func(fn func()) {
		ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.Columns(style.Repeat(contentColumns(210, 2), style.Fr(1))), style.Gap(design.TokensOf().Space.Rel.Tight)).Children(fn)
	}
	submit := func(launch bool) func() {
		return func() {
			if r, err := s.parseServiceParamsRequest(modelAsset, hasModel); err == "" && launch {
				st.saveError = ""
				s.launchOrRestartService(r, pick(st.mode == serviceParamsModeRunning, st.serviceID, ""))
			} else if err == "" {
				st.open = !s.saveServicePresetWithName(r, st.presetChoice)
			}
			s.notify()
		}
	}
	drawer(&st.open, drawerOptions{
		Title: tr(pick(st.mode == serviceParamsModePreset, "services.params.title.preset", pick(st.mode == serviceParamsModeRunning, "services.params.title.running", "common.action.start_model_service"))),
		Width: currentTheme().Space(142), ScrollKey: "service-params-scroll",
		HeaderTools: func() {
			if fn := s.drawerMemoryRefreshAction(); fn != nil {
				cardGhostIconButton(remixicon.RefreshCw, tr("services.params.memory.refresh")).OnClick(func() { fn(); s.notify() })
			}
			cardGhostIconButton(remixicon.Copy, tr("services.params.cmd_copy")).OnClick(func() { s.copyUsageText(s.buildServiceParamsCommandPreview(modelAsset, hasModel, req)) })
		},
		Footer: func() {
			outlineButton(tr("common.cancel")).OnClick(func() { st.open = false; s.notify() })
			outlineButton(tr("services.params.action.save_only")).Disabled(!valid).OnClick(submit(false))
			primaryButton(tr(pick(st.mode == serviceParamsModeRunning, "services.params.action.save_restart", "common.action.start_service"))).Disabled(!canStart).OnClick(submit(true))
		},
	}, func(_ ui.Element) {
		t := design.TokensOf()
		if !s.remoteView() {
			s.verifyTaskEngines()
		}
		engineOpts := s.availableStandaloneEngineOptions()
		if m, ok := s.findModelAsset(st.model); st.mode == serviceParamsModePreset && ok && m.Available {
			engineOpts = s.standaloneEngineOptions(m)
		}
		revDescField := func(k string, show bool, lk, dk string, v *string) {
			collapseReveal(k, show, t.Space.Rel.Atomic, func() { field(tr(lk), v).Description(tr(dk)) })
		}
		vStack(t.Space.Rel.Section, func() {
			var valErr string
			vStack(t.Space.Rel.Group, func() {
				modelFact := factGridItem{Label: tr("common.model"), Value: st.model, SingleLine: true, FullWidth: st.mode == serviceParamsModePreset, Leading: func() { renderBrandModelIcon(s.modelIconHint(st.model), 14) }}
				if st.mode == serviceParamsModeRunning {
					ui.Box().Key("service-params-cascade").Style(style.Width(style.Fill), style.MinWidth(0), sizeHeightTransition()).Children(func() {
						factGridWell([]factGridItem{{Label: tr("common.engine"), Value: st.engine, SingleLine: true, Leading: func() { renderBrandEngineIcon(s.engineIconHint(st.engine), 14, t.Color.FgPrimary) }}, modelFact}, factGridOptions{MaxCols: 2, MinColWidth: 180})
					})
				} else {
					warn := func(k, m, lbl string, ic func() *ui.SVG, fn func()) {
						noticeBanner(noticeBannerOptions{Key: k, Kind: design.StateWarning, Size: bannerCompact, Message: m, Actions: func() {
							pick(ic == nil, func() ui.Element { return sizedButton(design.ButtonOutline, design.SizeSM, lbl) }, func() ui.Element {
								return sizedIconLabelButton(design.ButtonOutline, design.SizeSM, buttonIconLeading, ic, lbl)
							})().OnClick(func() { st.open = false; fn(); s.notify() })
						}})
					}
					svcFillCol("service-params-cascade", t.Space.Rel.Tight, func() {
						if len(engineOpts) == 0 {
							st.engine = ""
							if !s.remoteView() && s.checks.Checking > 0 {
								prettyText(trf("dashboard.candidate.verifying_engines", "count", s.checks.Checking)).Style(style.TextColor(style.Palette.TextMuted))
							} else if s.remoteView() || !s.engineVerifyPending {
								warn("service-params-no-engine", tr("models.serve.drawer.no_engine"), tr("services.params.go_engines"), nil, func() { s.navigateTo("engines", "") })
							}
							return
						}
						if !hasSelectOption(engineOpts, st.engine) {
							st.engine = cmp.Or(s.defaultServiceEngineChoice(engineOpts), engineOpts[0].Value)
						}
						fmtHint := tr(cmp.Or(engineFamilyFormatKeys[strings.TrimSpace(s.serviceParamsEngineFamily(st.engine))], "services.params.format.gguf"))
						s.engineSelectField("service-params-engine-select", tr("common.engine"), fmtHint, &st.engine, engineOpts)
						if st.mode == serviceParamsModePreset {
							factGrid([]factGridItem{modelFact}, factGridOptions{MaxCols: 2, MinColWidth: 180})
							return
						}
						models := s.compatibleModelsForStandaloneEngine(st.engine)
						if len(models) == 0 {
							st.model = ""
							warn("service-params-no-compat-models", trf("services.params.no_compat_models", "format", fmtHint), tr("downloads.action.download_compatible_models"), remixicon.Download, func() { s.browseModelsForEngine(st.engine, s.modelsReturnToServiceDrawer()) })
							return
						}
						modelOpts := filterMap(models, func(m core.ModelAsset) (selectOpt, bool) { return selectOpt{Value: m.Name, Label: modelLabel(m)}, true })
						if !hasSelectOption(modelOpts, st.model) {
							st.model = models[max(0, slices.IndexFunc(models, func(m core.ModelAsset) bool { return m.Name == s.model }))].Name
						}
						parts := []string{pick(len(modelOpts) == 1, tr("services.params.compat_models_one"), trf("services.params.compat_models_many", "count", strconv.Itoa(len(modelOpts))))}
						if m, ok := s.findModelAsset(st.model); ok {
							parts = appendNonEmpty(parts, pick(deref(m.EffectiveMemoryBytes()) > 0, strconv.FormatFloat(float64(deref(m.EffectiveMemoryBytes()))/uiBytesPerGiB, 'f', 1, 64)+" GiB", ""), pick(deref(m.ContextLength) > 0, l10n.TRf("models.serve.drawer.context_limit", "limit", formatContextTokens(deref(m.ContextLength))), ""))
						}
						s.modelSelectField("service-params-model-select", tr("common.model"), joinParts(parts), &st.model, modelOpts)
					})
				}
				modelAsset, hasModel = s.findModelAsset(st.model)
				hasModel = hasModel && modelAsset.Available
				compactNoticeReveal("service-params-model-missing", st.mode != serviceParamsModeNew && st.model != "" && !hasModel, t.Space.Rel.Atomic, design.StateWarning, tr("services.params.model_missing"))
				if key := st.engine + "\x00" + st.model; st.engine != "" && st.model != "" && key != st.lastLookupKey {
					s.applyPresetForSelection(st.model, st.engine)
				}
				req, valErr = s.parseServiceParamsRequest(modelAsset, hasModel)
				collapseReveal("service-params-preset-bar", hasModel && st.engine != "", t.Space.Rel.Atomic, func() {
					ps := s.lookupServicePresets(st.model, st.engine)
					opts := append([]selectOpt{{Value: "", Label: tr("services.params.preset.default")}}, filterMap(ps, func(p core.ServicePreset) (selectOpt, bool) {
						n := strings.TrimSpace(p.PresetName)
						return selectOpt{Value: n, Label: n}, n != ""
					})...)
					if ch := strings.TrimSpace(st.presetChoice); ch != "" && !hasSelectOption(opts, ch) {
						opts, st.presetChoice = append(opts, selectOpt{Value: ch, Label: ch}), ch
					} else if !hasSelectOption(opts, st.presetChoice) {
						st.presetChoice = ""
					}
					bindSignal(&st.presetChoice, true, func(choice string) {
						if p, ok := findFirst(ps, func(p core.ServicePreset) bool { return strings.TrimSpace(p.PresetName) == choice }); ok {
							s.populateServiceParamsFromPreset(p)
							st.presetChoice = choice
						} else {
							s.resetServiceParamsToDefault()
						}
					})
					vStack(t.Space.Rel.Atomic, func() {
						ui.Row().Style(style.Width(style.Fill), style.Align(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() { selectField(tr("services.params.preset.label"), "", &st.presetChoice, opts) })
							svcActionRow(false, t.Space.Rel.Atomic, func() {
								outlineIconButton(remixicon.Plus, tr("services.params.preset.save_as")).OnClick(func() { st.savingNamedPreset = !st.savingNamedPreset; s.notify() })
								outlineIconButton(remixicon.RotateCw, tr("services.params.action.reset_defaults")).OnClick(func() { s.resetServiceParamsToDefault(); s.notify() })
							})
						})
						collapseReveal("service-params-save-named", st.savingNamedPreset, t.Space.Rel.Atomic, func() {
							draftSig := bindSignal(&st.namedPresetDraft, false)
							saveNamed := func() {
								if r, err := s.parseServiceParamsRequest(modelAsset, hasModel); valErr == "" && err == "" && strings.TrimSpace(draftSig.Peek()) != "" && s.saveServicePresetWithName(r, draftSig.Peek()) {
									st.savingNamedPreset, st.namedPresetDraft = false, ""
								}
								s.notify()
							}
							hRow(t.Space.Rel.Tight, func() {
								studioTextBox(&st.namedPresetDraft, design.TextBoxOptions{Placeholder: tr("services.params.preset.name_placeholder"), OnSubmit: saveNamed}).Key("service-params-named-preset").Style(style.Grow(1), style.MinWidth(0)).Label(tr("common.preset_name"))
								sizedButton(design.ButtonSecondary, design.SizeMD, tr("common.save")).Disabled(func() bool { return valErr != "" || strings.TrimSpace(draftSig.Get()) == "" }).OnClick(saveNamed)
							})
						})
					}).Key("service-params-preset-bar-box")
				})
				req.PresetName = strings.TrimSpace(st.presetChoice)
			})
			cardDivider()
			vStack(t.Space.Rel.Group, func() {
				bindSignal(&st.tier, true, s.applyServiceParamsTier)
				vStack(t.Space.Rel.Atomic, func() {
					hRow(t.Space.Rel.Tight, func() {
						secondaryCaption(tr("services.params.tier.label")).Style(style.FontWeight(500), style.NoShrink(true), style.SingleLine(true))
						svcOptBadge(st.tier == serviceParamsTierCustom, tr("common.custom"), design.StateNeutral, badgeSoft)
					}).Style(style.MinHeight(badgeRowMinHeight()))
					segmentedControlNoClamp("service-params-tier", tr("services.params.tier.label"), &st.tier, parseTuningOpts(st, serviceParamsTierBalanced+"=@services.params.tier.balanced|"+serviceParamsTierMemory+"=@services.params.tier.memory|"+serviceParamsTierThroughput+"=@services.params.tier.throughput", "")).Style(style.AlignSelf(style.Start))
				})
				ctxHint := pick(hasModel && deref(modelAsset.ContextLength) > 0, trf("models.serve.drawer.context_limit", "limit", formatContextTokens(deref(modelAsset.ContextLength))), "")
				bindSignal(&st.contextPreset, true, func(string) { st.tier = serviceParamsTierCustom })
				twoCol(func() {
					selectFieldStableHint(tr("common.context_length"), ctxHint, &st.contextPreset, standaloneContextOptions(modelAsset))
					ph := tr("services.params.port_placeholder")
					ui.Field(tr("services.params.port_label"), func() { studioTextBox(&st.portText, design.TextBoxOptions{Placeholder: ph}) }).Description(tr("services.params.port_desc"))
				})
				collapseReveal("service-params-custom-ctx", st.contextPreset == standaloneCustomContext, t.Space.Rel.Atomic, func() { field(tr("models.serve.drawer.context_custom_label"), &st.customContext) })
				vStack(t.Space.Rel.Atomic, func() {
					labeledCheckboxRow(tr("services.params.lan_label"), tr("services.params.lan_desc"), &st.lanAccess)
					compactNoticeReveal("service-params-lan-warn", st.lanAccess, t.Space.Rel.Atomic, design.StateWarning, tr("services.params.lan_warning"))
				})
			})
			fam, fields := s.serviceParamsEngineFamily(st.engine), []tuningField{
				{"llama-cpp", "services.params.kv_cache_label", "", "-ctk -ctv --cache-type-k --cache-type-v --kv-cache-dtype", "$f16=@services.params.kv_f16|q8_0=@services.params.kv_q8|q4_0=@services.params.kv_q4", 'S', &st.kvCacheType, nil},
				{"llama-cpp", "services.params.gpu_layers_label", "", "-ngl --gpu-layers --n-gpu-layers", "default=$def|all=@services.params.gpu_all|cpu=@services.params.gpu_cpu|custom=@services.params.gpu_custom", 'S', &st.gpuOffloadMode, nil},
				{"llama-cpp", "common.max_concurrency", "", "-np --parallel --max-num-seqs --max-concurrent-requests", "=@services.params.parallel_1|2=2|4=@services.params.parallel_4", 'S', &st.parallelSlots, nil},
				{"llama-cpp", "common.flash_attn", "services.params.flash_attn_desc", "-fa --flash-attn", "", 'T', nil, &st.flashAttn},
				{"llama-cpp", "services.params.threads_label", "", "-t --threads", "", 'C', nil, nil},
				{"vllm", "services.params.vllm_mem_label", "", "--gpu-memory-utilization", "=$def|0.85=85%|0.90=90%|0.95=95%", 'G', &st.vllmMemUtil, nil},
				{"vllm", "services.params.vllm_tp_label", "", "-tp --tensor-parallel-size", "=@services.params.vllm_tp_1|2=@services.params.vllm_tp_2|4=@services.params.vllm_tp_4", 'G', &st.vllmTP, nil},
				{"vllm", "services.params.kv_cache_label", "", "", "=$def|fp8=@services.params.kv_fp8", 'G', &st.vllmKVDtype, nil},
				{"vllm", "common.max_concurrency", "", "", "=$def|16=16|64=64|256=256", 'G', &st.vllmMaxSeqs, nil},
				{"mlx-lm", "services.params.mlx_max_tokens_label", "", "--max-tokens", "=$def|4096=4K|8192=8K|16384=16K", 'G', &st.mlxMaxTokens, nil},
				{"omlx", "common.max_concurrency", "", "", "=$def|1=1|4=4|8=8|16=16", 'G', &st.omlxMaxConc, nil},
				{"omlx", "services.params.omlx_mem_guard_label", "", "--memory-guard", "=$def|safe=@services.params.omlx_mem_guard_safe|balanced=@services.params.omlx_mem_guard_balanced|aggressive=@services.params.omlx_mem_guard_aggressive", 'G', &st.omlxMemGuard, nil},
				{"omlx", "services.params.omlx_hot_cache_label", "", "--hot-cache-max-size", "=$def|2GB=2GB|4GB=4GB|8GB=8GB|16GB=16GB", 'G', &st.omlxHotCache, nil},
				{"omlx", "services.params.omlx_ssd_cache_label", "", "--paged-ssd-cache-max-size", "=$def|0=@services.params.omlx_ssd_cache_off|10GB=10GB|20GB=20GB|50GB=50GB", 'G', &st.omlxSSDCache, nil},
				{"omlx", "services.params.omlx_no_cache_label", "services.params.omlx_no_cache_desc", "--no-cache", "", 'T', nil, &st.omlxNoCache},
			}
			userExtra, _ := splitExtraArgs(st.extraArgsText)
			budget, wGB, kvGB := s.estimateLocalMemoryBudgetWithFactor(st.model, st.engine, defaultServiceContextSize(req.ContextSize), req.GPULayers, core.ExtraArgsKVFactor(fam, drawerRunParams(st, userExtra).ComposeExtraArgs(fam)))
			budget.Known = budget.Known && hasModel
			s.serviceMemoryBudgetBarWithOptions(budget, serviceMemoryBarOptions{wGB, kvGB, fam == "llama-cpp" || fam == "vllm", engineSupportsContextTuning(fam) && wGB <= budget.RemainingGB+1e-6, nil})
			tuning := inferyard.TuningSpecOf(fam)
			collapseReveal("service-engine-tuning", tuning.Supported && !(tuning.HideInFormalMode && st.formal), t.Space.Rel.Group, func() {
				cardDivider()
				svcFillCol("service-engine-tuning-card", t.Space.Rel.Tight, func() {
					balancedText(tr(cmp.Or(tuning.SectionTitleKey, "services.params.tuning.llama_title"))).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgPrimary))
					tf, defOpt := pick(fam == "vllm" || fam == "omlx" || fam == "mlx-lm", fam, "llama-cpp"), tr("services.params.opt.engine_default")
					if off := cmp.Or(gpuLayersToOffload[strings.TrimSpace(st.gpuLayersText)], "custom"); tf == "llama-cpp" && (st.gpuOffloadMode != "custom" || off != "default") {
						st.gpuOffloadMode = off
					}
					emit := func(want byte) {
						for _, f := range fields {
							if f.family == tf && f.kind != 'C' && (want == 0 || f.kind == want) {
								if f.flag != nil {
									bindSignal(f.flag, true, func(bool) { st.tier = serviceParamsTierCustom })
									labeledCheckboxRow(tr(f.label), tr(f.desc), f.flag)
								} else {
									bindSignal(f.str, true, func(next string) {
										st.tier = serviceParamsTierCustom
										if f.str == &st.gpuOffloadMode {
											st.gpuOffloadMode, st.gpuLayersText = next, pick(next != "custom", gpuOffloadToLayers[next], pick(gpuLayersToOffload[st.gpuLayersText] != "", "32", st.gpuLayersText))
										}
									})
									if f.kind == 'S' {
										selectField(tr(f.label), "", f.str, parseTuningOpts(st, f.opts, defOpt))
									} else {
										segmentedField(tr(f.label), "", f.str, parseTuningOpts(st, f.opts, defOpt))
									}
								}
							}
						}
					}
					if tf == "llama-cpp" {
						twoCol(func() { emit('S') })
						emit('T')
						revDescField("service-params-gpu-custom", st.gpuOffloadMode == "custom", "services.params.gpu_custom_layers_label", "services.params.gpu_layers_desc", &st.gpuLayersText)
					} else {
						vStack(t.Space.Rel.Tight, func() { emit(0) })
					}
				})
			})
			cardDivider()
			vStack(t.Space.Rel.Group, func() {
				design.FoldKeyed("service-params-advanced", tr("services.params.advanced_fold"), func() {
					vStack(t.Space.Rel.Group, func() {
						revDescField("service-params-threads", fam == "" || fam == "llama-cpp", "services.params.threads_label", "services.params.threads_desc", &st.threadsText)
						ui.Field(tr("services.params.extra_args_label"), func() { studioTextBox(&st.extraArgsText, design.TextBoxOptions{Placeholder: "--temp 0.6"}) }).Description(tr("services.params.extra_args_desc"))
					})
				})
				sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
					svcShellLabel(tr("services.params.cmd_preview_label"))
					ui.ScrollView().Key("service-params-cmd-scroll").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(64), style.MaxHeight(104), style.PaddingEnd(scrollbarGutter), sizeHeightTransition()).Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
							ui.Text(s.buildServiceParamsCommandPreview(modelAsset, hasModel, req)).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0)).Selectable()
						})
					})
				}).Key("service-params-cmd-preview")
				conflicts := filterMap(fields, func(f tuningField) (string, bool) {
					return l10n.TR(f.label), slices.ContainsFunc(userExtra, func(tok string) bool { return slices.Contains(strings.Fields(f.flags), strings.Split(tok, "=")[0]) })
				})
				memErr := pick(hasModel && !budget.Known, s.standaloneMemoryShortfall(modelAsset), "")
				compactNoticeReveal("service-params-conflicts", len(conflicts) > 0, t.Space.Rel.Atomic, design.StateWarning, trf("services.params.conflict_warning", "fields", strings.Join(conflicts, " / ")))
				compactNoticeReveal("service-params-validation", valErr != "", t.Space.Rel.Atomic, design.StateWarning, valErr)
				compactNoticeReveal("service-params-mem-err", memErr != "", t.Space.Rel.Atomic, design.StateWarning, memErr)
				compactNoticeReveal("service-params-save-err", st.saveError != "", t.Space.Rel.Atomic, design.StateDanger, st.saveError)
				engAsset, hasEng := s.findEngineAsset(st.engine)
				valid = valErr == "" && hasModel && (!hasEng || s.compatibleStandaloneEngine(modelAsset, engAsset)) && st.model != "" && st.engine != "" && hasSelectOption(engineOpts, st.engine)
				canStart = valid && (!budget.Known || budget.Enough) && memErr == "" && !s.standalone.isPreparing(st.model) && s.activeCanLaunchService()
			})
		})
	})
}

func presetMatchesServiceState(p core.ServicePreset, st core.EngineState, requestedPort int) bool {
	if strings.TrimSpace(st.Family) == "mlx-lm" && len(st.Command) > 1 && p.Formal != preparation.IsFormalMLXArgv(st.Command) {
		return false
	}
	eq := func(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	return defaultServiceContextSize(p.ContextSize) == defaultServiceContextSize(st.ContextSize) && p.Port == requestedPort && p.LANAccess == st.LANAccess && eq(p.GPULayers, st.GPULayers) && eq(p.Threads, st.Threads) && slices.Equal(p.ExtraArgs, st.ExtraArgs)
}
func stripTierManagedExtraArgs(family, tier, rawExtra string) string {
	toks, ok := splitExtraArgs(rawExtra)
	cleaned, cok := core.SanitizeExtraArgs(toks)
	if kept := core.StripTierManagedArgs(family, tier, cleaned); ok && cok && len(toks) > 0 && !slices.Equal(kept, cleaned) {
		return formatCommand(kept, 2, false)
	}
	return rawExtra
}

func buildLlamaPreviewTokens(p previewTokenArgs) []string {
	localInst := p.hasEng && p.engAsset.Kind == "local_installation"
	toks := []string{pick(p.hasEng && !localInst && strings.TrimSpace(p.engAsset.Path) != "", p.engAsset.Path, "llama-server"), "-m", p.modelArg}
	if p.hasModel {
		for _, ple := range config.ResolveModelCompanions(p.modelAsset.Path).PLEPaths {
			toks = append(toks, "--ple", ple)
		}
	}
	toks = append(appendNonEmpty(append(toks, "--n-gpu-layers", pick(p.req.GPULayers != nil, formatOptInt(p.req.GPULayers), "99"), "-c", p.ctxVal, "--metrics"), pick(!localInst, "--jinja", "")), "--alias", p.servedName)
	return append(append(toks, pick(p.req.Threads != nil, []string{"--threads", formatOptInt(p.req.Threads)}, nil)...), "--host", p.host, "--port", p.portStr)
}

func (s *viewState) buildServiceParamsCommandPreview(model core.ModelAsset, hasModel bool, req core.StandaloneStartRequest) string {
	st, fam := &s.serviceParams, s.serviceParamsEngineFamily(s.serviceParams.engine)
	engAsset, hasEng := s.findEngineAsset(st.engine)
	modelArg, portStr, servedName := cmp.Or(pick(hasModel, strings.TrimSpace(model.Path), ""), st.model, previewModelSentinel), previewAutoPortSentinel, ""
	if svc, ok := s.findManagedServiceByID(st.serviceID); st.mode == serviceParamsModeRunning && ok {
		portStr, servedName = pick(svc.Port > 0, strconv.Itoa(svc.Port), portStr), pick(svc.ModelName == st.model, strings.TrimSpace(svc.ServedModel), "")
	}
	rawP := strings.TrimSpace(st.portText)
	portStr = cmp.Or(pick(req.Port > 0, strconv.Itoa(req.Port), ""), pick(rawP != "0", rawP, ""), portStr)
	if servedName == "" {
		base := pick(modelArg == previewModelSentinel, "", remotePathBase(modelArg))
		ext := filepath.Ext(base)
		base = pick(strings.EqualFold(ext, ".gguf") || strings.EqualFold(ext, ".ninfer"), base[:len(base)-len(ext)], base)
		servedName = pick(base == "" || base == "." || base == "/" || base == string(filepath.Separator), "model", base)
	}
	p := previewTokenArgs{modelArg, servedName, strconv.FormatInt(defaultServiceContextSize(req.ContextSize), 10), pick(st.lanAccess, "0.0.0.0", "127.0.0.1"), portStr, model, engAsset, hasModel, hasEng, req}
	strataToks := []string{"python", "serve/server.py", "--engine", "strata", "--config", previewStrataConfigSentinel}
	tokens := map[string][]string{
		"vllm":       {"python", "-m", "vllm.entrypoints.openai.api_server", "--model", p.modelArg, "--max-model-len", p.ctxVal, "--gpu-memory-utilization", "0.40", "--served-model-name", p.servedName},
		"omlx":       {"omlx", "serve", "--model-dir", p.modelArg},
		"polystrata": strataToks, "strata": strataToks,
		"ninfer": {pick(hasEng && engAsset.Kind != "local_installation" && strings.TrimSpace(engAsset.Path) != "", engAsset.Path, "ninfer-kvmem-server"), p.modelArg, "--max-context", p.ctxVal, "--model-id", p.servedName, "--kv-dtype", "int8"},
	}[fam]
	if tokens == nil && fam == "mlx-lm" {
		if p.req.Formal {
			tokens = []string{"python", "mlx_server.py", "--model", p.modelArg, "--max-model-len", p.ctxVal, "--served-model-name", p.servedName}
		} else {
			vlm := engines.ModelNeedsMLXVLMByMeta("", cmp.Or(pick(hasModel, strings.TrimSpace(model.Name), ""), req.Model), pick(hasModel, strings.TrimSpace(model.Architecture), ""))
			if _, _, ok := engines.ReadDirectoryModelType(p.modelArg); p.modelArg != "" && p.modelArg != previewModelSentinel && ok {
				plan := engines.ResolveMLXStandaloneServer(p.modelArg, pick(hasEng, strings.TrimSpace(engAsset.Path), ""))
				vlm = plan.Module == "mlx_vlm.server" || plan.NeedsVLM
			}
			tokens = []string{"python", "-m", pick(vlm, "mlx_vlm.server", "mlx_lm.server"), "--model", p.modelArg}
		}
	} else if tokens == nil {
		tokens = buildLlamaPreviewTokens(p)
	}
	if len(tokens) >= 2 && tokens[len(tokens)-2] != "--port" {
		tokens = append(tokens, "--host", p.host, "--port", p.portStr)
	}
	userExtra, _ := splitExtraArgs(st.extraArgsText)
	if _, extra := normalizeFormalMLX(fam, req.Formal, drawerRunParams(st, userExtra).ComposeExtraArgs(fam)); len(extra) > 0 && len(tokens) > 0 {
		tokens = append([]string{tokens[0]}, core.MergeExtraFlags(fam, tokens[1:], extra)...)
	}
	return formatCommand(tokens, pick(strings.HasPrefix(strings.ToLower(nodeTargetPlatform(s.activeNode())), "windows"), 1, 0), true)
}

func formatCommand(args []string, mode int, ph bool) string { // mode: 0=posix, 1=win, 2=extraArgs
	parts := make([]string, len(args))
	for i, a := range args {
		if ph && previewPlaceholders[a] != "" {
			parts[i] = previewPlaceholders[a]
		} else if mode == 0 {
			parts[i] = pick(rePosixSafe.MatchString(a), a, "'"+strings.ReplaceAll(a, "'", `'\''`)+"'")
		} else if a != "" && !strings.ContainsAny(a, pick(mode == 2, " \t\n\r\"'", " \t\n\r\"'&|<>()^%!;,")) && !strings.HasSuffix(a, `\`) {
			parts[i] = a
		} else {
			q := `"` + reWinQuote.ReplaceAllStringFunc(a, func(m string) string {
				return pick(strings.HasSuffix(m, `"`), strings.Repeat(`\`, 2*len(m)-1)+`"`, strings.Repeat(`\`, 2*len(m)))
			}) + `"`
			parts[i] = pick(mode == 1 && strings.ContainsAny(a, `"%`), cmdMetaEscaper.Replace(q), q)
		}
	}
	return strings.Join(parts, " ")
}

func splitExtraArgs(raw string) ([]string, bool) {
	s, pos, inTok := strings.TrimSpace(raw), 0, false
	var out []string
	var cur strings.Builder
	for _, m := range reArgChunk.FindAllStringIndex(s, -1) {
		if m[0] != pos {
			return nil, false
		}
		tok := s[m[0]:m[1]]
		pos = m[1]
		if strings.ContainsAny(tok[:1], " \t\n\r") {
			out, inTok = append(out, cur.String()), false
			cur.Reset()
			continue
		}
		inTok = true
		if tok[0] == '"' {
			tok = reWinQuote.ReplaceAllStringFunc(tok[1:len(tok)-1], func(x string) string {
				return strings.Repeat(`\`, (len(x)-pick(strings.HasSuffix(x, `"`), 1, 0))/2) + pick(strings.HasSuffix(x, `"`), `"`, "")
			})
		} else if tok[0] == '\'' {
			tok = tok[1 : len(tok)-1]
		}
		cur.WriteString(tok)
	}
	return pick(pos == len(s), pick(inTok, append(out, cur.String()), out), nil), pos == len(s)
}
