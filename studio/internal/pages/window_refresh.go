package pages

import (
	"slices"
	"sync"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

type bgRefreshCache struct {
	rootsKey       string
	cleanSeq       uint64
	initialized    bool
	bootstrapEpoch uint64
	bootstrapReady core.Readiness
	bootstrapTasks []core.RunTask
	history        core.RunHistoryResponse
	reports        []core.ReportSummary
	progress       *inferyard.WorkspaceProgress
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
	if updates != nil {
		s.engineUpdates = updates
	}
	if status.State != "" || status.Updates != nil {
		s.engineUpdateStatus = status
	}
}

func syncLocalDeviceIntoNodeSnap(snap *nodeStateSnapshot, device core.DeviceResponse) {
	if !snap.valid || !snap.hasNodeState {
		return
	}
	for i := range snap.snapshots {
		if snap.snapshots[i].Record.NodeID == core.LocalNodeID {
			snap.snapshots[i].DeviceSnapshot = device
			snap.snapshots[i].Refreshing = device.Refreshing || snap.snapshots[i].AssetsSnapshot.AssetsRefreshing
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
	settingsEpoch, envState := s.settingsSequence(), s.service.EnvironmentStatus()
	ready, settings := s.service.Readiness(), s.service.Settings()
	downloadGen := s.downloadEventGen.Load()
	tasks, downloads := s.service.RunTasks(), s.service.Downloads()
	updateState := s.service.UpdateStatus()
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
		wg                 sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		// Populate Registry first so EngineUpdateStatus immediately reuses the cached registry snapshot.
		registry = s.service.Registry()
		engineUpdateStatus = s.service.EngineUpdateStatus()
		checks = s.service.EngineChecks()
	}()
	go func() {
		defer wg.Done()
		sweeps, sweepsSkipped, sweepsErr = s.service.ListSweepsStatus()
	}()
	go func() {
		defer wg.Done()
		svcSnap = s.captureServiceStateSnapshot()
		nodeSnap = s.captureNodeStateSnapshotFor(false, selNode, selGen)
		rtSync = s.captureRuntimeReadLocked(selNode, selGen)
		chatSnap = s.service.ChatSnapshot()
	}()
	wg.Wait()
	device := s.service.Device()
	syncLocalDeviceIntoNodeSnap(&nodeSnap, device)
	if s.ctx.Err() != nil {
		return
	}
	s.bgRefresh = bgRefreshCache{
		rootsKey:       refreshRootsKey(settings.Effective),
		cleanSeq:       s.cleanArtifactsSeq.Load(),
		initialized:    true,
		bootstrapEpoch: settingsEpoch,
		bootstrapReady: ready,
		bootstrapTasks: tasks,
	}
	serveSupported := s.service.ServeSupported(s.ctx)
	eagerVerify := ready.CLI.Status == "ok" && s.win != nil && hasUnverifiedLocalEngine(registry, checks)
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
		if downloadGen == s.downloadEventGen.Load() {
			s.downloads = downloads
		}
		s.sweepsError, s.sweepsPartial = sweepsErr, sweepsErr == nil && sweepsSkipped > 0
		s.sweeps = pick[[]core.SweepRecord](sweepsErr == nil, sweeps, nil)
		s.markSweepsChanged()
		s.registry, s.checks = registry, checks
		s.reconcileSelectedEngine("")
		s.reconcileSelectedModel("")
		if s.engine == "" {
			s.model = ""
		}
		s.applyServiceStateSnapshot(svcSnap)
		s.applyChatSnapshot(chatSnap)
		s.applyUpdateState(updateState)
		s.applyEnvironmentState(envState)
		s.applyEngineUpdateStatus(engineUpdateStatus.Updates, engineUpdateStatus)
		if s.initDir == "" {
			s.initDir = emptyText(ready.Workspace.Path)
		}
		if eagerVerify {
			s.lastEngineVerification = time.Now()
		}
		s.serveSupported, s.serveProbing, s.hydrating, s.refreshing, s.loaded = serveSupported, false, true, true, true
	})
	if eagerVerify && s.win != nil {
		go s.service.VerifyEngines()
	}
}

