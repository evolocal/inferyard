package pages

import (
	"sync"

	"github.com/egoist/mygo/ui"
)

type pageCtxKey struct {
	ctx *ui.Context
	key any
}

var (
	pageCtxMu     sync.Mutex
	pageCtxStates = map[pageCtxKey]any{}
)

func safeCurrentContext() (c *ui.Context) {
	defer func() { _ = recover() }()
	return ui.Current()
}

// currentTheme, currentPreferences, and currentWindowSize read window-level
// environment values untracked inside reactiveSection-managed view bodies,
// where reactiveSectionKey already subscribes to theme, preferences, and size.
func currentTheme() *ui.Theme {
	c := ui.Current()
	return ui.Untrack(c.Theme)
}

func currentPreferences() ui.Preferences {
	c := ui.Current()
	return ui.Untrack(c.Preferences)
}

func currentWindowSize() ui.Size {
	return ui.Current().Size().Peek()
}

// pageWindowState returns per-window state keyed by the active *ui.Context,
// replacing pre-1.0 ui.Local(c.Root(), ...) slots.
func pageWindowState[T any](key any, init func() T) *T {
	c := safeCurrentContext()
	if c == nil {
		return nil
	}
	k := pageCtxKey{ctx: c, key: key}
	pageCtxMu.Lock()
	defer pageCtxMu.Unlock()
	if v, ok := pageCtxStates[k]; ok {
		return v.(*T)
	}
	val := new(T)
	if init != nil {
		*val = init()
	}
	pageCtxStates[k] = val
	if len(pageCtxStates) > 1024 {
		clear(pageCtxStates)
		pageCtxStates[k] = val
	}
	return val
}

type boundSignalEntry struct {
	sig  any
	refs int
	sync func()
}

type windowSignalHub struct {
	rev        *ui.Signal[uint64]
	hasSection bool
	entries    map[any]*boundSignalEntry
}

func activeWindowHub() *windowSignalHub {
	return pageWindowState("pages.signal_hub", func() windowSignalHub {
		return windowSignalHub{
			rev:     ui.NewSignal(uint64(0)),
			entries: map[any]*boundSignalEntry{},
		}
	})
}

func (h *windowSignalHub) syncAll() {
	if h == nil {
		return
	}
	for _, entry := range h.entries {
		if entry != nil && entry.sync != nil {
			entry.sync()
		}
	}
}

func (h *windowSignalHub) bump() {
	if h == nil || h.rev == nil {
		return
	}
	h.syncAll()
	h.rev.Update(func(n uint64) uint64 { return n + 1 })
}

// notifyActiveView synchronizes bound Go fields and bumps the active view
// revision signal so reactive page regions re-evaluate after an interaction
// or asynchronous update. Call only from event handlers, updateView, or tests.
func notifyActiveView() {
	if s := activeFrameViewState(); s != nil {
		s.notify()
	}
	if hub := activeWindowHub(); hub != nil {
		hub.bump()
	}
}

// watchChanges runs onChange only when compute changes after the initial mount,
// skipping ui.Watch's initial apply(v, zero) invocation.
func watchChanges[T comparable](compute func() T, onChange func(next, prev T)) {
	inited := false
	ui.Watch(compute, func(next, prev T) {
		if !inited {
			inited = true
			return
		}
		if next != prev {
			onChange(next, prev)
		}
	})
}

// bindSignal returns a *ui.Signal[T] bound two-way to ptr for the active
// window context. User edits to the signal write back into *ptr inside a
// ui.Watch apply callback (never causing OwnedWrites). External Go writes to
// *ptr are pushed into the signal whenever notifyActiveView / s.notify runs.
func bindSignal[T comparable](ptr *T, notifyOnChange bool, onChange ...func(T)) *ui.Signal[T] {
	if ptr == nil {
		var zero T
		return ui.NewSignal(zero)
	}
	hub := activeWindowHub()
	if hub == nil {
		return ui.NewSignal(*ptr)
	}
	var (
		sig   *ui.Signal[T]
		entry *boundSignalEntry
	)
	if existing, ok := hub.entries[ptr]; ok {
		entry = existing
		entry.refs++
		sig = existing.sig.(*ui.Signal[T])
	} else {
		sig = ui.NewSignal(*ptr)
		entry = &boundSignalEntry{
			sig:  sig,
			refs: 1,
			sync: func() {
				if sig.Peek() != *ptr {
					sig.Set(*ptr)
				}
			},
		}
		hub.entries[ptr] = entry
	}
	ui.OnCleanup(func() {
		if cur, ok := hub.entries[ptr]; ok && cur == entry {
			cur.refs--
			if cur.refs <= 0 {
				delete(hub.entries, ptr)
			}
		}
	})
	watchChanges(sig.Get, func(v, _ T) {
		changed := *ptr != v
		*ptr = v
		if changed {
			for _, fn := range onChange {
				if fn != nil {
					fn(v)
				}
			}
			if notifyOnChange {
				notifyActiveView()
			}
		}
	})
	return sig
}

// bindLocalSignal creates a component-local signal initialized from *ptr that
// writes back to *ptr when changed, useful for ephemeral local variables.
func bindLocalSignal[T comparable](ptr *T, notifyOnChange bool, onChange ...func(T)) *ui.Signal[T] {
	var initVal T
	if ptr != nil {
		initVal = *ptr
	}
	sig := ui.NewSignal(initVal)
	watchChanges(sig.Get, func(v, _ T) {
		if ptr != nil && *ptr != v {
			*ptr = v
			for _, fn := range onChange {
				if fn != nil {
					fn(v)
				}
			}
			if notifyOnChange {
				notifyActiveView()
			}
		}
	})
	return sig
}

func (s *viewState) attachWindowHub(hub *windowSignalHub) {
	if s == nil || hub == nil {
		return
	}
	for _, existing := range s.boundHubs {
		if existing == hub {
			return
		}
	}
	s.boundHubs = append(s.boundHubs, hub)
}

func (s *viewState) revSig() *ui.Signal[uint64] {
	if s.uiRev == nil {
		s.uiRev = ui.NewSignal(uint64(0))
	}
	return s.uiRev
}

func (s *viewState) notify() {
	if s == nil {
		return
	}
	if hub := activeWindowHub(); hub != nil {
		hub.syncAll()
	}
	for _, hub := range s.boundHubs {
		if hub != nil {
			hub.syncAll()
		}
	}
	if s.uiRev != nil {
		s.uiRev.Update(func(n uint64) uint64 { return n + 1 })
	}
	for _, hub := range s.boundHubs {
		if hub != nil && !hub.hasSection {
			hub.bump()
		}
	}
}
