package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOpenEnforcesLowMemoryPragmasAndPermissions(t *testing.T) {
	dir := t.TempDir()
	dbDir := filepath.Join(dir, "nested-db")
	dbPath := filepath.Join(dbDir, "test.db")

	db, err := Open(dbPath, OpenOptions{RootDir: dir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	ctx := context.Background()

	// Verify Writer PRAGMAs.
	var jMode string
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&jMode); err != nil || !strings.EqualFold(jMode, "wal") {
		t.Fatalf("writer journal_mode = %q err=%v, want wal", jMode, err)
	}
	if db.JournalMode() != "wal" {
		t.Fatalf("db.JournalMode() = %q, want wal", db.JournalMode())
	}

	checkIntPragma := func(pool *sql.DB, name string, want int) {
		t.Helper()
		var got int
		if err := pool.QueryRowContext(ctx, "PRAGMA "+name+";").Scan(&got); err != nil {
			t.Fatalf("PRAGMA %s scan error: %v", name, err)
		}
		if got != want {
			t.Fatalf("PRAGMA %s = %d, want %d", name, got, want)
		}
	}

	// Writer: temp_store=FILE(1), mmap_size=0, cache_size=-1024, wal_autocheckpoint=0,
	// busy_timeout=5000, foreign_keys=1, synchronous=NORMAL(1).
	checkIntPragma(db.Writer, "temp_store", 1)
	checkIntPragma(db.Writer, "mmap_size", 0)
	checkIntPragma(db.Writer, "cache_size", -DefaultWriterCacheKB)
	checkIntPragma(db.Writer, "wal_autocheckpoint", 0)
	checkIntPragma(db.Writer, "busy_timeout", DefaultBusyTimeoutMS)
	checkIntPragma(db.Writer, "foreign_keys", 1)
	checkIntPragma(db.Writer, "synchronous", 1)

	// Reader: mode=ro / query_only=1, temp_store=FILE(1), mmap_size=0, cache_size=-2048,
	// wal_autocheckpoint=0, busy_timeout=5000, foreign_keys=1.
	checkIntPragma(db.Reader, "temp_store", 1)
	checkIntPragma(db.Reader, "mmap_size", 0)
	checkIntPragma(db.Reader, "cache_size", -DefaultReaderCacheKB)
	checkIntPragma(db.Reader, "wal_autocheckpoint", 0)
	checkIntPragma(db.Reader, "busy_timeout", DefaultBusyTimeoutMS)
	checkIntPragma(db.Reader, "foreign_keys", 1)
	checkIntPragma(db.Reader, "query_only", 1)

	// Reader must reject writes.
	if _, err := db.Reader.ExecContext(ctx, "CREATE TABLE should_fail (x INT);"); err == nil {
		t.Fatal("expected read-only Reader pool to reject DDL write")
	}

	// Verify file & newly created parent directory permissions on Unix.
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(dbPath); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("db file mode = %v err=%v, want 0600", info.Mode(), err)
		}
		if info, err := os.Stat(dbDir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("db parent dir mode = %v err=%v, want 0700", info.Mode(), err)
		}
	}

	if err := db.QuickCheck(ctx); err != nil {
		t.Fatalf("QuickCheck: %v", err)
	}
	if err := db.IntegrityCheck(ctx); err != nil {
		t.Fatalf("IntegrityCheck: %v", err)
	}
	if err := db.ShrinkMemory(ctx); err != nil {
		t.Fatalf("ShrinkMemory: %v", err)
	}
	if err := ReleaseMemoryForModel(ctx, db); err != nil {
		t.Fatalf("ReleaseMemoryForModel: %v", err)
	}
}

