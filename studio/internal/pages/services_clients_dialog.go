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
	"inferyard/studio/internal/l10n"
)

func hasLocalizedMessage(key string) bool {
	if trim(key) == "" {
		return false
	}
	loc := cmp.Or(l10n.LocaleForSetting(design.ContextLocale()), l10n.LanguageEn)
	return l10n.HasMessage(loc, key) || l10n.HasMessage(l10n.LanguageEn, key)
}

func clientActionIcon(clientID string) func() *ui.SVG {
	if clientconnect.NormalizeID(clientID) == "magpie" {
		return magpieBrandIcon
	}
	return remixicon.ExternalLink
}

func formatClientVersion(clientID, raw string) string {
	v := trim(raw)
	id := clientconnect.NormalizeID(clientID)
	if v == "" || id == "" {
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

func clientCopyIconBtn(key, label string, onCopy func()) ui.Element {
	t := design.TokensOf()
	return iconButton(remixicon.Copy, label, design.IconButtonCompact).
		Key(key).Style(svcNoShr, sy.Width(t.Control.XS), sy.Height(t.Control.XS), sy.Padding(0)).
		OnClick(onCopy)
}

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

func clientPhaseBadgeKey(cs core.ClientStatus, routes []core.GatewayRoute) string {
	if mst, ok := magpieStatusFromClient(cs); ok {
		return magpiePhaseViews[magpiePhaseOf(mst, routes)].badge
	}
	switch cs.Phase {
	case clientconnect.PhaseMissing:
		return "services.clients.status.missing"
	case clientconnect.PhaseGatewayDown:
		return "services.clients.status.gateway_down"
	case clientconnect.PhaseNeedsConnect:
		return "services.clients.status.needs_connect"
	case clientconnect.PhaseNeedsUpdate:
		return "services.clients.status.needs_update"
	case clientconnect.PhaseDisabled:
		return "services.clients.status.disabled"
	case clientconnect.PhaseNeedsSignIn:
		return "services.clients.status.needs_sign_in"
	case clientconnect.PhaseNotRunning:
		return "services.clients.status.not_running"
	case clientconnect.PhaseNoModel:
		return "services.clients.status.no_model"
	case clientconnect.PhaseModelsOutdated:
		return "services.clients.status.models_outdated"
	default:
		return "services.clients.status.ready"
	}
}

func (s *viewState) clientPhaseText(cs core.ClientStatus) string {
	name := clientDisplayName(cs)
	switch cs.Phase {
	case clientconnect.PhaseMissing:
		return trf("services.clients.text.missing", "client", name)
	case clientconnect.PhaseGatewayDown:
		return tr("services.clients.text.gateway_down")
	case clientconnect.PhaseNeedsConnect:
		if cs.PrimaryAction.Kind == clientconnect.ActionCopySnippet {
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
		if model := s.currentGatewayModelName(); model != "" {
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

func (s *viewState) clientPrimaryActionLabel(cs core.ClientStatus) string {
	name := clientDisplayName(cs)
	key := trim(cs.PrimaryAction.LabelKey)
	switch key {
	case "client.action.connect", "client.action.configure":
		return trf("services.clients.action.configure", "client", name)
	case "client.action.update":
		return trf("services.clients.action.update", "client", name)
	case "client.action.download":
		return trf("services.clients.action.download", "client", name)
	case "client.action.copy_command":
		return tr("services.clients.action.copy_command")
	case "client.action.copy_config":
		return tr("services.clients.action.copy_config")
	case "client.action.start_model":
		return tr("common.action.start_model")
	}
	if key != "" && hasLocalizedMessage(key) {
		return tr(key)
	}
	switch cs.PrimaryAction.Kind {
	case clientconnect.ActionWriteConfig:
		if cs.Phase == clientconnect.PhaseNeedsUpdate {
			return trf("services.clients.action.update", "client", name)
		}
		return trf("services.clients.action.configure", "client", name)
	case clientconnect.ActionOpenURL:
		if cs.Phase == clientconnect.PhaseMissing {
			return trf("services.clients.action.download", "client", name)
		}
		return cmp.Or(trim(cs.PrimaryAction.Label), trf("services.clients.action.open", "client", name))
	case clientconnect.ActionLaunch:
		return cmp.Or(trim(cs.PrimaryAction.Label), trf("services.clients.action.open", "client", name))
	case clientconnect.ActionCopySnippet:
		if trim(cs.PrimaryAction.Snippet) != "" && trim(cs.PrimaryAction.Snippet) == trim(cs.ConfigSnippet) && trim(cs.CommandSnippet) == "" {
			return tr("services.clients.action.copy_config")
		}
		return tr("services.clients.action.copy_command")
	case clientconnect.ActionStartModel:
		return tr("common.action.start_model")
	default:
		return trim(cs.PrimaryAction.Label)
	}
}

func (s *viewState) clientsConnectDialog() {
	title := tr("services.clients.dialog.title")
	studioDialogWidth(&s.clients.dialogOpen, design.DialogOptions{Label: title}, currentTheme().Space(156), func(panel ui.Element) {
		panel.Key("clients-connect-dialog")
		t := design.TokensOf()
		g, routes := t.Space.Rel, s.gatewayStatusSnapshot().Routes
		sel, hasSel := s.selectedClientStatus()

		header := func() {
			vStack(g.Tight, func() {
				svcH(g.Tight, func() { heading(title, 2).Style(svcGrow0) }, func() {
					refreshIconButton(tr("services.clients.action.recheck"), s.clients.detecting).Key("clients-recheck").Disabled(s.clients.detecting || s.clients.applying).OnClick(s.act(s.recheckClients))
				})
				if len(s.clients.statuses) > 0 {
					s.renderClientsPicker(sel.ClientID, routes)
				}
			})
		}

		body := func() {
			if !hasSel {
				prettyText(tr("services.clients.empty")).Key("clients-empty").Style(sy.FontSize(t.Type.Body), sy.TextColor(t.Color.FgSecondary))
				return
			}
			s.renderClientDetailBody(sel, routes)
		}

		footer := func() {
			if !hasSel {
				button(tr("common.close")).Key("clients-close").OnClick(s.act(func() { s.clients.dialogOpen = false }))
				return
			}
			s.clientsDialogActions(sel, routes)
		}

		design.DialogScrollScaffold("dlg-scroll-clients-connect", header, body, footer)
	})
}

func (s *viewState) renderClientsPicker(selectedID string, routes []core.GatewayRoute) {
	t := design.TokensOf()
	g, in, c := t.Space.Rel, t.Space.Inset, t.Color
	selNorm := clientconnect.NormalizeID(selectedID)

	ui.Row().Key("clients-picker-row").Role(ui.RoleGroup).Label(tr("services.clients.picker.label")).Style(
		svcFill0, sy.Wrap(true), sy.Align(sy.Center), sy.Gap(g.Atomic),
		sy.Padding(g.Atomic), sy.Background(c.Sunken), border1(c.BorderSubtle),
		sy.Radius(t.Radius.Control+g.Atomic),
	).Children(func() {
		for _, item := range s.clients.statuses {
			cs := item
			selected := clientconnect.NormalizeID(cs.ClientID) == selNorm
			name := clientDisplayName(cs)
			kind := clientStateKind(cs, routes)
			dotColor := pick(cs.Phase == clientconnect.PhaseMissing || kind == design.StateNeutral, c.BorderStrong, t.State.ForKind(kind))
			fg := pick(selected, c.FgPrimary, c.FgSecondary)

			pill := ui.ButtonBase().Key("client-tab-"+cs.ClientID).FocusRing(true).FocusRingOffset(-2).
				Role(ui.RoleButton).AccessSelected(selected).Label(name).
				Style(
					svcNoShr, sy.Align(sy.Center), sy.Justify(sy.Center),
					sy.MinHeight(t.Control.SM), sy.Padding(in.ControlY, in.ControlCompact),
					sy.Radius(t.Radius.Control),
					pick(selected, sy.Background(c.Surface), sy.Background(sy.Transparent)),
					border1(pick(selected, c.BorderDefault, sy.Transparent)),
					styleIf(!selected, sy.Hover(sy.Background(c.SurfaceHover)), sy.Pressed(sy.Background(c.SurfacePressed))),
				).OnClick(s.act(func() { s.selectClientID(cs.ClientID) }))
			guardElementPress(pill)
			pill.Children(func() {
				hCenter(g.Atomic, func() {
					renderClientBrandIcon(cs.ClientID, 14, fg)
					ui.Text(name).Style(sy.FontSize(t.Type.Caption), sy.FontWeight(sy.Weight(pick(selected, 600, 500))), sy.TextColor(fg), svc1L)
					colorDot(6, dotColor)
				})
			})
		}
	})
}

func (s *viewState) renderClientInfoCard(cs core.ClientStatus, cfgPath, cmd string) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	ui.Column().Key("client-info-card-"+cs.ClientID).Style(
		svcFill0, sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX),
		sy.Radius(t.Radius.SM), sy.Background(c.Sunken), border1(c.BorderSubtle),
	).Children(func() {
		if cfgPath != "" {
			pathLbl := tr("services.clients.config_path_label")
			ui.Row().Key("client-cfg-path-row-"+cs.ClientID).Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight)).Children(func() {
				ui.Text(pathLbl).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgTertiary), svcNoShr, svc1L)
				pathEl := ui.Text(cfgPath).Style(svcGrow0, sy.FontSize(ty.Caption), sy.TextColor(c.FgPrimary), sy.Font("monospace"), svcTNum, svc1L).TruncateMiddle().Selectable()
				design.Tooltip(pathEl, cfgPath)
				clientCopyIconBtn("client-copy-path-"+cs.ClientID, tr("common.copy")+" "+pathLbl, s.svcCp(cfgPath, "services.clients.toast.path_copied"))
			})
		}
		if cfgPath != "" && cmd != "" {
			ui.Box().Style(svcFill0, sy.Height(1), sy.Background(c.BorderSubtle))
		}
		if cmd != "" {
			cmdLbl := tr("services.clients.command_label")
			ui.Column().Key("client-cmd-row-"+cs.ClientID).Style(svcFill0, sy.Gap(g.Atomic)).Children(func() {
				ui.Row().Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight)).Children(func() {
					ui.Text(cmdLbl).Style(svcGrow0, sy.FontSize(ty.Caption), sy.TextColor(c.FgTertiary), svc1L)
					clientCopyIconBtn("client-copy-cmd-"+cs.ClientID, tr("common.copy")+" "+cmdLbl, s.svcCp(cmd, "services.clients.toast.command_copied"))
				})
				ui.Text(cmd).Style(svcFill0, sy.FontSize(ty.Caption), sy.LineHeight(1.45), sy.TextColor(c.FgPrimary), sy.Font("monospace"), svcTNum).Selectable()
			})
		}
	})
}

