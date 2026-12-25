package store

import (
	"context"
	"database/sql"
	"strings"
)

const PrimaryServiceOwnerID = "__primary__"

type ExclusivityRecord struct {
	Kind, TargetID, Status, DetailsJSON, UpdatedAt string
}

type SweepRow struct {
	SweepID                                                               string
	SchemaVersion                                                         int
	NodeID, State, Mode, Family, Bundle, CreatedAt, UpdatedAt, HeaderJSON string
}

type SweepItemRow struct {
	SweepID                            string
	ItemIndex, Round                   int
	Status, RunID, ItemJSON, UpdatedAt string
}

type SweepWithItems struct {
	Header SweepRow
	Items  []SweepItemRow
}

type TuningLedgerRow struct {
	Source, RunID, Variant, RecordedAt, Engine, Family, Model, Verdict, EntryJSON string
}

type MatrixRunRow struct {
	MatrixID, OutputDir, Status, PlanSHA256, CreatedAt, UpdatedAt, PayloadJSON string
}

type MatrixTrialRow struct {
	MatrixID, TrialID                     string
	Attempt                               int
	Status, RunID, UpdatedAt, PayloadJSON string
}

type AgentBenchTaskRow struct {
	TaskID, State, Stage, AgentID, ScenarioID string
	ContextTier                               int64
	RunPath, CreatedAt, UpdatedAt             string
	TaskJSON, ResultJSON                      string
}

type ServiceOwnerRow struct {
	ServiceID string
	IsPrimary bool
	OwnerJSON string
	UpdatedAt string
}

var (
	sweepCols      = []string{"sweep_id", "schema_version", "node_id", "state", "mode", "family", "bundle", "created_at", "updated_at", "header_json"}
	matrixRunCols  = []string{"matrix_id", "output_dir", "status", "plan_sha256", "created_at", "updated_at", "payload_json"}
	upsertExclSQL  = buildUpsertSQL("exclusivity_records", []string{"kind", "target_id", "status", "details_json", "updated_at"}, []string{"kind", "target_id"}, nil, "")
	upsertSweepSQL = buildUpsertSQL("sweeps", sweepCols, []string{"sweep_id"}, nil, "")
	upsertItemSQL  = buildUpsertSQL("sweep_items", []string{"sweep_id", "item_index", "round", "status", "run_id", "item_json", "updated_at"}, []string{"sweep_id", "item_index"}, nil, "")
	upsertMxRunSQL = buildUpsertSQL("matrix_runs", matrixRunCols, []string{"matrix_id"}, map[string]string{"created_at": "matrix_runs.created_at"}, "")
	upsertMxTrSQL  = buildUpsertSQL("matrix_trials", []string{"matrix_id", "trial_id", "attempt", "status", "run_id", "updated_at", "payload_json"}, []string{"matrix_id", "trial_id", "attempt"}, nil, "")
	upsertAgentSQL = buildUpsertSQL("agent_bench_tasks",
		[]string{"task_id", "state", "stage", "agent_id", "scenario_id", "context_tier", "run_path", "created_at", "updated_at", "task_json", "result_json"},
		[]string{"task_id"}, map[string]string{"result_json": "CASE WHEN excluded.result_json <> '' THEN excluded.result_json ELSE agent_bench_tasks.result_json END"}, "")
	upsertOwnerSQL = buildUpsertSQL("service_owners", []string{"service_id", "is_primary", "owner_json", "updated_at"}, []string{"service_id"}, nil, "")
)

// --- Exclusivity ---

func (w *WorkspaceDB) UpsertExclusivity(ctx context.Context, rec ExclusivityRecord) error {
	return w.execWrite(ctx, upsertExclSQL, rec.Kind, rec.TargetID, rec.Status, rec.DetailsJSON, defStr(rec.UpdatedAt, nowUTC()))
}

