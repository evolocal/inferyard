package design

import (
	"time"

	"github.com/egoist/mygo/ui"
)

type overlayInputSpec struct {
	st           *overlayAxisState
	scroll       *ui.ScrollState
	horizontal   bool
	hitW         float32
	trackBoxW    float32
	trackLen     float32
	viewLen      float32
	contentLen   float32
	maxOff       float32
	thumbStart   float32
	thumbLen     float32
	reduced      bool
	landmarks    []resolvedLandmark
	groupLabel   func(float32) string
	onUserScroll func()
}

func makeOverlayInputHandler(sp overlayInputSpec) func(ev ui.InputEvent) bool {
	return func(ev ui.InputEvent) bool {
		st := sp.st
		switch ev.Kind {
		case ui.InputPointerMove:
			st.pointerLocalX, st.pointerLocalY = ev.X, ev.Y
			st.pointerTracked = true
			if st.dragging {
				pos := ev.Y
				if sp.horizontal {
					pos = ev.X
				}
				start0 := thumbStartForLen(st.dragTrackLen, st.dragThumbLen, st.dragStartOff, max(0, st.dragContent-st.dragViewLen), ScrollbarEndInset)
				nextStart := start0 + (pos - st.dragStartPos)
				nextOff := ComputeScrollbarOffsetAt(nextStart, st.dragTrackLen, st.dragThumbLen, st.dragViewLen, st.dragContent, ScrollbarEndInset)
				if sp.horizontal {
					sp.scroll.X = nextOff
				} else {
					sp.scroll.Y = nextOff
					if sp.groupLabel != nil {
						clampedStart := max(ScrollbarEndInset, min(st.dragTrackLen-ScrollbarEndInset-st.dragThumbLen, nextStart))
						if lbl := sp.groupLabel(nextOff + clampedStart + st.dragThumbLen/2); lbl != "" {
							st.bubbleLabel = lbl
						}
					}
				}
				st.lastActivity = ev.Time
				return true
			}
			st.lastActivity = ev.Time
			return len(sp.landmarks) > 0 || st.hoverProgress < 0.99

		case ui.InputPointerDown:
			if ev.Button != 0 {
				return false
			}
			st.pointerLocalX, st.pointerLocalY = ev.X, ev.Y
			st.pointerTracked = true
			st.lastActivity = ev.Time

			if !sp.horizontal && len(sp.landmarks) > 0 && ev.X < sp.trackBoxW-sp.hitW+4 {
				if idx := findHoveredLandmark(sp.landmarks, ev.Y); idx >= 0 {
					targetY := max(float32(0), min(sp.maxOff, sp.landmarks[idx].OffsetY-24))
					anim := ui.Smooth
					if sp.reduced {
						anim = ui.Animation{}
					}
					sp.scroll.ScrollTo(sp.scroll.X, targetY, anim)
					if sp.onUserScroll != nil {
						sp.onUserScroll()
					}
					return true
				}
				return false
			}

			pos := ev.Y
			curOff := sp.scroll.Y
			if sp.horizontal {
				pos = ev.X
				curOff = sp.scroll.X
			}
			if pos >= sp.thumbStart-2 && pos <= sp.thumbStart+sp.thumbLen+2 {
				st.dragging = true
				st.dragStartPos = pos
				st.dragStartOff = curOff
				st.dragThumbLen = sp.thumbLen
				st.dragTrackLen = sp.trackLen
				st.dragViewLen = sp.viewLen
				st.dragContent = sp.contentLen
				st.dragEndTime = time.Time{}
				if !sp.horizontal && sp.groupLabel != nil {
					if lbl := sp.groupLabel(curOff + sp.thumbStart + sp.thumbLen/2); lbl != "" {
						st.bubbleLabel = lbl
					}
				}
				if sp.onUserScroll != nil {
					sp.onUserScroll()
				}
				return true
			}

			page := sp.viewLen * 0.9
			if pos < sp.thumbStart {
				page = -page
			}
			anim := ui.Smooth
			if sp.reduced {
				anim = ui.Animation{}
			}
			if sp.horizontal {
				targetX := max(float32(0), min(sp.maxOff, curOff+page))
				sp.scroll.ScrollTo(targetX, sp.scroll.Y, anim)
			} else {
				targetY := max(float32(0), min(sp.maxOff, curOff+page))
				sp.scroll.ScrollTo(sp.scroll.X, targetY, anim)
			}
			if sp.onUserScroll != nil {
				sp.onUserScroll()
			}
			return true

		case ui.InputPointerUp:
			if st.dragging {
				st.dragging = false
				st.dragEndTime = ev.Time
				st.lastActivity = ev.Time
				return true
			}
			return false

		case ui.InputScroll:
			st.lastActivity = ev.Time
			if sp.horizontal {
				dx := ev.DX
				if dx == 0 && ev.Mods&ui.Shift != 0 {
					dx = ev.DY
				}
				if dx == 0 {
					return false
				}
				nextX := max(float32(0), min(sp.maxOff, sp.scroll.X+dx))
				if absDiff(nextX, sp.scroll.X) > 0.01 {
					sp.scroll.X = nextX
					return true
				}
				return false
			}
			if ev.DY == 0 {
				return false
			}
			nextY := max(float32(0), min(sp.maxOff, sp.scroll.Y+ev.DY))
			if absDiff(nextY, sp.scroll.Y) > 0.01 {
				sp.scroll.Y = nextY
				if sp.onUserScroll != nil && ev.DY < 0 {
					sp.onUserScroll()
				}
				return true
			}
			return false
		}
		return false
	}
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
	surfaceColor    ui.Color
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
	var thumbColor ui.Color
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
			stuckThumb := ui.RGB(208, 213, 221)
			if sp.dark {
				stuckThumb = ui.RGB(82, 91, 107)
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
		Text:   sp.bubbleLabel,
		Size:   15,
		Weight: 600,
		Color:  ui.RGBA(255, 255, 255, alpha),
	}
	tw, th := p.MeasureText(240, span)
	padX, padY := float32(12), float32(6)
	pillW := min(float32(264), tw+padX*2)
	pillH := max(float32(30), th+padY*2)

	centerY := r.Y + sp.thumbStart + sp.thumbLen/2
	pillY := max(r.Y+6, min(r.Y+r.H-pillH-6, centerY-pillH/2))
	pillX := r.X + r.W - 22 - pillW

	pillRect := ui.Rect{X: pillX, Y: pillY, W: pillW, H: pillH}
	bg := ui.RGBA(20, 24, 32, 0.92*alpha)
	if sp.dark {
		bg = ui.RGBA(32, 38, 49, 0.96*alpha)
	}
	p.Shadow(pillRect, pillH/2, 0, 2, 10, 0, ui.RGBA(0, 0, 0, 0.22*alpha))
	p.Fill(pillRect, bg, pillH/2)
	if sp.dark || sp.highContrast {
		p.Stroke(pillRect, ui.RGBA(255, 255, 255, 0.16*alpha), pillH/2, 1)
	}
	p.RichText(pillX+padX, pillY+(pillH-th)/2, pillW-padX*2, span)
}
