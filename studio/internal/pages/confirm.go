package pages

import (
	"cmp"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type destructiveKind string

const (
	destructiveCancelRun      destructiveKind = "cancel_run"
	destructiveStopEngine     destructiveKind = "stop_engine"
	destructiveStopService    destructiveKind = "stop_service"
	destructiveStopStandalone destructiveKind = "stop_standalone"
	destructiveStopOrphan     destructiveKind = "stop_orphan"
	destructiveDiscardOrphan  destructiveKind = "discard_orphan"
	destructiveCancelDownload destructiveKind = "cancel_download"
	destructiveDeletePreset   destructiveKind = "delete_preset"
)

type destructiveRequest struct {
	kind, id        string
	pid, startTicks int64
}

type engineSnapshot struct{ pid, startTicks int64 }

func (s *viewState) currentEngine() engineSnapshot {
	return engineSnapshot{pid: s.engineState.Pid, startTicks: s.engineState.StartTicks}
}

func (r destructiveRequest) matchesEngine(current engineSnapshot) bool {
	return r.pid == current.pid && r.startTicks == current.startTicks
}

type destructiveOption struct {
	kind                                          destructiveKind
	id, label, confirmLabel, dismissLabel, prompt string
	disabled                                      bool
}

func destructiveDismissLabel(option destructiveOption) string {
	return cmp.Or(option.dismissLabel, tr("common.confirm.dismiss"))
}

func (s *viewState) destructiveAction(option destructiveOption, onConfirm func()) {
	s.destructiveActionWithTrigger(option, false, func(bool) ui.Element {
		return dangerButton(option.label).Style(style.AlignSelf(style.Start)).Disabled(option.disabled)
	}, onConfirm)
}

func (s *viewState) destructiveActionWithTrigger(option destructiveOption, alignRight bool, renderTrigger func(open bool) ui.Element, onConfirm func()) {
	c := ui.Current()
	t := design.TokensOf()
	request := s.destructiveRequestFor(option)
	popW := ui.Untrack(func() float32 { return c.Theme().Space(78) })
	openSig := ui.NewSignal(s.pendingDestructive == request)
	ui.Watch(s.revSig().Get, func(uint64, uint64) {
		want := s.pendingDestructive == request
		if openSig.Peek() != want {
			openSig.Set(want)
		}
	})
	ui.Watch(openSig.Get, func(open, prev bool) {
		if prev && !open && s.pendingDestructive == request {
			s.pendingDestructive = destructiveRequest{}
			notifyActiveView()
		}
	})
	trigger := renderTrigger(openSig.Peek()).Key("popconfirm-" + string(option.kind) + "-" + option.id)
	trigger.OnClick(func() {
		if s.pendingDestructive == request {
			s.pendingDestructive = destructiveRequest{}
			openSig.Set(false)
		} else {
			s.pendingDestructive = request
			openSig.Set(true)
		}
		notifyActiveView()
	})
	var place []ui.Placement
	if alignRight {
		place = []ui.Placement{{Side: ui.SideBottom, Align: style.End, EdgeMargin: t.Space.Rel.Group}}
	}
	studioPopoverSig(trigger, openSig, popoverMotion{kind: design.MotionMenu, width: popW}, func(panel ui.Element) {
		panel.Style(style.Width(popW), style.MaxWidth(style.Percent(100))).Label(option.prompt)
		popoverBody(panel, func() {
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight)).Children(func() {
				prettyText(option.prompt).Style(style.MinWidth(0))
				ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
					button(destructiveDismissLabel(option)).Style(style.AlignSelf(style.Start)).OnClick(func() {
						openSig.Set(false)
						if s.pendingDestructive == request {
							s.pendingDestructive = destructiveRequest{}
						}
						notifyActiveView()
					})
					dangerButton(option.confirmLabel).Style(style.AlignSelf(style.Start)).OnClick(func() {
						openSig.Set(false)
						s.pendingDestructive = destructiveRequest{}
						if !option.disabled && s.destructiveTargetValid(request) && onConfirm != nil {
							onConfirm()
						}
						notifyActiveView()
					})
				})
			})
		})
	}, place...)
}

func (s *viewState) destructiveDialogWithTrigger(option destructiveOption, trigger func() ui.Element, onConfirm func()) {
	request := s.destructiveRequestFor(option)
	openSig := ui.NewSignal(s.pendingDestructive == request)
	trigger().Key("alertdialog-" + string(option.kind) + "-" + option.id).OnClick(func() {
		s.pendingDestructive = request
		openSig.Set(true)
		notifyActiveView()
	})
	s.destructiveDialogModalWithSig(option, request, openSig, onConfirm)
}

