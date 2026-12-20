package pages

import (
	"inferyard/studio/internal/design"
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type pageHeaderSpec struct {
	title   string
	badges  func()
	actions func()
}

func (s *viewState) shellContentTitle(trailingMeta func()) {
	s.renderShellContentTitle(s.activePageHeader(), trailingMeta)
}

func (s *viewState) renderShellContentTitle(spec pageHeaderSpec, trailingMeta func()) {
	defer s.bindFrameViewState()()
	t := design.TokensOf()
	collapsed := s.shell != nil && !s.shell.LeftExpanded()
	sidePad := max(float32(0), t.Space.Inset.Page-t.Space.Inset.Surface)
	row := ui.Row().Key("content-title-bar").Lang(uiLang()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Padding(0, sidePad, 0, pick(collapsed, float32(0), sidePad)), style.Gap(t.Space.Rel.Tight))
	headerFallback := max(float32(280), s.shellContentAreaWidth()-sidePad-pick(collapsed, float32(0), sidePad))
	headerW := containerWidth(row, headerFallback)
	compactHeader := compactForWidth(headerW, 560)
	design.TooltipGroup(row, func() {
		ui.Row().Style(style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Overflow(style.Clip)).Children(func() {
			if collapsed {
				if label, onBack := s.activeBackAction(); label != "" && onBack != nil {
					ui.Box().Key("content-title-back").Style(style.NoShrink(true), collapseTransition()).Children(func() {
						s.shellLeftHeader()
					})
				}
			}
			ui.Row().Key("content-title-main").Style(style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), siblingPositionTransition()).Children(func() {
				if spec.title != "" {
					headerHeading(spec.title)
				}
				if spec.badges != nil {
					spec.badges()
				}
			})
		})
		ui.Row().Key("content-title-actions").Style(style.Grow(1), style.NoShrink(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			if trailingMeta != nil {
				ui.Row().Key("content-title-trailing-meta").Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), siblingPositionTransition()).Children(func() {
					trailingMeta()
				})
			}
			s.updateHeaderBadgeCompact(compactHeader, spec.actions != nil)
			if spec.actions != nil {
				spec.actions()
			}
		})
	})
}

func (s *viewState) chatOrServicesPageHeader() pageHeaderSpec {
	if !s.hasRunningChatTargets() {
		return s.servicesPageHeader()
	}
	return s.chatPageHeader()
}

func (s *viewState) activePageHeader() pageHeaderSpec {
	page := canonicalPageID(s.selected)
	if !s.loaded || (s.hydrating && (page == "benchmarks" || page == "reports")) {
		return pageHeaderSpec{title: s.loadingPageTitle()}
	}
	switch page {
	case "chat":
		return s.chatOrServicesPageHeader()
	case "services":
		return s.servicesPageHeader()
	case "models":
		return s.assetPageHeader("nav.models")
	case "engines":
		return s.assetPageHeader("nav.engines")
	case "benchmarks":
		return s.benchmarksPageHeader()
	case "reports":
		return s.reportsPageHeader()
	case "leaderboard":
		return s.leaderboardPageHeader()
	case "space":
		return s.spacePageHeader()
	case "settings":
		return pageHeaderSpec{title: tr("nav.settings")}
	default:
		return s.overviewPageHeader()
	}
}

func (s *viewState) loadingPageTitle() string {
	switch page := canonicalPageID(s.selected); page {
	case "benchmarks":
		return tr(pick(s.detailID != "", "shell.page.run_detail", "nav.benchmarks"))
	case "chat":
		return tr("chat.nav.label")
	case "space":
		return tr("community.space.title")
	case "settings":
		return tr("nav.settings")
	default:
		for _, n := range navigation {
			if n.id == page {
				return tr(n.labelKey)
			}
		}
		return tr("shell.loading.getting_started")
	}
}

func (s *viewState) remoteNodeHeaderBadges(node core.NodeSnapshot) func() {
	return func() {
		statusText, statusKind := s.nodeStatusBadge(node)
		tight := compactForWidth(max(float32(320), s.shellContentAreaWidth()), 540)
		nodeBadge := smBadge(s.nodeName(node), design.StateNeutral, badgeSoft)
		if tight {
			nodeBadge.Style(style.MaxWidth(120))
		}
		b := adaptiveStatusBadge(statusText, statusKind, badgeOptions{Size: design.SizeSM, Style: badgeDot}, tight)
		if !tight {
			b.Style(style.MinWidth(nodeStatusBadgeMinWidth()))
		}
	}
}

