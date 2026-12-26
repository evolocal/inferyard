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
)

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
	design.ApplyMaterial(ui.Column().Key("overview-assets-card-"+nodeID).Style(wFill, style.Gap(g.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard).Children(func() {
		heading(tr("models.overview.assets_heading"), 3)
		statTile := func(key string, icon func() *ui.SVG, iconColor style.Color, valueText, actionText string, onClick func()) {
			btn := ui.ButtonBase().Key(key).Role(ui.RoleButton).Focusable().Label(valueText + " · " + actionText).Style(
				fillMin0, style.Direction(style.Vertical), style.Align(style.Start), style.Gap(g.Atomic),
				style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control),
				style.Background(c.Sunken), border1(c.BorderSubtle),
				style.Hover(style.Background(c.SurfaceHover), style.BorderColor(c.BorderDefault)),
				style.Pressed(style.Background(c.SurfacePressed)), style.Cursor(style.CursorPointer),
				design.ButtonTransition(false),
			).OnClick(onClick)
			guardElementPress(btn)
			btn.Children(func() {
				fillRow(g.Atomic, func() {
					svgGlyph(icon, 14, iconColor)
					capTxt(valueText, c.FgPrimary, style.FontWeight(600), tnumSingle, growMin0).TruncateMiddle()
				})
				fillRow(g.Atomic, func() {
					txtOf(actionText, t.Type.ShellDetail, c.FgSecondary, growMin0, style.SingleLine(true))
					svgGlyph(remixicon.ArrowRight, 12, c.FgTertiary)
				})
			})
		}
		gridCols(2, g.Tight).Children(func() {
			statTile("overview-stat-engines", remixicon.Cpu, pick(len(readyEngs) > 0, c.Success.Fg, c.FgSecondary), engText, tr("engines.overview.manage"), s.withNotify(func() { s.navigateTo("engines", "") }))
			statTile("overview-stat-models", remixicon.Box, c.AccentFg, mdlText, tr("models.tab.installed"), s.withNotify(func() { s.browseInstalledModels("all", "") }))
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
