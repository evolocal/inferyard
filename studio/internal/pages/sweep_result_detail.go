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

func sweepCompactLabeledButton(icon func() *ui.SVG, shortText, ariaLabel string, active bool) ui.Element {
	t, m := tokens(), tactileButtonMetricsFor(sizeSM)
	var b ui.Element
	var fg style.Color
	if active {
		scale := stateScale(stateActive)
		vt := tactileLightTintedTokens(scale.SubtleBg, scale.SubtleBg.Mix(t.Color.SurfaceHover, .35), scale.SubtleBg.Mix(t.Color.SurfacePressed, .5), scale.Border, scale.Solid, scale.Solid, scale.Fg, currentTheme().Dark)
		b = ui.ButtonBase().Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.Align(style.Center), style.Justify(style.Center), style.MinHeight(m.Height))
		fg, _, _, _ = applyTactileButtonMaterial(b, vt, m)
	} else {
		b = sizedButton(design.ButtonSecondary, sizeSM, "")
		fg = tactileSecondaryTokens(currentTheme().Dark).Rest.Label
	}
	applyButtonOpticalPaddingWithMetrics(b, m, pick(icon != nil, buttonIconLeading, buttonIconNone))
	var txtEl ui.Element
	b.Label(ariaLabel).Children(func() {
		ui.Row().Style(style.MinWidth(0), style.Align(style.Center), style.Gap(m.IconGap)).Children(func() {
			if icon != nil {
				remixicon.Icon(icon, m.IconSize, fg, b)
			}
			txtEl = ui.Text(shortText).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.TextColor(fg), style.MinWidth(0), style.SingleLine(true)).Role(ui.RoleNone)
		})
	})
	tooltipOnParentIfTruncated(b, txtEl, shortText, m.LabelSize, 600)
	return b
}

func (s *viewState) renderSweepCollapsibleCommandBar(key, cmdLine string, expanded *bool) {
	t, isOpen := tokens(), expanded != nil && *expanded
	ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Overflow(style.Clip)).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			design.Icon(remixicon.Code).Style(style.Width(13), style.Height(13), style.TextColor(t.Color.FgTertiary), style.NoShrink(true)).Role(ui.RoleNone)
			cmdEl := captionNum(cmdLine).Style(style.SingleLine(true), style.Grow(1), style.MinWidth(0))
			studioTooltipIfTruncated(cmdEl, cmdLine, cmdLine, t.Type.Caption, false)
			studioTooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				if expanded != nil {
					cardGhostIconButton(pick(isOpen, remixicon.ChevronUp, remixicon.ChevronDown), tr(pick(isOpen, "sweep.action.hide_command", "sweep.action.show_command"))).
						Expanded(isOpen).OnClick(func() { *expanded = !isOpen; s.notify() })
				}
				cardGhostIconButton(remixicon.Copy, tr("services.params.cmd_copy")).OnClick(func() { s.copyUsageText(cmdLine); s.notify() })
			})
		}).Style(style.MinWidth(0), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.NestedX))
		collapseReveal(key+"-full", isOpen, 0, func() {
			cardDivider()
			ui.Box().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Background(t.Color.Surface)).Children(func() {
				ui.Text(cmdLine).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary)).Selectable()
			})
		})
	})
}

func (s *viewState) renderSweepCommandBar(key, cmdLine string, onSurface bool) {
	t := tokens()
	ui.Row().Key(key).Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control), style.Background(pick(onSurface, t.Color.Surface, t.Color.Sunken)), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle)).Children(func() {
		ui.Box().Style(style.NoShrink(true)).Children(func() {
			design.Icon(remixicon.Code).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
		})
		ui.Text(cmdLine).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0)).Selectable()
		cardGhostIconButton(remixicon.Copy, tr("services.params.cmd_copy")).Style(style.NoShrink(true)).OnClick(func() { s.copyUsageText(cmdLine); s.notify() })
	})
}

func sweepItemDurationText(item core.SweepItem) string {
	from, err1 := time.Parse(time.RFC3339Nano, strings.TrimSpace(item.StartedAt))
	to, err2 := time.Parse(time.RFC3339Nano, strings.TrimSpace(item.FinishedAt))
	if err1 != nil || err2 != nil || !to.After(from) {
		return ""
	}
	return formatDurationFor(contextLocale(), to.Sub(from))
}

func renderSweepDetailMetaPair(label, value string) {
	t := tokens()
	hCenter(t.Space.Rel.Atomic, func() {
		ui.Text(label).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
		ui.Text(value).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
	})
}

