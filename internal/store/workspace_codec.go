package store

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
)

var workspaceFlateDict = []byte(
	`{"model":{"artifact_id":"","local_path":"","path":"","repo":"","display_name":"","quantization":"","size_bytes":0,"family":"","architecture":"","parameters":0,"context_length":0},` +
		`"engine":{"family":"","adapter":"","backend":"","command":[],"startup_args":[],"polystrata_config_path":"","tuning":{"ctx_size":0,"n_gpu_layers":0,"threads":0,"batch_size":0,"ubatch_size":0,"flash_attn":true,"cache_type_k":"","cache_type_v":"","kv_cache":true,"parallel":1}},` +
		`"conditions":{"context_size":0,"concurrency":1,"warmup":0,"trials":1},"generation":{"temperature":0,"top_p":1,"max_tokens":0,"reasoning_mode":""},` +
		`"bundle":{"path":"","id":"","version":"","suite":""},"cpu_model":"Apple M","ram_label":"GB","memory_total_bytes":0,"mem_total_bytes":0,"gpu_model":"Apple M","apple_gpu":"Apple M",` +
		`"status":"completed","state":"done","created_at":"2026-","updated_at":"2026-","started_at":"2026-","finished_at":"2026-","recorded_at":"2026-","passed":true,"failed":false,"error":"","verdict":"",` +
		`"decode_tps":0,"output_tps":0,"prefill_tps":0,"latency_p50_ms":0,"latency_p95_ms":0,"pass_rate":0,"ttft_ms":0,"peak_memory_bytes":0,"peak_gpu_memory_bytes":0,` +
		`"passed_cases":0,"valid_cases":0,"total_cases":0,"score":0,"total":0,"count":0,"mean":0,"median":0,"p50":0,"p95":0,"p99":0,` +
		`"category_scores":{},"plan_trials":[],"agent_metrics":{},"svg_outputs":[],"summary":{},"security_override":true,` +
		`"llama-server","llama.cpp","mlx_lm","vllm-mlx","omlx","splash","inferyard","results/","models/","bundles/","sweeps/","reports/","engines/",".gguf",".safetensors","http://127.0.0.1:",` +
		`"zh-coding","zh-reasoning","zh-general","zh-vision","zh-svg-pelican","zh-agent","en-coding","en-reasoning","en-general","tool_call","function","assistant","user","system",` +
		`"run_id":"","run_path":"","run_digest":"","bundle_id":"","bundle_version":"","bundle_sha256":"","model_name":"","model_path":"","served_model":"","engine_name":"","engine_family":"",` +
		`"completeness":"complete","stop_reason":"completed","execution_mode":"","scorer_version":"","source_mtime_ns":0,"sealed":true,"telemetry_indexed":true,"resumable_by_events":true,` +
		`"plan_sha256":"","trial_id":"","parent_run_id":"","relation":"initial","kind":"run","agent_id":"","diagnostic":false}`,
)

