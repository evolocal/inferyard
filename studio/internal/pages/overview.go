package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) overviewView(c *ui.Context) {
	t := tokens(c)
	isRemote, node, nodeID := s.remoteView(), s.activeNode(), s.activeNodeID()

	ui.Column(c.Key("overview-page-host-" + nodeID)).FillWidth().Gap(t.Space.Rel.Section).Children(func() {
		collapseReveal(c, "overview-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() {
			s.libraryRemoteOfflineStrip(c, node)
		})
		active := s.effectiveManagedServices()
		preparing := s.pendingStandalonePreparations()
		ui.Column(c.Key("overview-top-strip-" + nodeID)).FillWidth().MinHeight(64).Transition(sizeHeightTransition(c)).Children(func() {
			if len(active) > 0 || len(preparing) > 0 {
				s.overviewLiveServicesSection(c, active, preparing)
			} else {
				s.overviewHardwareStrip(c, isRemote, node)
			}
		})
		s.renderExitedServiceCard(c)
		s.renderActiveDownloadsCard(c, downloadsScopeAll)
		s.renderOverviewModelSpotlight(c, isRemote, node)
		collapseReveal(c, "overview-recent-section", s.hasVisibleRecentServices(), t.Space.Rel.Group, func() {
			s.renderRecentServicesBlock(c)
		})
	})

	s.renderActiveLibraryDrawers(c)
}

func (s *viewState) overviewLiveServicesSection(c *ui.Context, active []core.EngineState, preparing []pendingServicePrep) {
	t := tokens(c)
	total := len(active) + len(preparing)
	multi := total > 1
	vStack(c.Key("overview-live-section"), t.Space.Rel.Group, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			hRow(c, t.Space.Rel.Tight, func() {
				heading(c, tr(c, "services.section.managed"), 3)
				if total > 1 {
					smBadge(c, fmt.Sprintf("%d", total), stateNeutral, badgeSoft)
				}
			}).Grow(1).MinWidth(0)
			if trailingIconButton(c, components.ButtonGhost, tr(c, "overview.live.manage_services"), remixicon.ArrowRight).Clicked() {
				s.navigateTo("services", "")
			}
		}).MinHeight(badgeRowMinHeight(c))
		staggerColumn(c, "overview-live-service-list", t.Space.Rel.Group, func(items *staggerList) {
			for idx, svc := range active {
				key := pick(svc.ServiceID != "", "overview-svc-"+svc.ServiceID, fmt.Sprintf("overview-svc-at-%d", idx))
				items.item(key, func() {
					if svc.State == "orphaned" {
						s.renderOrphanedServiceCard(c, svc)
					} else {
						s.renderRunningServiceCard(c, svc, idx, multi)
					}
				})
			}
			for _, prep := range preparing {
				items.item("overview-prep-"+prep.engine+"|"+prep.model, func() { s.renderPreparingServiceCard(c, prep) })
			}
		})
	})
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
	statusKind                         stateKind
	refreshing, canExpandDetails       bool
	snapshot, remoteHW                 deviceObject
	parseErr                           error
}

func overviewHardwareStatus(c *ui.Context, isRemote, online, refreshing bool, assets taskAssets) (string, stateKind) {
	switch {
	case isRemote && !online:
		return tr(c, "nodes.lib.hw_cached"), stateNeutral
	case assets.engine && assets.model:
		return tr(c, "library.hw.ready"), stateSuccess
	case refreshing:
		return tr(c, "downloads.starter.badge.detecting"), stateActive
	default:
		return tr(c, "overview.hw.ready_to_pick"), stateInfo
	}
}

func overviewHardwareSubText(c *ui.Context, reg core.Registry) string {
	var subParts []string
	if len(reg.Models) > 0 {
		subParts = append(subParts, trf(c, "overview.hw.models_count", "count", len(reg.Models)))
	}
	if len(reg.Engines) > 0 {
		subParts = append(subParts, trf(c, "overview.hw.engines_count", "count", len(reg.Engines)))
	}
	if len(subParts) == 0 {
		subParts = append(subParts, tr(c, "overview.hw.empty_hint"))
	}
	return strings.Join(subParts, " · ")
}

