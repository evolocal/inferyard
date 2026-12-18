package store

import (
	"context"
	"database/sql"
)

// ModelMetaRow represents a cached GGUF/model metadata entry in workspace.db `models`.
type ModelMetaRow struct {
	ModelPath      string
	SizeBytes      int64
	MTimeNS        int64
	CacheVersion   int
	Format         string
	DisplayName    string
	Architecture   string
	ContextLength  *int64
	FileType       *int64
	TensorCount    int64
	HasTensorCount bool
	MetadataJSON   string
	UpdatedAt      string
}

// GetModelMeta looks up a stat-validated model metadata entry by (model_path, size_bytes, mtime_ns, cache_version).
func (w *WorkspaceDB) GetModelMeta(ctx context.Context, modelPath string, sizeBytes, mtimeNS int64, cacheVersion int) (ModelMetaRow, bool, error) {
	if w == nil || w.db == nil {
		return ModelMetaRow{}, false, ErrClosed
	}
	var r ModelMetaRow
	var ctxLen, fileType, tensorCount sql.NullInt64
	var hasTC int
	err := w.db.Reader.QueryRowContext(ctx, `
		SELECT model_path, size_bytes, mtime_ns, cache_version, format,
		       display_name, architecture, context_length, file_type,
		       tensor_count, has_tensor_count, metadata_json, updated_at
		FROM models
		WHERE model_path = ? AND size_bytes = ? AND mtime_ns = ? AND cache_version = ?;
	`, modelPath, sizeBytes, mtimeNS, cacheVersion).Scan(
		&r.ModelPath, &r.SizeBytes, &r.MTimeNS, &r.CacheVersion, &r.Format,
		&r.DisplayName, &r.Architecture, &ctxLen, &fileType,
		&tensorCount, &hasTC, &r.MetadataJSON, &r.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return ModelMetaRow{}, false, nil
	}
	if err != nil {
		return ModelMetaRow{}, false, err
	}
	if ctxLen.Valid {
		v := ctxLen.Int64
		r.ContextLength = &v
	}
	if fileType.Valid {
		v := fileType.Int64
		r.FileType = &v
	}
	if tensorCount.Valid {
		r.TensorCount = tensorCount.Int64
	}
	r.HasTensorCount = hasTC != 0
	return r, true, nil
}

// UpsertModelMeta inserts or replaces one cached model metadata entry.
func (w *WorkspaceDB) UpsertModelMeta(ctx context.Context, r ModelMetaRow) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if r.Format == "" {
		r.Format = "gguf"
	}
	if r.UpdatedAt == "" {
		r.UpdatedAt = nowUTC()
	}
	var tc any
	if r.HasTensorCount {
		tc = r.TensorCount
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO models (
				model_path, size_bytes, mtime_ns, cache_version, format,
				display_name, architecture, context_length, file_type,
				tensor_count, has_tensor_count, metadata_json, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(model_path) DO UPDATE SET
				size_bytes = excluded.size_bytes,
				mtime_ns = excluded.mtime_ns,
				cache_version = excluded.cache_version,
				format = excluded.format,
				display_name = excluded.display_name,
				architecture = excluded.architecture,
				context_length = excluded.context_length,
				file_type = excluded.file_type,
				tensor_count = excluded.tensor_count,
				has_tensor_count = excluded.has_tensor_count,
				metadata_json = excluded.metadata_json,
				updated_at = excluded.updated_at;
		`, r.ModelPath, r.SizeBytes, r.MTimeNS, r.CacheVersion, r.Format,
			r.DisplayName, r.Architecture, r.ContextLength, r.FileType,
			tc, boolToInt(r.HasTensorCount), r.MetadataJSON, r.UpdatedAt)
		return err
	})
}

// CountModels returns the number of cached model rows in models.
func (w *WorkspaceDB) CountModels(ctx context.Context) (int, error) {
	if w == nil || w.db == nil {
		return 0, ErrClosed
	}
	var n int
	err := w.db.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM models;`).Scan(&n)
	return n, err
}

