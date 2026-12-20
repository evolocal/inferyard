package pages

import (
	"cmp"
	"context"
	"fmt"
	"inferyard/studio/internal/design"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type speedBackend interface {
	StartContextSpeed(core.StartContextSpeedRequest) (core.RunTask, *core.ApiError)
	CancelRun(string) (core.RunTask, *core.ApiError)
	ReadContextSpeed(context.Context, string) (inferyard.ContextSpeedResult, *core.ApiError)
}

func startSpeedFlow(backend speedBackend, request core.StartContextSpeedRequest) (*speedTask, *core.ApiError) {
	task, e := backend.StartContextSpeed(request)
	if e != nil {
		return nil, e
	}
	return speedFromTask(task), nil
}

func cancelSpeedFlow(backend speedBackend, id string) *core.ApiError {
	_, e := backend.CancelRun(id)
	return e
}

func preserveSpeedResult(prev, next *speedTask) {
	if prev == nil || next == nil {
		return
	}
	if prev.result != nil && next.result == nil {
		next.result, next.samples, next.summary = prev.result, prev.samples, prev.summary
	}
	if prev.id == next.id && prev.stage == speedPartial && next.stage == speedDone {
		next.stage = speedPartial
	}
}

func (s *viewState) loadSpeedTaskAsync(selected *speedTask, fetch func() (inferyard.ContextSpeedResult, *core.ApiError)) {
	w, cp := s.ensureSpeedWorkspace(), *selected
	cp.samples, cp.summary, cp.result = nil, nil, nil
	apply := func(res inferyard.ContextSpeedResult, e *core.ApiError) {
		w.reading = false
		if e != nil {
			errCopy := *e
			w.readErr, w.readError = &errCopy, formatSpeedErrorText(e)
			return
		}
		w.readErr = nil
		applySpeedResult(&cp, res)
		w.opened = &cp
	}
	if s.win == nil && s.updateWindow == nil {
		w.opened, w.readError, w.readErr, w.reading = &cp, "", nil, false
		apply(fetch())
		return
	}
	w.readSeq++
	seq := w.readSeq
	w.opened, w.readError, w.readErr, w.reading = &cp, "", nil, true
	go func() {
		res, e := fetch()
		s.updateView(func() {
			if w.opened != nil && w.opened.id == cp.id && w.readSeq == seq {
				apply(res, e)
			}
		})
	}()
}

func (s *viewState) startSpeed() {
	w := s.speed
	if s.remoteView() || w == nil || s.speedStartBlockReason() != "" || !inferyard.ValidContextSpeedContext(w.context) || !s.guardStandaloneForBenchmark(s.startSpeed) {
		return
	}
	req := core.StartContextSpeedRequest{Model: s.model, Engine: s.engine, Context: w.context}
	s.work(func() (string, *core.ApiError) {
		task, e := startSpeedFlow(s.service, req)
		if e == nil {
			s.updateViewIfActive(func() { s.speed.current, s.speed.opened, s.benchFlowOpen = task, nil, true })
		}
		return "", e
	})
}

func (s *viewState) cancelSpeed() {
	if s.speed == nil || s.speed.current == nil {
		return
	}
	if s.speed.current.nodeID != "" {
		s.cancelRemoteSpeed(s.speed.current.nodeID, s.speed.current.id)
		return
	}
	id := s.speed.current.id
	s.work(func() (string, *core.ApiError) {
		return l10n.TR("speed.toast.cancel_requested"), cancelSpeedFlow(s.service, id)
	})
}

var speedStageFromWire = map[string]speedStage{
	"preparing": speedPreparing, "binding": speedBinding, "planning": speedPlanning,
	"queued": speedQueued, "measuring": speedMeasuring, "reading": speedReading,
	"done": speedDone, "failed": speedFailed, "cancelled": speedCancelled,
}

func speedFromTask(t core.RunTask) *speedTask {
	v := t.ContextSpeed
	r := &speedTask{id: t.TaskId, stage: speedFailed}
	if v == nil {
		r.reason = l10n.TR("speed.error.record_corrupted")
		return r
	}
	r.selectionModel, r.selectionEngine, r.context = v.Model, v.Engine, v.Context
	r.model = cmp.Or(v.DisplayModel, v.Model, l10n.TR("speed.error.model_missing"))
	r.engine = cmp.Or(v.DisplayEngine, v.Engine, l10n.TR("speed.error.engine_missing"))
	r.backend, r.startedAt = core.NormalizeComputeBackend(t.Backend), emptyText(t.StartedAt)
	if stage, ok := speedStageFromWire[v.Stage]; ok {
		r.stage = stage
	}
	switch t.State {
	case "cancelling":
		r.stage = speedCancelling
	case "failed":
		if r.stage <= speedReading || r.stage == speedQueued {
			r.stoppedPhase = speedPhaseCurrent(r.stage) + 1
		}
		r.stage = speedFailed
	case "cancelled":
		if r.stage <= speedReading || r.stage == speedQueued {
			r.stoppedPhase = speedPhaseCurrent(r.stage) + 1
		}
		r.stage = speedCancelled
	}
	if v.Plan != nil {
		r.budget = v.Plan.MaxWallSeconds
	}
	if v.Completed > 0 || v.Batch != nil {
		r.completed = v.Completed
	}
	if t.Error != nil {
		errCopy := *t.Error
		r.apiErr = &errCopy
		r.reason = formatSpeedErrorText(t.Error)
	}
	return r
}

func (s *viewState) speedTaskReasonBanner(r *speedTask) {
	collapseReveal("speed-reason-"+r.id, r.apiErr != nil || r.reason != "", 0, func() {
		if r.apiErr != nil {
			renderErrorRecoveryBanner(errorRecoveryBannerSpec{
				customHeadline: r.reason,
				targetNodeID:   r.nodeID,
				err:            r.apiErr,
				animate:        false,
			})
			return
		}
		noticeBanner(noticeBannerOptions{Key: "speed-reason-notice-" + r.id, Kind: design.StateWarning, Size: bannerCompact, Message: r.reason, NoTransition: true})
	})
}

func (s *viewState) syncSpeedTasks(tasks []core.RunTask) {
	w := s.ensureSpeedWorkspace()
	var remoteHistory []*speedTask
	for _, existing := range w.history {
		if existing != nil && existing.nodeID != "" {
			remoteHistory = append(remoteHistory, existing)
		}
	}
	w.history = nil
	for _, task := range tasks {
		if task.ContextSpeed == nil {
			continue
		}
		r := speedFromTask(task)
		if w.current != nil && w.current.nodeID == "" && w.current.id == r.id {
			preserveSpeedResult(w.current, r)
			w.current = r
		}
		w.history = append(w.history, r)
	}
	w.history = append(w.history, remoteHistory...)
}

func (s *viewState) syncLiveSpeedCurrent(tasks []core.RunTask) {
	if s == nil || s.speed == nil || s.speed.current == nil || s.speed.current.nodeID != "" {
		return
	}
	for _, task := range tasks {
		if task.ContextSpeed != nil && task.TaskId == s.speed.current.id {
			next := speedFromTask(task)
			preserveSpeedResult(s.speed.current, next)
			s.speed.current = next
			return
		}
	}
}

func applySpeedResult(task *speedTask, result inferyard.ContextSpeedResult) {
	task.result, task.model, task.engine, task.context = &result, result.Metadata.Model.DisplayName, result.Metadata.Engine.Release, result.Metadata.SelectedContextTokens
	task.samples, task.summary, task.completed = nil, nil, result.Execution.Counts.Completed
	if task.stage != speedCancelled && result.Execution.Counts.NotExecuted+result.Execution.Counts.Cancelled+result.Execution.Counts.Invalid > 0 {
		task.stage = speedPartial
	}
	loc := l10n.CurrentLocale()
	task.reason = speedReasonsLabel(loc, result.Measurement.Reasons)
	intPtr := func(v *int64) *int {
		if v == nil {
			return nil
		}
		n := int(*v)
		return &n
	}
	for _, sample := range result.Samples {
		c := sample.Columns
		task.samples = append(task.samples, speedSample{
			context: intPtr(c.Context.Value), prompt: intPtr(c.PromptLength.Value),
			seconds: c.Time.Value, prefill: c.Prefill.Value, decode: c.Decode.Value,
			reason: speedReasonsLabel(loc, sample.Measurement.Reasons), missing: speedMissingLabels(loc, c),
		})
	}
	if result.Summary != nil {
		c := result.Summary.Columns
		task.summary = &speedSample{
			context: intPtr(c.Context.Value), prompt: intPtr(c.PromptLength.Value),
			seconds: &c.Time.Median, prefill: &c.Prefill.Median, decode: &c.Decode.Median,
		}
	}
}

func speedElapsedRow(r *speedTask, elapsedSig *ui.Signal[string], elapsedStatic string, pct int, embedBar bool) {
	t := design.TokensOf()
	ui.Row().Key("speed-elapsed-"+r.id).Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			if r.active() && r.stage != speedQueued && r.stage != speedCancelling {
				design.DotLoader(pick(r.stage == speedMeasuring, dots.PatternEqualizer, dots.PatternOrbit), 14, t.Color.Active.Solid, "")
			} else {
				design.StaticStatusDot(design.TokensOf().State.ForKind(speedStageStateKind(r.stage)))
			}
		})
		ui.Text(trf("speed.task.completed_count", "completed", r.completed)).Style(style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.NoShrink(true), style.SingleLine(true))
		ui.Box().Style(style.MinWidth(elapsedPillMinWidth() + tabularSampleWidth("· ", t.Type.Caption, 400))).Children(func() {
			if elapsedSig != nil {
				captionNumSignal(elapsedSig).Style(style.SingleLine(true))
			} else if elapsedStatic != "" {
				captionNum(elapsedStatic).Style(style.SingleLine(true))
			}
		})
		if embedBar {
			ui.Box().Style(style.Grow(1))
			ui.Row().Style(style.MinWidth(tabularSampleWidth("100%", t.Type.Section, 700)), style.NoShrink(true), style.Justify(style.End)).Children(func() {
				ui.Textf("%d%%", pct).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Section), style.FontFeatures("tnum"), style.TextColor(design.TokensOf().State.ForKind(speedStageStateKind(r.stage))), style.SingleLine(true))
			})
		}
	})
}

