package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) activeNodeID() string {
	return pick(s.remoteView(), s.nodes.activeID, core.LocalNodeID)
}

func (s *viewState) activeNodeOnline() bool {
	return !s.remoteView() || s.activeNode().Online
}

func (s *viewState) activeRegistry() core.Registry {
	if !s.remoteView() {
		return s.registry
	}
	return s.cachedRemoteRegistry(s.activeNode())
}

func (s *viewState) activeDevice() core.DeviceResponse {
	if !s.remoteView() {
		return s.device
	}
	return s.activeNode().DeviceSnapshot
}

func (s *viewState) activeStarterRecommendation() core.StarterRecommendation {
	if !s.remoteView() {
		return s.starterRecommendation()
	}
	rec, _ := core.ParseStarterRecommendation(s.activeDevice().Snapshot)
	return rec
}

func (s *viewState) activeEngineUpdatesStatus() core.EngineUpdatesStatus {
	if !s.remoteView() {
		return s.engineUpdateStatus
	}
	return s.cachedRemoteEngineUpdates(s.activeNode())
}

func (s *viewState) activeEngineUpdateMap() map[string]core.EngineUpdateInfo {
	if !s.remoteView() {
		return s.engineUpdates
	}
	return s.activeEngineUpdatesStatus().Updates
}

func (s *viewState) activeEngineUpdateChecking() bool {
	if !s.remoteView() {
		return s.engineUpdateChecking()
	}
	return s.nodes.engineUpdatesChecking[s.activeNodeID()] || s.activeEngineUpdatesStatus().State == core.EngineUpdateCheckChecking
}

func (s *viewState) activeDownloads() []core.RemoteDownloadTask {
	if s.remoteView() {
		node := s.activeNode()
		return visibleRemoteDownloads(node.Downloads, s.nodes.engineUpdateTargets[node.Record.NodeID])
	}
	if len(s.downloads) == 0 {
		return nil
	}
	out := make([]core.RemoteDownloadTask, 0, len(s.downloads))
	for _, dl := range s.downloads {
		if s.isDownloadDismissed(dl) {
			continue
		}
		var total int64
		if dl.TotalBytes != nil {
			total = *dl.TotalBytes
		}
		var speed float64
		if dl.BytesPerSecond != nil {
			speed = *dl.BytesPerSecond
		}
		out = append(out, core.RemoteDownloadTask{
			TaskID: dl.TaskId, Kind: dl.Kind, Title: cmp.Or(dl.DisplayName, dl.OutName),
			Source: dl.ModelSource, SourceURL: dl.SourceUrl, State: dl.State,
			DownloadedBytes: dl.DownloadedBytes, TotalBytes: total, BytesPerSecond: speed,
			Percent: cmp.Or(dl.OverallPercent, dl.Percent), StartedAt: dl.StartedAt, FinishedAt: dl.FinishedAt,
		})
	}
	return out
}

func (s *viewState) renderActiveDownloadsCard(scope downloadsScope) {
	downloads := scopedRemoteDownloads(s.activeDownloads(), scope)
	if s.remoteView() {
		node := s.activeNode()
		collapseReveal("active-downloads-card-"+node.Record.NodeID, len(downloads) > 0, 0, func() {
			s.renderRemoteDownloadsCard(node, downloads)
		})
		return
	}
	collapseReveal("active-downloads-card-local", len(downloads) > 0, 0, func() {
		t := design.TokensOf()
		design.ApplyMaterial(ui.Column().Key("library-downloads-card").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.Padding)), design.MaterialCard).Children(func() {
			hRow(t.Space.Rel.Atomic, func() {
				ui.Text(tr("downloads.section.tasks")).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
				smBadge(strconv.Itoa(len(downloads)), design.StateNeutral, badgeSoft)
			})
			cardDivider()
			vStack(0, func() { s.downloadsView(scope) })
		})
	})
}

func (s *viewState) renderActiveLibraryDrawers() {
	s.modelEngineDialog()
	if s.remoteView() {
		node := s.activeNode()
		s.remoteModelDrawer(node, nodeAssetScan(node))
		s.remoteEngineDrawer(node)
		s.renderModelFamilyDrawer()
		return
	}
	s.standaloneDrawer()
	s.standaloneStopDialog()
	s.downloadsEngineDrawer()
	s.downloadsModelDrawer()
	s.renderModelFamilyDrawer()
}

