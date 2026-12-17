package design

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

// ScrollbarLandmark describes a section or turn marker rendered alongside a vertical overlay bar.
type ScrollbarLandmark struct {
	Label   string
	Preview string
	Tag     string
	OffsetY float32
	Handle  *ui.Handle
}

// OverlayScrollbarOptions configures RenderOverlayScrollbars.
type OverlayScrollbarOptions struct {
	Key              string
	Scroll           *ui.ScrollState
	Vertical         bool
	Horizontal       bool
	HitZoneWidth     float32 // defaults to ScrollbarHitZoneWidth (16)
	TopInset         float32
	BottomInset      float32
	RightInset       float32
	LeftInset        float32
	StickyHorizontal bool
	ParentViewport   ui.Rect  // enclosing vertical scroller viewport in window DIPs
	SurfaceColor     ui.Color // surface ring color while sticky horizontal bar floats over content
	Landmarks        []ScrollbarLandmark
	GroupLabel       func(scrollY float32) string
	OnUserScroll     func()
}

type parentViewportSlot struct {
	rect    ui.Rect
	scrollY float32
	active  bool
}

func parentScrollSlot(c *ui.Context) *parentViewportSlot {
	if c == nil {
		return nil
	}
	root := c.Root()
	if !root.Valid() {
		return nil
	}
	return ui.Local(root, "design.parent_scroll_viewport", func() parentViewportSlot { return parentViewportSlot{} })
}

