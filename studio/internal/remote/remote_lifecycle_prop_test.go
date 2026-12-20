package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type propSpyConn struct {
	closed atomic.Int32
}

func (c *propSpyConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *propSpyConn) Write(b []byte) (int, error)      { return len(b), nil }
func (c *propSpyConn) Close() error                     { c.closed.Add(1); return nil }
func (c *propSpyConn) LocalAddr() net.Addr              { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }
func (c *propSpyConn) RemoteAddr() net.Addr             { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2} }
func (c *propSpyConn) SetDeadline(time.Time) error      { return nil }
func (c *propSpyConn) SetReadDeadline(time.Time) error  { return nil }
func (c *propSpyConn) SetWriteDeadline(time.Time) error { return nil }

type propStubListener struct {
	closed atomic.Int32
}

func (l *propStubListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (l *propStubListener) Close() error              { l.closed.Add(1); return nil }
func (l *propStubListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 21434} }

// TestPropClosedHubRejectsStartPairingSession covers INF-696-studio-remote-03:
// Once hub.Close() completes, every subsequent StartPairingSession returns 'remote hub is closed'
// and never installs a new active pairing session; concurrent Close() and StartPairingSession() are race-free.
func TestPropClosedHubRejectsStartPairingSession(t *testing.T) {
	ca, err := loadCertificateAuthority(t.TempDir())
	if err != nil {
		t.Fatalf("loadCertificateAuthority: %v", err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		ttl := time.Duration(rapid.IntRange(1, 600).Draw(rt, "ttlSec")) * time.Second
		cliVer := rapid.SampledFrom([]string{"", "latest", "0.1.0", "1.2.3"}).Draw(rt, "cliVer")
		src := rapid.SampledFrom([]string{"", "modelscope", "huggingface"}).Draw(rt, "src")
		proxy := rapid.SampledFrom([]string{"", "http://127.0.0.1:7890"}).Draw(rt, "proxy")
		opts := PairingSessionOptions{
			TTL:            ttl,
			CLIVersion:     cliVer,
			DownloadSource: src,
			DownloadProxy:  proxy,
		}

		// In-memory hub with stub listener (fast, zero real socket churn across 100 rapid draws).
		h := &hub{
			ca:             ca,
			listener:       &propStubListener{},
			pairRequests:   make(map[string]*pendingPairing),
			pendingConns:   make(map[net.Conn]struct{}),
			peers:          make(map[string]*controlV2Peer),
			tunnels:        make(map[string]*nodeTunnel),
			pendingStreams: make(map[string]*pendingTunnelStream),
		}

		// Optionally race Close() against concurrent StartPairingSession calls.
		if rapid.Bool().Draw(rt, "raceClose") {
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_ = h.Close()
			}()
			go func() {
				defer wg.Done()
				_, _ = h.StartPairingSession(context.Background(), opts)
			}()
			wg.Wait()
		} else {
			if err := h.Close(); err != nil {
				rt.Fatalf("Close: %v", err)
			}
		}

		// After Close() has completed, EVERY call MUST fail with 'remote hub is closed'.
		// Clear any session that might have been installed strictly before Close() acquired mu.Lock().
		h.mu.Lock()
		h.pairing = nil
		h.mu.Unlock()

		for i := 0; i < 3; i++ {
			_, startErr := h.StartPairingSession(context.Background(), opts)
			if startErr == nil || !strings.Contains(startErr.Error(), "remote hub is closed") {
				rt.Fatalf("StartPairingSession after Close() returned err=%v, want 'remote hub is closed'", startErr)
			}
			if _, active := h.ActivePairingSession(); active {
				rt.Fatalf("closed hub installed an active pairing session")
			}
		}
	})
}

