package pages

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"time"

	"inferyard/studio/internal/core"
)

type downloadOrigin uint8

const (
	downloadOriginUnknown downloadOrigin = iota
	downloadOriginInference
	downloadOriginBenchmark
)

type downloadOriginMeta struct {
	origin downloadOrigin
	engine string
}

type downloadOriginTracker struct {
	mu      sync.Mutex
	origins map[string]downloadOriginMeta
}

func (t *downloadOriginTracker) set(taskID string, meta downloadOriginMeta) {
	id := strings.TrimSpace(taskID)
	if id == "" || meta.origin == downloadOriginUnknown {
		return
	}
	meta.engine = strings.TrimSpace(meta.engine)
	t.mu.Lock()
	if t.origins == nil {
		t.origins = map[string]downloadOriginMeta{}
	}
	t.origins[id] = meta
	t.mu.Unlock()
}

func (t *downloadOriginTracker) get(taskID string) downloadOriginMeta {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return downloadOriginMeta{}
	}
	t.mu.Lock()
	meta := t.origins[id]
	t.mu.Unlock()
	return meta
}

func (s *viewState) currentDownloadOrigin() downloadOrigin {
	if s.activeWorkspace() == workspaceBenchmark || (s.modelsReturn != nil && s.modelsReturn.page == "benchmarks") {
		return downloadOriginBenchmark
	}
	return downloadOriginInference
}

func (s *viewState) currentDownloadOriginMeta() downloadOriginMeta {
	origin := s.currentDownloadOrigin()
	engine := ""
	if origin == downloadOriginBenchmark {
		engine = cmp.Or(strings.TrimSpace(s.modelCatalog.engineName), strings.TrimSpace(s.engine))
	}
	return downloadOriginMeta{origin: origin, engine: engine}
}

func (s *viewState) recordDownloadOrigin(taskID string, origin downloadOrigin) {
	s.downloadOrigins.set(taskID, downloadOriginMeta{origin: origin})
}

func (s *viewState) recordDownloadOriginMeta(taskID string, meta downloadOriginMeta) {
	s.downloadOrigins.set(taskID, meta)
}

func (s *viewState) downloadOriginMetaForTaskID(taskID string) downloadOriginMeta {
	return s.downloadOrigins.get(taskID)
}

func (s *viewState) downloadOriginEngineForTaskID(taskID string) string {
	return s.downloadOrigins.get(taskID).engine
}

func (s *viewState) effectiveDownloadOrigin(t core.DownloadTask) downloadOrigin {
	if meta := s.downloadOrigins.get(t.TaskId); meta.origin != downloadOriginUnknown {
		return meta.origin
	}
	return s.currentDownloadOrigin()
}

// --- Models Default Tab & Focus Navigation ---

func (s *viewState) defaultModelsTabForActiveNode() int {
	return pick(len(s.activeRegistry().Models) > 0, modelsTabInstalled, modelsTabRecommended)
}

func (s *viewState) markModelsTabManual(tab int) {
	if tab < modelsTabRecommended || tab > modelsTabDownloadable {
		return
	}
	nid := s.activeNodeID()
	s.modelsTab = tab
	setMap(&s.modelsTabManual, nid, true)
	setMap(&s.modelsTabByNode, nid, tab)
	setMap(&s.modelsTabInitialized, nid, true)
}

func (s *viewState) recordProgrammaticModelsTab(tab int) {
	if tab < modelsTabRecommended || tab > modelsTabDownloadable {
		return
	}
	nid := s.activeNodeID()
	s.modelsTab = tab
	setMap(&s.modelsTabByNode, nid, tab)
	setMap(&s.modelsTabInitialized, nid, true)
}

func (s *viewState) ensureDefaultModelsTab() {
	nid := s.activeNodeID()
	if s.modelsTabManual[nid] {
		if tab, ok := s.modelsTabByNode[nid]; ok && tab >= modelsTabRecommended && tab <= modelsTabDownloadable {
			s.modelsTab = tab
		}
		return
	}
	if !s.modelsTabInitialized[nid] {
		if s.modelsTab == modelsTabRecommended {
			s.modelsTab = s.defaultModelsTabForActiveNode()
		}
		setMap(&s.modelsTabByNode, nid, s.modelsTab)
		if s.loaded || len(s.activeRegistry().Models) > 0 || s.modelsTab != modelsTabRecommended {
			setMap(&s.modelsTabInitialized, nid, true)
		}
		return
	}
	if s.modelsTab == modelsTabRecommended && len(s.activeRegistry().Models) > 0 {
		s.modelsTab = modelsTabInstalled
		setMap(&s.modelsTabByNode, nid, s.modelsTab)
	}
}

