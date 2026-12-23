package pages

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

const magpieTestGateway = "http://127.0.0.1:11435/v1"

type magpieFixture struct {
	s       *viewState
	tt      *ui.Tester
	updates chan func()
	status  core.MagpieStatus
	routes  []core.GatewayRoute
	opened  []string
	openErr error
	calls   atomic.Int32
}

func newMagpieFixture(t *testing.T) *magpieFixture {
	t.Helper()
	const eng = "llama.cpp · Metal"
	f := &magpieFixture{status: magpieImported(), routes: []core.GatewayRoute{{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", DisplayName: "Qwen3 8B", Scope: "local", IsCurrent: true}}}
	f.s = newRegistryState("services", []core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}}, []core.ModelAsset{{Name: "Qwen3-8B-Q4.gguf", Format: "gguf", Available: true, Path: "/models/qwen3.gguf"}})
	f.s.ctx = t.Context()
	f.s.openExternalFn = func(u string) error { f.opened = append(f.opened, u); return f.openErr }
	f.s.detectMagpieFn = func(context.Context) core.MagpieStatus { f.calls.Add(1); return f.status }
	f.s.gatewayStatusFn = func() core.GatewayStatus {
		return core.GatewayStatus{Running: true, BaseURL: magpieTestGateway, CurrentModel: core.LocalGatewayCurrentModel, Routes: f.routes}
	}
	f.updates, f.tt = t1Updates(f.s), t1Render(t, f.s.view, 1240, 900)
	return f
}

func magpieImported() core.MagpieStatus {
	return core.MagpieStatus{Installed: true, Running: true, LaunchCommand: []string{"open", "/Applications/Magpie.app"}, GatewayBaseURL: magpieTestGateway, GatewayRunning: true, ProviderConfigured: true, ProviderEnabled: true, ProviderURLMatches: true, ProviderCurrentExposed: true}
}

func (f *magpieFixture) drain(t *testing.T, desc string) {
	t.Helper()
	drainNodeUpdates(t, f.updates, desc, func() bool { return !f.s.magpie.detecting })
	settleFrames(f.tt)
}

// focus stands in for the window regaining focus after the user was in Magpie.
func (f *magpieFixture) focus(t *testing.T, desc string) {
	t.Helper()
	f.s.refreshVisibleMagpieStatus()
	f.drain(t, desc)
}

func TestMagpiePhases(t *testing.T) {
	with := func(change func(*core.MagpieStatus)) core.MagpieStatus {
		st := magpieImported()
		change(&st)
		return st
	}
	plugin := core.MagpieStatus{Installed: true, Running: true, ViaPlugin: true, PluginSignedIn: true, ShownModels: []string{"qwen3-8b"}, ProviderConfigured: true, ProviderEnabled: true}
	pluginOff, pluginSignedOut, pluginNoGateway, pluginStale := plugin, plugin, plugin, plugin
	pluginStale.ShownModels = []string{"smollm2"}
	routes := []core.GatewayRoute{{UpstreamModel: "qwen3-8b", Scope: "local"}}
	pluginRemoved := plugin
	pluginRemoved.ProviderEnabled = false
	pluginOff.ProviderEnabled, pluginOff.PluginOff = false, true
	pluginSignedOut.PluginSignedIn, pluginNoGateway.GatewayError = false, "port in use"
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
		{"ready", magpieImported(), true, magpieReady},
		{"ready without model", magpieImported(), false, magpieNoModel},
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
	f := newMagpieFixture(t)
	link := core.MagpieImportDeepLink(magpieTestGateway)
	f.status.ProviderConfigured = false
	click(t, f.tt, tr("services.magpie.connect"))
	f.drain(t, "first check opens the dialog")
	requireTexts(t, f.tt, tr("services.magpie.status.needs_connect"), tr("services.magpie.purpose"), tr("services.magpie.text.connect"))
	requireNoTexts(t, f.tt, magpieTestGateway)
	dumpVisualPNG(t, f.tt, "connect.png")

	f.openErr = errors.New("no handler")
	click(t, f.tt, tr("services.magpie.action.connect"))
	settleFrames(f.tt)
	requireTexts(t, f.tt, tr("services.magpie.dialog.open_failed_hint"))
	f.openErr = nil
	click(t, f.tt, tr("services.magpie.action.connect"))
	settleFrames(f.tt)
	requireNoTexts(t, f.tt, tr("services.magpie.dialog.open_failed_hint"))
	t1Must(t, slices.Equal(f.opened, []string{link, link}), "opened=%v", f.opened)

	f.status = magpieImported()
	f.focus(t, "focus after adding in Magpie")
	requireTexts(t, f.tt, tr("services.magpie.status.ready"), trf("services.magpie.text.ready", "model", "Qwen3 8B"), tr("services.magpie.connected"))
	requireNoTexts(t, f.tt, tr("services.magpie.action.connect"), tr("common.close"))
	dumpVisualPNG(t, f.tt, "ready.png")
	overlayClickSettle(t, f.tt, tr("services.magpie.action.done"))
	t1Must(t, !f.s.magpie.dialogOpen, "done closes the dialog")
	dumpVisualPNG(t, f.tt, "page-connected.png")

	calls := f.calls.Load()
	f.s.selected = "models"
	f.s.refreshVisibleMagpieStatus()
	t1Must(t, f.calls.Load() == calls && !f.s.magpie.detecting, "no check while Magpie status is off screen")
}

func TestMagpieAdvancedCopyHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	f.status.ProviderURLMatches = false
	f.focus(t, "initial check")
	click(t, f.tt, tr("services.magpie.repair"))
	settleFrames(f.tt)
	t1Must(t, f.s.magpie.dialogOpen, "a known state opens the dialog at once")
	f.drain(t, "recheck behind the open dialog")
	requireTexts(t, f.tt, tr("services.magpie.text.update"), tr("services.magpie.action.update"))
	overlayClickSettle(t, f.tt, tr("services.magpie.advanced"))
	click(t, f.tt, tr("services.magpie.action.copy_gateway"))
	t1Must(t, f.tt.Clipboard() == magpieTestGateway, "gateway copy = %q", f.tt.Clipboard())
	requireNoTexts(t, f.tt, "magpie import")
	dumpVisualPNG(t, f.tt, "update-advanced.png")
}

func TestMagpiePluginNeverOffersImportHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	f.status = core.MagpieStatus{Installed: true, Running: true, ViaPlugin: true, PluginSignedIn: true, ShownModels: []string{"qwen3-8b"}, ProviderConfigured: true, ProviderEnabled: true, GatewayBaseURL: magpieTestGateway}
	f.focus(t, "plugin check")
	click(t, f.tt, tr("services.magpie.connected"))
	f.drain(t, "plugin dialog")
	requireTexts(t, f.tt, tr("services.magpie.status.ready"), trf("services.magpie.text.plugin_ready", "models", "qwen3-8b"))
	requireNoTexts(t, f.tt, tr("services.magpie.advanced"), tr("services.magpie.action.update"), tr("services.magpie.action.connect"))
	dumpVisualPNG(t, f.tt, "plugin-ready.png")

	f.status.PluginSignedIn = false
	f.focus(t, "plugin signed out")
	click(t, f.tt, tr("services.magpie.action.open_plugin"))
	t1Must(t, slices.Equal(f.opened, []string{core.MagpiePluginLink}), "opened=%v", f.opened)
}

func TestMagpiePluginModelSwitchHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	f.status = core.MagpieStatus{Installed: true, Running: true, ViaPlugin: true, PluginSignedIn: true, ShownModels: []string{"smollm2"}, LaunchCommand: []string{"open", "/Applications/Magpie.app"}, ProviderConfigured: true, ProviderEnabled: true}
	f.focus(t, "another model is running than Magpie lists")
	click(t, f.tt, tr("services.magpie.refresh_models"))
	f.drain(t, "outdated dialog")
	stopped := trf("services.magpie.stopped_models", "models", "smollm2")
	requireTexts(t, f.tt, tr("services.magpie.status.models_outdated"), trf("services.magpie.text.plugin_stale", "models", "qwen3-8b"), stopped)
	dumpVisualPNG(t, f.tt, "plugin-stale.png")

	f.status.ShownModels = []string{"qwen3-8b"}
	f.focus(t, "list fetched in Magpie")
	requireTexts(t, f.tt, trf("services.magpie.text.plugin_ready", "models", "qwen3-8b"), tr("services.magpie.connected"))
	requireNoTexts(t, f.tt, stopped)

	f.status.ShownModels, f.status.ProviderCurrentExposed = []string{"current", "smollm2"}, true
	f.focus(t, "a plugin offering current needs no refresh")
	requireTexts(t, f.tt, trf("services.magpie.text.ready", "model", "Qwen3 8B"), stopped)
	dumpVisualPNG(t, f.tt, "plugin-current.png")

	f.status.ShownModels, f.status.ProviderCurrentExposed, f.routes = []string{"qwen3-8b"}, false, nil
	f.focus(t, "model stopped")
	requireTexts(t, f.tt, tr("services.magpie.text.no_model"), trf("services.magpie.stopped_models", "models", "qwen3-8b"))
	dumpVisualPNG(t, f.tt, "plugin-stopped.png")
}

