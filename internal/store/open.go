package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	// DefaultBusyTimeoutMS is the default SQLite busy_timeout in milliseconds.
	DefaultBusyTimeoutMS = 5000
	// DefaultWriterCacheKB caps the single writer connection page cache at 1 MiB.
	DefaultWriterCacheKB = 1024
	// DefaultReaderCacheKB caps each reader connection page cache at 2 MiB.
	DefaultReaderCacheKB = 2048
	// DefaultReaderMaxConns caps the reader pool size to keep unified memory footprint small.
	DefaultReaderMaxConns = 4
	// DefaultReaderMaxIdleConns limits idle reader connections retained between queries.
	DefaultReaderMaxIdleConns = 1
	// DefaultWALTruncateThresholdBytes triggers small-step WAL truncation at 512 KiB.
	DefaultWALTruncateThresholdBytes int64 = 512 * 1024
)

// IntegrityMode controls the startup integrity check executed during Open.
type IntegrityMode int

const (
	// CheckQuick executes PRAGMA quick_check(1) on open (default).
	CheckQuick IntegrityMode = iota
	// CheckFull executes PRAGMA integrity_check(1) on open.
	CheckFull
	// CheckNone skips startup integrity check.
	CheckNone
)

// OpenOptions configures low-memory SQLite opening and lifecycle behavior.
type OpenOptions struct {
	// RootDir optionally constrains dbPath so it must stay within RootDir without symlinks.
	RootDir string
	// AllowDeleteFallback allows falling back from WAL to DELETE journal mode when the
	// underlying filesystem (e.g. NFS/SMB) rejects WAL. Only enable for low-frequency metadata DBs.
	AllowDeleteFallback bool
	// SynchronousFull sets PRAGMA synchronous=FULL instead of NORMAL.
	SynchronousFull bool
	// BusyTimeoutMS overrides DefaultBusyTimeoutMS when > 0.
	BusyTimeoutMS int
	// WriterCacheKB overrides DefaultWriterCacheKB when > 0 (stored as negative KiB PRAGMA).
	WriterCacheKB int
	// ReaderCacheKB overrides DefaultReaderCacheKB when > 0 (stored as negative KiB PRAGMA).
	ReaderCacheKB int
	// ReaderMaxConns overrides DefaultReaderMaxConns when > 0.
	ReaderMaxConns int
	// WALThresholdBytes overrides DefaultWALTruncateThresholdBytes when > 0.
	WALThresholdBytes int64
	// Integrity controls startup PRAGMA quick_check / integrity_check.
	Integrity IntegrityMode
	// forceJournalModeForTest is used only by internal tests to simulate WAL rejection.
	forceJournalModeForTest string
}

// DB wraps a read/write-separated low-memory SQLite connection pair.
type DB struct {
	Writer *sql.DB
	Reader *sql.DB

	path              string
	journalMode       string
	walThresholdBytes int64
	readerIdleConns   int

	mu           sync.RWMutex
	checkpointMu sync.Mutex
	closed       bool
}

