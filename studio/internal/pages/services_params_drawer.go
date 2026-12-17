package pages

import (
	"cmp"
	"errors"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
	"strconv"
	"strings"
)

const (
	serviceParamsModeNew     = "new"
	serviceParamsModePreset  = "preset"
	serviceParamsModeRunning = "running"
)

type serviceParamsDrawerState struct {
	open              bool
	mode              string
	serviceID         string
	model             string
	engine            string
	lastLookupKey     string
	tier              string
	presetChoice      string
	savingNamedPreset bool
	namedPresetDraft  string
	portText          string
	lanAccess         bool
	contextPreset     string
	customContext     string
	gpuOffloadMode    string
	gpuLayersText     string
	threadsText       string
	kvCacheType       string
	flashAttn         bool
	parallelSlots     string
	vllmMemUtil       string
	vllmTP            string
	vllmKVDtype       string
	vllmMaxSeqs       string
	mlxMaxTokens      string
	omlxMaxConc       string
	omlxMemGuard      string
	omlxHotCache      string
	omlxSSDCache      string
	omlxNoCache       bool
	formal            bool
	extraArgsText     string
	saveError         string
}

func (s *viewState) openServiceParamsDrawerForNew() {
	if !s.remoteView() {
		s.verifyTaskEngines()
	}
	s.refreshDrawerMemorySnapshot()
	engineName := s.defaultServiceEngineChoice()
	modelName := s.defaultServiceModelForEngine(engineName)
	if modelName == "" && engineName == "" {
		modelName = s.defaultServiceModelName()
		engineName = s.defaultServiceEngineForModel(modelName)
	}
	s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: engineName, model: modelName}
	s.applyPresetForSelection(modelName, engineName)
}

func (s *viewState) openServiceParamsDrawerForPreset(preset core.ServicePreset) {
	s.refreshDrawerMemorySnapshot()
	s.serviceParams = serviceParamsDrawerState{
		open: true, mode: serviceParamsModePreset, model: preset.Model, engine: preset.Engine, presetChoice: preset.PresetName,
	}
	s.populateServiceParamsFromPreset(preset)
	s.serviceParams.lastLookupKey = preset.Engine + "\x00" + preset.Model
}

func (s *viewState) openServiceParamsDrawerForService(st core.EngineState) {
	s.refreshDrawerMemorySnapshot()
	modelName := strings.TrimSpace(st.ModelName)
	if modelName == "" {
		if m, ok := s.headerStandaloneModel(); ok {
			modelName = m.Name
		} else {
			modelName = displayName(st.Model)
		}
	}
	engineName := cmp.Or(strings.TrimSpace(st.EngineName), s.defaultServiceEngineForModel(modelName))
	requestedPort := st.RequestedPort
	if requestedPort == 0 && st.Origin != core.EngineOriginStandalone {
		if saved, ok := s.lookupServicePreset(modelName, engineName); ok {
			requestedPort = saved.Port
		}
	}
	presetName := strings.TrimSpace(st.PresetName)
	if presetName == "" {
		for _, p := range s.lookupServicePresets(modelName, engineName) {
			if presetMatchesServiceState(p, st, requestedPort) {
				presetName = p.PresetName
				break
			}
		}
	}
	formal := strings.TrimSpace(st.Family) == "mlx-lm" && preparation.IsFormalMLXArgv(st.Command)
	preset := core.ServicePreset{
		PresetName: presetName, Model: modelName, Engine: engineName, Port: requestedPort,
		LANAccess: st.LANAccess, ContextSize: defaultServiceContextSize(st.ContextSize),
		GPULayers: cloneIntPtrUI(st.GPULayers), Threads: cloneIntPtrUI(st.Threads),
		ExtraArgs: append([]string(nil), st.ExtraArgs...), Formal: formal,
	}
	s.serviceParams = serviceParamsDrawerState{
		open: true, mode: serviceParamsModeRunning, serviceID: st.ServiceID,
		model: modelName, engine: engineName, presetChoice: presetName,
	}
	s.populateServiceParamsFromPreset(preset)
	s.serviceParams.lastLookupKey = engineName + "\x00" + modelName
}

func (s *viewState) openServiceParamsDrawerFromExitNotice(notice core.ServiceExitNotice) {
	presetName := s.resolveExitNoticePresetName(notice)
	formal := false
	if s.serviceParamsEngineFamily(notice.Engine) == "mlx-lm" {
		for _, p := range s.lookupServicePresets(notice.Model, notice.Engine) {
			if strings.TrimSpace(p.PresetName) == presetName {
				formal = p.Formal
				break
			}
		}
	}
	s.openServiceParamsDrawerForPreset(core.ServicePreset{
		PresetName: presetName, Model: notice.Model, Engine: notice.Engine,
		Port: notice.RequestedPort, LANAccess: notice.LANAccess, ContextSize: notice.ContextSize,
		GPULayers: cloneIntPtrUI(notice.GPULayers), Threads: cloneIntPtrUI(notice.Threads),
		ExtraArgs: append([]string(nil), notice.ExtraArgs...), Formal: formal,
	})
}

