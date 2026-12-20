package remotenode

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/internal/store"
)

const (
	// AgentDBFileName is the standalone SQLite control-plane database for remotenode.
	// It is strictly separate from localnode's node.db so both daemons can safely share
	// ~/.inferyard/node without contending on SQLite write locks.
	AgentDBFileName      = "remote-agent.db"
	agentDBSchemaVersion = 1

	kvKeyWorkspace        = "workspace"
	kvKeyModelRoots       = "model_roots"
	kvKeyAutostart        = "autostart"
	kvKeyMigratedServices = "migrated:services"
	kvKeyMigratedJobs     = "migrated:jobs"

	agentDBTimeout = 5 * time.Second
)

var agentDBSchemaV1DDL = []string{
	`CREATE TABLE IF NOT EXISTS agent_config_kv (
		key TEXT PRIMARY KEY,
		value_json TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);`,
	`CREATE TABLE IF NOT EXISTS remote_services (
		service_id TEXT PRIMARY KEY,
		receipt_json TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT '',
		port INTEGER NOT NULL DEFAULT 0,
		updated_at TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_remote_services_status ON remote_services(status);`,
	`CREATE INDEX IF NOT EXISTS idx_remote_services_port ON remote_services(port);`,
	`CREATE TABLE IF NOT EXISTS remote_jobs (
		job_id TEXT PRIMARY KEY,
		state TEXT NOT NULL DEFAULT '',
		cancel_requested INTEGER NOT NULL DEFAULT 0,
		job_json TEXT NOT NULL,
		context_speed_result_json TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_remote_jobs_state ON remote_jobs(state);`,
	`PRAGMA user_version = 1;`,
}

type remoteJobRow struct {
	JobID                  string
	State                  string
	CancelRequested        bool
	JobJSON                string
	ContextSpeedResultJSON string
	UpdatedAt              string
}

type agentDB struct {
	db       *store.DB
	stateDir string
}

func openAgentDB(stateDir string) (*agentDB, error) {
	resolved := filepath.Clean(strings.TrimSpace(stateDir))
	if resolved == "" || resolved == "." {
		return nil, errors.New("remotenode: stateDir is required for remote-agent.db")
	}
	dbPath := filepath.Join(resolved, AgentDBFileName)
	db, err := store.Open(dbPath, store.OpenOptions{
		RootDir:             resolved,
		SynchronousFull:     true,
		AllowDeleteFallback: true,
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := migrateAgentDB(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &agentDB{db: db, stateDir: resolved}, nil
}

func migrateAgentDB(ctx context.Context, db *store.DB) error {
	var version int
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&version); err != nil {
		return fmt.Errorf("remotenode: read remote-agent.db user_version: %w", err)
	}
	if version > agentDBSchemaVersion {
		return fmt.Errorf("remotenode: unsupported remote-agent.db schema version %d > %d", version, agentDBSchemaVersion)
	}
	if version == agentDBSchemaVersion {
		return nil
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if version < 1 {
			for _, stmt := range agentDBSchemaV1DDL {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("remotenode: apply remote-agent.db v1: %w", err)
				}
			}
		}
		return nil
	})
}

func (d *agentDB) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	return d.db.Close()
}

func agentDBNowUTC() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

// agentDBRef lazily opens and shares one *agentDB across Agent, ReceiptStore,
// ServiceManager, and JobManager, and cleanly checkpoints/closes it on Agent shutdown.
type agentDBRef struct {
	stateDir string
	mu       sync.RWMutex
	db       *agentDB
	closed   bool
}

func newAgentDBRef(stateDir string) *agentDBRef {
	return &agentDBRef{stateDir: filepath.Clean(strings.TrimSpace(stateDir))}
}

