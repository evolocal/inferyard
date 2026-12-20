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
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	compressMaxConcurrency = 4
	compressBufSize        = 64 * 1024
)

type compressedFileDigest struct {
	sha256 string
	bytes  int64
}

type countingHashWriter struct {
	dst    io.Writer
	hasher hash.Hash
	n      int64
}

func (w *countingHashWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if n > 0 {
		w.n += int64(n)
		_, _ = w.hasher.Write(p[:n])
	}
	return n, err
}

// CompressTopLevelJSONL compresses every regular top-level *.jsonl file in dir into a
// deterministic <name>.gz archive using atomic write-then-rename and removes each original
// uncompressed file only after its compressed replacement is durably renamed into place.
func CompressTopLevelJSONL(dir string) error {
	_, err := compressTopLevelJSONLWithHashes(dir)
	return err
}

func compressTopLevelJSONLWithHashes(dir string) (map[string]compressedFileDigest, error) {
	return compressTopLevelJSONLWithHashesMode(dir, true)
}

func compressTopLevelJSONLWithHashesMode(dir string, syncDisk bool) (map[string]compressedFileDigest, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, NewEvidenceError("evidence_flush_failed")
	}
	sort.Slice(entries, func(a, b int) bool { return entries[a].Name() < entries[b].Name() })

	type compressionJob struct {
		dstName string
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
			return nil, err
		}
		info, err := os.Lstat(srcPath)
		if err != nil {
			return nil, NewEvidenceError("evidence_flush_failed")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, NewEvidenceError("unsafe_evidence_symlink")
		}
		if !info.Mode().IsRegular() {
			continue
		}
		dstName := name + ".gz"
		dstPath, err := LocalFile(dir, dstName)
		if err != nil {
			return nil, err
		}
		if _, statErr := os.Lstat(dstPath); statErr == nil {
			return nil, NewEvidenceError("mixed_evidence_layout")
		} else if !os.IsNotExist(statErr) {
			return nil, NewEvidenceError("evidence_flush_failed")
		}
		jobs = append(jobs, compressionJob{dstName: dstName, srcPath: srcPath, dstPath: dstPath})
	}
	if len(jobs) == 0 {
		return nil, nil
	}

	type compressionResult struct {
		digest compressedFileDigest
		err    error
	}
	results := make([]compressionResult, len(jobs))
	workers := min(compressMaxConcurrency, len(jobs))
	if workers == 1 {
		digest, err := compressFileAtomic(dir, jobs[0].srcPath, jobs[0].dstPath, syncDisk)
		results[0] = compressionResult{digest: digest, err: err}
	} else {
		jobCh := make(chan int, len(jobs))
		for i := range jobs {
			jobCh <- i
		}
		close(jobCh)
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobCh {
					job := jobs[idx]
					digest, err := compressFileAtomic(dir, job.srcPath, job.dstPath, syncDisk)
					results[idx] = compressionResult{digest: digest, err: err}
				}
			}()
		}
		wg.Wait()
	}

	digests := make(map[string]compressedFileDigest, len(jobs))
	for i, res := range results {
		if res.err != nil {
			return nil, res.err
		}
		digests[jobs[i].dstName] = res.digest
	}
	if syncDisk {
		if err := syncDir(dir); err != nil {
			return nil, NewEvidenceError("evidence_flush_failed")
		}
	}
	return digests, nil
}

func compressFileAtomic(dir, srcPath, dstPath string, syncDisk bool) (compressedFileDigest, error) {
	suffix, err := randomHex32()
	if err != nil {
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
	}
	tmpPath := filepath.Join(dir, "."+suffix+".gz.tmp")
	src, err := os.Open(srcPath)
	if err != nil {
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
	}
	srcClosed := false
	defer func() {
		if !srcClosed {
			_ = src.Close()
		}
	}()

	tmp, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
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

	bw := bufio.NewWriterSize(tmp, compressBufSize)
	hasher := sha256.New()
	sink := &countingHashWriter{dst: bw, hasher: hasher}

	gz, err := gzip.NewWriterLevel(sink, gzip.DefaultCompression)
	if err != nil {
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
	}
	gz.Header.ModTime = time.Time{}
	gz.Header.Name = ""
	gz.Header.OS = 255

	if _, err := io.Copy(gz, src); err != nil {
		_ = gz.Close()
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
	}
	if err := gz.Close(); err != nil {
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
	}
	if err := bw.Flush(); err != nil {
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
	}
	if syncDisk {
		if err := tmp.Sync(); err != nil {
			return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
		}
	}
	if err := tmp.Close(); err != nil {
		tmpClosed = true
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
	}
	tmpClosed = true

	if err := src.Close(); err != nil {
		srcClosed = true
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
	}
	srcClosed = true

	if err := os.Rename(tmpPath, dstPath); err != nil {
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
	}
	cleanup = false

	if err := os.Remove(srcPath); err != nil {
		return compressedFileDigest{}, NewEvidenceError("evidence_flush_failed")
	}
	return compressedFileDigest{
		sha256: hex.EncodeToString(hasher.Sum(nil)),
		bytes:  sink.n,
	}, nil
}
