package pages

import (
	"cmp"
	"fmt"
	"math"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func (s *viewState) openModelFamilyDrawer(nodeKey, familyID, variantID string) {
	st := s.ensureModelCatalogUI()
	st.drawerOpen = true
	st.drawerNodeKey = nodeKey
	st.drawerFamilyID = familyID
	st.drawerVariantID = variantID
}

func (s *viewState) renderCatalogPendingBatchPanel(c *ui.Context, snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	t := tokens(c)
	sunkenColumn(c, t.Space.Inset.NestedX, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(t.Space.Rel.Tight).Children(func() {
			ui.Column(c).Grow(1).MinWidth(220).Gap(t.Space.Rel.Atomic).Children(func() {
				heading(c, trf(c, "models.catalog.batch.heading", "target", opts.targetLabel), 3)
				secondaryCaption(c, tr(c, "models.catalog.batch.sub"))
			})
			if len(snap.PendingForHardware) > 0 {
				cmdText := fmt.Sprintf("inferyard catalog plan-matrix --node %s --out pending-matrix.json", opts.nodeKey)
				if primaryButton(c, tr(c, "models.catalog.batch.copy_cmd")).Clicked() {
					s.copyDownloadText(c, tr(c, "models.catalog.batch.copy_cmd"), cmdText)
				}
			}
		})
		if len(snap.PendingForHardware) == 0 {
			tertiaryCaption(c, tr(c, "models.catalog.batch.empty"))
			return
		}
		vStack(c, t.Space.Rel.Atomic, func() {
			for _, item := range snap.PendingForHardware {
				titleNatW, _ := c.MeasureText(0, ui.Span{Text: item.FamilyTitle, Size: t.Type.Caption, Weight: 600})
				ui.Row(c.Key("batch-item-"+item.ArtifactID)).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
					Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).Radius(t.Radius.Control).Background(t.Color.Surface).Border(1, t.Color.BorderSubtle).Children(func() {
					truncTextMiddle(c, item.FamilyTitle, t.Type.Caption, 600, t.Color.FgPrimary, false).
						MinWidth(min(float32(120), titleNatW+2)).MaxWidthPercent(100)
					smBadge(c, item.Quantization, stateNeutral, badgeSoft)
					smBadge(c, item.Engine, stateNeutral, badgeSoft)
					ui.Box(c).Grow(1)
					inlineBadge(c, catalogFitLabel(c, item.Fit.Level), catalogFitStateKind(item.Fit.Level), badgeOptions{Size: sizeSM, Style: badgeSoft})
					mutedNum(c, catalogHumanSize(item.DownloadBytes)).FontSize(t.Type.ShellDetail).Shrink(0).SingleLine()
				})
			}
		})
	})
}

func (s *viewState) renderCatalogUnsupportedRow(c *ui.Context, fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := tokens(c)
	v := fam.BestVariant
	ui.Row(c.Key("cat-unsup-"+opts.nodeKey+"-"+fam.ID)).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).Radius(t.Radius.Control).Background(t.Color.Sunken).Children(func() {
		ui.Column(c).Grow(1).MinWidth(140).Gap(t.Space.Rel.Atomic).Children(func() {
			truncTextMiddle(c, fam.Title, t.Type.Caption, 600, t.Color.FgPrimary, false)
			sub := strings.Join(nonEmptyStrings(fam.Params, v.Quantization), " / ")
			subEl := tertiaryCaption(c, sub).FontFeatures("tnum").MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, subEl, sub, sub, t.Type.Caption, false)
		})
		inlineBadge(c, catalogFitReasonText(c, v.Fit), stateNeutral, badgeOptions{Size: sizeSM, Style: badgeOutline})
		if inlineButton(c, components.ButtonGhost, tr(c, "models.catalog.drawer.inspect_req")).Clicked() {
			s.openModelFamilyDrawer(opts.nodeKey, fam.ID, v.ID)
		}
	})
}

func catalogSourcePref(opts unifiedCatalogOpts) string {
	if opts.source != nil && strings.TrimSpace(*opts.source) != "" {
		return *opts.source
	}
	return "huggingface"
}

