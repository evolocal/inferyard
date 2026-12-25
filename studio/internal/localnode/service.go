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
	"syscall"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/hostlock"
	"inferyard/internal/logging"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
)

type (
	ProcessOps struct {
		ReadTicks    func(pid int64) (int64, error)
		Signal       func(pid int64, sig os.Signal) error
		Isolate      func(cmd *exec.Cmd) error
		GracefulWait time.Duration
	}
	Config struct {
		StateDir, SocketPath, HostLockDir, HostLockPath, HostStatePath string
		ProcessOps                                                     ProcessOps
		AdoptPollInterval                                              time.Duration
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
	}
	Daemon struct {
		log                                         *slog.Logger
		lock                                        *InstanceLock
		ln                                          net.Listener
		stateDir, sockPath, hostLockPath, hostState string
		adoptPoll                                   time.Duration
		store                                       *Store
		ops                                         ProcessOps
		stopCh                                      chan struct{}
		mu                                          sync.Mutex
		closing                                     bool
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

func checkIdentity(ops ProcessOps, pid, want int64, mismatchIsGone bool) (bool, error) {
	if pid <= 0 || want <= 0 {
		return false, fmt.Errorf("%w: invalid identity (%d, %d)", ErrIdentityUnverified, pid, want)
	}
	ticks, err := ops.readTicks(pid)
	if errors.Is(err, os.ErrNotExist) || (mismatchIsGone && err == nil && ticks != want) {
		return false, nil
	}
	if err != nil || ticks <= 0 || ticks != want {
		return false, fmt.Errorf("%w: pid=%d want=%d got=%d err=%v", ErrIdentityUnverified, pid, want, ticks, err)
	}
	return true, nil
}

func isReaped(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func VerifyAndStop(ops ProcessOps, pid, want int64, reaped <-chan struct{}) error {
	if alive, err := checkIdentity(ops, pid, want, false); err != nil || !alive {
		return err
	}
	sigFn := proctree.SignalPID
	if ops.Signal != nil {
		sigFn = ops.Signal
	}
	for _, step := range []struct {
		sig  os.Signal
		wait time.Duration
	}{{syscall.SIGTERM, cmp.Or(ops.GracefulWait, 1500*time.Millisecond)}, {os.Kill, time.Second}} {
		if err := sigFn(pid, step.sig); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("signal %v pid=%d: %w", step.sig, pid, err)
		}
		for deadline := time.Now().Add(step.wait); ; {
			if isReaped(reaped) {
				return nil
			}
			if a, err := checkIdentity(ops, pid, want, true); err != nil || !a {
				return err
			}
			rem := time.Until(deadline)
			if rem <= 0 {
				break
			}
			t := time.NewTimer(min(10*time.Millisecond, rem))
			select {
			case <-reaped:
				t.Stop()
			case <-t.C:
			}
		}
	}
	return fmt.Errorf("process pid=%d did not exit after SIGKILL", pid)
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
	st, err := OpenStore(filepath.Join(cfg.StateDir, DefaultDBName))
	if err != nil {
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
		log: baseLog, stateDir: cfg.StateDir, lock: lock, hostLockPath: hl, hostState: hs, adoptPoll: cmp.Or(cfg.AdoptPollInterval, 2*time.Second),
		store: st, ops: cfg.ProcessOps, stopCh: make(chan struct{}), activeClients: map[string]uint64{},
		services: map[string]*managedService{}, starting: map[string]struct{}{}, conns: map[*connSession]struct{}{},
	}
	if err = d.adoptPersistedServices(); err == nil {
		d.ln, d.sockPath, err = listenTransport(cfg.StateDir, ResolveSocketPath(cfg.StateDir, cfg.SocketPath))
	}
	if err != nil {
		_ = st.Close()
		_ = lock.Close()
		return nil, err
	}
	d.log = baseLog.With("socket_path", d.sockPath)
	d.log.Info("localnode_started", "state_dir", cfg.StateDir, "adopted_services", len(d.services))
	d.wg.Add(2)
	go d.acceptLoop()
	go d.adoptLivenessLoop()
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
		return nil
	}
	d.closing = true
	close(d.stopCh)
	conns := slices.Collect(maps.Keys(d.conns))
	d.mu.Unlock()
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
		d.nextConnID++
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
			res, discErr := d.handleDisconnect(sess.id, sess.clientID, sess.clientKind, false, true)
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
	return PingResult{pid, ticks, d.revision, integrity}, nil
}

func (d *Daemon) dispatch(sess *connSession, method string, rawParams json.RawMessage) (any, error) {
	var p struct {
		ClientID          string `json:"client_id"`
		ClientKind        string `json:"client_kind"`
		ServiceID         string `json:"service_id"`
		JobID             string `json:"job_id"`
		OwnerClientID     string `json:"owner_client_id"`
		StopOwnedServices bool   `json:"stop_owned_services"`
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
	case "Status":
		ping, e1 := d.ping(ctx)
		svcs, e2 := d.store.ListServices(ctx)
		jobs, e3 := d.store.ListJobs(ctx)
		if err := cmp.Or(e1, e2, e3); err != nil {
			return nil, err
		}
		running, queued := 0, 0
		for _, s := range svcs {
			if s.State == ServiceStateRunning {
				running++
			}
		}
		for _, j := range jobs {
			if j.State == JobStateQueued {
				queued++
			}
		}
		return StatusResult{ping.PID, ping.StartTicks, ping.Revision, d.stateDir, d.sockPath, ping.DBIntegrity, len(svcs), running, len(jobs), queued, CheckHostLockAdmission(d.hostLockPath, d.hostState)}, nil
	case "RegisterClient":
		if p.ClientID == "" || (p.ClientKind != ClientKindStudio && p.ClientKind != ClientKindCLI) {
			return nil, errors.New("invalid register params")
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if sess.clientID != "" && sess.clientID != p.ClientID && !sess.graceful {
			return nil, fmt.Errorf("connection already registered as %s", sess.clientID)
		}
		if owner, ok := d.activeClients[p.ClientID]; ok && owner != sess.id {
			return nil, fmt.Errorf("%w: %s", ErrClientIDInUse, p.ClientID)
		}
		d.activeClients[p.ClientID], sess.clientID, sess.clientKind, sess.graceful = sess.id, p.ClientID, p.ClientKind, false
		return RegisterClientResult{p.ClientID, p.ClientKind}, nil
	case "ListServices":
		recs, err := d.store.ListServices(ctx)
		d.mu.Lock()
		for i := range recs {
			if ms := d.services[recs[i].ServiceID]; ms != nil {
				recs[i].Adopted, recs[i].LeaseHolders = ms.rec.Adopted, slices.Sorted(maps.Keys(ms.leases))
			}
		}
		d.mu.Unlock()
		return ListServicesResult{recs}, err
	case "StopService":
		return d.stopService(ctx, p.ServiceID)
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
	case "AcquireLease":
		d.mu.Lock()
		defer d.mu.Unlock()
		ms := d.services[p.ServiceID]
		if ms == nil || ms.stopping || ms.rec.State != ServiceStateRunning {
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
		return d.handleDisconnect(sess.id, sess.clientID, sess.clientKind, p.StopOwnedServices, false)
	default:
		return nil, fmt.Errorf("unknown method: %s", method)
	}
}

func (d *Daemon) probeState(pid, startTicks int64) string {
	if alive, err := checkIdentity(d.ops, pid, startTicks, false); err != nil {
		return ServiceStateIdentityUnverified
	} else if alive {
		return ServiceStateRunning
	}
	return ServiceStateExited
}

func (d *Daemon) adoptPersistedServices() error {
	ctx, cancel := dbCtx()
	defer cancel()
	records, err := d.store.ListServices(ctx)
	if err != nil {
		d.logger().Error("localnode_adopt_list_failed", "error", err)
		return err
	}
	now := nowRFC3339()
	for _, rec := range records {
		if rec.State == ServiceStateRunning || rec.State == ServiceStateIdentityUnverified {
			if next := d.probeState(rec.PID, rec.StartTicks); next != rec.State {
				if _, uErr := d.store.UpdateServiceStateIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, next, now); uErr != nil {
					d.logger().Warn("localnode_adopt_state_update_failed",
						"service_id", rec.ServiceID,
						"pid", rec.PID,
						"next_state", next,
						"error", uErr,
					)
				}
				rec.State, rec.UpdatedAt = next, now
			}
			if rec.State != ServiceStateExited {
				rec.Adopted = true
				d.services[rec.ServiceID] = &managedService{rec: rec, leases: map[string]struct{}{}}
			}
		}
	}
	return nil
}

func (d *Daemon) recordExit(id string, pid, ticks int64, state string, adoptedOnly bool) {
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
	if _, uErr := d.updateServiceDB(id, pid, ticks, state, ts); uErr != nil {
		d.logger().Error("localnode_record_exit_db_failed", "service_id", id, "pid", pid, "state", state, "error", uErr)
	}
	d.dbUpdateWG.Done()
	d.bumpRevision()
}
func (d *Daemon) adoptLivenessLoop() {
	defer d.wg.Done()
	ticker := time.NewTicker(d.adoptPoll)
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			var list []ServiceRecord
			d.mu.Lock()
			for _, ms := range d.services {
				if !d.closing && ms.rec.Adopted && !ms.stopping && ms.rec.State == ServiceStateRunning {
					list = append(list, ms.rec)
				}
			}
			d.mu.Unlock()
			for _, c := range list {
				if ns := d.probeState(c.PID, c.StartTicks); ns != ServiceStateRunning {
					d.recordExit(c.ServiceID, c.PID, c.StartTicks, ns, true)
				}
			}
		}
	}
}
func (d *Daemon) reserveStart(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, busy := d.starting[id]
	ms := d.services[id]
	switch {
	case d.closing:
		return errors.New("daemon is shutting down")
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
			} else if stopErr := VerifyAndStop(d.ops, pid, ticks, nil); stopErr != nil {
				d.logger().Warn("localnode_start_cleanup_failed", "service_id", p.ServiceID, "pid", pid, "error", stopErr)
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		}
	}()
	cmd, fam := exec.Command(p.Cmd, p.Args...), resolveFamily(p.Family, p.Cmd, p.Args)
	cmd.Env = supervisor.SanitizeProcessEnv(supervisor.EnvOptions{ExtraPairs: p.Env, Family: fam, LANAccess: true, SkipLongTmpRewrite: true, ApplyFastStart: fam != ""})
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
	pid = int64(cmd.Process.Pid)
	var err error
	if ticks, err = d.ops.readTicks(pid); err != nil || ticks <= 0 {
		d.logger().Error("localnode_service_start_failed", "stage", "read_ticks", "service_id", p.ServiceID, "pid", pid, "error", err)
		return ServiceRecord{}, fmt.Errorf("read process ticks: %w", err)
	}
	now := nowRFC3339()
	rec := ServiceRecord{
		ServiceID: p.ServiceID, OwnerClientID: clientID, OwnerKind: clientKind, Cmd: p.Cmd, Args: slices.Clone(p.Args),
		PID: pid, StartTicks: ticks, Retention: p.Retention, State: ServiceStateRunning, Endpoint: p.Endpoint, Model: p.Model,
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
	go func() {
		waitErr := cmd.Wait()
		if waitErr != nil {
			d.logger().Warn("localnode_service_exited", "service_id", p.ServiceID, "pid", pid, "error", waitErr)
		} else {
			d.logger().Info("localnode_service_exited", "service_id", p.ServiceID, "pid", pid)
		}
		close(ms.reaped)
		d.recordExit(p.ServiceID, pid, ticks, ServiceStateExited, false)
	}()
	return rec, nil
}

