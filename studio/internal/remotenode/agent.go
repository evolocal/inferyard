package remotenode

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/analysis"
	"inferyard/internal/cleanup"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/extensions"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/internal/redaction"
	"inferyard/internal/reporting"
	rt "inferyard/internal/runtime"
	"inferyard/internal/store"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
)

const (
	AgentDBFileName             = "remote-agent.db"
	agentDBSchemaVersion        = 2
	kvKeyWorkspace              = "workspace"
	kvKeyModelRoots             = "model_roots"
	kvKeyAutostart              = "autostart"
	agentDBTimeout              = 5 * time.Second
	defaultInitialBackoff       = time.Second
	defaultMaxBackoff           = 30 * time.Second
	defaultReadTimeout          = 90 * time.Second
	defaultWriteTimeout         = 15 * time.Second
	defaultTunnelDialTimeout    = 10 * time.Second
	defaultCLIVersion           = "dev"
	defaultServiceLogLimitBytes = 65536
	maxServiceLogLimitBytes     = 1024 * 1024
	agentDBSchemaDDL            = `
CREATE TABLE IF NOT EXISTS agent_config_kv (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS remote_services (service_id TEXT PRIMARY KEY, receipt_json TEXT NOT NULL, status TEXT NOT NULL DEFAULT '', port INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_remote_services_status ON remote_services(status);
CREATE INDEX IF NOT EXISTS idx_remote_services_port ON remote_services(port);
CREATE TABLE IF NOT EXISTS remote_jobs (job_id TEXT PRIMARY KEY, state TEXT NOT NULL DEFAULT '', cancel_requested INTEGER NOT NULL DEFAULT 0, job_json TEXT NOT NULL, agent_bench_result_json TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_remote_jobs_state ON remote_jobs(state);
PRAGMA user_version = 2;`
)

var (
	sealedEvidenceMarkers       = map[string]struct{}{"manifest.json": {}, "events.jsonl": {}, "events.jsonl.gz": {}, "studio.json": {}, "run-result.json": {}}
	remoteWorkspaceArtifactDirs = []string{"candidates", "bound", "results", "reports", "agent-bench-operations", "sweeps"}
	validReportIDPattern        = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)
	errRawVerificationFailed    = errors.New("raw evidence verification failed")
)

type RPCHandlerFunc func(ctx context.Context, method string, params json.RawMessage) (any, *remote.RPCError)

type AgentOptions struct {
	StateDir, CLIVersion                                                     string
	HubAddrs                                                                 []string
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
	superseded, jobsReconciled        atomic.Bool
	upgrading                         bool
	jobsPreparing, downloadsPreparing int
	pendingHandoff                    *pendingAutostartHandoff
	upgradedPID, upgradedStartTicks   atomic.Int64
}

func NewAgent(opts AgentOptions) (*Agent, error) {
	return catchVal(func() *Agent {
		creds := must(LoadCredentials(opts.StateDir))
		hubAddrs := creds.Config.HubAddrs
		if len(opts.HubAddrs) > 0 {
			hubAddrs = must(normalizeHubList(opts.HubAddrs, false))
		}
		dbRef := &agentDBRef{stateDir: filepath.Clean(strings.TrimSpace(creds.StateDir))}
		receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: creds.StateDir, AllowedPorts: creds.Config.AllowedTunnelPorts, Ops: opts.Ops, DBRef: dbRef})
		a := &Agent{
			opts: opts, creds: creds, dbRef: dbRef, hubAddrs: hubAddrs, tsnetCfg: creds.Config.TSNet, receipts: receipts,
			tunnels: &tunnelTracker{
				receipts: receipts, tlsConfig: creds.TLSConfig, dialTimeout: durationOr(opts.TunnelDialTimeout, defaultTunnelDialTimeout),
				conns: map[net.Conn]struct{}{}, portActive: map[int]int{}, portOpened: map[int]int{},
			},
			eventCh: make(chan remote.ControlV2Frame, 256),
		}
		a.services = &ServiceManager{stateDir: creds.StateDir, receipts: receipts, onEvent: a.enqueueEvent, assetOpMu: &a.assetOpMu, reservedPorts: map[int]struct{}{}, managed: map[string]*managedService{}, adopted: map[string]context.CancelFunc{}}
		a.jobs = &JobManager{stateDir: creds.StateDir, dbRef: dbRef, services: a.services, tunnels: a.tunnels, onEvent: a.enqueueEvent, assetOpMu: &a.assetOpMu, active: map[string]*activeJobEntry{}}
		a.downloads = &DownloadManager{stateDir: creds.StateDir, receipts: receipts, hasActiveJobs: a.hasActiveJobs, onEvent: a.enqueueEvent, uvPath: strings.TrimSpace(creds.Config.UVPath), workspaceMu: &a.workspaceMu, assetOpMu: &a.assetOpMu, downloads: map[string]*downloadTask{}}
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
	_, _ = extensions.Reload(extDir)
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

func (a *Agent) closeTSNet() {
	a.tsnetMu.Lock()
	sess := a.tsnetSess
	a.tsnetSess = nil
	a.tsnetMu.Unlock()
	if sess != nil {
		_ = sess.Close()
	}
}

func (a *Agent) ensureTSNet(ctx context.Context) *nodeTSNetSession {
	if a.tsnetCfg == nil || !a.tsnetCfg.Enabled || len(a.tsnetCfg.HubAddrs) == 0 {
		return nil
	}
	a.tsnetMu.Lock()
	if a.tsnetSess != nil {
		sess := a.tsnetSess
		a.tsnetMu.Unlock()
		return sess
	}
	a.tsnetMu.Unlock()
	sess, err := startNodeTSNet(ctx, a.creds.StateDir, "", a.tsnetCfg.ControlURL, a.opts.TSNetFactory, nil)
	if err != nil {
		return nil
	}
	a.tsnetMu.Lock()
	if a.tsnetSess != nil {
		existing := a.tsnetSess
		a.tsnetMu.Unlock()
		_ = sess.Close()
		return existing
	}
	a.tsnetSess = sess
	a.tsnetMu.Unlock()
	return sess
}

func (a *Agent) Run(ctx context.Context) error {
	ctx = ctxOrBg(ctx)
	a.superseded.Store(false)
	defer func() {
		if a.superseded.Load() {
			withLock(&a.tunnels.mu, func() { a.tunnels.closed = true })
			done := make(chan struct{})
			go func() { a.tunnels.wg.Wait(); close(done) }()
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
		_ = a.dbRef.Close()
	}()
	initBackoff, maxBackoff := durationOr(a.opts.InitialBackoff, defaultInitialBackoff), durationOr(a.opts.MaxBackoff, defaultMaxBackoff)
	for backoff := initBackoff; ctx.Err() == nil && !a.superseded.Load(); backoff = min(backoff*2, maxBackoff) {
		if a.connectAndServeDirect(ctx) {
			backoff = initBackoff
		}
		if ctx.Err() != nil || a.superseded.Load() || !sleepWithContext(ctx, jitteredBackoff(backoff)) {
			return nil
		}
	}
	return nil
}

func (a *Agent) connectAndServeDirect(ctx context.Context) bool {
	var conn *tls.Conn
	var hubAddr string
	var activeDialFn dialFunc
	hasTSNetFallback := a.tsnetCfg != nil && a.tsnetCfg.Enabled && len(a.tsnetCfg.HubAddrs) > 0
	for _, addr := range a.hubAddrs {
		if ctx.Err() != nil {
			return false
		}
		dialCtx := ctx
		var cancel context.CancelFunc
		if hasTSNetFallback {
			dialCtx, cancel = context.WithTimeout(ctx, directFallbackDialTimeout)
		}
		c, err := remote.DialControlV2(dialCtx, addr, a.creds.TLSConfig)
		if cancel != nil {
			cancel()
		}
		if err == nil {
			conn, hubAddr = c, addr
			break
		}
	}
	if conn == nil && hasTSNetFallback {
		if tsSess := a.ensureTSNet(ctx); tsSess != nil {
			waitCtx, cancelWait := context.WithTimeout(ctx, 15*time.Second)
			waitErr := tsSess.WaitConnected(waitCtx)
			cancelWait()
			if waitErr == nil {
				for _, addr := range a.tsnetCfg.HubAddrs {
					if ctx.Err() != nil {
						return false
					}
					dialCtx, cancelDial := context.WithTimeout(ctx, 12*time.Second)
					c, err := remote.DialControlV2WithDialer(dialCtx, tsSess.Dial, addr, a.creds.TLSConfig)
					cancelDial()
					if err == nil {
						conn, hubAddr, activeDialFn = c, addr, tsSess.Dial
						break
					}
				}
			}
		}
	}
	if conn == nil {
		return false
	}
	writer, reader := &connWriter{conn: conn, writeTimeout: durationOr(a.opts.WriteTimeout, defaultWriteTimeout)}, bufio.NewReaderSize(conn, 64*1024)
	hostname, _ := os.Hostname()
	helloData, err := json.Marshal(remote.ControlV2Hello{
		NodePeerInfo: remote.NodePeerInfo{
			NodeID: a.creds.Config.NodeID, Hostname: hostname, OS: runtime.GOOS, Arch: runtime.GOARCH,
			Platform: runtime.GOOS + "/" + runtime.GOARCH, CLIVersion: a.cliVersion(), Transport: "mtls", AutostartInstalled: a.autostartInstalled(),
		},
		ProtocolVersion: remote.ProtocolVersionV2,
	})
	if err != nil || writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FrameHello, Data: helloData}) != nil {
		_ = conn.Close()
		return false
	}
	sessionCtx, cancelSession := context.WithCancel(ctx)
	stopWatch, dispatcher := watchContextCloseConn(sessionCtx, conn), &rpcDispatcher{agent: a, writer: writer, baseCtx: sessionCtx, inflight: map[string]*inflightRPC{}}
	stopEvents := spawnStoppable(func(stop <-chan struct{}) {
		for {
			select {
			case <-stop:
				return
			case <-sessionCtx.Done():
				return
			case frame := <-a.eventCh:
				if sessionCtx.Err() != nil || writer.writeFrame(frame) != nil {
					return
				}
			}
		}
	})
	defer func() { cancelSession(); stopWatch(); _ = conn.Close(); stopEvents(); dispatcher.closeAll() }()
	if a.jobs != nil && withLockVal(&a.jobs.mu, func() bool { return a.jobs.running || len(a.jobs.queue) > 0 }) {
		a.jobsReconciled.Store(true)
	} else if a.jobsReconciled.CompareAndSwap(false, true) && agentDBFileExists(a.creds.StateDir) {
		now := nowRFC3339()
		_, _ = readDB(a.dbRef, a.creds.StateDir, func(dbCtx context.Context, db *agentDB) (int, error) { return db.ReconcileActiveRemoteJobs(dbCtx, now) })
	}
	if a.opts.OnConnected != nil {
		a.opts.OnConnected(hubAddr)
	}
	for readTimeout := durationOr(a.opts.ReadTimeout, defaultReadTimeout); sessionCtx.Err() == nil && !a.superseded.Load(); {
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		frame, err := remote.ReadControlV2Frame(reader)
		if err != nil {
			return true
		}
		switch frame.Type {
		case remote.ControlV2FramePing:
			_ = writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FramePong, RequestID: frame.RequestID, Data: frame.Data})
		case remote.ControlV2FrameRPCReq:
			dispatcher.dispatch(frame)
		case remote.ControlV2FrameRPCCancel:
			dispatcher.cancel(frame.RequestID)
		case remote.ControlV2FrameOpenTunnel:
			a.tunnels.handleOpen(ctx, activeDialFn, hubAddr, frame)
		case remote.ControlV2FrameEvent:
			if frame.Event == remote.EventPeerSuperseded {
				a.superseded.Store(true)
			}
		}
	}
	return true
}

func (a *Agent) cliVersion() string {
	return cmp.Or(strings.TrimSpace(a.opts.CLIVersion), defaultCLIVersion)
}
func (a *Agent) autostartInstalled() bool {
	_, ok := readAutostartMarkerMap(a.dbRef, a.creds.StateDir)
	return ok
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
			case <-a.eventCh:
			default:
			}
		}
	}
}
func durationOr(v, fallback time.Duration) time.Duration { return pick(v > 0, v, fallback) }

type connWriter struct {
	mu           sync.Mutex
	conn         *tls.Conn
	writeTimeout time.Duration
}

func (w *connWriter) writeFrame(frame remote.ControlV2Frame) error {
	return withLockVal(&w.mu, func() error {
		_ = w.conn.SetWriteDeadline(time.Now().Add(w.writeTimeout))
		err := remote.WriteControlV2Frame(w.conn, frame)
		_ = w.conn.SetWriteDeadline(time.Time{})
		return err
	})
}

func watchContextCloseConn(ctx context.Context, conn *tls.Conn) func() {
	return spawnStoppable(func(stop <-chan struct{}) {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stop:
		}
	})
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// --- Tunnel v1 reverse dialer ---

type tunnelTracker struct {
	receipts               *ReceiptStore
	tlsConfig              *tls.Config
	dialTimeout            time.Duration
	mu                     sync.Mutex
	closed                 bool
	conns                  map[net.Conn]struct{}
	portActive, portOpened map[int]int
	wg                     sync.WaitGroup
}

