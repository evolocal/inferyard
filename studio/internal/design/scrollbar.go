package design

import (
	"context"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	ScrollbarThumbWidth             float32 = 4
	ScrollbarHighContrastThumbWidth float32 = 5
	ScrollbarHoverThumbWidth        float32 = 8
	ScrollbarTrackWidth             float32 = 10
	ScrollbarHitZoneWidth           float32 = 16
	ScrollbarGutter                 float32 = 12
	ScrollbarMinLength              float32 = 28
	ScrollbarMinThumbLength         float32 = 32
	ScrollbarMaxThumbRatio          float32 = 0.40
	ScrollbarEndInset               float32 = 3
	ScrollbarEdgeInset              float32 = 3
	ScrollbarFadeDelay                      = 800 * time.Millisecond
	ScrollbarFadeDuration                   = 200 * time.Millisecond
	ScrollbarBubbleFadeDuration             = 140 * time.Millisecond
)

type (
	ScrollbarVisibilityMode uint8
	ScrollbarLandmark       struct {
		Label, Preview, Tag string
		OffsetY             float32
		Target              ui.Element
	}
	OverlayScrollbarOptions struct {
		Key                     string
		Scroll                  *ui.ScrollState
		Vertical, Horizontal    bool
		HitZoneWidth            float32
		TopInset, BottomInset   float32
		RightInset, LeftInset   float32
		StickyHorizontal        bool
		HorizontalAlwaysVisible bool
		ParentViewport          ui.Rect
		SurfaceColor            s.Color
		Landmarks               []ScrollbarLandmark
		GroupLabel              func(scrollY float32) string
		OnUserScroll            func()
	}
	parentViewportSlot struct {
		rect    ui.Rect
		scrollY float32
		active  bool
		scroll  *ui.ScrollState
	}
	overlayAxisKey struct {
		key        string
		horizontal bool
	}
	overlayAxisState struct {
		curX, curY, maxX, maxY, scW, scH                                        float32
		highContrast, reduced, offsetInited, stickyInited, hovered, dragging    bool
		lastOffset, lastStickyRelY, hoverProgress                               float32
		lastActivity, lastFrame, dragEnd                                        time.Time
		dragStartPos, dragStartOff, dragThumbLen, dragTrackLen, dragView, dragC float32
		thumbStart, thumbLen, trackLen, viewLen, contentLen, maxOff             float32
		bubbleLabel                                                             string
	}
)

const (
	ScrollbarModeWhenScrolling ScrollbarVisibilityMode = iota
	ScrollbarModeAlways
)

func (m ScrollbarVisibilityMode) String() string {
	return pick(m == ScrollbarModeAlways, "always", "when-scrolling")
}

func ScrollbarStyleFor(text s.Color, dark, highContrast bool) ui.ScrollbarStyle {
	if highContrast {
		return ui.ScrollbarStyle{TrackWidth: ScrollbarTrackWidth, ThumbWidth: ScrollbarHighContrastThumbWidth, MinLength: ScrollbarMinLength, Thumb: text.Alpha(.45), Hover: text.Alpha(.65), Active: text.Alpha(.85)}
	}
	return ui.ScrollbarStyle{TrackWidth: ScrollbarTrackWidth, ThumbWidth: ScrollbarThumbWidth, MinLength: ScrollbarMinLength, Thumb: text.Alpha(.40), Hover: text.Alpha(pick(dark, float32(.52), float32(.50))), Active: text.Alpha(pick(dark, float32(.64), float32(.60)))}
}

func ComputeScrollbarThumb(trackLen, viewLen, contentLen, offset, minLen, maxRatio, endInset float32) (start, length float32) {
	endInset = max(0, endInset)
	inner := max(trackLen-2*endInset, 0)
	if inner <= 0 || viewLen <= 0 || contentLen <= viewLen+0.5 {
		return endInset, 0
	}
	raw := inner * (viewLen / contentLen)
	if maxRatio > 0 && maxRatio < 1 {
		raw = min(raw, inner*maxRatio)
	}
	length = min(max(raw, max(0, minLen)), inner)
	return endInset + max(inner-length, 0)*max(0, min(offset/max(1, contentLen-viewLen), 1)), length
}

