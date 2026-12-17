package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) renderCatalogPendingBatchPanel(snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	t := tokens()
	sunkenColumn(t.Space.Inset.NestedX, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Wrap(true), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				heading(trf("models.catalog.batch.heading", "target", opts.targetLabel), 3)
				secondaryCaption(tr("models.catalog.batch.sub"))
			})
			if len(snap.PendingForHardware) > 0 {
				cmdText := fmt.Sprintf("inferyard catalog plan-matrix --node %s --out pending-matrix.json", opts.nodeKey)
				primaryButton(tr("models.catalog.batch.copy_cmd")).OnClick(func() {
					s.copyDownloadText(tr("models.catalog.batch.copy_cmd"), cmdText)
					s.notify()
				})
			}
		})
		if len(snap.PendingForHardware) == 0 {
			tertiaryCaption(tr("models.catalog.batch.empty"))
			return
		}
		vStack(t.Space.Rel.Atomic, func() {
			for _, item := range snap.PendingForHardware {
				titleNatW := cachedMeasureTextWidth(item.FamilyTitle, t.Type.Caption, 600, false)
				ui.Row().Key("batch-item-"+item.ArtifactID).Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control), style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle)).Children(func() {
					truncTextMiddle(item.FamilyTitle, t.Type.Caption, 600, t.Color.FgPrimary, false).
						Style(style.MinWidth(min(float32(120), titleNatW+2)), style.MaxWidth(style.Percent(100)))
					smBadge(item.Quantization, stateNeutral, badgeSoft)
					smBadge(item.Engine, stateNeutral, badgeSoft)
					ui.Box().Style(style.Grow(1))
					inlineBadge(catalogFitLabel(item.Fit.Level), catalogFitStateKind(item.Fit.Level), badgeOptions{Size: sizeSM, Style: badgeSoft})
					mutedNum(catalogHumanSize(item.DownloadBytes)).Style(style.FontSize(t.Type.ShellDetail), style.NoShrink(true), style.SingleLine(true))
				})
			}
		})
	})
}

func (s *viewState) renderCatalogUnsupportedRow(fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := tokens()
	v := fam.BestVariant
	ui.Row().Key("cat-unsup-"+opts.nodeKey+"-"+fam.ID).Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(140), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			truncTextMiddle(fam.Title, t.Type.Caption, 600, t.Color.FgPrimary, false)
			sub := strings.Join(nonEmptyStrings(fam.Params, v.Quantization), " / ")
			subEl := tertiaryCaption(sub).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.SingleLine(true))
			studioTooltipIfTruncated(subEl, sub, sub, t.Type.Caption, false)
		})
		inlineBadge(catalogFitReasonText(v.Fit), stateNeutral, badgeOptions{Size: sizeSM, Style: badgeOutline})
		inlineButton(design.ButtonGhost, tr("models.catalog.drawer.inspect_req")).OnClick(func() {
			s.openModelFamilyDrawer(opts.nodeKey, fam.ID, v.ID)
			s.notify()
		})
	})
}

func catalogSourcePref(opts unifiedCatalogOpts) string {
	if opts.source != nil && strings.TrimSpace(*opts.source) != "" {
		return *opts.source
	}
	return "huggingface"
}

func catalogDownloadButton(key string, compact, downloading bool, bytes int64) ui.Element {
	lbl := tr(pick(downloading, "downloads.action.downloading", "downloads.action.download"))
	if !compact && !downloading && bytes > 0 {
		lbl = trf("models.catalog.spot.download_size", "size", catalogHumanSize(bytes))
	}
	size := pick(compact, sizeSM, sizeMD)
	variant := pick(downloading || compact, design.ButtonSecondary, design.ButtonPrimary)
	return morphingLabelButton(key, variant, size, lbl).Style(style.AlignSelf(style.Center))
}

func compactCatalogCTASlotWidth() float32 {
	c := ui.Current()
	t := tokens()
	m := tactileButtonMetricsFor(sizeSM)
	measureSM := func(label string) float32 {
		w := cachedMeasureTextWidth(label, m.LabelSize, 600, false)
		return float32(math.Ceil(float64(w))) + tactileButtonHorizontalChrome(design.ButtonSecondary, m) + 2
	}
	dlW := measureSM(tr("downloads.action.download"))
	ingW := measureSM(tr("downloads.action.downloading"))
	instW := dotBadgeMinWidth(c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2, tr("downloads.badge.installed"))
	return max(dlW, max(ingW, instW))
}

