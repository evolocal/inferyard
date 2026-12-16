package pages

import (
	"fmt"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

const (
	modelsTabRecommended = iota
	modelsTabInstalled
	modelsTabDownloadable
)

func (s *viewState) renderInstalledModelsHeader(c *ui.Context, isRemote bool, node core.NodeSnapshot, reg core.Registry) {
	t := tokens(c)
	studioTooltipGroup(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
		ui.Box(c.Key("installed-models-heading")).Shrink(0).MinWidth(0).
			Transition(siblingPositionTransition(c)).Children(func() {
			heading(c, tr(c, "models.section.installed_models"), 2)
		})
		ui.Box(c).Grow(1)
		if len(reg.Models) > 0 {
			ui.Box(c.Key("installed-models-search-wrap")).Shrink(0).MaxWidthPercent(100).
				Transition(collapseTransition(c)).Children(func() {
				modelCardSearchControl(c, "installed-models-search", &s.modelLibrary.installedQuery, tr(c, "models.search.installed_placeholder"))
			})
		}
		ui.Box(c.Key("installed-models-add-dir")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
			if isRemote {
				outlineIconButton(c, remixicon.FolderPlus, tr(c, "nodes.lib.add_model_dir")).Disabled(!node.Online || s.busy).
					OnClick(func() { s.openAddRemoteModelDir(node.Record.NodeID) })
			} else {
				outlineIconButton(c, remixicon.FolderPlus, tr(c, "models.action.add_model_dir")).Disabled(s.busy || !s.canBrowse()).
					OnClick(func() { s.pickExtraModelsRoot(emptyText(s.settings.Effective.ModelsRoot)) })
			}
		})
	})
}

func (s *viewState) renderInstalledModelsResults(c *ui.Context, isRemote bool, node core.NodeSnapshot, reg core.Registry, pending *pendingAssetDelete) {
	t := tokens(c)
	ui.Column(c.Key("library-installed-models-results-" + node.Record.NodeID)).FillWidth().MinHeight(220).Gap(t.Space.Rel.Group).Transition(siblingPositionTransition(c)).Children(func() {
		if len(reg.Models) == 0 {
			emptyGuideCard(c, emptyGuideOptions{
				Icon: remixicon.Layers, Title: tr(c, "models.empty.no_models"), Surface: emptySunken,
				Action: func() {
					hWrapCenter(c, t.Space.Rel.Tight, func() {
						button(c, tr(c, "overview.action.view_recommendations")).OnClick(func() { s.modelsTab = modelsTabRecommended })
						outlineButton(c, tr(c, "models.catalog.browse_all")).OnClick(func() { s.browseModels("all", "") })
					})
				},
			})
			return
		}
		filtered := s.filterInstalledModels(reg.Models, s.modelLibrary.installedQuery)
		if len(filtered) == 0 {
			modelCardSearchNoMatch(c, func() { s.modelLibrary.installedQuery = "" })
			return
		}
		cols := modelCardGridColumns(c, len(filtered))
		pageSize := modelCardPageSize(cols)
		pageItems, _, totalPages := paginateModelSlice(filtered, &s.modelLibrary.installedPage, pageSize)
		engines := s.modelEngineInventory(reg.Engines)
		renderPaginatedModelGrid(c, paginatedModelGridOpts{
			key: "library-installed-models-grid", cols: cols, pageItemsCount: len(pageItems), pageSize: pageSize, totalPages: totalPages,
		}, func() {
			if isRemote {
				for _, m := range pageItems {
					s.remoteInstalledModelCard(c, node, engines, m, pending)
				}
				return
			}
			for _, model := range pageItems {
				s.installedModelCard(c, model, engines, pending)
			}
		})
		modelCardPaginationBar(c, "installed-models-pager", &s.modelLibrary.installedPage, totalPages, len(filtered))
	})
}

func recommendedExtraFamilies(snap inferyard.ModelCatalogSnapshot) []inferyard.ModelCatalogFamily {
	used := map[string]bool{}
	if snap.Spotlight.Primary != nil {
		used[snap.Spotlight.Primary.FamilyID] = true
	}
	for _, sp := range snap.Spotlight.SidePicks {
		used[sp.FamilyID] = true
	}
	var verified, fallback []inferyard.ModelCatalogFamily
	for _, fam := range snap.Families {
		if used[fam.ID] || fam.BestVariant.Fit.Level == "incompatible" {
			continue
		}
		if fam.CurationTier == "verified" {
			verified = append(verified, fam)
		} else {
			fallback = append(fallback, fam)
		}
	}
	if len(verified) > 0 || snap.Spotlight.Primary != nil {
		return verified
	}
	return fallback
}

func (s *viewState) renderModelsRecommendedEmpty(c *ui.Context, isRemote bool, node core.NodeSnapshot, opts unifiedCatalogOpts) {
	if s.isCatalogSpotlightPending(opts) {
		renderCatalogSpotlightSkeleton(c, opts)
		return
	}
	t := tokens(c)
	title, desc := tr(c, "models.recommended.empty_title"), tr(c, "models.recommended.empty_desc")
	if isRemote && !node.Online {
		title, desc = tr(c, "nodes.lib.rec_unavailable"), ""
	}
	emptyGuideCard(c, emptyGuideOptions{
		Icon: remixicon.Star, Title: title, Description: desc, Surface: emptySunken,
		Action: func() {
			hWrapCenter(c, t.Space.Rel.Tight, func() {
				button(c, tr(c, "models.catalog.browse_all")).OnClick(func() { s.browseModels("all", "") })
				if !isRemote && !s.deviceCollectionBlocked() {
					outlineButton(c, tr(c, "downloads.starter.redetect")).OnClick(s.refreshDevice)
				}
			})
		},
	})
}

