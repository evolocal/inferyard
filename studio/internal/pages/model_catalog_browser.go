package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

type unifiedCatalogOpts struct {
	keyPrefix      string
	nodeKey        string
	targetLabel    string
	rawDeviceJSON  json.RawMessage
	source         *string
	onSourceChange func(string)
	hideHeading    bool
	showBrowseAll  bool
	isRemote       bool
	remoteNode     core.NodeSnapshot
	remoteAssets   inferyard.AssetScan
}

func (s *viewState) modelsCatalogOpts(c *ui.Context, isRemote bool, node core.NodeSnapshot) unifiedCatalogOpts {
	if isRemote {
		return unifiedCatalogOpts{
			nodeKey:       node.Record.NodeID,
			targetLabel:   s.nodeName(c, node),
			rawDeviceJSON: node.DeviceSnapshot.Snapshot,
			source:        &s.nodes.remoteModelSource,
			isRemote:      true,
			remoteNode:    node,
			remoteAssets:  nodeAssetScan(node),
		}
	}
	st := s.ensureDownloadsUI()
	return unifiedCatalogOpts{
		nodeKey:        "local",
		targetLabel:    tr(c, "models.catalog.local_target"),
		rawDeviceJSON:  s.device.Snapshot,
		source:         &st.modelSource,
		onSourceChange: st.setDirectModelSource,
	}
}

func (s *viewState) renderLocalUnifiedModelCatalog(c *ui.Context, st *downloadsUIState) {
	s.renderUnifiedModelCatalog(c, unifiedCatalogOpts{
		nodeKey:        "local",
		targetLabel:    tr(c, "models.catalog.local_target"),
		rawDeviceJSON:  s.device.Snapshot,
		source:         &st.modelSource,
		onSourceChange: st.setDirectModelSource,
	})
}

func (s *viewState) renderRemoteUnifiedModelCatalog(c *ui.Context, node core.NodeSnapshot, assets inferyard.AssetScan) {
	s.renderUnifiedModelCatalog(c, unifiedCatalogOpts{
		nodeKey:       node.Record.NodeID,
		targetLabel:   s.nodeName(c, node),
		rawDeviceJSON: node.DeviceSnapshot.Snapshot,
		source:        &s.nodes.remoteModelSource,
		isRemote:      true,
		remoteNode:    node,
		remoteAssets:  assets,
	})
}

func (s *viewState) renderUnifiedModelCatalog(c *ui.Context, opts unifiedCatalogOpts) {
	snap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
	st := s.ensureModelCatalogUI()
	if len(snap.Families) == 0 {
		s.renderCatalogEmptyState(c, opts)
		return
	}
	s.renderCatalogDirectory(c, st, snap, opts)
}

func (s *viewState) renderCatalogEmptyState(c *ui.Context, opts unifiedCatalogOpts) {
	if s.isCatalogSpotlightPending(opts) {
		renderCatalogGridSkeleton(c, opts)
		return
	}
	title := tr(c, "models.catalog.empty_title")
	desc := tr(c, "models.catalog.empty_desc")
	if opts.isRemote && !opts.remoteNode.Online {
		desc = tr(c, "models.catalog.offline_desc")
	}
	var action func()
	if !opts.isRemote && !s.deviceCollectionBlocked() {
		action = func() {
			outlineButton(c, tr(c, "downloads.starter.redetect")).OnClick(s.refreshDevice)
		}
	}
	emptyGuideCard(c, emptyGuideOptions{
		Icon: remixicon.Layers, Title: title, Description: desc, Surface: emptySunken, Action: action,
	})
}

func (s *viewState) renderCatalogDirectoryHeader(c *ui.Context, st *modelCatalogUIState, snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	t := tokens(c)
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Justify(ui.SpaceBetween).Wrap().Gap(t.Space.Rel.Tight).Children(func() {
		ui.Row(c).Grow(1).MinWidth(240).MaxWidthPercent(100).AlignItems(ui.Center).Wrap().Gap(t.Space.Rel.Tight).Children(func() {
			ui.Row(c).MinHeight(t.Control.MD).AlignItems(ui.Center).Children(func() {
				heading(c, tr(c, "library.section.catalog_models"), 2)
			})
			s.renderCatalogCurationPills(c, st)
			if st.engineFilter == "all" && len(snap.PendingForHardware) > 0 {
				if inlineButton(c, components.ButtonOutline, trf(c, "models.catalog.batch.action", "count", len(snap.PendingForHardware))).FontFeatures("tnum").Clicked() {
					st.batchPlanOpen = !st.batchPlanOpen
				}
			}
		})
		ui.Row(c.Key("catalog-source-slot-" + opts.nodeKey)).Shrink(0).MaxWidthPercent(100).MinHeight(t.Control.MD).AlignItems(ui.Center).Children(func() {
			modelSourceSegmented(c, tr(c, "downloads.models.source_label"), opts.source, "ModelScope", opts.onSourceChange)
		})
	})
	collapseRevealPadded(c, "catalog-batch-panel", st.engineFilter == "all" && st.batchPlanOpen, collapseSpacing{Top: t.Space.Inset.NestedY}, func() {
		s.renderCatalogPendingBatchPanel(c, snap, opts)
	})
}

