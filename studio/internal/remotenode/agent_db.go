package remotenode

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/internal/fileio"
	"inferyard/internal/logging"
	"inferyard/internal/store"
)

const (
	AgentDBFileName      = "remote-agent.db"
	agentDBSchemaVersion = 2
	kvKeyWorkspace       = "workspace"
	kvKeyModelRoots      = "model_roots"
	kvKeyAutostart       = "autostart"
	agentDBTimeout       = 15 * time.Second
	agentDBSchemaDDL     = `
CREATE TABLE IF NOT EXISTS agent_config_kv (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS remote_services (service_id TEXT PRIMARY KEY, receipt_json TEXT NOT NULL, status TEXT NOT NULL DEFAULT '', port INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_remote_services_status ON remote_services(status);
CREATE INDEX IF NOT EXISTS idx_remote_services_port ON remote_services(port);
CREATE TABLE IF NOT EXISTS remote_jobs (job_id TEXT PRIMARY KEY, state TEXT NOT NULL DEFAULT '', cancel_requested INTEGER NOT NULL DEFAULT 0, job_json TEXT NOT NULL, agent_bench_result_json TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_remote_jobs_state ON remote_jobs(state);
PRAGMA user_version = 2;`
)

type remoteJobRow struct {
	JobID, State, JobJSON, AgentBenchResultJSON, UpdatedAt string
	CancelRequested                                        bool
}

type agentDB struct{ db *store.DB }

type agentDBRef struct {
	stateDir string
	mu       sync.Mutex
	db       *agentDB
	closed   bool
}

func openAgentDB(stateDir string) (*agentDB, error) {
	return catchVal(func() *agentDB {
		resolved := filepath.Clean(strings.TrimSpace(stateDir))
		mustErr(resolved != "" && resolved != ".", "remotenode: stateDir is required for remote-agent.db")
		db := must(store.Open(filepath.Join(resolved, AgentDBFileName), store.OpenOptions{RootDir: resolved, SynchronousFull: true, AllowDeleteFallback: true}))
		ok := false
		defer func() {
			if !ok {
				if cErr := db.Close(); cErr != nil {
					logging.Component("remotenode").Warn("remotenode_db_close_failed", "stage", "open_rollback", "error", cErr)
				}
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		var ver int
		check(db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver))
		mustErr(ver <= agentDBSchemaVersion, fmt.Sprintf("remotenode: unsupported remote-agent.db schema version %d > %d", ver, agentDBSchemaVersion))
		if ver < agentDBSchemaVersion {
			check(db.WriteTx(ctx, func(tx *sql.Tx) error {
				if ver == 1 {
					if _, alterErr := tx.ExecContext(ctx, `ALTER TABLE remote_jobs ADD COLUMN agent_bench_result_json TEXT NOT NULL DEFAULT '';`); alterErr != nil {
						logging.Component("remotenode").Debug("remotenode_db_alter_v1_column_skipped", "error", alterErr)
					}
				}
				_, e := tx.ExecContext(ctx, agentDBSchemaDDL)
				return e
			}))
		}
		ok = true
		return &agentDB{db: db}
	})
}

func (d *agentDB) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	return d.db.Close()
}

func agentDBNowUTC() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func agentDBFileExists(stateDir string) bool {
	return strings.TrimSpace(stateDir) != "" && fileio.IsRegularNonSymlink(filepath.Join(stateDir, AgentDBFileName))
}

func (h *agentDBRef) Close() error {
	if h == nil {
		return nil
	}
	return withLockVal(&h.mu, func() *agentDB { d := h.db; h.closed, h.db = true, nil; return d }).Close()
}

