package pages

import (
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

type (
	magpiePhase string
	// magpiePhaseView holds the badge key, copy key, and state color for one Magpie phase.
	magpiePhaseView struct {
		badge, text string
		kind        design.StateKind
	}
)

const (
	magpieMissing        magpiePhase = "missing"
	magpieGatewayDown    magpiePhase = "gateway_down"
	magpieConnect        magpiePhase = "connect"
	magpieUpdate         magpiePhase = "update"
	magpieDisabled       magpiePhase = "disabled"
	magpiePluginDisabled magpiePhase = "plugin_disabled"
	magpiePluginSignIn   magpiePhase = "plugin_sign_in"
	magpieNotRunning     magpiePhase = "not_running"
	magpieNoModel        magpiePhase = "no_model"
	magpiePluginStale    magpiePhase = "plugin_stale"
	magpieReady          magpiePhase = "ready"
	magpiePluginReady    magpiePhase = "plugin_ready"
)

var magpiePhaseViews = map[magpiePhase]magpiePhaseView{
	magpieMissing:        {"services.magpie.status.not_found", "services.magpie.text.missing", design.StateNeutral},
	magpieGatewayDown:    {"services.magpie.status.gateway_unavailable", "services.magpie.text.gateway_unavailable", design.StateWarning},
	magpieConnect:        {"services.magpie.status.needs_connect", "services.magpie.text.connect", design.StateInfo},
	magpieUpdate:         {"services.magpie.status.needs_update", "services.magpie.text.update", design.StateWarning},
	magpieDisabled:       {"services.magpie.status.disabled", "services.magpie.text.disabled", design.StateWarning},
	magpiePluginDisabled: {"services.magpie.status.disabled", "services.magpie.text.plugin_disabled", design.StateWarning},
	magpiePluginSignIn:   {"services.magpie.status.needs_sign_in", "services.magpie.text.plugin_sign_in", design.StateWarning},
	magpieNotRunning:     {"services.magpie.status.not_running", "services.magpie.text.not_running", design.StateWarning},
	magpieNoModel:        {"services.magpie.status.ready", "services.magpie.text.no_model", design.StateSuccess},
	magpiePluginStale:    {"services.magpie.status.models_outdated", "services.magpie.text.plugin_stale", design.StateWarning},
	magpieReady:          {"services.magpie.status.ready", "services.magpie.text.ready", design.StateSuccess},
	magpiePluginReady:    {"services.magpie.status.ready", "services.magpie.text.plugin_ready", design.StateSuccess},
}

func (p magpiePhase) connected() bool        { return p == magpieReady || p == magpiePluginReady || p == magpieNoModel }
func (p magpiePhase) introducesMagpie() bool { return p == magpieMissing || p == magpieConnect }
func (p magpiePhase) needsRepair() bool {
	return p == magpieUpdate || p == magpieDisabled || p == magpiePluginDisabled || p == magpiePluginSignIn
}

func magpiePhaseOf(st core.MagpieStatus, routes []core.GatewayRoute) magpiePhase {
	switch {
	case !st.Installed && !st.Running:
		return magpieMissing
	case st.PluginOff:
		return magpiePluginDisabled
	case st.ViaPlugin && !st.PluginSignedIn:
		return magpiePluginSignIn
	case !st.ViaPlugin && trim(st.GatewayError) != "":
		return magpieGatewayDown
	case !st.ProviderConfigured:
		return magpieConnect
	case !st.ProviderEnabled:
		return magpieDisabled
	case !st.ViaPlugin && (!st.ProviderURLMatches || !st.ProviderCurrentExposed):
		return magpieUpdate
	case !st.Running:
		return magpieNotRunning
	case len(routes) == 0:
		return magpieNoModel
	case st.ProviderCurrentExposed:
		return magpieReady
	case len(st.PluginModels(routes).Missing) > 0:
		return magpiePluginStale
	}
	return magpiePluginReady
}

func magpieStatusFromClient(cs core.ClientStatus) (core.MagpieStatus, bool) {
	if !isMagpieClient(cs) || len(cs.Extra) == 0 {
		return core.MagpieStatus{}, false
	}
	return core.MagpieStatusFromClientStatus(cs)
}

func (s *viewState) magpieText(st core.MagpieStatus, phase magpiePhase) string {
	key, routes := magpiePhaseViews[phase].text, s.gatewayStatusSnapshot().Routes
	models := st.PluginModels(routes)
	switch phase {
	case magpieReady:
		return trf(key, "model", s.currentGatewayModelName())
	case magpiePluginReady:
		return trf(key, "models", strings.Join(models.Usable, ", "))
	case magpiePluginStale:
		return trf(key, "models", strings.Join(models.Missing, ", "))
	}
	return tr(key)
}

func (s *viewState) magpieStoppedModels(st core.MagpieStatus, phase magpiePhase) []string {
	if st.ViaPlugin && (phase.connected() || phase == magpiePluginStale) {
		return st.PluginModels(s.gatewayStatusSnapshot().Routes).Stopped
	}
	return nil
}
