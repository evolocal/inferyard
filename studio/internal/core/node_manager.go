package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type NodeManager struct {
	service          *Service
	hub              remote.Hub
	storePath        string
	mu               sync.RWMutex
	persistMu        sync.Mutex
	persistGen       uint64
	writtenGen       uint64
	persistDirty     bool
	persistWake      chan struct{}
	records          map[string]NodeRecord
	runtimes         map[string]*RemoteNodeRuntime
	localDisplayName string
	activeViewNode   string
	unsubscribe      func()
	done             chan struct{}
	closed           bool
	bg               sync.WaitGroup
	closeOnce        sync.Once
}

type nodeStoreFile struct {
	Version          int          `json:"version"`
	Nodes            []NodeRecord `json:"nodes"`
	LocalDisplayName string       `json:"local_display_name,omitempty"`
}

func loadNodeStore(path string) (map[string]NodeRecord, string, error) {
	out := map[string]NodeRecord{}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var stored nodeStoreFile
	if json.Unmarshal(raw, &stored) != nil {
		var records []NodeRecord
		if json.Unmarshal(raw, &records) != nil {
			return out, "", nil
		}
		stored.Nodes = records
	}
	for _, r := range stored.Nodes {
		if !validNodeID(r.NodeID) || (r.Transport != NodeTransportMTLS && r.Transport != NodeTransportSSH) {
			continue
		}
		r.DisplayName = cmp.Or(r.DisplayName, r.Hostname)
		out[r.NodeID] = r
	}
	return out, stored.LocalDisplayName, nil
}

func restoreNodeRuntime(record NodeRecord) *RemoteNodeRuntime {
	rt := &RemoteNodeRuntime{
		NodeID:         record.NodeID,
		CLIUpgrade:     CLIUpgradeState{State: CLIUpgradeIdle},
		DeviceSnapshot: DeviceResponse{Snapshot: record.CachedDeviceSnapshot, CapturedAt: record.CachedDeviceCapturedAt},
		AssetsSnapshot: AssetsState{Snapshot: record.CachedAssetsSnapshot, CapturedAt: record.CachedAssetsCapturedAt},
	}
	if len(record.CachedAssetsSnapshot) != 0 {
		if parsed, err := inferyard.ParseAssetScan(record.CachedAssetsSnapshot); err == nil {
			rt.AssetsSnapshot.Parsed = &parsed
		}
	}
	return rt
}

func (m *NodeManager) persistLocked() error {
	gen, records, localName := m.snapshotNodesLocked()
	m.persistDirty = false
	return m.writeNodesToDB(gen, records, localName)
}

func (m *NodeManager) updateRecord(nodeID string, mutate func(*NodeRecord)) (NodeRecord, *ApiError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.records[nodeID]
	if !ok || prev.Revoked {
		return NodeRecord{}, Err("not_found")
	}
	rec := prev
	mutate(&rec)
	m.records[nodeID] = rec
	if m.persistLocked() != nil {
		m.records[nodeID] = prev
		return NodeRecord{}, Err("internal_error")
	}
	return rec, nil
}

func defaultNodeHubConfig(s *Service, configDir string) remote.HubConfig {
	u := s.userSettings()
	return remote.HubConfig{
		DataDir: configDir, TunnelPortMin: remote.DefaultTunnelMin, TunnelPortMax: remote.DefaultTunnelMax,
		CLIVersion: Version, DownloadSource: NormalizeDownloadSource(u.DownloadSource), DownloadProxy: str(u.DownloadProxy),
	}
}

func newNodeManager(s *Service, hub remote.Hub) (*NodeManager, error) {
	configDir := filepath.Dir(s.settingsPath)
	hubConfig := defaultNodeHubConfig(s, configDir)
	defaultHub := hub == nil
	if defaultHub {
		var err error
		if hub, err = remote.NewHub(hubConfig); err != nil {
			return nil, err
		}
	}
	storePath := filepath.Join(configDir, "nodes.json")
	records, localDisplayName, err := loadNodeStoreFromStudioDB(s, storePath)
	if err != nil {
		return nil, err
	}
	m := &NodeManager{
		service: s, hub: hub, storePath: storePath, localDisplayName: localDisplayName,
		persistWake: make(chan struct{}, 1), records: records, runtimes: map[string]*RemoteNodeRuntime{},
		activeViewNode: LocalNodeID, done: make(chan struct{}),
	}
	for nodeID, record := range m.records {
		if !record.Revoked {
			m.runtimes[nodeID] = restoreNodeRuntime(record)
		}
	}
	err = m.hub.Start(s.ctx)
	if defaultHub && errors.Is(err, syscall.EADDRINUSE) {
		_ = m.hub.Close()
		hubConfig.ListenAddr = ":0"
		if m.hub, err = remote.NewHub(hubConfig); err == nil {
			err = m.hub.Start(s.ctx)
		}
	}
	if err != nil {
		return nil, err
	}
	events, unsubscribe := m.hub.SubscribeEvents()
	m.unsubscribe = unsubscribe
	m.goBackground(m.runPersistLoop)
	m.goBackground(func() { m.listen(events) })
	for _, peer := range m.hub.Peers() {
		if peer != nil && peer.Connected() {
			m.peerConnected(peer.Info())
		}
	}
	return m, nil
}

