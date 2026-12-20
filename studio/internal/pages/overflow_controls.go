package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

const scrollbarGutter = design.ScrollbarGutter

func fontScaleFactor() float32                        { return design.FontScaleFactor() }
func estimatedContentWidth() float32                  { return design.EstimatedContentWidth() }
func setContentWidthHint(width float32)               { design.SetContentWidthHint(width) }
func withContainerWidthHint(width float32, fn func()) { design.WithContainerWidthHint(width, fn) }
func containerWidth(el ui.Element, fallback float32) float32 {
	return design.ContainerWidth(el, fallback)
}
func compactForWidth(w, threshold float32) bool { return design.CompactForWidth(w, threshold) }
func gridColumnsForWidth(containerW, minColW, gap float32, maxCols int) int {
	return design.GridColumnsForWidth(containerW, minColW, gap, maxCols)
}
func fitMetricScale(samples []string, baseSize float32, weight int, availW float32) float32 {
	return cachedFitMetricScale(samples, baseSize, weight, availW)
}
func compactTimestamp(full string, fontSize, availW float32) string {
	return cachedCompactTimestamp(full, fontSize, availW)
}
func truncateCodeGroups(s string, keepHead, keepTail int) string {
	return design.TruncateCodeGroups(s, keepHead, keepTail)
}
func kvLabelWidthFor(containerW float32) float32 { return design.KVLabelWidthFor(containerW) }

func truncTextAttrs(size float32, weight int, color style.Color, tabular bool) []style.Attr {
	attrs := []style.Attr{style.FontSize(size), style.TextColor(color), style.MinWidth(0), style.SingleLine(true)}
	if weight >= 700 {
		attrs = append(attrs, style.FontWeight(style.Bold))
	} else if weight > 0 && weight != 400 {
		attrs = append(attrs, style.FontWeight(style.Weight(weight)))
	}
	if tabular {
		attrs = append(attrs, style.FontFeatures("tnum"))
	}
	return attrs
}

func truncTextMiddle(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	el := ui.Text(text).Style(truncTextAttrs(size, weight, color, tabular)...).TruncateMiddle()
	design.TooltipIfTruncatedStyled(el, text, text, design.TooltipStyleOptions{
		FontSize: size, FontWeight: weight, AlignStart: true, ShowArrow: true,
	})
	return el
}

func truncTextNoFocus(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	return ui.Text(text).Style(truncTextAttrs(size, weight, color, tabular)...)
}

func truncTextMiddleNoFocus(text string, size float32, weight int, color style.Color, tabular bool) ui.Element {
	return truncTextNoFocus(text, size, weight, color, tabular).TruncateMiddle()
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
	black := style.RGB(0, 0, 0)
	clearR := max(float32(0), min(float32(0.25), rightClearFrac))
	end := 1 - clearR
	f := max(float32(0.04), min(float32(0.18), fadeFrac))
	if end < f*2+0.02 {
		f = max(float32(0.02), (end-0.02)/2)
	}
	stops := make([]ui.GradientStop, 0, 6)
	if canLeft {
		stops = append(stops, ui.GradientStop{Color: style.Transparent, At: 0}, ui.GradientStop{Color: black, At: f})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 0})
	}
	if canRight {
		stops = append(stops, ui.GradientStop{Color: black, At: end - f}, ui.GradientStop{Color: style.Transparent, At: end})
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
	black := style.RGB(0, 0, 0)
	f := max(float32(0.04), min(float32(0.16), fadeFrac))
	stops := make([]ui.GradientStop, 0, 4)
	if canTop {
		stops = append(stops, ui.GradientStop{Color: style.Transparent, At: 0}, ui.GradientStop{Color: black, At: f})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 0})
	}
	if canBottom {
		stops = append(stops, ui.GradientStop{Color: black, At: 1 - f}, ui.GradientStop{Color: style.Transparent, At: 1})
	} else {
		stops = append(stops, ui.GradientStop{Color: black, At: 1})
	}
	return ui.LinearGradient{Angle: 180, Stops: stops}, true
}

func drawQuietChevron(left bool, color style.Color) ui.Element {
	return drawQuietChevronDynamic(left, func() style.Color { return color })
}

