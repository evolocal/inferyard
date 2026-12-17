package pages

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type cliLinkUIState struct {
	loaded  bool
	loading bool
	busy    bool
	status  core.CLILinkStatus
}

func (s *viewState) ensureCLILinkStatus() (core.CLILinkStatus, bool) {
	if s.service == nil {
		return core.CLILinkStatus{State: core.CLILinkNotBundled}, false
	}
	if s.cliLink.loaded {
		return s.cliLink.status, false
	}
	if s.win == nil {
		s.cliLink.status = s.service.CLILinkStatus()
		s.cliLink.loaded = true
		return s.cliLink.status, false
	}
	if !s.cliLink.loading {
		s.refreshCLILinkAsync()
	}
	return s.cliLink.status, true
}

func (s *viewState) refreshCLILinkAsync() {
	if s.service == nil || s.cliLink.loading || s.cliLink.busy {
		return
	}
	s.cliLink.loading = true
	svc := s.service
	go func() {
		st := svc.CLILinkStatus()
		s.updateViewIfActive(func() {
			s.cliLink.status = st
			s.cliLink.loaded = true
			s.cliLink.loading = false
		})
	}()
}

func (s *viewState) installCLILink(c *ui.Context) {
	s.runCLILinkAction(c, (*core.Service).InstallCLILink)
}

func (s *viewState) takeoverCLILink(c *ui.Context) {
	s.runCLILinkAction(c, (*core.Service).TakeoverStandaloneCLI)
}

func (s *viewState) runCLILinkAction(c *ui.Context, action func(*core.Service) (core.CLILinkStatus, *core.ApiError)) {
	if s.service == nil || s.cliLink.busy {
		return
	}
	loc := contextLocale(c)
	s.cliLink.busy = true
	svc := s.service
	go func() {
		st, apiErr := action(svc)
		s.updateViewIfActive(func() {
			s.cliLink.busy = false
			s.cliLink.status = st
			s.cliLink.loaded = true
			s.notifyCLILinkActionResult(loc, st, apiErr)
		})
	}()
}

func (s *viewState) notifyCLILinkActionResult(loc string, st core.CLILinkStatus, apiErr *core.ApiError) {
	if apiErr != nil {
		detail := cmp.Or(stringDetail(apiErr.Details, "detail"), apiErr.Error())
		s.enqueueErrorToast(l10n.Tf(loc, "settings.cli.toast.install_failed", "error", detail))
		return
	}
	switch st.State {
	case core.CLILinkLinked:
		if file := cliLinkDisplayProfileFile(st); file != "" {
			s.enqueueStatusToast(l10n.Tf(loc, "settings.cli.toast.linked_profile_updated", "file", file))
		} else {
			s.enqueueStatusToast(l10n.T(loc, "settings.cli.toast.linked"))
		}
	case core.CLILinkLinkedNotInPATH:
		s.enqueueStatusToast(l10n.Tf(loc, "settings.cli.toast.linked_not_in_path", "dir", cliLinkDisplayDir(st.LinkPath)))
	case core.CLILinkConflict:
		s.enqueueErrorToast(l10n.Tf(loc, "settings.cli.toast.conflict_remains", "path", cliLinkConflictPath(st)))
	default:
		s.enqueueErrorToast(l10n.Tf(loc, "settings.cli.toast.install_failed", "error", string(st.State)))
	}
}

func (s *viewState) isCLIDevBuild() bool {
	ver := strings.TrimSpace(core.Version)
	if ver == "" || strings.EqualFold(ver, "dev") {
		return true
	}
	return s.service != nil && s.service.BoundPaths() != nil
}

func cliLinkCanTakeover(st core.CLILinkStatus) bool {
	return len(st.Conflicts) > 0 && st.Conflicts[0].CanTakeover
}

func cliLinkConflictPath(st core.CLILinkStatus) string {
	if len(st.Conflicts) > 0 && strings.TrimSpace(st.Conflicts[0].Path) != "" {
		return st.Conflicts[0].Path
	}
	return cmp.Or(strings.TrimSpace(st.ActivePath), strings.TrimSpace(st.LinkPath))
}

func cliLinkDisplayDir(linkPath string) string {
	if trimmed := strings.TrimSpace(linkPath); trimmed != "" {
		return filepath.Dir(trimmed)
	}
	return "~/.local/bin"
}

func cliLinkDisplayProfileFile(st core.CLILinkStatus) string {
	target := strings.TrimSpace(st.PathConfigFile)
	if target == "" {
		return ""
	}
	cleanTarget := filepath.Clean(target)
	homes := make([]string, 0, 2)
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		homes = append(homes, filepath.Clean(home))
	}
	if link := strings.TrimSpace(st.LinkPath); link != "" {
		binDir := filepath.Dir(filepath.Clean(link))
		localDir := filepath.Dir(binDir)
		if filepath.Base(binDir) == "bin" && filepath.Base(localDir) == ".local" {
			if linkHome := filepath.Dir(localDir); linkHome != "" && linkHome != localDir {
				homes = append(homes, linkHome)
			}
		}
	}
	for _, home := range homes {
		if cleanTarget == home {
			return "~"
		}
		if strings.HasPrefix(cleanTarget, home+string(filepath.Separator)) {
			return "~" + filepath.ToSlash(cleanTarget[len(home):])
		}
	}
	return target
}

