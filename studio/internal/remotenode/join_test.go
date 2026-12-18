package remotenode

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

func startLoopbackHubForJoin(t *testing.T, disableUDP bool) (remote.Hub, <-chan remote.HubEvent) {
	t.Helper()
	cfg := remote.HubConfig{
		DataDir:        t.TempDir(),
		ListenAddr:     "127.0.0.1:0",
		TunnelPortMin:  18400,
		TunnelPortMax:  18420,
		CandidateHosts: []string{"127.0.0.1"},
	}
	if disableUDP {
		cfg.UDPJoinAddr = "127.0.0.1:99999"
	}
	hub, err := remote.NewHub(cfg)
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	if err := hub.Start(context.Background()); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	events, unsub := hub.SubscribeEvents()
	t.Cleanup(unsub)
	return hub, events
}

func approveNextPairingAsync(
	t *testing.T, hub remote.Hub, events <-chan remote.HubEvent, option remote.PairingOption,
) <-chan remote.PairingRequest {
	t.Helper()
	reqCh := make(chan remote.PairingRequest, 1)
	go func() {
		ev := waitHubEvent(t, events, remote.HubEventPairingRequested)
		if ev.Pairing != nil {
			reqCh <- *ev.Pairing
			_, _ = hub.DecidePairing(remote.PairingDecision{
				RequestID:   ev.Pairing.RequestID,
				Option:      option,
				DisplayName: "Go-Joined-Node",
			})
		}
	}()
	return reqCh
}

