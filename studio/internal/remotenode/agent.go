package remotenode

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/extensions"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/remote"
)

const (
	defaultInitialBackoff    = time.Second
	defaultMaxBackoff        = 30 * time.Second
	defaultReadTimeout       = 90 * time.Second
	defaultWriteTimeout      = 15 * time.Second
	defaultTunnelDialTimeout = 10 * time.Second
	defaultCLIVersion        = "dev"
)

type RPCHandlerFunc func(ctx context.Context, method string, params json.RawMessage) (any, *remote.RPCError)

type AgentOptions struct {
	StateDir, CLIVersion                                                     string
	HubAddrs                                                                 []string
	Logger                                                                   *slog.Logger
	TSNetFactory                                                             remote.TSNetBackendFactory
	InitialBackoff, MaxBackoff, ReadTimeout, WriteTimeout, TunnelDialTimeout time.Duration
	Ops                                                                      proctree.Ops
	CustomRPCHandler                                                         RPCHandlerFunc
	OnConnected                                                              func(hubAddr string)
	UpgradeFetcher                                                           func(ctx context.Context, rawURL, proxy string) ([]byte, error)
	UpgradeSkipHostRefresh                                                   bool
	AutostartHandoffRunner                                                   func(ctx context.Context, argv []string) error
	AutostartRefreshManager                                                  *AutostartManager
}

type Agent struct {
	opts                              AgentOptions
	log                               *slog.Logger
	rpcSlowThreshold                  time.Duration
	creds                             *Credentials
	dbRef                             *agentDBRef
	hubAddrs                          []string
	tsnetCfg                          *remote.TSNetRouteConfig
	tsnetMu                           sync.Mutex
	tsnetSess                         *nodeTSNetSession
	receipts                          *ReceiptStore
	services                          *ServiceManager
	jobs                              *JobManager
	tunnels                           *tunnelTracker
	downloads                         *DownloadManager
	rootsMu, workspaceMu, upgradeMu   sync.Mutex
	assetOpMu                         sync.RWMutex
	eventCh                           chan remote.ControlV2Frame
	superseded, revoked, jobsReconciled atomic.Bool
	upgrading                         bool
	jobsPreparing, downloadsPreparing int
	pendingHandoff                    *pendingAutostartHandoff
	upgradedPID, upgradedStartTicks   atomic.Int64
}

func NewAgent(opts AgentOptions) (*Agent, error) {
	return catchVal(func() *Agent {
		creds := must(LoadCredentials(opts.StateDir))
		if isCertSerialRevoked(creds.StateDir, clientCertSerialHex(creds)) {
			check(certRevokedError("stored_credentials_revoked"))
		}
		hubAddrs := creds.Config.HubAddrs
		if len(opts.HubAddrs) > 0 {
			hubAddrs = must(normalizeHubList(opts.HubAddrs, false))
		}
		dbRef := &agentDBRef{stateDir: filepath.Clean(strings.TrimSpace(creds.StateDir))}
		receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: creds.StateDir, AllowedPorts: creds.Config.AllowedTunnelPorts, Ops: opts.Ops, DBRef: dbRef})
		agentLog := newAgentLogger(opts.Logger, creds.Config.NodeID)
		a := &Agent{
			opts: opts, log: agentLog, creds: creds, dbRef: dbRef, hubAddrs: hubAddrs, tsnetCfg: creds.Config.TSNet, receipts: receipts,
			tunnels: &tunnelTracker{
				log: agentLog, receipts: receipts, tlsConfig: creds.TLSConfig,
				dialTimeout:      durationOr(opts.TunnelDialTimeout, timeoutsForTransport(false).tunnelDial),
				tsnetDialTimeout: durationOr(opts.TunnelDialTimeout, timeoutsForTransport(true).tunnelDial),
				conns:            map[net.Conn]struct{}{}, portActive: map[int]int{}, portOpened: map[int]int{},
			},
			eventCh: make(chan remote.ControlV2Frame, 256),
		}
		a.services = &ServiceManager{stateDir: creds.StateDir, receipts: receipts, onEvent: a.enqueueEvent, assetOpMu: &a.assetOpMu, reservedPorts: map[int]struct{}{}, managed: map[string]*managedService{}, adopted: map[string]context.CancelFunc{}}
		a.jobs = &JobManager{stateDir: creds.StateDir, dbRef: dbRef, services: a.services, tunnels: a.tunnels, onEvent: a.enqueueEvent, assetOpMu: &a.assetOpMu, active: map[string]*activeJobEntry{}}
		a.downloads = &DownloadManager{stateDir: creds.StateDir, log: agentLog, receipts: receipts, hasActiveJobs: a.hasActiveJobs, onEvent: a.enqueueEvent, uvPath: strings.TrimSpace(creds.Config.UVPath), workspaceMu: &a.workspaceMu, assetOpMu: &a.assetOpMu, downloads: map[string]*downloadTask{}}
		a.reloadExtensions()
		return a
	})
}

