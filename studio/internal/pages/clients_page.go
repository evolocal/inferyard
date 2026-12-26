package pages

import (
	"cmp"
	"net/url"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func hasLocalizedMessage(key string) bool {
	if trim(key) == "" {
		return false
	}
	loc := cmp.Or(l10n.LocaleForSetting(design.ContextLocale()), l10n.LanguageEn)
	return l10n.HasMessage(loc, key) || l10n.HasMessage(l10n.LanguageEn, key)
}

func formatClientVersion(clientID, raw string) string {
	v := trim(raw)
	if v == "" {
		return ""
	}
	// Strip leading binary/product token (e.g. "codex-cli 0.180.0", "dimcode 0.1.0-alpha.40")
	// when followed by a semantic version token.
	if parts := strings.Fields(v); len(parts) >= 2 {
		next := strings.TrimPrefix(strings.TrimPrefix(parts[1], "v"), "V")
		if len(next) > 0 && next[0] >= '0' && next[0] <= '9' {
			return strings.Join(parts[1:], " ")
		}
	}
	id := clientconnect.NormalizeID(clientID)
	if id == "" {
		return v
	}
	lower := strings.ToLower(v)
	for _, pfx := range []string{id + "-cli", id} {
		if strings.HasPrefix(lower, pfx) && len(v) > len(pfx) && (v[len(pfx)] == ' ' || v[len(pfx)] == '\t') {
			if rest := trim(v[len(pfx):]); rest != "" {
				return rest
			}
		}
	}
	return v
}

func clientShortDesc(cs core.ClientStatus) string {
	id := clientconnect.NormalizeID(cs.ClientID)
	key := "services.clients.desc." + id
	if id != "" && hasLocalizedMessage(key) {
		return tr(key)
	}
	if sum := trim(cs.Summary); sum != "" {
		return sum
	}
	if conn, ok := clientconnect.Lookup(id); ok {
		return trim(conn.Meta().Description)
	}
	return ""
}

func clientWebsiteURL(cs core.ClientStatus) string {
	if cs.PrimaryAction.Kind == clientconnect.ActionOpenURL {
		if raw := trim(cs.PrimaryAction.URL); strings.HasPrefix(strings.ToLower(raw), "https://") {
			return raw
		}
	}
	if conn, ok := clientconnect.Lookup(cs.ClientID); ok {
		if raw := trim(conn.Meta().WebsiteURL); raw != "" {
			return raw
		}
	}
	if isMagpieClient(cs) {
		return core.MagpieWebsiteURL
	}
	return ""
}

func gatewayHostPort(rawURL string) string {
	raw := trim(rawURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

func clientCopyIconBtn(key, label string, onCopy func()) ui.Element {
	t := design.TokensOf()
	return iconButton(remixicon.Copy, label, design.IconButtonCompact).
		Key(key).Style(svcNoShr, sy.Width(t.Control.XS), sy.Height(t.Control.XS), sy.Padding(0)).
		OnClick(onCopy)
}

func clientActionBtn(variant design.ButtonVariant, icon func() *ui.SVG, visibleLabel, accessibleLabel string, busy bool) ui.Element {
	if busy {
		b := busyHoldButton(variant, visibleLabel, true)
		if accessibleLabel != "" {
			b.Label(accessibleLabel)
		}
		return b
	}
	var b ui.Element
	if icon != nil {
		b = leadingIconButton(variant, icon, visibleLabel)
	} else {
		b = sizedButton(variant, design.SizeMD, visibleLabel)
	}
	if accessibleLabel != "" {
		b.Label(accessibleLabel)
	}
	return b
}

func (s *viewState) clientsWideMasterDetail() bool {
	return !compactForWidth(estimatedContentWidth(), layoutBreakWorkbench)
}

func (s *viewState) selectedWideInspectorClient() (core.ClientStatus, bool) {
	if cs, ok := s.detailClientStatus(); ok {
		return cs, true
	}
	for _, cs := range s.clients.statuses {
		if cs.Installed || cs.Running {
			return cs, true
		}
	}
	if len(s.clients.statuses) > 0 {
		return s.clients.statuses[0], true
	}
	return core.ClientStatus{}, false
}

func (s *viewState) clientsPageView() {
	t := design.TokensOf()
	g, c := t.Space.Rel, t.Color
	gw := s.gatewayStatusSnapshot()

	centeredCanvas(layoutMaxWorkbench, func() {
		vStack(g.Section, func() {
			s.renderClientsModelGatewayBar(gw)
			if !gw.Running && trim(gw.Error) != "" {
				compactNotice(design.StateWarning, trim(gw.Error))
			}

			if len(s.clients.statuses) == 0 {
				cardColumn(g.Tight, func() {
					if s.clients.detecting {
						hCenter(g.Tight, func() {
							design.DotLoader(dots.PatternOrbit, 16, c.Active.Solid, "")
							ui.Text(tr("services.clients.loading")).Style(sy.FontSize(t.Type.Body), sy.TextColor(c.FgSecondary))
						}).Key("clients-loading").Style(sy.Padding(t.Space.Inset.NestedY, 0))
						return
					}
					prettyText(tr("services.clients.empty")).Key("clients-empty").Style(sy.FontSize(t.Type.Body), sy.TextColor(c.FgSecondary), sy.Padding(t.Space.Inset.NestedY, 0))
				})
				return
			}

			var installed, available []core.ClientStatus
			for _, cs := range s.clients.statuses {
				if cs.Installed || cs.Running {
					installed = append(installed, cs)
				} else {
					available = append(available, cs)
				}
			}

			masterCol := func() {
				vStack(g.Section, func() {
					if len(installed) > 0 {
						groupedSection(tr("services.clients.section.installed"), nil, func() {
							ui.Column().Key("clients-installed-list").Style(svcFill0, sy.Gap(g.Atomic)).Children(func() {
								for i, item := range installed {
									if i > 0 && !s.isClientRowSelected(installed[i-1].ClientID) && !s.isClientRowSelected(item.ClientID) {
										cardDivider()
									}
									s.renderInstalledClientRow(item, gw)
								}
							})
						})
					}

					if len(available) > 0 {
						groupedSection(tr("services.clients.section.available"), nil, func() {
							ui.Column().Key("clients-available-list").Style(svcFill0, sy.Gap(g.Atomic)).Children(func() {
								for i, item := range available {
									if i > 0 && !s.isClientRowSelected(available[i-1].ClientID) && !s.isClientRowSelected(item.ClientID) {
										cardDivider()
									}
									s.renderAvailableClientRow(item)
								}
							})
						})
					}
				})
			}

			if s.clientsWideMasterDetail() {
				selClient, hasSel := s.selectedWideInspectorClient()
				layoutWorkbench(masterCol, func() {
					s.renderClientInlineInspector(selClient, hasSel, gw)
				})
				return
			}
			masterCol()
		})
	})
}

func (s *viewState) renderClientsModelGatewayBar(gw core.GatewayStatus) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	routes := gw.Routes
	if s.clients.selectedModel != "" && s.effectiveClientModel(routes) == "" {
		s.clients.selectedModel = ""
	}

	bar := design.ApplyMaterial(
		ui.Row().Key("clients-model-gateway-bar").Style(
			svcFill0, sy.Wrap(true), sy.Align(sy.Center),
			sy.Gap(g.Group), sy.Padding(in.NestedY, in.Surface),
		),
		design.MaterialCard,
	)
	bar.Children(func() {
		// Left: model picker or idle status + Start Model shortcut.
		ui.Row().Key("clients-model-bar-left").Style(svcGrow0, sy.MinWidth(220), sy.Align(sy.Center), sy.Gap(g.Tight)).Children(func() {
			if len(routes) > 0 {
				ui.Text(tr("services.clients.model.label")).Style(sy.FontSize(ty.Caption), sy.FontWeight(500), sy.TextColor(c.FgSecondary), svcNoShr, svc1L)
				ui.Box().Style(sy.Grow(1), sy.MinWidth(180), sy.MaxWidth(360)).Children(func() {
					renderStudioSelect(studioSelectSpec[string]{
						Key:       "clients-model-select",
						Name:      tr("services.clients.model.label"),
						Selected:  &s.clients.selectedModel,
						Options:   s.clientModelOptions(routes),
						MinPopupW: 240,
					})
				})
				return
			}
			ui.Text(tr("services.clients.model.none_running")).Key("clients-no-model-label").Style(sy.FontSize(ty.Body), sy.TextColor(c.FgSecondary), svc1L)
		})

		// Right: compact local gateway status badge + copy URL icon.
		ui.Row().Key("clients-gateway-bar-right").Style(svcNoShr, sy.Align(sy.Center), sy.Gap(g.Tight)).Children(func() {
			if gw.Running {
				hostPort := cmp.Or(gatewayHostPort(gw.BaseURL), trim(gw.BaseURL))
				hCenter(g.Atomic, func() {
					colorDot(6, c.Success.Solid)
					gwTxt := ui.Text(hostPort).Key("clients-gateway-host").Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary), sy.Font("monospace"), svcTNum, svc1L)
					if trim(gw.BaseURL) != "" {
						design.Tooltip(gwTxt, trim(gw.BaseURL))
					}
				})
				if trim(gw.BaseURL) != "" {
					clientCopyIconBtn("clients-bar-copy-gw", tr("services.clients.action.copy_gateway"), s.svcCp(gw.BaseURL, "services.clients.toast.gateway_copied"))
				}
				return
			}
			b := smBadge(tr("services.clients.status.gateway_down"), design.StateWarning, badgeSoft)
			design.Tooltip(b, cmp.Or(trim(gw.Error), tr("services.clients.text.gateway_down")))
		})
	})
}

