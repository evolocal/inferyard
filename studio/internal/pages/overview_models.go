package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

const (
	modelsTabRecommended = iota
	modelsTabInstalled
	modelsTabDownloadable
)

func (s *viewState) renderInstalledModelsHeader(isRemote bool, node core.NodeSnapshot, reg core.Registry) {
	t := design.TokensOf()
	design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
		ui.Box().Key("installed-models-heading").Style(style.NoShrink(true), style.MinWidth(0), siblingPositionTransition()).Children(func() {
			heading(tr("models.section.installed_models"), 2)
		})
		ui.Box().Style(style.Grow(1))
		if len(reg.Models) > 0 {
			ui.Row().Key("installed-models-search-wrap").Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), collapseTransition()).Children(func() {
				modelCardSearchControl("installed-models-search", &s.modelLibrary.installedQuery, tr("models.search.installed_placeholder"))
				s.renderInstalledEngineSelect(reg.Models)
				s.renderEngineVersionFilterPill(s.modelLibrary.installedEngineName, func() {
					s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = "", 0
					s.notify()
				})
			})
		}
		ui.Box().Key("installed-models-add-dir").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
			if isRemote {
				outlineIconButton(remixicon.FolderPlus, tr("nodes.lib.add_model_dir")).Disabled(!node.Online || s.busy).
					OnClick(func() { s.openAddRemoteModelDir(node.Record.NodeID); s.notify() })
			} else {
				outlineIconButton(remixicon.FolderPlus, tr("models.action.add_model_dir")).Disabled(s.busy || !s.canBrowse()).
					OnClick(func() { s.pickExtraModelsRoot(emptyText(s.settings.Effective.ModelsRoot)); s.notify() })
			}
		})
	})
}

func (s *viewState) renderInstalledModelsResults(isRemote bool, node core.NodeSnapshot, reg core.Registry, pending *pendingAssetDelete) {
	t := design.TokensOf()
	ui.Column().Key("library-installed-models-results-"+node.Record.NodeID).Style(style.Width(style.Fill), style.MinHeight(220), style.Gap(t.Space.Rel.Group), siblingPositionTransition()).Children(func() {
		if len(reg.Models) == 0 {
			emptyGuideCard(emptyGuideOptions{
				Icon: remixicon.Layers, Title: tr("models.empty.no_models"), Surface: emptySunken,
				Action: func() {
					hWrapCenter(t.Space.Rel.Tight, func() {
						button(tr("overview.action.view_recommendations")).OnClick(func() { s.modelsTab = modelsTabRecommended; s.notify() })
						outlineButton(tr("models.catalog.browse_all")).OnClick(func() { s.browseModels("all", ""); s.notify() })
					})
				},
			})
			return
		}
		filtered := s.filterInstalledModels(reg.Models, s.modelLibrary.installedQuery)
		collapseReveal("installed-versions-wrap-"+node.Record.NodeID, s.modelLibrary.installedEngineFilter != "all", 0, func() {
			s.renderEngineVersionSwitcherRow(s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, len(filtered), func(name string) {
				s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = name, 0
				s.notify()
			})
		})
		if len(filtered) == 0 {
			s.renderInstalledModelsNoMatch()
			return
		}
		cols := modelCardGridColumns(len(filtered))
		pageSize := modelCardPageSize(cols)
		pageItems, _, totalPages := paginateModelSlice(filtered, &s.modelLibrary.installedPage, pageSize)
		engines := s.modelEngineInventory(reg.Engines)
		scopeKey := fmt.Sprintf("%s|%s|%s|%s", node.Record.NodeID, s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, strings.TrimSpace(s.modelLibrary.installedQuery))
		renderPaginatedModelGrid(paginatedModelGridOpts{
			key: "library-installed-models-grid", scopeKey: scopeKey, cols: cols, pageItemsCount: len(pageItems), pageSize: pageSize, totalPages: totalPages,
		}, func() {
			if isRemote {
				for _, m := range pageItems {
					s.remoteInstalledModelCard(node, engines, m, pending)
				}
				return
			}
			for _, model := range pageItems {
				s.installedModelCard(model, engines, pending)
			}
		})
		modelCardPaginationBar("installed-models-pager", &s.modelLibrary.installedPage, totalPages, len(filtered))
	})
}

