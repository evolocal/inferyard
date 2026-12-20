package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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
		addReport := func(raw string) {
			repKey := normalizeReportLookupKey(raw)
			lookup.byReportPath.add(repKey, rec.ID)
			if repKey != "" && !strings.HasPrefix(repKey, "remote://") {
				if base := filepath.Base(repKey); base != "" && base != "." && base != "/" {
					lookup.byReportID.add(base, rec.ID)
				}
			}
		}
		for _, it := range rec.Items {
			itemOrder++
			runPath, smokeRunPath := cleanMatchPath(it.RunPath), cleanMatchPath(it.SmokeRunPath)
			runID, smokeRunID := strings.TrimSpace(it.RunID), strings.TrimSpace(it.SmokeRunID)
			taskID, smokeTaskID := strings.TrimSpace(it.TaskID), strings.TrimSpace(it.SmokeTaskID)
			lookup.byPath.add(runPath, rec.ID)
			lookup.byPath.add(smokeRunPath, rec.ID)
			for _, p := range it.PriorRunPaths {
				lookup.byPath.add(cleanMatchPath(p), rec.ID)
			}
			lookup.byRunID.add(runID, rec.ID)
			lookup.byRunID.add(smokeRunID, rec.ID)
			for _, rid := range it.PriorRunIDs {
				lookup.byRunID.add(strings.TrimSpace(rid), rec.ID)
			}
			lookup.byTaskID.add(taskID, rec.ID)
			lookup.byTaskID.add(smokeTaskID, rec.ID)
			for _, tid := range it.PriorTaskIDs {
				lookup.byTaskID.add(strings.TrimSpace(tid), rec.ID)
			}
			if taskID != "" || smokeTaskID != "" || runPath != "" || smokeRunPath != "" || runID != "" || smokeRunID != "" {
				disp := sweepItemDisplay{
					order:  itemOrder,
					model:  strings.TrimSpace(it.Request.Model),
					engine: strings.TrimSpace(it.Request.Engine),
					family: cmp.Or(it.Family, rec.Family),
				}
				addDisplay := func(dst *map[string]sweepItemDisplay, k string) {
					if k != "" {
						if _, exists := (*dst)[k]; !exists {
							setMap(dst, k, disp)
						}
					}
				}
				addDisplay(&lookup.displayByTaskID, taskID)
				addDisplay(&lookup.displayByTaskID, smokeTaskID)
				addDisplay(&lookup.displayByPath, runPath)
				addDisplay(&lookup.displayByPath, smokeRunPath)
				addDisplay(&lookup.displayByRunID, runID)
				addDisplay(&lookup.displayByRunID, smokeRunID)
			}
			addReport(it.ReportPath)
			addReport(it.SmokeReportPath)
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

type sweepBadgeClickKey struct{ key string }

func sweepHistoryBadge(key string, onClick func()) ui.Element {
	t, scale, label := design.TokensOf(), design.StateScale(design.StateInfo), tr("sweep.history.badge")
	btn := ui.ButtonBase().Key(key).Label(label).Style(
		style.NoShrink(true),
		style.AlignSelf(style.Center),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
		style.Radius(t.Radius.Full),
		style.Background(t.Color.Surface),
		style.Hover(style.Background(t.Color.SurfaceHover)),
		style.BorderWidth(1),
		style.BorderColor(scale.Border),
	)
	btn.Children(func() {
		ui.Text(label).Style(style.FontSize(currentTheme().Rem(.86)), style.FontFeatures("tnum"), style.TextColor(scale.Fg), style.SingleLine(true))
	})
	if onClick != nil {
		btn.OnClick(onClick).OnShortcut(0, ui.KeyEnter, onClick)
	}
	return btn
}

func sweepHistoryBadgeClicked(key string) bool {
	pending := pageWindowState(sweepBadgeClickKey{key: key}, func() bool { return false })
	clicked := false
	if pending != nil && *pending {
		*pending = false
		clicked = true
	}
	sweepHistoryBadge(key, func() {
		if pending != nil {
			*pending = true
		}
		notifyActiveView()
	})
	return clicked
}

func (s *viewState) renderHistoryMetadataFooter() {
	resultsRoot := cmp.Or(strings.TrimSpace(emptyText(s.history.ResultsRoot)), strings.TrimSpace(emptyText(s.settings.Effective.ResultsRoot)))
	scannedAt, t := strings.TrimSpace(formatTimestamp(s.history.ScannedAt)), design.TokensOf()
	hWrap(t.Space.Rel.Tight, func() {
		if resultsRoot == "" && scannedAt == "" {
			return
		}
		if resultsRoot != "" {
			disp := trf("dashboard.history.results_root", "path", resultsRoot)
			pathTxt := tertiaryCaption(disp).Style(style.MinWidth(0), style.MaxWidth(460), style.SingleLine(true)).TruncateMiddle().Selectable()
			design.TooltipIfTruncated(pathTxt, disp, resultsRoot, t.Type.Caption, false)
		}
		if resultsRoot != "" && scannedAt != "" {
			tertiaryCaption("·").Style(style.NoShrink(true), style.SingleLine(true))
		}
		if scannedAt != "" {
			mutedNum(trf("dashboard.history.meta_scanned", "time", scannedAt)).Style(style.SingleLine(true))
		}
	}).Style(style.MinHeight(captionLineHeight()), sizeHeightTransition())
}

func (s *viewState) renderRecentHistoryRunRowWithLookup(r core.RunSummary, lookup sweepRunLookup) {
	loc := design.ContextLocale()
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
	compactListRowCard("bench-recent-run-"+runPath, func(iconR float32) listRowOptions {
		return listRowOptions{
			Selected:       s.historyDetailPath != "" && s.historyDetailPath == runPath,
			Leading:        func() { modelIconBox(s.modelIconHint(modelTitle), 32, iconR) },
			Title:          title,
			Subtitle:       strings.Join(subParts, " · "),
			MiddleTruncate: true,
			Trailing: func() {
				if sweepID != "" {
					sweepHistoryBadge("bench-recent-sweep-"+runPath, func() {
						openedSweep = true
						s.openSweepFromHistory(sweepID, false)
						s.notify()
					})
				}
				if s.canResumeHistoryRun(r) {
					smBadge(tr("dashboard.history.badge_resumable"), design.StateWarning, badgeSoft)
				}
				smBadge(stateLabelFor(loc, r.Status), historyStatusKind(r.Status), badgeDot)
			},
			OnClick: func() {
				if !openedSweep && s.openedSweepID() == "" {
					s.openHistoryRunDetail(runPath)
					s.notify()
				}
			},
		}
	}, nil)
}

func (s *viewState) renderRecentReportRowWithLookup(rep core.ReportSummary, lookup sweepRunLookup) {
	t, sweepID, openedSweep := design.TokensOf(), lookup.sweepIDForReport(rep), false
	compactListRowCard("bench-recent-rep-"+rep.ReportId, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading: func() {
				ui.Box().Style(style.Width(32), style.Height(32), style.Radius(iconR), style.NoShrink(true), style.AlignSelf(style.Center), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					design.Icon(remixicon.FileText).Style(style.Width(16), style.Height(16), style.TextColor(t.Color.FgSecondary))
				})
			},
			Title:          reportHeadingFor(rep),
			Subtitle:       reportSubheadingFor(rep),
			MiddleTruncate: true,
			Trailing: func() {
				if sweepID != "" {
					sweepHistoryBadge("bench-recent-rep-sweep-"+rep.ReportId, func() {
						openedSweep = true
						s.openSweepFromHistory(sweepID, false)
						s.notify()
					})
				}
				if !rep.Unreadable {
					exclusivityBadge(s.reportExclusivity(rep.ReportId))
				}
				smBadge(tr("common.report"), design.StateSuccess, badgeSoft)
			},
			OnClick: func() {
				if !openedSweep && s.openedSweepID() == "" {
					s.openReport(rep.ReportId)
					s.notify()
				}
			},
		}
	}, nil)
}
