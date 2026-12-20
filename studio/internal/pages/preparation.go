package pages

import (
	"cmp"
	"encoding/json"
	"inferyard/studio/internal/design"
	"path/filepath"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) loadSettings(v core.SettingsResponse) {
	s.loadThemeSettings(v)
	s.loadLanguageSettings(v)
	s.loadReasoningSettings(v)
	s.loadTraySettings(v)
	s.loadWorkspaceSettings(v)
	s.loadDownloadSourceSettings(v)
	s.loadHFMirrorSettings(v)
	s.loadProxySettings(v)
}

func (s *viewState) loadWorkspaceSettings(v core.SettingsResponse) {
	s.workspace = savedWorkspaceField(v)
}

func savedWorkspaceField(v core.SettingsResponse) string {
	return cmp.Or(emptyText(v.Settings.WorkspaceRoot), emptyText(v.Effective.WorkspaceRoot))
}

type settingDraft struct {
	workspace, downloadProxy string
}

func (s *viewState) settingsDraft() settingDraft {
	return settingDraft{workspace: s.workspace, downloadProxy: s.downloadProxy}
}

func (s *viewState) refreshBatchCurrent(epoch uint64) bool { return epoch == s.settingsSequence() }

func (s *viewState) syncSavedGroups(patch map[string]json.RawMessage, submitted settingDraft, value core.SettingsResponse) {
	previousWorkspace := emptyText(s.settings.Effective.WorkspaceRoot)
	s.settings = value
	if _, ok := patch["workspace_root"]; ok {
		if s.workspace == submitted.workspace {
			s.workspace = savedWorkspaceField(value)
		}
		if emptyText(value.Effective.WorkspaceRoot) != previousWorkspace {
			s.resetWorkspace()
		}
	}
	s.syncSavedProxy(patch, submitted, value)
}

func (s *viewState) applySavedGroups(patch map[string]json.RawMessage, submitted settingDraft, value core.SettingsResponse) {
	s.runOnUI(func() { s.syncSavedGroups(patch, submitted, value) })
}

func (s *viewState) persistSettings(patch map[string]json.RawMessage, submitted settingDraft, message string) (string, *core.ApiError) {
	v, e := s.service.UpdateSettings(patch)
	if e == nil {
		s.bumpSettingsEpoch()
		s.applySavedGroups(patch, submitted, v)
	}
	return message, e
}

const (
	settingsTabGeneral = iota
	settingsTabAbout
)

func (s *viewState) settingsView() {
	if s.settingsTab < settingsTabGeneral || s.settingsTab > settingsTabAbout {
		s.settingsTab = settingsTabGeneral
	}
	ui.Column().Key("settings-tabs").Style(style.Gap(design.TokensOf().Space.Rel.Section)).Children(func() {
		s.pageUnderlineTabs(&s.settingsTab, tr("settings.tab.general"), tr("settings.tab.about"))
		design.TabPanel("settings", s.settingsTab, design.TokensOf().Space.Rel.Section, func() {
			if s.settingsTab == settingsTabAbout {
				s.aboutSettingsView()
				return
			}
			s.generalSettingsView()
		})
	})
}