func (s *viewState) renderInstalledModelsNoMatch() {
	t := design.TokensOf()
	filter := s.modelLibrary.normalizeInstalledEngineFilter()
	hasQuery := strings.TrimSpace(s.modelLibrary.installedQuery) != ""
	if filter == "all" {
		modelCardSearchNoMatch(func() { s.modelLibrary.installedQuery = ""; s.notify() })
		return
	}
	name := cmp.Or(s.modelLibrary.installedEngineName, engineFamilyTitle(filter, filter))
	clearAll := func() {
		s.modelLibrary.installedQuery, s.modelLibrary.installedLastQuery = "", ""
		s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = "all", "", 0
		s.notify()
	}
	opts := emptyGuideOptions{
		Icon: remixicon.FileSearch, Title: trf("models.installed.engine.no_matches", "name", name), Surface: emptySunken,
		Action: func() {
			if !hasQuery {
				ghostButton(tr("models.installed.show_all")).OnClick(clearAll)
				return
			}
			hWrapCenter(t.Space.Rel.Tight, func() {
				ghostButton(tr("models.search.clear")).OnClick(func() {
					s.modelLibrary.installedQuery, s.modelLibrary.installedLastQuery, s.modelLibrary.installedPage = "", "", 0
					s.notify()
				})
				ghostButton(tr("models.installed.show_all")).OnClick(clearAll)
			})
		},
	}
	if hasQuery {
		opts.Description = tr("models.search.no_match_desc")
	}
	emptyGuideCard(opts)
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

func (s *viewState) renderModelsRecommendedEmpty(isRemote bool, node core.NodeSnapshot, opts unifiedCatalogOpts) {
	if s.isCatalogSpotlightPending(opts) {
		renderCatalogSpotlightSkeleton(opts)
		return
	}
	t := design.TokensOf()
	title, desc := tr("models.recommended.empty_title"), tr("models.recommended.empty_desc")
	if isRemote && !node.Online {
		title, desc = tr("nodes.lib.rec_unavailable"), ""
	}
	emptyGuideCard(emptyGuideOptions{
		Icon: remixicon.Star, Title: title, Description: desc, Surface: emptySunken,
		Action: func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				button(tr("models.catalog.browse_all")).OnClick(func() { s.browseModels("all", ""); s.notify() })
				if !isRemote && !s.deviceCollectionBlocked() {
					outlineButton(tr("downloads.starter.redetect")).OnClick(func() { s.refreshDevice(); s.notify() })
				}
			})
		},
	})
}

func (s *viewState) renderRecommendedMoreSection(more []inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(t.Space.Rel.Tight)).Children(func() {
			hCenter(t.Space.Rel.Tight, func() {
				heading(tr("models.recommended.more_heading"), 2)
				smBadge(fmt.Sprintf("%d", len(more)), design.StateNeutral, badgeSoft)
			}).Style(style.MinWidth(0))
			inlineButton(design.ButtonGhost, tr("models.catalog.browse_all")+" →").Style(style.NoShrink(true)).OnClick(func() {
				s.browseModels("all", "")
				s.notify()
			})
		})
		cols := modelCardGridColumns(len(more))
		pageSize := modelCardPageSize(cols)
		pageItems, _, totalPages := paginateModelSlice(more, &s.modelLibrary.recommendedPage, pageSize)
		renderPaginatedModelGrid(paginatedModelGridOpts{
			key: "models-recommended-grid-" + opts.nodeKey, cols: cols, pageItemsCount: len(pageItems), pageSize: pageSize, totalPages: totalPages,
		}, func() {
			for _, fam := range pageItems {
				s.renderCatalogFamilyCard(fam, opts)
			}
		})
		modelCardPaginationBar("models-recommended-pager-"+opts.nodeKey, &s.modelLibrary.recommendedPage, totalPages, len(more))
	}).Key("models-recommended-more-" + opts.nodeKey)
}