func (s *viewState) renderRecommendedMoreSection(c *ui.Context, more []inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := tokens(c)
	vStack(c.Key("models-recommended-more-"+opts.nodeKey), t.Space.Rel.Tight, func() {
		ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(t.Space.Rel.Tight).Children(func() {
			hCenter(c, t.Space.Rel.Tight, func() {
				heading(c, tr(c, "models.recommended.more_heading"), 2)
				smBadge(c, fmt.Sprintf("%d", len(more)), stateNeutral, badgeSoft)
			}).MinWidth(0)
			if inlineButton(c, components.ButtonGhost, tr(c, "models.catalog.browse_all")+" →").Shrink(0).Clicked() {
				s.browseModels("all", "")
			}
		})
		cols := modelCardGridColumns(c, len(more))
		pageSize := modelCardPageSize(cols)
		pageItems, _, totalPages := paginateModelSlice(more, &s.modelLibrary.recommendedPage, pageSize)
		renderPaginatedModelGrid(c, paginatedModelGridOpts{
			key: "models-recommended-grid-" + opts.nodeKey, cols: cols, pageItemsCount: len(pageItems), pageSize: pageSize, totalPages: totalPages,
		}, func() {
			for _, fam := range pageItems {
				s.renderCatalogFamilyCard(c, fam, opts)
			}
		})
		modelCardPaginationBar(c, "models-recommended-pager-"+opts.nodeKey, &s.modelLibrary.recommendedPage, totalPages, len(more))
	})
}

func (s *viewState) renderModelsRecommendedTab(c *ui.Context, isRemote bool, node core.NodeSnapshot) {
	opts := s.modelsCatalogOpts(c, isRemote, node)
	opts.keyPrefix = "models-rec"
	opts.hideHeading = true
	snap := s.launchableSpotlight(s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON))

	hasPrimary := false
	if snap.Spotlight.Primary != nil {
		_, hasPrimary = findCatalogFamily(snap.Families, snap.Spotlight.Primary.FamilyID)
	}
	more := recommendedExtraFamilies(snap)
	if !hasPrimary && len(more) == 0 {
		s.renderModelsRecommendedEmpty(c, isRemote, node, opts)
		return
	}
	if opts.source != nil {
		ui.Row(c.Key("models-rec-source-bar-" + opts.nodeKey)).FillWidth().MinWidth(0).AlignItems(ui.Center).Justify(ui.End).Children(func() {
			modelSourceSegmented(c, tr(c, "downloads.models.source_label"), opts.source, "ModelScope", opts.onSourceChange)
		})
	}
	if hasPrimary {
		s.renderCatalogSpotlight(c, snap, opts)
	}
	if len(more) > 0 {
		s.renderRecommendedMoreSection(c, more, opts)
	}
}

func (s *viewState) renderModelsInstalledTab(c *ui.Context, isRemote bool, node core.NodeSnapshot, reg core.Registry, pending *pendingAssetDelete) {
	t := tokens(c)
	ui.Column(c.Key("library-installed-models")).MinWidth(0).FillWidth().Gap(t.Space.Rel.Group).Children(func() {
		s.renderInstalledModelsHeader(c, isRemote, node, reg)
		s.modelLibrary.syncInstalledQuery()
		modelErr := reg.ModelError
		if s.suppressOutdatedCLIError(modelErr) {
			modelErr = nil
		}
		collapseReveal(c, "installed-models-error-"+node.Record.NodeID, modelErr != nil, 0, func() {
			errorView(c, modelErr)
		})
		if isRemote {
			s.renderRemoteStorageSummary(c, node, nodeAssetScan(node))
		} else {
			s.modelStorageAndRootsView(c)
		}
		s.renderInstalledModelsResults(c, isRemote, node, reg, pending)
	})
}

func (s *viewState) renderModelsDownloadableTab(c *ui.Context, isRemote bool, node core.NodeSnapshot) {
	if isRemote {
		s.renderRemoteModelsCatalog(c, node, nodeAssetScan(node))
		return
	}
	s.downloadsModelsTab(c)
}

func (s *viewState) libraryModelsTab(c *ui.Context, isRemote bool, node core.NodeSnapshot, reg core.Registry, pending *pendingAssetDelete) {
	t := tokens(c)
	if s.modelsTab < modelsTabRecommended || s.modelsTab > modelsTabDownloadable {
		s.modelsTab = modelsTabRecommended
	}
	ui.Column(c.Key("models-tabs")).FillWidth().Gap(t.Space.Rel.Section).Transition(siblingPositionTransition(c)).Children(func() {
		ui.Row(c.Key("models-tabs-header")).FillWidth().MinWidth(0).AlignItems(ui.Center).Children(func() {
			s.pageUnderlineTabs(c, &s.modelsTab,
				tr(c, "models.tab.recommended"),
				tr(c, "models.tab.installed"),
				tr(c, "models.tab.downloadable"),
			)
		})
		tabPanel(c, "models", s.modelsTab, t.Space.Rel.Section, func() {
			switch s.modelsTab {
			case modelsTabInstalled:
				s.renderModelsInstalledTab(c, isRemote, node, reg, pending)
			case modelsTabDownloadable:
				s.renderModelsDownloadableTab(c, isRemote, node)
			default:
				s.renderModelsRecommendedTab(c, isRemote, node)
			}
		})
	})
}
