package pages

import (
	"cmp"
	"slices"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

var runningServiceDockPriorityIDs = []string{"magpie", "codex", "dima", "pi"}

func (s *viewState) pageSupportsRunningClientsDock() bool {
	page := canonicalPageID(s.selected)
	return page == "services" || page == "overview"
}

func hasRunningManagedService(svcs []core.EngineState) bool {
	return slices.ContainsFunc(svcs, func(st core.EngineState) bool {
		return st.State == "running"
	})
}

func (s *viewState) overviewClientsDockVisible() bool {
	if canonicalPageID(s.selected) != "overview" || s.remoteView() {
		return false
	}
	return hasRunningManagedService(s.effectiveManagedServices()) ||
		hasRunningManagedService(core.LocalRuntimeServices(s.managedServices, s.engineState))
}

func runningServiceSignature(svcs []core.EngineState) string {
	var keys []string
	for _, st := range svcs {
		if st.State == "running" {
			keys = append(keys, serviceKey(st))
		}
	}
	slices.Sort(keys)
	return strings.Join(keys, "\x00")
}

func gatewayClientsSignature(gw core.GatewayStatus) string {
	cur := ""
	if gw.CurrentTarget != nil {
		cur = gw.CurrentTarget.TargetKey
	}
	return svcFmt("%t|%s|%d|%s", gw.Running, cur, len(gw.Routes), trim(gw.BaseURL))
}

func (s *viewState) shouldRefreshClientsAfterServiceChange(prevSvcs, nextSvcs []core.EngineState, prevGW, nextGW core.GatewayStatus) bool {
	if canonicalPageID(s.selected) != "services" && !s.overviewClientsDockVisible() {
		return false
	}
	if !s.clients.checked {
		return true
	}
	return runningServiceSignature(prevSvcs) != runningServiceSignature(nextSvcs) ||
		gatewayClientsSignature(prevGW) != gatewayClientsSignature(nextGW)
}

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

func clientIconTile(clientID string, boxSz, iconSz, rad float32, installed, connected bool) {
	t := design.TokensOf()
	c, dark := t.Color, ui.Current().Theme().Dark
	bg := pick(connected, pick(dark, c.Elevated, c.Surface), pick(dark, pick(installed, c.SurfaceHover, c.Surface), pick(installed, c.Canvas, c.Surface)))
	bdr := pick(connected, c.Success.Border, c.BorderSubtle)
	tint := pick(installed, c.FgPrimary, c.FgTertiary)
	centeredSlot(boxSz, boxSz, func() {
		renderClientBrandIcon(clientID, iconSz, tint)
	}).Style(sy.Radius(rad), sy.Background(bg), border1(bdr), styleIf(!installed, sy.Opacity(0.58)))
}

func clientInlineDotStatus(label string, kind design.StateKind, muted bool) {
	t := design.TokensOf()
	c, sc := t.Color, design.StateScale(kind)
	dotCol := pick(muted, c.BorderStrong, sc.Solid)
	txtCol := pick(muted, c.FgTertiary, pick(kind == design.StateSuccess || kind == design.StateDanger || kind == design.StateWarning, sc.Fg, c.FgSecondary))
	hCenter(t.Space.Rel.Atomic, func() {
		colorDot(6, dotCol)
		ui.Text(label).Style(sy.FontSize(t.Type.Caption), sy.FontWeight(pick(kind == design.StateSuccess, 500, 400)), sy.TextColor(txtCol), svc1L)
	})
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
			hWrapCenter(g.Atomic, func() {
				svgGlyph(remixicon.Link, 13, c.FgSecondary)
				ui.Text(tr("services.card.clients_dock.title")).Style(sy.FontSize(ty.Caption), sy.FontWeight(600), sy.TextColor(c.FgPrimary), svc1L, svcNoShr)
				ui.Text("·").Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgTertiary), svc1L, svcNoShr)
				ui.Text(core.LocalGatewayCurrentModel).Style(sy.FontSize(ty.ShellLabel), sy.Font("monospace"), sy.TextColor(c.FgTertiary), svc1L, svcNoShr)
				callIf(connectedCount > 0, func() {
					ui.Text("·").Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgTertiary), svc1L, svcNoShr)
					clientInlineDotStatus(trf("services.clients.connected_count", "count", connectedCount), design.StateSuccess, false)
				})
			}).Style(svcMax100)
			hWrapCenter(g.Tight, func() {
				s.renderClientsDockTerminalSelect()
				sizedButton(design.ButtonLink, design.SizeSM, tr("services.card.clients_dock.manage_all")).
					Key("svc-clients-dock-manage").
					Style(svcNoShr, sy.AlignSelf(sy.Center)).
					OnClick(s.act(s.startClientsConnect))
			}).Style(svcMax100)
		}).Style(svcFill0, sy.Justify(sy.SpaceBetween), sy.PaddingTop(g.Atomic))

		if r, ok := s.activeClientGatewayRoute(routes); ok {
			s.renderAgentRouteWarningBar("svc-clients-dock-agent-warn", r)
		}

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
	dark := ui.Current().Theme().Dark
	name := clientDisplayName(cs)
	installed := !isLive || cs.Installed || cs.Running
	connected := isLive && clientIsConnected(cs, routes)
	statusText := tr(pick(isLive, clientPhaseBadgeKey(cs, routes), "services.card.clients_dock.detecting"))
	statusKind := pick(isLive, clientStateKind(cs, routes), design.StateNeutral)

	tileBg := pick(connected, c.Success.SubtleBg, pick(installed, pick(dark, c.Elevated, c.Surface), c.Canvas))
	tileHoverBg := pick(connected, c.Success.SubtleBg, pick(installed, pick(dark, c.SurfaceHover, c.Canvas), c.Surface))
	tileBdr := pick(connected, c.Success.Border, pick(installed, c.BorderDefault, c.BorderSubtle))
	tileHoverBdr := pick(connected, c.Success.Solid, pick(installed, c.BorderStrong, c.BorderDefault))
	tileR := min(innerR, t.Radius.Control)
	iconR := design.ConcentricRadius(tileR, in.ControlY)

	ui.Row().Key("svc-dock-client-"+cs.ClientID).Style(
		svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight),
		sy.Padding(in.ControlCompact, in.NestedX),
		sy.Radius(tileR),
		sy.Background(tileBg),
		border1(tileBdr),
		sy.Hover(sy.Background(tileHoverBg), sy.BorderColor(tileHoverBdr)),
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
			clientIconTile(cs.ClientID, 32, 18, iconR, installed, connected)
			vGrow(g.Atomic, func() {
				ui.Text(name).Style(sy.FontSize(ty.Body), sy.FontWeight(pick(installed, 600, 500)), sy.TextColor(pick(installed, c.FgPrimary, c.FgSecondary)), svcOneLine).TruncateMiddle()
				clientInlineDotStatus(statusText, statusKind, isLive && !installed)
			}).Style(sy.Align(sy.Start))
		})
		s.renderRunningServiceDockAction(cs, isLive, connected, gw, routes)
	})
}