func (a *Agent) reloadExtensions() {
	if a == nil {
		return
	}
	extDir := ""
	if strings.TrimSpace(os.Getenv(extensions.EnvExtDir)) == "" && a.creds != nil && strings.TrimSpace(a.creds.StateDir) != "" {
		extDir = filepath.Join(a.creds.StateDir, "extensions")
	}
	if _, err := extensions.Reload(extDir); err != nil {
		a.logger().Warn("remotenode_extensions_reload_failed", "ext_dir", extDir, "error", err)
	}
}

func (a *Agent) Close() error {
	if a == nil {
		return nil
	}
	a.closeTSNet()
	a.downloads.Close()
	a.jobs.Close()
	a.services.Close()
	a.tunnels.closeAll()
	return a.dbRef.Close()
}

func (a *Agent) Run(ctx context.Context) error {
	ctx = ctxOrBg(ctx)
	a.superseded.Store(false)
	a.revoked.Store(false)
	defer func() {
		if a.superseded.Load() {
			withLock(&a.tunnels.mu, func() { a.tunnels.closed = true })
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer recoverAgentGoroutine(a.logger(), "tunnel_wait")
				a.tunnels.wg.Wait()
			}()
			select {
			case <-done:
			case <-ctx.Done():
				a.tunnels.closeAll()
			}
			a.finalizeUpgradeAutostartHandoff()
		} else {
			a.tunnels.closeAll()
		}
		a.closeTSNet()
		a.downloads.Close()
		a.jobs.Close()
		a.services.Close()
		if err := a.dbRef.Close(); err != nil {
			a.logger().Warn("remotenode_db_close_failed", "stage", "agent_run_exit", "error", err)
		}
	}()
	initBackoff, maxBackoff := durationOr(a.opts.InitialBackoff, defaultInitialBackoff), durationOr(a.opts.MaxBackoff, defaultMaxBackoff)
	for backoff := initBackoff; ctx.Err() == nil && !a.superseded.Load() && !a.revoked.Load(); backoff = min(backoff*2, maxBackoff) {
		wasConnected := a.connectAndServeDirect(ctx)
		if wasConnected {
			backoff = initBackoff
		}
		if a.revoked.Load() {
			markCertRevoked(a.creds.StateDir, clientCertSerialHex(a.creds))
			return certRevokedError("")
		}
		if ctx.Err() != nil || a.superseded.Load() {
			return nil
		}
		wait := jitteredBackoff(backoff)
		a.logger().Info("remotenode_reconnect_backoff", "backoff_ms", wait.Milliseconds(), "was_connected", wasConnected)
		if !sleepWithContext(ctx, wait) {
			return nil
		}
	}
	if a.revoked.Load() {
		markCertRevoked(a.creds.StateDir, clientCertSerialHex(a.creds))
		return certRevokedError("")
	}
	return nil
}

func (a *Agent) cliVersion() string {
	return cmp.Or(strings.TrimSpace(a.opts.CLIVersion), defaultCLIVersion)
}

func (a *Agent) autostartInstalled() bool {
	_, ok := readAutostartMarkerMap(a.dbRef, a.creds.StateDir)
	return ok
}

func (a *Agent) slowRPCThreshold() time.Duration {
	if a != nil && a.rpcSlowThreshold > 0 {
		return a.rpcSlowThreshold
	}
	return defaultSlowRPCThreshold
}

func (a *Agent) enqueueEvent(frame remote.ControlV2Frame) {
	if a.eventCh == nil {
		return
	}
	for range 2 {
		select {
		case a.eventCh <- frame:
			return
		default:
			select {
			case dropped := <-a.eventCh:
				a.logger().Debug("remotenode_event_queue_dropped", "dropped_event", dropped.Event, "incoming_event", frame.Event)
			default:
			}
		}
	}
}
