package pages

import (
	"cmp"
	"fmt"
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type queueActivity struct{ running, waiting int }

func (q queueActivity) active() bool { return q.running+q.waiting > 0 }

func (s *viewState) runtimeQueueState(rt core.NodeRuntimeSlice) (q queueActivity, activeTasks []core.RunTask) {
	var localSpeed *speedTask
	if !rt.IsRemote {
		localSpeed = s.localSpeedCurrent()
	}
	speedListed := false
	for _, task := range rt.Tasks {
		if terminal(task.State) {
			continue
		}
		activeTasks = append(activeTasks, task)
		if task.Queued || task.State == "queued" {
			q.waiting++
		} else {
			q.running++
		}
		speedListed = speedListed || (localSpeed != nil && task.TaskId == localSpeed.id)
	}
	if !speedListed && localSpeed != nil && localSpeed.active() {
		if localSpeed.stage == speedQueued {
			q.waiting++
		} else {
			q.running++
		}
	}
	return q, activeTasks
}

func (s *viewState) queueActivity() queueActivity {
	if s.nodeReadAPI() != nil {
		if snap, ok := s.runtimeRead.guard.CurrentFor(core.LocalNodeID); ok {
			q, _ := s.runtimeQueueState(snap)
			return q
		}
	}
	q, _ := s.runtimeQueueState(core.ProjectLocalRuntimeSlice(core.LocalNodeID, s.managedServices, s.engineState, s.localExitedNotices(), s.tasks))
	return q
}

const sidebarFooterIconSize float32 = 30

type sidebarStatusSpec struct {
	key         string
	label       string
	ariaLabel   string
	badgeText   string
	dot         bool
	dotPulse    bool
	kind        stateKind
	highlight   bool
	progress    float64
	popWidth    float32
	leading     func()
	leadingWith func(hovered bool)
	onClick     func()
	open        *bool
	pop         func(close func())
}

func (s *viewState) closeSidebarPopoversExcept(keep *bool) {
	for _, flag := range []*bool{
		&s.sidebarEnvOpen, &s.libraryHwExpanded, &s.sidebarServiceOpen, &s.sidebarQueueOpen,
		&s.sidebarDownloadOpen, &s.nodes.tunnelsOpen, &s.notifications().bellOpen,
	} {
		if flag != keep {
			*flag = false
		}
	}
}

func (s *viewState) sidebarStatusArea(c *ui.Context) {
	s.sidebarEnvironmentRow(c)
	s.sidebarHardwareRow(c)
	s.sidebarServiceRow(c)
	s.sidebarQueueRow(c)
	s.sidebarDownloadRow(c)
	s.sidebarTunnelRow(c)
}

func (s *viewState) sidebarServiceRow(c *ui.Context) {
	if s.remoteView() {
		s.sidebarRemoteServiceRow(c)
		return
	}
	q := s.queueActivity()
	active, exited := s.activeManagedServices(), s.effectiveExitedNotices()
	sum := s.buildSidebarServiceSummary(c, active, len(exited))
	s.sidebarStatusRow(c, sidebarStatusSpec{
		key: "sidebar-engine-status", label: sum.label, ariaLabel: sum.aria, badgeText: sum.badgeText,
		dot:      !sum.exitedAlert && sum.badgeText == "" && sum.runningLike,
		dotPulse: !sum.exitedAlert && sum.runningLike,
		kind:     sum.kind, highlight: sum.highlight, progress: -1, popWidth: c.Theme().Space(92), onClick: sum.onClick,
		leadingWith: func(hovered bool) { renderSidebarServiceLeading(c, sum, hovered) },
		open:        &s.sidebarServiceOpen,
		pop:         func(close func()) { s.renderSidebarServicePopover(c, active, q.active(), close) },
	})
}

func (s *viewState) sidebarManagedServicesPopover(c *ui.Context, active []core.EngineState, runActive bool, close func()) {
	t := tokens(c)
	title := trf(c, "sidebar.popover.title", "count", len(active))
	vStack(c, t.Space.Rel.Tight, func() {
		heading(c, title, 3)
		verticalFadeScrollBleed(c, "sidebar-svc-list", 320, title, t.Card.Padding, func() {
			listHost := ui.Column(c.Key("sidebar-svc-list")).FillWidth().Gap(t.Space.Rel.Tight)
			items := beginStaggerList(c, listHost, 0)
			listHost.Children(func() {
				for _, svc := range active {
					items.item("sidebar-svc-"+serviceKey(svc), func() {
						modelName := s.serviceModelTitle(c, svc)
						uiURL, canOpen, _ := serviceWebUIInfo(svc)
						_, hasEndpoint := serviceEndpointDisplay(svc)
						applyMaterial(c, ui.Column(c).FillWidth().Padding(t.Space.Inset.NestedY).Gap(t.Space.Rel.Atomic), materialSunken).Children(func() {
							hRow(c, t.Space.Rel.Atomic, func() {
								truncTextMiddle(c, modelName, t.Type.Caption, 700, t.Color.FgPrimary, false).Grow(1)
								if svc.LANAccess {
									smBadge(c, tr(c, "services.card.badge.lan"), stateWarning, badgeSoft)
								}
								if svc.Port > 0 {
									captionNum(c, fmt.Sprintf(":%d", svc.Port)).SingleLine().Shrink(0)
								}
							}).MinWidth(0)
							studioTooltipGroup(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
								if canOpen {
									outlineIconButton(c, remixicon.ExternalLink, tr(c, "common.web_ui")).
										Label(tr(c, "common.web_ui") + " · " + modelName).OnClick(func() { s.openEngineWebUI(c, uiURL) })
								}
								if hasEndpoint {
									outlineIconButton(c, remixicon.Copy, tr(c, "common.copy")).
										Label(tr(c, "common.copy") + " · " + modelName).OnClick(func() { s.copyServiceEndpoint(c, svc) })
								}
								ui.Box(c).Grow(1)
								dangerIconButton(c, remixicon.Square, tr(c, "common.stop")).
									Label(tr(c, "common.stop") + " · " + modelName).Disabled(!s.serviceStopEnabled(svc, runActive)).
									OnClick(func() {
										if svc.ServiceID != "" {
											s.pendingDestructive = s.destructiveRequestFor(destructiveOption{kind: destructiveStopService, id: svc.ServiceID})
										} else {
											s.pendingDestructive = s.destructiveRequestFor(destructiveOption{kind: destructiveStopEngine, id: "header"})
										}
										close()
									})
							})
						})
					})
				}
				items.end()
			})
		})
	})
}