// Open opens dbPath with separated Writer (single conn, BEGIN IMMEDIATE) and Reader (mode=ro)
// pools enforcing InferYard's low-memory PRAGMA contract.
func Open(dbPath string, opts OpenOptions) (*DB, error) {
	absPath, err := validateDBPath(dbPath, opts.RootDir)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(absPath)
	_, parentErr := os.Lstat(parent)
	parentExisted := parentErr == nil
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("store: mkdir %s: %w", parent, err)
	}
	if !parentExisted && runtime.GOOS != "windows" {
		_ = os.Chmod(parent, 0o700)
	}

	busyMS := opts.BusyTimeoutMS
	if busyMS <= 0 {
		busyMS = DefaultBusyTimeoutMS
	}
	writerKB := opts.WriterCacheKB
	if writerKB <= 0 {
		writerKB = DefaultWriterCacheKB
	}
	readerKB := opts.ReaderCacheKB
	if readerKB <= 0 {
		readerKB = DefaultReaderCacheKB
	}
	readerMax := opts.ReaderMaxConns
	if readerMax <= 0 {
		readerMax = DefaultReaderMaxConns
	}
	walThresh := opts.WALThresholdBytes
	if walThresh <= 0 {
		walThresh = DefaultWALTruncateThresholdBytes
	}
	syncMode := "NORMAL"
	if opts.SynchronousFull {
		syncMode = "FULL"
	}

	writerURI := buildSQLiteURI(absPath, []string{
		"mode=rwc",
		"_txlock=immediate",
		fmt.Sprintf("_busy_timeout=%d", busyMS),
		"_foreign_keys=on",
		"_synchronous=" + syncMode,
		"_pragma=temp_store=FILE",
		"_pragma=mmap_size=0",
		fmt.Sprintf("_pragma=cache_size=-%d", writerKB),
		"_pragma=wal_autocheckpoint=0",
	})
	writer, err := sql.Open("sqlite", writerURI)
	if err != nil {
		return nil, fmt.Errorf("store: open writer %s: %w", absPath, err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	writer.SetConnMaxLifetime(0)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	jMode, err := configureJournalMode(ctx, writer, absPath, opts, busyMS)
	if err != nil {
		_ = writer.Close()
		return nil, err
	}

	// Ensure the DB file exists on disk with 0600 permissions before opening mode=ro Reader.
	if err := writer.PingContext(ctx); err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("store: ping writer: %w", err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(absPath, 0o600)
		for _, sidecar := range []string{absPath + "-wal", absPath + "-shm"} {
			if _, statErr := os.Lstat(sidecar); statErr == nil {
				_ = os.Chmod(sidecar, 0o600)
			}
		}
	}

	if err := runStartupIntegrityCheck(ctx, writer, opts.Integrity); err != nil {
		_ = writer.Close()
		return nil, err
	}

	readerURI := buildSQLiteURI(absPath, []string{
		"mode=ro",
		fmt.Sprintf("_busy_timeout=%d", busyMS),
		"_foreign_keys=on",
		"_pragma=temp_store=FILE",
		"_pragma=mmap_size=0",
		fmt.Sprintf("_pragma=cache_size=-%d", readerKB),
		"_pragma=wal_autocheckpoint=0",
		"_query_only=on",
	})
	reader, err := sql.Open("sqlite", readerURI)
	if err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("store: open reader %s: %w", absPath, err)
	}
	readerIdle := min(DefaultReaderMaxIdleConns, readerMax)
	reader.SetMaxOpenConns(readerMax)
	reader.SetMaxIdleConns(readerIdle)
	reader.SetConnMaxIdleTime(30 * time.Second)
	reader.SetConnMaxLifetime(0)

	if err := reader.PingContext(ctx); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return nil, fmt.Errorf("store: ping reader: %w", err)
	}

	return &DB{
		Writer:            writer,
		Reader:            reader,
		path:              absPath,
		journalMode:       jMode,
		walThresholdBytes: walThresh,
		readerIdleConns:   readerIdle,
	}, nil
}

func isSQLiteBusyError(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	primary := se.Code() & 0xff
	return primary == sqlite3.SQLITE_BUSY || primary == sqlite3.SQLITE_LOCKED
}

// queryJournalMode executes a journal_mode PRAGMA with bounded jittered retry on transient
// SQLITE_BUSY / SQLITE_LOCKED errors within a single shared deadline (earlier of ctx and
// busyMS). SQLite skips busy_timeout during SHARED->EXCLUSIVE and RESERVED upgrades (such as
// concurrent fresh WAL opens), while tightening PRAGMA busy_timeout to the remaining budget on
// retries prevents SQLite's internal wait from stacking past BusyTimeoutMS while preserving
// SQLITE_BUSY error identity.
func queryJournalMode(ctx context.Context, writer *sql.DB, stmt string, busyMS int) (mode string, retErr error) {
	busyBudget := time.Duration(busyMS) * time.Millisecond
	deadline := time.Now().Add(busyBudget)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	conn, err := writer.Conn(ctx)
	if err != nil {
		return "", err
	}
	adjustedTimeout := false
	defer func() {
		if adjustedTimeout {
			restoreCtx, restoreCancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			_, restoreErr := conn.ExecContext(restoreCtx, fmt.Sprintf("PRAGMA busy_timeout = %d;", busyMS))
			restoreCancel()
			if restoreErr != nil {
				// Discard the connection so a lowered busy_timeout never leaks back into the pool.
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
				wrapErr := fmt.Errorf("store: restore busy_timeout=%d: %w", busyMS, restoreErr)
				if retErr == nil {
					mode = ""
					retErr = wrapErr
				} else {
					retErr = errors.Join(retErr, wrapErr)
				}
			}
		}
		_ = conn.Close()
	}()

	backoff := 5 * time.Millisecond
	var lastBusyErr error
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if lastBusyErr != nil {
				return "", lastBusyErr
			}
			return "", context.DeadlineExceeded
		}
		if attempt > 0 || remaining < busyBudget {
			remMS := max(int(remaining/time.Millisecond), 1)
			if remMS < busyMS {
				if _, pErr := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d;", remMS)); pErr == nil {
					adjustedTimeout = true
				}
			}
		}

		var mode string
		err := conn.QueryRowContext(ctx, stmt).Scan(&mode)
		if err == nil {
			return mode, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if !isSQLiteBusyError(err) {
			return "", err
		}
		lastBusyErr = err

		remaining = time.Until(deadline)
		if remaining <= 0 {
			return "", lastBusyErr
		}
		wait := min(backoff+time.Duration(rand.IntN(5))*time.Millisecond, remaining)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, 50*time.Millisecond)
	}
}

