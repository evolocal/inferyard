package localnode

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/hostlock"
	"inferyard/internal/logging"
	"inferyard/internal/supervisor/proctree"
)

type (
	ProcessOps struct {
		ReadTicks       func(pid int64) (int64, error)
		Signal          func(pid int64, sig os.Signal) error
		Isolate         func(cmd *exec.Cmd) error
		DiscoverWorkers func(root proctree.Identity, processGroup int64, prevWorkers []proctree.Identity, allowExitedRootGroup bool) ([]proctree.Identity, error)
		GracefulWait    time.Duration
	}
	Config struct {
		StateDir, SocketPath, HostLockDir, HostLockPath, HostStatePath string
		Version                                                        string
		ProcessOps                                                     ProcessOps
		AdoptPollInterval                                              time.Duration
		IdleTimeout                                                    time.Duration
		Logger                                                         *slog.Logger
	}
	managedService struct {
		rec                   ServiceRecord
		family                string
		leases                map[string]struct{}
		pendingStop, stopping bool
		reaped                chan struct{}
	}
	connSession struct {
		id                   uint64
		conn                 net.Conn
		clientID, clientKind string
		graceful             bool
		triggerShutdown      bool
	}
	Daemon struct {
		log                                         *slog.Logger
		lock                                        *InstanceLock
		ln                                          net.Listener
		stateDir, sockPath, hostLockPath, hostState string
		daemonVersion                               string
		adoptPoll, idleTimeout                      time.Duration
		store                                       *Store
		ops                                         ProcessOps
		stopCh, closedCh                            chan struct{}
		jobMu, mu                                   sync.Mutex
		closing, draining                           bool
		untrackedStops                              int
		lastActivity                                time.Time
		revision, nextConnID                        uint64
		activeClients                               map[string]uint64
		services                                    map[string]*managedService
		starting                                    map[string]struct{}
		conns                                       map[*connSession]struct{}
		wg, dbUpdateWG                              sync.WaitGroup
	}
)

func dbCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

func (p ProcessOps) readTicks(pid int64) (int64, error) {
	if p.ReadTicks != nil {
		return p.ReadTicks(pid)
	}
	return proctree.StartTicks(pid)
}

func Start(cfg Config) (*Daemon, error) {
	if cfg.StateDir == "" {
		return nil, errors.New("state dir is required")
	}
	if err := ensurePrivateDir(cfg.StateDir); err != nil {
		return nil, err
	}
	lock, err := AcquireExclusiveLock(filepath.Join(cfg.StateDir, DefaultLockName))
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(cfg.StateDir, DefaultDBName)
	st, err := OpenStore(dbPath)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	if err := hardenPrivateFile(dbPath); err != nil {
		_ = st.Close()
		_ = lock.Close()
		return nil, err
	}
	hl, hs := strings.TrimSpace(cfg.HostLockPath), strings.TrimSpace(cfg.HostStatePath)
	if hd := strings.TrimSpace(cfg.HostLockDir); hd != "" {
		hl, hs = cmp.Or(hl, filepath.Join(hd, hostlock.LockFileName)), cmp.Or(hs, filepath.Join(hd, hostlock.StateFileName))
	}
	baseLog := cfg.Logger
	if baseLog == nil {
		baseLog = logging.Component("localnode")
	}
	d := &Daemon{
		log: baseLog, stateDir: cfg.StateDir, lock: lock, hostLockPath: hl, hostState: hs,
		daemonVersion: strings.TrimSpace(cfg.Version),
		adoptPoll:     cmp.Or(cfg.AdoptPollInterval, 2*time.Second), idleTimeout: cfg.IdleTimeout,
		store: st, ops: cfg.ProcessOps, stopCh: make(chan struct{}), closedCh: make(chan struct{}), lastActivity: time.Now(),
		activeClients: map[string]uint64{}, services: map[string]*managedService{},
		starting: map[string]struct{}{}, conns: map[*connSession]struct{}{},
	}
	pendingReadiness, err := d.adoptPersistedServices()
	if err == nil {
		d.ln, d.sockPath, err = listenTransport(cfg.StateDir, ResolveSocketPath(cfg.StateDir, cfg.SocketPath))
	}
	if err != nil {
		_ = st.Close()
		_ = lock.Close()
		return nil, err
	}
	d.log = baseLog.With("socket_path", d.sockPath)
	d.log.Info("localnode_started", "state_dir", cfg.StateDir, "version", d.daemonVersion, "protocol_version", CurrentProtocolVersion, "adopted_services", len(d.services))
	d.wg.Add(2)
	go d.acceptLoop()
	go d.adoptLivenessLoop()
	if d.idleTimeout > 0 {
		d.wg.Add(1)
		go d.idleWatchLoop()
	}
	for _, rec := range pendingReadiness {
		d.startReadinessMonitor(rec, rec.Engine, rec.RequireMLXVLM || engine.MLXArgsUseVLMServer(rec.Args), 0, nil)
	}
	return d, nil
}

