package pages

import (
	"errors"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

func TestMagpiePhases(t *testing.T) {
	with := func(change func(*core.MagpieStatus)) core.MagpieStatus {
		st := magpieImportedStatus()
		change(&st)
		return st
	}
	plugin := core.MagpieStatus{Installed: true, Running: true, ViaPlugin: true, PluginSignedIn: true, ShownModels: []string{"qwen3-8b"}, ProviderConfigured: true, ProviderEnabled: true}
	pluginOff, pluginSignedOut, pluginNoGateway, pluginStale, pluginRemoved := plugin, plugin, plugin, plugin, plugin
	pluginStale.ShownModels = []string{"smollm2"}
	pluginRemoved.ProviderEnabled = false
	pluginOff.ProviderEnabled, pluginOff.PluginOff = false, true
	pluginSignedOut.PluginSignedIn, pluginNoGateway.GatewayError = false, "port in use"
	routes := []core.GatewayRoute{{UpstreamModel: "qwen3-8b", Scope: "local"}}
	for _, tc := range []struct {
		name    string
		status  core.MagpieStatus
		running bool
		want    magpiePhase
	}{
		{"not installed", core.MagpieStatus{}, true, magpieMissing},
		{"gateway down", with(func(s *core.MagpieStatus) { s.GatewayError = "port in use" }), true, magpieGatewayDown},
		{"not added", with(func(s *core.MagpieStatus) { s.ProviderConfigured = false }), true, magpieConnect},
		{"disabled", with(func(s *core.MagpieStatus) { s.ProviderEnabled = false }), true, magpieDisabled},
		{"old address", with(func(s *core.MagpieStatus) { s.ProviderURLMatches = false }), true, magpieUpdate},
		{"current hidden", with(func(s *core.MagpieStatus) { s.ProviderCurrentExposed = false }), true, magpieUpdate},
		{"ready", magpieImportedStatus(), true, magpieReady},
		{"ready without model", magpieImportedStatus(), false, magpieNoModel},
		{"added but not running", with(func(s *core.MagpieStatus) { s.Running = false }), true, magpieNotRunning},
		{"plugin", plugin, true, magpiePluginReady},
		{"plugin ignores gateway", pluginNoGateway, true, magpiePluginReady},
		{"plugin without model", plugin, false, magpieNoModel},
		{"plugin list outdated", pluginStale, true, magpiePluginStale},
		{"plugin off", pluginOff, true, magpiePluginDisabled},
		{"plugin provider removed", pluginRemoved, true, magpieDisabled},
		{"plugin signed out", pluginSignedOut, true, magpiePluginSignIn},
	} {
		if got := magpiePhaseOf(tc.status, pick(tc.running, routes, nil)); got != tc.want {
			t.Errorf("%s: phase = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMagpieConnectUpdatesOnReturnHeadless(t *testing.T) {
	f := newClientsFixture(t)
	link := core.MagpieImportDeepLink(clientsTestGateway)
	f.magpie.ProviderConfigured = false
	click(t, f.tt, tr("services.tab.clients"))
	f.drain(t, "switch to clients tab")
	overlayClickSettle(t, f.tt, trf("services.clients.action.details_for", "client", "Magpie"))
	requireTexts(t, f.tt, tr("services.magpie.status.needs_connect"), tr("services.magpie.purpose"), tr("services.magpie.text.connect"))
	requireNoTexts(t, f.tt, clientsTestGateway)

	f.openErr = errors.New("no handler")
	click(t, f.tt, tr("services.magpie.action.connect"))
	settleFrames(f.tt)
	requireTexts(t, f.tt, trf("services.clients.dialog.open_failed_hint", "client", "Magpie"))
	f.openErr = nil
	click(t, f.tt, tr("services.magpie.action.connect"))
	settleFrames(f.tt)
	requireNoTexts(t, f.tt, trf("services.clients.dialog.open_failed_hint", "client", "Magpie"))
	t1Must(t, slices.Equal(f.opened, []string{link, link}), "opened=%v", f.opened)

	f.magpie = magpieImportedStatus()
	f.focus(t, "focus after adding in Magpie")
	requireTexts(t, f.tt, tr("services.magpie.status.ready"), trf("services.magpie.text.ready", "model", "Qwen3 8B"), tr("services.clients.action.done"))
	requireNoTexts(t, f.tt, tr("services.magpie.action.connect"))
	_, hasCloseBtn := f.tt.AccessByRole(ui.RoleButton, tr("common.close"))
	t1Must(t, !hasCloseBtn, "footer button should switch from Close to Done when connected")
	overlayClickSettle(t, f.tt, tr("services.clients.action.done"))
	t1Must(t, !f.s.clients.detailOpen, "done closes the detail drawer")

	calls := f.calls.Load()
	f.s.selected = "models"
	f.s.refreshVisibleClientsStatus()
	t1Must(t, f.calls.Load() == calls && !f.s.clients.detecting, "no check while client status is off screen")
}

func TestMagpieClientAdvancedGatewayCopyHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.magpie.ProviderURLMatches = false
	f.focus(t, "initial check")
	click(t, f.tt, tr("services.tab.clients"))
	f.drain(t, "open clients tab")
	overlayClickSettle(t, f.tt, trf("services.clients.action.details_for", "client", "Magpie"))
	requireTexts(t, f.tt, tr("services.magpie.text.update"), tr("services.magpie.action.update"))
	overlayClickSettle(t, f.tt, tr("services.clients.advanced"))
	click(t, f.tt, tr("services.clients.action.copy_gateway"))
	t1Must(t, f.tt.Clipboard() == clientsTestGateway, "gateway copy = %q", f.tt.Clipboard())
	requireNoTexts(t, f.tt, "magpie import")
}

func TestMagpiePluginNeverOffersImportHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.magpie = core.MagpieStatus{Installed: true, Running: true, ViaPlugin: true, PluginSignedIn: true, ShownModels: []string{"qwen3-8b"}, ProviderConfigured: true, ProviderEnabled: true, GatewayBaseURL: clientsTestGateway}
	f.focus(t, "plugin check")
	click(t, f.tt, trf("services.tab.clients_count", "count", 1))
	f.drain(t, "clients tab")
	overlayClickSettle(t, f.tt, trf("services.clients.action.details_for", "client", "Magpie"))
	requireTexts(t, f.tt, tr("services.magpie.status.ready"), trf("services.magpie.text.plugin_ready", "models", "qwen3-8b"))
	requireNoTexts(t, f.tt, tr("services.clients.advanced"), tr("services.magpie.action.update"), tr("services.magpie.action.connect"))

	f.magpie.PluginSignedIn = false
	f.focus(t, "plugin signed out")
	click(t, f.tt, tr("services.magpie.action.open_plugin"))
	t1Must(t, slices.Equal(f.opened, []string{core.MagpiePluginLink}), "opened=%v", f.opened)
}

func TestMagpiePluginModelSwitchHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.magpie = core.MagpieStatus{Installed: true, Running: true, ViaPlugin: true, PluginSignedIn: true, ShownModels: []string{"smollm2"}, LaunchCommand: []string{"open", "/Applications/Magpie.app"}, ProviderConfigured: true, ProviderEnabled: true}
	f.focus(t, "another model is running than Magpie lists")
	click(t, f.tt, tr("services.tab.clients"))
	f.drain(t, "clients tab")
	overlayClickSettle(t, f.tt, trf("services.clients.action.details_for", "client", "Magpie"))
	stopped := trf("services.magpie.stopped_models", "models", "smollm2")
	requireTexts(t, f.tt, tr("services.magpie.status.models_outdated"), trf("services.magpie.text.plugin_stale", "models", "qwen3-8b"), stopped)

	f.magpie.ShownModels = []string{"qwen3-8b"}
	f.focus(t, "list fetched in Magpie")
	requireTexts(t, f.tt, trf("services.magpie.text.plugin_ready", "models", "qwen3-8b"))
	requireNoTexts(t, f.tt, stopped)

	f.magpie.ShownModels, f.magpie.ProviderCurrentExposed = []string{"current", "smollm2"}, true
	f.focus(t, "a plugin offering current needs no refresh")
	requireTexts(t, f.tt, trf("services.magpie.text.ready", "model", "Qwen3 8B"), stopped)

	f.magpie.ShownModels, f.magpie.ProviderCurrentExposed, f.routes = []string{"qwen3-8b"}, false, nil
	f.focus(t, "model stopped")
	requireTexts(t, f.tt, tr("services.magpie.text.no_model"), trf("services.magpie.stopped_models", "models", "qwen3-8b"))
}

func TestMagpieNotRunningAndDisabledOpenAppHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.s.launchClientPlanFn = nil
	launched := make(chan []string, 1)
	f.s.launchClientFn = func(cmd []string) error { launched <- cmd; return nil }
	open := func(desc string) {
		t.Helper()
		click(t, f.tt, tr("services.magpie.action.open"))
		got := <-launched
		t1Must(t, slices.Equal(got, f.magpie.LaunchCommand), "%s: launched %v", desc, got)
		f.drain(t, desc+" done")
	}
	f.magpie.Running = false
	f.focus(t, "added, Magpie closed")
	requireNoTexts(t, f.tt, trf("services.tab.clients_count", "count", 1))
	click(t, f.tt, tr("services.tab.clients"))
	f.drain(t, "clients tab")
	overlayClickSettle(t, f.tt, trf("services.clients.action.details_for", "client", "Magpie"))
	requireTexts(t, f.tt, tr("services.magpie.text.not_running"))
	command := f.magpie.LaunchCommand
	f.magpie.LaunchCommand = nil
	f.focus(t, "app path unknown")
	requireNoTexts(t, f.tt, tr("services.magpie.action.open"))
	f.magpie.LaunchCommand = command
	f.focus(t, "app path known")
	open("open from not running")

	f.magpie.ProviderEnabled = false
	f.focus(t, "disabled in Magpie")
	requireTexts(t, f.tt, tr("services.magpie.text.disabled"))
	open("open from disabled")
}

