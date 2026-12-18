package config

import (
	"container/list"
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

type fileHashLRUEntry struct {
	key    fileHashCacheKey
	digest string
}

type fileHashLRU struct {
	mu      sync.Mutex
	limit   int
	entries map[fileHashCacheKey]*list.Element
	order   *list.List
}

func newFileHashLRU(limit int) *fileHashLRU {
	if limit <= 0 {
		limit = fileHashCacheLimit
	}
	return &fileHashLRU{
		limit:   limit,
		entries: make(map[fileHashCacheKey]*list.Element, limit),
		order:   list.New(),
	}
}

func (c *fileHashLRU) get(key fileHashCacheKey) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return "", false
	}
	c.order.MoveToFront(el)
	return el.Value.(*fileHashLRUEntry).digest, true
}

func (c *fileHashLRU) put(key fileHashCacheKey, digest string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		el.Value.(*fileHashLRUEntry).digest = digest
		c.order.MoveToFront(el)
		return
	}
	el := c.order.PushFront(&fileHashLRUEntry{key: key, digest: digest})
	c.entries[key] = el
	for c.order.Len() > c.limit {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		c.order.Remove(oldest)
		delete(c.entries, oldest.Value.(*fileHashLRUEntry).key)
	}
}

func (c *fileHashLRU) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

var fileHashCache = newFileHashLRU(fileHashCacheLimit)

// HashFileCached computes or reuses a stat-validated SHA-256 identity for targetPath.
// Cache entries are stored in a bounded LRU keyed by (resolvedPath, device, inode, size, mtimeNS)
// so any file modification, replacement, or metadata drift misses and re-hashes with full pre/post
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
		if digest, ok := fileHashCache.get(key); ok {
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
		fileHashCache.put(storeKey, id.SHA256)
	}
	if expected != "" && id.SHA256 != expected {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_hash_mismatch"}
	}
	return id, nil
}