// hydrateAfterBootstrap loads only the heavy Phase-2 data (history, reports,
// workspace progress, model evidence, and dashboard binding) not already
// populated by bootstrap(), avoiding a redundant full refreshAll pass on startup.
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
	epoch := s.bgRefresh.bootstrapEpoch
	ready := s.bgRefresh.bootstrapReady
	tasks := s.bgRefresh.bootstrapTasks
	s.detailMu.Lock()
	reqID, reqSweep := s.requestedDetail, s.requestedSweepID
	s.detailMu.Unlock()
	batch := refreshBatch{
		epoch:         epoch,
		mask:          refreshHistory | refreshReports | refreshProgress,
		ready:         ready,
		tasks:         tasks,
		id:            reqID,
		openedSweepID: reqSweep,
	}
	needProgress := activeRunTask(tasks) == nil
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		batch.speedTasks, batch.speedHistoryError = s.service.ContextSpeedHistory()
	}()
	go func() {
		defer wg.Done()
		batch.history, batch.historyError = s.service.History()
	}()
	go func() {
		defer wg.Done()
		s.collectRefreshReportsStage(&batch)
	}()
	if needProgress && ready.CLI.Status == "ok" && ready.Workspace.Initialized {
		wg.Add(1)
		go func() {
			defer wg.Done()
			batch.progress, batch.progressError = s.service.ProgressCached(s.ctx)
		}()
	}
	if reqID != "" || activeRunTask(tasks) != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.collectRefreshTaskDetails(&batch)
		}()
	}
	wg.Wait()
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
			if svc != nil && !s.isHeadlessView() {
				s.scheduleStaleRefreshRetry(refreshAll)
			}
			return
		}
		if batch.activeRunDetail != nil || batch.detail != nil || batch.detailError != nil {
			s.applyHydratedTaskDetails(batch)
		}
		s.applyRefreshHistoryAndReports(batch, batch.mask)
		s.progress = batch.progress.Progress
		s.applyDashboard(batch.dashboard, batch.progressError)
		s.hydrating = false
		s.loaded = true
		s.syncDiscoveryForReadyCLI(batch.ready)
		if svc != nil && s.shouldVerifyEngines(false, s.engineVerifyVisible(), time.Now()) {
			go svc.VerifyEngines()
		}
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
	batch := refreshBatch{
		epoch:         s.settingsSequence(),
		mask:          mask,
		hasChecks:     true,
		selectionNode: selNode,
		selectionGen:  selGen,
	}
	s.updateView(func() { s.refreshing = true })

	// Stage 1 (sync): settings/status, bgRefresh invalidation, live core & detail snapshots.
	s.collectRefreshSettingsAndStatus(&batch)
	batch.downloadGen = s.downloadEventGen.Load()
	batch.tasks, batch.downloads = s.service.RunTasks(), s.service.Downloads()
	s.detailMu.Lock()
	batch.id, batch.openedSweepID = s.requestedDetail, s.requestedSweepID
	s.detailMu.Unlock()
	cachedProgress := s.bgRefresh.progress
	needProgress := mask&refreshProgress != 0 && (activeRunTask(batch.tasks) == nil || cachedProgress == nil)

	// Stage 2 (parallel): strictly disjoint fields of batch, zero writes to s.bgRefresh.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.collectRefreshSweepsAndDetails(&batch)
	}()
	go func() {
		defer wg.Done()
		s.collectRefreshProgressAndRuntimeStage(&batch, needProgress, cachedProgress)
	}()
	if mask&(refreshRegistry|refreshEngineVfy) != 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Pre-warm Registry in parallel with History/AllReports when refreshRegistry is requested,
			// so Stage 3 RegistryAndEvidence hits the warm cache and EngineUpdateStatus reuses it.
			if mask&refreshRegistry != 0 {
				_ = s.service.Registry()
			}
			engineUpdateStatus := s.service.EngineUpdateStatus()
			batch.engineUpdates, batch.engineUpdateStatus = engineUpdateStatus.Updates, engineUpdateStatus
		}()
	}
	if mask&refreshHistory != 0 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			batch.speedTasks, batch.speedHistoryError = s.service.ContextSpeedHistory()
		}()
		go func() {
			defer wg.Done()
			batch.history, batch.historyError = s.service.History()
		}()
	}
	if mask&refreshReports != 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.collectRefreshReportsStage(&batch)
		}()
	}
	wg.Wait()

	// Stage 3: sequential bgRefresh commit, then registry/evidence + dashboard.
	s.commitBgRefreshStage(&batch, needProgress)
	s.collectRefreshRegistryAndDashboard(&batch)

	if s.ctx.Err() != nil {
		return
	}
	batch.device = s.service.Device()
	syncLocalDeviceIntoNodeSnap(&batch.nodeSnap, batch.device)
	svc := s.service
	s.updateView(func() { s.commitRefreshBatch(batch, svc) })
}

func (s *viewState) benchmarkNeedsEngineVerify() bool {
	if s.task.stage == "prepare_candidate" {
		return true
	}
	if s.progress == nil || s.progress.DefaultScopeComplete {
		return false
	}
	return s.progress.NextAction == "prepare_candidate" ||
		(s.progress.NextAction == "device_check" && s.skipsLegacyDevicePreflight())
}