func (s *Service) Nodes() []NodeSnapshot {
	if s.nodes == nil {
		return []NodeSnapshot{s.localNodeSnapshot()}
	}
	return s.nodes.nodes()
}

func (m *NodeManager) nodes() []NodeSnapshot {
	out := []NodeSnapshot{m.service.localNodeSnapshot()}
	m.mu.RLock()
	ids := make([]string, 0, len(m.runtimes))
	for nodeID, rt := range m.runtimes {
		if !m.records[nodeID].Revoked && rt != nil {
			ids = append(ids, nodeID)
		}
	}
	sort.Strings(ids)
	for _, nodeID := range ids {
		snapshot := snapshotRemoteRuntime(m.runtimes[nodeID])
		snapshot.Record = m.records[nodeID]
		out = append(out, snapshot)
	}
	m.mu.RUnlock()
	for i := 1; i < len(out); i++ {
		m.enrichNodeSnapshot(&out[i])
	}
	return out
}

func (s *Service) closeNodesOnShutdown() {
	if s.nodes != nil {
		s.nodes.close()
	}
}

func (m *NodeManager) goBackground(fn func()) {
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return
	}
	m.bg.Add(1)
	m.mu.RUnlock()
	go func() {
		defer m.bg.Done()
		fn()
	}()
}

func (m *NodeManager) close() {
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.closed = true
		close(m.done)
		m.mu.Unlock()
		if m.unsubscribe != nil {
			m.unsubscribe()
		}
		_ = m.hub.Close()
		m.bg.Wait()
	})
}

const (
	hardwareSummaryCacheLimit    = 64
	hardwareSummaryCacheMaxBytes = 512 << 10
)

type hardwareSummaryCacheKey struct {
	raw      string
	snapshot string
}

var (
	hardwareSummaryCacheMu    sync.RWMutex
	hardwareSummaryCache      = map[hardwareSummaryCacheKey]string{}
	hardwareSummaryCacheOrder []hardwareSummaryCacheKey
)

func FormatNodeHardwareSummary(raw string, snapshot json.RawMessage) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" && !strings.HasPrefix(trimmed, "{") {
		return trimmed
	}
	snapTrimmed := strings.TrimSpace(string(snapshot))
	if trimmed == "" && snapTrimmed == "" {
		return ""
	}
	cacheable := len(trimmed)+len(snapTrimmed) <= hardwareSummaryCacheMaxBytes
	var cacheKey hardwareSummaryCacheKey
	if cacheable {
		cacheKey = hardwareSummaryCacheKey{raw: trimmed, snapshot: snapTrimmed}
		hardwareSummaryCacheMu.RLock()
		if cached, ok := hardwareSummaryCache[cacheKey]; ok {
			hardwareSummaryCacheMu.RUnlock()
			return cached
		}
		hardwareSummaryCacheMu.RUnlock()
	}
	summary := formatNodeHardwareSummaryUncached(trimmed, snapTrimmed)
	if cacheable {
		hardwareSummaryCacheMu.Lock()
		if _, exists := hardwareSummaryCache[cacheKey]; !exists {
			if len(hardwareSummaryCacheOrder) >= hardwareSummaryCacheLimit {
				delete(hardwareSummaryCache, hardwareSummaryCacheOrder[0])
				hardwareSummaryCacheOrder = hardwareSummaryCacheOrder[1:]
			}
			hardwareSummaryCache[cacheKey] = summary
			hardwareSummaryCacheOrder = append(hardwareSummaryCacheOrder, cacheKey)
		}
		hardwareSummaryCacheMu.Unlock()
	}
	return summary
}

