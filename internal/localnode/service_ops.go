package localnode

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
)

func (d *Daemon) status(ctx context.Context) (StatusResult, error) {
	ping, e1 := d.ping(ctx)
	svcs, e2 := d.store.ListServices(ctx)
	jobs, e3 := d.store.ListJobs(ctx)
	if err := cmp.Or(e1, e2, e3); err != nil {
		return StatusResult{}, err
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
}

func (d *Daemon) registerClient(sess *connSession, clientID, clientKind string, minProto, maxProto int) (RegisterClientResult, error) {
	if clientID == "" || (clientKind != ClientKindStudio && clientKind != ClientKindCLI) {
		return RegisterClientResult{}, errors.New("invalid register params")
	}
	negotiated, protoErr := validateClientProtocol(minProto, maxProto)
	if protoErr != nil {
		return RegisterClientResult{}, protoErr
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing || d.draining {
		return RegisterClientResult{}, ErrDaemonDraining
	}
	if sess.clientID != "" && sess.clientID != clientID && !sess.graceful {
		return RegisterClientResult{}, fmt.Errorf("connection already registered as %s", sess.clientID)
	}
	if owner, ok := d.activeClients[clientID]; ok && owner != sess.id {
		return RegisterClientResult{}, fmt.Errorf("%w: %s", ErrClientIDInUse, clientID)
	}
	d.activeClients[clientID], sess.clientID, sess.clientKind, sess.graceful = sess.id, clientID, clientKind, false
	return RegisterClientResult{
		ClientID:        clientID,
		ClientKind:      clientKind,
		ProtocolVersion: negotiated,
		DaemonVersion:   d.daemonVersion,
		Capabilities:    daemonCapabilities(),
	}, nil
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
	envOpts := supervisor.EnvOptions{ExtraPairs: p.Env, Family: fam, LANAccess: p.LANAccess, SkipLongTmpRewrite: true, ApplyFastStart: fam != ""}
	if p.ReplaceEnv {
		envOpts.Base, envOpts.ExtraPairs = p.Env, nil
	}
	cmd.Env = supervisor.SanitizeProcessEnv(envOpts)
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
	now := nowRFC3339()
	reqMLXVLM := p.RequireMLXVLM || engine.MLXArgsUseVLMServer(p.Args)
	var err error
	if ticks, err = d.ops.readTicks(pid); err != nil || ticks <= 0 {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			waitErr := cmd.Wait()
			committed = true
			exitCode, exitReason := waitExitDetail(cmd, waitErr)
			rec := ServiceRecord{
				ServiceID: p.ServiceID, OwnerClientID: clientID, OwnerKind: clientKind, Cmd: p.Cmd, Args: slices.Clone(p.Args),
				PID: pid, StartTicks: 0, Retention: p.Retention, State: ServiceStateExited, Endpoint: p.Endpoint, Model: p.Model,
				ServedModel: p.ServedModel, ContextSize: p.ContextSize, RequireMLXVLM: reqMLXVLM,
				Engine: p.Engine, Port: p.Port, LogFile: p.LogFile, ExtraArgs: slices.Clone(p.ExtraArgs), Origin: p.Origin,
				ExitCode: exitCode, ExitReason: exitReason, CreatedAt: now, UpdatedAt: now,
			}
			_ = d.store.UpsertService(ctx, rec)
			d.bumpRevision()
			return rec, nil
		}
		d.logger().Error("localnode_service_start_failed", "stage", "read_ticks", "service_id", p.ServiceID, "pid", pid, "error", err)
		return ServiceRecord{}, fmt.Errorf("read process ticks: %w", err)
	}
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
	ms := &managedService{rec: rec, family: fam, leases: leases, reaped: make(chan struct{})}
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
	if rec.State == ServiceStateStarting && !p.SkipReadinessMonitor {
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

func (d *Daemon) resolveUnloadFamily(rec ServiceRecord) string {
	d.mu.Lock()
	var fam string
	if ms := d.services[rec.ServiceID]; ms != nil {
		fam = strings.TrimSpace(ms.family)
	}
	d.mu.Unlock()
	if supervisor.SupportsGracefulUnload(fam) {
		return fam
	}
	if eng := strings.TrimSpace(rec.Engine); supervisor.SupportsGracefulUnload(eng) {
		return eng
	}
	return resolveFamily("", rec.Cmd, rec.Args)
}

func (d *Daemon) executeStop(rec ServiceRecord, reaped <-chan struct{}) (ServiceRecord, error) {
	return d.executeStopWithState(rec, reaped, ServiceStateStopped, nil, "")
}

func (d *Daemon) executeStopWithState(rec ServiceRecord, reaped <-chan struct{}, doneState string, exitCode *int, exitReason string) (ServiceRecord, error) {
	fam := d.resolveUnloadFamily(rec)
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
