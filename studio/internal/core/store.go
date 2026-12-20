package core

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"inferyard/internal/community"
	"inferyard/internal/platforms"
	"inferyard/internal/store"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	StudioDBFileName    = "studio.db"
	studioSchemaVersion = 1
)

var studioSchemaV1DDL = []string{
	`CREATE TABLE IF NOT EXISTS studio_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);`,
	`CREATE TABLE IF NOT EXISTS chat_sessions (session_id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', target_id TEXT NOT NULL DEFAULT '', params_json TEXT NOT NULL, updated_at TEXT NOT NULL);`,
	`CREATE INDEX IF NOT EXISTS idx_chat_sessions_updated_at ON chat_sessions(updated_at DESC);`,
	`CREATE TABLE IF NOT EXISTS chat_messages (session_id TEXT NOT NULL, ord INTEGER NOT NULL, message_id TEXT NOT NULL, role TEXT NOT NULL, content TEXT NOT NULL DEFAULT '', thinking TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT '', model_label TEXT NOT NULL DEFAULT '', engine_label TEXT NOT NULL DEFAULT '', error_text TEXT NOT NULL DEFAULT '', metrics_json TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL, PRIMARY KEY (session_id, ord), FOREIGN KEY (session_id) REFERENCES chat_sessions(session_id) ON DELETE CASCADE);`,
	`CREATE INDEX IF NOT EXISTS idx_chat_messages_session_msg ON chat_messages(session_id, message_id);`,
	`CREATE TABLE IF NOT EXISTS service_presets (scope_key TEXT NOT NULL, node_id TEXT NOT NULL, model TEXT NOT NULL, engine TEXT NOT NULL, preset_name TEXT NOT NULL, port INTEGER NOT NULL DEFAULT 0, lan_access INTEGER NOT NULL DEFAULT 0, context_size INTEGER NOT NULL DEFAULT 0, gpu_layers INTEGER, threads INTEGER, extra_args_json TEXT NOT NULL DEFAULT '[]', formal INTEGER NOT NULL DEFAULT 0, last_started_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, PRIMARY KEY (scope_key, node_id, model, engine, preset_name));`,
	`CREATE INDEX IF NOT EXISTS idx_service_presets_scope_node ON service_presets(scope_key, node_id, last_started_at DESC);`,
	`CREATE TABLE IF NOT EXISTS service_exits (scope_key TEXT NOT NULL, notice_id TEXT NOT NULL, service_id TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', engine TEXT NOT NULL DEFAULT '', created_ord INTEGER NOT NULL DEFAULT 0, payload_json TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (scope_key, notice_id));`,
	`CREATE INDEX IF NOT EXISTS idx_service_exits_scope_ord ON service_exits(scope_key, created_ord DESC);`,
	`CREATE TABLE IF NOT EXISTS remote_nodes (node_id TEXT PRIMARY KEY, transport TEXT NOT NULL, display_name TEXT NOT NULL DEFAULT '', hostname TEXT NOT NULL DEFAULT '', platform TEXT NOT NULL DEFAULT '', revoked INTEGER NOT NULL DEFAULT 0, record_json TEXT NOT NULL, updated_at TEXT NOT NULL);`,
	`CREATE INDEX IF NOT EXISTS idx_remote_nodes_revoked ON remote_nodes(revoked);`,
	`CREATE TABLE IF NOT EXISTS remote_reports_cache (scope_key TEXT NOT NULL, node_id TEXT NOT NULL, remote_report_id TEXT NOT NULL, modified_at TEXT NOT NULL, meta_json TEXT NOT NULL, summary_runs_json TEXT NOT NULL DEFAULT '[]', studio_json BLOB NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (scope_key, node_id, remote_report_id));`,
	`CREATE INDEX IF NOT EXISTS idx_remote_reports_scope_node ON remote_reports_cache(scope_key, node_id, modified_at DESC);`,
	`CREATE TABLE IF NOT EXISTS kv_cache (cache_key TEXT PRIMARY KEY, value_json TEXT NOT NULL, expires_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL);`,
	`CREATE INDEX IF NOT EXISTS idx_kv_cache_expires_at ON kv_cache(expires_at);`,
	`PRAGMA user_version = 1;`,
}