func (s *viewState) servicesPageHeader() pageHeaderSpec {
	isRemote, node := s.remoteView(), s.activeNode()
	spec := pageHeaderSpec{title: tr("nav.services")}
	if isRemote {
		spec.badges = s.remoteNodeHeaderBadges(node)
	}
	spec.actions = func() {
		canOpenLauncher, blockedTipKey := s.activeLauncherStatus()
		blockedTip := ""
		if blockedTipKey != "" {
			blockedTip = tr(blockedTipKey)
		}
		design.WithDisabledTooltip(blockedTip, func() ui.Element {
			return headerPrimaryCTAButton(remixicon.Plus, tr("common.action.start_model"), "").
				Disabled(!canOpenLauncher || (!isRemote && s.serveProbing) || s.busy)
		}).OnClick(func() {
			s.openServiceParamsDrawerForNew()
			s.notify()
		})
	}
	return spec
}

func (s *viewState) assetPageHeader(titleKey string) pageHeaderSpec {
	isRemote, node, reg := s.remoteView(), s.activeNode(), s.activeRegistry()
	spec := pageHeaderSpec{title: tr(titleKey)}
	if isRemote {
		spec.badges = s.remoteNodeHeaderBadges(node)
		spec.actions = func() {
			checking := s.nodeChecking(node.Record.NodeID)
			headerRefreshIconButton(tr("nodes.lib.rescan"), checking).Disabled(checking || s.busy).
				OnClick(func() {
					s.probeNodes(node.Record.NodeID, true)
					s.notify()
				})
			headerPlainIconButton(remixicon.Eye, tr("nodes.action.config")).
				OnClick(func() {
					s.openNodeConfig(node.Record.NodeID)
					s.notify()
				})
		}
		return spec
	}
	spec.actions = func() {
		headerRefreshIconButton(tr("models.action.rescan"), reg.Refreshing || s.refreshing).
			Disabled(s.busy || reg.Refreshing || s.refreshing).OnClick(func() {
			s.refreshAssetsAction()
			s.notify()
		})
		headerPlainIconButton(remixicon.Settings, tr("downloads.page.settings")).OnClick(func() {
			s.openGeneralSettings()
			s.notify()
		})
	}
	return spec
}

func (s *viewState) benchmarksPageHeader() pageHeaderSpec {
	if s.detailID != "" {
		return pageHeaderSpec{title: tr("shell.page.run_detail")}
	}
	if s.remoteView() {
		if s.benchFlowOpen {
			node := s.activeNode()
			isSpeed := s.speed != nil && s.speed.current != nil && s.speed.current.nodeID == node.Record.NodeID
			return pageHeaderSpec{title: tr(pick(isSpeed, "common.context_speed", "dashboard.title")), badges: s.remoteNodeHeaderBadges(node)}
		}
		if s.openedSweepID() != "" {
			return s.sweepResultPageHeader()
		}
		return s.benchmarksListPageHeader()
	}
	if s.newTaskPending {
		return pageHeaderSpec{title: s.localBenchFlowTitle()}
	}
	if !s.benchFlowOpen && s.openedSweepID() != "" {
		return s.sweepResultPageHeader()
	}
	if s.benchFlowOpen && !s.environmentMissing() {
		return pageHeaderSpec{
			title: s.localBenchFlowTitle(),
			actions: func() {
				headerPlainIconButton(remixicon.History, tr("reports.tab.history")).OnClick(func() {
					s.historyFromFlow, s.benchFlowOpen, s.benchmarksTab = true, false, benchmarksTabHistory
					s.notify()
				})
			},
		}
	}
	return s.benchmarksListPageHeader()
}

func (s *viewState) localBenchFlowTitle() string {
	return tr(pick(s.localSpeedCurrent() != nil, "common.context_speed", "dashboard.title"))
}

func (s *viewState) headerNewBenchmarkCTA(label string, onLocal, onRemote func()) {
	tip, onClick := s.benchmarkCreateAction(design.ContextLocale(), onLocal, onRemote)
	btn := design.WithDisabledTooltip(tip, func() ui.Element {
		return headerPrimaryCTAButton(remixicon.Plus, label, "").Disabled(tip != "")
	})
	if tip == "" && onClick != nil {
		btn.OnClick(func() {
			onClick()
			s.notify()
		})
	}
}

