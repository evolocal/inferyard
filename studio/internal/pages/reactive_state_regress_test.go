package pages

import (
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	sidebar "inferyard/studio/internal/design/shell"
)

func TestSelectPopupOptionPressSurvivesMidPressRefresh(t *testing.T) {
	t.Run("select_field_option_held_during_refresh", func(t *testing.T) {
		s := readyState("services")
		opts := standaloneContextOptions(core.ModelAsset{})
		value := opts[0].Value
		tt := reactiveTester(s, func() {
			selectFieldStableHint(tr("common.context_length"), "", &value, opts)
		})
		defer tt.Close()

		if err := tt.Click(opts[0].Label); err != nil {
			t.Fatalf("open select: %v", err)
		}
		tt.Advance(time.Second)
		r, ok := tt.Find(opts[1].Label)
		if !ok {
			t.Fatalf("expected option %q in popup", opts[1].Label)
		}
		tt.Press(r.Center(), 0)
		s.updateView(func() { s.refreshing = true })
		tt.Frame()
		tt.Advance(100 * time.Millisecond)
		tt.Release(r.Center())
		tt.Frame()
		if value != opts[1].Value {
			t.Fatalf("selected=%q want=%q", value, opts[1].Value)
		}
	})

	t.Run("full_shell_chat_picker_option_held_during_refresh", func(t *testing.T) {
		s := readyState("chat")
		s.managedServices = []core.EngineState{
			{ServiceID: "a", State: "running", ModelName: "Model-A", Family: "llama-cpp", Endpoint: "http://127.0.0.1:8080"},
			{ServiceID: "b", State: "running", ModelName: "Model-B", Family: "llama-cpp", Endpoint: "http://127.0.0.1:8081"},
		}
		s.chat.selectedTargetID = "svc-a"
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
		tt := ui.NewTester(func() {
			c := ui.Current()
			s.updateWindow = func(f func()) { c.Post(f) }
			view()
		}, 1120, 800)
		defer tt.Close()
		tt.Frame()
		tt.Advance(time.Second)

		if err := tt.Click(tr("chat.target.label")); err != nil {
			t.Fatalf("open chat picker: %v", err)
		}
		tt.Advance(time.Second)
		r, ok := tt.Find(s.chatTargets()[1].displayLabel())
		if !ok {
			t.Fatalf("expected second chat target, texts=%v", tt.Texts())
		}
		tt.Press(r.Center(), 0)
		s.updateView(func() { s.refreshing = true })
		tt.Frame()
		tt.Advance(100 * time.Millisecond)
		tt.Release(r.Center())
		tt.Frame()
		if s.chat.selectedTargetID != "svc-b" {
			t.Fatalf("selectedTargetID=%q want svc-b", s.chat.selectedTargetID)
		}
	})
}

func TestDragReleaseOutsideWindowDoesNotBlockUpdates(t *testing.T) {
	for _, outside := range []bool{false, true} {
		s := readyState("overview")
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
		tt := ui.NewTester(func() {
			c := ui.Current()
			s.updateWindow = func(f func()) { c.Post(f) }
			view()
		}, 1120, 800)
		tt.Frame()
		tt.Advance(time.Second)

		r, ok := tt.Find(tr("nav.settings"))
		if !ok {
			tt.Close()
			t.Fatal("expected settings nav button")
		}
		releasePt := ui.Point{X: 500, Y: 400}
		if outside {
			releasePt = ui.Point{X: -20, Y: 400}
		}
		tt.Press(r.Center(), 0)
		tt.MoveTo(releasePt)
		tt.Release(releasePt)
		tt.Frame()
		tt.Advance(time.Second)

		s.updateView(func() {
			s.managedServices = []core.EngineState{
				{ServiceID: "a", State: "running", ModelName: "A", Family: "llama-cpp", Endpoint: "http://127.0.0.1:8080"},
			}
		})
		tt.Frame()
		tt.Advance(time.Second)
		if _, visible := tt.Find(tr("chat.nav.label")); !visible {
			tt.Close()
			t.Fatalf("outside=%t: expected chat nav item to appear after release outside window", outside)
		}
		tt.Close()
	}
}

