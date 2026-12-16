package pages

import (
	"cmp"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type sweepUniqueIndex struct {
	values    map[string]string
	ambiguous map[string]bool
}

func (idx *sweepUniqueIndex) add(key, sweepID string) {
	if key == "" || sweepID == "" || idx.ambiguous[key] {
		return
	}
	if prev, ok := idx.values[key]; ok && prev != sweepID {
		delete(idx.values, key)
		setMap(&idx.ambiguous, key, true)
		return
	}
	setMap(&idx.values, key, sweepID)
}

func (idx sweepUniqueIndex) get(key string) string {
	return pick(key == "" || idx.ambiguous[key], "", idx.values[key])
}

type sweepItemDisplay struct {
	order  int
	model  string
	engine string
	family string
}

type sweepRunLookup struct {
	partial                                             bool
	byPath, byRunID, byTaskID, byReportPath, byReportID sweepUniqueIndex
	displayByTaskID, displayByPath, displayByRunID      map[string]sweepItemDisplay
}

func normalizeReportLookupKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "remote://") {
		return trimmed
	}
	return cleanMatchPath(trimmed)
}

func (s *viewState) buildSweepRunLookup() sweepRunLookup {
	return s.buildSweepRunLookupForNode(s.activeNodeID())
}

func (s *viewState) buildSweepRunLookupForNode(nodeID string) sweepRunLookup {
	targetNode := cmp.Or(strings.TrimSpace(nodeID), core.LocalNodeID)
	fp := s.currentSweepFingerprint()
	if !s.sweepLookupCache.valid || s.sweepLookupCache.fp != fp {
		s.sweepLookupCache = sweepLookupCache{valid: true, fp: fp, byNode: make(map[string]sweepRunLookup, 2)}
	} else if cached, ok := s.sweepLookupCache.byNode[targetNode]; ok {
		return cached
	}
	lookup := sweepRunLookup{partial: s.sweepsPartial || s.sweepsError != nil}
	itemOrder := 0
	for _, rec := range s.sweeps {
		if rec.ID == "" || cmp.Or(strings.TrimSpace(rec.NodeID), core.LocalNodeID) != targetNode {
			continue
		}
		for _, it := range rec.Items {
			itemOrder++
			runPath := cleanMatchPath(it.RunPath)
			runID := strings.TrimSpace(it.RunID)
			taskID := strings.TrimSpace(it.TaskID)
			lookup.byPath.add(runPath, rec.ID)
			for _, p := range it.PriorRunPaths {
				lookup.byPath.add(cleanMatchPath(p), rec.ID)
			}
			lookup.byRunID.add(runID, rec.ID)
			for _, rid := range it.PriorRunIDs {
				lookup.byRunID.add(strings.TrimSpace(rid), rec.ID)
			}
			lookup.byTaskID.add(taskID, rec.ID)
			for _, tid := range it.PriorTaskIDs {
				lookup.byTaskID.add(strings.TrimSpace(tid), rec.ID)
			}
			if taskID != "" || runPath != "" || runID != "" {
				disp := sweepItemDisplay{
					order:  itemOrder,
					model:  strings.TrimSpace(it.Request.Model),
					engine: strings.TrimSpace(it.Request.Engine),
					family: cmp.Or(it.Family, rec.Family),
				}
				if taskID != "" {
					if _, exists := lookup.displayByTaskID[taskID]; !exists {
						setMap(&lookup.displayByTaskID, taskID, disp)
					}
				}
				if runPath != "" {
					if _, exists := lookup.displayByPath[runPath]; !exists {
						setMap(&lookup.displayByPath, runPath, disp)
					}
				}
				if runID != "" {
					if _, exists := lookup.displayByRunID[runID]; !exists {
						setMap(&lookup.displayByRunID, runID, disp)
					}
				}
			}
			repKey := normalizeReportLookupKey(it.ReportPath)
			lookup.byReportPath.add(repKey, rec.ID)
			if repKey != "" && !strings.HasPrefix(repKey, "remote://") {
				if base := filepath.Base(repKey); base != "" && base != "." && base != "/" {
					lookup.byReportID.add(base, rec.ID)
				}
			}
		}
	}
	s.sweepLookupCache.byNode[targetNode] = lookup
	return lookup
}

func (l sweepRunLookup) sweepAttributionForRun(r core.RunSummary) (string, bool) {
	if id := l.byPath.get(cleanMatchPath(r.Path)); id != "" {
		return id, false
	}
	if l.partial {
		return "", false
	}
	if rid := strings.TrimSpace(r.RunId); rid != "" && l.byRunID.ambiguous[rid] {
		return "", true
	}
	return l.byRunID.get(strings.TrimSpace(r.RunId)), false
}

func (l sweepRunLookup) sweepIDForRun(r core.RunSummary) string {
	id, _ := l.sweepAttributionForRun(r)
	return id
}

