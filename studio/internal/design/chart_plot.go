package design

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	base "github.com/egoist/mygo/ui/chart"
	"github.com/oneo-me/onevra/source/components"
	"github.com/oneo-me/onevra/source/components/chart"
)

type ResourceHoverGroupState struct {
	HoverChartID                 uint64
	HoverSince, LastActiveAt     time.Time
	PointerActive, AnyOverInPass bool
}

type resourcePlotLocal struct {
	px, py                        float32
	wasOver, byPointer, dismissed bool
	last                          int
}

type ResourcePlotOptions struct {
	ID, Label, Description string
	Height                 float32
	Detail                 func(*ui.Context, int)
}

func ResourcePlotPrepare(data chart.Data, state *chart.State) ([]int, [][]float64, base.Linear, bool) {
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

func ResourceDescribePoint(data chart.Data, seriesIdx []int, idx int) string {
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

func ResourceLinePlot(c *ui.Context, grp *ResourceHoverGroupState, state *chart.State, data chart.Data, opts ResourcePlotOptions) ui.Element {
	e := ui.Column(c).FillWidth().MinWidth(0).Gap(TokensOf(c).Space.Rel.Group)
	if state == nil {
		state = ui.Local(e, "resource-plot-state", func() chart.State { return chart.State{Index: -1} })
	}
	h := pick(opts.Height > 0, opts.Height, float32(140))
	e.Children(func() {
		seriesIdx, allValues, y, valid := ResourcePlotPrepare(data, state)
		if state.Index < -1 || state.Index >= len(data.Labels) || !valid {
			state.Index = -1
		}
		if !valid {
			ui.Column(c).FillWidth().Height(h).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				components.Text(c, "—").TextColor(c.Theme().TextMuted)
			})
			return
		}
		renderResourcePlotBody(&resourcePlotSpec{
			c: c, grp: grp, state: state, data: data, opts: opts,
			plotH: h, seriesIdx: seriesIdx, allValues: allValues, y: y,
		})
	})
	return e
}

type resourcePlotSpec struct {
	c         *ui.Context
	grp       *ResourceHoverGroupState
	state     *chart.State
	data      chart.Data
	opts      ResourcePlotOptions
	plotH     float32
	seriesIdx []int
	allValues [][]float64
	y         base.Linear

	theme     *ui.Theme
	tok       Tokens
	coord     *HoverCoordinator
	now       time.Time
	xs        []float32
	axes      base.Axes
	axisSize  float32
	leftAxisW float32
	tickWidth float32
}

type plotPointerEvent struct {
	px, py   float32
	clicked  bool
	moved    bool
	announce bool
}

func renderResourcePlotBody(rp *resourcePlotSpec) {
	rp.theme, rp.tok, rp.coord, rp.now = rp.c.Theme(), TokensOf(rp.c), SyncHoverCoordinator(rp.c), FrameNow(rp.c)
	x := base.NewBand(rp.data.Labels...).Padding(.3, .3)
	rp.xs = make([]float32, len(rp.data.Labels))
	for i := range rp.xs {
		rp.xs[i] = x.At(i)
	}
	holder := ui.Column(rp.c).FillWidth().MinWidth(0).Height(rp.plotH).Padding(rp.tok.Space.Inset.NestedY, rp.tok.Space.Inset.NestedY, 0, 0)
	width := estimateResourcePlotWidth(rp.c, holder, rp.tok)
	rp.axes = rp.buildAxes(width)
	holder.Children(func() {
		base.Plot(rp.c, rp.axes, rp.renderPlotArea).Fill().MinWidth(0).Gap(rp.tok.Space.Rel.Tight)
	})
}

func estimateResourcePlotWidth(c *ui.Context, holder ui.Element, tok Tokens) float32 {
	if width := holder.LayoutBounds().W; width > 0 {
		return width
	}
	contentW := EstimatedContentWidth(c)
	cols := GridColumnsForWidth(c, contentW, 300, tok.Space.Rel.Group, 2)
	if cols <= 1 {
		return max(float32(200), contentW-tok.Space.Inset.NestedX*2-2)
	}
	return max(float32(200), (contentW-tok.Space.Rel.Group)/2-tok.Space.Inset.NestedX*2-2)
}

