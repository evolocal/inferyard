package platforms

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"

	"inferyard/internal/config"
	"inferyard/internal/store"
)

const (
	ggufMetaCacheLimit   = 512
	ggufMetaCacheVersion = 4
)

// GGUFMetaStore abstracts persistent SQLite caching (e.g. *store.WorkspaceDB) for GGUF header metadata.
type GGUFMetaStore interface {
	GetModelMeta(ctx context.Context, modelPath string, sizeBytes, mtimeNS int64, cacheVersion int) (store.ModelMetaRow, bool, error)
	UpsertModelMeta(ctx context.Context, r store.ModelMetaRow) error
}

type ggufMetaStoreCtxKey struct{}

// WithGGUFMetaStore attaches a persistent GGUF metadata store to ctx so asset scans and device
// checks hit SQLite on cold starts without re-reading large GGUF file headers.
func WithGGUFMetaStore(ctx context.Context, s GGUFMetaStore) context.Context {
	if s == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ggufMetaStoreCtxKey{}, s)
}

func ggufMetaStoreFromContext(ctx context.Context) GGUFMetaStore {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(ggufMetaStoreCtxKey{}).(GGUFMetaStore)
	return s
}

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
	ggufMetaCacheByKey    = map[ggufMetaCacheKey]ggufMetaCacheValue{}
	ggufMetaCacheInflight = map[ggufMetaCacheKey]*ggufMetaInflight{}
)

// ClearGGUFMemoryCache clears the in-process GGUF metadata map (for cold-start tests).
func ClearGGUFMemoryCache() {
	ggufMetaCacheMu.Lock()
	clear(ggufMetaCacheByKey)
	ggufMetaCacheMu.Unlock()
}

func verifyReadableFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	_ = f.Close()
	return nil
}

func readCachedGGUFMetadata(path, resolved string, info os.FileInfo) (map[string]any, int64, bool, error) {
	return readCachedGGUFMetadataCtx(context.Background(), path, resolved, info)
}

// readCachedGGUFMetadataCtx returns stat-validated GGUF metadata and tensor count,
// deduplicating concurrent reads and using an optional persistent WorkspaceDB cache on cold starts.
func readCachedGGUFMetadataCtx(ctx context.Context, path, resolved string, info os.FileInfo) (map[string]any, int64, bool, error) {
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
	if cached, ok := ggufMetaCacheByKey[key]; ok {
		ggufMetaCacheMu.Unlock()
		if err := verifyReadableFile(path); err != nil {
			return nil, 0, false, err
		}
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

	var (
		meta  map[string]any
		tc    int64
		hasTC bool
		err   error
	)
	metaStore := ggufMetaStoreFromContext(ctx)
	dbHit := false
	if metaStore != nil {
		if row, ok, dbErr := metaStore.GetModelMeta(ctx, key.path, key.size, key.modTime, key.version); dbErr == nil && ok {
			if decoded, decErr := decodeGGUFMetaJSON(row.MetadataJSON); decErr == nil {
				if openErr := verifyReadableFile(path); openErr != nil {
					err = openErr
					dbHit = true
				} else {
					meta, tc, hasTC = decoded, row.TensorCount, row.HasTensorCount
					dbHit = true
				}
			}
		}
	}
	if !dbHit {
		readCtx := ctx
		if readCtx == nil {
			readCtx = context.Background()
		}
		meta, tc, hasTC, err = config.ReadGGUFMetadataWithTensorCount(readCtx, path)
		if err == nil && metaStore != nil {
			persistGGUFMetaToStore(readCtx, metaStore, key, meta, tc, hasTC)
		}
	}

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
		if len(ggufMetaCacheByKey) >= ggufMetaCacheLimit {
			clear(ggufMetaCacheByKey)
		}
		ggufMetaCacheByKey[key] = val
	}
	ggufMetaCacheMu.Unlock()
	close(flight.done)

	return meta, tc, hasTC, err
}

func persistGGUFMetaToStore(ctx context.Context, metaStore GGUFMetaStore, key ggufMetaCacheKey, meta map[string]any, tc int64, hasTC bool) {
	raw, err := json.Marshal(meta)
	if err != nil {
		return
	}
	arch, ctxLenAny, fileTypeAny, _ := parseGGUFMetadataFields(meta)
	row := store.ModelMetaRow{
		ModelPath:      key.path,
		SizeBytes:      key.size,
		MTimeNS:        key.modTime,
		CacheVersion:   key.version,
		Format:         "gguf",
		DisplayName:    asString(meta["general.name"]),
		Architecture:   asString(arch),
		TensorCount:    tc,
		HasTensorCount: hasTC,
		MetadataJSON:   string(raw),
	}
	if n, ok := strictInt(ctxLenAny); ok {
		row.ContextLength = &n
	}
	if n, ok := strictInt(fileTypeAny); ok {
		row.FileType = &n
	}
	_ = metaStore.UpsertModelMeta(ctx, row)
}

func decodeGGUFMetaJSON(raw string) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.UseNumber()
	var parsed map[string]any
	if err := dec.Decode(&parsed); err != nil {
		return nil, err
	}
	if parsed == nil {
		parsed = map[string]any{}
	}
	for k, v := range parsed {
		parsed[k] = normalizeJSONNumbers(v)
	}
	return parsed, nil
}

func normalizeJSONNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		s := string(x)
		if !strings.ContainsAny(s, ".eE") {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				return n
			}
			if u, err := strconv.ParseUint(s, 10, 64); err == nil {
				return u
			}
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
		return x
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeJSONNumbers(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = normalizeJSONNumbers(item)
		}
		return out
	default:
		return v
	}
}
