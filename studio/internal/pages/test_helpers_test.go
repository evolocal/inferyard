package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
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

const (
	testAppleSiliconSnapshot = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4 Pro","logical_cpus":14,"memory_total_bytes":51539607552,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M4 Pro","memory_total_bytes":51539607552}]}}}`
	testWinNodeID            = "node-win-4090"
	testCloudNodeID          = "node-linux-h100"
	testROCmNodeID           = "node-linux-rocm"
)

func clickMatchedRole(t *testing.T, tt *ui.Tester, role ui.AccessRole, name string, pickLast bool) ui.AccessInfo {
	t.Helper()
	return clickMatchedRoleWhere(t, tt, role, name, pickLast, func(got string) bool { return got == name })
}

func clickMatchedRolePrefix(t *testing.T, tt *ui.Tester, role ui.AccessRole, prefix string, pickLast bool) ui.AccessInfo {
	t.Helper()
	return clickMatchedRoleWhere(t, tt, role, prefix, pickLast, func(got string) bool {
		return got == prefix || strings.HasPrefix(got, prefix+" · ")
	})
}

func clickMatchedRoleWhere(t *testing.T, tt *ui.Tester, role ui.AccessRole, desc string, pickLast bool, match func(string) bool) ui.AccessInfo {
	t.Helper()
	var matches []ui.AccessInfo
	var available []string
	for _, info := range tt.AccessAll() {
		if info.Role == role {
			available = append(available, fmt.Sprintf("%q(%.0f,%.0f %.0fx%.0f)", info.Name, info.Bounds.X, info.Bounds.Y, info.Bounds.W, info.Bounds.H))
		}
		if info.Role == role && match(info.Name) && info.Bounds.W > 0 && info.Bounds.H > 0 {
			matches = append(matches, info)
		}
	}
	if len(matches) == 0 {
		t.Fatalf("missing visible %v %q (available %v: [%s])", role, desc, role, strings.Join(available, ", "))
	}
	chosen := matches[0]
	if pickLast {
		chosen = matches[len(matches)-1]
	}
	tt.ClickAt(chosen.Bounds.Center())
	tt.Frame()
	return chosen
}

func clickTopmostRole(t *testing.T, tt *ui.Tester, role ui.AccessRole, name string) ui.AccessInfo {
	t.Helper()
	var best ui.AccessInfo
	found := false
	for _, info := range tt.AccessAll() {
		if info.Role == role && info.Name == name && info.Bounds.W > 0 && info.Bounds.H > 0 {
			if !found || info.Bounds.Y < best.Bounds.Y {
				best, found = info, true
			}
		}
	}
	if !found {
		t.Fatalf("missing visible %v %q", role, name)
	}
	tt.ClickAt(best.Bounds.Center())
	tt.Frame()
	return best
}

func replaceTextBoxInput(t *testing.T, tt *ui.Tester, label, value string, pickLast bool) {
	t.Helper()
	clickMatchedRole(t, tt, ui.RoleTextField, label, pickLast)
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	if value != "" {
		tt.Type(value)
	}
	settleFrames(tt)
}

func clickTextField(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	info := requireRole(t, tt, ui.RoleTextField, label)
	tt.ClickAt(info.Bounds.Center())
}

func hasTextContaining(tt *ui.Tester, needle string) bool {
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, needle) {
			return true
		}
	}
	return false
}

func overlayClickSettle(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	click(t, tt, label)
	settleFrames(tt)
}

func rlClickSettle(t *testing.T, tt *ui.Tester, label string) { overlayClickSettle(t, tt, label) }

func rlOpenSelect(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	info := requireRole(t, tt, ui.RolePopUpButton, label)
	tt.ClickAt(info.Bounds.Center())
	settleMotion(tt)
	tt.Frame()
}

func rlPickOption(t *testing.T, tt *ui.Tester, optionLabel string) {
	t.Helper()
	info := requireRole(t, tt, ui.RoleListItem, optionLabel)
	tt.ClickAt(info.Bounds.Center())
	settleMotion(tt)
	tt.Frame()
}

func rlSelectOption(t *testing.T, tt *ui.Tester, triggerLabel, optionLabel string) {
	t.Helper()
	rlOpenSelect(t, tt, triggerLabel)
	rlPickOption(t, tt, optionLabel)
}

func drainUpdates(t *testing.T, ch <-chan func(), count int) {
	t.Helper()
	for range count {
		select {
		case fn := <-ch:
			fn()
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for UI update callback")
		}
	}
}

func drainNodeUpdates(t *testing.T, updates <-chan func(), desc string, pred func() bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for !pred() {
		select {
		case fn := <-updates:
			fn()
		case <-deadline:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

func reactiveTester(s *viewState, fn func()) *ui.Tester {
	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		s.updateWindow = func(f func()) { c.Post(f) }
		ui.Themed(studioTheme).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			design.OverlayHost()
			s.reactiveSection(fn)()
		})
	}, 680, 480, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	return tt
}

func testNodeDeviceJSON(osName, arch, cpu string, memGB int64, gpuName string, gpuGB int64, gpuCount int) json.RawMessage {
	devs := make([]map[string]any, gpuCount)
	for i := range gpuCount {
		devs[i] = map[string]any{"vendor": "NVIDIA", "name": gpuName, "compute_capability": "8.9", "memory_total_bytes": gpuGB << 30}
	}
	raw, _ := json.Marshal(map[string]any{
		"hardware": map[string]any{
			"os": osName, "arch": arch, "cpu_model": cpu, "logical_cpus": 16,
			"memory_total_bytes": memGB << 30,
			"gpu":                map[string]any{"vendor": "nvidia", "backend": "cuda", "devices": devs},
		},
		"starter_recommendation": map[string]any{
			"definition": "starter-recommendation.v1", "status": "recommended",
			"engine": "llama-cpp", "model_id": "model-qwen3-4b-q4km", "model_title": "Qwen3-4B", "model_format": "gguf",
		},
	})
	return raw
}

func testNodeAssetsJSON(root string, models []inferyard.ScannedModel, engines []inferyard.ScannedEngine) json.RawMessage {
	if models == nil {
		models = []inferyard.ScannedModel{}
	}
	if engines == nil {
		engines = []inferyard.ScannedEngine{}
	}
	raw, _ := json.Marshal(map[string]any{
		"definition": "asset-scan.v1", "models": models, "engines": engines, "model_requests_sent": 0,
		"roots": []map[string]any{{"path": root, "kind": "models", "disk_usage_bytes": 4096, "disk_free_bytes": int64(400) << 30}},
	})
	return raw
}

func seedHeadlessNodesState(page string, fourNodes bool) *viewState {
	now := time.Now()
	winSeen, cloudSeen := now.Add(-20*time.Second), now.Add(-2*time.Hour)
	local := core.NodeSnapshot{
		Record:         core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Mac M3 Max", Hostname: "mac-m3", OS: "darwin", Arch: "arm64", Platform: "darwin/arm64", CLIVersion: core.Version, HardwareSummary: "macOS · M3 Max 48GB", Transport: core.NodeTransportLocal},
		Online:         true,
		DeviceSnapshot: core.DeviceResponse{Snapshot: json.RawMessage(testAppleSiliconSnapshot)},
	}
	win := core.NodeSnapshot{
		Record:         core.NodeRecord{NodeID: testWinNodeID, DisplayName: "Win-RTX4090", Hostname: "DESKTOP-RTX4090", OS: "windows", Arch: "amd64", Platform: "windows/amd64", CLIVersion: core.Version, HardwareSummary: "Windows 11 · RTX 4090 24GB", Transport: core.NodeTransportMTLS, LastSeenAt: &winSeen, NetworkHint: "LAN", LastRemoteAddr: "192.168.1.42:48860"},
		Online:         true,
		LatencyMS:      ptr(6),
		DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("windows", "amd64", "Ryzen 9", 64, "NVIDIA GeForce RTX 4090", 24, 1)},
		AssetsSnapshot: core.AssetsState{Snapshot: testNodeAssetsJSON(`D:\InferYard\workspace\models`,
			[]inferyard.ScannedModel{{Name: "Qwen3-14B-Q4_K_M", Format: "gguf", Available: true, SizeBytes: ptr(int64(9 << 30)), ContextLength: ptr(int64(131072)), Path: `D:\InferYard\workspace\models\Qwen3-14B-Q4_K_M.gguf`}},
			[]inferyard.ScannedEngine{{Path: `D:\InferYard\workspace\engines\llama-cpp-b8500\llama-server.exe`, Family: "llama-cpp", Version: "b8500", Distribution: "b8500-cuda", InstallMode: "binary", Managed: ptr(true), Deletable: ptr(true)}},
		)},
		Services: []core.EngineState{{
			ServiceID: "qwen-win", State: "running", ModelName: "Qwen3-32B-Q4_K_M", EngineName: "PolyStrata (CUDA)",
			Port: 48857, Endpoint: "http://127.0.0.1:48857", ServedModel: "Qwen3-32B-Q4_K_M", RuntimeMemoryGB: ptr(19.4),
		}},
	}
	cloud := core.NodeSnapshot{
		Record:         core.NodeRecord{NodeID: testCloudNodeID, DisplayName: "Lab-H100", Hostname: "gpu-node-h100", OS: "linux", Arch: "amd64", Platform: "linux/amd64", CLIVersion: core.Version, HardwareSummary: "Ubuntu 24.04 · 2× H100 80GB", Transport: core.NodeTransportMTLS, LastSeenAt: &cloudSeen, NetworkHint: "Tailscale", LastRemoteAddr: "100.84.1.18:48860"},
		Online:         false,
		DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("linux", "amd64", "EPYC 9354", 256, "NVIDIA H100 PCIe", 80, 2)},
	}
	snaps := []core.NodeSnapshot{local, win, cloud}
	if fourNodes {
		seenROCm := now.Add(-2 * time.Minute)
		snaps = append(snaps, core.NodeSnapshot{
			Record:         core.NodeRecord{NodeID: testROCmNodeID, DisplayName: "DevBox-ROCm", Hostname: "rocm-box", OS: "linux", Arch: "amd64", Platform: "linux/amd64", CLIVersion: "0.0.19", HardwareSummary: "Ubuntu 24.04 · RX 7900 XTX 24GB", Transport: core.NodeTransportSSH, LastSeenAt: &seenROCm},
			Online:         true,
			LatencyMS:      ptr(24),
			DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("linux", "amd64", "Ryzen 7", 64, "RX 7900 XTX", 24, 1)},
		})
	}
	s := readyState(page)
	s.nodes.snapshots = snaps
	s.nodes.activeID = testWinNodeID
	s.nodes.reportsLoaded = true
	s.nodes.setActiveNodeFn = func(string) *core.ApiError { return nil }
	s.nodes.renameNodeFn = func(id, name string) (core.NodeRecord, *core.ApiError) {
		s.updateViewIfActive(func() {
			for i := range s.nodes.snapshots {
				if s.nodes.snapshots[i].Record.NodeID == id {
					s.nodes.snapshots[i].Record.DisplayName = name
					break
				}
			}
		})
		return core.NodeRecord{NodeID: id, DisplayName: name}, nil
	}
	return s
}

func testUpdateRelease(version string) *core.UpdateRelease {
	return &core.UpdateRelease{
		Version:      version,
		ReleaseURL:   "https://github.com/evolocal/inferyard/releases/tag/v" + version,
		AssetURL:     "https://downloads.evolocal.ai/inferyard-v" + version + ".dmg",
		ChecksumsURL: "https://downloads.evolocal.ai/SHA256SUMS",
	}
}

func setupFeedbackFixture(t *testing.T, page string) *viewState {
	t.Helper()
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", "http://127.0.0.1:1")
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	s := readyState(page)
	s.ctx = t.Context()
	cliVer := "0.9.5"
	s.ready.CLI = core.InferyardProbe{Status: "ready", Version: &cliVer}
	s.buildInfo = func() core.BuildInfo { return core.BuildInfo{Version: "0.9.5", GitCommit: "abc1234def"} }
	s.device.Snapshot = json.RawMessage(`{"hardware":{"os_version":"15.3.1","cpu_model":"Apple M4 Max","memory_total_bytes":68719476736,"gpu":{"devices":[{"name":"Apple M4 Max"}]}}}`)
	return s
}

var (
	localeNamespacesOnce sync.Once
	localeNamespaces     []string
	localeNamespacesErr  error
	leakedI18nRegexOnce  sync.Once
	leakedI18nRegex      *regexp.Regexp
	leakedI18nURLRegex   = regexp.MustCompile(`https?://[^\s"'<>()]+`)
	leakedI18nFileExts   = map[string]bool{
		"json": true, "jsonl": true, "gguf": true, "yaml": true, "yml": true, "toml": true,
		"txt": true, "md": true, "log": true, "db": true, "sqlite": true, "exe": true,
		"dmg": true, "app": true, "sh": true, "py": true, "go": true, "js": true, "ts": true,
		"html": true, "css": true, "png": true, "svg": true, "jpg": true, "jpeg": true,
		"webp": true, "pdf": true, "zip": true, "tar": true, "gz": true, "bin": true,
		"safetensors": true, "onnx": true, "pt": true, "pth": true, "csv": true, "pem": true,
		"crt": true, "key": true, "env": true, "pkg": true, "deb": true, "rpm": true,
		"msi": true, "test": true,
	}
	leakedI18nDomainTLDs = map[string]bool{
		"com": true, "ai": true, "io": true, "org": true, "net": true, "edu": true, "gov": true,
	}
)

