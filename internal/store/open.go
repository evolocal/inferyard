package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	DefaultBusyTimeoutMS                   = 5000
	DefaultWriterCacheKB                   = 1024
	DefaultReaderCacheKB                   = 2048
	DefaultReaderMaxConns                  = 4
	DefaultReaderMaxIdleConns              = 1
	DefaultWALTruncateThresholdBytes int64 = 512 * 1024
)

var (
	ErrInvalidPath     = errors.New("store: invalid database path")
	ErrSymlinkRefused  = errors.New("store: symlink path refused")
	ErrWALUnsupported  = errors.New("store: WAL journal mode unsupported on filesystem")
	ErrIntegrityFailed = errors.New("store: database integrity check failed")
	ErrBudgetExceeded  = errors.New("store: query budget exceeded")
	ErrClosed          = errors.New("store: database is closed")
)

func IsClosedError(err error) bool {
	return err != nil && (errors.Is(err, ErrClosed) || strings.Contains(err.Error(), "sql: database is closed"))
}

type Budget struct {
	MaxRows  int
	MaxBytes int64
}

type budgetCounter struct {
	limit Budget
	rows  int
	bytes int64
}

func (b *budgetCounter) add(approxBytes int64) error {
	b.rows++
	if approxBytes > 0 {
		b.bytes += approxBytes
	}
	if b.limit.MaxRows > 0 && b.rows > b.limit.MaxRows {
		return fmt.Errorf("%w: rows %d > max %d", ErrBudgetExceeded, b.rows, b.limit.MaxRows)
	}
	if b.limit.MaxBytes > 0 && b.bytes > b.limit.MaxBytes {
		return fmt.Errorf("%w: bytes %d > max %d", ErrBudgetExceeded, b.bytes, b.limit.MaxBytes)
	}
	return nil
}

type IntegrityMode int

const (
	CheckQuick IntegrityMode = iota
	CheckFull
	CheckNone
)

type OpenOptions struct {
	RootDir                 string
	AllowDeleteFallback     bool
	SynchronousFull         bool
	BusyTimeoutMS           int
	WriterCacheKB           int
	ReaderCacheKB           int
	ReaderMaxConns          int
	WALThresholdBytes       int64
	Integrity               IntegrityMode
	PageSize                int
	forceJournalModeForTest string
}

type DB struct {
	Writer            *sql.DB
	Reader            *sql.DB
	path              string
	journalMode       string
	walThresholdBytes int64
	readerIdleConns   int
	mu                sync.RWMutex
	checkpointMu      sync.Mutex
	closed            bool
}

