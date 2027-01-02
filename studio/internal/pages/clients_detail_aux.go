package pages

import (
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func formatClientRouteDisplay(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "current" || trimmed == core.LocalGatewayCurrentModel {
		return tr("services.gateway.badge.current")
	}
	return trimmed
}

func (s *viewState) cliNeedsLinkForShortcut() bool {
	if s.cliLink.loaded {
		st := s.cliLink.status.State
		return st != core.CLILinkLinked && st != core.CLILinkNotBundled
	}
	if s.service == nil {
		return false
	}
	if s.win == nil {
		s.cliLink.status, s.cliLink.loaded = s.service.CLILinkStatus(), true
		st := s.cliLink.status.State
		return st != core.CLILinkLinked && st != core.CLILinkNotBundled
	}
	if !s.cliLink.loading {
		s.refreshCLILinkAsync()
	}
	return false
}

func (s *viewState) renderClientLosslessHint(cs core.ClientStatus) {
	if !cs.CanRestore {
		return
	}
	t := design.TokensOf()
	cardDivider()
	hRow(t.Space.Rel.Atomic, func() {
		svgGlyph(remixicon.Check, 13, t.Color.Success.Fg)
		prettyText(tr("services.clients.inspector.lossless_hint")).Key("clients-inspector-lossless-hint").Style(sy.FontSize(t.Type.Caption), sy.TextColor(t.Color.FgSecondary), svcGrow0)
	}).Style(svcFill0, sy.Align(sy.Center))
}

func (s *viewState) renderClientLaunchCLILinkHint(clientID, launchCmd string) {
	if !strings.HasPrefix(strings.TrimSpace(launchCmd), "inferyard ") || !s.cliNeedsLinkForShortcut() {
		return
	}
	t := design.TokensOf()
	hWrapCenter(t.Space.Rel.Tight, func() {
		svgGlyph(remixicon.TriangleAlert, 13, t.Color.Warning.Fg)
		ui.Text(tr("services.clients.cli_not_linked_hint")).Style(svcGrow0, sy.FontSize(t.Type.Caption), sy.TextColor(t.Color.FgSecondary))
		inlineButton(design.ButtonLink, tr("services.clients.cli_link_action")).
			Key("client-launch-link-cli-" + clientID).
			OnClick(s.act(func() {
				s.clients.detailOpen = false
				s.openSettingsTab(settingsTabDesktop)
			}))
	}).Key("client-launch-cli-hint-" + clientID).Style(svcFill0)
}