func (s *viewState) renderRunningServiceDockAction(cs core.ClientStatus, isLive, connected bool, gw core.GatewayStatus, routes []core.GatewayRoute) {
	name := clientDisplayName(cs)
	centerAct := sy.Of(svcNoShr, sy.AlignSelf(sy.Center))
	if !isLive {
		sizedButton(design.ButtonGhost, design.SizeSM, tr("services.card.clients_dock.details")).
			Key("svc-dock-act-" + cs.ClientID).Style(centerAct).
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
		btn.Key("svc-dock-act-" + cs.ClientID).Style(centerAct).Label(aria).Disabled(busy || cl.detecting).OnClick(onClick)
	}
	ghostDownload := func(dlURL string) {
		sizedIconLabelButton(design.ButtonGhost, design.SizeSM, buttonIconTrailing, remixicon.ArrowUpRight, tr("services.clients.row.download")).
			Key("svc-dock-act-" + cs.ClientID).Style(centerAct).
			Label(trf("services.clients.action.download", "client", name)).
			Disabled(busy || cl.detecting).
			OnClick(func() { s.openClientURL(cs, dlURL) })
	}

	if mst, isMagpie := magpieStatusFromClient(cs); isMagpie {
		phase := magpiePhaseOf(mst, routes)
		switch phase {
		case magpieConnect:
			compactAction(design.ButtonSecondary, tr("services.clients.row.connect"), trf("services.card.clients_dock.connect_for", "client", name), false, func() { s.clients.selectedModel = ""; s.launchClientFromUI(cs) })
		case magpieUpdate:
			compactAction(design.ButtonSecondary, tr("services.clients.row.update"), tr("services.magpie.action.update"), false, func() { s.clients.selectedModel = ""; s.launchClientFromUI(cs) })
		case magpiePluginDisabled, magpiePluginSignIn:
			compactAction(design.ButtonGhost, tr("services.clients.row.open_plugin"), tr("services.magpie.action.open_plugin"), false, func() { s.launchClientFromUI(cs) })
		case magpieMissing:
			if dlURL := clientWebsiteURL(cs); dlURL != "" {
				ghostDownload(dlURL)
			}
		default:
			if cs.CanLaunch || len(mst.LaunchCommand) > 0 || len(cs.PrimaryAction.LaunchCommand) > 0 {
				compactAction(design.ButtonGhost, tr("services.clients.row.open"), tr("services.magpie.action.open"), launching, s.act(func() { s.launchClientFromUI(cs) }))
			}
		}
		return
	}

	if !cs.Installed && !cs.Running {
		if dlURL := clientWebsiteURL(cs); dlURL != "" {
			ghostDownload(dlURL)
			return
		}
		compactAction(design.ButtonGhost, tr("services.card.clients_dock.details"), trf("services.clients.action.details_for", "client", name), false, s.act(func() { s.openClientDetailInClientsTab(cs.ClientID) }))
		return
	}

	if connected {
		if cs.CanRestore {
			compactAction(design.ButtonGhost, tr("services.card.clients_dock.disconnect"), trf("services.card.clients_dock.disconnect_for", "client", name), restoring, s.act(func() { s.restoreClientFromUI(cs) }))
			return
		}
		if cs.CanLaunch {
			compactAction(design.ButtonGhost, tr("services.clients.row.launch"), trf("services.clients.action.launch", "client", name), launching, s.act(func() { s.clients.selectedModel = ""; s.launchClientFromUI(cs) }))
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
	compactAction(design.ButtonGhost, tr("services.card.clients_dock.details"), trf("services.clients.action.details_for", "client", name), false, s.act(func() { s.openClientDetailInClientsTab(cs.ClientID) }))
}
