package remotenode

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/cleanup"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/internal/redaction"
	"inferyard/internal/reporting"
	rt "inferyard/internal/runtime"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
)

const (
	defaultInitialBackoff       = time.Second
	defaultMaxBackoff           = 30 * time.Second
	defaultReadTimeout          = 90 * time.Second
	defaultWriteTimeout         = 15 * time.Second
	defaultTunnelDialTimeout    = 10 * time.Second
	defaultCLIVersion           = "dev"
	defaultServiceLogLimitBytes = 65536
	maxServiceLogLimitBytes     = 1024 * 1024
)

type RPCHandlerFunc func(ctx context.Context, method string, params json.RawMessage) (any, *remote.RPCError)

type AgentOptions struct {
	StateDir, CLIVersion    string
	HubAddrs                []string
	InitialBackoff          time.Duration
	MaxBackoff              time.Duration
	ReadTimeout             time.Duration
	WriteTimeout            time.Duration
	TunnelDialTimeout       time.Duration
	Ops                     proctree.Ops
	CustomRPCHandler        RPCHandlerFunc
	OnConnected             func(hubAddr string)
	UpgradeFetcher          func(ctx context.Context, rawURL, proxy string) ([]byte, error)
	UpgradeSkipHostRefresh  bool
	AutostartHandoffRunner  func(ctx context.Context, argv []string) error
	AutostartRefreshManager *AutostartManager
}

type Agent struct {
	opts                              AgentOptions
	creds                             *Credentials
	dbRef                             *agentDBRef
	hubAddrs                          []string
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
	creds, err := LoadCredentials(opts.StateDir)
	if err != nil {
		return nil, err
	}
	hubAddrs := creds.Config.HubAddrs
	if len(opts.HubAddrs) > 0 {
		if hubAddrs, err = normalizeHubList(opts.HubAddrs, false); err != nil {
			return nil, err
		}
	}
	dbRef := &agentDBRef{stateDir: filepath.Clean(strings.TrimSpace(creds.StateDir))}
	receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: creds.StateDir, AllowedPorts: creds.Config.AllowedTunnelPorts, Ops: opts.Ops, DBRef: dbRef})
	a := &Agent{
		opts: opts, creds: creds, dbRef: dbRef, hubAddrs: hubAddrs, receipts: receipts,
		tunnels: &tunnelTracker{
			receipts: receipts, tlsConfig: creds.TLSConfig, dialTimeout: durationOr(opts.TunnelDialTimeout, defaultTunnelDialTimeout),
			conns: map[net.Conn]struct{}{}, portActive: map[int]int{}, portOpened: map[int]int{},
		},
		eventCh: make(chan remote.ControlV2Frame, 256),
	}
	a.services = &ServiceManager{stateDir: creds.StateDir, receipts: receipts, onEvent: a.enqueueEvent, assetOpMu: &a.assetOpMu, reservedPorts: map[int]struct{}{}, managed: map[string]*managedService{}, adopted: map[string]context.CancelFunc{}}
	a.jobs = &JobManager{stateDir: creds.StateDir, dbRef: dbRef, services: a.services, tunnels: a.tunnels, onEvent: a.enqueueEvent, assetOpMu: &a.assetOpMu, active: map[string]*activeJobEntry{}}
	a.downloads = &DownloadManager{stateDir: creds.StateDir, receipts: receipts, hasActiveJobs: a.hasActiveJobs, onEvent: a.enqueueEvent, uvPath: strings.TrimSpace(creds.Config.UVPath), workspaceMu: &a.workspaceMu, assetOpMu: &a.assetOpMu, downloads: map[string]*downloadTask{}}
	return a, nil
}

func (a *Agent) Close() error {
	if a == nil {
		return nil
	}
	a.downloads.Close()
	a.jobs.Close()
	a.services.Close()
	a.tunnels.closeAll()
	return a.dbRef.Close()
}

func (a *Agent) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	a.superseded.Store(false)
	defer func() {
		if a.superseded.Load() {
			a.tunnels.drain(ctx)
			a.finalizeUpgradeAutostartHandoff()
		} else {
			a.tunnels.closeAll()
		}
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
		if ctx.Err() != nil || a.superseded.Load() || !sleepWithContext(ctx, backoff) {
			return nil
		}
	}
	return nil
}

func (a *Agent) connectAndServeDirect(ctx context.Context) bool {
	var conn *tls.Conn
	var hubAddr string
	for _, addr := range a.hubAddrs {
		if ctx.Err() != nil {
			return false
		}
		if c, err := remote.DialControlV2(ctx, addr, a.creds.TLSConfig); err == nil {
			conn, hubAddr = c, addr
			break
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
			Platform: runtime.GOOS + "/" + runtime.GOARCH, CLIVersion: a.cliVersion(),
			Transport: "mtls", AutostartInstalled: a.autostartInstalled(),
		},
		ProtocolVersion: remote.ProtocolVersionV2,
	})
	if err != nil || writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FrameHello, Data: helloData}) != nil {
		_ = conn.Close()
		return false
	}
	sessionCtx, cancelSession := context.WithCancel(ctx)
	stopWatch := watchContextCloseConn(sessionCtx, conn)
	dispatcher := &rpcDispatcher{agent: a, writer: writer, baseCtx: sessionCtx, inflight: map[string]*inflightRPC{}}
	eventDone := make(chan struct{})
	go func() {
		defer close(eventDone)
		for {
			select {
			case <-sessionCtx.Done():
				return
			case frame := <-a.eventCh:
				if sessionCtx.Err() != nil || writer.writeFrame(frame) != nil {
					return
				}
			}
		}
	}()
	defer func() { cancelSession(); stopWatch(); _ = conn.Close(); <-eventDone; dispatcher.closeAll() }()
	a.reconcileJobsOnTakeover()
	if a.opts.OnConnected != nil {
		a.opts.OnConnected(hubAddr)
	}
	readTimeout := durationOr(a.opts.ReadTimeout, defaultReadTimeout)
	for sessionCtx.Err() == nil && !a.superseded.Load() {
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
			a.tunnels.handleOpen(ctx, hubAddr, frame)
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
	select {
	case a.eventCh <- frame:
	default:
		select {
		case <-a.eventCh:
		default:
		}
		select {
		case a.eventCh <- frame:
		default:
		}
	}
}
func durationOr(v, fallback time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return fallback
}

type connWriter struct {
	mu           sync.Mutex
	conn         *tls.Conn
	writeTimeout time.Duration
}

func (w *connWriter) writeFrame(frame remote.ControlV2Frame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.conn.SetWriteDeadline(time.Now().Add(w.writeTimeout))
	err := remote.WriteControlV2Frame(w.conn, frame)
	_ = w.conn.SetWriteDeadline(time.Time{})
	return err
}

func watchContextCloseConn(ctx context.Context, conn *tls.Conn) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stop:
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(stop); <-done }) }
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

