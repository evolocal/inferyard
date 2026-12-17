package pages

import (
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
)

const scrollbarGutter = design.ScrollbarGutter

func fontScaleFactor(c *ui.Context) float32       { return design.FontScaleFactor(c) }
func estimatedContentWidth(c *ui.Context) float32 { return design.EstimatedContentWidth(c) }
func setContentWidthHint(c *ui.Context, width float32) {
	design.SetContentWidthHint(c, width)
}
func withContainerWidthHint(c *ui.Context, width float32, fn func()) {
	design.WithContainerWidthHint(c, width, fn)
}
func containerWidth(c *ui.Context, el ui.Element, fallback float32) float32 {
	return design.ContainerWidth(c, el, fallback)
}
func compactForWidth(c *ui.Context, w, threshold float32) bool {
	return design.CompactForWidth(c, w, threshold)
}
func gridColumnsForWidth(c *ui.Context, containerW, minColW, gap float32, maxCols int) int {
	return design.GridColumnsForWidth(c, containerW, minColW, gap, maxCols)
}
func fitMetricScale(c *ui.Context, samples []string, baseSize float32, weight int, availW float32) float32 {
	return cachedFitMetricScale(c, samples, baseSize, weight, availW)
}
func compactTimestamp(c *ui.Context, full string, fontSize, availW float32) string {
	return cachedCompactTimestamp(c, full, fontSize, availW)
}
func truncateCodeGroups(s string, keepHead, keepTail int) string {
	return design.TruncateCodeGroups(s, keepHead, keepTail)
}
func kvLabelWidthFor(c *ui.Context, containerW float32) float32 {
	return design.KVLabelWidthFor(c, containerW)
}

func truncTextMiddle(c *ui.Context, text string, size float32, weight int, color ui.Color, tabular bool) ui.Element {
	el := ui.Text(c, text).FontSize(size).TextColor(color).MinWidth(0).SingleLine().TruncateMiddle()
	if weight >= 700 {
		el.Bold()
	} else if weight > 0 && weight != 400 {
		el.FontWeight(weight)
	}
	if tabular {
		el.FontFeatures("tnum")
	}
	design.TooltipIfTruncatedStyled(c, el, text, text, design.TooltipStyleOptions{
		FontSize:   size,
		FontWeight: weight,
		AlignStart: true,
		ShowArrow:  true,
	})
	return el
}

func truncTextNoFocus(c *ui.Context, text string, size float32, weight int, color ui.Color, tabular bool) ui.Element {
	el := ui.Text(c, text).FontSize(size).TextColor(color).MinWidth(0).SingleLine()
	if weight >= 700 {
		el.Bold()
	} else if weight > 0 && weight != 400 {
		el.FontWeight(weight)
	}
	if tabular {
		el.FontFeatures("tnum")
	}
	return el
}

func truncTextMiddleNoFocus(c *ui.Context, text string, size float32, weight int, color ui.Color, tabular bool) ui.Element {
	return truncTextNoFocus(c, text, size, weight, color, tabular).TruncateMiddle()
}

func horizontalFadeMask(canLeft, canRight bool, fadeFrac float32) (ui.LinearGradient, bool) {
	return horizontalFadeMaskClearRight(canLeft, canRight, fadeFrac, 0)
}

// horizontalFadeMaskClearRight fades overflowing left/right content edges while keeping
// the rightmost rightClearFrac (e.g. a vertical scrollbar lane) completely opaque so the
// scrollbar thumb is never dimmed by the content fade.
func horizontalFadeMaskClearRight(canLeft, canRight bool, fadeFrac, rightClearFrac float32) (ui.LinearGradient, bool) {
	if !canLeft && !canRight {
		return ui.LinearGradient{}, false
	}
	black := ui.RGB(0, 0, 0)
	clearR := max(float32(0), min(float32(0.25), rightClearFrac))
	end := 1 - clearR
	f := max(float32(0.04), min(float32(0.18), fadeFrac))
	if end < f*2+0.02 {
		f = max(float32(0.02), (end-0.02)/2)
	}
	stops := make([]ui.GradientStop, 0, 6)
	if canLeft {
		stops = append(stops, ui.GradientStop{Color: ui.Transparent, At: 0}, ui.GradientStop{Color: black, At: f})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 0})
	}
	if canRight {
		stops = append(stops, ui.GradientStop{Color: black, At: end - f}, ui.GradientStop{Color: ui.Transparent, At: end})
		if clearR > 0 {
			stops = append(stops, ui.GradientStop{Color: black, At: end}, ui.GradientStop{Color: black, At: 1})
		}
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 1})
	}
	return ui.LinearGradient{Angle: 90, Stops: stops}, true
}

