package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

const (
	modelsTabRecommended = iota
	modelsTabInstalled
	modelsTabDownloadable
)

// --- Overview Page & Hardware Strip ---

func (s *viewState) overviewView() {
	t := design.TokensOf()
	isRemote, node, nodeID := s.remoteView(), s.activeNode(), s.activeNodeID()
	ui.Column().Key("overview-page-host-"+nodeID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section)).Children(func() {
		collapseReveal("overview-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
		active, preparing := s.effectiveManagedServices(), s.pendingStandalonePreparations()
		ui.Column().Key("overview-top-strip-"+nodeID).Style(style.Width(style.Fill), style.MinHeight(64), sizeHeightTransition()).Children(func() {
			if len(active) > 0 || len(preparing) > 0 {
				s.overviewLiveServicesSection(active, preparing)
			} else {
				s.overviewHardwareStrip(isRemote, node)
			}
		})
		s.renderExitedServiceCard()
		s.renderActiveDownloadsCard(downloadsScopeAll)
		s.renderOverviewModelSpotlight(isRemote, node)
		collapseReveal("overview-recent-section", s.hasVisibleRecentServices(), t.Space.Rel.Group, func() { s.renderRecentServicesBlock() })
	})
	s.renderActiveLibraryDrawers()
}

func (s *viewState) overviewLiveServicesSection(active []core.EngineState, preparing []pendingServicePrep) {
	t, total := design.TokensOf(), len(active)+len(preparing)
	vStack(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			hRow(t.Space.Rel.Tight, func() {
				heading(tr("services.section.managed"), 3)
				if total > 1 {
					smBadge(fmt.Sprintf("%d", total), design.StateNeutral, badgeSoft)
				}
			}).Style(style.Grow(1), style.MinWidth(0))
			trailingIconButton(design.ButtonGhost, tr("overview.live.manage_services"), remixicon.ArrowRight).OnClick(func() { s.navigateTo("services", ""); s.notify() })
		}).Style(style.MinHeight(badgeRowMinHeight()))
		staggerColumn("overview-live-service-list", t.Space.Rel.Group, func(items *design.StaggerList) {
			for idx, svc := range active {
				items.Item(pick(svc.ServiceID != "", "overview-svc-"+svc.ServiceID, fmt.Sprintf("overview-svc-at-%d", idx)), func() {
					if svc.State == "orphaned" {
						s.renderOrphanedServiceCard(svc)
					} else {
						s.renderRunningServiceCard(svc, idx, total > 1)
					}
				})
			}
			for _, prep := range preparing {
				items.Item("overview-prep-"+prep.engine+"|"+prep.model, func() { s.renderPreparingServiceCard(prep) })
			}
		})
	}).Key("overview-live-services")
}

func (s *viewState) openInstalledModels() {
	s.modelsTab = modelsTabInstalled
	s.navigateTo("models", "")
}

func (s *viewState) openOverviewHardwareDetails() {
	if len(s.effectiveManagedServices()) == 0 && len(s.pendingStandalonePreparations()) == 0 {
		s.overviewHwExpanded = true
		return
	}
	s.closeSidebarPopoversExcept(&s.libraryHwExpanded)
	s.libraryHwExpanded = true
}

func overviewHardwareStatus(isRemote, online, refreshing bool, assets taskAssets) (string, design.StateKind) {
	switch {
	case isRemote && !online:
		return tr("nodes.lib.hw_cached"), design.StateNeutral
	case assets.engine && assets.model:
		return tr("library.hw.ready"), design.StateSuccess
	case refreshing:
		return tr("downloads.starter.badge.detecting"), design.StateActive
	default:
		return tr("overview.hw.ready_to_pick"), design.StateInfo
	}
}

func overviewHardwareStatusMinWidth() float32 {
	t := design.TokensOf()
	return dotBadgeMinWidth(currentTheme().Rem(.86), max(12+t.Space.Rel.Atomic, t.Space.Rel.Tight*2+2),
		tr("nodes.lib.hw_cached"), tr("library.hw.ready"), tr("downloads.starter.badge.detecting"), tr("overview.hw.ready_to_pick"))
}

