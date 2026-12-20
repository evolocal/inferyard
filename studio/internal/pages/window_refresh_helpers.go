package pages

import (
	"slices"
	"sync"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func (s *viewState) collectRefreshSweepsAndDetails(b *refreshBatch) {
	sweeps, sweepsSkipped, sweepsErr := s.service.ListSweepsStatus()
	b.sweeps, b.sweepsPartial, b.sweepsError = sweeps, sweepsErr == nil && sweepsSkipped > 0, sweepsErr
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
	b.ready = s.service.Readiness()
}

func (s *viewState) collectRefreshReportsStage(b *refreshBatch) {
	b.unifiedReports, b.reportsError = s.service.AllReports()
	b.reports = localReportSummaries(b.unifiedReports)
	if b.reportsError == nil {
		b.reportExclusivities = s.service.ReportExclusivities(b.reports)
	}
}

func (s *viewState) collectRefreshProgressAndRuntimeStage(b *refreshBatch, needProgress bool, cachedProgress *inferyard.WorkspaceProgress) {
	if needProgress {
		if b.ready.CLI.Status == "ok" && b.ready.Workspace.Initialized {
			b.progress, b.progressError = s.service.ProgressCached(s.ctx)
		}
	} else {
		b.progress.Progress = cachedProgress
	}
	b.serveSupported, b.serviceSnap = s.service.ServeSupported(s.ctx), s.captureServiceStateSnapshot()
	selNode, selGen := b.selectionNode, b.selectionGen
	b.nodeSnap, b.checks = s.captureNodeStateSnapshotFor(false, selNode, selGen), s.service.EngineChecks()
	b.runtimeRead = s.captureRuntimeReadLocked(selNode, selGen)
}

func (s *viewState) commitBgRefreshStage(b *refreshBatch, needProgress bool) {
	if b.mask&refreshHistory != 0 {
		s.bgRefresh.history = pick(b.historyError == nil, b.history, core.RunHistoryResponse{})
	}
	if b.mask&refreshReports != 0 {
		if b.reportsError == nil {
			s.bgRefresh.reports = b.reports
		} else {
			s.bgRefresh.reports = nil
		}
	}
	if needProgress {
		s.bgRefresh.progress = pick[*inferyard.WorkspaceProgress](b.progressError == nil, b.progress.Progress, nil)
	}
}

func (s *viewState) collectRefreshRegistryEvidenceWith(b *refreshBatch, effHistory core.RunHistoryResponse, effReports []core.ReportSummary) {
	if b.mask&refreshRegistry != 0 {
		b.registry, b.modelEvidence = s.service.RegistryAndEvidence(effReports, effHistory)
		b.hasEvidence = true
		return
	}
	if (b.mask&refreshReports != 0 && b.reportsError == nil) || (b.mask&refreshHistory != 0 && b.historyError == nil) {
		b.modelEvidence, b.hasEvidence = s.service.ModelBenchmarkEvidenceWith(effReports, effHistory), true
	}
}

func (s *viewState) collectRefreshRegistryAndDashboard(b *refreshBatch) {
	effHistory, effReports := s.bgRefresh.history, s.bgRefresh.reports
	prog := b.progress.Progress
	if b.mask&refreshRegistry != 0 && prog != nil {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			s.collectRefreshRegistryEvidenceWith(b, effHistory, effReports)
		}()
		go func() {
			defer wg.Done()
			b.dashboard = s.readDashboard(prog)
		}()
		wg.Wait()
		return
	}
	s.collectRefreshRegistryEvidenceWith(b, effHistory, effReports)
	b.dashboard = s.readDashboard(prog)
}

func (s *viewState) commitRefreshBatch(batch refreshBatch, svc *core.Service) {
	if s.ctx != nil && s.ctx.Err() != nil {
		return
	}
	s.refreshing = false
	mask := effectiveRefreshMask(batch)
	if !s.applyRefreshBatch(batch) {
		if mask != refreshNone && svc != nil && !s.isHeadlessView() {
			s.scheduleStaleRefreshRetry(mask)
		}
		return
	}
	if mask&refreshEngineVfy == 0 || svc == nil {
		return
	}
	if s.shouldVerifyEngines(mask == refreshAll, s.engineVerifyVisible(), time.Now()) {
		go svc.VerifyEngines()
	}
}

