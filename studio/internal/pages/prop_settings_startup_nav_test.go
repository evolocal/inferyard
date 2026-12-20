package pages

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

// INF-SUI2-666069a1-23: saving settings preserves concurrent in-flight edits and untouched draft groups.
func TestPropSettingsSavePreservesInFlightEditsAndOtherGroups(t *testing.T) {
	paths := []string{"/tmp/ws-a", "/tmp/ws-b", "/tmp/ws-c", "/tmp/ws-d"}
	proxies := []string{"", "http://127.0.0.1:7890", "http://127.0.0.1:8080", "socks5://127.0.0.1:1080"}

	rapid.Check(t, func(rt *rapid.T) {
		initWS := rapid.SampledFrom(paths).Draw(rt, "initWS")
		initProxy := rapid.SampledFrom(proxies).Draw(rt, "initProxy")
		subWS := rapid.SampledFrom(paths).Draw(rt, "subWS")
		subProxy := rapid.SampledFrom(proxies).Draw(rt, "subProxy")
		inFlightWS := rapid.SampledFrom(paths).Draw(rt, "inFlightWS")
		inFlightProxy := rapid.SampledFrom(proxies).Draw(rt, "inFlightProxy")
		respWS := rapid.SampledFrom(paths).Draw(rt, "respWS")
		respProxy := rapid.SampledFrom(proxies).Draw(rt, "respProxy")
		patchWS := rapid.Bool().Draw(rt, "patchWS")
		patchProxy := rapid.Bool().Draw(rt, "patchProxy")

		s := readyState("settings")
		s.settingsLoaded = true
		s.settings = core.SettingsResponse{
			Settings:  core.UserSettings{WorkspaceRoot: ptr(initWS), DownloadProxy: ptr(initProxy)},
			Effective: core.EffectiveSettings{WorkspaceRoot: ptr(initWS), DownloadProxy: ptr(initProxy)},
		}
		s.workspace = subWS
		s.downloadProxy = subProxy
		submitted := s.settingsDraft()

		// Simulate user typing while save is in flight.
		s.workspace = inFlightWS
		s.downloadProxy = inFlightProxy

		patch := map[string]json.RawMessage{}
		if patchWS {
			patch["workspace_root"], _ = json.Marshal(subWS)
		}
		if patchProxy {
			patch["download_proxy"], _ = json.Marshal(subProxy)
		}
		value := core.SettingsResponse{
			Settings:  core.UserSettings{WorkspaceRoot: ptr(respWS), DownloadProxy: ptr(respProxy)},
			Effective: core.EffectiveSettings{WorkspaceRoot: ptr(respWS), DownloadProxy: ptr(respProxy)},
		}

		s.syncSavedGroups(patch, submitted, value)

		if emptyText(s.settings.Effective.WorkspaceRoot) != respWS || emptyText(s.settings.Settings.DownloadProxy) != respProxy {
			rt.Fatalf("s.settings not updated to saved value")
		}
		// Workspace draft invariant:
		if patchWS {
			if inFlightWS != submitted.workspace {
				if s.workspace != inFlightWS {
					rt.Fatalf("in-flight workspace edit clobbered: got %q want %q", s.workspace, inFlightWS)
				}
			} else if s.workspace != respWS {
				rt.Fatalf("unmodified workspace draft not synced to response: got %q want %q", s.workspace, respWS)
			}
		} else if s.workspace != inFlightWS {
			rt.Fatalf("unpatched workspace draft clobbered: got %q want %q", s.workspace, inFlightWS)
		}
		// Proxy draft invariant:
		if patchProxy {
			if strings.TrimSpace(inFlightProxy) != strings.TrimSpace(submitted.downloadProxy) {
				if s.downloadProxy != inFlightProxy {
					rt.Fatalf("in-flight proxy edit clobbered: got %q want %q", s.downloadProxy, inFlightProxy)
				}
			} else if s.downloadProxy != strings.TrimSpace(respProxy) {
				rt.Fatalf("unmodified proxy draft not synced to response: got %q want %q", s.downloadProxy, respProxy)
			}
		} else if s.downloadProxy != inFlightProxy {
			rt.Fatalf("unpatched proxy draft clobbered: got %q want %q", s.downloadProxy, inFlightProxy)
		}
	})
}

