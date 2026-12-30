package remotenode

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/studio/internal/remote"
)

const (
	directFallbackDialTimeout = 1500 * time.Millisecond
	defaultTSNetWaitTimeout   = 30 * time.Second
	defaultTSNetDialTimeout   = remote.DefaultTSNetDialTimeout
	nodeTSNetStateSubdir      = "tsnet"
	nodeTSNetHostPrefix       = "inferyard-node"
)

type transportTimeoutBudget struct {
	waitConnected time.Duration
	pairConnect   time.Duration
	verifyControl time.Duration
	controlDial   time.Duration
	tunnelDial    time.Duration
}

func timeoutsForTransport(useTSNet bool) transportTimeoutBudget {
	if useTSNet {
		return transportTimeoutBudget{
			waitConnected: defaultTSNetWaitTimeout,
			pairConnect:   defaultTSNetDialTimeout,
			verifyControl: defaultTSNetDialTimeout,
			controlDial:   defaultTSNetDialTimeout,
			tunnelDial:    defaultTSNetDialTimeout,
		}
	}
	return transportTimeoutBudget{
		pairConnect:   defaultJoinConnectTimeout,
		verifyControl: defaultJoinVerifyTimeout,
		tunnelDial:    defaultTunnelDialTimeout,
	}
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

func defaultNodeTSNetHostname() string {
	host, _ := os.Hostname()
	host = strings.Split(strings.TrimSuffix(strings.TrimSpace(host), ".local"), ".")[0]
	if host == "" {
		return nodeTSNetHostPrefix
	}
	return remote.SanitizeTSNetHostname(nodeTSNetHostPrefix+"-"+host, nodeTSNetHostPrefix)
}

func normalizeOptionalHubList(values []string, splitComma bool) ([]string, error) {
	var filtered []string
	for _, raw := range values {
		if splitComma {
			for _, part := range strings.Split(raw, ",") {
				if t := strings.TrimSpace(part); t != "" {
					filtered = append(filtered, t)
				}
			}
		} else if t := strings.TrimSpace(raw); t != "" {
			filtered = append(filtered, t)
		}
	}
	if len(filtered) == 0 {
		return nil, nil
	}
	return normalizeHubList(filtered, false)
}

func BuildClientTLSConfigWithSNI(caPEM, clientCertPEM, clientKeyPEM []byte, hubSNI string) (*tls.Config, error) {
	return catchVal(func() *tls.Config {
		roots := x509.NewCertPool()
		mustErr(roots.AppendCertsFromPEM(caPEM), "invalid CA certificate PEM")
		sni := strings.TrimSpace(hubSNI)
		return &tls.Config{
			MinVersion:         tls.VersionTLS13,
			ServerName:         sni,
			Certificates:       []tls.Certificate{must(tls.X509KeyPair(clientCertPEM, clientKeyPEM))},
			InsecureSkipVerify: true,
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				return verifyPeerCertChain(raw, roots, "", sni)
			},
		}
	})
}

func pairingTLSConfigForTarget(serverHost, expectedCASHA256 string) (*tls.Config, error) {
	pinned, err := NormalizeFingerprint(expectedCASHA256)
	if err != nil {
		return nil, err
	}
	trimmedHost := strings.Trim(strings.TrimSpace(serverHost), "[]")
	sni := remote.HubSNI(pinned)
	if sni == "" {
		return BuildPairingTLSConfig(serverHost, pinned)
	}
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		ServerName:         sni,
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if err := verifyPeerCertChain(raw, nil, pinned, sni); err == nil {
				return nil
			} else if trimmedHost != "" {
				return verifyPeerCertChain(raw, nil, pinned, trimmedHost)
			} else {
				return err
			}
		},
	}, nil
}

type nodeTSNetSession struct {
	backend remote.TSNetBackend
	mu      sync.RWMutex
	status  remote.TSNetStatus
	readyCh chan struct{}
	readyOK bool
	errCh   chan error
	closed  bool
}

func startNodeTSNet(ctx context.Context, stateDir, hostname, controlURL string, factory remote.TSNetBackendFactory, onAuthURL func(string)) (*nodeTSNetSession, error) {
	if factory == nil {
		factory = remote.NewRealTSNetBackend
	}
	normCtrl, err := remote.NormalizeTSNetControlURL(cmp.Or(strings.TrimSpace(controlURL), strings.TrimSpace(os.Getenv(remote.TSNetControlURLEnvVar))))
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(strings.TrimSpace(stateDir), nodeTSNetStateSubdir)
	host := cmp.Or(strings.TrimSpace(hostname), defaultNodeTSNetHostname())
	backend, err := factory(remote.TSNetBackendOptions{
		StateDir:   dir,
		Hostname:   host,
		ControlURL: normCtrl,
		AuthKey:    remote.TSNetAuthKeyFromEnv(),
	})
	if err != nil {
		return nil, err
	}
	sess := &nodeTSNetSession{
		backend: backend,
		status:  remote.TSNetStatus{Enabled: true, State: remote.TSNetStateStarting, Hostname: host, ControlURL: normCtrl},
		readyCh: make(chan struct{}),
		errCh:   make(chan error, 1),
	}
	var lastAuthURL string
	var onceReady sync.Once
	if err := backend.Start(ctx, func(st remote.TSNetStatus) {
		sess.mu.Lock()
		sess.status = st
		notifyURL := ""
		if st.AuthURL != "" && st.AuthURL != lastAuthURL {
			lastAuthURL = st.AuthURL
			notifyURL = st.AuthURL
		}
		sess.mu.Unlock()

		if notifyURL != "" && onAuthURL != nil {
			onAuthURL(notifyURL)
		}
		switch st.State {
		case remote.TSNetStateConnected:
			onceReady.Do(func() {
				sess.mu.Lock()
				sess.readyOK = true
				sess.mu.Unlock()
				close(sess.readyCh)
			})
		case remote.TSNetStateError:
			select {
			case sess.errCh <- errors.New(cmp.Or(st.Error, "embedded Tailscale startup failed")):
			default:
			}
		}
	}); err != nil {
		_ = backend.Close()
		return nil, err
	}
	return sess, nil
}

func (s *nodeTSNetSession) WaitConnected(ctx context.Context) error {
	if s == nil {
		return errors.New("tsnet session not initialized")
	}
	select {
	case <-s.readyCh:
		return nil
	case err := <-s.errCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *nodeTSNetSession) Ready() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.readyOK && !s.closed
}

func (s *nodeTSNetSession) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if s == nil || !s.Ready() {
		return nil, fmt.Errorf("embedded Tailscale is not connected")
	}
	return s.backend.Dial(ctx, network, addr)
}

func (s *nodeTSNetSession) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	return s.backend.Close()
}

func pairingAttemptErrorEntry(hubAddr string, err error) map[string]string {
	reason := "pairing_connection_failed"
	detail := ""
	if pe, ok := errors.AsType[*PairingError](err); ok {
		if pe.Reason != "" {
			reason = pe.Reason
		}
		detail = strings.TrimSpace(pe.Message)
		if detail == "" && pe.Err != nil {
			detail = strings.TrimSpace(pe.Err.Error())
		}
	} else if err != nil {
		detail = strings.TrimSpace(err.Error())
	}
	entry := map[string]string{"hub": hubAddr, "reason": reason}
	if detail != "" && detail != reason {
		entry["detail"] = detail
	}
	return entry
}

func jitteredBackoff(base time.Duration) time.Duration {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return base
	}
	frac := float64(binary.LittleEndian.Uint64(raw[:])%1000) / 1000.0
	return time.Duration(float64(base) * (0.75 + 0.50*frac))
}