func (s *viewState) defaultServiceModelName() string {
	if s.model != "" {
		if m, ok := s.findModelAsset(s.model); ok && m.Available {
			return m.Name
		}
	}
	for _, m := range s.activeRegistry().Models {
		if m.Available {
			return m.Name
		}
	}
	return ""
}

func (s *viewState) defaultServiceEngineForModel(modelName string) string {
	if m, ok := s.findModelAsset(modelName); ok {
		return s.selectedModelEngine(m, s.standaloneEngineOptions(m))
	}
	reg := s.activeRegistry()
	if s.engine != "" {
		for _, eng := range reg.Engines {
			if eng.Name == s.engine {
				return s.engine
			}
		}
	}
	ordered := orderEnginesWithinTracks(reg.Engines)
	if len(ordered) > 0 {
		return ordered[0].Name
	}
	return ""
}

func (s *viewState) lookupServicePresets(model, engine string) []core.ServicePreset {
	var out []core.ServicePreset
	for _, p := range s.activeRecentServices() {
		if p.Model == model && p.Engine == engine {
			out = append(out, p)
		}
	}
	return out
}

func (s *viewState) lookupServicePreset(model, engine string) (core.ServicePreset, bool) {
	presets := s.lookupServicePresets(model, engine)
	for _, p := range presets {
		if strings.TrimSpace(p.PresetName) == "" {
			return p, true
		}
	}
	if len(presets) > 0 {
		return presets[0], true
	}
	return core.ServicePreset{}, false
}

func (s *viewState) applyPresetForSelection(model, engine string) {
	s.serviceParams.lastLookupKey = engine + "\x00" + model
	s.serviceParams.savingNamedPreset, s.serviceParams.namedPresetDraft = false, ""
	if preset, ok := s.lookupServicePreset(model, engine); ok {
		s.serviceParams.presetChoice = preset.PresetName
		s.populateServiceParamsFromPreset(preset)
		return
	}
	s.serviceParams.presetChoice = ""
	rec := int64(8192)
	if m, ok := s.findModelAsset(model); ok {
		rec = s.recommendedStandaloneContext(m)
	}
	s.populateServiceParamsFromPreset(core.ServicePreset{Model: model, Engine: engine, ContextSize: rec})
}

func (s *viewState) populateServiceParamsFromPreset(preset core.ServicePreset) {
	st := &s.serviceParams
	st.portText = pick(preset.Port > 0, strconv.Itoa(preset.Port), "")
	st.lanAccess = preset.LANAccess
	model, hasModel := s.findModelAsset(preset.Model)
	s.setServiceContextValue(model, hasModel, defaultServiceContextSize(preset.ContextSize))
	st.gpuLayersText = formatOptInt(preset.GPULayers)
	st.gpuOffloadMode = gpuOffloadPresetFromText(st.gpuLayersText)
	st.threadsText = formatOptInt(preset.Threads)
	family := s.serviceParamsEngineFamily(preset.Engine)
	st.formal = preset.Formal && family == "mlx-lm"
	extraArgs := preset.ExtraArgs
	if st.formal {
		extraArgs = preparation.StripFormalMLXStandaloneArgs(extraArgs)
	}
	st.extraArgsText = extractStructuredTuningFromExtraArgs(st, family, extraArgs)
	st.tier = inferServiceParamsTier(st, family)
}

func formatOptInt(v *int) string {
	if v == nil {
		return ""
	}
	return strconv.Itoa(*v)
}

func parseOptIntField(raw string, minVal, maxVal int, errKey string) (*int, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, ""
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil || v < minVal || (maxVal >= minVal && v > maxVal) {
		return nil, l10n.TR(errKey)
	}
	return &v, ""
}

func (s *viewState) engineSupportsLlamaFlags(engineName string) bool {
	fam := s.serviceParamsEngineFamily(engineName)
	return fam == "" || fam == "llama-cpp"
}

func hasSelectOption(opts []design.NativeSelectOption[string], value string) bool {
	for _, opt := range opts {
		if opt.Value == value {
			return true
		}
	}
	return false
}

