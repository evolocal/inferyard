package pages

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

func t4SettingsState(t *testing.T, initial core.UserSettings) (*core.Service, *viewState, func(*testing.T, int)) {
	svc, _ := newTestService(t, initial)
	s := readyState("settings")
	s.ctx, s.service = t.Context(), svc
	s.applySettings(svc.Settings())
	drain := withWindowUpdates(s, 16)
	t.Cleanup(func() { s.clearHFMirrorProbe(); s.waitHFMirrorPersist() })
	return svc, s, drain
}

func t4ClickWithinGroup(t *testing.T, tt *ui.Tester, groupLabel, itemLabel string) {
	t.Helper()
	all := tt.AccessAll()
	for _, g := range all {
		for _, info := range all {
			if g.Name == groupLabel && g.Bounds.W > 0 && g.Bounds.H > 0 && info.Name == itemLabel && info.Bounds.W > 0 && info.Bounds.H > 0 && info.Bounds != g.Bounds {
				if pt := info.Bounds.Center(); pt.X >= g.Bounds.X && pt.X <= g.Bounds.X+g.Bounds.W && pt.Y >= g.Bounds.Y && pt.Y <= g.Bounds.Y+g.Bounds.H {
					tt.ClickAt(pt)
					tt.Frame()
					return
				}
			}
		}
	}
	t.Fatalf("missing item %q inside group %q", itemLabel, groupLabel)
}

func t4RequireSubstr(t *testing.T, tt *ui.Tester, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !hasTextContaining(tt, w) {
			t.Fatalf("missing substring %q in %v", w, tt.Texts())
		}
	}
}

func t4WriteExec(t *testing.T, path, content string) {
	writeTestFile(t, path, []byte(content))
	_ = os.Chmod(path, 0o755)
}

type t4CLIFixture struct{ tmp, home, localBin, bundledCLI string }
type t4CLIOpts struct {
	noBundle, prelink bool
	pathFn            func(t4CLIFixture) string
	probeVer, shell   string
	probeShell        func(t4CLIFixture) string
	beforeInit        func(t4CLIFixture)
}

func t4MountCLI(t *testing.T, o t4CLIOpts) (t4CLIFixture, *viewState, func(*testing.T, int), *ui.Tester) {
	t.Helper()
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "studio")
	if runtime.GOOS == "darwin" {
		dir = filepath.Join(tmp, "InferYard Studio.app", "Contents", "MacOS")
	}
	f := t4CLIFixture{tmp: tmp, home: filepath.Join(tmp, "home"), localBin: filepath.Join(tmp, "home", ".local", "bin"), bundledCLI: filepath.Join(dir, "inferyard")}
	studioExe := filepath.Join(dir, "inferyard-studio")
	t4WriteExec(t, studioExe, "#!/bin/sh\nexit 0\n")
	if !o.noBundle {
		t4WriteExec(t, f.bundledCLI, "#!/bin/sh\necho 'inferyard v0.30.0'\n")
	}
	if o.prelink {
		_ = os.MkdirAll(f.localBin, 0o755)
		_ = os.Symlink(f.bundledCLI, filepath.Join(f.localBin, "inferyard"))
	}
	if o.beforeInit != nil {
		o.beforeInit(f)
	}
	env := &core.CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return f.home, nil },
		PathEnv:        func() string { return o.pathFn(f) },
		ProbeVersion:   func(context.Context, string) string { return o.probeVer },
	}
	if o.shell != "" {
		env.ShellEnv = func() string { return o.shell }
	}
	if o.probeShell != nil {
		env.ProbeShellPath = func(context.Context) string { return o.probeShell(f) }
	}
	t.Cleanup(core.SetTestCLILinkEnv(env))
	_, s, drain := t4SettingsState(t, core.UserSettings{})
	tt := renderThemed(s.desktopSettingsView, 980, 1400)
	t.Cleanup(tt.Close)
	settleFrames(tt)
	return f, s, drain, tt
}

