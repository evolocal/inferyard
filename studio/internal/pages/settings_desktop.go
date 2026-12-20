package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) syncMinimizeToTrayIfNeeded() error {
	if s.appliedMinimizeToTray == s.minimizeToTray {
		return nil
	}
	if s.applyMinimizeToTray != nil {
		if err := s.applyMinimizeToTray(s.minimizeToTray); err != nil {
			s.minimizeToTray, s.trayUnavailable = s.appliedMinimizeToTray, true
			return err
		}
		s.trayUnavailable = false
	}
	s.appliedMinimizeToTray = s.minimizeToTray
	return nil
}

func (s *viewState) loadTraySettings(v core.SettingsResponse) {
	s.loadNotificationSettings(v)
	if !s.keepServicesPersist.saving {
		s.keepServicesOnQuit = core.EffectiveKeepServicesOnQuitValue(v.Settings)
		if v.Settings.KeepServicesOnQuit == nil {
			s.keepServicesOnQuit = v.Effective.KeepServicesOnQuit
		}
	}
	if s.minimizeToTrayPersist.saving {
		return
	}
	if v.Settings.MinimizeToTray && s.trayUnavailable {
		s.minimizeToTray = false
		return
	}
	s.minimizeToTray = v.Settings.MinimizeToTray
	_ = s.syncMinimizeToTrayIfNeeded()
}

func (s *viewState) traySettingRows() {
	enabled := bindSettingDraft(s.minimizeToTray, func(next bool) {
		if !s.trayUnavailable {
			s.changeMinimizeToTray(next)
		}
	})
	trayDisabledReason := pick(s.trayUnavailable, tr("settings.tray.unavailable"), "")
	labeledSwitchRowDisabledKeyed("settings-minimize-to-tray", tr("settings.tray.minimize_label"), tr("settings.tray.minimize_desc"), tr("settings.tray.switch_label"), trayDisabledReason, enabled, s.trayUnavailable)
	cardDivider()
	keep := bindSettingDraft(s.keepServicesOnQuit, s.changeKeepServicesOnQuit)
	labeledSwitchRowKeyed("settings-keep-services-on-quit", tr("settings.keep_services.label"), tr("settings.keep_services.desc"), tr("settings.keep_services.switch_label"), keep)
	cardDivider()
	s.notificationModeSettingRow()
}

func (s *viewState) changeMinimizeToTray(enabled bool) {
	if enabled == s.minimizeToTray {
		return
	}
	if s.applyMinimizeToTray != nil {
		if err := s.applyMinimizeToTray(enabled); err != nil {
			s.trayUnavailable = true
			s.failure, s.failurePage = &core.ApiError{Code: "tray_unavailable", Message: l10n.TR("settings.tray.unavailable")}, s.selected
			return
		}
		s.trayUnavailable = false
	}
	s.minimizeToTray, s.appliedMinimizeToTray = enabled, enabled
	s.minimizeToTrayPersist.persist(s, settingPersistSpec[bool]{
		key: "minimize_to_tray", value: enabled, flushOnCancel: true, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.MinimizeToTray, s.settings.Effective.MinimizeToTray = saved.Settings.MinimizeToTray, saved.Settings.MinimizeToTray
		},
		apply: func(resp core.SettingsResponse) {
			s.minimizeToTray = resp.Settings.MinimizeToTray
			_ = s.syncMinimizeToTrayIfNeeded()
		},
		rollback: func(*core.SettingsResponse, bool) {
			s.minimizeToTray = s.settings.Settings.MinimizeToTray
			_ = s.syncMinimizeToTrayIfNeeded()
		},
	})
}

func (s *viewState) waitMinimizeToTrayPersist() { s.minimizeToTrayPersist.wait() }