func catalogDownloadButton(c *ui.Context, key string, compact, downloading bool, bytes int64) ui.Element {
	lbl := tr(c, pick(downloading, "downloads.action.downloading", "downloads.action.download"))
	if !compact && !downloading && bytes > 0 {
		lbl = trf(c, "models.catalog.spot.download_size", "size", catalogHumanSize(bytes))
	}
	size := pick(compact, sizeSM, sizeMD)
	variant := pick(downloading || compact, components.ButtonSecondary, components.ButtonPrimary)
	return morphingLabelButton(c, key, variant, size, lbl).AlignSelf(ui.Center)
}

func compactCatalogCTASlotWidth(c *ui.Context) float32 {
	t := tokens(c)
	m := tactileButtonMetricsFor(c, sizeSM)
	measureSM := func(label string) float32 {
		w, _ := c.MeasureText(0, ui.Span{Text: label, Size: m.LabelSize, Weight: 600})
		return float32(math.Ceil(float64(w))) + tactileButtonHorizontalChrome(components.ButtonSecondary, m) + 2
	}
	dlW := measureSM(tr(c, "downloads.action.download"))
	ingW := measureSM(tr(c, "downloads.action.downloading"))
	instW := dotBadgeMinWidth(c, c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2, tr(c, "downloads.badge.installed"))
	return max(dlW, max(ingW, instW))
}

func (s *viewState) renderRemoteCatalogVariantCTAWithKey(c *ui.Context, fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, compact bool, ctaKey string) {
	t := tokens(c)
	entry := core.CatalogEntryFromVariant(fam, v, contextLocale(c))
	req := remoteCatalogModelRequest(entry, catalogSourcePref(opts))
	downloading := remoteDownloadInFlight(opts.remoteNode, req.Title, req.SourceURL)
	row := ui.Row(c).Shrink(0).MinHeight(pick(compact, t.Control.SM, t.Control.MD)).AlignItems(ui.Center).Justify(ui.End).Gap(t.Space.Rel.Tight)
	if compact {
		row.MinWidth(compactCatalogCTASlotWidth(c))
	}
	row.Children(func() {
		if !downloading && s.renderInstalledCatalogVariant(c, fam, v, entry, compact) {
			return
		}
		key := cmp.Or(ctaKey, "cat-dl-remote-"+opts.nodeKey+"-"+entry.ID)
		btn := catalogDownloadButton(c, key, compact, downloading, entry.Bytes)
		btn.Label(trf(c, "downloads.model_drawer.download_this_label", "id", entry.ID))
		btn.Disabled(downloading || !opts.remoteNode.Online || s.busy || req.SourceURL == "")
		if !downloading && btn.Clicked() {
			s.modelCatalog.drawerOpen = false
			s.requestModelDownload(remoteCatalogVariantDownloadIntent(opts.remoteNode, fam, v, entry, req))
		}
	})
}

func isPolystrataCatalogEntry(entry core.CatalogEntry) bool {
	return entry.Format == "strata_pack" || strings.TrimSpace(entry.PolystrataFamily) != ""
}

func (s *viewState) triggerLocalCatalogDownload(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, entry core.CatalogEntry, sourcePref, activeURL string) {
	s.modelCatalog.drawerOpen = false
	if !isPolystrataCatalogEntry(entry) && activeURL == "" {
		return
	}
	s.requestModelDownload(localCatalogVariantDownloadIntent(fam, v, entry, sourcePref, activeURL))
}

func starterOptionFromVariant(v inferyard.ModelCatalogVariant, locale string) starterOption {
	engine := core.CatalogVariantEngineFamily(v)
	var famPtr, sizePtr *string
	if v.PolystrataFamily != "" {
		f := v.PolystrataFamily
		famPtr = &f
	}
	if v.PolystrataModel != "" {
		sz := v.PolystrataModel
		sizePtr = &sz
	}
	return starterOption{
		Engine:             engine,
		Backend:            v.Fit.Backend,
		ModelID:            v.ID,
		ModelTitle:         v.Title.ForLocale(locale),
		Family:             famPtr,
		Size:               sizePtr,
		ModelFormat:        v.Format,
		RecommendedContext: v.RecommendedContext,
		RecommendedArgs:    append([]string(nil), v.RecommendedArgs...),
	}
}

