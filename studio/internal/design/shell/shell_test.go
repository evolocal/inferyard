package shell

import (
	"testing"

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
		Left: func(c *ui.Context) {
			leftRendered = true
			ui.Text(c, "Nav")
		},
		Content: func(c *ui.Context) {
			contentRendered = true
			ui.Text(c, "Body")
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
	if err := tt.Click("Toggle sidebar"); err != nil {
		t.Fatalf("expected Toggle sidebar button to be clickable: %v", err)
	}
	tt.Frame()
	if sh.LeftExpanded() {
		t.Fatalf("expected left sidebar to collapse after clicking toggle")
	}
}
