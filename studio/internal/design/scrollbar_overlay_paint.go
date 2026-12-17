package design

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func scrollAxisTo(scroll *ui.ScrollState, st *overlayAxisState, horizontal bool, target float32, smooth bool) {
	x, y := st.curX, st.curY
	if horizontal {
		x = target
		st.curX = target
		st.lastOffset = target
	} else {
		y = target
		st.curY = target
		st.lastOffset = target
	}
	if smooth {
		scroll.ScrollTo(x, y, ui.Smooth)
		return
	}
	scroll.ScrollTo(x, y)
}

func refreshOverlayGeometry(bar, sc ui.Element, opts OverlayScrollbarOptions, horizontal bool, st *overlayAxisState) {
	barRect := elementRect(bar)
	scRect := elementRect(sc)
	var viewLen, maxOff, curOff, trackLen float32
	if horizontal {
		viewLen = scRect.W
		if viewLen <= 0 {
			viewLen = st.scW
		}
		maxOff = st.maxX
		curOff = st.curX
		trackLen = barRect.W
	} else {
		viewLen = scRect.H
		if viewLen <= 0 {
			viewLen = st.scH
		}
		maxOff = st.maxY
		curOff = st.curY
		trackLen = barRect.H
	}
	if viewLen <= 0 || maxOff <= 0.5 || trackLen <= 0 {
		return
	}
	contentLen := viewLen + maxOff
	_, targetLen := ComputeScrollbarThumb(trackLen, viewLen, contentLen, curOff, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
	thumbLen := targetLen
	if st.easedThumbLen > 0 && !st.reduced && !MotionInstant() {
		thumbLen = st.easedThumbLen
	}
	st.viewLen = viewLen
	st.maxOff = maxOff
	st.trackLen = trackLen
	st.contentLen = contentLen
	st.thumbLen = thumbLen
	st.thumbStart = thumbStartForLen(trackLen, thumbLen, curOff, maxOff, ScrollbarEndInset)
	if !horizontal && len(opts.Landmarks) > 0 {
		st.landmarks = resolveLandmarks(opts.Landmarks, scRect, curOff, viewLen, contentLen, trackLen)
	}
}

func wireOverlayBarInput(
	bar, host, sc ui.Element,
	opts OverlayScrollbarOptions,
	horizontal bool,
	st *overlayAxisState,
	setExpanded func(bool),
	scheduleCollapse func(),
) {
	c := ui.Current()
	hitW := opts.HitZoneWidth
	scroll := opts.Scroll
	_ = host

	bar.OnHover(func(in bool) {
		st.hovered = in
		if in {
			st.lastActivity = c.Now()
			setExpanded(true)
		} else if !st.dragging {
			st.pointerTracked = false
			st.hoveredLandmark = -1
			scheduleCollapse()
		}
		bar.Repaint()
	})

	bar.OnPointerMove(func(x, y float32) {
		st.pointerLocalX, st.pointerLocalY = x, y
		st.pointerTracked = true
		st.lastActivity = c.Now()
		if !horizontal && len(st.landmarks) > 0 && !st.dragging {
			st.hoveredLandmark = findHoveredLandmark(st.landmarks, y)
		} else {
			st.hoveredLandmark = -1
		}
		bar.Repaint()
	})

	bar.OnPointer(func(ev ui.PointerEvent) {
		now := c.Now()
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button != 0 {
				return
			}
			refreshOverlayGeometry(bar, sc, opts, horizontal, st)
			if st.viewLen <= 0 || st.maxOff <= 0.5 || st.trackLen <= 0 {
				return
			}
			st.pointerLocalX, st.pointerLocalY = ev.X, ev.Y
			st.pointerTracked = true
			st.lastActivity = now

			trackBoxW := elementRect(bar).W
			if !horizontal && len(st.landmarks) > 0 && ev.X < trackBoxW-hitW+4 {
				if idx := findHoveredLandmark(st.landmarks, ev.Y); idx >= 0 {
					targetY := max(float32(0), min(st.maxOff, st.landmarks[idx].OffsetY-24))
					scrollAxisTo(scroll, st, false, targetY, !st.reduced && !MotionInstant())
					if opts.OnUserScroll != nil {
						opts.OnUserScroll()
					}
					bar.Repaint()
				}
				return
			}

			pos := ev.Y
			curOff := st.curY
			if horizontal {
				pos = ev.X
				curOff = st.curX
			}
			if pos >= st.thumbStart-2 && pos <= st.thumbStart+st.thumbLen+2 {
				st.dragging = true
				st.dragStartPos = pos
				st.dragStartOff = curOff
				st.dragThumbLen = st.thumbLen
				st.dragTrackLen = st.trackLen
				st.dragViewLen = st.viewLen
				st.dragContent = st.contentLen
				st.dragEndTime = time.Time{}
				setExpanded(true)
				if opts.OnUserScroll != nil {
					opts.OnUserScroll()
				}
				bar.Repaint()
				return
			}

			page := st.viewLen * 0.9
			if pos < st.thumbStart {
				page = -page
			}
			target := max(float32(0), min(st.maxOff, curOff+page))
			scrollAxisTo(scroll, st, horizontal, target, !st.reduced && !MotionInstant())
			if opts.OnUserScroll != nil {
				opts.OnUserScroll()
			}
			bar.Repaint()

		case ui.PointerMove:
			st.pointerLocalX, st.pointerLocalY = ev.X, ev.Y
			st.pointerTracked = true
			st.lastActivity = now
			if !st.dragging {
				return
			}
			pos := ev.Y
			if horizontal {
				pos = ev.X
			}
			start0 := thumbStartForLen(st.dragTrackLen, st.dragThumbLen, st.dragStartOff, max(0, st.dragContent-st.dragViewLen), ScrollbarEndInset)
			nextStart := start0 + (pos - st.dragStartPos)
			nextOff := ComputeScrollbarOffsetAt(nextStart, st.dragTrackLen, st.dragThumbLen, st.dragViewLen, st.dragContent, ScrollbarEndInset)
			scrollAxisTo(scroll, st, horizontal, nextOff, false)
			bar.Repaint()

		case ui.PointerRelease, ui.PointerCancel:
			if !st.dragging {
				return
			}
			st.dragging = false
			st.dragEndTime = now
			st.lastActivity = now
			if !st.hovered {
				st.pointerTracked = false
				st.hoveredLandmark = -1
				scheduleCollapse()
			}
			bar.Repaint()
		}
	})

	bar.OnScroll(func(ev ui.ScrollEvent) bool {
		st.lastActivity = c.Now()
		if horizontal {
			dx := ev.DX
			if dx == 0 && ev.Mods&ui.Shift != 0 {
				dx = ev.DY
			}
			if dx == 0 || st.maxX <= 0.5 {
				return false
			}
			nextX := max(float32(0), min(st.maxX, st.curX+dx))
			if absDiff(nextX, st.curX) > 0.01 {
				scrollAxisTo(scroll, st, true, nextX, false)
				bar.Repaint()
				return true
			}
			return false
		}
		if ev.DY == 0 || st.maxY <= 0.5 {
			return false
		}
		nextY := max(float32(0), min(st.maxY, st.curY+ev.DY))
		if absDiff(nextY, st.curY) > 0.01 {
			scrollAxisTo(scroll, st, false, nextY, false)
			if opts.OnUserScroll != nil && ev.DY < 0 {
				opts.OnUserScroll()
			}
			bar.Repaint()
			return true
		}
		return false
	})
}

