package evidence

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

const (
	rawCachePerFileMaxBytes int64 = 16 << 20
	rawCacheTotalMaxBytes   int64 = 32 << 20
)

type jsonlCacheEntry struct {
	records []map[string]any
	tails   []string
}

// TrialReads caches single-pass file reads, hashes, byte sizes, JSON documents, and JSONL streams.
type TrialReads struct {
	root          string
	manifest      map[string]any
	documents     map[string]any
	hashes        map[string]string
	sizes         map[string]int64
	rawCache      map[string][]byte
	rawCacheBytes int64
	physical      map[string]string
	errors        map[string]error
	recordErrors  map[string]error
	logs          map[string]jsonlCacheEntry
	diskReadCount map[string]int
	hashCount     map[string]int
}

// NewTrialReads initializes a TrialReads cache rooted at root and pre-reads manifest.json if present.
func NewTrialReads(root string) (*TrialReads, error) {
	resolved, err := resolveExistingBase(root)
	if err != nil {
		return nil, NewEvidenceError("run_evidence_missing")
	}
	r := &TrialReads{
		root:          resolved,
		documents:     map[string]any{},
		hashes:        map[string]string{},
		sizes:         map[string]int64{},
		rawCache:      map[string][]byte{},
		physical:      map[string]string{},
		errors:        map[string]error{},
		recordErrors:  map[string]error{},
		logs:          map[string]jsonlCacheEntry{},
		diskReadCount: map[string]int{},
		hashCount:     map[string]int{},
	}
	if ok, err := r.Exists("manifest.json"); err == nil && ok {
		raw := r.JSON("manifest.json")
		if m, ok := asMap(raw); ok {
			r.manifest = m
		} else if r.errors["manifest.json"] == nil {
			r.errors["manifest.json"] = NewEvidenceError("invalid_manifest")
		}
	} else if err != nil {
		r.errors["manifest.json"] = err
	}
	return r, nil
}

func (r *TrialReads) Root() string              { return r.root }
func (r *TrialReads) Manifest() map[string]any  { return r.manifest }
func (r *TrialReads) Hashes() map[string]string { return r.hashes }
func (r *TrialReads) Sizes() map[string]int64   { return r.sizes }
func (r *TrialReads) Errors() map[string]error  { return r.errors }

// PhysicalName returns the resolved physical filename for name (e.g. "events.jsonl.gz" for "events.jsonl").
func (r *TrialReads) PhysicalName(name string) string {
	logical := CanonicalLogName(name)
	if phys, ok := r.physical[logical]; ok && phys != "" {
		return phys
	}
	if isJSONLName(name) {
		if phys, _, exists, err := ResolveLogName(r.root, logical); err == nil && exists {
			return phys
		}
		if r.manifest != nil {
			if files, ok := asMap(r.manifest["files"]); ok {
				if phys, ok := HasManifestFile(files, logical); ok {
					return phys
				}
			}
		}
	}
	return name
}

// FileHash looks up the cached physical SHA-256 digest by physical or logical name.
func (r *TrialReads) FileHash(name string) (string, bool) {
	if h, ok := r.hashes[name]; ok {
		return h, true
	}
	phys := r.PhysicalName(name)
	h, ok := r.hashes[phys]
	return h, ok
}

// FileSize looks up the cached physical byte size by physical or logical name.
func (r *TrialReads) FileSize(name string) (int64, bool) {
	if sz, ok := r.sizes[name]; ok {
		return sz, true
	}
	phys := r.PhysicalName(name)
	sz, ok := r.sizes[phys]
	return sz, ok
}

// Exists reports whether name exists under root (rejecting unsafe paths and symlinks).
func (r *TrialReads) Exists(name string) (bool, error) {
	if isJSONLName(name) {
		_, _, exists, err := ResolveLogName(r.root, name)
		return exists, err
	}
	p, err := LocalFile(r.root, name)
	if err != nil {
		return false, err
	}
	_, statErr := os.Lstat(p)
	if os.IsNotExist(statErr) {
		return false, nil
	}
	return statErr == nil, statErr
}

