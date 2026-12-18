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

// OpenWorkspaceDB opens (or creates) <workspaceDir>/workspace.db and runs Schema v1 migrations.
func OpenWorkspaceDB(workspaceDir string, opts OpenOptions) (*WorkspaceDB, error) {
	if opts.RootDir == "" {
		opts.RootDir = workspaceDir
	}
	dbPath := filepath.Join(workspaceDir, WorkspaceDBFileName)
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

// RunRecord represents one indexed run row in workspace.db (ready for Wave 3B).
type RunRecord struct {
	RunID           string
	BatchID         string
	RunPath         string
	BundleID        string
	BundleSHA256    string
	ModelName       string
	ModelPath       string
	EngineName      string
	EngineFamily    string
	Backend         string
	ContextSize     int64
	ReasoningMode   string
	Status          string
	Completeness    string
	Sealed          bool
	PassedCases     int64
	ValidCases      int64
	TotalCases      int64
	DecodeTPS       *float64
	OutputTPS       *float64
	PrefillTPS      *float64
	PeakMemoryBytes *int64
	StartedAt       string
	FinishedAt      string
	SummaryJSON     string
	UpdatedAt       string
}

// UpsertRun writes a single structured run row into runs.
func (w *WorkspaceDB) UpsertRun(ctx context.Context, r RunRecord) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if r.SummaryJSON == "" {
		r.SummaryJSON = "{}"
	}
	if r.UpdatedAt == "" {
		r.UpdatedAt = nowUTC()
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO runs (
				run_id, batch_id, run_path, bundle_id, bundle_sha256,
				model_name, model_path, engine_name, engine_family, backend,
				context_size, reasoning_mode, status, completeness, sealed,
				passed_cases, valid_cases, total_cases,
				decode_tps, output_tps, prefill_tps, peak_memory_bytes,
				started_at, finished_at, summary_json, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(run_id) DO UPDATE SET
				batch_id = excluded.batch_id,
				run_path = excluded.run_path,
				bundle_id = excluded.bundle_id,
				bundle_sha256 = excluded.bundle_sha256,
				model_name = excluded.model_name,
				model_path = excluded.model_path,
				engine_name = excluded.engine_name,
				engine_family = excluded.engine_family,
				backend = excluded.backend,
				context_size = excluded.context_size,
				reasoning_mode = excluded.reasoning_mode,
				status = excluded.status,
				completeness = excluded.completeness,
				sealed = excluded.sealed,
				passed_cases = excluded.passed_cases,
				valid_cases = excluded.valid_cases,
				total_cases = excluded.total_cases,
				decode_tps = excluded.decode_tps,
				output_tps = excluded.output_tps,
				prefill_tps = excluded.prefill_tps,
				peak_memory_bytes = excluded.peak_memory_bytes,
				started_at = excluded.started_at,
				finished_at = excluded.finished_at,
				summary_json = excluded.summary_json,
				updated_at = excluded.updated_at;
		`, r.RunID, r.BatchID, r.RunPath, r.BundleID, r.BundleSHA256,
			r.ModelName, r.ModelPath, r.EngineName, r.EngineFamily, r.Backend,
			r.ContextSize, r.ReasoningMode, r.Status, r.Completeness, boolToInt(r.Sealed),
			r.PassedCases, r.ValidCases, r.TotalCases,
			r.DecodeTPS, r.OutputTPS, r.PrefillTPS, r.PeakMemoryBytes,
			r.StartedAt, r.FinishedAt, r.SummaryJSON, r.UpdatedAt)
		return err
	})
}

// ReportRecord represents one indexed report row in workspace.db (ready for Wave 3B).
type ReportRecord struct {
	ReportID      string
	ReportPath    string
	SchemaVersion int
	ModifiedAt    string
	RunCount      int
	SummaryJSON   string
	UpdatedAt     string
	RunIDs        []string
	RunPaths      []string
}

// UpsertReport writes one report row and its ordered report_runs entries atomically.
func (w *WorkspaceDB) UpsertReport(ctx context.Context, r ReportRecord) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if r.SchemaVersion == 0 {
		r.SchemaVersion = 3
	}
	if r.SummaryJSON == "" {
		r.SummaryJSON = "{}"
	}
	if r.UpdatedAt == "" {
		r.UpdatedAt = nowUTC()
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO reports (report_id, report_path, schema_version, modified_at, run_count, summary_json, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(report_id) DO UPDATE SET
				report_path = excluded.report_path,
				schema_version = excluded.schema_version,
				modified_at = excluded.modified_at,
				run_count = excluded.run_count,
				summary_json = excluded.summary_json,
				updated_at = excluded.updated_at;
		`, r.ReportID, r.ReportPath, r.SchemaVersion, r.ModifiedAt, r.RunCount, r.SummaryJSON, r.UpdatedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM report_runs WHERE report_id = ?;`, r.ReportID); err != nil {
			return err
		}
		for i, runID := range r.RunIDs {
			runPath := ""
			if i < len(r.RunPaths) {
				runPath = r.RunPaths[i]
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO report_runs (report_id, ord, run_id, run_path) VALUES (?, ?, ?, ?);
			`, r.ReportID, i, runID, runPath); err != nil {
				return err
			}
		}
		return nil
	})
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
