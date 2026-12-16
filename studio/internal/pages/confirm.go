package pages

import (
	"cmp"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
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

func destructiveDismissLabel(c *ui.Context, option destructiveOption) string {
	return cmp.Or(option.dismissLabel, tr(c, "common.confirm.dismiss"))
}

func (s *viewState) destructiveAction(c *ui.Context, option destructiveOption) bool {
	return s.destructiveActionWithTrigger(c, option, false, func(bool) ui.Element {
		return dangerButton(c, option.label).AlignSelf(ui.Start).Disabled(option.disabled)
	})
}

func (s *viewState) destructiveActionWithTrigger(c *ui.Context, option destructiveOption, alignRight bool, renderTrigger func(open bool) ui.Element) bool {
	t := tokens(c)
	request := s.destructiveRequestFor(option)
	c.Key("popconfirm-" + string(option.kind) + "-" + option.id)
	open := s.pendingDestructive == request
	trigger := renderTrigger(open)
	if trigger.Clicked() {
		s.pendingDestructive = pick(s.pendingDestructive == request, destructiveRequest{}, request)
		open = s.pendingDestructive == request
	}
	confirmed := false
	studioPopover(c, trigger, &open, popoverMotion{kind: motionMenu, width: c.Theme().Space(78)}, func(panel ui.Element) {
		if alignRight {
			panel.AttachTo(trigger, ui.AnchorBottomRight, ui.AnchorTopRight)
		}
		panel.Width(c.Theme().Space(78)).MaxWidthPercent(100).Label(option.prompt)
		popoverBody(c, panel, func() {
			ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Tight).Children(func() {
				prettyText(c, option.prompt).MinWidth(0)
				ui.Row(c).FillWidth().Wrap().Justify(ui.End).Gap(t.Space.Rel.Tight).Children(func() {
					if button(c, destructiveDismissLabel(c, option)).AlignSelf(ui.Start).Clicked() {
						open = false
					}
					if dangerButton(c, option.confirmLabel).AlignSelf(ui.Start).Clicked() {
						confirmed, open = true, false
					}
				})
			})
		})
	})
	if !open && s.pendingDestructive == request {
		s.pendingDestructive = destructiveRequest{}
	}
	if confirmed {
		s.pendingDestructive = destructiveRequest{}
		return !option.disabled && s.destructiveTargetValid(request)
	}
	return false
}

func (s *viewState) destructiveDialogWithTrigger(c *ui.Context, option destructiveOption, trigger func() ui.Element) bool {
	request := s.destructiveRequestFor(option)
	c.Key("alertdialog-" + string(option.kind) + "-" + option.id)
	if trigger().Clicked() {
		s.pendingDestructive = request
	}
	return s.destructiveDialogModal(c, option)
}

func (s *viewState) destructiveDialog(c *ui.Context, option destructiveOption) bool {
	return s.destructiveDialogWithTrigger(c, option, func() ui.Element {
		return dangerButton(c, option.label).AlignSelf(ui.Start).Disabled(option.disabled)
	})
}

func (s *viewState) dangerIconDestructiveAction(c *ui.Context, icon func() *ui.SVG, option destructiveOption) bool {
	return s.destructiveActionWithTrigger(c, option, true, func(open bool) ui.Element {
		return dangerIconButton(c, icon, pick(open, "", option.label)).Label(option.label).Disabled(option.disabled)
	})
}

func (s *viewState) dangerIconDestructiveDialog(c *ui.Context, icon func() *ui.SVG, option destructiveOption) bool {
	return s.destructiveDialogWithTrigger(c, option, func() ui.Element {
		return dangerIconButton(c, icon, option.label).Disabled(option.disabled)
	})
}

func (s *viewState) destructiveRequestFor(option destructiveOption) destructiveRequest {
	request := destructiveRequest{kind: string(option.kind), id: option.id}
	if option.kind == destructiveStopEngine {
		request.pid, request.startTicks = s.engineState.Pid, s.engineState.StartTicks
		s.dropStaleStopPrompt()
	}
	return request
}

func (s *viewState) destructiveDialogModal(c *ui.Context, option destructiveOption) bool {
	request := s.destructiveRequestFor(option)
	open := s.pendingDestructive == request
	result := confirmAlertDialog(c, &open, option.label, option.label, option.prompt, option.confirmLabel, destructiveDismissLabel(c, option), true)
	if !open && s.pendingDestructive == request {
		s.pendingDestructive = destructiveRequest{}
	}
	if result != components.DialogConfirmed {
		return false
	}
	s.pendingDestructive = destructiveRequest{}
	return !option.disabled && s.destructiveTargetValid(request)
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

func (w *viewState) cancelRunGate(c *ui.Context, id, state string) bool {
	wholeRound := w.task.stage != ""
	option := destructiveOption{
		kind: destructiveCancelRun, id: id, label: tr(c, "common.confirm.cancel_run.label"), confirmLabel: tr(c, "common.confirm.cancel_run.confirm"),
		dismissLabel: tr(c, "common.confirm.cancel_run.dismiss"), prompt: cancelRunPromptFor(contextLocale(c), wholeRound),
		disabled: (w.busy && w.task.stage == "") || state == "cancelling",
	}
	if wholeRound {
		return w.dangerIconDestructiveDialog(c, remixicon.Square, option)
	}
	return w.dangerIconDestructiveAction(c, remixicon.Square, option)
}

func (w *viewState) stopEngineGate(c *ui.Context) bool {
	return w.dangerIconDestructiveDialog(c, remixicon.Square, destructiveOption{
		kind: destructiveStopEngine, label: tr(c, "common.confirm.stop_engine.label"), confirmLabel: tr(c, "common.confirm.stop_engine.confirm"),
		dismissLabel: tr(c, "common.confirm.stop_engine.dismiss"), prompt: tr(c, "common.confirm.stop_engine.prompt"),
		disabled: w.busy || w.running() != nil,
	})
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
