package pages

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

func TestPropSettingsSavePreservesInFlightEditsAndOtherGroups(t *testing.T) {
	svc, baseDir := newTestService(t, core.UserSettings{})
	paths := []string{
		filepath.Join(baseDir, "ws-a"),
		filepath.Join(baseDir, "ws-b"),
		filepath.Join(baseDir, "ws-c"),
		filepath.Join(baseDir, "ws-d"),
	}
	proxies := []string{"", "http://127.0.0.1:7890", "http://127.0.0.1:8080", "https://127.0.0.1:8443"}

	rapid.Check(t, func(rt *rapid.T) {
		initWS := rapid.SampledFrom(paths).Draw(rt, "initWS")
		initProxy := rapid.SampledFrom(proxies).Draw(rt, "initProxy")
		subWS := rapid.SampledFrom(paths).Draw(rt, "subWS")
		subProxy := rapid.SampledFrom(proxies).Draw(rt, "subProxy")
		inFlightWS := rapid.SampledFrom(paths).Draw(rt, "inFlightWS")
		inFlightProxy := rapid.SampledFrom(proxies).Draw(rt, "inFlightProxy")
		patchWS := rapid.Bool().Draw(rt, "patchWS")
		patchProxy := rapid.Bool().Draw(rt, "patchProxy")

		seed := map[string]json.RawMessage{}
		seed["workspace_root"], _ = json.Marshal(initWS)
		seed["download_proxy"], _ = json.Marshal(initProxy)
		seeded, seedErr := svc.UpdateSettings(seed)
		if seedErr != nil {
			rt.Fatalf("seed UpdateSettings failed: %+v", seedErr)
		}

		s := readyState("settings")
		s.service = svc
		s.settingsLoaded = true
		s.settings = seeded
		s.workspace = subWS
		s.downloadProxy = subProxy
		submitted := s.settingsDraft()

		s.workspace = inFlightWS
		s.downloadProxy = inFlightProxy

		patch := map[string]json.RawMessage{}
		if patchWS {
			patch["workspace_root"], _ = json.Marshal(subWS)
		}
		if patchProxy {
			patch["download_proxy"], _ = json.Marshal(subProxy)
		}

		_, err := s.persistSettings(patch, submitted, "saved")
		if err != nil {
			rt.Fatalf("persistSettings failed: %+v", err)
		}
		wantWS := pick(patchWS, subWS, initWS)
		wantProxy := pick(patchProxy, subProxy, initProxy)

		if emptyText(s.settings.Effective.WorkspaceRoot) != wantWS || emptyText(s.settings.Settings.DownloadProxy) != wantProxy {
			rt.Fatalf("s.settings not updated to saved value: ws=%q want=%q proxy=%q want=%q",
				emptyText(s.settings.Effective.WorkspaceRoot), wantWS, emptyText(s.settings.Settings.DownloadProxy), wantProxy)
		}
		if patchWS {
			if inFlightWS != submitted.workspace {
				if s.workspace != inFlightWS {
					rt.Fatalf("in-flight workspace edit clobbered: got %q want %q", s.workspace, inFlightWS)
				}
			} else if s.workspace != wantWS {
				rt.Fatalf("unmodified workspace draft not synced to response: got %q want %q", s.workspace, wantWS)
			}
		} else if s.workspace != inFlightWS {
			rt.Fatalf("unpatched workspace draft clobbered: got %q want %q", s.workspace, inFlightWS)
		}
		if patchProxy {
			if strings.TrimSpace(inFlightProxy) != strings.TrimSpace(submitted.downloadProxy) {
				if s.downloadProxy != inFlightProxy {
					rt.Fatalf("in-flight proxy edit clobbered: got %q want %q", s.downloadProxy, inFlightProxy)
				}
			} else if s.downloadProxy != strings.TrimSpace(wantProxy) {
				rt.Fatalf("unmodified proxy draft not synced to response: got %q want %q", s.downloadProxy, wantProxy)
			}
		} else if s.downloadProxy != inFlightProxy {
			rt.Fatalf("unpatched proxy draft clobbered: got %q want %q", s.downloadProxy, inFlightProxy)
		}
	})
}

