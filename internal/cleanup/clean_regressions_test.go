package cleanup

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/hostlock"
	"inferyard/internal/store"
)

func TestCleanWorkspaceHoldsLockAndRefusesDirtyState(t *testing.T) {
	root := t.TempDir()
	ws, lockPath := filepath.Join(root, "ws"), filepath.Join(root, hostlock.LockFileName)
	statePath := filepath.Join(root, hostlock.StateFileName)
	initFixtureWorkspace(t, ws)

	// Dry-run does not create missing lock/state files.
	if _, err := Run(Options{Workspace: ws, DryRun: true, HostLockPath: lockPath, ProcessStartTicks: mockTicksFn(nil)}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{lockPath, statePath} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("dry-run must not create %s", p)
		}
	}

	// Real run holds exclusive hostlock during execution and releases afterward.
	var sawLocked bool
	ticks := func(pid int) (int64, error) {
		if held, err := hostlock.ProbeLock(lockPath); err == nil && held {
			sawLocked = true
		}
		return 0, os.ErrNotExist
	}
	if _, err := Run(Options{Workspace: ws, HostLockPath: lockPath, ProcessStartTicks: ticks}); err != nil {
		t.Fatal(err)
	}
	if !sawLocked {
		t.Fatal("expected hostlock held during cleanWorkspace")
	}
	if held, err := hostlock.ProbeLock(lockPath); err != nil || held {
		t.Fatalf("hostlock not released: held=%v err=%v", held, err)
	}

	// Dirty state blocks both dry-run and real run.
	wsDirty := filepath.Join(root, "ws-dirty")
	initFixtureWorkspace(t, wsDirty)
	lk, err := hostlock.Acquire(lockPath, statePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lk.MarkDirty("dirty-run", "http://127.0.0.1:8080", 99, 100, "req-1", "run"); err != nil {
		_ = lk.Release()
		t.Fatal(err)
	}
	_ = lk.Release()
	for _, dryRun := range []bool{true, false} {
		if _, err := Run(Options{Workspace: wsDirty, DryRun: dryRun, HostLockPath: lockPath}); err == nil {
			t.Fatalf("dryRun=%v expected host_state_dirty", dryRun)
		} else if be, ok := IsBlocked(err); !ok || be.Code != "host_state_dirty" {
			t.Fatalf("dryRun=%v got %v", dryRun, err)
		}
	}
	assertExists(t, wsDirty, []string{"candidates/c1/prep.json"}, true)
}

func TestCleanSymlinkTrailingSlashAncestorTOCTOUAndPartialResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink checks require Unix")
	}
	root := t.TempDir()
	realWS := filepath.Join(root, "real-ws")
	initFixtureWorkspace(t, realWS)
	symWS := filepath.Join(root, "sym-ws")
	_ = os.Symlink(realWS, symWS)
	if _, err := Run(Options{Workspace: symWS + string(filepath.Separator), HostLockPath: filepath.Join(root, hostlock.LockFileName)}); err == nil {
		t.Fatal("expected symlink_refused")
	} else if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
		t.Fatalf("got %v", err)
	}

	// Ancestor swapped to symlink between plan and delete preserves partial accounting & leaves outside untouched.
	ws := filepath.Join(root, "ws-partial")
	first := filepath.Join(ws, "a-first.txt")
	writeCleanupFixture(t, first, []byte("1234567"))
	outside := filepath.Join(root, "outside")
	victim := filepath.Join(outside, "victim.txt")
	writeCleanupFixture(t, victim, []byte("keep-me"))
	_ = os.Symlink(outside, filepath.Join(ws, "b-sym"))
	res, err := finalizePlannedResult(ModeWorkspace, ws, ScopeIntermediates, false, []plannedTarget{
		{path: first, bytes: 7},
		{path: filepath.Join(ws, "b-sym", "victim.txt"), bytes: 7},
	})
	if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
		t.Fatalf("expected symlink_refused, got %v", err)
	}
	if res.TargetCount != 2 || res.RemovedCount != 1 || res.ReclaimedBytes != 7 {
		t.Fatalf("expected partial accounting preserved, got %+v", res)
	}
	assertExists(t, outside, []string{"victim.txt"}, true)
}

