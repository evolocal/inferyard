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
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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
	value, err := NewHub(HubConfig{
		DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", HTTPJoinAddr: "127.0.0.1:0",
		CandidateHosts: []string{"127.0.0.1", "localhost"}, CLIVersion: "1.2.3",
	})
	must(t, err)
	h := value.(*hub)
	must(t, h.Start(context.Background()))
	events, unsubscribe := h.SubscribeEvents()
	t.Cleanup(func() { unsubscribe(); _ = h.Close() })
	return &testHub{hub: h, events: events}
}

func (h *testHub) waitEvent(t *testing.T, eventType HubEventType) HubEvent {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case event := <-h.events:
			if event.Type == eventType {
				return event
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", eventType)
		}
	}
}

func (h *testHub) dialTLS(t *testing.T, certificate *tls.Certificate) (*tls.Conn, *bufio.Reader) {
	t.Helper()
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: h.hub.ca.pool, ServerName: "localhost"}
	if certificate != nil {
		cfg.Certificates = []tls.Certificate{*certificate}
	}
	conn, err := tls.Dial("tcp", h.hub.Addr(), cfg)
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn, bufio.NewReader(conn)
}

func (h *testHub) beginPairing(t *testing.T) (PairingSession, *tls.Conn, *bufio.Reader, PairingRequest) {
	t.Helper()
	return h.beginPairingWithTTL(t, time.Minute)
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

func decodePairingResponse(t *testing.T, reader *bufio.Reader) pairingResponse {
	t.Helper()
	line, err := readWireLine(reader, MaxControlLineBytes)
	must(t, err)
	var response pairingResponse
	must(t, json.Unmarshal(line, &response))
	return response
}

func approvePairing(t *testing.T, h *testHub) (pairingResponse, tls.Certificate) {
	t.Helper()
	_, _, reader, request := h.beginPairing(t)
	credentials, err := h.hub.DecidePairing(PairingDecision{
		RequestID: request.RequestID, Option: PairingApprove, DisplayName: "Cloud GPU",
	})
	must(t, err)
	response := decodePairingResponse(t, reader)
	if !response.OK || response.NodeID != credentials.NodeID || response.CertSerial != credentials.CertSerial {
		t.Fatalf("unexpected pairing response: %+v", response)
	}
	certificate, err := tls.X509KeyPair([]byte(response.ClientCertPEM), []byte(response.ClientKeyPEM))
	must(t, err)
	return response, certificate
}

func (h *testHub) assertControlRejected(t *testing.T, cert *tls.Certificate, msg string) {
	t.Helper()
	conn, _ := h.dialTLS(t, cert)
	_, _ = io.WriteString(conn, HandshakeControlV2Prefix+"\n")
	helloData, _ := json.Marshal(ControlV2Hello{ProtocolVersion: ProtocolVersionV2})
	_ = WriteControlV2Frame(conn, ControlV2Frame{Type: ControlV2FrameHello, Data: helloData})
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := ReadControlV2Frame(conn); err == nil {
		t.Fatal(msg)
	}
}

func TestPairingApproveControlRPCAndRevoke(t *testing.T) {
	h := startTestHub(t)
	session, conn, reader, request := h.beginPairing(t)
	if session.Code != request.Code || session.FormattedCode != request.FormattedCode {
		t.Fatal("pairing code mismatch")
	}
	if len(session.CandidateAddrs) == 0 || !strings.Contains(session.JoinScriptUnix, "inferyardd-v") ||
		!strings.Contains(session.JoinScriptUnix, "SHA256SUMS") || !strings.Contains(session.JoinScriptUnix, "node join") ||
		!strings.Contains(session.JoinScriptWin, "$Hubs") || !strings.Contains(session.JoinScriptWin, "inferyardd-v") ||
		!strings.Contains(session.JoinScriptWin, "SHA256SUMS") || !strings.Contains(session.JoinScriptWin, "node join") ||
		strings.Contains(session.JoinScriptUnix, "astral.sh") || strings.Contains(session.JoinScriptWin, "astral.sh") ||
		strings.Contains(session.JoinScriptUnix, "UV") || strings.Contains(session.JoinScriptWin, "UV") {
		t.Fatal("incomplete or legacy join scripts")
	}
	resp, err := http.Get(fmt.Sprintf("http://%s/join/%s", h.hub.HTTPJoinAddr(), session.Code))
	must(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), session.Code) {
		t.Fatalf("join HTTP status=%d body=%s", resp.StatusCode, body)
	}
	if _, err := h.hub.DecidePairing(PairingDecision{RequestID: request.RequestID, Option: "yes"}); !errors.Is(err, ErrInvalidOption) {
		t.Fatalf("invalid option error = %v", err)
	}
	credentials, err := h.hub.DecidePairing(PairingDecision{RequestID: request.RequestID, Option: PairingApprove})
	must(t, err)
	pairResp := decodePairingResponse(t, reader)
	cert, err := tls.X509KeyPair([]byte(pairResp.ClientCertPEM), []byte(pairResp.ClientKeyPEM))
	must(t, err)
	if pairResp.NodeID != credentials.NodeID || pairResp.CACertPEM == "" || len(pairResp.HubAddrs) == 0 {
		t.Fatalf("bad credentials: %+v", pairResp)
	}
	_ = conn.Close()
	v2 := startV2TestNode(t, h, cert, ControlV2Hello{
		NodePeerInfo:    NodePeerInfo{NodeID: credentials.NodeID, Hostname: "gpu-node", Platform: "linux/amd64"},
		ProtocolVersion: ProtocolVersionV2,
	}, "")
	defer v2.close()
	if event := h.waitEvent(t, HubEventPeerConnected); event.NodeID != credentials.NodeID {
		t.Fatalf("connected node = %q, want %q", event.NodeID, credentials.NodeID)
	}
	peer, ok := h.hub.Peer(credentials.NodeID)
	if !ok {
		t.Fatal("peer not registered")
	}
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			var res map[string]int
			if err := peer.Call(context.Background(), "echo", map[string]int{"value": index}, &res); err != nil || res["value"] != index {
				t.Errorf("RPC %d: result=%v err=%v", index, res, err)
			}
		}(i)
	}
	wg.Wait()
	var rpcErr *RPCError
	if err := peer.Call(context.Background(), "fail", nil, nil); !errors.As(err, &rpcErr) || rpcErr.Code != "bad_request" {
		t.Fatalf("RPC error = %v", err)
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := peer.Call(cancelCtx, "echo", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled RPC error = %v", err)
	}
	must(t, h.hub.RevokeNode(credentials.NodeID))
	h.waitEvent(t, HubEventPeerDisconnected)
	<-v2.done
	if peer.Connected() {
		t.Fatal("revoked peer remains connected")
	}
	h.assertControlRejected(t, &cert, "revoked certificate was accepted")
	if _, ok := h.hub.Peer(credentials.NodeID); ok {
		t.Fatal("revoked v2 reconnect registered peer")
	}
	if _, ok := h.hub.ActivePairingSession(); ok {
		t.Fatal("approved pairing code was not consumed")
	}
}

