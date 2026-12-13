package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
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
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Justify(ui.SpaceBetween).Wrap().Gap(t.Density.Row).Children(func() {
		ui.Row(c).Grow(1).MinWidth(240).MaxWidthPercent(100).AlignItems(ui.Center).Wrap().Gap(t.Density.Row).Children(func() {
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
	collapseRevealPadded(c, "catalog-batch-panel", st.engineFilter == "all" && st.batchPlanOpen, collapseSpacing{Top: t.Density.Row}, func() {
		s.renderCatalogPendingBatchPanel(c, snap, opts)
	})
}

func renderCompatibleOnly(c *ui.Context, st *modelCatalogUIState) {
	sweepOptionChip(c, "catalog-only-compat", tr(c, "models.catalog.only_compatible"), &st.onlyCompatible)
}

func (s *viewState) renderCatalogFilterBar(c *ui.Context, st *modelCatalogUIState) {
	t := tokens(c)
	bar := ui.Row(c.Key("catalog-filter-bar")).FillWidth().MinWidth(0).AlignItems(ui.Center).Justify(ui.SpaceBetween).Wrap().Gap(t.Density.Row)
	barW := containerWidth(c, bar, 0)
	selectW := catalogEngineSelectWidth(c)
	versionW := s.catalogVersionFilterWidth(c, st)
	reservedW := selectW + t.Density.Row
	if versionW > 0 {
		reservedW += versionW + t.Density.Row
	}
	availSearchW := max(float32(120), barW-reservedW)
	bar.Children(func() {
		ui.Row(c).MaxWidthPercent(100).MinWidth(0).AlignItems(ui.Center).Gap(t.Density.Row).Children(func() {
			withContainerWidthHint(c, availSearchW, func() {
				modelCardSearchControl(c, "catalog-models-search", &s.modelLibrary.catalogQuery, tr(c, "models.search.catalog_placeholder")).
					MinWidth(0).Shrink(1)
			})
			s.renderCatalogEngineSelect(c, st)
			s.renderCatalogVersionFilter(c, st)
		})
		hWrapCenter(c, t.Density.Row, func() {
			s.renderCatalogIntentChips(c, st)
			renderCompatibleOnly(c, st)
		}).MinWidth(0).MaxWidthPercent(100)
	})
}

func (s *viewState) renderCatalogDirectoryGrid(c *ui.Context, st *modelCatalogUIState, shown []inferyard.ModelCatalogFamily, opts unifiedCatalogOpts, scopeKey string, spotlightHeader func()) {
	t := tokens(c)
	ui.Column(c.Key("unified-catalog-results-" + opts.nodeKey)).FillWidth().MinWidth(0).MinHeight(220).Gap(t.Density.Row).Children(func() {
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
		vStack(c, t.Density.Tight, func() {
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
			Padding(t.Density.Row, 0, 0, 0).Transition(siblingPositionTransition(c)).Children(func() {
			s.renderCatalogFilterBar(c, st)
		})
		collapseRevealPadded(c, "catalog-versions-wrap-"+opts.nodeKey, st.engineFilter != "all", collapseSpacing{Top: t.Density.Row}, func() {
			s.renderCatalogVersions(c, st, totalShownCount)
		})
		if hasPrimary && len(shown) == 0 {
			collapseRevealPadded(c, "catalog-spotlight-wrap-"+opts.nodeKey, showPrimary, collapseSpacing{Top: t.Density.Row}, func() {
				s.renderCatalogSpotlightPrimary(c, primaryFam, opts)
			})
		} else {
			spotlightHeader := func() {
				collapseRevealPadded(c, "catalog-spotlight-wrap-"+opts.nodeKey, showPrimary, collapseSpacing{Bottom: t.Density.Row}, func() {
					s.renderCatalogSpotlightPrimary(c, primaryFam, opts)
				})
			}
			ui.Column(c.Key("catalog-grid-section-"+opts.nodeKey)).FillWidth().MinWidth(0).
				Padding(t.Density.Row, 0, 0, 0).Children(func() {
				s.renderCatalogDirectoryGrid(c, st, shown, opts, scopeKey, spotlightHeader)
			})
		}
		if hideIncompat && len(incompat) > 0 {
			foldTr := collapseTransition(c)
			foldTr.Position = false
			ui.Column(c.Key("catalog-unsupported-fold-wrap-"+opts.nodeKey)).FillWidth().MinWidth(0).
				Padding(t.Density.Row, 0, 0, 0).Transition(foldTr).Children(func() {
				s.renderCatalogUnsupportedFold(c, incompat, opts)
			})
		}
	})
}

func renderCatalogFilterChip(c *ui.Context, key, lbl string, active, tabular bool) bool {
	t := tokens(c)
	chip := ui.Row(c.Key(key)).AlignItems(ui.Center).MinHeight(t.Control.XS).
		Padding(2, t.Density.Row).Radius(t.Radius.Control).Role(ui.RoleButton).Focusable().Label(lbl)
	chip.Checked(active)
	applySweepSelectableStyle(c, chip, active, t.Color.BorderStrong, t.Color.BorderDefault)
	chip.Children(func() {
		fg := pick(active, stateScale(c, stateActive).Fg, t.Color.FgSecondary)
		ui.Box(c).MinWidth(boldStableWidth(c, lbl, t.Type.Caption)).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			truncText(c, lbl, t.Type.Caption, pick(active, 600, 500), fg, tabular)
		})
	})
	return chip.Clicked()
}

func (s *viewState) renderCatalogCurationPills(c *ui.Context, st *modelCatalogUIState) {
	t := tokens(c)
	items := []struct{ id, key string }{
		{"all", "models.catalog.curation.all"},
		{"verified", "models.catalog.curation.verified"},
		{"pending", "models.catalog.curation.pending"},
	}
	hShrink(c, t.Density.Tight, func() {
		for _, it := range items {
			if renderCatalogFilterChip(c, "cat-cur-"+it.id, tr(c, it.key), st.curationFilter == it.id, it.id != "all") {
				st.curationFilter = it.id
				s.modelLibrary.catalogPage = 0
			}
		}
	}).MinWidth(0).MaxWidthPercent(100)
}

func (s *viewState) renderCatalogIntentChips(c *ui.Context, st *modelCatalogUIState) {
	t := tokens(c)
	intents := []struct{ id, key string }{
		{"all", "models.catalog.intent.all"},
		{"balanced", "models.catalog.intent.balanced"},
		{"coding", "models.catalog.intent.coding"},
		{"fast", "models.catalog.intent.fast"},
		{"quality", "models.catalog.intent.quality"},
		{"long_context", "models.catalog.intent.long_context"},
	}
	hWrapCenter(c, t.Density.Tight, func() {
		for _, it := range intents {
			if renderCatalogFilterChip(c, "cat-intent-"+it.id, tr(c, it.key), st.intentFilter == it.id, false) {
				st.intentFilter = it.id
				s.modelLibrary.catalogPage = 0
			}
		}
	}).MinWidth(0).MaxWidthPercent(100)
}

func catalogEngineSelectWidth(c *ui.Context) float32 {
	t := tokens(c)
	labels := []string{tr(c, "models.catalog.engine.all")}
	for _, family := range []string{"mlx-lm", "omlx", "llama-cpp", "polystrata", "strata", "ninfer", "vllm"} {
		labels = append(labels, engineFamilyTitle(family, family))
	}
	var maxOptW float32
	for _, lbl := range labels {
		if w, _ := c.MeasureText(0, ui.Span{Text: lbl, Size: t.Type.Body}); w > maxOptW {
			maxOptW = w
		}
	}
	return min(float32(180), max(float32(132), float32(math.Ceil(float64(maxOptW)))+48+14+t.Density.Row))
}

func (s *viewState) renderCatalogEngineSelect(c *ui.Context, st *modelCatalogUIState) {
	t := tokens(c)
	opts := []richSelectOption[string]{{Value: "all", Label: tr(c, "models.catalog.engine.all"), Leading: func() {
		components.Icon(c, remixicon.Cpu).Size(14, 14).Shrink(0).TextColor(t.Color.FgSecondary)
	}}}
	for _, family := range []string{"mlx-lm", "omlx", "llama-cpp", "polystrata", "strata", "ninfer", "vllm"} {
		opts = append(opts, richSelectOption[string]{Value: family, Label: engineFamilyTitle(family, family), Leading: func() {
			renderBrandEngineIcon(c, family, 14, t.Color.FgPrimary)
		}})
	}
	ui.Box(c).Width(catalogEngineSelectWidth(c)).MaxWidthPercent(100).Shrink(0).Children(func() {
		before := st.engineFilter
		renderStudioSelect(c, studioSelectSpec[string]{
			Key: "catalog-engine-select", Name: tr(c, "models.catalog.engine.label"),
			Selected: &st.engineFilter, Options: opts, MinPopupW: 160, Rich: true,
		})
		if before != st.engineFilter {
			st.engineName, st.batchPlanOpen, s.modelLibrary.catalogPage = "", false, 0
		}
	})
}

func renderCatalogFamilyVariantWell(c *ui.Context, v inferyard.ModelCatalogVariant) {
	t := tokens(c)
	detail := c.Theme().Rem(.86)
	sunkenColumn(c, t.Density.Tight+2, t.Density.Row+2, 2, func() {
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Density.Row).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
				truncTextMiddle(c, v.Quantization, t.Type.Caption, 600, t.Color.FgPrimary, false).FillWidth()
				ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Density.Tight + 2).Children(func() {
					ui.Text(c, starterEngineLabel(core.CatalogVariantEngineFamily(v))).FontSize(detail).FontWeight(500).TextColor(t.Color.FgSecondary).Shrink(0).SingleLine()
					mutedNum(c, catalogHumanSize(v.DownloadBytes)).FontSize(detail).Shrink(0).SingleLine()
					truncTextMiddle(c, catalogFitReasonText(c, v.Fit), detail, 400, t.Color.FgTertiary, false).Grow(1).MinWidth(0)
				})
			})
			ui.Column(c).AlignItems(ui.End).Shrink(0).Gap(1).MinHeight(captionLineHeight(c) * 2).Children(func() {
				if v.Evidence != nil && v.Evidence.Passed != nil && v.Evidence.Total != nil {
					truncText(c, fmt.Sprintf("%d/%d", *v.Evidence.Passed, *v.Evidence.Total), t.Type.Caption, 600, t.Color.FgPrimary, true)
					if v.Evidence.SpeedTPS != nil {
						mutedNum(c, compactCatalogSpeed(c, v)).FontSize(detail).SingleLine()
					}
				} else {
					secondaryCaption(c, tr(c, "models.catalog.unmeasured")).SingleLine()
					tertiaryCaption(c, "—").SingleLine()
				}
			})
		})
	})
}