func TestActiveWorkspaceOwnersFailClosedAndReadOnlySQLite(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	lockPath := filepath.Join(root, hostlock.LockFileName)

	// Non-bare log paths inside logs/ are protected.
	ws := filepath.Join(root, "ws")
	writeCleanupFixture(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
	canonWS, _ := canonicalExistingDir(ws)
	for _, name := range []string{"engine-rel.log", "engine-dot.log", "engine-abs.log", "engine-dead.log"} {
		writeCleanupFixture(t, filepath.Join(canonWS, "logs", name), []byte("log"))
	}
	writeCleanupFixture(t, filepath.Join(canonWS, "engine-owners/rel.json"), []byte(`{"pid":10,"start_ticks":100,"log_file":"logs/engine-rel.log"}`))
	writeCleanupFixture(t, filepath.Join(canonWS, "engine-owners/dot.json"), []byte(`{"pid":11,"start_ticks":101,"log_file":"./engine-dot.log"}`))
	writeCleanupFixture(t, filepath.Join(canonWS, "engine-owners/abs.json"), []byte(`{"pid":12,"start_ticks":102,"log_file":"`+filepath.ToSlash(filepath.Join(canonWS, "logs", "engine-abs.log"))+`"}`))
	writeCleanupFixture(t, filepath.Join(canonWS, "engine-owners/dead.json"), []byte(`{"pid":999,"start_ticks":1,"log_file":"engine-dead.log"}`))
	if _, err := Run(Options{Workspace: canonWS, HostLockPath: lockPath, ProcessStartTicks: mockTicksFn(map[int]int64{10: 100, 11: 101, 12: 102})}); err != nil {
		t.Fatal(err)
	}
	assertExists(t, canonWS, []string{"logs/engine-rel.log", "logs/engine-dot.log", "logs/engine-abs.log"}, true)
	assertExists(t, canonWS, []string{"logs/engine-dead.log"}, false)

	// Corrupt owner JSON and corrupt workspace.db fail closed.
	wsBad := filepath.Join(root, "ws-bad")
	writeCleanupFixture(t, filepath.Join(wsBad, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
	writeCleanupFixture(t, filepath.Join(wsBad, "logs/engine-maybe.log"), []byte("log"))
	writeCleanupFixture(t, filepath.Join(wsBad, "logs/engine-owner.json"), []byte(`{bad`))
	if _, err := Run(Options{Workspace: wsBad, HostLockPath: lockPath}); err == nil {
		t.Fatal("expected error on corrupt owner json")
	}
	assertExists(t, wsBad, []string{"logs/engine-maybe.log"}, true)

	// Dry-run opens unmigrated SQLite DB strictly read-only without WAL/SHM creation.
	wsRO := filepath.Join(root, "ws-ro")
	writeCleanupFixture(t, filepath.Join(wsRO, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
	writeCleanupFixture(t, filepath.Join(wsRO, "logs/engine-old.log"), []byte("log"))
	dbPath := filepath.Join(wsRO, store.WorkspaceDBFileName)
	rawDB, _ := sql.Open("sqlite", dbPath)
	_, _ = rawDB.ExecContext(ctx, `CREATE TABLE unrelated (id INTEGER PRIMARY KEY);`)
	_ = rawDB.Close()
	before, _ := os.Stat(dbPath)
	if _, err := Run(Options{Workspace: wsRO, DryRun: true, HostLockPath: lockPath, ProcessStartTicks: mockTicksFn(nil)}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(dbPath)
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("dry-run mutated workspace.db")
	}
	for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
		if _, err := os.Lstat(sidecar); !os.IsNotExist(err) {
			t.Fatalf("dry-run created %s", sidecar)
		}
	}

	// Matrix receipts with missing/zero PID or start_ticks fail closed.
	mxDir := filepath.Join(root, "mx-fail-closed")
	seedMatrixDirFixture(t, mxDir, "partial", false)
	for name, body := range map[string]string{
		"svc-no-pid": `{"status":"stopped","start_ticks":10}`, "svc-no-ticks": `{"status":"exited","pid":99104}`,
	} {
		writeCleanupFixture(t, filepath.Join(mxDir, ".node-state/services", name, "engine.log"), []byte("keep"))
		writeCleanupFixture(t, filepath.Join(mxDir, ".node-state/services", name, "receipt.json"), []byte(body))
	}
	if _, err := Run(Options{MatrixDir: mxDir, Scope: ScopeIntermediates, ProcessStartTicks: mockTicksFn(map[int]int64{7101: 9101})}); err != nil {
		t.Fatal(err)
	}
	assertExists(t, mxDir, []string{".node-state/services/svc-no-pid/engine.log", ".node-state/services/svc-no-ticks/engine.log"}, true)

	// Symlinked workspace.db-wal is refused on Unix.
	if runtime.GOOS != "windows" {
		wsSymWAL := filepath.Join(root, "ws-sym-wal")
		writeCleanupFixture(t, filepath.Join(wsSymWAL, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
		writeCleanupFixture(t, filepath.Join(wsSymWAL, "logs/engine-a.log"), []byte("log"))
		writeCleanupFixture(t, filepath.Join(wsSymWAL, store.WorkspaceDBFileName), []byte("placeholder"))
		outside := filepath.Join(root, "outside-wal")
		writeCleanupFixture(t, outside, []byte("wal"))
		_ = os.Symlink(outside, filepath.Join(wsSymWAL, store.WorkspaceDBFileName+"-wal"))
		if _, err := Run(Options{Workspace: wsSymWAL, DryRun: true, HostLockPath: lockPath}); err == nil {
			t.Fatal("expected symlink_refused")
		} else if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
			t.Fatalf("got %v", err)
		}
	}
}
