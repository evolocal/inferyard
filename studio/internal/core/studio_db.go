package core

import (
	"context"
	"database/sql"
	"fmt"
	"inferyard/internal/store"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	StudioDBFileName    = "studio.db"
	studioSchemaVersion = 1
)

var studioSchemaV1DDL = []string{
	`CREATE TABLE IF NOT EXISTS studio_meta (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);`,

	`CREATE TABLE IF NOT EXISTS chat_sessions (
		session_id TEXT PRIMARY KEY,
		title TEXT NOT NULL DEFAULT '',
		target_id TEXT NOT NULL DEFAULT '',
		params_json TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_chat_sessions_updated_at ON chat_sessions(updated_at DESC);`,

	`CREATE TABLE IF NOT EXISTS chat_messages (
		session_id TEXT NOT NULL,
		ord INTEGER NOT NULL,
		message_id TEXT NOT NULL,
		role TEXT NOT NULL,
		content TEXT NOT NULL DEFAULT '',
		thinking TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT '',
		model_label TEXT NOT NULL DEFAULT '',
		engine_label TEXT NOT NULL DEFAULT '',
		error_text TEXT NOT NULL DEFAULT '',
		metrics_json TEXT NOT NULL DEFAULT '{}',
		created_at TEXT NOT NULL,
		PRIMARY KEY (session_id, ord),
		FOREIGN KEY (session_id) REFERENCES chat_sessions(session_id) ON DELETE CASCADE
	);`,
	`CREATE INDEX IF NOT EXISTS idx_chat_messages_session_msg ON chat_messages(session_id, message_id);`,

	`CREATE TABLE IF NOT EXISTS service_presets (
		scope_key TEXT NOT NULL,
		node_id TEXT NOT NULL,
		model TEXT NOT NULL,
		engine TEXT NOT NULL,
		preset_name TEXT NOT NULL,
		port INTEGER NOT NULL DEFAULT 0,
		lan_access INTEGER NOT NULL DEFAULT 0,
		context_size INTEGER NOT NULL DEFAULT 0,
		gpu_layers INTEGER,
		threads INTEGER,
		extra_args_json TEXT NOT NULL DEFAULT '[]',
		formal INTEGER NOT NULL DEFAULT 0,
		last_started_at TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL,
		PRIMARY KEY (scope_key, node_id, model, engine, preset_name)
	);`,
	`CREATE INDEX IF NOT EXISTS idx_service_presets_scope_node ON service_presets(scope_key, node_id, last_started_at DESC);`,

	`CREATE TABLE IF NOT EXISTS service_exits (
		scope_key TEXT NOT NULL,
		notice_id TEXT NOT NULL,
		service_id TEXT NOT NULL DEFAULT '',
		model TEXT NOT NULL DEFAULT '',
		engine TEXT NOT NULL DEFAULT '',
		created_ord INTEGER NOT NULL DEFAULT 0,
		payload_json TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		PRIMARY KEY (scope_key, notice_id)
	);`,
	`CREATE INDEX IF NOT EXISTS idx_service_exits_scope_ord ON service_exits(scope_key, created_ord DESC);`,

	`CREATE TABLE IF NOT EXISTS remote_nodes (
		node_id TEXT PRIMARY KEY,
		transport TEXT NOT NULL,
		display_name TEXT NOT NULL DEFAULT '',
		hostname TEXT NOT NULL DEFAULT '',
		platform TEXT NOT NULL DEFAULT '',
		revoked INTEGER NOT NULL DEFAULT 0,
		record_json TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_remote_nodes_revoked ON remote_nodes(revoked);`,

	`CREATE TABLE IF NOT EXISTS remote_reports_cache (
		scope_key TEXT NOT NULL,
		node_id TEXT NOT NULL,
		remote_report_id TEXT NOT NULL,
		modified_at TEXT NOT NULL,
		meta_json TEXT NOT NULL,
		summary_runs_json TEXT NOT NULL DEFAULT '[]',
		studio_json BLOB NOT NULL,
		updated_at TEXT NOT NULL,
		PRIMARY KEY (scope_key, node_id, remote_report_id)
	);`,
	`CREATE INDEX IF NOT EXISTS idx_remote_reports_scope_node ON remote_reports_cache(scope_key, node_id, modified_at DESC);`,

	`CREATE TABLE IF NOT EXISTS kv_cache (
		cache_key TEXT PRIMARY KEY,
		value_json TEXT NOT NULL,
		expires_at TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_kv_cache_expires_at ON kv_cache(expires_at);`,

	`PRAGMA user_version = 1;`,
}

// studioDB owns <SETTINGS_DIR>/studio.db for Studio-private single-process state.
type studioDB struct {
	db *store.DB
}

