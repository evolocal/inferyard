package pages

import (
	"cmp"
	"path/filepath"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func clientConfigSnippetLang(configPath string) string {
	switch strings.ToLower(filepath.Ext(trim(configPath))) {
	case ".json":
		return "json"
	case ".toml":
		return "toml"
	case ".yaml", ".yml":
		return "yaml"
	default:
		return ""
	}
}

func (s *viewState) clientPhaseText(cs core.ClientStatus, routes []core.GatewayRoute) string {
	name := clientDisplayName(cs)
	switch cs.Phase {
	case clientconnect.PhaseMissing:
		return trf("services.clients.text.missing", "client", name)
	case clientconnect.PhaseGatewayDown:
		return tr("services.clients.text.gateway_down")
	case clientconnect.PhaseNeedsConnect:
		if !cs.CanConfigure && !cs.CanLaunch {
			return trf("services.clients.text.needs_connect_manual", "client", name)
		}
		return trf("services.clients.text.needs_connect", "client", name)
	case clientconnect.PhaseNeedsUpdate:
		return trf("services.clients.text.needs_update", "client", name)
	case clientconnect.PhaseDisabled:
		return trf("services.clients.text.disabled", "client", name)
	case clientconnect.PhaseNeedsSignIn:
		return trf("services.clients.text.needs_sign_in", "client", name)
	case clientconnect.PhaseNotRunning:
		return trf("services.clients.text.not_running", "client", name)
	case clientconnect.PhaseNoModel:
		return trf("services.clients.text.no_model", "client", name)
	case clientconnect.PhaseModelsOutdated:
		return trf("services.clients.text.models_outdated", "client", name)
	default:
		if model := s.effectiveClientDisplayModel(routes); model != "" {
			return trf("services.clients.text.ready", "client", name, "model", model)
		}
		return trf("services.clients.text.ready_no_model", "client", name)
	}
}

func (s *viewState) clientFinished(cs core.ClientStatus, routes []core.GatewayRoute) bool {
	if mst, ok := magpieStatusFromClient(cs); ok {
		p := magpiePhaseOf(mst, routes)
		return p == magpieReady || p == magpiePluginReady
	}
	return cs.Phase == clientconnect.PhaseReady
}

func (s *viewState) clientShowsAdvanced(cs core.ClientStatus, mst core.MagpieStatus, isMagpie bool, routes []core.GatewayRoute) bool {
	if isMagpie {
		phase := magpiePhaseOf(mst, routes)
		return !mst.ViaPlugin && trim(mst.GatewayError) == "" && phase != magpieMissing
	}
	if cs.Phase == clientconnect.PhaseMissing || cs.Phase == clientconnect.PhaseGatewayDown {
		return false
	}
	return s.clientGatewayURL(cs) != "" || trim(cs.ConfigPath) != "" || trim(cs.CommandSnippet) != "" || trim(cs.ConfigSnippet) != ""
}

func (s *viewState) clientsDetailDrawer() {
	if canonicalPageID(s.selected) == "services" && s.servicesTab == servicesTabClients && s.clientsWideMasterDetail() {
		return
	}
	cs, hasClient := s.detailClientStatus()
	gw := s.gatewayStatusSnapshot()
	title := tr("services.clients.detail.title")
	scrollKey := "clients-detail"
	if hasClient {
		scrollKey = "clients-detail-" + cs.ClientID
	}

	drawer(&s.clients.detailOpen, drawerOptions{
		Key:       "clients-detail-drawer",
		Label:     pick(hasClient, clientDisplayName(cs), title),
		Title:     title,
		ScrollKey: scrollKey,
		Width:     currentTheme().Space(140),
		HeaderTools: func() {
			refreshIconButton(tr("services.clients.action.recheck"), s.clients.detecting).
				Key("clients-detail-recheck").
				Disabled(s.clients.detecting || s.clients.anyBusy()).
				OnClick(s.act(s.recheckClients))
		},
		HeaderToolsKey: [2]bool{s.clients.detecting, s.clients.anyBusy()},
		Footer: func() {
			if !hasClient {
				button(tr("common.close")).Key("clients-detail-close").OnClick(s.act(func() { s.clients.detailOpen = false }))
				return
			}
			s.renderClientDetailFooter(cs, gw)
		},
	}, func(_ ui.Element) {
		if !hasClient {
			prettyText(tr("services.clients.empty")).Style(sy.FontSize(design.TokensOf().Type.Body), sy.TextColor(design.TokensOf().Color.FgSecondary))
			return
		}
		s.renderClientDetailBody(cs, gw, nil)
	})
}

func (s *viewState) renderClientInlineInspector(cs core.ClientStatus, hasClient bool, gw core.GatewayStatus) {
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	recheck := func() {
		refreshIconButton(tr("services.clients.action.recheck"), s.clients.detecting).
			Key("clients-inspector-recheck").
			Disabled(s.clients.detecting || s.clients.anyBusy()).
			OnClick(s.act(s.recheckClients))
	}
	workbenchSection(g.Tight, tr("services.clients.detail.title"), recheck, func() {
		cardColumn(g.Group, func() {
			if !hasClient {
				prettyText(tr("services.clients.inspector.select_prompt")).Key("clients-inspector-empty").Style(sy.FontSize(ty.Body), sy.TextColor(c.FgSecondary))
				return
			}
			s.renderClientDetailBody(cs, gw, func() {
				s.renderClientPrimaryCTA(cs, gw)
			})
			if cs.CanRestore {
				cardDivider()
				hRow(g.Atomic, func() {
					svgGlyph(remixicon.Check, 13, c.Success.Fg)
					prettyText(tr("services.clients.inspector.lossless_hint")).Key("clients-inspector-lossless-hint").Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary), svcGrow0)
				}).Style(svcFill0, sy.Align(sy.Center))
			}
		}).Key("clients-wide-inspector").Role(ui.RoleGroup).Label(tr("services.clients.detail.title"))
	})
}