func (r *TrialReads) recordDiskRead(name string) {
	r.diskReadCount[name]++
}

func (r *TrialReads) recordHash(name string) {
	r.hashCount[name]++
}

func (r *TrialReads) canCacheRaw(name string, size int64) bool {
	if size < 0 || size > rawCachePerFileMaxBytes || r.rawCacheBytes+size > rawCacheTotalMaxBytes {
		return false
	}
	return isJSONLName(name) || strings.HasSuffix(name, ".json")
}

func (r *TrialReads) stashVerified(name, sha string, size int64, raw []byte) {
	r.hashes[name] = sha
	r.sizes[name] = size
	if isJSONLName(name) {
		r.physical[CanonicalLogName(name)] = name
	}
	if raw != nil {
		if prev, exists := r.rawCache[name]; exists {
			r.rawCacheBytes -= int64(len(prev))
		}
		r.rawCache[name] = raw
		r.rawCacheBytes += int64(len(raw))
	}
}

func (r *TrialReads) takeCachedRaw(name string) ([]byte, bool) {
	raw, ok := r.rawCache[name]
	if !ok {
		return nil, false
	}
	delete(r.rawCache, name)
	r.rawCacheBytes -= int64(len(raw))
	return raw, true
}

// Bytes reads raw bytes of name and records its SHA-256 hash and length.
func (r *TrialReads) Bytes(name string) ([]byte, error) {
	if raw, ok := r.takeCachedRaw(name); ok {
		return raw, nil
	}
	p, err := LocalFile(r.root, name)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() {
		return nil, NewEvidenceError("invalid_original_evidence")
	}
	r.recordDiskRead(name)
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, NewEvidenceError("invalid_original_evidence")
	}
	if _, hashed := r.hashes[name]; !hashed {
		r.recordHash(name)
		r.hashes[name] = SHA256Bytes(raw)
		r.sizes[name] = int64(len(raw))
	}
	return raw, nil
}

// JSON reads and caches a strict JSON file, recording parse/IO errors in r.errors.
func (r *TrialReads) JSON(name string) any {
	if doc, cached := r.documents[name]; cached {
		return doc
	}
	var raw []byte
	if cachedRaw, ok := r.takeCachedRaw(name); ok {
		raw = cachedRaw
	} else {
		p, err := LocalFile(r.root, name)
		if err != nil {
			r.documents[name] = nil
			r.errors[name] = err
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			r.documents[name] = nil
			r.errors[name] = NewEvidenceError("invalid_json_evidence")
			return nil
		}
		r.recordDiskRead(name)
		raw, err = os.ReadFile(p)
		if err != nil {
			r.documents[name] = nil
			r.errors[name] = NewEvidenceError("invalid_json_evidence")
			return nil
		}
		if _, hashed := r.hashes[name]; !hashed {
			r.recordHash(name)
			r.hashes[name] = SHA256Bytes(raw)
			r.sizes[name] = int64(len(raw))
		}
	}
	if !utf8.Valid(raw) {
		r.documents[name] = nil
		r.errors[name] = NewEvidenceError("invalid_json_evidence")
		return nil
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		r.documents[name] = nil
		r.errors[name] = NewEvidenceError("invalid_json_evidence")
		return nil
	}
	r.documents[name] = val
	return val
}

// CheckedJSON returns the parsed JSON document or any cached read/parse error.
func (r *TrialReads) CheckedJSON(name string) (any, error) {
	val := r.JSON(name)
	if err := r.errors[name]; err != nil {
		return nil, err
	}
	return val, nil
}

// CheckedJSONObject returns the parsed JSON object or an EvidenceError.
func (r *TrialReads) CheckedJSONObject(name string) (map[string]any, error) {
	val, err := r.CheckedJSON(name)
	if err != nil {
		return nil, err
	}
	obj, ok := asMap(val)
	if !ok {
		return nil, NewEvidenceError("invalid_json_evidence")
	}
	return obj, nil
}

