package pages

import (
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func envStepIndex(steps []core.SetupStep) (current, total int) {
	total = len(steps)
	if total == 0 {
		return 1, 3
	}
	for i, step := range steps {
		if step.Status == core.StepRunning || step.Status == core.StepFailed {
			return i + 1, total
		}
	}
	done := 0
	for _, step := range steps {
		if step.Status == core.StepDone || step.Status == core.StepSkipped {
			done++
		}
	}
	return min(total, done+1), total
}

func envStepLabel(id core.SetupStepID) string {
	switch id {
	case core.StepDirectories:
		return tr("env.step.directories")
	case core.StepWorkspace:
		return tr("env.step.workspace")
	case core.StepDeviceScan:
		return tr("env.step.device_scan")
	default:
		return string(id)
	}
}

func envActiveStep(steps []core.SetupStep) *core.SetupStep {
	for i := range steps {
		if steps[i].Status == core.StepRunning {
			return &steps[i]
		}
	}
	for i := range steps {
		if steps[i].Status == core.StepFailed {
			return &steps[i]
		}
	}
	return nil
}

func (s *viewState) envStripTitle(st core.EnvironmentState) string {
	cur, total := envStepIndex(st.Steps)
	switch st.Phase {
	case core.EnvPhaseRunning:
		return trf("env.strip.running_title", "current", cur, "total", total)
	case core.EnvPhaseFailed:
		return tr("env.strip.failed_title")
	case core.EnvPhaseCancelled:
		return tr("env.strip.cancelled_title")
	default:
		return tr("env.strip.idle_title")
	}
}

func (s *viewState) envStripStateKind(st core.EnvironmentState) design.StateKind {
	switch st.Phase {
	case core.EnvPhaseRunning:
		return design.StateActive
	case core.EnvPhaseFailed:
		return design.StateDanger
	case core.EnvPhaseCancelled, core.EnvPhaseIdle:
		return design.StateWarning
	default:
		return design.StateSuccess
	}
}

func (s *viewState) envStripPrimaryAction(st core.EnvironmentState) (string, design.ButtonVariant, func(), bool) {
	switch st.Phase {
	case core.EnvPhaseRunning:
		if !st.Cancelable {
			return "", design.ButtonSecondary, nil, false
		}
		return tr("common.cancel"), design.ButtonSecondary, s.cancelEnvironmentSetup, true
	case core.EnvPhaseFailed:
		return tr("common.retry"), design.ButtonPrimary, s.startEnvironmentSetup, true
	case core.EnvPhaseCancelled:
		return tr("env.action.resume_setup"), design.ButtonPrimary, s.startEnvironmentSetup, true
	default:
		return tr("env.action.start_setup"), design.ButtonPrimary, s.startEnvironmentSetup, true
	}
}

func (s *viewState) environmentStrip() {
	t := design.TokensOf()
	visible := s.envStripVisible()
	collapseReveal("environment-setup-strip", visible, t.Space.Rel.Atomic, func() {
		st := s.effectiveEnvState()
		kind := s.envStripStateKind(st)
		inSettings := canonicalPageID(s.selected) == "settings"
		bound := s.service != nil && s.service.BoundPaths() != nil
		running := st.Phase == core.EnvPhaseRunning

		host := buildEnvStripHost(st, kind)
		_, elapsed := delayedElapsed(host, "env-strip-running", running)
		hostInnerW := max(float32(200), containerWidth(host, 0)-t.Card.PaddingX*2-2)

		host.Children(func() {
			withContainerWidthHint(hostInnerW, func() {
				s.renderEnvStripHeader(st, inSettings, bound)
				s.renderEnvStepsRow(st.Steps)
				renderEnvStripRunningProgress(st, running, elapsed)
				collapseReveal("env-strip-error-detail", st.Phase == core.EnvPhaseFailed && st.Error != nil, 0, func() {
					s.renderEnvErrorDetail(st.Error)
				})
				collapseReveal("env-strip-inline-config", s.envConfigOpen && !inSettings && !bound, 0, func() {
					s.renderEnvInlineConfig()
				})
			})
		})
	})
}

func (s *viewState) renderEnvStepsRow(steps []core.SetupStep) {
	t := design.TokensOf()
	row := ui.Row().Key("env-steps-row").Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic))
	showChevrons := !compactForWidth(containerWidth(row, 0), 560)
	row.Children(func() {
		for i, step := range steps {
			if i > 0 && showChevrons {
				ui.Box().Key("env-step-chev-"+string(step.ID)).Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
					design.Icon(remixicon.ChevronRight).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
				})
			}
			s.renderEnvStepChip(step)
		}
	})
}