func (s *viewState) renderClientDetailBody(cs core.ClientStatus, gw core.GatewayStatus, inlinePrimary func()) {
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	routes := gw.Routes
	name := clientDisplayName(cs)
	ver := formatClientVersion(cs.ClientID, cs.Version)
	desc := clientShortDesc(cs)
	kind := clientStateKind(cs, routes)
	badgeText := tr(clientPhaseBadgeKey(cs, routes))
	installed := cs.Installed || cs.Running
	connected := clientIsConnected(cs, routes)
	metaLine := joinNonEmptyParts(pick(ver != "", "v"+strings.TrimPrefix(ver, "v"), ""), desc)

	vStack(g.Group, func() {
		ui.Row().Key("client-detail-header-"+cs.ClientID).Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Group)).Children(func() {
			clientIconTile(cs.ClientID, 40, 22, t.Radius.Control, installed, connected)
			vGrow(g.Atomic, func() {
				hWrapCenter(g.Tight, func() {
					heading(name, 2)
					inlineBadge(badgeText, kind, badgeOptions{Style: badgeDot, Size: design.SizeSM})
				})
				callIf(metaLine != "", func() {
					ui.Text(metaLine).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgTertiary), svcTNum, svcFill0, svc1L).TruncateMiddle()
				})
			})
		})
		cardDivider()

		mst, isMagpie := magpieStatusFromClient(cs)
		vStack(g.Tight, func() {
			if isMagpie {
				phase := magpiePhaseOf(mst, routes)
				if phase.introducesMagpie() {
					prettyText(tr("services.magpie.purpose")).Key("client-magpie-purpose").Style(sy.FontSize(ty.Body), sy.TextColor(c.FgSecondary))
				}
				prettyText(s.magpieText(mst, phase)).Key("client-status-text").Role(ui.RoleStatus).Style(sy.FontSize(ty.Body), sy.TextColor(c.FgPrimary))
				if stopped := s.magpieStoppedModels(mst, phase); len(stopped) > 0 {
					prettyText(trf("services.magpie.stopped_models", "models", strings.Join(stopped, ", "))).Key("client-magpie-stopped").Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary))
				}
				if phase == magpieGatewayDown && trim(mst.GatewayError) != "" {
					compactNotice(design.StateWarning, trim(mst.GatewayError))
				}
			} else {
				prettyText(s.clientPhaseText(cs, routes)).Key("client-status-text").Role(ui.RoleStatus).Style(sy.FontSize(ty.Body), sy.TextColor(c.FgPrimary))
				if cs.Phase == clientconnect.PhaseGatewayDown {
					if gwErr := cmp.Or(trim(gw.Error), trim(cs.Summary)); gwErr != "" {
						compactNotice(design.StateWarning, gwErr)
					}
				}
			}

			if trim(s.clients.actionErr) != "" && sameClientID(s.clients.actionErrID, cs.ClientID) {
				compactNotice(design.StateDanger, trim(s.clients.actionErr))
			}
			if s.clients.openFailed && sameClientID(s.clients.actionErrID, cs.ClientID) {
				compactNotice(design.StateWarning, trf("services.clients.dialog.open_failed_hint", "client", name))
			}
		})

		if !isMagpie && (cs.Installed || cs.Running) {
			if r, ok := s.activeClientGatewayRoute(routes); ok {
				s.renderAgentRouteWarningBar("client-detail-agent-warn-"+cs.ClientID, r)
			}
			s.renderClientQuickLaunch(cs, routes)
			s.renderClientSecondaryActions(cs, gw, inlinePrimary)
		} else if inlinePrimary != nil {
			hWrapCenter(g.Tight, inlinePrimary).Key("clients-inspector-actions-" + cs.ClientID).Style(svcFill0)
		}

		if s.clientShowsAdvanced(cs, mst, isMagpie, routes) {
			if inlinePrimary != nil {
				cardDivider()
			}
			design.FoldKeyed("clients-advanced-"+cs.ClientID, tr("services.clients.advanced"), func() {
				s.renderClientAdvanced(cs, isMagpie)
			})
		}
	})
}

