package design

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestScrollbarStyleForInvariants(t *testing.T) {
	text := ui.RGB(20, 24, 32)
	for _, tc := range []struct {
		name         string
		dark         bool
		highContrast bool
	}{
		{name: "light"},
		{name: "dark", dark: true},
		{name: "high-contrast-light", highContrast: true},
		{name: "high-contrast-dark", dark: true, highContrast: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sb := ScrollbarStyleFor(text, tc.dark, tc.highContrast)
			if sb.TrackWidth != ScrollbarTrackWidth {
				t.Fatalf("TrackWidth=%v, want %v", sb.TrackWidth, ScrollbarTrackWidth)
			}
			if sb.ThumbWidth <= 0 || sb.ThumbWidth+2 > sb.TrackWidth {
				t.Fatalf("ThumbWidth=%v must leave room to grow inside TrackWidth=%v", sb.ThumbWidth, sb.TrackWidth)
			}
			if sb.TrackWidth+2 > ScrollbarGutter {
				t.Fatalf("TrackWidth=%v must leave at least 2 DIP clearance inside ScrollbarGutter=%v", sb.TrackWidth, ScrollbarGutter)
			}
			if !(sb.Thumb.A < sb.Hover.A && sb.Hover.A < sb.Active.A) {
				t.Fatalf("expected Thumb.A < Hover.A < Active.A, got %d, %d, %d", sb.Thumb.A, sb.Hover.A, sb.Active.A)
			}
		})
	}
}

func TestApplyPaletteAndHighContrastScrollbarStyle(t *testing.T) {
	light := &ui.Theme{Dark: false}
	ApplyPalette(light, PaletteForAccent(AccentCobalt, false))
	if light.ScrollbarStyle.TrackWidth != ScrollbarTrackWidth || light.ScrollbarStyle.ThumbWidth != ScrollbarThumbWidth {
		t.Fatalf("unexpected light ScrollbarStyle: %+v", light.ScrollbarStyle)
	}
	if light.Scrollbar != light.ScrollbarStyle.Thumb || light.ScrollbarWidth != ScrollbarThumbWidth {
		t.Fatalf("Theme.Scrollbar/ScrollbarWidth out of sync with ScrollbarStyle")
	}

	var hcTheme *ui.Theme
	tt := ui.NewTesterWith(func(c *ui.Context) {
		th := &ui.Theme{Dark: false}
		ApplyPalette(th, PaletteForAccent(AccentCobalt, false))
		ApplyThemePreferences(th, c)
		hcTheme = th
	}, 320, 240, ui.TesterOptions{Preferences: ui.Preferences{HighContrast: true}})
	tt.Frame()
	if hcTheme == nil {
		t.Fatal("expected high contrast theme to be built")
	}
	if hcTheme.ScrollbarStyle.ThumbWidth != ScrollbarHighContrastThumbWidth {
		t.Fatalf("high contrast ThumbWidth=%v, want %v", hcTheme.ScrollbarStyle.ThumbWidth, ScrollbarHighContrastThumbWidth)
	}
	if hcTheme.ScrollbarStyle.Thumb.A <= light.ScrollbarStyle.Thumb.A {
		t.Fatalf("high contrast thumb alpha %d should exceed normal %d", hcTheme.ScrollbarStyle.Thumb.A, light.ScrollbarStyle.Thumb.A)
	}
}

