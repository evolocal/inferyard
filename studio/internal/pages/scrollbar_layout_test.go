package pages

import (
	"encoding/json"
	"fmt"
	"image/color"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

const testHardwarePopoverSnapshot = `{
  "hardware": {
    "platform": "Darwin",
    "architecture": "arm64",
    "apple_silicon": true,
    "cpu_model": "Apple M4",
    "logical_cpus": 10,
    "physical_cpus": 10,
    "cpu_features": {
      "avx2": true,
      "avx512": true
    },
    "memory_total_bytes": 17179869184,
    "memory_available_bytes": 4896262717,
    "disk_free_bytes": 44968304640,
    "ac_online": true,
    "gpu": {
      "devices": [{
        "name": "Apple M4 Integrated 10-Core Graphics Engine",
        "cores": 10,
        "metal_supported": true,
        "driver_version": "Metal 3.2 Firmware 24.4.0.1024",
        "memory_kind": "shared_host"
      }]
    }
  },
  "process_interference": {
    "total_matched": 5,
    "processes": [
      {"name": "Microsoft Edge", "pids": [101], "rss_bytes": 1782411264, "reasons": ["high_memory"], "closable": true, "targets": [{"pid": 101}]},
      {"name": "Lody Nightly", "pids": [102], "rss_bytes": 1105954078, "reasons": ["high_memory"], "closable": true, "targets": [{"pid": 102}]},
      {"name": "Grok Bot", "pids": [103], "rss_bytes": 858783744, "reasons": ["high_memory"], "closable": true, "targets": [{"pid": 103}]},
      {"name": "Helper A", "pids": [104], "rss_bytes": 620000000, "reasons": ["high_memory"]},
      {"name": "Helper B", "pids": [105], "rss_bytes": 510000000, "reasons": ["high_memory"]}
    ]
  }
}`

func TestHardwarePopoverScrollbarClearsRefreshButtonAndDrags(t *testing.T) {
	s := readyState("overview")
	s.device.Snapshot = json.RawMessage(testHardwarePopoverSnapshot)
	s.libraryHwExpanded = true

	var thumbMarker style.Color
	tt := testUI(func() {
		th := studioThemeFor(false)
		// Distinct opaque marker so we can verify actual rendered scrollbar pixels.
		thumbMarker = style.RGB(235, 35, 95)
		th.Scrollbar = thumbMarker
		th.ScrollbarStyle.Thumb = thumbMarker
		th.ScrollbarStyle.Hover = thumbMarker
		th.ScrollbarStyle.Active = thumbMarker
		ui.Themed(th).Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Start), style.Justify(style.End), style.Padding(24)).Children(func() {
			s.sidebarHardwareRow()
		})
	}, 960, 720)
	settleFrames(tt)

	panelB, ok := tt.Find(l10n.TRf("shell.header.status_panel_label", "label", l10n.TR("library.hw.title")+" · Apple M4 · 16.00 GiB"))
	if !ok {
		t.Fatal("hardware popover panel not found")
	}
	btnB, ok := tt.Find(l10n.TR("device.action.refresh"))
	if !ok {
		t.Fatal("hardware popover refresh button not found")
	}
	scrollB, ok := tt.Find(l10n.TR("library.hw.title"))
	if !ok {
		t.Fatal("hardware popover scroll viewport not found")
	}

	// Hover over the scroll viewport so MyGo renders the overlay scrollbar.
	tt.MoveTo(ui.Point{X: scrollB.X + scrollB.W/2, Y: scrollB.Y + scrollB.H/2})
	tt.Frame()

	trackLeft := scrollB.X + scrollB.W - design.ScrollbarTrackWidth
	btnRight := btnB.X + btnB.W
	if btnRight > trackLeft-2 {
		t.Fatalf("refresh button right %.1f overlaps scrollbar track left %.1f (scroll=%.1f..%.1f, panel=%.1f..%.1f)",
			btnRight, trackLeft, scrollB.X, scrollB.X+scrollB.W, panelB.X, panelB.X+panelB.W)
	}
	if scrollB.X+scrollB.W > panelB.X+panelB.W {
		t.Fatalf("scroll container right %.1f exceeds popover right %.1f", scrollB.X+scrollB.W, panelB.X+panelB.W)
	}

	// Verify rendered pixels: zero scrollbar pixels inside the refresh button, and
	// scrollbar pixels present in the outer right margin gutter.
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 960
	wantRGBA := color.RGBA{R: thumbMarker.R, G: thumbMarker.G, B: thumbMarker.B, A: thumbMarker.A}
	for y := int(btnB.Y * scale); y < int((btnB.Y+btnB.H)*scale); y++ {
		for x := int(btnB.X * scale); x < int((btnB.X+btnB.W)*scale); x++ {
			if img.RGBAAt(x, y) == wantRGBA {
				t.Fatalf("scrollbar pixel painted over refresh button at (%d,%d) [btn=%+v scroll=%+v]", x, y, btnB, scrollB)
			}
		}
	}
	foundGutterThumb := false
	gutterStartX := int((trackLeft) * scale)
	gutterEndX := int((scrollB.X + scrollB.W) * scale)
	for y := int((scrollB.Y + 4) * scale); y < int((scrollB.Y+scrollB.H-4)*scale) && !foundGutterThumb; y++ {
		for x := gutterStartX; x < gutterEndX; x++ {
			if img.RGBAAt(x, y) == wantRGBA {
				foundGutterThumb = true
				break
			}
		}
	}
	if !foundGutterThumb {
		t.Fatalf("expected scrollbar thumb painted inside right margin gutter x=[%.1f..%.1f]", trackLeft, scrollB.X+scrollB.W)
	}

	// Drag the scrollbar thumb inside the bled right gutter and confirm content actually scrolls.
	gpuBefore, ok := tt.Find("GPU")
	if !ok {
		t.Fatal("GPU label not found before scroll drag")
	}
	dragX := scrollB.X + scrollB.W - design.ScrollbarTrackWidth/2
	dragStartY := scrollB.Y + 24
	tt.MoveTo(ui.Point{X: dragX, Y: dragStartY})
	tt.Frame()
	tt.Press(ui.Point{X: dragX, Y: dragStartY}, 0)
	tt.Frame()
	tt.MoveTo(ui.Point{X: dragX, Y: dragStartY + 120})
	tt.Frame()
	tt.Release(ui.Point{X: dragX, Y: dragStartY + 120})
	tt.Frame()
	gpuAfter, ok := tt.Find("GPU")
	if !ok {
		t.Fatal("GPU label not found after scroll drag")
	}
	if gpuAfter.Y >= gpuBefore.Y-40 {
		t.Fatalf("dragging bled scrollbar did not scroll content: gpuBeforeY=%.1f gpuAfterY=%.1f", gpuBefore.Y, gpuAfter.Y)
	}
}