func (rp *resourcePlotSpec) buildAxes(width float32) base.Axes {
	rp.axisSize = rp.tok.Type.ShellLabel
	yTicks := rp.y.Ticks(4)
	rp.leftAxisW = TabularSampleWidth(rp.c, "99999.9", rp.axisSize, 400)
	for _, tick := range yTicks {
		if tw := TabularSampleWidth(rp.c, tick.Label, rp.axisSize, 400); tw > rp.leftAxisW {
			rp.leftAxisW = tw
		}
	}
	rp.tickWidth = rp.theme.Space(11)
	for _, label := range rp.data.Labels {
		w, _ := rp.c.MeasureText(0, ui.Span{Text: label, Size: rp.axisSize, Features: "tnum"})
		rp.tickWidth = max(rp.tickWidth, min(rp.theme.Space(24), w+rp.theme.Space(3)))
	}
	step := max(1, int(math.Ceil(float64(len(rp.xs))/float64(max(1, int((width-rp.leftAxisW-16)/rp.tickWidth))))))
	var ticks []base.Tick
	for i := 0; i < len(rp.xs); i += step {
		ticks = append(ticks, base.Tick{At: rp.xs[i], Label: rp.data.Labels[i]})
	}
	return base.Axes{Left: yTicks, Bottom: ticks, Label: rp.renderAxisLabel}
}

func (rp *resourcePlotSpec) renderAxisLabel(side base.Side, tick base.Tick) {
	if side == base.Left {
		ui.Row(rp.c).Width(rp.leftAxisW).Justify(ui.End).Children(func() {
			components.Text(rp.c, tick.Label).NoWrap().FontSize(rp.axisSize).FontFeatures("tnum").TextColor(rp.theme.TextMuted)
		})
		return
	}
	if side == base.Bottom {
		lbl := components.Text(rp.c, tick.Label).SingleLine().MaxWidth(max(28, rp.tickWidth-8)).Ellipsis("…").
			FontSize(rp.axisSize).FontFeatures("tnum").TextColor(rp.theme.TextMuted)
		TooltipIfTruncated(rp.c, lbl, tick.Label, tick.Label, rp.axisSize, false)
		return
	}
	components.Text(rp.c, tick.Label).NoWrap().FontSize(rp.axisSize).FontFeatures("tnum").TextColor(rp.theme.TextMuted)
}