func allLocaleTopLevelNamespaces(t *testing.T) []string {
	t.Helper()
	localeNamespacesOnce.Do(func() {
		_, thisFile, _, ok := runtime.Caller(0)
		if !ok {
			localeNamespacesErr = fmt.Errorf("runtime.Caller failed")
			return
		}
		pattern := filepath.Join(filepath.Dir(thisFile), "..", "l10n", "locales", "*", "*.json")
		files, err := filepath.Glob(pattern)
		if err != nil {
			localeNamespacesErr = fmt.Errorf("glob %s: %w", pattern, err)
			return
		}
		if len(files) == 0 {
			localeNamespacesErr = fmt.Errorf("no locale files matched %s", pattern)
			return
		}
		seen := make(map[string]struct{}, 64)
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				localeNamespacesErr = fmt.Errorf("read %s: %w", file, err)
				return
			}
			var doc map[string]string
			if err := json.Unmarshal(raw, &doc); err != nil {
				localeNamespacesErr = fmt.Errorf("parse %s: %w", file, err)
				return
			}
			for key := range doc {
				if strings.HasPrefix(key, "@") {
					continue
				}
				if ns, _, ok := strings.Cut(key, "."); ok && ns != "" {
					seen[ns] = struct{}{}
				}
			}
		}
		out := make([]string, 0, len(seen))
		for ns := range seen {
			out = append(out, ns)
		}
		slices.Sort(out)
		localeNamespaces = out
	})
	if localeNamespacesErr != nil {
		t.Fatalf("allLocaleTopLevelNamespaces: %v", localeNamespacesErr)
	}
	if len(localeNamespaces) == 0 {
		t.Fatal("allLocaleTopLevelNamespaces: discovered 0 namespaces")
	}
	return slices.Clone(localeNamespaces)
}

