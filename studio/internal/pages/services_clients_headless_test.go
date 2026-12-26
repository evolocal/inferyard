package pages

import (
	"cmp"
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
)

const clientsTestGateway = "http://127.0.0.1:11435/v1"

type clientLaunchCall struct {
	id   string
	opts clientconnect.LaunchOptions
}

type clientApplyCall struct {
	id    string
	model string
}

type clientsFixture struct {
	s          *viewState
	tt         *ui.Tester
	updates    chan func()
	magpie     core.MagpieStatus
	extras     []core.ClientStatus
	routes     []core.GatewayRoute
	gwRunning  bool
	gwError    string
	opened     []string
	openErr    error
	applyErr   *core.ApiError
	restoreErr *core.ApiError
	launchErr  *core.ApiError
	applied    []clientApplyCall
	restored   []string
	launched   []clientLaunchCall
	calls      atomic.Int32
}

func magpieImportedStatus() core.MagpieStatus {
	return core.MagpieStatus{
		Installed: true, Running: true, LaunchCommand: []string{"open", "/Applications/Magpie.app"},
		GatewayBaseURL: clientsTestGateway, GatewayRunning: true,
		ProviderConfigured: true, ProviderEnabled: true, ProviderURLMatches: true, ProviderCurrentExposed: true,
	}
}

func magpieTestClientStatus(st core.MagpieStatus, routes []core.GatewayRoute) core.ClientStatus {
	phase := magpiePhaseOf(st, routes)
	usesGW := st.ProviderConfigured && st.ProviderEnabled && (!st.ViaPlugin || st.ProviderCurrentExposed)
	link := cmp.Or(trim(st.ImportDeepLink), core.MagpieImportDeepLink(st.GatewayBaseURL))
	launch := func() core.ClientConnectAction {
		if len(st.LaunchCommand) == 0 {
			return core.ClientConnectAction{}
		}
		return core.ClientConnectAction{Kind: clientconnect.ActionLaunch, LabelKey: "services.magpie.action.open", Label: "Open Magpie", LaunchCommand: slices.Clone(st.LaunchCommand)}
	}
	var cPhase clientconnect.ConnectPhase
	var act core.ClientConnectAction
	switch phase {
	case magpieMissing:
		cPhase, act = clientconnect.PhaseMissing, core.ClientConnectAction{Kind: clientconnect.ActionOpenURL, LabelKey: "services.magpie.action.download", URL: core.MagpieWebsiteURL}
	case magpiePluginDisabled:
		cPhase, act = clientconnect.PhaseDisabled, core.ClientConnectAction{Kind: clientconnect.ActionOpenURL, LabelKey: "services.magpie.action.open_plugin", URL: core.MagpiePluginLink}
	case magpiePluginSignIn:
		cPhase, act = clientconnect.PhaseNeedsSignIn, core.ClientConnectAction{Kind: clientconnect.ActionOpenURL, LabelKey: "services.magpie.action.open_plugin", URL: core.MagpiePluginLink}
	case magpieGatewayDown:
		cPhase = clientconnect.PhaseGatewayDown
	case magpieConnect:
		cPhase, act = clientconnect.PhaseNeedsConnect, core.ClientConnectAction{Kind: clientconnect.ActionOpenURL, LabelKey: "services.magpie.action.connect", URL: link}
	case magpieDisabled:
		cPhase, act = clientconnect.PhaseDisabled, launch()
	case magpieUpdate:
		cPhase, act = clientconnect.PhaseNeedsUpdate, core.ClientConnectAction{Kind: clientconnect.ActionOpenURL, LabelKey: "services.magpie.action.update", URL: link}
	case magpieNotRunning:
		cPhase, act = clientconnect.PhaseNotRunning, launch()
	case magpieNoModel:
		cPhase, act = clientconnect.PhaseNoModel, core.ClientConnectAction{Kind: clientconnect.ActionStartModel, LabelKey: "common.action.start_model"}
	case magpiePluginStale:
		cPhase, act = clientconnect.PhaseModelsOutdated, launch()
	default:
		cPhase, act = clientconnect.PhaseReady, launch()
	}
	extra := map[string]any{
		"magpie_phase": string(phase), "port": st.Port, "via_plugin": st.ViaPlugin, "plugin_off": st.PluginOff,
		"plugin_signed_in": st.PluginSignedIn, "provider_enabled": st.ProviderEnabled,
		"provider_url_matches": st.ProviderURLMatches, "provider_current_exposed": st.ProviderCurrentExposed,
		"gateway_running": st.GatewayRunning, "gateway_base_url": st.GatewayBaseURL,
		"gateway_error": st.GatewayError, "import_deep_link": st.ImportDeepLink,
		"launch_command": slices.Clone(st.LaunchCommand), "shown_models": slices.Clone(st.ShownModels),
	}
	return core.ClientStatus{
		ClientID: "magpie", DisplayName: "Magpie", Kind: clientconnect.ClientKindDesktop,
		Installed: st.Installed, Running: st.Running, Configured: st.ProviderConfigured,
		Ready:       cPhase == clientconnect.PhaseReady || cPhase == clientconnect.PhaseNoModel,
		UsesGateway: usesGW, CanLaunch: len(st.LaunchCommand) > 0,
		Version: st.Version, Phase: cPhase, PrimaryAction: act, Extra: extra,
	}
}

