package design

import (
	"image"
	"image/color"
	"math"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/dots"
)

func cloneDotRGBA(src image.Image) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			dst.Set(x-b.Min.X, y-b.Min.Y, src.At(x, y))
		}
	}
	return dst
}

func countDotPixelDiffs(a, b image.Image) int {
	ba, bb := a.Bounds(), b.Bounds()
	if ba.Dx() != bb.Dx() || ba.Dy() != bb.Dy() {
		return -1
	}
	diffs := 0
	for y := 0; y < ba.Dy(); y++ {
		for x := 0; x < ba.Dx(); x++ {
			ca := color.RGBAModel.Convert(a.At(ba.Min.X+x, ba.Min.Y+y)).(color.RGBA)
			cb := color.RGBAModel.Convert(b.At(bb.Min.X+x, bb.Min.Y+y)).(color.RGBA)
			if ca != cb {
				diffs++
			}
		}
	}
	return diffs
}

func absDiffU8(a, b uint8) int {
	if a > b {
		return int(a - b)
	}
	return int(b - a)
}

func countForegroundPixelsInRect(img image.Image, r ui.Rect, bg s.Color, minDelta int) int {
	b := img.Bounds()
	x0 := max(b.Min.X, int(math.Floor(float64(r.X))))
	y0 := max(b.Min.Y, int(math.Floor(float64(r.Y))))
	x1 := min(b.Max.X, int(math.Ceil(float64(r.X+r.W))))
	y1 := min(b.Max.Y, int(math.Ceil(float64(r.Y+r.H))))
	count := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
			if absDiffU8(c.R, bg.R) >= minDelta || absDiffU8(c.G, bg.G) >= minDelta || absDiffU8(c.B, bg.B) >= minDelta {
				count++
			}
		}
	}
	return count
}

func countNonBgOutsideRect(img image.Image, inner ui.Rect, bg s.Color, minDelta int) int {
	b := img.Bounds()
	ix0 := int(math.Floor(float64(inner.X)))
	iy0 := int(math.Floor(float64(inner.Y)))
	ix1 := int(math.Ceil(float64(inner.X + inner.W)))
	iy1 := int(math.Ceil(float64(inner.Y + inner.H)))
	count := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if x >= ix0 && x < ix1 && y >= iy0 && y < iy1 {
				continue
			}
			c := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
			if absDiffU8(c.R, bg.R) >= minDelta || absDiffU8(c.G, bg.G) >= minDelta || absDiffU8(c.B, bg.B) >= minDelta {
				count++
			}
		}
	}
	return count
}

func TestDotGridThresholdsAndWrappers(t *testing.T) {
	for _, tc := range []struct {
		size float32
		want int
	}{
		{10, 3}, {12, 3}, {13.9, 3},
		{14, 5}, {15, 5}, {25.9, 5},
		{26, 7}, {36, 7},
	} {
		if got := DotLoaderGrid(tc.size); got != tc.want {
			t.Fatalf("DotLoaderGrid(%v) = %d, want %d", tc.size, got, tc.want)
		}
	}
	for _, tc := range []struct {
		size float32
		want int
	}{
		{12, 5}, {23.9, 5}, {24, 7}, {36, 7},
	} {
		if got := DotStatusGrid(tc.size); got != tc.want {
			t.Fatalf("DotStatusGrid(%v) = %d, want %d", tc.size, got, tc.want)
		}
	}

	tt := ui.NewTesterWith(func() {
		ui.Dynamic(func() {
			ui.Row().Style(s.Gap(8), s.Padding(8)).Children(func() {
				DotTyping(6, s.RGB(40, 120, 235), "Typing small")
				DotEqualizer("eq-min", 10, s.RGB(40, 120, 235), "Eq small")
				DotProgressRing("ring-nan", math.NaN(), 20, s.RGB(40, 120, 235), "Ring NaN")
				DotProgressRing("ring-neg", -0.5, 20, s.RGB(40, 120, 235), "Ring Neg")
				DotProgressRing("ring-ok", 0.65, 24, s.RGB(40, 120, 235), "Ring 65")
			})
		})
	}, 360, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()

	typRect, ok := tt.Find("Typing small")
	if !ok || typRect.H < 10 || typRect.W <= typRect.H*2 {
		t.Fatalf("DotTyping should clamp size >=10 with wide capsule bounds, got ok=%v rect=%+v", ok, typRect)
	}
	eqRect, ok := tt.Find("Eq small")
	if !ok || eqRect.H < 15 || eqRect.W < 15 {
		t.Fatalf("DotEqualizer should clamp size >=15, got ok=%v rect=%+v", ok, eqRect)
	}
	for _, lbl := range []string{"Ring NaN", "Ring Neg", "Ring 65"} {
		if info, ok := tt.AccessByRole(ui.RoleProgress, lbl); !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
			t.Fatalf("expected progress role for %q, got ok=%v info=%+v", lbl, ok, info)
		}
	}
	assertCleanReactive(t, tt, true)
}

