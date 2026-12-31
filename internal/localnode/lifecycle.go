package localnode

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/supervisor"
)

func shouldStopServiceOnDisconnect(ownerMatch bool, retention string, stopOwned bool) bool {
	if !ownerMatch {
		return false
	}
	if stopOwned {
		return true
	}
	return retention == RetentionStopWithOwner
}

func shouldCancelQueuedJobsOnDisconnect(clientKind string) bool {
	return clientKind == ClientKindStudio
}

func (d *Daemon) touchActivity() {
	d.mu.Lock()
	d.lastActivity = time.Now()
	d.mu.Unlock()
}

func (d *Daemon) hasActiveStateLocked() bool {
	if d.closing || d.draining || len(d.activeClients) > 0 || len(d.conns) > 0 || len(d.starting) > 0 || d.untrackedStops > 0 {
		return true
	}
	for _, ms := range d.services {
		if ms.stopping || ms.rec.State == ServiceStateRunning || ms.rec.State == ServiceStateStarting {
			return true
		}
	}
	return time.Since(d.lastActivity) < d.idleTimeout
}

func (d *Daemon) tryIdleDrain() bool {
	d.jobMu.Lock()
	defer d.jobMu.Unlock()
	d.mu.Lock()
	if d.hasActiveStateLocked() {
		d.mu.Unlock()
		return false
	}
	d.mu.Unlock()
	ctx, cancel := dbCtx()
	jobs, err := d.store.ListJobs(ctx)
	cancel()
	if err != nil {
		return false
	}
	for _, j := range jobs {
		if j.State == JobStateQueued || j.State == JobStateRunning {
			return false
		}
	}
	d.mu.Lock()
	if d.hasActiveStateLocked() {
		d.mu.Unlock()
		return false
	}
	d.draining = true
	d.mu.Unlock()
	return true
}

func (d *Daemon) idleWatchLoop() {
	defer d.wg.Done()
	poll := max(min(d.idleTimeout/4, 250*time.Millisecond), 10*time.Millisecond)
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			if !d.tryIdleDrain() {
				continue
			}
			d.logger().Info("localnode_idle_shutdown", "idle_timeout", d.idleTimeout.String())
			go func() { _ = d.Close() }()
			return
		}
	}
}

