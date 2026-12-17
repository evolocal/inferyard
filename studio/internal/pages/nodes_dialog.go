package pages

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/remote"
)

func (s *viewState) nodesDialogs(c *ui.Context) {
	s.addNodeDialog(c)
	s.renderNodeConfigDrawer(c)
	s.renderRemoveNodeDialog(c)
	s.renderAddRemoteDirDialog(c)
	s.renderNodeConfigCleanupDialog(c)
	s.remoteLogDialog(c)
	s.nodeCleanupDialogs(c)
}

func pairingSessionActive(session *remote.PairingSession) bool {
	return session != nil && (session.ExpiresAt.IsZero() || time.Now().Before(session.ExpiresAt))
}

var pairingNetworkKeys = map[string]string{
	"LAN": "common.lan", "Tailscale": "nodes.pairing.net.tailscale",
	"mDNS": "nodes.pairing.net.mdns", "Public": "nodes.pairing.net.public", "DNS": "nodes.pairing.net.dns",
}

func pairingNetworkLabel(c *ui.Context, kind string) string {
	if key, ok := pairingNetworkKeys[kind]; ok {
		return tr(c, key)
	}
	return kind
}

func pairingCandidateLabel(c *ui.Context, cand remote.PairingCandidate) string {
	if label := pairingNetworkLabel(c, cand.Network); label != "" {
		return label + " · " + cand.Host
	}
	return cand.Host
}

func cliCommandNeedsHubPicker(session *remote.PairingSession) bool {
	return session != nil && len(session.Candidates) > 1 && strings.Contains(session.Candidates[0].CLICommand, "--hub ")
}

func resolvedCLICommand(session *remote.PairingSession, candidateIdx int) string {
	if session == nil {
		return ""
	}
	if len(session.Candidates) > 0 {
		idx := max(0, min(candidateIdx, len(session.Candidates)-1))
		if cmd := strings.TrimSpace(session.Candidates[idx].CLICommand); cmd != "" {
			return cmd
		}
	}
	if cmd := strings.TrimSpace(session.CLICommand); cmd != "" {
		return cmd
	}
	if code := pick(session.FormattedCode != "", session.FormattedCode, session.Code); code != "" {
		return "inferyardd node join " + code
	}
	return ""
}

func resolvedInstallCommand(session *remote.PairingSession, pairOS int, candidateIdx int) string {
	if session == nil {
		return ""
	}
	if len(session.Candidates) > 0 {
		cand := session.Candidates[max(0, min(candidateIdx, len(session.Candidates)-1))]
		return pick(pairOS == 1, cand.WindowsCommand, cand.UnixCommand)
	}
	return pick(pairOS == 1, session.WindowsCommand, session.UnixCommand)
}

func formatPairingCountdown(expiresAt time.Time) string {
	if expiresAt.IsZero() {
		return ""
	}
	rem := max(0, int(time.Until(expiresAt).Round(time.Second).Seconds()))
	return fmt.Sprintf("%02d:%02d", rem/60, rem%60)
}

func (s *viewState) addNodeDialog(c *ui.Context) {
	t := tokens(c)
	title := tr(c, "nodes.dialog.title")
	studioDialog(c.Key("add-node-dialog"), &s.nodes.addOpen, components.DialogOptions{Label: title}, func(panel ui.Element) {
		panel.Width(c.Theme().Space(146)).MaxWidthPercent(92)
		hasReq := len(s.nodes.pairingRequests) > 0
		design.DialogScrollScaffold(c, "add-node-dialog-scroll",
			func() {
				hRow(c, t.Space.Rel.Tight, func() {
					titleEl := heading(c, title, 2).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
					studioTooltipIfTruncated(c, titleEl, title, title, t.Type.CardTitle, true)
					if !hasReq && pairingSessionActive(s.nodes.pairing) && s.nodes.pairing.FormattedCode != "" {
						smBadge(c, s.nodes.pairing.FormattedCode, stateActive, badgeSoft)
					}
				}).MinWidth(0).MinHeight(badgeRowMinHeight(c))
			},
			func() {
				if hasReq {
					s.pairingConfirmationCard(c, s.nodes.pairingRequests[0])
					return
				}
				s.pairingNodeForm(c)
			},
			func() {
				if hasReq {
					req := s.nodes.pairingRequests[0]
					dangerButton(c, tr(c, "nodes.pairing.reject")).OnClick(func() { s.submitPairingDecision(req, remote.PairingReject) })
					primaryButton(c, tr(c, "nodes.pairing.approve")).OnClick(func() { s.submitPairingDecision(req, remote.PairingApprove) })
					return
				}
				button(c, tr(c, "common.close")).OnClick(func() { s.nodes.addOpen = false })
			},
		)
	})
}