// INF-SUI2-6507a6ac-25: settings save gated on path validity and draft isolation.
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

		valid := s.workspaceValid()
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

		canProxy := s.canSaveProxy()
		if (!s.proxyValid() || busy || !loaded || !s.proxyEdited()) && canProxy {
			rt.Fatalf("canSaveProxy()=true despite valid=%v busy=%v loaded=%v edited=%v",
				s.proxyValid(), busy, loaded, s.proxyEdited())
		}
	})
}

// INF-SUI2-d828f412-18 & INF-SUI2-e505d4b5-19:
// unprobed workspace directory (Path==nil) and mismatched readiness path both report pending_check.
func TestPropDirectoryStateUnprobedAndMismatchedReadinessPath(t *testing.T) {
	locales := []string{l10n.LanguageEn, l10n.LanguageZhHans}

	rapid.Check(t, func(rt *rapid.T) {
		loc := rapid.SampledFrom(locales).Draw(rt, "locale")
		saved := rapid.SampledFrom([]string{"/tmp/ws-a", "/tmp/ws-a/", "/tmp/ws-a/./sub/.."}).Draw(rt, "saved")
		prev := "/tmp/ws-a"
		exists := rapid.Bool().Draw(rt, "exists")
		inited := rapid.Bool().Draw(rt, "inited")
		pendingCopy := l10n.T(loc, "settings.workspace.pending_check")

		// 1. Unprobed (Path == nil) -> ALWAYS pending_check regardless of Exists/Initialized.
		gotUnprobed := directoryStateFor(loc, saved, core.DirectoryReadiness{Path: nil, Exists: exists, Initialized: inited}, prev)
		if gotUnprobed != pendingCopy {
			rt.Fatalf("unprobed directoryStateFor(%q)=%q want pending_check %q", saved, gotUnprobed, pendingCopy)
		}

		// 2. Mismatched readiness path -> ALWAYS pending_check regardless of Exists/Initialized.
		otherPath := rapid.SampledFrom([]string{"/tmp/ws-b", "/var/other", "/tmp/ws-a/child"}).Draw(rt, "otherPath")
		if !samePath(saved, otherPath) {
			gotMismatch := directoryStateFor(loc, saved, core.DirectoryReadiness{Path: ptr(otherPath), Exists: exists, Initialized: inited}, prev)
			if gotMismatch != pendingCopy {
				rt.Fatalf("mismatched readiness path (%q vs %q) gave %q want pending_check %q",
					saved, otherPath, gotMismatch, pendingCopy)
			}
		}

		// 3. Matching readiness path reports exact Exists/Initialized state.
		gotMatch := directoryStateFor(loc, saved, core.DirectoryReadiness{Path: ptr(prev), Exists: exists, Initialized: inited}, prev)
		wantMatch := l10n.T(loc, "settings.dir.not_exists")
		if exists && inited {
			wantMatch = l10n.T(loc, "settings.dir.initialized")
		} else if exists {
			wantMatch = l10n.T(loc, "settings.dir.exists")
		}
		if gotMatch != wantMatch {
			rt.Fatalf("matching readiness path gave %q want %q", gotMatch, wantMatch)
		}
	})
}