func ComputeScrollbarOffsetAt(thumbStart, trackLen, thumbLen, viewLen, contentLen, endInset float32) float32 {
	travel, reach := max(trackLen-2*max(0, endInset), 0)-thumbLen, contentLen-viewLen
	if travel <= 0 || reach <= 0 {
		return 0
	}
	return max(0, min((thumbStart-max(0, endInset))/travel, 1)) * reach
}

var sbPref = struct {
	mu                   sync.Mutex
	overrideSet, inited  bool
	refreshing           bool
	overrideMode, cached ScrollbarVisibilityMode
	lastChecked          time.Time
}{cached: pick(runtime.GOOS == "darwin", ScrollbarModeWhenScrolling, ScrollbarModeAlways)}

func SetSystemScrollbarVisibilityOverride(mode *ScrollbarVisibilityMode) {
	sbPref.mu.Lock()
	defer sbPref.mu.Unlock()
	sbPref.overrideSet = mode != nil
	if mode != nil {
		sbPref.overrideMode = *mode
	}
}

func SystemScrollbarVisibilityMode() ScrollbarVisibilityMode {
	sbPref.mu.Lock()
	defer sbPref.mu.Unlock()
	if sbPref.overrideSet {
		return sbPref.overrideMode
	}
	if testing.Testing() {
		return ScrollbarModeAlways
	}
	if (!sbPref.inited || time.Since(sbPref.lastChecked) >= 5*time.Second) && !sbPref.refreshing {
		sbPref.refreshing = true
		go refreshScrollbarPref(nil)
	}
	return sbPref.cached
}

func RefreshSystemScrollbarVisibilityModeAsync(onChanged func()) {
	sbPref.mu.Lock()
	if !sbPref.overrideSet && !testing.Testing() && !sbPref.refreshing {
		sbPref.refreshing = true
		go refreshScrollbarPref(onChanged)
	}
	sbPref.mu.Unlock()
}

func refreshScrollbarPref(onChanged func()) {
	detected := ScrollbarModeAlways
	if runtime.GOOS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		out, err := exec.CommandContext(ctx, "defaults", "read", "-g", "AppleShowScrollBars").Output()
		cancel()
		if err != nil || !strings.EqualFold(strings.TrimSpace(string(out)), "Always") {
			detected = ScrollbarModeWhenScrolling
		}
	} else if runtime.GOOS != "windows" && strings.TrimSpace(os.Getenv("GTK_OVERLAY_SCROLLING")) == "1" {
		detected = ScrollbarModeWhenScrolling
	}
	sbPref.mu.Lock()
	changed := !sbPref.inited || sbPref.cached != detected
	sbPref.cached, sbPref.inited, sbPref.lastChecked, sbPref.refreshing = detected, true, time.Now(), false
	sbPref.mu.Unlock()
	if changed && onChanged != nil {
		onChanged()
	}
}

func WithParentScrollViewport(viewport ui.Rect, scrollY float32, fn func()) {
	if slot := windowState("design.parent_scroll_viewport", func() parentViewportSlot { return parentViewportSlot{} }); slot != nil {
		prev := *slot
		if viewport.W > 0 && viewport.H > 0 {
			*slot = parentViewportSlot{rect: viewport, scrollY: scrollY, active: true, scroll: prev.scroll}
		}
		defer func() { *slot = prev }()
	}
	fn()
}

func WithParentScroll(viewport ui.Rect, scroll *ui.ScrollState, fn func()) {
	if slot := windowState("design.parent_scroll_viewport", func() parentViewportSlot { return parentViewportSlot{} }); slot != nil {
		prev := *slot
		var scrollY float32
		if scroll != nil {
			scrollY = ui.Untrack(scroll.Y)
		}
		next := parentViewportSlot{rect: viewport, scrollY: scrollY, active: viewport.W > 0 && viewport.H > 0, scroll: scroll}
		if !next.active && prev.active {
			next.rect, next.scrollY, next.active = prev.rect, prev.scrollY, prev.active
		}
		if next.scroll == nil {
			next.scroll = prev.scroll
		}
		*slot = next
		defer func() { *slot = prev }()
	}
	fn()
}

