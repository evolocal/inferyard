package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"inferyard/internal/store"
	"strings"
	"time"
)

// --- Service Presets ---

func (d *studioDB) listServicePresets(ctx context.Context, scopeKey, nodeID string) ([]ServicePreset, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	rows, err := d.db.Reader.QueryContext(ctx, `
		SELECT node_id, preset_name, model, engine, port, lan_access, context_size,
		       gpu_layers, threads, extra_args_json, formal, last_started_at
		FROM service_presets
		WHERE scope_key = ? AND node_id = ?
		ORDER BY last_started_at DESC, preset_name ASC;
	`, scopeKey, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]ServicePreset, 0, 8)
	for rows.Next() {
		var p ServicePreset
		var lanInt, formalInt int
		var gpuLayers, threads sql.NullInt64
		var extraJSON string
		if err := rows.Scan(&p.NodeID, &p.PresetName, &p.Model, &p.Engine, &p.Port, &lanInt, &p.ContextSize,
			&gpuLayers, &threads, &extraJSON, &formalInt, &p.LastStartedAt); err != nil {
			return nil, err
		}
		p.LANAccess = lanInt != 0
		p.Formal = formalInt != 0
		if gpuLayers.Valid {
			v := int(gpuLayers.Int64)
			p.GPULayers = &v
		}
		if threads.Valid {
			v := int(threads.Int64)
			p.Threads = &v
		}
		if extraJSON != "" && extraJSON != "[]" && extraJSON != "null" {
			_ = json.Unmarshal([]byte(extraJSON), &p.ExtraArgs)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *studioDB) saveServicePreset(ctx context.Context, scopeKey string, p ServicePreset, allowOverwrite bool) (existed bool, err error) {
	if d == nil || d.db == nil {
		return false, store.ErrClosed
	}
	args := p.ExtraArgs
	if args == nil {
		args = []string{}
	}
	extraRaw, err := json.Marshal(args)
	if err != nil {
		return false, err
	}
	var gpuAny, thrAny any
	if p.GPULayers != nil {
		gpuAny = *p.GPULayers
	}
	if p.Threads != nil {
		thrAny = *p.Threads
	}
	ts := now()
	err = d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if !allowOverwrite {
			var one int
			qErr := tx.QueryRowContext(ctx, `
				SELECT 1 FROM service_presets
				WHERE scope_key = ? AND node_id = ? AND model = ? AND engine = ? AND preset_name = ?;
			`, scopeKey, p.NodeID, p.Model, p.Engine, p.PresetName).Scan(&one)
			if qErr == nil {
				existed = true
				return nil
			}
			if qErr != sql.ErrNoRows {
				return qErr
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO service_presets (
				scope_key, node_id, model, engine, preset_name,
				port, lan_access, context_size, gpu_layers, threads,
				extra_args_json, formal, last_started_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(scope_key, node_id, model, engine, preset_name) DO UPDATE SET
				port = excluded.port,
				lan_access = excluded.lan_access,
				context_size = excluded.context_size,
				gpu_layers = excluded.gpu_layers,
				threads = excluded.threads,
				extra_args_json = excluded.extra_args_json,
				formal = excluded.formal,
				last_started_at = excluded.last_started_at,
				updated_at = excluded.updated_at;
		`, scopeKey, p.NodeID, p.Model, p.Engine, p.PresetName,
			p.Port, boolInt(p.LANAccess), p.ContextSize, gpuAny, thrAny,
			string(extraRaw), boolInt(p.Formal), p.LastStartedAt, ts)
		return err
	})
	return existed, err
}

func (d *studioDB) importServicePresetsIfAbsent(ctx context.Context, scopeKey string, presets []ServicePreset, markerKey string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	ts := now()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, p := range presets {
			nodeID := normalizePresetNodeID(p.NodeID)
			model, engine, name := strings.TrimSpace(p.Model), strings.TrimSpace(p.Engine), strings.TrimSpace(p.PresetName)
			if model == "" || engine == "" {
				continue
			}
			args := p.ExtraArgs
			if args == nil {
				args = []string{}
			}
			extraRaw, err := json.Marshal(args)
			if err != nil {
				continue
			}
			var gpuAny, thrAny any
			if p.GPULayers != nil {
				gpuAny = *p.GPULayers
			}
			if p.Threads != nil {
				thrAny = *p.Threads
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO service_presets (
					scope_key, node_id, model, engine, preset_name,
					port, lan_access, context_size, gpu_layers, threads,
					extra_args_json, formal, last_started_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
			`, scopeKey, nodeID, model, engine, name,
				p.Port, boolInt(p.LANAccess), p.ContextSize, gpuAny, thrAny,
				string(extraRaw), boolInt(p.Formal), p.LastStartedAt, ts); err != nil {
				return err
			}
		}
		if markerKey != "" {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO studio_meta (key, value, updated_at) VALUES (?, '1', ?)
				ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;
			`, markerKey, ts)
			return err
		}
		return nil
	})
}

func (d *studioDB) deleteServicePresets(ctx context.Context, scopeKey, nodeID string, keys []ServicePresetKey) (int, error) {
	if d == nil || d.db == nil {
		return 0, store.ErrClosed
	}
	removed := 0
	err := d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, k := range keys {
			res, err := tx.ExecContext(ctx, `
				DELETE FROM service_presets
				WHERE scope_key = ? AND node_id = ? AND model = ? AND engine = ? AND preset_name = ?;
			`, scopeKey, nodeID, k.Model, k.Engine, k.PresetName)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				removed += int(n)
			}
		}
		return nil
	})
	return removed, err
}

// --- Service Exits ---

func (d *studioDB) listServiceExits(ctx context.Context, scopeKey string) ([]ServiceExitNotice, error) {
	if d == nil || d.db == nil {
		return nil, store.ErrClosed
	}
	rows, err := d.db.Reader.QueryContext(ctx, `
		SELECT payload_json FROM service_exits
		WHERE scope_key = ?
		ORDER BY created_ord DESC, rowid DESC;
	`, scopeKey)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []ServiceExitNotice
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var n ServiceExitNotice
		if json.Unmarshal([]byte(raw), &n) != nil || n.ID == "" || n.Dismissed {
			continue
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (d *studioDB) upsertServiceExit(ctx context.Context, scopeKey string, notice ServiceExitNotice) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	raw, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	ord := time.Now().UTC().UnixNano()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO service_exits (scope_key, notice_id, service_id, model, engine, created_ord, payload_json, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(scope_key, notice_id) DO UPDATE SET
				service_id = excluded.service_id,
				model = excluded.model,
				engine = excluded.engine,
				created_ord = excluded.created_ord,
				payload_json = excluded.payload_json,
				updated_at = excluded.updated_at;
		`, scopeKey, notice.ID, notice.ServiceID, notice.Model, notice.Engine, ord, string(raw), now())
		return err
	})
}