func TestPropSettingsSaveGatedOnPathValidityAndDraftIsolation(t *testing.T) {
	wsInputs := []string{
		"", "   ", "relative/path", "./local", "../parent",
		"/tmp/with\x00nul", "/tmp/valid-ws", "/var/tmp/inferyard",
	}
	proxyInputs := []string{
		"", "http://127.0.0.1:7890", "not-a-url", "ftp://bad", "https://proxy.local:8443",
	}

	rapid.Check(t, func(rt *rapid.T) {
		ws := rapid.SampledFrom(wsInputs).Draw(rt, "ws")
		hasConfigured := rapid.Bool().Draw(rt, "hasConfigured")
		busy := rapid.Bool().Draw(rt, "busy")
		loaded := rapid.Bool().Draw(rt, "loaded")
		proxy := rapid.SampledFrom(proxyInputs).Draw(rt, "proxy")

		s := readyState("settings")
		s.settingsLoaded = loaded
		s.busy = busy
		s.workspace = ws
		s.downloadProxy = proxy
		if hasConfigured {
			s.settings.Settings.WorkspaceRoot = ptr("/tmp/configured")
			s.settings.Effective.WorkspaceRoot = ptr("/tmp/configured")
		}

		valid := s.validateSettings()
		trimmed := strings.TrimSpace(ws)
		if strings.ContainsRune(ws, '\x00') && valid {
			rt.Fatalf("NUL byte path %q falsely accepted as valid", ws)
		}
		if trimmed != "" && !filepath.IsAbs(trimmed) && valid {
			rt.Fatalf("relative path %q falsely accepted as valid", ws)
		}
		if trimmed == "" && hasConfigured && valid {
			rt.Fatalf("empty workspace path falsely accepted when configured root exists")
		}

		canSave := s.canSaveWorkspace()
		if (!valid || busy || !loaded) && canSave {
			rt.Fatalf("canSaveWorkspace()=true despite valid=%v busy=%v loaded=%v", valid, busy, loaded)
		}
		if hasConfigured && !s.workspaceEdited() && canSave {
			rt.Fatalf("canSaveWorkspace()=true when configured workspace is unedited")
		}

		tt := renderThemed(func() { s.proxySettingRows() }, 640, 240)
		settleFrames(tt)
		btn, ok := tt.AccessByRole(ui.RoleButton, tr("settings.proxy.save"))
		tt.Close()
		if !ok {
			rt.Fatalf("missing proxy save button")
		}
		trimmedProxy := strings.TrimSpace(proxy)
		proxyValid := trimmedProxy == "" || core.ValidateDownloadProxy(trimmedProxy)
		wantCanProxy := proxyValid && !busy && loaded && s.proxyEdited()
		if !btn.Disabled != wantCanProxy {
			rt.Fatalf("proxy save enabled=%v want=%v (valid=%v busy=%v loaded=%v edited=%v)",
				!btn.Disabled, wantCanProxy, proxyValid, busy, loaded, s.proxyEdited())
		}
	})
}

func TestPropWorkspaceSettingsViewUnprobedAndMismatchedReadinessPath(t *testing.T) {
	locales := []string{l10n.LanguageEn, l10n.LanguageZhHans}

	rapid.Check(t, func(rt *rapid.T) {
		loc := rapid.SampledFrom(locales).Draw(rt, "locale")
		restore := l10n.SetTestLocale(loc)
		defer restore()

		saved := rapid.SampledFrom([]string{"/tmp/ws-a", "/tmp/ws-a/", "/tmp/ws-a/./sub/.."}).Draw(rt, "saved")
		prev := "/tmp/ws-a"
		exists := rapid.Bool().Draw(rt, "exists")
		inited := rapid.Bool().Draw(rt, "inited")
		pendingCopy := l10n.T(loc, "settings.workspace.pending_check")

		renderDirHas := func(rd core.DirectoryReadiness, want string) {
			s := readyState("settings")
			s.settingsLoaded = true
			s.workspace = saved
			s.settings.Settings.WorkspaceRoot = ptr(saved)
			s.settings.Effective.WorkspaceRoot = ptr(saved)
			s.ready.Workspace = rd
			tt := renderThemed(func() { s.workspaceSettingsView() }, 720, 480)
			settleFrames(tt)
			found := tt.HasText(want)
			texts := tt.Texts()
			tt.Close()
			if !found {
				rt.Fatalf("workspaceSettingsView(saved=%q rd=%+v) missing %q in %v", saved, rd, want, texts)
			}
		}

		renderDirHas(core.DirectoryReadiness{Path: nil, Exists: exists, Initialized: inited}, pendingCopy)

		otherPath := rapid.SampledFrom([]string{"/tmp/ws-b", "/var/other", "/tmp/ws-a/child"}).Draw(rt, "otherPath")
		if !samePath(saved, otherPath) {
			renderDirHas(core.DirectoryReadiness{Path: ptr(otherPath), Exists: exists, Initialized: inited}, pendingCopy)
		}

		wantMatch := l10n.T(loc, "settings.dir.not_exists")
		if exists && inited {
			wantMatch = l10n.T(loc, "settings.dir.initialized")
		} else if exists {
			wantMatch = l10n.T(loc, "settings.dir.exists")
		}
		renderDirHas(core.DirectoryReadiness{Path: ptr(prev), Exists: exists, Initialized: inited}, wantMatch)
	})
}