func renderCompatibleOnly(c *ui.Context, st *modelCatalogUIState) {
	sweepOptionChip(c, "catalog-only-compat", tr(c, "models.catalog.only_compatible"), &st.onlyCompatible)
}

func (s *viewState) renderCatalogFilterBar(c *ui.Context, st *modelCatalogUIState) {
	t := tokens(c)
	bar := ui.Row(c.Key("catalog-filter-bar")).FillWidth().MinWidth(0).AlignItems(ui.Center).Justify(ui.SpaceBetween).Wrap().Gap(t.Space.Rel.Tight)
	barW := containerWidth(c, bar, 0)
	selectW := catalogEngineSelectWidth(c)
	versionW := s.catalogVersionFilterWidth(c, st)
	reservedW := selectW + t.Space.Rel.Tight
	if versionW > 0 {
		reservedW += versionW + t.Space.Rel.Tight
	}
	availSearchW := max(float32(120), barW-reservedW)
	bar.Children(func() {
		ui.Row(c).MaxWidthPercent(100).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			withContainerWidthHint(c, availSearchW, func() {
				modelCardSearchControl(c, "catalog-models-search", &s.modelLibrary.catalogQuery, tr(c, "models.search.catalog_placeholder")).
					MinWidth(0).Shrink(1)
			})
			s.renderCatalogEngineSelect(c, st)
			s.renderCatalogVersionFilter(c, st)
		})
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			s.renderCatalogIntentChips(c, st)
			renderCompatibleOnly(c, st)
		}).MinWidth(0).MaxWidthPercent(100)
	})
}

func (s *viewState) renderCatalogDirectoryGrid(c *ui.Context, st *modelCatalogUIState, shown []inferyard.ModelCatalogFamily, opts unifiedCatalogOpts, scopeKey string, spotlightHeader func()) {
	t := tokens(c)
	ui.Column(c.Key("unified-catalog-results-" + opts.nodeKey)).FillWidth().MinWidth(0).MinHeight(220).Gap(t.Space.Rel.Tight).Children(func() {
		if len(shown) == 0 {
			s.renderCatalogNoMatches(c, st)
			return
		}
		cols := modelCardGridColumns(c, len(shown))
		pageSize := modelCardPageSize(cols)
		pageItems, _, totalPages := paginateModelSlice(shown, &s.modelLibrary.catalogPage, pageSize)
		renderPaginatedModelGrid(c, paginatedModelGridOpts{
			key: "unified-catalog-grid-" + opts.nodeKey, scopeKey: scopeKey, cols: cols,
			pageItemsCount: len(pageItems), pageSize: pageSize, totalPages: totalPages, header: spotlightHeader,
		}, func() {
			for _, fam := range pageItems {
				s.renderCatalogFamilyCard(c, fam, opts)
			}
		})
		modelCardPaginationBar(c, "unified-catalog-pager-"+opts.nodeKey, &s.modelLibrary.catalogPage, totalPages, len(shown))
	})
}

func (s *viewState) renderCatalogNoMatches(c *ui.Context, st *modelCatalogUIState) {
	if st.engineFilter == "all" {
		modelCardSearchNoMatch(c, s.resetModelSearch)
		return
	}
	name := cmp.Or(st.engineName, engineFamilyTitle(st.engineFilter, st.engineFilter))
	emptyGuideCard(c, emptyGuideOptions{
		Icon: remixicon.FileSearch, Title: trf(c, "models.catalog.engine.no_matches", "name", name), Surface: emptySunken,
		Action: func() { ghostButton(c, tr(c, "models.catalog.browse_all")).OnClick(s.resetModelSearch) },
	})
}

