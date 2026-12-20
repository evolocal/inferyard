package pages

import (
	"fmt"
	"strings"
	"time"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/remote"
)

func (s *viewState) nodesDialogs() {
	s.addNodeDialog()
	s.renderNodeConfigDrawer()
	s.renderRemoveNodeDialog()
	s.renderAddRemoteDirDialog()
	s.renderNodeConfigCleanupDialog()
	s.remoteLogDialog()
	s.nodeCleanupDialogs()
}

func pairingSessionActive(session *remote.PairingSession) bool {
	return session != nil && (session.ExpiresAt.IsZero() || time.Now().Before(session.ExpiresAt))
}

var pairingNetworkKeys = map[string]string{
	"LAN": "common.lan", "Tailscale": "nodes.pairing.net.tailscale",
	"mDNS": "nodes.pairing.net.mdns", "Public": "nodes.pairing.net.public", "DNS": "nodes.pairing.net.dns",
}

func pairingNetworkLabel(kind string) string {
	if key, ok := pairingNetworkKeys[kind]; ok {
		return tr(key)
	}
	return kind
}

func pairingCandidateLabel(cand remote.PairingCandidate) string {
	if label := pairingNetworkLabel(cand.Network); label != "" {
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

func (s *viewState) addNodeDialog() {
	t := design.TokensOf()
	title := tr("nodes.dialog.title")
	studioDialogWidth(&s.nodes.addOpen, design.DialogOptions{Label: title}, currentTheme().Space(146), func(panel ui.Element) {
		panel.Key("add-node-dialog").Style(style.MaxWidth(style.Percent(92)))
		hasReq := len(s.nodes.pairingRequests) > 0
		design.DialogScrollScaffold("add-node-dialog-scroll",
			func() {
				hRow(t.Space.Rel.Tight, func() {
					titleEl := heading(title, 2).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
					design.TooltipIfTruncated(titleEl, title, title, t.Type.CardTitle, true)
					if !hasReq && pairingSessionActive(s.nodes.pairing) && s.nodes.pairing.FormattedCode != "" {
						smBadge(s.nodes.pairing.FormattedCode, design.StateActive, badgeSoft)
					}
				}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
			},
			func() {
				if hasReq {
					s.pairingConfirmationCard(s.nodes.pairingRequests[0])
					return
				}
				s.pairingNodeForm()
			},
			func() {
				if hasReq {
					req := s.nodes.pairingRequests[0]
					dangerButton(tr("nodes.pairing.reject")).OnClick(func() { s.submitPairingDecision(req, remote.PairingReject); s.notify() })
					primaryButton(tr("nodes.pairing.approve")).OnClick(func() { s.submitPairingDecision(req, remote.PairingApprove); s.notify() })
					return
				}
				button(tr("common.close")).OnClick(func() { s.nodes.addOpen = false; s.notify() })
			},
		)
	})
}

func (s *viewState) pairingNodeForm() {
	t := design.TokensOf()
	session := s.nodes.pairing
	active := pairingSessionActive(session)

	segmentedField(tr("nodes.pairing.mode_label"), "", &s.nodes.pairMode, []design.NativeSelectOption[int]{
		{Value: 0, Label: tr("nodes.pairing.mode_cli")},
		{Value: 1, Label: tr("nodes.pairing.mode_install")},
	})

	instrText := tr(pick(s.nodes.pairMode == 0, "nodes.pairing.cli_instructions", "nodes.pairing.install_instructions"))
	hWrap(t.Space.Rel.Tight, func() {
		prettyText(instrText).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.Grow(1), style.MinWidth(180))
		if s.nodes.pairMode == 0 && cliCommandNeedsHubPicker(session) {
			s.pairingNetworkPicker(session.Candidates)
		}
	}).Style(style.MinHeight(t.Control.MD))
	collapseReveal("pairing-os-controls", s.nodes.pairMode != 0, 0, func() {
		hWrap(t.Space.Rel.Tight, func() {
			secondaryCaption(tr("nodes.pairing.os_label")).Style(style.SingleLine(true)).Role(ui.RoleNone)
			segmentedControl(tr("nodes.pairing.os_label"), &s.nodes.pairOS, []design.NativeSelectOption[int]{
				{Value: 0, Label: "macOS / Linux"},
				{Value: 1, Label: "Windows"},
			})
			if session != nil && len(session.Candidates) > 1 {
				ui.Box().Style(style.Grow(1))
				s.pairingNetworkPicker(session.Candidates)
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

	s.pairingCommandBar(command)
	collapseReveal("pairing-error", s.nodes.pairingErr != nil, 0, func() {
		errorView(s.nodes.pairingErr)
	})
	s.pairingStatusStrip(session, active)
}

func (s *viewState) pairingNetworkPicker(candidates []remote.PairingCandidate) {
	c := ui.Current()
	t := design.TokensOf()
	s.nodes.pairCandidateIdx = max(0, min(s.nodes.pairCandidateIdx, len(candidates)-1))
	idx := s.nodes.pairCandidateIdx
	pickerLabel := tr("nodes.pairing.network_label")
	ui.Row().Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		secondaryCaption(pickerLabel).Style(style.SingleLine(true), style.NoShrink(true)).Role(ui.RoleNone)
		sel := studioSelect(&s.nodes.pairCandidateIdx)
		current := pairingCandidateLabel(candidates[idx])
		var curTxt ui.Element
		sel.Trigger.Key("pairing-network-picker").
			Style(style.Width(220), style.Shrink(1), style.MinWidth(0), style.MaxWidth(style.Percent(100))).
			Label(pickerLabel).Value(current).Children(func() {
			hRow(t.Space.Rel.Atomic, func() {
				design.Icon(remixicon.Globe).Style(style.Width(13), style.Height(13), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
				curTxt = ui.Text(current).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
			}).Style(style.MinWidth(0))
		})
		tooltipOnParentIfTruncated(sel.Trigger, curTxt, current, t.Type.Caption, 400)
		sel.Popup(func(panel ui.Element) {
			winW := c.Size().Get().Width
			panel.Style(style.MinWidth(180), style.MaxWidth(max(float32(220), min(float32(420), winW-32))))
			verticalFadeScroll("pairing-network", 220, pickerLabel, func() {
				for i, cand := range candidates {
					label := pairingCandidateLabel(cand)
					item := sel.Item(i).Label(label)
					var overflowed bool
					item.Children(func() { _, overflowed = studioSelectItemRowFaded(label, i == idx, false) })
					if overflowed {
						design.Tooltip(item, label)
					}
				}
			})
		})
	})
}

func (s *viewState) nodeCopyCommandStrip(command, copyTipKey string, padY float32, truncateMiddle bool) {
	c := safeCurrentContext()
	t := design.TokensOf()
	remCopy := s.nodes.copiedUntil.Sub(s.currentTime())
	copied := command != "" && s.nodes.copiedCommand == command && remCopy > 0
	copiedSig := ui.NewSignal(copied)
	var cancelReset func()
	var wp weak.Pointer[ui.Context]
	if c != nil {
		wp = weak.Make(c)
	}
	scheduleReset := func(d time.Duration) {
		if cancelReset != nil {
			cancelReset()
			cancelReset = nil
		}
		ctx := wp.Value()
		if ctx == nil {
			return
		}
		cancelReset = ctx.After(d+10*time.Millisecond, func() {
			cancelReset = nil
			copiedSig.Set(false)
		})
	}
	if copied {
		scheduleReset(remCopy)
	}
	ui.OnCleanup(func() {
		if cancelReset != nil {
			cancelReset()
			cancelReset = nil
		}
	})
	cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(padY, t.Space.Inset.NestedX))).Style(style.Radius(t.Radius.Control)).Children(func() {
		cmdDisplay := pick(command != "", command, "—")
		cmdColor := pick(command != "", t.Color.FgPrimary, t.Color.FgTertiary)
		val := ui.Text(cmdDisplay).Style(style.Font("monospace"), style.FontSize(t.Type.Body), style.FontFeatures("tnum"), style.TextColor(cmdColor), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).Selectable()
		if truncateMiddle {
			val.TruncateMiddle()
		}
		if command != "" {
			design.TooltipIfTruncated(val, cmdDisplay, command, t.Type.Body, false)
		}
		btn := cardGhostIconButton(nil, tr(copyTipKey)).Disabled(command == "")
		btn.Children(func() {
			ui.Show(copiedSig.Get, func() {
				design.Icon(remixicon.Check).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			}, func() {
				design.Icon(remixicon.Copy).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			})
		})
		btn.OnClick(func() {
			s.copyNodeText(command)
			copiedSig.Set(true)
			scheduleReset(1500 * time.Millisecond)
		})
	})
}

func (s *viewState) pairingCommandBar(command string) {
	ui.Box().Key("pairing-command-bar").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
		s.nodeCopyCommandStrip(command, "nodes.pairing.copy", design.TokensOf().Space.Inset.NestedY, true)
	})
}

func (s *viewState) pairingStatusStrip(session *remote.PairingSession, active bool) {
	c := ui.Current()
	t := design.TokensOf()
	stripMinH := max(t.Control.MD, max(t.Control.SM, captionLineHeight()*2)) + t.Space.Rel.Atomic*2
	design.ApplyMaterial(ui.Row().Key("pairing-status-strip").Style(style.Width(style.Fill), style.MinHeight(stripMinH), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control), siblingPositionTransition()), design.MaterialSunken).Children(func() {
		if active && session != nil {
			ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				design.DotLoader(dots.PatternRadar, 16, design.TokensOf().State.ForKind(design.StateActive), "")
			})
			waitText := trf("nodes.pairing.waiting", "code", session.FormattedCode)
			truncText(waitText, t.Type.Caption, 400, t.Color.FgPrimary, true).Style(style.Grow(1))
			if !session.ExpiresAt.IsZero() {
				countdownSig := ui.NewSignal(formatPairingCountdown(session.ExpiresAt))
				if c != nil {
					var cancel func()
					stopped := false
					var schedule func()
					schedule = func() {
						if stopped {
							return
						}
						rem := time.Until(session.ExpiresAt)
						if rem <= 0 {
							countdownSig.Set("")
							s.notifyAsync()
							return
						}
						wait := rem % time.Second
						if wait <= 0 {
							wait = time.Second
						}
						cancel = c.After(min(rem+10*time.Millisecond, wait), func() {
							cancel = nil
							if stopped {
								return
							}
							if time.Until(session.ExpiresAt) <= 0 {
								countdownSig.Set("")
								s.notifyAsync()
								return
							}
							countdownSig.Set(formatPairingCountdown(session.ExpiresAt))
							schedule()
						})
					}
					schedule()
					ui.OnCleanup(func() {
						stopped = true
						if cancel != nil {
							cancel()
							cancel = nil
						}
					})
				}
				ui.Textf("%s", countdownSig).Style(
					style.FontSize(t.Type.Caption),
					style.TextColor(t.Color.FgSecondary),
					style.FontFeatures("tnum"),
					style.NoShrink(true),
					style.SingleLine(true),
				)
			}
		} else if s.nodes.pairingLoading {
			ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				design.DotLoader(dots.PatternRadar, 16, design.TokensOf().State.ForKind(design.StateActive), "")
			})
			truncText(tr("common.dots.loading"), t.Type.Caption, 400, t.Color.FgSecondary, false).Style(style.Grow(1))
		} else {
			ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				design.Icon(remixicon.Clock).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(design.TokensOf().State.ForKind(design.StateWarning)))
			})
			prettyText(tr("nodes.pairing.expired")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.Grow(1), style.MinWidth(0))
		}
		outlineIconButton(remixicon.RefreshCw, tr("nodes.pairing.refresh")).Disabled(s.nodes.pairingLoading).OnClick(func() { s.refreshNodePairing(); s.notify() })
	})
}

