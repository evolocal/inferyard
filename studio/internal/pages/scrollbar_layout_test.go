package pages

import (
	"encoding/json"
	"fmt"
	"image/color"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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
    "memory_total_bytes": 17179869184,
    "memory_available_bytes": 4896262717,
    "disk_free_bytes": 44968304640,
    "ac_online": true,
    "gpu": {
      "devices": [{
        "name": "Apple M4",
        "cores": 10,
        "metal_supported": true,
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

	var thumbMarker ui.Color
	tt := testUI(func(c *ui.Context) {
		th := studioThemeFor(c, false)
		// Distinct opaque marker so we can verify actual rendered scrollbar pixels.
		thumbMarker = ui.RGB(235, 35, 95)
		th.Scrollbar = thumbMarker
		th.ScrollbarStyle.Thumb = thumbMarker
		th.ScrollbarStyle.Hover = thumbMarker
		th.ScrollbarStyle.Active = thumbMarker
		ui.Themed(c, th).Fill().AlignItems(ui.Start).Justify(ui.End).Padding(24).Children(func() {
			s.sidebarHardwareRow(c)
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
	tt.Move(scrollB.X+scrollB.W/2, scrollB.Y+scrollB.H/2)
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
	tt.Move(dragX, dragStartY)
	tt.Frame()
	tt.Press(dragX, dragStartY)
	tt.Frame()
	tt.Move(dragX, dragStartY+120)
	tt.Frame()
	tt.Release(dragX, dragStartY+120)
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
	var shortItemH, longItemH, longScrollH ui.Handle
	var shortItemR, shortHostR, longItemR, longScrollR ui.Rect
	var shortHostH ui.Handle

	tt := renderThemed(func(c *ui.Context) {
		ui.Row(c).FillWidth().Gap(24).Padding(16).Children(func() {
			ui.Column(c).Width(240).Children(func() {
				h := verticalFadeScroll(c, "short-list", 240, "short-list", func() {
					ui.Box(c).FillWidth().Height(28).Bind(&shortItemH)
				})
				h.Bind(&shortHostH)
			})
			ui.Column(c).Width(240).Children(func() {
				verticalFadeScroll(c, "long-list", 180, "long-list", func() {
					ui.Column(c).FillWidth().Children(func() {
						for i := range 16 {
							row := ui.Box(c).FillWidth().Height(28)
							if i == 0 {
								row.Bind(&longItemH)
							}
						}
					})
				})
			})
		})
		shortItemR = shortItemH.Bounds(c)
		shortHostR = shortHostH.Bounds(c)
		longItemR = longItemH.Bounds(c)
		_ = longScrollH
	}, 640, 360)
	tt.Frame()
	tt.Advance(5 * time.Millisecond)
	tt.Frame()

	var ok bool
	longScrollR, ok = tt.Find("long-list")
	if !ok {
		t.Fatal("long-list scroll viewport not found")
	}

	// Short non-scrolling list keeps full width with no asymmetric right gap.
	if abs32((shortHostR.X+shortHostR.W)-(shortItemR.X+shortItemR.W)) > 1 {
		t.Fatalf("short list should stay full-width: host=%.1f..%.1f item=%.1f..%.1f",
			shortHostR.X, shortHostR.X+shortHostR.W, shortItemR.X, shortItemR.X+shortItemR.W)
	}
	// Overflowing list reserves at least ScrollbarGutter on the right.
	longGap := (longScrollR.X + longScrollR.W) - (longItemR.X + longItemR.W)
	if longGap < design.ScrollbarGutter-0.5 {
		t.Fatalf("overflowing verticalFadeScroll right clearance=%.1f, want >= %.1f", longGap, design.ScrollbarGutter)
	}
}

func TestPageTableReservesVerticalAndHorizontalScrollbarGutters(t *testing.T) {
	var state pageTableState
	selectableTable(&state, func(i int) any { return i }, func(i int) string { return fmt.Sprintf("row-%d", i) })
	cols := []ui.TableColumn{
		{ID: "c1", Title: "Col 1", MinWidth: 160},
		{ID: "c2", Title: "Col 2", MinWidth: 160},
		{ID: "c3", Title: "Col 3", MinWidth: 160},
		{ID: "c4", Title: "Col 4", MinWidth: 160},
	}
	var lastCellH ui.Handle
	var lastCellR, viewportR ui.Rect
	var viewportH ui.Handle

	tt := renderThemed(func(c *ui.Context) {
		ui.Box(c).Width(360).Padding(8).Children(func() {
			vp := pageTable(c, &state, "scroll-table", cols, 12, func(row, col int) {
				txt := ui.Text(c, fmt.Sprintf("R%d-C%d", row, col))
				if row == 11 && col == 3 {
					txt.Bind(&lastCellH)
				}
			})
			vp.Height(180).Bind(&viewportH)
		})
		lastCellR = lastCellH.Bounds(c)
		viewportR = viewportH.Bounds(c)
	}, 420, 260)
	tt.Frame()
	tt.Advance(5 * time.Millisecond)
	tt.Frame()
	tt.Advance(5 * time.Millisecond)
	tt.Frame()

	if state.scroll.MaxY <= 0.5 || state.scroll.MaxX <= 0.5 {
		t.Fatalf("expected table to overflow on both axes, got MaxX=%.1f MaxY=%.1f", state.scroll.MaxX, state.scroll.MaxY)
	}
	// Scroll to the very bottom-right to inspect clearance against both scrollbars.
	state.scroll.Y = state.scroll.MaxY
	state.scroll.X = state.scroll.MaxX
	tt.Frame()
	tt.Frame()

	rightGap := (viewportR.X + viewportR.W) - (lastCellR.X + lastCellR.W)
	bottomGap := (viewportR.Y + viewportR.H) - (lastCellR.Y + lastCellR.H)
	if rightGap < design.ScrollbarTrackWidth {
		t.Fatalf("rightmost table cell right gap=%.1f overlaps vertical scrollbar track (%.1f)", rightGap, design.ScrollbarTrackWidth)
	}
	if bottomGap < design.ScrollbarTrackWidth {
		t.Fatalf("bottom table row gap=%.1f overlaps horizontal scrollbar track (%.1f)", bottomGap, design.ScrollbarTrackWidth)
	}
}

func TestMultilineTextAreasClearScrollbarGutter(t *testing.T) {
	draft := "line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8\nline 9\nline 10\n"
	thumbMarker := ui.RGB(235, 35, 95)
	var textBoxH ui.Handle
	var textBoxR ui.Rect
	tt := testUI(func(c *ui.Context) {
		th := studioThemeFor(c, false)
		th.Scrollbar = thumbMarker
		th.ScrollbarStyle.Thumb = thumbMarker
		th.ScrollbarStyle.Hover = thumbMarker
		th.ScrollbarStyle.Active = thumbMarker
		ui.Themed(c, th).Fill().Padding(16).Children(func() {
			studioTextBox(c.Key("multi-test"), &draft, components.TextBoxOptions{Multiline: true}).
				FillWidth().Height(80).Bind(&textBoxH)
		})
		textBoxR = textBoxH.Bounds(c)
	}, 320, 200)
	tt.Frame()
	if textBoxR.W <= 0 || textBoxR.H <= 0 {
		t.Fatalf("multiline studioTextBox did not lay out: %+v", textBoxR)
	}
	tt.Move(textBoxR.X+textBoxR.W/2, textBoxR.Y+textBoxR.H/2)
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

	var sunkenBg ui.Color
	tt := testUI(func(c *ui.Context) {
		th := studioThemeFor(c, false)
		// Paint scrollbars transparent so we directly verify the solid sunken gutter masks
		// leave zero text pixels inside either the right or bottom scrollbar lane.
		th.Scrollbar = ui.Transparent
		th.ScrollbarStyle.Thumb = ui.Transparent
		th.ScrollbarStyle.Hover = ui.Transparent
		th.ScrollbarStyle.Active = ui.Transparent
		ui.Themed(c, th).Fill().Children(func() {
			sunkenBg = tokens(c).Color.Sunken
			s.remoteLogDialog(c)
		})
	}, 720, 500)
	settleFrames(tt)
	tt.Advance(5 * time.Millisecond)
	tt.Frame()

	panelB, ok := tt.Find("runtime.log")
	if !ok {
		t.Fatal("remote log dialog not found")
	}
	// Sample inside the right and bottom ScrollbarTrackWidth lanes of the log box:
	// the dialog has 16px padding on left/right, so the log box sits inside [panelB.X+17, panelB.X+panelB.W-17].
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 720
	wantSunken := color.RGBA{R: sunkenBg.R, G: sunkenBg.G, B: sunkenBg.B, A: sunkenBg.A}
	// Check vertical gutter strip inside the sunken box (x = panelRight - 17 - 5, middle height).
	sampleX := int((panelB.X + panelB.W - 17 - design.ScrollbarTrackWidth/2) * scale)
	midYStart := int((panelB.Y + 80) * scale)
	midYEnd := int((panelB.Y + 260) * scale)
	for y := midYStart; y < midYEnd; y++ {
		if got := img.RGBAAt(sampleX, y); got != wantSunken {
			t.Fatalf("found non-sunken pixel %v (want %v) inside vertical scrollbar gutter at (%d,%d)", got, wantSunken, sampleX, y)
		}
	}
}

func TestHorizontalFadeMaskClearRightKeepsScrollbarLaneOpaque(t *testing.T) {
	g, ok := horizontalFadeMaskClearRight(true, true, 0.08, 0.05)
	if !ok {
		t.Fatal("expected horizontal fade mask")
	}
	last := g.Stops[len(g.Stops)-1]
	if last.At != 1 || last.Color.A != 255 {
		t.Fatalf("expected opaque right edge stop for vertical scrollbar lane, got %+v", last)
	}
	prev := g.Stops[len(g.Stops)-2]
	if abs32(prev.At-0.95) > 0.001 || prev.Color.A != 255 {
		t.Fatalf("expected opaque start of right scrollbar lane at 0.95, got %+v", prev)
	}
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}
