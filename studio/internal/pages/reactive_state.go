package pages

import (
	"runtime"
	"slices"
	"sync"
	"weak"

	"github.com/egoist/mygo/ui"
)

type pageCtxBucket struct {
	mu     sync.Mutex
	seq    uint64
	values map[any]pageCtxEntry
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
	b := &pageCtxBucket{values: map[any]pageCtxEntry{}}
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
	b.seq++
	if e, ok := b.values[key]; ok {
		e.lastUsed = b.seq
		b.values[key] = e
		return e.val.(*T)
	}
	b.evictIfOverLimitLocked(maxPageWindowStateEntries)
	val := new(T)
	if init != nil {
		*val = init()
	}
	b.values[key] = pageCtxEntry{val: val, lastUsed: b.seq}
	return val
}

type boundSignalListener[T comparable] struct {
	onChange     []func(T)
	firedForSync bool
	syncedVal    T
}

type boundSignalState[T comparable] struct {
	sig         *ui.Signal[T]
	lastSynced  T
	goPushed    bool
	goPushedVal T
	listeners   []*boundSignalListener[T]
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
	mu                    sync.Mutex
	ctxWeak               weak.Pointer[ui.Context]
	rev                   *ui.Signal[uint64]
	hasSection            bool
	entries               map[any]*boundSignalEntry
	selects               map[any]*persistedSelectState
	pressHooked           bool
	pressHeld             bool
	rootPressHeld         bool
	elPressCount          int
	pendingAsync          bool
	rootPressGen          uint64
	asyncFramePending     bool
	asyncFrameScheduled   bool
	pendingFlushPending   bool
	pendingFlushScheduled bool
}

func (h *windowSignalHub) isPressHeld() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	held := h.pressHeld
	h.mu.Unlock()
	return held
}

func (h *windowSignalHub) deferIfPressHeld() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	held := h.pressHeld
	if held {
		h.pendingAsync = true
	}
	h.mu.Unlock()
	return held
}

func (h *windowSignalHub) beginAsyncFrame() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	h.asyncFramePending = true
	shouldSchedule := !h.asyncFrameScheduled
	if shouldSchedule {
		h.asyncFrameScheduled = true
	}
	h.mu.Unlock()
	return shouldSchedule
}

func (h *windowSignalHub) consumeAsyncFrame() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	h.asyncFrameScheduled = false
	pending := h.asyncFramePending
	h.asyncFramePending = false
	h.mu.Unlock()
	return pending
}

func (h *windowSignalHub) clearAsyncFramePending() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.asyncFramePending = false
	h.mu.Unlock()
}

func (h *windowSignalHub) context() *ui.Context {
	if h == nil {
		return nil
	}
	return h.ctxWeak.Value()
}

func activeWindowHub() *windowSignalHub {
	c := safeCurrentContext()
	return pageWindowState("pages.signal_hub", func() windowSignalHub {
		var wp weak.Pointer[ui.Context]
		if c != nil {
			wp = weak.Make(c)
		}
		return windowSignalHub{
			ctxWeak: wp,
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
		state *boundSignalState[T]
		entry *boundSignalEntry
	)
	if existing, ok := hub.entries[ptr]; ok {
		entry = existing
		entry.refs++
		state = existing.sig.(*boundSignalState[T])
	} else {
		initVal := *ptr
		state = &boundSignalState[T]{
			sig:        ui.NewSignal(initVal),
			lastSynced: initVal,
		}
		entry = &boundSignalEntry{
			sig:  state,
			refs: 1,
			sync: func() {
				goVal := *ptr
				if goVal != state.lastSynced {
					state.lastSynced = goVal
					if state.sig.Peek() != goVal {
						state.goPushed = true
						state.goPushedVal = goVal
						state.sig.Set(goVal)
					} else {
						state.goPushed = false
					}
					return
				}
				if sigVal := state.sig.Peek(); sigVal != state.lastSynced {
					*ptr = sigVal
					state.lastSynced = sigVal
					state.goPushed = false
					for _, l := range slices.Clone(state.listeners) {
						if l == nil {
							continue
						}
						l.firedForSync = true
						l.syncedVal = sigVal
						for _, fn := range l.onChange {
							if fn != nil {
								fn(sigVal)
							}
						}
					}
				}
			},
		}
		hub.entries[ptr] = entry
	}
	listener := &boundSignalListener[T]{onChange: onChange}
	state.listeners = append(state.listeners, listener)
	ui.OnCleanup(func() {
		if idx := slices.Index(state.listeners, listener); idx >= 0 {
			state.listeners = slices.Delete(state.listeners, idx, idx+1)
		}
		if cur, ok := hub.entries[ptr]; ok && cur == entry {
			cur.refs--
			if cur.refs <= 0 {
				delete(hub.entries, ptr)
			}
		}
	})
	watchChanges(state.sig.Get, func(v, _ T) {
		if state.goPushed && v == state.goPushedVal {
			return
		}
		if listener.firedForSync && v == listener.syncedVal {
			listener.firedForSync = false
			return
		}
		listener.firedForSync = false
		*ptr = v
		state.lastSynced = v
		state.goPushed = false
		for _, fn := range onChange {
			if fn != nil {
				fn(v)
			}
		}
		if notifyOnChange {
			notifyActiveView()
		}
	})
	return state.sig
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
		if hub.deferIfPressHeld() {
			held = true
		}
	}
	return held
}

// notifyAsync applies a background/timer refresh without tearing down an
// active pointer press; updates are dispatched onto each bound window's UI
// thread via Context.Post so off-thread test/service updates cannot race with
// concurrent signal reads or writes.
func (s *viewState) notifyAsync() {
	if s == nil {
		return
	}
	if s.windowHidden.Load() {
		s.hiddenDirty.Store(true)
		return
	}
	hubs := s.snapshotBoundHubs()
	if len(hubs) == 0 {
		return
	}
	posted := false
	for _, hub := range hubs {
		if hub == nil {
			continue
		}
		if c := hub.context(); c != nil {
			posted = true
			h := hub
			c.Post(func() { s.applyNotifyAsyncOnUI(h) })
		}
	}
	if !posted {
		if safeCurrentContext() == nil {
			// Avoid touching hub.entries or bumping signals off the UI thread
			// when no live ui.Context exists to dispatch via Context.Post.
			_ = s.deferIfPressHeld()
			return
		}
		if s.deferIfPressHeld() {
			return
		}
		s.notify()
	}
}

func (s *viewState) applyNotifyAsyncOnUI(hub *windowSignalHub) {
	if s == nil || hub == nil {
		return
	}
	if hub.deferIfPressHeld() {
		return
	}
	if safeCurrentContext() == nil {
		s.commitNotifyAsyncOnFrame(hub)
		return
	}
	if !hub.beginAsyncFrame() {
		return
	}
	ui.OnFrame(func(ui.Frame) bool {
		if !hub.consumeAsyncFrame() {
			return false
		}
		s.commitNotifyAsyncOnFrame(hub)
		return false
	})
}

func (s *viewState) commitNotifyAsyncOnFrame(hub *windowSignalHub) {
	if s == nil || hub == nil {
		return
	}
	if hub.deferIfPressHeld() {
		return
	}
	hub.clearPressHold()
	hub.syncAll()
	s.bumpUIRev()
	if !hub.hasSection {
		hub.bump()
	}
}

func (s *viewState) notify() {
	if s == nil {
		return
	}
	hubs := s.snapshotBoundHubs()
	for _, hub := range hubs {
		if hub != nil {
			hub.clearAsyncFramePending()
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