// INF-SUI1-db732b27-26: minimize-to-tray startup sync applies persisted true on bindWindowHooks and is idempotent.
func TestPropMinimizeToTrayStartupSyncAndIdempotence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		initial := rapid.Bool().Draw(rt, "initial")
		withHook := rapid.Bool().Draw(rt, "withHook")
		failApply := rapid.Bool().Draw(rt, "failApply")
		toggles := rapid.SliceOfN(rapid.Bool(), 0, 8).Draw(rt, "toggles")

		s := readyState("settings")
		s.minimizeToTray = initial

		var calls []bool
		var hooks []WindowHooks
		if withHook {
			hooks = []WindowHooks{{
				BindTray: func(_ *mygo.Window) func(bool) error {
					return func(v bool) error {
						calls = append(calls, v)
						if failApply {
							return errors.New("tray_unsupported")
						}
						return nil
					}
				},
			}}
		}

		unsub := s.bindWindowHooks(nil, hooks, initial)
		if unsub != nil {
			defer unsub()
		}

		if !withHook {
			if s.appliedMinimizeToTray != initial {
				rt.Fatalf("nil BindTray: appliedMinimizeToTray=%v want=%v", s.appliedMinimizeToTray, initial)
			}
			return
		}

		// With BindTray: startup must call applier with true iff initial==true.
		if initial {
			if len(calls) != 1 || !calls[0] {
				rt.Fatalf("startup with initial=true: calls=%v want=[true]", calls)
			}
		} else if len(calls) != 0 {
			rt.Fatalf("startup with initial=false: calls=%v want=[]", calls)
		}

		// Idempotence: repeated syncMinimizeToTrayIfNeeded with unchanged setting makes 0 extra calls.
		countBefore := len(calls)
		_ = s.syncMinimizeToTrayIfNeeded()
		_ = s.syncMinimizeToTrayIfNeeded()
		if len(calls) != countBefore {
			rt.Fatalf("syncMinimizeToTrayIfNeeded not idempotent: calls %d -> %d", countBefore, len(calls))
		}

		// Subsequent toggles invoke applier strictly on actual state changes.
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

// INF-SUI1-6d57479b-84: syncStartupNativeLocaleWith preserves MYGO_LOCALE env override.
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

// INF-SUI2-b7acf0f7-39: resetWorkspace and resetReportsPage always restore reportsTabList and clear opened report.
func TestPropWorkspaceAndReportsResetRestoresDefaultTab(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tab := rapid.SampledFrom([]int{reportsTabList, reportsTabSpeed, reportsTabSweeps, 99}).Draw(rt, "reportsTab")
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

		// 1. resetWorkspace unconditionally restores reportsTabList & clears openedReport (idempotent).
		s1 := makeState()
		s1.resetWorkspace()
		if s1.reportsTab != reportsTabList || s1.openedReport != nil || s1.historyDetailPath != "" {
			rt.Fatalf("resetWorkspace left reportsTab=%d opened=%v hist=%q", s1.reportsTab, s1.openedReport != nil, s1.historyDetailPath)
		}
		s1.resetWorkspace()
		if s1.reportsTab != reportsTabList || s1.openedReport != nil {
			rt.Fatalf("resetWorkspace not idempotent")
		}

		// 2. resetReportsPage clears historyDetailPath & dialogs; when openedReport != nil closes it and restores reportsTabList.
		s2 := makeState()
		s2.resetReportsPage()
		if s2.historyDetailPath != "" || s2.nodes.compareOpen || s2.nodes.reportSyncOpen || s2.openedReport != nil {
			rt.Fatalf("resetReportsPage left transient state: hist=%q compare=%v sync=%v opened=%v",
				s2.historyDetailPath, s2.nodes.compareOpen, s2.nodes.reportSyncOpen, s2.openedReport != nil)
		}
		if hasOpened && s2.reportsTab != reportsTabList {
			rt.Fatalf("resetReportsPage with openedReport != nil left reportsTab=%d want %d", s2.reportsTab, reportsTabList)
		}
	})
}

// INF-SUI2-36e47074-47: changing page or detailID always disarms pendingDestructive; staying on same screen preserves it.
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
		s.clearPromptOnNavigation() // sync initial promptPage
		armed := destructiveRequest{kind: string(kind), id: reqID}
		s.pendingDestructive = armed

		// Same (page, detailID) preserves armed prompt.
		s.clearPromptOnNavigation()
		if s.pendingDestructive != armed {
			rt.Fatalf("same-screen clearPromptOnNavigation cleared pendingDestructive")
		}

		// Changing page or detailID via clearPromptOnNavigation disarms prompt.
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

		// navigateToNow ALWAYS disarms pendingDestructive.
		s.pendingDestructive = armed
		s.navigateToNow(p1, d1)
		if s.pendingDestructive != (destructiveRequest{}) {
			rt.Fatalf("navigateToNow failed to disarm pendingDestructive")
		}
	})
}