func (s *viewState) overviewHardwareStrip(isRemote bool, node core.NodeSnapshot) {
	t, nodeID := design.TokensOf(), s.activeNodeID()
	rec, reg, dev := s.activeStarterRecommendation(), s.activeRegistry(), s.activeDevice()
	snapshot, parseErr := parseDeviceSnapshot(dev.Snapshot)
	title := s.starterHardwareSummary(rec)
	if isRemote {
		title = cmp.Or(s.nodeHardwareLabel(node), title)
		if reg.DiskFreeBytes != nil {
			title = joinParts(appendNonEmpty(nil, title, trf("nodes.lib.hw_disk_free", "disk", formatDownloadBytes(*reg.DiskFreeBytes))))
		}
	}
	title = cmp.Or(title, s.hardwareCompactSummary(snapshot, parseErr))
	refreshing := !isRemote && s.device.Refreshing
	statusText, statusKind := overviewHardwareStatus(isRemote, node.Online, refreshing, registryTaskAssets(reg))
	remoteHW := nodeHardware(snapshot)
	canExpand := !isRemote || (len(remoteHW) > 0 && parseErr == nil)
	expanded := canExpand && s.overviewHwExpanded
	hwHint := cmp.Or(hardwarePrimaryBrandHint(snapshot.object("hardware")), title)
	var subParts []string
	if len(reg.Models) > 0 {
		subParts = append(subParts, trf("overview.hw.models_count", "count", len(reg.Models)))
	}
	if len(reg.Engines) > 0 {
		subParts = append(subParts, trf("overview.hw.engines_count", "count", len(reg.Engines)))
	}
	subText := pick(len(subParts) > 0, strings.Join(subParts, " · "), tr("overview.hw.empty_hint"))

	strip := design.ApplyMaterial(ui.Column().Key("overview-hw-strip").Style(style.Width(style.Fill), style.Gap(0), style.Padding(t.Space.Inset.NestedX, t.Card.PaddingX)), design.MaterialCard)
	stripInnerW := max(float32(200), containerWidth(strip, 0)-t.Card.PaddingX*2-2)
	strip.Children(func() {
		withContainerWidthHint(stripInnerW, func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Children(func() {
				ui.Box().Style(style.Width(36), style.Height(36), style.NoShrink(true), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					renderBrandHardwareIcon(hwHint, 18, remixicon.Cpu, t.Color.Accent)
				})
				hwCol := ui.Column().Style(style.Grow(1), style.MinWidth(180), style.MaxWidth(style.Percent(100)), style.Gap(t.Space.Rel.Atomic))
				tightHw := compactForWidth(containerWidth(hwCol, max(float32(180), estimatedContentWidth()-36-t.Space.Rel.Group*2-pick(isRemote, float32(220), float32(130)))), 340)
				hwCol.Children(func() {
					hWrap(t.Space.Rel.Tight, func() {
						truncTextMiddle(title, t.Type.Body, 700, t.Color.FgPrimary, true).Style(style.Shrink(1))
						slotAttrs := []style.Attr{style.NoShrink(true), style.Align(style.Center), style.MinHeight(badgeRowMinHeight())}
						if !tightHw {
							slotAttrs = append(slotAttrs, style.MinWidth(overviewHardwareStatusMinWidth()))
						}
						ui.Row().Style(slotAttrs...).Children(func() {
							adaptiveStatusBadge(statusText, statusKind, badgeOptions{Size: design.SizeSM, Style: pick(refreshing, badgeDot, badgeSoft), Live: refreshing}, tightHw).Style(style.AlignSelf(style.Center))
						})
					}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
					subEl := ui.Text(subText).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.MaxLines(2))
					design.TooltipIfTruncated(subEl, subText, subText, t.Type.Caption, false)
				})
				design.TooltipGroup(ui.Row().Style(style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
					if len(reg.Models) > 0 {
						leadingIconButton(design.ButtonOutline, remixicon.Box, trf("overview.hw.open_installed_models", "count", len(reg.Models))).OnClick(func() { s.openInstalledModels(); s.notify() })
					}
					if isRemote {
						outlineButton(tr("nodes.action.config")).OnClick(func() { s.openNodeConfig(node.Record.NodeID); s.notify() })
					}
					if canExpand {
						trailingIconButton(design.ButtonOutline, tr("downloads.starter.device_details"), pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown)).Expanded(expanded).OnClick(func() { s.overviewHwExpanded = !s.overviewHwExpanded; s.notify() })
					}
				})
			})
			collapseReveal("overview-hw-details-"+nodeID, expanded, 0, func() {
				ui.Column().Key("overview-hw-details-inner-"+nodeID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX, 0, 0, 0), sizeHeightTransition()).Children(func() {
					s.renderOverviewHardwareDetails(isRemote, snapshot, remoteHW, parseErr)
				})
			})
		})
	})
}

