package pages

import (
	"runtime"
	"sync"
	"weak"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type pageCtxBucket struct {
	mu     sync.Mutex
	values map[any]any
}

var (
	pageCtxBucketsMu sync.Mutex
	pageCtxBuckets   = map[weak.Pointer[ui.Context]]*pageCtxBucket{}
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

func pageContextBucket(c *ui.Context) *pageCtxBucket {
	wp := weak.Make(c)
	pageCtxBucketsMu.Lock()
	if b, ok := pageCtxBuckets[wp]; ok {
		pageCtxBucketsMu.Unlock()
		return b
	}
	b := &pageCtxBucket{values: map[any]any{}}
	pageCtxBuckets[wp] = b
	pageCtxBucketsMu.Unlock()
	runtime.AddCleanup(c, func(key weak.Pointer[ui.Context]) {
		pageCtxBucketsMu.Lock()
		delete(pageCtxBuckets, key)
		pageCtxBucketsMu.Unlock()
	}, wp)
	return b
}

// pageWindowState returns per-window state keyed by the active *ui.Context,
// released automatically when the window context is garbage-collected.
func pageWindowState[T any](key any, init func() T) *T {
	c := safeCurrentContext()
	if c == nil {
		return nil
	}
	b := pageContextBucket(c)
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

type boundSignalEntry struct {
	sig  any
	refs int
	sync func()
}

type persistedSelectState struct {
	open  *ui.Signal[bool]
	query *ui.Signal[string]
	refs  int
}

type windowSignalHub struct {
	rev          *ui.Signal[uint64]
	hasSection   bool
	entries      map[any]*boundSignalEntry
	selects      map[any]*persistedSelectState
	pressHooked  bool
	pressHeld    bool
	pendingAsync bool
	pressGen     uint64
}

func (h *windowSignalHub) installPressGuard(c *ui.Context) {
	if h == nil || c == nil || h.pressHooked {
		return
	}
	h.pressHooked = true
	design.AddWindowInputObserver(func(ev ui.InputEvent) {
		switch ev.Kind {
		case ui.InputPointerDown:
			h.beginPressHold()
		case ui.InputPointerUp:
			h.scheduleReleasePressHold(c)
		}
	})
	c.Root().OnPress(func(down bool) {
		if !down {
			h.scheduleReleasePressHold(c)
		}
	})
}

func (h *windowSignalHub) beginPressHold() {
	if h == nil {
		return
	}
	h.pressGen++
	h.pressHeld = true
}

func (h *windowSignalHub) clearPressHold() {
	if h == nil {
		return
	}
	h.pressGen++
	h.pressHeld = false
	h.pendingAsync = false
}

func (h *windowSignalHub) endPressHoldGen(gen uint64) {
	if h == nil || h.pressGen != gen {
		return
	}
	h.pressHeld = false
	if h.pendingAsync {
		h.pendingAsync = false
		h.bump()
	}
}

func (h *windowSignalHub) scheduleReleasePressHold(c *ui.Context) {
	if h == nil || c == nil || !h.pressHeld {
		return
	}
	gen := h.pressGen
	c.Post(func() {
		h.endPressHoldGen(gen)
	})
}

func (h *windowSignalHub) bindSelectState(c *ui.Context, ptr any) (open *ui.Signal[bool], query *ui.Signal[string], reopen bool) {
	if h == nil || ptr == nil {
		return ui.NewSignal(false), ui.NewSignal(""), false
	}
	if h.selects == nil {
		h.selects = map[any]*persistedSelectState{}
	}
	st, ok := h.selects[ptr]
	if !ok {
		st = &persistedSelectState{
			open:  ui.NewSignal(false),
			query: ui.NewSignal(""),
		}
		h.selects[ptr] = st
	}
	st.refs++
	reopen = st.open.Peek()
	ui.OnCleanup(func() {
		st.refs--
		if st.refs > 0 {
			return
		}
		cleanup := func() {
			if cur, exists := h.selects[ptr]; exists && cur == st && st.refs <= 0 {
				st.open.Set(false)
				st.query.Set("")
				delete(h.selects, ptr)
			}
		}
		if c != nil {
			c.Post(cleanup)
		} else {
			cleanup()
		}
	})
	return st.open, st.query, reopen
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
	if hub := activeWindowHub(); hub != nil {
		hub.clearPressHold()
	}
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
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	for _, existing := range s.boundHubs {
		if existing == hub {
			return
		}
	}
	s.boundHubs = append(s.boundHubs, hub)
}

func (s *viewState) snapshotBoundHubs() []*windowSignalHub {
	if s == nil {
		return nil
	}
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	if len(s.boundHubs) == 0 {
		return nil
	}
	out := make([]*windowSignalHub, len(s.boundHubs))
	copy(out, s.boundHubs)
	return out
}

func (s *viewState) revSig() *ui.Signal[uint64] {
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	if s.uiRev == nil {
		s.uiRev = ui.NewSignal(uint64(0))
	}
	return s.uiRev
}

func (s *viewState) bumpUIRev() {
	s.hubMu.Lock()
	rev := s.uiRev
	s.hubMu.Unlock()
	if rev != nil {
		rev.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (s *viewState) deferIfPressHeld() bool {
	if s == nil {
		return false
	}
	held := false
	for _, hub := range s.snapshotBoundHubs() {
		if hub != nil && hub.pressHeld {
			hub.pendingAsync = true
			held = true
		}
	}
	return held
}

// notifyAsync applies a background/timer refresh without tearing down an
// active pointer press; if a press is in progress, the rebuild flushes as soon
// as the pointer release or cancel event finishes dispatching.
func (s *viewState) notifyAsync() {
	if s == nil {
		return
	}
	if s.deferIfPressHeld() {
		return
	}
	s.notify()
}

func (s *viewState) notify() {
	if s == nil {
		return
	}
	hubs := s.snapshotBoundHubs()
	for _, hub := range hubs {
		if hub != nil {
			hub.clearPressHold()
			hub.syncAll()
		}
	}
	s.bumpUIRev()
	for _, hub := range hubs {
		if hub != nil && !hub.hasSection {
			hub.bump()
		}
	}
}
