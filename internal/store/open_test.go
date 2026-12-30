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

func TestOpenPragmasPermissionsAndClose(t *testing.T) {
	dir := t.TempDir()
	dbDir := filepath.Join(dir, "nested-db")
	dbPath := filepath.Join(dbDir, "test.db")
	db, err := Open(dbPath, OpenOptions{RootDir: dir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()

	var jMode string
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&jMode); err != nil || !strings.EqualFold(jMode, "wal") {
		t.Fatalf("journal_mode = %q err=%v, want wal", jMode, err)
	}
	checkPragma := func(pool *sql.DB, name string, want int) {
		t.Helper()
		var got int
		if err := pool.QueryRowContext(ctx, "PRAGMA "+name+";").Scan(&got); err != nil || got != want {
			t.Fatalf("PRAGMA %s = %d (err=%v), want %d", name, got, err, want)
		}
	}
	for _, tc := range []struct {
		pool *sql.DB
		name string
		want int
	}{
		{db.Writer, "temp_store", 1}, {db.Writer, "mmap_size", 0}, {db.Writer, "cache_size", -DefaultWriterCacheKB},
		{db.Writer, "wal_autocheckpoint", 0}, {db.Writer, "busy_timeout", DefaultBusyTimeoutMS},
		{db.Writer, "foreign_keys", 1}, {db.Writer, "synchronous", 1},
		{db.Reader, "temp_store", 1}, {db.Reader, "mmap_size", 0}, {db.Reader, "cache_size", -DefaultReaderCacheKB},
		{db.Reader, "wal_autocheckpoint", 0}, {db.Reader, "busy_timeout", DefaultBusyTimeoutMS},
		{db.Reader, "foreign_keys", 1}, {db.Reader, "query_only", 1},
	} {
		checkPragma(tc.pool, tc.name, tc.want)
	}
	if _, err := db.Reader.ExecContext(ctx, "CREATE TABLE fail (x INT);"); err == nil {
		t.Fatal("expected read-only Reader pool to reject DDL write")
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(dbPath); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("db file mode = %v err=%v, want 0600", info.Mode(), err)
		}
		if info, err := os.Stat(dbDir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("db parent dir mode = %v err=%v, want 0700", info.Mode(), err)
		}
	}
	if err := db.IntegrityCheck(ctx); err != nil {
		t.Fatalf("IntegrityCheck: %v", err)
	}
	if err := ReleaseMemoryForModel(ctx, db); err != nil {
		t.Fatalf("ReleaseMemoryForModel: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if db.Reader == nil || db.Writer == nil {
		t.Fatal("expected Reader and Writer pointers to stay non-nil after Close")
	}
	var n int
	if err := db.Reader.QueryRowContext(ctx, "SELECT 1;").Scan(&n); !IsClosedError(err) {
		t.Fatalf("expected closed error from Reader after Close, got %v", err)
	}
	if err := db.IntegrityCheck(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed, got %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("second Close should be idempotent, got %v", err)
	}
}

func TestOpenWALFallbackAndSymlinkRejection(t *testing.T) {
	dir := t.TempDir()
	if _, err := Open(filepath.Join(dir, "fail.db"), OpenOptions{RootDir: dir, forceJournalModeForTest: "delete"}); !errors.Is(err, ErrWALUnsupported) {
		t.Fatalf("expected ErrWALUnsupported, got %v", err)
	}
	db, err := Open(filepath.Join(dir, "fb.db"), OpenOptions{
		RootDir: dir, AllowDeleteFallback: true, SynchronousFull: true, Integrity: CheckFull, forceJournalModeForTest: "delete",
	})
	if err != nil {
		t.Fatalf("Open fallback: %v", err)
	}
	var syncMode int
	if err := db.Writer.QueryRowContext(context.Background(), "PRAGMA synchronous;").Scan(&syncMode); err != nil || syncMode != 2 || db.journalMode != "delete" {
		t.Fatalf("fallback mode=%q sync=%d err=%v", db.journalMode, syncMode, err)
	}
	_ = db.Close()

	if runtime.GOOS == "windows" {
		return
	}
	root, outside := t.TempDir(), t.TempDir()
	realTarget := filepath.Join(outside, "real.db")
	if err := os.WriteFile(realTarget, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		prep func() string
		want error
	}{
		{"symlink_db", func() string { p := filepath.Join(root, "sym.db"); _ = os.Symlink(realTarget, p); return p }, ErrSymlinkRefused},
		{"symlink_wal", func() string {
			_ = os.Symlink(realTarget, filepath.Join(root, "ok.db-wal"))
			return filepath.Join(root, "ok.db")
		}, ErrSymlinkRefused},
		{"symlink_dir", func() string {
			s := filepath.Join(root, "sub")
			_ = os.Symlink(outside, s)
			return filepath.Join(s, "n.db")
		}, ErrSymlinkRefused},
		{"traversal", func() string { return filepath.Join(root, "..", "escape.db") }, ErrInvalidPath},
	} {
		if _, err := Open(tc.prep(), OpenOptions{RootDir: root}); !errors.Is(err, tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestWALTruncationAndConcurrentRace(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in -short mode")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wal.db")
	db, err := Open(dbPath, OpenOptions{RootDir: dir, WALThresholdBytes: 64 << 20})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE blob_test (id INTEGER PRIMARY KEY, payload TEXT NOT NULL);`)
		return err
	}); err != nil {
		t.Fatal(err)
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
	if info, err := os.Stat(walPath); err != nil || info.Size() < DefaultWALTruncateThresholdBytes {
		t.Fatalf("expected WAL >= 512 KiB before checkpoint, err=%v", err)
	}
	var truncated bool
	if err := db.withOpenRLock(func() error {
		var e error
		truncated, e = db.maybeCheckpointLocked(ctx, DefaultWALTruncateThresholdBytes)
		return e
	}); err != nil || !truncated {
		t.Fatalf("checkpoint = (%v, %v), want (true, nil)", truncated, err)
	}
	if info, err := os.Stat(walPath); err != nil || info.Size() != 0 {
		t.Fatalf("expected WAL truncated to 0, size=%d err=%v", info.Size(), err)
	}

	var wg sync.WaitGroup
	for w := range 4 {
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
		}(w)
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
	if err := db.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM blob_test;`).Scan(&total); err != nil || total != 148 {
		t.Fatalf("final count = %d err=%v, want 148", total, err)
	}
}

func TestCloseDoesNotStarveConcurrentWriterWhileReaderOpen(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	readerDB, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readerDB.Close() }()
	if err := readerDB.SetMeta(ctx, "seed", "v1"); err != nil {
		t.Fatal(err)
	}
	readTx, err := readerDB.DB().Reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readTx.Rollback() }()
	var seed string
	if err := readTx.QueryRowContext(ctx, `SELECT value FROM meta_kv WHERE key = 'seed';`).Scan(&seed); err != nil {
		t.Fatal(err)
	}

	closingDB, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, BusyTimeoutMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	writerDB, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, BusyTimeoutMS: 300})
	if err != nil {
		_ = closingDB.Close()
		t.Fatal(err)
	}
	defer func() { _ = writerDB.Close() }()
	if err := closingDB.SetMeta(ctx, "k", "v"); err != nil {
		_ = closingDB.Close()
		t.Fatal(err)
	}

	closeReady := make(chan struct{})
	closeStart := make(chan struct{})
	closeDone := make(chan error, 1)
	go func() {
		close(closeReady)
		<-closeStart
		closeDone <- closingDB.Close()
	}()
	<-closeReady
	start := time.Now()
	close(closeStart)
	var writeErr error
	writes := 0
	for {
		if err := writerDB.SetMeta(ctx, "concurrent", fmt.Sprintf("ok-%d", writes)); err != nil {
			writeErr = err
			break
		}
		writes++
		select {
		case closeErr := <-closeDone:
			elapsed := time.Since(start)
			if closeErr != nil || writeErr != nil || elapsed > 500*time.Millisecond {
				t.Fatalf("Close/write starved: closeErr=%v writeErr=%v elapsed=%v writes=%d", closeErr, writeErr, elapsed, writes)
			}
			return
		default:
		}
	}
	closeErr := <-closeDone
	elapsed := time.Since(start)
	t.Fatalf("Close/write starved: closeErr=%v writeErr=%v elapsed=%v writes=%d", closeErr, writeErr, elapsed, writes)
}

