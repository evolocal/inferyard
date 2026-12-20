package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
	"maps"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	LocalNodeID        = "local"
	NodeTransportLocal = "local"
	NodeTransportMTLS  = "mtls"
	NodeTransportSSH   = "ssh_reverse"

	CLIUpgradeIdle      = "idle"
	CLIUpgradeChecking  = "checking"
	CLIUpgradeUpgrading = "upgrading"
	CLIUpgradeFailed    = "failed"

	nodeProbeTimeout = 5 * time.Second
)

var (
	tailscaleNodeNetwork        = netip.MustParsePrefix("100.64.0.0/10")
	nodeUpgradeCallTimeout      = 20 * time.Minute
	nodeUpgradeReconnectTimeout = 3 * time.Minute
	nodeUpgradePollInterval     = 500 * time.Millisecond
)

type CLIUpgradeState struct {
	Seq           uint64    `json:"seq,omitempty"`
	State         string    `json:"state"`
	TargetVersion string    `json:"target_version,omitempty"`
	Message       string    `json:"message,omitempty"`
	Error         *ApiError `json:"error,omitempty"`
}

type NodeRecord struct {
	NodeID                 string          `json:"node_id"`
	DisplayName            string          `json:"display_name"`
	Hostname               string          `json:"hostname"`
	OS                     string          `json:"os"`
	Arch                   string          `json:"arch"`
	Platform               string          `json:"platform"`
	CLIVersion             string          `json:"cli_version"`
	HardwareSummary        string          `json:"hardware_summary"`
	Transport              string          `json:"transport"`
	SSHCommandSafe         string          `json:"ssh_command_safe,omitempty"`
	LastRemoteAddr         string          `json:"last_remote_addr,omitempty"`
	NetworkHint            string          `json:"network_hint,omitempty"`
	AutostartInstalled     *bool           `json:"autostart_installed,omitempty"`
	PairedAt               time.Time       `json:"paired_at"`
	LastSeenAt             *time.Time      `json:"last_seen_at,omitempty"`
	Revoked                bool            `json:"revoked"`
	CachedDeviceSnapshot   json.RawMessage `json:"cached_device_snapshot,omitempty"`
	CachedDeviceCapturedAt *string         `json:"cached_device_captured_at,omitempty"`
	CachedAssetsSnapshot   json.RawMessage `json:"cached_assets_snapshot,omitempty"`
	CachedAssetsCapturedAt *string         `json:"cached_assets_captured_at,omitempty"`
	ModelsRoot             string          `json:"models_root,omitempty"`
	ExtraModelsRoots       []string        `json:"extra_models_roots,omitempty"`
	WorkspaceRoot          string          `json:"workspace_root,omitempty"`
}

type NodeProbeResult struct {
	NodeID     string     `json:"node_id"`
	Online     bool       `json:"online"`
	LatencyMS  *int       `json:"latency_ms,omitempty"`
	CheckedAt  time.Time  `json:"checked_at"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
	Error      *ApiError  `json:"error,omitempty"`
}

type NodeRemoveOptions struct {
	CleanCachedReports bool `json:"clean_cached_reports"`
}

type NodeModelRoots struct {
	PrimaryRoot   string   `json:"primary_root"`
	ExtraRoots    []string `json:"extra_roots"`
	WorkspaceRoot string   `json:"workspace_root,omitempty"`
}

type RemoteDownloadTask struct {
	TaskID          string    `json:"task_id"`
	Kind            string    `json:"kind"`
	Title           string    `json:"title"`
	Format          string    `json:"format,omitempty"`
	Source          string    `json:"source,omitempty"`
	SourceURL       string    `json:"source_url,omitempty"`
	State           string    `json:"state"`
	Stage           string    `json:"stage,omitempty"`
	DownloadedBytes int64     `json:"downloaded_bytes"`
	TotalBytes      int64     `json:"total_bytes"`
	BytesPerSecond  float64   `json:"bytes_per_second"`
	Percent         *float64  `json:"percent,omitempty"`
	OutPath         string    `json:"out_path,omitempty"`
	Error           *ApiError `json:"error,omitempty"`
	StartedAt       string    `json:"started_at,omitempty"`
	FinishedAt      *string   `json:"finished_at,omitempty"`
}

type NodeRuntimeArchive struct {
	SourceURL      string `json:"source_url"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
	Bytes          int64  `json:"bytes,omitempty"`
}

type NodeDownloadStartRequest struct {
	Kind                  string                            `json:"kind"`
	Title                 string                            `json:"title"`
	Format                string                            `json:"format,omitempty"`
	Source                string                            `json:"source,omitempty"`
	SourceURL             string                            `json:"source_url,omitempty"`
	OutName               string                            `json:"out_name,omitempty"`
	TotalBytes            int64                             `json:"total_bytes,omitempty"`
	Resume                bool                              `json:"resume,omitempty"`
	Family                string                            `json:"family,omitempty"`
	ReleaseID             string                            `json:"release_id,omitempty"`
	BuildID               string                            `json:"build_id,omitempty"`
	TargetPlatform        string                            `json:"target_platform,omitempty"`
	InstallMode           string                            `json:"install_mode,omitempty"`
	ExpectedSHA256        string                            `json:"expected_sha256,omitempty"`
	Companions            []provisioning.ModelCompanionSpec `json:"companions,omitempty"`
	RuntimeProfile        string                            `json:"runtime_profile,omitempty"`
	RuntimeSourceURL      string                            `json:"runtime_source_url,omitempty"`
	RuntimeExpectedSHA256 string                            `json:"runtime_expected_sha256,omitempty"`
	RuntimeSources        []NodeRuntimeArchive              `json:"runtime_sources,omitempty"`
	Python                string                            `json:"python,omitempty"`
	Packages              []string                          `json:"packages,omitempty"`
	WheelURLs             []string                          `json:"wheel_urls,omitempty"`
	Upgrade               bool                              `json:"upgrade,omitempty"`
	ReplacePath           string                            `json:"replace_path,omitempty"`
}

type RemoteNodeJob struct {
	Task           RunTask          `json:"task"`
	Progress       *RunProgress     `json:"progress,omitempty"`
	Resources      []ResourceSample `json:"resources,omitempty"`
	RemoteReportID string           `json:"remote_report_id,omitempty"`
	Completeness   string           `json:"completeness,omitempty"`
}

type RemoteCandidateBenchmarkRequest struct {
	ModelName          string   `json:"model_name"`
	EngineName         string   `json:"engine_name"`
	Bundles            []string `json:"bundles"`
	ContextSize        int64    `json:"context_size,omitempty"`
	ReasoningMode      string   `json:"reasoning_mode,omitempty"`
	ReuseServiceID     string   `json:"reuse_service_id,omitempty"`
	InitialExclusivity string   `json:"initial_exclusivity,omitempty"`
}

type RemoteNodeRuntime struct {
	mu                    sync.RWMutex
	NodeID                string               `json:"node_id"`
	Online                bool                 `json:"online"`
	Refreshing            bool                 `json:"refreshing"`
	LatencyMS             *int                 `json:"latency_ms,omitempty"`
	LastChecked           *time.Time           `json:"last_checked,omitempty"`
	LastProbeErr          *ApiError            `json:"last_probe_error,omitempty"`
	DeviceSnapshot        DeviceResponse       `json:"device_snapshot"`
	AssetsSnapshot        AssetsState          `json:"assets_snapshot"`
	Services              []EngineState        `json:"services"`
	ExitNotices           []ServiceExitNotice  `json:"exit_notices"`
	Jobs                  []RemoteNodeJob      `json:"jobs"`
	Downloads             []RemoteDownloadTask `json:"downloads"`
	Tunnels               []remote.TunnelInfo  `json:"tunnels"`
	CLIUpgrade            CLIUpgradeState      `json:"cli_upgrade"`
	EngineUpdateState     string               `json:"-"`
	EngineUpdateCheckedAt *string              `json:"-"`
	EngineUpdateErr       *ApiError            `json:"-"`
	assetsScanSeq         uint64               `json:"-"`
	appliedAssetsSeq      uint64               `json:"-"`
	deviceRefreshSeq      uint64               `json:"-"`
	appliedDeviceSeq      uint64               `json:"-"`
}

type NodeSnapshot struct {
	Record                NodeRecord           `json:"record"`
	Online                bool                 `json:"online"`
	ProtocolVersion       int                  `json:"protocol_version,omitempty"`
	Refreshing            bool                 `json:"refreshing"`
	LatencyMS             *int                 `json:"latency_ms,omitempty"`
	LastChecked           *time.Time           `json:"last_checked,omitempty"`
	LastProbeErr          *ApiError            `json:"last_probe_error,omitempty"`
	DeviceSnapshot        DeviceResponse       `json:"device_snapshot"`
	AssetsSnapshot        AssetsState          `json:"assets_snapshot"`
	Services              []EngineState        `json:"services"`
	ExitNotices           []ServiceExitNotice  `json:"exit_notices"`
	Jobs                  []RemoteNodeJob      `json:"jobs"`
	Downloads             []RemoteDownloadTask `json:"downloads"`
	Tunnels               []remote.TunnelInfo  `json:"tunnels"`
	CLIUpgrade            CLIUpgradeState      `json:"cli_upgrade"`
	EngineUpdateState     string               `json:"-"`
	EngineUpdateCheckedAt *string              `json:"-"`
	EngineUpdateErr       *ApiError            `json:"-"`
}

type NodeServiceStartRequest = StandaloneStartRequest
type NodeBenchmarkStartRequest = StartRunsRequest

type NodeManager struct {
	service          *Service
	hub              remote.Hub
	mu               sync.RWMutex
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

func pickStr(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func validNodeID(nodeID string) bool { return validRemoteCacheID(nodeID) && nodeID != LocalNodeID }

func validRemoteCacheID(v string) bool {
	if v == "" || v == "." || v == ".." || len(v) > 128 {
		return false
	}
	for i, r := range v {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || (i > 0 && r == '.')) {
			return false
		}
	}
	return true
}

func validOpaqueRemotePath(v string) bool {
	return strings.TrimSpace(v) != "" && !strings.ContainsRune(v, 0)
}
func isDeviceSnapshot(raw json.RawMessage) bool {
	return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) && json.Valid(raw)
}
func newerNodeSnapshot(capturedAt *string, startedAt time.Time) bool {
	t, err := time.Parse(time.RFC3339Nano, str(capturedAt))
	return err == nil && t.After(startedAt)
}

func snapshotRemoteRuntime(rt *RemoteNodeRuntime) NodeSnapshot {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return NodeSnapshot{
		Online: rt.Online, Refreshing: rt.Refreshing, LatencyMS: clone(rt.LatencyMS), LastChecked: clone(rt.LastChecked),
		LastProbeErr: clone(rt.LastProbeErr), DeviceSnapshot: clone(rt.DeviceSnapshot), AssetsSnapshot: clone(rt.AssetsSnapshot),
		Services: clone(rt.Services), ExitNotices: clone(rt.ExitNotices), Jobs: clone(rt.Jobs), Downloads: clone(rt.Downloads),
		Tunnels: clone(rt.Tunnels), CLIUpgrade: clone(rt.CLIUpgrade), EngineUpdateState: rt.EngineUpdateState,
		EngineUpdateCheckedAt: clone(rt.EngineUpdateCheckedAt), EngineUpdateErr: clone(rt.EngineUpdateErr),
	}
}

func sanitizeRemoteDetails(raw map[string]any) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var cleanVal func(key string, v any) any
	cleanVal = func(key string, v any) any {
		switch val := v.(type) {
		case string:
			if key == "log_tail" || key == "output_tail" || key == "stderr_tail" {
				return summarizeLogTail(val, 8)
			}
			return sanitizeErrorDetail(val)
		case []string:
			out := make([]string, 0, len(val))
			for _, item := range val {
				if c := sanitizeErrorDetail(item); c != "" {
					out = append(out, c)
				}
			}
			return out
		case []any:
			out := make([]any, len(val))
			for i, item := range val {
				out[i] = cleanVal("", item)
			}
			return out
		case map[string]any:
			return sanitizeRemoteDetails(val)
		default:
			return val
		}
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		if ck := sanitizeErrorDetail(k); ck != "" {
			if sv := cleanVal(ck, v); func() bool { s, ok := sv.(string); return !ok || s != "" }() {
				out[ck] = sv
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func nodeEventError(err error) *ApiError {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, remote.ErrPeerOffline), errors.Is(err, remote.ErrNodeOffline):
		return Err("node_offline")
	case errors.Is(err, remote.ErrTunnelNotFound):
		return Err("not_found")
	case errors.Is(err, remote.ErrUnauthorized):
		e := Err("unauthorized")
		if strings.TrimSpace(err.Error()) != remote.ErrUnauthorized.Error() {
			if d := summarizeStderr([]byte(err.Error())); d != "" {
				e.Details = map[string]any{"detail": d}
			}
		}
		return e
	case errors.Is(err, remote.ErrCLIOutdated):
		return Err("cli_outdated")
	case errors.Is(err, remote.ErrPlatformUnknown):
		return Err("node_platform_unknown")
	case errors.Is(err, remote.ErrTunnelPortExhaust):
		return Err("tunnel_port_exhausted")
	case errors.Is(err, remote.ErrInvalidOption), errors.Is(err, remote.ErrInvalidNodeEndpoint), errors.Is(err, remote.ErrInvalidWorkspace):
		return apiErrorWithDetail("invalid_request", err.Error())
	case errors.Is(err, remote.ErrPairingExpired), errors.Is(err, remote.ErrPairingRejected):
		return Conflict("request_rejected")
	}
	var rpc *remote.RPCError
	if errors.As(err, &rpc) && rpc != nil {
		return &ApiError{Code: cmp.Or(sanitizeErrorDetail(rpc.Code), "remote_rpc_failed"), Message: sanitizeErrorDetail(rpc.Message), Details: sanitizeRemoteDetails(rpc.Details), Limitations: []string{}}
	}
	e := Err("remote_rpc_failed")
	if d := summarizeStderr([]byte(err.Error())); d != "" {
		e.Details = map[string]any{"detail": d}
	}
	return e
}

func FormatNodeHardwareSummary(raw string, snapshot json.RawMessage) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" && !strings.HasPrefix(trimmed, "{") {
		return trimmed
	}
	var parsed map[string]any
	if strings.HasPrefix(trimmed, "{") {
		_ = json.Unmarshal([]byte(trimmed), &parsed)
	}
	if len(parsed) == 0 && len(bytes.TrimSpace(snapshot)) > 0 {
		_ = json.Unmarshal(snapshot, &parsed)
	}
	if hw, ok := parsed["hardware"].(map[string]any); ok && len(hw) > 0 {
		parsed = hw
	}
	if len(parsed) == 0 {
		return ""
	}
	var parts []string
	if gpu := obj(parsed["gpu"]); gpu != nil {
		if devs, _ := gpu["devices"].([]any); len(devs) > 0 {
			if first := obj(devs[0]); first != nil {
				if name := cmp.Or(str(text(first["name"])), str(text(first["model"]))); name != "" {
					if mib := number(first["memory_total_mib"]); mib != nil && *mib >= 1024 {
						parts = append(parts, fmt.Sprintf("%s %.0fGB", name, math.Round(*mib/1024)))
					} else if b := number(first["memory_total_bytes"]); b != nil && *b >= float64(1<<30) {
						parts = append(parts, fmt.Sprintf("%s %.0fGB", name, math.Round(*b/float64(1<<30))))
					} else {
						parts = append(parts, name)
					}
				}
			}
		} else if model := str(text(gpu["model"])); model != "" {
			parts = append(parts, model)
		}
	}
	if len(parts) == 0 {
		if cpu := str(text(parsed["cpu_model"])); cpu != "" {
			parts = append(parts, cpu)
		} else if cores := number(parsed["logical_cpus"]); cores != nil && *cores > 0 {
			parts = append(parts, fmt.Sprintf("%.0f CPU", *cores))
		}
	}
	if mem := number(parsed["memory_total_bytes"]); mem != nil && *mem >= float64(1<<30) {
		parts = append(parts, fmt.Sprintf("%.0fGB RAM", math.Round(*mem/float64(1<<30))))
	}
	return strings.Join(parts, " · ")
}

