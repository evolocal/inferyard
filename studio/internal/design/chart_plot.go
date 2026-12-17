package design

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	base "github.com/egoist/mygo/ui/chart"
)

func ResourcePlotPrepare(data ChartData, state *ChartState) ([]int, [][]float64, base.Linear, bool) {
	var seriesIdx []int
	var allValues [][]float64
	lo, hi, valid := 0.0, 0.0, false
	for j, s := range data.Series {
		if state != nil && state.Hidden[s.ID] {
			continue
		}
		values := make([]float64, len(data.Labels))
		for i := range values {
			if i >= len(s.Values) || math.IsNaN(s.Values[i]) || math.IsInf(s.Values[i], 0) {
				values[i] = math.NaN()
				continue
			}
			v := s.Values[i]
			values[i], valid = v, true
			lo, hi = min(lo, v), max(hi, v)
		}
		seriesIdx, allValues = append(seriesIdx, j), append(allValues, values)
	}
	if lo == hi {
		hi = lo + 1
	}
	y := base.NewLinear(lo, hi).Nice(4)
	if math.IsNaN(y.Lo) || math.IsInf(y.Lo, 0) || math.IsNaN(y.Hi) || math.IsInf(y.Hi, 0) || math.IsInf(y.Hi-y.Lo, 0) {
		valid = false
	}
	return seriesIdx, allValues, y, valid
}

func ResourceDescribePoint(data ChartData, seriesIdx []int, idx int) string {
	if idx < 0 || idx >= len(data.Labels) {
		return ""
	}
	parts := []string{data.Labels[idx]}
	for _, j := range seriesIdx {
		s := data.Series[j]
		if idx < len(s.Values) && !math.IsNaN(s.Values[idx]) && !math.IsInf(s.Values[idx], 0) {
			parts = append(parts, s.Label+": "+strconv.FormatFloat(s.Values[idx], 'g', 5, 64))
		}
	}
	return strings.Join(parts, "; ")
}

func ResourceLinePlot(grp *ResourceHoverGroupState, state *ChartState, data ChartData, opts ResourcePlotOptions) ui.Element {
	e := ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(TokensOf().Space.Rel.Group))
	if state == nil {
		if opts.ID != "" {
			state = windowState(resourcePlotStateKey(opts.ID), func() ChartState { return ChartState{Index: -1} })
		}
		if state == nil {
			state = &ChartState{Index: -1}
		}
	}
	h := pick(opts.Height > 0, opts.Height, float32(140))
	e.Children(func() {
		seriesIdx, allValues, y, valid := ResourcePlotPrepare(data, state)
		if state.Index < -1 || state.Index >= len(data.Labels) || !valid {
			state.Index = -1
		}
		if !valid {
			ui.Column().Style(style.Width(style.Fill), style.Height(h), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				Text("—").Style(style.TextColor(style.Palette.TextMuted))
			})
			return
		}
		renderResourcePlotBody(&resourcePlotSpec{
			grp: grp, state: state, data: data, opts: opts,
			plotH: h, seriesIdx: seriesIdx, allValues: allValues, y: y,
		})
	})
	return e
}

func renderResourcePlotBody(rp *resourcePlotSpec) {
	c := ui.Current()
	rp.theme, rp.tok, rp.coord = ui.Untrack(c.Theme), TokensOf(), SyncHoverCoordinator()
	x := base.NewBand(rp.data.Labels...).Padding(.3, .3)
	rp.xs = make([]float32, len(rp.data.Labels))
	for i := range rp.xs {
		rp.xs[i] = x.At(i)
	}
	holder := ui.Column().Style(
		style.Width(style.Fill),
		style.MinWidth(0),
		style.Height(rp.plotH),
		style.Padding(rp.tok.Space.Inset.NestedY, rp.tok.Space.Inset.NestedY, 0, 0),
	)
	width := estimateResourcePlotWidth(holder, rp.tok)
	rp.axes = rp.buildAxes(c, width)
	holder.Children(func() {
		base.Plot(rp.axes, rp.renderPlotArea).Style(style.Width(style.Fill), style.Height(style.Fill), style.MinWidth(0))
	})
}

func estimateResourcePlotWidth(holder ui.Element, tok Tokens) float32 {
	if width := holder.LayoutBounds().W; width > 0 {
		return width
	}
	contentW := EstimatedContentWidth()
	cols := GridColumnsForWidth(contentW, 300, tok.Space.Rel.Group, 2)
	if cols <= 1 {
		return max(float32(200), contentW-tok.Space.Inset.NestedX*2-2)
	}
	return max(float32(200), (contentW-tok.Space.Rel.Group)/2-tok.Space.Inset.NestedX*2-2)
}

