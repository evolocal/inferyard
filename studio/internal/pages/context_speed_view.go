package pages

import (
	"cmp"
	"context"
	"fmt"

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
	if prev != nil && prev.result != nil && next.result == nil {
		next.result, next.samples, next.summary = prev.result, prev.samples, prev.summary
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
	if w == nil || s.speedStartBlockReason() != "" || !inferyard.ValidContextSpeedContext(w.context) || !s.guardStandaloneForBenchmark(s.startSpeed) {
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
		r.stage = speedFailed
	case "cancelled":
		r.stage = speedCancelled
	}
	if v.Plan != nil {
		r.budget = v.Plan.MaxWallSeconds
	}
	if v.Completed > 0 || v.Batch != nil {
		r.completed = v.Completed
	}
	if t.Error != nil {
		r.reason = formatSpeedErrorText(t.Error)
	}
	return r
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

func speedElapsedRow(c *ui.Context, r *speedTask, elapsed string, pct int, embedBar bool) {
	t := tokens(c)
	ui.Row(c.Key("speed-elapsed-" + r.id)).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
		ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if r.active() && r.stage != speedQueued && r.stage != speedCancelling {
				dotLoader(c, pick(r.stage == speedMeasuring, dots.PatternEqualizer, dots.PatternOrbit), 14, t.Color.Active.Solid, "")
			} else {
				staticStatusDot(c, stateColor(c, speedStageStateKind(r.stage)))
			}
		})
		ui.Text(c, trf(c, "speed.task.completed_count", "completed", r.completed)).Bold().FontFeatures("tnum").Shrink(0).SingleLine()
		ui.Box(c).MinWidth(elapsedPillMinWidth(c) + tabularSampleWidth(c, "· ", t.Type.Caption, 400)).Children(func() {
			if elapsed != "" {
				captionNum(c, "· "+elapsed).SingleLine()
			}
		})
		if embedBar {
			ui.Box(c).Grow(1)
			ui.Row(c).MinWidth(tabularSampleWidth(c, "100%", t.Type.Section, 700)).Shrink(0).Justify(ui.End).Children(func() {
				ui.Text(c, fmt.Sprintf("%d%%", pct)).Bold().FontSize(t.Type.Section).FontFeatures("tnum").TextColor(stateColor(c, speedStageStateKind(r.stage))).SingleLine()
			})
		}
	})
}

func speedSampleSlots(c *ui.Context, r *speedTask) {
	t := tokens(c)
	ui.Grid(c).FillWidth().Columns(5).Gap(t.Space.Rel.Tight).Children(func() {
		for idx := range 5 {
			slotLabel := fmt.Sprintf("#%d", idx+1)
			done, active := idx < r.completed, idx == r.completed && r.stage == speedMeasuring
			bg, border, fg := t.Color.Sunken, t.Color.BorderSubtle, t.Color.FgTertiary
			if done {
				bg, border, fg = t.Color.Success.SubtleBg, t.Color.Success.Border, t.Color.Success.Fg
			} else if active {
				bg, border, fg = t.Color.Active.SubtleBg, t.Color.Active.Border, t.Color.Active.Fg
			}
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.Center).Gap(t.Space.Rel.Atomic).
				Padding(t.Space.Inset.NestedY).Radius(t.Radius.Control).Background(bg).Border(1, border).Children(func() {
				ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					if done || active {
						dotStatusMorph(c, fmt.Sprintf("speed-slot-%s-%d", r.id, idx), pick(done, dots.PatternCheck, dots.PatternEqualizer), 14, pick(done, fg, t.Color.Active.Solid), "")
					}
				})
				ui.Box(c).MinWidth(boldStableWidth(c, slotLabel, t.Type.Caption)).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					txt := ui.Text(c, slotLabel).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(fg).SingleLine()
					if done || active {
						txt.Bold()
					}
				})
			})
		}
	})
}