// withDB executes fn against the shared *agentDB when active. When create is false
// and remote-agent.db does not exist on disk yet, fn receives nil without creating files.
// If the ref has already been closed, falls back to a scoped short-lived open+close
// so post-shutdown queries never leak open file handles.
func (h *agentDBRef) withDB(create bool, fn func(db *agentDB) error) error {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	if h.db != nil {
		err := fn(h.db)
		h.mu.RUnlock()
		return err
	}
	closed := h.closed
	stateDir := h.stateDir
	h.mu.RUnlock()

	if closed {
		return withEphemeralAgentDB(stateDir, create, fn)
	}

	h.mu.Lock()
	if h.db != nil {
		// Upgrade avoided: release write lock and run under read lock.
		h.mu.Unlock()
		h.mu.RLock()
		if h.db != nil {
			err := fn(h.db)
			h.mu.RUnlock()
			return err
		}
		h.mu.RUnlock()
		return withEphemeralAgentDB(stateDir, create, fn)
	}
	if h.closed {
		h.mu.Unlock()
		return withEphemeralAgentDB(stateDir, create, fn)
	}
	if !create && !agentDBFileExists(h.stateDir) {
		h.mu.Unlock()
		return fn(nil)
	}
	opened, err := openAgentDB(h.stateDir)
	if err != nil {
		h.mu.Unlock()
		return err
	}
	h.db = opened
	h.mu.Unlock()

	h.mu.RLock()
	if h.db != nil {
		err = fn(h.db)
		h.mu.RUnlock()
		return err
	}
	h.mu.RUnlock()
	return withEphemeralAgentDB(stateDir, create, fn)
}

func (h *agentDBRef) Close() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	h.closed = true
	db := h.db
	h.db = nil
	h.mu.Unlock()
	if db == nil {
		return nil
	}
	return db.Close()
}

func agentDBFileExists(stateDir string) bool {
	if strings.TrimSpace(stateDir) == "" {
		return false
	}
	info, err := os.Lstat(filepath.Join(stateDir, AgentDBFileName))
	return err == nil && !isLinkOrReparse(info) && info.Mode().IsRegular()
}

func withEphemeralAgentDB(stateDir string, create bool, fn func(db *agentDB) error) error {
	if strings.TrimSpace(stateDir) == "" {
		return fn(nil)
	}
	if !create && !agentDBFileExists(stateDir) {
		return fn(nil)
	}
	db, err := openAgentDB(stateDir)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return fn(db)
}

func withAgentDB(ref *agentDBRef, stateDir string, create bool, fn func(db *agentDB) error) error {
	if ref != nil {
		return ref.withDB(create, fn)
	}
	return withEphemeralAgentDB(stateDir, create, fn)
}

// --- agent_config_kv ---

func (d *agentDB) GetConfigKV(ctx context.Context, key string) (string, bool, error) {
	if d == nil || d.db == nil {
		return "", false, store.ErrClosed
	}
	var val string
	err := d.db.Reader.QueryRowContext(ctx, `SELECT value_json FROM agent_config_kv WHERE key = ?;`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func (d *agentDB) SetConfigKV(ctx context.Context, key, valueJSON string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO agent_config_kv (key, value_json, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at;
		`, key, valueJSON, agentDBNowUTC())
		return err
	})
}

func (d *agentDB) ImportConfigKVIfAbsent(ctx context.Context, key, valueJSON string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO agent_config_kv (key, value_json, updated_at) VALUES (?, ?, ?);
		`, key, valueJSON, agentDBNowUTC())
		return err
	})
}

func (d *agentDB) DeleteConfigKV(ctx context.Context, key string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM agent_config_kv WHERE key = ?;`, key)
		return err
	})
}

// --- remote_services ---

func (d *agentDB) UpsertRemoteService(ctx context.Context, rec ServiceRecord) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	if rec.Endpoint == "" {
		rec.Endpoint = resolveServiceEndpoint(rec)
	}
	if rec.State == "" {
		rec.State = rec.Status
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO remote_services (service_id, receipt_json, status, port, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(service_id) DO UPDATE SET
				receipt_json = excluded.receipt_json,
				status = excluded.status,
				port = excluded.port,
				updated_at = excluded.updated_at;
		`, rec.ServiceID, string(raw), rec.Status, rec.Port, agentDBNowUTC())
		return err
	})
}

func (d *agentDB) ImportRemoteServicesIfAbsent(ctx context.Context, recs []ServiceRecord, markerKey string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	now := agentDBNowUTC()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, rec := range recs {
			if rec.Endpoint == "" {
				rec.Endpoint = resolveServiceEndpoint(rec)
			}
			if rec.State == "" {
				rec.State = rec.Status
			}
			raw, err := json.Marshal(rec)
			if err != nil {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO remote_services (service_id, receipt_json, status, port, updated_at)
				VALUES (?, ?, ?, ?, ?);
			`, rec.ServiceID, string(raw), rec.Status, rec.Port, now); err != nil {
				return err
			}
		}
		if markerKey != "" {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO agent_config_kv (key, value_json, updated_at) VALUES (?, '"1"', ?)
				ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at;
			`, markerKey, now)
			return err
		}
		return nil
	})
}

