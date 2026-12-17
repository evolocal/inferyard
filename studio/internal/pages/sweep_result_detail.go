package pages

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func sweepCompactLabeledButton(c *ui.Context, icon func() *ui.SVG, shortText, ariaLabel string, active bool) ui.Element {
	t, m := tokens(c), tactileButtonMetricsFor(c, sizeSM)
	var b ui.Element
	var fg ui.Color
	if active {
		scale := stateScale(c, stateActive)
		vt := tactileLightTintedTokens(scale.SubtleBg, scale.SubtleBg.Mix(t.Color.SurfaceHover, .35), scale.SubtleBg.Mix(t.Color.SurfacePressed, .5), scale.Border, scale.Solid, scale.Solid, scale.Fg, c.Theme().Dark)
		b = ui.ButtonBase(c).Shrink(0).MaxWidthPercent(100).AlignItems(ui.Center).Justify(ui.Center).MinHeight(m.Height)
		fg, _, _, _ = applyTactileButtonMaterial(c, b, vt, m)
	} else {
		b = sizedButton(c, components.ButtonSecondary, sizeSM, "")
		fg = tactileSecondaryTokens(c.Theme().Dark).Rest.Label
	}
	applyButtonOpticalPaddingWithMetrics(b, m, pick(icon != nil, buttonIconLeading, buttonIconNone))
	var txtEl ui.Element
	b.Label(ariaLabel).Children(func() {
		ui.Row(c).MinWidth(0).AlignItems(ui.Center).Gap(m.IconGap).Children(func() {
			if icon != nil {
				remixicon.Icon(c, icon, m.IconSize, fg, b)
			}
			txtEl = ui.Text(c, shortText).FontSize(m.LabelSize).FontWeight(600).TextColor(fg).MinWidth(0).SingleLine().Role(ui.RoleNone)
		})
	})
	tooltipOnParentIfTruncated(c, b, txtEl, shortText, m.LabelSize, 600)
	return b
}

func (s *viewState) renderSweepCollapsibleCommandBar(c *ui.Context, key, cmdLine string, expanded *bool) {
	t, isOpen := tokens(c), expanded != nil && *expanded
	ui.Column(c.Key(key)).FillWidth().MinWidth(0).Gap(0).
		Radius(t.Radius.Control).Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).Clip().Children(func() {
		hRow(c, t.Space.Rel.Tight, func() {
			components.Icon(c, remixicon.Code).Size(13, 13).TextColor(t.Color.FgTertiary).Shrink(0).Role(ui.RoleNone)
			cmdEl := captionNum(c, cmdLine).SingleLine().Grow(1).MinWidth(0)
			studioTooltipIfTruncated(c, cmdEl, cmdLine, cmdLine, t.Type.Caption, false)
			studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
				if expanded != nil {
					cardGhostIconButton(c, pick(isOpen, remixicon.ChevronUp, remixicon.ChevronDown), tr(c, pick(isOpen, "sweep.action.hide_command", "sweep.action.show_command"))).
						Expanded(isOpen).OnClick(func() { *expanded = !isOpen })
				}
				cardGhostIconButton(c, remixicon.Copy, tr(c, "services.params.cmd_copy")).OnClick(func() { s.copyUsageText(c, cmdLine) })
			})
		}).MinWidth(0).Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.NestedX)
		collapseReveal(c, key+"-full", isOpen, 0, func() {
			cardDivider(c)
			ui.Box(c).FillWidth().Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Background(t.Color.Surface).Children(func() {
				ui.Text(c, cmdLine).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Selectable()
			})
		})
	})
}

func (s *viewState) renderSweepCommandBar(c *ui.Context, key, cmdLine string, onSurface bool) {
	t := tokens(c)
	ui.Row(c.Key(key)).FillWidth().AlignItems(ui.Start).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.Control).
		Background(pick(onSurface, t.Color.Surface, t.Color.Sunken)).Border(1, t.Color.BorderSubtle).Children(func() {
		ui.Box(c).Shrink(0).Children(func() {
			components.Icon(c, remixicon.Code).Size(14, 14).TextColor(t.Color.FgSecondary).Role(ui.RoleNone)
		})
		ui.Text(c, cmdLine).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Selectable().Grow(1).MinWidth(0)
		cardGhostIconButton(c, remixicon.Copy, tr(c, "services.params.cmd_copy")).Shrink(0).OnClick(func() { s.copyUsageText(c, cmdLine) })
	})
}

