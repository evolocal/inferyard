package pages

import (
	"context"
	"errors"
	"image"
	"inferyard/studio/internal/design"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

func overlayClickFrame(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	click(t, tt, label)
	bumpTestTester(tt)
	tt.Frame()
}
func overlayClickSettle(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	click(t, tt, label)
	settleFrames(tt)
}
func envSteps(dir, ws, dev core.SetupStepStatus) []core.SetupStep {
	return []core.SetupStep{{ID: core.StepDirectories, Status: dir}, {ID: core.StepWorkspace, Status: ws}, {ID: core.StepDeviceScan, Status: dev}}
}

func overlayRegionChanged(a, b *image.RGBA, rect ui.Rect) bool {
	if a == nil || b == nil {
		return false
	}
	ab, bb := a.Bounds(), b.Bounds()
	x0, y0 := max(ab.Min.X, int(rect.X)), max(ab.Min.Y, int(rect.Y))
	x1, y1 := min(min(ab.Max.X, bb.Max.X), int(rect.X+rect.W)), min(min(ab.Max.Y, bb.Max.Y), int(rect.Y+rect.H))
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				return true
			}
		}
	}
	return false
}

func waitEnvInitCall(t *testing.T, ch <-chan int, want int) {
	t.Helper()
	select {
	case n := <-ch:
		if n != want {
			t.Fatalf("init call = %d, want %d", n, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for init call #%d", want)
	}
}

func TestShellOverlaysEnvSetupStripAndFooterPopoverHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("strip_states_actions_and_inline_config", func(t *testing.T) {
		wsDir := filepath.Join(t.TempDir(), "workspace")
		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &wsDir})
		var mu sync.Mutex
		initCalls, initStarted, releaseInit := 0, make(chan int, 8), make(chan struct{})
		t.Cleanup(func() { close(releaseInit) })
		t.Cleanup(core.SetTestInitWorkspace(func(ctx context.Context, _ provisioning.InitWorkspaceOptions) (map[string]any, error) {
			mu.Lock()
			initCalls++
			call := initCalls
			mu.Unlock()
			select {
			case initStarted <- call:
			default:
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-releaseInit:
				return nil, errors.New("test stopped")
			}
		}))
		t.Cleanup(core.SetTestInspectDevice(func(context.Context, platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
			return &platforms.DeviceCheckExecution{ExitCode: 0, Details: map[string]any{"platform": "Darwin"}}, nil
		}))

		s := readyState("overview")
		s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
		s.ready.Workspace.Initialized = false
		s.envState = core.EnvironmentState{Phase: core.EnvPhaseIdle, Steps: envSteps(core.StepDone, core.StepPending, core.StepPending)}

		tt := renderThemed(s.environmentStrip, 1040, 760)
		defer tt.Close()
		settleFrames(tt)

		// Idle: title + Start CTA + expand/collapse inline Config fold.
		requireTexts(t, tt, l10n.TR("env.strip.idle_title"), l10n.TR("env.action.start_setup"))
		overlayClickSettle(t, tt, l10n.TR("env.action.config"))
		requireTexts(t, tt, l10n.TR("env.action.hide_config"), l10n.TR("settings.workspace.label"))
		if !s.envConfigOpen {
			t.Fatal("expected inline config fold to open")
		}
		overlayClickSettle(t, tt, l10n.TR("env.action.hide_config"))
		requireNoTexts(t, tt, l10n.TR("settings.workspace.label"))
		if s.envConfigOpen {
			t.Fatal("expected inline config fold to collapse")
		}
		click(t, tt, l10n.TR("env.action.start_setup"))
		waitEnvInitCall(t, initStarted, 1)

		// Running -> Cancel -> Cancelled -> Resume -> Failed -> Retry.
		runSteps := envSteps(core.StepDone, core.StepRunning, core.StepPending)
		runSteps[1].Detail, runSteps[1].Progress = "Syncing workspace", ptr(0.45)
		s.envState = core.EnvironmentState{Phase: core.EnvPhaseRunning, Cancelable: true, Steps: runSteps}
		s.notify()
		settleFrames(tt)
		requireTexts(t, tt, l10n.TRf("env.strip.running_title", "current", 2, "total", 3), "Syncing workspace (45%)", l10n.TR("common.cancel"))
		overlayClickSettle(t, tt, l10n.TR("common.cancel"))
		if s.envState.Phase != core.EnvPhaseCancelled {
			t.Fatalf("phase after Cancel = %q, want cancelled", s.envState.Phase)
		}
		requireTexts(t, tt, l10n.TR("env.strip.cancelled_title"), l10n.TR("env.action.resume_setup"))
		click(t, tt, l10n.TR("env.action.resume_setup"))
		waitEnvInitCall(t, initStarted, 2)
		_ = svc.CancelEnvironmentSetup()

		s.envState = core.EnvironmentState{
			Phase: core.EnvPhaseFailed,
			Error: &core.ApiError{Code: "io_error", Details: map[string]any{"detail": "workspace permission denied"}},
			Steps: envSteps(core.StepDone, core.StepFailed, core.StepPending),
		}
		s.notify()
		settleFrames(tt)
		requireTexts(t, tt, l10n.TR("env.strip.failed_title"), "workspace permission denied", l10n.TR("common.retry"))
		click(t, tt, l10n.TR("common.retry"))
		waitEnvInitCall(t, initStarted, 3)
		_ = svc.CancelEnvironmentSetup()
	})

	t.Run("footer_env_popover_open_config_and_close", func(t *testing.T) {
		s := readyState("overview")
		s.ready.Workspace.Initialized = false
		steps := envSteps(core.StepDone, core.StepFailed, core.StepPending)
		steps[0].Detail, steps[1].Detail = "/tmp/ws", "init failed"
		s.envState = core.EnvironmentState{Phase: core.EnvPhaseFailed, Steps: steps}

		tt := renderThemed(s.sidebarFooterBar, 900, 600)
		defer tt.Close()
		settleFrames(tt)

		anchor := l10n.TR("env.strip.failed_title")
		overlayClickSettle(t, tt, anchor)
		if !s.sidebarEnvOpen {
			t.Fatal("expected footer env popover to open")
		}
		requireTexts(t, tt, l10n.TR("common.retry"), l10n.TR("env.action.config"), "init failed")

		overlayClickSettle(t, tt, l10n.TR("env.action.config"))
		if !s.envConfigOpen || s.sidebarEnvOpen {
			t.Fatalf("expected envConfigOpen=true sidebarEnvOpen=false, got config=%v pop=%v", s.envConfigOpen, s.sidebarEnvOpen)
		}

		overlayClickSettle(t, tt, anchor)
		tt.Key(0, ui.KeyEscape)
		settleFrames(tt)
		if s.sidebarEnvOpen {
			t.Fatal("expected Escape to close footer env popover")
		}
	})
}

