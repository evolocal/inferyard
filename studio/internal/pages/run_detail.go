package pages

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func rptPtr[T any](p *T) (z T) {
	if p != nil {
		return *p
	}
	return z
}
func rptMap[K comparable, V any](m map[K]V, k K, fb V) V {
	if v, ok := m[k]; ok {
		return v
	}
	return fb
}
func rptPushIf[T any](dst []T, cond bool, vals ...T) []T {
	if cond {
		return append(dst, vals...)
	}
	return dst
}
func rptWhen(cond bool, fn func()) {
	if cond {
		fn()
	}
}
func rptFn(cond bool, fn func()) func() { return pick(cond, fn, nil) }
func rptClick(el ui.Element, fn func()) ui.Element {
	return el.OnClick(func() { fn(); notifyActiveView() })
}
func rptDot(c style.Color) {
	ui.Box().Style(style.Width(6), style.Height(6), style.Radius(design.TokensOf().Radius.Full), style.NoShrink(true), style.Background(c))
}
func rptIcon(ic func() *ui.SVG, sz float32, c style.Color) ui.Element {
	return design.Icon(ic).Style(style.Width(sz), style.Height(sz), style.NoShrink(true), style.TextColor(c))
}
func rptBox(w, h float32, fn func()) {
	ui.Box().Style(rptPushIf(rptPushIf([]style.Attr{style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)}, w > 0, style.Width(w)), h > 0, style.Height(h))...).Children(fn)
}
func rptCol(key string, extra ...style.Attr) ui.Element {
	el := ui.Column().Style(append([]style.Attr{style.Width(style.Fill), style.MinWidth(0)}, extra...)...)
	rptWhen(key != "", func() { el.Key(key) })
	return el
}
func rptLoadHost(key, loadKey string, minH, gap float32, loading bool, onLoad, body func()) {
	host := rptCol(key, style.MinHeight(minH), style.Gap(gap), sizeHeightTransition())
	show := delayedVisible(host, loadKey, loading)
	host.Children(func() {
		if loading {
			rptWhen(show, onLoad)
		} else {
			body()
		}
	})
}
func rptHeadingRow(ic func() *ui.SVG, sz float32, col style.Color, title string, lvl int) ui.Element {
	return hCenter(design.TokensOf().Space.Rel.Tight, func() { rptIcon(ic, sz, col); heading(title, lvl) })
}
func rptDotJoin(parts []func()) {
	t := design.TokensOf()
	hWrapCenter(t.Space.Rel.Atomic, func() {
		for i, fn := range parts {
			if i == 0 {
				fn()
			} else {
				hCenter(t.Space.Rel.Atomic, func() { tertiaryCaption("·").Style(style.NoShrink(true)); fn() }).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)))
			}
		}
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}
func rptScroll(key any) *ui.ScrollState {
	if slot := pageWindowState(key, ui.NewScrollState); slot != nil && *slot != nil {
		return *slot
	}
	return ui.NewScrollState()
}
func rptMsg(prefix, raw, fb string) string {
	if msg, ok := l10nLookupPrefix(design.ContextLocale(), prefix, raw); ok {
		return msg
	}
	return fb
}
func rptTip(label string, maxLines int, extra ...style.Attr) ui.Element {
	el := secondaryCaption(label).Style(append([]style.Attr{style.MinWidth(0), style.MaxLines(maxLines)}, extra...)...)
	design.TooltipIfTruncated(el, label, label, design.TokensOf().Type.Caption, false)
	return el
}
func rptCell(txt string, size float32, fg style.Color, bold, tnum, mid, sel bool, tip string) ui.Element {
	attrs := rptPushIf(rptPushIf(rptPushIf(rptPushIf([]style.Attr{style.MinWidth(0), style.SingleLine(true)}, size > 0, style.FontSize(size)), bold, style.FontWeight(style.Bold)), tnum, style.FontFeatures("tnum")), fg != (style.Color{}), style.TextColor(fg))
	el := ui.Text(txt).Style(attrs...)
	rptWhen(mid, func() { el.TruncateMiddle() })
	rptWhen(sel, func() { el.Selectable() })
	rptWhen(tip != "", func() {
		design.TooltipIfTruncated(el, txt, tip, pick(size > 0, size, design.TokensOf().Type.Body), bold)
	})
	return el
}
func rptNum(txt string, size float32, bold, muted bool) ui.Element {
	t := design.TokensOf()
	return ui.Text(txt).Style(rptPushIf(rptPushIf([]style.Attr{style.FontFeatures("tnum"), style.TextColor(pick(muted || txt == "—", t.Color.FgTertiary, t.Color.FgPrimary)), style.SingleLine(true)}, size > 0, style.FontSize(size)), bold, style.FontWeight(style.Bold))...)
}
func rptSplit(key string, compact bool, count int, render func(i int)) {
	el := pick(compact, ui.Column, ui.Row)().Style(rptPushIf([]style.Attr{style.Width(style.Fill), style.MinWidth(0), style.Gap(0)}, !compact, style.Align(style.Stretch))...)
	rptWhen(key != "", func() { el.Key(key) })
	div := pick(compact, cardDivider, cardVerticalDivider)
	el.Children(func() {
		for i := range count {
			rptWhen(i > 0, func() { div() })
			render(i)
		}
	})
}
func rptCard(key string, fn func()) {
	t := design.TokensOf()
	design.ApplyMaterial(rptCol(key, style.Gap(t.Space.Rel.Group), style.Padding(t.Card.Padding)), design.MaterialCard).Children(fn)
}
func rptInset(fn func()) {
	design.ApplyMaterial(ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.Overflow(style.Clip)), design.MaterialInset).Children(fn)
}
func rptOnRowSelect(tbl *pageTableState, n int, fn func(int)) {
	if tbl.clicked || tbl.submitted {
		if idx := selectedRow(tbl, n); idx >= 0 {
			fn(idx)
		}
	}
}
func rptGrow()                   { ui.Box().Style(style.Grow(1)) }
func rptCap(s string) ui.Element { return captionNum(s).Style(style.SingleLine(true)) }

