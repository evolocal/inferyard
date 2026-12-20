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
	t.Run("holds hostlock during planning and deletion", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		lockPath := filepath.Join(root, hostlock.LockFileName)
		initFixtureWorkspace(t, ws)

		var sawLocked bool
		ticks := func(pid int) (int64, error) {
			held, err := hostlock.ProbeLock(lockPath)
			if err != nil {
				t.Fatalf("ProbeLock during clean: %v", err)
			}
			if held {
				sawLocked = true
			}
			return 0, os.ErrNotExist
		}
		if _, err := Run(Options{
			Workspace:         ws,
			HostLockPath:      lockPath,
			ProcessStartTicks: ticks,
		}); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if !sawLocked {
			t.Fatal("expected hostlock to be actively held during cleanWorkspace")
		}
		heldAfter, err := hostlock.ProbeLock(lockPath)
		if err != nil || heldAfter {
			t.Fatalf("expected hostlock released after cleanWorkspace, held=%v err=%v", heldAfter, err)
		}
	})

	t.Run("refuses dirty host state for dry-run and real run", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		initFixtureWorkspace(t, ws)
		lockPath := filepath.Join(root, hostlock.LockFileName)
		statePath := filepath.Join(root, hostlock.StateFileName)

		lk, err := hostlock.Acquire(lockPath, statePath)
		if err != nil {
			t.Fatalf("Acquire: %v", err)
		}
		if _, err := lk.MarkDirty("dirty-run", "http://127.0.0.1:8080", 99, 100, "req-1", "run"); err != nil {
			_ = lk.Release()
			t.Fatalf("MarkDirty: %v", err)
		}
		_ = lk.Release()

		for _, dryRun := range []bool{true, false} {
			_, err := Run(Options{
				Workspace:    ws,
				DryRun:       dryRun,
				HostLockPath: lockPath,
			})
			if be, ok := IsBlocked(err); !ok || be.Code != "host_state_dirty" {
				t.Fatalf("dryRun=%v expected host_state_dirty, got %v", dryRun, err)
			}
		}
		if _, err := os.Stat(filepath.Join(ws, "candidates", "c1", "prep.json")); err != nil {
			t.Fatalf("dirty state must prevent deletion: %v", err)
		}
	})

	t.Run("dry-run does not create missing lock or state files", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		initFixtureWorkspace(t, ws)
		lockPath := filepath.Join(root, hostlock.LockFileName)
		statePath := filepath.Join(root, hostlock.StateFileName)

		if _, err := Run(Options{
			Workspace:         ws,
			DryRun:            true,
			HostLockPath:      lockPath,
			ProcessStartTicks: mockTicksFn(nil),
		}); err != nil {
			t.Fatalf("dry-run: %v", err)
		}
		for _, p := range []string{lockPath, statePath} {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Fatalf("dry-run must not create %s, err=%v", p, err)
			}
		}
	})
}

func TestCleanSymlinkTrailingSlashAndAncestorTOCTOU(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink checks require Unix")
	}
	root := t.TempDir()
	realWS := filepath.Join(root, "real-ws")
	initFixtureWorkspace(t, realWS)
	symWS := filepath.Join(root, "sym-ws")
	if err := os.Symlink(realWS, symWS); err != nil {
		t.Fatal(err)
	}
	_, err := Run(Options{
		Workspace:    symWS + string(filepath.Separator),
		HostLockPath: filepath.Join(root, hostlock.LockFileName),
	})
	if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
		t.Fatalf("trailing-slash symlink workspace expected symlink_refused, got %v", err)
	}

	realMX := filepath.Join(root, "real-mx")
	seedMatrixDirFixture(t, realMX, "complete", true)
	symMX := filepath.Join(root, "sym-mx")
	if err := os.Symlink(realMX, symMX); err != nil {
		t.Fatal(err)
	}
	_, err = Run(Options{
		MatrixDir: symMX + string(filepath.Separator),
		Scope:     ScopeAll,
		Yes:       true,
	})
	if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
		t.Fatalf("trailing-slash symlink matrix dir expected symlink_refused, got %v", err)
	}

	// Simulate ancestor directory swapped to a symlink between plan and delete.
	outside := filepath.Join(root, "outside")
	outsideTarget := filepath.Join(outside, "victim.txt")
	writeCleanupFixture(t, outsideTarget, []byte("keep-me"))
	wsAncestor := filepath.Join(root, "ws-ancestor")
	if err := os.MkdirAll(wsAncestor, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(wsAncestor, "candidates")); err != nil {
		t.Fatal(err)
	}
	_, err = finalizePlannedResult(ModeWorkspace, wsAncestor, ScopeIntermediates, false, []plannedTarget{
		{path: filepath.Join(wsAncestor, "candidates", "victim.txt"), isDir: false, bytes: 7},
	})
	if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
		t.Fatalf("expected symlink_refused on symlink ancestor, got %v", err)
	}
	if _, err := os.Stat(outsideTarget); err != nil {
		t.Fatalf("outside target must remain untouched: %v", err)
	}
}

