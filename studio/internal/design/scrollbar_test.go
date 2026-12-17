package design

import (
	"image/color"
	"math"
	"testing"
	"time"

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

func TestComputeScrollbarThumbInvariants(t *testing.T) {
	t.Run("40-percent-cap", func(t *testing.T) {
		// view/content = 80%, should be capped at 40% of usable track (394 * 0.40 = 157.6).
		start, length := ComputeScrollbarThumb(400, 800, 1000, 0, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
		wantLen := (400 - 2*ScrollbarEndInset) * ScrollbarMaxThumbRatio
		if abs32(start-ScrollbarEndInset) > 0.01 {
			t.Fatalf("start=%.2f, want %.2f", start, ScrollbarEndInset)
		}
		if abs32(length-wantLen) > 0.05 {
			t.Fatalf("length=%.2f, want 40%% cap %.2f", length, wantLen)
		}
	})

	t.Run("min-length-floor", func(t *testing.T) {
		_, length := ComputeScrollbarThumb(400, 100, 50000, 0, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
		if abs32(length-ScrollbarMinThumbLength) > 0.01 {
			t.Fatalf("length=%.2f, want floor %.2f", length, ScrollbarMinThumbLength)
		}
	})

	t.Run("tiny-track-clamps-to-inner", func(t *testing.T) {
		start, length := ComputeScrollbarThumb(20, 100, 1000, 500, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
		inner := float32(20) - 2*ScrollbarEndInset
		if abs32(length-inner) > 0.01 {
			t.Fatalf("tiny track length=%.2f, want inner %.2f", length, inner)
		}
		if abs32(start-ScrollbarEndInset) > 0.01 {
			t.Fatalf("tiny track start=%.2f, want %.2f", start, ScrollbarEndInset)
		}
	})

	t.Run("offset-bounds-and-no-overflow", func(t *testing.T) {
		_, noLen := ComputeScrollbarThumb(400, 500, 500, 0, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
		if noLen != 0 {
			t.Fatalf("expected zero thumb length without overflow, got %.2f", noLen)
		}
		startEnd, length := ComputeScrollbarThumb(400, 200, 1200, 9999, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
		if abs32((startEnd+length)-(400-ScrollbarEndInset)) > 0.05 {
			t.Fatalf("max offset end=%.2f, want %.2f", startEnd+length, 400-ScrollbarEndInset)
		}
		startNeg, _ := ComputeScrollbarThumb(400, 200, 1200, -50, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
		if abs32(startNeg-ScrollbarEndInset) > 0.01 {
			t.Fatalf("negative offset start=%.2f, want %.2f", startNeg, ScrollbarEndInset)
		}
	})
}

func TestComputeScrollbarOffsetAtRoundtrip(t *testing.T) {
	cases := []struct {
		name               string
		track, view, total float32
	}{
		{name: "capped", track: 420, view: 600, total: 900},
		{name: "proportional", track: 500, view: 300, total: 1800},
		{name: "min-floored", track: 360, view: 200, total: 40000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reach := tc.total - tc.view
			for _, frac := range []float32{0, 0.25, 0.5, 0.75, 1} {
				want := reach * frac
				start, length := ComputeScrollbarThumb(tc.track, tc.view, tc.total, want, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
				got := ComputeScrollbarOffsetAt(start, tc.track, length, tc.view, tc.total, ScrollbarEndInset)
				if abs32(got-want) > 0.05 {
					t.Fatalf("frac=%.2f roundtrip got=%.3f, want %.3f", frac, got, want)
				}
			}
			_, length := ComputeScrollbarThumb(tc.track, tc.view, tc.total, 0, ScrollbarMinThumbLength, ScrollbarMaxThumbRatio, ScrollbarEndInset)
			if got := ComputeScrollbarOffsetAt(-100, tc.track, length, tc.view, tc.total, ScrollbarEndInset); got != 0 {
				t.Fatalf("below-track offset=%v, want 0", got)
			}
			if got := ComputeScrollbarOffsetAt(tc.track+100, tc.track, length, tc.view, tc.total, ScrollbarEndInset); abs32(got-reach) > 0.01 {
				t.Fatalf("past-track offset=%v, want %v", got, reach)
			}
		})
	}
}

func TestEaseScrollbarThumbLength(t *testing.T) {
	if got := EaseScrollbarThumbLength(0, 120, 0.016); got != 120 {
		t.Fatalf("uninitialized current should snap to target 120, got %.2f", got)
	}
	if got := EaseScrollbarThumbLength(100, 0, 0.016); got != 0 {
		t.Fatalf("zero target should return 0, got %.2f", got)
	}
	dt := float32(0.05)
	got := EaseScrollbarThumbLength(40, 140, dt)
	want := float32(40 + (140-40)*(1-math.Exp(float64(-14*dt))))
	if abs32(got-want) > 0.01 {
		t.Fatalf("eased=%.4f, want %.4f", got, want)
	}
	if !(got > 40 && got < 140) {
		t.Fatalf("expected eased length strictly between 40 and 140, got %.4f", got)
	}
}

func TestComputeLandmarkDockWidth(t *testing.T) {
	atCenter := ComputeLandmarkDockWidth(100, 100)
	if abs32(atCenter-26) > 0.01 {
		t.Fatalf("center dock width=%.2f, want 26", atCenter)
	}
	atEdge := ComputeLandmarkDockWidth(200, 100)
	if abs32(atEdge-6) > 0.01 {
		t.Fatalf("100px away dock width=%.2f, want 6", atEdge)
	}
	far := ComputeLandmarkDockWidth(350, 100)
	if abs32(far-6) > 0.01 {
		t.Fatalf("far dock width=%.2f, want 6", far)
	}
	mid := ComputeLandmarkDockWidth(150, 100)
	if !(mid > 6 && mid < 26) {
		t.Fatalf("50px away dock width=%.2f should fall strictly in (6, 26)", mid)
	}
}

func TestSystemScrollbarVisibilityModeOverrideAndParsing(t *testing.T) {
	defer SetSystemScrollbarVisibilityOverride(nil)

	whenScrolling := ScrollbarModeWhenScrolling
	SetSystemScrollbarVisibilityOverride(&whenScrolling)
	if got := SystemScrollbarVisibilityMode(); got != ScrollbarModeWhenScrolling {
		t.Fatalf("override WhenScrolling: got %v", got)
	}

	always := ScrollbarModeAlways
	SetSystemScrollbarVisibilityOverride(&always)
	if got := SystemScrollbarVisibilityMode(); got != ScrollbarModeAlways {
		t.Fatalf("override Always: got %v", got)
	}

	SetSystemScrollbarVisibilityOverride(nil)
	if got := SystemScrollbarVisibilityMode(); got != ScrollbarModeAlways {
		t.Fatalf("test binary default should be Always, got %v", got)
	}

	if got := parseDarwinScrollbarPref("Always\n"); got != ScrollbarModeAlways {
		t.Fatalf("darwin Always parsed as %v", got)
	}
	if got := parseDarwinScrollbarPref("WhenScrolling\n"); got != ScrollbarModeWhenScrolling {
		t.Fatalf("darwin WhenScrolling parsed as %v", got)
	}
	if got := parseDarwinScrollbarPref("Automatic"); got != ScrollbarModeWhenScrolling {
		t.Fatalf("darwin Automatic parsed as %v", got)
	}
	if got := parseWindowsDynamicScrollbars(0, true); got != ScrollbarModeAlways {
		t.Fatalf("windows DynamicScrollbars=0 parsed as %v", got)
	}
	if got := parseWindowsDynamicScrollbars(1, true); got != ScrollbarModeWhenScrolling {
		t.Fatalf("windows DynamicScrollbars=1 parsed as %v", got)
	}
	if got := parseWindowsDynamicScrollbars(1, false); got != ScrollbarModeAlways {
		t.Fatalf("windows missing key should default Always, got %v", got)
	}
	if got := parseOtherScrollbarEnv("0"); got != ScrollbarModeAlways {
		t.Fatalf("other GTK_OVERLAY_SCROLLING=0 parsed as %v", got)
	}
}

func TestOverlayScrollbarWhenScrollingHidesAtRestAndRevealsOnScroll(t *testing.T) {
	defer SetSystemScrollbarVisibilityOverride(nil)
	whenScrolling := ScrollbarModeWhenScrolling
	SetSystemScrollbarVisibilityOverride(&whenScrolling)

	marker := ui.RGB(235, 35, 95)
	var scroll ui.ScrollState
	tt := ui.NewTesterWith(func(c *ui.Context) {
		SetMotionInstant(c, true)
		th := *c.Theme()
		ApplyPalette(&th, PaletteForAccent(AccentCobalt, false))
		th.Scrollbar = marker
		th.ScrollbarStyle.Thumb = marker
		th.ScrollbarStyle.Hover = marker
		th.ScrollbarStyle.Active = marker
		ui.Themed(c, &th).Fill().Children(func() {
			host := ui.Column(c.Key("ws-host")).Fill()
			host.Children(func() {
				sc := ui.Scroll(c.Key("ws-sc")).FillWidth().Grow(1).MinHeight(0).
					TrackScroll(&scroll).Scrollbars(false)
				sc.Children(func() {
					ui.Box(c).FillWidth().Height(1200)
				})
				RenderOverlayScrollbars(c, host, sc, OverlayScrollbarOptions{
					Key:      "ws-test",
					Scroll:   &scroll,
					Vertical: true,
				})
			})
		})
	}, 300, 240, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	tt.Frame()

	hasMarker := func() bool {
		img := tt.Image()
		want := color.RGBA{R: marker.R, G: marker.G, B: marker.B, A: marker.A}
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				if img.RGBAAt(x, y) == want {
					return true
				}
			}
		}
		return false
	}

	if hasMarker() {
		t.Fatal("WhenScrolling scrollbar should stay hidden at rest before any scroll or hover")
	}

	scroll.Y = 120
	tt.Frame()
	if !hasMarker() {
		t.Fatal("WhenScrolling scrollbar should reveal when scroll offset changes")
	}

	tt.Advance(ScrollbarFadeDelay + ScrollbarFadeDuration + 50*time.Millisecond)
	tt.Frame()
	if hasMarker() {
		t.Fatal("WhenScrolling scrollbar should hide again after fade delay + duration")
	}
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}
