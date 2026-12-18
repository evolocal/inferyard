package pages

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestMain(m *testing.M) {
	if os.Getenv("MYGO_LOCALE") == "" {
		_ = os.Setenv("MYGO_LOCALE", l10n.LanguageZhHans)
	}
	restore := l10n.SetTestLocale(l10n.LanguageZhHans)
	code := m.Run()
	restore()
	os.Exit(code)
}

func ptr[T any](v T) *T { return &v }

var (
	testTesterHubsMu sync.Mutex
	testTesterHubs   = map[*ui.Tester]*windowSignalHub{}
)

func syncTestSignals(tt *ui.Tester) {
	if tt == nil {
		return
	}
	testTesterHubsMu.Lock()
	hub := testTesterHubs[tt]
	testTesterHubsMu.Unlock()
	if hub != nil {
		hub.syncAll()
	}
}

func bumpTestTester(tt *ui.Tester) {
	if tt == nil {
		return
	}
	testTesterHubsMu.Lock()
	hub := testTesterHubs[tt]
	testTesterHubsMu.Unlock()
	if hub != nil {
		hub.bump()
	}
}

func testUI(view func(), width, height int) *ui.Tester {
	return testUIWithTheme(false, view, width, height)
}

func renderThemed(view func(), width, height int) *ui.Tester {
	return testUIWithTheme(true, view, width, height)
}

func testUIWithTheme(themed bool, view func(), width, height int) *ui.Tester {
	var hub *windowSignalHub
	tt := ui.NewTesterWith(func() {
		design.SetMotionInstant(true)
		hub = activeWindowHub()
		mount := func() {
			design.OverlayHost()
			ui.DynamicOn(func() uint64 {
				if hub != nil {
					return hub.rev.Get()
				}
				return 0
			}, func(_ uint64) {
				view()
			})
		}
		if themed {
			ui.Themed(studioTheme).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(mount)
			return
		}
		mount()
	}, float32(width), float32(height), ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: true},
	})
	if hub != nil {
		testTesterHubsMu.Lock()
		if len(testTesterHubs) > 1024 {
			clear(testTesterHubs)
		}
		testTesterHubs[tt] = hub
		testTesterHubsMu.Unlock()
	}
	return tt
}

func settleMotion(tt *ui.Tester) { tt.Advance(time.Second) }

func settleFrames(tt *ui.Tester) {
	bumpTestTester(tt)
	settleMotion(tt)
	tt.Frame()
}

func click(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
}

func testState() viewState {
	return viewState{
		navigationViewState: navigationViewState{selected: "dashboard"},
		settingsViewState:   settingsViewState{settingsLoaded: true},
		refreshRuntimeState: refreshRuntimeState{
			loaded: true,
			ready: core.Readiness{
				CLI:       core.InferyardProbe{Status: "ok", Version: ptr("1.0")},
				Workspace: core.DirectoryReadiness{Initialized: true},
				Results:   core.DirectoryReadiness{Exists: true},
				Models:    core.DirectoryReadiness{Exists: true},
			},
		},
		benchmarksViewState: benchmarksViewState{
			denied: map[string]bool{},
			progress: &inferyard.WorkspaceProgress{
				NextAction: "bind",
				Bundles: []inferyard.BundleProgress{
					{Bundle: "zh-core", Phase: "run_complete", BoundPath: ptr("/w/bound/zh-core-1")},
					{Bundle: "zh-svg-pelican", Phase: "bound_missing"},
				},
			},
		},
	}
}

func readyState(selected string) *viewState {
	return &viewState{
		navigationViewState: navigationViewState{selected: selected},
		benchmarksViewState: benchmarksViewState{denied: map[string]bool{}},
		refreshRuntimeState: refreshRuntimeState{
			loaded: true,
			ready: core.Readiness{
				CLI:       core.InferyardProbe{Status: "ok"},
				Workspace: core.DirectoryReadiness{Initialized: true},
				Results:   core.DirectoryReadiness{Exists: true},
				Models:    core.DirectoryReadiness{Exists: true},
			},
		},
	}
}

