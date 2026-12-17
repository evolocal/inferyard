package pages

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type sweepResultState struct {
	openedID                string
	returnToHistory         bool
	returnToReports         bool
	returnReportsTab        int
	returnReportRef         string
	returnReportRun         int
	loadError               *core.ApiError
	table, table2           pageTableState
	staleIDs                map[string]bool
	staleCache              map[string]sweepStaleCacheEntry
	expandedCmd             map[int]bool
	expandedLog             map[int]bool
	dismissedAutoExpand     map[sweepTableKind]bool
	recommendCmdExpanded    bool
	revealItemIndex         int
	saveItemIndex           int
	saveInputFocus          ui.Element
	saveNameDraft           string
	saveConfirmOverwrite    bool
	saveError               string
	continueConfirmID       string
	continueConfirmServices []string
	continuingID            string
	continueCancel          context.CancelFunc
	cancellingID            string
}

func (s *viewState) sweepResultUI() *sweepResultState {
	if s.sweepResult == nil {
		s.sweepResult = &sweepResultState{
			expandedCmd: map[int]bool{}, expandedLog: map[int]bool{}, revealItemIndex: -1, saveItemIndex: -1,
		}
	}
	if s.sweepResult.expandedCmd == nil {
		s.sweepResult.expandedCmd = map[int]bool{}
	}
	if s.sweepResult.expandedLog == nil {
		s.sweepResult.expandedLog = map[int]bool{}
	}
	return s.sweepResult
}

func (s *viewState) openedSweepID() string {
	if s.sweepResult == nil {
		return ""
	}
	return s.sweepResult.openedID
}

func (r *sweepResultState) clearReturn() {
	r.returnToHistory, r.returnToReports, r.returnReportsTab, r.returnReportRef, r.returnReportRun = false, false, 0, "", 0
}

func (r *sweepResultState) clearSave() {
	r.saveItemIndex, r.saveNameDraft, r.saveConfirmOverwrite, r.saveError = -1, "", false, ""
}

func (s *viewState) setRequestedSweepID(id string) {
	s.detailMu.Lock()
	s.requestedSweepID = id
	s.detailMu.Unlock()
}

func (s *viewState) openSweep(id string) {
	if id = strings.TrimSpace(id); id == "" {
		return
	}
	r := s.sweepResultUI()
	if r.openedID != id {
		r.openedID, r.loadError = id, nil
		s.setRequestedSweepID(id)
		r.clearReturn()
		r.clearSave()
		r.table, r.table2 = pageTableState{}, pageTableState{}
		r.expandedCmd, r.expandedLog = map[int]bool{}, map[int]bool{}
		r.dismissedAutoExpand, r.recommendCmdExpanded, r.revealItemIndex = nil, false, -1
		if r.continueConfirmID != id {
			r.continueConfirmID, r.continueConfirmServices = "", nil
		}
	}
	s.selected, s.benchFlowOpen, s.benchmarksTab = "benchmarks", false, benchmarksTabTasks
	if s.service != nil {
		_, wasCached := s.findSweepRecord(id)
		if rec, apiErr := s.service.LoadSweep(id); apiErr == nil {
			r.loadError = nil
			setMap(&r.staleIDs, id, s.cachedSweepHardwareStale(r, rec))
			s.upsertSweepRecord(rec)
		} else {
			r.loadError = apiErr
			s.removeSweepRecord(id)
			if wasCached || (apiErr != nil && apiErr.Code != "not_found") {
				s.sweepsPartial = true
			}
		}
	}
}

func (s *viewState) removeSweepRecord(id string) {
	s.sweeps = slices.DeleteFunc(s.sweeps, func(rec core.SweepRecord) bool { return rec.ID == id })
	s.markSweepsChanged()
}

func (s *viewState) openSweepReport(sweepID, reportPath string) {
	if reportPath != "" {
		s.openReport(reportPath)
		s.reportReturnSweepID = sweepID
	}
}

func (s *viewState) openSweepFromReports(sweepID, returnReportRef string) {
	id, ref := strings.TrimSpace(sweepID), strings.TrimSpace(returnReportRef)
	if id == "" {
		return
	}
	if s.openedReport != nil && ref != "" && s.reportReturnSweepID == id {
		s.reportReturnSweepID = ""
		s.closeOpenedReport()
		s.openSweep(id)
		return
	}
	prevTab, prevRun := s.reportsTab, 0
	if s.openedReport != nil && s.openedReport.reference == ref {
		prevRun = s.openedReport.run
	}
	s.reportDialogOpen, s.nodes.compareOpen, s.nodes.comparePickerOpen = false, false, false
	s.historyDetailPath, s.reportReturnSweepID = "", ""
	s.closeOpenedReport()
	s.openSweep(id)
	r := s.sweepResultUI()
	r.returnToHistory, r.returnToReports, r.returnReportsTab, r.returnReportRef, r.returnReportRun = false, true, prevTab, ref, prevRun
}