func (s *viewState) renderModelsRecommendedTab(isRemote bool, node core.NodeSnapshot) {
	opts := s.modelsCatalogOpts(isRemote, node)
	opts.keyPrefix = "models-rec"
	opts.hideHeading = true
	snap := s.launchableSpotlight(s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON))

	hasPrimary := false
	if snap.Spotlight.Primary != nil {
		_, hasPrimary = findCatalogFamily(snap.Families, snap.Spotlight.Primary.FamilyID)
	}
	more := recommendedExtraFamilies(snap)
	if !hasPrimary && len(more) == 0 {
		s.renderModelsRecommendedEmpty(isRemote, node, opts)
		return
	}
	if opts.source != nil {
		ui.Row().Key("models-rec-source-bar-"+opts.nodeKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Justify(style.End)).Children(func() {
			modelSourceSegmented(tr("downloads.models.source_label"), opts.source, "ModelScope", opts.onSourceChange)
		})
	}
	if hasPrimary {
		s.renderCatalogSpotlight(snap, opts)
	}
	if len(more) > 0 {
		s.renderRecommendedMoreSection(more, opts)
	}
}

func (s *viewState) renderModelsInstalledTab(isRemote bool, node core.NodeSnapshot, reg core.Registry, pending *pendingAssetDelete) {
	t := design.TokensOf()
	ui.Column().Key("library-installed-models").Style(style.MinWidth(0), style.Width(style.Fill), style.Gap(t.Space.Rel.Group)).Children(func() {
		s.modelLibrary.normalizeInstalledEngineFilter()
		s.modelLibrary.syncInstalledQuery()
		if s.modelLibrary.installedEngineName != "" {
			if _, matched := s.resolveFilterEngines(s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName); !matched {
				s.modelLibrary.installedEngineName = ""
			}
		}
		s.renderInstalledModelsHeader(isRemote, node, reg)
		modelErr := reg.ModelError
		if s.suppressOutdatedCLIError(modelErr) {
			modelErr = nil
		}
		collapseReveal("installed-models-error-"+node.Record.NodeID, modelErr != nil, 0, func() {
			errorView(modelErr)
		})
		if isRemote {
			s.renderRemoteStorageSummary(node, nodeAssetScan(node))
		} else {
			s.modelStorageAndRootsView()
		}
		s.renderInstalledModelsResults(isRemote, node, reg, pending)
	})
}

func (s *viewState) renderModelsDownloadableTab(isRemote bool, node core.NodeSnapshot) {
	if isRemote {
		s.renderRemoteModelsCatalog(node, nodeAssetScan(node))
		return
	}
	s.downloadsModelsTab()
}

func (s *viewState) libraryModelsTab(isRemote bool, node core.NodeSnapshot, reg core.Registry, pending *pendingAssetDelete) {
	t := design.TokensOf()
	if s.modelsTab < modelsTabRecommended || s.modelsTab > modelsTabDownloadable {
		s.modelsTab = modelsTabRecommended
	}
	ui.Column().Key("models-tabs").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section), siblingPositionTransition()).Children(func() {
		ui.Row().Key("models-tabs-header").Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center)).Children(func() {
			s.pageUnderlineTabs(&s.modelsTab,
				tr("models.tab.recommended"),
				tr("models.tab.installed"),
				tr("models.tab.downloadable"),
			)
		})
		design.TabPanel("models", s.modelsTab, t.Space.Rel.Section, func() {
			switch s.modelsTab {
			case modelsTabInstalled:
				s.renderModelsInstalledTab(isRemote, node, reg, pending)
			case modelsTabDownloadable:
				s.renderModelsDownloadableTab(isRemote, node)
			default:
				s.renderModelsRecommendedTab(isRemote, node)
			}
		})
	})
}