var (
	exitCodeKinds = map[int]design.StateKind{0: design.StateSuccess, 2: design.StateWarning, 3: design.StateWarning, 4: design.StateDanger, 130: design.StateNeutral}
	caseKinds     = map[string]design.StateKind{"done": design.StateSuccess, "complete": design.StateSuccess, "completed": design.StateSuccess, "running": design.StateActive, "starting": design.StateActive, "cancelling": design.StateActive, "failed": design.StateDanger, "cancelled": design.StateWarning}
	taskKindIcons = map[design.StateKind]func() *ui.SVG{design.StateActive: remixicon.Activity, design.StateSuccess: remixicon.CircleCheck, design.StateDanger: remixicon.CircleAlert, design.StateWarning: remixicon.TriangleAlert}
)

func runTaskStateKind(task core.RunTask) design.StateKind {
	if task.Queued && task.State == "starting" {
		return design.StateNeutral
	}
	if task.Exit != nil {
		if k, ok := exitCodeKinds[int(task.Exit.ExitCode)]; ok {
			return k
		}
	}
	return pick(task.State == "complete" || task.State == "completed", design.StateNeutral, rptMap(caseKinds, task.State, design.StateNeutral))
}
func caseStateKind(state string) design.StateKind {
	return pick(state == "cancelling", design.StateNeutral, rptMap(caseKinds, state, design.StateNeutral))
}

type caseOutcomes struct{ pass, fail, execFail int }

func countCaseOutcomes(cases []core.CaseProgress) (out caseOutcomes) {
	for _, item := range cases {
		if item.State == "failed" {
			out.execFail++
		} else if q := emptyText(item.QualityState); q == "pass" || q == "passed" {
			out.pass++
		} else if q == "fail" || q == "failed" {
			out.fail++
		}
	}
	return out
}
func detailOutcomeBadges(outcomes caseOutcomes, total *int64) {
	t, font, sampleMax := design.TokensOf(), currentTheme().Rem(.86), max(999, int(rptPtr(total)))
	padX, passKey, failKey := t.Space.Inset.NestedY*2+2, "pass", "fail"
	emit := func(pfx string, n int, kind design.StateKind) {
		minW := tabularSampleWidth(fmt.Sprintf("%s %d", pfx, sampleMax), font, 400) + padX
		smBadge(fmt.Sprintf("%s %d", pfx, n), kind, badgeSoft).Style(style.MinWidth(minW))
	}
	emit(reportQualityFor(&passKey), outcomes.pass, pick(outcomes.pass > 0, design.StateSuccess, design.StateNeutral))
	emit(reportQualityFor(&failKey), outcomes.fail, pick(outcomes.fail > 0, design.StateDanger, design.StateNeutral))
	rptWhen(outcomes.execFail > 0, func() { emit(tr("detail.outcome.exec_failed"), outcomes.execFail, design.StateDanger) })
}
func detailRunPathRow(key, raw string) {
	t := design.TokensOf()
	collapseReveal(key, raw != "", 0, func() {
		design.ApplyMaterial(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), design.MaterialSunken).Children(func() {
			rptIcon(remixicon.Folder, 14, t.Color.FgSecondary)
			rptCell(trf("detail.run_dir", "path", raw), t.Type.Caption, t.Color.FgSecondary, false, false, true, true, raw).Style(style.Grow(1))
		})
	})
}

func detailWaitingProgressRow(key string, isRunning bool) {
	t := design.TokensOf()
	ui.Row().Key(key).Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		rptBox(14, 14, func() {
			if isRunning {
				design.DotLoader(dots.PatternPulse, 14, t.Color.Active.Solid, "")
			} else {
				design.StaticStatusDot(t.Color.Active.Solid)
			}
		})
		prettyText(tr("detail.waiting_progress")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
	})
}
func caseQualityFor(item core.CaseProgress) string {
	return pick(emptyText(item.QualityState) == "", "—", reportQualityFor(item.QualityState))
}

