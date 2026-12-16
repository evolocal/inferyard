package pages

import (
	"slices"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type pageHeaderSpec struct {
	title   string
	badges  func()
	actions func()
}

func (s *viewState) shellContentTitle(c *ui.Context, trailingMeta func(*ui.Context)) {
	s.renderShellContentTitle(c, s.activePageHeader(c), trailingMeta)
}

func (s *viewState) renderShellContentTitle(c *ui.Context, spec pageHeaderSpec, trailingMeta func(*ui.Context)) {
	t := tokens(c)
	collapsed := s.shell != nil && !s.shell.LeftExpanded()
	sidePad := max(float32(0), t.Space.Inset.Page-t.Space.Inset.Surface)
	row := ui.Row(c.Key("content-title-bar")).Lang(uiLang(c)).Fill().AlignItems(ui.Center).
		Padding(0, sidePad, 0, pick(collapsed, float32(0), sidePad)).Gap(t.Space.Rel.Tight)
	headerFallback := max(float32(280), s.shellContentAreaWidth(c)-sidePad-pick(collapsed, float32(0), sidePad))
	headerW := containerWidth(c, row, headerFallback)
	compactHeader := compactForWidth(c, headerW, 560)
	studioTooltipGroup(c, row, func() {
		ui.Row(c).Shrink(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Clip().Children(func() {
			if collapsed {
				if label, onBack := s.activeBackAction(c); label != "" && onBack != nil {
					ui.Box(c.Key("content-title-back")).Shrink(0).Transition(collapseTransition(c)).Children(func() {
						s.shellLeftHeader(c)
					})
				}
			}
			ui.Row(c.Key("content-title-main")).Shrink(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
				Transition(siblingPositionTransition(c)).Children(func() {
				if spec.title != "" {
					headerHeading(c, spec.title)
				}
				if spec.badges != nil {
					spec.badges()
				}
			})
		})
		ui.Row(c.Key("content-title-actions")).Grow(1).Shrink(0).AlignItems(ui.Center).Justify(ui.End).Gap(t.Space.Rel.Atomic).Children(func() {
			if trailingMeta != nil {
				ui.Row(c.Key("content-title-trailing-meta")).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
					Transition(siblingPositionTransition(c)).Children(func() {
					trailingMeta(c)
				})
			}
			s.updateHeaderBadgeCompact(c, compactHeader, spec.actions != nil)
			if spec.actions != nil {
				spec.actions()
			}
		})
	})
}

func (s *viewState) chatOrServicesPageHeader(c *ui.Context) pageHeaderSpec {
	if !s.hasRunningChatTargets() {
		return s.servicesPageHeader(c)
	}
	return s.chatPageHeader(c)
}

func (s *viewState) activePageHeader(c *ui.Context) pageHeaderSpec {
	page := canonicalPageID(s.selected)
	if !s.loaded || (s.hydrating && (page == "benchmarks" || page == "reports")) {
		return pageHeaderSpec{title: s.loadingPageTitle(c)}
	}
	switch page {
	case "chat":
		return s.chatOrServicesPageHeader(c)
	case "services":
		return s.servicesPageHeader(c)
	case "models":
		return s.assetPageHeader(c, "nav.models")
	case "engines":
		return s.assetPageHeader(c, "nav.engines")
	case "benchmarks":
		return s.benchmarksPageHeader(c)
	case "reports":
		return s.reportsPageHeader(c)
	case "leaderboard":
		return s.leaderboardPageHeader(c)
	case "space":
		return s.spacePageHeader(c)
	case "settings":
		return pageHeaderSpec{title: tr(c, "nav.settings")}
	default:
		return s.overviewPageHeader(c)
	}
}

func (s *viewState) loadingPageTitle(c *ui.Context) string {
	switch page := canonicalPageID(s.selected); page {
	case "benchmarks":
		return tr(c, pick(s.detailID != "", "shell.page.run_detail", "nav.benchmarks"))
	case "chat":
		return tr(c, "chat.nav.label")
	case "space":
		return tr(c, "community.space.title")
	case "settings":
		return tr(c, "nav.settings")
	default:
		for _, n := range navigation {
			if n.id == page {
				return tr(c, n.labelKey)
			}
		}
		return tr(c, "shell.loading.getting_started")
	}
}

func (s *viewState) remoteNodeHeaderBadges(c *ui.Context, node core.NodeSnapshot) func() {
	return func() {
		statusText, statusKind := s.nodeStatusBadge(c, node)
		tight := compactForWidth(c, max(float32(320), s.shellContentAreaWidth(c)), 540)
		nodeBadge := smBadge(c, s.nodeName(c, node), stateNeutral, badgeSoft)
		if tight {
			nodeBadge.MaxWidth(120)
		}
		b := adaptiveStatusBadge(c, statusText, statusKind, badgeOptions{Size: sizeSM, Style: badgeDot}, tight)
		if !tight {
			b.MinWidth(nodeStatusBadgeMinWidth(c))
		}
	}
}

func (s *viewState) servicesPageHeader(c *ui.Context) pageHeaderSpec {
	isRemote, node := s.remoteView(), s.activeNode()
	spec := pageHeaderSpec{title: tr(c, "nav.services")}
	if isRemote {
		spec.badges = s.remoteNodeHeaderBadges(c, node)
	}
	spec.actions = func() {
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

func (s *viewState) assetPageHeader(c *ui.Context, titleKey string) pageHeaderSpec {
	isRemote, node, reg := s.remoteView(), s.activeNode(), s.activeRegistry()
	spec := pageHeaderSpec{title: tr(c, titleKey)}
	if isRemote {
		spec.badges = s.remoteNodeHeaderBadges(c, node)
		spec.actions = func() {
			checking := s.nodeChecking(node.Record.NodeID)
			headerRefreshIconButton(c, tr(c, "nodes.lib.rescan"), checking).Disabled(checking || s.busy).
				OnClick(func() { s.probeNodes(node.Record.NodeID, true) })
			headerPlainIconButton(c, remixicon.Eye, tr(c, "nodes.action.config")).
				OnClick(func() { s.openNodeConfig(node.Record.NodeID) })
		}
		return spec
	}
	spec.actions = func() {
		headerRefreshIconButton(c, tr(c, "models.action.rescan"), reg.Refreshing || s.refreshing).
			Disabled(s.busy || reg.Refreshing || s.refreshing).OnClick(s.refreshAssetsAction)
		headerPlainIconButton(c, remixicon.Settings, tr(c, "downloads.page.settings")).OnClick(s.openGeneralSettings)
	}
	return spec
}

func (s *viewState) benchmarksPageHeader(c *ui.Context) pageHeaderSpec {
	if s.detailID != "" {
		return pageHeaderSpec{title: tr(c, "shell.page.run_detail")}
	}
	if s.remoteView() {
		if s.benchFlowOpen {
			node := s.activeNode()
			isSpeed := s.speed != nil && s.speed.current != nil && s.speed.current.nodeID == node.Record.NodeID
			return pageHeaderSpec{title: tr(c, pick(isSpeed, "common.context_speed", "dashboard.title")), badges: s.remoteNodeHeaderBadges(c, node)}
		}
		if s.openedSweepID() != "" {
			return s.sweepResultPageHeader(c)
		}
		return s.benchmarksListPageHeader(c)
	}
	if s.newTaskPending {
		return pageHeaderSpec{title: s.localBenchFlowTitle(c)}
	}
	if !s.benchFlowOpen && s.openedSweepID() != "" {
		return s.sweepResultPageHeader(c)
	}
	if s.benchFlowOpen && !s.environmentMissing() {
		return pageHeaderSpec{
			title: s.localBenchFlowTitle(c),
			actions: func() {
				headerPlainIconButton(c, remixicon.History, tr(c, "reports.tab.history")).OnClick(func() {
					s.historyFromFlow, s.benchFlowOpen, s.benchmarksTab = true, false, benchmarksTabHistory
				})
			},
		}
	}
	return s.benchmarksListPageHeader(c)
}

func (s *viewState) localBenchFlowTitle(c *ui.Context) string {
	return tr(c, pick(s.localSpeedCurrent() != nil, "common.context_speed", "dashboard.title"))
}

func (s *viewState) headerNewBenchmarkCTA(c *ui.Context, label string, onLocal, onRemote func()) {
	tip, onClick := s.benchmarkCreateAction(contextLocale(c), onLocal, onRemote)
	btn := withDisabledTooltip(c, tip, func() ui.Element {
		return headerPrimaryCTAButton(c, remixicon.Plus, label, "").Disabled(tip != "")
	})
	if tip == "" && onClick != nil {
		btn.OnClick(onClick)
	}
}

func (s *viewState) headerShareCardButton(c *ui.Context, enabled bool, build func() shareCardSpec) {
	ui.Box(c.Key("header-share-card-btn")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
		headerPlainIconButton(c, remixicon.Share, tr(c, "share_card.action.export")).Disabled(!enabled).
			OnClick(func() {
				if enabled {
					s.openShareCard(c, build())
				}
			})
	})
}

func (s *viewState) benchmarksListPageHeader(c *ui.Context) pageHeaderSpec {
	spec := pageHeaderSpec{title: tr(c, "nav.benchmarks")}
	if s.remoteView() {
		spec.badges = s.remoteNodeHeaderBadges(c, s.activeNode())
	}
	spec.actions = func() {
		if s.hasActiveBenchmarkFlow() {
			ui.Row(c.Key("bench-open-flow-action")).AlignItems(ui.Center).Gap(tokens(c).Space.Rel.Atomic).Transition(collapseTransition(c)).Children(func() {
				headerPlainIconButton(c, remixicon.Play, tr(c, "benchmarks.action.open_flow")).OnClick(func() {
					s.benchFlowOpen, s.benchmarksTab = true, benchmarksTabTasks
				})
				headerActionDivider(c)
			})
		}
		s.headerNewBenchmarkCTA(c, tr(c, "benchmarks.action.new"), s.newBenchmark, s.openRemoteNewBenchmark)
	}
	return spec
}

func (s *viewState) sweepResultPageHeader(c *ui.Context) pageHeaderSpec {
	r := s.sweepResultUI()
	rec, ok := s.findSweepRecord(r.openedID)
	if r.loadError != nil || !ok {
		return pageHeaderSpec{title: tr(c, "sweep.tab")}
	}
	return pageHeaderSpec{
		title: sweepRecordTitleFor(c, rec),
		badges: func() {
			tight := compactForWidth(c, max(float32(320), s.shellContentAreaWidth(c)), 540)
			if node, ok := s.findNode(rec.NodeID); ok && rec.NodeID != core.LocalNodeID {
				b := smBadge(c, s.nodeName(c, node), stateNeutral, badgeSoft)
				if tight {
					b.MaxWidth(120)
				}
			}
			b := adaptiveStatusBadge(c, sweepStateLabelFor(c, rec.State), sweepStateKind(rec.State), badgeOptions{Size: sizeSM, Style: badgeDot}, tight)
			if !tight {
				b.MinWidth(sweepStateBadgeMinWidth(c))
			}
		},
		actions: func() {
			hasDoneItem := slices.ContainsFunc(rec.Items, func(it core.SweepItem) bool { return it.Status == core.SweepItemDone && it.Metrics != nil })
			s.headerShareCardButton(c, hasDoneItem, func() shareCardSpec { return buildSweepShareCard(contextLocale(c), rec) })
			switch {
			case rec.State == core.SweepStateRunning || r.continuingID == rec.ID:
				ui.Row(c.Key("sweep-header-cancel-action")).AlignItems(ui.Center).Gap(tokens(c).Space.Rel.Atomic).
					Transition(collapseTransition(c)).Children(func() {
					headerActionDivider(c)
					headerDangerIconButton(c, remixicon.Square, tr(c, "sweep.action.cancel")).Disabled(r.cancellingID == rec.ID).
						OnClick(func() { s.cancelSweep(rec.ID) })
				})
			case rec.State == core.SweepStateInterrupted:
				ui.Row(c.Key("sweep-header-continue-action")).AlignItems(ui.Center).Gap(tokens(c).Space.Rel.Atomic).
					Transition(collapseTransition(c)).Children(func() {
					headerActionDivider(c)
					headerPrimaryCTAButton(c, remixicon.Play, tr(c, "sweep.action.continue"), "").
						Disabled(s.busy || s.activeSweepID() != "" || s.sweepContinueBlocked(rec)).
						OnClick(func() { s.continueSweep(rec.ID, false) })
				})
			}
		},
	}
}

func (s *viewState) reportsComparePageHeader(c *ui.Context) pageHeaderSpec {
	return pageHeaderSpec{
		title: tr(c, "nodes.compare.title"),
		actions: func() {
			cmpData := s.nodes.comparison
			s.headerShareCardButton(c, cmpData != nil && !s.nodes.compareLoading && s.nodes.compareErr == nil, func() shareCardSpec {
				return buildCompareShareCard(contextLocale(c), cmpData)
			})
			headerPlainIconButton(c, remixicon.Layers, tr(c, "nodes.compare.action")).
				Disabled(s.nodes.compareLoading || len(s.reportSummaries()) < 2).OnClick(s.openReportComparePicker)
		},
	}
}

func (s *viewState) reportsSpeedPageHeader(c *ui.Context, r *speedTask) pageHeaderSpec {
	return pageHeaderSpec{
		title: tr(c, "speed.result.title"),
		actions: func() {
			s.headerShareCardButton(c, r.summary != nil || len(r.samples) > 0, func() shareCardSpec {
				return buildSpeedShareCard(contextLocale(c), r, s.shareCardHardwareForNode(r.nodeID))
			})
			headerPlainIconButton(c, remixicon.RotateCw, tr(c, "speed.action.new_with_combo")).Disabled(s.busy).OnClick(func() { s.newSpeedTask(r) })
		},
	}
}

func (s *viewState) openedReportPageHeader(c *ui.Context) pageHeaderSpec {
	report := s.openedReport
	ref := report.reference
	title := trf(c, "reports.detail.title_with_id", "id", displayName(ref))
	loaded := !report.loading && report.failure == nil && report.index != nil && len(report.index.Runs) > 0
	if loaded {
		title = reportModel(report.index.Runs[report.run])
	}
	sweepID := s.findSweepIDForOpenedReport()
	return pageHeaderSpec{
		title: title,
		actions: func() {
			s.headerShareCardButton(c, loaded, func() shareCardSpec {
				nodeID := core.LocalNodeID
				if remoteNodeID, _, isRemote := remoteReportReferenceParts(ref); isRemote {
					nodeID = remoteNodeID
				}
				return buildBatchReportShareCard(contextLocale(c), report.index.Runs, report.run, s.shareCardHardwareForNode(nodeID))
			})
			if sweepID != "" {
				ui.Box(c.Key("report-open-batch-action")).Shrink(0).Transition(collapseTransition(c)).Children(func() {
					headerPlainIconButton(c, remixicon.SlidersHorizontal, tr(c, "sweep.history.open_batch")).OnClick(func() { s.openSweepFromReports(sweepID, ref) })
				})
			}
			var run core.ReportRun
			canRun := false
			if loaded {
				run = report.index.Runs[report.run]
				canRun = s.canRunReportRun(ref, run)
			}
			headerActionDivider(c)
			if headerPrimaryCTAButton(c, remixicon.Play, tr(c, "common.action.run_with_config"), "").Disabled(!canRun).Clicked() && canRun {
				s.openServiceParamsFromReportRun(ref, run)
			}
		},
	}
}

func (s *viewState) reportsPageHeader(c *ui.Context) pageHeaderSpec {
	if s.nodes.compareOpen {
		return s.reportsComparePageHeader(c)
	}
	if s.speed != nil && s.speed.opened != nil {
		return s.reportsSpeedPageHeader(c, s.speed.opened)
	}
	if s.openedReport != nil {
		return s.openedReportPageHeader(c)
	}
	spec := pageHeaderSpec{title: tr(c, "nav.reports")}
	switch s.reportsTab {
	case reportsTabList:
		spec.actions = func() {
			if len(s.sweeps) > 0 {
				ui.Row(c.Key("reports-view-batches-action")).AlignItems(ui.Center).Transition(collapseTransition(c)).Children(func() {
					headerPlainIconButton(c, remixicon.SlidersHorizontal, tr(c, "reports.action.view_batches")).OnClick(func() { s.reportsTab = reportsTabSweeps })
				})
			}
			headerPlainIconButton(c, remixicon.Layers, tr(c, "nodes.compare.action")).Disabled(len(s.reportSummaries()) < 2).OnClick(s.openReportComparePicker)
			headerActionDivider(c)
			headerPrimaryCTAButton(c, remixicon.Plus, tr(c, "reports.dialog.create"), tr(c, "reports.action.create_from_history")).
				OnClick(func() { s.reportDialogOpen, s.reportDiscardConfirm = true, false })
		}
	case reportsTabSweeps:
		spec.actions = func() {
			headerRefreshIconButton(c, tr(c, "dashboard.history.refresh"), s.refreshing).Disabled(s.busy).OnClick(s.refreshAction)
			headerActionDivider(c)
			s.headerNewBenchmarkCTA(c, tr(c, "sweep.action.start"), s.openNewSweepBenchmark, s.openNewSweepBenchmark)
		}
	}
	return spec
}
