package pages

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func TestLiveElapsedSignalHandlesNilContextInvalidTimestampAndTicksLocally(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 10, 0, time.UTC)
	started := now.Add(-5 * time.Second).Format(time.RFC3339Nano)
	fmtSec := func(d time.Duration) string { return fmt.Sprintf("elapsed:%ds", int(d/time.Second)) }

	if sig, init := liveElapsedSignal(nil, "not-a-timestamp", fmtSec, func() time.Time { return now }); sig != nil || init != "" {
		t.Fatalf("invalid timestamp returned sig=%v init=%q, want nil/empty", sig, init)
	}
	if sig, init := liveElapsedSignal(nil, started, fmtSec, func() time.Time { return now }); sig != nil || init != "elapsed:5s" {
		t.Fatalf("nil context returned sig=%v init=%q, want nil/elapsed:5s", sig, init)
	}

	s := readyState("overview")
	var hub *windowSignalHub
	tt := renderThemed(func() {
		hub = activeWindowHub()
		s.attachWindowHub(hub)
		startStr := ui.Current().Now().Add(-2 * time.Second).Format(time.RFC3339Nano)
		renderLiveElapsedText(startStr, fmtSec, nil)
	}, 400, 120)
	defer tt.Close()
	tt.Frame()

	requireTexts(t, tt, "elapsed:2s")
	hubRevBefore := hub.rev.Peek()
	uiRevBefore := s.revSig().Peek()

	tt.Advance(2100 * time.Millisecond)
	tt.Frame()
	requireTexts(t, tt, "elapsed:4s")
	if got := hub.rev.Peek(); got != hubRevBefore {
		t.Fatalf("liveElapsedSignal bumped hub.rev: %d -> %d", hubRevBefore, got)
	}
	if got := s.revSig().Peek(); got != uiRevBefore {
		t.Fatalf("liveElapsedSignal bumped uiRev: %d -> %d", uiRevBefore, got)
	}
	if got := tt.OwnedWrites(); len(got) != 0 {
		t.Fatalf("expected OwnedWrites == 0, got %v", got)
	}
}

