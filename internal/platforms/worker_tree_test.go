package platforms

import (
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"inferyard/internal/evidence"
)

type workerTreeResult struct {
	rows []map[string]any
	err  error
}

type scriptedWorkerTree struct {
	results []workerTreeResult
	calls   int
}

func (s *scriptedWorkerTree) observe(_ int) ([]map[string]any, error) {
	idx := min(s.calls, len(s.results)-1)
	s.calls++
	return s.results[idx].rows, s.results[idx].err
}

func sampleWorkerRows(pids ...int) []map[string]any {
	rows := make([]map[string]any, 0, len(pids))
	for _, pid := range pids {
		rows = append(rows, map[string]any{
			"pid": pid, "parent_pid": 100, "start_ticks": int64(pid * 10),
			"executable_sha256": "exe", "argv_sha256": "argv", "cwd_sha256": "cwd",
		})
	}
	return rows
}

func recordWaits() (func(time.Duration), *[]time.Duration) {
	waits := &[]time.Duration{}
	return func(d time.Duration) { *waits = append(*waits, d) }, waits
}

func stableAliveTicks(int) (int64, error) { return 1, nil }

func TestObserveWorkerTreeRejectsTransientWorkerAcrossSettleWindow(t *testing.T) {
	stable := sampleWorkerRows(201, 202)
	withTransientClone := sampleWorkerRows(201, 202, 9001)
	script := &scriptedWorkerTree{results: []workerTreeResult{
		{rows: withTransientClone}, {rows: stable}, {rows: stable}, {rows: stable},
	}}
	wait, waits := recordWaits()

	rows, err := observeWorkerTreeWith(100, script.observe, wait, stableAliveTicks)
	if err != nil {
		t.Fatalf("observeWorkerTreeWith: %v", err)
	}
	if !evidence.ValuesEqual(rows, stable) {
		t.Fatalf("rows = %#v, want stable tree %#v", rows, stable)
	}
	if script.calls != 4 {
		t.Fatalf("observe calls = %d, want 4 (two scans per attempt, retried once)", script.calls)
	}
	wantWaits := []time.Duration{workerTreeSettleWindow, workerTreeRetrySleep, workerTreeSettleWindow}
	if !slices.Equal(*waits, wantWaits) {
		t.Fatalf("waits = %v, want %v", *waits, wantWaits)
	}
}

func TestObserveWorkerTreeRetriesTransientPermissionError(t *testing.T) {
	stable := sampleWorkerRows(201, 202)
	for _, tc := range []struct {
		name      string
		results   []workerTreeResult
		wantCalls int
		wantWaits []time.Duration
	}{
		{
			name:      "first scan",
			results:   []workerTreeResult{{err: os.ErrPermission}, {rows: stable}, {rows: stable}},
			wantCalls: 3,
			wantWaits: []time.Duration{workerTreeRetrySleep, workerTreeSettleWindow},
		},
		{
			name:      "settle scan",
			results:   []workerTreeResult{{rows: stable}, {err: os.ErrPermission}, {rows: stable}, {rows: stable}},
			wantCalls: 4,
			wantWaits: []time.Duration{workerTreeSettleWindow, workerTreeRetrySleep, workerTreeSettleWindow},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := &scriptedWorkerTree{results: tc.results}
			wait, waits := recordWaits()
			rows, err := observeWorkerTreeWith(100, script.observe, wait, stableAliveTicks)
			if err != nil {
				t.Fatalf("observeWorkerTreeWith: %v", err)
			}
			if !evidence.ValuesEqual(rows, stable) || script.calls != tc.wantCalls || !slices.Equal(*waits, tc.wantWaits) {
				t.Fatalf("rows=%#v calls=%d waits=%v, want stable rows, %d calls, waits %v", rows, script.calls, *waits, tc.wantCalls, tc.wantWaits)
			}
		})
	}
}