func withAgentDBCtx(ref *agentDBRef, stateDir string, create bool, fn func(context.Context, *agentDB) error) error {
	if ref != nil {
		ref.mu.Lock()
		if ref.db == nil && !ref.closed && (create || agentDBFileExists(ref.stateDir)) {
			if opened, err := openAgentDB(ref.stateDir); err != nil {
				ref.mu.Unlock()
				return err
			} else {
				ref.db = opened
			}
		}
		if ref.db != nil || !ref.closed {
			ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
			err := fn(ctx, ref.db)
			cancel()
			ref.mu.Unlock()
			return err
		}
		stateDir = ref.stateDir
		ref.mu.Unlock()
	}
	if strings.TrimSpace(stateDir) == "" || (!create && !agentDBFileExists(stateDir)) {
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return fn(ctx, nil)
	}
	db, err := openAgentDB(stateDir)
	if err != nil {
		return err
	}
	defer func() {
		if cErr := db.Close(); cErr != nil {
			logging.Component("remotenode").Warn("remotenode_db_close_failed", "stage", "ephemeral_ctx", "error", cErr)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
	defer cancel()
	return fn(ctx, db)
}

func readDB[T any](ref *agentDBRef, stateDir string, fn func(context.Context, *agentDB) (T, error)) (out T, err error) {
	err = withAgentDBCtx(ref, stateDir, false, func(ctx context.Context, db *agentDB) error {
		if db == nil {
			return nil
		}
		var rErr error
		out, rErr = fn(ctx, db)
		return rErr
	})
	return
}

func execDBWrite(ref *agentDBRef, stateDir string, create bool, query string, args ...any) error {
	return withAgentDBCtx(ref, stateDir, create, func(ctx context.Context, db *agentDB) error {
		if db == nil {
			return nil
		}
		return db.execWrite(ctx, query, args...)
	})
}

func queryDBExists(ref *agentDBRef, stateDir, query string, args ...any) (bool, error) {
	return readDB(ref, stateDir, func(ctx context.Context, db *agentDB) (bool, error) {
		var one int
		err := db.db.Reader.QueryRowContext(ctx, query, args...).Scan(&one)
		return err == nil, pick[error](err == sql.ErrNoRows, nil, err)
	})
}

func queryDBJobs(ref *agentDBRef, stateDir, where string, args ...any) []remoteJobRow {
	rows, err := readDB(ref, stateDir, func(ctx context.Context, db *agentDB) ([]remoteJobRow, error) {
		return db.queryJobs(ctx, where, args...)
	})
	if err != nil {
		logging.Component("remotenode").Warn("remotenode_db_query_jobs_failed", "error", err)
	}
	return rows
}

func setConfigKVJSON(ref *agentDBRef, stateDir, key string, val any) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	return withAgentDBCtx(ref, stateDir, true, func(ctx context.Context, db *agentDB) error { return db.SetConfigKV(ctx, key, string(raw)) })
}

func getConfigKV(ref *agentDBRef, stateDir, key string) (v string, ok bool) {
	if _, err := readDB(ref, stateDir, func(ctx context.Context, db *agentDB) (int, error) {
		scanErr := db.db.Reader.QueryRowContext(ctx, `SELECT value_json FROM agent_config_kv WHERE key = ?;`, key).Scan(&v)
		if scanErr == nil {
			ok = true
			return 0, nil
		}
		if errors.Is(scanErr, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, scanErr
	}); err != nil {
		logging.Component("remotenode").Warn("remotenode_db_config_kv_read_failed", "key", key, "error", err)
	}
	return
}

func (d *agentDB) execWrite(ctx context.Context, query string, args ...any) error {
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, query, args...); return err })
}

func (d *agentDB) SetConfigKV(ctx context.Context, key, valueJSON string) error {
	return d.execWrite(ctx, `INSERT INTO agent_config_kv (key, value_json, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at;`, key, valueJSON, agentDBNowUTC())
}

type dbQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func queryDBRows[T any](ctx context.Context, r dbQuerier, query string, args []any, scan func(*sql.Rows) (T, bool, error)) ([]T, error) {
	rows, err := r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cErr := rows.Close(); cErr != nil {
			logging.Component("remotenode").Debug("remotenode_db_rows_close_failed", "error", cErr)
		}
	}()
	var out []T
	for rows.Next() {
		if item, keep, sErr := scan(rows); sErr != nil {
			return nil, sErr
		} else if keep {
			out = append(out, item)
		}
	}
	return out, rows.Err()
}

