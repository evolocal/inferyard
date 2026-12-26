package pages

import (
	"cmp"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

var runningServiceDockPriorityIDs = []string{"magpie", "codex", "dima", "pi"}

func (s *viewState) openClientDetailInClientsTab(clientID string) {
	s.serviceUsage.open = false
	s.clients.clearError()
	if clientconnect.NormalizeID(clientID) != "" {
		s.clients.detailID = clientID
		s.clients.detailOpen = !s.clientsWideMasterDetail()
	}
	s.servicesTab = servicesTabClients
	s.navigateTo("services", "")
	s.probeClientsStatus(false)
}

func (s *viewState) runningServiceDockClients() ([]core.ClientStatus, bool) {
	if len(s.clients.statuses) == 0 {
		fallback := make([]core.ClientStatus, 0, len(runningServiceDockPriorityIDs))
		for _, id := range runningServiceDockPriorityIDs {
			name := strings.ToUpper(id[:1]) + id[1:]
			if conn, ok := clientconnect.Lookup(id); ok {
				name = cmp.Or(trim(conn.Meta().DisplayName), name)
			}
			fallback = append(fallback, core.ClientStatus{
				ClientID: id, DisplayName: name, Phase: clientconnect.PhaseNeedsConnect,
			})
		}
		return fallback, false
	}
	byID := make(map[string]core.ClientStatus, len(s.clients.statuses))
	for _, cs := range s.clients.statuses {
		if id := clientconnect.NormalizeID(cs.ClientID); id != "" {
			byID[id] = cs
		}
	}
	picked := make([]core.ClientStatus, 0, 4)
	seen := map[string]bool{}
	add := func(cs core.ClientStatus) {
		id := clientconnect.NormalizeID(cs.ClientID)
		if id == "" || seen[id] || len(picked) >= 4 {
			return
		}
		seen[id] = true
		picked = append(picked, cs)
	}
	for _, id := range runningServiceDockPriorityIDs {
		if cs, ok := byID[id]; ok && (cs.Installed || cs.Running) {
			add(cs)
		}
	}
	for _, cs := range s.clients.statuses {
		if cs.Installed || cs.Running {
			add(cs)
		}
	}
	for _, id := range runningServiceDockPriorityIDs {
		if cs, ok := byID[id]; ok {
			add(cs)
		}
	}
	for _, cs := range s.clients.statuses {
		add(cs)
	}
	return picked, true
}

func (s *viewState) renderRunningServiceClientsDock(innerR float32) {
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	gw := s.gatewayStatusSnapshot()
	routes := gw.Routes
	items, isLive := s.runningServiceDockClients()
	connectedCount := pick(isLive, s.connectedClientsCount(), 0)

	ui.Column().Key("svc-running-clients-dock").Style(svcFill0, sy.Gap(g.Tight)).Children(func() {
		cardDivider()
		hWrapCenter(g.Tight, func() {
			hCenter(g.Atomic, func() {
				svgGlyph(remixicon.Link, 14, c.AccentFg)
				ui.Text(tr("services.card.clients_dock.title")).Style(sy.FontSize(ty.Body), sy.FontWeight(600), sy.TextColor(c.FgPrimary), svc1L)
				smBadge(core.LocalGatewayCurrentModel, design.StateNeutral, badgeOutline)
				callIf(connectedCount > 0, func() {
					smBadge(trf("services.clients.connected_count", "count", connectedCount), design.StateSuccess, badgeSoft)
				})
			}).Style(svcGrow0)
			sizedButton(design.ButtonLink, design.SizeSM, tr("services.card.clients_dock.manage_all")).
				Key("svc-clients-dock-manage").
				Style(svcNoShr).
				OnClick(s.act(s.startClientsConnect))
		}).Style(svcFill0)

		gridHost := ui.Box().Key("svc-clients-dock-grid-host").Style(svcFill0)
		cols := pick(compactForWidth(containerWidth(gridHost, estimatedContentWidth()), 420), 1, 2)
		gridHost.Children(func() {
			gridCols(cols, g.Tight).Key("svc-clients-dock-grid").Children(func() {
				for _, cs := range items {
					s.renderRunningServiceDockTile(cs, isLive, gw, routes, innerR)
				}
			})
		})
	})
}

func (s *viewState) renderRunningServiceDockTile(cs core.ClientStatus, isLive bool, gw core.GatewayStatus, routes []core.GatewayRoute, innerR float32) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	name := clientDisplayName(cs)
	connected := isLive && clientIsConnected(cs, routes)
	statusText := tr(pick(isLive, clientPhaseBadgeKey(cs, routes), "services.card.clients_dock.detecting"))
	statusKind := pick(isLive, clientStateKind(cs, routes), design.StateNeutral)
	iconColor := pick(!isLive || cs.Installed || cs.Running, c.FgPrimary, c.FgTertiary)

	tileBg := pick(connected, c.Success.SubtleBg, c.Sunken)
	tileHoverBg := pick(connected, c.Success.SubtleBg, c.SurfaceHover)
	tileBdr := pick(connected, c.Success.Border, c.BorderSubtle)
	ui.Row().Key("svc-dock-client-"+cs.ClientID).Style(
		svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight),
		sy.Padding(in.NestedY, in.NestedX),
		sy.Radius(min(innerR, t.Radius.Control)),
		sy.Background(tileBg),
		border1(tileBdr),
		sy.Hover(sy.Background(tileHoverBg), sy.BorderColor(pick(connected, c.Success.Solid, c.BorderDefault))),
		design.ButtonTransition(false),
	).Children(func() {
		openBtn := ui.ButtonBase().Key("svc-dock-open-"+cs.ClientID).
			FocusRing(true).FocusRingOffset(-2).Role(ui.RoleButton).Label(trf("services.clients.action.details_for", "client", name)).
			Style(svcGrow0, sy.Align(sy.Center), sy.Gap(g.Tight), sy.Radius(t.Radius.XS),
				sy.Background(sy.Transparent), sy.Cursor(sy.CursorPointer),
				design.ButtonTransition(false)).
			OnClick(s.act(func() { s.openClientDetailInClientsTab(cs.ClientID) }))
		guardElementPress(openBtn)
		openBtn.Children(func() {
			renderClientBrandIcon(cs.ClientID, 18, iconColor)
			vGrow(g.Atomic, func() {
				ui.Text(name).Style(sy.FontSize(ty.Body), sy.FontWeight(600), sy.TextColor(pick(!isLive || cs.Installed || cs.Running, c.FgPrimary, c.FgSecondary)), svcOneLine).TruncateMiddle()
				ui.Row().Style(svcFill0, sy.Align(sy.Center), sy.Justify(sy.Start)).Children(func() {
					smBadge(statusText, statusKind, badgeSoft)
				})
			}).Style(sy.Align(sy.Start))
		})
		s.renderRunningServiceDockAction(cs, isLive, connected, gw, routes)
	})
}

