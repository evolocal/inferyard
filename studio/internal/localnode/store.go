package localnode

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/internal/store"
	_ "modernc.org/sqlite"
)

const currentSchemaVersion = 2

// Store owns the narrow single-writer SQLite WAL database (services + jobs only)
// for one inferyardd owner instance. All methods run bounded SQL with zero network
// or subprocess IO inside transactions.
type Store struct {
	db           *sql.DB
	path         string
	checkpointMu sync.Mutex
}

// OpenStore opens dbPath as a single-writer SQLite WAL database and runs forward migrations.
func OpenStore(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("mkdir db dir: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := configureSQLitePragmas(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &Store{db: db, path: dbPath}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(dbPath, 0o600)
	return s, nil
}

func configureSQLitePragmas(ctx context.Context, db *sql.DB) error {
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL;").Scan(&mode); err != nil {
		return fmt.Errorf("set journal_mode=WAL: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("expected WAL mode, got %q", mode)
	}
	for _, stmt := range []string{
		"PRAGMA synchronous=FULL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA cache_size=-1024;",
		"PRAGMA temp_store=FILE;",
		"PRAGMA mmap_size=0;",
		"PRAGMA wal_autocheckpoint=0;",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply %s: %w", stmt, err)
		}
	}
	return nil
}

func (s *Store) maybeCheckpoint(ctx context.Context) {
	if s == nil || s.db == nil || s.path == "" {
		return
	}
	info, err := os.Stat(s.path + "-wal")
	if err != nil || info.Size() < store.DefaultWALTruncateThresholdBytes {
		return
	}
	s.checkpointMu.Lock()
	defer s.checkpointMu.Unlock()
	info, err = os.Stat(s.path + "-wal")
	if err != nil || info.Size() < store.DefaultWALTruncateThresholdBytes {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var busy, logFrames, checkpointed int
	_ = s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&busy, &logFrames, &checkpointed)
	_, _ = s.db.ExecContext(ctx, "PRAGMA shrink_memory;")
}

// Close checkpoints the WAL, shrinks SQLite memory, and closes the underlying connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	var busy, logFrames, checkpointed int
	_ = s.db.QueryRowContext(closeCtx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&busy, &logFrames, &checkpointed)
	_, _ = s.db.ExecContext(closeCtx, "PRAGMA shrink_memory;")
	cancel()
	return s.db.Close()
}

// IntegrityCheck executes PRAGMA integrity_check and returns its first row (expect "ok").
func (s *Store) IntegrityCheck(ctx context.Context) (string, error) {
	var result string
	if err := s.db.QueryRowContext(ctx, "PRAGMA integrity_check;").Scan(&result); err != nil {
		return "", err
	}
	return result, nil
}

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&version); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}
	if version > currentSchemaVersion {
		return fmt.Errorf("unsupported sqlite schema version %d > %d", version, currentSchemaVersion)
	}
	if version == currentSchemaVersion {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if version < 1 {
		if err := applySchemaV1(ctx, tx); err != nil {
			return err
		}
	}
	if version < 2 {
		if err := applySchemaV2(ctx, tx); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration: %w", err)
	}
	s.maybeCheckpoint(ctx)
	return nil
}

