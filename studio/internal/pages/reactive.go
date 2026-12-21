package pages

import (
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
)

func safeCurrentContext() (c *ui.Context) {
	defer func() { _ = recover() }()
	return ui.Current()
}

func currentTheme() *ui.Theme            { return ui.Untrack(ui.Current().Theme) }
func currentPreferences() ui.Preferences { return ui.Untrack(ui.Current().Preferences) }
func currentWindowSize() ui.Size         { return ui.Current().Size().Peek() }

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
			if ks, ok := k.(string); ok && strings.HasPrefix(ks, "pages.") {
				continue
			}
			cands = append(cands, item{key: k, lastUsed: e.lastUsed})
		}
		if len(cands) > 0 {
			slices.SortFunc(cands, func(a, b item) int {
				if a.lastUsed < b.lastUsed {
					return -1
				}
				if a.lastUsed > b.lastUsed {
					return 1
				}
				return 0
			})
			for i := range max(1, len(cands)/4) {
				delete(b.values, cands[i].key)
			}
		}
	}
	val := new(T)
	if init != nil {
		*val = init()
	}
	b.values[key] = pageCtxEntry{val: val, lastUsed: b.seq}
	return val
}

func isFixedPageScrollKey(key string) bool {
	switch key {
	case "overview", "chat", "services",
		"models", "models/installed", "models/downloadable",
		"engines",
		"benchmarks", "benchmarks/history", "detail",
		"reports", "reports/speed", "reports/speed-detail", "reports/sweeps", "reports/compare",
		"leaderboard", "space",
		"settings", "settings/about":
		return true
	default:
		return false
	}
}