func TestOpenWALFallbackAndSynchronousFull(t *testing.T) {
	dir := t.TempDir()
	// Without fallback, WAL rejection returns ErrWALUnsupported.
	if _, err := Open(filepath.Join(dir, "fail.db"), OpenOptions{
		RootDir:                 dir,
		forceJournalModeForTest: "delete",
	}); !errors.Is(err, ErrWALUnsupported) {
		t.Fatalf("expected ErrWALUnsupported, got %v", err)
	}

	// With AllowDeleteFallback, falls back cleanly to DELETE and supports SynchronousFull.
	db, err := Open(filepath.Join(dir, "fallback.db"), OpenOptions{
		RootDir:                 dir,
		AllowDeleteFallback:     true,
		SynchronousFull:         true,
		Integrity:               CheckFull,
		forceJournalModeForTest: "delete",
	})
	if err != nil {
		t.Fatalf("Open fallback: %v", err)
	}
	defer func() { _ = db.Close() }()

	if db.JournalMode() != "delete" {
		t.Fatalf("JournalMode = %q, want delete", db.JournalMode())
	}
	var syncMode int
	if err := db.Writer.QueryRowContext(context.Background(), "PRAGMA synchronous;").Scan(&syncMode); err != nil || syncMode != 2 {
		t.Fatalf("synchronous = %d err=%v, want 2 (FULL)", syncMode, err)
	}
}

func TestOpenRejectsSymlinksAndTraversal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privilege on Windows")
	}
	root := t.TempDir()
	outside := t.TempDir()

	// 1. Direct symlink for .db file.
	realTarget := filepath.Join(outside, "real.db")
	if err := os.WriteFile(realTarget, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	symDB := filepath.Join(root, "sym.db")
	if err := os.Symlink(realTarget, symDB); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(symDB, OpenOptions{RootDir: root}); !errors.Is(err, ErrSymlinkRefused) {
		t.Fatalf("expected ErrSymlinkRefused for symlinked db, got %v", err)
	}

	// 2. Symlinked WAL sidecar.
	walSym := filepath.Join(root, "ok.db-wal")
	if err := os.Symlink(realTarget, walSym); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(root, "ok.db"), OpenOptions{RootDir: root}); !errors.Is(err, ErrSymlinkRefused) {
		t.Fatalf("expected ErrSymlinkRefused for symlinked -wal, got %v", err)
	}

	// 3. Symlinked intermediate directory.
	symDir := filepath.Join(root, "sub")
	if err := os.Symlink(outside, symDir); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(symDir, "nested.db"), OpenOptions{RootDir: root}); !errors.Is(err, ErrSymlinkRefused) {
		t.Fatalf("expected ErrSymlinkRefused for symlinked subdir, got %v", err)
	}

	// 4. Path traversal outside RootDir.
	if _, err := Open(filepath.Join(root, "..", "escape.db"), OpenOptions{RootDir: root}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for traversal, got %v", err)
	}
}

func TestWALTruncatesWhenExceeding512KiBAndConcurrentRace(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wal.db")
	// Set a high auto-threshold on WriteTx so we can explicitly observe WAL > 512 KiB
	// and then verify MaybeCheckpoint(ctx, DefaultWALTruncateThresholdBytes) truncates it.
	db, err := Open(dbPath, OpenOptions{
		RootDir:           dir,
		WALThresholdBytes: 64 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE blob_test (id INTEGER PRIMARY KEY, payload TEXT NOT NULL);`)
		return err
	}); err != nil {
		t.Fatalf("create table: %v", err)
	}

	chunk := strings.Repeat("x", 16*1024)
	for i := range 48 {
		if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO blob_test (id, payload) VALUES (?, ?);`, i+1, chunk)
			return err
		}); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}

	walPath := dbPath + "-wal"
	before, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("stat wal before checkpoint: %v", err)
	}
	if before.Size() < DefaultWALTruncateThresholdBytes {
		t.Fatalf("expected WAL >= 512 KiB before checkpoint, got %d bytes", before.Size())
	}

	truncated, err := db.MaybeCheckpoint(ctx, DefaultWALTruncateThresholdBytes)
	if err != nil || !truncated {
		t.Fatalf("MaybeCheckpoint = (%v, %v), want (true, nil)", truncated, err)
	}
	after, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("stat wal after checkpoint: %v", err)
	}
	if after.Size() != 0 {
		t.Fatalf("expected WAL truncated to 0 bytes, got %d bytes", after.Size())
	}

	// Concurrent writers + readers under -race.
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := range 25 {
				id := 1000 + worker*100 + j
				if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, `INSERT INTO blob_test (id, payload) VALUES (?, ?);`, id, fmt.Sprintf("w%d-%d", worker, j))
					return err
				}); err != nil {
					t.Errorf("concurrent write %d: %v", id, err)
					return
				}
			}
		}(g)
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 40 {
				var count int
				if err := db.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM blob_test;`).Scan(&count); err != nil {
					t.Errorf("concurrent read: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	var total int
	if err := db.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM blob_test;`).Scan(&total); err != nil || total != 48+100 {
		t.Fatalf("final row count = %d err=%v, want 148", total, err)
	}
}