func (s *viewState) renderClientQuickLaunch(cs core.ClientStatus, routes []core.GatewayRoute) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type

	showSelect := len(routes) > 0
	showTerm := cs.CanLaunch && !isMagpieClient(cs) && len(s.installedClientTerminals()) > 0
	launchCmd := ""
	if cs.CanLaunch || trim(cs.LaunchSnippet) != "" {
		launchCmd = clientconnect.FormatLaunchSnippet(cs.ClientID, s.effectiveClientModel(routes))
	}
	if !showSelect && !showTerm && launchCmd == "" {
		return
	}

	vStack(g.Group, func() {
		if showSelect {
			if s.clients.selectedModel != "" && s.effectiveClientModel(routes) == "" {
				s.clients.selectedModel = ""
			}
			s.clients.detailModel = s.clients.selectedModel
			bindSignal(&s.clients.detailModel, true, func(v string) { s.clients.selectedModel = v })

			vStack(g.Atomic, func() {
				bodyTxt(tr("services.clients.detail.model_label"), c.FgPrimary, sy.FontWeight(600), svc1L)
				renderStudioSelect(studioSelectSpec[string]{
					Key:       "client-detail-model-select-" + cs.ClientID,
					Name:      tr("services.clients.detail.model_label"),
					Selected:  &s.clients.detailModel,
					Options:   s.clientModelOptions(routes),
					MinPopupW: 240,
				})
			})
		}
		if showTerm {
			s.renderClientDetailTerminalSelect(cs)
		}

		if launchCmd != "" {
			lbl := tr("services.clients.launch_shortcut_label")
			dark := ui.Current().Theme().Dark
			ui.Column().Key("client-launch-shortcut-"+cs.ClientID).Style(
				svcFill0, sy.Gap(g.Atomic), sy.Padding(in.NestedY, in.NestedX),
				sy.Radius(t.Radius.Control), sy.Background(pick(dark, c.Sunken, c.Canvas)),
				border1(c.BorderSubtle),
			).Children(func() {
				ui.Row().Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Atomic)).Children(func() {
					svgGlyph(remixicon.Code, 13, c.FgTertiary)
					ui.Text(lbl).Style(svcGrow0, sy.FontSize(ty.ShellLabel), sy.FontWeight(600), sy.TextColor(c.FgTertiary), svc1L)
					clientCopyIconBtn("client-copy-launch-"+cs.ClientID, tr("common.copy")+" "+lbl, s.svcCp(launchCmd, "services.clients.toast.command_copied"))
				})
				ui.Row().Style(svcFill0, sy.Align(sy.Baseline), sy.Gap(g.Atomic)).Children(func() {
					ui.Text("$").Style(sy.FontSize(ty.Caption), sy.FontWeight(600), sy.TextColor(c.AccentFg), sy.Font("monospace"), svcNoShr, svc1L)
					ui.Text(launchCmd).Key("client-launch-snippet-text-"+cs.ClientID).Style(
						svcGrow0, sy.FontSize(ty.Caption), sy.FontWeight(500), sy.LineHeight(1.45),
						sy.TextColor(c.FgPrimary), sy.Font("monospace"), svcTNum,
					).Selectable()
				})
			})
		}
	})
}

