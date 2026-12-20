package pages

import (
	"encoding/json"
	"inferyard/studio/internal/design"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func coreEventJSON(t *testing.T, typ string, payload any) core.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal %s: %v", typ, err)
	}
	return core.Event{Type: typ, Data: raw}
}

func TestNotificationsSuppressByPageAndNoiseFilters(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("benchmarks")
	// On benchmarks page, run/sweep/report completions should not pop in-app cards.
	s.ingestCoreEvent(coreEventJSON(t, "run.state", map[string]any{
		"task": map[string]any{"task_id": "t1", "kind": "context_speed", "state": "done"},
	}))
	s.ingestCoreEvent(coreEventJSON(t, "sweep.updated", map[string]any{
		"id": "sw-1", "state": core.SweepStateCompleted, "label": "Qwen3",
	}))
	s.ingestCoreEvent(coreEventJSON(t, "report.created", map[string]any{
		"source": core.ReportEventSourceBenchmark,
		"report": map[string]any{"report_id": "rep-1"},
	}))
	if got := len(s.notifications().items); got != 0 {
		t.Fatalf("expected no in-app notifications while on benchmarks page, got %d", got)
	}

	// Switch to chat: sweep sub-runs, auto-report bundle runs, cancelled runs,
	// manual/sweep reports and background engine updates still stay silent.
	s.selected = "chat"
	s.ingestCoreEvent(coreEventJSON(t, "run.state", map[string]any{
		"task": map[string]any{"task_id": "t2", "state": "done", "sweep_id": "sw-1"},
	}))
	s.ingestCoreEvent(coreEventJSON(t, "run.state", map[string]any{
		"task": map[string]any{"task_id": "t3", "state": "done", "auto_report": true, "bundle": "core"},
	}))
	s.ingestCoreEvent(coreEventJSON(t, "run.state", map[string]any{
		"task": map[string]any{"task_id": "t4", "state": "cancelled"},
	}))
	s.ingestCoreEvent(coreEventJSON(t, "report.created", map[string]any{
		"source": core.ReportEventSourceSweep,
		"report": map[string]any{"report_id": "rep-sweep"},
	}))
	s.ingestCoreEvent(coreEventJSON(t, "report.created", map[string]any{
		"source": core.ReportEventSourceManual,
		"report": map[string]any{"report_id": "rep-manual"},
	}))
	s.ingestCoreEvent(coreEventJSON(t, "sweep.updated", map[string]any{
		"id": "sw-cancel", "state": core.SweepStateCancelled,
	}))
	s.applyEngineUpdatesStatus(core.EngineUpdatesStatus{
		State:          core.EngineUpdateCheckReady,
		UpdatableCount: 2,
		Updates: map[string]core.EngineUpdateInfo{
			"llama": {Engine: "llama", Family: "llama-cpp", HasUpdate: true, LatestVersion: "b5000"},
		},
	}, false)
	if got := len(s.notifications().items); got != 0 {
		t.Fatalf("expected noisy/subtask/engine-update events not to pop cards, got %d", got)
	}

	// Genuine cross-page completion (benchmark report + completed sweep) notifies once each.
	s.ingestCoreEvent(coreEventJSON(t, "report.created", map[string]any{
		"source": core.ReportEventSourceBenchmark,
		"report": map[string]any{"report_id": "rep-2"},
	}))
	s.ingestCoreEvent(coreEventJSON(t, "sweep.updated", map[string]any{
		"id": "sw-2", "state": core.SweepStateCompleted, "label": "Qwen3",
	}))
	if got := len(s.notifications().items); got != 2 {
		t.Fatalf("expected 2 summarized cross-page notifications, got %d", got)
	}
}