// --- NodeManager Lifecycle & Direct SQLite Persistence ---

func restoreNodeRuntime(rec NodeRecord) *RemoteNodeRuntime {
	rt := &RemoteNodeRuntime{
		NodeID: rec.NodeID, CLIUpgrade: CLIUpgradeState{State: CLIUpgradeIdle},
		DeviceSnapshot: DeviceResponse{Snapshot: rec.CachedDeviceSnapshot, CapturedAt: rec.CachedDeviceCapturedAt},
		AssetsSnapshot: AssetsState{Snapshot: rec.CachedAssetsSnapshot, CapturedAt: rec.CachedAssetsCapturedAt},
	}
	if len(rec.CachedAssetsSnapshot) != 0 {
		if parsed, err := inferyard.ParseAssetScan(rec.CachedAssetsSnapshot); err == nil {
			rt.AssetsSnapshot.Parsed = &parsed
		}
	}
	return rt
}

func newNodeManager(s *Service, hub remote.Hub) (*NodeManager, error) {
	u := s.userSettings()
	hubCfg := remote.HubConfig{
		DataDir: s.ConfigDir(), TunnelPortMin: remote.DefaultTunnelMin, TunnelPortMax: remote.DefaultTunnelMax,
		CLIVersion: Version, DownloadSource: NormalizeDownloadSource(u.DownloadSource), DownloadProxy: str(u.DownloadProxy),
	}
	defaultHub := hub == nil
	if defaultHub {
		var err error
		if hub, err = remote.NewHub(hubCfg); err != nil {
			return nil, err
		}
	}
	records, localName := map[string]NodeRecord{}, ""
	if err := s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		var lerr error
		records, localName, lerr = sdb.loadRemoteNodes(ctx)
		return lerr
	}); err != nil {
		return nil, err
	}
	if len(records) == 0 && s.ConfigDir() != "" {
		if raw, rerr := os.ReadFile(filepath.Join(s.ConfigDir(), "nodes.json")); rerr == nil {
			var doc struct {
				Nodes            []NodeRecord `json:"nodes"`
				LocalDisplayName string       `json:"local_display_name"`
			}
			if json.Unmarshal(raw, &doc) == nil {
				for _, r := range doc.Nodes {
					if validNodeID(r.NodeID) {
						records[r.NodeID] = r
					}
				}
				localName = cmp.Or(localName, doc.LocalDisplayName)
			}
		}
	}
	m := &NodeManager{
		service: s, hub: hub, localDisplayName: localName, records: records,
		runtimes: map[string]*RemoteNodeRuntime{}, activeViewNode: LocalNodeID, done: make(chan struct{}),
	}
	for id, rec := range m.records {
		if !rec.Revoked {
			m.runtimes[id] = restoreNodeRuntime(rec)
		}
	}
	err := m.hub.Start(s.ctx)
	if defaultHub && errors.Is(err, syscall.EADDRINUSE) {
		_ = m.hub.Close()
		hubCfg.ListenAddr = ":0"
		if m.hub, err = remote.NewHub(hubCfg); err == nil {
			err = m.hub.Start(s.ctx)
		}
	}
	if err != nil {
		return nil, err
	}
	events, unsub := m.hub.SubscribeEvents()
	m.unsubscribe = unsub
	m.goBackground(func() { m.listen(events) })
	for _, peer := range m.hub.Peers() {
		if peer != nil && peer.Connected() {
			m.peerConnected(peer.Info())
		}
	}
	return m, nil
}

func (m *NodeManager) goBackground(fn func()) {
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return
	}
	m.bg.Add(1)
	m.mu.RUnlock()
	go func() { defer m.bg.Done(); fn() }()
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

func (m *NodeManager) persistLocked() error {
	records := make([]NodeRecord, 0, len(m.records))
	for _, r := range m.records {
		records = append(records, r)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].NodeID < records[j].NodeID })
	return m.service.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
		return sdb.saveRemoteNodes(ctx, records, m.localDisplayName)
	})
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

func (m *NodeManager) runtime(nodeID string) *RemoteNodeRuntime {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.runtimes[nodeID]
}

func (m *NodeManager) enrichNodeSnapshot(snap *NodeSnapshot) {
	if snap.Online && m.hub != nil {
		if peer, ok := m.hub.Peer(snap.Record.NodeID); ok && peer != nil && peer.Connected() {
			if v2, ok := peer.(remote.ControlV2Peer); ok {
				snap.ProtocolVersion = v2.ProtocolVersion()
			}
		}
	}
}

// --- Local Node, Listing, Pairing, Rename, Probe, Remove, Tunnels ---

func (s *Service) localNodeName() string {
	if s.nodes != nil {
		s.nodes.mu.RLock()
		n := s.nodes.localDisplayName
		s.nodes.mu.RUnlock()
		if n != "" {
			return n
		}
	}
	return LocalNodeID
}

func (s *Service) localNodeRecord() NodeRecord {
	hostname, _ := os.Hostname()
	return NodeRecord{
		NodeID: LocalNodeID, DisplayName: s.localNodeName(), Hostname: hostname,
		OS: goruntime.GOOS, Arch: goruntime.GOARCH, Platform: CurrentPlatform(),
		CLIVersion: str(builtinCLIProbe().Version), Transport: NodeTransportLocal, PairedAt: time.Now().UTC(),
	}
}

func (s *Service) localNodeSnapshot() NodeSnapshot {
	tasks := s.RunTasks()
	jobs := make([]RemoteNodeJob, len(tasks))
	for i, t := range tasks {
		jobs[i] = RemoteNodeJob{Task: t}
	}
	dev, assets, env := s.Device(), s.Assets(), s.EnvironmentStatus()
	return NodeSnapshot{
		Record: s.localNodeRecord(), Online: true, Refreshing: dev.Refreshing || assets.AssetsRefreshing,
		DeviceSnapshot: dev, AssetsSnapshot: assets, Services: s.ManagedServices(), ExitNotices: s.ExitedServiceNotices(),
		Jobs: jobs, Tunnels: []remote.TunnelInfo{}, CLIUpgrade: CLIUpgradeState{Seq: env.Seq, State: CLIUpgradeIdle, TargetVersion: env.TargetVersion},
	}
}

func (s *Service) Nodes() []NodeSnapshot {
	if s.nodes == nil {
		return []NodeSnapshot{s.localNodeSnapshot()}
	}
	m := s.nodes
	out := []NodeSnapshot{s.localNodeSnapshot()}
	m.mu.RLock()
	var ids []string
	for id, rt := range m.runtimes {
		if !m.records[id].Revoked && rt != nil {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		snap := snapshotRemoteRuntime(m.runtimes[id])
		snap.Record = m.records[id]
		out = append(out, snap)
	}
	m.mu.RUnlock()
	for i := 1; i < len(out); i++ {
		m.enrichNodeSnapshot(&out[i])
	}
	return out
}

func (s *Service) Node(nodeID string) (NodeSnapshot, *ApiError) {
	if nodeID == LocalNodeID {
		return s.localNodeSnapshot(), nil
	}
	if s.nodes == nil || !validNodeID(nodeID) {
		return NodeSnapshot{}, Err("not_found")
	}
	s.nodes.mu.RLock()
	rt, rec := s.nodes.runtimes[nodeID], s.nodes.records[nodeID]
	s.nodes.mu.RUnlock()
	if rt == nil || rec.Revoked {
		return NodeSnapshot{}, Err("not_found")
	}
	snap := snapshotRemoteRuntime(rt)
	snap.Record = rec
	s.nodes.enrichNodeSnapshot(&snap)
	return snap, nil
}

func (s *Service) ActiveViewNodeID() string {
	if s.nodes == nil {
		return LocalNodeID
	}
	s.nodes.mu.RLock()
	defer s.nodes.mu.RUnlock()
	return s.nodes.activeViewNode
}

func (s *Service) SetActiveViewNodeID(nodeID string) *ApiError {
	if _, err := s.Node(nodeID); err != nil {
		return err
	}
	if s.nodes != nil {
		s.nodes.mu.Lock()
		s.nodes.activeViewNode = nodeID
		s.nodes.mu.Unlock()
	}
	return nil
}

func (s *Service) Tunnels() []remote.TunnelInfo {
	if s.nodes == nil {
		return nil
	}
	tunnels := s.nodes.hub.Tunnels()
	s.nodes.mu.RLock()
	defer s.nodes.mu.RUnlock()
	for i := range tunnels {
		tunnels[i].NodeName = cmp.Or(s.nodes.records[tunnels[i].NodeID].DisplayName, tunnels[i].NodeName)
	}
	return tunnels
}

func (s *Service) OpenNodeTunnel(ctx context.Context, req remote.OpenTunnelRequest) (remote.TunnelInfo, *ApiError) {
	if s.nodes == nil || !validNodeID(req.NodeID) {
		return remote.TunnelInfo{}, Err("invalid_request")
	}
	if _, err := s.nodes.peer(req.NodeID); err != nil {
		return remote.TunnelInfo{}, err
	}
	if strings.TrimSpace(req.NodeName) == "" {
		s.nodes.mu.RLock()
		req.NodeName = s.nodes.records[req.NodeID].DisplayName
		s.nodes.mu.RUnlock()
	}
	t, err := s.nodes.hub.OpenTunnel(ctx, req)
	return t, nodeEventError(err)
}

func (s *Service) CloseNodeTunnel(tunnelID string) *ApiError {
	if s.nodes == nil || strings.TrimSpace(tunnelID) == "" {
		return Err("invalid_request")
	}
	return nodeEventError(s.nodes.hub.CloseTunnel(tunnelID))
}

func (s *Service) StartNodePairing(ctx context.Context, opts remote.PairingSessionOptions) (remote.PairingSession, *ApiError) {
	if s.nodes == nil {
		return remote.PairingSession{}, Err("not_found")
	}
	u := s.userSettings()
	opts.DownloadSource, opts.DownloadProxy = cmp.Or(strings.TrimSpace(opts.DownloadSource), NormalizeDownloadSource(u.DownloadSource)), cmp.Or(strings.TrimSpace(opts.DownloadProxy), str(u.DownloadProxy))
	sess, err := s.nodes.hub.StartPairingSession(ctx, opts)
	return sess, nodeEventError(err)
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
	c, err := s.nodes.hub.DecidePairing(decision)
	if err != nil {
		return NodeRecord{}, nodeEventError(err)
	}
	if !validNodeID(c.NodeID) {
		return NodeRecord{}, Err("invalid_request")
	}
	m := s.nodes
	m.mu.Lock()
	pairedAt := c.PairedAt
	if pairedAt.IsZero() {
		pairedAt = time.Now().UTC()
	}
	rec := NodeRecord{
		NodeID: c.NodeID, DisplayName: cmp.Or(strings.TrimSpace(c.DisplayName), c.Hostname), Hostname: c.Hostname,
		OS: c.OS, Arch: c.Arch, Platform: c.Platform, CLIVersion: c.CLIVersion,
		HardwareSummary: FormatNodeHardwareSummary(c.HardwareSummary, c.DeviceSnapshot), Transport: NodeTransportMTLS, PairedAt: pairedAt,
	}
	m.records[c.NodeID] = rec
	if m.persistLocked() != nil {
		m.mu.Unlock()
		return NodeRecord{}, Err("internal_error")
	}
	rt := m.runtimes[c.NodeID]
	if rt == nil {
		rt = &RemoteNodeRuntime{NodeID: c.NodeID, CLIUpgrade: CLIUpgradeState{State: CLIUpgradeIdle}}
		m.runtimes[c.NodeID] = rt
	}
	peer, connected := m.hub.Peer(c.NodeID)
	rt.mu.Lock()
	rt.Online, rt.DeviceSnapshot.Snapshot = connected && peer != nil && peer.Connected(), append([]byte(nil), c.DeviceSnapshot...)
	rt.mu.Unlock()
	m.mu.Unlock()
	s.Bus.Publish("node.updated", map[string]any{"node_id": rec.NodeID, "record": rec})
	return rec, nil
}

func (s *Service) RenameNode(nodeID, displayName string) (NodeRecord, *ApiError) {
	displayName = strings.TrimSpace(displayName)
	if displayName == "" || utf8.RuneCountInString(displayName) > 80 {
		return NodeRecord{}, Err("invalid_request")
	}
	if s.nodes == nil {
		return NodeRecord{}, Err("not_found")
	}
	var rec NodeRecord
	var failure *ApiError
	if nodeID == LocalNodeID {
		s.nodes.mu.Lock()
		prev := s.nodes.localDisplayName
		s.nodes.localDisplayName = displayName
		if s.nodes.persistLocked() != nil {
			s.nodes.localDisplayName, failure = prev, Err("internal_error")
		}
		s.nodes.mu.Unlock()
		rec = s.localNodeRecord()
		rec.DisplayName = displayName
	} else {
		rec, failure = s.nodes.updateRecord(nodeID, func(r *NodeRecord) { r.DisplayName = displayName })
	}
	if failure != nil {
		return NodeRecord{}, failure
	}
	s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "record": rec})
	if nodeID != LocalNodeID {
		s.Bus.Publish("node.tunnel.updated", map[string]any{"node_id": nodeID})
	}
	return rec, nil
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
	pingCtx, cancel := context.WithTimeout(cmp.Or[context.Context](ctx, s.ctx), nodeProbeTimeout)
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
	res := NodeProbeResult{NodeID: nodeID, Online: pingErr == nil, CheckedAt: checkedAt, Error: pingErr}
	m.mu.Lock()
	rec, rt := m.records[nodeID], m.runtimes[nodeID]
	if rt == nil || rec.Revoked {
		m.mu.Unlock()
		return NodeProbeResult{}, Err("not_found")
	}
	if res.Online {
		res.LatencyMS, rec.LastSeenAt, rec.CLIVersion = &latencyMS, &checkedAt, cmp.Or(ping.CLIVersion, rec.CLIVersion)
		if ping.AutostartInstalled != nil {
			rec.AutostartInstalled = ping.AutostartInstalled
		}
		m.records[nodeID] = rec
	}
	res.LastSeenAt = rec.LastSeenAt
	rt.mu.Lock()
	rt.Online, rt.LastChecked, rt.LastProbeErr, rt.LatencyMS = res.Online, &checkedAt, pingErr, res.LatencyMS
	rt.mu.Unlock()
	var persistErr error
	if res.Online {
		persistErr = m.persistLocked()
	}
	m.mu.Unlock()
	if res.Online {
		m.syncNodeLibrary(cmp.Or[context.Context](ctx, s.ctx), nodeID)
	}
	s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "online": res.Online})
	if persistErr != nil {
		return res, Err("internal_error")
	}
	return res, nil
}