func (s *viewState) renderOverviewHardwareDetails(isRemote bool, snapshot, remoteHW deviceObject, parseErr error) {
	t, wellInnerW := design.TokensOf(), max(float32(200), estimatedContentWidth()-design.TokensOf().Space.Rel.Section*2-2)
	if isRemote {
		if len(remoteHW) > 0 && parseErr == nil {
			cardInsetWell(ui.Column().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))).Children(func() { withContainerWidthHint(wellInnerW, func() { deviceHardwareSpecGrid(remoteHW) }) })
			s.renderProcessInterferenceNotice("overview-hw-interference-remote", true, snapshot, deviceDetailInterferenceMaxShown, false)
		}
		return
	}
	if snapshot != nil && parseErr == nil {
		cardInsetWell(ui.Column().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))).Children(func() {
			withContainerWidthHint(wellInnerW, func() { deviceHardwareSpecGrid(snapshot.object("hardware")) })
		})
		s.renderProcessInterferenceNotice("overview-hw-interference-local", true, snapshot, deviceDetailInterferenceMaxShown, false)
	}
	deviceErr := s.device.LastError
	if s.suppressOutdatedCLIError(deviceErr) {
		deviceErr = nil
	}
	errorRecoveryBanner(deviceErr, func() {
		s.libraryDeviceRefreshButton(tr("common.retry"))
		button(tr("common.action.go_settings")).OnClick(func() { s.openGeneralSettings(); s.notify() })
	})
	if parseErr != nil {
		noticeBanner(noticeBannerOptions{
			Kind: design.StateDanger, Message: tr("device.error.unreadable_snapshot"),
			Actions: func() {
				s.libraryDeviceRefreshButton(tr("device.action.recollect"))
				button(tr("device.action.check_settings")).OnClick(func() { s.openGeneralSettings(); s.notify() })
			},
		})
		return
	}
	collapseReveal("overview-hw-uncollected", snapshot == nil && s.device.LastError == nil && !s.device.Refreshing, 0, func() {
		ui.Box().Style(style.Width(style.Fill), style.MinHeight(captionLineHeight())).Children(func() { secondaryCaption(tr("library.hw.summary_uncollected")) })
	})
}

func (s *viewState) overviewPageHeader() pageHeaderSpec {
	isRemote, node := s.remoteView(), s.activeNode()
	spec := pageHeaderSpec{title: tr("nav.overview")}
	if isRemote {
		spec.badges = s.remoteNodeHeaderBadges(node)
	}
	spec.actions = func() {
		if isRemote {
			checking := s.nodeChecking(node.Record.NodeID)
			headerRefreshIconButton(tr("nodes.lib.rescan"), checking).Disabled(checking || s.busy).OnClick(func() { s.probeNodes(node.Record.NodeID, true); s.notify() })
		} else {
			headerRefreshIconButton(tr("downloads.starter.redetect"), s.device.Refreshing || s.actionBusy("refresh-device")).Disabled(s.deviceCollectionBlocked()).OnClick(func() { s.refreshDevice(); s.notify() })
		}
		headerActionDivider()
		s.headerStartModelButton(isRemote)
	}
	return spec
}