func (s *viewState) renderEnvStepChip(step core.SetupStep) {
	t := design.TokensOf()
	bg, fg, border := t.Color.Sunken, t.Color.FgSecondary, t.Color.BorderSubtle
	switch step.Status {
	case core.StepDone, core.StepSkipped:
		sc := design.StateScale(design.StateSuccess)
		bg, fg, border = sc.SubtleBg, sc.Fg, sc.Border
	case core.StepRunning:
		sc := design.StateScale(design.StateActive)
		bg, fg, border = sc.SubtleBg, sc.Fg, sc.Border
	case core.StepFailed:
		sc := design.StateScale(design.StateDanger)
		bg, fg, border = sc.SubtleBg, sc.Fg, sc.Border
	}
	label := envStepLabel(step.ID)
	weight := pick(step.Status == core.StepRunning || step.Status == core.StepFailed, 600, 500)
	var labelEl ui.Element
	pill := ui.Row().Key("env-step-"+string(step.ID)).Style(
		style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center),
		style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX),
		style.Radius(t.Radius.Control), style.Background(bg), style.BorderWidth(1), style.BorderColor(border),
		siblingPositionTransition(),
	)
	pill.Children(func() {
		ui.Box().Style(style.Width(12), style.Height(12), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			switch step.Status {
			case core.StepDone, core.StepSkipped:
				design.Icon(remixicon.Check).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
			case core.StepRunning:
				design.DotLoader(dots.PatternOrbit, 12, t.Color.Active.Solid, "")
			case core.StepFailed:
				design.Icon(remixicon.CircleAlert).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
			default:
				ui.Box().Style(style.Width(6), style.Height(6), style.NoShrink(true), style.Radius(t.Radius.Full), style.Background(t.Color.FgTertiary))
			}
		})
		ui.Box().Style(style.Basis(boldStableWidth(label, t.Type.Caption)), style.Shrink(1), style.MinWidth(0), style.Align(style.Start)).Children(func() {
			labelEl = ui.Text(label).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Weight(weight)), style.TextColor(fg), style.MinWidth(0), style.SingleLine(true))
		})
	})
	tooltipOnParentIfTruncated(pill, labelEl, label, t.Type.Caption, weight)
}

func (s *viewState) renderEnvErrorDetail(apiErr *core.ApiError) {
	t := design.TokensOf()
	headline := resolveErrorHeadlineText(apiErr)
	logTail := strings.TrimSpace(stringDetail(apiErr.Details, "log_tail"))
	detailText := strings.TrimSpace(stringDetail(apiErr.Details, "detail"))
	var restDetails map[string]any
	if len(apiErr.Details) > 0 {
		restDetails = make(map[string]any, len(apiErr.Details))
		for k, v := range apiErr.Details {
			if k == "detail" || k == "log_tail" || k == internalErrorScopeKey {
				continue
			}
			restDetails[k] = v
		}
	}
	hasDiagMeta := apiErr.Code != "" || len(apiErr.Limitations) > 0 || len(restDetails) > 0
	cardInsetWell(ui.Column().Key("env-error-well").Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Gap(t.Space.Rel.Atomic))).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			ui.Text(headline).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(design.TokensOf().State.ForKind(design.StateDanger)), style.Grow(1), style.MinWidth(0))
			if diag := formatErrorDiagnostics(apiErr, headline); diag != "" {
				outlineIconButton(remixicon.Copy, tr("common.error.copy_diagnostics")).OnClick(func() {
					s.copyToClipboardKeys(diag, "common.error.diagnostics_copied", "common.error.diagnostics_copy_failed")
				})
			}
		})
		if detailText != "" && detailText != headline {
			if strings.Contains(detailText, "\n") {
				diagnosticLogBlock("env-error-detail-"+apiErr.Code, "", detailText, true)
			} else {
				diagnosticCalloutLine(detailText, design.StateDanger)
			}
		}
		if logTail != "" {
			diagnosticLogBlock("env-error-log-"+apiErr.Code, tr("services.exited.log_tail"), logTail, true)
		}
		if hasDiagMeta {
			diagnosticDetailsFold(apiErr, restDetails)
		}
	})
}