func (s *viewState) scheduleStaleRefreshRetry(mask refreshMask) {
	if mask == refreshNone || s.service == nil || s.ctx == nil || s.ctx.Err() != nil {
		return
	}
	s.staleRetryMu.Lock()
	s.staleRetryMask |= mask
	start := !s.staleRetryRunning
	if start {
		s.staleRetryRunning = true
	}
	s.staleRetryMu.Unlock()
	if start {
		go s.drainStaleRefreshRetries()
	}
}

func (s *viewState) drainStaleRefreshRetries() {
	for {
		s.staleRetryMu.Lock()
		mask := s.staleRetryMask
		s.staleRetryMask = refreshNone
		if mask == refreshNone || s.ctx == nil || s.ctx.Err() != nil {
			s.staleRetryRunning = false
			s.staleRetryMu.Unlock()
			return
		}
		s.staleRetryMu.Unlock()
		s.refreshMask(mask)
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

func (s *viewState) applyHydratedTaskDetails(b refreshBatch) {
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

func (s *viewState) applyRefreshCoreAndDetail(b refreshBatch) {
	s.device, s.tasks = b.device, b.tasks
	if b.downloadGen == s.downloadEventGen.Load() {
		s.downloads = b.downloads
	}
	s.sweepsError, s.sweepsPartial = b.sweepsError, b.sweepsPartial
	if b.sweepsError == nil {
		s.reconcileOpenedSweeps(b)
	} else {
		s.sweeps = nil
		s.markSweepsChanged()
	}
	s.applyHydratedTaskDetails(b)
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
	if s.remoteView() {
		s.registry = b.registry
		return
	}
	prevEngineName, prevModelName := s.engine, s.model
	prevEnginePath, prevModelPath := s.selectedEnginePath(), s.selectedModelPath()
	s.registry = b.registry
	if !s.applyPendingTaskBenchmarkSelection(prevEngineName, prevModelName, prevEnginePath, prevModelPath) {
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

func (s *viewState) pageNeedsDiscovery() bool {
	switch canonicalPageID(s.selected) {
	case "services", "benchmarks", "chat":
		return true
	default:
		return false
	}
}

func (s *viewState) syncDiscoveryForReadyCLI(ready core.Readiness) {
	if cliKey := emptyText(ready.CLI.Path) + "|" + emptyText(ready.CLI.Version) + "|" + ready.CLI.Status; cliKey != s.discoveryCLI {
		s.discoveryCLI, s.discoveryLoaded = cliKey, false
	}
	if s.service != nil && !s.discoveryLoaded && !s.discovering && s.pageNeedsDiscovery() {
		s.refreshDiscovery()
	}
}

func eventsNeedRuntimeSlicePoll(events []core.Event) bool {
	for _, ev := range events {
		switch ev.Type {
		case "node.updated", "node.switched", "node.service.updated", "node.service.exited", "service.exit", "job.updated":
			return true
		case "node.job.updated":
			if !nodeJobEventProgressOnly(ev.Data) {
				return true
			}
		}
	}
	return false
}

func (s *viewState) recordHiddenWake(events []core.Event, reset bool) {
	mask := refreshMaskFor(events, reset)
	if mask == refreshNone {
		mask = refreshCore
	}
	chatDirty := false
	for _, ev := range events {
		if ev.Type == "chat.updated" {
			chatDirty = true
		}
		if ev.Type == "remote_report.imported" || (ev.Type == "node.job.updated" && nodeJobEventTerminal(ev.Data)) {
			mask |= refreshReports
		}
	}
	s.hiddenMu.Lock()
	s.hiddenMask |= mask
	if chatDirty {
		s.hiddenChatDirty = true
	}
	s.hiddenMu.Unlock()
	s.hiddenDirty.Store(true)
}

func (s *viewState) takeHiddenPending() (refreshMask, bool, bool) {
	s.hiddenMu.Lock()
	mask, chatDirty := s.hiddenMask, s.hiddenChatDirty
	s.hiddenMask, s.hiddenChatDirty = refreshNone, false
	s.hiddenMu.Unlock()
	dirty := s.hiddenDirty.Swap(false)
	return mask, chatDirty, dirty
}

func (s *viewState) flushHiddenCatchUp(mask refreshMask, chatDirty bool) {
	if s.service == nil || (s.ctx != nil && s.ctx.Err() != nil) {
		return
	}
	if chatDirty {
		snap := s.service.ChatSnapshot()
		s.updateViewIfActive(func() { s.applyChatSnapshot(snap) })
	}
	if mask != refreshNone {
		s.refreshMask(mask)
	}
}