func TestWorkspaceDBSchemaCRUDAndClearArtifactsPreservesAssets(t *testing.T) {
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	ctx := context.Background()

	// Verify user_version == WorkspaceSchemaVersion and all required tables exist.
	var uv int
	if err := wdb.DB().Reader.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&uv); err != nil || uv != WorkspaceSchemaVersion {
		t.Fatalf("user_version = %d err=%v, want %d", uv, err, WorkspaceSchemaVersion)
	}
	for _, tbl := range []string{
		"bundles", "engines", "engine_files", "models",
		"batches", "runs", "run_cases", "run_telemetry", "reports", "report_runs",
		"exclusivity_records", "matrix_runs", "matrix_trials",
		"sweeps", "sweep_items", "tuning_ledger", "context_speed_tasks", "diagnostics",
	} {
		var name string
		if err := wdb.DB().Reader.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?;`, tbl).Scan(&name); err != nil || name != tbl {
			t.Fatalf("missing table %q: err=%v", tbl, err)
		}
	}

	// Populate both protected asset rows and transient artifact rows.
	ctxLen := int64(32768)
	if err := wdb.UpsertModelMeta(ctx, ModelMetaRow{
		ModelPath: "/models/qwen.gguf", SizeBytes: 4096, MTimeNS: 123456, CacheVersion: 3,
		DisplayName: "Qwen3", Architecture: "qwen3", ContextLength: &ctxLen,
		TensorCount: 42, HasTensorCount: true, MetadataJSON: `{"general.architecture":"qwen3"}`,
	}); err != nil {
		t.Fatalf("UpsertModelMeta: %v", err)
	}
	if err := wdb.UpsertEngineMeta(ctx, EngineMetaRow{
		DirPath: "/engines/llama", StatSig: "sig-1", Family: "llama-cpp", Version: "b9000", Managed: true,
	}, EngineFileRow{
		FilePath: "/engines/llama/llama-server", RelPath: "llama-server", SizeBytes: 100, MTimeNS: 1, Executable: true,
	}); err != nil {
		t.Fatalf("UpsertEngineMeta: %v", err)
	}
	if err := wdb.UpsertExclusivity(ctx, ExclusivityRecord{Kind: "run", TargetID: "r1", Status: "exclusive"}); err != nil {
		t.Fatalf("UpsertExclusivity: %v", err)
	}
	if err := wdb.SaveSweep(ctx, SweepRow{
		SweepID: "sw1", SchemaVersion: 1, NodeID: "local", State: "running", CreatedAt: "2026-12-01T00:00:00Z", HeaderJSON: `{}`,
	}, []SweepItemRow{{SweepID: "sw1", ItemIndex: 0, Status: "pending", ItemJSON: `{}`}}); err != nil {
		t.Fatalf("SaveSweep: %v", err)
	}
	if ok, err := wdb.UpsertSweepItem(ctx, "sw1", "2026-12-01T00:01:00Z", SweepItemRow{
		SweepID: "sw1", ItemIndex: 0, Status: "done", RunID: "r1", ItemJSON: `{"status":"done"}`,
	}); err != nil || !ok {
		t.Fatalf("UpsertSweepItem = (%v, %v), want (true, nil)", ok, err)
	}
	if n, err := wdb.AppendTuningLedgerRows(ctx, []TuningLedgerRow{
		{Source: "sweep", RunID: "sw1", Variant: "#1", EntryJSON: `{}`},
		{Source: "sweep", RunID: "sw1", Variant: "#1", EntryJSON: `{}`}, // duplicate ignored
	}); err != nil || n != 1 {
		t.Fatalf("AppendTuningLedgerRows = (%d, %v), want (1, nil)", n, err)
	}
	if err := wdb.UpsertContextSpeedTask(ctx, ContextSpeedTaskRow{
		TaskID: "cs1", State: "done", Stage: "done", CreatedAt: "2026-12-01T00:00:00Z", TaskJSON: `{"task_id":"cs1"}`,
	}); err != nil {
		t.Fatalf("UpsertContextSpeedTask: %v", err)
	}
	if err := wdb.SaveContextSpeedResult(ctx, "cs1", `{"read_state":"readable"}`); err != nil {
		t.Fatalf("SaveContextSpeedResult: %v", err)
	}
	if err := wdb.UpsertRun(ctx, RunRecord{RunID: "r1", RunPath: "/results/r1", Status: "done", Sealed: true}); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	if err := wdb.UpsertReport(ctx, ReportRecord{ReportID: "rep1", ReportPath: "/reports/rep1", ModifiedAt: "2026-12-01T00:00:00Z", RunCount: 1, RunIDs: []string{"r1"}}); err != nil {
		t.Fatalf("UpsertReport: %v", err)
	}

	// Verify Budget fail-fast.
	if _, err := wdb.ListExclusivity(ctx, Budget{MaxRows: 1}); err != nil {
		t.Fatalf("ListExclusivity within budget: %v", err)
	}
	if err := wdb.UpsertExclusivity(ctx, ExclusivityRecord{Kind: "run", TargetID: "r2", Status: "external"}); err != nil {
		t.Fatalf("UpsertExclusivity r2: %v", err)
	}
	if _, err := wdb.ListExclusivity(ctx, Budget{MaxRows: 1}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}

	// ClearArtifacts must wipe artifacts while preserving models and engines!
	if err := wdb.ClearArtifacts(ctx); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	if excl, err := wdb.ListExclusivity(ctx, Budget{}); err != nil || len(excl) != 0 {
		t.Fatalf("exclusivity not cleared: len=%d err=%v", len(excl), err)
	}
	if sweeps, err := wdb.ListSweeps(ctx, Budget{}); err != nil || len(sweeps) != 0 {
		t.Fatalf("sweeps not cleared: len=%d err=%v", len(sweeps), err)
	}
	if ledger, err := wdb.ListTuningLedgerRows(ctx, Budget{}); err != nil || len(ledger) != 0 {
		t.Fatalf("tuning_ledger not cleared: len=%d err=%v", len(ledger), err)
	}
	if cs, err := wdb.ListContextSpeedTasks(ctx, Budget{}); err != nil || len(cs) != 0 {
		t.Fatalf("context_speed_tasks not cleared: len=%d err=%v", len(cs), err)
	}
	if m, ok, err := wdb.GetModelMeta(ctx, "/models/qwen.gguf", 4096, 123456, 3); err != nil || !ok || m.Architecture != "qwen3" || !m.HasTensorCount || m.TensorCount != 42 {
		t.Fatalf("model metadata lost on ClearArtifacts: m=%+v ok=%v err=%v", m, ok, err)
	}
	if e, ok, err := wdb.GetEngineMeta(ctx, "/engines/llama", "sig-1"); err != nil || !ok || e.Version != "b9000" {
		t.Fatalf("engine metadata lost on ClearArtifacts: e=%+v ok=%v err=%v", e, ok, err)
	}

	// Close & reopen to verify durability.
	if err := wdb.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	wdb2, err := OpenWorkspaceDB(ws, OpenOptions{})
	if err != nil {
		t.Fatalf("reopen OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb2.Close() }()
	if n, err := wdb2.CountModels(ctx); err != nil || n != 1 {
		t.Fatalf("CountModels after reopen = %d err=%v, want 1", n, err)
	}
	if n, err := wdb2.CountEngines(ctx); err != nil || n != 1 {
		t.Fatalf("CountEngines after reopen = %d err=%v, want 1", n, err)
	}
}

func TestDBCloseKeepsPointersStableForConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "close.db"), OpenOptions{RootDir: dir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if db.Reader == nil || db.Writer == nil {
		t.Fatalf("expected Reader and Writer pointers to stay non-nil after Close")
	}
	var n int
	readErr := db.Reader.QueryRowContext(context.Background(), "SELECT 1;").Scan(&n)
	if readErr == nil || !IsClosedError(readErr) {
		t.Fatalf("expected closed error from Reader after Close, got %v", readErr)
	}
	if err := db.QuickCheck(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed from QuickCheck, got %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("second Close should be idempotent, got %v", err)
	}
}

func TestWorkspaceDBSchemaV3ToV4TelemetryIndexedMigration(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	dbPath := filepath.Join(ws, WorkspaceDBFileName)

	raw, err := Open(dbPath, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("Open raw db: %v", err)
	}
	if err := raw.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, ddl := range [][]string{workspaceSchemaV1DDL, workspaceSchemaV2DDL, workspaceSchemaV3DDL} {
			for _, stmt := range ddl {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return err
				}
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO runs (run_id, run_path, sealed, updated_at)
			VALUES ('legacy-v3-run', '/tmp/legacy-v3-run', 1, '2026-04-01T00:00:00Z');
		`)
		return err
	}); err != nil {
		_ = raw.Close()
		t.Fatalf("seed v3 db: %v", err)
	}
	_ = raw.Close()

	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB migrate v3->v4: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	var ver int
	if err := wdb.DB().Reader.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil || ver != WorkspaceSchemaVersion {
		t.Fatalf("user_version = %d err=%v, want %d", ver, err, WorkspaceSchemaVersion)
	}
	rec, found, err := wdb.GetRun(ctx, "legacy-v3-run")
	if err != nil || !found {
		t.Fatalf("GetRun(legacy-v3-run): found=%v err=%v", found, err)
	}
	if rec.TelemetryIndexed {
		t.Fatalf("expected migrated v3 run row to default telemetry_indexed=false")
	}
}