func (s *viewState) detailTaskHeaderCard(t core.RunTask, onCancel func()) {
	tok, kind := design.TokensOf(), runTaskStateKind(t)
	scale, active, hc := design.StateScale(kind), !terminal(t.State) && t.State != "cancelling" && !t.Queued, currentPreferences().HighContrast
	rptCard("detail-task-card", func() {
		hWrap(tok.Space.Rel.Group, func() {
			ui.Box().Style(rptPushIf([]style.Attr{style.Width(36), style.Height(36), style.Radius(tok.Radius.Inset), style.NoShrink(true), style.Background(scale.SubtleBg), style.Align(style.Center), style.Justify(style.Center)}, hc, style.BorderWidth(1), style.BorderColor(scale.Border))...).Children(func() {
				if active {
					design.DotMatrix(design.DotMatrixOptions{Key: "detail-task-active-" + t.TaskId, Pattern: dots.PatternEqualizer, Lattice: dots.LatticeRounded, Size: 20, Grid: 5, Color: semanticAccentColor(scale), Decorative: true})
				} else {
					design.Icon(rptMap(taskKindIcons, kind, remixicon.FileText)).Style(style.Width(17), style.Height(17), style.TextColor(semanticAccentColor(scale)))
				}
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(tok.Space.Rel.Atomic)).Children(func() {
				hWrapCenter(tok.Space.Rel.Tight, func() {
					heading(benchmarkTaskTitle(t), 2)
					lbl := taskLabelFor(design.ContextLocale(), t)
					ui.Row().Style(style.MinWidth(taskStatusBadgeMinWidth()), style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center), style.Gap(tok.Space.Rel.Atomic), style.Padding(tok.Space.Inset.ControlY, tok.Space.Inset.NestedY), style.Radius(tok.Radius.Full), style.Background(pick(hc, tok.Color.Surface, scale.SubtleBg)), style.BorderWidth(1), style.BorderColor(pick(hc, scale.Border, style.Transparent))).Label(lbl).Children(func() {
						rptBox(10, 10, func() { design.StaticStatusDot(scale.Solid) })
						ui.Text(lbl).Style(style.FontSize(currentTheme().Rem(.86)), style.FontFeatures("tnum"), style.TextColor(scale.Fg), style.SingleLine(true))
					})
				})
				rptCell(t.TaskId, tok.Type.Caption, tok.Color.FgSecondary, false, true, true, true, t.TaskId)
			})
			whole := !s.remoteView() && s.task.stage != ""
			opt := destructiveOption{kind: destructiveCancelRun, id: t.TaskId, label: tr("common.confirm.cancel_run.label"), confirmLabel: tr("common.confirm.cancel_run.confirm"), prompt: cancelRunPrompt(whole), disabled: (s.remoteView() && !s.activeNodeOnline()) || (s.busy && s.task.stage == "") || terminal(t.State) || t.State == "cancelling"}
			pick(whole, s.dangerIconDestructiveDialog, s.dangerIconDestructiveAction)(remixicon.Square, opt, onCancel)
		})
		detailRunPathRow("detail-run-path-"+t.TaskId, emptyText(t.RunPath))
		collapseReveal("detail-task-error-"+t.TaskId, t.Error != nil, 0, func() { errorView(t.Error) })
	})
}

func (s *viewState) detailView() {
	tok := design.TokensOf()
	rptWhen(s.remoteView(), s.refreshRemoteViewedDetail)
	retry := func() {
		refreshIconButton(tr("detail.retry_load"), false).OnClick(func() { s.selectTask(s.detailID); s.notify() })
	}
	collapseReveal("detail-error-banner", s.detailError != nil, 0, func() { errorRecoveryBanner(s.detailError, retry) })
	if s.detailError != nil && s.detail == nil {
		return
	}
	rptLoadHost("detail-view-"+s.detailID, "detail-load", 360, tok.Space.Rel.Section, s.detail == nil, detailLoadingSkeleton, func() {
		d := s.detail
		s.syncViewedDetailTask(d.Task.TaskId)
		t := s.effectiveLiveTask(s.enrichTaskForDisplay(d.Task))
		s.detailTaskHeaderCard(t, func() {
			switch {
			case s.remoteView():
				s.cancelRemoteTaskByID(t.TaskId)
			case s.task.stage != "":
				s.newBenchmarkWithSelection(s.engine, s.model)
			default:
				id := t.TaskId
				s.work(func() (string, *core.ApiError) { _, e := s.cancelRunTask(id); return "", e })
			}
			s.notify()
		})
		var elSig *ui.Signal[string]
		var elStatic string
		rptWhen(!terminal(d.Task.State) && d.Task.State != "cancelling", func() { elSig, elStatic = s.taskElapsedSignal(emptyText(d.Task.StartedAt), "") })
		rptCard("detail-progress-card-"+d.Task.TaskId, func() {
			hWrap(tok.Space.Rel.Tight, func() {
				heading(tr("common.loading.live_progress_title"), 2)
				rptGrow()
				if elSig != nil || elStatic != "" {
					cardInsetWell(ui.Row().Style(style.Align(style.Center), style.Gap(tok.Space.Rel.Atomic), style.Padding(tok.Space.Inset.ControlY, tok.Space.Inset.NestedY))).Children(func() {
						rptIcon(remixicon.Clock, 12, tok.Color.FgSecondary)
						attrs := []style.Attr{style.FontSize(tok.Type.Caption), style.FontFeatures("tnum"), style.TextColor(tok.Color.FgPrimary), style.SingleLine(true)}
						ui.Box().Style(style.MinWidth(elapsedPillMinWidth())).Children(func() {
							if elSig != nil {
								ui.Textf("%s", elSig).Style(attrs...)
							} else {
								ui.Text(elStatic).Style(attrs...)
							}
						})
					})
				}
			}).Style(style.MinHeight(badgeRowMinHeight()))
			rptCol("detail-progress-body-"+d.Task.TaskId, style.Gap(tok.Space.Rel.Group), sizeHeightTransition()).Children(func() { s.detailProgress(d) })
		})
		s.resourceViewForTask(d.Task, d.Resources)
		s.detailCaseDrawer(d)
	})
}

