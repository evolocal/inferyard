package localnode

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"inferyard/internal/store"
	"inferyard/internal/supervisor/proctree"
)

const (
	serviceCols                  = `service_id, owner_client_id, owner_kind, cmd, args_json, pid, start_ticks, retention, state, endpoint, model, served_model, context_size, require_mlx_vlm, engine, port, log_file, workers_json, extra_args_json, origin, exit_code, exit_reason, exit_acked, created_at, updated_at`
	maxTerminalEphemeralServices = 32
	maxTerminalKeptServices      = 64
	listServicesPruneThreshold   = 128
)

type Store struct{ db *store.DB }

func OpenStore(dbPath string) (*Store, error) {
	db, err := store.Open(dbPath, store.OpenOptions{SynchronousFull: true, ReaderMaxConns: 1, Integrity: store.CheckFull})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var ver int
	if err = db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err == nil && ver > 4 {
		err = fmt.Errorf("unsupported sqlite schema version %d > 4", ver)
	} else if err == nil && ver < 4 {
		err = db.WriteTx(ctx, func(tx *sql.Tx) error {
			var stmts []string
			if ver < 1 {
				stmts = []string{
					`CREATE TABLE IF NOT EXISTS services (service_id TEXT PRIMARY KEY, owner_client_id TEXT NOT NULL, owner_kind TEXT NOT NULL, cmd TEXT NOT NULL, args_json TEXT NOT NULL, pid INTEGER NOT NULL, start_ticks INTEGER NOT NULL, retention TEXT NOT NULL CHECK(retention IN ('keep_on_exit', 'stop_with_owner')), state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);`,
					`CREATE TABLE IF NOT EXISTS jobs (job_id TEXT PRIMARY KEY, owner_client_id TEXT NOT NULL, owner_kind TEXT NOT NULL, state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);`,
				}
			}
			if ver < 2 {
				for _, col := range []string{"endpoint TEXT NOT NULL DEFAULT ''", "model TEXT NOT NULL DEFAULT ''", "engine TEXT NOT NULL DEFAULT ''", "port INTEGER NOT NULL DEFAULT 0", "log_file TEXT NOT NULL DEFAULT ''", "workers_json TEXT NOT NULL DEFAULT ''", "extra_args_json TEXT NOT NULL DEFAULT ''", "origin TEXT NOT NULL DEFAULT ''"} {
					stmts = append(stmts, "ALTER TABLE services ADD COLUMN "+col+";")
				}
			}
			if ver < 3 {
				for _, col := range []string{"served_model TEXT NOT NULL DEFAULT ''", "context_size INTEGER NOT NULL DEFAULT 0", "require_mlx_vlm INTEGER NOT NULL DEFAULT 0"} {
					stmts = append(stmts, "ALTER TABLE services ADD COLUMN "+col+";")
				}
			}
			for _, col := range []string{"exit_code INTEGER", "exit_reason TEXT NOT NULL DEFAULT ''", "exit_acked INTEGER NOT NULL DEFAULT 0"} {
				stmts = append(stmts, "ALTER TABLE services ADD COLUMN "+col+";")
			}
			for _, stmt := range append(stmts, "PRAGMA user_version = 4;") {
				if _, e := tx.ExecContext(ctx, stmt); e != nil {
					return e
				}
			}
			return nil
		})
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	st := &Store{db: db}
	_ = st.PruneTerminalServices(ctx)
	return st, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}
func (s *Store) IntegrityCheck(ctx context.Context) (string, error) {
	if err := s.db.IntegrityCheck(ctx); err != nil {
		return "", err
	}
	return "ok", nil
}
func (s *Store) execTx(ctx context.Context, q string, args ...any) (res sql.Result, err error) {
	return res, s.db.WriteTx(ctx, func(tx *sql.Tx) error { res, err = tx.ExecContext(ctx, q, args...); return err })
}
func queryAll[T any](ctx context.Context, qer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, scan func(*sql.Rows) (T, error), q string, args ...any) (out []T, err error) {
	rows, err := qer.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		item, e := scan(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
func marshalSlice[T any](items []T, empty string) string {
	if len(items) == 0 {
		return empty
	}
	b, _ := json.Marshal(items)
	return string(b)
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func nullableInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func isTerminalServiceState(state string) bool {
	return state == ServiceStateStopped || state == ServiceStateExited || state == "failed"
}

func pruneTerminalServicesTx(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM services WHERE service_id IN (
		SELECT service_id FROM services
		WHERE state IN (?,?,?) AND (retention = ? OR origin = ?)
		ORDER BY updated_at DESC, created_at DESC, service_id DESC
		LIMIT -1 OFFSET ?
	);`, ServiceStateStopped, ServiceStateExited, "failed", RetentionStopWithOwner, "benchmark", maxTerminalEphemeralServices); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM services WHERE service_id IN (
		SELECT service_id FROM services
		WHERE (state IN (?,?) OR (state = ? AND exit_acked = 1)) AND retention != ? AND origin != ?
		ORDER BY updated_at DESC, created_at DESC, service_id DESC
		LIMIT -1 OFFSET ?
	);`, ServiceStateStopped, "failed", ServiceStateExited, RetentionStopWithOwner, "benchmark", maxTerminalKeptServices)
	return err
}

func (s *Store) PruneTerminalServices(ctx context.Context) error {
	return s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		return pruneTerminalServicesTx(ctx, tx)
	})
}

func (s *Store) UpsertService(ctx context.Context, r ServiceRecord) error {
	return s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO services (`+serviceCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(service_id) DO UPDATE SET owner_client_id=excluded.owner_client_id, owner_kind=excluded.owner_kind, cmd=excluded.cmd, args_json=excluded.args_json, pid=excluded.pid, start_ticks=excluded.start_ticks, retention=excluded.retention, state=excluded.state, endpoint=excluded.endpoint, model=excluded.model, served_model=excluded.served_model, context_size=excluded.context_size, require_mlx_vlm=excluded.require_mlx_vlm, engine=excluded.engine, port=excluded.port, log_file=excluded.log_file, workers_json=excluded.workers_json, extra_args_json=excluded.extra_args_json, origin=excluded.origin, exit_code=excluded.exit_code, exit_reason=excluded.exit_reason, exit_acked=excluded.exit_acked, created_at=excluded.created_at, updated_at=excluded.updated_at;`,
			r.ServiceID, r.OwnerClientID, r.OwnerKind, r.Cmd, marshalSlice(r.Args, "[]"), r.PID, r.StartTicks, r.Retention, r.State, r.Endpoint, r.Model, r.ServedModel, r.ContextSize, boolToInt(r.RequireMLXVLM), r.Engine, r.Port, r.LogFile, marshalSlice(r.Workers, ""), marshalSlice(r.ExtraArgs, ""), r.Origin, nullableInt(r.ExitCode), strings.TrimSpace(r.ExitReason), boolToInt(r.ExitAcked), r.CreatedAt, r.UpdatedAt); err != nil {
			return err
		}
		if isTerminalServiceState(r.State) {
			return pruneTerminalServicesTx(ctx, tx)
		}
		return nil
	})
}
func (s *Store) UpdateServiceReadyIfMatch(ctx context.Context, id string, pid, ticks int64, servedModel string, contextSize int64, updatedAt string) (bool, error) {
	sm := strings.TrimSpace(servedModel)
	res, err := s.execTx(ctx, `UPDATE services SET state=?, served_model=CASE WHEN ? != '' THEN ? ELSE served_model END, context_size=CASE WHEN ? > 0 THEN ? ELSE context_size END, updated_at=? WHERE service_id=? AND pid=? AND start_ticks=? AND state=?;`,
		ServiceStateRunning, sm, sm, contextSize, contextSize, updatedAt, id, pid, ticks, ServiceStateStarting)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
func (s *Store) UpdateServiceStateIfMatch(ctx context.Context, id string, pid, ticks int64, state, updatedAt string) (bool, error) {
	q, args := `UPDATE services SET state=?, updated_at=? WHERE service_id=? AND pid=? AND start_ticks=?`, []any{state, updatedAt, id, pid, ticks}
	if state == ServiceStateIdentityUnverified {
		q, args = q+` AND state NOT IN (?,?,?)`, append(args, ServiceStateExited, ServiceStateStopped, "failed")
	}
	var changed bool
	err := s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, q+";", args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		changed = n > 0
		if changed && isTerminalServiceState(state) {
			return pruneTerminalServicesTx(ctx, tx)
		}
		return nil
	})
	return changed, err
}
func (s *Store) UpdateServiceExitIfMatch(ctx context.Context, id string, pid, ticks int64, state string, exitCode *int, exitReason, updatedAt string) (bool, error) {
	var changed bool
	err := s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE services SET state=?, exit_code=?, exit_reason=?, exit_acked=0, updated_at=? WHERE service_id=? AND pid=? AND start_ticks=? AND state NOT IN (?,?,?);`,
			state, nullableInt(exitCode), strings.TrimSpace(exitReason), updatedAt, id, pid, ticks, ServiceStateExited, ServiceStateStopped, "failed")
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		changed = n > 0
		if changed && isTerminalServiceState(state) {
			return pruneTerminalServicesTx(ctx, tx)
		}
		return nil
	})
	return changed, err
}
func (s *Store) AcknowledgeServiceExit(ctx context.Context, id string, pid, ticks int64) (bool, error) {
	var changed bool
	err := s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE services SET exit_acked=1 WHERE service_id=? AND pid=? AND start_ticks=? AND state=? AND exit_acked=0;`, id, pid, ticks, ServiceStateExited)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		changed = n > 0
		if changed {
			return pruneTerminalServicesTx(ctx, tx)
		}
		return nil
	})
	return changed, err
}
func (s *Store) DeleteServiceIfState(ctx context.Context, id, state string) (bool, error) {
	res, err := s.execTx(ctx, `DELETE FROM services WHERE service_id=? AND state=?;`, id, state)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
func (s *Store) UpdateServiceWorkersIfMatch(ctx context.Context, id string, pid, ticks int64, workers []proctree.Identity, updatedAt string) (bool, error) {
	res, err := s.execTx(ctx, `UPDATE services SET workers_json=?, updated_at=? WHERE service_id=? AND pid=? AND start_ticks=?;`,
		marshalSlice(workers, ""), updatedAt, id, pid, ticks)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
func (s *Store) GetService(ctx context.Context, id string) (ServiceRecord, bool, error) {
	rec, err := scanServiceRow(s.db.Writer.QueryRowContext(ctx, `SELECT `+serviceCols+` FROM services WHERE service_id=?;`, id))
	if err == sql.ErrNoRows {
		return ServiceRecord{}, false, nil
	}
	return rec, err == nil, err
}
func (s *Store) ListServices(ctx context.Context) ([]ServiceRecord, error) {
	recs, err := queryAll(ctx, s.db.Writer, func(r *sql.Rows) (ServiceRecord, error) { return scanServiceRow(r) }, `SELECT `+serviceCols+` FROM services ORDER BY created_at ASC, service_id ASC;`)
	if err != nil || len(recs) <= listServicesPruneThreshold {
		return recs, err
	}
	if pErr := s.PruneTerminalServices(ctx); pErr != nil {
		return recs, nil
	}
	return queryAll(ctx, s.db.Writer, func(r *sql.Rows) (ServiceRecord, error) { return scanServiceRow(r) }, `SELECT `+serviceCols+` FROM services ORDER BY created_at ASC, service_id ASC;`)
}
func (s *Store) InsertJob(ctx context.Context, r JobRecord) error {
	_, err := s.execTx(ctx, `INSERT INTO jobs (job_id, owner_client_id, owner_kind, state, created_at, updated_at) VALUES (?,?,?,?,?,?);`, r.JobID, r.OwnerClientID, r.OwnerKind, r.State, r.CreatedAt, r.UpdatedAt)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
		return fmt.Errorf("%w: %s", ErrJobAlreadyExists, r.JobID)
	}
	return err
}
func (s *Store) CancelJob(ctx context.Context, jobID, updatedAt string) (r JobRecord, err error) {
	err = s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, `UPDATE jobs SET state=?, updated_at=? WHERE job_id=? AND state IN (?,?);`, JobStateCancelled, updatedAt, jobID, JobStateQueued, JobStateRunning); e != nil {
			return e
		}
		return tx.QueryRowContext(ctx, `SELECT job_id, owner_client_id, owner_kind, state, created_at, updated_at FROM jobs WHERE job_id=?;`, jobID).Scan(&r.JobID, &r.OwnerClientID, &r.OwnerKind, &r.State, &r.CreatedAt, &r.UpdatedAt)
	})
	if err == sql.ErrNoRows {
		return JobRecord{}, fmt.Errorf("%w: %s", ErrJobNotFound, jobID)
	}
	return r, err
}
func (s *Store) CancelQueuedJobsByOwner(ctx context.Context, ownerID, updatedAt string) (ids []string, err error) {
	err = s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		ids, err = queryAll(ctx, tx, func(r *sql.Rows) (id string, e error) { return id, r.Scan(&id) }, `UPDATE jobs SET state=?, updated_at=? WHERE owner_client_id=? AND state=? RETURNING job_id;`, JobStateCancelled, updatedAt, ownerID, JobStateQueued)
		return err
	})
	slices.Sort(ids)
	return ids, err
}
func (s *Store) ListJobs(ctx context.Context) ([]JobRecord, error) {
	return queryAll(ctx, s.db.Writer, func(rows *sql.Rows) (r JobRecord, e error) {
		return r, rows.Scan(&r.JobID, &r.OwnerClientID, &r.OwnerKind, &r.State, &r.CreatedAt, &r.UpdatedAt)
	}, `SELECT job_id, owner_client_id, owner_kind, state, created_at, updated_at FROM jobs ORDER BY created_at ASC, job_id ASC;`)
}

