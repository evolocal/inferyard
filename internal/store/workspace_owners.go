package store

import (
	"context"
	"database/sql"
)

// PrimaryServiceOwnerID is the synthetic primary key in service_owners for the
// single primary (benchmark/context_speed/legacy) engine owner record.
const PrimaryServiceOwnerID = "__primary__"

// ServiceOwnerRow represents one row in workspace.db's service_owners table.
type ServiceOwnerRow struct {
	ServiceID string
	IsPrimary bool
	OwnerJSON string
	UpdatedAt string
}

// UpsertServiceOwner writes or replaces one service_owners row atomically.
func (w *WorkspaceDB) UpsertServiceOwner(ctx context.Context, row ServiceOwnerRow) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if row.UpdatedAt == "" {
		row.UpdatedAt = nowUTC()
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO service_owners (service_id, is_primary, owner_json, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(service_id) DO UPDATE SET
				is_primary = excluded.is_primary,
				owner_json = excluded.owner_json,
				updated_at = excluded.updated_at;
		`, row.ServiceID, boolToInt(row.IsPrimary), row.OwnerJSON, row.UpdatedAt)
		return err
	})
}

// GetServiceOwner returns a single service_owners row by service_id.
func (w *WorkspaceDB) GetServiceOwner(ctx context.Context, serviceID string) (ServiceOwnerRow, bool, error) {
	if w == nil || w.db == nil {
		return ServiceOwnerRow{}, false, ErrClosed
	}
	var row ServiceOwnerRow
	var isPrimary int
	err := w.db.Reader.QueryRowContext(ctx, `
		SELECT service_id, is_primary, owner_json, updated_at
		FROM service_owners WHERE service_id = ?;
	`, serviceID).Scan(&row.ServiceID, &isPrimary, &row.OwnerJSON, &row.UpdatedAt)
	if err == sql.ErrNoRows {
		return ServiceOwnerRow{}, false, nil
	}
	if err != nil {
		return ServiceOwnerRow{}, false, err
	}
	row.IsPrimary = isPrimary != 0
	return row, true, nil
}

// ListServiceOwners returns all persisted service_owners rows ordered with primary first, then service_id ASC.
func (w *WorkspaceDB) ListServiceOwners(ctx context.Context) ([]ServiceOwnerRow, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	rows, err := w.db.Reader.QueryContext(ctx, `
		SELECT service_id, is_primary, owner_json, updated_at
		FROM service_owners ORDER BY is_primary DESC, service_id ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []ServiceOwnerRow
	for rows.Next() {
		var r ServiceOwnerRow
		var isPrimary int
		if err := rows.Scan(&r.ServiceID, &isPrimary, &r.OwnerJSON, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.IsPrimary = isPrimary != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteServiceOwner unconditionally removes one service_owners row.
func (w *WorkspaceDB) DeleteServiceOwner(ctx context.Context, serviceID string) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM service_owners WHERE service_id = ?;`, serviceID)
		return err
	})
}

// CompareAndReplaceServiceOwner atomically checks match(currentJSON) inside a write
// transaction and replaces the row when it matches. Returns (false, nil) when missing or mismatched.
func (w *WorkspaceDB) CompareAndReplaceServiceOwner(
	ctx context.Context,
	serviceID string,
	match func(currentJSON string) bool,
	next ServiceOwnerRow,
) (bool, error) {
	if w == nil || w.db == nil {
		return false, ErrClosed
	}
	if next.UpdatedAt == "" {
		next.UpdatedAt = nowUTC()
	}
	replaced := false
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var curJSON string
		err := tx.QueryRowContext(ctx, `SELECT owner_json FROM service_owners WHERE service_id = ?;`, serviceID).Scan(&curJSON)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		if match != nil && !match(curJSON) {
			return nil
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE service_owners
			SET is_primary = ?, owner_json = ?, updated_at = ?
			WHERE service_id = ?;
		`, boolToInt(next.IsPrimary), next.OwnerJSON, next.UpdatedAt, serviceID)
		if err != nil {
			return err
		}
		replaced = true
		return nil
	})
	return replaced, err
}

// CompareAndDeleteServiceOwner atomically deletes the row only when it exists and match(currentJSON)
// returns true. Returns (true, nil) if deleted or already absent; (false, nil) if present and mismatched.
func (w *WorkspaceDB) CompareAndDeleteServiceOwner(
	ctx context.Context,
	serviceID string,
	match func(currentJSON string) bool,
) (bool, error) {
	if w == nil || w.db == nil {
		return false, ErrClosed
	}
	removedOrAbsent := false
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var curJSON string
		err := tx.QueryRowContext(ctx, `SELECT owner_json FROM service_owners WHERE service_id = ?;`, serviceID).Scan(&curJSON)
		if err == sql.ErrNoRows {
			removedOrAbsent = true
			return nil
		}
		if err != nil {
			return err
		}
		if match != nil && !match(curJSON) {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM service_owners WHERE service_id = ?;`, serviceID); err != nil {
			return err
		}
		removedOrAbsent = true
		return nil
	})
	return removedOrAbsent, err
}
