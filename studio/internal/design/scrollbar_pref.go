package design

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// ScrollbarVisibilityMode reflects the operating system preference for showing scrollbars.
type ScrollbarVisibilityMode uint8

const (
	// ScrollbarModeWhenScrolling hides overlay scrollbars at rest and reveals them on activity.
	ScrollbarModeWhenScrolling ScrollbarVisibilityMode = iota
	// ScrollbarModeAlways keeps overlay scrollbars visible at rest whenever content overflows.
	ScrollbarModeAlways
)

// String returns a human-readable identifier for m.
func (m ScrollbarVisibilityMode) String() string {
	switch m {
	case ScrollbarModeAlways:
		return "always"
	default:
		return "when-scrolling"
	}
}

const scrollbarPrefTTL = 5 * time.Second

var scrollbarPrefState = struct {
	mu           sync.Mutex
	overrideSet  bool
	overrideMode ScrollbarVisibilityMode
	initialized  bool
	refreshing   bool
	cached       ScrollbarVisibilityMode
	lastChecked  time.Time
}{
	cached: defaultPlatformScrollbarMode(),
}

// SetSystemScrollbarVisibilityOverride pins SystemScrollbarVisibilityMode for deterministic tests.
// Passing nil clears the override.
func SetSystemScrollbarVisibilityOverride(mode *ScrollbarVisibilityMode) {
	scrollbarPrefState.mu.Lock()
	defer scrollbarPrefState.mu.Unlock()
	if mode == nil {
		scrollbarPrefState.overrideSet = false
		return
	}
	scrollbarPrefState.overrideSet = true
	scrollbarPrefState.overrideMode = *mode
}

// SystemScrollbarVisibilityMode returns the cached OS scrollbar visibility preference without
// blocking UI frames. In test binaries it defaults to ScrollbarModeAlways unless overridden.
func SystemScrollbarVisibilityMode() ScrollbarVisibilityMode {
	scrollbarPrefState.mu.Lock()
	if scrollbarPrefState.overrideSet {
		m := scrollbarPrefState.overrideMode
		scrollbarPrefState.mu.Unlock()
		return m
	}
	if testing.Testing() {
		scrollbarPrefState.mu.Unlock()
		return ScrollbarModeAlways
	}
	mode := scrollbarPrefState.cached
	stale := !scrollbarPrefState.initialized || time.Since(scrollbarPrefState.lastChecked) >= scrollbarPrefTTL
	shouldRefresh := stale && !scrollbarPrefState.refreshing
	if shouldRefresh {
		scrollbarPrefState.refreshing = true
	}
	scrollbarPrefState.mu.Unlock()
	if shouldRefresh {
		go refreshScrollbarPrefWorker(nil)
	}
	return mode
}

// RefreshSystemScrollbarVisibilityMode asynchronously refreshes the cached OS scrollbar setting.
func RefreshSystemScrollbarVisibilityMode() {
	RefreshSystemScrollbarVisibilityModeAsync(nil)
}

// RefreshSystemScrollbarVisibilityModeAsync refreshes the OS scrollbar setting off the UI thread
// and invokes onChanged if the resolved mode changed.
func RefreshSystemScrollbarVisibilityModeAsync(onChanged func()) {
	scrollbarPrefState.mu.Lock()
	if scrollbarPrefState.overrideSet || testing.Testing() {
		scrollbarPrefState.mu.Unlock()
		return
	}
	if scrollbarPrefState.refreshing {
		scrollbarPrefState.mu.Unlock()
		return
	}
	scrollbarPrefState.refreshing = true
	scrollbarPrefState.mu.Unlock()
	go refreshScrollbarPrefWorker(onChanged)
}

func refreshScrollbarPrefWorker(onChanged func()) {
	detected := probePlatformScrollbarMode()
	var changed bool
	scrollbarPrefState.mu.Lock()
	changed = !scrollbarPrefState.initialized || scrollbarPrefState.cached != detected
	scrollbarPrefState.cached = detected
	scrollbarPrefState.initialized = true
	scrollbarPrefState.lastChecked = time.Now()
	scrollbarPrefState.refreshing = false
	scrollbarPrefState.mu.Unlock()
	if changed && onChanged != nil {
		onChanged()
	}
}

func parseDarwinScrollbarPref(raw string) ScrollbarVisibilityMode {
	if strings.EqualFold(strings.TrimSpace(raw), "Always") {
		return ScrollbarModeAlways
	}
	return ScrollbarModeWhenScrolling
}

func parseWindowsDynamicScrollbars(val uint32, ok bool) ScrollbarVisibilityMode {
	if !ok || val == 0 {
		return ScrollbarModeAlways
	}
	return ScrollbarModeWhenScrolling
}

func parseOtherScrollbarEnv(gtkOverlay string) ScrollbarVisibilityMode {
	if strings.TrimSpace(gtkOverlay) == "1" {
		return ScrollbarModeWhenScrolling
	}
	return ScrollbarModeAlways
}
