package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) renderPreparingSweepRow(activeID string) {
	t, r := design.TokensOf(), s.sweepResultUI()
	compactListRowCard("bench-sweep-prep-"+activeID, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading: func() { engineIconBox(s.engineIconHint(s.engine), 32, iconR) },
			Title:   tr("sweep.tab"), Subtitle: tr("sweep.state.preparing"),
			Trailing: func() {
				hCenter(t.Space.Rel.Atomic, func() {
					inlineBadge(tr("sweep.state.preparing"), design.StateActive, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true})
					outlineIconButton(remixicon.Square, tr("sweep.action.cancel")).Disabled(r.cancellingID == activeID).OnClick(func() { s.cancelSweep(activeID); s.notify() })
				})
			},
		}
	}, nil)
}

func (s *viewState) renderSweepListRow(rec core.SweepRecord) {
	s.renderSweepListRowWithTask(rec, nil)
}

func (s *viewState) sweepRecordEngineInfo(rec core.SweepRecord) (singleEngine string, multiEngineCombo bool) {
	multiEngineCombo = rec.IsCombo() && len(rec.Combo.Engines) > 1
	singleEngine = strings.TrimSpace(rec.Base.Engine)
	if singleEngine == "" && rec.IsCombo() && len(rec.Combo.Engines) == 1 {
		singleEngine = strings.TrimSpace(rec.Combo.Engines[0])
	}
	return singleEngine, multiEngineCombo
}

func (s *viewState) renderSweepRecordIcon(rec core.SweepRecord, boxSize, iconSize, radius float32) {
	singleEngine, multiEngineCombo := s.sweepRecordEngineInfo(rec)
	if multiEngineCombo {
		t := design.TokensOf()
		ui.Box().Style(style.Width(boxSize), style.Height(boxSize), style.Radius(radius), style.NoShrink(true), style.AlignSelf(style.Center), style.Background(brandIconTileBg()), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			design.Icon(remixicon.SlidersHorizontal).Style(style.Width(iconSize), style.Height(iconSize), style.TextColor(t.Color.FgPrimary))
		})
		return
	}
	engineIconBox(s.engineIconHint(cmp.Or(singleEngine, rec.Family)), boxSize, radius)
}

func (s *viewState) renderSweepListRowWithTask(rec core.SweepRecord, liveTask *core.RunTask) {
	c := safeCurrentContext()
	t := design.TokensOf()
	done, failed, excluded, skipped, _ := sweepProgressCounts(rec)
	total, finished := len(rec.Items), done+failed+excluded+skipped
	title := sweepRecordTitleFor(rec)
	nowFn := func() time.Time {
		if now := s.currentClock(); !now.IsZero() {
			return now
		}
		return time.Now()
	}
	loc := design.ContextLocale()
	var subSig *ui.Signal[string]
	sub := trf("sweep.list.subtitle", "done", done, "total", total, "elapsed", sweepElapsedTextFor(loc, rec, nowFn))
	if rec.State == core.SweepStateRunning {
		subSig, _ = liveElapsedSignal(c, rec.CreatedAt, func(elapsed time.Duration) string {
			return l10n.Tf(loc, "sweep.list.subtitle", "done", done, "total", total, "elapsed", formatDurationFor(loc, elapsed))
		}, nil)
		if subSig != nil {
			sub = subSig.Peek()
		}
	}
	singleEngine, multiEngineCombo := s.sweepRecordEngineInfo(rec)
	compactListRowCard("bench-sweep-"+rec.ID, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading:        func() { s.renderSweepRecordIcon(rec, 32, 16, iconR) },
			Title:          title,
			Subtitle:       sub,
			SubtitleSignal: subSig,
			MiddleTruncate: true,
			Trailing: func() {
				if !multiEngineCombo && singleEngine != "" {
					computeBackendBadge(s.engineComputeBackendByName(singleEngine))
				}
				smBadge(tr("sweep.tab"), design.StateNeutral, badgeOutline)
				smBadge(sweepStateLabelFor(rec.State), sweepStateKind(rec.State), badgeDot).Style(style.MinWidth(sweepStateBadgeMinWidth()))
				if rec.State == core.SweepStateInterrupted && !s.sweepContinueBlocked(rec) {
					outlineIconButton(remixicon.Play, tr("sweep.action.continue")).Disabled(s.busy || s.activeSweepID() != "").
						OnClick(func() { s.continueSweep(rec.ID, false); s.notify() })
				} else {
					sz := squareIconButtonSize()
					ui.Box().Style(style.Width(sz), style.Height(sz), style.NoShrink(true))
				}
			},
			OnClick: func() { s.openSweep(rec.ID); s.notify() },
		}
	}, func(rowR float32) {
		collapseReveal("bench-sweep-live-"+rec.ID, rec.State == core.SweepStateRunning, 0, func() {
			if total > 0 {
				ui.Box().Style(style.Width(style.Fill), style.PaddingX(t.Space.Inset.NestedX), style.PaddingBottom(t.Space.Inset.ControlY)).Children(func() {
					progressBar(float64(finished)/float64(total), title).Style(style.Height(4))
				})
			}
			s.renderSweepActiveTrialStrip(rec, liveTask, design.ConcentricRadius(rowR, t.Space.Rel.Atomic))
		})
	})
}

