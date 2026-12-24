package core

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
)

type fakeNodePeer struct {
	mu        sync.Mutex
	id        string
	info      remote.NodePeerInfo
	connected bool
	handlers  map[string]func(any) (any, error)
	calls     []string
}

func (p *fakeNodePeer) NodeID() string            { return p.id }
func (p *fakeNodePeer) Info() remote.NodePeerInfo { p.mu.Lock(); defer p.mu.Unlock(); return p.info }
func (p *fakeNodePeer) Connected() bool           { p.mu.Lock(); defer p.mu.Unlock(); return p.connected }
func (p *fakeNodePeer) Close() error              { p.mu.Lock(); p.connected = false; p.mu.Unlock(); return nil }
func (p *fakeNodePeer) Call(_ context.Context, method string, params any, result any) error {
	p.mu.Lock()
	p.calls = append(p.calls, method)
	fn := p.handlers[method]
	p.mu.Unlock()
	if fn == nil {
		return &remote.RPCError{Code: "method_not_found", Message: method}
	}
	out, err := fn(params)
	if err != nil {
		return err
	}
	if result != nil && out != nil {
		raw, mErr := json.Marshal(out)
		if mErr != nil {
			return mErr
		}
		return json.Unmarshal(raw, result)
	}
	return nil
}

type fakeRemoteHub struct {
	mu      sync.Mutex
	peers   map[string]*fakeNodePeer
	tunnels map[string]remote.TunnelInfo
	subs    []chan remote.HubEvent
	revoked []string
	nextTun int
}

func newFakeRemoteHub() *fakeRemoteHub {
	return &fakeRemoteHub{peers: map[string]*fakeNodePeer{}, tunnels: map[string]remote.TunnelInfo{}}
}
func (h *fakeRemoteHub) Start(context.Context) error { return nil }
func (h *fakeRemoteHub) Close() error                { return nil }
func (h *fakeRemoteHub) Addr() string                { return "127.0.0.1:19443" }
func (h *fakeRemoteHub) HTTPJoinAddr() string        { return "http://127.0.0.1:19444" }
func (h *fakeRemoteHub) CASha256() string            { return "deadbeef" }
func (h *fakeRemoteHub) ActivePairingSession() (remote.PairingSession, bool) {
	return remote.PairingSession{}, false
}
func (h *fakeRemoteHub) CancelPairingSession(string) error               { return nil }
func (h *fakeRemoteHub) PendingPairingRequests() []remote.PairingRequest { return nil }
func (h *fakeRemoteHub) StartPairingSession(_ context.Context, _ remote.PairingSessionOptions) (remote.PairingSession, error) {
	return remote.PairingSession{Code: "123456", ExpiresAt: time.Now().Add(time.Minute)}, nil
}
func (h *fakeRemoteHub) DecidePairing(d remote.PairingDecision) (remote.PairedNodeCredentials, error) {
	if d.Option != remote.PairingApprove {
		return remote.PairedNodeCredentials{}, nil
	}
	return remote.PairedNodeCredentials{NodeID: "node-1", DisplayName: d.DisplayName, Hostname: "gpu-box", OS: "linux", Arch: "amd64"}, nil
}
func (h *fakeRemoteHub) Peers() []remote.NodePeer {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]remote.NodePeer, 0, len(h.peers))
	for _, p := range h.peers {
		out = append(out, p)
	}
	return out
}
func (h *fakeRemoteHub) Peer(id string) (remote.NodePeer, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, ok := h.peers[id]
	return p, ok
}
func (h *fakeRemoteHub) RevokeNode(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.revoked = append(h.revoked, id)
	delete(h.peers, id)
	return nil
}
func (h *fakeRemoteHub) OpenTunnel(_ context.Context, req remote.OpenTunnelRequest) (remote.TunnelInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextTun++
	ti := remote.TunnelInfo{TunnelID: "tun-1", NodeID: req.NodeID, RemotePort: req.RemotePort, LocalPort: 41001, LocalURL: "http://127.0.0.1:41001"}
	h.tunnels[ti.TunnelID] = ti
	return ti, nil
}
func (h *fakeRemoteHub) CloseTunnel(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.tunnels[id]; !ok {
		return errors.New("not found")
	}
	delete(h.tunnels, id)
	return nil
}
func (h *fakeRemoteHub) Tunnels() []remote.TunnelInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]remote.TunnelInfo, 0, len(h.tunnels))
	for _, t := range h.tunnels {
		out = append(out, t)
	}
	return out
}
func (h *fakeRemoteHub) SubscribeEvents() (<-chan remote.HubEvent, func()) {
	h.mu.Lock()
	ch := make(chan remote.HubEvent, 32)
	h.subs = append(h.subs, ch)
	h.mu.Unlock()
	return ch, func() {}
}
func (h *fakeRemoteHub) emit(ev remote.HubEvent) {
	h.mu.Lock()
	subs := append([]chan remote.HubEvent(nil), h.subs...)
	h.mu.Unlock()
	for _, ch := range subs {
		ch <- ev
	}
}