func (s *viewState) touchPageScroll(key string) *ui.ScrollState {
	if s.scrolls == nil {
		s.scrolls = map[string]*ui.ScrollState{}
	}
	sc := s.scrolls[key]
	if sc == nil {
		sc = ui.NewScrollState()
		s.scrolls[key] = sc
	}
	if isFixedPageScrollKey(key) {
		return sc
	}
	if idx := slices.Index(s.scrollOrder, key); idx >= 0 {
		if idx != len(s.scrollOrder)-1 {
			copy(s.scrollOrder[idx:], s.scrollOrder[idx+1:])
			s.scrollOrder[len(s.scrollOrder)-1] = key
		}
	} else {
		s.scrollOrder = append(s.scrollOrder, key)
	}
	for len(s.scrollOrder) > maxDynamicPageScrolls {
		evict := s.scrollOrder[0]
		s.scrollOrder = s.scrollOrder[1:]
		if evict != key {
			delete(s.scrolls, evict)
		}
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

func (h *windowSignalHub) context() *ui.Context {
	if h == nil {
		return nil
	}
	return h.ctxWeak.Value()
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

func (h *windowSignalHub) clearPressHold() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.rootPressGen++
	h.rootPressHeld, h.elPressCount, h.pressHeld, h.pendingAsync, h.pendingFlushPending = false, 0, false, false, false
	h.mu.Unlock()
}

func (h *windowSignalHub) flushPendingAfterRelease() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.pressHeld || !h.pendingAsync {
		h.mu.Unlock()
		return
	}
	h.pendingAsync = false
	if safeCurrentContext() == nil {
		h.mu.Unlock()
		h.bump()
		return
	}
	h.pendingFlushPending = true
	if h.pendingFlushScheduled {
		h.mu.Unlock()
		return
	}
	h.pendingFlushScheduled = true
	h.mu.Unlock()
	ui.OnFrame(func(ui.Frame) bool {
		h.mu.Lock()
		h.pendingFlushScheduled = false
		if !h.pendingFlushPending {
			h.mu.Unlock()
			return false
		}
		h.pendingFlushPending = false
		if h.pressHeld {
			h.pendingAsync = true
			h.mu.Unlock()
			return false
		}
		h.mu.Unlock()
		h.bump()
		return false
	})
}

func (h *windowSignalHub) installPressGuard(c *ui.Context) {
	if h == nil || c == nil {
		return
	}
	h.mu.Lock()
	if h.pressHooked {
		h.mu.Unlock()
		return
	}
	h.pressHooked = true
	h.mu.Unlock()
	wp := weak.Make(c)
	c.Post(func() {
		if wp.Value() == nil {
			return
		}
		endRoot := func() {
			h.mu.Lock()
			if !h.rootPressHeld {
				h.mu.Unlock()
				return
			}
			gen := h.rootPressGen
			h.mu.Unlock()
			apply := func() {
				h.mu.Lock()
				if h.rootPressGen != gen {
					h.mu.Unlock()
					return
				}
				h.rootPressHeld = false
				h.pressHeld = h.elPressCount > 0
				h.mu.Unlock()
				h.flushPendingAfterRelease()
			}
			if ctx := wp.Value(); ctx != nil {
				ctx.Post(apply)
			} else {
				apply()
			}
		}
		design.AddWindowInputObserver(func(ev ui.InputEvent) {
			switch ev.Kind {
			case ui.InputPointerDown:
				h.mu.Lock()
				h.rootPressGen++
				h.rootPressHeld, h.pressHeld = true, true
				h.mu.Unlock()
			case ui.InputPointerUp:
				endRoot()
			}
		})
		design.AddWindowLeaveObserver(endRoot)
	})
}

func guardElementPress(el ui.Element) {
	if !el.Valid() {
		return
	}
	hub, c := activeWindowHub(), safeCurrentContext()
	if hub == nil || c == nil {
		return
	}
	wp := weak.Make(c)
	pressed := false
	release := func() {
		end := func() {
			hub.mu.Lock()
			if hub.elPressCount > 0 {
				hub.elPressCount--
			}
			hub.pressHeld = hub.elPressCount > 0 || hub.rootPressHeld
			hub.mu.Unlock()
			hub.flushPendingAfterRelease()
		}
		if ctx := wp.Value(); ctx != nil {
			ctx.Post(end)
		} else {
			end()
		}
	}
	el.OnPress(func(down bool) {
		if down == pressed {
			return
		}
		pressed = down
		if down {
			hub.mu.Lock()
			hub.elPressCount++
			hub.pressHeld = true
			hub.mu.Unlock()
			return
		}
		release()
	})
	ui.OnCleanup(func() {
		if pressed {
			pressed = false
			release()
		}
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
		st = &persistedSelectState{open: ui.NewSignal(false), query: ui.NewSignal("")}
		h.selects[ptr] = st
	}
	st.refs++
	reopen = st.open.Peek()
	var wp weak.Pointer[ui.Context]
	if c != nil {
		wp = weak.Make(c)
	}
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
		if ctx := wp.Value(); ctx != nil {
			ctx.Post(cleanup)
		} else {
			cleanup()
		}
	})
	return st.open, st.query, reopen
}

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
		initVal := *ptr
		state = &boundSignalState[T]{sig: ui.NewSignal(initVal), lastSynced: initVal}
		entry = &boundSignalEntry{
			sig: state, refs: 1,
			sync: func() {
				goVal := *ptr
				if goVal != state.lastSynced {
					state.lastSynced = goVal
					if state.sig.Peek() != goVal {
						state.goPushed, state.goPushedVal = true, goVal
						state.sig.Set(goVal)
					} else {
						state.goPushed = false
					}
					return
				}
				if sigVal := state.sig.Peek(); sigVal != state.lastSynced {
					*ptr, state.lastSynced, state.goPushed = sigVal, sigVal, false
					for _, l := range slices.Clone(state.listeners) {
						if l == nil {
							continue
						}
						l.firedForSync, l.syncedVal = true, sigVal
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
		*ptr, state.lastSynced, state.goPushed = v, v, false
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
	if !slices.Contains(s.boundHubs, hub) {
		s.boundHubs = append(s.boundHubs, hub)
	}
}

func (s *viewState) snapshotBoundHubs() []*windowSignalHub {
	if s == nil {
		return nil
	}
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	return slices.Clone(s.boundHubs)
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
		if safeCurrentContext() == nil || s.deferIfPressHeld() {
			_ = s.deferIfPressHeld()
			return
		}
		s.notify()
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
	if s == nil || hub == nil || hub.deferIfPressHeld() {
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

// --- Lightweight text width & async log tail helpers ---

type textMeasureKey struct {
	text, font, lang string
	size, rem        float32
	weight           int
	tabular          bool
}

type textMeasureCache struct {
	widths  map[textMeasureKey]float32
	heights map[textMeasureKey]float32
}

func textMeasureStyle(font string, size float32, weight int, tabular bool) style.Attr {
	attrs := []style.Attr{style.FontSize(size)}
	if font != "" {
		attrs = append(attrs, style.Font(font))
	}
	if weight > 0 {
		attrs = append(attrs, style.FontWeight(style.Weight(weight)))
	}
	if tabular {
		attrs = append(attrs, style.FontFeatures("tnum"))
	}
	return style.Of(attrs...)
}

func cachedMeasureTextWidth(text string, size float32, weight int, tabular bool) float32 {
	c := ui.Current()
	if text == "" || c == nil {
		return 0
	}
	th := c.Theme()
	cache := pageWindowState("pages.text_measure_cache", func() textMeasureCache {
		return textMeasureCache{widths: make(map[textMeasureKey]float32, 64), heights: make(map[textMeasureKey]float32, 8)}
	})
	key := textMeasureKey{text: text, font: th.Font, lang: uiLang(), size: size, rem: th.Rem(1), weight: weight, tabular: tabular}
	if cache != nil {
		if w, ok := cache.widths[key]; ok {
			return w
		}
		if len(cache.widths) >= maxTextMeasureEntries {
			clear(cache.widths)
		}
	}
	w := c.ShapeText(text, textMeasureStyle(th.Font, size, weight, tabular), 0).Width
	if cache != nil {
		cache.widths[key] = w
	}
	return w
}

func cachedSingleLineHeight(size float32) float32 {
	c := ui.Current()
	if c == nil {
		return 0
	}
	th := c.Theme()
	cache := pageWindowState("pages.text_measure_cache", func() textMeasureCache {
		return textMeasureCache{widths: make(map[textMeasureKey]float32, 64), heights: make(map[textMeasureKey]float32, 8)}
	})
	key := textMeasureKey{font: th.Font, lang: uiLang(), size: size, rem: th.Rem(1)}
	if cache != nil {
		if h, ok := cache.heights[key]; ok {
			return h
		}
		if len(cache.heights) >= 64 {
			clear(cache.heights)
		}
	}
	st := textMeasureStyle(th.Font, size, 0, false)
	h := max(c.ShapeText("Ag", st, 0).Height, c.ShapeText(l10n.T(l10n.LanguageZhHans, "common.save"), st, 0).Height)
	if cache != nil {
		cache.heights[key] = h
	}
	return h
}

func cachedMeasuredLineHeight(size, floor float32) float32 {
	return max(floor, float32(math.Ceil(float64(cachedSingleLineHeight(size)))))
}

type logTailEntry struct {
	text      string
	err       error
	loaded    bool
	loading   bool
	fetchedAt time.Time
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
	if entry.loading {
		s.logTails.mu.Unlock()
		return entry.text, entry.err, entry.loaded
	}
	if s.win == nil && s.updateWindow == nil {
		s.logTails.mu.Unlock()
		tail, err := read()
		s.storeLogTail(key, tail, err, now)
		return tail, err, true
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		s.logTails.mu.Unlock()
		return entry.text, entry.err, entry.loaded
	}
	entry.loading = true
	s.setLogTailEntryLocked(key, entry)
	s.logTails.mu.Unlock()
	go func() {
		tail, err := read()
		fetchedAt := time.Now()
		s.logTails.mu.Lock()
		prev := s.logTails.entries[key]
		sameErr := (prev.err == nil && err == nil) || (prev.err != nil && err != nil && prev.err.Error() == err.Error())
		if prev.loaded && prev.text == tail && sameErr {
			prev.loading, prev.fetchedAt = false, fetchedAt
			s.setLogTailEntryLocked(key, prev)
			s.logTails.mu.Unlock()
			return
		}
		s.logTails.mu.Unlock()
		s.updateViewIfActive(func() {
			s.storeLogTail(key, tail, err, fetchedAt)
			s.backfillFeedbackLogTail(key, tail)
		})
	}()
	return entry.text, entry.err, entry.loaded
}

func (s *viewState) peekLoadedLogTail(key string) (string, bool) {
	if key == "" {
		return "", false
	}
	s.logTails.mu.Lock()
	defer s.logTails.mu.Unlock()
	entry, ok := s.logTails.entries[key]
	return entry.text, ok && entry.loaded
}

func (s *viewState) storeLogTail(key, text string, err error, at time.Time) {
	s.logTails.mu.Lock()
	defer s.logTails.mu.Unlock()
	s.setLogTailEntryLocked(key, logTailEntry{text: text, err: err, loaded: true, fetchedAt: at})
}

func (s *viewState) setLogTailEntryLocked(key string, entry logTailEntry) {
	if s.logTails.entries == nil {
		s.logTails.entries = map[string]logTailEntry{}
	}
	if _, exists := s.logTails.entries[key]; !exists && len(s.logTails.entries) >= logTailCacheLimit {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range s.logTails.entries {
			if !v.loading && (oldestKey == "" || v.fetchedAt.Before(oldestAt)) {
				oldestKey, oldestAt = k, v.fetchedAt
			}
		}
		if oldestKey != "" {
			delete(s.logTails.entries, oldestKey)
		}
	}
	s.logTails.entries[key] = entry
}

// --- Live elapsed text timer ---

func liveElapsedSignal(c *ui.Context, startedAt string, format func(time.Duration) string, nowFn func() time.Time) (*ui.Signal[string], string) {
	raw := strings.TrimSpace(startedAt)
	if raw == "" || format == nil {
		return nil, ""
	}
	started, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, ""
	}
	var wp weak.Pointer[ui.Context]
	if c != nil {
		wp = weak.Make(c)
	}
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
	sig := ui.NewSignal(initial)
	var cancel func()
	stopped := false
	var schedule func()
	schedule = func() {
		if stopped {
			return
		}
		ctx := wp.Value()
		if ctx == nil {
			return
		}
		wait := max(time.Millisecond, time.Second-(elapsedAt(readNow())%time.Second))
		cancel = ctx.After(wait, func() {
			cancel = nil
			if !stopped {
				sig.Set(format(elapsedAt(readNow())))
				schedule()
			}
		})
	}
	schedule()
	ui.OnCleanup(func() {
		stopped = true
		if cancel != nil {
			cancel()
			cancel = nil
		}
	})
	return sig, initial
}

func renderLiveElapsedText(startedAt string, format func(time.Duration) string, nowFn func() time.Time, attrs ...style.Attr) ui.Element {
	sig, initial := liveElapsedSignal(safeCurrentContext(), startedAt, format, nowFn)
	if sig != nil {
		return ui.Textf("%s", sig).Style(attrs...)
	}
	if initial != "" {
		return ui.Text(initial).Style(attrs...)
	}
	return ui.Element{}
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
	scroll        *ui.ScrollState
	autoFollow    bool
	autoFollowSig *ui.Signal[bool]
	initialized   bool
	lastY         float32
	lastMaxY      float32
}

func newStreamFollowState() streamFollowState {
	return streamFollowState{scroll: ui.NewScrollState(), autoFollow: true, autoFollowSig: ui.NewSignal(true).OwnedWrite(), initialized: true}
}

func (f *streamFollowState) scrollState() *ui.ScrollState {
	if f.scroll == nil {
		f.scroll = ui.NewScrollState()
	}
	return f.scroll
}

func (f *streamFollowState) followSignal() *ui.Signal[bool] {
	if f.autoFollowSig == nil {
		f.autoFollowSig = ui.NewSignal(!f.initialized || f.autoFollow).OwnedWrite()
	}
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
	if !f.initialized {
		f.initialized = true
		f.setAutoFollow(true)
	}
	f.updateScroll(ui.Untrack(sc.Y), ui.Untrack(sc.MaxY))
	if active && f.autoFollow {
		sc.ScrollTo(0, math.MaxFloat32)
	}
}

func (f *streamFollowState) watchScroll(active func() bool) {
	sc := f.scrollState()
	ui.Watch(func() [2]float32 { return [2]float32{sc.Y(), sc.MaxY()} }, func(cur, _ [2]float32) {
		f.updateScroll(cur[0], cur[1])
		if active != nil && active() && f.autoFollow && cur[1] > cur[0]+1 {
			sc.ScrollTo(0, math.MaxFloat32)
		}
	})
}

func (f *streamFollowState) jumpToLatest() {
	f.setAutoFollow(true)
	f.scrollState().ScrollTo(0, math.MaxFloat32)
}

func (f *streamFollowState) showJumpButton() bool {
	sc := f.scrollState()
	maxY, y := sc.MaxY(), sc.Y()
	return !f.followSignal().Get() && maxY > 48 && (maxY-y) > 48
}

func renderJumpToLatestPill(key string, onClick func()) {
	t := design.TokensOf()
	jumpLabel := tr("chat.action.scroll_bottom")
	ui.Row().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(10), style.Justify(style.Center)).PassThrough(true).Children(func() {
		btn := ui.ButtonBase().Key(key).Style(
			style.MinHeight(28), style.Padding(0, t.Space.Inset.ControlX, 0, t.Space.Inset.ControlCompact),
			style.Align(style.Center), style.Justify(style.Center), style.Radius(t.Radius.Full),
			style.Background(t.Color.Elevated), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault),
			style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong)),
		).Label(jumpLabel)
		design.ApplyShadow(btn, t.Elevation.XS)
		if onClick != nil {
			btn.OnClick(onClick)
		}
		btn.Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				design.Icon(remixicon.ChevronDown).Style(style.Width(13), style.Height(13), style.TextColor(t.Color.FgPrimary)).Role(ui.RoleNone)
				ui.Text(jumpLabel).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
			})
		})
	})
}