func (s *viewState) renderRunningServiceDockAction(cs core.ClientStatus, isLive, connected bool, gw core.GatewayStatus, routes []core.GatewayRoute) {
	name := clientDisplayName(cs)
	if !isLive {
		sizedButton(design.ButtonOutline, design.SizeSM, tr("services.card.clients_dock.details")).
			Key("svc-dock-act-" + cs.ClientID).Style(svcNoShr).
			Label(trf("services.card.clients_dock.connect_for", "client", name)).
			OnClick(s.act(func() { s.openClientDetailInClientsTab(cs.ClientID) }))
		return
	}
	cl := &s.clients
	busy := cl.busyFor(cs.ClientID)
	applying := sameClientID(cl.applyingID, cs.ClientID)
	restoring := sameClientID(cl.restoringID, cs.ClientID)
	launching := sameClientID(cl.launchingID, cs.ClientID)
	compactAction := func(variant design.ButtonVariant, label, aria string, isBusy bool, onClick func()) {
		btn := pick(isBusy, func() ui.Element { return busyHoldButton(variant, label, true) }, func() ui.Element { return sizedButton(variant, design.SizeSM, label) })()
		btn.Key("svc-dock-act-" + cs.ClientID).Style(svcNoShr).Label(aria).Disabled(busy || cl.detecting).OnClick(onClick)
	}

	if mst, isMagpie := magpieStatusFromClient(cs); isMagpie {
		phase := magpiePhaseOf(mst, routes)
		switch phase {
		case magpieConnect:
			compactAction(design.ButtonSecondary, tr("services.clients.row.connect"), trf("services.card.clients_dock.connect_for", "client", name), false, func() { s.clients.selectedModel = ""; s.launchClientFromUI(cs) })
		case magpieUpdate:
			compactAction(design.ButtonSecondary, tr("services.clients.row.update"), tr("services.magpie.action.update"), false, func() { s.clients.selectedModel = ""; s.launchClientFromUI(cs) })
		case magpiePluginDisabled, magpiePluginSignIn:
			compactAction(design.ButtonOutline, tr("services.clients.row.open_plugin"), tr("services.magpie.action.open_plugin"), false, func() { s.launchClientFromUI(cs) })
		case magpieMissing:
			if dlURL := clientWebsiteURL(cs); dlURL != "" {
				compactAction(design.ButtonOutline, tr("services.clients.row.download"), trf("services.clients.action.download", "client", name), false, func() { s.openClientURL(cs, dlURL) })
			}
		default:
			if cs.CanLaunch || len(mst.LaunchCommand) > 0 || len(cs.PrimaryAction.LaunchCommand) > 0 {
				compactAction(design.ButtonOutline, tr("services.clients.row.open"), tr("services.magpie.action.open"), launching, s.act(func() { s.launchClientFromUI(cs) }))
			}
		}
		return
	}

	if !cs.Installed && !cs.Running {
		if dlURL := clientWebsiteURL(cs); dlURL != "" {
			compactAction(design.ButtonOutline, tr("services.clients.row.download"), trf("services.clients.action.download", "client", name), false, func() { s.openClientURL(cs, dlURL) })
			return
		}
		compactAction(design.ButtonOutline, tr("services.card.clients_dock.details"), trf("services.clients.action.details_for", "client", name), false, s.act(func() { s.openClientDetailInClientsTab(cs.ClientID) }))
		return
	}

	if connected {
		if cs.CanRestore {
			compactAction(design.ButtonOutline, tr("services.card.clients_dock.disconnect"), trf("services.card.clients_dock.disconnect_for", "client", name), restoring, s.act(func() { s.restoreClientFromUI(cs) }))
			return
		}
		if cs.CanLaunch {
			compactAction(design.ButtonOutline, tr("services.clients.row.launch"), trf("services.clients.action.launch", "client", name), launching, s.act(func() { s.clients.selectedModel = ""; s.launchClientFromUI(cs) }))
			return
		}
		return
	}

	if !gw.Running {
		return
	}
	if cs.CanConfigure {
		lbl := tr(pick(cs.Phase == clientconnect.PhaseNeedsUpdate, "services.clients.row.update", "services.clients.row.connect"))
		compactAction(design.ButtonSecondary, lbl, trf("services.card.clients_dock.connect_for", "client", name), applying, s.act(func() {
			s.clients.selectedModel = ""
			s.configureClientFromUI(cs)
		}))
		return
	}
	if cs.CanLaunch {
		compactAction(design.ButtonSecondary, tr("services.clients.row.launch"), trf("services.card.clients_dock.connect_for", "client", name), launching, s.act(func() {
			s.clients.selectedModel = ""
			s.launchClientFromUI(cs)
		}))
		return
	}
	compactAction(design.ButtonOutline, tr("services.card.clients_dock.details"), trf("services.clients.action.details_for", "client", name), false, s.act(func() { s.openClientDetailInClientsTab(cs.ClientID) }))
}
