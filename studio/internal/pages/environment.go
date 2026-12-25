package pages

import (
	"cmp"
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
	emitIf(next.Phase == core.EnvPhaseReady, func() { s.envConfigOpen = false })
}
func (s *viewState) localEnvReady() bool {
	return s.ready.CLI.Status == "ok" && s.ready.Workspace.Initialized && s.ready.Results.Exists && s.ready.Models.Exists
}
func (s *viewState) environmentMissing() bool { return !s.localEnvReady() }
func (s *viewState) effectiveEnvState() core.EnvironmentState {
	if s.envState.Phase != "" {
		return s.envState
	}
	r, stepSt := s.ready, func(done bool) core.SetupStepStatus { return pick(done, core.StepDone, core.StepPending) }
	return core.EnvironmentState{
		Phase: pick(s.localEnvReady(), core.EnvPhaseReady, core.EnvPhaseIdle),
		Steps: []core.SetupStep{
			{ID: core.StepDirectories, Status: stepSt(r.Results.Exists && r.Models.Exists), Summary: strings.TrimSpace(emptyText(r.Workspace.Path))},
			{ID: core.StepWorkspace, Status: stepSt(r.Workspace.Initialized)},
			{ID: core.StepDeviceScan, Status: stepSt(s.device.CapturedAt != nil && s.device.LastError == nil)},
		},
	}
}
func (s *viewState) envStripVisible() bool {
	return s.loaded && !s.remoteView() && (s.effectiveEnvState().Phase != core.EnvPhaseReady || !s.localEnvReady())
}
func (s *viewState) suppressOutdatedCLIError(e *core.ApiError) bool {
	return e != nil && (e.Code == "cli_outdated" || e.Code == "cli_unavailable") && s.envStripVisible()
}
func (s *viewState) startEnvironmentSetup() {
	emitIf(s.service != nil, func() { s.service.StartEnvironmentSetup() })
}
func (s *viewState) cancelEnvironmentSetup() {
	emitIf(s.service != nil, func() { s.applyEnvironmentState(s.service.CancelEnvironmentSetup()) })
}
func (s *viewState) envErrorForAnnouncement() *core.ApiError {
	return pick[*core.ApiError](s.effectiveEnvState().Phase == core.EnvPhaseFailed, s.effectiveEnvState().Error, nil)
}

var (
	envStepLabelKeys  = map[core.SetupStepID]string{core.StepDirectories: "env.step.directories", core.StepWorkspace: "env.step.workspace", core.StepDeviceScan: "env.step.device_scan"}
	envPhaseStateKind = map[core.EnvironmentPhase]design.StateKind{core.EnvPhaseRunning: design.StateActive, core.EnvPhaseFailed: design.StateDanger, core.EnvPhaseCancelled: design.StateWarning, core.EnvPhaseIdle: design.StateWarning}
	envStepStateKind  = map[core.SetupStepStatus]design.StateKind{core.StepDone: design.StateSuccess, core.StepSkipped: design.StateSuccess, core.StepRunning: design.StateActive, core.StepFailed: design.StateDanger}
	envPhaseTitleKeys = map[core.EnvironmentPhase]string{core.EnvPhaseFailed: "env.strip.failed_title", core.EnvPhaseCancelled: "env.strip.cancelled_title"}
)

