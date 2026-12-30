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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

type crossDERPProfile struct {
	authConnectDelay time.Duration
	coldDialDelay    time.Duration
	warmDialDelay    time.Duration
	oneWayLatency    time.Duration
	stallServerTLS   bool
}

type latencyConn struct {
	net.Conn
	oneWay    time.Duration
	mu        sync.Mutex
	writeDead time.Time
	wakeCh    chan struct{}
	closedCh  chan struct{}
	closeOnce sync.Once
}

func newLatencyConn(inner net.Conn, oneWay time.Duration) *latencyConn {
	return &latencyConn{
		Conn:     inner,
		oneWay:   oneWay,
		wakeCh:   make(chan struct{}),
		closedCh: make(chan struct{}),
	}
}

func (c *latencyConn) bumpWakeLocked() {
	close(c.wakeCh)
	c.wakeCh = make(chan struct{})
}

func (c *latencyConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.writeDead = t
	c.bumpWakeLocked()
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *latencyConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.writeDead = t
	c.bumpWakeLocked()
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(t)
}

func (c *latencyConn) Write(p []byte) (int, error) {
	if c.oneWay > 0 {
		target := time.Now().Add(c.oneWay)
		for {
			c.mu.Lock()
			dead, wake := c.writeDead, c.wakeCh
			c.mu.Unlock()
			now := time.Now()
			if !dead.IsZero() && !dead.After(now) {
				return 0, os.ErrDeadlineExceeded
			}
			waitUntil := target
			if !dead.IsZero() && dead.Before(waitUntil) {
				waitUntil = dead
			}
			rem := waitUntil.Sub(now)
			if rem <= 0 {
				if !dead.IsZero() && !dead.After(time.Now()) {
					return 0, os.ErrDeadlineExceeded
				}
				break
			}
			timer := time.NewTimer(rem)
			select {
			case <-timer.C:
			case <-wake:
				timer.Stop()
			case <-c.closedCh:
				timer.Stop()
				return 0, net.ErrClosed
			}
		}
	}
	return c.Conn.Write(p)
}

func (c *latencyConn) Close() error {
	c.closeOnce.Do(func() { close(c.closedCh) })
	return c.Conn.Close()
}

type syntheticTSNetHub struct {
	caCertPEM     []byte
	caCert        *x509.Certificate
	caKey         ed25519.PrivateKey
	caSHA256      string
	serverTLS     *tls.Config
	hubAddr       string
	nodeID        string
	mu            sync.Mutex
	conns         []net.Conn
	wg            sync.WaitGroup
	pairCount     atomic.Int32
	verifyCount   atomic.Int32
	controlCount  atomic.Int32
	tunnelCount   atomic.Int32
	onControlConn func(conn *tls.Conn, reader *bufio.Reader)
	onTunnelConn  func(conn *tls.Conn)
}

func newSyntheticTSNetHub(t *testing.T, hubAddr string) *syntheticTSNetHub {
	t.Helper()
	now := time.Now()
	caPub, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "InferYard Synthetic Test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, caPub, caPriv)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	spki := sha256.Sum256(caCert.RawSubjectPublicKeyInfo)
	caSHA256 := hex.EncodeToString(spki[:])
	sni := remote.HubSNI(caSHA256)

	srvPub, srvPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "InferYard Synthetic Hub"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{sni},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, srvPub, caPriv)
	if err != nil {
		t.Fatalf("create server cert: %v", err)
	}
	srvTLS := tls.Certificate{Certificate: [][]byte{srvDER, caDER}, PrivateKey: srvPriv}
	return &syntheticTSNetHub{
		caCertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		caCert:    caCert,
		caKey:     caPriv,
		caSHA256:  caSHA256,
		serverTLS: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			ClientAuth:   tls.RequestClientCert,
			Certificates: []tls.Certificate{srvTLS},
		},
		hubAddr: hubAddr,
		nodeID:  "node-derp-test-1",
	}
}