func isI18nIdentBoundary(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
		b == '_' || b == '.' || b == '/' || b == '\\' || b == '-'
}

func findLeakedI18nKey(re *regexp.Regexp, raw string) string {
	if raw == "" || !strings.Contains(raw, ".") {
		return ""
	}
	cleaned := leakedI18nURLRegex.ReplaceAllString(raw, " ")
	for _, loc := range re.FindAllStringIndex(cleaned, -1) {
		start, end := loc[0], loc[1]
		if start > 0 && isI18nIdentBoundary(cleaned[start-1]) {
			continue
		}
		if end < len(cleaned) && isI18nIdentBoundary(cleaned[end]) {
			continue
		}
		candidate := cleaned[start:end]
		parts := strings.Split(candidate, ".")
		if len(parts) < 2 {
			continue
		}
		if !l10n.HasMessage(l10n.LanguageEn, candidate) {
			if len(parts) == 2 && leakedI18nFileExts[parts[1]] {
				continue
			}
			if leakedI18nDomainTLDs[parts[len(parts)-1]] {
				continue
			}
		}
		return candidate
	}
	return ""
}

func assertNoLeakedI18nKeys(t *testing.T, tt *ui.Tester, ctxLabel string) {
	t.Helper()
	namespaces := allLocaleTopLevelNamespaces(t)
	leakedI18nRegexOnce.Do(func() {
		escaped := make([]string, len(namespaces))
		for i, ns := range namespaces {
			escaped[i] = regexp.QuoteMeta(ns)
		}
		leakedI18nRegex = regexp.MustCompile(`(?:` + strings.Join(escaped, "|") + `)(?:\.[a-z][a-z0-9_]*)+`)
	})
	var leaks []string
	for _, info := range tt.AccessAll() {
		for _, field := range []struct {
			kind string
			val  string
		}{
			{"Name", info.Name},
			{"Value", info.Value},
			{"Description", info.Description},
		} {
			if leaked := findLeakedI18nKey(leakedI18nRegex, field.val); leaked != "" {
				leaks = append(leaks, fmt.Sprintf("role=%v %s=%q (matched %q)", info.Role, field.kind, field.val, leaked))
			}
		}
	}
	if len(leaks) > 0 {
		t.Errorf("%s: leaked raw i18n keys (%d):\n  %s", ctxLabel, len(leaks), strings.Join(leaks, "\n  "))
	}
}

