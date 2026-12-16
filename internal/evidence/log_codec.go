package evidence

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

// CanonicalLogName normalizes a physical *.jsonl.gz log name back to its logical *.jsonl name.
// Non-compressed names are returned unchanged.
func CanonicalLogName(name string) string {
	if strings.HasSuffix(name, ".jsonl.gz") {
		return strings.TrimSuffix(name, ".gz")
	}
	return name
}

func isJSONLName(name string) bool {
	return strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".jsonl.gz")
}

// ResolveLogName resolves logicalName under root to its physical filename on disk.
// For *.jsonl logs, it rejects directories where both <base>.jsonl and <base>.jsonl.gz coexist
// with mixed_evidence_layout, and otherwise prefers whichever physical file exists.
func ResolveLogName(root, logicalName string) (physicalName string, compressed bool, exists bool, err error) {
	base := CanonicalLogName(logicalName)
	if !strings.HasSuffix(base, ".jsonl") {
		p, lErr := LocalFile(root, logicalName)
		if lErr != nil {
			return "", false, false, lErr
		}
		_, statErr := os.Lstat(p)
		if os.IsNotExist(statErr) {
			return "", false, false, nil
		}
		if statErr != nil {
			return "", false, false, statErr
		}
		return logicalName, false, true, nil
	}

	plainName := base
	gzName := base + ".gz"
	plainPath, err := LocalFile(root, plainName)
	if err != nil {
		return "", false, false, err
	}
	gzPath, err := LocalFile(root, gzName)
	if err != nil {
		return "", false, false, err
	}

	_, plainErr := os.Lstat(plainPath)
	if plainErr != nil && !os.IsNotExist(plainErr) {
		return "", false, false, plainErr
	}
	_, gzErr := os.Lstat(gzPath)
	if gzErr != nil && !os.IsNotExist(gzErr) {
		return "", false, false, gzErr
	}

	plainExists := plainErr == nil
	gzExists := gzErr == nil
	if plainExists && gzExists {
		return "", false, false, NewEvidenceError("mixed_evidence_layout")
	}
	if gzExists {
		return gzName, true, true, nil
	}
	if plainExists {
		return plainName, false, true, nil
	}
	return "", false, false, nil
}

type gzipLogReadCloser struct {
	gz *gzip.Reader
	f  *os.File
}

func (g *gzipLogReadCloser) Read(p []byte) (int, error) {
	return g.gz.Read(p)
}

func (g *gzipLogReadCloser) Close() error {
	gzErr := g.gz.Close()
	fErr := g.f.Close()
	if gzErr != nil {
		return gzErr
	}
	return fErr
}

// OpenLog transparently opens a plain *.jsonl or gzip-compressed *.jsonl.gz file under root.
// Closing the returned ReadCloser closes both the gzip reader (when compressed) and underlying file.
func OpenLog(root, logicalName string) (io.ReadCloser, string, error) {
	phys, compressed, exists, err := ResolveLogName(root, logicalName)
	if err != nil {
		return nil, "", err
	}
	if !exists {
		return nil, "", &os.PathError{
			Op:   "open",
			Path: filepath.Join(root, CanonicalLogName(logicalName)),
			Err:  os.ErrNotExist,
		}
	}
	p, err := LocalFile(root, phys)
	if err != nil {
		return nil, "", err
	}
	info, err := os.Lstat(p)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", NewEvidenceError("corrupt_jsonl_evidence")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, "", err
	}
	if !compressed {
		return f, phys, nil
	}
	gzr, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, phys, NewEvidenceError("corrupt_jsonl_evidence")
	}
	return &gzipLogReadCloser{gz: gzr, f: f}, phys, nil
}

// HasManifestFile checks whether manifestFiles contains logicalName (or its .gz counterpart
// for *.jsonl names). If both plain and .gz keys exist simultaneously, it returns ("", false).
func HasManifestFile(manifestFiles map[string]any, logicalName string) (string, bool) {
	if manifestFiles == nil || logicalName == "" {
		return "", false
	}
	base := CanonicalLogName(logicalName)
	if !strings.HasSuffix(base, ".jsonl") {
		if _, ok := manifestFiles[logicalName]; !ok {
			return "", false
		}
		return logicalName, true
	}
	gzName := base + ".gz"
	_, hasPlain := manifestFiles[base]
	_, hasGZ := manifestFiles[gzName]
	if hasPlain && hasGZ {
		return "", false
	}
	if hasGZ {
		return gzName, true
	}
	if hasPlain {
		return base, true
	}
	return "", false
}

// ReadLogJSONL resolves logicalName under root (plain or gzipped) and parses its JSONL objects.
func ReadLogJSONL(root, logicalName string, allowTruncated bool) ([]map[string]any, bool, error) {
	phys, compressed, exists, err := ResolveLogName(root, logicalName)
	if err != nil {
		return nil, false, err
	}
	if !exists {
		return nil, false, NewEvidenceError("corrupt_jsonl_evidence")
	}
	p, err := LocalFile(root, phys)
	if err != nil {
		return nil, false, err
	}
	return readJSONLPath(p, compressed, allowTruncated)
}

func readJSONLPath(path string, compressed, allowTruncated bool) ([]map[string]any, bool, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, NewEvidenceError("corrupt_jsonl_evidence")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, NewEvidenceError("corrupt_jsonl_evidence")
	}
	defer f.Close()

	var stream io.Reader = f
	var gzr *gzip.Reader
	if compressed {
		gzr, err = gzip.NewReader(f)
		if err != nil {
			return nil, false, NewEvidenceError("corrupt_jsonl_evidence")
		}
		defer gzr.Close()
		stream = gzr
	}
	reader := bufio.NewReader(stream)
	records := []map[string]any{}
	truncated := false
	for {
		line, rErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			if line[len(line)-1] != '\n' {
				truncated = true
				if !allowTruncated {
					return records, true, NewEvidenceError("sealed_jsonl_truncated")
				}
				break
			}
			if !utf8.Valid(line) {
				return records, truncated, NewEvidenceError("corrupt_jsonl_evidence")
			}
			parsed, pErr := canonicaljson.ParseStrict(line)
			if pErr != nil {
				return records, truncated, NewEvidenceError("corrupt_jsonl_evidence")
			}
			obj, ok := asMap(parsed)
			if !ok {
				return records, truncated, NewEvidenceError("invalid_jsonl_record")
			}
			records = append(records, obj)
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return records, truncated, NewEvidenceError("corrupt_jsonl_evidence")
		}
	}
	if gzr != nil {
		if err := gzr.Close(); err != nil {
			return records, truncated, NewEvidenceError("corrupt_jsonl_evidence")
		}
	}
	return records, truncated, nil
}

type countingHashReader struct {
	r    io.Reader
	h    hash.Hash
	size int64
}

func newCountingHashReader(r io.Reader) *countingHashReader {
	return &countingHashReader{r: r, h: sha256.New()}
}

func (c *countingHashReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		_, _ = c.h.Write(p[:n])
		c.size += int64(n)
	}
	return n, err
}

func (c *countingHashReader) Drain() error {
	_, err := io.Copy(io.Discard, c)
	return err
}

func (c *countingHashReader) Digest() string {
	return hex.EncodeToString(c.h.Sum(nil))
}

func (c *countingHashReader) Size() int64 {
	return c.size
}