func verticalFadeMask(canTop, canBottom bool, fadeFrac float32) (ui.LinearGradient, bool) {
	if !canTop && !canBottom {
		return ui.LinearGradient{}, false
	}
	black := ui.RGB(0, 0, 0)
	f := max(float32(0.04), min(float32(0.16), fadeFrac))
	stops := make([]ui.GradientStop, 0, 4)
	if canTop {
		stops = append(stops, ui.GradientStop{Color: ui.Transparent, At: 0}, ui.GradientStop{Color: black, At: f})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 0})
	}
	if canBottom {
		stops = append(stops, ui.GradientStop{Color: black, At: 1 - f}, ui.GradientStop{Color: ui.Transparent, At: 1})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 1})
	}
	return ui.LinearGradient{Angle: 180, Stops: stops}, true
}

func drawQuietChevron(c *ui.Context, left bool, color ui.Color) ui.Element {
	return ui.Box(c).Size(12, 12).Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
		var path ui.Path
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		dx, dy := float32(2.2), float32(3.8)
		if left {
			path.MoveTo(cx+dx, cy-dy).LineTo(cx-dx, cy).LineTo(cx+dx, cy+dy)
		} else {
			path.MoveTo(cx-dx, cy-dy).LineTo(cx+dx, cy).LineTo(cx-dx, cy+dy)
		}
		p.StrokePath(&path, 1.5, color)
	})
}

type fadeStripOptions struct {
	MaxWidthPercent float32
	ShowArrows      bool
	ArrowWidth      float32
	FadeWidth       float32
	Scroll          *ui.ScrollState
}

// horizontalFadeStrip wraps a row of items (tabs, segmented control, chips, icon strip)
// in a horizontal scroll container that fades ONLY the edge(s) where more content sits
// and shows quiet edge chevron controls over the cleared edge.
func horizontalFadeStrip(c *ui.Context, key string, opts fadeStripOptions, build func()) ui.Element {
	t := tokens(c)
	host := ui.Box(c.Key("fade-strip-" + key)).MinWidth(0)
	if opts.MaxWidthPercent > 0 {
		host.MaxWidthPercent(opts.MaxWidthPercent)
	} else {
		host.MaxWidthPercent(100)
	}
	st := opts.Scroll
	if st == nil {
		st = ui.Local(host, "scroll", func() ui.ScrollState { return ui.ScrollState{} })
	}
	arrowW := opts.ArrowWidth
	if arrowW <= 0 {
		arrowW = 20
	}
	fadeW := opts.FadeWidth
	if fadeW <= 0 {
		fadeW = 24
	}
	canLeft := st.X > 1
	canRight := st.MaxX > 1 && st.X < st.MaxX-1
	hostW := host.LayoutBounds().W
	if hostW <= 0 {
		hostW = host.Bounds().W
	}
	fadeFrac := float32(0.10)
	if hostW > 0 {
		fadeFrac = min(0.18, max(0.05, fadeW/hostW))
	}
	step := max(float32(96), hostW*0.62)

	host.Children(func() {
		sc := ui.ScrollHorizontal(c.Key("fade-sc-" + key)).MinWidth(0).MaxWidthPercent(100).
			TrackScroll(st).Scrollbars(false)
		if g, ok := horizontalFadeMask(canLeft, canRight, fadeFrac); ok {
			sc.MaskLinearGradient(g)
		}
		sc.Children(build)

		if opts.ShowArrows && canLeft {
			btn := ui.ButtonBase(c.Key("fade-left-"+key)).Absolute().Left(0).Top(0).Bottom(0).Width(arrowW).
				AlignItems(ui.Center).Justify(ui.Center).Label(tr(c, "common.scroll_left"))
			fg := t.Color.FgSecondary
			if btn.Hovered() {
				fg = t.Color.FgPrimary
			}
			btn.Children(func() { drawQuietChevron(c, true, fg) })
			if btn.Clicked() {
				st.ScrollTo(max(0, st.X-step), 0, ui.Smooth)
			}
		}
		if opts.ShowArrows && canRight {
			btn := ui.ButtonBase(c.Key("fade-right-"+key)).Absolute().Right(0).Top(0).Bottom(0).Width(arrowW).
				AlignItems(ui.Center).Justify(ui.Center).Label(tr(c, "common.scroll_right"))
			fg := t.Color.FgSecondary
			if btn.Hovered() {
				fg = t.Color.FgPrimary
			}
			btn.Children(func() { drawQuietChevron(c, false, fg) })
			if btn.Clicked() {
				st.ScrollTo(min(st.MaxX, st.X+step), 0, ui.Smooth)
			}
		}
	})
	return host
}

