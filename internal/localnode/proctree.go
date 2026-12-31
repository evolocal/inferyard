package localnode

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"inferyard/internal/supervisor/proctree"
)

func checkIdentity(ops ProcessOps, pid, want int64, mismatchIsGone bool) (bool, error) {
	if pid <= 0 || want <= 0 {
		return false, fmt.Errorf("%w: invalid identity (%d, %d)", ErrIdentityUnverified, pid, want)
	}
	ticks, err := ops.readTicks(pid)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) || (mismatchIsGone && err == nil && ticks != want) {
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

func (d *Daemon) probeState(pid, startTicks int64) string {
	if alive, err := checkIdentity(d.ops, pid, startTicks, false); err != nil {
		return ServiceStateIdentityUnverified
	} else if alive {
		return ServiceStateRunning
	}
	return ServiceStateExited
}

func (d *Daemon) adoptPersistedServices() ([]ServiceRecord, error) {
	ctx, cancel := dbCtx()
	defer cancel()
	records, err := d.store.ListServices(ctx)
	if err != nil {
		d.logger().Error("localnode_adopt_list_failed", "error", err)
		return nil, err
	}
	now := nowRFC3339()
	var pendingReadiness []ServiceRecord
	for _, rec := range records {
		if rec.State == ServiceStateRunning || rec.State == ServiceStateStarting || rec.State == ServiceStateIdentityUnverified {
			next := d.probeState(rec.PID, rec.StartTicks)
			if next == ServiceStateRunning && rec.State == ServiceStateStarting {
				next = ServiceStateStarting
			}
			if next != rec.State {
				var uErr error
				if next == ServiceStateExited {
					_, uErr = d.store.UpdateServiceExitIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, next, nil, "", now)
				} else {
					_, uErr = d.store.UpdateServiceStateIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, next, now)
				}
				if uErr != nil {
					d.logger().Warn("localnode_adopt_state_update_failed",
						"service_id", rec.ServiceID,
						"pid", rec.PID,
						"next_state", next,
						"error", uErr,
					)
				}
				rec.State, rec.UpdatedAt = next, now
				if next == ServiceStateExited {
					rec.ExitCode, rec.ExitReason, rec.ExitAcked = nil, "", false
				}
			}
			if rec.State != ServiceStateExited {
				rec.Adopted = true
				d.services[rec.ServiceID] = &managedService{rec: rec, leases: map[string]struct{}{}}
				if rec.State == ServiceStateRunning || rec.State == ServiceStateStarting {
					d.refreshServiceWorkers(rec)
				}
				if rec.State == ServiceStateStarting {
					pendingReadiness = append(pendingReadiness, rec)
				}
			} else if len(rec.Workers) > 0 {
				_ = d.sweepServiceWorkers(rec.ServiceID, rec.PID, rec.StartTicks, rec.Workers)
				_, _ = d.store.UpdateServiceWorkersIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, nil, now)
			}
		}
	}
	return pendingReadiness, nil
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
				if !d.closing && !ms.stopping && (ms.rec.State == ServiceStateRunning || ms.rec.State == ServiceStateStarting) {
					cp := ms.rec
					cp.Workers = slices.Clone(ms.rec.Workers)
					list = append(list, cp)
				}
			}
			d.mu.Unlock()
			for _, c := range list {
				if c.Adopted {
					if ns := d.probeState(c.PID, c.StartTicks); ns != ServiceStateRunning {
						if ns == ServiceStateExited {
							_ = d.sweepServiceWorkers(c.ServiceID, c.PID, c.StartTicks, c.Workers)
						}
						d.recordExit(c.ServiceID, c.PID, c.StartTicks, ns, true)
						continue
					}
				}
				d.refreshServiceWorkers(c)
			}
		}
	}
}

func (p ProcessOps) discoverWorkers(root proctree.Identity, pgid int64, prev []proctree.Identity, allowExitedRoot bool) ([]proctree.Identity, error) {
	if p.DiscoverWorkers != nil {
		return p.DiscoverWorkers(root, pgid, prev, allowExitedRoot)
	}
	if p.ReadTicks != nil {
		var live []proctree.Identity
		for _, w := range mergeWorkerLists(prev) {
			if w.PID == root.PID {
				continue
			}
			if alive, err := checkIdentity(p, w.PID, w.StartTicks, true); err == nil && alive {
				live = append(live, w)
			}
		}
		return live, nil
	}
	return proctree.FreshOps().DiscoverWorkers(root, pgid, prev, allowExitedRoot)
}

