package pages

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func clickWithinGroup(t *testing.T, tt *ui.Tester, groupLabel, itemLabel string) {
	t.Helper()
	all := tt.AccessAll()
	for _, grp := range all {
		if grp.Name != groupLabel || grp.Bounds.W <= 0 || grp.Bounds.H <= 0 {
			continue
		}
		for _, info := range all {
			if info.Name != itemLabel || info.Bounds.W <= 0 || info.Bounds.H <= 0 || info.Bounds == grp.Bounds {
				continue
			}
			pt := info.Bounds.Center()
			if pt.X >= grp.Bounds.X && pt.X <= grp.Bounds.X+grp.Bounds.W &&
				pt.Y >= grp.Bounds.Y && pt.Y <= grp.Bounds.Y+grp.Bounds.H {
				tt.ClickAt(pt)
				tt.Frame()
				return
			}
		}
	}
	t.Fatalf("missing item %q inside group %q", itemLabel, groupLabel)
}

func clickBtnSettle(t *testing.T, tt *ui.Tester, label string, pickLast bool) {
	t.Helper()
	clickMatchedRole(t, tt, ui.RoleButton, label, pickLast)
	settleFrames(tt)
}

func isolateCommunityAuth(t *testing.T) {
	t.Helper()
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", "off")
	invalidateCommunityAuthDiskCache()
	t.Cleanup(invalidateCommunityAuthDiskCache)
}

func waitSettingsPersists(s *viewState) {
	s.themePersist.wait()
	s.accentPersist.wait()
	s.fontSizePersist.wait()
	s.languagePersist.wait()
	s.reasoningModePersist.wait()
	s.downloadSourcePersist.wait()
	s.waitMinimizeToTrayPersist()
	s.waitKeepServicesPersist()
}

func newUpdateDialogTestState(t *testing.T, open bool) (*viewState, func(*testing.T, int)) {
	t.Helper()
	s := readyState("settings")
	s.ctx, s.settingsLoaded, s.updateDialogOpen = t.Context(), true, open
	return s, withWindowUpdates(s, 8)
}

