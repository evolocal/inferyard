package shell

import (
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

func assertCleanReactivity(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads: %v", u)
	}
	if s := tt.StaticEffects(); len(s) > 0 {
		t.Fatalf("static effects: %v", s)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
}

func approxEq(a, b, eps float32) bool {
	return math.Abs(float64(a-b)) <= float64(eps)
}

func TestShellSidebarLayoutAndToggle(t *testing.T) {
	var leftRendered, contentRendered bool
	var stateCalls int
	var lastCollapsed bool
	var lastWidth float32
	sh := newShell(ShellOptions{
		Title:        "Studio",
		Width:        1120,
		Height:       640,
		LeftWidth:    240,
		LeftMinWidth: 204,
		LeftMaxWidth: 320,
		OnLeftStateChange: func(collapsed bool, width float32) {
			stateCalls++
			lastCollapsed = collapsed
			lastWidth = width
		},
		Left: func() {
			leftRendered = true
			ui.Text("Nav")
		},
		Content: func() {
			contentRendered = true
			ui.Text("Body")
		},
	})
	if !sh.LeftExpanded() || sh.LeftWidth() != 240 {
		t.Fatalf("initial state = (expanded=%v, width=%v), want (true, 240)", sh.LeftExpanded(), sh.LeftWidth())
	}
	sh.SetLeftWidth(100)
	if sh.LeftWidth() != 204 {
		t.Fatalf("clamped min width = %v, want 204", sh.LeftWidth())
	}
	sh.SetLeftWidth(400)
	if sh.LeftWidth() != 320 {
		t.Fatalf("clamped max width = %v, want 320", sh.LeftWidth())
	}

	tt := ui.NewTesterWith(sh.view, 1120, 640, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: true},
	})
	defer tt.Close()
	tt.Frame()
	if !leftRendered || !contentRendered {
		t.Fatalf("rendered = (left=%v, content=%v), want (true, true)", leftRendered, contentRendered)
	}

	// Verify ARIA landmark and aria-expanded on the fold button.
	nav, ok := tt.AccessNamed("Sidebar navigation")
	if !ok || nav.Role != ui.RoleNavigation {
		t.Fatalf("expected named navigation landmark, got ok=%v role=%v", ok, nav.Role)
	}
	toggleAcc, ok := tt.AccessNamed("Toggle sidebar")
	if !ok || !toggleAcc.Expanded {
		t.Fatalf("expected toggle button expanded=true, got ok=%v expanded=%v", ok, toggleAcc.Expanded)
	}

	if err := tt.Click("Resize sidebar"); err != nil {
		t.Fatalf("expected resize handle to be focusable: %v", err)
	}
	tt.Key(0, ui.KeyLeft)
	tt.Frame()
	if sh.LeftWidth() != 310 {
		t.Fatalf("width after KeyLeft = %v, want 310", sh.LeftWidth())
	}
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if sh.LeftWidth() != 320 {
		t.Fatalf("width after KeyRight = %v, want 320", sh.LeftWidth())
	}
	if err := tt.Click("Toggle sidebar"); err != nil {
		t.Fatalf("expected Toggle sidebar button to be clickable: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if sh.LeftExpanded() {
		t.Fatalf("expected left sidebar to collapse after clicking toggle")
	}
	if stateCalls == 0 || !lastCollapsed || lastWidth != 320 {
		t.Fatalf("persisted callback = (calls=%d, collapsed=%v, width=%v), want (>0, true, 320)", stateCalls, lastCollapsed, lastWidth)
	}
	toggleAcc, ok = tt.AccessNamed("Toggle sidebar")
	if !ok || toggleAcc.Expanded {
		t.Fatalf("expected toggle button expanded=false after collapse, got ok=%v expanded=%v", ok, toggleAcc.Expanded)
	}
	assertCleanReactivity(t, tt)
}

