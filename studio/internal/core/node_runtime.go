package core

import (
	"cmp"
	"encoding/json"
	"inferyard/studio/internal/remote"
	"net"
	"net/netip"
	"sync"
	"time"
)

func (m *NodeManager) listen(events <-chan remote.HubEvent) {
	for {
		select {
		case <-m.done:
			return
		case <-m.service.ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			m.handleEvent(event)
		}
	}
}

func (m *NodeManager) handleEvent(event remote.HubEvent) {
	switch event.Type {
	case remote.HubEventPairingRequested:
		m.service.Bus.Publish("node.pairing_requested", map[string]any{"node_id": event.NodeID, "request": event.Pairing})
	case remote.HubEventPairingResolved:
		m.service.Bus.Publish("node.pairing_resolved", map[string]any{"node_id": event.NodeID, "request": event.Pairing, "reason": event.Reason})
	case remote.HubEventPeerConnected:
		if event.Peer != nil {
			m.peerConnected(*event.Peer)
		}
	case remote.HubEventPeerDisconnected:
		m.peerDisconnected(event.NodeID)
	case remote.HubEventPeerEvent:
		m.handlePeerEvent(event)
	case remote.HubEventTunnelOpened, remote.HubEventTunnelClosed:
		m.refreshTunnels(event.NodeID, event.Tunnel)
	case remote.HubEventResyncRequired:
		m.scheduleResync(event.NodeID)
	}
}

func (m *NodeManager) scheduleResync(nodeID string) {
	m.goBackground(func() {
		m.resyncNodes(nodeID)
	})
}

func (m *NodeManager) resyncNodes(targetNodeID string) {
	connected := map[string]remote.NodePeerInfo{}
	for _, peer := range m.hub.Peers() {
		if peer != nil && peer.Connected() {
			info := peer.Info()
			if targetNodeID == "" || info.NodeID == targetNodeID {
				connected[info.NodeID] = info
			}
		}
	}
	m.mu.RLock()
	var offlineIDs []string
	for id, rt := range m.runtimes {
		if targetNodeID != "" && id != targetNodeID {
			continue
		}
		if _, isOnline := connected[id]; !isOnline && rt != nil {
			rt.mu.RLock()
			wasOnline := rt.Online
			rt.mu.RUnlock()
			if wasOnline {
				offlineIDs = append(offlineIDs, id)
			}
		}
	}
	m.mu.RUnlock()
	for _, id := range offlineIDs {
		m.peerDisconnected(id)
	}
	var wg sync.WaitGroup
	for id, info := range connected {
		id, info := id, info
		wg.Go(func() {
			if rt := m.runtime(id); rt == nil {
				m.peerConnected(info)
			} else {
				rt.mu.Lock()
				wasOnline := rt.Online
				if wasOnline {
					rt.librarySyncPending++
				}
				rt.mu.Unlock()
				if !wasOnline {
					m.peerConnected(info)
				} else {
					m.syncPeerRuntimeWithHandle(id, rt)
				}
			}
			m.refreshTunnels(id, nil)
		})
	}
	wg.Wait()
}