func TestSettingsGeneralAndAboutHeadless(t *testing.T) {
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", "off")
	invalidateCommunityAuthDiskCache()
	svc, s, drain := t4SettingsState(t, core.UserSettings{
		Theme: core.ThemeSystem, Accent: core.AccentCobalt, FontSize: core.FontSizeDefault,
		Language: core.LanguageZhHans, ReasoningMode: core.ReasoningModeOff,
		DownloadSource: core.DownloadSourceModelScope, KeepServicesOnQuit: ptr(false),
	})
	t.Cleanup(func() {
		invalidateCommunityAuthDiskCache()
		design.SetDefaultAccent(core.AccentCobalt)
		setActiveFontSize(core.FontSizeDefault)
		for _, p := range []*settingPersister[string]{&s.themePersist, &s.accentPersist, &s.fontSizePersist, &s.languagePersist, &s.reasoningModePersist, &s.downloadSourcePersist} {
			p.wait()
		}
		s.waitMinimizeToTrayPersist()
		s.waitKeepServicesPersist()
	})
	origRoot := s.workspace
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
	var nativeThemes, nativeLocales []string
	var trayApplied []bool
	var cleanNodeCalls, cleanCacheCalls int
	var cleanedNodeID string
	s.applyNativeTheme = func(m string) { nativeThemes = append(nativeThemes, m) }
	s.applyNativeLocale = func(m string) { nativeLocales = append(nativeLocales, m) }
	s.applyMinimizeToTray = func(on bool) error { trayApplied = append(trayApplied, on); return nil }
	s.nodes.cleanNodeFn = func(_ context.Context, id string) (core.WorkspaceCleanupResult, *core.ApiError) {
		cleanNodeCalls, cleanedNodeID = cleanNodeCalls+1, id
		return core.WorkspaceCleanupResult{}, nil
	}
	s.nodes.cleanReportCacheFn = func(...string) (core.WorkspaceCleanupResult, *core.ApiError) {
		cleanCacheCalls++
		return core.WorkspaceCleanupResult{}, nil
	}
	tt := renderThemed(s.view, 1280, 2400)
	defer tt.Close()
	settleFrames(tt)
	clickBtn := func(lbl string, last bool) { clickMatchedRole(t, tt, ui.RoleButton, lbl, last); settleFrames(tt) }
	toggleSw := func(key string) {
		clickMatchedRole(t, tt, ui.RoleSwitch, tr(key), false)
		drain(t, 1)
		settleFrames(tt)
	}

	t.Run("appearance_preferences_and_community_account", func(t *testing.T) {
		requireNoRole(t, tt, ui.RoleTextField, tr("settings.proxy.url_label"))
		requireNoRole(t, tt, ui.RoleTextField, tr("settings.workspace.label"))
		for _, g := range []struct {
			name, group string
			items       [][2]string
			got         func() (string, string)
		}{
			{"theme", tr("settings.appearance.mode_label"), [][2]string{{tr("common.theme.light"), core.ThemeLight}, {tr("common.theme.dark"), core.ThemeDark}, {tr("common.follow_system"), core.ThemeSystem}}, func() (string, string) { return s.themeMode, svc.Theme() }},
			{"accent", tr("settings.appearance.accent_label"), [][2]string{{tr("settings.appearance.accent." + design.AccentTeal), design.AccentTeal}, {tr("settings.appearance.accent." + design.AccentTerracotta), design.AccentTerracotta}}, func() (string, string) { return s.accentMode, svc.Accent() }},
			{"font_size", tr("settings.appearance.font_size_label"), [][2]string{{tr("settings.appearance.font_size.large"), design.FontSizeLarge}, {tr("settings.appearance.font_size.smaller"), design.FontSizeSmaller}}, func() (string, string) { return s.fontSizeMode, svc.FontSize() }},
			{"language", tr("settings.language.label"), [][2]string{{tr("settings.language.en"), core.LanguageEn}, {tr("common.follow_system"), core.LanguageSystem}}, func() (string, string) { return s.languageMode, svc.Language() }},
		} {
			for _, tc := range g.items {
				t4ClickWithinGroup(t, tt, g.group, tc[0])
				drain(t, 1)
				settleFrames(tt)
				if uiV, svcV := g.got(); uiV != tc[1] || svcV != tc[1] {
					t.Fatalf("%s mismatch: ui=%q svc=%q want=%q", g.name, uiV, svcV, tc[1])
				}
			}
		}
		for _, want := range []string{core.ReasoningModeOn, core.ReasoningModeOff} {
			toggleSw("dashboard.candidate.reasoning_mode_switch")
			if s.reasoningMode != want || svc.ReasoningMode() != want {
				t.Fatalf("reasoning_mode mismatch: ui=%q svc=%q want=%q", s.reasoningMode, svc.ReasoningMode(), want)
			}
		}

		// Community account section: signed-out -> signed-in -> sign-out.
		requireTexts(t, tt, tr("settings.community.signed_out_desc"))
		requireRole(t, tt, ui.RoleButton, tr("settings.community.sign_in"))
		requireNoRole(t, tt, ui.RoleButton, tr("settings.community.open_workspace"))
		t4SignInSharer(t, "lab_dev")
		settleFrames(tt)
		requireTexts(t, tt, trf("settings.community.signed_in_desc", "login", "lab_dev"))
		requireNoRole(t, tt, ui.RoleButton, tr("settings.community.sign_in"))
		requireRole(t, tt, ui.RoleButton, tr("settings.community.open_workspace"))
		clickBtn(tr("settings.community.sign_out"), false)
		if s.community.authStatus.Authenticated {
			t.Fatal("expected Sign Out to clear authenticated state")
		}
		requireRole(t, tt, ui.RoleButton, tr("settings.community.sign_in"))

		// Network tab: download source selector & proxy field live here.
		overlayClickSettle(t, tt, tr("settings.tab.network"))
		if s.settingsTab != settingsTabNetwork {
			t.Fatalf("expected network tab (%d), got %d", settingsTabNetwork, s.settingsTab)
		}
		requireRole(t, tt, ui.RoleTextField, tr("settings.proxy.url_label"))
		for _, tc := range [][2]string{{"Hugging Face", core.DownloadSourceHuggingFace}, {"ModelScope", core.DownloadSourceModelScope}} {
			t4ClickWithinGroup(t, tt, tr("settings.download_source.label"), tc[0])
			drain(t, 1)
			settleFrames(tt)
			if s.downloadSource != tc[1] || svc.DownloadSource() != tc[1] {
				t.Fatalf("download_source mismatch: ui=%q svc=%q want=%q", s.downloadSource, svc.DownloadSource(), tc[1])
			}
		}

		// Desktop tab: tray and keep-services switches live here.
		overlayClickSettle(t, tt, tr("settings.tab.desktop"))
		if s.settingsTab != settingsTabDesktop {
			t.Fatalf("expected desktop tab (%d), got %d", settingsTabDesktop, s.settingsTab)
		}
		toggleSw("settings.tray.switch_label")
		toggleSw("settings.keep_services.switch_label")
		if !slices.Equal(nativeThemes, []string{core.ThemeLight, core.ThemeDark, core.ThemeSystem}) || !slices.Equal(nativeLocales, []string{core.LanguageEn, core.LanguageSystem}) ||
			!s.minimizeToTray || !svc.MinimizeToTray() || !slices.Equal(trayApplied, []bool{true}) || !s.keepServicesOnQuit || !svc.EffectiveKeepServicesOnQuit() {
			t.Fatalf("settings callbacks/switches mismatch: themes=%v locales=%v tray=%v/%v keep=%v", nativeThemes, nativeLocales, s.minimizeToTray, trayApplied, s.keepServicesOnQuit)
		}
	})
	t.Run("workspace_leave_guard_about_tab_and_multinode_danger_zone", func(t *testing.T) {
		overlayClickSettle(t, tt, tr("settings.tab.workspace"))
		if s.settingsTab != settingsTabWorkspace {
			t.Fatalf("expected workspace tab (%d), got %d", settingsTabWorkspace, s.settingsTab)
		}
		dirtyRoot := origRoot + "/draft"
		replaceTextBoxInput(t, tt, tr("settings.workspace.label"), dirtyRoot, false)
		requireTexts(t, tt, tr("common.unsaved_changes"))
		// Switching tabs inside Settings preserves the unsaved draft and still guards leaving Settings.
		overlayClickSettle(t, tt, tr("settings.tab.general"))
		if !s.workspaceEdited() || !s.settingsUnsaved() || s.workspace != dirtyRoot {
			t.Fatalf("tab switch dropped unsaved workspace draft: edited=%v ws=%q", s.workspaceEdited(), s.workspace)
		}
		clickBtn(tr("nav.overview"), false)
		requireRole(t, tt, ui.RoleAlertDialog, tr("settings.discard.label"))
		requireTexts(t, tt, tr("settings.discard.title"))
		clickBtn(tr("settings.discard.cancel"), true)
		if !s.workspaceEdited() || !s.settingsUnsaved() || s.settingsLeaveConfirm || s.selected != "settings" || s.workspace != dirtyRoot {
			t.Fatalf("leave-guard Cancel failed: confirm=%v selected=%q ws=%q", s.settingsLeaveConfirm, s.selected, s.workspace)
		}
		clickBtn(tr("nav.overview"), false)
		clickBtn(tr("settings.discard.confirm"), true)
		if s.settingsLeaveConfirm || s.selected != "overview" || s.workspace != origRoot || s.workspaceEdited() {
			t.Fatalf("leave-guard Discard failed: confirm=%v selected=%q ws=%q", s.settingsLeaveConfirm, s.selected, s.workspace)
		}

		// Download proxy hint action routes directly to the Downloads & Network tab.
		proxyHint := s.polystrataProxyErrorHint(core.DownloadTask{
			TaskId: "dl-proxy-route", Kind: "polystrata", State: "failed", Stage: "downloading_runtime",
			Error: &core.ApiError{Code: "network_timeout", Details: map[string]any{"failure_cause": "network_timeout"}},
		})
		if proxyHint.onAction == nil {
			t.Fatal("expected polystrataProxyErrorHint to provide settings action")
		}
		proxyHint.onAction()
		settleFrames(tt)
		if s.selected != "settings" || s.settingsTab != settingsTabNetwork {
			t.Fatalf("proxy hint action failed: selected=%q tab=%d", s.selected, s.settingsTab)
		}
		// Feedback diagnostics record each settings tab accurately.
		for _, tc := range []struct {
			tab  int
			want string
		}{
			{settingsTabGeneral, "general"},
			{settingsTabNetwork, "network"},
			{settingsTabDesktop, "desktop"},
			{settingsTabWorkspace, "workspace"},
			{settingsTabAbout, "about"},
		} {
			s.settingsTab = tc.tab
			ctx := s.buildStudioFeedbackContext(s.activeNode(), false)
			if got, _ := ctx["subtab"].(string); got != tc.want {
				t.Fatalf("settings tab %d feedback subtab = %q, want %q", tc.tab, got, tc.want)
			}
		}
		s.settingsTab = settingsTabNetwork
		settleFrames(tt)

		// About tab (version/commit/copy/feedback) & multi-node Danger Zone dialogs on Workspace tab.
		overlayClickSettle(t, tt, tr("settings.tab.about"))
		requireTexts(t, tt, tr("settings.about.title"), "v1.4.2", "v1.4.0", "2026-12-18 10:20:30 UTC")
		t4RequireSubstr(t, tt, "0123", "-dirty")
		clickBtn(tr("settings.about.copy"), false)
		clickBtn(tr("feedback.action.send"), false)
		if clip := tt.Clipboard(); s.settingsTab != settingsTabAbout || !s.feedbackDialog.open || !strings.Contains(clip, "InferYard Studio") || !strings.Contains(clip, "0123456789abcdef-dirty") {
			t.Fatalf("About tab actions failed: tab=%d fbOpen=%v clip=%q", s.settingsTab, s.feedbackDialog.open, clip)
		}
		requireTexts(t, tt, tr("feedback.dialog.title"))
		overlayClickSettle(t, tt, tr("common.close"))
		overlayClickSettle(t, tt, tr("settings.tab.workspace"))
		for _, d := range []struct {
			btn, title string
			openFlag   *bool
			calls      *int
		}{
			{tr("nodes.settings.clean_current"), trf("nodes.settings.clean_node_title", "node", "Linux GPU"), &s.nodes.cleanNodeConfirm, &cleanNodeCalls},
			{tr("nodes.settings.clean_cache"), "", &s.nodes.cleanCacheConfirm, &cleanCacheCalls},
		} {
			clickBtn(d.btn, false)
			opened := *d.openFlag && (d.title == "" || tt.HasText(d.title))
			clickBtn(tr("common.cancel"), true)
			canceled := !*d.openFlag && *d.calls == 0
			clickBtn(d.btn, false)
			clickMatchedRole(t, tt, ui.RoleButton, d.btn, true)
			drain(t, 2)
			settleFrames(tt)
			if !opened || !canceled || *d.openFlag || *d.calls != 1 {
				t.Fatalf("danger dialog %q failed: opened=%v canceled=%v open=%v calls=%d", d.btn, opened, canceled, *d.openFlag, *d.calls)
			}
		}
		if cleanedNodeID != "node-gpu" {
			t.Fatalf("cleanedNodeID=%q want=node-gpu", cleanedNodeID)
		}
	})
}