func (d *agentDB) GetRemoteService(ctx context.Context, serviceID string) (ServiceRecord, bool, error) {
	if d == nil || d.db == nil {
		return ServiceRecord{}, false, store.ErrClosed
	}
	var raw string
	err := d.db.Reader.QueryRowContext(ctx, `
		SELECT receipt_json FROM remote_services WHERE service_id = ?;
	`, serviceID).Scan(&raw)
	if err == sql.ErrNoRows {
		return ServiceRecord{}, false, nil
	}
	if err != nil {
		return ServiceRecord{}, false, err
	}
	rec, err := decodeServiceRecordJSON(serviceID, []byte(raw))
	if err != nil {
		return ServiceRecord{}, false, err
	}
	return rec, true, nil
}

func (d *agentDB) HasRemoteService(ctx context.Context, serviceID string) (bool, error) {
	if d == nil || d.db == nil {
		return false, store.ErrClosed
	}
	var one int
	err := d.db.Reader.QueryRowContext(ctx, `SELECT 1 FROM remote_services WHERE service_id = ? LIMIT 1;`, serviceID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func (d *agentDB) ListRemoteServices(ctx context.Context) ([]ServiceRecord, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	rows, err := d.db.Reader.QueryContext(ctx, `
		SELECT service_id, receipt_json FROM remote_services ORDER BY service_id ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []ServiceRecord
	for rows.Next() {
		var sid, raw string
		if err := rows.Scan(&sid, &raw); err != nil {
			return nil, err
		}
		if rec, err := decodeServiceRecordJSON(sid, []byte(raw)); err == nil {
			out = append(out, rec)
		}
	}
	return out, rows.Err()
}

func (d *agentDB) ListRemoteServicesByPort(ctx context.Context, port int) ([]ServiceRecord, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	rows, err := d.db.Reader.QueryContext(ctx, `
		SELECT service_id, receipt_json
		FROM remote_services
		WHERE port = ? AND status IN ('', 'starting', 'running')
		ORDER BY service_id ASC;
	`, port)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []ServiceRecord
	for rows.Next() {
		var sid, raw string
		if err := rows.Scan(&sid, &raw); err != nil {
			return nil, err
		}
		if rec, err := decodeServiceRecordJSON(sid, []byte(raw)); err == nil {
			out = append(out, rec)
		}
	}
	return out, rows.Err()
}

func (d *agentDB) DeleteRemoteService(ctx context.Context, serviceID string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM remote_services WHERE service_id = ?;`, serviceID)
		return err
	})
}

func decodeServiceRecordJSON(expectedID string, raw []byte) (ServiceRecord, error) {
	var rec ServiceRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return ServiceRecord{}, fmt.Errorf("decode service receipt: %w", err)
	}
	if expectedID != "" && rec.ServiceID != expectedID {
		return ServiceRecord{}, ErrServiceNotFound
	}
	if rec.Endpoint == "" {
		rec.Endpoint = resolveServiceEndpoint(rec)
	}
	if rec.State == "" {
		rec.State = rec.Status
	}
	return rec, nil
}

// --- remote_jobs ---

func (d *agentDB) UpsertRemoteJob(ctx context.Context, jobID, state string, cancelRequested bool, jobJSON string) error {
	return d.UpsertRemoteJobsBatch(ctx, []remoteJobRow{{
		JobID:           jobID,
		State:           state,
		CancelRequested: cancelRequested,
		JobJSON:         jobJSON,
	}})
}

func (d *agentDB) UpsertRemoteJobsBatch(ctx context.Context, rows []remoteJobRow) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	if len(rows) == 0 {
		return nil
	}
	now := agentDBNowUTC()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			cancelInt := 0
			if r.CancelRequested {
				cancelInt = 1
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO remote_jobs (job_id, state, cancel_requested, job_json, updated_at)
				VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(job_id) DO UPDATE SET
					state = excluded.state,
					cancel_requested = MAX(remote_jobs.cancel_requested, excluded.cancel_requested),
					job_json = excluded.job_json,
					updated_at = excluded.updated_at
				WHERE remote_jobs.state NOT IN ('done', 'failed', 'cancelled');
			`, r.JobID, r.State, cancelInt, r.JobJSON, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *agentDB) MarkRemoteJobCancelRequested(ctx context.Context, jobID string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE remote_jobs SET cancel_requested = 1, updated_at = ? WHERE job_id = ?;
		`, agentDBNowUTC(), jobID)
		return err
	})
}