func sweepItemDurationText(c *ui.Context, item core.SweepItem) string {
	from, err1 := time.Parse(time.RFC3339Nano, strings.TrimSpace(item.StartedAt))
	to, err2 := time.Parse(time.RFC3339Nano, strings.TrimSpace(item.FinishedAt))
	if err1 != nil || err2 != nil || !to.After(from) {
		return ""
	}
	return formatDurationFor(contextLocale(c), to.Sub(from))
}

func renderSweepDetailMetaPair(c *ui.Context, label, value string) {
	t := tokens(c)
	hCenter(c, t.Space.Rel.Atomic, func() {
		ui.Text(c, label).FontSize(t.Type.Caption).TextColor(t.Color.FgTertiary).SingleLine()
		ui.Text(c, value).FontSize(t.Type.Caption).FontWeight(500).FontFeatures("tnum").TextColor(t.Color.FgPrimary).SingleLine()
	})
}

func (s *viewState) renderSweepDetailHeader(c *ui.Context, rec core.SweepRecord, item core.SweepItem, r *sweepResultState) {
	t := tokens(c)
	hasCmd, hasLog, hasReport, canSave := len(item.Command) > 0, len(item.LogTail) > 0, item.ReportPath != "", item.Status == core.SweepItemDone
	cmdExpanded, logExpanded, saveOpen := r.expandedCmd[item.Index], r.expandedLog[item.Index], r.saveItemIndex == item.Index
	hWrap(c, t.Space.Rel.Tight, func() {
		ui.Row(c).Grow(1).MinWidth(160).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Group).Children(func() {
			hasMeta := false
			if item.Request.ContextSize > 0 {
				renderSweepDetailMetaPair(c, tr(c, "sweep.axis.context_size"), formatContextTokens(item.Request.ContextSize))
				hasMeta = true
			}
			if dur := sweepItemDurationText(c, item); dur != "" {
				renderSweepDetailMetaPair(c, tr(c, "common.duration"), dur)
				hasMeta = true
			}
			if flips := formatSweepPairedFlips(item.PairedFlips); flips != "" {
				renderSweepDetailMetaPair(c, tr(c, "sweep.result.paired_flips"), flips)
				hasMeta = true
			}
			if item.Status == core.SweepItemExcluded {
				if reason := sweepExcludeSummary(c, item); reason != "" {
					prettyText(c, reason).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
					hasMeta = true
				}
			}
			if !hasMeta {
				secondaryCaption(c, sweepItemStatusLabelFor(c, item.Status))
			}
			if item.Exclusivity == core.ExclusivityExternal {
				smBadge(c, tr(c, "sweep.result.interfered"), stateWarning, badgeSoft)
			}
			renderSweepTuningBadges(c, item)
		})
		if !(hasCmd || hasLog || hasReport || canSave) {
			return
		}
		actionLabel := func(base string) string { return fmt.Sprintf("%s · #%d", base, item.Index+1) }
		toggleSection := func(icon func() *ui.SVG, shortKey, showKey, hideKey string, open bool, set func(bool)) {
			sweepCompactLabeledButton(c, icon, tr(c, shortKey), actionLabel(tr(c, pick(open, hideKey, showKey))), open).
				Expanded(open).OnClick(func() { set(!open) })
		}
		ui.Row(c).MaxWidthPercent(100).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			if hasCmd {
				toggleSection(remixicon.Code, "sweep.action.command_short", "sweep.action.show_command", "sweep.action.hide_command", cmdExpanded, func(v bool) { r.expandedCmd[item.Index] = v })
			}
			if hasLog {
				toggleSection(remixicon.FileText, "sweep.action.log_short", "sweep.action.show_log", "sweep.action.hide_log", logExpanded, func(v bool) { r.expandedLog[item.Index] = v })
			}
			if hasReport {
				repLabel := tr(c, "common.action.view_report")
				sweepCompactLabeledButton(c, remixicon.Eye, repLabel, actionLabel(repLabel), false).
					OnClick(func() { s.openSweepReport(rec.ID, item.ReportPath) })
			}
			if canSave {
				saveLabel := tr(c, "sweep.action.save_preset")
				sweepCompactLabeledButton(c, remixicon.FolderPlus, saveLabel, actionLabel(saveLabel), saveOpen).
					Expanded(saveOpen).OnClick(func() {
					if saveOpen {
						r.saveItemIndex = -1
					} else {
						r.saveItemIndex, r.revealItemIndex, r.saveNameDraft, r.saveConfirmOverwrite, r.saveError = item.Index, item.Index, sweepDefaultPresetName(rec.ID), false, ""
					}
				})
			}
		})
	})
}