func (t *tunnelTracker) portStats(port int) (int, int) {
	if t == nil || port <= 0 {
		return 0, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.portActive[port], t.portOpened[port]
}

func (t *tunnelTracker) handleOpen(ctx context.Context, dialFn dialFunc, hubAddr string, frame remote.ControlV2Frame) {
	if frame.StreamID == "" || !t.receipts.AllowsTunnelPort(frame.TargetPort, frame.ServiceID) {
		return
	}
	withLock(&t.mu, func() {
		if t.closed {
			return
		}
		t.wg.Go(func() {
			dialCtx, cancel := context.WithTimeout(ctx, t.dialTimeout)
			defer cancel()
			localConn, err := (&net.Dialer{Timeout: t.dialTimeout}).DialContext(dialCtx, "tcp", fmt.Sprintf("127.0.0.1:%d", frame.TargetPort))
			if err != nil {
				return
			}
			defer localConn.Close()
			hubConn, err := remote.DialTunnelV1WithDialer(dialCtx, dialFn, hubAddr, t.tlsConfig, frame.StreamID)
			if err != nil {
				return
			}
			defer hubConn.Close()
			if !withLockVal(&t.mu, func() bool {
				if t.closed {
					return false
				}
				t.conns[localConn], t.conns[hubConn] = struct{}{}, struct{}{}
				t.portActive[frame.TargetPort]++
				t.portOpened[frame.TargetPort]++
				return true
			}) {
				return
			}
			defer withLock(&t.mu, func() {
				delete(t.conns, localConn)
				delete(t.conns, hubConn)
				if t.portActive[frame.TargetPort]--; t.portActive[frame.TargetPort] <= 0 {
					delete(t.portActive, frame.TargetPort)
				}
			})
			var cpWG sync.WaitGroup
			cp := func(dst, src net.Conn) { _, _ = io.Copy(dst, src); _ = localConn.Close(); _ = hubConn.Close() }
			cpWG.Go(func() { cp(hubConn, localConn) })
			cpWG.Go(func() { cp(localConn, hubConn) })
			cpWG.Wait()
		})
	})
}

func (t *tunnelTracker) closeAll() {
	withLock(&t.mu, func() {
		t.closed = true
		for c := range t.conns {
			_ = c.Close()
		}
	})
	t.wg.Wait()
}

// --- Control v2 RPC dispatcher ---

type inflightRPC struct {
	cancel    context.CancelFunc
	cancelled atomic.Bool
}

type rpcDispatcher struct {
	agent    *Agent
	writer   *connWriter
	baseCtx  context.Context
	mu       sync.Mutex
	closed   bool
	inflight map[string]*inflightRPC
	wg       sync.WaitGroup
}

func (d *rpcDispatcher) dispatch(frame remote.ControlV2Frame) {
	if frame.RequestID == "" {
		return
	}
	if frame.Method == "" {
		d.sendError(frame.RequestID, remote.RPCStateFailed, rpcErr("invalid_request", "RPC method is required"))
		return
	}
	rpcCtx, cancel := context.WithCancel(d.baseCtx)
	entry := &inflightRPC{cancel: cancel}
	if !withLockVal(&d.mu, func() bool {
		if _, dup := d.inflight[frame.RequestID]; d.closed || dup {
			return false
		}
		d.inflight[frame.RequestID] = entry
		return true
	}) {
		cancel()
		d.sendError(frame.RequestID, remote.RPCStateFailed, rpcErr("duplicate_request_id", "request_id already active"))
		return
	}
	d.wg.Go(func() {
		defer func() {
			withLock(&d.mu, func() {
				if d.inflight[frame.RequestID] == entry {
					delete(d.inflight, frame.RequestID)
				}
			})
			entry.cancel()
		}()
		res, err := d.agent.invokeRPC(rpcCtx, frame.Method, frame.Params)
		if entry.cancelled.Load() || errors.Is(rpcCtx.Err(), context.Canceled) {
			d.sendError(frame.RequestID, remote.RPCStateCancelled, cancelledRPCError())
			return
		}
		if err != nil {
			d.sendError(frame.RequestID, pick(err.Code == "cancelled", remote.RPCStateCancelled, remote.RPCStateFailed), err)
			return
		}
		if rawRes, mErr := json.Marshal(res); mErr != nil {
			d.sendError(frame.RequestID, remote.RPCStateFailed, rpcErr("internal_error", fmt.Sprintf("marshal RPC result: %v", mErr)))
		} else {
			_ = d.writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FrameRPCResp, RequestID: frame.RequestID, TerminalState: remote.RPCStateCompleted, Result: rawRes})
		}
	})
}

func (d *rpcDispatcher) cancel(requestID string) {
	if entry := withLockVal(&d.mu, func() *inflightRPC { return d.inflight[requestID] }); entry != nil {
		entry.cancelled.Store(true)
		entry.cancel()
	}
}

func (d *rpcDispatcher) closeAll() {
	withLock(&d.mu, func() {
		d.closed = true
		for _, entry := range d.inflight {
			entry.cancel()
		}
	})
	d.wg.Wait()
}

func (d *rpcDispatcher) sendError(requestID string, state remote.RPCTerminalState, err *remote.RPCError) {
	_ = d.writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FrameRPCResp, RequestID: requestID, TerminalState: state, Error: err})
}

func (a *Agent) invokeRPC(ctx context.Context, method string, rawParams json.RawMessage) (any, *remote.RPCError) {
	return catchRPC(func() any {
		switch method {
		case remote.MethodNodePing:
			return map[string]any{"ok": true, "node_id": a.creds.Config.NodeID, "cli_version": a.cliVersion(), "protocol_version": remote.ProtocolVersionV2, "autostart_installed": a.autostartInstalled(), "adopted_services": a.receipts.AdoptedServices()}
		case remote.MethodNodeAssetDelete, remote.MethodWorkspaceClean:
			return mustRPC(a.handleAssetOrWorkspaceClean(rawParams, method == remote.MethodNodeAssetDelete))
		case remote.MethodNodeCLIUpgrade:
			return mustRPC(a.handleNodeCLIUpgrade(ctx, rawParams))
		case remote.MethodReportExport:
			return mustRPC(a.handleReportExport(ctx, rawParams))
		}
		reqJobID := func(p map[string]any) string {
			s, ok := p["job_id"].(string)
			assertRPC(ok && s != "", "", "job_id is required")
			return s
		}
		if fn, ok := map[string]func(map[string]any) any{
			remote.MethodNodeModelRootsGet: func(map[string]any) any { return mustRPC(a.modelRootsResp()) },
			remote.MethodNodeModelRootsSet: a.handleModelRootsSet,
			remote.MethodNodeWorkspaceSet:  a.handleWorkspaceSet,
			remote.MethodNodeDeviceCheck:   func(p map[string]any) any { return a.handleDeviceCheck(ctx, p) },
			remote.MethodNodeAssetsScan:    func(p map[string]any) any { return a.handleAssetsScan(ctx, p) },
			remote.MethodNodeDownloadStart: func(p map[string]any) any {
				return a.reqPrepGuard(&a.downloadsPreparing, func() any { return mustRPC(a.downloads.Start(p)) })
			},
			remote.MethodNodeDownloadList:   func(map[string]any) any { return map[string]any{"downloads": a.downloads.List()} },
			remote.MethodNodeDownloadCancel: func(p map[string]any) any { return mustRPC(a.downloads.Cancel(stringField(p, "task_id"))) },
			remote.MethodServiceList:        func(map[string]any) any { return map[string]any{"services": a.services.List()} },
			remote.MethodServiceStart: func(p map[string]any) any {
				return a.reqPrepGuard(nil, func() any { return mustRPC(a.services.Start(ctx, p)) })
			},
			remote.MethodServiceStop: func(p map[string]any) any { return a.handleServiceStop(ctx, p) },
			remote.MethodServiceLogs: a.handleServiceLogs,
			remote.MethodJobList:     func(map[string]any) any { return map[string]any{"jobs": a.jobs.List()} },
			remote.MethodJobStart: func(p map[string]any) any {
				return a.reqPrepGuard(&a.jobsPreparing, func() any { return mustRPC(a.jobs.Start(ctx, p)) })
			},
			remote.MethodJobCancel:      func(p map[string]any) any { return mustRPC(a.jobs.Cancel(p)) },
			remote.MethodReportList:     func(map[string]any) any { return a.handleReportList() },
			remote.MethodJobProgress:    func(p map[string]any) any { return mustRPC(a.jobs.Progress(reqJobID(p))) },
			remote.MethodAgentBenchDrivers: func(map[string]any) any {
				a.reloadExtensions()
				return map[string]any{"drivers": agentbench.DetectDrivers(ctx)}
			},
			remote.MethodAgentBenchStart: func(p map[string]any) any {
				a.reloadExtensions()
				params := cloneMapShallow(p)
				params["action"] = "agent_bench"
				return a.reqPrepGuard(&a.jobsPreparing, func() any { return mustRPC(a.jobs.Start(ctx, params)) })
			},
			remote.MethodAgentBenchRead: func(p map[string]any) any { return mustRPC(a.jobs.AgentBenchResult(reqJobID(p))) },
		}[method]; ok {
			return fn(mustRPC(decodeRPCParamsObject(rawParams)))
		}
		if a.opts.CustomRPCHandler != nil {
			return mustRPC(a.opts.CustomRPCHandler(ctx, method, rawParams))
		}
		checkRPC(rpcErr("method_not_found", "unsupported RPC method: "+method))
		return nil
	})
}

func decodeRPCParamsObject(raw json.RawMessage) (map[string]any, *remote.RPCError) {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]any{}, nil
	} else if doc, err := decodeJSONObject(trimmed); err != nil {
		return nil, rpcErrInvalid("RPC params must be an object")
	} else {
		return doc, nil
	}
}

func (a *Agent) handleServiceStop(ctx context.Context, p map[string]any) any {
	sid, ok := p["service_id"].(string)
	assertRPC(ok || p["service_id"] == nil, "", "invalid service.stop params")
	var timeoutSec float64
	if raw := p["timeout_seconds"]; raw != nil {
		f, okF := jsonNumberFloat(raw)
		assertRPC(okF, "", "invalid service.stop params")
		timeoutSec = f
	}
	assertRPC(sid != "", "", "service_id is required")
	assertRPC(!a.hasActiveJobs(), "run_active", "benchmark run is active on this node")
	rec, err := a.services.Stop(ctx, sid, time.Duration(max(0, timeoutSec)*float64(time.Second)))
	switch {
	case err == nil:
		return rec
	case errors.Is(err, ErrServiceNotFound):
		checkRPC(rpcErr("not_found", err.Error()))
	case errors.Is(err, ErrProcessIdentityMismatch):
		checkRPC(rpcErr("process_identity_mismatch", err.Error()))
	case errors.Is(err, context.Canceled):
		checkRPC(cancelledRPCError())
	default:
		check(err)
	}
	return nil
}

type modelRootsResponse struct {
	PrimaryRoot   string   `json:"primary_root"`
	ExtraRoots    []string `json:"extra_roots"`
	WorkspaceRoot string   `json:"workspace_root"`
}

func (a *Agent) modelRootsResp() (modelRootsResponse, *remote.RPCError) {
	return catchRPC(func() modelRootsResponse {
		a.rootsMu.Lock()
		defer a.rootsMu.Unlock()
		primary, extra, wsRoot := reqModelRoots(a.dbRef, a.creds.StateDir)
		return modelRootsResponse{PrimaryRoot: primary, ExtraRoots: extra, WorkspaceRoot: wsRoot}
	})
}

func (a *Agent) handleModelRootsSet(params map[string]any) any {
	a.rootsMu.Lock()
	defer a.rootsMu.Unlock()
	primary, existing, wsRoot := reqModelRoots(a.dbRef, a.creds.StateDir)
	var nextExtra []string
	switch stringField(params, "action") {
	case "set":
		rawList, present := reqStringSliceParam(params, "extra_roots")
		assertRPC(present, "", "extra_roots must be a list")
		nextExtra = reqModelRootsList(rawList, primary, true)
	case "add":
		nextExtra = dedupe(append(slices.Clone(existing), reqModelRootsList([]string{stringField(params, "path")}, primary, true)...))
	case "remove":
		target := reqModelRootPath(stringField(params, "path"), false)
		nextExtra = slices.DeleteFunc(slices.Clone(existing), func(item string) bool { return item == target })
	default:
		assertRPC(false, "", "action must be add, remove, or set")
	}
	check(setConfigKVJSON(a.dbRef, a.creds.StateDir, kvKeyModelRoots, nextExtra))
	return modelRootsResponse{PrimaryRoot: primary, ExtraRoots: nextExtra, WorkspaceRoot: wsRoot}
}

func (a *Agent) handleWorkspaceSet(params map[string]any) any {
	checkRPC(a.rejectIfUpgrading())
	a.workspaceMu.Lock()
	defer a.workspaceMu.Unlock()
	assertRPC(!a.hasActiveJobs() && (a.downloads == nil || !a.downloads.HasActive()), "run_active", "benchmark run or download is active on this node")
	for _, svc := range a.receipts.ListServices() {
		assertRPC(!isActiveServiceStatus(svc.Status), "run_active", "model service is running on this node")
	}
	rawStr, ok := params["path"].(string)
	valid, okAbs := validAbsolutePath(rawStr)
	absPath, err := filepath.Abs(valid)
	assertRPC(ok && okAbs && err == nil, "", "workspace must be a non-empty absolute path")
	assertRPC(!isSymlinkPath(absPath), "", "workspace cannot be a symlink")
	if info, statErr := os.Stat(absPath); statErr == nil {
		assertRPC(info.IsDir(), "", "workspace must be a directory")
	}
	for _, subName := range []string{"engines", "models"} {
		sub := filepath.Join(absPath, subName)
		assertRPC(!isSymlinkPath(sub), "", "workspace cannot contain symlinked engines/ or models/")
		check(os.MkdirAll(sub, 0o755))
		f := must(os.CreateTemp(sub, ".inferyard-write-probe-*"))
		closeErr := f.Close()
		_ = os.Remove(f.Name())
		check(closeErr)
	}
	cur, prev := loadWorkspaces(a.dbRef, a.creds.StateDir)
	history := slices.DeleteFunc(dedupe(append([]string{cur}, prev...)), func(s string) bool { return s == absPath })
	check(setConfigKVJSON(a.dbRef, a.creds.StateDir, kvKeyWorkspace, map[string]any{"path": absPath, "previous": history}))
	return mustRPC(a.modelRootsResp())
}