func TestObserveWorkerTreeFailsClosedOnPersistentPermissionError(t *testing.T) {
	script := &scriptedWorkerTree{results: []workerTreeResult{{err: os.ErrPermission}}}
	wait, waits := recordWaits()
	rows, err := observeWorkerTreeWith(100, script.observe, wait, stableAliveTicks)
	if rows != nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("got rows=%#v err=%v, want nil rows and permission error", rows, err)
	}
	if script.calls != workerTreeRetryAttempts {
		t.Fatalf("observe calls = %d, want %d", script.calls, workerTreeRetryAttempts)
	}
	wantWaits := []time.Duration{workerTreeRetrySleep, workerTreeRetrySleep}
	if !slices.Equal(*waits, wantWaits) {
		t.Fatalf("waits = %v, want %v", *waits, wantWaits)
	}
}

func TestObserveWorkerTreeRejectsUnstableTreeAfterRetries(t *testing.T) {
	a, b := sampleWorkerRows(201), sampleWorkerRows(202)
	script := &scriptedWorkerTree{results: []workerTreeResult{
		{rows: a}, {rows: b}, {rows: a}, {rows: b}, {rows: a}, {rows: b},
	}}
	wait, waits := recordWaits()
	rows, err := observeWorkerTreeWith(100, script.observe, wait, stableAliveTicks)
	if rows != nil {
		t.Fatalf("rows = %#v, want nil", rows)
	}
	var pe *evidence.PreflightError
	if !errors.As(err, &pe) || pe.Code != "local_engine_worker_tree_changed" {
		t.Fatalf("err = %v, want local_engine_worker_tree_changed", err)
	}
	if script.calls != workerTreeRetryAttempts*2 {
		t.Fatalf("observe calls = %d, want %d", script.calls, workerTreeRetryAttempts*2)
	}
	wantWaits := []time.Duration{
		workerTreeSettleWindow, workerTreeRetrySleep,
		workerTreeSettleWindow, workerTreeRetrySleep,
		workerTreeSettleWindow,
	}
	if !slices.Equal(*waits, wantWaits) {
		t.Fatalf("waits = %v, want %v", *waits, wantWaits)
	}
}

func TestObserveWorkerTreeStopsRetryingWhenRootDisappears(t *testing.T) {
	script := &scriptedWorkerTree{results: []workerTreeResult{{err: os.ErrNotExist}}}
	wait, waits := recordWaits()
	rows, err := observeWorkerTreeWith(100, script.observe, wait, func(int) (int64, error) { return 0, os.ErrNotExist })
	if rows != nil || !errors.Is(err, os.ErrNotExist) || script.calls != 1 || len(*waits) != 0 {
		t.Fatalf("rows=%#v err=%v calls=%d waits=%v", rows, err, script.calls, *waits)
	}
}

func TestObserveWorkerTreeDoesNotRetryNonTransientErrors(t *testing.T) {
	script := &scriptedWorkerTree{results: []workerTreeResult{{err: preflightErr("local_engine_service_user_mismatch")}}}
	wait, waits := recordWaits()
	_, err := observeWorkerTreeWith(100, script.observe, wait, stableAliveTicks)
	var pe *evidence.PreflightError
	if !errors.As(err, &pe) || pe.Code != "local_engine_service_user_mismatch" || script.calls != 1 || len(*waits) != 0 {
		t.Fatalf("err=%v calls=%d waits=%v", err, script.calls, *waits)
	}
}

func TestObserveWorkerTreeAcceptsStableTree(t *testing.T) {
	stable := sampleWorkerRows(201, 202)
	script := &scriptedWorkerTree{results: []workerTreeResult{{rows: stable}}}
	wait, waits := recordWaits()
	rows, err := observeWorkerTreeWith(100, script.observe, wait, stableAliveTicks)
	if err != nil || !evidence.ValuesEqual(rows, stable) || script.calls != 2 || !slices.Equal(*waits, []time.Duration{workerTreeSettleWindow}) {
		t.Fatalf("rows=%#v err=%v calls=%d waits=%v", rows, err, script.calls, *waits)
	}
}

func TestObserveWorkerTreeRejectsInvalidRootPID(t *testing.T) {
	script := &scriptedWorkerTree{results: []workerTreeResult{{rows: sampleWorkerRows(201)}}}
	wait, waits := recordWaits()
	rows, err := observeWorkerTreeWith(0, script.observe, wait, stableAliveTicks)
	if rows != nil || !errors.Is(err, os.ErrNotExist) || script.calls != 0 || len(*waits) != 0 {
		t.Fatalf("rows=%#v err=%v calls=%d waits=%v", rows, err, script.calls, *waits)
	}
}
