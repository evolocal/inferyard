package remotenode

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"inferyard/studio/internal/remote"
	"pgregory.net/rapid"
)

type propFakeTSNetBackend struct {
	onStart func(ctx context.Context, emit func(remote.TSNetStatus))
	onDial  func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (b *propFakeTSNetBackend) Start(ctx context.Context, onUpdate func(remote.TSNetStatus)) error {
	if b.onStart != nil {
		go b.onStart(ctx, onUpdate)
	}
	return nil
}
func (b *propFakeTSNetBackend) Listen(string, string) (net.Listener, error) { return nil, errors.New("unused") }
func (b *propFakeTSNetBackend) Dial(ctx context.Context, n, a string) (net.Conn, error) {
	return pick(b.onDial != nil, func() (net.Conn, error) { return b.onDial(ctx, n, a) }, func() (net.Conn, error) { return nil, errors.New("unused") })()
}
func (b *propFakeTSNetBackend) Logout(context.Context) error { return nil }
func (b *propFakeTSNetBackend) Close() error                 { return nil }

type propTLSMaterial struct {
	caCertPEM, clientCertPEM, clientKeyPEM []byte
	caSHA256                               string
	serverTLS, clientTLS                   *tls.Config
}

func propOK[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func propRecvTimeout[T any](rt *rapid.T, ch <-chan T, d time.Duration, what string) T {
	select {
	case v := <-ch:
		return v
	case <-time.After(d):
		rt.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func propIssueCert(t *testing.T, serial int64, tmpl, parent *x509.Certificate, signer ed25519.PrivateKey) (*x509.Certificate, []byte, []byte, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl.SerialNumber, tmpl.NotBefore, tmpl.NotAfter = big.NewInt(serial), time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	if parent == nil {
		parent, signer = tmpl, priv
	}
	der := propOK(x509.CreateCertificate(rand.Reader, tmpl, parent, pub, signer))
	cert := propOK(x509.ParseCertificate(der))
	keyDER := propOK(x509.MarshalPKCS8PrivateKey(priv))
	return cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), priv
}

func buildPropTLSMaterial(t *testing.T, hubHost string) propTLSMaterial {
	t.Helper()
	caCert, caPEM, _, caPriv := propIssueCert(t, 1, &x509.Certificate{
		Subject: pkix.Name{CommonName: "prop-ca"}, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, BasicConstraintsValid: true, IsCA: true,
	}, nil, nil)
	spki := sha256.Sum256(caCert.RawSubjectPublicKeyInfo)
	caSHA, ips := hex.EncodeToString(spki[:]), []net.IP{net.ParseIP("127.0.0.1")}
	sni := remote.HubSNI(caSHA)
	if ip := net.ParseIP(hubHost); ip != nil {
		ips = append(ips, ip)
	}
	_, srvPEM, srvKeyPEM, _ := propIssueCert(t, 2, &x509.Certificate{
		Subject: pkix.Name{CommonName: sni}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"localhost", sni}, IPAddresses: ips,
	}, caCert, caPriv)
	_, cliPEM, cliKeyPEM, _ := propIssueCert(t, 3, &x509.Certificate{
		Subject: pkix.Name{CommonName: "node-prop"}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, caCert, caPriv)
	srvCert := propOK(tls.X509KeyPair(append(append([]byte(nil), srvPEM...), caPEM...), srvKeyPEM))
	cliCert := propOK(tls.X509KeyPair(cliPEM, cliKeyPEM))
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	return propTLSMaterial{
		caCertPEM: caPEM, clientCertPEM: cliPEM, clientKeyPEM: cliKeyPEM, caSHA256: caSHA,
		serverTLS: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{srvCert}, ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven},
		clientTLS: &tls.Config{MinVersion: tls.VersionTLS13, ServerName: "localhost", RootCAs: pool, Certificates: []tls.Certificate{cliCert}},
	}
}

func propPairingResponse(mat propTLSMaterial, hubAddr string) PairingResponse {
	return PairingResponse{
		OK: true, Decision: string(remote.PairingApprove), NodeID: "node-prop",
		CACertPEM: string(mat.caCertPEM), ClientCertPEM: string(mat.clientCertPEM), ClientKeyPEM: string(mat.clientKeyPEM),
		CertSerial: "3", CertFingerprint: "fp-prop", HubAddrs: []string{hubAddr},
		TSNet: &remote.TSNetRouteConfig{Enabled: true, HubAddrs: []string{hubAddr}},
	}
}

func TestPropG79JoinTSNetWaitErrorClassification(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		stateDir := t.TempDir()
		code := fmt.Sprintf("%06d", rapid.IntRange(0, 999999).Draw(rt, "code"))
		hubAddr := fmt.Sprintf("100.64.%d.%d:%d", rapid.IntRange(1, 250).Draw(rt, "o3"), rapid.IntRange(1, 250).Draw(rt, "o4"), rapid.IntRange(10000, 60000).Draw(rt, "p"))
		caSHA, mode := rapid.StringMatching(`[0-9a-f]{64}`).Draw(rt, "caSHA"), rapid.IntRange(0, 2).Draw(rt, "mode")
		errMsg := "auth-" + rapid.StringMatching(`[a-z0-9_-]{3,24}`).Draw(rt, "errMsg")

		synctest.Test(t, func(st *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			backend := &propFakeTSNetBackend{onStart: func(_ context.Context, emit func(remote.TSNetStatus)) {
				if mode == 0 {
					emit(remote.TSNetStatus{Enabled: true, State: remote.TSNetStateError, Error: errMsg})
					return
				}
				emit(remote.TSNetStatus{Enabled: true, State: remote.TSNetStateStarting})
				if mode == 2 {
					time.Sleep(50 * time.Millisecond)
					cancel()
				}
			}}
			_, err := Join(ctx, JoinOptions{
				Code: code, Hubs: []string{hubAddr}, CASha256: caSHA, StateDir: stateDir, NoAutostart: true, UseTSNet: true, Timeout: 2 * time.Second,
				TSNetFactory: func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) { return backend, nil },
			})
			var pe *PairingError
			if !errors.As(err, &pe) {
				st.Fatalf("expected *PairingError, got %T: %v", err, err)
			}
			if mode == 0 && (pe.Reason != "tsnet_login_failed" || !strings.Contains(pe.Error(), errMsg)) {
				st.Fatalf("backend error = (%q, %q), want tsnet_login_failed containing %q", pe.Reason, pe.Error(), errMsg)
			}
			if mode != 0 && pe.Reason != "tsnet_login_timeout" {
				st.Fatalf("mode=%d reason = %q, want tsnet_login_timeout", mode, pe.Reason)
			}
		})
	})
}

