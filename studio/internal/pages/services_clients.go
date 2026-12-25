package pages

import (
	"cmp"
	"context"
	"net/url"
	"slices"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type clientConnectState struct {
	detecting, checked, openFailed, detailOpen bool
	seq                                        uint64
	selectedModel, detailModel, detailID       string // selectedModel "" follows current; detailModel mirrors for drawer select
	launchingID, restoringID, applyingID       string
	actionErr, actionErrID                     string
	statuses                                   []core.ClientStatus
}

var clientPhaseBadgeKeys = map[clientconnect.ConnectPhase]string{
	clientconnect.PhaseMissing:        "services.clients.status.missing",
	clientconnect.PhaseGatewayDown:    "services.clients.status.gateway_down",
	clientconnect.PhaseNeedsConnect:   "services.clients.status.needs_connect",
	clientconnect.PhaseNeedsUpdate:    "services.clients.status.needs_update",
	clientconnect.PhaseDisabled:       "services.clients.status.disabled",
	clientconnect.PhaseNeedsSignIn:    "services.clients.status.needs_sign_in",
	clientconnect.PhaseNotRunning:     "services.clients.status.not_running",
	clientconnect.PhaseNoModel:        "services.clients.status.no_model",
	clientconnect.PhaseModelsOutdated: "services.clients.status.models_outdated",
}

func (c *clientConnectState) busyFor(id string) bool {
	return sameClientID(c.launchingID, id) || sameClientID(c.applyingID, id) || sameClientID(c.restoringID, id)
}
func (c *clientConnectState) anyBusy() bool       { return c.launchingID != "" || c.applyingID != "" || c.restoringID != "" }
func (c *clientConnectState) clearError()         { c.actionErr, c.actionErrID, c.openFailed = "", "", false }
func (c *clientConnectState) setError(id, m string) { c.actionErr, c.actionErrID = m, id }

func sameClientID(a, b string) bool {
	na, nb := clientconnect.NormalizeID(a), clientconnect.NormalizeID(b)
	return na != "" && na == nb
}

func isMagpieClient(cs core.ClientStatus) bool      { return clientconnect.NormalizeID(cs.ClientID) == "magpie" }
func clientDisplayName(cs core.ClientStatus) string { return cmp.Or(trim(cs.DisplayName), trim(cs.ClientID), "—") }
func gatewayRouteName(r core.GatewayRoute) string   { return cmp.Or(trim(r.DisplayName), trim(r.ModelID)) }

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

func clientPhaseBadgeKey(cs core.ClientStatus, routes []core.GatewayRoute) string {
	if mst, ok := magpieStatusFromClient(cs); ok {
		return magpiePhaseViews[magpiePhaseOf(mst, routes)].badge
	}
	return cmp.Or(clientPhaseBadgeKeys[cs.Phase], "services.clients.status.ready")
}

func (s *viewState) currentGatewayModelName() string {
	routes := s.gatewayStatusSnapshot().Routes
	if len(routes) == 0 {
		return ""
	}
	idx := max(0, slices.IndexFunc(routes, func(r core.GatewayRoute) bool { return r.IsCurrent }))
	return gatewayRouteName(routes[idx])
}

func (s *viewState) effectiveClientModel(routes []core.GatewayRoute) string {
	sel := trim(s.clients.selectedModel)
	if sel != "" && slices.ContainsFunc(routes, func(r core.GatewayRoute) bool { return trim(r.ModelID) == sel }) {
		return sel
	}
	return ""
}

func (s *viewState) effectiveClientDisplayModel(routes []core.GatewayRoute) string {
	if sel := s.effectiveClientModel(routes); sel != "" {
		if idx := slices.IndexFunc(routes, func(r core.GatewayRoute) bool { return trim(r.ModelID) == sel }); idx >= 0 {
			return gatewayRouteName(routes[idx])
		}
		return sel
	}
	return s.currentGatewayModelName()
}

func (s *viewState) clientModelOptions(routes []core.GatewayRoute) []richSelectOption[string] {
	if len(routes) == 0 {
		return nil
	}
	curLbl := trf("services.clients.model.follow_current", "model", cmp.Or(s.currentGatewayModelName(), core.LocalGatewayCurrentModel))
	opts := make([]richSelectOption[string], 0, len(routes)+1)
	opts = append(opts, richSelectOption[string]{Value: "", Label: curLbl, Display: curLbl})
	seen := map[string]bool{}
	for _, r := range routes {
		if id := trim(r.ModelID); id != "" && !seen[id] {
			seen[id] = true
			name := gatewayRouteName(r)
			opts = append(opts, richSelectOption[string]{Value: id, Label: name, Display: name})
		}
	}
	return opts
}

func (s *viewState) connectedClientsCount() int {
	routes, count := s.gatewayStatusSnapshot().Routes, 0
	for _, cs := range s.clients.statuses {
		if clientIsConnected(cs, routes) {
			count++
		}
	}
	return count
}

func (s *viewState) clientsTabLabel() string {
	if s.clients.checked {
		if n := s.connectedClientsCount(); n > 0 {
			return trf("services.tab.clients_count", "count", n)
		}
	}
	return tr("services.tab.clients")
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

func (s *viewState) openClientDetail(clientID string) {
	if clientconnect.NormalizeID(clientID) == "" {
		return
	}
	if !sameClientID(s.clients.actionErrID, clientID) {
		s.clients.clearError()
	}
	s.clients.detailID, s.clients.detailOpen = clientID, true
}

func (s *viewState) detailClientStatus() (core.ClientStatus, bool) {
	want := clientconnect.NormalizeID(s.clients.detailID)
	if i := slices.IndexFunc(s.clients.statuses, func(cs core.ClientStatus) bool {
		return want != "" && clientconnect.NormalizeID(cs.ClientID) == want
	}); i >= 0 {
		return s.clients.statuses[i], true
	}
	return core.ClientStatus{}, false
}

// startClientsConnect jumps straight to the Clients tab inside Services and refreshes detection.
func (s *viewState) startClientsConnect() {
	s.serviceUsage.open = false
	s.clients.clearError()
	s.servicesTab = servicesTabClients
	s.navigateTo("services", "")
	s.probeClientsStatus(false)
}

func (s *viewState) recheckClients() {
	s.clients.clearError()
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
		if det, ok := s.detailClientStatus(); ok && clientIsConnected(det, s.gatewayStatusSnapshot().Routes) {
			cl.openFailed = false
		}
	})
}