func reqPlatformDetails(ctx context.Context, err error, label string, exitCode int, lims []string, details map[string]any, okExit bool) []byte {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		checkRPC(cancelledRPCError())
	}
	if err != nil {
		_, isC := errors.AsType[*evidence.ContractError](err)
		checkRPC(pick(isC, rpcErrInvalid(err.Error()), rpcErrFailed(err.Error())))
	}
	if !okExit || details == nil {
		checkRPC(pick(slices.Contains(lims, "invalid_input"), rpcErrInvalid(fmt.Sprintf("%s invalid input (exit=%d)", label, exitCode)), rpcErrFailed(label+" failed")))
	}
	return bytes.TrimSpace(must(canonicaljson.MarshalCompact(details)))
}

func (a *Agent) handleDeviceCheck(ctx context.Context, params map[string]any) any {
	ctx = ctxOrBg(ctx)
	scanRoots, explicitRoots := reqModelScanRoots(a.dbRef, a.creds.StateDir, params)
	curWS, _ := loadWorkspaces(a.dbRef, a.creds.StateDir)
	noRoots := explicitRoots && len(scanRoots) == 0
	opts := platforms.InspectDeviceOptions{DiskPath: curWS, ModelsRoots: pick[[]string](noRoots, nil, scanRoots), NoModelsRoots: noRoots}
	if rawModel := params["model_path"]; rawModel != nil {
		mp, ok := rawModel.(string)
		assertRPC(ok, "", "model_path must be a string")
		opts.ModelPath = strings.TrimSpace(mp)
	}
	res, iErr := platforms.InspectDevice(ctx, opts)
	if res == nil {
		res = &platforms.DeviceCheckExecution{ExitCode: 1}
	}
	return json.RawMessage(reqPlatformDetails(ctx, iErr, "device-check", res.ExitCode, res.Limitations, res.Details, res.ExitCode == 0 || res.ExitCode == 2))
}

func (a *Agent) handleAssetsScan(ctx context.Context, params map[string]any) any {
	scanRoots, _ := reqModelScanRoots(a.dbRef, a.creds.StateDir, params)
	defaultEngineRoots := workspaceSubRoots(a.dbRef, a.creds.StateDir, "engines", nil)
	engineRoots, customEngines := reqStringSliceParam(params, "engine_roots")
	includeMeta, ctx := boolField(params, "include_engine_meta"), ctxOrBg(ctx)
	res, sErr := platforms.ScanAssets(ctx, platforms.ScanAssetsOptions{ModelsRoots: scanRoots, EngineRoots: pick(customEngines, engineRoots, defaultEngineRoots), IncludeEngineMeta: includeMeta})
	if res == nil {
		res = &platforms.AssetScanExecution{ExitCode: 1}
	}
	raw := reqPlatformDetails(ctx, sErr, "assets scan", res.ExitCode, res.Limitations, res.Details, res.ExitCode == 0)
	if !includeMeta {
		return json.RawMessage(raw)
	}
	doc, wss := cloneMapShallow(res.Details), mapSlice(allWorkspaces(a.dbRef, a.creds.StateDir), resolvePathLikePython)
	for _, bucket := range []string{"models", "engines"} {
		for _, item := range extractAnyMapSlice(doc[bucket]) {
			if rawPath := trimField(item, "path"); rawPath != "" {
				resolved := resolvePathLikePython(rawPath)
				owner := owningWorkspace(resolved, wss)
				item["deletable"] = (bucket == "models" && owner != "") || (bucket == "engines" && boolField(item, "managed") && isPathWithinRoots(resolved, defaultEngineRoots))
				if owner != "" {
					if unit := managedDeleteUnit(resolved, owner); unit != resolved {
						item["delete_path"] = unit
					}
				}
			}
		}
	}
	return doc
}

type reportListEntry struct {
	Path   string   `json:"path"`
	RunIDs []string `json:"run_ids"`
	Runs   int      `json:"runs"`
}

func (a *Agent) handleReportList() any {
	reportsRoot := filepath.Join(a.creds.StateDir, "reports")
	if rootInfo, err := os.Lstat(reportsRoot); errors.Is(err, os.ErrNotExist) {
		return map[string]any{"reports": []reportListEntry{}}
	} else {
		assertRPC(err == nil && !isLinkOrReparse(rootInfo) && rootInfo.IsDir(), "operation_failed", "reports root must be a regular directory")
	}
	dirEntries := must(os.ReadDir(reportsRoot))
	entries := make([]reportListEntry, 0, len(dirEntries))
	for _, ent := range dirEntries {
		subDir, marker := filepath.Join(reportsRoot, ent.Name()), filepath.Join(reportsRoot, ent.Name(), "studio.json")
		if subInfo, sErr := os.Lstat(subDir); sErr != nil || isLinkOrReparse(subInfo) || !subInfo.IsDir() || !isPlainRegularFile(marker) || !isPathStrictlyWithin(resolvePathLikePython(marker), resolvePathLikePython(subDir)) {
			continue
		}
		if raw, rErr := os.ReadFile(marker); rErr == nil {
			if doc, pErr := inferyard.ParseStudioReport(raw); pErr == nil {
				entries = append(entries, reportListEntry{Path: marker, RunIDs: mapSlice(doc.Runs, func(r inferyard.StudioRun) string { return r.Source.RunID }), Runs: len(doc.Runs)})
			}
		}
	}
	return map[string]any{"reports": entries}
}

func (a *Agent) handleServiceLogs(params map[string]any) any {
	serviceID, ok := params["service_id"].(string)
	assertRPC(ok && validServiceID(serviceID), "", "service_id is required")
	parseIntParam := func(key string, fallback int, rejectNull bool) int {
		raw, exists := params[key]
		if !exists || (raw == nil && !rejectNull) {
			return fallback
		}
		if f, ok := jsonNumberFloat(raw); ok {
			return int(f)
		}
		s, ok := raw.(string)
		n, err := strconv.Atoi(strings.TrimSpace(s))
		assertRPC(ok && err == nil, "", key+" must be an integer")
		return n
	}
	limitBytes, maxLines := parseIntParam("limit_bytes", defaultServiceLogLimitBytes, true), parseIntParam("max_lines", 0, false)
	rec, err := a.receipts.GetService(serviceID)
	if errors.Is(err, ErrServiceNotFound) {
		checkRPC(rpcErrInvalid("unknown service_id"))
	}
	check(err)
	clamped := min(max(limitBytes, 1), maxServiceLogLimitBytes)
	if strings.TrimSpace(rec.LogPath) != "" {
		curWS, _ := loadWorkspaces(a.dbRef, a.creds.StateDir)
		reqWithinAllowedRoots(rec.LogPath, []string{filepath.Join(a.creds.StateDir, servicesDirName), filepath.Join(curWS, "logs")}, "log_path")
		assertRPC(!isSymlinkPath(rec.LogPath), "operation_failed", "service log path must not be a symlink")
	}
	text := redaction.SanitizeText(must(readLogTail(rec.LogPath, clamped)), clamped, false)
	if maxLines > 0 && text != "" {
		if lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r", "\n"), "\n"), "\n"); len(lines) > maxLines {
			text = strings.Join(lines[len(lines)-maxLines:], "\n")
		}
	}
	return map[string]any{"service_id": serviceID, "logs": text}
}

func readLogTail(path string, limit int) (string, error) {
	return catchVal(func() string {
		if strings.TrimSpace(path) == "" {
			return ""
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		check(err)
		mustErr(!isLinkOrReparse(info) && info.Mode().IsRegular(), "service log path must be a regular file")
		f, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		check(err)
		defer func() { _ = f.Close() }()
		size := must(f.Seek(0, io.SeekEnd))
		must(f.Seek(max(size-int64(limit), 0), io.SeekStart))
		return strings.ReplaceAll(strings.ToValidUTF8(string(must(io.ReadAll(io.LimitReader(f, int64(limit))))), "\uFFFD"), "\r\n", "\n")
	})
}

func walkSafeDeleteTree(root, symErr, evErr string, checkEv bool, allowSym func(string) bool, allowEv func(string, string) bool) *remote.RPCError {
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return rpcErrFailed(err.Error())
	}
	var guardErr *remote.RPCError
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		fi, sErr := d.Info()
		if sErr != nil {
			return sErr
		}
		if isLinkOrReparse(fi) && (p == root || allowSym == nil || !allowSym(p)) {
			guardErr = rpcErrInvalid(symErr)
			return fs.SkipAll
		}
		if _, m := sealedEvidenceMarkers[d.Name()]; checkEv && m && (p == root || allowEv == nil || !allowEv(p, d.Name())) {
			guardErr = rpcErrInvalid(evErr)
			return fs.SkipAll
		}
		return nil
	})
	return cmp.Or(guardErr, pick[*remote.RPCError](err != nil, rpcErrFailed(fmt.Sprint(err)), nil))
}

func hasActiveJobsInDB(ref *agentDBRef, stateDir string) bool {
	ok, _ := queryDBExists(ref, stateDir, `SELECT 1 FROM remote_jobs WHERE state IN ('running', 'starting', 'queued') LIMIT 1;`)
	return ok
}

func readManagedEngineFamily(unitDir string) string {
	docs := append([]map[string]any{provisioning.ReadManagedEngineReceipt(unitDir)}, mapSlice([]string{"installation.json", "runtime-receipt.json", "engine-prepare.json"}, func(name string) map[string]any {
		doc, _ := readExistingJSONMap(filepath.Join(unitDir, name))
		return doc
	})...)
	for i, doc := range docs {
		if fam := trimField(doc, "family"); fam != "" {
			return fam
		}
		if raw := firstTrimmed(doc["engine"], doc["engine_binary"]); i > 0 && raw != "" {
			if fam, ok := engine.InferFamilyFromBinary(raw); ok {
				return fam
			}
		}
	}
	for _, sub := range []string{"", "engine", "bin"} {
		for _, id := range engine.IDs() {
			det, ok := engine.DetectionOf(id)
			if !ok {
				continue
			}
			for _, bin := range det.ServeBinaryNames {
				if isPlainRegularFile(filepath.Join(unitDir, sub, bin)) {
					return id
				}
			}
		}
	}
	return ""
}

func isEngineDirInUse(targetDir string, receipts *ReceiptStore) bool {
	resolvedDir, err := filepath.EvalSymlinks(targetDir)
	if receipts == nil || err != nil {
		return false
	}
	rawDir, targetFamily := filepath.Clean(targetDir), readManagedEngineFamily(resolvedDir)
	for _, rec := range receipts.ListServices() {
		if !isActiveServiceStatus(rec.Status) {
			continue
		}
		hasEngPath := false
		for i, raw := range []string{rec.EnginePath, rec.Engine, rec.Model} {
			if v, ok := validAbsolutePath(raw); ok {
				hasEngPath = hasEngPath || i < 2
				if pathWithin(v, rawDir) || isPathWithinRoots(v, []string{resolvedDir}) {
					return true
				}
			}
		}
		if !hasEngPath && targetFamily != "" && cmp.Or(strings.TrimSpace(rec.Family), strings.TrimSpace(rec.Engine)) == targetFamily {
			return true
		}
	}
	return false
}

func deleteManagedEngineDir(target, workspace string) (string, bool, *remote.RPCError) {
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil || filepath.Dir(resolved) != resolvePathLikePython(filepath.Join(workspace, "engines")) || !isExistingDir(resolved) {
		return "", false, nil
	}
	venvRoot := filepath.Join(resolved, "venv")
	isVenv := isPlainRegularFile(filepath.Join(resolved, "installation.json")) && isExistingDir(venvRoot) && !isSymlinkPath(venvRoot)
	isPrep := isPlainRegularFile(filepath.Join(resolved, "engine-prepare.json")) || isPlainRegularFile(filepath.Join(resolved, "runtime-receipt.json")) || provisioning.ReadManagedEngineReceipt(resolved) != nil
	if !isVenv && !isPrep {
		return "", false, nil
	}
	inVenv := func(p string) bool { return isVenv && pathWithin(filepath.Dir(p), venvRoot) }
	allowSym := func(p string) bool {
		if inVenv(p) {
			return true
		}
		if dest, lErr := os.Readlink(p); isPrep && lErr == nil {
			if !filepath.IsAbs(dest) {
				dest = filepath.Join(filepath.Dir(p), dest)
			}
			return pathWithin(resolvePathLikePython(dest), resolved)
		}
		return false
	}
	allowEv := func(p, name string) bool {
		rel, rErr := filepath.Rel(venvRoot, filepath.Dir(p))
		s := "/" + filepath.ToSlash(rel) + "/"
		return name == "manifest.json" && inVenv(p) && rErr == nil && (strings.Contains(s, "/site-packages/") || strings.Contains(s, "/dist-packages/"))
	}
	if err := walkSafeDeleteTree(resolved, "asset_delete_symlink_refused", "asset_delete_protected_evidence", true, allowSym, allowEv); err != nil {
		return "", true, err
	}
	if err := os.RemoveAll(resolved); err != nil {
		return "", true, rpcErrFailed(err.Error())
	}
	return resolved, true, nil
}

