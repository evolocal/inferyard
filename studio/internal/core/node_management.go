package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/internal/catalog"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/remote"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const nodeProbeTimeout = 5 * time.Second

func (s *Service) RenameNode(nodeID, displayName string) (NodeRecord, *ApiError) {
	displayName = strings.TrimSpace(displayName)
	if displayName == "" || utf8.RuneCountInString(displayName) > 80 {
		return NodeRecord{}, Err("invalid_request")
	}
	m := s.nodes
	if m == nil {
		return NodeRecord{}, Err("not_found")
	}
	var record NodeRecord
	var failure *ApiError
	if nodeID == LocalNodeID {
		m.mu.Lock()
		previous := m.localDisplayName
		m.localDisplayName = displayName
		if m.persistLocked() != nil {
			m.localDisplayName, failure = previous, Err("internal_error")
		}
		m.mu.Unlock()
		record = s.localNodeRecord()
		record.DisplayName = displayName
	} else {
		record, failure = m.updateRecord(nodeID, func(r *NodeRecord) { r.DisplayName = displayName })
	}
	if failure != nil {
		return NodeRecord{}, failure
	}
	s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "record": record})
	if nodeID != LocalNodeID {
		s.Bus.Publish("node.tunnel.updated", map[string]any{"node_id": nodeID})
	}
	return record, nil
}

func (s *Service) ProbeNode(ctx context.Context, nodeID string) (NodeProbeResult, *ApiError) {
	if nodeID == LocalNodeID {
		_ = s.RefreshDevice()
		return NodeProbeResult{NodeID: nodeID, Online: true, CheckedAt: time.Now().UTC()}, nil
	}
	m := s.nodes
	if m == nil || !validNodeID(nodeID) || m.runtime(nodeID) == nil {
		return NodeProbeResult{}, Err("not_found")
	}
	if ctx == nil {
		ctx = s.ctx
	}
	pingCtx, cancel := context.WithTimeout(ctx, nodeProbeTimeout)
	defer cancel()
	var ping struct {
		OK                 *bool  `json:"ok"`
		CLIVersion         string `json:"cli_version"`
		AutostartInstalled *bool  `json:"autostart_installed"`
	}
	start := time.Now()
	pingErr := m.call(pingCtx, nodeID, remote.MethodNodePing, struct{}{}, &ping)
	latencyMS, checkedAt := max(1, int(time.Since(start).Milliseconds())), time.Now().UTC()
	if pingErr != nil && pingErr.Code == "method_not_found" {
		if _, peerErr := m.peer(nodeID); peerErr == nil {
			pingErr = nil
		}
	}
	if pingErr == nil && ping.OK != nil && !*ping.OK {
		pingErr = Err("remote_rpc_failed")
	}
	result := NodeProbeResult{NodeID: nodeID, Online: pingErr == nil, CheckedAt: checkedAt, Error: pingErr}

	m.mu.Lock()
	record, rt := m.records[nodeID], m.runtimes[nodeID]
	if rt == nil || record.Revoked {
		m.mu.Unlock()
		return NodeProbeResult{}, Err("not_found")
	}
	if result.Online {
		result.LatencyMS, record.LastSeenAt = &latencyMS, &checkedAt
		if ping.CLIVersion != "" {
			record.CLIVersion = ping.CLIVersion
		}
		if ping.AutostartInstalled != nil {
			record.AutostartInstalled = ping.AutostartInstalled
		}
		m.records[nodeID] = record
	}
	result.LastSeenAt = record.LastSeenAt
	rt.mu.Lock()
	rt.Online, rt.LastChecked, rt.LastProbeErr, rt.LatencyMS = result.Online, &checkedAt, pingErr, result.LatencyMS
	rt.mu.Unlock()
	var persistErr error
	if result.Online {
		persistErr = m.persistLocked()
	}
	m.mu.Unlock()

	if result.Online {
		m.syncNodeLibrary(ctx, nodeID)
	}
	s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "online": result.Online})
	if persistErr != nil {
		return result, Err("internal_error")
	}
	return result, nil
}

