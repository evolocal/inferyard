package remote

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type testHub struct {
	hub    *hub
	events <-chan HubEvent
}

func startTestHub(t *testing.T) *testHub {
	t.Helper()
	v, err := NewHub(HubConfig{
		DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", HTTPJoinAddr: "127.0.0.1:0",
		CandidateHosts: []string{"127.0.0.1", "localhost"}, CLIVersion: "1.2.3",
	})
	must(t, err)
	h := v.(*hub)
	must(t, h.Start(context.Background()))
	events, unsub := h.SubscribeEvents()
	t.Cleanup(func() { unsub(); _ = h.Close() })
	return &testHub{hub: h, events: events}
}

func (h *testHub) waitEvent(t *testing.T, typ HubEventType) HubEvent {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case ev := <-h.events:
			if ev.Type == typ {
				return ev
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", typ)
		}
	}
}

func (h *testHub) clientTLSConfig(cert *tls.Certificate) *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: h.hub.ca.pool, ServerName: "localhost"}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	return cfg
}

func (h *testHub) dialTLS(t *testing.T, cert *tls.Certificate) (*tls.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := tls.Dial("tcp", h.hub.Addr(), h.clientTLSConfig(cert))
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn, bufio.NewReader(conn)
}

type pairingResponse struct {
	OK              bool     `json:"ok"`
	Decision        string   `json:"decision"`
	Error           string   `json:"error"`
	NodeID          string   `json:"node_id"`
	CACertPEM       string   `json:"ca_cert_pem"`
	ClientCertPEM   string   `json:"client_cert_pem"`
	ClientKeyPEM    string   `json:"client_key_pem"`
	CertSerial      string   `json:"cert_serial"`
	CertFingerprint string   `json:"cert_fingerprint"`
	HubAddrs        []string `json:"hub_addrs"`
}

func (h *testHub) requestPairing(t *testing.T, session PairingSession, hostname string) (*tls.Conn, *bufio.Reader, PairingRequest) {
	t.Helper()
	conn, reader := h.dialTLS(t, nil)
	_, err := io.WriteString(conn, HandshakePairPrefix+"\n")
	must(t, err)
	must(t, writeJSONLine(conn, pairHello{
		Code: session.Code, Hostname: hostname, OS: "linux", Arch: "amd64",
		Platform: "linux/amd64", CLIVersion: "1.2.3", HardwareSummary: "Test GPU",
	}))
	req := h.waitEvent(t, HubEventPairingRequested).Pairing
	if req == nil {
		t.Fatal("missing pairing request")
	}
	return conn, reader, *req
}

func decodePairingResponse(t *testing.T, reader *bufio.Reader) pairingResponse {
	t.Helper()
	line, err := readWireLine(reader, MaxControlLineBytes)
	must(t, err)
	var resp pairingResponse
	must(t, json.Unmarshal(line, &resp))
	return resp
}

func approvePairing(t *testing.T, h *testHub) (pairingResponse, tls.Certificate) {
	t.Helper()
	session, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	must(t, err)
	_, reader, req := h.requestPairing(t, session, "gpu-node")
	creds, err := h.hub.DecidePairing(PairingDecision{RequestID: req.RequestID, Option: PairingApprove, DisplayName: "Cloud GPU"})
	must(t, err)
	resp := decodePairingResponse(t, reader)
	if !resp.OK || resp.NodeID != creds.NodeID || resp.CertSerial != creds.CertSerial {
		t.Fatalf("unexpected pairing response: %+v", resp)
	}
	cert, err := tls.X509KeyPair([]byte(resp.ClientCertPEM), []byte(resp.ClientKeyPEM))
	must(t, err)
	return resp, cert
}

type v2TestNode struct {
	conn       *tls.Conn
	highTx     chan ControlV2Frame
	done       chan struct{}
	closeOnce  sync.Once
	mu         sync.Mutex
	inflight   map[string]context.CancelFunc
	superseded atomic.Bool
}

