package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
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
	t := design.TokensOf()
	sunkenColumn(t.Space.Inset.NestedX, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Wrap(true), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				heading(trf("models.catalog.batch.heading", "target", opts.targetLabel), 3)
				secondaryCaption(tr("models.catalog.batch.sub"))
			})
			if len(snap.PendingForHardware) > 0 {
				cmdText := fmt.Sprintf("inferyard catalog plan-matrix --node %s --out pending-matrix.json", opts.nodeKey)
				primaryButton(tr("models.catalog.batch.copy_cmd")).Style(style.AlignSelf(style.Center)).OnClick(func() {
					s.copyDownloadText(tr("models.catalog.batch.copy_cmd"), cmdText)
					s.notify()
				})
			}
		})
		if len(snap.PendingForHardware) == 0 {
			tertiaryCaption(tr("models.catalog.batch.empty"))
			return
		}
		sizeColW := tabularSampleWidth("999.99 MiB", t.Type.ShellDetail, 400)
		vStack(0, func() {
			for i, item := range snap.PendingForHardware {
				if i > 0 {
					cardDivider()
				}
				titleNatW := cachedMeasureTextWidth(item.FamilyTitle, t.Type.Caption, 600, false)
				ui.Row().Key("batch-item-"+item.ArtifactID).Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlY)).Children(func() {
					truncTextMiddle(item.FamilyTitle, t.Type.Caption, 600, t.Color.FgPrimary, false).
						Style(style.MinWidth(min(float32(120), titleNatW+2)), style.MaxWidth(style.Percent(100)))
					smBadge(item.Quantization, design.StateNeutral, badgeSoft)
					smBadge(item.Engine, design.StateNeutral, badgeSoft)
					ui.Box().Style(style.Grow(1))
					inlineBadge(catalogFitLabel(item.Fit.Level), catalogFitStateKind(item.Fit.Level), badgeOptions{Size: design.SizeSM, Style: badgeSoft})
					ui.Row().Style(style.Width(sizeColW), style.NoShrink(true), style.Justify(style.End), style.Align(style.Center)).Children(func() {
						mutedNum(catalogHumanSize(item.DownloadBytes)).Style(style.FontSize(t.Type.ShellDetail), style.NoShrink(true), style.SingleLine(true))
					})
				})
			}
		})
	})
}

func (s *viewState) renderCatalogUnsupportedRow(fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	v := fam.BestVariant
	ui.Row().Key("cat-unsup-"+opts.nodeKey+"-"+fam.ID).Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(140), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			truncTextMiddle(fam.Title, t.Type.Caption, 600, t.Color.FgPrimary, false)
			sub := strings.Join(nonEmptyStrings(fam.Params, v.Quantization), " / ")
			subEl := tertiaryCaption(sub).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.SingleLine(true))
			design.TooltipIfTruncated(subEl, sub, sub, t.Type.Caption, false)
		})
		inlineBadge(catalogFitReasonText(v.Fit), design.StateNeutral, badgeOptions{Size: design.SizeSM, Style: badgeOutline})
		inlineButton(design.ButtonGhost, tr("models.catalog.drawer.inspect_req")).OnClick(func() {
			s.openModelFamilyDrawer(opts.nodeKey, fam.ID, v.ID)
			s.notify()
		})
	})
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
	t := design.TokensOf()
	detailSize := currentTheme().Rem(.86)
	isSel := v.ID == sel.ID
	plan := s.catalogLaunchFor(fam, v)
	v.Fit = plan.fit
	isBest := v.ID == fam.BestVariant.ID && plan.canRecommend()
	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic),
		style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
		style.Cursor(style.CursorPointer),
	}
	if isSel {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection))
		if currentPreferences().HighContrast {
			rowAttrs = append(rowAttrs, style.BorderWidth(1), style.BorderColor(t.Color.Accent))
		}
	} else {
		rowAttrs = append(rowAttrs,
			style.Background(style.Transparent),
			style.Hover(style.Background(t.Color.SurfaceHover)),
			style.Pressed(style.Background(t.Color.SurfacePressed)),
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
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				quantEl = truncTextMiddleNoFocus(v.Quantization, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
				smBadge(starterEngineLabel(core.CatalogVariantEngineFamily(v)), design.StateNeutral, badgeSoft)
				if isBest {
					inlineBadge(tr("models.catalog.drawer.recommended"), design.StateInfo, badgeOptions{Size: design.SizeSM, Style: badgeSoft})
				}
				if isHuggingFaceOnlyVariant(v) {
					renderHuggingFaceOnlyBadge()
				}
			})
			ui.Box().Style(style.NoShrink(true)).Children(func() {
				inlineBadge(catalogFitLabel(v.Fit.Level), catalogFitStateKind(v.Fit.Level), badgeOptions{Size: design.SizeSM, Style: badgeSoft})
			})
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
		design.Tooltip(row, strings.Join(rowTips, "\n"))
	}
}

func (s *viewState) renderModelFamilyDrawerBody(st *modelCatalogUIState, fam inferyard.ModelCatalogFamily, sel inferyard.ModelCatalogVariant, preferredHW string) {
	t := design.TokensOf()
	locale := design.ContextLocale()
	vStack(t.Space.Rel.Section, func() {
		vStack(t.Space.Rel.Atomic, func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Start)).Children(func() {
				renderCatalogCurationBadge(sel.CurationTier)
			})
			prettyText(fam.Summary.ForLocale(locale))
			renderCatalogMemoryBar(s.catalogLaunchFor(fam, sel).fit)
			collapseReveal("catalog-drawer-hf-only", isHuggingFaceOnlyVariant(sel), 0, func() {
				compactNotice(design.StateWarning, tr("downloads.model_drawer.hf_only_notice"))
			})
		})
		vStack(t.Space.Rel.Tight, func() {
			heading(tr("models.catalog.drawer.variants_heading"), 3)
			cardInsetWell(ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0))).Children(func() {
				for i, v := range fam.Variants {
					if i > 0 {
						cardDivider()
					}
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
	button(tr("common.close")).Style(style.AlignSelf(style.Center)).OnClick(func() {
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
	selEntry := core.CatalogEntryFromVariant(fam, sel, design.ContextLocale())
	links := modelCatalogHomepages(selEntry, catalogSourcePref(opts))
	drawer(&st.drawerOpen, drawerOptions{
		Label:      fam.Title,
		Title:      fam.Title,
		Subtitle:   joinParts(nonEmptyStrings(fam.Publisher, fam.Params, fam.Architecture)),
		ID:         sel.ID,
		CopyableID: true,
		ScrollKey:  "unified-family-drawer-scroll",
		Width:      460,
		HeaderTools: func() {
			s.modelCardHomepageButtons(fam.Title, links)
		},
		Footer: func() {
			s.renderModelFamilyDrawerFooter(st, fam, sel, opts)
		},
	}, func(ui.Element) {
		s.renderModelFamilyDrawerBody(st, fam, sel, snap.Hardware.GPULabel)
	})
}
