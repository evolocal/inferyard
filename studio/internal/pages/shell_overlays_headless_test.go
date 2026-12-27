package pages

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

func t1Must(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func t1Render(t *testing.T, view func(), w, h int) *ui.Tester {
	t.Helper()
	tt := renderThemed(view, w, h)
	t.Cleanup(tt.Close)
	settleFrames(tt)
	return tt
}

func t1EnvSteps(dir, ws, dev core.SetupStepStatus) []core.SetupStep {
	return []core.SetupStep{{ID: core.StepDirectories, Status: dir}, {ID: core.StepWorkspace, Status: ws}, {ID: core.StepDeviceScan, Status: dev}}
}

func t1RegionChanged(a, b *image.RGBA, r ui.Rect) bool {
	if a == nil || b == nil {
		return false
	}
	ab, bb := a.Bounds(), b.Bounds()
	for y := max(ab.Min.Y, int(r.Y)); y < min(min(ab.Max.Y, bb.Max.Y), int(r.Y+r.H)); y++ {
		for x := max(ab.Min.X, int(r.X)); x < min(min(ab.Max.X, bb.Max.X), int(r.X+r.W)); x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				return true
			}
		}
	}
	return false
}

func t1IngestRaw(s *viewState, pairs ...string) {
	for i := 0; i+1 < len(pairs); i += 2 {
		s.ingestCoreEvent(core.Event{Type: pairs[i], Data: json.RawMessage(pairs[i+1])})
	}
}

func t1AssertToastColors(t *testing.T, tt *ui.Tester, label string, bR, bG, bB, fR, fG, fB uint8) {
	t.Helper()
	info := requireRole(t, tt, ui.RoleStatus, label)
	x, y := int(info.Bounds.X+info.Bounds.W/2), int(info.Bounds.Y)
	for _, c := range [2][4]int{{y, int(bR), int(bG), int(bB)}, {y + 4, int(fR), int(fG), int(fB)}} {
		got := color.RGBAModel.Convert(tt.Image().At(x, c[0])).(color.RGBA)
		d := func(a, b int) int { return max(a-b, b-a) }
		t1Must(t, d(int(got.R), c[1]) <= 4 && d(int(got.G), c[2]) <= 4 && d(int(got.B), c[3]) <= 4, "%s@y=%d = #%02X%02X%02X, want #%02X%02X%02X", label, c[0], got.R, got.G, got.B, c[1], c[2], c[3])
	}
}

func t1WaitCh[T any](t *testing.T, ch <-chan T, desc string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
		var zero T
		return zero
	}
}

