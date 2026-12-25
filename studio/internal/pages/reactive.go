package pages

import (
	"cmp"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	maxDynamicPageScrolls     = 32
	maxPageWindowStateEntries = 512
	maxTextMeasureEntries     = 2048
	logTailRefreshInterval    = 750 * time.Millisecond
	logTailCacheLimit         = 32
)

// --- Per-window context state & scroll persistence ---

type pageCtxEntry struct {
	val      any
	lastUsed uint64
}
type pageCtxBucket struct {
	mu     sync.Mutex
	seq    uint64
	values map[any]pageCtxEntry
}

var (
	pageCtxBucketsMu sync.Mutex
	pageCtxBuckets   = map[weak.Pointer[ui.Context]]*pageCtxBucket{}
	fixedScrollKeys  = map[string]bool{
		"overview": true, "chat": true, "services": true, "services/clients": true, "models": true, "models/installed": true, "models/downloadable": true,
		"engines": true, "benchmarks": true, "benchmarks/history": true, "detail": true, "reports": true,
		"reports/agent": true, "reports/agent-detail": true, "reports/sweeps": true, "reports/compare": true,
		"leaderboard": true, "space": true, "settings": true, "settings/network": true, "settings/desktop": true, "settings/workspace": true, "settings/about": true,
	}
)

func safeCurrentContext() (c *ui.Context) {
	defer func() { _ = recover() }()
	return ui.Current()
}
func currentTheme() *ui.Theme            { return ui.Untrack(ui.Current().Theme) }
func currentPreferences() ui.Preferences { return ui.Untrack(ui.Current().Preferences) }
func currentWindowSize() ui.Size         { return ui.Current().Size().Peek() }
func postOrRun(wp weak.Pointer[ui.Context], fn func()) {
	if ctx := wp.Value(); ctx != nil {
		ctx.Post(fn)
		return
	}
	fn()
}
func elemRect(el ui.Element) ui.Rect {
	if b := el.Bounds(); b.W > 0 || b.H > 0 {
		return b
	}
	return el.LayoutBounds()
}
func pageContextBucket(c *ui.Context) *pageCtxBucket {
	wp, b, created := weak.Make(c), (*pageCtxBucket)(nil), false
	lockDo(&pageCtxBucketsMu, func() {
		if b = pageCtxBuckets[wp]; b == nil {
			b, created = &pageCtxBucket{values: map[any]pageCtxEntry{}}, true
			pageCtxBuckets[wp] = b
		}
	})
	emitIf(created, func() {
		runtime.AddCleanup(c, func(key weak.Pointer[ui.Context]) { lockDo(&pageCtxBucketsMu, func() { delete(pageCtxBuckets, key) }) }, wp)
	})
	return b
}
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
	if len(b.values) >= maxPageWindowStateEntries {
		type item struct {
			key      any
			lastUsed uint64
		}
		cands := make([]item, 0, len(b.values))
		for k, e := range b.values {
			if ks, ok := k.(string); !ok || !strings.HasPrefix(ks, "pages.") {
				cands = append(cands, item{k, e.lastUsed})
			}
		}
		if len(cands) > 0 {
			slices.SortFunc(cands, func(a, b item) int { return cmp.Compare(a.lastUsed, b.lastUsed) })
			for i := range max(1, len(cands)/4) {
				delete(b.values, cands[i].key)
			}
		}
	}
	val := new(T)
	emitIf(init != nil, func() { *val = init() })
	b.values[key] = pageCtxEntry{val, b.seq}
	return val
}
func (s *viewState) touchPageScroll(key string) *ui.ScrollState {
	emitIf(s.scrolls == nil, func() { s.scrolls = map[string]*ui.ScrollState{} })
	sc := s.scrolls[key]
	emitIf(sc == nil, func() { sc = ui.NewScrollState(); s.scrolls[key] = sc })
	if fixedScrollKeys[key] {
		return sc
	}
	if idx := slices.Index(s.scrollOrder, key); idx >= 0 {
		emitIf(idx != len(s.scrollOrder)-1, func() { copy(s.scrollOrder[idx:], s.scrollOrder[idx+1:]); s.scrollOrder[len(s.scrollOrder)-1] = key })
	} else {
		s.scrollOrder = append(s.scrollOrder, key)
	}
	for len(s.scrollOrder) > maxDynamicPageScrolls {
		evict := s.scrollOrder[0]
		s.scrollOrder = s.scrollOrder[1:]
		emitIf(evict != key, func() { delete(s.scrolls, evict) })
	}
	return sc
}

// --- Window signal hub, two-way bindings, and press-hold deferral ---

type boundSignalListener[T comparable] struct {
	onChange     []func(T)
	firedForSync bool
	syncedVal    T
}
type boundSignalState[T comparable] struct {
	sig                   *ui.Signal[T]
	lastSynced, goPushedV T
	goPushed              bool
	listeners             []*boundSignalListener[T]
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
	mu                                                                                 sync.Mutex
	ctxWeak                                                                            weak.Pointer[ui.Context]
	rev                                                                                *ui.Signal[uint64]
	entries                                                                            map[any]*boundSignalEntry
	selects                                                                            map[any]*persistedSelectState
	elPressCount                                                                       int
	rootPressGen                                                                       uint64
	hasSection, pressHooked, pressHeld, rootPressHeld, pendingAsync                    bool
	asyncFramePending, asyncFrameScheduled, pendingFlushPending, pendingFlushScheduled bool
}