func (d *Daemon) releaseLease(clientID, serviceID string) (LeaseResult, error) {
	var target *managedService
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
		ms.stopping, target = true, ms
	}
	d.mu.Unlock()
	if target != nil {
		if _, err := d.executeStop(target.rec, target.reaped); err != nil {
			return LeaseResult{ServiceID: serviceID, LeaseHolders: holders}, err
		}
	}
	return LeaseResult{serviceID, holders, target != nil}, nil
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
		d.mu.Unlock()
		return d.executeStop(ms.rec, ms.reaped)
	}
	d.mu.Unlock()
	rec, found, err := d.store.GetService(ctx, serviceID)
	if err != nil || !found {
		return ServiceRecord{}, cmp.Or(err, fmt.Errorf("%w: %s", ErrServiceNotFound, serviceID))
	}
	if rec.State != ServiceStateRunning && rec.State != ServiceStateIdentityUnverified {
		return rec, nil
	}
	return d.executeStop(rec, nil)
}

func (d *Daemon) handleDisconnect(connID uint64, clientID, clientKind string, stopOwned, unexpectedEOF bool) (res ClientDisconnectResult, err error) {
	var targets []*managedService
	leasesChanged := false
	d.mu.Lock()
	if d.activeClients[clientID] != connID {
		d.mu.Unlock()
		return res, nil
	}
	delete(d.activeClients, clientID)
	for _, ms := range d.services {
		if _, held := ms.leases[clientID]; held {
			delete(ms.leases, clientID)
			leasesChanged = true
		}
		if ms.rec.OwnerClientID == clientID && ms.rec.Retention == RetentionStopWithOwner && (stopOwned || unexpectedEOF) {
			ms.pendingStop = true
		}
		if ms.pendingStop && len(ms.leases) == 0 && !ms.stopping {
			ms.stopping = true
			targets = append(targets, ms)
		}
	}
	d.mu.Unlock()
	slices.SortFunc(targets, func(a, b *managedService) int { return strings.Compare(a.rec.ServiceID, b.rec.ServiceID) })
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, ms := range targets {
		wg.Add(1)
		go func(idx int, m *managedService) { defer wg.Done(); _, errs[idx] = d.executeStop(m.rec, m.reaped) }(i, ms)
	}
	wg.Wait()
	for i, ms := range targets {
		if errs[i] == nil {
			res.StoppedServiceIDs = append(res.StoppedServiceIDs, ms.rec.ServiceID)
		} else {
			d.logger().Warn("localnode_disconnect_stop_failed", "client_id", clientID, "service_id", ms.rec.ServiceID, "error", errs[i])
			if res.FailedServices == nil {
				res.FailedServices = map[string]string{}
			}
			res.FailedServices[ms.rec.ServiceID] = errs[i].Error()
		}
	}
	if len(targets) == 0 && leasesChanged {
		d.bumpRevision()
	}
	if stopOwned && clientKind == ClientKindStudio {
		ctx, cancel := dbCtx()
		res.CancelledJobIDs, err = d.store.CancelQueuedJobsByOwner(ctx, clientID, nowRFC3339())
		cancel()
		if err != nil {
			d.logger().Warn("localnode_disconnect_cancel_jobs_failed", "client_id", clientID, "error", err)
		} else if len(res.CancelledJobIDs) > 0 {
			d.bumpRevision()
		}
	}
	return res, err
}

