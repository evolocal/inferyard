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
	active, preparing := s.effectiveManagedServices(), s.pendingStandalonePreparations()
	hasLive := len(active) > 0 || len(preparing) > 0
	renderTopLive := func() {
		keyCol("overview-top-strip-"+nodeID, 0, func() {
			emitIf(hasLive, func() { s.overviewLiveServicesSection(active, preparing) })
		}, sizeHeightTransition())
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
				s.renderActiveDownloadsCard(downloadsScopeAll)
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
					s.renderActiveDownloadsCard(downloadsScopeAll)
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

func (s *viewState) overviewLiveMemoryCard(isRemote bool, node core.NodeSnapshot) {
	t, nodeID := design.TokensOf(), s.activeNodeID()
	rec, dev := s.activeStarterRecommendation(), s.activeDevice()
	snapshot, parseErr := parseDeviceSnapshot(dev.Snapshot)
	title := cmp.Or(pick(isRemote, s.nodeHardwareLabel(node), ""), s.starterHardwareSummary(rec), s.hardwareCompactSummary(snapshot, parseErr))
	hwHint := cmp.Or(hardwarePrimaryBrandHint(snapshot.object("hardware")), title)
	assess := s.overviewMemoryAssessment()
	design.ApplyMaterial(ui.Column().Key("overview-live-memory-card-"+nodeID).Style(wFill, style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard).Children(func() {
		fillRow(t.Space.Rel.Tight, func() {
			centeredSlot(t.Control.SM, t.Control.SM, func() { renderBrandHardwareIcon(hwHint, 18, remixicon.Cpu, t.Color.Accent) })
			vGrow(t.Space.Rel.Atomic, func() {
				capTxt(tr("device.overview.live_memory_heading"), t.Color.FgTertiary, style.FontWeight(600), singleMin0)
				truncTextMiddle(title, t.Type.Body, 600, t.Color.FgPrimary, true)
			})
		})
		renderLiveMemoryBar(assess)
	})
}

func (s *viewState) overviewWorkbenchAssetsCard(isRemote bool, node core.NodeSnapshot) {
	t, nodeID, reg := design.TokensOf(), s.activeNodeID(), s.activeRegistry()
	g, c := t.Space.Rel, t.Color
	readyEngs, _ := s.checkedStandaloneEngines(reg.Engines)
	modelCount := len(retainSlice(reg.Models, func(m core.ModelAsset) bool { return m.Available }))
	if modelCount == 0 {
		modelCount = len(reg.Models)
	}
	engText := pick(len(reg.Engines) > 0, trf("engines.overview.ready_count", "ready", len(readyEngs), "total", len(reg.Engines)), tr("engines.overview.none_installed"))
	mdlText := pick(modelCount > 0, trf("models.overview.installed_count", "count", modelCount), tr("models.overview.no_models_short"))
	design.ApplyMaterial(ui.Column().Key("overview-assets-card-"+nodeID).Style(wFill, style.Gap(g.Tight), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard).Children(func() {
		heading(tr("models.overview.assets_heading"), 3)
		fillRow(g.Tight, func() {
			hCenter(g.Tight, func() {
				svgGlyph(remixicon.Cpu, 15, pick(len(readyEngs) > 0, c.Success.Fg, c.FgSecondary))
				capTxt(engText, c.FgPrimary, style.FontWeight(500), tnumSingle, growMin0)
			}).Style(growMin0)
			trailingIconButton(design.ButtonGhost, tr("engines.overview.manage"), remixicon.ArrowRight).Style(noShrink).OnClick(s.withNotify(func() { s.navigateTo("engines", "") }))
		})
		cardDivider()
		fillRow(g.Tight, func() {
			hCenter(g.Tight, func() {
				svgGlyph(remixicon.Box, 15, c.FgSecondary)
				capTxt(mdlText, c.FgPrimary, style.FontWeight(500), tnumSingle, growMin0)
			}).Style(growMin0)
			trailingIconButton(design.ButtonGhost, tr("models.tab.installed"), remixicon.ArrowRight).Style(noShrink).OnClick(s.withNotify(func() { s.browseInstalledModels("all", "") }))
		})
		hWrap(g.Tight, func() {
			if isRemote {
				sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.FolderPlus, tr("nodes.lib.add_model_dir")).
					Key("overview-link-local-dir").Disabled(!node.Online || s.busy).
					OnClick(s.withNotify(func() { s.openAddRemoteModelDir(node.Record.NodeID) }))
			} else {
				sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.FolderPlus, tr("models.action.add_model_dir")).
					Key("overview-link-local-dir").Disabled(s.busy).
					OnClick(s.withNotify(s.openLocalModelDirModal))
			}
			outlineButton(tr("models.catalog.browse_all")).OnClick(s.withNotify(func() { s.browseModels("all", "") }))
		}).Style(wFill)
	})
}

func (s *viewState) overviewShortcutsCard(isRemote bool) {
	t, nodeID := design.TokensOf(), s.activeNodeID()
	g, c := t.Space.Rel, t.Color
	reportCnt := len(s.reportSummaries())
	repDesc := pick(reportCnt > 0, trf("models.overview.recent_reports_count", "count", reportCnt), tr("models.overview.no_reports_short"))
	design.ApplyMaterial(ui.Column().Key("overview-shortcuts-card-"+nodeID).Style(wFill, style.Gap(g.Tight), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard).Children(func() {
		heading(tr("models.overview.shortcuts_heading"), 3)
		capTxt(repDesc, c.FgSecondary, style.FontFeatures("tnum"), style.Pretty(true))
		hWrap(g.Tight, func() {
			leadingIconButton(design.ButtonOutline, remixicon.Gauge, tr("models.overview.shortcut_benchmarks")).OnClick(s.withNotify(func() { s.navigateTo("benchmarks", "") }))
			emitIf(!isRemote, func() {
				leadingIconButton(design.ButtonOutline, remixicon.SlidersHorizontal, tr("models.overview.shortcut_optimize")).OnClick(s.withNotify(func() { s.navigateTo("optimize", "") }))
			})
			leadingIconButton(design.ButtonGhost, remixicon.FileText, tr("models.overview.shortcut_reports")).OnClick(s.withNotify(func() { s.navigateTo("reports", "") }))
		}).Style(wFill)
	})
}
func (s *viewState) overviewLiveServicesSection(active []core.EngineState, preparing []pendingServicePrep) {
	t, total := design.TokensOf(), len(active)+len(preparing)
	vStack(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			hRow(t.Space.Rel.Tight, func() {
				heading(tr("services.section.managed"), 3)
				emitIf(total > 1, func() { mutedNum(fmt.Sprintf("%d", total)) })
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
	deviceErr := pick[*core.ApiError](isRemote || s.suppressOutdatedCLIError(s.device.LastError), nil, s.device.LastError)
	hasInlineDetails := pick(isRemote, len(remoteHW) > 0 && parseErr == nil, (snapshot != nil && parseErr == nil) || parseErr != nil || (snapshot == nil && s.device.LastError == nil && !s.device.Refreshing))
	vStack(0, func() {
		memAssess := s.overviewMemoryAssessment()
		hasMemBar := memAssess.Hardware.TotalGB > 0 || memAssess.Budget.TotalGB > 0
		strip := design.ApplyMaterial(ui.Column().Key("overview-hw-strip").Style(wFill, style.Gap(0), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
		stripInnerW := max(float32(200), containerWidth(strip, 0)-t.Card.PaddingX*2-2)
		strip.Children(func() {
			withContainerWidthHint(stripInnerW, func() {
				rowOf(t.Space.Rel.Group, func() {
					centeredSlot(t.Control.SM, t.Control.SM, func() { renderBrandHardwareIcon(hwHint, 20, remixicon.Cpu, t.Color.Accent) })
					hwCol := ui.Column().Style(style.Grow(1), style.MinWidth(180), maxFill, style.Gap(t.Space.Rel.Atomic))
					tightHw := compactForWidth(containerWidth(hwCol, max(float32(180), estimatedContentWidth()-t.Control.SM-t.Space.Rel.Group*2-pick(isRemote, float32(220), float32(130)))), 340)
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
							leadingIconButton(design.ButtonGhost, remixicon.Box, trf("overview.hw.open_installed_models", "count", len(reg.Models))).OnClick(s.withNotify(func() { s.browseInstalledModels("all", "") }))
						})
						emitIf(isRemote, func() {
							ghostButton(tr("nodes.action.config")).OnClick(s.withNotify(func() { s.openNodeConfig(node.Record.NodeID) }))
						})
						emitIf(canExpand, func() {
							trailingIconButton(design.ButtonGhost, tr("downloads.starter.device_details"), pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown)).Expanded(expanded).OnClick(s.flagClick(&s.overviewHwExpanded, !expanded))
						})
					}, maxFill, style.Wrap(true))
				}, fillMin0, style.Wrap(true))
				emitIf(hasMemBar, func() {
					ui.Column().Key("overview-hw-live-mem-"+nodeID).Style(wFill, style.Padding(t.Space.Inset.NestedY, 0, 0, 0)).Children(func() {
						renderLiveMemoryBar(memAssess)
					})
				})
				collapseReveal("overview-hw-details-"+nodeID, expanded && hasInlineDetails, 0, func() {
					keyCol("overview-hw-details-inner-"+nodeID, t.Space.Rel.Group, func() {
						cardDivider()
						s.renderOverviewHardwareDetails(isRemote, snapshot, remoteHW, parseErr)
					}, style.Padding(t.Space.Inset.NestedX, 0, 0, 0), sizeHeightTransition())
				})
			})
		})
		collapseRevealPadded("overview-hw-error-"+nodeID, expanded && deviceErr != nil, collapseSpacing{Top: t.Space.Rel.Group}, func() {
			openSettings := s.withNotify(s.openGeneralSettings)
			errorRecoveryBannerInReveal(deviceErr, func() {
				s.libraryDeviceRefreshButton(tr("common.retry"))
				button(tr("common.action.go_settings")).OnClick(openSettings)
			})
		})
	})
}
func (s *viewState) renderOverviewHardwareDetails(isRemote bool, snapshot, remoteHW deviceObject, parseErr error) {
	t := design.TokensOf()
	wellInnerW := max(float32(200), estimatedContentWidth()-t.Space.Rel.Section*2-2)
	renderWell := func(hw deviceObject, suffix string) {
		ui.Column().Style(wFill, style.Gap(t.Space.Rel.Group)).Children(func() {
			withContainerWidthHint(wellInnerW, func() { deviceHardwareSpecGrid(hw) })
			s.renderProcessInterferenceNotice("overview-hw-interference-"+suffix, true, snapshot, deviceDetailInterferenceMaxShown, false)
		})
	}
	if isRemote {
		emitIf(len(remoteHW) > 0 && parseErr == nil, func() { renderWell(remoteHW, "remote") })
		return
	}
	emitIf(snapshot != nil && parseErr == nil, func() { renderWell(snapshot.object("hardware"), "local") })
	if parseErr != nil {
		openSettings := s.withNotify(s.openGeneralSettings)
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
				trailingIconButton(design.ButtonGhost, tr("models.catalog.browse_all"), remixicon.ArrowRight).Style(noShrink).OnClick(s.withNotify(func() { s.browseModels("all", "") }))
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
					sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.FolderPlus, tr("nodes.lib.add_model_dir")).Disabled(!node.Online || s.busy).OnClick(s.withNotify(func() { s.openAddRemoteModelDir(node.Record.NodeID) }))
				} else {
					sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.FolderPlus, tr("models.action.add_model_dir")).Disabled(s.busy).OnClick(s.withNotify(s.openLocalModelDirModal))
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
	layoutDataCanvas(func() {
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
	})
	s.assetDeleteDialog(pending)
	s.engineCleanupDialog(cleanupPending)
	s.renderActiveLibraryDrawers()
}
