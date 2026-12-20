package pages

import (
	"cmp"
	"fmt"
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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
	kind        design.StateKind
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

func (s *viewState) sidebarStatusArea() {
	s.sidebarEnvironmentRow()
	s.sidebarHardwareRow()
	s.sidebarServiceRow()
	s.sidebarQueueRow()
	s.sidebarDownloadRow()
	s.sidebarTunnelRow()
}

func (s *viewState) sidebarServiceRow() {
	if s.remoteView() {
		s.sidebarRemoteServiceRow()
		return
	}
	q := s.queueActivity()
	active, exited := s.activeManagedServices(), s.effectiveExitedNotices()
	sum := s.buildSidebarServiceSummary(active, len(exited))
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-engine-status", label: sum.label, ariaLabel: sum.aria, badgeText: sum.badgeText,
		dot:      !sum.exitedAlert && sum.badgeText == "" && sum.runningLike,
		dotPulse: !sum.exitedAlert && sum.runningLike,
		kind:     sum.kind, highlight: sum.highlight, progress: -1, popWidth: currentTheme().Space(92), onClick: sum.onClick,
		leadingWith: func(hovered bool) { renderSidebarServiceLeading(sum, hovered) },
		open:        &s.sidebarServiceOpen,
		pop:         func(close func()) { s.renderSidebarServicePopover(active, q.active(), close) },
	})
}

func (s *viewState) sidebarManagedServicesPopover(active []core.EngineState, runActive bool, close func()) {
	t := design.TokensOf()
	title := trf("sidebar.popover.title", "count", len(active))
	vStack(t.Space.Rel.Tight, func() {
		heading(title, 3)
		verticalFadeScrollBleed("sidebar-svc-list", 320, title, t.Card.Padding, func() {
			listHost := ui.Column().Key("sidebar-svc-list").Style(style.Width(style.Fill), style.Gap(0))
			items := design.BeginStaggerListKeyed("sidebar-status-services-list", 0)
			listHost.Children(func() {
				for idx, svc := range active {
					idx, svc := idx, svc
					items.Item("sidebar-svc-"+serviceKey(svc), func() {
						modelName := s.serviceModelTitle(svc)
						uiURL, canOpen, _ := serviceWebUIInfo(svc)
						_, hasEndpoint := serviceEndpointDisplay(svc)
						ui.Column().Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
							if idx > 0 {
								cardDivider()
							}
							ui.Column().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, 0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
								hRow(t.Space.Rel.Atomic, func() {
									truncTextMiddle(modelName, t.Type.Caption, 700, t.Color.FgPrimary, false).Style(style.Grow(1))
									if svc.LANAccess {
										smBadge(tr("services.card.badge.lan"), design.StateWarning, badgeSoft)
									}
									if svc.Port > 0 {
										captionNum(fmt.Sprintf(":%d", svc.Port)).Style(style.SingleLine(true), style.NoShrink(true))
									}
								}).Style(style.MinWidth(0))
								design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
									if canOpen {
										outlineIconButton(remixicon.ExternalLink, tr("common.web_ui")).
											Label(tr("common.web_ui") + " · " + modelName).OnClick(func() {
											s.openEngineWebUI(uiURL)
											s.notify()
										})
									}
									if hasEndpoint {
										outlineIconButton(remixicon.Copy, tr("common.copy")).
											Label(tr("common.copy") + " · " + modelName).OnClick(func() {
											s.copyServiceEndpoint(svc)
											s.notify()
										})
									}
									ui.Box().Style(style.Grow(1))
									dangerIconButton(remixicon.Square, tr("common.stop")).
										Label(tr("common.stop") + " · " + modelName).Disabled(!s.serviceStopEnabled(svc, runActive)).
										OnClick(func() {
											if svc.ServiceID != "" {
												s.pendingDestructive = s.destructiveRequestFor(destructiveOption{kind: destructiveStopService, id: svc.ServiceID})
											} else {
												s.pendingDestructive = s.destructiveRequestFor(destructiveOption{kind: destructiveStopEngine, id: "header"})
											}
											close()
											s.notify()
										})
								})
							})
						})
					})
				}
				items.End()
			})
		})
	})
}