func (s *viewState) restoreOrDefaultModelsTab() {
	nid := s.activeNodeID()
	if s.modelsTabManual[nid] {
		if tab, ok := s.modelsTabByNode[nid]; ok && tab >= modelsTabRecommended && tab <= modelsTabDownloadable {
			s.modelsTab = tab
			return
		}
	}
	s.modelsTab = s.defaultModelsTabForActiveNode()
	setMap(&s.modelsTabByNode, nid, s.modelsTab)
	if s.loaded || len(s.activeRegistry().Models) > 0 {
		setMap(&s.modelsTabInitialized, nid, true)
	}
}

func (s *viewState) openInstalledModel(m core.ModelAsset) {
	s.browseInstalledModels("all", "")
	if key := installedModelKey(m); key != "|" {
		s.installedFocusModel, s.installedFocusScroll = key, true
	}
}

func (s *viewState) openInstalledModelForTask(t core.DownloadTask) {
	m, ok := s.matchRegisteredModelForTask(t)
	s.browseInstalledModels("all", "")
	if ok {
		s.installedFocusModel, s.installedFocusScroll = installedModelKey(m), true
		return
	}
	if s.service != nil {
		go s.refresh(true)
	}
}

// --- Recent Completed Model Resolution ---

func parseStudioTimestamp(raw string) time.Time {
	v := strings.TrimSpace(raw)
	if v == "" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return ts
	}
	if ts, err := time.Parse(time.RFC3339, v); err == nil {
		return ts
	}
	return time.Time{}
}

func downloadTaskDoneTime(t core.DownloadTask) time.Time {
	if t.FinishedAt != nil {
		if ts := parseStudioTimestamp(*t.FinishedAt); !ts.IsZero() {
			return ts
		}
	}
	return parseStudioTimestamp(t.StartedAt)
}

func remoteDownloadTaskDoneTime(t core.RemoteDownloadTask) time.Time {
	if t.FinishedAt != nil {
		if ts := parseStudioTimestamp(*t.FinishedAt); !ts.IsZero() {
			return ts
		}
	}
	return parseStudioTimestamp(t.StartedAt)
}

func (s *viewState) preferredReadyEngineForModel(m core.ModelAsset) (core.EngineAsset, bool) {
	if !m.Available {
		return core.EngineAsset{}, false
	}
	inv := s.modelEngineInventory(s.activeRegistry().Engines)
	ch := s.modelEngineChoices(m, inv)
	if len(ch.ready) == 0 {
		return core.EngineAsset{}, false
	}
	e, _ := s.cardEngine(m, ch)
	if e.Name == "" {
		return core.EngineAsset{}, false
	}
	return e, true
}

func (s *viewState) matchRemoteRegisteredModelForTask(t core.RemoteDownloadTask, reg core.Registry) (core.ModelAsset, bool) {
	src := strings.TrimSpace(t.SourceURL)
	title := strings.TrimSpace(t.Title)
	outPath := cleanMatchPath(t.OutPath)
	return findFirstMatch(reg.Models,
		func(m core.ModelAsset) bool { return m.Available && outPath != "" && cleanMatchPath(m.Path) == outPath },
		func(m core.ModelAsset) bool { return m.Available && src != "" && strings.TrimSpace(m.SourceURL) == src },
		func(m core.ModelAsset) bool { return m.Available && title != "" && strings.EqualFold(strings.TrimSpace(m.Name), title) },
	)
}

func (s *viewState) latestCompletedModelForActiveNode() (core.ModelAsset, time.Time, bool) {
	if s.remoteView() {
		node := s.activeNode()
		reg := s.activeRegistry()
		var best core.ModelAsset
		var bestAt time.Time
		bestIdx := -1
		for i, t := range node.Downloads {
			if t.State != "done" || mdlIsEngineTaskKind(t.Kind) {
				continue
			}
			m, ok := s.matchRemoteRegisteredModelForTask(t, reg)
			if !ok || !m.Available {
				continue
			}
			ts := remoteDownloadTaskDoneTime(t)
			if bestIdx < 0 || ts.After(bestAt) || (ts.Equal(bestAt) && i > bestIdx) {
				best, bestAt, bestIdx = m, ts, i
			}
		}
		return best, bestAt, bestIdx >= 0
	}
	var best core.ModelAsset
	var bestAt time.Time
	bestIdx := -1
	for i, t := range s.downloads {
		if t.State != "done" || core.IsEngineDownloadKind(t.Kind) {
			continue
		}
		m, ok := s.matchRegisteredModelForTask(t)
		if !ok || !m.Available {
			continue
		}
		ts := downloadTaskDoneTime(t)
		if bestIdx < 0 || ts.After(bestAt) || (ts.Equal(bestAt) && i > bestIdx) {
			best, bestAt, bestIdx = m, ts, i
		}
	}
	return best, bestAt, bestIdx >= 0
}