func (s *viewState) closeSweep() {
	if s.sweepResult == nil {
		return
	}
	r := s.sweepResult
	returnToReports, returnReportsTab, returnReportRef, returnReportRun := r.returnToReports, r.returnReportsTab, r.returnReportRef, r.returnReportRun
	if r.returnToHistory {
		s.benchmarksTab = benchmarksTabHistory
	}
	r.clearReturn()
	r.clearSave()
	r.openedID, r.loadError, s.historyDetailPath = "", nil, ""
	s.setRequestedSweepID("")
	if returnToReports {
		s.reportsTab = returnReportsTab
		if returnReportRef != "" {
			s.openReportAtRun(returnReportRef, returnReportRun)
		} else {
			s.selected = "reports"
		}
	}
}

func (s *viewState) upsertSweepRecord(rec core.SweepRecord) {
	if rec.ID == "" {
		return
	}
	for i := range s.sweeps {
		if s.sweeps[i].ID == rec.ID {
			s.sweeps[i] = rec
			s.markSweepsChanged()
			return
		}
	}
	s.sweeps = append(s.sweeps, rec)
	created := func(r core.SweepRecord) time.Time { t, _ := time.Parse(time.RFC3339Nano, r.CreatedAt); return t }
	sort.SliceStable(s.sweeps, func(i, j int) bool { return created(s.sweeps[i]).After(created(s.sweeps[j])) })
	s.markSweepsChanged()
}

func (s *viewState) findSweepRecord(id string) (core.SweepRecord, bool) {
	for _, rec := range s.sweeps {
		if rec.ID == id {
			return rec, true
		}
	}
	return core.SweepRecord{}, false
}

func sweepShortID(id string) string {
	id = strings.TrimSpace(id)
	return pick(len(id) > 8, id[:min(8, len(id))], id)
}

func sweepDefaultPresetName(sweepID string) string {
	short := sweepShortID(sweepID)
	return pick(short == "", "best-config", "best-"+short)
}

func sweepNodeEqual(a, b string) bool {
	return cmp.Or(strings.TrimSpace(a), core.LocalNodeID) == cmp.Or(strings.TrimSpace(b), core.LocalNodeID)
}

func (s *viewState) sweepPresetExists(nodeID, model, engine, name string) bool {
	target := strings.TrimSpace(name)
	if target == "" {
		return false
	}
	presets := s.lookupServicePresets(model, engine)
	if s.service != nil {
		presets = s.service.RecentNodeServices(cmp.Or(strings.TrimSpace(nodeID), core.LocalNodeID))
	}
	for _, p := range presets {
		if p.Model == model && p.Engine == engine && strings.TrimSpace(p.PresetName) == target && sweepNodeEqual(p.NodeID, nodeID) {
			return true
		}
	}
	return false
}

func buildSweepServicePreset(rec core.SweepRecord, it core.SweepItem, name string) (core.ServicePreset, string) {
	if it.Status != core.SweepItemDone {
		return core.ServicePreset{}, l10n.TR("sweep.preset.err_not_done")
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return core.ServicePreset{}, l10n.TR("sweep.preset.err_empty")
	}
	nodeID := cmp.Or(strings.TrimSpace(rec.NodeID), core.LocalNodeID)
	cleanedExtra, cleanOK := core.SanitizeExtraArgs(it.Request.ExtraArgs)
	forbiddenExtra := pick(sweepNodeEqual(nodeID, core.LocalNodeID), core.HasForbiddenStandaloneExtraArgs(cleanedExtra), core.HasForbiddenRemoteExtraArgs(cleanedExtra))
	if !cleanOK || forbiddenExtra {
		return core.ServicePreset{}, l10n.TR("sweep.preset.err_forbidden_args")
	}
	family := cmp.Or(strings.TrimSpace(it.Family), strings.TrimSpace(rec.Family))
	formal := it.Request.Formal && (family == "" || family == "mlx-lm")
	if formal {
		cleanedExtra = preparation.StripFormalMLXStandaloneArgs(cleanedExtra)
	}
	return core.ServicePreset{
		NodeID: nodeID, PresetName: trimmed, Model: it.Request.Model, Engine: it.Request.Engine,
		ContextSize: it.Request.ContextSize, GPULayers: cloneIntPtrUI(it.Request.GPULayers),
		Threads: cloneIntPtrUI(it.Request.Threads), ExtraArgs: append([]string(nil), cleanedExtra...),
		Formal: formal,
	}, ""
}

