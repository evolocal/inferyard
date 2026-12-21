package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

// --- Local Environment Setup State & Strip ---

func (s *viewState) applyEnvironmentState(next core.EnvironmentState) {
	if next.Phase == "" || (s.envState.Phase != "" && next.Seq != 0 && next.Seq < s.envState.Seq) {
		return
	}
	s.envState = next
	if next.Phase == core.EnvPhaseReady {
		s.envConfigOpen = false
	}
}

func (s *viewState) localEnvReady() bool {
	return s.ready.CLI.Status == "ok" && s.ready.Workspace.Initialized && s.ready.Results.Exists && s.ready.Models.Exists
}

func (s *viewState) environmentMissing() bool { return !s.localEnvReady() }

func (s *viewState) effectiveEnvState() core.EnvironmentState {
	if s.envState.Phase != "" {
		return s.envState
	}
	r := s.ready
	stepSt := func(done bool) core.SetupStepStatus { return pick(done, core.StepDone, core.StepPending) }
	steps := []core.SetupStep{
		{ID: core.StepDirectories, Status: stepSt(r.Results.Exists && r.Models.Exists), Summary: strings.TrimSpace(emptyText(r.Workspace.Path))},
		{ID: core.StepWorkspace, Status: stepSt(r.Workspace.Initialized)},
		{ID: core.StepDeviceScan, Status: stepSt(s.device.CapturedAt != nil && s.device.LastError == nil)},
	}
	return core.EnvironmentState{Phase: pick(s.localEnvReady(), core.EnvPhaseReady, core.EnvPhaseIdle), Steps: steps}
}

func (s *viewState) envStripVisible() bool {
	if !s.loaded || s.remoteView() {
		return false
	}
	return s.effectiveEnvState().Phase != core.EnvPhaseReady || !s.localEnvReady()
}

func (s *viewState) suppressOutdatedCLIError(e *core.ApiError) bool {
	return e != nil && (e.Code == "cli_outdated" || e.Code == "cli_unavailable") && s.envStripVisible()
}

func (s *viewState) startEnvironmentSetup() {
	if s.service != nil {
		s.service.StartEnvironmentSetup()
	}
}

func (s *viewState) cancelEnvironmentSetup() {
	if s.service != nil {
		s.applyEnvironmentState(s.service.CancelEnvironmentSetup())
	}
}

func (s *viewState) envErrorForAnnouncement() *core.ApiError {
	if st := s.effectiveEnvState(); st.Phase == core.EnvPhaseFailed {
		return st.Error
	}
	return nil
}