func (s *viewState) renderCatalogUnsupportedFold(c *ui.Context, incompat []inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := tokens(c)
	componentFoldKeyed(c, "catalog-unsupported-fold-"+opts.nodeKey, trf(c, "models.catalog.fold.unsupported", "count", len(incompat)), func() {
		vStack(c, t.Space.Rel.Atomic, func() {
			for _, fam := range incompat {
				s.renderCatalogUnsupportedRow(c, fam, opts)
			}
		})
	})
}

func (s *viewState) renderCatalogDirectory(c *ui.Context, st *modelCatalogUIState, snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	t := tokens(c)
	s.modelLibrary.syncCatalogQuery()
	query := strings.ToLower(strings.TrimSpace(s.modelLibrary.catalogQuery))
	compat, incompat := s.filterCatalogFamilies(snap.Families, st, query, contextLocale(c))

	// When searching explicitly, show matching families even if incompatible so search always finds them.
	hideIncompat := st.onlyCompatible && query == ""
	shown := compat
	if !hideIncompat {
		shown = append(append([]inferyard.ModelCatalogFamily{}, compat...), incompat...)
	}
	totalShownCount := len(shown)

	var primaryFam inferyard.ModelCatalogFamily
	hasPrimary, showPrimary := false, false
	if st.engineFilter != "all" && len(compat) > 0 {
		if idx := s.filteredRecommendation(compat, st); idx >= 0 {
			primaryFam = compat[idx]
			showPrimary = s.modelLibrary.catalogPage == 0
			shown = append(append([]inferyard.ModelCatalogFamily{}, shown[:idx]...), shown[idx+1:]...)
			hasPrimary = true
		}
	}

	dirHost := ui.Column(c.Key("catalog-dir-" + opts.nodeKey)).FillWidth().MinWidth(0).Gap(0)
	orderState := ui.Local(dirHost, "catalog-display-order", func() catalogDisplayOrderState { return catalogDisplayOrderState{} })
	scopeKey := fmt.Sprintf("%s|%s|%s|%s|%s|%t|%s", opts.nodeKey, st.engineFilter, st.engineName, st.intentFilter, st.curationFilter, hideIncompat, query)
	shown = stabilizeCatalogFamilyOrder(orderState, scopeKey, shown)

	dirHost.Children(func() {
		s.renderCatalogDirectoryHeader(c, st, snap, opts)
		ui.Column(c.Key("catalog-filter-section-"+opts.nodeKey)).FillWidth().MinWidth(0).
			Padding(t.Space.Inset.NestedY, 0, 0, 0).Transition(siblingPositionTransition(c)).Children(func() {
			s.renderCatalogFilterBar(c, st)
		})
		collapseRevealPadded(c, "catalog-versions-wrap-"+opts.nodeKey, st.engineFilter != "all", collapseSpacing{Top: t.Space.Inset.NestedY}, func() {
			s.renderCatalogVersions(c, st, totalShownCount)
		})
		if hasPrimary && len(shown) == 0 {
			collapseRevealPadded(c, "catalog-spotlight-wrap-"+opts.nodeKey, showPrimary, collapseSpacing{Top: t.Space.Inset.NestedY}, func() {
				s.renderCatalogSpotlightPrimary(c, primaryFam, opts)
			})
		} else {
			spotlightHeader := func() {
				collapseRevealPadded(c, "catalog-spotlight-wrap-"+opts.nodeKey, showPrimary, collapseSpacing{Bottom: t.Space.Inset.NestedY}, func() {
					s.renderCatalogSpotlightPrimary(c, primaryFam, opts)
				})
			}
			ui.Column(c.Key("catalog-grid-section-"+opts.nodeKey)).FillWidth().MinWidth(0).
				Padding(t.Space.Inset.NestedY, 0, 0, 0).Children(func() {
				s.renderCatalogDirectoryGrid(c, st, shown, opts, scopeKey, spotlightHeader)
			})
		}
		if hideIncompat && len(incompat) > 0 {
			foldTr := collapseTransition(c)
			foldTr.Position = false
			ui.Column(c.Key("catalog-unsupported-fold-wrap-"+opts.nodeKey)).FillWidth().MinWidth(0).
				Padding(t.Space.Inset.NestedY, 0, 0, 0).Transition(foldTr).Children(func() {
				s.renderCatalogUnsupportedFold(c, incompat, opts)
			})
		}
	})
}