func newClientsFixture(t *testing.T) *clientsFixture {
	t.Helper()
	return newClientsFixtureMode(t, false)
}

func newClientsFixtureMode(t *testing.T, dockedShell bool) *clientsFixture {
	t.Helper()
	const eng = "llama.cpp · Metal"
	f := &clientsFixture{
		magpie:    magpieImportedStatus(),
		gwRunning: true,
		routes: []core.GatewayRoute{
			{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", DisplayName: "Qwen3 8B", Scope: "local", IsCurrent: true},
		},
	}
	f.s = newRegistryState("services", []core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}}, []core.ModelAsset{{Name: "Qwen3-8B-Q4.gguf", Format: "gguf", Available: true, Path: "/models/qwen3.gguf"}})
	f.s.ctx = t.Context()
	f.s.openExternalFn = func(u string) error { f.opened = append(f.opened, u); return f.openErr }
	f.s.detectClientsFn = func(context.Context) []core.ClientStatus {
		f.calls.Add(1)
		return append([]core.ClientStatus{magpieTestClientStatus(f.magpie, f.routes)}, f.extras...)
	}
	markConfigured := func(id string) {
		for i := range f.extras {
			if f.extras[i].ClientID == id {
				f.extras[i].Configured = true
				f.extras[i].Ready = true
				f.extras[i].UsesGateway = true
				f.extras[i].CanRestore = f.extras[i].CanConfigure
				f.extras[i].Phase = clientconnect.PhaseReady
				if f.extras[i].CanLaunch {
					f.extras[i].PrimaryAction = core.ClientConnectAction{Kind: clientconnect.ActionLaunch, LabelKey: "client.action.launch"}
				} else {
					f.extras[i].PrimaryAction = core.ClientConnectAction{Kind: clientconnect.ActionCopySnippet, LabelKey: "client.action.copy_command", Snippet: f.extras[i].CommandSnippet}
				}
			}
		}
	}
	f.s.applyClientWithModelFn = func(_ context.Context, id, model string) (core.ClientApplyResult, *core.ApiError) {
		f.applied = append(f.applied, clientApplyCall{id: id, model: model})
		if f.applyErr != nil {
			return core.ClientApplyResult{}, f.applyErr
		}
		markConfigured(id)
		return core.ClientApplyResult{ConfigPath: "/tmp/" + id + ".json", Message: "ok"}, nil
	}
	f.s.restoreClientFn = func(_ context.Context, id string) (core.ClientRestoreResult, *core.ApiError) {
		f.restored = append(f.restored, id)
		if f.restoreErr != nil {
			return core.ClientRestoreResult{}, f.restoreErr
		}
		for i := range f.extras {
			if f.extras[i].ClientID == id {
				f.extras[i].Configured = false
				f.extras[i].Ready = false
				f.extras[i].UsesGateway = false
				f.extras[i].CanRestore = false
				f.extras[i].Phase = clientconnect.PhaseNeedsConnect
				f.extras[i].PrimaryAction = core.ClientConnectAction{Kind: clientconnect.ActionWriteConfig, LabelKey: "client.action.connect"}
			}
		}
		return core.ClientRestoreResult{ConfigPath: "/tmp/" + id + ".json", Removed: true, Message: "restored"}, nil
	}
	f.s.launchClientPlanFn = func(_ context.Context, id string, opts clientconnect.LaunchOptions) (core.ClientLaunchPlan, *core.ApiError) {
		f.launched = append(f.launched, clientLaunchCall{id: id, opts: opts})
		if f.launchErr != nil {
			return core.ClientLaunchPlan{}, f.launchErr
		}
		markConfigured(id)
		return core.ClientLaunchPlan{
			ClientID: id, Binary: "/usr/local/bin/" + id, Interactive: id != "magpie",
			Model: cmp.Or(opts.Model, core.LocalGatewayCurrentModel), GatewayURL: clientsTestGateway,
		}, nil
	}
	f.s.gatewayStatusFn = func() core.GatewayStatus {
		return core.GatewayStatus{Running: f.gwRunning, Error: f.gwError, BaseURL: clientsTestGateway, CurrentModel: core.LocalGatewayCurrentModel, Routes: f.routes}
	}
	f.updates = t1Updates(f.s)
	if dockedShell {
		var view func()
		f.s.shell, view = sidebar.NewHeadless(f.s.shellOptions("InferYard Studio"))
		f.tt = ui.NewTesterWith(view, 1200, 900, ui.TesterOptions{})
		t.Cleanup(f.tt.Close)
		f.tt.Frame()
		advanceSettle(f.tt, time.Second)
	} else {
		f.tt = t1Render(t, f.s.view, 1240, 900)
	}
	return f
}