func configureJournalMode(ctx context.Context, writer *sql.DB, absPath string, opts OpenOptions, busyMS int) (string, error) {
	var mode string
	var err error
	if opts.forceJournalModeForTest != "" {
		mode = opts.forceJournalModeForTest
	} else {
		mode, err = queryJournalMode(ctx, writer, "PRAGMA journal_mode = WAL;", busyMS)
	}
	if err == nil && strings.EqualFold(mode, "wal") {
		return "wal", nil
	}
	if err != nil && (isSQLiteBusyError(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil) {
		return "", fmt.Errorf("store: configure journal_mode=WAL (%s): %w", absPath, err)
	}
	if !opts.AllowDeleteFallback {
		if err != nil {
			return "", fmt.Errorf("%w (%s): %v", ErrWALUnsupported, absPath, err)
		}
		return "", fmt.Errorf("%w (%s): got mode %q", ErrWALUnsupported, absPath, mode)
	}
	fallback, fbErr := queryJournalMode(ctx, writer, "PRAGMA journal_mode = DELETE;", busyMS)
	if fbErr != nil {
		return "", fmt.Errorf("store: fallback journal_mode=DELETE failed: %w", fbErr)
	}
	return strings.ToLower(fallback), nil
}

func runStartupIntegrityCheck(ctx context.Context, db *sql.DB, mode IntegrityMode) error {
	switch mode {
	case CheckNone:
		return nil
	case CheckFull:
		return checkPragmaOK(ctx, db, "PRAGMA integrity_check(1);")
	default:
		return checkPragmaOK(ctx, db, "PRAGMA quick_check(1);")
	}
}

func checkPragmaOK(ctx context.Context, db *sql.DB, stmt string) error {
	var res string
	if err := db.QueryRowContext(ctx, stmt).Scan(&res); err != nil {
		return fmt.Errorf("%w: %v", ErrIntegrityFailed, err)
	}
	if !strings.EqualFold(strings.TrimSpace(res), "ok") {
		return fmt.Errorf("%w: %s", ErrIntegrityFailed, res)
	}
	return nil
}

// Path returns the cleaned absolute filesystem path of this database.
func (d *DB) Path() string {
	if d == nil {
		return ""
	}
	return d.path
}

// JournalMode returns the active SQLite journal mode ("wal" or "delete").
func (d *DB) JournalMode() string {
	if d == nil {
		return ""
	}
	return d.journalMode
}

// QuickCheck runs PRAGMA quick_check(1) on the database.
func (d *DB) QuickCheck(ctx context.Context) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || d.Writer == nil {
		return ErrClosed
	}
	return checkPragmaOK(ctx, d.Writer, "PRAGMA quick_check(1);")
}

// IntegrityCheck runs PRAGMA integrity_check(1) on the database.
func (d *DB) IntegrityCheck(ctx context.Context) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || d.Writer == nil {
		return ErrClosed
	}
	return checkPragmaOK(ctx, d.Writer, "PRAGMA integrity_check(1);")
}

// WriteTx runs fn inside a BEGIN IMMEDIATE write transaction (enforced by _txlock=immediate)
// and triggers bounded WAL truncation after commit when the WAL exceeds the threshold.
func (d *DB) WriteTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if d == nil {
		return ErrClosed
	}
	d.mu.RLock()
	if d.closed || d.Writer == nil {
		d.mu.RUnlock()
		return ErrClosed
	}
	tx, err := d.Writer.BeginTx(ctx, nil)
	if err != nil {
		d.mu.RUnlock()
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
		d.mu.RUnlock()
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	// Run post-commit WAL check after releasing tx (still under RLock to prevent Close race).
	_, _ = d.maybeCheckpointLocked(ctx, d.walThresholdBytes)
	return nil
}