// refreshVisibleClientsStatus re-checks quietly when client connection state is on screen.
func (s *viewState) refreshVisibleClientsStatus() {
	visible := s.selected == "services" || s.serviceUsage.open || s.clients.detailOpen
	if visible && !s.isHeadlessView() && (s.service != nil || s.detectClientsFn != nil) {
		if s.gatewayStatusFn == nil && s.service != nil {
			s.setGatewayStatus(s.service.GatewayStatus())
		}
		s.probeClientsStatus(false)
	}
}

// refreshClientsOnFocus also makes the first check on any page so gateway notices work
// without opening Services or Clients first.
func (s *viewState) refreshClientsOnFocus() {
	if !s.clients.checked && (s.service != nil || s.detectClientsFn != nil) {
		s.probeClientsStatus(false)
		return
	}
	s.refreshVisibleClientsStatus()
}

func (s *viewState) runClientAsyncOp(cs core.ClientStatus, busySlot *string, okToastKey, failToastKey string, fn func(context.Context) *core.ApiError) {
	cl := &s.clients
	if cl.busyFor(cs.ClientID) {
		return
	}
	name := clientDisplayName(cs)
	*busySlot = cs.ClientID
	cl.clearError()
	runAsyncUI(s, s.ctx, fn, func(apiErr *core.ApiError) {
		if sameClientID(*busySlot, cs.ClientID) {
			*busySlot = ""
		}
		if apiErr != nil {
			msg, known := resolveErrorHeadline(apiErr)
			if !known && trim(apiErr.Message) == "" {
				msg = ""
			}
			cl.setError(cs.ClientID, cmp.Or(msg, l10n.TRf(failToastKey, "client", name)))
			s.enqueueErrorToast(l10n.TRf(failToastKey, "client", name))
			return
		}
		cl.clearError()
		s.enqueueStatusToast(l10n.TRf(okToastKey, "client", name))
		s.recheckClients()
	})
}

