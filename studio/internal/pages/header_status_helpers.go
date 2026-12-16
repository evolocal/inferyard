package pages

import (
	"cmp"
	"fmt"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type sidebarServiceSummary struct {
	state       string
	label       string
	aria        string
	badgeText   string
	kind        stateKind
	highlight   bool
	exitedAlert bool
	runningLike bool
	onClick     func()
}

func (s *viewState) resolveSidebarServiceState(active []core.EngineState) string {
	state := cmp.Or(s.engineState.State, "stopped")
	if len(active) > 0 {
		return active[0].State
	}
	if (state == "stopped" || state == "failed") && len(s.pendingStandalonePreparations()) > 0 {
		return "starting"
	}
	return state
}

func sidebarSingleServiceLabel(c *ui.Context, state string) (label string, highlight bool) {
	switch state {
	case "running":
		return tr(c, "sidebar.status.service_running"), false
	case "starting":
		return tr(c, "sidebar.status.service_starting"), false
	case "stopping":
		return tr(c, "sidebar.status.service_stopping"), false
	case "orphaned":
		return tr(c, "sidebar.status.service_orphaned"), true
	case "failed":
		return tr(c, "sidebar.status.service_failed"), true
	default:
		return tr(c, "sidebar.status.service_idle"), false
	}
}

func (s *viewState) buildSidebarServiceSummary(c *ui.Context, active []core.EngineState, exitedCount int) sidebarServiceSummary {
	state := s.resolveSidebarServiceState(active)
	exitedAlert := exitedCount > 0 && len(active) == 0
	sum := sidebarServiceSummary{
		state:       state,
		kind:        engineStateKind(state),
		exitedAlert: exitedAlert,
		runningLike: len(active) > 0 || state == "running" || state == "starting" || state == "stopping",
	}
	switch {
	case exitedAlert:
		sum.kind, sum.highlight = stateDanger, true
		sum.label = pick(exitedCount > 1, trf(c, "sidebar.status.services_exited_count", "count", exitedCount), tr(c, "sidebar.status.service_exited"))
		sum.onClick = func() { s.navigateTo("services", "") }
		if exitedCount > 1 {
			sum.badgeText = fmt.Sprintf("%d", exitedCount)
		}
	case len(active) > 1:
		sum.kind = stateSuccess
		sum.label = trf(c, "sidebar.status.services_running_count", "count", len(active))
		sum.badgeText = fmt.Sprintf("%d", len(active))
	default:
		sum.label, sum.highlight = sidebarSingleServiceLabel(c, state)
	}
	sum.aria = pick(exitedAlert || len(active) > 1, sum.label, trf(c, "shell.header.engine_label", "status", stateLabelFor(contextLocale(c), state)))
	return sum
}

func renderSidebarServiceLeading(c *ui.Context, sum sidebarServiceSummary, hovered bool) {
	t := tokens(c)
	if sum.exitedAlert || sum.state == "failed" || sum.state == "orphaned" {
		components.Icon(c, remixicon.CircleAlert).Size(15, 15).TextColor(stateColor(c, sum.kind)).Role(ui.RoleNone)
		return
	}
	components.Icon(c, remixicon.Server).Size(15, 15).TextColor(pick(hovered || sum.runningLike, t.Color.FgPrimary, t.Color.FgSecondary)).Role(ui.RoleNone)
}

func (s *viewState) renderSidebarServicePopover(c *ui.Context, active []core.EngineState, runActive bool, close func()) {
	t := tokens(c)
	ui.Column(c.Key("sidebar-service-pop-body")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).
		Transition(sizeHeightTransition(c)).Children(func() {
		if len(active) > 1 || (len(active) == 1 && active[0].Origin == core.EngineOriginStandalone) {
			s.sidebarManagedServicesPopover(c, active, runActive, close)
		} else {
			s.engineStatusPanel(c, runActive, close)
		}
		ui.Box(c.Key("sidebar-service-open-btn")).AlignSelf(ui.Start).Transition(siblingPositionTransition(c)).Children(func() {
			button(c, tr(c, "sidebar.status.open_services")).AlignSelf(ui.Start).OnClick(func() { s.navigateTo("services", ""); close() })
		})
	})
}

func sidebarQueueLabel(c *ui.Context, q queueActivity) string {
	if q.running+q.waiting <= 0 {
		return tr(c, "sidebar.status.queue_preparing")
	}
	if q.waiting > 0 {
		return trf(c, "sidebar.status.queue_running_waiting", "running", q.running, "waiting", q.waiting)
	}
	return trf(c, "sidebar.status.queue_running", "running", q.running)
}

func (s *viewState) renderSidebarQueueItem(c *ui.Context, rt core.NodeRuntimeSlice, raw core.RunTask, statusMinW float32) {
	t := tokens(c)
	task := raw
	isRunning := rt.Online && !task.Queued && task.State != "queued"
	title := ""
	if rt.IsRemote {
		task = s.effectiveLiveTask(s.enrichTaskForDisplay(task))
		title = benchmarkTaskTitle(c, task)
	} else if task.Bundle != nil {
		title = *task.Bundle
	} else {
		title = tr(c, "common.context_speed")
	}
	applyMaterial(c, ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY), materialSunken).Children(func() {
		queueTaskIndicator(c, isRunning)
		truncTextMiddle(c, title, t.Type.Caption, 400, t.Color.FgPrimary, false).Grow(1)
		statusLabel := taskLabelFor(contextLocale(c), task)
		ui.Box(c).Width(statusMinW).Shrink(0).AlignItems(ui.End).Justify(ui.Center).Children(func() {
			statusEl := ui.Text(c, statusLabel).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary).MinWidth(0).MaxWidthPercent(100).SingleLine()
			studioTooltipIfTruncated(c, statusEl, statusLabel, statusLabel, t.Type.Caption, false)
		})
	})
}

func (s *viewState) renderSidebarQueuePopover(c *ui.Context, rt core.NodeRuntimeSlice, activeTasks []core.RunTask, label string, close func()) {
	t := tokens(c)
	statusMinW := sidebarQueueTaskStatusMinWidth(c)
	vStack(c, t.Space.Rel.Tight, func() {
		queueTitle := tr(c, "shell.header.task_queue")
		hRow(c, t.Space.Rel.Tight, func() {
			heading(c, queueTitle, 3).Grow(1).MinWidth(0)
			smBadge(c, label, stateActive, badgeSoft).MinWidth(sidebarQueueBadgeMinWidth(c, label))
		})
		verticalFadeScrollBleed(c, "sidebar-queue-list", 320, queueTitle, t.Card.Padding, func() {
			queueList := ui.Column(c.Key("sidebar-queue-list")).FillWidth().Gap(t.Space.Rel.Atomic)
			qItems := beginStaggerList(c, queueList, 0)
			queueList.Children(func() {
				for _, raw := range activeTasks {
					task := raw
					qItems.item("sidebar-queue-"+task.TaskId, func() {
						s.renderSidebarQueueItem(c, rt, task, statusMinW)
					})
				}
				qItems.end()
			})
		})
		outlineButton(c, tr(c, "sidebar.status.open_benchmarks")).AlignSelf(ui.Start).OnClick(func() { s.navigateTo("benchmarks", ""); close() })
	})
}