func startV2TestNode(t *testing.T, h *testHub, cert tls.Certificate, hello ControlV2Hello, echoAddr string) *v2TestNode {
	t.Helper()
	conn, err := DialControlV2(context.Background(), h.hub.Addr(), h.clientTLSConfig(&cert))
	must(t, err)
	rawHello, err := json.Marshal(hello)
	must(t, err)
	must(t, WriteControlV2Frame(conn, ControlV2Frame{Type: ControlV2FrameHello, Data: rawHello}))
	n := &v2TestNode{
		conn: conn, highTx: make(chan ControlV2Frame, 512),
		done: make(chan struct{}), inflight: map[string]context.CancelFunc{},
	}
	go func() {
		for {
			select {
			case <-n.done:
				return
			case f := <-n.highTx:
				if WriteControlV2Frame(n.conn, f) != nil {
					n.close()
					return
				}
			}
		}
	}()
	go func() {
		defer n.close()
		r := bufio.NewReader(n.conn)
		for {
			f, err := ReadControlV2Frame(r)
			if err != nil {
				return
			}
			switch f.Type {
			case ControlV2FramePing:
				n.send(ControlV2Frame{Type: ControlV2FramePong, RequestID: f.RequestID, Data: f.Data})
			case ControlV2FrameEvent:
				if f.Event == EventPeerSuperseded {
					n.superseded.Store(true)
					return
				}
			case ControlV2FrameRPCCancel:
				n.mu.Lock()
				cancel := n.inflight[f.RequestID]
				n.mu.Unlock()
				if cancel != nil {
					cancel()
				}
			case ControlV2FrameRPCReq:
				go n.handleRPC(f)
			case ControlV2FrameOpenTunnel:
				if echoAddr != "" {
					go func(streamID string) {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						sc, err := DialTunnelV1(ctx, h.hub.Addr(), h.clientTLSConfig(&cert), streamID)
						if err != nil {
							return
						}
						lc, err := net.Dial("tcp", echoAddr)
						if err != nil {
							_ = sc.Close()
							return
						}
						relayTunnelConns(lc, sc, n.done, nil)
					}(f.StreamID)
				}
			}
		}
	}()
	return n
}

func (n *v2TestNode) send(f ControlV2Frame) {
	select {
	case n.highTx <- f:
	case <-n.done:
	}
}

func (n *v2TestNode) handleRPC(f ControlV2Frame) {
	ctx, cancel := context.WithCancel(context.Background())
	n.mu.Lock()
	n.inflight[f.RequestID] = cancel
	n.mu.Unlock()
	defer func() {
		cancel()
		n.mu.Lock()
		delete(n.inflight, f.RequestID)
		n.mu.Unlock()
	}()
	switch f.Method {
	case "echo":
		n.send(ControlV2Frame{Type: ControlV2FrameRPCResp, RequestID: f.RequestID, TerminalState: RPCStateCompleted, Result: f.Params})
	case "fail":
		n.send(ControlV2Frame{Type: ControlV2FrameRPCResp, RequestID: f.RequestID, TerminalState: RPCStateFailed, Error: &RPCError{Code: "bad_request", Message: "boom"}})
	case "sleep":
		select {
		case <-ctx.Done():
			n.send(ControlV2Frame{Type: ControlV2FrameRPCResp, RequestID: f.RequestID, TerminalState: RPCStateCancelled, Error: &RPCError{Code: "cancelled", Message: "cancelled"}})
		case <-time.After(10 * time.Second):
			n.send(ControlV2Frame{Type: ControlV2FrameRPCResp, RequestID: f.RequestID, TerminalState: RPCStateCompleted, Result: json.RawMessage(`{"ok":true}`)})
		}
	}
}

func (n *v2TestNode) close() { n.closeOnce.Do(func() { close(n.done); _ = n.conn.Close() }) }

func startEchoServer(t *testing.T) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) { defer conn.Close(); _, _ = io.Copy(conn, conn) }(c)
		}
	}()
	return ln.Addr().String(), ln.Addr().(*net.TCPAddr).Port
}

