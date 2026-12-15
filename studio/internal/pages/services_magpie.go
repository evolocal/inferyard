package pages

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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
	if s.gatewayStatus.BaseURL != "" || len(s.gatewayStatus.Routes) > 0 || s.gatewayStatus.CurrentTarget != nil {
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
	return cmp.Or(
		strings.TrimSpace(st.GatewayBaseURL),
		strings.TrimSpace(s.gatewayStatusSnapshot().BaseURL),
		fmt.Sprintf("http://127.0.0.1:%d/v1", core.LocalGatewayDefaultPort),
	)
}

func (s *viewState) effectiveMagpieImportLink(st core.MagpieStatus) string {
	return cmp.Or(strings.TrimSpace(st.ImportDeepLink), core.MagpieImportDeepLink(s.effectiveMagpieGatewayURL(st)))
}

func (s *viewState) effectiveMagpieCLICommand(st core.MagpieStatus) string {
	return cmp.Or(strings.TrimSpace(st.CLICommand), core.MagpieCLICommand(s.effectiveMagpieGatewayURL(st), st.ProviderConfigured))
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
		return
	}
	s.magpie.openFailed = false
	s.enqueueStatusToast(l10n.TR("services.magpie.toast.opened"))
}

func (s *viewState) openMagpieExternalURL(c *ui.Context, rawURL string, onDone func(error)) {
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

func (s *viewState) copyMagpieGatewayURL(c *ui.Context) {
	s.copyToClipboardKeys(c, s.effectiveMagpieGatewayURL(s.magpie.lastStatus), "services.magpie.toast.gateway_copied", "services.usage.toast.copy_failed")
}

func (s *viewState) copyMagpieCLICommand(c *ui.Context) {
	s.copyToClipboardKeys(c, s.effectiveMagpieCLICommand(s.magpie.lastStatus), "services.magpie.toast.cmd_copied", "services.usage.toast.copy_failed")
}

func (s *viewState) renderServicesMagpieButton(c *ui.Context) {
	label := tr(c, "services.magpie.connect")
	if s.magpie.detecting && !s.magpie.dialogOpen {
		secondaryActionButton(c.Key("services-connect-magpie"), label, true).
			Shrink(0).Disabled(true)
		return
	}
	leadingIconButton(c.Key("services-connect-magpie"), components.ButtonOutline, magpieBrandIcon, label).
		Shrink(0).OnClick(s.startMagpieConnect)
}

func (s *viewState) usageMagpieSection(c *ui.Context) {
	t := tokens(c)
	gatewaySummary := s.effectiveMagpieGatewayURL(s.magpie.lastStatus) + " · " + core.LocalGatewayCurrentModel
	applyMaterial(c, ui.Column(c.Key("service-usage-magpie")).FillWidth().Gap(t.Density.Tight).Padding(t.Density.Stack), materialInset).Children(func() {
		hRow(c, t.Density.Row, func() {
			vGrow(c, 2, func() {
				balancedText(c, tr(c, "services.magpie.drawer.title")).Bold().FontSize(t.Type.Section).MinWidth(0)
				ui.Text(c, gatewaySummary).Font("monospace").FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).MinWidth(0).Selectable()
			}).MinWidth(0)
			hShrink(c, t.Density.Row, func() {
				outlineIconButton(c.Key("usage-magpie-copy-cmd"), remixicon.Copy, tr(c, "services.magpie.copy_cmd")).
					OnClick(func() { s.copyMagpieCLICommand(c) })
				actionLabel := tr(c, "services.magpie.drawer.action")
				if s.magpie.detecting && !s.magpie.dialogOpen {
					secondaryActionButton(c.Key("usage-magpie-connect"), actionLabel, true).
						Shrink(0).Disabled(true)
				} else {
					leadingIconButton(c.Key("usage-magpie-connect"), components.ButtonOutline, magpieBrandIcon, actionLabel).
						Shrink(0).OnClick(s.startMagpieConnect)
				}
			})
		})
	})
}