func (s *viewState) syncCaseResponseBuffer(item caseDetailItem) *design.StreamBuffer {
	if item.IsReport {
		return nil
	}
	buf := s.streams.Sync("case-resp-"+item.Key, item.Response, item.IsLiveStreaming)
	if item.StateKind != design.StateDanger && buf.ConsumeCompletionAnnouncement() {
		ui.Current().Announce(tr("chat.status.response_ready"))
	}
	return buf
}

func renderStreamedScrollWrap(scrollKey string, buf *design.StreamBuffer, content func()) {
	type streamFollowKey struct{ key string }
	wrap := ui.Box().Key("wrap-"+scrollKey).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0))
	follow := pageWindowState(streamFollowKey{key: scrollKey}, newStreamFollowState)
	if follow == nil {
		st := newStreamFollowState()
		follow = &st
	}
	activeFn := func() bool { return buf != nil && (buf.Streaming() || !buf.Settled()) }
	follow.sync(activeFn())
	follow.watchScroll(activeFn)
	wrap.Children(func() {
		ui.ScrollView().Key(scrollKey).Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(follow.scrollState()).Children(content)
		ui.Show(follow.showJumpButton, func() { renderJumpToLatestPill("jump-"+scrollKey, follow.jumpToLatest) })
	})
}

func renderStreamedBodyWithWait(key string, buf *design.StreamBuffer, font ui.Font, color style.Color, waitLabel string) {
	c, t := ui.Current(), design.TokensOf()
	dark, reduced := c != nil && ui.Untrack(c.Theme).Dark, !design.MotionAnimated()
	visible := buf.VisibleText()
	hasVisible, showWait := strings.TrimSpace(visible) != "", buf.WaitActive(c.Now())
	ui.Box().Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
		if hasVisible {
			design.StreamText(visible, design.StreamTextOptions{Key: key, Font: font, Color: color, Dark: dark, Reduced: reduced, Selectable: true, Buffer: buf})
		}
		if showWait {
			waitOpts := design.StreamWaitOptions{
				Key: key, Label: waitLabel, Font: ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 500},
				Ink: t.Color.FgPrimary, Dark: dark, Reduced: reduced, Buffer: buf, Overlayed: hasVisible,
			}
			if hasVisible {
				ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0)).PassThrough(true).Children(func() {
					design.StreamWaitIndicator(waitOpts)
				})
			} else {
				design.StreamWaitIndicator(waitOpts)
			}
		}
	})
}

