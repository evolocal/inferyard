package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderInstalledEnginesHeader(isRemote bool, reg core.Registry, wizardOpen *bool) {
	t := design.TokensOf()
	design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
		heading(tr("models.section.installed_engines"), 2)
		if !isRemote && len(reg.Engines) > 0 {
			fitText := s.engineFit()
			fitEl := mutedNum(fitText).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.SingleLine(true))
			design.TooltipIfTruncated(fitEl, fitText, fitText, t.Type.Caption, false)
		}
		ui.Box().Style(style.Grow(1))
		s.renderEngineUpdateCheckButton()
		if !isRemote {
			btnLabel := tr(pick(*wizardOpen, "models.action.collapse_local_engine", "common.action.register_local_engine"))
			btnIcon := pick(*wizardOpen, remixicon.ChevronUp, remixicon.Link)
			outlineIconButton(btnIcon, btnLabel).OnClick(func() { *wizardOpen = !*wizardOpen; s.notify() })
		}
	})
}

func (s *viewState) renderLocalEngineWizardCard(wizardOpen *bool) {
	t := design.TokensOf()
	cardColumn(t.Space.Rel.Group, func() {
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			ui.Row().Style(style.Grow(1), style.MinWidth(0)).Children(func() { heading(tr("common.action.register_local_engine"), 3) })
			outlineIconButton(remixicon.ChevronUp, tr("common.collapse")).OnClick(func() { *wizardOpen = false; s.notify() })
		})
		s.localEngineRegistrationView()
	}).Style(style.Padding(t.Card.PaddingY, t.Card.PaddingX))
}

type enginesTabState struct {
	isRemote       bool
	node           core.NodeSnapshot
	reg            core.Registry
	pending        *pendingAssetDelete
	cleanupPending *pendingEngineCleanup
	expandedGroups map[string]bool
	wizardOpen     *bool
}

func (s *viewState) libraryEnginesTab(st enginesTabState) {
	t := design.TokensOf()
	ui.Column().Key("library-installed-engines").Style(style.MinWidth(0), style.Width(style.Fill), style.Gap(t.Space.Rel.Tight)).Children(func() {
		s.renderInstalledEnginesHeader(st.isRemote, st.reg, st.wizardOpen)
		collapseReveal("library-local-engine-wizard", !st.isRemote && *st.wizardOpen, 0, func() {
			s.renderLocalEngineWizardCard(st.wizardOpen)
		})
		ui.Column().Key("library-installed-engines-body").Style(style.Width(style.Fill), style.MinWidth(0), sizeHeightTransition()).Children(func() {
			if len(st.reg.Engines) == 0 {
				var action func()
				if !st.isRemote {
					action = func() {
						hWrapCenter(t.Space.Rel.Tight, func() {
							button(tr("overview.action.view_recommendations")).OnClick(func() { s.navigateTo("overview", ""); s.notify() })
							button(tr("models.action.configure_local_engine")).OnClick(func() { *st.wizardOpen = true; s.notify() })
						})
					}
				}
				emptyGuideCard(emptyGuideOptions{Icon: remixicon.Cpu, Title: tr("models.empty.no_engines"), Surface: emptySunken, Action: action})
			} else {
				s.renderInstalledEngineGroupsList(st)
			}
		})
	})

	if st.isRemote {
		s.renderRemoteEnginesCatalog(st.node, nodeAssetScan(st.node))
	} else {
		s.downloadsEnginesTab()
	}
}
