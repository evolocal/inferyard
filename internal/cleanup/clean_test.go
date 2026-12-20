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
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func initFixtureWorkspace(t *testing.T, ws string) {
	t.Helper()
	writeCleanupFixture(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1","schema_version":3}`))
	for _, rel := range []string{
		"candidates/c1/prep.json",
		"bound/b1/config.toml",
		"context-speed-operations/t1/plan.json",
		"results/run-1/inputs.json",
		"reports/rep-1/studio.json",
		"sweeps/sw-1/sweep.json",
		"logs/context-speed-tasks/cs-1.json",
		"logs/engine-old-1.log",
		"logs/engine-active-main.log",
		"logs/engine-active-svc.log",
		"logs/other/keep.log",
		"models/qwen/model.gguf",
		"engines/llama/llama-server",
		exclusivitySidecarName,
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

func TestCleanWorkspaceIntermediatesDryRunAndAll(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	lockPath := filepath.Join(root, "host.lock")
	initFixtureWorkspace(t, ws)
	ticks := mockTicksFn(map[int]int64{6101: 8101, 6102: 8102})

	// 1. Default scope (intermediates) with --dry-run previews without deleting anything.
	dry, err := Run(Options{
		Workspace:         ws,
		DryRun:            true,
		HostLockPath:      lockPath,
		ProcessStartTicks: ticks,
	})
	if err != nil {
		t.Fatalf("dry-run intermediates: %v", err)
	}
	if dry.Mode != ModeWorkspace || dry.Scope != ScopeIntermediates || !dry.DryRun {
		t.Fatalf("unexpected dry-run metadata: %+v", dry)
	}
	if dry.TargetCount != 4 || dry.RemovedCount != 0 || dry.ReclaimedBytes != 64*4 {
		t.Fatalf("expected 4 targets / 0 removed / 256 bytes, got %+v", dry)
	}
	if _, err := os.Stat(filepath.Join(ws, "candidates", "c1", "prep.json")); err != nil {
		t.Fatalf("dry-run must not delete files: %v", err)
	}

	// 2. Actual intermediates cleanup deletes only intermediates + old engine logs.
	inter, err := Run(Options{
		Workspace:         ws,
		HostLockPath:      lockPath,
		ProcessStartTicks: ticks,
	})
	if err != nil {
		t.Fatalf("intermediates run: %v", err)
	}
	if inter.RemovedCount != 4 || inter.ReclaimedBytes != 64*4 {
		t.Fatalf("expected 4 removed / 256 bytes, got %+v", inter)
	}
	for _, removedRel := range []string{"candidates/c1", "bound/b1", "context-speed-operations/t1", "logs/engine-old-1.log"} {
		if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(removedRel))); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", removedRel, err)
		}
	}
	for _, keptRel := range []string{
		"results/run-1/inputs.json",
		"reports/rep-1/studio.json",
		"sweeps/sw-1/sweep.json",
		"logs/context-speed-tasks/cs-1.json",
		"logs/engine-active-main.log",
		"logs/engine-active-svc.log",
		"logs/other/keep.log",
		"models/qwen/model.gguf",
		"engines/llama/llama-server",
		exclusivitySidecarName,
	} {
		if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(keptRel))); err != nil {
			t.Fatalf("intermediates must preserve %s: %v", keptRel, err)
		}
	}

	// 3. --scope all without --yes is rejected with confirmation_required.
	_, err = Run(Options{
		Workspace:         ws,
		Scope:             ScopeAll,
		HostLockPath:      lockPath,
		ProcessStartTicks: ticks,
	})
	if be, ok := IsBlocked(err); !ok || be.Code != "confirmation_required" {
		t.Fatalf("expected confirmation_required, got %v", err)
	}

	// 4. --scope all with --dry-run (no --yes) previews remaining full-scope targets.
	allDry, err := Run(Options{
		Workspace:         ws,
		Scope:             ScopeAll,
		DryRun:            true,
		HostLockPath:      lockPath,
		ProcessStartTicks: ticks,
	})
	if err != nil {
		t.Fatalf("dry-run all: %v", err)
	}
	if allDry.TargetCount != 5 || allDry.RemovedCount != 0 {
		t.Fatalf("expected 5 remaining all-scope targets (results, reports, sweeps, context-speed-tasks, sidecar), got %+v", allDry)
	}

	// 5. --scope all with --yes deletes remaining artifacts while preserving models, engines, preparation.json, active logs.
	allRes, err := Run(Options{
		Workspace:         ws,
		Scope:             ScopeAll,
		Yes:               true,
		HostLockPath:      lockPath,
		ProcessStartTicks: ticks,
	})
	if err != nil {
		t.Fatalf("all with --yes: %v", err)
	}
	if allRes.RemovedCount != 5 || allRes.ReclaimedBytes != 64*5 {
		t.Fatalf("expected 5 removed / 320 bytes, got %+v", allRes)
	}
	for _, removedRel := range []string{"results/run-1", "reports/rep-1", "sweeps/sw-1", "logs/context-speed-tasks", exclusivitySidecarName} {
		if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(removedRel))); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed in all scope, err=%v", removedRel, err)
		}
	}
	for _, keptRel := range []string{
		"preparation.json",
		"models/qwen/model.gguf",
		"engines/llama/llama-server",
		"logs/engine-active-main.log",
		"logs/engine-active-svc.log",
		"logs/other/keep.log",
	} {
		if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(keptRel))); err != nil {
			t.Fatalf("expected %s preserved after all clean: %v", keptRel, err)
		}
	}
}