func (s *viewState) magpieConnectDialog(c *ui.Context) {
	title := tr(c, "services.magpie.dialog.title")
	studioDialogWidth(c.Key("magpie-connect-dialog"), &s.magpie.dialogOpen, components.DialogOptions{Label: title}, c.Theme().Space(132), func(panel ui.Element) {
		panel.Children(func() {
			design.DialogScrollScaffold(c, "dlg-scroll-magpie-connect",
				func() { s.renderMagpieDialogHeader(c, title) },
				func() { s.renderMagpieDialogBody(c) },
				func() { s.renderMagpieDialogActions(c) },
			)
		})
	})
}

func magpieStatusBadgeInfo(c *ui.Context, st core.MagpieStatus) (string, stateKind) {
	switch {
	case !st.Installed && !st.Running:
		return tr(c, "services.magpie.status.not_found"), stateWarning
	case st.ProviderConfigured && st.ProviderEnabled && st.ProviderURLMatches:
		return tr(c, "services.magpie.status.ready"), stateSuccess
	case st.ProviderConfigured && !st.ProviderEnabled:
		return tr(c, "services.magpie.status.provider_disabled"), stateWarning
	case st.ProviderConfigured && !st.ProviderURLMatches:
		return tr(c, "services.magpie.status.needs_update"), stateWarning
	default:
		return tr(c, "services.magpie.status.needs_connect"), stateInfo
	}
}

func (s *viewState) renderMagpieDialogHeader(c *ui.Context, title string) {
	t := tokens(c)
	badgeText, badgeKind := magpieStatusBadgeInfo(c, s.magpie.lastStatus)
	hRow(c, t.Density.Stack, func() {
		brandIconBox(c, 32, t.Radius.SM, func() {
			ui.Icon(c, svgBrandMagpie).Size(20, 20).Shrink(0).TextColor(t.Color.FgPrimary)
		})
		hWrap(c, t.Density.Row, func() {
			heading(c, title, 2)
			inlineBadge(c, badgeText, badgeKind, badgeOptions{Size: sizeSM, Style: badgeSoft})
		}).Grow(1).MinWidth(0)
		refreshIconButton(c.Key("magpie-dialog-refresh"), tr(c, "services.magpie.action.recheck"), s.magpie.detecting).
			Disabled(s.magpie.detecting).OnClick(s.refreshMagpieStatus)
	})
}

func (s *viewState) renderMagpieStepRow(c *ui.Context, stepNum string, done bool, text string) {
	t := tokens(c)
	hRow(c, t.Density.Row, func() {
		badgeSize := float32(20)
		bg, fg, bdr := brandIconTileBg(c), t.Color.FgSecondary, t.Color.BorderSubtle
		if done {
			sc := stateScale(c, stateSuccess)
			bg, fg, bdr = sc.SubtleBg, sc.Fg, ui.Color{}
		}
		ui.Box(c).Size(badgeSize, badgeSize).Radius(t.Radius.Full).Shrink(0).Background(bg).Border(1, bdr).
			AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if done {
				components.Icon(c, remixicon.Check).Size(12, 12).TextColor(fg)
			} else {
				ui.Text(c, stepNum).FontSize(t.Type.Caption).FontWeight(600).FontFeatures("tnum").TextColor(fg)
			}
		})
		txtColor := pick(done, t.Color.FgPrimary, t.Color.FgSecondary)
		prettyText(c, text).FontSize(t.Type.Body).TextColor(txtColor).Grow(1).MinWidth(0)
	})
}

