package pages

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type (
	clientConnectState struct {
		detecting, checked, opening, applying, dialogOpen, openFailed bool
		seq                                                           uint64
		selectedID                                                    string
		statuses                                                      []core.ClientStatus
		applyErr                                                      string
	}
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

func (p magpiePhase) connected() bool {
	return p == magpieReady || p == magpiePluginReady || p == magpieNoModel
}

func (p magpiePhase) needsRepair() bool {
	return p == magpieUpdate || p == magpieDisabled || p == magpiePluginDisabled || p == magpiePluginSignIn
}

func (p magpiePhase) introducesMagpie() bool { return p == magpieMissing || p == magpieConnect }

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

func isMagpieClient(cs core.ClientStatus) bool {
	return clientconnect.NormalizeID(cs.ClientID) == "magpie"
}

func clientDisplayName(cs core.ClientStatus) string {
	return cmp.Or(trim(cs.DisplayName), trim(cs.ClientID), "—")
}

func magpieStatusFromClient(cs core.ClientStatus) (core.MagpieStatus, bool) {
	if !isMagpieClient(cs) || len(cs.Extra) == 0 {
		return core.MagpieStatus{}, false
	}
	return core.MagpieStatusFromClientStatus(cs)
}

func clientIsConnected(cs core.ClientStatus, routes []core.GatewayRoute) bool {
	if mst, ok := magpieStatusFromClient(cs); ok {
		return magpiePhaseOf(mst, routes).connected()
	}
	return cs.Ready || cs.Phase == clientconnect.PhaseReady || cs.Phase == clientconnect.PhaseNoModel
}

func clientNeedsAttention(cs core.ClientStatus, routes []core.GatewayRoute) bool {
	if mst, ok := magpieStatusFromClient(cs); ok {
		p := magpiePhaseOf(mst, routes)
		return p.needsRepair() || p == magpiePluginStale || p == magpieNotRunning || p == magpieGatewayDown
	}
	switch cs.Phase {
	case clientconnect.PhaseNeedsUpdate, clientconnect.PhaseDisabled, clientconnect.PhaseNeedsSignIn,
		clientconnect.PhaseModelsOutdated, clientconnect.PhaseNotRunning, clientconnect.PhaseGatewayDown:
		return true
	}
	return false
}

func clientStateKind(cs core.ClientStatus, routes []core.GatewayRoute) design.StateKind {
	if mst, ok := magpieStatusFromClient(cs); ok {
		return magpiePhaseViews[magpiePhaseOf(mst, routes)].kind
	}
	switch cs.Phase {
	case clientconnect.PhaseReady, clientconnect.PhaseNoModel:
		return design.StateSuccess
	case clientconnect.PhaseNeedsConnect:
		return design.StateInfo
	case clientconnect.PhaseMissing:
		return design.StateNeutral
	default:
		return design.StateWarning
	}
}

func gatewayRouteName(r core.GatewayRoute) string {
	return cmp.Or(trim(r.DisplayName), trim(r.ModelID))
}

func (s *viewState) currentGatewayModelName() string {
	routes := s.gatewayStatusSnapshot().Routes
	if len(routes) == 0 {
		return ""
	}
	idx := max(0, slices.IndexFunc(routes, func(r core.GatewayRoute) bool { return r.IsCurrent }))
	return gatewayRouteName(routes[idx])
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

// anyClientUsesGateway reports whether any detected local client depends on Studio's local gateway.
func (s *viewState) anyClientUsesGateway() bool {
	return slices.ContainsFunc(s.clients.statuses, func(cs core.ClientStatus) bool { return cs.UsesGateway })
}

// setGatewayStatus is the one way a refresh replaces the gateway state, so a switch is
// noticed whichever refresh sees it first.
func (s *viewState) setGatewayStatus(next core.GatewayStatus) {
	s.noteCurrentModelSwitch(s.gatewayStatus, next)
	s.gatewayStatus = next
}

// noteCurrentModelSwitch tells the user when "current" moved to another model on its
// own, as a newly started model takes it over while the former one still runs.
func (s *viewState) noteCurrentModelSwitch(prev, next core.GatewayStatus) {
	was, now := prev.CurrentTarget, next.CurrentTarget
	if was == nil || now == nil || was.TargetKey == now.TargetKey || !gatewayHasRoute(next, was.TargetKey) {
		return
	}
	if s.anyClientUsesGateway() {
		s.enqueueStatusToast(l10n.TRf("services.clients.toast.current_moved", "model", gatewayRouteName(*now)))
	}
}

func (s *viewState) selectedClientStatus() (core.ClientStatus, bool) {
	list := s.clients.statuses
	if len(list) == 0 {
		return core.ClientStatus{}, false
	}
	want := clientconnect.NormalizeID(s.clients.selectedID)
	if i := slices.IndexFunc(list, func(cs core.ClientStatus) bool { return clientconnect.NormalizeID(cs.ClientID) == want }); i >= 0 {
		return list[i], true
	}
	return list[0], true
}

func (s *viewState) selectClientID(id string) {
	norm := clientconnect.NormalizeID(id)
	if norm == "" || clientconnect.NormalizeID(s.clients.selectedID) == norm {
		return
	}
	s.clients.selectedID = id
	s.clients.applyErr = ""
	s.clients.openFailed = false
}

// startClientsConnect opens the Connect Clients dialog: at once when the state is already
// known, otherwise as soon as the first check returns.
func (s *viewState) startClientsConnect() {
	cl := &s.clients
	cl.openFailed, cl.applyErr = false, ""
	cl.dialogOpen, cl.opening = cl.dialogOpen || cl.checked, !cl.checked
	s.probeClientsStatus(false)
}

func (s *viewState) recheckClients() {
	s.clients.openFailed = false
	s.clients.applyErr = ""
	s.probeClientsStatus(true)
}

func (s *viewState) probeClientsStatus(force bool) {
	cl := &s.clients
	if cl.detecting && !force {
		return
	}
	detect := s.detectClientsFn
	if detect == nil && s.service != nil {
		detect = s.service.DetectClients
	}
	if detect == nil {
		return
	}
	cl.detecting, cl.seq = true, cl.seq+1
	seq := cl.seq
	runAsyncUI(s, s.ctx, detect, func(list []core.ClientStatus) {
		if cl.seq != seq {
			return
		}
		cl.detecting, cl.checked, cl.statuses = false, true, list
		if len(list) == 0 {
			cl.selectedID = ""
		} else if want := clientconnect.NormalizeID(cl.selectedID); want == "" || !slices.ContainsFunc(list, func(cs core.ClientStatus) bool { return clientconnect.NormalizeID(cs.ClientID) == want }) {
			cl.selectedID = list[0].ClientID
		}
		cl.dialogOpen, cl.opening = cl.dialogOpen || cl.opening, false
		if sel, ok := s.selectedClientStatus(); ok && clientIsConnected(sel, s.gatewayStatusSnapshot().Routes) {
			cl.openFailed = false
		}
	})
}

// refreshVisibleClientsStatus re-checks quietly when client connection state is on screen.
func (s *viewState) refreshVisibleClientsStatus() {
	visible := s.selected == "services" || s.serviceUsage.open || s.clients.dialogOpen
	if visible && !s.isHeadlessView() && (s.service != nil || s.detectClientsFn != nil) {
		s.probeClientsStatus(false)
	}
}

// refreshClientsOnFocus also makes the first check on any page so gateway notices work
// without opening Services first.
func (s *viewState) refreshClientsOnFocus() {
	if !s.clients.checked && (s.service != nil || s.detectClientsFn != nil) {
		s.probeClientsStatus(false)
		return
	}
	s.refreshVisibleClientsStatus()
}

func (s *viewState) applyClientConnect(clientID string) {
	cl := &s.clients
	if cl.applying {
		return
	}
	applyFn := s.applyClientFn
	if applyFn == nil && s.service != nil {
		applyFn = s.service.ApplyClientConnect
	}
	if applyFn == nil {
		return
	}
	name := clientID
	if idx := slices.IndexFunc(cl.statuses, func(cs core.ClientStatus) bool {
		return clientconnect.NormalizeID(cs.ClientID) == clientconnect.NormalizeID(clientID)
	}); idx >= 0 {
		name = clientDisplayName(cl.statuses[idx])
	}
	cl.applying, cl.applyErr, cl.openFailed = true, "", false
	type applyOutcome struct {
		res core.ClientApplyResult
		err *core.ApiError
	}
	runAsyncUI(s, s.ctx, func(ctx context.Context) applyOutcome {
		res, apiErr := applyFn(ctx, clientID)
		return applyOutcome{res: res, err: apiErr}
	}, func(out applyOutcome) {
		cl.applying = false
		if out.err != nil {
			cl.applyErr = cmp.Or(trim(out.err.Message), l10n.TRf("services.clients.toast.configure_failed", "client", name))
			s.enqueueErrorToast(l10n.TRf("services.clients.toast.configure_failed", "client", name))
			return
		}
		cl.applyErr = ""
		s.enqueueStatusToast(l10n.TRf("services.clients.toast.configured", "client", name))
		s.recheckClients()
	})
}

func (s *viewState) openClientURL(cs core.ClientStatus, raw string) {
	u, err := url.Parse(trim(raw))
	if err != nil || (u.Scheme != "magpie" && (u.Scheme != "https" || u.Host == "")) {
		return
	}
	name := clientDisplayName(cs)
	okKey, errKey := "services.clients.toast.website_opened", "services.clients.toast.website_failed"
	if u.Scheme == "magpie" {
		okKey, errKey = "services.clients.toast.opened", "services.clients.toast.open_failed"
	}
	done := func(err error) {
		s.clients.openFailed = err != nil && u.Scheme == "magpie"
		if err != nil {
			s.enqueueErrorToast(l10n.TRf(errKey, "client", name))
		} else {
			s.enqueueStatusToast(l10n.TRf(okKey, "client", name))
		}
		s.notify()
	}
	if s.openExternalFn != nil {
		done(s.openExternalFn(u.String()))
		return
	}
	ui.Current().OpenURLThen(u.String(), done)
}

func (s *viewState) launchClient(cs core.ClientStatus, command []string) {
	launch := s.launchClientFn
	if launch == nil {
		launch = core.LaunchMagpie
	}
	name := clientDisplayName(cs)
	cmd := slices.Clone(command)
	runAsyncUI(s, s.ctx, func(context.Context) error { return launch(cmd) }, func(err error) {
		s.clients.openFailed = err != nil
		if err != nil {
			s.enqueueErrorToast(l10n.TRf("services.clients.toast.open_failed", "client", name))
			return
		}
		s.enqueueStatusToast(l10n.TRf("services.clients.toast.opened", "client", name))
	})
}

func (s *viewState) clientGatewayURL(cs core.ClientStatus) string {
	if mst, ok := magpieStatusFromClient(cs); ok {
		return cmp.Or(trim(mst.GatewayBaseURL), trim(s.gatewayStatusSnapshot().BaseURL))
	}
	return trim(s.gatewayStatusSnapshot().BaseURL)
}

func (s *viewState) renderClientsConnectTrigger(key string) {
	if s.clients.opening {
		secondaryActionButton(tr("services.clients.connect"), true).Key(key + "-busy").Style(svcNoShr).Disabled(true)
		return
	}
	label, icon := tr("services.clients.connect"), remixicon.Link
	if s.clients.checked {
		routes := s.gatewayStatusSnapshot().Routes
		readyCount, attentionCount := 0, 0
		for _, cs := range s.clients.statuses {
			if clientIsConnected(cs, routes) {
				readyCount++
			} else if cs.Configured && clientNeedsAttention(cs, routes) {
				attentionCount++
			}
		}
		switch {
		case readyCount > 0:
			label, icon = trf("services.clients.connected_count", "count", readyCount), remixicon.Check
		case attentionCount > 0:
			label, icon = tr("services.clients.repair"), remixicon.TriangleAlert
		}
	}
	leadingIconButton(design.ButtonOutline, icon, label).Key(key).Style(svcNoShr).OnClick(s.act(s.startClientsConnect))
}

func (s *viewState) clientsDrawerSection() {
	t := design.TokensOf()
	g := t.Space.Rel
	vStack(g.Atomic, func() {
		svcH(g.Tight, func() {
			vGrow(g.Atomic, func() {
				heading(tr("services.clients.drawer.title"), 3).Style(svcMin0)
				prettyText(tr("services.clients.drawer.desc")).Style(sy.FontSize(t.Type.Caption), sy.TextColor(t.Color.FgSecondary))
			}).Style(svcMin0)
		}, func() { s.renderClientsConnectTrigger("usage-clients-connect") })
	}).Key("service-usage-clients")
}
