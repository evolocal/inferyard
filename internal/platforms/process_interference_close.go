package platforms

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	defaultCloseWaitTimeout  = 2500 * time.Millisecond
	defaultClosePollInterval = 100 * time.Millisecond
)

// ProcessCloseTarget identifies one live OS process by PID and start ticks.
type ProcessCloseTarget struct {
	PID        int   `json:"pid"`
	StartTicks int64 `json:"start_ticks"`
}

// ProcessCloseRequest requests a graceful close of one interference process group.
type ProcessCloseRequest struct {
	Name    string               `json:"name"`
	Targets []ProcessCloseTarget `json:"targets"`
}

// ProcessCloseResult describes the outcome of CloseInterferenceProcesses.
type ProcessCloseResult struct {
	Status           string         `json:"status"` // "closed" | "requested" | "already_exited" | "blocked"
	ClosedPIDs       []int          `json:"closed_pids,omitempty"`
	StillRunningPIDs []int          `json:"still_running_pids,omitempty"`
	SkippedReasons   map[int]string `json:"skipped_reasons,omitempty"`
}

var (
	errGracefulCloseUnavailable = errors.New("graceful_close_unavailable")
	inspectLiveForCloseFunc     = InspectLiveProcess
	startTicksForCloseFunc      = ProcessStartTicks
	parentPIDForCloseFunc       = processParentPIDPlatform
	gracefulClosePIDFunc        = gracefulCloseProcessPlatform
	closeWaitTimeout            = defaultCloseWaitTimeout
	closePollInterval           = defaultClosePollInterval
)

// CloseInterferenceProcesses safely requests graceful exit for verified user-owned,
// non-system, non-ancestor target processes matching their expected start_ticks.
// It never uses SIGKILL and refuses to signal recycled PIDs or protected processes.
func CloseInterferenceProcesses(ctx context.Context, req ProcessCloseRequest) (ProcessCloseResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(req.Targets) == 0 {
		return ProcessCloseResult{Status: "blocked"}, errors.New("no_close_targets")
	}

	ancestors := collectCurrentAncestors()
	seen := make(map[int]bool, len(req.Targets))
	skipped := make(map[int]string)
	alreadyGone := make([]int, 0)
	signaled := make([]ProcessCloseTarget, 0, len(req.Targets))

	for _, tgt := range req.Targets {
		if tgt.PID <= 1 || tgt.StartTicks <= 0 {
			if tgt.PID > 0 {
				skipped[tgt.PID] = "invalid_target"
			}
			continue
		}
		if seen[tgt.PID] {
			continue
		}
		seen[tgt.PID] = true

		if ancestors[tgt.PID] {
			skipped[tgt.PID] = "protected_ancestor"
			continue
		}
		live, err := inspectLiveForCloseFunc(tgt.PID)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				alreadyGone = append(alreadyGone, tgt.PID)
				continue
			}
			if errors.Is(err, os.ErrPermission) {
				skipped[tgt.PID] = "permission_denied"
				continue
			}
			skipped[tgt.PID] = "process_unavailable"
			continue
		}
		if live.StartTicks != tgt.StartTicks {
			skipped[tgt.PID] = "identity_changed"
			continue
		}
		if !live.SameUser {
			skipped[tgt.PID] = "other_user"
			continue
		}
		if isProtectedCloseTarget(tgt.PID, live.Executable, ancestors) {
			skipped[tgt.PID] = "protected_process"
			continue
		}
		// Final identity check immediately prior to signaling.
		curTicks, err := startTicksForCloseFunc(tgt.PID)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				alreadyGone = append(alreadyGone, tgt.PID)
				continue
			}
			skipped[tgt.PID] = "identity_unavailable"
			continue
		}
		if curTicks != tgt.StartTicks {
			skipped[tgt.PID] = "identity_changed"
			continue
		}
		if err := gracefulClosePIDFunc(tgt.PID); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				alreadyGone = append(alreadyGone, tgt.PID)
				continue
			}
			if errors.Is(err, os.ErrPermission) {
				skipped[tgt.PID] = "permission_denied"
				continue
			}
			if errors.Is(err, errGracefulCloseUnavailable) {
				skipped[tgt.PID] = "graceful_close_unavailable"
				continue
			}
			skipped[tgt.PID] = "close_failed"
			continue
		}
		signaled = append(signaled, tgt)
	}

	if len(signaled) == 0 {
		sort.Ints(alreadyGone)
		res := ProcessCloseResult{
			ClosedPIDs:     alreadyGone,
			SkippedReasons: nonEmptySkipped(skipped),
		}
		if len(alreadyGone) > 0 && len(skipped) == 0 {
			res.Status = "already_exited"
			return res, nil
		}
		res.Status = "blocked"
		return res, nil
	}

	closed, stillRunning := waitSignaledTargetsExit(ctx, signaled)
	closed = append(closed, alreadyGone...)
	sort.Ints(closed)
	sort.Ints(stillRunning)

	status := "closed"
	if len(stillRunning) > 0 || len(skipped) > 0 {
		status = "requested"
	}
	return ProcessCloseResult{
		Status:           status,
		ClosedPIDs:       closed,
		StillRunningPIDs: stillRunning,
		SkippedReasons:   nonEmptySkipped(skipped),
	}, nil
}