func (d *Daemon) logger() *slog.Logger {
	if d != nil && d.log != nil {
		return d.log
	}
	return logging.Component("localnode")
}

func (d *Daemon) isClosing() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closing
}

func (d *Daemon) SocketPath() string { return d.sockPath }
func (d *Daemon) Store() *Store      { return d.store }
func (d *Daemon) bumpRevision()      { d.mu.Lock(); d.revision++; d.mu.Unlock() }
func (d *Daemon) updateServiceDB(id string, pid, ticks int64, state, ts string) (bool, error) {
	ctx, cancel := dbCtx()
	defer cancel()
	return d.store.UpdateServiceStateIfMatch(ctx, id, pid, ticks, state, ts)
}

func (d *Daemon) Close() error {
	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()
		<-d.closedCh
		return nil
	}
	d.closing = true
	close(d.stopCh)
	conns := slices.Collect(maps.Keys(d.conns))
	d.mu.Unlock()
	defer close(d.closedCh)
	var lnErr error
	if d.ln != nil {
		if e := d.ln.Close(); e != nil && !errors.Is(e, net.ErrClosed) {
			lnErr = e
			d.logger().Warn("localnode_close_error", "stage", "listener", "error", e)
		}
	}
	for _, c := range conns {
		if e := c.conn.Close(); e != nil && !errors.Is(e, net.ErrClosed) {
			d.logger().Debug("localnode_close_error", "stage", "conn", "conn_id", c.id, "error", e)
		}
	}
	d.wg.Wait()
	d.stopOwnedServicesOnClose()
	d.dbUpdateWG.Wait()
	if rmErr := os.Remove(d.sockPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		d.logger().Warn("localnode_close_error", "stage", "remove_socket", "error", rmErr)
	}
	storeErr := d.store.Close()
	if storeErr != nil {
		d.logger().Warn("localnode_close_error", "stage", "store", "error", storeErr)
	}
	lockErr := d.lock.Close()
	if lockErr != nil {
		d.logger().Warn("localnode_close_error", "stage", "lock", "error", lockErr)
	}
	return cmp.Or(lnErr, storeErr, lockErr)
}

func (d *Daemon) stopOwnedServicesOnClose() {
	type stopTarget struct {
		rec    ServiceRecord
		reaped <-chan struct{}
	}
	var targets []stopTarget
	d.mu.Lock()
	for _, ms := range d.services {
		if ms.stopping || ms.rec.Retention != RetentionStopWithOwner {
			continue
		}
		if ms.rec.State != ServiceStateRunning && ms.rec.State != ServiceStateStarting {
			continue
		}
		ms.stopping = true
		cp := ms.rec
		cp.Workers = slices.Clone(ms.rec.Workers)
		targets = append(targets, stopTarget{rec: cp, reaped: ms.reaped})
	}
	d.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	slices.SortFunc(targets, func(a, b stopTarget) int { return strings.Compare(a.rec.ServiceID, b.rec.ServiceID) })
	var wg sync.WaitGroup
	for _, tgt := range targets {
		wg.Add(1)
		go func(t stopTarget) {
			defer wg.Done()
			if _, err := d.executeStop(t.rec, t.reaped); err != nil {
				d.logger().Warn("localnode_close_stop_owned_failed", "service_id", t.rec.ServiceID, "pid", t.rec.PID, "error", err)
			}
		}(tgt)
	}
	wg.Wait()
}