func TestVerticalFadeScrollWithoutBleedReservesRightGutterOnOverflow(t *testing.T) {
	var shortItemEl, longItemEl, shortHostEl ui.Element

	tt := renderThemed(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(24), style.Padding(16)).Children(func() {
			ui.Column().Style(style.Width(240)).Children(func() {
				h := verticalFadeScroll("short-list", 240, "short-list", func() {
					ui.Box().Style(style.Width(style.Fill), style.Height(28)).Ref(&shortItemEl)
				})
				h.Ref(&shortHostEl)
			})
			ui.Column().Style(style.Width(240)).Children(func() {
				verticalFadeScroll("long-list", 180, "long-list", func() {
					ui.Column().Style(style.Width(style.Fill)).Children(func() {
						for i := range 16 {
							row := ui.Box().Style(style.Width(style.Fill), style.Height(28))
							if i == 0 {
								row.Ref(&longItemEl)
							}
						}
					})
				})
			})
		})
	}, 640, 360)
	tt.Frame()
	tt.Advance(5 * time.Millisecond)
	tt.Frame()

	shortItemR := shortItemEl.Bounds()
	shortHostR := shortHostEl.Bounds()
	longItemR := longItemEl.Bounds()
	longScrollR, ok := tt.Find("long-list")
	if !ok {
		t.Fatal("long-list scroll viewport not found")
	}

	// Both short and overflowing non-bleeding lists reserve a consistent right gutter
	// so options and trailing checkmarks never shift horizontally by 12px on Frame 1 or search filtering.
	shortGap := (shortHostR.X + shortHostR.W) - (shortItemR.X + shortItemR.W)
	if shortGap < design.ScrollbarGutter-0.5 {
		t.Fatalf("short verticalFadeScroll right clearance=%.1f, want >= %.1f for stable lane", shortGap, design.ScrollbarGutter)
	}
	longGap := (longScrollR.X + longScrollR.W) - (longItemR.X + longItemR.W)
	if longGap < design.ScrollbarGutter-0.5 {
		t.Fatalf("overflowing verticalFadeScroll right clearance=%.1f, want >= %.1f", longGap, design.ScrollbarGutter)
	}
	if abs32(shortGap-longGap) > 1 {
		t.Fatalf("verticalFadeScroll width jumped across overflow boundary: shortGap=%.1f longGap=%.1f", shortGap, longGap)
	}
}

