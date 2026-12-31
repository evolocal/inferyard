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
	"inferyard/internal/supervisor"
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
		ClientID           string `json:"client_id"`
		ClientKind         string `json:"client_kind"`
		ClientVersion      string `json:"client_version"`
		MinProtocolVersion int    `json:"min_protocol_version"`
		MaxProtocolVersion int    `json:"max_protocol_version"`
		ServiceID          string `json:"service_id"`
		PID                int64  `json:"pid"`
		StartTicks         int64  `json:"start_ticks"`
		ServedModel        string `json:"served_model"`
		ContextSize        int64  `json:"context_size"`
		JobID              string `json:"job_id"`
		OwnerClientID      string `json:"owner_client_id"`
		StopOwnedServices    bool   `json:"stop_owned_services"`
		StopUnleasedSameKind bool   `json:"stop_unleased_same_kind"`
		Force                bool   `json:"force"`
		Reason             string `json:"reason"`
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
		ping, e1 := d.ping(ctx)
		svcs, e2 := d.store.ListServices(ctx)
		jobs, e3 := d.store.ListJobs(ctx)
		if err := cmp.Or(e1, e2, e3); err != nil {
			return nil, err
		}
		running, queued := 0, 0
		for _, s := range svcs {
			if s.State == ServiceStateRunning || s.State == ServiceStateStarting {
				running++
			}
		}
		for _, j := range jobs {
			if j.State == JobStateQueued {
				queued++
			}
		}
		return StatusResult{
			PID: ping.PID, StartTicks: ping.StartTicks, Revision: ping.Revision,
			ProtocolVersion: ping.ProtocolVersion, DaemonVersion: ping.DaemonVersion, Capabilities: ping.Capabilities,
			StateDir: d.stateDir, SocketPath: d.sockPath, DBIntegrity: ping.DBIntegrity,
			ServiceCount: len(svcs), RunningServiceCount: running, JobCount: len(jobs), QueuedJobCount: queued,
			HostLock: CheckHostLockAdmission(d.hostLockPath, d.hostState),
		}, nil
	case "RegisterClient":
		if p.ClientID == "" || (p.ClientKind != ClientKindStudio && p.ClientKind != ClientKindCLI) {
			return nil, errors.New("invalid register params")
		}
		negotiated, protoErr := validateClientProtocol(p.MinProtocolVersion, p.MaxProtocolVersion)
		if protoErr != nil {
			return nil, protoErr
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.closing || d.draining {
			return nil, ErrDaemonDraining
		}
		if sess.clientID != "" && sess.clientID != p.ClientID && !sess.graceful {
			return nil, fmt.Errorf("connection already registered as %s", sess.clientID)
		}
		if owner, ok := d.activeClients[p.ClientID]; ok && owner != sess.id {
			return nil, fmt.Errorf("%w: %s", ErrClientIDInUse, p.ClientID)
		}
		d.activeClients[p.ClientID], sess.clientID, sess.clientKind, sess.graceful = sess.id, p.ClientID, p.ClientKind, false
		return RegisterClientResult{
			ClientID:        p.ClientID,
			ClientKind:      p.ClientKind,
			ProtocolVersion: negotiated,
			DaemonVersion:   d.daemonVersion,
			Capabilities:    daemonCapabilities(),
		}, nil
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

func (d *Daemon) recordExit(id string, pid, ticks int64, state string, adoptedOnly bool) {
	d.recordExitWithDetail(id, pid, ticks, state, nil, "", adoptedOnly)
}
func (d *Daemon) recordExitWithDetail(id string, pid, ticks int64, state string, exitCode *int, exitReason string, adoptedOnly bool) {
	ts := nowRFC3339()
	d.mu.Lock()
	if ms := d.services[id]; d.closing || ms == nil || (adoptedOnly && !ms.rec.Adopted) || ms.stopping || ms.rec.PID != pid || ms.rec.StartTicks != ticks {
		d.mu.Unlock()
		return
	} else if state == ServiceStateIdentityUnverified {
		ms.rec.State, ms.rec.UpdatedAt = state, ts
	} else {
		delete(d.services, id)
	}
	d.dbUpdateWG.Add(1)
	d.mu.Unlock()
	ctx, cancel := dbCtx()
	_, uErr := d.store.UpdateServiceExitIfMatch(ctx, id, pid, ticks, state, exitCode, exitReason, ts)
	cancel()
	if uErr != nil {
		d.logger().Error("localnode_record_exit_db_failed", "service_id", id, "pid", pid, "state", state, "error", uErr)
	}
	d.dbUpdateWG.Done()
	d.bumpRevision()
}
func (d *Daemon) reserveStart(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, busy := d.starting[id]
	ms := d.services[id]
	switch {
	case d.closing || d.draining:
		return ErrDaemonDraining
	case busy:
		return fmt.Errorf("%w: %s", ErrServiceStarting, id)
	case ms != nil && ms.rec.State == ServiceStateIdentityUnverified:
		return fmt.Errorf("%w: %s", ErrIdentityUnverified, id)
	case ms != nil && (ms.rec.State == ServiceStateStarting || ms.rec.State == ServiceStateRunning):
		return fmt.Errorf("%w: %s", ErrServiceAlreadyRunning, id)
	}
	d.starting[id] = struct{}{}
	return nil
}

func (d *Daemon) startService(ctx context.Context, clientID, clientKind string, p StartServiceParams) (ServiceRecord, error) {
	if p.ServiceID == "" || p.Cmd == "" || (p.Retention != RetentionKeepOnExit && p.Retention != RetentionStopWithOwner) {
		return ServiceRecord{}, errors.New("invalid start service params")
	}
	initState := cmp.Or(strings.TrimSpace(p.InitialState), ServiceStateRunning)
	if initState != ServiceStateRunning && initState != ServiceStateStarting {
		return ServiceRecord{}, errors.New("invalid initial_state")
	}
	if err := supervisor.ValidateCommandCredentials(p.Cmd, p.Args); err != nil {
		return ServiceRecord{}, err
	}
	if err := d.reserveStart(p.ServiceID); err != nil {
		return ServiceRecord{}, err
	}
	var cmd *exec.Cmd
	var pid, ticks int64
	committed := false
	defer func() {
		d.mu.Lock()
		delete(d.starting, p.ServiceID)
		d.mu.Unlock()
		if !committed && cmd != nil && cmd.Process != nil {
			if pid <= 0 || ticks <= 0 {
				if kErr := cmd.Process.Kill(); kErr != nil && !errors.Is(kErr, os.ErrProcessDone) {
					d.logger().Warn("localnode_start_cleanup_failed", "service_id", p.ServiceID, "pid", pid, "error", kErr)
				}
			} else if stopErr := VerifyAndStopTree(d.ops, proctree.Identity{PID: pid, StartTicks: ticks}, nil, nil); stopErr != nil {
				d.logger().Warn("localnode_start_cleanup_failed", "service_id", p.ServiceID, "pid", pid, "error", stopErr)
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		}
	}()
	cmd, fam := exec.Command(p.Cmd, p.Args...), resolveFamily(p.Family, p.Cmd, p.Args)
	if wd := strings.TrimSpace(p.WorkingDirectory); wd != "" {
		cmd.Dir = wd
	}
	cmd.Env = supervisor.SanitizeProcessEnv(supervisor.EnvOptions{ExtraPairs: p.Env, Family: fam, LANAccess: p.LANAccess, SkipLongTmpRewrite: true, ApplyFastStart: fam != ""})
	logFile, logErr := openServiceLogFile(p.LogFile)
	if logErr != nil {
		d.logger().Error("localnode_service_start_failed", "stage", "open_log", "service_id", p.ServiceID, "engine", p.Engine, "log_file", p.LogFile, "error", logErr)
		return ServiceRecord{}, logErr
	}
	if logFile != nil {
		cmd.Stdout, cmd.Stderr = logFile, logFile
		defer func() {
			if logFile != nil {
				_ = logFile.Close()
			}
		}()
	}
	iso := proctree.IsolateProcess
	if d.ops.Isolate != nil {
		iso = d.ops.Isolate
	}
	if err := iso(cmd); err != nil {
		d.logger().Error("localnode_service_start_failed", "stage", "isolate", "service_id", p.ServiceID, "engine", p.Engine, "error", err)
		return ServiceRecord{}, err
	}
	if err := cmd.Start(); err != nil {
		d.logger().Error("localnode_service_start_failed", "stage", "exec_start", "service_id", p.ServiceID, "engine", p.Engine, "error", err)
		return ServiceRecord{}, err
	}
	if logFile != nil {
		_ = logFile.Close()
		logFile = nil
	}
	pid = int64(cmd.Process.Pid)
	var err error
	if ticks, err = d.ops.readTicks(pid); err != nil || ticks <= 0 {
		d.logger().Error("localnode_service_start_failed", "stage", "read_ticks", "service_id", p.ServiceID, "pid", pid, "error", err)
		return ServiceRecord{}, fmt.Errorf("read process ticks: %w", err)
	}
	now := nowRFC3339()
	reqMLXVLM := p.RequireMLXVLM || engine.MLXArgsUseVLMServer(p.Args)
	rec := ServiceRecord{
		ServiceID: p.ServiceID, OwnerClientID: clientID, OwnerKind: clientKind, Cmd: p.Cmd, Args: slices.Clone(p.Args),
		PID: pid, StartTicks: ticks, Retention: p.Retention, State: initState, Endpoint: p.Endpoint, Model: p.Model,
		ServedModel: p.ServedModel, ContextSize: p.ContextSize, RequireMLXVLM: reqMLXVLM,
		Engine: p.Engine, Port: p.Port, LogFile: p.LogFile, ExtraArgs: slices.Clone(p.ExtraArgs), Origin: p.Origin, CreatedAt: now, UpdatedAt: now,
	}
	if err = d.store.UpsertService(ctx, rec); err != nil {
		d.logger().Error("localnode_service_start_failed", "stage", "upsert_db", "service_id", p.ServiceID, "pid", pid, "error", err)
		return ServiceRecord{}, err
	}
	leases := map[string]struct{}{}
	if p.AcquireLease {
		leases[clientID] = struct{}{}
	}
	ms := &managedService{rec: rec, leases: leases, reaped: make(chan struct{})}
	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()
		if _, uErr := d.updateServiceDB(p.ServiceID, pid, ticks, ServiceStateStopped, nowRFC3339()); uErr != nil {
			d.logger().Warn("localnode_service_closing_db_failed", "service_id", p.ServiceID, "pid", pid, "error", uErr)
		}
		d.bumpRevision()
		return ServiceRecord{}, errors.New("daemon is shutting down")
	}
	d.services[p.ServiceID], rec.LeaseHolders, committed = ms, slices.Sorted(maps.Keys(leases)), true
	d.revision++
	d.mu.Unlock()
	d.logger().Info("localnode_service_started", "service_id", p.ServiceID, "pid", pid, "engine", p.Engine, "client_id", clientID)
	if rec.State == ServiceStateStarting {
		d.startReadinessMonitor(rec, fam, reqMLXVLM, time.Duration(p.ReadyTimeoutMs)*time.Millisecond, ms.reaped)
	}
	go func() {
		waitErr := cmd.Wait()
		if waitErr != nil {
			d.logger().Warn("localnode_service_exited", "service_id", p.ServiceID, "pid", pid, "error", waitErr)
		} else {
			d.logger().Info("localnode_service_exited", "service_id", p.ServiceID, "pid", pid)
		}
		var prevWorkers []proctree.Identity
		shouldSweep := false
		d.mu.Lock()
		if cur := d.services[p.ServiceID]; !d.closing && cur != nil && !cur.stopping && cur.rec.PID == pid && cur.rec.StartTicks == ticks && cur.rec.State != ServiceStateIdentityUnverified {
			prevWorkers = slices.Clone(cur.rec.Workers)
			shouldSweep = true
		}
		d.mu.Unlock()
		close(ms.reaped)
		exitCode, exitReason := waitExitDetail(cmd, waitErr)
		if shouldSweep {
			_ = d.sweepServiceWorkers(p.ServiceID, pid, ticks, prevWorkers)
		}
		d.recordExitWithDetail(p.ServiceID, pid, ticks, ServiceStateExited, exitCode, exitReason, false)
	}()
	return rec, nil
}

func (d *Daemon) releaseLease(clientID, serviceID string) (LeaseResult, error) {
	var targetRec ServiceRecord
	var targetReaped <-chan struct{}
	stopNow := false
	d.mu.Lock()
	ms := d.services[serviceID]
	if ms == nil {
		d.mu.Unlock()
		return LeaseResult{}, fmt.Errorf("%w: %s", ErrServiceNotRunning, serviceID)
	}
	if _, held := ms.leases[clientID]; held {
		delete(ms.leases, clientID)
		d.revision++
	}
	holders := slices.Sorted(maps.Keys(ms.leases))
	if ms.pendingStop && len(ms.leases) == 0 && !ms.stopping {
		ms.stopping, stopNow = true, true
		targetRec = ms.rec
		targetRec.Workers = slices.Clone(ms.rec.Workers)
		targetReaped = ms.reaped
	}
	d.mu.Unlock()
	if stopNow {
		if _, err := d.executeStop(targetRec, targetReaped); err != nil {
			return LeaseResult{ServiceID: serviceID, LeaseHolders: holders}, err
		}
	}
	return LeaseResult{serviceID, holders, stopNow}, nil
}

func (d *Daemon) stopService(ctx context.Context, serviceID string) (ServiceRecord, error) {
	d.mu.Lock()
	if _, reserved := d.starting[serviceID]; reserved {
		d.mu.Unlock()
		return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceStarting, serviceID)
	}
	if ms := d.services[serviceID]; ms != nil {
		if ms.stopping {
			d.mu.Unlock()
			return ServiceRecord{}, fmt.Errorf("service already stopping: %s", serviceID)
		}
		ms.stopping = true
		rec := ms.rec
		rec.Workers = slices.Clone(ms.rec.Workers)
		reaped := ms.reaped
		d.mu.Unlock()
		return d.executeStop(rec, reaped)
	}
	d.mu.Unlock()
	rec, found, err := d.store.GetService(ctx, serviceID)
	if err != nil || !found {
		return ServiceRecord{}, cmp.Or(err, fmt.Errorf("%w: %s", ErrServiceNotFound, serviceID))
	}
	if rec.State != ServiceStateRunning && rec.State != ServiceStateStarting && rec.State != ServiceStateIdentityUnverified {
		return rec, nil
	}
	d.mu.Lock()
	d.untrackedStops++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.untrackedStops--
		d.mu.Unlock()
	}()
	return d.executeStop(rec, nil)
}

