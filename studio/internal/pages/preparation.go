package pages

import (
	"cmp"
	"encoding/json"
	"path/filepath"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) settingsView(c *ui.Context) {
	if s.settingsTab < settingsTabGeneral || s.settingsTab > settingsTabAbout {
		s.settingsTab = settingsTabGeneral
	}
	ui.Column(c.Key("settings-tabs")).Gap(tokens(c).Space.Rel.Section).Children(func() {
		s.pageUnderlineTabs(c, &s.settingsTab, tr(c, "settings.tab.general"), tr(c, "settings.tab.about"))
		tabPanel(c, "settings", s.settingsTab, tokens(c).Space.Rel.Section, func() {
			if s.settingsTab == settingsTabAbout {
				s.aboutSettingsView(c)
				return
			}
			s.generalSettingsView(c)
		})
	})
}

func (s *viewState) generalSettingsView(c *ui.Context) {
	lmWrap := ui.Column(c.Key("settings-general-sections")).FillWidth().MinWidth(0).Gap(tokens(c).Space.Rel.Section)
	lmHandles := ui.Local(lmWrap, "settings-lm-handles", func() map[string]*ui.Handle { return map[string]*ui.Handle{} })
	lmHandle := func(id string) *ui.Handle {
		h := (*lmHandles)[id]
		if h == nil {
			h = &ui.Handle{}
			(*lmHandles)[id] = h
		}
		return h
	}
	lmWrap.Children(func() {
		dispH := lmHandle("display")
		ui.Column(c.Key("settings-display-section")).FillWidth().MinWidth(0).Bind(dispH).Children(func() {
			groupedSection(c, tr(c, "settings.group.display"), nil, func() {
				s.appearanceSettingRows(c)
				cardDivider(c)
				s.languageSettingRow(c)
				cardDivider(c)
				s.reasoningModeSettingRow(c)
			})
		})
		registerPageLandmark(c, tr(c, "settings.group.display"), "", "", dispH)

		netH := lmHandle("network")
		ui.Column(c.Key("settings-network-section")).FillWidth().MinWidth(0).Bind(netH).Transition(siblingPositionTransition(c)).Children(func() {
			groupedSection(c, tr(c, "settings.group.network"), nil, func() {
				s.downloadSourceSettingRow(c)
				cardDivider(c)
				s.hfMirrorSettingRow(c)
				cardDivider(c)
				ui.Column(c.Key("settings-network-proxy")).FillWidth().MinWidth(0).Transition(siblingPositionTransition(c)).Children(func() {
					s.proxySettingRows(c)
				})
			})
		})
		registerPageLandmark(c, tr(c, "settings.group.network"), "", "", netH)

		commH := lmHandle("community")
		ui.Column(c.Key("settings-community-lm")).FillWidth().MinWidth(0).Bind(commH).Children(func() {
			s.settingsCommunitySection(c)
		})
		registerPageLandmark(c, tr(c, "settings.group.community"), "", "", commH)

		deskH := lmHandle("desktop")
		ui.Column(c.Key("settings-desktop-section")).FillWidth().MinWidth(0).Bind(deskH).Transition(siblingPositionTransition(c)).Children(func() {
			groupedSection(c, tr(c, "settings.group.desktop"), nil, func() {
				s.traySettingRows(c)
				cardDivider(c)
				s.cliSettingRow(c)
				cardDivider(c)
				s.updateSettingRow(c)
			})
		})
		registerPageLandmark(c, tr(c, "settings.group.desktop"), "", "", deskH)

		storH := lmHandle("storage")
		ui.Column(c.Key("settings-storage-section")).FillWidth().MinWidth(0).Bind(storH).Transition(siblingPositionTransition(c)).Children(func() {
			groupedSection(c, tr(c, "settings.group.storage"), nil, func() {
				s.storageSettingSection(c)
			})
		})
		registerPageLandmark(c, tr(c, "settings.group.storage"), "", "", storH)

		dangH := lmHandle("danger")
		ui.Column(c.Key("settings-danger-section")).FillWidth().MinWidth(0).Bind(dangH).Transition(siblingPositionTransition(c)).Children(func() {
			dangerSection(c, tr(c, "settings.group.danger"), func() {
				ui.Column(c.Key("settings-workspace-cleanup-row")).FillWidth().MinWidth(0).Transition(siblingPositionTransition(c)).Children(func() {
					cardSettingRow(c, tr(c, "settings.workspace.cleanup.row_title"), tr(c, "settings.workspace.cleanup.row_desc"), func() {
						s.cleanWorkspaceArtifactsButton(c)
					})
				})
				s.nodeCleanupDangerRows(c)
			})
		})
		registerPageLandmark(c, tr(c, "settings.group.danger"), "", "", dangH)
	})
}

