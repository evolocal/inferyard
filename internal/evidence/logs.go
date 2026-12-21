package evidence

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

var (
	Sidecars   = map[string]bool{"environment.jsonl": true, "schedule.jsonl": true, "external-cpu.jsonl": true}
	InputKinds = []string{"run", "plan", "selection", "config", "bundle"}
	BaseFiles  = map[string]bool{
		"inputs.json": true, "observations.jsonl": true, "request-bodies.jsonl": true,
		"events.jsonl": true, "memory.jsonl": true, "environment.jsonl": true, "schedule.jsonl": true,
	}
	ErrTruncated = errors.New("evidence stream truncated; restart with an empty cursor")
)

func CanonicalLogName(name string) string { return strings.TrimSuffix(name, ".gz") }
func isJSONLName(name string) bool {
	return strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".jsonl.gz")
}

func ResolveLogName(root, logicalName string) (string, bool, bool, error) {
	base := CanonicalLogName(logicalName)
	if !strings.HasSuffix(base, ".jsonl") {
		p, err := LocalFile(root, logicalName)
		if err != nil {
			return "", false, false, err
		}
		_, err = os.Lstat(p)
		return logicalName, false, err == nil, map[bool]error{false: err}[os.IsNotExist(err)]
	}
	plainPath, e1 := LocalFile(root, base)
	gzPath, e2 := LocalFile(root, base+".gz")
	if err := firstErr(e1, e2); err != nil {
		return "", false, false, err
	}
	_, pErr := os.Lstat(plainPath)
	_, gErr := os.Lstat(gzPath)
	for _, err := range []error{pErr, gErr} {
		if err != nil && !os.IsNotExist(err) {
			return "", false, false, err
		}
	}
	if pErr == nil && gErr == nil {
		return "", false, false, NewEvidenceError("mixed_evidence_layout")
	}
	if gErr == nil {
		return base + ".gz", true, true, nil
	}
	return base, false, pErr == nil, nil
}

type gzipLogReadCloser struct {
	gz *gzip.Reader
	f  *os.File
}

func (g *gzipLogReadCloser) Read(p []byte) (int, error) { return g.gz.Read(p) }
func (g *gzipLogReadCloser) Close() error               { return errors.Join(g.gz.Close(), g.f.Close()) }

func openPhysicalLog(path string, compressed bool) (io.ReadCloser, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, NewEvidenceError("corrupt_jsonl_evidence")
	}
	f, err := os.Open(path)
	if err != nil || !compressed {
		return f, err
	}
	gzr, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, NewEvidenceError("corrupt_jsonl_evidence")
	}
	return &gzipLogReadCloser{gzr, f}, nil
}

func OpenLog(root, logicalName string) (io.ReadCloser, string, error) {
	phys, compressed, exists, err := ResolveLogName(root, logicalName)
	if err != nil {
		return nil, "", err
	}
	if !exists {
		return nil, "", &os.PathError{Op: "open", Path: filepath.Join(root, CanonicalLogName(logicalName)), Err: os.ErrNotExist}
	}
	p, err := LocalFile(root, phys)
	if err != nil {
		return nil, "", err
	}
	rc, err := openPhysicalLog(p, compressed)
	return rc, phys, err
}

func HasManifestFile(manifestFiles map[string]any, logicalName string) (string, bool) {
	if manifestFiles == nil || logicalName == "" {
		return "", false
	}
	base := CanonicalLogName(logicalName)
	if !strings.HasSuffix(base, ".jsonl") {
		_, ok := manifestFiles[logicalName]
		return logicalName, ok
	}
	_, hasPlain := manifestFiles[base]
	_, hasGZ := manifestFiles[base+".gz"]
	if hasPlain == hasGZ {
		return "", false
	}
	return map[bool]string{false: base, true: base + ".gz"}[hasGZ], true
}