func expandNotifStackCard(t *testing.T, tt *ui.Tester, title string) {
	t.Helper()
	btn := requireRole(t, tt, ui.RoleButton, title)
	tt.MoveTo(ui.Point{X: btn.Bounds.X + 12, Y: btn.Bounds.Y + 12})
	tt.Frame()
	tt.Advance(design.CardOpenDelay + 20*time.Millisecond)
	tt.Frame()
}

func TestShellOverlaysNotificationsStackAndBellInboxHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("floating_stack_expand_long_body_action_esc_and_clear_all", func(t *testing.T) {
		s, actionFired := readyState("chat"), false
		longBody := strings.Repeat("Detailed diagnostic status message for model evaluation run. ", 6)
		s.pushNotification(studioNotification{Key: "k-1", Title: "Notice One", Body: "First item body", Kind: design.StateInfo})
		s.pushNotification(studioNotification{Key: "k-2", Title: "Notice Two", Body: "Second item body", Kind: design.StateDanger, NeedsDecision: true})
		s.pushNotification(studioNotification{
			Key: "k-3", Title: "Notice Three", Body: longBody, Kind: design.StateWarning, NeedsDecision: true,
			Primary: &notificationAction{Label: "Inspect Run", OnClick: func() { actionFired = true }},
		})

		tt := reactiveTester(s, s.studioNotifications)
		defer tt.Close()
		tt.Frame()
		// Expand multi-card stack, toggle Show more/less on long body, click primary action.
		expandNotifStackCard(t, tt, "Notice Three")
		nc := s.notifications()
		if !nc.hoverExpanded && !nc.tappedExpanded {
			t.Fatalf("expected top card hover to expand stack, hover=%v tapped=%v", nc.hoverExpanded, nc.tappedExpanded)
		}
		requireTexts(t, tt, l10n.TR("notif.clear_all"), l10n.TR("common.show_more"), "Inspect Run")
		overlayClickFrame(t, tt, l10n.TR("common.show_more"))
		requireRole(t, tt, ui.RoleButton, l10n.TR("common.show_less"))
		overlayClickFrame(t, tt, l10n.TR("common.show_less"))
		requireRole(t, tt, ui.RoleButton, l10n.TR("common.show_more"))
		overlayClickFrame(t, tt, "Inspect Run")
		if !actionFired || len(nc.screenItems()) != 2 {
			t.Fatalf("expected action fired and 2 screen items left, fired=%v len=%d", actionFired, len(nc.screenItems()))
		}
		// Esc collapses expanded stack; Esc on focused collapsed card dismisses single card.
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if nc.hoverExpanded || nc.tappedExpanded {
			t.Fatal("expected Escape to collapse expanded stack")
		}
		if err := tt.Focus(l10n.TRf("notif.dismiss_title", "title", "Notice Two")); err != nil {
			t.Fatalf("focus collapsed card control: %v", err)
		}
		tt.Frame()
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if len(nc.screenItems()) != 1 {
			t.Fatalf("expected Esc on focused card to dismiss Notice Two, remaining=%d", len(nc.screenItems()))
		}
		// Single dismiss via X button, then click-expand and click Clear All.
		s.pushNotification(studioNotification{Key: "k-4", Title: "Notice Four", Body: "Fourth", Kind: design.StateInfo})
		s.pushNotification(studioNotification{Key: "k-5", Title: "Notice Five", Body: "Fifth", Kind: design.StateInfo})
		s.notify()
		tt.Frame()
		overlayClickFrame(t, tt, l10n.TRf("notif.dismiss_title", "title", "Notice Five"))
		if len(nc.screenItems()) != 2 {
			t.Fatalf("expected single dismiss to leave 2 items, got %d", len(nc.screenItems()))
		}
		tt.MoveTo(ui.Point{X: 5, Y: 5})
		fourBtn := requireRole(t, tt, ui.RoleButton, "Notice Four")
		tt.ClickAt(ui.Point{X: fourBtn.Bounds.X + 16, Y: fourBtn.Bounds.Y + 16})
		tt.Frame()
		if !nc.tappedExpanded {
			t.Fatal("expected clicking collapsed card to tap-expand stack")
		}
		overlayClickFrame(t, tt, l10n.TR("notif.clear_all"))
		if len(nc.screenItems()) != 0 {
			t.Fatalf("expected Clear All to empty screen items, got %d", len(nc.screenItems()))
		}
	})

	t.Run("bell_inbox_unread_badge_action_dismiss_and_mark_all_read", func(t *testing.T) {
		s, inboxAction := readyState("chat"), false
		s.pushNotification(studioNotification{Key: "i-1", Title: "Alert Alpha", Body: "Needs review", Kind: design.StateDanger, NeedsDecision: true})
		s.pushNotification(studioNotification{
			Key: "i-2", Title: "Alert Beta", Body: "Take action", Kind: design.StateWarning, NeedsDecision: true,
			Primary: &notificationAction{Label: "Fix Now", OnClick: func() { inboxAction = true }},
		})
		s.pushNotification(studioNotification{Key: "i-3", Title: "Info Gamma", Body: "Passive info", Kind: design.StateSuccess})

		tt := renderThemed(s.sidebarFooterBar, 960, 640)
		defer tt.Close()
		settleFrames(tt)

		bellUnread := l10n.TRf("notif.bell_unread", "count", 2)
		requireRole(t, tt, ui.RoleButton, bellUnread)
		requireTexts(t, tt, "2")

		overlayClickSettle(t, tt, bellUnread)
		nc := s.notifications()
		if !nc.bellOpen {
			t.Fatal("expected bell inbox popover to open")
		}
		requireTexts(t, tt, l10n.TR("notif.title"), l10n.TR("notif.mark_all_read"), "Alert Alpha", "Alert Beta", "Fix Now")

		overlayClickSettle(t, tt, "Fix Now")
		if !inboxAction || nc.bellOpen {
			t.Fatalf("expected inbox action fired and bell closed, fired=%v bellOpen=%v", inboxAction, nc.bellOpen)
		}

		overlayClickSettle(t, tt, l10n.TRf("notif.bell_unread", "count", 1))
		overlayClickSettle(t, tt, l10n.TRf("notif.dismiss_title", "title", "Info Gamma"))
		if len(nc.inboxItems()) != 1 {
			t.Fatalf("expected 1 inbox item remaining, got %d", len(nc.inboxItems()))
		}
		overlayClickSettle(t, tt, l10n.TR("notif.mark_all_read"))
		if s.visibleAttentionUnreadCount() != 0 || len(nc.inboxItems()) != 0 {
			t.Fatalf("expected mark all read to clear unread & inbox, unread=%d inbox=%d", s.visibleAttentionUnreadCount(), len(nc.inboxItems()))
		}
		requireTexts(t, tt, l10n.TR("notif.empty"))
	})
}

