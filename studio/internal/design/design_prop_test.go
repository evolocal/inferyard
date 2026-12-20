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

// TestPropSwitchPointerHoldDragAndCancel covers INF-SUI1-72478e43-06:
// Stationary Switch clicks toggle exactly once regardless of hold duration (including >= 120ms),
// drags >= switchDragSlop commit once to (pos >= 0.5) without double-toggling, and outside releases
// or PointerCancel leave state unchanged and never suppress the next stationary click.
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

		// Track change count on signal during this gesture.
		holdMS := rapid.IntRange(0, 1500).Draw(rt, "holdMS")
		holdDur := time.Duration(holdMS) * time.Millisecond
		gesture := rapid.IntRange(0, 4).Draw(rt, "gesture")

		switch gesture {
		case 0:
			// Stationary click inside bounds (knob or track) with optional sub-slop jitter (< switchDragSlop).
			var p ui.Point
			if rapid.Bool().Draw(rt, "pressOnKnob") {
				p = knobCenter(initial)
			} else {
				// Arbitrary interior point inside the switch track.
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
			// Full drag across track starting on knob -> commits once to (pos >= 0.5) without double-toggling.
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
			// Drag past slop then return to origin and release inside -> commits to origin (no click toggle).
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
			// Press inside, move vertically outside bounds (without horizontal drag >= slop), release outside -> no toggle, next click works.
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
			// Subsequent held stationary click must still toggle cleanly.
			p := knobCenter(initial)
			tt.PressButton(p, 0, 1)
			tt.Advance(180 * time.Millisecond)
			tt.ReleaseButton(p, 0)
			tt.Frame()
			if on.Peek() != !initial {
				rt.Fatalf("subsequent stationary click after outside release did not toggle from %v", initial)
			}

		default:
			// PointerCancel (with optional hold and drag) -> state unchanged, next held stationary click toggles.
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

// TestPropHostedDrawerHeaderAXStability covers INF-SUI1-7e3b76ad-10:
// Outer reactive body rebuilds with an unchanged HeaderKey and equal theme values (even distinct *ui.Theme pointers)
// never re-invoke DrawerFrameOptions.Header or run its ui.OnCleanup, while changing HeaderKey or theme values remounts once.
func TestPropHostedDrawerHeaderAXStability(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		outerRev := ui.NewSignal(uint64(0))
		open := ui.NewSignal(false)
		headerKey := "hdr-v1"
		darkTheme := false
		themeCopy := *ui.LightTheme()
		themeSig := ui.NewSignal(&themeCopy)

		headerMounts := 0
		headerCleanups := 0

		tt := ui.NewTester(func() {
			OverlayHost()
			ui.Themed(themeSig.Get).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.DynamicOn(outerRev.Get, func(rev uint64) {
					ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
						DrawerFrame(open, DrawerFrameOptions{
							Key:       "prop-drawer",
							Label:     "Hosted Prop Drawer",
							Width:     420,
							HeaderKey: headerKey,
							Header: func(requestClose func()) {
								headerMounts++
								ui.OnCleanup(func() { headerCleanups++ })
								Button("Drawer Header Action", ButtonSecondary).OnClick(requestClose)
							},
						}, func(_ ui.Element) {
							ui.Text(fmt.Sprintf("body-rev-%d", rev))
						})
					})
				})
			})
		}, 900, 600)
		defer tt.Close()

		tt.Frame()
		open.Set(true)
		tt.Frame()
		if headerMounts != 1 || headerCleanups != 0 {
			rt.Fatalf("initial open: mounts=%d cleanups=%d, want 1, 0", headerMounts, headerCleanups)
		}
		if _, ok := tt.AccessByRole(ui.RoleButton, "Drawer Header Action"); !ok {
			rt.Fatal("expected Drawer Header Action in AX tree after initial open")
		}

		steps := rapid.IntRange(1, 16).Draw(rt, "steps")
		keyCounter := 1
		for step := 0; step < steps; step++ {
			action := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("act_%d", step))
			prevMounts := headerMounts
			prevCleanups := headerCleanups

			switch action {
			case 0:
				// Outer reactive body rebuild with identical HeaderKey and identical theme pointer.
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				if headerMounts != prevMounts || headerCleanups != prevCleanups {
					rt.Fatalf("body rebuild tore down header: mounts %d->%d cleanups %d->%d",
						prevMounts, headerMounts, prevCleanups, headerCleanups)
				}
			case 1:
				// Outer rebuild with a brand-new *ui.Theme pointer holding EQUAL values.
				cloned := *themeSig.Peek()
				themeSig.Set(&cloned)
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				if headerMounts != prevMounts || headerCleanups != prevCleanups {
					rt.Fatalf("equal-value distinct *ui.Theme pointer tore down header: mounts %d->%d cleanups %d->%d",
						prevMounts, headerMounts, prevCleanups, headerCleanups)
				}
			case 2:
				// Mutate HeaderKey -> must remount header exactly once.
				keyCounter++
				headerKey = fmt.Sprintf("hdr-v%d", keyCounter)
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				if headerMounts != prevMounts+1 || headerCleanups != prevCleanups+1 {
					rt.Fatalf("HeaderKey change did not remount header once: mounts %d->%d cleanups %d->%d",
						prevMounts, headerMounts, prevCleanups, headerCleanups)
				}
			default:
				// Mutate actual theme values (light <-> dark) -> must remount header exactly once.
				darkTheme = !darkTheme
				var nextTheme ui.Theme
				if darkTheme {
					nextTheme = *ui.DarkTheme()
				} else {
					nextTheme = *ui.LightTheme()
				}
				themeSig.Set(&nextTheme)
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				if headerMounts != prevMounts+1 || headerCleanups != prevCleanups+1 {
					rt.Fatalf("theme value change did not remount header once: mounts %d->%d cleanups %d->%d",
						prevMounts, headerMounts, prevCleanups, headerCleanups)
				}
			}

			if _, ok := tt.AccessByRole(ui.RoleButton, "Drawer Header Action"); !ok {
				rt.Fatalf("step %d: Drawer Header Action missing from AX tree while drawer is open", step)
			}
		}

		open.Set(false)
		tt.Frame()
		tt.Advance(time.Second)
		tt.Frame()
		if headerCleanups != headerMounts {
			rt.Fatalf("after close: mounts=%d cleanups=%d (unbalanced cleanup)", headerMounts, headerCleanups)
		}
		if w := tt.OwnedWrites(); len(w) > 0 {
			rt.Fatalf("unexpected OwnedWrites: %v", w)
		}
	})
}