// serviceDBs owns lazy-opened SQLite handles for workspace.db and studio.db.
// wsMu and studioMu are leaf locks and must never acquire Service.mu.
type serviceDBs struct {
	wsMu, studioMu         sync.Mutex
	wsClosed, studioClosed bool
	wsPath, studioPath     string
	wsDB                   *store.WorkspaceDB
	studioDB               *studioDB
}

type studioDB struct{ db *store.DB }

func openStudioDB(settingsDir string) (*studioDB, error) {
	db, err := store.Open(filepath.Join(settingsDir, StudioDBFileName), store.OpenOptions{RootDir: settingsDir, AllowDeleteFallback: true})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var ver int
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("studio_db: read user_version: %w", err)
	}
	if ver > studioSchemaVersion {
		_ = db.Close()
		return nil, fmt.Errorf("studio_db: unsupported schema version %d > %d", ver, studioSchemaVersion)
	}
	if ver < studioSchemaVersion {
		if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
			for _, stmt := range studioSchemaV1DDL {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("studio_db: migrate v1: %w", err)
				}
			}
			return nil
		}); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return &studioDB{db: db}, nil
}

func (d *studioDB) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	return d.db.Close()
}

func (d *studioDB) writeTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, fn)
}

func (d *studioDB) execWrite(ctx context.Context, query string, args ...any) error {
	return d.writeTx(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, query, args...); return err })
}

func (d *studioDB) queryOneStr(ctx context.Context, query string, args ...any) (string, bool, error) {
	if d == nil || d.db == nil {
		return "", false, store.ErrClosed
	}
	var val string
	err := d.db.Reader.QueryRowContext(ctx, query, args...).Scan(&val)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return val, err == nil, err
}

func checkDBPathReady(dir, fileName string, create bool) (string, bool, error) {
	if strings.TrimSpace(dir) == "" {
		return "", false, nil
	}
	if isSymlinkPath(dir) {
		return "", false, store.ErrSymlinkRefused
	}
	canonDir, err := canonical(dir)
	if err != nil || !filepath.IsAbs(canonDir) {
		return "", false, store.ErrInvalidPath
	}
	if !create {
		info, statErr := os.Lstat(filepath.Join(canonDir, fileName))
		if os.IsNotExist(statErr) {
			return canonDir, false, nil
		}
		if statErr != nil {
			return canonDir, false, statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return canonDir, false, store.ErrSymlinkRefused
		}
	}
	return canonDir, true, nil
}

func (s *Service) studioDB(create bool) (*studioDB, error) {
	if s == nil || strings.TrimSpace(s.settingsPath) == "" {
		return nil, nil
	}
	canonDir, exists, err := checkDBPathReady(filepath.Dir(s.settingsPath), StudioDBFileName, create)
	if err != nil || canonDir == "" {
		return nil, err
	}
	s.dbs.studioMu.Lock()
	defer s.dbs.studioMu.Unlock()
	if s.dbs.studioClosed {
		return nil, store.ErrClosed
	}
	if s.dbs.studioDB != nil && s.dbs.studioPath == canonDir {
		return s.dbs.studioDB, nil
	}
	if !exists {
		return nil, nil
	}
	if s.dbs.studioDB != nil {
		_ = s.dbs.studioDB.Close()
		s.dbs.studioDB, s.dbs.studioPath = nil, ""
	}
	sdb, err := openStudioDB(canonDir)
	if err != nil {
		return nil, err
	}
	s.dbs.studioDB, s.dbs.studioPath = sdb, canonDir
	return sdb, nil
}

func normalizeStudioScopeKey(wsRoot string) string {
	t := strings.TrimSpace(wsRoot)
	if t == "" {
		return ""
	}
	if c, err := canonical(t); err == nil && c != "" {
		return c
	}
	return filepath.Clean(t)
}

func (s *Service) withStudioDB(create bool, fn func(context.Context, *studioDB) error) error {
	sdb, err := s.studioDB(create)
	if err != nil || sdb == nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return fn(ctx, sdb)
}