func classifySavePresetError(err error) (needConfirm bool, errMsg string) {
	var apiErr *core.ApiError
	if errors.As(err, &apiErr) && apiErr != nil {
		if apiErr.Code == "conflict" && apiErr.Details["reason"] == "preset_exists" {
			return true, ""
		}
		return false, cmp.Or(apiErr.Message, human(apiErr.Code))
	}
	return false, l10n.TR("services.params.toast.save_failed")
}

func (s *viewState) saveSweepItemAsPreset(rec core.SweepRecord, it core.SweepItem, name string, overwriteConfirmed bool) (saved bool, needConfirm bool, errMsg string) {
	preset, validationErr := buildSweepServicePreset(rec, it, name)
	if validationErr != "" {
		return false, false, validationErr
	}
	if s.service == nil {
		if s.sweepPresetExists(preset.NodeID, preset.Model, preset.Engine, preset.PresetName) && !overwriteConfirmed {
			return false, true, ""
		}
		s.upsertRecentServiceLocal(preset)
		s.enqueueStatusToast(l10n.TR("services.params.toast.saved"))
		return true, false, ""
	}
	if err := s.service.SaveNodeServicePresetChecked(preset.NodeID, preset, overwriteConfirmed); err != nil {
		needConfirm, errMsg = classifySavePresetError(err)
		return false, needConfirm, errMsg
	}
	if sweepNodeEqual(preset.NodeID, core.LocalNodeID) {
		s.recentServices = s.service.RecentServices()
	} else {
		setMap(&s.nodes.recentServices, preset.NodeID, s.service.RecentNodeServices(preset.NodeID))
	}
	s.bumpServiceSnapshotSeq()
	s.enqueueStatusToast(l10n.TR("services.params.toast.saved"))
	return true, false, ""
}

func (s *viewState) cancelSweep(id string) {
	if id == "" || s.service == nil {
		return
	}
	r := s.sweepResultUI()
	r.cancellingID = id
	wasContinuing := r.continuingID == id && r.continueCancel != nil
	if wasContinuing {
		r.continueCancel()
	}
	run := func() {
		e := s.service.CancelSweep(id)
		if e != nil && e.Code == "not_found" && wasContinuing {
			e = nil
		}
		latest, loadErr := s.service.LoadSweep(id)
		s.updateView(func() {
			if r.cancellingID == id {
				r.cancellingID = ""
			}
			if loadErr == nil {
				s.upsertSweepRecord(latest)
			}
			if e != nil {
				s.failure = e
			}
		})
	}
	if s.win == nil && s.updateWindow == nil {
		run()
		return
	}
	go func() {
		run()
		s.refresh(true)
	}()
}

func (s *viewState) continueSweep(id string, stopRunning bool) {
	if id == "" || s.busy || s.service == nil {
		return
	}
	r := s.sweepResultUI()
	var confirmed []string
	if stopRunning && r.continueConfirmID == id {
		confirmed = slices.Clone(r.continueConfirmServices)
		r.continueConfirmID, r.continueConfirmServices = "", nil
	}
	baseCtx := s.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	continueCtx, cancel := context.WithCancel(baseCtx)
	r.continuingID, r.continueCancel = id, cancel
	s.work(func() (string, *core.ApiError) {
		defer func() {
			cancel()
			s.updateView(func() {
				if r.continuingID == id {
					r.continuingID, r.continueCancel = "", nil
				}
			})
		}()
		rec, e := s.service.ContinueSweep(continueCtx, id, stopRunning, confirmed...)
		if continueCtx.Err() != nil {
			return "", nil
		}
		if e != nil && e.Code == "conflict" && e.Details["reason"] == "sweep_services_running" {
			services, _ := e.Details["services"].([]string)
			s.updateView(func() {
				r.continueConfirmID, r.continueConfirmServices = id, slices.Clone(services)
				s.openSweep(id)
			})
			return "", nil
		}
		if e == nil {
			s.updateView(func() {
				r.continueConfirmID, r.continueConfirmServices = "", nil
				s.upsertSweepRecord(rec)
				s.openSweep(rec.ID)
			})
			return l10n.TR("sweep.toast.continued"), nil
		}
		return "", e
	})
}