func (s *viewState) renderSweepDetailHeader(rec core.SweepRecord, item core.SweepItem, r *sweepResultState) {
	t := tokens()
	hasCmd, hasLog, hasReport, canSave := len(item.Command) > 0, len(item.LogTail) > 0, item.ReportPath != "", item.Status == core.SweepItemDone
	cmdExpanded, logExpanded, saveOpen := r.expandedCmd[item.Index], r.expandedLog[item.Index], r.saveItemIndex == item.Index
	hWrap(t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(160), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Children(func() {
			hasMeta := false
			if item.Request.ContextSize > 0 {
				renderSweepDetailMetaPair(tr("sweep.axis.context_size"), formatContextTokens(item.Request.ContextSize))
				hasMeta = true
			}
			if dur := sweepItemDurationText(item); dur != "" {
				renderSweepDetailMetaPair(tr("common.duration"), dur)
				hasMeta = true
			}
			if flips := formatSweepPairedFlips(item.PairedFlips); flips != "" {
				renderSweepDetailMetaPair(tr("sweep.result.paired_flips"), flips)
				hasMeta = true
			}
			if item.Status == core.SweepItemExcluded {
				if reason := sweepExcludeSummary(item); reason != "" {
					prettyText(reason).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
					hasMeta = true
				}
			}
			if !hasMeta {
				secondaryCaption(sweepItemStatusLabelFor(item.Status))
			}
			if item.Exclusivity == core.ExclusivityExternal {
				smBadge(tr("sweep.result.interfered"), stateWarning, badgeSoft)
			}
			renderSweepTuningBadges(item)
		})
		if !(hasCmd || hasLog || hasReport || canSave) {
			return
		}
		actionLabel := func(base string) string { return fmt.Sprintf("%s · #%d", base, item.Index+1) }
		toggleSection := func(icon func() *ui.SVG, shortKey, showKey, hideKey string, open bool, set func(bool)) {
			sweepCompactLabeledButton(icon, tr(shortKey), actionLabel(tr(pick(open, hideKey, showKey))), open).
				Expanded(open).OnClick(func() { set(!open); s.notify() })
		}
		ui.Row().Style(style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			if hasCmd {
				toggleSection(remixicon.Code, "sweep.action.command_short", "sweep.action.show_command", "sweep.action.hide_command", cmdExpanded, func(v bool) { r.expandedCmd[item.Index] = v })
			}
			if hasLog {
				toggleSection(remixicon.FileText, "sweep.action.log_short", "sweep.action.show_log", "sweep.action.hide_log", logExpanded, func(v bool) { r.expandedLog[item.Index] = v })
			}
			if hasReport {
				repLabel := tr("common.action.view_report")
				sweepCompactLabeledButton(remixicon.Eye, repLabel, actionLabel(repLabel), false).
					OnClick(func() { s.openSweepReport(rec.ID, item.ReportPath); s.notify() })
			}
			if canSave {
				saveLabel := tr("sweep.action.save_preset")
				sweepCompactLabeledButton(remixicon.FolderPlus, saveLabel, actionLabel(saveLabel), saveOpen).
					Expanded(saveOpen).OnClick(func() {
					if saveOpen {
						r.saveItemIndex = -1
					} else {
						r.saveItemIndex, r.revealItemIndex, r.saveNameDraft, r.saveConfirmOverwrite, r.saveError = item.Index, item.Index, sweepDefaultPresetName(rec.ID), false, ""
					}
					s.notify()
				})
			}
		})
	})
}

func renderSweepDetailError(item core.SweepItem) string {
	if item.Status != core.SweepItemFailed || item.Error == nil {
		return ""
	}
	t := tokens()
	headline, extraLines, detailText, logTailText := resolveErrorBannerParts(item.Error)
	dangerFg := stateColor(stateDanger)
	if headline != "" {
		prettyText(headline).Style(style.FontWeight(500), style.FontSize(t.Type.Caption), style.TextColor(dangerFg))
	}
	for _, line := range extraLines {
		prettyText(line).Style(style.FontSize(t.Type.Caption), style.TextColor(dangerFg))
	}
	if detailText != "" {
		if strings.Contains(detailText, "\n") {
			diagnosticLogBlock(fmt.Sprintf("sweep-detail-err-%d", item.Index), "", detailText, true)
		} else if trimmed := strings.TrimSpace(detailText); trimmed != "" {
			ui.Text(trimmed).Style(style.FontSize(t.Type.Caption), style.LineHeight(1.45), style.TextColor(t.Color.FgPrimary)).Selectable()
		}
	}
	return logTailText
}