func (s *viewState) inlineRunDetailView() {
	task := s.running()
	if task == nil {
		return
	}
	d := &core.RunTaskDetail{Task: *task, Progress: s.runProgress}
	for _, cand := range []*core.RunTaskDetail{s.detail, s.activeRunDetail} {
		rptWhen(cand != nil && cand.Task.TaskId == task.TaskId, func() { d = cand })
	}
	s.syncViewedDetailTask(d.Task.TaskId)
	s.inlineDetailCasesCard(d)
	s.resourceViewForTask(d.Task, d.Resources)
	s.detailCaseDrawer(d)
}

func (s *viewState) inlineDetailCasesCard(d *core.RunTaskDetail) {
	tok, isRunning := design.TokensOf(), !terminal(d.Task.State) && d.Task.State != "cancelling"
	rptCard("inline-detail-cases-card-"+d.Task.TaskId, func() {
		hWrap(tok.Space.Rel.Tight, func() {
			heading(tr("common.loading.live_progress_title"), 2)
			rptGrow()
			rptWhen(d.Progress != nil, func() { detailOutcomeBadges(countCaseOutcomes(d.Progress.Cases), d.Progress.Total) })
		}).Style(style.MinHeight(badgeRowMinHeight()))
		detailRunPathRow("inline-detail-run-path-"+d.Task.TaskId, emptyText(d.Task.RunPath))
		rptCol("inline-detail-progress-body-"+d.Task.TaskId, style.Gap(tok.Space.Rel.Group), sizeHeightTransition()).Children(func() {
			if d.Progress == nil {
				detailWaitingProgressRow("inline-detail-waiting-"+d.Task.TaskId, isRunning)
			} else {
				s.detailCasesTable(d.Progress, isRunning)
			}
		})
	})
}

func (s *viewState) detailProgress(d *core.RunTaskDetail) {
	c, tok, p := ui.Current(), design.TokensOf(), d.Progress
	isRunning := !terminal(d.Task.State) && d.Task.State != "cancelling"
	if p == nil {
		detailWaitingProgressRow("detail-waiting-elapsed-"+d.Task.TaskId, isRunning)
		progressBar(-1, tr("detail.progress_bar_label")).Style(style.Height(10))
		return
	}
	baseLbl := l10n.TRf("dashboard.run.cases_progress", "done", p.Done, "total", progressTotal(p.Total))
	headline := pick(emptyText(p.Phase) != "", stateLabel(emptyText(p.Phase))+" · "+baseLbl, baseLbl)
	val, metricH := progressValue(p.Done, p.Total), c.ShapeText("100.0%", style.Of(style.FontSize(tok.Type.Metric), style.FontWeight(700), style.FontFeatures("tnum")), 0).Height
	ui.Row().Key("detail-elapsed-"+d.Task.TaskId).Style(style.Width(style.Fill), style.MinHeight(max(float32(28), float32(math.Ceil(float64(metricH))))), style.Wrap(true), style.Align(style.Center), style.Gap(tok.Space.Rel.Tight)).Children(func() {
		balancedText(headline).Style(style.FontWeight(style.Bold), style.FontSize(tok.Type.Section), style.FontFeatures("tnum"))
		rptGrow()
		ui.Row().Style(style.MinWidth(tabularSampleWidth("100.0%", tok.Type.Metric, 700)), style.Justify(style.End), style.NoShrink(true)).Children(func() {
			if val >= 0 {
				ui.Textf("%.1f%%", val*100).Style(style.FontWeight(style.Bold), style.FontSize(tok.Type.Metric), style.FontFeatures("tnum"), style.TextColor(tok.State.ForKind(pick(val >= 1, design.StateSuccess, design.StateActive))), style.SingleLine(true))
			}
		})
	})
	progressBar(val, tr("detail.progress_bar_label")).Style(style.Height(10))
	cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(tok.Space.Rel.Tight), style.Padding(tok.Space.Inset.NestedY, tok.Space.Inset.NestedX))).Children(func() {
		rptBox(14, 14, func() {
			if isRunning {
				design.DotLoader(dots.PatternOrbit, 14, tok.Color.Active.Solid, "")
			} else {
				design.Icon(remixicon.Play).Style(style.Width(13), style.Height(13), style.TextColor(tok.Color.FgTertiary))
			}
		})
		truncTextMiddle(trf("detail.current_case", "case_id", reportText(emptyText(p.CurrentCaseId))), tok.Type.Caption, 400, tok.Color.FgPrimary, true).Style(style.Grow(1), style.MaxWidth(style.Percent(100)))
		detailOutcomeBadges(countCaseOutcomes(p.Cases), p.Total)
	})
	s.detailCasesTable(p, isRunning)
}

const detailCasesTableMaxHeight float32 = 300

