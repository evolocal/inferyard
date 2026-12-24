package platforms

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"inferyard/internal/evidence"
)

const (
	maxWorkerTreeNodes, workerTreeRetryAttempts = 10000, 3
	workerTreeRetrySleep                        = 50 * time.Millisecond
	workerTreeSettleWindow                      = 50 * time.Millisecond
)

type observedWorkerState struct {
	parent   int
	snap     LiveProcessSnapshot
	children map[int]struct{}
}

var workerTreeRetryCodes = stringSet("local_engine_worker_tree_changed", "service_process_unavailable", "service_identity_unreadable", "service_process_identity_changed")

// ObserveWorkerTree observes the persistent descendant tree of rootPID.
//
// A service may spawn short-lived children at any time (for example a telemetry
// helper built with fork+exec, which briefly looks like a clone of the root
// process before it execs) and inspecting a child that is exiting can fail with
// a transient permission error. Such children are never part of a bound service,
// so only a tree that is identical across workerTreeSettleWindow is accepted.
func ObserveWorkerTree(rootPID int) ([]map[string]any, error) {
	return observeWorkerTreeWith(rootPID, observeWorkerTreeOnce, time.Sleep, ProcessStartTicks)
}

func observeWorkerTreeWith(
	rootPID int,
	observe func(int) ([]map[string]any, error),
	wait func(time.Duration),
	rootAlive func(int) (int64, error),
) ([]map[string]any, error) {
	if rootPID <= 0 {
		return nil, os.ErrNotExist
	}
	for attempt := 0; ; attempt++ {
		rows, err := observeStableWorkerTree(rootPID, observe, wait)
		if err == nil || attempt+1 >= workerTreeRetryAttempts || !workerTreeErrRetryable(err) {
			return rows, err
		}
		if _, aliveErr := rootAlive(rootPID); aliveErr != nil {
			return nil, err
		}
		wait(workerTreeRetrySleep)
	}
}

func observeStableWorkerTree(
	rootPID int,
	observe func(int) ([]map[string]any, error),
	wait func(time.Duration),
) ([]map[string]any, error) {
	rows, err := observe(rootPID)
	if err != nil {
		return nil, err
	}
	wait(workerTreeSettleWindow)
	again, err := observe(rootPID)
	if err != nil {
		return nil, err
	}
	if !workerRowsEqual(rows, again) {
		return nil, preflightErr("local_engine_worker_tree_changed")
	}
	return again, nil
}

func workerTreeErrRetryable(err error) bool {
	var pe *evidence.PreflightError
	if errors.As(err, &pe) {
		return workerTreeRetryCodes[pe.Code]
	}
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission)
}

func workerRowsEqual(a, b []map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !evidence.ValuesEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func readWorkerNode(pid int, treeSnap *procTreeSnapshot) (observedWorkerState, error) {
	snap, err := InspectLiveProcess(pid)
	if err != nil {
		return observedWorkerState{}, err
	}
	ppid, pErr := treeSnap.parentPID(pid)
	kids, kErr := treeSnap.directChildren(pid)
	if cmp.Or(pErr, kErr) != nil {
		return observedWorkerState{}, preflightErr("local_engine_worker_tree_changed")
	}
	return observedWorkerState{ppid, snap, kids}, nil
}

func observeWorkerTreeOnce(rootPID int) ([]map[string]any, error) {
	changedErr, err := preflightErr("local_engine_worker_tree_changed"), error(nil)
	rootTicks := tryGet(&err, func() (int64, error) { return ProcessStartTicks(rootPID) })
	treeSnap := tryGet(&err, snapshotProcTreePlatform)
	first := tryGet(&err, func() (map[int]struct{}, error) { return treeSnap.directChildren(rootPID) })
	if err != nil {
		return nil, err
	}
	pending := make([][2]int, 0, len(first))
	for child := range first {
		pending = append(pending, [2]int{child, rootPID})
	}
	states, ignored, rows := map[int]observedWorkerState{}, map[int]struct{}{}, []map[string]any{}
	for len(pending) > 0 {
		child, parent := pending[len(pending)-1][0], pending[len(pending)-1][1]
		pending = pending[:len(pending)-1]
		_, dup := states[child]
		_, skip := ignored[child]
		if child == rootPID || dup || skip || len(states) >= maxWorkerTreeNodes {
			return nil, changedErr
		}
		if node, err := readWorkerNode(child, treeSnap); err != nil {
			return nil, err
		} else if !node.snap.SameUser {
			return nil, preflightErr("local_engine_service_user_mismatch")
		} else if node.parent != parent {
			return nil, changedErr
		} else if isEphemeralTelemetryProbePlatform(parent, rootPID, node.snap, node.children) {
			ignored[child] = struct{}{}
		} else if exeSHA, err := HashFileCached(context.Background(), node.snap.Executable); err != nil {
			return nil, err
		} else {
			states[child] = node
			for grand := range node.children {
				pending = append(pending, [2]int{grand, child})
			}
			rows = append(rows, map[string]any{"pid": child, "parent_pid": parent, "start_ticks": node.snap.StartTicks, "executable_sha256": exeSHA, "argv_sha256": sha256Hex([]byte(strings.Join(node.snap.Argv, "\x00") + "\x00")), "cwd_sha256": sha256Hex([]byte(node.snap.CWD))})
		}
	}
	afterTicks, tErr := ProcessStartTicks(rootPID)
	verifySnap, vErr := snapshotProcTreePlatform()
	curKids, cErr := verifySnap.directChildren(rootPID)
	if cmp.Or(tErr, vErr, cErr) != nil || afterTicks != rootTicks {
		return nil, changedErr
	}
	for extra := range curKids {
		if _, existed := first[extra]; !existed {
			if node, nErr := readWorkerNode(extra, verifySnap); nErr == nil && isEphemeralTelemetryProbePlatform(node.parent, rootPID, node.snap, node.children) {
				ignored[extra] = struct{}{}
			}
		}
	}
	if !intSetEqualIgnoring(curKids, first, ignored) {
		return nil, changedErr
	}
	for child, st := range states {
		if cur, err := readWorkerNode(child, verifySnap); err != nil || cur.parent != st.parent ||
			cur.snap.PID != st.snap.PID || cur.snap.StartTicks != st.snap.StartTicks || cur.snap.Executable != st.snap.Executable ||
			cur.snap.CWD != st.snap.CWD || cur.snap.SameUser != st.snap.SameUser || !slices.Equal(cur.snap.Argv, st.snap.Argv) ||
			!intSetEqualIgnoring(cur.children, st.children, nil) {
			return nil, changedErr
		}
	}
	slices.SortFunc(rows, func(a, b map[string]any) int { return cmp.Compare(a["pid"].(int), b["pid"].(int)) })
	return rows, nil
}

func intSetEqualIgnoring(a, b, ignore map[int]struct{}) bool {
	for _, pair := range [2][2]map[int]struct{}{{a, b}, {b, a}} {
		for k := range pair[0] {
			_, skip := ignore[k]
			if _, ok := pair[1][k]; !skip && !ok {
				return false
			}
		}
	}
	return true
}
