package pages

import (
	"image"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func pagesSwitchKnobCentroidX(im *image.RGBA, r ui.Rect) float32 {
	if im == nil {
		return 0
	}
	b := im.Bounds()
	x0, y0 := max(b.Min.X, int(r.X)), max(b.Min.Y, int(r.Y))
	x1, y1 := min(b.Max.X, int(r.X+r.W)), min(b.Max.Y, int(r.Y+r.H))
	var sumX float64
	var count int
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := im.RGBAAt(x, y)
			if c.R >= 245 && c.G >= 245 && c.B >= 245 {
				sumX += float64(x)
				count++
			}
		}
	}
	if count == 0 {
		return 0
	}
	return float32(sumX / float64(count))
}

func TestTraySettingDraftSwitchAnimatesSmoothlyAcrossRebuild(t *testing.T) {
	s := readyState("settings")
	s.minimizeToTray = false
	s.trayUnavailable = false

	tt := animatedReactiveTester(t, s, 640, 260, func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGB(255, 255, 255)), style.Padding(16), style.Gap(8)).Children(func() {
			s.traySettingRows()
		})
	})
	settleAnim(tt, 300*time.Millisecond)

	swLabel := l10n.TR("settings.tray.switch_label")
	swInfo := requireRole(t, tt, ui.RoleSwitch, swLabel)
	rect := swInfo.Bounds
	offX := pagesSwitchKnobCentroidX(tt.Image(), rect)
	if offX <= 0 {
		t.Fatalf("expected visible OFF switch knob centroid inside %+v", rect)
	}

	// Click real minimize-to-tray switch backed by bindSettingDraft; click triggers immediate rebuild.
	p := rect.Center()
	tt.PressButton(p, 0, 1)
	tt.ReleaseButton(p, 0)
	if !s.minimizeToTray {
		t.Fatal("expected click on minimize-to-tray switch to set s.minimizeToTray=true")
	}
	if !tt.Animating() {
		t.Fatal("expected bindSettingDraft switch to animate smoothly across immediate rebuild")
	}
	earlyX := pagesSwitchKnobCentroidX(tt.Image(), rect)

	// Advance mid-flight (~80ms of 200ms) and trigger another concurrent rebuild.
	tt.Advance(64 * time.Millisecond)
	midX := pagesSwitchKnobCentroidX(tt.Image(), rect)
	if !tt.Animating() {
		t.Fatal("expected minimize-to-tray switch to remain animating mid-flight")
	}
	s.updateView(func() { s.refreshing = true })
	tt.Frame()
	midAfterRebuildX := pagesSwitchKnobCentroidX(tt.Image(), rect)

	settleAnim(tt, 240*time.Millisecond)
	onX := pagesSwitchKnobCentroidX(tt.Image(), rect)

	if onX <= offX+10 {
		t.Fatalf("expected ON knob centroid right of OFF: offX=%.2f onX=%.2f", offX, onX)
	}
	if earlyX >= onX-4 {
		t.Fatalf("minimize-to-tray switch snapped to ON immediately on rebuild: offX=%.2f earlyX=%.2f onX=%.2f", offX, earlyX, onX)
	}
	if !(midX > offX+1.5 && midX < onX-1.5) {
		t.Fatalf("expected intermediate knob centroid between OFF and ON: offX=%.2f midX=%.2f onX=%.2f", offX, midX, onX)
	}
	if midAfterRebuildX < midX-1 || midAfterRebuildX > onX {
		t.Fatalf("concurrent rebuild caused switch knob jump: midX=%.2f after=%.2f onX=%.2f", midX, midAfterRebuildX, onX)
	}
	assertNoOwnedWrites(t, tt)
}