func TestMultilineTextAreasClearScrollbarGutter(t *testing.T) {
	draft := "line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8\nline 9\nline 10\n"
	thumbMarker := style.RGB(235, 35, 95)
	var textBoxEl ui.Element
	tt := testUI(func() {
		th := studioThemeFor(false)
		th.Scrollbar = thumbMarker
		th.ScrollbarStyle.Thumb = thumbMarker
		th.ScrollbarStyle.Hover = thumbMarker
		th.ScrollbarStyle.Active = thumbMarker
		ui.Themed(th).Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16)).Children(func() {
			studioTextBox(&draft, design.TextBoxOptions{Multiline: true}).
				Style(style.Width(style.Fill), style.Height(80)).Ref(&textBoxEl)
		})
	}, 320, 200)
	tt.Frame()
	textBoxR := textBoxEl.Bounds()
	if textBoxR.W <= 0 || textBoxR.H <= 0 {
		t.Fatalf("multiline studioTextBox did not lay out: %+v", textBoxR)
	}
	tt.MoveTo(ui.Point{X: textBoxR.X + textBoxR.W/2, Y: textBoxR.Y + textBoxR.H/2})
	tt.Frame()
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 320
	wantRGBA := color.RGBA{R: thumbMarker.R, G: thumbMarker.G, B: thumbMarker.B, A: thumbMarker.A}
	// Scrollbar pixels must stay inside the rightmost ScrollbarGutter lane, never entering the text area.
	textAreaRight := int((textBoxR.X + textBoxR.W - design.ScrollbarGutter) * scale)
	for y := int((textBoxR.Y + 2) * scale); y < int((textBoxR.Y+textBoxR.H-2)*scale); y++ {
		for x := int((textBoxR.X + 2) * scale); x < textAreaRight; x++ {
			if img.RGBAAt(x, y) == wantRGBA {
				t.Fatalf("multiline TextArea scrollbar pixel painted inside text area at (%d,%d)", x, y)
			}
		}
	}
}