func (s *viewState) headerShareCardButton(enabled bool, build func() shareCardSpec) {
	ui.Box().Key("header-share-card-btn").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
		headerPlainIconButton(remixicon.Share, tr("share_card.action.export")).Disabled(!enabled).
			OnClick(func() {
				if enabled {
					s.openShareCard(build())
					s.notify()
				}
			})
	})
}

func (s *viewState) benchmarksListPageHeader() pageHeaderSpec {
	spec := pageHeaderSpec{title: tr("nav.benchmarks")}
	if s.remoteView() {
		spec.badges = s.remoteNodeHeaderBadges(s.activeNode())
	}
	spec.actions = func() {
		if s.hasActiveBenchmarkFlow() {
			ui.Row().Key("bench-open-flow-action").Style(style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Atomic), collapseTransition()).Children(func() {
				headerPlainIconButton(remixicon.Play, tr("benchmarks.action.open_flow")).OnClick(func() {
					s.benchFlowOpen, s.benchmarksTab = true, benchmarksTabTasks
					s.notify()
				})
				headerActionDivider()
			})
		}
		s.headerNewBenchmarkCTA(tr("benchmarks.action.new"), s.newBenchmark, s.openRemoteNewBenchmark)
	}
	return spec
}

func (s *viewState) sweepResultPageHeader() pageHeaderSpec {
	r := s.sweepResultUI()
	rec, ok := s.findSweepRecord(r.openedID)
	if r.loadError != nil || !ok {
		return pageHeaderSpec{title: tr("sweep.tab")}
	}
	return pageHeaderSpec{
		title: sweepRecordTitleFor(rec),
		badges: func() {
			tight := compactForWidth(max(float32(320), s.shellContentAreaWidth()), 540)
			if node, ok := s.findNode(rec.NodeID); ok && rec.NodeID != core.LocalNodeID {
				b := smBadge(s.nodeName(node), design.StateNeutral, badgeSoft)
				if tight {
					b.Style(style.MaxWidth(120))
				}
			}
			b := adaptiveStatusBadge(sweepStateLabelFor(rec.State), sweepStateKind(rec.State), badgeOptions{Size: design.SizeSM, Style: badgeDot}, tight)
			if !tight {
				b.Style(style.MinWidth(sweepStateBadgeMinWidth()))
			}
		},
		actions: func() {
			hasDoneItem := slices.ContainsFunc(rec.Items, func(it core.SweepItem) bool { return it.Status == core.SweepItemDone && it.Metrics != nil })
			s.headerShareCardButton(hasDoneItem, func() shareCardSpec { return buildSweepShareCard(design.ContextLocale(), rec) })
			switch {
			case rec.State == core.SweepStateRunning || r.continuingID == rec.ID:
				ui.Row().Key("sweep-header-cancel-action").Style(style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Atomic), collapseTransition()).Children(func() {
					headerActionDivider()
					headerDangerIconButton(remixicon.Square, tr("sweep.action.cancel")).Disabled(r.cancellingID == rec.ID).
						OnClick(func() {
							s.cancelSweep(rec.ID)
							s.notify()
						})
				})
			case rec.State == core.SweepStateInterrupted:
				ui.Row().Key("sweep-header-continue-action").Style(style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Atomic), collapseTransition()).Children(func() {
					headerActionDivider()
					headerPrimaryCTAButton(remixicon.Play, tr("sweep.action.continue"), "").
						Disabled(s.busy || s.activeSweepID() != "" || s.sweepContinueBlocked(rec)).
						OnClick(func() {
							s.continueSweep(rec.ID, false)
							s.notify()
						})
				})
			}
		},
	}
}

func (s *viewState) reportsComparePageHeader() pageHeaderSpec {
	return pageHeaderSpec{
		title: tr("nodes.compare.title"),
		actions: func() {
			cmpData := s.nodes.comparison
			s.headerShareCardButton(cmpData != nil && !s.nodes.compareLoading && s.nodes.compareErr == nil, func() shareCardSpec {
				return buildCompareShareCard(design.ContextLocale(), cmpData)
			})
			headerPlainIconButton(remixicon.Layers, tr("nodes.compare.action")).
				Disabled(s.nodes.compareLoading || len(s.reportSummaries()) < 2).OnClick(func() {
				s.openReportComparePicker()
				s.notify()
			})
		},
	}
}