func (s *viewState) libraryRemoteOfflineStrip(node core.NodeSnapshot) {
	t, nodeID := design.TokensOf(), node.Record.NodeID
	checking, scale := s.nodeChecking(nodeID), design.StateScale(design.StateWarning)
	applyNeutralNoticeStrip(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), scale, false).Children(func() {
		design.Icon(remixicon.Clock).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(semanticAccentColor(scale))).Role(ui.RoleNone)
		ui.Text(tr("nodes.lib.offline_strip")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(200))
		refreshIconButton(tr("nodes.action.check"), checking).Disabled(checking || s.busy).OnClick(func() { s.checkNode(nodeID); s.notify() })
	})
}

// --- Models Page & Tabs ---

func (s *viewState) modelsPageView() {
	t := design.TokensOf()
	isRemote, node, nodeID, reg := s.remoteView(), s.activeNode(), s.activeNodeID(), s.activeRegistry()
	if isRemote && s.nodes.remoteModelSource == "" {
		s.nodes.remoteModelSource = s.effectiveDownloadSource()
	}
	pending := pageWindowState("models-page-pending-delete-"+nodeID, func() pendingAssetDelete { return pendingAssetDelete{} })
	if pending == nil {
		pending = &pendingAssetDelete{}
	}
	ui.Column().Key("models-page-host-"+nodeID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section)).Children(func() {
		collapseReveal("models-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
		s.renderActiveDownloadsCard(downloadsScopeModels)
		s.renderActiveEngineInstallsBanner()
		s.libraryModelsTab(isRemote, node, reg, pending)
	})
	s.assetDeleteDialog(pending)
	s.renderActiveLibraryDrawers()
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

func (s *viewState) libraryModelsTab(isRemote bool, node core.NodeSnapshot, reg core.Registry, pending *pendingAssetDelete) {
	t := design.TokensOf()
	if s.modelsTab < modelsTabRecommended || s.modelsTab > modelsTabDownloadable {
		s.modelsTab = modelsTabRecommended
	}
	ui.Column().Key("models-tabs").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section), siblingPositionTransition()).Children(func() {
		ui.Row().Key("models-tabs-header").Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center)).Children(func() {
			s.pageUnderlineTabs(&s.modelsTab, tr("models.tab.recommended"), tr("models.tab.installed"), tr("models.tab.downloadable"))
		})
		design.TabPanel("models", s.modelsTab, t.Space.Rel.Section, func() {
			switch s.modelsTab {
			case modelsTabInstalled:
				s.renderModelsInstalledTab(isRemote, node, reg, pending)
			case modelsTabDownloadable:
				if isRemote {
					s.renderRemoteModelsCatalog(node, nodeAssetScan(node))
				} else {
					s.downloadsModelsTab()
				}
			default:
				s.renderModelsRecommendedTab(isRemote, node)
			}
		})
	})
}