func ReadLogJSONL(root, logicalName string, allowTruncated bool) ([]map[string]any, bool, error) {
	rc, _, err := OpenLog(root, logicalName)
	if err != nil {
		var ev *EvidenceError
		if errors.As(err, &ev) {
			return nil, false, err
		}
		return nil, false, NewEvidenceError("corrupt_jsonl_evidence")
	}
	return readJSONLStream(rc, allowTruncated)
}

func readJSONLPath(path string, compressed, allowTruncated bool) ([]map[string]any, bool, error) {
	rc, err := openPhysicalLog(path, compressed)
	if err != nil {
		return nil, false, NewEvidenceError("corrupt_jsonl_evidence")
	}
	return readJSONLStream(rc, allowTruncated)
}

func readJSONLStream(rc io.ReadCloser, allowTruncated bool) ([]map[string]any, bool, error) {
	records, tails, recErr, ioErr := parseJSONLStream(rc, !allowTruncated)
	closeErr := rc.Close()
	if err := firstErr(ioErr, recErr); err != nil {
		return records, len(tails) > 0, err
	}
	if closeErr != nil {
		return records, len(tails) > 0, NewEvidenceError("corrupt_jsonl_evidence")
	}
	return records, len(tails) > 0, nil
}

func parseJSONLStream(stream io.Reader, failFast bool) ([]map[string]any, []string, error, error) {
	reader, records := bufio.NewReader(stream), []map[string]any{}
	var tails []string
	var recErr error
	var offset int64
	for {
		line, rErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			var lineErr string
			if line[len(line)-1] != '\n' {
				tails = append(tails, fmt.Sprintf("truncated_tail_at_byte:%d", offset))
				if failFast {
					return records, tails, NewEvidenceError("sealed_jsonl_truncated"), nil
				}
			} else if !utf8.Valid(line) {
				lineErr = "corrupt_jsonl_evidence"
			} else if parsed, pErr := canonicaljson.ParseStrict(line); pErr != nil {
				lineErr = "corrupt_jsonl_evidence"
			} else if obj, ok := asMap(parsed); !ok {
				lineErr = "invalid_jsonl_record"
			} else {
				records = append(records, obj)
			}
			if lineErr != "" {
				if recErr == nil {
					recErr = NewEvidenceError(lineErr)
				}
				if failFast {
					return records, tails, recErr, nil
				}
			}
			offset += int64(len(line))
		}
		if rErr == io.EOF {
			return records, tails, recErr, nil
		}
		if rErr != nil {
			return records, tails, recErr, NewEvidenceError("corrupt_jsonl_evidence")
		}
	}
}

type countingHash struct {
	r    io.Reader
	w    io.Writer
	h    hash.Hash
	size int64
}

func newCountingHashReader(r io.Reader) *countingHash { return &countingHash{r: r, h: sha256.New()} }
func (c *countingHash) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		_, _ = c.h.Write(p[:n])
		c.size += int64(n)
	}
	return n, err
}
func (c *countingHash) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 {
		_, _ = c.h.Write(p[:n])
		c.size += int64(n)
	}
	return n, err
}
func (c *countingHash) Drain() error   { _, err := io.Copy(io.Discard, c); return err }
func (c *countingHash) Digest() string { return hex.EncodeToString(c.h.Sum(nil)) }

// --- Atomic Top-Level JSONL Gzip Compression ---

type compressedFileDigest struct {
	sha256 string
	bytes  int64
}

func CompressTopLevelJSONL(dir string) error {
	_, err := compressTopLevelJSONLWithHashesMode(dir, true)
	return err
}