func posOr(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

func Open(dbPath string, opts OpenOptions) (*DB, error) {
	absPath, err := validateDBPath(dbPath, opts.RootDir)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(absPath)
	_, parentErr := os.Lstat(parent)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("store: mkdir %s: %w", parent, err)
	}
	if parentErr != nil && runtime.GOOS != "windows" {
		_ = os.Chmod(parent, 0o700)
	}

	busyMS := posOr(opts.BusyTimeoutMS, DefaultBusyTimeoutMS)
	writerKB := posOr(opts.WriterCacheKB, DefaultWriterCacheKB)
	readerKB := posOr(opts.ReaderCacheKB, DefaultReaderCacheKB)
	readerMax := posOr(opts.ReaderMaxConns, DefaultReaderMaxConns)
	walThresh := opts.WALThresholdBytes
	if walThresh <= 0 {
		walThresh = DefaultWALTruncateThresholdBytes
	}
	syncMode := "NORMAL"
	if opts.SynchronousFull {
		syncMode = "FULL"
	}

	common := []string{
		fmt.Sprintf("_busy_timeout=%d", busyMS), "_foreign_keys=on",
		"_pragma=temp_store=FILE", "_pragma=mmap_size=0", "_pragma=wal_autocheckpoint=0",
	}
	freshInfo, freshErr := os.Stat(absPath)
	freshDB := freshErr != nil || freshInfo.Size() == 0
	writer, err := sql.Open("sqlite", buildSQLiteURI(absPath, append([]string{
		"mode=rwc", "_txlock=immediate", "_synchronous=" + syncMode, fmt.Sprintf("_pragma=cache_size=-%d", writerKB),
	}, common...)))
	if err != nil {
		return nil, fmt.Errorf("store: open writer %s: %w", absPath, err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	writer.SetConnMaxLifetime(0)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if freshDB && opts.PageSize > 0 {
		_, _ = writer.ExecContext(ctx, fmt.Sprintf("PRAGMA page_size = %d;", opts.PageSize))
		_, _ = writer.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL;")
	}
	jMode, err := configureJournalMode(ctx, writer, absPath, opts, busyMS)
	if err == nil {
		err = writer.PingContext(ctx)
	}
	if err == nil && opts.Integrity != CheckNone {
		stmt := "PRAGMA quick_check(1);"
		if opts.Integrity == CheckFull {
			stmt = "PRAGMA integrity_check(1);"
		}
		err = checkPragmaOK(ctx, writer, stmt)
	}
	if err != nil {
		_ = writer.Close()
		return nil, err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(absPath, 0o600)
		for _, s := range []string{absPath + "-wal", absPath + "-shm"} {
			if _, stErr := os.Lstat(s); stErr == nil {
				_ = os.Chmod(s, 0o600)
			}
		}
	}
	reader, err := sql.Open("sqlite", buildSQLiteURI(absPath, append([]string{
		"mode=ro", "_query_only=on", fmt.Sprintf("_pragma=cache_size=-%d", readerKB),
	}, common...)))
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
	return &DB{Writer: writer, Reader: reader, path: absPath, journalMode: jMode, walThresholdBytes: walThresh, readerIdleConns: readerIdle}, nil
}

func isSQLiteBusyError(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	p := se.Code() & 0xff
	return p == sqlite3.SQLITE_BUSY || p == sqlite3.SQLITE_LOCKED
}

func queryJournalMode(ctx context.Context, writer *sql.DB, stmt string, busyMS int) (mode string, retErr error) {
	conn, err := writer.Conn(ctx)
	if err != nil {
		return "", err
	}
	budget := time.Duration(busyMS) * time.Millisecond
	deadline := time.Now().Add(budget)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	adjusted := false
	defer func() {
		if adjusted {
			rCtx, rCancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			_, rErr := conn.ExecContext(rCtx, fmt.Sprintf("PRAGMA busy_timeout = %d;", busyMS))
			rCancel()
			if rErr != nil {
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
				retErr = errors.Join(retErr, fmt.Errorf("store: restore busy_timeout=%d: %w", busyMS, rErr))
				mode = ""
			}
		}
		_ = conn.Close()
	}()
	backoff := 5 * time.Millisecond
	var lastBusy error
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		rem := time.Until(deadline)
		if rem <= 0 && attempt > 0 {
			if lastBusy != nil {
				return "", lastBusy
			}
			return "", context.DeadlineExceeded
		}
		if remMS := max(int(rem/time.Millisecond), 1); (attempt > 0 || rem < budget) && remMS < busyMS {
			if _, pErr := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d;", remMS)); pErr == nil {
				adjusted = true
			}
		}
		var m string
		if err := conn.QueryRowContext(ctx, stmt).Scan(&m); err == nil {
			return m, nil
		} else if ctx.Err() != nil {
			return "", ctx.Err()
		} else if !isSQLiteBusyError(err) {
			return "", err
		} else {
			lastBusy = err
		}
		if rem = time.Until(deadline); rem <= 0 {
			return "", lastBusy
		}
		t := time.NewTimer(min(backoff+time.Duration(rand.IntN(5))*time.Millisecond, rem))
		select {
		case <-ctx.Done():
			t.Stop()
			return "", ctx.Err()
		case <-t.C:
		}
		backoff = min(backoff*2, 50*time.Millisecond)
	}
}

func configureJournalMode(ctx context.Context, writer *sql.DB, absPath string, opts OpenOptions, busyMS int) (string, error) {
	mode := opts.forceJournalModeForTest
	var err error
	if mode == "" {
		mode, err = queryJournalMode(ctx, writer, "PRAGMA journal_mode = WAL;", busyMS)
	}
	if err == nil && strings.EqualFold(mode, "wal") {
		return "wal", nil
	}
	if err != nil && (isSQLiteBusyError(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil) {
		return "", fmt.Errorf("store: configure journal_mode=WAL (%s): %w", absPath, err)
	}
	if !opts.AllowDeleteFallback {
		return "", fmt.Errorf("%w (%s): mode=%q err=%v", ErrWALUnsupported, absPath, mode, err)
	}
	fallback, fbErr := queryJournalMode(ctx, writer, "PRAGMA journal_mode = DELETE;", busyMS)
	if fbErr != nil {
		return "", fmt.Errorf("store: fallback journal_mode=DELETE failed: %w", fbErr)
	}
	return strings.ToLower(fallback), nil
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

func (d *DB) Path() string {
	if d == nil {
		return ""
	}
	return d.path
}
func (d *DB) withOpenRLock(fn func() error) error {
	if d == nil {
		return ErrClosed
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed || d.Writer == nil {
		return ErrClosed
	}
	return fn()
}
func (d *DB) IntegrityCheck(ctx context.Context) error {
	return d.withOpenRLock(func() error { return checkPragmaOK(ctx, d.Writer, "PRAGMA integrity_check(1);") })
}
func (d *DB) WriteTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	return d.withOpenRLock(func() error {
		tx, err := d.Writer.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		_, _ = d.maybeCheckpointLocked(ctx, d.walThresholdBytes)
		return nil
	})
}

func (d *DB) checkpointTruncateLocked(ctx context.Context) error {
	if d.journalMode != "wal" {
		return nil
	}
	d.checkpointMu.Lock()
	defer d.checkpointMu.Unlock()
	var busy, logFrames, checkpointed int
	return d.Writer.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&busy, &logFrames, &checkpointed)
}

func (d *DB) maybeCheckpointLocked(ctx context.Context, thresh int64) (bool, error) {
	if d.journalMode != "wal" {
		return false, nil
	}
	if thresh <= 0 {
		thresh = d.walThresholdBytes
		if thresh <= 0 {
			thresh = DefaultWALTruncateThresholdBytes
		}
	}
	if info, err := os.Stat(d.path + "-wal"); err != nil || info.Size() < thresh {
		return false, nil
	}
	err := d.checkpointTruncateLocked(ctx)
	return err == nil, err
}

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
	cpErr := d.checkpointTruncateLocked(ctx)
	_, shrinkErr := d.Writer.ExecContext(ctx, "PRAGMA shrink_memory;")
	if cpErr != nil {
		return cpErr
	}
	return shrinkErr
}