func (s *viewState) generalSettingsView() {
	lmWrap := ui.Column().Key("settings-general-sections").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(design.TokensOf().Space.Rel.Section))
	lmWrap.Children(func() {
		renderPageLandmarkSection("settings-display-section", tr("settings.group.display"), func() {
			groupedSection(tr("settings.group.display"), nil, func() {
				s.appearanceSettingRows()
				cardDivider()
				s.languageSettingRow()
				cardDivider()
				s.reasoningModeSettingRow()
			})
		})

		netEl := ui.Column().Key("settings-network-section").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition())
		netEl.Children(func() {
			groupedSection(tr("settings.group.network"), nil, func() {
				s.downloadSourceSettingRow()
				cardDivider()
				s.hfMirrorSettingRow()
				cardDivider()
				ui.Column().Key("settings-network-proxy").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
					s.proxySettingRows()
				})
			})
		})
		registerPageLandmark(tr("settings.group.network"), "", "", netEl)

		renderPageLandmarkSection("settings-community-lm", tr("settings.group.community"), func() {
			s.settingsCommunitySection()
		})

		deskEl := ui.Column().Key("settings-desktop-section").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition())
		deskEl.Children(func() {
			groupedSection(tr("settings.group.desktop"), nil, func() {
				s.traySettingRows()
				cardDivider()
				s.cliSettingRow()
				cardDivider()
				s.updateSettingRow()
			})
		})
		registerPageLandmark(tr("settings.group.desktop"), "", "", deskEl)

		storEl := ui.Column().Key("settings-storage-section").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition())
		storEl.Children(func() {
			groupedSection(tr("settings.group.storage"), nil, func() {
				s.storageSettingSection()
			})
		})
		registerPageLandmark(tr("settings.group.storage"), "", "", storEl)

		dangEl := ui.Column().Key("settings-danger-section").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition())
		dangEl.Children(func() {
			dangerSection(tr("settings.group.danger"), func() {
				ui.Column().Key("settings-workspace-cleanup-row").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
					cardSettingRow(tr("settings.workspace.cleanup.row_title"), tr("settings.workspace.cleanup.row_desc"), func() {
						s.cleanWorkspaceArtifactsButton()
					})
				})
				s.nodeCleanupDangerRows()
			})
		})
		registerPageLandmark(tr("settings.group.danger"), "", "", dangEl)
	})
}

func (s *viewState) storageSettingSection() {
	if s.service != nil && s.service.BoundPaths() != nil {
		s.boundPathsSection()
		return
	}
	s.workspaceStorageSection()
}

