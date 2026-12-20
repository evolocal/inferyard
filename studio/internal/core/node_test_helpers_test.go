package core

import (
	"context"
	"encoding/json"
	"inferyard/studio/internal/remote"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockPeerCall struct {
	Method string
	Params json.RawMessage
}

type mockNodePeer struct {
	mu         sync.Mutex
	info       remote.NodePeerInfo
	connected  bool
	calls      []mockPeerCall
	responses  map[string]any
	errors     map[string]error
	beforeCall func(context.Context, string) error
	closeCount int
}

func newMockNodePeer(nodeID, platform string) *mockNodePeer {
	osName, arch, _ := strings.Cut(platform, "/")
	return &mockNodePeer{
		info: remote.NodePeerInfo{
			NodeID: nodeID, Hostname: nodeID + "-host", OS: osName, Arch: arch,
			Platform: platform, CLIVersion: "1.2.3", HardwareSummary: "test GPU",
			Transport: NodeTransportMTLS, ConnectedAt: time.Now().UTC(),
		},
		connected: true, responses: map[string]any{}, errors: map[string]error{},
	}
}

func (p *mockNodePeer) NodeID() string            { return p.info.NodeID }
func (p *mockNodePeer) Info() remote.NodePeerInfo { return p.info }
func (p *mockNodePeer) Connected() bool           { p.mu.Lock(); defer p.mu.Unlock(); return p.connected }
func (p *mockNodePeer) Call(ctx context.Context, method string, params, result any) error {
	if p.beforeCall != nil {
		if err := p.beforeCall(ctx, method); err != nil {
			return err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	rawParams, _ := json.Marshal(params)
	p.calls = append(p.calls, mockPeerCall{Method: method, Params: rawParams})
	if err := p.errors[method]; err != nil {
		return err
	}
	if result == nil {
		return nil
	}
	response, ok := p.responses[method]
	if !ok {
		response = map[string]any{}
	}
	raw, err := json.Marshal(response)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, result)
}
func (p *mockNodePeer) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closeCount++
	p.connected = false
	return nil
}
func (p *mockNodePeer) setConnected(connected bool) {
	p.mu.Lock()
	p.connected = connected
	p.mu.Unlock()
}
func (p *mockNodePeer) setResponse(method string, value any) {
	p.mu.Lock()
	p.responses[method] = value
	p.mu.Unlock()
}
func (p *mockNodePeer) methodCalls(method string) []mockPeerCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []mockPeerCall
	for _, call := range p.calls {
		if call.Method == method {
			out = append(out, call)
		}
	}
	return out
}

type mockRemoteHub struct {
	mu             sync.Mutex
	peers          map[string]*mockNodePeer
	events         chan remote.HubEvent
	closeCount     int
	paired         remote.PairedNodeCredentials
	tunnels        []remote.TunnelInfo
	pairingOptions remote.PairingSessionOptions
}

