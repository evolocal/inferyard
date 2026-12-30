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

type propIssuedCert struct {
	nodeID string
	serial string
	cert   *x509.Certificate
}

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

		h := &hub{
			ca:             ca,
			listener:       &propStubListener{},
			pairRequests:   make(map[string]*pendingPairing),
			pendingConns:   make(map[net.Conn]struct{}),
			peers:          make(map[string]*controlV2Peer),
			tunnels:        make(map[string]*nodeTunnel),
			pendingStreams: make(map[string]*pendingTunnelStream),
		}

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

		h.mu.Lock()
		h.pairing = nil
		h.mu.Unlock()

		for range 3 {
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

func TestPropControlV2VerifyOnlyPongsWithoutRegisteringOrSuperseding(t *testing.T) {
	th := startTestHub(t)

	liveIssued, err := th.hub.ca.issueNode("node-live")
	must(t, err)
	liveCert, err := tls.X509KeyPair(liveIssued.CertPEM, liveIssued.KeyPEM)
	must(t, err)

	idleIssued, err := th.hub.ca.issueNode("node-idle")
	must(t, err)
	idleCert, err := tls.X509KeyPair(idleIssued.CertPEM, idleIssued.KeyPEM)
	must(t, err)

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
		conn, err := DialControlV2(ctx, th.hub.Addr(), th.clientTLSConfig(&cert))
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

		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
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
		if _, err := ReadControlV2Frame(reader); err == nil || os.IsTimeout(err) {
			rt.Fatalf("expected verify-only probe connection to close after Pong, got err=%v", err)
		}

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
		for step := range steps {
			act := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("act_%d", step))
			nodeID := rapid.SampledFrom(nodePool).Draw(rt, fmt.Sprintf("node_%d", step))

			switch act {
			case 0:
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
				if err := ca.revoke(nodeID); err != nil {
					rt.Fatalf("revoke(%s): %v", nodeID, err)
				}
				revoked[nodeID] = true
				delete(allowedSerial, nodeID)

			default:
				reloaded, err := loadCertificateAuthority(dataDir)
				if err != nil {
					rt.Fatalf("reload loadCertificateAuthority: %v", err)
				}
				ca = reloaded
			}

			checkAllCerts(fmt.Sprintf("step_%d_act_%d", step, act))
		}
	})
}