func (s *viewState) changeKeepServicesOnQuit(enabled bool) {
	if enabled == s.keepServicesOnQuit {
		return
	}
	s.keepServicesOnQuit = enabled
	s.keepServicesPersist.persist(s, settingPersistSpec[bool]{
		key: "keep_services_on_quit", value: enabled, flushOnCancel: true, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.KeepServicesOnQuit, s.settings.Effective.KeepServicesOnQuit = saved.Settings.KeepServicesOnQuit, saved.Effective.KeepServicesOnQuit
		},
		apply:    func(resp core.SettingsResponse) { s.keepServicesOnQuit = resp.Effective.KeepServicesOnQuit },
		rollback: func(*core.SettingsResponse, bool) { s.keepServicesOnQuit = s.settings.Effective.KeepServicesOnQuit },
	})
}

func (s *viewState) waitKeepServicesPersist() { s.keepServicesPersist.wait() }

func (s *viewState) loadProxySettings(v core.SettingsResponse) {
	s.downloadProxy = strings.TrimSpace(emptyText(v.Settings.DownloadProxy))
}

func (s *viewState) proxyEdited() bool {
	return strings.TrimSpace(s.downloadProxy) != strings.TrimSpace(emptyText(s.settings.Settings.DownloadProxy))
}

func (s *viewState) proxyValid() bool { return downloadProxyErrorFor("", s.downloadProxy) == "" }
func (s *viewState) canSaveProxy() bool {
	return s.settingsLoaded && !s.busy && s.proxyEdited() && s.proxyValid()
}

func downloadProxyErrorFor(locale, raw string) string {
	if trimmed := strings.TrimSpace(raw); trimmed != "" && !core.ValidateDownloadProxy(trimmed) {
		return l10n.T(locale, "settings.proxy.invalid")
	}
	return ""
}

func (s *viewState) syncSavedProxy(patch map[string]json.RawMessage, submitted settingDraft, value core.SettingsResponse) {
	if _, ok := patch["download_proxy"]; ok {
		if strings.TrimSpace(s.downloadProxy) == strings.TrimSpace(submitted.downloadProxy) {
			s.loadProxySettings(value)
		}
		s.syncHFMirrorNetworkConfig(value)
	}
}

func (s *viewState) saveProxySettings() {
	if !s.canSaveProxy() {
		return
	}
	var value any
	if trimmed := strings.TrimSpace(s.downloadProxy); trimmed != "" {
		value = strings.TrimRight(trimmed, "/")
	}
	raw, _ := json.Marshal(value)
	s.applySettingsPatch("save-proxy", map[string]json.RawMessage{"download_proxy": raw}, tr("settings.proxy.saved"))
}