func envStepIndex(steps []core.SetupStep) (int, int) {
	if len(steps) == 0 {
		return 1, 3
	}
	done := 0
	for i, step := range steps {
		if step.Status == core.StepRunning || step.Status == core.StepFailed {
			return i + 1, len(steps)
		}
		if step.Status == core.StepDone || step.Status == core.StepSkipped {
			done++
		}
	}
	return min(len(steps), done+1), len(steps)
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
	for _, want := range []core.SetupStepStatus{core.StepRunning, core.StepFailed} {
		for i := range steps {
			if steps[i].Status == want {
				return &steps[i]
			}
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
	collapseReveal("environment-setup-strip", s.envStripVisible(), t.Space.Rel.Atomic, func() {
		st := s.effectiveEnvState()
		kind, sc := s.envStripStateKind(st), design.StateScale(s.envStripStateKind(st))
		inSettings, bound, running := canonicalPageID(s.selected) == "settings", s.service != nil && s.service.BoundPaths() != nil, st.Phase == core.EnvPhaseRunning
		attrs := []style.Attr{
			style.Width(style.Fill), style.Padding(t.Space.Inset.NestedX, t.Card.PaddingX),
			style.Gap(t.Space.Rel.Tight), style.Radius(t.Radius.Surface), style.Background(t.Color.Surface), sizeHeightTransition(),
		}
		hcFailed := st.Phase == core.EnvPhaseFailed && ui.Current().Preferences().HighContrast
		if !hcFailed {
			attrs = append(attrs, style.BorderWidth(t.Card.Edge), style.BorderColor(pick(st.Phase == core.EnvPhaseFailed, sc.Border, t.Color.BorderSubtle)))
		}
		host := ui.Column().Key("env-strip-card").Style(attrs...)
		if hcFailed {
			applyAccentBorderOverlay(host, sc.Solid, t.Radius.Surface)
		}
		design.ApplyShadow(host, t.Elevation.XS)
		_, elapsed := delayedElapsed(host, "env-strip-running", running)
		hostInnerW := max(float32(200), containerWidth(host, 0)-t.Card.PaddingX*2-2)
		host.Children(func() {
			withContainerWidthHint(hostInnerW, func() {
				hWrapCenter(t.Space.Rel.Tight, func() {
					hRow(t.Space.Rel.Tight, func() {
						ui.Box().Style(style.Width(15), style.Height(15), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
							switch st.Phase {
							case core.EnvPhaseRunning:
								design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
							case core.EnvPhaseFailed:
								design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(t.State.ForKind(design.StateDanger))).Role(ui.RoleNone)
							default:
								design.Icon(remixicon.SlidersHorizontal).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
							}
						})
						ui.Text(s.envStripTitle(st)).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0))
					}).Style(style.Grow(1), style.MinWidth(200))
					design.TooltipGroup(ui.Row().Key("env-strip-actions").Style(style.NoShrink(true), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), siblingPositionTransition()), func() {
						if !inSettings && !bound {
							ui.Box().Key("env-strip-cfg-wrap").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
								morphingLabelButton("env-strip-cfg-btn", design.ButtonOutline, design.SizeMD, tr(pick(s.envConfigOpen, "env.action.hide_config", "env.action.config"))).
									Expanded(s.envConfigOpen).OnClick(func() { s.envConfigOpen = !s.envConfigOpen; s.notify() })
							})
						}
						if label, variant, onClick, ok := s.envStripPrimaryAction(st); ok {
							ui.Box().Key("env-strip-primary-wrap").Style(style.NoShrink(true), collapseTransition()).Children(func() {
								morphingLabelButton("env-strip-primary-btn", variant, design.SizeMD, label).OnClick(func() {
									if onClick != nil {
										onClick()
									}
									s.notify()
								})
							})
						}
					})
				})
				row := ui.Row().Key("env-steps-row").Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic))
				showChev := !compactForWidth(containerWidth(row, 0), 560)
				row.Children(func() {
					for i, step := range st.Steps {
						if i > 0 && showChev {
							ui.Box().Key("env-step-chev-"+string(step.ID)).Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
								design.Icon(remixicon.ChevronRight).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
							})
						}
						s.renderEnvStepChip(step)
					}
				})
				collapseReveal("env-strip-running-progress", running, t.Space.Rel.Atomic, func() {
					progressVal, detail := -1.0, tr("env.status.preparing")
					if active := envActiveStep(st.Steps); active != nil {
						if strings.TrimSpace(active.Detail) != "" {
							detail = active.Detail
						}
						if active.Progress != nil {
							progressVal = *active.Progress
							detail = fmt.Sprintf("%s (%.0f%%)", detail, progressVal*100)
						}
					}
					progressBar(progressVal, tr("env.progress.aria"))
					ui.Text(detail).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary))
					collapseReveal("env-strip-slow-notice", elapsed >= loadingSlowThreshold, 0, func() {
						ui.Text(tr("env.status.slow_notice")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgTertiary))
					})
				})
				collapseReveal("env-strip-error-detail", st.Phase == core.EnvPhaseFailed && st.Error != nil, 0, func() { s.renderEnvErrorDetail(st.Error) })
				collapseReveal("env-strip-inline-config", s.envConfigOpen && !inSettings && !bound, 0, func() { s.renderEnvInlineConfig() })
			})
		})
		_ = kind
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
	label, weight := envStepLabel(step.ID), pick(step.Status == core.StepRunning || step.Status == core.StepFailed, 600, 500)
	var labelEl ui.Element
	pill := ui.Row().Key("env-step-"+string(step.ID)).Style(
		style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center),
		style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX),
		style.Radius(t.Radius.Control), style.Background(bg), style.BorderWidth(1), style.BorderColor(border), siblingPositionTransition(),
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
	headline, logTail, detailText := resolveErrorHeadlineText(apiErr), strings.TrimSpace(stringDetail(apiErr.Details, "log_tail")), strings.TrimSpace(stringDetail(apiErr.Details, "detail"))
	var restDetails map[string]any
	for k, v := range apiErr.Details {
		if k != "detail" && k != "log_tail" && k != internalErrorScopeKey {
			if restDetails == nil {
				restDetails = map[string]any{}
			}
			restDetails[k] = v
		}
	}
	cardInsetWell(ui.Column().Key("env-error-well").Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Gap(t.Space.Rel.Atomic))).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			ui.Text(headline).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(t.State.ForKind(design.StateDanger)), style.Grow(1), style.MinWidth(0))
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
		if apiErr.Code != "" || len(apiErr.Limitations) > 0 || len(restDetails) > 0 {
			diagnosticDetailsFold(apiErr, restDetails)
		}
	})
}