func TestDotWidgetsRasterizeLightAndDark(t *testing.T) {
	accent := s.RGB(36, 118, 240)
	labels := []string{
		"DotTyping",
		"DotEqualizer",
		"DotLoaderOrbit",
		"DotLoaderTyping",
		"DotLoaderEqualizer",
		"DotStatusCheck",
		"DotStatusCross",
		"DotProgressMorph",
	}

	for _, dark := range []bool{false, true} {
		mode := "light"
		if dark {
			mode = "dark"
		}
		t.Run(mode, func(t *testing.T) {
			bg := s.RGB(250, 250, 252)
			if dark {
				bg = s.RGB(20, 22, 28)
			}
			tt := ui.NewTesterWith(func() {
				ui.Current().SetTheme(BasePalette(dark))
				ui.Dynamic(func() {
					ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16), s.Gap(16), s.Background(bg)).Children(func() {
						DotTyping(12, accent, "DotTyping")
						DotEqualizer("eq-"+mode, 16, accent, "DotEqualizer")
						DotLoader(dots.PatternOrbit, 20, accent, "DotLoaderOrbit")
						DotLoader(dots.PatternTyping, 12, accent, "DotLoaderTyping")
						DotLoader(dots.PatternEqualizer, 16, accent, "DotLoaderEqualizer")
						DotStatusMorph("st-ok-"+mode, dots.PatternCheck, 24, s.RGB(30, 175, 95), "DotStatusCheck")
						DotStatusMorph("st-err-"+mode, dots.PatternCross, 24, s.RGB(220, 64, 64), "DotStatusCross")
						DotProgressMorph("pm-"+mode, dots.PatternProgressRing, 0.65, 24, accent, "DotProgressMorph")
					})
				})
			}, 480, 96, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			tt.Frame()

			img := tt.Image()
			for _, lbl := range labels {
				rect, ok := tt.Find(lbl)
				if !ok || rect.W <= 0 || rect.H <= 0 {
					t.Fatalf("%s: missing or empty bounds for %q: ok=%v rect=%+v", mode, lbl, ok, rect)
				}
				fgPixels := countForegroundPixelsInRect(img, rect, bg, 12)
				if fgPixels == 0 {
					t.Fatalf("%s: %q rendered 0 foreground pixels in rect %+v", mode, lbl, rect)
				}
			}
			assertCleanReactive(t, tt, true)
		})
	}
}

func TestDotMatrixDefaultGlowZero(t *testing.T) {
	accent := s.RGB(36, 118, 240)
	for _, dark := range []bool{false, true} {
		bg := s.RGB(255, 255, 255)
		if dark {
			bg = s.RGB(18, 20, 26)
		}
		renderWithGlow := func(glow *float64) (*image.RGBA, ui.Rect) {
			tt := ui.NewTesterWith(func() {
				ui.Current().SetTheme(BasePalette(dark))
				ui.Dynamic(func() {
					ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(24), s.Background(bg)).Children(func() {
						DotMatrix(DotMatrixOptions{
							Pattern: dots.PatternCheck,
							Lattice: dots.LatticeCircle,
							Size:    24,
							Grid:    5,
							Color:   accent,
							Glow:    glow,
							Label:   "GlowTarget",
						})
					})
				})
			}, 96, 96, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			tt.Frame()
			r, ok := tt.Find("GlowTarget")
			if !ok {
				t.Fatal("GlowTarget not found")
			}
			assertCleanReactive(t, tt, true)
			return cloneDotRGBA(tt.Image()), r
		}

		zero := 0.0
		high := 1.0
		defImg, defRect := renderWithGlow(nil)
		zeroImg, _ := renderWithGlow(&zero)
		highImg, _ := renderWithGlow(&high)

		if d := countDotPixelDiffs(defImg, zeroImg); d != 0 {
			t.Fatalf("dark=%v: default Glow=nil differed from explicit Glow=0 by %d pixels", dark, d)
		}
		if bleed := countNonBgOutsideRect(defImg, defRect, bg, 4); bleed != 0 {
			t.Fatalf("dark=%v: default Glow=nil painted %d halo pixels outside widget bounds %+v", dark, bleed, defRect)
		}
		if d := countDotPixelDiffs(defImg, highImg); d == 0 {
			t.Fatalf("dark=%v: expected explicit Glow=1.0 to visibly differ from Glow=0", dark)
		}
	}
}