func TestLocalizedTimersDoNotTriggerGlobalRebuilds(t *testing.T) {
	t.Run("polystrata_elapsed_only", func(t *testing.T) {
		s := readyState("downloads")
		step, stepTotal := 2, len(core.VenvEngineUpdateStages)
		overall := 45.0
		var hub *windowSignalHub
		tt := renderThemed(func() {
			hub = activeWindowHub()
			s.attachWindowHub(hub)
			if len(s.downloads) == 0 {
				s.downloads = []core.DownloadTask{{
					TaskId: "upd-local-1", Kind: "engine_update", DisplayName: "oMLX · upgrade",
					OutName: "omlx", State: "downloading", Stage: "installing_packages",
					Step: &step, StepTotal: &stepTotal, OverallPercent: &overall,
					StartedAt: ui.Current().Now().Add(-3 * time.Second).Format(time.RFC3339Nano),
				}}
			}
			s.polystrataDownloadTaskCard(s.downloads[0])
		}, 960, 400)
		defer tt.Close()
		tt.Frame()

		hubBefore, uiBefore := hub.rev.Peek(), s.revSig().Peek()
		tt.Advance(2200 * time.Millisecond)
		tt.Frame()
		if hub.rev.Peek() != hubBefore || s.revSig().Peek() != uiBefore {
			t.Fatalf("polystrata elapsed tick rebuilt view: hub %d->%d ui %d->%d", hubBefore, hub.rev.Peek(), uiBefore, s.revSig().Peek())
		}
		if got := tt.OwnedWrites(); len(got) != 0 {
			t.Fatalf("expected OwnedWrites == 0, got %v", got)
		}
	})

	t.Run("benchmark_task_and_sweep_list_rows", func(t *testing.T) {
		s := readyState("benchmarks")
		var hub *windowSignalHub
		var task core.RunTask
		var rec core.SweepRecord
		tt := renderThemed(func() {
			hub = activeWindowHub()
			s.attachWindowHub(hub)
			if task.TaskId == "" {
				started := ui.Current().Now().Add(-4 * time.Second).Format(time.RFC3339Nano)
				task = core.RunTask{
					TaskId: "run-live-local", State: "running", EngineName: "llama.cpp",
					ModelName: "Qwen3-8B", Bundle: ptr("zh-core"), StartedAt: &started,
				}
				rec = core.SweepRecord{
					ID: "sw-live-local", State: core.SweepStateRunning, CreatedAt: started,
					Base: core.StandaloneStartRequest{Engine: "llama.cpp", Model: "Qwen3-8B"},
					Items: []core.SweepItem{{
						SweepPlanItem: core.SweepPlanItem{Index: 0, Status: core.SweepItemRunning},
						TaskID:        task.TaskId,
					}},
				}
			}
			ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				s.renderBenchmarkTaskRowWithLookup(task, sweepRunLookup{})
				s.renderSweepListRowWithTask(rec, &task)
				s.activeRunElapsedStrip(&task, "1/5", 0.2, true)
				s.detailProgressCard(&core.RunTaskDetail{Task: task})
			})
		}, 960, 720)
		defer tt.Close()
		tt.Frame()

		hubBefore, uiBefore := hub.rev.Peek(), s.revSig().Peek()
		tt.Advance(2200 * time.Millisecond)
		tt.Frame()
		if hub.rev.Peek() != hubBefore || s.revSig().Peek() != uiBefore {
			t.Fatalf("running task/sweep elapsed ticks rebuilt view: hub %d->%d ui %d->%d", hubBefore, hub.rev.Peek(), uiBefore, s.revSig().Peek())
		}
		if got := tt.OwnedWrites(); len(got) != 0 {
			t.Fatalf("expected OwnedWrites == 0, got %v", got)
		}
	})

	t.Run("node_copy_command_strip_reset_stays_local", func(t *testing.T) {
		s := readyState("services")
		var hub *windowSignalHub
		tt := renderThemed(func() {
			hub = activeWindowHub()
			s.attachWindowHub(hub)
			s.nodeCopyCommandStrip("inferyardd node join 123-456", "nodes.pairing.copy", 8, true)
		}, 640, 200)
		defer tt.Close()
		tt.Frame()

		copyLabel := l10n.TR("nodes.pairing.copy")
		btnIDBefore := findAXNodeID(t, tt, copyLabel)
		hubBefore, uiBefore := hub.rev.Peek(), s.revSig().Peek()

		click(t, tt, copyLabel)
		tt.Frame()
		tt.Advance(1700 * time.Millisecond)
		tt.Frame()

		if hub.rev.Peek() != hubBefore || s.revSig().Peek() != uiBefore {
			t.Fatalf("nodeCopyCommandStrip click/reset rebuilt view: hub %d->%d ui %d->%d", hubBefore, hub.rev.Peek(), uiBefore, s.revSig().Peek())
		}
		if gotID := findAXNodeID(t, tt, copyLabel); gotID != btnIDBefore {
			t.Fatalf("copy button AX ID changed across copy/reset: %d -> %d", btnIDBefore, gotID)
		}
		if got := tt.OwnedWrites(); len(got) != 0 {
			t.Fatalf("expected OwnedWrites == 0, got %v", got)
		}
	})
}