func (s *viewState) proxySettingRows() {
	t := design.TokensOf()
	bindSignal(&s.downloadProxy, true)
	errMsg := downloadProxyErrorFor(design.ContextLocale(), s.downloadProxy)
	vStack(t.Space.Rel.Tight, func() {
		vStack(t.Space.Scale.Zero, func() {
			hWrap(t.Space.Rel.Tight, func() {
				balancedText(tr("settings.proxy.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0))
				if s.proxyEdited() {
					smBadge(tr("common.unsaved_changes"), design.StateWarning, badgeSoft)
				}
			}).Style(style.MinHeight(badgeRowMinHeight()))
			prettyText(tr("settings.proxy.description")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		})
		hWrap(t.Space.Rel.Tight, func() {
			studioTextBox(&s.downloadProxy, design.TextBoxOptions{
				Placeholder: "http://127.0.0.1:7890",
				OnSubmit: func() {
					s.saveProxySettings()
					s.notify()
				},
			}).Style(style.Grow(1), style.MinWidth(220)).Label(tr("settings.proxy.url_label"))
			button(tr("settings.proxy.clear")).Style(style.NoShrink(true)).Disabled(s.busy || (strings.TrimSpace(s.downloadProxy) == "" && s.settings.Settings.DownloadProxy == nil)).OnClick(func() {
				s.downloadProxy = ""
				if s.settings.Settings.DownloadProxy != nil {
					s.applySettingsPatch("save-proxy", map[string]json.RawMessage{"download_proxy": json.RawMessage("null")}, tr("settings.proxy.cleared"))
				}
				s.notify()
			})
			primaryActionButton(tr("settings.proxy.save"), s.actionBusy("save-proxy")).Style(style.NoShrink(true)).Disabled(!s.canSaveProxy()).OnClick(func() { s.saveProxySettings(); s.notify() })
		})
		stableFieldMessageSlot("", errMsg)
	})
}

func (s *viewState) nodeCleanupDangerRows() {
	visible := s.remoteView() || len(s.nodes.snapshots) > 1 || s.hasCachedRemoteReports()
	collapseReveal("settings-node-cleanup", visible, design.TokensOf().Space.Rel.Group, func() {
		node := s.activeNode()
		cleanCurrentDisabled := s.busy || !node.Online || (node.Record.NodeID == core.LocalNodeID && !s.canCleanWorkspaceArtifacts())
		ui.Column().Key("settings-node-cleanup-rows").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(design.TokensOf().Space.Rel.Group), sizeHeightTransition()).Children(func() {
			cardDivider()
			ui.Column().Key("settings-node-cleanup-current").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
				cardSettingRow(tr("nodes.settings.cleanup_title"), trf("nodes.settings.clean_current_desc", "node", nodeDisplayName(node)), func() {
					quietDangerButton(tr("nodes.settings.clean_current")).Disabled(cleanCurrentDisabled).OnClick(func() {
						if node.Record.NodeID == core.LocalNodeID {
							s.cleanArtifactsConfirm = true
						} else {
							s.nodes.cleanNodeConfirm = true
						}
						s.notify()
					})
				})
			})
			cardDivider()
			ui.Column().Key("settings-node-cleanup-cache").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
				cardSettingRow(tr("nodes.settings.clean_cache_title"), tr("nodes.settings.clean_cache_desc"), func() {
					quietDangerButton(tr("nodes.settings.clean_cache")).Disabled(s.busy).OnClick(func() { s.nodes.cleanCacheConfirm = true; s.notify() })
				})
			})
		})
	})
}

func (s *viewState) nodeCleanupDialogs() {
	nodeName := nodeDisplayName(s.activeNode())
	confirmAlertDialog(&s.nodes.cleanNodeConfirm, tr("nodes.settings.cleanup_title"), trf("nodes.settings.clean_node_title", "node", nodeName), tr("nodes.settings.clean_node_message"), tr("nodes.settings.clean_current"), "", true, s.cleanCurrentRemoteNode)
	confirmAlertDialog(&s.nodes.cleanCacheConfirm, tr("nodes.settings.clean_cache_title"), tr("nodes.settings.clean_cache_title"), tr("nodes.settings.clean_cache_message"), tr("nodes.settings.clean_cache"), "", true, s.cleanRemoteReportCache)
}

func (s *viewState) cleanCurrentRemoteNode() {
	nodeID := s.activeNode().Record.NodeID
	if nodeID == core.LocalNodeID {
		return
	}
	s.workAs("clean-remote-node", func() (string, *core.ApiError) {
		clean := s.nodes.cleanNodeFn
		if clean == nil && s.service != nil {
			clean = s.service.CleanNodeWorkspace
		}
		if clean == nil {
			return "", core.Err("not_found")
		}
		_, err := clean(s.nodeContext(), nodeID)
		if err == nil {
			s.syncNodeStateFromBG(false)
		}
		return l10n.TR("nodes.settings.clean_done"), err
	})
}

func (s *viewState) cleanRemoteReportCache() {
	clean := s.nodes.cleanReportCacheFn
	if clean == nil && s.service != nil {
		clean = s.service.CleanRemoteReportCache
	}
	if clean == nil {
		return
	}
	s.workAs("clean-remote-report-cache", func() (string, *core.ApiError) {
		_, err := clean()
		if err == nil {
			repSnap := s.captureUnifiedReportsSnapshot()
			s.updateViewIfActive(func() {
				s.nodes.remoteReportExclusivities = nil
				s.applyNodeStateSnapshot(repSnap)
			})
		}
		return l10n.TR("nodes.settings.cache_clean_done"), err
	})
}