func TestSettingsGeneralAndAboutHeadless(t *testing.T) {
	t.Run("appearance_preferences_and_community_account", func(t *testing.T) {
		isolateCommunityAuth(t)
		t.Cleanup(func() { design.SetDefaultAccent(core.AccentCobalt); setActiveFontSize(core.FontSizeDefault) })

		svc, s, drain := newSettingsTestState(t, core.UserSettings{
			Theme: core.ThemeSystem, Accent: core.AccentCobalt, FontSize: core.FontSizeDefault,
			Language: core.LanguageZhHans, ReasoningMode: core.ReasoningModeOff,
			DownloadSource: core.DownloadSourceModelScope, MinimizeToTray: false, KeepServicesOnQuit: ptr(false),
		})
		t.Cleanup(func() { waitSettingsPersists(s) })

		var nativeThemes, nativeLocales []string
		var trayApplied []bool
		s.applyNativeTheme = func(m string) { nativeThemes = append(nativeThemes, m) }
		s.applyNativeLocale = func(m string) { nativeLocales = append(nativeLocales, m) }
		s.applyMinimizeToTray = func(on bool) error { trayApplied = append(trayApplied, on); return nil }

		tt := renderThemed(s.view, 1280, 2400)
		settleFrames(tt)
		pickOpt := func(group, item string) { clickWithinGroup(t, tt, group, item); drain(t, 1); settleFrames(tt) }
		toggleSw := func(label string) {
			clickMatchedRole(t, tt, ui.RoleSwitch, label, false)
			drain(t, 1)
			settleFrames(tt)
		}
		assertStr := func(name, uiVal, svcVal, want string) {
			t.Helper()
			if uiVal != want || svcVal != want {
				t.Fatalf("%s mismatch: ui=%q svc=%q want=%q", name, uiVal, svcVal, want)
			}
		}

		// Theme cards (Light / Dark / System), Accent swatches, Font size options, Language, Download source.
		themeGrp := l10n.TR("settings.appearance.mode_label")
		for _, tc := range [][2]string{{l10n.TR("common.theme.light"), core.ThemeLight}, {l10n.TR("common.theme.dark"), core.ThemeDark}, {l10n.TR("common.follow_system"), core.ThemeSystem}} {
			pickOpt(themeGrp, tc[0])
			assertStr("theme", s.themeMode, svc.Theme(), tc[1])
		}
		if !slices.Equal(nativeThemes, []string{core.ThemeLight, core.ThemeDark, core.ThemeSystem}) {
			t.Fatalf("unexpected native themes: %v", nativeThemes)
		}

		accentGrp := l10n.TR("settings.appearance.accent_label")
		for _, id := range []string{design.AccentTeal, design.AccentTerracotta} {
			pickOpt(accentGrp, l10n.TR("settings.appearance.accent."+id))
			assertStr("accent", s.accentMode, svc.Accent(), id)
		}

		fontGrp := l10n.TR("settings.appearance.font_size_label")
		for _, tc := range [][2]string{{"settings.appearance.font_size.large", design.FontSizeLarge}, {"settings.appearance.font_size.smaller", design.FontSizeSmaller}} {
			pickOpt(fontGrp, l10n.TR(tc[0]))
			assertStr("font_size", s.fontSizeMode, svc.FontSize(), tc[1])
		}

		langGrp := l10n.TR("settings.language.label")
		for _, tc := range [][2]string{{l10n.TR("settings.language.en"), core.LanguageEn}, {l10n.TR("common.follow_system"), core.LanguageSystem}} {
			pickOpt(langGrp, tc[0])
			assertStr("language", s.languageMode, svc.Language(), tc[1])
		}
		if !slices.Equal(nativeLocales, []string{core.LanguageEn, core.LanguageSystem}) {
			t.Fatalf("unexpected native locales: %v", nativeLocales)
		}

		reasonSw := l10n.TR("dashboard.candidate.reasoning_mode_switch")
		for _, want := range []string{core.ReasoningModeOn, core.ReasoningModeOff} {
			toggleSw(reasonSw)
			assertStr("reasoning_mode", s.reasoningMode, svc.ReasoningMode(), want)
		}

		srcGrp := l10n.TR("settings.download_source.label")
		for _, tc := range [][2]string{{"Hugging Face", core.DownloadSourceHuggingFace}, {"ModelScope", core.DownloadSourceModelScope}} {
			pickOpt(srcGrp, tc[0])
			assertStr("download_source", s.downloadSource, svc.DownloadSource(), tc[1])
		}

		// Minimize-to-Tray and Keep-Services-on-Quit switches.
		toggleSw(l10n.TR("settings.tray.switch_label"))
		if !s.minimizeToTray || !svc.MinimizeToTray() || !slices.Equal(trayApplied, []bool{true}) {
			t.Fatalf("minimize_to_tray mismatch: ui=%v svc=%v applied=%v", s.minimizeToTray, svc.MinimizeToTray(), trayApplied)
		}
		toggleSw(l10n.TR("settings.keep_services.switch_label"))
		if !s.keepServicesOnQuit || !svc.EffectiveKeepServicesOnQuit() {
			t.Fatalf("keep_services_on_quit mismatch: ui=%v svc=%v", s.keepServicesOnQuit, svc.EffectiveKeepServicesOnQuit())
		}

		// Community Account section: signed-out vs signed-in actions.
		requireTexts(t, tt, l10n.TR("settings.community.signed_out_desc"))
		requireRole(t, tt, ui.RoleButton, l10n.TR("settings.community.sign_in"))
		requireNoRole(t, tt, ui.RoleButton, l10n.TR("settings.community.open_workspace"))
		requireNoRole(t, tt, ui.RoleButton, l10n.TR("settings.community.sign_out"))

		signInSharer(t, "lab_dev")
		settleFrames(tt)
		requireTexts(t, tt, l10n.TRf("settings.community.signed_in_desc", "login", "lab_dev"))
		requireNoRole(t, tt, ui.RoleButton, l10n.TR("settings.community.sign_in"))
		requireRole(t, tt, ui.RoleButton, l10n.TR("settings.community.open_workspace"))
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("settings.community.sign_out"), false)
		settleFrames(tt)
		if s.community.authStatus.Authenticated {
			t.Fatal("expected Sign Out to clear authenticated state")
		}
		requireRole(t, tt, ui.RoleButton, l10n.TR("settings.community.sign_in"))
	})

	t.Run("workspace_dirty_leave_guard_cancel_and_discard", func(t *testing.T) {
		_, s, _ := newSettingsTestState(t, core.UserSettings{})
		origRoot := s.workspace

		tt := renderThemed(s.view, 1280, 2400)
		settleFrames(tt)

		// Edit workspace root input via UI textbox.
		dirtyRoot := origRoot + "/draft"
		replaceTextBoxInput(t, tt, l10n.TR("settings.workspace.label"), dirtyRoot, false)
		settleFrames(tt)
		if !s.workspaceEdited() || !s.settingsUnsaved() || s.workspace != dirtyRoot {
			t.Fatalf("expected dirty workspace %q, got %q (edited=%v)", dirtyRoot, s.workspace, s.workspaceEdited())
		}
		requireTexts(t, tt, l10n.TR("common.unsaved_changes"))

		// Trigger navigation away via sidebar nav -> settingsDiscardDialog opens.
		clickBtnSettle(t, tt, l10n.TR("nav.overview"), false)
		if !s.settingsLeaveConfirm || s.selected != "settings" {
			t.Fatalf("expected leave guard dialog on settings, confirm=%v selected=%q", s.settingsLeaveConfirm, s.selected)
		}
		requireRole(t, tt, ui.RoleAlertDialog, l10n.TR("settings.discard.label"))
		requireTexts(t, tt, l10n.TR("settings.discard.title"))

		// Cancel stays on Settings and preserves dirty draft.
		clickBtnSettle(t, tt, l10n.TR("settings.discard.cancel"), true)
		if s.settingsLeaveConfirm || s.selected != "settings" || s.workspace != dirtyRoot {
			t.Fatalf("Cancel failed: confirm=%v selected=%q ws=%q", s.settingsLeaveConfirm, s.selected, s.workspace)
		}

		// Navigate again -> Discard & Leave navigates away and reverts draft.
		clickBtnSettle(t, tt, l10n.TR("nav.overview"), false)
		clickBtnSettle(t, tt, l10n.TR("settings.discard.confirm"), true)
		if s.settingsLeaveConfirm || s.selected != "overview" || s.workspace != origRoot || s.workspaceEdited() {
			t.Fatalf("Discard failed: confirm=%v selected=%q ws=%q want=%q", s.settingsLeaveConfirm, s.selected, s.workspace, origRoot)
		}
	})

	t.Run("about_tab_copy_feedback_and_multinode_danger_zone", func(t *testing.T) {
		isolateCommunityAuth(t)

		s, drain := newUpdateDialogTestState(t, false)
		s.ready.CLI = core.InferyardProbe{Status: "ok", Version: ptr("1.4.0"), Source: "builtin"}
		s.buildInfo = func() core.BuildInfo {
			return core.BuildInfo{Version: "1.4.2", GitCommit: "0123456789abcdef", Dirty: true, BuildTime: "2026-12-18T10:20:30Z"}
		}
		s.nodes.activeID = "node-gpu"
		s.nodes.snapshots = []core.NodeSnapshot{
			{Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Local"}, Online: true},
			{Record: core.NodeRecord{NodeID: "node-gpu", DisplayName: "Linux GPU", Platform: "linux/amd64"}, Online: true},
		}
		s.nodes.unifiedReports = []core.UnifiedReportSummary{{ReportRef: "remote://node-gpu/r1", IsRemote: true, NodeID: "node-gpu"}}

		var cleanNodeCalls, cleanCacheCalls int
		var cleanedNodeID string
		s.nodes.cleanNodeFn = func(_ context.Context, nodeID string) (core.WorkspaceCleanupResult, *core.ApiError) {
			cleanNodeCalls++
			cleanedNodeID = nodeID
			return core.WorkspaceCleanupResult{}, nil
		}
		s.nodes.cleanReportCacheFn = func(...string) (core.WorkspaceCleanupResult, *core.ApiError) {
			cleanCacheCalls++
			return core.WorkspaceCleanupResult{}, nil
		}

		tt := renderThemed(s.view, 1280, 2400)
		settleFrames(tt)

		// About tab: version/commit info, Copy Version Info, and Send Feedback CTA.
		click(t, tt, l10n.TR("settings.tab.about"))
		settleFrames(tt)
		if s.settingsTab != settingsTabAbout {
			t.Fatalf("expected About tab active, got %d", s.settingsTab)
		}
		requireTexts(t, tt, l10n.TR("settings.about.title"), "v1.4.2", "v1.4.0", "2026-12-18 10:20:30 UTC")
		if !hasTextContaining(tt, "0123") || !hasTextContaining(tt, "-dirty") {
			t.Fatalf("expected dirty git commit in About tab, texts=%v", tt.Texts())
		}
		clickBtnSettle(t, tt, l10n.TR("settings.about.copy"), false)
		if clip := tt.Clipboard(); !strings.Contains(clip, "InferYard Studio") || !strings.Contains(clip, "v1.4.2") || !strings.Contains(clip, "0123456789abcdef-dirty") {
			t.Fatalf("unexpected copied About info: %q", clip)
		}
		clickBtnSettle(t, tt, l10n.TR("feedback.action.send"), false)
		if !s.feedbackDialog.open {
			t.Fatal("expected Send Feedback CTA to open feedback dialog")
		}
		requireTexts(t, tt, l10n.TR("feedback.dialog.title"))
		s.closeFeedbackDialog()
		settleFrames(tt)

		// Return to General tab and exercise multi-node Danger Zone dialogs (cancel + confirm).
		click(t, tt, l10n.TR("settings.tab.general"))
		settleFrames(tt)
		exerciseDanger := func(btnLbl, expectTitle string, openFlag *bool, calls *int) {
			t.Helper()
			clickBtnSettle(t, tt, btnLbl, false)
			if !*openFlag {
				t.Fatalf("expected %q dialog open", btnLbl)
			}
			if expectTitle != "" {
				requireTexts(t, tt, expectTitle)
			}
			clickBtnSettle(t, tt, l10n.TR("common.cancel"), true)
			if *openFlag || *calls != 0 {
				t.Fatalf("expected cancel to abort %q, open=%v calls=%d", btnLbl, *openFlag, *calls)
			}
			clickBtnSettle(t, tt, btnLbl, false)
			clickMatchedRole(t, tt, ui.RoleButton, btnLbl, true)
			drain(t, 2)
			settleFrames(tt)
			if *openFlag || *calls != 1 {
				t.Fatalf("expected confirm to run %q once, open=%v calls=%d", btnLbl, *openFlag, *calls)
			}
		}
		exerciseDanger(l10n.TR("nodes.settings.clean_current"), l10n.TRf("nodes.settings.clean_node_title", "node", "Linux GPU"), &s.nodes.cleanNodeConfirm, &cleanNodeCalls)
		if cleanedNodeID != "node-gpu" {
			t.Fatalf("expected cleaned node-gpu, got %q", cleanedNodeID)
		}
		exerciseDanger(l10n.TR("nodes.settings.clean_cache"), "", &s.nodes.cleanCacheConfirm, &cleanCacheCalls)
	})
}