func (s *viewState) latestCompletedLaunchableModel() (core.ModelAsset, core.EngineAsset, bool) {
	if s.remoteView() {
		node := s.activeNode()
		reg := s.activeRegistry()
		var bestM core.ModelAsset
		var bestE core.EngineAsset
		var bestAt time.Time
		bestIdx := -1
		for i, t := range node.Downloads {
			if t.State != "done" || mdlIsEngineTaskKind(t.Kind) {
				continue
			}
			m, ok := s.matchRemoteRegisteredModelForTask(t, reg)
			if !ok || !m.Available {
				continue
			}
			eng, okE := s.preferredReadyEngineForModel(m)
			if !okE {
				continue
			}
			ts := remoteDownloadTaskDoneTime(t)
			if bestIdx < 0 || ts.After(bestAt) || (ts.Equal(bestAt) && i > bestIdx) {
				bestM, bestE, bestAt, bestIdx = m, eng, ts, i
			}
		}
		return bestM, bestE, bestIdx >= 0
	}
	var bestM core.ModelAsset
	var bestE core.EngineAsset
	var bestAt time.Time
	bestIdx := -1
	for i, t := range s.downloads {
		if t.State != "done" || core.IsEngineDownloadKind(t.Kind) {
			continue
		}
		m, ok := s.matchRegisteredModelForTask(t)
		if !ok || !m.Available {
			continue
		}
		eng, okE := s.preferredReadyEngineForModel(m)
		if !okE {
			continue
		}
		ts := downloadTaskDoneTime(t)
		if bestIdx < 0 || ts.After(bestAt) || (ts.Equal(bestAt) && i > bestIdx) {
			bestM, bestE, bestAt, bestIdx = m, eng, ts, i
		}
	}
	return bestM, bestE, bestIdx >= 0
}

// --- Dual-Layer Memory Assessment & Runnable-First Default Model Helpers ---

func (s *viewState) activeDeviceMemoryCapturedAt(forceHost bool) *string {
	hw := s.localHardwareMemoryBudget(forceHost)
	dev := s.activeDevice()
	return pick(hw.UsingHostPool && dev.HostMemoryCapturedAt != nil, dev.HostMemoryCapturedAt, dev.CapturedAt)
}

func (s *viewState) activeManagedServicesWithMemory() []core.EngineState {
	raw := s.activeManagedServices()
	if len(raw) == 0 {
		return nil
	}
	out := make([]core.EngineState, len(raw))
	for i, st := range raw {
		if st.EstimatedMemoryGB <= 0 && (st.RuntimeMemoryGB == nil || *st.RuntimeMemoryGB <= 0) {
			if m, ok := s.findModelAsset(cmp.Or(strings.TrimSpace(st.ModelName), displayName(st.Model))); ok {
				if _, _, est, okEst := core.EstimateModelAssetMemory(m, cmp.Or(st.Family, "llama-cpp"), defaultServiceContextSize(st.ContextSize), 1.0); okEst && est > 0 {
					st.EstimatedMemoryGB = est
				}
			}
		}
		out[i] = st
	}
	return out
}