func TestTruncatedBenchmarkTaskRowLiveTooltipAndAXDescriptionUpdateLocally(t *testing.T) {
	elapsedText := func(loc string, d time.Duration) string {
		return l10n.Tf(loc, "common.elapsed.running", "duration", formatElapsedDurationFor(loc, d))
	}

	t.Run("narrow_truncated_updates_description_and_text_without_rev_bump", func(t *testing.T) {
		s := readyState("benchmarks")
		var hub *windowSignalHub
		var task core.RunTask
		loc := l10n.CurrentLocale()

		tt := renderThemed(func() {
			hub = activeWindowHub()
			s.attachWindowHub(hub)
			if task.TaskId == "" {
				started := ui.Current().Now().Add(-4 * time.Second).Format(time.RFC3339Nano)
				task = core.RunTask{
					TaskId: "run-trunc-live", State: "running",
					EngineName: "llama-cpp-server-super-long-engine-name",
					ModelName:  "Qwen3-8B", Bundle: ptr("zh-core"), StartedAt: &started,
				}
			}
			ui.Column().Style(style.Width(style.Fill), style.Padding(8)).Children(func() {
				s.renderBenchmarkTaskRowWithLookup(task, sweepRunLookup{})
			})
		}, 270, 180)
		defer tt.Close()
		tt.Frame()
		tt.Frame()

		title := benchmarkTaskTitle(task)
		btn0 := requireRole(t, tt, ui.RoleButton, title)
		initElapsed := elapsedText(loc, 4*time.Second)
		if !strings.Contains(btn0.Description, initElapsed) {
			t.Fatalf("expected truncated narrow row Description to contain initial elapsed %q, got %q", initElapsed, btn0.Description)
		}

		// Hover row long enough to show visual tooltip, then advance clock 3200ms while tooltip is live.
		tt.MoveTo(btn0.Bounds.Center())
		revBefore, hubBefore := s.revSig().Peek(), hub.rev.Peek()
		tt.Advance(3200 * time.Millisecond)
		tt.Frame()

		btn1 := requireRole(t, tt, ui.RoleButton, title)
		wantElapsed7 := elapsedText(loc, 7*time.Second)
		wantElapsed8 := elapsedText(loc, 8*time.Second)
		if strings.Contains(btn1.Description, initElapsed) {
			t.Fatalf("truncated row Description stayed stuck at initial %q after 3200ms: got %q", initElapsed, btn1.Description)
		}
		if !strings.Contains(btn1.Description, wantElapsed7) && !strings.Contains(btn1.Description, wantElapsed8) {
			t.Fatalf("expected truncated row Description to advance to %q or %q, got %q", wantElapsed7, wantElapsed8, btn1.Description)
		}
		allTexts := strings.Join(tt.Texts(), "\n")
		if !strings.Contains(allTexts, wantElapsed7) && !strings.Contains(allTexts, wantElapsed8) {
			t.Fatalf("expected visible row text to advance to %q or %q, texts=%v", wantElapsed7, wantElapsed8, tt.Texts())
		}
		if s.revSig().Peek() != revBefore || hub.rev.Peek() != hubBefore {
			t.Fatalf("live truncated subtitle tick bumped rev: uiRev %d->%d hubRev %d->%d", revBefore, s.revSig().Peek(), hubBefore, hub.rev.Peek())
		}
		assertNoOwnedWrites(t, tt)
	})

	t.Run("wide_untruncated_has_empty_description", func(t *testing.T) {
		s := readyState("benchmarks")
		var hub *windowSignalHub
		var task core.RunTask

		tt := renderThemed(func() {
			hub = activeWindowHub()
			s.attachWindowHub(hub)
			if task.TaskId == "" {
				started := ui.Current().Now().Add(-4 * time.Second).Format(time.RFC3339Nano)
				task = core.RunTask{
					TaskId: "run-wide-live", State: "running",
					EngineName: "llama.cpp", ModelName: "Qwen3-8B",
					Bundle: ptr("zh-core"), StartedAt: &started,
				}
			}
			ui.Column().Style(style.Width(style.Fill), style.Padding(8)).Children(func() {
				s.renderBenchmarkTaskRowWithLookup(task, sweepRunLookup{})
			})
		}, 960, 180)
		defer tt.Close()
		tt.Frame()
		tt.Frame()

		title := benchmarkTaskTitle(task)
		btn0 := requireRole(t, tt, ui.RoleButton, title)
		if btn0.Description != "" {
			t.Fatalf("expected untruncated wide row to have empty Description, got %q", btn0.Description)
		}
		revBefore, hubBefore := s.revSig().Peek(), hub.rev.Peek()
		tt.Advance(3200 * time.Millisecond)
		tt.Frame()
		btn1 := requireRole(t, tt, ui.RoleButton, title)
		if btn1.Description != "" {
			t.Fatalf("expected untruncated wide row Description to stay empty after tick, got %q", btn1.Description)
		}
		if s.revSig().Peek() != revBefore || hub.rev.Peek() != hubBefore {
			t.Fatalf("live wide subtitle tick bumped rev: uiRev %d->%d hubRev %d->%d", revBefore, s.revSig().Peek(), hubBefore, hub.rev.Peek())
		}
		assertNoOwnedWrites(t, tt)
	})

	t.Run("hovered_row_hides_tooltip_when_tick_untruncates_text", func(t *testing.T) {
		s := readyState("benchmarks")
		s.nodes.activeID = core.LocalNodeID
		var hub *windowSignalHub
		var task core.RunTask
		var title string
		colW := ui.NewSignal[float32](900)

		prev := design.MotionInstant()
		defer design.SetMotionInstant(prev)

		tt := ui.NewTesterWith(func() {
			design.SetMotionInstant(false)
			hub = activeWindowHub()
			s.attachWindowHub(hub)
			if task.TaskId == "" {
				// Start at 1m57s so after initial settle it formats "1m 58s" / "1 分 58 秒",
				// and advancing ~2-3s crosses 2m0s ("2m" / "2 分") where the shorter string fits.
				start := ui.Current().Now().Add(-117 * time.Second).Format(time.RFC3339Nano)
				task = core.RunTask{
					TaskId: "live-untrunc", State: "running", Kind: "context_speed", StartedAt: &start,
					ContextSpeed: &core.ContextSpeedTask{
						Model: "Qwen3-8B", Engine: "llama-cpp-prism · b12368", Context: 8192, Stage: "measuring", Completed: 2,
					},
				}
				title = benchmarkTaskTitle(task)
			}
			ui.Themed(studioTheme).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGB(255, 255, 255)), style.Padding(24)).Children(func() {
				ui.DynamicOn(colW.Get, func(w float32) {
					ui.Column().Style(style.Width(w)).Children(func() {
						s.renderBenchmarkTaskRowWithLookup(task, sweepRunLookup{})
					})
				})
			})
		}, 980, 260, ui.TesterOptions{})
		defer tt.Close()
		tt.Frame()
		tt.Frame()

		// Find the narrowest step where the initial 1m57s subtitle just truncates so the test
		// is deterministic across macOS, Linux, and Windows font metrics.
		row := func() ui.AccessInfo { return requireRole(t, tt, ui.RoleButton, title) }
		foundCutoff := false
		for w := float32(900); w >= 220; w -= 6 {
			colW.Set(w)
			tt.Frame()
			if row().Description != "" {
				foundCutoff = true
				break
			}
		}
		if !foundCutoff {
			t.Fatal("failed to find truncation cutoff width for running benchmark row")
		}

		findTooltip := func() (ui.AccessInfo, bool) {
			for _, a := range tt.AccessAll() {
				if a.Role == ui.RoleTooltip {
					return a, true
				}
			}
			return ui.AccessInfo{}, false
		}

		countDarkPixels := func(im *image.RGBA, r ui.Rect) int {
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

		// Hold width fixed, hover row, verify tooltip opens and paints dark background.
		revBefore, hubBefore := s.revSig().Peek(), hub.rev.Peek()
		b := row().Bounds
		tt.MoveTo(ui.Point{X: b.X + 8, Y: b.Y + 12})
		settleAnim(tt, 900*time.Millisecond)

		if row().Description == "" {
			t.Fatal("expected non-empty Description while hovered row is truncated")
		}
		tip0, ok := findTooltip()
		if !ok {
			t.Fatal("expected RoleTooltip to appear while hovered row is truncated")
		}
		if dark := countDarkPixels(tt.Image(), tip0.Bounds); dark < 50 {
			t.Fatalf("expected dark tooltip surface inside %v, got %d pixels", tip0.Bounds, dark)
		}

		// Natural elapsed tick crosses 2m0s (~120s) without moving pointer or resizing:
		// shorter subtitle now fits, so Description clears AND visible tooltip pill disappears.
		settleAnim(tt, 2600*time.Millisecond)
		if desc := row().Description; desc != "" {
			t.Fatalf("expected Description to clear when 2m subtitle fits, got %q", desc)
		}
		if tip1, still := findTooltip(); still {
			t.Fatalf("empty tooltip remained visible after subtitle stopped truncating: %+v", tip1)
		}
		if dark := countDarkPixels(tt.Image(), tip0.Bounds); dark != 0 {
			t.Fatalf("dark empty tooltip pill remained painted inside %v after untruncation: darkPixels=%d", tip0.Bounds, dark)
		}
		if s.revSig().Peek() != revBefore || hub.rev.Peek() != hubBefore {
			t.Fatalf("untruncation tick bumped rev: uiRev %d->%d hubRev %d->%d", revBefore, s.revSig().Peek(), hubBefore, hub.rev.Peek())
		}
		assertNoOwnedWrites(t, tt)
	})
}