func rectFinite(r ui.Rect) bool {
	return !math.IsNaN(float64(r.X)) && !math.IsInf(float64(r.X), 0) &&
		!math.IsNaN(float64(r.Y)) && !math.IsInf(float64(r.Y), 0) &&
		!math.IsNaN(float64(r.W)) && !math.IsInf(float64(r.W), 0) &&
		!math.IsNaN(float64(r.H)) && !math.IsInf(float64(r.H), 0)
}

func isPrimaryBoundsRole(r ui.AccessRole) bool {
	switch r {
	case ui.RoleHeading, ui.RoleTab, ui.RoleButton, ui.RoleSwitch, ui.RoleRadio,
		ui.RoleCheckBox, ui.RoleTextField, ui.RolePopUpButton, ui.RoleLink:
		return true
	default:
		return false
	}
}

func assertPageBoundsWithinViewport(t *testing.T, tt *ui.Tester, width, height float32, ctxLabel string) {
	t.Helper()
	all := tt.AccessAll()
	if len(all) == 0 || len(tt.Texts()) == 0 {
		t.Fatalf("%s: rendered tree is empty (access=%d texts=%d)", ctxLabel, len(all), len(tt.Texts()))
	}
	const eps = float32(1.5)
	desktop := width >= sidebar.MobileBreakpoint
	visibleHeading := false
	visibleControls := 0
	for _, info := range all {
		if !isPrimaryBoundsRole(info.Role) {
			continue
		}
		if info.Offscreen || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
			continue
		}
		// Skip nodes scrolled completely outside the vertical viewport.
		if info.Bounds.Y+info.Bounds.H <= 0 || info.Bounds.Y >= height {
			continue
		}
		if !rectFinite(info.Bounds) || !rectFinite(info.UnclippedBounds) {
			t.Errorf("%s: non-finite bounds on %v %q: bounds=%+v unclipped=%+v", ctxLabel, info.Role, info.Name, info.Bounds, info.UnclippedBounds)
			continue
		}
		visibleControls++
		if info.Role == ui.RoleHeading {
			visibleHeading = true
		}
		if info.Bounds.X < -eps || info.Bounds.X+info.Bounds.W > width+eps {
			t.Errorf("%s: visible %v %q spills horizontally outside [0, %.1f]: bounds=%+v unclipped=%+v",
				ctxLabel, info.Role, info.Name, width, info.Bounds, info.UnclippedBounds)
		}
		// On desktop, all visible primary controls must fit unclipped within the viewport.
		// On mobile (<768px), underline tab bars and segmented radio controls intentionally scroll inside horizontalFadeStrip.
		checkUnclipped := desktop || (info.Role != ui.RoleTab && info.Role != ui.RoleRadio)
		if checkUnclipped && (info.UnclippedBounds.X < -eps || info.UnclippedBounds.X+info.UnclippedBounds.W > width+eps) {
			t.Errorf("%s: visible %v %q unclipped bounds spill horizontally outside [0, %.1f]: bounds=%+v unclipped=%+v",
				ctxLabel, info.Role, info.Name, width, info.Bounds, info.UnclippedBounds)
		}
	}
	if !visibleHeading {
		t.Errorf("%s: expected at least one visible RoleHeading within %.0fx%.0f viewport", ctxLabel, width, height)
	}
	if visibleControls == 0 {
		t.Errorf("%s: expected visible primary controls within %.0fx%.0f viewport", ctxLabel, width, height)
	}
}