func (s *viewState) resolveOverviewHardwareStripInfo(c *ui.Context, isRemote bool, node core.NodeSnapshot) overviewHardwareStripInfo {
	rec, reg, dev := s.activeStarterRecommendation(), s.activeRegistry(), s.activeDevice()
	snapshot, parseErr := parseDeviceSnapshot(dev.Snapshot)
	title := s.starterHardwareSummary(rec)
	if isRemote {
		title = cmp.Or(s.nodeHardwareLabel(c, node), title)
		if reg.DiskFreeBytes != nil {
			title = joinParts(appendNonEmpty(nil, title, trf(c, "nodes.lib.hw_disk_free", "disk", formatDownloadBytes(*reg.DiskFreeBytes))))
		}
	}
	title = cmp.Or(title, s.hardwareCompactSummary(c, snapshot, parseErr))
	refreshing := !isRemote && s.device.Refreshing
	statusText, statusKind := overviewHardwareStatus(c, isRemote, node.Online, refreshing, registryTaskAssets(reg))
	remoteHW := nodeHardware(snapshot)
	return overviewHardwareStripInfo{
		title:            title,
		hwHint:           cmp.Or(hardwarePrimaryBrandHint(snapshot.object("hardware")), title),
		statusText:       statusText,
		statusKind:       statusKind,
		subText:          overviewHardwareSubText(c, reg),
		refreshing:       refreshing,
		canExpandDetails: !isRemote || (len(remoteHW) > 0 && parseErr == nil),
		snapshot:         snapshot,
		remoteHW:         remoteHW,
		parseErr:         parseErr,
	}
}

func overviewHardwareStatusMinWidth(c *ui.Context) float32 {
	t := tokens(c)
	chrome := max(12+t.Space.Rel.Atomic, t.Space.Rel.Tight*2+2)
	return dotBadgeMinWidth(c, c.Theme().Rem(.86), chrome,
		tr(c, "nodes.lib.hw_cached"),
		tr(c, "library.hw.ready"),
		tr(c, "downloads.starter.badge.detecting"),
		tr(c, "overview.hw.ready_to_pick"),
	)
}

func (s *viewState) renderOverviewHardwareStripRow(c *ui.Context, isRemote bool, node core.NodeSnapshot, info overviewHardwareStripInfo, expanded bool) {
	t := tokens(c)
	ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Group).Children(func() {
		ui.Box(c).Size(36, 36).Shrink(0).Radius(t.Radius.Control).
			Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).
			AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			renderBrandHardwareIcon(c, info.hwHint, 18, remixicon.Cpu, t.Color.Accent)
		})
		hwCol := ui.Column(c).Grow(1).MinWidth(180).MaxWidthPercent(100).Gap(t.Space.Rel.Atomic)
		hwColFallback := max(float32(180), estimatedContentWidth(c)-36-t.Space.Rel.Group*2-pick(isRemote, float32(220), float32(130)))
		tightHw := compactForWidth(c, containerWidth(c, hwCol, hwColFallback), 340)
		hwBadgeMinW := overviewHardwareStatusMinWidth(c)
		hwCol.Children(func() {
			hWrap(c, t.Space.Rel.Tight, func() {
				truncTextMiddle(c, info.title, t.Type.Body, 700, t.Color.FgPrimary, true).Shrink(1)
				statusStyle := pick(info.refreshing, badgeDot, badgeSoft)
				slot := ui.Row(c).Shrink(0).AlignItems(ui.Center).MinHeight(badgeRowMinHeight(c))
				if !tightHw {
					slot.MinWidth(hwBadgeMinW)
				}
				slot.Children(func() {
					adaptiveStatusBadge(c, info.statusText, info.statusKind, badgeOptions{Size: sizeSM, Style: statusStyle, Live: info.refreshing}, tightHw).AlignSelf(ui.Center)
				})
			}).MinWidth(0).MinHeight(badgeRowMinHeight(c))
			subEl := ui.Text(c, info.subText).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary).MinWidth(0).MaxLines(2)
			studioTooltipIfTruncated(c, subEl, info.subText, info.subText, t.Type.Caption, false)
		})
		studioTooltipGroup(c, ui.Row(c).MaxWidthPercent(100).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
			if isRemote {
				outlineButton(c, tr(c, "nodes.action.config")).OnClick(func() { s.openNodeConfig(node.Record.NodeID) })
			}
			if info.canExpandDetails {
				chev := pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown)
				if trailingIconButton(c, components.ButtonOutline, tr(c, "downloads.starter.device_details"), chev).Expanded(expanded).Clicked() {
					s.overviewHwExpanded = !s.overviewHwExpanded
				}
			}
		})
	})
}