func TestPairingRejectAndExpiry(t *testing.T) {
	h := startTestHub(t)
	_, _, reader, request := h.beginPairing(t)
	if _, err := h.hub.DecidePairing(PairingDecision{RequestID: request.RequestID, Option: PairingReject}); !errors.Is(err, ErrPairingRejected) {
		t.Fatal(err)
	}
	if resp := decodePairingResponse(t, reader); resp.OK || resp.Decision != string(PairingReject) || resp.Error != "pair_rejected" {
		t.Fatalf("reject response = %+v", resp)
	}
	session, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: 20 * time.Millisecond})
	must(t, err)
	time.Sleep(30 * time.Millisecond)
	if _, ok := h.hub.ActivePairingSession(); ok {
		t.Fatal("expired session remained active")
	}
	respHTTP, err := http.Get(fmt.Sprintf("http://%s/join/%s", h.hub.HTTPJoinAddr(), session.Code))
	must(t, err)
	_ = respHTTP.Body.Close()
	if respHTTP.StatusCode != http.StatusNotFound {
		t.Fatalf("expired join status = %d", respHTTP.StatusCode)
	}
}

func TestServerChainMatchesSPKIFingerprint(t *testing.T) {
	h := startTestHub(t)
	conn, err := tls.Dial("tcp", h.hub.Addr(), &tls.Config{
		MinVersion: tls.VersionTLS13, InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) != 2 {
				return fmt.Errorf("certificate chain length = %d", len(rawCerts))
			}
			root, err := x509.ParseCertificate(rawCerts[1])
			if err != nil {
				return err
			}
			if digest := sha256.Sum256(root.RawSubjectPublicKeyInfo); hex.EncodeToString(digest[:]) != h.hub.CASha256() {
				return fmt.Errorf("CA fingerprint mismatch")
			}
			return nil
		},
	})
	must(t, err)
	_ = conn.Close()
}

func TestControlRequiresClientCertificate(t *testing.T) {
	startTestHub(t).assertControlRejected(t, nil, "unauthenticated control connection accepted")
}

func issueAndParseNodeCert(t *testing.T, ca *certificateAuthority, nodeID string) *x509.Certificate {
	t.Helper()
	issued, err := ca.issueNode(nodeID)
	must(t, err)
	block, _ := pem.Decode(issued.CertPEM)
	cert, err := x509.ParseCertificate(block.Bytes)
	must(t, err)
	return cert
}

func TestCAPersistsKeyAndRevocations(t *testing.T) {
	dataDir := t.TempDir()
	first, err := loadCertificateAuthority(dataDir)
	must(t, err)
	fingerprint := first.sha256()
	cert := issueAndParseNodeCert(t, first, "node-test")
	_, err = first.verifyPeer([]*x509.Certificate{cert})
	must(t, err)
	must(t, first.revoke("node-test"))
	if _, err := first.verifyPeer([]*x509.Certificate{cert}); err == nil {
		t.Fatal("revoked certificate verified")
	}

	second, err := loadCertificateAuthority(dataDir)
	must(t, err)
	if second.sha256() != fingerprint {
		t.Fatal("CA changed after reload")
	}
	if _, err := second.verifyPeer([]*x509.Certificate{cert}); err == nil {
		t.Fatal("revocation was not persisted")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dataDir, "ca", "root-key.pem"))
		must(t, err)
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("key mode = %o", info.Mode().Perm())
		}
	}

	reCert := issueAndParseNodeCert(t, second, "node-test")
	_, err = second.verifyPeer([]*x509.Certificate{reCert})
	must(t, err)
	if _, err := second.verifyPeer([]*x509.Certificate{cert}); err == nil {
		t.Fatal("old revoked cert verified after re-issue")
	}

	third, err := loadCertificateAuthority(dataDir)
	must(t, err)
	_, err = third.verifyPeer([]*x509.Certificate{reCert})
	must(t, err)
	if _, err := third.verifyPeer([]*x509.Certificate{cert}); err == nil {
		t.Fatal("old revoked cert verified after reload")
	}
	must(t, third.revoke("node-test"))
	if _, err := third.verifyPeer([]*x509.Certificate{reCert}); err == nil {
		t.Fatal("re-revoked cert still verified")
	}
}
