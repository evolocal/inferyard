package localnode

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var defaultForceEphemeral atomic.Bool

func SetDefaultForceEphemeral(enabled bool) {
	defaultForceEphemeral.Store(enabled)
}

const (
	defaultCLISessionIdleTimeout = 5 * time.Minute
	defaultCLISessionStartWait   = 10 * time.Second
	defaultCLISessionCloseWait   = 10 * time.Second
	defaultCLISessionStopWait    = 15 * time.Second
)

type CLISessionOptions struct {
	Version        string
	StateDir       string
	HostLockDir    string
	IdleTimeout    time.Duration
	ForceEphemeral bool
}

type CLISession struct {
	mu         sync.Mutex
	client     *Client
	daemon     *Daemon
	clientID   string
	socketPath string
	shared     bool
	tempDir    string
	closed     bool
}

func OpenCLISession(ctx context.Context, opts CLISessionOptions) (*CLISession, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	idleTimeout := cmp.Or(opts.IdleTimeout, defaultCLISessionIdleTimeout)
	version := cmp.Or(strings.TrimSpace(opts.Version), registeredSelfServeVersion())
	hostLockDir := cmp.Or(strings.TrimSpace(opts.HostLockDir), DefaultHostLockDir())

	forceEphemeral := opts.ForceEphemeral || (defaultForceEphemeral.Load() &&
		strings.TrimSpace(os.Getenv("INFERYARD_NODE_STATE_DIR")) == "" &&
		strings.TrimSpace(os.Getenv("INFERYARD_NODE_SOCKET")) == "")
	if !forceEphemeral && !LocalNodeDisabledByEnv() {
		if stateDir, dirErr := DefaultStateDir(); dirErr == nil && strings.TrimSpace(stateDir) != "" {
			sockPath := ResolveSocketPath(stateDir, os.Getenv("INFERYARD_NODE_SOCKET"))
			daemonBin, serveArgs := ResolveDaemonCommand("")
			if daemonBin != "" || probeDaemonSocket(ctx, sockPath) {
				return openSharedCLISession(ctx, stateDir, sockPath, hostLockDir, daemonBin, serveArgs, version, idleTimeout)
			}
		}
	}
	return openEphemeralCLISession(ctx, opts.StateDir, hostLockDir, version)
}

func openSharedCLISession(ctx context.Context, stateDir, sockPath, hostLockDir, daemonBin string, serveArgs []string, version string, idleTimeout time.Duration) (*CLISession, error) {
	expectedVer := version
	if daemonBin == "" {
		expectedVer = ""
	}
	dialCfg := DialConfig{
		StateDir: stateDir, SocketPath: sockPath, HostLockDir: hostLockDir,
		DaemonBinary: daemonBin, DaemonServeArgs: serveArgs,
		ClientKind: ClientKindCLI, ExpectedVersion: expectedVer,
		MinProtocolVersion: CurrentProtocolVersion, IdleTimeout: idleTimeout, StartTimeout: defaultCLISessionStartWait,
	}
	explicitDaemon := strings.TrimSpace(os.Getenv(EnvDaemonBinary)) != ""
	client, err := EnsureDaemon(ctx, dialCfg)
	if err != nil && dialCfg.ExpectedVersion != "" && errors.Is(err, ErrVersionMismatch) && !errors.Is(err, ErrDaemonBusy) && !explicitDaemon {
		if selfBin, selfArgs := ResolveSelfServeCommand(); selfBin != "" && !sameBinaryPath(selfBin, dialCfg.DaemonBinary, runtime.GOOS) {
			selfCfg := dialCfg
			selfCfg.DaemonBinary = selfBin
			selfCfg.DaemonServeArgs = selfArgs
			client, err = EnsureDaemon(ctx, selfCfg)
		}
	}
	if err != nil && dialCfg.ExpectedVersion != "" && errors.Is(err, ErrVersionMismatch) && errors.Is(err, ErrDaemonBusy) {
		fallbackCfg := dialCfg
		fallbackCfg.ExpectedVersion = ""
		client, err = EnsureDaemon(ctx, fallbackCfg)
	}
	if err != nil {
		return nil, err
	}
	clientID, err := registerCLISessionClient(ctx, client, version)
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	return &CLISession{client: client, clientID: clientID, socketPath: sockPath, shared: true}, nil
}

