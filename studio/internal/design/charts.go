package design

import (
	"math"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	base "github.com/egoist/mygo/ui/chart"
)

type (
	ChartSeries struct {
		ID, Label string
		Values    []float64
		Color     s.Color
	}
	ChartData struct {
		Labels []string
		Series []ChartSeries
	}
	ChartState struct {
		Index  int
		Hidden map[string]bool
	}
	ResourceHoverGroupState struct {
		HoverChartID                 uint64
		HoverSince, LastActiveAt     time.Time
		PointerActive, AnyOverInPass bool
	}
	ResourcePlotOptions struct {
		ID, Label, Description string
		Height                 float32
		Detail                 func(int)
	}
	resourcePlotStateKey   string
	resourcePlotPersistKey struct{ state *ChartState }
	resourcePlotPersist    struct {
		over, byPointer, dismissed, active, tooltipShown bool
		px, py                                           float32
	}
	resourcePlotInter struct {
		index                              int
		px, py                             float32
		over, byPointer, dismissed, active bool
	}
	resourcePlotTipKey struct {
		show, byPointer bool
		selected        int
	}
)

func resourceDescribePoint(data ChartData, seriesIdx []int, idx int) string {
	if idx < 0 || idx >= len(data.Labels) {
		return ""
	}
	parts := []string{data.Labels[idx]}
	for _, j := range seriesIdx {
		ser := data.Series[j]
		if idx < len(ser.Values) && !math.IsNaN(ser.Values[idx]) && !math.IsInf(ser.Values[idx], 0) {
			parts = append(parts, ser.Label+": "+strconv.FormatFloat(ser.Values[idx], 'g', 5, 64))
		}
	}
	return strings.Join(parts, "; ")
}