func TestPageNavigationDoesNotReplayEntranceOnSamePageRefresh(t *testing.T) {
	t.Run("chat_streaming_stays_visible_after_navigation", func(t *testing.T) {
		s := readyState("overview")
		s.managedServices = []core.EngineState{
			{ServiceID: "a", State: "running", ModelName: "A", Family: "llama-cpp", Endpoint: "http://127.0.0.1:8080", ContextSize: 32768},
		}
		s.chat.selectedTargetID = "svc-a"
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
		tt := ui.NewTester(func() {
			c := ui.Current()
			s.updateWindow = func(f func()) { c.Post(f) }
			view()
		}, 1120, 800)
		defer tt.Close()
		tt.Frame()
		tt.Advance(time.Second)

		if err := tt.Click(tr("chat.nav.label")); err != nil {
			t.Fatalf("navigate to chat: %v", err)
		}
		if s.selected != "chat" {
			t.Fatalf("selected=%q want chat", s.selected)
		}
		tt.Advance(time.Second)
		s.updateView(func() {
			s.chat.activeSessionID = "a"
			s.chat.streamingSessionID = "a"
			s.chat.streamingMsgID = "m"
			s.chat.sessions = []core.ChatSession{{
				ID: "a",
				Messages: []core.ChatMessage{
					{ID: "q", Role: "user", Content: "This is an example chat message"},
					{ID: "m", Role: "assistant", Status: core.ChatStatusStreaming},
				},
			}}
		})
		for i := range 30 {
			tt.Frame()
			if i%10 != 9 {
				continue
			}
			im := tt.Image()
			lo, hi := uint8(255), uint8(0)
			for y := 90; y < 740; y++ {
				for x := 330; x < 1080; x++ {
					r := im.RGBAAt(x, y).R
					lo = min(lo, r)
					hi = max(hi, r)
				}
			}
			if hi == lo {
				t.Fatalf("frame=%d: chat content flashed blank (red=[%d,%d])", i+1, lo, hi)
			}
		}
	})

	t.Run("settings_refresh_does_not_flash_blank_after_navigation", func(t *testing.T) {
		s := readyState("overview")
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
		tt := ui.NewTester(func() {
			c := ui.Current()
			s.updateWindow = func(f func()) { c.Post(f) }
			view()
		}, 1120, 800)
		defer tt.Close()
		tt.Frame()
		tt.Advance(time.Second)

		if err := tt.Click(tr("nav.settings")); err != nil {
			t.Fatalf("navigate to settings: %v", err)
		}
		tt.Advance(time.Second)
		ink := func() int {
			im := tt.Image()
			bg := im.RGBAAt(1090, 755)
			n := 0
			for y := 90; y < 740; y++ {
				for x := 330; x < 1080; x++ {
					if d := int(im.RGBAAt(x, y).R) - int(bg.R); d > 70 || d < -70 {
						n++
					}
				}
			}
			return n
		}
		before := ink()
		s.updateView(func() { s.refreshing = true })
		tt.Frame()
		after := ink()
		if after < before/2 {
			t.Fatalf("settings flashed blank on background refresh: before=%d after=%d", before, after)
		}
	})
}