func (s *Service) withWorkspaceDB(wsRoot string, create bool, fn func(context.Context, *store.WorkspaceDB) error) (bool, error) {
	if wsRoot == "" {
		wsRoot = s.currentWorkspaceRoot()
	}
	wdb, _, err := s.workspaceDBFor(wsRoot, create)
	if err != nil || wdb == nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return true, fn(ctx, wdb)
}

func (s *Service) withWorkspaceDBRead(fn func(context.Context, *store.WorkspaceDB) error) error {
	wdb := s.workspaceDBForRead()
	if wdb == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return fn(ctx, wdb)
}

func (s *Service) getStudioKV(key string) (string, bool) {
	var val string
	var ok bool
	err := s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		var qErr error
		val, ok, qErr = sdb.queryOneStr(ctx, `SELECT value_json FROM kv_cache WHERE cache_key = ?;`, key)
		return qErr
	})
	return val, err == nil && ok
}

func (s *Service) setStudioKV(key, valueJSON, expiresAt string) bool {
	ran := false
	err := s.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
		ran = true
		return sdb.execWrite(ctx, `INSERT INTO kv_cache (cache_key, value_json, expires_at, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(cache_key) DO UPDATE SET value_json=excluded.value_json, expires_at=excluded.expires_at, updated_at=excluded.updated_at;`,
			key, valueJSON, expiresAt, now())
	})
	return ran && err == nil
}

func formatTimeUTC(t time.Time) string {
	return pick(t.IsZero(), time.Now(), t).UTC().Format(time.RFC3339Nano)
}

// --- Chat Sessions ---

func (d *studioDB) loadChatSessions(ctx context.Context, limit int) ([]ChatSession, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	rows, err := d.db.Reader.QueryContext(ctx, `SELECT session_id, title, target_id, params_json, updated_at FROM chat_sessions ORDER BY updated_at DESC, session_id ASC LIMIT ?;`, cmp.Or(limit, maxChatSessions))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var sessions []ChatSession
	for rows.Next() {
		var s ChatSession
		var paramsJSON, updatedStr string
		if err := rows.Scan(&s.ID, &s.Title, &s.TargetID, &paramsJSON, &updatedStr); err != nil {
			return nil, err
		}
		if paramsJSON != "" {
			_ = json.Unmarshal([]byte(paramsJSON), &s.Params)
		}
		s.Params = normalizeChatParams(s.Params)
		if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
			s.UpdatedAt = t
		}
		sessions = append(sessions, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range sessions {
		mRows, err := d.db.Reader.QueryContext(ctx, `SELECT message_id, role, content, thinking, status, model_label, engine_label, error_text, metrics_json, created_at FROM chat_messages WHERE session_id = ? ORDER BY ord ASC;`, sessions[i].ID)
		if err != nil {
			return nil, err
		}
		var msgs []ChatMessage
		for mRows.Next() {
			var m ChatMessage
			var metricsJSON, createdStr string
			if err := mRows.Scan(&m.ID, &m.Role, &m.Content, &m.Thinking, &m.Status, &m.ModelLabel, &m.EngineLabel, &m.ErrorText, &metricsJSON, &createdStr); err != nil {
				_ = mRows.Close()
				return nil, err
			}
			if metricsJSON != "" && metricsJSON != "{}" {
				_ = json.Unmarshal([]byte(metricsJSON), &m.Metrics)
			}
			if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
				m.CreatedAt = t
			}
			if m.Status == ChatStatusThinking || m.Status == ChatStatusStreaming {
				m.Status = ChatStatusStopped
			}
			msgs = append(msgs, m)
		}
		err = mRows.Err()
		_ = mRows.Close()
		if err != nil {
			return nil, err
		}
		sessions[i].Messages = msgs
	}
	return sessions, nil
}