func TestMagpieCurrentModelSwitchNoticeHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.focus(t, "connected")
	a, b := core.GatewayRoute{ModelID: "a", TargetKey: "local:a"}, core.GatewayRoute{ModelID: "b", TargetKey: "local:b"}
	moved := trf("services.clients.toast.current_moved", "model", "b")
	onA := core.GatewayStatus{CurrentTarget: &a, Routes: []core.GatewayRoute{a}}
	f.s.noteCurrentModelSwitch(onA, core.GatewayStatus{CurrentTarget: &b, Routes: []core.GatewayRoute{b}})
	f.s.noteCurrentModelSwitch(onA, core.GatewayStatus{CurrentTarget: &a, Routes: []core.GatewayRoute{a, b}})
	settleFrames(f.tt)
	requireNoTexts(t, f.tt, moved)
	onB := core.GatewayStatus{CurrentTarget: &b, Routes: []core.GatewayRoute{a, b}}
	f.s.gatewayStatus = onA
	f.s.applyNodeStateSnapshot(nodeStateSnapshot{valid: true, hasNodeState: true, gateway: onB})
	f.s.applyServiceStateSnapshot(serviceStateSnapshot{seq: f.s.appliedSnapshotSeq + 1, gateway: onB})
	settleFrames(f.tt)
	requireTexts(t, f.tt, moved)
}

