package design

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ScrollbarLandmark describes a section or turn marker rendered alongside a vertical overlay bar.
type ScrollbarLandmark struct {
	Label   string
	Preview string
	Tag     string
	OffsetY float32
	Target  ui.Element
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
	ParentViewport   ui.Rect // enclosing vertical scroller viewport in window DIPs
	SurfaceColor     s.Color // surface ring color while sticky horizontal bar floats over content
	Landmarks        []ScrollbarLandmark
	GroupLabel       func(scrollY float32) string
	OnUserScroll     func()
}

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

	cancelCollapse func()
}

// RenderOverlayScrollbars renders Studio's thin, capped, OS-aware overlay scrollbar tracks
// as Absolute siblings inside host, synced to sc and opts.Scroll.
func RenderOverlayScrollbars(host, sc ui.Element, opts OverlayScrollbarOptions) {
	if opts.Scroll == nil || !host.Valid() || !sc.Valid() {
		return
	}
	if opts.HitZoneWidth <= 0 {
		opts.HitZoneWidth = ScrollbarHitZoneWidth
	}
	if opts.Vertical {
		ui.Show(func() bool { return opts.Scroll.MaxY() > 0.5 }, func() {
			renderOverlayAxisBar(host, sc, opts, false)
		})
	}
	if opts.Horizontal {
		ui.Show(func() bool { return opts.Scroll.MaxX() > 0.5 }, func() {
			renderOverlayAxisBar(host, sc, opts, true)
		})
	}
}

func renderOverlayAxisBar(host, sc ui.Element, opts OverlayScrollbarOptions, horizontal bool) {
	c := ui.Current()
	axisTag := "v"
	if horizontal {
		axisTag = "h"
	}
	st := &overlayAxisState{
		hoveredLandmark: -1,
		accent:          AccentFor(),
	}
	landmarkExpanded := ui.NewSignal(false)
	ui.OnCleanup(func() {
		if st.cancelCollapse != nil {
			st.cancelCollapse()
			st.cancelCollapse = nil
		}
	})

	hitW := opts.HitZoneWidth
	hasLandmarks := !horizontal && len(opts.Landmarks) > 0
	cornerFor := func() float32 {
		if horizontal {
			if opts.Vertical && opts.Scroll.MaxY() > 0.5 {
				return ScrollbarGutter
			}
			return 0
		}
		if opts.Horizontal && opts.Scroll.MaxX() > 0.5 {
			return ScrollbarGutter
		}
		return 0
	}

	var bar ui.Element
	barKey := "overlay-bar-" + opts.Key + "-" + axisTag
	switch {
	case horizontal && opts.StickyHorizontal:
		wrap := ui.Box().Key("overlay-sticky-"+opts.Key+"-"+axisTag).
			Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(opts.LeftInset),
				s.Right(func() float32 { return opts.RightInset + cornerFor() }),
				s.Direction(s.Vertical),
				s.Justify(s.End),
			).PassThrough(true)
		wrap.Children(func() {
			bar = ui.Box().Key(barKey).
				Style(
					s.Position(s.Sticky),
					s.Bottom(opts.BottomInset),
					s.Width(s.Fill),
					s.Height(hitW),
				).KeepFocus()
		})
	case horizontal:
		bar = ui.Box().Key(barKey).
			Style(
				s.Position(s.Absolute),
				s.Left(opts.LeftInset),
				s.Right(func() float32 { return opts.RightInset + cornerFor() }),
				s.Bottom(opts.BottomInset),
				s.Height(hitW),
			).KeepFocus()
	default:
		bar = ui.Box().Key(barKey).
			Style(
				s.Position(s.Absolute),
				s.Top(opts.TopInset),
				s.Bottom(func() float32 { return opts.BottomInset + cornerFor() }),
				s.Right(opts.RightInset),
				s.Width(func() float32 {
					if hasLandmarks && landmarkExpanded.Get() {
						return max(hitW, landmarkStripWidth)
					}
					return hitW
				}),
			).KeepFocus()
	}

	ui.Effect(func() {
		x, y := opts.Scroll.X(), opts.Scroll.Y()
		maxX, maxY := opts.Scroll.MaxX(), opts.Scroll.MaxY()
		hs := host.Size().Get()
		ss := sc.Size().Get()
		_ = c.Theme()
		prefs := c.Preferences()

		st.curX, st.curY = x, y
		st.maxX, st.maxY = maxX, maxY
		st.hostW, st.hostH = hs.Width, hs.Height
		st.scW, st.scH = ss.Width, ss.Height
		st.highContrast = prefs.HighContrast
		st.reduced = prefs.ReduceMotion || MotionInstant()
		st.accent = AccentFor()

		curOff := y
		if horizontal {
			curOff = x
		}
		if !st.offsetInited {
			st.offsetInited = true
			st.lastOffset = curOff
		} else if absDiff(curOff, st.lastOffset) > 0.25 {
			st.lastOffset = curOff
			st.lastActivity = c.Now()
		}
		bar.Repaint()
	})

	setExpanded := func(on bool) {
		if !hasLandmarks {
			return
		}
		if on {
			if st.cancelCollapse != nil {
				st.cancelCollapse()
				st.cancelCollapse = nil
			}
			landmarkExpanded.Set(true)
			return
		}
		landmarkExpanded.Set(false)
	}
	scheduleCollapse := func() {
		if !hasLandmarks || st.hovered || st.dragging {
			return
		}
		if st.cancelCollapse != nil {
			st.cancelCollapse()
			st.cancelCollapse = nil
		}
		if st.reduced || MotionInstant() {
			landmarkExpanded.Set(false)
			return
		}
		st.cancelCollapse = c.After(400*time.Millisecond, func() {
			st.cancelCollapse = nil
			if !st.hovered && !st.dragging {
				landmarkExpanded.Set(false)
			}
		})
	}

	wireOverlayBarInput(bar, host, sc, opts, horizontal, st, setExpanded, scheduleCollapse)

	bar.Draw(func(p *ui.Painter, r ui.Rect) {
		drawOverlayAxisBar(p, r, host, sc, opts, horizontal, st)
	})
}