func sweepRunningItem(rec core.SweepRecord, liveTask *core.RunTask) *core.SweepItem {
	if liveTask != nil {
		if tid := strings.TrimSpace(liveTask.TaskId); tid != "" {
			for i := range rec.Items {
				if strings.TrimSpace(rec.Items[i].TaskID) == tid || strings.TrimSpace(rec.Items[i].SmokeTaskID) == tid {
					return &rec.Items[i]
				}
			}
		}
	}
	for i := range rec.Items {
		if rec.Items[i].Status == core.SweepItemRunning {
			return &rec.Items[i]
		}
	}
	return nil
}

type sweepActiveTrialInfo struct {
	headingText  string
	sub          string
	subSig       *ui.Signal[string]
	liveProgress float64
	taskBackend  string
	exclusivity  string
	statusLabel  string
	statusKind   design.StateKind
	engHint      string
}

func resolveSweepTrialTarget(rec core.SweepRecord, item *core.SweepItem, effTask core.RunTask) (model, engine, family string) {
	model, engine, family = strings.TrimSpace(effTask.ModelName), strings.TrimSpace(effTask.EngineName), strings.TrimSpace(effTask.EngineFamily)
	if item != nil {
		return cmp.Or(model, strings.TrimSpace(item.Request.Model)),
			cmp.Or(engine, strings.TrimSpace(item.Request.Engine)),
			cmp.Or(family, item.Family, rec.Family)
	}
	if !rec.IsCombo() {
		model = cmp.Or(model, strings.TrimSpace(rec.Base.Model))
		engine = cmp.Or(engine, strings.TrimSpace(rec.Base.Engine))
	}
	return model, engine, cmp.Or(family, rec.Family)
}

func (s *viewState) buildSweepActiveTrialInfo(rec core.SweepRecord, liveTask *core.RunTask) sweepActiveTrialInfo {
	item := sweepRunningItem(rec, liveTask)
	var effTask core.RunTask
	if liveTask != nil {
		effTask = s.effectiveLiveTask(s.enrichTaskForDisplay(*liveTask))
	}
	model, engine, family := resolveSweepTrialTarget(rec, item, effTask)
	paramSummary := ""
	if item != nil && len(item.Values) > 0 {
		paramSummary = sweepItemParamSummaryFor(rec, *item)
	}
	itemParts := appendNonEmpty(nil, model, pick(rec.IsCombo() || model == "", engine, ""), paramSummary)
	trialSummary := cmp.Or(strings.Join(itemParts, " · "), emptyText(effTask.Bundle), rec.Bundle, core.SweepBundle)

	info := sweepActiveTrialInfo{
		headingText:  trf("sweep.list.current_trial", "item", trialSummary),
		sub:          tr("common.task.prep.starting_engine"),
		liveProgress: -1.0,
		statusKind:   design.StateActive,
		engHint:      s.engineIconHint(cmp.Or(engine, family)),
	}
	if liveTask != nil {
		info.subSig, info.sub = s.benchmarkLiveProgressSignal(effTask)
		info.liveProgress = s.sweepLiveTaskProgress(effTask)
		info.taskBackend, info.exclusivity = effTask.Backend, effTask.Exclusivity
		info.statusLabel, info.statusKind = taskLabelFor(design.ContextLocale(), effTask), runTaskStateKind(effTask)
	}
	if info.taskBackend == "" && engine != "" && !s.remoteView() {
		info.taskBackend = s.engineComputeBackendByName(engine)
	}
	return info
}

func (s *viewState) sweepLiveTaskProgress(effTask core.RunTask) float64 {
	if prog := s.activeTaskProgress(effTask); prog != nil && prog.Total != nil && *prog.Total > 0 && (prog.Done > 0 || prog.CurrentCaseId != nil) {
		return progressValue(prog.Done, prog.Total)
	}
	return -1.0
}

