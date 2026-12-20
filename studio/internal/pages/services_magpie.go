package pages

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type magpieConnectState struct {
	detecting  bool
	seq        uint64
	dialogOpen bool
	openFailed bool
	lastStatus core.MagpieStatus
}

func isAllowedMagpieExternalURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	return u.Scheme == "magpie" || (u.Scheme == "https" && u.Host != "")
}

func (s *viewState) gatewayStatusSnapshot() core.GatewayStatus {
	if s.gatewayStatusFn != nil {
		return s.gatewayStatusFn()
	}
	if s.gatewayStatus.BaseURL != "" || s.gatewayStatus.Error != "" || len(s.gatewayStatus.Routes) > 0 || s.gatewayStatus.CurrentTarget != nil {
		return s.gatewayStatus
	}
	if s.service != nil {
		return s.service.GatewayStatus()
	}
	return core.GatewayStatus{
		Port:         core.LocalGatewayDefaultPort,
		BaseURL:      fmt.Sprintf("http://127.0.0.1:%d/v1", core.LocalGatewayDefaultPort),
		CurrentModel: core.LocalGatewayCurrentModel,
	}
}

func (s *viewState) serviceGatewayTargetKey(rt core.NodeRuntimeSlice, state core.EngineState) string {
	if state.State != "running" {
		return ""
	}
	if !rt.IsRemote {
		port := state.Port
		if port <= 0 {
			if raw, ok := serviceLocalURL(state); ok {
				if u, err := url.Parse(raw); err == nil {
					if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 {
						port = p
					}
				}
			}
		}
		return core.GatewayTargetKeyLocal(state.ServiceID, port)
	}
	if tunnel := s.tunnelForService(rt.NodeID, state.ServiceID); tunnel != nil {
		return core.GatewayTargetKeyTunnel(rt.NodeID, state.ServiceID)
	}
	return ""
}

func isCurrentGatewayTarget(status core.GatewayStatus, targetKey string) bool {
	return targetKey != "" && status.CurrentTarget != nil && status.CurrentTarget.TargetKey == targetKey
}

func gatewayHasRoute(status core.GatewayStatus, targetKey string) bool {
	if targetKey == "" {
		return false
	}
	for _, route := range status.Routes {
		if route.TargetKey == targetKey {
			return true
		}
	}
	return false
}

func (s *viewState) setCurrentGatewayTarget(targetKey string) {
	trimmed := strings.TrimSpace(targetKey)
	if trimmed == "" {
		return
	}
	if s.setCurrentGatewayFn != nil {
		if s.setCurrentGatewayFn(trimmed) {
			s.enqueueStatusToast(l10n.TR("services.magpie.toast.current_updated"))
		}
		return
	}
	if s.service == nil {
		return
	}
	if s.service.SetCurrentGatewayTarget(trimmed) {
		s.gatewayStatus = s.service.GatewayStatus()
		s.enqueueStatusToast(l10n.TR("services.magpie.toast.current_updated"))
	}
}

func (s *viewState) effectiveMagpieGatewayURL(st core.MagpieStatus) string {
	if strings.TrimSpace(st.GatewayError) != "" {
		return ""
	}
	gw := s.gatewayStatusSnapshot()
	if strings.TrimSpace(gw.Error) != "" {
		return ""
	}
	return cmp.Or(
		strings.TrimSpace(st.GatewayBaseURL),
		strings.TrimSpace(gw.BaseURL),
		fmt.Sprintf("http://127.0.0.1:%d/v1", core.LocalGatewayDefaultPort),
	)
}

func (s *viewState) effectiveMagpieImportLink(st core.MagpieStatus) string {
	if strings.TrimSpace(st.GatewayError) != "" {
		return ""
	}
	if link := strings.TrimSpace(st.ImportDeepLink); link != "" {
		return link
	}
	gwURL := s.effectiveMagpieGatewayURL(st)
	if gwURL == "" {
		return ""
	}
	return core.MagpieImportDeepLink(gwURL)
}

func (s *viewState) effectiveMagpieCLICommand(st core.MagpieStatus) string {
	if strings.TrimSpace(st.GatewayError) != "" {
		return ""
	}
	if cmd := strings.TrimSpace(st.CLICommand); cmd != "" {
		return cmd
	}
	gwURL := s.effectiveMagpieGatewayURL(st)
	if gwURL == "" {
		return ""
	}
	return core.MagpieCLICommand(gwURL)
}

func (s *viewState) detectMagpieFunc() func(context.Context) core.MagpieStatus {
	if s.detectMagpieFn != nil {
		return s.detectMagpieFn
	}
	if s.service != nil {
		return s.service.DetectMagpie
	}
	return core.DetectMagpie
}