func (s *Service) ProbeAllNodes(ctx context.Context) ([]NodeProbeResult, *ApiError) {
	var ids []string
	if s.nodes != nil {
		s.nodes.mu.RLock()
		for id, rec := range s.nodes.records {
			if !rec.Revoked {
				ids = append(ids, id)
			}
		}
		s.nodes.mu.RUnlock()
	}
	slices.Sort(ids)
	ctx = cmp.Or[context.Context](ctx, s.ctx)
	results := make([]NodeProbeResult, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			pctx, cancel := context.WithTimeout(ctx, nodeProbeTimeout)
			defer cancel()
			results[i], _ = s.ProbeNode(pctx, id)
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
	rec, ok := m.records[nodeID]
	m.mu.RUnlock()
	if !ok || rec.Revoked {
		return Err("not_found")
	}
	if err := m.hub.RevokeNode(nodeID); err != nil {
		return nodeEventError(err)
	}
	m.mu.Lock()
	rec = m.records[nodeID]
	rec.Revoked = true
	m.records[nodeID] = rec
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
	s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "record": rec})
	s.Bus.Publish("node.tunnel.updated", map[string]any{"node_id": nodeID})
	return failure
}

// --- Hub Event Listener & Peer Connectivity ---

func (m *NodeManager) listen(events <-chan remote.HubEvent) {
	for {
		select {
		case <-m.done:
			return
		case <-m.service.ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			switch ev.Type {
			case remote.HubEventPairingRequested:
				m.service.Bus.Publish("node.pairing_requested", map[string]any{"node_id": ev.NodeID, "request": ev.Pairing})
			case remote.HubEventPairingResolved:
				m.service.Bus.Publish("node.pairing_resolved", map[string]any{"node_id": ev.NodeID, "request": ev.Pairing, "reason": ev.Reason})
			case remote.HubEventPeerConnected:
				if ev.Peer != nil {
					m.peerConnected(*ev.Peer)
				}
			case remote.HubEventPeerDisconnected:
				m.peerDisconnected(ev.NodeID)
			case remote.HubEventPeerEvent:
				m.handlePeerEvent(ev)
			case remote.HubEventTunnelOpened, remote.HubEventTunnelClosed:
				m.refreshTunnels(ev.NodeID, ev.Tunnel)
			case remote.HubEventResyncRequired:
				m.goBackground(func() { m.resyncNodes(ev.NodeID) })
			}
		}
	}
}