func (d *agentDB) SetRemoteJobSpeedResult(ctx context.Context, jobID, resultJSON string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE remote_jobs SET context_speed_result_json = ?, updated_at = ? WHERE job_id = ?;
		`, resultJSON, agentDBNowUTC(), jobID)
		return err
	})
}

func (d *agentDB) ImportRemoteJobsIfAbsent(ctx context.Context, rows []remoteJobRow, markerKey string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	now := agentDBNowUTC()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			cancelInt := 0
			if r.CancelRequested {
				cancelInt = 1
			}
			ts := r.UpdatedAt
			if ts == "" {
				ts = now
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO remote_jobs (
					job_id, state, cancel_requested, job_json, context_speed_result_json, updated_at
				) VALUES (?, ?, ?, ?, ?, ?);
			`, r.JobID, r.State, cancelInt, r.JobJSON, r.ContextSpeedResultJSON, ts); err != nil {
				return err
			}
		}
		if markerKey != "" {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO agent_config_kv (key, value_json, updated_at) VALUES (?, '"1"', ?)
				ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at;
			`, markerKey, now)
			return err
		}
		return nil
	})
}

func (d *agentDB) GetRemoteJob(ctx context.Context, jobID string) (remoteJobRow, bool, error) {
	if d == nil || d.db == nil {
		return remoteJobRow{}, false, store.ErrClosed
	}
	var r remoteJobRow
	var cancelInt int
	err := d.db.Reader.QueryRowContext(ctx, `
		SELECT job_id, state, cancel_requested, job_json, context_speed_result_json, updated_at
		FROM remote_jobs WHERE job_id = ?;
	`, jobID).Scan(&r.JobID, &r.State, &cancelInt, &r.JobJSON, &r.ContextSpeedResultJSON, &r.UpdatedAt)
	if err == sql.ErrNoRows {
		return remoteJobRow{}, false, nil
	}
	if err != nil {
		return remoteJobRow{}, false, err
	}
	r.CancelRequested = cancelInt != 0
	return r, true, nil
}

func (d *agentDB) HasRemoteJob(ctx context.Context, jobID string) (bool, error) {
	if d == nil || d.db == nil {
		return false, store.ErrClosed
	}
	var one int
	err := d.db.Reader.QueryRowContext(ctx, `SELECT 1 FROM remote_jobs WHERE job_id = ? LIMIT 1;`, jobID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func (d *agentDB) HasActiveRemoteJobs(ctx context.Context) (bool, error) {
	if d == nil || d.db == nil {
		return false, store.ErrClosed
	}
	var one int
	err := d.db.Reader.QueryRowContext(ctx, `
		SELECT 1 FROM remote_jobs WHERE state IN ('running', 'starting', 'queued') LIMIT 1;
	`).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func (d *agentDB) ListRemoteJobs(ctx context.Context) ([]remoteJobRow, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	rows, err := d.db.Reader.QueryContext(ctx, `
		SELECT job_id, state, cancel_requested, job_json, context_speed_result_json, updated_at
		FROM remote_jobs ORDER BY job_id ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []remoteJobRow
	for rows.Next() {
		var r remoteJobRow
		var cancelInt int
		if err := rows.Scan(&r.JobID, &r.State, &cancelInt, &r.JobJSON, &r.ContextSpeedResultJSON, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.CancelRequested = cancelInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *agentDB) ReconcileActiveRemoteJobs(ctx context.Context, finishedAt string) (int, error) {
	if d == nil || d.db == nil {
		return 0, store.ErrClosed
	}
	updated := 0
	err := d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT job_id, job_json FROM remote_jobs WHERE state IN ('running', 'starting', 'queued');
		`)
		if err != nil {
			return err
		}
		type item struct {
			id, raw string
		}
		var stale []item
		for rows.Next() {
			var it item
			if scanErr := rows.Scan(&it.id, &it.raw); scanErr != nil {
				_ = rows.Close()
				return scanErr
			}
			stale = append(stale, it)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()

		now := agentDBNowUTC()
		for _, it := range stale {
			var doc map[string]any
			if json.Unmarshal([]byte(it.raw), &doc) != nil || doc == nil {
				doc = map[string]any{"job_id": it.id}
			}
			if _, hasTaskID := doc["task_id"]; !hasTaskID {
				doc["task_id"] = it.id
			}
			doc["state"] = "failed"
			doc["status"] = "failed"
			if code, exists := doc["code"]; !exists || code == nil {
				doc["code"] = 4
			}
			if finished, _ := doc["finished_at"].(string); finished == "" {
				doc["finished_at"] = finishedAt
			}
			doc["error"] = map[string]any{
				"code":        "agent_restarted",
				"message":     "node agent restarted before benchmark completed",
				"limitations": []string{"agent_restarted"},
			}
			rawNext, mErr := json.Marshal(doc)
			if mErr != nil {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE remote_jobs SET state = 'failed', job_json = ?, updated_at = ? WHERE job_id = ?;
			`, string(rawNext), now, it.id); err != nil {
				return err
			}
			updated++
		}
		return nil
	})
	return updated, err
}

