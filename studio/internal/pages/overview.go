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
	t, isRemote, node, nodeID := design.TokensOf(), s.remoteView(), s.activeNode(), s.activeNodeID()
	keyCol("overview-page-host-"+nodeID, t.Space.Rel.Section, func() {
		collapseReveal("overview-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
		active, preparing := s.effectiveManagedServices(), s.pendingStandalonePreparations()
		keyCol("overview-top-strip-"+nodeID, 0, func() {
			if len(active) > 0 || len(preparing) > 0 {
				s.overviewLiveServicesSection(active, preparing)
			} else {
				s.overviewHardwareStrip(isRemote, node)
			}
		}, style.MinHeight(64), sizeHeightTransition())
		s.renderExitedServiceCard()
		s.renderActiveDownloadsCard(downloadsScopeAll)
		s.renderOverviewLocalModelCard(isRemote, node)
		s.renderOverviewModelSpotlight(isRemote, node)
		collapseReveal("overview-recent-section", s.hasVisibleRecentServices(), t.Space.Rel.Group, s.renderRecentServicesBlock)
	})
	s.renderActiveLibraryDrawers()
}
func (s *viewState) overviewLiveServicesSection(active []core.EngineState, preparing []pendingServicePrep) {
	t, total := design.TokensOf(), len(active)+len(preparing)
	vStack(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			hRow(t.Space.Rel.Tight, func() {
				heading(tr("services.section.managed"), 3)
				emitIf(total > 1, func() { smBadge(fmt.Sprintf("%d", total), design.StateNeutral, badgeSoft) })
			}).Style(growMin0)
			trailingIconButton(design.ButtonGhost, tr("overview.live.manage_services"), remixicon.ArrowRight).OnClick(s.withNotify(func() { s.navigateTo("services", "") }))
		}).Style(style.MinHeight(badgeRowMinHeight()))
		staggerColumn("overview-live-service-list", t.Space.Rel.Group, func(items *design.StaggerList) {
			for idx, svc := range active {
				items.Item(cmp.Or(pick(svc.ServiceID != "", "overview-svc-"+svc.ServiceID, ""), fmt.Sprintf("overview-svc-at-%d", idx)), func() {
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
func (s *viewState) openOverviewHardwareDetails() {
	if len(s.effectiveManagedServices()) == 0 && len(s.pendingStandalonePreparations()) == 0 {
		s.overviewHwExpanded = true
		return
	}
	s.closeSidebarPopoversExcept(&s.libraryHwExpanded)
	s.libraryHwExpanded = true
}
func (s *viewState) overviewHardwareStrip(isRemote bool, node core.NodeSnapshot) {
	t, nodeID := design.TokensOf(), s.activeNodeID()
	rec, reg, dev := s.activeStarterRecommendation(), s.activeRegistry(), s.activeDevice()
	snapshot, parseErr := parseDeviceSnapshot(dev.Snapshot)
	title := s.starterHardwareSummary(rec)
	emitIf(isRemote, func() {
		title = cmp.Or(s.nodeHardwareLabel(node), title)
		emitIf(reg.DiskFreeBytes != nil, func() {
			title = joinParts(appendNonEmpty(nil, title, trf("nodes.lib.hw_disk_free", "disk", formatDownloadBytes(*reg.DiskFreeBytes))))
		})
	})
	title, refreshing, assets := cmp.Or(title, s.hardwareCompactSummary(snapshot, parseErr)), !isRemote && s.device.Refreshing, registryTaskAssets(reg)
	statusText, statusKind := tr("overview.hw.ready_to_pick"), design.StateInfo
	switch {
	case isRemote && !node.Online:
		statusText, statusKind = tr("nodes.lib.hw_cached"), design.StateNeutral
	case assets.engine && assets.model:
		statusText, statusKind = tr("library.hw.ready"), design.StateSuccess
	case refreshing:
		statusText, statusKind = tr("downloads.starter.badge.detecting"), design.StateActive
	}
	remoteHW := nodeHardware(snapshot)
	canExpand, hwHint := !isRemote || (len(remoteHW) > 0 && parseErr == nil), cmp.Or(hardwarePrimaryBrandHint(snapshot.object("hardware")), title)
	expanded := canExpand && s.overviewHwExpanded
	subParts := appendNonEmpty(nil, pick(len(reg.Models) > 0, trf("overview.hw.models_count", "count", len(reg.Models)), ""), pick(len(reg.Engines) > 0, trf("overview.hw.engines_count", "count", len(reg.Engines)), ""))
	subText := pick(len(subParts) > 0, strings.Join(subParts, " · "), tr("overview.hw.empty_hint"))
	statusMinW := dotBadgeMinWidth(currentTheme().Rem(.86), max(12+t.Space.Rel.Atomic, t.Space.Rel.Tight*2+2),
		tr("nodes.lib.hw_cached"), tr("library.hw.ready"), tr("downloads.starter.badge.detecting"), tr("overview.hw.ready_to_pick"))
	strip := design.ApplyMaterial(ui.Column().Key("overview-hw-strip").Style(wFill, style.Gap(0), style.Padding(t.Space.Inset.NestedX, t.Card.PaddingX)), design.MaterialCard)
	stripInnerW := max(float32(200), containerWidth(strip, 0)-t.Card.PaddingX*2-2)
	strip.Children(func() {
		withContainerWidthHint(stripInnerW, func() {
			rowOf(t.Space.Rel.Group, func() {
				centeredSlot(36, 36, func() { renderBrandHardwareIcon(hwHint, 18, remixicon.Cpu, t.Color.Accent) }).Style(style.Radius(t.Radius.Control), style.Background(t.Color.Sunken), border1(t.Color.BorderSubtle))
				hwCol := ui.Column().Style(style.Grow(1), style.MinWidth(180), maxFill, style.Gap(t.Space.Rel.Atomic))
				tightHw := compactForWidth(containerWidth(hwCol, max(float32(180), estimatedContentWidth()-36-t.Space.Rel.Group*2-pick(isRemote, float32(220), float32(130)))), 340)
				hwCol.Children(func() {
					hWrap(t.Space.Rel.Tight, func() {
						truncTextMiddle(title, t.Type.Body, 700, t.Color.FgPrimary, true).Style(style.Shrink(1))
						rowOf(0, func() {
							adaptiveStatusBadge(statusText, statusKind, badgeOptions{Size: design.SizeSM, Style: pick(refreshing, badgeDot, badgeSoft), Live: refreshing}, tightHw).Style(style.AlignSelf(style.Center))
						}, noShrink, style.MinHeight(badgeRowMinHeight()), styleIf(!tightHw, style.MinWidth(statusMinW)))
					}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
					tipTrunc(capTxt(subText, t.Color.FgSecondary, style.FontFeatures("tnum"), style.MinWidth(0), style.MaxLines(2)), subText, t.Type.Caption, false)
				})
				tipRow(t.Space.Rel.Atomic, func() {
					emitIf(len(reg.Models) > 0, func() {
						leadingIconButton(design.ButtonOutline, remixicon.Box, trf("overview.hw.open_installed_models", "count", len(reg.Models))).OnClick(s.withNotify(func() { s.browseInstalledModels("all", "") }))
					})
					emitIf(isRemote, func() {
						outlineButton(tr("nodes.action.config")).OnClick(s.withNotify(func() { s.openNodeConfig(node.Record.NodeID) }))
					})
					emitIf(canExpand, func() {
						trailingIconButton(design.ButtonOutline, tr("downloads.starter.device_details"), pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown)).Expanded(expanded).OnClick(s.flagClick(&s.overviewHwExpanded, !expanded))
					})
				}, maxFill, style.Wrap(true))
			}, fillMin0, style.Wrap(true))
			collapseReveal("overview-hw-details-"+nodeID, expanded, 0, func() {
				keyCol("overview-hw-details-inner-"+nodeID, t.Space.Rel.Tight, func() { s.renderOverviewHardwareDetails(isRemote, snapshot, remoteHW, parseErr) }, style.Padding(t.Space.Inset.NestedX, 0, 0, 0), sizeHeightTransition())
			})
		})
	})
}
func (s *viewState) renderOverviewHardwareDetails(isRemote bool, snapshot, remoteHW deviceObject, parseErr error) {
	t, wellInnerW := design.TokensOf(), max(float32(200), estimatedContentWidth()-design.TokensOf().Space.Rel.Section*2-2)
	renderWell := func(hw deviceObject, suffix string) {
		cardInsetWell(ui.Column().Style(wFill, style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))).Children(func() { withContainerWidthHint(wellInnerW, func() { deviceHardwareSpecGrid(hw) }) })
		s.renderProcessInterferenceNotice("overview-hw-interference-"+suffix, true, snapshot, deviceDetailInterferenceMaxShown, false)
	}
	if isRemote {
		emitIf(len(remoteHW) > 0 && parseErr == nil, func() { renderWell(remoteHW, "remote") })
		return
	}
	emitIf(snapshot != nil && parseErr == nil, func() { renderWell(snapshot.object("hardware"), "local") })
	deviceErr, openSettings := pick[*core.ApiError](s.suppressOutdatedCLIError(s.device.LastError), nil, s.device.LastError), s.withNotify(s.openGeneralSettings)
	errorRecoveryBanner(deviceErr, func() {
		s.libraryDeviceRefreshButton(tr("common.retry"))
		button(tr("common.action.go_settings")).OnClick(openSettings)
	})
	if parseErr != nil {
		noticeBanner(noticeBannerOptions{
			Kind: design.StateDanger, Message: tr("device.error.unreadable_snapshot"),
			Actions: func() {
				s.libraryDeviceRefreshButton(tr("device.action.recollect"))
				button(tr("device.action.check_settings")).OnClick(openSettings)
			},
		})
		return
	}
	collapseReveal("overview-hw-uncollected", snapshot == nil && s.device.LastError == nil && !s.device.Refreshing, 0, func() {
		boxOf(func() { secondaryCaption(tr("library.hw.summary_uncollected")) }, wFill, style.MinHeight(captionLineHeight()))
	})
}
func (s *viewState) overviewPageHeader() pageHeaderSpec {
	isRemote, node := s.remoteView(), s.activeNode()
	var badges func()
	if isRemote {
		badges = s.remoteNodeHeaderBadges(node)
	}
	return pageHeaderSpec{
		title:  tr("nav.overview"),
		badges: badges,
		actions: func() {
			if isRemote {
				checking := s.nodeChecking(node.Record.NodeID)
				headerRefreshIconButton(tr("nodes.lib.rescan"), checking).Disabled(checking || s.busy).OnClick(s.withNotify(func() { s.probeNodes(node.Record.NodeID, true) }))
			} else {
				headerRefreshIconButton(tr("downloads.starter.redetect"), s.device.Refreshing || s.actionBusy("refresh-device")).Disabled(s.deviceCollectionBlocked()).OnClick(s.withNotify(s.refreshDevice))
			}
			headerActionDivider()
			s.headerStartModelButton(isRemote)
		},
	}
}
func (s *viewState) libraryRemoteOfflineStrip(node core.NodeSnapshot) {
	t, nodeID := design.TokensOf(), node.Record.NodeID
	checking, scale := s.nodeChecking(nodeID), design.StateScale(design.StateWarning)
	applyNeutralNoticeStrip(ui.Row().Style(wFill, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), scale, false).Children(func() {
		svgGlyph(remixicon.Clock, 15, semanticAccentColor(scale))
		capTxt(tr("nodes.lib.offline_strip"), t.Color.FgPrimary, style.Grow(1), style.MinWidth(200))
		refreshIconButton(tr("nodes.action.check"), checking).Disabled(checking || s.busy).OnClick(s.withNotify(func() { s.checkNode(nodeID) }))
	})
}

// --- Models Page & Tabs ---

func (s *viewState) modelsPageView() {
	t, isRemote, node, nodeID, reg := design.TokensOf(), s.remoteView(), s.activeNode(), s.activeNodeID(), s.activeRegistry()
	emitIf(isRemote && s.nodes.remoteModelSource == "", func() { s.nodes.remoteModelSource = s.effectiveDownloadSource() })
	pending := pageStateOr("models-page-pending-delete-"+nodeID, func() pendingAssetDelete { return pendingAssetDelete{} })
	keyCol("models-page-host-"+nodeID, t.Space.Rel.Section, func() {
		collapseReveal("models-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
		s.renderActiveDownloadsCard(downloadsScopeModels)
		s.renderActiveEngineInstallsBanner()
		s.ensureDefaultModelsTab()
		emitIf(s.modelsTab < modelsTabRecommended || s.modelsTab > modelsTabDownloadable, func() { s.modelsTab = s.defaultModelsTabForActiveNode() })
		keyCol("models-tabs", t.Space.Rel.Section, func() {
			keyRow("models-tabs-header", 0, func() {
				s.pageUnderlineTabsWithChange(&s.modelsTab, func(idx int) { s.markModelsTabManual(idx) }, tr("models.tab.recommended"), tr("models.tab.installed"), tr("models.tab.downloadable"))
			}, fillMin0)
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
		}, siblingPositionTransition())
	})
	s.assetDeleteDialog(pending)
	s.renderActiveLibraryDrawers()
}
func (s *viewState) renderModelsRecommendedTab(isRemote bool, node core.NodeSnapshot) {
	t, opts := design.TokensOf(), s.modelsCatalogOpts(isRemote, node)
	opts.keyPrefix, opts.hideHeading = "models-rec", true
	snap, used := s.launchableSpotlight(s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)), map[string]bool{}
	hasPrimary := snap.Spotlight.Primary != nil
	emitIf(hasPrimary, func() {
		_, hasPrimary = findCatalogFamily(snap.Families, snap.Spotlight.Primary.FamilyID)
		used[snap.Spotlight.Primary.FamilyID] = true
	})
	for _, sp := range snap.Spotlight.SidePicks {
		used[sp.FamilyID] = true
	}
	var verified, fallback []inferyard.ModelCatalogFamily
	for _, fam := range snap.Families {
		emitIf(!used[fam.ID] && fam.BestVariant.Fit.Level != "incompatible", func() {
			if fam.CurationTier == "verified" {
				verified = append(verified, fam)
			} else {
				fallback = append(fallback, fam)
			}
		})
	}
	more := pick(len(verified) > 0 || snap.Spotlight.Primary != nil, verified, fallback)
	if !hasPrimary && len(more) == 0 {
		if s.isCatalogSpotlightPending(opts) {
			renderCatalogSpotlightSkeleton(opts)
			return
		}
		offline := isRemote && !node.Online
		emptyGuideCard(emptyGuideOptions{
			Icon: remixicon.Star, Title: tr(pick(offline, "nodes.lib.rec_unavailable", "models.recommended.empty_title")), Description: pick(offline, "", tr("models.recommended.empty_desc")), Surface: emptySunken,
			Action: func() {
				hWrapCenter(t.Space.Rel.Tight, func() {
					button(tr("models.catalog.browse_all")).OnClick(s.withNotify(func() { s.browseModels("all", "") }))
					emitIf(!isRemote && !s.deviceCollectionBlocked(), func() { outlineButton(tr("downloads.starter.redetect")).OnClick(s.withNotify(s.refreshDevice)) })
				})
			},
		})
		return
	}
	hasBaselineBar := len(s.catalogInstalledBaselineCandidates(snap)) > 0
	emitIf(opts.source != nil || hasBaselineBar, func() {
		keyRow("models-rec-source-bar-"+opts.nodeKey, t.Space.Rel.Tight, func() {
			s.renderRecommendedBaselineBar(snap, opts)
			ui.Box().Style(style.Grow(1))
			emitIf(opts.source != nil, func() {
				modelSourceSegmented(tr("downloads.models.source_label"), opts.source, "ModelScope", opts.onSourceChange)
			})
		}, fillMin0, style.Wrap(true), style.Align(style.Center))
	})
	emitIf(hasPrimary, func() { s.renderCatalogSpotlight(snap, opts) })
	emitIf(len(more) > 0, func() {
		vStack(t.Space.Rel.Tight, func() {
			rowOf(t.Space.Rel.Tight, func() {
				hCenter(t.Space.Rel.Tight, func() {
					heading(tr("models.recommended.more_heading"), 2)
					smBadge(fmt.Sprintf("%d", len(more)), design.StateNeutral, badgeSoft)
				}).Style(style.MinWidth(0))
				inlineButton(design.ButtonGhost, tr("models.catalog.browse_all")+" →").Style(noShrink).OnClick(s.withNotify(func() { s.browseModels("all", "") }))
			}, fillMin0, style.Wrap(true), style.Justify(style.SpaceBetween))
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
	})
}
func (s *viewState) renderModelsInstalledTab(isRemote bool, node core.NodeSnapshot, reg core.Registry, pending *pendingAssetDelete) {
	t := design.TokensOf()
	keyCol("library-installed-models", t.Space.Rel.Group, func() {
		s.modelLibrary.normalizeInstalledEngineFilter()
		s.modelLibrary.syncInstalledQuery()
		if s.modelLibrary.installedEngineName != "" {
			if _, matched := s.resolveFilterEngines(s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName); !matched {
				s.modelLibrary.installedEngineName = ""
			}
		}
		tipRow(t.Space.Rel.Tight, func() {
			ui.Box().Key("installed-models-heading").Style(noShrink, style.MinWidth(0), siblingPositionTransition()).Children(func() { heading(tr("models.section.installed_models"), 2) })
			ui.Box().Style(style.Grow(1))
			emitIf(len(reg.Models) > 0, func() {
				keyRow("installed-models-search-wrap", t.Space.Rel.Tight, func() {
					modelCardSearchControl("installed-models-search", &s.modelLibrary.installedQuery, tr("models.search.installed_placeholder"))
					emitIf(!isRemote, func() { s.renderInstalledSourceSelect(reg.Models) })
					s.renderInstalledEngineSelect(reg.Models)
					s.renderEngineVersionFilterPill(s.modelLibrary.installedEngineName, s.withNotify(func() { s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = "", 0 }))
				}, noShrink, maxFill, style.Wrap(true), collapseTransition())
			})
			siblingSlot("installed-models-add-dir", func() {
				if isRemote {
					outlineIconButton(remixicon.FolderPlus, tr("nodes.lib.add_model_dir")).Disabled(!node.Online || s.busy).OnClick(s.withNotify(func() { s.openAddRemoteModelDir(node.Record.NodeID) }))
				} else {
					outlineIconButton(remixicon.FolderPlus, tr("models.action.add_model_dir")).Disabled(s.busy || !s.canBrowse()).OnClick(s.withNotify(func() { s.pickExtraModelsRoot(emptyText(s.settings.Effective.ModelsRoot)) }))
				}
			})
		}, wFill, style.Wrap(true))
		modelErr := pick[*core.ApiError](s.suppressOutdatedCLIError(reg.ModelError), nil, reg.ModelError)
		collapseReveal("installed-models-error-"+node.Record.NodeID, modelErr != nil, 0, func() { errorView(modelErr) })
		if isRemote {
			s.renderRemoteStorageSummary(node, nodeAssetScan(node))
		} else {
			s.modelStorageAndRootsView()
			s.renderInstalledExternalServicesBar()
		}
		keyCol("library-installed-models-results-"+node.Record.NodeID, t.Space.Rel.Group, func() {
			if len(reg.Models) == 0 {
				emptyGuideCard(emptyGuideOptions{
					Icon: remixicon.Layers, Title: tr("models.empty.no_models"), Surface: emptySunken,
					Action: func() {
						hWrapCenter(t.Space.Rel.Tight, func() {
							button(tr("overview.action.view_recommendations")).OnClick(s.withNotify(func() { s.markModelsTabManual(modelsTabRecommended) }))
							outlineButton(tr("models.catalog.browse_all")).OnClick(s.withNotify(func() { s.browseModels("all", "") }))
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
				filter, srcFilter, hasQuery := s.modelLibrary.normalizeInstalledEngineFilter(), s.modelLibrary.normalizeInstalledSourceFilter(), strings.TrimSpace(s.modelLibrary.installedQuery) != ""
				if filter == "all" && srcFilter == installedSourceAll {
					modelCardSearchNoMatch(s.withNotify(func() { s.modelLibrary.installedQuery = "" }))
					return
				}
				name, clearAll := cmp.Or(s.modelLibrary.installedEngineName, engineFamilyTitle(filter, filter)), s.withNotify(func() {
					s.modelLibrary.installedQuery, s.modelLibrary.installedLastQuery, s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedSourceFilter, s.modelLibrary.installedPage = "", "", "all", "", installedSourceAll, 0
				})
				emptyTitle := pick(filter != "all", trf("models.installed.engine.no_matches", "name", name), tr("models.source.no_matches"))
				emptyGuideCard(emptyGuideOptions{
					Icon: remixicon.FileSearch, Title: emptyTitle, Surface: emptySunken, Description: pick(hasQuery, tr("models.search.no_match_desc"), ""),
					Action: func() {
						hWrapCenter(t.Space.Rel.Tight, func() {
							emitIf(hasQuery, func() {
								ghostButton(tr("models.search.clear")).OnClick(s.withNotify(func() {
									s.modelLibrary.installedQuery, s.modelLibrary.installedLastQuery, s.modelLibrary.installedPage = "", "", 0
								}))
							})
							ghostButton(tr("models.installed.show_all")).OnClick(clearAll)
						})
					},
				})
				return
			}
			cols := modelCardGridColumns(len(filtered))
			pageSize := modelCardPageSize(cols)
			s.focusInstalledModelPage(filtered, pageSize)
			pageItems, _, totalPages := paginateModelSlice(filtered, &s.modelLibrary.installedPage, pageSize)
			engines, scopeKey := s.modelEngineInventory(reg.Engines), fmt.Sprintf("%s|%s|%s|%s|%s", node.Record.NodeID, s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedSourceFilter, strings.TrimSpace(s.modelLibrary.installedQuery))
			renderPaginatedModelGrid(paginatedModelGridOpts{key: "library-installed-models-grid", scopeKey: scopeKey, cols: cols, pageItemsCount: len(pageItems), pageSize: pageSize, totalPages: totalPages}, func() {
				for _, m := range pageItems {
					pick(isRemote, func() { s.remoteInstalledModelCard(node, engines, m, pending) }, func() { s.installedModelCard(m, engines, pending) })()
				}
			})
			modelCardPaginationBar("installed-models-pager", &s.modelLibrary.installedPage, totalPages, len(filtered))
		}, style.MinHeight(220), siblingPositionTransition())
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
	t, isRemote, node, nodeID, reg := design.TokensOf(), s.remoteView(), s.activeNode(), s.activeNodeID(), s.activeRegistry()
	pending := pageStateOr("engines-page-pending-delete-"+nodeID, func() pendingAssetDelete { return pendingAssetDelete{} })
	cleanupPending := pageStateOr("engines-page-pending-cleanup-"+nodeID, func() pendingEngineCleanup { return pendingEngineCleanup{} })
	expandedGroups := pageStateOr("engines-page-expanded-groups-"+nodeID, func() map[string]bool { return map[string]bool{} })
	wizardOpen := pageStateOr("engines-page-wizard-open-"+nodeID, func() bool { return false })
	emitIf(!isRemote && s.wizardOpenRequested, func() { *wizardOpen, s.wizardOpenRequested = true, false })
	st := enginesTabState{isRemote, node, reg, pending, cleanupPending, *expandedGroups, wizardOpen}
	keyCol("engines-page-host-"+nodeID, t.Space.Rel.Section, func() {
		collapseReveal("engines-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
		s.renderActiveDownloadsCard(downloadsScopeAll)
		keyCol("library-installed-engines", t.Space.Rel.Tight, func() {
			tipRow(t.Space.Rel.Tight, func() {
				heading(tr("models.section.installed_engines"), 2)
				emitIf(!isRemote && len(reg.Engines) > 0, func() {
					fitText := s.engineFit()
					tipTrunc(mutedNum(fitText).Style(singleMin0, maxFill), fitText, t.Type.Caption, false)
				})
				ui.Box().Style(style.Grow(1))
				s.renderEngineUpdateCheckButton()
				emitIf(!isRemote, func() {
					outlineIconButton(pick(*wizardOpen, remixicon.ChevronUp, remixicon.Link), tr(pick(*wizardOpen, "models.action.collapse_local_engine", "common.action.register_local_engine"))).OnClick(s.flagClick(wizardOpen, !*wizardOpen))
				})
			}, wFill, style.Wrap(true))
			collapseReveal("library-local-engine-wizard", !isRemote && *wizardOpen, 0, func() {
				cardColumn(t.Space.Rel.Group, func() {
					tipRow(t.Space.Rel.Tight, func() {
						rowOf(0, func() { heading(tr("common.action.register_local_engine"), 3) }, growMin0)
						outlineIconButton(remixicon.ChevronUp, tr("common.collapse")).OnClick(s.flagClick(wizardOpen, false))
					}, wFill, style.Wrap(true))
					s.localEngineRegistrationView()
				}).Style(style.Padding(t.Card.PaddingY, t.Card.PaddingX))
			})
			keyCol("library-installed-engines-body", 0, func() {
				if len(reg.Engines) == 0 {
					emptyGuideCard(emptyGuideOptions{Icon: remixicon.Cpu, Title: tr("models.empty.no_engines"), Surface: emptySunken, Action: pick[func()](!isRemote, func() {
						hWrapCenter(t.Space.Rel.Tight, func() {
							button(tr("overview.action.view_recommendations")).OnClick(s.withNotify(func() { s.navigateTo("overview", "") }))
							button(tr("models.action.configure_local_engine")).OnClick(s.flagClick(wizardOpen, true))
						})
					}, nil)})
				} else {
					s.renderInstalledEngineGroupsList(st)
				}
			}, sizeHeightTransition())
		})
		if isRemote {
			s.renderRemoteEnginesCatalog(node, nodeAssetScan(node))
		} else {
			s.renderDiscoveredLocalEnginesSection(reg)
			s.renderExternalAppsSection(reg)
			s.downloadsEnginesTab()
		}
	})
	s.assetDeleteDialog(pending)
	s.engineCleanupDialog(cleanupPending)
	s.renderActiveLibraryDrawers()
}
