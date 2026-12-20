package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ReportRecord represents a complete report row including its (uncompressed in memory,
// gzip-compressed on disk) Studio report JSON payload and ordered report_runs references.
type ReportRecord struct {
	ReportID      string
	ReportPath    string
	SchemaVersion int
	ModifiedAt    string
	RunCount      int
	SummaryJSON   string
	PayloadJSON   []byte
	PayloadBytes  int64
	SourceMTimeNS int64
	SourceSize    int64
	UpdatedAt     string
	RunIDs        []string
	RunPaths      []string
}

// ReportSummaryRow holds lightweight list metadata for a report WITHOUT loading payload_gz.
type ReportSummaryRow struct {
	ReportID      string
	ReportPath    string
	SchemaVersion int
	ModifiedAt    string
	RunCount      int
	SummaryJSON   string
	PayloadBytes  int64
	SourceMTimeNS int64
	SourceSize    int64
	UpdatedAt     string
	RunIDs        []string
	RunPaths      []string
}

// UpsertReport writes one report row (compressing PayloadJSON into payload_gz when provided)
// and its ordered report_runs entries atomically.
func (w *WorkspaceDB) UpsertReport(ctx context.Context, r ReportRecord) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if strings.TrimSpace(r.ReportID) == "" {
		return errors.New("store: report_id is required")
	}
	if r.ReportPath == "" {
		r.ReportPath = "db://reports/" + r.ReportID
	}
	if r.SchemaVersion == 0 {
		r.SchemaVersion = 3
	}
	if r.SummaryJSON == "" {
		r.SummaryJSON = "{}"
	}
	if r.UpdatedAt == "" {
		r.UpdatedAt = nowUTC()
	}
	if r.RunCount == 0 && len(r.RunIDs) > 0 {
		r.RunCount = len(r.RunIDs)
	} else if r.RunCount != 0 && r.RunCount != len(r.RunIDs) {
		return fmt.Errorf("store: report %q run_count %d does not match len(run_ids) %d", r.ReportID, r.RunCount, len(r.RunIDs))
	}
	var payloadGZ []byte
	var payloadBytes int64
	if len(r.PayloadJSON) > 0 {
		var err error
		payloadGZ, err = gzipBytes(r.PayloadJSON)
		if err != nil {
			return fmt.Errorf("store: compress report %s: %w", r.ReportID, err)
		}
		payloadBytes = int64(len(r.PayloadJSON))
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM reports WHERE report_path = ? AND report_id <> ?;`, r.ReportPath, r.ReportID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO reports (
				report_id, report_path, schema_version, modified_at, run_count,
				summary_json, payload_gz, payload_bytes, source_mtime_ns, source_size, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(report_id) DO UPDATE SET
				report_path = excluded.report_path,
				schema_version = excluded.schema_version,
				modified_at = excluded.modified_at,
				run_count = excluded.run_count,
				summary_json = excluded.summary_json,
				payload_gz = excluded.payload_gz,
				payload_bytes = excluded.payload_bytes,
				source_mtime_ns = excluded.source_mtime_ns,
				source_size = excluded.source_size,
				updated_at = excluded.updated_at;
		`, r.ReportID, r.ReportPath, r.SchemaVersion, r.ModifiedAt, r.RunCount,
			r.SummaryJSON, payloadGZ, payloadBytes, r.SourceMTimeNS, r.SourceSize, r.UpdatedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM report_runs WHERE report_id = ?;`, r.ReportID); err != nil {
			return err
		}
		for i, runID := range r.RunIDs {
			runPath := ""
			if i < len(r.RunPaths) {
				runPath = r.RunPaths[i]
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO report_runs (report_id, ord, run_id, run_path) VALUES (?, ?, ?, ?);
			`, r.ReportID, i, runID, runPath); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetReport fetches one report including its decompressed Studio report JSON payload and report_runs.
func (w *WorkspaceDB) GetReport(ctx context.Context, reportID string) (ReportRecord, bool, error) {
	if w == nil || w.db == nil {
		return ReportRecord{}, false, ErrClosed
	}
	tx, err := w.db.Reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ReportRecord{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	return getReportWithQuerier(ctx, tx, reportID)
}

func getReportWithQuerier(ctx context.Context, q rowQuerier, reportID string) (ReportRecord, bool, error) {
	var r ReportRecord
	var payloadGZ []byte
	err := q.QueryRowContext(ctx, `
		SELECT report_id, report_path, schema_version, modified_at, run_count,
		       summary_json, payload_gz, payload_bytes, source_mtime_ns, source_size, updated_at
		FROM reports WHERE report_id = ?;
	`, reportID).Scan(
		&r.ReportID, &r.ReportPath, &r.SchemaVersion, &r.ModifiedAt, &r.RunCount,
		&r.SummaryJSON, &payloadGZ, &r.PayloadBytes, &r.SourceMTimeNS, &r.SourceSize, &r.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return ReportRecord{}, false, nil
	}
	if err != nil {
		return ReportRecord{}, false, err
	}
	if len(payloadGZ) > 0 {
		raw, gErr := gunzipBytes(payloadGZ)
		if gErr != nil {
			return ReportRecord{}, false, fmt.Errorf("store: decompress report %s: %w", reportID, gErr)
		}
		r.PayloadJSON = raw
	}
	runIDs, runPaths, err := loadReportRunsWithQuerier(ctx, q, r.ReportID)
	if err != nil {
		return ReportRecord{}, false, err
	}
	r.RunIDs = runIDs
	r.RunPaths = runPaths
	return r, true, nil
}

// GetReportSummary fetches one report's lightweight summary row and report_runs WITHOUT loading payload_gz.
func (w *WorkspaceDB) GetReportSummary(ctx context.Context, reportID string) (ReportSummaryRow, bool, error) {
	if w == nil || w.db == nil {
		return ReportSummaryRow{}, false, ErrClosed
	}
	tx, err := w.db.Reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ReportSummaryRow{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var r ReportSummaryRow
	err = tx.QueryRowContext(ctx, `
		SELECT report_id, report_path, schema_version, modified_at, run_count,
		       summary_json, payload_bytes, source_mtime_ns, source_size, updated_at
		FROM reports WHERE report_id = ?;
	`, reportID).Scan(
		&r.ReportID, &r.ReportPath, &r.SchemaVersion, &r.ModifiedAt, &r.RunCount,
		&r.SummaryJSON, &r.PayloadBytes, &r.SourceMTimeNS, &r.SourceSize, &r.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return ReportSummaryRow{}, false, nil
	}
	if err != nil {
		return ReportSummaryRow{}, false, err
	}
	runIDs, runPaths, err := loadReportRunsWithQuerier(ctx, tx, r.ReportID)
	if err != nil {
		return ReportSummaryRow{}, false, err
	}
	r.RunIDs = runIDs
	r.RunPaths = runPaths
	return r, true, nil
}

// GetReportByPath fetches one report by its canonical report_path (including payload).
func (w *WorkspaceDB) GetReportByPath(ctx context.Context, reportPath string) (ReportRecord, bool, error) {
	if w == nil || w.db == nil {
		return ReportRecord{}, false, ErrClosed
	}
	tx, err := w.db.Reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ReportRecord{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT report_id FROM reports WHERE report_path = ?;`, reportPath).Scan(&id)
	if err == sql.ErrNoRows {
		return ReportRecord{}, false, nil
	}
	if err != nil {
		return ReportRecord{}, false, err
	}
	return getReportWithQuerier(ctx, tx, id)
}

// ListReportSummaries returns lightweight report summary rows ordered by modified_at DESC.
// It NEVER reads the compressed payload_gz blob column so list queries stay <5ms and low-memory.
func (w *WorkspaceDB) ListReportSummaries(ctx context.Context, budget Budget) ([]ReportSummaryRow, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	tx, err := w.db.Reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
		SELECT report_id, report_path, schema_version, modified_at, run_count,
		       summary_json, payload_bytes, source_mtime_ns, source_size, updated_at
		FROM reports
		ORDER BY modified_at DESC, report_id ASC;
	`)
	if err != nil {
		return nil, err
	}

	tracker := NewBudgetTracker(budget)
	var out []ReportSummaryRow
	idxByID := map[string]int{}
	for rows.Next() {
		var r ReportSummaryRow
		if err := rows.Scan(
			&r.ReportID, &r.ReportPath, &r.SchemaVersion, &r.ModifiedAt, &r.RunCount,
			&r.SummaryJSON, &r.PayloadBytes, &r.SourceMTimeNS, &r.SourceSize, &r.UpdatedAt,
		); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := tracker.AddRow(int64(len(r.ReportID) + len(r.ReportPath) + len(r.SummaryJSON) + 128)); err != nil {
			_ = rows.Close()
			return nil, err
		}
		idxByID[r.ReportID] = len(out)
		out = append(out, r)
	}
	rowsErr := rows.Err()
	_ = rows.Close()
	if rowsErr != nil {
		return nil, rowsErr
	}
	if len(out) == 0 {
		return out, nil
	}
	rrRows, err := tx.QueryContext(ctx, `
		SELECT report_id, run_id, run_path FROM report_runs ORDER BY report_id ASC, ord ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rrRows.Close() }()
	for rrRows.Next() {
		var repID, runID, runPath string
		if err := rrRows.Scan(&repID, &runID, &runPath); err != nil {
			return nil, err
		}
		if idx, ok := idxByID[repID]; ok {
			out[idx].RunIDs = append(out[idx].RunIDs, runID)
			out[idx].RunPaths = append(out[idx].RunPaths, runPath)
		}
	}
	return out, rrRows.Err()
}

func loadReportRunsWithQuerier(ctx context.Context, q rowQuerier, reportID string) ([]string, []string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT run_id, run_path FROM report_runs WHERE report_id = ? ORDER BY ord ASC;
	`, reportID)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids, paths []string
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		paths = append(paths, path)
	}
	return ids, paths, rows.Err()
}

// DeleteReport removes a report row (and cascades report_runs).
func (w *WorkspaceDB) DeleteReport(ctx context.Context, reportID string) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM reports WHERE report_id = ?;`, reportID)
		return err
	})
}

// --- Batches ---

// BatchRecord represents one indexed benchmark batch row in workspace.db `batches`.
type BatchRecord struct {
	BatchID      string
	BatchPath    string
	Kind         string
	PlanSHA256   string
	ModelName    string
	EngineName   string
	Status       string
	CreatedAt    string
	FinishedAt   string
	MetadataJSON string
}

// UpsertBatch inserts or updates one batch row in workspace.db `batches`.
func (w *WorkspaceDB) UpsertBatch(ctx context.Context, b BatchRecord) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if strings.TrimSpace(b.BatchID) == "" {
		return errors.New("store: batch_id is required")
	}
	if b.BatchPath == "" {
		b.BatchPath = "db://batches/" + b.BatchID
	}
	if b.Kind == "" {
		b.Kind = "benchmark"
	}
	if b.CreatedAt == "" {
		b.CreatedAt = nowUTC()
	}
	if b.MetadataJSON == "" {
		b.MetadataJSON = "{}"
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM batches WHERE batch_path = ? AND batch_id <> ?;`, b.BatchPath, b.BatchID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO batches (
				batch_id, batch_path, kind, plan_sha256, model_name, engine_name,
				status, created_at, finished_at, metadata_json
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(batch_id) DO UPDATE SET
				batch_path = excluded.batch_path,
				kind = excluded.kind,
				plan_sha256 = excluded.plan_sha256,
				model_name = excluded.model_name,
				engine_name = excluded.engine_name,
				status = excluded.status,
				created_at = CASE WHEN excluded.created_at <> '' THEN excluded.created_at ELSE batches.created_at END,
				finished_at = excluded.finished_at,
				metadata_json = excluded.metadata_json;
		`, b.BatchID, b.BatchPath, b.Kind, b.PlanSHA256, b.ModelName, b.EngineName,
			b.Status, b.CreatedAt, b.FinishedAt, b.MetadataJSON)
		return err
	})
}

// GetBatch retrieves one batch row by batch_id.
func (w *WorkspaceDB) GetBatch(ctx context.Context, batchID string) (BatchRecord, bool, error) {
	if w == nil || w.db == nil {
		return BatchRecord{}, false, ErrClosed
	}
	var b BatchRecord
	err := w.db.Reader.QueryRowContext(ctx, `
		SELECT batch_id, batch_path, kind, plan_sha256, model_name, engine_name,
		       status, created_at, finished_at, metadata_json
		FROM batches WHERE batch_id = ?;
	`, batchID).Scan(
		&b.BatchID, &b.BatchPath, &b.Kind, &b.PlanSHA256, &b.ModelName, &b.EngineName,
		&b.Status, &b.CreatedAt, &b.FinishedAt, &b.MetadataJSON,
	)
	if err == sql.ErrNoRows {
		return BatchRecord{}, false, nil
	}
	if err != nil {
		return BatchRecord{}, false, err
	}
	return b, true, nil
}

// GetBatchByPath retrieves one batch row by batch_path.
func (w *WorkspaceDB) GetBatchByPath(ctx context.Context, batchPath string) (BatchRecord, bool, error) {
	if w == nil || w.db == nil {
		return BatchRecord{}, false, ErrClosed
	}
	var b BatchRecord
	err := w.db.Reader.QueryRowContext(ctx, `
		SELECT batch_id, batch_path, kind, plan_sha256, model_name, engine_name,
		       status, created_at, finished_at, metadata_json
		FROM batches WHERE batch_path = ?;
	`, batchPath).Scan(
		&b.BatchID, &b.BatchPath, &b.Kind, &b.PlanSHA256, &b.ModelName, &b.EngineName,
		&b.Status, &b.CreatedAt, &b.FinishedAt, &b.MetadataJSON,
	)
	if err == sql.ErrNoRows {
		return BatchRecord{}, false, nil
	}
	if err != nil {
		return BatchRecord{}, false, err
	}
	return b, true, nil
}

// ListBatches returns all batches ordered by created_at DESC with explicit Budget enforcement.
func (w *WorkspaceDB) ListBatches(ctx context.Context, budget Budget) ([]BatchRecord, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	rows, err := w.db.Reader.QueryContext(ctx, `
		SELECT batch_id, batch_path, kind, plan_sha256, model_name, engine_name,
		       status, created_at, finished_at, metadata_json
		FROM batches ORDER BY created_at DESC, batch_id ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	tracker := NewBudgetTracker(budget)
	var out []BatchRecord
	for rows.Next() {
		var b BatchRecord
		if err := rows.Scan(
			&b.BatchID, &b.BatchPath, &b.Kind, &b.PlanSHA256, &b.ModelName, &b.EngineName,
			&b.Status, &b.CreatedAt, &b.FinishedAt, &b.MetadataJSON,
		); err != nil {
			return nil, err
		}
		if err := tracker.AddRow(int64(len(b.BatchID) + len(b.BatchPath) + len(b.MetadataJSON) + 128)); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// DeleteBatch removes a batch row by batch_id.
func (w *WorkspaceDB) DeleteBatch(ctx context.Context, batchID string) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM batches WHERE batch_id = ?;`, batchID)
		return err
	})
}