func (rp *resourcePlotSpec) renderPlotArea(area ui.Element) {
	area.Role(ui.RoleGroup).Label(rp.opts.Label).Description(rp.opts.Description).Focusable()
	st := ui.Local(area, "resource-plot-sel", func() resourcePlotLocal { return resourcePlotLocal{last: -1} })
	positions := scaledResourcePlotPositions(area, rp.xs)
	announce := rp.handlePlotKeyboard(area, st, len(rp.xs))
	px, py, over := rp.handlePlotPointer(area, st, positions, announce)
	selected := rp.syncPlotSelection(area, st, announce)
	rp.drawPlotBackground(area, selected)
	rp.renderPlotSeries(selected)
	rp.renderPlotOverlay(area, st, selected, px, py, over)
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

func (rp *resourcePlotSpec) handlePlotKeyboard(area ui.Element, st *resourcePlotLocal, n int) bool {
	if n == 0 {
		return false
	}
	moveKey := func(i int) bool {
		rp.state.Index, st.byPointer, st.dismissed = max(0, min(n-1, i)), false, false
		return true
	}
	switch {
	case area.Shortcut(0, ui.KeyRight):
		return moveKey(pick(rp.state.Index < 0, 0, rp.state.Index+1))
	case area.Shortcut(0, ui.KeyLeft):
		return moveKey(pick(rp.state.Index < 0, n-1, rp.state.Index-1))
	case area.Shortcut(0, ui.KeyHome):
		return moveKey(0)
	case area.Shortcut(0, ui.KeyEnd):
		return moveKey(n - 1)
	case rp.state.Index >= 0 && area.Shortcut(0, ui.KeyEscape):
		rp.state.Index, st.byPointer, st.dismissed = -1, false, true
	}
	return false
}

func (rp *resourcePlotSpec) handlePlotPointer(area ui.Element, st *resourcePlotLocal, positions []float32, announce bool) (float32, float32, bool) {
	px, py, over := area.PointerPosition()
	clicked := rp.handlePlotClick(area, st, positions, px)
	if over && !area.IsDisabled() && len(positions) > 0 {
		rp.handlePlotHover(area, st, positions, plotPointerEvent{px: px, py: py, clicked: clicked, announce: announce})
		return px, py, over
	}
	if st.wasOver {
		st.wasOver, st.dismissed = false, false
		if st.byPointer {
			rp.state.Index, st.byPointer = -1, false
		}
	}
	return px, py, over
}

func (rp *resourcePlotSpec) handlePlotClick(area ui.Element, st *resourcePlotLocal, positions []float32, px float32) bool {
	clicked := !area.IsDisabled() && (area.Pressed() || area.Clicked())
	if !clicked || len(positions) == 0 {
		return clicked
	}
	aw := area.Bounds().W
	rp.state.Index = pick(aw > 0, base.Nearest(positions, px/max(1, aw)), 0)
	st.byPointer, st.dismissed = false, false
	if rp.grp != nil {
		rp.grp.PointerActive, rp.grp.LastActiveAt = true, rp.now
	}
	return true
}

func (rp *resourcePlotSpec) handlePlotHover(area ui.Element, st *resourcePlotLocal, positions []float32, ev plotPointerEvent) {
	if rp.grp != nil {
		rp.grp.AnyOverInPass = true
		if rp.grp.HoverChartID != area.ID() {
			rp.grp.HoverChartID, rp.grp.HoverSince = area.ID(), rp.now
		}
	}
	ev.moved = !st.wasOver || ev.px != st.px || ev.py != st.py
	if ev.moved {
		st.dismissed = false
	}
	if rp.grp != nil && !st.dismissed && !ev.clicked {
		rp.updatePlotHoverGroup(area, st, positions, ev)
	}
	st.wasOver, st.px, st.py = true, ev.px, ev.py
}

func (rp *resourcePlotSpec) updatePlotHoverGroup(area ui.Element, st *resourcePlotLocal, positions []float32, ev plotPointerEvent) {
	rp.activatePlotHoverGroup()
	if rp.grp.PointerActive && !ev.announce {
		if aw := area.Bounds().W; aw > 0 && (!st.byPointer || ev.moved || rp.state.Index < 0) {
			rp.state.Index, st.byPointer = base.Nearest(positions, ev.px/aw), true
		}
		rp.grp.LastActiveAt = rp.now
	}
}

func (rp *resourcePlotSpec) activatePlotHoverGroup() {
	warm := rp.grp.PointerActive || (!rp.grp.LastActiveAt.IsZero() && rp.now.Sub(rp.grp.LastActiveAt) <= LabelWarmWindow)
	if warm {
		rp.grp.PointerActive, rp.grp.LastActiveAt = true, rp.now
		return
	}
	if wait := LabelOpenDelay - rp.now.Sub(rp.grp.HoverSince); wait > 0 {
		rp.c.After(wait)
	} else if !rp.coord.IsFast(rp.c, rp.now) {
		rp.grp.PointerActive, rp.grp.LastActiveAt = true, rp.now
	}
}

func (rp *resourcePlotSpec) syncPlotSelection(area ui.Element, st *resourcePlotLocal, announce bool) int {
	selected := rp.state.Index
	if selected >= 0 {
		desc := ResourceDescribePoint(rp.data, rp.seriesIdx, selected)
		area.Value(desc)
		if announce && selected != st.last {
			rp.c.Announce(desc)
		}
	}
	st.last = selected
	return selected
}

func (rp *resourcePlotSpec) drawPlotBackground(area ui.Element, selected int) {
	area.Draw(func(painter *ui.Painter, r ui.Rect) {
		for _, tick := range rp.axes.Left {
			painter.Line(r.X, base.Y(r, tick.At), r.X+r.W, base.Y(r, tick.At), 1, rp.theme.Border.Alpha(pick(tick.Value == 0, float32(.8), float32(.45))))
		}
		if selected >= 0 {
			w := max(12, r.W/float32(len(rp.xs))*.8)
			painter.Fill(ui.Rect{X: base.X(r, rp.xs[selected]) - w/2, Y: r.Y, W: w, H: r.H}, rp.theme.Text.Alpha(.025), 6)
		}
	})
}

func (rp *resourcePlotSpec) renderPlotSeries(selected int) {
	for k, j := range rp.seriesIdx {
		rp.renderSingleSeries(rp.data.Series[j], rp.allValues[k], selected)
	}
}

func (rp *resourcePlotSpec) renderSingleSeries(s chart.Series, vals []float64, selected int) {
	shade := pick(s.Color != (ui.Color{}), s.Color, rp.theme.Accent)
	ui.Box(rp.c).Key(s.ID).Absolute().Left(0).Right(0).Top(0).Bottom(0).Children(func() {
		ys := make([]float32, len(vals))
		for i, v := range vals {
			ys[i] = rp.y.At(v)
		}
		ui.Box(rp.c).Absolute().Left(0).Right(0).Top(0).Bottom(0).Draw(func(p *ui.Painter, r ui.Rect) {
			p.StrokePath(base.Line(r, rp.xs, ys, base.CurveMonotone), 2, shade)
		})
		for i, v := range vals {
			if math.IsNaN(v) || math.IsInf(v, 0) || (len(rp.xs) > 32 && i != selected) {
				continue
			}
			if i == selected {
				base.Point(rp.c, rp.xs[i], ys[i], 16, 16).Radius(8).Background(shade.Alpha(.16))
			}
			base.Point(rp.c, rp.xs[i], ys[i], 6, 6).Radius(3).Background(shade)
		}
	})
}

func (rp *resourcePlotSpec) renderPlotOverlay(area ui.Element, st *resourcePlotLocal, selected int, px, py float32, over bool) {
	if selected >= 0 {
		base.RuleX(rp.c, rp.xs[selected], 1).Background(rp.theme.TextMuted.Alpha(.3))
	}
	pointerVisible := st.byPointer && over && rp.grp != nil && rp.grp.PointerActive
	focusVisible := !st.byPointer && area.Focused()
	if selected < 0 || st.dismissed || (!pointerVisible && !focusVisible) {
		return
	}
	var anchor ui.Element
	if st.byPointer && over {
		anchor = ui.Box(rp.c).Absolute().Left(px).Top(py).Size(0, 0).PassThrough()
	} else {
		anchor = base.RuleX(rp.c, rp.xs[selected], 0).PassThrough()
	}
	ui.Overlay(rp.c, func() {
		tip := ui.Column(rp.c.Key("resource-chart-tip-"+rp.opts.ID)).Lang(ContextLocale(rp.c)).Absolute().PassThrough().Role(ui.RoleTooltip).
			AttachTo(anchor, ui.AnchorEnd, ui.AnchorStart).AttachEdgeMargin(rp.tok.Space.Rel.Tight).MarginStart(rp.tok.Space.Rel.Group).
			MinWidth(rp.theme.Space(30)).MaxWidth(rp.theme.Space(80)).Padding(rp.tok.Space.Inset.NestedY, rp.tok.Space.Inset.NestedX).Gap(rp.tok.Space.Rel.Atomic).
			Radius(rp.tok.Radius.Floating).Background(rp.tok.Color.Elevated).Border(1, rp.tok.Color.BorderDefault).TextColor(rp.tok.Color.FgPrimary).
			Shadow(0, rp.theme.Space(1), rp.theme.Space(4), 0, ui.RGBA(0, 0, 0, .14)).Transition(TooltipTransition(rp.c, rp.c.Preferences().ReduceMotion))
		tip.Children(func() {
			if rp.opts.Detail != nil {
				rp.opts.Detail(rp.c, selected)
			}
		})
		TooltipEntrance(rp.c, tip)
	})
}
