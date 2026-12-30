package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/engine"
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
	LocalNodeID, NodeTransportLocal, NodeTransportMTLS, NodeTransportSSH      = "local", "local", "mtls", "ssh_reverse"
	CLIUpgradeIdle, CLIUpgradeChecking, CLIUpgradeUpgrading, CLIUpgradeFailed = "idle", "checking", "upgrading", "failed"
	nodeProbeTimeout                                                          = 5 * time.Second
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
	ModelName           string   `json:"model_name"`
	EngineName          string   `json:"engine_name"`
	Bundles             []string `json:"bundles"`
	ContextSize         int64    `json:"context_size,omitempty"`
	ReasoningMode       string   `json:"reasoning_mode,omitempty"`
	ReuseServiceID      string   `json:"reuse_service_id,omitempty"`
	InitialExclusivity  string   `json:"initial_exclusivity,omitempty"`
	ForceMemoryOverride bool     `json:"force_memory_override,omitempty"`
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
type RemoteNodeRuntime struct {
	mu     sync.RWMutex
	NodeID string
	NodeSnapshot
	assetsScanSeq, appliedAssetsSeq, deviceRefreshSeq, appliedDeviceSeq uint64
}
type NodeServiceStartRequest = StandaloneStartRequest
type NodeBenchmarkStartRequest = StartRunsRequest
type NodeManager struct {
	service                          *Service
	hub                              remote.Hub
	mu                               sync.RWMutex
	records                          map[string]NodeRecord
	runtimes                         map[string]*RemoteNodeRuntime
	localDisplayName, activeViewNode string
	unsubscribe                      func()
	done                             chan struct{}
	closed                           bool
	bg                               sync.WaitGroup
	closeOnce                        sync.Once
}

func pickStr(cond bool, a, b string) string { return pick(cond, a, b) }
func validNodeID(id string) bool            { return validRemoteCacheID(id) && id != LocalNodeID }
func validOpaqueRemotePath(v string) bool {
	return strings.TrimSpace(v) != "" && !strings.ContainsRune(v, 0)
}
func isDeviceSnapshot(raw json.RawMessage) bool {
	return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) && json.Valid(raw)
}
func newerNodeSnapshot(capAt *string, started time.Time) bool {
	t, err := time.Parse(time.RFC3339Nano, str(capAt))
	return err == nil && t.After(started)
}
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
func (rt *RemoteNodeRuntime) snap() NodeSnapshot {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return clone(rt.NodeSnapshot)
}

func sanitizeRemoteDetails(raw map[string]any) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var clean func(string, any) any
	clean = func(k string, v any) any {
		switch x := v.(type) {
		case string:
			return pickStr(k == "log_tail" || k == "output_tail" || k == "stderr_tail", summarizeLogTail(x, 8), sanitizeErrorDetail(x))
		case []string:
			var out []string
			for _, s := range x {
				if c := sanitizeErrorDetail(s); c != "" {
					out = append(out, c)
				}
			}
			return out
		case []any:
			out := make([]any, len(x))
			for i, it := range x {
				out[i] = clean("", it)
			}
			return out
		case map[string]any:
			return sanitizeRemoteDetails(x)
		}
		return v
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		if ck := sanitizeErrorDetail(k); ck != "" {
			if sv := clean(ck, v); sv != "" {
				out[ck] = sv
			}
		}
	}
	return pick(len(out) == 0, map[string]any(nil), out)
}

var remoteSentinelErrors = [...]struct {
	err      error
	code     string
	conflict bool
}{
	{remote.ErrPeerOffline, "node_offline", false}, {remote.ErrNodeOffline, "node_offline", false},
	{remote.ErrTunnelNotFound, "not_found", false}, {remote.ErrCLIOutdated, "cli_outdated", false},
	{remote.ErrPlatformUnknown, "node_platform_unknown", false}, {remote.ErrTunnelPortExhaust, "tunnel_port_exhausted", false},
	{remote.ErrPairingExpired, "request_rejected", true}, {remote.ErrPairingRejected, "request_rejected", true},
}

func nodeEventError(err error) *ApiError {
	if err == nil {
		return nil
	}
	for _, s := range remoteSentinelErrors {
		if errors.Is(err, s.err) {
			return pick(s.conflict, Conflict(s.code), Err(s.code))
		}
	}
	if errors.Is(err, remote.ErrInvalidOption) || errors.Is(err, remote.ErrInvalidNodeEndpoint) || errors.Is(err, remote.ErrInvalidWorkspace) {
		return apiErrorWithDetail("invalid_request", err.Error())
	}
	if rpc := (*remote.RPCError)(nil); errors.As(err, &rpc) && rpc != nil {
		return &ApiError{Code: cmp.Or(sanitizeErrorDetail(rpc.Code), "remote_rpc_failed"), Message: sanitizeErrorDetail(rpc.Message), Details: sanitizeRemoteDetails(rpc.Details), Limitations: []string{}}
	}
	code := pickStr(errors.Is(err, remote.ErrUnauthorized), "unauthorized", "remote_rpc_failed")
	e := Err(code)
	if d := summarizeStderr([]byte(err.Error())); d != "" && (code != "unauthorized" || strings.TrimSpace(err.Error()) != remote.ErrUnauthorized.Error()) {
		e.Details = map[string]any{"detail": d}
	}
	return e
}

