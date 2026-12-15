package pages

import (
	"slices"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func (s *viewState) collectRefreshCoreAndDetails(b *refreshBatch) {
	b.device, b.tasks, b.downloads = s.service.Device(), s.service.RunTasks(), s.service.Downloads()
	sweeps, sweepsSkipped, sweepsErr := s.service.ListSweepsStatus()
	b.sweeps, b.sweepsPartial, b.sweepsError = sweeps, sweepsErr == nil && sweepsSkipped > 0, sweepsErr
	s.detailMu.Lock()
	b.id, b.openedSweepID = s.requestedDetail, s.requestedSweepID
	s.detailMu.Unlock()
	s.collectRefreshOpenedSweep(b)
	s.collectRefreshTaskDetails(b)
}

func (s *viewState) collectRefreshOpenedSweep(b *refreshBatch) {
	if b.sweepsError != nil || b.openedSweepID == "" {
		return
	}
	foundIdx := slices.IndexFunc(b.sweeps, func(rec core.SweepRecord) bool { return rec.ID == b.openedSweepID })
	if foundIdx < 0 || sweepNeedsQualityBackfill(b.sweeps[foundIdx]) {
		b.openedSweep, b.openedSweepErr = s.service.LoadSweep(b.openedSweepID)
		b.openedSweepFetched = true
	}
}

func (s *viewState) collectRefreshTaskDetails(b *refreshBatch) {
	if b.id != "" {
		if d, e := s.service.RunDetail(b.id); e == nil {
			b.detail = &d
		} else {
			b.detailError = e
		}
	}
	active := activeRunTask(b.tasks)
	if active == nil {
		return
	}
	if active.TaskId == b.id && b.detail != nil {
		b.activeRunDetail, b.runProgress = b.detail, b.detail.Progress
	} else if d, e := s.service.RunDetail(active.TaskId); e == nil {
		b.activeRunDetail, b.runProgress = &d, d.Progress
	}
}

func (s *viewState) collectRefreshSettingsAndStatus(b *refreshBatch) {
	b.settings = s.service.Settings()
	rootsKey, cleanSeq := refreshRootsKey(b.settings.Effective), s.cleanArtifactsSeq.Load()
	if !s.bgRefresh.initialized || s.bgRefresh.rootsKey != rootsKey || s.bgRefresh.cleanSeq != cleanSeq {
		s.bgRefresh = bgRefreshCache{rootsKey: rootsKey, cleanSeq: cleanSeq, initialized: true}
	}
	b.updateState, b.envState = s.service.UpdateStatus(), s.service.EnvironmentStatus()
	engineUpdateStatus := s.service.EngineUpdateStatus()
	b.engineUpdates, b.engineUpdateStatus = engineUpdateStatus.Updates, engineUpdateStatus
	b.ready = s.service.Readiness()
}

func (s *viewState) collectRefreshHistory(b *refreshBatch) {
	if b.mask&refreshHistory == 0 {
		return
	}
	b.speedTasks, b.speedHistoryError = s.service.ContextSpeedHistory()
	b.history, b.historyError = s.service.History()
	s.bgRefresh.history = pick(b.historyError == nil, b.history, core.RunHistoryResponse{})
}

func (s *viewState) collectRefreshReports(b *refreshBatch) {
	if b.mask&refreshReports == 0 {
		return
	}
	b.unifiedReports, b.reportsError = s.service.AllReports()
	b.reports = localReportSummaries(b.unifiedReports)
	if b.reportsError == nil {
		s.bgRefresh.reports = b.reports
		b.reportExclusivities = s.service.ReportExclusivities(b.reports)
	} else {
		s.bgRefresh.reports = nil
	}
}

func (s *viewState) collectRefreshRegistryEvidence(b *refreshBatch) {
	effHistory, effReports := s.bgRefresh.history, s.bgRefresh.reports
	if b.mask&refreshRegistry != 0 {
		b.registry, b.modelEvidence = s.service.RegistryAndEvidence(effReports, effHistory)
		b.hasEvidence = true
		return
	}
	if (b.mask&refreshReports != 0 && b.reportsError == nil) || (b.mask&refreshHistory != 0 && b.historyError == nil) {
		b.modelEvidence, b.hasEvidence = s.service.ModelBenchmarkEvidenceWith(effReports, effHistory), true
	}
}

func (s *viewState) collectRefreshProgressAndRuntime(b *refreshBatch) {
	if b.mask&refreshProgress != 0 && (activeRunTask(b.tasks) == nil || s.bgRefresh.progress == nil) {
		if b.ready.CLI.Status == "ok" && b.ready.Workspace.Initialized {
			b.progress, b.progressError = s.service.ProgressCached(s.ctx)
		}
		s.bgRefresh.progress = pick[*inferyard.WorkspaceProgress](b.progressError == nil, b.progress.Progress, nil)
	} else {
		b.progress.Progress = s.bgRefresh.progress
	}
	b.dashboard = s.readDashboard(b.progress.Progress)
	b.serveSupported, b.serviceSnap = s.service.ServeSupported(s.ctx), s.captureServiceStateSnapshot()
	selNode, selGen := b.selectionNode, b.selectionGen
	if selGen == 0 {
		selNode, selGen = s.selectionForRead()
		b.selectionNode, b.selectionGen = selNode, selGen
	}
	b.nodeSnap, b.checks = s.captureNodeStateSnapshotFor(false, selNode, selGen), s.service.EngineChecks()
	b.runtimeRead = s.captureRuntimeReadLocked(selNode, selGen)
}

func (s *viewState) commitRefreshBatch(batch refreshBatch, svc *core.Service) {
	if s.ctx != nil && s.ctx.Err() != nil {
		return
	}
	s.refreshing = false
	if !s.applyRefreshBatch(batch) || batch.mask&refreshEngineVfy == 0 || svc == nil {
		return
	}
	if s.shouldVerifyEngines(batch.mask == refreshAll, s.engineVerifyVisible(), time.Now()) {
		go svc.VerifyEngines()
	}
}

func (s *viewState) engineVerifyVisible() bool {
	switch canonicalPageID(s.selected) {
	case "overview", "models", "engines":
		return true
	case "services":
		return s.serviceParams.open || s.standalone.drawerOpen || hasUnverifiedLocalEngine(s.registry, s.checks)
	case "benchmarks":
		return s.benchmarkNeedsEngineVerify()
	default:
		return false
	}
}

func runTaskDetailID(detail *core.RunTaskDetail) string {
	if detail == nil {
		return ""
	}
	return detail.Task.TaskId
}

func (s *viewState) isHeadlessView() bool {
	return s.win == nil && s.updateWindow == nil
}

func (s *viewState) applyRefreshCoreAndDetail(b refreshBatch) {
	s.device, s.tasks, s.downloads = b.device, b.tasks, b.downloads
	s.sweepsError, s.sweepsPartial = b.sweepsError, b.sweepsPartial
	if b.sweepsError == nil {
		s.reconcileOpenedSweeps(b)
	} else {
		s.sweeps = nil
	}
	prevActiveID := runTaskDetailID(s.activeRunDetail)
	s.runProgress, s.activeRunDetail = b.runProgress, b.activeRunDetail
	if s.detailID == "" {
		nextActiveID := runTaskDetailID(b.activeRunDetail)
		if nextActiveID != prevActiveID {
			s.resetDetailViewState()
			s.viewedDetailTaskID = nextActiveID
		}
	}
	if s.detailID == b.id {
		if b.detailError == nil {
			s.detail = b.detail
		}
		s.detailError = b.detailError
	}
}

func (s *viewState) applyRefreshHistoryAndReports(b refreshBatch, mask refreshMask) {
	if mask&refreshHistory != 0 {
		if b.speedHistoryError == nil {
			s.syncSpeedTasks(b.speedTasks)
		}
		if b.historyError == nil {
			s.history = b.history
		}
		s.historyError = b.historyError
	} else {
		s.syncLiveSpeedCurrent(b.tasks)
	}
	if mask&refreshReports != 0 {
		if b.reportsError == nil {
			s.reports, s.nodes.unifiedReports, s.nodes.reportsLoaded = b.reports, b.unifiedReports, true
		}
		s.reportsError = b.reportsError
		if b.reportExclusivities != nil {
			s.reportExclusivities = b.reportExclusivities
		}
	}
	if (b.hasEvidence || b.full) && b.modelEvidence != nil {
		s.modelEvidence = b.modelEvidence
	}
}

func (s *viewState) applyRefreshRegistry(b refreshBatch) {
	prevEngineName, prevModelName := s.engine, s.model
	prevEnginePath, prevModelPath := s.selectedEnginePath(), s.selectedModelPath()
	s.registry = b.registry
	if !s.applyPendingPolystrataSelection(prevEngineName, prevModelName) {
		s.reconcileSelectedEngine(prevEnginePath)
		s.reconcileSelectedModel(prevModelPath)
		if s.engine == "" {
			s.model = ""
		}
	}
}

func (s *viewState) applyRefreshNodeAndProgress(b refreshBatch, mask refreshMask) {
	s.applyEngineUpdateStatus(b.engineUpdates, b.engineUpdateStatus)
	s.ready = b.ready
	if b.nodeSnap.valid {
		s.applyNodeStateSnapshot(b.nodeSnap)
	} else if s.isHeadlessView() {
		s.syncNodeState()
	}
	s.ensureNodeSwitchRuntimeHook()
	if b.selectionGen == 0 || s.runtimeRead.guard.Matches(b.selectionNode, b.selectionGen) {
		s.applyRuntimeReadCommit(b.runtimeRead)
	}
	if mask&refreshProgress != 0 {
		s.progress = b.progress.Progress
		s.applyDashboard(b.dashboard, b.progressError)
	} else if s.progress != nil {
		if b.dashboard.failure == nil {
			if s.candidateInvalid {
				s.refreshFailure = nil
			}
			s.startup, s.bindingStale, s.candidateInvalid = b.dashboard.startup, b.dashboard.stale, false
		} else if b.dashboard.candidateInvalid && sameCandidatePath(b.dashboard.candidate, s.candidate) {
			s.startup, s.bindingStale, s.candidateInvalid, s.refreshFailure = b.dashboard.startup, b.dashboard.stale, true, b.dashboard.failure
		}
	}
	if b.hasChecks {
		s.checks = b.checks
	} else if s.service != nil && s.isHeadlessView() {
		s.checks = s.service.EngineChecks()
	}
	s.serveSupported, s.serveProbing = b.serveSupported, false
	s.applyServiceStateSnapshot(b.serviceSnap)
	s.applyUpdateState(b.updateState)
	s.applyEnvironmentState(b.envState)
}

func (s *viewState) syncDiscoveryForReadyCLI(ready core.Readiness) {
	if cliKey := emptyText(ready.CLI.Path) + "|" + emptyText(ready.CLI.Version) + "|" + ready.CLI.Status; cliKey != s.discoveryCLI {
		s.discoveryCLI, s.discoveryLoaded = cliKey, false
	}
	if s.service != nil && !s.discoveryLoaded && !s.discovering {
		s.refreshDiscovery()
	}
}