func (a *Agent) handleAssetOrWorkspaceClean(rawParams json.RawMessage, isDelete bool) (any, *remote.RPCError) {
	return catchRPC(func() any {
		checkRPC(a.rejectIfUpgrading())
		params := mustRPC(decodeRPCParamsObject(rawParams))
		a.assetOpMu.Lock()
		defer a.assetOpMu.Unlock()
		assertRPC(!a.hasActiveJobs(), "run_active", "benchmark run is active on this node")
		if !isDelete {
			return a.cleanManagedStateAndWorkspacesLocked()
		}
		if rawKind, ok := params["kind"]; ok {
			k, okStr := rawKind.(string)
			assertRPC(okStr && (k == "model" || k == "engine"), "", "kind must be model or engine")
		}
		rawTarget := stringField(params, "target")
		assertRPC(strings.TrimSpace(rawTarget) != "" && !strings.ContainsRune(rawTarget, 0), "", "asset_delete_not_found")
		assertRPC(filepath.IsAbs(rawTarget) && !hasParentTraversalSegment(rawTarget), "", "asset_delete_outside_allowed_roots")
		cleanTarget := filepath.Clean(rawTarget)
		owner := owningWorkspace(cleanTarget, allWorkspaces(a.dbRef, a.creds.StateDir))
		assertRPC(owner != "", "", "asset_delete_outside_allowed_roots")
		checkRPC(checkNoSymlinkAncestors(rawTarget, owner, "asset_delete_symlink_refused"))
		unit := managedDeleteUnit(cleanTarget, owner)
		for _, cand := range dedupe([]string{cleanTarget, unit}) {
			assertRPC(isSymlinkPath(cand) || !isEngineDirInUse(cand, a.receipts), "service_active", "asset is in use by an active service")
		}
		if removed, handled, err := deleteManagedEngineDir(unit, owner); handled {
			checkRPC(err)
			return map[string]any{"deleted": true, "removed": removed}
		}
		info, lErr := os.Lstat(unit)
		assertRPC(lErr == nil, "", "asset_delete_not_found")
		assertRPC(!isLinkOrReparse(info), "", "asset_delete_symlink_refused")
		resolved, eErr := filepath.EvalSymlinks(unit)
		assertRPC(eErr == nil, "", "asset_delete_not_found")
		assertRPC(slices.ContainsFunc([]string{"engines", "models"}, func(sub string) bool {
			rr, rErr := filepath.EvalSymlinks(filepath.Join(owner, sub))
			return rErr == nil && isExistingDir(rr) && isPathStrictlyWithin(resolved, rr)
		}), "", "asset_delete_outside_allowed_roots")
		for _, sub := range []string{jobsDirName, servicesDirName} {
			assertRPC(!pathsOverlap(resolved, resolvePathLikePython(filepath.Join(a.creds.StateDir, sub))), "", "asset_delete_protected_evidence")
		}
		checkRPC(walkSafeDeleteTree(resolved, "asset_delete_symlink_refused", "asset_delete_protected_evidence", true, nil, nil))
		check(os.RemoveAll(resolved))
		return map[string]any{"deleted": true, "removed": resolved}
	})
}

func (a *Agent) cleanManagedStateAndWorkspacesLocked() any {
	stateDir, workspaces := a.creds.StateDir, allWorkspaces(a.dbRef, a.creds.StateDir)
	_, extraRoots, _ := reqModelRoots(a.dbRef, stateDir)
	jobsDir, reportsDir, servicesRoot := filepath.Join(stateDir, jobsDirName), filepath.Join(stateDir, "reports"), filepath.Join(stateDir, servicesDirName)
	removed, seen := []string{}, map[string]struct{}{}
	rm := func(t, root string) {
		t, root = filepath.Clean(t), filepath.Clean(root)
		if _, dup := seen[t]; dup {
			return
		}
		seen[t] = struct{}{}
		checkRPC(checkNoSymlinkAncestors(t, root, "workspace_cleanup_symlink_refused"))
		checkRPC(walkSafeDeleteTree(t, "workspace_cleanup_symlink_refused", "", false, nil, nil))
		if _, err := os.Lstat(t); err == nil {
			check(os.RemoveAll(t))
			removed = append(removed, t)
		}
	}
	rmEntries := func(dir, root string, match func(string) bool) {
		if ents, err := os.ReadDir(dir); err == nil {
			for _, e := range ents {
				if match == nil || match(e.Name()) {
					rm(filepath.Join(dir, e.Name()), root)
				}
			}
		}
	}
	checkRealDir := func(p string) bool {
		fi, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		check(err)
		assertRPC(!isLinkOrReparse(fi), "", "workspace_cleanup_symlink_refused")
		assertRPC(fi.IsDir(), "", "workspace_cleanup_invalid_root")
		return true
	}
	checkRPC(walkSafeDeleteTree(reportsDir, "workspace_cleanup_symlink_refused", "", false, nil, nil))
	assertRPC(!isSymlinkPath(servicesRoot), "", "workspace_cleanup_symlink_refused")
	activeLogs, stoppedSvcs := map[string]struct{}{}, [][2]string{}
	for _, rec := range a.receipts.ListServices() {
		if lp := strings.TrimSpace(rec.LogPath); isActiveServiceStatus(rec.Status) && lp != "" {
			activeLogs[resolvePathLikePython(lp)] = struct{}{}
		} else if isTerminalServiceStatus(rec.Status) && validServiceID(rec.ServiceID) && !a.receipts.isLiveIdentity(rec.PID, rec.StartTicks) {
			stoppedSvcs = append(stoppedSvcs, [2]string{rec.ServiceID, filepath.Join(servicesRoot, rec.ServiceID)})
		}
	}
	seenWS, validWS, protSubdirs := map[string]struct{}{}, []string{}, append(slices.Clone(remoteWorkspaceArtifactDirs), filepath.Join("logs", "agent-bench-tasks"))
	for _, ws := range workspaces {
		rws := resolvePathLikePython(ws)
		if _, dup := seenWS[rws]; dup || !checkRealDir(ws) {
			continue
		}
		seenWS[rws] = struct{}{}
		for _, r := range extraRoots {
			if rp := resolvePathLikePython(r); strings.TrimSpace(r) != "" {
				for _, name := range protSubdirs {
					assertRPC(!pathsOverlap(resolvePathLikePython(filepath.Join(ws, name)), rp), "", "workspace_cleanup_protected_root")
				}
			}
		}
		validWS = append(validWS, ws)
	}
	for _, r := range queryDBJobs(a.dbRef, stateDir, `ORDER BY job_id ASC`) {
		if !isActiveJobState(r.State) && validServiceID(r.JobID) {
			for _, t := range []string{filepath.Join(jobsDir, r.JobID, "results"), filepath.Join(jobsDir, r.JobID, "ops"), filepath.Join(reportsDir, "report-"+r.JobID)} {
				rm(t, stateDir)
			}
		}
	}
	rmEntries(reportsDir, stateDir, func(name string) bool { return strings.HasPrefix(name, "export-") })
	for _, ws := range validWS {
		if isPlainRegularFile(filepath.Join(ws, "preparation.json")) {
			if res, cErr := cleanup.Run(cleanup.Options{Workspace: ws, Scope: cleanup.ScopeAll, Yes: true}); cErr == nil {
				removed = append(removed, res.Removed...)
				continue
			} else if be, ok := cleanup.IsBlocked(cErr); ok && be.Code == "symlink_refused" {
				checkRPC(rpcErrInvalid("workspace_cleanup_symlink_refused"))
			}
		}
		for _, name := range remoteWorkspaceArtifactDirs {
			if root := filepath.Join(ws, name); checkRealDir(root) {
				rmEntries(root, ws, nil)
			}
		}
		if logsDir := filepath.Join(ws, "logs"); isExistingDir(logsDir) {
			assertRPC(!isSymlinkPath(logsDir), "", "workspace_cleanup_symlink_refused")
			if ab := filepath.Join(logsDir, "agent-bench-tasks"); isExistingDir(ab) {
				rm(ab, ws)
			}
			rmEntries(logsDir, ws, func(name string) bool {
				_, active := activeLogs[resolvePathLikePython(filepath.Join(logsDir, name))]
				return !active && strings.HasPrefix(name, "engine-") && strings.HasSuffix(name, ".log")
			})
		}
	}
	for _, s := range stoppedSvcs {
		checkRPC(checkNoSymlinkAncestors(s[1], stateDir, "workspace_cleanup_symlink_refused"))
		checkRPC(walkSafeDeleteTree(s[1], "workspace_cleanup_symlink_refused", "", false, nil, nil))
		if err := a.services.RemoveStopped(s[0]); err == nil {
			removed = append(removed, s[1])
		} else if err.Error() != "service_still_active" && err.Error() != "service_still_running" && err.Error() != "service_exit_pending" {
			check(err)
		}
	}
	return map[string]any{"removed": removed}
}

// --- Report export RPC ---

func (a *Agent) handleReportExport(ctx context.Context, rawParams json.RawMessage) (any, *remote.RPCError) {
	return catchRPC(func() any {
		ctx = ctxOrBg(ctx)
		checkCtxRPC(ctx)
		params := mustRPC(decodeRPCParamsObject(rawParams))
		runPath, reportPath, outPath, runPaths := stringField(params, "run_path"), stringField(params, "report_path"), stringField(params, "out"), coerceStrings(params["run_paths"])
		if runPath == "" && len(runPaths) == 0 && reportPath == "" {
			if rawID := firstNonEmptyString(params["remote_report_id"], params["report_id"]); rawID != "" {
				assertRPC(rawID != "." && rawID != ".." && validReportIDPattern.MatchString(rawID), "", "invalid report_id")
				cand := filepath.Join(a.creds.StateDir, "reports", rawID)
				if !isPlainRegularFile(filepath.Join(cand, "studio.json")) {
					if resolved := a.resolveJobRunPaths(rawID); len(resolved) > 0 {
						runPaths, cand = resolved, ""
					}
				}
				reportPath = cand
			}
		}
		curWS, _ := loadWorkspaces(a.dbRef, a.creds.StateDir)
		return mustRPC(exportReportDirect(ctx, runPath, runPaths, reportPath, outPath,
			[]string{a.creds.StateDir, curWS}, []string{filepath.Join(a.creds.StateDir, "reports"), filepath.Join(curWS, "reports")}))
	})
}

func exportReportDirect(ctx context.Context, runPath string, runPaths []string, reportPath, outPath string, inRoots, outRoots []string) (map[string]any, *remote.RPCError) {
	return catchRPC(func() map[string]any {
		if len(runPaths) == 0 && runPath != "" {
			runPaths = []string{runPath}
		}
		rawInputs := mapSlice(runPaths, func(p string) string { return reqWithinAllowedRoots(p, inRoots, "run_path") })
		assertRPC((len(rawInputs) > 0) != (reportPath != ""), "", "exactly one run_path/run_paths or report_path is required")
		verifiedFromRaw := len(rawInputs) > 0
		var doc map[string]any
		var reportFile, dest string
		if outPath != "" {
			dest = reqWithinAllowedRoots(outPath, outRoots, "out")
			reportFile = filepath.Join(dest, "studio.json")
		}
		err := catchErr(func() {
			if verifiedFromRaw {
				for _, src := range rawInputs {
					res, vErr := analysis.VerifyRun(src)
					check(ctx.Err())
					if v, _ := res.Details["verified"].(bool); vErr != nil || res.ExitCode != 0 || !v {
						check(errRawVerificationFailed)
					}
				}
				if dest == "" {
					doc = must(reporting.BuildStudioReportContext(ctx, rawInputs))
				} else {
					doc = must(reporting.WriteStudioReportContext(ctx, rawInputs, dest)).Document
				}
				return
			}
			resolvedReport := reqWithinAllowedRoots(reportPath, inRoots, "report_path")
			doc = must(reporting.ReadStudioReport(resolvedReport))
			if dest == "" {
				reportFile = filepath.Join(pick(isExistingDir(resolvedReport), resolvedReport, filepath.Dir(resolvedReport)), "studio.json")
			} else {
				check(reporting.WriteFiles(dest, []string{resolvedReport}, map[string][]byte{"studio.json": must(canonicaljson.MarshalCompact(doc))}))
			}
		})
		if err != nil {
			if re, ok := errors.AsType[*remote.RPCError](err); ok {
				checkRPC(re)
			}
			checkRPC(pick(errors.Is(err, errRawVerificationFailed), rpcErrInvalid(err.Error()), mapJobPrepareError(ctx, err)))
		}
		sourcePaths := slices.Clone(rawInputs)
		if !verifiedFromRaw {
			for _, run := range extractAnyMapSlice(doc["runs"]) {
				if p := stringField(subMap(run, "source"), "path"); p != "" {
					sourcePaths = append(sourcePaths, p)
				}
			}
		}
		resumable, rerunnable := classifyReportRunPaths(sourcePaths)
		out := map[string]any{
			"report": doc, "verified_from_raw": verifiedFromRaw, "verification": pick(verifiedFromRaw, "raw_evidence", "schema_only"),
			"remote_run_paths": sourcePaths, "resumable_run_paths": resumable, "rerunnable_run_paths": rerunnable,
		}
		setNonEmpty(out, "path", reportFile)
		if reportPath != "" && outPath == "" {
			if prov, _ := readExistingJSONMap(filepath.Join(reportPath, "provenance.json")); len(prov) > 0 {
				if prov["verified_from_raw"] == true && len(sourcePaths) > 0 && !slices.ContainsFunc(sourcePaths, func(p string) bool { return !isExistingDir(p) }) {
					out["verified_from_raw"], out["verification"] = true, "raw_evidence"
				}
				setNonEmpty(out, "exclusivity", stringField(prov, "exclusivity"))
			}
		}
		return out
	})
}

func reqWithinAllowedRoots(rawPath string, roots []string, label string) string {
	resolved := resolvePathLikePython(rawPath)
	assertRPC(roots == nil || slices.ContainsFunc(roots, func(root string) bool {
		return root != "" && isPathStrictlyWithin(resolved, resolvePathLikePython(root))
	}), "", label+"_outside_allowed_roots")
	return resolved
}

func (a *Agent) resolveJobRunPaths(reportID string) []string {
	if a.jobs != nil {
		if doc := a.jobs.readNormalizedJob(reportID); doc != nil {
			var batch []string
			for _, p := range coerceStrings(subMap(subMap(doc, "result"), "details")["runs"]) {
				if isExistingDir(p) {
					batch = append(batch, p)
				}
			}
			if len(batch) > 0 {
				return batch
			}
			if raw := firstNonEmptyString(doc["evidence_dir"], doc["run_path"]); raw != "" {
				if isPlainRegularFile(filepath.Join(raw, "inputs.json")) || isPlainRegularFile(filepath.Join(raw, "manifest.json")) {
					return []string{raw}
				}
				return findJobRunDirs(raw, 0)
			}
		}
	}
	return findJobRunDirs(filepath.Join(a.creds.StateDir, jobsDirName, reportID, "results"), 0)
}