func TestMagpieQuitHintHeadless(t *testing.T) {
	f := newClientsFixture(t)
	svc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal", "llama-cpp", 8192, 8081)
	f.s.managedServices, f.s.engineState = []core.EngineState{svc}, svc
	f.s.quitDialog.open = true
	settleFrames(f.tt)
	requireNoTexts(t, f.tt, tr("services.clients.quit_hint"))
	f.focus(t, "connected")
	requireTexts(t, f.tt, tr("services.clients.quit_hint"))
	f.magpie.ViaPlugin, f.magpie.ProviderCurrentExposed = true, false
	f.focus(t, "plugin calls services directly")
	requireNoTexts(t, f.tt, tr("services.clients.quit_hint"))
	f.magpie.ProviderCurrentExposed = true
	f.focus(t, "the plugin's current needs the gateway")
	requireTexts(t, f.tt, tr("services.clients.quit_hint"))
}

func TestMagpieDrawerChecksOnOtherPagesHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.focus(t, "initial check")
	calls := f.calls.Load()
	f.s.selected = "overview"
	f.s.openServiceUsageDrawer("http://127.0.0.1:8080", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal")
	f.drain(t, "drawer check")
	t1Must(t, f.calls.Load() == calls+1, "opening the drawer checks clients")
}

func TestMagpieMissingAndNoModelHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.magpie = core.MagpieStatus{GatewayBaseURL: clientsTestGateway}
	click(t, f.tt, tr("services.tab.clients"))
	f.drain(t, "missing")
	overlayClickSettle(t, f.tt, trf("services.clients.action.details_for", "client", "Magpie"))
	requireTexts(t, f.tt, tr("services.magpie.purpose"), tr("services.magpie.text.missing"))
	requireNoTexts(t, f.tt, tr("services.clients.advanced"))
	click(t, f.tt, tr("services.magpie.action.download"))
	t1Must(t, slices.Equal(f.opened, []string{core.MagpieWebsiteURL}), "opened=%v", f.opened)

	f.magpie, f.routes = magpieImportedStatus(), nil
	f.focus(t, "installed and added, nothing running")
	requireTexts(t, f.tt, tr("services.magpie.text.no_model"))
	f.magpie.GatewayError = "listen local gateway: ports 11435-11445 unavailable"
	f.gwRunning, f.gwError = false, f.magpie.GatewayError
	f.focus(t, "gateway down")
	requireTexts(t, f.tt, tr("services.magpie.text.gateway_unavailable"), f.magpie.GatewayError)
	requireNoTexts(t, f.tt, tr("services.clients.advanced"), tr("services.magpie.action.connect"))
}

