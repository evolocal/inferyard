package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

type ModelMetaRow struct {
	ModelPath                         string
	SizeBytes, MTimeNS                int64
	CacheVersion                      int
	Format, DisplayName, Architecture string
	ContextLength, FileType           *int64
	TensorCount                       int64
	HasTensorCount                    bool
	MetadataJSON, UpdatedAt           string
}

type EngineMetaRow struct {
	DirPath, StatSig, Family, Version, ReleaseID, BuildID string
	InstallMode, SourceURL, InstalledAt                   string
	Managed                                               bool
	MetadataJSON, UpdatedAt                               string
}

type EngineFileRow struct {
	FilePath, DirPath, RelPath string
	SizeBytes, MTimeNS         int64
	SHA256                     string
	Executable                 bool
	UpdatedAt                  string
}

type BundleRecord struct {
	BundleSHA256, BundleID, Version string
	CaseCount                       int
	PayloadJSON                     []byte
	UpdatedAt                       string
}

type ReportRecord struct {
	ReportID, ReportPath                    string
	SchemaVersion                           int
	ModifiedAt                              string
	RunCount                                int
	SummaryJSON                             string
	PayloadJSON                             []byte
	PayloadBytes, SourceMTimeNS, SourceSize int64
	UpdatedAt                               string
	RunIDs, RunPaths                        []string
}

type ReportSummaryRow struct {
	ReportID, ReportPath                    string
	SchemaVersion                           int
	ModifiedAt                              string
	RunCount                                int
	SummaryJSON                             string
	PayloadBytes, SourceMTimeNS, SourceSize int64
	UpdatedAt                               string
	RunIDs, RunPaths                        []string
}

type BatchRecord struct {
	BatchID, BatchPath, Kind, PlanSHA256, ModelName, EngineName string
	Status, CreatedAt, FinishedAt, MetadataJSON                 string
}

var (
	modelCols  = []string{"model_path", "size_bytes", "mtime_ns", "cache_version", "format", "display_name", "architecture", "context_length", "file_type", "tensor_count", "has_tensor_count", "metadata_json", "updated_at"}
	engineCols = []string{"dir_path", "stat_sig", "family", "version", "release_id", "build_id", "install_mode", "source_url", "installed_at", "managed", "metadata_json", "updated_at"}
	reportCols = []string{"report_id", "report_path", "schema_version", "modified_at", "run_count", "summary_json", "payload_gz", "payload_bytes", "source_mtime_ns", "source_size", "updated_at"}
	batchCols  = []string{"batch_id", "batch_path", "kind", "plan_sha256", "model_name", "engine_name", "status", "created_at", "finished_at", "metadata_json"}

	upsertModelSQL  = buildUpsertSQL("models", modelCols, []string{"model_path"}, nil, "")
	upsertEngineSQL = buildUpsertSQL("engines", engineCols, []string{"dir_path"}, nil, "")
	upsertReportSQL = buildUpsertSQL("reports", reportCols, []string{"report_id"}, nil, "")
	upsertBatchSQL  = buildUpsertSQL("batches", batchCols, []string{"batch_id"}, map[string]string{
		"created_at": "CASE WHEN excluded.created_at <> '' THEN excluded.created_at ELSE batches.created_at END",
	}, "")
)

func (w *WorkspaceDB) countTable(ctx context.Context, table string) (int, error) {
	if err := w.checkOpen(); err != nil {
		return 0, err
	}
	var n int
	return n, w.db.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+`;`).Scan(&n)
}