func (d *Daemon) handleDisconnect(connID uint64, clientID, clientKind string, stopOwned, stopUnleasedSameKind bool) (res ClientDisconnectResult, err error) {
	type stopTarget struct {
		rec    ServiceRecord
		reaped <-chan struct{}
	}
	var targets []stopTarget
	leasesChanged := false
	d.mu.Lock()
	if d.activeClients[clientID] != connID {
		d.mu.Unlock()
		return res, nil
	}
	delete(d.activeClients, clientID)
	d.lastActivity = time.Now()
	for _, ms := range d.services {
		if _, held := ms.leases[clientID]; held {
			delete(ms.leases, clientID)
			leasesChanged = true
		}
		if shouldStopServiceOnDisconnect(ms.rec.OwnerClientID == clientID, ms.rec.Retention, stopOwned) {
			ms.pendingStop = true
		}
		sameKindUnleased := stopUnleasedSameKind && clientKind == ClientKindStudio && ms.rec.OwnerKind == ClientKindStudio &&
			(ms.rec.State == ServiceStateRunning || ms.rec.State == ServiceStateStarting) && len(ms.leases) == 0
		if (ms.pendingStop || sameKindUnleased) && len(ms.leases) == 0 && !ms.stopping {
			ms.stopping = true
			cp := ms.rec
			cp.Workers = slices.Clone(ms.rec.Workers)
			targets = append(targets, stopTarget{rec: cp, reaped: ms.reaped})
		}
	}
	d.mu.Unlock()
	slices.SortFunc(targets, func(a, b stopTarget) int { return strings.Compare(a.rec.ServiceID, b.rec.ServiceID) })
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Add(1)
		go func(idx int, t stopTarget) { defer wg.Done(); _, errs[idx] = d.executeStop(t.rec, t.reaped) }(i, tgt)
	}
	wg.Wait()
	for i, tgt := range targets {
		if errs[i] == nil {
			res.StoppedServiceIDs = append(res.StoppedServiceIDs, tgt.rec.ServiceID)
		} else {
			d.logger().Warn("localnode_disconnect_stop_failed", "client_id", clientID, "service_id", tgt.rec.ServiceID, "error", errs[i])
			if res.FailedServices == nil {
				res.FailedServices = map[string]string{}
			}
			res.FailedServices[tgt.rec.ServiceID] = errs[i].Error()
		}
	}
	if len(targets) == 0 && leasesChanged {
		d.bumpRevision()
	}
	if shouldCancelQueuedJobsOnDisconnect(clientKind) {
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

func waitExitDetail(cmd *exec.Cmd, waitErr error) (*int, string) {
	var ps *os.ProcessState
	if cmd != nil && cmd.ProcessState != nil {
		ps = cmd.ProcessState
	} else if ee := (*exec.ExitError)(nil); errors.As(waitErr, &ee) && ee != nil {
		ps = ee.ProcessState
	}
	if ps == nil {
		if waitErr == nil {
			z := 0
			return &z, ""
		}
		return nil, ""
	}
	code, sig := supervisor.ExtractProcessExit(ps, waitErr)
	if code < 0 && strings.EqualFold(sig, "killed") {
		code = 137
	}
	var reason string
	if s := strings.TrimSpace(sig); s != "" {
		reason = "signal: " + s
	}
	return &code, reason
}

func (d *Daemon) failStartingService(serviceID string, pid, startTicks int64, reason string) {
	d.mu.Lock()
	ms := d.services[serviceID]
	if d.closing || ms == nil || ms.stopping || isReaped(ms.reaped) || ms.rec.PID != pid || ms.rec.StartTicks != startTicks || ms.rec.State != ServiceStateStarting {
		d.mu.Unlock()
		return
	}
	ms.stopping = true
	rec := ms.rec
	rec.Workers = slices.Clone(ms.rec.Workers)
	reaped := ms.reaped
	d.mu.Unlock()
	_, _ = d.executeStopWithState(rec, reaped, ServiceStateExited, nil, strings.TrimSpace(reason))
}

func (d *Daemon) discardService(ctx context.Context, serviceID string) (ServiceRecord, error) {
	id := strings.TrimSpace(serviceID)
	if id == "" {
		return ServiceRecord{}, errors.New("service_id is required")
	}
	d.mu.Lock()
	if _, reserved := d.starting[id]; reserved {
		d.mu.Unlock()
		return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceStarting, id)
	}
	ms := d.services[id]
	var rec ServiceRecord
	if ms != nil {
		if ms.stopping {
			d.mu.Unlock()
			return ServiceRecord{}, fmt.Errorf("service already stopping: %s", id)
		}
		if ms.rec.State != ServiceStateIdentityUnverified {
			state := ms.rec.State
			d.mu.Unlock()
			if state == ServiceStateRunning || state == ServiceStateStarting {
				return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceAlreadyRunning, id)
			}
			return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceNotFound, id)
		}
		ms.stopping = true
		rec = ms.rec
		rec.Workers = slices.Clone(ms.rec.Workers)
		d.mu.Unlock()
	} else {
		d.mu.Unlock()
		got, found, err := d.store.GetService(ctx, id)
		if err != nil || !found {
			return ServiceRecord{}, cmp.Or(err, fmt.Errorf("%w: %s", ErrServiceNotFound, id))
		}
		if got.State != ServiceStateIdentityUnverified {
			if got.State == ServiceStateRunning || got.State == ServiceStateStarting {
				return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceAlreadyRunning, id)
			}
			return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceNotFound, id)
		}
		rec = got
	}
	deleted, err := d.store.DeleteServiceIfState(ctx, id, ServiceStateIdentityUnverified)
	d.mu.Lock()
	if cur := d.services[id]; cur != nil {
		if cur == ms {
			if deleted && err == nil {
				delete(d.services, id)
			} else {
				ms.stopping = false
			}
		} else if ms == nil && deleted && err == nil && cur.rec.State == ServiceStateIdentityUnverified && cur.rec.PID == rec.PID && cur.rec.StartTicks == rec.StartTicks {
			delete(d.services, id)
		}
	}
	if deleted && err == nil {
		d.revision++
	}
	d.mu.Unlock()
	if err != nil {
		return ServiceRecord{}, err
	}
	if !deleted {
		return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceNotFound, id)
	}
	rec.State, rec.UpdatedAt = ServiceStateStopped, nowRFC3339()
	return rec, nil
}

func (d *Daemon) ackServiceExit(ctx context.Context, serviceID string, pid, startTicks int64) (map[string]any, error) {
	id := strings.TrimSpace(serviceID)
	if id == "" || pid <= 0 || startTicks <= 0 {
		return nil, errors.New("invalid ack service exit params")
	}
	acked, err := d.store.AcknowledgeServiceExit(ctx, id, pid, startTicks)
	if err != nil {
		return nil, err
	}
	if acked {
		d.bumpRevision()
	}
	return map[string]any{"acknowledged": acked}, nil
}
