package remotenode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

type tsnetTestMesh struct {
	mu           sync.Mutex
	hubLn        net.Listener
	hubListenErr error
	dialCount    atomic.Int32
}

type meshBackend struct {
	mesh     *tsnetTestMesh
	isHub    bool
	mu       sync.Mutex
	onUpdate func(remote.TSNetStatus)
	closed   bool
}

func (b *meshBackend) Start(_ context.Context, onUpdate func(remote.TSNetStatus)) error {
	b.mu.Lock()
	b.onUpdate = onUpdate
	b.mu.Unlock()
	return nil
}

func (b *meshBackend) emit(st remote.TSNetStatus) {
	b.mu.Lock()
	cb := b.onUpdate
	b.mu.Unlock()
	if cb != nil {
		cb(st)
	}
}

func (b *meshBackend) Listen(network, _ string) (net.Listener, error) {
	b.mesh.mu.Lock()
	defer b.mesh.mu.Unlock()
	if b.mesh.hubListenErr != nil {
		return nil, b.mesh.hubListenErr
	}
	ln, err := net.Listen(network, "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	b.mesh.hubLn = ln
	return ln, nil
}

func (b *meshBackend) Dial(ctx context.Context, network, _ string) (net.Conn, error) {
	b.mesh.dialCount.Add(1)
	b.mesh.mu.Lock()
	ln := b.mesh.hubLn
	b.mesh.mu.Unlock()
	if ln == nil {
		return nil, errors.New("tsnet hub listener unavailable")
	}
	var d net.Dialer
	return d.DialContext(ctx, network, ln.Addr().String())
}

func (b *meshBackend) Logout(context.Context) error { return b.Close() }

func (b *meshBackend) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	if b.isHub {
		b.mesh.mu.Lock()
		ln := b.mesh.hubLn
		b.mesh.hubLn = nil
		b.mesh.mu.Unlock()
		if ln != nil {
			return ln.Close()
		}
	}
	return nil
}

