package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
)

const (
	WorkspaceDBFileName      = "workspace.db"
	WorkspaceSchemaVersion   = 5
	maxDecompressedBlobBytes = 128 << 20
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

// ClearArtifacts wipes transient artifacts while preserving models, engines, engine_files, bundles, and service_owners.
func (w *WorkspaceDB) ClearArtifacts(ctx context.Context) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	tables := []string{
		"report_runs", "reports", "run_cases", "run_telemetry", "runs", "batches",
		"exclusivity_records", "sweep_items", "sweeps", "tuning_ledger",
		"agent_bench_tasks", "matrix_trials", "matrix_runs",
	}
	if err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, tbl := range tables {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+tbl+`;`); err != nil {
				return fmt.Errorf("store: clear %s: %w", tbl, err)
			}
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

// --- Schema DDL & Compatibility Migration ---

const workspaceBaselineDDL = `
CREATE TABLE IF NOT EXISTS meta_kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS bundles (bundle_sha256 TEXT PRIMARY KEY, bundle_id TEXT NOT NULL, version TEXT NOT NULL DEFAULT '', case_count INTEGER NOT NULL DEFAULT 0, payload_json TEXT NOT NULL, payload_gz BLOB, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_bundles_bundle_id ON bundles(bundle_id);
CREATE TABLE IF NOT EXISTS engines (dir_path TEXT PRIMARY KEY, stat_sig TEXT NOT NULL, family TEXT NOT NULL DEFAULT '', version TEXT NOT NULL DEFAULT '', release_id TEXT NOT NULL DEFAULT '', build_id TEXT NOT NULL DEFAULT '', install_mode TEXT NOT NULL DEFAULT '', source_url TEXT NOT NULL DEFAULT '', installed_at TEXT NOT NULL DEFAULT '', managed INTEGER NOT NULL DEFAULT 0, metadata_json TEXT NOT NULL DEFAULT '{}', updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_engines_family ON engines(family);
CREATE INDEX IF NOT EXISTS idx_engines_updated_at ON engines(updated_at DESC);
CREATE TABLE IF NOT EXISTS engine_files (file_path TEXT PRIMARY KEY, dir_path TEXT NOT NULL, rel_path TEXT NOT NULL DEFAULT '', size_bytes INTEGER NOT NULL DEFAULT 0, mtime_ns INTEGER NOT NULL DEFAULT 0, sha256 TEXT NOT NULL DEFAULT '', executable INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL, FOREIGN KEY (dir_path) REFERENCES engines(dir_path) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS idx_engine_files_dir_path ON engine_files(dir_path);
CREATE TABLE IF NOT EXISTS models (model_path TEXT PRIMARY KEY, size_bytes INTEGER NOT NULL, mtime_ns INTEGER NOT NULL, cache_version INTEGER NOT NULL DEFAULT 3, format TEXT NOT NULL DEFAULT 'gguf', display_name TEXT NOT NULL DEFAULT '', architecture TEXT NOT NULL DEFAULT '', context_length INTEGER, file_type INTEGER, tensor_count INTEGER, has_tensor_count INTEGER NOT NULL DEFAULT 0, metadata_json TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_models_stat ON models(model_path, size_bytes, mtime_ns);
CREATE INDEX IF NOT EXISTS idx_models_arch ON models(architecture);
CREATE TABLE IF NOT EXISTS batches (batch_id TEXT PRIMARY KEY, batch_path TEXT NOT NULL UNIQUE, kind TEXT NOT NULL DEFAULT 'benchmark', plan_sha256 TEXT NOT NULL DEFAULT '', model_name TEXT NOT NULL DEFAULT '', engine_name TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, finished_at TEXT NOT NULL DEFAULT '', metadata_json TEXT NOT NULL DEFAULT '{}');
CREATE INDEX IF NOT EXISTS idx_batches_created_at ON batches(created_at DESC);
CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, batch_id TEXT NOT NULL DEFAULT '', run_path TEXT NOT NULL UNIQUE, run_digest TEXT NOT NULL DEFAULT '', bundle_id TEXT NOT NULL DEFAULT '', bundle_version TEXT NOT NULL DEFAULT '', bundle_sha256 TEXT NOT NULL DEFAULT '', model_name TEXT NOT NULL DEFAULT '', model_path TEXT NOT NULL DEFAULT '', served_model TEXT NOT NULL DEFAULT '', engine_name TEXT NOT NULL DEFAULT '', engine_family TEXT NOT NULL DEFAULT '', backend TEXT NOT NULL DEFAULT '', context_size INTEGER NOT NULL DEFAULT 0, reasoning_mode TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'run', relation TEXT NOT NULL DEFAULT '', parent_run_id TEXT NOT NULL DEFAULT '', trial_id TEXT NOT NULL DEFAULT '', plan_sha256 TEXT NOT NULL DEFAULT '', execution_mode TEXT NOT NULL DEFAULT '', diagnostic INTEGER NOT NULL DEFAULT 0, scorer_version TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT '', completeness TEXT NOT NULL DEFAULT '', stop_reason TEXT NOT NULL DEFAULT '', sealed INTEGER NOT NULL DEFAULT 0, telemetry_indexed INTEGER NOT NULL DEFAULT 0, resumable_by_events INTEGER NOT NULL DEFAULT 0, is_agent_bench INTEGER NOT NULL DEFAULT 0, agent_id TEXT NOT NULL DEFAULT '', agent_metrics_json TEXT NOT NULL DEFAULT '{}', passed_cases INTEGER NOT NULL DEFAULT 0, valid_cases INTEGER NOT NULL DEFAULT 0, total_cases INTEGER NOT NULL DEFAULT 0, pass_rate REAL, decode_tps REAL, output_tps REAL, prefill_tps REAL, latency_p50_ms REAL, latency_p95_ms REAL, peak_memory_bytes INTEGER, peak_gpu_memory_bytes INTEGER, started_at TEXT NOT NULL DEFAULT '', finished_at TEXT NOT NULL DEFAULT '', l05_stats_json TEXT NOT NULL DEFAULT '{}', startup_params_json TEXT NOT NULL DEFAULT '{}', env_snapshot_json TEXT NOT NULL DEFAULT '{}', config_snapshot_json TEXT NOT NULL DEFAULT '{}', limitations_json TEXT NOT NULL DEFAULT '[]', category_scores_json TEXT NOT NULL DEFAULT '{}', plan_trials_json TEXT NOT NULL DEFAULT '[]', summary_json TEXT NOT NULL DEFAULT '{}', source_mtime_ns INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_runs_finished_at ON runs(finished_at DESC);
CREATE INDEX IF NOT EXISTS idx_runs_batch_id ON runs(batch_id);
CREATE INDEX IF NOT EXISTS idx_runs_model_engine ON runs(model_name, engine_name);
CREATE INDEX IF NOT EXISTS idx_runs_digest ON runs(run_digest);
CREATE INDEX IF NOT EXISTS idx_runs_started_at ON runs(started_at DESC);
CREATE TABLE IF NOT EXISTS run_cases (run_id TEXT NOT NULL, ord INTEGER NOT NULL, case_id TEXT NOT NULL, request_id TEXT NOT NULL DEFAULT '', category TEXT NOT NULL DEFAULT '', execution_state TEXT NOT NULL DEFAULT '', quality_state TEXT NOT NULL DEFAULT '', passed INTEGER, prompt_tokens INTEGER, completion_tokens INTEGER, ttft_ms REAL, decode_tps REAL, output_tps REAL, duration_ms REAL, t_send_ns INTEGER, t_first_content_ns INTEGER, t_first_answer_ns INTEGER, t_terminal_ns INTEGER, token_source TEXT NOT NULL DEFAULT '', token_scope TEXT NOT NULL DEFAULT '', raw_finish_reason TEXT NOT NULL DEFAULT '', error_category TEXT NOT NULL DEFAULT '', redacted INTEGER NOT NULL DEFAULT 0, response_text TEXT NOT NULL DEFAULT '', reasoning_text TEXT NOT NULL DEFAULT '', score_detail_json TEXT NOT NULL DEFAULT '{}', timings_json TEXT NOT NULL DEFAULT '{}', payload_json TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (run_id, ord), FOREIGN KEY (run_id) REFERENCES runs(run_id) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS idx_run_cases_run_case ON run_cases(run_id, case_id);
CREATE TABLE IF NOT EXISTS run_telemetry (run_id TEXT NOT NULL, seq INTEGER NOT NULL, recorded_at TEXT NOT NULL, phase TEXT NOT NULL DEFAULT '', request_id TEXT NOT NULL DEFAULT '', metric_name TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT '', clock_id TEXT NOT NULL DEFAULT '', monotonic_ns INTEGER, cpu_pct REAL, rss_bytes INTEGER, vram_bytes INTEGER, gpu_util_pct REAL, power_watts REAL, payload_json TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (run_id, seq), FOREIGN KEY (run_id) REFERENCES runs(run_id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS reports (report_id TEXT PRIMARY KEY, report_path TEXT NOT NULL UNIQUE, schema_version INTEGER NOT NULL DEFAULT 3, modified_at TEXT NOT NULL, run_count INTEGER NOT NULL DEFAULT 0, summary_json TEXT NOT NULL DEFAULT '{}', payload_gz BLOB, payload_bytes INTEGER NOT NULL DEFAULT 0, source_mtime_ns INTEGER NOT NULL DEFAULT 0, source_size INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_reports_modified_at ON reports(modified_at DESC);
CREATE TABLE IF NOT EXISTS report_runs (report_id TEXT NOT NULL, ord INTEGER NOT NULL, run_id TEXT NOT NULL, run_path TEXT NOT NULL DEFAULT '', PRIMARY KEY (report_id, ord), FOREIGN KEY (report_id) REFERENCES reports(report_id) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS idx_report_runs_run_id ON report_runs(run_id);
CREATE TABLE IF NOT EXISTS exclusivity_records (kind TEXT NOT NULL CHECK(kind IN ('run', 'report')), target_id TEXT NOT NULL, status TEXT NOT NULL, details_json TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, PRIMARY KEY (kind, target_id));
CREATE INDEX IF NOT EXISTS idx_exclusivity_updated_at ON exclusivity_records(updated_at DESC);
CREATE TABLE IF NOT EXISTS matrix_runs (matrix_id TEXT PRIMARY KEY, output_dir TEXT NOT NULL UNIQUE, status TEXT NOT NULL DEFAULT '', plan_sha256 TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL, payload_json TEXT NOT NULL DEFAULT '{}');
CREATE INDEX IF NOT EXISTS idx_matrix_runs_updated_at ON matrix_runs(updated_at DESC);
CREATE TABLE IF NOT EXISTS matrix_trials (matrix_id TEXT NOT NULL, trial_id TEXT NOT NULL, attempt INTEGER NOT NULL DEFAULT 1, status TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, payload_json TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (matrix_id, trial_id, attempt), FOREIGN KEY (matrix_id) REFERENCES matrix_runs(matrix_id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS sweeps (sweep_id TEXT PRIMARY KEY, schema_version INTEGER NOT NULL DEFAULT 1, node_id TEXT NOT NULL DEFAULT 'local', state TEXT NOT NULL, mode TEXT NOT NULL DEFAULT '', family TEXT NOT NULL DEFAULT '', bundle TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL, header_json TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_sweeps_updated_at ON sweeps(updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_sweeps_created_at ON sweeps(created_at DESC);
CREATE TABLE IF NOT EXISTS sweep_items (sweep_id TEXT NOT NULL, item_index INTEGER NOT NULL, round INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL, run_id TEXT NOT NULL DEFAULT '', item_json TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (sweep_id, item_index), FOREIGN KEY (sweep_id) REFERENCES sweeps(sweep_id) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS idx_sweep_items_sweep_status ON sweep_items(sweep_id, status);
CREATE TABLE IF NOT EXISTS tuning_ledger (source TEXT NOT NULL, run_id TEXT NOT NULL, variant TEXT NOT NULL, recorded_at TEXT NOT NULL DEFAULT '', engine TEXT NOT NULL DEFAULT '', family TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', verdict TEXT NOT NULL DEFAULT '', entry_json TEXT NOT NULL, PRIMARY KEY (source, run_id, variant));
CREATE INDEX IF NOT EXISTS idx_tuning_ledger_run ON tuning_ledger(source, run_id);
CREATE INDEX IF NOT EXISTS idx_tuning_ledger_model_engine ON tuning_ledger(model, engine);
CREATE TABLE IF NOT EXISTS agent_bench_tasks (task_id TEXT PRIMARY KEY, state TEXT NOT NULL, stage TEXT NOT NULL DEFAULT '', agent_id TEXT NOT NULL DEFAULT '', scenario_id TEXT NOT NULL DEFAULT '', context_tier INTEGER NOT NULL DEFAULT 0, run_path TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL, task_json TEXT NOT NULL, result_json TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS idx_agent_bench_tasks_updated_at ON agent_bench_tasks(updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_agent_bench_tasks_created_at ON agent_bench_tasks(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_agent_bench_tasks_run_path ON agent_bench_tasks(run_path);
CREATE TABLE IF NOT EXISTS service_owners (service_id TEXT PRIMARY KEY, is_primary INTEGER NOT NULL DEFAULT 0, owner_json TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_service_owners_primary ON service_owners(is_primary);
`

var legacyColumnAdditions = map[string][]string{
	"bundles": {"payload_gz BLOB"},
	"runs": {
		"run_digest TEXT NOT NULL DEFAULT ''", "pass_rate REAL", "peak_gpu_memory_bytes INTEGER",
		"latency_p50_ms REAL", "latency_p95_ms REAL", "stop_reason TEXT NOT NULL DEFAULT ''",
		"kind TEXT NOT NULL DEFAULT 'run'", "relation TEXT NOT NULL DEFAULT ''",
		"parent_run_id TEXT NOT NULL DEFAULT ''", "trial_id TEXT NOT NULL DEFAULT ''",
		"plan_sha256 TEXT NOT NULL DEFAULT ''", "execution_mode TEXT NOT NULL DEFAULT ''",
		"diagnostic INTEGER NOT NULL DEFAULT 0", "scorer_version TEXT NOT NULL DEFAULT ''",
		"bundle_version TEXT NOT NULL DEFAULT ''", "served_model TEXT NOT NULL DEFAULT ''",
		"resumable_by_events INTEGER NOT NULL DEFAULT 0", "is_agent_bench INTEGER NOT NULL DEFAULT 0",
		"agent_id TEXT NOT NULL DEFAULT ''", "agent_metrics_json TEXT NOT NULL DEFAULT '{}'",
		"l05_stats_json TEXT NOT NULL DEFAULT '{}'", "startup_params_json TEXT NOT NULL DEFAULT '{}'",
		"env_snapshot_json TEXT NOT NULL DEFAULT '{}'", "config_snapshot_json TEXT NOT NULL DEFAULT '{}'",
		"limitations_json TEXT NOT NULL DEFAULT '[]'", "category_scores_json TEXT NOT NULL DEFAULT '{}'",
		"plan_trials_json TEXT NOT NULL DEFAULT '[]'", "source_mtime_ns INTEGER NOT NULL DEFAULT 0",
		"telemetry_indexed INTEGER NOT NULL DEFAULT 0",
	},
	"run_cases": {
		"request_id TEXT NOT NULL DEFAULT ''", "response_text TEXT NOT NULL DEFAULT ''",
		"reasoning_text TEXT NOT NULL DEFAULT ''", "raw_finish_reason TEXT NOT NULL DEFAULT ''",
		"error_category TEXT NOT NULL DEFAULT ''", "redacted INTEGER NOT NULL DEFAULT 0",
		"passed INTEGER", "score_detail_json TEXT NOT NULL DEFAULT '{}'",
		"t_send_ns INTEGER", "t_first_content_ns INTEGER", "t_first_answer_ns INTEGER", "t_terminal_ns INTEGER",
		"token_source TEXT NOT NULL DEFAULT ''", "token_scope TEXT NOT NULL DEFAULT ''",
		"timings_json TEXT NOT NULL DEFAULT '{}'",
	},
	"run_telemetry": {
		"phase TEXT NOT NULL DEFAULT ''", "request_id TEXT NOT NULL DEFAULT ''",
		"metric_name TEXT NOT NULL DEFAULT ''", "source TEXT NOT NULL DEFAULT ''",
		"clock_id TEXT NOT NULL DEFAULT ''", "monotonic_ns INTEGER",
	},
	"reports": {
		"payload_gz BLOB", "payload_bytes INTEGER NOT NULL DEFAULT 0",
		"source_mtime_ns INTEGER NOT NULL DEFAULT 0", "source_size INTEGER NOT NULL DEFAULT 0",
	},
}

func migrateWorkspaceDB(ctx context.Context, db *DB) error {
	var ver int
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil {
		return fmt.Errorf("store: read workspace user_version: %w", err)
	}
	if ver > WorkspaceSchemaVersion {
		return fmt.Errorf("store: unsupported workspace.db schema version %d > %d", ver, WorkspaceSchemaVersion)
	}
	if ver == WorkspaceSchemaVersion {
		return nil
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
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
			for table, colDefs := range legacyColumnAdditions {
				if err := ensureTableColumns(ctx, tx, table, colDefs); err != nil {
					return err
				}
			}
			_, _ = tx.ExecContext(ctx, `DROP TABLE IF EXISTS diagnostics;`)
			_, _ = tx.ExecContext(ctx, `DROP TABLE IF EXISTS context_speed_tasks;`)
		}
		if _, err := tx.ExecContext(ctx, workspaceBaselineDDL); err != nil {
			return fmt.Errorf("store: apply workspace schema: %w", err)
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", WorkspaceSchemaVersion))
		return err
	})
}