func (s *viewState) canCleanWorkspaceArtifacts() bool {
	if s.busy || s.actionBusy("clean-workspace-artifacts") || s.running() != nil {
		return false
	}
	if s.cleanWorkspaceArtifactsFn != nil {
		return true
	}
	if s.service == nil {
		return false
	}
	return s.service.BoundPaths() != nil || (emptyText(s.settings.Effective.WorkspaceRoot) != "" && s.ready.Workspace.Initialized)
}

func (s *viewState) cleanWorkspaceArtifactsButton() {
	quietDangerButton(tr("settings.workspace.cleanup.action")).Disabled(!s.canCleanWorkspaceArtifacts()).
		OnClick(func() { s.cleanArtifactsConfirm = true; s.notify() })
}

func (s *viewState) cleanWorkspaceArtifactsDialog() {
	title := tr("settings.workspace.cleanup.title")
	confirmAlertDialog(&s.cleanArtifactsConfirm, title, title, tr("settings.workspace.cleanup.message"), tr("settings.workspace.cleanup.confirm"), "", true, s.cleanWorkspaceArtifacts)
}

func (s *viewState) cleanWorkspaceArtifacts() {
	if !s.canCleanWorkspaceArtifacts() {
		return
	}
	doneMsg := l10n.TR("settings.workspace.cleanup.done")
	s.workAs("clean-workspace-artifacts", func() (string, *core.ApiError) {
		var apiErr *core.ApiError
		if s.cleanWorkspaceArtifactsFn != nil {
			_, apiErr = s.cleanWorkspaceArtifactsFn()
		} else {
			_, apiErr = s.service.CleanWorkspaceArtifacts()
		}
		if apiErr != nil {
			return "", apiErr
		}
		s.cleanArtifactsSeq.Add(1)
		s.bumpSettingsEpoch()
		s.updateView(s.clearCleanedWorkspaceState)
		return doneMsg, nil
	})
}

func (s *viewState) clearCleanedWorkspaceState() {
	s.clearBenchmark()
	s.speed = &speedWorkspace{context: inferyard.ContextSpeed64K}
	s.failure, s.failurePage, s.refreshFailure = nil, "", nil
	s.progress, s.candidate, s.candidateInvalid, s.bindingStale = nil, "", false, false
	s.history, s.historyError, s.tasks, s.reports, s.reportsError = core.RunHistoryResponse{}, nil, nil, nil, nil
	s.dropLocalUnifiedReports()
	s.detail, s.detailError, s.detailID = nil, nil, ""
	s.detailMu.Lock()
	s.requestedDetail = ""
	s.detailMu.Unlock()
	s.resetReportCompare()
	s.closeOpenedReport()
}

func (s *viewState) aboutBuildInfo() core.BuildInfo {
	if s.buildInfo != nil {
		return s.buildInfo()
	}
	return core.CurrentBuildInfo()
}

func formatAboutVersion(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || strings.EqualFold(v, "dev") {
		return strings.ToLower(v)
	}
	return "v" + strings.TrimPrefix(v, "v")
}

func formatAboutBuildTime(raw string) string {
	v := strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, v); err == nil {
			return parsed.UTC().Format("2006-01-02 15:04:05 UTC")
		}
	}
	return v
}

func formatAboutCommit(commit string, dirty bool) string {
	v := strings.TrimSpace(commit)
	if v != "" && dirty {
		return v + "-dirty"
	}
	return v
}

type aboutInfoRow struct {
	label, value string
	codeGroup    bool
}

func aboutFieldValue(locale, value string) string {
	return cmp.Or(value, l10n.T(locale, "common.unknown"))
}

func formatAboutCLIVersion(locale string, cli core.InferyardProbe) string {
	if ver := formatAboutVersion(emptyText(cli.Version)); ver != "" {
		if cli.Status == "outdated" {
			return l10n.Tf(locale, "settings.about.cli_outdated", "version", ver)
		}
		return ver
	}
	return l10n.T(locale, pick(cli.Status == "not_found", "common.not_installed", "common.unknown"))
}

