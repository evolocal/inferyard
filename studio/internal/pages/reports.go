package pages

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	reportsTabList = iota
	reportsTabSpeed
	reportsTabSweeps
)

type reportsListUIState struct {
	query, sourceFilter string
	sweepMapCache       reportSweepMapCache
}

func (s *viewState) reportsView(c *ui.Context) {
	switch {
	case s.nodes.compareOpen:
		s.reportCompareView(c)
		return
	case s.speed != nil && s.speed.opened != nil:
		s.speedResultView(c)
		return
	case s.openedReport != nil:
		s.reportView(c)
		return
	}
	if s.reportsTab < reportsTabList || s.reportsTab > reportsTabSweeps {
		s.reportsTab = reportsTabList
	}
	t := tokens(c)
	ui.Column(c.Key("reports-tabs")).FillWidth().Gap(t.Space.Rel.Group).Children(func() {
		s.pageUnderlineTabs(c, &s.reportsTab, tr(c, "reports.tab.reports"), tr(c, "common.context_speed"), tr(c, "sweep.tab"))
		tabPanel(c, "reports", s.reportsTab, t.Space.Rel.Group, func() {
			switch s.reportsTab {
			case reportsTabSpeed:
				s.speedReportsTabView(c)
			case reportsTabSweeps:
				s.sweepsReportsTabView(c)
			default:
				s.reportsTableView(c)
			}
		})
	})
	s.reportSourcesDialog(c)
	s.reportComparePicker(c)
}

func (s *viewState) speedReportsTabView(c *ui.Context) {
	if s.speed == nil || len(s.speed.history) == 0 {
		emptyGuideCard(c, emptyGuideOptions{
			Icon: remixicon.Gauge, Title: tr(c, "common.context_speed"),
			Description: tr(c, "reports.speed.empty_description"), Surface: emptyCard,
		})
		return
	}
	s.speedHistoryView(c)
}

func historySourceTitle(r core.RunSummary) string {
	return strings.Join(appendNonEmpty([]string{displayValue(historyModel(r))}, core.ReportEngineDisplay(core.ReportEngine{BinaryPath: r.Engine, Family: r.EngineFamily})), " · ")
}

func historySourceMeta(r core.RunSummary) string {
	parts := []string{historyBundleDisplay(r), runScore(r)}
	if started := historyStarted(r); started != "" && started != "—" {
		parts = append(parts, started)
	} else if ts := shortRunIDTime(r.RunId); ts != "" {
		parts = append(parts, ts)
	}
	return strings.Join(parts, " · ")
}

func (s *viewState) matchReportRunAssets(ref string, run core.ReportRun) (nodeID, modelName, engineName string, ok bool) {
	targetNode := core.LocalNodeID
	if nID, _, isRemote := remoteReportReferenceParts(ref); isRemote {
		targetNode = nID
	}
	reg := s.registry
	if targetNode != core.LocalNodeID {
		node, found := s.findNode(targetNode)
		if !found || !node.Online {
			return "", "", "", false
		}
		reg = core.ProjectNodeRegistry(node)
	}
	wantModel := strings.TrimSpace(run.Model)
	if wantModel == "" {
		return "", "", "", false
	}
	wantNorm, matchedModel := normalizeMatchToken(wantModel), ""
	for _, m := range reg.Models {
		if m.Available && (strings.EqualFold(m.Name, wantModel) || strings.EqualFold(modelLabel(m), wantModel) || (wantNorm != "" && normalizeMatchToken(m.Name) == wantNorm)) {
			matchedModel = m.Name
			break
		}
	}
	if matchedModel == "" {
		return "", "", "", false
	}
	wantEngine, wantFamily, wantBin := strings.TrimSpace(core.ReportEngineDisplay(run.Profile.Engine)), strings.TrimSpace(emptyText(run.Profile.Engine.Family)), strings.TrimSpace(emptyText(run.Profile.Engine.BinaryPath))
	matchedEngine := ""
	for _, eng := range reg.Engines {
		if (wantBin != "" && cleanMatchPath(eng.Path) == cleanMatchPath(wantBin)) || (wantEngine != "" && strings.EqualFold(eng.Name, wantEngine)) {
			matchedEngine = eng.Name
			break
		}
		if matchedEngine == "" && wantFamily != "" && strings.EqualFold(eng.Family, wantFamily) {
			matchedEngine = eng.Name
		}
	}
	if matchedEngine == "" && len(reg.Engines) > 0 {
		matchedEngine = reg.Engines[0].Name
	}
	if matchedEngine == "" {
		return "", "", "", false
	}
	return targetNode, matchedModel, matchedEngine, true
}