func sidebarQueueBadgeMinWidth(c *ui.Context, current string) float32 {
	t := tokens(c)
	fontSize := c.Theme().Rem(.86)
	var maxW float32
	for _, sample := range []string{
		current,
		tr(c, "sidebar.status.queue_preparing"),
		trf(c, "sidebar.status.queue_running", "running", 99),
		trf(c, "sidebar.status.queue_running_waiting", "running", 99, "waiting", 99),
	} {
		maxW = max(maxW, tabularSampleWidth(c, sample, fontSize, 400))
	}
	return maxW + t.Space.Rel.Tight*2 + 2
}

func sidebarQueueTaskStatusMinWidth(c *ui.Context) float32 {
	t, loc := tokens(c), contextLocale(c)
	var maxW float32
	for _, sample := range []string{
		stateLabelFor(loc, "starting"),
		stateLabelFor(loc, "running"),
		stateLabelFor(loc, "cancelling"),
		l10n.T(loc, "common.task.queued"),
		l10n.T(loc, "common.task.prep.switching_service"),
		l10n.T(loc, "common.task.prep.starting_engine"),
		l10n.T(loc, "common.task.prep.binding"),
	} {
		maxW = max(maxW, tabularSampleWidth(c, sample, t.Type.Caption, 400))
	}
	return min(maxW, max(float32(108), c.Theme().Space(30)))
}

func (s *viewState) sidebarQueueRow(c *ui.Context) {
	rt := s.activeRuntimeSlice()
	q, activeTasks := s.runtimeQueueState(rt)
	preparingRaw := !rt.IsRemote && s.busy
	preparing := preparingRaw
	if !design.MotionInstant(c) {
		if host := c.Root(); host.Valid() {
			preparing = delayedVisible(c, host, "sidebar-queue-preparing", preparingRaw)
		}
	}
	if !q.active() && !preparing {
		return
	}
	label := sidebarQueueLabel(c, q)
	badgeText := pick(q.running+q.waiting > 0, fmt.Sprintf("%d", q.running+q.waiting), "")
	s.sidebarStatusRow(c, sidebarStatusSpec{
		key: pick(rt.IsRemote, "sidebar-remote-queue-status", "sidebar-queue-status"), label: label, ariaLabel: label,
		badgeText: badgeText, kind: stateActive, progress: -1,
		leading: func() { sidebarQueueLeading(c, (rt.Online && q.running > 0) || preparing) },
		open:    &s.sidebarQueueOpen,
		pop:     func(close func()) { s.renderSidebarQueuePopover(c, rt, activeTasks, label, close) },
	})
}

func (s *viewState) sidebarDownloadRow(c *ui.Context) {
	n := s.activeDownloadCount()
	if n <= 0 {
		return
	}
	label, pct := trf(c, "sidebar.status.downloads_active", "count", n), s.activeDownloadProgress()
	tip := label
	if pct >= 0 {
		tip = fmt.Sprintf("%s · %d%%", label, int(pct*100))
	}
	s.sidebarStatusRow(c, sidebarStatusSpec{
		key: "sidebar-download-status", label: tip, ariaLabel: label,
		badgeText: fmt.Sprintf("%d", n), kind: stateActive, progress: pct,
		leading: func() {
			components.Icon(c, remixicon.Download).Size(15, 15).TextColor(stateColor(c, stateActive)).Role(ui.RoleNone)
		},
		open: &s.sidebarDownloadOpen,
		pop: func(close func()) {
			ui.Text(c, label)
			button(c, tr(c, "sidebar.status.open_downloads")).AlignSelf(ui.Start).OnClick(func() { s.navigateTo(s.downloadsPage(), ""); close() })
		},
	})
}