func (rp *resourcePlotSpec) buildAxes(c *ui.Context, width float32) base.Axes {
	rp.axisSize = rp.tok.Type.ShellLabel
	yTicks := rp.y.Ticks(4)
	rp.leftAxisW = TabularSampleWidth("99999.9", rp.axisSize, 400)
	for _, tick := range yTicks {
		if tw := TabularSampleWidth(tick.Label, rp.axisSize, 400); tw > rp.leftAxisW {
			rp.leftAxisW = tw
		}
	}
	rp.tickWidth = rp.theme.Space(11)
	tickAttrs := style.Of(style.FontSize(rp.axisSize), style.FontFeatures("tnum"))
	for _, label := range rp.data.Labels {
		var w float32
		if layout := c.ShapeText(label, tickAttrs, 0); layout != nil {
			w = layout.Width
		}
		rp.tickWidth = max(rp.tickWidth, min(rp.theme.Space(24), w+rp.theme.Space(3)))
	}
	step := max(1, int(math.Ceil(float64(len(rp.xs))/float64(max(1, int((width-rp.leftAxisW-16)/rp.tickWidth))))))
	var ticks []base.Tick
	for i := 0; i < len(rp.xs); i += step {
		ticks = append(ticks, base.Tick{At: rp.xs[i], Label: rp.data.Labels[i]})
	}
	return base.Axes{Left: yTicks, Bottom: ticks, Label: rp.renderAxisLabel, Gap: rp.tok.Space.Rel.Tight}
}

func (rp *resourcePlotSpec) renderAxisLabel(side base.Side, tick base.Tick) {
	if side == base.Left {
		ui.Row().Style(style.Width(rp.leftAxisW), style.Justify(style.End)).Children(func() {
			Text(tick.Label).Style(style.NoWrap(true), style.FontSize(rp.axisSize), style.FontFeatures("tnum"), style.TextColor(rp.theme.TextMuted))
		})
		return
	}
	if side == base.Bottom {
		lbl := Text(tick.Label).Style(
			style.SingleLine(true),
			style.MaxWidth(max(28, rp.tickWidth-8)),
			style.Ellipsis("…"),
			style.FontSize(rp.axisSize),
			style.FontFeatures("tnum"),
			style.TextColor(rp.theme.TextMuted),
		)
		TooltipIfTruncated(lbl, tick.Label, tick.Label, rp.axisSize, false)
		return
	}
	Text(tick.Label).Style(style.NoWrap(true), style.FontSize(rp.axisSize), style.FontFeatures("tnum"), style.TextColor(rp.theme.TextMuted))
}

func (rp *resourcePlotSpec) renderPlotArea(area ui.Element) {
	c := ui.Current()
	area.Role(ui.RoleGroup).Label(rp.opts.Label).Description(rp.opts.Description).Focusable()
	inter := ui.NewSignal(resourcePlotInteraction{
		index:  rp.state.Index,
		active: rp.grp != nil && rp.grp.PointerActive,
	})
	var cancelOpen func()
	cancelOpenTimer := func() {
		if cancelOpen != nil {
			cancelOpen()
			cancelOpen = nil
		}
	}
	ui.OnCleanup(cancelOpenTimer)

	rp.bindPlotInput(c, area, inter, &cancelOpen, cancelOpenTimer)
	area.Value(func() string {
		if idx := inter.Get().index; idx >= 0 {
			return ResourceDescribePoint(rp.data, rp.seriesIdx, idx)
		}
		return ""
	})
	rp.drawPlotBackground(area, inter)
	rp.renderPlotSeries(inter)
	rp.renderPlotOverlay(c, area, inter)
}

func scaledResourcePlotPositions(area ui.Element, xs []float32) []float32 {
	aw, raw := area.Bounds().W, area.LayoutBounds().W
	if aw <= 0 || raw <= 0 || aw == raw {
		return xs
	}
	positions := make([]float32, len(xs))
	for i, xv := range xs {
		positions[i] = xv * raw / aw
	}
	return positions
}