func (d *studioDB) importServiceExitsIfAbsent(ctx context.Context, scopeKey string, notices []ServiceExitNotice, markerKey string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	ts := now()
	baseOrd := time.Now().UTC().UnixNano()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for i, n := range notices {
			if n.ID == "" || n.Dismissed {
				continue
			}
			raw, err := json.Marshal(n)
			if err != nil {
				continue
			}
			// Preserve slice order: index 0 is newest (highest created_ord).
			ord := baseOrd - int64(i)
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO service_exits (scope_key, notice_id, service_id, model, engine, created_ord, payload_json, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?);
			`, scopeKey, n.ID, n.ServiceID, n.Model, n.Engine, ord, string(raw), ts); err != nil {
				return err
			}
		}
		if markerKey != "" {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO studio_meta (key, value, updated_at) VALUES (?, '1', ?)
				ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;
			`, markerKey, ts)
			return err
		}
		return nil
	})
}

func (d *studioDB) deleteServiceExitByID(ctx context.Context, scopeKey, noticeID string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM service_exits WHERE scope_key = ? AND notice_id = ?;`, scopeKey, noticeID)
		return err
	})
}

func (d *studioDB) deleteServiceExitsByService(ctx context.Context, scopeKey, serviceID, model, engine string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if serviceID != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM service_exits WHERE scope_key = ? AND service_id = ?;`, scopeKey, serviceID); err != nil {
				return err
			}
		}
		if model != "" && engine != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM service_exits WHERE scope_key = ? AND model = ? AND engine = ?;`, scopeKey, model, engine); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *studioDB) clearServiceExits(ctx context.Context, scopeKey string) error {
	if d == nil || d.db == nil {
		return store.ErrClosed
	}
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM service_exits WHERE scope_key = ?;`, scopeKey)
		return err
	})
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
