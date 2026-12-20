package transfer

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxPartMetaBytes = 16 * 1024

type partMeta struct {
	ContiguousBytes int64  `json:"contiguous_bytes"`
	TotalBytes      int64  `json:"total_bytes,omitempty"`
	ETag            string `json:"etag,omitempty"`
	IfRange         string `json:"if_range,omitempty"`
	ExpectedSHA256  string `json:"expected_sha256,omitempty"`
}

func partMetaPath(partPath string) string {
	return partPath + ".meta"
}

func isStrongETag(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return trimmed != "" && !strings.HasPrefix(trimmed, "W/") && !strings.HasPrefix(trimmed, "w/")
}

func isTruncateFileIOError(err error) bool {
	var fio *FileIOError
	for err != nil {
		if errors.As(err, &fio) {
			if fio.Op == "truncate" {
				return true
			}
			err = fio.Err
			continue
		}
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, sub := range joined.Unwrap() {
				if isTruncateFileIOError(sub) {
					return true
				}
			}
		}
		return false
	}
	return false
}

func loadPartMeta(partPath string) (partMeta, bool) {
	f, err := os.Open(partMetaPath(partPath))
	if err != nil {
		return partMeta{}, false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxPartMetaBytes+1))
	if err != nil || len(raw) > maxPartMetaBytes {
		return partMeta{}, false
	}
	var meta partMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return partMeta{}, false
	}
	if meta.ContiguousBytes < 0 || meta.TotalBytes < 0 {
		return partMeta{}, false
	}
	return meta, true
}

func savePartMeta(partPath string, meta partMeta) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	target := partMetaPath(partPath)
	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath, cleanup := tmp.Name(), true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func removePartMeta(partPath string) {
	_ = os.Remove(partMetaPath(partPath))
}
