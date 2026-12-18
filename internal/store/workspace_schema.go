package store

import (
	"context"
	"database/sql"
	"fmt"
)

const (
	// WorkspaceDBFileName is the filename of the per-workspace SQLite database.
	WorkspaceDBFileName = "workspace.db"
	// WorkspaceSchemaVersion is the current PRAGMA user_version of workspace.db.
	WorkspaceSchemaVersion = 1
)

var workspaceSchemaV1DDL = []string{
	// Internal key-value metadata (migration markers, schema metadata).
	`CREATE TABLE IF NOT EXISTS meta_kv (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);`,

	// --- Assets & Dedup Tables ---
	`CREATE TABLE IF NOT EXISTS bundles (
		bundle_sha256 TEXT PRIMARY KEY,
		bundle_id TEXT NOT NULL,
		version TEXT NOT NULL DEFAULT '',
		case_count INTEGER NOT NULL DEFAULT 0,
		payload_json TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_bundles_bundle_id ON bundles(bundle_id);`,

	`CREATE TABLE IF NOT EXISTS engines (
		dir_path TEXT PRIMARY KEY,
		stat_sig TEXT NOT NULL,
		family TEXT NOT NULL DEFAULT '',
		version TEXT NOT NULL DEFAULT '',
		release_id TEXT NOT NULL DEFAULT '',
		build_id TEXT NOT NULL DEFAULT '',
		install_mode TEXT NOT NULL DEFAULT '',
		source_url TEXT NOT NULL DEFAULT '',
		installed_at TEXT NOT NULL DEFAULT '',
		managed INTEGER NOT NULL DEFAULT 0,
		metadata_json TEXT NOT NULL DEFAULT '{}',
		updated_at TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_engines_family ON engines(family);`,
	`CREATE INDEX IF NOT EXISTS idx_engines_updated_at ON engines(updated_at DESC);`,

	`CREATE TABLE IF NOT EXISTS engine_files (
		file_path TEXT PRIMARY KEY,
		dir_path TEXT NOT NULL,
		rel_path TEXT NOT NULL DEFAULT '',
		size_bytes INTEGER NOT NULL DEFAULT 0,
		mtime_ns INTEGER NOT NULL DEFAULT 0,
		sha256 TEXT NOT NULL DEFAULT '',
		executable INTEGER NOT NULL DEFAULT 0,
		updated_at TEXT NOT NULL,
		FOREIGN KEY (dir_path) REFERENCES engines(dir_path) ON DELETE CASCADE
	);`,
	`CREATE INDEX IF NOT EXISTS idx_engine_files_dir_path ON engine_files(dir_path);`,

	`CREATE TABLE IF NOT EXISTS models (
		model_path TEXT PRIMARY KEY,
		size_bytes INTEGER NOT NULL,
		mtime_ns INTEGER NOT NULL,
		cache_version INTEGER NOT NULL DEFAULT 3,
		format TEXT NOT NULL DEFAULT 'gguf',
		display_name TEXT NOT NULL DEFAULT '',
		architecture TEXT NOT NULL DEFAULT '',
		context_length INTEGER,
		file_type INTEGER,
		tensor_count INTEGER,
		has_tensor_count INTEGER NOT NULL DEFAULT 0,
		metadata_json TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_models_stat ON models(model_path, size_bytes, mtime_ns);`,
	`CREATE INDEX IF NOT EXISTS idx_models_arch ON models(architecture);`,

	// --- Core Benchmark Structured Tables (Wave 3B ready) ---
	`CREATE TABLE IF NOT EXISTS batches (
		batch_id TEXT PRIMARY KEY,
		batch_path TEXT NOT NULL UNIQUE,
		kind TEXT NOT NULL DEFAULT 'benchmark',
		plan_sha256 TEXT NOT NULL DEFAULT '',
		model_name TEXT NOT NULL DEFAULT '',
		engine_name TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		finished_at TEXT NOT NULL DEFAULT '',
		metadata_json TEXT NOT NULL DEFAULT '{}'
	);`,
	`CREATE INDEX IF NOT EXISTS idx_batches_created_at ON batches(created_at DESC);`,

	`CREATE TABLE IF NOT EXISTS runs (
		run_id TEXT PRIMARY KEY,
		batch_id TEXT NOT NULL DEFAULT '',
		run_path TEXT NOT NULL UNIQUE,
		bundle_id TEXT NOT NULL DEFAULT '',
		bundle_sha256 TEXT NOT NULL DEFAULT '',
		model_name TEXT NOT NULL DEFAULT '',
		model_path TEXT NOT NULL DEFAULT '',
		engine_name TEXT NOT NULL DEFAULT '',
		engine_family TEXT NOT NULL DEFAULT '',
		backend TEXT NOT NULL DEFAULT '',
		context_size INTEGER NOT NULL DEFAULT 0,
		reasoning_mode TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT '',
		completeness TEXT NOT NULL DEFAULT '',
		sealed INTEGER NOT NULL DEFAULT 0,
		passed_cases INTEGER NOT NULL DEFAULT 0,
		valid_cases INTEGER NOT NULL DEFAULT 0,
		total_cases INTEGER NOT NULL DEFAULT 0,
		decode_tps REAL,
		output_tps REAL,
		prefill_tps REAL,
		peak_memory_bytes INTEGER,
		started_at TEXT NOT NULL DEFAULT '',
		finished_at TEXT NOT NULL DEFAULT '',
		summary_json TEXT NOT NULL DEFAULT '{}',
		updated_at TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_runs_finished_at ON runs(finished_at DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_runs_batch_id ON runs(batch_id);`,
	`CREATE INDEX IF NOT EXISTS idx_runs_model_engine ON runs(model_name, engine_name);`,

	`CREATE TABLE IF NOT EXISTS run_cases (
		run_id TEXT NOT NULL,
		ord INTEGER NOT NULL,
		case_id TEXT NOT NULL,
		category TEXT NOT NULL DEFAULT '',
		execution_state TEXT NOT NULL DEFAULT '',
		quality_state TEXT NOT NULL DEFAULT '',
		prompt_tokens INTEGER,
		completion_tokens INTEGER,
		ttft_ms REAL,
		decode_tps REAL,
		output_tps REAL,
		duration_ms REAL,
		payload_json TEXT NOT NULL DEFAULT '{}',
		PRIMARY KEY (run_id, ord),
		FOREIGN KEY (run_id) REFERENCES runs(run_id) ON DELETE CASCADE
	);`,
	`CREATE INDEX IF NOT EXISTS idx_run_cases_run_case ON run_cases(run_id, case_id);`,

	`CREATE TABLE IF NOT EXISTS run_telemetry (
		run_id TEXT NOT NULL,
		seq INTEGER NOT NULL,
		recorded_at TEXT NOT NULL,
		cpu_pct REAL,
		rss_bytes INTEGER,
		vram_bytes INTEGER,
		gpu_util_pct REAL,
		power_watts REAL,
		payload_json TEXT NOT NULL DEFAULT '{}',
		PRIMARY KEY (run_id, seq),
		FOREIGN KEY (run_id) REFERENCES runs(run_id) ON DELETE CASCADE
	);`,

	`CREATE TABLE IF NOT EXISTS reports (
		report_id TEXT PRIMARY KEY,
		report_path TEXT NOT NULL UNIQUE,
		schema_version INTEGER NOT NULL DEFAULT 3,
		modified_at TEXT NOT NULL,
		run_count INTEGER NOT NULL DEFAULT 0,
		summary_json TEXT NOT NULL DEFAULT '{}',
		updated_at TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_reports_modified_at ON reports(modified_at DESC);`,

	`CREATE TABLE IF NOT EXISTS report_runs (
		report_id TEXT NOT NULL,
		ord INTEGER NOT NULL,
		run_id TEXT NOT NULL,
		run_path TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (report_id, ord),
		FOREIGN KEY (report_id) REFERENCES reports(report_id) ON DELETE CASCADE
	);`,
	`CREATE INDEX IF NOT EXISTS idx_report_runs_run_id ON report_runs(run_id);`,

	// --- Orchestration & Business State Tables ---
	`CREATE TABLE IF NOT EXISTS exclusivity_records (
		kind TEXT NOT NULL CHECK(kind IN ('run', 'report')),
		target_id TEXT NOT NULL,
		status TEXT NOT NULL,
		details_json TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL,
		PRIMARY KEY (kind, target_id)
	);`,
	`CREATE INDEX IF NOT EXISTS idx_exclusivity_updated_at ON exclusivity_records(updated_at DESC);`,

	`CREATE TABLE IF NOT EXISTS matrix_runs (
		matrix_id TEXT PRIMARY KEY,
		output_dir TEXT NOT NULL UNIQUE,
		status TEXT NOT NULL DEFAULT '',
		plan_sha256 TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		payload_json TEXT NOT NULL DEFAULT '{}'
	);`,
	`CREATE INDEX IF NOT EXISTS idx_matrix_runs_updated_at ON matrix_runs(updated_at DESC);`,

	`CREATE TABLE IF NOT EXISTS matrix_trials (
		matrix_id TEXT NOT NULL,
		trial_id TEXT NOT NULL,
		attempt INTEGER NOT NULL DEFAULT 1,
		status TEXT NOT NULL DEFAULT '',
		run_id TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL,
		payload_json TEXT NOT NULL DEFAULT '{}',
		PRIMARY KEY (matrix_id, trial_id, attempt),
		FOREIGN KEY (matrix_id) REFERENCES matrix_runs(matrix_id) ON DELETE CASCADE
	);`,

	`CREATE TABLE IF NOT EXISTS sweeps (
		sweep_id TEXT PRIMARY KEY,
		schema_version INTEGER NOT NULL DEFAULT 1,
		node_id TEXT NOT NULL DEFAULT 'local',
		state TEXT NOT NULL,
		mode TEXT NOT NULL DEFAULT '',
		family TEXT NOT NULL DEFAULT '',
		bundle TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		header_json TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_sweeps_updated_at ON sweeps(updated_at DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_sweeps_created_at ON sweeps(created_at DESC);`,

	`CREATE TABLE IF NOT EXISTS sweep_items (
		sweep_id TEXT NOT NULL,
		item_index INTEGER NOT NULL,
		round INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL,
		run_id TEXT NOT NULL DEFAULT '',
		item_json TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		PRIMARY KEY (sweep_id, item_index),
		FOREIGN KEY (sweep_id) REFERENCES sweeps(sweep_id) ON DELETE CASCADE
	);`,
	`CREATE INDEX IF NOT EXISTS idx_sweep_items_sweep_status ON sweep_items(sweep_id, status);`,

	`CREATE TABLE IF NOT EXISTS tuning_ledger (
		source TEXT NOT NULL,
		run_id TEXT NOT NULL,
		variant TEXT NOT NULL,
		recorded_at TEXT NOT NULL DEFAULT '',
		engine TEXT NOT NULL DEFAULT '',
		family TEXT NOT NULL DEFAULT '',
		model TEXT NOT NULL DEFAULT '',
		verdict TEXT NOT NULL DEFAULT '',
		entry_json TEXT NOT NULL,
		PRIMARY KEY (source, run_id, variant)
	);`,
	`CREATE INDEX IF NOT EXISTS idx_tuning_ledger_run ON tuning_ledger(source, run_id);`,
	`CREATE INDEX IF NOT EXISTS idx_tuning_ledger_model_engine ON tuning_ledger(model, engine);`,

	`CREATE TABLE IF NOT EXISTS context_speed_tasks (
		task_id TEXT PRIMARY KEY,
		state TEXT NOT NULL,
		stage TEXT NOT NULL DEFAULT '',
		batch_path TEXT NOT NULL DEFAULT '',
		plan_path TEXT NOT NULL DEFAULT '',
		plan_sha256 TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		task_json TEXT NOT NULL,
		result_json TEXT NOT NULL DEFAULT ''
	);`,
	`CREATE INDEX IF NOT EXISTS idx_context_speed_tasks_updated_at ON context_speed_tasks(updated_at DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_context_speed_tasks_created_at ON context_speed_tasks(created_at DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_context_speed_tasks_batch_path ON context_speed_tasks(batch_path);`,

	`CREATE TABLE IF NOT EXISTS diagnostics (
		diag_id TEXT PRIMARY KEY,
		kind TEXT NOT NULL,
		target_id TEXT NOT NULL DEFAULT '',
		severity TEXT NOT NULL DEFAULT 'info',
		created_at TEXT NOT NULL,
		payload_json TEXT NOT NULL DEFAULT '{}'
	);`,
	`CREATE INDEX IF NOT EXISTS idx_diagnostics_created_at ON diagnostics(created_at DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_diagnostics_target ON diagnostics(kind, target_id);`,

	`PRAGMA user_version = 1;`,
}

func migrateWorkspaceDB(ctx context.Context, db *DB) error {
	var version int
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&version); err != nil {
		return fmt.Errorf("store: read workspace user_version: %w", err)
	}
	if version > WorkspaceSchemaVersion {
		return fmt.Errorf("store: unsupported workspace.db schema version %d > %d", version, WorkspaceSchemaVersion)
	}
	if version == WorkspaceSchemaVersion {
		return nil
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if version < 1 {
			for _, stmt := range workspaceSchemaV1DDL {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("store: apply workspace schema v1: %w", err)
				}
			}
		}
		return nil
	})
}
