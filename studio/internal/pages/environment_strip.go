package pages

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func envStepLabel(c *ui.Context, id core.SetupStepID) string {
	switch id {
	case core.StepDirectories:
		return tr(c, "env.step.directories")
	case core.StepWorkspace:
		return tr(c, "env.step.workspace")
	case core.StepDeviceScan:
		return tr(c, "env.step.device_scan")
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

func (s *viewState) envStripTitle(c *ui.Context, st core.EnvironmentState) string {
	cur, total := envStepIndex(st.Steps)
	switch st.Phase {
	case core.EnvPhaseRunning:
		return trf(c, "env.strip.running_title", "current", cur, "total", total)
	case core.EnvPhaseFailed:
		return tr(c, "env.strip.failed_title")
	case core.EnvPhaseCancelled:
		return tr(c, "env.strip.cancelled_title")
	default:
		return tr(c, "env.strip.idle_title")
	}
}

func (s *viewState) envStripStateKind(st core.EnvironmentState) stateKind {
	switch st.Phase {
	case core.EnvPhaseRunning:
		return stateActive
	case core.EnvPhaseFailed:
		return stateDanger
	case core.EnvPhaseCancelled, core.EnvPhaseIdle:
		return stateWarning
	default:
		return stateSuccess
	}
}

func (s *viewState) envStripPrimaryAction(c *ui.Context, st core.EnvironmentState) (string, components.ButtonVariant, func(), bool) {
	switch st.Phase {
	case core.EnvPhaseRunning:
		if !st.Cancelable {
			return "", components.ButtonSecondary, nil, false
		}
		return tr(c, "common.cancel"), components.ButtonSecondary, s.cancelEnvironmentSetup, true
	case core.EnvPhaseFailed:
		return tr(c, "common.retry"), components.ButtonPrimary, s.startEnvironmentSetup, true
	case core.EnvPhaseCancelled:
		return tr(c, "env.action.resume_setup"), components.ButtonPrimary, s.startEnvironmentSetup, true
	default:
		return tr(c, "env.action.start_setup"), components.ButtonPrimary, s.startEnvironmentSetup, true
	}
}

func (s *viewState) environmentStrip(c *ui.Context) {
	t := tokens(c)
	visible := s.envStripVisible()
	collapseReveal(c, "environment-setup-strip", visible, t.Space.Rel.Atomic, func() {
		st := s.effectiveEnvState()
		kind := s.envStripStateKind(st)
		inSettings := canonicalPageID(s.selected) == "settings"
		bound := s.service != nil && s.service.BoundPaths() != nil
		running := st.Phase == core.EnvPhaseRunning

		host := buildEnvStripHost(c, st, kind)
		_, elapsed := delayedElapsed(c, host, "env-strip-running", running)
		hostInnerW := max(float32(200), containerWidth(c, host, 0)-t.Card.PaddingX*2-2)

		host.Children(func() {
			withContainerWidthHint(c, hostInnerW, func() {
				s.renderEnvStripHeader(c, st, inSettings, bound)
				s.renderEnvStepsRow(c, st.Steps)
				renderEnvStripRunningProgress(c, st, running, elapsed)
				collapseReveal(c, "env-strip-error-detail", st.Phase == core.EnvPhaseFailed && st.Error != nil, 0, func() {
					s.renderEnvErrorDetail(c, st.Error)
				})
				collapseReveal(c, "env-strip-inline-config", s.envConfigOpen && !inSettings && !bound, 0, func() {
					s.renderEnvInlineConfig(c)
				})
			})
		})
	})
}

func (s *viewState) renderEnvStepsRow(c *ui.Context, steps []core.SetupStep) {
	t := tokens(c)
	row := ui.Row(c.Key("env-steps-row")).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic)
	showChevrons := !compactForWidth(c, containerWidth(c, row, 0), 560)
	row.Children(func() {
		for i, step := range steps {
			if i > 0 && showChevrons {
				ui.Box(c.Key("env-step-chev-" + string(step.ID))).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
					components.Icon(c, remixicon.ChevronRight).Size(12, 12).Shrink(0).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
				})
			}
			s.renderEnvStepChip(c, step)
		}
	})
}