func findJobRunDirs(dir string, depth int) []string {
	if !isExistingDir(dir) || isSymlinkPath(dir) {
		return nil
	}
	if isPlainRegularFile(filepath.Join(dir, "inputs.json")) {
		return []string{dir}
	}
	if depth >= 3 {
		return nil
	}
	var out []string
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if child := filepath.Join(dir, e.Name()); isExistingDir(child) && !isSymlinkPath(child) {
				out = append(out, findJobRunDirs(child, depth+1)...)
			}
		}
	}
	return out
}

func classifyReportRunPaths(paths []string) ([]string, []string) {
	resumable, rerunnable := []string{}, []string{}
	for _, raw := range paths {
		if !isExistingDir(raw) {
			continue
		}
		if isPlainRegularFile(filepath.Join(raw, "manifest.json")) {
			if mDoc, _ := readExistingJSONMap(filepath.Join(raw, "manifest.json")); stringField(mDoc, "kind") == agentbench.ManifestKind {
				continue
			}
			if trial, err := analysis.ReadTrial(raw, analysis.ReadTrialOptions{}); err == nil && trial != nil &&
				stringField(trial.Run, "execution_mode") == "single" && stringField(trial.Run, "kind") == "run" {
				rerunnable = append(rerunnable, raw)
			}
		}
		if ok, err := catchVal(func() bool {
			mustErr(filepath.Base(filepath.Dir(raw)) == "runs", "")
			batchRoot := filepath.Dir(filepath.Dir(raw))
			meta := must(readExistingJSONMap(filepath.Join(batchRoot, "batch.json")))
			mustErr(len(meta) > 0, "")
			state := must(rt.OpenOrCreateBatchStateWithOptions(rt.BatchOpenOptions{OutputRoot: resolvePathLikePython(batchRoot), Diagnostic: boolField(meta, "diagnostic")}))
			dec := must(rt.NextTrialSelection(state.Plan, must(rt.LoadPlanHistory(state)), rt.HandoffOptions{Workloads: state.Workloads}))
			return dec.State == "resume_required" && dec.InterruptedRun != nil && resolvePathLikePython(dec.InterruptedRun.Path) == resolvePathLikePython(raw)
		}); err == nil && ok {
			resumable = append(resumable, raw)
		}
	}
	return resumable, rerunnable
}

// --- Downloads manager ---

type DownloadRecord struct {
	TaskID          string         `json:"task_id"`
	Kind            string         `json:"kind"`
	Title           string         `json:"title"`
	Format          string         `json:"format"`
	Source          string         `json:"source"`
	SourceURL       string         `json:"source_url"`
	State           string         `json:"state"`
	Stage           string         `json:"stage"`
	DownloadedBytes int64          `json:"downloaded_bytes"`
	TotalBytes      int64          `json:"total_bytes"`
	BytesPerSecond  float64        `json:"bytes_per_second"`
	Percent         *float64       `json:"percent"`
	OutPath         string         `json:"out_path"`
	Error           map[string]any `json:"error"`
	StartedAt       string         `json:"started_at"`
	FinishedAt      *string        `json:"finished_at"`
}

type downloadPlan struct {
	destination, replaceUnit                               string
	keepPartial, preserveDestination, cleanupOnly, managed bool
}

type downloadTask struct {
	mu      sync.Mutex
	record  DownloadRecord
	plan    downloadPlan
	cancel  context.CancelFunc
	stopped bool
	done    chan struct{}
}

func (t *downloadTask) requestStop() {
	callIf(withLockVal(&t.mu, func() context.CancelFunc { t.stopped = true; return t.cancel }))
}
func (t *downloadTask) isStopped() bool { return withLockVal(&t.mu, func() bool { return t.stopped }) }
func (t *downloadTask) snapshot() DownloadRecord {
	return withLockVal(&t.mu, func() DownloadRecord { return t.record })
}

type DownloadManager struct {
	stateDir, uvPath string
	receipts         *ReceiptStore
	hasActiveJobs    func() bool
	onEvent          func(remote.ControlV2Frame)
	httpClient       *provisioning.HTTPClient
	workspaceMu      *sync.Mutex
	assetOpMu        *sync.RWMutex
	mu               sync.Mutex
	closed           bool
	downloads        map[string]*downloadTask
	order            []string
	wg               sync.WaitGroup
}

func (m *DownloadManager) dbRef() *agentDBRef {
	if m.receipts != nil {
		return m.receipts.dbRef
	}
	return nil
}

func (m *DownloadManager) HasActive() bool {
	return withLockVal(&m.mu, func() bool {
		for _, t := range m.downloads {
			if t.snapshot().FinishedAt == nil {
				return true
			}
		}
		return false
	})
}

func (m *DownloadManager) List() []DownloadRecord {
	return withLockVal(&m.mu, func() []DownloadRecord {
		out := make([]DownloadRecord, 0, len(m.order))
		for _, id := range m.order {
			if t := m.downloads[id]; t != nil {
				out = append(out, t.snapshot())
			}
		}
		return out
	})
}

func (m *DownloadManager) Cancel(taskID string) (DownloadRecord, *remote.RPCError) {
	return catchRPC(func() DownloadRecord {
		assertRPC(taskID != "", "", "task_id must be a non-empty string")
		task := withLockVal(&m.mu, func() *downloadTask { return m.downloads[taskID] })
		assertRPC(task != nil, "not_found", "download task not found")
		task.requestStop()
		<-task.done
		return task.snapshot()
	})
}

func (m *DownloadManager) Close() {
	withLock(&m.mu, func() {
		m.closed = true
		for _, t := range m.downloads {
			t.requestStop()
		}
	})
	m.wg.Wait()
}

func (m *DownloadManager) Start(params map[string]any) (DownloadRecord, *remote.RPCError) {
	if m.workspaceMu != nil {
		m.workspaceMu.Lock()
		defer m.workspaceMu.Unlock()
	}
	return catchRPC(func() DownloadRecord {
		rec, plan, err := m.planDownloadTask(params)
		checkRPC(err)
		var task *downloadTask
		var taskCtx context.Context
		withLock(&m.mu, func() {
			assertRPC(!m.closed, "operation_failed", "download manager is closed")
			assertRPC(m.downloads[rec.TaskID] == nil, "conflict", "download task_id already exists")
			for _, ex := range m.downloads {
				assertRPC(ex.snapshot().FinishedAt != nil || ex.plan.destination != plan.destination, "conflict", "download output is already in use")
			}
			if !plan.preserveDestination {
				if info, sErr := os.Stat(plan.destination); sErr == nil {
					names, pErr := provisioning.ExpectedEnginePartNames(params)
					ents, rErr := os.ReadDir(plan.destination)
					resumable := rec.Kind != "engine" || (pErr == nil && rErr == nil && len(names) > 0 && !slices.ContainsFunc(ents, func(e os.DirEntry) bool {
						return !slices.Contains(names, e.Name()) || e.IsDir() || e.Type()&os.ModeSymlink != 0 || isSymlinkPath(filepath.Join(plan.destination, e.Name()))
					}))
					assertRPC(plan.keepPartial && info.IsDir() && resumable, "conflict", "download output already exists")
				}
			}
			var cancel context.CancelFunc
			taskCtx, cancel = context.WithCancel(context.Background())
			task = &downloadTask{record: rec, plan: plan, cancel: cancel, done: make(chan struct{})}
			m.downloads[rec.TaskID], m.order = task, append(m.order, rec.TaskID)
		})
		paramsCopy := cloneMapShallow(params)
		m.wg.Go(func() { defer close(task.done); m.runTask(taskCtx, task, paramsCopy) })
		return task.snapshot()
	})
}

func (m *DownloadManager) planDownloadTask(params map[string]any) (DownloadRecord, downloadPlan, *remote.RPCError) {
	type planned struct {
		rec  DownloadRecord
		plan downloadPlan
	}
	res, err := catchRPC(func() planned {
		reqStringParams(params, []string{"task_id", "kind", "title", "source_url", "source", "format", "out_name"}, true)
		taskID, kind, title, sourceURL, source, format, outName :=
			stringField(params, "task_id"), stringField(params, "kind"), stringField(params, "title"),
			stringField(params, "source_url"), stringField(params, "source"), stringField(params, "format"), stringField(params, "out_name")
		assertRPC((source == "" || source == "huggingface" || source == "modelscope" || source == "github") && (kind == "model" || kind == "engine") && strings.TrimSpace(title) != "", "", "invalid download kind, title, or source")
		managed := kind == "engine" && usesManagedVenv(params)
		if managed {
			for _, k := range []string{"packages", "wheel_urls"} {
				if raw := params[k]; raw != nil {
					list, ok := extractStringSlice(raw)
					assertRPC(ok && !slices.ContainsFunc(list, func(s string) bool { return strings.HasPrefix(s, "-") }), "", k+" must contain package names or URLs")
				}
			}
		}
		assertRPC(sourceURL != "" || managed, "", "source_url is required")
		reqProxyOrigin(params, []string{"proxy_origin"}, false, "invalid_proxy_origin")
		checkRPC(validateHFEndpoint(params["hf_endpoint"]))
		var totalBytes int64
		if raw, exists := params["total_bytes"]; exists {
			v, ok := jsonNumberInt64(raw)
			assertRPC(ok && v >= 0, "", "total_bytes must be a non-negative integer")
			totalBytes = v
		}
		return planned{DownloadRecord{
			TaskID: cmp.Or(taskID, randomHexID()), Kind: kind, Title: title, Format: format,
			Source: source, SourceURL: sourceURL, State: "queued", Stage: "queued", TotalBytes: totalBytes,
			Percent: pick[*float64](totalBytes > 0, new(0.0), nil), StartedAt: nowRFC3339(),
		}, m.reqDownloadPlan(params, kind, sourceURL, outName, managed)}
	})
	return res.rec, res.plan, err
}

func (m *DownloadManager) reqDownloadPlan(params map[string]any, kind, sourceURL, outName string, managed bool) downloadPlan {
	workspaces := allWorkspaces(m.dbRef(), m.stateDir)
	currentWS, keepPartial := workspaces[0], boolField(params, "resume") && !managed
	checkNoSyms := func(dest string) {
		assertRPC(!slices.ContainsFunc([]string{currentWS, filepath.Dir(dest), dest}, isSymlinkPath), "", "download output cannot be a symlink")
	}
	if kind == "model" {
		assertRPC((params["upgrade"] == nil || params["upgrade"] == false) && params["replace_path"] == nil, "", "upgrade and replace_path are only supported for engines")
		src, err := provisioning.ParseResolvableSourceWithEndpoint(strings.TrimRight(provisioning.RewriteModelScopeLegacyURL(sourceURL), "/"), "auto", stringField(params, "hf_endpoint"))
		assertRPC(err == nil, "", "invalid_model_source")
		defaultName := path.Base(src.Repository)
		if src.Path != "" {
			defaultName = pick(src.Kind != "directory", strings.TrimSuffix(path.Base(src.Path), ".gguf"), path.Base(src.Path))
		}
		name := cmp.Or(outName, defaultName)
		checkRPC(validateSafeOutputNameForOS(name, runtime.GOOS))
		dest := filepath.Join(currentWS, "models", name)
		checkNoSyms(dest)
		return downloadPlan{destination: dest, keepPartial: keepPartial}
	}
	upgrade, replaceRaw, expectedFamily := reqBoolParam(params, "upgrade", "upgrade must be a boolean"), "", trimField(params, "family")
	if rawRep := params["replace_path"]; rawRep != nil {
		s, ok := rawRep.(string)
		assertRPC(ok && strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0), "", "replace_path must be a non-empty string")
		assertRPC(upgrade, "", "replace_path requires upgrade=true")
		replaceRaw = s
	}
	assertRPC(!upgrade || expectedFamily != "", "", "family is required for engine upgrade")
	var defaultDest string
	if !(upgrade && managed && replaceRaw != "") {
		fam, rel, trimmedOut := stringField(params, "family"), stringField(params, "release_id"), strings.TrimSpace(outName)
		assertRPC(validServiceID(fam) && validServiceID(rel), "", "invalid engine family or release_id")
		assertRPC(trimmedOut == "" || validServiceID(trimmedOut), "", "invalid engine out_name")
		name := cmp.Or(trimmedOut, fam+"-"+rel)
		checkRPC(validateSafeOutputNameForOS(name, runtime.GOOS))
		defaultDest = filepath.Join(currentWS, "engines", name)
		checkNoSyms(defaultDest)
	}
	targetWS := replaceTargetWorkspace(replaceRaw, workspaces)
	if upgrade && managed {
		dest := defaultDest
		if replaceRaw != "" {
			dest = reqManagedEngineUnit(replaceRaw, targetWS)
		}
		assertRPC(dest != "" && isExistingDir(dest), "not_found", "managed engine venv not found")
		if err := provisioning.ValidateManagedVenvTarget(dest, expectedFamily); err != nil {
			checkRPC(rpcErrInvalid(err.Error()))
		}
		checkRPC(m.requireEngineIdle(dest))
		return downloadPlan{destination: dest, preserveDestination: true, managed: true}
	}
	if replaceRaw == "" {
		return downloadPlan{destination: defaultDest, keepPartial: keepPartial}
	}
	replaceUnit := reqManagedEngineUnit(replaceRaw, targetWS)
	assertRPC(replaceUnit != "", "", "replace_path must point to a managed engine directory")
	assertRPC(replaceUnit != resolvePathLikePython(defaultDest), "conflict", "upgrade destination matches replace_path")
	assertRPC(readManagedEngineFamily(replaceUnit) == expectedFamily, "", "replace_path family mismatch")
	checkRPC(m.requireEngineIdle(replaceUnit))
	_, statErr := os.Stat(defaultDest)
	cleanupOnly := statErr == nil && canReusePreparedUpgradeDest(defaultDest, expectedFamily, params)
	return downloadPlan{destination: defaultDest, keepPartial: keepPartial, preserveDestination: cleanupOnly, cleanupOnly: cleanupOnly, replaceUnit: replaceUnit}
}