func (s *viewState) speedResultView(c *ui.Context) {
	t, w, r := tokens(c), s.speed, s.speed.opened
	stageLabel := tr(c, speedStageKeys[r.stage])
	metaText := r.id + " · " + stageLabel
	applyMaterial(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Group).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), materialSunken).Children(func() {
		modelIconBox(c, s.modelIconHint(r.model), 32, t.Radius.SM)
		vGrow(c, t.Space.Rel.Atomic, func() {
			truncTextMiddle(c, r.model+" · "+r.engine+" · "+inferyard.ContextSpeedBundleID, t.Type.Body, 700, t.Color.FgPrimary, false).Selectable()
			truncText(c, metaText, t.Type.Caption, 400, t.Color.FgSecondary, true)
		})
		computeBackendBadge(c, s.speedTaskBackend(r))
		smBadge(c, stageLabel, speedStageKind(r.stage), badgeSoft)
	})
	ui.Column(c.Key("speed-result-body-" + r.id)).FillWidth().MinWidth(0).MinHeight(260).Gap(t.Space.Rel.Section).Transition(sizeHeightTransition(c)).Children(func() {
		if w.reading {
			host := ui.Column(c.Key("speed-result-loading-" + r.id)).FillWidth().MinHeight(260)
			show := delayedVisible(c, host, "speed-read", true)
			host.Children(func() {
				if show {
					skeletonCard(c, tr(c, "speed.result.card_title"), 3, tr(c, "speed.result.loading_label"))
				}
			})
			return
		}
		if w.readError != "" || w.readErr != nil {
			actions := func() {
				if r != nil && r.id != "" {
					refreshIconButton(c, tr(c, "speed.action.retry_read"), false).OnClick(func() { s.openSpeed(r.id) })
				}
				outlineIconButton(c, remixicon.X, tr(c, "dashboard.feedback.close")).OnClick(func() { w.readError, w.readErr = "", nil })
			}
			if w.readErr != nil {
				errorRecoveryBanner(c, w.readErr, actions)
			} else {
				noticeBanner(c, noticeBannerOptions{Kind: stateDanger, Message: w.readError, Actions: actions})
			}
			return
		}
		if r.stage == speedCancelled {
			infoBanner(c, tr(c, "speed.result.cancelled_notice"))
		} else if r.summary == nil {
			compactNotice(c, stateWarning, tr(c, "speed.result.incomplete_notice"))
		}
		speedResultSummaryCard(c, w, r)
		speedResultFolds(c, w, r)
	})
}

func speedResultSummaryCard(c *ui.Context, w *speedWorkspace, r *speedTask) {
	t := tokens(c)
	reportSectionCard(c, remixicon.Gauge, tr(c, "speed.result.card_title"), nil, func() {
		if r.summary != nil {
			prettyText(c, tr(c, "speed.result.valid_median")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
			if r.result != nil && r.result.Summary != nil {
				v := r.result.Summary.Columns
				applyMaterial(c, ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), materialSunken).Children(func() {
					prettyText(c, trf(c, "speed.result.range",
						"time_min", fmt.Sprintf("%.2f", v.Time.Min), "time_max", fmt.Sprintf("%.2f", v.Time.Max),
						"prefill_min", fmt.Sprintf("%.2f", v.Prefill.Min), "prefill_max", fmt.Sprintf("%.2f", v.Prefill.Max),
						"decode_min", fmt.Sprintf("%.2f", v.Decode.Min), "decode_max", fmt.Sprintf("%.2f", v.Decode.Max),
					)).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary).Grow(1).MinWidth(0).Selectable()
				})
			}
			speedTable(c.Key("speed-summary"), &w.table, tr(c, "speed.table.summary_label"), r, []speedSample{*r.summary})
			return
		}
		prettyText(c, trf(c, "speed.result.valid_partial", "valid", r.validCount())).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		if len(r.samples) > 0 {
			speedTable(c.Key("speed-partial"), &w.table, tr(c, "speed.table.partial_label"), nil, r.samples)
		}
	})
}

func speedResultFolds(c *ui.Context, w *speedWorkspace, r *speedTask) {
	if r.summary == nil || r.reason != "" {
		componentFoldKeyed(c.Key(r.id), "diagnostics", tr(c, "speed.result.diagnostics_fold"), func() {
			loc, reason := contextLocale(c), r.reason
			if r.result != nil {
				reason = speedReasonsLabel(loc, r.result.Measurement.Reasons)
			}
			if reason != "" {
				prettyText(c, reason).TextColor(stateColor(c, stateWarning))
			}
			for i, sample := range r.samples {
				if r.result != nil {
					raw := r.result.Samples[i]
					sample.reason, sample.missing = speedReasonsLabel(loc, raw.Measurement.Reasons), speedMissingLabels(loc, raw.Columns)
				}
				if sample.missing != "" {
					prettyText(c, trf(c, "speed.result.sample_missing", "index", i+1, "detail", sample.missing)).FontFeatures("tnum").TextColor(stateColor(c, stateWarning))
				}
				if sample.reason != "" {
					prettyText(c, trf(c, "speed.result.sample_reason", "index", i+1, "reason", sample.reason)).FontFeatures("tnum").TextColor(stateColor(c, stateWarning))
				}
			}
		})
	}
	if r.summary != nil {
		componentFold(c, tr(c, "speed.result.samples_fold"), func() {
			speedTable(c.Key("speed-samples"), &w.samples, tr(c, "speed.table.samples_label"), nil, r.samples)
		})
	}
}

