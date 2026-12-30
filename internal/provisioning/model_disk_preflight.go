package provisioning

import (
	"fmt"
	"path/filepath"

	"inferyard/internal/catalog"
	"inferyard/internal/platforms"
)

func dlErr(reason, stage, cause string) *PreparationError {
	return NewPrepError(reason, 2, FailureDetails(stage, cause))
}

func diskErr(err error) *PreparationError {
	p := NewPrepError("io_error", 4, FailureDetails("disk_write", classifyOSError(err)))
	p.Err = err
	return p
}

func knownBundleSizeBytes(items []stagedBundleItem, expectedSize *int64) int64 {
	var sum int64
	allKnown := len(items) > 0
	for _, it := range items {
		if it.expectedSize == nil || *it.expectedSize <= 0 {
			allKnown = false
			break
		}
		sum += *it.expectedSize
	}
	if allKnown && sum > 0 {
		return sum
	}
	if expectedSize != nil && *expectedSize > 0 {
		return *expectedSize
	}
	return 0
}

func checkModelDiskSpace(targetDir string, sizeBytes int64, diskFreeFn func(string) (int64, error)) error {
	if sizeBytes <= 0 {
		return nil
	}
	minDisk := catalog.DefaultMinDiskBytes(sizeBytes)
	if minDisk <= 0 {
		return nil
	}
	fn := diskFreeFn
	if fn == nil {
		fn = platforms.DiskFreeBytes
	}
	freeBytes, err := fn(targetDir)
	if err != nil || freeBytes < 0 {
		return nil
	}
	if freeBytes < minDisk {
		return NewPrepError("insufficient_disk_space", 2, map[string]any{
			"stage":           "preflight",
			"failure_cause":   "insufficient_disk_space",
			"required_bytes":  minDisk,
			"available_bytes": freeBytes,
			"model_bytes":     sizeBytes,
			"message":         fmt.Sprintf("insufficient disk space: need %d bytes, available %d bytes", minDisk, freeBytes),
		})
	}
	return nil
}

func checkDownloadHeaderDiskSpace(opts downloadFileOpts, remoteSize *int64) error {
	if !opts.EnforceMinDisk || remoteSize == nil || *remoteSize <= 0 {
		return nil
	}
	return checkModelDiskSpace(filepath.Dir(opts.DestPath), *remoteSize, opts.DiskFreeFn)
}