func (w *WorkspaceDB) GetModelMeta(ctx context.Context, modelPath string, sizeBytes, mtimeNS int64, cacheVersion int) (ModelMetaRow, bool, error) {
	if err := w.checkOpen(); err != nil {
		return ModelMetaRow{}, false, err
	}
	return queryOne(ctx, w.db.Reader, `SELECT `+strings.Join(modelCols, ", ")+` FROM models WHERE model_path = ? AND size_bytes = ? AND mtime_ns = ? AND cache_version = ?;`,
		func(row *sql.Row) (ModelMetaRow, error) {
			var r ModelMetaRow
			var tc sql.NullInt64
			err := row.Scan(&r.ModelPath, &r.SizeBytes, &r.MTimeNS, &r.CacheVersion, &r.Format,
				&r.DisplayName, &r.Architecture, &r.ContextLength, &r.FileType, &tc, &r.HasTensorCount, &r.MetadataJSON, &r.UpdatedAt)
			if tc.Valid {
				r.TensorCount = tc.Int64
			}
			return r, err
		}, modelPath, sizeBytes, mtimeNS, cacheVersion)
}

func (w *WorkspaceDB) UpsertModelMeta(ctx context.Context, r ModelMetaRow) error {
	var tc any
	if r.HasTensorCount {
		tc = r.TensorCount
	}
	return w.execWrite(ctx, upsertModelSQL,
		r.ModelPath, r.SizeBytes, r.MTimeNS, r.CacheVersion, defStr(r.Format, "gguf"),
		r.DisplayName, r.Architecture, r.ContextLength, r.FileType, tc, boolToInt(r.HasTensorCount), r.MetadataJSON, defStr(r.UpdatedAt, nowUTC()))
}

func (w *WorkspaceDB) CountModels(ctx context.Context) (int, error) {
	return w.countTable(ctx, "models")
}

func (w *WorkspaceDB) GetEngineMeta(ctx context.Context, dirPath, statSig string) (EngineMetaRow, bool, error) {
	if err := w.checkOpen(); err != nil {
		return EngineMetaRow{}, false, err
	}
	return queryOne(ctx, w.db.Reader, `SELECT `+strings.Join(engineCols, ", ")+` FROM engines WHERE dir_path = ? AND stat_sig = ?;`,
		func(row *sql.Row) (EngineMetaRow, error) {
			var r EngineMetaRow
			return r, row.Scan(&r.DirPath, &r.StatSig, &r.Family, &r.Version, &r.ReleaseID, &r.BuildID,
				&r.InstallMode, &r.SourceURL, &r.InstalledAt, &r.Managed, &r.MetadataJSON, &r.UpdatedAt)
		}, dirPath, statSig)
}

