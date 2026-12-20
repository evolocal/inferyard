package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func sweepItemDurationText(item core.SweepItem) string {
	from, err1 := time.Parse(time.RFC3339Nano, strings.TrimSpace(item.StartedAt))
	to, err2 := time.Parse(time.RFC3339Nano, strings.TrimSpace(item.FinishedAt))
	if err1 != nil || err2 != nil || !to.After(from) {
		return ""
	}
	return formatDurationFor(design.ContextLocale(), to.Sub(from))
}

func buildSweepDetailFacts(rec core.SweepRecord, item core.SweepItem) []factGridItem {
	t := design.TokensOf()
	var facts []factGridItem
	if item.Request.ContextSize > 0 {
		facts = append(facts, factGridItem{
			Label: tr("sweep.axis.context_size"), Value: formatContextTokens(item.Request.ContextSize), Monospace: true,
		})
	}
	if dur := sweepItemDurationText(item); dur != "" {
		facts = append(facts, factGridItem{
			Label: tr("common.duration"), Value: dur, Monospace: true,
		})
	}
	if flips := formatSweepPairedFlips(item.PairedFlips); flips != "" {
		pf := item.PairedFlips
		facts = append(facts, factGridItem{
			Label: tr("sweep.result.paired_flips"),
			ValueNode: func() {
				ui.Text(flips).Style(style.FontSize(t.Type.Body), style.FontWeight(500), style.FontFeatures("tnum"), style.TextColor(sweepPairedFlipsColor(pf))).Selectable()
			},
		})
	}
	if smokeSummary := sweepSmokeSummaryText(rec, item); smokeSummary != "" {
		facts = append(facts, factGridItem{
			Label: tr("sweep.smoke.label"), Value: smokeSummary, FullWidth: len(facts) == 0,
		})
	}
	if item.Status == core.SweepItemExcluded {
		if reason := sweepExcludeSummary(item); reason != "" {
			facts = append(facts, factGridItem{
				Label: sweepItemStatusLabelFor(item.Status), Value: reason, FullWidth: true,
			})
		}
	}
	if len(facts) == 0 {
		facts = append(facts, factGridItem{
			Label: tr("common.status"), Value: sweepItemStatusLabelFor(item.Status),
		})
	}
	return facts
}

func renderSweepDetailFlagStrip(rec core.SweepRecord, item core.SweepItem) {
	flags := sweepStatusWarningFlags(rec, item)
	hasBlocked := item.Status == core.SweepItemSmokeBlocked
	if len(flags) == 0 && !hasBlocked {
		return
	}
	t := design.TokensOf()
	hWrapCenter(t.Space.Rel.Atomic, func() {
		if hasBlocked {
			smBadge(sweepItemStatusLabelFor(item.Status), design.StateWarning, badgeDot)
		}
		if item.Exclusivity == core.ExclusivityExternal {
			smBadge(tr("sweep.result.interfered"), design.StateWarning, badgeSoft)
		}
		renderSweepTuningBadges(item)
		if core.SweepUnranked(item, core.SweepDisplayMetric(rec)) {
			smBadge(tr("sweep.result.unranked"), design.StateNeutral, badgeOutline)
		} else if sweepBelowFloor(rec, item) {
			smBadge(tr("sweep.result.below_floor"), design.StateWarning, badgeOutline)
		}
	})
}

