package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

type svgCaseOutput struct {
	CaseID       string `json:"case_id"`
	ResponseText string `json:"response_text"`
}

func tableColumnSet(ctx context.Context, tx *sql.Tx, table string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(`+table+`);`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	have := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		have[name] = true
	}
	return have, rows.Err()
}

func colExpr(cols map[string]bool, name, def string) string {
	if cols[name] {
		return name
	}
	return def
}

func queryLegacyTable[T any](ctx context.Context, tx *sql.Tx, table, query string, scanFn func(*sql.Rows) (T, error)) ([]T, error) {
	cols, err := tableColumnSet(ctx, tx, table)
	if err != nil || len(cols) == 0 {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		item, err := scanFn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func migrateLegacyWorkspaceToV6Tx(ctx context.Context, tx *sql.Tx) error {
	metaRows, err := queryLegacyTable(ctx, tx, "meta_kv", `SELECT key, value, updated_at FROM meta_kv;`, func(r *sql.Rows) ([3]string, error) {
		var kv [3]string
		return kv, r.Scan(&kv[0], &kv[1], &kv[2])
	})
	if err != nil {
		return err
	}
	ownerRows, err := queryLegacyTable(ctx, tx, "service_owners", `SELECT service_id, is_primary, owner_json, updated_at FROM service_owners;`, func(r *sql.Rows) (ServiceOwnerRow, error) {
		var o ServiceOwnerRow
		return o, r.Scan(&o.ServiceID, &o.IsPrimary, &o.OwnerJSON, &o.UpdatedAt)
	})
	if err != nil {
		return err
	}
	bundleInfo, err := readLegacyBundleInfo(ctx, tx)
	if err != nil {
		return err
	}
	svgByRun, err := readLegacyRunSVGs(ctx, tx)
	if err != nil {
		return err
	}
	runs, err := readLegacyRuns(ctx, tx, bundleInfo, svgByRun)
	if err != nil {
		return err
	}
	models, err := queryLegacyTable(ctx, tx, "models", `SELECT model_path, size_bytes, mtime_ns, cache_version, format, display_name, architecture, context_length, file_type, tensor_count, has_tensor_count, metadata_json, updated_at FROM models;`, func(rows *sql.Rows) (ModelMetaRow, error) {
		var r ModelMetaRow
		var tc sql.NullInt64
		err := rows.Scan(&r.ModelPath, &r.SizeBytes, &r.MTimeNS, &r.CacheVersion, &r.Format,
			&r.DisplayName, &r.Architecture, &r.ContextLength, &r.FileType, &tc, &r.HasTensorCount, &r.MetadataJSON, &r.UpdatedAt)
		if tc.Valid {
			r.TensorCount = tc.Int64
		}
		return r, err
	})
	if err != nil {
		return err
	}
	engines, err := readLegacyEngines(ctx, tx)
	if err != nil {
		return err
	}
	batches, err := queryLegacyTable(ctx, tx, "batches", `SELECT batch_id, batch_path, kind, plan_sha256, model_name, engine_name, status, created_at, finished_at, metadata_json FROM batches;`, func(rows *sql.Rows) (BatchRecord, error) {
		var b BatchRecord
		return b, rows.Scan(&b.BatchID, &b.BatchPath, &b.Kind, &b.PlanSHA256, &b.ModelName, &b.EngineName, &b.Status, &b.CreatedAt, &b.FinishedAt, &b.MetadataJSON)
	})
	if err != nil {
		return err
	}
	excl, err := queryLegacyTable(ctx, tx, "exclusivity_records", `SELECT kind, target_id, status, details_json, updated_at FROM exclusivity_records;`, func(rows *sql.Rows) (ExclusivityRecord, error) {
		var r ExclusivityRecord
		return r, rows.Scan(&r.Kind, &r.TargetID, &r.Status, &r.DetailsJSON, &r.UpdatedAt)
	})
	if err != nil {
		return err
	}
	matrixRuns, err := readLegacyMatrixRuns(ctx, tx)
	if err != nil {
		return err
	}
	sweeps, err := readLegacySweeps(ctx, tx)
	if err != nil {
		return err
	}
	ledger, err := queryLegacyTable(ctx, tx, "tuning_ledger", `SELECT source, run_id, variant, recorded_at, engine, family, model, verdict, entry_json FROM tuning_ledger ORDER BY rowid ASC;`, func(rows *sql.Rows) (TuningLedgerRow, error) {
		var r TuningLedgerRow
		return r, rows.Scan(&r.Source, &r.RunID, &r.Variant, &r.RecordedAt, &r.Engine, &r.Family, &r.Model, &r.Verdict, &r.EntryJSON)
	})
	if err != nil {
		return err
	}
	agentTasks, err := queryLegacyTable(ctx, tx, "agent_bench_tasks", `SELECT task_id, state, stage, agent_id, scenario_id, context_tier, run_path, created_at, updated_at, task_json, result_json FROM agent_bench_tasks;`, func(rows *sql.Rows) (AgentBenchTaskRow, error) {
		var r AgentBenchTaskRow
		return r, rows.Scan(&r.TaskID, &r.State, &r.Stage, &r.AgentID, &r.ScenarioID, &r.ContextTier, &r.RunPath, &r.CreatedAt, &r.UpdatedAt, &r.TaskJSON, &r.ResultJSON)
	})
	if err != nil {
		return err
	}

	for _, tbl := range []string{
		"report_runs", "reports", "run_telemetry", "run_cases", "bundles",
		"engine_files", "engines", "models", "batches", "exclusivity_records",
		"matrix_trials", "matrix_runs", "sweep_items", "sweeps", "tuning_ledger",
		"agent_bench_tasks", "diagnostics", "context_speed_tasks",
		"runs", "service_owners", "meta_kv", "packs", "shared_blobs",
	} {
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+tbl+`;`); err != nil {
			return fmt.Errorf("store: drop legacy %s: %w", tbl, err)
		}
	}
	if _, err := tx.ExecContext(ctx, workspaceBaselineDDL); err != nil {
		return fmt.Errorf("store: create v6 schema: %w", err)
	}
	for _, kv := range metaRows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta_kv (key, value, updated_at) VALUES (?, ?, ?);`, kv[0], kv[1], kv[2]); err != nil {
			return err
		}
	}
	for _, o := range ownerRows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_owners (service_id, is_primary, owner_json, updated_at) VALUES (?, ?, ?, ?);`, o.ServiceID, boolToInt(o.IsPrimary), o.OwnerJSON, o.UpdatedAt); err != nil {
			return err
		}
	}
	for _, r := range runs {
		if err := insertRunV6Tx(ctx, tx, r); err != nil {
			return fmt.Errorf("store: migrate run %s: %w", r.RunID, err)
		}
	}
	packsToSave := []struct {
		name string
		n    int
		val  any
	}{
		{packModels, len(models), buildModelsPack(models)},
		{packEngines, len(engines), engines},
		{packBatches, len(batches), batches},
		{packExclusivity, len(excl), excl},
		{packMatrixRuns, len(matrixRuns), matrixRuns},
		{packSweeps, len(sweeps), sweeps},
		{packTuningLedger, len(ledger), ledger},
		{packAgentBenchTasks, len(agentTasks), agentTasks},
	}
	for _, p := range packsToSave {
		if p.n > 0 {
			if err := savePackTx(ctx, tx, p.name, p.val); err != nil {
				return err
			}
		}
	}
	return nil
}

func readLegacyBundleInfo(ctx context.Context, tx *sql.Tx) (map[string][2]string, error) {
	cols, err := tableColumnSet(ctx, tx, "bundles")
	if err != nil || len(cols) == 0 {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT bundle_sha256, bundle_id, `+colExpr(cols, "version", "''")+` FROM bundles;`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][2]string{}
	for rows.Next() {
		var sha, id, ver string
		if err := rows.Scan(&sha, &id, &ver); err != nil {
			return nil, err
		}
		out[sha] = [2]string{id, ver}
	}
	return out, rows.Err()
}