func TestShellOverlaysFooterPopoversAndMutualExclusionHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("overview")
	s.tasks = []core.RunTask{{TaskId: "t-run", State: "running", Bundle: ptr("zh-core")}, {TaskId: "t-wait", State: "starting", Queued: true, Bundle: ptr("zh-svg-pelican")}}
	s.downloads = []core.DownloadTask{{TaskId: "dl-1", Kind: "model", State: "downloading", TotalBytes: ptr(int64(1000)), DownloadedBytes: 400}}
	s.nodes.tunnels = []remote.TunnelInfo{{TunnelID: "tun-1", NodeID: "node-1", NodeName: "GPU Node", ServiceID: "svc-1", ModelName: "Qwen3", RemotePort: 8080, LocalURL: "http://127.0.0.1:18080"}}
	closedTunnel, workDone := make(chan string, 1), make(chan struct{}, 1)
	s.nodes.closeTunnelFn = func(id string) *core.ApiError { closedTunnel <- id; return nil }
	s.workRefreshHook = func(refreshMask) { workDone <- struct{}{} }

	tt := reactiveTester(s, s.sidebarFooterBar)
	defer tt.Close()
	tt.Frame()

	queueAria := l10n.TRf("sidebar.status.queue_running_waiting", "running", 1, "waiting", 1)
	dlAria := l10n.TRf("sidebar.status.downloads_active", "count", 1)
	tunnelAria := l10n.TRf("nodes.tunnels.status", "count", 1)
	openFooterPopover := func(label string, flag *bool) {
		t.Helper()
		overlayClickSettle(t, tt, label)
		if !*flag {
			overlayClickSettle(t, tt, label)
		}
	}

	assertExclusive := func(q, dl, tun bool) {
		t.Helper()
		if s.sidebarQueueOpen != q || s.sidebarDownloadOpen != dl || s.nodes.tunnelsOpen != tun {
			t.Fatalf("popover state = (q=%v dl=%v tun=%v), want (%v,%v,%v)", s.sidebarQueueOpen, s.sidebarDownloadOpen, s.nodes.tunnelsOpen, q, dl, tun)
		}
	}
	openFooterPopover(queueAria, &s.sidebarQueueOpen)
	assertExclusive(true, false, false)
	requireTexts(t, tt, l10n.TR("shell.header.task_queue"), l10n.TR("sidebar.status.open_benchmarks"))

	openFooterPopover(dlAria, &s.sidebarDownloadOpen)
	assertExclusive(false, true, false)
	requireTexts(t, tt, l10n.TR("sidebar.status.open_downloads"))

	openFooterPopover(tunnelAria, &s.nodes.tunnelsOpen)
	assertExclusive(false, false, true)
	requireTexts(t, tt, l10n.TR("nodes.tunnels.title"), ":8080 → http://127.0.0.1:18080")

	s.closeSidebarPopoversExcept(&s.notifications().bellOpen)
	s.notifications().bellOpen = true
	s.notify()
	settleFrames(tt)
	if s.nodes.tunnelsOpen || !s.notifications().bellOpen {
		t.Fatalf("mutual exclusion helper failed: tun=%v bell=%v", s.nodes.tunnelsOpen, s.notifications().bellOpen)
	}
	openFooterPopover(tunnelAria, &s.nodes.tunnelsOpen)

	overlayClickSettle(t, tt, l10n.TR("nodes.tunnels.close")+" · Qwen3")
	select {
	case id := <-closedTunnel:
		if id != "tun-1" {
			t.Fatalf("closedTunnel = %q, want tun-1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for closeTunnelFn")
	}
	<-workDone
	settleFrames(tt)
	s.nodes.tunnels, s.nodes.tunnelsOpen = nil, false
	s.notify()
	settleFrames(tt)
	overlayClickSettle(t, tt, dlAria)
	overlayClickSettle(t, tt, l10n.TR("sidebar.status.open_downloads"))
	if s.sidebarDownloadOpen || s.selected != "models" {
		t.Fatalf("Open Downloads CTA failed: open=%v selected=%q", s.sidebarDownloadOpen, s.selected)
	}
	overlayClickSettle(t, tt, queueAria)
	overlayClickSettle(t, tt, l10n.TR("sidebar.status.open_benchmarks"))
	if s.sidebarQueueOpen || s.selected != "benchmarks" {
		t.Fatalf("Open Benchmarks CTA failed: open=%v selected=%q", s.sidebarQueueOpen, s.selected)
	}
}

func TestShellOverlaysToastHostInteractiveHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("action_undo_toast_and_dismiss", func(t *testing.T) {
		s, undone := readyState("overview"), false
		tt := renderThemed(func() { s.flushToasts(); studioToasts() }, 900, 300)
		defer tt.Close()

		s.enqueueActionToast("undo-1", "Preset deleted", "Undo", "Preset restored", 6*time.Second, func() { undone = true })
		settleFrames(tt)
		requireTexts(t, tt, "Preset deleted", "Undo")
		overlayClickSettle(t, tt, "Undo")
		if !undone {
			t.Fatal("expected Undo callback to run")
		}
		requireTexts(t, tt, "Preset restored")
		s.enqueueActionToast("undo-2", "Item archived", "Undo", "", 6*time.Second, func() {})
		settleFrames(tt)
		overlayClickSettle(t, tt, l10n.TR("common.toast.dismiss"))
		requireNoTexts(t, tt, "Item archived")
	})

	t.Run("progress_toast_resolve_and_fail", func(t *testing.T) {
		s, opened := readyState("reports"), false
		tt := renderThemed(func() { s.flushToasts(); studioToasts() }, 900, 300)
		defer tt.Close()
		s.enqueueProgressToast("prog-1", "Generating report…")
		settleFrames(tt)
		requireTexts(t, tt, "Generating report…")
		s.resolveProgressToast("prog-1", "Report generated", "View Report", func() { opened = true })
		settleFrames(tt)
		overlayClickSettle(t, tt, "View Report")
		if !opened {
			t.Fatal("expected resolved progress toast action callback to run")
		}
		s.enqueueProgressToast("prog-2", "Exporting bundle…")
		settleFrames(tt)
		s.failProgressToast("prog-2", "Export failed")
		settleFrames(tt)
		requireTexts(t, tt, "Export failed")
		requireNoTexts(t, tt, "Exporting bundle…")
	})
}