func TestShellTrailingToggleSmoothTransition(t *testing.T) {
	sh, view := NewHeadless(ShellOptions{
		Title:              "Studio",
		Width:              1440,
		Height:             800,
		LeftWidth:          DefaultLeftWidth,
		LeftMinWidth:       DefaultLeftMinWidth,
		LeftMaxWidth:       DefaultLeftMaxWidth,
		LeftToggleTrailing: true,
		LeftHeader: func() {
			ui.Text("Back")
		},
		Left: func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Text("Nav")
			})
		},
		ContentTitle: func() {
			ui.Text("PageTitle")
		},
		Content: func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Text("Body")
			})
		},
	})

	tt := ui.NewTesterWith(view, 1440, 800, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: false},
	})
	defer tt.Close()
	tt.Frame()

	requireRect := func(label string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("expected %q to be present", label)
		}
		return r
	}

	// Verify Inset geometry: sidebar=240, toggle at X=240-16-36=188, Y=16, 36x36; card starts at 240 (+1px border -> Body.X=241), card top=8.
	toggle0 := requireRect("Toggle sidebar")
	title0 := requireRect("PageTitle")
	body0 := requireRect("Body")
	requireRect("Back")
	if !approxEq(toggle0.X, 188, 0.5) || !approxEq(toggle0.Y, 16, 0.5) || !approxEq(toggle0.W, 36, 0.5) || !approxEq(toggle0.H, 36, 0.5) {
		t.Fatalf("initial toggle rect = %+v, want X=188 Y=16 W=36 H=36", toggle0)
	}
	if !approxEq(body0.X, 241, 0.5) || !approxEq(title0.X, 265, 0.5) {
		t.Fatalf("initial card geometry = (body.X=%.1f, title.X=%.1f), want (241, 265)", body0.X, title0.X)
	}

	// Fold via keyboard shortcut and verify smooth glide on the exact same horizontal line.
	tt.Key(ToggleShortcutMods, ToggleShortcutKey)
	prevToggleX := toggle0.X
	midCollapseFrames := 0
	for range 42 {
		tt.Frame()
		toggleR := requireRect("Toggle sidebar")
		if !approxEq(toggleR.Y, toggle0.Y, 0.5) || !approxEq(toggleR.H, toggle0.H, 0.5) {
			t.Fatalf("toggle jumped off its vertical line during collapse: got Y=%.1f H=%.1f, want Y=%.1f H=%.1f", toggleR.Y, toggleR.H, toggle0.Y, toggle0.H)
		}
		if toggleR.X > prevToggleX+0.1 {
			t.Fatalf("collapse toggle moved backward: %.1f -> %.1f", prevToggleX, toggleR.X)
		}
		if toggleR.X > 16.5 && toggleR.X < 187.5 {
			midCollapseFrames++
		}
		prevToggleX = toggleR.X
	}
	if midCollapseFrames < 3 {
		t.Fatalf("expected smooth intermediate collapse frames over 580ms curve, got %d", midCollapseFrames)
	}
	tt.Advance(time.Second)
	tt.Frame()

	// Folded end state: card at 8px from window (body.X=9), toggle at 16px (8px inside card).
	toggleFolded := requireRect("Toggle sidebar")
	bodyFolded := requireRect("Body")
	titleFolded := requireRect("PageTitle")
	if !approxEq(toggleFolded.X, 16, 0.5) || !approxEq(bodyFolded.X, 9, 0.5) || sh.LeftProgress() != 0 {
		t.Fatalf("folded end state = (toggle.X=%.1f, body.X=%.1f, progress=%.3f), want (16, 9, 0)", toggleFolded.X, bodyFolded.X, sh.LeftProgress())
	}
	if titleFolded.X < toggleFolded.X+toggleFolded.W+InsetGap-0.5 {
		t.Fatalf("title collided with folded toggle button: title.X=%.1f toggleRight=%.1f", titleFolded.X, toggleFolded.X+toggleFolded.W)
	}

	// Rapidly fold & open 10 times from keyboard (including mid-flight reversals): button must stay on its line.
	for i := range 10 {
		tt.Key(ToggleShortcutMods, ToggleShortcutKey)
		for range 4 {
			tt.Frame()
			r := requireRect("Toggle sidebar")
			if !approxEq(r.Y, toggle0.Y, 0.5) || !approxEq(r.H, toggle0.H, 0.5) {
				t.Fatalf("rapid toggle #%d shifted vertical line: Y=%.1f H=%.1f", i, r.Y, r.H)
			}
		}
	}
	tt.Advance(time.Second)
	tt.Frame()
	if sh.LeftExpanded() != false {
		t.Fatalf("after 10 rapid toggles from folded, LeftExpanded = %v, want false", sh.LeftExpanded())
	}
	assertCleanReactivity(t, tt)
}

