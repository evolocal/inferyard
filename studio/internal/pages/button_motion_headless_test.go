package pages

import (
	"image"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/icons/kubai"
)

func motionCopyRGBA(src *image.RGBA) *image.RGBA {
	dst := image.NewRGBA(src.Bounds())
	copy(dst.Pix, src.Pix)
	return dst
}

func motionCountPixelDiffs(a, b *image.RGBA) int {
	bounds := a.Bounds()
	diffs := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				diffs++
			}
		}
	}
	return diffs
}

func motionRectPixelDiffs(a, b *image.RGBA, rect ui.Rect) int {
	x0 := max(0, int(rect.X)-4)
	y0 := max(0, int(rect.Y)-4)
	x1 := min(a.Bounds().Dx(), int(rect.X+rect.W)+4)
	y1 := min(a.Bounds().Dy(), int(rect.Y+rect.H)+4)
	diffs := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				diffs++
			}
		}
	}
	return diffs
}

func TestStudioButtonsAnimateTransitionsOnHoverAndPress(t *testing.T) {
	tt := ui.NewTesterWith(func() {
		ui.Column().Style(s.Padding(24), s.Gap(12), s.Background(s.Hex("#FFFFFF"))).Children(func() {
			primaryButton("PrimaryBtn").OnClick(func() {})
			button("SecondaryBtn").OnClick(func() {})
			outlineButton("OutlineBtn").OnClick(func() {})
			ghostButton("GhostBtn").OnClick(func() {})
			textButton("LinkBtn").OnClick(func() {})
			headerPlainIconButton(kubai.RefreshCw, "HeaderIconBtn").OnClick(func() {})
			cardGhostIconButton(kubai.Eye, "CardGhostBtn").OnClick(func() {})
			cardPrimaryIconButton(kubai.Play, "CardPrimaryBtn").OnClick(func() {})
			design.Button("DesignBtn", design.ButtonSecondary).OnClick(func() {})
			design.IconButton(kubai.Plus(), "DesignIconBtn", design.IconButtonCompact).OnClick(func() {})
			sidebar.IconButton(kubai.X(), "ShellIconBtn").OnClick(func() {})
		})
	}, 420, 620, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	names := []string{
		"PrimaryBtn", "SecondaryBtn", "OutlineBtn", "GhostBtn", "LinkBtn",
		"HeaderIconBtn", "CardGhostBtn", "CardPrimaryBtn", "DesignBtn", "DesignIconBtn", "ShellIconBtn",
	}
	for _, name := range names {
		tt.MoveTo(ui.Point{X: 2, Y: 2})
		tt.Advance(300 * time.Millisecond)
		rect, ok := tt.Find(name)
		if !ok {
			t.Fatalf("missing button %q", name)
		}
		center := ui.Point{X: rect.X + rect.W/2, Y: rect.Y + rect.H/2}
		restImg := motionCopyRGBA(tt.Image())

		tt.MoveTo(center)
		if !tt.Animating() {
			t.Errorf("%s: hover did not start transition animation", name)
		}
		tt.Advance(16 * time.Millisecond)
		hovMidImg := motionCopyRGBA(tt.Image())
		tt.Advance(300 * time.Millisecond)
		hovEndImg := motionCopyRGBA(tt.Image())
		if motionRectPixelDiffs(restImg, hovEndImg, rect) == 0 {
			t.Errorf("%s: hover produced no visual change", name)
		}
		if motionRectPixelDiffs(hovMidImg, hovEndImg, rect) == 0 {
			t.Errorf("%s: hover jumped immediately without intermediate animation frame", name)
		}

		tt.PressButton(center, 0, 1)
		if !tt.Animating() {
			t.Errorf("%s: press did not start transition animation", name)
		}
		tt.Advance(16 * time.Millisecond)
		prsMidImg := motionCopyRGBA(tt.Image())
		tt.Advance(300 * time.Millisecond)
		prsEndImg := motionCopyRGBA(tt.Image())
		tt.MoveTo(ui.Point{X: 2, Y: 2})
		tt.ReleaseButton(ui.Point{X: 2, Y: 2}, 0)
		tt.Advance(300 * time.Millisecond)

		if motionRectPixelDiffs(hovEndImg, prsEndImg, rect) == 0 {
			t.Errorf("%s: press produced no visual change", name)
		}
		if motionRectPixelDiffs(prsMidImg, prsEndImg, rect) == 0 {
			t.Errorf("%s: press jumped immediately without intermediate animation frame", name)
		}
	}
}

func TestStudioIconButtonsPlayKubaiMotionOnHover(t *testing.T) {
	// Control: static icon with identical tactile button material settles by 200ms.
	ttCtrl := ui.NewTesterWith(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(12)).Children(func() {
			studioSquareIconButtonRender("StaticCtrl", neutralTactileIconFace(), func(b ui.Element, fg s.Color) {
				b.Children(func() { svgGlyph(kubai.Settings, 14, fg) })
			})
		})
	}, 220, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	defer ttCtrl.Close()
	ttCtrl.Frame()
	ttCtrl.Frame()
	ctrlRect, ok := ttCtrl.Find("StaticCtrl")
	if !ok {
		t.Fatal("missing StaticCtrl button")
	}
	ttCtrl.MoveTo(ui.Point{X: ctrlRect.X + ctrlRect.W/2, Y: ctrlRect.Y + ctrlRect.H/2})
	ttCtrl.Advance(200 * time.Millisecond)
	ctrlEarly := motionCopyRGBA(ttCtrl.Image())
	ttCtrl.Advance(140 * time.Millisecond)
	if d := motionCountPixelDiffs(ctrlEarly, ttCtrl.Image()); d != 0 {
		t.Fatalf("static-icon control should be settled by 200ms, got %d diff pixels", d)
	}

	cases := []struct {
		name  string
		label string
		build func() ui.Element
	}{
		{"outlineIconButton", "Settings", func() ui.Element { return outlineIconButton(kubai.Settings, "Settings") }},
		{"leadingIconButton", "Refresh", func() ui.Element { return leadingIconButton(design.ButtonSecondary, kubai.RefreshCw, "Refresh") }},
		{"headerPrimaryCTAButton", "Start", func() ui.Element { return headerPrimaryCTAButton(kubai.Plus, "Start", "") }},
		{"headerPlainIconButton", "Redetect", func() ui.Element { return headerPlainIconButton(kubai.RefreshCw, "Redetect") }},
		{"cardGhostIconButton", "Inspect", func() ui.Element { return cardGhostIconButton(kubai.Eye, "Inspect") }},
		{"tactileLabeledButton", "Copy", func() ui.Element { return tactileLabeledButton(labeledActionSecondary, kubai.Copy, "Copy") }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tt := ui.NewTesterWith(func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(12)).Children(func() {
					tc.build()
				})
			}, 220, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
			defer tt.Close()
			tt.Frame()
			tt.Frame()
			bounds, ok := tt.Find(tc.label)
			if !ok || bounds.W <= 0 || bounds.H <= 0 {
				t.Fatalf("missing or empty button bounds for %q: %+v", tc.label, bounds)
			}

			// Hover on the button edge (away from icon center) and sample strictly after the 160ms
			// face transition finishes to prove Kubai icon motion itself is running.
			tt.MoveTo(ui.Point{X: bounds.X + bounds.W - 4, Y: bounds.Y + bounds.H/2})
			tt.Advance(200 * time.Millisecond)
			afterFace := motionCopyRGBA(tt.Image())
			tt.Advance(140 * time.Millisecond)
			later := motionCopyRGBA(tt.Image())
			if motionCountPixelDiffs(afterFace, later) == 0 {
				t.Fatalf("%s: expected Kubai icon pixels to animate after button face settled", tc.name)
			}

			// Move out and settle: button and icon must stop animating cleanly.
			tt.MoveTo(ui.Point{X: 215, Y: 75})
			tt.Advance(1400 * time.Millisecond)
			settled := motionCopyRGBA(tt.Image())
			tt.Advance(200 * time.Millisecond)
			if d := motionCountPixelDiffs(settled, tt.Image()); d != 0 {
				t.Fatalf("%s: expected settled icon to stay still, got %d diff pixels", tc.name, d)
			}
		})
	}
}