func TestMagpieNotRunningAndDisabledOpenAppHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	launched := make(chan []string, 1)
	f.s.launchMagpieFn = func(cmd []string) error { launched <- cmd; return nil }
	open := func(desc string) {
		t.Helper()
		click(t, f.tt, tr("services.magpie.action.open"))
		got := <-launched
		t1Must(t, slices.Equal(got, f.status.LaunchCommand), "%s: launched %v", desc, got)
		(<-f.updates)()
		settleFrames(f.tt)
	}
	f.status.Running = false
	f.focus(t, "added, Magpie closed")
	requireNoTexts(t, f.tt, tr("services.magpie.connected"))
	click(t, f.tt, tr("services.magpie.not_running"))
	f.drain(t, "not running dialog")
	requireTexts(t, f.tt, tr("services.magpie.text.not_running"))
	dumpVisualPNG(t, f.tt, "not-running.png")
	command := f.status.LaunchCommand
	f.status.LaunchCommand = nil
	f.focus(t, "app path unknown")
	requireNoTexts(t, f.tt, tr("services.magpie.action.open"))
	f.status.LaunchCommand = command
	f.focus(t, "app path known")
	open("open from not running")

	f.status.ProviderEnabled = false
	f.focus(t, "disabled in Magpie")
	requireTexts(t, f.tt, tr("services.magpie.text.disabled"))
	open("open from disabled")
}

func TestMagpieCurrentModelSwitchNoticeHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	f.focus(t, "connected")
	a, b := core.GatewayRoute{ModelID: "a", TargetKey: "local:a"}, core.GatewayRoute{ModelID: "b", TargetKey: "local:b"}
	moved := trf("services.magpie.toast.current_moved", "model", "b")
	onA := core.GatewayStatus{CurrentTarget: &a, Routes: []core.GatewayRoute{a}}
	f.s.noteCurrentModelSwitch(onA, core.GatewayStatus{CurrentTarget: &b, Routes: []core.GatewayRoute{b}})
	f.s.noteCurrentModelSwitch(onA, core.GatewayStatus{CurrentTarget: &a, Routes: []core.GatewayRoute{a, b}})
	settleFrames(f.tt)
	requireNoTexts(t, f.tt, moved)
	// A refresh applies the node snapshot first, then the services one.
	onB := core.GatewayStatus{CurrentTarget: &b, Routes: []core.GatewayRoute{a, b}}
	f.s.gatewayStatus = onA
	f.s.applyNodeStateSnapshot(nodeStateSnapshot{valid: true, hasNodeState: true, gateway: onB})
	f.s.applyServiceStateSnapshot(serviceStateSnapshot{seq: f.s.appliedSnapshotSeq + 1, gateway: onB})
	settleFrames(f.tt)
	requireTexts(t, f.tt, moved)
	dumpVisualPNG(t, f.tt, "current-moved.png")
}

func TestMagpieQuitHintHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	svc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal", "llama-cpp", 8192, 8081)
	f.s.managedServices, f.s.engineState = []core.EngineState{svc}, svc
	f.s.quitDialog.open = true
	settleFrames(f.tt)
	requireNoTexts(t, f.tt, tr("services.magpie.quit_hint"))
	f.focus(t, "connected")
	requireTexts(t, f.tt, tr("services.magpie.quit_hint"))
	f.status.ViaPlugin, f.status.ProviderCurrentExposed = true, false
	f.focus(t, "plugin calls services directly")
	requireNoTexts(t, f.tt, tr("services.magpie.quit_hint"))
	f.status.ProviderCurrentExposed = true
	f.focus(t, "the plugin's current needs the gateway")
	requireTexts(t, f.tt, tr("services.magpie.quit_hint"))
	dumpVisualPNG(t, f.tt, "quit.png")
}

func TestMagpieDrawerChecksOnOtherPagesHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	f.focus(t, "initial check")
	calls := f.calls.Load()
	f.s.selected = "overview"
	f.s.openServiceUsageDrawer("http://127.0.0.1:8080", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal")
	f.drain(t, "drawer check")
	t1Must(t, f.calls.Load() == calls+1, "opening the drawer checks Magpie")
}

func TestMagpieMissingAndNoModelHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	f.status = core.MagpieStatus{GatewayBaseURL: magpieTestGateway}
	click(t, f.tt, tr("services.magpie.connect"))
	f.drain(t, "missing")
	requireTexts(t, f.tt, tr("services.magpie.purpose"), tr("services.magpie.text.missing"))
	requireNoTexts(t, f.tt, tr("services.magpie.advanced"))
	dumpVisualPNG(t, f.tt, "missing.png")
	click(t, f.tt, tr("services.magpie.action.download"))
	t1Must(t, slices.Equal(f.opened, []string{core.MagpieWebsiteURL}), "opened=%v", f.opened)

	f.status, f.routes = magpieImported(), nil
	f.focus(t, "installed and added, nothing running")
	requireTexts(t, f.tt, tr("services.magpie.text.no_model"))
	dumpVisualPNG(t, f.tt, "no-model.png")
	f.status.GatewayError = "listen local gateway: ports 11435-11445 unavailable"
	f.focus(t, "gateway down")
	requireTexts(t, f.tt, tr("services.magpie.text.gateway_unavailable"), f.status.GatewayError)
	requireNoTexts(t, f.tt, tr("services.magpie.advanced"), tr("services.magpie.action.connect"))
}

func TestMagpieDrawerEntryHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	f.focus(t, "initial check")
	f.s.openServiceUsageDrawer("http://127.0.0.1:8080", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal")
	settleFrames(f.tt)
	requireTexts(t, f.tt, tr("services.magpie.drawer.title"), tr("services.magpie.purpose"))
	dumpVisualPNG(t, f.tt, "drawer.png")
	f.s.startMagpieConnect()
	f.drain(t, "dialog over drawer")
	overlayClickSettle(t, f.tt, tr("services.magpie.action.done"))
	t1Must(t, !f.s.magpie.dialogOpen && f.s.serviceUsage.open, "closing the dialog keeps the drawer")
	f.s.openExternalServiceUsageDrawer("http://127.0.0.1:11434", "qwen3:8b", "Ollama")
	settleFrames(f.tt)
	requireNoTexts(t, f.tt, tr("services.magpie.drawer.title"))
}

func TestMagpieFirstClickWaitsForOneCheckHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	started, release := make(chan struct{}, 1), make(chan struct{})
	f.s.detectMagpieFn = func(context.Context) core.MagpieStatus {
		f.calls.Add(1)
		started <- struct{}{}
		<-release
		return f.status
	}
	f.s.refreshVisibleMagpieStatus()
	<-started
	click(t, f.tt, tr("services.magpie.connect"))
	f.s.startMagpieConnect()
	t1Must(t, !f.s.magpie.dialogOpen, "dialog waits for a known state")
	close(release)
	f.drain(t, "single check")
	t1Must(t, f.s.magpie.dialogOpen && f.calls.Load() == 1, "open=%v calls=%d", f.s.magpie.dialogOpen, f.calls.Load())
}