func speedSampleSlots(r *speedTask) {
	t := design.TokensOf()
	highContrast := currentPreferences().HighContrast
	ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(5, style.Fr(1))), style.Gap(t.Space.Rel.Tight)).Children(func() {
		for idx := range 5 {
			slotLabel := fmt.Sprintf("#%d", idx+1)
			done, active := idx < r.completed, idx == r.completed && r.stage == speedMeasuring
			bg, border, fg := t.Color.Sunken, t.Color.BorderSubtle, t.Color.FgTertiary
			if done {
				bg, border, fg = t.Color.Success.SubtleBg, t.Color.Success.Border, t.Color.Success.Fg
			} else if active {
				bg, border, fg = t.Color.Active.SubtleBg, t.Color.Active.Border, t.Color.Active.Fg
			}
			slotAttrs := []style.Attr{
				style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center),
				style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY),
				style.Radius(t.Radius.Control), style.Background(bg),
			}
			if highContrast {
				slotAttrs = append(slotAttrs, style.BorderWidth(1), style.BorderColor(border))
			}
			ui.Row().Style(slotAttrs...).Children(func() {
				ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					if done || active {
						design.DotStatusMorph(fmt.Sprintf("speed-slot-%s-%d", r.id, idx), pick(done, dots.PatternCheck, dots.PatternEqualizer), 14, pick(done, fg, t.Color.Active.Solid), "")
					}
				})
				ui.Box().Style(style.MinWidth(boldStableWidth(slotLabel, t.Type.Caption)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					attrs := []style.Attr{style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(fg), style.SingleLine(true)}
					if done || active {
						attrs = append(attrs, style.FontWeight(style.Bold))
					}
					ui.Text(slotLabel).Style(attrs...)
				})
			})
		}
	})
}