func (s *viewState) canRunReportRun(ref string, run core.ReportRun) bool {
	_, _, _, ok := s.matchReportRunAssets(ref, run)
	return ok
}

func (s *viewState) openServiceParamsFromReportRun(ref string, run core.ReportRun) {
	nodeID, modelName, engineName, ok := s.matchReportRunAssets(ref, run)
	if !ok {
		return
	}
	if nodeID != "" && nodeID != s.activeNodeID() {
		s.selectViewNode(nodeID)
	}
	ctxSize := int64(8192)
	if run.ContextSize != nil && *run.ContextSize > 0 {
		ctxSize = *run.ContextSize
	}
	s.navigateTo("services", "")
	s.openServiceParamsDrawerForPreset(core.ServicePreset{Model: modelName, Engine: engineName, ContextSize: ctxSize})
}

func (s *viewState) unifiedReportTableRowWithSweep(c *ui.Context, report core.UnifiedReportSummary, multiSource bool, sweepID string, layout reportTableLayout) {
	modelHint := ""
	if !report.Unreadable {
		modelHint = s.modelIconHint(reportHeadingFor(c, report.ReportSummary))
		if len(report.RunSummaries) > 0 {
			modelHint += " " + s.modelIconHint(reportText(report.RunSummaries[0].Model))
		}
	}
	exclusivity := pick(report.IsRemote, report.Exclusivity, s.reportExclusivity(report.ReportId))
	cardKey := "unified-report-" + report.ReportRef
	renderReportTableRow(c, reportTableRowSpec{
		report: report.ReportSummary, rowKey: cardKey, modelHint: modelHint, exclusivity: exclusivity,
		sweepID: sweepID, showSource: report.IsRemote || multiSource, isRemote: report.IsRemote,
		sourceName: unifiedReportNodeName(c, report), sourceOnline: report.SourceOnline, verifiedFromRaw: report.VerifiedFromRaw,
		extraActions: func() {
			if sweepID != "" {
				outlineIconButton(c, remixicon.SlidersHorizontal, tr(c, "sweep.history.open_batch")).AlignSelf(ui.Center).
					Label(trf(c, "reports.list.open_batch_aria", "id", report.ReportId)).OnClick(func() { s.openSweepFromReports(sweepID, "") })
			}
			if !report.IsRemote || !report.SourceOnline {
				return
			}
			outlineIconButton(c, remixicon.Play, tr(c, "nodes.reports.resume")).AlignSelf(ui.Center).Disabled(s.busy || !report.CanResume).OnClick(func() { s.runRemoteReport(report, "resume") })
			outlineIconButton(c, remixicon.RotateCw, tr(c, "nodes.reports.rerun")).AlignSelf(ui.Center).Disabled(s.busy || !report.CanRerun).OnClick(func() { s.runRemoteReport(report, "rerun") })
		},
		open: func() { s.openReport(report.ReportRef) }, openRun: func(runIdx int) { s.openReportAtRun(report.ReportRef, runIdx) },
		expanded:       s.expandedReportCards[cardKey],
		toggleExpanded: func() { setMap(&s.expandedReportCards, cardKey, !s.expandedReportCards[cardKey]) },
	}, layout)
}

func (s *viewState) runRemoteReport(report core.UnifiedReportSummary, action string) {
	nodeID, reportID, ok := remoteReportReferenceParts(report.ReportRef)
	if !ok || s.busy {
		return
	}
	run := func(ctx context.Context) ([]core.RunTask, *core.ApiError) {
		if action == "resume" {
			if s.nodes.resumeRemoteFn != nil {
				return s.nodes.resumeRemoteFn(ctx, nodeID, reportID)
			}
			return s.service.ResumeRemoteReport(ctx, nodeID, reportID)
		}
		if s.nodes.rerunRemoteFn != nil {
			return s.nodes.rerunRemoteFn(ctx, nodeID, reportID)
		}
		return s.service.RerunRemoteReport(ctx, nodeID, reportID)
	}
	s.workAs("remote-report-"+action, func() (string, *core.ApiError) {
		if _, err := run(s.nodeContext()); err != nil {
			return "", err
		}
		return l10n.TR(pick(action == "resume", "nodes.reports.resumed", "nodes.reports.rerunning")), nil
	})
}

