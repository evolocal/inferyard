package pages

import (
	"cmp"
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const clientsTestGateway = "http://127.0.0.1:11435/v1"

type clientsFixture struct {
	s        *viewState
	tt       *ui.Tester
	updates  chan func()
	magpie   core.MagpieStatus
	extras   []core.ClientStatus
	routes   []core.GatewayRoute
	opened   []string
	openErr  error
	applyErr *core.ApiError
	applied  []string
	calls    atomic.Int32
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
		ClientID: "magpie", DisplayName: "Magpie", Installed: st.Installed, Running: st.Running,
		Configured: st.ProviderConfigured, Ready: cPhase == clientconnect.PhaseReady || cPhase == clientconnect.PhaseNoModel,
		UsesGateway: usesGW, Version: st.Version, Phase: cPhase, PrimaryAction: act, Extra: extra,
	}
}

func newClientsFixture(t *testing.T) *clientsFixture {
	t.Helper()
	const eng = "llama.cpp · Metal"
	f := &clientsFixture{
		magpie: magpieImportedStatus(),
		routes: []core.GatewayRoute{{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", DisplayName: "Qwen3 8B", Scope: "local", IsCurrent: true}},
	}
	f.s = newRegistryState("services", []core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}}, []core.ModelAsset{{Name: "Qwen3-8B-Q4.gguf", Format: "gguf", Available: true, Path: "/models/qwen3.gguf"}})
	f.s.ctx = t.Context()
	f.s.openExternalFn = func(u string) error { f.opened = append(f.opened, u); return f.openErr }
	f.s.detectClientsFn = func(context.Context) []core.ClientStatus {
		f.calls.Add(1)
		return append([]core.ClientStatus{magpieTestClientStatus(f.magpie, f.routes)}, f.extras...)
	}
	f.s.applyClientFn = func(_ context.Context, id string) (core.ClientApplyResult, *core.ApiError) {
		f.applied = append(f.applied, id)
		if f.applyErr != nil {
			return core.ClientApplyResult{}, f.applyErr
		}
		for i := range f.extras {
			if f.extras[i].ClientID == id {
				f.extras[i].Configured, f.extras[i].Ready, f.extras[i].UsesGateway, f.extras[i].Phase = true, true, true, clientconnect.PhaseReady
				f.extras[i].PrimaryAction = core.ClientConnectAction{Kind: clientconnect.ActionCopySnippet, LabelKey: "client.action.copy_command", Snippet: f.extras[i].CommandSnippet}
			}
		}
		return core.ClientApplyResult{ConfigPath: "/tmp/" + id + ".json", Message: "ok"}, nil
	}
	f.s.gatewayStatusFn = func() core.GatewayStatus {
		return core.GatewayStatus{Running: true, BaseURL: clientsTestGateway, CurrentModel: core.LocalGatewayCurrentModel, Routes: f.routes}
	}
	f.updates, f.tt = t1Updates(f.s), t1Render(t, f.s.view, 1240, 900)
	return f
}

