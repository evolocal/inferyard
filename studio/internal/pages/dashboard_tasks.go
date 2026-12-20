package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"runtime"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func aggregateStatus(runs []core.RunSummary) string {
	priority := map[string]int{"complete": 1, "partial": 2, "dirty": 3, "cancelled": 4}
	state := ""
	for _, r := range runs {
		if priority[r.Status] > priority[state] {
			state = r.Status
		}
	}
	return stateLabel(state)
}

func (s *viewState) resumeDirty() bool {
	return strings.TrimSpace(s.endpoint) != "" || strings.TrimSpace(s.pid) != ""
}

func (s *viewState) closeResumeDialog() {
	s.resumeSource, s.resumeDiscardConfirm, s.endpoint, s.pid = nil, false, "", ""
}

func (s *viewState) resumeDialog() {
	open := s.resumeSource != nil
	openSig := ui.NewSignal(open)
	ui.Watch(openSig.Get, func(cur, prev bool) {
		if prev && !cur && s.resumeSource != nil {
			if s.resumeDirty() {
				s.resumeDiscardConfirm = true
				openSig.Set(true)
			} else {
				s.closeResumeDialog()
			}
			s.notify()
		}
	})
	studioDialogSig(openSig, design.DialogOptions{
		Key:                  "resume-dialog",
		Label:                tr("dashboard.resume.dialog_label"),
		DisableBackdropClose: s.resumeDiscardConfirm,
		DisableEscapeClose:   s.resumeDiscardConfirm,
	}, currentTheme().Space(115), func(panel ui.Element) {
		if s.resumeSource == nil {
			return
		}
		panel.Key("resume-dialog").Style(style.MaxWidth(style.Percent(90)))
		design.DialogScrollScaffold("resume-dialog-scroll",
			func() {
				heading(trf("dashboard.resume.heading", "id", s.resumeSource.RunId), 2)
			},
			func() {
				pathText := s.resumeSource.Path
				pathEl := ui.Text(pathText).Style(style.MinWidth(0), style.SingleLine(true), style.TextColor(style.Palette.TextMuted)).TruncateMiddle().Selectable()
				design.TooltipIfTruncated(pathEl, pathText, pathText, design.TokensOf().Type.Body, false)
				endpointError, pidError := resumeErrors(s.endpoint, s.pid)
				monoField(tr("dashboard.resume.endpoint_label"), tr("dashboard.resume.endpoint_desc"), "", endpointError, &s.endpoint)
				monoField(tr("dashboard.resume.pid_label"), tr("dashboard.resume.pid_desc"), "", pidError, &s.pid)
			},
			func() {
				outlineButton(tr("dashboard.resume.close_button")).OnClick(func() {
					if s.resumeDirty() {
						s.resumeDiscardConfirm = true
					} else {
						s.closeResumeDialog()
					}
					s.notify()
				})
				primaryActionButton(tr("dashboard.resume.confirm_button"), s.actionBusy("resume-run")).
					Disabled(s.busy || s.denied[s.resumeSource.Path]).OnClick(func() {
					s.resume()
					s.notify()
				})
			},
		)
	})
	confirmAlertDialog(&s.resumeDiscardConfirm, tr("dashboard.resume.discard_label"), tr("dashboard.resume.discard_title"), tr("dashboard.resume.discard_message"), tr("dashboard.resume.discard_confirm"), tr("dashboard.resume.discard_cancel"), false, func() {
		s.closeResumeDialog()
		s.notify()
	})
}

func (s *viewState) resume() {
	if ee, pe := resumeErrors(s.endpoint, s.pid); ee != "" || pe != "" {
		s.submissionFailed(&core.ApiError{Code: "invalid_request", Message: cmp.Or(pe, ee)})
		return
	}
	req := core.ResumeRunRequest{FromRun: s.resumeSource.Path}
	endpoint, pid := strings.TrimSpace(s.endpoint), strings.TrimSpace(s.pid)
	if pid != "" {
		value, _ := strconv.ParseInt(pid, 10, 64)
		req.EndpointUrl, req.ServerPid = &endpoint, &value
	}
	s.workAs("resume-run", func() (string, *core.ApiError) {
		task, e := s.service.Resume(req)
		s.updateViewIfActive(func() {
			if e != nil {
				if e.Details["reason"] == "not_resumable" {
					s.denied[req.FromRun] = true
				}
				return
			}
			s.closeResumeDialog()
			if s.task.stage == "done" {
				s.task.stage = ""
			}
			s.selected = "benchmarks"
			s.selectTask(task.TaskId)
		})
		return l10n.TR("dashboard.toast.resume_queued"), e
	})
}

func selectableTable(state *pageTableState, key func(int) any, label func(int) string) {
	if state.Selected == nil {
		index := -1
		state.Selected = &index
	}
	state.Key, state.Label = key, label
}

func selectedRow(state *pageTableState, count int) int {
	if state.Selected == nil || *state.Selected < 0 || *state.Selected >= count {
		return -1
	}
	return *state.Selected
}

func runScore(r core.RunSummary) string {
	if r.Score == nil {
		return l10n.TR("dashboard.score.unrecorded")
	}
	rate := l10n.TR("dashboard.score.no_valid_cases")
	switch gap := r.Score.RateGap(); {
	case gap != "":
		rate = l10n.TRf("dashboard.score.with_gap", "gap", gapDescription(*r.Score, gap))
	case r.Score.Rate != nil:
		rate = fmt.Sprintf("%.1f%%", *r.Score.Rate*100)
	}
	if r.Score.Failed > 0 {
		rate += l10n.TRf("dashboard.score.with_failed", "count", r.Score.Failed)
	}
	return fmt.Sprintf("%d/%d · %s", r.Score.Passed, r.Score.Valid, rate)
}