func (s *viewState) renderClientSecondaryActions(cs core.ClientStatus, gw core.GatewayStatus, inlinePrimary func()) {
	cl := &s.clients
	routes := gw.Routes
	primaryIsWriteConfig := gw.Running && len(routes) > 0 && !cs.CanLaunch && cs.CanConfigure && (!cs.Configured || cs.Phase == clientconnect.PhaseNeedsUpdate)
	showConfigure := cs.CanConfigure && gw.Running && !primaryIsWriteConfig
	showRestore := cs.CanRestore
	if !showConfigure && !showRestore && inlinePrimary == nil {
		return
	}

	busy := cl.busyFor(cs.ClientID)
	applying := sameClientID(cl.applyingID, cs.ClientID)
	restoring := sameClientID(cl.restoringID, cs.ClientID)

	hWrapCenter(design.TokensOf().Space.Rel.Tight, func() {
		if inlinePrimary != nil {
			inlinePrimary()
		}
		if showConfigure {
			cfgLbl := tr(pick(cs.Phase == clientconnect.PhaseNeedsUpdate || cs.Configured, "services.clients.action.update_config_only", "services.clients.action.configure_only"))
			clientActionBtn(design.ButtonOutline, nil, cfgLbl, cfgLbl, applying).
				Key("client-detail-configure-" + cs.ClientID).
				Disabled(busy || cl.detecting).
				OnClick(s.act(func() { s.configureClientFromUI(cs) }))
		}
		if showRestore {
			restoreLbl := tr("services.clients.action.restore")
			clientActionBtn(design.ButtonOutline, remixicon.Unlink, restoreLbl, restoreLbl, restoring).
				Key("client-detail-restore-" + cs.ClientID).
				Disabled(busy || cl.detecting).
				OnClick(s.act(func() { s.restoreClientFromUI(cs) }))
		}
	}).Key("client-detail-secondary-" + cs.ClientID).Style(svcFill0)
}

