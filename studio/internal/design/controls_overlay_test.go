package design

import (
	"fmt"
	"math"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestSwitchInteractionAndRebuild(t *testing.T) {
	on, rev := ui.NewSignal(false), ui.NewSignal(0)
	tt := ui.NewTesterWith(func() {
		ui.DynamicOn(rev.Get, func(_ int) {
			Switch(on, "Feature toggle", SwitchOptions{Key: "feat"})
		})
	}, 320, 100, ui.TesterOptions{})
	tt.Frame()

	// Quick click toggles.
	if err := tt.Click("Feature toggle"); err != nil {
		t.Fatalf("click switch: %v", err)
	}
	tt.Frame()
	if !on.Peek() {
		t.Fatal("expected quick click to toggle switch on")
	}

	// Held stationary click (350ms) toggles back off.
	r, ok := tt.Find("Feature toggle")
	if !ok {
		t.Fatal("switch rect not found")
	}
	mid := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
	tt.Press(mid, 0)
	tt.Advance(350 * time.Millisecond)
	tt.Release(mid)
	tt.Frame()
	if on.Peek() {
		t.Fatal("expected held click to toggle switch off")
	}

	// Drag right past 50% and release outside commits true.
	left := ui.Point{X: r.X + 6, Y: r.Y + r.H/2}
	right := ui.Point{X: r.X + r.W - 4, Y: r.Y + r.H/2}
	tt.Press(left, 0)
	tt.MoveTo(right)
	tt.Release(ui.Point{X: right.X + 40, Y: right.Y})
	tt.Frame()
	if !on.Peek() {
		t.Fatal("expected drag + outside release to commit true")
	}

	// Drag left then back right (>50%) inside bounds must NOT trigger click flip.
	tt.Press(right, 0)
	tt.MoveTo(left)
	tt.MoveTo(right)
	tt.Release(right)
	tt.Frame()
	if !on.Peek() {
		t.Fatal("drag-and-return should keep true without extra click flip")
	}

	// Outer Dynamic rebuild mid-animation keeps clean reactive state.
	on.Set(false)
	rev.Set(1)
	tt.Advance(50 * time.Millisecond)
	rev.Set(2)
	tt.Advance(250 * time.Millisecond)
	assertCleanReactive(t, tt, true)
}

func TestTableSortAndKeyboard(t *testing.T) {
	sortCount := 0
	st := &TableState{
		Columns: ui.TableLayout{Widths: map[string]float32{"name": 140}},
		Sort:    &ui.SortOrder{Column: "name"},
		OnSort:  func() { sortCount++ },
	}
	cols := []ui.TableColumn{
		{ID: "name", Title: "Name", Sortable: true},
		{ID: "val", Title: "Value", Width: 100, Align: s.End, Sortable: true},
	}
	tt := ui.NewTesterWith(func() {
		Table(st, cols, func() {
			for i := range 3 {
				TableRow(i, fmt.Sprintf("Row %d", i), i == 0, func(col int) {
					if col == 0 {
						Text(fmt.Sprintf("Item %d", i))
					} else {
						Text(fmt.Sprintf("%d", i*10))
					}
				})
			}
		})
	}, 400, 240, ui.TesterOptions{})
	tt.Frame()

	if err := tt.Click("Name"); err != nil {
		t.Fatalf("click header: %v", err)
	}
	tt.Frame()
	if sortCount != 1 || !st.Sort.Descending {
		t.Fatalf("sort after click = (count=%d, desc=%v), want (1, true)", sortCount, st.Sort.Descending)
	}
	if err := tt.Focus("Row 0"); err != nil {
		t.Fatalf("focus row 0: %v", err)
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if !tt.Focused("Row 1") {
		t.Fatal("KeyDown did not move focus to Row 1")
	}
	if tt.Checked("Row 0") {
		t.Fatal("TableRow must not use Checked/Selected white-text styling")
	}
	for _, dark := range []bool{false, true} {
		p := PaletteForAccent(AccentCobalt, dark)
		th := BasePalette(dark)
		ApplyPalette(th, p)
		tok := ColorTokensFor(th, AccentCobalt, false)
		blended := tok.Surface.Mix(tok.Accent, float32(tok.AccentSelection.A)/255.0)
		if cr := contrastRatio(tok.FgPrimary, blended); cr < 7.0 {
			t.Fatalf("dark=%v selected table row text contrast = %.2f, want >= 7.0", dark, cr)
		}
	}
	tt.Key(0, ui.KeyEnd)
	tt.Frame()
	if !tt.Focused("Row 2") {
		t.Fatal("KeyEnd did not move focus to Row 2")
	}
	assertCleanReactive(t, tt, true)
}

func TestOverlayHostDialogAndDrawer(t *testing.T) {
	dlgOpen, drwOpen := ui.NewSignal(true), ui.NewSignal(true)
	disableEsc, rev := ui.NewSignal(true), ui.NewSignal(0)
	textSig := ui.NewSignal("")
	tt := ui.NewTesterWith(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.DynamicOn(rev.Get, func(r int) {
				DrawerFrame(drwOpen, DrawerFrameOptions{
					Key:   "side-drawer",
					Label: "Inspector Drawer",
					Width: 320,
				}, func(ui.Element) {
					DrawerScrollScaffold("drawer-scroll", func() {
						ui.Text(fmt.Sprintf("Drawer rev %d", r))
					}, func() {
						Button("Close Drawer", ButtonSecondary).OnClick(func() { drwOpen.Set(false) })
					})
				})
				DialogFrame(dlgOpen, DialogFrameOptions{
					Key:                "confirm-dlg",
					Label:              "Confirm Dialog",
					Width:              360,
					DisableEscapeClose: disableEsc.Peek(),
				}, func(ui.Element) {
					DialogScrollScaffold("dlg-scroll", func() { ui.Text("Header") }, func() {
						TextBox(textSig, TextBoxOptions{Placeholder: "Reason"}).Label("Reason input")
					}, func() {
						Button("Confirm", ButtonPrimary).OnClick(func() { dlgOpen.Set(false) })
					})
				})
			})
			OverlayHost()
		})
	}, 800, 600, ui.TesterOptions{})
	tt.Frame()

	if !tt.HasText("Header") || !tt.HasText("Drawer rev 0") {
		t.Fatal("expected both drawer and dialog to mount in OverlayHost")
	}
	if err := tt.Focus("Reason input"); err != nil {
		t.Fatalf("focus dialog input: %v", err)
	}
	tt.Frame()
	rev.Set(1)
	tt.Frame()
	if !tt.Focused("Reason input") {
		t.Fatal("outer DynamicOn rebuild should preserve dialog input focus")
	}
	// Escape disabled initially.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !dlgOpen.Peek() {
		t.Fatal("Escape closed dialog despite DisableEscapeClose=true")
	}
	// Dynamically enable Escape close without remounting host.
	disableEsc.Set(false)
	rev.Set(2)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if dlgOpen.Peek() {
		t.Fatal("Escape should close dialog once DisableEscapeClose=false")
	}
	// Underlying drawer stays open and closes on next Escape.
	if !drwOpen.Peek() {
		t.Fatal("closing stacked dialog should leave drawer open")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if drwOpen.Peek() {
		t.Fatal("second Escape should close drawer")
	}
	assertCleanReactive(t, tt, false)
}