func (s *viewState) assessDualLayerMemoryFor(
	m core.ModelAsset,
	engineName string,
	contextSize int64,
	gpuLayers *int,
	extraArgs []string,
	excludeServiceID string,
) core.DualLayerMemoryAssessment {
	dev := s.activeDevice()
	fam := s.serviceParamsEngineFamily(engineName)
	svcs := s.activeManagedServicesWithMemory()
	capturedAt := s.activeDeviceMemoryCapturedAt(gpuLayers != nil && *gpuLayers == 0)
	assess := core.AssessDualLayerMemory(dev.Snapshot, capturedAt, svcs, m, fam, defaultServiceContextSize(contextSize), gpuLayers, extraArgs, excludeServiceID)
	if !assess.Live.Known && !s.remoteView() && s.memorySummary.Known {
		kvFactor := core.ExtraArgsKVFactor(fam, extraArgs)
		b, wGB, kvGB := s.modelMemoryBudget(m.EffectiveMemoryBytes(), m.Name, engineName, defaultServiceContextSize(contextSize), gpuLayers, kvFactor)
		if b.Known {
			capGB := b.AvailableGB
			if capGB <= 0 {
				capGB = b.TotalGB
			}
			hwStatus, hwFits := core.HardwareFitFits, true
			switch {
			case capGB > 0 && b.EstimatedGB > capGB+1e-6:
				hwStatus, hwFits = core.HardwareFitExceeds, false
			case capGB > 0 && b.EstimatedGB/capGB >= 0.85:
				hwStatus = core.HardwareFitTight
			case capGB > 0 && capGB >= b.EstimatedGB*1.35:
				hwStatus = core.HardwareFitOptimal
			}
			var ids []string
			for _, st := range svcs {
				if st.State != "running" && st.State != "starting" {
					continue
				}
				id := cmp.Or(st.ServiceID, core.ServiceIDFor(st.ModelName, st.EngineName))
				if id != "" && id != excludeServiceID {
					ids = append(ids, id)
				}
			}
			reclaimGB := roundUIMemoryGB(max(0.0, b.AvailableGB-b.RemainingGB))
			liveStatus := core.LiveLaunchExceedsLiveFree
			runNow, runAfter := false, false
			switch {
			case !hwFits:
				liveStatus = core.LiveLaunchExceedsHardwareBudget
			case b.EstimatedGB <= b.RemainingGB+1e-6:
				liveStatus, runNow, runAfter = core.LiveLaunchRunnableNow, true, true
			case b.EstimatedGB <= b.AvailableGB+1e-6 && len(ids) > 0 && reclaimGB > 0:
				liveStatus, runAfter = core.LiveLaunchRunnableAfterStop, true
			}
			assess = core.DualLayerMemoryAssessment{
				Hardware: core.HardwareFit{
					Status:      hwStatus,
					Known:       true,
					Fits:        hwFits,
					TotalGB:     b.TotalGB,
					CapGB:       capGB,
					EstimatedGB: b.EstimatedGB,
					WeightsGB:   wGB,
					KVGB:        kvGB,
					HeadroomGB:  roundUIMemoryGB(max(0.0, capGB-b.EstimatedGB)),
				},
				Live: core.LiveLaunchability{
					Status:                liveStatus,
					Known:                 true,
					RunnableNow:           runNow,
					RunnableAfterStop:     runAfter,
					EstimatedGB:           b.EstimatedGB,
					LiveFreeGB:            b.RemainingGB,
					AvailableAfterStopGB:  b.AvailableGB,
					ManagedUsedGB:         b.UsedGB,
					ReclaimableGB:         reclaimGB,
					ShortfallNowGB:        roundUIMemoryGB(max(0.0, b.EstimatedGB-b.RemainingGB)),
					ShortfallAfterStopGB:  roundUIMemoryGB(max(0.0, b.EstimatedGB-b.AvailableGB)),
					ReclaimableServiceIDs: ids,
				},
				Budget: b,
			}
		}
	}
	return assess
}

func (s *viewState) overviewMemoryAssessment() core.DualLayerMemoryAssessment {
	dev := s.activeDevice()
	svcs := s.activeManagedServicesWithMemory()
	assess := core.AssessDualLayerMemory(dev.Snapshot, s.activeDeviceMemoryCapturedAt(false), svcs, core.ModelAsset{}, "", 8192, nil, nil, "")
	if assess.Hardware.TotalGB <= 0 && !s.remoteView() && s.memorySummary.Known {
		sum := s.currentMemorySummary()
		assess.Hardware.TotalGB = sum.TotalGB
		assess.Hardware.CapGB = sum.AvailableGB
		assess.Budget = sum
		assess.Live.ManagedUsedGB = sum.UsedGB
		assess.Live.LiveFreeGB = sum.RemainingGB
		assess.Live.AvailableAfterStopGB = sum.AvailableGB
	}
	return assess
}