func (s *viewState) pairingNodeForm(c *ui.Context) {
	t := tokens(c)
	session := s.nodes.pairing
	active := pairingSessionActive(session)

	segmentedField(c, tr(c, "nodes.pairing.mode_label"), "", &s.nodes.pairMode, []components.NativeSelectOption[int]{
		{Value: 0, Label: tr(c, "nodes.pairing.mode_cli")},
		{Value: 1, Label: tr(c, "nodes.pairing.mode_install")},
	})

	instrText := tr(c, pick(s.nodes.pairMode == 0, "nodes.pairing.cli_instructions", "nodes.pairing.install_instructions"))
	hWrap(c, t.Space.Rel.Tight, func() {
		prettyText(c, instrText).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).Grow(1).MinWidth(180)
		if s.nodes.pairMode == 0 && cliCommandNeedsHubPicker(session) {
			s.pairingNetworkPicker(c, session.Candidates)
		}
	}).MinHeight(t.Control.MD)
	collapseReveal(c, "pairing-os-controls", s.nodes.pairMode != 0, 0, func() {
		hWrap(c, t.Space.Rel.Tight, func() {
			secondaryCaption(c, tr(c, "nodes.pairing.os_label")).SingleLine().Role(ui.RoleNone)
			segmentedControl(c, tr(c, "nodes.pairing.os_label"), &s.nodes.pairOS, []components.NativeSelectOption[int]{
				{Value: 0, Label: "macOS / Linux"},
				{Value: 1, Label: "Windows"},
			})
			if session != nil && len(session.Candidates) > 1 {
				ui.Box(c).Grow(1)
				s.pairingNetworkPicker(c, session.Candidates)
			}
		})
	})
	command := ""
	if active {
		if s.nodes.pairMode == 0 {
			command = resolvedCLICommand(session, s.nodes.pairCandidateIdx)
		} else {
			command = resolvedInstallCommand(session, s.nodes.pairOS, s.nodes.pairCandidateIdx)
		}
	}

	s.pairingCommandBar(c, command)
	collapseReveal(c, "pairing-error", s.nodes.pairingErr != nil, 0, func() {
		errorView(c, s.nodes.pairingErr)
	})
	s.pairingStatusStrip(c, session, active)
}

func (s *viewState) pairingNetworkPicker(c *ui.Context, candidates []remote.PairingCandidate) {
	t := tokens(c)
	idx := max(0, min(s.nodes.pairCandidateIdx, len(candidates)-1))
	pickerLabel := tr(c, "nodes.pairing.network_label")
	ui.Row(c).MaxWidthPercent(100).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
		secondaryCaption(c, pickerLabel).SingleLine().Shrink(0).Role(ui.RoleNone)
		sel := studioSelect(c.Key("pairing-network-select"), &idx)
		current := pairingCandidateLabel(c, candidates[idx])
		var curTxt ui.Element
		sel.Trigger.Width(220).Shrink(1).MinWidth(0).MaxWidthPercent(100).Label(pickerLabel).Value(current).Children(func() {
			hRow(c, t.Space.Rel.Atomic, func() {
				components.Icon(c, remixicon.Globe).Size(13, 13).Shrink(0).TextColor(t.Color.FgSecondary).Role(ui.RoleNone)
				curTxt = ui.Text(c, current).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
			}).MinWidth(0)
		})
		tooltipOnParentIfTruncated(c, sel.Trigger, curTxt, current, t.Type.Caption, 400)
		sel.Popup(func(panel ui.Element) {
			winW, _ := c.Size()
			panel.MinWidth(180).MaxWidth(max(float32(220), min(float32(420), winW-32)))
			verticalFadeScroll(c, "pairing-network", 220, pickerLabel, func() {
				for i, cand := range candidates {
					label := pairingCandidateLabel(c, cand)
					item := sel.Item(i).Label(label)
					var overflowed bool
					item.Children(func() { _, overflowed = studioSelectItemRowFaded(c, label, i == idx, false) })
					if overflowed {
						studioTooltip(c, item, label)
					}
				}
			})
		})
		if sel.Trigger.Changed() {
			s.nodes.pairCandidateIdx = idx
		}
	})
}