func activeWindowHub() *windowSignalHub {
	c := safeCurrentContext()
	return pageWindowState("pages.signal_hub", func() windowSignalHub {
		var wp weak.Pointer[ui.Context]
		emitIf(c != nil, func() { wp = weak.Make(c) })
		return windowSignalHub{ctxWeak: wp, rev: ui.NewSignal(uint64(0)), entries: map[any]*boundSignalEntry{}}
	})
}
func (h *windowSignalHub) context() *ui.Context {
	if h == nil {
		return nil
	}
	return h.ctxWeak.Value()
}
func (h *windowSignalHub) withLock(fn func()) { emitIf(h != nil, func() { lockDo(&h.mu, fn) }) }
func (h *windowSignalHub) isPressHeld() (held bool) {
	h.withLock(func() { held = h.pressHeld })
	return
}
func (h *windowSignalHub) deferIfPressHeld() (held bool) {
	h.withLock(func() { held = h.pressHeld; emitIf(held, func() { h.pendingAsync = true }) })
	return
}
func (h *windowSignalHub) beginAsyncFrame() (sched bool) {
	h.withLock(func() { h.asyncFramePending = true; sched = !h.asyncFrameScheduled; h.asyncFrameScheduled = true })
	return
}
func (h *windowSignalHub) consumeAsyncFrame() (pending bool) {
	h.withLock(func() { h.asyncFrameScheduled, pending, h.asyncFramePending = false, h.asyncFramePending, false })
	return
}
func (h *windowSignalHub) clearAsyncFramePending() {
	h.withLock(func() { h.asyncFramePending = false })
}
func (h *windowSignalHub) syncAll() {
	emitIf(h != nil, func() {
		for _, e := range h.entries {
			emitIf(e != nil && e.sync != nil, func() { e.sync() })
		}
	})
}
func (h *windowSignalHub) bump() {
	emitIf(h != nil && h.rev != nil, func() { h.syncAll(); h.rev.Update(func(n uint64) uint64 { return n + 1 }) })
}
func (h *windowSignalHub) clearPressHold() {
	h.withLock(func() {
		h.rootPressGen++
		h.rootPressHeld, h.elPressCount, h.pressHeld, h.pendingAsync, h.pendingFlushPending = false, 0, false, false, false
	})
}
func (h *windowSignalHub) flushPendingAfterRelease() {
	if h == nil {
		return
	}
	bumpNow, schedFrame := false, false
	h.withLock(func() {
		if h.pressHeld || !h.pendingAsync {
			return
		}
		h.pendingAsync = false
		if safeCurrentContext() == nil {
			bumpNow = true
			return
		}
		h.pendingFlushPending, schedFrame = true, !h.pendingFlushScheduled
		h.pendingFlushScheduled = true
	})
	emitIf(bumpNow, h.bump)
	emitIf(schedFrame, func() {
		ui.OnFrame(func(ui.Frame) bool {
			shouldBump := false
			h.withLock(func() {
				h.pendingFlushScheduled = false
				if !h.pendingFlushPending {
					return
				}
				h.pendingFlushPending = false
				if h.pressHeld {
					h.pendingAsync = true
				} else {
					shouldBump = true
				}
			})
			emitIf(shouldBump, h.bump)
			return false
		})
	})
}
func (h *windowSignalHub) installPressGuard(c *ui.Context) {
	if h == nil || c == nil {
		return
	}
	already := false
	h.withLock(func() { already, h.pressHooked = h.pressHooked, true })
	if already {
		return
	}
	wp := weak.Make(c)
	c.Post(func() {
		if wp.Value() == nil {
			return
		}
		endRoot := func() {
			var gen uint64
			active := false
			h.withLock(func() { active = h.rootPressHeld; emitIf(active, func() { gen = h.rootPressGen }) })
			emitIf(active, func() {
				postOrRun(wp, func() {
					matched := false
					h.withLock(func() {
						matched = h.rootPressGen == gen
						emitIf(matched, func() { h.rootPressHeld, h.pressHeld = false, h.elPressCount > 0 })
					})
					emitIf(matched, h.flushPendingAfterRelease)
				})
			})
		}
		design.AddWindowInputObserver(func(ev ui.InputEvent) {
			emitIf(ev.Kind == ui.InputPointerDown, func() { h.withLock(func() { h.rootPressGen++; h.rootPressHeld, h.pressHeld = true, true }) })
			emitIf(ev.Kind == ui.InputPointerUp, endRoot)
		})
		design.AddWindowLeaveObserver(endRoot)
	})
}
func guardElementPress(el ui.Element) {
	hub, c := activeWindowHub(), safeCurrentContext()
	if !el.Valid() || hub == nil || c == nil {
		return
	}
	wp, pressed := weak.Make(c), false
	release := func() {
		postOrRun(wp, func() {
			hub.withLock(func() {
				hub.elPressCount = max(0, hub.elPressCount-1)
				hub.pressHeld = hub.elPressCount > 0 || hub.rootPressHeld
			})
			hub.flushPendingAfterRelease()
		})
	}
	el.OnPress(func(down bool) {
		if down == pressed {
			return
		}
		pressed = down
		if down {
			hub.withLock(func() { hub.elPressCount++; hub.pressHeld = true })
		} else {
			release()
		}
	})
	ui.OnCleanup(func() { emitIf(pressed, func() { pressed = false; release() }) })
}
func (h *windowSignalHub) bindSelectState(c *ui.Context, ptr any) (open *ui.Signal[bool], query *ui.Signal[string], reopen bool) {
	if h == nil || ptr == nil {
		return ui.NewSignal(false), ui.NewSignal(""), false
	}
	emitIf(h.selects == nil, func() { h.selects = map[any]*persistedSelectState{} })
	st, ok := h.selects[ptr]
	emitIf(!ok, func() {
		st = &persistedSelectState{open: ui.NewSignal(false), query: ui.NewSignal("")}
		h.selects[ptr] = st
	})
	st.refs++
	reopen = st.open.Peek()
	var wp weak.Pointer[ui.Context]
	emitIf(c != nil, func() { wp = weak.Make(c) })
	ui.OnCleanup(func() {
		if st.refs--; st.refs > 0 {
			return
		}
		postOrRun(wp, func() {
			emitIf(h.selects[ptr] == st && st.refs <= 0, func() { st.open.Set(false); st.query.Set(""); delete(h.selects, ptr) })
		})
	})
	return st.open, st.query, reopen
}
func notifyActiveView() {
	hub := activeWindowHub()
	hub.clearPressHold()
	if s := activeFrameViewState(); s != nil {
		s.notify()
	}
	hub.bump()
}
func watchChanges[T comparable](compute func() T, onChange func(next, prev T)) {
	inited := false
	ui.Watch(compute, func(next, prev T) {
		if !inited {
			inited = true
			return
		}
		emitIf(next != prev, func() { onChange(next, prev) })
	})
}
func bindSignal[T comparable](ptr *T, notifyOnChange bool, onChange ...func(T)) *ui.Signal[T] {
	if ptr == nil {
		var zero T
		return ui.NewSignal(zero)
	}
	hub := activeWindowHub()
	if hub == nil {
		return ui.NewSignal(*ptr)
	}
	var state *boundSignalState[T]
	entry, ok := hub.entries[ptr]
	if ok {
		entry.refs++
		state = entry.sig.(*boundSignalState[T])
	} else {
		state = &boundSignalState[T]{sig: ui.NewSignal(*ptr), lastSynced: *ptr}
		entry = &boundSignalEntry{sig: state, refs: 1, sync: func() {
			if goVal := *ptr; goVal != state.lastSynced {
				state.lastSynced = goVal
				if state.sig.Peek() != goVal {
					state.goPushed, state.goPushedV = true, goVal
					state.sig.Set(goVal)
				} else {
					state.goPushed = false
				}
				return
			}
			if sigVal := state.sig.Peek(); sigVal != state.lastSynced {
				*ptr, state.lastSynced, state.goPushed = sigVal, sigVal, false
				for _, l := range slices.Clone(state.listeners) {
					emitIf(l != nil, func() {
						l.firedForSync, l.syncedVal = true, sigVal
						for _, fn := range l.onChange {
							emitIf(fn != nil, func() { fn(sigVal) })
						}
					})
				}
			}
		}}
		hub.entries[ptr] = entry
	}
	listener := &boundSignalListener[T]{onChange: onChange}
	state.listeners = append(state.listeners, listener)
	ui.OnCleanup(func() {
		if idx := slices.Index(state.listeners, listener); idx >= 0 {
			state.listeners = slices.Delete(state.listeners, idx, idx+1)
		}
		if cur, ok := hub.entries[ptr]; ok && cur == entry {
			if cur.refs--; cur.refs <= 0 {
				delete(hub.entries, ptr)
			}
		}
	})
	watchChanges(state.sig.Get, func(v, _ T) {
		if state.goPushed && v == state.goPushedV {
			return
		}
		if listener.firedForSync && v == listener.syncedVal {
			listener.firedForSync = false
			return
		}
		listener.firedForSync, *ptr, state.lastSynced, state.goPushed = false, v, v, false
		for _, fn := range onChange {
			emitIf(fn != nil, func() { fn(v) })
		}
		emitIf(notifyOnChange, notifyActiveView)
	})
	return state.sig
}
func bindLocalSignal[T comparable](ptr *T, notifyOnChange bool, onChange ...func(T)) *ui.Signal[T] {
	var initVal T
	emitIf(ptr != nil, func() { initVal = *ptr })
	sig := ui.NewSignal(initVal)
	watchChanges(sig.Get, func(v, _ T) {
		emitIf(ptr != nil && *ptr != v, func() {
			*ptr = v
			for _, fn := range onChange {
				emitIf(fn != nil, func() { fn(v) })
			}
			emitIf(notifyOnChange, notifyActiveView)
		})
	})
	return sig
}
func (s *viewState) attachWindowHub(hub *windowSignalHub) {
	emitIf(s != nil && hub != nil, func() {
		lockDo(&s.hubMu, func() { emitIf(!slices.Contains(s.boundHubs, hub), func() { s.boundHubs = append(s.boundHubs, hub) }) })
	})
}
func (s *viewState) snapshotBoundHubs() (out []*windowSignalHub) {
	emitIf(s != nil, func() { lockDo(&s.hubMu, func() { out = slices.Clone(s.boundHubs) }) })
	return
}
func (s *viewState) revSig() (rev *ui.Signal[uint64]) {
	lockDo(&s.hubMu, func() { emitIf(s.uiRev == nil, func() { s.uiRev = ui.NewSignal(uint64(0)) }); rev = s.uiRev })
	return
}
func (s *viewState) bumpUIRev() {
	var rev *ui.Signal[uint64]
	lockDo(&s.hubMu, func() { rev = s.uiRev })
	emitIf(rev != nil, func() { rev.Update(func(n uint64) uint64 { return n + 1 }) })
}
func (s *viewState) deferIfPressHeld() (held bool) {
	for _, hub := range s.snapshotBoundHubs() {
		held = hub.deferIfPressHeld() || held
	}
	return
}
func (s *viewState) notifyAsync() {
	if s == nil {
		return
	}
	if s.windowHidden.Load() {
		s.hiddenDirty.Store(true)
		return
	}
	hubs, posted := s.snapshotBoundHubs(), false
	if len(hubs) == 0 {
		return
	}
	for _, hub := range hubs {
		if c := hub.context(); c != nil {
			posted = true
			h := hub
			c.Post(func() { s.applyNotifyAsyncOnUI(h) })
		}
	}
	if !posted {
		held := s.deferIfPressHeld()
		emitIf(safeCurrentContext() != nil && !held, s.notify)
	}
}
func (s *viewState) applyNotifyAsyncOnUI(hub *windowSignalHub) {
	if s == nil || hub == nil || hub.deferIfPressHeld() {
		return
	}
	if safeCurrentContext() == nil {
		s.commitNotifyAsyncOnFrame(hub)
		return
	}
	emitIf(hub.beginAsyncFrame(), func() {
		ui.OnFrame(func(ui.Frame) bool {
			emitIf(hub.consumeAsyncFrame(), func() { s.commitNotifyAsyncOnFrame(hub) })
			return false
		})
	})
}
func (s *viewState) commitNotifyAsyncOnFrame(hub *windowSignalHub) {
	emitIf(s != nil && hub != nil && !hub.deferIfPressHeld(), func() { hub.clearPressHold(); hub.syncAll(); s.bumpUIRev(); emitIf(!hub.hasSection, hub.bump) })
}
func (s *viewState) notify() {
	if s == nil {
		return
	}
	hubs := s.snapshotBoundHubs()
	for _, hub := range hubs {
		emitIf(hub != nil, func() { hub.clearAsyncFramePending(); hub.clearPressHold(); hub.syncAll() })
	}
	s.bumpUIRev()
	for _, hub := range hubs {
		emitIf(hub != nil && !hub.hasSection, func() { hub.bump() })
	}
}

