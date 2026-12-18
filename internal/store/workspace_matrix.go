package store

import (
	"context"
	"database/sql"
)

// MatrixRunRow represents one row in matrix_runs.
type MatrixRunRow struct {
	MatrixID    string
	OutputDir   string
	Status      string
	PlanSHA256  string
	CreatedAt   string
	UpdatedAt   string
	PayloadJSON string
}

// MatrixTrialRow represents one row in matrix_trials.
type MatrixTrialRow struct {
	MatrixID    string
	TrialID     string
	Attempt     int
	Status      string
	RunID       string
	UpdatedAt   string
	PayloadJSON string
}

// UpsertMatrixRun inserts or updates one matrix_runs row.
func (w *WorkspaceDB) UpsertMatrixRun(ctx context.Context, row MatrixRunRow) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	now := nowUTC()
	if row.CreatedAt == "" {
		row.CreatedAt = now
	}
	if row.UpdatedAt == "" {
		row.UpdatedAt = now
	}
	if row.PayloadJSON == "" {
		row.PayloadJSON = "{}"
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		return upsertMatrixRunTx(ctx, tx, row)
	})
}

func upsertMatrixRunTx(ctx context.Context, tx *sql.Tx, row MatrixRunRow) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO matrix_runs (
			matrix_id, output_dir, status, plan_sha256, created_at, updated_at, payload_json
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(matrix_id) DO UPDATE SET
			output_dir = excluded.output_dir,
			status = excluded.status,
			plan_sha256 = excluded.plan_sha256,
			updated_at = excluded.updated_at,
			payload_json = excluded.payload_json;
	`, row.MatrixID, row.OutputDir, row.Status, row.PlanSHA256, row.CreatedAt, row.UpdatedAt, row.PayloadJSON)
	return err
}

// UpsertMatrixTrial inserts or updates a single matrix_trials row and refreshes
// the parent matrix_runs.updated_at timestamp in one short transaction.
func (w *WorkspaceDB) UpsertMatrixTrial(ctx context.Context, row MatrixTrialRow) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if row.Attempt <= 0 {
		row.Attempt = 1
	}
	if row.UpdatedAt == "" {
		row.UpdatedAt = nowUTC()
	}
	if row.PayloadJSON == "" {
		row.PayloadJSON = "{}"
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := upsertMatrixTrialTx(ctx, tx, row); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE matrix_runs SET updated_at = ? WHERE matrix_id = ?;`, row.UpdatedAt, row.MatrixID)
		return err
	})
}

func upsertMatrixTrialTx(ctx context.Context, tx *sql.Tx, row MatrixTrialRow) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO matrix_trials (
			matrix_id, trial_id, attempt, status, run_id, updated_at, payload_json
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(matrix_id, trial_id, attempt) DO UPDATE SET
			status = excluded.status,
			run_id = excluded.run_id,
			updated_at = excluded.updated_at,
			payload_json = excluded.payload_json;
	`, row.MatrixID, row.TrialID, row.Attempt, row.Status, row.RunID, row.UpdatedAt, row.PayloadJSON)
	return err
}

// UpsertMatrixRunWithTrials atomically upserts a matrix_runs header and a batch of matrix_trials rows.
func (w *WorkspaceDB) UpsertMatrixRunWithTrials(ctx context.Context, run MatrixRunRow, trials []MatrixTrialRow) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	now := nowUTC()
	if run.CreatedAt == "" {
		run.CreatedAt = now
	}
	if run.UpdatedAt == "" {
		run.UpdatedAt = now
	}
	if run.PayloadJSON == "" {
		run.PayloadJSON = "{}"
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := upsertMatrixRunTx(ctx, tx, run); err != nil {
			return err
		}
		for _, tr := range trials {
			if tr.MatrixID == "" {
				tr.MatrixID = run.MatrixID
			}
			if tr.Attempt <= 0 {
				tr.Attempt = 1
			}
			if tr.UpdatedAt == "" {
				tr.UpdatedAt = run.UpdatedAt
			}
			if tr.PayloadJSON == "" {
				tr.PayloadJSON = "{}"
			}
			if err := upsertMatrixTrialTx(ctx, tx, tr); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetMatrixRun loads one matrix_runs row by matrix_id.
func (w *WorkspaceDB) GetMatrixRun(ctx context.Context, matrixID string) (MatrixRunRow, bool, error) {
	if w == nil || w.db == nil {
		return MatrixRunRow{}, false, ErrClosed
	}
	var r MatrixRunRow
	err := w.db.Reader.QueryRowContext(ctx, `
		SELECT matrix_id, output_dir, status, plan_sha256, created_at, updated_at, payload_json
		FROM matrix_runs WHERE matrix_id = ?;
	`, matrixID).Scan(&r.MatrixID, &r.OutputDir, &r.Status, &r.PlanSHA256, &r.CreatedAt, &r.UpdatedAt, &r.PayloadJSON)
	if err == sql.ErrNoRows {
		return MatrixRunRow{}, false, nil
	}
	if err != nil {
		return MatrixRunRow{}, false, err
	}
	return r, true, nil
}

// GetMatrixRunByOutputDir loads one matrix_runs row by output_dir.
func (w *WorkspaceDB) GetMatrixRunByOutputDir(ctx context.Context, outputDir string) (MatrixRunRow, bool, error) {
	if w == nil || w.db == nil {
		return MatrixRunRow{}, false, ErrClosed
	}
	var r MatrixRunRow
	err := w.db.Reader.QueryRowContext(ctx, `
		SELECT matrix_id, output_dir, status, plan_sha256, created_at, updated_at, payload_json
		FROM matrix_runs WHERE output_dir = ?;
	`, outputDir).Scan(&r.MatrixID, &r.OutputDir, &r.Status, &r.PlanSHA256, &r.CreatedAt, &r.UpdatedAt, &r.PayloadJSON)
	if err == sql.ErrNoRows {
		return MatrixRunRow{}, false, nil
	}
	if err != nil {
		return MatrixRunRow{}, false, err
	}
	return r, true, nil
}

// ListMatrixTrials loads all matrix_trials rows for matrixID ordered by trial_id, attempt.
func (w *WorkspaceDB) ListMatrixTrials(ctx context.Context, matrixID string) ([]MatrixTrialRow, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	rows, err := w.db.Reader.QueryContext(ctx, `
		SELECT matrix_id, trial_id, attempt, status, run_id, updated_at, payload_json
		FROM matrix_trials WHERE matrix_id = ? ORDER BY trial_id ASC, attempt ASC;
	`, matrixID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []MatrixTrialRow
	for rows.Next() {
		var tr MatrixTrialRow
		if err := rows.Scan(&tr.MatrixID, &tr.TrialID, &tr.Attempt, &tr.Status, &tr.RunID, &tr.UpdatedAt, &tr.PayloadJSON); err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	return out, rows.Err()
}