func renderSweepDetailError(c *ui.Context, item core.SweepItem) string {
	if item.Status != core.SweepItemFailed || item.Error == nil {
		return ""
	}
	t := tokens(c)
	headline, extraLines, detailText, logTailText := resolveErrorBannerParts(item.Error)
	dangerFg := stateColor(c, stateDanger)
	if headline != "" {
		prettyText(c, headline).FontWeight(500).FontSize(t.Type.Caption).TextColor(dangerFg)
	}
	for _, line := range extraLines {
		prettyText(c, line).FontSize(t.Type.Caption).TextColor(dangerFg)
	}
	if detailText != "" {
		if strings.Contains(detailText, "\n") {
			diagnosticLogBlock(c, fmt.Sprintf("sweep-detail-err-%d", item.Index), "", detailText, true)
		} else if trimmed := strings.TrimSpace(detailText); trimmed != "" {
			ui.Text(c, trimmed).FontSize(t.Type.Caption).LineHeight(1.45).TextColor(t.Color.FgPrimary).Selectable()
		}
	}
	return logTailText
}

func (s *viewState) renderSweepDetailPanels(c *ui.Context, rec core.SweepRecord, item core.SweepItem, r *sweepResultState, errorLogTail string) {
	isWin := strings.EqualFold(rec.Hardware.OS, "windows")
	hasCmd, hasLog := len(item.Command) > 0, len(item.LogTail) > 0
	cmdExpanded, logExpanded, saveOpen := r.expandedCmd[item.Index], r.expandedLog[item.Index], r.saveItemIndex == item.Index
	collapseReveal(c, fmt.Sprintf("sweep-cmd-wrap-%d", item.Index), hasCmd && cmdExpanded, 0, func() {
		s.renderSweepCommandBar(c, fmt.Sprintf("sweep-cmd-%d", item.Index), formatShellCommand(item.Command, isWin), true)
	})
	showLogBlock := (hasLog && logExpanded) || errorLogTail != ""
	collapseReveal(c, fmt.Sprintf("sweep-log-wrap-%d", item.Index), showLogBlock, 0, func() {
		logTitle, logBody := "", ""
		if hasLog && logExpanded {
			logBody = strings.Join(item.LogTail, "\n")
		} else if errorLogTail != "" {
			logTitle, logBody = tr(c, "services.exited.log_tail"), errorLogTail
		}
		diagnosticLogBlock(c, fmt.Sprintf("sweep-log-%d", item.Index), logTitle, logBody, true)
	})
	collapseReveal(c, fmt.Sprintf("sweep-save-wrap-%d", item.Index), saveOpen, 0, func() {
		s.renderSweepSavePresetForm(c, rec, item, r)
	})
}

func (s *viewState) renderSweepItemDetail(c *ui.Context, rec core.SweepRecord, item core.SweepItem, r *sweepResultState, table *pageTableState, layout sweepTableLayout) {
	t := tokens(c)
	leftPad := layout.padX
	if !layout.compact {
		leftPad = layout.padX + layout.idxW + layout.colGap
	}

	detailEl := ui.Column(c.Key(fmt.Sprintf("sweep-detail-%s-%d", rec.ID, item.Index))).FillWidth().MinWidth(0).
		Gap(0).Background(t.Color.Sunken).Transition(sizeHeightTransition(c))
	detailEl.Children(func() {
		ui.Box(c).FillWidth().Padding(0, layout.padX, 0, leftPad).Children(func() { cardDivider(c) })
		ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, layout.padX, t.Space.Inset.NestedX, leftPad).Children(func() {
			s.renderSweepDetailHeader(c, rec, item, r)
			errorLogTail := renderSweepDetailError(c, item)
			s.renderSweepDetailPanels(c, rec, item, r, errorLogTail)
		})
	})

	if r.revealItemIndex == item.Index {
		detailEl.ScrollIntoView(ui.ScrollIntoViewOptions{Block: ui.ScrollNearest, Animation: &ui.Smooth})
		if r.saveItemIndex == item.Index {
			r.saveInputFocus.Focus(c)
		} else if table != nil {
			table.Focus(c)
		}
		r.revealItemIndex = -1
	}
}