func (t *tunnelTracker) handleOpen(ctx context.Context, hubAddr string, frame remote.ControlV2Frame) {
	if frame.StreamID == "" || !t.receipts.AllowsTunnelPort(frame.TargetPort, frame.ServiceID) {
		return
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.wg.Add(1)
	t.mu.Unlock()
	go func() {
		defer t.wg.Done()
		dialCtx, cancel := context.WithTimeout(ctx, t.dialTimeout)
		defer cancel()
		localConn, err := (&net.Dialer{Timeout: t.dialTimeout}).DialContext(dialCtx, "tcp", fmt.Sprintf("127.0.0.1:%d", frame.TargetPort))
		if err != nil {
			return
		}
		defer localConn.Close()
		hubConn, err := remote.DialTunnelV1(dialCtx, hubAddr, t.tlsConfig, frame.StreamID)
		if err != nil {
			return
		}
		defer hubConn.Close()
		t.mu.Lock()
		if t.closed {
			t.mu.Unlock()
			return
		}
		t.conns[localConn], t.conns[hubConn] = struct{}{}, struct{}{}
		t.portActive[frame.TargetPort]++
		t.portOpened[frame.TargetPort]++
		t.mu.Unlock()
		defer func() {
			t.mu.Lock()
			delete(t.conns, localConn)
			delete(t.conns, hubConn)
			if t.portActive[frame.TargetPort]--; t.portActive[frame.TargetPort] <= 0 {
				delete(t.portActive, frame.TargetPort)
			}
			t.mu.Unlock()
		}()
		var cpWG sync.WaitGroup
		cp := func(dst, src net.Conn) {
			defer cpWG.Done()
			_, _ = io.Copy(dst, src)
			_ = localConn.Close()
			_ = hubConn.Close()
		}
		cpWG.Add(2)
		go cp(hubConn, localConn)
		go cp(localConn, hubConn)
		cpWG.Wait()
	}()
}

func (t *tunnelTracker) closeAll() {
	t.mu.Lock()
	t.closed = true
	for c := range t.conns {
		_ = c.Close()
	}
	t.mu.Unlock()
	t.wg.Wait()
}

func (t *tunnelTracker) drain(ctx context.Context) {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	done := make(chan struct{})
	go func() { t.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.closeAll()
	}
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
		d.sendError(frame.RequestID, remote.RPCStateFailed, &remote.RPCError{Code: "invalid_request", Message: "RPC method is required"})
		return
	}
	rpcCtx, cancel := context.WithCancel(d.baseCtx)
	entry := &inflightRPC{cancel: cancel}
	d.mu.Lock()
	if _, dup := d.inflight[frame.RequestID]; d.closed || dup {
		d.mu.Unlock()
		cancel()
		d.sendError(frame.RequestID, remote.RPCStateFailed, &remote.RPCError{Code: "duplicate_request_id", Message: "request_id already active"})
		return
	}
	d.inflight[frame.RequestID] = entry
	d.mu.Unlock()
	d.wg.Go(func() {
		defer func() {
			d.mu.Lock()
			if d.inflight[frame.RequestID] == entry {
				delete(d.inflight, frame.RequestID)
			}
			d.mu.Unlock()
			entry.cancel()
		}()
		res, rpcErr := d.agent.invokeRPC(rpcCtx, frame.Method, frame.Params)
		if entry.cancelled.Load() || errors.Is(rpcCtx.Err(), context.Canceled) {
			d.sendError(frame.RequestID, remote.RPCStateCancelled, cancelledRPCError())
			return
		}
		if rpcErr != nil {
			state := remote.RPCStateFailed
			if rpcErr.Code == "cancelled" {
				state = remote.RPCStateCancelled
			}
			d.sendError(frame.RequestID, state, rpcErr)
			return
		}
		rawRes, err := json.Marshal(res)
		if err != nil {
			d.sendError(frame.RequestID, remote.RPCStateFailed, &remote.RPCError{Code: "internal_error", Message: fmt.Sprintf("marshal RPC result: %v", err)})
			return
		}
		_ = d.writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FrameRPCResp, RequestID: frame.RequestID, TerminalState: remote.RPCStateCompleted, Result: rawRes})
	})
}

func (d *rpcDispatcher) cancel(requestID string) {
	d.mu.Lock()
	entry := d.inflight[requestID]
	d.mu.Unlock()
	if entry != nil {
		entry.cancelled.Store(true)
		entry.cancel()
	}
}

func (d *rpcDispatcher) closeAll() {
	d.mu.Lock()
	d.closed = true
	for _, entry := range d.inflight {
		entry.cancel()
	}
	d.mu.Unlock()
	d.wg.Wait()
}

func (d *rpcDispatcher) sendError(requestID string, state remote.RPCTerminalState, rpcErr *remote.RPCError) {
	_ = d.writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FrameRPCResp, RequestID: requestID, TerminalState: state, Error: rpcErr})
}