func (s *viewState) renderSweepDetailHeader(rec core.SweepRecord, item core.SweepItem, r *sweepResultState) {
	t := design.TokensOf()
	hasCmd, hasLog, hasReport, hasSmokeReport, canSave := len(item.Command) > 0, len(item.LogTail) > 0, item.ReportPath != "", item.SmokeReportPath != "", item.Status == core.SweepItemDone
	cmdExpanded, logExpanded, saveOpen := r.expandedCmd[item.Index], r.expandedLog[item.Index], r.saveItemIndex == item.Index
	facts := buildSweepDetailFacts(rec, item)

	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Start), style.Gap(t.Space.Rel.Group)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Tight)).Children(func() {
			factGrid(facts, factGridOptions{MaxCols: 3, MinColWidth: 140})
			renderSweepDetailFlagStrip(rec, item)
		})
		if !(hasCmd || hasLog || hasReport || hasSmokeReport || canSave) {
			return
		}
		actionLabel := func(base string) string { return fmt.Sprintf("%s · #%d", base, item.Index+1) }
		design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
			if hasCmd {
				tip := tr(pick(cmdExpanded, "sweep.action.hide_command", "sweep.action.show_command"))
				sweepDetailToggleIconButton(remixicon.Code, tip, actionLabel(tip), cmdExpanded, func() {
					r.expandedCmd[item.Index] = !cmdExpanded
					s.notify()
				})
			}
			if hasLog {
				tip := tr(pick(logExpanded, "sweep.action.hide_log", "sweep.action.show_log"))
				sweepDetailToggleIconButton(remixicon.FileText, tip, actionLabel(tip), logExpanded, func() {
					r.expandedLog[item.Index] = !logExpanded
					s.notify()
				})
			}
			var overflow []moreMenuItem
			if hasReport && hasSmokeReport {
				overflow = append(overflow, moreMenuItem{
					Label: tr("sweep.action.view_smoke_report"),
					Icon:  remixicon.Eye,
					OnClick: func() {
						s.openSweepReport(rec.ID, item.SmokeReportPath)
					},
				})
			}
			if canSave {
				overflow = append(overflow, moreMenuItem{
					Label: tr("sweep.action.save_preset"),
					Icon:  remixicon.FolderPlus,
					OnClick: func() {
						if saveOpen {
							r.saveItemIndex = -1
						} else {
							r.saveItemIndex, r.revealItemIndex, r.saveNameDraft, r.saveConfirmOverwrite, r.saveError = item.Index, item.Index, sweepDefaultPresetName(rec.ID), false, ""
						}
					},
				})
			}
			if len(overflow) > 0 {
				moreMenuButton(moreMenuOptions{
					ID:    fmt.Sprintf("sweep-detail-more-%s-%d", rec.ID, item.Index),
					Items: overflow,
				})
			}
			if hasReport {
				repLabel := tr("common.action.view_report")
				sizedIconLabelButton(design.ButtonPrimary, design.SizeSM, buttonIconLeading, remixicon.Eye, repLabel).
					Label(actionLabel(repLabel)).
					OnClick(func() { s.openSweepReport(rec.ID, item.ReportPath); s.notify() })
			} else if hasSmokeReport {
				smokeLabel := tr("sweep.action.view_smoke_report")
				sizedIconLabelButton(design.ButtonPrimary, design.SizeSM, buttonIconLeading, remixicon.Eye, smokeLabel).
					Label(actionLabel(smokeLabel)).
					OnClick(func() { s.openSweepReport(rec.ID, item.SmokeReportPath); s.notify() })
			}
		})
	})
}

func (s *viewState) renderSweepItemDetail(rec core.SweepRecord, item core.SweepItem, r *sweepResultState, table *pageTableState, layout sweepTableLayout) {
	t := design.TokensOf()
	leftPad := layout.padX
	if !layout.compact {
		leftPad = layout.padX + layout.idxW + layout.colGap
	}

	detailEl := ui.Column().Key(fmt.Sprintf("sweep-detail-%s-%d", rec.ID, item.Index)).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Background(t.Color.Sunken), sizeHeightTransition())
	detailEl.Children(func() {
		ui.Box().Style(style.Width(style.Fill), style.PaddingStart(leftPad), style.PaddingEnd(layout.padX)).Children(func() { cardDivider() })
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), style.PaddingTop(t.Space.Inset.NestedY), style.PaddingBottom(t.Space.Inset.NestedX), style.PaddingStart(leftPad), style.PaddingEnd(layout.padX)).Children(func() {
			s.renderSweepDetailHeader(rec, item, r)
			errorLogTail := renderSweepDetailError(item)
			s.renderSweepDetailPanels(rec, item, r, errorLogTail)
		})
	})

	if r.revealItemIndex == item.Index {
		detailEl.ScrollIntoView(ui.ScrollIntoViewOptions{Animation: &ui.Smooth})
		if r.saveItemIndex == item.Index {
			if r.saveInputFocus.Valid() {
				r.saveInputFocus.Focus()
			}
		} else if table != nil {
			table.Focus()
		}
		r.revealItemIndex = -1
	}
}