func (m *NodeManager) peerConnected(info remote.NodePeerInfo) {
	if !validNodeID(info.NodeID) {
		return
	}
	nowTime := time.Now().UTC()
	m.mu.Lock()
	record := m.records[info.NodeID]
	if record.Revoked {
		m.mu.Unlock()
		return
	}
	record.NodeID, record.Hostname = info.NodeID, info.Hostname
	record.DisplayName = cmp.Or(record.DisplayName, info.Hostname)
	record.OS, record.Arch, record.Platform, record.CLIVersion = info.OS, info.Arch, info.Platform, info.CLIVersion
	if summary := FormatNodeHardwareSummary(info.HardwareSummary, info.DeviceSnapshot); summary != "" {
		record.HardwareSummary = summary
	}
	record.Transport, record.LastSeenAt = cmp.Or(info.Transport, NodeTransportMTLS), &nowTime
	record.LastRemoteAddr, record.NetworkHint, record.AutostartInstalled = info.RemoteAddr, nodeNetworkHint(info.RemoteAddr), &info.AutostartInstalled
	if record.PairedAt.IsZero() {
		record.PairedAt = nowTime
	}
	rt := m.runtimes[info.NodeID]
	if rt == nil {
		rt = restoreNodeRuntime(record)
		m.runtimes[info.NodeID] = rt
	}
	startSync := !m.closed
	rt.mu.Lock()
	rt.Online, rt.LastProbeErr = true, nil
	if startSync {
		rt.librarySyncPending++
	}
	if isDeviceSnapshot(info.DeviceSnapshot) {
		setNodeDeviceSnapshot(&record, rt, info.DeviceSnapshot, nowTime.Format(time.RFC3339Nano))
	}
	rt.mu.Unlock()
	m.records[info.NodeID] = record
	m.schedulePersistLocked()
	if startSync {
		m.bg.Add(1)
	}
	m.mu.Unlock()
	m.service.Bus.Publish("node.updated", map[string]any{"node_id": info.NodeID, "record": record})
	if startSync {
		go func() {
			defer m.bg.Done()
			m.syncPeerRuntimeWithHandle(info.NodeID, rt)
		}()
	}
}

var tailscaleNodeNetwork = netip.MustParsePrefix("100.64.0.0/10")

func nodeNetworkHint(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	ip = ip.Unmap()
	switch {
	case tailscaleNodeNetwork.Contains(ip):
		return "Tailscale"
	case ip.IsPrivate() || ip.IsLoopback():
		return "LAN"
	default:
		return ""
	}
}

func setNodeDeviceSnapshot(record *NodeRecord, rt *RemoteNodeRuntime, snapshot json.RawMessage, captured string) {
	raw := append(json.RawMessage(nil), snapshot...)
	record.CachedDeviceSnapshot, record.CachedDeviceCapturedAt = raw, &captured
	rt.DeviceSnapshot = DeviceResponse{Snapshot: raw, CapturedAt: &captured}
}

func (m *NodeManager) cacheNodeDevice(nodeID string, snapshot json.RawMessage, startedAt time.Time, refreshSeq uint64) *ApiError {
	m.mu.Lock()
	rt := m.runtimes[nodeID]
	if rt == nil {
		m.mu.Unlock()
		return Err("not_found")
	}
	record := m.records[nodeID]
	rt.mu.Lock()
	if (refreshSeq > 0 && refreshSeq < rt.appliedDeviceSeq) || newerNodeSnapshot(rt.DeviceSnapshot.CapturedAt, startedAt) {
		rt.mu.Unlock()
		m.mu.Unlock()
		return nil
	}
	rt.appliedDeviceSeq = max(rt.appliedDeviceSeq, refreshSeq)
	setNodeDeviceSnapshot(&record, rt, snapshot, startedAt.Format(time.RFC3339Nano))
	rt.mu.Unlock()
	m.records[nodeID] = record
	gen, raw, err := m.snapshotStoreLocked()
	if err == nil {
		m.persistDirty = false
	}
	m.mu.Unlock()
	if err == nil {
		_ = m.writeStoreBytes(gen, raw)
	}
	return nil
}

func (m *NodeManager) peerDisconnected(nodeID string) {
	rt := m.runtime(nodeID)
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.Online, rt.Refreshing = false, false
	rt.mu.Unlock()
	m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "online": false})
}

func decodeNodePayload(raw json.RawMessage, keys []string, out any) error {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) == nil {
		for _, key := range keys {
			if payload, ok := envelope[key]; ok && len(payload) > 0 && string(payload) != "null" {
				return json.Unmarshal(payload, out)
			}
		}
	}
	return json.Unmarshal(raw, out)
}

func (m *NodeManager) runtime(nodeID string) *RemoteNodeRuntime {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.runtimes[nodeID]
}