func TestPropG56UpgradeFetchSanitizationAndPrimaryError(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ver := fmt.Sprintf("%d.%d.%d", rapid.IntRange(1, 9).Draw(rt, "maj"), rapid.IntRange(0, 20).Draw(rt, "min"), rapid.IntRange(0, 20).Draw(rt, "pat"))
		op1, op2 := rapid.SampledFrom([]string{"Get", "Head", ""}).Draw(rt, "op1"), rapid.SampledFrom([]string{"Get", "Head", ""}).Draw(rt, "op2")
		host1, host2 := "cdn1-"+rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "h1")+".example.com", "cdn2-"+rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "h2")+".example.com"
		secPath1, secPath2 := "privpath-"+rapid.StringMatching(`[a-z0-9]{6,12}`).Draw(rt, "sp1"), "privpath-"+rapid.StringMatching(`[a-z0-9]{6,12}`).Draw(rt, "sp2")
		secTok1, secTok2 := "tok-"+rapid.StringMatching(`[A-Za-z0-9]{8,16}`).Draw(rt, "st1"), "sig-"+rapid.StringMatching(`[A-Za-z0-9]{8,16}`).Draw(rt, "st2")
		cause1, cause2 := "primary-"+rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "c1"), "fallback-"+rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "c2")
		nested, checksumPrimary := rapid.Bool().Draw(rt, "nested"), rapid.Bool().Draw(rt, "checksumPrimary")

		assetName := fmt.Sprintf("inferyardd-v%s-%s-%s%s", ver, runtime.GOOS, runtime.GOARCH, pick(runtime.GOOS == "windows", ".exe", ""))
		a := &Agent{opts: AgentOptions{UpgradeFetcher: func(_ context.Context, rawURL, _ string) ([]byte, error) {
			if strings.HasPrefix(rawURL, officialPrimaryReleaseBaseURL) {
				if checksumPrimary {
					return pick(strings.HasSuffix(rawURL, "/SHA256SUMS"), []byte(strings.Repeat("a", 64)+"  "+assetName+"\n"), []byte("wrong-bin")), nil
				}
				var inner error = errors.New(cause1)
				if nested {
					inner = &url.Error{Op: "Dial", URL: "https://" + host1 + "/" + secPath1 + "?nested=" + secTok1, Err: inner}
				}
				return nil, &url.Error{Op: op1, URL: "https://" + host1 + "/" + secPath1 + "?token=" + secTok1, Err: inner}
			}
			return nil, &url.Error{Op: op2, URL: "https://" + host2 + "/" + secPath2 + "?sig=" + secTok2, Err: errors.New(cause2)}
		}}}

		_, rpcErr := catchRPC(func() []byte { return a.reqVerifiedUpgradeBinary(context.Background(), ver, "") })
		wantCode := pick(checksumPrimary, "runtime_checksum_mismatch", "cli_upgrade_failed")
		if rpcErr == nil || rpcErr.Code != wantCode {
			rt.Fatalf("rpcErr = %+v, want code %q", rpcErr, wantCode)
		}
		for _, secret := range []string{secPath1, secPath2, secTok1, secTok2, "token=", "sig=", "nested="} {
			if strings.Contains(rpcErr.Message, secret) {
				rt.Fatalf("upgrade error leaked %q in %q", secret, rpcErr.Message)
			}
		}
		if !strings.Contains(rpcErr.Message, host2) || !strings.Contains(rpcErr.Message, cause2) {
			rt.Fatalf("missing fallback host/cause in %q", rpcErr.Message)
		}
		if checksumPrimary && !strings.Contains(rpcErr.Message, "SHA-256 mismatch") {
			rt.Fatalf("missing primary checksum mismatch in %q", rpcErr.Message)
		}
		if !checksumPrimary && (!strings.Contains(rpcErr.Message, host1) || !strings.Contains(rpcErr.Message, cause1)) {
			rt.Fatalf("missing primary host/cause in %q", rpcErr.Message)
		}
	})
}