func (w *WorkspaceDB) ImportExclusivityIfAbsent(ctx context.Context, recs []ExclusivityRecord, markerKey string) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	now := nowUTC()
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, r := range recs {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO exclusivity_records (kind, target_id, status, details_json, updated_at) VALUES (?, ?, ?, ?, ?);`,
				r.Kind, r.TargetID, r.Status, r.DetailsJSON, defStr(r.UpdatedAt, now)); err != nil {
				return err
			}
		}
		if markerKey != "" {
			_, err := tx.ExecContext(ctx, `INSERT INTO meta_kv (key, value, updated_at) VALUES (?, '1', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;`, markerKey, now)
			return err
		}
		return nil
	})
}

func (w *WorkspaceDB) ListExclusivity(ctx context.Context, budget Budget) ([]ExclusivityRecord, error) {
	if err := w.checkOpen(); err != nil {
		return nil, err
	}
	return queryList(ctx, w.db.Reader, budget, `SELECT kind, target_id, status, details_json, updated_at FROM exclusivity_records;`, func(rows *sql.Rows) (ExclusivityRecord, int64, error) {
		var r ExclusivityRecord
		err := rows.Scan(&r.Kind, &r.TargetID, &r.Status, &r.DetailsJSON, &r.UpdatedAt)
		return r, int64(len(r.TargetID) + len(r.DetailsJSON) + 64), err
	})
}

func (w *WorkspaceDB) GetExclusivityStatuses(ctx context.Context, kind string, ids []string) (map[string]string, error) {
	if err := w.checkOpen(); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, kind)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := w.db.Reader.QueryContext(ctx, `SELECT target_id, status FROM exclusivity_records WHERE kind = ? AND target_id IN (?`+strings.Repeat(",?", len(ids)-1)+`);`, args...)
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

func (w *WorkspaceDB) SaveSweep(ctx context.Context, hdr SweepRow, items []SweepItemRow) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	hdr.UpdatedAt = defStr(hdr.UpdatedAt, nowUTC())
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, upsertSweepSQL, hdr.SweepID, hdr.SchemaVersion, hdr.NodeID, hdr.State, hdr.Mode, hdr.Family, hdr.Bundle, hdr.CreatedAt, hdr.UpdatedAt, hdr.HeaderJSON); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sweep_items WHERE sweep_id = ?;`, hdr.SweepID); err != nil {
			return err
		}
		for _, it := range items {
			if _, err := tx.ExecContext(ctx, `INSERT INTO sweep_items (sweep_id, item_index, round, status, run_id, item_json, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?);`,
				hdr.SweepID, it.ItemIndex, it.Round, it.Status, it.RunID, it.ItemJSON, defStr(it.UpdatedAt, hdr.UpdatedAt)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *WorkspaceDB) UpsertSweepItem(ctx context.Context, sweepID, updatedAt string, item SweepItemRow) (bool, error) {
	if err := w.checkOpen(); err != nil {
		return false, err
	}
	updatedAt = defStr(updatedAt, nowUTC())
	found := false
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE sweeps SET updated_at = ? WHERE sweep_id = ?;`, updatedAt, sweepID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		found = true
		_, err = tx.ExecContext(ctx, upsertItemSQL, sweepID, item.ItemIndex, item.Round, item.Status, item.RunID, item.ItemJSON, updatedAt)
		return err
	})
	return found, err
}

func (w *WorkspaceDB) GetSweep(ctx context.Context, sweepID string) (SweepRow, []SweepItemRow, bool, error) {
	var hdr SweepRow
	var items []SweepItemRow
	var found bool
	err := w.withReadTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT `+strings.Join(sweepCols, ", ")+` FROM sweeps WHERE sweep_id = ?;`, sweepID).Scan(
			&hdr.SweepID, &hdr.SchemaVersion, &hdr.NodeID, &hdr.State, &hdr.Mode, &hdr.Family, &hdr.Bundle, &hdr.CreatedAt, &hdr.UpdatedAt, &hdr.HeaderJSON)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		items, err = listSweepItems(ctx, tx, sweepID)
		found = err == nil
		return err
	})
	return hdr, items, found, err
}

