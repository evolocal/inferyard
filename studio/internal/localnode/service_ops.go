package localnode

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
)

func (d *Daemon) acquireLease(clientID, serviceID string) (LeaseResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ms, ok := d.services[serviceID]
	if !ok || ms.stopping || ms.rec.State != ServiceStateRunning {
		return LeaseResult{}, fmt.Errorf("%w: %s", ErrServiceNotRunning, serviceID)
	}
	ms.leases[clientID] = struct{}{}
	d.bumpRevisionLocked()
	return LeaseResult{
		ServiceID:    serviceID,
		LeaseHolders: sortedLeaseKeys(ms.leases),
	}, nil
}

func (d *Daemon) releaseLease(clientID, serviceID string) (LeaseResult, error) {
	var target *stopTarget
	var holders []string

	d.mu.Lock()
	ms, ok := d.services[serviceID]
	if !ok {
		d.mu.Unlock()
		return LeaseResult{}, fmt.Errorf("%w: %s", ErrServiceNotRunning, serviceID)
	}
	if _, held := ms.leases[clientID]; held {
		delete(ms.leases, clientID)
		d.bumpRevisionLocked()
	}
	holders = sortedLeaseKeys(ms.leases)
	if ms.pendingStop && len(ms.leases) == 0 && !ms.stopping {
		ms.stopping = true
		t := stopTargetFromRecord(ms.rec, ms.reaped)
		target = &t
	}
	d.mu.Unlock()

	if target != nil {
		if _, err := d.executeStop(*target); err != nil {
			return LeaseResult{ServiceID: serviceID, LeaseHolders: holders}, err
		}
		return LeaseResult{ServiceID: serviceID, LeaseHolders: holders, Stopped: true}, nil
	}
	return LeaseResult{ServiceID: serviceID, LeaseHolders: holders, Stopped: false}, nil
}

func (d *Daemon) stopService(serviceID string) (ServiceRecord, error) {
	if target, ok, err := d.claimStopTarget(serviceID); err != nil {
		return ServiceRecord{}, err
	} else if ok {
		return d.executeStop(target)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	rec, found, err := d.store.GetService(ctx, serviceID)
	cancel()
	if err != nil {
		return ServiceRecord{}, err
	}
	if !found {
		return ServiceRecord{}, fmt.Errorf("%w: %s", ErrServiceNotFound, serviceID)
	}
	if rec.State != ServiceStateRunning && rec.State != ServiceStateIdentityUnverified {
		return rec, nil
	}
	return d.executeStop(stopTargetFromRecord(rec, nil))
}

func (d *Daemon) claimStopTarget(serviceID string) (stopTarget, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, reserved := d.starting[serviceID]; reserved {
		return stopTarget{}, false, fmt.Errorf("%w: %s", ErrServiceStarting, serviceID)
	}
	ms, ok := d.services[serviceID]
	if !ok {
		return stopTarget{}, false, nil
	}
	if ms.stopping {
		return stopTarget{}, false, fmt.Errorf("service already stopping: %s", serviceID)
	}
	ms.stopping = true
	return stopTargetFromRecord(ms.rec, ms.reaped), true, nil
}

func (d *Daemon) handleDisconnect(connID uint64, clientID, clientKind string, stopOwned, unexpectedEOF bool) (ClientDisconnectResult, error) {
	targets, owned, leasesChanged := d.collectDisconnectStops(connID, clientID, stopOwned, unexpectedEOF)
	res := ClientDisconnectResult{}
	if !owned {
		return res, nil
	}
	res.StoppedServiceIDs, res.FailedServices = d.stopTargetsParallel(targets)
	if leasesChanged && len(targets) == 0 {
		d.bumpRevision()
	}

	if stopOwned && clientKind == ClientKindStudio {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cancelled, err := d.store.CancelQueuedJobsByOwner(ctx, clientID, nowRFC3339())
		cancel()
		if err != nil {
			return res, err
		}
		res.CancelledJobIDs = cancelled
		if len(cancelled) > 0 {
			d.bumpRevision()
		}
	}
	return res, nil
}

func (d *Daemon) collectDisconnectStops(connID uint64, clientID string, stopOwned, unexpectedEOF bool) ([]stopTarget, bool, bool) {
	var targets []stopTarget
	leasesChanged := false
	// Verify active client ownership, remove active client slot, and evaluate lease/retention stops in ONE critical section.
	d.mu.Lock()
	ownerConnID, exists := d.activeClients[clientID]
	if !exists || ownerConnID != connID {
		d.mu.Unlock()
		return nil, false, false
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
			targets = append(targets, stopTargetFromRecord(ms.rec, ms.reaped))
		}
	}
	d.mu.Unlock()

	sort.Slice(targets, func(i, j int) bool { return targets[i].serviceID < targets[j].serviceID })
	return targets, true, leasesChanged
}

func (d *Daemon) stopTargetsParallel(targets []stopTarget) ([]string, map[string]string) {
	if len(targets) == 0 {
		return nil, nil
	}
	errs := make([]error, len(targets))
	if len(targets) == 1 {
		_, errs[0] = d.executeStop(targets[0])
	} else {
		var wg sync.WaitGroup
		for i, target := range targets {
			wg.Add(1)
			go func(idx int, t stopTarget) {
				defer wg.Done()
				_, errs[idx] = d.executeStop(t)
			}(i, target)
		}
		wg.Wait()
	}
	var stopped []string
	var failed map[string]string
	for i, target := range targets {
		if errs[i] == nil {
			stopped = append(stopped, target.serviceID)
		} else {
			if failed == nil {
				failed = make(map[string]string)
			}
			failed[target.serviceID] = errs[i].Error()
		}
	}
	return stopped, failed
}

