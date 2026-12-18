package core

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"inferyard/internal/store"
)

// --- Remote Nodes ---

func (d *studioDB) loadRemoteNodes(ctx context.Context) (map[string]NodeRecord, string, error) {
	if d == nil || d.db == nil {
		return nil, "", store.ErrClosed
	}
	out := map[string]NodeRecord{}
	rows, err := d.db.Reader.QueryContext(ctx, `SELECT record_json FROM remote_nodes;`)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, "", err
		}
		var r NodeRecord
		if json.Unmarshal([]byte(raw), &r) != nil {
			continue
		}
		if !validNodeID(r.NodeID) || (r.Transport != NodeTransportMTLS && r.Transport != NodeTransportSSH) {
			continue
		}
		r.DisplayName = cmp.Or(r.DisplayName, r.Hostname)
		out[r.NodeID] = r
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	localName, _, err := d.getMeta(ctx, "nodes:local_display_name")
	if err != nil {
		return nil, "", err
	}
	return out, localName, nil
}

func (d *studioDB) saveRemoteNodes(ctx context.Context, records []NodeRecord, localDisplayName string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	ts := now()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		keep := make(map[string]bool, len(records))
		for _, r := range records {
			if !validNodeID(r.NodeID) {
				continue
			}
			raw, err := json.Marshal(r)
			if err != nil {
				return err
			}
			keep[r.NodeID] = true
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO remote_nodes (node_id, transport, display_name, hostname, platform, revoked, record_json, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(node_id) DO UPDATE SET
					transport = excluded.transport,
					display_name = excluded.display_name,
					hostname = excluded.hostname,
					platform = excluded.platform,
					revoked = excluded.revoked,
					record_json = excluded.record_json,
					updated_at = excluded.updated_at;
			`, r.NodeID, r.Transport, r.DisplayName, r.Hostname, r.Platform, boolInt(r.Revoked), string(raw), ts); err != nil {
				return err
			}
		}
		existingRows, err := tx.QueryContext(ctx, `SELECT node_id FROM remote_nodes;`)
		if err != nil {
			return err
		}
		var toDelete []string
		for existingRows.Next() {
			var id string
			if err := existingRows.Scan(&id); err != nil {
				_ = existingRows.Close()
				return err
			}
			if !keep[id] {
				toDelete = append(toDelete, id)
			}
		}
		_ = existingRows.Close()
		for _, id := range toDelete {
			if _, err := tx.ExecContext(ctx, `DELETE FROM remote_nodes WHERE node_id = ?;`, id); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO studio_meta (key, value, updated_at) VALUES ('nodes:local_display_name', ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;
		`, localDisplayName, ts)
		return err
	})
}

// --- Remote Reports Cache ---

type remoteReportCacheRow struct {
	ScopeKey        string
	NodeID          string
	RemoteReportID  string
	ModifiedAt      string
	MetaJSON        string
	SummaryRunsJSON string
	StudioJSON      []byte
	UpdatedAt       string
}

func (d *studioDB) upsertRemoteReport(ctx context.Context, r remoteReportCacheRow) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	if r.UpdatedAt == "" {
		r.UpdatedAt = now()
	}
	if r.SummaryRunsJSON == "" {
		r.SummaryRunsJSON = "[]"
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO remote_reports_cache (
				scope_key, node_id, remote_report_id, modified_at,
				meta_json, summary_runs_json, studio_json, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(scope_key, node_id, remote_report_id) DO UPDATE SET
				modified_at = excluded.modified_at,
				meta_json = excluded.meta_json,
				summary_runs_json = excluded.summary_runs_json,
				studio_json = excluded.studio_json,
				updated_at = excluded.updated_at;
		`, r.ScopeKey, r.NodeID, r.RemoteReportID, r.ModifiedAt, r.MetaJSON, r.SummaryRunsJSON, r.StudioJSON, r.UpdatedAt)
		return err
	})
}

func (d *studioDB) getRemoteReportMeta(ctx context.Context, scopeKey, nodeID, remoteReportID string) (string, string, bool, error) {
	if d == nil || d.db == nil {
		return "", "", false, store.ErrClosed
	}
	var metaJSON, updatedAt string
	err := d.db.Reader.QueryRowContext(ctx, `
		SELECT meta_json, updated_at FROM remote_reports_cache
		WHERE scope_key = ? AND node_id = ? AND remote_report_id = ?;
	`, scopeKey, nodeID, remoteReportID).Scan(&metaJSON, &updatedAt)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return metaJSON, updatedAt, true, nil
}

func (d *studioDB) getRemoteReportBlob(ctx context.Context, scopeKey, nodeID, remoteReportID string) ([]byte, string, bool, error) {
	if d == nil || d.db == nil {
		return nil, "", false, store.ErrClosed
	}
	var blob []byte
	var updatedAt string
	err := d.db.Reader.QueryRowContext(ctx, `
		SELECT studio_json, updated_at FROM remote_reports_cache
		WHERE scope_key = ? AND node_id = ? AND remote_report_id = ?;
	`, scopeKey, nodeID, remoteReportID).Scan(&blob, &updatedAt)
	if err == sql.ErrNoRows {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	return blob, updatedAt, true, nil
}

func (d *studioDB) listRemoteReportSummaries(ctx context.Context, scopeKey, nodeID string) ([]remoteReportCacheRow, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	var (
		rows *sql.Rows
		err  error
	)
	if nodeID != "" {
		rows, err = d.db.Reader.QueryContext(ctx, `
			SELECT node_id, remote_report_id, modified_at, meta_json, summary_runs_json, updated_at
			FROM remote_reports_cache
			WHERE scope_key = ? AND node_id = ?
			ORDER BY modified_at DESC, remote_report_id ASC;
		`, scopeKey, nodeID)
	} else {
		rows, err = d.db.Reader.QueryContext(ctx, `
			SELECT node_id, remote_report_id, modified_at, meta_json, summary_runs_json, updated_at
			FROM remote_reports_cache
			WHERE scope_key = ?
			ORDER BY modified_at DESC, node_id ASC, remote_report_id ASC;
		`, scopeKey)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []remoteReportCacheRow
	for rows.Next() {
		var r remoteReportCacheRow
		r.ScopeKey = scopeKey
		if err := rows.Scan(&r.NodeID, &r.RemoteReportID, &r.ModifiedAt, &r.MetaJSON, &r.SummaryRunsJSON, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *studioDB) hasRemoteReport(ctx context.Context, scopeKey, nodeID, remoteReportID string) bool {
	if d == nil || d.db == nil {
		return false
	}
	var one int
	return d.db.Reader.QueryRowContext(ctx, `
		SELECT 1 FROM remote_reports_cache WHERE scope_key = ? AND node_id = ? AND remote_report_id = ? LIMIT 1;
	`, scopeKey, nodeID, remoteReportID).Scan(&one) == nil
}

func (d *studioDB) deleteRemoteReports(ctx context.Context, scopeKey, nodeID string) (int, error) {
	if d == nil || d.db == nil {
		return 0, store.ErrClosed
	}
	deleted := 0
	err := d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var (
			res sql.Result
			err error
		)
		if nodeID != "" {
			res, err = tx.ExecContext(ctx, `DELETE FROM remote_reports_cache WHERE scope_key = ? AND node_id = ?;`, scopeKey, nodeID)
		} else {
			res, err = tx.ExecContext(ctx, `DELETE FROM remote_reports_cache WHERE scope_key = ?;`, scopeKey)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			deleted = int(n)
		}
		return nil
	})
	return deleted, err
}
