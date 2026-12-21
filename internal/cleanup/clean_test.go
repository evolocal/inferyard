package cleanup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/hostlock"
	"inferyard/internal/matrix"
	"inferyard/internal/store"
)

func writeCleanupFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func initFixtureWorkspace(t *testing.T, ws string) {
	t.Helper()
	writeCleanupFixture(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1","schema_version":3}`))
	for _, rel := range []string{
		"candidates/c1/prep.json", "bound/b1/config.toml", "context-speed-operations/t1/plan.json",
		"results/run-1/inputs.json", "reports/rep-1/studio.json", "sweeps/sw-1/sweep.json",
		"logs/context-speed-tasks/cs-1.json", "logs/engine-old-1.log", "logs/engine-active-main.log",
		"logs/engine-active-svc.log", "logs/other/keep.log", "models/qwen/model.gguf",
		"engines/llama/llama-server", exclusivitySidecarName,
	} {
		writeCleanupFixture(t, filepath.Join(ws, filepath.FromSlash(rel)), bytes.Repeat([]byte("a"), 64))
	}
	writeCleanupFixture(t, filepath.Join(ws, "logs", "engine-owner.json"), []byte(`{"pid":6101,"start_ticks":8101,"log_file":"engine-active-main.log"}`))
	writeCleanupFixture(t, filepath.Join(ws, "engine-owners", "svc-1.json"), []byte(`{"pid":6102,"start_ticks":8102,"log_file":"engine-active-svc.log"}`))
	writeCleanupFixture(t, filepath.Join(ws, "engine-owners", "svc-dead.json"), []byte(`{"pid":99999,"start_ticks":1,"log_file":"engine-old-1.log"}`))
}

func mockTicksFn(live map[int]int64) func(int) (int64, error) {
	return func(pid int) (int64, error) {
		if ticks, ok := live[pid]; ok {
			return ticks, nil
		}
		return 0, os.ErrNotExist
	}
}

func assertExists(t *testing.T, root string, rels []string, wantExist bool) {
	t.Helper()
	for _, rel := range rels {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		if wantExist && err != nil {
			t.Fatalf("expected %s preserved: %v", rel, err)
		}
		if !wantExist && !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", rel, err)
		}
	}
}

func TestCleanWorkspaceIntermediatesDryRunAndAll(t *testing.T) {
	root := t.TempDir()
	ws, lockPath := filepath.Join(root, "ws"), filepath.Join(root, "host.lock")
	initFixtureWorkspace(t, ws)
	ticks := mockTicksFn(map[int]int64{6101: 8101, 6102: 8102})

	dry, err := Run(Options{Workspace: ws, DryRun: true, HostLockPath: lockPath, ProcessStartTicks: ticks})
	if err != nil || dry.Mode != ModeWorkspace || dry.Scope != ScopeIntermediates || !dry.DryRun || dry.TargetCount != 4 || dry.RemovedCount != 0 || dry.ReclaimedBytes != 256 {
		t.Fatalf("dry-run mismatch: %+v err=%v", dry, err)
	}
	assertExists(t, ws, []string{"candidates/c1/prep.json"}, true)

	inter, err := Run(Options{Workspace: ws, HostLockPath: lockPath, ProcessStartTicks: ticks})
	if err != nil || inter.RemovedCount != 4 || inter.ReclaimedBytes != 256 {
		t.Fatalf("intermediates mismatch: %+v err=%v", inter, err)
	}
	assertExists(t, ws, []string{"candidates/c1", "bound/b1", "context-speed-operations/t1", "logs/engine-old-1.log"}, false)
	assertExists(t, ws, []string{"results/run-1/inputs.json", "reports/rep-1/studio.json", "sweeps/sw-1/sweep.json", "logs/context-speed-tasks/cs-1.json", "logs/engine-active-main.log", "logs/engine-active-svc.log", "logs/other/keep.log", "models/qwen/model.gguf", "engines/llama/llama-server", exclusivitySidecarName}, true)

	if _, err := Run(Options{Workspace: ws, Scope: ScopeAll, HostLockPath: lockPath, ProcessStartTicks: ticks}); err == nil {
		t.Fatal("expected confirmation_required")
	} else if be, ok := IsBlocked(err); !ok || be.Code != "confirmation_required" {
		t.Fatalf("got %v", err)
	}

	allDry, err := Run(Options{Workspace: ws, Scope: ScopeAll, DryRun: true, HostLockPath: lockPath, ProcessStartTicks: ticks})
	if err != nil || allDry.TargetCount != 5 || allDry.RemovedCount != 0 {
		t.Fatalf("dry-run all: %+v err=%v", allDry, err)
	}

	allRes, err := Run(Options{Workspace: ws, Scope: ScopeAll, Yes: true, HostLockPath: lockPath, ProcessStartTicks: ticks})
	if err != nil || allRes.RemovedCount != 5 || allRes.ReclaimedBytes != 320 {
		t.Fatalf("all with --yes: %+v err=%v", allRes, err)
	}
	assertExists(t, ws, []string{"results/run-1", "reports/rep-1", "sweeps/sw-1", "logs/context-speed-tasks", exclusivitySidecarName}, false)
	assertExists(t, ws, []string{"preparation.json", "models/qwen/model.gguf", "engines/llama/llama-server", "logs/engine-active-main.log", "logs/engine-active-svc.log", "logs/other/keep.log"}, true)
}