func mergeWorkerLists(lists ...[]proctree.Identity) []proctree.Identity {
	seen := map[int64]int64{}
	for _, list := range lists {
		for _, w := range list {
			if w.PID <= 0 || w.StartTicks <= 0 {
				continue
			}
			if _, exists := seen[w.PID]; !exists {
				seen[w.PID] = w.StartTicks
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]proctree.Identity, 0, len(seen))
	for pid, ticks := range seen {
		out = append(out, proctree.Identity{PID: pid, StartTicks: ticks})
	}
	slices.SortFunc(out, func(a, b proctree.Identity) int {
		return cmp.Or(cmp.Compare(a.PID, b.PID), cmp.Compare(a.StartTicks, b.StartTicks))
	})
	return out
}

func sameWorkerSet(a, b []proctree.Identity) bool {
	return slices.Equal(mergeWorkerLists(a), mergeWorkerLists(b))
}

func VerifyAndStop(ops ProcessOps, pid, want int64, reaped <-chan struct{}) error {
	if alive, err := checkIdentity(ops, pid, want, false); err != nil || !alive {
		return err
	}
	sigFn := proctree.SignalPID
	if ops.Signal != nil {
		sigFn = ops.Signal
	}
	waitExit := func(wait time.Duration) (bool, error) {
		for deadline := time.Now().Add(wait); ; {
			if isReaped(reaped) {
				return true, nil
			}
			if a, err := checkIdentity(ops, pid, want, true); err != nil || !a {
				return true, err
			}
			rem := time.Until(deadline)
			if rem <= 0 {
				return false, nil
			}
			t := time.NewTimer(min(10*time.Millisecond, rem))
			select {
			case <-reaped:
				t.Stop()
			case <-t.C:
			}
		}
	}
	for _, step := range []struct {
		sig  os.Signal
		wait time.Duration
	}{{syscall.SIGTERM, cmp.Or(ops.GracefulWait, 1500*time.Millisecond)}, {os.Kill, time.Second}} {
		if err := sigFn(pid, step.sig); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
			if isReaped(reaped) {
				return nil
			}
			if a, idErr := checkIdentity(ops, pid, want, true); idErr == nil && !a {
				return nil
			}
			if errors.Is(err, os.ErrPermission) {
				if gone, idErr := waitExit(step.wait); idErr != nil {
					return idErr
				} else if gone {
					return nil
				}
			}
			return fmt.Errorf("signal %v pid=%d: %w", step.sig, pid, err)
		}
		if gone, idErr := waitExit(step.wait); idErr != nil {
			return idErr
		} else if gone {
			return nil
		}
	}
	return fmt.Errorf("process pid=%d did not exit after SIGKILL", pid)
}

func VerifyAndStopTree(ops ProcessOps, root proctree.Identity, prevWorkers []proctree.Identity, reaped <-chan struct{}) error {
	pgid := root.PID
	if selfPGID, err := proctree.ReadGroup(int64(os.Getpid())); err == nil && selfPGID == root.PID {
		pgid = 0
	}
	before, _ := ops.discoverWorkers(root, pgid, prevWorkers, false)
	if err := VerifyAndStop(ops, root.PID, root.StartTicks, reaped); err != nil {
		return err
	}
	known := mergeWorkerLists(prevWorkers, before)
	after, _ := ops.discoverWorkers(root, pgid, known, true)
	return stopVerifiedWorkers(ops, root.PID, mergeWorkerLists(known, after))
}

func stopVerifiedWorkers(ops ProcessOps, rootPID int64, workers []proctree.Identity) error {
	var firstErr, unverifiedErr error
	for _, w := range workers {
		if w.PID <= 0 || w.PID == rootPID || w.StartTicks <= 0 {
			continue
		}
		if err := VerifyAndStop(ops, w.PID, w.StartTicks, nil); err != nil {
			if errors.Is(err, ErrIdentityUnverified) && unverifiedErr == nil {
				unverifiedErr = err
			} else if firstErr == nil {
				firstErr = err
			}
		}
	}
	return cmp.Or(unverifiedErr, firstErr)
}

func (d *Daemon) sweepServiceWorkers(id string, pid, ticks int64, prevWorkers []proctree.Identity) error {
	root := proctree.Identity{PID: pid, StartTicks: ticks}
	after, _ := d.ops.discoverWorkers(root, pid, prevWorkers, true)
	workers := mergeWorkerLists(prevWorkers, after)
	if len(workers) == 0 {
		return nil
	}
	err := stopVerifiedWorkers(d.ops, pid, workers)
	if err != nil {
		d.logger().Warn("localnode_worker_sweep_failed", "service_id", id, "pid", pid, "workers", len(workers), "error", err)
	}
	return err
}

func (d *Daemon) refreshServiceWorkers(rec ServiceRecord) {
	if rec.PID <= 0 || rec.StartTicks <= 0 || d.isClosing() {
		return
	}
	root := proctree.Identity{PID: rec.PID, StartTicks: rec.StartTicks}
	discovered, err := d.ops.discoverWorkers(root, rec.PID, rec.Workers, false)
	if err != nil {
		return
	}
	var filtered []proctree.Identity
	for _, w := range mergeWorkerLists(discovered) {
		if w.PID != rec.PID {
			filtered = append(filtered, w)
		}
	}
	if sameWorkerSet(rec.Workers, filtered) {
		return
	}
	d.mu.Lock()
	ms := d.services[rec.ServiceID]
	if d.closing || ms == nil || ms.stopping || ms.rec.PID != rec.PID || ms.rec.StartTicks != rec.StartTicks || (ms.rec.State != ServiceStateRunning && ms.rec.State != ServiceStateStarting) {
		d.mu.Unlock()
		return
	}
	ms.rec.Workers = slices.Clone(filtered)
	d.revision++
	d.dbUpdateWG.Add(1)
	d.mu.Unlock()
	ctx, cancel := dbCtx()
	_, uErr := d.store.UpdateServiceWorkersIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, filtered, nowRFC3339())
	cancel()
	d.dbUpdateWG.Done()
	if uErr != nil {
		d.logger().Warn("localnode_worker_persist_failed", "service_id", rec.ServiceID, "pid", rec.PID, "error", uErr)
	}
}

func openServiceLogFile(rawPath string) (*os.File, error) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return nil, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, fmt.Errorf("mkdir service log dir: %w", err)
	}
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refuse symlink service log file: %s", p)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open service log file: %w", err)
	}
	if runtime.GOOS != "windows" {
		_ = f.Chmod(0o600)
	}
	return f, nil
}