func (s *viewState) defaultModelSelectOptions(preferredModel, preferredEngine string, ctxSize int64) core.DefaultModelSelectOptions {
	dev := s.activeDevice()
	return core.DefaultModelSelectOptions{
		PreferredModel:  strings.TrimSpace(preferredModel),
		PreferredEngine: strings.TrimSpace(preferredEngine),
		ContextSize:     ctxSize,
		Snapshot:        dev.Snapshot,
		CapturedAt:      s.activeDeviceMemoryCapturedAt(false),
		ActiveServices:  s.activeManagedServicesWithMemory(),
		Compatible: func(m core.ModelAsset, e core.EngineAsset) bool {
			return s.compatibleStandaloneEngine(m, e)
		},
	}
}

func (s *viewState) readyStandaloneEnginesOrdered() []core.EngineAsset {
	var ready []core.EngineAsset
	for _, raw := range orderEnginesWithinTracks(s.activeRegistry().Engines) {
		e := s.engineAssetForCompat(raw)
		if e.Name != "" && s.isStandaloneEngineUsable(e) {
			ready = append(ready, e)
		}
	}
	return ready
}

func (s *viewState) selectDefaultRunnableModel(preferredModel, preferredEngine string, ctxSize int64) core.DefaultModelSelection {
	reg := s.activeRegistry()
	engines := s.readyStandaloneEnginesOrdered()
	if len(engines) == 0 || len(reg.Models) == 0 {
		return core.DefaultModelSelection{}
	}
	return core.SelectDefaultRunnableModel(reg.Models, engines, s.defaultModelSelectOptions(preferredModel, preferredEngine, ctxSize))
}

func (s *viewState) selectDefaultRunnableModelForEngine(eng core.EngineAsset, preferredModel string, ctxSize int64) core.DefaultModelSelection {
	reg := s.activeRegistry()
	if eng.Name == "" || len(reg.Models) == 0 {
		return core.DefaultModelSelection{}
	}
	return core.SelectDefaultModelForEngine(reg.Models, s.engineAssetForCompat(eng), s.defaultModelSelectOptions(preferredModel, eng.Name, ctxSize))
}

func (s *viewState) findLighterRunnableModel(excludeModel, preferredEngine string, ctxSize int64) core.DefaultModelSelection {
	reg := s.activeRegistry()
	engines := s.readyStandaloneEnginesOrdered()
	if len(engines) == 0 || len(reg.Models) == 0 {
		return core.DefaultModelSelection{}
	}
	excl := strings.TrimSpace(excludeModel)
	cands := make([]core.ModelAsset, 0, len(reg.Models))
	for _, m := range reg.Models {
		if m.Available && m.Name != excl {
			cands = append(cands, m)
		}
	}
	if len(cands) == 0 {
		return core.DefaultModelSelection{}
	}
	sel := core.SelectDefaultRunnableModel(cands, engines, s.defaultModelSelectOptions("", preferredEngine, ctxSize))
	if !sel.Found || !sel.Assessment.Live.RunnableNow {
		return core.DefaultModelSelection{}
	}
	return sel
}

func nextLowerContextStep(cur int64) int64 {
	switch {
	case cur > 4096:
		return 4096
	case cur > 2048:
		return 2048
	case cur > 1024:
		return 1024
	default:
		return 0
	}
}

func (s *viewState) reclaimRunningServicesForLaunch(ids []string) {
	if len(ids) == 0 {
		return
	}
	if s.remoteView() {
		for _, id := range ids {
			s.stopRemoteManagedServiceByID(id)
		}
		return
	}
	if s.service != nil {
		s.stopActiveServiceThen(func() {
			s.refreshDrawerMemorySnapshot()
			s.notify()
		})
		return
	}
	idSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		idSet[strings.TrimSpace(id)] = true
	}
	s.managedServices = slices.DeleteFunc(s.managedServices, func(st core.EngineState) bool {
		id := cmp.Or(st.ServiceID, core.ServiceIDFor(st.ModelName, st.EngineName))
		return idSet[st.ServiceID] || idSet[id]
	})
	if curID := cmp.Or(s.engineState.ServiceID, core.ServiceIDFor(s.engineState.ModelName, s.engineState.EngineName)); idSet[s.engineState.ServiceID] || idSet[curID] {
		s.engineState = core.EngineState{}
	}
	s.notify()
}

// --- Unified Direct Launch With Budget Fallback (P2) ---

func (s *viewState) openServiceParamsDrawerForModelEngine(m core.ModelAsset, engineName string) {
	callIf(!s.remoteView(), s.verifyTaskEngines)
	s.refreshDrawerMemorySnapshot()
	nm := cmp.Or(m.Name, remotePathBase(m.Path))
	eng := strings.TrimSpace(engineName)
	if eng == "" {
		eng = s.defaultServiceEngineForModel(nm)
	}
	if opts := s.svcEngOpts(); eng != "" && len(opts) > 0 && !hasSelectOption(opts, eng) {
		eng = s.defaultServiceEngineForModel(nm)
	}
	s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: eng, model: nm}
	s.applyPresetForSelection(nm, eng)
}

