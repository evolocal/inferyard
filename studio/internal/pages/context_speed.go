package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type speedStage uint8

const (
	speedPreparing speedStage = iota
	speedBinding
	speedPlanning
	speedMeasuring
	speedReading
	speedDone
	speedCancelling
	speedCancelled
	speedFailed
	speedPartial
	speedQueued
)

type speedSample struct {
	context, prompt          *int
	seconds, prefill, decode *float64
	reason, missing          string
}

type speedTask struct {
	nodeID, selectionModel, selectionEngine string
	result                                  *inferyard.ContextSpeedResult
	completed, context                      int
	budget                                  float64
	id, model, engine, backend, startedAt   string
	stage                                   speedStage
	samples                                 []speedSample
	summary                                 *speedSample
	reason                                  string
}

func (r *speedTask) active() bool {
	return r.stage <= speedReading || r.stage == speedCancelling || r.stage == speedQueued
}

var (
	speedStageKeys = [...]string{
		"speed.stage.preparing", "common.stage.bind", "speed.stage.planning",
		"speed.stage.measuring", "speed.stage.reading", "speed.stage.done",
		"speed.stage.cancelling", "common.state.cancelled", "common.state.incomplete",
		"speed.stage.partial", "speed.stage.queued",
	}
	speedStageWireNames = [...]string{
		"preparing", "binding", "planning", "measuring", "reading", "done",
		"cancelling", "cancelled", "failed", "partial", "queued",
	}
)

func (r *speedTask) toRunTask() core.RunTask {
	state, queued := "running", false
	switch r.stage {
	case speedPreparing, speedBinding, speedPlanning:
		state = "starting"
	case speedQueued:
		state, queued = "starting", true
	case speedCancelling:
		state = "cancelling"
	case speedDone, speedPartial:
		state = "done"
	case speedCancelled:
		state = "cancelled"
	case speedFailed:
		state = "failed"
	}
	var startedAt *string
	if r.startedAt != "" {
		s := r.startedAt
		startedAt = &s
	}
	stageName := ""
	if int(r.stage) >= 0 && int(r.stage) < len(speedStageWireNames) {
		stageName = speedStageWireNames[r.stage]
	}
	return core.RunTask{
		TaskId: r.id, Kind: "context_speed", State: state, Queued: queued, Backend: r.backend, StartedAt: startedAt,
		ContextSpeed: &core.ContextSpeedTask{Model: r.model, Engine: r.engine, Context: r.context, Stage: stageName, Completed: r.completed},
	}
}

func (r *speedTask) label() string { return l10n.TR(speedStageKeys[r.stage]) }

func (r *speedTask) validCount() int {
	if r.result != nil {
		return r.result.Measurement.ValidCount
	}
	n := 0
	for _, v := range r.samples {
		if v.prompt != nil && v.seconds != nil && v.prefill != nil && v.decode != nil && v.reason == "" {
			n++
		}
	}
	return n
}

type speedWorkspace struct {
	selected, sweep              bool
	typeTab, typeTabSeen         int
	context                      int
	reading                      bool
	readSeq                      uint64
	current, opened              *speedTask
	history                      []*speedTask
	readError                    string
	readErr                      *core.ApiError
	table, samples, historyTable pageTableState
}

func (s *viewState) speedTypeSwitch() bool {
	if s.speed == nil {
		return false
	}
	w := s.speed
	want := pick(w.sweep, 2, pick(w.selected, 1, 0))
	if w.typeTabSeen != want {
		w.typeTab, w.typeTabSeen = want, want
		if c := ui.Current(); c != nil {
			c.Post(notifyActiveView)
		}
	} else if w.typeTab != w.typeTabSeen {
		w.selected, w.sweep, w.typeTabSeen = w.typeTab == 1, w.typeTab == 2, w.typeTab
	}
	studioUnderlineTabs(&w.typeTab, tr("speed.tab.standard"), tr("common.context_speed"), tr("sweep.tab"))
	return w.selected
}

type speedConfigPanelSpec struct {
	noticeKey  string
	maxCtx     *int64
	reason     string
	stopAction func()
	busy       bool
	onStart    func()
}