// knownBaselineStaticEffects must remain empty so all Studio pages enforce zero StaticEffects.
var knownBaselineStaticEffects []string

func isKnownBaselineStaticEffect(loc string) bool {
	norm := filepath.ToSlash(loc)
	for _, suffix := range knownBaselineStaticEffects {
		if strings.HasSuffix(norm, suffix) {
			return true
		}
	}
	return false
}

func assertCleanPageReactive(t *testing.T, tt *ui.Tester, ctxLabel string) {
	t.Helper()
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("%s: OwnedWrites (%d): %v", ctxLabel, len(w), w)
	}
	if sw := tt.StoreWrites(); len(sw) > 0 {
		t.Errorf("%s: StoreWrites (%d): %v", ctxLabel, len(sw), sw)
	}
	allStatic := tt.StaticEffects()
	var unexpectedStatic []string
	for _, loc := range allStatic {
		if !isKnownBaselineStaticEffect(loc) {
			unexpectedStatic = append(unexpectedStatic, loc)
		}
	}
	if len(unexpectedStatic) > 0 {
		t.Errorf("%s: unexpected StaticEffects (%d): %v", ctxLabel, len(unexpectedStatic), unexpectedStatic)
	}
	// Untracked reads are expected from DynamicOn-driven TokensOf()/shell getters; track count for visibility.
	untracked := tt.Untracked()
	t.Logf("%s: reactive diagnostics: OwnedWrites=0 StoreWrites=0 StaticEffects=%d(baseline) Untracked=%d",
		ctxLabel, len(allStatic), len(untracked))
}