func (w *WorkspaceDB) UpsertEngineMeta(ctx context.Context, r EngineMetaRow, files ...EngineFileRow) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	ts := defStr(r.UpdatedAt, nowUTC())
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, upsertEngineSQL,
			r.DirPath, r.StatSig, r.Family, r.Version, r.ReleaseID, r.BuildID,
			r.InstallMode, r.SourceURL, r.InstalledAt, boolToInt(r.Managed), defStr(r.MetadataJSON, "{}"), ts); err != nil {
			return err
		}
		if len(files) == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM engine_files WHERE dir_path = ?;`, r.DirPath); err != nil {
			return err
		}
		for _, f := range files {
			if _, err := tx.ExecContext(ctx, `INSERT INTO engine_files (file_path, dir_path, rel_path, size_bytes, mtime_ns, sha256, executable, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?);`,
				f.FilePath, r.DirPath, f.RelPath, f.SizeBytes, f.MTimeNS, f.SHA256, boolToInt(f.Executable), defStr(f.UpdatedAt, ts)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *WorkspaceDB) CountEngines(ctx context.Context) (int, error) {
	return w.countTable(ctx, "engines")
}

// --- Bundles ---

func (w *WorkspaceDB) UpsertBundle(ctx context.Context, rec BundleRecord) (string, error) {
	if err := w.checkOpen(); err != nil {
		return "", err
	}
	if len(rec.PayloadJSON) == 0 {
		return "", errors.New("store: bundle payload is required")
	}
	sum := sha256.Sum256(rec.PayloadJSON)
	computed := hex.EncodeToString(sum[:])
	sha := defStr(rec.BundleSHA256, computed)
	if !IsValidHexSHA256(sha) {
		return "", fmt.Errorf("store: invalid bundle sha256 %q", rec.BundleSHA256)
	}
	if sha != computed {
		return "", fmt.Errorf("store: bundle sha256 mismatch: got %s, payload hashes to %s", sha, computed)
	}
	gz, err := gzipBytes(rec.PayloadJSON)
	if err != nil {
		return "", fmt.Errorf("store: compress bundle %s: %w", rec.BundleID, err)
	}
	err = w.execWrite(ctx, `
		INSERT INTO bundles (bundle_sha256, bundle_id, version, case_count, payload_json, payload_gz, updated_at)
		VALUES (?, ?, ?, ?, '', ?, ?)
		ON CONFLICT(bundle_sha256) DO UPDATE SET
			bundle_id = CASE WHEN bundles.bundle_id = '' THEN excluded.bundle_id ELSE bundles.bundle_id END,
			version = CASE WHEN bundles.version = '' THEN excluded.version ELSE bundles.version END,
			case_count = CASE WHEN bundles.case_count = 0 THEN excluded.case_count ELSE bundles.case_count END,
			payload_gz = CASE WHEN bundles.payload_gz IS NULL OR length(bundles.payload_gz) = 0 THEN excluded.payload_gz ELSE bundles.payload_gz END,
			payload_json = CASE WHEN excluded.payload_gz IS NOT NULL AND length(excluded.payload_gz) > 0 THEN '' ELSE bundles.payload_json END,
			updated_at = excluded.updated_at
		WHERE (bundles.bundle_id = '' AND excluded.bundle_id <> '')
		   OR (bundles.version = '' AND excluded.version <> '')
		   OR (bundles.case_count = 0 AND excluded.case_count <> 0)
		   OR ((bundles.payload_gz IS NULL OR length(bundles.payload_gz) = 0) AND excluded.payload_gz IS NOT NULL AND length(excluded.payload_gz) > 0);
	`, sha, rec.BundleID, rec.Version, rec.CaseCount, gz, defStr(rec.UpdatedAt, nowUTC()))
	return sha, err
}

func scanBundleRow(row *sql.Row) (BundleRecord, error) {
	var rec BundleRecord
	var payloadText string
	var payloadGZ []byte
	if err := row.Scan(&rec.BundleSHA256, &rec.BundleID, &rec.Version, &rec.CaseCount, &payloadText, &payloadGZ, &rec.UpdatedAt); err != nil {
		return BundleRecord{}, err
	}
	if len(payloadGZ) > 0 {
		raw, err := gunzipBytes(payloadGZ)
		if err != nil {
			return BundleRecord{}, fmt.Errorf("store: decompress bundle %s: %w", rec.BundleSHA256, err)
		}
		rec.PayloadJSON = raw
	} else if payloadText != "" {
		rec.PayloadJSON = []byte(payloadText)
	}
	return rec, nil
}

const bundleSel = `SELECT bundle_sha256, bundle_id, version, case_count, payload_json, payload_gz, updated_at FROM bundles `

func (w *WorkspaceDB) GetBundle(ctx context.Context, bundleSHA256 string) (BundleRecord, bool, error) {
	if err := w.checkOpen(); err != nil || bundleSHA256 == "" {
		return BundleRecord{}, false, err
	}
	return queryOne(ctx, w.db.Reader, bundleSel+`WHERE bundle_sha256 = ?;`, scanBundleRow, bundleSHA256)
}

func (w *WorkspaceDB) GetBundleByID(ctx context.Context, bundleID, version string) (BundleRecord, bool, error) {
	if err := w.checkOpen(); err != nil || bundleID == "" {
		return BundleRecord{}, false, err
	}
	if version != "" {
		return queryOne(ctx, w.db.Reader, bundleSel+`WHERE bundle_id = ? AND version = ? ORDER BY updated_at DESC LIMIT 1;`, scanBundleRow, bundleID, version)
	}
	return queryOne(ctx, w.db.Reader, bundleSel+`WHERE bundle_id = ? ORDER BY updated_at DESC LIMIT 1;`, scanBundleRow, bundleID)
}

func (w *WorkspaceDB) CountBundles(ctx context.Context) (int, error) {
	return w.countTable(ctx, "bundles")
}

// --- Reports & Batches ---

func (w *WorkspaceDB) UpsertReport(ctx context.Context, r ReportRecord) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	if strings.TrimSpace(r.ReportID) == "" {
		return errors.New("store: report_id is required")
	}
	if r.RunCount == 0 && len(r.RunIDs) > 0 {
		r.RunCount = len(r.RunIDs)
	} else if r.RunCount != 0 && r.RunCount != len(r.RunIDs) {
		return fmt.Errorf("store: report %q run_count %d does not match len(run_ids) %d", r.ReportID, r.RunCount, len(r.RunIDs))
	}
	r.ReportPath, r.SchemaVersion = defStr(r.ReportPath, "db://reports/"+r.ReportID), posOr(r.SchemaVersion, 3)
	var payloadGZ []byte
	var payloadBytes int64
	if len(r.PayloadJSON) > 0 {
		var err error
		if payloadGZ, err = gzipBytes(r.PayloadJSON); err != nil {
			return fmt.Errorf("store: compress report %s: %w", r.ReportID, err)
		}
		payloadBytes = int64(len(r.PayloadJSON))
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM reports WHERE report_path = ? AND report_id <> ?;`, r.ReportPath, r.ReportID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, upsertReportSQL, r.ReportID, r.ReportPath, r.SchemaVersion, r.ModifiedAt, r.RunCount,
			defStr(r.SummaryJSON, "{}"), payloadGZ, payloadBytes, r.SourceMTimeNS, r.SourceSize, defStr(r.UpdatedAt, nowUTC())); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM report_runs WHERE report_id = ?;`, r.ReportID); err != nil {
			return err
		}
		for i, runID := range r.RunIDs {
			rp := ""
			if i < len(r.RunPaths) {
				rp = r.RunPaths[i]
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO report_runs (report_id, ord, run_id, run_path) VALUES (?, ?, ?, ?);`, r.ReportID, i, runID, rp); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *WorkspaceDB) GetReport(ctx context.Context, reportID string) (ReportRecord, bool, error) {
	var r ReportRecord
	var found bool
	err := w.withReadTx(ctx, func(tx *sql.Tx) error {
		var payloadGZ []byte
		err := tx.QueryRowContext(ctx, `SELECT `+strings.Join(reportCols, ", ")+` FROM reports WHERE report_id = ?;`, reportID).Scan(
			&r.ReportID, &r.ReportPath, &r.SchemaVersion, &r.ModifiedAt, &r.RunCount,
			&r.SummaryJSON, &payloadGZ, &r.PayloadBytes, &r.SourceMTimeNS, &r.SourceSize, &r.UpdatedAt)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		if len(payloadGZ) > 0 {
			if r.PayloadJSON, err = gunzipBytes(payloadGZ); err != nil {
				return fmt.Errorf("store: decompress report %s: %w", reportID, err)
			}
		}
		r.RunIDs, r.RunPaths, err = loadReportRuns(ctx, tx, r.ReportID)
		found = err == nil
		return err
	})
	return r, found, err
}