func (s *viewState) pairingConfirmationCard(request remote.PairingRequest) {
	t := design.TokensOf()
	if s.nodes.approveRequestID != request.RequestID {
		s.nodes.approveRequestID = request.RequestID
		s.nodes.approveDisplayName = request.Hostname
	}
	hardware := core.FormatNodeHardwareSummary(request.HardwareSummary, request.DeviceSnapshot)
	meta := joinParts(appendNonEmpty(nil, strings.TrimSpace(request.OS+" "+request.Arch), hardware))
	sourceText := trf("nodes.pairing.source_ip_only", "ip", request.SourceIP)
	if strings.TrimSpace(request.SourceHint) != "" {
		sourceText = trf("nodes.pairing.source", "ip", request.SourceIP, "network", request.SourceHint)
	}

	cardInsetWell(ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX))).Style(style.Radius(t.Radius.Control)).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			design.DotMatrix(design.DotMatrixOptions{
				Key: "pairing-confirm-dots-" + request.RequestID, Pattern: dots.PatternCheck,
				Lattice: dots.LatticeCircle, Size: 18, Grid: design.DotStatusGrid(18),
				Color: design.TokensOf().State.ForKind(design.StateSuccess), Enter: true, Morph: dots.MorphFly, Decorative: true,
			})
			renderBrandOSIcon(request.OS, 16, t.Color.FgPrimary)
			truncText(request.Hostname, t.Type.CardTitle, 700, t.Color.FgPrimary, false).Style(style.Grow(1))
			smBadge(request.FormattedCode, design.StateInfo, badgeSoft)
		})
		if meta != "" {
			if svg, _ := resolveBrandHardwareIcon(hardware); svg != nil {
				hRow(t.Space.Rel.Atomic, func() {
					renderBrandHardwareIcon(hardware, 13, remixicon.Cpu, t.Color.FgSecondary)
					ui.Text(meta).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.Grow(1), style.MinWidth(0))
				}).Style(style.MinWidth(0))
			} else {
				ui.Text(meta).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"))
			}
		}
		captionNum(sourceText)
	})
	monoFieldWithSubmit(tr("nodes.pairing.display_name"), "", tr("nodes.pairing.display_name_placeholder"), "", &s.nodes.approveDisplayName, func() {
		if !s.busy {
			s.submitPairingDecision(request, remote.PairingApprove)
			s.notify()
		}
	})
	collapseReveal("pairing-confirm-error", s.nodes.pairingErr != nil, 0, func() {
		errorView(s.nodes.pairingErr)
	})
}