// EngineMetaRow represents a cached engine directory metadata entry in workspace.db `engines`.
type EngineMetaRow struct {
	DirPath      string
	StatSig      string
	Family       string
	Version      string
	ReleaseID    string
	BuildID      string
	InstallMode  string
	SourceURL    string
	InstalledAt  string
	Managed      bool
	MetadataJSON string
	UpdatedAt    string
}

// EngineFileRow represents one tracked file under an engine directory in `engine_files`.
type EngineFileRow struct {
	FilePath   string
	DirPath    string
	RelPath    string
	SizeBytes  int64
	MTimeNS    int64
	SHA256     string
	Executable bool
	UpdatedAt  string
}

// GetEngineMeta looks up a stat-validated engine metadata entry by (dir_path, stat_sig).
func (w *WorkspaceDB) GetEngineMeta(ctx context.Context, dirPath, statSig string) (EngineMetaRow, bool, error) {
	if w == nil || w.db == nil {
		return EngineMetaRow{}, false, ErrClosed
	}
	var r EngineMetaRow
	var managed int
	err := w.db.Reader.QueryRowContext(ctx, `
		SELECT dir_path, stat_sig, family, version, release_id, build_id,
		       install_mode, source_url, installed_at, managed, metadata_json, updated_at
		FROM engines
		WHERE dir_path = ? AND stat_sig = ?;
	`, dirPath, statSig).Scan(
		&r.DirPath, &r.StatSig, &r.Family, &r.Version, &r.ReleaseID, &r.BuildID,
		&r.InstallMode, &r.SourceURL, &r.InstalledAt, &managed, &r.MetadataJSON, &r.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return EngineMetaRow{}, false, nil
	}
	if err != nil {
		return EngineMetaRow{}, false, err
	}
	r.Managed = managed != 0
	return r, true, nil
}

// UpsertEngineMeta inserts or updates one engine metadata entry (and optionally its tracked files).
func (w *WorkspaceDB) UpsertEngineMeta(ctx context.Context, r EngineMetaRow, files ...EngineFileRow) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if r.MetadataJSON == "" {
		r.MetadataJSON = "{}"
	}
	if r.UpdatedAt == "" {
		r.UpdatedAt = nowUTC()
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO engines (
				dir_path, stat_sig, family, version, release_id, build_id,
				install_mode, source_url, installed_at, managed, metadata_json, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(dir_path) DO UPDATE SET
				stat_sig = excluded.stat_sig,
				family = excluded.family,
				version = excluded.version,
				release_id = excluded.release_id,
				build_id = excluded.build_id,
				install_mode = excluded.install_mode,
				source_url = excluded.source_url,
				installed_at = excluded.installed_at,
				managed = excluded.managed,
				metadata_json = excluded.metadata_json,
				updated_at = excluded.updated_at;
		`, r.DirPath, r.StatSig, r.Family, r.Version, r.ReleaseID, r.BuildID,
			r.InstallMode, r.SourceURL, r.InstalledAt, boolToInt(r.Managed), r.MetadataJSON, r.UpdatedAt); err != nil {
			return err
		}
		if len(files) > 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM engine_files WHERE dir_path = ?;`, r.DirPath); err != nil {
				return err
			}
			for _, f := range files {
				ts := f.UpdatedAt
				if ts == "" {
					ts = r.UpdatedAt
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO engine_files (file_path, dir_path, rel_path, size_bytes, mtime_ns, sha256, executable, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?);
				`, f.FilePath, r.DirPath, f.RelPath, f.SizeBytes, f.MTimeNS, f.SHA256, boolToInt(f.Executable), ts); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// DeleteEngineMeta removes an engine cache row (and cascades engine_files).
func (w *WorkspaceDB) DeleteEngineMeta(ctx context.Context, dirPath string) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM engines WHERE dir_path = ?;`, dirPath)
		return err
	})
}

// CountEngines returns the number of cached engine rows in engines.
func (w *WorkspaceDB) CountEngines(ctx context.Context) (int, error) {
	if w == nil || w.db == nil {
		return 0, ErrClosed
	}
	var n int
	err := w.db.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM engines;`).Scan(&n)
	return n, err
}