func parseSweepSpeedFloor(raw string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	ok := err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0
	return pick(ok, f, 0.0), ok
}

func parseSweepBaseContext(raw string) (int64, bool) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return pick(err == nil && n > 0, n, int64(0)), err == nil && n > 0
}

func formatSweepMemoryPair(estimated, available float64) (string, string) {
	for _, prec := range []int{1, 2, 3, 4} {
		est, avail := strconv.FormatFloat(estimated, 'f', prec, 64), strconv.FormatFloat(available, 'f', prec, 64)
		if est != avail || estimated <= available {
			return est, avail
		}
	}
	return strconv.FormatFloat(estimated, 'f', -1, 64), strconv.FormatFloat(available, 'f', -1, 64)
}

func sweepFixedSlotInfo(family string, base core.StandaloneStartRequest) (labelKey, value string, ok bool) {
	return sweepFixedSlotInfoFor(l10n.CurrentLocale(), family, base)
}

func sweepFixedSlotInfoFor(loc, family string, base core.StandaloneStartRequest) (labelKey, value string, ok bool) {
	if cleaned, cleanOK := core.SanitizeExtraArgs(base.ExtraArgs); cleanOK {
		base.ExtraArgs = cleaned
	}
	p := core.ParseRunParams(family, base)
	switch {
	case family == "" || family == "llama-cpp":
		return "common.max_concurrency", pick(p.ParallelSlots != "", "-np "+p.ParallelSlots, l10n.T(loc, "common.default")), true
	case family == "vllm":
		return "sweep.fixed.max_num_seqs", pick(p.MaxNumSeqs != "", "--max-num-seqs "+p.MaxNumSeqs, l10n.T(loc, "common.default")), true
	}
	return "", "", false
}

func (s *viewState) sweepEstimatedDuration(pending int) (time.Duration, bool) {
	if pending <= 0 || s.model == "" || s.engine == "" {
		return 0, false
	}
	model, hasModel := s.findModelAsset(s.model)
	modelPath, family := pick(hasModel, cleanMatchPath(model.Path), ""), s.serviceParamsEngineFamily(s.engine)
	var total time.Duration
	var count int
	for _, run := range s.historyRuns() {
		if (run.Status != "complete" && run.Status != "completed") || emptyText(run.Bundle) != core.SweepBundle {
			continue
		}
		runPath := cleanMatchPath(emptyText(run.ModelPath))
		modelMatched := pick(modelPath != "" && runPath != "", runPath == modelPath, emptyText(run.ModelName) == s.model)
		runFamily := strings.TrimSpace(emptyText(run.EngineFamily))
		engineMatched := pick(runFamily != "" && family != "", strings.EqualFold(runFamily, family), emptyText(run.Engine) == s.engine)
		if !modelMatched || !engineMatched {
			continue
		}
		from, err1 := time.Parse(time.RFC3339Nano, emptyText(run.StartedAt))
		to, err2 := time.Parse(time.RFC3339Nano, emptyText(run.FinishedAt))
		if err1 == nil && err2 == nil && to.After(from) {
			total, count = total+to.Sub(from), count+1
		}
	}
	if count == 0 {
		return 0, false
	}
	return (total / time.Duration(count)) * time.Duration(pending), true
}