func (s *viewState) renderSpeedConfigPanel(spec speedConfigPanelSpec) {
	t, w := tokens(), s.ensureSpeedWorkspace()
	contextSpeedTierField(&w.context, spec.maxCtx)
	applyMaterial(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), materialSunken).Children(func() {
		design.Icon(remixicon.Gauge).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgSecondary))
		prettyText(trf("speed.select.spec_summary", "bundle", inferyard.ContextSpeedBundleID, "samples", inferyard.ContextSpeedSamples)).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary))
	})
	collapseReveal(spec.noticeKey, spec.reason != "" || spec.stopAction != nil, 0, func() {
		noticeBanner(noticeBannerOptions{Key: spec.noticeKey + "-notice", Kind: stateWarning, Size: bannerCompact, Message: spec.reason, Actions: spec.stopAction, NoTransition: true})
	})
	s.renderBenchmarkProcessInterference(spec.noticeKey+"-process-interference", true)
	cardDivider()
	ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Align(style.Center)).Children(func() {
		primaryActionButton(tr("speed.action.start"), spec.busy).Disabled(spec.reason != "").OnClick(spec.onStart)
	})
}

func (s *viewState) speedSelection() bool {
	if s.speed == nil || !s.speed.selected {
		return false
	}
	var maxCtx *int64
	if model, ok := s.findModelAsset(s.model); ok {
		maxCtx = model.ContextLength
	}
	var stopAction func()
	if engineLocked(s.engineState.State) {
		stopAction = func() {
			s.dangerIconDestructiveDialog(remixicon.Square, destructiveOption{
				kind: destructiveStopEngine, label: tr("speed.stop_engine.label"), confirmLabel: tr("speed.stop_engine.confirm"),
				prompt: tr("speed.stop_engine.prompt"), disabled: s.busy || s.engineState.State == "stopping",
			}, func() {
				s.stopEngine()
				s.notify()
			})
		}
	}
	s.renderSpeedConfigPanel(speedConfigPanelSpec{
		noticeKey:  "speed-select-notice",
		maxCtx:     maxCtx,
		reason:     s.speedStartBlockReason(),
		stopAction: stopAction,
		onStart: func() {
			s.startSpeed()
			s.notify()
		},
	})
	return true
}

func (s *viewState) speedStartBlockReason() string {
	switch {
	case s.localEngine() != nil:
		return l10n.TR("speed.block.local_engine")
	case s.environmentMissing():
		return l10n.TR("speed.block.env_missing")
	case !s.preflightReady():
		return l10n.TR("speed.block.preflight")
	case s.newTaskPending:
		return l10n.TR("speed.block.prev_task")
	case s.busy:
		return l10n.TR("speed.block.busy")
	case s.running() != nil:
		return l10n.TR("speed.block.running")
	case s.engine == "":
		return l10n.TR("speed.block.no_engine")
	case s.engineState.State == "orphaned":
		return l10n.TR("speed.block.orphaned")
	case engineLocked(s.engineState.State) && !s.standaloneRunningForBenchmarkConflict():
		return l10n.TR("speed.block.engine_locked")
	}
	e := s.eligibility(s.engine)
	switch e.State {
	case core.EngineCheckEligible:
		if len(s.compatibleModelsForSelectedEngine()) == 0 {
			return l10n.TR("dashboard.candidate.no_compatible_models_hint")
		}
		if s.model == "" {
			return l10n.TR("speed.block.no_model")
		}
		model, ok := s.findModelAsset(s.model)
		if !ok || !model.Available || !s.compatibleModel(model) {
			return l10n.TR("engine.local.error.format_mismatch")
		}
		if model.ContextLength != nil && s.speed != nil && *model.ContextLength < int64(s.speed.context) {
			return l10n.TRf("speed.block.model_context_short", "max", fmt.Sprintf("%g", float64(*model.ContextLength)/1024), "target", s.speed.context/1024)
		}
		return ""
	case core.EngineCheckChecking:
		return l10n.TR("speed.block.checking")
	case core.EngineCheckIneligible:
		return l10n.TRf("speed.block.ineligible", "reason", human(e.Reason))
	default:
		return l10n.TR(pick(e.Reason == "cli_outdated", "speed.block.cli_outdated", "speed.block.unverified"))
	}
}

func speedPhaseCurrent(stage speedStage) int {
	switch stage {
	case speedPreparing, speedQueued:
		return 0
	case speedBinding:
		return 1
	case speedPlanning:
		return 2
	case speedReading:
		return 4
	case speedDone, speedPartial:
		return 5
	default:
		return 3
	}
}

func speedStageStateKind(stage speedStage) stateKind {
	switch stage {
	case speedDone:
		return stateSuccess
	case speedPartial, speedCancelled, speedCancelling:
		return stateWarning
	case speedFailed:
		return stateDanger
	case speedQueued:
		return stateNeutral
	default:
		return stateActive
	}
}

