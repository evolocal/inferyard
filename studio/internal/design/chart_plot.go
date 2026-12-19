package design

import (
	"math"
	"strconv"
	"strings"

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
		stateKey := opts.ID
		if stateKey == "" {
			stateKey = opts.Label
		}
		if stateKey != "" {
			state = windowState(resourcePlotStateKey(stateKey), func() ChartState { return ChartState{Index: -1} })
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
			resetResourcePlotPersist(state)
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