func (rp *resourcePlotSpec) bindPlotInput(
	c *ui.Context,
	area ui.Element,
	inter *ui.Signal[resourcePlotInteraction],
	cancelOpen *func(),
	cancelOpenTimer func(),
) {
	area.OnKey(func(ev ui.KeyEvent) bool {
		n := len(rp.xs)
		if ev.Mods != 0 || n == 0 {
			return false
		}
		cur := inter.Peek()
		moveKey := func(i int) bool {
			next := max(0, min(n-1, i))
			prev := cur.index
			rp.state.Index = next
			cur.index, cur.byPointer, cur.dismissed = next, false, false
			inter.Set(cur)
			area.Repaint()
			if next != prev {
				if desc := ResourceDescribePoint(rp.data, rp.seriesIdx, next); desc != "" {
					c.Announce(desc)
				}
			}
			return true
		}
		switch ev.Key {
		case ui.KeyRight:
			return moveKey(pick(cur.index < 0, 0, cur.index+1))
		case ui.KeyLeft:
			return moveKey(pick(cur.index < 0, n-1, cur.index-1))
		case ui.KeyHome:
			return moveKey(0)
		case ui.KeyEnd:
			return moveKey(n - 1)
		case ui.KeyEscape:
			if cur.index < 0 {
				return false
			}
			rp.state.Index = -1
			cur.index, cur.byPointer, cur.dismissed = -1, false, true
			inter.Set(cur)
			area.Repaint()
			return true
		}
		return false
	})

	area.OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind != ui.PointerPress || len(rp.xs) == 0 {
			return
		}
		positions := scaledResourcePlotPositions(area, rp.xs)
		aw := area.Bounds().W
		idx := pick(aw > 0, base.Nearest(positions, ev.X/max(1, aw)), 0)
		now := FrameNow()
		rp.state.Index = idx
		if rp.grp != nil {
			rp.grp.PointerActive, rp.grp.LastActiveAt = true, now
		}
		cancelOpenTimer()
		cur := inter.Peek()
		cur.index, cur.px, cur.py, cur.over = idx, ev.X, ev.Y, true
		cur.byPointer, cur.dismissed, cur.active = false, false, true
		inter.Set(cur)
		area.Repaint()
	})

	selectAtPointer := func(cur *resourcePlotInteraction, px float32, now time.Time) {
		if aw := area.Bounds().W; aw > 0 {
			positions := scaledResourcePlotPositions(area, rp.xs)
			cur.index = base.Nearest(positions, px/aw)
			cur.byPointer = true
			rp.state.Index = cur.index
		}
		cur.active = true
		if rp.grp != nil {
			rp.grp.PointerActive, rp.grp.LastActiveAt = true, now
		}
	}

	area.OnPointerMove(func(px, py float32) {
		if len(rp.xs) == 0 {
			return
		}
		now := FrameNow()
		cur := inter.Peek()
		if !cur.over || px != cur.px || py != cur.py {
			cur.dismissed = false
		}
		cur.over, cur.px, cur.py = true, px, py
		if rp.grp == nil {
			if !cur.dismissed {
				selectAtPointer(&cur, px, now)
			}
			inter.Set(cur)
			area.Repaint()
			return
		}
		rp.grp.AnyOverInPass = true
		if rp.grp.HoverChartID != area.ID() {
			rp.grp.HoverChartID, rp.grp.HoverSince = area.ID(), now
		}
		if cur.dismissed {
			inter.Set(cur)
			return
		}
		warm := rp.grp.PointerActive || (!rp.grp.LastActiveAt.IsZero() && now.Sub(rp.grp.LastActiveAt) <= LabelWarmWindow)
		if warm {
			cancelOpenTimer()
			selectAtPointer(&cur, px, now)
			inter.Set(cur)
			area.Repaint()
			return
		}
		if wait := LabelOpenDelay - now.Sub(rp.grp.HoverSince); wait > 0 {
			if *cancelOpen == nil {
				*cancelOpen = c.After(wait, func() {
					*cancelOpen = nil
					latest := inter.Peek()
					tNow := FrameNow()
					if !latest.over || latest.dismissed || rp.coord.IsFast(tNow) {
						return
					}
					selectAtPointer(&latest, latest.px, tNow)
					inter.Set(latest)
					area.Repaint()
				})
			}
		} else if !rp.coord.IsFast(now) {
			cancelOpenTimer()
			selectAtPointer(&cur, px, now)
			area.Repaint()
		}
		inter.Set(cur)
	})

	area.OnHover(func(in bool) {
		if in {
			return
		}
		cancelOpenTimer()
		cur := inter.Peek()
		if !cur.over {
			return
		}
		cur.over, cur.dismissed, cur.active = false, false, false
		if cur.byPointer {
			cur.index, cur.byPointer = -1, false
			rp.state.Index = -1
		}
		if rp.grp != nil && rp.grp.HoverChartID == area.ID() {
			rp.grp.HoverChartID, rp.grp.PointerActive = 0, false
		}
		inter.Set(cur)
		area.Repaint()
	})
}

func (rp *resourcePlotSpec) drawPlotBackground(area ui.Element, inter *ui.Signal[resourcePlotInteraction]) {
	area.Draw(func(painter *ui.Painter, r ui.Rect) {
		for _, tick := range rp.axes.Left {
			painter.Line(r.X, base.Y(r, tick.At), r.X+r.W, base.Y(r, tick.At), 1, rp.theme.Border.Alpha(pick(tick.Value == 0, float32(.8), float32(.45))))
		}
		if selected := inter.Peek().index; selected >= 0 && selected < len(rp.xs) {
			w := max(12, r.W/float32(len(rp.xs))*.8)
			painter.Fill(ui.Rect{X: base.X(r, rp.xs[selected]) - w/2, Y: r.Y, W: w, H: r.H}, rp.theme.Text.Alpha(.025), 6)
		}
	})
}

