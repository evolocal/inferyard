package pages

import (
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
)

// fadedMenuText renders a single-line option name in a menu/select row that fades
// softly into its row edge instead of ending in an ellipsis when too long, returning
// the text element and whether it overflowed its row box.
func fadedMenuText(text string, size float32, weight int, fg style.Color) (ui.Element, bool) {
	box := ui.Box().Style(style.Grow(1), style.MinWidth(0), style.Overflow(style.ClipX))
	natW := cachedMeasureTextWidth(text, size, weight, false)
	ui.Effect(func() {
		if boxW := box.Size().Get().Width; boxW > 0 && natW > boxW+1 {
			if g, ok := horizontalFadeMask(false, true, min(float32(0.24), max(float32(0.08), 22/boxW))); ok {
				box.Mask(ui.Mask{Image: g})
				return
			}
		}
		box.Mask()
	})
	boxW := box.LayoutBounds().W
	if boxW <= 0 {
		boxW = box.Bounds().W
	}
	overflows := boxW > 0 && natW > boxW+1
	var txt ui.Element
	box.Children(func() {
		attrs := []style.Attr{style.FontSize(size), style.TextColor(fg), style.NoWrap(true)}
		if weight >= 700 {
			attrs = append(attrs, style.FontWeight(style.Bold))
		} else if weight > 0 && weight != 400 {
			attrs = append(attrs, style.FontWeight(style.Weight(weight)))
		}
		txt = ui.Text(text).Style(attrs...)
	})
	return txt, overflows
}

// adaptiveStatusBadge renders a full status pill normally, or steps back to a crisp
// colored dot (preserving the full label for tooltip and screen readers) when
// compactToDot is true. Status text is never cut.
func adaptiveStatusBadge(label string, kind design.StateKind, opts badgeOptions, compactToDot bool) ui.Element {
	if !compactToDot {
		return inlineBadge(label, kind, opts)
	}
	t, scale := design.TokensOf(), design.StateScale(kind)
	slot := ui.Box().Style(style.Width(18), style.Height(18), style.NoShrink(true), style.Radius(t.Radius.Full), style.Align(style.Center), style.Justify(style.Center)).
		Role(ui.RoleStatus).Label(label).Focusable()
	slot.Children(func() {
		if opts.Live {
			pat := opts.LivePattern
			if pat == "" {
				pat = dots.PatternOrbit
			}
			design.DotLoader(pat, 12, scale.Solid, "")
		} else {
			ui.Box().Style(style.Width(7), style.Height(7), style.NoShrink(true), style.Radius(t.Radius.Full), style.Background(scale.Solid))
		}
	})
	design.Tooltip(slot, label)
	return slot
}

type selectedScrollKey struct {
	scroll *ui.ScrollState
	key    string
}

type selectedScrollState[T comparable] struct {
	last        T
	lastVpW     float32
	initialized bool
}

// ensureSelectedVisible horizontally scrolls stripHost's own ScrollState so activeEl
// starts in view (clear of edge fades) on initial layout, stays visible on container
// resize, and follows subsequent selection changes, without ever scrolling outer
// vertical page containers or fighting manual horizontal scrolling.
func ensureSelectedVisible[T comparable](stripHost, listEl, activeEl ui.Element, key string, selected T) {
	if !stripHost.Valid() || !listEl.Valid() || !activeEl.Valid() {
		return
	}
	reg := fadeStripScrollRegistry()
	var scrollSt *ui.ScrollState
	if reg != nil {
		scrollSt = reg.byHost[stripHost.ID()]
	}
	if scrollSt == nil {
		return
	}
	st := pageWindowState(selectedScrollKey{scroll: scrollSt, key: key}, func() selectedScrollState[T] {
		return selectedScrollState[T]{last: selected}
	})
	if st == nil {
		return
	}
	ui.Effect(func() {
		vpW, itemW := stripHost.Size().Get().Width, activeEl.Size().Get().Width
		_ = listEl.Size().Get()
		maxX := scrollSt.MaxX()
		if vpW <= 0 || itemW <= 0 {
			return
		}
		itemB, listB := activeEl.LayoutBounds(), listEl.LayoutBounds()
		if itemB.W <= 0 {
			itemB = activeEl.Bounds()
		}
		if listB.W <= 0 {
			listB = listEl.Bounds()
		}
		if itemB.W <= 0 || (!st.initialized && listB.W > vpW+1 && maxX <= 1) {
			return
		}
		revealAnim := pick(design.MotionAnimated(), ui.Smooth, ui.Animation{})
		if !st.initialized || math.Abs(float64(vpW-st.lastVpW)) > 1 {
			st.initialized, st.last, st.lastVpW = true, selected, vpW
			scrollStripToItem(scrollSt, vpW, itemB.X-listB.X, itemB.W, revealAnim)
		} else if st.last != selected {
			st.last = selected
			scrollStripToItem(scrollSt, vpW, itemB.X-listB.X, itemB.W, revealAnim)
		}
	})
}

func scrollStripToItem(scrollSt *ui.ScrollState, vpW, relX, itemW float32, anim ui.Animation) {
	if scrollSt == nil {
		return
	}
	maxX := ui.Untrack(scrollSt.MaxX)
	if maxX <= 1 {
		return
	}
	curX := ui.Untrack(scrollSt.X)
	const edgeClear float32 = 28
	if relX >= curX+edgeClear && relX+itemW <= curX+vpW-edgeClear {
		return
	}
	targetX := max(float32(0), min(maxX, relX+itemW/2-vpW/2))
	scrollSt.ScrollTo(targetX, 0, anim)
}

func fitCanvasMiddleLine(p *ui.Painter, span ui.Span, maxW float32) (ui.Span, float32) {
	return design.FitCanvasSingleLine(p, span, maxW, true)
}
func singleLineTextHeight(size float32) float32 { return cachedSingleLineHeight(size) }

func shapedMultiLineHeight(text string, size, maxW float32) float32 {
	c := ui.Current()
	if c == nil || strings.TrimSpace(text) == "" || maxW <= 0 {
		return 0
	}
	if layout := c.ShapeText(bindNoBreakPairs(text), style.FontSize(size), maxW); layout != nil {
		return layout.Height
	}
	return 0
}

func measureMultiLineHeight(text string, size, maxW float32, maxLines int) float32 {
	h := shapedMultiLineHeight(text, size, maxW)
	if h <= 0 {
		return 0
	}
	if maxLines > 0 {
		if oneH := singleLineTextHeight(size); oneH > 0 {
			h = min(h, oneH*float32(maxLines)+2)
		}
	}
	return float32(math.Ceil(float64(h)))
}

func textExceedsMaxLines(text string, size, maxW float32, maxLines int) bool {
	if maxLines <= 0 {
		return false
	}
	oneH := singleLineTextHeight(size)
	return oneH > 0 && shapedMultiLineHeight(text, size, maxW) > oneH*float32(maxLines)+2
}