func TestPropB84549eAgentTunnelHalfCloseAndCancel(t *testing.T) {
	mat := buildPropTLSMaterial(t, "127.0.0.1")
	hubLn := propOK(tls.Listen("tcp", "127.0.0.1:0", mat.serverTLS))
	defer hubLn.Close()
	backendLn := propOK(net.Listen("tcp", "127.0.0.1:0"))
	defer backendLn.Close()
	backendPort := backendLn.Addr().(*net.TCPAddr).Port

	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.IntRange(0, 2).Draw(rt, "mode")
		reqBytes, respBytes, ackBytes := rapid.SliceOfN(rapid.Byte(), 1, 2048).Draw(rt, "req"), rapid.SliceOfN(rapid.Byte(), 1, 4096).Draw(rt, "resp"), rapid.SliceOfN(rapid.Byte(), 1, 512).Draw(rt, "ack")

		tracker := &tunnelTracker{
			receipts: &ReceiptStore{allowedPorts: map[int]struct{}{backendPort: {}}}, tlsConfig: mat.clientTLS,
			dialTimeout: 3 * time.Second, conns: map[net.Conn]struct{}{}, portActive: map[int]int{}, portOpened: map[int]int{},
		}
		backendSawEOF, backendAckCh, hubConnCh := make(chan []byte, 1), make(chan []byte, 1), make(chan *tls.Conn, 1)
		releaseBackend, backendDone := make(chan struct{}), make(chan struct{})
		var relOnce sync.Once
		release := func() { relOnce.Do(func() { close(releaseBackend) }) }
		defer release()

		go func() {
			defer close(backendDone)
			c, err := backendLn.Accept()
			if err != nil {
				return
			}
			tcp := c.(*net.TCPConn)
			defer tcp.Close()
			if mode == 1 {
				var lb [4]byte
				if _, err := io.ReadFull(tcp, lb[:]); err != nil {
					return
				}
				if _, err := io.ReadFull(tcp, make([]byte, binary.BigEndian.Uint32(lb[:]))); err != nil {
					return
				}
				_, _ = tcp.Write(respBytes)
				_ = tcp.CloseWrite()
				ack, _ := io.ReadAll(tcp)
				backendAckCh <- ack
				return
			}
			got, _ := io.ReadAll(tcp)
			backendSawEOF <- got
			<-releaseBackend
			if mode == 0 {
				_, _ = tcp.Write(respBytes)
			}
		}()
		go func() {
			if c, err := hubLn.Accept(); err == nil {
				tc := c.(*tls.Conn)
				if _, err := bufio.NewReader(tc).ReadString('\n'); err == nil {
					hubConnCh <- tc
					return
				}
				_ = tc.Close()
			}
		}()

		runCtx, runCancel := context.WithCancel(context.Background())
		defer runCancel()
		tracker.handleOpen(runCtx, nil, hubLn.Addr().String(), remote.ControlV2Frame{
			Type: remote.ControlV2FrameOpenTunnel, StreamID: "stream-prop", TargetPort: backendPort, ServiceID: "svc-prop",
		})
		hubConn := propRecvTimeout(rt, hubConnCh, 3*time.Second, "agent tunnel dial")
		defer hubConn.Close()

		if mode == 1 {
			var lb [4]byte
			binary.BigEndian.PutUint32(lb[:], uint32(len(reqBytes)))
			if _, err := hubConn.Write(append(lb[:], reqBytes...)); err != nil {
				rt.Fatalf("hub write: %v", err)
			}
			_ = hubConn.SetReadDeadline(time.Now().Add(3 * time.Second))
			if gotResp, err := io.ReadAll(hubConn); err != nil || !bytes.Equal(gotResp, respBytes) {
				rt.Fatalf("server-first resp mismatch: len=%d want=%d err=%v", len(gotResp), len(respBytes), err)
			}
			time.Sleep(4 * time.Millisecond)
			_, _ = hubConn.Write(ackBytes)
			_ = hubConn.Close()
			gotAck := propRecvTimeout(rt, backendAckCh, 3*time.Second, "client ack after server half-close")
			release()
			<-backendDone
			tracker.wg.Wait()
			if !bytes.Equal(gotAck, ackBytes) {
				rt.Fatalf("ack mismatch: len=%d want=%d", len(gotAck), len(ackBytes))
			}
			return
		}
		if _, err := hubConn.Write(reqBytes); err != nil || hubConn.CloseWrite() != nil {
			rt.Fatalf("hub write/CloseWrite failed")
		}
		if gotReq := propRecvTimeout(rt, backendSawEOF, 3*time.Second, "client half-close EOF"); !bytes.Equal(gotReq, reqBytes) {
			rt.Fatalf("req mismatch: got %d want %d", len(gotReq), len(reqBytes))
		}
		if mode == 2 {
			runCancel()
			waitDone := make(chan struct{})
			go func() { tracker.wg.Wait(); close(waitDone) }()
			_ = propRecvTimeout(rt, waitDone, 2*time.Second, "handleOpen exit on ctx cancel")
			release()
			<-backendDone
			return
		}
		time.Sleep(4 * time.Millisecond)
		if active, _ := tracker.portStats(backendPort); active != 1 {
			rt.Fatalf("agent closed half-closed tunnel prematurely: active=%d want 1", active)
		}
		release()
		_ = hubConn.SetReadDeadline(time.Now().Add(3 * time.Second))
		gotResp, err := io.ReadAll(hubConn)
		<-backendDone
		tracker.wg.Wait()
		if err != nil || !bytes.Equal(gotResp, respBytes) {
			rt.Fatalf("client-first resp mismatch: len=%d want=%d err=%v", len(gotResp), len(respBytes), err)
		}
	})
}