func (s *viewState) renderCatalogFamilyCard(c *ui.Context, fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := tokens(c)
	locale := contextLocale(c)
	v := fam.BestVariant
	v.Fit = s.catalogLaunchFor(fam, v).fit
	bestEntry := core.CatalogEntryFromVariant(fam, v, locale)
	sourcePref := "huggingface"
	if opts.source != nil && strings.TrimSpace(*opts.source) != "" {
		sourcePref = *opts.source
	}
	links := modelCatalogHomepages(bestEntry, sourcePref)
	isSelected := s.modelCatalog.drawerOpen && s.modelCatalog.drawerFamilyID == fam.ID
	cardPrefix := cmp.Or(opts.keyPrefix, "cat")
	fitBadgeW := catalogFitBadgeMinWidth(c)

	modelCardShellLabeled(c, cardPrefix+"-fam-"+opts.nodeKey+"-"+fam.ID, fam.Title, isSelected, func() {
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Gap(t.Density.Row).Children(func() {
			modelIconBox(c, fam.Title, 32, t.Radius.Control)
			ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
				ui.Row(c).FillWidth().MinWidth(0).MinHeight(t.Control.SM).AlignItems(ui.Center).Gap(t.Density.Tight).Children(func() {
					truncTextMiddle(c, fam.Title, t.Type.Body, 600, t.Color.FgPrimary, false).Grow(1)
					s.modelCardHomepageButtons(c, modelCatalogTitle(bestEntry), links)
				})
				ui.Row(c).FillWidth().MinWidth(0).MinHeight(badgeRowMinHeight(c)).AlignItems(ui.Center).Gap(t.Density.Tight).Children(func() {
					renderCatalogCurationBadge(c, fam.CurationTier)
					inlineBadge(c, catalogFitLabel(c, v.Fit.Level), catalogFitStateKind(v.Fit.Level), badgeOptions{Size: sizeSM, Style: badgeSoft}).MinWidth(fitBadgeW)
					if isHuggingFaceOnlyVariant(v) {
						renderHuggingFaceOnlyBadge(c)
					}
				})
				metaText := strings.Join(nonEmptyStrings(fam.Publisher, fam.Params, fam.Architecture), " / ")
				ui.Row(c).FillWidth().MinWidth(0).MinHeight(shellLabelLineHeight(c)).AlignItems(ui.Center).Children(func() {
					if metaText != "" {
						truncTextMiddle(c, metaText, c.Theme().Rem(.86), 400, t.Color.FgSecondary, true).Grow(1).MinWidth(0)
					}
				})
			})
		})

		summaryText := v.Summary.ForLocale(locale)
		if strings.TrimSpace(summaryText) == "" {
			summaryText = fam.Summary.ForLocale(locale)
		}
		sumEl := secondaryCaption(c, summaryText).MaxLines(2).MinHeight(captionLineHeight(c) * 2)
		if summaryText != "" {
			studioTooltipIfTruncated(c, sumEl, summaryText, summaryText, t.Type.Caption, false)
		}
		ui.Column(c).FillWidth().Grow(1).Justify(ui.End).Gap(t.Density.Row).Children(func() {
			renderCatalogMemoryBar(c, v.Fit)
			renderCatalogFamilyVariantWell(c, v)
		})

		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Density.Row).Children(func() {
			label := trf(c, "models.catalog.variants_count", "count", len(fam.Variants))
			varBtn := sizedIconLabelButton(c, components.ButtonGhost, sizeSM, buttonIconTrailing, remixicon.ChevronRight, label)
			varBtn.AlignSelf(ui.Center).Label(trf(c, "models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants)))
			if varBtn.Clicked() {
				s.openModelFamilyDrawer(opts.nodeKey, fam.ID, v.ID)
			}
			ui.Box(c).Grow(1)
			s.renderCatalogVariantCTA(c, fam, v, opts, true)
		})
	})
}

func sliceContainsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func familyMatchesQuery(fam inferyard.ModelCatalogFamily, q, locale string) bool {
	if strings.Contains(strings.ToLower(fam.Title+" "+fam.Publisher+" "+fam.Architecture+" "+fam.Params+" "+fam.Summary.ForLocale(locale)), q) {
		return true
	}
	for _, v := range fam.Variants {
		engine := starterEngineLabel(core.CatalogVariantEngineFamily(v))
		if strings.Contains(strings.ToLower(v.ID+" "+v.Title.ForLocale(locale)+" "+v.Engine+" "+engine+" "+v.Quantization), q) {
			return true
		}
	}
	return false
}