func (d *studioDB) upsertChatSession(ctx context.Context, sess ChatSession, withMessages bool) error {
	paramsRaw, err := json.Marshal(normalizeChatParams(sess.Params))
	if err != nil {
		return err
	}
	return d.writeTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO chat_sessions (session_id, title, target_id, params_json, updated_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(session_id) DO UPDATE SET title=excluded.title, target_id=excluded.target_id, params_json=excluded.params_json, updated_at=excluded.updated_at;`,
			sess.ID, sess.Title, sess.TargetID, string(paramsRaw), formatTimeUTC(sess.UpdatedAt)); err != nil {
			return err
		}
		if withMessages {
			if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE session_id = ?;`, sess.ID); err != nil {
				return err
			}
			for i, m := range sess.Messages {
				metricsRaw, err := json.Marshal(m.Metrics)
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO chat_messages (session_id, ord, message_id, role, content, thinking, status, model_label, engine_label, error_text, metrics_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
					sess.ID, i, m.ID, m.Role, m.Content, m.Thinking, m.Status, m.ModelLabel, m.EngineLabel, m.ErrorText, string(metricsRaw), formatTimeUTC(m.CreatedAt)); err != nil {
					return err
				}
			}
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM chat_sessions WHERE session_id NOT IN (SELECT session_id FROM chat_sessions ORDER BY updated_at DESC, session_id ASC LIMIT ?);`, maxChatSessions)
		return err
	})
}

// --- Remote Nodes & Remote Reports ---

func (d *studioDB) loadRemoteNodes(ctx context.Context) (map[string]NodeRecord, string, error) {
	if d == nil || d.db == nil {
		return nil, "", store.ErrClosed
	}
	out := map[string]NodeRecord{}
	rows, err := d.db.Reader.QueryContext(ctx, `SELECT record_json FROM remote_nodes;`)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, "", err
		}
		var r NodeRecord
		if json.Unmarshal([]byte(raw), &r) == nil && validNodeID(r.NodeID) && (r.Transport == NodeTransportMTLS || r.Transport == NodeTransportSSH) {
			r.DisplayName = cmp.Or(r.DisplayName, r.Hostname)
			out[r.NodeID] = r
		}
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	localName, _, err := d.queryOneStr(ctx, `SELECT value FROM studio_meta WHERE key = ?;`, "nodes:local_display_name")
	return out, localName, err
}

func (d *studioDB) saveRemoteNodes(ctx context.Context, records []NodeRecord, localDisplayName string) error {
	ts := now()
	return d.writeTx(ctx, func(tx *sql.Tx) error {
		keep := make(map[string]bool, len(records))
		for _, r := range records {
			if !validNodeID(r.NodeID) {
				continue
			}
			raw, err := json.Marshal(r)
			if err != nil {
				return err
			}
			keep[r.NodeID] = true
			if _, err := tx.ExecContext(ctx, `INSERT INTO remote_nodes (node_id, transport, display_name, hostname, platform, revoked, record_json, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(node_id) DO UPDATE SET transport=excluded.transport, display_name=excluded.display_name, hostname=excluded.hostname, platform=excluded.platform, revoked=excluded.revoked, record_json=excluded.record_json, updated_at=excluded.updated_at;`,
				r.NodeID, r.Transport, r.DisplayName, r.Hostname, r.Platform, pick(r.Revoked, 1, 0), string(raw), ts); err != nil {
				return err
			}
		}
		existingRows, err := tx.QueryContext(ctx, `SELECT node_id FROM remote_nodes;`)
		if err != nil {
			return err
		}
		var toDelete []string
		for existingRows.Next() {
			var id string
			if err := existingRows.Scan(&id); err != nil {
				_ = existingRows.Close()
				return err
			}
			if !keep[id] {
				toDelete = append(toDelete, id)
			}
		}
		_ = existingRows.Close()
		for _, id := range toDelete {
			if _, err := tx.ExecContext(ctx, `DELETE FROM remote_nodes WHERE node_id = ?;`, id); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO studio_meta (key, value, updated_at) VALUES ('nodes:local_display_name', ?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at;`, localDisplayName, ts)
		return err
	})
}

type remoteReportCacheRow struct {
	ScopeKey, NodeID, RemoteReportID, ModifiedAt, MetaJSON, SummaryRunsJSON, UpdatedAt string
	StudioJSON                                                                         []byte
}