func (s *viewState) renderClientDetailBody(cs core.ClientStatus, routes []core.GatewayRoute) {
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	name := clientDisplayName(cs)
	kind := clientStateKind(cs, routes)
	badgeText := tr(clientPhaseBadgeKey(cs, routes))
	ver := formatClientVersion(cs.ClientID, cs.Version)

	// Detail header: bare brand icon, name, clean version pill, and phase status badge.
	hWrapCenter(g.Tight, func() {
		renderClientBrandIcon(cs.ClientID, 18, c.FgPrimary)
		heading(name, 3)
		callIf(ver != "", func() { smBadge(ver, design.StateNeutral, badgeSoft) })
		smBadge(badgeText, kind, badgeSoft)
	}).Key("client-detail-header-" + cs.ClientID).Style(svcFill0)

	mst, isMagpie := magpieStatusFromClient(cs)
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
		prettyText(s.clientPhaseText(cs)).Key("client-status-text").Role(ui.RoleStatus).Style(sy.FontSize(ty.Body), sy.TextColor(c.FgPrimary))
		if cs.Phase == clientconnect.PhaseGatewayDown {
			gwErr := cmp.Or(trim(s.gatewayStatusSnapshot().Error), trim(cs.Summary))
			if gwErr != "" {
				compactNotice(design.StateWarning, gwErr)
			}
		}
		cfgPath := trim(cs.ConfigPath)
		cmd := pick(cs.Phase != clientconnect.PhaseMissing, trim(cs.CommandSnippet), "")
		if cfgPath != "" || cmd != "" {
			s.renderClientInfoCard(cs, cfgPath, cmd)
		}
	}

	if trim(s.clients.applyErr) != "" {
		compactNotice(design.StateWarning, trim(s.clients.applyErr))
	}
	if s.clients.openFailed {
		compactNotice(design.StateWarning, trf("services.clients.dialog.open_failed_hint", "client", name))
	}

	if s.clientShowsAdvanced(cs, mst, isMagpie, routes) {
		design.FoldKeyed("clients-advanced-"+cs.ClientID, tr("services.clients.advanced"), func() {
			s.renderClientAdvanced(cs)
		})
	}
}