// --- Lightweight text width & async log tail helpers ---

type textMeasureKey struct {
	text, font, lang string
	size, rem        float32
	weight           int
	tabular          bool
}
type textMeasureCache struct {
	widths, heights map[textMeasureKey]float32
}

func textMeasureCacheFor() *textMeasureCache {
	return pageWindowState("pages.text_measure_cache", func() textMeasureCache {
		return textMeasureCache{make(map[textMeasureKey]float32, 64), make(map[textMeasureKey]float32, 8)}
	})
}
func textMeasureStyle(font string, size float32, weight int, tabular bool) style.Attr {
	return style.Of(style.FontSize(size), styleIf(font != "", style.Font(font)), styleIf(weight > 0, style.FontWeight(style.Weight(weight))), styleIf(tabular, style.FontFeatures("tnum")))
}
func cachedMeasureTextWidth(text string, size float32, weight int, tabular bool) float32 {
	c := ui.Current()
	if text == "" || c == nil {
		return 0
	}
	th, cache := c.Theme(), textMeasureCacheFor()
	key := textMeasureKey{text, th.Font, uiLang(), size, th.Rem(1), weight, tabular}
	if cache != nil {
		if w, ok := cache.widths[key]; ok {
			return w
		}
		emitIf(len(cache.widths) >= maxTextMeasureEntries, func() { clear(cache.widths) })
	}
	w := c.ShapeText(text, textMeasureStyle(th.Font, size, weight, tabular), 0).Width
	emitIf(cache != nil, func() { cache.widths[key] = w })
	return w
}
func cachedSingleLineHeight(size float32) float32 {
	c := ui.Current()
	if c == nil {
		return 0
	}
	th, cache := c.Theme(), textMeasureCacheFor()
	key := textMeasureKey{font: th.Font, lang: uiLang(), size: size, rem: th.Rem(1)}
	if cache != nil {
		if h, ok := cache.heights[key]; ok {
			return h
		}
		emitIf(len(cache.heights) >= 64, func() { clear(cache.heights) })
	}
	st := textMeasureStyle(th.Font, size, 0, false)
	h := max(c.ShapeText("Ag", st, 0).Height, c.ShapeText(l10n.T(l10n.LanguageZhHans, "common.save"), st, 0).Height)
	emitIf(cache != nil, func() { cache.heights[key] = h })
	return h
}
func cachedMeasuredLineHeight(size, floor float32) float32 {
	return max(floor, float32(math.Ceil(float64(cachedSingleLineHeight(size)))))
}