func stopTargetFromRecord(rec ServiceRecord, reaped <-chan struct{}) stopTarget {
	family := strings.TrimSpace(rec.Engine)
	if !supervisor.SupportsGracefulUnload(family) {
		family = resolveStartServiceFamily(StartServiceParams{
			Cmd:  rec.Cmd,
			Args: rec.Args,
		})
	}
	return stopTarget{
		serviceID:  rec.ServiceID,
		pid:        rec.PID,
		startTicks: rec.StartTicks,
		reaped:     reaped,
		endpoint:   rec.Endpoint,
		port:       rec.Port,
		family:     family,
	}
}

func (d *Daemon) executeStop(target stopTarget) (ServiceRecord, error) {
	if supervisor.SupportsGracefulUnload(target.family) && !isReaped(target.reaped) {
		endpoint := strings.TrimSpace(target.endpoint)
		if endpoint == "" && target.port > 0 {
			endpoint = fmt.Sprintf("http://127.0.0.1:%d", target.port)
		}
		if endpoint != "" {
			if alive, verifyErr := verifyExactIdentity(d.ops, target.pid, target.startTicks); verifyErr == nil && alive {
				supervisor.UnloadEngine(context.Background(), target.family, endpoint, target.reaped)
			}
		}
	}
	err := VerifyAndStop(d.ops, target.pid, target.startTicks, target.reaped)
	unverified := errors.Is(err, ErrIdentityUnverified)
	if err != nil && !unverified {
		d.clearStoppingFlag(target)
		return ServiceRecord{}, err
	}
	newState := ServiceStateStopped
	if unverified {
		newState = ServiceStateIdentityUnverified
	}
	updatedAt := nowRFC3339()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	updated, storeErr := d.store.UpdateServiceStateIfMatch(ctx, target.serviceID, target.pid, target.startTicks, newState, updatedAt)
	rec, found, getErr := d.store.GetService(ctx, target.serviceID)
	cancel()

	if unverified && storeErr == nil && !updated && found &&
		rec.PID == target.pid && rec.StartTicks == target.startTicks &&
		isTerminalServiceState(rec.State) {
		d.finalizeStopState(target, rec, rec.State, rec.UpdatedAt, false, false)
		return rec, getErr
	}
	allowReinsert := unverified && updated && found && rec.PID == target.pid && rec.StartTicks == target.startTicks
	d.finalizeStopState(target, rec, newState, updatedAt, unverified, allowReinsert)

	if err != nil {
		return rec, err
	}
	if storeErr != nil {
		return rec, storeErr
	}
	return rec, getErr
}

func isTerminalServiceState(state string) bool {
	return state == ServiceStateExited || state == ServiceStateStopped || state == "failed"
}

func (d *Daemon) clearStoppingFlag(target stopTarget) {
	d.mu.Lock()
	if ms, ok := d.services[target.serviceID]; ok && ms.rec.PID == target.pid && ms.rec.StartTicks == target.startTicks {
		ms.stopping = false
	}
	d.mu.Unlock()
}

func (d *Daemon) finalizeStopState(target stopTarget, persisted ServiceRecord, newState, updatedAt string, unverified, allowReinsert bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ms, ok := d.services[target.serviceID]
	sameEntry := ok && ms.rec.PID == target.pid && ms.rec.StartTicks == target.startTicks
	if unverified {
		if sameEntry {
			ms.stopping = false
			ms.rec.State = newState
			ms.rec.UpdatedAt = updatedAt
		} else if !ok && allowReinsert {
			persisted.ServiceID = target.serviceID
			persisted.PID = target.pid
			persisted.StartTicks = target.startTicks
			persisted.State = newState
			persisted.UpdatedAt = updatedAt
			d.services[target.serviceID] = &managedService{
				rec:    persisted,
				leases: make(map[string]struct{}),
			}
		}
	} else if sameEntry {
		delete(d.services, target.serviceID)
	}
	d.bumpRevisionLocked()
}

func (d *Daemon) listServices() ([]ServiceRecord, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	records, err := d.store.ListServices(ctx)
	cancel()
	if err != nil {
		return nil, err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range records {
		if ms, ok := d.services[records[i].ServiceID]; ok {
			records[i].Adopted = ms.rec.Adopted
			records[i].LeaseHolders = sortedLeaseKeys(ms.leases)
		}
	}
	return records, nil
}

func snapshotService(ms *managedService) ServiceRecord {
	rec := ms.rec
	rec.Args = append([]string(nil), ms.rec.Args...)
	if len(ms.rec.Workers) > 0 {
		rec.Workers = append([]proctree.Identity(nil), ms.rec.Workers...)
	}
	if len(ms.rec.ExtraArgs) > 0 {
		rec.ExtraArgs = append([]string(nil), ms.rec.ExtraArgs...)
	}
	rec.LeaseHolders = sortedLeaseKeys(ms.leases)
	return rec
}

func sortedLeaseKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