func TestSettingsUpdateDialogStatesHeadless(t *testing.T) {
	prevOpenPath := openUpdatePathFunc
	t.Cleanup(func() { openUpdatePathFunc = prevOpenPath })
	var openedPaths []string
	openUpdatePathFunc = func(path string) error { openedPaths = append(openedPaths, path); return nil }

	s := readyState("settings")
	s.ctx, s.settingsLoaded = t.Context(), true
	drain, rel := withWindowUpdates(s, 8), testUpdateRelease("0.9.9")
	rel.PublishedAt = "2026-12-18T00:00:00Z"
	var checkCalls, startCalls, cancelCalls, applyCalls int
	var gotConfirmStop bool
	mk := func(st string, seq uint64) core.UpdateState {
		return core.UpdateState{State: st, Seq: seq, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel}
	}
	s.updateState = core.UpdateState{State: core.UpdateIdle, Seq: 1, CurrentVersion: "0.9.8"}
	s.updateCheckFn = func(context.Context) (core.UpdateState, error) {
		checkCalls++
		return core.UpdateState{State: core.UpdateUpToDate, Seq: s.updateState.Seq + 1, CurrentVersion: "0.9.8"}, nil
	}
	s.updateStartFn = func() { startCalls++ }
	s.updateCancelFn = func() core.UpdateState { cancelCalls++; return mk(core.UpdateAvailable, s.updateState.Seq+1) }
	s.updateApplyFn = func(_ context.Context, confirmStop bool) (core.UpdateState, error) {
		applyCalls, gotConfirmStop = applyCalls+1, confirmStop
		return mk(core.UpdateApplying, s.updateState.Seq+1), nil
	}
	tt := renderThemed(s.view, 1280, 2400)
	defer tt.Close()
	settleFrames(tt)
	overlayClickSettle(t, tt, tr("settings.tab.desktop"))
	apply := func(st core.UpdateState) { s.applyUpdateState(st); settleFrames(tt) }
	btn := func(key string, last bool, n int) {
		clickMatchedRole(t, tt, ui.RoleButton, tr(key), last)
		drain(t, n)
		settleFrames(tt)
	}
	dialogRect := func() ui.Rect { return requireRole(t, tt, ui.RoleDialog, tr("update.title")).Bounds }
	inDialog := func(role ui.AccessRole, name string) ui.Rect {
		dlg := dialogRect()
		for _, info := range tt.AccessAll() {
			if info.Role == role && info.Name == name && info.Bounds.W > 0 && info.Bounds.H > 0 {
				if pt := info.Bounds.Center(); pt.X >= dlg.X && pt.X <= dlg.X+dlg.W && pt.Y >= dlg.Y && pt.Y <= dlg.Y+dlg.H {
					return info.Bounds
				}
			}
		}
		t.Fatalf("missing %v %q inside update dialog %+v", role, name, dlg)
		return ui.Rect{}
	}

	// Row Check -> UpToDate + changelog -> Close -> Idle Check -> Checking + Close -> Row View.
	btn("update.action.check", false, 1)
	requireTexts(t, tt, tr("update.dialog.up_to_date_msg"))
	btn("update.prompt.view_changelog", true, 0)
	btn("common.close", true, 0)
	if s.updateDialogOpen || checkCalls != 1 || s.updateState.State != core.UpdateUpToDate || !slices.Contains(tt.OpenedURLs(), core.DefaultReleasesURL) {
		t.Fatalf("UpToDate flow failed: open=%v calls=%d state=%q", s.updateDialogOpen, checkCalls, s.updateState.State)
	}
	s.updateState, s.updateDialogOpen = core.UpdateState{State: core.UpdateIdle, Seq: 10, CurrentVersion: "0.9.8"}, true
	settleFrames(tt)
	requireTexts(t, tt, tr("update.dialog.idle_msg"))
	idleTitleRect := inDialog(ui.RoleHeading, tr("update.title"))
	idleMsgRect := inDialog(ui.RoleText, tr("update.dialog.idle_msg"))
	t.Logf("layout: UpdateIdle titleX=%.2f idleMsgX=%.2f (delta=%.2fpx)", idleTitleRect.X, idleMsgRect.X, math.Abs(float64(idleTitleRect.X-idleMsgRect.X)))
	if math.Abs(float64(idleTitleRect.X-idleMsgRect.X)) > 2.0 {
		t.Errorf("UpdateIdle title misaligned with body text: titleX=%.2f msgX=%.2f (want delta <= 2.0)", idleTitleRect.X, idleMsgRect.X)
	}
	btn("update.action.check", true, 1)
	apply(core.UpdateState{State: core.UpdateChecking, Seq: 20, CurrentVersion: "0.9.8", ManualCheck: true})
	requireRole(t, tt, ui.RoleProgress, tr("update.progress.checking"))
	requireTexts(t, tt, tr("update.dialog.checking_msg"))
	btn("common.close", true, 0)
	apply(mk(core.UpdateAvailable, 21))
	btn("update.action.view", false, 0)
	openRelRect := inDialog(ui.RoleButton, tr("update.action.open_release"))
	changelogSubRect := inDialog(ui.RoleText, trf("update.changelog.subtitle_dated", "date", "2026-12-18"))
	changelogBottom := max(openRelRect.Y+openRelRect.H, changelogSubRect.Y+changelogSubRect.H)
	updateNowRect := inDialog(ui.RoleButton, tr("update.action.update_now"))
	availGap := updateNowRect.Y - changelogBottom
	t.Logf("layout: UpdateAvailable gap=%.2fpx (changelog bottom=%.2f, open_release gap=%.2fpx, update_now top=%.2f, dialogH=%.2f)", availGap, changelogBottom, updateNowRect.Y-(openRelRect.Y+openRelRect.H), updateNowRect.Y, dialogRect().H)
	if availGap < 12 || availGap > 36 {
		t.Errorf("UpdateAvailable vertical gap out of compact range: gap=%.2fpx (want [12, 36])", availGap)
	}
	btn("update.action.open_release", true, 0)
	btn("update.action.update_now", true, 0)
	if !s.updateDialogOpen || checkCalls != 2 || startCalls != 1 || !slices.Contains(tt.OpenedURLs(), rel.ReleaseURL) {
		t.Fatalf("Available self-update mismatch: open=%v check=%d start=%d", s.updateDialogOpen, checkCalls, startCalls)
	}
	apply(core.UpdateState{State: core.UpdateAvailable, Seq: 22, CurrentVersion: "0.9.8", SelfUpdateBlock: "Install manually via Homebrew Cask", Release: rel})
	requireTexts(t, tt, "Install manually via Homebrew Cask")
	requireNoRole(t, tt, ui.RoleButton, tr("update.action.update_now"))
	dlState := core.UpdateState{State: core.UpdateDownloading, Seq: 23, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel, DownloadedBytes: 5 << 20, TotalBytes: ptr(int64(10 << 20)), BytesPerSecond: ptr(float64(1 << 20))}
	apply(dlState)
	requireRole(t, tt, ui.RoleProgress, tr("update.progress.downloading"))
	progTextRect := inDialog(ui.RoleText, formatUpdateProgress(dlState))
	cancelDLRect := inDialog(ui.RoleButton, tr("common.action.cancel_download"))
	dlGap := cancelDLRect.Y - (progTextRect.Y + progTextRect.H)
	t.Logf("layout: UpdateDownloading gap=%.2fpx (progress bottom=%.2f, cancel_download top=%.2f, dialogH=%.2f)", dlGap, progTextRect.Y+progTextRect.H, cancelDLRect.Y, dialogRect().H)
	if dlGap < 12 || dlGap > 32 {
		t.Errorf("UpdateDownloading gap out of compact range: gap=%.2fpx (want [12, 32])", dlGap)
	}
	btn("common.action.cancel_download", true, 0)
	apply(mk(core.UpdateVerifying, 30))
	requireRole(t, tt, ui.RoleProgress, tr("update.progress.verifying"))
	requireTexts(t, tt, tr("update.dialog.verifying_msg"))
	btn("common.cancel", true, 0)
	if cancelCalls != 2 || s.updateState.State != core.UpdateAvailable {
		t.Fatalf("cancel mismatch: calls=%d state=%q", cancelCalls, s.updateState.State)
	}
	apply(core.UpdateState{State: core.UpdateError, Seq: 40, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel, ErrorCode: "update_download_failed", ErrorMessage: "Checksum mismatch", FallbackPath: "/tmp/InferYard-0.9.9.dmg"})
	requireTexts(t, tt, "Checksum mismatch")
	btn("update.action.open_package", true, 0)
	btn("common.retry", true, 0)
	if !slices.Equal(openedPaths, []string{"/tmp/InferYard-0.9.9.dmg"}) || startCalls != 2 || checkCalls != 2 {
		t.Fatalf("download error mismatch: paths=%v start=%d check=%d", openedPaths, startCalls, checkCalls)
	}
	apply(core.UpdateState{State: core.UpdateError, Seq: 41, CurrentVersion: "0.9.8", ErrorCode: "update_network_error", ErrorMessage: "Gateway unreachable"})
	requireTexts(t, tt, "Gateway unreachable")
	requireNoRole(t, tt, ui.RoleButton, tr("update.action.open_package"))
	btn("common.retry", true, 1)
	apply(core.UpdateState{State: core.UpdateReadyToApply, Seq: 50, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel, Workloads: core.UpdateActiveWorkloads{ActiveRuns: 2, ActiveDownloads: 1}})
	requireTexts(t, tt, trf("update.workload.both", "runs", 2, "downloads", 1))
	requireRole(t, tt, ui.RoleButton, tr("update.action.later"))
	btn("update.action.stop_and_install", true, 1)
	if checkCalls != 3 || applyCalls != 1 || !gotConfirmStop || s.updateState.State != core.UpdateApplying {
		t.Fatalf("retry/apply mismatch: checks=%d apply=%d confirmStop=%v state=%q", checkCalls, applyCalls, gotConfirmStop, s.updateState.State)
	}
	requireRole(t, tt, ui.RoleProgress, tr("update.progress.applying"))
	requireTexts(t, tt, tr("update.status.applying"))

	// UpdateApplying omits the empty footer so bottom padding stays compact and symmetric.
	apply(mk(core.UpdateApplying, 61))
	applyingDlg := dialogRect()
	applyingText := inDialog(ui.RoleText, tr("update.status.applying"))
	applyingBottomGap := (applyingDlg.Y + applyingDlg.H) - (applyingText.Y + applyingText.H)
	t.Logf("layout: UpdateApplying bottomGap=%.2fpx (dialogH=%.2f)", applyingBottomGap, applyingDlg.H)
	if applyingBottomGap < 12 || applyingBottomGap > 24 {
		t.Errorf("UpdateApplying bottom gap out of compact symmetric range: gap=%.2fpx (want [12, 24])", applyingBottomGap)
	}

	// Opening the dialog directly in UpdateDownloading renders the same compact spacing cleanly.
	s.updateDialogOpen = false
	settleFrames(tt)
	dlDirect := core.UpdateState{State: core.UpdateDownloading, Seq: 70, CurrentVersion: "0.9.8", CanSelfUpdate: true, Release: rel, DownloadedBytes: 5 << 20, TotalBytes: ptr(int64(10 << 20)), BytesPerSecond: ptr(float64(1 << 20))}
	s.applyUpdateState(dlDirect)
	s.updateDialogOpen = true
	settleFrames(tt)
	directProgRect := inDialog(ui.RoleText, formatUpdateProgress(dlDirect))
	directCancelRect := inDialog(ui.RoleButton, tr("common.action.cancel_download"))
	directGap := directCancelRect.Y - (directProgRect.Y + directProgRect.H)
	t.Logf("layout: direct-open UpdateDownloading gap=%.2fpx (dialogH=%.2f)", directGap, dialogRect().H)
	if directGap < 12 || directGap > 32 {
		t.Errorf("direct-open UpdateDownloading gap out of compact range: gap=%.2fpx (want [12, 32])", directGap)
	}
}