func drawOverlayAxisBar(p *ui.Painter, r ui.Rect, host, sc ui.Element, opts OverlayScrollbarOptions, horizontal bool, st *overlayAxisState) {
	now := p.Now()
	dt := frameDeltaSeconds(st, now)
	reduced := st.reduced || p.ReduceMotion() || MotionInstant()

	hostRect := elementRect(host)
	scRect := elementRect(sc)
	var viewLen, maxOff, curOff, trackLen float32
	if horizontal {
		viewLen = scRect.W
		if viewLen <= 0 {
			viewLen = st.scW
		}
		maxOff = st.maxX
		curOff = st.curX
		trackLen = r.W
	} else {
		viewLen = scRect.H
		if viewLen <= 0 {
			viewLen = st.scH
		}
		maxOff = st.maxY
		curOff = st.curY
		trackLen = r.H
	}
	if viewLen <= 0 || maxOff <= 0.5 || trackLen <= 0 {
		return
	}
	contentLen := viewLen + maxOff

	stuck := false
	if horizontal && opts.StickyHorizontal {
		vis := p.Visible()
		if hostRect.H > 0 {
			visTop := max(hostRect.Y, vis.Y)
			visBot := min(hostRect.Y+hostRect.H, vis.Y+vis.H)
			if r.Y+r.H < hostRect.Y+hostRect.H-opts.BottomInset-1 && visBot-visTop >= 32 {
				stuck = true
			}
			relY := r.Y - hostRect.Y
			if !st.stickyRelInited {
				st.stickyRelInited = true
				st.lastStickyRelY = relY
			} else if absDiff(relY, st.lastStickyRelY) > 0.25 {
				st.lastStickyRelY = relY
				if stuck {
					st.lastActivity = now
				}
			}
		}
	}

	var landmarks []resolvedLandmark
	if !horizontal && len(opts.Landmarks) > 0 {
		landmarks = resolveLandmarks(opts.Landmarks, scRect, curOff, viewLen, contentLen, trackLen)
	}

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
			p.RepaintNext()
		}
		thumbLen = st.easedThumbLen
	}
	thumbStart := thumbStartForLen(trackLen, thumbLen, curOff, maxOff, ScrollbarEndInset)

	st.viewLen = viewLen
	st.maxOff = maxOff
	st.trackLen = trackLen
	st.contentLen = contentLen
	st.thumbStart = thumbStart
	st.thumbLen = thumbLen
	st.landmarks = landmarks

	if st.hovered || st.dragging {
		st.lastActivity = now
	}

	mode := SystemScrollbarVisibilityMode()
	visAlpha, animatingVis := computeVisibilityAlpha(mode, st.hovered || st.dragging, st.lastActivity, now, reduced)
	if animatingVis {
		p.RepaintNext()
	} else if mode == ScrollbarModeWhenScrolling && !st.hovered && !st.dragging && !st.lastActivity.IsZero() {
		if elapsed := now.Sub(st.lastActivity); elapsed < ScrollbarFadeDelay {
			p.RepaintAfter(max(16*time.Millisecond, ScrollbarFadeDelay-elapsed))
		}
	}

	targetHover := float32(0)
	if st.hovered || st.dragging {
		targetHover = 1
	}
	var hoverMoving bool
	st.hoverProgress, hoverMoving = stepToward(st.hoverProgress, targetHover, dt, 12, reduced)
	if hoverMoving {
		p.RepaintNext()
	}

	if len(landmarks) > 0 {
		targetLM := float32(0)
		if st.hovered || st.dragging {
			targetLM = 1
		}
		var lmMoving bool
		st.landmarkAlpha, lmMoving = stepToward(st.landmarkAlpha, targetLM, dt, 10, reduced)
		if lmMoving {
			p.RepaintNext()
		}
	} else {
		st.landmarkAlpha = 0
	}

	bubbleAlpha := float32(0)
	if !horizontal && opts.GroupLabel != nil {
		if st.dragging {
			if lbl := opts.GroupLabel(curOff + thumbStart + thumbLen/2); lbl != "" {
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
				p.RepaintNext()
			}
		}
	}

	if len(landmarks) > 0 && st.pointerTracked && !st.dragging {
		st.hoveredLandmark = findHoveredLandmark(landmarks, st.pointerLocalY)
	} else {
		st.hoveredLandmark = -1
	}

	if visAlpha <= 0.005 && bubbleAlpha <= 0.005 && st.landmarkAlpha <= 0.005 {
		return
	}
	th := p.Theme()
	sbStyle := th.ScrollbarStyle.Resolve(th)
	if !st.tokensReady || st.lastTheme != th || st.lastAccent != st.accent || st.lastHC != st.highContrast {
		st.tokens = overlayTokensForTheme(th, st.accent, st.highContrast)
		st.lastTheme = th
		st.lastAccent = st.accent
		st.lastHC = st.highContrast
		st.tokensReady = true
	}
	surfaceColor := opts.SurfaceColor
	if surfaceColor.A == 0 {
		surfaceColor = st.tokens.Color.Surface
	}
	paintOverlayBar(p, r, overlayPaintSpec{
		horizontal:      horizontal,
		stuck:           stuck,
		hovered:         st.hovered,
		dragging:        st.dragging,
		highContrast:    st.highContrast,
		dark:            th.Dark,
		mode:            mode,
		sbStyle:         sbStyle,
		tokens:          st.tokens,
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
}