// JSONL reads and caches newline-delimited JSON objects while computing exact physical digest and size.
func (r *TrialReads) JSONL(name string) ([]map[string]any, []string) {
	logical := CanonicalLogName(name)
	if entry, cached := r.logs[logical]; cached {
		return entry.records, append([]string(nil), entry.tails...)
	}
	phys, compressed, exists, err := ResolveLogName(r.root, logical)
	if err != nil {
		r.errors[logical] = err
		return nil, nil
	}
	if !exists {
		r.errors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
		return nil, nil
	}
	var (
		stream     io.Reader
		rawCounter *countingHashReader
		gzr        *gzip.Reader
	)
	if cachedRaw, ok := r.takeCachedRaw(phys); ok {
		stream = bytes.NewReader(cachedRaw)
	} else {
		p, err := LocalFile(r.root, phys)
		if err != nil {
			r.errors[logical] = err
			return nil, nil
		}
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			r.errors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
			return nil, nil
		}
		r.recordDiskRead(phys)
		f, err := os.Open(p)
		if err != nil {
			r.errors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
			return nil, nil
		}
		defer f.Close()
		if _, hashed := r.hashes[phys]; hashed {
			stream = f
		} else {
			r.recordHash(phys)
			rawCounter = newCountingHashReader(f)
			stream = rawCounter
		}
	}
	if compressed {
		gzr, err = gzip.NewReader(stream)
		if err != nil {
			r.errors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
			return nil, nil
		}
		defer gzr.Close()
		stream = gzr
	}

	records := []map[string]any{}
	var tails []string
	var uncompressedSize int64
	reader := bufio.NewReader(stream)
	for {
		line, rErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			if line[len(line)-1] != '\n' {
				tails = append(tails, fmt.Sprintf("truncated_tail_at_byte:%d", uncompressedSize))
			} else if !utf8.Valid(line) {
				if r.recordErrors[logical] == nil {
					r.recordErrors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
				}
				r.errors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
			} else if parsed, pErr := canonicaljson.ParseStrict(line); pErr != nil {
				if r.recordErrors[logical] == nil {
					r.recordErrors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
				}
				r.errors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
			} else if obj, ok := asMap(parsed); !ok {
				if r.recordErrors[logical] == nil {
					r.recordErrors[logical] = NewEvidenceError("invalid_jsonl_record")
				}
				r.errors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
			} else {
				records = append(records, obj)
			}
			uncompressedSize += int64(len(line))
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			r.errors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
			return records, tails
		}
	}
	if gzr != nil {
		if err := gzr.Close(); err != nil {
			r.errors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
			return records, tails
		}
	}
	if rawCounter != nil {
		if err := rawCounter.Drain(); err != nil {
			r.errors[logical] = NewEvidenceError("corrupt_jsonl_evidence")
			return records, tails
		}
		r.hashes[phys] = rawCounter.Digest()
		r.sizes[phys] = rawCounter.Size()
	}
	r.physical[logical] = phys
	r.logs[logical] = jsonlCacheEntry{records: records, tails: tails}
	return records, append([]string(nil), tails...)
}

// CheckedJSONL returns parsed JSONL records and tail notes, or the first recorded error.
func (r *TrialReads) CheckedJSONL(name string) ([]map[string]any, []string, error) {
	logical := CanonicalLogName(name)
	records, tails := r.JSONL(logical)
	if err := r.errors[logical]; err != nil {
		if recErr := r.recordErrors[logical]; recErr != nil {
			return nil, nil, recErr
		}
		return nil, nil, err
	}
	return records, tails, nil
}

// CheckInputErrors returns the first cached error on non-sidecar files.
func (r *TrialReads) CheckInputErrors() error {
	keys := make([]string, 0, len(r.errors))
	for k := range r.errors {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, name := range keys {
		if !Sidecars[CanonicalLogName(name)] {
			return r.errors[name]
		}
	}
	return nil
}