func (s *viewState) detailCasesTable(p *core.RunProgress, taskRunning bool) {
	c, tok, rem := ui.Current(), design.TokensOf(), currentTheme().Rem
	visible, page, pages := paginateSlice(p.Cases, &s.casesTablePage, 50)
	statusTxt := trf("detail.table.page_status", "page", page+1, "totalPages", pages, "count", len(p.Cases))
	collapseReveal("detail-cases-pagination", pages > 1, 0, func() {
		renderPagerBar(&s.casesTablePage, pages, statusTxt, tr("common.pagination.prev_cases"), tr("common.pagination.next_cases"), tok.Control.MD)
	})
	cols := []ui.TableColumn{{Title: tr("common.col.case"), MinWidth: rem(14)}, {Title: tr("common.status"), MinWidth: rem(9.5)}, {Title: tr("common.col.category"), MinWidth: rem(11.5)}, {Title: tr("common.col.quality"), MinWidth: rem(7.5)}, numericColumnOf(ui.TableColumn{Title: tr("common.duration"), MinWidth: rem(6.5)}), {Title: tr("detail.col.error_category"), MinWidth: rem(12)}}
	selectableTable(&s.casesTable, func(i int) any { return visible[i].CaseId }, func(i int) string { return visible[i].CaseId })
	tableLabel, rowMinH, emptyH := tr("detail.cases_table_label"), max(float32(36)-currentTheme().Space(3), captionLineHeight()+tok.Space.Rel.Atomic*2+2), min(c.Theme().Space(8)*2+1, detailCasesTableMaxHeight)
	insetTableBox("detail-cases-inset", true, func() {
		pageTable(&s.casesTable, tableLabel, cols, len(visible), func(row, col int) {
			it := visible[row]
			switch col {
			case 0:
				rptCell(it.CaseId, 0, style.Color{}, false, true, true, true, it.CaseId)
			case 1:
				inlineBadge(stateLabelFor(design.ContextLocale(), it.State), caseStateKind(it.State), badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: taskRunning && (it.State == "running" || it.State == "starting")})
			case 2:
				cat := pick(it.Category != nil, categoryLabelFor(emptyText(it.Category)), "")
				rptCell(cmp.Or(cat, "—"), 0, pick(cat != "", tok.Color.FgSecondary, tok.Color.FgTertiary), false, false, false, true, cat)
			case 3:
				qText := caseQualityFor(it)
				ui.Row().Style(style.MinHeight(rowMinH), style.Align(style.Center)).Children(func() {
					if kind, ok := reportQualityBadgeKind(it.QualityState); ok {
						smBadge(qText, kind, badgeSoft)
					} else {
						tertiaryCaption(qText).Style(style.SingleLine(true)).Selectable()
					}
				})
			case 4:
				dur := formatDurationMs(it.DurationMs)
				rptCell(dur, 0, pick(it.DurationMs != nil, tok.Color.FgPrimary, tok.Color.FgTertiary), false, true, false, true, pick(it.DurationMs != nil, dur, ""))
			case 5:
				errCat := emptyText(it.ErrorCategory)
				hRow(tok.Space.Rel.Atomic, func() {
					rptCell(cmp.Or(errCat, "—"), 0, pick(errCat != "", design.StateScale(design.StateDanger).Fg, tok.Color.FgTertiary), false, false, true, true, errCat).Style(style.Grow(1))
					rptIcon(remixicon.ChevronRight, 14, tok.Color.FgTertiary).Role(ui.RoleNone)
				}).Style(style.MinWidth(0))
			}
		}).Style(style.Height(pick(len(visible) == 0, emptyH, detailCasesTableMaxHeight))).Label(tableLabel)
	})
	rptOnRowSelect(&s.casesTable, len(visible), func(idx int) { s.detailCaseID = visible[idx].CaseId })
}

type (
	caseDetailItem struct {
		Key, CaseID, Category, StateLabel, QualityText, DurationText, ErrorCategory string
		StateKind, QualityKind                                                      design.StateKind
		HasQualityBadge, ShowExpected, IsReport, IsLiveStreaming                    bool
		Prompt, Response, ExpectedAnswer                                            string
		Index, Total                                                                int
		OnPrev, OnNext                                                              func()
	}
	caseDetailModalStateKey struct{ key string }
	caseDetailModalState    struct {
		openSig                   *ui.Signal[bool]
		lastSynced, controlsShown bool
		onClose                   func()
		gen                       uint64
		scrolls                   map[string]*ui.ScrollState
	}
)

func (m *caseDetailModalState) scrollState(scrollKey string) *ui.ScrollState {
	if m == nil || scrollKey == "" {
		return ui.NewScrollState()
	}
	if st := m.scrolls[scrollKey]; st != nil {
		return st
	}
	st := ui.NewScrollState()
	setMap(&m.scrolls, scrollKey, st)
	return st
}
func (m *caseDetailModalState) scrollPane(key string, buf *design.StreamBuffer, content func()) {
	if key == "" {
		content()
	} else if buf != nil {
		renderStreamedScrollWrap(key, buf, content)
	} else {
		ui.ScrollView().Key(key).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).TrackScroll(m.scrollState(key)).Children(content)
	}
}