func (s *Service) ProbeAllNodes(ctx context.Context) ([]NodeProbeResult, *ApiError) {
	m := s.nodes
	var ids []string
	if m != nil {
		m.mu.RLock()
		for nodeID, record := range m.records {
			if !record.Revoked {
				ids = append(ids, nodeID)
			}
		}
		m.mu.RUnlock()
	}
	slices.Sort(ids)
	if ctx == nil {
		ctx = s.ctx
	}
	results := make([]NodeProbeResult, len(ids))
	var wg sync.WaitGroup
	for i, nodeID := range ids {
		wg.Go(func() {
			probeCtx, cancel := context.WithTimeout(ctx, nodeProbeTimeout)
			defer cancel()
			results[i], _ = s.ProbeNode(probeCtx, nodeID)
		})
	}
	wg.Wait()
	return slices.DeleteFunc(results, func(r NodeProbeResult) bool { return r.NodeID == "" }), nil
}

func (s *Service) RemoveNodeWithOptions(nodeID string, opts NodeRemoveOptions) *ApiError {
	m := s.nodes
	if m == nil || !validNodeID(nodeID) {
		return Err("invalid_request")
	}
	m.mu.RLock()
	record, ok := m.records[nodeID]
	m.mu.RUnlock()
	if !ok || record.Revoked {
		return Err("not_found")
	}
	if err := m.hub.RevokeNode(nodeID); err != nil {
		return nodeEventError(err)
	}
	m.mu.Lock()
	record = m.records[nodeID]
	record.Revoked = true
	m.records[nodeID] = record
	delete(m.runtimes, nodeID)
	if m.activeViewNode == nodeID {
		m.activeViewNode = LocalNodeID
	}
	err := m.persistLocked()
	m.mu.Unlock()

	var failure *ApiError
	if err != nil {
		failure = Err("internal_error")
	} else if opts.CleanCachedReports {
		_, failure = s.CleanRemoteReportCache(nodeID)
	}
	s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "record": record})
	s.Bus.Publish("node.tunnel.updated", map[string]any{"node_id": nodeID})
	return failure
}

func (s *Service) GetNodeModelRoots(ctx context.Context, nodeID string) (NodeModelRoots, *ApiError) {
	if s.nodes == nil {
		return NodeModelRoots{}, Err("not_found")
	}
	return s.nodes.getNodeModelRoots(ctx, nodeID)
}

func (s *Service) AddNodeModelRoot(ctx context.Context, nodeID, dirPath string) (NodeModelRoots, *ApiError) {
	return s.changeNodeModelRoot(ctx, nodeID, dirPath, "add")
}

func (s *Service) RemoveNodeModelRoot(ctx context.Context, nodeID, dirPath string) (NodeModelRoots, *ApiError) {
	return s.changeNodeModelRoot(ctx, nodeID, dirPath, "remove")
}

func (s *Service) setNodeRootsCall(ctx context.Context, nodeID, dirPath, method string, params any, refreshDevice bool) (NodeModelRoots, *ApiError) {
	if !validOpaqueRemotePath(dirPath) {
		return NodeModelRoots{}, Err("invalid_request")
	}
	if s.nodes == nil {
		return NodeModelRoots{}, Err("not_found")
	}
	var roots NodeModelRoots
	if err := s.nodes.call(ctx, nodeID, method, params, &roots); err != nil {
		return NodeModelRoots{}, err
	}
	failure := s.nodes.cacheNodeModelRoots(nodeID, roots)
	if refreshDevice {
		s.nodes.refreshNodeLibraryAssets(ctx, nodeID)
	} else {
		_, _ = s.nodes.refreshNodeAssets(ctx, nodeID, false)
	}
	return roots, failure
}

func (s *Service) changeNodeModelRoot(ctx context.Context, nodeID, dirPath, action string) (NodeModelRoots, *ApiError) {
	return s.setNodeRootsCall(ctx, nodeID, dirPath, remote.MethodNodeModelRootsSet, map[string]string{"action": action, "path": dirPath}, false)
}

func (s *Service) SetNodeWorkspace(ctx context.Context, nodeID, dirPath string) (NodeModelRoots, *ApiError) {
	return s.setNodeRootsCall(ctx, nodeID, dirPath, remote.MethodNodeWorkspaceSet, map[string]string{"path": dirPath}, true)
}