func ResourceLinePlot(grp *ResourceHoverGroupState, state *ChartState, data ChartData, opts ResourcePlotOptions) ui.Element {
	c := ui.Current()
	e := ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(TokensOf().Space.Rel.Group))
	if state == nil {
		if k := pick(opts.ID != "", opts.ID, opts.Label); k != "" {
			state = windowState(resourcePlotStateKey(k), func() ChartState { return ChartState{Index: -1} })
		}
		if state == nil {
			state = &ChartState{Index: -1}
		}
	}
	persist := windowState(resourcePlotPersistKey{state}, func() resourcePlotPersist { return resourcePlotPersist{} })
	if persist == nil {
		persist = &resourcePlotPersist{}
	}
	plotH := pick(opts.Height > 0, opts.Height, float32(140))
	return e.Children(func() {
		var seriesIdx []int
		var allValues [][]float64
		lo, hi, valid := 0.0, 0.0, false
		for j, ser := range data.Series {
			if state.Hidden[ser.ID] {
				continue
			}
			vals := make([]float64, len(data.Labels))
			for i := range vals {
				if i >= len(ser.Values) || math.IsNaN(ser.Values[i]) || math.IsInf(ser.Values[i], 0) {
					vals[i] = math.NaN()
				} else {
					vals[i], valid, lo, hi = ser.Values[i], true, min(lo, ser.Values[i]), max(hi, ser.Values[i])
				}
			}
			seriesIdx, allValues = append(seriesIdx, j), append(allValues, vals)
		}
		if lo == hi {
			hi = lo + 1
		}
		y := base.NewLinear(lo, hi).Nice(4)
		if math.IsNaN(y.Lo) || math.IsInf(y.Lo, 0) || math.IsNaN(y.Hi) || math.IsInf(y.Hi, 0) || math.IsInf(y.Hi-y.Lo, 0) {
			valid = false
		}
		if state.Index < -1 || state.Index >= len(data.Labels) || !valid {
			state.Index = -1
		}
		if !valid {
			*persist = resourcePlotPersist{}
			ui.Column().Style(s.Width(s.Fill), s.Height(plotH), s.Align(s.Center), s.Justify(s.Center)).Children(func() { Text("—").Style(s.TextColor(s.Palette.TextMuted)) })
			return
		}
		th, tok, coord := ui.Untrack(c.Theme), TokensOf(), SyncHoverCoordinator()
		x := base.NewBand(data.Labels...).Padding(.3, .3)
		xs := make([]float32, len(data.Labels))
		for i := range xs {
			xs[i] = x.At(i)
		}
		holder := ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Height(plotH), s.Padding(tok.Space.Inset.NestedY, tok.Space.Inset.NestedY, 0, 0))
		width := holder.LayoutBounds().W
		if width <= 0 {
			cw := EstimatedContentWidth()
			width = max(float32(200), pick(GridColumnsForWidth(cw, 300, tok.Space.Rel.Group, 2) <= 1, cw, (cw-tok.Space.Rel.Group)/2)-tok.Space.Inset.NestedX*2-2)
		}
		axisSize, yTicks := tok.Type.ShellLabel, y.Ticks(4)
		leftAxisW, tickW := measureTextWidth("99999.9", axisSize, 400, true), th.Space(11)
		for _, tk := range yTicks {
			leftAxisW = max(leftAxisW, measureTextWidth(tk.Label, axisSize, 400, true))
		}
		for _, lbl := range data.Labels {
			if ly := c.ShapeText(lbl, s.Of(s.FontSize(axisSize), s.FontFeatures("tnum")), 0); ly != nil {
				tickW = max(tickW, min(th.Space(24), ly.Width+th.Space(3)))
			}
		}
		step := max(1, int(math.Ceil(float64(len(xs))/float64(max(1, int((width-leftAxisW-16)/tickW))))))
		var xTicks []base.Tick
		for i := 0; i < len(xs); i += step {
			xTicks = append(xTicks, base.Tick{At: xs[i], Label: data.Labels[i]})
		}
		axes := base.Axes{Left: yTicks, Bottom: xTicks, Gap: tok.Space.Rel.Tight, Label: func(side base.Side, tk base.Tick) {
			if side == base.Left {
				ui.Row().Style(s.Width(leftAxisW), s.Justify(s.End)).Children(func() {
					Text(tk.Label).Style(s.NoWrap(true), s.FontSize(axisSize), s.FontFeatures("tnum"), s.TextColor(th.TextMuted))
				})
			} else if side == base.Bottom {
				lbl := Text(tk.Label).Style(s.SingleLine(true), s.MaxWidth(max(28, tickW-8)), s.Ellipsis("…"), s.FontSize(axisSize), s.FontFeatures("tnum"), s.TextColor(th.TextMuted))
				TooltipIfTruncated(lbl, tk.Label, tk.Label, axisSize, false)
			} else {
				Text(tk.Label).Style(s.NoWrap(true), s.FontSize(axisSize), s.FontFeatures("tnum"), s.TextColor(th.TextMuted))
			}
		}}
		holder.Children(func() {
			base.Plot(axes, func(area ui.Element) {
				area.Role(ui.RoleGroup).Label(opts.Label).Description(opts.Description).Focusable()
				if state.Index < 0 {
					persist.tooltipShown = false
				}
				active := persist.active || (grp != nil && grp.PointerActive)
				if persist.over && active && grp != nil {
					grp.HoverChartID = area.ID()
				}
				inter := ui.NewSignal(resourcePlotInter{state.Index, persist.px, persist.py, persist.over, persist.byPointer, persist.dismissed, active})
				setInter := func(cur resourcePlotInter) {
					persist.over, persist.byPointer, persist.dismissed, persist.active, persist.px, persist.py = cur.over, cur.byPointer, cur.dismissed, cur.active, cur.px, cur.py
					inter.Set(cur)
				}
				var cancelOpen func()
				clearOpen := func() {
					if cancelOpen != nil {
						cancelOpen()
						cancelOpen = nil
					}
				}
				ui.OnCleanup(clearOpen)
				nearest := func(px float32) int {
					aw, raw := area.Bounds().W, area.LayoutBounds().W
					if aw <= 0 {
						return 0
					}
					pos := xs
					if raw > 0 && aw != raw {
						pos = make([]float32, len(xs))
						for i, xv := range xs {
							pos[i] = xv * raw / aw
						}
					}
					return base.Nearest(pos, px/aw)
				}
				selectAt := func(cur *resourcePlotInter, px float32, now time.Time) {
					if area.Bounds().W > 0 {
						cur.index, cur.byPointer = nearest(px), true
						state.Index = cur.index
					}
					cur.active = true
					if grp != nil {
						grp.PointerActive, grp.LastActiveAt = true, now
					}
				}
				area.OnKey(func(ev ui.KeyEvent) bool {
					n := len(xs)
					if ev.Mods != 0 || n == 0 {
						return false
					}
					cur := inter.Peek()
					move := func(i int) bool {
						next, prev := max(0, min(n-1, i)), cur.index
						state.Index, cur.index, cur.byPointer, cur.dismissed = next, next, false, false
						setInter(cur)
						area.Repaint()
						if next != prev {
							if d := resourceDescribePoint(data, seriesIdx, next); d != "" {
								c.Announce(d)
							}
						}
						return true
					}
					switch ev.Key {
					case ui.KeyRight:
						return move(pick(cur.index < 0, 0, cur.index+1))
					case ui.KeyLeft:
						return move(pick(cur.index < 0, n-1, cur.index-1))
					case ui.KeyHome:
						return move(0)
					case ui.KeyEnd:
						return move(n - 1)
					case ui.KeyEscape:
						if cur.index < 0 {
							return false
						}
						state.Index, cur.index, cur.byPointer, cur.dismissed = -1, -1, false, true
						setInter(cur)
						area.Repaint()
						return true
					}
					return false
				})
				area.OnPointer(func(ev ui.PointerEvent) {
					if ev.Kind != ui.PointerPress || len(xs) == 0 {
						return
					}
					idx, now := nearest(ev.X), FrameNow()
					state.Index = idx
					if grp != nil {
						grp.PointerActive, grp.LastActiveAt = true, now
					}
					clearOpen()
					setInter(resourcePlotInter{index: idx, px: ev.X, py: ev.Y, over: true, active: true})
					area.Repaint()
				})
				area.OnPointerMove(func(px, py float32) {
					if len(xs) == 0 {
						return
					}
					now, cur := FrameNow(), inter.Peek()
					if !cur.over || px != cur.px || py != cur.py {
						cur.dismissed = false
					}
					cur.over, cur.px, cur.py = true, px, py
					if grp == nil {
						if !cur.dismissed {
							selectAt(&cur, px, now)
						}
						setInter(cur)
						area.Repaint()
						return
					}
					grp.AnyOverInPass = true
					if grp.HoverChartID != area.ID() {
						grp.HoverChartID, grp.HoverSince = area.ID(), now
					}
					if cur.dismissed {
						setInter(cur)
						return
					}
					if grp.PointerActive || (!grp.LastActiveAt.IsZero() && now.Sub(grp.LastActiveAt) <= LabelWarmWindow) {
						clearOpen()
						selectAt(&cur, px, now)
						setInter(cur)
						area.Repaint()
						return
					}
					if wait := LabelOpenDelay - now.Sub(grp.HoverSince); wait > 0 {
						if cancelOpen == nil {
							cancelOpen = c.After(wait, func() {
								cancelOpen = nil
								latest, tNow := inter.Peek(), FrameNow()
								if latest.over && !latest.dismissed && !coord.IsFast(tNow) {
									selectAt(&latest, latest.px, tNow)
									setInter(latest)
									area.Repaint()
								}
							})
						}
					} else if !coord.IsFast(now) {
						clearOpen()
						selectAt(&cur, px, now)
						area.Repaint()
					}
					setInter(cur)
				})
				area.OnHover(func(in bool) {
					if in {
						return
					}
					clearOpen()
					cur := inter.Peek()
					if !cur.over {
						return
					}
					cur.over, cur.dismissed, cur.active = false, false, false
					if cur.byPointer {
						cur.index, cur.byPointer, state.Index = -1, false, -1
					}
					if grp != nil && grp.HoverChartID == area.ID() {
						grp.HoverChartID, grp.PointerActive = 0, false
					}
					setInter(cur)
					area.Repaint()
				})
				area.Value(func() string { return resourceDescribePoint(data, seriesIdx, inter.Get().index) })
				area.Draw(func(p *ui.Painter, r ui.Rect) {
					for _, tk := range axes.Left {
						p.Line(r.X, base.Y(r, tk.At), r.X+r.W, base.Y(r, tk.At), 1, th.Border.Alpha(pick(tk.Value == 0, float32(.8), float32(.45))))
					}
					if sel := inter.Peek().index; sel >= 0 && sel < len(xs) {
						w := max(12, r.W/float32(len(xs))*.8)
						p.Fill(ui.Rect{X: base.X(r, xs[sel]) - w/2, Y: r.Y, W: w, H: r.H}, th.Text.Alpha(.025), 6)
					}
				})
				for k, j := range seriesIdx {
					ser, vals := data.Series[j], allValues[k]
					shade := pick(ser.Color.IsSet(), ser.Color, th.Accent)
					ui.Box().Key(ser.ID).Style(fullOverlayRect()).Children(func() {
						ys := make([]float32, len(vals))
						for i, v := range vals {
							ys[i] = y.At(v)
						}
						ui.Box().Style(fullOverlayRect()).Draw(func(p *ui.Painter, r ui.Rect) { p.StrokePath(base.Line(r, xs, ys, base.CurveMonotone), 2, shade) })
						if len(xs) <= 32 {
							for i, v := range vals {
								if !math.IsNaN(v) && !math.IsInf(v, 0) {
									base.Point(xs[i], ys[i], 6, 6).Style(s.Radius(3), s.Background(shade))
								}
							}
						}
						ui.DynamicOn(func() int { return inter.Get().index }, func(sel int) {
							if sel >= 0 && sel < len(vals) && !math.IsNaN(vals[sel]) && !math.IsInf(vals[sel], 0) {
								base.Point(xs[sel], ys[sel], 16, 16).Style(s.Radius(8), s.Background(shade.Alpha(.16)))
								if len(xs) > 32 {
									base.Point(xs[sel], ys[sel], 6, 6).Style(s.Radius(3), s.Background(shade))
								}
							}
						})
					})
				}
				ui.DynamicOn(func() int { return inter.Get().index }, func(sel int) {
					if sel >= 0 && sel < len(xs) {
						base.RuleX(xs[sel], 1).Style(s.Background(th.TextMuted.Alpha(.3)))
					}
				})
				ui.DynamicOn(func() resourcePlotTipKey {
					st := inter.Get()
					if st.index < 0 || st.index >= len(xs) || st.dismissed || (!(st.byPointer && st.over && (grp == nil || st.active)) && !(!st.byPointer && area.Focused())) {
						return resourcePlotTipKey{}
					}
					return resourcePlotTipKey{true, st.byPointer, st.index}
				}, func(tk resourcePlotTipKey) {
					if !tk.show {
						persist.tooltipShown = false
						return
					}
					wasShown := persist.tooltipShown
					persist.tooltipShown = true
					anchor := base.RuleX(xs[tk.selected], 0).PassThrough(true)
					if tk.byPointer {
						anchor = ui.Box().Style(s.Position(s.Absolute), s.Left(func() float32 { return inter.Get().px }), s.Top(func() float32 { return inter.Get().py }), s.Width(0), s.Height(0)).PassThrough(true)
					}
					ui.AttachTo(anchor, ui.Placement{Side: ui.SideRight, Align: s.Center, Offset: tok.Space.Rel.Group, EdgeMargin: tok.Space.Rel.Tight}, func(panel ui.Element) {
						panel.Key("resource-chart-tip-"+opts.ID).Lang(ContextLocale()).PassThrough(true).Role(ui.RoleTooltip).Style(
							s.Direction(s.Vertical), s.MinWidth(th.Space(30)), s.MaxWidth(th.Space(80)),
							s.Padding(tok.Space.Inset.NestedY, tok.Space.Inset.NestedX), s.Gap(tok.Space.Rel.Atomic),
							s.Radius(tok.Radius.Floating), s.Background(tok.Color.Elevated), s.BorderWidth(1), s.BorderColor(tok.Color.BorderDefault),
							s.TextColor(tok.Color.FgPrimary), s.Shadow(s.BoxShadow{Y: th.Space(1), Blur: th.Space(4), Color: s.RGBA(0, 0, 0, .14)}),
							TooltipTransition(ui.Untrack(func() bool { return c.Preferences().ReduceMotion })),
						)
						if opts.Detail != nil {
							opts.Detail(tk.selected)
						}
						if !wasShown {
							TooltipEntrance(panel)
						}
					})
				})
			}).Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0))
		})
	})
}