func TestCachedLogTailSkipsUpdateWhenUnchangedAndNotifiesOnChange(t *testing.T) {
	s := readyState("downloads")
	var updates atomic.Int32
	updateDone := make(chan struct{}, 8)
	s.updateWindow = func(fn func()) {
		fn()
		updates.Add(1)
		updateDone <- struct{}{}
	}

	var curText atomic.Value
	curText.Store("line 1\n")
	var curErr atomic.Value
	readDone := make(chan struct{}, 8)
	readFn := func() (string, error) {
		defer func() { readDone <- struct{}{} }()
		var err error
		if v := curErr.Load(); v != nil {
			err = v.(error)
		}
		return curText.Load().(string), err
	}
	waitIdle := func() {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			s.logTails.mu.Lock()
			stillLoading := s.logTails.entries["dl-log-1"].loading
			s.logTails.mu.Unlock()
			if !stillLoading {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("timed out waiting for log tail load to settle")
	}
	expireCache := func() {
		s.logTails.mu.Lock()
		e := s.logTails.entries["dl-log-1"]
		e.fetchedAt = time.Now().Add(-2 * logTailRefreshInterval)
		s.logTails.entries["dl-log-1"] = e
		s.logTails.mu.Unlock()
	}

	// 1. First fetch loads and notifies.
	_, _, loaded := s.cachedLogTail("dl-log-1", readFn)
	if loaded {
		t.Fatal("expected initial async fetch to report loaded=false")
	}
	<-readDone
	<-updateDone
	if got := updates.Load(); got != 1 {
		t.Fatalf("initial fetch updates=%d, want 1", got)
	}

	// Force refresh expiry with identical content -> must NOT notify.
	expireCache()
	txt, err, loaded := s.cachedLogTail("dl-log-1", readFn)
	if !loaded || err != nil || txt != "line 1\n" {
		t.Fatalf("expected cached text during background refresh, got txt=%q err=%v loaded=%v", txt, err, loaded)
	}
	<-readDone
	waitIdle()
	if got := updates.Load(); got != 1 {
		t.Fatalf("unchanged log tail should not trigger updateWindow, got %d updates", got)
	}

	// 2. Changed content -> MUST notify.
	curText.Store("line 1\nline 2\n")
	expireCache()
	_, _, _ = s.cachedLogTail("dl-log-1", readFn)
	<-readDone
	<-updateDone
	if got := updates.Load(); got != 2 {
		t.Fatalf("changed log tail updates=%d, want 2", got)
	}

	// 3. Same error message from distinct error instances -> must NOT notify twice.
	curErr.Store(errors.New("file missing"))
	expireCache()
	_, _, _ = s.cachedLogTail("dl-log-1", readFn)
	<-readDone
	<-updateDone
	if got := updates.Load(); got != 3 {
		t.Fatalf("error transition updates=%d, want 3", got)
	}

	curErr.Store(errors.New("file missing"))
	expireCache()
	_, _, _ = s.cachedLogTail("dl-log-1", readFn)
	<-readDone
	waitIdle()
	if got := updates.Load(); got != 3 {
		t.Fatalf("identical error message should not trigger updateWindow, got %d updates", got)
	}
}

func TestInstallPressGuardSurvivesSidebarReactiveSectionUnmount(t *testing.T) {
	s := readyState("overview")
	showSidebar := ui.NewSignal(true)
	var hub *windowSignalHub
	bgText := "initial"

	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		s.updateWindow = func(f func()) { c.Post(f) }
		hub = activeWindowHub()
		ui.Themed(studioTheme).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Show(showSidebar.Get, func() {
				s.reactiveSection(func() { ui.Text("sidebar") })()
			})
			s.reactiveSection(func() {
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					ui.Text(bgText)
				})
			})()
		})
	}, 600, 300, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()
	tt.Frame()

	if hub == nil || !hub.pressHooked {
		t.Fatal("expected pressGuard hooked on mount")
	}

	// Collapse sidebar section (disposing the first reactiveSection owner).
	showSidebar.Set(false)
	tt.Frame()
	if !hub.pressHooked {
		t.Fatal("unmounting sidebar reactiveSection must not clear hub.pressHooked")
	}

	// Pointer hold must still defer async updates cleanly.
	tt.Press(ui.Point{X: 200, Y: 150}, 0)
	s.updateView(func() { bgText = "after-release" })
	tt.Frame()
	if tt.HasText("after-release") {
		t.Fatal("expected pressGuard to remain active after sidebar unmount")
	}
	tt.Release(ui.Point{X: 200, Y: 150})
	tt.Frame()
	if !tt.HasText("after-release") {
		t.Fatalf("expected deferred update after release, texts=%v", tt.Texts())
	}
}