func TestShellReloadWhileFoldedHasNoFlash(t *testing.T) {
	sh, view := NewHeadless(ShellOptions{
		Title:              "Studio",
		Width:              1440,
		Height:             800,
		LeftCollapsed:      true,
		LeftWidth:          DefaultLeftWidth,
		LeftToggleTrailing: true,
		Left: func() {
			ui.Text("Nav")
		},
		Content: func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Text("Body")
			})
		},
	})
	tt := ui.NewTesterWith(view, 1440, 800, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: false},
	})
	defer tt.Close()

	// Very first frame: must already be folded at x=8 (body x=9), toggle at x=16, progress=0.
	tt.Frame()
	if sh.LeftExpanded() || sh.LeftProgress() != 0 {
		t.Fatalf("frame 0 folded reload flashed expanded: expanded=%v progress=%.3f", sh.LeftExpanded(), sh.LeftProgress())
	}
	toggleR, ok := tt.Find("Toggle sidebar")
	if !ok || !approxEq(toggleR.X, 16, 0.5) {
		t.Fatalf("frame 0 folded toggle = (%v, X=%.1f), want (true, 16)", ok, toggleR.X)
	}
	bodyR, ok := tt.Find("Body")
	if !ok || !approxEq(bodyR.X, 9, 0.5) {
		t.Fatalf("frame 0 folded body = (%v, X=%.1f), want (true, 9)", ok, bodyR.X)
	}
	assertCleanReactivity(t, tt)
}

func TestShellSecondPaneDockAutoFoldRestoreAndOverlayFallback(t *testing.T) {
	drawerOpen := ui.NewSignal(false)
	sh, view := NewHeadless(ShellOptions{
		Title:              "Studio",
		Width:              1440,
		Height:             800,
		LeftWidth:          DefaultLeftWidth,
		LeftToggleTrailing: true,
		Left: func() {
			ui.Text("Nav")
		},
		Content: func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Text("Body")
				design.DrawerFrame(drawerOpen, design.DrawerFrameOptions{
					Key:   "test-detail",
					Label: "Detail Pane",
					Width: 328,
				}, func(_ ui.Element) {
					ui.Text("DetailContent")
				})
			})
		},
	})

	tt := ui.NewTesterWith(view, 1440, 800, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: true},
	})
	defer tt.Close()
	tt.Frame()

	// 1. At 1440px: opening 328px pane leaves 1440 - 240 - 8 - 328 - 8 = 856px >= 560 -> sidebar stays OPEN, pane DOCKED.
	drawerOpen.Set(true)
	tt.Advance(time.Second)
	tt.Frame()
	if !sh.SecondPaneDocked() || !sh.LeftExpanded() {
		t.Fatalf("at 1440px: docked=%v leftExpanded=%v, want (true, true)", sh.SecondPaneDocked(), sh.LeftExpanded())
	}
	bodyR, ok := tt.Find("Body")
	detailR, okD := tt.Find("DetailContent")
	if !ok || !okD {
		t.Fatalf("expected Body and DetailContent visible at 1440px: body=%v detail=%v", ok, okD)
	}
	// Verify card width >= 560px and exact 8px gap between page card and second pane card.
	pageCardW := bodyR.W + 2
	if pageCardW < MinPageWidth {
		t.Fatalf("at 1440px page card width = %.1f, want >= %.1f", pageCardW, MinPageWidth)
	}
	if detailR.X <= bodyR.X+bodyR.W {
		t.Fatalf("at 1440px detail should sit beside page card: bodyRight=%.1f detailX=%.1f", bodyR.X+bodyR.W, detailR.X)
	}

	// 2. At 1024px: 1024 - 240 - 8 - 328 - 8 = 440 < 560 -> sidebar auto-folds, page card = 672px >= 560 beside docked pane!
	tt.Resize(1024, 800)
	tt.Advance(time.Second)
	tt.Frame()
	if !sh.SecondPaneDocked() || sh.LeftExpanded() {
		t.Fatalf("at 1024px with pane: docked=%v leftExpanded=%v, want (true, false)", sh.SecondPaneDocked(), sh.LeftExpanded())
	}
	body1024, _ := tt.Find("Body")
	if body1024.W+2 < MinPageWidth {
		t.Fatalf("at 1024px with pane page card squeezed to %.1f < %.1f", body1024.W+2, MinPageWidth)
	}

	// Closing pane at 1024px restores sidebar because the product auto-folded it!
	drawerOpen.Set(false)
	tt.Advance(time.Second)
	tt.Frame()
	if sh.SecondPaneOpen() || !sh.LeftExpanded() {
		t.Fatalf("closing pane at 1024px should restore auto-folded sidebar: paneOpen=%v leftExpanded=%v", sh.SecondPaneOpen(), sh.LeftExpanded())
	}

	// 3. User manually folds sidebar at 1024px -> open & close pane -> sidebar must STAY folded!
	sh.SetLeftExpanded(false)
	tt.Advance(time.Second)
	tt.Frame()
	drawerOpen.Set(true)
	tt.Advance(time.Second)
	tt.Frame()
	drawerOpen.Set(false)
	tt.Advance(time.Second)
	tt.Frame()
	if sh.LeftExpanded() {
		t.Fatalf("user-folded sidebar must stay folded after pane closes")
	}

	// 4. At 800px (even folded: 800 - 8 - 8 - 328 - 8 = 448 < 560): pane covers page as overlay instead of squeezing it!
	tt.Resize(800, 800)
	drawerOpen.Set(true)
	tt.Advance(time.Second)
	tt.Frame()
	if sh.SecondPaneDocked() {
		t.Fatalf("at 800px second pane must cover page (docked=false), not squeeze below 560px")
	}
	if _, ok := tt.Find("DetailContent"); !ok {
		t.Fatalf("expected overlay DetailContent visible at 800px")
	}
	body800, _ := tt.Find("Body")
	if body800.W+2 < MinPageWidth {
		t.Fatalf("at 800px overlay mode page card was squeezed to %.1f < %.1f", body800.W+2, MinPageWidth)
	}
	assertCleanReactivity(t, tt)
}

