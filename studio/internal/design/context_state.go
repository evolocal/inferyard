package design

import (
	"runtime"
	"sync"
	"weak"

	"github.com/egoist/mygo/ui"
)

type ctxStateBucket struct {
	mu     sync.Mutex
	values map[any]any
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
	b := &ctxStateBucket{values: map[any]any{}}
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
	if v, ok := b.values[key]; ok {
		return v.(*T)
	}
	val := new(T)
	if init != nil {
		*val = init()
	}
	b.values[key] = val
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