type logTailEntry struct {
	text            string
	err             error
	loaded, loading bool
	fetchedAt       time.Time
}
type logTailCache struct {
	mu      sync.Mutex
	entries map[string]logTailEntry
}

func (s *viewState) cachedLogTail(key string, read func() (string, error)) (string, error, bool) {
	if key == "" || read == nil {
		return "", nil, true
	}
	now := time.Now()
	s.logTails.mu.Lock()
	entry := s.logTails.entries[key]
	if entry.loaded && now.Sub(entry.fetchedAt) < logTailRefreshInterval {
		s.logTails.mu.Unlock()
		return entry.text, entry.err, true
	}
	if entry.loading || (s.ctx != nil && s.ctx.Err() != nil && !s.isHeadlessView()) {
		s.logTails.mu.Unlock()
		return entry.text, entry.err, entry.loaded
	}
	if s.isHeadlessView() {
		s.logTails.mu.Unlock()
		tail, err := read()
		s.storeLogTail(key, tail, err, now)
		return tail, err, true
	}
	entry.loading = true
	s.setLogTailEntryLocked(key, entry)
	s.logTails.mu.Unlock()
	go func() {
		tail, err := read()
		fetchedAt, unchanged := time.Now(), false
		lockDo(&s.logTails.mu, func() {
			prev := s.logTails.entries[key]
			sameErr := (prev.err == nil && err == nil) || (prev.err != nil && err != nil && prev.err.Error() == err.Error())
			if unchanged = prev.loaded && prev.text == tail && sameErr; unchanged {
				prev.loading, prev.fetchedAt = false, fetchedAt
				s.setLogTailEntryLocked(key, prev)
			}
		})
		emitIf(!unchanged, func() {
			s.updateViewIfActive(func() { s.storeLogTail(key, tail, err, fetchedAt); s.backfillFeedbackLogTail(key, tail) })
		})
	}()
	return entry.text, entry.err, entry.loaded
}
func (s *viewState) peekLoadedLogTail(key string) (text string, ok bool) {
	emitIf(key != "", func() {
		lockDo(&s.logTails.mu, func() { e, exists := s.logTails.entries[key]; text, ok = e.text, exists && e.loaded })
	})
	return
}
func (s *viewState) storeLogTail(key, text string, err error, at time.Time) {
	lockDo(&s.logTails.mu, func() { s.setLogTailEntryLocked(key, logTailEntry{text, err, true, false, at}) })
}
func (s *viewState) setLogTailEntryLocked(key string, entry logTailEntry) {
	emitIf(s.logTails.entries == nil, func() { s.logTails.entries = map[string]logTailEntry{} })
	if _, exists := s.logTails.entries[key]; !exists && len(s.logTails.entries) >= logTailCacheLimit {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range s.logTails.entries {
			emitIf(!v.loading && (oldestKey == "" || v.fetchedAt.Before(oldestAt)), func() { oldestKey, oldestAt = k, v.fetchedAt })
		}
		emitIf(oldestKey != "", func() { delete(s.logTails.entries, oldestKey) })
	}
	s.logTails.entries[key] = entry
}