func (s *viewState) launchClientFromUI(cs core.ClientStatus) {
	if s.clients.busyFor(cs.ClientID) {
		return
	}
	routes := s.gatewayStatusSnapshot().Routes
	if mst, ok := magpieStatusFromClient(cs); ok {
		switch magpiePhaseOf(mst, routes) {
		case magpieMissing:
			s.openClientURL(cs, core.MagpieWebsiteURL)
			return
		case magpiePluginDisabled, magpiePluginSignIn:
			s.openClientURL(cs, core.MagpiePluginLink)
			return
		case magpieConnect, magpieUpdate:
			link := cmp.Or(trim(cs.PrimaryAction.URL), trim(mst.ImportDeepLink), core.MagpieImportDeepLink(s.clientGatewayURL(cs)))
			s.openClientURL(cs, link)
			return
		}
		if s.launchClientPlanFn == nil && s.launchClientFn != nil {
			cmd := slices.Clone(mst.LaunchCommand)
			if len(cmd) == 0 {
				cmd = slices.Clone(cs.PrimaryAction.LaunchCommand)
			}
			s.launchLegacyClient(cs, cmd)
			return
		}
	}
	launchFn := s.launchClientPlanFn
	if launchFn == nil && s.service != nil {
		launchFn = s.service.LaunchClient
	}
	if launchFn == nil {
		if len(cs.PrimaryAction.LaunchCommand) > 0 {
			s.launchLegacyClient(cs, cs.PrimaryAction.LaunchCommand)
		}
		return
	}
	opts := clientconnect.LaunchOptions{Model: s.effectiveClientModel(routes)}
	s.runClientAsyncOp(cs, &s.clients.launchingID, "services.clients.toast.launched", "services.clients.toast.launch_failed", func(ctx context.Context) *core.ApiError {
		_, apiErr := launchFn(ctx, cs.ClientID, opts)
		return apiErr
	})
}

func (s *viewState) configureClientFromUI(cs core.ClientStatus) {
	model := s.effectiveClientModel(s.gatewayStatusSnapshot().Routes)
	var op func(context.Context) *core.ApiError
	switch {
	case s.applyClientWithModelFn != nil:
		op = func(ctx context.Context) *core.ApiError { _, err := s.applyClientWithModelFn(ctx, cs.ClientID, model); return err }
	case s.applyClientFn != nil:
		op = func(ctx context.Context) *core.ApiError { _, err := s.applyClientFn(ctx, cs.ClientID); return err }
	case s.service != nil:
		op = func(ctx context.Context) *core.ApiError { _, err := s.service.ApplyClientConnectWithModel(ctx, cs.ClientID, model); return err }
	default:
		return
	}
	s.runClientAsyncOp(cs, &s.clients.applyingID, "services.clients.toast.configured", "services.clients.toast.configure_failed", op)
}

func (s *viewState) restoreClientFromUI(cs core.ClientStatus) {
	restoreFn := s.restoreClientFn
	if restoreFn == nil && s.service != nil {
		restoreFn = s.service.RestoreClientConnect
	}
	if restoreFn == nil {
		return
	}
	s.runClientAsyncOp(cs, &s.clients.restoringID, "services.clients.toast.restored", "services.clients.toast.restore_failed", func(ctx context.Context) *core.ApiError {
		_, err := restoreFn(ctx, cs.ClientID)
		return err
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
		s.clients.actionErrID = pick(s.clients.openFailed, cs.ClientID, "")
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

func (s *viewState) launchLegacyClient(cs core.ClientStatus, command []string) {
	if len(command) == 0 {
		return
	}
	launch := s.launchClientFn
	if launch == nil {
		launch = core.LaunchMagpie
	}
	name, cmd := clientDisplayName(cs), slices.Clone(command)
	s.clients.launchingID = cs.ClientID
	runAsyncUI(s, s.ctx, func(context.Context) error { return launch(cmd) }, func(err error) {
		if sameClientID(s.clients.launchingID, cs.ClientID) {
			s.clients.launchingID = ""
		}
		s.clients.openFailed = err != nil
		if err != nil {
			s.clients.actionErrID = cs.ClientID
			s.enqueueErrorToast(l10n.TRf("services.clients.toast.open_failed", "client", name))
			return
		}
		s.clients.clearError()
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
	label, icon := tr("services.clients.connect"), remixicon.Link
	if s.clients.checked {
		routes, readyCount, attentionCount := s.gatewayStatusSnapshot().Routes, 0, 0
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