func caseModalIconButton(variant design.ButtonVariant, icon func() *ui.SVG, iconSize float32, label string, disabled bool) ui.Element {
	return design.WithDisabledTooltip(label, func() ui.Element {
		t := design.TokensOf()
		attrs := []style.Attr{style.Width(28), style.Height(28), style.Padding(0), style.Radius(t.Radius.Control)}
		icCol := pick(disabled, t.Color.FgTertiary, pick(variant == design.ButtonOutline, t.Color.FgPrimary, t.Color.FgSecondary))
		if variant == design.ButtonOutline {
			attrs = rptPushIf(append(attrs, style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault), style.Background(pick(disabled, t.Color.Sunken, t.Color.Surface))), !disabled, style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed)))
		} else {
			attrs = rptPushIf(attrs, !disabled, style.TextColor(t.Color.FgSecondary), style.Hover(style.TextColor(t.Color.FgPrimary)), style.Pressed(style.TextColor(t.Color.FgPrimary)))
		}
		return design.Button("", variant).Style(attrs...).Label(label).Disabled(disabled).Children(func() { rptIcon(icon, iconSize, icCol).Role(ui.RoleNone) })
	})
}

func (s *viewState) caseDetailDrawer(modalKey string, open bool, item caseDetailItem, onClose func()) {
	t, sz, trd := design.TokensOf(), currentWindowSize(), func(k string) string { return tr("detail.case_drawer." + k) }
	st := cmp.Or(pageWindowState(caseDetailModalStateKey{modalKey}, func() caseDetailModalState { return caseDetailModalState{} }), &caseDetailModalState{})
	rptWhen(st.openSig == nil, func() { st.openSig, st.lastSynced = ui.NewSignal(open).OwnedWrite(), open })
	st.gen++
	myGen := st.gen
	st.onClose = onClose
	ui.OnCleanup(func() { rptWhen(st.gen == myGen, func() { st.onClose = nil }) })
	closeReset := func() {
		st.lastSynced, st.controlsShown = false, false
		clear(st.scrolls)
		rptWhen(st.onClose != nil, func() { st.onClose() })
		s.notify()
	}
	rptWhen(!open, func() { st.controlsShown = false; clear(st.scrolls) })
	st.lastSynced = open
	rptWhen(st.openSig.Peek() != open, func() { st.openSig.Set(open) })
	watchChanges(st.openSig.Get, func(next, _ bool) {
		if next != st.lastSynced {
			st.lastSynced = next
			rptWhen(!next, closeReset)
		}
	})
	winW, winH := pick(sz.Width > 0, sz.Width, float32(1120)), pick(sz.Height > 0, sz.Height, float32(800))
	hasP, hasR, showE := strings.TrimSpace(item.Prompt) != "", strings.TrimSpace(item.Response) != "" || item.IsLiveStreaming, item.ShowExpected && strings.TrimSpace(item.ExpectedAnswer) != ""
	split := hasP && (hasR || showE) && winW >= 860
	modalW, maxH := pick(winW >= 860, min(float32(940), max(float32(720), winW-80)), min(float32(640), max(float32(360), winW-80))), min(float32(680), max(float32(340), winH-96))
	var respBuf *design.StreamBuffer
	rptWhen(open && (hasR || showE), func() { respBuf = s.syncCaseResponseBuffer(item) })
	ariaTitle, accentKind, respLive := trd("title"), pick(item.HasQualityBadge, item.QualityKind, design.StateActive), hasR || (respBuf != nil && respBuf.Streaming())
	panes := [3]struct {
		ic                              func() *ui.SVG
		col                             style.Color
		title, copyK, body, scPfx, sKey string
		muted                           bool
		buf                             *design.StreamBuffer
	}{
		{remixicon.FileText, t.Color.FgTertiary, "prompt_title", "copy_prompt", item.Prompt, "case-prompt-scroll-", "", false, nil},
		{pick(item.HasQualityBadge && item.QualityKind == design.StateDanger, remixicon.CircleAlert, remixicon.CircleCheck), semanticAccentColor(design.StateScale(accentKind)), "response_title", "copy_response", pick(respLive, item.Response, trd("response_empty")), "case-response-scroll-", item.Key, !respLive, pick(respLive, respBuf, (*design.StreamBuffer)(nil))},
		{remixicon.CircleCheck, semanticAccentColor(design.StateScale(design.StateSuccess)), "expected_title", "copy_expected", item.ExpectedAnswer, "case-expected-scroll-", "", false, nil},
	}
	pane := func(idx int, pS, pE, pB float32, sc bool, boxAttrs ...style.Attr) {
		p, sKey := panes[idx], pick(sc, panes[idx].scPfx+item.Key, "")
		ui.Column().Style(boxAttrs...).Children(func() {
			hRow(t.Space.Rel.Tight, func() {
				rptIcon(p.ic, 13, p.col).Role(ui.RoleNone)
				truncText(trd(p.title), t.Type.Caption, 700, t.Color.FgSecondary, false).Style(style.Grow(1))
				dis := p.muted || strings.TrimSpace(p.body) == "" || (p.buf != nil && p.buf.Streaming())
				caseModalIconButton(design.ButtonGhost, remixicon.Copy, 14, trd(p.copyK), dis).OnClick(func() {
					s.copyToClipboardKeys(p.body, "detail.case_drawer.copied", "detail.case_drawer.copy_failed")
					s.notify()
				})
			}).Style(style.PaddingTop(t.Space.Inset.Surface), style.PaddingBottom(t.Space.Inset.NestedX), style.PaddingStart(pS), style.PaddingEnd(pE))
			st.scrollPane(sKey, p.buf, func() {
				col := ui.Column().Style(style.Width(style.Fill), style.PaddingStart(pS), style.PaddingEnd(pE), style.PaddingBottom(pB))
				rptWhen(p.buf != nil, func() { col.Busy(p.buf.Streaming() || !p.buf.Settled()) })
				col.Children(func() {
					if p.buf == nil {
						ui.Text(p.body).Style(style.FontSize(t.Type.Body), style.TextColor(pick(p.muted, t.Color.FgTertiary, t.Color.FgPrimary))).Selectable()
					} else {
						renderStreamedBodyWithWait("case-resp-"+cmp.Or(p.sKey, sKey), p.buf, ui.Font{Family: geistFontFamily, Size: t.Type.Body, Lang: uiLang()}, t.Color.FgPrimary, tr("chat.wait.thinking"))
					}
				})
			})
		})
	}
	studioDialogSig(st.openSig, design.DialogOptions{Key: "case-detail-modal" + pick(modalKey != "", "-"+modalKey, ""), Label: ariaTitle, Inset: t.Space.Inset.Page}, modalW, func(panel ui.Element) {
		panel.Key(modalKey).Style(style.Width(modalW), style.Height(maxH), style.Padding(0), style.Gap(0), style.Overflow(style.Clip))
		rptWhen(item.OnPrev != nil, func() { panel.OverlayShortcut(ui.Alt, ui.KeyLeft, func() { item.OnPrev(); s.notify() }) })
		rptWhen(item.OnNext != nil, func() { panel.OverlayShortcut(ui.Alt, ui.KeyRight, func() { item.OnNext(); s.notify() }) })
		anim := !st.controlsShown
		st.controlsShown = true
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.Surface, t.Space.Inset.Page), style.Background(t.Color.Elevated)).Children(func() {
			vGrow(t.Space.Rel.Tight, func() {
				rowH := badgeRowMinHeight()
				hWrap(t.Space.Rel.Tight, func() {
					truncTextMiddle(cmp.Or(item.CaseID, ariaTitle), currentTheme().Rem(1.25), 700, t.Color.FgPrimary, true).Style(style.MaxWidth(style.Percent(100))).Selectable()
					rptWhen(item.StateLabel != "", func() { smBadge(item.StateLabel, item.StateKind, badgeDot) })
					if item.QualityText != "" && (item.HasQualityBadge || item.QualityText != "—") {
						smBadge(item.QualityText, pick(item.HasQualityBadge, item.QualityKind, design.StateNeutral), badgeSoft)
					}
				}).Style(style.MinHeight(rowH))
				meta := func(ic func() *ui.SVG, txt string, num bool) {
					rptWhen(txt != "" && txt != "—", func() {
						hCenter(t.Space.Rel.Atomic, func() {
							rptIcon(ic, 12, t.Color.FgTertiary).Role(ui.RoleNone)
							pick(num, captionNum, secondaryCaption)(txt).Style(style.SingleLine(true))
						})
					})
				}
				hWrap(t.Space.Rel.Group, func() {
					meta(remixicon.Layers, item.Category, false)
					meta(remixicon.Clock, item.DurationText, true)
					rptWhen(item.ErrorCategory != "", func() { smBadge(item.ErrorCategory, design.StateDanger, badgeSoft) })
				}).Style(style.MinHeight(rowH))
			})
			ctl := ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
			rptWhen(anim, func() { design.PreviewControlsEntrance(ctl) })
			design.TooltipGroup(ctl, func() {
				if item.Total > 1 {
					nav := func(ic func() *ui.SVG, k string, fn func()) {
						b := caseModalIconButton(design.ButtonOutline, ic, 13, trd(k), fn == nil)
						rptWhen(fn != nil, func() { b.OnClick(func() { fn(); s.notify() }) })
					}
					hCenter(t.Space.Rel.Tight, func() {
						nav(remixicon.ArrowLeft, "prev_case", item.OnPrev)
						ui.Box().Style(style.MinWidth(tabularSampleWidth(fmt.Sprintf("%d / %d", item.Total, item.Total), t.Type.Caption, 400)), style.Align(style.Center), style.Justify(style.Center)).Children(func() { rptCap(fmt.Sprintf("%d / %d", item.Index+1, item.Total)) })
						nav(remixicon.ArrowRight, "next_case", item.OnNext)
					})
					ui.Box().Style(style.Width(1), style.Height(18), style.NoShrink(true), style.Background(t.Color.BorderSubtle))
				}
				caseModalIconButton(design.ButtonGhost, remixicon.X, 15, tr("common.close"), false).OnClick(func() { rptWhen(st.openSig.Peek(), func() { st.openSig.Set(false) }); closeReset() })
			})
		})
		cardDivider().Style(style.NoShrink(true))
		missK, pIn, sIn := pick(item.IsReport, "prompt_unavailable", "prompt_missing"), t.Space.Inset.Page, t.Space.Inset.Surface
		if !hasP && !hasR && !showE {
			ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Padding(pIn)).Children(func() { infoBanner(trd(missK)) })
			return
		}
		if split {
			row := ui.Row().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Align(style.Stretch), style.Gap(0))
			bodyH := cmp.Or(row.LayoutBounds().H, row.Bounds().H, max(float32(200), maxH-(t.Space.Rel.Section*2+badgeRowMinHeight()*2+t.Space.Rel.Atomic+3)))
			row.Children(func() {
				pane(0, pIn, sIn, sIn, true, style.Grow(42), style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0), style.Background(t.Color.Sunken))
				cardVerticalDivider()
				ui.Column().Style(style.Grow(58), style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0), style.Background(t.Color.Surface)).Children(func() {
					rptWhen(hasR || showE, func() { pane(1, sIn, pIn, sIn, true, style.Width(style.Fill), style.Grow(1), style.MinHeight(0)) })
					if showE {
						cardDivider().Style(style.NoShrink(true))
						pane(2, sIn, pIn, sIn, true, style.Width(style.Fill), style.MinHeight(0), style.Background(t.Color.Sunken), style.MaxHeight(max(float32(96), bodyH*0.42)), style.Shrink(1))
					}
				})
			})
			return
		}
		st.scrollPane("case-single-scroll-"+item.Key, respBuf, func() {
			vStack(0, func() {
				if hasP {
					pane(0, pIn, pIn, pIn, false, style.Width(style.Fill), style.MinHeight(124), style.Background(t.Color.Sunken))
				} else {
					ui.Column().Style(style.Width(style.Fill), style.Padding(sIn, pIn)).Children(func() { infoBanner(trd(missK)) })
				}
				if hasR || showE {
					rptWhen(hasP, func() { cardDivider() })
					pane(1, pIn, pIn, pIn, false, style.Width(style.Fill), style.MinHeight(124), style.Background(t.Color.Surface))
				}
				if showE {
					cardDivider()
					pane(2, pIn, pIn, pIn, false, style.Width(style.Fill), style.MinHeight(104), style.Background(t.Color.Sunken))
				}
			})
		})
	})
}
func fillCaseItem(it *caseDetailItem, q *string, idx, total int, selectIdx func(int)) {
	qKind, hasQ := reportQualityBadgeKind(q)
	qRaw := emptyText(q)
	it.QualityKind, it.HasQualityBadge, it.ShowExpected = qKind, hasQ, qRaw == "fail" || qRaw == "failed"
	it.Index, it.Total, it.OnPrev, it.OnNext = idx, total, rptFn(idx > 0, func() { selectIdx(idx - 1) }), rptFn(idx+1 < total, func() { selectIdx(idx + 1) })
}
func (s *viewState) detailCaseDrawer(d *core.RunTaskDetail) {
	open := s.detailCaseID != "" && d != nil && d.Progress != nil
	var item caseDetailItem
	if open {
		cases := d.Progress.Cases
		if idx := slices.IndexFunc(cases, func(c core.CaseProgress) bool { return c.CaseId == s.detailCaseID }); idx < 0 {
			open, s.detailCaseID = false, ""
		} else {
			c := cases[idx]
			s.casesTable.selectedKey = c.CaseId
			item = caseDetailItem{
				Key: fmt.Sprintf("detail-%s-%s", d.Task.TaskId, c.CaseId), CaseID: c.CaseId, Category: pick(emptyText(c.Category) != "", categoryLabelFor(emptyText(c.Category)), ""),
				StateLabel: stateLabel(c.State), StateKind: caseStateKind(c.State), QualityText: caseQualityFor(c),
				DurationText: pick(c.DurationMs != nil, formatDurationMs(c.DurationMs), ""), ErrorCategory: emptyText(c.ErrorCategory),
				Prompt: emptyText(c.Prompt), Response: emptyText(c.Response), ExpectedAnswer: emptyText(c.ReferenceAnswer),
				IsLiveStreaming: d.Task.State != "" && !terminal(d.Task.State) && (c.State == "running" || c.State == "starting"),
			}
			fillCaseItem(&item, c.QualityState, idx, len(cases), func(n int) {
				s.detailCaseID, s.casesTable.selectedKey, s.casesTablePage = cases[n].CaseId, cases[n].CaseId, n/50
			})
		}
	}
	s.caseDetailDrawer("detail-case-drawer", open, item, func() { s.detailCaseID = "" })
}