func (s *viewState) remoteLogDialog() {
	c := ui.Current()
	t := design.TokensOf()
	studioDialogWidth(&s.nodes.logOpen, design.DialogOptions{Label: s.nodes.logTitle}, currentTheme().Space(150), func(panel ui.Element) {
		panel.Key("remote-log-dialog").Style(style.MaxWidth(style.Percent(92)))
		winH := c.Size().Get().Height
		logH := min(float32(420), max(float32(220), winH*0.52))
		if winH > 0 {
			logH = min(logH, max(float32(140), winH-160))
		}
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.NoShrink(true)).Children(func() {
			titleEl := heading(s.nodes.logTitle, 2).Style(style.Width(style.Fill), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
			design.TooltipIfTruncated(titleEl, s.nodes.logTitle, s.nodes.logTitle, t.Type.CardTitle, true)
		})
		frame := design.ApplyMaterial(ui.Column().Key("remote-log-scroll-frame").Style(style.Width(style.Fill), style.Grow(1), style.Height(logH), style.MinHeight(logH), style.Overflow(style.Clip)), design.MaterialSunken)
		var logScroll *ui.ScrollState
		if slot := pageWindowState("remote-log-scroll-st", ui.NewScrollState); slot != nil {
			logScroll = *slot
		}
		if logScroll == nil {
			logScroll = ui.NewScrollState()
		}
		frame.Children(func() {
			sc := ui.ScrollView().Style(
				style.Overflow(style.ScrollBoth), style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
				style.Dynamic(func() style.Attr {
					padR := pick(logScroll.MaxY() > 0.5, scrollbarGutter, float32(0))
					padB := pick(logScroll.MaxX() > 0.5, scrollbarGutter, float32(0))
					return style.BorderWidth(style.Pad(0, padR, padB, 0))
				}),
				style.BorderColor(style.Transparent),
			).Key("remote-log-scroll").TrackScroll(logScroll).Scrollbars(false)
			sc.Children(func() {
				ui.Column().Style(style.Padding(t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.NestedX)).Children(func() {
					ui.Text(s.nodes.logText).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.NoWrap(true)).Selectable()
				})
			})
			design.RenderOverlayScrollbars(frame, sc, design.OverlayScrollbarOptions{
				Key:          "remote-log",
				Scroll:       logScroll,
				Vertical:     true,
				Horizontal:   true,
				HitZoneWidth: scrollbarGutter,
				SurfaceColor: t.Color.Sunken,
			})
		})
		cardDivider()
		dialogActionsRow(func() {
			outlineButton(tr("common.copy")).Disabled(s.nodes.logText == "").OnClick(func() { s.copyNodeText(s.nodes.logText); s.notify() })
			button(tr("common.close")).OnClick(func() { s.nodes.logOpen = false; s.notify() })
		}).Style(style.NoShrink(true))
	})
}

func (s *viewState) copyNodeText(value string) {
	if value == "" {
		return
	}
	s.nodes.copiedCommand = value
	s.nodes.copiedUntil = s.nodeCopyTime(value).Add(1500 * time.Millisecond)
	s.copyToClipboardKeys(value, "nodes.copied", "nodes.copy_failed")
}