func canReusePreparedUpgradeDest(dest, expectedFamily string, params map[string]any) bool {
	if !isExistingDir(dest) || isSymlinkPath(dest) || readManagedEngineFamily(dest) != expectedFamily {
		return false
	}
	destReal, err := filepath.EvalSymlinks(dest)
	if err != nil {
		return false
	}
	usableBin := func(exe string) bool {
		if exe == "" || !isPlainRegularFile(exe) {
			return false
		}
		res, err := filepath.EvalSymlinks(exe)
		if err != nil || (res != destReal && !isPathStrictlyWithin(res, destReal)) {
			return false
		}
		if runtime.GOOS == "windows" {
			return true
		}
		info, err := os.Stat(res)
		return err == nil && info.Mode()&0o111 != 0
	}
	if trimField(params, "runtime_profile") == "" {
		if doc, err := readExistingJSONMap(filepath.Join(dest, "engine-prepare.json")); err == nil && doc != nil {
			reqURL, docURL := trimField(params, "source_url"), trimField(doc, "source_url")
			reqSHA, docSHA := strings.ToLower(trimField(params, "expected_sha256")), strings.ToLower(trimField(doc, "sha256"))
			if (reqURL != "" && docURL != reqURL) || (reqSHA != "" && docSHA != reqSHA) {
				return false
			}
			specs, sErr := provisioning.NormalizeRuntimeSpecs(map[string]any{
				"source_url": cmp.Or(reqURL, docURL), "runtime_profile": params["runtime_profile"],
				"runtime_source_url": params["runtime_source_url"], "runtime_expected_sha256": params["runtime_expected_sha256"],
				"runtime_sources": params["runtime_sources"],
			})
			if sErr != nil {
				return false
			}
			if len(specs) > 0 {
				recorded := extractAnyMapSlice(doc["runtime_archives"])
				if len(recorded) < len(specs) {
					return false
				}
				for _, spec := range specs {
					if !slices.ContainsFunc(recorded, func(rec map[string]any) bool {
						return trimField(rec, "source_url") == spec.URL && (spec.ExpectedSHA256 == "" || strings.ToLower(trimField(rec, "sha256")) == spec.ExpectedSHA256)
					}) {
						return false
					}
				}
			}
			return usableBin(trimField(doc, "engine"))
		}
	}
	doc, err := readExistingJSONMap(filepath.Join(dest, "runtime-receipt.json"))
	if err != nil || doc == nil {
		return false
	}
	if reqProf := trimField(params, "runtime_profile"); reqProf != "" && trimField(doc, "profile") != reqProf {
		return false
	}
	byRole := map[string]map[string]any{}
	for _, item := range extractAnyMapSlice(doc["archives"]) {
		byRole[stringField(item, "role")] = item
	}
	for _, c := range [2][3]string{{"engine", "source_url", "expected_sha256"}, {"runtime", "runtime_source_url", "runtime_expected_sha256"}} {
		reqURL, reqSHA := trimField(params, c[1]), strings.ToLower(trimField(params, c[2]))
		if reqURL == "" && reqSHA == "" {
			continue
		}
		entry := byRole[c[0]]
		if entry == nil || (reqURL != "" && cmp.Or(trimField(entry, "source_url"), trimField(entry, "url")) != reqURL) ||
			(reqSHA != "" && strings.ToLower(trimField(entry, "sha256")) != reqSHA) {
			return false
		}
	}
	relBin := trimField(doc, "engine_binary")
	return relBin != "" && usableBin(filepath.Join(dest, filepath.FromSlash(strings.ReplaceAll(relBin, "\\", "/"))))
}

func (m *DownloadManager) requireEngineIdle(targetDir string) *remote.RPCError {
	if (m.hasActiveJobs != nil && m.hasActiveJobs()) || hasActiveJobsInDB(m.dbRef(), m.stateDir) {
		return rpcErr("run_active", "benchmark run is active on this node")
	}
	return pick[*remote.RPCError](isEngineDirInUse(targetDir, m.receipts), rpcErr("service_active", "engine is in use by an active service"), nil)
}

func (m *DownloadManager) runTask(ctx context.Context, task *downloadTask, params map[string]any) {
	completedBytes, succeeded, started := int64(0), false, false
	var workerErr, cleanupErr map[string]any
	if !task.isStopped() {
		if task.plan.cleanupOnly {
			succeeded = true
		} else if mkErr := os.MkdirAll(filepath.Dir(task.plan.destination), 0o755); mkErr != nil {
			workerErr = errMap("download_failed", mkErr.Error())
		} else {
			started = true
			completedBytes, succeeded, workerErr = m.executeWorker(ctx, task, params)
		}
	}
	if succeeded {
		if ru := task.plan.replaceUnit; ru != "" && ru != resolvePathLikePython(task.plan.destination) {
			func() {
				if m.assetOpMu != nil {
					m.assetOpMu.Lock()
					defer m.assetOpMu.Unlock()
				}
				if err := m.requireEngineIdle(ru); err != nil {
					cleanupErr = errMap(err.Code, err.Message)
				} else if _, handled, err := deleteManagedEngineDir(ru, replaceTargetWorkspace(ru, allWorkspaces(m.dbRef(), m.stateDir))); err != nil {
					cleanupErr = errMap("cleanup_failed", err.Message)
				} else if !handled {
					cleanupErr = errMap("cleanup_failed", "replace_path is not a managed engine directory")
				}
			}()
		}
	} else if errCode := stringField(workerErr, "code"); started && !task.plan.preserveDestination && stringField(workerErr, "message") != "output_exists" && isExistingDir(task.plan.destination) &&
		(!task.plan.keepPartial || errCode == "checksum_mismatch" || errCode == "engine_checksum_mismatch" || (task.isStopped() && task.record.Kind == "engine")) {
		if err := os.RemoveAll(task.plan.destination); err != nil {
			if workerErr == nil {
				workerErr = errMap("cleanup_failed", err.Error())
			} else {
				workerErr["cleanup_warning"] = err.Error()
			}
		}
	}
	snap := withLockVal(&task.mu, func() DownloadRecord {
		r := &task.record
		switch {
		case succeeded:
			if received := max(r.DownloadedBytes, completedBytes); received > 0 {
				r.DownloadedBytes, r.TotalBytes = received, received
			}
			r.OutPath = task.plan.destination
			if cleanupErr != nil {
				r.State, r.Error = "failed", cleanupErr
			} else {
				r.State, r.Percent = "done", new(100.0)
			}
		case task.stopped && stringField(workerErr, "code") != "cleanup_failed":
			r.State = "cancelled"
		default:
			r.State, r.Error = "failed", pick(workerErr != nil, workerErr, errMap("download_failed", "worker exited"))
		}
		r.Stage, r.BytesPerSecond, r.FinishedAt = r.State, 0, new(nowRFC3339())
		return *r
	})
	emitControlEvent(m.onEvent, remote.EventDownloadUpdated, map[string]any{"download": snap})
}

func (m *DownloadManager) executeWorker(ctx context.Context, task *downloadTask, params map[string]any) (int64, bool, map[string]any) {
	if task.isStopped() || ctx.Err() != nil {
		return 0, false, nil
	}
	emitUpdate := func(fn func(*DownloadRecord) bool) {
		if snap := withLockVal(&task.mu, func() *DownloadRecord {
			return pick[*DownloadRecord](!task.stopped && fn(&task.record), new(task.record), nil)
		}); snap != nil {
			emitControlEvent(m.onEvent, remote.EventDownloadUpdated, map[string]any{"download": *snap})
		}
	}
	emitUpdate(func(r *DownloadRecord) bool { r.State, r.Stage = "downloading", "starting"; return true })
	progressCB := func(prog provisioning.TransferProgress) {
		if prog.Stage == "" {
			return
		}
		emitUpdate(func(r *DownloadRecord) bool {
			total := pick(deref(prog.TotalBytes) > 0, deref(prog.TotalBytes), r.TotalBytes)
			var pct *float64
			if prog.Percent != nil {
				pct = new(*prog.Percent)
			} else if total > 0 {
				pct = new(math.Round(min(100.0, 100.0*float64(prog.DownloadedBytes)/float64(total))*100) / 100)
			}
			r.State, r.Stage, r.DownloadedBytes, r.TotalBytes, r.BytesPerSecond, r.Percent =
				pick(strings.HasPrefix(prog.Stage, "downloading"), "downloading", "preparing"), prog.Stage, prog.DownloadedBytes, total, deref(prog.BytesPerSecond), pct
			return true
		})
	}
	dest, mode := task.plan.destination, "binary"
	completedBytes, err := catchVal(func() int64 {
		switch {
		case task.record.Kind == "model":
			mode = "model"
			return m.reqModelDownload(ctx, dest, params, progressCB)
		case task.plan.managed || usesManagedVenv(params):
			mode = "managed_venv"
			must(provisioning.PrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
				OutDir: dest, Family: trimField(params, "family"), Packages: coerceStrings(params["packages"]), WheelURLs: coerceStrings(params["wheel_urls"]),
				Python: trimField(params, "python"), Version: stringField(params, "version"), ReleaseID: stringField(params, "release_id"),
				BuildID: stringField(params, "build_id"), SourceURL: stringField(params, "source_url"), ProxyOrigin: trimField(params, "proxy_origin"),
				Upgrade: boolField(params, "upgrade"), UVPath: m.uvPath, UVTimeout: parseTimeoutSeconds(params["timeout_seconds"]), Emitter: provisioning.NewProgressEmitter(nil, progressCB),
			}))
			return 0
		default:
			source := firstTrimmed(params["source_url"], params["source"])
			mustErr(source != "", "engine source URL is required")
			details := must(provisioning.PrepareEngine(ctx, provisioning.EnginePrepareOptions{
				Source: source, OutDir: dest, ExpectedSHA256: trimField(params, "expected_sha256"), Profile: trimField(params, "runtime_profile"),
				RuntimeSources: must(provisioning.NormalizeRuntimeSpecs(params)), ProxyOrigin: trimField(params, "proxy_origin"), Resume: boolField(params, "resume"),
				Timeout: parseTimeoutSeconds(params["timeout_seconds"]), Emitter: provisioning.NewProgressEmitter(nil, progressCB), Client: m.httpClient,
			}))
			b, _ := jsonNumberFloat(details["bytes"])
			return int64(b)
		}
	})
	if err != nil {
		return 0, false, mapProvisioningDownloadError(err, mode)
	}
	return completedBytes, !task.isStopped() && ctx.Err() == nil, nil
}

func (m *DownloadManager) reqModelDownload(ctx context.Context, dest string, params map[string]any, progressCB provisioning.ProgressCallback) int64 {
	trimmed := strings.TrimRight(provisioning.RewriteModelScopeLegacyURL(trimField(params, "source_url")), "/")
	hfEndpoint, proxyOrigin, tokenEnv, timeout := trimField(params, "hf_endpoint"), trimField(params, "proxy_origin"), trimField(params, "token_env"), parseTimeoutSeconds(params["timeout_seconds"])
	source := must(provisioning.ParseResolvableSourceWithEndpoint(trimmed, trimField(params, "model_kind"), hfEndpoint))
	pinnedURL := trimmed
	if !(len(source.Ref) == 40 && isHexString(source.Ref)) {
		resolved := must(provisioning.ResolveModelURL(ctx, provisioning.ModelResolveOptions{
			URL: trimmed, Kind: source.Kind, TokenEnv: tokenEnv, Timeout: timeout, ProxyOrigin: proxyOrigin, HFEndpoint: hfEndpoint, Client: m.httpClient,
		}))
		if pinnedURL = stringField(resolved, "pinned_url"); pinnedURL == "" {
			check(provisioning.NewPrepError("model_resolve_failed", 2, provisioning.FailureDetails("resolve", "upstream_http_error")))
		}
	}
	var companions []provisioning.ModelCompanionSpec
	if raw := params["companions"]; raw != nil {
		if enc, mErr := json.Marshal(raw); mErr != nil || json.Unmarshal(enc, &companions) != nil {
			check(provisioning.NewPrepError("invalid_model_source", 2, nil))
		}
	}
	expectedSHA := strings.ToLower(trimField(params, "expected_sha256"))
	details := must(provisioning.AcquireModel(ctx, provisioning.ModelAcquireOptions{
		Source: pinnedURL, OutDir: dest, Kind: source.Kind, TokenEnv: tokenEnv, Timeout: timeout, ProxyOrigin: proxyOrigin,
		HFEndpoint: hfEndpoint, Resume: boolField(params, "resume"), RequirePinned: true, ExpectedSHA256: pick(len(expectedSHA) == 64 && isHexString(expectedSHA), expectedSHA, ""),
		Companions: companions, OnProgress: progressCB, Client: m.httpClient,
	}))
	if expectedSHA != "" && strings.ToLower(trimField(details, "sha256")) != expectedSHA && strings.ToLower(trimField(details, "primary_sha256")) != expectedSHA {
		check(provisioning.NewPrepError("checksum_mismatch", 2, nil))
	}
	b, _ := jsonNumberFloat(details["bytes"])
	return int64(b)
}

func mapProvisioningDownloadError(err error, mode string) map[string]any {
	if prep, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		cause, code, msg := trimField(prep.Details, "failure_cause"), cmp.Or(prep.Reason, "download_failed"), cmp.Or(prep.Reason, "download_failed")
		if mode == "managed_venv" {
			code, msg = pick(code == "invalid_input" || code == "invalid_proxy_origin", "download_failed", cmp.Or(code, "engine_install_failed")), cmp.Or(cause, prep.Reason)
		} else if mode == "binary" {
			code, msg = cmp.Or(cause, "engine_install_failed"), cmp.Or(prep.Reason, "engine_install_failed")
		}
		payload, safe := errMap(code, msg), map[string]any{}
		setNonEmpty(safe, "failure_stage", stringField(prep.Details, "failure_stage"))
		setNonEmpty(safe, "failure_cause", stringField(prep.Details, "failure_cause"))
		if len(safe) > 0 {
			payload["details"] = safe
		}
		return payload
	}
	if ce, ok := errors.AsType[*evidence.ContractError](err); ok {
		return errMap("invalid_params", ce.Error())
	}
	return pick(errors.Is(err, context.Canceled), errMap("cancelled", "cancelled"), errMap("download_failed", err.Error()))
}