func waitSignaledTargetsExit(ctx context.Context, targets []ProcessCloseTarget) (closed, stillRunning []int) {
	remaining := make(map[int]int64, len(targets))
	for _, t := range targets {
		remaining[t.PID] = t.StartTicks
	}
	checkAll := func() {
		for pid, wantTicks := range remaining {
			curTicks, err := startTicksForCloseFunc(pid)
			if err != nil || curTicks != wantTicks {
				closed = append(closed, pid)
				delete(remaining, pid)
			}
		}
	}
	checkAll()
	if len(remaining) == 0 {
		return closed, nil
	}

	timeout := closeWaitTimeout
	if timeout <= 0 {
		timeout = defaultCloseWaitTimeout
	}
	interval := closePollInterval
	if interval <= 0 {
		interval = defaultClosePollInterval
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for len(remaining) > 0 {
		select {
		case <-ctx.Done():
			for pid := range remaining {
				stillRunning = append(stillRunning, pid)
			}
			return closed, stillRunning
		case <-deadline.C:
			checkAll()
			for pid := range remaining {
				stillRunning = append(stillRunning, pid)
			}
			return closed, stillRunning
		case <-ticker.C:
			checkAll()
		}
	}
	return closed, nil
}

func collectCurrentAncestors() map[int]bool {
	out := map[int]bool{}
	pid := os.Getpid()
	for range 64 {
		if pid <= 1 || out[pid] {
			break
		}
		out[pid] = true
		ppid, err := parentPIDForCloseFunc(pid)
		if err != nil || ppid <= 1 || ppid == pid {
			break
		}
		pid = ppid
	}
	return out
}

func isProtectedCloseTarget(pid int, executable string, ancestors map[int]bool) bool {
	if pid <= 1 || ancestors[pid] {
		return true
	}
	if isSystemDaemonPathPlatform(executable) {
		return true
	}
	stem := normalizedProcessStem("", executable)
	if interferenceSelfNames[stem] || interferenceCoreOSNames[stem] {
		return true
	}
	if appName := extractMacOSAppName(executable); appName != "" {
		low := strings.ToLower(appName)
		if interferenceSelfNames[low] || interferenceCoreOSNames[low] {
			return true
		}
	}
	for _, pref := range interferenceKernelPrefixes {
		if strings.HasPrefix(stem, pref) {
			return true
		}
	}
	return false
}

func nonEmptySkipped(m map[int]string) map[int]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

func buildClosableGroupTargets(acc *procGroupAcc, ancestors map[int]bool) []map[string]any {
	if acc.allSystemPath || len(acc.members) == 0 {
		return nil
	}
	var closable []rawProcSample
	for _, m := range acc.members {
		if ancestors[m.PID] {
			// If ANY member of this app/group is an ancestor of InferYard, never offer closing the group.
			return nil
		}
		if m.SystemPath || !m.SameUser || m.StartTicks <= 0 || m.PID <= 1 {
			continue
		}
		closable = append(closable, m)
	}
	if len(closable) == 0 {
		return nil
	}
	closablePIDs := make(map[int]bool, len(closable))
	for _, m := range closable {
		closablePIDs[m.PID] = true
	}
	roots := make([]rawProcSample, 0, len(closable))
	for _, m := range closable {
		if !closablePIDs[m.PPID] {
			roots = append(roots, m)
		}
	}
	if len(roots) == 0 {
		roots = closable
	}
	if !acc.bundleOwned && (len(roots) != 1 || roots[0].PID != acc.rootPID) {
		return nil
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].PID < roots[j].PID })
	out := make([]map[string]any, 0, len(roots))
	for _, r := range roots {
		out = append(out, map[string]any{
			"pid":         r.PID,
			"start_ticks": r.StartTicks,
		})
	}
	return out
}
