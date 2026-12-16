package pages

import (
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderInstalledEnginesHeader(c *ui.Context, isRemote bool, reg core.Registry, wizardOpen *bool) {
	t := tokens(c)
	studioTooltipGroup(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
		heading(c, tr(c, "models.section.installed_engines"), 2)
		if !isRemote && len(reg.Engines) > 0 {
			fitText := s.engineFit()
			fitEl := mutedNum(c, fitText).MinWidth(0).MaxWidthPercent(100).SingleLine()
			studioTooltipIfTruncated(c, fitEl, fitText, fitText, t.Type.Caption, false)
		}
		ui.Box(c).Grow(1)
		s.renderEngineUpdateCheckButton(c)
		if !isRemote {
			btnLabel := tr(c, pick(*wizardOpen, "models.action.collapse_local_engine", "common.action.register_local_engine"))
			btnIcon := pick(*wizardOpen, remixicon.ChevronUp, remixicon.Link)
			outlineIconButton(c, btnIcon, btnLabel).OnClick(func() { *wizardOpen = !*wizardOpen })
		}
	})
}

func (s *viewState) renderLocalEngineWizardCard(c *ui.Context, wizardOpen *bool) {
	t := tokens(c)
	cardColumn(c, t.Space.Rel.Group, func() {
		studioTooltipGroup(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
			ui.Row(c).Grow(1).MinWidth(0).Children(func() { heading(c, tr(c, "common.action.register_local_engine"), 3) })
			outlineIconButton(c, remixicon.ChevronUp, tr(c, "common.collapse")).OnClick(func() { *wizardOpen = false })
		})
		s.localEngineRegistrationView(c)
	}).Padding(t.Card.PaddingY, t.Card.PaddingX)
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

func (s *viewState) libraryEnginesTab(c *ui.Context, st enginesTabState) {
	t := tokens(c)
	ui.Column(c.Key("library-installed-engines")).MinWidth(0).FillWidth().Gap(t.Space.Rel.Tight).Children(func() {
		s.renderInstalledEnginesHeader(c, st.isRemote, st.reg, st.wizardOpen)
		collapseReveal(c, "library-local-engine-wizard", !st.isRemote && *st.wizardOpen, 0, func() {
			s.renderLocalEngineWizardCard(c, st.wizardOpen)
		})
		ui.Column(c.Key("library-installed-engines-body")).FillWidth().MinWidth(0).Transition(sizeHeightTransition(c)).Children(func() {
			if len(st.reg.Engines) == 0 {
				var action func()
				if !st.isRemote {
					action = func() {
						hWrapCenter(c, t.Space.Rel.Tight, func() {
							button(c, tr(c, "overview.action.view_recommendations")).OnClick(func() { s.navigateTo("overview", "") })
							button(c, tr(c, "models.action.configure_local_engine")).OnClick(func() { *st.wizardOpen = true })
						})
					}
				}
				emptyGuideCard(c, emptyGuideOptions{Icon: remixicon.Cpu, Title: tr(c, "models.empty.no_engines"), Surface: emptySunken, Action: action})
			} else {
				s.renderInstalledEngineGroupsList(c, st)
			}
		})
	})

	if st.isRemote {
		s.renderRemoteEnginesCatalog(c, st.node, nodeAssetScan(st.node))
	} else {
		s.downloadsEnginesTab(c)
	}
}
