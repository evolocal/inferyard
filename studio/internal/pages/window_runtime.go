package pages

import (
	"cmp"
	"slices"
	"time"

	"inferyard/studio/internal/core"
)

func (s *viewState) requestedNodeID() string { return core.CanonicalNodeID(s.nodes.activeID) }
func (s *viewState) nodeReadAPI() core.NodeReadAPI {
	s.runtimeRead.mu.RLock()
	defer s.runtimeRead.mu.RUnlock()
	return s.runtimeRead.api
}
func (s *viewState) bindNodeReadAPI(api core.NodeReadAPI) {
	s.runtimeRead.mu.Lock()
	s.runtimeRead.api = api
	s.runtimeRead.mu.Unlock()
	emitIf(api != nil, func() { s.runtimeRead.guard.Switch(s.requestedNodeID()); s.ensureNodeSwitchRuntimeHook() })
}
func (s *viewState) ensureNodeSwitchRuntimeHook() {
	emitIf(s.service != nil && s.nodes.setActiveNodeFn == nil, func() {
		if svc, ok := s.nodeReadAPI().(*core.Service); ok && svc == s.service {
			s.nodes.setActiveNodeFn = s.setActiveNodeWithRuntimeSync
		}
	})
}
func (s *viewState) selectionForRead() (string, uint64) {
	if nodeID, gen := s.runtimeRead.guard.CurrentSelection(); gen > 0 {
		return nodeID, gen
	}
	fallback := core.LocalNodeID
	emitIf(s.service != nil, func() { fallback = core.CanonicalNodeID(s.service.ActiveViewNodeID()) })
	return s.runtimeRead.guard.EnsureInit(fallback)
}
func (s *viewState) setActiveNodeWithRuntimeSync(nodeID string) *core.ApiError {
	if s.service == nil {
		return nil
	}
	if err := s.service.SetActiveViewNodeID(nodeID); err != nil {
		return err
	}
	target := core.CanonicalNodeID(nodeID)
	gen, api := s.runtimeRead.guard.Switch(target), s.nodeReadAPI()
	if api == nil {
		return nil
	}
	if s.isHeadlessView() {
		if snap, cur, err := api.ReadNodeRuntime(target); err == nil {
			s.runtimeRead.guard.CommitSnapshot(target, gen, snap, cur)
		}
		return nil
	}
	go s.refreshRuntimeForNodeSerialized(target, gen)
	return nil
}
func (s *viewState) captureRuntimeReadLocked(activeID string, expectedGen uint64) runtimeReadCommit {
	api := s.nodeReadAPI()
	if api == nil && s.service != nil {
		s.runtimeRead.mu.Lock()
		emitIf(s.runtimeRead.api == nil, func() { s.runtimeRead.api = s.service })
		api = s.runtimeRead.api
		s.runtimeRead.mu.Unlock()
		s.runtimeRead.guard.EnsureInit(core.CanonicalNodeID(s.service.ActiveViewNodeID()))
	}
	if api == nil {
		return runtimeReadCommit{}
	}
	target := core.CanonicalNodeID(activeID)
	gen, cursor, hasSnap, ok := s.runtimeRead.guard.BeginRead(target)
	if !ok || (expectedGen > 0 && gen != expectedGen) {
		return runtimeReadCommit{}
	}
	if !hasSnap {
		snap, snapCursor, err := api.ReadNodeRuntime(target)
		if err != nil {
			return runtimeReadCommit{}
		}
		return runtimeReadCommit{true, target, gen, core.RuntimeDelta{NodeID: snap.NodeID, Changed: true, ResyncRequired: true, ResyncReason: "initial_sync", NextCursor: snapCursor, Snapshot: &snap}}
	}
	delta, err := api.PollRuntimeDelta(target, cursor)
	return pick(err == nil, runtimeReadCommit{true, target, gen, delta}, runtimeReadCommit{})
}
func (s *viewState) applyRuntimeReadCommit(commit runtimeReadCommit) bool {
	return commit.valid && s.runtimeRead.guard.CommitDelta(commit.nodeID, commit.gen, commit.delta)
}
func (s *viewState) refreshRuntimeForNodeSerialized(nodeID string, gen uint64) {
	api := s.nodeReadAPI()
	if api == nil {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if (s.ctx != nil && s.ctx.Err() != nil) || !s.runtimeRead.guard.Matches(nodeID, gen) {
		return
	}
	snap, cur, err := api.ReadNodeRuntime(nodeID)
	if err != nil || (s.ctx != nil && s.ctx.Err() != nil) || !s.runtimeRead.guard.Matches(nodeID, gen) {
		return
	}
	s.updateViewIfActive(func() { s.runtimeRead.guard.CommitSnapshot(nodeID, gen, snap, cur) })
}
func (s *viewState) pollRuntimeSliceSerialized() {
	if s.service == nil {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if s.ctx != nil && s.ctx.Err() != nil {
		return
	}
	commit := s.captureRuntimeReadLocked(s.selectionForRead())
	if !commit.valid {
		return
	}
	if !commit.delta.Changed && !commit.delta.ResyncRequired {
		s.applyRuntimeReadCommit(commit)
		return
	}
	s.updateView(func() { emitIf(s.ctx == nil || s.ctx.Err() == nil, func() { s.applyRuntimeReadCommit(commit) }) })
}
func (s *viewState) loadSidebarPrefs() {
	if s.service == nil {
		return
	}
	prefs := s.service.SidebarPrefs()
	s.initSidebarCollapsed = prefs.Collapsed
	s.initSidebarWidth = int(prefs.Width)
}
func (s *viewState) work(fn func() (string, *core.ApiError)) {
	s.startWork("", "", false, refreshAll, fn)
}
func (s *viewState) workWithRefresh(m refreshMask, fn func() (string, *core.ApiError)) {
	s.startWork("", "", false, m, fn)
}
func (s *viewState) workAs(a string, fn func() (string, *core.ApiError)) {
	s.startWork(a, "", false, refreshAll, fn)
}
func (s *viewState) workAsWithRefresh(a string, m refreshMask, fn func() (string, *core.ApiError)) {
	s.startWork(a, "", false, m, fn)
}
func (s *viewState) workAsForNode(a, n string, fn func() (string, *core.ApiError)) {
	s.startWork(a, n, false, refreshAll, fn)
}
func (s *viewState) workDownload(fn func() (string, *core.ApiError)) {
	s.startWork("", "", true, refreshAll, fn)
}
func (s *viewState) actionBusy(action string) bool {
	return s.busy && action != "" && s.busyAction == action
}
func (s *viewState) isHeadlessView() bool { return s.win == nil && s.updateWindow == nil }
func (s *viewState) startWork(action, targetNode string, syncDownloads bool, mask refreshMask, fn func() (string, *core.ApiError)) {
	if s.busy {
		return
	}
	originPage := s.selected
	s.busy, s.busyAction, s.failure, s.failurePage, s.pendingToast = true, action, nil, "", ""
	s.notify()
	go func() {
		message, e := fn()
		if s.ctx != nil && s.ctx.Err() != nil {
			return
		}
		var downloads []core.DownloadTask
		emitIf(syncDownloads && s.service != nil, func() { downloads = s.service.Downloads() })
		if s.isHeadlessView() {
			return
		}
		s.updateView(func() {
			emitIf(downloads != nil, func() { s.downloadEventGen.Add(1); s.downloads = downloads })
			s.busy, s.busyAction, s.pendingToast = false, "", ""
			if targetNode != "" && s.activeNodeID() != targetNode {
				return
			}
			s.failure, s.failurePage = e, pick(e != nil, cmp.Or(originPage, s.selected), "")
			emitIf(e == nil && message != "", func() { s.enqueueStatusToast(message) })
		})
		if s.workRefreshHook != nil {
			s.workRefreshHook(mask)
		} else if s.win != nil {
			s.refreshMask(mask)
		}
	}()
}
func (s *viewState) resetDetailViewState() {
	s.casesTablePage, s.resourceTablePage, s.detailCaseID = 0, 0, ""
	for _, sel := range [2]*int{s.casesTable.Selected, s.samplesTable.Selected} {
		emitIf(sel != nil, func() { *sel = -1 })
	}
}
func (s *viewState) syncViewedDetailTask(id string) {
	emitIf(s.viewedDetailTaskID != id, func() { s.resetDetailViewState(); s.viewedDetailTaskID = id })
}
func (s *viewState) selectTask(id string) {
	if s.remoteView() {
		s.selectRemoteTask(id)
		return
	}
	s.syncViewedDetailTask(id)
	if active := s.running(); active != nil && active.TaskId == id {
		s.selected, s.benchFlowOpen, s.detailID = "benchmarks", true, ""
		emitIf(s.task.stage == "done", func() { s.task.stage = "" })
		if s.service != nil {
			if d, e := s.service.RunDetail(id); e == nil {
				s.activeRunDetail, s.runProgress = &d, d.Progress
			}
		}
		return
	}
	s.detailID = id
	lockDo(&s.detailMu, func() { s.requestedDetail = id })
	if s.service == nil {
		s.detail, s.detailError = nil, nil
		return
	}
	if d, e := s.service.RunDetail(id); e == nil {
		s.detail, s.detailError = &d, nil
	} else {
		s.detail, s.detailError = nil, e
	}
}
func (s *viewState) refreshAction() { emitIf(!s.busy, func() { go s.refresh(true) }) }
func (s *viewState) shouldVerifyEngines(_ bool, visible bool, now time.Time) bool {
	if !visible || (!s.lastEngineVerification.IsZero() && now.Sub(s.lastEngineVerification) < 5*time.Second) {
		return false
	}
	s.lastEngineVerification = now
	return true
}
func runTaskDetailID(detail *core.RunTaskDetail) string {
	if detail == nil {
		return ""
	}
	return detail.Task.TaskId
}
func (s *viewState) applyHydratedTaskDetails(b refreshBatch) {
	prevActiveID := runTaskDetailID(s.activeRunDetail)
	s.runProgress, s.activeRunDetail = b.runProgress, b.activeRunDetail
	emitIf(s.detailID == "" && runTaskDetailID(b.activeRunDetail) != prevActiveID, func() { s.resetDetailViewState(); s.viewedDetailTaskID = runTaskDetailID(b.activeRunDetail) })
	emitIf(s.detailID == b.id, func() { emitIf(b.detailError == nil, func() { s.detail = b.detail }); s.detailError = b.detailError })
}
func (s *viewState) reconcileOpenedSweeps(b refreshBatch) {
	prevOpened, hadPrevOpened, prevLoadErr, oid := core.SweepRecord{}, false, s.sweepResult != nil && s.sweepResult.loadError != nil, s.openedSweepID()
	emitIf(oid != "", func() { prevOpened, hadPrevOpened = s.findSweepRecord(oid) })
	s.sweeps = b.sweeps
	if oid == "" || s.service == nil {
		return
	}
	applyLoaded := func(loaded core.SweepRecord, loadErr *core.ApiError, setError bool) {
		if loadErr != nil {
			emitIf(setError, func() { s.sweepResultUI().loadError = loadErr })
			return
		}
		emitIf(setError, func() { s.sweepResultUI().loadError = nil })
		s.upsertSweepRecord(loaded)
	}
	loadOpened := func(setError bool) {
		if b.openedSweepFetched && b.openedSweepID == oid {
			applyLoaded(b.openedSweep, b.openedSweepErr, setError)
			return
		}
		if s.isHeadlessView() {
			loaded, loadErr := s.service.LoadSweep(oid)
			applyLoaded(loaded, loadErr, setError)
			return
		}
		svc, targetID := s.service, oid
		go func() {
			loaded, loadErr := svc.LoadSweep(targetID)
			s.updateViewIfActive(func() { emitIf(s.openedSweepID() == targetID, func() { applyLoaded(loaded, loadErr, setError) }) })
		}()
	}
	rec, found := s.findSweepRecord(oid)
	if !found {
		loadOpened(true)
		return
	}
	s.sweepResultUI().loadError = nil
	emitIf(hadPrevOpened, func() { preserveSweepQualityBackfill(&rec, prevOpened); s.upsertSweepRecord(rec) })
	emitIf((prevLoadErr || !hadPrevOpened) && sweepNeedsQualityBackfill(rec), func() { loadOpened(false) })
}
func (s *viewState) applyRefreshBatch(b refreshBatch) bool {
	if !s.refreshBatchCurrent(b.epoch) {
		return false
	}
	mask := pick(b.full && b.mask == refreshNone, refreshAll, b.mask)
	s.device, s.tasks = b.device, b.tasks
	emitIf(b.downloadGen == s.downloadEventGen.Load(), func() { s.downloads = b.downloads })
	s.sweepsError, s.sweepsPartial = b.sweepsError, b.sweepsPartial
	if b.sweepsError == nil {
		s.reconcileOpenedSweeps(b)
	} else {
		s.sweeps = nil
	}
	s.applyHydratedTaskDetails(b)
	s.applySettings(b.settings)
	s.applyRefreshHistoryAndReports(b, mask)
	emitIf(mask&refreshRegistry != 0, func() { s.applyRefreshRegistry(b) })
	s.applyRefreshNodeAndProgress(b, mask)
	emitIf(mask&(refreshHistory|refreshReports) == (refreshHistory|refreshReports), func() { s.hydrating = false })
	s.loaded = true
	s.syncDiscoveryForReadyCLI(b.ready)
	return true
}
func (s *viewState) applyRefreshHistoryAndReports(b refreshBatch, mask refreshMask) {
	if mask&refreshHistory != 0 {
		emitIf(b.agentBenchHistoryError == nil, func() { s.syncAgentBenchTasks(b.agentBenchTasks) })
		emitIf(b.historyError == nil, func() { s.history = b.history })
		s.historyError = b.historyError
	} else {
		s.syncLiveAgentBenchCurrent(b.tasks)
	}
	emitIf(mask&refreshReports != 0, func() {
		emitIf(b.reportsError == nil, func() { s.reports, s.nodes.unifiedReports, s.nodes.reportsLoaded = b.reports, b.unifiedReports, true })
		s.reportsError = b.reportsError
		emitIf(b.reportExclusivities != nil, func() { s.reportExclusivities = b.reportExclusivities })
	})
	emitIf((b.hasEvidence || b.full) && b.modelEvidence != nil, func() { s.modelEvidence = b.modelEvidence })
}
func (s *viewState) applyRefreshRegistry(b refreshBatch) {
	if s.remoteView() {
		s.registry = b.registry
		return
	}
	prevEng, prevModel, prevEngPath, prevModelPath := s.engine, s.model, s.selectedEnginePath(), s.selectedModelPath()
	s.registry = b.registry
	emitIf(!s.applyPendingTaskBenchmarkSelection(prevEng, prevModel, prevEngPath, prevModelPath), func() {
		s.reconcileSelectedEngine(prevEngPath)
		s.reconcileSelectedModel(prevModelPath)
		emitIf(s.engine == "", func() { s.model = "" })
	})
	s.consumePendingDeepLinkRecipeIfReady()
}
func (s *viewState) applyRefreshNodeAndProgress(b refreshBatch, mask refreshMask) {
	s.applyEngineUpdateStatus(b.engineUpdates, b.engineUpdateStatus)
	s.ready = b.ready
	if b.nodeSnap.valid {
		s.applyNodeStateSnapshot(b.nodeSnap)
		emitIf(s.remoteView(), func() { s.consumePendingDeepLinkRecipeIfReady() })
	} else if s.isHeadlessView() {
		s.syncNodeState()
	}
	s.ensureNodeSwitchRuntimeHook()
	emitIf(b.selectionGen == 0 || s.runtimeRead.guard.Matches(b.selectionNode, b.selectionGen), func() { s.applyRuntimeReadCommit(b.runtimeRead) })
	if mask&refreshProgress != 0 {
		s.progress = b.progress.Progress
		s.applyDashboard(b.dashboard, b.progressError)
	} else if s.progress != nil {
		if b.dashboard.failure == nil {
			emitIf(s.candidateInvalid, func() { s.refreshFailure = nil })
			s.startup, s.bindingStale, s.candidateInvalid = b.dashboard.startup, b.dashboard.stale, false
		} else if b.dashboard.candidateInvalid && sameCandidatePath(b.dashboard.candidate, s.candidate) {
			s.startup, s.bindingStale, s.candidateInvalid, s.refreshFailure = b.dashboard.startup, b.dashboard.stale, true, b.dashboard.failure
		}
	}
	emitIf(b.hasChecks, func() { s.checks = b.checks })
	emitIf(!b.hasChecks && s.service != nil && s.isHeadlessView(), func() { s.checks = s.service.EngineChecks() })
	s.serveSupported, s.serveProbing = b.serveSupported, false
	s.applyServiceStateSnapshot(b.serviceSnap)
	s.applyUpdateState(b.updateState)
	s.applyEnvironmentState(b.envState)
}
func (s *viewState) pageNeedsDiscovery() bool {
	return slices.Contains([]string{"services", "benchmarks", "chat", "models", "engines"}, canonicalPageID(s.selected))
}
func (s *viewState) syncDiscoveryForReadyCLI(ready core.Readiness) {
	emitIf(emptyText(ready.CLI.Path)+"|"+emptyText(ready.CLI.Version)+"|"+ready.CLI.Status != s.discoveryCLI, func() {
		s.discoveryCLI, s.discoveryLoaded = emptyText(ready.CLI.Path)+"|"+emptyText(ready.CLI.Version)+"|"+ready.CLI.Status, false
	})
	emitIf(s.service != nil && !s.discoveryLoaded && !s.discovering && s.pageNeedsDiscovery(), s.refreshDiscovery)
}