func aboutInfoRows(locale string, info core.BuildInfo, cli core.InferyardProbe) []aboutInfoRow {
	cliLabelKey := pick(cli.Source == "builtin", "common.builtin_core_version_label", "common.cli_version_label")
	return []aboutInfoRow{
		{label: l10n.T(locale, "settings.about.version"), value: aboutFieldValue(locale, formatAboutVersion(info.Version))},
		{label: l10n.T(locale, cliLabelKey), value: formatAboutCLIVersion(locale, cli)},
		{label: l10n.T(locale, "settings.about.build_time"), value: aboutFieldValue(locale, formatAboutBuildTime(info.BuildTime))},
		{label: l10n.T(locale, "settings.about.git_commit"), value: aboutFieldValue(locale, formatAboutCommit(info.GitCommit, info.Dirty)), codeGroup: strings.TrimSpace(info.GitCommit) != ""},
	}
}

func formatAboutCopyText(locale string, info core.BuildInfo, cli core.InferyardProbe) string {
	rows := aboutInfoRows(locale, info, cli)
	lines := make([]string, 0, len(rows)+1)
	lines = append(lines, fmt.Sprintf("InferYard Studio (%s/%s)", runtime.GOOS, runtime.GOARCH))
	for _, row := range rows {
		lines = append(lines, fmt.Sprintf("%s: %s", row.label, row.value))
	}
	return strings.Join(lines, "\n")
}

func (s *viewState) copyAboutInfo(info core.BuildInfo, cli core.InferyardProbe) {
	s.copyToClipboardKeys(formatAboutCopyText(design.ContextLocale(), info, cli), "settings.about.toast.copied", "settings.about.toast.copy_failed")
}

func (s *viewState) aboutSettingsView() {
	info, cli := s.aboutBuildInfo(), s.ready.CLI
	rows, t := aboutInfoRows(design.ContextLocale(), info, cli), design.TokensOf()
	cardColumn(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			heading(tr("settings.about.title"), 2).Style(style.Grow(1))
			leadingIconButton(design.ButtonOutline, remixicon.MessageSquare, tr("feedback.action.send")).OnClick(func() {
				s.openFeedbackDialogGeneral()
				s.notify()
			})
			outlineIconButton(remixicon.Copy, tr("settings.about.copy")).OnClick(func() { s.copyAboutInfo(info, cli) })
		})
		for _, row := range rows {
			if row.codeGroup {
				baseCommit := strings.TrimSpace(info.GitCommit)
				disp := truncateCodeGroups(baseCommit, 2, 2)
				if info.Dirty && baseCommit != "" {
					disp += "-dirty"
				}
				if disp != row.value {
					kvRow := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Section), style.Padding(t.Space.Inset.ControlY, 0))
					labelW := kvLabelWidthFor(containerWidth(kvRow, 0))
					kvRow.Children(func() {
						ui.Box().Style(style.Width(labelW), style.NoShrink(true)).Children(func() { secondaryCaption(row.label) })
						hCenter(t.Space.Rel.Atomic, func() {
							valEl := ui.Text(disp).Style(style.Font("monospace"), style.FontSize(t.Type.Body), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)).Selectable()
							design.TooltipIfTruncatedStyled(valEl, disp, row.value, design.TooltipStyleOptions{
								FontSize: t.Type.Body, Monospace: true, AlignStart: true, ShowArrow: true,
							})
							outlineIconButton(remixicon.Copy, tr("common.copy")).OnClick(func() {
								s.copyToClipboardKeys(row.value, "settings.about.toast.copied", "settings.about.toast.copy_failed")
							})
						}).Style(style.Grow(1), style.MinWidth(0))
					})
					continue
				}
			}
			keyValueRow(row.label, row.value, true)
		}
	})
}