func applySchemaV1(ctx context.Context, tx *sql.Tx) error {
	ddl := []string{
		`CREATE TABLE IF NOT EXISTS services (
			service_id TEXT PRIMARY KEY,
			owner_client_id TEXT NOT NULL,
			owner_kind TEXT NOT NULL,
			cmd TEXT NOT NULL,
			args_json TEXT NOT NULL,
			pid INTEGER NOT NULL,
			start_ticks INTEGER NOT NULL,
			retention TEXT NOT NULL CHECK(retention IN ('keep_on_exit', 'stop_with_owner')),
			state TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS jobs (
			job_id TEXT PRIMARY KEY,
			owner_client_id TEXT NOT NULL,
			owner_kind TEXT NOT NULL,
			state TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`PRAGMA user_version = 1;`,
	}
	for _, stmt := range ddl {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate v1: %w", err)
		}
	}
	return nil
}

func applySchemaV2(ctx context.Context, tx *sql.Tx) error {
	ddl := []string{
		`ALTER TABLE services ADD COLUMN endpoint TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE services ADD COLUMN model TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE services ADD COLUMN engine TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE services ADD COLUMN port INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE services ADD COLUMN log_file TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE services ADD COLUMN workers_json TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE services ADD COLUMN extra_args_json TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE services ADD COLUMN origin TEXT NOT NULL DEFAULT '';`,
		`PRAGMA user_version = 2;`,
	}
	for _, stmt := range ddl {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate v2: %w", err)
		}
	}
	return nil
}

// UpsertService persists a service record inside a single short SQLite statement.
func (s *Store) UpsertService(ctx context.Context, rec ServiceRecord) error {
	args := rec.Args
	if args == nil {
		args = []string{}
	}
	argsJSON, err := json.Marshal(args)
	if err != nil {
		return err
	}
	var workersJSON string
	if len(rec.Workers) > 0 {
		raw, mErr := json.Marshal(rec.Workers)
		if mErr != nil {
			return mErr
		}
		workersJSON = string(raw)
	}
	var extraArgsJSON string
	if len(rec.ExtraArgs) > 0 {
		raw, mErr := json.Marshal(rec.ExtraArgs)
		if mErr != nil {
			return mErr
		}
		extraArgsJSON = string(raw)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO services (
			service_id, owner_client_id, owner_kind, cmd, args_json,
			pid, start_ticks, retention, state,
			endpoint, model, engine, port, log_file, workers_json, extra_args_json, origin,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(service_id) DO UPDATE SET
			owner_client_id = excluded.owner_client_id,
			owner_kind = excluded.owner_kind,
			cmd = excluded.cmd,
			args_json = excluded.args_json,
			pid = excluded.pid,
			start_ticks = excluded.start_ticks,
			retention = excluded.retention,
			state = excluded.state,
			endpoint = excluded.endpoint,
			model = excluded.model,
			engine = excluded.engine,
			port = excluded.port,
			log_file = excluded.log_file,
			workers_json = excluded.workers_json,
			extra_args_json = excluded.extra_args_json,
			origin = excluded.origin,
			created_at = excluded.created_at,
			updated_at = excluded.updated_at;
	`, rec.ServiceID, rec.OwnerClientID, rec.OwnerKind, rec.Cmd, string(argsJSON),
		rec.PID, rec.StartTicks, rec.Retention, rec.State,
		rec.Endpoint, rec.Model, rec.Engine, rec.Port, rec.LogFile, workersJSON, extraArgsJSON, rec.Origin,
		rec.CreatedAt, rec.UpdatedAt)
	if err != nil {
		return err
	}
	s.maybeCheckpoint(ctx)
	return nil
}

// UpdateServiceStateIfMatch updates a service row's state and updated_at ONLY when the
// persisted row still matches the exact (service_id, pid, start_ticks) identity.
// Returns true if a row was updated, or false when the row belongs to a different process.
func (s *Store) UpdateServiceStateIfMatch(
	ctx context.Context,
	serviceID string,
	pid, startTicks int64,
	state, updatedAt string,
) (bool, error) {
	query := `UPDATE services SET state = ?, updated_at = ? WHERE service_id = ? AND pid = ? AND start_ticks = ?;`
	args := []any{state, updatedAt, serviceID, pid, startTicks}
	if state == ServiceStateIdentityUnverified {
		query = `UPDATE services SET state = ?, updated_at = ? WHERE service_id = ? AND pid = ? AND start_ticks = ? AND state NOT IN (?, ?, ?);`
		args = append(args, ServiceStateExited, ServiceStateStopped, "failed")
	}
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	s.maybeCheckpoint(ctx)
	return affected > 0, nil
}

// GetService returns one service record from SQLite.
func (s *Store) GetService(ctx context.Context, serviceID string) (ServiceRecord, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT service_id, owner_client_id, owner_kind, cmd, args_json,
		       pid, start_ticks, retention, state,
		       endpoint, model, engine, port, log_file, workers_json, extra_args_json, origin,
		       created_at, updated_at
		FROM services WHERE service_id = ?;
	`, serviceID)
	rec, err := scanServiceRow(row)
	if err == sql.ErrNoRows {
		return ServiceRecord{}, false, nil
	}
	if err != nil {
		return ServiceRecord{}, false, err
	}
	return rec, true, nil
}

// ListServices returns all persisted service records ordered by created_at, service_id.
func (s *Store) ListServices(ctx context.Context) ([]ServiceRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT service_id, owner_client_id, owner_kind, cmd, args_json,
		       pid, start_ticks, retention, state,
		       endpoint, model, engine, port, log_file, workers_json, extra_args_json, origin,
		       created_at, updated_at
		FROM services ORDER BY created_at ASC, service_id ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []ServiceRecord
	for rows.Next() {
		rec, err := scanServiceRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// InsertJob inserts a new job row.
func (s *Store) InsertJob(ctx context.Context, rec JobRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO jobs (job_id, owner_client_id, owner_kind, state, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?);
	`, rec.JobID, rec.OwnerClientID, rec.OwnerKind, rec.State, rec.CreatedAt, rec.UpdatedAt)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
		return fmt.Errorf("%w: %s", ErrJobAlreadyExists, rec.JobID)
	}
	if err != nil {
		return err
	}
	s.maybeCheckpoint(ctx)
	return nil
}