func (s *viewState) reportCaseDrawer(report *reportViewState, run core.ReportRun) {
	open := report != nil && report.detailCaseOpen && report.detailCaseIndex >= 0 && report.detailCaseIndex < len(run.Requests)
	var item caseDetailItem
	if open {
		idx := report.detailCaseIndex
		req := run.Requests[idx]
		report.requests.selectedKey = idx
		item = caseDetailItem{
			Key: fmt.Sprintf("report-%s-%d-%s", run.Source.RunID, idx, req.CaseID), CaseID: reportText(req.CaseID), Category: reportText(categoryLabelFor(req.CategoryLabel)),
			StateLabel: reportText(stateLabel(req.State)), StateKind: caseStateKind(req.State), QualityText: reportQualityFor(req.Quality),
			DurationText: pick(req.LatencyMS != nil, reportScaled(req.LatencyMS, 1000, "s"), ""), Prompt: emptyText(req.Prompt), Response: emptyText(req.Response),
			ExpectedAnswer: emptyText(req.ReferenceAnswer), IsReport: true,
		}
		fillCaseItem(&item, req.Quality, idx, len(run.Requests), func(n int) {
			report.detailCaseIndex, report.requests.selectedKey, report.requestsPage = n, n, n/reportRequestPageSize
		})
	}
	s.caseDetailDrawer("report-case-drawer", open, item, func() { rptWhen(report != nil, func() { report.detailCaseOpen, report.detailCaseIndex = false, -1 }) })
}
