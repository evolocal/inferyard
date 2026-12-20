package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) modelsCatalogOpts(isRemote bool, node core.NodeSnapshot) unifiedCatalogOpts {
	if isRemote {
		return unifiedCatalogOpts{
			nodeKey:       node.Record.NodeID,
			targetLabel:   s.nodeName(node),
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
		targetLabel:    tr("models.catalog.local_target"),
		rawDeviceJSON:  s.device.Snapshot,
		source:         &st.modelSource,
		onSourceChange: st.setDirectModelSource,
	}
}

func (s *viewState) renderLocalUnifiedModelCatalog(st *downloadsUIState) {
	s.renderUnifiedModelCatalog(unifiedCatalogOpts{
		nodeKey:        "local",
		targetLabel:    tr("models.catalog.local_target"),
		rawDeviceJSON:  s.device.Snapshot,
		source:         &st.modelSource,
		onSourceChange: st.setDirectModelSource,
	})
}

func (s *viewState) renderRemoteUnifiedModelCatalog(node core.NodeSnapshot, assets inferyard.AssetScan) {
	s.renderUnifiedModelCatalog(unifiedCatalogOpts{
		nodeKey:       node.Record.NodeID,
		targetLabel:   s.nodeName(node),
		rawDeviceJSON: node.DeviceSnapshot.Snapshot,
		source:        &s.nodes.remoteModelSource,
		isRemote:      true,
		remoteNode:    node,
		remoteAssets:  assets,
	})
}

func (s *viewState) renderUnifiedModelCatalog(opts unifiedCatalogOpts) {
	snap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
	st := s.ensureModelCatalogUI()
	if len(snap.Families) == 0 {
		s.renderCatalogEmptyState(opts)
		return
	}
	s.renderCatalogDirectory(st, snap, opts)
}

func (s *viewState) renderCatalogEmptyState(opts unifiedCatalogOpts) {
	if s.isCatalogSpotlightPending(opts) {
		renderCatalogGridSkeleton(opts)
		return
	}
	title := tr("models.catalog.empty_title")
	desc := tr("models.catalog.empty_desc")
	if opts.isRemote && !opts.remoteNode.Online {
		desc = tr("models.catalog.offline_desc")
	}
	var action func()
	if !opts.isRemote && !s.deviceCollectionBlocked() {
		action = func() {
			outlineButton(tr("downloads.starter.redetect")).OnClick(func() {
				s.refreshDevice()
				s.notify()
			})
		}
	}
	emptyGuideCard(emptyGuideOptions{
		Icon: remixicon.Layers, Title: title, Description: desc, Surface: emptySunken, Action: action,
	})
}

func (s *viewState) renderCatalogDirectoryHeader(st *modelCatalogUIState, snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Justify(style.SpaceBetween), style.Wrap(true), style.Gap(t.Space.Rel.Tight)).Children(func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(240), style.MaxWidth(style.Percent(100)), style.Align(style.Center), style.Wrap(true), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Row().Style(style.MinHeight(t.Control.MD), style.Align(style.Center)).Children(func() {
				heading(tr("library.section.catalog_models"), 2)
			})
			s.renderCatalogCurationPills(st)
			if st.engineFilter == "all" && len(snap.PendingForHardware) > 0 {
				inlineButton(design.ButtonOutline, trf("models.catalog.batch.action", "count", len(snap.PendingForHardware))).Style(style.FontFeatures("tnum")).OnClick(func() {
					st.batchPlanOpen = !st.batchPlanOpen
					s.notify()
				})
			}
		})
		ui.Row().Key("catalog-source-slot-"+opts.nodeKey).Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.MD), style.Align(style.Center)).Children(func() {
			modelSourceSegmented(tr("downloads.models.source_label"), opts.source, "ModelScope", opts.onSourceChange)
		})
	})
	collapseRevealPadded("catalog-batch-panel", st.engineFilter == "all" && st.batchPlanOpen, collapseSpacing{Top: t.Space.Inset.NestedY}, func() {
		s.renderCatalogPendingBatchPanel(snap, opts)
	})
}

