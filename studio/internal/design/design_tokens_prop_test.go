package design

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"pgregory.net/rapid"
)

func TestPropSwitchPointerHoldDragAndCancel(t *testing.T) {
	on := ui.NewSignal(false)
	const swLabel = "Prop Switch Control"
	tt := ui.NewTesterWith(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(24)).Children(func() {
			Switch(on, swLabel, SwitchOptions{HideLabel: true})
		})
	}, 260, 140, ui.TesterOptions{})
	defer tt.Close()
	tt.Frame()

	rect, ok := tt.Find(swLabel)
	if !ok {
		t.Fatal("switch element not found")
	}
	kw, _, travel := switchTrackGeom(rect)
	if travel <= 0 {
		t.Fatalf("unexpected non-positive switch travel: %v (rect=%+v)", travel, rect)
	}

	knobCenter := func(state bool) ui.Point {
		from := boolToFloat(state)
		cx := rect.X + switchInset + kw/2 + from*travel
		cy := rect.Y + rect.H/2
		return ui.Point{X: cx, Y: cy}
	}

	rapid.Check(t, func(rt *rapid.T) {
		initial := rapid.Bool().Draw(rt, "initial")
		on.Set(initial)
		tt.Frame()
		tt.Advance(500 * time.Millisecond)
		tt.Frame()

		holdMS := rapid.IntRange(0, 1500).Draw(rt, "holdMS")
		holdDur := time.Duration(holdMS) * time.Millisecond
		gesture := rapid.IntRange(0, 4).Draw(rt, "gesture")

		switch gesture {
		case 0:
			var p ui.Point
			if rapid.Bool().Draw(rt, "pressOnKnob") {
				p = knobCenter(initial)
			} else {
				fx := rapid.Float32Range(0.1, 0.9).Draw(rt, "fx")
				fy := rapid.Float32Range(0.2, 0.8).Draw(rt, "fy")
				p = ui.Point{X: rect.X + fx*rect.W, Y: rect.Y + fy*rect.H}
			}
			jitter := rapid.Float32Range(-(switchDragSlop - 0.5), switchDragSlop-0.5).Draw(rt, "jitter")
			rel := ui.Point{X: max(rect.X+1, min(rect.X+rect.W-1, p.X+jitter)), Y: p.Y}
			if max(rel.X-p.X, p.X-rel.X) >= switchDragSlop {
				rel.X = p.X
			}
			tt.PressButton(p, 0, 1)
			if holdDur > 0 {
				tt.Advance(holdDur)
			}
			if jitter != 0 {
				tt.MoveTo(rel)
			}
			tt.ReleaseButton(rel, 0)
			tt.Frame()

			want := !initial
			if on.Peek() != want || tt.Checked(swLabel) != want {
				rt.Fatalf("stationary click (initial=%v hold=%v jitter=%.2f) got on=%v checked=%v, want %v",
					initial, holdDur, jitter, on.Peek(), tt.Checked(swLabel), want)
			}

		case 1:
			start := knobCenter(initial)
			var dx float32
			if initial {
				dx = -rapid.Float32Range(switchDragSlop+1, travel+10).Draw(rt, "dragLeft")
			} else {
				dx = rapid.Float32Range(switchDragSlop+1, travel+10).Draw(rt, "dragRight")
			}
			end := ui.Point{X: start.X + dx, Y: start.Y}
			tt.PressButton(start, 0, 1)
			if holdDur > 0 {
				tt.Advance(holdDur)
			}
			tt.MoveTo(end)
			tt.ReleaseButton(end, 0)
			tt.Frame()

			pos := max(float32(0), min(float32(1), boolToFloat(initial)+dx/travel))
			want := pos >= 0.5
			if on.Peek() != want || tt.Checked(swLabel) != want {
				rt.Fatalf("drag across (initial=%v dx=%.2f travel=%.2f pos=%.3f) got on=%v checked=%v, want %v",
					initial, dx, travel, pos, on.Peek(), tt.Checked(swLabel), want)
			}

		case 2:
			start := knobCenter(initial)
			dir := float32(1)
			if initial {
				dir = -1
			}
			mid := ui.Point{X: start.X + dir*(switchDragSlop+4), Y: start.Y}
			tt.PressButton(start, 0, 1)
			if holdDur > 0 {
				tt.Advance(holdDur)
			}
			tt.MoveTo(mid)
			tt.MoveTo(start)
			tt.ReleaseButton(start, 0)
			tt.Frame()

			if on.Peek() != initial || tt.Checked(swLabel) != initial {
				rt.Fatalf("drag-and-return (initial=%v hold=%v) toggled state to %v", initial, holdDur, on.Peek())
			}

		case 3:
			start := knobCenter(initial)
			outside := ui.Point{X: start.X, Y: rect.Y + rect.H + 30}
			tt.PressButton(start, 0, 1)
			if holdDur > 0 {
				tt.Advance(holdDur)
			}
			tt.MoveTo(outside)
			tt.ReleaseButton(outside, 0)
			tt.Frame()

			if on.Peek() != initial {
				rt.Fatalf("release outside without drag (initial=%v hold=%v) changed state to %v", initial, holdDur, on.Peek())
			}
			p := knobCenter(initial)
			tt.PressButton(p, 0, 1)
			tt.Advance(180 * time.Millisecond)
			tt.ReleaseButton(p, 0)
			tt.Frame()
			if on.Peek() != !initial {
				rt.Fatalf("subsequent stationary click after outside release did not toggle from %v", initial)
			}

		default:
			start := knobCenter(initial)
			tt.PressButton(start, 0, 1)
			if holdDur > 0 {
				tt.Advance(holdDur)
			}
			if rapid.Bool().Draw(rt, "dragBeforeCancel") {
				dir := float32(1)
				if initial {
					dir = -1
				}
				tt.MoveTo(ui.Point{X: start.X + dir*travel, Y: start.Y})
			}
			tt.CancelPress()
			tt.Frame()

			if on.Peek() != initial {
				rt.Fatalf("PointerCancel (initial=%v hold=%v) changed state to %v", initial, holdDur, on.Peek())
			}
			p := knobCenter(initial)
			tt.PressButton(p, 0, 1)
			tt.Advance(200 * time.Millisecond)
			tt.ReleaseButton(p, 0)
			tt.Frame()
			if on.Peek() != !initial {
				rt.Fatalf("subsequent stationary click after PointerCancel did not toggle from %v", initial)
			}
		}
	})
}

