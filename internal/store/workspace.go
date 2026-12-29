package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	WorkspaceDBFileName      = "workspace.db"
	WorkspaceSchemaVersion   = 6
	workspacePageSize        = 512
	maxDecompressedBlobBytes = 128 << 20

	packModels          = "models"
	packEngines         = "engines"
	packBatches         = "batches"
	packExclusivity     = "exclusivity"
	packMatrixRuns      = "matrix_runs"
	packSweeps          = "sweeps"
	packTuningLedger    = "tuning_ledger"
	packAgentBenchTasks = "agent_bench_tasks"
)

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

type WorkspaceDB struct{ db *DB }

func OpenWorkspaceDB(workspaceDir string, opts OpenOptions) (*WorkspaceDB, error) {
	if opts.RootDir == "" {
		opts.RootDir = workspaceDir
	}
	return OpenWorkspaceDBAt(filepath.Join(workspaceDir, WorkspaceDBFileName), opts)
}

func OpenWorkspaceDBAt(dbPath string, opts OpenOptions) (*WorkspaceDB, error) {
	if opts.RootDir == "" {
		opts.RootDir = filepath.Dir(dbPath)
	}
	if opts.PageSize <= 0 {
		opts.PageSize = workspacePageSize
	}
	db, err := Open(dbPath, opts)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := migrateWorkspaceDB(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &WorkspaceDB{db: db}, nil
}

func (w *WorkspaceDB) DB() *DB {
	if w == nil {
		return nil
	}
	return w.db
}

func (w *WorkspaceDB) Close() error {
	if w == nil || w.db == nil {
		return nil
	}
	return w.db.Close()
}

func (w *WorkspaceDB) checkOpen() error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	return nil
}

func (w *WorkspaceDB) withReadTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	tx, err := w.db.Reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return fn(tx)
}

func (w *WorkspaceDB) execWrite(ctx context.Context, query string, args ...any) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	})
}

func queryOne[T any](ctx context.Context, q rowQuerier, query string, scanFn func(*sql.Row) (T, error), args ...any) (T, bool, error) {
	v, err := scanFn(q.QueryRowContext(ctx, query, args...))
	if err == sql.ErrNoRows {
		var zero T
		return zero, false, nil
	}
	return v, err == nil, err
}

func queryList[T any](ctx context.Context, q rowQuerier, budget Budget, query string, scanFn func(*sql.Rows) (T, int64, error), args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	bc := budgetCounter{limit: budget}
	var out []T
	for rows.Next() {
		item, sz, err := scanFn(rows)
		if err != nil {
			return nil, err
		}
		if err := bc.add(sz); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (w *WorkspaceDB) GetMeta(ctx context.Context, key string) (string, bool, error) {
	if err := w.checkOpen(); err != nil {
		return "", false, err
	}
	return queryOne(ctx, w.db.Reader, `SELECT value FROM meta_kv WHERE key = ?;`, func(r *sql.Row) (string, error) {
		var val string
		return val, r.Scan(&val)
	}, key)
}

func (w *WorkspaceDB) SetMeta(ctx context.Context, key, value string) error {
	return w.execWrite(ctx, `INSERT INTO meta_kv (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;`, key, value, nowUTC())
}

func (w *WorkspaceDB) ClearArtifacts(ctx context.Context) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	artifactPacks := []any{packBatches, packExclusivity, packSweeps, packTuningLedger, packAgentBenchTasks, packMatrixRuns}
	if err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM runs;`); err != nil {
			return fmt.Errorf("store: clear runs: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM shared_blobs;`); err != nil {
			return fmt.Errorf("store: clear shared_blobs: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM packs WHERE name IN (?`+strings.Repeat(",?", len(artifactPacks)-1)+`);`, artifactPacks...); err != nil {
			return fmt.Errorf("store: clear artifact packs: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	_ = w.db.withOpenRLock(func() error {
		_ = w.db.checkpointTruncateLocked(ctx)
		_, _ = w.db.Writer.ExecContext(ctx, "VACUUM;")
		_ = w.db.checkpointTruncateLocked(ctx)
		return nil
	})
	_ = w.db.ReleaseMemoryForModel(ctx)
	return nil
}

const workspaceBaselineDDL = `
CREATE TABLE IF NOT EXISTS meta_kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS shared_blobs (id INTEGER PRIMARY KEY, hash BLOB NOT NULL UNIQUE, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, run_path TEXT NOT NULL UNIQUE, batch_id TEXT NOT NULL DEFAULT '', sealed INTEGER NOT NULL DEFAULT 0, is_agent_bench INTEGER NOT NULL DEFAULT 0, started_at TEXT NOT NULL DEFAULT '', finished_at TEXT NOT NULL DEFAULT '', env_blob_id INTEGER NOT NULL DEFAULT 0, cfg_blob_id INTEGER NOT NULL DEFAULT 0, cat_blob_id INTEGER NOT NULL DEFAULT 0, meta_blob BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS packs (name TEXT PRIMARY KEY, updated_at TEXT NOT NULL, data BLOB NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS service_owners (service_id TEXT PRIMARY KEY, is_primary INTEGER NOT NULL DEFAULT 0, owner_json TEXT NOT NULL, updated_at TEXT NOT NULL) WITHOUT ROWID;
`

func migrateWorkspaceDB(ctx context.Context, db *DB) error {
	var ver int
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil {
		return fmt.Errorf("store: read workspace user_version: %w", err)
	}
	if ver > WorkspaceSchemaVersion {
		return fmt.Errorf("store: unsupported workspace.db schema version %d > %d", ver, WorkspaceSchemaVersion)
	}
	if ver == WorkspaceSchemaVersion {
		var ps int
		if err := db.Writer.QueryRowContext(ctx, "PRAGMA page_size;").Scan(&ps); err == nil && ps > workspacePageSize {
			compactMigratedWorkspaceDB(ctx, db)
		}
		return nil
	}
	var upgradedFrom int
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		var cur int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&cur); err != nil {
			return fmt.Errorf("store: read workspace user_version in tx: %w", err)
		}
		if cur > WorkspaceSchemaVersion {
			return fmt.Errorf("store: unsupported workspace.db schema version %d > %d", cur, WorkspaceSchemaVersion)
		}
		if cur == WorkspaceSchemaVersion {
			return nil
		}
		if cur > 0 {
			if err := migrateLegacyWorkspaceToV6Tx(ctx, tx); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, workspaceBaselineDDL); err != nil {
			return fmt.Errorf("store: apply workspace schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", WorkspaceSchemaVersion)); err != nil {
			return err
		}
		upgradedFrom = cur
		return nil
	}); err != nil {
		return err
	}
	if upgradedFrom > 0 && upgradedFrom < WorkspaceSchemaVersion {
		compactMigratedWorkspaceDB(ctx, db)
	}
	return nil
}