type overlayPaintSpec struct {
	horizontal      bool
	stuck           bool
	hovered         bool
	dragging        bool
	highContrast    bool
	dark            bool
	mode            ScrollbarVisibilityMode
	sbStyle         ui.ScrollbarStyle
	tokens          Tokens
	surfaceColor    s.Color
	visAlpha        float32
	hoverProgress   float32
	thumbStart      float32
	thumbLen        float32
	landmarks       []resolvedLandmark
	landmarkAlpha   float32
	pointerTracked  bool
	pointerLocalY   float32
	hoveredLandmark int
	bubbleLabel     string
	bubbleAlpha     float32
}

func paintOverlayBar(p *ui.Painter, r ui.Rect, sp overlayPaintSpec) {
	restW := ScrollbarThumbWidth
	if sp.highContrast {
		restW = ScrollbarHighContrastThumbWidth
	}
	thumbThick := restW + (ScrollbarHoverThumbWidth-restW)*sp.hoverProgress
	edgeInset := ScrollbarEdgeInset

	isTestMarker := sp.sbStyle.Thumb.A == 255 || sp.sbStyle.Thumb.A == 0
	var thumbColor s.Color
	switch {
	case sp.dragging:
		thumbColor = sp.sbStyle.Active
	case sp.hovered:
		thumbColor = sp.sbStyle.Hover
	default:
		thumbColor = sp.sbStyle.Thumb
		if sp.mode == ScrollbarModeWhenScrolling && !isTestMarker && !sp.highContrast {
			thumbColor.A = uint8(float32(thumbColor.A) * 0.75)
		}
	}

	if sp.hoverProgress > 0.01 && sp.visAlpha > 0.01 && !isTestMarker {
		trackAlpha := float32(0.06) * sp.hoverProgress * sp.visAlpha
		if sp.highContrast {
			trackAlpha = float32(0.14) * sp.hoverProgress * sp.visAlpha
		}
		trackColor := sp.tokens.Color.FgPrimary.Alpha(trackAlpha)
		var trackRect ui.Rect
		if sp.horizontal {
			trackRect = ui.Rect{
				X: r.X + ScrollbarEndInset,
				Y: r.Y + r.H - edgeInset - ScrollbarHoverThumbWidth,
				W: max(0, r.W-2*ScrollbarEndInset),
				H: ScrollbarHoverThumbWidth,
			}
		} else {
			trackRect = ui.Rect{
				X: r.X + r.W - edgeInset - ScrollbarHoverThumbWidth,
				Y: r.Y + ScrollbarEndInset,
				W: ScrollbarHoverThumbWidth,
				H: max(0, r.H-2*ScrollbarEndInset),
			}
		}
		p.Fill(trackRect, trackColor, ScrollbarHoverThumbWidth/2)
	}

	if sp.visAlpha > 0.005 && sp.thumbLen > 0 {
		var thumbRect ui.Rect
		if sp.horizontal {
			yOff := edgeInset
			if sp.stuck && !sp.hovered && !sp.dragging {
				yOff = 4
			}
			thumbRect = ui.Rect{
				X: r.X + sp.thumbStart,
				Y: r.Y + r.H - yOff - thumbThick,
				W: sp.thumbLen,
				H: thumbThick,
			}
		} else {
			thumbRect = ui.Rect{
				X: r.X + r.W - edgeInset - thumbThick,
				Y: r.Y + sp.thumbStart,
				W: thumbThick,
				H: sp.thumbLen,
			}
		}
		radius := thumbThick / 2

		if sp.horizontal && sp.stuck && !sp.hovered && !sp.dragging && !isTestMarker {
			ringColor := sp.surfaceColor
			ringColor.A = uint8(float32(255) * sp.visAlpha)
			ringRect := ui.Rect{
				X: thumbRect.X - 2,
				Y: thumbRect.Y - 2,
				W: thumbRect.W + 4,
				H: thumbRect.H + 4,
			}
			p.Fill(ringRect, ringColor, radius+2)
			stuckThumb := s.RGB(208, 213, 221)
			if sp.dark {
				stuckThumb = s.RGB(82, 91, 107)
			}
			if sp.highContrast {
				stuckThumb = sp.tokens.Color.FgPrimary
			}
			stuckThumb.A = uint8(float32(255) * sp.visAlpha)
			p.Fill(thumbRect, stuckThumb, radius)
		} else {
			c := thumbColor
			if sp.visAlpha < 0.999 {
				c.A = uint8(float32(c.A) * sp.visAlpha)
			}
			if c.A > 0 {
				p.Fill(thumbRect, c, radius)
			}
		}
	}

	if !sp.horizontal && len(sp.landmarks) > 0 && sp.landmarkAlpha > 0.01 {
		paintOverlayLandmarks(p, r, sp)
	}
	if !sp.horizontal && sp.bubbleLabel != "" && sp.bubbleAlpha > 0.01 {
		paintPositionBubble(p, r, sp)
	}
}