type refreshBatch struct {
	epoch                      uint64
	full                       bool
	mask                       refreshMask
	device                     core.DeviceResponse
	tasks                      []core.RunTask
	downloadGen                uint64
	downloads                  []core.DownloadTask
	sweeps                     []core.SweepRecord
	sweepsPartial              bool
	sweepsError                *core.ApiError
	openedSweepID              string
	openedSweep                core.SweepRecord
	openedSweepErr             *core.ApiError
	openedSweepFetched         bool
	speedTasks                 []core.RunTask
	speedHistoryError          *core.ApiError
	runProgress                *core.RunProgress
	activeRunDetail            *core.RunTaskDetail
	id                         string
	detail                     *core.RunTaskDetail
	detailError                *core.ApiError
	settings                   core.SettingsResponse
	history                    core.RunHistoryResponse
	reports                    []core.ReportSummary
	unifiedReports             []core.UnifiedReportSummary
	historyError, reportsError *core.ApiError
	ready                      core.Readiness
	progress                   core.ProgressResponse
	progressError              *core.ApiError
	dashboard                  dashboardSnapshot
	registry                   core.Registry
	checks                     core.EngineCheckOverview
	hasChecks                  bool
	nodeSnap                   nodeStateSnapshot
	runtimeRead                runtimeReadCommit
	selectionNode              string
	selectionGen               uint64
	updateState                core.UpdateState
	envState                   core.EnvironmentState
	serveSupported             bool
	serviceSnap                serviceStateSnapshot
	hasEvidence                bool
	modelEvidence              map[string]core.ModelEvidenceSummary
	reportExclusivities        map[string]string
	engineUpdates              map[string]core.EngineUpdateInfo
	engineUpdateStatus         core.EngineUpdatesStatus
}

func (s *viewState) reconcileOpenedSweeps(b refreshBatch) {
	prevOpened, hadPrevOpened := core.SweepRecord{}, false
	prevLoadErr := s.sweepResult != nil && s.sweepResult.loadError != nil
	oid := s.openedSweepID()
	if oid != "" {
		prevOpened, hadPrevOpened = s.findSweepRecord(oid)
	}
	s.sweeps = b.sweeps
	s.markSweepsChanged()
	if oid == "" || s.service == nil {
		return
	}
	applyLoaded := func(loaded core.SweepRecord, loadErr *core.ApiError, setError bool) {
		if loadErr != nil {
			if setError {
				s.sweepResultUI().loadError = loadErr
			}
			return
		}
		if setError {
			s.sweepResultUI().loadError = nil
		}
		s.upsertSweepRecord(loaded)
	}
	loadOpened := func(setError bool) {
		if b.openedSweepFetched && b.openedSweepID == oid {
			applyLoaded(b.openedSweep, b.openedSweepErr, setError)
			return
		}
		if s.win == nil && s.updateWindow == nil {
			loaded, loadErr := s.service.LoadSweep(oid)
			applyLoaded(loaded, loadErr, setError)
			return
		}
		svc, targetID := s.service, oid
		go func() {
			loaded, loadErr := svc.LoadSweep(targetID)
			s.updateViewIfActive(func() {
				if s.openedSweepID() != targetID {
					return
				}
				applyLoaded(loaded, loadErr, setError)
			})
		}()
	}
	rec, found := s.findSweepRecord(oid)
	if !found {
		loadOpened(true)
		return
	}
	s.sweepResultUI().loadError = nil
	if hadPrevOpened {
		preserveSweepQualityBackfill(&rec, prevOpened)
		s.upsertSweepRecord(rec)
	}
	if (prevLoadErr || !hadPrevOpened) && sweepNeedsQualityBackfill(rec) {
		loadOpened(false)
	}
}

func effectiveRefreshMask(b refreshBatch) refreshMask {
	return pick(b.full && b.mask == refreshNone, refreshAll, b.mask)
}

func (s *viewState) applyRefreshBatch(b refreshBatch) bool {
	if !s.refreshBatchCurrent(b.epoch) {
		return false
	}
	mask := effectiveRefreshMask(b)
	s.applyRefreshCoreAndDetail(b)
	s.applySettings(b.settings)
	s.applyRefreshHistoryAndReports(b, mask)
	if mask&refreshRegistry != 0 {
		s.applyRefreshRegistry(b)
	}
	s.applyRefreshNodeAndProgress(b, mask)
	if mask&(refreshHistory|refreshReports) == (refreshHistory | refreshReports) {
		s.hydrating = false
	}
	s.loaded = true
	s.syncDiscoveryForReadyCLI(b.ready)
	return true
}