func usesManagedVenv(params map[string]any) bool {
	if t := trimField(params, "install_mode"); t != "" {
		return t == "managed_venv"
	}
	return len(coerceStrings(params["packages"])) > 0 || len(coerceStrings(params["wheel_urls"])) > 0
}

func validateHFEndpoint(raw any) *remote.RPCError {
	if raw == nil {
		return nil
	}
	s, ok := raw.(string)
	u, err := url.Parse(s)
	if !ok || s == "" || err != nil || strings.ContainsAny(s, "?#") || strings.ContainsFunc(s, func(r rune) bool { return r < 33 || r >= 127 }) ||
		!strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Host == "" || strings.HasSuffix(u.Host, ":") || strings.Contains(u.Host, "@") || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
		return rpcErrInvalid("invalid_hf_endpoint")
	}
	if pStr := u.Port(); pStr != "" {
		if p, pErr := strconv.Atoi(pStr); pErr != nil || p < 1 || p > 65535 || strings.ContainsFunc(pStr, func(r rune) bool { return r < '0' || r > '9' }) {
			return rpcErrInvalid("invalid_hf_endpoint")
		}
	}
	return nil
}

func validateSafeOutputNameForOS(name, goos string) *remote.RPCError {
	if name == "" || name == "." || name == ".." || name != strings.TrimSpace(name) ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 32 || strings.ContainsRune(`/\:<>|?*"`, r) }) {
		return rpcErrInvalid("invalid download output name")
	}
	if goos == "windows" {
		s := strings.ToUpper(strings.SplitN(strings.TrimRight(name, ". "), ".", 2)[0])
		if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || s == "CON" || s == "PRN" || s == "AUX" || s == "NUL" ||
			(len(s) == 4 && (strings.HasPrefix(s, "COM") || strings.HasPrefix(s, "LPT")) && s[3] >= '1' && s[3] <= '9') {
			return rpcErrInvalid("invalid download output name")
		}
	}
	return nil
}

func reqManagedEngineUnit(rawPath, workspace string) string {
	if strings.TrimSpace(rawPath) == "" || strings.ContainsRune(rawPath, 0) {
		return ""
	}
	assertRPC(!isSymlinkPath(workspace), "", "asset_delete_symlink_refused")
	target, ws := filepath.Clean(rawPath), filepath.Clean(workspace)
	if !isPathStrictlyWithin(target, ws) {
		ws = resolvePathLikePython(ws)
	}
	if !isPathStrictlyWithin(target, ws) || hasParentTraversalSegment(rawPath) {
		return ""
	}
	checkRPC(checkNoSymlinkAncestors(rawPath, ws, "asset_delete_symlink_refused"))
	if resolved, err := filepath.EvalSymlinks(managedDeleteUnit(target, ws)); err == nil && filepath.Dir(resolved) == resolvePathLikePython(filepath.Join(ws, "engines")) && isExistingDir(resolved) {
		return resolved
	}
	return ""
}

func replaceTargetWorkspace(rawPath string, workspaces []string) string {
	if valid, ok := validAbsolutePath(rawPath); ok {
		return cmp.Or(owningWorkspace(valid, workspaces), workspaces[0])
	}
	return workspaces[0]
}

func isHexString(s string) bool { _, err := hex.DecodeString(s); return err == nil }
func parseTimeoutSeconds(raw any) time.Duration {
	if f, ok := jsonNumberFloat(raw); ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f != 0 {
		return time.Duration(f * float64(time.Second))
	}
	return 0
}

// --- SQLite state store & shared package helpers ---

type remoteJobRow struct {
	JobID, State, JobJSON, AgentBenchResultJSON, UpdatedAt string
	CancelRequested                                        bool
}

type agentDB struct{ db *store.DB }

type agentDBRef struct {
	stateDir string
	mu       sync.Mutex
	db       *agentDB
	closed   bool
}

func openAgentDB(stateDir string) (*agentDB, error) {
	return catchVal(func() *agentDB {
		resolved := filepath.Clean(strings.TrimSpace(stateDir))
		mustErr(resolved != "" && resolved != ".", "remotenode: stateDir is required for remote-agent.db")
		db := must(store.Open(filepath.Join(resolved, AgentDBFileName), store.OpenOptions{RootDir: resolved, SynchronousFull: true, AllowDeleteFallback: true}))
		ok := false
		defer func() {
			if !ok {
				_ = db.Close()
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var ver int
		check(db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver))
		mustErr(ver <= agentDBSchemaVersion, fmt.Sprintf("remotenode: unsupported remote-agent.db schema version %d > %d", ver, agentDBSchemaVersion))
		if ver < agentDBSchemaVersion {
			check(db.WriteTx(ctx, func(tx *sql.Tx) error {
				if ver == 1 {
					_, _ = tx.ExecContext(ctx, `ALTER TABLE remote_jobs ADD COLUMN agent_bench_result_json TEXT NOT NULL DEFAULT '';`)
				}
				_, e := tx.ExecContext(ctx, agentDBSchemaDDL)
				return e
			}))
		}
		ok = true
		return &agentDB{db: db}
	})
}

func (d *agentDB) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	return d.db.Close()
}
func agentDBNowUTC() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func agentDBFileExists(stateDir string) bool {
	return strings.TrimSpace(stateDir) != "" && fileio.IsRegularNonSymlink(filepath.Join(stateDir, AgentDBFileName))
}
func (h *agentDBRef) Close() error {
	if h == nil {
		return nil
	}
	return withLockVal(&h.mu, func() *agentDB { d := h.db; h.closed, h.db = true, nil; return d }).Close()
}

func withAgentDBCtx(ref *agentDBRef, stateDir string, create bool, fn func(context.Context, *agentDB) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
	defer cancel()
	if ref != nil {
		ref.mu.Lock()
		if ref.db == nil && !ref.closed && (create || agentDBFileExists(ref.stateDir)) {
			if opened, err := openAgentDB(ref.stateDir); err != nil {
				ref.mu.Unlock()
				return err
			} else {
				ref.db = opened
			}
		}
		if ref.db != nil || !ref.closed {
			err := fn(ctx, ref.db)
			ref.mu.Unlock()
			return err
		}
		stateDir = ref.stateDir
		ref.mu.Unlock()
	}
	if strings.TrimSpace(stateDir) == "" || (!create && !agentDBFileExists(stateDir)) {
		return fn(ctx, nil)
	}
	db, err := openAgentDB(stateDir)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return fn(ctx, db)
}

func readDB[T any](ref *agentDBRef, stateDir string, fn func(context.Context, *agentDB) (T, error)) (out T, err error) {
	err = withAgentDBCtx(ref, stateDir, false, func(ctx context.Context, db *agentDB) error {
		if db == nil {
			return nil
		}
		var rErr error
		out, rErr = fn(ctx, db)
		return rErr
	})
	return
}

func execDBWrite(ref *agentDBRef, stateDir string, create bool, query string, args ...any) error {
	return withAgentDBCtx(ref, stateDir, create, func(ctx context.Context, db *agentDB) error {
		if db == nil {
			return nil
		}
		return db.execWrite(ctx, query, args...)
	})
}

func queryDBExists(ref *agentDBRef, stateDir, query string, args ...any) (bool, error) {
	return readDB(ref, stateDir, func(ctx context.Context, db *agentDB) (bool, error) {
		var one int
		err := db.db.Reader.QueryRowContext(ctx, query, args...).Scan(&one)
		return err == nil, pick[error](err == sql.ErrNoRows, nil, err)
	})
}

func queryDBJobs(ref *agentDBRef, stateDir, where string, args ...any) []remoteJobRow {
	rows, _ := readDB(ref, stateDir, func(ctx context.Context, db *agentDB) ([]remoteJobRow, error) {
		return db.queryJobs(ctx, where, args...)
	})
	return rows
}

func setConfigKVJSON(ref *agentDBRef, stateDir, key string, val any) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	return withAgentDBCtx(ref, stateDir, true, func(ctx context.Context, db *agentDB) error { return db.SetConfigKV(ctx, key, string(raw)) })
}

func (d *agentDB) execWrite(ctx context.Context, query string, args ...any) error {
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, query, args...); return err })
}
func (d *agentDB) SetConfigKV(ctx context.Context, key, valueJSON string) error {
	return d.execWrite(ctx, `INSERT INTO agent_config_kv (key, value_json, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at;`, key, valueJSON, agentDBNowUTC())
}

type dbQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func queryDBRows[T any](ctx context.Context, r dbQuerier, query string, args []any, scan func(*sql.Rows) (T, bool, error)) ([]T, error) {
	rows, err := r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		if item, keep, sErr := scan(rows); sErr != nil {
			return nil, sErr
		} else if keep {
			out = append(out, item)
		}
	}
	return out, rows.Err()
}

func (d *agentDB) queryServices(ctx context.Context, query string, args ...any) ([]ServiceRecord, error) {
	return queryDBRows(ctx, d.db.Reader, query, args, func(rows *sql.Rows) (ServiceRecord, bool, error) {
		var sid, raw string
		var rec ServiceRecord
		if err := rows.Scan(&sid, &raw); err != nil || json.Unmarshal([]byte(raw), &rec) != nil || (sid != "" && rec.ServiceID != sid) {
			return rec, false, err
		}
		rec.Endpoint, rec.State = cmp.Or(rec.Endpoint, resolveServiceEndpoint(rec)), cmp.Or(rec.State, rec.Status)
		return rec, true, nil
	})
}

func (d *agentDB) UpsertRemoteJobsBatch(ctx context.Context, rows []remoteJobRow) error {
	if len(rows) == 0 {
		return nil
	}
	now := agentDBNowUTC()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx, `INSERT INTO remote_jobs (job_id, state, cancel_requested, job_json, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(job_id) DO UPDATE SET state = excluded.state, cancel_requested = MAX(remote_jobs.cancel_requested, excluded.cancel_requested), job_json = excluded.job_json, updated_at = excluded.updated_at WHERE remote_jobs.state NOT IN ('done', 'failed', 'cancelled');`,
				r.JobID, r.State, pick(r.CancelRequested, 1, 0), r.JobJSON, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *agentDB) queryJobs(ctx context.Context, where string, args ...any) ([]remoteJobRow, error) {
	return queryDBRows(ctx, d.db.Reader, `SELECT job_id, state, cancel_requested, job_json, agent_bench_result_json, updated_at FROM remote_jobs `+where+`;`, args, func(rows *sql.Rows) (remoteJobRow, bool, error) {
		var r remoteJobRow
		var c int
		err := rows.Scan(&r.JobID, &r.State, &c, &r.JobJSON, &r.AgentBenchResultJSON, &r.UpdatedAt)
		r.CancelRequested = c != 0
		return r, true, err
	})
}

func (d *agentDB) ReconcileActiveRemoteJobs(ctx context.Context, finishedAt string) (int, error) {
	updated := 0
	err := d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		return catchErr(func() {
			stale := must(queryDBRows(ctx, tx, `SELECT job_id, job_json FROM remote_jobs WHERE state IN ('running', 'starting', 'queued');`, nil, func(rows *sql.Rows) ([2]string, bool, error) {
				var it [2]string
				return it, true, rows.Scan(&it[0], &it[1])
			}))
			now := agentDBNowUTC()
			for _, it := range stale {
				doc, _ := decodeJSONObject([]byte(it[1]))
				if doc == nil {
					doc = map[string]any{"job_id": it[0]}
				}
				doc["task_id"], doc["state"], doc["status"] = cmp.Or(stringField(doc, "task_id"), it[0]), "failed", "failed"
				doc["code"] = pick[any](doc["code"] == nil, 4, doc["code"])
				doc["finished_at"], doc["error"] = cmp.Or(stringField(doc, "finished_at"), finishedAt), jobErrMap("agent_restarted", "node agent restarted before benchmark completed", []string{"agent_restarted"})
				if rawNext, mErr := json.Marshal(doc); mErr == nil {
					must(tx.ExecContext(ctx, `UPDATE remote_jobs SET state = 'failed', job_json = ?, updated_at = ? WHERE job_id = ?;`, string(rawNext), now, it[0]))
					updated++
				}
			}
		})
	})
	return updated, err
}