func compressTopLevelJSONLWithHashesMode(dir string, syncDisk bool) (map[string]compressedFileDigest, error) {
	fail := NewEvidenceError("evidence_flush_failed")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fail
	}
	digests := map[string]compressedFileDigest{}
	for _, e := range entries {
		name := e.Name()
		if name[0] == '.' || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		srcPath, e1 := LocalFile(dir, name)
		dstPath, e2 := LocalFile(dir, name+".gz")
		if err := firstErr(e1, e2); err != nil {
			return nil, err
		}
		info, err := os.Lstat(srcPath)
		if err != nil {
			return nil, fail
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, NewEvidenceError("unsafe_evidence_symlink")
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if _, stErr := os.Lstat(dstPath); stErr == nil {
			return nil, NewEvidenceError("mixed_evidence_layout")
		} else if !os.IsNotExist(stErr) {
			return nil, fail
		}
		d, err := compressFileAtomic(dir, srcPath, dstPath, syncDisk)
		if err != nil {
			return nil, err
		}
		digests[name+".gz"] = d
	}
	if len(digests) > 0 && syncDisk && syncDir(dir) != nil {
		return nil, fail
	}
	return digests, nil
}

func compressFileAtomic(dir, srcPath, dstPath string, syncDisk bool) (compressedFileDigest, error) {
	fail := NewEvidenceError("evidence_flush_failed")
	suffix, e1 := randomHex32()
	src, e2 := os.Open(srcPath)
	if firstErr(e1, e2) != nil {
		if src != nil {
			_ = src.Close()
		}
		return compressedFileDigest{}, fail
	}
	tmpPath := filepath.Join(dir, "."+suffix+".gz.tmp")
	tmp, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = src.Close()
		return compressedFileDigest{}, fail
	}
	bw := bufio.NewWriterSize(tmp, 64*1024)
	sink := &countingHash{w: bw, h: sha256.New()}
	gz := gzip.NewWriter(sink)
	gz.Header.ModTime, gz.Header.Name, gz.Header.OS = time.Time{}, "", 255
	_, copyErr := io.Copy(gz, src)
	err = errors.Join(copyErr, gz.Close(), bw.Flush())
	if err == nil && syncDisk {
		err = tmp.Sync()
	}
	if errors.Join(err, tmp.Close(), src.Close()) != nil || os.Rename(tmpPath, dstPath) != nil {
		_ = os.Remove(tmpPath)
		return compressedFileDigest{}, fail
	}
	if os.Remove(srcPath) != nil {
		return compressedFileDigest{}, fail
	}
	return compressedFileDigest{sink.Digest(), sink.size}, nil
}

// --- Streaming Cursor Tail ---

type Cursor struct{ Offset, Seq int64 }

type Record struct {
	Seq       int64           `json:"seq"`
	Phase     string          `json:"phase"`
	EventType string          `json:"event_type,omitempty"`
	Raw       json.RawMessage `json:"-"`
}

func Tail(path string, cursor Cursor) ([]Record, Cursor, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, cursor, err
	}
	defer f.Close()
	return tailReader(f, cursor)
}

func TailLog(dir, logicalName string, cursor Cursor) ([]Record, Cursor, error) {
	rc, _, err := OpenLog(dir, logicalName)
	if err != nil {
		return nil, cursor, err
	}
	records, next, readErr := tailReader(rc, cursor)
	return records, next, firstErr(readErr, rc.Close())
}

