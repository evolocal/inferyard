package catalog

import (
	"maps"
	"os"
	"path/filepath"
	"sync"
)

const maxBundleCacheEntries = 8

type bundleFileCacheEntry struct {
	size      int64
	modTimeNs int64
	catalog   RawCatalog
	evidence  map[string][]RawEvidence
}

var (
	bundleFileCacheMu sync.RWMutex
	bundleFileCache   = make(map[string]bundleFileCacheEntry, 4)
)

// loadBundleFileCached caches validated catalog bundles by (cleanPath, size, mtime).
// Returned slices and nested pointers are treated as read-only by callers; copy before mutating.
func loadBundleFileCached(path string) (*RawCatalog, map[string][]RawEvidence, error) {
	info, statErr := os.Stat(path)
	if statErr == nil && info.Mode().IsRegular() {
		cleanPath := filepath.Clean(path)
		size, modNs := info.Size(), info.ModTime().UnixNano()
		bundleFileCacheMu.RLock()
		entry, hit := bundleFileCache[cleanPath]
		bundleFileCacheMu.RUnlock()
		if hit && entry.size == size && entry.modTimeNs == modNs {
			catCopy := entry.catalog
			return &catCopy, maps.Clone(entry.evidence), nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		doc, evMap, err := ParseBundle(raw)
		if err != nil {
			return nil, nil, err
		}
		bundleFileCacheMu.Lock()
		if len(bundleFileCache) >= maxBundleCacheEntries {
			clear(bundleFileCache)
		}
		bundleFileCache[cleanPath] = bundleFileCacheEntry{
			size:      size,
			modTimeNs: modNs,
			catalog:   *doc,
			evidence:  maps.Clone(evMap),
		}
		bundleFileCacheMu.Unlock()
		return doc, evMap, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return ParseBundle(raw)
}