func (s *Service) StartNodeDownload(ctx context.Context, nodeID string, req NodeDownloadStartRequest) (RemoteDownloadTask, *ApiError) {
	if req.Kind != "model" && req.Kind != "engine" {
		return RemoteDownloadTask{}, Err("invalid_request")
	}
	if s.nodes == nil {
		return RemoteDownloadTask{}, Err("not_found")
	}
	if req.Kind == "engine" && (!req.Upgrade || req.BuildID != "") && (req.Family != "" || req.ReleaseID != "" || req.BuildID != "") {
		if err := s.nodes.fillNodeEngineDownload(nodeID, &req); err != nil {
			return RemoteDownloadTask{}, err
		}
	}
	settings := s.Settings().Effective
	if strings.TrimSpace(req.Source) == "" && !(req.Kind == "engine" && req.InstallMode == "managed_venv") {
		req.Source = settings.DownloadSource
	}
	hfEndpoint := ""
	if req.Kind == "model" {
		hfEndpoint = s.hfEndpointOverride()
		if len(req.Companions) == 0 && strings.TrimSpace(req.SourceURL) != "" {
			if doc, _ := BundledCatalogData(); doc != nil {
				if art, ok := catalog.FindArtifactByIDOrURL(doc, req.SourceURL); ok && len(art.CompanionFiles) > 0 {
					preferMS := strings.Contains(strings.ToLower(req.SourceURL), "://modelscope.cn/")
					req.Companions = provisioning.CompanionSpecsForCatalogArtifact(*art, preferMS)
				}
			}
		}
	}
	params := struct {
		NodeDownloadStartRequest
		ProxyOrigin string `json:"proxy_origin,omitempty"`
		HFEndpoint  string `json:"hf_endpoint,omitempty"`
	}{req, str(settings.DownloadProxy), hfEndpoint}
	return s.nodes.callNodeDownload(ctx, nodeID, remote.MethodNodeDownloadStart, params)
}

func (s *Service) CancelNodeDownload(ctx context.Context, nodeID, taskID string) (RemoteDownloadTask, *ApiError) {
	if !validRemoteCacheID(taskID) {
		return RemoteDownloadTask{}, Err("invalid_request")
	}
	if s.nodes == nil {
		return RemoteDownloadTask{}, Err("not_found")
	}
	return s.nodes.callNodeDownload(ctx, nodeID, remote.MethodNodeDownloadCancel, map[string]string{"task_id": taskID})
}

func (m *NodeManager) callNodeDownload(ctx context.Context, nodeID, method string, params any) (RemoteDownloadTask, *ApiError) {
	var raw json.RawMessage
	if err := m.call(ctx, nodeID, method, params, &raw); err != nil {
		return RemoteDownloadTask{}, err
	}
	task, err := decodeNodeDownload(raw)
	if err != nil {
		return RemoteDownloadTask{}, Err("remote_rpc_failed")
	}
	m.ingestRemoteDownload(nodeID, task)
	return task, nil
}

func hasTerminalRemoteDownloadLocked(rt *RemoteNodeRuntime, taskID string) bool {
	for _, existing := range rt.Downloads {
		if existing.TaskID == taskID {
			return isTerminalRemoteDownload(existing.State)
		}
	}
	return false
}

func enqueueRemoteDownloadDoneAtSeqLocked(rt *RemoteNodeRuntime, task RemoteDownloadTask, minSeq uint64) {
	if rt.completingDownloads == nil {
		rt.completingDownloads = make(map[string]completingRemoteDownload)
	}
	if prev, exists := rt.completingDownloads[task.TaskID]; exists {
		prev.task, prev.minScanSeq = task, min(prev.minScanSeq, minSeq)
		rt.completingDownloads[task.TaskID] = prev
		return
	}
	rt.completingOrder++
	rt.completingDownloads[task.TaskID] = completingRemoteDownload{task: task, minScanSeq: minSeq, order: rt.completingOrder}
}

func (m *NodeManager) commitCompletedDownloadsLocked(nodeID string, rt *RemoteNodeRuntime) {
	if len(rt.completingDownloads) == 0 {
		return
	}
	var ready []completingRemoteDownload
	for id, entry := range rt.completingDownloads {
		if entry.minScanSeq <= rt.appliedAssetsSeq {
			ready = append(ready, entry)
			delete(rt.completingDownloads, id)
		}
	}
	slices.SortFunc(ready, func(a, b completingRemoteDownload) int { return cmp.Compare(a.order, b.order) })
	for _, entry := range ready {
		if updated, _ := upsertNodeDownload(rt, entry.task); updated {
			m.service.Bus.Publish("node.download.updated", map[string]any{"node_id": nodeID, "download": entry.task})
		}
	}
}