func tailReader(r io.Reader, cursor Cursor) ([]Record, Cursor, error) {
	if cursor.Offset < 0 || cursor.Seq < 0 {
		return nil, cursor, errors.New("negative cursor")
	}
	if cursor.Offset > 0 {
		var last [1]byte
		var err error
		if f, ok := r.(*os.File); ok {
			if info, sErr := f.Stat(); sErr != nil {
				return nil, cursor, sErr
			} else if info.Size() < cursor.Offset {
				return nil, cursor, ErrTruncated
			}
			if _, err = f.ReadAt(last[:], cursor.Offset-1); err == nil {
				_, err = f.Seek(cursor.Offset, io.SeekStart)
			}
		} else if _, err = io.CopyN(io.Discard, r, cursor.Offset-1); err == nil {
			_, err = io.ReadFull(r, last[:])
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, cursor, ErrTruncated
		}
		if err != nil {
			return nil, cursor, err
		}
		if last[0] != '\n' {
			return nil, cursor, errors.New("cursor is not at a line boundary")
		}
	}
	reader := bufio.NewReader(r)
	var records []Record
	for {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF {
			return records, cursor, nil
		}
		if err != nil {
			return records, cursor, err
		}
		trimmed := bytes.TrimSpace(line)
		var rec Record
		if !utf8.Valid(trimmed) || len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &rec) != nil {
			return records, cursor, fmt.Errorf("invalid JSONL at offset %d", cursor.Offset)
		}
		if rec.Seq <= cursor.Seq {
			return records, cursor, fmt.Errorf("non-increasing seq %d at offset %d", rec.Seq, cursor.Offset)
		}
		rec.Raw = append(json.RawMessage(nil), trimmed...)
		records = append(records, rec)
		cursor.Offset, cursor.Seq = cursor.Offset+int64(len(line)), rec.Seq
	}
}

// --- Layout v2 Identification ---

func IdentifyLayout(reads *TrialReads) (int, error) {
	entries, err := os.ReadDir(reads.root)
	if err != nil {
		return 0, NewEvidenceError("run_evidence_missing")
	}
	nameSet, manifestFiles := make(map[string]bool, len(entries)), mapAt(reads.manifest, "files")
	for _, e := range entries {
		nameSet[e.Name()] = true
	}
	for name := range manifestFiles {
		nameSet[name] = true
	}
	for name := range nameSet {
		if CanonicalLogName(name) == "requests.jsonl" {
			return 0, &UnsupportedFormatError{Artifact: "run.source", SavedVersion: name, SupportedLabels: []string{"current original evidence"}, Message: "unsupported_format"}
		}
		if strings.HasSuffix(name, ".jsonl.gz") && nameSet[strings.TrimSuffix(name, ".gz")] {
			return 0, NewEvidenceError("mixed_evidence_layout")
		}
	}
	declared := reads.manifest["evidence_layout_version"]
	unsupVer := func(v int) error {
		return &UnsupportedFormatError{Artifact: "run.evidence_layout_version", SavedVersion: v, SupportedVersions: []int{LayoutVersionV2}, Message: "unsupported_format"}
	}
	if nameSet["inputs.json"] {
		envMap, err := reads.jsonObj("inputs.json")
		if err != nil {
			return 0, err
		}
		ver, verOk := asInt64(envMap["evidence_layout_version"])
		if !verOk {
			return 0, NewEvidenceError("invalid_evidence_layout")
		}
		if decInt, decOk := asInt64(declared); reads.manifest != nil && (!decOk || decInt != ver) {
			return 0, NewEvidenceError("evidence_layout_conflict")
		}
		if ver != LayoutVersionV2 {
			return 0, unsupVer(int(ver))
		}
		if nameSet["run.json"] {
			return 0, NewEvidenceError("mixed_evidence_layout")
		}
		for reqFile := range BaseFiles {
			if _, ok := HasManifestFile(manifestFiles, reqFile); reads.manifest != nil && !ok {
				return 0, NewEvidenceError("incomplete_layout_manifest")
			}
		}
		return LayoutVersionV2, nil
	}
	if declared != nil {
		decInt, decOk := asInt64(declared)
		if !decOk {
			return 0, NewEvidenceError("invalid_evidence_layout")
		}
		if decInt != LayoutVersionV2 {
			return 0, unsupVer(int(decInt))
		}
		return 0, NewEvidenceError("evidence_layout_conflict")
	}
	if nameSet["observations.jsonl"] || nameSet["observations.jsonl.gz"] || nameSet["request-bodies.jsonl"] || nameSet["request-bodies.jsonl.gz"] {
		return 0, NewEvidenceError("mixed_evidence_layout")
	}
	if nameSet["run.json"] {
		return 0, unsupVer(1)
	}
	return 0, NewEvidenceError("run_evidence_missing")
}
