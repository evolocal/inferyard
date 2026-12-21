package remote

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/tsnet"
)

const (
	RouteKindLAN       = "lan"
	RouteKindTailscale = "tailscale"
	RouteKindDirect    = "direct"

	TSNetAuthKeyEnvVar        = "INFERYARD_TS_AUTHKEY"
	TSNetLegacyAuthKeyEnvVar  = "TS_AUTHKEY"
	TSNetControlURLEnvVar     = "INFERYARD_TS_CONTROL_URL"
	tsnetStateSubdir          = "tsnet"
	tsnetDefaultHubHostPrefix = "inferyard-hub"
	tsnetMaxHostnameLen       = 48
)

type TSNetState string

const (
	TSNetStateDisabled   TSNetState = "disabled"
	TSNetStateStarting   TSNetState = "starting"
	TSNetStateNeedsLogin TSNetState = "needs_login"
	TSNetStateConnected  TSNetState = "connected"
	TSNetStateError      TSNetState = "error"
)

type TSNetConfig struct {
	Enabled    bool   `json:"enabled"`
	Hostname   string `json:"hostname,omitempty"`
	ControlURL string `json:"control_url,omitempty"`
}

type TSNetStatus struct {
	Enabled     bool       `json:"enabled"`
	State       TSNetState `json:"state"`
	AuthURL     string     `json:"auth_url,omitempty"`
	IPv4        string     `json:"ipv4,omitempty"`
	DNSName     string     `json:"dns_name,omitempty"`
	TailnetName string     `json:"tailnet_name,omitempty"`
	Account     string     `json:"account,omitempty"`
	Hostname    string     `json:"hostname,omitempty"`
	ControlURL  string     `json:"control_url,omitempty"`
	ListenAddr  string     `json:"listen_addr,omitempty"`
	Error       string     `json:"error,omitempty"`
}

type TSNetRouteConfig struct {
	Enabled    bool     `json:"enabled"`
	HubAddrs   []string `json:"hub_addrs,omitempty"`
	ControlURL string   `json:"control_url,omitempty"`
}

// HubTSNetController is implemented by *hub to manage its embedded Tailscale
// listener without breaking minimal test stubs implementing Hub.
type HubTSNetController interface {
	ConfigureTSNet(cfg TSNetConfig) error
	TSNetStatus() TSNetStatus
	LogoutTSNet(ctx context.Context) error
}

type TSNetBackendOptions struct {
	StateDir   string
	Hostname   string
	ControlURL string
	AuthKey    string
	Ephemeral  bool
}

type TSNetBackend interface {
	Start(ctx context.Context, onUpdate func(TSNetStatus)) error
	Listen(network, addr string) (net.Listener, error)
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
	Logout(ctx context.Context) error
	Close() error
}

type TSNetBackendFactory func(opts TSNetBackendOptions) (TSNetBackend, error)

// SanitizeTSNetHostname normalizes a Tailscale MagicDNS hostname label.
func SanitizeTSNetHostname(raw, fallback string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || r == '.' || unicode.IsSpace(r):
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= tsnetMaxHostnameLen {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return fallback
	}
	return out
}

// NormalizeTSNetControlURL validates an optional custom control server URL
// (empty means the official Tailscale control plane; non-empty supports Headscale).
func NormalizeTSNetControlURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, " \t\r\n\x00") {
		return "", fmt.Errorf("invalid Tailscale control URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("invalid Tailscale control URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", fmt.Errorf("Tailscale control URL scheme must be https or http")
	}
	u.Scheme = scheme
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// TSNetAuthKeyFromEnv reads an optional non-interactive auth key from the
// environment (never passed as a CLI flag so it never leaks into shell history).
func TSNetAuthKeyFromEnv() string {
	if v := strings.TrimSpace(os.Getenv(TSNetAuthKeyEnvVar)); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(TSNetLegacyAuthKeyEnvVar))
}

// DefaultHubTSNetHostname derives a stable, readable Tailscale hostname for a Hub.
func DefaultHubTSNetHostname(caSHA256 string) string {
	host, _ := os.Hostname()
	return defaultHubTSNetHostnameForHost(host, caSHA256)
}

func defaultHubTSNetHostnameForHost(rawHost, caSHA256 string) string {
	prefix := tsnetDefaultHubHostPrefix
	suffix := ""
	if cleaned := strings.ToLower(strings.TrimSpace(caSHA256)); len(cleaned) >= 6 {
		suffix = SanitizeTSNetHostname(cleaned[:6], "")
	}
	host := strings.Split(strings.TrimSuffix(strings.TrimSpace(rawHost), ".local"), ".")[0]
	host = SanitizeTSNetHostname(host, "")
	maxHostLen := tsnetMaxHostnameLen - len(prefix) - 1
	if suffix != "" {
		maxHostLen -= 1 + len(suffix)
	}
	if maxHostLen <= 0 {
		host = ""
	} else if len(host) > maxHostLen {
		host = strings.Trim(host[:maxHostLen], "-")
	}
	base := prefix
	if host != "" {
		base += "-" + host
	}
	if suffix != "" {
		base += "-" + suffix
	}
	return SanitizeTSNetHostname(base, prefix)
}

