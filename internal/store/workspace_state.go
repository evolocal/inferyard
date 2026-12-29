package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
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
type packedMatrixRun struct {
	Run    MatrixRunRow     `json:"run"`
	Trials []MatrixTrialRow `json:"trials,omitempty"`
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

var upsertOwnerSQL = buildUpsertSQL("service_owners", []string{"service_id", "is_primary", "owner_json", "updated_at"}, []string{"service_id"}, nil, "")

func readPack[T any](w *WorkspaceDB, ctx context.Context, name string) (T, bool, error) {
	if err := w.checkOpen(); err != nil {
		var zero T
		return zero, false, err
	}
	return loadPack[T](ctx, w.db.Reader, name)
}

func mutatePack[T any](w *WorkspaceDB, ctx context.Context, name string, fn func(tx *sql.Tx, cur T) (T, bool, error)) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, _, err := loadPack[T](ctx, tx, name)
		if err != nil {
			return err
		}
		next, save, err := fn(tx, cur)
		if err != nil || !save {
			return err
		}
		return savePackTx(ctx, tx, name, next)
	})
}

func budgetSlice[T any](rows []T, budget Budget, sizeFn func(T) int64) ([]T, error) {
	bc := budgetCounter{limit: budget}
	out := make([]T, 0, len(rows))
	for _, r := range rows {
		if err := bc.add(sizeFn(r)); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (w *WorkspaceDB) UpsertExclusivity(ctx context.Context, rec ExclusivityRecord) error {
	if rec.Kind != "run" && rec.Kind != "report" {
		return fmt.Errorf("store: invalid exclusivity kind %q", rec.Kind)
	}
	rec.UpdatedAt = defStr(rec.UpdatedAt, nowUTC())
	return mutatePack(w, ctx, packExclusivity, func(_ *sql.Tx, rows []ExclusivityRecord) ([]ExclusivityRecord, bool, error) {
		for i := range rows {
			if rows[i].Kind == rec.Kind && rows[i].TargetID == rec.TargetID {
				rows[i] = rec
				return rows, true, nil
			}
		}
		return append(rows, rec), true, nil
	})
}

func (w *WorkspaceDB) ImportExclusivityIfAbsent(ctx context.Context, recs []ExclusivityRecord, markerKey string) error {
	now := nowUTC()
	return mutatePack(w, ctx, packExclusivity, func(tx *sql.Tx, rows []ExclusivityRecord) ([]ExclusivityRecord, bool, error) {
		seen := make(map[[2]string]bool, len(rows))
		for _, r := range rows {
			seen[[2]string{r.Kind, r.TargetID}] = true
		}
		changed := false
		for _, r := range recs {
			if r.Kind != "run" && r.Kind != "report" {
				return nil, false, fmt.Errorf("store: invalid exclusivity kind %q", r.Kind)
			}
			if k := [2]string{r.Kind, r.TargetID}; !seen[k] {
				r.UpdatedAt = defStr(r.UpdatedAt, now)
				rows, seen[k], changed = append(rows, r), true, true
			}
		}
		if markerKey != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO meta_kv (key, value, updated_at) VALUES (?, '1', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;`, markerKey, now); err != nil {
				return nil, false, err
			}
		}
		return rows, changed, nil
	})
}

func (w *WorkspaceDB) ListExclusivity(ctx context.Context, budget Budget) ([]ExclusivityRecord, error) {
	rows, ok, err := readPack[[]ExclusivityRecord](w, ctx, packExclusivity)
	if err != nil || !ok {
		return nil, err
	}
	return budgetSlice(rows, budget, func(r ExclusivityRecord) int64 { return int64(len(r.TargetID) + len(r.DetailsJSON) + 64) })
}

func (w *WorkspaceDB) GetExclusivityStatuses(ctx context.Context, kind string, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	rows, ok, err := readPack[[]ExclusivityRecord](w, ctx, packExclusivity)
	if err != nil || !ok || len(ids) == 0 {
		return out, err
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	for _, r := range rows {
		if r.Kind == kind && want[r.TargetID] {
			out[r.TargetID] = r.Status
		}
	}
	return out, nil
}

func (w *WorkspaceDB) SaveSweep(ctx context.Context, hdr SweepRow, items []SweepItemRow) error {
	hdr.SchemaVersion, hdr.NodeID, hdr.UpdatedAt = posOr(hdr.SchemaVersion, 1), defStr(hdr.NodeID, "local"), defStr(hdr.UpdatedAt, nowUTC())
	norm := make([]SweepItemRow, len(items))
	for i, it := range items {
		it.SweepID, it.UpdatedAt = hdr.SweepID, defStr(it.UpdatedAt, hdr.UpdatedAt)
		norm[i] = it
	}
	sort.Slice(norm, func(i, j int) bool { return norm[i].ItemIndex < norm[j].ItemIndex })
	entry := SweepWithItems{Header: hdr, Items: norm}
	return mutatePack(w, ctx, packSweeps, func(_ *sql.Tx, rows []SweepWithItems) ([]SweepWithItems, bool, error) {
		for i := range rows {
			if rows[i].Header.SweepID == hdr.SweepID {
				rows[i] = entry
				return rows, true, nil
			}
		}
		return append(rows, entry), true, nil
	})
}

func (w *WorkspaceDB) UpsertSweepItem(ctx context.Context, sweepID, updatedAt string, item SweepItemRow) (bool, error) {
	updatedAt = defStr(updatedAt, nowUTC())
	item.SweepID, item.UpdatedAt = sweepID, updatedAt
	found := false
	err := mutatePack(w, ctx, packSweeps, func(_ *sql.Tx, rows []SweepWithItems) ([]SweepWithItems, bool, error) {
		for i := range rows {
			if rows[i].Header.SweepID != sweepID {
				continue
			}
			found, rows[i].Header.UpdatedAt = true, updatedAt
			for j := range rows[i].Items {
				if rows[i].Items[j].ItemIndex == item.ItemIndex {
					rows[i].Items[j] = item
					return rows, true, nil
				}
			}
			rows[i].Items = append(rows[i].Items, item)
			sort.Slice(rows[i].Items, func(a, b int) bool { return rows[i].Items[a].ItemIndex < rows[i].Items[b].ItemIndex })
			return rows, true, nil
		}
		return rows, false, nil
	})
	return found, err
}

func (w *WorkspaceDB) GetSweep(ctx context.Context, sweepID string) (SweepRow, []SweepItemRow, bool, error) {
	rows, ok, err := readPack[[]SweepWithItems](w, ctx, packSweeps)
	if err != nil || !ok {
		return SweepRow{}, nil, false, err
	}
	for _, r := range rows {
		if r.Header.SweepID == sweepID {
			return r.Header, r.Items, true, nil
		}
	}
	return SweepRow{}, nil, false, nil
}

func (w *WorkspaceDB) ListSweeps(ctx context.Context, budget Budget) ([]SweepWithItems, error) {
	rows, ok, err := readPack[[]SweepWithItems](w, ctx, packSweeps)
	if err != nil || !ok {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Header.CreatedAt != rows[j].Header.CreatedAt {
			return rows[i].Header.CreatedAt > rows[j].Header.CreatedAt
		}
		return rows[i].Header.SweepID < rows[j].Header.SweepID
	})
	return budgetSlice(rows, budget, func(r SweepWithItems) int64 { return int64(len(r.Header.HeaderJSON) + 128) })
}

func (w *WorkspaceDB) AppendTuningLedgerRows(ctx context.Context, rows []TuningLedgerRow) (int, error) {
	if err := w.checkOpen(); err != nil || len(rows) == 0 {
		return 0, err
	}
	inserted := 0
	err := mutatePack(w, ctx, packTuningLedger, func(_ *sql.Tx, cur []TuningLedgerRow) ([]TuningLedgerRow, bool, error) {
		seen := make(map[[3]string]bool, len(cur))
		for _, r := range cur {
			seen[[3]string{r.Source, r.RunID, r.Variant}] = true
		}
		for _, r := range rows {
			if k := [3]string{r.Source, r.RunID, r.Variant}; !seen[k] {
				seen[k], cur, inserted = true, append(cur, r), inserted+1
			}
		}
		return cur, inserted > 0, nil
	})
	return inserted, err
}

func (w *WorkspaceDB) HasTuningLedgerRun(ctx context.Context, source, runID string) (bool, error) {
	rows, ok, err := readPack[[]TuningLedgerRow](w, ctx, packTuningLedger)
	if err != nil || !ok {
		return false, err
	}
	for _, r := range rows {
		if r.Source == source && r.RunID == runID {
			return true, nil
		}
	}
	return false, nil
}

func (w *WorkspaceDB) ListTuningLedgerRows(ctx context.Context, budget Budget) ([]TuningLedgerRow, error) {
	rows, ok, err := readPack[[]TuningLedgerRow](w, ctx, packTuningLedger)
	if err != nil || !ok {
		return nil, err
	}
	return budgetSlice(rows, budget, func(r TuningLedgerRow) int64 { return int64(len(r.EntryJSON) + 128) })
}

func upsertMatrixTrialInSlice(trials []MatrixTrialRow, tr MatrixTrialRow) []MatrixTrialRow {
	tr.Attempt, tr.PayloadJSON = posOr(tr.Attempt, 1), defStr(tr.PayloadJSON, "{}")
	for i := range trials {
		if trials[i].TrialID == tr.TrialID && trials[i].Attempt == tr.Attempt {
			trials[i] = tr
			return trials
		}
	}
	trials = append(trials, tr)
	sort.Slice(trials, func(i, j int) bool {
		if trials[i].TrialID != trials[j].TrialID {
			return trials[i].TrialID < trials[j].TrialID
		}
		return trials[i].Attempt < trials[j].Attempt
	})
	return trials
}

func (w *WorkspaceDB) UpsertMatrixRun(ctx context.Context, row MatrixRunRow) error {
	return w.UpsertMatrixRunWithTrials(ctx, row, nil)
}

func (w *WorkspaceDB) UpsertMatrixTrial(ctx context.Context, row MatrixTrialRow) error {
	row.UpdatedAt = defStr(row.UpdatedAt, nowUTC())
	return mutatePack(w, ctx, packMatrixRuns, func(_ *sql.Tx, rows []packedMatrixRun) ([]packedMatrixRun, bool, error) {
		for i := range rows {
			if rows[i].Run.MatrixID == row.MatrixID {
				rows[i].Run.UpdatedAt = row.UpdatedAt
				rows[i].Trials = upsertMatrixTrialInSlice(rows[i].Trials, row)
				return rows, true, nil
			}
		}
		return nil, false, fmt.Errorf("store: matrix_run %q not found", row.MatrixID)
	})
}

func (w *WorkspaceDB) UpsertMatrixRunWithTrials(ctx context.Context, run MatrixRunRow, trials []MatrixTrialRow) error {
	now := nowUTC()
	run.CreatedAt, run.UpdatedAt, run.PayloadJSON = defStr(run.CreatedAt, now), defStr(run.UpdatedAt, now), defStr(run.PayloadJSON, "{}")
	return mutatePack(w, ctx, packMatrixRuns, func(_ *sql.Tx, rows []packedMatrixRun) ([]packedMatrixRun, bool, error) {
		idx := -1
		for i, cur := range rows {
			if cur.Run.OutputDir == run.OutputDir && cur.Run.MatrixID != run.MatrixID {
				return nil, false, fmt.Errorf("store: matrix_runs output_dir conflict %q", run.OutputDir)
			}
			if cur.Run.MatrixID == run.MatrixID {
				idx = i
			}
		}
		if idx >= 0 {
			run.CreatedAt, rows[idx].Run = rows[idx].Run.CreatedAt, run
		} else {
			rows, idx = append(rows, packedMatrixRun{Run: run}), len(rows)
		}
		for _, tr := range trials {
			tr.MatrixID, tr.UpdatedAt = defStr(tr.MatrixID, run.MatrixID), defStr(tr.UpdatedAt, run.UpdatedAt)
			rows[idx].Trials = upsertMatrixTrialInSlice(rows[idx].Trials, tr)
		}
		return rows, true, nil
	})
}

func (w *WorkspaceDB) findMatrixRun(ctx context.Context, match func(MatrixRunRow) bool) (packedMatrixRun, bool, error) {
	rows, ok, err := readPack[[]packedMatrixRun](w, ctx, packMatrixRuns)
	if err != nil || !ok {
		return packedMatrixRun{}, false, err
	}
	for _, r := range rows {
		if match(r.Run) {
			return r, true, nil
		}
	}
	return packedMatrixRun{}, false, nil
}

func (w *WorkspaceDB) GetMatrixRun(ctx context.Context, matrixID string) (MatrixRunRow, bool, error) {
	r, ok, err := w.findMatrixRun(ctx, func(m MatrixRunRow) bool { return m.MatrixID == matrixID })
	return r.Run, ok, err
}

func (w *WorkspaceDB) GetMatrixRunByOutputDir(ctx context.Context, outputDir string) (MatrixRunRow, bool, error) {
	r, ok, err := w.findMatrixRun(ctx, func(m MatrixRunRow) bool { return m.OutputDir == outputDir })
	return r.Run, ok, err
}

func (w *WorkspaceDB) ListMatrixTrials(ctx context.Context, matrixID string) ([]MatrixTrialRow, error) {
	r, ok, err := w.findMatrixRun(ctx, func(m MatrixRunRow) bool { return m.MatrixID == matrixID })
	if err != nil || !ok {
		return nil, err
	}
	return r.Trials, nil
}

func (w *WorkspaceDB) UpsertAgentBenchTask(ctx context.Context, rec AgentBenchTaskRow) error {
	rec.UpdatedAt = defStr(rec.UpdatedAt, nowUTC())
	return mutatePack(w, ctx, packAgentBenchTasks, func(_ *sql.Tx, rows []AgentBenchTaskRow) ([]AgentBenchTaskRow, bool, error) {
		for i := range rows {
			if rows[i].TaskID == rec.TaskID {
				rec.ResultJSON = defStr(rec.ResultJSON, rows[i].ResultJSON)
				rows[i] = rec
				return rows, true, nil
			}
		}
		return append(rows, rec), true, nil
	})
}

func (w *WorkspaceDB) SaveAgentBenchResult(ctx context.Context, taskID, resultJSON string) error {
	now := nowUTC()
	return mutatePack(w, ctx, packAgentBenchTasks, func(_ *sql.Tx, rows []AgentBenchTaskRow) ([]AgentBenchTaskRow, bool, error) {
		for i := range rows {
			if rows[i].TaskID == taskID {
				rows[i].ResultJSON, rows[i].UpdatedAt = resultJSON, now
				return rows, true, nil
			}
		}
		return append(rows, AgentBenchTaskRow{TaskID: taskID, State: "done", Stage: "done", CreatedAt: now, UpdatedAt: now, ResultJSON: resultJSON}), true, nil
	})
}

func (w *WorkspaceDB) GetAgentBenchResult(ctx context.Context, taskID string) (string, bool, error) {
	rows, ok, err := readPack[[]AgentBenchTaskRow](w, ctx, packAgentBenchTasks)
	if err != nil || !ok {
		return "", false, err
	}
	for _, r := range rows {
		if r.TaskID == taskID && r.ResultJSON != "" {
			return r.ResultJSON, true, nil
		}
	}
	return "", false, nil
}

func (w *WorkspaceDB) ListAgentBenchTasks(ctx context.Context, budget Budget) ([]AgentBenchTaskRow, error) {
	rows, ok, err := readPack[[]AgentBenchTaskRow](w, ctx, packAgentBenchTasks)
	if err != nil || !ok {
		return nil, err
	}
	filtered := make([]AgentBenchTaskRow, 0, len(rows))
	for _, r := range rows {
		if r.TaskJSON != "" {
			r.ResultJSON = ""
			filtered = append(filtered, r)
		}
	}
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].CreatedAt != filtered[j].CreatedAt {
			return filtered[i].CreatedAt > filtered[j].CreatedAt
		}
		return filtered[i].TaskID < filtered[j].TaskID
	})
	return budgetSlice(filtered, budget, func(r AgentBenchTaskRow) int64 { return int64(len(r.TaskJSON) + 128) })
}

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

func (w *WorkspaceDB) casServiceOwner(ctx context.Context, serviceID string, match func(string) bool, missingOK bool, apply func(*sql.Tx) error) (bool, error) {
	if err := w.checkOpen(); err != nil {
		return false, err
	}
	ok := false
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var cur string
		if err := tx.QueryRowContext(ctx, `SELECT owner_json FROM service_owners WHERE service_id = ?;`, serviceID).Scan(&cur); err == sql.ErrNoRows {
			ok = missingOK
			return nil
		} else if err != nil {
			return err
		}
		if match != nil && !match(cur) {
			return nil
		}
		if err := apply(tx); err != nil {
			return err
		}
		ok = true
		return nil
	})
	return ok, err
}

func (w *WorkspaceDB) CompareAndReplaceServiceOwner(ctx context.Context, serviceID string, match func(string) bool, next ServiceOwnerRow) (bool, error) {
	return w.casServiceOwner(ctx, serviceID, match, false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE service_owners SET is_primary = ?, owner_json = ?, updated_at = ? WHERE service_id = ?;`,
			boolToInt(next.IsPrimary), next.OwnerJSON, defStr(next.UpdatedAt, nowUTC()), serviceID)
		return err
	})
}

func (w *WorkspaceDB) CompareAndDeleteServiceOwner(ctx context.Context, serviceID string, match func(string) bool) (bool, error) {
	return w.casServiceOwner(ctx, serviceID, match, true, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM service_owners WHERE service_id = ?;`, serviceID)
		return err
	})
}