func openStudioDB(settingsDir string) (*studioDB, error) {
	dbPath := filepath.Join(settingsDir, StudioDBFileName)
	db, err := store.Open(dbPath, store.OpenOptions{
		RootDir:             settingsDir,
		AllowDeleteFallback: true,
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := migrateStudioDB(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &studioDB{db: db}, nil
}

func migrateStudioDB(ctx context.Context, db *store.DB) error {
	var ver int
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil {
		return fmt.Errorf("studio_db: read user_version: %w", err)
	}
	if ver > studioSchemaVersion {
		return fmt.Errorf("studio_db: unsupported schema version %d > %d", ver, studioSchemaVersion)
	}
	if ver == studioSchemaVersion {
		return nil
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if ver < 1 {
			for _, stmt := range studioSchemaV1DDL {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("studio_db: migrate v1: %w", err)
				}
			}
		}
		return nil
	})
}

func (d *studioDB) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	return d.db.Close()
}

func (d *studioDB) getMeta(ctx context.Context, key string) (string, bool, error) {
	if d == nil || d.db == nil {
		return "", false, store.ErrClosed
	}
	var val string
	err := d.db.Reader.QueryRowContext(ctx, `SELECT value FROM studio_meta WHERE key = ?;`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func (d *studioDB) setMeta(ctx context.Context, key, value string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO studio_meta (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;
		`, key, value, now())
		return err
	})
}

// getKV fetches a JSON entry from kv_cache.
func (d *studioDB) getKV(ctx context.Context, key string) (string, bool, error) {
	if d == nil || d.db == nil {
		return "", false, store.ErrClosed
	}
	var val string
	err := d.db.Reader.QueryRowContext(ctx, `SELECT value_json FROM kv_cache WHERE cache_key = ?;`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// setKV upserts a JSON entry into kv_cache.
func (d *studioDB) setKV(ctx context.Context, key, valueJSON, expiresAt string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO kv_cache (cache_key, value_json, expires_at, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(cache_key) DO UPDATE SET
				value_json = excluded.value_json,
				expires_at = excluded.expires_at,
				updated_at = excluded.updated_at;
		`, key, valueJSON, expiresAt, now())
		return err
	})
}

// studioDB returns the lazy-opened <SETTINGS_DIR>/studio.db. Safe to call while holding Service.mu
// because settingsPath is immutable after New and studioMu is a strict leaf lock.
func (s *Service) studioDB(create bool) (*studioDB, error) {
	if s == nil {
		return nil, nil
	}
	settingsPath := strings.TrimSpace(s.settingsPath)
	if settingsPath == "" {
		return nil, nil
	}
	settingsDir := filepath.Dir(settingsPath)
	if isSymlinkPath(settingsDir) {
		return nil, store.ErrSymlinkRefused
	}
	canonDir, err := canonical(settingsDir)
	if err != nil || !filepath.IsAbs(canonDir) {
		return nil, store.ErrInvalidPath
	}

	s.dbs.studioMu.Lock()
	defer s.dbs.studioMu.Unlock()
	if s.dbs.studioClosed {
		return nil, store.ErrClosed
	}
	if s.dbs.studioDB != nil && s.dbs.studioPath == canonDir {
		return s.dbs.studioDB, nil
	}
	if !create {
		dbPath := filepath.Join(canonDir, StudioDBFileName)
		info, statErr := os.Lstat(dbPath)
		if os.IsNotExist(statErr) {
			return nil, nil
		}
		if statErr != nil {
			return nil, statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, store.ErrSymlinkRefused
		}
	}
	if s.dbs.studioDB != nil {
		_ = s.dbs.studioDB.Close()
		s.dbs.studioDB = nil
		s.dbs.studioPath = ""
	}
	sdb, err := openStudioDB(canonDir)
	if err != nil {
		return nil, err
	}
	s.dbs.studioDB = sdb
	s.dbs.studioPath = canonDir
	return sdb, nil
}

func normalizeStudioScopeKey(wsRoot string) string {
	trimmed := strings.TrimSpace(wsRoot)
	if trimmed == "" {
		return ""
	}
	if canon, err := canonical(trimmed); err == nil && canon != "" {
		return canon
	}
	return filepath.Clean(trimmed)
}

func (s *Service) getStudioKV(key string) (string, bool) {
	sdb, err := s.studioDB(false)
	if err != nil || sdb == nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	val, ok, err := sdb.getKV(ctx, key)
	if err != nil || !ok {
		return "", false
	}
	return val, true
}

func (s *Service) setStudioKV(key, valueJSON, expiresAt string) bool {
	sdb, err := s.studioDB(true)
	if err != nil || sdb == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return sdb.setKV(ctx, key, valueJSON, expiresAt) == nil
}