func TestSettleChatAutoFollowDoesNotCallNotify(t *testing.T) {
	s := readyState("chat")
	s.chat.autoFollow = true
	var hub *windowSignalHub
	tt := ui.NewTesterWith(func() {
		design.SetMotionInstant(false)
		hub = activeWindowHub()
		s.attachWindowHub(hub)
		ui.Themed(studioTheme).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			s.reactiveSection(func() {
				s.settleChatAutoFollow(false, true)
				ui.Box().Style(style.Width(100), style.Height(100))
			})()
		})
	}, 400, 200, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	defer tt.Close()
	tt.Frame()

	if !s.chat.autoFollow {
		t.Fatal("expected autoFollow active during settle window")
	}
	uiRevBefore := s.revSig().Peek()
	tt.Advance(500 * time.Millisecond)
	tt.Frame()

	if s.chat.autoFollow {
		t.Fatal("expected autoFollow cleared once settle window elapsed")
	}
	if got := s.revSig().Peek(); got != uiRevBefore {
		t.Fatalf("settleChatAutoFollow bumped uiRev: %d -> %d", uiRevBefore, got)
	}
	if got := tt.OwnedWrites(); len(got) != 0 {
		t.Fatalf("expected OwnedWrites == 0, got %v", got)
	}
}

func TestRefreshGlyphAndWorkspaceModeDotMotionGuardsAndRebuilds(t *testing.T) {
	absDiff := func(a, b uint8) int {
		if a > b {
			return int(a - b)
		}
		return int(b - a)
	}
	for _, tc := range []struct {
		name    string
		instant bool
		reduced bool
	}{
		{"animated", false, false},
		{"motion_instant", true, false},
		{"reduce_motion", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rev := ui.NewSignal(0)
			tt := ui.NewTesterWith(func() {
				design.SetMotionInstant(tc.instant)
				ui.Themed(studioTheme).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					ui.DynamicOn(rev.Get, func(_ int) {
						ui.Row().Style(style.Gap(8), style.Padding(8)).Children(func() {
							refreshIconButton("Refresh", true)
							ui.Box().Style(style.Width(32), style.Height(32)).Children(func() {
								renderWorkspaceModeDot(workspaceModeOption{
									id: workspaceBenchmark, showDot: true, dotKind: design.StateActive, dotPulse: true,
								})
							})
						})
					})
				})
			}, 200, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: tc.reduced}})
			defer tt.Close()
			tt.Frame()
			img0 := tt.Image()
			tt.Advance(240 * time.Millisecond)
			imgMid := tt.Image()
			rev.Set(1)
			tt.Frame()
			imgAfter := tt.Image()

			b := img0.Bounds()
			l1Mid, l1MidAfter, l1ZeroAfter := 0, 0, 0
			for y := b.Min.Y; y < b.Max.Y; y++ {
				for x := b.Min.X; x < b.Max.X; x++ {
					p0, pMid, pAfter := img0.RGBAAt(x, y), imgMid.RGBAAt(x, y), imgAfter.RGBAAt(x, y)
					l1Mid += absDiff(p0.R, pMid.R) + absDiff(p0.G, pMid.G) + absDiff(p0.B, pMid.B)
					l1MidAfter += absDiff(pMid.R, pAfter.R) + absDiff(pMid.G, pAfter.G) + absDiff(pMid.B, pAfter.B)
					l1ZeroAfter += absDiff(p0.R, pAfter.R) + absDiff(p0.G, pAfter.G) + absDiff(p0.B, pAfter.B)
				}
			}
			if tc.instant || tc.reduced {
				if l1Mid != 0 || l1MidAfter != 0 {
					t.Fatalf("expected static icon/dot under instant=%v reduced=%v, got L1 0->mid=%d mid->after=%d", tc.instant, tc.reduced, l1Mid, l1MidAfter)
				}
			} else {
				if l1Mid == 0 {
					t.Fatal("expected animated refresh icon and pulsing dot to animate over 240ms")
				}
				if l1MidAfter >= l1ZeroAfter {
					t.Fatalf("expected post-rebuild frame to stay near mid-cycle phase rather than snapping to t=0: L1(mid,after)=%d >= L1(0,after)=%d", l1MidAfter, l1ZeroAfter)
				}
			}
			if got := tt.OwnedWrites(); len(got) != 0 {
				t.Fatalf("expected OwnedWrites == 0, got %v", got)
			}
		})
	}
}
