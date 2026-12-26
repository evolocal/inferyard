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
	if safeCurrentContext() != nil {
		w := max(float32(0), s.shellContentAreaWidth()-design.TokensOf().Space.Inset.Page*2)
		return !compactForWidth(w, layoutBreakWorkbench)
	}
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
			if r, ok := s.activeClientGatewayRoute(gw.Routes); ok {
				s.renderAgentRouteWarningBar("clients-page-agent-warn", r)
			}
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
						clientListSectionCard(tr("services.clients.section.installed"), "clients-installed-list", func() {
							for i, item := range installed {
								if i > 0 && !s.isClientRowSelected(installed[i-1].ClientID) && !s.isClientRowSelected(item.ClientID) {
									cardDivider()
								}
								s.renderInstalledClientRow(item, gw)
							}
						})
					}

					if len(available) > 0 {
						clientListSectionCard(tr("services.clients.section.available"), "clients-available-list", func() {
							for i, item := range available {
								if i > 0 && !s.isClientRowSelected(available[i-1].ClientID) && !s.isClientRowSelected(item.ClientID) {
									cardDivider()
								}
								s.renderAvailableClientRow(item)
							}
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
		ui.Row().Key("clients-model-bar-left").Style(svcGrow0, sy.MinWidth(pick(len(routes) > 0, float32(320), float32(140))), sy.Align(sy.Center), sy.Gap(g.Tight)).Children(func() {
			if len(routes) > 0 {
				ui.Text(tr("services.clients.model.label")).Style(sy.FontSize(ty.Caption), sy.FontWeight(500), sy.TextColor(c.FgSecondary), svcNoShr, svc1L)
				ui.Box().Style(sy.Grow(1), sy.MinWidth(160), sy.MaxWidth(440)).Children(func() {
					renderStudioSelect(studioSelectSpec[string]{
						Key:       "clients-model-select",
						Name:      tr("services.clients.model.label"),
						Selected:  &s.clients.selectedModel,
						Options:   s.clientModelOptions(routes),
						MinPopupW: 240,
					})
				})
				s.renderClientsBarAgentBadge(routes)
				return
			}
			ui.Text(tr("services.clients.model.none_running")).Key("clients-no-model-label").Style(sy.FontSize(ty.Body), sy.TextColor(c.FgSecondary), svc1L)
		})
		s.renderClientsBarTerminalSelect()
		ui.Row().Key("clients-gateway-bar-right").Style(svcNoShr, sy.Align(sy.Center), sy.Gap(g.Tight)).Children(func() {
			if gw.Running {
				hostPort := cmp.Or(gatewayHostPort(gw.BaseURL), trim(gw.BaseURL))
				dark := ui.Current().Theme().Dark
				ui.Row().Style(
					svcNoShr, sy.Align(sy.Center), sy.Gap(g.Tight), sy.MinHeight(t.Control.MD),
					sy.Padding(in.MicroY, in.ControlCompact, in.MicroY, in.NestedY),
					sy.Radius(t.Radius.Control),
					sy.Background(pick(dark, c.Elevated, c.Canvas)),
					border1(c.BorderSubtle),
				).Children(func() {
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
				})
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

func clientListSectionCard(title, listKey string, body func()) {
	t := design.TokensOf()
	g, in := t.Space.Rel, t.Space.Inset
	workbenchSection(g.Tight, title, nil, func() {
		design.ApplyMaterial(
			ui.Column().Key(listKey).Role(ui.RoleGroup).Label(title).Style(svcFill0, sy.Padding(in.ControlCompact), sy.Gap(g.Atomic)),
			design.MaterialCard,
		).Children(body)
	})
}

func (s *viewState) renderClientListRowShell(cs core.ClientStatus, installed, connected bool, body func(rowBtn ui.Element), action func()) {
	t := design.TokensOf()
	g, in, c := t.Space.Rel, t.Space.Inset, t.Color
	dark := ui.Current().Theme().Dark
	name := clientDisplayName(cs)
	selected := s.isClientRowSelected(cs.ClientID)
	rowR := design.ConcentricRadius(t.Radius.Surface, in.ControlCompact)
	selBg := pick(dark, c.Elevated, c.Canvas)
	selBdr := pick(dark, c.BorderStrong, c.BorderDefault)

	row := ui.Row().Key("client-row-"+cs.ClientID).Style(
		svcFill0, sy.Align(sy.Center), sy.Gap(g.Group),
		sy.Padding(in.NestedY, in.NestedX), sy.Radius(rowR),
		pick(selected, sy.Background(selBg), sy.Background(sy.Transparent)),
		border1(pick(selected, selBdr, sy.Transparent)),
		styleIf(!selected, sy.Hover(sy.Background(c.SurfaceHover))),
		design.ButtonTransition(false),
	)
	if selected {
		accent := c.Accent
		row.DrawOver(func(p *ui.Painter, r ui.Rect) {
			if r.H > 20 {
				p.Fill(ui.Rect{X: r.X + 4, Y: r.Y + 10, W: 2.5, H: r.H - 20}, accent, 1.25)
			}
		})
	}
	row.Children(func() {
		rowBtn := ui.ButtonBase().Key("client-row-open-"+cs.ClientID).
			FocusRing(true).FocusRingOffset(-2).Role(ui.RoleButton).AccessSelected(selected).Label(name).
			Style(svcGrow0, sy.Align(sy.Center), sy.Gap(g.Group), sy.Background(sy.Transparent), sy.Cursor(sy.CursorPointer)).
			OnClick(s.act(func() { s.openClientDetail(cs.ClientID) }))
		guardElementPress(rowBtn)
		rowBtn.Children(func() {
			clientIconTile(cs.ClientID, 36, 20, t.Radius.Control, installed, connected)
			body(rowBtn)
		})

		hShrink(g.Tight, func() {
			if action != nil {
				action()
			}
			chevBtn := ui.ButtonBase().Key("client-row-detail-"+cs.ClientID).
				FocusRing(true).FocusRingOffset(-2).Role(ui.RoleButton).
				Label(trf("services.clients.action.details_for", "client", name)).
				Style(
					svcNoShr, sy.AlignSelf(sy.Center), sy.Width(t.Control.SM), sy.Height(t.Control.SM), centerXY,
					sy.Radius(t.Radius.SM), sy.Background(sy.Transparent),
					sy.Hover(sy.Background(c.SurfaceHover)), sy.Pressed(sy.Background(c.SurfacePressed)),
					sy.Cursor(sy.CursorPointer), design.ButtonTransition(false),
				).OnClick(s.act(func() { s.openClientDetail(cs.ClientID) }))
			guardElementPress(chevBtn)
			chevBtn.Children(func() {
				svgGlyph(remixicon.ChevronRight, 14, pick(selected, c.AccentFg, c.FgTertiary))
			})
		})
	})
}

func (s *viewState) renderInstalledClientRow(cs core.ClientStatus, gw core.GatewayStatus) {
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	routes := gw.Routes
	name := clientDisplayName(cs)
	ver := formatClientVersion(cs.ClientID, cs.Version)
	desc := clientShortDesc(cs)
	badgeText := tr(clientPhaseBadgeKey(cs, routes))
	kind := clientStateKind(cs, routes)
	connected := clientIsConnected(cs, routes)
	hasErr := trim(s.clients.actionErr) != "" && sameClientID(s.clients.actionErrID, cs.ClientID)

	s.renderClientListRowShell(cs, true, connected, func(rowBtn ui.Element) {
		vGrow(g.Atomic, func() {
			hWrapCenter(g.Tight, func() {
				ui.Text(name).Style(sy.FontSize(ty.Body), sy.FontWeight(600), sy.TextColor(c.FgPrimary), svc1L)
				callIf(ver != "", func() {
					ui.Text("v"+strings.TrimPrefix(ver, "v")).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgTertiary), svcTNum, svc1L)
				})
				clientInlineDotStatus(badgeText, kind, false)
			})
			if desc != "" {
				descEl := ui.Text(desc).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary), svcFill0, svc1L)
				tooltipOnParentIfTruncated(rowBtn, descEl, desc, ty.Caption, 400)
			}
			if hasErr {
				ui.Text(trim(s.clients.actionErr)).Key("client-row-err-"+cs.ClientID).Style(sy.FontSize(ty.Caption), sy.TextColor(c.Danger.Fg), svcFill0)
			}
		})
	}, func() {
		s.renderClientRowAction(cs, gw)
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
	c, ty := t.Color, t.Type
	name := clientDisplayName(cs)
	desc := clientShortDesc(cs)
	downloadURL := clientWebsiteURL(cs)
	selected := s.isClientRowSelected(cs.ClientID)

	s.renderClientListRowShell(cs, false, false, func(rowBtn ui.Element) {
		vGrow(t.Space.Rel.Atomic, func() {
			ui.Text(name).Style(sy.FontSize(ty.Body), sy.FontWeight(500), sy.TextColor(pick(selected, c.FgPrimary, c.FgSecondary)), svc1L)
			if desc != "" {
				descEl := ui.Text(desc).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgTertiary), svcFill0, svc1L)
				tooltipOnParentIfTruncated(rowBtn, descEl, desc, ty.Caption, 400)
			}
		})
	}, func() {
		if downloadURL != "" {
			sizedIconLabelButton(design.ButtonGhost, design.SizeSM, buttonIconTrailing, remixicon.ArrowUpRight, tr("services.clients.row.download")).
				Key("client-row-download-" + cs.ClientID).
				Style(sy.AlignSelf(sy.Center)).
				Label(trf("services.clients.action.download", "client", name)).
				OnClick(func() { s.openClientURL(cs, downloadURL) })
		}
	})
}