func servePropPairOrVerify(sEnd net.Conn, mat propTLSMaterial, hubAddr string) {
	srv := tls.Server(sEnd, mat.serverTLS)
	defer srv.Close()
	if srv.Handshake() != nil {
		return
	}
	r := bufio.NewReader(srv)
	line, err := r.ReadString('\n')
	if err != nil {
		return
	}
	switch strings.TrimSpace(line) {
	case remote.HandshakePairPrefix:
		_, _ = r.ReadString('\n')
		resp, _ := json.Marshal(propPairingResponse(mat, hubAddr))
		_, _ = srv.Write(append(resp, '\n'))
	case remote.HandshakeControlV2Prefix:
		if _, err := remote.ReadControlV2Frame(r); err == nil {
			if ping, err := remote.ReadControlV2Frame(r); err == nil {
				_ = remote.WriteControlV2Frame(srv, remote.ControlV2Frame{Type: remote.ControlV2FramePong, RequestID: ping.RequestID, Data: ping.Data})
			}
		}
	}
}

func TestPropG23RemotenodeTSNetTimeoutsAndAttemptErrors(t *testing.T) {
	const hubHost, hubAddr = "100.64.88.1", "100.64.88.1:48860"
	mat := buildPropTLSMaterial(t, hubHost)

	rapid.Check(t, func(rt *rapid.T) {
		stateDir := t.TempDir()
		code := fmt.Sprintf("%06d", rapid.IntRange(0, 999999).Draw(rt, "code"))
		useOverride, fullSurvival := rapid.Bool().Draw(rt, "useOverride"), rapid.Bool().Draw(rt, "fullSurvival")
		overrideDur := time.Duration(rapid.IntRange(2, 18).Draw(rt, "ovrSec")) * time.Second
		dialErrCause := "derp-err-" + rapid.StringMatching(`[a-z0-9]{4,12}`).Draw(rt, "cause")
		coldDelay, verifyDelay := time.Duration(rapid.IntRange(6, 24).Draw(rt, "coldSec"))*time.Second, time.Duration(rapid.IntRange(16, 24).Draw(rt, "verifySec"))*time.Second

		synctest.Test(t, func(st *testing.T) {
			var dialNum int
			var observedBudget time.Duration
			var srvWG sync.WaitGroup
			backend := &propFakeTSNetBackend{
				onStart: func(_ context.Context, emit func(remote.TSNetStatus)) {
					emit(remote.TSNetStatus{Enabled: true, State: remote.TSNetStateConnected, IPv4: "100.64.88.2"})
				},
				onDial: func(ctx context.Context, _, _ string) (net.Conn, error) {
					if !fullSurvival {
						if dl, ok := ctx.Deadline(); ok {
							observedBudget = time.Until(dl)
						}
						return nil, errors.New(dialErrCause)
					}
					dialNum++
					timer := time.NewTimer(pick(dialNum >= 2, verifyDelay, coldDelay))
					select {
					case <-timer.C:
					case <-ctx.Done():
						timer.Stop()
						return nil, ctx.Err()
					}
					cEnd, sEnd := net.Pipe()
					srvWG.Go(func() { servePropPairOrVerify(sEnd, mat, hubAddr) })
					return cEnd, nil
				},
			}
			opts := JoinOptions{
				Code: code, Hubs: []string{hubAddr}, CASha256: mat.caSHA256, StateDir: stateDir, NoAutostart: true, UseTSNet: true, Timeout: 90 * time.Second,
				TSNetFactory: func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) { return backend, nil },
			}
			if !fullSurvival && useOverride {
				opts.ConnectTimeout = overrideDur
			}
			res, err := Join(context.Background(), opts)
			srvWG.Wait()
			if fullSurvival {
				if err != nil || res.NodeID != "node-prop" {
					st.Fatalf("tsnet Join cold=%v verify=%v failed: res=%+v err=%v", coldDelay, verifyDelay, res, err)
				}
				return
			}
			var pe *PairingError
			if !errors.As(err, &pe) || pe.Reason != "pairing_connection_failed" {
				st.Fatalf("expected pairing_connection_failed, got %v", err)
			}
			if !useOverride && observedBudget < 29*time.Second {
				st.Fatalf("tsnet pairConnect budget = %v, want >= 29s", observedBudget)
			}
			if useOverride && (observedBudget < overrideDur-time.Second || observedBudget > overrideDur+time.Second) {
				st.Fatalf("explicit ConnectTimeout budget = %v, want ~%v", observedBudget, overrideDur)
			}
			var entries []map[string]string
			if jErr := json.Unmarshal([]byte(pe.Message), &entries); jErr != nil || len(entries) != 1 || entries[0]["hub"] != hubAddr || !strings.Contains(entries[0]["detail"], "dial:") || !strings.Contains(entries[0]["detail"], dialErrCause) {
				st.Fatalf("pairing error missing dial detail: %q", pe.Message)
			}
		})
	})

	stateDir := t.TempDir()
	_ = propOK(SavePairing(stateDir, propPairingResponse(mat, hubAddr), mat.caSHA256, "none"))
	localLn := propOK(net.Listen("tcp", "127.0.0.1:0"))
	defer localLn.Close()
	go func() {
		for c, err := localLn.Accept(); err == nil; c, err = localLn.Accept() {
			_ = c.Close()
		}
	}()
	localPort := localLn.Addr().(*net.TCPAddr).Port

	rapid.Check(t, func(rt *rapid.T) {
		override := pick(rapid.Bool().Draw(rt, "ovrTun"), time.Duration(rapid.IntRange(2, 18).Draw(rt, "tunSec"))*time.Second, time.Duration(0))
		agent := propOK(NewAgent(AgentOptions{StateDir: stateDir, TunnelDialTimeout: override}))
		defer agent.Close()
		agent.receipts.allowedPorts = map[int]struct{}{localPort: {}}
		gotBudget := make(chan time.Duration, 1)
		agent.tunnels.handleOpen(context.Background(), func(ctx context.Context, _, _ string) (net.Conn, error) {
			if dl, ok := ctx.Deadline(); ok {
				gotBudget <- time.Until(dl)
			}
			return nil, errors.New("stop")
		}, hubAddr, remote.ControlV2Frame{Type: remote.ControlV2FrameOpenTunnel, StreamID: "stream-budget", TargetPort: localPort, ServiceID: "svc-budget"})
		agent.tunnels.wg.Wait()
		b := propRecvTimeout(rt, gotBudget, time.Second, "dialFn invocation")
		if override == 0 && b < 28*time.Second {
			rt.Fatalf("tsnet tunnel dial budget = %v, want >= 28s", b)
		}
		if override > 0 && (b < override-time.Second || b > override+time.Second) {
			rt.Fatalf("explicit tunnel dial budget = %v, want ~%v", b, override)
		}
	})
}