func (s *viewState) renderEnvStepChip(c *ui.Context, step core.SetupStep) {
	t := tokens(c)
	bg, fg, border := t.Color.Sunken, t.Color.FgSecondary, t.Color.BorderSubtle
	switch step.Status {
	case core.StepDone, core.StepSkipped:
		sc := stateScale(c, stateSuccess)
		bg, fg, border = sc.SubtleBg, sc.Fg, sc.Border
	case core.StepRunning:
		sc := stateScale(c, stateActive)
		bg, fg, border = sc.SubtleBg, sc.Fg, sc.Border
	case core.StepFailed:
		sc := stateScale(c, stateDanger)
		bg, fg, border = sc.SubtleBg, sc.Fg, sc.Border
	}
	label := envStepLabel(c, step.ID)
	weight := pick(step.Status == core.StepRunning || step.Status == core.StepFailed, 600, 500)
	var labelEl ui.Element
	pill := ui.Row(c.Key("env-step-"+string(step.ID))).MaxWidthPercent(100).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX).Radius(t.Radius.Control).Background(bg).Border(1, border).
		Transition(siblingPositionTransition(c))
	pill.Children(func() {
		ui.Box(c).Size(12, 12).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			switch step.Status {
			case core.StepDone, core.StepSkipped:
				components.Icon(c, remixicon.Check).Size(12, 12).Shrink(0).TextColor(fg).Role(ui.RoleNone)
			case core.StepRunning:
				dotLoader(c, dots.PatternOrbit, 12, t.Color.Active.Solid, "")
			case core.StepFailed:
				components.Icon(c, remixicon.CircleAlert).Size(12, 12).Shrink(0).TextColor(fg).Role(ui.RoleNone)
			default:
				ui.Box(c).Size(6, 6).Shrink(0).Radius(t.Radius.Full).Background(t.Color.FgTertiary)
			}
		})
		ui.Box(c).Basis(boldStableWidth(c, label, t.Type.Caption)).Shrink(1).MinWidth(0).AlignItems(ui.Start).Children(func() {
			labelEl = ui.Text(c, label).FontSize(t.Type.Caption).FontWeight(weight).TextColor(fg).MinWidth(0).SingleLine()
		})
	})
	tooltipOnParentIfTruncated(c, pill, labelEl, label, t.Type.Caption, weight)
}

func (s *viewState) renderEnvErrorDetail(c *ui.Context, apiErr *core.ApiError) {
	t := tokens(c)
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
	cardInsetWell(c, ui.Column(c.Key("env-error-well")).FillWidth().Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Gap(t.Space.Rel.Atomic)).Children(func() {
		hRow(c, t.Space.Rel.Tight, func() {
			ui.Text(c, headline).FontSize(t.Type.Caption).FontWeight(500).TextColor(stateColor(c, stateDanger)).Grow(1).MinWidth(0)
			if diag := formatErrorDiagnostics(apiErr, headline); diag != "" {
				outlineIconButton(c, remixicon.Copy, tr(c, "common.error.copy_diagnostics")).OnClick(func() {
					s.copyToClipboardKeys(c, diag, "common.error.diagnostics_copied", "common.error.diagnostics_copy_failed")
				})
			}
		})
		if detailText != "" && detailText != headline {
			if strings.Contains(detailText, "\n") {
				diagnosticLogBlock(c, "env-error-detail-"+apiErr.Code, "", detailText, true)
			} else {
				diagnosticCalloutLine(c, detailText, stateDanger)
			}
		}
		if logTail != "" {
			diagnosticLogBlock(c, "env-error-log-"+apiErr.Code, tr(c, "services.exited.log_tail"), logTail, true)
		}
		if hasDiagMeta {
			diagnosticDetailsFold(c, apiErr, restDetails)
		}
	})
}

