package pages

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestReactiveSectionDefersAsyncUpdateDuringPointerPress(t *testing.T) {
	s := readyState("reports")
	clicked := 0
	bgStatus := "before"

	tt := ui.NewTester(s.reactiveSection(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
			ui.Text(bgStatus)
			ui.Button("Open Report").Style(style.Width(160), style.Height(36)).OnClick(func() {
				clicked++
				s.notify()
			})
		})
	}), 400, 200)
	defer tt.Close()

	s.updateWindow = func(fn func()) { fn() }
	tt.Frame()

	btn, ok := tt.Find("Open Report")
	if !ok {
		t.Fatal("expected Open Report button to be laid out")
	}
	center := ui.Point{X: btn.X + btn.W/2, Y: btn.Y + btn.H/2}

	// Simulate PointerDown -> background refresh arriving mid-click -> PointerUp.
	tt.Press(center, 0)
	s.updateView(func() {
		bgStatus = "after-bg-refresh"
	})
	tt.Frame()
	tt.Release(center)
	tt.Frame()

	if clicked != 1 {
		t.Fatalf("expected click to fire despite mid-press background update, got clicked=%d", clicked)
	}
	if !tt.HasText("after-bg-refresh") {
		t.Fatalf("expected deferred background state to render after click flush, texts=%v", tt.Texts())
	}
}

func TestReactiveSectionFlushesDeferredAsyncUpdateWhenPressEndsWithoutClick(t *testing.T) {
	s := readyState("reports")
	bgStatus := "before"

	tt := ui.NewTester(s.reactiveSection(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
			ui.Text(bgStatus)
			ui.Box().Style(style.Width(160), style.Height(36))
		})
	}), 400, 200)
	defer tt.Close()

	s.updateWindow = func(fn func()) { fn() }
	tt.Frame()

	// Press empty area (no OnClick fires on release).
	tt.Press(ui.Point{X: 300, Y: 150}, 0)
	s.updateView(func() {
		bgStatus = "flushed-after-timeout"
	})
	tt.Release(ui.Point{X: 300, Y: 150})
	tt.Advance(350 * time.Millisecond)
	tt.Frame()

	if !tt.HasText("flushed-after-timeout") {
		t.Fatalf("expected deferred background update to flush after press hold timeout, texts=%v", tt.Texts())
	}
}

func TestCopyToClipboardFlushesToastWithoutManualNotify(t *testing.T) {
	s := readyState("settings")
	tt := renderThemed(func() {
		s.reactiveSection(func() {
			s.flushToasts()
			studioToasts()
			ui.Button("Copy Info").Style(style.Width(140), style.Height(36)).OnClick(func() {
				s.copyToClipboard("v1.0.0", "Copied version info", "Copy failed", nil)
			})
		})()
	}, 640, 320)
	defer tt.Close()
	settleFrames(tt)

	if err := tt.Click("Copy Info"); err != nil {
		t.Fatalf("expected Copy Info button to be clickable: %v", err)
	}
	settleFrames(tt)
	if !tt.HasText("Copied version info") {
		t.Fatalf("expected toast text after async clipboard write, texts=%v", tt.Texts())
	}
}

func TestSpotlightCompactSizeColumnFitsThreeDigitMiB(t *testing.T) {
	var colW, sample400, sample100 float32
	tt := renderThemed(func() {
		sz := tokens().Type.Caption
		colW = tabularSampleWidth("999.99 MiB", sz, 400)
		sample400 = cachedMeasureTextWidth("400.54 MiB", sz, 400, true)
		sample100 = cachedMeasureTextWidth("100.57 MiB", sz, 400, true)
	}, 400, 120)
	defer tt.Close()
	tt.Frame()

	if colW < sample400 || colW < sample100 {
		t.Fatalf("expected spotlight size column width (%.2f) >= 400.54 MiB (%.2f) and 100.57 MiB (%.2f)", colW, sample400, sample100)
	}
}