func TestJoinPairingApprovalPersistsRestrictedCredentials(t *testing.T) {
	hub, events := startLoopbackHubForJoin(t, false)
	session, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	reqCh := approveNextPairingAsync(t, hub, events, remote.PairingApprove)

	stateDir := filepath.Join(t.TempDir(), "node-state")
	result, err := Join(context.Background(), JoinOptions{
		Code:        session.FormattedCode,
		Hubs:        []string{hub.Addr()},
		CASha256:    hub.CASha256(),
		StateDir:    stateDir,
		NoAutostart: true,
		CLIVersion:  "0.0.50",
	})
	if err != nil {
		t.Fatalf("Join failed: %v", err)
	}
	req := <-reqCh
	if req.Code != session.Code || req.CLIVersion != "0.0.50" || req.Platform != runtime.GOOS+"/"+runtime.GOARCH {
		t.Fatalf("unexpected PairingRequest received by Hub: %+v", req)
	}
	if result.NodeID == "" || result.StateDir != stateDir || result.Autostart.Mode != "none" {
		t.Fatalf("unexpected JoinResult: %+v", result)
	}

	rawCfg, err := os.ReadFile(filepath.Join(stateDir, configFileName))
	if err != nil {
		t.Fatalf("read agent_config.json: %v", err)
	}
	textCfg := string(rawCfg)
	if strings.Contains(textCfg, "client_key_pem") || strings.Contains(textCfg, "python_executable") {
		t.Fatalf("agent_config.json must not contain private key or python_executable:\n%s", textCfg)
	}
	if !strings.Contains(textCfg, `"allowed_tunnel_ports": []`) {
		t.Fatalf("agent_config.json missing empty allowed_tunnel_ports:\n%s", textCfg)
	}
	if runtime.GOOS != "windows" {
		dirInfo, _ := os.Stat(stateDir)
		keyInfo, _ := os.Stat(filepath.Join(stateDir, clientKeyFileName))
		if dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("stateDir perm = %o, want 0700", dirInfo.Mode().Perm())
		}
		if keyInfo.Mode().Perm() != 0o600 {
			t.Fatalf("client.key perm = %o, want 0600", keyInfo.Mode().Perm())
		}
	}

	// Verify saved credentials load cleanly and connect to Hub over Control v2.
	agent, err := NewAgent(AgentOptions{StateDir: stateDir, CLIVersion: "0.0.50"})
	if err != nil {
		t.Fatalf("NewAgent after Join: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = agent.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitHubEvent(t, events, remote.HubEventPeerConnected)
}

func TestJoinZeroIPUDPDiscoveryWithCodeOnly(t *testing.T) {
	hub, events := startLoopbackHubForJoin(t, false)
	session, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	_, udpPort, err := ParseHubAddr(hub.Addr())
	if err != nil {
		t.Fatalf("ParseHubAddr: %v", err)
	}
	reqCh := approveNextPairingAsync(t, hub, events, remote.PairingApprove)

	stateDir := filepath.Join(t.TempDir(), "lan-node")
	autostartDir := filepath.Join(t.TempDir(), "launch-agents")
	var recordedCmds [][]string
	uid := 501
	mgr := &AutostartManager{
		StateDir:    stateDir,
		GOOS:        "darwin",
		Directories: map[string]string{"launch_agents": autostartDir},
		UID:         &uid,
		Runner: func(_ context.Context, argv []string) ([]byte, error) {
			recordedCmds = append(recordedCmds, slices.Clone(argv))
			return nil, nil
		},
	}

	result, err := Join(context.Background(), JoinOptions{
		Code:             session.FormattedCode,
		StateDir:         stateDir,
		DiscoverPort:     udpPort,
		InferyarddBin:    "/opt/inferyard/inferyardd",
		AutostartManager: mgr,
	})
	if err != nil {
		t.Fatalf("zero-IP Join failed: %v", err)
	}
	<-reqCh
	if result.NodeID == "" || result.Autostart.Mode != "launch_agent" {
		t.Fatalf("unexpected zero-IP JoinResult: %+v", result)
	}
	if marker, ok := readAutostartMarkerMap(nil, stateDir); !ok || stringField(marker, "mode") != "launch_agent" {
		t.Fatalf("expected autostart record in remote-agent.db, got ok=%v %+v", ok, marker)
	}
	if len(recordedCmds) != 2 || recordedCmds[0][0] != "launchctl" || recordedCmds[1][1] != "bootstrap" {
		t.Fatalf("unexpected launchctl calls: %#v", recordedCmds)
	}
}

func TestJoinPairingRejectionNeverWritesCredentials(t *testing.T) {
	hub, events := startLoopbackHubForJoin(t, false)
	session, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	approveNextPairingAsync(t, hub, events, remote.PairingReject)

	stateDir := filepath.Join(t.TempDir(), "rejected")
	_, err = Join(context.Background(), JoinOptions{
		Code:        session.Code,
		Hubs:        []string{hub.Addr()},
		CASha256:    hub.CASha256(),
		StateDir:    stateDir,
		NoAutostart: true,
	})
	var pe *PairingError
	if !errors.As(err, &pe) || pe.Reason != "pair_rejected" {
		t.Fatalf("expected PairingError(pair_rejected), got %v", err)
	}
	if _, statErr := os.Stat(stateDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("rejected pairing must not create stateDir, statErr=%v", statErr)
	}
}

type testCertBundle struct {
	caCert     *x509.Certificate
	caKey      ed25519.PrivateKey
	caPEM      string
	caSPKIHex  string
	leafCert   *x509.Certificate
	leafKey    ed25519.PrivateKey
	leafPEM    string
	leafKeyPEM string
	tlsCert    tls.Certificate
}

func makeTestCertBundle(t *testing.T, signedByCA bool, sanIP string) testCertBundle {
	t.Helper()
	caPub, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test Root CA"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, caPub, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	caDigest := sha256.Sum256(caCert.RawSubjectPublicKeyInfo)

	leafPub, leafPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "node-test"},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IPAddresses:  []net.IP{net.ParseIP(sanIP)},
	}
	signerCert, signerKey := caCert, caPriv
	if !signedByCA {
		signerCert, signerKey = leafTmpl, leafPriv
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, signerCert, leafPub, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	leafCert, _ := x509.ParseCertificate(leafDER)
	leafKeyDER, _ := x509.MarshalPKCS8PrivateKey(leafPriv)
	return testCertBundle{
		caCert:     caCert,
		caKey:      caPriv,
		caPEM:      string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})),
		caSPKIHex:  hex.EncodeToString(caDigest[:]),
		leafCert:   leafCert,
		leafKey:    leafPriv,
		leafPEM:    string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})),
		leafKeyPEM: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: leafKeyDER})),
		tlsCert:    tls.Certificate{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafPriv},
	}
}