func (f *clientsFixture) drain(t *testing.T, desc string) {
	t.Helper()
	drainNodeUpdates(t, f.updates, desc, func() bool { return !f.s.clients.detecting && !f.s.clients.applying })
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
	f.extras = []core.ClientStatus{
		{
			ClientID: "dima", DisplayName: "Dima", Installed: true, Version: "0.4.2",
			Phase: clientconnect.PhaseNeedsConnect, ConfigPath: "~/.inferyard/clients/dima-model-config.json",
			CommandSnippet: "INFERYARD_API_KEY=not-needed dima --model-config ~/.inferyard/clients/dima-model-config.json",
			ConfigSnippet:  `{"defaultModel":{"providerId":"inferyard","modelId":"current"}}`,
			PrimaryAction:  core.ClientConnectAction{Kind: clientconnect.ActionWriteConfig, LabelKey: "client.action.connect"},
		},
		{
			ClientID: "codex", DisplayName: "Codex", Installed: true, Version: "codex-cli 0.180.0",
			Phase: clientconnect.PhaseNeedsConnect, ConfigPath: "~/.codex/config.toml",
			CommandSnippet: `INFERYARD_API_KEY=not-needed codex -c 'model_provider="inferyard"'`,
			ConfigSnippet:  "[model_providers.inferyard]\nbase_url = \"http://127.0.0.1:11435/v1\"",
			PrimaryAction:  core.ClientConnectAction{Kind: clientconnect.ActionWriteConfig, LabelKey: "client.action.connect"},
		},
		{
			ClientID: "pi", DisplayName: "Pi", Installed: true, Version: "1.2.0",
			Phase: clientconnect.PhaseNeedsUpdate, ConfigPath: "~/.pi/agent/models.json",
			CommandSnippet: "pi --model inferyard/current",
			ConfigSnippet:  `{"providers":{"inferyard":{"baseUrl":"http://127.0.0.1:11435/v1"}}}`,
			PrimaryAction:  core.ClientConnectAction{Kind: clientconnect.ActionWriteConfig, LabelKey: "client.action.update"},
		},
		{
			ClientID: "dsh", DisplayName: "DSH", Installed: false, Phase: clientconnect.PhaseMissing,
			PrimaryAction: core.ClientConnectAction{Kind: clientconnect.ActionOpenURL, LabelKey: "client.action.download", URL: "https://github.com/deepseek-ai/deepseek-harness"},
		},
		{
			ClientID: "acme-cli", DisplayName: "Acme CLI", Installed: true, Version: "2.0.0",
			Phase: clientconnect.PhaseNeedsConnect, ConfigPath: "~/.acme/config.yaml",
			CommandSnippet: "acme --provider inferyard",
			ConfigSnippet:  "provider: inferyard\nbase_url: http://127.0.0.1:11435/v1",
			PrimaryAction:  core.ClientConnectAction{Kind: clientconnect.ActionWriteConfig, LabelKey: "custom.unknown.key", Label: "Apply Acme"},
		},
	}

	click(t, f.tt, tr("services.clients.connect"))
	f.drain(t, "multi-client dialog opens")
	requireTexts(t, f.tt, tr("services.clients.dialog.title"), "Magpie", "Dima", "Codex", "Pi", "DSH", "Acme CLI")

	// Switch to Codex: verify trimmed version, config path copy, run command copy, and 1-click ApplyClientConnect -> Ready.
	codexAction := trf("services.clients.action.configure", "client", "Codex")
	overlayClickSettle(t, f.tt, "Codex")
	requireTexts(t, f.tt, "0.180.0", "~/.codex/config.toml", `INFERYARD_API_KEY=not-needed codex -c 'model_provider="inferyard"'`, codexAction)
	requireNoTexts(t, f.tt, "codex-cli 0.180.0")
	overlayClickSettle(t, f.tt, tr("common.copy")+" "+tr("services.clients.config_path_label"))
	t1Must(t, f.tt.Clipboard() == "~/.codex/config.toml", "path clipboard=%q", f.tt.Clipboard())
	overlayClickSettle(t, f.tt, tr("common.copy")+" "+tr("services.clients.command_label"))
	t1Must(t, f.tt.Clipboard() == `INFERYARD_API_KEY=not-needed codex -c 'model_provider="inferyard"'`, "cmd clipboard=%q", f.tt.Clipboard())

	// Failure path on ApplyClientConnect shows warning notice and stays unconfigured; success transitions to Ready + Copy Run Command.
	f.applyErr = &core.ApiError{Code: "client_connect_failed", Message: "permission denied writing config.toml"}
	click(t, f.tt, codexAction)
	f.drain(t, "apply error")
	requireTexts(t, f.tt, "permission denied writing config.toml")
	f.applyErr = nil
	click(t, f.tt, codexAction)
	f.drain(t, "apply success + recheck")
	t1Must(t, slices.Equal(f.applied, []string{"codex", "codex"}), "applied=%v", f.applied)
	requireTexts(t, f.tt, tr("services.clients.status.ready"), tr("services.clients.action.copy_command"), trf("services.clients.connected_count", "count", 1))
	requireNoTexts(t, f.tt, "permission denied writing config.toml")
	click(t, f.tt, tr("services.clients.action.copy_command"))
	t1Must(t, f.tt.Clipboard() == `INFERYARD_API_KEY=not-needed codex -c 'model_provider="inferyard"'`, "primary copy=%q", f.tt.Clipboard())

	// Pi (NeedsUpdate) renders personalized update label; dynamic external client applies and localizes missing download fallback in zh-Hans.
	overlayClickSettle(t, f.tt, "Pi")
	requireTexts(t, f.tt, trf("services.clients.action.update", "client", "Pi"))
	overlayClickSettle(t, f.tt, "Acme CLI")
	wantAcmeAction := trf("services.clients.action.configure", "client", "Acme CLI")
	requireTexts(t, f.tt, "~/.acme/config.yaml", "acme --provider inferyard", wantAcmeAction)
	overlayClickSettle(t, f.tt, tr("services.clients.advanced"))
	requireTexts(t, f.tt, tr("services.clients.config_snippet_label"), tr("services.clients.gateway_label"))
	click(t, f.tt, wantAcmeAction)
	f.drain(t, "external client apply")
	requireTexts(t, f.tt, trf("services.clients.connected_count", "count", 2))
	f.extras[4] = core.ClientStatus{
		ClientID: "acme-cli", DisplayName: "Acme CLI", Phase: clientconnect.PhaseMissing,
		PrimaryAction: core.ClientConnectAction{Kind: clientconnect.ActionOpenURL, Label: "Download Acme CLI", URL: "https://acme.example/download"},
	}
	f.focus(t, "missing external client download label")
	wantDownload := trf("services.clients.action.download", "client", "Acme CLI")
	requireTexts(t, f.tt, wantDownload)
	requireNoTexts(t, f.tt, "Download Acme CLI")
	click(t, f.tt, wantDownload)
	t1Must(t, slices.Equal(f.opened, []string{"https://acme.example/download"}), "opened=%v", f.opened)
}

func TestClientsQuitHintAndCurrentSwitchHeadless(t *testing.T) {
	f := newClientsFixture(t)
	// Neither Magpie nor any CLI uses gateway initially.
	f.magpie.ProviderConfigured = false
	f.extras = []core.ClientStatus{{ClientID: "pi", DisplayName: "Pi", Installed: true, Phase: clientconnect.PhaseNeedsConnect, UsesGateway: false}}
	svc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal", "llama-cpp", 8192, 8081)
	f.s.managedServices, f.s.engineState = []core.EngineState{svc}, svc
	f.s.quitDialog.open = true
	f.focus(t, "no client uses gateway")
	requireNoTexts(t, f.tt, tr("services.clients.quit_hint"))

	// Non-Magpie client (Pi) uses gateway -> quit hint & current-moved toast both fire.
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