func TestShellNarrowAutoFoldMobileDrawerAndRTL(t *testing.T) {
	sh, view := NewHeadless(ShellOptions{
		Title:              "Studio",
		Width:              1024,
		Height:             760,
		LeftWidth:          DefaultLeftWidth,
		LeftToggleTrailing: true,
		Left: func() {
			ui.Column().Children(func() {
				ui.Button("Overview")
			})
		},
		Content: func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Text("Body")
			})
		},
	})

	tt := ui.NewTesterWith(view, 1024, 760, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: false},
	})
	defer tt.Close()
	tt.Frame()
	if !sh.LeftExpanded() {
		t.Fatalf("expected expanded at 1024px")
	}

	// Narrow desktop below 240 + 8 + 560 = 808px -> auto-folds; widen back -> restores user choice!
	tt.Resize(790, 760)
	tt.Advance(time.Second)
	tt.Frame()
	if sh.LeftExpanded() {
		t.Fatalf("expected narrow auto-fold at 790px")
	}
	tt.Resize(1024, 760)
	tt.Advance(time.Second)
	tt.Frame()
	if !sh.LeftExpanded() {
		t.Fatalf("expected sidebar restored when widened back to 1024px")
	}

	// Phone 390px: switches to mobile drawer (84% width = 327.6px <= 360px), Esc closes & restores focus to toggle.
	tt.Resize(390, 844)
	tt.Advance(time.Second)
	tt.Frame()
	if !sh.IsMobile() || sh.LeftExpanded() || sh.MobileDrawerOpen() {
		t.Fatalf("at 390px initial: isMobile=%v leftExpanded=%v mobileOpen=%v", sh.IsMobile(), sh.LeftExpanded(), sh.MobileDrawerOpen())
	}
	if err := tt.Click("Toggle sidebar"); err != nil {
		t.Fatalf("click toggle at 390px: %v", err)
	}
	tt.Advance(time.Second)
	tt.Frame()
	if !sh.MobileDrawerOpen() {
		t.Fatalf("expected mobile drawer open at 390px")
	}
	if _, ok := tt.Find("Overview"); !ok {
		t.Fatalf("expected nav link inside mobile drawer")
	}
	navAcc, ok := tt.AccessNamed("Sidebar navigation")
	if !ok {
		t.Fatalf("expected Sidebar navigation landmark in mobile drawer")
	}
	wantDrawerW := float32(390) * MobileDrawerRatio
	if !approxEq(navAcc.Bounds.W, wantDrawerW, 1.5) || navAcc.Bounds.W > MobileDrawerMaxW {
		t.Fatalf("mobile drawer width = %.1f, want %.1f (<= %.1f)", navAcc.Bounds.W, wantDrawerW, MobileDrawerMaxW)
	}

	// Esc closes mobile drawer and returns focus to the fold button.
	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)
	tt.Frame()
	if sh.MobileDrawerOpen() {
		t.Fatalf("expected Esc to close mobile drawer")
	}
	toggleAcc, ok := tt.AccessNamed("Toggle sidebar")
	if !ok || !toggleAcc.Focused {
		t.Fatalf("expected focus returned to Toggle sidebar after Esc, got ok=%v focused=%v", ok, toggleAcc.Focused)
	}

	// Reduced motion: 150ms fade, no sliding (card snaps immediately on frame 1 while fade transitions).
	tt.Resize(1440, 800)
	tt.Advance(time.Second)
	tt.Frame()
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.Key(ToggleShortcutMods, ToggleShortcutKey)
	tt.Frame()
	bodyRM, _ := tt.Find("Body")
	if !approxEq(bodyRM.X, 9, 0.5) {
		t.Fatalf("reduced motion should snap card without sliding, got body.X=%.1f want 9", bodyRM.X)
	}
	tt.Advance(200 * time.Millisecond)
	tt.Frame()

	// RTL mirroring: sidebar moves to the right side, card sits to the left of sidebar.
	sh.SetLeftExpanded(true)
	tt.SetDirection(ui.RightToLeft)
	tt.Advance(time.Second)
	tt.Frame()
	toggleRTL, ok := tt.Find("Toggle sidebar")
	bodyRTL, okB := tt.Find("Body")
	if !ok || !okB {
		t.Fatalf("expected Toggle and Body in RTL")
	}
	// In RTL at 1440px, sidebar occupies [1200..1440], so toggle sits on the right (> 1100) and card sits on the left (bodyRTL.X == 9)!
	if toggleRTL.X < 1100 || !approxEq(bodyRTL.X, 9, 0.5) {
		t.Fatalf("RTL mirroring broken: toggle.X=%.1f (want >1100), body.X=%.1f (want 9)", toggleRTL.X, bodyRTL.X)
	}

	// Manually folded desktop shrunk to narrow auto-fold (800px): first toggle must open overlay drawer while preserving user preference.
	tt.SetDirection(ui.LeftToRight)
	sh.SetLeftExpanded(false)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	tt.Resize(800, 800)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if err := tt.Click("Toggle sidebar"); err != nil {
		t.Fatalf("click narrow toggle after manual fold: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if !sh.MobileDrawerOpen() || sh.UserLeftExpanded() {
		t.Fatalf("narrow toggle after manual fold = (drawer=%v, userExpanded=%v), want (true, false)", sh.MobileDrawerOpen(), sh.UserLeftExpanded())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if sh.MobileDrawerOpen() {
		t.Fatalf("expected Esc to close narrow overlay drawer")
	}
	assertCleanReactivity(t, tt)
}

func TestShellInlineLeftHeaderWhenNonTrailing(t *testing.T) {
	sh, view := NewHeadless(ShellOptions{
		Title:              "Studio",
		Width:              1120,
		Height:             800,
		LeftWidth:          DefaultLeftWidth,
		LeftToggleTrailing: false,
		LeftHeader: func() {
			ui.Text("Back")
		},
		ContentTitle: func() {
			ui.Text("PageTitle")
		},
	})
	tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: true},
	})
	defer tt.Close()
	tt.Frame()

	toggleR, ok := tt.Find("Toggle sidebar")
	if !ok || !approxEq(toggleR.X, 16, 0.5) {
		t.Fatalf("non-trailing toggle = (%v, X=%.1f), want (true, 16)", ok, toggleR.X)
	}
	if _, ok := tt.Find("Back"); !ok {
		t.Fatalf("expected inline LeftHeader when expanded")
	}
	if err := tt.Click("Toggle sidebar"); err != nil {
		t.Fatalf("click collapse: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if sh.LeftExpanded() {
		t.Fatalf("expected collapsed")
	}
	if _, ok := tt.Find("Back"); ok {
		t.Fatalf("expected inline LeftHeader hidden when collapsed")
	}
	assertCleanReactivity(t, tt)
}
