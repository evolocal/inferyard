package design

import (
	"fmt"
	"image"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func dialogRegionInk(im *image.RGBA, r ui.Rect) int {
	x0 := max(0, int(r.X))
	y0 := max(0, int(r.Y))
	x1 := min(im.Bounds().Max.X, int(r.X+r.W))
	y1 := min(im.Bounds().Max.Y, int(r.Y+r.H))
	if x1 <= x0 || y1 <= y0 {
		return 0
	}
	bg := im.RGBAAt(x0, y0)
	n := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := im.RGBAAt(x, y)
			dr := int(c.R) - int(bg.R)
			dg := int(c.G) - int(bg.G)
			db := int(c.B) - int(bg.B)
			if dr < -40 || dr > 40 || dg < -40 || dg > 40 || db < -40 || db > 40 {
				n++
			}
		}
	}
	return n
}

func TestOverlayHostDialogPreservesPanelMotionFocusAndDynamicDismiss(t *testing.T) {
	outerRev := ui.NewSignal(uint64(0))
	open := ui.NewSignal(false)
	draft := ui.NewSignal("")
	blockDismiss := false

	tt := ui.NewTester(func() {
		OverlayHost()
		ui.DynamicOn(outerRev.Get, func(rev uint64) {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Text(fmt.Sprintf("outer-%d", rev))
				DialogFrame(open, DialogFrameOptions{
					Label:                "Hosted Dialog",
					Width:                440,
					DisableBackdropClose: blockDismiss,
					DisableEscapeClose:   blockDismiss,
				}, func(_ ui.Element) {
					ui.Text("Hosted Dialog Heading").Style(style.FontSize(18), style.FontWeight(style.Bold))
					ui.Text(fmt.Sprintf("rev-%d", rev))
					TextBox(draft, TextBoxOptions{Placeholder: "Type here"}).
						Key("hosted-input").
						Label("Hosted Input").
						Style(style.Width(style.Fill))
				})
			})
		})
	}, 900, 640)
	defer tt.Close()

	tt.Frame()
	open.Set(true)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()

	headingRect, ok := tt.Find("Hosted Dialog Heading")
	if !ok {
		t.Fatal("expected hosted dialog heading to render")
	}
	beforeInk := dialogRegionInk(tt.Image(), headingRect)
	if beforeInk == 0 {
		t.Fatalf("expected non-zero settled heading ink inside %+v", headingRect)
	}

	inputInfo, ok := tt.AccessByRole(ui.RoleTextField, "Hosted Input")
	if !ok {
		t.Fatal("expected hosted text input")
	}
	tt.ClickAt(ui.Point{X: inputInfo.Bounds.X + inputInfo.Bounds.W/2, Y: inputInfo.Bounds.Y + inputInfo.Bounds.H/2})
	tt.Type("abc")
	tt.Frame()
	if got := draft.Peek(); got != "abc" {
		t.Fatalf("draft after initial typing = %q, want %q", got, "abc")
	}

	// Rebuild outer DynamicOn while dialog stays open: entrance must not replay
	// (heading must stay visible immediately on the next frame) and focus/caret
	// must stay in the text input.
	outerRev.Set(1)
	tt.Frame()
	if _, ok := tt.Find("rev-1"); !ok {
		t.Fatal("expected dialog content to reflect outer rebuild rev-1")
	}
	afterInk := dialogRegionInk(tt.Image(), headingRect)
	if afterInk < beforeInk/2 {
		t.Fatalf("dialog flashed/replayed entrance on outer rebuild: beforeInk=%d afterInk=%d", beforeInk, afterInk)
	}

	tt.Type("def")
	tt.Frame()
	if got := draft.Peek(); got != "abcdef" {
		t.Fatalf("draft after typing across outer rebuild = %q, want %q (focus lost)", got, "abcdef")
	}

	// Dynamic DisableEscapeClose updates without remounting the overlay.
	blockDismiss = true
	outerRev.Set(2)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !open.Peek() {
		t.Fatal("expected Escape to be blocked when DisableEscapeClose updated to true")
	}

	blockDismiss = false
	outerRev.Set(3)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	if open.Peek() {
		t.Fatal("expected Escape to close dialog once DisableEscapeClose updated to false")
	}
	if _, visible := tt.Find("Hosted Dialog Heading"); visible {
		t.Fatal("expected dialog heading to unmount after closing")
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", w)
	}
}