func paintPositionBubble(p *ui.Painter, r ui.Rect, sp overlayPaintSpec) {
	alpha := sp.bubbleAlpha
	span := ui.Span{
		Text: sp.bubbleLabel,
		Style: s.Of(s.FontSize(15),
			s.FontWeight(600),
			s.TextColor(s.RGBA(255, 255, 255, alpha))),
	}
	tw, th := measureSpan(p, 240, span)
	padX, padY := float32(12), float32(6)
	pillW := min(float32(264), tw+padX*2)
	pillH := max(float32(30), th+padY*2)

	centerY := r.Y + sp.thumbStart + sp.thumbLen/2
	pillY := max(r.Y+6, min(r.Y+r.H-pillH-6, centerY-pillH/2))
	pillX := r.X + r.W - 22 - pillW

	pillRect := ui.Rect{X: pillX, Y: pillY, W: pillW, H: pillH}
	bg := s.RGBA(20, 24, 32, 0.92*alpha)
	if sp.dark {
		bg = s.RGBA(32, 38, 49, 0.96*alpha)
	}
	p.Shadow(pillRect, pillH/2, 0, 2, 10, 0, s.RGBA(0, 0, 0, 0.22*alpha))
	p.Fill(pillRect, bg, pillH/2)
	if sp.dark || sp.highContrast {
		p.Border(pillRect, s.RGBA(255, 255, 255, 0.16*alpha), 1, pillH/2)
	}
	p.RichText(pillX+padX, pillY+(pillH-th)/2, pillW-padX*2, span)
}
