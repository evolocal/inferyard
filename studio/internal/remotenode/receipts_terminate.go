package remotenode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"

	"inferyard/studio/internal/core/proctree"
)

func (s *ReceiptStore) verifiedProcessGroup(pid int64) int64 {
	readGroup := s.ops.ReadGroup
	if readGroup == nil {
		readGroup = proctree.ReadGroup
	}
	if pgid, err := readGroup(pid); err == nil && pgid == pid {
		return pgid
	}
	return 0
}

func (s *ReceiptStore) terminateVerifiedProcess(ctx context.Context, pid, ticks int64, timeout time.Duration) error {
	return s.terminateVerifiedProcessWithExit(ctx, pid, ticks, timeout, nil)
}

func (s *ReceiptStore) terminateVerifiedProcessWithExit(
	ctx context.Context, pid, ticks int64, timeout time.Duration, exited <-chan struct{},
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if isClosedChan(exited) || !s.isLiveIdentity(pid, ticks) {
		return nil
	}
	root := proctree.Identity{PID: pid, StartTicks: ticks}
	pgid := s.verifiedProcessGroup(pid)
	beforeWorkers, _ := s.ops.DiscoverWorkers(root, pgid, nil, false)
	forced, err := s.terminateRootProcess(ctx, pid, ticks, timeout, exited)
	if err != nil {
		return err
	}
	s.terminateVerifiedDescendants(ctx, root, pgid, beforeWorkers, forced)
	return nil
}

func (s *ReceiptStore) terminateRootProcess(
	ctx context.Context, pid, ticks int64, timeout time.Duration, exited <-chan struct{},
) (bool, error) {
	if err := s.signalPID(pid, syscall.SIGTERM); err != nil {
		if isClosedChan(exited) || !s.isLiveIdentity(pid, ticks) {
			return false, nil
		}
		return false, fmt.Errorf("signal service pid %d: %w", pid, err)
	}
	if s.waitUntilExited(ctx, pid, ticks, timeout, exited) {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if isClosedChan(exited) || !s.isLiveIdentity(pid, ticks) {
		return false, nil
	}
	if err := s.signalPID(pid, os.Kill); err != nil && !isClosedChan(exited) && s.isLiveIdentity(pid, ticks) {
		return true, fmt.Errorf("kill service pid %d: %w", pid, err)
	}
	if !s.waitUntilExited(ctx, pid, ticks, forceKillWaitTimeout, exited) {
		return true, errors.New("service_stop_timeout")
	}
	return true, nil
}

func (s *ReceiptStore) collectLiveDescendants(
	root proctree.Identity, pgid int64, snapshot []proctree.Identity,
) []proctree.Identity {
	afterWorkers, _ := s.ops.DiscoverWorkers(root, pgid, snapshot, true)
	seen := make(map[int64]proctree.Identity, len(snapshot)+len(afterWorkers))
	for _, w := range snapshot {
		if w.PID != root.PID && w.PID > 0 && w.StartTicks > 0 {
			seen[w.PID] = w
		}
	}
	for _, w := range afterWorkers {
		if w.PID != root.PID && w.PID > 0 && w.StartTicks > 0 {
			seen[w.PID] = w
		}
	}
	survivors := make([]proctree.Identity, 0, len(seen))
	for _, w := range seen {
		if s.isLiveIdentity(w.PID, w.StartTicks) {
			survivors = append(survivors, w)
		}
	}
	return survivors
}

func (s *ReceiptStore) terminateVerifiedDescendants(
	ctx context.Context, root proctree.Identity, pgid int64, snapshot []proctree.Identity, forced bool,
) {
	survivors := s.collectLiveDescendants(root, pgid, snapshot)
	if len(survivors) == 0 {
		return
	}
	sig := os.Signal(syscall.SIGTERM)
	waitLimit := time.Second
	if forced {
		sig = os.Kill
		waitLimit = forceKillWaitTimeout
	}
	for _, w := range survivors {
		_ = s.signalPID(w.PID, sig)
	}
	stubborn := s.waitDescendantsUntil(ctx, survivors, waitLimit)
	if len(stubborn) == 0 {
		return
	}
	escalated := make([]proctree.Identity, 0, len(stubborn))
	for _, w := range stubborn {
		if s.isLiveIdentity(w.PID, w.StartTicks) {
			_ = s.signalPID(w.PID, os.Kill)
			escalated = append(escalated, w)
		}
	}
	if len(escalated) > 0 {
		_ = s.waitDescendantsUntil(ctx, escalated, time.Second)
	}
}

func (s *ReceiptStore) waitDescendantsUntil(
	ctx context.Context, workers []proctree.Identity, limit time.Duration,
) []proctree.Identity {
	if len(workers) == 0 {
		return nil
	}
	deadline := time.Now().Add(limit)
	alive := make([]bool, len(workers))
	var wg sync.WaitGroup
	for i, w := range workers {
		wg.Add(1)
		go func(idx int, worker proctree.Identity) {
			defer wg.Done()
			rem := time.Until(deadline)
			if !s.waitUntilExited(ctx, worker.PID, worker.StartTicks, rem, nil) &&
				s.isLiveIdentity(worker.PID, worker.StartTicks) {
				alive[idx] = true
			}
		}(i, w)
	}
	wg.Wait()
	var stubborn []proctree.Identity
	for i, stillAlive := range alive {
		if stillAlive {
			stubborn = append(stubborn, workers[i])
		}
	}
	return stubborn
}

func (s *ReceiptStore) waitUntilExited(
	ctx context.Context, pid, ticks int64, limit time.Duration, exited <-chan struct{},
) bool {
	if isClosedChan(exited) || !s.isLiveIdentity(pid, ticks) {
		return true
	}
	if limit <= 0 {
		return false
	}
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	ticker := time.NewTicker(stopPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-exited:
			return true
		case <-ctx.Done():
			return isClosedChan(exited)
		case <-deadline.C:
			return isClosedChan(exited) || !s.isLiveIdentity(pid, ticks)
		case <-ticker.C:
			if !s.isLiveIdentity(pid, ticks) {
				return true
			}
		}
	}
}

func isClosedChan(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