// --- Scrollbar overlay & landmarks ---

type pageOverlayLandmarkEntry struct {
	id uint64
	lm design.ScrollbarLandmark
}

type pageOverlayRegistry struct {
	rev        *ui.Signal[uint64]
	generation uint64
	nextID     uint64
	building   bool
	scrollEl   ui.Element
	scrollSt   *ui.ScrollState
	landmarks  []pageOverlayLandmarkEntry
	groupLabel func(scrollY float32) string
}

func pageOverlaySlot() *pageOverlayRegistry {
	return pageWindowState("pages.page_overlay_registry", func() pageOverlayRegistry {
		return pageOverlayRegistry{rev: ui.NewSignal(uint64(0))}
	})
}

func notifyOverlayRegistry(reg *pageOverlayRegistry) {
	if reg == nil || reg.building || reg.rev == nil {
		return
	}
	rev := reg.rev
	if c := ui.Current(); c != nil {
		c.Post(func() { rev.Update(func(n uint64) uint64 { return n + 1 }) })
		return
	}
	rev.Update(func(n uint64) uint64 { return n + 1 })
}

func registerPageLandmark(label, preview, tag string, target ui.Element) {
	reg := pageOverlaySlot()
	if label == "" || reg == nil {
		return
	}
	reg.nextID++
	id, gen := reg.nextID, reg.generation
	reg.landmarks = append(reg.landmarks, pageOverlayLandmarkEntry{
		id: id, lm: design.ScrollbarLandmark{Label: label, Preview: preview, Tag: tag, Target: target},
	})
	notifyOverlayRegistry(reg)
	c := ui.Current()
	ui.OnCleanup(func() {
		if reg.generation != gen {
			return
		}
		for i, entry := range reg.landmarks {
			if entry.id == id {
				reg.landmarks = append(reg.landmarks[:i], reg.landmarks[i+1:]...)
				if !reg.building && reg.rev != nil && c != nil {
					rev := reg.rev
					c.Post(func() { rev.Update(func(n uint64) uint64 { return n + 1 }) })
				}
				break
			}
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
	el := ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0))
	el.Children(body)
	registerPageLandmark(label, "", "", el)
}

func renderPageScrollOverlay(page string, pageSt *ui.ScrollState, swap design.ViewSwap, body func()) {
	if pageSt == nil {
		pageSt = ui.NewScrollState()
	}
	host := ui.Column().Key("page-scroll-host-"+page).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill))
	swap.Enter(host)
	reg := pageOverlaySlot()
	if reg != nil {
		reg.generation++
		reg.landmarks, reg.groupLabel, reg.scrollEl, reg.scrollSt = reg.landmarks[:0], nil, ui.Element{}, nil
	}
	host.Children(func() {
		scroll := ui.ScrollView().Key(page).Style(
			style.Grow(1), style.MinHeight(0), style.Width(style.Fill),
			style.Padding(func() style.Edges {
				t := design.TokensOf()
				return style.Pad(t.Space.Inset.NestedY, t.Space.Inset.Page, t.Space.Inset.Page, t.Space.Inset.Page)
			}),
		).TrackScroll(pageSt).Scrollbars(false)
		scrollRect := scroll.Bounds()
		if scrollRect.W <= 0 || scrollRect.H <= 0 {
			scrollRect = scroll.LayoutBounds()
		}
		if reg != nil {
			reg.scrollEl, reg.scrollSt, reg.building = scroll, pageSt, true
			ui.OnCleanup(func() {
				if reg.scrollEl == scroll {
					reg.scrollEl = ui.Element{}
				}
			})
		}
		scroll.Children(func() { design.WithParentScrollViewport(scrollRect, ui.Untrack(pageSt.Y), body) })
		if reg != nil {
			reg.building = false
		}
		ui.Dynamic(func() {
			var landmarks []design.ScrollbarLandmark
			var groupLabel func(float32) string
			if reg != nil {
				if reg.rev != nil {
					_ = reg.rev.Get()
				}
				if len(reg.landmarks) > 0 {
					landmarks = make([]design.ScrollbarLandmark, len(reg.landmarks))
					for i, e := range reg.landmarks {
						landmarks[i] = e.lm
					}
				}
				groupLabel = reg.groupLabel
			}
			design.RenderOverlayScrollbars(host, scroll, design.OverlayScrollbarOptions{
				Key: "page-" + page, Scroll: pageSt, Vertical: true,
				SurfaceColor: design.TokensOf().Color.Canvas, Landmarks: landmarks, GroupLabel: groupLabel,
			})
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
		r := sc.Bounds()
		if r.H <= 0 {
			r = sc.LayoutBounds()
		}
		var curY float32
		if scrollY != nil {
			curY = ui.Untrack(scrollY)
		}
		return lookupGroupLabelRect(r, curY, copied, contentY)
	}
}

func buildGroupLabelLookupFromParent(anchors []scrollGroupAnchor) func(float32) string {
	if len(anchors) == 0 {
		return nil
	}
	if reg := pageOverlaySlot(); reg != nil && reg.scrollEl.Valid() {
		var scrollY func() float32
		if reg.scrollSt != nil {
			scrollY = reg.scrollSt.Y
		}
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
	var best string
	var prevLabel string
	for _, a := range anchors {
		if a.label == "" || !a.target.Valid() {
			continue
		}
		b := a.target.Bounds()
		if b.W <= 0 && b.H <= 0 {
			b = a.target.LayoutBounds()
		}
		if b.W <= 0 && b.H <= 0 || a.label == prevLabel {
			continue
		}
		prevLabel = a.label
		topY := max(0, (b.Y-scRect.Y)+curScrollY)
		if best == "" || topY <= contentY {
			best = a.label
		} else {
			break
		}
	}
	return best
}

type horizontalOverlayOptions struct {
	SurfaceColor     style.Color
	FadeWidth        float32
	StickyHorizontal bool
	ReserveBottomPad bool
}

func studioHorizontalOverlayScroll(key string, opts horizontalOverlayOptions, build func()) ui.Element {
	type hscrollStateKey struct{ key string }
	t := design.TokensOf()
	host := ui.Column().Key("hscroll-host-"+key).Style(style.Width(style.Fill), style.MinWidth(0))
	var st *ui.ScrollState
	if slot := pageWindowState(hscrollStateKey{key: key}, ui.NewScrollState); slot != nil {
		st = *slot
	}
	if st == nil {
		st = ui.NewScrollState()
	}
	fadeW := opts.FadeWidth
	if fadeW <= 0 {
		fadeW = 24
	}
	surfaceColor := opts.SurfaceColor
	if !surfaceColor.IsSet() || surfaceColor.A == 0 {
		surfaceColor = t.Color.Surface
	}
	host.Children(func() {
		sc := ui.ScrollView().Style(
			style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill), style.MinWidth(0),
		).Key("hscroll-sc-" + key).TrackScroll(st).Scrollbars(false)
		ui.Effect(func() {
			x, maxX := st.X(), st.MaxX()
			fadeFrac := float32(0.08)
			if hostW := host.Size().Get().Width; hostW > 0 {
				fadeFrac = min(0.16, max(0.04, fadeW/hostW))
			}
			if g, ok := horizontalFadeMask(x > 1, maxX > 1 && x < maxX-1, fadeFrac); ok {
				sc.Mask(ui.Mask{Image: g})
			} else {
				sc.Mask()
			}
		})
		sc.Children(func() {
			if opts.ReserveBottomPad {
				ui.Box().Style(style.NoShrink(true), style.Padding(func() style.Edges {
					if st.MaxX() > 0.5 {
						return style.Pad(0, 0, scrollbarGutter, 0)
					}
					return style.Edges{}
				})).Children(build)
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

func buildChatTurnLandmarks(messages []core.ChatMessage, targets map[string]ui.Element) []design.ScrollbarLandmark {
	var out []design.ScrollbarLandmark
	for i := 0; i < len(messages); i++ {
		msg := messages[i]
		if msg.Role != "user" {
			continue
		}
		label := truncateLandmarkText(firstNonEmptyLine(msg.Content), 52)
		if label == "" {
			continue
		}
		var preview, tag string
		if i+1 < len(messages) && messages[i+1].Role != "user" {
			preview, tag = summarizeChatMarkdownReply(messages[i+1].Content, 110)
		}
		out = append(out, design.ScrollbarLandmark{Label: label, Preview: preview, Tag: tag, Target: targets[msg.ID]})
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
	cleanInline := func(s string) string {
		s = strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(s, "`", ""), "**", ""), "__", "")
		return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	}
	var parts []string
	var hasCode, hasTable bool
	for _, blk := range parseMarkdownBlocks(raw) {
		switch blk.kind {
		case mdCode:
			hasCode = true
		case mdTable:
			hasTable = true
		case mdParagraph, mdHeading, mdQuote:
			if len(parts) < 2 {
				if clean := cleanInline(blk.text); clean != "" {
					parts = append(parts, clean)
				}
			}
		case mdBulletList, mdOrderedList:
			for _, item := range blk.items {
				if len(parts) >= 2 {
					break
				}
				if clean := cleanInline(item); clean != "" {
					parts = append(parts, clean)
				}
			}
		}
	}
	switch {
	case hasCode && hasTable:
		tag = tr("chat.landmark.tag.code_table")
	case hasCode:
		tag = tr("chat.landmark.tag.code")
	case hasTable:
		tag = tr("chat.landmark.tag.table")
	}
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
	yy, ym, yd := now.AddDate(0, 0, -1).Date()
	if yy == y2 && ym == m2 && yd == d2 {
		return tr("common.date.yesterday")
	}
	if y1 == y2 {
		return at.Format(tr("common.date.month_day"))
	}
	return at.Format(tr("common.date.year_month_day"))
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
func kvLabelWidth() float32 { return design.KVLabelWidth() }

func tactileButtonHorizontalChrome(variant design.ButtonVariant, m design.TactileButtonMetrics) float32 {
	if variant == design.ButtonLink {
		return m.ArrowNudgeX + 4*m.U
	}
	return m.PaddingX*2 + m.Border*2
}

func busyHoldButton(variant design.ButtonVariant, label string, active bool) ui.Element {
	c := ui.Current()
	m := design.TactileButtonMetricsFor(design.SizeMD)
	b := applyButtonVariantStyle(styleButtonSize(design.Button("", variant), design.SizeMD), variant, design.SizeMD).Label(label)
	applyButtonOpticalPaddingWithMetrics(b, m, buttonIconNone)
	dark := c != nil && ui.Untrack(c.Theme).Dark
	spinnerColor := design.TactileButtonTokensFor(variant, dark).Rest.Label
	b.Children(func() {
		if active {
			innerW := max(m.IconSize, float32(math.Ceil(float64(cachedMeasureTextWidth(label, m.LabelSize, 600, false)))))
			ui.Row().Style(style.Width(innerW), style.Justify(style.Center), style.Align(style.Center)).Children(func() {
				design.DotLoader(dots.PatternSpinner, m.IconSize, spinnerColor, trf("common.loading.action_busy", "label", label))
			})
			return
		}
		lblEl := ui.Text(label).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.MinWidth(0), style.SingleLine(true))
		tooltipOnParentIfTruncated(b, lblEl, label, m.LabelSize, 600)
	})
	return b
}

func morphingLabelButton(key string, variant design.ButtonVariant, size design.ControlSize, label string) ui.Element {
	return sizedButton(variant, size, label).Key(key)
}

func stableFieldMessageSlot(hint, errMsg string) ui.Element {
	t := design.TokensOf()
	lineH := captionLineHeight()
	var msgEl ui.Element
	ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(lineH), sizeHeightTransition()).Children(func() {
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
	t := design.TokensOf()
	sample := trf("common.elapsed.running", "duration", formatElapsedDurationFor(design.ContextLocale(), 59*time.Minute+59*time.Second))
	return tabularSampleWidth(sample, t.Type.Caption, 400)
}

func attachUnderlineTabIndicator(list ui.Element, _ any, sig *ui.Signal[int], tabEls []ui.Element) {
	t := design.TokensOf()
	in, h := t.Space.Inset.ControlCompact, float32(2)
	ui.Effect(func() {
		_ = sig.Get()
		list.Repaint()
	})
	list.DrawOver(func(p *ui.Painter, r ui.Rect) {
		idx := sig.Peek()
		if idx < 0 || idx >= len(tabEls) || !tabEls[idx].Valid() {
			return
		}
		b := tabEls[idx].LayoutBounds()
		if w := max(0, b.W-2*in); w > 0 {
			p.Fill(ui.Rect{X: b.X + in, Y: b.Y + b.H - h, W: w, H: h}, t.Color.Accent, h/2)
		}
	})
}