const reportSummarySel = `SELECT report_id, report_path, schema_version, modified_at, run_count, summary_json, payload_bytes, source_mtime_ns, source_size, updated_at FROM reports `

func (w *WorkspaceDB) GetReportSummary(ctx context.Context, reportID string) (ReportSummaryRow, bool, error) {
	var r ReportSummaryRow
	var found bool
	err := w.withReadTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, reportSummarySel+`WHERE report_id = ?;`, reportID).Scan(
			&r.ReportID, &r.ReportPath, &r.SchemaVersion, &r.ModifiedAt, &r.RunCount,
			&r.SummaryJSON, &r.PayloadBytes, &r.SourceMTimeNS, &r.SourceSize, &r.UpdatedAt)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		r.RunIDs, r.RunPaths, err = loadReportRuns(ctx, tx, r.ReportID)
		found = err == nil
		return err
	})
	return r, found, err
}

func (w *WorkspaceDB) ListReportSummaries(ctx context.Context, budget Budget) ([]ReportSummaryRow, error) {
	var out []ReportSummaryRow
	err := w.withReadTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = queryList(ctx, tx, budget, reportSummarySel+`ORDER BY modified_at DESC, report_id ASC;`, func(rows *sql.Rows) (ReportSummaryRow, int64, error) {
			var r ReportSummaryRow
			err := rows.Scan(&r.ReportID, &r.ReportPath, &r.SchemaVersion, &r.ModifiedAt, &r.RunCount,
				&r.SummaryJSON, &r.PayloadBytes, &r.SourceMTimeNS, &r.SourceSize, &r.UpdatedAt)
			return r, int64(len(r.ReportID) + len(r.ReportPath) + len(r.SummaryJSON) + 128), err
		})
		if err != nil || len(out) == 0 {
			return err
		}
		idxByID := make(map[string]int, len(out))
		for i, r := range out {
			idxByID[r.ReportID] = i
		}
		rrRows, err := tx.QueryContext(ctx, `SELECT report_id, run_id, run_path FROM report_runs ORDER BY report_id ASC, ord ASC;`)
		if err != nil {
			return err
		}
		defer func() { _ = rrRows.Close() }()
		for rrRows.Next() {
			var repID, runID, runPath string
			if err := rrRows.Scan(&repID, &runID, &runPath); err != nil {
				return err
			}
			if idx, ok := idxByID[repID]; ok {
				out[idx].RunIDs, out[idx].RunPaths = append(out[idx].RunIDs, runID), append(out[idx].RunPaths, runPath)
			}
		}
		return rrRows.Err()
	})
	return out, err
}