func renderCompatibleOnly(st *modelCatalogUIState) {
	sweepOptionChip("catalog-only-compat", tr("models.catalog.only_compatible"), &st.onlyCompatible)
}

func (s *viewState) renderCatalogFilterBar(st *modelCatalogUIState, nodeKey string, snap inferyard.ModelCatalogSnapshot) {
	t := design.TokensOf()
	bar := ui.Row().Key("catalog-filter-bar").Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Wrap(true), style.Gap(t.Space.Rel.Tight))
	barW := containerWidth(bar, 0)
	selectW := catalogEngineSelectWidth()
	versionW := s.catalogVersionFilterWidth(st)
	reservedW := selectW + t.Space.Rel.Tight
	if versionW > 0 {
		reservedW += versionW + t.Space.Rel.Tight
	}
	availSearchW := max(float32(120), barW-reservedW)
	bar.Children(func() {
		ui.Row().Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			withContainerWidthHint(availSearchW, func() {
				modelCardSearchControl("catalog-models-search", &s.modelLibrary.catalogQuery, tr("models.search.catalog_placeholder")).
					Style(style.MinWidth(0), style.Shrink(1))
			})
			s.renderCatalogEngineSelect(st, nodeKey, snap)
			s.renderCatalogVersionFilter(st)
		})
		hWrapCenter(t.Space.Rel.Tight, func() {
			s.renderCatalogIntentChips(st)
			renderCompatibleOnly(st)
		}).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)))
	})
}

func (s *viewState) renderCatalogDirectoryGrid(st *modelCatalogUIState, snap inferyard.ModelCatalogSnapshot, shown []inferyard.ModelCatalogFamily, opts unifiedCatalogOpts, scopeKey string, spotlightHeader func()) {
	t := design.TokensOf()
	ui.Column().Key("unified-catalog-results-"+opts.nodeKey).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(220), style.Gap(t.Space.Rel.Tight)).Children(func() {
		if len(shown) == 0 {
			s.renderCatalogNoMatches(st, opts, snap)
			return
		}
		cols := modelCardGridColumns(len(shown))
		pageSize := modelCardPageSize(cols)
		pageItems, _, totalPages := paginateModelSlice(shown, &s.modelLibrary.catalogPage, pageSize)
		renderPaginatedModelGrid(paginatedModelGridOpts{
			key: "unified-catalog-grid-" + opts.nodeKey, scopeKey: scopeKey, cols: cols,
			pageItemsCount: len(pageItems), pageSize: pageSize, totalPages: totalPages, header: spotlightHeader,
		}, func() {
			for _, fam := range pageItems {
				s.renderCatalogFamilyCard(fam, opts)
			}
		})
		modelCardPaginationBar("unified-catalog-pager-"+opts.nodeKey, &s.modelLibrary.catalogPage, totalPages, len(shown))
	})
}

func (s *viewState) renderCatalogNoMatches(st *modelCatalogUIState, opts unifiedCatalogOpts, snap inferyard.ModelCatalogSnapshot) {
	reset := func() {
		s.resetModelSearch()
		s.notify()
	}
	if st.engineFilter == "all" {
		modelCardSearchNoMatch(reset)
		return
	}
	if st.engineFilter == inferyard.StrataFamily && s.cachedSupportedModelsCount(opts.nodeKey, snap, st.engineFilter, st.engineName) == 0 {
		emptyGuideCard(emptyGuideOptions{
			Icon:        remixicon.FileSearch,
			Title:       tr("models.catalog.engine.strata_empty_title"),
			Description: tr("models.catalog.engine.strata_empty_desc"),
			Surface:     emptySunken,
			Action:      func() { ghostButton(tr("models.catalog.browse_all")).OnClick(reset) },
		})
		return
	}
	name := cmp.Or(st.engineName, engineFamilyTitle(st.engineFilter, st.engineFilter))
	emptyGuideCard(emptyGuideOptions{
		Icon: remixicon.FileSearch, Title: trf("models.catalog.engine.no_matches", "name", name), Surface: emptySunken,
		Action: func() { ghostButton(tr("models.catalog.browse_all")).OnClick(reset) },
	})
}