func TestCAPersistenceRevocationAndCertRefresh(t *testing.T) {
	dir := t.TempDir()
	ca1, err := loadCertificateAuthority(dir)
	must(t, err)
	fp := ca1.sha256()
	issueCert := func(ca *certificateAuthority) *x509.Certificate {
		issued, err := ca.issueNode("node-test")
		must(t, err)
		b, _ := pem.Decode(issued.CertPEM)
		c, err := x509.ParseCertificate(b.Bytes)
		must(t, err)
		return c
	}
	c1 := issueCert(ca1)
	if _, err := ca1.verifyPeer([]*x509.Certificate{c1}); err != nil {
		t.Fatal(err)
	}
	must(t, ca1.revoke("node-test"))
	if _, err := ca1.verifyPeer([]*x509.Certificate{c1}); err == nil {
		t.Fatal("revoked cert verified")
	}
	ca2, err := loadCertificateAuthority(dir)
	must(t, err)
	if ca2.sha256() != fp {
		t.Fatal("CA changed on reload")
	}
	if _, err := ca2.verifyPeer([]*x509.Certificate{c1}); err == nil {
		t.Fatal("revocation not persisted")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, "ca", "root-key.pem"))
		must(t, err)
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("key mode = %o", info.Mode().Perm())
		}
	}
	// Re-issued cert pins new serial; old cert stays rejected across reload.
	c2 := issueCert(ca2)
	if _, err := ca2.verifyPeer([]*x509.Certificate{c2}); err != nil {
		t.Fatal(err)
	}
	if _, err := ca2.verifyPeer([]*x509.Certificate{c1}); err == nil {
		t.Fatal("old revoked cert verified after reissue")
	}
	ca3, err := loadCertificateAuthority(dir)
	must(t, err)
	if _, err := ca3.verifyPeer([]*x509.Certificate{c2}); err != nil {
		t.Fatal(err)
	}
	if _, err := ca3.verifyPeer([]*x509.Certificate{c1}); err == nil {
		t.Fatal("old revoked cert verified after reload")
	}
	// Server cert SPKI pinning & dynamic refresh on host change / expiring leaf.
	h := startTestHub(t)
	conn, err := tls.Dial("tcp", h.hub.Addr(), &tls.Config{
		MinVersion: tls.VersionTLS13, InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) != 2 {
				return fmt.Errorf("chain len=%d", len(raw))
			}
			root, err := x509.ParseCertificate(raw[1])
			if err != nil {
				return err
			}
			if d := sha256.Sum256(root.RawSubjectPublicKeyInfo); hex.EncodeToString(d[:]) != h.hub.CASha256() {
				return errors.New("SPKI mismatch")
			}
			return nil
		},
	})
	must(t, err)
	_ = conn.Close()
	first, err := h.hub.currentServerCertificate()
	must(t, err)
	h.hub.certMu.Lock()
	leaf := *h.hub.serverCert.Leaf
	leaf.NotAfter = time.Now().Add(time.Hour)
	h.hub.serverCert.Leaf = &leaf
	h.hub.certMu.Unlock()
	refreshed, err := h.hub.currentServerCertificate()
	must(t, err)
	if refreshed.Leaf.SerialNumber.Cmp(first.Leaf.SerialNumber) == 0 {
		t.Fatal("expected refreshed server cert serial")
	}
	h.hub.mu.Lock()
	h.hub.cfg.CandidateHosts = []string{"127.0.0.1", "localhost", "gpu-dynamic.local"}
	h.hub.mu.Unlock()
	dynConn, err := tls.Dial("tcp", h.hub.Addr(), &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: h.hub.ca.pool, ServerName: "gpu-dynamic.local"})
	must(t, err)
	_ = dynConn.Close()
}