func (s *viewState) renderModelsRecommendedTab(isRemote bool, node core.NodeSnapshot) {
	t := design.TokensOf()
	opts := s.modelsCatalogOpts(isRemote, node)
	opts.keyPrefix, opts.hideHeading = "models-rec", true
	snap := s.launchableSpotlight(s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON))
	hasPrimary := snap.Spotlight.Primary != nil
	if hasPrimary {
		_, hasPrimary = findCatalogFamily(snap.Families, snap.Spotlight.Primary.FamilyID)
	}
	more := recommendedExtraFamilies(snap)
	if !hasPrimary && len(more) == 0 {
		if s.isCatalogSpotlightPending(opts) {
			renderCatalogSpotlightSkeleton(opts)
			return
		}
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
		vStack(t.Space.Rel.Tight, func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(t.Space.Rel.Tight)).Children(func() {
				hCenter(t.Space.Rel.Tight, func() {
					heading(tr("models.recommended.more_heading"), 2)
					smBadge(fmt.Sprintf("%d", len(more)), design.StateNeutral, badgeSoft)
				}).Style(style.MinWidth(0))
				inlineButton(design.ButtonGhost, tr("models.catalog.browse_all")+" →").Style(style.NoShrink(true)).OnClick(func() { s.browseModels("all", ""); s.notify() })
			})
			cols := modelCardGridColumns(len(more))
			pageSize := modelCardPageSize(cols)
			pageItems, _, totalPages := paginateModelSlice(more, &s.modelLibrary.recommendedPage, pageSize)
			renderPaginatedModelGrid(paginatedModelGridOpts{key: "models-recommended-grid-" + opts.nodeKey, cols: cols, pageItemsCount: len(pageItems), pageSize: pageSize, totalPages: totalPages}, func() {
				for _, fam := range pageItems {
					s.renderCatalogFamilyCard(fam, opts)
				}
			})
			modelCardPaginationBar("models-recommended-pager-"+opts.nodeKey, &s.modelLibrary.recommendedPage, totalPages, len(more))
		}).Key("models-recommended-more-" + opts.nodeKey)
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
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			ui.Box().Key("installed-models-heading").Style(style.NoShrink(true), style.MinWidth(0), siblingPositionTransition()).Children(func() { heading(tr("models.section.installed_models"), 2) })
			ui.Box().Style(style.Grow(1))
			if len(reg.Models) > 0 {
				ui.Row().Key("installed-models-search-wrap").Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), collapseTransition()).Children(func() {
					modelCardSearchControl("installed-models-search", &s.modelLibrary.installedQuery, tr("models.search.installed_placeholder"))
					s.renderInstalledEngineSelect(reg.Models)
					s.renderEngineVersionFilterPill(s.modelLibrary.installedEngineName, func() { s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = "", 0; s.notify() })
				})
			}
			ui.Box().Key("installed-models-add-dir").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
				if isRemote {
					outlineIconButton(remixicon.FolderPlus, tr("nodes.lib.add_model_dir")).Disabled(!node.Online || s.busy).OnClick(func() { s.openAddRemoteModelDir(node.Record.NodeID); s.notify() })
				} else {
					outlineIconButton(remixicon.FolderPlus, tr("models.action.add_model_dir")).Disabled(s.busy || !s.canBrowse()).OnClick(func() { s.pickExtraModelsRoot(emptyText(s.settings.Effective.ModelsRoot)); s.notify() })
				}
			})
		})
		modelErr := reg.ModelError
		if s.suppressOutdatedCLIError(modelErr) {
			modelErr = nil
		}
		collapseReveal("installed-models-error-"+node.Record.NodeID, modelErr != nil, 0, func() { errorView(modelErr) })
		if isRemote {
			s.renderRemoteStorageSummary(node, nodeAssetScan(node))
		} else {
			s.modelStorageAndRootsView()
		}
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
				filter, hasQuery := s.modelLibrary.normalizeInstalledEngineFilter(), strings.TrimSpace(s.modelLibrary.installedQuery) != ""
				if filter == "all" {
					modelCardSearchNoMatch(func() { s.modelLibrary.installedQuery = ""; s.notify() })
					return
				}
				name := cmp.Or(s.modelLibrary.installedEngineName, engineFamilyTitle(filter, filter))
				clearAll := func() {
					s.modelLibrary.installedQuery, s.modelLibrary.installedLastQuery, s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = "", "", "all", "", 0
					s.notify()
				}
				opts := emptyGuideOptions{
					Icon: remixicon.FileSearch, Title: trf("models.installed.engine.no_matches", "name", name), Surface: emptySunken,
					Description: pick(hasQuery, tr("models.search.no_match_desc"), ""),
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
				emptyGuideCard(opts)
				return
			}
			cols := modelCardGridColumns(len(filtered))
			pageSize := modelCardPageSize(cols)
			pageItems, _, totalPages := paginateModelSlice(filtered, &s.modelLibrary.installedPage, pageSize)
			engines := s.modelEngineInventory(reg.Engines)
			scopeKey := fmt.Sprintf("%s|%s|%s|%s", node.Record.NodeID, s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, strings.TrimSpace(s.modelLibrary.installedQuery))
			renderPaginatedModelGrid(paginatedModelGridOpts{key: "library-installed-models-grid", scopeKey: scopeKey, cols: cols, pageItemsCount: len(pageItems), pageSize: pageSize, totalPages: totalPages}, func() {
				for _, m := range pageItems {
					if isRemote {
						s.remoteInstalledModelCard(node, engines, m, pending)
					} else {
						s.installedModelCard(m, engines, pending)
					}
				}
			})
			modelCardPaginationBar("installed-models-pager", &s.modelLibrary.installedPage, totalPages, len(filtered))
		})
	})
}