func TestNodeLifecyclePairingProbeTunnelRegistryUpgradeAndGuard(t *testing.T) {
	ws := initTestWorkspace(t)
	hub := newFakeRemoteHub()
	var peer *fakeNodePeer
	peer = &fakeNodePeer{
		id: "node-1", connected: true,
		info: remote.NodePeerInfo{
			NodeID: "node-1", Hostname: "gpu-box", OS: "linux", Arch: "amd64", Platform: "linux/amd64", CLIVersion: "0.0.50",
		},
		handlers: map[string]func(any) (any, error){
			remote.MethodNodePing: func(any) (any, error) {
				return map[string]any{"node_id": "node-1", "os": "linux", "arch": "amd64", "cli_version": peer.Info().CLIVersion}, nil
			},
			remote.MethodNodeDeviceCheck: func(any) (any, error) {
				return map[string]any{"hardware": map[string]any{"memory_total_bytes": int64(64 << 30)}}, nil
			},
			remote.MethodNodeAssetsScan: func(any) (any, error) {
				return inferyard.AssetScan{
					Definition: inferyard.AssetScanDefinition,
					Roots:      []inferyard.ScannedRoot{{Path: "/models", Kind: "models", DiskUsageBytes: 1024}},
					Models:     []inferyard.ScannedModel{{Path: "/models/qwen.gguf", Name: "qwen.gguf", Format: "gguf", SizeBytes: ptr(int64(1024)), Available: true}},
					Engines:    []inferyard.ScannedEngine{{Path: "/engines/llama/llama-server", Family: "llama-cpp", Version: "b9000"}},
				}, nil
			},
			remote.MethodServiceList:      func(any) (any, error) { return map[string]any{"services": []any{}}, nil },
			remote.MethodJobList:          func(any) (any, error) { return map[string]any{"jobs": []any{}}, nil },
			remote.MethodNodeDownloadList: func(any) (any, error) { return map[string]any{"downloads": []any{}}, nil },
			remote.MethodNodeCLIUpgrade:   func(any) (any, error) { return map[string]any{"upgraded": true, "version": Version}, nil },
		},
	}
	hub.peers["node-1"] = peer

	s := newTestService(t, ws, func(o *Options) { o.RemoteHub = hub })
	rec, apiErr := s.DecideNodePairing(remote.PairingDecision{RequestID: "req-1", Option: remote.PairingApprove, DisplayName: "GPU Box"})
	if apiErr != nil || rec.NodeID != "node-1" {
		t.Fatalf("DecideNodePairing: %+v err=%+v", rec, apiErr)
	}
	if renamed, apiErr := s.RenameNode("node-1", "Lab GPU"); apiErr != nil || renamed.DisplayName != "Lab GPU" {
		t.Fatalf("RenameNode: %+v err=%+v", renamed, apiErr)
	}

	probe, apiErr := s.ProbeNode(t.Context(), "node-1")
	if apiErr != nil || !probe.Online {
		t.Fatalf("ProbeNode: %+v err=%+v", probe, apiErr)
	}

	// Peer connect triggers device/assets refresh; ProjectNodeRegistry maps remote models & engines.
	infoCopy := peer.info
	hub.emit(remote.HubEvent{Type: remote.HubEventPeerConnected, NodeID: "node-1", Peer: &infoCopy})
	pollUntilCond(t, 5*time.Second, func() bool {
		snap, err := s.Node("node-1")
		return err == nil && len(snap.AssetsSnapshot.Snapshot) > 0 && len(snap.DeviceSnapshot.Snapshot) > 0
	})
	reg, apiErr := s.NodeRegistry("node-1")
	if apiErr != nil || len(reg.Models) != 1 || len(reg.Engines) != 1 {
		t.Fatalf("NodeRegistry mismatch: %+v err=%+v", reg, apiErr)
	}

	// Tunnel open & close.
	tun, apiErr := s.OpenNodeTunnel(t.Context(), remote.OpenTunnelRequest{NodeID: "node-1", RemotePort: 8080})
	if apiErr != nil || tun.TunnelID == "" {
		t.Fatalf("OpenNodeTunnel: %+v err=%+v", tun, apiErr)
	}
	if apiErr := s.CloseNodeTunnel(tun.TunnelID); apiErr != nil {
		t.Fatalf("CloseNodeTunnel: %+v", apiErr)
	}

	// Single-hop UpgradeNode invokes node.cli_upgrade, waits for reconnect, and handles cli_upgrade_unsupported cleanly.
	origVer := Version
	Version = "0.0.99"
	t.Cleanup(func() { Version = origVer })
	peer.mu.Lock()
	peer.handlers[remote.MethodNodeCLIUpgrade] = func(any) (any, error) {
		go func() {
			time.Sleep(20 * time.Millisecond)
			peer.mu.Lock()
			peer.info.CLIVersion = "0.0.99"
			updated := peer.info
			peer.mu.Unlock()
			hub.emit(remote.HubEvent{Type: remote.HubEventPeerConnected, NodeID: "node-1", Peer: &updated})
		}()
		return map[string]any{"upgraded": true}, nil
	}
	peer.mu.Unlock()
	if upRec, apiErr := s.UpgradeNode(t.Context(), "node-1"); apiErr != nil || upRec.CLIVersion != "0.0.99" {
		t.Fatalf("UpgradeNode: %+v err=%+v", upRec, apiErr)
	}
	Version = "0.0.100"
	peer.mu.Lock()
	peer.handlers[remote.MethodNodeCLIUpgrade] = func(any) (any, error) {
		return nil, &remote.RPCError{Code: "cli_upgrade_unsupported", Message: "manual upgrade required"}
	}
	peer.mu.Unlock()
	if _, apiErr := s.UpgradeNode(t.Context(), "node-1"); apiErr == nil || apiErr.Code != "cli_upgrade_unsupported" ||
		apiErr.Details["remote_cli_version"] != "0.0.99" || apiErr.Details["target_version"] != "0.0.100" {
		t.Fatalf("expected cli_upgrade_unsupported with remote version context, got %+v", apiErr)
	}
	peer.mu.Lock()
	peer.handlers[remote.MethodNodeCLIUpgrade] = func(any) (any, error) {
		return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: "primary mirror: timeout; fallback: dial error"}
	}
	peer.mu.Unlock()
	if _, apiErr := s.UpgradeNode(t.Context(), "node-1"); apiErr == nil || apiErr.Code != "cli_upgrade_failed" ||
		apiErr.Details["remote_cli_version"] != "0.0.99" || apiErr.Details["target_version"] != "0.0.100" {
		t.Fatalf("expected cli_upgrade_failed with remote version context, got %+v", apiErr)
	}

	// NodeRuntimeGuard generation & monotonic cursor invariants.
	var guard NodeRuntimeGuard
	gen1 := guard.Switch(LocalNodeID)
	if !guard.CommitSnapshot(LocalNodeID, gen1, NodeRuntimeSlice{NodeID: LocalNodeID}, 5) || guard.Cursor() != 5 {
		t.Fatalf("expected local snapshot committed at cursor 5")
	}
	gen2 := guard.Switch("node-1")
	if guard.CommitSnapshot(LocalNodeID, gen1, NodeRuntimeSlice{NodeID: LocalNodeID}, 9) {
		t.Fatal("stale generation commit must be rejected")
	}
	if !guard.CommitSnapshot("node-1", gen2, NodeRuntimeSlice{NodeID: "node-1"}, 2) || guard.Generation() != gen2 {
		t.Fatal("current generation commit must succeed")
	}

	// Revoke & remove node cleanly.
	if apiErr := s.RemoveNodeWithOptions("node-1", NodeRemoveOptions{}); apiErr != nil {
		t.Fatalf("RemoveNodeWithOptions: %+v", apiErr)
	}
	if _, apiErr := s.Node("node-1"); apiErr == nil || len(s.Nodes()) != 1 || s.Nodes()[0].Record.NodeID != LocalNodeID {
		t.Fatalf("expected only local node remaining after removal, got %d nodes", len(s.Nodes()))
	}
}

func TestFillNodeEngineDownloadAllCatalogBuilds(t *testing.T) {
	cat := DefaultEngineCatalog()
	checked := 0
	for _, fam := range cat.Families() {
		for _, rel := range fam.Releases {
			for _, b := range rel.Builds {
				plat := b.Platform
				if plat == "" || (!b.CanManagedVenvInstallOn(plat) && !b.CanDirectDownloadOn(plat)) {
					continue
				}
				nm := &NodeManager{records: map[string]NodeRecord{"n1": {NodeID: "n1", Platform: plat}}}
				req := NodeDownloadStartRequest{Kind: "engine", Family: fam.ID, ReleaseID: rel.ID, BuildID: b.ID}
				if err := nm.fillNodeEngineDownload("n1", &req); err != nil {
					t.Fatalf("fillNodeEngineDownload(%s/%s/%s on %s): %+v", fam.ID, rel.ID, b.ID, plat, err)
				}
				if b.ManagedSpec == nil && req.SourceURL == "" {
					t.Fatalf("empty SourceURL for direct build %s/%s/%s on %s", fam.ID, rel.ID, b.ID, plat)
				}
				checked++
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one catalog build checked")
	}
}
