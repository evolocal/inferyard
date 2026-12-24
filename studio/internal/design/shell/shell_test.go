package shell

import (
	"math"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestShellSidebarLayoutAndToggle(t *testing.T) {
	var leftRendered, contentRendered bool
	sh := newShell(ShellOptions{
		Title:        "Studio",
		Width:        960,
		Height:       640,
		LeftWidth:    240,
		LeftMinWidth: 180,
		LeftMaxWidth: 320,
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
	if sh.LeftWidth() != 180 {
		t.Fatalf("clamped min width = %v, want 180", sh.LeftWidth())
	}
	sh.SetLeftWidth(400)
	if sh.LeftWidth() != 320 {
		t.Fatalf("clamped max width = %v, want 320", sh.LeftWidth())
	}

	tt := ui.NewTesterWith(sh.view, 960, 640, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: true},
	})
	tt.Frame()
	if !leftRendered || !contentRendered {
		t.Fatalf("rendered = (left=%v, content=%v), want (true, true)", leftRendered, contentRendered)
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
	tt.Frame()
	if sh.LeftExpanded() {
		t.Fatalf("expected left sidebar to collapse after clicking toggle")
	}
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

func TestShellTrailingToggleSmoothTransition(t *testing.T) {
	sh, view := NewHeadless(ShellOptions{
		Title:              "Studio",
		Width:              1120,
		Height:             800,
		LeftWidth:          232,
		LeftMinWidth:       204,
		LeftMaxWidth:       320,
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

	tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{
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
	approx := func(a, b float32) bool { return math.Abs(float64(a-b)) <= 0.5 }

	toggle0 := requireRect("Toggle sidebar")
	title0 := requireRect("PageTitle")
	body0 := requireRect("Body")
	requireRect("Back")
	if !approx(toggle0.X, 192) || !approx(title0.X, 248) || !approx(body0.X, 232) {
		t.Fatalf("initial layout = (toggle.X=%.1f, title.X=%.1f, body.X=%.1f), want (192, 248, 232)", toggle0.X, title0.X, body0.X)
	}

	// Collapse: toggle must glide monotonically with the sidebar edge rather than jumping to x=8 on frame 0.
	if err := tt.Click("Toggle sidebar"); err != nil {
		t.Fatalf("click collapse: %v", err)
	}
	prevToggleX, prevTitleX := toggle0.X, title0.X
	midCollapseFrames := 0
	for range 18 {
		tt.Frame()
		toggleR := requireRect("Toggle sidebar")
		titleR := requireRect("PageTitle")
		bodyR := requireRect("Body")
		if toggleR.X > prevToggleX+0.1 {
			t.Fatalf("collapse toggle moved backward: %.1f -> %.1f", prevToggleX, toggleR.X)
		}
		if titleR.X > prevTitleX+0.1 {
			t.Fatalf("collapse title moved backward: %.1f -> %.1f", prevTitleX, titleR.X)
		}
		if toggleR.X > 8.5 && toggleR.X < 191.5 {
			midCollapseFrames++
			wantToggleX := bodyR.X - toggleR.W - 8
			if !approx(toggleR.X, wantToggleX) {
				t.Fatalf("collapse toggle drifted from sidebar edge: toggle.X=%.1f want=%.1f (body.X=%.1f)", toggleR.X, wantToggleX, bodyR.X)
			}
			if !approx(titleR.X, bodyR.X+16) {
				t.Fatalf("collapse title drifted from sidebar edge: title.X=%.1f want=%.1f", titleR.X, bodyR.X+16)
			}
		}
		prevToggleX, prevTitleX = toggleR.X, titleR.X
	}
	if midCollapseFrames < 3 {
		t.Fatalf("expected smooth intermediate collapse frames for toggle, got %d", midCollapseFrames)
	}
	if !approx(prevToggleX, 8) || !approx(prevTitleX, 48) || sh.LeftProgress() != 0 {
		t.Fatalf("collapsed end state = (toggle.X=%.1f, title.X=%.1f, progress=%.3f), want (8, 48, 0)", prevToggleX, prevTitleX, sh.LeftProgress())
	}
	if _, ok := tt.Find("Back"); ok {
		t.Fatalf("expected LeftHeader to be hidden when collapsed")
	}

	// Expand: toggle must glide monotonically from x=8 back to x=192 instead of snapping at the last frame.
	if err := tt.Click("Toggle sidebar"); err != nil {
		t.Fatalf("click expand: %v", err)
	}
	midExpandFrames := 0
	for range 18 {
		tt.Frame()
		toggleR := requireRect("Toggle sidebar")
		titleR := requireRect("PageTitle")
		bodyR := requireRect("Body")
		if toggleR.X < prevToggleX-0.1 {
			t.Fatalf("expand toggle moved backward: %.1f -> %.1f", prevToggleX, toggleR.X)
		}
		if titleR.X < prevTitleX-0.1 {
			t.Fatalf("expand title moved backward: %.1f -> %.1f", prevTitleX, titleR.X)
		}
		if toggleR.X > 8.5 && toggleR.X < 191.5 {
			midExpandFrames++
			wantToggleX := bodyR.X - toggleR.W - 8
			if !approx(toggleR.X, wantToggleX) {
				t.Fatalf("expand toggle drifted from sidebar edge: toggle.X=%.1f want=%.1f (body.X=%.1f)", toggleR.X, wantToggleX, bodyR.X)
			}
		}
		prevToggleX, prevTitleX = toggleR.X, titleR.X
	}
	if midExpandFrames < 3 {
		t.Fatalf("expected smooth intermediate expand frames for toggle, got %d", midExpandFrames)
	}
	if !approx(prevToggleX, 192) || !approx(prevTitleX, 248) || sh.LeftProgress() != 1 {
		t.Fatalf("expanded end state = (toggle.X=%.1f, title.X=%.1f, progress=%.3f), want (192, 248, 1)", prevToggleX, prevTitleX, sh.LeftProgress())
	}
	requireRect("Back")

	// Mid-flight reversal: clicking toggle halfway through collapse smoothly reverses back to expanded.
	if err := tt.Click("Toggle sidebar"); err != nil {
		t.Fatalf("click collapse for reversal: %v", err)
	}
	for range 6 {
		tt.Frame()
	}
	midToggle := requireRect("Toggle sidebar")
	if midToggle.X <= 8.5 || midToggle.X >= 191.5 {
		t.Fatalf("expected toggle mid-flight before reversal, got X=%.1f", midToggle.X)
	}
	if err := tt.Click("Toggle sidebar"); err != nil {
		t.Fatalf("click expand mid-flight: %v", err)
	}
	tt.Frame()
	afterReverse := requireRect("Toggle sidebar")
	if afterReverse.X < midToggle.X-1 {
		t.Fatalf("mid-flight reversal jumped left: %.1f -> %.1f", midToggle.X, afterReverse.X)
	}
	for range 18 {
		tt.Frame()
	}
	if finalToggle := requireRect("Toggle sidebar"); !approx(finalToggle.X, 192) || sh.LeftProgress() != 1 {
		t.Fatalf("post-reversal end state = (toggle.X=%.1f, progress=%.3f), want (192, 1)", finalToggle.X, sh.LeftProgress())
	}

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

func TestShellInlineLeftHeaderWhenNonTrailing(t *testing.T) {
	sh, view := NewHeadless(ShellOptions{
		Title:              "Studio",
		Width:              1120,
		Height:             800,
		LeftWidth:          232,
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
	if !ok || math.Abs(float64(toggleR.X-8)) > 0.5 {
		t.Fatalf("non-trailing toggle = (%v, X=%.1f), want (true, 8)", ok, toggleR.X)
	}
	if _, ok := tt.Find("Back"); !ok {
		t.Fatalf("expected inline LeftHeader when expanded")
	}
	if err := tt.Click("Toggle sidebar"); err != nil {
		t.Fatalf("click collapse: %v", err)
	}
	tt.Frame()
	if sh.LeftExpanded() {
		t.Fatalf("expected collapsed")
	}
	if _, ok := tt.Find("Back"); ok {
		t.Fatalf("expected inline LeftHeader hidden when collapsed")
	}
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