func (w *WorkspaceDB) ListSweeps(ctx context.Context, budget Budget) ([]SweepWithItems, error) {
	var out []SweepWithItems
	err := w.withReadTx(ctx, func(tx *sql.Tx) error {
		headers, err := queryList(ctx, tx, budget, `SELECT `+strings.Join(sweepCols, ", ")+` FROM sweeps ORDER BY created_at DESC, sweep_id ASC;`, func(rows *sql.Rows) (SweepRow, int64, error) {
			var h SweepRow
			err := rows.Scan(&h.SweepID, &h.SchemaVersion, &h.NodeID, &h.State, &h.Mode, &h.Family, &h.Bundle, &h.CreatedAt, &h.UpdatedAt, &h.HeaderJSON)
			return h, int64(len(h.HeaderJSON) + 128), err
		})
		if err != nil {
			return err
		}
		out = make([]SweepWithItems, len(headers))
		for i, h := range headers {
			items, err := listSweepItems(ctx, tx, h.SweepID)
			if err != nil {
				return err
			}
			out[i] = SweepWithItems{Header: h, Items: items}
		}
		return nil
	})
	return out, err
}

func listSweepItems(ctx context.Context, q rowQuerier, sweepID string) ([]SweepItemRow, error) {
	return queryList(ctx, q, Budget{}, `SELECT sweep_id, item_index, round, status, run_id, item_json, updated_at FROM sweep_items WHERE sweep_id = ? ORDER BY item_index ASC;`,
		func(rows *sql.Rows) (SweepItemRow, int64, error) {
			var it SweepItemRow
			return it, 0, rows.Scan(&it.SweepID, &it.ItemIndex, &it.Round, &it.Status, &it.RunID, &it.ItemJSON, &it.UpdatedAt)
		}, sweepID)
}

func (w *WorkspaceDB) AppendTuningLedgerRows(ctx context.Context, rows []TuningLedgerRow) (int, error) {
	if err := w.checkOpen(); err != nil || len(rows) == 0 {
		return 0, err
	}
	inserted := 0
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO tuning_ledger (source, run_id, variant, recorded_at, engine, family, model, verdict, entry_json) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
				r.Source, r.RunID, r.Variant, r.RecordedAt, r.Engine, r.Family, r.Model, r.Verdict, r.EntryJSON)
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

func (w *WorkspaceDB) HasTuningLedgerRun(ctx context.Context, source, runID string) (bool, error) {
	if err := w.checkOpen(); err != nil {
		return false, err
	}
	_, ok, err := queryOne(ctx, w.db.Reader, `SELECT 1 FROM tuning_ledger WHERE source = ? AND run_id = ? LIMIT 1;`, func(r *sql.Row) (int, error) {
		var one int
		return one, r.Scan(&one)
	}, source, runID)
	return ok, err
}

func (w *WorkspaceDB) ListTuningLedgerRows(ctx context.Context, budget Budget) ([]TuningLedgerRow, error) {
	if err := w.checkOpen(); err != nil {
		return nil, err
	}
	return queryList(ctx, w.db.Reader, budget, `SELECT source, run_id, variant, recorded_at, engine, family, model, verdict, entry_json FROM tuning_ledger ORDER BY rowid ASC;`,
		func(rows *sql.Rows) (TuningLedgerRow, int64, error) {
			var r TuningLedgerRow
			err := rows.Scan(&r.Source, &r.RunID, &r.Variant, &r.RecordedAt, &r.Engine, &r.Family, &r.Model, &r.Verdict, &r.EntryJSON)
			return r, int64(len(r.EntryJSON) + 128), err
		})
}

// --- Matrix ---

func (w *WorkspaceDB) UpsertMatrixRun(ctx context.Context, row MatrixRunRow) error {
	return w.UpsertMatrixRunWithTrials(ctx, row, nil)
}

