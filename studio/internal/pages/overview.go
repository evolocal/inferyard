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

func (s *viewState) overviewView() {
	t, isRemote, node, nodeID := design.TokensOf(), s.remoteView(), s.activeNode(), s.activeNodeID()
	active, preparing := s.effectiveManagedServices(), s.pendingStandalonePreparations()
	hasLive := len(active) > 0 || len(preparing) > 0
	renderTopLive := func() {
		collapseReveal("overview-top-strip-"+nodeID, hasLive, 0, func() {
			s.overviewLiveServicesSection(active, preparing)
		})
	}
	renderHWSlot := func() {
		keyCol("overview-hw-slot-"+nodeID, 0, func() {
			if hasLive {
				s.overviewLiveMemoryCard(isRemote, node)
			} else {
				s.overviewHardwareStrip(isRemote, node)
			}
		}, style.MinHeight(64), sizeHeightTransition())
	}
	keyCol("overview-page-host-"+nodeID, t.Space.Rel.Section, func() {
		effW := centeredInnerWidth(estimatedContentWidth(), layoutMaxWorkbench)
		if compactForWidth(effW, layoutBreakWorkbench) {
			layoutWorkbench(func() {
				collapseReveal("overview-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
				if hasLive {
					renderTopLive()
				} else {
					renderHWSlot()
				}
				s.renderExitedServiceCard()
				s.renderOverviewLocalModelCard(isRemote, node)
				if hasLive {
					renderHWSlot()
				}
				s.overviewWorkbenchAssetsCard(isRemote, node)
				s.renderOverviewModelSpotlight(isRemote, node)
				collapseReveal("overview-recent-section", s.hasVisibleRecentServices(), t.Space.Rel.Group, s.renderRecentServicesBlock)
				s.overviewShortcutsCard(isRemote)
			}, nil)
		} else {
			layoutWorkbench(
				func() {
					collapseReveal("overview-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
					renderTopLive()
					s.renderExitedServiceCard()
					s.renderOverviewLocalModelCard(isRemote, node)
					s.renderOverviewModelSpotlight(isRemote, node)
				},
				func() {
					renderHWSlot()
					s.overviewWorkbenchAssetsCard(isRemote, node)
					collapseReveal("overview-recent-section", s.hasVisibleRecentServices(), t.Space.Rel.Group, s.renderRecentServicesBlock)
					s.overviewShortcutsCard(isRemote)
				},
			)
		}
	})
	s.renderActiveLibraryDrawers()
	s.localModelDirDialog()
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

func (s *viewState) modelsPageView() {
	t, isRemote, node, nodeID, reg := design.TokensOf(), s.remoteView(), s.activeNode(), s.activeNodeID(), s.activeRegistry()
	emitIf(isRemote && s.nodes.remoteModelSource == "", func() { s.nodes.remoteModelSource = s.effectiveDownloadSource() })
	pending := pageStateOr("models-page-pending-delete-"+nodeID, func() pendingAssetDelete { return pendingAssetDelete{} })
	centeredCanvas(layoutMaxAdaptiveGrid, func() {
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
	})
	s.assetDeleteDialog(pending)
	s.renderActiveLibraryDrawers()
	s.localModelDirDialog()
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
					mutedNum(fmt.Sprintf("%d", len(more)))
				}).Style(style.MinWidth(0))
				trailingIconButton(design.ButtonGhost, tr("models.catalog.browse_all"), remixicon.ArrowRight).Style(noShrink, style.Margin(0, -design.TactileButtonMetricsFor(design.SizeMD).IconPaddingX, 0, 0)).OnClick(s.withNotify(func() { s.browseModels("all", "") }))
			}, fillMin0, style.Wrap(true), style.Justify(style.SpaceBetween))
			renderModelCardGrid("models-recommended-grid-"+opts.nodeKey, modelCardGridColumns(len(more)), func() {
				for _, fam := range more {
					s.renderCatalogFamilyCard(fam, opts)
				}
			})
		}).Key("models-recommended-more-" + opts.nodeKey)
	})
}
func (s *viewState) renderModelsInstalledTab(isRemote bool, node core.NodeSnapshot, reg core.Registry, pending *pendingAssetDelete) {
	t := design.TokensOf()
	querySig := bindSignal(&s.modelLibrary.installedQuery, false)
	keyCol("library-installed-models", t.Space.Rel.Group, func() {
		s.modelLibrary.normalizeInstalledEngineFilter()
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
					s.renderInstalledEngineSelect(reg.Models)
					emitIf(!isRemote, func() { s.renderInstalledSourceSelect(reg.Models) })
					s.renderEngineVersionFilterPill(s.modelLibrary.installedEngineName, s.withNotify(func() { s.modelLibrary.installedEngineName = "" }))
				}, noShrink, maxFill, style.Wrap(true), collapseTransition())
			})
			siblingSlot("installed-models-add-dir", func() {
				if isRemote {
					sizedIconLabelButton(design.ButtonSecondary, design.SizeLG, buttonIconLeading, remixicon.FolderPlus, tr("nodes.lib.add_model_dir")).Disabled(!node.Online || s.busy).OnClick(s.withNotify(func() { s.openAddRemoteModelDir(node.Record.NodeID) }))
				} else {
					sizedIconLabelButton(design.ButtonSecondary, design.SizeLG, buttonIconLeading, remixicon.FolderPlus, tr("models.action.add_model_dir")).Disabled(s.busy).OnClick(s.withNotify(s.openLocalModelDirModal))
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
			ui.Dynamic(func() {
				q := querySig.Get()
				s.modelLibrary.installedQuery = q
				filtered := s.filterInstalledModels(reg.Models, q)
				collapseReveal("installed-versions-wrap-"+node.Record.NodeID, s.modelLibrary.installedEngineFilter != "all", 0, func() {
					s.renderEngineVersionSwitcherRow(s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, len(filtered), func(name string) {
						s.modelLibrary.installedEngineName = name
						s.notify()
					})
				})
				if len(filtered) == 0 {
					filter, srcFilter, hasQuery := s.modelLibrary.normalizeInstalledEngineFilter(), s.modelLibrary.normalizeInstalledSourceFilter(), strings.TrimSpace(q) != ""
					if filter == "all" && srcFilter == installedSourceAll {
						modelCardSearchNoMatch(s.withNotify(func() { s.modelLibrary.installedQuery = ""; querySig.Set("") }))
						return
					}
					name, clearAll := cmp.Or(s.modelLibrary.installedEngineName, engineFamilyTitle(filter, filter)), s.withNotify(func() {
						s.modelLibrary.installedQuery, s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedSourceFilter = "", "all", "", installedSourceAll
						querySig.Set("")
					})
					emptyTitle := pick(filter != "all", trf("models.installed.engine.no_matches", "name", name), tr("models.source.no_matches"))
					emptyGuideCard(emptyGuideOptions{
						Icon: remixicon.FileSearch, Title: emptyTitle, Surface: emptySunken, Description: pick(hasQuery, tr("models.search.no_match_desc"), ""),
						Action: func() {
							hWrapCenter(t.Space.Rel.Tight, func() {
								emitIf(hasQuery, func() {
									ghostButton(tr("models.search.clear")).OnClick(s.withNotify(func() {
										s.modelLibrary.installedQuery = ""
										querySig.Set("")
									}))
								})
								ghostButton(tr("models.installed.show_all")).OnClick(clearAll)
							})
						},
					})
					return
				}
				engines, usable, unavailable := s.modelEngineInventory(reg.Engines), retainSlice(filtered, func(m core.ModelAsset) bool { return m.Available }), retainSlice(filtered, func(m core.ModelAsset) bool { return !m.Available })
				renderCard := func(m core.ModelAsset) {
					pick(isRemote, func() { s.remoteInstalledModelCard(node, engines, m, pending) }, func() { s.installedModelCard(m, engines, pending) })()
				}
				grid := func(key string, items []core.ModelAsset) {
					renderModelCardGrid(key, modelCardGridColumns(len(items)), func() { mdlEach(items, renderCard) })
				}
				if len(usable) > 0 {
					grid("library-installed-models-grid", usable)
					mdlWhen(len(unavailable) > 0, func() {
						design.FoldKeyedWith("installed-unavailable-fold-"+node.Record.NodeID, trf("models.installed.fold.unavailable", "count", len(unavailable)), true, false, func() {
							grid("library-installed-models-unavailable-grid", unavailable)
						})
					})
				} else if len(unavailable) > 0 {
					grid("library-installed-models-grid", unavailable)
				}
			})
		}, style.MinHeight(220), siblingPositionTransition())
	})
}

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
	layoutDataCanvas(func() {
		keyCol("engines-page-host-"+nodeID, t.Space.Rel.Section, func() {
			collapseReveal("engines-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
			s.renderActiveDownloadsCard(downloadsScopeEngines)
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
	})
	s.assetDeleteDialog(pending)
	s.engineCleanupDialog(cleanupPending)
	s.renderActiveLibraryDrawers()
}
func (s *viewState) collectVisibleDownloadErrors(cur string, add func(*core.ApiError)) {
	if cur != "models" && cur != "engines" {
		return
	}
	scope := pick(cur == "engines", downloadsScopeEngines, downloadsScopeModels)
	for _, d := range s.downloads {
		emitIf(s.isDownloadVisibleInCard(d) && scope.includes(d.Kind), func() { add(d.Error) })
	}
}