func TestScrollBothLogMasksContentBehindBothScrollbars(t *testing.T) {
	s := readyState("nodes")
	s.nodes.logOpen = true
	s.nodes.logTitle = "runtime.log"
	var b strings.Builder
	for i := range 35 {
		fmt.Fprintf(&b, "2026-12-14T17:10:%02dZ INFO [llama-server] slot=%d kv_cache_allocated=4096MiB endpoint=http://127.0.0.1:8081/v1/chat/completions\n", i%60, i)
	}
	s.nodes.logText = b.String()

	var sunkenBg style.Color
	tt := testUI(func() {
		th := studioThemeFor(false)
		// Paint scrollbars transparent so we directly verify the solid sunken gutter masks
		// leave zero text pixels inside either the right or bottom scrollbar lane.
		th.Scrollbar = style.Transparent
		th.ScrollbarStyle.Thumb = style.Transparent
		th.ScrollbarStyle.Hover = style.Transparent
		th.ScrollbarStyle.Active = style.Transparent
		ui.Themed(th).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			sunkenBg = design.TokensOf().Color.Sunken
			s.remoteLogDialog()
		})
	}, 720, 500)
	settleFrames(tt)
	tt.Advance(5 * time.Millisecond)
	tt.Frame()

	panelB, ok := tt.Find("runtime.log")
	if !ok {
		t.Fatal("remote log dialog not found")
	}
	// Sample inside BOTH the right and bottom ScrollbarGutter lanes of the sunken log box:
	// the dialog has 16px padding + 1px border, and the sunken box has a 1px border.
	// Confirm zero text pixels bleed into either the vertical OR horizontal scrollbar lane.
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 720
	wantSunken := color.RGBA{R: sunkenBg.R, G: sunkenBg.G, B: sunkenBg.B, A: sunkenBg.A}
	// Find actual vertical span of the sunken box by scanning vertically near the left margin.
	probeX := int((panelB.X + 24) * scale)
	sunkenTop, sunkenBot := -1, -1
	for y := int(panelB.Y * scale); y < int((panelB.Y+panelB.H)*scale); y++ {
		if img.RGBAAt(probeX, y) == wantSunken {
			if sunkenTop < 0 {
				sunkenTop = y
			}
			sunkenBot = y
		}
	}
	if sunkenTop < 0 || sunkenBot-sunkenTop < int(120*scale) {
		t.Fatalf("could not locate sunken log box vertical bounds: top=%d bot=%d", sunkenTop, sunkenBot)
	}
	// Verify text actually overflows horizontally & vertically (non-sunken text pixels right before
	// both gutter boundaries), while both 12 DIP scrollbar lanes remain 100% pure sunken background.
	boxRight := panelB.X + panelB.W - 18
	hasRightOverflowText := false
	beforeRightX := int((boxRight - design.ScrollbarGutter - 6) * scale)
	for y := sunkenTop + int(16*scale); y < sunkenBot-int(20*scale); y++ {
		if img.RGBAAt(beforeRightX, y) != wantSunken {
			hasRightOverflowText = true
			break
		}
	}
	if !hasRightOverflowText {
		t.Fatal("expected log text to overflow horizontally up to the right scrollbar lane")
	}
	hasBottomOverflowText := false
	leftStart := int((panelB.X + 24) * scale)
	rightEnd := int((boxRight - 4) * scale)
	for y := sunkenBot - int((design.ScrollbarGutter+18)*scale); y < sunkenBot-int((design.ScrollbarGutter+2)*scale) && !hasBottomOverflowText; y++ {
		for x := leftStart; x < rightEnd-int(16*scale); x++ {
			if img.RGBAAt(x, y) != wantSunken {
				hasBottomOverflowText = true
				break
			}
		}
	}
	if !hasBottomOverflowText {
		t.Fatal("expected log text to overflow vertically down to the bottom scrollbar lane")
	}
	sampleRightX := int((boxRight - design.ScrollbarTrackWidth/2) * scale)
	for y := sunkenTop + int(6*scale); y < sunkenBot-int(6*scale); y++ {
		if got := img.RGBAAt(sampleRightX, y); got != wantSunken {
			t.Fatalf("found non-sunken pixel %v (want %v) inside vertical scrollbar lane at (%d,%d)", got, wantSunken, sampleRightX, y)
		}
	}
	sampleBottomY := sunkenBot - int((design.ScrollbarTrackWidth/2)*scale)
	for x := leftStart; x < rightEnd; x++ {
		if got := img.RGBAAt(x, sampleBottomY); got != wantSunken {
			t.Fatalf("found non-sunken pixel %v (want %v) inside horizontal scrollbar lane at (%d,%d)", got, wantSunken, x, sampleBottomY)
		}
	}
}