func (f *clientsFixture) drain(t *testing.T, desc string) {
	t.Helper()
	drainNodeUpdates(t, f.updates, desc, func() bool {
		return !f.s.clients.detecting && !f.s.clients.anyBusy()
	})
	settleFrames(f.tt)
}

func (f *clientsFixture) focus(t *testing.T, desc string) {
	t.Helper()
	f.s.refreshVisibleClientsStatus()
	f.drain(t, desc)
}

func TestClientsMultiClientSwitchAndApplyHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	f := newClientsFixture(t)
	f.magpie.ProviderConfigured = false
	f.routes = []core.GatewayRoute{
		{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", DisplayName: "Qwen3 8B", Scope: "local", IsCurrent: true},
		{ModelID: "gemma-27b", UpstreamModel: "gemma-27b", DisplayName: "Gemma 27B", Scope: "local"},
	}
	f.extras = []core.ClientStatus{
		{
			ClientID: "codex", DisplayName: "Codex", Kind: clientconnect.ClientKindCLI, Installed: true, Version: "codex-cli 0.180.0",
			CanConfigure: true, CanLaunch: true, CanRestore: false,
			Phase: clientconnect.PhaseNeedsConnect, ConfigPath: "~/.codex/config.toml",
			CommandSnippet: `INFERYARD_API_KEY=not-needed codex -c 'model_provider="inferyard"'`,
			LaunchSnippet:  "inferyard launch codex",
			ConfigSnippet:  "[model_providers.inferyard]\nbase_url = \"http://127.0.0.1:11435/v1\"",
			PrimaryAction:  core.ClientConnectAction{Kind: clientconnect.ActionWriteConfig, LabelKey: "client.action.connect"},
		},
		{
			ClientID: "pi", DisplayName: "Pi", Kind: clientconnect.ClientKindCLI, Installed: true, Version: "1.2.0",
			CanConfigure: true, CanLaunch: true, CanRestore: true, Configured: true,
			Phase: clientconnect.PhaseNeedsUpdate, ConfigPath: "~/.pi/agent/models.json",
			CommandSnippet: "pi --model inferyard/current",
			LaunchSnippet:  "inferyard launch pi",
			ConfigSnippet:  `{"providers":{"inferyard":{"baseUrl":"http://127.0.0.1:11435/v1"}}}`,
			PrimaryAction:  core.ClientConnectAction{Kind: clientconnect.ActionWriteConfig, LabelKey: "client.action.update"},
		},
		{
			ClientID: "dsh", DisplayName: "DSH", Kind: clientconnect.ClientKindCLI, Installed: false, Phase: clientconnect.PhaseMissing,
			PrimaryAction: core.ClientConnectAction{Kind: clientconnect.ActionOpenURL, LabelKey: "client.action.download", URL: "https://github.com/deepseek-ai/deepseek-harness"},
		},
		{
			ClientID: "acme-cli", DisplayName: "Acme CLI", Kind: clientconnect.ClientKindCLI, Installed: true, Version: "2.0.0",
			CanConfigure: true, CanLaunch: false, CanRestore: false,
			Phase: clientconnect.PhaseNeedsConnect, ConfigPath: "~/.acme/config.yaml",
			Summary:        "Custom external coding CLI.",
			CommandSnippet: "acme --provider inferyard",
			ConfigSnippet:  "provider: inferyard\nbase_url: http://127.0.0.1:11435/v1",
			PrimaryAction:  core.ClientConnectAction{Kind: clientconnect.ActionWriteConfig, LabelKey: "client.action.connect"},
		},
	}

	t1Must(t, f.s.selected == "services" && f.s.servicesTab == servicesTabServices, "selected=%q tab=%d", f.s.selected, f.s.servicesTab)
	requireTexts(t, f.tt, tr("services.tab.services"), tr("services.tab.clients"))
	requireNoTexts(t, f.tt, tr("services.clients.connect"))

	click(t, f.tt, tr("services.tab.clients"))
	f.drain(t, "switch to clients tab")
	t1Must(t, f.s.selected == "services" && f.s.servicesTab == servicesTabClients, "selected=%q tab=%d, want services/clients", f.s.selected, f.s.servicesTab)
	requireTexts(t, f.tt, tr("nav.services"), tr("services.clients.section.installed"), tr("services.clients.section.available"),
		"Magpie", "Codex", "Pi", "DSH", "Acme CLI", "0.180.0", "127.0.0.1:11435", "Custom external coding CLI.")
	requireNoTexts(t, f.tt, "codex-cli 0.180.0", "~/.codex/config.toml", `INFERYARD_API_KEY=not-needed codex -c 'model_provider="inferyard"'`)
	_, hasRecheck := f.tt.AccessByRole(ui.RoleButton, tr("services.clients.action.recheck"))
	t1Must(t, hasRecheck, "header recheck button should appear on Clients tab")

	rlSelectOption(t, f.tt, tr("services.clients.model.label"), "Gemma 27B")
	t1Must(t, f.s.clients.selectedModel == "gemma-27b", "selectedModel=%q", f.s.clients.selectedModel)

	click(t, f.tt, trf("services.clients.action.launch", "client", "Codex"))
	f.drain(t, "1-click launch codex from needs_connect")
	t1Must(t, len(f.launched) == 1 && f.launched[0].id == "codex" && f.launched[0].opts.Model == "gemma-27b", "launched=%+v", f.launched)
	requireTexts(t, f.tt, tr("services.clients.status.ready"), trf("services.clients.toast.launched", "client", "Codex"))

	clientsCountTab := trf("services.tab.clients_count", "count", 1)
	t1Must(t, f.s.clientsTabLabel() == clientsCountTab, "clientsTabLabel=%q, want %q", f.s.clientsTabLabel(), clientsCountTab)
	requireTexts(t, f.tt, clientsCountTab)

	click(t, f.tt, trf("services.clients.action.launch", "client", "Codex"))
	f.drain(t, "1-click launch codex from ready")
	t1Must(t, len(f.launched) == 2 && f.launched[1].id == "codex" && f.launched[1].opts.Model == "gemma-27b", "launched=%+v", f.launched)

	overlayClickSettle(t, f.tt, trf("services.clients.action.details_for", "client", "Codex"))
	t1Must(t, f.s.clients.detailOpen && f.s.clients.detailID == "codex", "detail=%v/%q", f.s.clients.detailOpen, f.s.clients.detailID)
	requireTexts(t, f.tt, tr("services.clients.launch_shortcut_label"), "inferyard launch codex --model gemma-27b", tr("services.clients.action.update_config_only"), tr("services.clients.action.restore"))
	requireNoTexts(t, f.tt, "~/.codex/config.toml", `INFERYARD_API_KEY=not-needed codex -c 'model_provider="inferyard"'`)

	overlayClickSettle(t, f.tt, tr("common.copy")+" "+tr("services.clients.launch_shortcut_label"))
	t1Must(t, f.tt.Clipboard() == "inferyard launch codex --model gemma-27b", "shortcut clipboard=%q", f.tt.Clipboard())

	overlayClickSettle(t, f.tt, tr("services.clients.advanced"))
	requireTexts(t, f.tt, tr("services.clients.gateway_label"), "~/.codex/config.toml", `INFERYARD_API_KEY=not-needed codex -c 'model_provider="inferyard"'`, tr("services.clients.config_snippet_label"))
	overlayClickSettle(t, f.tt, tr("common.copy")+" "+tr("services.clients.config_path_label"))
	t1Must(t, f.tt.Clipboard() == "~/.codex/config.toml", "path clipboard=%q", f.tt.Clipboard())

	f.applyErr = &core.ApiError{Code: "client_connect_failed", Message: "permission denied writing config.toml"}
	click(t, f.tt, tr("services.clients.action.update_config_only"))
	f.drain(t, "configure-only error")
	requireTexts(t, f.tt, "permission denied writing config.toml")
	f.applyErr = nil
	click(t, f.tt, tr("services.clients.action.update_config_only"))
	f.drain(t, "configure-only success")
	t1Must(t, len(f.applied) == 2 && f.applied[1] == (clientApplyCall{id: "codex", model: "gemma-27b"}), "applied=%+v", f.applied)
	requireNoTexts(t, f.tt, "permission denied writing config.toml")

	click(t, f.tt, tr("services.clients.action.restore"))
	f.drain(t, "restore codex")
	t1Must(t, slices.Equal(f.restored, []string{"codex"}), "restored=%v", f.restored)
	requireTexts(t, f.tt, tr("services.clients.status.needs_connect"), trf("services.clients.toast.restored", "client", "Codex"))
	t1Must(t, f.s.clientsTabLabel() == tr("services.tab.clients"), "clientsTabLabel after restore = %q, want %q", f.s.clientsTabLabel(), tr("services.tab.clients"))
	requireNoTexts(t, f.tt, clientsCountTab)

	followCurrent := trf("services.clients.model.follow_current", "model", "Qwen3 8B")
	rlSelectOption(t, f.tt, tr("services.clients.detail.model_label"), followCurrent)
	t1Must(t, f.s.clients.selectedModel == "", "selectedModel=%q, want empty", f.s.clients.selectedModel)
	requireTexts(t, f.tt, "inferyard launch codex")
	requireNoTexts(t, f.tt, "inferyard launch codex --model gemma-27b")

	overlayClickSettle(t, f.tt, tr("common.close"))
	t1Must(t, !f.s.clients.detailOpen, "close closes detail drawer")
	click(t, f.tt, trf("services.clients.action.download", "client", "DSH"))
	t1Must(t, slices.Equal(f.opened, []string{"https://github.com/deepseek-ai/deepseek-harness"}), "opened=%v", f.opened)

	click(t, f.tt, tr("services.tab.services"))
	settleFrames(f.tt)
	t1Must(t, f.s.servicesTab == servicesTabServices, "tab=%d, want servicesTabServices", f.s.servicesTab)
	_, hasRecheck = f.tt.AccessByRole(ui.RoleButton, tr("services.clients.action.recheck"))
	t1Must(t, !hasRecheck, "header recheck button should hide on Model Services tab")

	f.s.selectPage("overview")
	settleFrames(f.tt)
	f.s.navigateTo("apps", "")
	f.drain(t, "redirect apps to services clients tab")
	t1Must(t, f.s.selected == "services" && f.s.servicesTab == servicesTabClients, "after apps redirect: selected=%q tab=%d", f.s.selected, f.s.servicesTab)
	f.s.selectPage("services")
	settleFrames(f.tt)
	t1Must(t, f.s.selected == "services" && f.s.servicesTab == servicesTabServices, "after services reset: selected=%q tab=%d", f.s.selected, f.s.servicesTab)
}