func validAbsolutePath(raw string) (string, bool) {
	if strings.TrimSpace(raw) == "" || strings.ContainsRune(raw, 0) || !filepath.IsAbs(raw) {
		return "", false
	}
	return filepath.Clean(raw), true
}
func isSymlinkPath(path string) bool      { return fileio.IsLinkedPath(path) }
func isPlainRegularFile(path string) bool { return fileio.IsRegularNonSymlink(path) }
func isExistingDir(path string) bool      { return fileio.IsDir(path) }
func resolvePathLikePython(raw string) string {
	if resolved, err := evidence.ResolvePath(raw); err == nil {
		return resolved
	}
	return filepath.Clean(raw)
}
func isPathStrictlyWithin(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
func pathWithin(target, root string) bool {
	return target == root || isPathStrictlyWithin(target, root)
}
func pathsOverlap(a, b string) bool {
	return a == b || isPathStrictlyWithin(a, b) || isPathStrictlyWithin(b, a)
}
func isPathWithinRoots(target string, roots []string) bool {
	rt := resolvePathLikePython(target)
	return slices.ContainsFunc(roots, func(root string) bool { return pathWithin(rt, resolvePathLikePython(root)) })
}
func hasParentTraversalSegment(raw string) bool {
	return slices.Contains(strings.FieldsFunc(raw, func(r rune) bool { return r == filepath.Separator || r == '/' }), "..")
}

func checkNoSymlinkAncestors(target, root, errMsg string) *remote.RPCError {
	cleanRoot, cleanTarget := filepath.Clean(root), filepath.Clean(target)
	if isSymlinkPath(cleanRoot) || isSymlinkPath(cleanTarget) {
		return rpcErrInvalid(errMsg)
	}
	for cur := filepath.Dir(cleanTarget); cur != cleanRoot && isPathStrictlyWithin(cur, cleanRoot); cur = filepath.Dir(cur) {
		if isSymlinkPath(cur) {
			return rpcErrInvalid(errMsg)
		}
	}
	return nil
}

func getConfigKV(ref *agentDBRef, stateDir, key string) (v string, ok bool) {
	_, _ = readDB(ref, stateDir, func(ctx context.Context, db *agentDB) (int, error) {
		ok = db.db.Reader.QueryRowContext(ctx, `SELECT value_json FROM agent_config_kv WHERE key = ?;`, key).Scan(&v) == nil
		return 0, nil
	})
	return
}

func loadWorkspaces(ref *agentDBRef, stateDir string) (string, []string) {
	base := filepath.Clean(stateDir)
	if abs, err := filepath.Abs(stateDir); err == nil {
		base = abs
	}
	current := filepath.Join(base, "workspace")
	raw, ok := getConfigKV(ref, stateDir, kvKeyWorkspace)
	doc, err := decodeJSONObject([]byte(raw))
	if !ok || err != nil {
		return current, nil
	}
	if valid, ok := validAbsolutePath(stringField(doc, "path")); ok {
		current = valid
	}
	var prev []string
	for _, s := range coerceStrings(doc["previous"]) {
		if valid, ok := validAbsolutePath(s); ok && valid != current {
			prev = append(prev, valid)
		}
	}
	return current, dedupe(prev)
}

func allWorkspaces(ref *agentDBRef, stateDir string) []string {
	cur, prev := loadWorkspaces(ref, stateDir)
	return append([]string{cur}, prev...)
}

func reqModelRootPath(raw string, requireDir bool) string {
	_, ok := validAbsolutePath(raw)
	assertRPC(ok, "", "model root must be a non-empty absolute path")
	resolved := resolvePathLikePython(raw)
	assertRPC(!requireDir || isExistingDir(resolved), "", "model root must be an existing directory")
	return resolved
}

func reqModelRootsList(rawPaths []string, primary string, requireDir bool) []string {
	pReal, out := resolvePathLikePython(primary), make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		if resolved := reqModelRootPath(raw, requireDir); resolved != pReal {
			out = append(out, resolved)
		}
	}
	return dedupe(out)
}

func reqModelRoots(ref *agentDBRef, stateDir string) (string, []string, string) {
	cur, _ := loadWorkspaces(ref, stateDir)
	primary := filepath.Join(cur, "models")
	raw, found := getConfigKV(ref, stateDir, kvKeyModelRoots)
	if !found {
		return primary, []string{}, cur
	}
	var parsed []string
	assertRPC(json.Unmarshal([]byte(raw), &parsed) == nil, "", "extra_roots must be a list")
	return primary, reqModelRootsList(parsed, primary, false), cur
}

func workspaceSubRoots(ref *agentDBRef, stateDir, sub string, extra []string) []string {
	cur, prev := loadWorkspaces(ref, stateDir)
	roots := append([]string{filepath.Join(cur, sub)}, extra...)
	for _, ws := range prev {
		if cand := filepath.Join(ws, sub); isExistingDir(cand) {
			roots = append(roots, cand)
		}
	}
	return dedupe(roots)
}

func reqModelScanRoots(ref *agentDBRef, stateDir string, params map[string]any) ([]string, bool) {
	if custom, present := reqStringSliceParam(params, "models_roots"); present {
		return custom, true
	}
	_, extra, _ := reqModelRoots(ref, stateDir)
	return workspaceSubRoots(ref, stateDir, "models", extra), false
}

func owningWorkspace(target string, workspaces []string) string {
	for _, ws := range workspaces {
		for _, cand := range dedupe([]string{ws, resolvePathLikePython(ws)}) {
			if isPathStrictlyWithin(target, filepath.Join(cand, "engines")) || isPathStrictlyWithin(target, filepath.Join(cand, "models")) {
				return cand
			}
		}
	}
	return ""
}

func managedDeleteUnit(target, workspace string) string {
	if modelsRoot := filepath.Join(workspace, "models"); isPathStrictlyWithin(target, modelsRoot) {
		if parent := filepath.Dir(target); isPathStrictlyWithin(parent, modelsRoot) && isPlainRegularFile(filepath.Join(parent, "source.json")) {
			return parent
		}
	}
	for cur, enginesRoot := target, filepath.Join(workspace, "engines"); isPathStrictlyWithin(cur, enginesRoot); cur = filepath.Dir(cur) {
		if isExistingDir(cur) && (isPlainRegularFile(filepath.Join(cur, "engine-prepare.json")) || isPlainRegularFile(filepath.Join(cur, "runtime-receipt.json")) ||
			isPlainRegularFile(filepath.Join(cur, "installation.json")) || provisioning.ReadManagedEngineReceipt(cur) != nil) {
			return cur
		}
	}
	return target
}

func decodeJSONObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, cmp.Or(err, errors.New("expected JSON object"))
	}
	return doc, nil
}

func readExistingJSONMap(path string) (map[string]any, error) {
	raw, err := readRegularNoSymlink(path)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(bytes.TrimSpace(raw)) == 0) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeJSONObject(raw)
}

func writeAtomicPrivateFile(path string, data []byte, perm os.FileMode) error {
	if err := evidence.AtomicBytes(path, data); err != nil {
		return err
	}
	if runtime.GOOS != "windows" && perm != 0o600 {
		return os.Chmod(path, perm)
	}
	return nil
}

func writeAtomicPrivateJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return evidence.AtomicBytes(path, append(data, '\n'))
}

func dedupe[T comparable](items []T) []T {
	seen, out := make(map[T]struct{}, len(items)), make([]T, 0, len(items))
	for _, item := range items {
		if _, dup := seen[item]; !dup {
			seen[item], out = struct{}{}, append(out, item)
		}
	}
	return out
}

func mapSlice[A, B any](in []A, fn func(A) B) []B {
	out := make([]B, len(in))
	for i, item := range in {
		out[i] = fn(item)
	}
	return out
}

func coerceStrings(raw any) []string                     { list, _ := extractStringSlice(raw); return list }
func stringField(m map[string]any, key string) string    { s, _ := m[key].(string); return s }
func trimField(m map[string]any, key string) string      { return strings.TrimSpace(stringField(m, key)) }
func boolField(m map[string]any, key string) bool        { b, _ := m[key].(bool); return b }
func subMap(m map[string]any, key string) map[string]any { v, _ := m[key].(map[string]any); return v }
func setNonEmpty(m map[string]any, k, v string) {
	if v != "" {
		m[k] = v
	}
}
func firstNonEmptyString(values ...any) string {
	for _, val := range values {
		if s, ok := val.(string); ok && s != "" {
			return s
		}
	}
	return ""
}
func firstTrimmed(values ...any) string { return strings.TrimSpace(firstNonEmptyString(values...)) }
func firstOr(s []string, fallback string) string {
	if len(s) > 0 && s[0] != "" {
		return s[0]
	}
	return fallback
}

func extractStringSlice(raw any) ([]string, bool) {
	if s, ok := raw.([]string); ok {
		return slices.Clone(s), true
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(items))
	for i, item := range items {
		if s, ok := item.(string); !ok {
			return nil, false
		} else {
			out[i] = s
		}
	}
	return out, true
}

func extractAnyMapSlice(raw any) []map[string]any {
	if s, ok := raw.([]map[string]any); ok {
		return s
	}
	items, _ := raw.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func jsonNumberFloat(raw any) (float64, bool) {
	switch v := raw.(type) {
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case float64:
		return v, true
	case float32:
		return float64(v), true
	}
	n, ok := jsonNumberInt(raw)
	return float64(n), ok
}

func jsonNumberInt64(raw any) (int64, bool) {
	switch v := raw.(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil && !strings.ContainsAny(v.String(), ".eE")
	case int:
		return int64(v), true
	case int64:
		return v, true
	case int32:
		return int64(v), true
	case uint64:
		return int64(v), v <= math.MaxInt64
	}
	return 0, false
}

func jsonNumberInt(raw any) (int, bool) {
	n, ok := jsonNumberInt64(raw)
	return int(n), ok && n >= math.MinInt && n <= math.MaxInt
}
func extractOptionalInt(raw any) *int {
	if v, ok := jsonNumberInt(raw); raw != nil && ok {
		return &v
	}
	return nil
}

func reqStringSliceParam(params map[string]any, key string) ([]string, bool) {
	rawVal, present := params[key]
	if !present {
		return nil, false
	}
	out, ok := extractStringSlice(rawVal)
	assertRPC(ok, "", key+" must be a list of strings")
	return out, true
}

func reqBoolParam(params map[string]any, key, errMsg string) bool {
	if raw := params[key]; raw != nil {
		b, ok := raw.(bool)
		assertRPC(ok, "", errMsg)
		return b
	}
	return false
}

func reqIntParam(params map[string]any, key string, minVal, maxVal int, errMsg string) *int {
	if raw := params[key]; raw != nil {
		v, ok := jsonNumberInt(raw)
		assertRPC(ok && v >= minVal && (maxVal == 0 || v <= maxVal), "", errMsg)
		return &v
	}
	return nil
}

func reqProxyOrigin(params map[string]any, keys []string, allowEmpty bool, errMsg string) string {
	for _, k := range keys {
		if raw := params[k]; raw != nil {
			if allowEmpty && raw == "" {
				return ""
			}
			s, ok := raw.(string)
			norm, err := provisioning.ValidateProxyOrigin(s)
			assertRPC(ok && err == nil, "", errMsg)
			return norm
		}
	}
	return ""
}

func reqStringParams(params map[string]any, keys []string, rejectNul bool) {
	for _, k := range keys {
		if raw, exists := params[k]; exists && (raw != nil || rejectNul) {
			s, ok := raw.(string)
			assertRPC(ok && (!rejectNul || !strings.ContainsRune(s, 0)), "", k+" must be a string")
		}
	}
}

// Package-internal bailout helpers for linear error/RPC pipelines (stdlib encoding/json pattern).
type bail struct{ err error }

func check(err error) {
	if err != nil {
		panic(bail{err})
	}
}
func must[T any](v T, err error) T { check(err); return v }
func mustErr(cond bool, msg string) {
	if !cond {
		panic(bail{errors.New(msg)})
	}
}
func checkRPC(err *remote.RPCError) {
	if err != nil {
		panic(bail{err})
	}
}
func checkRPCMsg(err *remote.RPCError) {
	if err != nil {
		panic(bail{errors.New(err.Message)})
	}
}
func checkCtxRPC(ctx context.Context) {
	if ctx != nil && ctx.Err() != nil {
		checkRPC(cancelledRPCError())
	}
}
func mustRPC[T any](v T, err *remote.RPCError) T { checkRPC(err); return v }
func assertRPC(cond bool, code, msg string) {
	if !cond {
		panic(bail{rpcErr(cmp.Or(code, "invalid_params"), msg)})
	}
}
func catchErr(fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if b, ok := r.(bail); ok {
				err = b.err
				return
			}
			panic(r)
		}
	}()
	fn()
	return nil
}
func catchVal[T any](fn func() T) (v T, err error) { err = catchErr(func() { v = fn() }); return }
func catchRPC[T any](fn func() T) (v T, err *remote.RPCError) {
	if e := catchErr(func() { v = fn() }); e != nil {
		if re, ok := errors.AsType[*remote.RPCError](e); ok {
			return v, re
		}
		return v, rpcErrFailed(e.Error())
	}
	return v, nil
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func deref[T any](p *T) (z T) {
	if p != nil {
		return *p
	}
	return z
}
func callIf(fn func()) {
	if fn != nil {
		fn()
	}
}
func withLock(mu sync.Locker, fn func())               { mu.Lock(); defer mu.Unlock(); fn() }
func withLockVal[T any](mu sync.Locker, fn func() T) T { mu.Lock(); defer mu.Unlock(); return fn() }
func cloneMapShallow(src map[string]any) map[string]any {
	return pick(src == nil, map[string]any{}, maps.Clone(src))
}
func errMap(code, msg string) map[string]any { return map[string]any{"code": code, "message": msg} }
func jobErrMap(code, msg string, lims []string) map[string]any {
	return map[string]any{"code": code, "message": msg, "limitations": pick(lims != nil, lims, []string{})}
}
func nullableString(s string) any                 { return pick[any](s == "", nil, s) }
func nowRFC3339() string                          { return time.Now().UTC().Format(time.RFC3339) }
func ctxOrBg(ctx context.Context) context.Context { return cmp.Or(ctx, context.Background()) }
func rpcErr(code, msg string) *remote.RPCError    { return &remote.RPCError{Code: code, Message: msg} }
func rpcErrInvalid(msg string) *remote.RPCError   { return rpcErr("invalid_params", msg) }
func rpcErrFailed(msg string) *remote.RPCError    { return rpcErr("operation_failed", msg) }
func cancelledRPCError() *remote.RPCError         { return rpcErr("cancelled", "request cancelled") }
func isActiveServiceStatus(s string) bool {
	return s == "starting" || s == "running" || s == "stopping"
}
func isTerminalServiceStatus(s string) bool { return s == "stopped" || s == "exited" }
func isLoopbackHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "http" && u.Hostname() == "127.0.0.1"
}
func randomHexID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("id-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
func emitControlEvent(onEvent func(remote.ControlV2Frame), event string, payload any) {
	if onEvent != nil {
		if raw, err := json.Marshal(payload); err == nil {
			onEvent(remote.ControlV2Frame{Type: remote.ControlV2FrameEvent, Event: event, Data: raw})
		}
	}
}
func spawnStoppable(fn func(stop <-chan struct{})) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { defer close(done); fn(stop) }()
	var once sync.Once
	return func() { once.Do(func() { close(stop); <-done }) }
}