func catalogPreferredURL(entry core.CatalogEntry, sourcePref string) string {
	if sourcePref == "modelscope" && entry.MirrorURL != "" {
		return entry.MirrorURL
	}
	return entry.URL
}

func (s *viewState) renderCatalogVariantCTA(c *ui.Context, fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, compact bool) {
	s.renderCatalogVariantCTAWithKey(c, fam, v, opts, compact, "")
}

func (s *viewState) renderCatalogVariantCTAWithKey(c *ui.Context, fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, compact bool, ctaKey string) {
	if opts.isRemote {
		s.renderRemoteCatalogVariantCTAWithKey(c, fam, v, opts, compact, ctaKey)
		return
	}
	t := tokens(c)
	entry := core.CatalogEntryFromVariant(fam, v, contextLocale(c))
	sourcePref := catalogSourcePref(opts)
	downloading := s.isModelEntryDownloading(entry)
	row := ui.Row(c).Shrink(0).MinHeight(pick(compact, t.Control.SM, t.Control.MD)).AlignItems(ui.Center).Justify(ui.End).Gap(t.Space.Rel.Tight)
	if compact {
		row.MinWidth(compactCatalogCTASlotWidth(c))
	}
	row.Children(func() {
		if !downloading && s.renderInstalledCatalogVariant(c, fam, v, entry, compact) {
			return
		}
		activeURL := catalogPreferredURL(entry, sourcePref)
		key := cmp.Or(ctaKey, "cat-dl-local-"+entry.ID)
		btn := catalogDownloadButton(c, key, compact, downloading, entry.Bytes)
		btn.Label(trf(c, "downloads.model_drawer.download_this_label", "id", entry.ID))
		btn.Disabled(downloading || s.busy || (activeURL == "" && !isPolystrataCatalogEntry(entry)))
		if !downloading && btn.Clicked() {
			s.triggerLocalCatalogDownload(fam, v, entry, sourcePref, activeURL)
		}
	})
}

func (s *viewState) renderInstalledCatalogVariant(c *ui.Context, fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, entry core.CatalogEntry, compact bool) bool {
	if s.remoteView() || s.catalogEngineFilterActive() {
		plan := s.catalogLaunchFor(fam, v)
		if !plan.installed && (s.remoteView() || !s.isModelEntryDownloaded(entry)) {
			return false
		}
		if !compact && plan.canLaunch() {
			svc, running := s.findRunningServiceByModelEngine(plan.model.Name, plan.engine.Name)
			s.renderInstalledServiceActions(c, svc, running, func(configure bool) {
				s.modelCatalog.drawerOpen = false
				s.launchStarterPair(plan.opt, plan.model, plan.engine, configure)
			})
			return true
		}
	} else if opt := starterOptionFromVariant(v, contextLocale(c)); s.isStarterOptionInstalled(opt) {
		if !compact {
			s.renderStarterInstalledCTAs(c, opt)
			return true
		}
	} else if !s.isCatalogModelInstalled(entry) {
		return false
	}
	smBadge(c, tr(c, "downloads.badge.installed"), stateSuccess, badgeSoft)
	return true
}

func (s *viewState) isCatalogModelInstalled(entry core.CatalogEntry) bool {
	for _, m := range s.registry.Models {
		if entry.URL != "" && (m.SourceURL == entry.URL || (entry.MirrorURL != "" && m.SourceURL == entry.MirrorURL)) {
			return true
		}
	}
	return false
}

func (s *viewState) drawerCatalogOpts(c *ui.Context) unifiedCatalogOpts {
	opts := unifiedCatalogOpts{
		nodeKey:       "local",
		targetLabel:   tr(c, "models.catalog.local_target"),
		rawDeviceJSON: s.device.Snapshot,
	}
	if dlUI := s.ensureDownloadsUI(); dlUI != nil {
		opts.source = &dlUI.modelSource
		opts.onSourceChange = dlUI.setDirectModelSource
	}
	if !s.remoteView() {
		return opts
	}
	node := s.activeNode()
	opts.nodeKey = node.Record.NodeID
	opts.targetLabel = s.nodeName(c, node)
	opts.rawDeviceJSON = node.DeviceSnapshot.Snapshot
	opts.source = &s.nodes.remoteModelSource
	opts.isRemote = true
	opts.remoteNode = node
	opts.remoteAssets = nodeAssetScan(node)
	return opts
}