func (d *agentDB) queryServices(ctx context.Context, query string, args ...any) ([]ServiceRecord, error) {
	return queryDBRows(ctx, d.db.Reader, query, args, func(rows *sql.Rows) (ServiceRecord, bool, error) {
		var sid, raw string
		var rec ServiceRecord
		if err := rows.Scan(&sid, &raw); err != nil || json.Unmarshal([]byte(raw), &rec) != nil || (sid != "" && rec.ServiceID != sid) {
			return rec, false, err
		}
		rec.Endpoint, rec.State = cmp.Or(rec.Endpoint, resolveServiceEndpoint(rec)), cmp.Or(rec.State, rec.Status)
		return rec, true, nil
	})
}

func (d *agentDB) UpsertRemoteJobsBatch(ctx context.Context, rows []remoteJobRow) error {
	if len(rows) == 0 {
		return nil
	}
	now := agentDBNowUTC()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx, `INSERT INTO remote_jobs (job_id, state, cancel_requested, job_json, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(job_id) DO UPDATE SET state = excluded.state, cancel_requested = MAX(remote_jobs.cancel_requested, excluded.cancel_requested), job_json = excluded.job_json, updated_at = excluded.updated_at WHERE remote_jobs.state NOT IN ('done', 'failed', 'cancelled');`,
				r.JobID, r.State, pick(r.CancelRequested, 1, 0), r.JobJSON, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *agentDB) queryJobs(ctx context.Context, where string, args ...any) ([]remoteJobRow, error) {
	return queryDBRows(ctx, d.db.Reader, `SELECT job_id, state, cancel_requested, job_json, agent_bench_result_json, updated_at FROM remote_jobs `+where+`;`, args, func(rows *sql.Rows) (remoteJobRow, bool, error) {
		var r remoteJobRow
		var c int
		err := rows.Scan(&r.JobID, &r.State, &c, &r.JobJSON, &r.AgentBenchResultJSON, &r.UpdatedAt)
		r.CancelRequested = c != 0
		return r, true, err
	})
}

func (d *agentDB) ReconcileActiveRemoteJobs(ctx context.Context, finishedAt string) (int, error) {
	updated := 0
	err := d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		return catchErr(func() {
			stale := must(queryDBRows(ctx, tx, `SELECT job_id, job_json FROM remote_jobs WHERE state IN ('running', 'starting', 'queued');`, nil, func(rows *sql.Rows) ([2]string, bool, error) {
				var it [2]string
				return it, true, rows.Scan(&it[0], &it[1])
			}))
			now := agentDBNowUTC()
			for _, it := range stale {
				doc, dErr := decodeJSONObject([]byte(it[1]))
				if dErr != nil {
					logging.Component("remotenode").Warn("remotenode_reconcile_job_json_invalid", "job_id", it[0], "error", dErr)
				}
				if doc == nil {
					doc = map[string]any{"job_id": it[0]}
				}
				doc["task_id"], doc["state"], doc["status"] = cmp.Or(stringField(doc, "task_id"), it[0]), "failed", "failed"
				doc["code"] = pick[any](doc["code"] == nil, 4, doc["code"])
				doc["finished_at"], doc["error"] = cmp.Or(stringField(doc, "finished_at"), finishedAt), jobErrMap("agent_restarted", "node agent restarted before benchmark completed", []string{"agent_restarted"})
				rawNext, mErr := json.Marshal(doc)
				if mErr != nil {
					logging.Component("remotenode").Warn("remotenode_reconcile_job_marshal_failed", "job_id", it[0], "error", mErr)
					continue
				}
				must(tx.ExecContext(ctx, `UPDATE remote_jobs SET state = 'failed', job_json = ?, updated_at = ? WHERE job_id = ?;`, string(rawNext), now, it[0]))
				updated++
			}
		})
	})
	return updated, err
}
