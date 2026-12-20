package evidence

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
)

// TrialSealOptions provides optional manifest metadata when sealing a TrialJournal.
type TrialSealOptions struct {
	EngineObservation map[string]any
	Extra             map[string]any
}

// Seal flushes, fsyncs, and closes all open JSONL files, hashes every written file in the
// Layout v2 run directory, and atomically writes & fsyncs manifest.json before fsyncing
// the run directory. It never writes v1 files (run.json, summary.json, records.jsonl).
func (j *TrialJournal) Seal(sealOpts TrialSealOptions) (map[string]any, error) {
	j.mu.Lock()
	defer j.mu.Unlock()

	if err := j.ensureWritableLocked(); err != nil {
		return nil, err
	}
	if err := j.flushLocked(true); err != nil {
		return nil, err
	}
	if err := j.closeLogsLocked(); err != nil {
		j.writeErr = NewEvidenceError("evidence_flush_failed")
		return nil, j.writeErr
	}
	precomputed, err := compressTopLevelJSONLWithHashesMode(j.dir, !j.skipSync)
	if err != nil {
		j.writeErr = err
		return nil, err
	}
	files, err := hashRunFilesWithPrecomputed(j.dir, precomputed)
	if err != nil {
		j.writeErr = err
		return nil, err
	}

	manifest := map[string]any{}
	for k, v := range sealOpts.Extra {
		manifest[k] = deepCopyValue(v)
	}
	if sealOpts.EngineObservation != nil {
		manifest["engine_observation"] = deepCopyMap(sealOpts.EngineObservation)
	}
	manifest["schema_version"] = SchemaVersion
	manifest["evidence_layout_version"] = LayoutVersionV2
	manifest["run_id"] = j.runID
	manifest["sealed"] = true
	manifest["files"] = files
	manifest["experiment_id"] = j.experimentID
	manifest["trial_id"] = j.trialID
	manifest["kind"] = j.kind
	manifest["execution_mode"] = j.executionMode
	manifest["origin"] = "measured"

	cleaned := cleanMap(j.redactor, manifest)
	if err := ValidateManifestDocument(cleaned); err != nil {
		j.writeErr = NewEvidenceError("invalid_manifest")
		return nil, j.writeErr
	}
	raw, err := canonicaljson.MarshalCompact(cleaned)
	if err != nil {
		j.writeErr = NewEvidenceError("invalid_manifest")
		return nil, j.writeErr
	}
	manifestPath, err := LocalFile(j.dir, "manifest.json")
	if err != nil {
		j.writeErr = err
		return nil, err
	}
	if err := atomicBytesWithOptions(manifestPath, raw, false, !j.skipSync); err != nil {
		j.writeErr = err
		return nil, err
	}
	if !j.skipSync {
		if err := syncDir(j.dir); err != nil {
			j.writeErr = NewEvidenceError("evidence_flush_failed")
			return nil, j.writeErr
		}
	}
	j.sealed = true
	return deepCopyMap(cleaned), nil
}

func hashRunFiles(dir string) (map[string]any, error) {
	return hashRunFilesWithPrecomputed(dir, nil)
}

func hashRunFilesWithPrecomputed(dir string, precomputed map[string]compressedFileDigest) (map[string]any, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, NewEvidenceError("evidence_flush_failed")
	}
	sort.Slice(entries, func(a, b int) bool { return entries[a].Name() < entries[b].Name() })
	files := make(map[string]any, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if name == "manifest.json" || strings.HasPrefix(name, ".") {
			continue
		}
		fullPath, err := LocalFile(dir, name)
		if err != nil {
			return nil, err
		}
		info, err := os.Lstat(fullPath)
		if err != nil {
			return nil, NewEvidenceError("evidence_flush_failed")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, NewEvidenceError("unsafe_evidence_symlink")
		}
		if !info.Mode().IsRegular() {
			continue
		}
		var sha string
		var size int64
		if digest, ok := precomputed[name]; ok && digest.bytes == info.Size() {
			sha, size = digest.sha256, digest.bytes
		} else {
			sha, size, err = SHA256File(fullPath)
			if err != nil {
				return nil, NewEvidenceError("evidence_flush_failed")
			}
		}
		files[name] = map[string]any{
			"sha256":  sha,
			"bytes":   size,
			"derived": name == "summary.json" || name == "report.html" || CanonicalLogName(name) == "requests.jsonl",
		}
	}
	return files, nil
}

