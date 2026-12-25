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
	"inferyard/internal/tuning"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	StudioDBFileName, studioSchemaVersion = "studio.db", 2
	studioSchemaV1SQL                     = `CREATE TABLE IF NOT EXISTS studio_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL); CREATE TABLE IF NOT EXISTS chat_sessions (session_id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', target_id TEXT NOT NULL DEFAULT '', params_json TEXT NOT NULL, updated_at TEXT NOT NULL); CREATE INDEX IF NOT EXISTS idx_chat_sessions_updated_at ON chat_sessions(updated_at DESC); CREATE TABLE IF NOT EXISTS chat_messages (session_id TEXT NOT NULL, ord INTEGER NOT NULL, message_id TEXT NOT NULL, role TEXT NOT NULL, content TEXT NOT NULL DEFAULT '', thinking TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT '', model_label TEXT NOT NULL DEFAULT '', engine_label TEXT NOT NULL DEFAULT '', error_text TEXT NOT NULL DEFAULT '', metrics_json TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL, PRIMARY KEY (session_id, ord), FOREIGN KEY (session_id) REFERENCES chat_sessions(session_id) ON DELETE CASCADE); CREATE INDEX IF NOT EXISTS idx_chat_messages_session_msg ON chat_messages(session_id, message_id); CREATE TABLE IF NOT EXISTS service_presets (scope_key TEXT NOT NULL, node_id TEXT NOT NULL, model TEXT NOT NULL, engine TEXT NOT NULL, preset_name TEXT NOT NULL, port INTEGER NOT NULL DEFAULT 0, lan_access INTEGER NOT NULL DEFAULT 0, context_size INTEGER NOT NULL DEFAULT 0, gpu_layers INTEGER, threads INTEGER, extra_args_json TEXT NOT NULL DEFAULT '[]', formal INTEGER NOT NULL DEFAULT 0, strata_tuning_json TEXT NOT NULL DEFAULT '', last_started_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, PRIMARY KEY (scope_key, node_id, model, engine, preset_name)); CREATE INDEX IF NOT EXISTS idx_service_presets_scope_node ON service_presets(scope_key, node_id, last_started_at DESC); CREATE TABLE IF NOT EXISTS service_exits (scope_key TEXT NOT NULL, notice_id TEXT NOT NULL, service_id TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', engine TEXT NOT NULL DEFAULT '', created_ord INTEGER NOT NULL DEFAULT 0, payload_json TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (scope_key, notice_id)); CREATE INDEX IF NOT EXISTS idx_service_exits_scope_ord ON service_exits(scope_key, created_ord DESC); CREATE TABLE IF NOT EXISTS remote_nodes (node_id TEXT PRIMARY KEY, transport TEXT NOT NULL, display_name TEXT NOT NULL DEFAULT '', hostname TEXT NOT NULL DEFAULT '', platform TEXT NOT NULL DEFAULT '', revoked INTEGER NOT NULL DEFAULT 0, record_json TEXT NOT NULL, updated_at TEXT NOT NULL); CREATE INDEX IF NOT EXISTS idx_remote_nodes_revoked ON remote_nodes(revoked); CREATE TABLE IF NOT EXISTS remote_reports_cache (scope_key TEXT NOT NULL, node_id TEXT NOT NULL, remote_report_id TEXT NOT NULL, modified_at TEXT NOT NULL, meta_json TEXT NOT NULL, summary_runs_json TEXT NOT NULL DEFAULT '[]', studio_json BLOB NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (scope_key, node_id, remote_report_id)); CREATE INDEX IF NOT EXISTS idx_remote_reports_scope_node ON remote_reports_cache(scope_key, node_id, modified_at DESC); CREATE TABLE IF NOT EXISTS kv_cache (cache_key TEXT PRIMARY KEY, value_json TEXT NOT NULL, expires_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL); CREATE INDEX IF NOT EXISTS idx_kv_cache_expires_at ON kv_cache(expires_at); PRAGMA user_version = 2;`
)

