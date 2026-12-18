package design

import (
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/egoist/mygo/ui"
)

const maxDesignWindowStateEntries = 256

type ctxStateEntry struct {
	val      any
	lastUsed uint64
}

type ctxStateBucket struct {
	mu     sync.Mutex
	seq    uint64
	values map[any]ctxStateEntry
}

func isPinnedDesignWindowKey(key any) bool {
	if s, ok := key.(string); ok {
		return strings.HasPrefix(s, "design.") || strings.HasPrefix(s, "studio-")
	}
	t := reflect.TypeOf(key)
	return t != nil && t.Kind() == reflect.Struct && t.NumField() == 0
}

func (b *ctxStateBucket) evictIfOverLimitLocked(limit int) {
	if len(b.values) < limit {
		return
	}
	type candidate struct {
		key      any
		lastUsed uint64
	}
	cands := make([]candidate, 0, len(b.values))
	for k, e := range b.values {
		if isPinnedDesignWindowKey(k) {
			continue
		}
		cands = append(cands, candidate{key: k, lastUsed: e.lastUsed})
	}
	if len(cands) == 0 {
		return
	}
	slices.SortFunc(cands, func(a, b candidate) int {
		if a.lastUsed < b.lastUsed {
			return -1
		}
		if a.lastUsed > b.lastUsed {
			return 1
		}
		return 0
	})
	dropCount := max(1, len(cands)/4)
	for i := range dropCount {
		delete(b.values, cands[i].key)
	}
}

var (
	ctxBucketsMu sync.Mutex
	ctxBuckets   = map[weak.Pointer[ui.Context]]*ctxStateBucket{}
)

func safeCurrentContext() (c *ui.Context) {
	defer func() { _ = recover() }()
	return ui.Current()
}

func contextBucket(c *ui.Context) *ctxStateBucket {
	wp := weak.Make(c)
	ctxBucketsMu.Lock()
	if b, ok := ctxBuckets[wp]; ok {
		ctxBucketsMu.Unlock()
		return b
	}
	b := &ctxStateBucket{values: map[any]ctxStateEntry{}}
	ctxBuckets[wp] = b
	ctxBucketsMu.Unlock()
	runtime.AddCleanup(c, func(key weak.Pointer[ui.Context]) {
		ctxBucketsMu.Lock()
		delete(ctxBuckets, key)
		ctxBucketsMu.Unlock()
	}, wp)
	return b
}

// windowState returns per-window state associated with the active *ui.Context,
// released automatically when the window context is garbage-collected.
func windowState[T any](key any, init func() T) *T {
	c := safeCurrentContext()
	if c == nil {
		return nil
	}
	b := contextBucket(c)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	if e, ok := b.values[key]; ok {
		e.lastUsed = b.seq
		b.values[key] = e
		return e.val.(*T)
	}
	b.evictIfOverLimitLocked(maxDesignWindowStateEntries)
	val := new(T)
	if init != nil {
		*val = init()
	}
	b.values[key] = ctxStateEntry{val: val, lastUsed: b.seq}
	return val
}

func deleteWindowState(wp weak.Pointer[ui.Context], key any) {
	if wp.Value() == nil {
		return
	}
	ctxBucketsMu.Lock()
	b := ctxBuckets[wp]
	ctxBucketsMu.Unlock()
	if b == nil {
		return
	}
	b.mu.Lock()
	delete(b.values, key)
	b.mu.Unlock()
}

func deleteCurrentWindowStateOnCleanup(key any) {
	c := safeCurrentContext()
	if c == nil {
		return
	}
	wp := weak.Make(c)
	ui.OnCleanup(func() { deleteWindowState(wp, key) })
}