func (s *viewState) reportsSpeedPageHeader(r *speedTask) pageHeaderSpec {
	return pageHeaderSpec{
		title: tr("speed.result.title"),
		actions: func() {
			s.headerShareCardButton(r.summary != nil || len(r.samples) > 0, func() shareCardSpec {
				return buildSpeedShareCard(design.ContextLocale(), r, s.shareCardHardwareForNode(r.nodeID))
			})
			headerPlainIconButton(remixicon.RotateCw, tr("speed.action.new_with_combo")).Disabled(s.busy).OnClick(func() {
				s.newSpeedTask(r)
				s.notify()
			})
		},
	}
}

func (s *viewState) openedReportPageHeader() pageHeaderSpec {
	report := s.openedReport
	ref := report.reference
	title := trf("reports.detail.title_with_id", "id", displayName(ref))
	loaded := !report.loading && report.failure == nil && report.index != nil && len(report.index.Runs) > 0
	if loaded {
		title = reportModel(report.index.Runs[report.run])
	}
	sweepID := s.findSweepIDForOpenedReport()
	return pageHeaderSpec{
		title: title,
		actions: func() {
			s.headerShareCardButton(loaded, func() shareCardSpec {
				nodeID := core.LocalNodeID
				if remoteNodeID, _, isRemote := remoteReportReferenceParts(ref); isRemote {
					nodeID = remoteNodeID
				}
				return buildBatchReportShareCard(design.ContextLocale(), report.index.Runs, report.run, s.shareCardHardwareForNode(nodeID))
			})
			if sweepID != "" {
				ui.Box().Key("report-open-batch-action").Style(style.NoShrink(true), collapseTransition()).Children(func() {
					headerPlainIconButton(remixicon.SlidersHorizontal, tr("sweep.history.open_batch")).OnClick(func() {
						s.openSweepFromReports(sweepID, ref)
						s.notify()
					})
				})
			}
			var run core.ReportRun
			canRun := false
			if loaded {
				run = report.index.Runs[report.run]
				canRun = s.canRunReportRun(ref, run)
			}
			headerActionDivider()
			headerPrimaryCTAButton(remixicon.Play, tr("common.action.run_with_config"), "").Disabled(!canRun).OnClick(func() {
				if canRun {
					s.openServiceParamsFromReportRun(ref, run)
					s.notify()
				}
			})
		},
	}
}

func (s *viewState) reportsPageHeader() pageHeaderSpec {
	if s.nodes.compareOpen {
		return s.reportsComparePageHeader()
	}
	if s.speed != nil && s.speed.opened != nil {
		return s.reportsSpeedPageHeader(s.speed.opened)
	}
	if s.openedReport != nil {
		return s.openedReportPageHeader()
	}
	spec := pageHeaderSpec{title: tr("nav.reports")}
	switch s.reportsTab {
	case reportsTabList:
		spec.actions = func() {
			if len(s.sweeps) > 0 {
				ui.Row().Key("reports-view-batches-action").Style(style.Align(style.Center), collapseTransition()).Children(func() {
					headerPlainIconButton(remixicon.SlidersHorizontal, tr("reports.action.view_batches")).OnClick(func() {
						s.reportsTab = reportsTabSweeps
						s.notify()
					})
				})
			}
			headerPlainIconButton(remixicon.Layers, tr("nodes.compare.action")).Disabled(len(s.reportSummaries()) < 2).OnClick(func() {
				s.openReportComparePicker()
				s.notify()
			})
			headerActionDivider()
			headerPrimaryCTAButton(remixicon.Plus, tr("reports.dialog.create"), tr("reports.action.create_from_history")).
				OnClick(func() {
					s.reportDialogOpen, s.reportDiscardConfirm = true, false
					s.notify()
				})
		}
	case reportsTabSweeps:
		spec.actions = func() {
			headerRefreshIconButton(tr("dashboard.history.refresh"), s.refreshing).Disabled(s.busy).OnClick(func() {
				s.refreshAction()
				s.notify()
			})
			headerActionDivider()
			s.headerNewBenchmarkCTA(tr("sweep.action.start"), s.openNewSweepBenchmark, s.openNewSweepBenchmark)
		}
	}
	return spec
}