func (s *viewState) renderCatalogUnsupportedFold(incompat []inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	design.FoldKeyed("catalog-unsupported-fold-"+opts.nodeKey, trf("models.catalog.fold.unsupported", "count", len(incompat)), func() {
		vStack(t.Space.Rel.Atomic, func() {
			for _, fam := range incompat {
				s.renderCatalogUnsupportedRow(fam, opts)
			}
		})
	})
}

func collapseNoPositionTransition() style.Attr {
	if !design.MotionAnimated() {
		return style.Attr{}
	}
	k := design.MotionAccordion
	tk := k.Tokens()
	collapsed := style.Of(style.Collapse(true), style.Opacity(0))
	return style.Of(
		ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Duration: max(k.Dur(tk.Duration), time.Millisecond), Ease: design.MotionEaseOut},
			ExitDuration: max(k.Dur(tk.Exit), time.Millisecond),
			ExitEase:     design.MotionEaseOut,
			Height:       true,
			Opacity:      true,
		}),
		style.Enter(collapsed),
		style.Exit(collapsed),
	)
}

func (s *viewState) renderCatalogDirectory(st *modelCatalogUIState, snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	querySig := bindSignal(&s.modelLibrary.catalogQuery, false)
	dirHost := ui.Column().Key("catalog-dir-"+opts.nodeKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0))
	orderState := pageWindowState("catalog-display-order-"+opts.nodeKey, func() catalogDisplayOrderState { return catalogDisplayOrderState{} })

	dirHost.Children(func() {
		s.renderCatalogDirectoryHeader(st, snap, opts)
		ui.Column().Key("catalog-filter-section-"+opts.nodeKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(t.Space.Inset.NestedY, 0, 0, 0), siblingPositionTransition()).Children(func() {
			s.renderCatalogFilterBar(st, opts.nodeKey, snap)
		})
		ui.Dynamic(func() {
			rawQuery := querySig.Get()
			s.modelLibrary.catalogQuery = rawQuery
			s.modelLibrary.syncCatalogQuery()
			query := strings.ToLower(strings.TrimSpace(rawQuery))
			compat, incompat := s.filterCatalogFamilies(snap.Families, st, query, design.ContextLocale())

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

			scopeKey := fmt.Sprintf("%s|%s|%s|%s|%s|%t|%s", opts.nodeKey, st.engineFilter, st.engineName, st.intentFilter, st.curationFilter, hideIncompat, query)
			shown = stabilizeCatalogFamilyOrder(orderState, scopeKey, shown)

			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)).Children(func() {
				collapseRevealPadded("catalog-versions-wrap-"+opts.nodeKey, st.engineFilter != "all", collapseSpacing{Top: t.Space.Inset.NestedY}, func() {
					s.renderCatalogVersions(st, totalShownCount)
				})
				if hasPrimary && len(shown) == 0 {
					collapseRevealPadded("catalog-spotlight-wrap-"+opts.nodeKey, showPrimary, collapseSpacing{Top: t.Space.Inset.NestedY}, func() {
						s.renderCatalogSpotlightPrimary(primaryFam, opts)
					})
				} else {
					spotlightHeader := func() {
						collapseRevealPadded("catalog-spotlight-wrap-"+opts.nodeKey, showPrimary, collapseSpacing{Bottom: t.Space.Inset.NestedY}, func() {
							s.renderCatalogSpotlightPrimary(primaryFam, opts)
						})
					}
					ui.Column().Key("catalog-grid-section-"+opts.nodeKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(t.Space.Inset.NestedY, 0, 0, 0)).Children(func() {
						s.renderCatalogDirectoryGrid(st, snap, shown, opts, scopeKey, spotlightHeader)
					})
				}
				if hideIncompat && len(incompat) > 0 {
					ui.Column().Key("catalog-unsupported-fold-wrap-"+opts.nodeKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(t.Space.Inset.NestedY, 0, 0, 0), collapseNoPositionTransition()).Children(func() {
						s.renderCatalogUnsupportedFold(incompat, opts)
					})
				}
			})
		})
	})
}