func (s *viewState) renderRemoteCatalogVariantCTAWithKey(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, compact bool, ctaKey string) {
	t := tokens()
	entry := core.CatalogEntryFromVariant(fam, v, contextLocale())
	req := remoteCatalogModelRequest(entry, catalogSourcePref(opts))
	downloading := remoteDownloadInFlight(opts.remoteNode, req.Title, req.SourceURL)
	rowAttrs := []style.Attr{style.NoShrink(true), style.MinHeight(pick(compact, t.Control.SM, t.Control.MD)), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)}
	if compact {
		rowAttrs = append(rowAttrs, style.MinWidth(compactCatalogCTASlotWidth()))
	}
	row := ui.Row().Style(rowAttrs...)
	row.Children(func() {
		if !downloading && s.renderInstalledCatalogVariant(fam, v, entry, compact) {
			return
		}
		key := cmp.Or(ctaKey, "cat-dl-remote-"+opts.nodeKey+"-"+entry.ID)
		btn := catalogDownloadButton(key, compact, downloading, entry.Bytes)
		btn.Label(trf("downloads.model_drawer.download_this_label", "id", entry.ID))
		btn.Disabled(downloading || !opts.remoteNode.Online || s.busy || req.SourceURL == "")
		if !downloading {
			btn.OnClick(func() {
				s.modelCatalog.drawerOpen = false
				s.requestModelDownload(remoteCatalogVariantDownloadIntent(opts.remoteNode, fam, v, entry, req))
				s.notify()
			})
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
	if entry.ModelScopeOnly() {
		return entry.MirrorURL
	}
	if sourcePref == "modelscope" && entry.MirrorURL != "" {
		return entry.MirrorURL
	}
	return entry.URL
}

func (s *viewState) renderCatalogVariantCTA(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, compact bool) {
	s.renderCatalogVariantCTAWithKey(fam, v, opts, compact, "")
}

func (s *viewState) renderCatalogVariantCTAWithKey(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, compact bool, ctaKey string) {
	if opts.isRemote {
		s.renderRemoteCatalogVariantCTAWithKey(fam, v, opts, compact, ctaKey)
		return
	}
	t := tokens()
	entry := core.CatalogEntryFromVariant(fam, v, contextLocale())
	sourcePref := catalogSourcePref(opts)
	downloading := s.isModelEntryDownloading(entry)
	rowAttrs := []style.Attr{style.NoShrink(true), style.MinHeight(pick(compact, t.Control.SM, t.Control.MD)), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)}
	if compact {
		rowAttrs = append(rowAttrs, style.MinWidth(compactCatalogCTASlotWidth()))
	}
	row := ui.Row().Style(rowAttrs...)
	row.Children(func() {
		if !downloading && s.renderInstalledCatalogVariant(fam, v, entry, compact) {
			return
		}
		activeURL := catalogPreferredURL(entry, sourcePref)
		key := cmp.Or(ctaKey, "cat-dl-local-"+entry.ID)
		btn := catalogDownloadButton(key, compact, downloading, entry.Bytes)
		btn.Label(trf("downloads.model_drawer.download_this_label", "id", entry.ID))
		btn.Disabled(downloading || s.busy || (activeURL == "" && !isPolystrataCatalogEntry(entry)))
		if !downloading {
			btn.OnClick(func() {
				s.triggerLocalCatalogDownload(fam, v, entry, sourcePref, activeURL)
				s.notify()
			})
		}
	})
}

func (s *viewState) renderInstalledCatalogVariant(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, entry core.CatalogEntry, compact bool) bool {
	if s.remoteView() || s.catalogEngineFilterActive() {
		plan := s.catalogLaunchFor(fam, v)
		if !plan.installed && (s.remoteView() || !s.isModelEntryDownloaded(entry)) {
			return false
		}
		if !compact && plan.canLaunch() {
			svc, running := s.findRunningServiceByModelEngine(plan.model.Name, plan.engine.Name)
			s.renderInstalledServiceActions(svc, running, func(configure bool) {
				s.modelCatalog.drawerOpen = false
				s.launchStarterPair(plan.opt, plan.model, plan.engine, configure)
				s.notify()
			})
			return true
		}
	} else if opt := starterOptionFromVariant(v, contextLocale()); s.isStarterOptionInstalled(opt) {
		if !compact {
			s.renderStarterInstalledCTAs(opt)
			return true
		}
	} else if !s.isCatalogModelInstalled(entry) {
		return false
	}
	smBadge(tr("downloads.badge.installed"), stateSuccess, badgeSoft)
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

func (s *viewState) drawerCatalogOpts() unifiedCatalogOpts {
	opts := unifiedCatalogOpts{
		nodeKey:       "local",
		targetLabel:   tr("models.catalog.local_target"),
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
	opts.targetLabel = s.nodeName(node)
	opts.rawDeviceJSON = node.DeviceSnapshot.Snapshot
	opts.source = &s.nodes.remoteModelSource
	opts.isRemote = true
	opts.remoteNode = node
	opts.remoteAssets = nodeAssetScan(node)
	return opts
}

func renderClosedModelFamilyDrawer(st *modelCatalogUIState) {
	st.drawerOpen = false
	title := tr("models.catalog.drawer.title")
	drawer(&st.drawerOpen, drawerOptions{Label: title, Title: title}, nil)
}

func selectDrawerVariant(fam inferyard.ModelCatalogFamily, variantID string) inferyard.ModelCatalogVariant {
	for _, v := range fam.Variants {
		if v.ID == variantID {
			return v
		}
	}
	return fam.BestVariant
}

func (s *viewState) renderModelFamilyDrawerVariantRow(st *modelCatalogUIState, fam inferyard.ModelCatalogFamily, v, sel inferyard.ModelCatalogVariant) {
	t := tokens()
	detailSize := currentTheme().Rem(.86)
	isSel := v.ID == sel.ID
	plan := s.catalogLaunchFor(fam, v)
	v.Fit = plan.fit
	isBest := v.ID == fam.BestVariant.ID && plan.canRecommend()
	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic),
		style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
		style.Radius(t.Radius.Control), style.BorderWidth(1),
	}
	if isSel {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection), style.BorderColor(t.Color.Accent))
	} else {
		rowAttrs = append(rowAttrs,
			style.Background(t.Color.Surface), style.BorderColor(t.Color.BorderDefault),
			style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong)),
		)
	}
	row := ui.Column().Key("fam-dw-var-" + v.ID).Style(rowAttrs...).
		Role(ui.RoleButton).Focusable().Label(v.Quantization + " " + v.Engine)
	row.OnClick(func() {
		st.drawerVariantID = v.ID
		s.notify()
	})
	var quantEl, detailEl ui.Element
	var detailText string
	row.Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			quantEl = truncTextMiddleNoFocus(v.Quantization, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			smBadge(starterEngineLabel(core.CatalogVariantEngineFamily(v)), stateNeutral, badgeSoft)
			if isBest {
				inlineBadge(tr("models.catalog.drawer.recommended"), stateInfo, badgeOptions{Size: sizeSM, Style: badgeSoft})
			}
			if isHuggingFaceOnlyVariant(v) {
				renderHuggingFaceOnlyBadge()
			}
			ui.Box().Style(style.Grow(1))
			inlineBadge(catalogFitLabel(v.Fit.Level), catalogFitStateKind(v.Fit.Level), badgeOptions{Size: sizeSM, Style: badgeSoft})
		})
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				mutedNum(catalogHumanSize(v.DownloadBytes)).Style(style.FontSize(detailSize), style.SingleLine(true))
				if v.RecommendedContext > 0 {
					mutedNum(starterContextShort(v.RecommendedContext)).Style(style.FontSize(detailSize), style.SingleLine(true))
				}
			})
			ui.Box().Style(style.Grow(1))
			if v.Evidence != nil && v.Evidence.Passed != nil && v.Evidence.Total != nil && v.Evidence.SpeedTPS != nil {
				detailText = fmt.Sprintf("%d/%d  %s", *v.Evidence.Passed, *v.Evidence.Total, compactCatalogSpeed(v))
				detailEl = truncTextNoFocus(detailText, detailSize, 400, t.Color.FgSecondary, true).Style(style.MaxWidth(style.Percent(100)))
			} else {
				detailText = catalogFitReasonText(v.Fit)
				detailEl = truncTextNoFocus(detailText, detailSize, 400, t.Color.FgTertiary, false).Style(style.MaxWidth(style.Percent(100)))
			}
		})
	})
	var rowTips []string
	appendTruncatedTip(&rowTips, quantEl, v.Quantization, t.Type.Body, 600)
	if detailText != "" {
		appendTruncatedTip(&rowTips, detailEl, detailText, detailSize, 400)
	}
	if len(rowTips) > 0 {
		studioTooltip(row, strings.Join(rowTips, "\n"))
	}
}