func (s *viewState) boundPathsSection() {
	t, p := design.TokensOf(), s.service.BoundPaths()
	vStack(t.Space.Rel.Tight, func() {
		ui.Text(tr("settings.dev_paths.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
		for _, row := range [][2]string{
			{tr("common.source"), p.Source},
			{tr("settings.dev_paths.workspace"), p.Workspace},
			{tr("settings.dev_paths.results"), p.Results},
			{tr("nav.models"), p.Models},
			{tr("nav.engines"), p.Engines},
		} {
			pathKeyValueRow(row[0], row[1])
		}
	})
}

func (s *viewState) workspaceStorageSection() {
	t := design.TokensOf()
	effRoot := emptyText(s.settings.Effective.WorkspaceRoot)
	dirState := directoryStateFor(design.ContextLocale(), s.workspace, s.ready.Workspace, effRoot)
	errMsg := s.browseError(browseWorkspace.key, settingsPathError(s.workspace, effRoot))
	wsLabel := tr("settings.workspace.label")
	vStack(t.Space.Rel.Tight, func() {
		hRow(t.Space.Rel.Tight, func() {
			lblEl := ui.Text(wsLabel).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			design.TooltipIfTruncated(lblEl, wsLabel, wsLabel, t.Type.Body, true)
			if s.workspaceEdited() {
				smBadge(tr("common.unsaved_changes"), design.StateWarning, badgeSoft)
			} else if dirState != "" {
				dirEl := tertiaryCaption(dirState).Style(style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(dirEl, dirState, dirState, t.Type.Caption, false)
			}
		}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
		secondaryCaption(tr("settings.workspace.description"))
		hWrap(t.Space.Rel.Tight, func() {
			studioTextBox(&s.workspace, design.TextBoxOptions{
				OnSubmit: func() {
					s.saveWorkspaceSettings()
					s.notify()
				},
			}).Style(style.Grow(1), style.MinWidth(220)).Label(wsLabel)
			button(tr("browse.button")).Style(style.NoShrink(true)).Label(trf("browse.button_label", "label", wsLabel)).
				Disabled(s.busy || !s.canBrowse()).OnClick(func() {
				s.browsePath(&s.workspace, browseWorkspace)
				s.notify()
			})
			primaryActionButton(tr("common.save"), s.actionBusy("save-workspace")).Style(style.NoShrink(true)).
				Disabled(!s.canSaveWorkspace()).OnClick(func() {
				s.saveWorkspaceSettings()
				s.notify()
			})
		})
		stableFieldMessageSlot("", errMsg)
	})
}

func (s *viewState) saveWorkspaceSettings() {
	if !s.canSaveWorkspace() || !s.validateSettings() {
		return
	}
	patch := map[string]json.RawMessage{}
	if s.workspace != emptyText(s.settings.Settings.WorkspaceRoot) {
		patch["workspace_root"], _ = json.Marshal(s.workspace)
	}
	s.applySettingsPatch("save-workspace", patch, tr("settings.workspace.saved"))
}

func (s *viewState) workspaceEdited() bool {
	return s.workspace != emptyText(s.settings.Effective.WorkspaceRoot)
}

func (s *viewState) canSaveWorkspace() bool {
	return s.settingsLoaded && !s.busy && (s.workspaceEdited() || s.settings.Settings.WorkspaceRoot == nil) && s.workspaceValid()
}

func (s *viewState) workspaceValid() bool {
	return settingsPathError(s.workspace, emptyText(s.settings.Effective.WorkspaceRoot)) == ""
}

func (s *viewState) settingsEdited() bool { return s.workspaceEdited() || s.proxyEdited() }

func (s *viewState) settingsUnsaved() bool {
	if !s.settingsLoaded {
		return false
	}
	if s.service != nil && s.service.BoundPaths() != nil {
		return s.proxyEdited()
	}
	return s.settingsEdited()
}

func (s *viewState) settingsDiscardDialog() {
	confirmAlertDialog(&s.settingsLeaveConfirm, tr("settings.discard.label"), tr("settings.discard.title"), tr("settings.discard.message"), tr("settings.discard.confirm"), tr("settings.discard.cancel"), false,
		func() {
			s.loadSettings(s.settings)
			action := s.pendingNavAction
			s.pendingNavAction = nil
			if action != nil {
				action()
			}
			s.notify()
		},
		func() {
			s.pendingNavAction = nil
			s.notify()
		},
	)
}

func (s *viewState) applySettings(value core.SettingsResponse) {
	updateForm := !s.settingsLoaded || !s.settingsEdited()
	if emptyText(s.settings.Effective.WorkspaceRoot) != emptyText(value.Effective.WorkspaceRoot) {
		s.resetWorkspace()
	}
	s.settings = value
	if updateForm {
		s.loadSettings(value)
		s.settingsLoaded = true
		return
	}
	s.loadThemeSettings(value)
	s.loadLanguageSettings(value)
	s.loadTraySettings(value)
	s.loadDownloadSourceSettings(value)
	s.loadHFMirrorSettings(value)
}

func directoryStateFor(locale, value string, readiness core.DirectoryReadiness, previous string) string {
	switch {
	case value == "" && previous == "":
		return l10n.T(locale, "settings.dir.unconfigured")
	case value == "":
		return l10n.T(locale, "settings.dir.empty_configured")
	case !samePath(value, previous):
		return l10n.T(locale, "settings.workspace.modified_pending_save")
	case readiness.Path == nil || !samePath(value, *readiness.Path):
		return l10n.T(locale, "settings.workspace.pending_check")
	case !readiness.Exists:
		return l10n.T(locale, "settings.dir.not_exists")
	case readiness.Initialized:
		return l10n.T(locale, "settings.dir.initialized")
	default:
		return l10n.T(locale, "settings.dir.exists")
	}
}

func samePath(value, previous string) bool {
	return previous != "" && filepath.Clean(value) == filepath.Clean(previous)
}