func (s *viewState) nodeCopyCommandStrip(c *ui.Context, command, copyTipKey string, padY float32, truncateMiddle bool) {
	t := tokens(c)
	remCopy := s.nodes.copiedUntil.Sub(s.currentTime())
	copied := command != "" && s.nodes.copiedCommand == command && remCopy > 0
	if copied {
		c.After(remCopy + 10*time.Millisecond)
	}
	copyIcon := pick(copied, remixicon.Check, remixicon.Copy)
	applyMaterial(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(padY, t.Space.Inset.NestedX).Radius(t.Radius.Control).Border(1, t.Color.BorderSubtle), materialSunken).Children(func() {
		cmdDisplay := pick(command != "", command, "—")
		cmdColor := pick(command != "", t.Color.FgPrimary, t.Color.FgTertiary)
		val := ui.Text(c, cmdDisplay).FontSize(t.Type.Body).FontFeatures("tnum").
			TextColor(cmdColor).Grow(1).MinWidth(0).SingleLine().Selectable()
		if truncateMiddle {
			val.TruncateMiddle()
		}
		if command != "" {
			studioTooltipIfTruncated(c, val, cmdDisplay, command, t.Type.Body, false)
		}
		outlineIconButton(c, copyIcon, tr(c, copyTipKey)).Disabled(command == "").OnClick(func() { s.copyNodeText(c, command) })
	})
}

func (s *viewState) pairingCommandBar(c *ui.Context, command string) {
	ui.Box(c.Key("pairing-command-bar")).FillWidth().MinWidth(0).Transition(siblingPositionTransition(c)).Children(func() {
		s.nodeCopyCommandStrip(c, command, "nodes.pairing.copy", tokens(c).Space.Inset.NestedY, true)
	})
}

func (s *viewState) pairingStatusStrip(c *ui.Context, session *remote.PairingSession, active bool) {
	t := tokens(c)
	if active && session != nil && !session.ExpiresAt.IsZero() {
		if rem := time.Until(session.ExpiresAt); rem > 0 {
			wait := rem % time.Second
			if wait <= 0 {
				wait = time.Second
			}
			c.After(min(rem+10*time.Millisecond, wait))
		}
	}
	stripMinH := max(t.Control.MD, max(t.Control.SM, captionLineHeight(c)*2)) + t.Space.Rel.Atomic*2
	applyMaterial(c, ui.Row(c.Key("pairing-status-strip")).FillWidth().MinHeight(stripMinH).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedX).Radius(t.Radius.Control).
		Transition(siblingPositionTransition(c)), materialSunken).Children(func() {
		if active && session != nil {
			ui.Box(c).Size(16, 16).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				dotLoader(c, dots.PatternRadar, 16, stateColor(c, stateActive), "")
			})
			waitText := trf(c, "nodes.pairing.waiting", "code", session.FormattedCode)
			truncText(c, waitText, t.Type.Caption, 400, t.Color.FgPrimary, true).Grow(1)
			if countdown := formatPairingCountdown(session.ExpiresAt); countdown != "" {
				captionNum(c, countdown).Shrink(0).SingleLine()
			}
		} else if s.nodes.pairingLoading {
			ui.Box(c).Size(16, 16).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				dotLoader(c, dots.PatternRadar, 16, stateColor(c, stateActive), "")
			})
			truncText(c, tr(c, "common.dots.loading"), t.Type.Caption, 400, t.Color.FgSecondary, false).Grow(1)
		} else {
			ui.Box(c).Size(16, 16).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				components.Icon(c, remixicon.Clock).Size(15, 15).Shrink(0).TextColor(stateColor(c, stateWarning))
			})
			prettyText(c, tr(c, "nodes.pairing.expired")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).Grow(1).MinWidth(0)
		}
		outlineIconButton(c, remixicon.RefreshCw, tr(c, "nodes.pairing.refresh")).Disabled(s.nodes.pairingLoading).OnClick(s.refreshNodePairing)
	})
}