func (s *viewState) clientShowsAdvanced(cs core.ClientStatus, mst core.MagpieStatus, isMagpie bool, routes []core.GatewayRoute) bool {
	if isMagpie {
		phase := magpiePhaseOf(mst, routes)
		return !mst.ViaPlugin && trim(mst.GatewayError) == "" && phase != magpieMissing
	}
	if cs.Phase == clientconnect.PhaseMissing || cs.Phase == clientconnect.PhaseGatewayDown {
		return false
	}
	return s.clientGatewayURL(cs) != "" || trim(cs.ConfigSnippet) != ""
}

func (s *viewState) renderClientAdvanced(cs core.ClientStatus) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	gw := s.clientGatewayURL(cs)
	ui.Column().Key("client-advanced-box-"+cs.ClientID).Style(svcFill0, sy.Gap(g.Tight), sy.Padding(in.NestedY, 0)).Children(func() {
		if gw != "" {
			ui.Row().Key("client-gw-row-"+cs.ClientID).Style(
				svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight),
				sy.Padding(in.NestedY, in.NestedX), sy.Radius(t.Radius.SM),
				sy.Background(c.Sunken), border1(c.BorderSubtle),
			).Children(func() {
				vGrow(g.Atomic, func() {
					ui.Text(tr("services.clients.gateway_label")).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgTertiary), svc1L)
					gwEl := ui.Text(gw).Style(svcFill0, sy.FontSize(ty.Caption), sy.TextColor(c.FgPrimary), sy.Font("monospace"), svcTNum, svc1L).TruncateMiddle().Selectable()
					design.Tooltip(gwEl, gw)
				})
				clientCopyIconBtn("client-copy-gw", tr("services.clients.action.copy_gateway"), s.svcCp(gw, "services.clients.toast.gateway_copied"))
			})
		}
		if snip := trim(cs.ConfigSnippet); snip != "" {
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
			})
		}
	})
}

