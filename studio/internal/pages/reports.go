package pages

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) reportsView() {
	switch {
	case s.nodes.compareOpen:
		s.reportCompareView()
		return
	case s.speed != nil && s.speed.opened != nil:
		s.speedResultView()
		return
	case s.openedReport != nil:
		s.reportView()
		return
	}
	if s.reportsTab < reportsTabList || s.reportsTab > reportsTabSweeps {
		s.reportsTab = reportsTabList
	}
	t := design.TokensOf()
	ui.Column().Key("reports-tabs").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group)).Children(func() {
		s.pageUnderlineTabs(&s.reportsTab, tr("reports.tab.reports"), tr("common.context_speed"), tr("sweep.tab"))
		design.TabPanel("reports", s.reportsTab, t.Space.Rel.Group, func() {
			switch s.reportsTab {
			case reportsTabSpeed:
				s.speedReportsTabView()
			case reportsTabSweeps:
				s.sweepsReportsTabView()
			default:
				s.reportsTableView()
			}
		})
	})
	s.reportSourcesDialog()
	s.reportComparePicker()
}

func (s *viewState) speedReportsTabView() {
	if s.speed == nil || len(s.speed.history) == 0 {
		emptyGuideCard(emptyGuideOptions{
			Icon: remixicon.Gauge, Title: tr("common.context_speed"),
			Description: tr("reports.speed.empty_description"), Surface: emptyCard,
		})
		return
	}
	s.speedHistoryView()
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

func (s *viewState) reportComparePicker() {
	c := ui.Current()
	studioDialog(&s.nodes.comparePickerOpen, design.DialogOptions{Label: tr("nodes.compare.title")}, func(panel ui.Element) {
		panel.Key("report-compare-picker").Style(style.Width(c.Theme().Space(140)), style.MaxWidth(style.Percent(92)))
		compareBlocked := s.nodes.compareLeftRef == "" || s.nodes.compareRightRef == "" || s.nodes.compareLeftRef == s.nodes.compareRightRef
		design.DialogScrollScaffold("report-compare-picker-scroll",
			func() {
				heading(tr("nodes.compare.title"), 2)
			},
			func() {
				s.reportRefSelect("compare-left-select", tr("nodes.compare.left"), &s.nodes.compareLeftRef, s.nodes.compareRightRef)
				s.reportRefSelect("compare-right-select", tr("nodes.compare.right"), &s.nodes.compareRightRef, s.nodes.compareLeftRef)
			},
			func() {
				button(tr("common.cancel")).OnClick(func() {
					s.nodes.comparePickerOpen = false
					notifyActiveView()
				})
				design.WithDisabledTooltip(pick(compareBlocked, tr("nodes.compare.same_report_disabled"), ""), func() ui.Element {
					return primaryButton(tr("nodes.compare.run")).Disabled(compareBlocked).OnClick(func() {
						s.loadReportComparison()
						notifyActiveView()
					})
				})
			},
		)
	})
}

func (s *viewState) reportRefSelect(key, label string, selected *string, excludeRef string) {
	reports := s.reportSummaries()
	opts := make([]design.NativeSelectOption[string], 0, len(reports))
	for _, report := range reports {
		ref := report.ReportRef
		opts = append(opts, design.NativeSelectOption[string]{
			Value: ref, Label: s.comparisonReportNameFor(ref),
			Disabled: excludeRef != "" && ref == excludeRef && ref != *selected,
		})
	}
	studioSelectField(studioSelectFieldSpec[string]{Key: key, Name: label, Selected: selected, Options: opts})
}

func unifiedReportNodeName(report core.UnifiedReportSummary) string {
	nodeName := strings.TrimSpace(report.NodeName)
	if !report.IsRemote && (nodeName == "" || nodeName == core.LocalNodeID) {
		return tr("nodes.role.local")
	}
	return nodeName
}

func (s *viewState) comparisonReportNameFor(reference string) string {
	for _, report := range s.reportSummaries() {
		if report.ReportRef == reference {
			return unifiedReportNodeName(report) + " · " + reportHeadingFor(report.ReportSummary)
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