func (s *viewState) overviewHardwareStrip(c *ui.Context, isRemote bool, node core.NodeSnapshot) {
	t := tokens(c)
	nodeID := s.activeNodeID()
	info := s.resolveOverviewHardwareStripInfo(c, isRemote, node)
	expanded := info.canExpandDetails && s.overviewHwExpanded
	strip := applyMaterial(c, ui.Column(c.Key("overview-hw-strip")).FillWidth().Gap(0).
		Padding(t.Space.Inset.NestedX, t.Card.PaddingX), materialCard)
	stripInnerW := max(float32(200), containerWidth(c, strip, 0)-t.Card.PaddingX*2-2)
	strip.Children(func() {
		withContainerWidthHint(c, stripInnerW, func() {
			s.renderOverviewHardwareStripRow(c, isRemote, node, info, expanded)
			collapseReveal(c, "overview-hw-details-"+nodeID, expanded, 0, func() {
				ui.Column(c.Key("overview-hw-details-inner-"+nodeID)).FillWidth().Gap(t.Space.Rel.Tight).
					Padding(t.Space.Inset.NestedX, 0, 0, 0).Transition(sizeHeightTransition(c)).Children(func() {
					s.renderOverviewHardwareDetails(c, isRemote, info.snapshot, info.remoteHW, info.parseErr)
				})
			})
		})
	})
}

func (s *viewState) renderOverviewHardwareDetails(
	c *ui.Context,
	isRemote bool,
	snapshot deviceObject,
	remoteHW deviceObject,
	parseErr error,
) {
	t := tokens(c)
	wellInnerW := max(float32(200), estimatedContentWidth(c)-t.Space.Rel.Section*2-2)
	if isRemote {
		if len(remoteHW) > 0 && parseErr == nil {
			cardInsetWell(c, ui.Column(c).FillWidth().Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)).Children(func() {
				withContainerWidthHint(c, wellInnerW, func() { deviceHardwareSpecGrid(c, remoteHW) })
			})
			s.renderProcessInterferenceNotice(c, "overview-hw-interference-remote", true, snapshot, deviceDetailInterferenceMaxShown, false)
		}
		return
	}
	if snapshot != nil && parseErr == nil {
		cardInsetWell(c, ui.Column(c).FillWidth().Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)).Children(func() {
			withContainerWidthHint(c, wellInnerW, func() { deviceHardwareSpecGrid(c, snapshot.object("hardware")) })
		})
		s.renderProcessInterferenceNotice(c, "overview-hw-interference-local", true, snapshot, deviceDetailInterferenceMaxShown, false)
	}
	deviceErr := s.device.LastError
	if s.suppressOutdatedCLIError(deviceErr) {
		deviceErr = nil
	}
	errorRecoveryBanner(c, deviceErr, func() {
		s.libraryDeviceRefreshButton(c, tr(c, "common.retry"))
		if button(c, tr(c, "common.action.go_settings")).Clicked() {
			s.openGeneralSettings()
		}
	})
	if parseErr != nil {
		noticeBanner(c, noticeBannerOptions{
			Kind:    stateDanger,
			Message: tr(c, "device.error.unreadable_snapshot"),
			Actions: func() {
				s.libraryDeviceRefreshButton(c, tr(c, "device.action.recollect"))
				button(c, tr(c, "device.action.check_settings")).OnClick(func() { s.openGeneralSettings() })
			},
		})
		return
	}
	uncollected := snapshot == nil && s.device.LastError == nil && !s.device.Refreshing
	collapseReveal(c, "overview-hw-uncollected", uncollected, 0, func() {
		ui.Box(c).FillWidth().MinHeight(captionLineHeight(c)).Children(func() {
			ui.Text(c, tr(c, "library.hw.summary_uncollected")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		})
	})
}