func ReleaseMemoryForModel(ctx context.Context, dbs ...*DB) error {
	var firstErr error
	for _, db := range dbs {
		if db != nil {
			if err := db.ReleaseMemoryForModel(ctx); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	debug.FreeOSMemory()
	return firstErr
}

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
		firstErr = d.Reader.Close()
	}
	if d.Writer != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if conn, err := d.Writer.Conn(closeCtx); err == nil {
			_, _ = conn.ExecContext(closeCtx, "PRAGMA busy_timeout = 0;")
			if d.journalMode == "wal" {
				var busy, logFrames, checkpointed int
				if cpErr := conn.QueryRowContext(closeCtx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&busy, &logFrames, &checkpointed); cpErr != nil || busy != 0 {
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

func validateDBPath(dbPath, rootDir string) (string, error) {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", ErrInvalidPath
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	absPath = filepath.Clean(absPath)
	for _, c := range []string{absPath, absPath + "-wal", absPath + "-shm"} {
		if err := checkPathEntry(c, false); err != nil {
			return "", err
		}
	}
	if err := checkPathEntry(filepath.Dir(absPath), true); err != nil {
		return "", err
	}
	if strings.TrimSpace(rootDir) != "" {
		return absPath, validateWithinRoot(absPath, rootDir)
	}
	return absPath, nil
}

func checkPathEntry(path string, wantDir bool) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlinkRefused, path)
	}
	if wantDir != info.IsDir() || (!wantDir && !info.Mode().IsRegular()) {
		return fmt.Errorf("%w: invalid entry type: %s", ErrInvalidPath, path)
	}
	return nil
}

func validateWithinRoot(absTarget, rootDir string) error {
	if strings.ContainsRune(rootDir, 0) {
		return ErrInvalidPath
	}
	absRoot, err := filepath.Abs(strings.TrimSpace(rootDir))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	absRoot = filepath.Clean(absRoot)
	if err := checkPathEntry(absRoot, true); err != nil {
		return err
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: %s escapes root %s", ErrInvalidPath, absTarget, absRoot)
	}
	cur := absRoot
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		if part != "" && part != "." {
			cur = filepath.Join(cur, part)
			if err := checkPathEntry(cur, i < len(parts)-1); err != nil {
				return err
			}
		}
	}
	canonRoot, err := canonicalPath(absRoot)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	canonTarget, err := canonicalPath(absTarget)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	if cRel, err := filepath.Rel(canonRoot, canonTarget); err != nil || cRel == "." || cRel == ".." || strings.HasPrefix(cRel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: %s resolves outside %s", ErrInvalidPath, absTarget, absRoot)
	}
	return nil
}

func canonicalPath(p string) (string, error) {
	clean := filepath.Clean(p)
	var tail []string
	for cur := clean; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		if parent := filepath.Dir(cur); parent == cur {
			return clean, nil
		} else {
			tail, cur = append(tail, filepath.Base(cur)), parent
		}
	}
}

func buildSQLiteURI(absPath string, params []string) string {
	slash := filepath.ToSlash(absPath)
	prefix, rest := "file://", slash
	if strings.HasPrefix(slash, "//") {
		host, pathPart, _ := strings.Cut(strings.TrimPrefix(slash, "//"), "/")
		prefix, rest = "file://"+host+"/", pathPart
	} else if runtime.GOOS == "windows" || (len(slash) >= 2 && slash[1] == ':' && ((slash[0] >= 'A' && slash[0] <= 'Z') || (slash[0] >= 'a' && slash[0] <= 'z'))) {
		prefix, rest = "file:///", strings.TrimPrefix(slash, "/")
	}
	segs := strings.Split(rest, "/")
	for i, seg := range segs {
		if !(i == 0 && len(seg) == 2 && seg[1] == ':') {
			segs[i] = url.PathEscape(seg)
		}
	}
	uri := prefix + strings.Join(segs, "/")
	if len(params) > 0 {
		uri += "?" + strings.Join(params, "&")
	}
	return uri
}