func (s *viewState) renderSweepActiveTrialStrip(rec core.SweepRecord, liveTask *core.RunTask, radius float32) {
	t := design.TokensOf()
	info := s.buildSweepActiveTrialInfo(rec, liveTask)
	iconR := design.ConcentricRadius(radius, t.Space.Rel.Atomic)
	cardDivider()
	ui.Box().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedX)).Children(func() {
		strip := cardInsetWell(ui.Column().Key("bench-sweep-trial-"+rec.ID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).
			Style(style.Radius(radius), style.Hover(style.Background(t.Color.SurfaceHover))).
			Label(info.headingText).
			Role(ui.RoleButton).Focusable().OnClick(func() {
			if liveTask != nil {
				s.selectTask(liveTask.TaskId)
				s.notify()
				return
			}
			s.openSweep(rec.ID)
			s.notify()
		})
		wrapTrailing := compactForWidth(containerWidth(strip, 0), 560)
		var headEl, subEl ui.Element
		strip.Children(func() {
			headEl, subEl = renderSweepActiveTrialRow(rec.ID, info, iconR, wrapTrailing)
			progressBar(info.liveProgress, info.headingText).Style(style.Height(3))
		})
		attachSweepActiveTrialTooltip(strip, info, headEl, subEl)
	})
}

func renderSweepActiveTrialRow(recID string, info sweepActiveTrialInfo, iconR float32, wrapTrailing bool) (ui.Element, ui.Element) {
	t := design.TokensOf()
	var headEl, subEl ui.Element
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		engineIconBox(info.engHint, 24, iconR)
		ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			minTitleW := pick(wrapTrailing, float32(180), float32(140))
			ui.Column().Style(style.Grow(1), style.MinWidth(minTitleW), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				headEl = ui.Text(info.headingText).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Bold), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				ui.Box().Style(style.Width(style.Fill), style.MinHeight(captionLineHeight())).Children(func() {
					if info.subSig != nil {
						subEl = captionNumSignal(info.subSig).Style(style.MinWidth(0), style.SingleLine(true))
					} else if info.sub != "" {
						subEl = captionNum(info.sub).Style(style.MinWidth(0), style.SingleLine(true))
					}
				})
			})
			ui.Row().Style(style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				if core.ComputeBackendLabel(info.taskBackend) != "" {
					ui.Box().Key("sweep-trial-backend-"+recID).Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
						computeBackendBadge(info.taskBackend)
					})
				}
				collapseExclusivityBadge("sweep-trial-excl-"+recID, info.exclusivity)
				ui.Box().Key("sweep-trial-status-"+recID).Style(style.MinWidth(taskStatusBadgeMinWidth()), style.MinHeight(badgeRowMinHeight()), style.NoShrink(true), style.Align(style.End), style.Justify(style.Center), siblingPositionTransition()).Children(func() {
					if info.statusLabel != "" {
						smBadge(info.statusLabel, info.statusKind, badgeDot).Style(style.MinWidth(taskStatusBadgeMinWidth()))
					}
				})
			})
		})
	})
	return headEl, subEl
}

func attachSweepActiveTrialTooltip(strip ui.Element, info sweepActiveTrialInfo, headEl, subEl ui.Element) {
	t := design.TokensOf()
	var tips []string
	if isElementTextTruncated(headEl, info.headingText, info.headingText, t.Type.Caption, 700) {
		tips = append(tips, info.headingText)
	}
	if info.sub != "" && isElementTextTruncated(subEl, info.sub, info.sub, t.Type.Caption, 400) {
		tips = append(tips, info.sub)
	}
	if len(tips) > 0 {
		fullTip := strings.Join(tips, "\n")
		strip.Description(fullTip)
		design.Tooltip(strip, fullTip)
	}
}

func (s *viewState) renderRunningSweeps(items *design.StaggerList, tasks []core.RunTask, lookup sweepRunLookup) (bool, map[string]bool) {
	activeID := s.activeSweepID()
	found, listedActive := false, false
	absorbed, liveBySweep := map[string]bool{}, map[string]*core.RunTask{}
	for i := range tasks {
		task := tasks[i]
		if terminal(task.State) || task.Queued || task.State == "queued" {
			continue
		}
		if sid := lookup.sweepIDForTask(task); sid != "" && liveBySweep[sid] == nil {
			taskCopy := task
			liveBySweep[sid] = &taskCopy
		}
	}
	for _, rec := range s.sweeps {
		if rec.State != core.SweepStateRunning || !s.sweepOnActiveNode(rec) {
			continue
		}
		found = true
		if rec.ID == activeID {
			listedActive = true
		}
		liveTask := liveBySweep[rec.ID]
		if liveTask != nil {
			absorbed[liveTask.TaskId] = true
		}
		recCopy, liveCopy := rec, liveTask
		items.Item("sweep-"+recCopy.ID, func() { s.renderSweepListRowWithTask(recCopy, liveCopy) })
	}
	if activeID != "" && !listedActive && !s.remoteView() {
		found = true
		items.Item("sweep-prep-"+activeID, func() { s.renderPreparingSweepRow(activeID) })
	}
	return found, absorbed
}