func readLegacyRunSVGs(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	cols, err := tableColumnSet(ctx, tx, "run_cases")
	if err != nil || len(cols) == 0 || !cols["response_text"] {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT run_id, case_id, response_text FROM run_cases WHERE category = 'svg' AND response_text <> '' ORDER BY run_id ASC, ord ASC;`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	grouped := map[string][]svgCaseOutput{}
	for rows.Next() {
		var runID, caseID, resp string
		if err := rows.Scan(&runID, &caseID, &resp); err != nil {
			return nil, err
		}
		grouped[runID] = append(grouped[runID], svgCaseOutput{CaseID: caseID, ResponseText: resp})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(grouped))
	for runID, list := range grouped {
		if raw, err := marshalJSONNoEscape(list); err == nil {
			out[runID] = string(raw)
		}
	}
	return out, nil
}

func readLegacyRuns(ctx context.Context, tx *sql.Tx, bundleInfo map[string][2]string, svgByRun map[string]string) ([]RunRecord, error) {
	cols, err := tableColumnSet(ctx, tx, "runs")
	if err != nil || len(cols) == 0 {
		return nil, err
	}
	sel := []string{
		colExpr(cols, "run_id", "''"), colExpr(cols, "batch_id", "''"), colExpr(cols, "run_path", "''"),
		colExpr(cols, "run_digest", "''"), colExpr(cols, "bundle_id", "''"), colExpr(cols, "bundle_version", "''"),
		colExpr(cols, "bundle_sha256", "''"), colExpr(cols, "model_name", "''"), colExpr(cols, "model_path", "''"),
		colExpr(cols, "served_model", "''"), colExpr(cols, "engine_name", "''"), colExpr(cols, "engine_family", "''"),
		colExpr(cols, "backend", "''"), colExpr(cols, "context_size", "0"), colExpr(cols, "reasoning_mode", "''"),
		colExpr(cols, "kind", "'run'"), colExpr(cols, "relation", "''"), colExpr(cols, "parent_run_id", "''"),
		colExpr(cols, "trial_id", "''"), colExpr(cols, "plan_sha256", "''"), colExpr(cols, "execution_mode", "''"),
		colExpr(cols, "diagnostic", "0"), colExpr(cols, "scorer_version", "''"), colExpr(cols, "status", "''"),
		colExpr(cols, "completeness", "''"), colExpr(cols, "stop_reason", "''"), colExpr(cols, "sealed", "0"),
		colExpr(cols, "telemetry_indexed", "0"), colExpr(cols, "resumable_by_events", "0"), colExpr(cols, "is_agent_bench", "0"),
		colExpr(cols, "agent_id", "''"), colExpr(cols, "agent_metrics_json", "'{}'"),
		colExpr(cols, "passed_cases", "0"), colExpr(cols, "valid_cases", "0"), colExpr(cols, "total_cases", "0"),
		colExpr(cols, "pass_rate", "NULL"), colExpr(cols, "decode_tps", "NULL"), colExpr(cols, "output_tps", "NULL"),
		colExpr(cols, "prefill_tps", "NULL"), colExpr(cols, "latency_p50_ms", "NULL"), colExpr(cols, "latency_p95_ms", "NULL"),
		colExpr(cols, "peak_memory_bytes", "NULL"), colExpr(cols, "peak_gpu_memory_bytes", "NULL"),
		colExpr(cols, "started_at", "''"), colExpr(cols, "finished_at", "''"),
		colExpr(cols, "env_snapshot_json", "'{}'"), colExpr(cols, "config_snapshot_json", "'{}'"),
		colExpr(cols, "category_scores_json", "'{}'"), colExpr(cols, "plan_trials_json", "'[]'"),
		colExpr(cols, "summary_json", "'{}'"), colExpr(cols, "source_mtime_ns", "0"), colExpr(cols, "updated_at", "''"),
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+strings.Join(sel, ", ")+` FROM runs;`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RunRecord
	for rows.Next() {
		var r RunRecord
		if err := rows.Scan(
			&r.RunID, &r.BatchID, &r.RunPath, &r.RunDigest, &r.BundleID, &r.BundleVersion, &r.BundleSHA256,
			&r.ModelName, &r.ModelPath, &r.ServedModel, &r.EngineName, &r.EngineFamily, &r.Backend,
			&r.ContextSize, &r.ReasoningMode, &r.Kind, &r.Relation, &r.ParentRunID, &r.TrialID, &r.PlanSHA256,
			&r.ExecutionMode, &r.Diagnostic, &r.ScorerVersion, &r.Status, &r.Completeness, &r.StopReason,
			&r.Sealed, &r.TelemetryIndexed, &r.ResumableByEvents, &r.IsAgentBench, &r.AgentID, &r.AgentMetricsJSON,
			&r.PassedCases, &r.ValidCases, &r.TotalCases, &r.PassRate, &r.DecodeTPS, &r.OutputTPS, &r.PrefillTPS,
			&r.LatencyP50MS, &r.LatencyP95MS, &r.PeakMemoryBytes, &r.PeakGPUMemoryBytes,
			&r.StartedAt, &r.FinishedAt, &r.EnvSnapshotJSON, &r.ConfigSnapshotJSON,
			&r.CategoryScoresJSON, &r.PlanTrialsJSON, &r.SummaryJSON, &r.SourceMTimeNS, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if b, ok := bundleInfo[r.BundleSHA256]; ok {
			r.BundleID, r.BundleVersion = defStr(r.BundleID, b[0]), defStr(r.BundleVersion, b[1])
		}
		if !r.IsAgentBench {
			r.SummaryJSON = "{}"
		}
		if svgJSON, ok := svgByRun[r.RunID]; ok {
			r.SVGOutputsJSON = svgJSON
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func readLegacyEngines(ctx context.Context, tx *sql.Tx) ([]packedEngine, error) {
	files, err := queryLegacyTable(ctx, tx, "engine_files", `SELECT file_path, dir_path, rel_path, size_bytes, mtime_ns, sha256, executable, updated_at FROM engine_files;`, func(rows *sql.Rows) (EngineFileRow, error) {
		var f EngineFileRow
		return f, rows.Scan(&f.FilePath, &f.DirPath, &f.RelPath, &f.SizeBytes, &f.MTimeNS, &f.SHA256, &f.Executable, &f.UpdatedAt)
	})
	if err != nil {
		return nil, err
	}
	filesByDir := map[string][]EngineFileRow{}
	for _, f := range files {
		filesByDir[f.DirPath] = append(filesByDir[f.DirPath], f)
	}
	return queryLegacyTable(ctx, tx, "engines", `SELECT dir_path, stat_sig, family, version, release_id, build_id, install_mode, source_url, installed_at, managed, metadata_json, updated_at FROM engines;`, func(rows *sql.Rows) (packedEngine, error) {
		var r EngineMetaRow
		err := rows.Scan(&r.DirPath, &r.StatSig, &r.Family, &r.Version, &r.ReleaseID, &r.BuildID,
			&r.InstallMode, &r.SourceURL, &r.InstalledAt, &r.Managed, &r.MetadataJSON, &r.UpdatedAt)
		return packedEngine{EngineMetaRow: r, Files: filesByDir[r.DirPath]}, err
	})
}

func readLegacyMatrixRuns(ctx context.Context, tx *sql.Tx) ([]packedMatrixRun, error) {
	trials, err := queryLegacyTable(ctx, tx, "matrix_trials", `SELECT matrix_id, trial_id, attempt, status, run_id, updated_at, payload_json FROM matrix_trials ORDER BY trial_id ASC, attempt ASC;`, func(rows *sql.Rows) (MatrixTrialRow, error) {
		var tr MatrixTrialRow
		return tr, rows.Scan(&tr.MatrixID, &tr.TrialID, &tr.Attempt, &tr.Status, &tr.RunID, &tr.UpdatedAt, &tr.PayloadJSON)
	})
	if err != nil {
		return nil, err
	}
	byMx := map[string][]MatrixTrialRow{}
	for _, tr := range trials {
		byMx[tr.MatrixID] = append(byMx[tr.MatrixID], tr)
	}
	return queryLegacyTable(ctx, tx, "matrix_runs", `SELECT matrix_id, output_dir, status, plan_sha256, created_at, updated_at, payload_json FROM matrix_runs;`, func(rows *sql.Rows) (packedMatrixRun, error) {
		var r MatrixRunRow
		err := rows.Scan(&r.MatrixID, &r.OutputDir, &r.Status, &r.PlanSHA256, &r.CreatedAt, &r.UpdatedAt, &r.PayloadJSON)
		return packedMatrixRun{Run: r, Trials: byMx[r.MatrixID]}, err
	})
}

func readLegacySweeps(ctx context.Context, tx *sql.Tx) ([]SweepWithItems, error) {
	items, err := queryLegacyTable(ctx, tx, "sweep_items", `SELECT sweep_id, item_index, round, status, run_id, item_json, updated_at FROM sweep_items ORDER BY sweep_id ASC, item_index ASC;`, func(rows *sql.Rows) (SweepItemRow, error) {
		var it SweepItemRow
		return it, rows.Scan(&it.SweepID, &it.ItemIndex, &it.Round, &it.Status, &it.RunID, &it.ItemJSON, &it.UpdatedAt)
	})
	if err != nil {
		return nil, err
	}
	itemsBy := map[string][]SweepItemRow{}
	for _, it := range items {
		itemsBy[it.SweepID] = append(itemsBy[it.SweepID], it)
	}
	return queryLegacyTable(ctx, tx, "sweeps", `SELECT sweep_id, schema_version, node_id, state, mode, family, bundle, created_at, updated_at, header_json FROM sweeps ORDER BY created_at DESC, sweep_id ASC;`, func(rows *sql.Rows) (SweepWithItems, error) {
		var h SweepRow
		err := rows.Scan(&h.SweepID, &h.SchemaVersion, &h.NodeID, &h.State, &h.Mode, &h.Family, &h.Bundle, &h.CreatedAt, &h.UpdatedAt, &h.HeaderJSON)
		list := itemsBy[h.SweepID]
		sort.Slice(list, func(i, j int) bool { return list[i].ItemIndex < list[j].ItemIndex })
		return SweepWithItems{Header: h, Items: list}, err
	})
}