func TestShellOverlaysEnvFooterWorkspaceAndBackHeadless(t *testing.T) {
	t.Run("env_strip_states_inline_config_and_footer_popover", func(t *testing.T) {
		wsDir := filepath.Join(t.TempDir(), "workspace")
		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &wsDir})
		var initCalls atomic.Int32
		initStarted, releaseInit := make(chan int32, 8), make(chan struct{})
		t.Cleanup(func() { close(releaseInit) })
		t.Cleanup(core.SetTestInitWorkspace(func(ctx context.Context, _ provisioning.InitWorkspaceOptions) (map[string]any, error) {
			initStarted <- initCalls.Add(1)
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
		s.ctx, s.service, s.settings, s.ready.Workspace.Initialized = t.Context(), svc, svc.Settings(), false
		s.envState = core.EnvironmentState{Phase: core.EnvPhaseIdle, Steps: t1EnvSteps(core.StepDone, core.StepPending, core.StepPending)}
		tt := t1Render(t, s.environmentStrip, 1040, 760)
		runInit := func(btn string, want int32) {
			click(t, tt, btn)
			t1Must(t, t1WaitCh(t, initStarted, btn) == want, "init %s != %d", btn, want)
		}
		requireTexts(t, tt, tr("env.strip.idle_title"), tr("env.action.start_setup"))
		overlayClickSettle(t, tt, tr("env.action.config"))
		requireTexts(t, tt, tr("env.action.hide_config"), tr("settings.workspace.label"))
		t1Must(t, s.envConfigOpen, "inline config open")
		overlayClickSettle(t, tt, tr("env.action.hide_config"))
		requireNoTexts(t, tt, tr("settings.workspace.label"))
		t1Must(t, !s.envConfigOpen, "inline config collapsed")
		runInit(tr("env.action.start_setup"), 1)
		runSteps := t1EnvSteps(core.StepDone, core.StepRunning, core.StepPending)
		runSteps[1].Detail, runSteps[1].Progress = "Syncing workspace", ptr(0.45)
		s.envState = core.EnvironmentState{Phase: core.EnvPhaseRunning, Cancelable: true, Steps: runSteps}
		settleFrames(tt)
		requireTexts(t, tt, trf("env.strip.running_title", "current", 2, "total", 3), "Syncing workspace (45%)", tr("common.cancel"))
		overlayClickSettle(t, tt, tr("common.cancel"))
		t1Must(t, s.envState.Phase == core.EnvPhaseCancelled, "phase = %q", s.envState.Phase)
		requireTexts(t, tt, tr("env.strip.cancelled_title"), tr("env.action.resume_setup"))
		runInit(tr("env.action.resume_setup"), 2)
		_ = svc.CancelEnvironmentSetup()
		failSteps := t1EnvSteps(core.StepDone, core.StepFailed, core.StepPending)
		failSteps[0].Detail, failSteps[1].Detail = "/tmp/ws", "init failed"
		s.envState = core.EnvironmentState{Phase: core.EnvPhaseFailed, Error: &core.ApiError{Code: "io_error", Details: map[string]any{"detail": "workspace permission denied"}}, Steps: failSteps}
		settleFrames(tt)
		requireTexts(t, tt, tr("env.strip.failed_title"), "workspace permission denied", tr("common.retry"))
		runInit(tr("common.retry"), 3)
		_ = svc.CancelEnvironmentSetup()
		ftt := t1Render(t, s.sidebarFooterBar, 900, 600)
		anchor := tr("env.strip.failed_title")
		overlayClickSettle(t, ftt, anchor)
		t1Must(t, s.sidebarEnvOpen, "footer env popover open")
		requireTexts(t, ftt, tr("common.retry"), tr("env.action.config"), "init failed")
		overlayClickSettle(t, ftt, tr("env.action.config"))
		t1Must(t, s.envConfigOpen && !s.sidebarEnvOpen, "config=%v pop=%v", s.envConfigOpen, s.sidebarEnvOpen)
		overlayClickSettle(t, ftt, anchor)
		ftt.Key(0, ui.KeyEscape)
		settleFrames(ftt)
		t1Must(t, !s.sidebarEnvOpen, "Esc closes footer env popover")
	})

	t.Run("footer_popovers_mutual_exclusion_and_ctas", func(t *testing.T) {
		s := readyState("overview")
		s.tasks = []core.RunTask{{TaskId: "t-run", State: "running", Bundle: ptr("zh-core")}, {TaskId: "t-wait", State: "starting", Queued: true, Bundle: ptr("zh-svg-pelican")}}
		s.downloads = []core.DownloadTask{{TaskId: "dl-1", Kind: "model", State: "downloading", TotalBytes: ptr(int64(1000)), DownloadedBytes: 400}}
		s.nodes.tunnels = []remote.TunnelInfo{{TunnelID: "tun-1", NodeID: "node-1", NodeName: "GPU Node", ServiceID: "svc-1", ModelName: "Qwen3", RemotePort: 8080, LocalURL: "http://127.0.0.1:18080"}}
		closedTunnel, workDone := make(chan string, 1), make(chan struct{}, 1)
		s.nodes.closeTunnelFn = func(id string) *core.ApiError { closedTunnel <- id; return nil }
		s.workRefreshHook = func(refreshMask) { workDone <- struct{}{} }
		tt := reactiveTester(s, s.sidebarFooterBar)
		defer tt.Close()
		qAria, dlAria, tunAria := trf("sidebar.status.queue_running_waiting", "running", 1, "waiting", 1), trf("sidebar.status.downloads_active", "count", 1), trf("nodes.tunnels.status", "count", 1)
		openPop := func(label string, flag *bool) {
			overlayClickSettle(t, tt, label)
			if !*flag {
				overlayClickSettle(t, tt, label)
			}
		}
		for _, tc := range []struct {
			aria       string
			flag       *bool
			q, dl, tun bool
			wants      []string
		}{
			{qAria, &s.sidebarQueueOpen, true, false, false, []string{tr("shell.header.task_queue"), tr("sidebar.status.open_benchmarks")}},
			{dlAria, &s.sidebarDownloadOpen, false, true, false, []string{tr("sidebar.status.open_downloads")}},
			{tunAria, &s.nodes.tunnelsOpen, false, false, true, []string{tr("nodes.tunnels.title"), ":8080 → http://127.0.0.1:18080"}},
		} {
			openPop(tc.aria, tc.flag)
			t1Must(t, s.sidebarQueueOpen == tc.q && s.sidebarDownloadOpen == tc.dl && s.nodes.tunnelsOpen == tc.tun, "exclusivity %q", tc.aria)
			requireTexts(t, tt, tc.wants...)
		}
		s.closeSidebarPopoversExcept(&s.notifications().bellOpen)
		s.notifications().bellOpen = true
		s.notify()
		settleFrames(tt)
		t1Must(t, !s.nodes.tunnelsOpen && s.notifications().bellOpen, "bell exclusion")
		openPop(tunAria, &s.nodes.tunnelsOpen)
		overlayClickSettle(t, tt, tr("nodes.tunnels.close")+" · Qwen3")
		t1Must(t, t1WaitCh(t, closedTunnel, "closeTunnelFn") == "tun-1", "closedTunnel")
		<-workDone
		s.nodes.tunnels, s.nodes.tunnelsOpen = nil, false
		s.notify()
		settleFrames(tt)
		for _, nav := range [][3]string{{dlAria, tr("sidebar.status.open_downloads"), "models"}, {qAria, tr("sidebar.status.open_benchmarks"), "benchmarks"}} {
			overlayClickSettle(t, tt, nav[0])
			overlayClickSettle(t, tt, nav[1])
			t1Must(t, !s.sidebarDownloadOpen && !s.sidebarQueueOpen && s.selected == nav[2], "footer CTA -> %q, want %q", s.selected, nav[2])
		}
	})

	t.Run("workspace_live_dots_and_unified_back", func(t *testing.T) {
		s := readyState("overview")
		tt := t1Render(t, s.workspaceModeSwitcher, 260, 120)
		checkDot := func(aria string, wantInf, wantBench bool, trigger func()) {
			t.Helper()
			r := requireFind(t, tt, aria)
			corner, before := ui.Rect{X: r.X + r.W - 12, Y: r.Y + 2, W: 10, H: 10}, tt.Image()
			trigger()
			settleFrames(tt)
			t1Must(t, s.inferenceWorkspaceActive() == wantInf && s.benchmarkWorkspaceActive() == wantBench && t1RegionChanged(before, tt.Image(), corner), "dot %q", aria)
		}
		checkDot(tr("workspace.benchmark.aria"), false, true, func() { s.tasks = []core.RunTask{{TaskId: "live-run", State: "running"}} })
		overlayClickSettle(t, tt, tr("workspace.benchmark.aria"))
		t1Must(t, s.activeWorkspace() == workspaceBenchmark, "activeWorkspace = %q", s.activeWorkspace())
		checkDot(tr("workspace.inference.aria"), true, true, func() {
			s.managedServices = []core.EngineState{runningStandaloneSvc("svc-1", "Qwen3", "llama", "llama-cpp", 4096, 8080)}
		})

		bs := readyState("reports")
		bs.sweeps = []core.SweepRecord{{ID: "sw1", State: core.SweepStateCompleted}}
		btt := t1Render(t, bs.shellLeftHeader, 240, 80)
		checkBack := func(name, label string, ok func() bool) {
			settleFrames(btt)
			overlayClickSettle(t, btt, label)
			t1Must(t, ok(), "back flow %s failed", name)
		}
		bs.reportsTab, bs.openedReport = reportsTabSweeps, &reportViewState{reference: "r1"}
		checkBack("report_detail", tr("reports.detail.back"), func() bool { return bs.openedReport == nil && bs.reportsTab == reportsTabList })
		bs.nodes.compareOpen = true
		checkBack("report_compare", tr("reports.detail.back"), func() bool { return !bs.nodes.compareOpen })
		bs.agentBench = &agentBenchWorkspace{opened: &agentTask{id: "ab1", stage: agentDone}}
		checkBack("agent_result", tr("agent_bench.action.back_history"), func() bool { return bs.agentBench.opened == nil && bs.reportsTab == reportsTabAgentBench })
		bs.openSweep("sw1")
		checkBack("sweep_result", tr("benchmarks.action.back_list"), func() bool { return bs.openedSweepID() == "" })
		bs.selected, bs.reportsTab = "reports", reportsTabSweeps
		bs.openSweepFromReports("sw1", "")
		checkBack("sweep_from_reports", tr("reports.sweeps.back"), func() bool {
			return bs.openedSweepID() == "" && bs.selected == "reports" && bs.reportsTab == reportsTabSweeps
		})
		bs.selected, bs.benchFlowOpen, bs.historyFromFlow = "benchmarks", true, true
		checkBack("bench_flow", tr("benchmarks.action.back_list"), func() bool { return !bs.benchFlowOpen && !bs.historyFromFlow })
	})
}

func TestShellOverlaysNotificationsHeadless(t *testing.T) {
	t.Run("floating_stack_and_bell_inbox", func(t *testing.T) {
		s, actionFired := readyState("chat"), false
		s.pushNotification(studioNotification{Key: "k1", Title: "Notice One", Body: "First", Kind: design.StateInfo})
		s.pushNotification(studioNotification{Key: "k2", Title: "Notice Two", Body: "Second", Kind: design.StateDanger, NeedsDecision: true})
		s.pushNotification(studioNotification{Key: "k3", Title: "Notice Three", Body: strings.Repeat("Diagnostic status message. ", 12), Kind: design.StateWarning, NeedsDecision: true, Primary: &notificationAction{Label: "Inspect Run", OnClick: func() { actionFired = true }}})
		tt := reactiveTester(s, s.studioNotifications)
		defer tt.Close()
		clickF := func(lbl string) { click(t, tt, lbl); bumpTestTester(tt); tt.Frame() }
		esc := func() { tt.Key(0, ui.KeyEscape); tt.Frame() }

		btn := requireRole(t, tt, ui.RoleButton, "Notice Three")
		tt.MoveTo(ui.Point{X: btn.Bounds.X + 12, Y: btn.Bounds.Y + 12})
		tt.Frame()
		tt.Advance(design.CardOpenDelay + 20*time.Millisecond)
		tt.Frame()
		nc := s.notifications()
		t1Must(t, nc.hoverExpanded || nc.tappedExpanded, "hover expand")
		requireTexts(t, tt, tr("notif.clear_all"), tr("common.show_more"), "Inspect Run")
		clickF(tr("common.show_more"))
		requireRole(t, tt, ui.RoleButton, tr("common.show_less"))
		clickF(tr("common.show_less"))
		clickF("Inspect Run")
		t1Must(t, actionFired && len(nc.screenItems()) == 2, "action=%v screen=%d", actionFired, len(nc.screenItems()))
		esc()
		t1Must(t, !nc.hoverExpanded && !nc.tappedExpanded, "Esc collapse")
		t1Must(t, tt.Focus(trf("notif.dismiss_title", "title", "Notice Two")) == nil, "focus collapsed")
		tt.Frame()
		esc()
		t1Must(t, len(nc.screenItems()) == 1, "Esc focused dismiss")
		s.pushNotification(studioNotification{Key: "k4", Title: "Notice Four", Body: "4", Kind: design.StateInfo})
		s.pushNotification(studioNotification{Key: "k5", Title: "Notice Five", Body: "5", Kind: design.StateInfo})
		s.notify()
		tt.Frame()
		clickF(trf("notif.dismiss_title", "title", "Notice Five"))
		tt.MoveTo(ui.Point{X: 5, Y: 5})
		fourBtn := requireRole(t, tt, ui.RoleButton, "Notice Four")
		tt.ClickAt(ui.Point{X: fourBtn.Bounds.X + 16, Y: fourBtn.Bounds.Y + 16})
		tt.Frame()
		t1Must(t, nc.tappedExpanded, "tap-expand")
		clickF(tr("notif.clear_all"))
		t1Must(t, len(nc.screenItems()) == 0, "Clear All")
		bs, inboxAction := readyState("chat"), false
		bs.pushNotification(studioNotification{Key: "i1", Title: "Alert Alpha", Body: "Review", Kind: design.StateDanger, NeedsDecision: true})
		bs.pushNotification(studioNotification{Key: "i2", Title: "Alert Beta", Body: "Act", Kind: design.StateWarning, NeedsDecision: true, Primary: &notificationAction{Label: "Fix Now", OnClick: func() { inboxAction = true }}})
		bs.pushNotification(studioNotification{Key: "i3", Title: "Info Gamma", Body: "Passive", Kind: design.StateSuccess})
		btt := t1Render(t, bs.sidebarFooterBar, 960, 640)
		overlayClickSettle(t, btt, trf("notif.bell_unread", "count", 2))
		bnc := bs.notifications()
		requireTexts(t, btt, tr("notif.title"), tr("notif.mark_all_read"), "Alert Alpha", "Alert Beta", "Fix Now")
		overlayClickSettle(t, btt, "Fix Now")
		t1Must(t, inboxAction && !bnc.bellOpen, "inbox action")
		overlayClickSettle(t, btt, trf("notif.bell_unread", "count", 1))
		overlayClickSettle(t, btt, trf("notif.dismiss_title", "title", "Info Gamma"))
		overlayClickSettle(t, btt, tr("notif.mark_all_read"))
		t1Must(t, bs.visibleAttentionUnreadCount() == 0 && len(bnc.inboxItems()) == 0, "mark_all_read")
		requireTexts(t, btt, tr("notif.empty"))
	})

	t.Run("suppression_dedupe_policy_settings_and_regressions", func(t *testing.T) {
		s := readyState("benchmarks")
		t1IngestRaw(s, "run.state", `{"task":{"task_id":"t1","kind":"agent_bench","state":"done"}}`, "sweep.updated", `{"id":"sw1","state":"completed","label":"Qwen3"}`, "report.created", `{"source":"benchmark","report":{"report_id":"r1"}}`)
		s.selected = "chat"
		t1IngestRaw(s, "run.state", `{"task":{"task_id":"t2","state":"done","sweep_id":"sw1"}}`, "run.state", `{"task":{"task_id":"t3","state":"done","auto_report":true,"bundle":"core"}}`, "run.state", `{"task":{"task_id":"t4","state":"cancelled"}}`, "report.created", `{"source":"sweep","report":{"report_id":"rs"}}`, "report.created", `{"source":"manual","report":{"report_id":"rm"}}`, "sweep.updated", `{"id":"swc","state":"cancelled"}`)
		s.applyEngineUpdatesStatus(core.EngineUpdatesStatus{State: core.EngineUpdateCheckReady, UpdatableCount: 2, Updates: map[string]core.EngineUpdateInfo{"llama": {Engine: "llama", HasUpdate: true}}}, false)
		t1Must(t, len(s.notifications().items) == 0, "suppressed=%d", len(s.notifications().items))
		t1IngestRaw(s, "report.created", `{"source":"benchmark","report":{"report_id":"r2"}}`, "sweep.updated", `{"id":"sw2","state":"completed","label":"Qwen3"}`)
		t1Must(t, len(s.notifications().items) == 2, "cross-page=%d", len(s.notifications().items))
		ds := readyState("models")
		t1IngestRaw(ds, "download.state", `{"task":{"task_id":"dm1","kind":"model","state":"done","out_name":"q.gguf"}}`, "download.state", `{"task":{"task_id":"dmf","kind":"model","state":"failed","out_name":"mf.gguf"}}`, "download.state", `{"task":{"task_id":"de1","kind":"engine_install","state":"done","out_name":"omlx"}}`)
		ds.selected = "engines"
		t1IngestRaw(ds, "download.state", `{"task":{"task_id":"def","kind":"engine_install","state":"failed","out_name":"ef"}}`, "download.state", `{"task":{"task_id":"de2","kind":"engine_install","state":"done","out_name":"strata"}}`)
		ds.selected = "overview"
		t1IngestRaw(ds, "download.state", `{"task":{"task_id":"dm2","kind":"model","state":"done","out_name":"m2.gguf"}}`, "download.state", `{"task":{"task_id":"dm3","kind":"model","state":"failed","out_name":"m3.gguf"}}`)
		ds.selected, ds.engine = "chat", "llama-cpp"
		inel := `{"engine":"llama-cpp","eligibility":{"state":"ineligible","reason":"missing_binary"}}`
		t1IngestRaw(ds, "engine.check", inel, "engine.check", inel)
		t1Must(t, len(ds.notifications().items) == 6, "deduped=%d", len(ds.notifications().items))
		t1IngestRaw(ds, "engine.check", `{"engine":"llama-cpp","eligibility":{"state":"eligible"}}`)
		t1Must(t, len(ds.notifications().inboxItems()) == 5, "eligible clears warning")
		ps, base := readyState("chat"), time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
		pnc := ps.notifications()
		expire := func(d time.Duration) {
			pnc.advanceScreenTimers(base, maxVisibleScreenNotifications, false)
			pnc.advanceScreenTimers(base.Add(d+time.Second), maxVisibleScreenNotifications, false)
		}
		ps.pushNotification(studioNotification{Key: "ok1", Title: "Done", Kind: design.StateSuccess, CreatedAt: base})
		expire(defaultNotificationScreenDuration)
		ps.pushNotification(studioNotification{Key: "ok1", Title: "Done", Kind: design.StateSuccess, CreatedAt: base.Add(10 * time.Second)})
		t1Must(t, len(pnc.screenItems()) == 0 && pnc.unreadCount() == 0, "expired passive")
		ps.pushNotification(studioNotification{Key: "err1", Title: "Fail", Kind: design.StateDanger, NeedsDecision: true, CreatedAt: base})
		expire(attentionNotificationScreenDuration)
		t1Must(t, pnc.attentionUnreadCount() == 1 && pnc.unreadCount() == 1, "expired attention")
		doneEv, failEv := core.Event{Type: "run.state", Data: json.RawMessage(`{"task":{"state":"done"}}`)}, core.Event{Type: "run.state", Data: json.RawMessage(`{"task":{"state":"failed"}}`)}
		sweepEngFail := core.Event{Type: "engine.state", Data: json.RawMessage(`{"engine":{"state":"failed","sweep_id":"sw1"}}`)}
		ps.notificationMode = core.NotificationModeErrors
		before := len(pnc.items)
		ps.pushNotification(studioNotification{Key: "ok2", Title: "Done2", Kind: design.StateSuccess})
		ps.pushNotification(studioNotification{Key: "err2", Title: "Fail2", Kind: design.StateDanger, NeedsDecision: true})
		t1Must(t, len(pnc.items) == before+1 && ps.shouldSuppressOSNotification(doneEv) && !ps.shouldSuppressOSNotification(failEv), "errors_only policy")
		ps.notificationMode = core.NotificationModeMuted
		t1Must(t, ps.shouldSuppressOSNotification(failEv), "muted OS")
		svc, _ := newTestService(t, core.UserSettings{})
		ss := readyState("settings")
		ss.ctx, ss.service, ss.settings, ss.notificationMode = t.Context(), svc, svc.Settings(), svc.NotificationMode()
		waitUpd := withWindowUpdates(ss, 4)
		ss.engineUpdateStatus = core.EngineUpdatesStatus{State: core.EngineUpdateCheckReady, UpdatableCount: 1}
		navTT := t1Render(t, ss.leftNav, 260, 720)
		wantEng := tr("nav.engines") + pick(func() bool { c, _ := ss.sidebarNavCount("engines"); return c != "" }(), func() string { c, _ := ss.sidebarNavCount("engines"); return " · " + c }(), "") + " · " + trf("nav.engines.updates_available", "count", 1)
		requireRole(t, navTT, ui.RoleButton, wantEng)
		stt := t1Render(t, ss.view, 1120, 1500)
		overlayClickSettle(t, stt, tr("settings.tab.desktop"))
		click(t, stt, tr("settings.notifications.errors_only"))
		ss.waitNotificationModePersist()
		waitUpd(t, 1)
		t1Must(t, svc.NotificationMode() == core.NotificationModeErrors && ss.shouldSuppressOSNotification(doneEv) && !ss.shouldSuppressOSNotification(failEv) && ss.shouldSuppressOSNotification(sweepEngFail), "settings persist")
		rs := readyState("chat")
		rs.engineStartToastID = "start-managed-engine"
		t1IngestRaw(rs,
			"engine.state", `{"engine":{"service_id":"sw","sweep_id":"sw1","state":"failed"}}`, "engine.state", `{"engine":{"service_id":"a","state":"failed"}}`,
			"engine.state", `{"engine":{"service_id":"b","state":"failed"}}`, "engine.state", `{"engine":{"service_id":"a","state":"running"}}`,
			"engine.state", `{"engine":{"service_id":"o","state":"orphaned"}}`, "engine.state", `{"engine":{"service_id":"o","state":"stopped"}}`,
		)
		t1Must(t, rs.engineStartToastID == "" && len(rs.notifications().inboxItems()) == 1, "engine state isolation")
		r2 := readyState("reports")
		t1IngestRaw(r2, "run.state", `{"task":{"task_id":"t-inc","state":"done","auto_report":true,"bundle":"core","exit":{"exit_code":3,"completeness":"incomplete"}}}`)
		r2.task = benchmarkTask{stage: "report", bindings: &benchmarkBindings{}}
		r2.finishBenchmarkRunUI(core.Err("cli_error"))
		t1IngestRaw(r2, "sweep.updated", `{"id":"swr","state":"interrupted","label":"Qwen3"}`)
		r2.notifications().items[0].VisibleOnScreen, r2.selected = false, "benchmarks"
		t1IngestRaw(r2, "sweep.updated", `{"id":"swr","state":"running","label":"Qwen3"}`)
		r2.selected = "chat"
		t1IngestRaw(r2, "sweep.updated", `{"id":"swr","state":"interrupted","label":"Qwen3"}`)
		top := r2.notifications().items[0]
		t1Must(t, top.Key == "sweep:swr:interrupted" && top.VisibleOnScreen && len(r2.notifications().inboxItems()) == 3, "sweep re-interrupt")
		r2.changeNotificationMode(core.NotificationModeMuted)
		t1Must(t, len(r2.notifications().screenItems()) == 0 && r2.visibleAttentionUnreadCount() == 0 && len(r2.notifications().inboxItems()) == 3, "non-destructive mute")
		r2.changeNotificationMode(core.NotificationModeAll)
		t1Must(t, r2.visibleAttentionUnreadCount() == 3, "unmute restores badge")
	})
}

func TestShellOverlaysToastsAndUpdateHeaderHeadless(t *testing.T) {
	t.Run("toast_passthrough_interactive_rebuild_and_hover_restore", func(t *testing.T) {
		s, underClicks, undone, viewed := readyState("overview"), 0, false, false
		tt := reactiveTester(s, func() {
			s.flushToasts()
			studioToasts()
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Start), style.Padding(12, 0, 0, 0)).Children(func() {
				ui.Button("Underlying Control").Style(style.Width(220), style.Height(36)).OnClick(func() { underClicks++ })
			})
		})
		defer tt.Close()
		do := func(fn func()) { fn(); s.notify(); settleFrames(tt) }
		do(func() { s.enqueueStatusToast("Catalog synced") })
		requireRole(t, tt, ui.RoleStatus, "Catalog synced")
		click(t, tt, "Underlying Control")
		do(func() { s.enqueueProgressToast("p1", "Generating report...") })
		click(t, tt, "Underlying Control")
		t1Must(t, underClicks == 2, "passive pass-through=%d", underClicks)
		do(func() { s.resolveProgressToast("p1", "Report ready", "View Report", func() { viewed = true }) })
		overlayClickSettle(t, tt, "View Report")
		t1Must(t, viewed, "resolved progress action")
		do(func() { s.enqueueProgressToast("p2", "Exporting...") })
		do(func() { s.failProgressToast("p2", "Export failed") })
		requireTexts(t, tt, "Export failed")
		requireNoTexts(t, tt, "Exporting...")
		do(func() {
			s.enqueueActionToast("u1", "Preset deleted", "Undo", "Preset restored", 6*time.Second, func() { undone = true; s.notify() })
			s.notify()
		})
		s.notify()
		settleFrames(tt)
		undoRect := requireFind(t, tt, "Undo")
		tt.MoveTo(undoRect.Center())
		tt.Frame()
		tt.ClickAt(undoRect.Center())
		settleFrames(tt)
		t1Must(t, undone, "Undo callback")
		requireTexts(t, tt, "Preset restored")
		click(t, tt, "Underlying Control")
		t1Must(t, underClicks == 3, "post-restore pass-through")
		tt.MoveTo(ui.Point{X: 10, Y: 280})
		tt.Advance(3 * time.Second)
		settleFrames(tt)
		requireNoTexts(t, tt, "Preset restored")
		do(func() { s.enqueueActionToast("u2", "Item archived", "Undo", "", 6*time.Second, func() {}) })
		overlayClickSettle(t, tt, tr("common.toast.dismiss"))
		requireNoTexts(t, tt, "Item archived")
		click(t, tt, "Underlying Control")
		t1Must(t, underClicks == 4, "post-dismiss pass-through")
	})

	t.Run("full_shell_toast_theme_dark_switch_and_hover_countdown", func(t *testing.T) {
		s := readyState("overview")
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
		tt := ui.NewTester(func() { c := ui.Current(); s.updateWindow = func(f func()) { c.Post(f) }; view() }, 1280, 900)
		defer tt.Close()
		settleFrames(tt)
		upd := func(fn func()) { s.updateView(fn); settleFrames(tt) }
		upd(func() { s.enqueueProgressToast("prog-theme", "Theme toast...") })
		t1AssertToastColors(t, tt, "Theme toast...", 0xDC, 0xE1, 0xEA, 0xFF, 0xFF, 0xFF)
		tt.SetDark(true)
		settleFrames(tt)
		t1AssertToastColors(t, tt, "Theme toast...", 0x34, 0x3B, 0x49, 0x24, 0x29, 0x34)
		upd(func() { s.enqueueStatusToast("Fresh dark toast") })
		t1AssertToastColors(t, tt, "Fresh dark toast", 0x34, 0x3B, 0x49, 0x24, 0x29, 0x34)
		tt.SetDark(false)
		tick := func(n int) {
			for range n {
				tt.Advance(250 * time.Millisecond)
				tt.Frame()
			}
		}
		cd := func() string {
			texts := tt.Texts()
			if i := slices.Index(texts, "Engine removed"); i >= 0 && i+1 < len(texts) {
				return texts[i+1]
			}
			return ""
		}
		upd(func() {
			s.enqueueActionToast("undo-ring", "Engine removed", "Undo", "Restored", 6*time.Second, func() {})
		})
		tick(12)
		t1Must(t, cd() == "2", "pre-hover=%q", cd())
		tt.MoveTo(requireFind(t, tt, "Undo").Center())
		tt.Frame()
		upd(func() {})
		tt.SetDark(true)
		settleFrames(tt)
		tick(2)
		t1Must(t, cd() == "2", "hovered/dark=%q", cd())
		tt.MoveTo(ui.Point{X: 10, Y: 850})
		tick(4)
		t1Must(t, cd() == "1", "unhover=%q", cd())
		tick(8)
		requireNoTexts(t, tt, "Engine removed")
	})

	t.Run("update_header_download_apply_compact_workloads_race_and_stale_clear", func(t *testing.T) {
		rel, seq := testUpdateRelease("0.9.9"), uint64(0)
		mkUpd := func(st string, w core.UpdateActiveWorkloads) core.UpdateState {
			seq++
			return core.UpdateState{State: st, Seq: seq, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel, Workloads: w}
		}
		svc, _ := newTestService(t, core.UserSettings{})
		s := readyState("overview")
		s.ctx = t.Context()
		waitUpd := withWindowUpdates(s, 6)
		applyCalls, gotConfirm := 0, false
		okApply := func(_ context.Context, c bool) (core.UpdateState, error) {
			applyCalls++
			gotConfirm = c
			return mkUpd(core.UpdateApplying, core.UpdateActiveWorkloads{}), nil
		}
		dl := mkUpd(core.UpdateDownloading, core.UpdateActiveWorkloads{})
		dl.DownloadedBytes, dl.TotalBytes = 50, ptr(int64(100))
		s.applyUpdateState(dl)
		s.updateApplyFn = okApply
		tt := t1Render(t, s.view, 1120, 820)
		clickApply := func(tester *ui.Tester, lbl string) { click(t, tester, lbl); waitUpd(t, 1); settleFrames(tester) }
		setReady := func(w core.UpdateActiveWorkloads) {
			u := mkUpd(core.UpdateReadyToApply, w)
			u.DownloadedBytes, u.TotalBytes = 100, ptr(int64(100))
			s.applyUpdateState(u)
			settleFrames(tt)
		}
		dlLabel := trf("update.badge.downloading_pct", "pct", "50")
		overlayClickSettle(t, tt, dlLabel)
		t1Must(t, s.updateDialogOpen, "downloading badge opens dialog")
		s.updateDialogOpen = false
		setReady(core.UpdateActiveWorkloads{})
		t1Must(t, !s.updateDialogOpen, "ready must not auto-open dialog")
		requireNoRole(t, tt, ui.RoleButton, tr("update.action.later"))
		requireNoRole(t, tt, ui.RoleButton, dlLabel)
		clickApply(tt, tr("update.action.restart_to_update"))
		t1Must(t, applyCalls == 1 && !gotConfirm && !s.updateDialogOpen, "idle apply")
		requireRole(t, tt, ui.RoleButton, tr("update.badge.applying"))
		s.applyUpdateState(mkUpd(core.UpdateReadyToApply, core.UpdateActiveWorkloads{}))
		ctt := t1Render(t, func() { s.updateHeaderBadgeCompact(true, false) }, 360, 120)
		clickApply(ctt, trf("update.tooltip.restart_to_update_version", "version", "0.9.9"))
		t1Must(t, applyCalls == 2 && !gotConfirm, "compact apply")
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		setReady(core.UpdateActiveWorkloads{ActiveRuns: 1})
		overlayClickSettle(t, tt, tr("update.action.restart_to_update"))
		t1Must(t, applyCalls == 2 && s.updateDialogOpen, "active workloads hold apply")
		requireRole(t, tt, ui.RoleButton, tr("update.action.stop_and_install"))
		overlayClickSettle(t, tt, tr("update.action.later"))
		t1Must(t, !s.updateDialogOpen, "Later closes dialog")
		setReady(core.UpdateActiveWorkloads{})
		s.updateApplyFn = func(context.Context, bool) (core.UpdateState, error) {
			return mkUpd(core.UpdateReadyToApply, core.UpdateActiveWorkloads{ActiveDownloads: 1}), core.ErrUpdateWorkloadActive
		}
		clickApply(tt, tr("update.action.restart_to_update"))
		t1Must(t, s.updateDialogOpen, "workload race opens dialog")
		requireRole(t, tt, ui.RoleButton, tr("update.action.stop_and_install"))
		s.updateDialogOpen, s.service, s.updateApplyFn = false, svc, okApply
		evt := core.Event{Type: "download.state", Data: json.RawMessage(`{"task":{"task_id":"dl-1","kind":"model","state":"failed","out_name":"q.gguf"}}`)}
		mask, all := refreshMaskForEvent(evt)
		t1Must(t, !all && mask == refreshNone, "failed download.state is refreshNone")
		s.ingestCoreEvents([]core.Event{evt})
		t1Must(t, !s.effectiveUpdateWorkloads().Any(), "failed download clears stale workloads")
		setReady(core.UpdateActiveWorkloads{ActiveDownloads: 1})
		clickApply(tt, tr("update.action.restart_to_update"))
		t1Must(t, applyCalls == 3 && !gotConfirm && !s.updateDialogOpen, "direct idle apply after download failure")
	})
}