func (m *NodeManager) handlePeerEvent(event remote.HubEvent) {
	rt := m.runtime(event.NodeID)
	if rt == nil {
		return
	}
	switch event.EventName {
	case remote.EventServiceUpdated:
		if service, err := decodeRemoteService(event.Payload); err == nil {
			m.publishServiceUpdate(event.NodeID, service, "", "")
		}
	case remote.EventServiceExited:
		if record, err := decodeRemoteRecord(event.Payload, []string{"notice", "exit", "service"}); err == nil {
			if crashed, hasCrashed := record["crashed"].(bool); (hasCrashed && !crashed) || record["status"] == "stopped" || record["state"] == "stopped" {
				if service, svcErr := decodeRemoteService(event.Payload); svcErr == nil {
					m.publishServiceUpdate(event.NodeID, service, "", "")
				}
				return
			}
		}
		notice, err := decodeRemoteExitNotice(event.Payload)
		if err != nil {
			notice = ServiceExitNotice{LogTail: []string{string(event.Payload)}}
		}
		notice.ID = cmp.Or(notice.ID, uuid())
		rt.mu.Lock()
		for i := range rt.Services {
			if rt.Services[i].ServiceID == notice.ServiceID {
				notice.PresetName = cmp.Or(notice.PresetName, rt.Services[i].PresetName)
				if notice.RequestedPort == 0 && rt.Services[i].RequestedPort > 0 {
					notice.RequestedPort = rt.Services[i].RequestedPort
				}
				rt.Services[i].State = "exited"
			}
		}
		rt.ExitNotices = append([]ServiceExitNotice{notice}, rt.ExitNotices...)
		rt.mu.Unlock()
		m.service.Bus.Publish("node.service.exited", map[string]any{"node_id": event.NodeID, "notice": notice})
	case remote.EventJobUpdated:
		job, err := decodeRemoteJob(event.Payload)
		if err != nil || job.Task.TaskId == "" {
			return
		}
		rt.mu.Lock()
		prevState, reportID := upsertRemoteJob(rt, job)
		rt.mu.Unlock()
		m.service.Bus.Publish("node.job.updated", map[string]any{"node_id": event.NodeID, "job": job.Task})
		if job.Task.State == "done" && reportID != "" && prevState != "done" {
			nodeID, repID := event.NodeID, reportID
			m.goBackground(func() { m.autoSyncJobReport(nodeID, repID) })
		}
	case remote.EventJobProgress:
		m.updateRemoteJobProgress(rt, event)
	case remote.EventDeviceUpdated:
		var snapshot json.RawMessage
		if decodeNodePayload(event.Payload, []string{"snapshot", "device"}, &snapshot) == nil && isDeviceSnapshot(snapshot) &&
			m.cacheNodeDevice(event.NodeID, snapshot, time.Now().UTC(), 0) == nil {
			m.service.Bus.Publish("node.updated", map[string]any{"node_id": event.NodeID, "device": snapshot})
		}
	case remote.EventDownloadUpdated:
		if task, err := decodeNodeDownload(event.Payload); err == nil {
			m.ingestRemoteDownload(event.NodeID, task)
		}
	}
}

func (m *NodeManager) publishServiceUpdate(nodeID string, service EngineState, clearExitModel, clearExitEngine string) {
	if rt := m.runtime(nodeID); rt != nil {
		rt.mu.Lock()
		upsertRemoteService(rt, service)
		if clearExitModel != "" || clearExitEngine != "" {
			kept := rt.ExitNotices[:0]
			for _, n := range rt.ExitNotices {
				if n.ServiceID != service.ServiceID && !(n.Model == clearExitModel && n.Engine == clearExitEngine) {
					kept = append(kept, n)
				}
			}
			rt.ExitNotices = kept
		}
		rt.mu.Unlock()
	}
	m.service.Bus.Publish("node.service.updated", map[string]any{"node_id": nodeID, "service": service})
}

func (m *NodeManager) publishJobUpdates(nodeID string, jobs ...RemoteNodeJob) {
	if rt := m.runtime(nodeID); rt != nil {
		rt.mu.Lock()
		for _, job := range jobs {
			upsertRemoteJob(rt, job)
		}
		rt.mu.Unlock()
	}
	for _, job := range jobs {
		m.service.Bus.Publish("node.job.updated", map[string]any{"node_id": nodeID, "job": job.Task})
	}
}