func TestPairingLifecycleLockoutDiscoveryAndCandidateHosts(t *testing.T) {
	h := startTestHub(t)
	// Approve consumes code for concurrent requests & rejects invalid option.
	s1, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	must(t, err)
	if !strings.Contains(s1.CLICommand, "--ca-sha256 "+s1.CASha256) {
		t.Fatalf("missing pinned ca-sha256: %q", s1.CLICommand)
	}
	respHTTP, err := http.Get(fmt.Sprintf("http://%s/join/%s", h.hub.HTTPJoinAddr(), s1.Code))
	must(t, err)
	body, _ := io.ReadAll(respHTTP.Body)
	_ = respHTTP.Body.Close()
	if respHTTP.StatusCode != http.StatusOK || !strings.Contains(string(body), s1.Code) {
		t.Fatalf("join HTTP status=%d", respHTTP.StatusCode)
	}
	_, r1, req1 := h.requestPairing(t, s1, "gpu-1")
	_, r2, _ := h.requestPairing(t, s1, "gpu-2")
	if _, err := h.hub.DecidePairing(PairingDecision{RequestID: req1.RequestID, Option: "yes"}); !errors.Is(err, ErrInvalidOption) {
		t.Fatalf("invalid option err=%v", err)
	}
	creds, err := h.hub.DecidePairing(PairingDecision{RequestID: req1.RequestID, Option: PairingApprove})
	must(t, err)
	if p1 := decodePairingResponse(t, r1); !p1.OK || p1.NodeID != creds.NodeID {
		t.Fatalf("p1=%+v", p1)
	}
	if p2 := decodePairingResponse(t, r2); p2.OK || p2.Error != "pair_rejected" {
		t.Fatalf("p2=%+v", p2)
	}
	if _, ok := h.hub.ActivePairingSession(); ok {
		t.Fatal("approved session remained active")
	}

	// Reject, disconnect, expiry.
	s2, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	must(t, err)
	cDisc, _, reqDisc := h.requestPairing(t, s2, "disc")
	must(t, cDisc.Close())
	if ev := h.waitEvent(t, HubEventPairingResolved); ev.Pairing.RequestID != reqDisc.RequestID || ev.Reason != "peer_disconnected" {
		t.Fatalf("unexpected disconnect event: %+v", ev)
	}
	_, rRej, reqRej := h.requestPairing(t, s2, "rej")
	if _, err := h.hub.DecidePairing(PairingDecision{RequestID: reqRej.RequestID, Option: PairingReject}); !errors.Is(err, ErrPairingRejected) {
		t.Fatal(err)
	}
	if pr := decodePairingResponse(t, rRej); pr.OK || pr.Decision != string(PairingReject) {
		t.Fatalf("reject resp=%+v", pr)
	}

	// Lockout + oversized discovery probe dedupe + offer MAC port/framing binding.
	handler := h.hub.joinHTTPHandler()
	oversized := strings.Repeat("a", 200)
	nonce := "0123456789abcdef0123456789abcdef"
	for range maxPairingFailures + 4 {
		if _, ok := h.hub.verifyAndBuildDiscoveryOffer(nonce, oversized); ok {
			t.Fatal("forged discovery succeeded")
		}
	}
	if _, ok := h.hub.ActivePairingSession(); !ok {
		t.Fatal("duplicate failed probes should not lock out")
	}
	for i := range maxPairingFailures {
		rec := httptest.NewRecorder()
		wrong := fmt.Sprintf("%06d", (i+123456)%1000000)
		if wrong == s2.Code {
			wrong = "999999"
		}
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/"+wrong, nil))
	}
	if _, ok := h.hub.ActivePairingSession(); ok {
		t.Fatal("session should lock out after maxPairingFailures")
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	fp := strings.Repeat("cd", 32)
	if DiscoveryOfferMAC(key, nonce, fp, 48860, []string{"127.0.0.1:48860"}) ==
		DiscoveryOfferMAC(key, nonce, fp, 48861, []string{"127.0.0.1:48860"}) ||
		DiscoveryOfferMAC(key, nonce, fp, 48860, []string{"a,b"}) ==
			DiscoveryOfferMAC(key, nonce, fp, 48860, []string{"a", "b"}) {
		t.Fatal("offer MAC must bind port and framing")
	}

	// Candidate host filtering & ordering.
	ifaces := []candidateInterface{
		{name: "lo0", flags: net.FlagUp | net.FlagLoopback, addrs: []string{"127.0.0.1/8"}},
		{name: "docker0", flags: net.FlagUp, addrs: []string{"172.17.0.1/16"}},
		{name: "vEthernet (WSL)", flags: net.FlagUp, addrs: []string{"172.24.0.1/20"}},
		{name: "en0", flags: net.FlagUp, addrs: []string{"198.18.0.1/30", "169.254.1.2/16", "192.168.1.5/24", "100.101.2.3/32", "8.8.4.4/32"}},
	}
	want := []string{"100.101.2.3", "192.168.1.5", "8.8.4.4", "dev-mac.local"}
	if got := collectCandidateHosts(ifaces, "dev-mac.local."); !slices.Equal(got, want) {
		t.Fatalf("collectCandidateHosts = %v, want %v", got, want)
	}
	must(t, h.hub.Close())
	if _, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute}); err == nil {
		t.Fatal("expected error on closed hub")
	}
}