func (s *viewState) parseServiceParamsRequest(model core.ModelAsset, hasModel bool) (core.StandaloneStartRequest, string) {
	st := &s.serviceParams
	portPtr, errMsg := parseOptIntField(st.portText, 0, 65535, "services.params.err.port")
	if errMsg != "" {
		return core.StandaloneStartRequest{}, errMsg
	}
	port := 0
	if portPtr != nil {
		port = *portPtr
	}

	rawCtx := pick(st.contextPreset == standaloneCustomContext, strings.TrimSpace(st.customContext), st.contextPreset)
	ctxVal, err := strconv.ParseInt(rawCtx, 10, 64)
	hasLimit := hasModel && model.ContextLength != nil && *model.ContextLength > 0
	if err != nil || ctxVal <= 0 || (hasLimit && ctxVal > *model.ContextLength) {
		if hasLimit {
			return core.StandaloneStartRequest{}, l10n.TRf("models.serve.drawer.context_invalid", "limit", strconv.FormatInt(*model.ContextLength, 10))
		}
		return core.StandaloneStartRequest{}, l10n.TR("models.serve.drawer.context_invalid_nolimit")
	}

	var gpuLayers, threads *int
	if s.engineSupportsLlamaFlags(st.engine) {
		if gpuLayers, errMsg = parseOptIntField(st.gpuLayersText, -1, -2, "services.params.err.gpu_layers"); errMsg != "" {
			return core.StandaloneStartRequest{}, errMsg
		}
		if threads, errMsg = parseOptIntField(st.threadsText, 1, 0, "services.params.err.threads"); errMsg != "" {
			return core.StandaloneStartRequest{}, errMsg
		}
	}

	userExtraArgs, ok := splitExtraArgs(st.extraArgsText)
	if !ok {
		return core.StandaloneStartRequest{}, l10n.TR("services.params.err.extra_args")
	}
	if hasForbiddenExtraPrimaryFlagsForTarget(st.extraArgsText, s.remoteView()) {
		return core.StandaloneStartRequest{}, l10n.TR("services.params.err.extra_network_flags")
	}
	family := s.serviceParamsEngineFamily(st.engine)
	formal := st.formal && family == "mlx-lm"
	extraArgs := composeStructuredExtraArgs(st, family, userExtraArgs)
	if formal {
		extraArgs = preparation.StripFormalMLXStandaloneArgs(extraArgs)
	}
	return core.StandaloneStartRequest{
		PresetName: strings.TrimSpace(st.presetChoice), Model: st.model, Engine: st.engine,
		ContextSize: ctxVal, Port: port, LANAccess: st.lanAccess,
		GPULayers: gpuLayers, Threads: threads, ExtraArgs: extraArgs, Formal: formal,
	}, ""
}

func (s *viewState) saveServicePresetWithName(req core.StandaloneStartRequest, presetName string) bool {
	formal := req.Formal && s.serviceParamsEngineFamily(req.Engine) == "mlx-lm"
	extraArgs := append([]string(nil), req.ExtraArgs...)
	if formal {
		extraArgs = preparation.StripFormalMLXStandaloneArgs(extraArgs)
	}
	preset := core.ServicePreset{
		PresetName: strings.TrimSpace(presetName), Model: req.Model, Engine: req.Engine,
		Port: req.Port, LANAccess: req.LANAccess, ContextSize: req.ContextSize,
		GPULayers: cloneIntPtrUI(req.GPULayers), Threads: cloneIntPtrUI(req.Threads),
		ExtraArgs: extraArgs, Formal: formal,
	}
	finish := func() bool {
		s.serviceParams.saveError, s.serviceParams.presetChoice = "", preset.PresetName
		s.enqueueStatusToast(l10n.TR("services.params.toast.saved"))
		return true
	}
	if s.service == nil {
		s.upsertActiveRecentServiceLocal(preset)
		return finish()
	}
	if err := s.service.SaveNodeServicePreset(s.activeNodeID(), preset); err != nil {
		var apiErr *core.ApiError
		if errors.As(err, &apiErr) && apiErr != nil {
			s.serviceParams.saveError = resolveErrorHeadlineText(apiErr)
		} else {
			s.serviceParams.saveError = l10n.TR("services.params.toast.save_failed")
		}
		s.enqueueErrorToast(l10n.TR("services.params.toast.save_failed"))
		return false
	}
	s.refreshActiveRecentServicesCache()
	s.bumpServiceSnapshotSeq()
	return finish()
}

func (s *viewState) saveServicePresetFromRequest(req core.StandaloneStartRequest) bool {
	return s.saveServicePresetWithName(req, s.serviceParams.presetChoice)
}

func (s *viewState) upsertRecentServiceLocal(preset core.ServicePreset) {
	s.recentServices = upsertServicePresetSlice(s.recentServices, preset)
}