func (s *viewState) isClientRowSelected(clientID string) bool {
	if s.clientsWideMasterDetail() {
		if sel, ok := s.selectedWideInspectorClient(); ok {
			return sameClientID(sel.ClientID, clientID)
		}
	}
	return s.clients.detailOpen && sameClientID(s.clients.detailID, clientID)
}

func (s *viewState) renderInstalledClientRow(cs core.ClientStatus, gw core.GatewayStatus) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	routes := gw.Routes
	name := clientDisplayName(cs)
	ver := formatClientVersion(cs.ClientID, cs.Version)
	desc := clientShortDesc(cs)
	badgeText := tr(clientPhaseBadgeKey(cs, routes))
	kind := clientStateKind(cs, routes)
	hasErr := trim(s.clients.actionErr) != "" && sameClientID(s.clients.actionErrID, cs.ClientID)
	selected := s.isClientRowSelected(cs.ClientID)

	ui.Row().Key("client-row-"+cs.ClientID).Style(
		svcFill0, sy.Align(sy.Center), sy.Gap(g.Group),
		sy.Padding(in.ControlY, in.ControlCompact), sy.Radius(t.Radius.Control),
		pick(selected, sy.Background(c.SurfaceHover), sy.Background(sy.Transparent)),
	).Children(func() {
		// Left clickable area opens client detail drawer.
		rowBtn := ui.ButtonBase().Key("client-row-open-"+cs.ClientID).
			FocusRing(true).FocusRingOffset(-2).Role(ui.RoleButton).AccessSelected(selected).Label(name).
			Style(
				svcGrow0, sy.Align(sy.Center), sy.Gap(g.Group),
				sy.Padding(in.ControlY, in.ControlY), sy.Radius(t.Radius.SM),
				sy.Background(sy.Transparent),
				styleIf(!selected, sy.Hover(sy.Background(c.SurfaceHover)), sy.Pressed(sy.Background(c.SurfacePressed))),
				design.ButtonTransition(false),
			).OnClick(s.act(func() { s.openClientDetail(cs.ClientID) }))
		guardElementPress(rowBtn)
		rowBtn.Children(func() {
			renderClientBrandIcon(cs.ClientID, 20, c.FgPrimary)
			vGrow(g.Atomic, func() {
				hWrapCenter(g.Tight, func() {
					ui.Text(name).Style(sy.FontSize(ty.Body), sy.FontWeight(600), sy.TextColor(c.FgPrimary), svc1L)
					callIf(ver != "", func() { smBadge(ver, design.StateNeutral, badgeSoft) })
					smBadge(badgeText, kind, badgeSoft)
				})
				if desc != "" {
					descEl := ui.Text(desc).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary), svcFill0, svc1L)
					tooltipOnParentIfTruncated(rowBtn, descEl, desc, ty.Caption, 400)
				}
				if hasErr {
					ui.Text(trim(s.clients.actionErr)).Key("client-row-err-"+cs.ClientID).Style(sy.FontSize(ty.Caption), sy.TextColor(c.Danger.Fg), svcFill0)
				}
			})
		})

		// Right action button + details chevron.
		hShrink(g.Tight, func() {
			s.renderClientRowAction(cs, gw)
			iconButton(remixicon.ChevronRight, trf("services.clients.action.details_for", "client", name), design.IconButtonCompact).
				Key("client-row-detail-" + cs.ClientID).
				OnClick(s.act(func() { s.openClientDetail(cs.ClientID) }))
		})
	})
}