// TestPropOverlayHostSlotRefcountAndCloseStability covers INF-SUI1-b9e4c62b-15:
// Closing dialogs/drawers never re-opens on outer reactive rebuilds, open overlays preserve
// their single persistent slot without duplicating host.slots, and unmounting all callers cleans up host.byKey/host.slots.
func TestPropOverlayHostSlotRefcountAndCloseStability(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nOverlays := rapid.IntRange(1, 4).Draw(rt, "nOverlays")
		outerRev := ui.NewSignal(uint64(0))

		type overlayEntry struct {
			key      string
			isDrawer bool
			openSig  *ui.Signal[bool]
			mountedA *ui.Signal[bool]
			mountedB *ui.Signal[bool] // optional second caller sharing key to verify ref-counting
			draft    *ui.Signal[string]
		}
		entries := make([]overlayEntry, nOverlays)
		for i := range entries {
			entries[i] = overlayEntry{
				key:      fmt.Sprintf("ov-%d", i),
				isDrawer: rapid.Bool().Draw(rt, fmt.Sprintf("isDrawer_%d", i)),
				openSig:  ui.NewSignal(false),
				mountedA: ui.NewSignal(true),
				mountedB: ui.NewSignal(false),
				draft:    ui.NewSignal(""),
			}
		}

		var host *overlayHost
		renderEntry := func(e overlayEntry, rev uint64) {
			if e.isDrawer {
				DrawerFrame(e.openSig, DrawerFrameOptions{Key: e.key, Label: "Drawer " + e.key, Width: 360}, func(_ ui.Element) {
					ui.Text(fmt.Sprintf("%s-rev-%d", e.key, rev))
				})
				return
			}
			DialogFrame(e.openSig, DialogFrameOptions{Key: e.key, Label: "Dialog " + e.key, Width: 360}, func(_ ui.Element) {
				ui.Text(fmt.Sprintf("%s-rev-%d", e.key, rev))
			})
		}

		tt := ui.NewTester(func() {
			OverlayHost()
			host = overlayHostFor()
			ui.DynamicOn(outerRev.Get, func(rev uint64) {
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					for _, e := range entries {
						e := e
						ui.Show(e.mountedA, func() { renderEntry(e, rev) })
						ui.Show(e.mountedB, func() { renderEntry(e, rev) })
					}
				})
			})
		}, 900, 600)
		defer tt.Close()

		tt.Frame()
		if host == nil || !host.active {
			rt.Fatal("overlay host did not activate")
		}

		// Track stable slot identity while continuously open across rebuilds.
		lastSlot := make(map[string]*overlaySlot, nOverlays)

		checkInvariants := func(stage string) {
			slots := host.slots.Peek()
			if len(slots) != len(host.byKey) {
				rt.Fatalf("%s: len(host.slots)=%d != len(host.byKey)=%d", stage, len(slots), len(host.byKey))
			}
			// Check no duplicate slots in host.slots.
			seen := make(map[*overlaySlot]bool, len(slots))
			for _, s := range slots {
				if seen[s] {
					rt.Fatalf("%s: duplicate slot %+v in host.slots", stage, s.key)
				}
				seen[s] = true
			}
			for _, e := range entries {
				kind := overlayDialog
				if e.isDrawer {
					kind = overlayDrawer
				}
				sk := overlaySlotKey{kind: kind, key: e.key}
				wantRefs := 0
				if e.openSig.Peek() {
					if e.mountedA.Peek() {
						wantRefs++
					}
					if e.mountedB.Peek() {
						wantRefs++
					}
				}
				slot, exists := host.byKey[sk]
				if wantRefs == 0 {
					if exists {
						rt.Fatalf("%s: closed/unmounted overlay %q still present in host.byKey (refs=%d)", stage, e.key, slot.refs)
					}
					delete(lastSlot, e.key)
				} else {
					if !exists {
						rt.Fatalf("%s: open overlay %q missing from host.byKey (wantRefs=%d)", stage, e.key, wantRefs)
					}
					if slot.refs != wantRefs {
						rt.Fatalf("%s: overlay %q refs=%d, want %d", stage, e.key, slot.refs, wantRefs)
					}
					if prev, hadPrev := lastSlot[e.key]; hadPrev && prev != slot {
						rt.Fatalf("%s: overlay %q slot pointer replaced across rebuild/update", stage, e.key)
					}
					lastSlot[e.key] = slot
				}
			}
		}

		checkInvariants("init")
		steps := rapid.IntRange(4, 24).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			idx := rapid.IntRange(0, nOverlays-1).Draw(rt, fmt.Sprintf("idx_%d", step))
			op := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("op_%d", step))
			e := entries[idx]

			switch op {
			case 0:
				// Open overlay.
				e.openSig.Set(true)
				tt.Frame()
			case 1:
				// Close overlay and verify outer rebuilds never re-open it.
				e.openSig.Set(false)
				tt.Frame()
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				if e.openSig.Peek() {
					rt.Fatalf("step %d: closed overlay %q re-opened after outer rebuild", step, e.key)
				}
			case 2:
				// Trigger outer reactive rebuild.
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
			case 3:
				// Press Escape to dismiss topmost modal (if any).
				tt.Key(0, ui.KeyEscape)
				tt.Frame()
				// Outer rebuild after Escape must not re-open anything closed by Escape.
				closedBefore := make([]bool, nOverlays)
				for i := range entries {
					closedBefore[i] = !entries[i].openSig.Peek()
				}
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				for i := range entries {
					if closedBefore[i] && entries[i].openSig.Peek() {
						rt.Fatalf("step %d: Escape-dismissed overlay %q re-opened after outer rebuild", step, entries[i].key)
					}
				}
			case 4:
				// Toggle primary caller branch mount.
				e.mountedA.Set(!e.mountedA.Peek())
				tt.Frame()
			default:
				// Toggle secondary caller branch mount (exercises refcount 1 <-> 2).
				e.mountedB.Set(!e.mountedB.Peek())
				tt.Frame()
			}
			checkInvariants(fmt.Sprintf("step_%d_op_%d", step, op))
		}

		// Unmount all callers -> zero leaked slots in host.byKey and host.slots.
		for _, e := range entries {
			e.mountedA.Set(false)
			e.mountedB.Set(false)
		}
		tt.Frame()
		if len(host.byKey) != 0 || len(host.slots.Peek()) != 0 {
			rt.Fatalf("unmounting all callers leaked overlay slots: byKey=%d slots=%d", len(host.byKey), len(host.slots.Peek()))
		}
		if w := tt.OwnedWrites(); len(w) > 0 {
			rt.Fatalf("unexpected OwnedWrites: %v", w)
		}
	})
}

// TestPropResourcePlotAreaExposesFocusableAXGroup covers INF-SUI1-147fb4e4-88:
// For any non-empty chart label/description and valid finite time-series data,
// ResourceLinePlot exposes a focusable ui.RoleGroup element in tt.AccessAll() with matching Name and Description.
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