func formatNodeHardwareSummaryUncached(trimmed, snapTrimmed string) string {
	var parsed map[string]any
	if strings.HasPrefix(trimmed, "{") {
		_ = json.Unmarshal([]byte(trimmed), &parsed)
	}
	if len(parsed) == 0 && len(snapTrimmed) > 0 {
		_ = json.Unmarshal([]byte(snapTrimmed), &parsed)
	}
	if len(parsed) == 0 {
		return ""
	}
	if hw, ok := parsed["hardware"].(map[string]any); ok && len(hw) > 0 {
		parsed = hw
	}
	strField := func(m map[string]any, k string) string { s, _ := m[k].(string); return strings.TrimSpace(s) }
	var parts []string
	if gpu, ok := parsed["gpu"].(map[string]any); ok {
		if devices, ok := gpu["devices"].([]any); ok && len(devices) > 0 {
			if first, ok := devices[0].(map[string]any); ok {
				if name := cmp.Or(strField(first, "name"), strField(first, "model")); name != "" {
					if mib, ok := remoteNumberFloat64(first["memory_total_mib"]); ok && mib >= 1024 {
						parts = append(parts, fmt.Sprintf("%s %.0fGB", name, math.Round(mib/1024)))
					} else if b, ok := remoteNumberFloat64(first["memory_total_bytes"]); ok && b >= float64(1<<30) {
						parts = append(parts, fmt.Sprintf("%s %.0fGB", name, math.Round(b/float64(1<<30))))
					} else {
						parts = append(parts, name)
					}
				}
			}
		} else if model := strField(gpu, "model"); model != "" {
			parts = append(parts, model)
		}
	}
	if len(parts) == 0 {
		if cpu := strField(parsed, "cpu_model"); cpu != "" {
			parts = append(parts, cpu)
		} else if cores, ok := remoteNumberFloat64(parsed["logical_cpus"]); ok && cores > 0 {
			parts = append(parts, fmt.Sprintf("%.0f CPU", cores))
		}
	}
	if memBytes, ok := remoteNumberFloat64(parsed["memory_total_bytes"]); ok && memBytes >= float64(1<<30) {
		parts = append(parts, fmt.Sprintf("%.0fGB RAM", math.Round(memBytes/float64(1<<30))))
	}
	return strings.Join(parts, " · ")
}

func (s *Service) StartNodePairing(ctx context.Context, opts remote.PairingSessionOptions) (remote.PairingSession, *ApiError) {
	if s.nodes == nil {
		return remote.PairingSession{}, Err("not_found")
	}
	u := s.userSettings()
	opts.DownloadSource = cmp.Or(strings.TrimSpace(opts.DownloadSource), NormalizeDownloadSource(u.DownloadSource))
	opts.DownloadProxy = cmp.Or(strings.TrimSpace(opts.DownloadProxy), str(u.DownloadProxy))
	session, err := s.nodes.hub.StartPairingSession(ctx, opts)
	return session, nodeEventError(err)
}

func (s *Service) ActiveNodePairing() (remote.PairingSession, bool) {
	if s.nodes == nil {
		return remote.PairingSession{}, false
	}
	return s.nodes.hub.ActivePairingSession()
}

func (s *Service) CancelNodePairing(code string) *ApiError {
	if s.nodes == nil {
		return Err("not_found")
	}
	return nodeEventError(s.nodes.hub.CancelPairingSession(code))
}

func (s *Service) PendingPairingRequests() []remote.PairingRequest {
	if s.nodes == nil {
		return nil
	}
	return s.nodes.hub.PendingPairingRequests()
}

func (s *Service) DecideNodePairing(decision remote.PairingDecision) (NodeRecord, *ApiError) {
	if s.nodes == nil {
		return NodeRecord{}, Err("not_found")
	}
	credentials, err := s.nodes.hub.DecidePairing(decision)
	if err != nil {
		return NodeRecord{}, nodeEventError(err)
	}
	record, apiErr := s.nodes.registerCredentials(credentials)
	if apiErr == nil {
		s.Bus.Publish("node.updated", map[string]any{"node_id": record.NodeID, "record": record})
	}
	return record, apiErr
}

func (m *NodeManager) registerCredentials(c remote.PairedNodeCredentials) (NodeRecord, *ApiError) {
	if !validNodeID(c.NodeID) {
		return NodeRecord{}, Err("invalid_request")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pairedAt := c.PairedAt
	if pairedAt.IsZero() {
		pairedAt = time.Now().UTC()
	}
	record := NodeRecord{
		NodeID: c.NodeID, DisplayName: cmp.Or(strings.TrimSpace(c.DisplayName), c.Hostname), Hostname: c.Hostname,
		OS: c.OS, Arch: c.Arch, Platform: c.Platform, CLIVersion: c.CLIVersion,
		HardwareSummary: FormatNodeHardwareSummary(c.HardwareSummary, c.DeviceSnapshot),
		Transport:       NodeTransportMTLS, PairedAt: pairedAt,
	}
	m.records[c.NodeID] = record
	if err := m.persistLocked(); err != nil {
		return NodeRecord{}, Err("internal_error")
	}
	rt := m.runtimes[c.NodeID]
	if rt == nil {
		rt = &RemoteNodeRuntime{NodeID: c.NodeID, CLIUpgrade: CLIUpgradeState{State: CLIUpgradeIdle}}
		m.runtimes[c.NodeID] = rt
	}
	peer, connected := m.hub.Peer(c.NodeID)
	rt.mu.Lock()
	rt.Online = connected && peer != nil && peer.Connected()
	rt.DeviceSnapshot.Snapshot = append([]byte(nil), c.DeviceSnapshot...)
	rt.mu.Unlock()
	return record, nil
}