func TestCleanWorkspaceGuards(t *testing.T) {
	if _, err := Run(Options{Workspace: "/tmp/a", MatrixDir: "/tmp/b"}); err == nil {
		t.Fatal("expected invalid_input")
	} else if be, ok := IsBlocked(err); !ok || be.Code != "invalid_input" {
		t.Fatalf("got %v", err)
	}

	root := t.TempDir()
	plain := filepath.Join(root, "plain")
	writeCleanupFixture(t, filepath.Join(plain, "candidates", "c1", "keep.txt"), []byte("keep"))
	if _, err := Run(Options{Workspace: plain, HostLockPath: filepath.Join(root, "host.lock")}); err == nil {
		t.Fatal("expected workspace_uninitialized")
	} else if be, ok := IsBlocked(err); !ok || be.Code != "workspace_uninitialized" {
		t.Fatalf("got %v", err)
	}
	assertExists(t, plain, []string{"candidates/c1/keep.txt"}, true)

	ws := filepath.Join(root, "ws")
	initFixtureWorkspace(t, ws)
	lockPath, statePath := filepath.Join(root, hostlock.LockFileName), filepath.Join(root, hostlock.StateFileName)
	lk, err := hostlock.Acquire(lockPath, statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lk.Release() }()
	if _, err := Run(Options{Workspace: ws, HostLockPath: lockPath}); err == nil {
		t.Fatal("expected run_active")
	} else if be, ok := IsBlocked(err); !ok || be.Code != "run_active" {
		t.Fatalf("got %v", err)
	}
	assertExists(t, ws, []string{"candidates/c1/prep.json"}, true)

	if runtime.GOOS != "windows" {
		wsSym, outside := filepath.Join(root, "ws-sym"), filepath.Join(root, "outside")
		writeCleanupFixture(t, filepath.Join(wsSym, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
		writeCleanupFixture(t, filepath.Join(outside, "secret.txt"), []byte("secret"))
		if err := os.Symlink(outside, filepath.Join(wsSym, "candidates")); err != nil {
			t.Fatal(err)
		}
		if _, err := Run(Options{Workspace: wsSym, HostLockPath: filepath.Join(root, "host2.lock")}); err == nil {
			t.Fatal("expected symlink_refused")
		} else if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
			t.Fatalf("got %v", err)
		}
		assertExists(t, outside, []string{"secret.txt"}, true)
	}
}

func seedMatrixDirFixture(t *testing.T, dir, status string, withStudioReport bool) {
	t.Helper()
	writeCleanupFixture(t, filepath.Join(dir, "matrix-plan.json"), []byte(`{"run_id":"mx-1"}`))
	writeCleanupFixture(t, filepath.Join(dir, "state.json"), []byte(`{"trials":{}}`))
	writeCleanupFixture(t, filepath.Join(dir, matrix.MatrixLogFile), []byte("[matrix] started\n"))
	if status != "" {
		writeCleanupFixture(t, filepath.Join(dir, "matrix-summary.json"), []byte(`{"status":"`+status+`"}`))
	}
	if withStudioReport {
		writeCleanupFixture(t, filepath.Join(dir, "report", "studio.json"), []byte(`{"runs":[]}`))
	}
	for _, rel := range []string{
		"smoke/t1/attempt-1/ops/bound/config.toml", "smoke/t1/attempt-1/results/run-1/events.jsonl.gz",
		"trials/t1/attempt-1/ops/candidates/c.toml", "trials/t1/attempt-1/results/run-2/events.jsonl.gz",
		".node-state/reports/report-job1/studio.json", ".node-state/services/svc-stopped/engine.log",
		".node-state/services/svc-exited/engine.log", ".node-state/services/svc-running/engine.log",
		".node-state/services/svc-starting/engine.log",
	} {
		writeCleanupFixture(t, filepath.Join(dir, filepath.FromSlash(rel)), bytes.Repeat([]byte("b"), 40))
	}
	writeCleanupFixture(t, filepath.Join(dir, ".node-state/services/svc-stopped/receipt.json"), []byte(`{"status":"stopped","pid":99101,"start_ticks":1}`))
	writeCleanupFixture(t, filepath.Join(dir, ".node-state/services/svc-exited/receipt.json"), []byte(`{"state":"exited","pid":99102,"start_ticks":2}`))
	writeCleanupFixture(t, filepath.Join(dir, ".node-state/services/svc-running/receipt.json"), []byte(`{"status":"running","pid":7101,"start_ticks":9101}`))
	writeCleanupFixture(t, filepath.Join(dir, ".node-state/services/svc-starting/receipt.json"), []byte(`{"status":"starting","pid":99103,"start_ticks":3}`))
}

func TestCleanMatrixIntermediatesAllAndGuards(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	ticks := mockTicksFn(map[int]int64{7101: 9101})

	mxInter := filepath.Join(t.TempDir(), "mx-inter")
	seedMatrixDirFixture(t, mxInter, "partial", false)
	res, err := Run(Options{MatrixDir: mxInter, Scope: ScopeIntermediates, ProcessStartTicks: ticks})
	if err != nil || res.Mode != ModeMatrix || res.RemovedCount != 5 || res.ReclaimedBytes <= 0 {
		t.Fatalf("matrix intermediates: %+v err=%v", res, err)
	}
	assertExists(t, mxInter, []string{"smoke/t1/attempt-1/ops", "trials/t1/attempt-1/ops", ".node-state/reports/report-job1", ".node-state/services/svc-stopped", ".node-state/services/svc-exited"}, false)
	assertExists(t, mxInter, []string{"smoke/t1/attempt-1/results/run-1/events.jsonl.gz", "trials/t1/attempt-1/results/run-2/events.jsonl.gz", ".node-state/services/svc-running/receipt.json", ".node-state/services/svc-starting/receipt.json", "matrix-plan.json", "state.json", "matrix-summary.json", matrix.MatrixLogFile}, true)

	for _, tc := range []struct{ status string; report bool }{{"partial", true}, {"complete", false}} {
		dir := filepath.Join(t.TempDir(), "mx-inc")
		seedMatrixDirFixture(t, dir, tc.status, tc.report)
		if _, err := Run(Options{MatrixDir: dir, Scope: ScopeAll, Yes: true}); err == nil {
			t.Fatal("expected matrix_incomplete")
		} else if be, ok := IsBlocked(err); !ok || be.Code != "matrix_incomplete" {
			t.Fatalf("got %v", err)
		}
	}

	mxDone := filepath.Join(t.TempDir(), "mx-complete")
	seedMatrixDirFixture(t, mxDone, "complete", true)
	res, err = Run(Options{MatrixDir: mxDone, Scope: ScopeAll, Yes: true})
	if err != nil || res.RemovedCount != 3 || res.ReclaimedBytes <= 0 {
		t.Fatalf("matrix all: %+v err=%v", res, err)
	}
	assertExists(t, mxDone, []string{"smoke", "trials", matrix.NodeStateDir}, false)
	assertExists(t, mxDone, []string{"matrix-summary.json", "report/studio.json", "matrix-plan.json", "state.json", matrix.MatrixLogFile}, true)

	mxLocked := filepath.Join(t.TempDir(), "mx-locked")
	seedMatrixDirFixture(t, mxLocked, "complete", true)
	lk, err := matrix.AcquireOutputLock(mxLocked, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lk.Release() }()
	if _, err := Run(Options{MatrixDir: mxLocked, Scope: ScopeAll, Yes: true}); err == nil {
		t.Fatal("expected matrix_active")
	} else if be, ok := IsBlocked(err); !ok || be.Code != "matrix_active" {
		t.Fatalf("got %v", err)
	}
}

func TestCleanWorkspaceSQLiteAssetsAndServiceOwners(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	ws, lockPath := filepath.Join(root, "ws"), filepath.Join(root, "host.lock")
	initFixtureWorkspace(t, ws)
	writeCleanupFixture(t, filepath.Join(ws, "logs", "engine-db-active.log"), []byte("active"))
	writeCleanupFixture(t, filepath.Join(ws, "logs", "engine-db-dead.log"), []byte("dead"))

	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertModelMeta(ctx, store.ModelMetaRow{ModelPath: filepath.Join(ws, "models/qwen/model.gguf"), SizeBytes: 64, MTimeNS: 100, CacheVersion: 3, Format: "gguf", DisplayName: "Qwen", Architecture: "qwen2", MetadataJSON: `{"status":"available"}`}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertEngineMeta(ctx, store.EngineMetaRow{DirPath: filepath.Join(ws, "engines/llama"), StatSig: "sig-1", Family: "llama-cpp", Version: "b5000", MetadataJSON: `{"has_receipt":true}`}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertExclusivity(ctx, store.ExclusivityRecord{Kind: "run", TargetID: "run-1", Status: "exclusive"}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertServiceOwner(ctx, store.ServiceOwnerRow{ServiceID: "svc-live", OwnerJSON: `{"service_id":"svc-live","pid":7101,"start_ticks":9101,"log_file":"engine-db-active.log"}`}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertServiceOwner(ctx, store.ServiceOwnerRow{ServiceID: "svc-dead", OwnerJSON: `{"service_id":"svc-dead","pid":99998,"start_ticks":1,"log_file":"engine-db-dead.log"}`}); err != nil {
		t.Fatal(err)
	}
	_ = wdb.Close()

	ticks := mockTicksFn(map[int]int64{6101: 8101, 6102: 8102, 7101: 9101})
	if _, err := Run(Options{Workspace: ws, Scope: ScopeAll, Yes: true, HostLockPath: lockPath, ProcessStartTicks: ticks}); err != nil {
		t.Fatal(err)
	}
	assertExists(t, ws, []string{store.WorkspaceDBFileName, "logs/engine-db-active.log", "logs/engine-active-main.log"}, true)
	assertExists(t, ws, []string{"logs/engine-db-dead.log"}, false)

	wdb2, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wdb2.Close() }()
	if n, err := wdb2.CountModels(ctx); err != nil || n != 1 {
		t.Fatalf("models=%d err=%v", n, err)
	}
	if n, err := wdb2.CountEngines(ctx); err != nil || n != 1 {
		t.Fatalf("engines=%d err=%v", n, err)
	}
	if excl, err := wdb2.ListExclusivity(ctx, store.Budget{}); err != nil || len(excl) != 0 {
		t.Fatalf("exclusivity=%d err=%v", len(excl), err)
	}
	if rows, err := wdb2.ListServiceOwners(ctx); err != nil || len(rows) != 2 {
		t.Fatalf("service_owners=%d err=%v", len(rows), err)
	}

	if runtime.GOOS != "windows" {
		wsSym := filepath.Join(root, "ws-sym")
		initFixtureWorkspace(t, wsSym)
		outside := filepath.Join(root, "outside.db")
		writeCleanupFixture(t, outside, []byte("not-a-db"))
		_ = os.Symlink(outside, filepath.Join(wsSym, store.WorkspaceDBFileName))
		if _, err := Run(Options{Workspace: wsSym, Scope: ScopeAll, Yes: true, HostLockPath: lockPath, ProcessStartTicks: ticks}); err == nil {
			t.Fatal("expected symlink_refused")
		} else if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
			t.Fatalf("got %v", err)
		}
	}
}