func startTSNetTestHub(t *testing.T, mesh *tsnetTestMesh) (remote.Hub, *meshBackend) {
	t.Helper()
	var hubBackend *meshBackend
	h, err := remote.NewHub(remote.HubConfig{
		DataDir:        t.TempDir(),
		ListenAddr:     "127.0.0.1:0",
		HTTPJoinAddr:   "127.0.0.1:0",
		CandidateHosts: []string{"127.0.0.1"},
		TSNetFactory: func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) {
			hubBackend = &meshBackend{mesh: mesh, isHub: true}
			return hubBackend, nil
		},
	})
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	if err := h.Start(context.Background()); err != nil {
		t.Fatalf("Hub.Start: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctrl := h.(remote.HubTSNetController)
	if err := ctrl.ConfigureTSNet(remote.TSNetConfig{Enabled: true}); err != nil {
		t.Fatalf("ConfigureTSNet: %v", err)
	}
	hubBackend.emit(remote.TSNetStatus{
		Enabled: true,
		State:   remote.TSNetStateConnected,
		IPv4:    "100.64.10.1",
		DNSName: "hub.tail.ts.net",
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := ctrl.TSNetStatus(); st.State == remote.TSNetStateConnected && st.ListenAddr != "" {
			return h, hubBackend
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("hub tsnet did not reach connected state: %+v", ctrl.TSNetStatus())
	return nil, nil
}

func TestPureTSNetJoinVerifyAgentRPCTunnelAndRevocation(t *testing.T) {
	mesh := &tsnetTestMesh{}
	hub, _ := startTSNetTestHub(t, mesh)

	sess, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	if len(sess.TSNetAddrs) == 0 {
		t.Fatalf("expected non-empty TSNetAddrs on pairing session")
	}

	var gotSourceHint atomic.Value
	go func() {
		for range 120 {
			if reqs := hub.PendingPairingRequests(); len(reqs) > 0 {
				gotSourceHint.Store(reqs[0].SourceHint)
				_, _ = hub.DecidePairing(remote.PairingDecision{
					RequestID:   reqs[0].RequestID,
					Option:      remote.PairingApprove,
					DisplayName: "Cloud-GPU-TSNet",
				})
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()

	var gotAuthURL atomic.Value
	nodeFactory := func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) {
		b := &meshBackend{mesh: mesh}
		go func() {
			for range 100 {
				b.mu.Lock()
				ready := b.onUpdate != nil
				b.mu.Unlock()
				if ready {
					b.emit(remote.TSNetStatus{Enabled: true, State: remote.TSNetStateNeedsLogin, AuthURL: "https://login.tailscale.com/a/node-join"})
					time.Sleep(15 * time.Millisecond)
					b.emit(remote.TSNetStatus{Enabled: true, State: remote.TSNetStateConnected, IPv4: "100.64.10.2"})
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		return b, nil
	}

	stateDir := t.TempDir()
	res, err := Join(context.Background(), JoinOptions{
		Code:         sess.Code,
		Hubs:         sess.TSNetAddrs,
		CASha256:     hub.CASha256(),
		StateDir:     stateDir,
		NoAutostart:  true,
		UseTSNet:     true,
		TSNetFactory: nodeFactory,
		OnTSNetAuthURL: func(u string) {
			gotAuthURL.Store(u)
		},
	})
	if err != nil {
		t.Fatalf("pure-tsnet Join failed (must pass VerifyOnly over tsnet without deleting creds): %v", err)
	}
	if gotAuthURL.Load() != "https://login.tailscale.com/a/node-join" {
		t.Fatalf("OnTSNetAuthURL = %v, want login URL", gotAuthURL.Load())
	}
	if gotSourceHint.Load() != "Tailscale" {
		t.Fatalf("PairingRequest.SourceHint = %v, want Tailscale", gotSourceHint.Load())
	}

	// Verify persisted credentials exist and carry HubSNI + TSNet config.
	creds, err := LoadCredentials(stateDir)
	if err != nil {
		t.Fatalf("LoadCredentials after pure-tsnet Join: %v", err)
	}
	if creds.Config.NodeID != res.NodeID || creds.Config.HubSNI != remote.HubSNI(hub.CASha256()) {
		t.Fatalf("unexpected credentials config: %+v", creds.Config)
	}
	if creds.Config.TSNet == nil || !creds.Config.TSNet.Enabled || len(creds.Config.TSNet.HubAddrs) == 0 {
		t.Fatalf("missing persisted tsnet config: %+v", creds.Config.TSNet)
	}

	// Start a local HTTP service on the node to verify Tunnel v1 over tsnet.
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello-over-tsnet-tunnel")
	}))
	t.Cleanup(backendSrv.Close)
	parsedBackend, _ := url.Parse(backendSrv.URL)
	backendPort, _ := strconv.Atoi(parsedBackend.Port())

	// Simulate unreachable direct LAN address (closed loopback port) so Agent MUST fall back to tsnet.
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate dead port: %v", err)
	}
	deadAddr := deadLn.Addr().String()
	_ = deadLn.Close()
	creds.Config.HubAddrs = []string{deadAddr}
	creds.Config.AllowedTunnelPorts = []int{backendPort}
	if err := writeAtomicPrivateJSON(filepath.Join(stateDir, configFileName), creds.Config); err != nil {
		t.Fatalf("rewrite agent_config.json: %v", err)
	}

	mesh.dialCount.Store(0)
	agent, err := NewAgent(AgentOptions{
		StateDir:     stateDir,
		CLIVersion:   "0.99.0-test",
		TSNetFactory: nodeFactory,
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	agentCtx, cancelAgent := context.WithCancel(context.Background())
	agentDone := make(chan error, 1)
	go func() { agentDone <- agent.Run(agentCtx) }()
	t.Cleanup(func() {
		cancelAgent()
		_ = agent.Close()
		<-agentDone
	})

	// Wait for peer to connect over tsnet.
	var peer remote.NodePeer
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if p, ok := hub.Peer(res.NodeID); ok && p.Connected() {
			peer = p
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if peer == nil {
		t.Fatalf("agent did not connect over tsnet fallback")
	}
	if peer.Info().RouteKind != remote.RouteKindTailscale {
		t.Fatalf("peer RouteKind = %q, want %q", peer.Info().RouteKind, remote.RouteKindTailscale)
	}
	if mesh.dialCount.Load() == 0 {
		t.Fatalf("expected tsnet dial count > 0")
	}

	// Verify Control v2 RPC works over tsnet.
	var pingRes map[string]any
	if err := peer.Call(context.Background(), "node.ping", map[string]any{}, &pingRes); err != nil {
		t.Fatalf("node.ping over tsnet: %v", err)
	}

	// Open Tunnel v1 over the active tsnet transport to the node's local HTTP server.
	tun, err := hub.OpenTunnel(context.Background(), remote.OpenTunnelRequest{
		NodeID:     res.NodeID,
		ServiceID:  "svc-tsnet",
		RemotePort: backendPort,
	})
	if err != nil {
		t.Fatalf("OpenTunnel over tsnet: %v", err)
	}
	httpClient := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpClient.Get(strings.TrimSuffix(tun.LocalURL, "/v1") + "/")
	if err != nil {
		t.Fatalf("HTTP GET via tsnet tunnel (%s): %v", tun.LocalURL, err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "hello-over-tsnet-tunnel" {
		t.Fatalf("tunnel body = %q, want %q", string(body), "hello-over-tsnet-tunnel")
	}

	// Revoke node on Hub -> peer must disconnect and not reconnect.
	if err := hub.RevokeNode(res.NodeID); err != nil {
		t.Fatalf("RevokeNode: %v", err)
	}
	revDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(revDeadline) {
		if _, ok := hub.Peer(res.NodeID); !ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, ok := hub.Peer(res.NodeID); ok {
		t.Fatalf("revoked node still present on Hub")
	}
}

func TestAgentDirectLANPreferredWhenReachable(t *testing.T) {
	mesh := &tsnetTestMesh{}
	hub, _ := startTSNetTestHub(t, mesh)

	sess, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	go func() {
		for range 120 {
			if reqs := hub.PendingPairingRequests(); len(reqs) > 0 {
				_, _ = hub.DecidePairing(remote.PairingDecision{RequestID: reqs[0].RequestID, Option: remote.PairingApprove})
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()

	stateDir := t.TempDir()
	res, err := Join(context.Background(), JoinOptions{
		Code:        sess.Code,
		Hubs:        []string{hub.Addr()},
		CASha256:    hub.CASha256(),
		StateDir:    stateDir,
		NoAutostart: true,
	})
	if err != nil {
		t.Fatalf("LAN Join: %v", err)
	}
	creds, err := LoadCredentials(stateDir)
	if err != nil {
		t.Fatalf("LoadCredentials: %v", err)
	}
	if creds.Config.TSNet == nil || !creds.Config.TSNet.Enabled {
		t.Fatalf("expected Hub to advertise tsnet fallback config in PairingResponse")
	}

	mesh.dialCount.Store(0)
	var factoryCalls atomic.Int32
	nodeFactory := func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) {
		factoryCalls.Add(1)
		return nil, fmt.Errorf("tsnet factory must not be started when direct LAN succeeds")
	}
	agent, err := NewAgent(AgentOptions{
		StateDir:     stateDir,
		CLIVersion:   "0.99.0-test",
		TSNetFactory: nodeFactory,
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	agentCtx, cancelAgent := context.WithCancel(context.Background())
	agentDone := make(chan error, 1)
	go func() { agentDone <- agent.Run(agentCtx) }()
	t.Cleanup(func() {
		cancelAgent()
		_ = agent.Close()
		<-agentDone
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p, ok := hub.Peer(res.NodeID); ok && p.Connected() {
			if p.Info().RouteKind == remote.RouteKindTailscale {
				t.Fatalf("expected direct LAN connection, got RouteKind=%q", p.Info().RouteKind)
			}
			if factoryCalls.Load() != 0 {
				t.Fatalf("expected 0 tsnet factory calls when LAN reachable, got %d", factoryCalls.Load())
			}
			if mesh.dialCount.Load() != 0 {
				t.Fatalf("expected 0 tsnet dials when LAN reachable, got %d", mesh.dialCount.Load())
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("agent failed to connect via direct LAN")
}

func TestTSNetJoinFastFailsOnBackendAuthError(t *testing.T) {
	mesh := &tsnetTestMesh{}
	nodeFactory := func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) {
		b := &meshBackend{mesh: mesh}
		go func() {
			for range 100 {
				b.mu.Lock()
				ready := b.onUpdate != nil
				b.mu.Unlock()
				if ready {
					b.emit(remote.TSNetStatus{
						Enabled: true,
						State:   remote.TSNetStateError,
						Error:   "invalid key: API key kTest123 not valid",
					})
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		return b, nil
	}

	started := time.Now()
	_, err := Join(context.Background(), JoinOptions{
		Code:         "123456",
		Hubs:         []string{"100.64.10.1:48860"},
		CASha256:     strings.Repeat("a", 64),
		StateDir:     t.TempDir(),
		NoAutostart:  true,
		UseTSNet:     true,
		Timeout:      10 * time.Second,
		TSNetFactory: nodeFactory,
	})
	if err == nil {
		t.Fatalf("expected tsnet join error")
	}
	if time.Since(started) > 3*time.Second {
		t.Fatalf("expected fast fail on auth error, took %v", time.Since(started))
	}
	var pairErr *PairingError
	if !errors.As(err, &pairErr) {
		t.Fatalf("expected *PairingError, got %T: %v", err, err)
	}
	if pairErr.Reason != "tsnet_login_failed" {
		t.Fatalf("Reason = %q, want %q (err=%v)", pairErr.Reason, "tsnet_login_failed", err)
	}
	if !strings.Contains(pairErr.Error(), "invalid key: API key kTest123 not valid") {
		t.Fatalf("Error() = %q, expected backend error message", pairErr.Error())
	}
}

func TestTSNetJoinTimeoutPreservesTimeoutReason(t *testing.T) {
	mesh := &tsnetTestMesh{}
	nodeFactory := func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) {
		return &meshBackend{mesh: mesh}, nil
	}

	_, err := Join(context.Background(), JoinOptions{
		Code:         "123456",
		Hubs:         []string{"100.64.10.1:48860"},
		CASha256:     strings.Repeat("b", 64),
		StateDir:     t.TempDir(),
		NoAutostart:  true,
		UseTSNet:     true,
		Timeout:      80 * time.Millisecond,
		TSNetFactory: nodeFactory,
	})
	if err == nil {
		t.Fatalf("expected tsnet join timeout")
	}
	var pairErr *PairingError
	if !errors.As(err, &pairErr) {
		t.Fatalf("expected *PairingError, got %T: %v", err, err)
	}
	if pairErr.Reason != "tsnet_login_timeout" {
		t.Fatalf("Reason = %q, want %q (err=%v)", pairErr.Reason, "tsnet_login_timeout", err)
	}
}
