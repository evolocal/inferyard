package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"slices"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type downloadCompletionMode uint8

const (
	completionNone downloadCompletionMode = iota
	completionGoBenchmark
	completionDownloadModels
	completionViewInstalled
)

type downloadCompletionAction struct {
	mode          downloadCompletionMode
	cardLabelKey  string
	notifLabelKey string
	onClick       func()
}

type taskSelectionKind uint8

const (
	taskSelectionKindEngine taskSelectionKind = iota
	taskSelectionKindModel
)

type pendingTaskBenchmarkSelection struct {
	task          core.DownloadTask
	kind          taskSelectionKind
	initialEngine string
	initialModel  string
}

func (s *viewState) downloadCompletionActionFor(task core.DownloadTask) downloadCompletionAction {
	if task.Kind == "engine_update" {
		return downloadCompletionAction{}
	}
	if core.IsEngineDownloadKind(task.Kind) {
		eng, registered := s.resolveLocalEngineForTask(task)
		ineligible := registered && s.eligibility(eng.Name).State == core.EngineCheckIneligible
		hasBundledModel := task.Kind == "polystrata" && strings.TrimSpace(emptyText(task.ModelConfigPath)) != ""
		hasCompat := !ineligible && (hasBundledModel || len(s.localCompatibleModelsForEngine(eng)) > 0)
		if hasCompat {
			return downloadCompletionAction{
				mode:          completionGoBenchmark,
				cardLabelKey:  "downloads.polystrata.go_benchmark",
				notifLabelKey: "notif.action.go_benchmark",
				onClick:       func() { s.openLocalBenchmarkForTask(task, taskSelectionKindEngine) },
			}
		}
		return downloadCompletionAction{
			mode:          completionDownloadModels,
			cardLabelKey:  "downloads.action.download_compatible_models",
			notifLabelKey: "downloads.action.download_compatible_models",
			onClick:       func() { s.browseCompatibleModelsForEngineTask(task) },
		}
	}
	model, _ := s.resolveLocalModelForTask(task)
	if _, ok := s.resolveLocalCompatibleEngineForModelTask(task, model); ok {
		return downloadCompletionAction{
			mode:          completionGoBenchmark,
			cardLabelKey:  "downloads.polystrata.go_benchmark",
			notifLabelKey: "notif.action.go_benchmark",
			onClick:       func() { s.openLocalBenchmarkForTask(task, taskSelectionKindModel) },
		}
	}
	return downloadCompletionAction{
		mode:          completionViewInstalled,
		cardLabelKey:  "downloads.action.view_installed",
		notifLabelKey: "downloads.action.view_installed",
		onClick: func() {
			run := func() {
				s.switchToLocalNode()
				s.browseInstalledModels("all", "")
			}
			if !s.guardLeaveSettings("models", run) {
				run()
			}
		},
	}
}

func (s *viewState) browseCompatibleModelsForEngineTask(task core.DownloadTask) {
	run := func() {
		s.switchToLocalNode()
		eng, registered := s.resolveLocalEngineForTask(task)
		family := s.engineCatalogFamilyFor(eng, true)
		engName := ""
		if registered {
			engName = eng.Name
		} else if s.service != nil {
			go s.refresh(true)
		}
		s.browseModels(family, engName)
	}
	if !s.guardLeaveSettings("models", run) {
		run()
	}
}

func (s *viewState) renderDownloadCompletionAction(task core.DownloadTask) {
	act := s.downloadCompletionActionFor(task)
	if act.mode == completionNone || act.cardLabelKey == "" || act.onClick == nil {
		return
	}
	button(tr(act.cardLabelKey)).Disabled(s.busy).OnClick(func() {
		act.onClick()
		s.notify()
	})
}

func downloadCompletionSlotWidth(taskKind string) float32 {
	if taskKind == "engine_update" {
		return 0
	}
	w := measuredMDButtonWidth(tr("downloads.polystrata.go_benchmark"))
	if core.IsEngineDownloadKind(taskKind) {
		return max(w, measuredMDButtonWidth(tr("downloads.action.download_compatible_models")))
	}
	return max(w, measuredMDButtonWidth(tr("downloads.action.view_installed")))
}