func TestShellOverlaysWorkspaceLiveDotsAndUnifiedBackHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("workspace_switcher_live_dots", func(t *testing.T) {
		s := readyState("overview")
		tt := renderThemed(s.workspaceModeSwitcher, 260, 120)
		defer tt.Close()
		settleFrames(tt)

		checkDot := func(aria string, wantInf, wantBench bool, trigger func()) {
			t.Helper()
			r := requireFind(t, tt, aria)
			corner, before := ui.Rect{X: r.X + r.W - 12, Y: r.Y + 2, W: 10, H: 10}, tt.Image()
			trigger()
			s.notify()
			settleFrames(tt)
			opts := s.workspaceModeOptions(s.activeWorkspace(), false)
			if opts[0].showDot != wantInf || opts[1].showDot != wantBench || !overlayRegionChanged(before, tt.Image(), corner) {
				t.Fatalf("live dot mismatch for %q: opts=(%v,%v)", aria, opts[0].showDot, opts[1].showDot)
			}
		}
		checkDot(l10n.TR("workspace.benchmark.aria"), false, true, func() { s.tasks = []core.RunTask{{TaskId: "live-run", State: "running"}} })
		overlayClickSettle(t, tt, l10n.TR("workspace.benchmark.aria"))
		if s.activeWorkspace() != workspaceBenchmark {
			t.Fatalf("activeWorkspace = %q, want benchmark", s.activeWorkspace())
		}
		checkDot(l10n.TR("workspace.inference.aria"), true, false, func() {
			s.managedServices = []core.EngineState{runningStandaloneSvc("svc-1", "Qwen3", "llama", "llama-cpp", 4096, 8080)}
		})
	})

	t.Run("unified_back_button_navigation_flows", func(t *testing.T) {
		s := readyState("reports")
		tt := renderThemed(s.shellLeftHeader, 240, 80)
		defer tt.Close()

		checkBack := func(label string, ok func() bool, msg string) {
			t.Helper()
			settleFrames(tt)
			overlayClickSettle(t, tt, label)
			if !ok() {
				t.Fatal(msg)
			}
		}
		s.reportsTab, s.openedReport = reportsTabSweeps, &reportViewState{reference: "rep-1"}
		checkBack(l10n.TR("reports.detail.back"), func() bool { return s.openedReport == nil && s.reportsTab == reportsTabList }, "report detail back failed")
		s.nodes.compareOpen = true
		checkBack(l10n.TR("reports.detail.back"), func() bool { return !s.nodes.compareOpen }, "report compare back failed")
		s.speed = &speedWorkspace{opened: &speedTask{id: "sp-1", stage: speedDone}}
		checkBack(l10n.TR("speed.action.back_history"), func() bool { return s.speed.opened == nil && s.reportsTab == reportsTabSpeed }, "speed result back failed")
		s.sweeps = []core.SweepRecord{{ID: "sw-back", State: core.SweepStateCompleted}}
		s.openSweep("sw-back")
		checkBack(l10n.TR("benchmarks.action.back_list"), func() bool { return s.openedSweepID() == "" }, "sweep result back failed")
		s.selected, s.reportsTab = "reports", reportsTabSweeps
		s.openSweepFromReports("sw-back", "")
		checkBack(l10n.TR("reports.sweeps.back"), func() bool {
			return s.openedSweepID() == "" && s.selected == "reports" && s.reportsTab == reportsTabSweeps
		}, "sweep returnToReports back failed")
		s.selected, s.benchFlowOpen, s.historyFromFlow = "benchmarks", true, true
		checkBack(l10n.TR("benchmarks.action.back_list"), func() bool { return !s.benchFlowOpen && !s.historyFromFlow }, "benchmark flow back failed")
	})
}