// --- Engines Page & Tabs ---

type enginesTabState struct {
	isRemote       bool
	node           core.NodeSnapshot
	reg            core.Registry
	pending        *pendingAssetDelete
	cleanupPending *pendingEngineCleanup
	expandedGroups map[string]bool
	wizardOpen     *bool
}

func (s *viewState) enginesPageView() {
	t := design.TokensOf()
	isRemote, node, nodeID, reg := s.remoteView(), s.activeNode(), s.activeNodeID(), s.activeRegistry()
	pending := pageWindowState("engines-page-pending-delete-"+nodeID, func() pendingAssetDelete { return pendingAssetDelete{} })
	if pending == nil {
		pending = &pendingAssetDelete{}
	}
	cleanupPending := pageWindowState("engines-page-pending-cleanup-"+nodeID, func() pendingEngineCleanup { return pendingEngineCleanup{} })
	if cleanupPending == nil {
		cleanupPending = &pendingEngineCleanup{}
	}
	expandedGroups := pageWindowState("engines-page-expanded-groups-"+nodeID, func() map[string]bool { return map[string]bool{} })
	if expandedGroups == nil {
		m := map[string]bool{}
		expandedGroups = &m
	}
	wizardOpen := pageWindowState("engines-page-wizard-open-"+nodeID, func() bool { return false })
	if wizardOpen == nil {
		w := false
		wizardOpen = &w
	}
	if !isRemote && s.wizardOpenRequested {
		*wizardOpen, s.wizardOpenRequested = true, false
	}
	ui.Column().Key("engines-page-host-"+nodeID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section)).Children(func() {
		collapseReveal("engines-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
		s.renderActiveDownloadsCard(downloadsScopeAll)
		s.libraryEnginesTab(enginesTabState{isRemote: isRemote, node: node, reg: reg, pending: pending, cleanupPending: cleanupPending, expandedGroups: *expandedGroups, wizardOpen: wizardOpen})
	})
	s.assetDeleteDialog(pending)
	s.engineCleanupDialog(cleanupPending)
	s.renderActiveLibraryDrawers()
}

func (s *viewState) libraryEnginesTab(st enginesTabState) {
	t := design.TokensOf()
	ui.Column().Key("library-installed-engines").Style(style.MinWidth(0), style.Width(style.Fill), style.Gap(t.Space.Rel.Tight)).Children(func() {
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			heading(tr("models.section.installed_engines"), 2)
			if !st.isRemote && len(st.reg.Engines) > 0 {
				fitText := s.engineFit()
				el := mutedNum(fitText).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.SingleLine(true))
				design.TooltipIfTruncated(el, fitText, fitText, t.Type.Caption, false)
			}
			ui.Box().Style(style.Grow(1))
			s.renderEngineUpdateCheckButton()
			if !st.isRemote {
				outlineIconButton(pick(*st.wizardOpen, remixicon.ChevronUp, remixicon.Link), tr(pick(*st.wizardOpen, "models.action.collapse_local_engine", "common.action.register_local_engine"))).OnClick(func() { *st.wizardOpen = !*st.wizardOpen; s.notify() })
			}
		})
		collapseReveal("library-local-engine-wizard", !st.isRemote && *st.wizardOpen, 0, func() {
			cardColumn(t.Space.Rel.Group, func() {
				design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
					ui.Row().Style(style.Grow(1), style.MinWidth(0)).Children(func() { heading(tr("common.action.register_local_engine"), 3) })
					outlineIconButton(remixicon.ChevronUp, tr("common.collapse")).OnClick(func() { *st.wizardOpen = false; s.notify() })
				})
				s.localEngineRegistrationView()
			}).Style(style.Padding(t.Card.PaddingY, t.Card.PaddingX))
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