func TestSettingsCLILinkHeadless(t *testing.T) {
	t.Run("nil_service_and_release_missing_cli", func(t *testing.T) {
		s := readyState("settings")
		s.ctx, s.service = t.Context(), nil
		tt := renderThemed(s.desktopSettingsView, 980, 1400)
		defer tt.Close()
		settleFrames(tt)
		t4RequireSubstr(t, tt, tr("settings.cli.title"), tr("settings.cli.status.not_bundled"))
		requireNoRole(t, tt, ui.RoleButton, tr("settings.cli.action.install"))
		requireNoRole(t, tt, ui.RoleButton, tr("settings.cli.action.takeover"))

		setTestCoreVersion(t, "0.0.61")
		_, _, _, tt2 := t4MountCLI(t, t4CLIOpts{noBundle: true, pathFn: func(t4CLIFixture) string { return "/usr/bin:/bin" }})
		t4RequireSubstr(t, tt2, tr("settings.cli.status.missing_release"))
		if hasTextContaining(tt2, tr("settings.cli.status.not_bundled")) {
			t.Fatal("release build must not show not_bundled copy")
		}
	})
	if runtime.GOOS == "windows" {
		return
	}
	t.Run("install_linked_conflicts_and_path_configure", func(t *testing.T) {
		localPath := func(f t4CLIFixture) string { return f.localBin + ":/usr/bin" }
		shadowPath := func(f t4CLIFixture) string { return filepath.Join(f.tmp, "usr-local-bin") + ":" + f.localBin }
		sysPath := func(t4CLIFixture) string { return "/usr/bin:/bin" }
		clickDrain := func(tt *ui.Tester, drain func(*testing.T, int), key string) {
			click(t, tt, tr(key))
			drain(t, 1)
			settleFrames(tt)
		}
		assertBtns := func(tt *ui.Tester, have, lack []string) {
			for _, k := range have {
				requireRole(t, tt, ui.RoleButton, tr(k))
			}
			for _, k := range lack {
				requireNoRole(t, tt, ui.RoleButton, tr(k))
			}
		}
		// 1-2. Not linked -> Install creates symlink; standalone conflict -> Takeover links cleanly.
		f, s, drain, tt := t4MountCLI(t, t4CLIOpts{pathFn: localPath})
		t4RequireSubstr(t, tt, tr("settings.cli.badge.not_linked"))
		clickDrain(tt, drain, "settings.cli.action.install")
		linkPath := filepath.Join(f.localBin, "inferyard")
		if _, err := os.Readlink(linkPath); err != nil || s.cliLink.status.State != core.CLILinkLinked {
			t.Fatalf("install failed: err=%v status=%+v", err, s.cliLink.status)
		}
		t4RequireSubstr(t, tt, tr("settings.cli.badge.linked"), linkPath)
		assertBtns(tt, []string{"settings.cli.action.refresh"}, []string{"settings.cli.action.install", "settings.cli.action.takeover"})
		f2, s2, drain2, tt2 := t4MountCLI(t, t4CLIOpts{
			pathFn: localPath, probeVer: "0.21.0",
			beforeInit: func(f t4CLIFixture) {
				t4WriteExec(t, filepath.Join(f.localBin, "inferyard"), "#!/bin/sh\necho 'inferyard v0.21.0'\n")
			},
		})
		t4RequireSubstr(t, tt2, tr("settings.cli.badge.conflict"), filepath.Join(f2.localBin, "inferyard"), "0.21.0")
		clickDrain(tt2, drain2, "settings.cli.action.takeover")
		if s2.cliLink.status.State != core.CLILinkLinked {
			t.Fatalf("takeover failed: %+v", s2.cliLink.status)
		}
		assertBtns(tt2, nil, []string{"settings.cli.action.takeover"})
		// 3-4. Stale cache install refuses overwrite; custom earlier PATH shadow hides takeover & toasts conflict_remains.
		f3, s3, drain3, tt3 := t4MountCLI(t, t4CLIOpts{pathFn: localPath, probeVer: "0.20.0"})
		stalePath := filepath.Join(f3.localBin, "inferyard")
		t4WriteExec(t, stalePath, "#!/bin/sh\necho 'inferyard v0.20.0'\n")
		s3.pendingToasts = nil
		clickDrain(tt3, drain3, "settings.cli.action.install")
		if info, err := os.Lstat(stalePath); err != nil || info.Mode()&os.ModeSymlink != 0 || s3.cliLink.status.State != core.CLILinkConflict ||
			len(s3.pendingToasts) == 0 || s3.pendingToasts[len(s3.pendingToasts)-1].Kind != toastKindDanger || strings.Contains(s3.pendingToasts[len(s3.pendingToasts)-1].Title, tr("settings.cli.toast.linked")) {
			t.Fatalf("stale install must refuse overwrite: err=%v status=%+v toasts=%+v", err, s3.cliLink.status, s3.pendingToasts)
		}
		assertBtns(tt3, []string{"settings.cli.action.takeover"}, nil)
		f4, s4, drain4, tt4 := t4MountCLI(t, t4CLIOpts{pathFn: shadowPath, probeVer: "0.19.0"})
		customCLI := filepath.Join(f4.tmp, "usr-local-bin", "inferyard")
		t4WriteExec(t, customCLI, "#!/bin/sh\necho 'inferyard v0.19.0'\n")
		s4.pendingToasts = nil
		clickDrain(tt4, drain4, "settings.cli.action.install")
		if s4.cliLink.status.State != core.CLILinkConflict || len(s4.pendingToasts) == 0 || s4.pendingToasts[len(s4.pendingToasts)-1].Title != trf("settings.cli.toast.conflict_remains", "path", customCLI) {
			t.Fatalf("shadowed install mismatch: status=%+v toasts=%+v", s4.cliLink.status, s4.pendingToasts)
		}
		assertBtns(tt4, []string{"settings.cli.action.refresh"}, []string{"settings.cli.action.takeover"})
		// 5. Linked not in PATH: zsh Configure PATH updates ~/.zshrc; unsupported shell keeps Copy only.
		_, s5, drain5, tt5 := t4MountCLI(t, t4CLIOpts{
			prelink: true, pathFn: sysPath, shell: "/bin/zsh",
			probeShell: func(f t4CLIFixture) string {
				if raw, err := os.ReadFile(filepath.Join(f.home, ".zshrc")); err == nil && strings.Contains(string(raw), ".local/bin") {
					return f.localBin + ":/usr/bin:/bin"
				}
				return "/usr/bin:/bin"
			},
		})
		t4RequireSubstr(t, tt5, tr("settings.cli.badge.path_needed"))
		assertBtns(tt5, []string{"settings.cli.action.configure_path", "settings.cli.action.copy_path"}, nil)
		s5.pendingToasts = nil
		clickDrain(tt5, drain5, "settings.cli.action.configure_path")
		if s5.cliLink.status.State != core.CLILinkLinked || len(s5.pendingToasts) == 0 || s5.pendingToasts[len(s5.pendingToasts)-1].Title != trf("settings.cli.toast.linked_profile_updated", "file", "~/.zshrc") {
			t.Fatalf("configure PATH failed: status=%+v toasts=%+v", s5.cliLink.status, s5.pendingToasts)
		}
		assertBtns(tt5, nil, []string{"settings.cli.action.configure_path"})
		_, _, _, tt6 := t4MountCLI(t, t4CLIOpts{prelink: true, pathFn: sysPath, shell: "/opt/bin/nu"})
		assertBtns(tt6, []string{"settings.cli.action.copy_path"}, []string{"settings.cli.action.configure_path"})
	})
}