func (s *viewState) speedTaskHeader(r *speedTask, stepCount string, stepKind stateKind) {
	t := tokens()
	ui.Row().Key("speed-target-card").Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Children(func() {
		modelIconBox(s.modelIconHint(r.model), 36, t.Radius.Control)
		vGrow(t.Space.Rel.Atomic, func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				balancedText(fmt.Sprintf("%s · %s · %s", r.model, r.engine, speedContext(r.context))).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0))
				computeBackendBadge(s.speedTaskBackend(r))
				smBadge(tr(speedStageKeys[r.stage]), speedStageStateKind(r.stage), badgeDot).Style(style.MinWidth(speedStageBadgeMinWidth()))
			})
			hWrapCenter(t.Space.Rel.Tight, func() {
				captionNum(inferyard.ContextSpeedBundleID + " · " + r.id)
				if r.budget > 0 {
					ui.Row().Key("speed-time-budget-"+r.id).Style(style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.NoShrink(true), collapseTransition()).Children(func() {
						tertiaryCaption("·").Style(style.NoShrink(true), style.SingleLine(true))
						captionNum(trf("speed.task.time_budget", "seconds", fmt.Sprintf("%.0f", r.budget))).Style(style.NoShrink(true), style.SingleLine(true))
					})
				}
			})
		})
		hShrink(t.Space.Rel.Tight, func() {
			inlineBadge(stepCount, stepKind, badgeOptions{Size: sizeSM})
			s.dangerIconDestructiveAction(remixicon.Square, destructiveOption{
				kind: destructiveCancelRun, id: r.id, label: tr("speed.cancel.label"), confirmLabel: tr("speed.cancel.confirm"),
				prompt: tr("speed.cancel.prompt"), disabled: !r.active() || r.stage == speedCancelling,
			}, func() {
				s.cancelSpeed()
				s.notify()
			})
		})
	})
}

func (s *viewState) speedTaskBody(r *speedTask, pct int, barValue float64, embedBar bool) {
	t := tokens()
	var elapsedSig *ui.Signal[string]
	var elapsedStatic string
	if r.stage == speedMeasuring {
		elapsedSig, elapsedStatic = s.taskElapsedSignal(r.startedAt, "· ")
	}
	speedElapsedRow(r, elapsedSig, elapsedStatic, pct, embedBar)
	if embedBar {
		progressBar(barValue, tr("speed.task.progress_bar_label"))
	}
	speedSampleSlots(r)
	collapseReveal("speed-reason-"+r.id, r.reason != "", 0, func() {
		noticeBanner(noticeBannerOptions{Key: "speed-reason-notice-" + r.id, Kind: stateWarning, Size: bannerCompact, Message: r.reason, NoTransition: true})
	})
	collapseReveal("speed-actions-"+r.id, !r.active(), t.Space.Rel.Group, func() { s.speedTaskActions(r) })
}

func (s *viewState) speedTaskView() {
	r := s.speed.current
	current := speedPhaseCurrent(r.stage)
	steps, stepCount, stepKind := speedWorkflowSteps(current, r.stage == speedFailed, r)
	if r.stage == speedCancelled || r.stage == speedPartial {
		stepKind = stateWarning
	}
	pct, barValue := min(100, max(0, r.completed*20)), float64(r.completed)/5
	switch r.stage {
	case speedPreparing, speedBinding, speedPlanning, speedQueued, speedReading, speedCancelling:
		barValue = -1
	}
	pctLabel := pick(r.stage == speedMeasuring || r.stage == speedDone || r.stage == speedPartial, fmt.Sprintf("%d%%", pct), "")
	prog := workflowProgressInfo{
		Active: true, Static: !r.active() || r.stage == speedCancelling,
		Value: pick(r.stage == speedDone, 1.0, barValue), PercentLabel: pctLabel, AriaLabel: tr("speed.task.progress_bar_label"),
	}
	pipelineCard(pipelineCardOptions{
		Key: "speed-task-card", Steps: steps, Current: current, Failed: r.stage == speedFailed,
		RowLabel: tr("speed.task.progress_card"), StepCount: stepCount, StepKind: stepKind, Progress: prog,
		Header: func() { s.speedTaskHeader(r, stepCount, stepKind) },
		Body:   func(embedBar bool) { s.speedTaskBody(r, pct, barValue, embedBar) },
	})
}

func (s *viewState) speedTaskActions(r *speedTask) {
	t := tokens()
	cardDivider()
	studioTooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
		outlineIconButton(remixicon.RotateCw, tr("speed.action.new_with_combo")).Disabled(s.busy).OnClick(func() {
			s.newSpeedTask(r)
			s.notify()
		})
		primaryIconButton(remixicon.Eye, tr("speed.action.view_result")).OnClick(func() {
			s.openSpeed(r.id)
			s.notify()
		})
	})
}

