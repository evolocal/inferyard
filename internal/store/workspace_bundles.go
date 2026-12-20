package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const maxDecompressedBlobBytes = 128 << 20 // 128 MiB safety cap

// BundleRecord represents one globally deduplicated frozen benchmark bundle in workspace.db `bundles`.
type BundleRecord struct {
	BundleSHA256 string
	BundleID     string
	Version      string
	CaseCount    int
	PayloadJSON  []byte
	UpdatedAt    string
}

// UpsertBundle deduplicates a frozen bundle globally by sha256 and stores its payload gzip-compressed.
// If rec.BundleSHA256 is empty, it is computed as SHA-256 of rec.PayloadJSON.
// Returns the canonical lowercase 64-hex bundle sha256.
func (w *WorkspaceDB) UpsertBundle(ctx context.Context, rec BundleRecord) (string, error) {
	if w == nil || w.db == nil {
		return "", ErrClosed
	}
	if len(rec.PayloadJSON) == 0 {
		return "", errors.New("store: bundle payload is required")
	}
	sum := sha256.Sum256(rec.PayloadJSON)
	computed := hex.EncodeToString(sum[:])
	sha := rec.BundleSHA256
	if sha == "" {
		sha = computed
	} else if !IsValidHexSHA256(sha) {
		return "", fmt.Errorf("store: invalid bundle sha256 %q", rec.BundleSHA256)
	} else if sha != computed {
		return "", fmt.Errorf("store: bundle sha256 mismatch: got %s, payload hashes to %s", sha, computed)
	}
	gz, err := gzipBytes(rec.PayloadJSON)
	if err != nil {
		return "", fmt.Errorf("store: compress bundle %s: %w", rec.BundleID, err)
	}
	ts := rec.UpdatedAt
	if ts == "" {
		ts = nowUTC()
	}
	err = w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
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
		`, sha, rec.BundleID, rec.Version, rec.CaseCount, gz, ts)
		return err
	})
	if err != nil {
		return "", err
	}
	return sha, nil
}

// GetBundle loads and decompresses a stored bundle by its sha256 key.
func (w *WorkspaceDB) GetBundle(ctx context.Context, bundleSHA256 string) (BundleRecord, bool, error) {
	if w == nil || w.db == nil {
		return BundleRecord{}, false, ErrClosed
	}
	if bundleSHA256 == "" {
		return BundleRecord{}, false, nil
	}
	var rec BundleRecord
	var payloadText string
	var payloadGZ []byte
	err := w.db.Reader.QueryRowContext(ctx, `
		SELECT bundle_sha256, bundle_id, version, case_count, payload_json, payload_gz, updated_at
		FROM bundles WHERE bundle_sha256 = ?;
	`, bundleSHA256).Scan(&rec.BundleSHA256, &rec.BundleID, &rec.Version, &rec.CaseCount, &payloadText, &payloadGZ, &rec.UpdatedAt)
	if err == sql.ErrNoRows {
		return BundleRecord{}, false, nil
	}
	if err != nil {
		return BundleRecord{}, false, err
	}
	if len(payloadGZ) > 0 {
		raw, err := gunzipBytes(payloadGZ)
		if err != nil {
			return BundleRecord{}, false, fmt.Errorf("store: decompress bundle %s: %w", bundleSHA256, err)
		}
		rec.PayloadJSON = raw
	} else if payloadText != "" {
		rec.PayloadJSON = []byte(payloadText)
	}
	return rec, true, nil
}

// GetBundleByID loads the most recently updated stored bundle matching bundleID (and optional version).
func (w *WorkspaceDB) GetBundleByID(ctx context.Context, bundleID, version string) (BundleRecord, bool, error) {
	if w == nil || w.db == nil {
		return BundleRecord{}, false, ErrClosed
	}
	if bundleID == "" {
		return BundleRecord{}, false, nil
	}
	var rec BundleRecord
	var payloadText string
	var payloadGZ []byte
	var err error
	if version != "" {
		err = w.db.Reader.QueryRowContext(ctx, `
			SELECT bundle_sha256, bundle_id, version, case_count, payload_json, payload_gz, updated_at
			FROM bundles WHERE bundle_id = ? AND version = ? ORDER BY updated_at DESC LIMIT 1;
		`, bundleID, version).Scan(&rec.BundleSHA256, &rec.BundleID, &rec.Version, &rec.CaseCount, &payloadText, &payloadGZ, &rec.UpdatedAt)
	} else {
		err = w.db.Reader.QueryRowContext(ctx, `
			SELECT bundle_sha256, bundle_id, version, case_count, payload_json, payload_gz, updated_at
			FROM bundles WHERE bundle_id = ? ORDER BY updated_at DESC LIMIT 1;
		`, bundleID).Scan(&rec.BundleSHA256, &rec.BundleID, &rec.Version, &rec.CaseCount, &payloadText, &payloadGZ, &rec.UpdatedAt)
	}
	if err == sql.ErrNoRows {
		return BundleRecord{}, false, nil
	}
	if err != nil {
		return BundleRecord{}, false, err
	}
	if len(payloadGZ) > 0 {
		raw, gErr := gunzipBytes(payloadGZ)
		if gErr != nil {
			return BundleRecord{}, false, fmt.Errorf("store: decompress bundle %s: %w", rec.BundleSHA256, gErr)
		}
		rec.PayloadJSON = raw
	} else if payloadText != "" {
		rec.PayloadJSON = []byte(payloadText)
	}
	return rec, true, nil
}

// CountBundles returns the number of deduplicated frozen bundles in bundles.
func (w *WorkspaceDB) CountBundles(ctx context.Context) (int, error) {
	if w == nil || w.db == nil {
		return 0, ErrClosed
	}
	var n int
	err := w.db.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM bundles;`).Scan(&n)
	return n, err
}

func gzipBytes(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	if _, err := gw.Write(raw); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func gunzipBytes(gz []byte) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	defer func() { _ = gr.Close() }()
	limited := io.LimitReader(gr, maxDecompressedBlobBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxDecompressedBlobBytes {
		return nil, fmt.Errorf("%w: decompressed payload exceeds %d bytes", ErrBudgetExceeded, maxDecompressedBlobBytes)
	}
	return raw, nil
}
