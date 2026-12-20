package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"time"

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
	kind        design.StateKind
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
		sum.kind, sum.highlight = design.StateDanger, true
		sum.label = pick(exitedCount > 1, trf("sidebar.status.services_exited_count", "count", exitedCount), tr("sidebar.status.service_exited"))
		sum.onClick = func() { s.navigateTo("services", "") }
		if exitedCount > 1 {
			sum.badgeText = fmt.Sprintf("%d", exitedCount)
		}
	case len(active) > 1:
		sum.kind = design.StateSuccess
		sum.label = trf("sidebar.status.services_running_count", "count", len(active))
		sum.badgeText = fmt.Sprintf("%d", len(active))
	default:
		sum.label, sum.highlight = sidebarSingleServiceLabel(state)
	}
	sum.aria = pick(exitedAlert || len(active) > 1, sum.label, trf("shell.header.engine_label", "status", stateLabelFor(design.ContextLocale(), state)))
	return sum
}

func renderSidebarServiceLeading(sum sidebarServiceSummary, hovered bool) {
	t := design.TokensOf()
	if sum.exitedAlert || sum.state == "failed" || sum.state == "orphaned" {
		design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.TextColor(design.TokensOf().State.ForKind(sum.kind))).Role(ui.RoleNone)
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
	t := design.TokensOf()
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
	t := design.TokensOf()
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
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
		queueTaskIndicator(isRunning)
		truncTextMiddle(title, t.Type.Caption, 400, t.Color.FgPrimary, false).Style(style.Grow(1))
		statusLabel := taskLabelFor(design.ContextLocale(), task)
		ui.Box().Style(style.Width(statusMinW), style.NoShrink(true), style.Align(style.End), style.Justify(style.Center)).Children(func() {
			statusEl := ui.Text(statusLabel).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.SingleLine(true))
			design.TooltipIfTruncated(statusEl, statusLabel, statusLabel, t.Type.Caption, false)
		})
	})
}

func (s *viewState) renderSidebarQueuePopover(rt core.NodeRuntimeSlice, activeTasks []core.RunTask, label string, close func()) {
	t := design.TokensOf()
	statusMinW := sidebarQueueTaskStatusMinWidth()
	vStack(t.Space.Rel.Tight, func() {
		queueTitle := tr("shell.header.task_queue")
		hRow(t.Space.Rel.Tight, func() {
			heading(queueTitle, 3).Style(style.Grow(1), style.MinWidth(0))
			smBadge(label, design.StateActive, badgeSoft).Style(style.MinWidth(sidebarQueueBadgeMinWidth(label)))
		})
		verticalFadeScrollBleed("sidebar-queue-list", 320, queueTitle, t.Card.Padding, func() {
			queueList := ui.Column().Key("sidebar-queue-list").Style(style.Width(style.Fill), style.Gap(0))
			qItems := design.BeginStaggerListKeyed("sidebar-status-queue-list", 0)
			queueList.Children(func() {
				for idx, raw := range activeTasks {
					idx, task := idx, raw
					qItems.Item("sidebar-queue-"+task.TaskId, func() {
						ui.Column().Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
							if idx > 0 {
								cardDivider()
							}
							s.renderSidebarQueueItem(rt, task, statusMinW)
						})
					})
				}
				qItems.End()
			})
		})
		outlineButton(tr("sidebar.status.open_benchmarks")).Style(style.AlignSelf(style.Start)).OnClick(func() {
			s.navigateTo("benchmarks", "")
			close()
			s.notify()
		})
	})
}

func (s *viewState) notificationBell(maxCanvasWidth float32) {
	t, theme, nc := design.TokensOf(), currentTheme(), s.notifications()
	unread := s.visibleAttentionUnreadCount()
	label := pick(unread > 0, trf("notif.bell_unread", "count", unread), tr("notif.title"))
	ui.Column().Key("notification-bell").Style(style.NoShrink(true)).Children(func() {
		anchorAttrs := []style.Attr{
			style.Width(sidebarFooterIconSize), style.Height(sidebarFooterIconSize),
			style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center),
			style.Hover(style.Background(style.Palette.Text.Alpha(0.08))),
			style.Pressed(style.Background(style.Palette.Text.Alpha(0.14))),
		}
		if nc.bellOpen {
			anchorAttrs = append(anchorAttrs, style.Background(style.Palette.Text.Alpha(0.10)))
		}
		hoveredSig := ui.NewSignal(false)
		anchor := ui.ButtonBase().Style(anchorAttrs...).Label(label).OnHover(hoveredSig.Set)
		anchor.Children(func() {
			ui.Dynamic(func() {
				iconColor := pick(unread > 0 || nc.bellOpen || hoveredSig.Get(), t.Color.FgPrimary, t.Color.FgSecondary)
				design.Icon(remixicon.Bell).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(iconColor)).Role(ui.RoleNone)
			})
			if unread > 0 {
				countText := pick(unread > 99, "99+", fmt.Sprintf("%d", unread))
				badgeBg := firstColor(design.PaletteFor(theme.Dark).Buttons.DangerSolid, t.Color.Danger.Solid)
				ui.Box().Style(style.Position(style.Absolute), style.Top(1), style.Right(1), style.MinWidth(14), style.Height(14), style.Padding(0, t.Space.Rel.Atomic), style.Radius(t.Radius.Full), style.Background(badgeBg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Text(countText).Style(style.FontSize(theme.Rem(.68)), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.TextColor(solidContrastFg(badgeBg)), style.SingleLine(true))
				})
			}
		})
		anchor.OnClick(func() {
			next := !nc.bellOpen
			s.closeSidebarPopoversExcept(&nc.bellOpen)
			nc.bellOpen = next
			if next {
				nc.markPassiveRead()
				s.syncWindowTitle()
			}
			s.notify()
		})
		if !nc.bellOpen {
			design.Tooltip(anchor, label)
		}
		popWidth := float32(344)
		if maxCanvasWidth > 0 {
			popWidth = min(popWidth, max(float32(200), maxCanvasWidth))
		}
		studioPopover(anchor, &nc.bellOpen, popoverMotion{kind: design.MotionSubmenu, width: popWidth}, func(panel ui.Element) {
			panel.Style(style.Margin(0, 0, 0, t.Space.Rel.Group), style.Padding(0), style.Gap(0), style.Width(popWidth), style.MaxWidth(style.Percent(100))).Label(tr("notif.list_label"))
			popoverBody(panel, func() { s.notificationInboxPanel() })
		}, ui.Placement{Side: ui.SideRight, Align: style.End, EdgeMargin: t.Space.Rel.Group})
	})
}