func TestDownloadAndEngineCheckNotificationsDedupeAndSuppress(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("models")
	s.ingestCoreEvent(coreEventJSON(t, "download.state", map[string]any{
		"task": core.DownloadTask{TaskId: "dl-m1", Kind: "model", State: "done", OutName: "qwen.gguf"},
	}))
	if len(s.notifications().items) != 0 {
		t.Fatalf("expected model download completion suppressed on models page")
	}

	// Engine download still notifies while user is on models page.
	s.ingestCoreEvent(coreEventJSON(t, "download.state", map[string]any{
		"task": core.DownloadTask{TaskId: "dl-e1", Kind: "engine_install", State: "done", OutName: "omlx"},
	}))
	if len(s.notifications().items) != 1 {
		t.Fatalf("expected engine download notification on models page, got %d", len(s.notifications().items))
	}

	// On overview page, successful download is suppressed but failure still alerts.
	s.selected = "overview"
	s.ingestCoreEvent(coreEventJSON(t, "download.state", map[string]any{
		"task": core.DownloadTask{TaskId: "dl-m2", Kind: "model", State: "done", OutName: "m2.gguf"},
	}))
	if len(s.notifications().items) != 1 {
		t.Fatalf("expected overview download success suppressed, got %d", len(s.notifications().items))
	}
	s.ingestCoreEvent(coreEventJSON(t, "download.state", map[string]any{
		"task": core.DownloadTask{TaskId: "dl-m3", Kind: "model", State: "failed", OutName: "m3.gguf"},
	}))
	if len(s.notifications().items) != 2 {
		t.Fatalf("expected overview download failure to notify, got %d", len(s.notifications().items))
	}

	// Engine check ineligible notifies only on transition, never re-pops for repeated checks.
	s.selected = "chat"
	s.engine = "llama-cpp"
	ineligibleEv := coreEventJSON(t, "engine.check", map[string]any{
		"engine":      "llama-cpp",
		"eligibility": core.EngineEligibility{State: core.EngineCheckIneligible, Reason: "missing_binary"},
	})
	s.ingestCoreEvent(ineligibleEv)
	s.ingestCoreEvent(ineligibleEv)
	if len(s.notifications().items) != 3 {
		t.Fatalf("expected repeated ineligible checks to notify once, got %d", len(s.notifications().items))
	}
	// Becoming eligible clears the previous warning and resets transition memory.
	s.ingestCoreEvent(coreEventJSON(t, "engine.check", map[string]any{
		"engine":      "llama-cpp",
		"eligibility": core.EngineEligibility{State: core.EngineCheckEligible},
	}))
	if len(s.notifications().inboxItems()) != 2 {
		t.Fatalf("expected eligible check to dismiss old engine-check warning, inbox=%d", len(s.notifications().inboxItems()))
	}
}

func TestNotificationReadPolicyModesAndOSSuppression(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("chat")
	base := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	s.pushNotification(studioNotification{Key: "ok-1", Title: "Done", Kind: design.StateSuccess, CreatedAt: base})
	nc := s.notifications()
	if nc.attentionUnreadCount() != 0 {
		t.Fatalf("passive notification should not count toward attention window title badge")
	}

	// Expiring passive notification marks it read so no persistent badge remains.
	nc.advanceScreenTimers(base, maxVisibleScreenNotifications, false)
	nc.advanceScreenTimers(base.Add(defaultNotificationScreenDuration+time.Second), maxVisibleScreenNotifications, false)
	if len(nc.screenItems()) != 0 || nc.unreadCount() != 0 {
		t.Fatalf("expected expired passive notification hidden and read, screen=%d unread=%d", len(nc.screenItems()), nc.unreadCount())
	}

	// Re-pushing identical key+content after expiry must not resurrect on screen.
	s.pushNotification(studioNotification{Key: "ok-1", Title: "Done", Kind: design.StateSuccess, CreatedAt: base.Add(10 * time.Second)})
	if len(nc.screenItems()) != 0 {
		t.Fatalf("expected identical expired notification not to resurrect on screen")
	}

	// Attention notification stays unread after screen timeout and drives attention badge.
	s.pushNotification(studioNotification{Key: "err-1", Title: "Failed", Kind: design.StateDanger, NeedsDecision: true, CreatedAt: base})
	nc.advanceScreenTimers(base, maxVisibleScreenNotifications, false)
	nc.advanceScreenTimers(base.Add(attentionNotificationScreenDuration+time.Second), maxVisibleScreenNotifications, false)
	if nc.attentionUnreadCount() != 1 || nc.unreadCount() != 1 {
		t.Fatalf("expected expired attention notification to stay unread, attn=%d unread=%d", nc.attentionUnreadCount(), nc.unreadCount())
	}

	// Notification modes govern both in-app pushes and background OS suppression.
	s.notificationMode = core.NotificationModeErrors
	before := len(nc.items)
	s.pushNotification(studioNotification{Key: "ok-2", Title: "Done 2", Kind: design.StateSuccess})
	if len(nc.items) != before {
		t.Fatalf("errors_only mode must drop passive in-app notifications")
	}
	s.pushNotification(studioNotification{Key: "err-2", Title: "Failed 2", Kind: design.StateDanger, NeedsDecision: true})
	if len(nc.items) != before+1 {
		t.Fatalf("errors_only mode must allow danger in-app notifications")
	}

	doneRunEv := coreEventJSON(t, "run.state", map[string]any{"task": map[string]any{"state": "done"}})
	failedRunEv := coreEventJSON(t, "run.state", map[string]any{"task": map[string]any{"state": "failed"}})
	if !s.shouldSuppressOSNotification(doneRunEv) {
		t.Fatalf("errors_only mode should suppress non-error OS notifications")
	}
	if s.shouldSuppressOSNotification(failedRunEv) {
		t.Fatalf("errors_only mode should allow failed run OS notifications when unfocused")
	}

	s.notificationMode = core.NotificationModeMuted
	if !s.shouldSuppressOSNotification(failedRunEv) {
		t.Fatalf("muted mode must suppress all OS notifications")
	}
	before = len(nc.items)
	s.pushNotification(studioNotification{Key: "err-3", Title: "Failed 3", Kind: design.StateDanger, NeedsDecision: true})
	if len(nc.items) != before {
		t.Fatalf("muted mode must suppress all in-app notifications")
	}
}