func TestControlV2RPCFloodCancelVerifyOnlySupersededAndEventBus(t *testing.T) {
	h := startTestHub(t)
	paired, cert := approvePairing(t, h)
	hello := ControlV2Hello{
		NodePeerInfo:    NodePeerInfo{NodeID: paired.NodeID, Hostname: "gpu-node", Platform: "linux/amd64"},
		ProtocolVersion: ProtocolVersionV2,
	}

	// Unauthenticated control rejected.
	rawConn, _ := h.dialTLS(t, nil)
	_, _ = io.WriteString(rawConn, HandshakeControlV2Prefix+"\n")
	hb, _ := json.Marshal(hello)
	_ = WriteControlV2Frame(rawConn, ControlV2Frame{Type: ControlV2FrameHello, Data: hb})
	_ = rawConn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := ReadControlV2Frame(rawConn); err == nil {
		t.Fatal("unauthenticated control accepted")
	}

	// VerifyOnly pongs without registering peer.
	vConn, err := DialControlV2(context.Background(), h.hub.Addr(), h.clientTLSConfig(&cert))
	must(t, err)
	vh, _ := json.Marshal(ControlV2Hello{ProtocolVersion: ProtocolVersionV2, VerifyOnly: true})
	must(t, WriteControlV2Frame(vConn, ControlV2Frame{Type: ControlV2FrameHello, Data: vh}))
	must(t, WriteControlV2Frame(vConn, ControlV2Frame{Type: ControlV2FramePing, RequestID: "vp-1"}))
	pong, err := ReadControlV2Frame(vConn)
	must(t, err)
	_ = vConn.Close()
	if pong.Type != ControlV2FramePong || pong.RequestID != "vp-1" {
		t.Fatalf("unexpected verify pong: %+v", pong)
	}
	if _, ok := h.hub.Peer(paired.NodeID); ok {
		t.Fatal("VerifyOnly registered peer")
	}

	// Connect peer 1, run concurrent RPCs, flood progress, verify cancel + ping + duplicate ID.
	n1 := startV2TestNode(t, h, cert, hello, "")
	defer n1.close()
	h.waitEvent(t, HubEventPeerConnected)
	peer, ok := h.hub.Peer(paired.NodeID)
	if !ok {
		t.Fatal("peer missing")
	}
	v2 := peer.(ControlV2Peer)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var out map[string]int
			if err := v2.Call(context.Background(), "echo", map[string]int{"v": idx}, &out); err != nil || out["v"] != idx {
				t.Errorf("echo %d: %v %v", idx, out, err)
			}
		}(i)
	}
	// Flood low-priority progress frames concurrently with ping & cancel.
	for i := range 200 {
		n1.send(ControlV2Frame{
			Type: ControlV2FrameEvent, Event: EventJobProgress, CoalesceKey: "job-1",
			Data: json.RawMessage(fmt.Sprintf(`{"job_id":"job-1","i":%d}`, i)),
		})
	}
	if _, err := v2.Ping(context.Background()); err != nil {
		t.Fatalf("Ping under flood: %v", err)
	}
	sleepDone := make(chan error, 1)
	go func() { sleepDone <- v2.CallWithID(context.Background(), "req-cancel", "sleep", nil, nil) }()
	time.Sleep(30 * time.Millisecond)
	if state, err := v2.Cancel(context.Background(), "req-cancel"); err != nil || state != RPCStateCancelled {
		t.Fatalf("Cancel = %q, %v", state, err)
	}
	<-sleepDone
	if err := v2.CallWithID(context.Background(), "req-cancel", "echo", nil, nil); !errors.Is(err, ErrDuplicateRequestID) {
		t.Fatalf("expected ErrDuplicateRequestID, got %v", err)
	}
	var rpcErr *RPCError
	if err := v2.Call(context.Background(), "fail", nil, nil); !errors.As(err, &rpcErr) || rpcErr.Code != "bad_request" {
		t.Fatalf("expected RPCError, got %v", err)
	}
	wg.Wait()

	// Superseding peer sends EventPeerSuperseded to n1.
	n2 := startV2TestNode(t, h, cert, hello, "")
	defer n2.close()
	select {
	case <-n1.done:
	case <-time.After(3 * time.Second):
		t.Fatal("n1 was not closed after supersede")
	}
	if !n1.superseded.Load() {
		t.Fatal("n1 did not receive peer.superseded")
	}

	// Revoke disconnects n2 and blocks reconnect.
	must(t, h.hub.RevokeNode(paired.NodeID))
	select {
	case <-n2.done:
	case <-time.After(3 * time.Second):
		t.Fatal("n2 not closed on revoke")
	}

	// EventBus sheds noisy progress and emits single resync sentinel on critical overflow.
	var bus eventBus
	ch, unsub := bus.subscribe()
	defer unsub()
	for range 128 {
		bus.emit(HubEvent{Type: HubEventPeerEvent, NodeID: "n", EventName: EventJobProgress})
	}
	bus.emit(HubEvent{Type: HubEventPeerDisconnected, NodeID: "n"})
	var sawDisc bool
	for len(ch) > 0 {
		if (<-ch).Type == HubEventPeerDisconnected {
			sawDisc = true
		}
	}
	if !sawDisc {
		t.Fatal("critical event lost during noisy progress flood")
	}
	for range 72 {
		bus.emit(HubEvent{Type: HubEventPeerConnected, NodeID: "n"})
	}
	resyncs := 0
	for len(ch) > 0 {
		if (<-ch).Type == HubEventResyncRequired {
			resyncs++
		}
	}
	if resyncs != 1 {
		t.Fatalf("expected 1 resync sentinel, got %d", resyncs)
	}

	// Idle pre-Peek raw TCP connection must not stall Hub.Close.
	idle, err := net.DialTimeout("tcp", h.hub.Addr(), 2*time.Second)
	must(t, err)
	defer idle.Close()
	time.Sleep(30 * time.Millisecond)
	start := time.Now()
	must(t, h.hub.Close())
	if time.Since(start) > 2*time.Second {
		t.Fatal("hub.Close stalled on idle connection")
	}
}