func TestDrawerAndDialogScrollScaffoldsClearScrollbarAndAlign(t *testing.T) {
	check := func(t *testing.T, name string, build func(c *ui.Context, open *bool, headerH, contentH, footerH *ui.Handle)) {
		t.Helper()
		open := true
		var headerH, contentH, footerH ui.Handle
		var panelRect, headerRect, contentRect, footerRect ui.Rect
		tt := ui.NewTesterWith(func(c *ui.Context) {
			SetMotionInstant(c, true)
			th := *c.Theme()
			ApplyPalette(&th, PaletteForAccent(AccentCobalt, false))
			ui.Themed(c, &th).Fill().Children(func() {
				build(c, &open, &headerH, &contentH, &footerH)
			})
			if r := headerH.Bounds(c); r.W > 0 {
				headerRect = r
			}
			if r := contentH.Bounds(c); r.W > 0 {
				contentRect = r
			}
			if r := footerH.Bounds(c); r.W > 0 {
				footerRect = r
			}
		}, 900, 520, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		tt.Frame()
		tt.Frame()

		var ok bool
		panelRect, ok = tt.Find(name)
		if !ok {
			t.Fatalf("%s panel not found", name)
		}
		if contentRect.W <= 0 || headerRect.W <= 0 || footerRect.W <= 0 {
			t.Fatalf("%s bounds missing: header=%+v content=%+v footer=%+v", name, headerRect, contentRect, footerRect)
		}
		// Content stays flush with header & footer on both left and right edges.
		headerRight := headerRect.X + headerRect.W
		contentRight := contentRect.X + contentRect.W
		footerRight := footerRect.X + footerRect.W
		if abs32(contentRight-headerRight) > 1.5 || abs32(contentRight-footerRight) > 1.5 {
			t.Fatalf("%s right edges misaligned: header=%.1f content=%.1f footer=%.1f", name, headerRight, contentRight, footerRight)
		}
		// Scrollbar track sits in [panelRight - 1 - ScrollbarTrackWidth, panelRight - 1], strictly right of content.
		trackLeft := panelRect.X + panelRect.W - 1 - ScrollbarTrackWidth
		if contentRight > trackLeft-2 {
			t.Fatalf("%s content right %.1f overlaps scrollbar track left %.1f (panel right %.1f)", name, contentRight, trackLeft, panelRect.X+panelRect.W)
		}
		// Hover and drag the bled scrollbar inside the panel's right margin gutter.
		dragX := panelRect.X + panelRect.W - 1 - ScrollbarTrackWidth/2
		dragStartY := contentRect.Y + 24
		tt.Move(contentRect.X+contentRect.W/2, contentRect.Y+40)
		tt.Frame()
		beforeTop := contentRect.Y
		tt.Move(dragX, dragStartY)
		tt.Frame()
		tt.Press(dragX, dragStartY)
		tt.Frame()
		tt.Move(dragX, dragStartY+120)
		tt.Frame()
		tt.Release(dragX, dragStartY+120)
		tt.Frame()
		if contentRect.Y >= beforeTop-40 {
			t.Fatalf("%s dragging bled scrollbar did not scroll content: beforeY=%.1f afterY=%.1f", name, beforeTop, contentRect.Y)
		}
	}

	t.Run("drawer", func(t *testing.T) {
		check(t, "test-drawer", func(c *ui.Context, open *bool, headerH, contentH, footerH *ui.Handle) {
			DrawerFrame(c, open, DrawerFrameOptions{Label: "test-drawer", Width: 420}, func(_ ui.Element, _ func()) {
				ui.Box(c).FillWidth().Height(28).Bind(headerH)
				DrawerScrollScaffold(c, "test-drawer-scroll", func() {
					ui.Box(c).FillWidth().Height(900).Bind(contentH)
				}, func() {
					ui.Box(c).FillWidth().Height(28).Bind(footerH)
				})
			})
		})
	})

	t.Run("dialog", func(t *testing.T) {
		check(t, "test-dialog", func(c *ui.Context, open *bool, headerH, contentH, footerH *ui.Handle) {
			DialogFrame(c, open, DialogFrameOptions{Label: "test-dialog", Width: 460}, func(_ ui.Element) {
				DialogScrollScaffold(c, "test-dialog-scroll",
					func() { ui.Box(c).FillWidth().Height(28).Bind(headerH) },
					func() { ui.Box(c).FillWidth().Height(900).Bind(contentH) },
					func() { ui.Box(c).FillWidth().Height(28).Bind(footerH) },
				)
			})
		})
	})
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}
