package platforms

import (
	"context"
	"os"
	"sync"

	"inferyard/internal/config"
)

const (
	ggufMetaCacheLimit   = 512
	ggufMetaCacheVersion = 3
)

type ggufMetaCacheKey struct {
	version int
	path    string
	size    int64
	modTime int64
}

type ggufMetaCacheValue struct {
	meta        map[string]any
	tensorCount int64
	hasTensor   bool
	err         error
}

type ggufMetaInflight struct {
	done chan struct{}
	val  ggufMetaCacheValue
}

var (
	ggufMetaCacheMu       sync.Mutex
	ggufMetaCache         = map[ggufMetaCacheKey]ggufMetaCacheValue{}
	ggufMetaCacheInflight = map[ggufMetaCacheKey]*ggufMetaInflight{}
)

// readCachedGGUFMetadata returns stat-validated GGUF metadata and tensor count,
// deduplicating concurrent reads of the same file (e.g. InspectDevice + ScanAssets).
func readCachedGGUFMetadata(path, resolved string, info os.FileInfo) (map[string]any, int64, bool, error) {
	keyPath := resolved
	if keyPath == "" {
		keyPath = path
	}
	key := ggufMetaCacheKey{
		version: ggufMetaCacheVersion,
		path:    keyPath,
		size:    info.Size(),
		modTime: info.ModTime().UnixNano(),
	}

	ggufMetaCacheMu.Lock()
	if cached, ok := ggufMetaCache[key]; ok {
		ggufMetaCacheMu.Unlock()
		f, err := os.Open(path)
		if err != nil {
			return nil, 0, false, err
		}
		_ = f.Close()
		return cloneMap(cached.meta), cached.tensorCount, cached.hasTensor, nil
	}
	if flight, ok := ggufMetaCacheInflight[key]; ok {
		ggufMetaCacheMu.Unlock()
		<-flight.done
		return cloneMap(flight.val.meta), flight.val.tensorCount, flight.val.hasTensor, flight.val.err
	}
	flight := &ggufMetaInflight{done: make(chan struct{})}
	ggufMetaCacheInflight[key] = flight
	ggufMetaCacheMu.Unlock()

	meta, tc, hasTC, err := config.ReadGGUFMetadataWithTensorCount(context.Background(), path)
	val := ggufMetaCacheValue{
		meta:        cloneMap(meta),
		tensorCount: tc,
		hasTensor:   hasTC,
		err:         err,
	}
	flight.val = val

	ggufMetaCacheMu.Lock()
	delete(ggufMetaCacheInflight, key)
	if err == nil {
		if len(ggufMetaCache) >= ggufMetaCacheLimit {
			clear(ggufMetaCache)
		}
		ggufMetaCache[key] = val
	}
	ggufMetaCacheMu.Unlock()
	close(flight.done)

	return meta, tc, hasTC, err
}