func TestSettingsHFMirrorHeadless(t *testing.T) {
	t.Run("toggle_manual_probe_env_override_and_proxy_independence", func(t *testing.T) {
		t.Setenv("HF_ENDPOINT", "")
		svc, s, drain := t4SettingsState(t, core.UserSettings{UseHFMirror: ptr(false)})
		probedCh := make(chan string, 8)
		var wantUnreachable atomic.Bool
		t.Cleanup(core.SetTestProbeHFMirror(func(_ context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
			probedCh <- opts.Endpoint
			if wantUnreachable.Load() {
				return provisioning.HFMirrorProbeResult{Endpoint: opts.Endpoint, Status: provisioning.HFMirrorProbeUnreachable, HTTPStatus: 502, Cause: "upstream_http_error"}
			}
			return provisioning.HFMirrorProbeResult{Endpoint: opts.Endpoint, Status: provisioning.HFMirrorProbeActive, HTTPStatus: 200}
		}))
		tt := renderThemed(s.networkSettingsView, 980, 1200)
		defer tt.Close()
		settleFrames(tt)
		act := func(uiT *ui.Tester, d func(*testing.T, int), key string, n int) {
			click(t, uiT, tr(key))
			d(t, n)
			settleFrames(uiT)
		}
		// Manual Test while switch off probes directly without toggling setting; enable + proxy save/clear preserves active probe.
		act(tt, drain, "settings.hf_mirror.probe_action", 1)
		t4RequireSubstr(t, tt, trf("settings.hf_mirror.status.active", "host", provisioning.HFMirrorHost))
		if svc.UseHFMirror() || s.useHFMirror || hasTextContaining(tt, "cas-bridge.xethub.hf.co") {
			t.Fatalf("unexpected manual probe state: svc=%v ui=%v", svc.UseHFMirror(), s.useHFMirror)
		}
		act(tt, drain, "settings.hf_mirror.switch_label", 2)
		s.downloadProxy = "http://127.0.0.1:7890"
		settleFrames(tt)
		act(tt, drain, "settings.proxy.save", 2)
		act(tt, drain, "settings.proxy.clear", 2)
		if snap := s.hfMirrorProbe.snapshot(); !svc.UseHFMirror() || !snap.hasResult || snap.result.Status != provisioning.HFMirrorProbeActive {
			t.Fatalf("direct mirror disturbed by proxy save/clear: snap=%+v", snap)
		}
		// Unreachable probe shows status without origin redirect warning; turning switch off clears state.
		wantUnreachable.Store(true)
		act(tt, drain, "settings.hf_mirror.probe_action", 1)
		unreachableText := trf("settings.hf_mirror.status.unreachable", "host", provisioning.HFMirrorHost)
		t4RequireSubstr(t, tt, unreachableText)
		act(tt, drain, "settings.hf_mirror.switch_label", 1)
		if snap := s.hfMirrorProbe.snapshot(); svc.UseHFMirror() || snap.probing || snap.hasResult || hasTextContaining(tt, "huggingface.co") || hasTextContaining(tt, unreachableText) ||
			len(probedCh) != 3 || <-probedCh != core.HFMirrorEndpoint || <-probedCh != core.HFMirrorEndpoint || <-probedCh != core.HFMirrorEndpoint {
			t.Fatalf("expected mirror cleared & 3 direct probes: snap=%+v", snap)
		}
		t.Setenv("HF_ENDPOINT", "https://mirror.corp.example/hf")
		wantUnreachable.Store(false)
		_, sEnv, drainEnv := t4SettingsState(t, core.UserSettings{})
		ttEnv := renderThemed(sEnv.networkSettingsView, 980, 1100)
		defer ttEnv.Close()
		settleFrames(ttEnv)
		t4RequireSubstr(t, ttEnv, "https://mirror.corp.example/hf")
		act(ttEnv, drainEnv, "settings.hf_mirror.probe_action", 1)
		if ep := <-probedCh; ep != "https://mirror.corp.example/hf" {
			t.Fatalf("expected env endpoint probed, got %q", ep)
		}
		t4RequireSubstr(t, ttEnv, "mirror.corp.example")
	})

	t.Run("inflight_cancel_and_external_refresh_isolation", func(t *testing.T) {
		for _, tc := range []struct {
			name, envEndpoint    string
			initialOn, triggerUI bool
			patch                map[string]json.RawMessage
			wantCancel           bool
		}{
			{"disable_ui_cancels", "", false, true, nil, true},
			{"unrelated_theme_preserves", "", false, false, map[string]json.RawMessage{"theme": json.RawMessage(`"dark"`)}, false},
			{"external_proxy_preserves", "", true, false, map[string]json.RawMessage{"download_proxy": json.RawMessage(`"http://127.0.0.1:7890"`)}, false},
			{"external_disable_with_env_cancels", "https://mirror.example.org", true, false, map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("false")}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("HF_ENDPOINT", tc.envEndpoint)
				svc, s, drain := t4SettingsState(t, core.UserSettings{UseHFMirror: ptr(tc.initialOn)})
				entered, release := make(chan struct{}, 4), make(chan struct{})
				var canceled atomic.Bool
				t.Cleanup(core.SetTestProbeHFMirror(func(ctx context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
					entered <- struct{}{}
					select {
					case <-ctx.Done():
						canceled.Store(true)
						return provisioning.HFMirrorProbeResult{Endpoint: opts.Endpoint, Status: provisioning.HFMirrorProbeUnreachable, Cause: "cancelled"}
					case <-release:
						return provisioning.HFMirrorProbeResult{Endpoint: opts.Endpoint, Status: provisioning.HFMirrorProbeActive, HTTPStatus: 200}
					}
				}))
				if tc.triggerUI {
					tt := renderThemed(s.networkSettingsView, 980, 1100)
					defer tt.Close()
					settleFrames(tt)
					click(t, tt, tr("settings.hf_mirror.switch_label"))
					<-entered
					drain(t, 1)
					if !s.hfMirrorProbe.snapshot().probing {
						t.Fatal("expected probing=true while in flight")
					}
					click(t, tt, tr("settings.hf_mirror.switch_label"))
					close(release)
					drain(t, 1)
				} else {
					s.startHFMirrorProbe(tc.initialOn)
					<-entered
					updated, apiErr := svc.UpdateSettings(tc.patch)
					if apiErr != nil {
						t.Fatalf("UpdateSettings: %+v", apiErr)
					}
					s.applySettings(updated)
					if !tc.wantCancel {
						close(release)
						drain(t, 1)
					}
				}
				if tc.wantCancel {
					for d := time.Now().Add(2 * time.Second); !canceled.Load() && time.Now().Before(d); time.Sleep(10 * time.Millisecond) {
					}
				}
				if snap := s.hfMirrorProbe.snapshot(); tc.wantCancel && (!canceled.Load() || snap.probing || snap.hasResult) {
					t.Fatalf("expected canceled & cleared probe: canceled=%v snap=%+v", canceled.Load(), snap)
				} else if !tc.wantCancel && (canceled.Load() || !snap.hasResult || snap.result.Status != provisioning.HFMirrorProbeActive) {
					t.Fatalf("expected probe preserved: canceled=%v snap=%+v", canceled.Load(), snap)
				}
			})
		}
	})
}

