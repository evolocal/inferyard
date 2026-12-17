package design

import (
	"sync"

	"github.com/egoist/mygo/ui"
)

type ctxStateKey struct {
	ctx *ui.Context
	key any
}

var (
	ctxStateMu sync.Mutex
	ctxStates  = map[ctxStateKey]any{}
)

func safeCurrentContext() (c *ui.Context) {
	defer func() { _ = recover() }()
	return ui.Current()
}

// windowState returns per-window state associated with the active *ui.Context,
// replacing pre-1.0 ui.Local(c.Root(), ...) slots.
func windowState[T any](key any, init func() T) *T {
	c := safeCurrentContext()
	if c == nil {
		return nil
	}
	k := ctxStateKey{ctx: c, key: key}
	ctxStateMu.Lock()
	defer ctxStateMu.Unlock()
	if v, ok := ctxStates[k]; ok {
		return v.(*T)
	}
	val := new(T)
	if init != nil {
		*val = init()
	}
	ctxStates[k] = val
	// Keep test runs from accumulating stale Tester contexts unboundedly.
	if len(ctxStates) > 512 {
		clear(ctxStates)
		ctxStates[k] = val
	}
	return val
}