func (s *viewState) startMagpieConnect() {
	s.probeMagpieStatus(true)
}

func (s *viewState) refreshMagpieStatus() {
	s.probeMagpieStatus(false)
}

func (s *viewState) probeMagpieStatus(openDialog bool) {
	if s.magpie.detecting {
		return
	}
	s.magpie.detecting = true
	s.magpie.seq++
	s.magpie.openFailed = false
	seq := s.magpie.seq
	detect := s.detectMagpieFunc()
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	go func() {
		status := detect(ctx)
		if ctx.Err() != nil {
			return
		}
		s.runOnUI(func() {
			if s.magpie.seq != seq {
				return
			}
			s.magpie.detecting = false
			s.magpie.lastStatus = status
			if openDialog {
				s.magpie.dialogOpen = true
			}
		})
	}()
}

func (s *viewState) handleMagpieDeepLinkResult(err error) {
	if err != nil {
		s.magpie.openFailed = true
		s.enqueueErrorToast(l10n.TR("services.magpie.toast.open_failed"))
		s.notify()
		return
	}
	s.magpie.openFailed = false
	s.enqueueStatusToast(l10n.TR("services.magpie.toast.opened"))
	s.notify()
}

func (s *viewState) openMagpieExternalURL(rawURL string, onDone func(error)) {
	c := ui.Current()
	rawURL = strings.TrimSpace(rawURL)
	if !isAllowedMagpieExternalURL(rawURL) {
		return
	}
	if s.openExternalFn != nil {
		err := s.openExternalFn(rawURL)
		if onDone != nil {
			onDone(err)
		}
		return
	}
	c.OpenURLThen(rawURL, onDone)
}

func (s *viewState) copyMagpieGatewayURL() {
	gwURL := s.effectiveMagpieGatewayURL(s.magpie.lastStatus)
	if gwURL == "" {
		return
	}
	s.copyToClipboardKeys(gwURL, "services.magpie.toast.gateway_copied", "services.usage.toast.copy_failed")
}

func (s *viewState) copyMagpieCLICommand() {
	cmd := s.effectiveMagpieCLICommand(s.magpie.lastStatus)
	if cmd == "" {
		return
	}
	s.copyToClipboardKeys(cmd, "services.magpie.toast.cmd_copied", "services.usage.toast.copy_failed")
}

func (s *viewState) renderServicesMagpieButton() {
	label := tr("services.magpie.connect")
	if s.magpie.detecting && !s.magpie.dialogOpen {
		secondaryActionButton(label, true).Key("services-magpie-connect-busy").
			Style(style.NoShrink(true)).Disabled(true)
		return
	}
	leadingIconButton(design.ButtonOutline, magpieBrandIcon, label).Key("services-magpie-connect").
		Style(style.NoShrink(true)).OnClick(func() {
		s.startMagpieConnect()
		s.notify()
	})
}

func (s *viewState) usageMagpieSection() {
	t := design.TokensOf()
	gw := s.gatewayStatusSnapshot()
	gwUnavailable := strings.TrimSpace(gw.Error) != "" || strings.TrimSpace(s.magpie.lastStatus.GatewayError) != ""
	gatewaySummary := tr("services.magpie.status.gateway_unavailable")
	if !gwUnavailable {
		gatewaySummary = s.effectiveMagpieGatewayURL(s.magpie.lastStatus) + " · " + core.LocalGatewayCurrentModel
	}
	ui.Column().Key("service-usage-magpie").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			vGrow(t.Space.Rel.Atomic, func() {
				heading(tr("services.magpie.drawer.title"), 3).Style(style.MinWidth(0))
				capAttrs := []style.Attr{style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0)}
				if !gwUnavailable {
					capAttrs = append(capAttrs, style.Font("monospace"))
				}
				caption := ui.Text(gatewaySummary).Style(capAttrs...)
				if !gwUnavailable {
					caption.Selectable()
				}
			}).Style(style.MinWidth(0))
			hShrink(t.Space.Rel.Tight, func() {
				cardGhostIconButton(remixicon.Copy, tr("services.magpie.copy_cmd")).Key("usage-magpie-copy").
					Disabled(gwUnavailable).
					OnClick(func() { s.copyMagpieCLICommand() })
				actionLabel := tr("services.magpie.drawer.action")
				if s.magpie.detecting && !s.magpie.dialogOpen {
					secondaryActionButton(actionLabel, true).Key("usage-magpie-connect-busy").
						Style(style.NoShrink(true)).Disabled(true)
				} else {
					leadingIconButton(design.ButtonOutline, magpieBrandIcon, actionLabel).Key("usage-magpie-connect").
						Style(style.NoShrink(true)).OnClick(func() {
						s.startMagpieConnect()
						s.notify()
					})
				}
			})
		})
	})
}