func (s *viewState) renderModelFamilyDrawerBody(st *modelCatalogUIState, fam inferyard.ModelCatalogFamily, sel inferyard.ModelCatalogVariant, preferredHW string) {
	t := tokens()
	locale := contextLocale()
	vStack(t.Space.Rel.Section, func() {
		vStack(t.Space.Rel.Atomic, func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				renderCatalogCurationBadge(sel.CurationTier)
				tertiaryCaption(strings.Join(nonEmptyStrings(fam.Publisher, fam.Params, fam.Architecture), " / ")).Style(style.MinWidth(0), style.FontFeatures("tnum"))
			})
			prettyText(fam.Summary.ForLocale(locale))
			renderCatalogMemoryBar(s.catalogLaunchFor(fam, sel).fit)
			collapseReveal("catalog-drawer-hf-only", isHuggingFaceOnlyVariant(sel), 0, func() {
				compactNotice(stateWarning, tr("downloads.model_drawer.hf_only_notice"))
			})
		})
		vStack(t.Space.Rel.Tight, func() {
			heading(tr("models.catalog.drawer.variants_heading"), 3)
			vStack(t.Space.Rel.Atomic, func() {
				for _, v := range fam.Variants {
					s.renderModelFamilyDrawerVariantRow(st, fam, v, sel)
				}
			})
		}).Key("fam-drawer-variants").Style(siblingPositionTransition())
		collapseReveal("catalog-drawer-args", len(sel.RecommendedArgs) > 0, t.Space.Rel.Atomic, func() {
			heading(tr("models.catalog.drawer.args_heading"), 3)
			sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
				ui.Text(sel.Engine+" "+strings.Join(sel.RecommendedArgs, " ")).Style(style.Font("monospace"), style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgSecondary), style.FontFeatures("tnum"), style.MinWidth(0)).Selectable()
			})
		})
		s.renderDrawerCommunityBenchmarks(sel.ID, preferredHW)
	})
}

