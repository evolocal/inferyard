package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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

type BatchRecord struct {
	BatchID, BatchPath, Kind, PlanSHA256, ModelName, EngineName string
	Status, CreatedAt, FinishedAt, MetadataJSON                 string
}

type packedModelEntry struct {
	ModelMetaRow
	TplIdx int `json:"tpl_idx,omitempty"`
}

type modelsPack struct {
	Templates []string           `json:"tpls,omitempty"`
	Rows      []packedModelEntry `json:"rows,omitempty"`
}

type packedEngine struct {
	EngineMetaRow
	Files []EngineFileRow `json:"files,omitempty"`
}

func splitModelChatTemplate(metadataJSON string) (stripped string, tpl string, hasTpl bool) {
	trimmed := strings.TrimSpace(metadataJSON)
	if trimmed == "" || !strings.Contains(trimmed, "tokenizer.chat_template") {
		return metadataJSON, "", false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return metadataJSON, "", false
	}
	rawTpl, ok := m["tokenizer.chat_template"]
	if !ok {
		return metadataJSON, "", false
	}
	var s string
	if err := json.Unmarshal(rawTpl, &s); err != nil || s == "" {
		return metadataJSON, "", false
	}
	delete(m, "tokenizer.chat_template")
	out, err := marshalJSONNoEscape(m)
	if err != nil {
		return metadataJSON, "", false
	}
	return string(out), s, true
}

func restoreModelChatTemplate(metadataJSON, tpl string) string {
	if tpl == "" {
		return metadataJSON
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(defStr(strings.TrimSpace(metadataJSON), "{}")), &m); err != nil || m == nil {
		return metadataJSON
	}
	rawTpl, err := marshalJSONNoEscape(tpl)
	if err != nil {
		return metadataJSON
	}
	m["tokenizer.chat_template"] = rawTpl
	out, err := marshalJSONNoEscape(m)
	if err != nil {
		return metadataJSON
	}
	return string(out)
}

func buildModelsPack(rows []ModelMetaRow) modelsPack {
	tplIdx := make(map[string]int)
	pack := modelsPack{Rows: make([]packedModelEntry, 0, len(rows))}
	for _, r := range rows {
		r.Format = defStr(r.Format, "gguf")
		r.UpdatedAt = defStr(r.UpdatedAt, nowUTC())
		stripped, tpl, ok := splitModelChatTemplate(r.MetadataJSON)
		entry := packedModelEntry{ModelMetaRow: r}
		if ok {
			idx, exists := tplIdx[tpl]
			if !exists {
				pack.Templates = append(pack.Templates, tpl)
				idx = len(pack.Templates)
				tplIdx[tpl] = idx
			}
			entry.MetadataJSON = stripped
			entry.TplIdx = idx
		}
		pack.Rows = append(pack.Rows, entry)
	}
	return pack
}

func unpackModelsPack(pack modelsPack) []ModelMetaRow {
	out := make([]ModelMetaRow, 0, len(pack.Rows))
	for _, e := range pack.Rows {
		r := e.ModelMetaRow
		if e.TplIdx > 0 && e.TplIdx <= len(pack.Templates) {
			r.MetadataJSON = restoreModelChatTemplate(r.MetadataJSON, pack.Templates[e.TplIdx-1])
		}
		out = append(out, r)
	}
	return out
}

func (w *WorkspaceDB) GetModelMeta(ctx context.Context, modelPath string, sizeBytes, mtimeNS int64, cacheVersion int) (ModelMetaRow, bool, error) {
	if err := w.checkOpen(); err != nil {
		return ModelMetaRow{}, false, err
	}
	pack, ok, err := loadPack[modelsPack](ctx, w.db.Reader, packModels)
	if err != nil || !ok {
		return ModelMetaRow{}, false, err
	}
	for _, e := range pack.Rows {
		if e.ModelPath == modelPath && e.SizeBytes == sizeBytes && e.MTimeNS == mtimeNS && e.CacheVersion == cacheVersion {
			r := e.ModelMetaRow
			if e.TplIdx > 0 && e.TplIdx <= len(pack.Templates) {
				r.MetadataJSON = restoreModelChatTemplate(r.MetadataJSON, pack.Templates[e.TplIdx-1])
			}
			return r, true, nil
		}
	}
	return ModelMetaRow{}, false, nil
}