func TestStudioDisabledAndReduceMotionButtonsStayStill(t *testing.T) {
	t.Run("disabled_icon_button", func(t *testing.T) {
		tt := ui.NewTesterWith(func() {
			ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(12)).Children(func() {
				outlineIconButton(kubai.ArrowLeft, "Prev").Disabled(true)
			})
		}, 120, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
		defer tt.Close()
		tt.Frame()
		tt.Frame()
		bounds, ok := tt.Find("Prev")
		if !ok {
			t.Fatal("missing Prev button")
		}
		tt.MoveTo(ui.Point{X: bounds.X + bounds.W/2, Y: bounds.Y + bounds.H/2})
		tt.Advance(200 * time.Millisecond)
		early := motionCopyRGBA(tt.Image())
		tt.Advance(140 * time.Millisecond)
		if d := motionCountPixelDiffs(early, tt.Image()); d != 0 {
			t.Fatalf("disabled outlineIconButton should not animate icon on hover, got %d diff pixels", d)
		}
	})

	t.Run("reduce_motion_stops_icon_motion", func(t *testing.T) {
		tt := ui.NewTesterWith(func() {
			ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(12)).Children(func() {
				headerPlainIconButton(kubai.Settings, "Settings")
			})
		}, 120, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer tt.Close()
		tt.Frame()
		tt.Frame()
		bounds, ok := tt.Find("Settings")
		if !ok {
			t.Fatal("missing Settings button")
		}
		tt.MoveTo(ui.Point{X: bounds.X + bounds.W/2, Y: bounds.Y + bounds.H/2})
		tt.Advance(200 * time.Millisecond)
		early := motionCopyRGBA(tt.Image())
		tt.Advance(140 * time.Millisecond)
		if d := motionCountPixelDiffs(early, tt.Image()); d != 0 {
			t.Fatalf("ReduceMotion headerPlainIconButton should not animate icon after face settles, got %d diff pixels", d)
		}
	})
}