// CancelJob transitions a queued or running job to cancelled and returns the updated row.
func (s *Store) CancelJob(ctx context.Context, jobID, updatedAt string) (JobRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return JobRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var rec JobRecord
	row := tx.QueryRowContext(ctx, `
		SELECT job_id, owner_client_id, owner_kind, state, created_at, updated_at
		FROM jobs WHERE job_id = ?;
	`, jobID)
	if err := row.Scan(&rec.JobID, &rec.OwnerClientID, &rec.OwnerKind, &rec.State, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
		if err == sql.ErrNoRows {
			return JobRecord{}, fmt.Errorf("%w: %s", ErrJobNotFound, jobID)
		}
		return JobRecord{}, err
	}
	if rec.State == JobStateQueued || rec.State == JobStateRunning {
		if _, err := tx.ExecContext(ctx,
			`UPDATE jobs SET state = ?, updated_at = ? WHERE job_id = ?;`,
			JobStateCancelled, updatedAt, jobID,
		); err != nil {
			return JobRecord{}, err
		}
		rec.State = JobStateCancelled
		rec.UpdatedAt = updatedAt
	}
	if err := tx.Commit(); err != nil {
		return JobRecord{}, err
	}
	s.maybeCheckpoint(ctx)
	return rec, nil
}

// CancelQueuedJobsByOwner transitions queued jobs owned by ownerClientID to cancelled and returns their IDs.
func (s *Store) CancelQueuedJobsByOwner(ctx context.Context, ownerClientID, updatedAt string) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	ids, err := queryQueuedJobIDs(ctx, tx, ownerClientID)
	if err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		if _, err := tx.ExecContext(ctx,
			`UPDATE jobs SET state = ?, updated_at = ? WHERE owner_client_id = ? AND state = ?;`,
			JobStateCancelled, updatedAt, ownerClientID, JobStateQueued,
		); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.maybeCheckpoint(ctx)
	return ids, nil
}

func queryQueuedJobIDs(ctx context.Context, tx *sql.Tx, ownerClientID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT job_id FROM jobs WHERE owner_client_id = ? AND state = ? ORDER BY created_at ASC, job_id ASC;`,
		ownerClientID, JobStateQueued,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ListJobs returns all persisted jobs ordered by created_at, job_id.
func (s *Store) ListJobs(ctx context.Context) ([]JobRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT job_id, owner_client_id, owner_kind, state, created_at, updated_at
		FROM jobs ORDER BY created_at ASC, job_id ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []JobRecord
	for rows.Next() {
		var rec JobRecord
		if err := rows.Scan(&rec.JobID, &rec.OwnerClientID, &rec.OwnerKind, &rec.State, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanServiceRow(scanner rowScanner) (ServiceRecord, error) {
	var rec ServiceRecord
	var argsJSON, workersJSON, extraArgsJSON string
	err := scanner.Scan(
		&rec.ServiceID, &rec.OwnerClientID, &rec.OwnerKind, &rec.Cmd, &argsJSON,
		&rec.PID, &rec.StartTicks, &rec.Retention, &rec.State,
		&rec.Endpoint, &rec.Model, &rec.Engine, &rec.Port, &rec.LogFile, &workersJSON, &extraArgsJSON, &rec.Origin,
		&rec.CreatedAt, &rec.UpdatedAt,
	)
	if err != nil {
		return ServiceRecord{}, err
	}
	if argsJSON != "" {
		if err := json.Unmarshal([]byte(argsJSON), &rec.Args); err != nil {
			return ServiceRecord{}, fmt.Errorf("decode args_json: %w", err)
		}
	}
	if trimmed := strings.TrimSpace(workersJSON); trimmed != "" && trimmed != "null" && trimmed != "[]" {
		if err := json.Unmarshal([]byte(trimmed), &rec.Workers); err != nil {
			return ServiceRecord{}, fmt.Errorf("decode workers_json: %w", err)
		}
	}
	if trimmed := strings.TrimSpace(extraArgsJSON); trimmed != "" && trimmed != "null" && trimmed != "[]" {
		if err := json.Unmarshal([]byte(trimmed), &rec.ExtraArgs); err != nil {
			return ServiceRecord{}, fmt.Errorf("decode extra_args_json: %w", err)
		}
	}
	return rec, nil
}