func sweepNeedsQualityBackfill(rec core.SweepRecord) bool {
	for _, it := range rec.Items {
		if it.Metrics != nil && it.Metrics.QualityComplete == nil && strings.TrimSpace(it.ReportPath) != "" {
			return true
		}
	}
	return false
}

func preserveSweepQualityBackfill(next *core.SweepRecord, prev core.SweepRecord) {
	if next == nil || next.ID != prev.ID || len(next.Items) != len(prev.Items) {
		return
	}
	for i := range next.Items {
		cur, old := &next.Items[i], prev.Items[i]
		if cur.Metrics == nil || cur.Metrics.QualityComplete != nil || old.Metrics == nil || old.Metrics.QualityComplete == nil || cur.RunID != old.RunID || cur.ReportPath != old.ReportPath {
			continue
		}
		v := *old.Metrics.QualityComplete
		cur.Metrics.QualityComplete = &v
		if !v {
			cur.Metrics.Rate = nil
		} else if cur.Metrics.Rate == nil && old.Metrics.Rate != nil {
			r := *old.Metrics.Rate
			cur.Metrics.Rate = &r
		}
	}
}

func sweepProgressCounts(rec core.SweepRecord) (done, failed, excluded, skipped, active int) {
	done, failed, blocked, excluded, skipped, active := sweepDetailedCounts(rec)
	return done, failed, excluded, skipped + blocked, active
}

func sweepDetailedCounts(rec core.SweepRecord) (done, failed, blocked, excluded, skipped, active int) {
	for _, it := range rec.Items {
		switch it.Status {
		case core.SweepItemDone:
			done++
		case core.SweepItemFailed:
			failed++
		case core.SweepItemSmokeBlocked:
			blocked++
		case core.SweepItemExcluded:
			excluded++
		case core.SweepItemSkipped:
			skipped++
		default:
			active++
		}
	}
	return
}

func sweepElapsedText(rec core.SweepRecord, nowFn func() time.Time) string {
	return sweepElapsedTextFor(l10n.CurrentLocale(), rec, nowFn)
}

func sweepElapsedTextFor(loc string, rec core.SweepRecord, nowFn func() time.Time) string {
	start, err := time.Parse(time.RFC3339Nano, rec.CreatedAt)
	if err != nil {
		return "—"
	}
	var end time.Time
	if rec.State == core.SweepStateRunning {
		end = nowFn()
	} else {
		end, _ = time.Parse(time.RFC3339Nano, rec.UpdatedAt)
		for _, it := range rec.Items {
			if t, err := time.Parse(time.RFC3339Nano, it.FinishedAt); err == nil && t.After(end) {
				end = t
			}
		}
	}
	if end.Before(start) || end.IsZero() {
		return "—"
	}
	return formatDurationFor(loc, end.Sub(start))
}

func formatSweepPassRate(m *core.ReportCompareMetrics) string {
	if m == nil || (m.Passed == nil && m.Valid == nil) {
		return "—"
	}
	if m.QualityComplete != nil && *m.QualityComplete && m.Passed != nil && m.Valid != nil && *m.Valid > 0 {
		return fmt.Sprintf("%.1f%% (%d/%d)", float64(*m.Passed)*100/float64(*m.Valid), *m.Passed, *m.Valid)
	}
	return reportNumber(m.Passed) + " / " + reportNumber(m.Valid)
}

func formatSweepSpeed(m *core.ReportCompareMetrics, metric string) string {
	if v := core.SweepSpeedTPS(m, metric); v != nil {
		return reportDecimal(*v) + " tok/s"
	}
	return "—"
}

func sweepSpeedTitleFor(metric string) string {
	return l10n.T(design.ContextLocale(), pick(metric == core.SweepSpeedDecode, "common.metric.decode_speed", "common.metric.output_throughput"))
}

func formatSweepPeakMemory(m *core.ReportCompareMetrics) string {
	if m == nil || m.PeakMemoryBytes == nil {
		return "—"
	}
	return fmt.Sprintf("%.2f GiB", *m.PeakMemoryBytes/(1<<30))
}