func (j *TrialJournal) openLogsLocked(names []string) error {
	if err := j.ensureWritableLocked(); err != nil {
		return err
	}
	for _, name := range names {
		p, err := LocalFile(j.dir, name)
		if err != nil {
			j.writeErr = err
			return err
		}
		f, err := openLogExclusive(p)
		if err != nil {
			j.writeErr = NewEvidenceError("evidence_append_failed")
			return j.writeErr
		}
		j.logs[name] = &logStream{
			file: f,
			buf:  bufio.NewWriterSize(f, journalLogBufferSize),
		}
		j.pendingSync[name] = true
	}
	if err := syncDir(j.dir); err != nil {
		j.writeErr = NewEvidenceError("evidence_append_failed")
		return j.writeErr
	}
	return nil
}

func (j *TrialJournal) appendEncodedLocked(name string, content []byte, sync bool) error {
	if err := j.ensureWritableLocked(); err != nil {
		return err
	}
	ls, ok := j.logs[name]
	if !ok || ls == nil || ls.file == nil {
		j.writeErr = NewEvidenceError("evidence_append_failed")
		return j.writeErr
	}
	if _, err := ls.buf.Write(content); err != nil {
		j.writeErr = NewEvidenceError("evidence_append_failed")
		return j.writeErr
	}
	j.pendingSync[name] = true
	if sync {
		return j.flushLocked(true)
	}
	return j.flushDueLocked()
}

func (j *TrialJournal) flushDueLocked() error {
	if j.monotonicNSLocked()-j.lastFlushNS >= j.flushInterval.Nanoseconds() {
		return j.flushLocked(true)
	}
	return nil
}

func (j *TrialJournal) flushLocked(sync bool) error {
	if err := j.ensureWritableLocked(); err != nil {
		return err
	}
	for name, ls := range j.logs {
		if !j.pendingSync[name] || ls == nil || ls.file == nil {
			continue
		}
		if ls.buf != nil && ls.buf.Buffered() > 0 {
			if err := ls.buf.Flush(); err != nil {
				j.writeErr = NewEvidenceError("evidence_flush_failed")
				return j.writeErr
			}
		}
		if sync {
			if err := j.syncFileFn(ls.file); err != nil {
				j.writeErr = NewEvidenceError("evidence_flush_failed")
				return j.writeErr
			}
			delete(j.pendingSync, name)
		}
	}
	j.lastFlushNS = j.monotonicNSLocked()
	return nil
}

func (j *TrialJournal) closeLogsLocked() error {
	var firstErr error
	for name, ls := range j.logs {
		if ls == nil || ls.file == nil {
			continue
		}
		if j.writeErr == nil && ls.buf != nil && ls.buf.Buffered() > 0 {
			if err := ls.buf.Flush(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if err := ls.file.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		j.logs[name] = nil
	}
	j.closed = true
	return firstErr
}

func redactorActive(r JournalRedactor) bool {
	if r == nil {
		return false
	}
	if sc, ok := r.(interface{ HasSecrets() bool }); ok {
		return sc.HasSecrets()
	}
	return true
}

func cleanValue(r JournalRedactor, v any) any {
	if !redactorActive(r) {
		return v
	}
	return r.Clean(v)
}

func cleanMap(r JournalRedactor, m map[string]any) map[string]any {
	if m == nil || !redactorActive(r) {
		return m
	}
	if cleaned, ok := asMap(r.Clean(m)); ok {
		return cleaned
	}
	return m
}

func openLogExclusive(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	df, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := df.Sync()
	closeErr := df.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func randomHex32() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func generateRunID(now time.Time) (string, error) {
	suffix, err := randomHex32()
	if err != nil {
		return "", err
	}
	return now.UTC().Format("20060102T150405Z-") + suffix, nil
}

func formatUTC(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000+00:00")
}

func isValidRunID(id string) bool {
	if !isIdentifier(id) || id == "." || id == ".." {
		return false
	}
	if strings.ContainsAny(id, `/\`) || strings.ContainsRune(id, '\x00') {
		return false
	}
	return filepath.Base(id) == id
}
