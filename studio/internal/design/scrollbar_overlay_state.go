package design

import (
	"time"

	"github.com/egoist/mygo/ui"
)

type parentViewportSlot struct {
	rect    ui.Rect
	scrollY float32
	active  bool
}

func parentScrollSlot() *parentViewportSlot {
	return windowState("design.parent_scroll_viewport", func() parentViewportSlot { return parentViewportSlot{} })
}

// WithParentScrollViewport exposes the enclosing vertical scroll viewport to descendant
// horizontal scroll blocks so they can pin sticky horizontal bars cleanly inside it.
func WithParentScrollViewport(viewport ui.Rect, scrollY float32, fn func()) {
	slot := parentScrollSlot()
	if slot == nil {
		fn()
		return
	}
	prev := *slot
	if viewport.W > 0 && viewport.H > 0 {
		*slot = parentViewportSlot{rect: viewport, scrollY: scrollY, active: true}
	}
	defer func() { *slot = prev }()
	fn()
}

// ParentScrollViewport returns the nearest enclosing vertical scroll viewport bounds and offset.
func ParentScrollViewport() (ui.Rect, float32, bool) {
	if slot := parentScrollSlot(); slot != nil && slot.active {
		return slot.rect, slot.scrollY, true
	}
	return ui.Rect{}, 0, false
}

type overlayAxisStateKey struct {
	key        string
	horizontal bool
}

type overlayAxisState struct {
	// Snapshot updated by ui.Effect so Draw never reads reactive signals.
	curX, curY   float32
	maxX, maxY   float32
	hostW, hostH float32
	scW, scH     float32
	highContrast bool
	reduced      bool
	accent       string
	lastTheme    *ui.Theme
	lastAccent   string
	lastHC       bool
	tokensReady  bool
	tokens       Tokens

	// Activity & animation state.
	lastOffset      float32
	offsetInited    bool
	lastStickyRelY  float32
	stickyRelInited bool
	lastActivity    time.Time
	easedThumbLen   float32
	lastFrameTime   time.Time
	hoverProgress   float32
	landmarkAlpha   float32

	// Pointer / drag state.
	hovered         bool
	dragging        bool
	dragStartPos    float32
	dragStartOff    float32
	dragThumbLen    float32
	dragTrackLen    float32
	dragViewLen     float32
	dragContent     float32
	pointerLocalX   float32
	pointerLocalY   float32
	pointerTracked  bool
	bubbleLabel     string
	dragEndTime     time.Time
	hoveredLandmark int

	// Cached axis geometry for pointer hit-testing.
	thumbStart float32
	thumbLen   float32
	trackLen   float32
	viewLen    float32
	contentLen float32
	maxOff     float32
	landmarks  []resolvedLandmark

	landmarkExpanded *ui.Signal[bool]
	collapseGen      uint64
	collapseSeq      uint64
	cancelCollapse   func()
}

func overlayAxisStateFor(key string, horizontal bool) *overlayAxisState {
	accent := AccentFor()
	initState := func() overlayAxisState {
		return overlayAxisState{
			hoveredLandmark:  -1,
			accent:           accent,
			landmarkExpanded: ui.NewSignal(false),
		}
	}
	var st *overlayAxisState
	if key != "" {
		st = windowState(overlayAxisStateKey{key: key, horizontal: horizontal}, initState)
	}
	if st == nil {
		v := initState()
		st = &v
	}
	if st.landmarkExpanded == nil {
		st.landmarkExpanded = ui.NewSignal(false)
	}
	return st
}