func (s *viewState) pushDownloadDoneNotification(key string, task core.DownloadTask) {
	act := s.downloadCompletionActionFor(task)
	if act.mode == completionNone {
		return
	}
	isEngine := core.IsEngineDownloadKind(task.Kind)
	var title, body string
	if task.Kind == "polystrata" {
		label := cmp.Or(strings.TrimSpace(task.DisplayName), "PolyStrata")
		title = l10n.TR("desktop.notif.download.polystrata.done.title")
		if act.mode == completionGoBenchmark {
			body = l10n.TRf("notif.download.polystrata.done.body", "label", label)
		} else {
			body = l10n.TRf("notif.download.engine_done_need_models.body", "target", label)
		}
	} else {
		kindLabel := l10n.TR(pick(isEngine, "common.engine", "common.model"))
		name := cmp.Or(strings.TrimSpace(task.DisplayName), strings.TrimSpace(task.OutName))
		target := kindLabel
		if name != "" {
			target = l10n.TRf("desktop.notif.download.target", "kind", kindLabel, "name", name)
		}
		title = l10n.TRf("desktop.notif.download.done.title", "kind", kindLabel)
		switch act.mode {
		case completionDownloadModels:
			body = l10n.TRf("notif.download.engine_done_need_models.body", "target", target)
		case completionViewInstalled:
			body = l10n.TRf("notif.download.model_done_installed.body", "target", target)
		default:
			body = l10n.TRf("notif.download.done.body", "target", target)
		}
	}
	s.pushActionNotification(key, title, body, design.StateSuccess, false, l10n.TR(act.notifLabelKey), act.onClick)
}

func (s *viewState) resetLocalStandardBenchmarkState() {
	if s.roundWorkActive() || s.running() != nil {
		return
	}
	s.clearBenchmark()
	if s.speed != nil {
		s.speed.current, s.speed.opened, s.speed.selected, s.speed.sweep = nil, nil, false, false
		s.speed.typeTab, s.speed.typeTabSeen = 0, 0
	}
	s.task.stage, s.focusedRun, s.resumeSource, s.failure = "prepare_candidate", "", nil, nil
	s.detailMu.Lock()
	s.requestedDetail = ""
	s.detailMu.Unlock()
}

func (s *viewState) openLocalBenchmarkForTask(task core.DownloadTask, selKind taskSelectionKind) {
	run := func() {
		s.clearModelsReturn()
		s.switchToLocalNode()
		if s.roundWorkActive() || s.running() != nil {
			s.benchFlowOpen = true
			s.benchmarksTab = benchmarksTabTasks
			s.navigateToNow("benchmarks", "")
			return
		}
		s.resetLocalStandardBenchmarkState()
		_, done := s.applyTaskBenchmarkSelection(task, selKind)
		s.recordCandidateSelection()
		if !done {
			s.skipAutoModelAdopt = true
			s.pendingTaskSelection = &pendingTaskBenchmarkSelection{
				task: task, kind: selKind, initialEngine: s.engine, initialModel: s.model,
			}
			if s.service != nil {
				go s.refresh(true)
			}
		} else {
			s.skipAutoModelAdopt = false
			s.pendingTaskSelection = nil
		}
		s.benchFlowOpen = true
		s.benchmarksTab = benchmarksTabTasks
		s.navigateToNow("benchmarks", "")
	}
	if !s.guardLeaveSettings("benchmarks", run) {
		run()
	}
}