func (d *Daemon) executeStop(rec ServiceRecord, reaped <-chan struct{}) (ServiceRecord, error) {
	return d.executeStopWithState(rec, reaped, ServiceStateStopped, nil, "")
}

func (d *Daemon) executeStopWithState(rec ServiceRecord, reaped <-chan struct{}, doneState string, exitCode *int, exitReason string) (ServiceRecord, error) {
	fam := strings.TrimSpace(rec.Engine)
	if !supervisor.SupportsGracefulUnload(fam) {
		fam = resolveFamily("", rec.Cmd, rec.Args)
	}
	if ep := strings.TrimSpace(rec.Endpoint); supervisor.SupportsGracefulUnload(fam) && !isReaped(reaped) {
		if ep == "" && rec.Port > 0 {
			ep = fmt.Sprintf("http://127.0.0.1:%d", rec.Port)
		}
		if alive, e := checkIdentity(d.ops, rec.PID, rec.StartTicks, false); ep != "" && e == nil && alive {
			supervisor.UnloadEngine(context.Background(), fam, ep, reaped)
		}
	}
	err := VerifyAndStopTree(d.ops, proctree.Identity{PID: rec.PID, StartTicks: rec.StartTicks}, rec.Workers, reaped)
	unverified := errors.Is(err, ErrIdentityUnverified)
	if err != nil && !unverified {
		d.mu.Lock()
		if ms := d.services[rec.ServiceID]; ms != nil && ms.rec.PID == rec.PID && ms.rec.StartTicks == rec.StartTicks {
			ms.stopping = false
		}
		d.mu.Unlock()
		return ServiceRecord{}, err
	}
	newState, ts := cmp.Or(doneState, ServiceStateStopped), nowRFC3339()
	if unverified {
		newState = ServiceStateIdentityUnverified
	}
	ctx, cancel := dbCtx()
	var updated bool
	var storeErr error
	if newState == ServiceStateExited {
		updated, storeErr = d.store.UpdateServiceExitIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, newState, exitCode, exitReason, ts)
	} else {
		updated, storeErr = d.store.UpdateServiceStateIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, newState, ts)
	}
	got, found, getErr := d.store.GetService(ctx, rec.ServiceID)
	cancel()
	terminalKeep := unverified && storeErr == nil && !updated && found && got.PID == rec.PID && got.StartTicks == rec.StartTicks &&
		(got.State == ServiceStateExited || got.State == ServiceStateStopped || got.State == "failed")
	d.mu.Lock()
	ms := d.services[rec.ServiceID]
	same := ms != nil && ms.rec.PID == rec.PID && ms.rec.StartTicks == rec.StartTicks
	switch {
	case (terminalKeep || !unverified) && same:
		delete(d.services, rec.ServiceID)
	case !terminalKeep && unverified && same:
		ms.stopping, ms.rec.State, ms.rec.UpdatedAt = false, newState, ts
	case !terminalKeep && unverified && ms == nil && updated && found && got.PID == rec.PID && got.StartTicks == rec.StartTicks:
		got.State, got.UpdatedAt = newState, ts
		d.services[rec.ServiceID] = &managedService{rec: got, leases: map[string]struct{}{}}
	}
	d.revision++
	d.mu.Unlock()
	if terminalKeep {
		return got, getErr
	}
	return got, cmp.Or(err, storeErr, getErr)
}