func (s *viewState) newSpeedTask(r *speedTask) {
	eng, engOK := s.findEngineAsset(r.selectionEngine)
	model, modelOK := s.findModelAsset(r.selectionModel)
	if r.selectionModel == "" || r.selectionEngine == "" || !engOK || !s.isBenchmarkEngineUsable(eng.Name) || !modelOK || !model.Available || !s.compatibleBenchmarkEngineForView(model, eng) {
		s.failure = &core.ApiError{Code: "context_speed_assets_unavailable", Message: l10n.TR("speed.error.assets_unavailable")}
		return
	}
	s.newBenchmarkWithSelection(eng.Name, model.Name)
	s.speed.selected, s.speed.sweep, s.speed.context = true, false, r.context
	s.speed.typeTab, s.speed.typeTabSeen = 1, 1
}

func (s *viewState) findRemoteSpeedTask(id string) *speedTask {
	if s.speed == nil {
		return nil
	}
	for _, r := range s.speed.history {
		if r != nil && r.id == id && r.nodeID != "" {
			return r
		}
	}
	if s.speed.current != nil && s.speed.current.id == id && s.speed.current.nodeID != "" {
		return s.speed.current
	}
	return nil
}

func (s *viewState) openSpeed(id string) {
	if remote := s.findRemoteSpeedTask(id); remote != nil {
		s.openRemoteSpeedTask(remote)
		return
	}
	s.closeOpenedReport()
	s.selected = "reports"
	var selected *speedTask
	for _, r := range s.speed.history {
		if r.id == id {
			selected = r
			break
		}
	}
	if selected == nil || s.service == nil {
		return
	}
	ctx, svc, taskID := s.ctx, s.service, selected.id
	s.loadSpeedTaskAsync(selected, func() (inferyard.ContextSpeedResult, *core.ApiError) {
		return svc.ReadContextSpeed(ctx, taskID)
	})
}

func humanSpeedReason(loc, code string) string {
	key := "speed.reason." + code
	if text := l10n.T(loc, key); text != key {
		return text
	}
	return code
}

func speedReasonsLabel(loc string, codes []string) string {
	reasons := make([]string, len(codes))
	for i, code := range codes {
		reasons[i] = humanSpeedReason(loc, code)
	}
	return strings.Join(reasons, l10n.T(loc, "common.list_separator"))
}

func speedMissingLabels(loc string, c inferyard.SpeedColumns) string {
	var missing []string
	for _, item := range []struct {
		metric string
		reason *string
	}{
		{"common.context", c.Context.MissingReason}, {"speed.metric.prompt_length", c.PromptLength.MissingReason},
		{"common.metric.input_time", c.Time.MissingReason}, {"speed.metric.prefill", c.Prefill.MissingReason},
		{"speed.metric.decode", c.Decode.MissingReason},
	} {
		if item.reason != nil {
			missing = append(missing, l10n.Tf(loc, "speed.result.missing_item", "metric", l10n.T(loc, item.metric), "reason", humanSpeedReason(loc, *item.reason)))
		}
	}
	return strings.Join(missing, l10n.T(loc, "common.semicolon_separator"))
}

func speedStageBadgeMinWidth() float32 {
	labels := make([]string, len(speedStageKeys))
	for i, k := range speedStageKeys {
		labels[i] = tr(k)
	}
	return dotBadgeMinWidth(currentTheme().Rem(.86), 12+tokens().Space.Rel.Atomic, labels...)
}

func speedStageKind(stage speedStage) stateKind {
	switch stage {
	case speedDone:
		return stateSuccess
	case speedFailed:
		return stateDanger
	case speedCancelled, speedPartial:
		return stateWarning
	case speedPreparing, speedBinding, speedPlanning, speedMeasuring, speedReading, speedCancelling:
		return stateActive
	default:
		return stateNeutral
	}
}

func speedContext(tokens int) string {
	return pick(tokens > 0, fmt.Sprintf("%gK", float64(tokens)/1024), "—")
}

func speedNumber(v *float64) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprintf("%.2f", *v)
}

func speedIdentity(task *speedTask) {
	t := tokens()
	ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		truncTextMiddle(task.model, t.Type.Body, 700, t.Color.FgPrimary, false)
		truncTextMiddle(task.engine, t.Type.Caption, 400, t.Color.FgSecondary, false)
	})
}