func TestPropResourcePlotAreaExposesFocusableAXGroup(t *testing.T) {
	type plotInput struct {
		data ChartData
		opts ResourcePlotOptions
	}
	curInput := plotInput{
		data: ChartData{
			Labels: []string{"t0", "t1"},
			Series: []ChartSeries{{ID: "s0", Label: "CPU", Values: []float64{10, 20}}},
		},
		opts: ResourcePlotOptions{ID: "init", Label: "Init Chart", Description: "Init Desc"},
	}
	rev := ui.NewSignal(uint64(0))

	tt := ui.NewTester(func() {
		ui.DynamicOn(rev.Get, func(_ uint64) {
			in := curInput
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(12)).Children(func() {
				ResourceLinePlot(nil, &ChartState{Index: -1}, in.data, in.opts)
			})
		})
	}, 640, 240)
	defer tt.Close()
	tt.Frame()

	labelGen := rapid.StringMatching(`[A-Za-z][A-Za-z0-9 _-]{1,28}`)

	rapid.Check(t, func(rt *rapid.T) {
		nPoints := rapid.IntRange(2, 40).Draw(rt, "nPoints")
		nSeries := rapid.IntRange(1, 3).Draw(rt, "nSeries")
		chartLabel := labelGen.Draw(rt, "chartLabel")
		chartDesc := labelGen.Draw(rt, "chartDesc")

		labels := make([]string, nPoints)
		for i := range labels {
			labels[i] = fmt.Sprintf("%ds", i)
		}
		series := make([]ChartSeries, nSeries)
		hasFinite := false
		for s := range series {
			vals := make([]float64, nPoints)
			for i := range vals {
				if rapid.IntRange(0, 15).Draw(rt, fmt.Sprintf("gap_%d_%d", s, i)) == 0 {
					vals[i] = math.NaN()
				} else {
					vals[i] = rapid.Float64Range(0, 1000).Draw(rt, fmt.Sprintf("v_%d_%d", s, i))
					hasFinite = true
				}
			}
			series[s] = ChartSeries{
				ID:     fmt.Sprintf("series-%d", s),
				Label:  fmt.Sprintf("Series %d", s),
				Values: vals,
			}
		}
		if !hasFinite {
			series[0].Values[0] = 42.0
		}

		curInput = plotInput{
			data: ChartData{Labels: labels, Series: series},
			opts: ResourcePlotOptions{
				ID:          "prop-plot",
				Label:       chartLabel,
				Description: chartDesc,
				Height:      140,
			},
		}
		rev.Update(func(n uint64) uint64 { return n + 1 })
		tt.Frame()

		var matched *ui.AccessInfo
		for _, info := range tt.AccessAll() {
			if info.Role == ui.RoleGroup && info.Name == chartLabel {
				cp := info
				matched = &cp
				break
			}
		}
		if matched == nil {
			rt.Fatalf("no ui.RoleGroup element found with Name=%q (nPoints=%d nSeries=%d)", chartLabel, nPoints, nSeries)
		}
		if !matched.Focusable {
			rt.Fatalf("RoleGroup %q is not Focusable", chartLabel)
		}
		if matched.Description != chartDesc {
			rt.Fatalf("RoleGroup %q Description=%q, want %q", chartLabel, matched.Description, chartDesc)
		}
	})
}