func ensureTableColumns(ctx context.Context, tx *sql.Tx, table string, colDefs []string) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(`+table+`);`)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		have[name] = true
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil || len(have) == 0 {
		return err
	}
	for _, def := range colDefs {
		if colName, _, _ := strings.Cut(def, " "); !have[colName] {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s;", table, def)); err != nil {
				return fmt.Errorf("store: migrate %s.%s: %w", table, colName, err)
			}
		}
	}
	return nil
}

// --- Shared SQL & Encoding Helpers ---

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

// valsFromPtrs converts a slice of field pointers (as used by Rows.Scan) into Exec arguments,
// encoding bool and *bool as SQLite 0/1 integers so SQLite integer comparisons stay exact.
func valsFromPtrs(ptrs []any) []any {
	out := make([]any, len(ptrs))
	for i, p := range ptrs {
		switch v := p.(type) {
		case *bool:
			out[i] = boolToInt(*v)
		case **bool:
			if *v != nil {
				out[i] = boolToInt(**v)
			}
		case *string:
			out[i] = *v
		case *int:
			out[i] = *v
		case *int64:
			out[i] = *v
		case **int64:
			out[i] = *v
		case **float64:
			out[i] = *v
		default:
			out[i] = p
		}
	}
	return out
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

func gzipBytes(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(raw); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func gunzipBytes(gz []byte) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	defer func() { _ = gr.Close() }()
	raw, err := io.ReadAll(io.LimitReader(gr, maxDecompressedBlobBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxDecompressedBlobBytes {
		return nil, fmt.Errorf("%w: decompressed payload exceeds %d bytes", ErrBudgetExceeded, maxDecompressedBlobBytes)
	}
	return raw, nil
}