func (s *viewState) renderEnvInlineConfig() {
	t := design.TokensOf()
	cardInsetWell(ui.Column().Key("env-inline-config-well").Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Gap(t.Space.Rel.Group))).Children(func() {
		// 1. Workspace directory
		effRoot := emptyText(s.settings.Effective.WorkspaceRoot)
		wsLabel := tr("settings.workspace.label")
		wsErr := s.browseError(browseWorkspace.key, settingsPathError(s.workspace, effRoot))
		vStack(t.Space.Rel.Atomic, func() {
			hWrap(t.Space.Rel.Tight, func() {
				lblEl := ui.Text(wsLabel).Style(style.FontWeight(600), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(lblEl, wsLabel, wsLabel, t.Type.Caption, true)
				if s.workspaceEdited() {
					smBadge(tr("common.unsaved_changes"), design.StateWarning, badgeSoft)
				}
			}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
			hWrap(t.Space.Rel.Tight, func() {
				studioTextBox(&s.workspace, design.TextBoxOptions{
					OnSubmit: func() {
						s.saveWorkspaceSettings()
						s.notify()
					},
				}).Style(style.Grow(1), style.MinWidth(200)).Label(wsLabel)
				button(tr("browse.button")).Style(style.NoShrink(true)).Disabled(s.busy || !s.canBrowse()).OnClick(func() { s.browsePath(&s.workspace, browseWorkspace); s.notify() })
				primaryActionButton(tr("common.save"), s.actionBusy("save-workspace")).Style(style.NoShrink(true)).
					Disabled(!s.canSaveWorkspace()).OnClick(func() { s.saveWorkspaceSettings(); s.notify() })
			})
			stableFieldMessageSlot("", wsErr)
		})

		cardDivider()

		// 2. Download source
		s.downloadSourceSettingRow()

		cardDivider()

		// 3. Download proxy
		s.proxySettingRows()
	})
}

func (s *viewState) sidebarEnvironmentRow() {
	if !s.envStripVisible() {
		return
	}
	t := design.TokensOf()
	st := s.effectiveEnvState()
	kind := s.envStripStateKind(st)
	running := st.Phase == core.EnvPhaseRunning
	failed := st.Phase == core.EnvPhaseFailed
	label := s.envStripTitle(st)
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-env-status", label: label, ariaLabel: label,
		dot: !failed, dotPulse: running, kind: kind, highlight: failed, progress: -1,
		popWidth: currentTheme().Space(80),
		leadingWith: func(hovered bool) {
			if failed {
				design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.TextColor(design.TokensOf().State.ForKind(kind))).Role(ui.RoleNone)
				return
			}
			if running {
				design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				return
			}
			design.Icon(remixicon.SlidersHorizontal).Style(style.Width(15), style.Height(15), style.TextColor(pick(hovered, t.Color.FgPrimary, t.Color.FgSecondary))).Role(ui.RoleNone)
		},
		open: &s.sidebarEnvOpen,
		pop: func(close func()) {
			vStack(t.Space.Rel.Tight, func() {
				heading(label, 3)
				for _, step := range st.Steps {
					hRow(t.Space.Rel.Atomic, func() {
						s.renderEnvStepChip(step)
						if step.Detail != "" {
							truncText(step.Detail, t.Type.Caption, 400, t.Color.FgSecondary, true).Style(style.Grow(1))
						}
					}).Style(style.MinWidth(0))
				}
				hWrap(t.Space.Rel.Atomic, func() {
					primaryMinW := buttonMinWidthForLabels(design.SizeMD, tr("common.cancel"), tr("common.retry"), tr("env.action.resume_setup"))
					var primaryLabel string
					var primaryVariant design.ButtonVariant
					var primaryAction func()
					if running && st.Cancelable {
						primaryLabel, primaryVariant, primaryAction = tr("common.cancel"), design.ButtonSecondary, s.cancelEnvironmentSetup
					} else {
						primaryLabel = tr(pick(st.Phase == core.EnvPhaseFailed, "common.retry", "env.action.resume_setup"))
						primaryVariant, primaryAction = design.ButtonPrimary, s.startEnvironmentSetup
					}
					morphingLabelButton("sidebar-env-primary-btn", primaryVariant, design.SizeMD, primaryLabel).
						Style(style.MinWidth(primaryMinW)).OnClick(func() { primaryAction(); close(); s.notify() })
					if canonicalPageID(s.selected) != "settings" && (s.service == nil || s.service.BoundPaths() == nil) {
						button(tr("env.action.config")).OnClick(func() {
							s.envConfigOpen = true
							s.pageScroll().ScrollTo(0, 0, ui.Animation{})
							close()
							s.notify()
						})
					}
				})
			})
		},
	})
}