func cliSettingCopy(c *ui.Context, st core.CLILinkStatus, loading, isDevBuild bool) (badgeLabel string, badgeKind stateKind, desc string, descState stateKind) {
	if loading {
		return "", stateNeutral, tr(c, "settings.cli.status.checking"), stateNeutral
	}
	switch st.State {
	case core.CLILinkLinked:
		path := cmp.Or(st.ActivePath, st.LinkPath, st.BundledPath)
		return tr(c, "settings.cli.badge.linked"), stateSuccess, trf(c, "settings.cli.status.linked", "path", path), stateNeutral
	case core.CLILinkLinkedNotInPATH:
		path := cmp.Or(st.LinkPath, st.BundledPath)
		return tr(c, "settings.cli.badge.path_needed"), stateWarning,
			trf(c, "settings.cli.status.linked_not_in_path", "path", path, "dir", cliLinkDisplayDir(path)), stateWarning
	case core.CLILinkNotInstalled:
		return tr(c, "settings.cli.badge.not_linked"), stateNeutral, tr(c, "settings.cli.status.not_installed"), stateNeutral
	case core.CLILinkStaleLink:
		return tr(c, "settings.cli.badge.stale"), stateWarning, tr(c, "settings.cli.status.stale"), stateWarning
	case core.CLILinkConflict:
		path := cliLinkConflictPath(st)
		if ver := strings.TrimPrefix(strings.TrimSpace(st.ActiveVersion), "v"); ver != "" {
			return tr(c, "settings.cli.badge.conflict"), stateWarning,
				trf(c, "settings.cli.status.conflict_version", "path", path, "version", ver), stateWarning
		}
		return tr(c, "settings.cli.badge.conflict"), stateWarning,
			trf(c, "settings.cli.status.conflict", "path", path), stateWarning
	default:
		if isDevBuild {
			return "", stateNeutral, tr(c, "settings.cli.status.not_bundled"), stateNeutral
		}
		return "", stateNeutral, tr(c, "settings.cli.status.missing_release"), stateWarning
	}
}

func (s *viewState) cliSettingRow(c *ui.Context) {
	t := tokens(c)
	st, loading := s.ensureCLILinkStatus()
	badgeLabel, badgeKind, desc, descState := cliSettingCopy(c, st, loading, s.isCLIDevBuild())
	showActions := s.service != nil && !loading && st.State != core.CLILinkNotBundled

	ui.Row(c.Key("settings-cli-row")).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Section).Children(func() {
		ui.Column(c).Grow(1).MinWidth(180).Gap(t.Space.Rel.Atomic).Children(func() {
			hWrap(c, t.Space.Rel.Tight, func() {
				balancedText(c, tr(c, "settings.cli.title")).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary)
				if badgeLabel != "" {
					smBadge(c, badgeLabel, badgeKind, badgeSoft)
				}
			})
			if desc != "" {
				descColor := t.Color.FgSecondary
				if descState != stateNeutral {
					descColor = stateColor(c, descState)
				}
				prettyText(c, desc).FontSize(t.Type.Caption).TextColor(descColor)
			}
		})
		if showActions {
			ui.Row(c.Key("settings-cli-actions")).Shrink(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				s.cliSettingActions(c, st)
			})
		}
	})
}

func (s *viewState) cliSettingActions(c *ui.Context, st core.CLILinkStatus) {
	switch st.State {
	case core.CLILinkNotInstalled, core.CLILinkStaleLink:
		primaryActionButton(c, tr(c, "settings.cli.action.install"), s.cliLink.busy).
			Disabled(s.cliLink.busy).
			OnClick(func() { s.installCLILink(c) })
	case core.CLILinkConflict:
		if cliLinkCanTakeover(st) {
			primaryActionButton(c, tr(c, "settings.cli.action.takeover"), s.cliLink.busy).
				Disabled(s.cliLink.busy).
				OnClick(func() { s.takeoverCLILink(c) })
		}
	case core.CLILinkLinkedNotInPATH:
		if st.CanAutoConfigurePATH {
			primaryActionButton(c, tr(c, "settings.cli.action.configure_path"), s.cliLink.busy).
				Disabled(s.cliLink.busy).
				OnClick(func() { s.installCLILink(c) })
		}
		if strings.TrimSpace(st.PathExportHint) != "" {
			inlineButton(c, components.ButtonOutline, tr(c, "settings.cli.action.copy_path")).
				OnClick(func() {
					s.copyToClipboardKeys(c, st.PathExportHint, "settings.cli.toast.path_copied", "settings.cli.toast.path_copy_failed")
				})
		}
	}
	refreshIconButton(c, tr(c, "settings.cli.action.refresh"), s.cliLink.loading).
		Disabled(s.cliLink.loading || s.cliLink.busy).
		OnClick(func() { s.refreshCLILinkAsync() })
}