func loadReportRuns(ctx context.Context, q rowQuerier, reportID string) ([]string, []string, error) {
	rows, err := q.QueryContext(ctx, `SELECT run_id, run_path FROM report_runs WHERE report_id = ? ORDER BY ord ASC;`, reportID)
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
		ids, paths = append(ids, id), append(paths, path)
	}
	return ids, paths, rows.Err()
}

func (w *WorkspaceDB) DeleteReport(ctx context.Context, reportID string) error {
	return w.execWrite(ctx, `DELETE FROM reports WHERE report_id = ?;`, reportID)
}

func (w *WorkspaceDB) UpsertBatch(ctx context.Context, b BatchRecord) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	if strings.TrimSpace(b.BatchID) == "" {
		return errors.New("store: batch_id is required")
	}
	b.BatchPath = defStr(b.BatchPath, "db://batches/"+b.BatchID)
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM batches WHERE batch_path = ? AND batch_id <> ?;`, b.BatchPath, b.BatchID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, upsertBatchSQL,
			b.BatchID, b.BatchPath, defStr(b.Kind, "benchmark"), b.PlanSHA256, b.ModelName, b.EngineName,
			b.Status, defStr(b.CreatedAt, nowUTC()), b.FinishedAt, defStr(b.MetadataJSON, "{}"))
		return err
	})
}

func (w *WorkspaceDB) GetBatch(ctx context.Context, batchID string) (BatchRecord, bool, error) {
	if err := w.checkOpen(); err != nil {
		return BatchRecord{}, false, err
	}
	return queryOne(ctx, w.db.Reader, `SELECT `+strings.Join(batchCols, ", ")+` FROM batches WHERE batch_id = ?;`,
		func(row *sql.Row) (BatchRecord, error) {
			var b BatchRecord
			return b, row.Scan(&b.BatchID, &b.BatchPath, &b.Kind, &b.PlanSHA256, &b.ModelName, &b.EngineName, &b.Status, &b.CreatedAt, &b.FinishedAt, &b.MetadataJSON)
		}, batchID)
}