func (d *Daemon) acceptLoop() {
	defer d.wg.Done()
	for {
		conn, err := d.ln.Accept()
		d.mu.Lock()
		if err != nil || d.closing {
			done := d.closing || errors.Is(err, net.ErrClosed)
			d.mu.Unlock()
			if conn != nil {
				_ = conn.Close()
			}
			if done {
				return
			}
			if err != nil {
				d.logger().Warn("localnode_accept_failed", "error", err)
			}
			continue
		}
		if peerErr := verifyPeerCredentials(conn); peerErr != nil {
			d.mu.Unlock()
			d.logger().Warn("localnode_peer_rejected", "error", peerErr)
			_ = conn.Close()
			continue
		}
		d.nextConnID++
		d.lastActivity = time.Now()
		sess := &connSession{id: d.nextConnID, conn: conn}
		d.conns[sess] = struct{}{}
		d.wg.Add(1)
		d.mu.Unlock()
		go d.serveConn(sess)
	}
}

func (d *Daemon) serveConn(sess *connSession) {
	defer func() {
		_ = sess.conn.Close()
		d.mu.Lock()
		delete(d.conns, sess)
		closing := d.closing
		if closing && d.activeClients[sess.clientID] == sess.id {
			delete(d.activeClients, sess.clientID)
		}
		d.mu.Unlock()
		if sess.clientID != "" && !sess.graceful && !closing {
			res, discErr := d.handleDisconnect(sess.id, sess.clientID, sess.clientKind, false, false)
			if discErr != nil || len(res.FailedServices) > 0 {
				d.logger().Warn("localnode_disconnect_cleanup_failed",
					"conn_id", sess.id,
					"client_id", sess.clientID,
					"client_kind", sess.clientKind,
					"failed_services", res.FailedServices,
					"error", discErr,
				)
			}
		}
		d.wg.Done()
	}()
	sc := newLineScanner(sess.conn)
	for sc.Scan() {
		var req struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params,omitempty"`
		}
		if uErr := json.Unmarshal(sc.Bytes(), &req); uErr != nil {
			d.logger().Warn("localnode_ipc_decode_failed",
				"conn_id", sess.id,
				"client_id", sess.clientID,
				"error", uErr,
			)
			return
		}
		resp := rpcResp{ID: req.ID}
		if res, err := d.dispatch(sess, req.Method, req.Params); err != nil {
			resp.Error = err.Error()
		} else if raw, mErr := json.Marshal(res); mErr != nil {
			d.logger().Error("localnode_ipc_marshal_failed", "conn_id", sess.id, "client_id", sess.clientID, "method", req.Method, "error", mErr)
			resp.Error = mErr.Error()
		} else {
			resp.OK, resp.Result = true, raw
		}
		if wErr := writeJSONLine(sess.conn, resp); wErr != nil {
			if !d.isClosing() {
				d.logger().Warn("localnode_ipc_write_failed", "conn_id", sess.id, "client_id", sess.clientID, "method", req.Method, "error", wErr)
			}
			return
		}
		if sess.triggerShutdown {
			go func() { _ = d.Close() }()
			return
		}
	}
	if sErr := sc.Err(); sErr != nil && !d.isClosing() {
		d.logger().Warn("localnode_ipc_read_failed", "conn_id", sess.id, "client_id", sess.clientID, "error", sErr)
	}
}

func (d *Daemon) ping(ctx context.Context) (PingResult, error) {
	integrity, err := d.store.IntegrityCheck(ctx)
	if err != nil {
		return PingResult{}, err
	}
	pid := int64(os.Getpid())
	ticks, _ := d.ops.readTicks(pid)
	d.mu.Lock()
	defer d.mu.Unlock()
	return PingResult{
		PID:             pid,
		StartTicks:      ticks,
		Revision:        d.revision,
		DBIntegrity:     integrity,
		ProtocolVersion: CurrentProtocolVersion,
		DaemonVersion:   d.daemonVersion,
		Capabilities:    daemonCapabilities(),
	}, nil
}