func compactMigratedWorkspaceDB(ctx context.Context, db *DB) {
	_ = db.withOpenRLock(func() error {
		if db.Reader != nil {
			db.Reader.SetMaxIdleConns(0)
			defer db.Reader.SetMaxIdleConns(db.readerIdleConns)
		}
		_ = db.checkpointTruncateLocked(ctx)
		switchedToDelete := false
		if db.journalMode == "wal" {
			var m string
			if err := db.Writer.QueryRowContext(ctx, "PRAGMA journal_mode = DELETE;").Scan(&m); err == nil && strings.EqualFold(m, "delete") {
				switchedToDelete = true
			}
		}
		if switchedToDelete || db.journalMode != "wal" {
			_, _ = db.Writer.ExecContext(ctx, fmt.Sprintf("PRAGMA page_size = %d;", workspacePageSize))
		}
		_, _ = db.Writer.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL;")
		_, _ = db.Writer.ExecContext(ctx, "VACUUM;")
		if switchedToDelete {
			if restored, err := queryJournalMode(ctx, db.Writer, "PRAGMA journal_mode = WAL;", DefaultBusyTimeoutMS); err == nil {
				db.journalMode = strings.ToLower(restored)
			} else {
				db.journalMode = "delete"
			}
		}
		_ = db.checkpointTruncateLocked(ctx)
		return nil
	})
	_ = db.ReleaseMemoryForModel(ctx)
}

func buildUpsertSQL(table string, cols, conflictCols []string, overrides map[string]string, where string) string {
	skip := make(map[string]bool, len(conflictCols))
	for _, c := range conflictCols {
		skip[c] = true
	}
	var updates []string
	for _, c := range cols {
		if skip[c] {
			continue
		}
		if expr, ok := overrides[c]; ok {
			updates = append(updates, c+" = "+expr)
		} else {
			updates = append(updates, c+" = excluded."+c)
		}
	}
	q := fmt.Sprintf("INSERT INTO %s (%s) VALUES (?%s) ON CONFLICT(%s) DO UPDATE SET %s",
		table, strings.Join(cols, ", "), strings.Repeat(",?", len(cols)-1),
		strings.Join(conflictCols, ", "), strings.Join(updates, ", "))
	if where != "" {
		q += " WHERE " + where
	}
	return q + ";"
}

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func defStr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