func (rp *resourcePlotSpec) renderPlotSeries(inter *ui.Signal[resourcePlotInteraction]) {
	for k, j := range rp.seriesIdx {
		rp.renderSingleSeries(rp.data.Series[j], rp.allValues[k], inter)
	}
}

func (rp *resourcePlotSpec) renderSingleSeries(s ChartSeries, vals []float64, inter *ui.Signal[resourcePlotInteraction]) {
	shade := pick(s.Color.IsSet(), s.Color, rp.theme.Accent)
	ui.Box().Key(s.ID).Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Bottom(0)).Children(func() {
		ys := make([]float32, len(vals))
		for i, v := range vals {
			ys[i] = rp.y.At(v)
		}
		ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Bottom(0)).Draw(func(p *ui.Painter, r ui.Rect) {
			p.StrokePath(base.Line(r, rp.xs, ys, base.CurveMonotone), 2, shade)
		})
		if len(rp.xs) <= 32 {
			for i, v := range vals {
				if math.IsNaN(v) || math.IsInf(v, 0) {
					continue
				}
				base.Point(rp.xs[i], ys[i], 6, 6).Style(style.Radius(3), style.Background(shade))
			}
		}
		ui.DynamicOn(func() int { return inter.Get().index }, func(selected int) {
			if selected < 0 || selected >= len(vals) {
				return
			}
			v := vals[selected]
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return
			}
			base.Point(rp.xs[selected], ys[selected], 16, 16).Style(style.Radius(8), style.Background(shade.Alpha(.16)))
			if len(rp.xs) > 32 {
				base.Point(rp.xs[selected], ys[selected], 6, 6).Style(style.Radius(3), style.Background(shade))
			}
		})
	})
}

func (rp *resourcePlotSpec) renderPlotOverlay(c *ui.Context, area ui.Element, inter *ui.Signal[resourcePlotInteraction]) {
	ui.DynamicOn(func() int { return inter.Get().index }, func(selected int) {
		if selected >= 0 && selected < len(rp.xs) {
			base.RuleX(rp.xs[selected], 1).Style(style.Background(rp.theme.TextMuted.Alpha(.3)))
		}
	})
	ui.DynamicOn(func() resourcePlotTipKey {
		st := inter.Get()
		pointerVisible := st.byPointer && st.over && (rp.grp == nil || st.active)
		focusVisible := !st.byPointer && area.Focused()
		if st.index < 0 || st.index >= len(rp.xs) || st.dismissed || (!pointerVisible && !focusVisible) {
			return resourcePlotTipKey{}
		}
		return resourcePlotTipKey{show: true, selected: st.index, byPointer: st.byPointer}
	}, func(tk resourcePlotTipKey) {
		if !tk.show {
			return
		}
		var anchor ui.Element
		if tk.byPointer {
			anchor = ui.Box().Style(
				style.Position(style.Absolute),
				style.Left(func() float32 { return inter.Get().px }),
				style.Top(func() float32 { return inter.Get().py }),
				style.Width(0),
				style.Height(0),
			).PassThrough(true)
		} else {
			anchor = base.RuleX(rp.xs[tk.selected], 0).PassThrough(true)
		}
		ui.AttachTo(anchor, ui.Placement{
			Side:       ui.SideRight,
			Align:      style.Center,
			Offset:     rp.tok.Space.Rel.Group,
			EdgeMargin: rp.tok.Space.Rel.Tight,
		}, func(panel ui.Element) {
			panel.Key("resource-chart-tip-"+rp.opts.ID).
				Lang(ContextLocale()).
				PassThrough(true).
				Role(ui.RoleTooltip).
				Style(
					style.Direction(style.Vertical),
					style.MinWidth(rp.theme.Space(30)),
					style.MaxWidth(rp.theme.Space(80)),
					style.Padding(rp.tok.Space.Inset.NestedY, rp.tok.Space.Inset.NestedX),
					style.Gap(rp.tok.Space.Rel.Atomic),
					style.Radius(rp.tok.Radius.Floating),
					style.Background(rp.tok.Color.Elevated),
					style.BorderWidth(1),
					style.BorderColor(rp.tok.Color.BorderDefault),
					style.TextColor(rp.tok.Color.FgPrimary),
					style.Shadow(style.BoxShadow{X: 0, Y: rp.theme.Space(1), Blur: rp.theme.Space(4), Spread: 0, Color: style.RGBA(0, 0, 0, .14)}),
					TooltipTransition(ui.Untrack(func() bool { return c.Preferences().ReduceMotion })),
				)
			if rp.opts.Detail != nil {
				rp.opts.Detail(tk.selected)
			}
			TooltipEntrance(panel)
		})
	})
}
