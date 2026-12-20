package pages

import (
	"inferyard/studio/internal/design"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type reportTableRowSpec struct {
	report                                  core.ReportSummary
	rowKey, modelHint, exclusivity, sweepID string
	sourceName                              string
	showSource, isRemote, sourceOnline      bool
	verifiedFromRaw, expanded               bool
	extraActions, open, toggleExpanded      func()
	openRun                                 func(int)
}

func renderReportTableRow(spec reportTableRowSpec, layout reportTableLayout) {
	t, report := design.TokensOf(), spec.report
	totalRuns := len(report.RunSummaries)
	canToggle := !report.Unreadable && spec.toggleExpanded != nil && totalRuns > 1
	metrics, headingText := summarizeReportRowMetrics(report), reportHeadingFor(report)

	ui.Column().Key(spec.rowKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)).Children(func() {
		rowAttrs := []style.Attr{
			style.Width(style.Fill), style.Align(pick(layout.compact, style.Start, style.Center)),
			style.Gap(layout.colGap), style.Padding(t.Space.Inset.NestedX, layout.padX),
		}
		if spec.open != nil {
			rowAttrs = append(rowAttrs,
				style.Hover(style.Background(t.Color.SurfaceHover)),
				style.Pressed(style.Background(t.Color.SurfacePressed)),
			)
		}
		rowBox := ui.Row().Style(rowAttrs...)
		rowBox.Children(func() {
			var mainBtn ui.Element
			if layout.compact {
				mainBtn = ui.Column().Key("open-"+spec.rowKey).Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic))
			} else {
				mainBtn = ui.Row().Key("open-"+spec.rowKey).Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(layout.colGap))
			}
			if spec.open != nil {
				mainBtn.Role(ui.RoleButton).Focusable().Label(trf("reports.list.open_aria", "id", report.ReportId)).OnClick(spec.open)
			}
			mainBtn.Children(func() {
				renderReportIdentityCell(spec, headingText)
				if !report.Unreadable {
					if layout.compact {
						ui.Box().Style(style.Width(style.Fill), style.PaddingStart(t.Space.Scale.S10)).Children(func() { renderReportCompactMetrics(metrics) })
					} else {
						renderReportEngineCell(metrics, layout.engineW)
						renderReportPassCell(metrics, layout.passW)
						renderReportSpeedCell(metrics, layout.throughputW)
						renderReportMemoryCell(metrics, layout.memoryW)
					}
				}
			})

			hasRowActions := spec.extraActions != nil || canToggle
			if hasRowActions || !layout.compact {
				actionsAttrs := []style.Attr{style.NoShrink(true), style.Justify(style.End), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)}
				if !layout.compact {
					actionsAttrs = append(actionsAttrs, style.Width(layout.actionsW))
				}
				actionsRow := ui.Row().Style(actionsAttrs...)
				design.TooltipGroup(actionsRow, func() {
					if spec.extraActions != nil {
						spec.extraActions()
					}
					if canToggle {
						renderReportExpandToggleButton(spec, totalRuns)
					}
					if !hasRowActions && spec.open != nil {
						design.Icon(remixicon.ChevronRight).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
					}
				})
			}
		})
		if canToggle {
			renderReportExpandedRuns(spec, layout, totalRuns)
		}
	})
}

func renderReportExpandToggleButton(spec reportTableRowSpec, totalRuns int) {
	c := ui.Current()
	t := design.TokensOf()
	toggleLabel := pick(spec.expanded, tr("reports.list.collapse_runs"), trf("reports.list.expand_runs", "count", totalRuns))
	toggleIcon := pick(spec.expanded, remixicon.ChevronUp, remixicon.ChevronDown)
	var btn ui.Element
	if spec.expanded && !c.Preferences().HighContrast {
		vt := design.TactileLightTintedTokens(
			t.Color.AccentSelection, t.Color.AccentSelection, t.Color.SurfacePressed,
			t.Color.Accent.Alpha(.38), t.Color.Accent.Alpha(.55), t.Color.Accent.Alpha(.65),
			t.Color.Accent, c.Theme().Dark,
		)
		btn = studioSquareIconButton(toggleIcon, toggleLabel, vt)
	} else {
		btn = outlineIconButton(toggleIcon, toggleLabel)
	}
	btn.Style(style.AlignSelf(style.Center)).Expanded(spec.expanded).OnClick(spec.toggleExpanded)
}