func (s *viewState) activeEngineUpdateTaskActive(eng core.EngineAsset, upd core.EngineUpdateInfo) bool {
	if !s.remoteView() {
		return s.engineUpdateTaskActive(eng, upd)
	}
	node := s.activeNode()
	targets := s.nodes.engineUpdateTargets[node.Record.NodeID]
	sameFamilyCount := 0
	if upd.Action == core.EngineUpdateActionVenv && strings.TrimSpace(eng.Family) != "" {
		for _, other := range s.activeRegistry().Engines {
			if strings.EqualFold(strings.TrimSpace(other.Family), strings.TrimSpace(eng.Family)) {
				sameFamilyCount++
			}
		}
	}
	for _, dl := range node.Downloads {
		if terminal(dl.State) || dl.Kind != "engine" {
			continue
		}
		if owner, tracked := targets[dl.TaskID]; tracked {
			if owner == eng.Name {
				return true
			}
			continue
		}
		if upd.DownloadURL != "" {
			if strings.EqualFold(dl.SourceURL, upd.DownloadURL) {
				return true
			}
			continue
		}
		if upd.Action == core.EngineUpdateActionVenv && sameFamilyCount > 1 {
			continue
		}
		if wantTitle := strings.TrimSpace(upd.Family + " " + upd.LatestVersion); wantTitle != "" && strings.EqualFold(strings.TrimSpace(dl.Title), wantTitle) {
			return true
		}
	}
	return false
}

func (s *viewState) checkActiveEngineUpdates() {
	if !s.remoteView() {
		s.checkEngineUpdatesAction()
		return
	}
	node := s.activeNode()
	nodeID := node.Record.NodeID
	if !node.Online || nodeID == "" {
		return
	}
	checkFn := s.nodes.checkEngineUpdatesFn
	if checkFn == nil && s.service != nil {
		checkFn = s.service.CheckNodeEngineUpdates
	}
	if checkFn == nil {
		return
	}
	setMap(&s.nodes.engineUpdatesChecking, nodeID, true)
	s.performRemoteAction("check-node-engine-updates", func() (string, *core.ApiError) {
		status, err := checkFn(s.nodeContext(), nodeID)
		s.updateView(func() {
			delete(s.nodes.engineUpdatesChecking, nodeID)
			setMap(&s.nodes.engineUpdates, nodeID, status)
		})
		if err != nil {
			return "", err
		}
		if status.UpdatableCount > 0 {
			return l10n.TRf("models.engine.toast.check_found", "count", status.UpdatableCount), nil
		}
		return l10n.TR("models.engine.toast.check_up_to_date"), nil
	})
}