func TestSettingsTabsVisualAuditHeadless(t *testing.T) {
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", "off")
	invalidateCommunityAuthDiskCache()
	t.Cleanup(func() {
		invalidateCommunityAuthDiskCache()
		design.SetDefaultAccent(core.AccentCobalt)
		setActiveFontSize(core.FontSizeDefault)
	})

	seedSettingsShell := func(theme, lang string) (*viewState, func()) {
		svc, _ := newTestService(t, core.UserSettings{})
		s := readyState("settings")
		s.ctx, s.service = t.Context(), svc
		s.settingsLoaded = true
		s.themeMode, s.accentMode, s.fontSizeMode, s.languageMode = theme, core.AccentCobalt, design.FontSizeDefault, lang
		s.reasoningMode, s.downloadSource, s.useHFMirror, s.notificationMode = core.ReasoningModeOn, core.DownloadSourceModelScope, true, core.NotificationModeAll
		s.minimizeToTray, s.appliedMinimizeToTray, s.keepServicesOnQuit = true, true, true
		ws := "/Users/dev/.inferyard/workspace"
		proxy := "http://127.0.0.1:7890"
		s.workspace, s.downloadProxy = ws, proxy
		s.settings = core.SettingsResponse{
			Settings: core.UserSettings{
				Theme: theme, Accent: core.AccentCobalt, FontSize: design.FontSizeDefault, Language: lang,
				ReasoningMode: core.ReasoningModeOn, DownloadSource: core.DownloadSourceModelScope,
				UseHFMirror: ptr(true), DownloadProxy: ptr(proxy), WorkspaceRoot: ptr(ws),
				MinimizeToTray: true, KeepServicesOnQuit: ptr(true), NotificationMode: core.NotificationModeAll,
			},
			Effective: core.EffectiveSettings{
				Theme: theme, Accent: core.AccentCobalt, FontSize: design.FontSizeDefault, Language: lang,
				ReasoningMode: core.ReasoningModeOn, DownloadSource: core.DownloadSourceModelScope,
				UseHFMirror: true, DownloadProxy: ptr(proxy), WorkspaceRoot: ptr(ws),
				MinimizeToTray: true, KeepServicesOnQuit: true, NotificationMode: core.NotificationModeAll,
				EffectiveHFEndpoint: core.HFMirrorEndpoint, HFEndpointSource: core.HFEndpointSourceMirrorSetting,
			},
		}
		s.ready.Workspace = core.DirectoryReadiness{Path: ptr(ws), Exists: true, Initialized: true}
		s.ready.CLI = core.InferyardProbe{Status: "ok", Version: ptr("0.0.75"), Source: "builtin"}
		s.hfMirrorProbe.hasResult = true
		s.hfMirrorProbe.result = core.HFMirrorProbeResponse{Endpoint: core.HFMirrorEndpoint, Status: provisioning.HFMirrorProbeActive, HTTPStatus: 200}
		s.cliLink = cliLinkUIState{
			loaded: true,
			status: core.CLILinkStatus{
				State:      core.CLILinkLinked,
				ActivePath: "/Users/dev/.local/bin/inferyard",
				LinkPath:   "/Users/dev/.local/bin/inferyard",
			},
		}
		s.updateState = core.UpdateState{State: core.UpdateUpToDate, CurrentVersion: "0.0.75"}
		s.buildInfo = func() core.BuildInfo {
			return core.BuildInfo{Version: "0.0.75", GitCommit: "c36be2339a7d4f10", BuildTime: "2026-12-25T10:00:00Z"}
		}
		s.nodes.tsnetStatus = remote.TSNetStatus{
			Enabled:     true,
			State:       remote.TSNetStateConnected,
			IPv4:        "100.64.9.10",
			DNSName:     "mac-studio.tailnet.ts.net",
			Account:     "dev@evolocal.ai",
			TailnetName: "evolocal.ts.net",
		}
		s.nodes.activeID = core.LocalNodeID
		s.nodes.snapshots = []core.NodeSnapshot{
			{Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Mac Studio M4 Max"}, Online: true},
			{Record: core.NodeRecord{NodeID: "node-gpu", DisplayName: "Linux RTX 5090", Platform: "linux/amd64"}, Online: true},
		}
		s.nodes.unifiedReports = []core.UnifiedReportSummary{{ReportRef: "remote://node-gpu/r1", IsRemote: true, NodeID: "node-gpu"}}
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
		return s, view
	}

	assertAllTabsSingleRow := func(t *testing.T, tt *ui.Tester) {
		t.Helper()
		keys := []string{"settings.tab.general", "settings.tab.network", "settings.tab.desktop", "settings.tab.workspace", "settings.tab.about"}
		var firstY, prevRight float32
		for i, k := range keys {
			r := requireFind(t, tt, tr(k))
			if i == 0 {
				firstY = r.Y
			} else {
				if diff := r.Y - firstY; diff < -1.5 || diff > 1.5 {
					t.Fatalf("settings tab %q wrapped vertically: y=%.1f firstY=%.1f", k, r.Y, firstY)
				}
				if r.X < prevRight-0.5 {
					t.Fatalf("settings tab %q overlaps previous tab: x=%.1f prevRight=%.1f", k, r.X, prevRight)
				}
			}
			prevRight = r.X + r.W
		}
	}

	t.Run("zh_light_and_dark_all_tabs", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s, view := seedSettingsShell(core.ThemeLight, core.LanguageZhHans)
		tt := ui.NewTesterWith(view, 1280, 860, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
		defer tt.Close()
		tt.Frame()
		advanceSettle(tt, time.Second)
		assertAllTabsSingleRow(t, tt)
		firstSectionY := requireFind(t, tt, tr("settings.group.display")).Y
		dumpVisualPNG(t, tt, "01_general_light_zh.png")

		for _, step := range []struct {
			key, sectionKey, png string
			tab                  int
		}{
			{"settings.tab.network", "settings.group.downloads", "02_network_light_zh.png", settingsTabNetwork},
			{"settings.tab.desktop", "settings.group.desktop_behavior", "03_desktop_light_zh.png", settingsTabDesktop},
			{"settings.tab.workspace", "settings.group.workspace_path", "04_workspace_light_zh.png", settingsTabWorkspace},
			{"settings.tab.about", "settings.about.title", "05_about_light_zh.png", settingsTabAbout},
		} {
			click(t, tt, tr(step.key))
			advanceSettle(tt, time.Second)
			if s.settingsTab != step.tab {
				t.Fatalf("clicking %s switched to tab %d, want %d", step.key, s.settingsTab, step.tab)
			}
			secY := requireFind(t, tt, tr(step.sectionKey)).Y
			if diff := secY - firstSectionY; diff < -2 || diff > 2 {
				t.Fatalf("tab %s first section top misaligned: y=%.1f want ~%.1f", step.key, secY, firstSectionY)
			}
			if step.tab == settingsTabNetwork {
				inputB := requireRole(t, tt, ui.RoleTextField, tr("settings.proxy.url_label")).Bounds
				saveB := requireRole(t, tt, ui.RoleButton, tr("settings.proxy.save")).Bounds
				if diff := saveB.Y - inputB.Y; diff < -4 || diff > 4 {
					t.Fatalf("wide proxy input and save button should stay on one row: inputY=%.1f saveY=%.1f", inputB.Y, saveB.Y)
				}
			}
			if step.tab == settingsTabWorkspace {
				inputB := requireRole(t, tt, ui.RoleTextField, tr("settings.workspace.label")).Bounds
				saveB := requireRole(t, tt, ui.RoleButton, tr("common.save")).Bounds
				if diff := saveB.Y - inputB.Y; diff < -4 || diff > 4 {
					t.Fatalf("wide workspace input and save button should stay on one row: inputY=%.1f saveY=%.1f", inputB.Y, saveB.Y)
				}
			}
			dumpVisualPNG(t, tt, step.png)
		}

		// Narrow mobile width check on Workspace tab.
		click(t, tt, tr("settings.tab.workspace"))
		tt.Resize(420, 844)
		advanceSettle(tt, time.Second)
		dumpVisualPNG(t, tt, "09_workspace_narrow_420_zh.png")

		// Dark mode check on General and Network tabs.
		sDark, viewDark := seedSettingsShell(core.ThemeDark, core.LanguageZhHans)
		ttDark := ui.NewTesterWith(viewDark, 1280, 860, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
		defer ttDark.Close()
		ttDark.Frame()
		advanceSettle(ttDark, time.Second)
		dumpVisualPNG(t, ttDark, "06_general_dark_zh.png")
		click(t, ttDark, tr("settings.tab.network"))
		advanceSettle(ttDark, time.Second)
		if sDark.settingsTab != settingsTabNetwork {
			t.Fatalf("dark network tab mismatch: %d", sDark.settingsTab)
		}
		dumpVisualPNG(t, ttDark, "07_network_dark_zh.png")
	})

	t.Run("en_1024_all_tabs_fit", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		_, viewEn := seedSettingsShell(core.ThemeLight, core.LanguageEn)
		ttEn := ui.NewTesterWith(viewEn, 1024, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
		defer ttEn.Close()
		ttEn.Frame()
		advanceSettle(ttEn, time.Second)
		assertAllTabsSingleRow(t, ttEn)
		click(t, ttEn, tr("settings.tab.network"))
		advanceSettle(ttEn, time.Second)
		dumpVisualPNG(t, ttEn, "08_network_light_en_1024.png")
	})
}