func (h *syntheticTSNetHub) issueClientCert(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()
	now := time.Now()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: h.nodeID},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, h.caCert, pub, h.caKey)
	if err != nil {
		t.Fatalf("create client cert: %v", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal client key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
}

func (h *syntheticTSNetHub) trackConn(c net.Conn) {
	h.mu.Lock()
	h.conns = append(h.conns, c)
	h.mu.Unlock()
}

func (h *syntheticTSNetHub) closeAll() {
	h.mu.Lock()
	conns := append([]net.Conn(nil), h.conns...)
	h.conns = nil
	h.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	h.wg.Wait()
}

func (h *syntheticTSNetHub) serveConn(t *testing.T, raw net.Conn, stallTLS bool) {
	h.trackConn(raw)
	h.wg.Go(func() {
		defer func() { _ = raw.Close() }()
		if stallTLS {
			_, _ = io.Copy(io.Discard, raw)
			return
		}
		tlsConn := tls.Server(raw, h.serverTLS)
		if err := tlsConn.Handshake(); err != nil {
			return
		}
		reader := bufio.NewReaderSize(tlsConn, 16*1024)
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		switch trimmed := strings.TrimSpace(line); {
		case trimmed == remote.HandshakePairPrefix:
			h.pairCount.Add(1)
			if _, err := reader.ReadString('\n'); err != nil {
				return
			}
			certPEM, keyPEM := h.issueClientCert(t)
			resp := PairingResponse{
				OK:            true,
				Decision:      string(remote.PairingApprove),
				NodeID:        h.nodeID,
				CACertPEM:     string(h.caCertPEM),
				ClientCertPEM: string(certPEM),
				ClientKeyPEM:  string(keyPEM),
				HubAddrs:      []string{h.hubAddr},
				HubSNI:        remote.HubSNI(h.caSHA256),
				TSNet:         &remote.TSNetRouteConfig{Enabled: true, HubAddrs: []string{h.hubAddr}},
			}
			rawResp, _ := json.Marshal(resp)
			_, _ = tlsConn.Write(append(rawResp, '\n'))
		case trimmed == remote.HandshakeControlV2Prefix:
			frame, err := remote.ReadControlV2Frame(reader)
			if err != nil || frame.Type != remote.ControlV2FrameHello {
				return
			}
			var hello remote.ControlV2Hello
			if json.Unmarshal(frame.Data, &hello) != nil {
				return
			}
			if hello.VerifyOnly {
				h.verifyCount.Add(1)
				if ping, err := remote.ReadControlV2Frame(reader); err == nil && ping.Type == remote.ControlV2FramePing {
					_ = remote.WriteControlV2Frame(tlsConn, remote.ControlV2Frame{Type: remote.ControlV2FramePong})
				}
				return
			}
			h.controlCount.Add(1)
			if h.onControlConn != nil {
				h.onControlConn(tlsConn, reader)
			}
		case strings.HasPrefix(trimmed, remote.HandshakeTunnelPrefix):
			h.tunnelCount.Add(1)
			if h.onTunnelConn != nil {
				h.onTunnelConn(tlsConn)
			}
		}
	})
}

type faultInjectedTSNetBackend struct {
	t         *testing.T
	hub       *syntheticTSNetHub
	profile   crossDERPProfile
	dialCount atomic.Int32
	closedCh  chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

func (b *faultInjectedTSNetBackend) Start(ctx context.Context, onUpdate func(remote.TSNetStatus)) error {
	b.wg.Go(func() {
		if b.profile.authConnectDelay > 0 {
			timer := time.NewTimer(b.profile.authConnectDelay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return
			case <-b.closedCh:
				timer.Stop()
				return
			}
		}
		onUpdate(remote.TSNetStatus{Enabled: true, State: remote.TSNetStateConnected, IPv4: "100.64.99.2"})
	})
	return nil
}

func (b *faultInjectedTSNetBackend) Listen(string, string) (net.Listener, error) {
	return nil, errors.New("node backend cannot listen")
}

func (b *faultInjectedTSNetBackend) Dial(ctx context.Context, _, _ string) (net.Conn, error) {
	attempt := b.dialCount.Add(1)
	delay := b.profile.coldDialDelay
	if attempt > 1 && b.profile.warmDialDelay > 0 {
		delay = b.profile.warmDialDelay
	}
	if delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-b.closedCh:
			timer.Stop()
			return nil, net.ErrClosed
		}
	}
	cliRaw, srvRaw := net.Pipe()
	cliConn := newLatencyConn(cliRaw, b.profile.oneWayLatency)
	srvConn := newLatencyConn(srvRaw, b.profile.oneWayLatency)
	b.hub.serveConn(b.t, srvConn, b.profile.stallServerTLS)
	return cliConn, nil
}

func (b *faultInjectedTSNetBackend) Logout(context.Context) error { return b.Close() }

func (b *faultInjectedTSNetBackend) Close() error {
	b.closeOnce.Do(func() { close(b.closedCh) })
	b.wg.Wait()
	return nil
}
