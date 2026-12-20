package store

import (
	"context"
	"database/sql"
	"strings"
)

// --- Exclusivity ---

// ExclusivityRecord is one row in exclusivity_records (kind = 'run' | 'report').
type ExclusivityRecord struct {
	Kind        string
	TargetID    string
	Status      string
	DetailsJSON string
	UpdatedAt   string
}

// UpsertExclusivity inserts or updates a single exclusivity record.
func (w *WorkspaceDB) UpsertExclusivity(ctx context.Context, rec ExclusivityRecord) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if rec.UpdatedAt == "" {
		rec.UpdatedAt = nowUTC()
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO exclusivity_records (kind, target_id, status, details_json, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(kind, target_id) DO UPDATE SET
				status = excluded.status,
				details_json = excluded.details_json,
				updated_at = excluded.updated_at;
		`, rec.Kind, rec.TargetID, rec.Status, rec.DetailsJSON, rec.UpdatedAt)
		return err
	})
}

// ImportExclusivityIfAbsent inserts legacy exclusivity rows without overwriting existing DB entries.
func (w *WorkspaceDB) ImportExclusivityIfAbsent(ctx context.Context, recs []ExclusivityRecord, markerKey string) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	now := nowUTC()
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, rec := range recs {
			ts := rec.UpdatedAt
			if ts == "" {
				ts = now
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO exclusivity_records (kind, target_id, status, details_json, updated_at)
				VALUES (?, ?, ?, ?, ?);
			`, rec.Kind, rec.TargetID, rec.Status, rec.DetailsJSON, ts); err != nil {
				return err
			}
		}
		if markerKey != "" {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO meta_kv (key, value, updated_at) VALUES (?, '1', ?)
				ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;
			`, markerKey, now)
			return err
		}
		return nil
	})
}

// ListExclusivity returns all exclusivity rows (bounded by budget if non-zero).
func (w *WorkspaceDB) ListExclusivity(ctx context.Context, budget Budget) ([]ExclusivityRecord, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	rows, err := w.db.Reader.QueryContext(ctx, `
		SELECT kind, target_id, status, details_json, updated_at
		FROM exclusivity_records;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	tracker := NewBudgetTracker(budget)
	var out []ExclusivityRecord
	for rows.Next() {
		var r ExclusivityRecord
		if err := rows.Scan(&r.Kind, &r.TargetID, &r.Status, &r.DetailsJSON, &r.UpdatedAt); err != nil {
			return nil, err
		}
		if err := tracker.AddRow(int64(len(r.TargetID) + len(r.DetailsJSON) + 64)); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetExclusivityStatuses fetches statuses for the given kind and target IDs.
func (w *WorkspaceDB) GetExclusivityStatuses(ctx context.Context, kind string, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	args = append(args, kind)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	q := `SELECT target_id, status FROM exclusivity_records WHERE kind = ? AND target_id IN (` + strings.Join(placeholders, ",") + `);`
	rows, err := w.db.Reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, rows.Err()
}

// --- Sweeps & Tuning Ledger ---

// SweepRow represents a sweep header row in sweeps.
type SweepRow struct {
	SweepID       string
	SchemaVersion int
	NodeID        string
	State         string
	Mode          string
	Family        string
	Bundle        string
	CreatedAt     string
	UpdatedAt     string
	HeaderJSON    string
}

// SweepItemRow represents one item row in sweep_items.
type SweepItemRow struct {
	SweepID   string
	ItemIndex int
	Round     int
	Status    string
	RunID     string
	ItemJSON  string
	UpdatedAt string
}

// SaveSweep atomically upserts a sweep header and replaces its item rows.
func (w *WorkspaceDB) SaveSweep(ctx context.Context, hdr SweepRow, items []SweepItemRow) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if hdr.UpdatedAt == "" {
		hdr.UpdatedAt = nowUTC()
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO sweeps (
				sweep_id, schema_version, node_id, state, mode, family, bundle,
				created_at, updated_at, header_json
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(sweep_id) DO UPDATE SET
				schema_version = excluded.schema_version,
				node_id = excluded.node_id,
				state = excluded.state,
				mode = excluded.mode,
				family = excluded.family,
				bundle = excluded.bundle,
				created_at = excluded.created_at,
				updated_at = excluded.updated_at,
				header_json = excluded.header_json;
		`, hdr.SweepID, hdr.SchemaVersion, hdr.NodeID, hdr.State, hdr.Mode, hdr.Family, hdr.Bundle,
			hdr.CreatedAt, hdr.UpdatedAt, hdr.HeaderJSON); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sweep_items WHERE sweep_id = ?;`, hdr.SweepID); err != nil {
			return err
		}
		for _, it := range items {
			ts := it.UpdatedAt
			if ts == "" {
				ts = hdr.UpdatedAt
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO sweep_items (sweep_id, item_index, round, status, run_id, item_json, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?);
			`, hdr.SweepID, it.ItemIndex, it.Round, it.Status, it.RunID, it.ItemJSON, ts); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpsertSweepItem updates a single item row and the sweep's updated_at timestamp without
// rewriting untouched sweep items. Returns found=false if the sweep header does not exist.
func (w *WorkspaceDB) UpsertSweepItem(ctx context.Context, sweepID, updatedAt string, item SweepItemRow) (bool, error) {
	if w == nil || w.db == nil {
		return false, ErrClosed
	}
	if updatedAt == "" {
		updatedAt = nowUTC()
	}
	found := false
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE sweeps SET updated_at = ? WHERE sweep_id = ?;`, updatedAt, sweepID)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil || affected == 0 {
			return err
		}
		found = true
		_, err = tx.ExecContext(ctx, `
			INSERT INTO sweep_items (sweep_id, item_index, round, status, run_id, item_json, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(sweep_id, item_index) DO UPDATE SET
				round = excluded.round,
				status = excluded.status,
				run_id = excluded.run_id,
				item_json = excluded.item_json,
				updated_at = excluded.updated_at;
		`, sweepID, item.ItemIndex, item.Round, item.Status, item.RunID, item.ItemJSON, updatedAt)
		return err
	})
	return found, err
}

// GetSweep loads one sweep header and all its ordered items.
func (w *WorkspaceDB) GetSweep(ctx context.Context, sweepID string) (SweepRow, []SweepItemRow, bool, error) {
	if w == nil || w.db == nil {
		return SweepRow{}, nil, false, ErrClosed
	}
	tx, err := w.db.Reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SweepRow{}, nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var hdr SweepRow
	err = tx.QueryRowContext(ctx, `
		SELECT sweep_id, schema_version, node_id, state, mode, family, bundle, created_at, updated_at, header_json
		FROM sweeps WHERE sweep_id = ?;
	`, sweepID).Scan(&hdr.SweepID, &hdr.SchemaVersion, &hdr.NodeID, &hdr.State, &hdr.Mode, &hdr.Family, &hdr.Bundle, &hdr.CreatedAt, &hdr.UpdatedAt, &hdr.HeaderJSON)
	if err == sql.ErrNoRows {
		return SweepRow{}, nil, false, nil
	}
	if err != nil {
		return SweepRow{}, nil, false, err
	}
	items, err := listSweepItemsWithQuerier(ctx, tx, sweepID)
	if err != nil {
		return SweepRow{}, nil, false, err
	}
	return hdr, items, true, nil
}

func listSweepItemsWithQuerier(ctx context.Context, q rowQuerier, sweepID string) ([]SweepItemRow, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT sweep_id, item_index, round, status, run_id, item_json, updated_at
		FROM sweep_items WHERE sweep_id = ? ORDER BY item_index ASC;
	`, sweepID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var items []SweepItemRow
	for rows.Next() {
		var it SweepItemRow
		if err := rows.Scan(&it.SweepID, &it.ItemIndex, &it.Round, &it.Status, &it.RunID, &it.ItemJSON, &it.UpdatedAt); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// SweepWithItems pairs a sweep header with its ordered items.
type SweepWithItems struct {
	Header SweepRow
	Items  []SweepItemRow
}

// ListSweeps returns all sweeps ordered by created_at DESC with their items.
func (w *WorkspaceDB) ListSweeps(ctx context.Context, budget Budget) ([]SweepWithItems, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	tx, err := w.db.Reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
		SELECT sweep_id, schema_version, node_id, state, mode, family, bundle, created_at, updated_at, header_json
		FROM sweeps ORDER BY created_at DESC, sweep_id ASC;
	`)
	if err != nil {
		return nil, err
	}

	tracker := NewBudgetTracker(budget)
	var headers []SweepRow
	for rows.Next() {
		var hdr SweepRow
		if err := rows.Scan(&hdr.SweepID, &hdr.SchemaVersion, &hdr.NodeID, &hdr.State, &hdr.Mode, &hdr.Family, &hdr.Bundle, &hdr.CreatedAt, &hdr.UpdatedAt, &hdr.HeaderJSON); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := tracker.AddRow(int64(len(hdr.HeaderJSON) + 128)); err != nil {
			_ = rows.Close()
			return nil, err
		}
		headers = append(headers, hdr)
	}
	rowsErr := rows.Err()
	_ = rows.Close()
	if rowsErr != nil {
		return nil, rowsErr
	}

	out := make([]SweepWithItems, len(headers))
	for i, hdr := range headers {
		items, err := listSweepItemsWithQuerier(ctx, tx, hdr.SweepID)
		if err != nil {
			return nil, err
		}
		out[i] = SweepWithItems{Header: hdr, Items: items}
	}
	return out, nil
}