func TestOverlayHostPreservesStackedDrawerAndDialogZOrderAcrossRebuilds(t *testing.T) {
	outerRev := ui.NewSignal(uint64(0))
	drawerOpen := ui.NewSignal(false)
	dialogOpen := ui.NewSignal(false)
	dialogClicked := false

	tt := ui.NewTester(func() {
		OverlayHost()
		ui.DynamicOn(outerRev.Get, func(rev uint64) {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				DrawerFrame(drawerOpen, DrawerFrameOptions{Label: "Config Drawer", Width: 500}, func(_ ui.Element) {
					ui.Text(fmt.Sprintf("Drawer rev %d", rev))
				})
				DialogFrame(dialogOpen, DialogFrameOptions{Label: "Top Dialog", Width: 420}, func(_ ui.Element) {
					ui.Text(fmt.Sprintf("Dialog rev %d", rev))
					Button("Dialog Action", ButtonPrimary).OnClick(func() {
						dialogClicked = true
					})
				})
			})
		})
	}, 960, 640)
	defer tt.Close()

	tt.Frame()
	drawerOpen.Set(true)
	tt.Frame()
	tt.Advance(time.Second)

	dialogOpen.Set(true)
	tt.Frame()
	tt.Advance(time.Second)

	// Trigger outer rebuild while both drawer and dialog are open; drawer must
	// not jump above dialog in z-order.
	outerRev.Set(1)
	tt.Frame()
	if err := tt.Click("Dialog Action"); err != nil {
		t.Fatalf("click top dialog action after outer rebuild: %v", err)
	}
	tt.Frame()
	if !dialogClicked {
		t.Fatal("expected top dialog button to receive click above drawer after outer rebuild")
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", w)
	}
}

func TestOverlayHostBackdropKeepsUnderlyingVisibleAndDelayedOpenInheritsLocalTheme(t *testing.T) {
	dialogOpen := ui.NewSignal(false)
	drawerOpen := ui.NewSignal(false)
	darkOpen := ui.NewSignal(false)
	darkSeen := false

	tt := ui.NewTester(func() {
		OverlayHost()
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Box().Style(
				style.Width(160),
				style.Height(style.Fill),
				style.Background(style.RGB(230, 20, 30)),
			)
			ui.Box().Style(style.Grow(1), style.Height(style.Fill)).Children(func() {
				DialogFrame(dialogOpen, DialogFrameOptions{Label: "Backdrop Check", Width: 360}, func(_ ui.Element) {
					ui.Text("Backdrop Dialog")
				})
				DrawerFrame(drawerOpen, DrawerFrameOptions{Label: "Drawer Backdrop Check", Width: 320}, func(_ ui.Element) {
					ui.Text("Backdrop Drawer")
				})
				ui.Themed(ui.DarkTheme()).Style(style.Background(style.Transparent)).Children(func() {
					DialogFrame(darkOpen, DialogFrameOptions{Label: "Delayed Dark", Width: 360}, func(_ ui.Element) {
						darkSeen = ui.Untrack(ui.Current().Theme).Dark
						ui.Text("Dark Hosted Dialog")
					})
				})
			})
		})
	}, 900, 600)
	defer tt.Close()

	tt.Frame()
	assertRedVisible := func(stage string) {
		t.Helper()
		im := tt.Image()
		px := im.RGBAAt(40, 300)
		if int(px.R)-int(px.G) < 80 || int(px.R)-int(px.B) < 80 {
			t.Fatalf("%s: underlying red content occluded by opaque theme wrapper: got RGBA %+v", stage, px)
		}
	}

	dialogOpen.Set(true)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	assertRedVisible("hosted dialog")
	dialogOpen.Set(false)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()

	drawerOpen.Set(true)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	assertRedVisible("hosted drawer")
	drawerOpen.Set(false)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()

	darkOpen.Set(true)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	if !darkSeen {
		t.Fatal("expected delayed-open hosted dialog to inherit scoped DarkTheme from declaration site")
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", w)
	}
}