func drawQuietChevronDynamic(left bool, color func() style.Color) ui.Element {
	return ui.Box().Style(style.Width(12), style.Height(12), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		var path ui.Path
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		dx, dy := float32(2.2), float32(3.8)
		if left {
			path.MoveTo(cx+dx, cy-dy).LineTo(cx-dx, cy).LineTo(cx+dx, cy+dy)
		} else {
			path.MoveTo(cx-dx, cy-dy).LineTo(cx+dx, cy).LineTo(cx-dx, cy+dy)
		}
		p.StrokePath(&path, 1.5, color())
	})
}

type fadeStripOptions struct {
	MaxWidthPercent float32
	ShowArrows      bool
	ArrowWidth      float32
	FadeWidth       float32
	Scroll          *ui.ScrollState
}

type fadeStripKeyScrollKey struct{ key string }
type fadeStripHostRegistry struct{ byHost map[uint64]*ui.ScrollState }

func fadeStripScrollRegistry() *fadeStripHostRegistry {
	return pageWindowState("pages.fade_strip_scrolls", func() fadeStripHostRegistry {
		return fadeStripHostRegistry{byHost: map[uint64]*ui.ScrollState{}}
	})
}

func renderFadeStripArrow(key string, left bool, arrowW float32, t design.Tokens, onClick func()) {
	hovered := false
	var chev ui.Element
	edge := pick(left, style.Left(0), style.Right(0))
	labelKey := pick(left, "common.scroll_left", "common.scroll_right")
	btn := ui.ButtonBase().Key(key).Style(
		style.Position(style.Absolute), edge, style.Top(0), style.Bottom(0),
		style.Width(arrowW), style.Align(style.Center), style.Justify(style.Center),
	).Label(tr(labelKey))
	btn.OnHover(func(in bool) { hovered = in; chev.Repaint() })
	btn.Children(func() {
		chev = drawQuietChevronDynamic(left, func() style.Color {
			return pick(hovered, t.Color.FgPrimary, t.Color.FgSecondary)
		})
	})
	btn.OnClick(onClick)
}

// horizontalFadeStrip wraps a row of items (tabs, segmented control, chips, icon strip)
// in a horizontal scroll container that fades ONLY the edge(s) where more content sits
// and shows quiet edge chevron controls over the cleared edge.
func horizontalFadeStrip(key string, opts fadeStripOptions, build func()) ui.Element {
	t := design.TokensOf()
	maxW := opts.MaxWidthPercent
	if maxW <= 0 {
		maxW = 100
	}
	host := ui.Box().Key("fade-strip-"+key).Style(style.MinWidth(0), style.MaxWidth(style.Percent(maxW)))
	st := opts.Scroll
	if st == nil {
		if slot := pageWindowState(fadeStripKeyScrollKey{key: key}, ui.NewScrollState); slot != nil {
			st = *slot
		}
		if st == nil {
			st = ui.NewScrollState()
		}
	}
	if reg := fadeStripScrollRegistry(); reg != nil && host.Valid() {
		id := host.ID()
		reg.byHost[id] = st
		ui.OnCleanup(func() {
			if reg.byHost[id] == st {
				delete(reg.byHost, id)
			}
		})
	}
	arrowW, fadeW := opts.ArrowWidth, opts.FadeWidth
	if arrowW <= 0 {
		arrowW = 20
	}
	if fadeW <= 0 {
		fadeW = 24
	}
	stepFor := func() float32 {
		w := host.Bounds().W
		if w <= 0 {
			w = host.LayoutBounds().W
		}
		return max(float32(96), w*0.62)
	}

	host.Children(func() {
		sc := ui.ScrollView().Style(
			style.Direction(style.Horizontal), style.Overflow(style.ScrollX),
			style.MinWidth(0), style.MaxWidth(style.Percent(100)),
		).Key("fade-sc-" + key).TrackScroll(st).Scrollbars(false)

		ui.Effect(func() {
			x, maxX := st.X(), st.MaxX()
			hostW := host.Size().Get().Width
			fadeFrac := float32(0.10)
			if hostW > 0 {
				fadeFrac = min(0.18, max(0.05, fadeW/hostW))
			}
			if g, ok := horizontalFadeMask(x > 1, maxX > 1 && x < maxX-1, fadeFrac); ok {
				sc.Mask(ui.Mask{Image: g})
			} else {
				sc.Mask()
			}
		})
		sc.Children(build)

		if opts.ShowArrows {
			ui.Show(func() bool { return st.X() > 1 }, func() {
				renderFadeStripArrow("fade-left-"+key, true, arrowW, t, func() {
					st.ScrollTo(max(0, ui.Untrack(st.X)-stepFor()), 0, ui.Smooth)
				})
			})
			ui.Show(func() bool {
				maxX := st.MaxX()
				return maxX > 1 && st.X() < maxX-1
			}, func() {
				renderFadeStripArrow("fade-right-"+key, false, arrowW, t, func() {
					st.ScrollTo(min(ui.Untrack(st.MaxX), ui.Untrack(st.X)+stepFor()), 0, ui.Smooth)
				})
			})
		}
	})
	return host
}