func (s *viewState) renderEnvInlineConfig() {
	t, effRoot, wsLabel := design.TokensOf(), emptyText(s.settings.Effective.WorkspaceRoot), tr("settings.workspace.label")
	cardInsetWell(ui.Column().Key("env-inline-config-well").Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Gap(t.Space.Rel.Group))).Children(func() {
		vStack(t.Space.Rel.Atomic, func() {
			hWrap(t.Space.Rel.Tight, func() {
				el := ui.Text(wsLabel).Style(style.FontWeight(600), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(el, wsLabel, wsLabel, t.Type.Caption, true)
				if s.workspaceEdited() {
					smBadge(tr("common.unsaved_changes"), design.StateWarning, badgeSoft)
				}
			}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
			s.workspacePathControls(wsLabel, 200)
			stableFieldMessageSlot("", s.browseError(browseWorkspace.key, settingsPathError(s.workspace, effRoot)))
		})
		cardDivider()
		s.downloadSourceSettingRow()
		cardDivider()
		s.proxySettingRows()
	})
}

func (s *viewState) sidebarEnvironmentRow() {
	if !s.envStripVisible() {
		return
	}
	t, st := design.TokensOf(), s.effectiveEnvState()
	kind, running, failed, label := s.envStripStateKind(st), st.Phase == core.EnvPhaseRunning, st.Phase == core.EnvPhaseFailed, s.envStripTitle(st)
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-env-status", label: label, ariaLabel: label, dot: !failed, dotPulse: running, kind: kind, highlight: failed, progress: -1, popWidth: currentTheme().Space(80),
		leadingWith: func(hovered bool) {
			switch {
			case failed:
				design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.TextColor(t.State.ForKind(kind))).Role(ui.RoleNone)
			case running:
				design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
			default:
				design.Icon(remixicon.SlidersHorizontal).Style(style.Width(15), style.Height(15), style.TextColor(pick(hovered, t.Color.FgPrimary, t.Color.FgSecondary))).Role(ui.RoleNone)
			}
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
					lbl, variant, act := tr(pick(st.Phase == core.EnvPhaseFailed, "common.retry", "env.action.resume_setup")), design.ButtonPrimary, s.startEnvironmentSetup
					if running && st.Cancelable {
						lbl, variant, act = tr("common.cancel"), design.ButtonSecondary, s.cancelEnvironmentSetup
					}
					morphingLabelButton("sidebar-env-primary-btn", variant, design.SizeMD, lbl).Style(style.MinWidth(primaryMinW)).OnClick(func() { act(); close(); s.notify() })
					if canonicalPageID(s.selected) != "settings" && (s.service == nil || s.service.BoundPaths() == nil) {
						button(tr("env.action.config")).OnClick(func() { s.envConfigOpen = true; s.pageScroll().ScrollTo(0, 0, ui.Animation{}); close(); s.notify() })
					}
				})
			})
		},
	})
}

// --- Process Interference Detection, Chips & Close Confirmation ---

const (
	benchmarkInterferenceMaxShown    = 4
	deviceDetailInterferenceMaxShown = 5
	sidebarInterferenceMaxShown      = 3
	autoDeviceRefreshMinInterval     = 20 * time.Second
)

type interferenceProcessItem struct {
	Name           string
	PIDs           []int
	Reasons        []string
	RSSBytes       int64
	GPUMemoryBytes int64
	CPUPercent     float64
	Closable       bool
	Targets        []platforms.ProcessCloseTarget
}

