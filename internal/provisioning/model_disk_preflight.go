package provisioning

import (
	"fmt"
	"os"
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

func existingResumePartBytes(outDir string, items []stagedBundleItem, fallbackExpected *int64) int64 {
	var sum int64
	for _, it := range items {
		if it.partName == "" {
			continue
		}
		info, err := os.Lstat(filepath.Join(outDir, it.partName))
		if err != nil || isSymlinkOrNonRegular(info) || info.Size() <= 0 {
			continue
		}
		sz := info.Size()
		exp := it.expectedSize
		if exp == nil && len(items) == 1 {
			exp = fallbackExpected
		}
		if exp != nil && *exp > 0 && sz > *exp {
			continue
		}
		sum += sz
	}
	return sum
}

func requiredModelDiskBytes(totalBytes, existingOffset int64) int64 {
	if totalBytes <= 0 {
		return 0
	}
	if existingOffset <= 0 {
		return catalog.DefaultMinDiskBytes(totalBytes)
	}
	if existingOffset >= totalBytes {
		return 0
	}
	return catalog.DefaultMinDiskBytes(totalBytes - existingOffset)
}

func checkModelDiskSpaceWithOffset(targetDir string, sizeBytes, existingOffset int64, diskFreeFn func(string) (int64, error)) error {
	minDisk := requiredModelDiskBytes(sizeBytes, existingOffset)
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

func checkModelDiskSpace(targetDir string, sizeBytes int64, diskFreeFn func(string) (int64, error)) error {
	return checkModelDiskSpaceWithOffset(targetDir, sizeBytes, 0, diskFreeFn)
}

func checkDownloadHeaderDiskSpace(opts downloadFileOpts, remoteSize *int64, existingOffset int64) error {
	if !opts.EnforceMinDisk || remoteSize == nil || *remoteSize <= 0 {
		return nil
	}
	offset := int64(0)
	if opts.Resume && existingOffset > 0 && existingOffset <= *remoteSize {
		offset = existingOffset
	}
	return checkModelDiskSpaceWithOffset(filepath.Dir(opts.DestPath), *remoteSize, offset, opts.DiskFreeFn)
}