type (
	dbCloser interface {
		comparable
		Close() error
	}
	lazyDB[T dbCloser] struct {
		mu     sync.Mutex
		closed bool
		path   string
		handle T
	}
	serviceDBs struct {
		ws     lazyDB[*store.WorkspaceDB]
		studio lazyDB[*studioDB]
	}
	studioDB             struct{ db *store.DB }
	remoteReportCacheRow struct {
		ScopeKey, NodeID, RemoteReportID, ModifiedAt, MetaJSON, SummaryRunsJSON, UpdatedAt string
		StudioJSON                                                                         []byte
	}
	cachedRunInputs struct {
		engineFamily, modelPath, reasoningMode string
		contextSize                            int64
	}
)

func (l *lazyDB[T]) open(dir, fileName string, create bool, opener func(string) (T, error)) (zero T, canonDir string, err error) {
	if strings.TrimSpace(dir) == "" || isSymlinkPath(dir) {
		return zero, "", pick(strings.TrimSpace(dir) == "", error(nil), store.ErrSymlinkRefused)
	}
	if canonDir, err = canonical(dir); err != nil || !filepath.IsAbs(canonDir) {
		return zero, "", store.ErrInvalidPath
	}
	exists := true
	if !create {
		if info, e := os.Lstat(filepath.Join(canonDir, fileName)); os.IsNotExist(e) {
			exists = false
		} else if e != nil || info.Mode()&os.ModeSymlink != 0 {
			return zero, canonDir, cmp.Or(e, store.ErrSymlinkRefused)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return zero, canonDir, store.ErrClosed
	}
	if (l.handle != zero && l.path == canonDir) || !exists {
		return pick(l.path == canonDir, l.handle, zero), canonDir, nil
	}
	if l.handle != zero {
		_ = l.handle.Close()
		l.handle, l.path = zero, ""
	}
	h, err := opener(canonDir)
	if err == nil {
		l.handle, l.path = h, canonDir
	}
	return h, canonDir, err
}
func (l *lazyDB[T]) close(permanent bool) {
	var zero T
	l.mu.Lock()
	h := l.handle
	l.closed, l.path, l.handle = l.closed || permanent, "", zero
	l.mu.Unlock()
	if h != zero {
		_ = h.Close()
	}
}
func (l *lazyDB[T]) current() T { l.mu.Lock(); defer l.mu.Unlock(); return l.handle }

func openWSDB(dir string) (*store.WorkspaceDB, error) {
	return store.OpenWorkspaceDB(dir, store.OpenOptions{RootDir: dir, AllowDeleteFallback: true})
}
func openStudioDB(settingsDir string) (*studioDB, error) {
	db, err := store.Open(filepath.Join(settingsDir, StudioDBFileName), store.OpenOptions{RootDir: settingsDir, AllowDeleteFallback: true})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var ver int
	if err = db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err == nil && ver > studioSchemaVersion {
		err = fmt.Errorf("studio_db: unsupported schema version %d > %d", ver, studioSchemaVersion)
	} else if err == nil && ver == 0 {
		err = db.WriteTx(ctx, func(tx *sql.Tx) error { _, e := tx.ExecContext(ctx, studioSchemaV1SQL); return e })
	} else if err == nil && ver < studioSchemaVersion {
		err = db.WriteTx(ctx, func(tx *sql.Tx) error {
			if _, e := tx.ExecContext(ctx, `ALTER TABLE service_presets ADD COLUMN strata_tuning_json TEXT NOT NULL DEFAULT '';`); e != nil && !strings.Contains(strings.ToLower(e.Error()), "duplicate column") {
				return e
			}
			_, e := tx.ExecContext(ctx, `PRAGMA user_version = 2;`)
			return e
		})
	}
	if err != nil {
		_ = db.Close()
		return nil, err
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
func (d *studioDB) queryOneStr(ctx context.Context, query string, args ...any) (val string, ok bool, err error) {
	if d == nil || d.db == nil {
		return "", false, store.ErrClosed
	}
	if err = d.db.Reader.QueryRowContext(ctx, query, args...).Scan(&val); err == sql.ErrNoRows {
		return "", false, nil
	}
	return val, err == nil, err
}
func (d *studioDB) scanRows(ctx context.Context, query string, scan func(*sql.Rows) error, args ...any) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	rows, err := d.db.Reader.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
func (s *Service) studioDB(create bool) (*studioDB, error) {
	if s == nil || strings.TrimSpace(s.settingsPath) == "" {
		return nil, nil
	}
	sdb, _, err := s.dbs.studio.open(filepath.Dir(s.settingsPath), StudioDBFileName, create, openStudioDB)
	return sdb, err
}
func normalizeStudioScopeKey(wsRoot string) string { return cleanOrCanonical(wsRoot) }
func optStrPtr(s string) *string                   { return pick(s == "", (*string)(nil), &s) }
func formatTimeUTC(t time.Time) string {
	return pick(t.IsZero(), time.Now(), t).UTC().Format(time.RFC3339Nano)
}
func parseTimeOrZero(s string) time.Time { t, _ := time.Parse(time.RFC3339Nano, s); return t }
func withDBTimeout[T comparable](db T, d time.Duration, fn func(context.Context, T) error) error {
	var zero T
	if db == zero {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return fn(ctx, db)
}
func (s *Service) withStudioDB(create bool, fn func(context.Context, *studioDB) error) error {
	sdb, err := s.studioDB(create)
	return cmp.Or(err, withDBTimeout(sdb, 5*time.Second, fn))
}
func (s *Service) withWorkspaceDB(wsRoot string, create bool, fn func(context.Context, *store.WorkspaceDB) error) (bool, error) {
	if s == nil {
		return false, nil
	}
	if wsRoot == "" {
		wsRoot = s.currentWorkspaceRoot()
	}
	wdb, _, err := s.dbs.ws.open(wsRoot, store.WorkspaceDBFileName, create, openWSDB)
	if err != nil || wdb == nil {
		return false, err
	}
	return true, withDBTimeout(wdb, 5*time.Second, fn)
}
func (s *Service) withWorkspaceDBRead(fn func(context.Context, *store.WorkspaceDB) error) error {
	return withDBTimeout(s.workspaceDBForRead(), 3*time.Second, fn)
}
func (s *Service) getStudioKV(key string) (val string, ok bool) {
	return val, s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) (err error) {
		val, ok, err = sdb.queryOneStr(ctx, `SELECT value_json FROM kv_cache WHERE cache_key = ?;`, key)
		return err
	}) == nil && ok
}
func (s *Service) setStudioKV(key, valueJSON, expiresAt string) (ran bool) {
	return s.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
		ran = true
		return sdb.execWrite(ctx, `INSERT INTO kv_cache (cache_key, value_json, expires_at, updated_at) VALUES (?, ?, ?, ?) ON CONFLICT(cache_key) DO UPDATE SET value_json=excluded.value_json, expires_at=excluded.expires_at, updated_at=excluded.updated_at;`, key, valueJSON, expiresAt, now())
	}) == nil && ran
}