func (s *viewState) applyPendingTaskBenchmarkSelection(prevEngineName, prevModelName, prevEnginePath, prevModelPath string) bool {
	pending := s.pendingTaskSelection
	if pending == nil || s.remoteView() || s.running() != nil {
		return false
	}
	if prevEngineName != pending.initialEngine || prevModelName != pending.initialModel {
		s.skipAutoModelAdopt = false
		s.pendingTaskSelection = nil
		return false
	}
	applied, done := s.applyTaskBenchmarkSelection(pending.task, pending.kind)
	if done {
		s.skipAutoModelAdopt = false
		s.pendingTaskSelection = nil
		if applied {
			s.recordCandidateSelection()
		}
		return applied
	}
	if !applied {
		s.reconcileSelectedEngine(prevEnginePath)
		s.reconcileSelectedModel(prevModelPath)
		if s.engine == "" {
			s.model = ""
		}
	}
	s.recordCandidateSelection()
	pending.initialEngine, pending.initialModel = s.engine, s.model
	return true
}

func (s *viewState) applyTaskBenchmarkSelection(task core.DownloadTask, selKind taskSelectionKind) (applied, done bool) {
	if s.running() != nil {
		return false, false
	}
	if selKind == taskSelectionKindModel {
		return s.applyModelTaskBenchmarkSelection(task)
	}
	return s.applyEngineTaskBenchmarkSelection(task)
}

func (s *viewState) matchPolystrataFallbackEngine() (core.EngineAsset, bool) {
	var fallback *core.EngineAsset
	for i := range s.registry.Engines {
		eng := &s.registry.Engines[i]
		if eng.Family != inferyard.PolystrataFamily || s.eligibility(eng.Name).State == core.EngineCheckIneligible {
			continue
		}
		if s.eligibility(eng.Name).State == core.EngineCheckEligible {
			return s.localEngineAssetForCompat(*eng), true
		}
		if fallback == nil {
			fallback = eng
		}
	}
	if fallback != nil {
		return s.localEngineAssetForCompat(*fallback), true
	}
	return core.EngineAsset{}, false
}

func (s *viewState) applyEngineTaskBenchmarkSelection(task core.DownloadTask) (applied, done bool) {
	eng, matched := s.matchRegisteredEngineForTask(task)
	if !matched {
		hasIdentity := cleanMatchPath(emptyText(task.InstallationPath)) != "" ||
			cleanMatchPath(emptyText(task.EnginePath)) != "" ||
			cleanMatchPath(task.OutDir) != "" ||
			strings.TrimSpace(task.OutName) != ""
		if task.Kind == "polystrata" && !hasIdentity {
			eng, matched = s.matchPolystrataFallbackEngine()
		}
	}
	if !matched {
		return false, false
	}
	if s.eligibility(eng.Name).State == core.EngineCheckIneligible {
		return false, true
	}
	s.engine = eng.Name
	if wantModel := cleanMatchPath(emptyText(task.ModelConfigPath)); wantModel != "" {
		for _, m := range s.registry.Models {
			if m.Available && cleanMatchPath(m.Path) == wantModel {
				if s.localCompatibleBenchmarkEngine(m, eng) {
					s.model = m.Name
				} else {
					s.model = ""
				}
				return true, true
			}
		}
		s.model = ""
		return true, false
	}
	compat := s.localCompatibleModelsForEngine(eng)
	switch {
	case len(compat) == 1:
		s.model = compat[0].Name
	case s.model != "" && slices.ContainsFunc(compat, func(m core.ModelAsset) bool { return m.Name == s.model }):
	default:
		s.model = ""
	}
	return true, true
}

func (s *viewState) applyModelTaskBenchmarkSelection(task core.DownloadTask) (applied, done bool) {
	if model, found := s.matchRegisteredModelForTask(task); found {
		if eng, ok := s.resolveLocalCompatibleEngineForModelTask(task, model); ok {
			s.engine = eng.Name
			s.model = model.Name
			return true, true
		}
		return false, true
	}
	synth := inferModelAssetFromTask(task)
	if eng, ok := s.resolveLocalCompatibleEngineForModelTask(task, synth); ok {
		s.engine = eng.Name
		s.model = ""
		return true, false
	}
	return false, false
}