func (s *viewState) magpieConnectDialog() {
	title := tr("services.magpie.dialog.title")
	studioDialogWidth(&s.magpie.dialogOpen, design.DialogOptions{Label: title}, currentTheme().Space(132), func(panel ui.Element) {
		panel.Key("magpie-connect-dialog")
		design.DialogScrollScaffold("dlg-scroll-magpie-connect",
			func() { s.renderMagpieDialogHeader(title) },
			func() { s.renderMagpieDialogBody() },
			func() { s.renderMagpieDialogActions() },
		)
	})
}

func magpieProviderReady(st core.MagpieStatus) bool {
	return strings.TrimSpace(st.GatewayError) == "" &&
		st.ProviderConfigured &&
		st.ProviderEnabled &&
		st.ProviderURLMatches &&
		st.ProviderCurrentExposed
}

func magpieStatusBadgeInfo(st core.MagpieStatus) (string, design.StateKind) {
	switch {
	case strings.TrimSpace(st.GatewayError) != "":
		return tr("services.magpie.status.gateway_unavailable"), design.StateWarning
	case !st.Installed && !st.Running:
		return tr("services.magpie.status.not_found"), design.StateWarning
	case magpieProviderReady(st):
		return tr("services.magpie.status.ready"), design.StateSuccess
	case st.ProviderConfigured && !st.ProviderEnabled:
		return tr("services.magpie.status.provider_disabled"), design.StateWarning
	case st.ProviderConfigured && (!st.ProviderURLMatches || !st.ProviderCurrentExposed):
		return tr("services.magpie.status.needs_update"), design.StateWarning
	default:
		return tr("services.magpie.status.needs_connect"), design.StateInfo
	}
}

func (s *viewState) renderMagpieDialogHeader(title string) {
	t := design.TokensOf()
	badgeText, badgeKind := magpieStatusBadgeInfo(s.magpie.lastStatus)
	hRow(t.Space.Rel.Group, func() {
		brandIconBox(32, t.Radius.SM, func() {
			ui.Icon(magpieBrandIcon()).Style(style.Width(20), style.Height(20), style.NoShrink(true), style.TextColor(t.Color.FgPrimary))
		})
		hWrap(t.Space.Rel.Tight, func() {
			heading(title, 2)
			inlineBadge(badgeText, badgeKind, badgeOptions{Size: design.SizeSM, Style: badgeSoft})
		}).Style(style.Grow(1), style.MinWidth(0))
		refreshIconButton(tr("services.magpie.action.recheck"), s.magpie.detecting).Key("magpie-recheck").
			Disabled(s.magpie.detecting).OnClick(func() {
			s.refreshMagpieStatus()
			s.notify()
		})
	})
}

func (s *viewState) renderMagpieStepRow(stepNum string, done bool, text string) {
	t := design.TokensOf()
	hRow(t.Space.Rel.Tight, func() {
		badgeSize := float32(20)
		bg, fg := brandIconTileBg(), t.Color.FgSecondary
		if done {
			sc := design.StateScale(design.StateSuccess)
			bg, fg = sc.SubtleBg, sc.Fg
		}
		stepAttrs := []style.Attr{
			style.Width(badgeSize), style.Height(badgeSize), style.Radius(t.Radius.Full), style.NoShrink(true),
			style.Background(bg), style.Align(style.Center), style.Justify(style.Center),
		}
		if !done && currentPreferences().HighContrast {
			stepAttrs = append(stepAttrs, style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault))
		}
		ui.Box().Style(stepAttrs...).Children(func() {
			if done {
				design.Icon(remixicon.Check).Style(style.Width(12), style.Height(12), style.TextColor(fg))
			} else {
				ui.Text(stepNum).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(fg))
			}
		})
		txtColor := pick(done, t.Color.FgPrimary, t.Color.FgSecondary)
		prettyText(text).Style(style.FontSize(t.Type.Body), style.TextColor(txtColor), style.Grow(1), style.MinWidth(0))
	})
}

