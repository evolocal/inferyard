package design

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestSwitchPointerTapHoldAndDrag(t *testing.T) {
	setup := func(t *testing.T, initial bool) (*ui.Tester, *ui.Signal[bool], ui.Rect) {
		t.Helper()
		on := ui.NewSignal(initial)
		tt := ui.NewTesterWith(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16)).Children(func() {
				Switch(on, "Map to local port", SwitchOptions{HideLabel: true})
			})
		}, 240, 120, ui.TesterOptions{})
		t.Cleanup(tt.Close)
		tt.Frame()
		rect, ok := tt.Find("Map to local port")
		if !ok {
			t.Fatal("switch element not found")
		}
		return tt, on, rect
	}

	center := func(r ui.Rect) ui.Point {
		return ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
	}

	t.Run("quick_click_toggles", func(t *testing.T) {
		tt, on, r := setup(t, false)
		p := center(r)
		tt.PressButton(p, 0, 1)
		tt.Advance(40 * time.Millisecond)
		tt.ReleaseButton(p, 0)
		tt.Frame()
		if !on.Peek() || !tt.Checked("Map to local port") {
			t.Fatalf("expected quick click to turn switch on, got on=%v checked=%v", on.Peek(), tt.Checked("Map to local port"))
		}
	})

	t.Run("held_stationary_click_toggles", func(t *testing.T) {
		tt, on, r := setup(t, false)
		p := center(r)
		// 150ms matches macOS XCTest synthesized click hold duration (>= switchTap 120ms).
		tt.PressButton(p, 0, 1)
		tt.Advance(150 * time.Millisecond)
		tt.ReleaseButton(p, 0)
		tt.Frame()
		if !on.Peek() || !tt.Checked("Map to local port") {
			t.Fatalf("expected 150ms stationary click on knob to turn switch on, got on=%v checked=%v", on.Peek(), tt.Checked("Map to local port"))
		}

		// Hold on the ON knob even longer (350ms) without dragging and release inside.
		onKnob := ui.Point{X: r.X + r.W - 8, Y: r.Y + r.H/2}
		tt.PressButton(onKnob, 0, 1)
		tt.Advance(350 * time.Millisecond)
		tt.ReleaseButton(onKnob, 0)
		tt.Frame()
		if on.Peek() || tt.Checked("Map to local port") {
			t.Fatalf("expected 350ms stationary click on ON knob to turn switch off, got on=%v checked=%v", on.Peek(), tt.Checked("Map to local port"))
		}
	})

	t.Run("drag_across_commits_once", func(t *testing.T) {
		tt, on, r := setup(t, false)
		start := ui.Point{X: r.X + 8, Y: r.Y + r.H/2}
		end := ui.Point{X: r.X + r.W - 6, Y: r.Y + r.H/2}
		tt.PressButton(start, 0, 1)
		tt.MoveTo(end)
		tt.ReleaseButton(end, 0)
		tt.Frame()
		if !on.Peek() || !tt.Checked("Map to local port") {
			t.Fatalf("expected drag across track to turn switch on once, got on=%v checked=%v", on.Peek(), tt.Checked("Map to local port"))
		}
	})

	t.Run("drag_and_return_suppresses_click", func(t *testing.T) {
		tt, on, r := setup(t, false)
		start := ui.Point{X: r.X + 8, Y: r.Y + r.H/2}
		mid := ui.Point{X: start.X + switchDragSlop + 4, Y: start.Y}
		tt.PressButton(start, 0, 1)
		tt.MoveTo(mid)
		tt.MoveTo(start)
		tt.ReleaseButton(start, 0)
		tt.Frame()
		if on.Peek() || tt.Checked("Map to local port") {
			t.Fatalf("expected drag-and-return to keep switch off, got on=%v checked=%v", on.Peek(), tt.Checked("Map to local port"))
		}
	})

	t.Run("release_outside_does_not_toggle_or_block_next_click", func(t *testing.T) {
		tt, on, r := setup(t, false)
		p := center(r)
		outside := ui.Point{X: p.X, Y: r.Y + r.H + 24}
		tt.PressButton(p, 0, 1)
		tt.Advance(150 * time.Millisecond)
		tt.MoveTo(outside)
		tt.ReleaseButton(outside, 0)
		tt.Frame()
		if on.Peek() {
			t.Fatal("expected press-and-release outside switch to stay off")
		}

		tt.PressButton(p, 0, 1)
		tt.Advance(150 * time.Millisecond)
		tt.ReleaseButton(p, 0)
		tt.Frame()
		if !on.Peek() {
			t.Fatal("expected subsequent stationary click after outside release to toggle switch on")
		}
	})
}