func TestSearchableSelectRestoresUncommittedQueryOnTrueUnmount(t *testing.T) {
	s := readyState("dashboard")
	selected := "101 · llama-server"
	showField := true
	options := []string{"101 · llama-server", "202 · vllm-serve", "303 · mlx-lm"}

	tt := animatedReactiveTester(t, s, 640, 420, func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() {
			if showField {
				searchableSelectField(&selected, searchableSelectSpec{
					Name: "Manual Process", Placeholder: "Filter processes", EmptyFormat: "No match: %s", Options: options,
				})
			} else {
				ui.Text("Alternate View")
			}
		})
	})
	settleAnim(tt, 300*time.Millisecond)

	// Focus input and type an uncommitted filter query without selecting.
	click(t, tt, "Manual Process")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	tt.Type("vllm")
	settleAnim(tt, 300*time.Millisecond)
	if info, ok := tt.AccessByRole(ui.RoleComboBox, "Manual Process"); !ok || info.Value != "vllm" {
		t.Fatalf("expected typed uncommitted query vllm, got value=%q ok=%t", info.Value, ok)
	}

	// (a) Normal revSig rebuild preserves typed uncommitted query "vllm".
	triggerRebuildStep(s, tt, func() { s.refreshing = true })
	if info, ok := tt.AccessByRole(ui.RoleComboBox, "Manual Process"); !ok || info.Value != "vllm" {
		t.Fatalf("normal rebuild lost typed uncommitted query: value=%q ok=%t", info.Value, ok)
	}
	assertNoOwnedWrites(t, tt)

	// (b) True unmount (switching away without blurring) restores query to lastSelected on return.
	s.updateView(func() { showField = false })
	tt.Frame()
	tt.Frame()
	requireTexts(t, tt, "Alternate View")

	s.updateView(func() { showField = true })
	tt.Frame()
	tt.Frame()
	if info, ok := tt.AccessByRole(ui.RoleComboBox, "Manual Process"); !ok || info.Value != "101 · llama-server" {
		t.Fatalf("true unmount did not restore uncommitted query to lastSelected: value=%q ok=%t", info.Value, ok)
	}
	if _, open := tt.Find("202 · vllm-serve"); open {
		t.Fatal("remounting after true unmount should not reopen popup")
	}
	assertNoOwnedWrites(t, tt)
}