func TestNotificationModeSettingsAndSidebarEngineUpdateDot(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	svc, apiErr := core.New(t.Context(), core.Options{
		SettingsPath:  filepath.Join(t.TempDir(), "settings.json"),
		HostStatePath: filepath.Join(t.TempDir(), "host.json"),
	})
	if apiErr != nil {
		t.Fatalf("core.New: %+v", apiErr)
	}
	s := readyState("settings")
	s.ctx = t.Context()
	s.service = svc
	s.settings = svc.Settings()
	s.notificationMode = svc.NotificationMode()
	drainUpdates := withWindowUpdates(s, 4)
	s.engineUpdateStatus = core.EngineUpdatesStatus{
		State:          core.EngineUpdateCheckReady,
		UpdatableCount: 1,
	}

	// Sidebar engines nav item surfaces update availability without popping notification cards.
	navTT := renderThemed(s.leftNav, 260, 720)
	settleFrames(navTT)
	if len(s.notifications().items) != 0 {
		t.Fatalf("expected no popup cards for engine updates, got %d", len(s.notifications().items))
	}
	wantEngineLabel := l10n.TR("nav.engines") + " · " + l10n.TRf("nav.engines.updates_available", "count", 1)
	if countText, _ := s.sidebarNavCount("engines"); countText != "" {
		wantEngineLabel = l10n.TR("nav.engines") + " · " + countText + " · " + l10n.TRf("nav.engines.updates_available", "count", 1)
	}
	requireRole(t, navTT, ui.RoleButton, wantEngineLabel)

	tt := renderThemed(s.view, 1120, 1280)
	settleFrames(tt)

	// Switch notification mode in Settings -> Desktop and verify persistence.
	errorsOnlyLabel := l10n.TR("settings.notifications.errors_only")
	requireRole(t, tt, ui.RoleRadio, errorsOnlyLabel)
	click(t, tt, errorsOnlyLabel)
	s.waitNotificationModePersist()
	drainUpdates(t, 1)
	if got := svc.NotificationMode(); got != core.NotificationModeErrors {
		t.Fatalf("expected persisted notification_mode %q, got %q", core.NotificationModeErrors, got)
	}

	// Verify production shouldSuppressOSNotification path backed by real core.Service.
	doneRunEv := coreEventJSON(t, "run.state", map[string]any{"task": map[string]any{"state": "done"}})
	failedRunEv := coreEventJSON(t, "run.state", map[string]any{"task": map[string]any{"state": "failed"}})
	sweepEngineFailEv := coreEventJSON(t, "engine.state", map[string]any{"engine": map[string]any{"state": "failed", "sweep_id": "sw-1"}})
	if !s.shouldSuppressOSNotification(doneRunEv) {
		t.Fatalf("service-backed errors_only mode should suppress done run OS notifications")
	}
	if s.shouldSuppressOSNotification(failedRunEv) {
		t.Fatalf("service-backed errors_only mode should allow failed run OS notifications")
	}
	if !s.shouldSuppressOSNotification(sweepEngineFailEv) {
		t.Fatalf("sweep sub-service engine failure must not pass errors_only OS filter")
	}
}

