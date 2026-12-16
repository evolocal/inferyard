package config

import (
	"context"
	"os"
	"sync"

	"inferyard/internal/evidence"
)

const fileHashCacheLimit = 256

type fileHashCacheKey struct {
	resolved string
	device   uint64
	inode    uint64
	size     int64
	mtimeNS  int64
}

var (
	fileHashCacheMu sync.Mutex
	fileHashCache   = map[fileHashCacheKey]string{}
)

// HashFileCached computes or reuses a stat-validated SHA-256 identity for targetPath.
// Cache entries are keyed by (resolvedPath, device, inode, size, mtimeNS) so any file
// modification, replacement, or metadata drift misses and re-hashes with full pre/post
// fstat TOCTOU checks via HashFile.
func HashFileCached(ctx context.Context, targetPath string, expected string) (FileIdentity, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return FileIdentity{}, err
		}
	}
	resolved, err := evidence.ResolvePathStrict(targetPath)
	if err != nil {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	if !info.Mode().IsRegular() {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_not_regular_file"}
	}
	dev, ino, hasID := pathDevIno(resolved, info)
	key := fileHashCacheKey{
		resolved: resolved,
		device:   dev,
		inode:    ino,
		size:     info.Size(),
		mtimeNS:  info.ModTime().UnixNano(),
	}
	if hasID && ino != 0 {
		fileHashCacheMu.Lock()
		digest, ok := fileHashCache[key]
		fileHashCacheMu.Unlock()
		if ok {
			if expected != "" && digest != expected {
				return FileIdentity{}, &evidence.PreflightError{Code: "identity_hash_mismatch"}
			}
			return FileIdentity{
				Path:    resolved,
				SHA256:  digest,
				Size:    key.size,
				Device:  dev,
				Inode:   ino,
				MtimeNS: key.mtimeNS,
			}, nil
		}
	}

	id, err := HashFile(ctx, resolved, "")
	if err != nil {
		return FileIdentity{}, err
	}
	if id.Inode != 0 {
		storeKey := fileHashCacheKey{
			resolved: id.Path,
			device:   id.Device,
			inode:    id.Inode,
			size:     id.Size,
			mtimeNS:  id.MtimeNS,
		}
		fileHashCacheMu.Lock()
		if len(fileHashCache) >= fileHashCacheLimit {
			clear(fileHashCache)
		}
		fileHashCache[storeKey] = id.SHA256
		fileHashCacheMu.Unlock()
	}
	if expected != "" && id.SHA256 != expected {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_hash_mismatch"}
	}
	return id, nil
}