func (s *viewState) destructiveDialog(option destructiveOption, onConfirm func()) {
	s.destructiveDialogWithTrigger(option, func() ui.Element {
		return dangerButton(option.label).Style(style.AlignSelf(style.Start)).Disabled(option.disabled)
	}, onConfirm)
}

func (s *viewState) dangerIconDestructiveAction(icon func() *ui.SVG, option destructiveOption, onConfirm func()) {
	s.destructiveActionWithTrigger(option, true, func(open bool) ui.Element {
		return dangerIconButton(icon, pick(open, "", option.label)).Label(option.label).Disabled(option.disabled)
	}, onConfirm)
}

func (s *viewState) dangerIconDestructiveDialog(icon func() *ui.SVG, option destructiveOption, onConfirm func()) {
	s.destructiveDialogWithTrigger(option, func() ui.Element {
		return dangerIconButton(icon, option.label).Disabled(option.disabled)
	}, onConfirm)
}

func (s *viewState) destructiveRequestFor(option destructiveOption) destructiveRequest {
	request := destructiveRequest{kind: string(option.kind), id: option.id}
	if option.kind == destructiveStopEngine {
		request.pid, request.startTicks = s.engineState.Pid, s.engineState.StartTicks
		s.dropStaleStopPrompt()
	}
	return request
}

func (s *viewState) destructiveDialogModal(option destructiveOption, onConfirm func()) {
	request := s.destructiveRequestFor(option)
	openSig := ui.NewSignal(s.pendingDestructive == request)
	s.destructiveDialogModalWithSig(option, request, openSig, onConfirm)
}

func (s *viewState) destructiveDialogModalWithSig(option destructiveOption, request destructiveRequest, openSig *ui.Signal[bool], onConfirm func()) {
	ui.Watch(s.revSig().Get, func(uint64, uint64) {
		want := s.pendingDestructive == request
		if openSig.Peek() != want {
			openSig.Set(want)
		}
	})
	studioAlertDialogStyledSig(openSig, design.AlertDialogOptions{
		DialogOptions: design.DialogOptions{
			Key:   "destructive-" + string(request.kind) + "-" + request.id,
			Label: option.label,
		},
		Title:        option.label,
		Message:      option.prompt,
		ConfirmLabel: option.confirmLabel,
		CancelLabel:  destructiveDismissLabel(option),
	}, true,
		func() {
			s.pendingDestructive = destructiveRequest{}
			if !option.disabled && s.destructiveTargetValid(request) && onConfirm != nil {
				onConfirm()
			}
			notifyActiveView()
		},
		func() {
			if s.pendingDestructive == request {
				s.pendingDestructive = destructiveRequest{}
				notifyActiveView()
			}
		},
	)
}

func (s *viewState) dropStaleStopPrompt() {
	pending := s.pendingDestructive
	switch destructiveKind(pending.kind) {
	case destructiveStopEngine:
		if (s.engineState.State == "starting" || s.engineState.State == "running") && pending.matchesEngine(s.currentEngine()) {
			return
		}
		s.pendingDestructive = destructiveRequest{}
	case destructiveStopService:
		if svc, ok := s.findManagedServiceByID(pending.id); ok && (svc.State == "starting" || svc.State == "running") {
			return
		}
		s.pendingDestructive = destructiveRequest{}
	}
}

func (s *viewState) destructiveTargetValid(request destructiveRequest) bool {
	switch destructiveKind(request.kind) {
	case destructiveCancelRun:
		return s.cancelTargetActive(request.id)
	case destructiveStopEngine:
		return s.engineStoppable() && request.matchesEngine(s.currentEngine())
	case destructiveStopService:
		svc, ok := s.findManagedServiceByID(request.id)
		return ok && s.serviceStopEnabled(svc, s.activeQueueActivity().active())
	case destructiveStopStandalone:
		m, ok := s.findModelAsset(request.id)
		if !ok {
			return false
		}
		rowState, _, _, _, _ := s.standaloneRowState(m)
		return s.serviceStopEnabled(core.EngineState{State: rowState}, s.activeQueueActivity().active())
	case destructiveStopOrphan, destructiveDiscardOrphan:
		return (s.engineState.State == "orphaned" || s.hasOrphanService(request.id)) && s.idleForEngineStop()
	case destructiveCancelDownload:
		if nodeID, taskID, ok := strings.Cut(request.id, ":"); ok && nodeID != "" && taskID != "" {
			node, found := s.findNode(nodeID)
			return found && node.Online && !s.busy && slices.ContainsFunc(node.Downloads, func(dl core.RemoteDownloadTask) bool {
				return dl.TaskID == taskID && !terminal(dl.State)
			})
		}
		return s.downloadDownloading(request.id) && !s.busy
	case destructiveDeletePreset:
		return s.pendingDeletePreset != nil && recentPresetUniqueID(*s.pendingDeletePreset) == request.id
	}
	return true
}