const clientRowActionMinW = float32(76)

func (s *viewState) renderClientRowAction(cs core.ClientStatus, gw core.GatewayStatus) {
	cl := &s.clients
	routes := gw.Routes
	name := clientDisplayName(cs)
	busy := cl.busyFor(cs.ClientID)
	launching := sameClientID(cl.launchingID, cs.ClientID)
	applying := sameClientID(cl.applyingID, cs.ClientID)

	if mst, isMagpie := magpieStatusFromClient(cs); isMagpie {
		phase := magpiePhaseOf(mst, routes)
		switch phase {
		case magpieConnect:
			clientActionBtn(design.ButtonSecondary, magpieBrandIcon, tr("services.clients.row.connect"), tr("services.magpie.action.connect"), false).
				Key("client-row-action-" + cs.ClientID).Style(sy.MinWidth(clientRowActionMinW)).OnClick(func() { s.launchClientFromUI(cs) })
		case magpieUpdate:
			clientActionBtn(design.ButtonSecondary, magpieBrandIcon, tr("services.clients.row.update"), tr("services.magpie.action.update"), false).
				Key("client-row-action-" + cs.ClientID).Style(sy.MinWidth(clientRowActionMinW)).OnClick(func() { s.launchClientFromUI(cs) })
		case magpiePluginDisabled, magpiePluginSignIn:
			clientActionBtn(design.ButtonSecondary, remixicon.ExternalLink, tr("services.clients.row.open_plugin"), tr("services.magpie.action.open_plugin"), false).
				Key("client-row-action-" + cs.ClientID).Style(sy.MinWidth(clientRowActionMinW)).OnClick(func() { s.launchClientFromUI(cs) })
		case magpieNoModel, magpieReady, magpiePluginReady, magpieNotRunning, magpieDisabled, magpiePluginStale:
			if cs.CanLaunch || len(mst.LaunchCommand) > 0 || len(cs.PrimaryAction.LaunchCommand) > 0 {
				clientActionBtn(design.ButtonSecondary, remixicon.ExternalLink, tr("services.clients.row.open"), tr("services.magpie.action.open"), launching).
					Key("client-row-action-" + cs.ClientID).Style(sy.MinWidth(clientRowActionMinW)).Disabled(busy || cl.detecting).OnClick(s.act(func() { s.launchClientFromUI(cs) }))
			}
		}
		return
	}

	if !gw.Running {
		return
	}

	if len(routes) > 0 && cs.CanLaunch {
		btn := clientActionBtn(design.ButtonSecondary, remixicon.Play, tr("services.clients.row.launch"), trf("services.clients.action.launch", "client", name), launching).
			Key("client-row-action-" + cs.ClientID).Style(sy.MinWidth(clientRowActionMinW)).Disabled(busy || cl.detecting).OnClick(s.act(func() { s.launchClientFromUI(cs) }))
		if !cs.Configured || cs.Phase == clientconnect.PhaseNeedsUpdate {
			design.Tooltip(btn, trf("services.clients.row.launch_auto_tip", "client", name))
		}
		return
	}

	if len(routes) == 0 {
		if cs.CanConfigure && (!cs.Configured || cs.Phase == clientconnect.PhaseNeedsUpdate) {
			rowKey := pick(cs.Phase == clientconnect.PhaseNeedsUpdate, "services.clients.row.update", "services.clients.row.configure")
			ariaKey := pick(cs.Phase == clientconnect.PhaseNeedsUpdate, "services.clients.action.update", "services.clients.action.configure")
			clientActionBtn(design.ButtonSecondary, nil, tr(rowKey), trf(ariaKey, "client", name), applying).
				Key("client-row-action-" + cs.ClientID).Style(sy.MinWidth(clientRowActionMinW)).Disabled(busy || cl.detecting).OnClick(s.act(func() { s.configureClientFromUI(cs) }))
			return
		}
		if cs.CanLaunch {
			design.WithDisabledTooltip(tr("services.clients.row.need_model_tip"), func() ui.Element {
				return clientActionBtn(design.ButtonOutline, remixicon.Play, tr("services.clients.row.launch"), trf("services.clients.action.launch", "client", name), false).
					Key("client-row-action-" + cs.ClientID).Style(sy.MinWidth(clientRowActionMinW)).Disabled(true)
			})
		}
		return
	}

	// Non-launchable CLI/external client with running routes.
	if cs.CanConfigure && (!cs.Configured || cs.Phase == clientconnect.PhaseNeedsUpdate) {
		rowKey := pick(cs.Phase == clientconnect.PhaseNeedsUpdate, "services.clients.row.update", "services.clients.row.configure")
		ariaKey := pick(cs.Phase == clientconnect.PhaseNeedsUpdate, "services.clients.action.update", "services.clients.action.configure")
		clientActionBtn(design.ButtonSecondary, nil, tr(rowKey), trf(ariaKey, "client", name), applying).
			Key("client-row-action-" + cs.ClientID).Style(sy.MinWidth(clientRowActionMinW)).Disabled(busy || cl.detecting).OnClick(s.act(func() { s.configureClientFromUI(cs) }))
		return
	}
	if snip := cmp.Or(trim(cs.PrimaryAction.Snippet), trim(cs.CommandSnippet)); snip != "" {
		clientActionBtn(design.ButtonOutline, remixicon.Copy, tr("services.clients.row.copy_command"), tr("services.clients.action.copy_command")+" · "+name, false).
			Key("client-row-action-" + cs.ClientID).Style(sy.MinWidth(clientRowActionMinW)).OnClick(s.svcCp(snip, "services.clients.toast.command_copied"))
	}
}

