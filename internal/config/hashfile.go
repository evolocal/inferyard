package config

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"sync"

	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

// FileIdentity mirrors platforms/identity.py:FileIdentity.
type FileIdentity struct {
	Path    string
	SHA256  string
	Size    int64
	Device  uint64
	Inode   uint64
	MtimeNS int64
}

// Unchanged checks whether the file at Path still has identical stat metadata.
func (f FileIdentity) Unchanged() bool {
	info, err := os.Stat(f.Path)
	if err != nil {
		return false
	}
	dev, ino, ok := pathDevIno(f.Path, info)
	return ok && dev == f.Device && ino == f.Inode && info.Size() == f.Size && info.ModTime().UnixNano() == f.MtimeNS
}

// HashFile mirrors platforms/identity.py:hash_file with pre/post fstat TOCTOU checks.
func HashFile(ctx context.Context, targetPath, expected string) (FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return FileIdentity{}, ctx.Err()
	}
	f, err := os.Open(targetPath)
	if err != nil {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	if !before.Mode().IsRegular() {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_not_regular_file"}
	}
	beforeDev, beforeIno, okBefore := fileDevIno(f, before)
	if !okBefore {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	h := sha256.New()
	if _, rErr := fileio.CopyHashFile(ctx, h, f, before.Size()); rErr != nil {
		if ctx != nil && ctx.Err() != nil && errors.Is(rErr, ctx.Err()) {
			return FileIdentity{}, rErr
		}
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	after, err := f.Stat()
	if err != nil {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	afterDev, afterIno, okAfter := fileDevIno(f, after)
	resolved, rErr := resolvePath(targetPath)
	if !okAfter || rErr != nil {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	digest := hex.EncodeToString(h.Sum(nil))
	result := FileIdentity{Path: resolved, SHA256: digest, Size: after.Size(), Device: afterDev, Inode: afterIno, MtimeNS: after.ModTime().UnixNano()}
	if before.Size() != after.Size() || before.ModTime().UnixNano() != after.ModTime().UnixNano() || beforeDev != afterDev || beforeIno != afterIno || !result.Unchanged() {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_changed_during_hash"}
	}
	if expected != "" && digest != expected {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_hash_mismatch"}
	}
	return result, nil
}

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
	return &fileHashLRU{limit: limit, entries: make(map[fileHashCacheKey]*list.Element, limit), order: list.New()}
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
	c.entries[key] = c.order.PushFront(&fileHashLRUEntry{key: key, digest: digest})
	for c.order.Len() > c.limit {
		oldest := c.order.Back()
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
func HashFileCached(ctx context.Context, targetPath, expected string) (FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return FileIdentity{}, ctx.Err()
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
	key := fileHashCacheKey{resolved: resolved, device: dev, inode: ino, size: info.Size(), mtimeNS: info.ModTime().UnixNano()}
	if hasID && ino != 0 {
		if digest, ok := fileHashCache.get(key); ok {
			if expected != "" && digest != expected {
				return FileIdentity{}, &evidence.PreflightError{Code: "identity_hash_mismatch"}
			}
			return FileIdentity{Path: resolved, SHA256: digest, Size: key.size, Device: dev, Inode: ino, MtimeNS: key.mtimeNS}, nil
		}
	}
	id, err := HashFile(ctx, resolved, "")
	if err != nil {
		return FileIdentity{}, err
	}
	if id.Inode != 0 {
		fileHashCache.put(fileHashCacheKey{resolved: id.Path, device: id.Device, inode: id.Inode, size: id.Size, mtimeNS: id.MtimeNS}, id.SHA256)
	}
	if expected != "" && id.SHA256 != expected {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_hash_mismatch"}
	}
	return id, nil
}