func (s *viewState) renderMagpieDialogBody() {
	t, st := design.TokensOf(), s.magpie.lastStatus
	gwErr := strings.TrimSpace(st.GatewayError)
	hasMagpie := st.Installed || st.Running
	providerReady := magpieProviderReady(st)

	step1Text := tr("services.magpie.step1.missing")
	if hasMagpie {
		if v := strings.TrimSpace(st.Version); v != "" {
			step1Text = trf("services.magpie.step1.found_version", "version", v)
		} else {
			step1Text = tr("services.magpie.step1.found")
		}
	}

	step2Text := tr("services.magpie.step2.connect")
	switch {
	case gwErr != "":
		step2Text = tr("services.magpie.step2.gateway_unavailable")
	case providerReady:
		step2Text = tr("services.magpie.step2.ready")
	case st.ProviderConfigured && !st.ProviderEnabled:
		step2Text = tr("services.magpie.step2.disabled")
	case st.ProviderConfigured && !st.ProviderURLMatches:
		step2Text = tr("services.magpie.step2.update")
	case st.ProviderConfigured && !st.ProviderCurrentExposed:
		step2Text = tr("services.magpie.step2.missing_current")
	case !hasMagpie:
		step2Text = tr("services.magpie.step2.after_download")
	}

	vStack(t.Space.Rel.Tight, func() {
		s.renderMagpieStepRow("1", hasMagpie, step1Text)
		s.renderMagpieStepRow("2", providerReady, step2Text)
		s.renderMagpieStepRow("3", false, tr("services.magpie.step3.use_current"))
	}).Key("magpie-steps")

	if gwErr != "" {
		compactNotice(design.StateWarning, trf("services.magpie.dialog.gateway_unavailable_hint", "error", gwErr))
		return
	}

	gatewayURL := s.effectiveMagpieGatewayURL(st)
	gatewaySummary := gatewayURL + " · " + core.LocalGatewayCurrentModel
	cliCmd := s.effectiveMagpieCLICommand(st)
	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
		hRow(t.Space.Rel.Tight, func() {
			vGrow(t.Space.Rel.Atomic, func() {
				ui.Text(tr("services.magpie.gateway_label")).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true))
				ui.Text(gatewaySummary).Style(style.Font("monospace"), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0)).Selectable()
			}).Style(style.MinWidth(0))
			cardGhostIconButton(remixicon.Copy, tr("services.magpie.action.copy_gateway")).Key("magpie-copy-gw").
				OnClick(func() { s.copyMagpieGatewayURL() })
		})
		cardDivider()
		hRow(t.Space.Rel.Tight, func() {
			vGrow(t.Space.Rel.Atomic, func() {
				ui.Text(tr("services.magpie.cli_label")).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true))
				ui.Text(cliCmd).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.MinWidth(0)).Selectable()
			}).Style(style.MinWidth(0))
			cardGhostIconButton(remixicon.Copy, tr("services.magpie.action.copy_cmd")).Key("magpie-copy-cli").
				OnClick(func() { s.copyMagpieCLICommand() })
		})
	}).Key("magpie-info-box")

	if s.magpie.openFailed {
		compactNotice(design.StateWarning, tr("services.magpie.dialog.open_failed_hint"))
	}
}

func (s *viewState) renderMagpieDialogActions() {
	st := s.magpie.lastStatus
	hasMagpie := st.Installed || st.Running
	importLink := s.effectiveMagpieImportLink(st)

	button(tr("common.close")).Key("magpie-close").OnClick(func() {
		s.magpie.dialogOpen = false
		s.notify()
	})

	if strings.TrimSpace(st.GatewayError) != "" || importLink == "" {
		return
	}

	if !hasMagpie {
		outlineButton(tr("services.magpie.action.try_open")).Key("magpie-try-open").OnClick(func() {
			s.openMagpieExternalURL(importLink, s.handleMagpieDeepLinkResult)
		})
		trailingIconButton(design.ButtonPrimary, tr("services.magpie.action.download"), remixicon.ArrowUpRight).Key("magpie-download").OnClick(func() {
			s.openMagpieExternalURL(core.MagpieWebsiteURL, func(err error) {
				if err != nil {
					s.enqueueErrorToast(l10n.TR("services.magpie.toast.website_failed"))
					s.notify()
					return
				}
				s.enqueueStatusToast(l10n.TR("services.magpie.toast.website_opened"))
				s.notify()
			})
		})
		return
	}

	primaryLabel := tr("services.magpie.action.connect")
	switch {
	case st.ProviderConfigured && (!st.ProviderURLMatches || !st.ProviderCurrentExposed):
		primaryLabel = tr("services.magpie.action.update")
	case st.ProviderConfigured:
		primaryLabel = tr("services.magpie.action.reopen")
	}
	leadingIconButton(design.ButtonPrimary, magpieBrandIcon, primaryLabel).Key("magpie-primary").OnClick(func() {
		s.openMagpieExternalURL(importLink, s.handleMagpieDeepLinkResult)
	})
}