// WithParentScrollViewport exposes the enclosing vertical scroll viewport to descendant
// horizontal scroll blocks so they can pin sticky horizontal bars cleanly inside it.
func WithParentScrollViewport(c *ui.Context, viewport ui.Rect, scrollY float32, fn func()) {
	slot := parentScrollSlot(c)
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
func ParentScrollViewport(c *ui.Context) (ui.Rect, float32, bool) {
	if slot := parentScrollSlot(c); slot != nil && slot.active {
		return slot.rect, slot.scrollY, true
	}
	return ui.Rect{}, 0, false
}

type overlayAxisState struct {
	lastOffset           float32
	committedParentY     float32
	lastBuiltParentY     float32
	lastSeenHostY        float32
	parentInited         bool
	offsetInited         bool
	lastActivity    time.Time
	easedThumbLen   float32
	lastFrameTime   time.Time
	hoverProgress   float32
	landmarkAlpha   float32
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
}

// RenderOverlayScrollbars renders Studio's thin, capped, OS-aware overlay scrollbar tracks
// as Absolute siblings inside host, synced to sc and opts.Scroll.
func RenderOverlayScrollbars(c *ui.Context, host, sc ui.Element, opts OverlayScrollbarOptions) {
	if opts.Scroll == nil || !host.Valid() || !sc.Valid() {
		return
	}
	if opts.HitZoneWidth <= 0 {
		opts.HitZoneWidth = ScrollbarHitZoneWidth
	}
	hasV := opts.Vertical && opts.Scroll.MaxY > 0.5
	hasH := opts.Horizontal && opts.Scroll.MaxX > 0.5
	if !hasV && !hasH {
		return
	}
	corner := float32(0)
	if hasV && hasH {
		corner = ScrollbarGutter
	}
	if hasV {
		renderOverlayAxisBar(c, host, sc, opts, false, corner)
	}
	if hasH {
		renderOverlayAxisBar(c, host, sc, opts, true, corner)
	}
}

func renderOverlayAxisBar(c *ui.Context, host, sc ui.Element, opts OverlayScrollbarOptions, horizontal bool, corner float32) {
	axisTag := "v"
	if horizontal {
		axisTag = "h"
	}
	st := ui.Local(host, "overlay-sb-"+opts.Key+"-"+axisTag, func() overlayAxisState {
		return overlayAxisState{hoveredLandmark: -1}
	})
	now := c.Now()
	dt := frameDeltaSeconds(st, now)
	prefs := c.Preferences()
	reduced := prefs.ReduceMotion || MotionInstant(c)
	highContrast := prefs.HighContrast
	th := c.Theme()
	sbStyle := th.ScrollbarStyle.Resolve(th)
	t := TokensOf(c)

	hostRect := elementRect(host)
	scRect := elementRect(sc)
	scroll := opts.Scroll

	var viewLen, maxOff, curOff, trackLen float32
	if horizontal {
		viewLen = scRect.W
		maxOff = scroll.MaxX
		curOff = scroll.X
		trackLen = max(0, hostRect.W-opts.LeftInset-opts.RightInset-corner)
	} else {
		viewLen = scRect.H
		maxOff = scroll.MaxY
		curOff = scroll.Y
		trackLen = max(0, hostRect.H-opts.TopInset-opts.BottomInset-corner)
	}
	contentLen := viewLen + maxOff
	// Section 4: Sticky horizontal positioning inside parent vertical scroller.
	stuck := false
	bottomOffset := opts.BottomInset
	parentRect := opts.ParentViewport
	var parentScrollY float32
	hasParent := false
	if horizontal && opts.StickyHorizontal {
		if parentRect.W <= 0 || parentRect.H <= 0 {
			if pr, py, ok := ParentScrollViewport(c); ok {
				parentRect, parentScrollY, hasParent = pr, py, true
			}
		} else {
			hasParent = true
		}
	}
	parentDelta := float32(0)
	if hasParent {
		if !st.parentInited {
			st.committedParentY = parentScrollY
			st.lastBuiltParentY = parentScrollY
			st.lastSeenHostY = hostRect.Y
			st.parentInited = true
		} else if absDiff(hostRect.Y, st.lastSeenHostY) > 0.25 {
			// hostRect.Y only changes after layout commits a prior frame; advance committedParentY
			// once per committed frame so multi-pass builds in the same frame keep the same delta.
			st.committedParentY = st.lastBuiltParentY
			st.lastSeenHostY = hostRect.Y
		}
		parentDelta = parentScrollY - st.committedParentY
		st.lastBuiltParentY = parentScrollY
	}
	parentMoved := absDiff(parentDelta, 0) > 0.25

	if viewLen <= 0 || maxOff <= 0.5 || trackLen <= 0 {
		return
	}

	if horizontal && opts.StickyHorizontal && hasParent && parentRect.W > 0 && parentRect.H > 0 && hostRect.H > 0 {
		// hostRect.Y was committed at committedParentY; compensate by -parentDelta so the
		// sticky bar tracks the visible bottom edge on the very same frame without lagging.
		effectiveHostY := hostRect.Y - parentDelta
		visTop := max(effectiveHostY, parentRect.Y)
		visBot := min(effectiveHostY+hostRect.H, parentRect.Y+parentRect.H)
		if effectiveHostY+hostRect.H > visBot+1 && visBot-visTop >= 32 {
			stuck = true
			bottomOffset = (effectiveHostY + hostRect.H) - visBot
		}
	}

	// Track scroll & parent-scroll activity for WhenScrolling auto-hide.
	if !st.offsetInited {
		st.offsetInited = true
		st.lastOffset = curOff
	} else if absDiff(curOff, st.lastOffset) > 0.25 || (stuck && parentMoved) {
		st.lastOffset = curOff
		st.lastActivity = now
	}

	// Resolve landmarks along the vertical track.
	var landmarks []resolvedLandmark
	if !horizontal && len(opts.Landmarks) > 0 {
		landmarks = resolveLandmarks(c, opts.Landmarks, scRect, scroll.Y, viewLen, contentLen, trackLen)
	}

	// Compute target thumb length (40% cap, 32px floor) & exponential easing.
	_, targetLen := ComputeScrollbarThumb(trackLen, viewLen, contentLen, curOff, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
	thumbLen := targetLen
	if st.dragging && st.dragThumbLen > 0 {
		thumbLen = st.dragThumbLen
	} else if reduced || st.easedThumbLen <= 0 {
		st.easedThumbLen = targetLen
		thumbLen = targetLen
	} else {
		st.easedThumbLen = EaseScrollbarThumbLength(st.easedThumbLen, targetLen, dt)
		if absDiff(st.easedThumbLen, targetLen) < 0.35 {
			st.easedThumbLen = targetLen
		} else {
			c.After(16 * time.Millisecond)
		}
		thumbLen = st.easedThumbLen
	}
	thumbStart := thumbStartForLen(trackLen, thumbLen, curOff, maxOff, ScrollbarEndInset)

	// Hit-zone container positioned at the edge without occupying layout width.
	hitW := opts.HitZoneWidth
	trackBoxW := hitW
	hasLandmarks := len(landmarks) > 0
	if hasLandmarks && (st.landmarkAlpha > 0.02 || st.dragging) {
		trackBoxW = max(hitW, landmarkStripWidth)
	}

	bar := ui.Box(c.Key("overlay-bar-" + opts.Key + "-" + axisTag)).Absolute().KeepFocus()
	if horizontal {
		bar.Left(opts.LeftInset).Right(opts.RightInset + corner).Bottom(bottomOffset).Height(hitW)
	} else {
		bar.Top(opts.TopInset).Bottom(opts.BottomInset + corner).Right(opts.RightInset).Width(trackBoxW)
	}

	hovered := bar.Hovered()
	if hovered || st.dragging {
		st.lastActivity = now
	}
	if !hovered && !st.dragging {
		st.pointerTracked = false
		st.hoveredLandmark = -1
	}

	// Compute visibility alpha per OS preference (Always vs WhenScrolling).
	mode := SystemScrollbarVisibilityMode()
	visAlpha, animatingVis := computeVisibilityAlpha(mode, hovered || st.dragging, st.lastActivity, now, reduced)
	if animatingVis {
		c.After(16 * time.Millisecond)
	}
	if mode == ScrollbarModeWhenScrolling && !hovered && !st.dragging && !st.lastActivity.IsZero() {
		elapsed := now.Sub(st.lastActivity)
		if elapsed < ScrollbarFadeDelay {
			c.After(max(16*time.Millisecond, ScrollbarFadeDelay-elapsed))
		}
	}

	// Animate hover widening (4px -> 8px) and landmark strip reveal.
	targetHover := float32(0)
	if hovered || st.dragging {
		targetHover = 1
	}
	st.hoverProgress = stepToward(c, st.hoverProgress, targetHover, dt, 12, reduced)
	if hasLandmarks {
		targetLM := float32(0)
		if hovered || st.dragging {
			targetLM = 1
		}
		st.landmarkAlpha = stepToward(c, st.landmarkAlpha, targetLM, dt, 10, reduced)
	} else {
		st.landmarkAlpha = 0
	}

	// Update drag position bubble label & fade-out alpha (140ms on release).
	bubbleAlpha := float32(0)
	if !horizontal && opts.GroupLabel != nil {
		if st.dragging {
			if lbl := opts.GroupLabel(scroll.Y + thumbStart + thumbLen/2); lbl != "" {
				st.bubbleLabel = lbl
			}
			if st.bubbleLabel != "" {
				bubbleAlpha = 1
			}
		} else if st.bubbleLabel != "" && !st.dragEndTime.IsZero() {
			elapsed := now.Sub(st.dragEndTime)
			if reduced || elapsed >= ScrollbarBubbleFadeDuration {
				st.bubbleLabel = ""
				bubbleAlpha = 0
			} else {
				bubbleAlpha = 1 - float32(elapsed)/float32(ScrollbarBubbleFadeDuration)
				c.After(16 * time.Millisecond)
			}
		}
	}

	// Update hovered landmark index.
	if hasLandmarks && st.pointerTracked && !st.dragging {
		st.hoveredLandmark = findHoveredLandmark(landmarks, st.pointerLocalY)
	} else {
		st.hoveredLandmark = -1
	}

	// Wire HandleInput for thumb drag, track page-click, landmark click, and wheel forwarding.
	bar.HandleInput(makeOverlayInputHandler(overlayInputSpec{
		st:           st,
		scroll:       scroll,
		horizontal:   horizontal,
		hitW:         hitW,
		trackBoxW:    trackBoxW,
		trackLen:     trackLen,
		viewLen:      viewLen,
		contentLen:   contentLen,
		maxOff:       maxOff,
		thumbStart:   thumbStart,
		thumbLen:     thumbLen,
		reduced:      reduced,
		landmarks:    landmarks,
		onUserScroll: opts.OnUserScroll,
	}))

	// Paint track, thumb, landmarks, hover card, and drag position bubble.
	surfaceColor := opts.SurfaceColor
	if surfaceColor.A == 0 {
		surfaceColor = t.Color.Surface
	}
	bar.Draw(func(p *ui.Painter, r ui.Rect) {
		if hasParent {
			// Draw runs strictly after layout & commit for this frame, so host's committed Y
			// now matches this frame's parentScrollY.
			st.committedParentY = parentScrollY
		}
		if visAlpha <= 0.005 && bubbleAlpha <= 0.005 && st.landmarkAlpha <= 0.005 {
			return
		}
		paintOverlayBar(p, r, overlayPaintSpec{
			horizontal:      horizontal,
			stuck:           stuck,
			hovered:         hovered,
			dragging:        st.dragging,
			highContrast:    highContrast,
			dark:            th.Dark,
			mode:            mode,
			sbStyle:         sbStyle,
			tokens:          t,
			surfaceColor:    surfaceColor,
			visAlpha:        visAlpha,
			hoverProgress:   st.hoverProgress,
			thumbStart:      thumbStart,
			thumbLen:        thumbLen,
			landmarks:       landmarks,
			landmarkAlpha:   st.landmarkAlpha,
			pointerTracked:  st.pointerTracked,
			pointerLocalY:   st.pointerLocalY,
			hoveredLandmark: st.hoveredLandmark,
			bubbleLabel:     st.bubbleLabel,
			bubbleAlpha:     bubbleAlpha,
		})
	})
}

func thumbStartForLen(trackLen, thumbLen, offset, maxOff, endInset float32) float32 {
	inner := max(trackLen-2*endInset, 0)
	travel := max(inner-thumbLen, 0)
	frac := float32(0)
	if maxOff > 0 {
		frac = max(0, min(offset/maxOff, 1))
	}
	return endInset + travel*frac
}

func computeVisibilityAlpha(mode ScrollbarVisibilityMode, active bool, lastActivity, now time.Time, reduced bool) (alpha float32, animating bool) {
	if mode == ScrollbarModeAlways {
		return 1, false
	}
	if active {
		return 1, false
	}
	if lastActivity.IsZero() {
		return 0, false
	}
	elapsed := now.Sub(lastActivity)
	if elapsed < ScrollbarFadeDelay {
		return 1, false
	}
	if reduced {
		return 0, false
	}
	fadeElapsed := elapsed - ScrollbarFadeDelay
	if fadeElapsed >= ScrollbarFadeDuration {
		return 0, false
	}
	return 1 - float32(fadeElapsed)/float32(ScrollbarFadeDuration), true
}

func frameDeltaSeconds(st *overlayAxisState, now time.Time) float32 {
	if st.lastFrameTime.IsZero() {
		st.lastFrameTime = now
		return 0.016
	}
	dt := float32(now.Sub(st.lastFrameTime).Seconds())
	st.lastFrameTime = now
	if dt <= 0 {
		return 0.001
	}
	if dt > 0.1 {
		return 0.1
	}
	return dt
}

func stepToward(c *ui.Context, current, target, dt, rate float32, reduced bool) float32 {
	if reduced {
		return target
	}
	if absDiff(current, target) < 0.01 {
		return target
	}
	alpha := float32(1 - math.Exp(float64(-rate*dt)))
	next := current + (target-current)*alpha
	if absDiff(next, target) < 0.01 {
		return target
	}
	c.After(16 * time.Millisecond)
	return next
}

func elementRect(el ui.Element) ui.Rect {
	if r := el.Bounds(); r.W > 0 && r.H > 0 {
		return r
	}
	return el.LayoutBounds()
}

func absDiff(a, b float32) float32 {
	if a > b {
		return a - b
	}
	return b - a
}