func benchmarkTaskTitle(task core.RunTask) string {
	label := tr("common.context_speed")
	if speed := task.ContextSpeed; task.Kind == "context_speed" && speed != nil {
		parts := appendNonEmpty(nil, cmp.Or(strings.TrimSpace(speed.DisplayModel), strings.TrimSpace(speed.Model)))
		if speed.Context > 0 {
			parts = append(parts, speedContext(speed.Context))
		}
		return strings.Join(append(parts, label), " · ")
	}
	bundle, model := strings.TrimSpace(emptyText(task.Bundle)), strings.TrimSpace(task.ModelName)
	if model != "" {
		return joinParts(appendNonEmpty(nil, model, bundle))
	}
	if eng := strings.TrimSpace(task.EngineName); eng != "" && bundle != "" {
		return eng + " · " + bundle
	}
	if bundle != "" {
		return bundle
	}
	if base := displayName(emptyText(task.RunPath)); base != "" && base != "." && base != "/" {
		return base
	}
	return label
}

func macOSBatteryWarning(raw json.RawMessage) bool {
	snapshot, err := parseDeviceSnapshot(raw)
	if err != nil || snapshot == nil {
		return false
	}
	hw := snapshot.object("hardware")
	if hw == nil {
		return false
	}
	platform, _ := hw["platform"].(string)
	online, ok := hw["ac_online"].(bool)
	return platform == "Darwin" && ok && !online
}

func failureView(title string, e *core.ApiError, next string) {
	balancedText(title).Style(style.FontWeight(style.Bold), style.TextColor(design.TokensOf().State.ForKind(design.StateDanger)))
	if e != nil {
		errorView(e)
	} else {
		compactNotice(design.StateDanger, tr("dashboard.failure.no_detail"))
	}
	if next != "" {
		prettyText(next).Style(style.TextColor(design.TokensOf().Color.FgSecondary))
	}
}

func localBackendLabel(family string) string {
	switch family {
	case "llama-cpp":
		return pick(runtime.GOOS == "darwin", l10n.TR("dashboard.exec.backend_llamacpp_metal"), "llama.cpp")
	case "mlx-lm":
		return l10n.TR("dashboard.exec.backend_mlx_metal")
	case "omlx":
		return l10n.TR("dashboard.exec.backend_omlx_metal")
	case "":
		return l10n.TR("core.registry.source.local_engine")
	default:
		return cmp.Or(engineFamilyTitle(family, ""), family)
	}
}

func (w *viewState) selectedModel() *core.ModelAsset {
	for i := range w.registry.Models {
		if w.registry.Models[i].Name == w.model {
			return &w.registry.Models[i]
		}
	}
	return nil
}

func localSummaryContextSize(w *viewState) int64 {
	if w == nil {
		return defaultBenchmarkContextSize
	}
	if reused, ok := w.reusableStandaloneService(w.model, w.engine); ok && reused.ContextSize > 0 {
		return reused.ContextSize
	}
	if model := w.selectedModel(); model != nil {
		return w.benchmarkDefaultContext(*model, true, defaultBenchmarkContextSize)
	}
	return w.benchmarkDefaultContext(core.ModelAsset{}, false, defaultBenchmarkContextSize)
}

func prismBackendLabel(w *viewState) string {
	if el, ok := w.checks.Engines[w.engine]; ok {
		if el.Mode == "cpu" {
			return "CPU"
		}
		if label, found := l10nLookupPrefix("", "common.accel.", el.Mode); found {
			return label
		}
		if el.Modes != nil && !el.Modes["metal"] {
			return "CPU"
		}
	}
	if snapshot, err := parseDeviceSnapshot(w.device.Snapshot); err == nil && snapshot != nil {
		hw := snapshot.object("hardware")
		platform, _ := hw["platform"].(string)
		if appleSilicon, ok := hw["apple_silicon"].(bool); ok && !appleSilicon {
			return "CPU"
		}
		if platform == "" || platform == "Darwin" {
			for _, item := range hw.object("gpu").list("devices") {
				if deviceItem(item).flag("metal_supported") {
					return l10n.TR("common.accel.metal")
				}
			}
		}
		if platform != "" && platform != "Darwin" {
			return "CPU"
		}
	}
	if el, ok := w.checks.Engines[w.engine]; ok && el.Modes != nil && el.Modes["metal"] {
		return l10n.TR("common.accel.metal")
	}
	return "CPU"
}

func launchSummaryLine(w *viewState) string {
	if w == nil || w.engine == "" || w.model == "" {
		return ""
	}
	thinking, backend := reasoningModeSummaryLabel(w.effectiveReasoningMode()), prismBackendLabel(w)
	if e := w.localEngine(); e != nil {
		backend = localBackendLabel(e.Family)
		if inferyard.SupportsRuntimeConfig(e.Family) {
			return l10n.TRf("dashboard.exec.summary_polystrata_thinking", "backend", backend, "thinking", thinking)
		}
	}
	return l10n.TRf("dashboard.exec.summary_local", "backend", backend, "context", localSummaryContextSize(w), "thinking", thinking)
}