// TestPropControlV2VerifyOnlyPongsWithoutRegisteringOrSuperseding covers INF-SBE-352c8531-02:
// Every VerifyOnly ping over mTLS INFERYARD_CONTROL 2 receives a ControlV2FramePong with exact RequestID and Data,
// closes the probe connection, never registers into h.peers, never supersedes an existing live peer,
// and never emits HubEventPeerConnected or HubEventPeerDisconnected.
func TestPropControlV2VerifyOnlyPongsWithoutRegisteringOrSuperseding(t *testing.T) {
	th := startTestHub(t)

	// Issue two client certs: node-live (kept connected) and node-idle (not registered).
	liveIssued, err := th.hub.ca.issueNode("node-live")
	must(t, err)
	liveCert, err := tls.X509KeyPair(liveIssued.CertPEM, liveIssued.KeyPEM)
	must(t, err)

	idleIssued, err := th.hub.ca.issueNode("node-idle")
	must(t, err)
	idleCert, err := tls.X509KeyPair(idleIssued.CertPEM, idleIssued.KeyPEM)
	must(t, err)

	// Connect the live peer and wait for HubEventPeerConnected.
	liveNode := startV2TestNode(t, th, liveCert, ControlV2Hello{
		NodePeerInfo: NodePeerInfo{Hostname: "live-host"},
	}, "")
	defer liveNode.close()
	th.waitEvent(t, HubEventPeerConnected)

	th.hub.mu.RLock()
	origLivePeer := th.hub.peers["node-live"]
	th.hub.mu.RUnlock()
	if origLivePeer == nil {
		t.Fatal("expected node-live registered in hub.peers")
	}

	reqIDGen := rapid.StringMatching(`[a-zA-Z0-9_-]{1,32}`)
	payloadValGen := rapid.StringMatching(`[a-zA-Z0-9 _.-]{0,40}`)

	rapid.Check(t, func(rt *rapid.T) {
		targetLive := rapid.Bool().Draw(rt, "targetLive")
		reqID := reqIDGen.Draw(rt, "reqID")
		val := payloadValGen.Draw(rt, "payloadVal")
		num := rapid.IntRange(-1000, 1000).Draw(rt, "payloadNum")
		pingData, err := json.Marshal(map[string]any{"msg": val, "n": num})
		if err != nil {
			rt.Fatalf("marshal ping data: %v", err)
		}

		cert := idleCert
		if targetLive {
			cert = liveCert
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, err := DialControlV2(ctx, th.hub.Addr(), th.clientTLSConfig(cert))
		if err != nil {
			rt.Fatalf("DialControlV2: %v", err)
		}
		defer func() { _ = conn.Close() }()

		helloData, err := json.Marshal(ControlV2Hello{VerifyOnly: true})
		if err != nil {
			rt.Fatalf("marshal hello: %v", err)
		}
		if err := WriteControlV2Frame(conn, ControlV2Frame{Type: ControlV2FrameHello, Data: helloData}); err != nil {
			rt.Fatalf("write hello: %v", err)
		}
		if err := WriteControlV2Frame(conn, ControlV2Frame{Type: ControlV2FramePing, RequestID: reqID, Data: pingData}); err != nil {
			rt.Fatalf("write ping: %v", err)
		}

		reader := bufio.NewReader(conn)
		pong, err := ReadControlV2Frame(reader)
		if err != nil {
			rt.Fatalf("read pong: %v", err)
		}
		if pong.Type != ControlV2FramePong {
			rt.Fatalf("reply type = %q, want %q", pong.Type, ControlV2FramePong)
		}
		if pong.RequestID != reqID {
			rt.Fatalf("pong RequestID = %q, want %q", pong.RequestID, reqID)
		}
		if !bytes.Equal(bytes.TrimSpace(pong.Data), bytes.TrimSpace(pingData)) {
			rt.Fatalf("pong Data = %s, want %s", pong.Data, pingData)
		}
		// Hub closes probe connection right after sending Pong.
		if _, err := ReadControlV2Frame(reader); err == nil {
			rt.Fatalf("expected verify-only probe connection to close after Pong")
		}

		// Verify peer table integrity: node-idle never registered, node-live never superseded.
		th.hub.mu.RLock()
		curLivePeer := th.hub.peers["node-live"]
		_, hasIdle := th.hub.peers["node-idle"]
		th.hub.mu.RUnlock()
		if hasIdle {
			rt.Fatalf("verify-only probe registered node-idle into h.peers")
		}
		if curLivePeer != origLivePeer {
			rt.Fatalf("verify-only probe superseded or removed live peer for node-live")
		}

		// Verify zero connect/disconnect events were emitted.
		for {
			select {
			case ev := <-th.events:
				if ev.Type == HubEventPeerConnected || ev.Type == HubEventPeerDisconnected {
					rt.Fatalf("verify-only probe emitted unexpected peer lifecycle event: %+v", ev)
				}
			default:
				return
			}
		}
	})

	// Confirm live peer is still fully functional after all verify-only probes.
	livePeer, ok := th.hub.Peer("node-live")
	if !ok {
		t.Fatal("expected node-live still registered after verify-only probes")
	}
	var echoRes map[string]string
	if err := livePeer.Call(context.Background(), "echo", map[string]string{"ok": "yes"}, &echoRes); err != nil {
		t.Fatalf("live peer failed RPC after verify-only probes: %v", err)
	}
	if echoRes["ok"] != "yes" {
		t.Fatalf("unexpected echo response from live peer: %+v", echoRes)
	}
}

type propIssuedCert struct {
	nodeID string
	serial string
	cert   *x509.Certificate
}

// TestPropCARevocationSerialPinningAndPersistenceRoundtrip covers INF-SBE-915ba42d-01:
// rapid.StateMachine verifying certificate issuance, revocation, post-revoke re-issue serial pinning,
// re-revocation, disk reload persistence, and legacy JSON array revoked.json backward compatibility.
func TestPropCARevocationSerialPinningAndPersistenceRoundtrip(t *testing.T) {
	nodePool := []string{"node-alpha", "node-beta", "node-gamma"}

	rapid.Check(t, func(rt *rapid.T) {
		dataDir := t.TempDir()
		ca, err := loadCertificateAuthority(dataDir)
		if err != nil {
			rt.Fatalf("loadCertificateAuthority: %v", err)
		}

		var history []propIssuedCert
		revoked := make(map[string]bool)
		allowedSerial := make(map[string]string)

		checkAllCerts := func(stage string) {
			for _, rec := range history {
				wantOK := !revoked[rec.nodeID] || (allowedSerial[rec.nodeID] != "" && allowedSerial[rec.nodeID] == rec.serial)
				gotID, vErr := ca.verifyPeer([]*x509.Certificate{rec.cert})
				if wantOK {
					if vErr != nil || gotID != rec.nodeID {
						rt.Fatalf("%s: expected cert(node=%s serial=%s) to verify, got id=%q err=%v",
							stage, rec.nodeID, rec.serial, gotID, vErr)
					}
				} else if vErr == nil {
					rt.Fatalf("%s: expected revoked/superseded cert(node=%s serial=%s) to fail verifyPeer, but succeeded",
						stage, rec.nodeID, rec.serial)
				}
			}
		}

		steps := rapid.IntRange(4, 18).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			act := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("act_%d", step))
			nodeID := rapid.SampledFrom(nodePool).Draw(rt, fmt.Sprintf("node_%d", step))

			switch act {
			case 0:
				// Issue a new cert for nodeID (before revoke, or re-issue after revoke).
				issued, err := ca.issueNode(nodeID)
				if err != nil {
					rt.Fatalf("issueNode(%s): %v", nodeID, err)
				}
				blk, _ := pem.Decode(issued.CertPEM)
				if blk == nil {
					rt.Fatalf("invalid CertPEM")
				}
				leaf, err := x509.ParseCertificate(blk.Bytes)
				if err != nil {
					rt.Fatalf("ParseCertificate: %v", err)
				}
				history = append(history, propIssuedCert{nodeID: nodeID, serial: issued.Serial, cert: leaf})
				if revoked[nodeID] {
					allowedSerial[nodeID] = issued.Serial
				}

			case 1:
				// Revoke (or re-revoke) nodeID.
				if err := ca.revoke(nodeID); err != nil {
					rt.Fatalf("revoke(%s): %v", nodeID, err)
				}
				revoked[nodeID] = true
				delete(allowedSerial, nodeID)

			case 2:
				// Reload CA from disk and verify persisted revocation + serial pinning roundtrips.
				reloaded, err := loadCertificateAuthority(dataDir)
				if err != nil {
					rt.Fatalf("reload loadCertificateAuthority: %v", err)
				}
				ca = reloaded

			default:
				// Write legacy JSON array revoked.json format and reload to verify backward compatibility.
				var legacyList []string
				for id := range revoked {
					legacyList = append(legacyList, id)
				}
				// Legacy array format has no allowed_after_revoke entries.
				clear(allowedSerial)
				raw, err := json.Marshal(legacyList)
				if err != nil {
					rt.Fatalf("marshal legacy revoked: %v", err)
				}
				if err := os.WriteFile(filepath.Join(dataDir, "ca", "revoked.json"), raw, 0o600); err != nil {
					rt.Fatalf("write legacy revoked.json: %v", err)
				}
				reloaded, err := loadCertificateAuthority(dataDir)
				if err != nil {
					rt.Fatalf("reload legacy revoked.json: %v", err)
				}
				ca = reloaded
			}

			checkAllCerts(fmt.Sprintf("step_%d_act_%d", step, act))
		}
	})
}