func (s *viewState) speedResultView() {
	t, w, r := design.TokensOf(), s.speed, s.speed.opened
	stageLabel := tr(speedStageKeys[r.stage])
	metaText := r.id + " · " + stageLabel
	design.ApplyMaterial(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), design.MaterialSunken).Children(func() {
		modelIconBox(s.modelIconHint(r.model), 32, t.Radius.SM)
		vGrow(t.Space.Rel.Atomic, func() {
			truncTextMiddle(r.model+" · "+r.engine+" · "+inferyard.ContextSpeedBundleID, t.Type.Body, 700, t.Color.FgPrimary, false).Selectable()
			truncText(metaText, t.Type.Caption, 400, t.Color.FgSecondary, true)
		})
		computeBackendBadge(s.speedTaskBackend(r))
		smBadge(stageLabel, speedStageKind(r.stage), badgeSoft)
	})
	ui.Column().Key("speed-result-body-"+r.id).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(260), style.Gap(t.Space.Rel.Section), sizeHeightTransition()).Children(func() {
		if w.reading {
			host := ui.Column().Key("speed-result-loading-"+r.id).Style(style.Width(style.Fill), style.MinHeight(260))
			show := delayedVisible(host, "speed-read", true)
			host.Children(func() {
				if show {
					skeletonCard(tr("speed.result.card_title"), 3, tr("speed.result.loading_label"))
				}
			})
			return
		}
		if w.readError != "" || w.readErr != nil {
			actions := func() {
				if r != nil && r.id != "" {
					refreshIconButton(tr("speed.action.retry_read"), false).OnClick(func() {
						s.openSpeed(r.id)
						s.notify()
					})
				}
				outlineIconButton(remixicon.X, tr("dashboard.feedback.close")).OnClick(func() {
					w.readError, w.readErr = "", nil
					s.notify()
				})
			}
			if w.readErr != nil {
				errorRecoveryBanner(w.readErr, actions)
			} else {
				noticeBanner(noticeBannerOptions{Kind: design.StateDanger, Message: w.readError, Actions: actions})
			}
			return
		}
		if r.stage == speedCancelled {
			infoBanner(tr("speed.result.cancelled_notice"))
		} else if r.summary == nil {
			compactNotice(design.StateWarning, tr("speed.result.incomplete_notice"))
		}
		speedResultSummaryCard(w, r)
		speedResultFolds(w, r)
	})
}