func (s *viewState) storageSettingSection(c *ui.Context) {
	if s.service != nil && s.service.BoundPaths() != nil {
		s.boundPathsSection(c)
		return
	}
	s.workspaceStorageSection(c)
}

func (s *viewState) boundPathsSection(c *ui.Context) {
	t, p := tokens(c), s.service.BoundPaths()
	vStack(c, t.Space.Rel.Tight, func() {
		ui.Text(c, tr(c, "settings.dev_paths.title")).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary)
		for _, row := range [][2]string{
			{tr(c, "common.source"), p.Source},
			{tr(c, "settings.dev_paths.workspace"), p.Workspace},
			{tr(c, "settings.dev_paths.results"), p.Results},
			{tr(c, "nav.models"), p.Models},
			{tr(c, "nav.engines"), p.Engines},
		} {
			pathKeyValueRow(c, row[0], row[1])
		}
	})
}

func (s *viewState) workspaceStorageSection(c *ui.Context) {
	t := tokens(c)
	effRoot := emptyText(s.settings.Effective.WorkspaceRoot)
	dirState := directoryStateFor(contextLocale(c), s.workspace, s.ready.Workspace, effRoot)
	errMsg := s.browseError(browseWorkspace.key, settingsPathError(s.workspace, effRoot))
	wsLabel := tr(c, "settings.workspace.label")
	vStack(c, t.Space.Rel.Tight, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			lblEl := ui.Text(c, wsLabel).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, lblEl, wsLabel, wsLabel, t.Type.Body, true)
			if s.workspaceEdited() {
				smBadge(c, tr(c, "common.unsaved_changes"), stateWarning, badgeSoft)
			} else if dirState != "" {
				dirEl := tertiaryCaption(c, dirState).MinWidth(0).SingleLine()
				studioTooltipIfTruncated(c, dirEl, dirState, dirState, t.Type.Caption, false)
			}
		}).MinWidth(0).MinHeight(badgeRowMinHeight(c))
		secondaryCaption(c, tr(c, "settings.workspace.description"))
		hWrap(c, t.Space.Rel.Tight, func() {
			if studioTextBox(c, &s.workspace).Grow(1).MinWidth(220).Label(wsLabel).Submitted() {
				s.saveWorkspaceSettings(c)
			}
			button(c, tr(c, "browse.button")).Shrink(0).Label(trf(c, "browse.button_label", "label", wsLabel)).
				Disabled(s.busy || !s.canBrowse()).OnClick(func() { s.browsePath(&s.workspace, browseWorkspace) })
			primaryActionButton(c, tr(c, "common.save"), s.actionBusy("save-workspace")).Shrink(0).
				Disabled(!s.canSaveWorkspace()).OnClick(func() { s.saveWorkspaceSettings(c) })
		})
		stableFieldMessageSlot(c, "", errMsg)
	})
}

func (s *viewState) saveWorkspaceSettings(c *ui.Context) {
	if !s.canSaveWorkspace() || !s.validateSettings() {
		return
	}
	patch := map[string]json.RawMessage{}
	if s.workspace != emptyText(s.settings.Settings.WorkspaceRoot) {
		patch["workspace_root"], _ = json.Marshal(s.workspace)
	}
	s.applySettingsPatch("save-workspace", patch, tr(c, "settings.workspace.saved"))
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

func (s *viewState) settingsDiscardDialog(c *ui.Context) {
	c.Key("settings-discard-dialog")
	switch confirmAlertDialog(c, &s.settingsLeaveConfirm, tr(c, "settings.discard.label"), tr(c, "settings.discard.title"), tr(c, "settings.discard.message"), tr(c, "settings.discard.confirm"), tr(c, "settings.discard.cancel"), false) {
	case components.DialogConfirmed:
		s.loadSettings(s.settings)
		action := s.pendingNavAction
		s.pendingNavAction = nil
		if action != nil {
			action()
		}
	case components.DialogCancelled:
		s.pendingNavAction = nil
	}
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