func TestClientsTabSwitchClosesDockedDetailDrawerHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	f := newClientsFixtureMode(t, true)
	f.magpie.ProviderConfigured = false
	f.extras = []core.ClientStatus{
		{
			ClientID: "codex", DisplayName: "Codex", Kind: clientconnect.ClientKindCLI, Installed: true, Version: "codex-cli 0.180.0",
			CanConfigure: true, CanLaunch: true, Phase: clientconnect.PhaseNeedsConnect,
		},
	}

	click(t, f.tt, tr("services.tab.clients"))
	f.drain(t, "switch to Apps tab in docked shell")
	requireTexts(t, f.tt, "Apps", "Model Services")

	click(t, f.tt, trf("services.clients.action.launch", "client", "Codex"))
	f.drain(t, "launch codex in English locale")
	requireTexts(t, f.tt, "Apps (1)")

	click(t, f.tt, trf("services.clients.action.details_for", "client", "Codex"))
	advanceSettle(f.tt, time.Second)
	t1Must(t, f.s.clients.detailOpen && f.s.shell.SecondPaneDocked(), "detailOpen=%v docked=%v", f.s.clients.detailOpen, f.s.shell.SecondPaneDocked())

	click(t, f.tt, tr("services.tab.services"))
	advanceSettle(f.tt, time.Second)
	t1Must(t, f.s.servicesTab == servicesTabServices && !f.s.clients.detailOpen && !f.s.shell.SecondPaneOpen(),
		"tab=%d detailOpen=%v paneOpen=%v", f.s.servicesTab, f.s.clients.detailOpen, f.s.shell.SecondPaneOpen())
}