func (s *viewState) overviewPageHeader(c *ui.Context) pageHeaderSpec {
	isRemote, node := s.remoteView(), s.activeNode()
	spec := pageHeaderSpec{title: tr(c, "nav.overview")}
	if isRemote {
		spec.badges = s.remoteNodeHeaderBadges(c, node)
	}
	spec.actions = func() {
		if isRemote {
			checking := s.nodeChecking(node.Record.NodeID)
			headerRefreshIconButton(c, tr(c, "nodes.lib.rescan"), checking).Disabled(checking || s.busy).
				OnClick(func() { s.probeNodes(node.Record.NodeID, true) })
		} else {
			headerRefreshIconButton(c, tr(c, "downloads.starter.redetect"), s.device.Refreshing || s.actionBusy("refresh-device")).
				Disabled(s.deviceCollectionBlocked()).OnClick(s.refreshDevice)
		}
		headerActionDivider(c)
		canOpenLauncher, blockedTipKey := s.activeLauncherStatus()
		blockedTip := ""
		if blockedTipKey != "" {
			blockedTip = tr(c, blockedTipKey)
		}
		withDisabledTooltip(c, blockedTip, func() ui.Element {
			return headerPrimaryCTAButton(c, remixicon.Plus, tr(c, "common.action.start_model"), "").
				Disabled(!canOpenLauncher || (!isRemote && s.serveProbing) || s.busy)
		}).OnClick(s.openServiceParamsDrawerForNew)
	}
	return spec
}

func (s *viewState) modelsPageView(c *ui.Context) {
	t := tokens(c)
	isRemote, node, nodeID, reg := s.remoteView(), s.activeNode(), s.activeNodeID(), s.activeRegistry()
	if isRemote && s.nodes.remoteModelSource == "" {
		s.nodes.remoteModelSource = s.effectiveDownloadSource()
	}
	host := ui.Column(c.Key("models-page-host-" + nodeID)).FillWidth().Gap(t.Space.Rel.Section)
	pending := ui.Local(host, "pending-delete", func() pendingAssetDelete { return pendingAssetDelete{} })
	host.Children(func() {
		collapseReveal(c, "models-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(c, node) })
		s.renderActiveDownloadsCard(c, downloadsScopeModels)
		s.renderActiveEngineInstallsBanner(c)
		s.libraryModelsTab(c, isRemote, node, reg, pending)
	})
	s.assetDeleteDialog(c, pending)
	s.renderActiveLibraryDrawers(c)
}

func (s *viewState) enginesPageView(c *ui.Context) {
	t := tokens(c)
	isRemote, node, nodeID, reg := s.remoteView(), s.activeNode(), s.activeNodeID(), s.activeRegistry()
	host := ui.Column(c.Key("engines-page-host-" + nodeID)).FillWidth().Gap(t.Space.Rel.Section)
	pending := ui.Local(host, "pending-delete", func() pendingAssetDelete { return pendingAssetDelete{} })
	cleanupPending := ui.Local(host, "pending-engine-cleanup", func() pendingEngineCleanup { return pendingEngineCleanup{} })
	expandedGroups := ui.Local(host, "expanded-engine-groups", func() map[string]bool { return map[string]bool{} })
	wizardOpen := ui.Local(host, "local-engine-wizard-open", func() bool { return false })
	if !isRemote && s.wizardOpenRequested {
		*wizardOpen, s.wizardOpenRequested = true, false
	}
	host.Children(func() {
		collapseReveal(c, "engines-remote-offline-"+nodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(c, node) })
		s.renderActiveDownloadsCard(c, downloadsScopeAll)
		s.libraryEnginesTab(c, enginesTabState{
			isRemote: isRemote, node: node, reg: reg,
			pending: pending, cleanupPending: cleanupPending, expandedGroups: *expandedGroups, wizardOpen: wizardOpen,
		})
	})
	s.assetDeleteDialog(c, pending)
	s.engineCleanupDialog(c, cleanupPending)
	s.renderActiveLibraryDrawers(c)
}

func (s *viewState) libraryRemoteOfflineStrip(c *ui.Context, node core.NodeSnapshot) {
	t, nodeID := tokens(c), node.Record.NodeID
	checking, scale := s.nodeChecking(nodeID), stateScale(c, stateWarning)
	applyNeutralNoticeStrip(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight), scale, false).Children(func() {
		components.Icon(c, remixicon.Clock).Size(15, 15).Shrink(0).TextColor(semanticAccentColor(c, scale)).Role(ui.RoleNone)
		ui.Text(c, tr(c, "nodes.lib.offline_strip")).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(200)
		refreshIconButton(c, tr(c, "nodes.action.check"), checking).Disabled(checking || s.busy).OnClick(func() { s.checkNode(nodeID) })
	})
}