func (s *viewState) renderClientAdvanced(cs core.ClientStatus, isMagpie bool) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	gwURL := s.clientGatewayURL(cs)
	cfgPath := pick(isMagpie, "", trim(cs.ConfigPath))
	rawCmd := pick(isMagpie, "", trim(cs.CommandSnippet))
	snip := pick(isMagpie, "", trim(cs.ConfigSnippet))

	ui.Column().Key("client-advanced-box-"+cs.ClientID).Style(svcFill0, sy.Gap(g.Tight), sy.Padding(in.NestedY, 0)).Children(func() {
		if gwURL != "" || cfgPath != "" || rawCmd != "" {
			dark := ui.Current().Theme().Dark
			ui.Column().Style(
				svcFill0, sy.Gap(0), sy.Radius(t.Radius.Control),
				sy.Background(pick(dark, c.Sunken, c.Canvas)),
				border1(c.BorderSubtle), sy.Overflow(sy.Clip),
			).Children(func() {
				needDiv := false
				if gwURL != "" {
					needDiv = true
					ui.Row().Key("client-gw-row-"+cs.ClientID).Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX)).Children(func() {
						vGrow(g.Atomic, func() {
							ui.Text(tr("services.clients.gateway_label")).Style(sy.FontSize(ty.ShellLabel), sy.FontWeight(600), sy.TextColor(c.FgTertiary), svc1L)
							gwEl := ui.Text(gwURL).Style(svcFill0, sy.FontSize(ty.Caption), sy.TextColor(c.FgPrimary), sy.Font("monospace"), svcTNum, svc1L).TruncateMiddle().Selectable()
							design.Tooltip(gwEl, gwURL)
						})
						clientCopyIconBtn("client-copy-gw", tr("services.clients.action.copy_gateway"), s.svcCp(gwURL, "services.clients.toast.gateway_copied"))
					})
				}
				if cfgPath != "" {
					if needDiv {
						cardDivider()
					}
					needDiv = true
					pathLbl := tr("services.clients.config_path_label")
					ui.Row().Key("client-cfg-path-row-"+cs.ClientID).Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX)).Children(func() {
						vGrow(g.Atomic, func() {
							ui.Text(pathLbl).Style(sy.FontSize(ty.ShellLabel), sy.FontWeight(600), sy.TextColor(c.FgTertiary), svc1L)
							pathEl := ui.Text(compactDisplayPath(cfgPath, 2)).Style(svcFill0, sy.FontSize(ty.Caption), sy.TextColor(c.FgPrimary), sy.Font("monospace"), svcTNum, svc1L).TruncateMiddle().Selectable()
							design.Tooltip(pathEl, cfgPath)
						})
						clientCopyIconBtn("client-copy-path-"+cs.ClientID, tr("common.copy")+" "+pathLbl, s.svcCp(cfgPath, "services.clients.toast.path_copied"))
					})
				}
				if rawCmd != "" {
					if needDiv {
						cardDivider()
					}
					cmdLbl := tr("services.clients.command_label")
					ui.Column().Key("client-cmd-row-"+cs.ClientID).Style(svcFill0, sy.Gap(g.Atomic), sy.Padding(in.NestedY, in.NestedX)).Children(func() {
						ui.Row().Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight)).Children(func() {
							ui.Text(cmdLbl).Style(svcGrow0, sy.FontSize(ty.ShellLabel), sy.FontWeight(600), sy.TextColor(c.FgTertiary), svc1L)
							clientCopyIconBtn("client-copy-cmd-"+cs.ClientID, tr("common.copy")+" "+cmdLbl, s.svcCp(rawCmd, "services.clients.toast.command_copied"))
						})
						ui.Text(rawCmd).Style(svcFill0, sy.FontSize(ty.Caption), sy.LineHeight(1.45), sy.TextColor(c.FgPrimary), sy.Font("monospace"), svcTNum).Selectable()
					})
				}
			})
		}

		if snip != "" {
			s.studioCodeBlock(studioCodeBlockOptions{
				Key:       "client-config-snippet-" + cs.ClientID,
				Title:     tr("services.clients.config_snippet_label"),
				Lang:      clientConfigSnippetLang(cs.ConfigPath),
				Code:      snip,
				CopyLabel: tr("services.clients.action.copy_config"),
				OnCopy: func(v string) {
					s.copyToClipboardKeys(v, "services.clients.toast.config_copied", "services.usage.toast.copy_failed")
				},
				MinHeight: 110,
				MaxHeight: 220,
				Compact:   true,
				Wrap:      true,
			})
		}
	})
}

func (s *viewState) renderClientDetailFooter(cs core.ClientStatus, gw core.GatewayStatus) {
	finished := s.clientFinished(cs, gw.Routes)
	button(tr(pick(finished, "services.clients.action.done", "common.close"))).
		Key("clients-detail-close").
		OnClick(s.act(func() { s.clients.detailOpen = false }))
	s.renderClientPrimaryCTA(cs, gw)
}