func TestCleanWorkspaceGuards(t *testing.T) {
	t.Run("rejects mutually exclusive flags", func(t *testing.T) {
		_, err := Run(Options{Workspace: "/tmp/a", MatrixDir: "/tmp/b"})
		if be, ok := IsBlocked(err); !ok || be.Code != "invalid_input" {
			t.Fatalf("expected invalid_input, got %v", err)
		}
	})

	t.Run("rejects uninitialized workspace", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "plain")
		keep := filepath.Join(ws, "candidates", "c1", "keep.txt")
		writeCleanupFixture(t, keep, []byte("keep"))
		_, err := Run(Options{Workspace: ws, HostLockPath: filepath.Join(root, "host.lock")})
		if be, ok := IsBlocked(err); !ok || be.Code != "workspace_uninitialized" {
			t.Fatalf("expected workspace_uninitialized, got %v", err)
		}
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("uninitialized dir must remain untouched: %v", err)
		}
	})

	t.Run("rejects active host lock", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		initFixtureWorkspace(t, ws)
		lockPath := filepath.Join(root, hostlock.LockFileName)
		statePath := filepath.Join(root, hostlock.StateFileName)
		lk, err := hostlock.Acquire(lockPath, statePath)
		if err != nil {
			t.Fatalf("hostlock.Acquire: %v", err)
		}
		defer func() { _ = lk.Release() }()

		_, err = Run(Options{Workspace: ws, HostLockPath: lockPath})
		if be, ok := IsBlocked(err); !ok || be.Code != "run_active" {
			t.Fatalf("expected run_active when host lock held, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(ws, "candidates", "c1", "prep.json")); err != nil {
			t.Fatalf("active lock must prevent deletion: %v", err)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("rejects symlink escape", func(t *testing.T) {
			root := t.TempDir()
			ws := filepath.Join(root, "ws")
			outside := filepath.Join(root, "outside")
			writeCleanupFixture(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
			keep := filepath.Join(outside, "secret.txt")
			writeCleanupFixture(t, keep, []byte("secret"))
			if err := os.Symlink(outside, filepath.Join(ws, "candidates")); err != nil {
				t.Fatal(err)
			}
			_, err := Run(Options{Workspace: ws, HostLockPath: filepath.Join(root, "host.lock")})
			if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
				t.Fatalf("expected symlink_refused, got %v", err)
			}
			if _, err := os.Stat(keep); err != nil {
				t.Fatalf("symlink target must remain untouched: %v", err)
			}
		})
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
		"smoke/t1/attempt-1/ops/bound/config.toml",
		"smoke/t1/attempt-1/results/run-1/events.jsonl.gz",
		"trials/t1/attempt-1/ops/candidates/c.toml",
		"trials/t1/attempt-1/results/run-2/events.jsonl.gz",
		".node-state/reports/report-job1/studio.json",
		".node-state/services/svc-stopped/engine.log",
		".node-state/services/svc-exited/engine.log",
		".node-state/services/svc-running/engine.log",
		".node-state/services/svc-starting/engine.log",
	} {
		writeCleanupFixture(t, filepath.Join(dir, filepath.FromSlash(rel)), bytes.Repeat([]byte("b"), 40))
	}
	writeCleanupFixture(t, filepath.Join(dir, ".node-state", "services", "svc-stopped", "receipt.json"), []byte(`{"status":"stopped","pid":99101,"start_ticks":1}`))
	writeCleanupFixture(t, filepath.Join(dir, ".node-state", "services", "svc-exited", "receipt.json"), []byte(`{"state":"exited","pid":99102,"start_ticks":2}`))
	writeCleanupFixture(t, filepath.Join(dir, ".node-state", "services", "svc-running", "receipt.json"), []byte(`{"status":"running","pid":7101,"start_ticks":9101}`))
	writeCleanupFixture(t, filepath.Join(dir, ".node-state", "services", "svc-starting", "receipt.json"), []byte(`{"status":"starting","pid":99103,"start_ticks":3}`))
}

func TestCleanMatrixIntermediatesAllAndGuards(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	ticks := mockTicksFn(map[int]int64{7101: 9101})

	t.Run("intermediates cleans ops temp reports and stopped services while preserving raw results", func(t *testing.T) {
		mxDir := filepath.Join(t.TempDir(), "mx-inter")
		seedMatrixDirFixture(t, mxDir, "partial", false)

		res, err := Run(Options{
			MatrixDir:         mxDir,
			Scope:             ScopeIntermediates,
			ProcessStartTicks: ticks,
		})
		if err != nil {
			t.Fatalf("matrix intermediates: %v", err)
		}
		if res.Mode != ModeMatrix || res.RemovedCount != 5 || res.ReclaimedBytes <= 0 {
			t.Fatalf("expected 5 removed (2 ops + 1 report + 2 stopped services), got %+v", res)
		}
		for _, removedRel := range []string{
			"smoke/t1/attempt-1/ops",
			"trials/t1/attempt-1/ops",
			".node-state/reports/report-job1",
			".node-state/services/svc-stopped",
			".node-state/services/svc-exited",
		} {
			if _, err := os.Stat(filepath.Join(mxDir, filepath.FromSlash(removedRel))); !os.IsNotExist(err) {
				t.Fatalf("expected %s removed, err=%v", removedRel, err)
			}
		}
		for _, keptRel := range []string{
			"smoke/t1/attempt-1/results/run-1/events.jsonl.gz",
			"trials/t1/attempt-1/results/run-2/events.jsonl.gz",
			".node-state/services/svc-running/receipt.json",
			".node-state/services/svc-starting/receipt.json",
			"matrix-plan.json",
			"state.json",
			"matrix-summary.json",
			matrix.MatrixLogFile,
		} {
			if _, err := os.Stat(filepath.Join(mxDir, filepath.FromSlash(keptRel))); err != nil {
				t.Fatalf("expected %s preserved: %v", keptRel, err)
			}
		}
	})

	t.Run("all rejects incomplete matrix or missing studio.json", func(t *testing.T) {
		mxPartial := filepath.Join(t.TempDir(), "mx-partial")
		seedMatrixDirFixture(t, mxPartial, "partial", true)
		_, err := Run(Options{MatrixDir: mxPartial, Scope: ScopeAll, Yes: true})
		if be, ok := IsBlocked(err); !ok || be.Code != "matrix_incomplete" {
			t.Fatalf("expected matrix_incomplete for partial status, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(mxPartial, "trials")); err != nil {
			t.Fatalf("trials must remain preserved when matrix incomplete: %v", err)
		}

		mxNoReport := filepath.Join(t.TempDir(), "mx-no-report")
		seedMatrixDirFixture(t, mxNoReport, "complete", false)
		_, err = Run(Options{MatrixDir: mxNoReport, Scope: ScopeAll, Yes: true})
		if be, ok := IsBlocked(err); !ok || be.Code != "matrix_incomplete" {
			t.Fatalf("expected matrix_incomplete when report/studio.json missing, got %v", err)
		}
	})

	t.Run("all on complete matrix removes smoke trials and node-state while keeping summary and report", func(t *testing.T) {
		mxDone := filepath.Join(t.TempDir(), "mx-complete")
		seedMatrixDirFixture(t, mxDone, "complete", true)

		res, err := Run(Options{MatrixDir: mxDone, Scope: ScopeAll, Yes: true})
		if err != nil {
			t.Fatalf("matrix all clean: %v", err)
		}
		if res.RemovedCount != 3 || res.ReclaimedBytes <= 0 {
			t.Fatalf("expected 3 removed dirs (smoke, trials, .node-state), got %+v", res)
		}
		for _, removedName := range []string{"smoke", "trials", matrix.NodeStateDir} {
			if _, err := os.Stat(filepath.Join(mxDone, removedName)); !os.IsNotExist(err) {
				t.Fatalf("expected %s removed, err=%v", removedName, err)
			}
		}
		for _, keptRel := range []string{
			"matrix-summary.json",
			filepath.Join("report", "studio.json"),
			"matrix-plan.json",
			"state.json",
			matrix.MatrixLogFile,
		} {
			if _, err := os.Stat(filepath.Join(mxDone, keptRel)); err != nil {
				t.Fatalf("expected %s preserved: %v", keptRel, err)
			}
		}
	})

	t.Run("rejects active matrix lock", func(t *testing.T) {
		mxLocked := filepath.Join(t.TempDir(), "mx-locked")
		seedMatrixDirFixture(t, mxLocked, "complete", true)
		lk, err := matrix.AcquireOutputLock(mxLocked, 0)
		if err != nil {
			t.Fatalf("AcquireOutputLock: %v", err)
		}
		defer func() { _ = lk.Release() }()

		_, err = Run(Options{MatrixDir: mxLocked, Scope: ScopeAll, Yes: true})
		if be, ok := IsBlocked(err); !ok || be.Code != "matrix_active" {
			t.Fatalf("expected matrix_active, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(mxLocked, "trials")); err != nil {
			t.Fatalf("active matrix lock must prevent deletion: %v", err)
		}
	})
}

func TestCleanWorkspacePreservesSQLiteAssetsAndRefusesSymlink(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	lockPath := filepath.Join(root, "host.lock")
	initFixtureWorkspace(t, ws)
	ticks := mockTicksFn(map[int]int64{6101: 8101, 6102: 8102})

	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	ctx := context.Background()
	if err := wdb.UpsertModelMeta(ctx, store.ModelMetaRow{
		ModelPath: filepath.Join(ws, "models", "qwen", "model.gguf"), SizeBytes: 64, MTimeNS: 100,
		CacheVersion: 3, Format: "gguf", DisplayName: "Qwen", Architecture: "qwen2", MetadataJSON: `{"status":"available"}`,
	}); err != nil {
		t.Fatalf("UpsertModelMeta: %v", err)
	}
	if err := wdb.UpsertEngineMeta(ctx, store.EngineMetaRow{
		DirPath: filepath.Join(ws, "engines", "llama"), StatSig: "sig-1",
		Family: "llama-cpp", Version: "b5000", MetadataJSON: `{"has_receipt":true}`,
	}); err != nil {
		t.Fatalf("UpsertEngineMeta: %v", err)
	}
	if err := wdb.UpsertExclusivity(ctx, store.ExclusivityRecord{Kind: "run", TargetID: "run-1", Status: "exclusive"}); err != nil {
		t.Fatalf("UpsertExclusivity: %v", err)
	}
	if err := wdb.SaveSweep(ctx, store.SweepRow{SweepID: "sw-1", SchemaVersion: 1, State: "done", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z", HeaderJSON: `{}`}, nil); err != nil {
		t.Fatalf("SaveSweep: %v", err)
	}
	if _, err := wdb.AppendTuningLedgerRows(ctx, []store.TuningLedgerRow{{
		Source: "sweep", RunID: "r1", Variant: "base", RecordedAt: "2026-01-01T00:00:00Z",
		Engine: "llama", Family: "llama-cpp", Model: "qwen", Verdict: "pass", EntryJSON: `{}`,
	}}); err != nil {
		t.Fatalf("AppendTuningLedgerRows: %v", err)
	}
	if err := wdb.UpsertContextSpeedTask(ctx, store.ContextSpeedTaskRow{TaskID: "cs-1", State: "done", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z", TaskJSON: `{}`}); err != nil {
		t.Fatalf("UpsertContextSpeedTask: %v", err)
	}
	if err := wdb.Close(); err != nil {
		t.Fatalf("Close wdb: %v", err)
	}

	if _, err := Run(Options{
		Workspace:         ws,
		Scope:             ScopeAll,
		Yes:               true,
		HostLockPath:      lockPath,
		ProcessStartTicks: ticks,
	}); err != nil {
		t.Fatalf("cleanup all: %v", err)
	}

	dbPath := filepath.Join(ws, store.WorkspaceDBFileName)
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("workspace.db must be preserved after ScopeAll clean: %v", err)
	}
	wdb2, err := store.OpenWorkspaceDB(ws, store.OpenOptions{})
	if err != nil {
		t.Fatalf("reopen workspace.db: %v", err)
	}
	defer func() { _ = wdb2.Close() }()

	if n, err := wdb2.CountModels(ctx); err != nil || n != 1 {
		t.Fatalf("protected models count = (%d, %v), want (1, nil)", n, err)
	}
	if n, err := wdb2.CountEngines(ctx); err != nil || n != 1 {
		t.Fatalf("protected engines count = (%d, %v), want (1, nil)", n, err)
	}
	if excl, err := wdb2.ListExclusivity(ctx, store.Budget{}); err != nil || len(excl) != 0 {
		t.Fatalf("exclusivity should be cleared, got len=%d err=%v", len(excl), err)
	}
	if sweeps, err := wdb2.ListSweeps(ctx, store.Budget{}); err != nil || len(sweeps) != 0 {
		t.Fatalf("sweeps should be cleared, got len=%d err=%v", len(sweeps), err)
	}
	if ledger, err := wdb2.ListTuningLedgerRows(ctx, store.Budget{}); err != nil || len(ledger) != 0 {
		t.Fatalf("tuning_ledger should be cleared, got len=%d err=%v", len(ledger), err)
	}
	if tasks, err := wdb2.ListContextSpeedTasks(ctx, store.Budget{}); err != nil || len(tasks) != 0 {
		t.Fatalf("context_speed_tasks should be cleared, got len=%d err=%v", len(tasks), err)
	}

	if runtime.GOOS != "windows" {
		wsSym := filepath.Join(root, "ws-sym")
		initFixtureWorkspace(t, wsSym)
		outside := filepath.Join(root, "outside.db")
		writeCleanupFixture(t, outside, []byte("not-a-db"))
		if err := os.Symlink(outside, filepath.Join(wsSym, store.WorkspaceDBFileName)); err != nil {
			t.Fatal(err)
		}
		_, err := Run(Options{
			Workspace:         wsSym,
			Scope:             ScopeAll,
			Yes:               true,
			HostLockPath:      lockPath,
			ProcessStartTicks: ticks,
		})
		if be, ok := IsBlocked(err); !ok || be.Code != "symlink_refused" {
			t.Fatalf("expected symlink_refused for symlinked workspace.db, got %v", err)
		}
	}
}

func TestCleanWorkspaceProtectsActiveServiceOwnerLogsInWorkspaceDB(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	lockPath := filepath.Join(root, "host.lock")
	writeCleanupFixture(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
	writeCleanupFixture(t, filepath.Join(ws, "logs", "engine-db-active.log"), []byte("active"))
	writeCleanupFixture(t, filepath.Join(ws, "logs", "engine-db-dead.log"), []byte("dead"))
	writeCleanupFixture(t, filepath.Join(ws, "logs", "engine-legacy-active.log"), []byte("legacy"))
	writeCleanupFixture(t, filepath.Join(ws, "logs", "engine-owner.json"), []byte(`{"pid":7102,"start_ticks":9102,"log_file":"engine-legacy-active.log"}`))

	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	if err := wdb.UpsertServiceOwner(ctx, store.ServiceOwnerRow{
		ServiceID: "svc-live",
		IsPrimary: false,
		OwnerJSON: `{"service_id":"svc-live","pid":7101,"start_ticks":9101,"log_file":"engine-db-active.log"}`,
	}); err != nil {
		t.Fatalf("UpsertServiceOwner(live): %v", err)
	}
	if err := wdb.UpsertServiceOwner(ctx, store.ServiceOwnerRow{
		ServiceID: "svc-dead",
		IsPrimary: false,
		OwnerJSON: `{"service_id":"svc-dead","pid":99998,"start_ticks":1,"log_file":"engine-db-dead.log"}`,
	}); err != nil {
		t.Fatalf("UpsertServiceOwner(dead): %v", err)
	}
	if err := wdb.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	ticks := mockTicksFn(map[int]int64{7101: 9101, 7102: 9102})
	if _, err := Run(Options{
		Workspace:         ws,
		Scope:             ScopeAll,
		Yes:               true,
		HostLockPath:      lockPath,
		ProcessStartTicks: ticks,
	}); err != nil {
		t.Fatalf("Run ScopeAll: %v", err)
	}
	for _, kept := range []string{"engine-db-active.log", "engine-legacy-active.log"} {
		if _, err := os.Stat(filepath.Join(ws, "logs", kept)); err != nil {
			t.Fatalf("expected active log %s preserved: %v", kept, err)
		}
	}
	if _, err := os.Stat(filepath.Join(ws, "logs", "engine-db-dead.log")); !os.IsNotExist(err) {
		t.Fatalf("expected dead owner log removed, err=%v", err)
	}
	// Verify service_owners rows survived ScopeAll DB cleanup.
	wdb2, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("reopen workspace.db: %v", err)
	}
	defer func() { _ = wdb2.Close() }()
	rows, err := wdb2.ListServiceOwners(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected service_owners preserved after ScopeAll clean, got %+v err=%v", rows, err)
	}
}
