package pages

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
)

func c3SeedClientsFixture(t *testing.T, w, h float32) *clientsFixture {
	t.Helper()
	const eng = "llama.cpp · Metal"
	f := &clientsFixture{
		magpie:    magpieImportedStatus(),
		gwRunning: true,
		routes: []core.GatewayRoute{
			{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", DisplayName: "Qwen3 8B", TargetKey: core.GatewayTargetKeyLocal("svc-qwen", 8081), Scope: "local", ServiceID: "svc-qwen", IsCurrent: true},
		},
	}
	f.extras = []core.ClientStatus{
		{
			ClientID: "codex", DisplayName: "Codex", Kind: clientconnect.ClientKindCLI, Installed: true, Version: "0.180.0",
			CanConfigure: true, CanLaunch: true, CanRestore: false,
			Phase: clientconnect.PhaseNeedsConnect, ConfigPath: "~/.codex/config.toml",
			LaunchSnippet: "inferyard launch codex",
			ConfigSnippet: "[model_providers.inferyard]\nbase_url = \"http://127.0.0.1:11435/v1\"",
		},
		{
			ClientID: "dima", DisplayName: "Dima", Kind: clientconnect.ClientKindCLI, Installed: true, Version: "0.4.0",
			CanConfigure: true, CanLaunch: true, CanRestore: false,
			Phase: clientconnect.PhaseNeedsConnect, ConfigPath: "~/.dima/config.json",
			LaunchSnippet: "inferyard launch dima",
		},
		{
			ClientID: "pi", DisplayName: "Pi", Kind: clientconnect.ClientKindCLI, Installed: true, Version: "1.2.0",
			CanConfigure: true, CanLaunch: true, CanRestore: true, Configured: true, Ready: true, UsesGateway: true,
			Phase: clientconnect.PhaseReady, ConfigPath: "~/.pi/agent/models.json",
			LaunchSnippet: "inferyard launch pi",
		},
		{
			ClientID: "dsh", DisplayName: "DSH", Kind: clientconnect.ClientKindCLI, Installed: false,
			Phase:         clientconnect.PhaseMissing,
			PrimaryAction: core.ClientConnectAction{Kind: clientconnect.ActionOpenURL, URL: "https://github.com/deepseek-ai/deepseek-harness"},
		},
	}
	f.s = newRegistryState("services",
		[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}},
		[]core.ModelAsset{{Name: "Qwen3-8B-Q4.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), Path: "/models/qwen3.gguf"}},
	)
	f.s.checks.Engines[eng] = core.EngineEligibility{State: core.EngineCheckEligible, Family: "llama-cpp"}
	f.s.ctx = t.Context()
	f.s.device = core.DeviceResponse{Snapshot: json.RawMessage(t1AppleM4Snap)}
	f.s.detectClientsFn = func(context.Context) []core.ClientStatus {
		f.calls.Add(1)
		return append([]core.ClientStatus{magpieTestClientStatus(f.magpie, f.routes)}, f.extras...)
	}
	f.s.applyClientWithModelFn = func(_ context.Context, id, model string) (core.ClientApplyResult, *core.ApiError) {
		f.applied = append(f.applied, clientApplyCall{id: id, model: model})
		for i := range f.extras {
			if f.extras[i].ClientID == id {
				f.extras[i].Configured, f.extras[i].Ready, f.extras[i].UsesGateway, f.extras[i].CanRestore = true, true, true, true
				f.extras[i].Phase = clientconnect.PhaseReady
			}
		}
		return core.ClientApplyResult{ConfigPath: "/tmp/" + id + ".json"}, nil
	}
	f.s.restoreClientFn = func(_ context.Context, id string) (core.ClientRestoreResult, *core.ApiError) {
		f.restored = append(f.restored, id)
		for i := range f.extras {
			if f.extras[i].ClientID == id {
				f.extras[i].Configured, f.extras[i].Ready, f.extras[i].UsesGateway, f.extras[i].CanRestore = false, false, false, false
				f.extras[i].Phase = clientconnect.PhaseNeedsConnect
			}
		}
		return core.ClientRestoreResult{ConfigPath: "/tmp/" + id + ".json", Removed: true}, nil
	}
	f.s.gatewayStatusFn = func() core.GatewayStatus {
		return core.GatewayStatus{
			Running: true, BaseURL: clientsTestGateway, CurrentModel: core.LocalGatewayCurrentModel,
			CurrentTarget: &f.routes[0], Routes: f.routes,
		}
	}
	f.updates = t1Updates(f.s)
	var view func()
	f.s.shell, view = sidebar.NewHeadless(f.s.shellOptions("InferYard Studio"))
	f.tt = ui.NewTesterWith(view, w, h, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	t.Cleanup(f.tt.Close)
	f.tt.Frame()
	advanceSettle(f.tt, time.Second)
	return f
}

func TestC3ServicesRunningMergedAgentDockAndWorkbenchHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	f := c3SeedClientsFixture(t, 1740, 950)
	svc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal", "llama-cpp", 8192, 8081)
	svc.Endpoint, svc.EstimatedMemoryGB = "http://127.0.0.1:8081", 6.2
	f.s.managedServices, f.s.engineState = []core.EngineState{svc}, svc
	f.s.recentServices = []core.ServicePreset{{
		NodeID: core.LocalNodeID, Model: "Qwen3-8B-Q4.gguf", Engine: "llama.cpp · Metal",
		PresetName: "32K-Q8", ContextSize: 32768, LastStartedAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
	}}
	f.focus(t, "initial client detection")

	requireTexts(t, f.tt,
		tr("services.card.clients_dock.title"),
		tr("services.card.clients_dock.manage_all"),
		core.LocalGatewayCurrentModel,
		tr("services.memory_card.title"),
		trf("services.tab.clients_count", "count", 2),
		"Magpie", "Codex", "Dima", "Pi",
	)
	requireNoTexts(t, f.tt, "内存充足")
	svcR := requireFind(t, f.tt, "Qwen3-8B-Q4.gguf")
	memR := requireFind(t, f.tt, tr("services.memory_card.title"))
	t1Must(t, memR.X > svcR.X+svcR.W, "wide 7:5 workbench must place live memory card to right of service card: svc=%+v mem=%+v", svcR, memR)
	svcCard := requireRole(t, f.tt, ui.RoleGroup, tr("services.section.managed")).Bounds
	memCard := requireRole(t, f.tt, ui.RoleGroup, tr("services.memory_card.title")).Bounds
	t1Must(t, math.Abs(float64(svcCard.Y-memCard.Y)) <= 0.5, "wide services top cards must align vertically: svc=%+v mem=%+v", svcCard, memCard)

	magR := requireFind(t, f.tt, trf("services.clients.action.details_for", "client", "Magpie"))
	codexR := requireFind(t, f.tt, trf("services.clients.action.details_for", "client", "Codex"))
	dimaR := requireFind(t, f.tt, trf("services.clients.action.details_for", "client", "Dima"))
	codexActR := requireFind(t, f.tt, trf("services.card.clients_dock.connect_for", "client", "Codex"))
	t1Must(t, codexR.X > magR.X && (dimaR.X > codexR.X || dimaR.Y > magR.Y), "expected compact horizontal agent dock flow: mag=%+v codex=%+v dima=%+v", magR, codexR, dimaR)
	t1Must(t, math.Abs(float64(magR.H-codexR.H)) <= 1 && math.Abs(float64(magR.Y-codexR.Y)) <= 1, "row1 dock chips must share height/Y: mag=%+v codex=%+v", magR, codexR)
	t1Must(t, math.Abs(float64((codexActR.Y+codexActR.H/2)-(codexR.Y+codexR.H/2))) <= 2, "dock action button must be vertically centered: btn=%+v row=%+v", codexActR, codexR)

	click(t, f.tt, trf("services.card.clients_dock.connect_for", "client", "Codex"))
	f.drain(t, "dock one-click connect codex")
	t1Must(t, len(f.applied) == 1 && f.applied[0] == (clientApplyCall{id: "codex", model: ""}), "dock connect applied=%+v", f.applied)
	requireTexts(t, f.tt, trf("services.tab.clients_count", "count", 3))

	click(t, f.tt, trf("services.card.clients_dock.disconnect_for", "client", "Codex"))
	f.drain(t, "dock one-click disconnect codex")
	t1Must(t, slices.Equal(f.restored, []string{"codex"}), "dock disconnect restored=%v", f.restored)
	requireTexts(t, f.tt, trf("services.tab.clients_count", "count", 2))

	click(t, f.tt, tr("services.card.clients_dock.manage_all"))
	f.drain(t, "switch to clients tab via dock link")
	t1Must(t, f.s.selected == "services" && f.s.servicesTab == servicesTabClients, "expected services/clients tab, got %q/%d", f.s.selected, f.s.servicesTab)
}

func TestC3ServicesEmptyRunnableFirstDualColHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	const eng = "llama.cpp · Metal"
	const snap16G = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4","logical_cpus":10,"memory_total_bytes":17179869184,"memory_available_bytes":10737418240,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M4","memory_total_bytes":17179869184}]}}}`
	s := newRegistryState("services",
		[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}},
		[]core.ModelAsset{
			{Name: "Unrunnable-27B-Q8.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(27) << 30), Path: "/models/big27.gguf"},
			{Name: "Qwen3-4B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2500) << 20), Path: "/models/qwen3-4b.gguf"},
			{Name: "SmolLM2-135M-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(105) << 20), Path: "/models/smol.gguf"},
		},
	)
	s.checks.Engines[eng] = core.EngineEligibility{State: core.EngineCheckEligible, Family: "llama-cpp"}
	s.device = core.DeviceResponse{Snapshot: json.RawMessage(snap16G)}

	sel := s.selectServicesDefaultRunnable()
	t1Must(t, sel.Found && sel.Model.Name != "Unrunnable-27B-Q8.gguf" && sel.Assessment.Live.RunnableNow,
		"expected runnable-now local model (not 27G), got found=%v model=%q status=%q", sel.Found, sel.Model.Name, sel.Assessment.Live.Status)

	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
	tt := ui.NewTesterWith(view, 1740, 950, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()
	tt.Frame()
	advanceSettle(tt, time.Second)

	requireTexts(t, tt,
		tr("services.empty.hero_title"),
		tr("services.empty.quickstart_title"),
		tr("services.memory_card.title"),
		"Qwen3-4B-Q4_K_M.gguf",
		"SmolLM2-135M-Q4_K_M.gguf",
		tr("common.memory_status.runnable_now"),
		tr("common.memory_status.exceeds_hardware_budget"),
	)
	requireNoTexts(t, tt, "内存充足")

	heroR := requireFind(t, tt, tr("services.empty.hero_title"))
	quickR := requireFind(t, tt, tr("services.empty.quickstart_title"))
	t1Must(t, quickR.X > heroR.X+heroR.W/2, "wide empty state should render side-by-side dual columns: hero=%+v quick=%+v", heroR, quickR)
	heroCard := requireRole(t, tt, ui.RoleGroup, tr("services.empty.hero_title")).Bounds
	emptyMemCard := requireRole(t, tt, ui.RoleGroup, tr("services.memory_card.title")).Bounds
	t1Must(t, math.Abs(float64(heroCard.Y-emptyMemCard.Y)) <= 0.5, "wide empty services top cards must align vertically: hero=%+v mem=%+v", heroCard, emptyMemCard)
	assertQuickStartRowsAligned(t, tt)

	click(t, tt, tr("overview.rec.action.run_now"))
	advanceSettle(tt, 300*time.Millisecond)
	t1Must(t, s.standalone.lastModel == sel.Model.Name && s.standalone.lastModel != "Unrunnable-27B-Q8.gguf",
		"hero launch targeted %q, want %q", s.standalone.lastModel, sel.Model.Name)
}

func TestC3ClientsWideMasterDetailAndLosslessRestoreHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	f := c3SeedClientsFixture(t, 1740, 950)
	f.s.servicesTab = servicesTabClients
	f.focus(t, "clients wide master-detail")

	t1Must(t, !f.s.shell.SecondPaneDocked(), "wide master-detail must not open docked overlay drawer")
	requireTexts(t, f.tt,
		tr("services.clients.section.installed"),
		tr("services.clients.detail.title"),
		trf("services.clients.model.follow_current", "model", "Qwen3 8B"),
		trf("services.tab.clients_count", "count", 2),
	)

	click(t, f.tt, trf("services.clients.action.details_for", "client", "Pi"))
	advanceSettle(f.tt, 300*time.Millisecond)
	t1Must(t, !f.s.shell.SecondPaneDocked() && sameClientID(f.s.clients.detailID, "pi"), "wide inspector should stay inline for Pi")
	requireTexts(t, f.tt, tr("services.clients.action.restore"), tr("services.clients.inspector.lossless_hint"), "inferyard launch pi")

	listR := requireFind(t, f.tt, tr("services.clients.section.installed"))
	inspR := requireFind(t, f.tt, tr("services.clients.detail.title"))
	t1Must(t, inspR.X > listR.X+listR.W, "inspector should sit to the right of client list: list=%+v insp=%+v", listR, inspR)
	listCard := requireRole(t, f.tt, ui.RoleGroup, tr("services.clients.section.installed")).Bounds
	inspCard := requireRole(t, f.tt, ui.RoleGroup, tr("services.clients.detail.title")).Bounds
	t1Must(t, math.Abs(float64(listCard.Y-inspCard.Y)) <= 0.5, "wide clients list and inspector cards must align vertically: list=%+v insp=%+v", listCard, inspCard)

	click(t, f.tt, tr("services.clients.action.restore"))
	f.drain(t, "lossless restore pi in wide inspector")
	t1Must(t, slices.Equal(f.restored, []string{"pi"}), "restored=%v", f.restored)
	requireTexts(t, f.tt, trf("services.tab.clients_count", "count", 1))
}

func TestC3ChatStartersAutoFocusAndWide3ColHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s, _ := t1ChatState(t, []core.ChatSession{
		t1ChatSess("sess-prev", "Previous Thread", 10*time.Minute, t1ChatMsg("u1", "user", "Hi"), t1ChatMsg("a1", "assistant", "Hello")),
	})
	s.managedServices = []core.EngineState{t1ChatLocalSvc("local-1", "Qwen3-8B-Q4_K_M", "qwen3-8b", "http://127.0.0.1:18080", 32768)}
	s.chatStartBlank("svc-local-1")

	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
	tt := ui.NewTesterWith(view, 1740, 950, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()
	tt.Frame()
	advanceSettle(tt, time.Second)

	for _, item := range chatStarterKeys {
		requireRole(t, tt, ui.RoleButton, tr(item[0]))
	}
	requireTexts(t, tt, tr("chat.starter.tag.everyday"), tr("chat.starter.tag.capability"))

	ph := tr("chat.composer.placeholder")
	t1Must(t, tt.Focused(ph), "expected chat composer input %q to be auto-focused on entry", ph)

	histR := requireRole(t, tt, ui.RoleHeading, tr("chat.history.title")).Bounds
	compR := requireFind(t, tt, ph)
	paramsR := requireRole(t, tt, ui.RoleHeading, tr("chat.params.title")).Bounds
	t1Must(t, histR.X < compR.X && compR.X+compR.W <= paramsR.X,
		"expected 3-col order (history < center < params): hist=%+v comp=%+v params=%+v", histR, compR, paramsR)
	t1Must(t, compR.W <= 820, "center composer width %.1f should stay comfortably bounded <= 820px", compR.W)
	requireTexts(t, tt, "Previous Thread", tr("chat.params.system_title"), tr("chat.params.preset.balanced"))

	click(t, tt, tr("chat.action.history"))
	advanceSettle(tt, 200*time.Millisecond)
	t1Must(t, s.chat.wideHistoryCollapsed, "clicking History should collapse left rail on wide 3-col")
	requireNoTexts(t, tt, "Previous Thread")
	click(t, tt, tr("chat.action.history"))
	advanceSettle(tt, 200*time.Millisecond)
	t1Must(t, !s.chat.wideHistoryCollapsed, "clicking History again should restore left rail")
	requireTexts(t, tt, "Previous Thread")

	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		bumpTestTester(tt)
		tt.Frame()
		img := tt.Image()
		t1Must(t, img != nil && img.Bounds().Dx() == 1740 && img.Bounds().Dy() == 950, "bad chat render dark=%v", dark)
		t1Must(t, strings.TrimSpace(strings.Join(tt.Texts(), " ")) != "", "empty chat text dark=%v", dark)
	}
}

func TestOverviewRunningServiceShowsAgentDockAndRefreshesHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	f := c3SeedClientsFixture(t, 1740, 950)
	f.s.clients.terminals.detectFn = func() []core.ClientTerminalApp {
		return []core.ClientTerminalApp{
			{ID: "terminal", DisplayName: "Terminal", IsDefault: true},
			{ID: "ghostty", DisplayName: "Ghostty"},
		}
	}
	f.s.clients.terminals.loadPrefFn = func() string { return "" }
	f.s.recentServices = []core.ServicePreset{{
		NodeID: core.LocalNodeID, Model: "Qwen3-8B-Q4.gguf", Engine: "llama.cpp · Metal",
		PresetName: "32K-Q8", ContextSize: 32768, LastStartedAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
	}}
	f.s.selected = "overview"
	f.s.bumpUIRev()
	settleFrames(f.tt)

	requireNoTexts(t, f.tt, tr("services.card.clients_dock.title"))
	f.s.refreshVisibleClientsStatus()
	t1Must(t, f.calls.Load() == 0, "idle overview should not probe clients, got calls=%d", f.calls.Load())

	svc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal", "llama-cpp", 32768, 8081)
	svc.Endpoint, svc.EstimatedMemoryGB = "http://127.0.0.1:8081", 6.2
	gw := core.GatewayStatus{
		Running: true, BaseURL: clientsTestGateway, CurrentModel: core.LocalGatewayCurrentModel,
		CurrentTarget: &f.routes[0], Routes: f.routes,
	}
	f.s.applyServiceStateSnapshot(serviceStateSnapshot{
		seq:     f.s.appliedSnapshotSeq + 1,
		managed: []core.EngineState{svc},
		engine:  svc,
		gateway: gw,
	})
	f.s.bumpUIRev()
	f.drain(t, "overview auto-probes clients after local service starts")
	t1Must(t, f.calls.Load() == 1, "expected 1 auto client probe after starting service on overview, got %d", f.calls.Load())

	requireTexts(t, f.tt,
		tr("services.section.managed"),
		tr("overview.live.manage_services"),
		tr("services.card.clients_dock.title"),
		tr("services.card.clients_dock.manage_all"),
		core.LocalGatewayCurrentModel,
		trf("services.clients.connected_count", "count", 2),
		"Magpie", "Codex", "Dima", "Pi",
	)
	magR := requireFind(t, f.tt, trf("services.clients.action.details_for", "client", "Magpie"))
	codexR := requireFind(t, f.tt, trf("services.clients.action.details_for", "client", "Codex"))
	dimaR := requireFind(t, f.tt, trf("services.clients.action.details_for", "client", "Dima"))
	t1Must(t, codexR.X > magR.X && (dimaR.X > codexR.X || dimaR.Y > magR.Y), "overview dock expected compact horizontal flow: mag=%+v codex=%+v dima=%+v", magR, codexR, dimaR)
	rdCapture(t, f.tt, "ov-01-wide-1740-light-agent-ready.png", 1740, 950)

	f.tt.SetDark(true)
	f.s.themeMode = core.ThemeDark
	f.s.bumpUIRev()
	settleFrames(f.tt)
	rdCapture(t, f.tt, "ov-02-wide-1740-dark-agent-ready.png", 1740, 950)

	f.tt.SetDark(false)
	f.s.themeMode = core.ThemeLight
	smallSvc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal", "llama-cpp", 8192, 8081)
	smallSvc.Endpoint, smallSvc.EstimatedMemoryGB = "http://127.0.0.1:8081", 6.2
	f.s.managedServices, f.s.engineState = []core.EngineState{smallSvc}, smallSvc
	f.s.bumpUIRev()
	settleFrames(f.tt)
	requireTexts(t, f.tt, tr("services.agent_ready.badge_not"), tr("services.agent_ready.action.adjust_service"))
	rdCapture(t, f.tt, "ov-03-wide-1740-light-agent-warn.png", 1740, 950)

	f.s.managedServices, f.s.engineState = []core.EngineState{svc}, svc
	f.s.bumpUIRev()
	settleFrames(f.tt)

	click(t, f.tt, trf("services.card.clients_dock.connect_for", "client", "Codex"))
	f.drain(t, "overview dock one-click connect codex")
	t1Must(t, len(f.applied) == 1 && f.applied[0] == (clientApplyCall{id: "codex", model: ""}), "overview dock applied=%+v", f.applied)
	requireTexts(t, f.tt, trf("services.clients.connected_count", "count", 3))

	click(t, f.tt, trf("services.card.clients_dock.disconnect_for", "client", "Codex"))
	f.drain(t, "overview dock one-click disconnect codex")
	t1Must(t, slices.Equal(f.restored, []string{"codex"}), "overview dock restored=%v", f.restored)
	requireTexts(t, f.tt, trf("services.clients.connected_count", "count", 2))

	rsvc := runningStandaloneSvc("svc-remote", "Remote-Qwen.gguf", "llama.cpp · CUDA", "llama-cpp", 32768, 48857)
	f.s.nodes.activeID = "node-remote"
	f.s.nodes.snapshots = []core.NodeSnapshot{{
		Record:   core.NodeRecord{NodeID: "node-remote", DisplayName: "Win-4090", Platform: "windows/amd64"},
		Online:   true,
		Services: []core.EngineState{rsvc},
	}}
	f.s.bumpUIRev()
	settleFrames(f.tt)
	requireTexts(t, f.tt, "Remote-Qwen.gguf")
	requireNoTexts(t, f.tt, tr("services.card.clients_dock.title"))

	f.s.nodes.activeID = core.LocalNodeID
	f.s.bumpUIRev()
	settleFrames(f.tt)
	click(t, f.tt, tr("services.card.clients_dock.manage_all"))
	f.drain(t, "overview dock manage-all opens services clients tab")
	t1Must(t, f.s.selected == "services" && f.s.servicesTab == servicesTabClients, "expected services/clients tab, got %q/%d", f.s.selected, f.s.servicesTab)

	for _, sz := range []struct {
		name string
		w, h float32
	}{
		{"ov-04-laptop-1440-light.png", 1440, 900},
		{"ov-05-compact-1140-light.png", 1140, 820},
		{"ov-06-narrow-dual-1380-light.png", 1380, 900},
	} {
		f2 := c3SeedClientsFixture(t, sz.w, sz.h)
		f2.s.clients.terminals.detectFn = func() []core.ClientTerminalApp {
			return []core.ClientTerminalApp{
				{ID: "terminal", DisplayName: "Terminal", IsDefault: true},
				{ID: "ghostty", DisplayName: "Ghostty"},
			}
		}
		f2.s.clients.terminals.loadPrefFn = func() string { return "" }
		f2.s.selected = "overview"
		f2.s.applyServiceStateSnapshot(serviceStateSnapshot{
			seq:     f2.s.appliedSnapshotSeq + 1,
			managed: []core.EngineState{svc},
			engine:  svc,
			gateway: gw,
		})
		f2.s.bumpUIRev()
		f2.drain(t, "overview capture "+sz.name)
		requireTexts(t, f2.tt,
			tr("services.card.clients_dock.title"),
			core.LocalGatewayCurrentModel,
			trf("services.clients.connected_count", "count", 2),
			tr("services.card.clients_dock.manage_all"),
			"Magpie", "Codex", "Dima", "Pi",
		)
		titleR := requireFind(t, f2.tt, tr("services.card.clients_dock.title"))
		manageR := requireFind(t, f2.tt, tr("services.card.clients_dock.manage_all"))
		t1Must(t, manageR.Y >= titleR.Y+titleR.H-2 || manageR.X >= titleR.X+titleR.W,
			"%s dock header overlap: title=%+v manage=%+v", sz.name, titleR, manageR)
		rdCapture(t, f2.tt, sz.name, int(sz.w), int(sz.h))
	}
}