func scanServiceRow(sc interface{ Scan(dest ...any) error }) (rec ServiceRecord, err error) {
	var a, w, x string
	var reqVLM, exitAcked int
	var exitCode sql.NullInt64
	if err = sc.Scan(&rec.ServiceID, &rec.OwnerClientID, &rec.OwnerKind, &rec.Cmd, &a, &rec.PID, &rec.StartTicks, &rec.Retention, &rec.State, &rec.Endpoint, &rec.Model, &rec.ServedModel, &rec.ContextSize, &reqVLM, &rec.Engine, &rec.Port, &rec.LogFile, &w, &x, &rec.Origin, &exitCode, &rec.ExitReason, &exitAcked, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
		return ServiceRecord{}, err
	}
	rec.RequireMLXVLM = reqVLM != 0
	rec.ExitAcked = exitAcked != 0
	if exitCode.Valid {
		v := int(exitCode.Int64)
		rec.ExitCode = &v
	}
	for i, raw := range []string{a, w, x} {
		dst := []any{&rec.Args, &rec.Workers, &rec.ExtraArgs}[i]
		if s := strings.TrimSpace(raw); s != "" && s != "null" && s != "[]" {
			if err = json.Unmarshal([]byte(s), dst); err != nil {
				return ServiceRecord{}, err
			}
		}
	}
	return rec, nil
}