func sidebarQueueBadgeMinWidth(current string) float32 {
	t := design.TokensOf()
	fontSize := currentTheme().Rem(.86)
	var maxW float32
	for _, sample := range []string{
		current,
		tr("sidebar.status.queue_preparing"),
		trf("sidebar.status.queue_running", "running", 99),
		trf("sidebar.status.queue_running_waiting", "running", 99, "waiting", 99),
	} {
		maxW = max(maxW, tabularSampleWidth(sample, fontSize, 400))
	}
	return maxW + t.Space.Rel.Tight*2 + 2
}

func sidebarQueueTaskStatusMinWidth() float32 {
	c := ui.Current()
	t, loc := design.TokensOf(), design.ContextLocale()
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
		maxW = max(maxW, tabularSampleWidth(sample, t.Type.Caption, 400))
	}
	return min(maxW, max(float32(108), c.Theme().Space(30)))
}

func (s *viewState) sidebarQueueRow() {
	c := ui.Current()
	rt := s.activeRuntimeSlice()
	q, activeTasks := s.runtimeQueueState(rt)
	preparingRaw := !rt.IsRemote && s.busy
	preparing := preparingRaw
	if !design.MotionInstant() {
		if host := c.Root(); host.Valid() {
			preparing = delayedVisible(host, "sidebar-queue-preparing", preparingRaw)
		}
	}
	if !q.active() && !preparing {
		return
	}
	label := sidebarQueueLabel(q)
	badgeText := pick(q.running+q.waiting > 0, fmt.Sprintf("%d", q.running+q.waiting), "")
	s.sidebarStatusRow(sidebarStatusSpec{
		key: pick(rt.IsRemote, "sidebar-remote-queue-status", "sidebar-queue-status"), label: label, ariaLabel: label,
		badgeText: badgeText, kind: design.StateActive, progress: -1,
		leading: func() { sidebarQueueLeading((rt.Online && q.running > 0) || preparing) },
		open:    &s.sidebarQueueOpen,
		pop:     func(close func()) { s.renderSidebarQueuePopover(rt, activeTasks, label, close) },
	})
}

