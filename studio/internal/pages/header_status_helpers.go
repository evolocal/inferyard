package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func sidebarSingleServiceLabel(state string) (label string, highlight bool) {
	switch state {
	case "running":
		return tr("sidebar.status.service_running"), false
	case "starting":
		return tr("sidebar.status.service_starting"), false
	case "stopping":
		return tr("sidebar.status.service_stopping"), false
	case "orphaned":
		return tr("sidebar.status.service_orphaned"), true
	case "failed":
		return tr("sidebar.status.service_failed"), true
	default:
		return tr("sidebar.status.service_idle"), false
	}
}

func (s *viewState) buildSidebarServiceSummary(active []core.EngineState, exitedCount int) sidebarServiceSummary {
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
		sum.label = pick(exitedCount > 1, trf("sidebar.status.services_exited_count", "count", exitedCount), tr("sidebar.status.service_exited"))
		sum.onClick = func() { s.navigateTo("services", "") }
		if exitedCount > 1 {
			sum.badgeText = fmt.Sprintf("%d", exitedCount)
		}
	case len(active) > 1:
		sum.kind = stateSuccess
		sum.label = trf("sidebar.status.services_running_count", "count", len(active))
		sum.badgeText = fmt.Sprintf("%d", len(active))
	default:
		sum.label, sum.highlight = sidebarSingleServiceLabel(state)
	}
	sum.aria = pick(exitedAlert || len(active) > 1, sum.label, trf("shell.header.engine_label", "status", stateLabelFor(contextLocale(), state)))
	return sum
}

func renderSidebarServiceLeading(sum sidebarServiceSummary, hovered bool) {
	t := tokens()
	if sum.exitedAlert || sum.state == "failed" || sum.state == "orphaned" {
		design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.TextColor(stateColor(sum.kind))).Role(ui.RoleNone)
		return
	}
	design.Icon(remixicon.Server).Style(
		style.Width(15), style.Height(15),
		style.TextColor(pick(hovered || sum.runningLike, t.Color.FgPrimary, t.Color.FgSecondary)),
		style.GroupHover(style.TextColor(t.Color.FgPrimary)),
		style.GroupPressed(style.TextColor(t.Color.FgPrimary)),
	).Role(ui.RoleNone)
}

func (s *viewState) renderSidebarServicePopover(active []core.EngineState, runActive bool, close func()) {
	t := tokens()
	ui.Column().Key("sidebar-service-pop-body").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
		if len(active) > 1 || (len(active) == 1 && active[0].Origin == core.EngineOriginStandalone) {
			s.sidebarManagedServicesPopover(active, runActive, close)
		} else {
			s.engineStatusPanel(runActive, close)
		}
		ui.Box().Key("sidebar-service-open-btn").Style(style.AlignSelf(style.Start), siblingPositionTransition()).Children(func() {
			button(tr("sidebar.status.open_services")).Style(style.AlignSelf(style.Start)).OnClick(func() {
				s.navigateTo("services", "")
				close()
				s.notify()
			})
		})
	})
}

func sidebarQueueLabel(q queueActivity) string {
	if q.running+q.waiting <= 0 {
		return tr("sidebar.status.queue_preparing")
	}
	if q.waiting > 0 {
		return trf("sidebar.status.queue_running_waiting", "running", q.running, "waiting", q.waiting)
	}
	return trf("sidebar.status.queue_running", "running", q.running)
}

func (s *viewState) renderSidebarQueueItem(rt core.NodeRuntimeSlice, raw core.RunTask, statusMinW float32) {
	t := tokens()
	task := raw
	isRunning := rt.Online && !task.Queued && task.State != "queued"
	title := ""
	if rt.IsRemote {
		task = s.effectiveLiveTask(s.enrichTaskForDisplay(task))
		title = benchmarkTaskTitle(task)
	} else if task.Bundle != nil {
		title = *task.Bundle
	} else {
		title = tr("common.context_speed")
	}
	applyMaterial(ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY)), materialSunken).Children(func() {
		queueTaskIndicator(isRunning)
		truncTextMiddle(title, t.Type.Caption, 400, t.Color.FgPrimary, false).Style(style.Grow(1))
		statusLabel := taskLabelFor(contextLocale(), task)
		ui.Box().Style(style.Width(statusMinW), style.NoShrink(true), style.Align(style.End), style.Justify(style.Center)).Children(func() {
			statusEl := ui.Text(statusLabel).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.SingleLine(true))
			studioTooltipIfTruncated(statusEl, statusLabel, statusLabel, t.Type.Caption, false)
		})
	})
}

func (s *viewState) renderSidebarQueuePopover(rt core.NodeRuntimeSlice, activeTasks []core.RunTask, label string, close func()) {
	t := tokens()
	statusMinW := sidebarQueueTaskStatusMinWidth()
	vStack(t.Space.Rel.Tight, func() {
		queueTitle := tr("shell.header.task_queue")
		hRow(t.Space.Rel.Tight, func() {
			heading(queueTitle, 3).Style(style.Grow(1), style.MinWidth(0))
			smBadge(label, stateActive, badgeSoft).Style(style.MinWidth(sidebarQueueBadgeMinWidth(label)))
		})
		verticalFadeScrollBleed("sidebar-queue-list", 320, queueTitle, t.Card.Padding, func() {
			queueList := ui.Column().Key("sidebar-queue-list").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic))
			qItems := beginStaggerList(queueList, 0)
			queueList.Children(func() {
				for _, raw := range activeTasks {
					task := raw
					qItems.item("sidebar-queue-"+task.TaskId, func() {
						s.renderSidebarQueueItem(rt, task, statusMinW)
					})
				}
				qItems.end()
			})
		})
		outlineButton(tr("sidebar.status.open_benchmarks")).Style(style.AlignSelf(style.Start)).OnClick(func() {
			s.navigateTo("benchmarks", "")
			close()
			s.notify()
		})
	})
}