func (s *viewState) renderMagpieDialogBody(c *ui.Context) {
	t, st := tokens(c), s.magpie.lastStatus
	hasMagpie := st.Installed || st.Running
	providerReady := st.ProviderConfigured && st.ProviderEnabled && st.ProviderURLMatches

	step1Text := tr(c, "services.magpie.step1.missing")
	if hasMagpie {
		if v := strings.TrimSpace(st.Version); v != "" {
			step1Text = trf(c, "services.magpie.step1.found_version", "version", v)
		} else {
			step1Text = tr(c, "services.magpie.step1.found")
		}
	}

	step2Text := tr(c, "services.magpie.step2.connect")
	switch {
	case providerReady:
		step2Text = tr(c, "services.magpie.step2.ready")
	case st.ProviderConfigured && !st.ProviderEnabled:
		step2Text = tr(c, "services.magpie.step2.disabled")
	case st.ProviderConfigured && !st.ProviderURLMatches:
		step2Text = tr(c, "services.magpie.step2.update")
	case !hasMagpie:
		step2Text = tr(c, "services.magpie.step2.after_download")
	}

	vStack(c.Key("magpie-guide-steps"), t.Density.Row, func() {
		s.renderMagpieStepRow(c, "1", hasMagpie, step1Text)
		s.renderMagpieStepRow(c, "2", providerReady, step2Text)
		s.renderMagpieStepRow(c, "3", false, tr(c, "services.magpie.step3.use_current"))
	})

	gatewayURL := s.effectiveMagpieGatewayURL(st)
	gatewaySummary := gatewayURL + " · " + core.LocalGatewayCurrentModel
	cliCmd := s.effectiveMagpieCLICommand(st)
	sunkenColumn(c.Key("magpie-dialog-cli-box"), t.Density.Row, t.Density.Stack, t.Density.Row, func() {
		hRow(c, t.Density.Row, func() {
			vGrow(c, 2, func() {
				ui.Text(c, tr(c, "services.magpie.gateway_label")).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
				ui.Text(c, gatewaySummary).Font("monospace").FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).MinWidth(0).Selectable()
			}).MinWidth(0)
			outlineIconButton(c.Key("magpie-dialog-copy-gateway"), remixicon.Copy, tr(c, "services.magpie.action.copy_gateway")).
				OnClick(func() { s.copyMagpieGatewayURL(c) })
		})
		cardDivider(c)
		hRow(c, t.Density.Row, func() {
			vGrow(c, 2, func() {
				ui.Text(c, tr(c, "services.magpie.cli_label")).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
				ui.Text(c, cliCmd).Font("monospace").FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).MinWidth(0).Selectable()
			}).MinWidth(0)
			outlineIconButton(c.Key("magpie-dialog-copy-cmd"), remixicon.Copy, tr(c, "services.magpie.action.copy_cmd")).
				OnClick(func() { s.copyMagpieCLICommand(c) })
		})
	})

	if s.magpie.openFailed {
		compactNotice(c, stateWarning, tr(c, "services.magpie.dialog.open_failed_hint"))
	}
}

func (s *viewState) renderMagpieDialogActions(c *ui.Context) {
	st := s.magpie.lastStatus
	hasMagpie := st.Installed || st.Running
	importLink := s.effectiveMagpieImportLink(st)

	button(c.Key("magpie-dialog-close"), tr(c, "common.close")).OnClick(func() {
		s.magpie.dialogOpen = false
	})

	if !hasMagpie {
		outlineButton(c.Key("magpie-dialog-try-open"), tr(c, "services.magpie.action.try_open")).OnClick(func() {
			s.openMagpieExternalURL(c, importLink, s.handleMagpieDeepLinkResult)
		})
		trailingIconButton(c.Key("magpie-dialog-download"), components.ButtonPrimary, tr(c, "services.magpie.action.download"), remixicon.ArrowUpRight).OnClick(func() {
			s.openMagpieExternalURL(c, core.MagpieWebsiteURL, func(err error) {
				if err != nil {
					s.enqueueErrorToast(l10n.TR("services.magpie.toast.website_failed"))
					return
				}
				s.enqueueStatusToast(l10n.TR("services.magpie.toast.website_opened"))
			})
		})
		return
	}

	primaryLabel := tr(c, "services.magpie.action.connect")
	switch {
	case st.ProviderConfigured && !st.ProviderURLMatches:
		primaryLabel = tr(c, "services.magpie.action.update")
	case st.ProviderConfigured:
		primaryLabel = tr(c, "services.magpie.action.reopen")
	}
	leadingIconButton(c.Key("magpie-dialog-open-import"), components.ButtonPrimary, magpieBrandIcon, primaryLabel).OnClick(func() {
		s.openMagpieExternalURL(c, importLink, s.handleMagpieDeepLinkResult)
	})
}
