package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) overviewView() {
	t := design.TokensOf()
	isRemote, node, nodeID := s.remoteView(), s.activeNode(), s.activeNodeID()

	ui.Column().Key("overview-page-host-"+nodeID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section)).Children(func() {
		collapseReveal("overview-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() {
			s.libraryRemoteOfflineStrip(node)
		})
		active := s.effectiveManagedServices()
		preparing := s.pendingStandalonePreparations()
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
		collapseReveal("overview-recent-section", s.hasVisibleRecentServices(), t.Space.Rel.Group, func() {
			s.renderRecentServicesBlock()
		})
	})

	s.renderActiveLibraryDrawers()
}

func (s *viewState) overviewLiveServicesSection(active []core.EngineState, preparing []pendingServicePrep) {
	t := design.TokensOf()
	total := len(active) + len(preparing)
	multi := total > 1
	vStack(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			hRow(t.Space.Rel.Tight, func() {
				heading(tr("services.section.managed"), 3)
				if total > 1 {
					smBadge(fmt.Sprintf("%d", total), design.StateNeutral, badgeSoft)
				}
			}).Style(style.Grow(1), style.MinWidth(0))
			trailingIconButton(design.ButtonGhost, tr("overview.live.manage_services"), remixicon.ArrowRight).OnClick(func() {
				s.navigateTo("services", "")
				s.notify()
			})
		}).Style(style.MinHeight(badgeRowMinHeight()))
		staggerColumn("overview-live-service-list", t.Space.Rel.Group, func(items *design.StaggerList) {
			for idx, svc := range active {
				key := pick(svc.ServiceID != "", "overview-svc-"+svc.ServiceID, fmt.Sprintf("overview-svc-at-%d", idx))
				items.Item(key, func() {
					if svc.State == "orphaned" {
						s.renderOrphanedServiceCard(svc)
					} else {
						s.renderRunningServiceCard(svc, idx, multi)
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

type overviewHardwareStripInfo struct {
	title, hwHint, statusText, subText string
	statusKind                         design.StateKind
	installedModelCount                int
	refreshing, canExpandDetails       bool
	snapshot, remoteHW                 deviceObject
	parseErr                           error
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

func overviewHardwareSubText(reg core.Registry) string {
	var subParts []string
	if len(reg.Models) > 0 {
		subParts = append(subParts, trf("overview.hw.models_count", "count", len(reg.Models)))
	}
	if len(reg.Engines) > 0 {
		subParts = append(subParts, trf("overview.hw.engines_count", "count", len(reg.Engines)))
	}
	if len(subParts) == 0 {
		subParts = append(subParts, tr("overview.hw.empty_hint"))
	}
	return strings.Join(subParts, " · ")
}

func (s *viewState) resolveOverviewHardwareStripInfo(isRemote bool, node core.NodeSnapshot) overviewHardwareStripInfo {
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
	return overviewHardwareStripInfo{
		title:               title,
		hwHint:              cmp.Or(hardwarePrimaryBrandHint(snapshot.object("hardware")), title),
		statusText:          statusText,
		statusKind:          statusKind,
		subText:             overviewHardwareSubText(reg),
		installedModelCount: len(reg.Models),
		refreshing:          refreshing,
		canExpandDetails:    !isRemote || (len(remoteHW) > 0 && parseErr == nil),
		snapshot:            snapshot,
		remoteHW:            remoteHW,
		parseErr:            parseErr,
	}
}

func overviewHardwareStatusMinWidth() float32 {
	t := design.TokensOf()
	chrome := max(12+t.Space.Rel.Atomic, t.Space.Rel.Tight*2+2)
	return dotBadgeMinWidth(currentTheme().Rem(.86), chrome,
		tr("nodes.lib.hw_cached"),
		tr("library.hw.ready"),
		tr("downloads.starter.badge.detecting"),
		tr("overview.hw.ready_to_pick"),
	)
}

func (s *viewState) renderOverviewHardwareStripRow(isRemote bool, node core.NodeSnapshot, info overviewHardwareStripInfo, expanded bool) {
	t := design.TokensOf()
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Children(func() {
		ui.Box().Style(style.Width(36), style.Height(36), style.NoShrink(true), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			renderBrandHardwareIcon(info.hwHint, 18, remixicon.Cpu, t.Color.Accent)
		})
		hwCol := ui.Column().Style(style.Grow(1), style.MinWidth(180), style.MaxWidth(style.Percent(100)), style.Gap(t.Space.Rel.Atomic))
		hwColFallback := max(float32(180), estimatedContentWidth()-36-t.Space.Rel.Group*2-pick(isRemote, float32(220), float32(130)))
		tightHw := compactForWidth(containerWidth(hwCol, hwColFallback), 340)
		hwBadgeMinW := overviewHardwareStatusMinWidth()
		hwCol.Children(func() {
			hWrap(t.Space.Rel.Tight, func() {
				truncTextMiddle(info.title, t.Type.Body, 700, t.Color.FgPrimary, true).Style(style.Shrink(1))
				statusStyle := pick(info.refreshing, badgeDot, badgeSoft)
				slotAttrs := []style.Attr{style.NoShrink(true), style.Align(style.Center), style.MinHeight(badgeRowMinHeight())}
				if !tightHw {
					slotAttrs = append(slotAttrs, style.MinWidth(hwBadgeMinW))
				}
				slot := ui.Row().Style(slotAttrs...)
				slot.Children(func() {
					adaptiveStatusBadge(info.statusText, info.statusKind, badgeOptions{Size: design.SizeSM, Style: statusStyle, Live: info.refreshing}, tightHw).Style(style.AlignSelf(style.Center))
				})
			}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
			subEl := ui.Text(info.subText).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.MaxLines(2))
			design.TooltipIfTruncated(subEl, info.subText, info.subText, t.Type.Caption, false)
		})
		design.TooltipGroup(ui.Row().Style(style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
			if info.installedModelCount > 0 {
				leadingIconButton(design.ButtonOutline, remixicon.Box, trf("overview.hw.open_installed_models", "count", info.installedModelCount)).
					OnClick(func() {
						s.openInstalledModels()
						s.notify()
					})
			}
			if isRemote {
				outlineButton(tr("nodes.action.config")).OnClick(func() { s.openNodeConfig(node.Record.NodeID); s.notify() })
			}
			if info.canExpandDetails {
				chev := pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown)
				trailingIconButton(design.ButtonOutline, tr("downloads.starter.device_details"), chev).Expanded(expanded).OnClick(func() {
					s.overviewHwExpanded = !s.overviewHwExpanded
					s.notify()
				})
			}
		})
	})
}

func (s *viewState) overviewHardwareStrip(isRemote bool, node core.NodeSnapshot) {
	t := design.TokensOf()
	nodeID := s.activeNodeID()
	info := s.resolveOverviewHardwareStripInfo(isRemote, node)
	expanded := info.canExpandDetails && s.overviewHwExpanded
	strip := design.ApplyMaterial(ui.Column().Key("overview-hw-strip").Style(style.Width(style.Fill), style.Gap(0), style.Padding(t.Space.Inset.NestedX, t.Card.PaddingX)), design.MaterialCard)
	stripInnerW := max(float32(200), containerWidth(strip, 0)-t.Card.PaddingX*2-2)
	strip.Children(func() {
		withContainerWidthHint(stripInnerW, func() {
			s.renderOverviewHardwareStripRow(isRemote, node, info, expanded)
			collapseReveal("overview-hw-details-"+nodeID, expanded, 0, func() {
				ui.Column().Key("overview-hw-details-inner-"+nodeID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX, 0, 0, 0), sizeHeightTransition()).Children(func() {
					s.renderOverviewHardwareDetails(isRemote, info.snapshot, info.remoteHW, info.parseErr)
				})
			})
		})
	})
}

func (s *viewState) renderOverviewHardwareDetails(
	isRemote bool,
	snapshot deviceObject,
	remoteHW deviceObject,
	parseErr error,
) {
	t := design.TokensOf()
	wellInnerW := max(float32(200), estimatedContentWidth()-t.Space.Rel.Section*2-2)
	if isRemote {
		if len(remoteHW) > 0 && parseErr == nil {
			cardInsetWell(ui.Column().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))).Children(func() {
				withContainerWidthHint(wellInnerW, func() { deviceHardwareSpecGrid(remoteHW) })
			})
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
		button(tr("common.action.go_settings")).OnClick(func() {
			s.openGeneralSettings()
			s.notify()
		})
	})
	if parseErr != nil {
		noticeBanner(noticeBannerOptions{
			Kind:    design.StateDanger,
			Message: tr("device.error.unreadable_snapshot"),
			Actions: func() {
				s.libraryDeviceRefreshButton(tr("device.action.recollect"))
				button(tr("device.action.check_settings")).OnClick(func() { s.openGeneralSettings(); s.notify() })
			},
		})
		return
	}
	uncollected := snapshot == nil && s.device.LastError == nil && !s.device.Refreshing
	collapseReveal("overview-hw-uncollected", uncollected, 0, func() {
		ui.Box().Style(style.Width(style.Fill), style.MinHeight(captionLineHeight())).Children(func() {
			ui.Text(tr("library.hw.summary_uncollected")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		})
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
			headerRefreshIconButton(tr("nodes.lib.rescan"), checking).Disabled(checking || s.busy).
				OnClick(func() { s.probeNodes(node.Record.NodeID, true); s.notify() })
		} else {
			headerRefreshIconButton(tr("downloads.starter.redetect"), s.device.Refreshing || s.actionBusy("refresh-device")).
				Disabled(s.deviceCollectionBlocked()).OnClick(func() { s.refreshDevice(); s.notify() })
		}
		headerActionDivider()
		canOpenLauncher, blockedTipKey := s.activeLauncherStatus()
		blockedTip := ""
		if blockedTipKey != "" {
			blockedTip = tr(blockedTipKey)
		}
		design.WithDisabledTooltip(blockedTip, func() ui.Element {
			return headerPrimaryCTAButton(remixicon.Plus, tr("common.action.start_model"), "").
				Disabled(!canOpenLauncher || (!isRemote && s.serveProbing) || s.busy)
		}).OnClick(func() { s.openServiceParamsDrawerForNew(); s.notify() })
	}
	return spec
}

func (s *viewState) modelsPageView() {
	t := design.TokensOf()
	isRemote, node, nodeID, reg := s.remoteView(), s.activeNode(), s.activeNodeID(), s.activeRegistry()
	if isRemote && s.nodes.remoteModelSource == "" {
		s.nodes.remoteModelSource = s.effectiveDownloadSource()
	}
	host := ui.Column().Key("models-page-host-"+nodeID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section))
	pending := pageWindowState("models-page-pending-delete-"+nodeID, func() pendingAssetDelete { return pendingAssetDelete{} })
	if pending == nil {
		pending = &pendingAssetDelete{}
	}
	host.Children(func() {
		collapseReveal("models-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
		s.renderActiveDownloadsCard(downloadsScopeModels)
		s.renderActiveEngineInstallsBanner()
		s.libraryModelsTab(isRemote, node, reg, pending)
	})
	s.assetDeleteDialog(pending)
	s.renderActiveLibraryDrawers()
}

func (s *viewState) enginesPageView() {
	t := design.TokensOf()
	isRemote, node, nodeID, reg := s.remoteView(), s.activeNode(), s.activeNodeID(), s.activeRegistry()
	host := ui.Column().Key("engines-page-host-"+nodeID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section))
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
	host.Children(func() {
		collapseReveal("engines-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
		s.renderActiveDownloadsCard(downloadsScopeAll)
		s.libraryEnginesTab(enginesTabState{
			isRemote: isRemote, node: node, reg: reg,
			pending: pending, cleanupPending: cleanupPending, expandedGroups: *expandedGroups, wizardOpen: wizardOpen,
		})
	})
	s.assetDeleteDialog(pending)
	s.engineCleanupDialog(cleanupPending)
	s.renderActiveLibraryDrawers()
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