func (s *viewState) renderModelFamilyDrawerFooter(st *modelCatalogUIState, fam inferyard.ModelCatalogFamily, sel inferyard.ModelCatalogVariant, opts unifiedCatalogOpts) {
	button(tr("common.close")).OnClick(func() {
		st.drawerOpen = false
		s.notify()
	})
	ui.Box().Style(style.Grow(1))
	s.renderCatalogVariantCTAWithKey(fam, sel, opts, false, "family-drawer-cta")
}

func (s *viewState) renderModelFamilyDrawer() {
	st := s.ensureModelCatalogUI()
	if !st.drawerOpen || st.drawerFamilyID == "" {
		renderClosedModelFamilyDrawer(st)
		return
	}
	opts := s.drawerCatalogOpts()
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
		renderClosedModelFamilyDrawer(st)
		return
	}
	sel := selectDrawerVariant(fam, st.drawerVariantID)
	drawer(&st.drawerOpen, drawerOptions{
		Label: fam.Title,
		Title: fam.Title,
		Width: 460,
	}, func(ui.Element) {
		drawerScrollScaffold("unified-family-drawer-scroll", func() {
			s.renderModelFamilyDrawerBody(st, fam, sel, snap.Hardware.GPULabel)
		}, func() {
			s.renderModelFamilyDrawerFooter(st, fam, sel, opts)
		})
	})
}