func TestScrollbarMathStyleAndOverlay(t *testing.T) {
	start, length := ComputeScrollbarThumb(200, 100, 500, 200, ScrollbarMinLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
	if length < ScrollbarMinLength || start <= 0 || start+length > 200.5 {
		t.Fatalf("ComputeScrollbarThumb = (%v, %v), out of bounds", start, length)
	}
	off := ComputeScrollbarOffsetAt(start, 200, length, 100, 500, ScrollbarEndInset)
	if math.Abs(float64(off-200)) > 1.5 {
		t.Fatalf("ComputeScrollbarOffsetAt round-trip = %v, want ~200", off)
	}
	stLight := ScrollbarStyleFor(s.RGB(20, 20, 20), false, false)
	stHC := ScrollbarStyleFor(s.RGB(20, 20, 20), false, true)
	if stHC.ThumbWidth <= stLight.ThumbWidth {
		t.Fatalf("high contrast scrollbar ThumbWidth %v should exceed default %v", stHC.ThumbWidth, stLight.ThumbWidth)
	}

	mode := ScrollbarModeWhenScrolling
	SetSystemScrollbarVisibilityOverride(&mode)
	defer SetSystemScrollbarVisibilityOverride(nil)
	if SystemScrollbarVisibilityMode() != ScrollbarModeWhenScrolling {
		t.Fatal("override visibility mode not applied")
	}

	scroll := ui.NewScrollState()
	rev := ui.NewSignal(0)
	tt := ui.NewTesterWith(func() {
		ui.DynamicOn(rev.Get, func(_ int) {
			host := ui.Box().Style(s.Width(300), s.Height(160))
			host.Children(func() {
				sc := ScrollView(ScrollViewOptions{Axes: ScrollVertical}).TrackScroll(scroll).Scrollbars(false).Style(s.Width(s.Fill), s.Height(s.Fill))
				sc.Children(func() {
					ui.Column().Style(s.Gap(8)).Children(func() {
						for i := range 20 {
							ui.Text(fmt.Sprintf("Line %d", i))
						}
					})
				})
				RenderOverlayScrollbars(host, sc, OverlayScrollbarOptions{
					Key:      "test-sb",
					Scroll:   scroll,
					Vertical: true,
					Landmarks: []ScrollbarLandmark{
						{Label: "Section 1", OffsetY: 0},
						{Label: "Section 2", OffsetY: 200},
					},
					GroupLabel: func(y float32) string { return fmt.Sprintf("y=%.0f", y) },
				})
			})
		})
	}, 320, 180, ui.TesterOptions{})
	tt.Frame()
	tt.Scroll(ui.Point{X: 150, Y: 80}, 0, 120)
	tt.Frame()
	if scroll.Y() <= 0 {
		t.Fatalf("expected scroll Y > 0 after scroll, got %v", scroll.Y())
	}
	rev.Set(1)
	tt.Advance(ScrollbarFadeDelay + ScrollbarFadeDuration + 100*time.Millisecond)
	assertCleanReactive(t, tt, false)
}
