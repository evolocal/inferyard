package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"time"
)

// WorkspaceDB manages <workspace>/workspace.db for assets, runs, reports, and orchestration state.
type WorkspaceDB struct {
	db *DB
}

// OpenWorkspaceDB opens (or creates) <workspaceDir>/workspace.db and runs forward schema migrations.
func OpenWorkspaceDB(workspaceDir string, opts OpenOptions) (*WorkspaceDB, error) {
	if opts.RootDir == "" {
		opts.RootDir = workspaceDir
	}
	return OpenWorkspaceDBAt(filepath.Join(workspaceDir, WorkspaceDBFileName), opts)
}

// OpenWorkspaceDBAt opens (or creates) a workspace-schema SQLite database at dbPath
// (for example, a standalone matrix output directory's .node-state/matrix.db).
func OpenWorkspaceDBAt(dbPath string, opts OpenOptions) (*WorkspaceDB, error) {
	if opts.RootDir == "" {
		opts.RootDir = filepath.Dir(dbPath)
	}
	db, err := Open(dbPath, opts)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := migrateWorkspaceDB(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &WorkspaceDB{db: db}, nil
}

// DB exposes the underlying low-memory DB handle.
func (w *WorkspaceDB) DB() *DB {
	if w == nil {
		return nil
	}
	return w.db
}

// Close gracefully checkpoints and closes workspace.db.
func (w *WorkspaceDB) Close() error {
	if w == nil || w.db == nil {
		return nil
	}
	return w.db.Close()
}

// GetMeta reads a key from meta_kv.
func (w *WorkspaceDB) GetMeta(ctx context.Context, key string) (string, bool, error) {
	if w == nil || w.db == nil {
		return "", false, ErrClosed
	}
	var val string
	err := w.db.Reader.QueryRowContext(ctx, `SELECT value FROM meta_kv WHERE key = ?;`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// SetMeta upserts a key into meta_kv.
func (w *WorkspaceDB) SetMeta(ctx context.Context, key, value string) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO meta_kv (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;
		`, key, value, nowUTC())
		return err
	})
}

// ClearArtifacts removes all run/report/sweep/context-speed/exclusivity/matrix/diagnostic
// records from workspace.db while preserving protected asset metadata (models, engines,
// engine_files, bundles), then compacts and shrinks memory.
func (w *WorkspaceDB) ClearArtifacts(ctx context.Context) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	artifactDeletes := []string{
		`DELETE FROM report_runs;`,
		`DELETE FROM reports;`,
		`DELETE FROM run_cases;`,
		`DELETE FROM run_telemetry;`,
		`DELETE FROM runs;`,
		`DELETE FROM batches;`,
		`DELETE FROM exclusivity_records;`,
		`DELETE FROM sweep_items;`,
		`DELETE FROM sweeps;`,
		`DELETE FROM tuning_ledger;`,
		`DELETE FROM context_speed_tasks;`,
		`DELETE FROM matrix_trials;`,
		`DELETE FROM matrix_runs;`,
		`DELETE FROM diagnostics;`,
	}
	if err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, stmt := range artifactDeletes {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("store: clear artifacts (%s): %w", stmt, err)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	_, _, _, _ = w.db.CheckpointTruncate(ctx)
	_, _ = w.db.Writer.ExecContext(ctx, "VACUUM;")
	_, _, _, _ = w.db.CheckpointTruncate(ctx)
	_ = w.db.ShrinkMemory(ctx)
	return nil
}

func nowUTC() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