func renderClosedModelFamilyDrawer(c *ui.Context, st *modelCatalogUIState) {
	st.drawerOpen = false
	title := tr(c, "models.catalog.drawer.title")
	drawer(c.Key("unified-model-family-drawer"), &st.drawerOpen, drawerOptions{Label: title, Title: title}, nil)
}

func selectDrawerVariant(fam inferyard.ModelCatalogFamily, variantID string) inferyard.ModelCatalogVariant {
	for _, v := range fam.Variants {
		if v.ID == variantID {
			return v
		}
	}
	return fam.BestVariant
}

func (s *viewState) renderModelFamilyDrawerVariantRow(c *ui.Context, st *modelCatalogUIState, fam inferyard.ModelCatalogFamily, v, sel inferyard.ModelCatalogVariant) {
	t := tokens(c)
	detailSize := c.Theme().Rem(.86)
	isSel := v.ID == sel.ID
	plan := s.catalogLaunchFor(fam, v)
	v.Fit = plan.fit
	isBest := v.ID == fam.BestVariant.ID && plan.canRecommend()
	row := ui.Column(c.Key("fam-dw-var-"+v.ID)).FillWidth().Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.Control).
		Role(ui.RoleButton).Focusable().Label(v.Quantization + " " + v.Engine)
	if isSel {
		row.Background(t.Color.AccentSelection).Border(1, t.Color.Accent)
	} else if row.Hovered() {
		row.Background(t.Color.SurfaceHover).Border(1, t.Color.BorderStrong)
	} else {
		row.Background(t.Color.Surface).Border(1, t.Color.BorderDefault)
	}
	if row.Clicked() {
		st.drawerVariantID = v.ID
	}
	var quantEl, detailEl ui.Element
	var detailText string
	row.Children(func() {
		ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			quantEl = truncTextMiddleNoFocus(c, v.Quantization, t.Type.Body, 600, t.Color.FgPrimary, false).MaxWidthPercent(100)
			smBadge(c, starterEngineLabel(core.CatalogVariantEngineFamily(v)), stateNeutral, badgeSoft)
			if isBest {
				inlineBadge(c, tr(c, "models.catalog.drawer.recommended"), stateInfo, badgeOptions{Size: sizeSM, Style: badgeSoft})
			}
			if isHuggingFaceOnlyVariant(v) {
				renderHuggingFaceOnlyBadge(c)
			}
			ui.Box(c).Grow(1)
			inlineBadge(c, catalogFitLabel(c, v.Fit.Level), catalogFitStateKind(v.Fit.Level), badgeOptions{Size: sizeSM, Style: badgeSoft})
		})
		ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				mutedNum(c, catalogHumanSize(v.DownloadBytes)).FontSize(detailSize).SingleLine()
				if v.RecommendedContext > 0 {
					mutedNum(c, starterContextShort(v.RecommendedContext)).FontSize(detailSize).SingleLine()
				}
			})
			ui.Box(c).Grow(1)
			if v.Evidence != nil && v.Evidence.Passed != nil && v.Evidence.Total != nil && v.Evidence.SpeedTPS != nil {
				detailText = fmt.Sprintf("%d/%d  %s", *v.Evidence.Passed, *v.Evidence.Total, compactCatalogSpeed(c, v))
				detailEl = truncTextNoFocus(c, detailText, detailSize, 400, t.Color.FgSecondary, true).MaxWidthPercent(100)
			} else {
				detailText = catalogFitReasonText(c, v.Fit)
				detailEl = truncTextNoFocus(c, detailText, detailSize, 400, t.Color.FgTertiary, false).MaxWidthPercent(100)
			}
		})
	})
	var rowTips []string
	appendTruncatedTip(c, &rowTips, quantEl, v.Quantization, t.Type.Body, 600)
	if detailText != "" {
		appendTruncatedTip(c, &rowTips, detailEl, detailText, detailSize, 400)
	}
	if len(rowTips) > 0 {
		studioTooltip(c, row, strings.Join(rowTips, "\n"))
	}
}

