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

const (
	dockMaxVisibleClients = 8
	dockMinFallbackCount  = 4
)

func (s *viewState) runningServiceDockClients() ([]core.ClientStatus, bool, int) {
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
		return fallback, false, 0
	}
	byID := make(map[string]core.ClientStatus, len(s.clients.statuses))
	installedTotal := 0
	for _, cs := range s.clients.statuses {
		if id := clientconnect.NormalizeID(cs.ClientID); id != "" {
			byID[id] = cs
			if cs.Installed || cs.Running {
				installedTotal++
			}
		}
	}
	picked := make([]core.ClientStatus, 0, dockMaxVisibleClients)
	seen := map[string]bool{}
	add := func(cs core.ClientStatus, capLimit int) {
		id := clientconnect.NormalizeID(cs.ClientID)
		if id == "" || seen[id] || len(picked) >= capLimit {
			return
		}
		seen[id] = true
		picked = append(picked, cs)
	}
	for _, id := range runningServiceDockPriorityIDs {
		if cs, ok := byID[id]; ok && (cs.Installed || cs.Running) {
			add(cs, dockMaxVisibleClients)
		}
	}
	for _, cs := range s.clients.statuses {
		if cs.Installed || cs.Running {
			add(cs, dockMaxVisibleClients)
		}
	}
	if len(picked) < dockMinFallbackCount {
		for _, id := range runningServiceDockPriorityIDs {
			if cs, ok := byID[id]; ok {
				add(cs, dockMinFallbackCount)
			}
		}
		for _, cs := range s.clients.statuses {
			add(cs, dockMinFallbackCount)
		}
	}
	overflow := max(0, installedTotal-len(picked))
	return picked, true, overflow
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
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	gw := s.gatewayStatusSnapshot()
	routes := gw.Routes
	items, isLive, overflow := s.runningServiceDockClients()
	connectedCount := pick(isLive, s.connectedClientsCount(), 0)

	ui.Column().Key("svc-running-clients-dock").Style(svcFill0, sy.Gap(g.Tight)).Children(func() {
		cardDivider()
		hWrapCenter(g.Tight, func() {
			hWrapCenter(3, func() {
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

		ui.Row().Key("svc-clients-dock-grid").Style(svcFill0, sy.Wrap(true), sy.Align(sy.Center), sy.Gap(in.MicroY+2)).Children(func() {
			for _, cs := range items {
				s.renderRunningServiceDockTile(cs, isLive, gw, routes, innerR)
			}
			callIf(overflow > 0, func() {
				s.renderRunningServiceDockMoreChip(overflow, innerR)
			})
		})
	})
}

func (s *viewState) renderRunningServiceDockMoreChip(overflow int, innerR float32) {
	t := design.TokensOf()
	c, in, ty := t.Color, t.Space.Inset, t.Type
	m := design.TactileButtonMetricsFor(design.SizeSM)
	lbl := trf("services.card.clients_dock.more_count", "count", overflow)
	chipR := min(innerR, t.Radius.Control)
	btn := ui.ButtonBase().Key("svc-dock-more").
		FocusRing(true).FocusRingOffset(-2).Role(ui.RoleButton).Label(lbl).
		Style(
			svcNoShr, sy.Align(sy.Center), sy.Gap(t.Space.Rel.Atomic),
			sy.MinHeight(m.Height+in.ControlY*2),
			sy.Padding(in.ControlY, in.ControlCompact+2),
			sy.Radius(chipR), sy.Background(c.Canvas), border1(c.BorderDefault),
			sy.Hover(sy.Background(c.SurfaceHover), sy.BorderColor(c.BorderStrong)),
			sy.Pressed(sy.Background(c.SurfacePressed)),
			sy.Cursor(sy.CursorPointer), design.ButtonTransition(false),
		).
		OnClick(s.act(s.startClientsConnect))
	design.Tooltip(btn, tr("services.card.clients_dock.manage_all"))
	guardElementPress(btn)
	btn.Children(func() {
		ui.Text(lbl).Style(sy.FontSize(ty.Caption), sy.FontWeight(600), sy.TextColor(c.FgSecondary), svc1L)
		svgGlyph(remixicon.ArrowRight, 12, c.FgTertiary)
	})
}

func (s *viewState) renderRunningServiceDockTile(cs core.ClientStatus, isLive bool, gw core.GatewayStatus, routes []core.GatewayRoute, innerR float32) {
	t := design.TokensOf()
	in, c, ty := t.Space.Inset, t.Color, t.Type
	dark := ui.Current().Theme().Dark
	name := clientDisplayName(cs)
	installed := !isLive || cs.Installed || cs.Running
	connected := isLive && clientIsConnected(cs, routes)
	statusText := tr(pick(isLive, clientPhaseBadgeKey(cs, routes), "services.card.clients_dock.detecting"))
	statusKind := pick(isLive, clientStateKind(cs, routes), design.StateNeutral)
	dotCol := pick(isLive && !installed, c.BorderStrong, design.StateScale(statusKind).Solid)
	tint := pick(installed, c.FgPrimary, c.FgTertiary)

	tileBg := pick(connected, c.Success.SubtleBg, pick(installed, pick(dark, c.Elevated, c.Surface), c.Canvas))
	tileBdr := pick(connected, c.Success.Border, pick(installed, c.BorderDefault, c.BorderSubtle))
	tileR := min(innerR, t.Radius.Control)

	ui.Row().Key("svc-dock-client-"+cs.ClientID).Style(
		svcNoShr, svcMax100, sy.Align(sy.Center), sy.Gap(in.MicroY+2),
		sy.Padding(in.ControlY, in.ControlY, in.ControlY, in.ControlCompact),
		sy.Radius(tileR),
		sy.Background(tileBg),
		border1(tileBdr),
	).Children(func() {
		infoRow := ui.Row().Key("svc-dock-info-"+cs.ClientID).Style(
			svcNoShr, sy.Align(sy.Center), sy.Gap(in.MicroY+1),
			styleIf(!installed, sy.Opacity(0.65)),
		)
		design.Tooltip(infoRow, name+" · "+statusText)
		infoRow.Children(func() {
			renderClientBrandIcon(cs.ClientID, 15, tint)
			ui.Text(name).Style(sy.FontSize(ty.Caption), sy.FontWeight(pick(installed, 600, 500)), sy.TextColor(pick(installed, c.FgPrimary, c.FgSecondary)), svc1L)
			colorDot(6, dotCol)
		})
		hShrink(2, func() {
			s.renderRunningServiceDockAction(cs, isLive, connected, gw, routes)
			s.renderRunningServiceDockDetailButton(cs, name)
		})
	})
}

func (s *viewState) renderRunningServiceDockDetailButton(cs core.ClientStatus, name string) {
	dark := ui.Current().Theme().Dark
	m := design.TactileButtonMetricsFor(design.SizeSM)
	vt := design.TactileGhostTokens(dark)
	aria := trf("services.clients.action.details_for", "client", name)
	tip := trf("services.card.clients_dock.open_in_tab", "client", name)
	detailBtn := ui.ButtonBase().Key("svc-dock-detail-"+cs.ClientID).
		FocusRing(true).FocusRingOffset(-2).Role(ui.RoleButton).Label(aria).
		Style(svcNoShr, sy.AlignSelf(sy.Center), centerXY,
			sy.Width(20), sy.Height(m.Height), sy.Radius(m.Radius),
			sy.Cursor(sy.CursorPointer)).
		OnClick(s.act(func() { s.openClientDetailInClientsTab(cs.ClientID) }))
	fg, _, _, _ := applyTactileButtonMaterial(detailBtn, vt, m)
	design.Tooltip(detailBtn, tip)
	guardElementPress(detailBtn)
	detailBtn.Children(func() {
		remixicon.IconWithHover(remixicon.ChevronRight, m.IconSize, fg, vt.Hover.Label, detailBtn)
	})
}

func dockCompactButton(variant design.ButtonVariant, side buttonIconSide, icon func() *ui.SVG, label string) ui.Element {
	in := design.TokensOf().Space.Inset
	m := design.TactileButtonMetricsFor(design.SizeSM)
	vt := design.TactileButtonTokensFor(variant, ui.Current().Theme().Dark)
	padL, padR := in.MicroY+2, in.MicroY+2
	if side == buttonIconLeading && icon != nil {
		padL = in.MicroY + 1
	} else if side == buttonIconTrailing && icon != nil {
		padR = in.MicroY + 1
	}
	b := ui.ButtonBase().FocusRing(true).FocusRingOffset(-2).Role(ui.RoleButton).Label(label).
		Style(svcNoShr, sy.AlignSelf(sy.Center), centerXY,
			sy.MinHeight(m.Height), sy.Padding(0, padR, 0, padL), sy.Radius(m.Radius),
			sy.Cursor(sy.CursorPointer), sy.Disabled(sy.Opacity(0.45)))
	fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
	b.Children(func() {
		rowOf(m.IconGap, func() {
			emitIf(side == buttonIconLeading && icon != nil, func() { remixicon.IconWithHover(icon, m.IconSize, fg, vt.Hover.Label, b) })
			ui.Text(label).Style(sy.FontSize(m.LabelSize), sy.FontWeight(600), svc1L)
			emitIf(side == buttonIconTrailing && icon != nil, func() { remixicon.IconWithHover(icon, m.IconSize, fg, vt.Hover.Label, b) })
		}, sy.MinWidth(0))
	})
	return b
}

func (s *viewState) renderRunningServiceDockAction(cs core.ClientStatus, isLive, connected bool, gw core.GatewayStatus, routes []core.GatewayRoute) {
	if !isLive {
		return
	}
	name := clientDisplayName(cs)
	centerAct := sy.Of(svcNoShr, sy.AlignSelf(sy.Center))
	cl := &s.clients
	busy := cl.busyFor(cs.ClientID)
	applying := sameClientID(cl.applyingID, cs.ClientID)
	restoring := sameClientID(cl.restoringID, cs.ClientID)
	launching := sameClientID(cl.launchingID, cs.ClientID)
	compactAction := func(variant design.ButtonVariant, icon func() *ui.SVG, label, aria string, isBusy bool, onClick func()) {
		var btn ui.Element
		if isBusy {
			btn = busyHoldButton(variant, label, true)
		} else {
			side := pick(icon != nil, buttonIconLeading, buttonIconNone)
			btn = dockCompactButton(variant, side, icon, label)
		}
		btn.Key("svc-dock-act-" + cs.ClientID).Style(centerAct).Label(aria).Disabled(busy || cl.detecting).OnClick(onClick)
		if aria != "" && !isBusy {
			design.Tooltip(btn, aria)
		}
	}
	outlineDownload := func(dlURL string) {
		aria := trf("services.clients.action.download", "client", name)
		btn := dockCompactButton(design.ButtonOutline, buttonIconTrailing, remixicon.ArrowUpRight, tr("services.clients.row.download")).
			Key("svc-dock-act-" + cs.ClientID).Style(centerAct).
			Label(aria).
			Disabled(busy || cl.detecting).
			OnClick(func() { s.openClientURL(cs, dlURL) })
		design.Tooltip(btn, aria)
	}

	if mst, isMagpie := magpieStatusFromClient(cs); isMagpie {
		phase := magpiePhaseOf(mst, routes)
		switch phase {
		case magpieConnect:
			compactAction(design.ButtonSecondary, nil, tr("services.clients.row.connect"), trf("services.card.clients_dock.connect_for", "client", name), false, func() { s.clients.selectedModel = ""; s.launchClientFromUI(cs) })
		case magpieUpdate:
			compactAction(design.ButtonSecondary, nil, tr("services.clients.row.update"), tr("services.magpie.action.update"), false, func() { s.clients.selectedModel = ""; s.launchClientFromUI(cs) })
		case magpiePluginDisabled, magpiePluginSignIn:
			compactAction(design.ButtonSecondary, remixicon.ExternalLink, tr("services.clients.row.open_plugin"), tr("services.magpie.action.open_plugin"), false, func() { s.launchClientFromUI(cs) })
		case magpieMissing:
			if dlURL := clientWebsiteURL(cs); dlURL != "" {
				outlineDownload(dlURL)
			}
		default:
			if cs.CanLaunch || len(mst.LaunchCommand) > 0 || len(cs.PrimaryAction.LaunchCommand) > 0 {
				compactAction(design.ButtonSecondary, remixicon.ExternalLink, tr("services.clients.row.open"), tr("services.magpie.action.open"), launching, s.act(func() { s.launchClientFromUI(cs) }))
			}
		}
		return
	}

	if !cs.Installed && !cs.Running {
		if dlURL := clientWebsiteURL(cs); dlURL != "" {
			outlineDownload(dlURL)
		}
		return
	}

	if connected {
		if cs.CanLaunch {
			compactAction(design.ButtonSecondary, remixicon.Play, tr("services.clients.row.launch"), trf("services.clients.action.launch", "client", name), launching, s.act(func() { s.clients.selectedModel = ""; s.launchClientFromUI(cs) }))
			return
		}
		if cs.CanRestore {
			compactAction(design.ButtonOutline, nil, tr("services.card.clients_dock.disconnect"), trf("services.card.clients_dock.disconnect_for", "client", name), restoring, s.act(func() { s.restoreClientFromUI(cs) }))
			return
		}
		return
	}

	if !gw.Running {
		return
	}
	if cs.CanConfigure {
		lbl := tr(pick(cs.Phase == clientconnect.PhaseNeedsUpdate, "services.clients.row.update", "services.clients.row.connect"))
		compactAction(design.ButtonSecondary, nil, lbl, trf("services.card.clients_dock.connect_for", "client", name), applying, s.act(func() {
			s.clients.selectedModel = ""
			s.configureClientFromUI(cs)
		}))
		return
	}
	if cs.CanLaunch {
		compactAction(design.ButtonSecondary, remixicon.Play, tr("services.clients.row.launch"), trf("services.card.clients_dock.connect_for", "client", name), launching, s.act(func() {
			s.clients.selectedModel = ""
			s.launchClientFromUI(cs)
		}))
	}
}