func TestClientsNoModelAllowsConfigureOnlyHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.routes = nil
	f.magpie.ProviderConfigured = false
	f.extras = []core.ClientStatus{
		{
			ClientID: "codex", DisplayName: "Codex", Kind: clientconnect.ClientKindCLI, Installed: true,
			CanConfigure: true, CanLaunch: true, Phase: clientconnect.PhaseNeedsConnect,
			ConfigPath: "~/.codex/config.toml",
		},
	}

	click(t, f.tt, tr("services.tab.clients"))
	f.drain(t, "clients tab with zero running routes")
	requireTexts(t, f.tt, tr("services.clients.model.none_running"))

	click(t, f.tt, trf("services.clients.action.configure", "client", "Codex"))
	f.drain(t, "configure codex without running model")
	t1Must(t, len(f.applied) == 1 && f.applied[0].id == "codex" && f.applied[0].model == "", "applied=%+v", f.applied)
}

func TestClientsQuitHintAndCurrentSwitchHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.magpie.ProviderConfigured = false
	f.extras = []core.ClientStatus{{ClientID: "pi", DisplayName: "Pi", Installed: true, Phase: clientconnect.PhaseNeedsConnect, UsesGateway: false}}
	svc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal", "llama-cpp", 8192, 8081)
	f.s.managedServices, f.s.engineState = []core.EngineState{svc}, svc
	f.s.quitDialog.open = true
	f.focus(t, "no client uses gateway")
	requireNoTexts(t, f.tt, tr("services.clients.quit_hint"))

	f.extras[0].Configured, f.extras[0].Ready, f.extras[0].UsesGateway, f.extras[0].Phase = true, true, true, clientconnect.PhaseReady
	f.focus(t, "pi uses gateway")
	requireTexts(t, f.tt, tr("services.clients.quit_hint"))

	a, b := core.GatewayRoute{ModelID: "a", TargetKey: "local:a"}, core.GatewayRoute{ModelID: "b", TargetKey: "local:b"}
	moved := trf("services.clients.toast.current_moved", "model", "b")
	onA := core.GatewayStatus{CurrentTarget: &a, Routes: []core.GatewayRoute{a}}
	onB := core.GatewayStatus{CurrentTarget: &b, Routes: []core.GatewayRoute{a, b}}
	f.s.gatewayStatus = onA
	f.s.applyNodeStateSnapshot(nodeStateSnapshot{valid: true, hasNodeState: true, gateway: onB})
	f.s.applyServiceStateSnapshot(serviceStateSnapshot{seq: f.s.appliedSnapshotSeq + 1, gateway: onB})
	settleFrames(f.tt)
	requireTexts(t, f.tt, moved)
}

func TestClientsDirectLaunchDimaHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.magpie.ProviderConfigured = false
	dimaCmd := "DIM_BASE_URL=http://127.0.0.1:11435/v1 DIM_API_FORMAT=openai-chat DIM_MODEL=current DIM_MAX_CONTEXT_TOKENS=65536 DIM_MAX_OUTPUT_TOKENS=16384 dima"
	f.extras = []core.ClientStatus{
		{
			ClientID: "dima", DisplayName: "Dima", Kind: clientconnect.ClientKindCLI,
			Installed: true, Configured: true, Ready: true, UsesGateway: true,
			CanConfigure: false, CanLaunch: true, CanRestore: false,
			Version: "0.1.0-alpha.40", Phase: clientconnect.PhaseReady,
			CommandSnippet: dimaCmd,
			LaunchSnippet:  "inferyard launch dima",
			PrimaryAction:  core.ClientConnectAction{Kind: clientconnect.ActionLaunch, LabelKey: "client.action.launch"},
		},
	}

	click(t, f.tt, tr("services.tab.clients"))
	f.drain(t, "clients tab with direct-launch dima")
	requireTexts(t, f.tt, "Dima", tr("services.clients.status.ready"))

	overlayClickSettle(t, f.tt, trf("services.clients.action.details_for", "client", "Dima"))
	requireTexts(t, f.tt, "inferyard launch dima", trf("services.clients.action.launch", "client", "Dima"))
	requireNoTexts(t, f.tt, tr("services.clients.action.configure_only"), tr("services.clients.action.update_config_only"), tr("services.clients.action.restore"))

	overlayClickSettle(t, f.tt, tr("services.clients.advanced"))
	requireTexts(t, f.tt, dimaCmd)
	requireNoTexts(t, f.tt, tr("services.clients.config_path_label"), tr("services.clients.config_snippet_label"))

	click(t, f.tt, trf("services.clients.action.launch", "client", "Dima"))
	f.drain(t, "launch direct dima")
	t1Must(t, len(f.launched) == 1 && f.launched[0].id == "dima" && len(f.applied) == 0,
		"launched=%+v applied=%+v", f.launched, f.applied)
}