func (d *Daemon) executeStop(rec ServiceRecord, reaped <-chan struct{}) (ServiceRecord, error) {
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
	err := VerifyAndStop(d.ops, rec.PID, rec.StartTicks, reaped)
	unverified := errors.Is(err, ErrIdentityUnverified)
	if err != nil && !unverified {
		d.mu.Lock()
		if ms := d.services[rec.ServiceID]; ms != nil && ms.rec.PID == rec.PID && ms.rec.StartTicks == rec.StartTicks {
			ms.stopping = false
		}
		d.mu.Unlock()
		return ServiceRecord{}, err
	}
	newState, ts := ServiceStateStopped, nowRFC3339()
	if unverified {
		newState = ServiceStateIdentityUnverified
	}
	ctx, cancel := dbCtx()
	updated, storeErr := d.store.UpdateServiceStateIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, newState, ts)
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

func resolveFamily(family, cmd string, args []string) string {
	if fam := strings.TrimSpace(family); fam != "" {
		return fam
	}
	argv := make([]string, 0, 1+len(args))
	argv = append(argv, cmd)
	argv = append(argv, args...)
	if fam, ok := engine.InferFamilyFromArgv(argv); ok {
		return fam
	}
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(cmd)), ".exe"))
	if d, ok := engine.Lookup(base); ok {
		return d.ID()
	}
	joined := " " + strings.ToLower(strings.Join(args, " ")) + " "
	for _, d := range engine.All() {
		if det, ok := engine.DetectionOf(d.ID()); ok {
			for _, mod := range det.PythonEntrypointModules {
				rootMod := strings.SplitN(strings.ToLower(mod), ".", 2)[0]
				if rootMod != "" && strings.Contains(joined, " -m "+rootMod) {
					return d.ID()
				}
			}
		}
	}
	if strings.Contains(joined, "--engine strata") || strings.Contains(joined, "--engine=strata") || strings.Contains(joined, "polystrata") {
		return "polystrata"
	}
	return ""
}