func speedTable(c *ui.Context, state *pageTableState, label string, summaryTask *speedTask, rows []speedSample) {
	rem := c.Theme().Rem
	first := pick(summaryTask != nil, ui.TableColumn{Title: tr(c, "common.col.model_engine"), MinWidth: rem(18)}, ui.TableColumn{Title: tr(c, "speed.col.sample"), Width: rem(6.5)})
	columns := []ui.TableColumn{
		first,
		{Title: tr(c, "speed.col.context_tokens"), MinWidth: rem(11)},
		{Title: tr(c, "speed.col.prompt_tokens"), MinWidth: rem(13.5)},
		{Title: tr(c, "speed.col.input_time"), MinWidth: rem(10.5)},
		{Title: tr(c, "speed.col.prefill"), MinWidth: rem(11)},
		{Title: tr(c, "common.col.decode_tps"), MinWidth: rem(11)},
	}
	loc := contextLocale(c)
	selectableTable(state, func(i int) any { return i }, func(i int) string { return l10n.Tf(loc, "speed.table.row_label", "index", i+1) })
	applyMaterial(c, ui.Box(c).FillWidth().MinWidth(0).Clip(), materialInset).Children(func() {
		pageTable(c, state, label, columns, len(rows), func(row, col int) {
			v := rows[row]
			if col == 0 {
				if summaryTask != nil {
					speedIdentity(c, summaryTask)
				} else {
					ui.Text(c, fmt.Sprintf("#%d", row+1)).FontFeatures("tnum").SingleLine()
				}
				return
			}
			prompt, ctxStr := "—", "—"
			if v.prompt != nil {
				prompt = fmt.Sprint(*v.prompt)
			}
			if v.context != nil {
				ctxStr = speedContext(*v.context)
			}
			val := []string{"", ctxStr, prompt, speedNumber(v.seconds), speedNumber(v.prefill), speedNumber(v.decode)}[col]
			cell := ui.Text(c, val).FontFeatures("tnum").SingleLine()
			if val == "—" {
				cell.TextColor(tokens(c).Color.FgTertiary)
			}
		}).Shrink(0)
	})
}

func (s *viewState) speedHistoryView(c *ui.Context) {
	if s.speed == nil || len(s.speed.history) == 0 {
		return
	}
	w := s.speed
	sel := selectedRow(&w.historyTable, len(w.history))
	selectedID := ""
	if sel >= 0 {
		selectedID = w.history[sel].id
	}
	reportSectionCard(c, remixicon.Gauge, tr(c, "speed.history.card_title"), func() {
		primaryIconButton(c, remixicon.Eye, tr(c, "speed.history.open_result")).Disabled(sel < 0).OnClick(func() {
			if selectedID != "" {
				s.openSpeed(selectedID)
			}
		})
	}, func() {
		selectableTable(&w.historyTable, func(i int) any { return w.history[i].id }, func(i int) string { return w.history[i].id })
		t, rem := tokens(c), c.Theme().Rem
		applyMaterial(c, ui.Box(c).FillWidth().MinWidth(0).Clip(), materialInset).Children(func() {
			pageTable(c.Key("speed-history"), &w.historyTable, tr(c, "speed.history.table_label"), []ui.TableColumn{
				{Title: tr(c, "speed.history.col_task"), MinWidth: rem(15)}, {Title: tr(c, "common.col.model_engine"), MinWidth: rem(20)},
				{Title: tr(c, "common.context"), MinWidth: rem(6.5)}, {Title: tr(c, "common.status"), MinWidth: rem(15)},
			}, len(w.history), func(row, col int) {
				r := w.history[row]
				switch col {
				case 0:
					truncTextMiddle(c, r.id, t.Type.Body, 400, t.Color.FgPrimary, true)
				case 1:
					speedIdentity(c, r)
				case 2:
					ui.Text(c, speedContext(r.context)).FontFeatures("tnum").SingleLine()
				case 3:
					smBadge(c, tr(c, speedStageKeys[r.stage]), speedStageKind(r.stage), badgeDot)
				}
			}).MaxHeight(rem(4) * 6)
		})
		if i := selectedRow(&w.historyTable, len(w.history)); i >= 0 && w.historyTable.submitted {
			s.openSpeed(w.history[i].id)
		}
	})
}