func TestDotMatrixReduceMotionStaticPhaseAndReactiveHygiene(t *testing.T) {
	bg := s.RGB(248, 249, 251)
	accent := s.RGB(40, 120, 235)

	// ReduceMotion preserves StaticPhase without animation churn.
	ttReduced := ui.NewTesterWith(func() {
		ui.Current().SetTheme(BasePalette(false))
		ui.Dynamic(func() {
			ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16), s.Gap(16), s.Background(bg)).Children(func() {
				DotLoader(dots.PatternOrbit, 20, accent, "RMOrbit")
				DotTyping(12, accent, "RMTyping")
				DotEqualizer("rm-eq", 16, accent, "RMEq")
				DotStatusMorph("rm-st", dots.PatternCheck, 20, s.RGB(30, 175, 95), "RMCheck")
				DotProgressMorph("rm-pm", dots.PatternProgressRing, 0.7, 20, accent, "RMProgress")
			})
		})
	}, 360, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	ttReduced.Frame()
	if ttReduced.Animating() || ttReduced.FrameRequested() || ttReduced.Timers() != 0 {
		t.Fatalf("Dots widgets must not schedule animations under ReduceMotion: animating=%v frameReq=%v timers=%d", ttReduced.Animating(), ttReduced.FrameRequested(), ttReduced.Timers())
	}
	before := cloneDotRGBA(ttReduced.Image())
	for _, lbl := range []string{"RMOrbit", "RMTyping", "RMEq", "RMCheck", "RMProgress"} {
		rect, ok := ttReduced.Find(lbl)
		if !ok || countForegroundPixelsInRect(before, rect, bg, 12) == 0 {
			t.Fatalf("ReduceMotion static phase for %q rendered blank (ok=%v rect=%+v)", lbl, ok, rect)
		}
	}
	ttReduced.Advance(200 * time.Millisecond)
	if ttReduced.Animating() || ttReduced.FrameRequested() || ttReduced.Timers() != 0 {
		t.Fatalf("Dots widgets started animating after Advance under ReduceMotion: animating=%v frameReq=%v timers=%d", ttReduced.Animating(), ttReduced.FrameRequested(), ttReduced.Timers())
	}
	if d := countDotPixelDiffs(before, ttReduced.Image()); d != 0 {
		t.Fatalf("ReduceMotion produced %d pixel diffs across 200ms", d)
	}
	assertCleanReactive(t, ttReduced, true)

	// Motion enabled animates looping patterns and handles dynamic reactive transitions cleanly.
	pat := ui.NewSignal(dots.PatternOrbit)
	active := ui.NewSignal(true)
	paused := ui.NewSignal(false)
	ttLive := ui.NewTesterWith(func() {
		ui.Current().SetTheme(BasePalette(false))
		ui.Dynamic(func() {
			a := active.Get()
			ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16), s.Gap(16), s.Background(bg)).Children(func() {
				DotLoader(pat.Get(), 24, accent, "LiveOrbit")
				DotMatrix(DotMatrixOptions{
					Key:     "live-stateful",
					Pattern: pat.Get(),
					Lattice: dots.LatticeCircle,
					Size:    24,
					Grid:    5,
					Color:   accent,
					Active:  &a,
					Paused:  paused.Get(),
					Morph:   dots.MorphFly,
					Label:   "LiveStateful",
				})
			})
		})
	}, 200, 80, ui.TesterOptions{})
	ttLive.Frame()
	frame0 := cloneDotRGBA(ttLive.Image())
	if next, ok := ttLive.NextTimer(); !ok || next <= 0 || next > 100*time.Millisecond {
		t.Fatalf("looping DotLoader should schedule paced animation timer when ReduceMotion is false: ok=%v next=%v", ok, next)
	}
	ttLive.Advance(180 * time.Millisecond)
	if d := countDotPixelDiffs(frame0, ttLive.Image()); d == 0 {
		t.Fatal("expected live DotLoader frames to advance over 180ms")
	}
	pat.Set(dots.PatternCheck)
	ttLive.Advance(120 * time.Millisecond)
	paused.Set(true)
	ttLive.Advance(120 * time.Millisecond)
	active.Set(false)
	ttLive.Advance(120 * time.Millisecond)
	assertCleanReactive(t, ttLive, true)
}