func (s *viewState) sidebarDownloadRow() {
	n := s.activeDownloadCount()
	if n <= 0 {
		return
	}
	label, pct := trf("sidebar.status.downloads_active", "count", n), s.activeDownloadProgress()
	tip := label
	if pct >= 0 {
		tip = fmt.Sprintf("%s · %d%%", label, int(pct*100))
	}
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-download-status", label: tip, ariaLabel: label,
		badgeText: fmt.Sprintf("%d", n), kind: design.StateActive, progress: pct,
		leading: func() {
			design.Icon(remixicon.Download).Style(style.Width(15), style.Height(15), style.TextColor(design.TokensOf().State.ForKind(design.StateActive))).Role(ui.RoleNone)
		},
		open: &s.sidebarDownloadOpen,
		pop: func(close func()) {
			ui.Text(label)
			button(tr("sidebar.status.open_downloads")).Style(style.AlignSelf(style.Start)).OnClick(func() {
				s.navigateTo(s.downloadsPage(), "")
				close()
				s.notify()
			})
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

func sidebarStatusAnchorBg(anchor ui.Element, sp sidebarStatusSpec, isOpen bool) {
	t, scale := design.TokensOf(), design.StateScale(sp.kind)
	var attrs []style.Attr
	switch {
	case sp.highlight:
		attrs = append(attrs, style.Background(scale.SubtleBg))
	case isOpen:
		attrs = append(attrs, style.Background(t.Color.SurfaceHover))
	default:
		attrs = append(attrs, style.Hover(style.Background(t.Color.SurfaceHover)))
	}
	attrs = append(attrs, style.Pressed(style.Background(t.Color.SurfacePressed)))
	anchor.Style(attrs...)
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

func renderSidebarStatusContent(sp sidebarStatusSpec, activeHover bool) {
	t, theme := design.TokensOf(), currentTheme()
	if sp.leadingWith != nil {
		sp.leadingWith(activeHover)
	} else if sp.leading != nil {
		sp.leading()
	}
	if sp.badgeText != "" {
		badgeBg := design.StateScale(sp.kind).Solid
		if badgeBg.A == 0 {
			badgeBg = design.TokensOf().State.ForKind(sp.kind)
		}
		ui.Box().Style(style.Position(style.Absolute), style.Top(1), style.Right(1), style.MinWidth(14), style.MinHeight(max(float32(14), theme.Rem(1.1))), style.Padding(0, t.Space.Rel.Atomic), style.Radius(t.Radius.Full), style.Background(badgeBg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			ui.Text(sp.badgeText).Style(style.FontSize(theme.Rem(.68)), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.TextColor(solidContrastFg(badgeBg)), style.SingleLine(true))
		})
	} else if sp.dot {
		baseColor := design.TokensOf().State.ForKind(sp.kind)
		dotBox := ui.Box().Key("sidebar-status-dot-"+sp.key).Style(style.Position(style.Absolute), style.Top(4), style.Right(4), style.Width(7), style.Height(7), style.Radius(t.Radius.Full)).PassThrough(true)
		if sp.dotPulse && design.MotionAnimated() {
			periodMs := max(int64(1), design.MotionDuration(design.StatusDotPulseDuration).Milliseconds())
			dotBox.Draw(func(p *ui.Painter, r ui.Rect) {
				if r.W <= 0 || r.H <= 0 {
					return
				}
				col := p.Theme().Resolve(baseColor)
				alpha := float32(1)
				if !p.ReduceMotion() && !design.MotionInstant() {
					p.RepaintNext()
					ms := p.Now().UnixMilli() % periodMs
					if ms < 0 {
						ms += periodMs
					}
					phase := float64(ms) / float64(periodMs)
					alpha = 0.55 + 0.45*float32((math.Sin(phase*2*math.Pi)+1)/2)
				}
				p.Fill(r, col.Alpha(alpha), r.H/2)
			})
		} else {
			dotBox.Style(style.Background(baseColor))
		}
	}
	if sp.progress >= 0 {
		ui.Box().Style(style.Position(style.Absolute), style.Left(4), style.Right(4), style.Bottom(2)).Children(func() { progressBar(sp.progress, sp.label).Style(style.Height(2)) })
	}
}

func renderSidebarStatusPopover(anchor ui.Element, sp sidebarStatusSpec, aria string) {
	if sp.open == nil || sp.pop == nil {
		return
	}
	t, theme := design.TokensOf(), currentTheme()
	width := sp.popWidth
	if width <= 0 {
		width = theme.Space(78)
	}
	studioPopover(anchor, sp.open, popoverMotion{kind: design.MotionSubmenu, width: width}, func(panel ui.Element) {
		panel.Style(
			style.Margin(0, 0, 0, t.Space.Rel.Group),
			style.Width(width),
			style.MaxWidth(style.Percent(100)),
		).Label(trf("shell.header.status_panel_label", "label", aria))
		popoverBody(panel, func() {
			sp.pop(func() {
				*sp.open = false
				notifyActiveView()
			})
		})
	})
}

func (s *viewState) sidebarStatusRow(sp sidebarStatusSpec) {
	t := design.TokensOf()
	aria, tip := cmp.Or(sp.ariaLabel, sp.label), cmp.Or(sp.label, sp.ariaLabel)
	isOpen := sp.open != nil && *sp.open
	anchor := ui.Box().Key(sp.key).Group().Style(style.Width(sidebarFooterIconSize), style.Height(sidebarFooterIconSize), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), collapseTransition()).
		Role(ui.RoleButton).Focusable().Label(aria)
	sidebarStatusAnchorBg(anchor, sp, isOpen)
	anchor.OnClick(func() {
		s.handleSidebarStatusClick(sp)
		s.notify()
	})
	anchor.Children(func() { renderSidebarStatusContent(sp, isOpen) })
	if !isOpen {
		design.Tooltip(anchor, tip)
	}
	renderSidebarStatusPopover(anchor, sp, aria)
}