func openEphemeralCLISession(ctx context.Context, stateDir, hostLockDir, version string) (*CLISession, error) {
	var ephemeralDir, tempDir string
	if trimmed := strings.TrimSpace(stateDir); trimmed != "" {
		ephemeralDir = filepath.Join(trimmed, "localnode")
	} else {
		dir, err := os.MkdirTemp("", "inferyard-localnode-*")
		if err != nil {
			return nil, err
		}
		ephemeralDir, tempDir = dir, dir
	}
	daemon, err := Start(Config{StateDir: ephemeralDir, HostLockDir: hostLockDir, Version: version})
	if err != nil && errors.Is(err, ErrAlreadyRunning) && tempDir == "" {
		fallbackBase := filepath.Join(strings.TrimSpace(stateDir), "localnode-sessions")
		if mkErr := os.MkdirAll(fallbackBase, 0o700); mkErr == nil {
			if dir, tmpErr := os.MkdirTemp(fallbackBase, "s-*"); tmpErr == nil {
				tempDir = dir
				daemon, err = Start(Config{StateDir: dir, HostLockDir: hostLockDir, Version: version})
			}
		}
	}
	if err != nil {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return nil, err
	}
	cleanup := func(c *Client) {
		if c != nil {
			_ = c.Close()
		}
		_ = daemon.Close()
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
	}
	client, err := Dial(ctx, daemon.SocketPath())
	if err != nil {
		cleanup(nil)
		return nil, err
	}
	clientID, err := registerCLISessionClient(ctx, client, version)
	if err != nil {
		cleanup(client)
		return nil, err
	}
	return &CLISession{
		client: client, daemon: daemon, clientID: clientID,
		socketPath: daemon.SocketPath(), shared: false, tempDir: tempDir,
	}, nil
}

func registerCLISessionClient(ctx context.Context, client *Client, version string) (string, error) {
	clientID := "cli-" + randomCLISessionHex()
	_, err := client.RegisterClientWithHandshake(ctx, RegisterClientParams{
		ClientID: clientID, ClientKind: ClientKindCLI, ClientVersion: version,
		MinProtocolVersion: CurrentProtocolVersion, MaxProtocolVersion: CurrentProtocolVersion,
	})
	return clientID, err
}

func probeDaemonSocket(ctx context.Context, sockPath string) bool {
	if strings.TrimSpace(sockPath) == "" {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	c, err := Dial(probeCtx, sockPath)
	if err != nil {
		return false
	}
	defer func() { _ = c.Close() }()
	_, err = c.Ping(probeCtx)
	return err == nil
}

func randomCLISessionHex() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func (s *CLISession) Client() *Client {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

func (s *CLISession) ClientID() string {
	if s == nil {
		return ""
	}
	return s.clientID
}
func (s *CLISession) IsSharedDaemon() bool { return s != nil && s.shared }
func (s *CLISession) SocketPath() string {
	if s == nil {
		return ""
	}
	return s.socketPath
}

func (s *CLISession) ActivePorts(ctx context.Context) map[int]bool {
	c := s.Client()
	if c == nil {
		return nil
	}
	recs, err := c.ListServices(cmp.Or(ctx, context.Background()))
	if err != nil || len(recs) == 0 {
		return nil
	}
	var ports map[int]bool
	for _, r := range recs {
		if r.State != ServiceStateRunning && r.State != ServiceStateStarting {
			continue
		}
		if p := cmp.Or(r.Port, serviceRecordEndpointPort(r.Endpoint)); p > 0 {
			if ports == nil {
				ports = map[int]bool{}
			}
			ports[p] = true
		}
	}
	return ports
}

func (s *CLISession) GetService(ctx context.Context, serviceID string) (ServiceRecord, bool, error) {
	c := s.Client()
	if c == nil {
		return ServiceRecord{}, false, errors.New("localnode cli session is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	recs, err := c.ListServices(ctx)
	if err != nil {
		return ServiceRecord{}, false, err
	}
	for _, r := range recs {
		if r.ServiceID == serviceID {
			return r, true, nil
		}
	}
	return ServiceRecord{}, false, nil
}

func (s *CLISession) StopService(ctx context.Context, serviceID string) (ServiceRecord, error) {
	c := s.Client()
	if c == nil {
		return ServiceRecord{}, errors.New("localnode cli session is closed")
	}
	stopCtx := ctx
	var cancel context.CancelFunc
	if stopCtx == nil || stopCtx.Err() != nil {
		stopCtx, cancel = context.WithTimeout(context.Background(), defaultCLISessionStopWait)
		defer cancel()
	}
	return c.StopService(stopCtx, serviceID)
}

func (s *CLISession) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	client, daemon, cid, tempDir := s.client, s.daemon, s.clientID, s.tempDir
	s.client, s.daemon = nil, nil
	s.mu.Unlock()

	var discErr, closeClientErr, closeDaemonErr error
	if client != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), defaultCLISessionCloseWait)
		_, discErr = client.ClientDisconnect(closeCtx, cid, true)
		cancel()
		closeClientErr = client.Close()
	}
	if daemon != nil {
		closeDaemonErr = daemon.Close()
	}
	if tempDir != "" {
		_ = os.RemoveAll(tempDir)
	}
	return cmp.Or(discErr, closeClientErr, closeDaemonErr)
}

func serviceRecordEndpointPort(raw string) int {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Port() == "" {
		return 0
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil || p <= 0 || p > 65535 {
		return 0
	}
	return p
}