func speedResultSummaryCard(w *speedWorkspace, r *speedTask) {
	t := design.TokensOf()
	reportSectionCard(remixicon.Gauge, tr("speed.result.card_title"), nil, func() {
		if r.summary != nil {
			prettyText(tr("speed.result.valid_median")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			if r.result != nil && r.result.Summary != nil {
				v := r.result.Summary.Columns
				design.ApplyMaterial(ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), design.MaterialSunken).Children(func() {
					prettyText(trf("speed.result.range",
						"time_min", fmt.Sprintf("%.2f", v.Time.Min), "time_max", fmt.Sprintf("%.2f", v.Time.Max),
						"prefill_min", fmt.Sprintf("%.2f", v.Prefill.Min), "prefill_max", fmt.Sprintf("%.2f", v.Prefill.Max),
						"decode_min", fmt.Sprintf("%.2f", v.Decode.Min), "decode_max", fmt.Sprintf("%.2f", v.Decode.Max),
					)).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.Grow(1), style.MinWidth(0)).Selectable()
				})
			}
			speedTable(&w.table, tr("speed.table.summary_label"), r, []speedSample{*r.summary})
			return
		}
		prettyText(trf("speed.result.valid_partial", "valid", r.validCount())).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		if len(r.samples) > 0 {
			speedTable(&w.table, tr("speed.table.partial_label"), nil, r.samples)
		}
	})
}

func speedResultFolds(w *speedWorkspace, r *speedTask) {
	if r.summary == nil || r.reason != "" {
		design.FoldKeyed("diagnostics", tr("speed.result.diagnostics_fold"), func() {
			loc, reason := design.ContextLocale(), r.reason
			if r.result != nil {
				reason = speedReasonsLabel(loc, r.result.Measurement.Reasons)
			}
			if reason != "" {
				prettyText(reason).Style(style.TextColor(design.TokensOf().State.ForKind(design.StateWarning)))
			}
			for i, sample := range r.samples {
				if r.result != nil {
					raw := r.result.Samples[i]
					sample.reason, sample.missing = speedReasonsLabel(loc, raw.Measurement.Reasons), speedMissingLabels(loc, raw.Columns)
				}
				if sample.missing != "" {
					prettyText(trf("speed.result.sample_missing", "index", i+1, "detail", sample.missing)).Style(style.FontFeatures("tnum"), style.TextColor(design.TokensOf().State.ForKind(design.StateWarning)))
				}
				if sample.reason != "" {
					prettyText(trf("speed.result.sample_reason", "index", i+1, "reason", sample.reason)).Style(style.FontFeatures("tnum"), style.TextColor(design.TokensOf().State.ForKind(design.StateWarning)))
				}
			}
		})
	}
	if r.summary != nil {
		design.Fold(tr("speed.result.samples_fold"), func() {
			speedTable(&w.samples, tr("speed.table.samples_label"), nil, r.samples)
		})
	}
}
