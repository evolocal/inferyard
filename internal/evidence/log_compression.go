package evidence

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// CompressTopLevelJSONL compresses every regular top-level *.jsonl file in dir into a
// deterministic <name>.gz archive using atomic write-then-rename and removes each original
// uncompressed file only after its compressed replacement is durably renamed into place.
func CompressTopLevelJSONL(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return NewEvidenceError("evidence_flush_failed")
	}
	sort.Slice(entries, func(a, b int) bool { return entries[a].Name() < entries[b].Name() })

	type compressionJob struct {
		srcPath string
		dstPath string
	}
	jobs := make([]compressionJob, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		srcPath, err := LocalFile(dir, name)
		if err != nil {
			return err
		}
		info, err := os.Lstat(srcPath)
		if err != nil {
			return NewEvidenceError("evidence_flush_failed")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return NewEvidenceError("unsafe_evidence_symlink")
		}
		if !info.Mode().IsRegular() {
			continue
		}
		dstPath, err := LocalFile(dir, name+".gz")
		if err != nil {
			return err
		}
		if _, statErr := os.Lstat(dstPath); statErr == nil {
			return NewEvidenceError("mixed_evidence_layout")
		} else if !os.IsNotExist(statErr) {
			return NewEvidenceError("evidence_flush_failed")
		}
		jobs = append(jobs, compressionJob{srcPath: srcPath, dstPath: dstPath})
	}

	for _, job := range jobs {
		if err := compressFileAtomic(dir, job.srcPath, job.dstPath); err != nil {
			return err
		}
	}
	if len(jobs) > 0 {
		if err := syncDir(dir); err != nil {
			return NewEvidenceError("evidence_flush_failed")
		}
	}
	return nil
}

func compressFileAtomic(dir, srcPath, dstPath string) error {
	suffix, err := randomHex32()
	if err != nil {
		return NewEvidenceError("evidence_flush_failed")
	}
	tmpPath := filepath.Join(dir, "."+suffix+".gz.tmp")
	src, err := os.Open(srcPath)
	if err != nil {
		return NewEvidenceError("evidence_flush_failed")
	}
	srcClosed := false
	defer func() {
		if !srcClosed {
			_ = src.Close()
		}
	}()

	tmp, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return NewEvidenceError("evidence_flush_failed")
	}
	cleanup := true
	tmpClosed := false
	defer func() {
		if !tmpClosed {
			_ = tmp.Close()
		}
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	gz, err := gzip.NewWriterLevel(tmp, gzip.DefaultCompression)
	if err != nil {
		return NewEvidenceError("evidence_flush_failed")
	}
	gz.Header.ModTime = time.Time{}
	gz.Header.Name = ""
	gz.Header.OS = 255

	if _, err := io.Copy(gz, src); err != nil {
		_ = gz.Close()
		return NewEvidenceError("evidence_flush_failed")
	}
	if err := gz.Close(); err != nil {
		return NewEvidenceError("evidence_flush_failed")
	}
	if err := tmp.Sync(); err != nil {
		return NewEvidenceError("evidence_flush_failed")
	}
	if err := tmp.Close(); err != nil {
		tmpClosed = true
		return NewEvidenceError("evidence_flush_failed")
	}
	tmpClosed = true

	if err := src.Close(); err != nil {
		srcClosed = true
		return NewEvidenceError("evidence_flush_failed")
	}
	srcClosed = true

	if err := os.Rename(tmpPath, dstPath); err != nil {
		return NewEvidenceError("evidence_flush_failed")
	}
	cleanup = false

	if err := os.Remove(srcPath); err != nil {
		return NewEvidenceError("evidence_flush_failed")
	}
	return nil
}