func (w *WorkspaceDB) UpsertModelMeta(ctx context.Context, r ModelMetaRow) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	r.Format = defStr(r.Format, "gguf")
	r.UpdatedAt = defStr(r.UpdatedAt, nowUTC())
	if !r.HasTensorCount {
		r.TensorCount = 0
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		pack, _, err := loadPack[modelsPack](ctx, tx, packModels)
		if err != nil {
			return err
		}
		rows := unpackModelsPack(pack)
		replaced := false
		for i := range rows {
			if rows[i].ModelPath == r.ModelPath {
				rows[i] = r
				replaced = true
				break
			}
		}
		if !replaced {
			rows = append(rows, r)
		}
		return savePackTx(ctx, tx, packModels, buildModelsPack(rows))
	})
}

func (w *WorkspaceDB) CountModels(ctx context.Context) (int, error) {
	if err := w.checkOpen(); err != nil {
		return 0, err
	}
	pack, ok, err := loadPack[modelsPack](ctx, w.db.Reader, packModels)
	if err != nil || !ok {
		return 0, err
	}
	return len(pack.Rows), nil
}

func (w *WorkspaceDB) GetEngineMeta(ctx context.Context, dirPath, statSig string) (EngineMetaRow, bool, error) {
	if err := w.checkOpen(); err != nil {
		return EngineMetaRow{}, false, err
	}
	rows, ok, err := loadPack[[]packedEngine](ctx, w.db.Reader, packEngines)
	if err != nil || !ok {
		return EngineMetaRow{}, false, err
	}
	for _, e := range rows {
		if e.DirPath == dirPath && e.StatSig == statSig {
			return e.EngineMetaRow, true, nil
		}
	}
	return EngineMetaRow{}, false, nil
}

func (w *WorkspaceDB) UpsertEngineMeta(ctx context.Context, r EngineMetaRow, files ...EngineFileRow) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	ts := defStr(r.UpdatedAt, nowUTC())
	r.MetadataJSON, r.UpdatedAt = defStr(r.MetadataJSON, "{}"), ts
	normFiles := make([]EngineFileRow, len(files))
	for i, f := range files {
		f.DirPath, f.UpdatedAt = r.DirPath, defStr(f.UpdatedAt, ts)
		normFiles[i] = f
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, _, err := loadPack[[]packedEngine](ctx, tx, packEngines)
		if err != nil {
			return err
		}
		replaced := false
		for i := range rows {
			if rows[i].DirPath == r.DirPath {
				existingFiles := rows[i].Files
				if len(normFiles) > 0 {
					existingFiles = normFiles
				}
				rows[i] = packedEngine{EngineMetaRow: r, Files: existingFiles}
				replaced = true
				break
			}
		}
		if !replaced {
			rows = append(rows, packedEngine{EngineMetaRow: r, Files: normFiles})
		}
		return savePackTx(ctx, tx, packEngines, rows)
	})
}

func (w *WorkspaceDB) CountEngines(ctx context.Context) (int, error) {
	if err := w.checkOpen(); err != nil {
		return 0, err
	}
	rows, ok, err := loadPack[[]packedEngine](ctx, w.db.Reader, packEngines)
	if err != nil || !ok {
		return 0, err
	}
	return len(rows), nil
}

func (w *WorkspaceDB) UpsertBatch(ctx context.Context, b BatchRecord) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	if strings.TrimSpace(b.BatchID) == "" {
		return errors.New("store: batch_id is required")
	}
	b.BatchPath = defStr(b.BatchPath, "db://batches/"+b.BatchID)
	b.Kind = defStr(b.Kind, "benchmark")
	b.MetadataJSON = defStr(b.MetadataJSON, "{}")
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, _, err := loadPack[[]BatchRecord](ctx, tx, packBatches)
		if err != nil {
			return err
		}
		next := make([]BatchRecord, 0, len(rows)+1)
		replaced := false
		for _, cur := range rows {
			if cur.BatchPath == b.BatchPath && cur.BatchID != b.BatchID {
				continue
			}
			if cur.BatchID == b.BatchID {
				if b.CreatedAt == "" {
					b.CreatedAt = cur.CreatedAt
				}
				b.CreatedAt = defStr(b.CreatedAt, nowUTC())
				next = append(next, b)
				replaced = true
				continue
			}
			next = append(next, cur)
		}
		if !replaced {
			b.CreatedAt = defStr(b.CreatedAt, nowUTC())
			next = append(next, b)
		}
		return savePackTx(ctx, tx, packBatches, next)
	})
}

func (w *WorkspaceDB) GetBatch(ctx context.Context, batchID string) (BatchRecord, bool, error) {
	if err := w.checkOpen(); err != nil {
		return BatchRecord{}, false, err
	}
	rows, ok, err := loadPack[[]BatchRecord](ctx, w.db.Reader, packBatches)
	if err != nil || !ok {
		return BatchRecord{}, false, err
	}
	for _, b := range rows {
		if b.BatchID == batchID {
			return b, true, nil
		}
	}
	return BatchRecord{}, false, nil
}