// TestPropTunnelStreamAndNodeTunnelCloseZeroConnLeak covers INF-SBE-915ba42d-02:
// Concurrent pendingTunnelStream.deliver vs close() and nodeTunnel.track vs close()
// never leak unclosed net.Conns and never panic on repeated closes.
func TestPropTunnelStreamAndNodeTunnelCloseZeroConnLeak(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Part A: pendingTunnelStream deliver/close exclusivity.
		numDelivers := rapid.IntRange(1, 4).Draw(rt, "numDelivers")
		numCloses := rapid.IntRange(1, 2).Draw(rt, "numCloses")
		consumeReady := rapid.Bool().Draw(rt, "consumeReady")

		p := &pendingTunnelStream{
			id:    "stream-prop",
			ready: make(chan tunnelAttachment, 1),
			done:  make(chan struct{}),
		}
		conns := make([]*propSpyConn, numDelivers)
		accepted := make([]atomic.Bool, numDelivers)
		for i := range conns {
			conns[i] = &propSpyConn{}
		}

		var takenConn atomic.Pointer[propSpyConn]
		var wg sync.WaitGroup
		var consumerWG sync.WaitGroup
		stopConsumer := make(chan struct{})
		if consumeReady {
			consumerWG.Add(1)
			go func() {
				defer consumerWG.Done()
				select {
				case att := <-p.ready:
					if sc, ok := att.conn.(*propSpyConn); ok {
						takenConn.Store(sc)
					}
				case <-p.done:
				case <-stopConsumer:
				}
			}()
		}
		for i := 0; i < numDelivers; i++ {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				if p.deliver(conns[i]) {
					accepted[i].Store(true)
				}
			}()
		}
		for i := 0; i < numCloses; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p.close()
			}()
		}
		wg.Wait()
		// Mirror awaitTunnelStream waking on hub/tunnel shutdown if close() drained ready after deliver().
		close(stopConsumer)
		consumerWG.Wait()
		// Final close guarantees any undrained ready conn is closed.
		p.close()

		winCount := 0
		var winner *propSpyConn
		for i, c := range conns {
			if accepted[i].Load() {
				winCount++
				winner = c
			} else if c.closed.Load() < 1 {
				rt.Fatalf("rejected deliver conn %d was leaked (not closed)", i)
			}
		}
		if winCount > 1 {
			rt.Fatalf("pendingTunnelStream accepted %d deliveries, want <= 1", winCount)
		}
		taken := takenConn.Load()
		if taken != nil {
			if taken != winner {
				rt.Fatalf("consumer received non-winner conn")
			}
		} else if winner != nil && winner.closed.Load() < 1 {
			rt.Fatalf("undrained delivered conn was leaked after close()")
		}

		// Part B: nodeTunnel.track vs nodeTunnel.close zero-leak atomicity.
		numTrackers := rapid.IntRange(1, 5).Draw(rt, "numTrackers")
		tunnel := &nodeTunnel{
			hub:      &hub{},
			listener: &propStubListener{},
			done:     make(chan struct{}),
			conns:    make(map[net.Conn]struct{}),
		}
		pairs := make([][2]*propSpyConn, numTrackers)
		for i := range pairs {
			pairs[i] = [2]*propSpyConn{{}, {}}
		}

		var twg sync.WaitGroup
		for i := 0; i < numTrackers; i++ {
			i := i
			twg.Add(1)
			go func() {
				defer twg.Done()
				tunnel.track(pairs[i][0], pairs[i][1])
			}()
		}
		for i := 0; i < numCloses; i++ {
			twg.Add(1)
			go func() {
				defer twg.Done()
				_ = tunnel.close()
			}()
		}
		twg.Wait()

		for i, pair := range pairs {
			if pair[0].closed.Load() < 1 || pair[1].closed.Load() < 1 {
				rt.Fatalf("nodeTunnel leaked conn pair %d after close: c0=%d c1=%d",
					i, pair[0].closed.Load(), pair[1].closed.Load())
			}
		}

		// After close(), track MUST return false and close its inputs immediately.
		postA, postB := &propSpyConn{}, &propSpyConn{}
		if tunnel.track(postA, postB) {
			rt.Fatalf("nodeTunnel.track returned true after close()")
		}
		if postA.closed.Load() < 1 || postB.closed.Load() < 1 {
			rt.Fatalf("post-close track leaked conns: a=%d b=%d", postA.closed.Load(), postB.closed.Load())
		}
	})
}