func FormatNodeHardwareSummary(raw string, snapshot json.RawMessage) string {
	if t := strings.TrimSpace(raw); t != "" && !strings.HasPrefix(t, "{") {
		return t
	}
	p, _ := unjson[map[string]any]([]byte(strings.TrimSpace(raw)))
	if len(p) == 0 {
		p, _ = unjson[map[string]any](snapshot)
	}
	if hw := obj(p["hardware"]); len(hw) > 0 {
		p = hw
	}
	if len(p) == 0 {
		return ""
	}
	var parts []string
	if gpu := obj(p["gpu"]); gpu != nil {
		if devs, _ := gpu["devices"].([]any); len(devs) > 0 {
			if d := obj(devs[0]); d != nil {
				if name := cmp.Or(str(text(d["name"])), str(text(d["model"]))); name != "" {
					if mib := number(d["memory_total_mib"]); mib != nil && *mib >= 1024 {
						parts = append(parts, fmt.Sprintf("%s %.0fGB", name, math.Round(*mib/1024)))
					} else if b := number(d["memory_total_bytes"]); b != nil && *b >= float64(1<<30) {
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
		if cpu := str(text(p["cpu_model"])); cpu != "" {
			parts = append(parts, cpu)
		} else if cores := number(p["logical_cpus"]); cores != nil && *cores > 0 {
			parts = append(parts, fmt.Sprintf("%.0f CPU", *cores))
		}
	}
	if mem := number(p["memory_total_bytes"]); mem != nil && *mem >= float64(1<<30) {
		parts = append(parts, fmt.Sprintf("%.0fGB RAM", math.Round(*mem/float64(1<<30))))
	}
	return strings.Join(parts, " · ")
}

func restoreNodeRuntime(rec NodeRecord) *RemoteNodeRuntime {
	rt := &RemoteNodeRuntime{NodeID: rec.NodeID, NodeSnapshot: NodeSnapshot{
		CLIUpgrade:     CLIUpgradeState{State: CLIUpgradeIdle},
		DeviceSnapshot: DeviceResponse{Snapshot: rec.CachedDeviceSnapshot, CapturedAt: rec.CachedDeviceCapturedAt},
		AssetsSnapshot: AssetsState{Snapshot: rec.CachedAssetsSnapshot, CapturedAt: rec.CachedAssetsCapturedAt},
	}}
	if len(rec.CachedAssetsSnapshot) > 0 {
		if parsed, err := inferyard.ParseAssetScan(rec.CachedAssetsSnapshot); err == nil {
			rt.AssetsSnapshot.Parsed = &parsed
		}
	}
	return rt
}
func newNodeManager(s *Service, hub remote.Hub) (*NodeManager, error) {
	u, defaultHub := s.userSettings(), hub == nil
	hubCfg := remote.HubConfig{
		DataDir: s.ConfigDir(), TunnelPortMin: remote.DefaultTunnelMin, TunnelPortMax: remote.DefaultTunnelMax,
		CLIVersion: Version, DownloadSource: NormalizeDownloadSource(u.DownloadSource), DownloadProxy: str(u.DownloadProxy),
		TSNet: remote.TSNetConfig{Enabled: u.TSNetEnabled, ControlURL: str(u.TSNetControlURL)},
	}
	if defaultHub {
		var err error
		if hub, err = remote.NewHub(hubCfg); err != nil {
			return nil, err
		}
	}
	records, localName := map[string]NodeRecord{}, ""
	if err := s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) (e error) {
		records, localName, e = sdb.loadRemoteNodes(ctx)
		return e
	}); err != nil {
		return nil, err
	}
	m := &NodeManager{service: s, hub: hub, localDisplayName: localName, records: records, runtimes: map[string]*RemoteNodeRuntime{}, activeViewNode: LocalNodeID, done: make(chan struct{})}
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
	closed := m.closed
	if !closed {
		m.bg.Add(1)
	}
	m.mu.RUnlock()
	if !closed {
		go func() { defer m.bg.Done(); fn() }()
	}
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
	records := slices.Collect(maps.Values(m.records))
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
func (m *NodeManager) activeRecord(id string) (NodeRecord, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.records[id]
	return r, ok && !r.Revoked
}
func (m *NodeManager) runtime(id string) *RemoteNodeRuntime {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.runtimes[id]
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
func (m *NodeManager) pubNode(ev, nodeID string, kv ...any) {
	p := map[string]any{"node_id": nodeID}
	for i := 0; i+1 < len(kv); i += 2 {
		p[kv[i].(string)] = kv[i+1]
	}
	m.service.pub(ev, p)
}
func withNodes[T any](s *Service, fn func(*NodeManager) (T, *ApiError)) (T, *ApiError) {
	var zero T
	if s.nodes == nil {
		return zero, Err("not_found")
	}
	return fn(s.nodes)
}

func (s *Service) localNodeName() string {
	if s.nodes == nil {
		return LocalNodeID
	}
	s.nodes.mu.RLock()
	defer s.nodes.mu.RUnlock()
	return cmp.Or(s.nodes.localDisplayName, LocalNodeID)
}
func (s *Service) localNodeRecord() NodeRecord {
	h, _ := os.Hostname()
	return NodeRecord{NodeID: LocalNodeID, DisplayName: s.localNodeName(), Hostname: h, OS: goruntime.GOOS, Arch: goruntime.GOARCH, Platform: CurrentPlatform(), CLIVersion: str(builtinCLIProbe().Version), Transport: NodeTransportLocal, PairedAt: time.Now().UTC()}
}
func (s *Service) localNodeSnapshot() NodeSnapshot {
	tasks := s.RunTasks()
	jobs := make([]RemoteNodeJob, len(tasks))
	for i, t := range tasks {
		jobs[i] = RemoteNodeJob{Task: t}
	}
	dev, assets, env := s.Device(), s.Assets(), s.EnvironmentStatus()
	return NodeSnapshot{Record: s.localNodeRecord(), Online: true, Refreshing: dev.Refreshing || assets.AssetsRefreshing, DeviceSnapshot: dev, AssetsSnapshot: assets, Services: s.ManagedServices(), ExitNotices: s.ExitedServiceNotices(), Jobs: jobs, Tunnels: []remote.TunnelInfo{}, CLIUpgrade: CLIUpgradeState{Seq: env.Seq, State: CLIUpgradeIdle, TargetVersion: env.TargetVersion}}
}
func (s *Service) Nodes() []NodeSnapshot {
	out := []NodeSnapshot{s.localNodeSnapshot()}
	if s.nodes == nil {
		return out
	}
	m := s.nodes
	m.mu.RLock()
	for _, id := range slices.Sorted(maps.Keys(m.runtimes)) {
		if rt := m.runtimes[id]; rt != nil && !m.records[id].Revoked {
			snap := rt.snap()
			snap.Record = m.records[id]
			out = append(out, snap)
		}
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
	return withNodes(s, func(m *NodeManager) (NodeSnapshot, *ApiError) {
		if !validNodeID(nodeID) {
			return NodeSnapshot{}, Err("not_found")
		}
		m.mu.RLock()
		rt, rec := m.runtimes[nodeID], m.records[nodeID]
		m.mu.RUnlock()
		if rt == nil || rec.Revoked {
			return NodeSnapshot{}, Err("not_found")
		}
		snap := rt.snap()
		snap.Record = rec
		m.enrichNodeSnapshot(&snap)
		return snap, nil
	})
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
		if rec, ok := s.nodes.activeRecord(req.NodeID); ok {
			req.NodeName = rec.DisplayName
		}
	}
	t, err := s.nodes.hub.OpenTunnel(ctx, req)
	return t, nodeEventError(err)
}
func (s *Service) CloseNodeTunnel(id string) *ApiError {
	if s.nodes == nil || strings.TrimSpace(id) == "" {
		return Err("invalid_request")
	}
	return nodeEventError(s.nodes.hub.CloseTunnel(id))
}
func (s *Service) StartNodePairing(ctx context.Context, opts remote.PairingSessionOptions) (remote.PairingSession, *ApiError) {
	return withNodes(s, func(m *NodeManager) (remote.PairingSession, *ApiError) {
		u := s.userSettings()
		opts.DownloadSource, opts.DownloadProxy = cmp.Or(strings.TrimSpace(opts.DownloadSource), NormalizeDownloadSource(u.DownloadSource)), cmp.Or(strings.TrimSpace(opts.DownloadProxy), str(u.DownloadProxy))
		sess, err := m.hub.StartPairingSession(ctx, opts)
		return sess, nodeEventError(err)
	})
}
func (s *Service) ActiveNodePairing() (remote.PairingSession, bool) {
	if s.nodes == nil {
		return remote.PairingSession{}, false
	}
	return s.nodes.hub.ActivePairingSession()
}
func (s *Service) CancelNodePairing(code string) *ApiError {
	_, err := withNodes(s, func(m *NodeManager) (struct{}, *ApiError) {
		return struct{}{}, nodeEventError(m.hub.CancelPairingSession(code))
	})
	return err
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
	switch {
	case err != nil:
		return NodeRecord{}, nodeEventError(err)
	case !validNodeID(c.NodeID):
		return NodeRecord{}, Err("invalid_request")
	}
	m := s.nodes
	m.mu.Lock()
	rec := NodeRecord{NodeID: c.NodeID, DisplayName: cmp.Or(strings.TrimSpace(c.DisplayName), c.Hostname), Hostname: c.Hostname, OS: c.OS, Arch: c.Arch, Platform: c.Platform, CLIVersion: c.CLIVersion, HardwareSummary: FormatNodeHardwareSummary(c.HardwareSummary, c.DeviceSnapshot), Transport: NodeTransportMTLS, PairedAt: pick(c.PairedAt.IsZero(), time.Now().UTC(), c.PairedAt)}
	m.records[c.NodeID] = rec
	if m.persistLocked() != nil {
		m.mu.Unlock()
		return NodeRecord{}, Err("internal_error")
	}
	rt := m.runtimes[c.NodeID]
	if rt == nil {
		rt = &RemoteNodeRuntime{NodeID: c.NodeID, NodeSnapshot: NodeSnapshot{CLIUpgrade: CLIUpgradeState{State: CLIUpgradeIdle}}}
		m.runtimes[c.NodeID] = rt
	}
	peer, connected := m.hub.Peer(c.NodeID)
	rt.mu.Lock()
	rt.Online, rt.DeviceSnapshot.Snapshot = connected && peer != nil && peer.Connected(), append([]byte(nil), c.DeviceSnapshot...)
	rt.mu.Unlock()
	m.mu.Unlock()
	m.pubNode("node.updated", rec.NodeID, "record", rec)
	return rec, nil
}
func (s *Service) RenameNode(nodeID, displayName string) (NodeRecord, *ApiError) {
	switch displayName = strings.TrimSpace(displayName); {
	case displayName == "" || utf8.RuneCountInString(displayName) > 80:
		return NodeRecord{}, Err("invalid_request")
	case s.nodes == nil:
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
	s.nodes.pubNode("node.updated", nodeID, "record", rec)
	if nodeID != LocalNodeID {
		s.nodes.pubNode("node.tunnel.updated", nodeID)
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
		if _, pErr := m.peer(nodeID); pErr == nil {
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
	var persistErr error
	if res.Online {
		res.LatencyMS, rec.LastSeenAt, rec.CLIVersion = &latencyMS, &checkedAt, cmp.Or(ping.CLIVersion, rec.CLIVersion)
		if ping.AutostartInstalled != nil {
			rec.AutostartInstalled = ping.AutostartInstalled
		}
		m.records[nodeID] = rec
		persistErr = m.persistLocked()
	}
	res.LastSeenAt = rec.LastSeenAt
	rt.mu.Lock()
	rt.Online, rt.LastChecked, rt.LastProbeErr, rt.LatencyMS = res.Online, &checkedAt, pingErr, res.LatencyMS
	rt.mu.Unlock()
	m.mu.Unlock()
	if res.Online {
		m.syncNodeLibrary(cmp.Or[context.Context](ctx, s.ctx), nodeID)
	}
	m.pubNode("node.updated", nodeID, "online", res.Online)
	return res, pick(persistErr != nil, Err("internal_error"), (*ApiError)(nil))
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
	ctx, results := cmp.Or[context.Context](ctx, s.ctx), make([]NodeProbeResult, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			pctx, c := context.WithTimeout(ctx, nodeProbeTimeout)
			defer c()
			results[i], _ = s.ProbeNode(pctx, id)
		})
	}
	wg.Wait()
	return slices.DeleteFunc(results, func(r NodeProbeResult) bool { return r.NodeID == "" }), nil
}
func (s *Service) RemoveNodeWithOptions(nodeID string, opts NodeRemoveOptions) *ApiError {
	m := s.nodes
	switch {
	case m == nil || !validNodeID(nodeID):
		return Err("invalid_request")
	case func() bool { _, ok := m.activeRecord(nodeID); return !ok }():
		return Err("not_found")
	}
	if err := m.hub.RevokeNode(nodeID); err != nil {
		return nodeEventError(err)
	}
	m.mu.Lock()
	rec := m.records[nodeID]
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
	m.pubNode("node.updated", nodeID, "record", rec)
	m.pubNode("node.tunnel.updated", nodeID)
	return failure
}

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
				m.pubNode("node.pairing_requested", ev.NodeID, "request", ev.Pairing)
			case remote.HubEventPairingResolved:
				m.pubNode("node.pairing_resolved", ev.NodeID, "request", ev.Pairing, "reason", ev.Reason)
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
			case remote.HubEventTSNetUpdated:
				m.pubNode("node.tsnet.updated", "", "tsnet", ev.TSNet)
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
	var offlineIDs []string
	m.mu.RLock()
	for id, rt := range m.runtimes {
		if (targetNodeID == "" || id == targetNodeID) && rt != nil && connected[id].NodeID == "" && rt.snap().Online {
			offlineIDs = append(offlineIDs, id)
		}
	}
	m.mu.RUnlock()
	for _, id := range offlineIDs {
		m.peerDisconnected(id)
	}
	var wg sync.WaitGroup
	for id, info := range connected {
		wg.Go(func() {
			if rt := m.runtime(id); rt == nil || !rt.snap().Online {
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
	rec.HardwareSummary = cmp.Or(FormatNodeHardwareSummary(info.HardwareSummary, info.DeviceSnapshot), rec.HardwareSummary)
	rec.Transport, rec.LastSeenAt, rec.LastRemoteAddr, rec.AutostartInstalled, rec.NetworkHint = cmp.Or(info.Transport, NodeTransportMTLS), &nowTime, info.RemoteAddr, &info.AutostartInstalled, ""
	host, _, err := net.SplitHostPort(info.RemoteAddr)
	if err != nil {
		host = info.RemoteAddr
	}
	if info.RouteKind == remote.RouteKindTailscale {
		rec.NetworkHint = "Tailscale"
	} else if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		rec.NetworkHint = pickStr(tailscaleNodeNetwork.Contains(ip), "Tailscale", pickStr(ip.IsPrivate() || ip.IsLoopback(), "LAN", ""))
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
		rec.CachedDeviceSnapshot, rec.CachedDeviceCapturedAt, rt.DeviceSnapshot = raw, &capStr, DeviceResponse{Snapshot: raw, CapturedAt: &capStr}
	}
	rt.mu.Unlock()
	m.records[info.NodeID] = rec
	_ = m.persistLocked()
	if startSync {
		m.bg.Add(1)
	}
	m.mu.Unlock()
	m.pubNode("node.updated", info.NodeID, "record", rec)
	if startSync {
		go func() { defer m.bg.Done(); m.syncPeerRuntimeWithHandle(info.NodeID, rt) }()
	}
}
func (m *NodeManager) peerDisconnected(nodeID string) {
	if rt := m.runtime(nodeID); rt != nil {
		rt.mu.Lock()
		rt.Online, rt.Refreshing = false, false
		rt.mu.Unlock()
		m.pubNode("node.updated", nodeID, "online", false)
	}
}
func (m *NodeManager) refreshTunnels(nodeID string, tunnel *remote.TunnelInfo) {
	if nodeID == "" && tunnel != nil {
		nodeID = tunnel.NodeID
	}
	if rt := m.runtime(nodeID); rt != nil {
		filtered := slices.DeleteFunc(m.hub.Tunnels(), func(it remote.TunnelInfo) bool { return it.NodeID != nodeID })
		rt.mu.Lock()
		rt.Tunnels = filtered
		rt.mu.Unlock()
	}
	m.pubNode("node.tunnel.updated", nodeID, "tunnel", tunnel)
}

func (m *NodeManager) peer(nodeID string) (remote.NodePeer, *ApiError) {
	if !validNodeID(nodeID) {
		return nil, Err("invalid_request")
	}
	if _, ok := m.activeRecord(nodeID); !ok {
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
func callNodeDecode[T any](s *Service, ctx context.Context, nodeID, method string, params any, dec func(json.RawMessage) (T, error)) (T, *ApiError) {
	var zero T
	if s.nodes == nil {
		return zero, Err("not_found")
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, method, params, &raw); err != nil {
		return zero, err
	}
	v, err := dec(raw)
	return v, pick(err != nil, Err("remote_rpc_failed"), (*ApiError)(nil))
}
func unwrapJSONField(raw json.RawMessage, keys ...string) json.RawMessage {
	if env, ok := unjson[map[string]json.RawMessage](raw); ok {
		for _, k := range keys {
			if p := bytes.TrimSpace(env[k]); len(p) > 0 && !bytes.Equal(p, []byte("null")) {
				return p
			}
		}
	}
	return raw
}
func sanitizeRemoteErrorField(raw json.RawMessage) *ApiError {
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	if s, ok := unjson[string](raw); ok {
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
	if apiErr, ok := unjson[ApiError](raw); ok {
		apiErr.Message, apiErr.Details = sanitizeErrorDetail(apiErr.Message), sanitizeRemoteDetails(apiErr.Details)
		return &apiErr
	}
	return nil
}
func decodeRemoteList[T any](raw json.RawMessage, key string, dec func(json.RawMessage) (T, error)) ([]T, error) {
	items, ok := unjson[[]json.RawMessage](unwrapJSONField(raw, key))
	if !ok || items == nil {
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
	if len(raw) == 0 {
		return EngineState{}, nil
	}
	var w struct {
		EngineState
		Status      string          `json:"status"`
		EndpointURL string          `json:"endpoint_url"`
		EnginePath  string          `json:"engine_path"`
		ExitHint    string          `json:"exit_hint"`
		MemoryBytes *float64        `json:"memory_bytes"`
		RawError    json.RawMessage `json:"error"`
		LogTail     []string        `json:"log_tail"`
	}
	if err := json.Unmarshal(unwrapJSONField(raw, "service"), &w); err != nil {
		return EngineState{}, err
	}
	svc := w.EngineState
	svc.State, svc.Endpoint, svc.Executable, svc.Origin = cmp.Or(svc.State, w.Status), cmp.Or(svc.Endpoint, w.EndpointURL), cmp.Or(svc.Executable, strings.TrimSpace(w.EnginePath)), cmp.Or(svc.Origin, EngineOriginStandalone)
	if svc.RuntimeMemoryGB == nil && w.MemoryBytes != nil && *w.MemoryBytes > 0 {
		svc.RuntimeMemoryGB = ptr(max(math.Round((*w.MemoryBytes/(1024*1024*1024))*100)/100, 0.01))
	}
	if len(w.RawError) > 0 {
		rawErrStr, _ := unjson[string](w.RawError)
		svc.Error = normalizeRemoteServiceError(sanitizeRemoteErrorField(w.RawError), rawErrStr, w.ExitHint, w.LogTail)
	}
	return svc, nil
}
func normalizeRemoteLiveJobState(job *RemoteNodeJob) {
	if job != nil && !job.Task.Queued && job.Task.State == "starting" && job.Task.PreparationStage == "" && job.Progress != nil && (job.Progress.Done > 0 || job.Progress.CurrentCaseId != nil) {
		job.Task.State = "running"
	}
}
func decodeRemoteJob(raw json.RawMessage) (RemoteNodeJob, error) {
	var w struct {
		RunTask
		JobID          string                         `json:"job_id"`
		Status         string                         `json:"status"`
		RawError       json.RawMessage                `json:"error"`
		RemoteReportID string                         `json:"remote_report_id"`
		Result         *struct{ Completeness string } `json:"result"`
		Progress       *RunProgress                   `json:"progress"`
		Resources      []ResourceSample               `json:"resources"`
	}
	if err := json.Unmarshal(unwrapJSONField(raw, "job"), &w); err != nil {
		return RemoteNodeJob{}, err
	}
	task := w.RunTask
	task.TaskId, task.State = cmp.Or(task.TaskId, w.JobID), cmp.Or(task.State, w.Status)
	switch task.State {
	case "finished":
		task.State = "done"
	case "error", "blocked", "interrupted":
		task.State = "failed"
	}
	if len(w.RawError) > 0 {
		task.Error = sanitizeRemoteErrorField(w.RawError)
	}
	job := RemoteNodeJob{Task: task, RemoteReportID: strings.TrimSpace(w.RemoteReportID), Progress: w.Progress}
	if w.Result != nil {
		job.Completeness = w.Result.Completeness
	}
	if len(w.Resources) > 0 {
		job.Resources = appendResources(nil, w.Resources)
	}
	normalizeRemoteLiveJobState(&job)
	return job, nil
}
func decodeRemoteTasks(raw json.RawMessage) ([]RunTask, error) {
	if jobs, err := decodeRemoteList(raw, "jobs", decodeRemoteJob); err == nil {
		out := make([]RunTask, len(jobs))
		for i, j := range jobs {
			out[i] = j.Task
		}
		return out, nil
	}
	j, err := decodeRemoteJob(raw)
	return []RunTask{j.Task}, err
}
func decodeNodeDownload(raw json.RawMessage) (RemoteDownloadTask, error) {
	task, ok := unjson[RemoteDownloadTask](unwrapJSONField(raw, "download"))
	return task, pick(!ok || task.TaskID == "", errors.New("missing remote download task ID"), error(nil))
}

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
		var w struct {
			ServiceExitNotice
			Crashed       *bool `json:"crashed"`
			Status, State string
			ModelName     string          `json:"model_name"`
			EngineName    string          `json:"engine_name"`
			FinishedAt    string          `json:"finished_at"`
			ErrorText     string          `json:"error"`
			ExitHint      string          `json:"exit_hint"`
			RawTail       json.RawMessage `json:"log_tail"`
		}
		if json.Unmarshal(unwrapJSONField(ev.Payload, "notice"), &w) == nil && ((w.Crashed != nil && !*w.Crashed) || w.Status == "stopped" || w.State == "stopped") {
			if svc, err := decodeRemoteService(ev.Payload); err == nil {
				m.publishServiceUpdate(ev.NodeID, svc, "", "")
			}
			return
		}
		n := w.ServiceExitNotice
		n.Model, n.Engine, n.ExitedAt = cmp.Or(strings.TrimSpace(w.ModelName), n.Model), cmp.Or(strings.TrimSpace(w.EngineName), n.Engine), cmp.Or(n.ExitedAt, w.FinishedAt)
		rawTail := parseRemoteLogTail(w.RawTail)
		if len(n.LogTail) == 0 {
			n.LogTail = pick(len(rawTail) > 0, rawTail, []string{string(ev.Payload)})
		}
		n.Hint, n.ID = resolveRemoteExitNoticeHint(cmp.Or(n.Hint, w.ExitHint), w.ErrorText, n.ExitCode, n.LogTail), cmp.Or(n.ID, uuid())
		rt.mu.Lock()
		for i := range rt.Services {
			if rt.Services[i].ServiceID == n.ServiceID {
				n.PresetName, n.RequestedPort, rt.Services[i].State = cmp.Or(n.PresetName, rt.Services[i].PresetName), cmp.Or(n.RequestedPort, rt.Services[i].RequestedPort), "exited"
				rt.Services[i].Error = cmp.Or(normalizeRemoteServiceError(nil, w.ErrorText, n.Hint, rawTail), rt.Services[i].Error)
			}
		}
		rt.ExitNotices = append([]ServiceExitNotice{n}, rt.ExitNotices...)
		rt.mu.Unlock()
		m.pubNode("node.service.exited", ev.NodeID, "notice", n)
	case remote.EventJobUpdated:
		if job, err := decodeRemoteJob(ev.Payload); err == nil && job.Task.TaskId != "" {
			rt.mu.Lock()
			prev, repID := upsertRemoteJob(rt, job)
			rt.mu.Unlock()
			m.pubNode("node.job.updated", ev.NodeID, "job", job.Task)
			if job.Task.State == "done" && repID != "" && prev != "done" {
				m.goBackground(func() { _, _ = m.service.SyncNodeReport(m.service.ctx, ev.NodeID, repID) })
			}
		}
	case remote.EventJobProgress:
		if p, ok := unjson[struct {
			JobID     string           `json:"job_id"`
			TaskID    string           `json:"task_id"`
			RunID     string           `json:"run_id"`
			Progress  *RunProgress     `json:"progress"`
			Resources []ResourceSample `json:"resources"`
		}](ev.Payload); ok && (p.Progress != nil || len(p.Resources) > 0) {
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
			m.pubNode("node.job.updated", ev.NodeID, "job_id", jobID, "progress", p.Progress)
		}
	case remote.EventDeviceUpdated:
		if snap := unwrapJSONField(ev.Payload, "snapshot"); isDeviceSnapshot(snap) && m.cacheNodeDevice(ev.NodeID, snap, time.Now().UTC(), 0) == nil {
			m.pubNode("node.updated", ev.NodeID, "device", snap)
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
	m.pubNode("node.service.updated", nodeID, "service", svc)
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
		m.pubNode("node.job.updated", nodeID, "job", j.Task)
	}
}
func upsertRemoteJob(rt *RemoteNodeRuntime, job RemoteNodeJob) (string, string) {
	if len(job.Resources) > 0 {
		job.Resources = appendResources(nil, job.Resources)
	}
	if i := slices.IndexFunc(rt.Jobs, func(j RemoteNodeJob) bool { return j.Task.TaskId == job.Task.TaskId }); i >= 0 {
		prev := rt.Jobs[i].Task.State
		if job.Progress != nil {
			rt.Jobs[i].Progress = clone(job.Progress)
		}
		if len(job.Resources) > 0 {
			rt.Jobs[i].Resources = job.Resources
		}
		rt.Jobs[i].RemoteReportID, rt.Jobs[i].Completeness, rt.Jobs[i].Task = cmp.Or(job.RemoteReportID, rt.Jobs[i].RemoteReportID), cmp.Or(job.Completeness, rt.Jobs[i].Completeness), job.Task
		normalizeRemoteLiveJobState(&rt.Jobs[i])
		return prev, rt.Jobs[i].RemoteReportID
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
			if svcs, err := decodeRemoteList(raw, "services", decodeRemoteService); err == nil {
				rt.mu.Lock()
				online := rt.Online
				if online {
					rt.Services = svcs
				}
				rt.mu.Unlock()
				if online {
					m.pubNode("node.updated", nodeID, "services", svcs)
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
	listed, err := decodeRemoteList(raw, "jobs", decodeRemoteJob)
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
		for i := range listed {
			if prev, ok := prevByID[listed[i].Task.TaskId]; ok {
				listed[i].Progress, listed[i].RemoteReportID = cmp.Or(listed[i].Progress, prev.Progress), cmp.Or(listed[i].RemoteReportID, prev.RemoteReportID)
				if len(listed[i].Resources) == 0 {
					listed[i].Resources = prev.Resources
				}
			}
			normalizeRemoteLiveJobState(&listed[i])
			if !terminal(listed[i].Task.State) {
				activeIDs = append(activeIDs, listed[i].Task.TaskId)
			} else if listed[i].Task.State == "done" && listed[i].RemoteReportID != "" && !m.service.hasCachedRemoteReport(nodeID, listed[i].RemoteReportID) {
				reportsToSync = append(reportsToSync, listed[i].RemoteReportID)
			}
		}
		rt.Jobs = listed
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
	m.pubNode("node.updated", nodeID, "jobs", listed)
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
	rt.mu.Lock()
	if (seq > 0 && seq < rt.appliedDeviceSeq) || newerNodeSnapshot(rt.DeviceSnapshot.CapturedAt, startedAt) {
		rt.mu.Unlock()
		return nil
	}
	rt.appliedDeviceSeq = max(rt.appliedDeviceSeq, seq)
	capStr, raw := startedAt.Format(time.RFC3339Nano), append(json.RawMessage(nil), snap...)
	rec := m.records[nodeID]
	rec.CachedDeviceSnapshot, rec.CachedDeviceCapturedAt, rt.DeviceSnapshot = raw, &capStr, DeviceResponse{Snapshot: raw, CapturedAt: &capStr}
	rt.mu.Unlock()
	m.records[nodeID] = rec
	_ = m.persistLocked()
	return nil
}

func (s *Service) RefreshNodeDevice(ctx context.Context, nodeID string) (DeviceResponse, *ApiError) {
	return withNodes(s, func(m *NodeManager) (DeviceResponse, *ApiError) { return m.refreshNodeDevice(ctx, nodeID, true) })
}
func (s *Service) RefreshNodeAssets(ctx context.Context, nodeID string) (AssetsState, *ApiError) {
	return withNodes(s, func(m *NodeManager) (AssetsState, *ApiError) { return m.refreshNodeAssets(ctx, nodeID, true) })
}
func (m *NodeManager) beginNodeRefresh(nodeID string, manual bool, flag func(*RemoteNodeRuntime) *bool, seq func(*RemoteNodeRuntime) *uint64) (*RemoteNodeRuntime, uint64, *ApiError) {
	rt := m.runtime(nodeID)
	if rt == nil {
		return nil, 0, Err("not_found")
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if manual {
		if *flag(rt) {
			return nil, 0, Conflict("refresh_in_progress")
		}
		*flag(rt) = true
	}
	*seq(rt)++
	return rt, *seq(rt), nil
}
func (m *NodeManager) refreshNodeDevice(ctx context.Context, nodeID string, manual bool) (DeviceResponse, *ApiError) {
	rt, seq, err := m.beginNodeRefresh(nodeID, manual, func(r *RemoteNodeRuntime) *bool { return &r.Refreshing }, func(r *RemoteNodeRuntime) *uint64 { return &r.deviceRefreshSeq })
	if err != nil {
		return DeviceResponse{}, err
	}
	startedAt := time.Now().UTC()
	var raw json.RawMessage
	failure := m.call(ctx, nodeID, remote.MethodNodeDeviceCheck, struct{}{}, &raw)
	if failure == nil {
		if snap := unwrapJSONField(raw, "snapshot"); !isDeviceSnapshot(snap) {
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
	m.pubNode("node.updated", nodeID, "device", resp.Snapshot)
	return resp, nil
}
func (m *NodeManager) refreshNodeAssets(ctx context.Context, nodeID string, manual bool) (AssetsState, *ApiError) {
	rt, seq, err := m.beginNodeRefresh(nodeID, manual, func(r *RemoteNodeRuntime) *bool { return &r.AssetsSnapshot.AssetsRefreshing }, func(r *RemoteNodeRuntime) *uint64 { return &r.assetsScanSeq })
	if err != nil {
		return AssetsState{}, err
	}
	startedAt := time.Now().UTC()
	var raw, snap json.RawMessage
	var parsed inferyard.AssetScan
	failure := m.call(ctx, nodeID, remote.MethodNodeAssetsScan, map[string]any{"include_engine_meta": true}, &raw)
	if failure == nil {
		snap = unwrapJSONField(raw, "snapshot")
		var perr error
		if parsed, perr = inferyard.ParseAssetScan(snap); perr != nil {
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
	m.pubNode("node.updated", nodeID, "assets", resp.Snapshot)
	return resp, nil
}
func (s *Service) GetNodeModelRoots(ctx context.Context, nodeID string) (NodeModelRoots, *ApiError) {
	return withNodes(s, func(m *NodeManager) (NodeModelRoots, *ApiError) { return m.getNodeModelRoots(ctx, nodeID) })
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
		m.pubNode("node.updated", nodeID, "record", rec)
	}
	return err
}
func (s *Service) setNodeRootsCall(ctx context.Context, nodeID, dirPath, method string, params any, refreshDev bool) (NodeModelRoots, *ApiError) {
	if !validOpaqueRemotePath(dirPath) {
		return NodeModelRoots{}, Err("invalid_request")
	}
	return withNodes(s, func(m *NodeManager) (NodeModelRoots, *ApiError) {
		var roots NodeModelRoots
		if err := m.call(ctx, nodeID, method, params, &roots); err != nil {
			return NodeModelRoots{}, err
		}
		failure := m.cacheNodeModelRoots(nodeID, roots)
		if refreshDev {
			m.refreshNodeLibraryAssets(ctx, nodeID)
		} else {
			_, _ = m.refreshNodeAssets(ctx, nodeID, false)
		}
		return roots, failure
	})
}
func (s *Service) AddNodeModelRoot(ctx context.Context, id, p string) (NodeModelRoots, *ApiError) {
	return s.setNodeRootsCall(ctx, id, p, remote.MethodNodeModelRootsSet, map[string]string{"action": "add", "path": p}, false)
}
func (s *Service) RemoveNodeModelRoot(ctx context.Context, id, p string) (NodeModelRoots, *ApiError) {
	return s.setNodeRootsCall(ctx, id, p, remote.MethodNodeModelRootsSet, map[string]string{"action": "remove", "path": p}, false)
}
func (s *Service) SetNodeWorkspace(ctx context.Context, id, p string) (NodeModelRoots, *ApiError) {
	return s.setNodeRootsCall(ctx, id, p, remote.MethodNodeWorkspaceSet, map[string]string{"path": p}, true)
}
func (s *Service) DeleteNodeAsset(ctx context.Context, nodeID, targetPath, kind string) *ApiError {
	if !validOpaqueRemotePath(targetPath) {
		return Err("invalid_request")
	}
	_, err := withNodes(s, func(m *NodeManager) (struct{}, *ApiError) {
		params := map[string]string{"target": targetPath}
		if kind != "" {
			params["kind"] = kind
		}
		if err := m.call(ctx, nodeID, remote.MethodNodeAssetDelete, params, nil); err != nil {
			return struct{}{}, err
		}
		m.refreshNodeLibraryAssets(ctx, nodeID)
		m.pubNode("node.updated", nodeID)
		return struct{}{}, nil
	})
	return err
}
func (s *Service) CleanNodeWorkspace(ctx context.Context, nodeID string) (WorkspaceCleanupResult, *ApiError) {
	return withNodes(s, func(m *NodeManager) (WorkspaceCleanupResult, *ApiError) {
		var res WorkspaceCleanupResult
		return res, m.call(ctx, nodeID, remote.MethodWorkspaceClean, map[string]any{}, &res)
	})
}
func upsertNodeDownload(rt *RemoteNodeRuntime, task RemoteDownloadTask) (updated, completed bool) {
	for i, prev := range rt.Downloads {
		if prev.TaskID == task.TaskID {
			if prev.State != task.State && (terminal(prev.State) || task.State == "queued") {
				return false, false
			}
			rt.Downloads[i] = task
			return true, task.State == "done" && prev.State != "done"
		}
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
		m.pubNode("node.download.updated", nodeID, "download", task)
	}
	if completed {
		m.goBackground(func() { m.refreshNodeLibraryAssets(m.service.ctx, nodeID) })
	}
}
func (m *NodeManager) syncNodeDownloads(ctx context.Context, nodeID string) {
	rt := m.runtime(nodeID)
	var raw json.RawMessage
	if rt == nil || m.call(ctx, nodeID, remote.MethodNodeDownloadList, struct{}{}, &raw) != nil {
		return
	}
	tasks, ok := unjson[[]RemoteDownloadTask](unwrapJSONField(raw, "downloads"))
	if !ok {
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
	rt.Downloads = slices.DeleteFunc(rt.Downloads, func(ex RemoteDownloadTask) bool { return !seen[ex.TaskID] && !terminal(ex.State) })
	rt.mu.Unlock()
	m.pubNode("node.updated", nodeID)
}
func (s *Service) StartNodeDownload(ctx context.Context, nodeID string, req NodeDownloadStartRequest) (RemoteDownloadTask, *ApiError) {
	switch {
	case s.nodes == nil:
		return RemoteDownloadTask{}, Err("not_found")
	case req.Kind != "model" && req.Kind != "engine":
		return RemoteDownloadTask{}, Err("invalid_request")
	}
	if req.Kind == "engine" && (!req.Upgrade || req.BuildID != "") && (req.Family != "" || req.ReleaseID != "" || req.BuildID != "") {
		if err := s.nodes.fillNodeEngineDownload(nodeID, &req); err != nil {
			return RemoteDownloadTask{}, err
		}
	}
	settings, hfEndpoint := s.Settings().Effective, ""
	if strings.TrimSpace(req.Source) == "" && !(req.Kind == "engine" && req.InstallMode == "managed_venv") {
		req.Source = settings.DownloadSource
	}
	if req.Kind == "model" {
		if err := s.checkRemoteDownloadDiskSpace(nodeID, req); err != nil {
			return RemoteDownloadTask{}, err
		}
		hfEndpoint = s.hfEndpointOverride()
		if len(req.Companions) == 0 && strings.TrimSpace(req.SourceURL) != "" {
			if doc, _ := BundledCatalogData(); doc != nil {
				req.Companions = provisioning.ResolveCatalogCompanions(doc, req.SourceURL, hfEndpoint)
			}
		}
	}
	params := struct {
		NodeDownloadStartRequest
		ProxyOrigin string `json:"proxy_origin,omitempty"`
		HFEndpoint  string `json:"hf_endpoint,omitempty"`
	}{req, str(settings.DownloadProxy), hfEndpoint}
	task, err := callNodeDecode(s, ctx, nodeID, remote.MethodNodeDownloadStart, params, decodeNodeDownload)
	if err == nil {
		s.nodes.ingestRemoteDownload(nodeID, task)
	}
	return task, err
}
func (s *Service) CancelNodeDownload(ctx context.Context, nodeID, taskID string) (RemoteDownloadTask, *ApiError) {
	if !validRemoteCacheID(taskID) {
		return RemoteDownloadTask{}, Err("invalid_request")
	}
	task, err := callNodeDecode(s, ctx, nodeID, remote.MethodNodeDownloadCancel, map[string]string{"task_id": taskID}, decodeNodeDownload)
	if err == nil {
		s.nodes.ingestRemoteDownload(nodeID, task)
	}
	return task, err
}

func (s *Service) RecentNodeServices(nodeID string) []ServicePreset {
	s.presetsMu.Lock()
	defer s.presetsMu.Unlock()
	out := []ServicePreset{}
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		if presets, err := sdb.listServicePresets(ctx, s.presetScopeKey(), normalizePresetNodeID(nodeID)); err == nil {
			out = presets
		}
		return nil
	})
	return out
}
func (s *Service) NodeServicePresetsFor(nodeID, model, engine string) []ServicePreset {
	if model, engine = strings.TrimSpace(model), strings.TrimSpace(engine); model == "" || engine == "" {
		return nil
	}
	return slices.DeleteFunc(s.RecentNodeServices(nodeID), func(p ServicePreset) bool { return p.Model != model || p.Engine != engine })
}
func (s *Service) SaveNodeServicePreset(id string, p ServicePreset) error {
	p.NodeID = normalizePresetNodeID(id)
	return s.SaveServicePreset(p)
}
func (s *Service) SaveNodeServicePresetChecked(id string, p ServicePreset, ow bool) error {
	p.NodeID = normalizePresetNodeID(id)
	return s.SaveServicePresetChecked(p, ow)
}
func (s *Service) DeleteNodeServicePreset(id, m, e, name string) error {
	_, err := s.deleteNodeServicePresets(id, []ServicePresetKey{{m, e, name}})
	return err
}
func (s *Service) DeleteNodeServicePresets(id string, keys []ServicePresetKey) (int, error) {
	return s.deleteNodeServicePresets(id, keys)
}
func resolveRemoteServiceAssets(snap NodeSnapshot, req StandaloneStartRequest) (mp, mn, ep, en, fam, inst, rcpt string, apiErr *ApiError) {
	reg, entries, _ := projectNodeRegistry(snap)
	wm, we := strings.TrimSpace(req.Model), strings.TrimSpace(req.Engine)
	if i := slices.IndexFunc(reg.Models, func(m ModelAsset) bool { return m.Available && m.Name == wm }); i >= 0 {
		mp, mn = reg.Models[i].Path, reg.Models[i].Name
	} else if i := slices.IndexFunc(reg.Models, func(m ModelAsset) bool { return m.Path == wm }); i >= 0 {
		if !reg.Models[i].Available {
			return "", "", "", "", "", "", "", Err("model_unavailable")
		}
		mp, mn = reg.Models[i].Path, reg.Models[i].Name
	} else if !validOpaqueRemotePath(wm) {
		return "", "", "", "", "", "", "", Err("invalid_input")
	} else {
		mp, mn = wm, remotePathBase(wm)
	}
	if i := slices.IndexFunc(entries, func(e registryEntry) bool { return e.engine.Name == we || e.path == we }); i >= 0 {
		e := entries[i]
		ep, en, fam, inst = e.path, e.engine.Name, e.family, e.installation
		if r := strings.TrimSpace(e.receipt); strings.HasSuffix(strings.ToLower(r), "runtime-receipt.json") {
			rcpt = r
		}
	} else if !validOpaqueRemotePath(we) {
		return "", "", "", "", "", "", "", Err("invalid_input")
	} else {
		ep, en = we, remotePathBase(we)
	}
	return mp, mn, ep, en, fam, inst, rcpt, nil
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
	if err := cmp.Or(s.nodeSweepGuard(ctx, nodeID), validateStandaloneStartRequest(req)); err != nil {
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
	if err := s.checkRemoteServiceMemoryGate(nodeID, mn, en, req); err != nil {
		return EngineState{}, err
	}
	cleanedArgs, _ := SanitizeExtraArgs(req.ExtraArgs)
	params := remote.ServiceStartParams{
		Model: mp, ModelName: mn, Engine: ep, EngineName: en, ContextSize: req.ContextSize, LANAccess: req.LANAccess,
		EngineFamily: fam, Installation: inst, RuntimeReceipt: rcpt, Port: req.Port, GPULayers: req.GPULayers,
		Threads: req.Threads, ExtraArgs: cleanedArgs, Formal: req.Formal, ForceMemoryOverride: req.ForceMemoryOverride,
	}
	svc, err := callNodeDecode(s, ctx, nodeID, remote.MethodServiceStart, params, decodeRemoteService)
	if err != nil {
		return EngineState{}, err
	}
	svc.ServiceID, svc.ModelName, svc.EngineName = cmp.Or(svc.ServiceID, ServiceIDFor(mn, en)), cmp.Or(svc.ModelName, mn), cmp.Or(svc.EngineName, en)
	svc.PresetName, svc.State, svc.RequestedPort = strings.TrimSpace(req.PresetName), cmp.Or(svc.State, "starting"), cmp.Or(svc.RequestedPort, req.Port)
	s.nodes.publishServiceUpdate(nodeID, svc, mn, en)
	if savePreset {
		_ = s.SaveNodeServicePreset(nodeID, buildServicePreset(req, mn, en, cmp.Or(fam, svc.Family, "mlx-lm"), cleanedArgs))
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
	svc, err := callNodeDecode(s, ctx, nodeID, remote.MethodServiceStop, map[string]any{"service_id": serviceID}, decodeRemoteService)
	if err != nil {
		return EngineState{}, err
	}
	svc.ServiceID, svc.State = cmp.Or(svc.ServiceID, serviceID), cmp.Or(svc.State, "stopping")
	s.nodes.publishServiceUpdate(nodeID, svc, "", "")
	return svc, nil
}
func (s *Service) StopTargetService(ctx context.Context, nodeID, serviceID string) (EngineState, *ApiError) {
	switch {
	case !isLocalNode(nodeID):
		return s.StopNodeService(ctx, nodeID, serviceID)
	case strings.TrimSpace(serviceID) == "":
		return s.StopEngine()
	}
	return s.StopManagedService(serviceID)
}
func (s *Service) StopTargetServiceAndWait(ctx context.Context, nodeID, serviceID string) *ApiError {
	switch {
	case !isLocalNode(nodeID):
		_, err := s.StopNodeService(ctx, nodeID, serviceID)
		return err
	case strings.TrimSpace(serviceID) == "":
		return s.StopPrimaryEngineAndWait(ctx)
	}
	return s.StopManagedServiceAndWait(ctx, serviceID)
}
func (s *Service) GetNodeServiceLogs(ctx context.Context, nodeID, serviceID string, maxLines int) (string, *ApiError) {
	if s.nodes == nil || strings.TrimSpace(serviceID) == "" {
		return "", Err("invalid_request")
	}
	return callNodeDecode(s, ctx, nodeID, remote.MethodServiceLogs, map[string]any{"service_id": serviceID, "max_lines": maxLines}, func(raw json.RawMessage) (string, error) {
		if resp, ok := unjson[struct{ Logs, Log, Text string }](raw); ok {
			return cmp.Or(resp.Logs, resp.Log, resp.Text), nil
		}
		var text string
		return text, json.Unmarshal(raw, &text)
	})
}
func (s *Service) TargetServiceLogs(ctx context.Context, nodeID, serviceID string, maxLines int) (string, *ApiError) {
	if !isLocalNode(nodeID) {
		return s.GetNodeServiceLogs(ctx, nodeID, serviceID, maxLines)
	}
	lines, err := s.ServiceLogTail(serviceID, maxLines)
	return strings.Join(lines, "\n"), err
}
func (s *Service) DismissTargetExitedServiceNotice(nodeID, noticeID string) error {
	if isLocalNode(nodeID) {
		return pick(strings.TrimSpace(noticeID) != "", func() error { return s.DismissExitedServiceNoticeByID(noticeID) }, s.DismissExitedServiceNotice)()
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
	s.nodes.pubNode("node.updated", nodeID)
	return nil
}
func (s *Service) startNodeBenchmark(ctx context.Context, nodeID, action string, req any) ([]RunTask, *ApiError) {
	if err := s.nodeSweepGuard(ctx, nodeID); err != nil {
		return nil, err
	}
	rawReq, _ := json.Marshal(req)
	params, _ := unjson[map[string]any](rawReq)
	mapPut(&params, "action", any(action))
	tasks, err := callNodeDecode(s, ctx, nodeID, remote.MethodJobStart, params, decodeRemoteTasks)
	if err != nil {
		return nil, err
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
func (s *Service) StartNodeBenchmark(ctx context.Context, id string, req NodeBenchmarkStartRequest) ([]RunTask, *ApiError) {
	return s.startNodeBenchmarkConfigs(ctx, id, "start", req)
}
func (s *Service) RerunNodeBenchmark(ctx context.Context, id string, req NodeBenchmarkStartRequest) ([]RunTask, *ApiError) {
	return s.startNodeBenchmarkConfigs(ctx, id, "rerun", req)
}
func (s *Service) ResumeNodeBenchmark(ctx context.Context, id string, req ResumeRunRequest) ([]RunTask, *ApiError) {
	if s.nodes == nil || !validOpaqueRemotePath(req.FromRun) {
		return nil, Err("invalid_request")
	}
	return s.startNodeBenchmark(ctx, id, "resume", req)
}
func (s *Service) CancelNodeBenchmark(ctx context.Context, nodeID, jobID string) (RunTask, *ApiError) {
	if s.nodes == nil || strings.TrimSpace(jobID) == "" {
		return RunTask{}, Err("invalid_request")
	}
	tasks, err := callNodeDecode(s, ctx, nodeID, remote.MethodJobCancel, map[string]any{"job_id": jobID}, decodeRemoteTasks)
	if err != nil || len(tasks) != 1 {
		return RunTask{}, cmp.Or(err, Err("remote_rpc_failed"))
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
			seen[t], bundles = true, append(bundles, t)
		}
	}
	snap, err := s.Node(nodeID)
	if err != nil {
		return RunTask{}, err
	}
	mp, mn, ep, en, fam, inst, rcpt, err := resolveRemoteServiceAssets(snap, StandaloneStartRequest{Model: req.ModelName, Engine: req.EngineName, ContextSize: candidateBenchmarkDefaultContext(bundles, req.ContextSize)})
	if err != nil {
		return RunTask{}, err
	}
	if err := s.checkRemoteCandidateMemoryGate(nodeID, mn, en, req); err != nil {
		return RunTask{}, err
	}
	backend := pickStr(strings.TrimSpace(req.ReuseServiceID) == "", DetectEngineBackend(EngineBackendQuery{Family: fam, EnginePath: ep, Name: en, Platform: strings.TrimSpace(snap.Record.Platform)}), "")
	params := remote.CandidateBenchmarkParams{
		Action: "candidate_run", ModelPath: mp, ModelName: mn, EnginePath: ep, EngineName: en, Bundles: bundles,
		ContextSize: req.ContextSize, EngineFamily: fam, Backend: backend, Installation: inst, RuntimeReceipt: rcpt,
		ReasoningMode: cmp.Or(strings.TrimSpace(req.ReasoningMode), s.ReasoningMode()), ReuseServiceID: strings.TrimSpace(req.ReuseServiceID),
		InitialExclusivity: strings.TrimSpace(req.InitialExclusivity), ForceMemoryOverride: req.ForceMemoryOverride,
	}
	return s.startRemoteJob(ctx, nodeID, params)
}
func (s *Service) startRemoteJob(ctx context.Context, nodeID string, params any) (RunTask, *ApiError) {
	job, err := callNodeDecode(s, ctx, nodeID, remote.MethodJobStart, params, decodeRemoteJob)
	if err != nil || job.Task.TaskId == "" {
		return RunTask{}, cmp.Or(err, Err("remote_rpc_failed"))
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
	if i := slices.IndexFunc(rt.Jobs, func(j RemoteNodeJob) bool { return j.Task.TaskId == taskID }); i >= 0 {
		j := rt.Jobs[i]
		return clone(RunTaskDetail{Task: j.Task, Progress: j.Progress, Resources: j.Resources}), nil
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

func remotePathBase(raw string) string {
	t := strings.TrimRight(strings.TrimSpace(raw), `/\`)
	if idx := strings.LastIndexAny(t, `/\`); idx >= 0 {
		return t[idx+1:]
	}
	return t
}
func nodeRecordPlatform(rec NodeRecord) string {
	return cmp.Or(strings.TrimSpace(rec.Platform), pickStr(rec.OS != "" && rec.Arch != "", rec.OS+"/"+rec.Arch, ""))
}
func projectNodeRegistry(snap NodeSnapshot) (Registry, []registryEntry, map[string]string) {
	var roots []string
	for _, r := range append([]string{snap.Record.ModelsRoot}, snap.Record.ExtraModelsRoots...) {
		if t := strings.TrimSpace(r); t != "" {
			roots = append(roots, t)
		}
	}
	reg := Registry{Refreshing: snap.AssetsSnapshot.AssetsRefreshing || snap.Refreshing, ModelError: snap.AssetsSnapshot.AssetsError, ModelRoots: roots}
	scanned, _ := snap.AssetsSnapshot.AssetScan()
	if reg.ScanIncomplete = scanned == nil || snap.AssetsSnapshot.AssetsError != nil; scanned == nil {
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
		file, name := remotePathBase(m.Path), cmp.Or(strings.TrimSpace(m.Name), remotePathBase(m.Path))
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
		reg.Models = append(reg.Models, ModelAsset{Name: name, Format: m.Format, SizeBytes: m.SizeBytes, FileType: m.FileType, QuantFormat: m.QuantFormat, BlockCount: m.BlockCount, HeadCountKV: m.HeadCountKV, HeadDim: m.HeadDim, KVElementsPerToken: m.KVElementsPerToken, Architecture: str(m.Architecture), TokenizerPre: m.TokenizerPre, ContextLength: m.ContextLength, Available: m.Available, Reason: str(m.Reason), Security: m.Security, Path: m.Path, DeletePath: strings.TrimSpace(m.DeletePath), Deletable: del})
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
		base := pickStr(fam != "" && ver != "", fam+" · "+ver, fam)
		if base == "" {
			t, parent := strings.TrimRight(strings.TrimSpace(e.Path), `/\`), ""
			if idx := strings.LastIndexAny(t, `/\`); idx > 0 {
				parent = remotePathBase(t[:idx])
			}
			base = pickStr(parent != "" && !strings.EqualFold(parent, "engine") && !strings.EqualFold(parent, "bin"), parent, remotePathBase(e.Path))
		}
		base = cmp.Or(base, e.Path)
		seenNames[base]++
		name := pickStr(seenNames[base] > 1, fmt.Sprintf("%s #%d", base, seenNames[base]), base)
		normFam, isInst := cmp.Or(version.NormalizeCatalogFamilyID(e.Family, name, e.Path), fam), strings.EqualFold(remotePathBase(e.Path), "installation.json")
		mode := cmp.Or(strings.TrimSpace(e.InstallMode), pickStr(isInst, "managed_venv", "binary"))
		kind, managed, deletable, mlxVLM := pickStr(mode == "managed_venv" || isInst, "local_installation", "binary"), e.Managed != nil && *e.Managed, e.Deletable != nil && *e.Deletable, ""
		for k, v := range e.Packages {
			if strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "_", "-") == "mlx-vlm" {
				mlxVLM = strings.TrimSpace(v)
				break
			}
		}
		asset := EngineAsset{Name: name, Family: normFam, Kind: kind, Source: l10n.TR(pickStr(managed, "core.registry.source.managed", "core.registry.source.local_engine")), Managed: managed, InstallMode: mode, Python: strings.TrimSpace(e.Python), Version: strings.TrimSpace(e.Version), Distribution: strings.TrimSpace(e.Distribution), Backend: cmp.Or(NormalizeComputeBackend(e.Backend), DetectEngineBackend(EngineBackendQuery{Family: normFam, EnginePath: e.Path, Name: name, Distribution: strings.TrimSpace(e.Distribution), Platform: platform})), Path: e.Path, DeletePath: strings.TrimSpace(e.DeletePath), MLXVLMVersion: mlxVLM, Deletable: deletable}
		reg.Engines, entries = append(reg.Engines, asset), append(entries, registryEntry{path: e.Path, rawPath: e.Path, family: normFam, receipt: str(e.Receipt), displayName: name, engine: asset, installation: pickStr(kind == "local_installation", e.Path, "")})
		if asset.Version != "" {
			verByName[asset.Name] = asset.Version
		}
	}
	ApplyDefaultEngineFlags(reg.Engines, nil, nil)
	reg.DefaultEngine = defaultRegistryEngineName(reg.Engines)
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
	return pick(err != nil, Registry{}, ProjectNodeRegistry(snap)), err
}
func (s *Service) EngineCatalogForNode(nodeID string) ([]EngineFamilyCatalog, *ApiError) {
	platform := CurrentPlatform()
	if !isLocalNode(nodeID) {
		if s.nodes == nil || !validNodeID(nodeID) {
			return nil, Err("not_found")
		}
		rec, ok := s.nodes.activeRecord(nodeID)
		if !ok {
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
func findCatalogReleaseBuild(famID, platform string, match func(EngineRelease, EnginePlatformBuild) bool) (EngineRelease, EnginePlatformBuild, bool) {
	if fam, ok := DefaultEngineCatalog().FamilyByID(strings.TrimSpace(famID)); ok {
		for _, rel := range fam.ReleasesForPlatform(platform, false) {
			for _, b := range rel.Builds {
				if match(rel, b) {
					return rel, b, true
				}
			}
		}
	}
	return EngineRelease{}, EnginePlatformBuild{}, false
}
func (m *NodeManager) fillNodeEngineDownload(nodeID string, req *NodeDownloadStartRequest) *ApiError {
	rec, ok := m.activeRecord(nodeID)
	if !ok {
		return Err("not_found")
	}
	plat := nodeRecordPlatform(rec)
	targetPlat := cmp.Or(strings.TrimSpace(req.TargetPlatform), plat)
	if targetPlat == "" || (plat != "" && targetPlat != plat) {
		return Err("invalid_request")
	}
	rel, build, ok := findCatalogReleaseBuild(req.Family, targetPlat, func(r EngineRelease, b EnginePlatformBuild) bool {
		return r.ID == strings.TrimSpace(req.ReleaseID) && b.ID == strings.TrimSpace(req.BuildID) && (b.CanManagedVenvInstallOn(targetPlat) || b.CanDirectDownloadOn(targetPlat))
	})
	if !ok {
		return Err("invalid_request")
	}
	req.Family, req.ReleaseID, req.BuildID, req.TargetPlatform = strings.TrimSpace(req.Family), rel.ID, build.ID, targetPlat
	req.InstallMode, req.SourceURL, req.RuntimeProfile = string(build.AcquireMode), managedEngineSourceURL(rel, build), cmp.Or(build.Profile, req.RuntimeProfile)
	if strings.TrimSpace(req.OutName) == "" && req.Family == "llama-cpp" && containsAnySub(strings.ToLower(build.Variant+build.Profile), "cuda") {
		req.OutName = sanitizeNodeReleaseID(req.Family + "-" + rel.ID + "-cuda")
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
		return pick((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-', r, '-')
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
	updates := evaluateEngineUpdates(engineUpdateEvalInput{engines: entries, versionByName: verByName, remote: rem, platform: cmp.Or(nodeRecordPlatform(snap.Record), CurrentPlatform()), remoteNode: true, defaultVLLMPyMinor: "12"})
	return EngineUpdatesStatus{State: cmp.Or(snap.EngineUpdateState, EngineUpdateCheckIdle), CheckedAt: clone(snap.EngineUpdateCheckedAt), UpdatableCount: countUpdatableEngineTargets(updates), Error: clone(snap.EngineUpdateErr), Updates: updates}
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
		} else if spec, ok := engine.UpdateSpecOf(fam); ok && spec.Strategy == engine.UpdateStrategyManagedVenv && len(spec.GitHubRepos) > 0 {
			pyMinor = cmp.Or(version.ParsePythonMinor(e.engine.Python), "12")
		}
		addEngineUpstreamTarget(seen, fam, dist, platform, pyMinor)
	}
	targets, nowTime := slices.Collect(maps.Values(seen)), time.Now().UTC()
	var fetchErr *ApiError
	if s.engineUpdater != nil {
		nowTime = s.engineUpdater.opts.Now().UTC()
		if len(targets) > 0 {
			s.engineUpdater.loadCacheOnce()
			if _, firstErr, apiErr := s.engineUpdater.fetchAndMergeTargets(ctx, targets, nowTime); apiErr != nil {
				fetchErr = apiErr
			} else if firstErr != nil {
				fetchErr = apiErrTR("engine_update_check_failed", "core.engine_update.err.check_failed")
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
	s.nodes.pubNode("node.engine_updates", nodeID, "status", status)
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
	req := NodeDownloadStartRequest{Kind: "engine", Title: strings.TrimSpace(info.Family + " " + info.LatestVersion), Family: info.Family, ReleaseID: info.ReleaseID, TargetPlatform: platform, Upgrade: true, ReplacePath: pickStr(target.Deletable, target.Path, "")}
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
			if t := strings.TrimPrefix(strings.TrimSpace(info.LatestVersion), "v"); info.Family == "mlx-lm" && t != "" {
				if _, ok := version.ParseSemverVersion(t); ok {
					ver = t
				}
			}
			req.Packages = provisioning.ManagedVenvUpgradePackages(info.Family, ver)
		}
	case EngineUpdateActionDownload:
		req.InstallMode, req.Source, req.SourceURL, req.TotalBytes, req.ExpectedSHA256 = "binary", "github", info.DownloadURL, info.AssetBytes, info.ArchiveSHA256
		wantCUDA := strings.Contains(strings.ToLower(target.Distribution), "cuda")
		rel, build, matched := findCatalogReleaseBuild(info.Family, platform, func(_ EngineRelease, b EnginePlatformBuild) bool {
			return info.DownloadURL != "" && slices.ContainsFunc(b.Artifacts, func(a EngineArtifact) bool { return a.URL == info.DownloadURL })
		})
		if !matched && info.ReleaseID != "" {
			rel, build, matched = findCatalogReleaseBuild(info.Family, platform, func(r EngineRelease, b EnginePlatformBuild) bool {
				return r.ID == info.ReleaseID && wantCUDA == containsAnySub(strings.ToLower(b.Variant+b.Profile), "cuda") && (b.CanDirectDownloadOn(platform) || b.CanManagedVenvInstallOn(platform))
			})
		}
		if matched {
			req.ReleaseID, req.BuildID = rel.ID, build.ID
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
	switch {
	case err != nil:
		return NodeDownloadStartRequest{}, err
	case !strings.EqualFold(strings.TrimSpace(target.Family), "mlx-lm") || target.InstallMode != "managed_venv" || !target.Deletable:
		return NodeDownloadStartRequest{}, Conflict("engine_update_not_available")
	case engines.MLXVLMVersionSatisfied(target.MLXVLMVersion):
		return NodeDownloadStartRequest{}, apiErrTR("engine_up_to_date", "core.engine_update.err.up_to_date")
	}
	return NodeDownloadStartRequest{Kind: "engine", Title: fmt.Sprintf("mlx-lm · mlx-vlm %s", provisioning.MLXVLMVersion), Family: "mlx-lm", ReleaseID: sanitizeNodeReleaseID(cmp.Or(strings.TrimSpace(target.Version), provisioning.MLXLMVersion)), TargetPlatform: nodeRecordPlatform(snap.Record), InstallMode: "managed_venv", Upgrade: true, ReplacePath: target.Path, WheelURLs: provisioning.MLXVLMRepairWheelURLs(), Packages: provisioning.MLXVLMRepairPackages()}, nil
}

func isWindowsOSHint(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	return l == "windows" || strings.HasPrefix(l, "windows/")
}
func NodeManualInstallOnlyCommand(t string) string { return NodeManualInstallOnlyCommandForOS(t, "") }
func NodeManualInstallOnlyCommandForOS(t, osHint string) string {
	return pickStr(isWindowsOSHint(osHint), remote.ManualUpgradeCommandWindows(t, "", false), remote.ManualUpgradeCommandUnix(t, "", false))
}
func NodeManualUpgradeCommandForOS(t, dir, osHint string) string {
	return pickStr(isWindowsOSHint(osHint), remote.ManualUpgradeCommandWindows(t, dir, true), remote.ManualUpgradeCommandUnix(t, dir, true))
}
func NodeCLIOutdated(nv, hv string) bool {
	a, okA := version.ParseSemver(strings.TrimSpace(nv))
	b, okB := version.ParseSemver(strings.TrimSpace(hv))
	return okA && okB && version.CompareSemver(a, b) < 0
}
func withNodeUpgradeContext(err *ApiError, snap NodeSnapshot, target string) *ApiError {
	if err == nil {
		return nil
	}
	out := *err
	if out.Details = maps.Clone(err.Details); out.Details == nil {
		out.Details = map[string]any{}
	}
	if v := strings.TrimPrefix(strings.TrimSpace(snap.Record.CLIVersion), "v"); v != "" {
		out.Details["remote_cli_version"] = v
	}
	if osName := strings.TrimSpace(snap.Record.OS); osName != "" {
		out.Details["remote_os"] = osName
	}
	if plat := strings.TrimSpace(snap.Record.Platform); plat != "" {
		out.Details["remote_platform"] = plat
	}
	if target != "" {
		out.Details["target_version"] = target
	}
	return &out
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
	nodeOS, params := cmp.Or(strings.TrimSpace(snap.Record.OS), strings.TrimSpace(snap.Record.Platform)), map[string]string{"version": target}
	if proxy := str(s.Settings().Effective.DownloadProxy); proxy != "" {
		params["proxy_origin"] = proxy
	}
	callCtx, cancel := context.WithTimeout(ctx, nodeUpgradeCallTimeout)
	failure = s.nodes.call(callCtx, nodeID, remote.MethodNodeCLIUpgrade, params, nil)
	cancel()
	if failure != nil && failure.Code != "node_offline" {
		switch failure.Code {
		case "cancelled":
			if ctx.Err() == nil {
				return NodeRecord{}, withNodeUpgradeContext(Err("node_upgrade_timeout"), snap, target)
			}
		case "method_not_found":
			return NodeRecord{}, withNodeUpgradeContext(&ApiError{Code: "cli_upgrade_unsupported", Message: failure.Message, Limitations: []string{}, Details: map[string]any{"manual_command": NodeManualInstallOnlyCommandForOS(target, nodeOS), "state_dir_unknown": true, "reason": "legacy_agent"}}, snap, target)
		case "cli_upgrade_unsupported":
			out := *failure
			if out.Details = maps.Clone(failure.Details); out.Details == nil {
				out.Details = map[string]any{}
			}
			sd, _ := failure.Details["state_dir"].(string)
			isDef, hasDef := failure.Details["default_state_dir"].(bool)
			switch sd = strings.TrimSpace(sd); {
			case sd != "" && !(hasDef && isDef):
				out.Details["manual_command"] = NodeManualUpgradeCommandForOS(target, sd, nodeOS)
			case hasDef && isDef:
				out.Details["manual_command"] = NodeManualUpgradeCommandForOS(target, "", nodeOS)
			default:
				out.Details["manual_command"], out.Details["state_dir_unknown"] = NodeManualInstallOnlyCommandForOS(target, nodeOS), true
			}
			return NodeRecord{}, withNodeUpgradeContext(&out, snap, target)
		}
		return NodeRecord{}, withNodeUpgradeContext(failure, snap, target)
	}
	answered, confirmed := "", ""
	var confirmedPeer remote.NodePeer
	for deadline := time.Now().Add(nodeUpgradeReconnectTimeout); time.Now().Before(deadline); {
		if !sleepContext(ctx, nodeUpgradePollInterval) {
			return NodeRecord{}, Err("cancelled")
		}
		answered = ""
		var peer remote.NodePeer
		if sn, err := s.Node(nodeID); err == nil && sn.Online {
			if p, perr := s.nodes.peer(nodeID); perr == nil {
				peer = p
				pctx, pc := context.WithTimeout(ctx, nodeProbeTimeout)
				var ping struct {
					CLIVersion string `json:"cli_version"`
				}
				if p.Call(pctx, remote.MethodNodePing, struct{}{}, &ping) == nil {
					answered = strings.TrimPrefix(ping.CLIVersion, "v")
				}
				pc()
			}
		}
		if answered == target {
			rec, apiErr := s.nodes.updateRecord(nodeID, func(r *NodeRecord) { r.CLIVersion = answered })
			if apiErr == nil || apiErr.Code == "internal_error" {
				s.nodes.pubNode("node.updated", nodeID)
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
		s.nodes.pubNode("node.updated", nodeID)
	}
	return NodeRecord{}, withNodeUpgradeContext(Err(pickStr(answered != "", "node_upgrade_version_mismatch", "node_upgrade_timeout")), snap, target)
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

func CanonicalNodeID(id string) string { return cmp.Or(strings.TrimSpace(id), LocalNodeID) }
func isEffectiveServiceState(s string) bool {
	return s == "starting" || s == "running" || s == "stopping" || s == "orphaned"
}
func LocalRuntimeServices(managed []EngineState, primary EngineState) []EngineState {
	if len(managed) > 0 {
		return clone(managed)
	}
	return pick(isEffectiveServiceState(primary.State), []EngineState{clone(primary)}, ([]EngineState)(nil))
}
func RemoteRuntimeServices(services []EngineState) (out []EngineState) {
	for _, svc := range services {
		if isEffectiveServiceState(svc.State) {
			cp := clone(svc)
			cp.Origin = cmp.Or(cp.Origin, EngineOriginStandalone)
			out = append(out, cp)
		}
	}
	return out
}
func ProjectLocalRuntimeSlice(name string, managed []EngineState, primary EngineState, notices []ServiceExitNotice, tasks []RunTask) NodeRuntimeSlice {
	return NodeRuntimeSlice{NodeID: LocalNodeID, DisplayName: cmp.Or(strings.TrimSpace(name), LocalNodeID), Online: true, Services: LocalRuntimeServices(managed, primary), PrimaryState: clone(primary), ExitNotices: clone(notices), Tasks: clone(tasks)}
}
func ProjectRemoteRuntimeSlice(snap NodeSnapshot) NodeRuntimeSlice {
	id, tasks := CanonicalNodeID(snap.Record.NodeID), make([]RunTask, len(snap.Jobs))
	for i, j := range snap.Jobs {
		tasks[i] = clone(j.Task)
	}
	return NodeRuntimeSlice{NodeID: id, DisplayName: cmp.Or(strings.TrimSpace(snap.Record.DisplayName), strings.TrimSpace(snap.Record.Hostname), id), IsRemote: true, Online: snap.Online, Services: RemoteRuntimeServices(snap.Services), ExitNotices: clone(snap.ExitNotices), Tasks: tasks}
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
	if relevant, resyncReason := classifyRuntimeEvents(targetID, events); relevant {
		return reproject(resyncReason != "", resyncReason, latest)
	}
	return RuntimeDelta{NodeID: targetID, NextCursor: latest}, nil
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
		fields, ok := unjson[map[string]json.RawMessage](ev.Data)
		id, _ := unjson[string](fields["node_id"])
		id = strings.TrimSpace(id)
		if targetID == LocalNodeID {
			if (ev.Type == "node.updated" && (!ok || id == "" || id == LocalNodeID)) ||
				(!slices.Contains([]string{"engine.check", "engine.updates", "run.progress", "run.resources"}, ev.Type) &&
					(strings.HasPrefix(ev.Type, "service.") || strings.HasPrefix(ev.Type, "services.") || strings.HasPrefix(ev.Type, "engine.") || strings.HasPrefix(ev.Type, "run.") || strings.HasPrefix(ev.Type, "job."))) {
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
		} else if (strings.HasPrefix(ev.Type, "node.service.") || strings.HasPrefix(ev.Type, "node.job.") || strings.HasPrefix(ev.Type, "job.")) &&
			(!ok || id == "" || (id == targetID && !(ev.Type == "node.job.updated" && hasAny(fields, "progress") && !hasAny(fields, "job")))) {
			relevant = true
		}
	}
	return relevant, resyncReason
}

type NodeRuntimeGuard struct {
	mu                 sync.Mutex
	activeNode         string
	generation, cursor uint64
	hasSnapshot        bool
	current            NodeRuntimeSlice
}

func (g *NodeRuntimeGuard) Switch(nodeID string) uint64 {
	target := CanonicalNodeID(nodeID)
	return withMu(&g.mu, func() uint64 {
		if g.activeNode != target || g.generation == 0 {
			g.activeNode, g.cursor, g.hasSnapshot, g.current = target, 0, false, NodeRuntimeSlice{}
			g.generation++
		}
		return g.generation
	})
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
	g.mu.Lock()
	defer g.mu.Unlock()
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
	return withMu(&g.mu, func() bool { return g.generation > 0 && g.generation == gen && g.activeNode == CanonicalNodeID(nodeID) })
}
func (g *NodeRuntimeGuard) Cursor() uint64     { g.mu.Lock(); defer g.mu.Unlock(); return g.cursor }
func (g *NodeRuntimeGuard) Generation() uint64 { g.mu.Lock(); defer g.mu.Unlock(); return g.generation }
func (g *NodeRuntimeGuard) CurrentFor(nodeID string) (NodeRuntimeSlice, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.hasSnapshot || g.activeNode != CanonicalNodeID(nodeID) {
		return NodeRuntimeSlice{}, false
	}
	return clone(g.current), true
}
func (g *NodeRuntimeGuard) PatchLocalServices(services []EngineState, primary EngineState, cursor uint64) bool {
	return withMu(&g.mu, func() bool {
		if !g.hasSnapshot || g.activeNode != LocalNodeID {
			return false
		}
		g.current.Services, g.current.PrimaryState, g.cursor = LocalRuntimeServices(services, primary), clone(primary), max(g.cursor, cursor)
		return true
	})
}
func (g *NodeRuntimeGuard) CommitSnapshot(nodeID string, gen uint64, snap NodeRuntimeSlice, cursor uint64) bool {
	return g.CommitDelta(nodeID, gen, RuntimeDelta{NodeID: CanonicalNodeID(snap.NodeID), Changed: true, ResyncRequired: true, NextCursor: cursor, Snapshot: &snap})
}
func (g *NodeRuntimeGuard) CommitDelta(nodeID string, gen uint64, delta RuntimeDelta) bool {
	target, deltaID := CanonicalNodeID(nodeID), CanonicalNodeID(delta.NodeID)
	if delta.Snapshot != nil {
		deltaID = CanonicalNodeID(delta.Snapshot.NodeID)
	}
	return withMu(&g.mu, func() bool {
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
	})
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