func (s *viewState) notificationInboxPanel() {
	t, inbox := design.TokensOf(), s.notifications().inboxItems()
	ui.Column().Key("notif-inbox-panel").Style(style.Width(style.Fill), style.MinHeight(140), sizeHeightTransition()).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			titleText := tr("notif.title")
			titleEl := ui.Text(titleText).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(3)
			design.TooltipIfTruncated(titleEl, titleText, titleText, t.Type.Body, true)
			if len(inbox) > 0 {
				inlineButton(design.ButtonGhost, tr("notif.mark_all_read")).OnClick(func() {
					s.markAllNotificationsRead()
					s.notify()
				})
			}
		}).Style(style.MinHeight(t.Control.SM), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))
		cardDivider()
		if len(inbox) == 0 {
			ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.Page, t.Space.Inset.Surface), style.Gap(t.Space.Rel.Tight)).Children(func() {
				ui.Box().Style(style.Width(36), style.Height(36), style.Radius(t.Radius.Full), style.Background(t.Color.Sunken), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					design.Icon(remixicon.Bell).Style(style.Width(16), style.Height(16), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
				})
				secondaryCaption(tr("notif.empty"))
			})
			return
		}
		scrollHost := ui.Column().Key("notif-inbox-scroll-host").Style(style.Width(style.Fill), style.MaxHeight(380))
		var scrollSt *ui.ScrollState
		if slot := pageWindowState("notif-inbox-scroll-state", ui.NewScrollState); slot != nil {
			scrollSt = *slot
		}
		if scrollSt == nil {
			scrollSt = ui.NewScrollState()
		}
		scrollHost.Children(func() {
			sc := ui.ScrollView().Key("notif-inbox-scroll").Style(style.Width(style.Fill), style.MaxHeight(380)).TrackScroll(scrollSt).Scrollbars(false)
			ui.Effect(func() {
				y, maxY, hostH := scrollSt.Y(), scrollSt.MaxY(), scrollHost.Size().Get().Height
				if hostH <= 0 {
					hostH = 380
				}
				fadeFrac := min(float32(0.14), max(float32(0.04), 18/hostH))
				if g, ok := verticalFadeMask(y > 1, maxY > 1 && y < maxY-1, fadeFrac); ok {
					sc.Mask(ui.Mask{Image: g})
				} else {
					sc.Mask()
				}
			})
			now := time.Now()
			anchors := make([]scrollGroupAnchor, 0, len(inbox))
			rowPadX := max(t.Space.Inset.Surface, scrollbarGutter)
			sc.Children(func() {
				listHost := ui.Column().Key("notif-inbox-list").Style(style.Width(style.Fill), style.Gap(0))
				items := design.BeginStaggerListKeyed("sidebar-notifications-list", 0)
				listHost.Children(func() {
					for idx, item := range inbox {
						idx, item := idx, item
						lbl := recencyGroupLabel(now, item.CreatedAt)
						items.Item("inbox-"+item.ID, func() {
							isAttention := !item.Read && notificationIsAttention(item.Kind, item.NeedsDecision)
							rowAttrs := []style.Attr{style.Width(style.Fill), style.Padding(t.Space.Inset.NestedX, rowPadX)}
							if isAttention {
								rowAttrs = append(rowAttrs, style.Background(t.Color.Sunken))
							}
							var rowEl ui.Element
							ui.Column().Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
								if idx > 0 {
									cardDivider()
								}
								rowEl = ui.Box().Style(rowAttrs...)
								rowEl.Children(func() { s.notificationCardInner(item, false) })
							})
							if lbl != "" {
								anchors = append(anchors, scrollGroupAnchor{label: lbl, target: rowEl})
							}
						})
					}
					items.End()
				})
			})
			design.RenderOverlayScrollbars(scrollHost, sc, design.OverlayScrollbarOptions{
				Key: "notif-inbox", Scroll: scrollSt, Vertical: true,
				SurfaceColor: t.Color.Elevated, GroupLabel: buildGroupLabelLookup(sc, scrollSt.Y, anchors),
			})
		})
	})
}