func (l sweepRunLookup) sweepIDForTask(task core.RunTask) string {
	if id := l.byPath.get(cleanMatchPath(emptyText(task.RunPath))); id != "" {
		return id
	}
	if !l.partial {
		if id := l.byRunID.get(strings.TrimSpace(emptyText(task.RunId))); id != "" {
			return id
		}
	}
	return l.byTaskID.get(strings.TrimSpace(task.TaskId))
}

func (l sweepRunLookup) sweepIDForReport(rep core.ReportSummary) string {
	runCount := max(len(rep.RunIds), len(rep.RunPaths), len(rep.RunSummaries))
	if runCount <= 1 {
		if id := l.byReportPath.get(normalizeReportLookupKey(rep.Path)); id != "" {
			return id
		}
		if !l.partial {
			if id := l.byReportID.get(strings.TrimSpace(rep.ReportId)); id != "" {
				return id
			}
		}
	}
	if runCount == 0 {
		return ""
	}
	matched := ""
	for i := range runCount {
		id := ""
		if i < len(rep.RunPaths) {
			id = l.byPath.get(cleanMatchPath(emptyText(rep.RunPaths[i])))
		}
		if id == "" && !l.partial && i < len(rep.RunIds) {
			id = l.byRunID.get(strings.TrimSpace(rep.RunIds[i]))
		}
		if id == "" && !l.partial && i < len(rep.RunSummaries) {
			id = l.byRunID.get(strings.TrimSpace(rep.RunSummaries[i].RunID))
		}
		if id == "" || (matched != "" && matched != id) {
			return ""
		}
		matched = id
	}
	return matched
}

func (l sweepRunLookup) sweepIDForUnifiedReport(urep core.UnifiedReportSummary) string {
	if id := l.byReportPath.get(normalizeReportLookupKey(urep.ReportRef)); id != "" {
		return id
	}
	if urep.IsRemote && len(urep.RemoteRunPaths) > 0 {
		rep := urep.ReportSummary
		hasPath := false
		for _, rp := range rep.RunPaths {
			if strings.TrimSpace(emptyText(rp)) != "" {
				hasPath = true
				break
			}
		}
		if !hasPath {
			rep.RunPaths = make([]*string, len(urep.RemoteRunPaths))
			for i := range urep.RemoteRunPaths {
				p := urep.RemoteRunPaths[i]
				rep.RunPaths[i] = &p
			}
			return l.sweepIDForReport(rep)
		}
	}
	return l.sweepIDForReport(urep.ReportSummary)
}

func (l sweepRunLookup) enrichTaskForDisplay(task core.RunTask) core.RunTask {
	if strings.TrimSpace(task.ModelName) != "" && strings.TrimSpace(task.EngineName) != "" {
		return task
	}
	var best sweepItemDisplay
	found := false
	consider := func(m map[string]sweepItemDisplay, key string) {
		if key == "" || len(m) == 0 {
			return
		}
		if d, ok := m[key]; ok && (!found || d.order < best.order) {
			best, found = d, true
		}
	}
	consider(l.displayByTaskID, strings.TrimSpace(task.TaskId))
	consider(l.displayByPath, cleanMatchPath(emptyText(task.RunPath)))
	consider(l.displayByRunID, strings.TrimSpace(emptyText(task.RunId)))
	if !found {
		return task
	}
	task.ModelName = cmp.Or(strings.TrimSpace(task.ModelName), best.model)
	task.EngineName = cmp.Or(strings.TrimSpace(task.EngineName), best.engine)
	task.EngineFamily = cmp.Or(strings.TrimSpace(task.EngineFamily), best.family)
	return task
}

func (s *viewState) enrichTaskForDisplay(task core.RunTask) core.RunTask {
	if strings.TrimSpace(task.ModelName) != "" && strings.TrimSpace(task.EngineName) != "" {
		return task
	}
	return s.buildSweepRunLookup().enrichTaskForDisplay(task)
}

func (s *viewState) sweepAttributionForRun(r core.RunSummary) (string, bool) {
	return s.buildSweepRunLookup().sweepAttributionForRun(r)
}
func (s *viewState) findSweepIDForRun(r core.RunSummary) string {
	return s.buildSweepRunLookup().sweepIDForRun(r)
}
func (s *viewState) findSweepIDForTask(task core.RunTask) string {
	return s.buildSweepRunLookup().sweepIDForTask(task)
}
func (s *viewState) findSweepIDForReport(rep core.ReportSummary) string {
	return s.buildSweepRunLookup().sweepIDForReport(rep)
}
func (s *viewState) findSweepIDForUnifiedReport(urep core.UnifiedReportSummary) string {
	return s.buildSweepRunLookupForNode(urep.NodeID).sweepIDForUnifiedReport(urep)
}

func (s *viewState) openSweepFromHistory(sweepID string, returnToHistory bool) {
	if strings.TrimSpace(sweepID) == "" {
		return
	}
	s.historyDetailPath = ""
	s.openSweep(sweepID)
	r := s.sweepResultUI()
	r.returnToHistory, r.returnToReports, r.returnReportRef, r.returnReportRun = returnToHistory, false, "", 0
}