func TestReviewerRegressionScenarios(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	// 1. Sweep sub-service failure suppressed; non-sweep multi-service failures isolated by service_id; stopped clears start toast & orphan.
	s := readyState("chat")
	s.ingestCoreEvent(coreEventJSON(t, "engine.state", map[string]any{
		"engine": map[string]any{"service_id": "svc-sw", "sweep_id": "sw-1", "state": "failed"},
	}))
	if len(s.notifications().items) != 0 {
		t.Fatalf("expected sweep sub-service failure suppressed, got %d", len(s.notifications().items))
	}
	s.ingestCoreEvent(coreEventJSON(t, "engine.state", map[string]any{
		"engine": map[string]any{"service_id": "svc-a", "state": "failed"},
	}))
	s.ingestCoreEvent(coreEventJSON(t, "engine.state", map[string]any{
		"engine": map[string]any{"service_id": "svc-b", "state": "failed"},
	}))
	if len(s.notifications().inboxItems()) != 2 {
		t.Fatalf("expected distinct notifications per service_id, got %d", len(s.notifications().inboxItems()))
	}
	s.ingestCoreEvent(coreEventJSON(t, "engine.state", map[string]any{
		"engine": map[string]any{"service_id": "svc-a", "state": "running"},
	}))
	if len(s.notifications().inboxItems()) != 1 {
		t.Fatalf("expected svc-a running to dismiss only svc-a failure, leaving svc-b; got %d", len(s.notifications().inboxItems()))
	}
	s.engineStartToastID = "start-managed-engine"
	s.ingestCoreEvent(coreEventJSON(t, "engine.state", map[string]any{
		"engine": map[string]any{"service_id": "svc-o", "state": "orphaned"},
	}))
	s.ingestCoreEvent(coreEventJSON(t, "engine.state", map[string]any{
		"engine": map[string]any{"service_id": "svc-o", "state": "stopped"},
	}))
	if s.engineStartToastID != "" {
		t.Fatalf("expected stopped event to clear stale engineStartToastID")
	}
	if len(s.notifications().inboxItems()) != 1 {
		t.Fatalf("expected stopped event to clear svc-o orphan notification, got %d", len(s.notifications().inboxItems()))
	}

	// 2. AutoReport incomplete run and report-stage failure still alert; sweep interrupted notifies on reports page and clears on resume.
	s2 := readyState("reports")
	incomplete := "incomplete"
	s2.ingestCoreEvent(coreEventJSON(t, "run.state", map[string]any{
		"task": map[string]any{
			"task_id": "t-inc", "state": "done", "auto_report": true, "bundle": "core",
			"exit": core.RunExit{ExitCode: 3, Completeness: &incomplete},
		},
	}))
	if len(s2.notifications().inboxItems()) != 1 {
		t.Fatalf("expected incomplete auto_report run to notify, got %d", len(s2.notifications().inboxItems()))
	}
	s2.task = benchmarkTask{stage: "report", bindings: &benchmarkBindings{}}
	s2.finishBenchmarkRunUI(core.Err("cli_error"))
	if len(s2.notifications().inboxItems()) != 2 {
		t.Fatalf("expected report-stage failure outside benchmarks page to notify, got %d", len(s2.notifications().inboxItems()))
	}

	// Sweep interrupted notifies on reports page, clears on running, and alerts again on second interruption.
	s2.ingestCoreEvent(coreEventJSON(t, "sweep.updated", map[string]any{
		"id": "sw-r", "state": core.SweepStateInterrupted, "label": "Qwen3",
	}))
	if len(s2.notifications().inboxItems()) != 3 {
		t.Fatalf("expected sweep interrupted to notify on reports page, got %d", len(s2.notifications().inboxItems()))
	}
	s2.notifications().items[0].VisibleOnScreen = false
	s2.selected = "benchmarks"
	s2.ingestCoreEvent(coreEventJSON(t, "sweep.updated", map[string]any{
		"id": "sw-r", "state": core.SweepStateRunning, "label": "Qwen3",
	}))
	if len(s2.notifications().inboxItems()) != 2 {
		t.Fatalf("expected sweep running to dismiss prior interrupted alert even on benchmarks page, got %d", len(s2.notifications().inboxItems()))
	}
	s2.selected = "chat"
	s2.ingestCoreEvent(coreEventJSON(t, "sweep.updated", map[string]any{
		"id": "sw-r", "state": core.SweepStateInterrupted, "label": "Qwen3",
	}))
	if top := s2.notifications().items[0]; top.Key != "sweep:sw-r:interrupted" || !top.VisibleOnScreen {
		t.Fatalf("expected second sweep interruption after resume to pop on screen, got key=%q visible=%v", top.Key, top.VisibleOnScreen)
	}

	// 3. Muted hides screen items and badge non-destructively so switching back restores inbox badge.
	s2.changeNotificationMode(core.NotificationModeMuted)
	if len(s2.notifications().screenItems()) != 0 {
		t.Fatalf("expected muted mode to hide screen cards")
	}
	if s2.visibleAttentionUnreadCount() != 0 {
		t.Fatalf("expected muted mode to hide attention unread badge, got %d", s2.visibleAttentionUnreadCount())
	}
	if len(s2.notifications().inboxItems()) != 3 {
		t.Fatalf("expected muted mode not to permanently delete inbox items, got %d", len(s2.notifications().inboxItems()))
	}
	s2.changeNotificationMode(core.NotificationModeAll)
	if s2.visibleAttentionUnreadCount() != 3 {
		t.Fatalf("expected unmuting to restore existing unread attention count, got %d", s2.visibleAttentionUnreadCount())
	}
}