func TestPropMinimizeToTrayStartupSyncAndIdempotence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		initial := rapid.Bool().Draw(rt, "initial")
		withHook := rapid.Bool().Draw(rt, "withHook")
		failApply := rapid.Bool().Draw(rt, "failApply")
		toggles := rapid.SliceOfN(rapid.Bool(), 0, 8).Draw(rt, "toggles")

		s := readyState("settings")
		var calls []bool
		if withHook {
			s.applyMinimizeToTray = func(v bool) error {
				calls = append(calls, v)
				if failApply {
					return errors.New("tray_unsupported")
				}
				return nil
			}
		}

		s.loadTraySettings(core.SettingsResponse{
			Settings:  core.UserSettings{MinimizeToTray: initial},
			Effective: core.EffectiveSettings{MinimizeToTray: initial},
		})

		if !withHook {
			if s.appliedMinimizeToTray != initial || s.minimizeToTray != initial {
				rt.Fatalf("nil applier: minimize=%v applied=%v want=%v", s.minimizeToTray, s.appliedMinimizeToTray, initial)
			}
			return
		}

		if initial {
			if len(calls) != 1 || !calls[0] {
				rt.Fatalf("startup with initial=true: calls=%v want=[true]", calls)
			}
			if failApply {
				if s.minimizeToTray || s.appliedMinimizeToTray || !s.trayUnavailable {
					rt.Fatalf("failed tray apply did not roll back & mark unavailable: min=%v app=%v unavail=%v",
						s.minimizeToTray, s.appliedMinimizeToTray, s.trayUnavailable)
				}
				s.loadTraySettings(core.SettingsResponse{Settings: core.UserSettings{MinimizeToTray: true}})
				if s.minimizeToTray || !s.trayUnavailable || len(calls) != 1 {
					rt.Fatalf("unavailable tray re-attempted apply on reload: min=%v unavail=%v calls=%v",
						s.minimizeToTray, s.trayUnavailable, calls)
				}
				return
			}
		} else if len(calls) != 0 {
			rt.Fatalf("startup with initial=false: calls=%v want=[]", calls)
		}

		countBefore := len(calls)
		_ = s.syncMinimizeToTrayIfNeeded()
		_ = s.syncMinimizeToTrayIfNeeded()
		if len(calls) != countBefore {
			rt.Fatalf("syncMinimizeToTrayIfNeeded not idempotent: calls %d -> %d", countBefore, len(calls))
		}

		failApply = false
		for _, next := range toggles {
			prevApplied := s.appliedMinimizeToTray
			s.minimizeToTray = next
			before := len(calls)
			if err := s.syncMinimizeToTrayIfNeeded(); err != nil {
				rt.Fatalf("unexpected sync error: %v", err)
			}
			wantDelta := 0
			if next != prevApplied {
				wantDelta = 1
			}
			if len(calls)-before != wantDelta {
				rt.Fatalf("toggle %v->%v caused %d calls, want %d", prevApplied, next, len(calls)-before, wantDelta)
			}
		}
	})
}

func TestPropStartupNativeLocalePreservesMygoLocaleEnvOverride(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		setting := rapid.SampledFrom([]string{"", "auto", "en", "zh-Hans", "ja-JP"}).Draw(rt, "setting")
		envVal := rapid.SampledFrom([]string{"", "   ", "\t\n", "en", "zh-Hans", "fr-FR"}).Draw(rt, "envVal")
		nilGetenv := rapid.Bool().Draw(rt, "nilGetenv")
		nilApply := rapid.Bool().Draw(rt, "nilApply")

		var getenv func(string) string
		if !nilGetenv {
			getenv = func(k string) string {
				if k == "MYGO_LOCALE" {
					return envVal
				}
				return ""
			}
		}
		called := 0
		gotSetting := ""
		var apply func(string)
		if !nilApply {
			apply = func(v string) {
				called++
				gotSetting = v
			}
		}

		syncStartupNativeLocaleWith(setting, getenv, apply)

		wantCalled := !nilApply && (nilGetenv || strings.TrimSpace(envVal) == "")
		if wantCalled {
			if called != 1 || gotSetting != setting {
				rt.Fatalf("expected apply(%q) called once, got called=%d arg=%q", setting, called, gotSetting)
			}
		} else if called != 0 {
			rt.Fatalf("expected apply skipped (env=%q nilApply=%v), got %d calls", envVal, nilApply, called)
		}
	})
}

