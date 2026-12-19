package design

import (
	"image"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func hasTooltipRole(tt *ui.Tester) (ui.AccessInfo, bool) {
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleTooltip {
			return a, true
		}
	}
	return ui.AccessInfo{}, false
}

func countDarkTooltipPixels(im *image.RGBA, r ui.Rect) int {
	if im == nil {
		return 0
	}
	b := im.Bounds()
	x0, y0 := max(b.Min.X, int(r.X)), max(b.Min.Y, int(r.Y))
	x1, y1 := min(b.Max.X, int(r.X+r.W)), min(b.Max.Y, int(r.Y+r.H))
	n := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := im.RGBAAt(x, y)
			if c.A == 255 && c.R < 60 && c.G < 60 && c.B < 80 {
				n++
			}
		}
	}
	return n
}

func TestTooltipDynamicHidesWhenTextBecomesEmptyAndReshows(t *testing.T) {
	prev := MotionInstant()
	defer SetMotionInstant(prev)

	tipText := ui.NewSignal("Initial truncated tooltip detail")
	tt := ui.NewTesterWith(func() {
		SetMotionInstant(false)
		ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Background(s.RGB(255, 255, 255)),
			s.Padding(24),
			s.Align(s.Center),
			s.Justify(s.Center),
		).Children(func() {
			btn := ui.Button("Target Row").Style(s.Padding(8, 12))
			TooltipDynamic(btn, tipText.Get)
		})
	}, 480, 240, ui.TesterOptions{})
	defer tt.Close()
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()

	btn, ok := tt.AccessByRole(ui.RoleButton, "Target Row")
	if !ok {
		t.Fatal("missing Target Row button")
	}

	// Hover until tooltip opens and entrance settles.
	tt.MoveTo(btn.Bounds.Center())
	tt.Advance(900 * time.Millisecond)
	tt.Frame()

	tip0, ok := hasTooltipRole(tt)
	if !ok {
		t.Fatal("expected RoleTooltip while dynamic text is non-empty")
	}
	if dark := countDarkTooltipPixels(tt.Image(), tip0.Bounds); dark < 50 {
		t.Fatalf("expected dark tooltip surface pixels inside %v, got %d", tip0.Bounds, dark)
	}
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "Initial truncated tooltip detail") {
		t.Fatalf("expected tooltip text visible, got %v", tt.Texts())
	}

	// Clear text while pointer stays hovered: AX Description, RoleTooltip, and painted pill must vanish.
	tipText.Set("")
	tt.Advance(100 * time.Millisecond)
	tt.Frame()

	btnAfter, _ := tt.AccessByRole(ui.RoleButton, "Target Row")
	if btnAfter.Description != "" {
		t.Fatalf("expected empty AX Description after clearing dynamic tooltip, got %q", btnAfter.Description)
	}
	if tip1, still := hasTooltipRole(tt); still {
		t.Fatalf("expected RoleTooltip hidden after empty text, still found %+v", tip1)
	}
	if dark := countDarkTooltipPixels(tt.Image(), tip0.Bounds); dark != 0 {
		t.Fatalf("empty tooltip pill remained painted inside %v: darkPixels=%d", tip0.Bounds, dark)
	}

	// Become non-empty again while still hovered: tooltip reappears with updated text.
	tipText.Set("Re-truncated tooltip detail")
	tt.Advance(250 * time.Millisecond)
	tt.Frame()

	tip2, ok := hasTooltipRole(tt)
	if !ok {
		t.Fatal("expected RoleTooltip to reappear when dynamic text becomes non-empty again")
	}
	if dark := countDarkTooltipPixels(tt.Image(), tip2.Bounds); dark < 50 {
		t.Fatalf("expected dark tooltip pixels after reappearing inside %v, got %d", tip2.Bounds, dark)
	}
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "Re-truncated tooltip detail") {
		t.Fatalf("expected updated tooltip text after reappearing, got %v", tt.Texts())
	}
	if writes := tt.OwnedWrites(); len(writes) != 0 {
		t.Fatalf("expected 0 OwnedWrites, got %v", writes)
	}
}