func (s *viewState) renderClientPrimaryCTA(cs core.ClientStatus, gw core.GatewayStatus) {
	cl := &s.clients
	routes := gw.Routes
	name := clientDisplayName(cs)
	busy := cl.busyFor(cs.ClientID)
	launching := sameClientID(cl.launchingID, cs.ClientID)
	applying := sameClientID(cl.applyingID, cs.ClientID)

	if !cs.Installed && !cs.Running {
		if dlURL := clientWebsiteURL(cs); dlURL != "" {
			lbl := pick(isMagpieClient(cs), tr("services.magpie.action.download"), trf("services.clients.action.download", "client", name))
			trailingIconButton(design.ButtonPrimary, lbl, remixicon.ArrowUpRight).
				Key("clients-detail-primary").
				OnClick(func() { s.openClientURL(cs, dlURL) })
		}
		return
	}

	if mst, isMagpie := magpieStatusFromClient(cs); isMagpie {
		phase := magpiePhaseOf(mst, routes)
		switch phase {
		case magpieConnect:
			leadingIconButton(design.ButtonPrimary, magpieBrandIcon, tr("services.magpie.action.connect")).
				Key("clients-detail-primary").OnClick(func() { s.launchClientFromUI(cs) })
		case magpieUpdate:
			leadingIconButton(design.ButtonPrimary, magpieBrandIcon, tr("services.magpie.action.update")).
				Key("clients-detail-primary").OnClick(func() { s.launchClientFromUI(cs) })
		case magpiePluginDisabled, magpiePluginSignIn:
			leadingIconButton(design.ButtonPrimary, remixicon.ExternalLink, tr("services.magpie.action.open_plugin")).
				Key("clients-detail-primary").OnClick(func() { s.launchClientFromUI(cs) })
		case magpieNoModel:
			s.renderClientNoModelCTA()
		case magpieReady, magpiePluginReady, magpieNotRunning, magpieDisabled, magpiePluginStale:
			if cs.CanLaunch || len(mst.LaunchCommand) > 0 || len(cs.PrimaryAction.LaunchCommand) > 0 {
				clientActionBtn(design.ButtonPrimary, magpieBrandIcon, tr("services.magpie.action.open"), tr("services.magpie.action.open"), launching).
					Key("clients-detail-primary").Disabled(busy || cl.detecting).OnClick(s.act(func() { s.launchClientFromUI(cs) }))
			}
		}
		return
	}

	if cs.Phase == clientconnect.PhaseGatewayDown || !gw.Running {
		return
	}
	if len(routes) == 0 {
		s.renderClientNoModelCTA()
		return
	}
	if cs.CanLaunch {
		lbl := trf("services.clients.action.launch", "client", name)
		clientActionBtn(design.ButtonPrimary, remixicon.Play, lbl, lbl, launching).
			Key("clients-detail-primary").Disabled(busy || cl.detecting).OnClick(s.act(func() { s.launchClientFromUI(cs) }))
		return
	}
	if cs.CanConfigure && (!cs.Configured || cs.Phase == clientconnect.PhaseNeedsUpdate) {
		lbl := trf(pick(cs.Phase == clientconnect.PhaseNeedsUpdate, "services.clients.action.update", "services.clients.action.configure"), "client", name)
		clientActionBtn(design.ButtonPrimary, nil, lbl, lbl, applying).
			Key("clients-detail-primary").Disabled(busy || cl.detecting).OnClick(s.act(func() { s.configureClientFromUI(cs) }))
		return
	}
	if snip := cmp.Or(trim(cs.PrimaryAction.Snippet), trim(cs.CommandSnippet), trim(cs.ConfigSnippet)); snip != "" {
		isCfg := snip == trim(cs.ConfigSnippet) && snip != trim(cs.CommandSnippet)
		lbl := tr(pick(isCfg, "services.clients.action.copy_config", "services.clients.action.copy_command"))
		toastKey := pick(isCfg, "services.clients.toast.config_copied", "services.clients.toast.command_copied")
		leadingIconButton(design.ButtonPrimary, remixicon.Copy, lbl).
			Key("clients-detail-primary").OnClick(s.svcCp(snip, toastKey))
	}
}

func (s *viewState) renderClientNoModelCTA() {
	canOpen, tipKey := s.activeLauncherStatus()
	closeAndGo := func(fn func()) func() {
		return s.act(func() { s.clients.detailOpen, s.serviceUsage.open = false, false; fn() })
	}
	if len(s.activeRegistry().Models) == 0 {
		leadingIconButton(design.ButtonPrimary, remixicon.Layers, tr("chat.empty.action_browse")).Key("clients-detail-primary").Disabled(s.busy).OnClick(closeAndGo(func() { s.markModelsTabManual(modelsTabRecommended); s.navigateTo("models", "") }))
		return
	}
	tip := pick(tipKey != "", tr(tipKey), pick(s.remoteView() && !s.activeNodeOnline(), tr("nodes.lib.offline_strip"), ""))
	design.WithDisabledTooltip(pick(!canOpen, tip, ""), func() ui.Element {
		return leadingIconButton(design.ButtonPrimary, remixicon.Plus, tr("common.action.start_model")).Key("clients-detail-primary").Disabled(!canOpen || s.busy).OnClick(closeAndGo(s.openServiceParamsDrawerForNew))
	})
}