// --- Legacy one-time migration helpers ---

func scanLegacyDiskServices(stateDir string) []ServiceRecord {
	root := filepath.Join(stateDir, servicesDirName)
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	out := make([]ServiceRecord, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !validServiceID(name) || entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		if rec, ok := readLegacyDiskServiceReceipt(stateDir, name); ok {
			out = append(out, rec)
		}
	}
	return out
}

func readLegacyDiskServiceReceipt(stateDir, serviceID string) (ServiceRecord, bool) {
	dir := filepath.Join(stateDir, servicesDirName, serviceID)
	dirInfo, err := os.Lstat(dir)
	if err != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return ServiceRecord{}, false
	}
	raw, err := readRegularNoSymlink(filepath.Join(dir, receiptFileName))
	if err != nil {
		return ServiceRecord{}, false
	}
	rec, err := decodeServiceRecordJSON(serviceID, raw)
	if err != nil {
		return ServiceRecord{}, false
	}
	return rec, true
}

func ensureLegacyServicesMigrated(ctx context.Context, db *agentDB, stateDir string) {
	if db == nil {
		return
	}
	if _, ok, err := db.GetConfigKV(ctx, kvKeyMigratedServices); err == nil && ok {
		return
	}
	recs := scanLegacyDiskServices(stateDir)
	_ = db.ImportRemoteServicesIfAbsent(ctx, recs, kvKeyMigratedServices)
}

func scanLegacyDiskJobs(stateDir string) []remoteJobRow {
	jobsDir := filepath.Join(stateDir, jobsDirName)
	entries, err := os.ReadDir(jobsDir)
	if err != nil {
		return nil
	}
	out := make([]remoteJobRow, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() || !validServiceID(ent.Name()) {
			continue
		}
		if row, ok := readLegacyDiskJobRow(stateDir, ent.Name()); ok {
			out = append(out, row)
		}
	}
	return out
}

func readLegacyDiskJobRow(stateDir, jobID string) (remoteJobRow, bool) {
	jobDir := filepath.Join(stateDir, jobsDirName, jobID)
	doc, err := readExistingJSONMap(filepath.Join(jobDir, jobFileName))
	if err != nil || len(doc) == 0 {
		return remoteJobRow{}, false
	}
	if stringField(doc, "job_id") == "" {
		return remoteJobRow{}, false
	}
	st := normalizedJobState(doc)
	doc["state"] = st
	doc["status"] = st
	if stringField(doc, "task_id") == "" {
		doc["task_id"] = doc["job_id"]
	}
	rawJob, err := json.Marshal(doc)
	if err != nil {
		return remoteJobRow{}, false
	}
	cancelRequested := isPlainRegularFile(filepath.Join(jobDir, cancelMarkerFileName))
	if b, ok := doc["cancel_requested"].(bool); ok && b {
		cancelRequested = true
	}
	var speedJSON string
	speedPath := filepath.Join(jobDir, speedResultFileName)
	if isPlainRegularFile(speedPath) {
		if rawSpeed, rErr := os.ReadFile(speedPath); rErr == nil {
			speedJSON = strings.TrimSpace(string(rawSpeed))
		}
	}
	return remoteJobRow{
		JobID:                  jobID,
		State:                  st,
		CancelRequested:        cancelRequested,
		JobJSON:                string(rawJob),
		ContextSpeedResultJSON: speedJSON,
	}, true
}

func ensureLegacyJobsMigrated(ctx context.Context, db *agentDB, stateDir string) {
	if db == nil {
		return
	}
	if _, ok, err := db.GetConfigKV(ctx, kvKeyMigratedJobs); err == nil && ok {
		return
	}
	rows := scanLegacyDiskJobs(stateDir)
	_ = db.ImportRemoteJobsIfAbsent(ctx, rows, kvKeyMigratedJobs)
}