type realTSNetBackend struct {
	opts       TSNetBackendOptions
	srv        *tsnet.Server
	opMu       sync.Mutex
	mu         sync.Mutex
	lc         *local.Client
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	closed     bool
	started    bool
	srvStarted bool
	loginSent  bool
}

// NewRealTSNetBackend constructs the production embedded tailscale.com/tsnet backend.
func NewRealTSNetBackend(opts TSNetBackendOptions) (TSNetBackend, error) {
	dir := strings.TrimSpace(opts.StateDir)
	if dir == "" {
		return nil, fmt.Errorf("tsnet state directory is required")
	}
	controlURL, err := NormalizeTSNetControlURL(opts.ControlURL)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create tsnet state dir: %w", err)
	}
	opts.StateDir = dir
	opts.ControlURL = controlURL
	opts.Hostname = SanitizeTSNetHostname(opts.Hostname, tsnetDefaultHubHostPrefix)
	logf := func(string, ...any) {}
	if strings.TrimSpace(os.Getenv("INFERYARD_TS_DEBUG")) == "1" {
		logf = func(format string, args ...any) {
			_, _ = fmt.Fprintf(os.Stderr, "[tsnet] "+format+"\n", args...)
		}
	}
	srv := &tsnet.Server{
		Dir:        opts.StateDir,
		Hostname:   opts.Hostname,
		ControlURL: opts.ControlURL,
		AuthKey:    strings.TrimSpace(opts.AuthKey),
		Ephemeral:  opts.Ephemeral,
		Logf:       logf,
		UserLogf:   logf,
	}
	return &realTSNetBackend{opts: opts, srv: srv}, nil
}

func (b *realTSNetBackend) Start(ctx context.Context, onUpdate func(TSNetStatus)) error {
	b.opMu.Lock()
	defer b.opMu.Unlock()

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return fmt.Errorf("tsnet backend closed")
	}
	if b.started {
		b.mu.Unlock()
		return nil
	}
	b.started = true
	b.mu.Unlock()

	if err := b.srv.Start(); err != nil {
		b.mu.Lock()
		b.started = false
		b.mu.Unlock()
		return err
	}
	lc, err := b.srv.LocalClient()
	if err != nil {
		_ = b.srv.Close()
		b.mu.Lock()
		b.started = false
		b.mu.Unlock()
		return err
	}
	watchCtx, cancel := context.WithCancel(ctx)
	b.mu.Lock()
	b.srvStarted = true
	b.lc = lc
	b.cancel = cancel
	b.mu.Unlock()

	emit := func(st TSNetStatus) {
		st.Enabled = true
		st.Hostname = b.opts.Hostname
		st.ControlURL = b.opts.ControlURL
		if onUpdate != nil {
			onUpdate(st)
		}
	}
	emit(TSNetStatus{State: TSNetStateStarting})

	b.wg.Go(func() {
		b.watchLoop(watchCtx, lc, emit)
	})
	return nil
}

func (b *realTSNetBackend) lookupAuthURL(ctx context.Context, lc *local.Client) string {
	sCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := lc.StatusWithoutPeers(sCtx)
	if err != nil || st == nil {
		return ""
	}
	return strings.TrimSpace(st.AuthURL)
}