func (m *NodeManager) resyncNodes(targetNodeID string) {
	connected := map[string]remote.NodePeerInfo{}
	for _, peer := range m.hub.Peers() {
		if peer != nil && peer.Connected() {
			if info := peer.Info(); targetNodeID == "" || info.NodeID == targetNodeID {
				connected[info.NodeID] = info
			}
		}
	}
	m.mu.RLock()
	var offlineIDs []string
	for id, rt := range m.runtimes {
		if (targetNodeID == "" || id == targetNodeID) && rt != nil {
			if _, ok := connected[id]; !ok {
				rt.mu.RLock()
				if rt.Online {
					offlineIDs = append(offlineIDs, id)
				}
				rt.mu.RUnlock()
			}
		}
	}
	m.mu.RUnlock()
	for _, id := range offlineIDs {
		m.peerDisconnected(id)
	}
	var wg sync.WaitGroup
	for id, info := range connected {
		wg.Go(func() {
			rt := m.runtime(id)
			wasOnline := false
			if rt != nil {
				rt.mu.RLock()
				wasOnline = rt.Online
				rt.mu.RUnlock()
			}
			if !wasOnline {
				m.peerConnected(info)
			} else {
				m.syncPeerRuntimeWithHandle(id, rt)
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
	rec := m.records[info.NodeID]
	if rec.Revoked {
		m.mu.Unlock()
		return
	}
	rec.NodeID, rec.Hostname, rec.DisplayName = info.NodeID, info.Hostname, cmp.Or(rec.DisplayName, info.Hostname)
	rec.OS, rec.Arch, rec.Platform, rec.CLIVersion = info.OS, info.Arch, info.Platform, info.CLIVersion
	if summary := FormatNodeHardwareSummary(info.HardwareSummary, info.DeviceSnapshot); summary != "" {
		rec.HardwareSummary = summary
	}
	rec.Transport, rec.LastSeenAt, rec.LastRemoteAddr, rec.AutostartInstalled = cmp.Or(info.Transport, NodeTransportMTLS), &nowTime, info.RemoteAddr, &info.AutostartInstalled
	host, _, err := net.SplitHostPort(info.RemoteAddr)
	if err != nil {
		host = info.RemoteAddr
	}
	rec.NetworkHint = ""
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip = ip.Unmap(); tailscaleNodeNetwork.Contains(ip) {
			rec.NetworkHint = "Tailscale"
		} else if ip.IsPrivate() || ip.IsLoopback() {
			rec.NetworkHint = "LAN"
		}
	}
	if rec.PairedAt.IsZero() {
		rec.PairedAt = nowTime
	}
	rt := m.runtimes[info.NodeID]
	if rt == nil {
		rt = restoreNodeRuntime(rec)
		m.runtimes[info.NodeID] = rt
	}
	startSync := !m.closed
	rt.mu.Lock()
	rt.Online, rt.LastProbeErr = true, nil
	if isDeviceSnapshot(info.DeviceSnapshot) {
		capStr, raw := nowTime.Format(time.RFC3339Nano), append(json.RawMessage(nil), info.DeviceSnapshot...)
		rec.CachedDeviceSnapshot, rec.CachedDeviceCapturedAt = raw, &capStr
		rt.DeviceSnapshot = DeviceResponse{Snapshot: raw, CapturedAt: &capStr}
	}
	rt.mu.Unlock()
	m.records[info.NodeID] = rec
	_ = m.persistLocked()
	if startSync {
		m.bg.Add(1)
	}
	m.mu.Unlock()
	m.service.Bus.Publish("node.updated", map[string]any{"node_id": info.NodeID, "record": rec})
	if startSync {
		go func() { defer m.bg.Done(); m.syncPeerRuntimeWithHandle(info.NodeID, rt) }()
	}
}

func (m *NodeManager) peerDisconnected(nodeID string) {
	if rt := m.runtime(nodeID); rt != nil {
		rt.mu.Lock()
		rt.Online, rt.Refreshing = false, false
		rt.mu.Unlock()
		m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "online": false})
	}
}

func (m *NodeManager) refreshTunnels(nodeID string, tunnel *remote.TunnelInfo) {
	if nodeID == "" && tunnel != nil {
		nodeID = tunnel.NodeID
	}
	if rt := m.runtime(nodeID); rt != nil {
		var filtered []remote.TunnelInfo
		for _, item := range m.hub.Tunnels() {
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

// --- RPC Helpers & Typed Payload Decoders ---

func (m *NodeManager) peer(nodeID string) (remote.NodePeer, *ApiError) {
	if !validNodeID(nodeID) {
		return nil, Err("invalid_request")
	}
	m.mu.RLock()
	rec, ok := m.records[nodeID]
	m.mu.RUnlock()
	if !ok || rec.Revoked {
		return nil, Err("not_found")
	}
	peer, ok := m.hub.Peer(nodeID)
	if !ok || peer == nil || !peer.Connected() {
		return nil, Err("node_offline")
	}
	return peer, nil
}

func (m *NodeManager) call(ctx context.Context, nodeID, method string, params, result any) *ApiError {
	peer, apiErr := m.peer(nodeID)
	if apiErr != nil {
		return apiErr
	}
	ctx = cmp.Or[context.Context](ctx, context.Background())
	if err := peer.Call(ctx, method, params, result); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return Err("cancelled")
		}
		return nodeEventError(err)
	}
	return nil
}

func unwrapJSONField(raw json.RawMessage, keys ...string) json.RawMessage {
	var env map[string]json.RawMessage
	if json.Unmarshal(raw, &env) == nil {
		for _, k := range keys {
			if p := bytes.TrimSpace(env[k]); len(p) > 0 && !bytes.Equal(p, []byte("null")) {
				return p
			}
		}
	}
	return raw
}

func sanitizeRemoteErrorField(raw json.RawMessage) *ApiError {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s = strings.TrimSpace(s); s == "" {
			return nil
		}
		if len(s) <= 128 && !strings.ContainsFunc(s, func(r rune) bool { return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_') }) {
			return Err(s)
		}
		e := Err("remote_rpc_failed")
		if d := summarizeStderr([]byte(s)); d != "" {
			e.Details = map[string]any{"detail": d}
		}
		return e
	}
	var apiErr ApiError
	if json.Unmarshal(raw, &apiErr) == nil {
		apiErr.Message = sanitizeErrorDetail(apiErr.Message)
		apiErr.Details = sanitizeRemoteDetails(apiErr.Details)
		return &apiErr
	}
	return nil
}

func decodeRemoteList[T any](raw json.RawMessage, keys []string, dec func(json.RawMessage) (T, error)) ([]T, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(unwrapJSONField(raw, keys...), &items); err != nil || items == nil {
		return nil, errors.New("invalid remote list")
	}
	out := make([]T, 0, len(items))
	for _, it := range items {
		v, err := dec(it)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func decodeRemoteService(raw json.RawMessage) (EngineState, error) {
	body := unwrapJSONField(raw, "service")
	var wire struct {
		EngineState
		Status      string          `json:"status"`
		EndpointURL string          `json:"endpoint_url"`
		EnginePath  string          `json:"engine_path"`
		MemoryBytes *float64        `json:"memory_bytes"`
		RawError    json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return EngineState{}, err
	}
	svc := wire.EngineState
	svc.State = cmp.Or(svc.State, wire.Status)
	svc.Endpoint = cmp.Or(svc.Endpoint, wire.EndpointURL)
	svc.Executable = cmp.Or(svc.Executable, strings.TrimSpace(wire.EnginePath))
	svc.Origin = cmp.Or(svc.Origin, EngineOriginStandalone)
	if svc.RuntimeMemoryGB == nil && wire.MemoryBytes != nil && *wire.MemoryBytes > 0 {
		svc.RuntimeMemoryGB = ptr(max(math.Round((*wire.MemoryBytes/(1024*1024*1024))*100)/100, 0.01))
	}
	if len(wire.RawError) > 0 {
		svc.Error = sanitizeRemoteErrorField(wire.RawError)
	}
	return svc, nil
}

func normalizeRemoteLiveJobState(job *RemoteNodeJob) {
	if job != nil && !job.Task.Queued && job.Task.State == "starting" && job.Task.PreparationStage == "" &&
		job.Progress != nil && (job.Progress.Done > 0 || job.Progress.CurrentCaseId != nil) {
		job.Task.State = "running"
	}
}

func decodeRemoteJob(raw json.RawMessage) (RemoteNodeJob, error) {
	body := unwrapJSONField(raw, "job", "task")
	var wire struct {
		RunTask
		JobID          string                         `json:"job_id"`
		Status         string                         `json:"status"`
		RawError       json.RawMessage                `json:"error"`
		RemoteReportID string                         `json:"remote_report_id"`
		Result         *struct{ Completeness string } `json:"result"`
		Progress       *RunProgress                   `json:"progress"`
		Resources      []ResourceSample               `json:"resources"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return RemoteNodeJob{}, err
	}
	task := wire.RunTask
	task.TaskId, task.State = cmp.Or(task.TaskId, wire.JobID), cmp.Or(task.State, wire.Status)
	if task.State == "finished" {
		task.State = "done"
	} else if task.State == "error" || task.State == "blocked" || task.State == "interrupted" {
		task.State = "failed"
	}
	if len(wire.RawError) > 0 {
		task.Error = sanitizeRemoteErrorField(wire.RawError)
	}
	job := RemoteNodeJob{Task: task, RemoteReportID: strings.TrimSpace(wire.RemoteReportID), Progress: wire.Progress}
	if wire.Result != nil {
		job.Completeness = wire.Result.Completeness
	}
	if len(wire.Resources) > 0 {
		job.Resources = appendResources(nil, wire.Resources)
	}
	normalizeRemoteLiveJobState(&job)
	return job, nil
}

func decodeRemoteTask(raw json.RawMessage) (RunTask, error) {
	j, err := decodeRemoteJob(raw)
	return j.Task, err
}

func decodeNodeDownload(raw json.RawMessage) (RemoteDownloadTask, error) {
	var task RemoteDownloadTask
	if err := json.Unmarshal(unwrapJSONField(raw, "download"), &task); err != nil || task.TaskID == "" {
		return RemoteDownloadTask{}, cmp.Or(err, errors.New("missing remote download task ID"))
	}
	return task, nil
}

// --- Peer Events & Runtime Sync ---

func (m *NodeManager) handlePeerEvent(ev remote.HubEvent) {
	rt := m.runtime(ev.NodeID)
	if rt == nil {
		return
	}
	switch ev.EventName {
	case remote.EventServiceUpdated:
		if svc, err := decodeRemoteService(ev.Payload); err == nil {
			m.publishServiceUpdate(ev.NodeID, svc, "", "")
		}
	case remote.EventServiceExited:
		var probe struct {
			Crashed       *bool `json:"crashed"`
			Status, State string
		}
		if json.Unmarshal(unwrapJSONField(ev.Payload, "notice", "exit", "service"), &probe) == nil &&
			((probe.Crashed != nil && !*probe.Crashed) || probe.Status == "stopped" || probe.State == "stopped") {
			if svc, err := decodeRemoteService(ev.Payload); err == nil {
				m.publishServiceUpdate(ev.NodeID, svc, "", "")
			}
			return
		}
		var wire struct {
			ServiceExitNotice
			ModelName  string          `json:"model_name"`
			EngineName string          `json:"engine_name"`
			FinishedAt string          `json:"finished_at"`
			RawTail    json.RawMessage `json:"log_tail"`
		}
		notice := ServiceExitNotice{LogTail: []string{string(ev.Payload)}}
		if json.Unmarshal(unwrapJSONField(ev.Payload, "notice", "exit"), &wire) == nil {
			notice = wire.ServiceExitNotice
			notice.Model, notice.Engine, notice.ExitedAt = cmp.Or(strings.TrimSpace(wire.ModelName), notice.Model), cmp.Or(strings.TrimSpace(wire.EngineName), notice.Engine), cmp.Or(notice.ExitedAt, wire.FinishedAt)
			if len(wire.RawTail) > 0 && len(notice.LogTail) == 0 {
				var s string
				if json.Unmarshal(wire.RawTail, &s) == nil && s != "" {
					notice.LogTail = strings.Split(s, "\n")
				}
			}
			if notice.Hint == "" && len(notice.LogTail) > 0 {
				notice.Hint = detectServiceExitHint(notice.LogTail)
			}
		}
		notice.ID = cmp.Or(notice.ID, uuid())
		rt.mu.Lock()
		for i := range rt.Services {
			if rt.Services[i].ServiceID == notice.ServiceID {
				notice.PresetName = cmp.Or(notice.PresetName, rt.Services[i].PresetName)
				notice.RequestedPort = cmp.Or(notice.RequestedPort, rt.Services[i].RequestedPort)
				rt.Services[i].State = "exited"
			}
		}
		rt.ExitNotices = append([]ServiceExitNotice{notice}, rt.ExitNotices...)
		rt.mu.Unlock()
		m.service.Bus.Publish("node.service.exited", map[string]any{"node_id": ev.NodeID, "notice": notice})
	case remote.EventJobUpdated:
		if job, err := decodeRemoteJob(ev.Payload); err == nil && job.Task.TaskId != "" {
			rt.mu.Lock()
			prev, repID := upsertRemoteJob(rt, job)
			rt.mu.Unlock()
			m.service.Bus.Publish("node.job.updated", map[string]any{"node_id": ev.NodeID, "job": job.Task})
			if job.Task.State == "done" && repID != "" && prev != "done" {
				m.goBackground(func() { _, _ = m.service.SyncNodeReport(m.service.ctx, ev.NodeID, repID) })
			}
		}
	case remote.EventJobProgress:
		var p struct {
			JobID     string           `json:"job_id"`
			TaskID    string           `json:"task_id"`
			RunID     string           `json:"run_id"`
			Progress  *RunProgress     `json:"progress"`
			Resources []ResourceSample `json:"resources"`
		}
		if json.Unmarshal(ev.Payload, &p) == nil && (p.Progress != nil || len(p.Resources) > 0) {
			jobID := cmp.Or(p.JobID, p.TaskID)
			rt.mu.Lock()
			for i := range rt.Jobs {
				if rt.Jobs[i].Task.TaskId == jobID {
					if p.Progress != nil {
						rt.Jobs[i].Progress = clone(p.Progress)
						normalizeRemoteLiveJobState(&rt.Jobs[i])
					}
					if len(p.Resources) > 0 {
						rt.Jobs[i].Resources = appendResources(rt.Jobs[i].Resources, p.Resources)
					}
					if p.RunID != "" {
						rt.Jobs[i].Task.RunId = ptr(p.RunID)
					}
				}
			}
			rt.mu.Unlock()
			m.service.Bus.Publish("node.job.updated", map[string]any{"node_id": ev.NodeID, "job_id": jobID, "progress": p.Progress})
		}
	case remote.EventDeviceUpdated:
		snap := unwrapJSONField(ev.Payload, "snapshot", "device")
		if isDeviceSnapshot(snap) && m.cacheNodeDevice(ev.NodeID, snap, time.Now().UTC(), 0) == nil {
			m.service.Bus.Publish("node.updated", map[string]any{"node_id": ev.NodeID, "device": snap})
		}
	case remote.EventDownloadUpdated:
		if task, err := decodeNodeDownload(ev.Payload); err == nil {
			m.ingestRemoteDownload(ev.NodeID, task)
		}
	}
}

func (m *NodeManager) publishServiceUpdate(nodeID string, svc EngineState, clearModel, clearEngine string) {
	if rt := m.runtime(nodeID); rt != nil {
		rt.mu.Lock()
		if idx := slices.IndexFunc(rt.Services, func(s EngineState) bool { return s.ServiceID == svc.ServiceID }); idx >= 0 {
			prev := rt.Services[idx]
			if svc.PresetName == "" && prev.ContextSize == svc.ContextSize {
				svc.PresetName = prev.PresetName
			}
			if svc.RequestedPort == 0 && (svc.Port == 0 || prev.RequestedPort == svc.Port) {
				svc.RequestedPort = prev.RequestedPort
			}
			rt.Services[idx] = svc
		} else {
			rt.Services = append(rt.Services, svc)
		}
		if clearModel != "" || clearEngine != "" {
			rt.ExitNotices = slices.DeleteFunc(rt.ExitNotices, func(n ServiceExitNotice) bool {
				return n.ServiceID == svc.ServiceID || (n.Model == clearModel && n.Engine == clearEngine)
			})
		}
		rt.mu.Unlock()
	}
	m.service.Bus.Publish("node.service.updated", map[string]any{"node_id": nodeID, "service": svc})
}

func (m *NodeManager) publishJobUpdates(nodeID string, jobs ...RemoteNodeJob) {
	if rt := m.runtime(nodeID); rt != nil {
		rt.mu.Lock()
		for _, j := range jobs {
			upsertRemoteJob(rt, j)
		}
		rt.mu.Unlock()
	}
	for _, j := range jobs {
		m.service.Bus.Publish("node.job.updated", map[string]any{"node_id": nodeID, "job": j.Task})
	}
}

func upsertRemoteJob(rt *RemoteNodeRuntime, job RemoteNodeJob) (string, string) {
	for i := range rt.Jobs {
		if rt.Jobs[i].Task.TaskId == job.Task.TaskId {
			prev := rt.Jobs[i].Task.State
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
			return prev, rt.Jobs[i].RemoteReportID
		}
	}
	if len(job.Resources) > 0 {
		job.Resources = appendResources(nil, job.Resources)
	}
	rt.Jobs = append([]RemoteNodeJob{job}, rt.Jobs...)
	return "", job.RemoteReportID
}

func (m *NodeManager) syncPeerRuntimeWithHandle(nodeID string, rt *RemoteNodeRuntime) {
	ctx := m.service.ctx
	var wg sync.WaitGroup
	wg.Go(func() {
		var raw json.RawMessage
		if m.call(ctx, nodeID, remote.MethodServiceList, map[string]any{}, &raw) == nil {
			if svcs, err := decodeRemoteList(raw, []string{"services"}, decodeRemoteService); err == nil {
				rt.mu.Lock()
				online := rt.Online
				if online {
					rt.Services = svcs
				}
				rt.mu.Unlock()
				if online {
					m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "services": svcs})
				}
			}
		}
	})
	wg.Go(func() { m.syncPeerJobs(ctx, nodeID) })
	m.syncNodeLibrary(ctx, nodeID)
	wg.Wait()
}

func (m *NodeManager) syncPeerJobs(ctx context.Context, nodeID string) {
	var raw json.RawMessage
	if m.call(ctx, nodeID, remote.MethodJobList, map[string]any{}, &raw) != nil {
		return
	}
	listed, err := decodeRemoteList(raw, []string{"jobs", "tasks"}, decodeRemoteJob)
	rt := m.runtime(nodeID)
	if err != nil || rt == nil {
		return
	}
	var activeIDs, reportsToSync []string
	rt.mu.Lock()
	online := rt.Online
	if online {
		prevByID := make(map[string]RemoteNodeJob, len(rt.Jobs))
		for _, p := range rt.Jobs {
			prevByID[p.Task.TaskId] = p
		}
		merged := make([]RemoteNodeJob, 0, len(listed))
		for _, job := range listed {
			if prev, ok := prevByID[job.Task.TaskId]; ok {
				job.Progress, job.RemoteReportID = cmp.Or(job.Progress, prev.Progress), cmp.Or(job.RemoteReportID, prev.RemoteReportID)
				if len(job.Resources) == 0 {
					job.Resources = prev.Resources
				}
			}
			normalizeRemoteLiveJobState(&job)
			if !terminal(job.Task.State) {
				activeIDs = append(activeIDs, job.Task.TaskId)
			} else if job.Task.State == "done" && job.RemoteReportID != "" && !m.service.hasCachedRemoteReport(nodeID, job.RemoteReportID) {
				reportsToSync = append(reportsToSync, job.RemoteReportID)
			}
			merged = append(merged, job)
		}
		rt.Jobs = merged
	}
	rt.mu.Unlock()
	if !online {
		return
	}
	var pwg sync.WaitGroup
	for _, id := range activeIDs {
		pwg.Go(func() {
			var pr json.RawMessage
			if m.call(ctx, nodeID, remote.MethodJobProgress, map[string]any{"job_id": id}, &pr) == nil {
				if fj, err := decodeRemoteJob(pr); err == nil && fj.Task.TaskId != "" {
					rt.mu.Lock()
					upsertRemoteJob(rt, fj)
					rt.mu.Unlock()
				}
			}
		})
	}
	pwg.Wait()
	for _, repID := range reportsToSync {
		m.goBackground(func() { _, _ = m.service.SyncNodeReport(m.service.ctx, nodeID, repID) })
	}
	m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "jobs": listed})
}

func (m *NodeManager) syncNodeLibrary(ctx context.Context, nodeID string) {
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = m.getNodeModelRoots(ctx, nodeID) })
	wg.Go(func() { _, _ = m.refreshNodeDevice(ctx, nodeID, false) })
	wg.Go(func() { m.syncNodeDownloads(ctx, nodeID) })
	_, _ = m.refreshNodeAssets(ctx, nodeID, false)
	wg.Wait()
}

func (m *NodeManager) refreshNodeLibraryAssets(ctx context.Context, nodeID string) {
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = m.refreshNodeAssets(ctx, nodeID, false) })
	_, _ = m.refreshNodeDevice(ctx, nodeID, false)
	wg.Wait()
}

func (m *NodeManager) cacheNodeDevice(nodeID string, snap json.RawMessage, startedAt time.Time, seq uint64) *ApiError {
	m.mu.Lock()
	defer m.mu.Unlock()
	rt := m.runtimes[nodeID]
	if rt == nil {
		return Err("not_found")
	}
	rec := m.records[nodeID]
	rt.mu.Lock()
	if (seq > 0 && seq < rt.appliedDeviceSeq) || newerNodeSnapshot(rt.DeviceSnapshot.CapturedAt, startedAt) {
		rt.mu.Unlock()
		return nil
	}
	rt.appliedDeviceSeq = max(rt.appliedDeviceSeq, seq)
	capStr, raw := startedAt.Format(time.RFC3339Nano), append(json.RawMessage(nil), snap...)
	rec.CachedDeviceSnapshot, rec.CachedDeviceCapturedAt = raw, &capStr
	rt.DeviceSnapshot = DeviceResponse{Snapshot: raw, CapturedAt: &capStr}
	rt.mu.Unlock()
	m.records[nodeID] = rec
	_ = m.persistLocked()
	return nil
}

// --- Remote Actions: Device, Assets, Model Roots, Downloads, Services, Benchmarks ---

func (s *Service) RefreshNodeDevice(ctx context.Context, nodeID string) (DeviceResponse, *ApiError) {
	if s.nodes == nil {
		return DeviceResponse{}, Err("not_found")
	}
	return s.nodes.refreshNodeDevice(ctx, nodeID, true)
}

func (m *NodeManager) refreshNodeDevice(ctx context.Context, nodeID string, manual bool) (DeviceResponse, *ApiError) {
	rt := m.runtime(nodeID)
	if rt == nil {
		return DeviceResponse{}, Err("not_found")
	}
	rt.mu.Lock()
	if manual {
		if rt.Refreshing {
			rt.mu.Unlock()
			return DeviceResponse{}, Conflict("refresh_in_progress")
		}
		rt.Refreshing = true
	}
	rt.deviceRefreshSeq++
	seq := rt.deviceRefreshSeq
	rt.mu.Unlock()
	startedAt := time.Now().UTC()
	var raw json.RawMessage
	failure := m.call(ctx, nodeID, remote.MethodNodeDeviceCheck, struct{}{}, &raw)
	if failure == nil {
		snap := unwrapJSONField(raw, "snapshot", "device")
		if !isDeviceSnapshot(snap) {
			failure = Err("remote_rpc_failed")
		} else {
			failure = m.cacheNodeDevice(nodeID, snap, startedAt, seq)
		}
	}
	rt.mu.Lock()
	if manual {
		rt.Refreshing = false
	}
	if seq >= rt.appliedDeviceSeq && !newerNodeSnapshot(rt.DeviceSnapshot.CapturedAt, startedAt) {
		rt.DeviceSnapshot.LastError = failure
	}
	resp := clone(rt.DeviceSnapshot)
	rt.mu.Unlock()
	if failure != nil {
		return DeviceResponse{}, failure
	}
	m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "device": resp.Snapshot})
	return resp, nil
}

func (s *Service) RefreshNodeAssets(ctx context.Context, nodeID string) (AssetsState, *ApiError) {
	if s.nodes == nil {
		return AssetsState{}, Err("not_found")
	}
	return s.nodes.refreshNodeAssets(ctx, nodeID, true)
}

func (m *NodeManager) refreshNodeAssets(ctx context.Context, nodeID string, manual bool) (AssetsState, *ApiError) {
	rt := m.runtime(nodeID)
	if rt == nil {
		return AssetsState{}, Err("not_found")
	}
	rt.mu.Lock()
	if manual {
		if rt.AssetsSnapshot.AssetsRefreshing {
			rt.mu.Unlock()
			return AssetsState{}, Conflict("refresh_in_progress")
		}
		rt.AssetsSnapshot.AssetsRefreshing = true
	}
	rt.assetsScanSeq++
	seq := rt.assetsScanSeq
	rt.mu.Unlock()
	startedAt := time.Now().UTC()
	var raw, snap json.RawMessage
	var parsed inferyard.AssetScan
	failure := m.call(ctx, nodeID, remote.MethodNodeAssetsScan, map[string]any{"include_engine_meta": true}, &raw)
	if failure == nil {
		snap = unwrapJSONField(raw, "snapshot", "assets")
		var err error
		if parsed, err = inferyard.ParseAssetScan(snap); err != nil {
			failure = Err("remote_rpc_failed")
		}
	}
	m.mu.Lock()
	rt.mu.Lock()
	if manual {
		rt.AssetsSnapshot.AssetsRefreshing = false
	}
	if seq >= rt.appliedAssetsSeq && !newerNodeSnapshot(rt.AssetsSnapshot.CapturedAt, startedAt) {
		if failure == nil {
			if m.runtimes[nodeID] != rt {
				failure = Err("not_found")
			} else {
				capStr, prev := startedAt.Format(time.RFC3339Nano), m.records[nodeID]
				rec := prev
				rec.CachedAssetsSnapshot, rec.CachedAssetsCapturedAt = snap, &capStr
				m.records[nodeID] = rec
				if m.persistLocked() != nil {
					m.records[nodeID], failure = prev, Err("internal_error")
				} else {
					rt.AssetsSnapshot.Snapshot, rt.AssetsSnapshot.CapturedAt, rt.AssetsSnapshot.Parsed, rt.appliedAssetsSeq = snap, &capStr, &parsed, seq
				}
			}
		}
		rt.AssetsSnapshot.AssetsError = failure
	}
	resp := clone(rt.AssetsSnapshot)
	rt.mu.Unlock()
	m.mu.Unlock()
	if failure != nil {
		return AssetsState{}, failure
	}
	m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "assets": resp.Snapshot})
	return resp, nil
}

func (s *Service) GetNodeModelRoots(ctx context.Context, nodeID string) (NodeModelRoots, *ApiError) {
	if s.nodes == nil {
		return NodeModelRoots{}, Err("not_found")
	}
	return s.nodes.getNodeModelRoots(ctx, nodeID)
}

func (m *NodeManager) getNodeModelRoots(ctx context.Context, nodeID string) (NodeModelRoots, *ApiError) {
	var roots NodeModelRoots
	if err := m.call(ctx, nodeID, remote.MethodNodeModelRootsGet, struct{}{}, &roots); err != nil {
		return NodeModelRoots{}, err
	}
	return roots, m.cacheNodeModelRoots(nodeID, roots)
}

func (m *NodeManager) cacheNodeModelRoots(nodeID string, roots NodeModelRoots) *ApiError {
	if !validOpaqueRemotePath(roots.PrimaryRoot) || (roots.WorkspaceRoot != "" && !validOpaqueRemotePath(roots.WorkspaceRoot)) {
		return Err("remote_rpc_failed")
	}
	rec, err := m.updateRecord(nodeID, func(r *NodeRecord) {
		r.ModelsRoot, r.ExtraModelsRoots, r.WorkspaceRoot = roots.PrimaryRoot, slices.Clone(roots.ExtraRoots), roots.WorkspaceRoot
	})
	if err == nil {
		m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "record": rec})
	}
	return err
}

func (s *Service) setNodeRootsCall(ctx context.Context, nodeID, dirPath, method string, params any, refreshDev bool) (NodeModelRoots, *ApiError) {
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
	if refreshDev {
		s.nodes.refreshNodeLibraryAssets(ctx, nodeID)
	} else {
		_, _ = s.nodes.refreshNodeAssets(ctx, nodeID, false)
	}
	return roots, failure
}

func (s *Service) AddNodeModelRoot(ctx context.Context, nodeID, dirPath string) (NodeModelRoots, *ApiError) {
	return s.setNodeRootsCall(ctx, nodeID, dirPath, remote.MethodNodeModelRootsSet, map[string]string{"action": "add", "path": dirPath}, false)
}
func (s *Service) RemoveNodeModelRoot(ctx context.Context, nodeID, dirPath string) (NodeModelRoots, *ApiError) {
	return s.setNodeRootsCall(ctx, nodeID, dirPath, remote.MethodNodeModelRootsSet, map[string]string{"action": "remove", "path": dirPath}, false)
}
func (s *Service) SetNodeWorkspace(ctx context.Context, nodeID, dirPath string) (NodeModelRoots, *ApiError) {
	return s.setNodeRootsCall(ctx, nodeID, dirPath, remote.MethodNodeWorkspaceSet, map[string]string{"path": dirPath}, true)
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

func (s *Service) CleanNodeWorkspace(ctx context.Context, nodeID string) (WorkspaceCleanupResult, *ApiError) {
	if s.nodes == nil {
		return WorkspaceCleanupResult{}, Err("not_found")
	}
	var res WorkspaceCleanupResult
	return res, s.nodes.call(ctx, nodeID, remote.MethodWorkspaceClean, map[string]any{}, &res)
}

func upsertNodeDownload(rt *RemoteNodeRuntime, task RemoteDownloadTask) (updated, completed bool) {
	for i, prev := range rt.Downloads {
		if prev.TaskID != task.TaskID {
			continue
		}
		if prev.State != task.State && (terminal(prev.State) || task.State == "queued") {
			return false, false
		}
		rt.Downloads[i] = task
		return true, task.State == "done" && prev.State != "done"
	}
	rt.Downloads = append(rt.Downloads, task)
	return true, task.State == "done"
}

func (m *NodeManager) ingestRemoteDownload(nodeID string, task RemoteDownloadTask) {
	rt := m.runtime(nodeID)
	if rt == nil {
		return
	}
	rt.mu.Lock()
	updated, completed := upsertNodeDownload(rt, task)
	rt.mu.Unlock()
	if updated {
		m.service.Bus.Publish("node.download.updated", map[string]any{"node_id": nodeID, "download": task})
	}
	if completed {
		m.goBackground(func() { m.refreshNodeLibraryAssets(m.service.ctx, nodeID) })
	}
}

func (m *NodeManager) syncNodeDownloads(ctx context.Context, nodeID string) {
	rt := m.runtime(nodeID)
	var raw json.RawMessage
	var tasks []RemoteDownloadTask
	if rt == nil || m.call(ctx, nodeID, remote.MethodNodeDownloadList, struct{}{}, &raw) != nil || json.Unmarshal(unwrapJSONField(raw, "downloads"), &tasks) != nil {
		return
	}
	seen := make(map[string]bool, len(tasks))
	rt.mu.Lock()
	for _, task := range tasks {
		if task.TaskID != "" {
			seen[task.TaskID] = true
			upsertNodeDownload(rt, task)
		}
	}
	rt.Downloads = slices.DeleteFunc(rt.Downloads, func(ex RemoteDownloadTask) bool {
		return !seen[ex.TaskID] && !terminal(ex.State)
	})
	rt.mu.Unlock()
	m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID})
}

func (s *Service) StartNodeDownload(ctx context.Context, nodeID string, req NodeDownloadStartRequest) (RemoteDownloadTask, *ApiError) {
	if s.nodes == nil {
		return RemoteDownloadTask{}, Err("not_found")
	}
	if req.Kind != "model" && req.Kind != "engine" {
		return RemoteDownloadTask{}, Err("invalid_request")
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
				req.Companions = provisioning.ResolveCatalogCompanions(doc, req.SourceURL, hfEndpoint)
			}
		}
	}
	var raw json.RawMessage
	params := struct {
		NodeDownloadStartRequest
		ProxyOrigin string `json:"proxy_origin,omitempty"`
		HFEndpoint  string `json:"hf_endpoint,omitempty"`
	}{req, str(settings.DownloadProxy), hfEndpoint}
	if err := s.nodes.call(ctx, nodeID, remote.MethodNodeDownloadStart, params, &raw); err != nil {
		return RemoteDownloadTask{}, err
	}
	task, err := decodeNodeDownload(raw)
	if err != nil {
		return RemoteDownloadTask{}, Err("remote_rpc_failed")
	}
	s.nodes.ingestRemoteDownload(nodeID, task)
	return task, nil
}

func (s *Service) CancelNodeDownload(ctx context.Context, nodeID, taskID string) (RemoteDownloadTask, *ApiError) {
	if !validRemoteCacheID(taskID) {
		return RemoteDownloadTask{}, Err("invalid_request")
	}
	if s.nodes == nil {
		return RemoteDownloadTask{}, Err("not_found")
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodNodeDownloadCancel, map[string]string{"task_id": taskID}, &raw); err != nil {
		return RemoteDownloadTask{}, err
	}
	task, err := decodeNodeDownload(raw)
	if err != nil {
		return RemoteDownloadTask{}, Err("remote_rpc_failed")
	}
	s.nodes.ingestRemoteDownload(nodeID, task)
	return task, nil
}

// --- Remote Services, Presets & Benchmarks ---

func (s *Service) RecentNodeServices(nodeID string) []ServicePreset {
	want := normalizePresetNodeID(nodeID)
	s.presetsMu.Lock()
	defer s.presetsMu.Unlock()
	out := []ServicePreset{}
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		if presets, err := sdb.listServicePresets(ctx, s.presetScopeKey(), want); err == nil {
			out = presets
		}
		return nil
	})
	return out
}

func (s *Service) NodeServicePresetsFor(nodeID, model, engine string) []ServicePreset {
	model, engine = strings.TrimSpace(model), strings.TrimSpace(engine)
	if model == "" || engine == "" {
		return nil
	}
	var out []ServicePreset
	for _, p := range s.RecentNodeServices(nodeID) {
		if p.Model == model && p.Engine == engine {
			out = append(out, p)
		}
	}
	return out
}

func (s *Service) SaveNodeServicePreset(nodeID string, p ServicePreset) error {
	p.NodeID = normalizePresetNodeID(nodeID)
	return s.SaveServicePreset(p)
}
func (s *Service) SaveNodeServicePresetChecked(nodeID string, p ServicePreset, overwrite bool) error {
	p.NodeID = normalizePresetNodeID(nodeID)
	return s.SaveServicePresetChecked(p, overwrite)
}
func (s *Service) DeleteNodeServicePreset(nodeID, model, engine, name string) error {
	_, err := s.deleteNodeServicePresets(nodeID, []ServicePresetKey{{Model: model, Engine: engine, PresetName: name}})
	return err
}
func (s *Service) DeleteNodeServicePresets(nodeID string, keys []ServicePresetKey) (int, error) {
	return s.deleteNodeServicePresets(nodeID, keys)
}

func resolveRemoteServiceAssets(snap NodeSnapshot, req StandaloneStartRequest) (modelPath, modelName, enginePath, engineName, family, installation, receipt string, apiErr *ApiError) {
	reg, entries, _ := projectNodeRegistry(snap)
	wm, we := strings.TrimSpace(req.Model), strings.TrimSpace(req.Engine)
	if i := slices.IndexFunc(reg.Models, func(m ModelAsset) bool { return m.Available && m.Name == wm }); i >= 0 {
		modelPath, modelName = reg.Models[i].Path, reg.Models[i].Name
	} else if i := slices.IndexFunc(reg.Models, func(m ModelAsset) bool { return m.Path == wm }); i >= 0 {
		if !reg.Models[i].Available {
			return "", "", "", "", "", "", "", Err("model_unavailable")
		}
		modelPath, modelName = reg.Models[i].Path, reg.Models[i].Name
	} else if !validOpaqueRemotePath(wm) {
		return "", "", "", "", "", "", "", Err("invalid_input")
	} else {
		modelPath, modelName = wm, remotePathBase(wm)
	}
	if i := slices.IndexFunc(entries, func(e registryEntry) bool { return e.engine.Name == we || e.path == we }); i >= 0 {
		e := entries[i]
		enginePath, engineName, family, installation = e.path, e.engine.Name, e.family, e.installation
		if r := strings.TrimSpace(e.receipt); strings.HasSuffix(strings.ToLower(r), "runtime-receipt.json") {
			receipt = r
		}
	} else if !validOpaqueRemotePath(we) {
		return "", "", "", "", "", "", "", Err("invalid_input")
	} else {
		enginePath, engineName = we, remotePathBase(we)
	}
	return modelPath, modelName, enginePath, engineName, family, installation, receipt, nil
}

func (s *Service) StartTargetService(ctx context.Context, nodeID string, req StandaloneStartRequest) (EngineState, *ApiError) {
	if isLocalNode(nodeID) {
		return s.StartStandalone(ctx, req)
	}
	return s.startRemoteService(ctx, nodeID, req, true)
}

func (s *Service) startRemoteService(ctx context.Context, nodeID string, req StandaloneStartRequest, savePreset bool) (EngineState, *ApiError) {
	if s.nodes == nil || !validNodeID(nodeID) {
		return EngineState{}, Err("invalid_request")
	}
	if err := s.nodeSweepGuard(ctx, nodeID); err != nil {
		return EngineState{}, err
	}
	if err := validateStandaloneStartRequest(req); err != nil {
		return EngineState{}, err
	}
	snap, err := s.Node(nodeID)
	if err != nil {
		return EngineState{}, err
	}
	mp, mn, ep, en, fam, inst, rcpt, err := resolveRemoteServiceAssets(snap, req)
	if err != nil {
		return EngineState{}, err
	}
	cleanedArgs, _ := SanitizeExtraArgs(req.ExtraArgs)
	params := map[string]any{"model": mp, "model_name": mn, "engine": ep, "engine_name": en, "context_size": req.ContextSize, "lan_access": req.LANAccess}
	for k, v := range map[string]string{"engine_family": fam, "installation": inst, "runtime_receipt": rcpt} {
		if v != "" {
			params[k] = v
		}
	}
	if req.Port > 0 {
		params["port"] = req.Port
	}
	if req.GPULayers != nil {
		params["gpu_layers"] = *req.GPULayers
	}
	if req.Threads != nil {
		params["threads"] = *req.Threads
	}
	if len(cleanedArgs) > 0 {
		params["extra_args"] = cleanedArgs
	}
	if req.Formal {
		params["formal"] = true
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodServiceStart, params, &raw); err != nil {
		return EngineState{}, err
	}
	var svc EngineState
	if len(raw) > 0 {
		var derr error
		if svc, derr = decodeRemoteService(raw); derr != nil {
			return EngineState{}, Err("remote_rpc_failed")
		}
	}
	svc.ServiceID, svc.ModelName, svc.EngineName = cmp.Or(svc.ServiceID, ServiceIDFor(mn, en)), cmp.Or(svc.ModelName, mn), cmp.Or(svc.EngineName, en)
	svc.PresetName, svc.State = strings.TrimSpace(req.PresetName), cmp.Or(svc.State, "starting")
	if svc.RequestedPort == 0 && req.Port > 0 {
		svc.RequestedPort = req.Port
	}
	s.nodes.publishServiceUpdate(nodeID, svc, mn, en)
	if savePreset {
		_ = s.SaveNodeServicePreset(nodeID, ServicePreset{
			PresetName: svc.PresetName, Model: mn, Engine: en, Port: req.Port, LANAccess: req.LANAccess, ContextSize: req.ContextSize,
			GPULayers: cloneValPtr(req.GPULayers), Threads: cloneValPtr(req.Threads), ExtraArgs: cleanedArgs,
			Formal: req.Formal && strings.TrimSpace(cmp.Or(fam, svc.Family, "mlx-lm")) == "mlx-lm", LastStartedAt: now(),
		})
	}
	return svc, nil
}

func (s *Service) StopNodeService(ctx context.Context, nodeID, serviceID string) (EngineState, *ApiError) {
	if s.nodes == nil || strings.TrimSpace(serviceID) == "" {
		return EngineState{}, Err("invalid_request")
	}
	if err := s.nodeSweepGuard(ctx, nodeID); err != nil {
		return EngineState{}, err
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodServiceStop, map[string]any{"service_id": serviceID}, &raw); err != nil {
		return EngineState{}, err
	}
	svc := EngineState{ServiceID: serviceID, State: "stopping"}
	if len(raw) > 0 {
		var derr error
		if svc, derr = decodeRemoteService(raw); derr != nil {
			return EngineState{}, Err("remote_rpc_failed")
		}
	}
	svc.ServiceID, svc.State = cmp.Or(svc.ServiceID, serviceID), cmp.Or(svc.State, "stopping")
	s.nodes.publishServiceUpdate(nodeID, svc, "", "")
	return svc, nil
}

func (s *Service) StopTargetService(ctx context.Context, nodeID, serviceID string) (EngineState, *ApiError) {
	if isLocalNode(nodeID) {
		if strings.TrimSpace(serviceID) == "" {
			return s.StopEngine()
		}
		return s.StopManagedService(serviceID)
	}
	return s.StopNodeService(ctx, nodeID, serviceID)
}

func (s *Service) StopTargetServiceAndWait(ctx context.Context, nodeID, serviceID string) *ApiError {
	if isLocalNode(nodeID) {
		if strings.TrimSpace(serviceID) == "" {
			return s.StopPrimaryEngineAndWait(ctx)
		}
		return s.StopManagedServiceAndWait(ctx, serviceID)
	}
	_, err := s.StopNodeService(ctx, nodeID, serviceID)
	return err
}

func (s *Service) GetNodeServiceLogs(ctx context.Context, nodeID, serviceID string, maxLines int) (string, *ApiError) {
	if s.nodes == nil || strings.TrimSpace(serviceID) == "" {
		return "", Err("invalid_request")
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodServiceLogs, map[string]any{"service_id": serviceID, "max_lines": maxLines}, &raw); err != nil {
		return "", err
	}
	var resp struct{ Logs, Log, Text string }
	if json.Unmarshal(raw, &resp) == nil {
		return cmp.Or(resp.Logs, resp.Log, resp.Text), nil
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return "", Err("remote_rpc_failed")
	}
	return text, nil
}

func (s *Service) TargetServiceLogs(ctx context.Context, nodeID, serviceID string, maxLines int) (string, *ApiError) {
	if isLocalNode(nodeID) {
		lines, err := s.ServiceLogTail(serviceID, maxLines)
		if err != nil {
			return "", err
		}
		return strings.Join(lines, "\n"), nil
	}
	return s.GetNodeServiceLogs(ctx, nodeID, serviceID, maxLines)
}

func (s *Service) DismissTargetExitedServiceNotice(nodeID, noticeID string) error {
	if isLocalNode(nodeID) {
		if strings.TrimSpace(noticeID) != "" {
			return s.DismissExitedServiceNoticeByID(noticeID)
		}
		return s.DismissExitedServiceNotice()
	}
	if s.nodes == nil || !validNodeID(nodeID) {
		return Err("not_found")
	}
	rt := s.nodes.runtime(nodeID)
	if rt == nil {
		return Err("not_found")
	}
	rt.mu.Lock()
	if strings.TrimSpace(noticeID) == "" {
		rt.ExitNotices = nil
	} else {
		rt.ExitNotices = slices.DeleteFunc(rt.ExitNotices, func(n ServiceExitNotice) bool { return n.ID == noticeID })
	}
	rt.mu.Unlock()
	s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID})
	return nil
}

func decodeRemoteTasks(raw json.RawMessage) ([]RunTask, error) {
	if tasks, err := decodeRemoteList(raw, []string{"jobs", "tasks"}, decodeRemoteTask); err == nil {
		return tasks, nil
	}
	single, err := decodeRemoteTask(raw)
	if err != nil {
		return nil, err
	}
	return []RunTask{single}, nil
}

func (s *Service) startNodeBenchmark(ctx context.Context, nodeID, action string, req any) ([]RunTask, *ApiError) {
	if err := s.nodeSweepGuard(ctx, nodeID); err != nil {
		return nil, err
	}
	rawReq, _ := json.Marshal(req)
	params := map[string]any{}
	_ = json.Unmarshal(rawReq, &params)
	params["action"] = action
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodJobStart, params, &raw); err != nil {
		return nil, err
	}
	tasks, err := decodeRemoteTasks(raw)
	if err != nil {
		return nil, Err("remote_rpc_failed")
	}
	jobs := make([]RemoteNodeJob, len(tasks))
	for i, t := range tasks {
		jobs[i] = RemoteNodeJob{Task: t}
	}
	s.nodes.publishJobUpdates(nodeID, jobs...)
	return tasks, nil
}

func (s *Service) startNodeBenchmarkConfigs(ctx context.Context, nodeID, action string, req NodeBenchmarkStartRequest) ([]RunTask, *ApiError) {
	if s.nodes == nil || len(req.ConfigPaths) == 0 || slices.ContainsFunc(req.ConfigPaths, func(p string) bool { return !validOpaqueRemotePath(p) }) {
		return nil, Err("invalid_request")
	}
	return s.startNodeBenchmark(ctx, nodeID, action, req)
}

func (s *Service) StartNodeBenchmark(ctx context.Context, nodeID string, req NodeBenchmarkStartRequest) ([]RunTask, *ApiError) {
	return s.startNodeBenchmarkConfigs(ctx, nodeID, "start", req)
}
func (s *Service) RerunNodeBenchmark(ctx context.Context, nodeID string, req NodeBenchmarkStartRequest) ([]RunTask, *ApiError) {
	return s.startNodeBenchmarkConfigs(ctx, nodeID, "rerun", req)
}
func (s *Service) ResumeNodeBenchmark(ctx context.Context, nodeID string, req ResumeRunRequest) ([]RunTask, *ApiError) {
	if s.nodes == nil || !validOpaqueRemotePath(req.FromRun) {
		return nil, Err("invalid_request")
	}
	return s.startNodeBenchmark(ctx, nodeID, "resume", req)
}

func (s *Service) CancelNodeBenchmark(ctx context.Context, nodeID, jobID string) (RunTask, *ApiError) {
	if s.nodes == nil || strings.TrimSpace(jobID) == "" {
		return RunTask{}, Err("invalid_request")
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodJobCancel, map[string]any{"job_id": jobID}, &raw); err != nil {
		return RunTask{}, err
	}
	tasks, err := decodeRemoteTasks(raw)
	if err != nil || len(tasks) != 1 {
		return RunTask{}, Err("remote_rpc_failed")
	}
	s.nodes.publishJobUpdates(nodeID, RemoteNodeJob{Task: tasks[0]})
	return tasks[0], nil
}

func (s *Service) StartNodeCandidateBenchmark(ctx context.Context, nodeID string, req RemoteCandidateBenchmarkRequest) (RunTask, *ApiError) {
	if s.nodes == nil || !validNodeID(nodeID) || len(req.Bundles) < 1 {
		return RunTask{}, Err("invalid_request")
	}
	if err := s.nodeSweepGuard(ctx, nodeID); err != nil {
		return RunTask{}, err
	}
	seen, bundles := map[string]bool{}, make([]string, 0, len(req.Bundles))
	for _, b := range req.Bundles {
		if t := strings.TrimSpace(b); !ValidDownloadName(t) || seen[t] {
			return RunTask{}, Err("invalid_request")
		} else {
			seen[t] = true
			bundles = append(bundles, t)
		}
	}
	snap, err := s.Node(nodeID)
	if err != nil {
		return RunTask{}, err
	}
	mp, mn, ep, en, fam, inst, rcpt, err := resolveRemoteServiceAssets(snap, StandaloneStartRequest{Model: req.ModelName, Engine: req.EngineName, ContextSize: cmp.Or(req.ContextSize, int64(8192))})
	if err != nil {
		return RunTask{}, err
	}
	params := map[string]any{"action": "candidate_run", "model_path": mp, "model_name": mn, "engine_path": ep, "engine_name": en, "bundles": bundles}
	if req.ContextSize > 0 {
		params["context_size"] = req.ContextSize
	}
	backend := ""
	if strings.TrimSpace(req.ReuseServiceID) == "" {
		backend = DetectEngineBackend(EngineBackendQuery{Family: fam, EnginePath: ep, Name: en, Platform: strings.TrimSpace(snap.Record.Platform)})
	}
	for k, v := range map[string]string{
		"engine_family": fam, "backend": backend, "installation": inst, "runtime_receipt": rcpt,
		"reasoning_mode":   cmp.Or(strings.TrimSpace(req.ReasoningMode), s.ReasoningMode()),
		"reuse_service_id": strings.TrimSpace(req.ReuseServiceID), "initial_exclusivity": strings.TrimSpace(req.InitialExclusivity),
	} {
		if v != "" {
			params[k] = v
		}
	}
	return s.startRemoteJob(ctx, nodeID, params)
}

func (s *Service) startRemoteJob(ctx context.Context, nodeID string, params map[string]any) (RunTask, *ApiError) {
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodJobStart, params, &raw); err != nil {
		return RunTask{}, err
	}
	job, err := decodeRemoteJob(raw)
	if err != nil || job.Task.TaskId == "" {
		return RunTask{}, Err("remote_rpc_failed")
	}
	s.nodes.publishJobUpdates(nodeID, job)
	return job.Task, nil
}

func (s *Service) NodeRunDetail(nodeID, taskID string) (RunTaskDetail, *ApiError) {
	if isLocalNode(nodeID) {
		return s.RunDetail(taskID)
	}
	if s.nodes == nil || !validNodeID(nodeID) || strings.TrimSpace(taskID) == "" {
		return RunTaskDetail{}, Err("invalid_request")
	}
	rt := s.nodes.runtime(nodeID)
	if rt == nil {
		return RunTaskDetail{}, Err("not_found")
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	for _, j := range rt.Jobs {
		if j.Task.TaskId == taskID {
			return clone(RunTaskDetail{Task: j.Task, Progress: j.Progress, Resources: j.Resources}), nil
		}
	}
	return RunTaskDetail{}, Err("not_found")
}

func (s *Service) hasCachedRemoteReport(nodeID, remoteReportID string) bool {
	if !validNodeID(nodeID) || !validRemoteCacheID(remoteReportID) {
		return false
	}
	found := false
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		var one int
		found = sdb.db != nil && sdb.db.Reader.QueryRowContext(ctx, `SELECT 1 FROM remote_reports_cache WHERE scope_key=? AND node_id=? AND remote_report_id=? LIMIT 1;`, s.remoteReportsScopeKey(), nodeID, remoteReportID).Scan(&one) == nil
		return nil
	})
	return found
}

// --- Node Library Projection, Catalog & Remote Engine Updates ---

func remotePathBase(raw string) string {
	t := strings.TrimRight(strings.TrimSpace(raw), `/\`)
	if idx := strings.LastIndexAny(t, `/\`); idx >= 0 {
		return t[idx+1:]
	}
	return t
}

func nodeRecordPlatform(rec NodeRecord) string {
	if p := strings.TrimSpace(rec.Platform); p != "" {
		return p
	}
	if rec.OS != "" && rec.Arch != "" {
		return rec.OS + "/" + rec.Arch
	}
	return ""
}

func projectNodeRegistry(snap NodeSnapshot) (Registry, []registryEntry, map[string]string) {
	var roots []string
	if r := strings.TrimSpace(snap.Record.ModelsRoot); r != "" {
		roots = append(roots, r)
	}
	for _, ex := range snap.Record.ExtraModelsRoots {
		if t := strings.TrimSpace(ex); t != "" {
			roots = append(roots, t)
		}
	}
	reg := Registry{Refreshing: snap.AssetsSnapshot.AssetsRefreshing || snap.Refreshing, ModelError: snap.AssetsSnapshot.AssetsError, ModelRoots: roots}
	scanned, _ := snap.AssetsSnapshot.AssetScan()
	reg.ScanIncomplete = scanned == nil || snap.AssetsSnapshot.AssetsError != nil
	if scanned == nil {
		return reg, nil, nil
	}
	if scanned.TotalModelBytes != nil {
		reg.TotalModelBytes = *scanned.TotalModelBytes
	}
	for _, r := range scanned.Roots {
		if r.Kind == "models" && r.DiskFreeBytes != nil {
			reg.DiskFreeBytes = ptr(*r.DiskFreeBytes)
			break
		}
	}
	names, files, primaryRoot := map[string]int{}, map[string]int{}, strings.TrimSpace(snap.Record.ModelsRoot)
	for _, m := range scanned.Models {
		file := remotePathBase(m.Path)
		name := cmp.Or(strings.TrimSpace(m.Name), file)
		names[name]++
		files[file]++
		if m.SizeBytes != nil && scanned.TotalModelBytes == nil {
			reg.TotalModelBytes += *m.SizeBytes
		}
		del := false
		if m.Deletable != nil {
			del = *m.Deletable
		} else if primaryRoot != "" {
			t, r := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(m.Path), `\`, "/"), "/"), strings.TrimRight(strings.ReplaceAll(primaryRoot, `\`, "/"), "/")
			if strings.Contains(m.Path, `\`) || strings.Contains(primaryRoot, `\`) {
				t, r = strings.ToLower(t), strings.ToLower(r)
			}
			del = t != "" && t != r && strings.HasPrefix(t, r+"/")
		}
		reg.Models = append(reg.Models, ModelAsset{
			Name: name, Format: m.Format, SizeBytes: m.SizeBytes, FileType: m.FileType, QuantFormat: m.QuantFormat,
			BlockCount: m.BlockCount, HeadCountKV: m.HeadCountKV, HeadDim: m.HeadDim, KVElementsPerToken: m.KVElementsPerToken,
			Architecture: str(m.Architecture), ContextLength: m.ContextLength, Available: m.Available, Reason: str(m.Reason),
			Path: m.Path, DeletePath: strings.TrimSpace(m.DeletePath), Deletable: del,
		})
	}
	for i := range reg.Models {
		if m := &reg.Models[i]; names[m.Name] > 1 {
			m.Name = remotePathBase(m.Path)
			if files[m.Name] > 1 || names[m.Name] > 0 {
				sum := sha256.Sum256([]byte(m.Path))
				m.Name += fmt.Sprintf(" · %x", sum[:6])
			}
		}
	}
	entries, verByName, seenNames, platform := make([]registryEntry, 0, len(scanned.Engines)), make(map[string]string, len(scanned.Engines)), map[string]int{}, strings.TrimSpace(snap.Record.Platform)
	for _, e := range scanned.Engines {
		fam, ver := strings.TrimSpace(e.Family), cmp.Or(strings.TrimSpace(e.Distribution), strings.TrimSpace(e.Version))
		base := fam
		if fam != "" && ver != "" {
			base = fam + " · " + ver
		} else if fam == "" {
			t := strings.TrimRight(strings.TrimSpace(e.Path), `/\`)
			parent := ""
			if idx := strings.LastIndexAny(t, `/\`); idx > 0 {
				parent = remotePathBase(t[:idx])
			}
			base = pickStr(parent != "" && !strings.EqualFold(parent, "engine") && !strings.EqualFold(parent, "bin"), parent, remotePathBase(e.Path))
		}
		base = cmp.Or(base, e.Path)
		seenNames[base]++
		name := base
		if seenNames[base] > 1 {
			name = fmt.Sprintf("%s #%d", base, seenNames[base])
		}
		normFam := cmp.Or(version.NormalizeCatalogFamilyID(e.Family, name, e.Path), fam)
		isInst := strings.EqualFold(remotePathBase(e.Path), "installation.json")
		mode := cmp.Or(strings.TrimSpace(e.InstallMode), pickStr(isInst, "managed_venv", "binary"))
		kind := pickStr(mode == "managed_venv" || isInst, "local_installation", "binary")
		managed, deletable := e.Managed != nil && *e.Managed, e.Deletable != nil && *e.Deletable
		mlxVLM := ""
		for k, v := range e.Packages {
			if strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "_", "-") == "mlx-vlm" {
				mlxVLM = strings.TrimSpace(v)
				break
			}
		}
		asset := EngineAsset{
			Name: name, Family: normFam, Kind: kind, Source: pickStr(managed, l10n.TR("core.registry.source.managed"), l10n.TR("core.registry.source.local_engine")),
			Managed: managed, InstallMode: mode, Python: strings.TrimSpace(e.Python), Version: strings.TrimSpace(e.Version), Distribution: strings.TrimSpace(e.Distribution),
			Backend: cmp.Or(NormalizeComputeBackend(e.Backend), DetectEngineBackend(EngineBackendQuery{Family: normFam, EnginePath: e.Path, Name: name, Distribution: strings.TrimSpace(e.Distribution), Platform: platform})),
			Path:    e.Path, DeletePath: strings.TrimSpace(e.DeletePath), MLXVLMVersion: mlxVLM, Deletable: deletable,
		}
		entry := registryEntry{path: e.Path, rawPath: e.Path, family: normFam, receipt: str(e.Receipt), displayName: name, engine: asset}
		if kind == "local_installation" {
			entry.installation = e.Path
		}
		reg.Engines, entries = append(reg.Engines, asset), append(entries, entry)
		if asset.Version != "" {
			verByName[asset.Name] = asset.Version
		}
	}
	ApplyDefaultEngineFlags(reg.Engines, nil, nil)
	if len(reg.Engines) > 0 {
		reg.DefaultEngine = reg.Engines[0].Name
		if i := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool { return e.IsDefault }); i >= 0 {
			reg.DefaultEngine = reg.Engines[i].Name
		}
	}
	return reg, entries, verByName
}

func ProjectNodeRegistry(snap NodeSnapshot) Registry {
	reg, _, _ := projectNodeRegistry(snap)
	return reg
}

func (s *Service) NodeRegistry(nodeID string) (Registry, *ApiError) {
	if isLocalNode(nodeID) {
		return s.Registry(), nil
	}
	snap, err := s.Node(nodeID)
	if err != nil {
		return Registry{}, err
	}
	return ProjectNodeRegistry(snap), nil
}

func (s *Service) EngineCatalogForNode(nodeID string) ([]EngineFamilyCatalog, *ApiError) {
	platform := CurrentPlatform()
	if !isLocalNode(nodeID) {
		if s.nodes == nil || !validNodeID(nodeID) {
			return nil, Err("not_found")
		}
		s.nodes.mu.RLock()
		rec, ok := s.nodes.records[nodeID]
		s.nodes.mu.RUnlock()
		if !ok || rec.Revoked {
			return nil, Err("not_found")
		}
		if platform = nodeRecordPlatform(rec); platform == "" {
			return nil, Err("node_platform_unknown")
		}
	}
	var out []EngineFamilyCatalog
	for _, fam := range DefaultEngineCatalog().Families() {
		if fam.Releases = fam.ReleasesForPlatform(platform, false); len(fam.Releases) > 0 {
			out = append(out, fam)
		}
	}
	return out, nil
}

func (m *NodeManager) fillNodeEngineDownload(nodeID string, req *NodeDownloadStartRequest) *ApiError {
	m.mu.RLock()
	rec, ok := m.records[nodeID]
	m.mu.RUnlock()
	if !ok || rec.Revoked {
		return Err("not_found")
	}
	plat := nodeRecordPlatform(rec)
	targetPlat := cmp.Or(strings.TrimSpace(req.TargetPlatform), plat)
	fam, ok := DefaultEngineCatalog().FamilyByID(strings.TrimSpace(req.Family))
	if targetPlat == "" || (plat != "" && targetPlat != plat) || !ok {
		return Err("invalid_request")
	}
	var release EngineRelease
	var build EnginePlatformBuild
	matched := false
	for _, rel := range fam.ReleasesForPlatform(targetPlat, false) {
		if rel.ID != strings.TrimSpace(req.ReleaseID) {
			continue
		}
		for _, b := range rel.Builds {
			if b.ID == strings.TrimSpace(req.BuildID) && (b.CanManagedVenvInstallOn(targetPlat) || b.CanDirectDownloadOn(targetPlat)) {
				release, build, matched = rel, b, true
				break
			}
		}
	}
	if !matched {
		return Err("invalid_request")
	}
	req.Family, req.ReleaseID, req.BuildID, req.TargetPlatform = strings.TrimSpace(req.Family), release.ID, build.ID, targetPlat
	req.InstallMode, req.SourceURL, req.RuntimeProfile = string(build.AcquireMode), managedEngineSourceURL(release, build), cmp.Or(build.Profile, req.RuntimeProfile)
	if strings.TrimSpace(req.OutName) == "" && req.Family == "llama-cpp" && containsAnySub(strings.ToLower(build.Variant+build.Profile), "cuda") {
		req.OutName = sanitizeNodeReleaseID(req.Family + "-" + release.ID + "-cuda")
	}
	var rts []NodeRuntimeArchive
	for _, a := range build.Artifacts {
		if a.Role == "runtime" && a.URL != "" {
			rts = append(rts, NodeRuntimeArchive{SourceURL: a.URL, ExpectedSHA256: a.SHA256, Bytes: a.Bytes})
		} else if a.Role != "runtime" && a.SHA256 != "" {
			req.ExpectedSHA256 = a.SHA256
		}
	}
	if len(rts) == 1 {
		req.RuntimeSourceURL, req.RuntimeExpectedSHA256 = rts[0].SourceURL, rts[0].ExpectedSHA256
	} else if len(rts) > 1 {
		req.RuntimeSources = rts
	}
	if build.ManagedSpec != nil {
		req.Python, req.Packages, req.WheelURLs = build.ManagedSpec.Python, build.ManagedSpec.Packages, build.ManagedSpec.WheelURLs
	}
	return nil
}

func sanitizeNodeReleaseID(raw string) string {
	return cmp.Or(strings.Trim(strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, strings.TrimSpace(raw)), "-"), "latest")
}

func (s *Service) NodeEngineUpdates(nodeID string) EngineUpdatesStatus {
	if isLocalNode(nodeID) {
		return s.EngineUpdateStatus()
	}
	snap, err := s.Node(nodeID)
	if err != nil {
		return EngineUpdatesStatus{State: EngineUpdateCheckIdle, Updates: map[string]EngineUpdateInfo{}}
	}
	_, entries, verByName := projectNodeRegistry(snap)
	var rem map[string]remoteEngineRelease
	if s.engineUpdater != nil {
		s.engineUpdater.loadCacheOnce()
		rem = s.engineUpdater.remoteSnapshot()
	}
	updates := evaluateEngineUpdates(engineUpdateEvalInput{
		engines: entries, versionByName: verByName, remote: rem,
		platform: cmp.Or(nodeRecordPlatform(snap.Record), CurrentPlatform()), remoteNode: true, defaultVLLMPyMinor: "12",
	})
	return EngineUpdatesStatus{
		State: cmp.Or(snap.EngineUpdateState, EngineUpdateCheckIdle), CheckedAt: clone(snap.EngineUpdateCheckedAt),
		UpdatableCount: countUpdatableEngineTargets(updates), Error: clone(snap.EngineUpdateErr), Updates: updates,
	}
}

func (s *Service) CheckNodeEngineUpdates(ctx context.Context, nodeID string) (EngineUpdatesStatus, *ApiError) {
	if isLocalNode(nodeID) {
		return s.CheckEngineUpdates(ctx)
	}
	ctx = cmp.Or[context.Context](ctx, s.ctx)
	snap, err := s.Node(nodeID)
	if err != nil {
		return EngineUpdatesStatus{}, err
	}
	platform := cmp.Or(nodeRecordPlatform(snap.Record), CurrentPlatform())
	_, entries, verByName := projectNodeRegistry(snap)
	seen := map[string]engineCheckUpstreamTarget{}
	for _, e := range entries {
		fam := version.NormalizeCatalogFamilyID(e.engine.Family, e.family, e.engine.Name, e.path)
		dist, pyMinor := "", ""
		if fam == "llama-cpp" {
			dist = remoteLlamaDistribution(e, cmp.Or(strings.TrimSpace(verByName[e.engine.Name]), strings.TrimSpace(e.engine.Version)))
		} else if fam == "vllm" || fam == "omlx" {
			pyMinor = cmp.Or(version.ParsePythonMinor(e.engine.Python), "12")
		}
		addEngineUpstreamTarget(seen, fam, dist, platform, pyMinor)
	}
	var targets []engineCheckUpstreamTarget
	for _, t := range seen {
		targets = append(targets, t)
	}
	var fetchErr *ApiError
	nowTime := time.Now().UTC()
	if s.engineUpdater != nil {
		nowTime = s.engineUpdater.opts.Now().UTC()
		if len(targets) > 0 {
			s.engineUpdater.loadCacheOnce()
			succeeded, firstErr, apiErr := s.engineUpdater.fetchAndMergeTargets(ctx, targets, nowTime)
			if apiErr != nil {
				fetchErr = apiErr
			} else if succeeded == 0 && firstErr != nil {
				fetchErr = &ApiError{Code: "engine_update_check_failed", Message: l10n.TR("core.engine_update.err.check_failed")}
			}
		}
	}
	if rt := s.nodes.runtime(nodeID); rt != nil {
		rt.mu.Lock()
		if fetchErr != nil {
			rt.EngineUpdateState, rt.EngineUpdateErr = EngineUpdateCheckError, clone(fetchErr)
		} else {
			nowStr := nowTime.Format(time.RFC3339)
			rt.EngineUpdateState, rt.EngineUpdateCheckedAt, rt.EngineUpdateErr = EngineUpdateCheckReady, &nowStr, nil
		}
		rt.mu.Unlock()
	}
	status := s.NodeEngineUpdates(nodeID)
	s.Bus.Publish("node.engine_updates", map[string]any{"node_id": nodeID, "status": status})
	return status, fetchErr
}

func (s *Service) resolveNodeEngineTarget(nodeID, engineName string) (NodeSnapshot, *EngineAsset, *ApiError) {
	if !validNodeID(nodeID) || strings.TrimSpace(engineName) == "" {
		return NodeSnapshot{}, nil, Err("invalid_request")
	}
	snap, err := s.Node(nodeID)
	if err != nil {
		return NodeSnapshot{}, nil, err
	}
	reg, _, _ := projectNodeRegistry(snap)
	if i := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool { return e.Name == engineName }); i >= 0 {
		return snap, &reg.Engines[i], nil
	}
	return NodeSnapshot{}, nil, Err("not_found")
}

func (s *Service) BuildNodeEngineUpdateRequest(nodeID, engineName string) (NodeDownloadStartRequest, *ApiError) {
	snap, target, err := s.resolveNodeEngineTarget(nodeID, engineName)
	if err != nil {
		return NodeDownloadStartRequest{}, err
	}
	info, ok := s.NodeEngineUpdates(nodeID).Updates[engineName]
	if !ok || !info.CanOneClickUpdate() {
		return NodeDownloadStartRequest{}, Conflict("engine_update_not_available")
	}
	platform := nodeRecordPlatform(snap.Record)
	req := NodeDownloadStartRequest{Kind: "engine", Title: strings.TrimSpace(info.Family + " " + info.LatestVersion), Family: info.Family, ReleaseID: info.ReleaseID, TargetPlatform: platform, Upgrade: true}
	if target.Deletable {
		req.ReplacePath = target.Path
	}
	switch info.Action {
	case EngineUpdateActionVenv:
		if info.Family == "mlx-lm" && engineUpdateAtLatest(info) && slices.Contains(info.MissingComponents, "mlx-vlm") {
			return s.BuildNodeEngineMLXVLMRepairRequest(nodeID, engineName)
		}
		if !target.Deletable {
			return NodeDownloadStartRequest{}, Conflict("engine_update_not_available")
		}
		req.InstallMode, req.ReleaseID = "managed_venv", sanitizeNodeReleaseID(info.LatestVersion)
		if platform == "darwin/arm64" && len(info.WheelURLs) > 0 {
			req.WheelURLs = slices.Clone(info.WheelURLs)
		} else {
			ver := ""
			if info.Family == "mlx-lm" {
				if t := strings.TrimPrefix(strings.TrimSpace(info.LatestVersion), "v"); t != "" {
					if _, ok := version.ParseSemverVersion(t); ok {
						ver = t
					}
				}
			}
			req.Packages = provisioning.ManagedVenvUpgradePackages(info.Family, ver)
		}
	case EngineUpdateActionDownload:
		req.InstallMode, req.Source, req.SourceURL, req.TotalBytes = "binary", "github", info.DownloadURL, info.AssetBytes
		wantCUDA := strings.Contains(strings.ToLower(target.Distribution), "cuda")
		if fam, ok := DefaultEngineCatalog().FamilyByID(info.Family); ok {
			rels := fam.ReleasesForPlatform(platform, false)
			matched := false
			for _, rel := range rels {
				for _, b := range rel.Builds {
					if slices.ContainsFunc(b.Artifacts, func(a EngineArtifact) bool { return info.DownloadURL != "" && a.URL == info.DownloadURL }) {
						req.ReleaseID, req.BuildID, matched = rel.ID, b.ID, true
						break
					}
				}
			}
			if !matched && info.ReleaseID != "" {
				for _, rel := range rels {
					if rel.ID != info.ReleaseID {
						continue
					}
					for _, b := range rel.Builds {
						if wantCUDA == containsAnySub(strings.ToLower(b.Variant+b.Profile), "cuda") && (b.CanDirectDownloadOn(platform) || b.CanManagedVenvInstallOn(platform)) {
							req.ReleaseID, req.BuildID = rel.ID, b.ID
							break
						}
					}
				}
			}
		}
		req.ReleaseID = cmp.Or(req.ReleaseID, sanitizeNodeReleaseID(info.LatestVersion))
		if info.Family == "llama-cpp" && (wantCUDA || platform == "windows/amd64" || platform == "linux/amd64") {
			req.OutName = sanitizeNodeReleaseID(req.Family + "-" + req.ReleaseID + pickStr(wantCUDA, "-cuda", "-cpu"))
		}
	default:
		return NodeDownloadStartRequest{}, Conflict("engine_update_not_available")
	}
	return req, nil
}

func (s *Service) BuildNodeEngineMLXVLMRepairRequest(nodeID, engineName string) (NodeDownloadStartRequest, *ApiError) {
	snap, target, err := s.resolveNodeEngineTarget(nodeID, engineName)
	if err != nil {
		return NodeDownloadStartRequest{}, err
	}
	if !strings.EqualFold(strings.TrimSpace(target.Family), "mlx-lm") || target.InstallMode != "managed_venv" || !target.Deletable {
		return NodeDownloadStartRequest{}, Conflict("engine_update_not_available")
	}
	if engines.MLXVLMVersionSatisfied(target.MLXVLMVersion) {
		return NodeDownloadStartRequest{}, &ApiError{Code: "engine_up_to_date", Message: l10n.TR("core.engine_update.err.up_to_date")}
	}
	return NodeDownloadStartRequest{
		Kind: "engine", Title: fmt.Sprintf("mlx-lm · mlx-vlm %s", provisioning.MLXVLMVersion), Family: "mlx-lm",
		ReleaseID:      sanitizeNodeReleaseID(cmp.Or(strings.TrimSpace(target.Version), provisioning.MLXLMVersion)),
		TargetPlatform: nodeRecordPlatform(snap.Record), InstallMode: "managed_venv", Upgrade: true, ReplacePath: target.Path,
		WheelURLs: provisioning.MLXVLMRepairWheelURLs(), Packages: provisioning.MLXVLMRepairPackages(),
	}, nil
}

// --- Node CLI Upgrade & NodeReadAPI / NodeRuntimeGuard ---

func isWindowsOSHint(nodeOS string) bool {
	l := strings.ToLower(strings.TrimSpace(nodeOS))
	return l == "windows" || strings.HasPrefix(l, "windows/")
}
func NodeManualInstallOnlyCommand(target string) string {
	return NodeManualInstallOnlyCommandForOS(target, "")
}
func NodeManualInstallOnlyCommandForOS(target, nodeOS string) string {
	if isWindowsOSHint(nodeOS) {
		return remote.ManualUpgradeCommandWindows(target, "", false)
	}
	return remote.ManualUpgradeCommandUnix(target, "", false)
}
func NodeManualUpgradeCommandForOS(target, stateDir, nodeOS string) string {
	if isWindowsOSHint(nodeOS) {
		return remote.ManualUpgradeCommandWindows(target, stateDir, true)
	}
	return remote.ManualUpgradeCommandUnix(target, stateDir, true)
}

func NodeCLIOutdated(nodeVersion, hubVersion string) bool {
	nv, okN := version.ParseSemver(strings.TrimSpace(nodeVersion))
	hv, okH := version.ParseSemver(strings.TrimSpace(hubVersion))
	return okN && okH && version.CompareSemver(nv, hv) < 0
}

func (s *Service) UpgradeNode(ctx context.Context, nodeID string) (NodeRecord, *ApiError) {
	ctx = cmp.Or[context.Context](ctx, context.Background())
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
	params := map[string]string{"version": target}
	if proxy := str(s.Settings().Effective.DownloadProxy); proxy != "" {
		params["proxy_origin"] = proxy
	}
	callCtx, cancel := context.WithTimeout(ctx, nodeUpgradeCallTimeout)
	failure = s.nodes.call(callCtx, nodeID, remote.MethodNodeCLIUpgrade, params, nil)
	cancel()
	if failure != nil && failure.Code != "node_offline" {
		if failure.Code == "cancelled" && ctx.Err() == nil {
			return NodeRecord{}, Err("node_upgrade_timeout")
		}
		if failure.Code == "method_not_found" {
			return NodeRecord{}, &ApiError{Code: "cli_upgrade_unsupported", Message: failure.Message, Limitations: []string{}, Details: map[string]any{"manual_command": NodeManualInstallOnlyCommandForOS(target, nodeOS), "state_dir_unknown": true, "reason": "legacy_agent"}}
		}
		if failure.Code == "cli_upgrade_unsupported" {
			out := *failure
			out.Details = maps.Clone(failure.Details)
			if out.Details == nil {
				out.Details = map[string]any{}
			}
			stateDir, _ := failure.Details["state_dir"].(string)
			isDef, hasDef := failure.Details["default_state_dir"].(bool)
			switch {
			case strings.TrimSpace(stateDir) != "" && !(hasDef && isDef):
				out.Details["manual_command"] = NodeManualUpgradeCommandForOS(target, strings.TrimSpace(stateDir), nodeOS)
			case hasDef && isDef:
				out.Details["manual_command"] = NodeManualUpgradeCommandForOS(target, "", nodeOS)
			default:
				out.Details["manual_command"], out.Details["state_dir_unknown"] = NodeManualInstallOnlyCommandForOS(target, nodeOS), true
			}
			return NodeRecord{}, &out
		}
		return NodeRecord{}, failure
	}
	answered, confirmed := "", ""
	var confirmedPeer remote.NodePeer
	deadline := time.Now().Add(nodeUpgradeReconnectTimeout)
	for time.Now().Before(deadline) {
		if !sleepContext(ctx, nodeUpgradePollInterval) {
			return NodeRecord{}, Err("cancelled")
		}
		answered = ""
		var peer remote.NodePeer
		if sn, err := s.Node(nodeID); err == nil && sn.Online {
			if p, perr := s.nodes.peer(nodeID); perr == nil {
				peer = p
				pctx, pcancel := context.WithTimeout(ctx, nodeProbeTimeout)
				var ping struct {
					CLIVersion string `json:"cli_version"`
				}
				if p.Call(pctx, remote.MethodNodePing, struct{}{}, &ping) == nil {
					answered = strings.TrimPrefix(ping.CLIVersion, "v")
				}
				pcancel()
			}
		}
		if answered == target {
			rec, apiErr := s.nodes.updateRecord(nodeID, func(r *NodeRecord) { r.CLIVersion = answered })
			if apiErr == nil || apiErr.Code == "internal_error" {
				s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID})
			}
			return rec, apiErr
		}
		if answered != "" {
			confirmed, confirmedPeer = answered, peer
		}
	}
	if ctx.Err() != nil {
		return NodeRecord{}, Err("cancelled")
	}
	if cur, perr := s.nodes.peer(nodeID); perr == nil && confirmed != "" && cur == confirmedPeer {
		if _, apiErr := s.nodes.updateRecord(nodeID, func(r *NodeRecord) { r.CLIVersion = confirmed }); apiErr != nil {
			return NodeRecord{}, apiErr
		}
		s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID})
	}
	if answered != "" {
		return NodeRecord{}, Err("node_upgrade_version_mismatch")
	}
	return NodeRecord{}, Err("node_upgrade_timeout")
}

type NodeRuntimeSlice struct {
	NodeID, DisplayName string
	IsRemote, Online    bool
	Services            []EngineState
	PrimaryState        EngineState
	ExitNotices         []ServiceExitNotice
	Tasks               []RunTask
}

type RuntimeDelta struct {
	NodeID, ResyncReason    string
	Changed, ResyncRequired bool
	NextCursor              uint64
	Snapshot                *NodeRuntimeSlice
}

type NodeReadAPI interface {
	ReadNodeRuntime(nodeID string) (NodeRuntimeSlice, uint64, error)
	SubscribeRuntime() (<-chan struct{}, func(), uint64)
	PollRuntimeDelta(nodeID string, afterCursor uint64) (RuntimeDelta, error)
}

var _ NodeReadAPI = (*Service)(nil)

func CanonicalNodeID(nodeID string) string { return cmp.Or(strings.TrimSpace(nodeID), LocalNodeID) }
func isEffectiveServiceState(s string) bool {
	return s == "starting" || s == "running" || s == "stopping" || s == "orphaned"
}

func LocalRuntimeServices(managed []EngineState, primary EngineState) []EngineState {
	if len(managed) > 0 {
		return clone(managed)
	}
	if isEffectiveServiceState(primary.State) {
		return []EngineState{clone(primary)}
	}
	return nil
}

func RemoteRuntimeServices(services []EngineState) []EngineState {
	var out []EngineState
	for _, svc := range services {
		if isEffectiveServiceState(svc.State) {
			cp := clone(svc)
			cp.Origin = cmp.Or(cp.Origin, EngineOriginStandalone)
			out = append(out, cp)
		}
	}
	return out
}

func ProjectLocalRuntimeSlice(displayName string, managed []EngineState, primary EngineState, notices []ServiceExitNotice, tasks []RunTask) NodeRuntimeSlice {
	return NodeRuntimeSlice{
		NodeID: LocalNodeID, DisplayName: cmp.Or(strings.TrimSpace(displayName), LocalNodeID), Online: true,
		Services: LocalRuntimeServices(managed, primary), PrimaryState: clone(primary), ExitNotices: clone(notices), Tasks: clone(tasks),
	}
}

func ProjectRemoteRuntimeSlice(snap NodeSnapshot) NodeRuntimeSlice {
	id := CanonicalNodeID(snap.Record.NodeID)
	tasks := make([]RunTask, len(snap.Jobs))
	for i, j := range snap.Jobs {
		tasks[i] = clone(j.Task)
	}
	return NodeRuntimeSlice{
		NodeID: id, DisplayName: cmp.Or(strings.TrimSpace(snap.Record.DisplayName), strings.TrimSpace(snap.Record.Hostname), id),
		IsRemote: true, Online: snap.Online, Services: RemoteRuntimeServices(snap.Services), ExitNotices: clone(snap.ExitNotices), Tasks: tasks,
	}
}

func (s *Service) ReadNodeRuntime(nodeID string) (NodeRuntimeSlice, uint64, error) {
	targetID, cursor := CanonicalNodeID(nodeID), uint64(0)
	if targetID == LocalNodeID && s.localOwner != nil {
		if err := s.localOwner.syncBusIfChanged(s.ctx, s.Bus); err != nil {
			return NodeRuntimeSlice{}, 0, err
		}
	}
	if s.Bus != nil {
		_, cursor = s.Bus.Recent(0)
	}
	snap, apiErr := s.Node(targetID)
	if apiErr != nil {
		return NodeRuntimeSlice{}, cursor, apiErr
	}
	if targetID != LocalNodeID {
		return ProjectRemoteRuntimeSlice(snap), cursor, nil
	}
	tasks := make([]RunTask, len(snap.Jobs))
	for i, j := range snap.Jobs {
		tasks[i] = clone(j.Task)
	}
	slice := ProjectLocalRuntimeSlice(snap.Record.DisplayName, snap.Services, s.Engine(), snap.ExitNotices, tasks)
	if s.localOwner != nil {
		if err := s.mergeLocalOwnerIntoSlice(&slice); err != nil {
			return NodeRuntimeSlice{}, cursor, err
		}
	}
	return slice, cursor, nil
}

func (s *Service) SubscribeRuntime() (<-chan struct{}, func(), uint64) {
	if s.Bus == nil {
		return make(chan struct{}), func() {}, 0
	}
	return s.Bus.Subscribe()
}

func (s *Service) PollRuntimeDelta(nodeID string, afterCursor uint64) (RuntimeDelta, error) {
	targetID := CanonicalNodeID(nodeID)
	reproject := func(resync bool, reason string, fb uint64) (RuntimeDelta, error) {
		snap, cur, err := s.ReadNodeRuntime(targetID)
		if err != nil {
			return RuntimeDelta{NodeID: targetID, ResyncRequired: resync, ResyncReason: reason, NextCursor: fb}, err
		}
		return RuntimeDelta{NodeID: snap.NodeID, Changed: true, ResyncRequired: resync, ResyncReason: reason, NextCursor: cur, Snapshot: &snap}, nil
	}
	if s.Bus == nil {
		return reproject(true, "no_bus", 0)
	}
	if targetID == LocalNodeID && s.localOwner != nil {
		if err := s.localOwner.syncBusIfChanged(s.ctx, s.Bus); err != nil {
			return RuntimeDelta{NodeID: targetID, NextCursor: afterCursor}, err
		}
	}
	events, overflow, latest := s.Bus.After(afterCursor)
	if overflow {
		return reproject(true, "cursor_expired", latest)
	}
	relevant, resyncReason := classifyRuntimeEvents(targetID, events)
	if !relevant {
		return RuntimeDelta{NodeID: targetID, NextCursor: latest}, nil
	}
	return reproject(resyncReason != "", resyncReason, latest)
}

func classifyRuntimeEvents(targetID string, events []Event) (relevant bool, resyncReason string) {
	hasAny := func(m map[string]json.RawMessage, keys ...string) bool {
		return slices.ContainsFunc(keys, func(k string) bool { _, ok := m[k]; return ok })
	}
	for _, ev := range events {
		if ev.Type == "sync.reset" || ev.Type == "node.switched" {
			relevant, resyncReason = true, cmp.Or(resyncReason, strings.ReplaceAll(ev.Type, ".", "_"))
			continue
		}
		var fields map[string]json.RawMessage
		ok := json.Unmarshal(ev.Data, &fields) == nil
		var id string
		if ok && len(fields["node_id"]) > 0 {
			_ = json.Unmarshal(fields["node_id"], &id)
			id = strings.TrimSpace(id)
		}
		if targetID == LocalNodeID {
			if ev.Type == "node.updated" {
				if !ok || id == "" || id == LocalNodeID {
					relevant = true
				}
			} else if !slices.Contains([]string{"engine.check", "engine.updates", "run.progress", "run.resources"}, ev.Type) &&
				(strings.HasPrefix(ev.Type, "service.") || strings.HasPrefix(ev.Type, "services.") || strings.HasPrefix(ev.Type, "engine.") || strings.HasPrefix(ev.Type, "run.") || strings.HasPrefix(ev.Type, "job.")) {
				relevant = true
			}
			continue
		}
		if ev.Type == "node.updated" {
			if !ok || id == "" || (id == targetID && hasAny(fields, "online", "record")) {
				relevant, resyncReason = true, cmp.Or(resyncReason, "node_connectivity")
			} else if id == targetID && (hasAny(fields, "services", "jobs") || !hasAny(fields, "device", "assets")) {
				relevant = true
			}
		} else if strings.HasPrefix(ev.Type, "node.service.") || strings.HasPrefix(ev.Type, "node.job.") || strings.HasPrefix(ev.Type, "job.") {
			if !ok || id == "" || (id == targetID && !(ev.Type == "node.job.updated" && hasAny(fields, "progress") && !hasAny(fields, "job"))) {
				relevant = true
			}
		}
	}
	return relevant, resyncReason
}

type NodeRuntimeGuard struct {
	mu                 sync.RWMutex
	activeNode         string
	generation, cursor uint64
	hasSnapshot        bool
	current            NodeRuntimeSlice
}

func (g *NodeRuntimeGuard) Switch(nodeID string) uint64 {
	target := CanonicalNodeID(nodeID)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.activeNode != target || g.generation == 0 {
		g.activeNode, g.cursor, g.hasSnapshot, g.current = target, 0, false, NodeRuntimeSlice{}
		g.generation++
	}
	return g.generation
}

func (g *NodeRuntimeGuard) EnsureInit(nodeID string) (string, uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.generation == 0 {
		g.activeNode, g.generation = CanonicalNodeID(nodeID), 1
	}
	return g.activeNode, g.generation
}

func (g *NodeRuntimeGuard) CurrentSelection() (string, uint64) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return pickStr(g.generation == 0, LocalNodeID, g.activeNode), g.generation
}

func (g *NodeRuntimeGuard) BeginRead(nodeID string) (uint64, uint64, bool, bool) {
	target := CanonicalNodeID(nodeID)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.generation == 0 {
		g.activeNode, g.generation = target, 1
		return 1, 0, false, true
	}
	if g.activeNode != target {
		return 0, 0, false, false
	}
	return g.generation, g.cursor, g.hasSnapshot, true
}

func (g *NodeRuntimeGuard) Matches(nodeID string, gen uint64) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.generation > 0 && g.generation == gen && g.activeNode == CanonicalNodeID(nodeID)
}
func (g *NodeRuntimeGuard) Cursor() uint64 { g.mu.RLock(); defer g.mu.RUnlock(); return g.cursor }
func (g *NodeRuntimeGuard) Generation() uint64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.generation
}

func (g *NodeRuntimeGuard) CurrentFor(nodeID string) (NodeRuntimeSlice, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if !g.hasSnapshot || g.activeNode != CanonicalNodeID(nodeID) {
		return NodeRuntimeSlice{}, false
	}
	return clone(g.current), true
}

func (g *NodeRuntimeGuard) PatchLocalServices(services []EngineState, primary EngineState, cursor uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.hasSnapshot || g.activeNode != LocalNodeID {
		return false
	}
	g.current.Services, g.current.PrimaryState, g.cursor = LocalRuntimeServices(services, primary), clone(primary), max(g.cursor, cursor)
	return true
}

func (g *NodeRuntimeGuard) CommitSnapshot(nodeID string, gen uint64, snap NodeRuntimeSlice, cursor uint64) bool {
	return g.CommitDelta(nodeID, gen, RuntimeDelta{NodeID: CanonicalNodeID(snap.NodeID), Changed: true, ResyncRequired: true, NextCursor: cursor, Snapshot: &snap})
}

func (g *NodeRuntimeGuard) CommitDelta(nodeID string, gen uint64, delta RuntimeDelta) bool {
	target, deltaID := CanonicalNodeID(nodeID), CanonicalNodeID(delta.NodeID)
	if delta.Snapshot != nil {
		deltaID = CanonicalNodeID(delta.Snapshot.NodeID)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.generation == 0 || gen != g.generation || target != g.activeNode || deltaID != g.activeNode {
		return false
	}
	if delta.Snapshot != nil && (delta.Changed || delta.ResyncRequired) {
		if g.hasSnapshot && delta.NextCursor < g.cursor {
			return false
		}
		g.current, g.cursor, g.hasSnapshot = clone(*delta.Snapshot), delta.NextCursor, true
		g.current.NodeID = g.activeNode
		return true
	}
	if !delta.Changed && !delta.ResyncRequired && g.hasSnapshot {
		g.cursor = max(g.cursor, delta.NextCursor)
		return true
	}
	return false
}

func (g *NodeRuntimeGuard) Poll(api NodeReadAPI, nodeID string) (RuntimeDelta, bool, error) {
	target := CanonicalNodeID(nodeID)
	gen, cursor, hasSnap, ok := g.BeginRead(target)
	if !ok {
		return RuntimeDelta{NodeID: target}, false, nil
	}
	var delta RuntimeDelta
	var err error
	if !hasSnap {
		snap, snapCursor, rerr := api.ReadNodeRuntime(target)
		if rerr != nil {
			return RuntimeDelta{NodeID: target, ResyncRequired: true, ResyncReason: "initial_sync"}, false, rerr
		}
		delta = RuntimeDelta{NodeID: snap.NodeID, Changed: true, ResyncRequired: true, ResyncReason: "initial_sync", NextCursor: snapCursor, Snapshot: &snap}
	} else if delta, err = api.PollRuntimeDelta(target, cursor); err != nil {
		return delta, false, err
	}
	return delta, g.CommitDelta(target, gen, delta), nil
}