func (s *viewState) defaultStandaloneStartRequest(m core.ModelAsset, engineName string) core.StandaloneStartRequest {
	nm := cmp.Or(m.Name, remotePathBase(m.Path))
	eng := cmp.Or(strings.TrimSpace(engineName), s.defaultServiceEngineForModel(nm))
	if ps := s.lookupServicePresets(nm, eng); len(ps) > 0 {
		p := orDefault(ps, func(x core.ServicePreset) bool { return strings.TrimSpace(x.PresetName) == "" })
		return s.startRequestFromPreset(p)
	}
	return core.StandaloneStartRequest{
		Model:       nm,
		Engine:      eng,
		ContextSize: defaultServiceContextSize(s.recommendedStandaloneContext(m)),
	}
}

func (s *viewState) startFitsMemoryBudget(req core.StandaloneStartRequest, m core.ModelAsset) bool {
	if !s.remoteView() {
		s.refreshDrawerMemorySnapshotSync()
	}
	assess := s.assessDualLayerMemoryFor(m, req.Engine, defaultServiceContextSize(req.ContextSize), req.GPULayers, req.ExtraArgs, core.ServiceIDFor(req.Model, req.Engine))
	if assess.Live.Known {
		return assess.Live.RunnableNow
	}
	kvFactor := core.ExtraArgsKVFactor(s.serviceParamsEngineFamily(req.Engine), req.ExtraArgs)
	b, _, _ := s.estimateLocalMemoryBudgetWithFactor(req.Model, req.Engine, defaultServiceContextSize(req.ContextSize), req.GPULayers, kvFactor)
	if b.Known {
		return b.Enough
	}
	if !s.remoteView() {
		return s.standaloneMemoryShortfall(m) == ""
	}
	return true
}

func (s *viewState) isModelEngineServiceRunning(modelName, engineName string) bool {
	svc, ok := s.findRunningServiceByModelEngine(modelName, engineName)
	return ok && (svc.State == "running" || svc.State == "starting")
}

func (s *viewState) launchModelWithBudgetFallback(m core.ModelAsset, engineName string) {
	if s.busy || !s.activeNodeOnline() {
		return
	}
	if !s.remoteView() && (s.standaloneStartBlockReason() != "" || s.serveProbing) {
		return
	}
	nm := cmp.Or(m.Name, remotePathBase(m.Path))
	eng := cmp.Or(strings.TrimSpace(engineName), s.defaultServiceEngineForModel(nm))
	if eng == "" {
		s.openServiceParamsDrawerForModel(m)
		return
	}
	if s.isModelEngineServiceRunning(nm, eng) {
		s.installedFocusModel, s.installedFocusScroll = "", false
		s.navigateTo("services", "")
		return
	}
	if !s.remoteView() {
		if ea, ok := s.findEngineAsset(eng); !ok || !s.isStandaloneEngineUsable(ea) {
			s.openServiceParamsDrawerForModelEngine(m, eng)
			return
		}
	}
	req := s.defaultStandaloneStartRequest(m, eng)
	if !s.startFitsMemoryBudget(req, m) {
		s.openServiceParamsDrawerForModelEngine(m, eng)
		return
	}
	s.installedFocusModel, s.installedFocusScroll = "", false
	s.launchOrRestartService(req, "")
}

func (s *viewState) startModelForDownloadTask(t core.DownloadTask) {
	s.dlLeaveTo("services", func() {
		s.switchToLocalNode()
		m, found := s.matchRegisteredModelForTask(t)
		if !found {
			if s.service != nil {
				go s.refresh(true)
			}
			s.openInstalledModelForTask(t)
			return
		}
		eng, okE := s.resolveLocalCompatibleEngineForModelTask(t, m)
		if !okE {
			s.openInstalledModel(m)
			return
		}
		// Ensure the user lands on a page where the starting/running service or drawer is immediately visible.
		if s.selected != "overview" && s.selected != "services" && !(s.selected == "models" && s.modelsTab == modelsTabInstalled) {
			s.navigateToNow("services", "")
		}
		s.launchModelWithBudgetFallback(m, eng.Name)
	})
}