func (d *Daemon) markServiceReady(ctx context.Context, serviceID string, pid, startTicks int64, servedModel string, contextSize int64) (ServiceRecord, error) {
	if serviceID == "" || pid <= 0 || startTicks <= 0 {
		return ServiceRecord{}, errors.New("invalid mark service ready params")
	}
	d.mu.Lock()
	ms := d.services[serviceID]
	if d.closing || ms == nil || ms.stopping || ms.rec.PID != pid || ms.rec.StartTicks != startTicks {
		d.mu.Unlock()
		return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceNotRunning, serviceID)
	}
	if ms.rec.State == ServiceStateRunning {
		cp := ms.rec
		cp.Workers = slices.Clone(ms.rec.Workers)
		d.mu.Unlock()
		return cp, nil
	}
	if ms.rec.State != ServiceStateStarting {
		d.mu.Unlock()
		return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceNotRunning, serviceID)
	}
	d.mu.Unlock()
	ts := nowRFC3339()
	if updated, err := d.store.UpdateServiceReadyIfMatch(ctx, serviceID, pid, startTicks, servedModel, contextSize, ts); err != nil {
		return ServiceRecord{}, err
	} else if !updated {
		return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceNotRunning, serviceID)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ms = d.services[serviceID]
	if d.closing || ms == nil || ms.stopping || ms.rec.PID != pid || ms.rec.StartTicks != startTicks || ms.rec.State != ServiceStateStarting {
		return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceNotRunning, serviceID)
	}
	ms.rec.State, ms.rec.UpdatedAt = ServiceStateRunning, ts
	if sm := strings.TrimSpace(servedModel); sm != "" {
		ms.rec.ServedModel = sm
	}
	if contextSize > 0 {
		ms.rec.ContextSize = contextSize
	}
	d.revision++
	cp := ms.rec
	cp.Workers = slices.Clone(ms.rec.Workers)
	return cp, nil
}