func TestMagpieFirstClickWaitsForOneCheckHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.s.openServiceUsageDrawer("http://127.0.0.1:8080", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal")
	settleFrames(f.tt)
	click(t, f.tt, tr("services.clients.connect"))
	f.drain(t, "first click triggers single client check and switches to clients tab")
	t1Must(t, f.calls.Load() == 1 && f.s.selected == "services" && f.s.servicesTab == servicesTabClients, "calls=%d selected=%q tab=%d", f.calls.Load(), f.s.selected, f.s.servicesTab)
}

func TestMagpieDrawerEntryHeadless(t *testing.T) {
	f := newClientsFixture(t)
	f.focus(t, "initial check")
	f.s.openServiceUsageDrawer("http://127.0.0.1:8080", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal")
	settleFrames(f.tt)
	requireTexts(t, f.tt, tr("services.clients.drawer.title"), tr("services.clients.drawer.desc"))
	click(t, f.tt, trf("services.clients.connected_count", "count", 1))
	f.drain(t, "navigate from usage drawer to clients tab")
	t1Must(t, f.s.selected == "services" && f.s.servicesTab == servicesTabClients && !f.s.serviceUsage.open, "selected=%q tab=%d usageOpen=%v", f.s.selected, f.s.servicesTab, f.s.serviceUsage.open)
	f.s.openExternalServiceUsageDrawer("http://127.0.0.1:11434", "qwen3:8b", "Ollama")
	settleFrames(f.tt)
	requireNoTexts(t, f.tt, tr("services.clients.drawer.title"))
}