// --- Live elapsed text timer ---

func liveElapsedSignal(c *ui.Context, startedAt string, format func(time.Duration) string, nowFn func() time.Time) (*ui.Signal[string], string) {
	started, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(startedAt))
	if err != nil || format == nil {
		return nil, ""
	}
	var wp weak.Pointer[ui.Context]
	emitIf(c != nil, func() { wp = weak.Make(c) })
	readNow := func() time.Time {
		if nowFn != nil {
			if now := nowFn(); !now.IsZero() {
				return now
			}
		}
		if ctx := wp.Value(); ctx != nil {
			if now := ctx.Now(); !now.IsZero() {
				return now
			}
		}
		return time.Now()
	}
	elapsedAt := func(now time.Time) time.Duration { return max(time.Duration(0), now.Sub(started)) }
	initial := format(elapsedAt(readNow()))
	if c == nil {
		return nil, initial
	}
	sig, stopped := ui.NewSignal(initial), false
	var cancel, schedule func()
	schedule = func() {
		if ctx := wp.Value(); !stopped && ctx != nil {
			cancel = ctx.After(max(time.Millisecond, time.Second-(elapsedAt(readNow())%time.Second)), func() {
				cancel = nil
				emitIf(!stopped, func() { sig.Set(format(elapsedAt(readNow()))); schedule() })
			})
		}
	}
	schedule()
	ui.OnCleanup(func() { stopped = true; emitIf(cancel != nil, func() { cancel(); cancel = nil }) })
	return sig, initial
}
func captionNumSignal(sig *ui.Signal[string]) ui.Element {
	t := design.TokensOf()
	return ui.Textf("%s", sig).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.FontFeatures("tnum"))
}
func (s *viewState) taskElapsedSignal(startedAt, prefix string) (*ui.Signal[string], string) {
	loc := design.ContextLocale()
	return liveElapsedSignal(safeCurrentContext(), startedAt, func(elapsed time.Duration) string {
		return prefix + l10n.Tf(loc, "common.elapsed.running", "duration", formatElapsedDurationFor(loc, elapsed))
	}, nil)
}

// --- Stream scroll follow & wait indicator ---

type streamFollowState struct {
	scroll                  *ui.ScrollState
	autoFollow, initialized bool
	autoFollowSig           *ui.Signal[bool]
	lastY, lastMaxY         float32
}

func newStreamFollowState() streamFollowState {
	return streamFollowState{scroll: ui.NewScrollState(), autoFollow: true, autoFollowSig: ui.NewSignal(true).OwnedWrite(), initialized: true}
}
func (f *streamFollowState) scrollState() *ui.ScrollState {
	emitIf(f.scroll == nil, func() { f.scroll = ui.NewScrollState() })
	return f.scroll
}
func (f *streamFollowState) followSignal() *ui.Signal[bool] {
	emitIf(f.autoFollowSig == nil, func() { f.autoFollowSig = ui.NewSignal(!f.initialized || f.autoFollow).OwnedWrite() })
	return f.autoFollowSig
}
func (f *streamFollowState) setAutoFollow(on bool) {
	f.autoFollow = on
	if sig := f.followSignal(); sig.Peek() != on {
		sig.Set(on)
	}
}
func (f *streamFollowState) updateScroll(curY, curMaxY float32) {
	if curY < f.lastY-1 && curY < curMaxY-1 {
		f.setAutoFollow(false)
	} else if curY > f.lastY+1 && curMaxY-curY <= 4 {
		f.setAutoFollow(true)
	}
	f.lastY, f.lastMaxY = curY, curMaxY
}
func (f *streamFollowState) sync(active bool) {
	sc := f.scrollState()
	emitIf(!f.initialized, func() { f.initialized = true; f.setAutoFollow(true) })
	f.updateScroll(ui.Untrack(sc.Y), ui.Untrack(sc.MaxY))
	emitIf(active && f.autoFollow, func() { sc.ScrollTo(0, math.MaxFloat32) })
}
func (f *streamFollowState) watchScroll(active func() bool) {
	sc := f.scrollState()
	ui.Watch(func() [2]float32 { return [2]float32{sc.Y(), sc.MaxY()} }, func(cur, _ [2]float32) {
		f.updateScroll(cur[0], cur[1])
		emitIf(active != nil && active() && f.autoFollow && cur[1] > cur[0]+1, func() { sc.ScrollTo(0, math.MaxFloat32) })
	})
}
func (f *streamFollowState) jumpToLatest() {
	f.setAutoFollow(true)
	f.scrollState().ScrollTo(0, math.MaxFloat32)
}
func (f *streamFollowState) showJumpButton() bool {
	sc := f.scrollState()
	return !f.followSignal().Get() && sc.MaxY() > 48 && (sc.MaxY()-sc.Y()) > 48
}
func renderJumpToLatestPill(key string, onClick func()) {
	t, jumpLabel := design.TokensOf(), tr("chat.action.scroll_bottom")
	ui.Row().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(10), style.Justify(style.Center)).PassThrough(true).Children(func() {
		btn := design.ApplyShadow(ui.ButtonBase().Key(key).Style(style.MinHeight(28), style.Padding(0, t.Space.Inset.ControlX, 0, t.Space.Inset.ControlCompact), centerXY,
			style.Radius(t.Radius.Full), style.Background(t.Color.Elevated), border1(t.Color.BorderDefault), style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong))).Label(jumpLabel), t.Elevation.XS)
		emitIf(onClick != nil, func() { btn.OnClick(onClick) })
		btn.Children(func() {
			hCenter(t.Space.Rel.Atomic, func() {
				svgGlyph(remixicon.ChevronDown, 13, t.Color.FgPrimary)
				capTxt(jumpLabel, t.Color.FgPrimary, style.FontWeight(500), style.SingleLine(true))
			})
		})
	})
}
func (s *viewState) syncCaseResponseBuffer(item caseDetailItem) *design.StreamBuffer {
	if item.IsReport {
		return nil
	}
	buf := s.streams.Sync("case-resp-"+item.Key, item.Response, item.IsLiveStreaming)
	emitIf(item.StateKind != design.StateDanger && buf.ConsumeCompletionAnnouncement(), func() { ui.Current().Announce(tr("chat.status.response_ready")) })
	return buf
}
func renderStreamedScrollWrap(scrollKey string, buf *design.StreamBuffer, content func()) {
	type streamFollowKey struct{ key string }
	follow := pageStateOr(streamFollowKey{scrollKey}, newStreamFollowState)
	activeFn := func() bool { return buf != nil && (buf.Streaming() || !buf.Settled()) }
	follow.sync(activeFn())
	follow.watchScroll(activeFn)
	boxOf(func() {
		ui.ScrollView().Key(scrollKey).Style(wFill, style.Height(style.Fill)).TrackScroll(follow.scrollState()).Children(content)
		ui.Show(follow.showJumpButton, func() { renderJumpToLatestPill("jump-"+scrollKey, follow.jumpToLatest) })
	}, wFill, style.Grow(1), style.MinHeight(0)).Key("wrap-" + scrollKey)
}
func renderStreamedBodyWithWait(key string, buf *design.StreamBuffer, font ui.Font, color style.Color, waitLabel string) {
	c, t := ui.Current(), design.TokensOf()
	dark, reduced, visible := c != nil && ui.Untrack(c.Theme).Dark, !design.MotionAnimated(), buf.VisibleText()
	hasVisible, showWait := strings.TrimSpace(visible) != "", buf.WaitActive(c.Now())
	boxOf(func() {
		emitIf(hasVisible, func() {
			design.StreamText(visible, design.StreamTextOptions{Key: key, Font: font, Color: color, Dark: dark, Reduced: reduced, Selectable: true, Buffer: buf})
		})
		emitIf(showWait, func() {
			waitOpts := design.StreamWaitOptions{Key: key, Label: waitLabel, Font: ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 500}, Ink: t.Color.FgPrimary, Dark: dark, Reduced: reduced, Buffer: buf, Overlayed: hasVisible}
			if hasVisible {
				boxOf(func() { design.StreamWaitIndicator(waitOpts) }, style.Position(style.Absolute), style.Top(0), style.Left(0)).PassThrough(true)
			} else {
				design.StreamWaitIndicator(waitOpts)
			}
		})
	}, fillMin0)
}