func TestSettingsUpdateDialogStatesHeadless(t *testing.T) {
	t.Run("settings_row_opens_dialog_and_idle_up_to_date_checking", func(t *testing.T) {
		s, drain := newUpdateDialogTestState(t, false)
		s.updateState = core.UpdateState{State: core.UpdateIdle, Seq: 1, CurrentVersion: "0.9.8"}
		checkCalls := 0
		s.updateCheckFn = func(context.Context) (core.UpdateState, error) {
			checkCalls++
			return core.UpdateState{State: core.UpdateUpToDate, Seq: uint64(1 + checkCalls), CurrentVersion: "0.9.8"}, nil
		}

		tt := renderThemed(s.view, 1280, 2400)
		settleFrames(tt)

		// Settings row Check opens dialog and transitions to UpToDate.
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("update.action.check"), false)
		drain(t, 1)
		settleFrames(tt)
		if !s.updateDialogOpen || checkCalls != 1 || s.updateState.State != core.UpdateUpToDate {
			t.Fatalf("row Check mismatch: open=%v calls=%d state=%q", s.updateDialogOpen, checkCalls, s.updateState.State)
		}
		requireTexts(t, tt, l10n.TR("update.dialog.up_to_date_msg"))
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("update.prompt.view_changelog"), true)
		if !slices.Contains(tt.OpenedURLs(), core.DefaultReleasesURL) {
			t.Fatalf("expected changelog URL %q in %v", core.DefaultReleasesURL, tt.OpenedURLs())
		}
		clickBtnSettle(t, tt, l10n.TR("common.close"), true)
		if s.updateDialogOpen {
			t.Fatal("expected Close to dismiss UpToDate dialog")
		}

		// Idle dialog copy + in-dialog Check button.
		s.updateState = core.UpdateState{State: core.UpdateIdle, Seq: 10, CurrentVersion: "0.9.8"}
		s.updateDialogOpen = true
		settleFrames(tt)
		requireTexts(t, tt, l10n.TR("update.dialog.idle_msg"))
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("update.action.check"), true)
		drain(t, 1)
		settleFrames(tt)
		if checkCalls != 2 {
			t.Fatalf("expected 2 update checks, got %d", checkCalls)
		}

		// Checking state progress + Close; then row View button opens Available dialog without checking.
		s.applyUpdateState(core.UpdateState{State: core.UpdateChecking, Seq: 20, CurrentVersion: "0.9.8", ManualCheck: true})
		settleFrames(tt)
		requireRole(t, tt, ui.RoleProgress, l10n.TR("update.progress.checking"))
		requireTexts(t, tt, l10n.TR("update.dialog.checking_msg"))
		clickBtnSettle(t, tt, l10n.TR("common.close"), true)
		if s.updateDialogOpen {
			t.Fatal("expected Close to dismiss Checking dialog")
		}

		s.applyUpdateState(core.UpdateState{State: core.UpdateAvailable, Seq: 21, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: testUpdateRelease("0.9.9")})
		settleFrames(tt)
		clickBtnSettle(t, tt, l10n.TR("update.action.view"), false)
		if !s.updateDialogOpen || checkCalls != 2 {
			t.Fatalf("expected View button to open dialog without checking, open=%v calls=%d", s.updateDialogOpen, checkCalls)
		}
	})

	t.Run("available_self_vs_manual_downloading_and_verifying_cancel", func(t *testing.T) {
		s, _ := newUpdateDialogTestState(t, true)
		rel := testUpdateRelease("0.9.9")
		rel.PublishedAt = "2026-12-18T00:00:00Z"
		startCalls, cancelCalls := 0, 0
		s.updateStartFn = func() { startCalls++ }
		s.updateCancelFn = func() core.UpdateState {
			cancelCalls++
			return core.UpdateState{State: core.UpdateAvailable, Seq: s.updateState.Seq + 1, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel}
		}

		// Available (self-update): Open Release + Update Now.
		s.applyUpdateState(core.UpdateState{State: core.UpdateAvailable, Seq: 1, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel})
		tt := renderThemed(s.view, 1280, 1000)
		settleFrames(tt)
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("update.action.open_release"), true)
		if !slices.Contains(tt.OpenedURLs(), rel.ReleaseURL) {
			t.Fatalf("expected release URL %q in %v", rel.ReleaseURL, tt.OpenedURLs())
		}
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("update.action.update_now"), true)
		settleFrames(tt)
		if startCalls != 1 {
			t.Fatalf("expected Update Now to call updateStartFn once, got %d", startCalls)
		}

		// Available (manual-only): renders block notice and hides Update Now.
		s.applyUpdateState(core.UpdateState{State: core.UpdateAvailable, Seq: 2, CurrentVersion: "0.9.8", CanSelfUpdate: false, SelfUpdateBlock: "Install manually via Homebrew Cask", Release: rel})
		settleFrames(tt)
		requireTexts(t, tt, "Install manually via Homebrew Cask")
		requireNoRole(t, tt, ui.RoleButton, l10n.TR("update.action.update_now"))

		// Downloading + Cancel Download.
		s.applyUpdateState(core.UpdateState{
			State: core.UpdateDownloading, Seq: 3, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel,
			DownloadedBytes: 5 << 20, TotalBytes: ptr(int64(10 << 20)), BytesPerSecond: ptr(float64(1 << 20)),
		})
		settleFrames(tt)
		requireRole(t, tt, ui.RoleProgress, l10n.TR("update.progress.downloading"))
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("common.action.cancel_download"), true)
		settleFrames(tt)
		if cancelCalls != 1 || s.updateState.State != core.UpdateAvailable {
			t.Fatalf("Cancel Download mismatch: calls=%d state=%q", cancelCalls, s.updateState.State)
		}

		// Verifying + Cancel.
		s.applyUpdateState(core.UpdateState{State: core.UpdateVerifying, Seq: 10, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel})
		settleFrames(tt)
		requireRole(t, tt, ui.RoleProgress, l10n.TR("update.progress.verifying"))
		requireTexts(t, tt, l10n.TR("update.dialog.verifying_msg"))
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("common.cancel"), true)
		settleFrames(tt)
		if cancelCalls != 2 || s.updateState.State != core.UpdateAvailable {
			t.Fatalf("Verifying Cancel mismatch: calls=%d state=%q", cancelCalls, s.updateState.State)
		}
	})

	t.Run("error_retry_open_package_and_active_workload_stop_and_install", func(t *testing.T) {
		prevOpenPath := openUpdatePathFunc
		t.Cleanup(func() { openUpdatePathFunc = prevOpenPath })
		var openedPaths []string
		openUpdatePathFunc = func(path string) error { openedPaths = append(openedPaths, path); return nil }

		s, drain := newUpdateDialogTestState(t, true)
		rel := testUpdateRelease("0.9.9")
		startCalls, checkCalls, applyCalls := 0, 0, 0
		var gotConfirmStop bool
		s.updateStartFn = func() { startCalls++ }
		s.updateCheckFn = func(context.Context) (core.UpdateState, error) {
			checkCalls++
			return core.UpdateState{State: core.UpdateUpToDate, Seq: s.updateState.Seq + 1, CurrentVersion: "0.9.8"}, nil
		}
		s.updateApplyFn = func(_ context.Context, confirmStop bool) (core.UpdateState, error) {
			applyCalls++
			gotConfirmStop = confirmStop
			return core.UpdateState{State: core.UpdateApplying, Seq: s.updateState.Seq + 1, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel}, nil
		}

		// Download error with fallback package: Open Package + Retry -> startFn.
		pkgPath := "/tmp/InferYard-0.9.9.dmg"
		s.applyUpdateState(core.UpdateState{
			State: core.UpdateError, Seq: 1, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel,
			ErrorCode: "update_download_failed", ErrorMessage: "Checksum mismatch", FallbackPath: pkgPath,
		})
		tt := renderThemed(s.view, 1280, 1000)
		settleFrames(tt)
		requireTexts(t, tt, "Checksum mismatch")
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("update.action.open_package"), true)
		if !slices.Equal(openedPaths, []string{pkgPath}) {
			t.Fatalf("expected Open Package(%q), got %v", pkgPath, openedPaths)
		}
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("common.retry"), true)
		settleFrames(tt)
		if startCalls != 1 || checkCalls != 0 {
			t.Fatalf("download error Retry mismatch: start=%d check=%d", startCalls, checkCalls)
		}

		// Check error without fallback: Open Package hidden, Retry -> checkFn.
		s.applyUpdateState(core.UpdateState{
			State: core.UpdateError, Seq: 2, CurrentVersion: "0.9.8", ErrorCode: "update_network_error", ErrorMessage: "Gateway unreachable",
		})
		settleFrames(tt)
		requireTexts(t, tt, "Gateway unreachable")
		requireNoRole(t, tt, ui.RoleButton, l10n.TR("update.action.open_package"))
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("common.retry"), true)
		drain(t, 1)
		settleFrames(tt)
		if checkCalls != 1 {
			t.Fatalf("check error Retry expected 1 check, got %d", checkCalls)
		}

		// Active-workload ReadyToApply -> Stop and Install (confirmStop=true) -> Applying.
		s.applyUpdateState(core.UpdateState{
			State: core.UpdateReadyToApply, Seq: 10, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel,
			Workloads: core.UpdateActiveWorkloads{ActiveRuns: 2, ActiveDownloads: 1},
		})
		settleFrames(tt)
		requireTexts(t, tt, l10n.TRf("update.workload.both", "runs", 2, "downloads", 1))
		requireRole(t, tt, ui.RoleButton, l10n.TR("update.action.later"))
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("update.action.stop_and_install"), true)
		drain(t, 1)
		settleFrames(tt)
		if applyCalls != 1 || !gotConfirmStop || s.updateState.State != core.UpdateApplying {
			t.Fatalf("Stop and Install mismatch: calls=%d confirmStop=%v state=%q", applyCalls, gotConfirmStop, s.updateState.State)
		}
		requireRole(t, tt, ui.RoleProgress, l10n.TR("update.progress.applying"))
		requireTexts(t, tt, l10n.TR("update.status.applying"))
	})
}