func TestOpenWALConcurrentAndBusyRetries(t *testing.T) {
	ctx := context.Background()
	ws := filepath.Join(t.TempDir(), "conc")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	const workers = 6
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
				errs <- err
				return
			}
			defer func() { _ = wdb.Close() }()
			if wdb.DB().journalMode != "wal" {
				errs <- fmt.Errorf("worker %d mode=%q", idx, wdb.DB().journalMode)
				return
			}
			if err := wdb.SetMeta(ctx, fmt.Sprintf("k-%d", idx), "ok"); err != nil {
				errs <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "locked.db")
	raw, err := sql.Open("sqlite", buildSQLiteURI(dbPath, []string{"mode=rwc"}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	raw.SetMaxOpenConns(1)
	if _, err := raw.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY); INSERT INTO t VALUES (1);`); err != nil {
		t.Fatal(err)
	}
	readTx, err := raw.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	var c int
	_ = readTx.QueryRowContext(ctx, `SELECT COUNT(*) FROM t;`).Scan(&c)
	if _, openErr := Open(dbPath, OpenOptions{RootDir: dir, AllowDeleteFallback: true, BusyTimeoutMS: 50}); openErr == nil || errors.Is(openErr, ErrWALUnsupported) || !isSQLiteBusyError(openErr) {
		_ = readTx.Rollback()
		t.Fatalf("expected SQLITE_BUSY while SHARED lock held, got %v", openErr)
	}
	_ = readTx.Rollback()

	conn, err := raw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE;`); err != nil {
		t.Fatal(err)
	}
	openStarted := make(chan struct{})
	type openOutcome struct {
		db  *DB
		err error
	}
	openDone := make(chan openOutcome, 1)
	go func() {
		close(openStarted)
		opened, openErr := Open(dbPath, OpenOptions{RootDir: dir, BusyTimeoutMS: 2000})
		openDone <- openOutcome{db: opened, err: openErr}
	}()
	<-openStarted
	holdTimer := time.NewTimer(25 * time.Millisecond)
	select {
	case res := <-openDone:
		holdTimer.Stop()
		if res.db != nil {
			_ = res.db.Close()
		}
		t.Fatalf("Open returned before RESERVED lock released: err=%v", res.err)
	case <-holdTimer.C:
	}
	if _, err := conn.ExecContext(ctx, `ROLLBACK;`); err != nil {
		t.Fatal(err)
	}
	var db *DB
	select {
	case res := <-openDone:
		db, err = res.db, res.err
	case <-time.After(5 * time.Second):
		t.Fatal("Open did not complete after RESERVED lock released")
	}
	if err != nil {
		t.Fatalf("Open after transient RESERVED lock: %v", err)
	}
	defer func() { _ = db.Close() }()
	var gotBusy int
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA busy_timeout;").Scan(&gotBusy); err != nil || gotBusy != 2000 {
		t.Fatalf("restored busy_timeout = %d (err=%v), want 2000", gotBusy, err)
	}
}