// verticalFadeScroll wraps a vertical scroll list/menu with dynamic top/bottom edge fades
// that appear ONLY while more items sit past that edge, reserving a consistent right lane
// so items and trailing icons never shift horizontally between frames or while filtering.
func verticalFadeScroll(key string, maxH float32, label string, build func()) ui.Element {
	return verticalFadeScrollBleed(key, maxH, label, 0, build)
}

type vfadeScrollKey struct{ key string }

// verticalFadeScrollBleed expands a vertical fade scroll container into its parent's right
// padding (when bleed >= scrollbarGutter) while keeping content aligned via matching inner
// right padding, so the overlay scrollbar glides in the parent's margin gutter without being
// dimmed by the top/bottom content fade mask.
func verticalFadeScrollBleed(key string, maxH float32, label string, bleed float32, build func()) ui.Element {
	bleeding := bleed >= scrollbarGutter
	hostAttrs := []style.Attr{style.MinWidth(0)}
	if bleeding {
		hostAttrs = append(hostAttrs, style.AlignSelf(style.Stretch), style.Margin(0, -bleed, 0, 0))
	} else {
		hostAttrs = append(hostAttrs, style.Width(style.Fill))
	}
	if maxH > 0 {
		hostAttrs = append(hostAttrs, style.MaxHeight(maxH))
	}
	host := ui.Column().Key("vfade-host-" + key).Style(hostAttrs...)
	var st *ui.ScrollState
	if slot := pageWindowState(vfadeScrollKey{key: key}, ui.NewScrollState); slot != nil {
		st = *slot
	}
	if st == nil {
		st = ui.NewScrollState()
	}
	rightPad := pick(bleeding, bleed, scrollbarGutter)
	host.Children(func() {
		svAttrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), style.MinHeight(0), style.Padding(0, rightPad, 0, 0)}
		if maxH > 0 {
			svAttrs = append(svAttrs, style.MaxHeight(maxH))
		}
		sv := design.ScrollView(design.ScrollViewOptions{}).Key("vfade-sv-" + key).
			Style(svAttrs...).TrackScroll(st).Scrollbars(false)
		if label != "" {
			sv.Label(label)
		}
		// Scrollbars(false) hides built-in bars so the fade mask affects ONLY content,
		// while the overlay scrollbar sibling rendered below stays 100% crisp at both ends.
		ui.Effect(func() {
			y, maxY := st.Y(), st.MaxY()
			hostH := host.Size().Get().Height
			if hostH <= 0 {
				hostH = maxH
			}
			fadeFrac := float32(0.08)
			if hostH > 0 {
				fadeFrac = min(0.14, max(0.04, 18/hostH))
			}
			if g, ok := verticalFadeMask(y > 1, maxY > 1 && y < maxY-1, fadeFrac); ok {
				sv.Mask(ui.Mask{Image: g})
			} else {
				sv.Mask()
			}
		})
		sv.Children(build)
		design.RenderOverlayScrollbars(host, sv, design.OverlayScrollbarOptions{
			Key: "vfade-" + key, Scroll: st, Vertical: true,
			HitZoneWidth: min(design.ScrollbarHitZoneWidth, rightPad), SurfaceColor: design.TokensOf().Color.Elevated,
		})
	})
	return host
}