func (b *realTSNetBackend) watchLoop(ctx context.Context, lc *local.Client, emit func(TSNetStatus)) {
	watcher, err := lc.WatchIPNBus(ctx, ipn.NotifyInitialState|ipn.NotifyInitialStatus)
	if err != nil {
		if ctx.Err() == nil {
			emit(TSNetStatus{State: TSNetStateError, Error: err.Error()})
		}
		return
	}
	defer watcher.Close()

	var authURL string
	emitAuthURL := func(raw string) bool {
		u := strings.TrimSpace(raw)
		if u == "" {
			return false
		}
		changed := u != authURL
		authURL = u
		if changed {
			emit(TSNetStatus{State: TSNetStateNeedsLogin, AuthURL: authURL})
		}
		return true
	}

	// tsnet.Server.Start() already triggers StartLoginInteractive() before
	// returning. On low-latency hosts (e.g. cloud VMs), BrowseToURL may arrive
	// before WatchIPNBus attaches, so always inspect StatusWithoutPeers first.
	if existing := b.lookupAuthURL(ctx, lc); existing != "" {
		emitAuthURL(existing)
	}

	var pollCancel context.CancelFunc
	stopPoll := func() {
		if pollCancel != nil {
			pollCancel()
			pollCancel = nil
		}
	}
	defer stopPoll()

	startAuthPoll := func() {
		if authURL != "" || pollCancel != nil {
			return
		}
		pCtx, cancel := context.WithCancel(ctx)
		pollCancel = cancel
		b.wg.Go(func() {
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-pCtx.Done():
					return
				case <-ticker.C:
					if u := b.lookupAuthURL(pCtx, lc); u != "" {
						emit(TSNetStatus{State: TSNetStateNeedsLogin, AuthURL: u})
						return
					}
				}
			}
		})
	}

	for {
		n, err := watcher.Next()
		if err != nil {
			if ctx.Err() == nil {
				emit(TSNetStatus{State: TSNetStateError, Error: err.Error()})
			}
			return
		}
		if n.BrowseToURL != nil && emitAuthURL(*n.BrowseToURL) {
			stopPoll()
		}
		if n.ErrMessage != nil {
			if msg := strings.TrimSpace(*n.ErrMessage); msg != "" {
				stopPoll()
				emit(TSNetStatus{State: TSNetStateError, Error: msg})
			}
		}
		if n.State == nil {
			continue
		}
		switch *n.State {
		case ipn.NeedsLogin:
			if authURL == "" {
				if u := b.lookupAuthURL(ctx, lc); u != "" {
					emitAuthURL(u)
					stopPoll()
				}
			}
			if authURL == "" {
				b.mu.Lock()
				needTrigger := !b.loginSent && b.opts.AuthKey == ""
				if needTrigger {
					b.loginSent = true
				}
				b.mu.Unlock()
				if needTrigger {
					b.wg.Go(func() {
						lCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
						defer cancel()
						_ = lc.StartLoginInteractive(lCtx)
					})
				}
				startAuthPoll()
				emit(TSNetStatus{State: TSNetStateStarting})
			} else {
				emit(TSNetStatus{State: TSNetStateNeedsLogin, AuthURL: authURL})
			}
		case ipn.Starting:
			emit(TSNetStatus{State: TSNetStateStarting, AuthURL: authURL})
		case ipn.Running:
			stopPoll()
			authURL = ""
			st := b.snapshotConnected(ctx, lc)
			emit(st)
		case ipn.Stopped:
			stopPoll()
			emit(TSNetStatus{State: TSNetStateDisabled})
		}
	}
}

func (b *realTSNetBackend) snapshotConnected(ctx context.Context, lc *local.Client) TSNetStatus {
	st := TSNetStatus{State: TSNetStateConnected}
	sCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if ip4, _ := b.srv.TailscaleIPs(); ip4.IsValid() {
		st.IPv4 = ip4.String()
	}
	status, err := lc.Status(sCtx)
	if err != nil || status == nil {
		return st
	}
	if st.IPv4 == "" {
		for _, ip := range status.TailscaleIPs {
			if ip.Is4() {
				st.IPv4 = ip.String()
				break
			}
		}
	}
	if status.Self != nil {
		st.DNSName = strings.TrimSuffix(strings.TrimSpace(status.Self.DNSName), ".")
		if user, ok := status.User[status.Self.UserID]; ok {
			st.Account = firstNonEmpty(strings.TrimSpace(user.LoginName), strings.TrimSpace(user.DisplayName))
		}
	}
	if status.CurrentTailnet != nil {
		st.TailnetName = strings.TrimSpace(status.CurrentTailnet.Name)
	}
	return st
}

func (b *realTSNetBackend) Listen(network, addr string) (net.Listener, error) {
	return b.srv.Listen(network, addr)
}

func (b *realTSNetBackend) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	return b.srv.Dial(ctx, network, addr)
}

func (b *realTSNetBackend) Logout(ctx context.Context) error {
	b.mu.Lock()
	lc := b.lc
	b.mu.Unlock()
	if lc != nil {
		lCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_ = lc.Logout(lCtx)
		cancel()
	}
	err := b.Close()
	if b.opts.StateDir != "" {
		_ = os.RemoveAll(b.opts.StateDir)
	}
	return err
}

func (b *realTSNetBackend) Close() error {
	b.opMu.Lock()
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.opMu.Unlock()
		return nil
	}
	b.closed = true
	cancel := b.cancel
	b.cancel = nil
	started := b.srvStarted
	b.srvStarted = false
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	var err error
	if started {
		err = b.srv.Close()
	}
	b.opMu.Unlock()
	b.wg.Wait()
	return err
}

func tsnetStateDirForHub(dataDir string) string {
	return filepath.Join(strings.TrimSpace(dataDir), tsnetStateSubdir)
}