// clientsDialogActions dispatches the footer primary button strictly from cs.PrimaryAction.Kind.
func (s *viewState) clientsDialogActions(cs core.ClientStatus, routes []core.GatewayRoute) {
	finished := s.clientFinished(cs, routes)
	button(tr(pick(finished, "services.clients.action.done", "common.close"))).Key("clients-close").OnClick(s.act(func() { s.clients.dialogOpen = false }))

	act := cs.PrimaryAction
	label := s.clientPrimaryActionLabel(cs)
	if act.Kind == clientconnect.ActionNone || label == "" {
		return
	}

	switch act.Kind {
	case clientconnect.ActionWriteConfig:
		primaryActionButton(label, s.clients.applying).Key("clients-primary").Disabled(s.clients.applying || s.clients.detecting).OnClick(s.act(func() { s.applyClientConnect(cs.ClientID) }))
	case clientconnect.ActionOpenURL:
		rawURL := trim(act.URL)
		if rawURL == "" {
			return
		}
		if strings.HasPrefix(strings.ToLower(rawURL), "https://") {
			trailingIconButton(design.ButtonPrimary, label, remixicon.ArrowUpRight).Key("clients-primary").OnClick(func() { s.openClientURL(cs, rawURL) })
		} else {
			leadingIconButton(design.ButtonPrimary, clientActionIcon(cs.ClientID), label).Key("clients-primary").OnClick(func() { s.openClientURL(cs, rawURL) })
		}
	case clientconnect.ActionLaunch:
		if len(act.LaunchCommand) == 0 {
			return
		}
		leadingIconButton(design.ButtonPrimary, clientActionIcon(cs.ClientID), label).Key("clients-primary").OnClick(func() { s.launchClient(cs, act.LaunchCommand) })
	case clientconnect.ActionCopySnippet:
		snip := cmp.Or(trim(act.Snippet), trim(cs.CommandSnippet), trim(cs.ConfigSnippet))
		if snip == "" {
			return
		}
		toastKey := pick(snip == trim(cs.ConfigSnippet) && snip != trim(cs.CommandSnippet), "services.clients.toast.config_copied", "services.clients.toast.command_copied")
		leadingIconButton(design.ButtonPrimary, remixicon.Copy, label).Key("clients-primary").OnClick(s.svcCp(snip, toastKey))
	case clientconnect.ActionStartModel:
		canOpen, _ := s.activeLauncherStatus()
		leadingIconButton(design.ButtonPrimary, remixicon.Plus, label).Key("clients-primary").Disabled(!canOpen || s.busy).OnClick(s.act(func() {
			s.clients.dialogOpen, s.serviceUsage.open = false, false
			s.openServiceParamsDrawerForNew()
		}))
	}
}