func TestOpenWorkspaceDBConcurrentFreshWAL(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	ctx := context.Background()
	for round := range 8 {
		ws := filepath.Join(t.TempDir(), fmt.Sprintf("ws-%d", round))
		if err := os.MkdirAll(ws, 0o700); err != nil {
			t.Fatal(err)
		}
		const workers = 8
		start := make(chan struct{})
		errs := make(chan error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
				if err != nil {
					errs <- fmt.Errorf("round %d worker %d open: %w", round, idx, err)
					return
				}
				defer func() { _ = wdb.Close() }()
				if got := wdb.DB().JournalMode(); got != "wal" {
					errs <- fmt.Errorf("round %d worker %d journal_mode=%q, want wal", round, idx, got)
					return
				}
				if err := wdb.SetMeta(ctx, fmt.Sprintf("k-%d", idx), "ok"); err != nil {
					errs <- fmt.Errorf("round %d worker %d SetMeta: %w", round, idx, err)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	}
}

func TestOpenWALBusyRetriesAndDoesNotReportWALUnsupported(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "locked.db")

	// Seed a DELETE-mode DB so PRAGMA journal_mode = WAL requires a SHARED->EXCLUSIVE upgrade.
	raw, err := sql.Open("sqlite", buildSQLiteURI(dbPath, []string{"mode=rwc"}))
	if err != nil {
		t.Fatalf("sql.Open seed: %v", err)
	}
	defer func() { _ = raw.Close() }()
	raw.SetMaxOpenConns(1)
	if _, err := raw.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY); INSERT INTO t VALUES (1);`); err != nil {
		t.Fatalf("seed table: %v", err)
	}

	// 1. Holding a SHARED read lock continuously beyond BusyTimeoutMS must surface SQLITE_BUSY,
	// never ErrWALUnsupported and never fall back to DELETE.
	readTx, err := raw.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("begin read tx: %v", err)
	}
	var count int
	if err := readTx.QueryRowContext(ctx, `SELECT COUNT(*) FROM t;`).Scan(&count); err != nil || count != 1 {
		_ = readTx.Rollback()
		t.Fatalf("read tx query: count=%d err=%v", count, err)
	}
	for _, allowFallback := range []bool{false, true} {
		_, openErr := Open(dbPath, OpenOptions{
			RootDir:             dir,
			AllowDeleteFallback: allowFallback,
			BusyTimeoutMS:       40,
		})
		if openErr == nil {
			_ = readTx.Rollback()
			t.Fatalf("allowFallback=%v: expected busy error while SHARED lock held, got nil", allowFallback)
		}
		if errors.Is(openErr, ErrWALUnsupported) {
			_ = readTx.Rollback()
			t.Fatalf("allowFallback=%v: busy lock must not be reported as ErrWALUnsupported: %v", allowFallback, openErr)
		}
		if !isSQLiteBusyError(openErr) {
			_ = readTx.Rollback()
			t.Fatalf("allowFallback=%v: expected SQLITE_BUSY error, got %v", allowFallback, openErr)
		}
	}
	_ = readTx.Rollback()

	// 2. Holding a RESERVED lock via BEGIN IMMEDIATE forces SQLite to return immediate
	// SQLITE_BUSY without waiting on busy_timeout; releasing it mid-budget proves our
	// explicit retry loop succeeds and restores the configured connection busy_timeout.
	resConn, err := raw.Conn(ctx)
	if err != nil {
		t.Fatalf("raw.Conn: %v", err)
	}
	defer func() { _ = resConn.Close() }()
	if _, err := resConn.ExecContext(ctx, `BEGIN IMMEDIATE;`); err != nil {
		t.Fatalf("BEGIN IMMEDIATE: %v", err)
	}
	doneRelease := make(chan struct{})
	go func() {
		defer close(doneRelease)
		time.Sleep(80 * time.Millisecond)
		_, _ = resConn.ExecContext(context.Background(), `ROLLBACK;`)
	}()
	db, err := Open(dbPath, OpenOptions{
		RootDir:       dir,
		BusyTimeoutMS: 2000,
	})
	<-doneRelease
	if err != nil {
		t.Fatalf("Open after transient RESERVED lock release: %v", err)
	}
	defer func() { _ = db.Close() }()
	if got := db.JournalMode(); got != "wal" {
		t.Fatalf("JournalMode = %q, want wal", got)
	}
	var gotBusy int
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA busy_timeout;").Scan(&gotBusy); err != nil || gotBusy != 2000 {
		t.Fatalf("restored PRAGMA busy_timeout = %d err=%v, want 2000", gotBusy, err)
	}

	// 3. Mid-retry lock escalation (RESERVED -> EXCLUSIVE via cache spill) must stay bounded
	// by BusyTimeoutMS rather than stacking SQLite's internal wait onto elapsed retry time.
	escPath := filepath.Join(dir, "escalate.db")
	escRaw, err := sql.Open("sqlite", buildSQLiteURI(escPath, []string{"mode=rwc"}))
	if err != nil {
		t.Fatalf("sql.Open escalate: %v", err)
	}
	defer func() { _ = escRaw.Close() }()
	escRaw.SetMaxOpenConns(1)
	if _, err := escRaw.ExecContext(ctx, `CREATE TABLE b (v BLOB);`); err != nil {
		t.Fatalf("create b: %v", err)
	}
	writeTx, err := escRaw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin write tx: %v", err)
	}
	defer func() { _ = writeTx.Rollback() }()
	if _, err := writeTx.ExecContext(ctx, `INSERT INTO b VALUES (NULL);`); err != nil {
		t.Fatalf("acquire RESERVED lock: %v", err)
	}
	spillDone := make(chan error, 1)
	go func() {
		time.Sleep(150 * time.Millisecond)
		_, execErr := writeTx.ExecContext(context.Background(), `INSERT INTO b VALUES (zeroblob(4194304));`)
		spillDone <- execErr
	}()
	start := time.Now()
	escDB, escErr := Open(escPath, OpenOptions{
		RootDir:             dir,
		AllowDeleteFallback: true,
		BusyTimeoutMS:       350,
	})
	elapsed := time.Since(start)
	if escDB != nil {
		_ = escDB.Close()
	}
	if spillErr := <-spillDone; spillErr != nil {
		t.Fatalf("spill write: %v", spillErr)
	}
	if escErr == nil {
		t.Fatalf("expected busy error on locked escalate.db, got nil (elapsed=%v)", elapsed)
	}
	if errors.Is(escErr, ErrWALUnsupported) {
		t.Fatalf("lock escalation must not report ErrWALUnsupported: %v", escErr)
	}
	if !isSQLiteBusyError(escErr) {
		t.Fatalf("expected SQLITE_BUSY after budget exhaustion, got %v", escErr)
	}
	if elapsed > 480*time.Millisecond {
		t.Fatalf("Open exceeded BusyTimeoutMS=350ms budget: elapsed=%v err=%v", elapsed, escErr)
	}
}