func (d *Daemon) dispatch(sess *connSession, method string, rawParams json.RawMessage) (any, error) {
	d.touchActivity()
	var p struct {
		ClientID             string `json:"client_id"`
		ClientKind           string `json:"client_kind"`
		ClientVersion        string `json:"client_version"`
		MinProtocolVersion   int    `json:"min_protocol_version"`
		MaxProtocolVersion   int    `json:"max_protocol_version"`
		ServiceID            string `json:"service_id"`
		PID                  int64  `json:"pid"`
		StartTicks           int64  `json:"start_ticks"`
		ServedModel          string `json:"served_model"`
		ContextSize          int64  `json:"context_size"`
		JobID                string `json:"job_id"`
		OwnerClientID        string `json:"owner_client_id"`
		StopOwnedServices    bool   `json:"stop_owned_services"`
		StopUnleasedSameKind bool   `json:"stop_unleased_same_kind"`
		Force                bool   `json:"force"`
		Reason               string `json:"reason"`
	}
	if len(rawParams) > 0 && method != "StartService" {
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
	}
	ctx, cancel := dbCtx()
	defer cancel()
	switch method {
	case "Ping":
		return d.ping(ctx)
	case "Shutdown":
		return d.handleShutdown(ctx, sess, ShutdownParams{Force: p.Force, Reason: p.Reason})
	case "Status":
		return d.status(ctx)
	case "RegisterClient":
		return d.registerClient(sess, p.ClientID, p.ClientKind, p.MinProtocolVersion, p.MaxProtocolVersion)
	case "ListServices":
		recs, err := d.store.ListServices(ctx)
		d.mu.Lock()
		for i := range recs {
			if ms := d.services[recs[i].ServiceID]; ms != nil {
				recs[i].Adopted, recs[i].LeaseHolders = ms.rec.Adopted, slices.Sorted(maps.Keys(ms.leases))
				if len(ms.rec.Workers) > 0 {
					recs[i].Workers = slices.Clone(ms.rec.Workers)
				}
			}
		}
		d.mu.Unlock()
		return ListServicesResult{recs}, err
	case "StopService":
		return d.stopService(ctx, p.ServiceID)
	case "DiscardService":
		return d.discardService(ctx, p.ServiceID)
	case "AckServiceExit":
		return d.ackServiceExit(ctx, p.ServiceID, p.PID, p.StartTicks)
	case "CancelJob":
		if p.JobID == "" {
			return nil, errors.New("job_id is required")
		}
		job, err := d.store.CancelJob(ctx, p.JobID, nowRFC3339())
		if err == nil {
			d.bumpRevision()
		}
		return job, err
	case "ListJobs":
		jobs, err := d.store.ListJobs(ctx)
		return ListJobsResult{jobs}, err
	case "CheckHostLock":
		return CheckHostLockAdmission(d.hostLockPath, d.hostState), nil
	}
	if sess.clientID == "" {
		return nil, errors.New("client not registered")
	}
	switch method {
	case "StartService":
		var sp StartServiceParams
		if err := json.Unmarshal(rawParams, &sp); err != nil {
			return nil, err
		}
		return d.startService(ctx, sess.clientID, sess.clientKind, sp)
	case "MarkServiceReady":
		return d.markServiceReady(ctx, p.ServiceID, p.PID, p.StartTicks, p.ServedModel, p.ContextSize)
	case "AcquireLease":
		d.mu.Lock()
		defer d.mu.Unlock()
		ms := d.services[p.ServiceID]
		if ms == nil || ms.stopping || (ms.rec.State != ServiceStateRunning && ms.rec.State != ServiceStateStarting) {
			return nil, fmt.Errorf("%w: %s", ErrServiceNotRunning, p.ServiceID)
		}
		ms.leases[sess.clientID] = struct{}{}
		d.revision++
		return LeaseResult{ServiceID: p.ServiceID, LeaseHolders: slices.Sorted(maps.Keys(ms.leases))}, nil
	case "ReleaseLease":
		return d.releaseLease(sess.clientID, p.ServiceID)
	case "EnqueueJob":
		if p.JobID == "" || (p.OwnerClientID != "" && p.OwnerClientID != sess.clientID) {
			return nil, errors.New("invalid enqueue job request")
		}
		d.jobMu.Lock()
		defer d.jobMu.Unlock()
		d.mu.Lock()
		draining := d.closing || d.draining
		d.mu.Unlock()
		if draining {
			return nil, ErrDaemonDraining
		}
		now := nowRFC3339()
		job := JobRecord{p.JobID, sess.clientID, sess.clientKind, JobStateQueued, now, now}
		if err := d.store.InsertJob(ctx, job); err != nil {
			return nil, err
		}
		d.bumpRevision()
		return job, nil
	case "ClientDisconnect":
		if p.ClientID != "" && p.ClientID != sess.clientID {
			return nil, errors.New("client_id mismatch")
		}
		sess.graceful = true
		return d.handleDisconnect(sess.id, sess.clientID, sess.clientKind, p.StopOwnedServices, p.StopUnleasedSameKind)
	default:
		return nil, fmt.Errorf("unknown method: %s", method)
	}
}