func TestClosedWindowContextGarbageCollected(t *testing.T) {
	cycle := func(mode int) weak.Pointer[ui.Context] {
		var wp weak.Pointer[ui.Context]
		s := readyState("services")
		var view func()
		if mode == 1 {
			s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
		}
		tt := ui.NewTester(func() {
			wp = weak.Make(ui.Current())
			switch mode {
			case 0:
				s.reactiveSection(func() { ui.Text("reactive") })()
			case 1:
				view()
			case 2:
				reg := pageOverlaySlot()
				scroll := ui.ScrollView()
				reg.scrollEl = scroll
				ui.OnCleanup(func() {
					if reg.scrollEl == scroll {
						reg.scrollEl = ui.Element{}
					}
				})
			}
		}, 960, 680)
		tt.Frame()
		tt.Close()
		return wp
	}

	var wps [3][]weak.Pointer[ui.Context]
	for mode := range wps {
		for range 8 {
			wps[mode] = append(wps[mode], cycle(mode))
		}
	}
	for range 8 {
		runtime.GC()
		runtime.Gosched()
	}
	for mode, list := range wps {
		live := 0
		for _, wp := range list {
			if wp.Value() != nil {
				live++
			}
		}
		if live != 0 {
			t.Fatalf("mode=%d: expected all closed window contexts to be GC'd, live=%d/%d", mode, live, len(list))
		}
	}
}

func TestConfirmAlertDialogClosesWhenOnConfirmNotifies(t *testing.T) {
	s := readyState("settings")
	cleanedCh := make(chan struct{}, 1)
	workDone := make(chan struct{}, 1)
	s.cleanWorkspaceArtifactsFn = func() (core.WorkspaceCleanupResult, *core.ApiError) {
		select {
		case cleanedCh <- struct{}{}:
		default:
		}
		return core.WorkspaceCleanupResult{}, nil
	}
	s.workRefreshHook = func(refreshMask) {
		select {
		case workDone <- struct{}{}:
		default:
		}
	}
	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
	tt := ui.NewTester(func() {
		c := ui.Current()
		s.updateWindow = func(f func()) { c.Post(f) }
		view()
	}, 1120, 800)
	defer tt.Close()
	tt.Frame()
	tt.Advance(time.Second)

	s.updateView(func() { s.cleanArtifactsConfirm = true })
	tt.Frame()
	tt.Advance(time.Second)

	confirmLabel := tr("settings.workspace.cleanup.confirm")
	if _, ok := tt.Find(confirmLabel); !ok {
		t.Fatalf("expected confirm button %q to be visible", confirmLabel)
	}
	if err := tt.Click(confirmLabel); err != nil {
		t.Fatalf("click confirm: %v", err)
	}
	select {
	case <-cleanedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cleanWorkspaceArtifactsFn to run")
	}
	select {
	case <-workDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cleanup work goroutine to finish")
	}
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()

	if s.cleanArtifactsConfirm {
		t.Fatal("expected s.cleanArtifactsConfirm to be false after confirm click")
	}
	if _, stillVisible := tt.Find(confirmLabel); stillVisible {
		t.Fatalf("expected confirm dialog button %q to disappear after confirm click", confirmLabel)
	}
}

func TestWorkspaceModeSwitcherClickSurvivesMidPressRefresh(t *testing.T) {
	for _, midRefresh := range []bool{false, true} {
		s := readyState("overview")
		s.refreshing = true
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
		tt := ui.NewTester(func() {
			c := ui.Current()
			s.updateWindow = func(f func()) { c.Post(f) }
			view()
		}, 1120, 800)
		tt.Frame()
		tt.Advance(time.Second)

		benchLabel := tr("workspace.benchmark.aria")
		r, ok := tt.Find(benchLabel)
		if !ok {
			tt.Close()
			t.Fatalf("midRefresh=%t: expected %q radio button", midRefresh, benchLabel)
		}
		tt.Press(r.Center(), 0)
		if midRefresh {
			s.updateView(func() { s.refreshing = false })
			tt.Frame()
			tt.Advance(50 * time.Millisecond)
		}
		tt.Release(r.Center())
		tt.Frame()
		tt.Advance(time.Second)
		tt.Frame()

		if s.activeWorkspace() != workspaceBenchmark {
			tt.Close()
			t.Fatalf("midRefresh=%t: expected workspace=%q, got %q (selected=%q)", midRefresh, workspaceBenchmark, s.activeWorkspace(), s.selected)
		}
		tt.Close()
	}
}