func (s *viewState) pairingConfirmationCard(c *ui.Context, request remote.PairingRequest) {
	t := tokens(c)
	if s.nodes.approveRequestID != request.RequestID {
		s.nodes.approveRequestID = request.RequestID
		s.nodes.approveDisplayName = request.Hostname
	}
	hardware := core.FormatNodeHardwareSummary(request.HardwareSummary, request.DeviceSnapshot)
	meta := joinParts(appendNonEmpty(nil, strings.TrimSpace(request.OS+" "+request.Arch), hardware))
	sourceText := trf(c, "nodes.pairing.source_ip_only", "ip", request.SourceIP)
	if strings.TrimSpace(request.SourceHint) != "" {
		sourceText = trf(c, "nodes.pairing.source", "ip", request.SourceIP, "network", request.SourceHint)
	}

	applyMaterial(c, ui.Column(c).FillWidth().Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedX).
		Radius(t.Radius.Control).Border(1, stateColor(c, stateSuccess)), materialSunken).Children(func() {
		hRow(c, t.Space.Rel.Tight, func() {
			dotMatrix(c, dotMatrixOptions{
				Key: "pairing-confirm-dots-" + request.RequestID, Pattern: dots.PatternCheck,
				Lattice: dots.LatticeCircle, Size: 18, Grid: dotStatusGrid(18),
				Color: stateColor(c, stateSuccess), Enter: true, Morph: dots.MorphFly, Decorative: true,
			})
			renderBrandOSIcon(c, request.OS, 16, t.Color.FgPrimary)
			truncText(c, request.Hostname, t.Type.CardTitle, 700, t.Color.FgPrimary, false).Grow(1)
			smBadge(c, request.FormattedCode, stateInfo, badgeSoft)
		})
		if meta != "" {
			if svg, _ := resolveBrandHardwareIcon(hardware); svg != nil {
				hRow(c, t.Space.Rel.Atomic, func() {
					renderBrandHardwareIcon(c, hardware, 13, remixicon.Cpu, t.Color.FgSecondary)
					ui.Text(c, meta).FontSize(t.Type.Caption).FontFeatures("tnum").Grow(1).MinWidth(0)
				}).MinWidth(0)
			} else {
				ui.Text(c, meta).FontSize(t.Type.Caption).FontFeatures("tnum")
			}
		}
		captionNum(c, sourceText)
	})
	monoFieldWithSubmit(c, tr(c, "nodes.pairing.display_name"), "", tr(c, "nodes.pairing.display_name_placeholder"), "", &s.nodes.approveDisplayName, func() {
		if !s.busy {
			s.submitPairingDecision(request, remote.PairingApprove)
		}
	})
	collapseReveal(c, "pairing-confirm-error", s.nodes.pairingErr != nil, 0, func() {
		errorView(c, s.nodes.pairingErr)
	})
}

func (s *viewState) remoteLogDialog(c *ui.Context) {
	t := tokens(c)
	studioDialog(c.Key("remote-log-dialog"), &s.nodes.logOpen, components.DialogOptions{Label: s.nodes.logTitle}, func(panel ui.Element) {
		panel.Width(c.Theme().Space(150)).MaxWidthPercent(92)
		_, winH := c.Size()
		logH := min(float32(420), max(float32(220), winH*0.52))
		if winH > 0 {
			logH = min(logH, max(float32(140), winH-160))
		}
		ui.Column(c).FillWidth().MinWidth(0).Shrink(0).Children(func() {
			titleEl := heading(c, s.nodes.logTitle, 2).FillWidth().MinWidth(0).SingleLine().TruncateMiddle()
			studioTooltipIfTruncated(c, titleEl, s.nodes.logTitle, s.nodes.logTitle, t.Type.CardTitle, true)
		})
		frame := applyMaterial(c, ui.Column(c.Key("remote-log-scroll-frame")).FillWidth().Grow(1).Height(logH).MinHeight(logH).Clip(), materialSunken)
		logScroll := ui.Local(frame, "remote-log-scroll-st", func() ui.ScrollState { return ui.ScrollState{} })
		logProbed := ui.Local(frame, "remote-log-probed", func() bool { return false })
		if !*logProbed {
			*logProbed = true
			c.After(time.Millisecond)
		}
		padR := pick(logScroll.MaxY > 0.5, scrollbarGutter, float32(0))
		padB := pick(logScroll.MaxX > 0.5, scrollbarGutter, float32(0))
		frame.Children(func() {
			sc := ui.ScrollBoth(c.Key("remote-log-scroll")).FillWidth().Grow(1).MinHeight(0).
				TrackScroll(logScroll).Scrollbars(false)
			if padR > 0 || padB > 0 {
				sc.BorderWidth(0, padR, padB, 0).BorderColor(ui.Transparent)
			}
			sc.Children(func() {
				ui.Column(c).Padding(t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.NestedX).Children(func() {
					ui.Text(c, s.nodes.logText).Font("monospace").FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).NoWrap().Selectable()
				})
			})
			design.RenderOverlayScrollbars(c, frame, sc, design.OverlayScrollbarOptions{
				Key:          "remote-log",
				Scroll:       logScroll,
				Vertical:     true,
				Horizontal:   true,
				HitZoneWidth: scrollbarGutter,
				SurfaceColor: t.Color.Sunken,
			})
		})
		cardDivider(c)
		dialogActionsRow(c, func() {
			outlineButton(c, tr(c, "common.copy")).Disabled(s.nodes.logText == "").OnClick(func() { s.copyNodeText(c, s.nodes.logText) })
			button(c, tr(c, "common.close")).OnClick(func() { s.nodes.logOpen = false })
		}).Shrink(0)
	})
}

func (s *viewState) copyNodeText(c *ui.Context, value string) {
	if value == "" {
		return
	}
	s.nodes.copiedCommand = value
	s.nodes.copiedUntil = s.nodeCopyTime(value).Add(1500 * time.Millisecond)
	s.copyToClipboardKeys(c, value, "nodes.copied", "nodes.copy_failed")
}