// --- Scrollbar overlay & landmarks ---

type pageOverlayLandmarkEntry struct {
	id uint64
	lm design.ScrollbarLandmark
}
type pageOverlayRegistry struct {
	rev                *ui.Signal[uint64]
	generation, nextID uint64
	building           bool
	scrollEl           ui.Element
	scrollSt           *ui.ScrollState
	landmarks          []pageOverlayLandmarkEntry
	groupLabel         func(scrollY float32) string
}

func pageOverlaySlot() *pageOverlayRegistry {
	return pageWindowState("pages.page_overlay_registry", func() pageOverlayRegistry { return pageOverlayRegistry{rev: ui.NewSignal(uint64(0))} })
}
func notifyOverlayRegistry(reg *pageOverlayRegistry) {
	emitIf(reg != nil && !reg.building && reg.rev != nil, func() {
		bump := func() { reg.rev.Update(func(n uint64) uint64 { return n + 1 }) }
		if c := ui.Current(); c != nil {
			c.Post(bump)
		} else {
			bump()
		}
	})
}
func registerPageLandmark(label, preview, tag string, target ui.Element) {
	reg := pageOverlaySlot()
	if label == "" || reg == nil {
		return
	}
	reg.nextID++
	id, gen, c := reg.nextID, reg.generation, ui.Current()
	reg.landmarks = append(reg.landmarks, pageOverlayLandmarkEntry{id, design.ScrollbarLandmark{Label: label, Preview: preview, Tag: tag, Target: target}})
	notifyOverlayRegistry(reg)
	ui.OnCleanup(func() {
		if reg.generation != gen {
			return
		}
		if idx := slices.IndexFunc(reg.landmarks, func(e pageOverlayLandmarkEntry) bool { return e.id == id }); idx >= 0 {
			reg.landmarks = slices.Delete(reg.landmarks, idx, idx+1)
			emitIf(!reg.building && reg.rev != nil && c != nil, func() { c.Post(func() { reg.rev.Update(func(n uint64) uint64 { return n + 1 }) }) })
		}
	})
}
func registerPageGroupLabel(fn func(scrollY float32) string) {
	if reg := pageOverlaySlot(); reg != nil {
		reg.groupLabel = fn
		notifyOverlayRegistry(reg)
	}
}
func renderPageLandmarkSection(key, label string, body func()) {
	registerPageLandmark(label, "", "", keyCol(key, 0, body))
}
func renderPageScrollOverlay(page string, pageSt *ui.ScrollState, swap design.ViewSwap, body func()) {
	emitIf(pageSt == nil, func() { pageSt = ui.NewScrollState() })
	host, reg := ui.Column().Key("page-scroll-host-"+page).Style(style.Grow(1), style.MinHeight(0), wFill), pageOverlaySlot()
	swap.Enter(host)
	emitIf(reg != nil, func() {
		reg.generation++
		reg.landmarks, reg.groupLabel, reg.scrollEl, reg.scrollSt = reg.landmarks[:0], nil, ui.Element{}, nil
	})
	host.Children(func() {
		scroll := ui.ScrollView().Key(page).Style(style.Grow(1), style.MinHeight(0), wFill, style.Padding(func() style.Edges {
			t := design.TokensOf()
			return style.Pad(t.Space.Inset.NestedY, t.Space.Inset.Page, t.Space.Inset.Page, t.Space.Inset.Page)
		})).TrackScroll(pageSt).Scrollbars(false)
		scrollRect := elemRect(scroll)
		emitIf(reg != nil, func() {
			reg.scrollEl, reg.scrollSt, reg.building = scroll, pageSt, true
			ui.OnCleanup(func() { emitIf(reg.scrollEl == scroll, func() { reg.scrollEl = ui.Element{} }) })
		})
		scroll.Children(func() { design.WithParentScroll(scrollRect, pageSt, body) })
		emitIf(reg != nil, func() { reg.building = false })
		ui.Dynamic(func() {
			var landmarks []design.ScrollbarLandmark
			var groupLabel func(float32) string
			emitIf(reg != nil, func() {
				emitIf(reg.rev != nil, func() { _ = reg.rev.Get() })
				if len(reg.landmarks) > 0 {
					landmarks = make([]design.ScrollbarLandmark, len(reg.landmarks))
					for i, e := range reg.landmarks {
						landmarks[i] = e.lm
					}
				}
				groupLabel = reg.groupLabel
			})
			design.RenderOverlayScrollbars(host, scroll, design.OverlayScrollbarOptions{Key: "page-" + page, Scroll: pageSt, Vertical: true, SurfaceColor: design.TokensOf().Color.Surface, Landmarks: landmarks, GroupLabel: groupLabel})
		})
	})
}