func (s *viewState) renderSweepSavePresetForm(c *ui.Context, rec core.SweepRecord, item core.SweepItem, r *sweepResultState) {
	t := tokens(c)
	ui.Column(c.Key(fmt.Sprintf("sweep-save-preset-%d", item.Index))).FillWidth().Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.Control).
		Background(t.Color.Surface).Border(1, t.Color.BorderSubtle).Children(func() {
		prevDraft := r.saveNameDraft
		validatedField(c, validatedFieldOptions{
			Label: tr(c, "common.preset_name"), Error: r.saveError,
			Input: func() {
				studioTextBox(c, &r.saveNameDraft).FillWidth().Placeholder(sweepDefaultPresetName(rec.ID)).Bind(&r.saveInputFocus)
			},
		})
		if r.saveNameDraft != prevDraft {
			r.saveConfirmOverwrite, r.saveError = false, ""
		}
		trimmed := strings.TrimSpace(r.saveNameDraft)
		confirmOverwrite := trimmed != "" && r.saveConfirmOverwrite && s.sweepPresetExists(rec.NodeID, item.Request.Model, item.Request.Engine, trimmed)
		compactNoticeReveal(c, fmt.Sprintf("sweep-save-overwrite-%d", item.Index), confirmOverwrite, 0, stateWarning, trf(c, "sweep.preset.overwrite_prompt", "name", trimmed))
		dialogActionsRow(c, func() {
			outlineButton(c, tr(c, "common.cancel")).OnClick(func() { r.saveItemIndex, r.saveConfirmOverwrite, r.saveError = -1, false, "" })
			btnLabel := tr(c, pick(confirmOverwrite, "sweep.preset.confirm_overwrite", "sweep.preset.save_button"))
			morphingLabelButton(c, fmt.Sprintf("sweep-save-btn-%d", item.Index), components.ButtonPrimary, sizeMD, btnLabel).Disabled(trimmed == "").OnClick(func() {
				saved, needConfirm, errMsg := s.saveSweepItemAsPreset(rec, item, r.saveNameDraft, r.saveConfirmOverwrite)
				switch {
				case saved:
					r.saveItemIndex, r.saveConfirmOverwrite, r.saveError = -1, false, ""
				case needConfirm:
					r.saveConfirmOverwrite, r.saveError = true, ""
				default:
					r.saveError = errMsg
				}
			})
		})
	})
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

func sweepAxisLabelFor(c *ui.Context, field core.RunParamField) string {
	return l10n.T(contextLocale(c), "sweep.axis."+string(field))
}
func sweepAxisLabel(field core.RunParamField) string { return sweepAxisLabelFor(nil, field) }
func sweepExcludeLabelFor(c *ui.Context, reason string) string {
	return l10n.T(contextLocale(c), "sweep.exclude."+reason)
}

func sweepValueSummaryFor(c *ui.Context, field core.RunParamField, value string) string {
	loc := contextLocale(c)
	switch field {
	case core.SweepAxisContextSize:
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			return formatContextTokens(n)
		}
	case core.RunParamGPULayers:
		if value == "-1" {
			return l10n.T(loc, "services.params.gpu_all")
		} else if value == "0" {
			return l10n.T(loc, "services.params.gpu_cpu")
		}
	case core.RunParamFlashAttn:
		return l10n.T(loc, "sweep.value."+value)
	case core.RunParamOMLXMemGuard:
		if value == "safe" || value == "balanced" || value == "aggressive" {
			return l10n.T(loc, "services.params.omlx_mem_guard_"+value)
		}
	}
	return fmt.Sprint(value)
}