func queryRemoteReportField[T any](d *studioDB, ctx context.Context, col, scopeKey, nodeID, remoteReportID string) (T, string, bool, error) {
	var zero, val T
	if d == nil || d.db == nil {
		return zero, "", false, store.ErrClosed
	}
	var updatedAt string
	err := d.db.Reader.QueryRowContext(ctx, `SELECT `+col+`, updated_at FROM remote_reports_cache WHERE scope_key=? AND node_id=? AND remote_report_id=?;`, scopeKey, nodeID, remoteReportID).Scan(&val, &updatedAt)
	if err == sql.ErrNoRows {
		return zero, "", false, nil
	}
	return val, updatedAt, err == nil, err
}

func (d *studioDB) getRemoteReportMeta(ctx context.Context, scopeKey, nodeID, remoteReportID string) (string, string, bool, error) {
	return queryRemoteReportField[string](d, ctx, "meta_json", scopeKey, nodeID, remoteReportID)
}

func (d *studioDB) listRemoteReportSummaries(ctx context.Context, scopeKey, nodeID string) ([]remoteReportCacheRow, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	q, args := `SELECT node_id, remote_report_id, modified_at, meta_json, summary_runs_json, updated_at FROM remote_reports_cache WHERE scope_key = ? ORDER BY modified_at DESC, node_id ASC, remote_report_id ASC;`, []any{scopeKey}
	if nodeID != "" {
		q, args = `SELECT node_id, remote_report_id, modified_at, meta_json, summary_runs_json, updated_at FROM remote_reports_cache WHERE scope_key = ? AND node_id = ? ORDER BY modified_at DESC, remote_report_id ASC;`, []any{scopeKey, nodeID}
	}
	rows, err := d.db.Reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []remoteReportCacheRow
	for rows.Next() {
		r := remoteReportCacheRow{ScopeKey: scopeKey}
		if err := rows.Scan(&r.NodeID, &r.RemoteReportID, &r.ModifiedAt, &r.MetaJSON, &r.SummaryRunsJSON, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- Service Presets & Exits ---

func (d *studioDB) listServicePresets(ctx context.Context, scopeKey, nodeID string) ([]ServicePreset, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	rows, err := d.db.Reader.QueryContext(ctx, `SELECT node_id, preset_name, model, engine, port, lan_access, context_size, gpu_layers, threads, extra_args_json, formal, last_started_at FROM service_presets WHERE scope_key=? AND node_id=? ORDER BY last_started_at DESC, preset_name ASC;`, scopeKey, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]ServicePreset, 0, 8)
	for rows.Next() {
		var p ServicePreset
		var lanInt, formalInt int
		var gpuLayers, threads sql.NullInt64
		var extraJSON string
		if err := rows.Scan(&p.NodeID, &p.PresetName, &p.Model, &p.Engine, &p.Port, &lanInt, &p.ContextSize, &gpuLayers, &threads, &extraJSON, &formalInt, &p.LastStartedAt); err != nil {
			return nil, err
		}
		p.LANAccess, p.Formal = lanInt != 0, formalInt != 0
		if gpuLayers.Valid {
			p.GPULayers = ptr(int(gpuLayers.Int64))
		}
		if threads.Valid {
			p.Threads = ptr(int(threads.Int64))
		}
		if extraJSON != "" && extraJSON != "[]" && extraJSON != "null" {
			_ = json.Unmarshal([]byte(extraJSON), &p.ExtraArgs)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *studioDB) saveServicePreset(ctx context.Context, scopeKey string, p ServicePreset, allowOverwrite bool) (existed bool, err error) {
	extraRaw, err := json.Marshal(pick(p.ExtraArgs != nil, p.ExtraArgs, []string{}))
	if err != nil {
		return false, err
	}
	var gpuAny, thrAny any
	if p.GPULayers != nil {
		gpuAny = *p.GPULayers
	}
	if p.Threads != nil {
		thrAny = *p.Threads
	}
	err = d.writeTx(ctx, func(tx *sql.Tx) error {
		if !allowOverwrite {
			var one int
			if qErr := tx.QueryRowContext(ctx, `SELECT 1 FROM service_presets WHERE scope_key=? AND node_id=? AND model=? AND engine=? AND preset_name=?;`, scopeKey, p.NodeID, p.Model, p.Engine, p.PresetName).Scan(&one); qErr == nil {
				existed = true
				return nil
			} else if qErr != sql.ErrNoRows {
				return qErr
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO service_presets (scope_key, node_id, model, engine, preset_name, port, lan_access, context_size, gpu_layers, threads, extra_args_json, formal, last_started_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(scope_key, node_id, model, engine, preset_name) DO UPDATE SET
			port=excluded.port, lan_access=excluded.lan_access, context_size=excluded.context_size, gpu_layers=excluded.gpu_layers, threads=excluded.threads, extra_args_json=excluded.extra_args_json, formal=excluded.formal, last_started_at=excluded.last_started_at, updated_at=excluded.updated_at;`,
			scopeKey, p.NodeID, p.Model, p.Engine, p.PresetName, p.Port, pick(p.LANAccess, 1, 0), p.ContextSize, gpuAny, thrAny, string(extraRaw), pick(p.Formal, 1, 0), p.LastStartedAt, now())
		return err
	})
	return existed, err
}

func (d *studioDB) deleteServicePresets(ctx context.Context, scopeKey, nodeID string, keys []ServicePresetKey) (int, error) {
	removed := 0
	err := d.writeTx(ctx, func(tx *sql.Tx) error {
		for _, k := range keys {
			res, err := tx.ExecContext(ctx, `DELETE FROM service_presets WHERE scope_key=? AND node_id=? AND model=? AND engine=? AND preset_name=?;`, scopeKey, nodeID, k.Model, k.Engine, k.PresetName)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				removed += int(n)
			}
		}
		return nil
	})
	return removed, err
}

func (d *studioDB) listServiceExits(ctx context.Context, scopeKey string) ([]ServiceExitNotice, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	rows, err := d.db.Reader.QueryContext(ctx, `SELECT payload_json FROM service_exits WHERE scope_key = ? ORDER BY created_ord DESC, rowid DESC;`, scopeKey)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ServiceExitNotice
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var n ServiceExitNotice
		if json.Unmarshal([]byte(raw), &n) == nil && n.ID != "" && !n.Dismissed {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

func (d *studioDB) deleteServiceExitsByService(ctx context.Context, scopeKey, serviceID, model, engine string) error {
	return d.writeTx(ctx, func(tx *sql.Tx) error {
		if serviceID != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM service_exits WHERE scope_key = ? AND service_id = ?;`, scopeKey, serviceID); err != nil {
				return err
			}
		}
		if model != "" && engine != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM service_exits WHERE scope_key = ? AND model = ? AND engine = ?;`, scopeKey, model, engine); err != nil {
				return err
			}
		}
		return nil
	})
}

// --- Workspace DB Lifecycle & Community Helpers ---

func (s *Service) currentWorkspaceRootFrom(u UserSettings) string {
	if s.paths != nil && strings.TrimSpace(s.paths.Workspace) != "" {
		return strings.TrimSpace(s.paths.Workspace)
	}
	return strings.TrimSpace(str(workspaceRoot(u)))
}
func (s *Service) currentWorkspaceRoot() string {
	if s == nil {
		return ""
	}
	return s.currentWorkspaceRootFrom(s.userSettings())
}
func (s *Service) currentWorkspaceRootLocked() string {
	if s == nil {
		return ""
	}
	return s.currentWorkspaceRootFrom(s.settings)
}

func (s *Service) workspaceDBFor(wsRoot string, create bool) (*store.WorkspaceDB, string, error) {
	if s == nil || strings.TrimSpace(wsRoot) == "" {
		return nil, "", nil
	}
	canonWS, exists, err := checkDBPathReady(wsRoot, store.WorkspaceDBFileName, create)
	if err != nil {
		return nil, canonWS, err
	}
	s.dbs.wsMu.Lock()
	defer s.dbs.wsMu.Unlock()
	if s.dbs.wsClosed {
		return nil, canonWS, store.ErrClosed
	}
	if s.dbs.wsDB != nil && s.dbs.wsPath == canonWS {
		return s.dbs.wsDB, canonWS, nil
	}
	if !exists {
		return nil, canonWS, nil
	}
	if s.dbs.wsDB != nil {
		_ = s.dbs.wsDB.Close()
		s.dbs.wsDB, s.dbs.wsPath = nil, ""
	}
	wdb, err := store.OpenWorkspaceDB(canonWS, store.OpenOptions{RootDir: canonWS, AllowDeleteFallback: true})
	if err != nil {
		return nil, canonWS, err
	}
	s.dbs.wsDB, s.dbs.wsPath = wdb, canonWS
	return wdb, canonWS, nil
}

func (s *Service) closeWorkspaceDBMode(permanent bool) {
	if s == nil {
		return
	}
	s.dbs.wsMu.Lock()
	if permanent {
		s.dbs.wsClosed = true
	}
	wdb := s.dbs.wsDB
	s.dbs.wsDB, s.dbs.wsPath = nil, ""
	s.dbs.wsMu.Unlock()
	if wdb != nil {
		_ = wdb.Close()
	}
}

func (s *Service) workspaceDBOpen(requireInit bool) *store.WorkspaceDB {
	ws := s.currentWorkspaceRoot()
	if info, err := os.Lstat(ws); ws == "" || err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if requireInit && !isInitializedWorkspace(ws) {
		if _, err := os.Lstat(filepath.Join(ws, store.WorkspaceDBFileName)); err != nil {
			return nil
		}
	}
	wdb, _, err := s.workspaceDBFor(ws, true)
	if err != nil {
		return nil
	}
	return wdb
}

func (s *Service) workspaceDBForRead() *store.WorkspaceDB  { return s.workspaceDBOpen(true) }
func (s *Service) workspaceDBForWrite() *store.WorkspaceDB { return s.workspaceDBOpen(false) }

func (s *Service) withWorkspaceModelCache(ctx context.Context) context.Context {
	if wdb := s.workspaceDBForRead(); wdb != nil {
		return platforms.WithGGUFMetaStore(ctx, wdb)
	}
	return ctx
}

func (s *Service) releaseDBMemoryForModel(ctx context.Context) {
	if s == nil {
		return
	}
	var dbs []*store.DB
	s.dbs.wsMu.Lock()
	if s.dbs.wsDB != nil {
		dbs = append(dbs, s.dbs.wsDB.DB())
	}
	s.dbs.wsMu.Unlock()
	s.dbs.studioMu.Lock()
	if s.dbs.studioDB != nil {
		dbs = append(dbs, s.dbs.studioDB.db)
	}
	s.dbs.studioMu.Unlock()
	if len(dbs) == 0 {
		return
	}
	relCtx, cancel := context.WithTimeout(cmp.Or(ctx, context.Background()), 5*time.Second)
	defer cancel()
	for _, db := range dbs {
		_ = db.ReleaseMemoryForModel(relCtx)
	}
}

func (s *Service) ResolveRunShareDigest(ctx context.Context, runDir, runID string) (string, error) {
	return community.ResolveRunShareDigest(ctx, s.workspaceDBForRead(), runDir, runID)
}

func (s *Service) ProjectRunForCommunity(ctx context.Context, runDir, runID string, opts community.ProjectOptions) (community.SubmissionPayload, error) {
	opts.WorkspaceDB, opts.RunID = s.workspaceDBForRead(), cmp.Or(opts.RunID, runID)
	return community.ProjectRunDir(runDir, opts)
}

func (s *Service) ProjectReportRunForCommunity(ctx context.Context, runDir string, run ReportRun, opts community.ProjectOptions) (community.SubmissionPayload, error) {
	opts.WorkspaceDB, opts.RunID = s.workspaceDBForRead(), cmp.Or(opts.RunID, run.Source.RunID)
	return community.ProjectStudioRun(runDir, community.StudioRunInputFromReportRun(run), opts)
}

type cachedRunInputs struct {
	engineFamily, modelPath, reasoningMode string
	contextSize                            int64
}

func optStrPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