func (s *viewState) envStripTitle(st core.EnvironmentState) string {
	if st.Phase == core.EnvPhaseRunning {
		cur, total, done := 1, max(3, len(st.Steps)), 0
		if len(st.Steps) > 0 {
			total, cur = len(st.Steps), 0
			for i, step := range st.Steps {
				if step.Status == core.StepRunning || step.Status == core.StepFailed {
					cur = i + 1
					break
				}
				emitIf(step.Status == core.StepDone || step.Status == core.StepSkipped, func() { done++ })
			}
			cur = cmp.Or(cur, min(total, done+1))
		}
		return trf("env.strip.running_title", "current", cur, "total", total)
	}
	return tr(cmp.Or(envPhaseTitleKeys[st.Phase], "env.strip.idle_title"))
}
func envStripStateKind(phase core.EnvironmentPhase) design.StateKind {
	if k, ok := envPhaseStateKind[phase]; ok {
		return k
	}
	return design.StateSuccess
}
func (s *viewState) environmentStrip() {
	t := design.TokensOf()
	collapseReveal("environment-setup-strip", s.envStripVisible(), t.Space.Rel.Atomic, func() {
		st := s.effectiveEnvState()
		sc, inSettings, bound, running := design.StateScale(envStripStateKind(st.Phase)), canonicalPageID(s.selected) == "settings", s.service != nil && s.service.BoundPaths() != nil, st.Phase == core.EnvPhaseRunning
		hcFailed := st.Phase == core.EnvPhaseFailed && currentPreferences().HighContrast
		host := ui.Column().Key("env-strip-card").Style(wFill, style.Padding(t.Space.Inset.NestedX, t.Card.PaddingX), style.Gap(t.Space.Rel.Tight), style.Radius(t.Radius.Surface), style.Background(t.Color.Surface), sizeHeightTransition(),
			styleIf(!hcFailed, style.BorderWidth(t.Card.Edge), style.BorderColor(pick(st.Phase == core.EnvPhaseFailed, sc.Border, t.Color.BorderSubtle))))
		emitIf(hcFailed, func() { applyAccentBorderOverlay(host, sc.Solid, t.Radius.Surface) })
		_, elapsed := delayedElapsed(host, "env-strip-running", running)
		hostInnerW := max(float32(200), containerWidth(host, 0)-t.Card.PaddingX*2-2)
		host.Children(func() {
			withContainerWidthHint(hostInnerW, func() {
				hWrapCenter(t.Space.Rel.Tight, func() {
					hRow(t.Space.Rel.Tight, func() {
						hasRunStep := slices.ContainsFunc(st.Steps, func(step core.SetupStep) bool { return step.Status == core.StepRunning })
						centeredSlot(15, 15, func() {
							if running && !hasRunStep {
								design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
							} else {
								failed := st.Phase == core.EnvPhaseFailed
								svgGlyph(pick(failed, remixicon.CircleAlert, remixicon.SlidersHorizontal), 15, pick(failed, t.State.ForKind(design.StateDanger), pick(running, t.Color.Active.Solid, t.Color.FgSecondary)))
							}
						})
						bodyTxt(s.envStripTitle(st), t.Color.FgPrimary, style.FontWeight(600), growMin0)
					}).Style(style.Grow(1), style.MinWidth(200))
					tipRow(t.Space.Rel.Atomic, func() {
						emitIf(!inSettings && !bound, func() {
							siblingSlot("env-strip-cfg-wrap", func() {
								morphingLabelButton("env-strip-cfg-btn", design.ButtonOutline, design.SizeMD, tr(pick(s.envConfigOpen, "env.action.hide_config", "env.action.config"))).
									Expanded(s.envConfigOpen).OnClick(s.flagClick(&s.envConfigOpen, !s.envConfigOpen))
							})
						})
						lbl, variant, onClick, ok := tr(cmp.Or(map[core.EnvironmentPhase]string{core.EnvPhaseRunning: "common.cancel", core.EnvPhaseFailed: "common.retry", core.EnvPhaseCancelled: "env.action.resume_setup"}[st.Phase], "env.action.start_setup")), pick(running, design.ButtonSecondary, design.ButtonPrimary), pick(running, s.cancelEnvironmentSetup, s.startEnvironmentSetup), !running || st.Cancelable
						emitIf(ok, func() {
							collapseSlot("env-strip-primary-wrap", func() {
								morphingLabelButton("env-strip-primary-btn", variant, design.SizeMD, lbl).OnClick(s.withNotify(func() { emitIf(onClick != nil, onClick) }))
							})
						})
					}, noShrink, style.Wrap(true), siblingPositionTransition()).Key("env-strip-actions")
				})
				row := ui.Row().Key("env-steps-row").Style(fillMin0, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic))
				showChev := !compactForWidth(containerWidth(row, 0), 560)
				row.Children(func() {
					for i, step := range st.Steps {
						emitIf(i > 0 && showChev, func() {
							siblingSlot("env-step-chev-"+string(step.ID), func() { svgGlyph(remixicon.ChevronRight, 12, t.Color.FgTertiary) })
						})
						s.renderEnvStepChip(step)
					}
				})
				collapseReveal("env-strip-running-progress", running, t.Space.Rel.Atomic, func() {
					progressVal, detail := -1.0, tr("env.status.preparing")
					for _, want := range [2]core.SetupStepStatus{core.StepRunning, core.StepFailed} {
						if idx := slices.IndexFunc(st.Steps, func(it core.SetupStep) bool { return it.Status == want }); idx >= 0 {
							active := &st.Steps[idx]
							detail = cmp.Or(strings.TrimSpace(active.Detail), detail)
							emitIf(active.Progress != nil, func() { progressVal = *active.Progress; detail = fmt.Sprintf("%s (%.0f%%)", detail, progressVal*100) })
							break
						}
					}
					progressBar(progressVal, tr("env.progress.aria"))
					capTxt(detail, t.Color.FgSecondary, style.FontFeatures("tnum"))
					collapseReveal("env-strip-slow-notice", elapsed >= loadingSlowThreshold, 0, func() { tertiaryCaption(tr("env.status.slow_notice")) })
				})
				collapseReveal("env-strip-error-detail", st.Phase == core.EnvPhaseFailed && st.Error != nil, 0, func() {
					apiErr := st.Error
					headline, logTail, detailText, restDetails := resolveErrorHeadlineText(apiErr), strings.TrimSpace(stringDetail(apiErr.Details, "log_tail")), strings.TrimSpace(stringDetail(apiErr.Details, "detail")), filterErrorRestDetails(apiErr.Details)
					emitIf(detailText == headline, func() { detailText = "" })
					ui.Column().Key("env-error-well").Style(wFill, style.Padding(t.Space.Inset.NestedY, 0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
						hRow(t.Space.Rel.Tight, func() {
							capTxt(headline, t.State.ForKind(design.StateDanger), style.FontWeight(500), growMin0)
							if diag := formatErrorDiagnostics(apiErr, headline); diag != "" {
								outlineIconButton(remixicon.Copy, tr("common.error.copy_diagnostics")).OnClick(func() {
									s.copyToClipboardKeys(diag, "common.error.diagnostics_copied", "common.error.diagnostics_copy_failed")
								})
							}
						})
						renderErrorDiagnosticBody("env-error", apiErr, nil, detailText, logTail, restDetails, true, apiErr.Code != "" || len(apiErr.Limitations) > 0 || len(restDetails) > 0)
					})
				})
				collapseReveal("env-strip-inline-config", s.envConfigOpen && !inSettings && !bound, 0, func() {
					effRoot, wsLabel := emptyText(s.settings.Effective.WorkspaceRoot), tr("settings.workspace.label")
					ui.Column().Key("env-inline-config-well").Style(wFill, style.Padding(t.Space.Inset.NestedY, 0), style.Gap(t.Space.Rel.Group)).Children(func() {
						vStack(t.Space.Rel.Atomic, func() {
							hWrap(t.Space.Rel.Tight, func() {
								tipTrunc(capTxt(wsLabel, t.Color.FgPrimary, style.FontWeight(600), growMin0, style.SingleLine(true)), wsLabel, t.Type.Caption, true)
								emitIf(s.workspaceEdited(), func() { smBadge(tr("common.unsaved_changes"), design.StateWarning, badgeSoft) })
							}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
							s.workspacePathControls(wsLabel, 200)
							stableFieldMessageSlot("", s.browseError(browseWorkspace.key, settingsPathError(s.workspace, effRoot)))
						})
						cardDivider()
						s.downloadSourceSettingRow()
						cardDivider()
						s.proxySettingRows()
					})
				})
			})
		})
	})
}
func (s *viewState) renderEnvStepChip(step core.SetupStep) {
	t := design.TokensOf()
	bg, fg := t.Color.Sunken, t.Color.FgSecondary
	if k, ok := envStepStateKind[step.Status]; ok {
		sc := design.StateScale(k)
		bg, fg = sc.SubtleBg, sc.Fg
	}
	label := pick(envStepLabelKeys[step.ID] != "", func() string { return tr(envStepLabelKeys[step.ID]) }, func() string { return string(step.ID) })()
	weight, labelEl := pick(step.Status == core.StepRunning || step.Status == core.StepFailed, 600, 500), ui.Element{}
	pill := keyRow("env-step-"+string(step.ID), t.Space.Rel.Atomic, func() {
		emitIf(step.Status == core.StepDone || step.Status == core.StepSkipped || step.Status == core.StepFailed || step.Status == core.StepRunning, func() {
			slotSz := pick(step.Status == core.StepRunning, float32(14), float32(12))
			centeredSlot(slotSz, slotSz, func() {
				if step.Status == core.StepRunning {
					design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				} else {
					svgGlyph(pick(step.Status == core.StepFailed, remixicon.CircleAlert, remixicon.Check), 12, fg)
				}
			})
		})
		boxOf(func() { labelEl = capTxt(label, fg, style.FontWeight(style.Weight(weight)), singleMin0) }, style.Basis(boldStableWidth(label, t.Type.Caption)), style.Shrink(1), style.MinWidth(0), style.Align(style.Start))
	}, maxFill, style.MinWidth(0), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Radius(t.Radius.Control), style.Background(bg), siblingPositionTransition())
	tooltipOnParentIfTruncated(pill, labelEl, label, t.Type.Caption, weight)
}
func (s *viewState) sidebarEnvironmentRow() {
	if !s.envStripVisible() {
		return
	}
	t, st := design.TokensOf(), s.effectiveEnvState()
	kind, running, failed, label := envStripStateKind(st.Phase), st.Phase == core.EnvPhaseRunning, st.Phase == core.EnvPhaseFailed, s.envStripTitle(st)
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-env-status", label: label, ariaLabel: label, dot: !failed, dotPulse: running, kind: kind, highlight: failed, progress: -1, popWidth: currentTheme().Space(80),
		leadingWith: func(hovered bool) {
			svgGlyph(pick(failed, remixicon.CircleAlert, remixicon.SlidersHorizontal), 15, pick(failed, t.State.ForKind(kind), pick(running, t.Color.Active.Solid, pick(hovered, t.Color.FgPrimary, t.Color.FgSecondary))))
		},
		open: &s.sidebarEnvOpen,
		pop: func(close func()) {
			vStack(t.Space.Rel.Tight, func() {
				heading(label, 3)
				for _, step := range st.Steps {
					hRow(t.Space.Rel.Atomic, func() {
						s.renderEnvStepChip(step)
						emitIf(step.Detail != "", func() { truncText(step.Detail, t.Type.Caption, 400, t.Color.FgSecondary, true).Style(style.Grow(1)) })
					}).Style(style.MinWidth(0))
				}
				hWrap(t.Space.Rel.Atomic, func() {
					primaryMinW, cancelRun := buttonMinWidthForLabels(design.SizeMD, tr("common.cancel"), tr("common.retry"), tr("env.action.resume_setup")), running && st.Cancelable
					lbl, variant, act := tr(pick(cancelRun, "common.cancel", pick(failed, "common.retry", "env.action.resume_setup"))), pick(cancelRun, design.ButtonSecondary, design.ButtonPrimary), pick(cancelRun, s.cancelEnvironmentSetup, s.startEnvironmentSetup)
					morphingLabelButton("sidebar-env-primary-btn", variant, design.SizeMD, lbl).Style(style.MinWidth(primaryMinW)).OnClick(s.withNotify(func() { act(); close() }))
					emitIf(canonicalPageID(s.selected) != "settings" && (s.service == nil || s.service.BoundPaths() == nil), func() {
						button(tr("env.action.config")).OnClick(s.withNotify(func() { s.envConfigOpen = true; s.pageScroll().ScrollTo(0, 0, ui.Animation{}); close() }))
					})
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
	Name                     string
	PIDs                     []int
	Reasons                  []string
	RSSBytes, GPUMemoryBytes int64
	CPUPercent               float64
	Closable                 bool
	Targets                  []platforms.ProcessCloseTarget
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
func deviceFloat64Value(v any) float64 {
	switch x := v.(type) {
	case json.Number:
		if f, err := x.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	case float64:
		return pick(!math.IsNaN(x) && !math.IsInf(x, 0), x, 0)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	}
	return 0
}
func deviceInt64Value(v any) int64 {
	if n, ok := v.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return i
		}
	}
	if i, ok := v.(int64); ok {
		return i
	}
	return int64(deviceFloat64Value(v))
}
func extractProcessInterference(snapshot deviceObject, excludePIDs ...int) interferenceProcessReport {
	if snapshot == nil || len(snapshot.object("process_interference")) == 0 {
		return interferenceProcessReport{}
	}
	pi, excluded := snapshot.object("process_interference"), make(map[int]bool, len(excludePIDs))
	for _, pid := range excludePIDs {
		emitIf(pid > 0, func() { excluded[pid] = true })
	}
	rawList := pi.list("processes")
	items, filtered := make([]interferenceProcessItem, 0, len(rawList)), 0
	for _, entry := range rawList {
		m := deviceItem(entry)
		name := strings.TrimSpace(m.valueWithMissing("name", ""))
		if name == "" {
			continue
		}
		var pids []int
		for _, v := range m.list("pids") {
			emitIf(deviceInt64Value(v) > 0, func() { pids = append(pids, int(deviceInt64Value(v))) })
		}
		if len(excluded) > 0 && len(pids) > 0 && !slices.ContainsFunc(pids, func(p int) bool { return !excluded[p] }) {
			filtered++
			continue
		}
		var targets []platforms.ProcessCloseTarget
		for _, te := range m.list("targets") {
			tm := deviceItem(te)
			if pid, ticks := int(deviceInt64Value(tm["pid"])), deviceInt64Value(tm["start_ticks"]); pid > 1 && ticks > 0 && !excluded[pid] {
				targets = append(targets, platforms.ProcessCloseTarget{PID: pid, StartTicks: ticks})
			}
		}
		var reasons []string
		for _, r := range m.list("reasons") {
			if rs, ok := r.(string); ok && strings.TrimSpace(rs) != "" {
				reasons = append(reasons, strings.TrimSpace(rs))
			}
		}
		items = append(items, interferenceProcessItem{name, pids, reasons, deviceInt64Value(m["rss_bytes"]), deviceInt64Value(m["gpu_memory_bytes"]), deviceFloat64Value(m["cpu_percent"]), m.flag("closable") && len(targets) > 0, targets})
	}
	total := int(deviceInt64Value(pi["total_matched"]))
	emitIf(total > 0 && filtered > 0, func() { total = max(len(items), total-filtered) })
	total = max(total, len(items))
	return interferenceProcessReport{strings.TrimSpace(pi.valueWithMissing("status", "")), items, total, pi.flag("truncated") || total > len(items)}
}
func formatInterferenceBytesCompact(bytes int64) string {
	return pick(bytes >= 1<<30, fmt.Sprintf("%.2f GiB", float64(bytes)/float64(1<<30)), fmt.Sprintf("%.0f MiB", float64(bytes)/float64(1<<20)))
}
func formatInterferenceChipMetric(item interferenceProcessItem) (compact, fullDetail, tooltip string) {
	hasAI, hasGPU, hasMem, hasCPU := slices.Contains(item.Reasons, "ai_runtime"), slices.Contains(item.Reasons, "gpu_memory"), slices.Contains(item.Reasons, "high_memory"), slices.Contains(item.Reasons, "high_cpu")
	var shortP, fullP []string
	addBoth := func(s string) { shortP, fullP = append(shortP, s), append(fullP, s) }
	emitIf(hasAI, func() { addBoth(tr("device.interference.reason.ai_runtime")) })
	if item.GPUMemoryBytes > 0 {
		addBoth(trf("device.interference.metric.vram", "size", formatInterferenceBytesCompact(item.GPUMemoryBytes)))
	} else if hasGPU {
		addBoth(tr("device.interference.reason.gpu_memory"))
	}
	if item.RSSBytes > 0 && (hasMem || (!hasAI && !hasGPU && !hasCPU) || (hasAI && item.GPUMemoryBytes == 0 && item.RSSBytes >= 512<<20)) {
		sz := formatInterferenceBytesCompact(item.RSSBytes)
		shortP, fullP = append(shortP, sz), append(fullP, trf("device.interference.metric.memory", "size", sz))
	} else if hasMem {
		addBoth(tr("device.interference.reason.high_memory"))
	}
	if item.CPUPercent >= 1 && (hasCPU || item.CPUPercent >= 5) {
		addBoth(trf("device.interference.metric.cpu", "percent", strconv.Itoa(int(math.Round(item.CPUPercent)))))
	} else if hasCPU {
		addBoth(tr("device.interference.reason.high_cpu"))
	}
	compact, fullDetail = strings.Join(shortP, " · "), strings.Join(fullP, " · ")
	return compact, fullDetail, pick(fullDetail != "", item.Name+" · "+fullDetail, item.Name)
}
func (s *viewState) reusableStandalonePIDForBenchmark() int {
	if svc, ok := s.reusableStandaloneService(s.model, s.engine); ok && svc.Pid > 0 {
		return int(svc.Pid)
	}
	return 0
}
func (s *viewState) renderInterferenceProcessChip(item interferenceProcessItem, warnScale design.StateColorScale, allowClose bool) {
	t, theme := design.TokensOf(), currentTheme()
	metric, fullDetail, tip := formatInterferenceChipMetric(item)
	high, canClose := item.isHighImpact(), allowClose && item.Closable && len(item.Targets) > 0
	chip := rowOf(t.Space.Rel.Atomic, func() {
		txtOf(item.Name, theme.Rem(.88), t.Color.FgPrimary, style.FontWeight(500), singleMin0)
		emitIf(metric != "", func() {
			txtOf("·", theme.Rem(.84), t.Color.FgTertiary, singleEnd)
			txtOf(metric, theme.Rem(.86), pick(high, warnScale.Fg, t.Color.FgSecondary), tnumSingle, noShrink)
		})
		emitIf(canClose, func() {
			closeLabel, dangerScale := trf("device.interference.close.action", "name", item.Name), design.StateScale(design.StateDanger)
			btn := ui.ButtonBase().Group().Role(ui.RoleButton).Style(style.Width(16), style.Height(16), noShrink, style.Radius(t.Radius.Full), centerXY, style.Cursor(style.CursorPointer),
				styleIf(!s.busy, style.Hover(style.Background(dangerScale.SubtleBg)))).Label(closeLabel).Disabled(s.busy)
			btn.Children(func() {
				design.Icon(remixicon.X).Style(style.Width(10), style.Height(10), style.TextColor(t.Color.FgTertiary), styleIf(!s.busy, style.GroupHover(style.TextColor(dangerScale.Fg)))).Role(ui.RoleNone)
			})
			design.Tooltip(btn, closeLabel)
			btn.OnClick(s.withNotify(func() {
				emitIf(item.Closable && len(item.Targets) > 0 && !s.busy && !s.remoteView(), func() {
					s.libraryHwExpanded, s.pendingProcessClose = false, pendingProcessCloseState{true, item.Name, strings.TrimSpace(fullDetail), slices.Clone(item.Targets)}
				})
			}))
		})
	}, maxFill, style.MinWidth(0), style.MinHeight(16+t.Space.Inset.MicroY*2+2), style.Padding(t.Space.Inset.MicroY, pick(canClose, t.Space.Inset.MicroY, t.Space.Inset.MicroX), t.Space.Inset.MicroY, t.Space.Inset.MicroX),
		style.Radius(t.Radius.SM), style.Background(pick(theme.Dark, t.Color.Elevated, t.Color.Surface)), border1(t.Color.BorderSubtle)).Label(tip)
	design.Tooltip(chip, tip)
}
func (s *viewState) renderProcessInterferenceNotice(key string, show bool, snapshot deviceObject, maxShown int, showRecheck bool, excludePIDs ...int) {
	t := design.TokensOf()
	st := strings.TrimSpace(s.engineState.State)
	emitIf(!s.remoteView() && s.engineState.Pid > 0 && strings.TrimSpace(s.engineState.Origin) != core.EngineOriginStandalone && st != "" && st != "stopped" && st != "failed", func() {
		excludePIDs = append(excludePIDs, int(s.engineState.Pid))
	})
	report := extractProcessInterference(snapshot, excludePIDs...)
	maxShown = cmp.Or(maxShown, benchmarkInterferenceMaxShown)
	warnScale, elevated := design.StateScale(design.StateWarning), slices.ContainsFunc(report.Processes, func(it interferenceProcessItem) bool { return it.isHighImpact() })
	collapseReveal(key, show && len(report.Processes) > 0, t.Space.Rel.Atomic, func() {
		row := hcBorderOr(ui.Row().Key(key+"-card").Style(fillMin0, style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control)),
			t.Radius.Control, pick(elevated, warnScale.Solid, t.Color.BorderStrong), pick(elevated, warnScale.SubtleBg, t.Color.Sunken), pick(elevated, warnScale.Border, t.Color.BorderSubtle))
		row.Children(func() {
			vGrow(t.Space.Rel.Tight, func() {
				hWrapCenter(t.Space.Rel.Atomic, func() {
					svgGlyph(defaultStateIcon(design.StateWarning), 14, semanticAccentColor(warnScale))
					capTxt(tr("device.interference.title"), t.Color.FgPrimary, style.FontWeight(600)).Role(ui.RoleStatus)
					emitIf(maxShown > sidebarInterferenceMaxShown, func() { txtOf("· "+tr("device.interference.hint"), currentTheme().Rem(.86), t.Color.FgSecondary) })
				}).Style(fillMin0)
				allowClose, limit := !s.remoteView() && (s.service != nil || s.closeInterferenceProcessFn != nil), min(len(report.Processes), maxShown)
				hWrapCenter(t.Space.Rel.Atomic, func() {
					for _, item := range report.Processes[:limit] {
						s.renderInterferenceProcessChip(item, warnScale, allowClose)
					}
					if remaining := max(report.TotalMatched, len(report.Processes)) - limit; remaining > 0 {
						txtOf(trf("device.interference.more_count", "count", strconv.Itoa(remaining)), currentTheme().Rem(.86), t.Color.FgTertiary, style.FontFeatures("tnum"), style.Padding(t.Space.Inset.MicroY, t.Space.Rel.Atomic))
					}
				}).Style(fillMin0)
			})
			emitIf(showRecheck && !s.remoteView() && s.service != nil, func() {
				refreshIconButton(tr("device.interference.recheck"), s.device.Refreshing || s.actionBusy("refresh-device")).Disabled(s.deviceCollectionBlocked()).OnClick(s.withNotify(s.refreshDevice))
			})
		})
	})
}
func (s *viewState) renderBenchmarkProcessInterference(key string, show bool, excludePIDs ...int) {
	if show && s.win != nil && !s.remoteView() && s.service != nil && !s.busy && !s.device.Refreshing && !s.environmentMissing() {
		now := time.Now()
		tooSoon := !s.lastAutoDeviceRefresh.IsZero() && now.Sub(s.lastAutoDeviceRefresh) < autoDeviceRefreshMinInterval
		if captured, err := time.Parse(time.RFC3339Nano, emptyText(s.device.CapturedAt)); !tooSoon && err == nil && now.Sub(captured) < autoDeviceRefreshMinInterval {
			tooSoon = true
		}
		emitIf(!tooSoon, func() { s.lastAutoDeviceRefresh = now; _ = s.service.RefreshDevice() })
	}
	snapshot, err := parseDeviceSnapshot(s.activeDevice().Snapshot)
	emitIf(err != nil, func() { snapshot = nil })
	s.renderProcessInterferenceNotice(key, show, snapshot, benchmarkInterferenceMaxShown, true, excludePIDs...)
}

type pendingProcessCloseState struct {
	open         bool
	name, detail string
	targets      []platforms.ProcessCloseTarget
}

func (s *viewState) processCloseDialog() {
	d := s.pendingProcessClose
	msg := pick(d.detail != "", trf("device.interference.close.dialog_message", "name", d.name, "detail", d.detail), trf("device.interference.close.dialog_message_plain", "name", d.name))
	alertDialogScaffold(&s.pendingProcessClose.open, alertDialogSpec{
		Key: "process-interference-close-dialog", Title: trf("device.interference.close.dialog_title", "name", d.name), WidthSpaces: 120,
		Body: func() { prettyText(msg).Style(style.TextColor(design.TokensOf().Color.FgSecondary)) },
		Actions: func() {
			button(tr("common.cancel")).OnClick(s.withNotify(func() { s.pendingProcessClose = pendingProcessCloseState{} }))
			dangerButton(tr("device.interference.close.confirm")).Disabled(s.busy).OnClick(s.withNotify(s.confirmCloseInterferenceProcess))
		},
	})
}
func (s *viewState) confirmCloseInterferenceProcess() {
	d := s.pendingProcessClose
	if !d.open || len(d.targets) == 0 || s.busy || s.remoteView() {
		return
	}
	closeFn := s.closeInterferenceProcessFn
	emitIf(closeFn == nil && s.service != nil, func() { closeFn = s.service.CloseInterferenceProcess })
	if closeFn == nil {
		return
	}
	req := platforms.ProcessCloseRequest{Name: d.name, Targets: slices.Clone(d.targets)}
	s.pendingProcessClose = pendingProcessCloseState{}
	if s.isHeadlessView() {
		res, apiErr := closeFn(s.ctx, req)
		s.applyProcessCloseOutcome(req.Name, res, apiErr)
		return
	}
	s.workAs("close-interference-process", func() (string, *core.ApiError) {
		res, apiErr := closeFn(cmp.Or[context.Context](s.ctx, context.Background()), req)
		s.updateView(func() { s.applyProcessCloseOutcome(req.Name, res, apiErr) })
		return "", nil
	})
}
func (s *viewState) applyProcessCloseOutcome(name string, res platforms.ProcessCloseResult, apiErr *core.ApiError) {
	toastID := "interference-close-" + strings.ToLower(strings.TrimSpace(name))
	switch {
	case apiErr != nil || len(res.SkippedReasons) > 0:
		s.enqueueErrorToast(l10n.TRf("device.interference.close.toast_blocked", "name", name))
	case res.Status == "closed" || res.Status == "already_exited":
		s.enqueueStatusToast(l10n.TRf("device.interference.close.toast_closed", "name", name))
	case res.Status == "requested":
		s.enqueueSimpleToast(toastID, toastKindWarning, l10n.TRf("device.interference.close.toast_requested", "name", name), 5*time.Second)
	default:
		s.enqueueErrorToast(l10n.TRf("device.interference.close.toast_blocked", "name", name))
	}
}