// TuningLedgerRow represents one row in tuning_ledger.
type TuningLedgerRow struct {
	Source     string
	RunID      string
	Variant    string
	RecordedAt string
	Engine     string
	Family     string
	Model      string
	Verdict    string
	EntryJSON  string
}

// AppendTuningLedgerRows inserts tuning_ledger entries atomically with PRIMARY KEY dedup.
// Returns the number of newly inserted rows.
func (w *WorkspaceDB) AppendTuningLedgerRows(ctx context.Context, rows []TuningLedgerRow) (int, error) {
	if w == nil || w.db == nil {
		return 0, ErrClosed
	}
	if len(rows) == 0 {
		return 0, nil
	}
	inserted := 0
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			res, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO tuning_ledger (
					source, run_id, variant, recorded_at, engine, family, model, verdict, entry_json
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);
			`, r.Source, r.RunID, r.Variant, r.RecordedAt, r.Engine, r.Family, r.Model, r.Verdict, r.EntryJSON)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				inserted += int(n)
			}
		}
		return nil
	})
	return inserted, err
}

// HasTuningLedgerRun reports whether any tuning_ledger entry exists for (source, run_id).
func (w *WorkspaceDB) HasTuningLedgerRun(ctx context.Context, source, runID string) (bool, error) {
	if w == nil || w.db == nil {
		return false, ErrClosed
	}
	var one int
	err := w.db.Reader.QueryRowContext(ctx, `
		SELECT 1 FROM tuning_ledger WHERE source = ? AND run_id = ? LIMIT 1;
	`, source, runID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// ListTuningLedgerRows returns all tuning_ledger entries ordered by rowid ASC.
func (w *WorkspaceDB) ListTuningLedgerRows(ctx context.Context, budget Budget) ([]TuningLedgerRow, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	rows, err := w.db.Reader.QueryContext(ctx, `
		SELECT source, run_id, variant, recorded_at, engine, family, model, verdict, entry_json
		FROM tuning_ledger ORDER BY rowid ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	tracker := NewBudgetTracker(budget)
	var out []TuningLedgerRow
	for rows.Next() {
		var r TuningLedgerRow
		if err := rows.Scan(&r.Source, &r.RunID, &r.Variant, &r.RecordedAt, &r.Engine, &r.Family, &r.Model, &r.Verdict, &r.EntryJSON); err != nil {
			return nil, err
		}
		if err := tracker.AddRow(int64(len(r.EntryJSON) + 128)); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
