package pages

import (
	"fmt"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func TestPageTableReservesVerticalAndHorizontalScrollbarGutters(t *testing.T) {
	var state pageTableState
	selectableTable(&state, func(i int) any { return i }, func(i int) string { return fmt.Sprintf("row-%d", i) })
	cols := []ui.TableColumn{
		{ID: "c1", Title: "Col 1", MinWidth: 160},
		{ID: "c2", Title: "Col 2", MinWidth: 160},
		{ID: "c3", Title: "Col 3", MinWidth: 160},
		{ID: "c4", Title: "Col 4", MinWidth: 160},
	}
	var lastCellEl, viewportEl ui.Element

	tt := renderThemed(func() {
		ui.Box().Style(s.Width(360), s.Padding(8)).Children(func() {
			vp := pageTable(&state, "scroll-table", cols, 12, func(row, col int) {
				txt := ui.Textf("R%d-C%d", row, col)
				if row == 11 && col == 3 {
					txt.Ref(&lastCellEl)
				}
			})
			vp.Style(s.Height(180)).Ref(&viewportEl)
		})
	}, 420, 260)
	tt.Frame()
	tt.Advance(5 * time.Millisecond)
	tt.Frame()
	tt.Advance(5 * time.Millisecond)
	tt.Frame()

	sc := state.scrollState()
	if sc.MaxY() <= 0.5 || sc.MaxX() <= 0.5 {
		t.Fatalf("expected table to overflow on both axes, got MaxX=%.1f MaxY=%.1f", sc.MaxX(), sc.MaxY())
	}
	// Scroll to the very bottom-right to inspect clearance against both scrollbars.
	sc.ScrollTo(sc.MaxX(), sc.MaxY(), ui.Animation{})
	tt.Frame()
	tt.Frame()

	lastCellR := lastCellEl.Bounds()
	viewportR := viewportEl.Bounds()
	rightGap := (viewportR.X + viewportR.W) - (lastCellR.X + lastCellR.W)
	bottomGap := (viewportR.Y + viewportR.H) - (lastCellR.Y + lastCellR.H)
	if rightGap < design.ScrollbarTrackWidth {
		t.Fatalf("rightmost table cell right gap=%.1f overlaps vertical scrollbar track (%.1f)", rightGap, design.ScrollbarTrackWidth)
	}
	if bottomGap < design.ScrollbarTrackWidth {
		t.Fatalf("bottom table row gap=%.1f overlaps horizontal scrollbar track (%.1f)", bottomGap, design.ScrollbarTrackWidth)
	}
}

func TestPageTableKeyboardEndAndGutterClicks(t *testing.T) {
	var state pageTableState
	selectableTable(&state, func(i int) any { return fmt.Sprintf("row-%d", i) }, func(i int) string { return fmt.Sprintf("row-%d", i) })
	cols := []ui.TableColumn{
		{ID: "c1", Title: "Model", MinWidth: 220},
		{ID: "c2", Title: "Engine", MinWidth: 180},
		{ID: "c3", Title: "Speed", MinWidth: 180},
		{ID: "c4", Title: "Status", MinWidth: 180},
	}
	var lastRowEl, viewportEl ui.Element
	clickedAny := false

	tt := renderThemed(func() {
		ui.Box().Style(s.Width(420), s.Padding(8)).Children(func() {
			vp := pageTable(&state, "kbd-table", cols, 20, func(row, col int) {
				el := ui.Textf("Model-%02d-Col-%d", row, col)
				if row == 19 && col == 0 {
					el.Ref(&lastRowEl)
				}
			})
			vp.Style(s.Height(200)).Ref(&viewportEl)
		})
		if state.clicked {
			clickedAny = true
		}
	}, 460, 260)
	tt.Frame()
	tt.Advance(5 * time.Millisecond)
	tt.Frame()
	tt.Advance(5 * time.Millisecond)
	tt.Frame()

	sc := state.scrollState()
	if sc.MaxY() <= 0.5 || sc.MaxX() <= 0.5 {
		t.Fatalf("expected dual-axis overflow, got MaxX=%.1f MaxY=%.1f", sc.MaxX(), sc.MaxY())
	}

	// Clicking 11 DIP inside the right or bottom gutter must NOT click through to rows underneath.
	viewportR := viewportEl.Bounds()
	clickedAny = false
	state.clicked = false
	tt.ClickAt(ui.Point{X: viewportR.X + viewportR.W - 11, Y: viewportR.Y + 70})
	tt.Frame()
	if clickedAny || state.clicked {
		t.Fatal("click in right scrollbar gutter unexpectedly clicked a table row")
	}
	tt.ClickAt(ui.Point{X: viewportR.X + 80, Y: viewportR.Y + viewportR.H - 11})
	tt.Frame()
	if clickedAny || state.clicked {
		t.Fatal("click in bottom scrollbar gutter unexpectedly clicked a table row")
	}

	// Focus the table via Tab, then press End: ScrollIntoView must reach MaxY and clear the bottom gutter.
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	tt.Key(0, ui.KeyEnd)
	tt.Frame()
	tt.Frame()
	if abs32(sc.Y()-sc.MaxY()) > 1 {
		t.Fatalf("KeyEnd did not scroll last row fully into view: Y=%.1f MaxY=%.1f", sc.Y(), sc.MaxY())
	}
	lastRowR := lastRowEl.Bounds()
	viewportR = viewportEl.Bounds()
	bottomClearance := (viewportR.Y + viewportR.H) - (lastRowR.Y + lastRowR.H)
	if bottomClearance < design.ScrollbarGutter-0.5 {
		t.Fatalf("last row after KeyEnd bottom clearance=%.1f, want >= %.1f", bottomClearance, design.ScrollbarGutter)
	}
}

func TestHorizontalFadeMaskClearRightKeepsScrollbarLaneOpaque(t *testing.T) {
	g, ok := horizontalFadeMaskClearRight(true, true, 0.08, 0.05)
	if !ok {
		t.Fatal("expected horizontal fade mask")
	}
	last := g.Stops[len(g.Stops)-1]
	if last.At != 1 || last.Color.A != 255 {
		t.Fatalf("expected opaque right edge stop for vertical scrollbar lane, got %+v", last)
	}
	prev := g.Stops[len(g.Stops)-2]
	if abs32(prev.At-0.95) > 0.001 || prev.Color.A != 255 {
		t.Fatalf("expected opaque start of right scrollbar lane at 0.95, got %+v", prev)
	}
}

func TestPageTableScrollChevronsHiddenWhenScrolledVertically(t *testing.T) {
	var state pageTableState
	selectableTable(&state, func(i int) any { return i }, func(i int) string { return fmt.Sprintf("row-%d", i) })
	cols := []ui.TableColumn{
		{ID: "c1", Title: "Col 1", MinWidth: 180},
		{ID: "c2", Title: "Col 2", MinWidth: 180},
		{ID: "c3", Title: "Col 3", MinWidth: 180},
		{ID: "c4", Title: "Col 4", MinWidth: 180},
	}
	tt := renderThemed(func() {
		ui.Box().Style(s.Width(360), s.Padding(8)).Children(func() {
			pageTable(&state, "chev-table", cols, 14, func(row, col int) {
				ui.Textf("R%d-C%d", row, col)
			}).Style(s.Height(180))
		})
	}, 420, 260)
	settleFrames(tt)

	if _, ok := tt.Find(l10n.TR("common.scroll_right")); !ok {
		t.Fatal("expected header scroll-right chevron at scroll.Y == 0")
	}

	state.scrollState().ScrollTo(0, 80, ui.Animation{})
	settleFrames(tt)
	if _, ok := tt.Find(l10n.TR("common.scroll_right")); ok {
		t.Fatal("header scroll-right chevron must hide once table scrolls vertically so it does not overlap data rows")
	}
}

func TestPageTableFrame1PreReservesRightGutterWithoutJitter(t *testing.T) {
	var state pageTableState
	selectableTable(&state, func(i int) any { return i }, func(i int) string { return fmt.Sprintf("row-%d", i) })
	cols := []ui.TableColumn{
		{ID: "c1", Title: "Model", MinWidth: 120},
		{ID: "c2", Title: "Score", MinWidth: 100},
	}
	var cellEl ui.Element
	tt := renderThemed(func() {
		ui.Box().Style(s.Width(360), s.Padding(8)).Children(func() {
			pageTable(&state, "no-jitter-table", cols, 12, func(row, col int) {
				el := ui.Textf("R%d-C%d", row, col)
				if row == 0 && col == 1 {
					el.Ref(&cellEl)
				}
			}).Style(s.Height(180))
		})
	}, 420, 260)
	tt.Frame()
	cellR := cellEl.Bounds()
	frame1Right := cellR.X + cellR.W
	settleFrames(tt)
	cellR = cellEl.Bounds()
	settledRight := cellR.X + cellR.W
	if frame1Right > 0 && abs32(frame1Right-settledRight) > 1 {
		t.Fatalf("pageTable cell shifted horizontally between Frame 1 (%.1f) and settled frame (%.1f)", frame1Right, settledRight)
	}
}
