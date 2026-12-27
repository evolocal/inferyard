package shell

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/icons/kubai"
)

func TestShellMacOSTrafficLightOpticalAlignment(t *testing.T) {
	var sh *Shell
	sh, view := NewHeadless(ShellOptions{
		Title:              "Studio",
		Width:              1400,
		Height:             880,
		LeftWidth:          DefaultLeftWidth,
		LeftMinWidth:       DefaultLeftMinWidth,
		LeftMaxWidth:       DefaultLeftMaxWidth,
		LeftToggleTrailing: true,
		LeftHeader: func() {
			IconButton(kubai.ArrowLeft(), "Back")
		},
		Left: func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
		},
		ContentTitle: func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Show(func() bool { return sh != nil && !sh.LeftExpanded() }, func() {
					IconButton(kubai.ArrowLeft(), "Back")
				})
				ui.Text("Report Detail")
			})
		},
		Content: func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
		},
	})

	tt := ui.NewTesterWith(view, 1400, 880, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: false},
	})
	defer tt.Close()

	macTitleBar := ui.TitleBar{Height: 68, Left: 76, Bottom: 41, ControlsLeft: 16}
	tt.SetTitleBar(macTitleBar)
	tt.Frame()

	trafficCenterY := macTitleBar.Height / 2
	centerY := func(r ui.Rect) float32 { return r.Y + r.H/2 }

	requireRect := func(label string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("expected %q to be present", label)
		}
		return r
	}

	backExp := requireRect("Back")
	toggleExp := requireRect("Toggle sidebar")
	if !approxEq(centerY(backExp), trafficCenterY, 0.5) {
		t.Fatalf("expanded back centerY = %.2f, want traffic light centerY %.2f (rect=%+v)", centerY(backExp), trafficCenterY, backExp)
	}
	if !approxEq(centerY(toggleExp), trafficCenterY, 0.5) {
		t.Fatalf("expanded toggle centerY = %.2f, want traffic light centerY %.2f (rect=%+v)", centerY(toggleExp), trafficCenterY, toggleExp)
	}
	if !approxEq(backExp.Y, toggleExp.Y, 0.5) || !approxEq(backExp.H, toggleExp.H, 0.5) {
		t.Fatalf("expanded back %+v and toggle %+v vertical geometry mismatch", backExp, toggleExp)
	}

	tt.Key(ToggleShortcutMods, ToggleShortcutKey)
	for range 20 {
		tt.Frame()
		toggleMid := requireRect("Toggle sidebar")
		if !approxEq(centerY(toggleMid), trafficCenterY, 0.5) {
			t.Fatalf("mid-fold toggle centerY = %.2f, want %.2f", centerY(toggleMid), trafficCenterY)
		}
	}
	tt.Advance(time.Second)
	tt.Frame()

	toggleFold := requireRect("Toggle sidebar")
	backFold := requireRect("Back")
	if !approxEq(centerY(toggleFold), trafficCenterY, 0.5) {
		t.Fatalf("folded toggle centerY = %.2f, want %.2f (rect=%+v)", centerY(toggleFold), trafficCenterY, toggleFold)
	}
	if !approxEq(centerY(backFold), trafficCenterY, 0.5) {
		t.Fatalf("folded back centerY = %.2f, want %.2f (rect=%+v)", centerY(backFold), trafficCenterY, backFold)
	}

	tt.SetTitleBar(ui.TitleBar{})
	tt.Frame()
	toggleFS := requireRect("Toggle sidebar")
	backFS := requireRect("Back")
	if !approxEq(centerY(toggleFS), centerY(toggleFold), 0.5) || !approxEq(centerY(backFS), centerY(backFold), 0.5) {
		t.Fatalf("fullscreen transition jumped vertically: folded=(%.2f, %.2f) fullscreen=(%.2f, %.2f)",
			centerY(toggleFold), centerY(backFold), centerY(toggleFS), centerY(backFS))
	}

	tallerBar := ui.TitleBar{Height: 76, Left: 76, Bottom: 45, ControlsLeft: 16}
	tt.SetTitleBar(tallerBar)
	tt.Frame()
	tallerCenterY := tallerBar.Height / 2
	toggleTall := requireRect("Toggle sidebar")
	backTall := requireRect("Back")
	if !approxEq(centerY(toggleTall), tallerCenterY, 0.5) || !approxEq(centerY(backTall), tallerCenterY, 0.5) {
		t.Fatalf("taller titlebar alignment mismatch: toggle=%.2f back=%.2f want=%.2f",
			centerY(toggleTall), centerY(backTall), tallerCenterY)
	}
}

func TestShellDockedSecondPaneHeaderMatchesMacOSTitleBarAlignment(t *testing.T) {
	drawerOpen := ui.NewSignal(true)
	_, view := NewHeadless(ShellOptions{
		Title:              "Studio",
		Width:              1440,
		Height:             880,
		LeftWidth:          DefaultLeftWidth,
		LeftMinWidth:       DefaultLeftMinWidth,
		LeftMaxWidth:       DefaultLeftMaxWidth,
		LeftToggleTrailing: true,
		Left: func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
		},
		ContentTitle: func() {
			ui.Text("MainTitle")
		},
		Content: func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				design.DrawerFrame(drawerOpen, design.DrawerFrameOptions{
					Key:    "align-detail",
					Label:  "Detail",
					Width:  420,
					Header: func(func()) { ui.Text("PaneTitle") },
				}, func(_ ui.Element) {
					ui.Text("PaneBody")
				})
			})
		},
	})

	tt := ui.NewTesterWith(view, 1440, 880, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: true},
	})
	defer tt.Close()

	tt.SetTitleBar(ui.TitleBar{Height: 68, Left: 76, Bottom: 41, ControlsLeft: 16})
	tt.Frame()

	mainTitle, okMain := tt.Find("MainTitle")
	paneTitle, okPane := tt.Find("PaneTitle")
	if !okMain || !okPane {
		t.Fatalf("expected MainTitle (%v) and PaneTitle (%v)", okMain, okPane)
	}
	mainCenterY := mainTitle.Y + mainTitle.H/2
	paneCenterY := paneTitle.Y + paneTitle.H/2
	if !approxEq(mainCenterY, 34, 1.0) || !approxEq(paneCenterY, mainCenterY, 1.0) {
		t.Fatalf("header centers misaligned with macOS traffic lights (34pt): main=%.2f pane=%.2f", mainCenterY, paneCenterY)
	}
}