func TestWorkspaceModeSwitcherClickSurvivesBetweenFrameAsyncNotify(t *testing.T) {
	s := readyState("overview")
	s.refreshing = true
	var (
		view    func()
		winHub  *windowSignalHub
		fired   bool
		armed   bool
	)
	s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
	tt := ui.NewTester(func() {
		c := ui.Current()
		winHub = activeWindowHub()
		s.updateWindow = func(f func()) { c.Post(f) }
		// Wrap the shell so PointerMove during ClickAt triggers the main-thread
		// async notify callback right before PointerDown without an intervening
		// layout frame, matching macOS dispatch_async(main_queue) between
		// CVDisplayLink ticks.
		wrap := ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
		wrap.OnHover(func(in bool) {
			if in && armed && !fired {
				fired = true
				s.refreshing = false
				s.applyNotifyAsyncOnUI(winHub)
			}
		})
		wrap.Children(view)
	}, 1120, 800)
	defer tt.Close()
	tt.Frame()
	tt.Advance(time.Second)

	benchLabel := tr("workspace.benchmark.aria")
	r, ok := tt.Find(benchLabel)
	if !ok {
		t.Fatalf("expected %q radio button", benchLabel)
	}
	armed = true
	tt.ClickAt(r.Center())
	tt.Advance(time.Second)
	tt.Frame()

	if !fired {
		t.Fatal("expected between-frame async notify hook to run before PointerDown")
	}
	if s.activeWorkspace() != workspaceBenchmark {
		t.Fatalf("expected workspace=%q after click following between-frame async notify, got %q (selected=%q)", workspaceBenchmark, s.activeWorkspace(), s.selected)
	}
	// Verify subsequent background updates still render on the next single frame.
	s.updateView(func() {
		s.reports = []core.ReportSummary{{Path: "/tmp/report-1.json"}}
	})
	tt.Frame()
	wantReportsNav := tr("nav.reports") + " · 1"
	if _, ok := tt.Find(wantReportsNav); !ok {
		t.Fatalf("expected %q to render on the next frame after subsequent async update", wantReportsNav)
	}
}

func TestBindSignalPreservesOnChangeAcrossImmediateNotifyAndSuppressesGoPush(t *testing.T) {
	s := readyState("overview")
	val := "initial"
	var (
		sig        *ui.Signal[string]
		primaryLog []string
		secondLog  []string
	)
	tt := reactiveTester(s, func() {
		sig = bindSignal(&val, false, func(next string) { primaryLog = append(primaryLog, next) })
		_ = bindSignal(&val, false, func(next string) { secondLog = append(secondLog, next) })
		ui.Button("apply").OnClick(func() {
			sig.Set("from-ui")
			s.notify()
		})
	})
	defer tt.Close()

	// External Go write pushed via notify() must update the signal without firing onChange.
	val = "from-go"
	s.notify()
	tt.Frame()
	if got := sig.Peek(); got != "from-go" {
		t.Fatalf("signal after Go push = %q, want %q", got, "from-go")
	}
	if len(primaryLog) != 0 || len(secondLog) != 0 {
		t.Fatalf("Go push must not trigger onChange: primary=%v second=%v", primaryLog, secondLog)
	}

	// UI signal write followed synchronously by s.notify() must keep the UI value,
	// update *ptr, and still notify all onChange callbacks once the handler flushes.
	if err := tt.Click("apply"); err != nil {
		t.Fatalf("click apply: %v", err)
	}
	tt.Frame()
	if val != "from-ui" || sig.Peek() != "from-ui" {
		t.Fatalf("after UI write + notify: val=%q sig=%q, want %q", val, sig.Peek(), "from-ui")
	}
	if len(primaryLog) != 1 || primaryLog[0] != "from-ui" || len(secondLog) != 1 || secondLog[0] != "from-ui" {
		t.Fatalf("expected both onChange callbacks to receive from-ui once: primary=%v second=%v", primaryLog, secondLog)
	}
}