type interferenceProcessReport struct {
	Status       string
	Processes    []interferenceProcessItem
	TotalMatched int
	Truncated    bool
}

func (item interferenceProcessItem) isHighImpact() bool {
	return slices.Contains(item.Reasons, "ai_runtime") || slices.Contains(item.Reasons, "gpu_memory")
}

func (r interferenceProcessReport) hasHighImpact() bool {
	return slices.ContainsFunc(r.Processes, func(it interferenceProcessItem) bool { return it.isHighImpact() })
}

func deviceInt64Value(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return int64(f)
		}
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			return int64(x)
		}
	}
	return 0
}

func deviceFloat64Value(v any) float64 {
	switch x := v.(type) {
	case json.Number:
		if f, err := x.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			return x
		}
	case int:
		return float64(x)
	case int64:
		return float64(x)
	}
	return 0
}

func extractProcessInterference(snapshot deviceObject, excludePIDs ...int) interferenceProcessReport {
	if snapshot == nil {
		return interferenceProcessReport{}
	}
	pi := snapshot.object("process_interference")
	if len(pi) == 0 {
		return interferenceProcessReport{}
	}
	excluded := make(map[int]bool, len(excludePIDs))
	for _, pid := range excludePIDs {
		if pid > 0 {
			excluded[pid] = true
		}
	}
	rawList := pi.list("processes")
	items := make([]interferenceProcessItem, 0, len(rawList))
	filtered := 0
	for _, entry := range rawList {
		m := deviceItem(entry)
		name := strings.TrimSpace(m.valueWithMissing("name", ""))
		if name == "" {
			continue
		}
		var pids []int
		for _, v := range m.list("pids") {
			if n := deviceInt64Value(v); n > 0 {
				pids = append(pids, int(n))
			}
		}
		if len(excluded) > 0 && len(pids) > 0 && !slices.ContainsFunc(pids, func(p int) bool { return !excluded[p] }) {
			filtered++
			continue
		}
		var targets []platforms.ProcessCloseTarget
		for _, te := range m.list("targets") {
			tm := deviceItem(te)
			pid, ticks := int(deviceInt64Value(tm["pid"])), deviceInt64Value(tm["start_ticks"])
			if pid > 1 && ticks > 0 && !excluded[pid] {
				targets = append(targets, platforms.ProcessCloseTarget{PID: pid, StartTicks: ticks})
			}
		}
		var reasons []string
		for _, r := range m.list("reasons") {
			if rs, ok := r.(string); ok && strings.TrimSpace(rs) != "" {
				reasons = append(reasons, strings.TrimSpace(rs))
			}
		}
		items = append(items, interferenceProcessItem{
			Name: name, PIDs: pids, Reasons: reasons, RSSBytes: deviceInt64Value(m["rss_bytes"]),
			GPUMemoryBytes: deviceInt64Value(m["gpu_memory_bytes"]), CPUPercent: deviceFloat64Value(m["cpu_percent"]),
			Closable: m.flag("closable") && len(targets) > 0, Targets: targets,
		})
	}
	total := int(deviceInt64Value(pi["total_matched"]))
	if total > 0 && filtered > 0 {
		total = max(len(items), total-filtered)
	}
	total = max(total, len(items))
	return interferenceProcessReport{
		Status: strings.TrimSpace(pi.valueWithMissing("status", "")), Processes: items, TotalMatched: total,
		Truncated: pi.flag("truncated") || total > len(items),
	}
}

func formatInterferenceBytesCompact(bytes int64) string {
	if bytes >= 1<<30 {
		return fmt.Sprintf("%.2f GiB", float64(bytes)/float64(1<<30))
	}
	return fmt.Sprintf("%.0f MiB", float64(bytes)/float64(1<<20))
}