func newMockRemoteHub() *mockRemoteHub {
	return &mockRemoteHub{peers: map[string]*mockNodePeer{}, events: make(chan remote.HubEvent, 32)}
}
func (h *mockRemoteHub) Start(context.Context) error { return nil }
func (h *mockRemoteHub) Close() error                { h.mu.Lock(); h.closeCount++; h.mu.Unlock(); return nil }
func (h *mockRemoteHub) Addr() string                { return "127.0.0.1:1" }
func (h *mockRemoteHub) HTTPJoinAddr() string        { return "127.0.0.1:2" }
func (h *mockRemoteHub) CASha256() string            { return "ca" }
func (h *mockRemoteHub) StartPairingSession(_ context.Context, opts remote.PairingSessionOptions) (remote.PairingSession, error) {
	h.pairingOptions = opts
	return remote.PairingSession{Code: "123456"}, nil
}
func (h *mockRemoteHub) ActivePairingSession() (remote.PairingSession, bool) {
	return remote.PairingSession{Code: "123456"}, true
}
func (h *mockRemoteHub) CancelPairingSession(string) error               { return nil }
func (h *mockRemoteHub) PendingPairingRequests() []remote.PairingRequest { return nil }
func (h *mockRemoteHub) DecidePairing(remote.PairingDecision) (remote.PairedNodeCredentials, error) {
	return h.paired, nil
}
func (h *mockRemoteHub) Peers() []remote.NodePeer {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]remote.NodePeer, 0, len(h.peers))
	for _, peer := range h.peers {
		out = append(out, peer)
	}
	return out
}
func (h *mockRemoteHub) Peer(nodeID string) (remote.NodePeer, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	peer, ok := h.peers[nodeID]
	if !ok {
		return nil, false
	}
	return peer, true
}
func (h *mockRemoteHub) RevokeNode(nodeID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if peer := h.peers[nodeID]; peer != nil {
		_ = peer.Close()
	}
	delete(h.peers, nodeID)
	h.tunnels = slices.DeleteFunc(h.tunnels, func(t remote.TunnelInfo) bool { return t.NodeID == nodeID })
	return nil
}
func (h *mockRemoteHub) OpenTunnel(_ context.Context, req remote.OpenTunnelRequest) (remote.TunnelInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	tunnel := remote.TunnelInfo{
		TunnelID: "tunnel-" + req.NodeID, NodeID: req.NodeID, NodeName: req.NodeName, ServiceID: req.ServiceID, LocalPort: 18001,
	}
	h.tunnels = append(h.tunnels, tunnel)
	return tunnel, nil
}
func (h *mockRemoteHub) CloseTunnel(tunnelID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tunnels = slices.DeleteFunc(h.tunnels, func(t remote.TunnelInfo) bool { return t.TunnelID == tunnelID })
	return nil
}
func (h *mockRemoteHub) Tunnels() []remote.TunnelInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]remote.TunnelInfo(nil), h.tunnels...)
}
func (h *mockRemoteHub) SubscribeEvents() (<-chan remote.HubEvent, func()) {
	return h.events, func() {}
}

func nodeRPCParams[T any](t *testing.T, peer *mockNodePeer, method string) T {
	t.Helper()
	calls := peer.methodCalls(method)
	if len(calls) == 0 {
		t.Fatalf("missing %s RPC", method)
	}
	var params T
	must(t, json.Unmarshal(calls[len(calls)-1].Params, &params))
	return params
}

func waitForRemoteNodeState(t *testing.T, svc *Service, nodeID string, ready func(NodeSnapshot) bool) NodeSnapshot {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, err := svc.Node(nodeID); err == nil && ready(snap) {
			return snap
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap, _ := svc.Node(nodeID)
	t.Fatalf("remote state was not synchronized: %+v", snap)
	return NodeSnapshot{}
}

func newNodeTestService(t *testing.T, hub *mockRemoteHub) (*Service, string) {
	t.Helper()
	root := t.TempDir()
	svc, err := New(context.Background(), Options{
		SettingsPath:  filepath.Join(root, "config", "settings.json"),
		HostStatePath: filepath.Join(root, "config", "host.json"),
		RemoteHub:     hub,
	})
	must(t, err)
	workspace := filepath.Join(root, "workspace")
	mustMkdir(t, workspace)
	svc.mu.Lock()
	svc.settings.WorkspaceRoot = &workspace
	svc.mu.Unlock()
	t.Cleanup(func() { _ = svc.Shutdown(context.Background()) })
	for _, p := range hub.Peers() {
		peer := p.(*mockNodePeer)
		waitForRemoteNodeState(t, svc, peer.NodeID(), func(NodeSnapshot) bool {
			for _, method := range []string{
				remote.MethodNodeDeviceCheck, remote.MethodNodeAssetsScan, remote.MethodNodeModelRootsGet, remote.MethodNodeDownloadList,
			} {
				if len(peer.methodCalls(method)) == 0 {
					return false
				}
			}
			return true
		})
	}
	return svc, workspace
}