func remoteFormTestState(page string, online bool) *viewState {
	s := readyState(page)
	s.nodes.activeID = "node-a"
	s.nodes.snapshots = []core.NodeSnapshot{{
		Record: core.NodeRecord{NodeID: "node-a", DisplayName: "Linux GPU", Platform: "linux/amd64"},
		Online: online,
	}}
	s.nodes.reportsLoaded = true
	return s
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func newTestService(t *testing.T, settings core.UserSettings) (*core.Service, string) {
	t.Helper()
	dir := t.TempDir()
	if settings.WorkspaceRoot == nil {
		settings.WorkspaceRoot = &dir
	}
	settingsPath := filepath.Join(dir, "settings.json")
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, settingsPath, raw)
	ctx, cancel := context.WithCancel(context.Background())
	svc, err := core.New(ctx, core.Options{
		SettingsPath:  settingsPath,
		HostStatePath: filepath.Join(dir, "host.json"),
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = svc.Shutdown(context.Background())
	})
	return svc, dir
}

func setTestCoreVersion(t *testing.T, v string) {
	t.Helper()
	prev := core.Version
	core.Version = v
	t.Cleanup(func() { core.Version = prev })
}

func withWindowUpdates(s *viewState, cap int) func(t *testing.T, count int) {
	updates := make(chan func(), cap)
	s.updateWindow = func(fn func()) { updates <- fn }
	return func(t *testing.T, count int) {
		t.Helper()
		for i := range count {
			select {
			case upd := <-updates:
				upd()
				s.notify()
			case <-time.After(3 * time.Second):
				t.Fatalf("timed out waiting for window update %d/%d", i+1, count)
			}
		}
	}
}

func eligibleChecks(engines ...core.EngineAsset) core.EngineCheckOverview {
	m := make(map[string]core.EngineEligibility, len(engines))
	for _, e := range engines {
		m[e.Name] = core.EngineEligibility{State: core.EngineCheckEligible, Family: e.Family, Mode: e.Backend}
	}
	return core.EngineCheckOverview{Supported: true, Engines: m}
}

func newRegistryState(page string, engines []core.EngineAsset, models []core.ModelAsset) *viewState {
	s := readyState(page)
	s.serveSupported = true
	s.registry = core.Registry{Engines: engines, Models: models}
	s.checks = eligibleChecks(engines...)
	return s
}

func runningStandaloneSvc(id, model, engine, family string, ctx int64, port int) core.EngineState {
	if id == "" {
		id = core.ServiceIDFor(model, engine)
	}
	return core.EngineState{
		ServiceID:   id,
		State:       "running",
		Origin:      core.EngineOriginStandalone,
		Family:      family,
		EngineName:  engine,
		ModelName:   model,
		ContextSize: ctx,
		Port:        port,
	}
}

func requireFind(t *testing.T, tt *ui.Tester, label string) ui.Rect {
	t.Helper()
	r, ok := tt.Find(label)
	if !ok {
		t.Fatalf("missing element %q", label)
	}
	return r
}

func requireRole(t *testing.T, tt *ui.Tester, role ui.AccessRole, label string) ui.AccessInfo {
	t.Helper()
	info, ok := tt.AccessByRole(role, label)
	if !ok {
		t.Fatalf("missing %v %q", role, label)
	}
	return info
}

func requireNoRole(t *testing.T, tt *ui.Tester, role ui.AccessRole, label string) {
	t.Helper()
	if info, ok := tt.AccessByRole(role, label); ok {
		t.Fatalf("unexpected %v %q: %+v", role, label, info)
	}
}

func requireTexts(t *testing.T, tt *ui.Tester, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !tt.HasText(w) {
			t.Fatalf("missing text %q in %v", w, tt.Texts())
		}
	}
}

func requireNoTexts(t *testing.T, tt *ui.Tester, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if tt.HasText(u) {
			t.Fatalf("unexpected text %q in %v", u, tt.Texts())
		}
	}
}

func countText(tt *ui.Tester, target string) int {
	n := 0
	for _, txt := range tt.Texts() {
		if txt == target {
			n++
		}
	}
	return n
}

func reportFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/studio.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func reportFixtureService(t *testing.T) (*core.Service, string) {
	t.Helper()
	svc, root := newTestService(t, core.UserSettings{})
	dir := filepath.Join(root, "reports", "summary-1")
	writeTestFile(t, filepath.Join(dir, "studio.json"), reportFixture(t))
	return svc, dir
}