func sweepHistoryBadgeClicked(c *ui.Context, key string) bool {
	t, scale, label := tokens(c), stateScale(c, stateInfo), tr(c, "sweep.history.badge")
	btn := ui.ButtonBase(c).Key(key).Label(label).Shrink(0).AlignSelf(ui.Center).AlignItems(ui.Center).Justify(ui.Center).
		Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).Radius(t.Radius.Full).Background(t.Color.Surface).Border(1, scale.Border)
	if btn.Hovered() {
		btn.Background(t.Color.SurfaceHover)
	}
	btn.Children(func() {
		ui.Text(c, label).FontSize(c.Theme().Rem(.86)).FontFeatures("tnum").TextColor(scale.Fg).SingleLine()
	})
	enter := btn.Shortcut(0, ui.KeyEnter)
	return btn.Clicked() || enter
}

func (s *viewState) renderHistoryMetadataFooter(c *ui.Context) {
	resultsRoot := cmp.Or(strings.TrimSpace(emptyText(s.history.ResultsRoot)), strings.TrimSpace(emptyText(s.settings.Effective.ResultsRoot)))
	scannedAt, t := strings.TrimSpace(formatTimestamp(s.history.ScannedAt)), tokens(c)
	hWrap(c.Key("history-metadata-footer"), t.Space.Rel.Tight, func() {
		if resultsRoot == "" && scannedAt == "" {
			return
		}
		if resultsRoot != "" {
			disp := trf(c, "dashboard.history.results_root", "path", resultsRoot)
			pathTxt := tertiaryCaption(c, disp).MinWidth(0).MaxWidth(460).SingleLine().TruncateMiddle().Selectable()
			studioTooltipIfTruncated(c, pathTxt, disp, resultsRoot, t.Type.Caption, false)
		}
		if resultsRoot != "" && scannedAt != "" {
			tertiaryCaption(c, "·").Shrink(0).SingleLine()
		}
		if scannedAt != "" {
			mutedNum(c, trf(c, "dashboard.history.meta_scanned", "time", scannedAt)).SingleLine()
		}
	}).MinHeight(captionLineHeight(c)).Transition(sizeHeightTransition(c))
}

func (s *viewState) renderRecentHistoryRunRowWithLookup(c *ui.Context, r core.RunSummary, lookup sweepRunLookup) {
	loc := contextLocale(c)
	modelTitle := historyModel(r)
	title := modelTitle
	if b := strings.TrimSpace(emptyText(r.Bundle)); b != "" {
		title += " · " + b
	}
	subParts := []string{runScore(r)}
	if started := historyStarted(r); started != "—" {
		subParts = append(subParts, started)
	}
	runPath, sweepID, openedSweep := r.Path, lookup.sweepIDForRun(r), false
	compactListRowCard(c, "bench-recent-run-"+runPath, func(iconR float32) listRowOptions {
		return listRowOptions{
			Selected:       s.historyDetailPath != "" && s.historyDetailPath == runPath,
			Leading:        func() { modelIconBox(c, s.modelIconHint(modelTitle), 32, iconR) },
			Title:          title,
			Subtitle:       strings.Join(subParts, " · "),
			MiddleTruncate: true,
			Trailing: func() {
				if sweepID != "" && sweepHistoryBadgeClicked(c, "bench-recent-sweep-"+runPath) {
					openedSweep = true
					s.openSweepFromHistory(sweepID, false)
				}
				if s.canResumeHistoryRun(r) {
					smBadge(c, tr(c, "dashboard.history.badge_resumable"), stateWarning, badgeSoft)
				}
				smBadge(c, stateLabelFor(loc, r.Status), historyStatusKind(r.Status), badgeDot)
			},
			OnClick: func() {
				if !openedSweep && s.openedSweepID() == "" {
					s.openHistoryRunDetail(runPath)
				}
			},
		}
	}, nil)
}

func (s *viewState) renderRecentReportRowWithLookup(c *ui.Context, rep core.ReportSummary, lookup sweepRunLookup) {
	t, sweepID, openedSweep := tokens(c), lookup.sweepIDForReport(rep), false
	compactListRowCard(c, "bench-recent-rep-"+rep.ReportId, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading: func() {
				ui.Box(c).Size(32, 32).Radius(iconR).Shrink(0).AlignSelf(ui.Center).
					Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					components.Icon(c, remixicon.FileText).Size(16, 16).TextColor(t.Color.FgSecondary)
				})
			},
			Title:          reportHeadingFor(c, rep),
			Subtitle:       reportSubheadingFor(c, rep),
			MiddleTruncate: true,
			Trailing: func() {
				if sweepID != "" && sweepHistoryBadgeClicked(c, "bench-recent-rep-sweep-"+rep.ReportId) {
					openedSweep = true
					s.openSweepFromHistory(sweepID, false)
				}
				if !rep.Unreadable {
					exclusivityBadge(c, s.reportExclusivity(rep.ReportId))
				}
				smBadge(c, tr(c, "common.report"), stateSuccess, badgeSoft)
			},
			OnClick: func() {
				if !openedSweep && s.openedSweepID() == "" {
					s.openReport(rep.ReportId)
				}
			},
		}
	}, nil)
}