func (a *Agent) invokeRPC(ctx context.Context, method string, params json.RawMessage) (any, *remote.RPCError) {
	withObj := func(fn func(map[string]any) (any, *remote.RPCError)) (any, *remote.RPCError) {
		p, err := decodeRPCParamsObject(params)
		if err != nil {
			return nil, err
		}
		return fn(p)
	}
	switch method {
	case remote.MethodNodePing:
		return map[string]any{
			"ok": true, "node_id": a.creds.Config.NodeID, "cli_version": a.cliVersion(),
			"protocol_version": remote.ProtocolVersionV2, "autostart_installed": a.autostartInstalled(),
			"adopted_services": a.receipts.AdoptedServices(),
		}, nil
	case remote.MethodNodeModelRootsGet:
		return withObj(func(map[string]any) (any, *remote.RPCError) {
			a.rootsMu.Lock()
			defer a.rootsMu.Unlock()
			primary, extra, wsRoot, rpcErr := loadModelRoots(a.dbRef, a.creds.StateDir)
			return modelRootsResponse{PrimaryRoot: primary, ExtraRoots: extra, WorkspaceRoot: wsRoot}, rpcErr
		})
	case remote.MethodNodeModelRootsSet:
		return a.handleModelRootsSet(params)
	case remote.MethodNodeWorkspaceSet:
		return a.handleWorkspaceSet(params)
	case remote.MethodNodeDeviceCheck:
		return a.handleDeviceCheck(ctx, params)
	case remote.MethodNodeAssetsScan:
		return a.handleAssetsScan(ctx, params)
	case remote.MethodNodeAssetDelete:
		return a.handleAssetOrWorkspaceClean(params, true)
	case remote.MethodWorkspaceClean:
		return a.handleAssetOrWorkspaceClean(params, false)
	case remote.MethodNodeCLIUpgrade:
		return a.handleNodeCLIUpgrade(ctx, params)
	case remote.MethodNodeDownloadStart:
		if rpcErr := a.beginPrepGuard(&a.downloadsPreparing); rpcErr != nil {
			return nil, rpcErr
		}
		defer a.endPrepGuard(&a.downloadsPreparing)
		return withObj(func(p map[string]any) (any, *remote.RPCError) { return a.downloads.Start(p) })
	case remote.MethodNodeDownloadList:
		return withObj(func(map[string]any) (any, *remote.RPCError) {
			return map[string]any{"downloads": a.downloads.List()}, nil
		})
	case remote.MethodNodeDownloadCancel:
		return withObj(func(p map[string]any) (any, *remote.RPCError) { return a.downloads.Cancel(stringField(p, "task_id")) })
	case remote.MethodServiceList:
		return withObj(func(map[string]any) (any, *remote.RPCError) {
			return map[string]any{"services": a.services.List()}, nil
		})
	case remote.MethodServiceStart:
		if rpcErr := a.rejectIfUpgrading(); rpcErr != nil {
			return nil, rpcErr
		}
		return withObj(func(p map[string]any) (any, *remote.RPCError) { return a.services.Start(ctx, p) })
	case remote.MethodServiceStop:
		return a.handleServiceStop(ctx, params)
	case remote.MethodServiceLogs:
		return a.handleServiceLogs(params)
	case remote.MethodJobList:
		return withObj(func(map[string]any) (any, *remote.RPCError) { return map[string]any{"jobs": a.jobs.List()}, nil })
	case remote.MethodJobStart:
		if rpcErr := a.beginPrepGuard(&a.jobsPreparing); rpcErr != nil {
			return nil, rpcErr
		}
		defer a.endPrepGuard(&a.jobsPreparing)
		return withObj(func(p map[string]any) (any, *remote.RPCError) { return a.jobs.Start(ctx, p) })
	case remote.MethodJobCancel:
		return withObj(func(p map[string]any) (any, *remote.RPCError) { return a.jobs.Cancel(p) })
	case remote.MethodJobProgress, remote.MethodJobSpeedResult:
		return withObj(func(p map[string]any) (any, *remote.RPCError) {
			jobID, ok := p["job_id"].(string)
			if !ok || jobID == "" {
				return nil, rpcErrInvalid("job_id is required")
			}
			if method == remote.MethodJobProgress {
				return a.jobs.Progress(jobID)
			}
			return a.jobs.SpeedResult(jobID)
		})
	case remote.MethodReportList:
		return a.handleReportList(params)
	case remote.MethodReportExport:
		return a.handleReportExport(ctx, params)
	}
	if a.opts.CustomRPCHandler != nil {
		return a.opts.CustomRPCHandler(ctx, method, params)
	}
	return nil, &remote.RPCError{Code: "method_not_found", Message: "unsupported RPC method: " + method}
}

func decodeRPCParamsObject(raw json.RawMessage) (map[string]any, *remote.RPCError) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, rpcErrInvalid("RPC params must be an object")
	}
	return doc, nil
}