func TestPropWorkspaceAndReportsResetRestoresDefaultTab(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tab := rapid.SampledFrom([]int{reportsTabList, reportsTabAgentBench, reportsTabSweeps, 99}).Draw(rt, "reportsTab")
		hasOpened := rapid.Bool().Draw(rt, "hasOpened")
		histPath := rapid.SampledFrom([]string{"", "/tmp/run/1"}).Draw(rt, "histPath")
		compareOpen := rapid.Bool().Draw(rt, "compareOpen")
		syncOpen := rapid.Bool().Draw(rt, "syncOpen")

		makeState := func() *viewState {
			s := readyState("reports")
			s.reportsTab = tab
			s.historyDetailPath = histPath
			s.nodes.compareOpen = compareOpen
			s.nodes.reportSyncOpen = syncOpen
			if hasOpened {
				s.openedReport = &reportViewState{reference: "rep-1"}
			}
			return s
		}

		s1 := makeState()
		s1.resetWorkspace()
		if s1.reportsTab != reportsTabList || s1.openedReport != nil || s1.historyDetailPath != "" {
			rt.Fatalf("resetWorkspace left reportsTab=%d opened=%v hist=%q", s1.reportsTab, s1.openedReport != nil, s1.historyDetailPath)
		}
		s1.resetWorkspace()
		if s1.reportsTab != reportsTabList || s1.openedReport != nil {
			rt.Fatalf("resetWorkspace not idempotent")
		}

		s2 := makeState()
		s2.resetActivePage("reports")
		if s2.historyDetailPath != "" || s2.nodes.compareOpen || s2.nodes.reportSyncOpen || s2.openedReport != nil {
			rt.Fatalf("resetActivePage(reports) left transient state: hist=%q compare=%v sync=%v opened=%v",
				s2.historyDetailPath, s2.nodes.compareOpen, s2.nodes.reportSyncOpen, s2.openedReport != nil)
		}
		if hasOpened && s2.reportsTab != reportsTabList {
			rt.Fatalf("resetActivePage(reports) with openedReport != nil left reportsTab=%d want %d", s2.reportsTab, reportsTabList)
		}
	})
}

func TestPropNavigationAlwaysDisarmsPendingDestructivePrompt(t *testing.T) {
	pages := []string{"overview", "services", "models", "engines", "benchmarks", "reports", "settings"}
	details := []string{"", "task-1", "task-2"}
	kinds := []destructiveKind{
		destructiveCancelRun, destructiveStopEngine, destructiveStopService,
		destructiveCancelDownload, destructiveDeletePreset,
	}

	rapid.Check(t, func(rt *rapid.T) {
		p1 := rapid.SampledFrom(pages).Draw(rt, "p1")
		d1 := ""
		if p1 == "benchmarks" {
			d1 = rapid.SampledFrom(details).Draw(rt, "d1")
		}
		kind := rapid.SampledFrom(kinds).Draw(rt, "kind")
		reqID := rapid.SampledFrom([]string{"id-1", "id-2"}).Draw(rt, "reqID")

		s := readyState(p1)
		s.detailID = d1
		s.clearPromptOnNavigation()
		armed := destructiveRequest{kind: string(kind), id: reqID}
		s.pendingDestructive = armed

		s.clearPromptOnNavigation()
		if s.pendingDestructive != armed {
			rt.Fatalf("same-screen clearPromptOnNavigation cleared pendingDestructive")
		}

		p2 := rapid.SampledFrom(pages).Draw(rt, "p2")
		d2 := ""
		if p2 == "benchmarks" {
			d2 = rapid.SampledFrom(details).Draw(rt, "d2")
		}
		changed := canonicalPageID(p1) != canonicalPageID(p2) || d1 != d2
		s.selected, s.detailID = p2, d2
		s.clearPromptOnNavigation()
		if changed && s.pendingDestructive != (destructiveRequest{}) {
			rt.Fatalf("screen change (%s/%s -> %s/%s) failed to disarm pendingDestructive", p1, d1, p2, d2)
		}
		if !changed && s.pendingDestructive != armed {
			rt.Fatalf("unchanged screen (%s/%s) unexpectedly cleared pendingDestructive", p1, d1)
		}

		s.pendingDestructive = armed
		s.navigateToNow(p1, d1)
		if s.pendingDestructive != (destructiveRequest{}) {
			rt.Fatalf("navigateToNow failed to disarm pendingDestructive")
		}
	})
}