func formatInterferenceChipMetric(item interferenceProcessItem) (compact, fullDetail, tooltip string) {
	hasAI, hasGPU, hasMem, hasCPU := slices.Contains(item.Reasons, "ai_runtime"), slices.Contains(item.Reasons, "gpu_memory"), slices.Contains(item.Reasons, "high_memory"), slices.Contains(item.Reasons, "high_cpu")
	var shortP, fullP []string
	if hasAI {
		lbl := tr("device.interference.reason.ai_runtime")
		shortP, fullP = append(shortP, lbl), append(fullP, lbl)
	}
	if item.GPUMemoryBytes > 0 {
		v := trf("device.interference.metric.vram", "size", formatInterferenceBytesCompact(item.GPUMemoryBytes))
		shortP, fullP = append(shortP, v), append(fullP, v)
	} else if hasGPU {
		lbl := tr("device.interference.reason.gpu_memory")
		shortP, fullP = append(shortP, lbl), append(fullP, lbl)
	}
	if item.RSSBytes > 0 && (hasMem || (!hasAI && !hasGPU && !hasCPU) || (hasAI && item.GPUMemoryBytes == 0 && item.RSSBytes >= 512<<20)) {
		sz := formatInterferenceBytesCompact(item.RSSBytes)
		shortP, fullP = append(shortP, sz), append(fullP, trf("device.interference.metric.memory", "size", sz))
	} else if hasMem {
		lbl := tr("device.interference.reason.high_memory")
		shortP, fullP = append(shortP, lbl), append(fullP, lbl)
	}
	if item.CPUPercent >= 1 && (hasCPU || item.CPUPercent >= 5) {
		cpu := trf("device.interference.metric.cpu", "percent", strconv.Itoa(int(math.Round(item.CPUPercent))))
		shortP, fullP = append(shortP, cpu), append(fullP, cpu)
	} else if hasCPU {
		lbl := tr("device.interference.reason.high_cpu")
		shortP, fullP = append(shortP, lbl), append(fullP, lbl)
	}
	compact, fullDetail = strings.Join(shortP, " · "), strings.Join(fullP, " · ")
	tooltip = pick(fullDetail != "", item.Name+" · "+fullDetail, item.Name)
	return compact, fullDetail, tooltip
}

func (s *viewState) reusableStandalonePIDForBenchmark() int {
	if svc, ok := s.reusableStandaloneService(s.model, s.engine); ok && svc.Pid > 0 {
		return int(svc.Pid)
	}
	return 0
}

func (s *viewState) maybeRefreshBenchmarkDeviceSnapshot() {
	if s.win == nil || s.remoteView() || s.service == nil || s.busy || s.device.Refreshing || s.environmentMissing() {
		return
	}
	now := time.Now()
	if !s.lastAutoDeviceRefresh.IsZero() && now.Sub(s.lastAutoDeviceRefresh) < autoDeviceRefreshMinInterval {
		return
	}
	if s.device.CapturedAt != nil {
		if captured, err := time.Parse(time.RFC3339Nano, *s.device.CapturedAt); err == nil && now.Sub(captured) < autoDeviceRefreshMinInterval {
			return
		}
	}
	s.lastAutoDeviceRefresh = now
	_ = s.service.RefreshDevice()
}

func (s *viewState) activeRunEnginePID() int {
	if s.remoteView() || s.engineState.Pid <= 0 || strings.TrimSpace(s.engineState.Origin) == core.EngineOriginStandalone {
		return 0
	}
	switch strings.TrimSpace(s.engineState.State) {
	case "", "stopped", "failed":
		return 0
	}
	return int(s.engineState.Pid)
}