func TestHubCloseBeforeStartDoesNotPanic(t *testing.T) {
	h, err := NewHub(HubConfig{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", UDPJoinAddr: "127.0.0.1:0"})
	must(t, err)
	must(t, h.Close())
	must(t, h.Close())
}

func TestControlV2CallWithIDSaturatedHighTxCancel(t *testing.T) {
	h, err := NewHub(HubConfig{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", UDPJoinAddr: "127.0.0.1:0"})
	must(t, err)
	must(t, h.Start(context.Background()))
	defer h.Close()

	newStalledPeer := func(id string) *controlV2Peer {
		p := &controlV2Peer{
			hub:              h.(*hub),
			nodeID:           id,
			highTx:           make(chan ControlV2Frame, 256),
			inProgress:       map[string]ControlV2Frame{},
			inProgressNotify: make(chan struct{}, 1),
			rpcCalls:         map[string]*rpcCallEntry{},
			rpcStates:        map[string]RPCTerminalState{},
			pendingPings:     map[string]chan struct{}{},
			done:             make(chan struct{}),
		}
		for range 255 {
			p.highTx <- ControlV2Frame{Type: ControlV2FramePing}
		}
		return p
	}

	// 1. Permanently stalled highTx: cancel cannot be delivered -> peer shuts down and local state becomes cancelled.
	pStalled := newStalledPeer("node-stalled")
	ctx1, cancel1 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel1()
	if err := pStalled.CallWithID(ctx1, "req-stalled", MethodNodePing, nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if pStalled.Connected() {
		t.Fatal("expected stalled peer to shut down when RPCCancel cannot be enqueued")
	}
	if state, ok := pStalled.RequestState("req-stalled"); !ok || state != RPCStateCancelled {
		t.Fatalf("RequestState = (%q, %v), want (%q, true)", state, ok, RPCStateCancelled)
	}

	// 2. Transiently saturated highTx that drains within the cancel enqueue window -> RPCCancel enqueued and peer stays up.
	pTransient := newStalledPeer("node-transient")
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	go func() {
		time.Sleep(35 * time.Millisecond)
		<-pTransient.highTx
	}()
	if err := pTransient.CallWithID(ctx2, "req-transient", MethodNodePing, nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if !pTransient.Connected() {
		t.Fatal("peer should remain connected when highTx drains within cancel enqueue window")
	}
	sawCancel := false
	for len(pTransient.highTx) > 0 {
		if f := <-pTransient.highTx; f.Type == ControlV2FrameRPCCancel && f.RequestID == "req-transient" {
			sawCancel = true
		}
	}
	if !sawCancel {
		t.Fatal("expected RPCCancel frame enqueued after transient backpressure cleared")
	}
}