func (s *viewState) openReportComparePicker() {
	reports := s.reportSummaries()
	if len(reports) < 2 {
		return
	}
	hasRef := func(ref string) bool {
		return slices.ContainsFunc(reports, func(r core.UnifiedReportSummary) bool { return r.ReportRef == ref })
	}
	if !hasRef(s.nodes.compareLeftRef) {
		s.nodes.compareLeftRef = reports[0].ReportRef
	}
	if !hasRef(s.nodes.compareRightRef) || s.nodes.compareRightRef == s.nodes.compareLeftRef {
		s.nodes.compareRightRef = ""
		for _, report := range reports {
			if report.ReportRef != s.nodes.compareLeftRef {
				s.nodes.compareRightRef = report.ReportRef
				break
			}
		}
	}
	s.nodes.comparePickerOpen = true
}

func (s *viewState) reportComparePicker(c *ui.Context) {
	studioDialog(c.Key("report-compare-picker"), &s.nodes.comparePickerOpen, components.DialogOptions{Label: tr(c, "nodes.compare.title")}, func(panel ui.Element) {
		panel.Width(c.Theme().Space(140)).MaxWidthPercent(92)
		compareBlocked := s.nodes.compareLeftRef == "" || s.nodes.compareRightRef == "" || s.nodes.compareLeftRef == s.nodes.compareRightRef
		design.DialogScrollScaffold(c, "report-compare-picker-scroll",
			func() {
				heading(c, tr(c, "nodes.compare.title"), 2)
			},
			func() {
				s.reportRefSelect(c, "compare-left-select", tr(c, "nodes.compare.left"), &s.nodes.compareLeftRef, s.nodes.compareRightRef)
				s.reportRefSelect(c, "compare-right-select", tr(c, "nodes.compare.right"), &s.nodes.compareRightRef, s.nodes.compareLeftRef)
			},
			func() {
				button(c, tr(c, "common.cancel")).OnClick(func() { s.nodes.comparePickerOpen = false })
				withDisabledTooltip(c, pick(compareBlocked, tr(c, "nodes.compare.same_report_disabled"), ""), func() ui.Element {
					return primaryButton(c, tr(c, "nodes.compare.run")).Disabled(compareBlocked).OnClick(s.loadReportComparison)
				})
			},
		)
	})
}

func (s *viewState) reportRefSelect(c *ui.Context, key, label string, selected *string, excludeRef string) {
	reports := s.reportSummaries()
	opts := make([]components.NativeSelectOption[string], 0, len(reports))
	for _, report := range reports {
		ref := report.ReportRef
		opts = append(opts, components.NativeSelectOption[string]{
			Value: ref, Label: s.comparisonReportNameFor(c, ref),
			Disabled: excludeRef != "" && ref == excludeRef && ref != *selected,
		})
	}
	studioSelectField(c, studioSelectFieldSpec[string]{Key: key, Name: label, Selected: selected, Options: opts})
}

func unifiedReportNodeName(c *ui.Context, report core.UnifiedReportSummary) string {
	nodeName := strings.TrimSpace(report.NodeName)
	if !report.IsRemote && (nodeName == "" || nodeName == core.LocalNodeID) {
		return tr(c, "nodes.role.local")
	}
	return nodeName
}

func (s *viewState) comparisonReportNameFor(c *ui.Context, reference string) string {
	for _, report := range s.reportSummaries() {
		if report.ReportRef == reference {
			return unifiedReportNodeName(c, report) + " · " + reportHeadingFor(c, report.ReportSummary)
		}
	}
	return reference
}

func (s *viewState) remoteNodeDisplayName(nodeID string) string {
	for _, node := range s.nodes.snapshots {
		if node.Record.NodeID == nodeID {
			return nodeDisplayName(node)
		}
	}
	return cmp.Or(nodeID, "")
}