func (s *viewState) startRemoteEngineUpdateByName(node core.NodeSnapshot, engName string) {
	nodeID := node.Record.NodeID
	if !node.Online || nodeID == "" || strings.TrimSpace(engName) == "" {
		return
	}
	if s.nodes.updateEngineFn == nil && s.service != nil {
		req, err := s.service.BuildNodeEngineUpdateRequest(nodeID, engName)
		if err != nil {
			s.submissionFailed(err)
			return
		}
		s.requestNodeDownloadWithTarget(node, req, engName, nil)
		return
	}
	updateFn := s.nodes.updateEngineFn
	if updateFn == nil {
		return
	}
	s.performRemoteAction("update-node-engine", func() (string, *core.ApiError) {
		task, err := updateFn(s.nodeContext(), nodeID, engName)
		if err != nil {
			return "", err
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateView(func() {
			if task.TaskID != "" {
				setNestedMap(&s.nodes.engineUpdateTargets, nodeID, task.TaskID, engName)
			}
			s.applyNodeStateSnapshot(nodeSnap)
		})
		return l10n.TRf("models.engine.toast.update_started", "name", engName), nil
	})
}

func (s *viewState) updateActiveEngine(eng core.EngineAsset, upd core.EngineUpdateInfo) {
	if !s.remoteView() {
		s.startOneClickEngineUpdate(eng, upd)
		return
	}
	s.startRemoteEngineUpdateByName(s.activeNode(), eng.Name)
}

func (s *viewState) resetTargetTransientSelections() {
	s.clearModelsReturn()
	s.modelCatalog.engineFilter, s.modelCatalog.engineName, s.modelCatalog.drawerOpen = "all", "", false
	s.modelLibrary.catalogPage = 0
	s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = "all", "", 0
	s.nodes.catalog, s.nodes.catalogNodeID = nil, ""
	s.nodes.remoteCustomURL, s.nodes.remoteModelDetails, s.nodes.remoteEngineDetails, s.nodes.remoteEngineUpgradePath = "", "", "", ""
	s.nodes.remoteEngineUpgradeExplicit = false
	s.nodes.remoteEngineSelection = downloadsUIState{}
	s.nodes.serviceFormOpen, s.nodes.benchmarkFormOpen, s.nodes.cleanNodeConfirm, s.nodes.logOpen = false, false, false, false
	s.nodes.serviceModel, s.nodes.serviceEngine, s.nodes.serviceContext, s.nodes.servicePort, s.nodes.benchmarkConfigs = "", "", "", "", ""
	s.nodes.logReqSeq++
	s.cleanArtifactsConfirm, s.serviceParams.open, s.serviceUsage.open, s.standalone.drawerOpen, s.overviewHwExpanded = false, false, false, false, false
	s.failure, s.failurePage = nil, ""
	s.standalone.resetNodeScopedState()
	s.standalone.syncPreparingView(s.activeNodeID())
	s.extCheckDialog, s.pendingDeletePreset, s.pendingDestructive, s.pendingModelDownload, s.pendingProcessClose, s.resumeSource = extConnCheckDialogState{}, nil, destructiveRequest{}, nil, pendingProcessCloseState{}, nil
	s.pendingTaskSelection, s.skipAutoModelAdopt = nil, false
	s.probeReuseSeq++
	s.probingReuse = false
	if s.sweep != nil {
		s.sweep.confirmServices = nil
	}
	if s.speed != nil && s.speed.current != nil && !s.speed.current.active() {
		s.speed.current = nil
	}
	s.closeOpenedReport()
	s.nodes.compareOpen, s.benchFlowOpen, s.detailID = false, false, ""
}

func sanitizeRemoteOutName(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func remoteEngineMatchesBuild(eng core.EngineAsset, familyID string, release core.EngineRelease, build core.EnginePlatformBuild) bool {
	if !strings.EqualFold(strings.TrimSpace(eng.Family), familyID) {
		return false
	}
	if familyID != "llama-cpp" {
		return true
	}
	wantCUDA := strings.Contains(strings.ToLower(build.Variant), "cuda") || strings.Contains(strings.ToLower(build.Profile), "cuda")
	if wantCUDA != strings.Contains(strings.ToLower(eng.Distribution), "cuda") {
		return false
	}
	engPrism := strings.Contains(strings.ToLower(eng.Version), "prism") || strings.Contains(strings.ToLower(eng.Distribution), "prism")
	relPrism := strings.Contains(strings.ToLower(release.Version), "prism") || strings.Contains(strings.ToLower(release.Distribution), "prism")
	return engPrism == relPrism
}

func remoteEngineRequestForTarget(node core.NodeSnapshot, family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild, explicitMode bool, explicitReplacePath string) (core.NodeDownloadStartRequest, string, bool) {
	req := remoteEngineRequest(node, family, release, build)
	reg := core.ProjectNodeRegistry(node)
	isNewer := func(installedVer string) bool {
		c, ok := core.CompareEngineVersions(installedVer, release.Version)
		return ok && c < 0
	}
	if explicitMode {
		explicit := strings.TrimSpace(explicitReplacePath)
		for _, eng := range reg.Engines {
			if explicit != "" && eng.Path == explicit && eng.Deletable && isNewer(eng.Version) {
				req.Upgrade, req.ReplacePath = true, eng.Path
				return req, eng.Name, true
			}
		}
		return req, "", false
	}
	var matches []core.EngineAsset
	for _, eng := range reg.Engines {
		if eng.Deletable && remoteEngineMatchesBuild(eng, family.ID, release, build) && isNewer(eng.Version) {
			matches = append(matches, eng)
		}
	}
	if len(matches) == 1 {
		req.Upgrade, req.ReplacePath = true, matches[0].Path
		return req, matches[0].Name, true
	}
	return req, "", false
}

func remoteEngineExactBuildInstalled(node core.NodeSnapshot, family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild) bool {
	for _, eng := range core.ProjectNodeRegistry(node).Engines {
		if remoteEngineMatchesBuild(eng, family.ID, release, build) {
			if c, ok := core.CompareEngineVersions(eng.Version, release.Version); ok && c == 0 {
				return true
			}
		}
	}
	return false
}

func (s *viewState) syncRemoteSpeedCurrent(node core.NodeSnapshot) {
	w := s.speed
	if w == nil || w.current == nil || w.current.nodeID != node.Record.NodeID {
		return
	}
	for _, job := range node.Jobs {
		if job.Task.TaskId == w.current.id && job.Task.ContextSpeed != nil {
			updated := speedFromTask(job.Task)
			updated.nodeID = node.Record.NodeID
			preserveSpeedResult(w.current, updated)
			w.current = updated
			return
		}
	}
}

func (s *viewState) syncRemoteSpeedHistory() {
	w := s.ensureSpeedWorkspace()
	var localOnly, remoteItems []*speedTask
	for _, item := range w.history {
		if item != nil && item.nodeID == "" {
			localOnly = append(localOnly, item)
		}
	}
	for _, snap := range s.nodes.snapshots {
		if snap.Record.NodeID == "" || snap.Record.NodeID == core.LocalNodeID {
			continue
		}
		for _, job := range snap.Jobs {
			if job.Task.Kind != "context_speed" || job.Task.ContextSpeed == nil {
				continue
			}
			r := speedFromTask(job.Task)
			r.nodeID = snap.Record.NodeID
			if w.current != nil && w.current.nodeID == snap.Record.NodeID && w.current.id == r.id {
				preserveSpeedResult(w.current, r)
				w.current = r
			}
			remoteItems = append(remoteItems, r)
		}
	}
	w.history = append(localOnly, remoteItems...)
}

func (s *viewState) cancelRemoteBenchmarkJob(actionKey, nodeID, jobID, toastKey string, afterSync func()) {
	if nodeID == "" || jobID == "" {
		return
	}
	cancelFn := s.nodes.cancelBenchmarkFn
	if cancelFn == nil && s.service != nil {
		cancelFn = s.service.CancelNodeBenchmark
	}
	if cancelFn == nil {
		return
	}
	s.performRemoteAction(actionKey, func() (string, *core.ApiError) {
		if _, err := cancelFn(s.nodeContext(), nodeID, jobID); err != nil {
			return "", err
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateView(func() {
			s.applyNodeStateSnapshot(nodeSnap)
			if afterSync != nil {
				afterSync()
			}
		})
		return l10n.TR(toastKey), nil
	})
}

func (s *viewState) cancelRemoteSpeed(nodeID, id string) {
	s.cancelRemoteBenchmarkJob("cancel-remote-speed", nodeID, id, "speed.toast.cancel_requested", nil)
}

func (s *viewState) openRemoteSpeed(nodeID string, task core.RunTask) {
	r := speedFromTask(task)
	r.nodeID = nodeID
	s.openRemoteSpeedTask(r)
}

func (s *viewState) openRemoteSpeedTask(selected *speedTask) {
	if selected == nil || selected.nodeID == "" {
		return
	}
	w := s.ensureSpeedWorkspace()
	s.closeOpenedReport()
	s.selected, s.reportsTab = "reports", reportsTabSpeed
	readFn := s.nodes.readContextSpeedFn
	if readFn == nil && s.service != nil {
		readFn = s.service.ReadNodeContextSpeed
	}
	if readFn == nil {
		cp := *selected
		cp.samples, cp.summary, cp.result = nil, nil, nil
		w.opened = &cp
		return
	}
	nodeID, taskID := selected.nodeID, selected.id
	s.loadSpeedTaskAsync(selected, func() (inferyard.ContextSpeedResult, *core.ApiError) {
		return readFn(s.nodeContext(), nodeID, taskID)
	})
}

func (s *viewState) selectRemoteTask(id string) {
	s.syncViewedDetailTask(id)
	s.selected, s.benchFlowOpen, s.detailID = "benchmarks", false, id
	s.refreshRemoteViewedDetail()
}

func (s *viewState) refreshRemoteViewedDetail() {
	if !s.remoteView() || s.detailID == "" {
		return
	}
	nodeID := s.activeNodeID()
	if s.nodes.nodeRunDetailFn != nil {
		if d, err := s.nodes.nodeRunDetailFn(nodeID, s.detailID); err == nil {
			s.detail, s.detailError = &d, nil
			return
		}
	}
	if s.service != nil {
		if d, err := s.service.NodeRunDetail(nodeID, s.detailID); err == nil {
			s.detail, s.detailError = &d, nil
			return
		}
	}
	for _, job := range s.activeNode().Jobs {
		if job.Task.TaskId == s.detailID {
			d := core.RunTaskDetail{Task: job.Task, Progress: job.Progress, Resources: job.Resources}
			s.detail, s.detailError = &d, nil
			return
		}
	}
}

func (s *viewState) cancelRemoteTaskByID(jobID string) {
	s.cancelRemoteBenchmarkJob("cancel-remote-job", s.activeNodeID(), jobID, "dashboard.toast.cancel_requested", s.refreshRemoteViewedDetail)
}
