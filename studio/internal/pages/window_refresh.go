package pages

import (
	"cmp"
	"slices"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

type bgRefreshCache struct {
	rootsKey                 string
	cleanSeq, bootstrapEpoch uint64
	initialized              bool
	bootstrapReady           core.Readiness
	bootstrapTasks           []core.RunTask
	history                  core.RunHistoryResponse
	reports                  []core.ReportSummary
	progress                 *inferyard.WorkspaceProgress
}
type refreshBatch struct {
	epoch, downloadGen, selectionGen                                                                            uint64
	full, sweepsPartial, openedSweepFetched, hasChecks, serveSupported, hasEvidence                             bool
	mask                                                                                                        refreshMask
	device                                                                                                      core.DeviceResponse
	tasks, agentBenchTasks                                                                                      []core.RunTask
	downloads                                                                                                   []core.DownloadTask
	sweeps                                                                                                      []core.SweepRecord
	sweepsError, openedSweepErr, agentBenchHistoryError, detailError, historyError, reportsError, progressError *core.ApiError
	openedSweepID, id, selectionNode                                                                            string
	openedSweep                                                                                                 core.SweepRecord
	runProgress                                                                                                 *core.RunProgress
	activeRunDetail, detail                                                                                     *core.RunTaskDetail
	settings                                                                                                    core.SettingsResponse
	history                                                                                                     core.RunHistoryResponse
	reports                                                                                                     []core.ReportSummary
	unifiedReports                                                                                              []core.UnifiedReportSummary
	ready                                                                                                       core.Readiness
	progress                                                                                                    core.ProgressResponse
	dashboard                                                                                                   dashboardSnapshot
	registry                                                                                                    core.Registry
	checks                                                                                                      core.EngineCheckOverview
	nodeSnap                                                                                                    nodeStateSnapshot
	runtimeRead                                                                                                 runtimeReadCommit
	updateState                                                                                                 core.UpdateState
	envState                                                                                                    core.EnvironmentState
	serviceSnap                                                                                                 serviceStateSnapshot
	modelEvidence                                                                                               map[string]core.ModelEvidenceSummary
	reportExclusivities                                                                                         map[string]string
	engineUpdates                                                                                               map[string]core.EngineUpdateInfo
	engineUpdateStatus                                                                                          core.EngineUpdatesStatus
}

func refreshRootsKey(eff core.EffectiveSettings) string {
	return emptyText(eff.WorkspaceRoot) + "|" + emptyText(eff.ResultsRoot) + "|" + emptyText(eff.ReportsRoot)
}
func hasUnverifiedLocalEngine(reg core.Registry, checks core.EngineCheckOverview) bool {
	return slices.ContainsFunc(reg.Engines, func(e core.EngineAsset) bool {
		if e.Kind != "local_installation" {
			return false
		}
		chk, ok := checks.Engines[e.Name]
		return !ok || (chk.State != core.EngineCheckEligible && chk.State != core.EngineCheckIneligible)
	})
}
func (s *viewState) applyEngineUpdateStatus(updates map[string]core.EngineUpdateInfo, status core.EngineUpdatesStatus) {
	emitIf(updates != nil, func() { s.engineUpdates = updates })
	emitIf(status.State != "" || status.Updates != nil, func() { s.engineUpdateStatus = status })
}
func syncLocalDeviceIntoNodeSnap(snap *nodeStateSnapshot, device core.DeviceResponse) {
	if !snap.valid || !snap.hasNodeState {
		return
	}
	for i := range snap.snapshots {
		if snap.snapshots[i].Record.NodeID == core.LocalNodeID {
			snap.snapshots[i].DeviceSnapshot, snap.snapshots[i].Refreshing = device, device.Refreshing || snap.snapshots[i].AssetsSnapshot.AssetsRefreshing
			return
		}
	}
}
func (s *viewState) bootstrap() {
	if s.service == nil {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if s.ctx == nil || s.ctx.Err() != nil {
		return
	}
	settingsEpoch, envState, ready, settings := s.settingsSequence(), s.service.EnvironmentStatus(), s.service.Readiness(), s.service.Settings()
	downloadGen, tasks, downloads, updateState := s.downloadEventGen.Load(), s.service.RunTasks(), s.service.Downloads(), s.service.UpdateStatus()
	selNode, selGen := s.selectionForRead()
	var (
		sweeps             []core.SweepRecord
		sweepsSkipped      int
		sweepsErr          *core.ApiError
		registry           core.Registry
		engineUpdateStatus core.EngineUpdatesStatus
		checks             core.EngineCheckOverview
		svcSnap            serviceStateSnapshot
		nodeSnap           nodeStateSnapshot
		rtSync             runtimeReadCommit
		chatSnap           core.ChatSnapshot
	)
	runBatch(
		func() {
			registry, engineUpdateStatus, checks = s.service.Registry(), s.service.EngineUpdateStatus(), s.service.EngineChecks()
		},
		func() { sweeps, sweepsSkipped, sweepsErr = s.service.ListSweepsStatus() },
		func() {
			svcSnap, nodeSnap, rtSync, chatSnap = s.captureServiceStateSnapshot(), s.captureNodeStateSnapshotFor(false, selNode, selGen), s.captureRuntimeReadLocked(selNode, selGen), s.service.ChatSnapshot()
		},
	)
	device := s.service.Device()
	syncLocalDeviceIntoNodeSnap(&nodeSnap, device)
	if s.ctx.Err() != nil {
		return
	}
	s.bgRefresh = bgRefreshCache{rootsKey: refreshRootsKey(settings.Effective), cleanSeq: s.cleanArtifactsSeq.Load(), initialized: true, bootstrapEpoch: settingsEpoch, bootstrapReady: ready, bootstrapTasks: tasks}
	serveSupported, eagerVerify := s.service.ServeSupported(s.ctx), ready.CLI.Status == "ok" && s.win != nil && hasUnverifiedLocalEngine(registry, checks)
	s.updateView(func() {
		if (s.ctx != nil && s.ctx.Err() != nil) || !s.refreshBatchCurrent(settingsEpoch) || s.loaded {
			return
		}
		s.ready = ready
		s.applyNodeStateSnapshot(nodeSnap)
		s.ensureNodeSwitchRuntimeHook()
		s.applyRuntimeReadCommit(rtSync)
		s.applySettings(settings)
		s.device, s.tasks = device, tasks
		emitIf(downloadGen == s.downloadEventGen.Load(), func() { s.downloads = downloads })
		s.sweepsError, s.sweepsPartial, s.sweeps = sweepsErr, sweepsErr == nil && sweepsSkipped > 0, pick[[]core.SweepRecord](sweepsErr == nil, sweeps, nil)
		s.registry, s.checks = registry, checks
		s.reconcileSelectedEngine("")
		s.reconcileSelectedModel("")
		emitIf(s.engine == "", func() { s.model = "" })
		s.applyServiceStateSnapshot(svcSnap)
		s.applyChatSnapshot(chatSnap)
		s.applyUpdateState(updateState)
		s.applyEnvironmentState(envState)
		s.applyEngineUpdateStatus(engineUpdateStatus.Updates, engineUpdateStatus)
		s.initDir = cmp.Or(s.initDir, emptyText(ready.Workspace.Path))
		emitIf(eagerVerify, func() { s.lastEngineVerification = time.Now() })
		s.serveSupported, s.serveProbing, s.hydrating, s.refreshing, s.loaded = serveSupported, false, true, true, true
	})
	emitIf(eagerVerify && s.win != nil, func() { go s.service.VerifyEngines() })
}
func (s *viewState) hydrateAfterBootstrap() {
	if s.service == nil {
		return
	}
	s.refreshMu.Lock()
	if s.ctx == nil || s.ctx.Err() != nil {
		s.refreshMu.Unlock()
		return
	}
	if !s.bgRefresh.initialized || s.settingsSequence() != s.bgRefresh.bootstrapEpoch {
		s.refreshMu.Unlock()
		s.refreshMask(refreshAll)
		return
	}
	epoch, ready, tasks := s.bgRefresh.bootstrapEpoch, s.bgRefresh.bootstrapReady, s.bgRefresh.bootstrapTasks
	var reqID, reqSweep string
	lockDo(&s.detailMu, func() { reqID, reqSweep = s.requestedDetail, s.requestedSweepID })
	batch := refreshBatch{epoch: epoch, mask: refreshHistory | refreshReports | refreshProgress, ready: ready, tasks: tasks, id: reqID, openedSweepID: reqSweep}
	needProgress := activeRunTask(tasks) == nil
	jobs := []func(){
		func() { batch.agentBenchTasks, batch.agentBenchHistoryError = s.service.AgentBenchHistory() },
		func() { batch.history, batch.historyError = s.service.History() },
		func() { s.collectRefreshReportsStage(&batch) },
	}
	emitIf(needProgress && ready.CLI.Status == "ok" && ready.Workspace.Initialized, func() {
		jobs = append(jobs, func() { batch.progress, batch.progressError = s.service.ProgressCached(s.ctx) })
	})
	emitIf(reqID != "" || activeRunTask(tasks) != nil, func() { jobs = append(jobs, func() { s.collectRefreshTaskDetails(&batch) }) })
	runBatch(jobs...)
	s.commitBgRefreshStage(&batch, needProgress)
	s.collectRefreshRegistryAndDashboard(&batch)
	s.refreshMu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	svc := s.service
	s.updateView(func() {
		if s.ctx != nil && s.ctx.Err() != nil {
			return
		}
		s.refreshing = false
		if !s.refreshBatchCurrent(batch.epoch) {
			emitIf(svc != nil && !s.isHeadlessView(), func() { s.scheduleStaleRefreshRetry(refreshAll) })
			return
		}
		emitIf(batch.activeRunDetail != nil || batch.detail != nil || batch.detailError != nil, func() { s.applyHydratedTaskDetails(batch) })
		s.applyRefreshHistoryAndReports(batch, batch.mask)
		s.progress = batch.progress.Progress
		s.applyDashboard(batch.dashboard, batch.progressError)
		s.hydrating, s.loaded = false, true
		s.syncDiscoveryForReadyCLI(batch.ready)
		emitIf(svc != nil && s.shouldVerifyEngines(false, s.engineVerifyVisible(), time.Now()), func() { go svc.VerifyEngines() })
	})
}
func (s *viewState) refresh(full bool) {
	s.refreshMask(pick(full, refreshAll, refreshCore|refreshProgress))
}
func (s *viewState) refreshMask(mask refreshMask) {
	if s.service == nil || mask == refreshNone {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if s.ctx == nil || s.ctx.Err() != nil {
		return
	}
	selNode, selGen := s.selectionForRead()
	batch := refreshBatch{epoch: s.settingsSequence(), mask: mask, hasChecks: true, selectionNode: selNode, selectionGen: selGen}
	s.updateView(func() { s.refreshing = true })
	batch.settings = s.service.Settings()
	if rootsKey, cleanSeq := refreshRootsKey(batch.settings.Effective), s.cleanArtifactsSeq.Load(); !s.bgRefresh.initialized || s.bgRefresh.rootsKey != rootsKey || s.bgRefresh.cleanSeq != cleanSeq {
		s.bgRefresh = bgRefreshCache{rootsKey: rootsKey, cleanSeq: cleanSeq, initialized: true}
	}
	batch.updateState, batch.envState, batch.ready = s.service.UpdateStatus(), s.service.EnvironmentStatus(), s.service.Readiness()
	batch.downloadGen, batch.tasks, batch.downloads = s.downloadEventGen.Load(), s.service.RunTasks(), s.service.Downloads()
	lockDo(&s.detailMu, func() { batch.id, batch.openedSweepID = s.requestedDetail, s.requestedSweepID })
	cachedProgress := s.bgRefresh.progress
	needProgress := mask&refreshProgress != 0 && (activeRunTask(batch.tasks) == nil || cachedProgress == nil)
	jobs := []func(){
		func() { s.collectRefreshSweepsAndDetails(&batch) },
		func() {
			if needProgress {
				if batch.ready.CLI.Status == "ok" && batch.ready.Workspace.Initialized {
					batch.progress, batch.progressError = s.service.ProgressCached(s.ctx)
				}
			} else {
				batch.progress.Progress = cachedProgress
			}
			batch.serveSupported, batch.serviceSnap = s.service.ServeSupported(s.ctx), s.captureServiceStateSnapshot()
			batch.nodeSnap, batch.checks = s.captureNodeStateSnapshotFor(false, batch.selectionNode, batch.selectionGen), s.service.EngineChecks()
			batch.runtimeRead = s.captureRuntimeReadLocked(batch.selectionNode, batch.selectionGen)
		},
	}
	emitIf(mask&(refreshRegistry|refreshEngineVfy) != 0, func() {
		jobs = append(jobs, func() {
			emitIf(mask&refreshRegistry != 0, func() { _ = s.service.Registry() })
			st := s.service.EngineUpdateStatus()
			batch.engineUpdates, batch.engineUpdateStatus = st.Updates, st
		})
	})
	emitIf(mask&refreshHistory != 0, func() {
		jobs = append(jobs, func() { batch.agentBenchTasks, batch.agentBenchHistoryError = s.service.AgentBenchHistory() }, func() { batch.history, batch.historyError = s.service.History() })
	})
	emitIf(mask&refreshReports != 0, func() { jobs = append(jobs, func() { s.collectRefreshReportsStage(&batch) }) })
	runBatch(jobs...)
	s.commitBgRefreshStage(&batch, needProgress)
	s.collectRefreshRegistryAndDashboard(&batch)
	if s.ctx.Err() != nil {
		return
	}
	batch.device = s.service.Device()
	syncLocalDeviceIntoNodeSnap(&batch.nodeSnap, batch.device)
	svc := s.service
	s.updateView(func() {
		if s.ctx != nil && s.ctx.Err() != nil {
			return
		}
		s.refreshing = false
		effMask := pick(batch.full && batch.mask == refreshNone, refreshAll, batch.mask)
		if !s.applyRefreshBatch(batch) {
			emitIf(effMask != refreshNone && svc != nil && !s.isHeadlessView(), func() { s.scheduleStaleRefreshRetry(effMask) })
			return
		}
		emitIf(effMask&refreshEngineVfy != 0 && svc != nil && s.shouldVerifyEngines(effMask == refreshAll, s.engineVerifyVisible(), time.Now()), func() { go svc.VerifyEngines() })
	})
}
func (s *viewState) collectRefreshSweepsAndDetails(b *refreshBatch) {
	sweeps, skipped, err := s.service.ListSweepsStatus()
	b.sweeps, b.sweepsPartial, b.sweepsError = sweeps, err == nil && skipped > 0, err
	if b.sweepsError == nil && b.openedSweepID != "" {
		if idx := slices.IndexFunc(b.sweeps, func(rec core.SweepRecord) bool { return rec.ID == b.openedSweepID }); idx < 0 || sweepNeedsQualityBackfill(b.sweeps[idx]) {
			b.openedSweep, b.openedSweepErr = s.service.LoadSweep(b.openedSweepID)
			b.openedSweepFetched = true
		}
	}
	s.collectRefreshTaskDetails(b)
}
func (s *viewState) collectRefreshTaskDetails(b *refreshBatch) {
	if b.id != "" {
		if d, e := s.service.RunDetail(b.id); e == nil {
			b.detail = &d
		} else {
			b.detailError = e
		}
	}
	if active := activeRunTask(b.tasks); active != nil {
		if active.TaskId == b.id && b.detail != nil {
			b.activeRunDetail, b.runProgress = b.detail, b.detail.Progress
		} else if d, e := s.service.RunDetail(active.TaskId); e == nil {
			b.activeRunDetail, b.runProgress = &d, d.Progress
		}
	}
}
func (s *viewState) collectRefreshReportsStage(b *refreshBatch) {
	b.unifiedReports, b.reportsError = s.service.AllReports()
	b.reports = localReportSummaries(b.unifiedReports)
	emitIf(b.reportsError == nil, func() { b.reportExclusivities = s.service.ReportExclusivities(b.reports) })
}
func (s *viewState) commitBgRefreshStage(b *refreshBatch, needProgress bool) {
	emitIf(b.mask&refreshHistory != 0, func() { s.bgRefresh.history = pick(b.historyError == nil, b.history, core.RunHistoryResponse{}) })
	emitIf(b.mask&refreshReports != 0, func() { s.bgRefresh.reports = pick[[]core.ReportSummary](b.reportsError == nil, b.reports, nil) })
	emitIf(needProgress, func() {
		s.bgRefresh.progress = pick[*inferyard.WorkspaceProgress](b.progressError == nil, b.progress.Progress, nil)
	})
}
func (s *viewState) collectRefreshRegistryAndDashboard(b *refreshBatch) {
	effHistory, effReports, prog := s.bgRefresh.history, s.bgRefresh.reports, b.progress.Progress
	collectEvidence := func() {
		if b.mask&refreshRegistry != 0 {
			b.registry, b.modelEvidence = s.service.RegistryAndEvidence(effReports, effHistory)
			b.hasEvidence = true
		} else if (b.mask&refreshReports != 0 && b.reportsError == nil) || (b.mask&refreshHistory != 0 && b.historyError == nil) {
			b.modelEvidence, b.hasEvidence = s.service.ModelBenchmarkEvidenceWith(effReports, effHistory), true
		}
	}
	if b.mask&refreshRegistry != 0 && prog != nil {
		runBatch(collectEvidence, func() { b.dashboard = s.readDashboard(prog) })
		return
	}
	collectEvidence()
	b.dashboard = s.readDashboard(prog)
}
func (s *viewState) scheduleStaleRefreshRetry(mask refreshMask) {
	if mask == refreshNone || s.service == nil || s.ctx == nil || s.ctx.Err() != nil {
		return
	}
	var start bool
	lockDo(&s.staleRetryMu, func() { s.staleRetryMask |= mask; start, s.staleRetryRunning = !s.staleRetryRunning, true })
	if start {
		go func() {
			for {
				var next refreshMask
				done := false
				lockDo(&s.staleRetryMu, func() {
					next, s.staleRetryMask = s.staleRetryMask, refreshNone
					if next == refreshNone || s.ctx == nil || s.ctx.Err() != nil {
						s.staleRetryRunning, done = false, true
					}
				})
				if done {
					return
				}
				s.refreshMask(next)
			}
		}()
	}
}
func (s *viewState) engineVerifyVisible() bool {
	switch canonicalPageID(s.selected) {
	case "overview", "models", "engines", "optimize":
		return true
	case "services":
		return s.serviceParams.open || s.standalone.drawerOpen || hasUnverifiedLocalEngine(s.registry, s.checks)
	case "benchmarks":
		return s.task.stage == "prepare_candidate" || (s.progress != nil && !s.progress.DefaultScopeComplete &&
			(s.progress.NextAction == "prepare_candidate" || (s.progress.NextAction == "device_check" && s.skipsLegacyDevicePreflight())))
	default:
		return false
	}
}