func TestJoinRejectsWrongPinUnrelatedLeafAndWrongSANBeforeSendingCode(t *testing.T) {
	// 1. Wrong CA pin against real Hub.
	hub, _ := startLoopbackHubForJoin(t, false)
	session, _ := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: time.Minute})
	_, err := Join(context.Background(), JoinOptions{
		Code:        session.Code,
		Hubs:        []string{hub.Addr()},
		CASha256:    strings.Repeat("0", 64),
		StateDir:    filepath.Join(t.TempDir(), "wrong-pin"),
		NoAutostart: true,
		Timeout:     2 * time.Second,
	})
	var pe *PairingError
	if !errors.As(err, &pe) || pe.Reason != "pairing_connection_failed" {
		t.Fatalf("expected pairing_connection_failed on wrong CA pin, got %v", err)
	}
	if pending := hub.PendingPairingRequests(); len(pending) != 0 {
		t.Fatalf("wrong CA pin must not send code to Hub, got pending=%+v", pending)
	}

	// 2. Unrelated self-signed leaf bundled with pinned CA cert (MITM attempt).
	// 3. Valid CA-signed leaf but wrong SAN IP (10.0.0.99 != 127.0.0.1).
	for _, tc := range []struct {
		name       string
		signedByCA bool
		sanIP      string
	}{
		{"unrelated_leaf", false, "127.0.0.1"},
		{"wrong_san_ip", true, "10.0.0.99"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle := makeTestCertBundle(t, tc.signedByCA, tc.sanIP)
			ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
				MinVersion:   tls.VersionTLS13,
				Certificates: []tls.Certificate{bundle.tlsCert},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()

			var receivedBytes []byte
			var mu sync.Mutex
			done := make(chan struct{})
			go func() {
				defer close(done)
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
				buf, _ := io.ReadAll(conn)
				mu.Lock()
				receivedBytes = buf
				mu.Unlock()
			}()

			_, err = Join(context.Background(), JoinOptions{
				Code:        "839204",
				Hubs:        []string{ln.Addr().String()},
				CASha256:    bundle.caSPKIHex,
				StateDir:    filepath.Join(t.TempDir(), tc.name),
				NoAutostart: true,
				Timeout:     2 * time.Second,
			})
			_ = ln.Close()
			<-done
			if err == nil {
				t.Fatalf("expected TLS verification failure for %s", tc.name)
			}
			mu.Lock()
			gotLen := len(receivedBytes)
			mu.Unlock()
			if gotLen != 0 {
				t.Fatalf("%s transmitted %d bytes before failing pin/SAN verification", tc.name, gotLen)
			}
		})
	}
}

func TestJoinRollsBackCredentialsWhenControlV2VerifyFails(t *testing.T) {
	bundle := makeTestCertBundle(t, true, "127.0.0.1")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{bundle.tlsCert},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		// First connection: approve pairing.
		conn1, err := ln.Accept()
		if err != nil {
			return
		}
		reader := bufio.NewReader(conn1)
		_, _ = reader.ReadBytes('\n') // INFERYARD_PAIR 1
		_, _ = reader.ReadBytes('\n') // hello
		resp := PairingResponse{
			OK:            true,
			Decision:      string(remote.PairingApprove),
			NodeID:        "node-rollback-test",
			CACertPEM:     bundle.caPEM,
			ClientCertPEM: bundle.leafPEM,
			ClientKeyPEM:  bundle.leafKeyPEM,
			HubAddrs:      []string{ln.Addr().String()},
		}
		raw, _ := json.Marshal(resp)
		_, _ = conn1.Write(append(raw, '\n'))
		_ = conn1.Close()

		// Second connection (Control v2 verify): immediately drop without pong!
		conn2, err := ln.Accept()
		if err == nil {
			_ = conn2.Close()
		}
	}()

	stateDir := filepath.Join(t.TempDir(), "rollback-state")
	_, err = Join(context.Background(), JoinOptions{
		Code:          "839204",
		Hubs:          []string{ln.Addr().String()},
		CASha256:      bundle.caSPKIHex,
		StateDir:      stateDir,
		NoAutostart:   true,
		Timeout:       3 * time.Second,
		VerifyTimeout: 2 * time.Second,
	})
	_ = ln.Close()
	<-done

	var pe *PairingError
	if !errors.As(err, &pe) || pe.Reason != "paired_hub_verification_failed" {
		t.Fatalf("expected paired_hub_verification_failed, got %v", err)
	}
	for _, name := range secretCredentialNames {
		if _, statErr := os.Lstat(filepath.Join(stateDir, name)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected %s rolled back after verify failure, statErr=%v", name, statErr)
		}
	}
}