func deflateWithDict(raw, dict []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var buf bytes.Buffer
	var (
		fw  *flate.Writer
		err error
	)
	if len(dict) > 0 {
		fw, err = flate.NewWriterDict(&buf, flate.BestCompression, dict)
	} else {
		fw, err = flate.NewWriter(&buf, flate.BestCompression)
	}
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(raw); err != nil {
		_ = fw.Close()
		return nil, err
	}
	if err := fw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func inflateWithDict(comp, dict []byte) ([]byte, error) {
	if len(comp) == 0 {
		return nil, nil
	}
	var fr io.ReadCloser
	if len(dict) > 0 {
		fr = flate.NewReaderDict(bytes.NewReader(comp), dict)
	} else {
		fr = flate.NewReader(bytes.NewReader(comp))
	}
	defer func() { _ = fr.Close() }()
	raw, err := io.ReadAll(io.LimitReader(fr, maxDecompressedBlobBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxDecompressedBlobBytes {
		return nil, fmt.Errorf("%w: decompressed payload exceeds %d bytes", ErrBudgetExceeded, maxDecompressedBlobBytes)
	}
	return raw, nil
}

func deflateDict(raw []byte) ([]byte, error) { return deflateWithDict(raw, workspaceFlateDict) }
func inflateDict(comp []byte) ([]byte, error) {
	return inflateWithDict(comp, workspaceFlateDict)
}
func deflateRaw(raw []byte) ([]byte, error)  { return deflateWithDict(raw, nil) }
func inflateRaw(comp []byte) ([]byte, error) { return inflateWithDict(comp, nil) }

func putSharedBlobTx(ctx context.Context, tx *sql.Tx, raw []byte) (int64, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("{}")) || bytes.Equal(raw, []byte("[]")) || bytes.Equal(raw, []byte("null")) {
		return 0, nil
	}
	sum := sha256.Sum256(raw)
	hashKey := sum[:16]
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM shared_blobs WHERE hash = ?;`, hashKey).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	comp, err := deflateDict(raw)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO shared_blobs (hash, data) VALUES (?, ?);`, hashKey, comp)
	if err != nil {
		if qErr := tx.QueryRowContext(ctx, `SELECT id FROM shared_blobs WHERE hash = ?;`, hashKey).Scan(&id); qErr == nil {
			return id, nil
		}
		return 0, err
	}
	return res.LastInsertId()
}

func getSharedBlob(ctx context.Context, q rowQuerier, id int64) (string, error) {
	if id <= 0 {
		return "", nil
	}
	var comp []byte
	err := q.QueryRowContext(ctx, `SELECT data FROM shared_blobs WHERE id = ?;`, id).Scan(&comp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	raw, err := inflateDict(comp)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func loadSharedBlobsMap(ctx context.Context, q rowQuerier, ids []int64) (map[int64]string, error) {
	uniq := make([]any, 0, len(ids))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	out := make(map[int64]string, len(uniq))
	if len(uniq) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(uniq); start += chunk {
		end := min(start+chunk, len(uniq))
		part := uniq[start:end]
		rows, err := q.QueryContext(ctx, `SELECT id, data FROM shared_blobs WHERE id IN (?`+strings.Repeat(",?", len(part)-1)+`);`, part...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var comp []byte
			if err := rows.Scan(&id, &comp); err != nil {
				_ = rows.Close()
				return nil, err
			}
			raw, err := inflateDict(comp)
			if err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[id] = string(raw)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

func pruneOrphanSharedBlobsTx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM shared_blobs WHERE id NOT IN (SELECT env_blob_id FROM runs WHERE env_blob_id > 0 UNION SELECT cfg_blob_id FROM runs WHERE cfg_blob_id > 0 UNION SELECT cat_blob_id FROM runs WHERE cat_blob_id > 0);`)
	return err
}

func loadPack[T any](ctx context.Context, q rowQuerier, name string) (T, bool, error) {
	var zero T
	var comp []byte
	err := q.QueryRowContext(ctx, `SELECT data FROM packs WHERE name = ?;`, name).Scan(&comp)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, false, nil
	}
	if err != nil {
		return zero, false, err
	}
	raw, err := inflateRaw(comp)
	if err != nil {
		return zero, false, fmt.Errorf("store: inflate pack %s: %w", name, err)
	}
	if len(raw) == 0 {
		return zero, true, nil
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, false, fmt.Errorf("store: unmarshal pack %s: %w", name, err)
	}
	return out, true, nil
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func savePackTx(ctx context.Context, tx *sql.Tx, name string, val any) error {
	raw, err := marshalJSONNoEscape(val)
	if err != nil {
		return fmt.Errorf("store: marshal pack %s: %w", name, err)
	}
	comp, err := deflateRaw(raw)
	if err != nil {
		return fmt.Errorf("store: deflate pack %s: %w", name, err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO packs (name, updated_at, data) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET updated_at = excluded.updated_at, data = excluded.data;`, name, nowUTC(), comp)
	return err
}

func decodeJSONMapLenient(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return nil
	}
	if parsed, err := canonicaljson.ParseStrict([]byte(trimmed)); err == nil {
		if m, ok := parsed.(map[string]any); ok {
			return m
		}
	}
	var fallback map[string]any
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if dec.Decode(&fallback) == nil {
		return fallback
	}
	return nil
}

func isEmptyJSONValue(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	case json.Number:
		return x.String() == "0"
	case float64:
		return x == 0
	case int64:
		return x == 0
	case int:
		return x == 0
	}
	return false
}

func valueHasSecurityOverrideFlag(raw any, depth int) bool {
	if depth > 5 || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if valueHasSecurityOverrideFlag(item, depth+1) {
				return true
			}
		}
	case map[string]any:
		if b, ok := v["security_override"].(bool); ok && b {
			return true
		}
		if sec, ok := v["security"].(map[string]any); ok {
			if b, ok := sec["override"].(bool); ok && b {
				return true
			}
			if b, ok := sec["security_override"].(bool); ok && b {
				return true
			}
		}
		for _, child := range v {
			switch child.(type) {
			case map[string]any, []any:
				if valueHasSecurityOverrideFlag(child, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

func valueHasMemoryOverrideFlag(raw any, depth int) bool {
	if depth > 5 || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if valueHasMemoryOverrideFlag(item, depth+1) {
				return true
			}
		}
	case map[string]any:
		if b, ok := v["memory_override"].(bool); ok && b {
			return true
		}
		for _, child := range v {
			switch child.(type) {
			case map[string]any, []any:
				if valueHasMemoryOverrideFlag(child, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

func configDocHasOverrideFlag(doc map[string]any, check func(any, int) bool) bool {
	if len(doc) == 0 {
		return false
	}
	if check(doc, 0) {
		return true
	}
	if docs, ok := doc["documents"].(map[string]any); ok {
		if cfgDoc, ok := docs["config"].(map[string]any); ok {
			if payload, ok := cfgDoc["payload"].(map[string]any); ok && check(payload, 0) {
				return true
			}
		}
	}
	return false
}

func compactEnvSnapshotJSON(raw string) string {
	doc := decodeJSONMapLenient(raw)
	if len(doc) == 0 {
		return "{}"
	}
	keep := map[string]any{}
	for _, k := range []string{"cpu_model", "ram_label", "memory_total_bytes", "mem_total_bytes", "gpu", "apple_gpu", "gpu_model", "gpu_name"} {
		if v, ok := doc[k]; ok && !isEmptyJSONValue(v) {
			keep[k] = v
		}
	}
	if len(keep) == 0 {
		return "{}"
	}
	out, err := canonicaljson.MarshalCompact(keep)
	if err != nil {
		return "{}"
	}
	return string(out)
}

func pickSubMapKeys(src map[string]any, keys ...string) map[string]any {
	if len(src) == 0 {
		return nil
	}
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := src[k]; ok && !isEmptyJSONValue(v) {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func compactConfigSnapshotJSON(raw string) string {
	doc := decodeJSONMapLenient(raw)
	if len(doc) == 0 {
		return "{}"
	}
	keep := map[string]any{}
	if b, ok := doc["bundle"].(map[string]any); ok {
		if sub := pickSubMapKeys(b, "path", "id", "version"); len(sub) > 0 {
			keep["bundle"] = sub
		}
	}
	if m, ok := doc["model"].(map[string]any); ok {
		if sub := pickSubMapKeys(m, "artifact_id", "local_path", "path", "repo", "display_name"); len(sub) > 0 {
			keep["model"] = sub
		}
	}
	if e, ok := doc["engine"].(map[string]any); ok {
		if sub := pickSubMapKeys(e, "family", "adapter", "backend", "command", "startup_args", "polystrata_config_path", "tuning"); len(sub) > 0 {
			keep["engine"] = sub
		}
	}
	if c, ok := doc["conditions"].(map[string]any); ok {
		if sub := pickSubMapKeys(c, "context_size"); len(sub) > 0 {
			keep["conditions"] = sub
		}
	}
	if g, ok := doc["generation"].(map[string]any); ok {
		if sub := pickSubMapKeys(g, "reasoning_mode"); len(sub) > 0 {
			keep["generation"] = sub
		}
	}
	if configDocHasOverrideFlag(doc, valueHasSecurityOverrideFlag) {
		keep["security_override"] = true
	}
	if configDocHasOverrideFlag(doc, valueHasMemoryOverrideFlag) {
		keep["memory_override"] = true
	}
	if len(keep) == 0 {
		return "{}"
	}
	out, err := canonicaljson.MarshalCompact(keep)
	if err != nil {
		return "{}"
	}
	return string(out)
}

func compactCategoryScoresJSON(raw string) string {
	doc := decodeJSONMapLenient(raw)
	if len(doc) == 0 {
		return "{}"
	}
	out, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	return string(out)
}

func jsonRawOrNil(s, empty string) json.RawMessage {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || trimmed == empty || trimmed == "null" {
		return nil
	}
	if !json.Valid([]byte(trimmed)) {
		return nil
	}
	return json.RawMessage(trimmed)
}

func rawJSONOrDefault(raw json.RawMessage, fallback string) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return fallback
	}
	return trimmed
}