type SidebarPrefs struct {
	Collapsed bool    `json:"collapsed"`
	Width     float32 `json:"width,omitempty"`
}

const studioMetaSidebarPrefsKey = "ui:sidebar_prefs"

func (s *Service) SidebarPrefs() SidebarPrefs {
	var prefs SidebarPrefs
	if s == nil {
		return prefs
	}
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		raw, ok, err := sdb.queryOneStr(ctx, `SELECT value FROM studio_meta WHERE key = ?;`, studioMetaSidebarPrefsKey)
		if err != nil || !ok || strings.TrimSpace(raw) == "" {
			return err
		}
		_ = json.Unmarshal([]byte(raw), &prefs)
		return nil
	})
	return prefs
}

func (s *Service) SaveSidebarPrefs(prefs SidebarPrefs) {
	if s == nil {
		return
	}
	raw, err := json.Marshal(prefs)
	if err != nil {
		return
	}
	_ = s.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
		return sdb.execWrite(ctx, `INSERT INTO studio_meta (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at;`, studioMetaSidebarPrefsKey, string(raw), now())
	})
}
func (d *studioDB) loadChatSessions(ctx context.Context, limit int) (sessions []ChatSession, err error) {
	err = d.scanRows(ctx, `SELECT session_id, title, target_id, params_json, updated_at FROM chat_sessions ORDER BY updated_at DESC, session_id ASC LIMIT ?;`, func(r *sql.Rows) error {
		var s ChatSession
		var paramsJSON, updatedStr string
		if err := r.Scan(&s.ID, &s.Title, &s.TargetID, &paramsJSON, &updatedStr); err != nil {
			return err
		}
		_ = json.Unmarshal([]byte(paramsJSON), &s.Params)
		s.Params, s.UpdatedAt, sessions = normalizeChatParams(s.Params), parseTimeOrZero(updatedStr), append(sessions, s)
		return nil
	}, cmp.Or(limit, maxChatSessions))
	if err != nil || len(sessions) == 0 {
		return sessions, err
	}
	bySess := make(map[string][]ChatMessage, len(sessions))
	err = d.scanRows(ctx, `SELECT session_id, message_id, role, content, thinking, status, model_label, engine_label, error_text, metrics_json, created_at FROM chat_messages ORDER BY session_id ASC, ord ASC;`, func(r *sql.Rows) error {
		var sid, metricsJSON, createdStr string
		var m ChatMessage
		if err := r.Scan(&sid, &m.ID, &m.Role, &m.Content, &m.Thinking, &m.Status, &m.ModelLabel, &m.EngineLabel, &m.ErrorText, &metricsJSON, &createdStr); err != nil {
			return err
		}
		_ = json.Unmarshal([]byte(metricsJSON), &m.Metrics)
		m.CreatedAt, m.Status = parseTimeOrZero(createdStr), pick(m.Status == ChatStatusThinking || m.Status == ChatStatusStreaming, ChatStatusStopped, m.Status)
		bySess[sid] = append(bySess[sid], m)
		return nil
	})
	for i := range sessions {
		sessions[i].Messages = bySess[sessions[i].ID]
	}
	return sessions, err
}
func (d *studioDB) upsertChatSession(ctx context.Context, sess ChatSession, withMessages bool) error {
	paramsRaw, err := json.Marshal(normalizeChatParams(sess.Params))
	if err != nil {
		return err
	}
	return d.writeTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO chat_sessions (session_id, title, target_id, params_json, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(session_id) DO UPDATE SET title=excluded.title, target_id=excluded.target_id, params_json=excluded.params_json, updated_at=excluded.updated_at;`, sess.ID, sess.Title, sess.TargetID, string(paramsRaw), formatTimeUTC(sess.UpdatedAt)); err != nil {
			return err
		}
		if withMessages {
			if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE session_id = ?;`, sess.ID); err != nil {
				return err
			}
			for i, m := range sess.Messages {
				if metricsRaw, err := json.Marshal(m.Metrics); err != nil {
					return err
				} else if _, err = tx.ExecContext(ctx, `INSERT INTO chat_messages (session_id, ord, message_id, role, content, thinking, status, model_label, engine_label, error_text, metrics_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`, sess.ID, i, m.ID, m.Role, m.Content, m.Thinking, m.Status, m.ModelLabel, m.EngineLabel, m.ErrorText, string(metricsRaw), formatTimeUTC(m.CreatedAt)); err != nil {
					return err
				}
			}
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM chat_sessions WHERE session_id NOT IN (SELECT session_id FROM chat_sessions ORDER BY updated_at DESC, session_id ASC LIMIT ?);`, maxChatSessions)
		return err
	})
}
func (d *studioDB) loadRemoteNodes(ctx context.Context) (map[string]NodeRecord, string, error) {
	out := map[string]NodeRecord{}
	if err := d.scanRows(ctx, `SELECT record_json FROM remote_nodes;`, func(r *sql.Rows) error {
		var raw string
		var rec NodeRecord
		if err := r.Scan(&raw); err != nil {
			return err
		}
		if json.Unmarshal([]byte(raw), &rec) == nil && validNodeID(rec.NodeID) && (rec.Transport == NodeTransportMTLS || rec.Transport == NodeTransportSSH) {
			rec.DisplayName, out[rec.NodeID] = cmp.Or(rec.DisplayName, rec.Hostname), rec
		}
		return nil
	}); err != nil {
		return nil, "", err
	}
	localName, _, err := d.queryOneStr(ctx, `SELECT value FROM studio_meta WHERE key = ?;`, "nodes:local_display_name")
	return out, localName, err
}
func (d *studioDB) saveRemoteNodes(ctx context.Context, records []NodeRecord, localDisplayName string) error {
	ts := now()
	return d.writeTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM remote_nodes;`); err != nil {
			return err
		}
		for _, r := range records {
			if !validNodeID(r.NodeID) {
				continue
			}
			if raw, err := json.Marshal(r); err != nil {
				return err
			} else if _, err = tx.ExecContext(ctx, `INSERT INTO remote_nodes (node_id, transport, display_name, hostname, platform, revoked, record_json, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?);`, r.NodeID, r.Transport, r.DisplayName, r.Hostname, r.Platform, pick(r.Revoked, 1, 0), string(raw), ts); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO studio_meta (key, value, updated_at) VALUES ('nodes:local_display_name', ?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at;`, localDisplayName, ts)
		return err
	})
}
func queryRemoteReportField[T any](d *studioDB, ctx context.Context, col, scopeKey, nodeID, remoteReportID string) (val T, updatedAt string, found bool, err error) {
	if d == nil || d.db == nil {
		return val, "", false, store.ErrClosed
	}
	if err = d.db.Reader.QueryRowContext(ctx, `SELECT `+col+`, updated_at FROM remote_reports_cache WHERE scope_key=? AND node_id=? AND remote_report_id=?;`, scopeKey, nodeID, remoteReportID).Scan(&val, &updatedAt); err == sql.ErrNoRows {
		return val, "", false, nil
	}
	return val, updatedAt, err == nil, err
}
func (d *studioDB) getRemoteReportMeta(ctx context.Context, scopeKey, nodeID, remoteReportID string) (string, string, bool, error) {
	return queryRemoteReportField[string](d, ctx, "meta_json", scopeKey, nodeID, remoteReportID)
}
func (d *studioDB) listRemoteReportSummaries(ctx context.Context, scopeKey, nodeID string) (out []remoteReportCacheRow, err error) {
	return out, d.scanRows(ctx, `SELECT node_id, remote_report_id, modified_at, meta_json, summary_runs_json, updated_at FROM remote_reports_cache WHERE scope_key = ? AND (? = '' OR node_id = ?) ORDER BY modified_at DESC, node_id ASC, remote_report_id ASC;`, func(r *sql.Rows) error {
		row := remoteReportCacheRow{ScopeKey: scopeKey}
		err := r.Scan(&row.NodeID, &row.RemoteReportID, &row.ModifiedAt, &row.MetaJSON, &row.SummaryRunsJSON, &row.UpdatedAt)
		if err == nil {
			out = append(out, row)
		}
		return err
	}, scopeKey, nodeID, nodeID)
}
func (d *studioDB) listServicePresets(ctx context.Context, scopeKey, nodeID string) (out []ServicePreset, err error) {
	return out, d.scanRows(ctx, `SELECT node_id, preset_name, model, engine, port, lan_access, context_size, gpu_layers, threads, extra_args_json, formal, strata_tuning_json, last_started_at FROM service_presets WHERE scope_key=? AND node_id=? ORDER BY last_started_at DESC, preset_name ASC;`, func(r *sql.Rows) error {
		var p ServicePreset
		var lanInt, formalInt int
		var extraJSON, tuneJSON string
		if err := r.Scan(&p.NodeID, &p.PresetName, &p.Model, &p.Engine, &p.Port, &lanInt, &p.ContextSize, &p.GPULayers, &p.Threads, &extraJSON, &formalInt, &tuneJSON, &p.LastStartedAt); err != nil {
			return err
		}
		p.LANAccess, p.Formal = lanInt != 0, formalInt != 0
		if extraJSON != "" && extraJSON != "[]" && extraJSON != "null" {
			_ = json.Unmarshal([]byte(extraJSON), &p.ExtraArgs)
		}
		if tuneJSON != "" && tuneJSON != "{}" && tuneJSON != "null" {
			var ov tuning.StrataTuneOverlay
			if json.Unmarshal([]byte(tuneJSON), &ov) == nil && !ov.IsEmpty() {
				p.StrataTuning = &ov
			}
		}
		out = append(out, p)
		return nil
	}, scopeKey, nodeID)
}
func (d *studioDB) saveServicePreset(ctx context.Context, scopeKey string, p ServicePreset, allowOverwrite bool) (existed bool, err error) {
	extraRaw, err := json.Marshal(pick(p.ExtraArgs != nil, p.ExtraArgs, []string{}))
	if err != nil {
		return false, err
	}
	tuneJSON := ""
	if p.StrataTuning != nil && !p.StrataTuning.IsEmpty() {
		raw, err := json.Marshal(p.StrataTuning)
		if err != nil {
			return false, err
		}
		tuneJSON = string(raw)
	}
	q := `INSERT ` + pickStr(allowOverwrite, "", "OR IGNORE ") + `INTO service_presets (scope_key, node_id, model, engine, preset_name, port, lan_access, context_size, gpu_layers, threads, extra_args_json, formal, strata_tuning_json, last_started_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)` +
		pickStr(allowOverwrite, ` ON CONFLICT(scope_key, node_id, model, engine, preset_name) DO UPDATE SET port=excluded.port, lan_access=excluded.lan_access, context_size=excluded.context_size, gpu_layers=excluded.gpu_layers, threads=excluded.threads, extra_args_json=excluded.extra_args_json, formal=excluded.formal, strata_tuning_json=excluded.strata_tuning_json, last_started_at=excluded.last_started_at, updated_at=excluded.updated_at`, "") + `;`
	return existed, d.writeTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, q, scopeKey, p.NodeID, p.Model, p.Engine, p.PresetName, p.Port, pick(p.LANAccess, 1, 0), p.ContextSize, p.GPULayers, p.Threads, string(extraRaw), pick(p.Formal, 1, 0), tuneJSON, p.LastStartedAt, now())
		if err == nil && !allowOverwrite {
			n, _ := res.RowsAffected()
			existed = n == 0
		}
		return err
	})
}
func (d *studioDB) deleteServicePresets(ctx context.Context, scopeKey, nodeID string, keys []ServicePresetKey) (removed int, err error) {
	return removed, d.writeTx(ctx, func(tx *sql.Tx) error {
		for _, k := range keys {
			res, err := tx.ExecContext(ctx, `DELETE FROM service_presets WHERE scope_key=? AND node_id=? AND model=? AND engine=? AND preset_name=?;`, scopeKey, nodeID, k.Model, k.Engine, k.PresetName)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			removed += int(max(n, 0))
		}
		return nil
	})
}
func (d *studioDB) listServiceExits(ctx context.Context, scopeKey string) (out []ServiceExitNotice, err error) {
	return out, d.scanRows(ctx, `SELECT payload_json FROM service_exits WHERE scope_key = ? ORDER BY created_ord DESC, rowid DESC;`, func(r *sql.Rows) error {
		var raw string
		var n ServiceExitNotice
		if err := r.Scan(&raw); err != nil {
			return err
		}
		if json.Unmarshal([]byte(raw), &n) == nil && n.ID != "" && !n.Dismissed {
			out = append(out, n)
		}
		return nil
	}, scopeKey)
}
func (d *studioDB) deleteServiceExitsByService(ctx context.Context, scopeKey, serviceID, model, engine string) error {
	return d.execWrite(ctx, `DELETE FROM service_exits WHERE scope_key = ? AND ((? != '' AND service_id = ?) OR (? != '' AND ? != '' AND model = ? AND engine = ?));`, scopeKey, serviceID, serviceID, model, engine, model, engine)
}
func (s *Service) wsRootFrom(u UserSettings) string {
	if s.paths != nil && strings.TrimSpace(s.paths.Workspace) != "" {
		return strings.TrimSpace(s.paths.Workspace)
	}
	return strings.TrimSpace(str(workspaceRoot(u)))
}
func (s *Service) currentWorkspaceRoot() string {
	if s == nil {
		return ""
	}
	return s.wsRootFrom(s.userSettings())
}
func (s *Service) currentWorkspaceRootLocked() string {
	if s == nil {
		return ""
	}
	return s.wsRootFrom(s.settings)
}
func (s *Service) closeWorkspaceDBMode(permanent bool) {
	if s != nil {
		s.dbs.ws.close(permanent)
	}
}
func (s *Service) workspaceDBOpen(requireInit bool) *store.WorkspaceDB {
	ws := s.currentWorkspaceRoot()
	if !isNonSymlinkDir(ws) || (requireInit && !isInitializedWorkspace(ws) && !regularFileExists(filepath.Join(ws, store.WorkspaceDBFileName))) {
		return nil
	}
	wdb, _, _ := s.dbs.ws.open(ws, store.WorkspaceDBFileName, true, openWSDB)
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
	relCtx, cancel := context.WithTimeout(normalizeProgressCtx(ctx), 5*time.Second)
	defer cancel()
	if wdb := s.dbs.ws.current(); wdb != nil {
		_ = wdb.DB().ReleaseMemoryForModel(relCtx)
	}
	if sdb := s.dbs.studio.current(); sdb != nil {
		_ = sdb.db.ReleaseMemoryForModel(relCtx)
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
