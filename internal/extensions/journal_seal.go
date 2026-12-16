package extensions

import (
	"os"
	"sort"
	"strings"
	"time"

	"inferyard/internal/evidence"
)

// Flush flushes and optionally fsyncs all pending logs.
func (j *ExtensionJournal) Flush(syncNow bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.flushLocked(syncNow)
}

// FlushDue implements platforms.TrialSamplerSink, fsyncing when >= 500ms elapsed.
func (j *ExtensionJournal) FlushDue() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ensureWritableLocked(); err != nil {
		return err
	}
	return j.flushDueLocked()
}

func (j *ExtensionJournal) flushDueLocked() error {
	if j.clockNS()-j.lastFlushNS >= int64(500*time.Millisecond) {
		return j.flushLocked(true)
	}
	return nil
}

func (j *ExtensionJournal) flushLocked(syncNow bool) error {
	if err := j.ensureWritableLocked(); err != nil {
		return err
	}
	if syncNow {
		for name, f := range j.logs {
			if !j.pendingSync[name] || f == nil {
				continue
			}
			if err := f.Sync(); err != nil {
				j.writeErr = evidence.NewEvidenceError("evidence_flush_failed")
				return j.writeErr
			}
			delete(j.pendingSync, name)
		}
	}
	j.lastFlushNS = j.clockNS()
	return nil
}

// Seal flushes and closes logs, compresses top-level JSONL files, hashes every top-level regular file,
// validates and publishes manifest.json.
func (j *ExtensionJournal) Seal(extra map[string]any) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.flushLocked(true); err != nil {
		return err
	}
	if err := j.closeLogHandlesLocked(); err != nil {
		j.closed = true
		j.writeErr = evidence.NewEvidenceError("evidence_flush_failed")
		return j.writeErr
	}
	if err := evidence.CompressTopLevelJSONL(j.path); err != nil {
		j.closed = true
		j.writeErr = err
		return err
	}
	entries, err := os.ReadDir(j.path)
	if err != nil {
		j.closed = true
		return evidence.NewEvidenceError("evidence_flush_failed")
	}
	sort.Slice(entries, func(a, b int) bool { return entries[a].Name() < entries[b].Name() })
	files := make(map[string]any, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if name == "manifest.json" || strings.HasPrefix(name, ".") {
			continue
		}
		full, lErr := evidence.LocalFile(j.path, name)
		if lErr != nil {
			j.closed = true
			return lErr
		}
		info, sErr := os.Lstat(full)
		if sErr != nil {
			j.closed = true
			return evidence.NewEvidenceError("evidence_flush_failed")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			j.closed = true
			return evidence.NewEvidenceError("unsafe_evidence_symlink")
		}
		if !info.Mode().IsRegular() {
			continue
		}
		sha, size, hErr := evidence.SHA256File(full)
		if hErr != nil {
			j.closed = true
			return evidence.NewEvidenceError("evidence_flush_failed")
		}
		files[name] = map[string]any{
			"sha256":  sha,
			"bytes":   size,
			"derived": name == "summary.json" || name == "report.html" || evidence.CanonicalLogName(name) == "requests.jsonl",
		}
	}
	manifest := map[string]any{}
	for k, v := range extra {
		manifest[k] = deepCopyAny(v)
	}
	manifest["schema_version"] = int64(evidence.SchemaVersion)
	manifest["run_id"] = j.runID
	manifest["sealed"] = true
	manifest["files"] = files
	if err := evidence.ValidateManifestDocument(manifest); err != nil {
		j.closed = true
		return err
	}
	if err := j.snapshotLocked("manifest.json", manifest); err != nil {
		j.closed = true
		return err
	}
	j.sealed = true
	j.closed = true
	return nil
}

func (j *ExtensionJournal) closeLogHandlesLocked() error {
	var firstCloseErr error
	for name, f := range j.logs {
		if f == nil {
			continue
		}
		if err := f.Close(); err != nil && firstCloseErr == nil {
			firstCloseErr = err
		}
		j.logs[name] = nil
	}
	return firstCloseErr
}

// Close flushes (if unsealed and unwounded) and closes every open log handle.
func (j *ExtensionJournal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil
	}
	failed := j.writeErr != nil
	var flushErr error
	if !failed && !j.sealed {
		flushErr = j.flushLocked(true)
	}
	var firstCloseErr error
	for name, f := range j.logs {
		if f == nil {
			continue
		}
		if err := f.Close(); err != nil && firstCloseErr == nil {
			firstCloseErr = err
		}
		j.logs[name] = nil
	}
	j.closed = true
	if flushErr != nil && !failed {
		return flushErr
	}
	if firstCloseErr != nil && !failed {
		j.writeErr = evidence.NewEvidenceError("evidence_flush_failed")
		return j.writeErr
	}
	return nil
}