type scrollGroupAnchor struct {
	label  string
	target ui.Element
}

func buildGroupLabelLookup(sc ui.Element, scrollY func() float32, anchors []scrollGroupAnchor) func(float32) string {
	if len(anchors) == 0 || !sc.Valid() {
		return nil
	}
	copied := slices.Clone(anchors)
	return func(contentY float32) string {
		if !sc.Valid() {
			return ""
		}
		var curY float32
		emitIf(scrollY != nil, func() { curY = ui.Untrack(scrollY) })
		return lookupGroupLabelRect(elemRect(sc), curY, copied, contentY)
	}
}
func buildGroupLabelLookupFromParent(anchors []scrollGroupAnchor) func(float32) string {
	if len(anchors) == 0 {
		return nil
	}
	if reg := pageOverlaySlot(); reg != nil && reg.scrollEl.Valid() {
		var scrollY func() float32
		emitIf(reg.scrollSt != nil, func() { scrollY = reg.scrollSt.Y })
		return buildGroupLabelLookup(reg.scrollEl, scrollY, anchors)
	}
	copied := slices.Clone(anchors)
	vp, curScrollY, ok := design.ParentScrollViewport()
	if !ok || lookupGroupLabelRect(vp, curScrollY, copied, 0) == "" {
		return nil
	}
	return func(contentY float32) string { return lookupGroupLabelRect(vp, curScrollY, copied, contentY) }
}
func lookupGroupLabelRect(scRect ui.Rect, curScrollY float32, anchors []scrollGroupAnchor, contentY float32) string {
	if len(anchors) == 0 || scRect.H <= 0 {
		return ""
	}
	var best, prevLabel string
	for _, a := range anchors {
		if a.label == "" || !a.target.Valid() {
			continue
		}
		b := elemRect(a.target)
		if (b.W <= 0 && b.H <= 0) || a.label == prevLabel {
			continue
		}
		prevLabel = a.label
		if topY := max(0, (b.Y-scRect.Y)+curScrollY); best == "" || topY <= contentY {
			best = a.label
		} else {
			break
		}
	}
	return best
}

type horizontalOverlayOptions struct {
	SurfaceColor                       style.Color
	FadeWidth                          float32
	StickyHorizontal, ReserveBottomPad bool
}

func studioHorizontalOverlayScroll(key string, opts horizontalOverlayOptions, build func()) ui.Element {
	type hscrollStateKey struct{ key string }
	t, host := design.TokensOf(), ui.Column().Key("hscroll-host-"+key).Style(fillMin0)
	st, fadeW, surfaceColor := *pageStateOr(hscrollStateKey{key}, ui.NewScrollState), pick(opts.FadeWidth > 0, opts.FadeWidth, float32(24)), firstColor(opts.SurfaceColor, t.Color.Surface)
	host.Children(func() {
		sc := ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), fillMin0).Key("hscroll-sc-" + key).TrackScroll(st).Scrollbars(false)
		ui.Effect(func() {
			x, maxX, hostW := st.X(), st.MaxX(), host.Size().Get().Width
			if g, ok := horizontalFadeMask(x > 1, maxX > 1 && x < maxX-1, pick(hostW > 0, min(0.16, max(0.04, fadeW/max(1, hostW))), float32(0.08))); ok {
				sc.Mask(ui.Mask{Image: g})
			} else {
				sc.Mask()
			}
		})
		sc.Children(func() {
			if opts.ReserveBottomPad {
				boxOf(build, noShrink, style.Padding(func() style.Edges { return pick(st.MaxX() > 0.5, style.Pad(0, 0, scrollbarGutter, 0), style.Edges{}) }))
			} else {
				build()
			}
		})
		design.RenderOverlayScrollbars(host, sc, design.OverlayScrollbarOptions{
			Key: "h-" + key, Scroll: st, Horizontal: true, StickyHorizontal: opts.StickyHorizontal, SurfaceColor: surfaceColor,
		})
	})
	return host
}
func buildChatTurnLandmarks(messages []core.ChatMessage, targets map[string]ui.Element) (out []design.ScrollbarLandmark) {
	for i, msg := range messages {
		if msg.Role != "user" {
			continue
		}
		if label := truncateLandmarkText(firstNonEmptyLine(msg.Content), 52); label != "" {
			var preview, tag string
			emitIf(i+1 < len(messages) && messages[i+1].Role != "user", func() { preview, tag = summarizeChatMarkdownReply(messages[i+1].Content, 110) })
			out = append(out, design.ScrollbarLandmark{Label: label, Preview: preview, Tag: tag, Target: targets[msg.ID]})
		}
	}
	return out
}
func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
func truncateLandmarkText(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:maxRunes-1])) + "…"
}
func summarizeChatMarkdownReply(raw string, maxRunes int) (preview, tag string) {
	if strings.TrimSpace(raw) == "" {
		return "", ""
	}
	var parts []string
	var hasCode, hasTable bool
	addClean := func(s string) {
		if len(parts) < 2 {
			for _, tok := range [3]string{"`", "**", "__"} {
				s = strings.ReplaceAll(s, tok, "")
			}
			parts = appendNonEmpty(parts, strings.Join(strings.Fields(s), " "))
		}
	}
	for _, blk := range parseMarkdownBlocks(raw) {
		switch blk.kind {
		case mdCode:
			hasCode = true
		case mdTable:
			hasTable = true
		case mdParagraph, mdHeading, mdQuote:
			addClean(blk.text)
		case mdBulletList, mdOrderedList:
			for _, item := range blk.items {
				addClean(item)
			}
		}
	}
	tag = pick(hasCode && hasTable, tr("chat.landmark.tag.code_table"), pick(hasCode, tr("chat.landmark.tag.code"), pick(hasTable, tr("chat.landmark.tag.table"), "")))
	return truncateLandmarkText(strings.Join(parts, " "), maxRunes), tag
}
func recencyGroupLabel(now, at time.Time) string {
	if at.IsZero() {
		return ""
	}
	at = at.In(now.Location())
	y1, m1, d1 := now.Date()
	y2, m2, d2 := at.Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return tr("common.date.today")
	}
	if yy, ym, yd := now.AddDate(0, 0, -1).Date(); yy == y2 && ym == m2 && yd == d2 {
		return tr("common.date.yesterday")
	}
	return at.Format(tr(pick(y1 == y2, "common.date.month_day", "common.date.year_month_day")))
}