func (s *viewState) renderEnvInlineConfig(c *ui.Context) {
	t := tokens(c)
	cardInsetWell(c, ui.Column(c.Key("env-inline-config-well")).FillWidth().Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface).Gap(t.Space.Rel.Group)).Children(func() {
		// 1. Workspace directory
		effRoot := emptyText(s.settings.Effective.WorkspaceRoot)
		wsLabel := tr(c, "settings.workspace.label")
		wsErr := s.browseError(browseWorkspace.key, settingsPathError(s.workspace, effRoot))
		vStack(c, t.Space.Rel.Atomic, func() {
			hWrap(c, t.Space.Rel.Tight, func() {
				lblEl := ui.Text(c, wsLabel).FontWeight(600).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine()
				studioTooltipIfTruncated(c, lblEl, wsLabel, wsLabel, t.Type.Caption, true)
				if s.workspaceEdited() {
					smBadge(c, tr(c, "common.unsaved_changes"), stateWarning, badgeSoft)
				}
			}).MinWidth(0).MinHeight(badgeRowMinHeight(c))
			hWrap(c, t.Space.Rel.Tight, func() {
				if studioTextBox(c, &s.workspace).Grow(1).MinWidth(200).Label(wsLabel).Submitted() {
					s.saveWorkspaceSettings(c)
				}
				button(c, tr(c, "browse.button")).Shrink(0).Disabled(s.busy || !s.canBrowse()).OnClick(func() { s.browsePath(&s.workspace, browseWorkspace) })
				primaryActionButton(c, tr(c, "common.save"), s.actionBusy("save-workspace")).Shrink(0).
					Disabled(!s.canSaveWorkspace()).OnClick(func() { s.saveWorkspaceSettings(c) })
			})
			stableFieldMessageSlot(c, "", wsErr)
		})

		cardDivider(c)

		// 2. Download source
		s.downloadSourceSettingRow(c)

		cardDivider(c)

		// 3. Download proxy
		s.proxySettingRows(c)
	})
}

func (s *viewState) sidebarEnvironmentRow(c *ui.Context) {
	if !s.envStripVisible() {
		return
	}
	t := tokens(c)
	st := s.effectiveEnvState()
	kind := s.envStripStateKind(st)
	running := st.Phase == core.EnvPhaseRunning
	failed := st.Phase == core.EnvPhaseFailed
	label := s.envStripTitle(c, st)
	s.sidebarStatusRow(c, sidebarStatusSpec{
		key: "sidebar-env-status", label: label, ariaLabel: label,
		dot: !failed, dotPulse: running, kind: kind, highlight: failed, progress: -1,
		popWidth: c.Theme().Space(80),
		leadingWith: func(hovered bool) {
			if failed {
				components.Icon(c, remixicon.CircleAlert).Size(15, 15).TextColor(stateColor(c, kind)).Role(ui.RoleNone)
				return
			}
			if running {
				dotLoader(c, dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				return
			}
			components.Icon(c, remixicon.SlidersHorizontal).Size(15, 15).TextColor(pick(hovered, t.Color.FgPrimary, t.Color.FgSecondary)).Role(ui.RoleNone)
		},
		open: &s.sidebarEnvOpen,
		pop: func(close func()) {
			vStack(c, t.Space.Rel.Tight, func() {
				heading(c, label, 3)
				for _, step := range st.Steps {
					hRow(c, t.Space.Rel.Atomic, func() {
						s.renderEnvStepChip(c, step)
						if step.Detail != "" {
							truncText(c, step.Detail, t.Type.Caption, 400, t.Color.FgSecondary, true).Grow(1)
						}
					}).MinWidth(0)
				}
				hWrap(c, t.Space.Rel.Atomic, func() {
					primaryMinW := buttonMinWidthForLabels(c, sizeMD, tr(c, "common.cancel"), tr(c, "common.retry"), tr(c, "env.action.resume_setup"))
					var primaryLabel string
					var primaryVariant components.ButtonVariant
					var primaryAction func()
					if running && st.Cancelable {
						primaryLabel, primaryVariant, primaryAction = tr(c, "common.cancel"), components.ButtonSecondary, s.cancelEnvironmentSetup
					} else {
						primaryLabel = tr(c, pick(st.Phase == core.EnvPhaseFailed, "common.retry", "env.action.resume_setup"))
						primaryVariant, primaryAction = components.ButtonPrimary, s.startEnvironmentSetup
					}
					morphingLabelButton(c, "sidebar-env-primary-btn", primaryVariant, sizeMD, primaryLabel).
						MinWidth(primaryMinW).OnClick(func() { primaryAction(); close() })
					if canonicalPageID(s.selected) != "settings" && (s.service == nil || s.service.BoundPaths() == nil) {
						button(c, tr(c, "env.action.config")).OnClick(func() {
							s.envConfigOpen = true
							s.pageScroll().ScrollTo(0, 0, ui.Animation{})
							close()
						})
					}
				})
			})
		},
	})
}