func ParentScrollViewport() (ui.Rect, float32, bool) {
	if slot := windowState("design.parent_scroll_viewport", func() parentViewportSlot { return parentViewportSlot{} }); slot != nil && slot.active {
		return slot.rect, slot.scrollY, true
	}
	return ui.Rect{}, 0, false
}

func ParentScrollState() *ui.ScrollState {
	if slot := windowState("design.parent_scroll_viewport", func() parentViewportSlot { return parentViewportSlot{} }); slot != nil {
		return slot.scroll
	}
	return nil
}

func (st *overlayAxisState) syncGeometry(sc ui.Element, trackLen float32, horizontal bool) bool {
	sr := elementRect(sc)
	vLen := pick(horizontal, pick(sr.W > 0, sr.W, st.scW), pick(sr.H > 0, sr.H, st.scH))
	maxOff, curOff := pick(horizontal, st.maxX, st.maxY), pick(horizontal, st.curX, st.curY)
	if vLen <= 0 || maxOff <= 0.5 || trackLen <= 0 {
		return false
	}
	cLen := vLen + maxOff
	start, tLen := ComputeScrollbarThumb(trackLen, vLen, cLen, curOff, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
	if st.dragging && st.dragThumbLen > 0 {
		tLen = st.dragThumbLen
		start, _ = ComputeScrollbarThumb(trackLen, vLen, cLen, curOff, tLen, 0, ScrollbarEndInset)
	}
	st.viewLen, st.maxOff, st.trackLen, st.contentLen, st.thumbStart, st.thumbLen = vLen, maxOff, trackLen, cLen, start, tLen
	return true
}

func RenderOverlayScrollbars(host, sc ui.Element, opts OverlayScrollbarOptions) {
	if opts.Scroll == nil || !host.Valid() || !sc.Valid() {
		return
	}
	if opts.HitZoneWidth <= 0 {
		opts.HitZoneWidth = ScrollbarHitZoneWidth
	}
	if opts.Vertical {
		ui.Show(func() bool { return opts.Scroll.MaxY() > 0.5 }, func() { renderOverlayAxisBar(host, sc, opts, false) })
	}
	if opts.Horizontal {
		ui.Show(func() bool { return opts.Scroll.MaxX() > 0.5 }, func() { renderOverlayAxisBar(host, sc, opts, true) })
	}
}

func renderOverlayAxisBar(host, sc ui.Element, opts OverlayScrollbarOptions, horizontal bool) {
	c, hitW := ui.Current(), opts.HitZoneWidth
	st := &overlayAxisState{}
	if opts.Key != "" {
		if s := windowState(overlayAxisKey{opts.Key, horizontal}, func() overlayAxisState { return overlayAxisState{} }); s != nil {
			st = s
		}
	}
	corner := func() float32 {
		return pick(pick(horizontal, opts.Vertical && opts.Scroll.MaxY() > 0.5, opts.Horizontal && opts.Scroll.MaxX() > 0.5), ScrollbarGutter, float32(0))
	}
	barKey := "overlay-bar-" + opts.Key + pick(horizontal, "-h", "-v")
	var bar ui.Element
	if horizontal && opts.StickyHorizontal {
		ui.Box().Key("overlay-sticky-"+opts.Key+"-h").Style(s.Position(s.Absolute), s.Top(0), s.Bottom(0), s.Left(opts.LeftInset), s.Right(func() float32 { return opts.RightInset + corner() }), s.Direction(s.Vertical), s.Justify(s.End)).PassThrough(true).Children(func() {
			bar = ui.Box().Key(barKey).Style(s.Position(s.Sticky), s.Bottom(opts.BottomInset), s.Width(s.Fill), s.Height(hitW)).KeepFocus()
		})
	} else {
		bar = ui.Box().Key(barKey).Style(pick(horizontal,
			s.Of(s.Position(s.Absolute), s.Left(opts.LeftInset), s.Right(func() float32 { return opts.RightInset + corner() }), s.Bottom(opts.BottomInset), s.Height(hitW)),
			s.Of(s.Position(s.Absolute), s.Top(opts.TopInset), s.Bottom(func() float32 { return opts.BottomInset + corner() }), s.Right(opts.RightInset), s.Width(hitW)),
		)).KeepFocus()
	}
	scrollTo := func(target float32, smooth bool) {
		if horizontal {
			st.curX, st.lastOffset = target, target
		} else {
			st.curY, st.lastOffset = target, target
		}
		if smooth {
			opts.Scroll.ScrollTo(st.curX, st.curY, ui.Smooth)
		} else {
			opts.Scroll.ScrollTo(st.curX, st.curY)
		}
	}
	ui.Effect(func() {
		x, y, maxX, maxY := opts.Scroll.X(), opts.Scroll.Y(), opts.Scroll.MaxX(), opts.Scroll.MaxY()
		ss, prefs := sc.Size().Get(), c.Preferences()
		_, _ = host.Size().Get(), c.Theme()
		st.curX, st.curY, st.maxX, st.maxY, st.scW, st.scH = x, y, maxX, maxY, ss.Width, ss.Height
		st.highContrast, st.reduced = prefs.HighContrast, prefs.ReduceMotion || MotionInstant()
		curOff := pick(horizontal, x, y)
		if !st.offsetInited {
			st.offsetInited, st.lastOffset = true, curOff
		} else if absDiff(curOff, st.lastOffset) > 0.25 {
			st.lastOffset, st.lastActivity = curOff, c.Now()
		}
		bar.Repaint()
	})
	bar.OnHover(func(in bool) {
		st.hovered = in
		if in {
			st.lastActivity = c.Now()
		}
		bar.Repaint()
	}).OnPointer(func(ev ui.PointerEvent) {
		now := c.Now()
		switch ev.Kind {
		case ui.PointerPress:
			br := elementRect(bar)
			if ev.Button != 0 || !st.syncGeometry(sc, pick(horizontal, br.W, br.H), horizontal) {
				return
			}
			st.lastActivity = now
			pos, curOff := pick(horizontal, ev.X, ev.Y), pick(horizontal, st.curX, st.curY)
			if pos >= st.thumbStart-2 && pos <= st.thumbStart+st.thumbLen+2 {
				st.dragging, st.dragStartPos, st.dragStartOff, st.dragEnd = true, pos, curOff, time.Time{}
				st.dragThumbLen, st.dragTrackLen, st.dragView, st.dragC = st.thumbLen, st.trackLen, st.viewLen, st.contentLen
			} else {
				scrollTo(max(float32(0), min(st.maxOff, curOff+pick(pos < st.thumbStart, -st.viewLen*0.9, st.viewLen*0.9))), !st.reduced && !MotionInstant())
			}
			if opts.OnUserScroll != nil {
				opts.OnUserScroll()
			}
			bar.Repaint()
		case ui.PointerMove:
			st.lastActivity = now
			if !st.dragging {
				return
			}
			s0, _ := ComputeScrollbarThumb(st.dragTrackLen, st.dragView, st.dragC, st.dragStartOff, st.dragThumbLen, 0, ScrollbarEndInset)
			scrollTo(ComputeScrollbarOffsetAt(s0+(pick(horizontal, ev.X, ev.Y)-st.dragStartPos), st.dragTrackLen, st.dragThumbLen, st.dragView, st.dragC, ScrollbarEndInset), false)
			bar.Repaint()
		case ui.PointerRelease, ui.PointerCancel:
			if st.dragging {
				st.dragging, st.dragEnd, st.lastActivity = false, now, now
				bar.Repaint()
			}
		}
	}).OnScroll(func(ev ui.ScrollEvent) bool {
		st.lastActivity = c.Now()
		delta, maxOff, curOff := pick(horizontal, pick(ev.DX == 0 && ev.Mods&ui.Shift != 0, ev.DY, ev.DX), ev.DY), pick(horizontal, st.maxX, st.maxY), pick(horizontal, st.curX, st.curY)
		next := max(float32(0), min(maxOff, curOff+delta))
		if delta == 0 || maxOff <= 0.5 || absDiff(next, curOff) <= 0.01 {
			return false
		}
		scrollTo(next, false)
		if !horizontal && opts.OnUserScroll != nil && delta < 0 {
			opts.OnUserScroll()
		}
		bar.Repaint()
		return true
	}).Draw(func(p *ui.Painter, r ui.Rect) {
		now := p.Now()
		dt := pick(st.lastFrame.IsZero(), float32(0.016), max(0.001, min(0.1, float32(now.Sub(st.lastFrame).Seconds()))))
		st.lastFrame = now
		reduced := st.reduced || p.ReduceMotion() || MotionInstant()
		if !st.syncGeometry(sc, pick(horizontal, r.W, r.H), horizontal) {
			return
		}
		stuck := false
		if horizontal && opts.StickyHorizontal {
			if hr, vis := elementRect(host), p.Visible(); hr.H > 0 {
				stuck = r.Y+r.H < hr.Y+hr.H-opts.BottomInset-1 && min(hr.Y+hr.H, vis.Y+vis.H)-max(hr.Y, vis.Y) >= 32
				if relY := r.Y - hr.Y; !st.stickyInited {
					st.stickyInited, st.lastStickyRelY = true, relY
				} else if absDiff(relY, st.lastStickyRelY) > 0.25 {
					st.lastStickyRelY = relY
					if stuck {
						st.lastActivity = now
					}
				}
			}
		}
		active := st.hovered || st.dragging
		if active {
			st.lastActivity = now
		}
		mode, visAlpha := SystemScrollbarVisibilityMode(), float32(1)
		if horizontal && opts.HorizontalAlwaysVisible {
			mode = ScrollbarModeAlways
		}
		if mode == ScrollbarModeWhenScrolling && !active {
			if st.lastActivity.IsZero() {
				visAlpha = 0
			} else if el := now.Sub(st.lastActivity); el < ScrollbarFadeDelay {
				p.RepaintAfter(max(16*time.Millisecond, ScrollbarFadeDelay-el))
			} else if reduced || el >= ScrollbarFadeDelay+ScrollbarFadeDuration {
				visAlpha = 0
			} else {
				visAlpha = 1 - float32(el-ScrollbarFadeDelay)/float32(ScrollbarFadeDuration)
				p.RepaintNext()
			}
		}
		targetHov := pick(active, float32(1), float32(0))
		if reduced || absDiff(st.hoverProgress, targetHov) < 0.01 {
			st.hoverProgress = targetHov
		} else {
			st.hoverProgress += (targetHov - st.hoverProgress) * float32(1-math.Exp(float64(-12*dt)))
			p.RepaintNext()
		}
		bubbleAlpha := float32(0)
		if !horizontal && opts.GroupLabel != nil {
			if st.dragging {
				if lbl := opts.GroupLabel(st.curY + st.thumbStart + st.thumbLen/2); lbl != "" {
					st.bubbleLabel = lbl
				}
				bubbleAlpha = pick(st.bubbleLabel != "", float32(1), float32(0))
			} else if st.bubbleLabel != "" && !st.dragEnd.IsZero() {
				if el := now.Sub(st.dragEnd); reduced || el >= ScrollbarBubbleFadeDuration {
					st.bubbleLabel = ""
				} else {
					bubbleAlpha = 1 - float32(el)/float32(ScrollbarBubbleFadeDuration)
					p.RepaintNext()
				}
			}
		}
		if visAlpha <= 0.005 && bubbleAlpha <= 0.005 {
			return
		}
		th := p.Theme()
		sb := th.ScrollbarStyle.Resolve(th)
		restW := pick(st.highContrast, ScrollbarHighContrastThumbWidth, ScrollbarThumbWidth)
		thick, isMarker := restW+(ScrollbarHoverThumbWidth-restW)*st.hoverProgress, sb.Thumb.A == 255 || sb.Thumb.A == 0
		if st.hoverProgress > 0.01 && visAlpha > 0.01 && !isMarker {
			ta := pick(st.highContrast, float32(0.14), float32(0.06)) * st.hoverProgress * visAlpha
			p.Fill(pick(horizontal, ui.Rect{X: r.X + ScrollbarEndInset, Y: r.Y + r.H - ScrollbarEdgeInset - ScrollbarHoverThumbWidth, W: max(0, r.W-2*ScrollbarEndInset), H: ScrollbarHoverThumbWidth}, ui.Rect{X: r.X + r.W - ScrollbarEdgeInset - ScrollbarHoverThumbWidth, Y: r.Y + ScrollbarEndInset, W: ScrollbarHoverThumbWidth, H: max(0, r.H-2*ScrollbarEndInset)}), th.Text.Alpha(ta), ScrollbarHoverThumbWidth/2)
		}
		if visAlpha > 0.005 && st.thumbLen > 0 {
			tr := pick(horizontal, ui.Rect{X: r.X + st.thumbStart, Y: r.Y + r.H - pick(stuck && !active, float32(4), ScrollbarEdgeInset) - thick, W: st.thumbLen, H: thick}, ui.Rect{X: r.X + r.W - ScrollbarEdgeInset - thick, Y: r.Y + st.thumbStart, W: thick, H: st.thumbLen})
			if horizontal && stuck && !active && !isMarker {
				ring, col := pick(opts.SurfaceColor.A > 0, opts.SurfaceColor, th.Surface), pick(st.highContrast, th.Text, pick(th.Dark, s.RGB(82, 91, 107), s.RGB(208, 213, 221)))
				ring.A, col.A = uint8(255*visAlpha), uint8(255*visAlpha)
				p.Fill(ui.Rect{X: tr.X - 2, Y: tr.Y - 2, W: tr.W + 4, H: tr.H + 4}, ring, thick/2+2)
				p.Fill(tr, col, thick/2)
			} else {
				col := pick(st.dragging, sb.Active, pick(st.hovered, sb.Hover, sb.Thumb))
				if !active && mode == ScrollbarModeWhenScrolling && !isMarker && !st.highContrast {
					col.A = uint8(float32(col.A) * 0.75)
				}
				if col.A = uint8(float32(col.A) * visAlpha); col.A > 0 {
					p.Fill(tr, col, thick/2)
				}
			}
		}
		if !horizontal && st.bubbleLabel != "" && bubbleAlpha > 0.01 {
			span := ui.Span{Text: st.bubbleLabel, Style: s.Of(s.FontSize(15), s.FontWeight(600), s.TextColor(s.RGBA(255, 255, 255, bubbleAlpha)))}
			var tw, tht float32
			if ly := p.ShapeText(span.Text, span.Style, 240); ly != nil {
				tw, tht = ly.Width, ly.Height
			}
			pw, ph := min(float32(264), tw+24), max(float32(30), tht+12)
			pr := ui.Rect{X: r.X + r.W - 22 - pw, Y: max(r.Y+6, min(r.Y+r.H-ph-6, r.Y+st.thumbStart+st.thumbLen/2-ph/2)), W: pw, H: ph}
			p.Shadow(pr, ph/2, 0, 2, 10, 0, s.RGBA(0, 0, 0, 0.22*bubbleAlpha))
			p.Fill(pr, pick(th.Dark, s.RGBA(32, 38, 49, 0.96*bubbleAlpha), s.RGBA(20, 24, 32, 0.92*bubbleAlpha)), ph/2)
			p.RichText(pr.X+12, pr.Y+(ph-tht)/2, pw-24, span)
		}
	})
}

func elementRect(el ui.Element) ui.Rect {
	if r := el.Bounds(); r.W > 0 && r.H > 0 {
		return r
	}
	return el.LayoutBounds()
}

func absDiff(a, b float32) float32 { return pick(a > b, a-b, b-a) }