func (m *NodeManager) ensureDownloadAssetRefresh(nodeID string, rt *RemoteNodeRuntime) {
	rt.mu.Lock()
	if rt.downloadRefreshQueued || rt.librarySyncPending > 0 || len(rt.completingDownloads) == 0 {
		rt.mu.Unlock()
		return
	}
	rt.downloadRefreshQueued = true
	rt.mu.Unlock()
	m.goBackground(func() {
		for {
			var wg sync.WaitGroup
			wg.Go(func() { _, _ = m.refreshNodeDevice(m.service.ctx, nodeID, false) })
			_, assetsErr := m.refreshNodeAssets(m.service.ctx, nodeID, false)
			wg.Wait()
			rt.mu.Lock()
			if assetsErr != nil || rt.librarySyncPending > 0 || len(rt.completingDownloads) == 0 {
				rt.downloadRefreshQueued = false
				rt.mu.Unlock()
				return
			}
			rt.mu.Unlock()
		}
	})
}

func (m *NodeManager) ingestRemoteDownload(nodeID string, task RemoteDownloadTask) {
	if task.State != "done" {
		m.updateNodeDownload(nodeID, task)
		return
	}
	rt := m.runtime(nodeID)
	if rt == nil {
		return
	}
	rt.mu.Lock()
	if hasTerminalRemoteDownloadLocked(rt, task.TaskID) {
		rt.mu.Unlock()
		return
	}
	enqueueRemoteDownloadDoneAtSeqLocked(rt, task, rt.assetsScanSeq+1)
	rt.mu.Unlock()
	m.ensureDownloadAssetRefresh(nodeID, rt)
}

func (s *Service) DeleteNodeAsset(ctx context.Context, nodeID, targetPath, kind string) *ApiError {
	if !validOpaqueRemotePath(targetPath) {
		return Err("invalid_request")
	}
	if s.nodes == nil {
		return Err("not_found")
	}
	params := map[string]string{"target": targetPath}
	if kind != "" {
		params["kind"] = kind
	}
	if err := s.nodes.call(ctx, nodeID, remote.MethodNodeAssetDelete, params, nil); err != nil {
		return err
	}
	s.nodes.refreshNodeLibraryAssets(ctx, nodeID)
	s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID})
	return nil
}

func NodeCLIOutdated(nodeVersion, hubVersion string) bool {
	node, okNode := version.ParseSemver(strings.TrimSpace(nodeVersion))
	hub, okHub := version.ParseSemver(strings.TrimSpace(hubVersion))
	return okNode && okHub && version.CompareSemver(node, hub) < 0
}

func (s *Service) UpgradeNode(ctx context.Context, nodeID string) (NodeRecord, *ApiError) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.nodes == nil || !validNodeID(nodeID) {
		return NodeRecord{}, Err("not_found")
	}
	snap, failure := s.onlineNode(nodeID)
	if failure != nil {
		return NodeRecord{}, failure
	}
	target := strings.TrimPrefix(strings.TrimSpace(Version), "v")
	if !NodeCLIOutdated(snap.Record.CLIVersion, target) {
		return NodeRecord{}, Conflict("node_upgrade_not_needed")
	}
	nodeOS := cmp.Or(strings.TrimSpace(snap.Record.OS), strings.TrimSpace(snap.Record.Platform))
	bridge := strings.TrimPrefix(strings.TrimSpace(nodeUpgradeBridgeVersion), "v")
	if needsBridgeUpgradeHop(snap.Record.CLIVersion, target, bridge) {
		return s.upgradeNodeTwoHop(ctx, nodeID, bridge, target, nodeOS)
	}
	if failure := s.dispatchNodeUpgrade(ctx, nodeID, target, target, nodeOS); failure != nil {
		return NodeRecord{}, failure
	}
	return s.waitForNodeUpgrade(ctx, nodeID, target)
}