func (s *viewState) renderAvailableClientRow(cs core.ClientStatus) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	name := clientDisplayName(cs)
	desc := clientShortDesc(cs)
	downloadURL := clientWebsiteURL(cs)
	selected := s.isClientRowSelected(cs.ClientID)

	ui.Row().Key("client-row-"+cs.ClientID).Style(
		svcFill0, sy.Align(sy.Center), sy.Gap(g.Group),
		sy.Padding(in.ControlY, in.ControlCompact), sy.Radius(t.Radius.Control),
		pick(selected, sy.Background(c.SurfaceHover), sy.Background(sy.Transparent)),
	).Children(func() {
		rowBtn := ui.ButtonBase().Key("client-row-open-"+cs.ClientID).
			FocusRing(true).FocusRingOffset(-2).Role(ui.RoleButton).AccessSelected(selected).Label(name).
			Style(
				svcGrow0, sy.Align(sy.Center), sy.Gap(g.Group),
				sy.Padding(in.ControlY, in.ControlY), sy.Radius(t.Radius.SM),
				sy.Background(sy.Transparent),
				styleIf(!selected, sy.Hover(sy.Background(c.SurfaceHover)), sy.Pressed(sy.Background(c.SurfacePressed))),
				design.ButtonTransition(false),
			).OnClick(s.act(func() { s.openClientDetail(cs.ClientID) }))
		guardElementPress(rowBtn)
		rowBtn.Children(func() {
			renderClientBrandIcon(cs.ClientID, 20, c.FgTertiary)
			vGrow(g.Atomic, func() {
				hWrapCenter(g.Tight, func() {
					ui.Text(name).Style(sy.FontSize(ty.Body), sy.FontWeight(500), sy.TextColor(c.FgSecondary), svc1L)
					smBadge(tr("services.clients.status.missing"), design.StateNeutral, badgeSoft)
				})
				if desc != "" {
					descEl := ui.Text(desc).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgTertiary), svcFill0, svc1L)
					tooltipOnParentIfTruncated(rowBtn, descEl, desc, ty.Caption, 400)
				}
			})
		})

		hShrink(g.Tight, func() {
			if downloadURL != "" {
				trailingIconButton(design.ButtonOutline, tr("services.clients.row.download"), remixicon.ArrowUpRight).
					Key("client-row-download-" + cs.ClientID).
					Style(sy.MinWidth(clientRowActionMinW)).
					Label(trf("services.clients.action.download", "client", name)).
					OnClick(func() { s.openClientURL(cs, downloadURL) })
			}
			iconButton(remixicon.ChevronRight, trf("services.clients.action.details_for", "client", name), design.IconButtonCompact).
				Key("client-row-detail-" + cs.ClientID).
				OnClick(s.act(func() { s.openClientDetail(cs.ClientID) }))
		})
	})
}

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

	cardInsetWell(ui.Row().Key("svc-dock-client-"+cs.ClientID).Style(
		svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight),
		sy.Padding(in.NestedY, in.NestedX),
	)).Style(sy.Radius(min(innerR, t.Radius.Control))).Children(func() {
		openBtn := ui.ButtonBase().Key("svc-dock-open-"+cs.ClientID).
			FocusRing(true).FocusRingOffset(-2).Role(ui.RoleButton).Label(trf("services.clients.action.details_for", "client", name)).
			Style(svcGrow0, sy.Align(sy.Center), sy.Gap(g.Tight), sy.Padding(in.MicroY, in.MicroY), sy.Radius(t.Radius.XS),
				sy.Background(sy.Transparent), sy.Hover(sy.Background(c.SurfaceHover)), sy.Pressed(sy.Background(c.SurfacePressed)),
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
			Key("svc-dock-act-"+cs.ClientID).Style(svcNoShr).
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