func (a *Agent) handleServiceStop(ctx context.Context, raw json.RawMessage) (any, *remote.RPCError) {
	var p struct {
		ServiceID      string  `json:"service_id"`
		TimeoutSeconds float64 `json:"timeout_seconds"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &p) != nil {
		return nil, rpcErrInvalid("invalid service.stop params")
	}
	if p.ServiceID == "" {
		return nil, rpcErrInvalid("service_id is required")
	}
	if a.hasActiveJobs() {
		return nil, &remote.RPCError{Code: "run_active", Message: "benchmark run is active on this node"}
	}
	rec, err := a.services.Stop(ctx, p.ServiceID, time.Duration(max(0, p.TimeoutSeconds)*float64(time.Second)))
	if err == nil {
		return rec, nil
	}
	switch {
	case errors.Is(err, ErrServiceNotFound):
		return nil, &remote.RPCError{Code: "not_found", Message: err.Error()}
	case errors.Is(err, ErrProcessIdentityMismatch):
		return nil, &remote.RPCError{Code: "process_identity_mismatch", Message: err.Error()}
	case errors.Is(err, context.Canceled):
		return nil, cancelledRPCError()
	default:
		return nil, rpcErrFailed(err.Error())
	}
}

type modelRootsResponse struct {
	PrimaryRoot   string   `json:"primary_root"`
	ExtraRoots    []string `json:"extra_roots"`
	WorkspaceRoot string   `json:"workspace_root"`
}

func (a *Agent) handleModelRootsSet(rawParams json.RawMessage) (any, *remote.RPCError) {
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	a.rootsMu.Lock()
	defer a.rootsMu.Unlock()
	primary, existing, wsRoot, rpcErr := loadModelRoots(a.dbRef, a.creds.StateDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	var nextExtra []string
	switch stringField(params, "action") {
	case "set":
		rawList, present, err := extractStringSliceParam(params, "extra_roots")
		if err != nil {
			return nil, err
		}
		if !present {
			return nil, rpcErrInvalid("extra_roots must be a list")
		}
		if nextExtra, rpcErr = normalizeModelRootsList(rawList, primary, true); rpcErr != nil {
			return nil, rpcErr
		}
	case "add":
		added, err := normalizeModelRootsList([]string{stringField(params, "path")}, primary, true)
		if err != nil {
			return nil, err
		}
		nextExtra = dedupeStrings(append(slices.Clone(existing), added...))
	case "remove":
		target, err := normalizeModelRootPath(stringField(params, "path"), false)
		if err != nil {
			return nil, err
		}
		nextExtra = slices.DeleteFunc(slices.Clone(existing), func(item string) bool { return item == target })
	default:
		return nil, rpcErrInvalid("action must be add, remove, or set")
	}
	rawExtra, err := json.Marshal(nextExtra)
	if err != nil {
		return nil, rpcErrFailed(err.Error())
	}
	if err := withAgentDBCtx(a.dbRef, a.creds.StateDir, true, func(ctx context.Context, db *agentDB) error {
		return db.SetConfigKV(ctx, kvKeyModelRoots, string(rawExtra))
	}); err != nil {
		return nil, rpcErrFailed(err.Error())
	}
	return modelRootsResponse{PrimaryRoot: primary, ExtraRoots: nextExtra, WorkspaceRoot: wsRoot}, nil
}

func (a *Agent) handleWorkspaceSet(rawParams json.RawMessage) (any, *remote.RPCError) {
	if rpcErr := a.rejectIfUpgrading(); rpcErr != nil {
		return nil, rpcErr
	}
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	a.workspaceMu.Lock()
	defer a.workspaceMu.Unlock()
	if a.hasActiveJobs() || (a.downloads != nil && a.downloads.HasActive()) {
		return nil, &remote.RPCError{Code: "run_active", Message: "benchmark run or download is active on this node"}
	}
	for _, svc := range a.receipts.ListServices() {
		if svc.Status == "starting" || svc.Status == "running" || svc.Status == "stopping" {
			return nil, &remote.RPCError{Code: "run_active", Message: "model service is running on this node"}
		}
	}
	rawStr, ok := params["path"].(string)
	valid, okAbs := validAbsolutePath(rawStr)
	absPath, err := filepath.Abs(valid)
	if !ok || !okAbs || err != nil {
		return nil, rpcErrInvalid("workspace must be a non-empty absolute path")
	}
	if isSymlinkPath(absPath) {
		return nil, rpcErrInvalid("workspace cannot be a symlink")
	}
	if info, statErr := os.Stat(absPath); statErr == nil && !info.IsDir() {
		return nil, rpcErrInvalid("workspace must be a directory")
	}
	for _, subName := range []string{"engines", "models"} {
		sub := filepath.Join(absPath, subName)
		if isSymlinkPath(sub) {
			return nil, rpcErrInvalid("workspace cannot contain symlinked engines/ or models/")
		}
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return nil, rpcErrFailed(err.Error())
		}
		f, err := os.CreateTemp(sub, ".inferyard-write-probe-*")
		if err != nil {
			return nil, rpcErrFailed(err.Error())
		}
		closeErr := f.Close()
		_ = os.Remove(f.Name())
		if closeErr != nil {
			return nil, rpcErrFailed(closeErr.Error())
		}
	}
	cur, prev := loadWorkspaces(a.dbRef, a.creds.StateDir)
	history := slices.DeleteFunc(dedupeStrings(append([]string{cur}, prev...)), func(s string) bool { return s == absPath })
	rawCfg, err := json.Marshal(map[string]any{"path": absPath, "previous": history})
	if err != nil {
		return nil, rpcErrFailed(err.Error())
	}
	if err := withAgentDBCtx(a.dbRef, a.creds.StateDir, true, func(ctx context.Context, db *agentDB) error {
		return db.SetConfigKV(ctx, kvKeyWorkspace, string(rawCfg))
	}); err != nil {
		return nil, rpcErrFailed(err.Error())
	}
	a.rootsMu.Lock()
	defer a.rootsMu.Unlock()
	primary, extra, wsRoot, rpcErr := loadModelRoots(a.dbRef, a.creds.StateDir)
	return modelRootsResponse{PrimaryRoot: primary, ExtraRoots: extra, WorkspaceRoot: wsRoot}, rpcErr
}

func marshalPlatformDetails(ctx context.Context, err error, label string, exitCode int, lims []string, details map[string]any, okExit bool) ([]byte, *remote.RPCError) {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, cancelledRPCError()
	}
	if err != nil {
		if _, ok := errors.AsType[*evidence.ContractError](err); ok {
			return nil, rpcErrInvalid(err.Error())
		}
		return nil, rpcErrFailed(err.Error())
	}
	if !okExit || details == nil {
		if slices.Contains(lims, "invalid_input") {
			return nil, rpcErrInvalid(fmt.Sprintf("%s invalid input (exit=%d)", label, exitCode))
		}
		return nil, rpcErrFailed(label + " failed")
	}
	raw, mErr := canonicaljson.MarshalCompact(details)
	if mErr != nil {
		return nil, rpcErrFailed(mErr.Error())
	}
	return bytes.TrimSpace(raw), nil
}

func (a *Agent) handleDeviceCheck(ctx context.Context, rawParams json.RawMessage) (any, *remote.RPCError) {
	if ctx == nil {
		ctx = context.Background()
	}
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	scanRoots, explicitRoots, rpcErr := modelScanRoots(a.dbRef, a.creds.StateDir, params)
	if rpcErr != nil {
		return nil, rpcErr
	}
	curWS, _ := loadWorkspaces(a.dbRef, a.creds.StateDir)
	opts := platforms.InspectDeviceOptions{DiskPath: curWS, ModelsRoots: scanRoots, NoModelsRoots: explicitRoots && len(scanRoots) == 0}
	if opts.NoModelsRoots {
		opts.ModelsRoots = nil
	}
	if rawModel := params["model_path"]; rawModel != nil {
		mp, ok := rawModel.(string)
		if !ok {
			return nil, rpcErrInvalid("model_path must be a string")
		}
		opts.ModelPath = strings.TrimSpace(mp)
	}
	res, err := platforms.InspectDevice(ctx, opts)
	if res == nil {
		raw, rpcErr := marshalPlatformDetails(ctx, err, "device-check", 0, nil, nil, false)
		return json.RawMessage(raw), rpcErr
	}
	raw, rpcErr := marshalPlatformDetails(ctx, err, "device-check", res.ExitCode, res.Limitations, res.Details, res.ExitCode == 0 || res.ExitCode == 2)
	return json.RawMessage(raw), rpcErr
}

func (a *Agent) handleAssetsScan(ctx context.Context, rawParams json.RawMessage) (any, *remote.RPCError) {
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	scanRoots, _, rpcErr := modelScanRoots(a.dbRef, a.creds.StateDir, params)
	if rpcErr != nil {
		return nil, rpcErr
	}
	defaultEngineRoots := workspaceSubRoots(a.dbRef, a.creds.StateDir, "engines", nil)
	engineRoots, customEngines, rpcErr := extractStringSliceParam(params, "engine_roots")
	if rpcErr != nil {
		return nil, rpcErr
	}
	if !customEngines {
		engineRoots = defaultEngineRoots
	}
	includeMeta, _ := params["include_engine_meta"].(bool)
	ctx = cmp.Or(ctx, context.Background())
	res, err := platforms.ScanAssets(ctx, platforms.ScanAssetsOptions{ModelsRoots: scanRoots, EngineRoots: engineRoots, IncludeEngineMeta: includeMeta})
	var raw []byte
	if res == nil {
		raw, rpcErr = marshalPlatformDetails(ctx, err, "assets scan", 0, nil, nil, false)
	} else {
		raw, rpcErr = marshalPlatformDetails(ctx, err, "assets scan", res.ExitCode, res.Limitations, res.Details, res.ExitCode == 0)
	}
	if rpcErr != nil || !includeMeta {
		return json.RawMessage(raw), rpcErr
	}
	doc := cloneMapShallow(res.Details)
	wss := allWorkspaces(a.dbRef, a.creds.StateDir)
	for i, ws := range wss {
		wss[i] = resolvePathLikePython(ws)
	}
	for _, bucket := range []string{"models", "engines"} {
		for _, item := range extractAnyMapSlice(doc[bucket]) {
			if rawPath := strings.TrimSpace(stringField(item, "path")); rawPath != "" {
				resolved := resolvePathLikePython(rawPath)
				owner := owningWorkspace(resolved, wss)
				managed, _ := item["managed"].(bool)
				item["deletable"] = (bucket == "models" && owner != "") || (bucket == "engines" && managed && isPathWithinRoots(resolved, defaultEngineRoots))
				if owner != "" {
					if unit := managedDeleteUnit(resolved, owner); unit != resolved {
						item["delete_path"] = unit
					}
				}
			}
		}
	}
	return doc, nil
}

type reportListEntry struct {
	Path   string   `json:"path"`
	RunIDs []string `json:"run_ids"`
	Runs   int      `json:"runs"`
}

func (a *Agent) handleReportList(rawParams json.RawMessage) (any, *remote.RPCError) {
	if _, rpcErr := decodeRPCParamsObject(rawParams); rpcErr != nil {
		return nil, rpcErr
	}
	reportsRoot := filepath.Join(a.creds.StateDir, "reports")
	if rootInfo, err := os.Lstat(reportsRoot); errors.Is(err, os.ErrNotExist) {
		return map[string]any{"reports": []reportListEntry{}}, nil
	} else if err != nil || isLinkOrReparse(rootInfo) || !rootInfo.IsDir() {
		return nil, rpcErrFailed("reports root must be a regular directory")
	}
	dirEntries, err := os.ReadDir(reportsRoot)
	if err != nil {
		return nil, rpcErrFailed(err.Error())
	}
	entries := make([]reportListEntry, 0, len(dirEntries))
	for _, ent := range dirEntries {
		subDir := filepath.Join(reportsRoot, ent.Name())
		marker := filepath.Join(subDir, "studio.json")
		subInfo, sErr := os.Lstat(subDir)
		if sErr != nil || isLinkOrReparse(subInfo) || !subInfo.IsDir() || !isPlainRegularFile(marker) || !isPathStrictlyWithin(resolvePathLikePython(marker), resolvePathLikePython(subDir)) {
			continue
		}
		if raw, rErr := os.ReadFile(marker); rErr == nil {
			if doc, pErr := inferyard.ParseStudioReport(raw); pErr == nil {
				runIDs := make([]string, len(doc.Runs))
				for i, r := range doc.Runs {
					runIDs[i] = r.Source.RunID
				}
				entries = append(entries, reportListEntry{Path: marker, RunIDs: runIDs, Runs: len(doc.Runs)})
			}
		}
	}
	return map[string]any{"reports": entries}, nil
}

func (a *Agent) handleServiceLogs(rawParams json.RawMessage) (any, *remote.RPCError) {
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	serviceID, ok := params["service_id"].(string)
	if !ok || !validServiceID(serviceID) {
		return nil, rpcErrInvalid("service_id is required")
	}
	parseIntParam := func(key string, fallback int, rejectNull bool) (int, *remote.RPCError) {
		raw, exists := params[key]
		if !exists || (raw == nil && !rejectNull) {
			return fallback, nil
		}
		if f, ok := jsonNumberFloat(raw); ok {
			return int(f), nil
		}
		if s, ok := raw.(string); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
				return n, nil
			}
		}
		return 0, rpcErrInvalid(key + " must be an integer")
	}
	limitBytes, rpcErr := parseIntParam("limit_bytes", defaultServiceLogLimitBytes, true)
	if rpcErr != nil {
		return nil, rpcErr
	}
	maxLines, rpcErr := parseIntParam("max_lines", 0, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	rec, err := a.receipts.GetService(serviceID)
	if err != nil {
		if errors.Is(err, ErrServiceNotFound) {
			return nil, rpcErrInvalid("unknown service_id")
		}
		return nil, rpcErrFailed(err.Error())
	}
	clamped := min(max(limitBytes, 1), maxServiceLogLimitBytes)
	if strings.TrimSpace(rec.LogPath) != "" {
		curWS, _ := loadWorkspaces(a.dbRef, a.creds.StateDir)
		if _, rpcErr := requireWithinAllowedRoots(rec.LogPath, []string{filepath.Join(a.creds.StateDir, servicesDirName), filepath.Join(curWS, "logs")}, "log_path"); rpcErr != nil {
			return nil, rpcErr
		}
		if isSymlinkPath(rec.LogPath) {
			return nil, rpcErrFailed("service log path must not be a symlink")
		}
	}
	text, err := readLogTail(rec.LogPath, clamped)
	if err != nil {
		return nil, rpcErrFailed(err.Error())
	}
	text = redaction.SanitizeText(text, clamped, false)
	if maxLines > 0 && text != "" {
		if lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r", "\n"), "\n"), "\n"); len(lines) > maxLines {
			text = strings.Join(lines[len(lines)-maxLines:], "\n")
		}
	}
	return map[string]any{"service_id": serviceID, "logs": text}, nil
}

func readLogTail(path string, limit int) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	if info, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil || isLinkOrReparse(info) || !info.Mode().IsRegular() {
		return "", cmp.Or(err, errors.New("service log path must be a regular file"))
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	defer func() { _ = f.Close() }()
	size, err := f.Seek(0, io.SeekEnd)
	if err == nil {
		_, err = f.Seek(max(size-int64(limit), 0), io.SeekStart)
	}
	if err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit)))
	return strings.ReplaceAll(strings.ToValidUTF8(string(raw), "\uFFFD"), "\r\n", "\n"), err
}

var (
	sealedEvidenceMarkers       = map[string]struct{}{"manifest.json": {}, "events.jsonl": {}, "events.jsonl.gz": {}, "studio.json": {}, "run-result.json": {}}
	remoteWorkspaceArtifactDirs = []string{"candidates", "bound", "results", "reports", "context-speed-operations", "sweeps"}
	validReportIDPattern        = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)
	errRawVerificationFailed    = errors.New("raw evidence verification failed")
)

func rpcErrInvalid(msg string) *remote.RPCError {
	return &remote.RPCError{Code: "invalid_params", Message: msg}
}
func rpcErrFailed(msg string) *remote.RPCError {
	return &remote.RPCError{Code: "operation_failed", Message: msg}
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
	if guardErr != nil {
		return guardErr
	}
	if err != nil {
		return rpcErrFailed(err.Error())
	}
	return nil
}

func hasActiveJobsInDB(ref *agentDBRef, stateDir string) bool {
	active := false
	_ = withAgentDBCtx(ref, stateDir, false, func(ctx context.Context, db *agentDB) error {
		if db != nil {
			active, _ = db.queryExists(ctx, `SELECT 1 FROM remote_jobs WHERE state IN ('running', 'starting', 'queued') LIMIT 1;`)
		}
		return nil
	})
	return active
}

func readManagedEngineFamily(unitDir string) string {
	if doc := provisioning.ReadManagedEngineReceipt(unitDir); doc != nil {
		if fam := strings.TrimSpace(stringField(doc, "family")); fam != "" {
			return fam
		}
	}
	for _, name := range []string{"installation.json", "runtime-receipt.json", "engine-prepare.json"} {
		doc, err := readExistingJSONMap(filepath.Join(unitDir, name))
		if err != nil || len(doc) == 0 {
			continue
		}
		if fam := strings.TrimSpace(stringField(doc, "family")); fam != "" {
			return fam
		}
		if raw := strings.TrimSpace(firstNonEmptyString(doc["engine"], doc["engine_binary"])); raw != "" {
			if base := strings.ToLower(raw[strings.LastIndexAny(raw, `/\`)+1:]); strings.HasPrefix(base, "llama-server") {
				return "llama-cpp"
			} else if strings.HasPrefix(base, "ninfer-") {
				return "ninfer"
			}
		}
	}
	for _, sub := range []string{"", "engine", "bin"} {
		if isPlainRegularFile(filepath.Join(unitDir, sub, "llama-server")) || isPlainRegularFile(filepath.Join(unitDir, sub, "llama-server.exe")) {
			return "llama-cpp"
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
		if rec.Status != "starting" && rec.Status != "running" && rec.Status != "stopping" {
			continue
		}
		hasEngPath := false
		for i, raw := range []string{rec.EnginePath, rec.Engine, rec.Model} {
			if v, ok := validAbsolutePath(raw); ok {
				hasEngPath = hasEngPath || i < 2
				if v == rawDir || isPathStrictlyWithin(v, rawDir) || isPathWithinRoots(v, []string{resolvedDir}) {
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
	inVenv := func(p string) bool {
		parent := filepath.Dir(p)
		return isVenv && (parent == venvRoot || isPathStrictlyWithin(parent, venvRoot))
	}
	allowSym := func(p string) bool {
		if inVenv(p) {
			return true
		}
		if dest, lErr := os.Readlink(p); isPrep && lErr == nil {
			if !filepath.IsAbs(dest) {
				dest = filepath.Join(filepath.Dir(p), dest)
			}
			rd := resolvePathLikePython(dest)
			return rd == resolved || isPathStrictlyWithin(rd, resolved)
		}
		return false
	}
	allowEv := func(p, name string) bool {
		rel, rErr := filepath.Rel(venvRoot, filepath.Dir(p))
		s := "/" + filepath.ToSlash(rel) + "/"
		return name == "manifest.json" && inVenv(p) && rErr == nil && (strings.Contains(s, "/site-packages/") || strings.Contains(s, "/dist-packages/"))
	}
	if rpcErr := walkSafeDeleteTree(resolved, "asset_delete_symlink_refused", "asset_delete_protected_evidence", true, allowSym, allowEv); rpcErr != nil {
		return "", true, rpcErr
	}
	if err := os.RemoveAll(resolved); err != nil {
		return "", true, rpcErrFailed(err.Error())
	}
	return resolved, true, nil
}

func (a *Agent) handleAssetOrWorkspaceClean(rawParams json.RawMessage, isDelete bool) (any, *remote.RPCError) {
	if rpcErr := a.rejectIfUpgrading(); rpcErr != nil {
		return nil, rpcErr
	}
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	a.assetOpMu.Lock()
	defer a.assetOpMu.Unlock()
	if a.hasActiveJobs() {
		return nil, &remote.RPCError{Code: "run_active", Message: "benchmark run is active on this node"}
	}
	if !isDelete {
		return a.cleanManagedStateAndWorkspacesLocked()
	}
	if rawKind, ok := params["kind"]; ok {
		if k, okStr := rawKind.(string); !okStr || (k != "model" && k != "engine") {
			return nil, rpcErrInvalid("kind must be model or engine")
		}
	}
	rawTarget := stringField(params, "target")
	if strings.TrimSpace(rawTarget) == "" || strings.ContainsRune(rawTarget, 0) {
		return nil, rpcErrInvalid("asset_delete_not_found")
	}
	if !filepath.IsAbs(rawTarget) || hasParentTraversalSegment(rawTarget) {
		return nil, rpcErrInvalid("asset_delete_outside_allowed_roots")
	}
	cleanTarget := filepath.Clean(rawTarget)
	owner := owningWorkspace(cleanTarget, allWorkspaces(a.dbRef, a.creds.StateDir))
	if owner == "" {
		return nil, rpcErrInvalid("asset_delete_outside_allowed_roots")
	}
	if rpcErr := checkNoSymlinkAncestors(rawTarget, owner, "asset_delete_symlink_refused"); rpcErr != nil {
		return nil, rpcErr
	}
	unit := managedDeleteUnit(cleanTarget, owner)
	for _, cand := range dedupeStrings([]string{cleanTarget, unit}) {
		if !isSymlinkPath(cand) && isEngineDirInUse(cand, a.receipts) {
			return nil, &remote.RPCError{Code: "service_active", Message: "asset is in use by an active service"}
		}
	}
	if removed, handled, rpcErr := deleteManagedEngineDir(unit, owner); handled {
		return map[string]any{"deleted": true, "removed": removed}, rpcErr
	}
	info, err := os.Lstat(unit)
	if err != nil {
		return nil, rpcErrInvalid("asset_delete_not_found")
	}
	if isLinkOrReparse(info) {
		return nil, rpcErrInvalid("asset_delete_symlink_refused")
	}
	resolved, err := filepath.EvalSymlinks(unit)
	if err != nil {
		return nil, rpcErrInvalid("asset_delete_not_found")
	}
	inAllowed := false
	for _, sub := range []string{"engines", "models"} {
		if rr, rErr := filepath.EvalSymlinks(filepath.Join(owner, sub)); rErr == nil && isExistingDir(rr) && isPathStrictlyWithin(resolved, rr) {
			inAllowed = true
			break
		}
	}
	if !inAllowed {
		return nil, rpcErrInvalid("asset_delete_outside_allowed_roots")
	}
	for _, sub := range []string{jobsDirName, servicesDirName} {
		if rp := resolvePathLikePython(filepath.Join(a.creds.StateDir, sub)); resolved == rp || isPathStrictlyWithin(resolved, rp) || isPathStrictlyWithin(rp, resolved) {
			return nil, rpcErrInvalid("asset_delete_protected_evidence")
		}
	}
	if rpcErr := walkSafeDeleteTree(resolved, "asset_delete_symlink_refused", "asset_delete_protected_evidence", true, nil, nil); rpcErr != nil {
		return nil, rpcErr
	}
	if err := os.RemoveAll(resolved); err != nil {
		return nil, rpcErrFailed(err.Error())
	}
	return map[string]any{"deleted": true, "removed": resolved}, nil
}

func (a *Agent) cleanManagedStateAndWorkspacesLocked() (any, *remote.RPCError) {
	stateDir, workspaces := a.creds.StateDir, allWorkspaces(a.dbRef, a.creds.StateDir)
	_, extraRoots, _, rpcErr := loadModelRoots(a.dbRef, stateDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	jobsDir, reportsDir, servicesRoot := filepath.Join(stateDir, jobsDirName), filepath.Join(stateDir, "reports"), filepath.Join(stateDir, servicesDirName)
	removed, seen := []string{}, map[string]struct{}{}
	safeRemove := func(t, root string) *remote.RPCError {
		t, root = filepath.Clean(t), filepath.Clean(root)
		if _, dup := seen[t]; dup {
			return nil
		}
		seen[t] = struct{}{}
		if err := checkNoSymlinkAncestors(t, root, "workspace_cleanup_symlink_refused"); err != nil {
			return err
		}
		if err := walkSafeDeleteTree(t, "workspace_cleanup_symlink_refused", "", false, nil, nil); err != nil {
			return err
		}
		if _, err := os.Lstat(t); err == nil {
			if err := os.RemoveAll(t); err != nil {
				return rpcErrFailed(err.Error())
			}
			removed = append(removed, t)
		}
		return nil
	}
	if err := walkSafeDeleteTree(reportsDir, "workspace_cleanup_symlink_refused", "", false, nil, nil); err != nil {
		return nil, err
	}
	if isSymlinkPath(servicesRoot) {
		return nil, rpcErrInvalid("workspace_cleanup_symlink_refused")
	}
	activeLogs, stoppedSvcs := map[string]struct{}{}, [][2]string{}
	for _, rec := range a.receipts.ListServices() {
		if rec.Status == "starting" || rec.Status == "running" || rec.Status == "stopping" {
			if lp := strings.TrimSpace(rec.LogPath); lp != "" {
				activeLogs[resolvePathLikePython(lp)] = struct{}{}
			}
		} else if (rec.Status == "stopped" || rec.Status == "exited") && validServiceID(rec.ServiceID) && !a.receipts.isLiveIdentity(rec.PID, rec.StartTicks) {
			stoppedSvcs = append(stoppedSvcs, [2]string{rec.ServiceID, filepath.Join(servicesRoot, rec.ServiceID)})
		}
	}
	checkRealDir := func(p string) (bool, *remote.RPCError) {
		fi, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, rpcErrFailed(err.Error())
		}
		if isLinkOrReparse(fi) {
			return false, rpcErrInvalid("workspace_cleanup_symlink_refused")
		}
		if !fi.IsDir() {
			return false, rpcErrInvalid("workspace_cleanup_invalid_root")
		}
		return true, nil
	}
	// Pre-validate all workspaces & extraRoots before deleting anything.
	seenWS, validWS := map[string]struct{}{}, []string{}
	protSubdirs := append(append([]string(nil), remoteWorkspaceArtifactDirs...), filepath.Join("logs", "context-speed-tasks"))
	for _, ws := range workspaces {
		if ok, err := checkRealDir(ws); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		if rws := resolvePathLikePython(ws); func() bool { _, dup := seenWS[rws]; seenWS[rws] = struct{}{}; return dup }() {
			continue
		}
		for _, r := range extraRoots {
			if rp := resolvePathLikePython(r); strings.TrimSpace(r) != "" {
				for _, name := range protSubdirs {
					if rtPath := resolvePathLikePython(filepath.Join(ws, name)); rtPath == rp || isPathStrictlyWithin(rtPath, rp) || isPathStrictlyWithin(rp, rtPath) {
						return nil, rpcErrInvalid("workspace_cleanup_protected_root")
					}
				}
			}
		}
		validWS = append(validWS, ws)
	}
	var dbRows []remoteJobRow
	_ = withAgentDBCtx(a.dbRef, stateDir, false, func(ctx context.Context, db *agentDB) error {
		if db != nil {
			dbRows, _ = db.queryJobs(ctx, `ORDER BY job_id ASC`)
		}
		return nil
	})
	for _, r := range dbRows {
		if !isActiveJobState(r.State) && validServiceID(r.JobID) {
			for _, t := range []string{filepath.Join(jobsDir, r.JobID, "results"), filepath.Join(jobsDir, r.JobID, "ops"), filepath.Join(reportsDir, "report-"+r.JobID)} {
				if err := safeRemove(t, stateDir); err != nil {
					return nil, err
				}
			}
		}
	}
	if ents, err := os.ReadDir(reportsDir); err == nil {
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), "export-") {
				if err := safeRemove(filepath.Join(reportsDir, e.Name()), stateDir); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, ws := range validWS {
		if isPlainRegularFile(filepath.Join(ws, "preparation.json")) {
			if res, cErr := cleanup.Run(cleanup.Options{Workspace: ws, Scope: cleanup.ScopeAll, Yes: true}); cErr == nil {
				removed = append(removed, res.Removed...)
				continue
			} else if be, ok := cleanup.IsBlocked(cErr); ok && be.Code == "symlink_refused" {
				return nil, rpcErrInvalid("workspace_cleanup_symlink_refused")
			}
		}
		for _, name := range remoteWorkspaceArtifactDirs {
			root := filepath.Join(ws, name)
			if ok, err := checkRealDir(root); err != nil {
				return nil, err
			} else if ok {
				ents, _ := os.ReadDir(root)
				for _, e := range ents {
					if err := safeRemove(filepath.Join(root, e.Name()), ws); err != nil {
						return nil, err
					}
				}
			}
		}
		if logsDir := filepath.Join(ws, "logs"); isExistingDir(logsDir) {
			if isSymlinkPath(logsDir) {
				return nil, rpcErrInvalid("workspace_cleanup_symlink_refused")
			}
			if cs := filepath.Join(logsDir, "context-speed-tasks"); isExistingDir(cs) {
				if err := safeRemove(cs, ws); err != nil {
					return nil, err
				}
			}
			ents, _ := os.ReadDir(logsDir)
			for _, e := range ents {
				full := filepath.Join(logsDir, e.Name())
				if _, active := activeLogs[resolvePathLikePython(full)]; !active && strings.HasPrefix(e.Name(), "engine-") && strings.HasSuffix(e.Name(), ".log") {
					if err := safeRemove(full, ws); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	for _, s := range stoppedSvcs {
		if err := cmp.Or(checkNoSymlinkAncestors(s[1], stateDir, "workspace_cleanup_symlink_refused"), walkSafeDeleteTree(s[1], "workspace_cleanup_symlink_refused", "", false, nil, nil)); err != nil {
			return nil, err
		}
		if err := a.services.RemoveStopped(s[0]); err != nil {
			if err.Error() != "service_still_active" && err.Error() != "service_still_running" && err.Error() != "service_exit_pending" {
				return nil, rpcErrFailed(err.Error())
			}
			continue
		}
		removed = append(removed, s[1])
	}
	return map[string]any{"removed": removed}, nil
}

// --- Report export RPC ---

func (a *Agent) handleReportExport(ctx context.Context, rawParams json.RawMessage) (any, *remote.RPCError) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, cancelledRPCError()
	}
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	runPath, reportPath, outPath, runPaths := stringField(params, "run_path"), stringField(params, "report_path"), stringField(params, "out"), coerceStrings(params["run_paths"])
	if runPath == "" && len(runPaths) == 0 && reportPath == "" {
		if rawID := firstNonEmptyString(params["remote_report_id"], params["report_id"]); rawID != "" {
			if rawID == "." || rawID == ".." || !validReportIDPattern.MatchString(rawID) {
				return nil, rpcErrInvalid("invalid report_id")
			}
			cand := filepath.Join(a.creds.StateDir, "reports", rawID)
			if isPlainRegularFile(filepath.Join(cand, "studio.json")) {
				reportPath = cand
			} else if resolved := a.resolveJobRunPaths(rawID); len(resolved) > 0 {
				runPaths = resolved
			} else {
				reportPath = cand
			}
		}
	}
	curWS, _ := loadWorkspaces(a.dbRef, a.creds.StateDir)
	return exportReportDirect(ctx, runPath, runPaths, reportPath, outPath,
		[]string{a.creds.StateDir, curWS},
		[]string{filepath.Join(a.creds.StateDir, "reports"), filepath.Join(curWS, "reports")})
}

func exportReportDirect(ctx context.Context, runPath string, runPaths []string, reportPath, outPath string, inRoots, outRoots []string) (map[string]any, *remote.RPCError) {
	if len(runPaths) == 0 && runPath != "" {
		runPaths = []string{runPath}
	}
	rawInputs := make([]string, 0, len(runPaths))
	for _, p := range runPaths {
		r, rpcErr := requireWithinAllowedRoots(p, inRoots, "run_path")
		if rpcErr != nil {
			return nil, rpcErr
		}
		rawInputs = append(rawInputs, r)
	}
	if (len(rawInputs) > 0) == (reportPath != "") {
		return nil, rpcErrInvalid("exactly one run_path/run_paths or report_path is required")
	}
	verifiedFromRaw := len(rawInputs) > 0
	var doc map[string]any
	var reportFile, dest string
	var err error
	if outPath != "" {
		var rpcErr *remote.RPCError
		if dest, rpcErr = requireWithinAllowedRoots(outPath, outRoots, "out"); rpcErr != nil {
			return nil, rpcErr
		}
		reportFile = filepath.Join(dest, "studio.json")
	}
	if verifiedFromRaw {
		for _, src := range rawInputs {
			if res, vErr := analysis.VerifyRun(src); ctx.Err() != nil {
				err = ctx.Err()
				break
			} else if v, _ := res.Details["verified"].(bool); vErr != nil || res.ExitCode != 0 || !v {
				err = errRawVerificationFailed
				break
			}
		}
		if err == nil && dest == "" {
			doc, err = reporting.BuildStudioReportContext(ctx, rawInputs)
		} else if err == nil {
			var written reporting.StudioReportResult
			if written, err = reporting.WriteStudioReportContext(ctx, rawInputs, dest); err == nil {
				doc = written.Document
			}
		}
	} else {
		resolvedReport, rpcErr := requireWithinAllowedRoots(reportPath, inRoots, "report_path")
		if rpcErr != nil {
			return nil, rpcErr
		}
		if doc, err = reporting.ReadStudioReport(resolvedReport); err == nil {
			if dest == "" {
				dir := resolvedReport
				if !isExistingDir(dir) {
					dir = filepath.Dir(dir)
				}
				reportFile = filepath.Join(dir, "studio.json")
			} else if raw, mErr := canonicaljson.MarshalCompact(doc); mErr == nil {
				err = reporting.WriteFiles(dest, []string{resolvedReport}, map[string][]byte{"studio.json": raw})
			} else {
				err = mErr
			}
		}
	}
	if err != nil {
		if errors.Is(err, errRawVerificationFailed) {
			return nil, rpcErrInvalid(err.Error())
		}
		return nil, mapJobPrepareError(ctx, err)
	}
	sourcePaths := append([]string(nil), rawInputs...)
	if !verifiedFromRaw {
		for _, run := range extractAnyMapSlice(doc["runs"]) {
			if src, _ := run["source"].(map[string]any); stringField(src, "path") != "" {
				sourcePaths = append(sourcePaths, stringField(src, "path"))
			}
		}
	}
	resumable, rerunnable := classifyReportRunPaths(sourcePaths)
	verification := "schema_only"
	if verifiedFromRaw {
		verification = "raw_evidence"
	}
	out := map[string]any{"report": doc, "verified_from_raw": verifiedFromRaw, "verification": verification, "remote_run_paths": sourcePaths, "resumable_run_paths": resumable, "rerunnable_run_paths": rerunnable}
	if reportFile != "" {
		out["path"] = reportFile
	}
	if reportPath != "" && outPath == "" {
		if prov, _ := readExistingJSONMap(filepath.Join(reportPath, "provenance.json")); len(prov) > 0 {
			if prov["verified_from_raw"] == true && len(sourcePaths) > 0 && !slices.ContainsFunc(sourcePaths, func(p string) bool { return !isExistingDir(p) }) {
				out["verified_from_raw"], out["verification"] = true, "raw_evidence"
			}
			if ex := stringField(prov, "exclusivity"); ex != "" {
				out["exclusivity"] = ex
			}
		}
	}
	return out, nil
}

func requireWithinAllowedRoots(rawPath string, roots []string, label string) (string, *remote.RPCError) {
	resolved := resolvePathLikePython(rawPath)
	if roots == nil {
		return resolved, nil
	}
	for _, root := range roots {
		if rr := resolvePathLikePython(root); root != "" && resolved != rr && isPathStrictlyWithin(resolved, rr) {
			return resolved, nil
		}
	}
	return "", rpcErrInvalid(label + "_outside_allowed_roots")
}

func (a *Agent) resolveJobRunPaths(reportID string) []string {
	if a.jobs != nil {
		if doc := a.jobs.readNormalizedJob(reportID); doc != nil {
			if res, _ := doc["result"].(map[string]any); res != nil {
				if details, _ := res["details"].(map[string]any); details != nil {
					var batch []string
					for _, p := range coerceStrings(details["runs"]) {
						if isExistingDir(p) {
							batch = append(batch, p)
						}
					}
					if len(batch) > 0 {
						return batch
					}
				}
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
			if trial, err := analysis.ReadTrial(raw, analysis.ReadTrialOptions{}); err == nil && trial != nil &&
				stringField(trial.Run, "execution_mode") == "single" && stringField(trial.Run, "kind") == "run" {
				if exp, _ := trial.Config["experiment"].(map[string]any); stringField(exp, "profile") != "context-speed.v1" {
					rerunnable = append(rerunnable, raw)
				}
			}
		}
		if parent := filepath.Dir(raw); filepath.Base(parent) == "runs" {
			batchRoot := filepath.Dir(parent)
			if meta, err := readExistingJSONMap(filepath.Join(batchRoot, "batch.json")); err == nil && len(meta) > 0 {
				diag, _ := meta["diagnostic"].(bool)
				if state, err := rt.OpenOrCreateBatchStateWithOptions(rt.BatchOpenOptions{OutputRoot: resolvePathLikePython(batchRoot), Diagnostic: diag}); err == nil {
					if hist, err := rt.LoadPlanHistory(state); err == nil {
						if dec, err := rt.NextTrialSelection(state.Plan, hist, rt.HandoffOptions{Workloads: state.Workloads}); err == nil &&
							dec.State == "resume_required" && dec.InterruptedRun != nil && resolvePathLikePython(dec.InterruptedRun.Path) == resolvePathLikePython(raw) {
							resumable = append(resumable, raw)
						}
					}
				}
			}
		}
	}
	return resumable, rerunnable
}