func (s *viewState) renderSweepDetailPanels(rec core.SweepRecord, item core.SweepItem, r *sweepResultState, errorLogTail string) {
	isWin := strings.EqualFold(rec.Hardware.OS, "windows")
	hasCmd, hasLog := len(item.Command) > 0, len(item.LogTail) > 0
	cmdExpanded, logExpanded, saveOpen := r.expandedCmd[item.Index], r.expandedLog[item.Index], r.saveItemIndex == item.Index
	collapseReveal(fmt.Sprintf("sweep-cmd-wrap-%d", item.Index), hasCmd && cmdExpanded, 0, func() {
		s.renderSweepCommandBar(fmt.Sprintf("sweep-cmd-%d", item.Index), formatShellCommand(item.Command, isWin), true)
	})
	showLogBlock := (hasLog && logExpanded) || errorLogTail != ""
	collapseReveal(fmt.Sprintf("sweep-log-wrap-%d", item.Index), showLogBlock, 0, func() {
		logTitle, logBody := "", ""
		if hasLog && logExpanded {
			logBody = strings.Join(item.LogTail, "\n")
		} else if errorLogTail != "" {
			logTitle, logBody = tr("services.exited.log_tail"), errorLogTail
		}
		diagnosticLogBlock(fmt.Sprintf("sweep-log-%d", item.Index), logTitle, logBody, true)
	})
	collapseReveal(fmt.Sprintf("sweep-save-wrap-%d", item.Index), saveOpen, 0, func() {
		s.renderSweepSavePresetForm(rec, item, r)
	})
}

func (s *viewState) renderSweepItemDetail(rec core.SweepRecord, item core.SweepItem, r *sweepResultState, table *pageTableState, layout sweepTableLayout) {
	t := tokens()
	leftPad := layout.padX
	if !layout.compact {
		leftPad = layout.padX + layout.idxW + layout.colGap
	}

	detailEl := ui.Column().Key(fmt.Sprintf("sweep-detail-%s-%d", rec.ID, item.Index)).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Background(t.Color.Sunken), sizeHeightTransition())
	detailEl.Children(func() {
		ui.Box().Style(style.Width(style.Fill), style.Padding(0, layout.padX, 0, leftPad)).Children(func() { cardDivider() })
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, layout.padX, t.Space.Inset.NestedX, leftPad)).Children(func() {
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

func (s *viewState) renderSweepSavePresetForm(rec core.SweepRecord, item core.SweepItem, r *sweepResultState) {
	t := tokens()
	ui.Column().Key(fmt.Sprintf("sweep-save-preset-%d", item.Index)).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control), style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle)).Children(func() {
		draftSig := bindSignal(&r.saveNameDraft, false, func(string) {
			if r.saveConfirmOverwrite || r.saveError != "" {
				r.saveConfirmOverwrite, r.saveError = false, ""
				s.notify()
			}
		})
		validatedField(validatedFieldOptions{
			Label: tr("common.preset_name"), Error: r.saveError,
			Input: func() {
				studioTextBox(&r.saveNameDraft, design.TextBoxOptions{Placeholder: sweepDefaultPresetName(rec.ID)}).Style(style.Width(style.Fill)).Ref(&r.saveInputFocus)
			},
		})
		ui.Dynamic(func() {
			trimmed := strings.TrimSpace(draftSig.Get())
			confirmOverwrite := trimmed != "" && r.saveConfirmOverwrite && s.sweepPresetExists(rec.NodeID, item.Request.Model, item.Request.Engine, trimmed)
			compactNoticeReveal(fmt.Sprintf("sweep-save-overwrite-%d", item.Index), confirmOverwrite, 0, stateWarning, trf("sweep.preset.overwrite_prompt", "name", trimmed))
			dialogActionsRow(func() {
				outlineButton(tr("common.cancel")).OnClick(func() { r.saveItemIndex, r.saveConfirmOverwrite, r.saveError = -1, false, ""; s.notify() })
				btnLabel := tr(pick(confirmOverwrite, "sweep.preset.confirm_overwrite", "sweep.preset.save_button"))
				morphingLabelButton(fmt.Sprintf("sweep-save-btn-%d", item.Index), design.ButtonPrimary, sizeMD, btnLabel).Disabled(trimmed == "").OnClick(func() {
					saved, needConfirm, errMsg := s.saveSweepItemAsPreset(rec, item, r.saveNameDraft, r.saveConfirmOverwrite)
					switch {
					case saved:
						r.saveItemIndex, r.saveConfirmOverwrite, r.saveError = -1, false, ""
					case needConfirm:
						r.saveConfirmOverwrite, r.saveError = true, ""
					default:
						r.saveError = errMsg
					}
					s.notify()
				})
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

func sweepAxisLabelFor(field core.RunParamField) string {
	return l10n.T(contextLocale(), "sweep.axis."+string(field))
}
func sweepAxisLabel(field core.RunParamField) string {
	return sweepAxisLabelFor(field)
}
func sweepExcludeLabelFor(reason string) string {
	return l10n.T(contextLocale(), "sweep.exclude."+reason)
}

func sweepValueSummaryFor(field core.RunParamField, value string) string {
	loc := contextLocale()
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