// TestPropHubCloseClosesAllTrackedPendingConns covers INF-SBE-915ba42d-03:
// Every pending conn tracked and not untracked before hub.Close() is closed by Close(),
// untracked conns are not closed, and trackPendingConn always returns false once Close() begins.
func TestPropHubCloseClosesAllTrackedPendingConns(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := &hub{
			pairRequests:   make(map[string]*pendingPairing),
			pendingConns:   make(map[net.Conn]struct{}),
			peers:          make(map[string]*controlV2Peer),
			tunnels:        make(map[string]*nodeTunnel),
			pendingStreams: make(map[string]*pendingTunnelStream),
		}

		// Sequential track/untrack model before Close().
		n := rapid.IntRange(1, 10).Draw(rt, "nConns")
		conns := make([]*propSpyConn, n)
		tracked := make([]bool, n)
		for i := range conns {
			conns[i] = &propSpyConn{}
		}
		ops := rapid.IntRange(1, 20).Draw(rt, "ops")
		for step := 0; step < ops; step++ {
			idx := rapid.IntRange(0, n-1).Draw(rt, fmt.Sprintf("idx_%d", step))
			if rapid.Bool().Draw(rt, fmt.Sprintf("track_%d", step)) {
				if !h.trackPendingConn(conns[idx]) {
					rt.Fatalf("trackPendingConn returned false before Close")
				}
				tracked[idx] = true
			} else {
				h.untrackPendingConn(conns[idx])
				tracked[idx] = false
			}
		}

		// Optionally race extra goroutines calling trackPendingConn/untrackPendingConn against Close().
		var wg sync.WaitGroup
		var racedConns []*propSpyConn
		var racedTracked []atomic.Bool
		if rapid.Bool().Draw(rt, "concurrentClose") {
			k := rapid.IntRange(1, 4).Draw(rt, "racedN")
			racedConns = make([]*propSpyConn, k)
			racedTracked = make([]atomic.Bool, k)
			for i := 0; i < k; i++ {
				racedConns[i] = &propSpyConn{}
				i := i
				wg.Add(1)
				go func() {
					defer wg.Done()
					if h.trackPendingConn(racedConns[i]) {
						racedTracked[i].Store(true)
					}
				}()
			}
		}

		if err := h.Close(); err != nil {
			rt.Fatalf("hub.Close: %v", err)
		}
		wg.Wait()

		for i, c := range conns {
			if tracked[i] && c.closed.Load() < 1 {
				rt.Fatalf("tracked pending conn %d was NOT closed by hub.Close()", i)
			}
			if !tracked[i] && c.closed.Load() != 0 {
				rt.Fatalf("untracked conn %d was unexpectedly closed by hub.Close()", i)
			}
		}
		for i, c := range racedConns {
			if racedTracked[i].Load() && c.closed.Load() < 1 {
				rt.Fatalf("concurrently tracked conn %d was NOT closed by hub.Close()", i)
			}
		}

		// After Close(), trackPendingConn MUST always return false.
		late := &propSpyConn{}
		if h.trackPendingConn(late) {
			rt.Fatalf("trackPendingConn returned true after hub.Close()")
		}
	})
}