func (w *WorkspaceDB) UpsertMatrixTrial(ctx context.Context, row MatrixTrialRow) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	ts := defStr(row.UpdatedAt, nowUTC())
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, upsertMxTrSQL, row.MatrixID, row.TrialID, posOr(row.Attempt, 1), row.Status, row.RunID, ts, defStr(row.PayloadJSON, "{}")); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE matrix_runs SET updated_at = ? WHERE matrix_id = ?;`, ts, row.MatrixID)
		return err
	})
}

func (w *WorkspaceDB) UpsertMatrixRunWithTrials(ctx context.Context, run MatrixRunRow, trials []MatrixTrialRow) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	now := nowUTC()
	run.CreatedAt, run.UpdatedAt = defStr(run.CreatedAt, now), defStr(run.UpdatedAt, now)
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, upsertMxRunSQL, run.MatrixID, run.OutputDir, run.Status, run.PlanSHA256, run.CreatedAt, run.UpdatedAt, defStr(run.PayloadJSON, "{}")); err != nil {
			return err
		}
		for _, tr := range trials {
			if _, err := tx.ExecContext(ctx, upsertMxTrSQL, defStr(tr.MatrixID, run.MatrixID), tr.TrialID, posOr(tr.Attempt, 1), tr.Status, tr.RunID, defStr(tr.UpdatedAt, run.UpdatedAt), defStr(tr.PayloadJSON, "{}")); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *WorkspaceDB) getMatrixRunBy(ctx context.Context, col, val string) (MatrixRunRow, bool, error) {
	if err := w.checkOpen(); err != nil {
		return MatrixRunRow{}, false, err
	}
	return queryOne(ctx, w.db.Reader, `SELECT `+strings.Join(matrixRunCols, ", ")+` FROM matrix_runs WHERE `+col+` = ?;`,
		func(row *sql.Row) (MatrixRunRow, error) {
			var r MatrixRunRow
			return r, row.Scan(&r.MatrixID, &r.OutputDir, &r.Status, &r.PlanSHA256, &r.CreatedAt, &r.UpdatedAt, &r.PayloadJSON)
		}, val)
}

func (w *WorkspaceDB) GetMatrixRun(ctx context.Context, matrixID string) (MatrixRunRow, bool, error) {
	return w.getMatrixRunBy(ctx, "matrix_id", matrixID)
}

func (w *WorkspaceDB) GetMatrixRunByOutputDir(ctx context.Context, outputDir string) (MatrixRunRow, bool, error) {
	return w.getMatrixRunBy(ctx, "output_dir", outputDir)
}

func (w *WorkspaceDB) ListMatrixTrials(ctx context.Context, matrixID string) ([]MatrixTrialRow, error) {
	if err := w.checkOpen(); err != nil {
		return nil, err
	}
	return queryList(ctx, w.db.Reader, Budget{}, `SELECT matrix_id, trial_id, attempt, status, run_id, updated_at, payload_json FROM matrix_trials WHERE matrix_id = ? ORDER BY trial_id ASC, attempt ASC;`,
		func(rows *sql.Rows) (MatrixTrialRow, int64, error) {
			var tr MatrixTrialRow
			return tr, 0, rows.Scan(&tr.MatrixID, &tr.TrialID, &tr.Attempt, &tr.Status, &tr.RunID, &tr.UpdatedAt, &tr.PayloadJSON)
		}, matrixID)
}

// --- Agent Bench Tasks ---

func (w *WorkspaceDB) UpsertAgentBenchTask(ctx context.Context, rec AgentBenchTaskRow) error {
	return w.execWrite(ctx, upsertAgentSQL, rec.TaskID, rec.State, rec.Stage, rec.AgentID, rec.ScenarioID, rec.ContextTier, rec.RunPath, rec.CreatedAt, defStr(rec.UpdatedAt, nowUTC()), rec.TaskJSON, rec.ResultJSON)
}

func (w *WorkspaceDB) SaveAgentBenchResult(ctx context.Context, taskID, resultJSON string) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	now := nowUTC()
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE agent_bench_tasks SET result_json = ?, updated_at = ? WHERE task_id = ?;`, resultJSON, now, taskID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_bench_tasks (task_id, state, stage, agent_id, scenario_id, context_tier, run_path, created_at, updated_at, task_json, result_json) VALUES (?, 'done', 'done', '', '', 0, '', ?, ?, '', ?);`, taskID, now, now, resultJSON)
		return err
	})
}

func (w *WorkspaceDB) GetAgentBenchResult(ctx context.Context, taskID string) (string, bool, error) {
	if err := w.checkOpen(); err != nil {
		return "", false, err
	}
	raw, ok, err := queryOne(ctx, w.db.Reader, `SELECT result_json FROM agent_bench_tasks WHERE task_id = ?;`, func(r *sql.Row) (string, error) {
		var s string
		return s, r.Scan(&s)
	}, taskID)
	return raw, ok && raw != "", err
}

func (w *WorkspaceDB) ListAgentBenchTasks(ctx context.Context, budget Budget) ([]AgentBenchTaskRow, error) {
	if err := w.checkOpen(); err != nil {
		return nil, err
	}
	return queryList(ctx, w.db.Reader, budget, `SELECT task_id, state, stage, agent_id, scenario_id, context_tier, run_path, created_at, updated_at, task_json FROM agent_bench_tasks WHERE task_json <> '' ORDER BY created_at DESC, task_id ASC;`,
		func(rows *sql.Rows) (AgentBenchTaskRow, int64, error) {
			var r AgentBenchTaskRow
			err := rows.Scan(&r.TaskID, &r.State, &r.Stage, &r.AgentID, &r.ScenarioID, &r.ContextTier, &r.RunPath, &r.CreatedAt, &r.UpdatedAt, &r.TaskJSON)
			return r, int64(len(r.TaskJSON) + 128), err
		})
}

// --- Service Owners ---

func (w *WorkspaceDB) UpsertServiceOwner(ctx context.Context, row ServiceOwnerRow) error {
	return w.execWrite(ctx, upsertOwnerSQL, row.ServiceID, boolToInt(row.IsPrimary), row.OwnerJSON, defStr(row.UpdatedAt, nowUTC()))
}

func (w *WorkspaceDB) GetServiceOwner(ctx context.Context, serviceID string) (ServiceOwnerRow, bool, error) {
	if err := w.checkOpen(); err != nil {
		return ServiceOwnerRow{}, false, err
	}
	return queryOne(ctx, w.db.Reader, `SELECT service_id, is_primary, owner_json, updated_at FROM service_owners WHERE service_id = ?;`,
		func(row *sql.Row) (ServiceOwnerRow, error) {
			var r ServiceOwnerRow
			return r, row.Scan(&r.ServiceID, &r.IsPrimary, &r.OwnerJSON, &r.UpdatedAt)
		}, serviceID)
}

func (w *WorkspaceDB) ListServiceOwners(ctx context.Context) ([]ServiceOwnerRow, error) {
	if err := w.checkOpen(); err != nil {
		return nil, err
	}
	return queryList(ctx, w.db.Reader, Budget{}, `SELECT service_id, is_primary, owner_json, updated_at FROM service_owners ORDER BY is_primary DESC, service_id ASC;`,
		func(rows *sql.Rows) (ServiceOwnerRow, int64, error) {
			var r ServiceOwnerRow
			return r, 0, rows.Scan(&r.ServiceID, &r.IsPrimary, &r.OwnerJSON, &r.UpdatedAt)
		})
}

func (w *WorkspaceDB) DeleteServiceOwner(ctx context.Context, serviceID string) error {
	return w.execWrite(ctx, `DELETE FROM service_owners WHERE service_id = ?;`, serviceID)
}

func (w *WorkspaceDB) CompareAndReplaceServiceOwner(ctx context.Context, serviceID string, match func(string) bool, next ServiceOwnerRow) (bool, error) {
	if err := w.checkOpen(); err != nil {
		return false, err
	}
	replaced := false
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var cur string
		if err := tx.QueryRowContext(ctx, `SELECT owner_json FROM service_owners WHERE service_id = ?;`, serviceID).Scan(&cur); err == sql.ErrNoRows {
			return nil
		} else if err != nil {
			return err
		}
		if match != nil && !match(cur) {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE service_owners SET is_primary = ?, owner_json = ?, updated_at = ? WHERE service_id = ?;`,
			boolToInt(next.IsPrimary), next.OwnerJSON, defStr(next.UpdatedAt, nowUTC()), serviceID); err != nil {
			return err
		}
		replaced = true
		return nil
	})
	return replaced, err
}

func (w *WorkspaceDB) CompareAndDeleteServiceOwner(ctx context.Context, serviceID string, match func(string) bool) (bool, error) {
	if err := w.checkOpen(); err != nil {
		return false, err
	}
	ok := false
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var cur string
		if err := tx.QueryRowContext(ctx, `SELECT owner_json FROM service_owners WHERE service_id = ?;`, serviceID).Scan(&cur); err == sql.ErrNoRows {
			ok = true
			return nil
		} else if err != nil {
			return err
		}
		if match != nil && !match(cur) {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM service_owners WHERE service_id = ?;`, serviceID); err != nil {
			return err
		}
		ok = true
		return nil
	})
	return ok, err
}