// CheckpointTruncate executes PRAGMA wal_checkpoint(TRUNCATE) on Writer.
func (d *DB) CheckpointTruncate(ctx context.Context) (busy, logFrames, checkpointed int, err error) {
	if d == nil {
		return 0, 0, 0, ErrClosed
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || d.Writer == nil {
		return 0, 0, 0, ErrClosed
	}
	return d.checkpointTruncateLocked(ctx)
}

func (d *DB) checkpointTruncateLocked(ctx context.Context) (busy, logFrames, checkpointed int, err error) {
	if d.journalMode != "wal" {
		return 0, 0, 0, nil
	}
	d.checkpointMu.Lock()
	defer d.checkpointMu.Unlock()
	err = d.Writer.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&busy, &logFrames, &checkpointed)
	return busy, logFrames, checkpointed, err
}

// MaybeCheckpoint truncates the WAL file when its on-disk size meets or exceeds walThresholdBytes
// (defaulting to DefaultWALTruncateThresholdBytes = 512 KiB when <= 0).
func (d *DB) MaybeCheckpoint(ctx context.Context, walThresholdBytes int64) (bool, error) {
	if d == nil {
		return false, ErrClosed
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || d.Writer == nil {
		return false, ErrClosed
	}
	return d.maybeCheckpointLocked(ctx, walThresholdBytes)
}

func (d *DB) maybeCheckpointLocked(ctx context.Context, walThresholdBytes int64) (bool, error) {
	if d.journalMode != "wal" {
		return false, nil
	}
	if walThresholdBytes <= 0 {
		walThresholdBytes = d.walThresholdBytes
		if walThresholdBytes <= 0 {
			walThresholdBytes = DefaultWALTruncateThresholdBytes
		}
	}
	info, err := os.Stat(d.path + "-wal")
	if err != nil || info.Size() < walThresholdBytes {
		return false, nil
	}
	_, _, _, err = d.checkpointTruncateLocked(ctx)
	return err == nil, err
}

// ShrinkMemory executes PRAGMA shrink_memory on Writer and drops idle Reader cache pages.
func (d *DB) ShrinkMemory(ctx context.Context) error {
	if d == nil {
		return ErrClosed
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || d.Writer == nil {
		return ErrClosed
	}
	if _, err := d.Writer.ExecContext(ctx, "PRAGMA shrink_memory;"); err != nil {
		return err
	}
	if d.Reader != nil {
		_, _ = d.Reader.ExecContext(ctx, "PRAGMA shrink_memory;")
		d.Reader.SetMaxIdleConns(0)
		d.Reader.SetMaxIdleConns(d.readerIdleConns)
	}
	return nil
}

// ReleaseMemoryForModel performs cold-boundary WAL truncation and SQLite memory shrink
// so unified memory is freed before loading large LLM weights.
func (d *DB) ReleaseMemoryForModel(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || d.Writer == nil {
		return nil
	}
	if d.Reader != nil {
		_, _ = d.Reader.ExecContext(ctx, "PRAGMA shrink_memory;")
		d.Reader.SetMaxIdleConns(0)
		d.Reader.SetMaxIdleConns(d.readerIdleConns)
	}
	_, _, _, cpErr := d.checkpointTruncateLocked(ctx)
	_, shrinkErr := d.Writer.ExecContext(ctx, "PRAGMA shrink_memory;")
	if cpErr != nil {
		return cpErr
	}
	return shrinkErr
}

// Close closes Reader first so no read mark blocks WAL truncation, checkpoints WAL,
// shrinks writer memory, and closes Writer cleanly (safe for Windows t.TempDir cleanup).
func (d *DB) Close() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true

	var firstErr error
	if d.Reader != nil {
		if err := d.Reader.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if d.Writer != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if conn, err := d.Writer.Conn(closeCtx); err == nil {
			// Avoid holding WAL_WRITE_LOCK while waiting on concurrent readers during Close:
			// zero busy_timeout lets TRUNCATE succeed immediately on the last handle, and
			// fall back to non-blocking PASSIVE without starving live writers otherwise.
			_, _ = conn.ExecContext(closeCtx, "PRAGMA busy_timeout = 0;")
			if d.journalMode == "wal" {
				var busy, logFrames, checkpointed int
				cpErr := conn.QueryRowContext(closeCtx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&busy, &logFrames, &checkpointed)
				if cpErr != nil || busy != 0 {
					_, _ = conn.ExecContext(closeCtx, "PRAGMA wal_checkpoint(PASSIVE);")
				}
			}
			_, _ = conn.ExecContext(closeCtx, "PRAGMA shrink_memory;")
			_ = conn.Close()
		}
		cancel()
		if err := d.Writer.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