func (s *viewState) activeDownloadProgress() float64 {
	var total, done int64
	hasBytes := false
	for _, task := range s.downloads {
		if task.State == "downloading" && task.TotalBytes != nil && *task.TotalBytes > 0 {
			hasBytes = true
			total += *task.TotalBytes
			done += task.DownloadedBytes
		}
	}
	if !hasBytes || total <= 0 {
		return -1
	}
	return max(0.0, min(1.0, float64(done)/float64(total)))
}

func sidebarStatusAnchorBg(c *ui.Context, anchor ui.Element, sp sidebarStatusSpec, activeHover bool) {
	t, scale := tokens(c), stateScale(c, sp.kind)
	switch {
	case anchor.Pressed():
		anchor.Background(t.Color.SurfacePressed)
	case sp.highlight:
		anchor.Background(scale.SubtleBg)
	case activeHover:
		anchor.Background(t.Color.SurfaceHover)
	}
}

func (s *viewState) handleSidebarStatusClick(sp sidebarStatusSpec) {
	if sp.onClick != nil {
		s.closeSidebarPopoversExcept(nil)
		sp.onClick()
		return
	}
	if sp.open != nil && sp.pop != nil {
		next := !*sp.open
		s.closeSidebarPopoversExcept(sp.open)
		*sp.open = next
	}
}

func renderSidebarStatusContent(c *ui.Context, sp sidebarStatusSpec, activeHover bool) {
	t, theme := tokens(c), c.Theme()
	if sp.leadingWith != nil {
		sp.leadingWith(activeHover)
	} else if sp.leading != nil {
		sp.leading()
	}
	if sp.badgeText != "" {
		badgeBg := stateScale(c, sp.kind).Solid
		if badgeBg.A == 0 {
			badgeBg = stateColor(c, sp.kind)
		}
		ui.Box(c).Absolute().Top(1).Right(1).MinWidth(14).MinHeight(max(float32(14), theme.Rem(1.1))).Padding(0, t.Space.Rel.Atomic).Radius(t.Radius.Full).
			Background(badgeBg).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			ui.Text(c, sp.badgeText).FontSize(theme.Rem(.68)).Bold().FontFeatures("tnum").TextColor(solidContrastFg(badgeBg)).SingleLine()
		})
	} else if sp.dot {
		dotBox := ui.Box(c).Absolute().Top(4).Right(4).Size(7, 7).Radius(t.Radius.Full).Background(stateColor(c, sp.kind))
		if sp.dotPulse && motionAnimated(c) {
			phase := dotBox.Loop(sp.key+"-pulse", motionDuration(c, statusDotPulseDuration), ui.Linear)
			dotBox.Opacity(.55 + .45*float32((math.Sin(float64(phase)*2*math.Pi)+1)/2))
		}
	}
	if sp.progress >= 0 {
		ui.Box(c).Absolute().Left(4).Right(4).Bottom(2).Children(func() { progressBar(c, sp.progress, sp.label).Height(2) })
	}
}

func renderSidebarStatusPopover(c *ui.Context, anchor ui.Element, sp sidebarStatusSpec, aria string) {
	if sp.open == nil || sp.pop == nil {
		return
	}
	t, theme := tokens(c), c.Theme()
	width := sp.popWidth
	if width <= 0 {
		width = theme.Space(78)
	}
	studioPopover(c, anchor, sp.open, popoverMotion{kind: motionSubmenu, width: width}, func(panel ui.Element) {
		panel.AttachTo(anchor, ui.AnchorTopRight, ui.AnchorBottomLeft).Margin(0, 0, 0, t.Space.Rel.Group).
			Width(width).MaxWidthPercent(100).Label(trf(c, "shell.header.status_panel_label", "label", aria))
		popoverBody(c, panel, func() { sp.pop(func() { *sp.open = false }) })
	})
}

func (s *viewState) sidebarStatusRow(c *ui.Context, sp sidebarStatusSpec) {
	t := tokens(c)
	aria, tip := cmp.Or(sp.ariaLabel, sp.label), cmp.Or(sp.label, sp.ariaLabel)
	isOpen := sp.open != nil && *sp.open
	anchor := ui.Box(c.Key(sp.key)).Size(sidebarFooterIconSize, sidebarFooterIconSize).
		Radius(t.Radius.Control).AlignItems(ui.Center).Justify(ui.Center).Shrink(0).
		Transition(collapseTransition(c)).Role(ui.RoleButton).Focusable().Label(aria)
	activeHover := anchor.Hovered() || anchor.Pressed() || isOpen
	sidebarStatusAnchorBg(c, anchor, sp, activeHover)
	if anchor.Clicked() {
		s.handleSidebarStatusClick(sp)
	}
	anchor.Children(func() { renderSidebarStatusContent(c, sp, activeHover) })
	if !isOpen {
		studioTooltip(c, anchor, tip)
	}
	renderSidebarStatusPopover(c, anchor, sp, aria)
}