func (s *viewState) renderInterferenceProcessChip(item interferenceProcessItem, warnScale design.StateColorScale, allowClose bool) {
	t, theme := design.TokensOf(), currentTheme()
	metric, fullDetail, tip := formatInterferenceChipMetric(item)
	high, canClose := item.isHighImpact(), allowClose && item.Closable && len(item.Targets) > 0
	chip := ui.Row().Style(
		style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic),
		style.Padding(t.Space.Inset.MicroY, pick(canClose, t.Space.Inset.MicroY, t.Space.Inset.MicroX), t.Space.Inset.MicroY, t.Space.Inset.MicroX),
		style.Radius(t.Radius.SM), style.Background(pick(theme.Dark, t.Color.Elevated, t.Color.Surface)),
		style.BorderWidth(1), style.BorderColor(pick(high, warnScale.Border, t.Color.BorderSubtle)),
	).Label(tip)
	chip.Children(func() {
		ui.Text(item.Name).Style(style.FontSize(theme.Rem(.88)), style.FontWeight(500), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true))
		if metric != "" {
			ui.Text("·").Style(style.FontSize(theme.Rem(.84)), style.TextColor(t.Color.FgTertiary), style.NoShrink(true), style.SingleLine(true))
			ui.Text(metric).Style(style.FontSize(theme.Rem(.86)), style.FontFeatures("tnum"), style.TextColor(pick(high, warnScale.Fg, t.Color.FgSecondary)), style.NoShrink(true), style.SingleLine(true))
		}
		if canClose {
			closeLabel, dangerScale := trf("device.interference.close.action", "name", item.Name), design.StateScale(design.StateDanger)
			btnAttrs := []style.Attr{style.Width(16), style.Height(16), style.NoShrink(true), style.Radius(t.Radius.Full), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer)}
			iconAttrs := []style.Attr{style.Width(10), style.Height(10), style.TextColor(t.Color.FgTertiary)}
			if !s.busy {
				btnAttrs = append(btnAttrs, style.Hover(style.Background(dangerScale.SubtleBg)))
				iconAttrs = append(iconAttrs, style.GroupHover(style.TextColor(dangerScale.Fg)))
			}
			btn := ui.ButtonBase().Group().Role(ui.RoleButton).Style(btnAttrs...).Label(closeLabel).Disabled(s.busy)
			btn.Children(func() { design.Icon(remixicon.X).Style(iconAttrs...).Role(ui.RoleNone) })
			design.Tooltip(btn, closeLabel)
			btn.OnClick(func() { s.requestCloseInterferenceProcess(item, fullDetail); s.notify() })
		}
	})
	design.Tooltip(chip, tip)
}

func (s *viewState) renderProcessInterferenceNotice(key string, show bool, snapshot deviceObject, maxShown int, showRecheck bool, excludePIDs ...int) {
	c, t := ui.Current(), design.TokensOf()
	if pid := s.activeRunEnginePID(); pid > 0 {
		excludePIDs = append(excludePIDs, pid)
	}
	report := extractProcessInterference(snapshot, excludePIDs...)
	if maxShown <= 0 {
		maxShown = benchmarkInterferenceMaxShown
	}
	warnScale, elevated := design.StateScale(design.StateWarning), report.hasHighImpact()
	collapseReveal(key, show && len(report.Processes) > 0, t.Space.Rel.Atomic, func() {
		attrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control)}
		switch {
		case c.Preferences().HighContrast:
			attrs = append(attrs, style.Background(t.Color.Surface))
		case elevated:
			attrs = append(attrs, style.Background(warnScale.SubtleBg), style.BorderWidth(1), style.BorderColor(warnScale.Border))
		default:
			attrs = append(attrs, style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle))
		}
		row := ui.Row().Key(key + "-card").Style(attrs...)
		if c.Preferences().HighContrast {
			design.ApplyBorderOverlay(row, 1.5, pick(elevated, warnScale.Solid, t.Color.BorderStrong), t.Radius.Control)
		}
		row.Children(func() {
			vGrow(t.Space.Rel.Tight, func() {
				hWrapCenter(t.Space.Rel.Atomic, func() {
					design.Icon(defaultStateIcon(design.StateWarning)).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(semanticAccentColor(warnScale))).Role(ui.RoleNone)
					ui.Text(tr("device.interference.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary)).Role(ui.RoleStatus)
					if maxShown > sidebarInterferenceMaxShown {
						ui.Text("· "+tr("device.interference.hint")).Style(style.FontSize(currentTheme().Rem(.86)), style.TextColor(t.Color.FgSecondary))
					}
				}).Style(style.Width(style.Fill), style.MinWidth(0))
				allowClose, limit := !s.remoteView() && (s.service != nil || s.closeInterferenceProcessFn != nil), min(len(report.Processes), maxShown)
				hWrapCenter(t.Space.Rel.Atomic, func() {
					for _, item := range report.Processes[:limit] {
						s.renderInterferenceProcessChip(item, warnScale, allowClose)
					}
					if remaining := max(report.TotalMatched, len(report.Processes)) - limit; remaining > 0 {
						ui.Text(trf("device.interference.more_count", "count", strconv.Itoa(remaining))).Style(style.FontSize(currentTheme().Rem(.86)), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.Padding(t.Space.Inset.MicroY, t.Space.Rel.Atomic))
					}
				}).Style(style.Width(style.Fill), style.MinWidth(0))
			})
			if showRecheck && !s.remoteView() && s.service != nil {
				refreshIconButton(tr("device.interference.recheck"), s.device.Refreshing || s.actionBusy("refresh-device")).Disabled(s.deviceCollectionBlocked()).OnClick(func() { s.refreshDevice(); s.notify() })
			}
		})
	})
}