func TestStudioShellOverviewButtonsAnimateMotion(t *testing.T) {
	st := readyState("overview")
	st.serveSupported = true
	st.registry = core.Registry{
		Engines: []core.EngineAsset{{Name: "mlx-lm", Family: "mlx-lm", Backend: "metal"}},
		Models:  []core.ModelAsset{{Name: "Qwen3-0.6B-4bit", Format: "directory", QuantFormat: "mlx", Available: true}},
	}
	st.checks = eligibleChecks(st.registry.Engines...)
	var view func()
	st.shell, view = sidebar.NewHeadless(st.shellOptions("InferYard Studio"))
	tt := ui.NewTesterWith(view, 1120, 760, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	defer tt.Close()
	tt.Frame()
	tt.Advance(time.Second)

	targets := []string{
		tr("common.shell.toggle_sidebar"),
		tr("nav.services"),
		tr("nav.settings"),
		tr("notif.title"),
		tr("downloads.starter.redetect"),
		tr("common.action.start_model"),
	}
	for _, name := range targets {
		info, ok := tt.AccessByRole(ui.RoleButton, name)
		if !ok {
			t.Fatalf("missing shell button %q", name)
		}
		center := ui.Point{X: info.Bounds.X + info.Bounds.W/2, Y: info.Bounds.Y + info.Bounds.H/2}
		tt.MoveTo(ui.Point{X: 2, Y: 2})
		tt.Advance(300 * time.Millisecond)
		restImg := motionCopyRGBA(tt.Image())

		tt.MoveTo(center)
		if !tt.Animating() {
			t.Errorf("shell button %q: hover did not start animation", name)
		}
		tt.Advance(32 * time.Millisecond)
		midImg := motionCopyRGBA(tt.Image())
		tt.Advance(300 * time.Millisecond)
		endImg := motionCopyRGBA(tt.Image())
		if motionRectPixelDiffs(restImg, endImg, info.Bounds) == 0 {
			t.Errorf("shell button %q: hover produced no visual change", name)
		}
		if motionRectPixelDiffs(midImg, endImg, info.Bounds) == 0 {
			t.Errorf("shell button %q: hover had no animated intermediate frame", name)
		}

		tt.PressButton(center, 0, 1)
		if !tt.Animating() {
			t.Errorf("shell button %q: press did not start animation", name)
		}
		tt.MoveTo(ui.Point{X: 2, Y: 2})
		tt.ReleaseButton(ui.Point{X: 2, Y: 2}, 0)
		tt.Advance(300 * time.Millisecond)
	}
}