func (s *viewState) hasOrphanService(id string) bool {
	return slices.ContainsFunc(s.effectiveManagedServices(), func(st core.EngineState) bool {
		return st.State == "orphaned" && (id == "" || st.ServiceID == id || serviceKey(st) == id)
	})
}

func (s *viewState) cancelTargetActive(id string) bool {
	if s.taskStillRunning(id) {
		return true
	}
	return s.speed != nil && s.speed.current != nil && s.speed.current.id == id && s.speed.current.active()
}

func (s *viewState) idleForEngineStop() bool {
	return !s.busy && !s.newTaskPending && s.running() == nil
}

func (s *viewState) engineStoppable() bool {
	return (s.engineState.State == "starting" || s.engineState.State == "running") && s.idleForEngineStop()
}

func cancelRunPrompt(lastRound bool) string { return cancelRunPromptFor("", lastRound) }

func cancelRunPromptFor(locale string, lastRound bool) string {
	return l10n.T(locale, pick(lastRound, "common.confirm.cancel_run.round_prompt", "common.confirm.cancel_run.bundle_prompt"))
}

func (w *viewState) cancelRunGate(id, state string, onConfirm func()) {
	wholeRound := w.task.stage != ""
	option := destructiveOption{
		kind: destructiveCancelRun, id: id, label: tr("common.confirm.cancel_run.label"), confirmLabel: tr("common.confirm.cancel_run.confirm"),
		dismissLabel: tr("common.confirm.cancel_run.dismiss"), prompt: cancelRunPromptFor(design.ContextLocale(), wholeRound),
		disabled: (w.busy && w.task.stage == "") || state == "cancelling",
	}
	if wholeRound {
		w.dangerIconDestructiveDialog(remixicon.Square, option, onConfirm)
		return
	}
	w.dangerIconDestructiveAction(remixicon.Square, option, onConfirm)
}

func (w *viewState) stopEngineGate(onConfirm func()) {
	w.dangerIconDestructiveDialog(remixicon.Square, destructiveOption{
		kind: destructiveStopEngine, label: tr("common.confirm.stop_engine.label"), confirmLabel: tr("common.confirm.stop_engine.confirm"),
		dismissLabel: tr("common.confirm.stop_engine.dismiss"), prompt: tr("common.confirm.stop_engine.prompt"),
		disabled: w.busy || w.running() != nil,
	}, onConfirm)
}

func (s *viewState) stopEngineCall() (core.EngineState, *core.ApiError) {
	if s.stopEngineAPI != nil {
		return s.stopEngineAPI()
	}
	if s.service == nil {
		return core.EngineState{}, core.Err("internal_error")
	}
	return s.service.StopEngine()
}

func (s *viewState) cancelRunTask(id string) (core.RunTask, *core.ApiError) {
	if s.cancelRun != nil {
		return s.cancelRun(id)
	}
	if s.service == nil {
		return core.RunTask{}, core.Err("internal_error")
	}
	return s.service.CancelRun(id)
}

func (s *viewState) taskStillRunning(id string) bool {
	if s.remoteView() && !s.activeNodeOnline() {
		return false
	}
	for _, task := range s.activeBenchmarkTasks() {
		if task.TaskId == id {
			return !terminal(task.State) && task.State != "cancelling"
		}
	}
	return false
}

func (s *viewState) downloadDownloading(id string) bool {
	return slices.ContainsFunc(s.downloads, func(task core.DownloadTask) bool {
		return task.TaskId == id && task.State == "downloading"
	})
}

func (s *viewState) clearPromptOnNavigation() {
	page := canonicalPageID(s.selected)
	if page == "benchmarks" && s.detailID != "" {
		page += "/" + s.detailID
	}
	if page != s.promptPage {
		s.promptPage, s.pendingDestructive = page, destructiveRequest{}
	}
}
