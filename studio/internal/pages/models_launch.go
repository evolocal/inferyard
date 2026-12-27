package pages

import (
	"cmp"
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

func (s *viewState) defaultModelsTabForActiveNode() int {
	return pick(len(s.activeRegistry().Models) > 0, modelsTabInstalled, modelsTabRecommended)
}

func (s *viewState) markModelsTabManual(tab int) {
	if tab < modelsTabRecommended || tab > modelsTabDownloadable {
		return
	}
	if tab != s.modelsTab {
		s.modelCatalog.drawerOpen = false
		s.standalone.drawerOpen = false
		if s.downloadsUI != nil {
			s.downloadsUI.modelDrawerOpen = false
		}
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
		func(m core.ModelAsset) bool {
			return m.Available && title != "" && strings.EqualFold(strings.TrimSpace(m.Name), title)
		},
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

func (s *viewState) openServiceParamsDrawerForModelEngine(m core.ModelAsset, engineName string) {
	callIf(!s.remoteView(), s.verifyTaskEngines)
	s.refreshDrawerMemorySnapshotSync()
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

func (s *viewState) upgradeLegacyDefaultPresetContext(p core.ServicePreset, m core.ModelAsset, hasModel bool) core.ServicePreset {
	if !hasModel || strings.TrimSpace(p.PresetName) != "" || p.ContextSize != 8192 {
		return p
	}
	if len(p.ExtraArgs) > 0 || p.GPULayers != nil || p.Threads != nil || p.Formal || (p.StrataTuning != nil && !p.StrataTuning.IsEmpty()) {
		return p
	}
	if rec := s.recommendedStandaloneContextFor(m, p.Engine); rec >= core.DefaultStandaloneContext {
		p.ContextSize = rec
	}
	return p
}

func (s *viewState) clampTierContextWithArgs(m core.ModelAsset, hm bool, t int64, fam string, extraArgs []string) int64 {
	if !hm {
		return defaultServiceContextSize(t)
	}
	return defaultServiceContextSize(core.ClampContextToMemoryBudget(s.activeDevice().Snapshot, m, fam, t, nil, extraArgs))
}

func (s *viewState) defaultStandaloneStartRequest(m core.ModelAsset, engineName string) core.StandaloneStartRequest {
	nm := cmp.Or(m.Name, remotePathBase(m.Path))
	eng := cmp.Or(strings.TrimSpace(engineName), s.defaultServiceEngineForModel(nm))
	if ps := s.lookupServicePresets(nm, eng); len(ps) > 0 {
		p := orDefault(ps, func(x core.ServicePreset) bool { return strings.TrimSpace(x.PresetName) == "" })
		return s.startRequestFromPreset(s.upgradeLegacyDefaultPresetContext(p, m, true))
	}
	return core.StandaloneStartRequest{
		Model:       nm,
		Engine:      eng,
		ContextSize: defaultServiceContextSize(s.recommendedStandaloneContextFor(m, eng)),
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
		if s.selected != "overview" && s.selected != "services" && !(s.selected == "models" && s.modelsTab == modelsTabInstalled) {
			s.navigateToNow("services", "")
		}
		s.launchModelWithBudgetFallback(m, eng.Name)
	})
}