func (s *viewState) renderModelFamilyDrawerBody(c *ui.Context, st *modelCatalogUIState, fam inferyard.ModelCatalogFamily, sel inferyard.ModelCatalogVariant, preferredHW string) {
	t := tokens(c)
	locale := contextLocale(c)
	vStack(c, t.Space.Rel.Section, func() {
		vStack(c, t.Space.Rel.Atomic, func() {
			ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
				renderCatalogCurationBadge(c, sel.CurationTier)
				tertiaryCaption(c, strings.Join(nonEmptyStrings(fam.Publisher, fam.Params, fam.Architecture), " / ")).MinWidth(0).FontFeatures("tnum")
			})
			prettyText(c, fam.Summary.ForLocale(locale))
			renderCatalogMemoryBar(c, s.catalogLaunchFor(fam, sel).fit)
			collapseReveal(c, "catalog-drawer-hf-only", isHuggingFaceOnlyVariant(sel), 0, func() {
				compactNotice(c, stateWarning, tr(c, "downloads.model_drawer.hf_only_notice"))
			})
		})
		vStack(c.Key("catalog-drawer-variants"), t.Space.Rel.Tight, func() {
			heading(c, tr(c, "models.catalog.drawer.variants_heading"), 3)
			vStack(c, t.Space.Rel.Atomic, func() {
				for _, v := range fam.Variants {
					s.renderModelFamilyDrawerVariantRow(c, st, fam, v, sel)
				}
			})
		}).Transition(siblingPositionTransition(c))
		collapseReveal(c, "catalog-drawer-args", len(sel.RecommendedArgs) > 0, t.Space.Rel.Atomic, func() {
			heading(c, tr(c, "models.catalog.drawer.args_heading"), 3)
			sunkenColumn(c, t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
				ui.Text(c, sel.Engine+" "+strings.Join(sel.RecommendedArgs, " ")).Font("monospace").FontSize(t.Type.ShellDetail).
					TextColor(t.Color.FgSecondary).FontFeatures("tnum").MinWidth(0).Selectable()
			})
		})
		s.renderDrawerCommunityBenchmarks(c, sel.ID, preferredHW)
	})
}

func (s *viewState) renderModelFamilyDrawerFooter(c *ui.Context, st *modelCatalogUIState, fam inferyard.ModelCatalogFamily, sel inferyard.ModelCatalogVariant, opts unifiedCatalogOpts) {
	if button(c, tr(c, "common.close")).Clicked() {
		st.drawerOpen = false
	}
	ui.Box(c).Grow(1)
	s.renderCatalogVariantCTAWithKey(c, fam, sel, opts, false, "family-drawer-cta")
}

func (s *viewState) renderModelFamilyDrawer(c *ui.Context) {
	st := s.ensureModelCatalogUI()
	if !st.drawerOpen || st.drawerFamilyID == "" {
		renderClosedModelFamilyDrawer(c, st)
		return
	}
	opts := s.drawerCatalogOpts(c)
	snap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
	fam, found := findCatalogFamily(snap.Families, st.drawerFamilyID)
	if found {
		filter := defaultCatalogFilter()
		if s.selected == "models" && s.modelsTab == modelsTabDownloadable {
			filter = st
		}
		compat, excluded := s.filterCatalogFamilies([]inferyard.ModelCatalogFamily{fam}, filter, "", "")
		fam, found = findCatalogFamily(append(compat, excluded...), st.drawerFamilyID)
	}
	if !found || len(fam.Variants) == 0 {
		renderClosedModelFamilyDrawer(c, st)
		return
	}
	sel := selectDrawerVariant(fam, st.drawerVariantID)
	drawer(c.Key("unified-model-family-drawer"), &st.drawerOpen, drawerOptions{
		Label: fam.Title,
		Title: fam.Title,
		Width: 460,
	}, func(ui.Element) {
		drawerScrollScaffold(c, "unified-family-drawer-scroll", func() {
			s.renderModelFamilyDrawerBody(c, st, fam, sel, snap.Hardware.GPULabel)
		}, func() {
			s.renderModelFamilyDrawerFooter(c, st, fam, sel, opts)
		})
	})
}
