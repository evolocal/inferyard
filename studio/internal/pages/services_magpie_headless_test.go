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
	f := &magpieFixture{status: magpieImported(), routes: []core.GatewayRoute{{ModelID: "qwen3-8b", IsCurrent: true}}}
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
	return core.MagpieStatus{Installed: true, Running: true, GatewayBaseURL: magpieTestGateway, GatewayRunning: true, ProviderConfigured: true, ProviderEnabled: true, ProviderURLMatches: true, ProviderCurrentExposed: true}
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
	plugin := core.MagpieStatus{Installed: true, ViaPlugin: true, PluginSignedIn: true, ProviderConfigured: true, ProviderEnabled: true}
	pluginOff, pluginSignedOut, pluginNoGateway := plugin, plugin, plugin
	pluginOff.ProviderEnabled, pluginSignedOut.PluginSignedIn, pluginNoGateway.GatewayError = false, false, "port in use"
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
		{"plugin", plugin, true, magpiePluginReady},
		{"plugin ignores gateway", pluginNoGateway, true, magpiePluginReady},
		{"plugin without model", plugin, false, magpieNoModel},
		{"plugin off", pluginOff, true, magpiePluginDisabled},
		{"plugin signed out", pluginSignedOut, true, magpiePluginSignIn},
	} {
		if got := magpiePhaseOf(tc.status, tc.running); got != tc.want {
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
	requireTexts(t, f.tt, tr("services.magpie.status.needs_connect"), tr("services.magpie.text.connect"))
	requireNoTexts(t, f.tt, magpieTestGateway, tr("services.magpie.cli_label"))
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
	requireTexts(t, f.tt, tr("services.magpie.status.ready"), tr("services.magpie.text.ready"), tr("services.magpie.connected"))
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
	click(t, f.tt, tr("services.magpie.action.copy_cmd"))
	t1Must(t, f.tt.Clipboard() == core.MagpieCLICommand(magpieTestGateway), "command copy = %q", f.tt.Clipboard())
	dumpVisualPNG(t, f.tt, "update-advanced.png")
}

func TestMagpiePluginNeverOffersImportHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	f.status = core.MagpieStatus{Installed: true, Running: true, ViaPlugin: true, PluginSignedIn: true, ProviderConfigured: true, ProviderEnabled: true, GatewayBaseURL: magpieTestGateway}
	f.focus(t, "plugin check")
	click(t, f.tt, tr("services.magpie.connected"))
	f.drain(t, "plugin dialog")
	requireTexts(t, f.tt, tr("services.magpie.status.ready"), tr("services.magpie.text.plugin_ready"))
	requireNoTexts(t, f.tt, tr("services.magpie.advanced"), tr("services.magpie.action.update"), tr("services.magpie.action.connect"))
	dumpVisualPNG(t, f.tt, "plugin-ready.png")

	f.status.PluginSignedIn = false
	f.focus(t, "plugin signed out")
	click(t, f.tt, tr("services.magpie.action.open_plugin"))
	t1Must(t, slices.Equal(f.opened, []string{core.MagpiePluginLink}), "opened=%v", f.opened)
}

func TestMagpieMissingAndNoModelHeadless(t *testing.T) {
	f := newMagpieFixture(t)
	f.status = core.MagpieStatus{GatewayBaseURL: magpieTestGateway}
	click(t, f.tt, tr("services.magpie.connect"))
	f.drain(t, "missing")
	requireTexts(t, f.tt, tr("services.magpie.text.missing"))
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
	requireTexts(t, f.tt, tr("services.magpie.drawer.title"), tr("services.magpie.drawer.desc"))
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