func upsertRemoteService(rt *RemoteNodeRuntime, service EngineState) {
	for i := range rt.Services {
		if rt.Services[i].ServiceID == service.ServiceID {
			if service.PresetName == "" && rt.Services[i].PresetName != "" && rt.Services[i].ContextSize == service.ContextSize {
				service.PresetName = rt.Services[i].PresetName
			}
			if service.RequestedPort == 0 && rt.Services[i].RequestedPort > 0 && (service.Port == 0 || rt.Services[i].RequestedPort == service.Port) {
				service.RequestedPort = rt.Services[i].RequestedPort
			}
			rt.Services[i] = service
			return
		}
	}
	rt.Services = append(rt.Services, service)
}

func upsertRemoteJob(rt *RemoteNodeRuntime, job RemoteNodeJob) (prevState string, reportID string) {
	for i := range rt.Jobs {
		if rt.Jobs[i].Task.TaskId == job.Task.TaskId {
			prevState = rt.Jobs[i].Task.State
			if job.Progress != nil {
				rt.Jobs[i].Progress = clone(job.Progress)
			}
			if len(job.Resources) > 0 {
				rt.Jobs[i].Resources = appendResources(nil, job.Resources)
			}
			rt.Jobs[i].RemoteReportID = cmp.Or(job.RemoteReportID, rt.Jobs[i].RemoteReportID)
			rt.Jobs[i].Completeness = cmp.Or(job.Completeness, rt.Jobs[i].Completeness)
			rt.Jobs[i].Task = job.Task
			normalizeRemoteLiveJobState(&rt.Jobs[i])
			return prevState, rt.Jobs[i].RemoteReportID
		}
	}
	if len(job.Resources) > 0 {
		job.Resources = appendResources(nil, job.Resources)
	}
	rt.Jobs = append([]RemoteNodeJob{job}, rt.Jobs...)
	return "", job.RemoteReportID
}

func (m *NodeManager) updateRemoteJobProgress(rt *RemoteNodeRuntime, event remote.HubEvent) {
	var payload struct {
		JobID     string           `json:"job_id"`
		TaskID    string           `json:"task_id"`
		RunID     string           `json:"run_id"`
		Progress  *RunProgress     `json:"progress"`
		Resources []ResourceSample `json:"resources"`
	}
	if json.Unmarshal(event.Payload, &payload) != nil || (payload.Progress == nil && len(payload.Resources) == 0) {
		return
	}
	jobID := cmp.Or(payload.JobID, payload.TaskID)
	rt.mu.Lock()
	for i := range rt.Jobs {
		if rt.Jobs[i].Task.TaskId == jobID {
			if payload.Progress != nil {
				rt.Jobs[i].Progress = clone(payload.Progress)
				normalizeRemoteLiveJobState(&rt.Jobs[i])
			}
			if len(payload.Resources) > 0 {
				rt.Jobs[i].Resources = appendResources(rt.Jobs[i].Resources, payload.Resources)
			}
			if payload.RunID != "" {
				rt.Jobs[i].Task.RunId = ptr(payload.RunID)
			}
		}
	}
	rt.mu.Unlock()
	m.service.Bus.Publish("node.job.updated", map[string]any{"node_id": event.NodeID, "job_id": jobID, "progress": payload.Progress})
}

func (m *NodeManager) autoSyncJobReport(nodeID, remoteReportID string) {
	if m.service != nil && remoteReportID != "" {
		_, _ = m.service.SyncNodeReport(m.service.ctx, nodeID, remoteReportID)
	}
}

func (m *NodeManager) refreshTunnels(nodeID string, tunnel *remote.TunnelInfo) {
	if nodeID == "" && tunnel != nil {
		nodeID = tunnel.NodeID
	}
	if rt := m.runtime(nodeID); rt != nil {
		all := m.hub.Tunnels()
		filtered := make([]remote.TunnelInfo, 0, len(all))
		for _, item := range all {
			if item.NodeID == nodeID {
				filtered = append(filtered, item)
			}
		}
		rt.mu.Lock()
		rt.Tunnels = filtered
		rt.mu.Unlock()
	}
	m.service.Bus.Publish("node.tunnel.updated", map[string]any{"node_id": nodeID, "tunnel": tunnel})
}