func renderReportIdentityCell(spec reportTableRowSpec, headingText string) {
	t, report := design.TokensOf(), spec.report
	distinctModels := pick(report.Unreadable, 0, reportDistinctModelCount(report))

	ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		if report.Unreadable {
			scale := t.Color.Danger
			ui.Box().Style(style.Width(30), style.Height(30), style.Radius(t.Radius.SM), style.NoShrink(true), style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(scale.Border), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.TextColor(semanticAccentColor(scale)))
			})
		} else {
			modelIconBox(spec.modelHint, 30, t.Radius.SM)
		}
		vGrow(t.Space.Rel.Atomic, func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				if distinctModels > 1 && len(report.RunSummaries) > 0 {
					primary := reportListRunTitle(report.RunSummaries[0])
					titleEl := ui.Text(primary).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
					design.TooltipIfTruncated(titleEl, primary, headingText, t.Type.Body, true)
					smBadge(trf("common.models_count", "count", distinctModels), design.StateNeutral, badgeSoft)
				} else {
					titleEl := ui.Text(headingText).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
					design.TooltipIfTruncated(titleEl, headingText, headingText, t.Type.Body, true)
				}
				if spec.sweepID != "" {
					smBadge(tr("sweep.history.badge"), design.StateInfo, badgeOutline)
				}
				if !report.Unreadable && spec.exclusivity == core.ExclusivityExternal {
					smBadge(tr("reports.exclusivity.external"), design.StateWarning, badgeSoft)
				}
			}).Style(style.Width(style.Fill), style.MinWidth(0))
			if report.Unreadable {
				unreadableMsg := tr("reports.list.unreadable_body")
				unreadableEl := ui.Text(unreadableMsg).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.Danger.Fg), style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(unreadableEl, unreadableMsg, unreadableMsg, t.Type.Caption, false)
			} else {
				renderReportRowMetaLine(spec)
				if len(report.RunSummaries) == 1 {
					if osOps := osOpsBreakdownFromCategories(report.RunSummaries[0].Categories); osOps.Any {
						renderOSOpsInlineStrip(osOps, true)
					}
				}
			}
		})
	})
}

func renderReportExpandedRuns(spec reportTableRowSpec, layout reportTableLayout, totalRuns int) {
	t, report := design.TokensOf(), spec.report
	allDecode, multiBackend, cardMeta := reportSummaryAllDecode(report), len(reportSummaryBackends(report)) > 1, newReportCardMeta(report)
	collapseReveal(spec.rowKey+"-extra-runs", spec.expanded, 0, func() {
		guideX, guideColor := layout.padX+14, t.Color.BorderDefault
		rtl := ui.Current().Direction() == ui.RightToLeft
		ui.Column().Style(style.Width(style.Fill), style.Background(t.Color.Sunken)).Children(func() {
			cardDivider()
			for idx, run := range report.RunSummaries {
				if idx > 0 {
					ui.Box().Style(style.Width(style.Fill), style.PaddingEnd(layout.padX), style.PaddingStart(layout.padX+t.Space.Scale.S9)).Draw(func(p *ui.Painter, r ui.Rect) {
						if r.H > 0 {
							gx := r.X + guideX
							if rtl {
								gx = r.X + r.W - guideX - 2
							}
							p.Fill(ui.Rect{X: gx, Y: r.Y, W: 2, H: r.H}, guideColor, 0)
						}
					}).Children(func() { cardDivider() })
				}
				renderReportSubRunRow(reportSubRunRowSpec{
					rowKey: spec.rowKey, idx: idx, totalRuns: totalRuns, cardMeta: cardMeta,
					allDecode: allDecode, multiBackend: multiBackend, layout: layout, run: run, openRun: spec.openRun,
				})
			}
		})
	})
}