func TestSidebarEngineUpdateIndicatorVisible(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := readyState("overview")
	s.engineUpdateStatus = core.EngineUpdatesStatus{State: core.EngineUpdateCheckReady}
	tt := t1Render(t, s.view, 1120, 820)
	navBtn := requireRole(t, tt, ui.RoleButton, tr("nav.engines"))
	before := tt.Image()
	b := navBtn.Bounds
	s.engineUpdateStatus = core.EngineUpdatesStatus{
		State:          core.EngineUpdateCheckReady,
		UpdatableCount: 1,
		Updates:        map[string]core.EngineUpdateInfo{"llama-cpp": {Engine: "llama-cpp", HasUpdate: true}},
	}
	s.notify()
	settleFrames(tt)
	after := tt.Image()
	diff := 0
	for y := max(0, int(b.Y)); y < min(after.Bounds().Max.Y, int(b.Y+b.H)); y++ {
		for x := max(0, int(b.X)); x < min(after.Bounds().Max.X, int(b.X+b.W)); x++ {
			if before.At(x, y) != after.At(x, y) {
				diff++
			}
		}
	}
	t1Must(t, diff > 0, "sidebar engines nav row rendered 0 changed pixels when engine update became available")
}

func TestSidebarEnginePopoverLayoutAndActionsHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	const longModel = "Qwen4-35B-A3B-UD-Q4_K_XL-00001-of-00002.gguf"

	t.Run("idle_need_candidate_single_line_meta_and_aligned_footer", func(t *testing.T) {
		s := readyState("benchmarks")
		s.engine = "Splash · 1.9.1"
		s.model = longModel
		s.engineState = core.EngineState{State: "stopped", Family: "splash"}
		s.sidebarServiceOpen = true
		tt := t1Render(t, s.view, 980, 720)
		requireTexts(t, tt, tr("engine.card.title"), stateLabel("stopped"), "Splash", tr("engine.notice.need_candidate"))
		openSvc := requireRole(t, tt, ui.RoleButton, tr("sidebar.status.open_services"))
		goBench := requireRole(t, tt, ui.RoleButton, tr("services.empty.go_benchmarks"))
		dy := openSvc.Bounds.Y - goBench.Bounds.Y
		if dy < 0 {
			dy = -dy
		}
		t1Must(t, dy <= 4, "footer buttons must share one row: openServices=%+v goBenchmarks=%+v", openSvc.Bounds, goBench.Bounds)
		t1Must(t, openSvc.Bounds.X < goBench.Bounds.X, "open services should sit left of primary CTA")

		overlayClickSettle(t, tt, tr("services.empty.go_benchmarks"))
		t1Must(t, !s.sidebarServiceOpen && s.benchFlowOpen, "go benchmarks CTA closes popover and opens flow")

		s.benchFlowOpen, s.sidebarServiceOpen = false, true
		s.notify()
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("sidebar.status.open_services"))
		t1Must(t, !s.sidebarServiceOpen && s.selected == "services", "open services navigates to services")
	})

	t.Run("running_failed_log_and_orphaned_footer_states", func(t *testing.T) {
		s := readyState("benchmarks")
		s.engineState = core.EngineState{
			State:       "running",
			Family:      "splash",
			Model:       "/models/" + longModel,
			ContextSize: 32768,
			Pid:         42001,
			Candidate:   "/ws/candidates/zh-core-default.toml",
			Endpoint:    "http://127.0.0.1:8080",
		}
		s.sidebarServiceOpen = true
		tt := t1Render(t, s.view, 980, 720)
		requireTexts(t, tt, stateLabel("running"), "http://127.0.0.1:8080", "zh-core-default.toml")
		requireRole(t, tt, ui.RoleButton, tr("shell.header.stop_engine.label"))
		requireRole(t, tt, ui.RoleButton, tr("sidebar.status.open_services"))

		s.candidate = "/ws/candidates/zh-core-default.toml"
		s.engineState = core.EngineState{
			State:   "failed",
			Family:  "splash",
			Model:   "/models/" + longModel,
			LogPath: "/tmp/splash.log",
			Error:   &core.ApiError{Code: "engine_crashed", Message: "exit status 1"},
		}
		s.notify()
		settleFrames(tt)
		logBtn := requireRole(t, tt, ui.RoleButton, tr("common.action.open_log"))
		svcBtn := requireRole(t, tt, ui.RoleButton, tr("sidebar.status.open_services"))
		dy := logBtn.Bounds.Y - svcBtn.Bounds.Y
		if dy < 0 {
			dy = -dy
		}
		t1Must(t, dy <= 4, "failed footer log and services buttons must align: log=%+v svc=%+v", logBtn.Bounds, svcBtn.Bounds)

		s.engineState = core.EngineState{State: "orphaned", Family: "splash", Model: "/models/" + longModel, Pid: 41990}
		s.notify()
		settleFrames(tt)
		requireRole(t, tt, ui.RoleButton, tr("notif.action.resolve"))
		requireNoRole(t, tt, ui.RoleButton, tr("sidebar.status.open_services"))
		overlayClickSettle(t, tt, tr("notif.action.resolve"))
		t1Must(t, !s.sidebarServiceOpen && s.selected == "services", "resolve orphan closes popover and opens services")
	})
}