// --- Compact layout stability helpers ---

type collapseSpacing = design.CollapseSpacing

func collapseTransition() style.Attr        { return design.CollapseTransition() }
func sizeHeightTransition() style.Attr      { return design.SizeHeightTransition() }
func siblingPositionTransition() style.Attr { return design.SiblingPositionTransition() }
func collapseReveal(key string, visible bool, gap float32, fn func()) {
	design.CollapseReveal(key, visible, gap, fn)
}
func collapseRevealPadded(key string, visible bool, sp collapseSpacing, fn func()) {
	design.CollapseRevealPadded(key, visible, sp, fn)
}
func captionLineHeight() float32 { return cachedMeasuredLineHeight(design.TokensOf().Type.Caption, 16) }
func badgeRowMinHeight() float32 {
	return max(float32(28), captionLineHeight()+design.TokensOf().Space.Rel.Atomic*2+2)
}
func shellLabelLineHeight() float32 {
	return cachedMeasuredLineHeight(design.TokensOf().Type.ShellLabel, 13)
}
func boldStableWidth(label string, size float32) float32 {
	return float32(math.Ceil(float64(cachedMeasureTextWidth(label, size, 700, hasDigit(label))))) + 2
}
func tabularSampleWidth(sample string, size float32, weight int) float32 {
	return float32(math.Ceil(float64(cachedMeasureTextWidth(sample, size, weight, true)))) + 2
}
func tactileButtonHorizontalChrome(variant design.ButtonVariant, m design.TactileButtonMetrics) float32 {
	return pick(variant == design.ButtonLink, m.ArrowNudgeX+4*m.U, m.PaddingX*2+m.Border*2)
}
func busyHoldButton(variant design.ButtonVariant, label string, active bool) ui.Element {
	c, m := ui.Current(), design.TactileButtonMetricsFor(design.SizeMD)
	b := applyButtonOpticalPaddingWithMetrics(applyButtonVariantStyle(styleButtonSize(design.Button("", variant), design.SizeMD), variant, design.SizeMD).Label(label), m, buttonIconNone)
	spinnerColor := design.TactileButtonTokensFor(variant, c != nil && ui.Untrack(c.Theme).Dark).Rest.Label
	b.Children(func() {
		if active {
			rowOf(0, func() {
				design.DotLoader(dots.PatternSpinner, m.IconSize, spinnerColor, trf("common.loading.action_busy", "label", label))
			},
				style.Width(max(m.IconSize, float32(math.Ceil(float64(cachedMeasureTextWidth(label, m.LabelSize, 600, false)))))), centerXY)
			return
		}
		tooltipOnParentIfTruncated(b, ui.Text(label).Style(style.FontSize(m.LabelSize), style.FontWeight(600), singleMin0), label, m.LabelSize, 600)
	})
	return b
}
func morphingLabelButton(key string, variant design.ButtonVariant, size design.ControlSize, label string) ui.Element {
	return sizedButton(variant, size, label).Key(key)
}
func stableFieldMessageSlot(hint, errMsg string) ui.Element {
	t, lineH, msgEl := design.TokensOf(), captionLineHeight(), ui.Element{}
	ui.Column().Style(fillMin0, style.MinHeight(lineH), sizeHeightTransition()).Children(func() {
		switch {
		case errMsg != "":
			msgEl = prettyText(errMsg).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.Danger.Fg)).Role(ui.RoleAlert)
		case hint != "":
			msgEl = prettyText(hint).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		default:
			ui.Box().Style(style.Height(lineH))
		}
	})
	return msgEl
}
func selectFieldStableHint[T comparable](name, description string, selected *T, options []design.NativeSelectOption[T]) {
	studioSelectField(studioSelectFieldSpec[T]{Name: name, Description: description, Selected: selected, Options: options, StableHint: true})
}
func elapsedPillMinWidth() float32 {
	return tabularSampleWidth(trf("common.elapsed.running", "duration", formatElapsedDurationFor(design.ContextLocale(), 59*time.Minute+59*time.Second)), design.TokensOf().Type.Caption, 400)
}
func attachUnderlineTabIndicator(list ui.Element, _ any, sig *ui.Signal[int], tabEls []ui.Element) {
	t, in, h := design.TokensOf(), design.TokensOf().Space.Inset.ControlCompact, float32(2)
	ui.Effect(func() { _ = sig.Get(); list.Repaint() })
	list.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if idx := sig.Peek(); idx >= 0 && idx < len(tabEls) && tabEls[idx].Valid() {
			b := tabEls[idx].LayoutBounds()
			if w := max(0, b.W-2*in); w > 0 {
				p.Fill(ui.Rect{X: b.X + in, Y: b.Y + b.H - h, W: w, H: h}, t.Color.Accent, h/2)
			}
		}
	})
}