func TestActiveWorkspaceEngineLogsFailClosedAndNonBarePaths(t *testing.T) {
	t.Run("protects non-bare log_file paths contained in logs", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		writeCleanupFixture(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
		canonWS, err := canonicalExistingDir(ws)
		if err != nil {
			t.Fatal(err)
		}
		for _, logName := range []string{"engine-rel.log", "engine-dot.log", "engine-abs.log", "engine-dead.log"} {
			writeCleanupFixture(t, filepath.Join(canonWS, "logs", logName), []byte("log"))
		}
		writeCleanupFixture(t, filepath.Join(canonWS, "engine-owners", "rel.json"), []byte(`{"pid":10,"start_ticks":100,"log_file":"logs/engine-rel.log"}`))
		writeCleanupFixture(t, filepath.Join(canonWS, "engine-owners", "dot.json"), []byte(`{"pid":11,"start_ticks":101,"log_file":"./engine-dot.log"}`))
		absLog := filepath.Join(canonWS, "logs", "engine-abs.log")
		writeCleanupFixture(t, filepath.Join(canonWS, "engine-owners", "abs.json"), []byte(`{"pid":12,"start_ticks":102,"log_file":"`+filepath.ToSlash(absLog)+`"}`))
		writeCleanupFixture(t, filepath.Join(canonWS, "engine-owners", "dead.json"), []byte(`{"pid":999,"start_ticks":1,"log_file":"engine-dead.log"}`))

		ticks := mockTicksFn(map[int]int64{10: 100, 11: 101, 12: 102})
		if _, err := Run(Options{
			Workspace:         canonWS,
			HostLockPath:      filepath.Join(root, hostlock.LockFileName),
			ProcessStartTicks: ticks,
		}); err != nil {
			t.Fatalf("Run: %v", err)
		}
		for _, kept := range []string{"engine-rel.log", "engine-dot.log", "engine-abs.log"} {
			if _, err := os.Stat(filepath.Join(canonWS, "logs", kept)); err != nil {
				t.Fatalf("expected %s preserved: %v", kept, err)
			}
		}
		if _, err := os.Stat(filepath.Join(canonWS, "logs", "engine-dead.log")); !os.IsNotExist(err) {
			t.Fatalf("expected dead log removed, err=%v", err)
		}
	})

	t.Run("fails closed on corrupt owner json and corrupt workspace.db", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws-corrupt-json")
		writeCleanupFixture(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
		writeCleanupFixture(t, filepath.Join(ws, "logs", "engine-maybe-active.log"), []byte("log"))
		writeCleanupFixture(t, filepath.Join(ws, "logs", "engine-owner.json"), []byte(`{bad json`))

		if _, err := Run(Options{
			Workspace:    ws,
			HostLockPath: filepath.Join(root, hostlock.LockFileName),
		}); err == nil {
			t.Fatal("expected error on corrupt engine-owner.json")
		}
		if _, err := os.Stat(filepath.Join(ws, "logs", "engine-maybe-active.log")); err != nil {
			t.Fatalf("corrupt owner json must prevent log deletion: %v", err)
		}

		wsDB := filepath.Join(root, "ws-corrupt-db")
		writeCleanupFixture(t, filepath.Join(wsDB, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
		writeCleanupFixture(t, filepath.Join(wsDB, "logs", "engine-maybe-active.log"), []byte("log"))
		writeCleanupFixture(t, filepath.Join(wsDB, store.WorkspaceDBFileName), []byte("not-a-sqlite-db"))

		if _, err := Run(Options{
			Workspace:    wsDB,
			HostLockPath: filepath.Join(root, hostlock.LockFileName),
		}); err == nil {
			t.Fatal("expected error on corrupt workspace.db")
		}
		if _, err := os.Stat(filepath.Join(wsDB, "logs", "engine-maybe-active.log")); err != nil {
			t.Fatalf("corrupt workspace.db must prevent log deletion: %v", err)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("fails closed on symlinked engine-owners dir and owner file", func(t *testing.T) {
			root := t.TempDir()
			outside := filepath.Join(root, "outside")
			writeCleanupFixture(t, filepath.Join(outside, "svc.json"), []byte(`{"pid":1,"start_ticks":1,"log_file":"engine-a.log"}`))

			wsDir := filepath.Join(root, "ws-sym-owners")
			writeCleanupFixture(t, filepath.Join(wsDir, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
			writeCleanupFixture(t, filepath.Join(wsDir, "logs", "engine-a.log"), []byte("log"))
			if err := os.Symlink(outside, filepath.Join(wsDir, "engine-owners")); err != nil {
				t.Fatal(err)
			}
			_, err := Run(Options{
				Workspace:    wsDir,
				HostLockPath: filepath.Join(root, hostlock.LockFileName),
			})
			if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
				t.Fatalf("expected symlink_refused on symlinked engine-owners, got %v", err)
			}

			wsFile := filepath.Join(root, "ws-sym-owner-file")
			writeCleanupFixture(t, filepath.Join(wsFile, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
			writeCleanupFixture(t, filepath.Join(wsFile, "logs", "engine-a.log"), []byte("log"))
			if err := os.MkdirAll(filepath.Join(wsFile, "engine-owners"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, "svc.json"), filepath.Join(wsFile, "engine-owners", "svc.json")); err != nil {
				t.Fatal(err)
			}
			_, err = Run(Options{
				Workspace:    wsFile,
				HostLockPath: filepath.Join(root, hostlock.LockFileName),
			})
			if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
				t.Fatalf("expected symlink_refused on symlinked owner file, got %v", err)
			}
		})
	}
}

func TestCleanMatrixMissingPIDOrStartTicksFailClosed(t *testing.T) {
	mxDir := filepath.Join(t.TempDir(), "mx-missing-id")
	seedMatrixDirFixture(t, mxDir, "partial", false)
	for name, body := range map[string]string{
		"svc-no-pid":        `{"status":"stopped","start_ticks":10}`,
		"svc-zero-pid":      `{"status":"stopped","pid":0,"start_ticks":10}`,
		"svc-no-ticks":      `{"status":"exited","pid":99104}`,
		"svc-zero-ticks":    `{"status":"exited","pid":99105,"start_ticks":0}`,
	} {
		svcDir := filepath.Join(mxDir, ".node-state", "services", name)
		writeCleanupFixture(t, filepath.Join(svcDir, "engine.log"), []byte("keep"))
		writeCleanupFixture(t, filepath.Join(svcDir, "receipt.json"), []byte(body))
	}
	ticks := mockTicksFn(map[int]int64{7101: 9101})
	if _, err := Run(Options{
		MatrixDir:         mxDir,
		Scope:             ScopeIntermediates,
		ProcessStartTicks: ticks,
	}); err != nil {
		t.Fatalf("matrix intermediates: %v", err)
	}
	for _, kept := range []string{"svc-no-pid", "svc-zero-pid", "svc-no-ticks", "svc-zero-ticks"} {
		if _, err := os.Stat(filepath.Join(mxDir, ".node-state", "services", kept, "engine.log")); err != nil {
			t.Fatalf("expected %s preserved (fail closed): %v", kept, err)
		}
	}
}

func TestCleanWorkspaceDryRunOpensSQLiteReadOnly(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	lockPath := filepath.Join(root, hostlock.LockFileName)

	// 1. Valid empty SQLite DB without service_owners table: dry-run must not migrate or create WAL/SHM.
	wsEmpty := filepath.Join(root, "ws-empty")
	writeCleanupFixture(t, filepath.Join(wsEmpty, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
	writeCleanupFixture(t, filepath.Join(wsEmpty, "logs", "engine-old.log"), []byte("log"))
	emptyDB := filepath.Join(wsEmpty, store.WorkspaceDBFileName)
	rawDB, err := sql.Open("sqlite", emptyDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `CREATE TABLE unrelated (id INTEGER PRIMARY KEY);`); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(emptyDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(Options{
		Workspace:         wsEmpty,
		DryRun:            true,
		HostLockPath:      lockPath,
		ProcessStartTicks: mockTicksFn(nil),
	}); err != nil {
		t.Fatalf("dry-run on unmigrated db: %v", err)
	}
	afterInfo, err := os.Stat(emptyDB)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Size() != beforeInfo.Size() || !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("dry-run modified workspace.db: before=(%d,%v) after=(%d,%v)", beforeInfo.Size(), beforeInfo.ModTime(), afterInfo.Size(), afterInfo.ModTime())
	}
	for _, sidecar := range []string{emptyDB + "-wal", emptyDB + "-shm"} {
		if _, err := os.Lstat(sidecar); !os.IsNotExist(err) {
			t.Fatalf("dry-run must not create %s, err=%v", sidecar, err)
		}
	}

	// 2. Open WAL-mode workspace.db with active owner row: dry-run sees it and protects the log.
	wsWAL := filepath.Join(root, "ws-wal")
	writeCleanupFixture(t, filepath.Join(wsWAL, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
	writeCleanupFixture(t, filepath.Join(wsWAL, "logs", "engine-active.log"), []byte("active"))
	writeCleanupFixture(t, filepath.Join(wsWAL, "logs", "engine-dead.log"), []byte("dead"))
	wdb, err := store.OpenWorkspaceDB(wsWAL, store.OpenOptions{RootDir: wsWAL})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()
	if err := wdb.UpsertServiceOwner(ctx, store.ServiceOwnerRow{
		ServiceID: "svc-wal",
		OwnerJSON: `{"pid":8101,"start_ticks":9101,"log_file":"engine-active.log"}`,
	}); err != nil {
		t.Fatal(err)
	}
	res, err := Run(Options{
		Workspace:         wsWAL,
		DryRun:            true,
		HostLockPath:      lockPath,
		ProcessStartTicks: mockTicksFn(map[int]int64{8101: 9101}),
	})
	if err != nil {
		t.Fatalf("dry-run on open WAL db: %v", err)
	}
	if res.TargetCount != 1 || filepath.Base(res.Targets[0]) != "engine-dead.log" {
		t.Fatalf("expected only engine-dead.log targeted, got %+v", res)
	}

	// 3. Symlinked workspace.db-wal is refused.
	if runtime.GOOS != "windows" {
		wsSymWAL := filepath.Join(root, "ws-sym-wal")
		writeCleanupFixture(t, filepath.Join(wsSymWAL, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
		writeCleanupFixture(t, filepath.Join(wsSymWAL, "logs", "engine-a.log"), []byte("log"))
		writeCleanupFixture(t, filepath.Join(wsSymWAL, store.WorkspaceDBFileName), []byte("placeholder"))
		outside := filepath.Join(root, "outside-wal")
		writeCleanupFixture(t, outside, []byte("wal"))
		if err := os.Symlink(outside, filepath.Join(wsSymWAL, store.WorkspaceDBFileName+"-wal")); err != nil {
			t.Fatal(err)
		}
		_, err := Run(Options{
			Workspace:    wsSymWAL,
			DryRun:       true,
			HostLockPath: lockPath,
		})
		if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
			t.Fatalf("expected symlink_refused for symlinked workspace.db-wal, got %v", err)
		}
	}
}

func TestCleanPartialResultPreservedOnFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink ancestor test requires Unix")
	}
	root := t.TempDir()
	ws := filepath.Join(root, "ws-partial")
	first := filepath.Join(ws, "a-first.txt")
	writeCleanupFixture(t, first, []byte("1234567"))
	outside := filepath.Join(root, "outside")
	writeCleanupFixture(t, filepath.Join(outside, "victim.txt"), []byte("keep-me"))
	if err := os.Symlink(outside, filepath.Join(ws, "b-sym")); err != nil {
		t.Fatal(err)
	}
	res, err := finalizePlannedResult(ModeWorkspace, ws, ScopeIntermediates, false, []plannedTarget{
		{path: first, isDir: false, bytes: 7},
		{path: filepath.Join(ws, "b-sym", "victim.txt"), isDir: false, bytes: 7},
	})
	if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
		t.Fatalf("expected symlink_refused, got %v", err)
	}
	if res.TargetCount != 2 || res.RemovedCount != 1 || res.ReclaimedBytes != 7 || len(res.Removed) != 1 || res.Removed[0] != first {
		t.Fatalf("expected partial removed state preserved, got %+v", res)
	}

	// ClearArtifacts failure after deleting workspace files still preserves removed/reclaimed_bytes.
	wsDBErr := filepath.Join(root, "ws-db-fail")
	writeCleanupFixture(t, filepath.Join(wsDBErr, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
	writeCleanupFixture(t, filepath.Join(wsDBErr, "candidates", "c1", "prep.json"), []byte("0123456789"))
	writeCleanupFixture(t, filepath.Join(wsDBErr, store.WorkspaceDBFileName), []byte("not-a-sqlite-db"))
	resDB, err := Run(Options{
		Workspace:    wsDBErr,
		Scope:        ScopeAll,
		Yes:          true,
		HostLockPath: filepath.Join(root, hostlock.LockFileName),
	})
	if err == nil {
		t.Fatal("expected error from corrupt workspace.db during ClearArtifacts")
	}
	if resDB.RemovedCount != 1 || resDB.ReclaimedBytes != 10 {
		t.Fatalf("expected partial removed=1 reclaimed=10 on ClearArtifacts failure, got %+v", resDB)
	}
}