// verticalFadeScroll wraps a vertical scroll list/menu with dynamic top/bottom edge fades
// that appear ONLY while more items sit past that edge, reserving a consistent right lane
// so items and trailing icons never shift horizontally between frames or while filtering.
func verticalFadeScroll(c *ui.Context, key string, maxH float32, label string, build func()) ui.Element {
	return verticalFadeScrollBleed(c, key, maxH, label, 0, build)
}

// verticalFadeScrollBleed expands a vertical fade scroll container into its parent's right
// padding (when bleed >= scrollbarGutter) while keeping content aligned via matching inner
// right padding, so the overlay scrollbar glides in the parent's margin gutter without being
// dimmed by the top/bottom content fade mask.
func verticalFadeScrollBleed(c *ui.Context, key string, maxH float32, label string, bleed float32, build func()) ui.Element {
	host := ui.Column(c.Key("vfade-host-" + key)).MinWidth(0)
	bleeding := bleed >= scrollbarGutter
	if bleeding {
		host.AlignSelf(ui.Stretch).Margin(0, -bleed, 0, 0)
	} else {
		host.FillWidth()
	}
	if maxH > 0 {
		host.MaxHeight(maxH)
	}
	st := ui.Local(host, "vscroll", func() ui.ScrollState { return ui.ScrollState{} })
	probed := ui.Local(host, "vfade-probed", func() bool { return false })
	if !*probed {
		*probed = true
		c.After(time.Millisecond)
	}
	canTop := st.Y > 1
	canBottom := st.MaxY > 1 && st.Y < st.MaxY-1
	hostH := host.LayoutBounds().H
	if hostH <= 0 {
		hostH = maxH
	}
	fadeFrac := float32(0.08)
	if hostH > 0 {
		fadeFrac = min(0.14, max(0.04, 18/hostH))
	}
	rightPad := scrollbarGutter
	if bleeding {
		rightPad = bleed
	}
	host.Children(func() {
		sv := components.ScrollView(c.Key("vfade-sv-"+key), components.ScrollViewOptions{}).
			FillWidth().MinWidth(0).MinHeight(0).Padding(0, rightPad, 0, 0).
			TrackScroll(st).Scrollbars(false)
		if label != "" {
			sv.Label(label)
		}
		if maxH > 0 {
			sv.MaxHeight(maxH)
		}
		// Scrollbars(false) hides built-in bars so the fade mask affects ONLY content,
		// while the overlay scrollbar sibling rendered below stays 100% crisp at both ends.
		if g, ok := verticalFadeMask(canTop, canBottom, fadeFrac); ok {
			sv.MaskLinearGradient(g)
		}
		sv.Children(build)
		design.RenderOverlayScrollbars(c, host, sv, design.OverlayScrollbarOptions{
			Key:          "vfade-" + key,
			Scroll:       st,
			Vertical:     true,
			HitZoneWidth: min(design.ScrollbarHitZoneWidth, rightPad),
			SurfaceColor: tokens(c).Color.Elevated,
		})
	})
	return host
}

// fadedMenuText renders a single-line option name in a menu/select row that fades
// softly into its row edge instead of ending in an ellipsis when too long, returning
// the text element and whether it overflowed its row box.
func fadedMenuText(c *ui.Context, text string, size float32, weight int, fg ui.Color) (ui.Element, bool) {
	box := ui.Box(c).Grow(1).MinWidth(0).ClipX()
	natW := cachedMeasureTextWidth(c, text, size, weight, false)
	boxW := box.LayoutBounds().W
	if boxW <= 0 {
		boxW = box.Bounds().W
	}
	overflows := boxW > 0 && natW > boxW+1
	if overflows {
		fadeFrac := min(float32(0.24), max(float32(0.08), 22/boxW))
		if g, ok := horizontalFadeMask(false, true, fadeFrac); ok {
			box.MaskLinearGradient(g)
		}
	}
	var txt ui.Element
	box.Children(func() {
		txt = ui.Text(c, text).FontSize(size).TextColor(fg).NoWrap()
		if weight >= 700 {
			txt.Bold()
		} else if weight > 0 && weight != 400 {
			txt.FontWeight(weight)
		}
	})
	return txt, overflows
}

