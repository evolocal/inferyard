package remote

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockTSNetBackend struct {
	opts TSNetBackendOptions

	mu          sync.Mutex
	onUpdate    func(TSNetStatus)
	ln          net.Listener
	started     bool
	loggedOut   bool
	closed      bool
	startErr    error
	listenErr   error
	logoutCalls int
}

func (b *mockTSNetBackend) Start(_ context.Context, onUpdate func(TSNetStatus)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.startErr != nil {
		return b.startErr
	}
	b.started = true
	b.onUpdate = onUpdate
	return nil
}

func (b *mockTSNetBackend) emit(st TSNetStatus) {
	b.mu.Lock()
	cb := b.onUpdate
	b.mu.Unlock()
	if cb != nil {
		cb(st)
	}
}

func (b *mockTSNetBackend) Listen(network, _ string) (net.Listener, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.listenErr != nil {
		return nil, b.listenErr
	}
	ln, err := net.Listen(network, "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	b.ln = ln
	return ln, nil
}

func (b *mockTSNetBackend) Dial(ctx context.Context, network, _ string) (net.Conn, error) {
	b.mu.Lock()
	ln := b.ln
	b.mu.Unlock()
	if ln == nil {
		return nil, errors.New("mock tsnet listener not active")
	}
	var d net.Dialer
	return d.DialContext(ctx, network, ln.Addr().String())
}

func (b *mockTSNetBackend) Logout(context.Context) error {
	b.mu.Lock()
	b.loggedOut = true
	b.logoutCalls++
	ln := b.ln
	b.ln = nil
	b.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	return b.Close()
}

func (b *mockTSNetBackend) Close() error {
	b.mu.Lock()
	b.closed = true
	ln := b.ln
	b.ln = nil
	b.mu.Unlock()
	if ln != nil {
		return ln.Close()
	}
	return nil
}

func TestTSNetHelpersAndValidation(t *testing.T) {
	if got := SanitizeTSNetHostname("  My_MacBook.Studio 01! ", "fallback"); got != "my-macbook-studio-01" {
		t.Fatalf("SanitizeTSNetHostname = %q", got)
	}
	if got := SanitizeTSNetHostname("!!!", "fallback"); got != "fallback" {
		t.Fatalf("SanitizeTSNetHostname empty fallback = %q", got)
	}
	longHost := SanitizeTSNetHostname(strings.Repeat("ab-", 30), "fallback")
	if len(longHost) > 48 || strings.HasSuffix(longHost, "-") {
		t.Fatalf("SanitizeTSNetHostname length/trim violation: %q", longHost)
	}

	if got, err := NormalizeTSNetControlURL("  "); err != nil || got != "" {
		t.Fatalf("empty control URL: got=%q err=%v", got, err)
	}
	if got, err := NormalizeTSNetControlURL("HTTPS://headscale.example.com:8443/"); err != nil || got != "https://headscale.example.com:8443" {
		t.Fatalf("valid control URL: got=%q err=%v", got, err)
	}
	for _, bad := range []string{"ftp://example.com", "https://user:pass@example.com", "https://bad host.com", "not-a-url"} {
		if _, err := NormalizeTSNetControlURL(bad); err == nil {
			t.Fatalf("expected invalid control URL error for %q", bad)
		}
	}

	fp := strings.Repeat("a1", 32)
	if sni := HubSNI(fp); sni != "hub-a1a1a1a1a1a1a1a1.inferyard.internal" {
		t.Fatalf("HubSNI = %q", sni)
	}
	if sni := HubSNI("short"); sni != "" {
		t.Fatalf("expected empty HubSNI for short fingerprint, got %q", sni)
	}

	t.Setenv(TSNetLegacyAuthKeyEnvVar, "tskey-legacy")
	t.Setenv(TSNetAuthKeyEnvVar, "")
	if got := TSNetAuthKeyFromEnv(); got != "tskey-legacy" {
		t.Fatalf("TSNetAuthKeyFromEnv legacy = %q", got)
	}
	t.Setenv(TSNetAuthKeyEnvVar, "tskey-preferred")
	if got := TSNetAuthKeyFromEnv(); got != "tskey-preferred" {
		t.Fatalf("TSNetAuthKeyFromEnv preferred = %q", got)
	}

	if h := DefaultHubTSNetHostname(fp); !strings.HasPrefix(h, "inferyard-hub") || !strings.Contains(h, "a1a1a1") || len(h) > tsnetMaxHostnameLen {
		t.Fatalf("DefaultHubTSNetHostname = %q", h)
	}
	// Long runner hostnames (e.g. macOS CI VMs) must truncate the host segment
	// rather than dropping the CA fingerprint disambiguation suffix.
	for _, tc := range []struct {
		name    string
		rawHost string
		caSHA   string
		want    string
	}{
		{
			name:    "long_macos_runner_hostname",
			rawHost: "sat12-bq154-24fc0b73-f44c-4dbd-9850-abcdef123456.local",
			caSHA:   fp,
			want:    "inferyard-hub-sat12-bq154-24fc0b73-f44c-4-a1a1a1",
		},
		{
			name:    "dash_at_truncation_boundary",
			rawHost: "very-long-1234567890123456-trailing-more.local",
			caSHA:   fp,
			want:    "inferyard-hub-very-long-1234567890123456-a1a1a1",
		},
		{
			name:    "punctuation_only_hostname",
			rawHost: "!!!.local",
			caSHA:   fp,
			want:    "inferyard-hub-a1a1a1",
		},
		{
			name:    "short_hostname",
			rawHost: "Studio-Mac.local",
			caSHA:   fp,
			want:    "inferyard-hub-studio-mac-a1a1a1",
		},
		{
			name:    "long_hostname_without_ca_suffix",
			rawHost: "sat12-bq154-24fc0b73-f44c-4dbd-9850-abcdef123456.local",
			caSHA:   "",
			want:    "inferyard-hub-sat12-bq154-24fc0b73-f44c-4dbd-985",
		},
	} {
		got := defaultHubTSNetHostnameForHost(tc.rawHost, tc.caSHA)
		if got != tc.want || len(got) > tsnetMaxHostnameLen || strings.HasSuffix(got, "-") || strings.Contains(got, "--") {
			t.Fatalf("%s: defaultHubTSNetHostnameForHost(%q, %q) = %q, want %q", tc.name, tc.rawHost, tc.caSHA, got, tc.want)
		}
	}
}

func TestHubTSNetLifecyclePairingCertSANAndLogout(t *testing.T) {
	var (
		mu       sync.Mutex
		created  []*mockTSNetBackend
		factory  = func(opts TSNetBackendOptions) (TSNetBackend, error) {
			b := &mockTSNetBackend{opts: opts}
			mu.Lock()
			created = append(created, b)
			mu.Unlock()
			return b, nil
		}
	)

	h, err := NewHub(HubConfig{
		DataDir:      t.TempDir(),
		ListenAddr:   "127.0.0.1:0",
		HTTPJoinAddr: "127.0.0.1:0",
		TSNetFactory: factory,
	})
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	if err := h.Start(context.Background()); err != nil {
		t.Fatalf("Hub.Start: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctrl, ok := h.(HubTSNetController)
	if !ok {
		t.Fatalf("Hub does not implement HubTSNetController")
	}
	if st := ctrl.TSNetStatus(); st.State != TSNetStateDisabled {
		t.Fatalf("initial TSNetStatus = %+v, want disabled", st)
	}

	evCh, unsub := h.SubscribeEvents()
	t.Cleanup(unsub)

	waitTSNetEvent := func(want TSNetState) TSNetStatus {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case ev := <-evCh:
				if ev.Type == HubEventTSNetUpdated && ev.TSNet != nil && ev.TSNet.State == want {
					return *ev.TSNet
				}
			case <-deadline:
				t.Fatalf("timed out waiting for tsnet event %q (current=%+v)", want, ctrl.TSNetStatus())
			}
		}
	}

	if err := ctrl.ConfigureTSNet(TSNetConfig{Enabled: true, ControlURL: "https://hs.example.com/"}); err != nil {
		t.Fatalf("ConfigureTSNet enable: %v", err)
	}
	waitTSNetEvent(TSNetStateStarting)

	// Start a pairing session BEFORE tsnet connects to verify ActivePairingSession
	// later populates TSNetCommand on the same code without rotating it (R1-B1).
	preSess, err := h.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	if err != nil || preSess.TSNetCommand != "" {
		t.Fatalf("pre-connect StartPairingSession: sess=%+v err=%v", preSess, err)
	}

	mu.Lock()
	if len(created) != 1 {
		mu.Unlock()
		t.Fatalf("created backends = %d, want 1", len(created))
	}
	backend := created[0]
	mu.Unlock()
	if backend.opts.ControlURL != "https://hs.example.com" {
		t.Fatalf("backend ControlURL = %q, want normalized https://hs.example.com", backend.opts.ControlURL)
	}

	// Idempotent reconfigure must not spawn a second backend.
	if err := ctrl.ConfigureTSNet(TSNetConfig{Enabled: true, ControlURL: "https://hs.example.com"}); err != nil {
		t.Fatalf("idempotent ConfigureTSNet: %v", err)
	}
	mu.Lock()
	if len(created) != 1 {
		mu.Unlock()
		t.Fatalf("idempotent reconfigure created %d backends, want 1", len(created))
	}
	mu.Unlock()

	backend.emit(TSNetStatus{
		Enabled: true,
		State:   TSNetStateNeedsLogin,
		AuthURL: "https://login.tailscale.com/a/hub-login",
	})
	loginSt := waitTSNetEvent(TSNetStateNeedsLogin)
	if loginSt.AuthURL != "https://login.tailscale.com/a/hub-login" {
		t.Fatalf("unexpected AuthURL: %+v", loginSt)
	}

	backend.emit(TSNetStatus{
		Enabled:     true,
		State:       TSNetStateConnected,
		IPv4:        "100.64.0.42",
		DNSName:     "inferyard-hub.tail.ts.net",
		Account:     "alice@example.com",
		TailnetName: "example.ts.net",
	})
	connSt := waitTSNetEvent(TSNetStateConnected)
	if connSt.IPv4 != "100.64.0.42" || connSt.ListenAddr == "" {
		t.Fatalf("connected status missing IPv4/ListenAddr: %+v", connSt)
	}
	liveSess, ok := h.ActivePairingSession()
	if !ok || liveSess.Code != preSess.Code || !strings.Contains(liveSess.TSNetCommand, "--tsnet-control-url https://hs.example.com") {
		t.Fatalf("ActivePairingSession did not dynamically populate TSNetCommand on original code: ok=%v sess=%+v", ok, liveSess)
	}

	// Verify server certificate carries HubID SAN + tsnet IPv4 + tsnet DNSName.
	rawHub := h.(*hub)
	cert, err := rawHub.currentServerCertificate()
	if err != nil {
		t.Fatalf("currentServerCertificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	wantSNI := HubSNI(h.CASha256())
	hasSNI, hasDNS, hasIP := false, false, false
	for _, dns := range leaf.DNSNames {
		if dns == wantSNI {
			hasSNI = true
		}
		if dns == "inferyard-hub.tail.ts.net" {
			hasDNS = true
		}
	}
	for _, ip := range leaf.IPAddresses {
		if ip.String() == "100.64.0.42" {
			hasIP = true
		}
	}
	if !hasSNI || !hasDNS || !hasIP {
		t.Fatalf("server cert SANs missing expected entries: dns=%v ips=%v wantSNI=%q", leaf.DNSNames, leaf.IPAddresses, wantSNI)
	}

	// Pairing session must include TSNetAddrs and TSNetCommand with --tsnet and --tsnet-control-url.
	sess, err := h.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	if sess.HubSNI != wantSNI {
		t.Fatalf("sess.HubSNI = %q, want %q", sess.HubSNI, wantSNI)
	}
	if len(sess.TSNetAddrs) == 0 || !strings.HasPrefix(sess.TSNetAddrs[0], "100.64.0.42:") {
		t.Fatalf("sess.TSNetAddrs = %v", sess.TSNetAddrs)
	}
	for _, wantPart := range []string{"inferyardd node join", "--tsnet", "--hub 100.64.0.42:", "--ca-sha256 " + h.CASha256(), "--tsnet-control-url https://hs.example.com"} {
		if !strings.Contains(sess.TSNetCommand, wantPart) {
			t.Fatalf("sess.TSNetCommand = %q, missing %q", sess.TSNetCommand, wantPart)
		}
	}

	// Logout must stop backend, close listener, and emit disabled status.
	if err := ctrl.LogoutTSNet(context.Background()); err != nil {
		t.Fatalf("LogoutTSNet: %v", err)
	}
	waitTSNetEvent(TSNetStateDisabled)
	backend.mu.Lock()
	loggedOut := backend.loggedOut && backend.closed
	backend.mu.Unlock()
	if !loggedOut {
		t.Fatalf("expected backend Logout and Close to be invoked")
	}
	if st := ctrl.TSNetStatus(); st.State != TSNetStateDisabled || st.ControlURL != "https://hs.example.com" {
		t.Fatalf("status after logout = %+v, want disabled with preserved ControlURL", st)
	}
}

func TestHubTSNetConfigureErrorTransitionsToErrorState(t *testing.T) {
	wantErr := errors.New("tsnet init boom")
	h, err := NewHub(HubConfig{
		DataDir:      t.TempDir(),
		ListenAddr:   "127.0.0.1:0",
		HTTPJoinAddr: "127.0.0.1:0",
		TSNetFactory: func(TSNetBackendOptions) (TSNetBackend, error) {
			return nil, wantErr
		},
	})
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	if err := h.Start(context.Background()); err != nil {
		t.Fatalf("Hub.Start: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctrl := h.(HubTSNetController)
	if err := ctrl.ConfigureTSNet(TSNetConfig{Enabled: true}); !errors.Is(err, wantErr) {
		t.Fatalf("ConfigureTSNet err = %v, want %v", err, wantErr)
	}
	st := ctrl.TSNetStatus()
	if st.State != TSNetStateError || !strings.Contains(st.Error, "tsnet init boom") {
		t.Fatalf("unexpected error TSNetStatus: %+v", st)
	}
}

func TestHubTSNetDoesNotPolluteHTTPInstallersAndAllowsRetryAndSafeShutdown(t *testing.T) {
	t.Run("http_installers_keep_host_candidates", func(t *testing.T) {
		b := &mockTSNetBackend{}
		h, err := NewHub(HubConfig{
			DataDir:        t.TempDir(),
			ListenAddr:     "127.0.0.1:0",
			HTTPJoinAddr:   "127.0.0.1:0",
			CandidateHosts: []string{"127.0.0.1"},
			TSNetFactory:   func(TSNetBackendOptions) (TSNetBackend, error) { return b, nil },
		})
		if err != nil {
			t.Fatalf("NewHub: %v", err)
		}
		if err := h.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = h.Close() })

		ctrl := h.(HubTSNetController)
		if err := ctrl.ConfigureTSNet(TSNetConfig{Enabled: true}); err != nil {
			t.Fatalf("ConfigureTSNet: %v", err)
		}
		b.emit(TSNetStatus{Enabled: true, State: TSNetStateConnected, IPv4: "100.64.0.10", DNSName: "hub.tail.ts.net"})

		sess, err := h.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
		if err != nil {
			t.Fatalf("StartPairingSession: %v", err)
		}
		if !strings.Contains(sess.UnixCommand, "http://127.0.0.1:") || !strings.Contains(sess.WindowsCommand, "http://127.0.0.1:") {
			t.Fatalf("HTTP installer must use host interface, got unix=%q win=%q", sess.UnixCommand, sess.WindowsCommand)
		}
		if strings.Contains(sess.UnixCommand, "100.64.0.10") || sess.TSNetCommand == "" {
			t.Fatalf("tsnet address leaked into HTTP installer or missing TSNetCommand: unix=%q tsnet=%q", sess.UnixCommand, sess.TSNetCommand)
		}
	})

	t.Run("retry_restarts_backend_after_listen_error", func(t *testing.T) {
		var (
			mu       sync.Mutex
			backends []*mockTSNetBackend
		)
		h, err := NewHub(HubConfig{
			DataDir:      t.TempDir(),
			ListenAddr:   "127.0.0.1:0",
			HTTPJoinAddr: "127.0.0.1:0",
			TSNetFactory: func(TSNetBackendOptions) (TSNetBackend, error) {
				b := &mockTSNetBackend{}
				mu.Lock()
				backends = append(backends, b)
				mu.Unlock()
				return b, nil
			},
		})
		if err != nil {
			t.Fatalf("NewHub: %v", err)
		}
		if err := h.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = h.Close() })

		ctrl := h.(HubTSNetController)
		if err := ctrl.ConfigureTSNet(TSNetConfig{Enabled: true}); err != nil {
			t.Fatalf("initial ConfigureTSNet: %v", err)
		}
		mu.Lock()
		first := backends[0]
		mu.Unlock()
		first.listenErr = errors.New("temporary listen failure")
		first.emit(TSNetStatus{Enabled: true, State: TSNetStateConnected, IPv4: "100.64.0.10"})
		if st := ctrl.TSNetStatus(); st.State != TSNetStateError {
			t.Fatalf("expected error state after listen failure, got %+v", st)
		}
		if err := ctrl.ConfigureTSNet(TSNetConfig{Enabled: true}); err != nil {
			t.Fatalf("retry ConfigureTSNet: %v", err)
		}
		if st := ctrl.TSNetStatus(); st.State == TSNetStateError {
			t.Fatalf("retry left tsnet in error state: %+v", st)
		}
		mu.Lock()
		count := len(backends)
		second := backends[len(backends)-1]
		mu.Unlock()
		if count != 2 {
			t.Fatalf("expected retry to create fresh backend, got %d", count)
		}
		second.emit(TSNetStatus{Enabled: true, State: TSNetStateConnected, IPv4: "100.64.0.10"})
		if st := ctrl.TSNetStatus(); st.State != TSNetStateConnected {
			t.Fatalf("expected connected after retry, got %+v", st)
		}
	})

	t.Run("close_waits_for_inflight_start", func(t *testing.T) {
		b := &blockingStartBackend{
			entered:  make(chan struct{}),
			release:  make(chan struct{}),
			finished: make(chan struct{}),
			overlap:  make(chan struct{}, 1),
		}
		h, err := NewHub(HubConfig{
			DataDir:      t.TempDir(),
			ListenAddr:   "127.0.0.1:0",
			HTTPJoinAddr: "127.0.0.1:0",
			TSNetFactory: func(TSNetBackendOptions) (TSNetBackend, error) { return b, nil },
		})
		if err != nil {
			t.Fatalf("NewHub: %v", err)
		}
		if err := h.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		cfgDone := make(chan struct{})
		go func() {
			defer close(cfgDone)
			_ = h.(HubTSNetController).ConfigureTSNet(TSNetConfig{Enabled: true})
		}()
		<-b.entered
		closeDone := make(chan struct{})
		go func() {
			defer close(closeDone)
			_ = h.Close()
		}()
		select {
		case <-b.overlap:
			t.Fatalf("Close overlapped with in-flight Start")
		case <-time.After(150 * time.Millisecond):
		}
		close(b.release)
		<-cfgDone
		<-closeDone
	})
}

type blockingStartBackend struct {
	mockTSNetBackend
	entered, release, finished, overlap chan struct{}
}

func (b *blockingStartBackend) Start(ctx context.Context, cb func(TSNetStatus)) error {
	close(b.entered)
	defer close(b.finished)
	<-b.release
	return b.mockTSNetBackend.Start(ctx, cb)
}

func (b *blockingStartBackend) Close() error {
	select {
	case <-b.finished:
	default:
		select {
		case b.overlap <- struct{}{}:
		default:
		}
	}
	return b.mockTSNetBackend.Close()
}
