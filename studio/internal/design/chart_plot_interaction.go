package design

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	base "github.com/egoist/mygo/ui/chart"
)

type resourcePlotPersistKey struct {
	state *ChartState
}

type resourcePlotPersistState struct {
	over         bool
	byPointer    bool
	dismissed    bool
	active       bool
	px, py       float32
	tooltipShown bool
}

func resourcePlotPersistFor(state *ChartState) *resourcePlotPersistState {
	if state != nil {
		if st := windowState(resourcePlotPersistKey{state: state}, func() resourcePlotPersistState {
			return resourcePlotPersistState{}
		}); st != nil {
			return st
		}
	}
	return &resourcePlotPersistState{}
}

func resetResourcePlotPersist(state *ChartState) {
	if state == nil {
		return
	}
	st := resourcePlotPersistFor(state)
	*st = resourcePlotPersistState{}
}

func (rp *resourcePlotSpec) renderPlotArea(area ui.Element) {
	c := ui.Current()
	area.Role(ui.RoleGroup).Label(rp.opts.Label).Description(rp.opts.Description).Focusable()
	persist := resourcePlotPersistFor(rp.state)
	if rp.state.Index < 0 {
		persist.tooltipShown = false
	}
	active := persist.active || (rp.grp != nil && rp.grp.PointerActive)
	if persist.over && active && rp.grp != nil {
		rp.grp.HoverChartID = area.ID()
	}
	inter := ui.NewSignal(resourcePlotInteraction{
		index:     rp.state.Index,
		px:        persist.px,
		py:        persist.py,
		over:      persist.over,
		byPointer: persist.byPointer,
		dismissed: persist.dismissed,
		active:    active,
	})
	setInter := func(cur resourcePlotInteraction) {
		persist.over = cur.over
		persist.byPointer = cur.byPointer
		persist.dismissed = cur.dismissed
		persist.active = cur.active
		persist.px = cur.px
		persist.py = cur.py
		inter.Set(cur)
	}
	var cancelOpen func()
	cancelOpenTimer := func() {
		if cancelOpen != nil {
			cancelOpen()
			cancelOpen = nil
		}
	}
	ui.OnCleanup(cancelOpenTimer)

	rp.bindPlotInput(c, area, inter, setInter, &cancelOpen, cancelOpenTimer)
	area.Value(func() string {
		if idx := inter.Get().index; idx >= 0 {
			return ResourceDescribePoint(rp.data, rp.seriesIdx, idx)
		}
		return ""
	})
	rp.drawPlotBackground(area, inter)
	rp.renderPlotSeries(inter)
	rp.renderPlotOverlay(c, area, inter, persist)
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
	setInter func(resourcePlotInteraction),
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
			setInter(cur)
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
			setInter(cur)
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
		setInter(cur)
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
			setInter(cur)
			area.Repaint()
			return
		}
		rp.grp.AnyOverInPass = true
		if rp.grp.HoverChartID != area.ID() {
			rp.grp.HoverChartID, rp.grp.HoverSince = area.ID(), now
		}
		if cur.dismissed {
			setInter(cur)
			return
		}
		warm := rp.grp.PointerActive || (!rp.grp.LastActiveAt.IsZero() && now.Sub(rp.grp.LastActiveAt) <= LabelWarmWindow)
		if warm {
			cancelOpenTimer()
			selectAtPointer(&cur, px, now)
			setInter(cur)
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
					setInter(latest)
					area.Repaint()
				})
			}
		} else if !rp.coord.IsFast(now) {
			cancelOpenTimer()
			selectAtPointer(&cur, px, now)
			area.Repaint()
		}
		setInter(cur)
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
		setInter(cur)
		area.Repaint()
	})
}

func (rp *resourcePlotSpec) renderPlotOverlay(c *ui.Context, area ui.Element, inter *ui.Signal[resourcePlotInteraction], persist *resourcePlotPersistState) {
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
			persist.tooltipShown = false
			return
		}
		wasShown := persist.tooltipShown
		persist.tooltipShown = true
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
			if !wasShown {
				TooltipEntrance(panel)
			}
		})
	})
}