// adaptiveStatusBadge renders a full status pill normally, or steps back to a crisp
// colored dot (preserving the full label for tooltip and screen readers) when
// compactToDot is true. Status text is never cut.
func adaptiveStatusBadge(c *ui.Context, label string, kind stateKind, opts badgeOptions, compactToDot bool) ui.Element {
	if !compactToDot {
		return inlineBadge(c, label, kind, opts)
	}
	t := tokens(c)
	scale := stateScale(c, kind)
	slot := ui.Box(c).Size(18, 18).Shrink(0).Radius(t.Radius.Full).
		AlignItems(ui.Center).Justify(ui.Center).
		Role(ui.RoleStatus).Label(label).Focusable()
	slot.Children(func() {
		if opts.Live {
			pat := opts.LivePattern
			if pat == "" {
				pat = dots.PatternOrbit
			}
			dotLoader(c, pat, 12, scale.Solid, "")
		} else {
			ui.Box(c).Size(7, 7).Shrink(0).Radius(t.Radius.Full).Background(scale.Solid)
		}
	})
	studioTooltip(c, slot, label)
	return slot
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
func ensureSelectedVisible[T comparable](c *ui.Context, stripHost, listEl, activeEl ui.Element, key string, selected T) {
	if !stripHost.Valid() || !listEl.Valid() || !activeEl.Valid() {
		return
	}
	st := ui.Local(stripHost, key, func() selectedScrollState[T] {
		return selectedScrollState[T]{last: selected}
	})
	vpW := stripHost.LayoutBounds().W
	itemB, listB := activeEl.LayoutBounds(), listEl.LayoutBounds()
	if vpW <= 0 || itemB.W <= 0 {
		return
	}
	scrollSt := ui.Local(stripHost, "scroll", func() ui.ScrollState { return ui.ScrollState{} })
	if !st.initialized && listB.W > vpW+1 && scrollSt.MaxX <= 1 {
		return
	}
	revealAnim := pick(motionAnimated(c), ui.Smooth, ui.Animation{})
	if !st.initialized || math.Abs(float64(vpW-st.lastVpW)) > 1 {
		st.initialized, st.last, st.lastVpW = true, selected, vpW
		scrollStripToItem(scrollSt, vpW, itemB.X-listB.X, itemB.W, revealAnim)
		return
	}
	if st.last != selected {
		st.last = selected
		scrollStripToItem(scrollSt, vpW, itemB.X-listB.X, itemB.W, revealAnim)
	}
}

func scrollStripToItem(scrollSt *ui.ScrollState, vpW, relX, itemW float32, anim ui.Animation) {
	if scrollSt == nil || scrollSt.MaxX <= 1 {
		return
	}
	const edgeClear float32 = 28
	if relX >= scrollSt.X+edgeClear && relX+itemW <= scrollSt.X+vpW-edgeClear {
		return
	}
	targetX := max(float32(0), min(scrollSt.MaxX, relX+itemW/2-vpW/2))
	scrollSt.ScrollTo(targetX, 0, anim)
}

func fitCanvasMiddleLine(p *ui.Painter, span ui.Span, maxW float32) (ui.Span, float32) {
	return design.FitCanvasSingleLine(p, span, maxW, true)
}

func singleLineTextHeight(c *ui.Context, size float32) float32 {
	return cachedSingleLineHeight(c, size)
}

func measureMultiLineHeight(c *ui.Context, text string, size, maxW float32, maxLines int) float32 {
	if strings.TrimSpace(text) == "" || maxW <= 0 {
		return 0
	}
	_, h := c.MeasureText(maxW, ui.Span{Text: bindNoBreakPairs(text), Size: size})
	if maxLines > 0 {
		if oneH := singleLineTextHeight(c, size); oneH > 0 {
			h = min(h, oneH*float32(maxLines)+2)
		}
	}
	return float32(math.Ceil(float64(h)))
}

func textExceedsMaxLines(c *ui.Context, text string, size, maxW float32, maxLines int) bool {
	if strings.TrimSpace(text) == "" || maxW <= 0 || maxLines <= 0 {
		return false
	}
	_, fullH := c.MeasureText(maxW, ui.Span{Text: bindNoBreakPairs(text), Size: size})
	oneH := singleLineTextHeight(c, size)
	return oneH > 0 && fullH > oneH*float32(maxLines)+2
}
