package store

import (
	"context"
	"database/sql"
)

// ContextSpeedTaskRow represents one row in context_speed_tasks.
type ContextSpeedTaskRow struct {
	TaskID     string
	State      string
	Stage      string
	BatchPath  string
	PlanPath   string
	PlanSHA256 string
	CreatedAt  string
	UpdatedAt  string
	TaskJSON   string
	ResultJSON string
}

// UpsertContextSpeedTask inserts or updates a context-speed task row without clobbering
// an already-persisted result_json when rec.ResultJSON is empty.
func (w *WorkspaceDB) UpsertContextSpeedTask(ctx context.Context, rec ContextSpeedTaskRow) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if rec.UpdatedAt == "" {
		rec.UpdatedAt = nowUTC()
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO context_speed_tasks (
				task_id, state, stage, batch_path, plan_path, plan_sha256,
				created_at, updated_at, task_json, result_json
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(task_id) DO UPDATE SET
				state = excluded.state,
				stage = excluded.stage,
				batch_path = excluded.batch_path,
				plan_path = excluded.plan_path,
				plan_sha256 = excluded.plan_sha256,
				created_at = excluded.created_at,
				updated_at = excluded.updated_at,
				task_json = excluded.task_json,
				result_json = CASE
					WHEN excluded.result_json <> '' THEN excluded.result_json
					ELSE context_speed_tasks.result_json
				END;
		`, rec.TaskID, rec.State, rec.Stage, rec.BatchPath, rec.PlanPath, rec.PlanSHA256,
			rec.CreatedAt, rec.UpdatedAt, rec.TaskJSON, rec.ResultJSON)
		return err
	})
}

// SaveContextSpeedResult atomically stores result_json for taskID (creating a minimal row if absent).
func (w *WorkspaceDB) SaveContextSpeedResult(ctx context.Context, taskID, resultJSON string) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	now := nowUTC()
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE context_speed_tasks SET result_json = ?, updated_at = ? WHERE task_id = ?;
		`, resultJSON, now, taskID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO context_speed_tasks (
				task_id, state, stage, batch_path, plan_path, plan_sha256,
				created_at, updated_at, task_json, result_json
			) VALUES (?, 'done', 'done', '', '', '', ?, ?, '', ?);
		`, taskID, now, now, resultJSON)
		return err
	})
}

// GetContextSpeedResult fetches result_json for taskID.
func (w *WorkspaceDB) GetContextSpeedResult(ctx context.Context, taskID string) (string, bool, error) {
	if w == nil || w.db == nil {
		return "", false, ErrClosed
	}
	var raw string
	err := w.db.Reader.QueryRowContext(ctx, `
		SELECT result_json FROM context_speed_tasks WHERE task_id = ?;
	`, taskID).Scan(&raw)
	if err == sql.ErrNoRows || raw == "" {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return raw, true, nil
}

// ListContextSpeedTasks returns all task rows that have non-empty task_json ordered by created_at DESC.
func (w *WorkspaceDB) ListContextSpeedTasks(ctx context.Context, budget Budget) ([]ContextSpeedTaskRow, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	rows, err := w.db.Reader.QueryContext(ctx, `
		SELECT task_id, state, stage, batch_path, plan_path, plan_sha256,
		       created_at, updated_at, task_json
		FROM context_speed_tasks
		WHERE task_json <> ''
		ORDER BY created_at DESC, task_id ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	tracker := NewBudgetTracker(budget)
	var out []ContextSpeedTaskRow
	for rows.Next() {
		var r ContextSpeedTaskRow
		if err := rows.Scan(&r.TaskID, &r.State, &r.Stage, &r.BatchPath, &r.PlanPath, &r.PlanSHA256,
			&r.CreatedAt, &r.UpdatedAt, &r.TaskJSON); err != nil {
			return nil, err
		}
		if err := tracker.AddRow(int64(len(r.TaskJSON) + 128)); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