func (s *viewState) renderBenchmarkProcessInterference(key string, show bool, excludePIDs ...int) {
	if show {
		s.maybeRefreshBenchmarkDeviceSnapshot()
	}
	snapshot, err := parseDeviceSnapshot(s.activeDevice().Snapshot)
	if err != nil {
		snapshot = nil
	}
	s.renderProcessInterferenceNotice(key, show, snapshot, benchmarkInterferenceMaxShown, true, excludePIDs...)
}

type pendingProcessCloseState struct {
	open         bool
	name, detail string
	targets      []platforms.ProcessCloseTarget
}

func (s *viewState) requestCloseInterferenceProcess(item interferenceProcessItem, detail string) {
	if !item.Closable || len(item.Targets) == 0 || s.busy || s.remoteView() {
		return
	}
	s.libraryHwExpanded = false
	s.pendingProcessClose = pendingProcessCloseState{open: true, name: item.Name, detail: strings.TrimSpace(detail), targets: slices.Clone(item.Targets)}
}

func (s *viewState) processCloseDialog() {
	d := s.pendingProcessClose
	msg := pick(d.detail != "", trf("device.interference.close.dialog_message", "name", d.name, "detail", d.detail), trf("device.interference.close.dialog_message_plain", "name", d.name))
	alertDialogScaffold(&s.pendingProcessClose.open, alertDialogSpec{
		Key: "process-interference-close-dialog", Title: trf("device.interference.close.dialog_title", "name", d.name), WidthSpaces: 120,
		Body: func() { prettyText(msg).Style(style.TextColor(design.TokensOf().Color.FgSecondary)) },
		Actions: func() {
			button(tr("common.cancel")).OnClick(func() { s.pendingProcessClose = pendingProcessCloseState{}; s.notify() })
			dangerButton(tr("device.interference.close.confirm")).Disabled(s.busy).OnClick(func() { s.confirmCloseInterferenceProcess(); s.notify() })
		},
	})
}

func (s *viewState) confirmCloseInterferenceProcess() {
	d := s.pendingProcessClose
	if !d.open || len(d.targets) == 0 || s.busy || s.remoteView() {
		return
	}
	closeFn := s.closeInterferenceProcessFn
	if closeFn == nil {
		if s.service == nil {
			return
		}
		closeFn = s.service.CloseInterferenceProcess
	}
	req := platforms.ProcessCloseRequest{Name: d.name, Targets: slices.Clone(d.targets)}
	s.pendingProcessClose = pendingProcessCloseState{}
	if s.isHeadlessView() {
		res, apiErr := closeFn(s.ctx, req)
		s.applyProcessCloseOutcome(req.Name, res, apiErr)
		return
	}
	s.workAs("close-interference-process", func() (string, *core.ApiError) {
		ctx := s.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		res, apiErr := closeFn(ctx, req)
		s.updateView(func() { s.applyProcessCloseOutcome(req.Name, res, apiErr) })
		return "", nil
	})
}

func (s *viewState) applyProcessCloseOutcome(name string, res platforms.ProcessCloseResult, apiErr *core.ApiError) {
	toastID := "interference-close-" + strings.ToLower(strings.TrimSpace(name))
	if apiErr != nil || len(res.SkippedReasons) > 0 {
		s.enqueueErrorToast(l10n.TRf("device.interference.close.toast_blocked", "name", name))
		return
	}
	switch res.Status {
	case "closed", "already_exited":
		s.enqueueStatusToast(l10n.TRf("device.interference.close.toast_closed", "name", name))
	case "requested":
		s.enqueueSimpleToast(toastID, toastKindWarning, l10n.TRf("device.interference.close.toast_requested", "name", name), 5*time.Second)
	default:
		s.enqueueErrorToast(l10n.TRf("device.interference.close.toast_blocked", "name", name))
	}
}
