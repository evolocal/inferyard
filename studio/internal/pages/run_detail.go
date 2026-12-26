package pages

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const rptSN, rptSS, rptSW, rptSD, rptSI, rptSA = design.StateNeutral, design.StateSuccess, design.StateWarning, design.StateDanger, design.StateInfo, design.StateActive

var (
	rptFill, rptCenter, rptGrowBox, rptMaxW, rptTNum = s.Of(s.Width(s.Fill), s.MinWidth(0)), s.Of(s.Align(s.Center), s.Justify(s.Center)), s.Of(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)), s.MaxWidth(s.Percent(100)), s.Of(s.FontFeatures("tnum"), s.SingleLine(true))
	rptWFill, rpt1L, rptNS, rptM0, rptG1             = s.Width(s.Fill), s.SingleLine(true), s.NoShrink(true), s.MinWidth(0), s.Grow(1)
	rptTrim, rptFmt                                  = strings.TrimSpace, fmt.Sprintf
	exitCodeKinds                                    = map[int]design.StateKind{0: rptSS, 2: rptSW, 3: rptSW, 4: rptSD, 130: rptSN}
	caseKinds                                        = map[string]design.StateKind{"done": rptSS, "complete": rptSS, "completed": rptSS, "running": rptSA, "starting": rptSA, "cancelling": rptSA, "failed": rptSD, "cancelled": rptSW}
	taskKindIcons                                    = map[design.StateKind]func() *ui.SVG{rptSA: remixicon.Activity, rptSS: remixicon.CircleCheck, rptSD: remixicon.CircleAlert, rptSW: remixicon.TriangleAlert}
)

type (
	caseOutcomes   struct{ pass, fail, execFail int }
	caseDetailItem struct {
		Key, CaseID, Category, StateLabel, QualityText, DurationText, ErrorCategory, Prompt, Response, ExpectedAnswer string
		StateKind, QualityKind                                                                                        design.StateKind
		HasQualityBadge, ShowExpected, IsReport, IsLiveStreaming                                                      bool
		Index, Total                                                                                                  int
		RuleChecks                                                                                                    []core.RuleCheck
		OnPrev, OnNext                                                                                                func()
	}
	caseDetailModalStateKey struct{ key string }
	caseDetailModalState    struct {
		openSig                   *ui.Signal[bool]
		lastSynced, controlsShown bool
		onClose                   func()
		gen                       uint64
		scrolls                   map[string]*ui.ScrollState
	}
	rptCasePane struct {
		ic                              func() *ui.SVG
		col                             s.Color
		title, copyK, body, scPfx, sKey string
		muted                           bool
		buf                             *design.StreamBuffer
	}
)

func rptPtr[T any](p *T) (z T) {
	if p != nil {
		return *p
	}
	return z
}
func rptPushIf[T any](dst []T, cond bool, vals ...T) []T {
	if cond {
		return append(dst, vals...)
	}
	return dst
}
func rptWhen(c bool, fn func()) {
	if c {
		fn()
	}
}
func rptDo(fns ...func()) func() {
	return func() { rptEach(fns, func(_ int, f func()) { rptWhen(f != nil, f) }) }
}
func rptEach[T any](xs []T, fn func(int, T)) {
	for i, x := range xs {
		fn(i, x)
	}
}
func rptMap[A, B any](xs []A, fn func(A) B) []B {
	out := make([]B, len(xs))
	for i, x := range xs {
		out[i] = fn(x)
	}
	return out
}
func rptFn(c bool, f func()) func()                   { return pick(c, f, nil) }
func rptCap(v string) ui.Element                      { return captionNum(v).Style(rpt1L) }
func rptSoft(l string, k design.StateKind) ui.Element { return smBadge(l, k, badgeSoft) }
func rptDotB(l string, k design.StateKind) ui.Element { return smBadge(l, k, badgeDot) }
func rptDiv(c bool)                                   { rptWhen(c, func() { cardDivider() }) }
func rptClick(e ui.Element, f func()) ui.Element {
	return e.OnClick(func() { f(); notifyActiveView() })
}
func rptIcon(ic func() *ui.SVG, sz float32, c s.Color) ui.Element {
	return design.Icon(ic).Style(s.Width(sz), s.Height(sz), rptNS, s.TextColor(c))
}
func rptBox(w, h float32, fn func()) {
	ui.Box().Style(rptPushIf(rptPushIf([]s.Attr{rptNS, rptCenter}, w > 0, s.Width(w)), h > 0, s.Height(h))...).Children(fn)
}
func rptCol(key string, ex ...s.Attr) ui.Element {
	el := ui.Column().Style(append([]s.Attr{rptFill}, ex...)...)
	rptWhen(key != "", func() { el.Key(key) })
	return el
}
func rptLoadHost(key, loadKey string, minH, gap float32, loading bool, onLoad, body func()) {
	host := rptCol(key, s.MinHeight(minH), s.Gap(gap), sizeHeightTransition())
	show := delayedVisible(host, loadKey, loading)
	host.Children(func() { pick(loading, func() { rptWhen(show, onLoad) }, body)() })
}
func rptCell(txt string, sz float32, fg s.Color, bold, tnum, mid, sel bool, tip string) ui.Element {
	attrs := rptPushIf(rptPushIf(rptPushIf(rptPushIf([]s.Attr{rptM0, rpt1L}, sz > 0, s.FontSize(sz)), bold, s.FontWeight(s.Bold)), tnum, s.FontFeatures("tnum")), fg != (s.Color{}), s.TextColor(fg))
	el := ui.Text(txt).Style(attrs...)
	rptWhen(mid, func() { el.TruncateMiddle() })
	rptWhen(sel, func() { el.Selectable() })
	rptWhen(tip != "", func() { design.TooltipIfTruncated(el, txt, tip, pick(sz > 0, sz, design.TokensOf().Type.Body), bold) })
	return el
}
func rptOnRowSelect(tbl *pageTableState, n int, fn func(int)) {
	if idx := pick(tbl.clicked || tbl.submitted, selectedRow(tbl, n), -1); idx >= 0 {
		fn(idx)
	}
}
func rptQualityCell(q *string, txt string, sel bool) {
	if k, ok := reportQualityBadgeKind(q); ok {
		rptSoft(txt, k)
	} else if el := tertiaryCaption(txt).Style(rpt1L); sel {
		el.Selectable()
	}
}
func rptProgressCard(cardKey, bodyKey string, trail, extra, body func()) {
	g, title, mh := design.TokensOf().Space.Rel, tr("common.loading.live_progress_title"), badgeRowMinHeight()
	hdr := rptDo(func() { heading(title, 2); ui.Spacer() }, trail)
	cardColumn(g.Group, rptDo(func() { hWrap(g.Tight, hdr).Style(s.MinHeight(mh)) }, extra, func() { rptCol(bodyKey, s.Gap(g.Group), sizeHeightTransition()).Children(body) })).Key(cardKey)
}

func runTaskStateKind(t core.RunTask) design.StateKind {
	if t.Queued && t.State == "starting" {
		return rptSN
	}
	if k, ok := exitCodeKinds[int(rptPtr(t.Exit).ExitCode)]; t.Exit != nil && ok {
		return k
	}
	return pick(t.State == "complete" || t.State == "completed", rptSN, caseKinds[t.State])
}
func caseStateKind(st string) design.StateKind { return pick(st == "cancelling", rptSN, caseKinds[st]) }
func countCaseOutcomes(cases []core.CaseProgress) (o caseOutcomes) {
	rptEach(cases, func(_ int, c core.CaseProgress) {
		q, f := emptyText(c.QualityState), c.State == "failed"
		o.execFail += pick(f, 1, 0)
		o.pass += pick(!f && (q == "pass" || q == "passed"), 1, 0)
		o.fail += pick(!f && (q == "fail" || q == "failed"), 1, 0)
	})
	return o
}
func detailOutcomeBadges(o caseOutcomes, total *int64) {
	pad, fnt, mx, pK, fK := design.TokensOf().Space.Inset.NestedY*2+2, currentTheme().Rem(.86), max(999, int(rptPtr(total))), "pass", "fail"
	emit := func(p string, n int, k design.StateKind) {
		rptSoft(rptFmt("%s %d", p, n), k).Style(s.MinWidth(tabularSampleWidth(rptFmt("%s %d", p, mx), fnt, 400) + pad))
	}
	emit(reportQualityFor(&pK), o.pass, pick(o.pass > 0, rptSS, rptSN))
	emit(reportQualityFor(&fK), o.fail, pick(o.fail > 0, rptSD, rptSN))
	rptWhen(o.execFail > 0, func() { emit(tr("detail.outcome.exec_failed"), o.execFail, rptSD) })
}
func detailRunPathRow(key, raw string) {
	t := design.TokensOf()
	g, fg, sz, lbl := t.Space.Rel, t.Color.FgSecondary, t.Type.Caption, trf("detail.run_dir", "path", raw)
	row := rptDo(func() { rptIcon(remixicon.Folder, 14, fg) }, func() { rptCell(lbl, sz, fg, false, false, true, true, raw).Style(rptG1) })
	collapseReveal(key, raw != "", 0, func() { hRow(g.Tight, row) })
}
func detailWaitingProgressRow(key string, live bool) {
	t := design.TokensOf()
	ac, fg, sz, msg := t.Color.Active.Solid, t.Color.FgSecondary, t.Type.Caption, tr("detail.waiting_progress")
	dot := pick(live, func() { design.DotLoader(dots.PatternPulse, 14, ac, "") }, func() { design.StaticStatusDot(ac) })
	hWrap(t.Space.Rel.Tight, rptDo(func() { rptBox(14, 14, dot) }, func() { prettyText(msg).Style(s.FontSize(sz), s.TextColor(fg)) })).Key(key)
}
func caseQualityFor(it core.CaseProgress) string {
	return pick(emptyText(it.QualityState) == "", "—", reportQualityFor(it.QualityState))
}

func (v *viewState) detailTaskHeaderCard(t core.RunTask, onCancel func()) {
	tok, kind := design.TokensOf(), runTaskStateKind(t)
	g, in, c, ty := tok.Space.Rel, tok.Space.Inset, tok.Color, tok.Type
	scale, active, hc := design.StateScale(kind), !terminal(t.State) && t.State != "cancelling" && !t.Queued, currentPreferences().HighContrast
	acc, ic := semanticAccentColor(scale), pick(taskKindIcons[kind] != nil, taskKindIcons[kind], remixicon.FileText)
	badgeIcon := pick(active, func() { design.DotEqualizer("detail-task-active-"+t.TaskId, 20, acc, "") }, func() { rptIcon(ic, 16, acc) })
	lbl, rm, whole := taskLabelFor(design.ContextLocale(), t), currentTheme().Rem(.86), !v.remoteView() && v.task.stage != ""
	dotB := func() { scLine(lbl, rm, 400, scale.Fg, true) }
	opt := destructiveOption{kind: destructiveCancelRun, id: t.TaskId, label: tr("common.confirm.cancel_run.label"), confirmLabel: tr("common.confirm.cancel_run.confirm"), prompt: cancelRunPrompt(whole), disabled: (v.remoteView() && !v.activeNodeOnline()) || (v.busy && v.task.stage == "") || terminal(t.State) || t.State == "cancelling"}
	pillA := []s.Attr{s.MinWidth(taskStatusBadgeMinWidth()), s.AlignSelf(s.Center), s.Justify(s.Center), s.Padding(in.ControlY, in.NestedY), s.Radius(tok.Radius.Full), s.Background(pick(hc, c.Surface, scale.SubtleBg)), s.BorderWidth(1), s.BorderColor(pick(hc, scale.Border, s.Transparent))}
	midCol := rptDo(func() {
		hWrapCenter(g.Tight, rptDo(func() { heading(benchmarkTaskTitle(t), 2) }, func() { hShrink(g.Atomic, dotB).Style(pillA...).Label(lbl) }))
	}, func() { rptCell(t.TaskId, ty.Caption, c.FgSecondary, false, true, true, true, t.TaskId) })
	hdr := rptDo(func() { rptBox(20, 20, badgeIcon) }, func() { ui.Column().Style(rptG1, s.MinWidth(180), s.Gap(g.Atomic)).Children(midCol) }, func() {
		pick(whole, v.dangerIconDestructiveDialog, v.dangerIconDestructiveAction)(remixicon.Square, opt, onCancel)
	})
	cardColumn(g.Group, rptDo(func() { hWrap(g.Group, hdr) }, func() { detailRunPathRow("detail-run-path-"+t.TaskId, emptyText(t.RunPath)) }, func() {
		collapseReveal("detail-task-error-"+t.TaskId, t.Error != nil, 0, func() { errorView(t.Error) })
	})).Key("detail-task-card")
}

func (v *viewState) skipCurrentCase(taskID, caseID string) {
	if v == nil || strings.TrimSpace(taskID) == "" || v.service == nil {
		return
	}
	if _, err := v.service.SkipCase(taskID, caseID); err != nil {
		v.failure, v.failurePage = err, v.selected
		return
	}
	v.enqueueStatusToast(l10n.TR("detail.action.skip_case_toast"))
}

func (v *viewState) detailView() {
	tok := design.TokensOf()
	g, c, ty, rLbl := tok.Space.Rel, tok.Color, tok.Type, tr("detail.retry_load")
	rptWhen(v.remoteView(), v.refreshRemoteViewedDetail)
	retry := func() { rptClick(refreshIconButton(rLbl, false), func() { v.selectTask(v.detailID) }) }
	layoutDataCanvas(func() {
		collapseReveal("detail-error-banner", v.detailError != nil, 0, func() { errorRecoveryBanner(v.detailError, retry) })
		if v.detailError != nil && v.detail == nil {
			return
		}
		rptLoadHost("detail-view-"+v.detailID, "detail-load", 360, g.Section, v.detail == nil, detailLoadingSkeleton, func() {
			d := v.detail
			v.syncViewedDetailTask(d.Task.TaskId)
			t := v.effectiveLiveTask(v.enrichTaskForDisplay(d.Task))
			v.detailTaskHeaderCard(t, rptDo(pick(v.remoteView(), func() { v.cancelRemoteTaskByID(t.TaskId) }, pick(v.task.stage != "", func() { v.newBenchmarkWithSelection(v.engine, v.model) }, func() { v.work(func() (string, *core.ApiError) { _, e := v.cancelRunTask(t.TaskId); return "", e }) })), v.notify))
			var elSig *ui.Signal[string]
			var elStatic string
			rptWhen(!terminal(d.Task.State) && d.Task.State != "cancelling", func() { elSig, elStatic = v.taskElapsedSignal(emptyText(d.Task.StartedAt), "") })
			elTrail := rptFn(elSig != nil || elStatic != "", func() {
				st, ew := scFont(ty.Caption, 400, c.FgPrimary, true), elapsedPillMinWidth()
				elTxt := pick(elSig != nil, func() { ui.Textf("%s", elSig).Style(st, rpt1L) }, func() { ui.Text(elStatic).Style(st, rpt1L) })
				pill := rptDo(func() { rptIcon(remixicon.Clock, 12, c.FgSecondary) }, func() { ui.Box().Style(s.MinWidth(ew)).Children(elTxt) })
				hCenter(g.Atomic, pill)
			})
			live := !terminal(d.Task.State) && d.Task.State != "cancelling"
			est := core.EstimateRunTiming(d.Task, d.Progress, time.Now())
			if d.Progress != nil {
				layoutSplitInspector(
					func() {
						rptProgressCard("detail-progress-card-"+d.Task.TaskId, "detail-progress-body-"+d.Task.TaskId, elTrail, nil, func() { v.detailProgress(d) })
					},
					func() { v.detailCaseInspectorCard(d, est, live) },
					420,
				)
			} else {
				rptProgressCard("detail-progress-card-"+d.Task.TaskId, "detail-progress-body-"+d.Task.TaskId, elTrail, nil, func() { v.detailProgress(d) })
			}
			v.resourceViewForTask(d.Task, d.Resources)
			v.detailCaseDrawer(d)
		})
	})
}

func (v *viewState) inlineRunDetailView() {
	task := v.running()
	if task == nil {
		return
	}
	d := &core.RunTaskDetail{Task: *task, Progress: v.runProgress}
	rptEach([]*core.RunTaskDetail{v.detail, v.activeRunDetail}, func(_ int, x *core.RunTaskDetail) {
		rptWhen(x != nil && x.Task.TaskId == task.TaskId, func() { d = x })
	})
	v.syncViewedDetailTask(d.Task.TaskId)
	live := !terminal(d.Task.State) && d.Task.State != "cancelling"
	est := core.EstimateRunTiming(d.Task, d.Progress, time.Now())
	layoutDataCanvas(func() {
		vStack(design.TokensOf().Space.Rel.Section, func() {
			if d.Progress != nil {
				layoutSplitInspector(
					func() { v.inlineDetailCasesCard(d) },
					func() { v.detailCaseInspectorCard(d, est, live) },
					420,
				)
			} else {
				v.inlineDetailCasesCard(d)
			}
			v.resourceViewForTask(d.Task, d.Resources)
		})
	})
	v.detailCaseDrawer(d)
}

func (v *viewState) inlineDetailCasesCard(d *core.RunTaskDetail) {
	live, id := !terminal(d.Task.State) && d.Task.State != "cancelling", d.Task.TaskId
	est := core.EstimateRunTiming(d.Task, d.Progress, time.Now())
	body := pick(d.Progress == nil, func() { detailWaitingProgressRow("inline-detail-waiting-"+id, live) }, func() {
		v.detailTimingAndSkipStrip(d, est, live)
		v.detailCasesTable(d.Progress, live)
	})
	rptProgressCard("inline-detail-cases-card-"+id, "inline-detail-progress-body-"+id, rptFn(d.Progress != nil, func() { detailOutcomeBadges(countCaseOutcomes(d.Progress.Cases), d.Progress.Total) }), func() { detailRunPathRow("inline-detail-run-path-"+id, emptyText(d.Task.RunPath)) }, body)
}

func (v *viewState) detailTimingAndSkipStrip(d *core.RunTaskDetail, est core.RunTimingEstimate, live bool) {
	p := d.Progress
	if p == nil {
		return
	}
	t := design.TokensOf()
	g, c := t.Space.Rel, t.Color
	curSig, curTxt := v.caseLiveElapsedText(est.CurrentCaseStartedAt, est.CurrentCaseElapsedMS, live)
	avgTxt := pick(est.AverageCaseMS != nil, trf("detail.timing.avg_case", "duration", formatCompactDurationFloatMS(rptPtr(est.AverageCaseMS))), "")
	etaTxt := pick(live && est.EstimatedRemainingMS != nil, trf("detail.timing.eta_remaining", "duration", formatCompactDurationMS(rptPtr(est.EstimatedRemainingMS))), "")
	canSkip := live && p.CanSkipCurrentCase
	if curSig == nil && curTxt == "" && avgTxt == "" && etaTxt == "" && !canSkip {
		return
	}
	curCaseID := cmp.Or(est.CurrentCaseID, emptyText(p.CurrentCaseId))
	hWrapCenter(g.Tight, func() {
		rptWhen(curSig != nil || curTxt != "", func() {
			hCenter(g.Atomic, func() {
				rptIcon(remixicon.Clock, 12, c.AccentFg)
				if curSig != nil {
					captionNumSignal(curSig).Style(rpt1L, s.FontWeight(600), s.TextColor(c.FgPrimary))
				} else {
					capTxt(curTxt, c.FgPrimary, s.FontWeight(600), rptTNum)
				}
			})
		})
		rptWhen(avgTxt != "", func() { smBadge(avgTxt, rptSN, badgeOutline) })
		rptWhen(etaTxt != "", func() { smBadge(etaTxt, rptSI, badgeSoft) })
		rptWhen(canSkip, func() {
			ui.Spacer()
			sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconTrailing, remixicon.ArrowRight, tr("detail.action.skip_case")).
				Key("detail-skip-case-btn").
				OnClick(v.withNotify(func() { v.skipCurrentCase(d.Task.TaskId, curCaseID) }))
		})
	}).Style(rptFill)
}

func (v *viewState) detailCaseInspectorCard(d *core.RunTaskDetail, est core.RunTimingEstimate, live bool) {
	t := design.TokensOf()
	g, c := t.Space.Rel, t.Color
	p := d.Progress
	if p == nil {
		return
	}
	var focusCase *core.CaseProgress
	if v.detailCaseID != "" {
		if idx := slices.IndexFunc(p.Cases, func(cp core.CaseProgress) bool { return cp.CaseId == v.detailCaseID }); idx >= 0 {
			focusCase = &p.Cases[idx]
		}
	}
	if focusCase == nil && live {
		curID := cmp.Or(est.CurrentCaseID, emptyText(p.CurrentCaseId))
		if curID != "" {
			if idx := slices.IndexFunc(p.Cases, func(cp core.CaseProgress) bool { return cp.CaseId == curID }); idx >= 0 {
				focusCase = &p.Cases[idx]
			}
		}
		// If active running case has no rule checks yet, also surface the latest scored case with checks below.
	}
	if focusCase == nil {
		for i := len(p.Cases) - 1; i >= 0; i-- {
			q := emptyText(p.Cases[i].QualityState)
			if len(p.Cases[i].RuleChecks) > 0 && (q == "fail" || q == "failed") {
				focusCase = &p.Cases[i]
				break
			}
		}
	}
	if focusCase == nil {
		for i := len(p.Cases) - 1; i >= 0; i-- {
			if len(p.Cases[i].RuleChecks) > 0 {
				focusCase = &p.Cases[i]
				break
			}
		}
	}
	var latestChecked *core.CaseProgress
	if live && (focusCase == nil || len(focusCase.RuleChecks) == 0) {
		for i := len(p.Cases) - 1; i >= 0; i-- {
			if len(p.Cases[i].RuleChecks) > 0 {
				latestChecked = &p.Cases[i]
				break
			}
		}
	}

	title := tr(pick(live, "detail.inspector.live_title", "detail.inspector.title"))
	cardColumn(g.Group, func() {
		hWrapCenter(g.Tight, func() {
			heading(title, 3)
			ui.Spacer()
			rptWhen(focusCase != nil, func() {
				cid := focusCase.CaseId
				inlineButton(design.ButtonGhost, tr("detail.inspector.open_full")).OnClick(v.withNotify(func() {
					v.detailCaseID = cid
				}))
			})
		})
		if focusCase == nil {
			capTxt(tr("detail.inspector.empty_hint"), c.FgSecondary, s.Pretty(true))
			return
		}
		fc := *focusCase
		qKind, hasQ := reportQualityBadgeKind(fc.QualityState)
		qRaw := emptyText(fc.QualityState)
		hWrapCenter(g.Tight, func() {
			capTxt(trf("detail.inspector.case_heading", "case_id", fc.CaseId), c.FgPrimary, s.FontWeight(600), rptTNum)
			inlineBadge(stateLabelFor(design.ContextLocale(), fc.State), caseStateKind(fc.State), badgeOptions{Size: design.SizeSM, Style: pick(live && (fc.State == "running" || fc.State == "starting"), badgeDot, badgeSoft), Live: live && (fc.State == "running" || fc.State == "starting")})
			rptWhen(hasQ, func() { rptSoft(caseQualityFor(fc), qKind) })
		})
		if len(fc.RuleChecks) > 0 {
			renderRuleChecksPanel("detail-insp-rules-"+fc.CaseId, fc.RuleChecks, false)
		} else if latestChecked != nil {
			capTxt(trf("detail.inspector.case_heading", "case_id", latestChecked.CaseId), c.FgSecondary, rptTNum)
			renderRuleChecksPanel("detail-insp-latest-rules-"+latestChecked.CaseId, latestChecked.RuleChecks, false)
		}
		resp, ref := emptyText(fc.Response), emptyText(fc.ReferenceAnswer)
		showRef := (qRaw == "fail" || qRaw == "failed") && strings.TrimSpace(ref) != ""
		if strings.TrimSpace(resp) != "" || showRef {
			renderOutputReferenceSideBySide(
				"detail-insp-diff-"+fc.CaseId,
				resp, ref, showRef,
				pick(hasQ, qKind, rptSA),
				func() { v.copyToClipboardKeys(resp, "detail.case_drawer.copied", "detail.case_drawer.copy_failed"); notifyActiveView() },
				func() { v.copyToClipboardKeys(ref, "detail.case_drawer.copied", "detail.case_drawer.copy_failed"); notifyActiveView() },
			)
		} else if len(fc.RuleChecks) == 0 && latestChecked == nil {
			capTxt(tr("detail.inspector.empty_hint"), c.FgSecondary, s.Pretty(true))
		}
	}).Key("detail-case-inspector-" + d.Task.TaskId)
}

func (v *viewState) detailProgress(d *core.RunTaskDetail) {
	tok, p, live := design.TokensOf(), d.Progress, !terminal(d.Task.State) && d.Task.State != "cancelling"
	g, in, c, ty := tok.Space.Rel, tok.Space.Inset, tok.Color, tok.Type
	if p == nil {
		detailWaitingProgressRow("detail-waiting-elapsed-"+d.Task.TaskId, live)
		progressBar(-1, tr("detail.progress_bar_label")).Style(s.Height(tok.Space.Scale.S2))
		return
	}
	est := core.EstimateRunTiming(d.Task, p, time.Now())
	baseLbl, val := l10n.TRf("dashboard.run.cases_progress", "done", p.Done, "total", progressTotal(p.Total)), progressValue(p.Done, p.Total)
	mH := ui.Current().ShapeText("100.0%", s.Of(s.FontSize(ty.Metric), s.FontWeight(700), s.FontFeatures("tnum")), 0).Height
	pCol, pW := tok.State.ForKind(pick(val >= 1, rptSS, rptSA)), tabularSampleWidth("100.0%", ty.Metric, 700)
	pSt, hdrTxt := scFont(ty.Metric, s.Bold, pCol, true), pick(emptyText(p.Phase) != "", stateLabel(emptyText(p.Phase))+" · "+baseLbl, baseLbl)
	pctRow := func() {
		ui.Row().Style(s.MinWidth(pW), s.Justify(s.End), rptNS).Children(func() { rptWhen(val >= 0, func() { ui.Textf("%.1f%%", val*100).Style(pSt, rpt1L) }) })
	}
	hWrap(g.Tight, rptDo(func() {
		balancedText(hdrTxt).Style(s.FontWeight(s.Bold), s.FontSize(ty.Section), s.FontFeatures("tnum"))
	}, func() { ui.Spacer(); pctRow() })).Key("detail-elapsed-" + d.Task.TaskId).Style(s.MinHeight(max(tok.Control.SM, float32(math.Ceil(float64(mH))))))
	progressBar(val, tr("detail.progress_bar_label")).Style(s.Height(tok.Space.Scale.S2))
	leadIcon := pick(live, func() { design.DotLoader(dots.PatternOrbit, 14, c.Active.Solid, "") }, func() { rptIcon(remixicon.Play, 13, c.FgTertiary) })
	curLbl := trf("detail.current_case", "case_id", reportText(emptyText(p.CurrentCaseId)))
	hWrap(g.Tight, rptDo(func() { rptBox(14, 14, leadIcon) }, func() { truncTextMiddle(curLbl, ty.Caption, 400, c.FgPrimary, true).Style(rptG1, rptMaxW) }, func() { detailOutcomeBadges(countCaseOutcomes(p.Cases), p.Total) })).Style(s.Padding(in.NestedY, 0))
	v.detailTimingAndSkipStrip(d, est, live)
	v.detailCasesTable(p, live)
}

func (v *viewState) detailCasesTable(p *core.RunProgress, live bool) {
	tok, rem, maxH := design.TokensOf(), currentTheme().Rem, float32(300)
	g, c := tok.Space.Rel, tok.Color
	vis, page, pages := paginateSlice(p.Cases, &v.casesTablePage, 50)
	pgS, prevT, nextT := trf("detail.table.page_status", "page", page+1, "totalPages", pages, "count", len(p.Cases)), tr("common.pagination.prev_cases"), tr("common.pagination.next_cases")
	collapseReveal("detail-cases-pagination", pages > 1, 0, func() { renderPagerBar(&v.casesTablePage, pages, pgS, prevT, nextT, tok.Control.MD) })
	cols := []ui.TableColumn{{Title: tr("common.col.case"), MinWidth: rem(14)}, {Title: tr("common.status"), MinWidth: rem(9.5)}, {Title: tr("common.col.category"), MinWidth: rem(11.5)}, {Title: tr("common.col.quality"), MinWidth: rem(7.5)}, numericColumnOf(ui.TableColumn{Title: tr("common.duration"), MinWidth: rem(6.5)}), {Title: tr("detail.col.error_category"), MinWidth: rem(12)}}
	selectableTable(&v.casesTable, func(i int) any { return vis[i].CaseId }, func(i int) string { return vis[i].CaseId })
	lbl, rowMinH, emptyH := tr("detail.cases_table_label"), max(tok.Control.LG-currentTheme().Space(3), captionLineHeight()+g.Atomic*2+2), min(ui.Current().Theme().Space(8)*2+1, maxH)
	nowAt := time.Now()
	insetTableBox("detail-cases-inset", true, func() {
		pageTable(&v.casesTable, lbl, cols, len(vis), func(row, col int) {
			it := vis[row]
			cat := pick(it.Category != nil, categoryLabelFor(emptyText(it.Category)), "")
			dur, hasDur := formatDurationMs(it.DurationMs), it.DurationMs != nil
			if !hasDur {
				if it.ElapsedMs != nil {
					dur, hasDur = formatCompactDurationMS(*it.ElapsedMs), true
				} else if el, ok := core.CaseElapsedMS(it, nowAt); ok {
					dur, hasDur = formatCompactDurationMS(el), true
				}
			}
			ec := localizeCaseErrorCategory(emptyText(it.ErrorCategory))
			[6]func(){
				func() { rptCell(it.CaseId, 0, s.Color{}, false, true, true, true, it.CaseId) },
				func() {
					isRun := live && (it.State == "running" || it.State == "starting")
					inlineBadge(stateLabelFor(design.ContextLocale(), it.State), caseStateKind(it.State), badgeOptions{Size: design.SizeSM, Style: pick(isRun, badgeDot, badgeSoft), Live: isRun})
				},
				func() {
					rptCell(cmp.Or(cat, "—"), 0, pick(cat != "", c.FgSecondary, c.FgTertiary), false, false, false, true, cat)
				},
				func() {
					ui.Row().Style(s.MinHeight(rowMinH), s.Align(s.Center)).Children(func() { rptQualityCell(it.QualityState, caseQualityFor(it), true) })
				},
				func() {
					rptCell(dur, 0, pick(hasDur, c.FgPrimary, c.FgTertiary), false, true, false, true, pick(hasDur, dur, ""))
				},
				func() {
					dFg := pick(ec != "", design.StateScale(rptSD).Fg, c.FgTertiary)
					fillRow(g.Atomic, rptDo(func() { rptCell(cmp.Or(ec, "—"), 0, dFg, false, false, true, true, ec).Style(rptG1) }, func() { rptIcon(remixicon.ChevronRight, 14, c.FgTertiary).Role(ui.RoleNone) }))
				},
			}[col]()
		}).Style(s.Height(pick(len(vis) == 0, emptyH, maxH))).Label(lbl)
	})
	rptOnRowSelect(&v.casesTable, len(vis), func(idx int) { v.detailCaseID = vis[idx].CaseId })
}

func (m *caseDetailModalState) scrollState(k string) *ui.ScrollState {
	if m == nil || k == "" {
		return ui.NewScrollState()
	}
	st := m.scrolls[k]
	rptWhen(st == nil, func() { st = ui.NewScrollState(); setMap(&m.scrolls, k, st) })
	return st
}
func caseModalIconButton(variant design.ButtonVariant, icon func() *ui.SVG, sz float32, label string, dis bool, onClick func()) ui.Element {
	return design.WithDisabledTooltip(label, func() ui.Element {
		t := design.TokensOf()
		var b ui.Element
		if variant == design.ButtonOutline {
			b = outlineIconButton(icon, "").Label(label).Disabled(dis)
		} else {
			c := t.Color
			icCol := pick(dis, c.FgTertiary, c.FgSecondary)
			b = tactileGhostIconButton(t.Control.SM, t.Radius.SM, label, "", func(el ui.Element) {
				remixicon.IconWithHover(icon, sz, icCol, pick(dis, icCol, c.FgPrimary), el)
			}).Disabled(dis)
		}
		rptWhen(onClick != nil, func() { b.OnClick(onClick) })
		return b
	})
}

func (v *viewState) caseDetailDrawer(modalKey string, open bool, item caseDetailItem, onClose func()) {
	t, sz, trd := design.TokensOf(), currentWindowSize(), func(k string) string { return tr("detail.case_drawer." + k) }
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	st := cmp.Or(pageWindowState(caseDetailModalStateKey{modalKey}, func() caseDetailModalState { return caseDetailModalState{} }), &caseDetailModalState{})
	rptWhen(st.openSig == nil, func() { st.openSig, st.lastSynced = ui.NewSignal(open).OwnedWrite(), open })
	st.gen, st.onClose, st.lastSynced = st.gen+1, onClose, open
	myGen := st.gen
	ui.OnCleanup(func() { rptWhen(st.gen == myGen, func() { st.onClose = nil }) })
	closeReset := rptDo(func() { st.lastSynced, st.controlsShown = false, false; clear(st.scrolls) }, func() { rptWhen(st.onClose != nil, st.onClose); v.notify() })
	rptWhen(!open, func() { st.controlsShown = false; clear(st.scrolls) })
	rptWhen(st.openSig.Peek() != open, func() { st.openSig.Set(open) })
	watchChanges(st.openSig.Get, func(n, _ bool) { rptWhen(n != st.lastSynced, func() { st.lastSynced = n; rptWhen(!n, closeReset) }) })
	winW, winH := pick(sz.Width > 0, sz.Width, float32(1120)), pick(sz.Height > 0, sz.Height, float32(800))
	hasP, hasR, showE := rptTrim(item.Prompt) != "", rptTrim(item.Response) != "" || item.IsLiveStreaming, item.ShowExpected && rptTrim(item.ExpectedAnswer) != ""
	modalW, maxH := pick(winW >= 860, min(float32(940), max(float32(720), winW-80)), min(float32(640), max(float32(360), winW-80))), min(float32(680), max(float32(340), winH-96))
	var respBuf *design.StreamBuffer
	rptWhen(open && (hasR || showE), func() { respBuf = v.syncCaseResponseBuffer(item) })
	ariaTitle, respLive, pIn, sIn := trd("title"), hasR || (respBuf != nil && respBuf.Streaming()), in.Page, in.Surface
	scrollPane := func(k string, b *design.StreamBuffer, fn func()) {
		sv := func() { ui.ScrollView().Key(k).Style(rptGrowBox).TrackScroll(st.scrollState(k)).Children(fn) }
		pick(k == "", fn, pick(b != nil, func() { renderStreamedScrollWrap(k, b, fn) }, sv))()
	}
	panes := [3]rptCasePane{
		{remixicon.FileText, c.FgTertiary, "prompt_title", "copy_prompt", item.Prompt, "case-prompt-scroll-", "", false, nil},
		{pick(item.HasQualityBadge && item.QualityKind == rptSD, remixicon.CircleAlert, remixicon.CircleCheck), semanticAccentColor(design.StateScale(pick(item.HasQualityBadge, item.QualityKind, rptSA))), "response_title", "copy_response", pick(respLive, item.Response, trd("response_empty")), "case-response-scroll-", item.Key, !respLive, pick(respLive, respBuf, (*design.StreamBuffer)(nil))},
		{remixicon.CircleCheck, semanticAccentColor(design.StateScale(rptSS)), "expected_title", "copy_expected", item.ExpectedAnswer, "case-expected-scroll-", "", false, nil},
	}
	pane := func(idx int, sc bool, extra ...s.Attr) {
		p, sKey, bg := panes[idx], pick(sc, panes[idx].scPfx+item.Key, ""), pick(idx != 1, c.Sunken, pick(!sc, c.Surface, s.Color{}))
		pS, pE, pB := pick(!sc || idx == 0, pIn, sIn), pick(sc && idx == 0, sIn, pIn), pick(sc, sIn, pIn)
		ui.Column().Style(append(rptPushIf([]s.Attr{rptM0, s.MinHeight(0)}, bg != (s.Color{}), s.Background(bg)), extra...)...).Children(func() {
			dis, cp := p.muted || rptTrim(p.body) == "" || (p.buf != nil && p.buf.Streaming()), func() {
				v.copyToClipboardKeys(p.body, "detail.case_drawer.copied", "detail.case_drawer.copy_failed")
				notifyActiveView()
			}
			hdr := rptDo(func() { truncText(trd(p.title), ty.Caption, 700, c.FgSecondary, false).Style(rptG1) }, func() { caseModalIconButton(design.ButtonGhost, remixicon.Copy, 14, trd(p.copyK), dis, cp) })
			hRow(g.Tight, hdr).Style(s.PaddingTop(sIn), s.PaddingBottom(in.NestedX), s.PaddingStart(pS), s.PaddingEnd(pE))
			scrollPane(sKey, p.buf, func() {
				col, fg, fnt, wait := ui.Column().Style(rptWFill, s.PaddingStart(pS), s.PaddingEnd(pE), s.PaddingBottom(pB)), pick(p.muted, c.FgTertiary, c.FgPrimary), ui.Font{Family: geistFontFamily, Size: ty.Body, Lang: uiLang()}, tr("chat.wait.thinking")
				rptWhen(p.buf != nil, func() { col.Busy(p.buf.Streaming() || !p.buf.Settled()) })
				sK := "case-resp-" + cmp.Or(p.sKey, sKey)
				col.Children(pick(p.buf == nil, func() { ui.Text(p.body).Style(s.FontSize(ty.Body), s.TextColor(fg)).Selectable() }, func() { renderStreamedBodyWithWait(sK, p.buf, fnt, c.FgPrimary, wait) }))
			})
		})
	}
	studioDialogSig(st.openSig, design.DialogOptions{Key: "case-detail-modal" + pick(modalKey != "", "-"+modalKey, ""), Label: ariaTitle, Inset: pIn}, modalW, func(panel ui.Element) {
		panel.Key(modalKey).Style(s.Width(modalW), s.Height(maxH), s.Padding(0), s.Gap(0), s.Overflow(s.Clip))
		rptWhen(item.OnPrev != nil, func() { panel.OverlayShortcut(ui.Alt, ui.KeyLeft, func() { item.OnPrev(); v.notify() }) })
		rptWhen(item.OnNext != nil, func() { panel.OverlayShortcut(ui.Alt, ui.KeyRight, func() { item.OnNext(); v.notify() }) })
		anim, rowH, qKind := !st.controlsShown, badgeRowMinHeight(), pick(item.HasQualityBadge, item.QualityKind, rptSN)
		st.controlsShown = true
		meta := func(ic func() *ui.SVG, txt string, fn func(string) ui.Element) {
			row := rptDo(func() { rptIcon(ic, 12, c.FgTertiary).Role(ui.RoleNone) }, func() { fn(txt).Style(rpt1L) })
			rptWhen(txt != "" && txt != "—", func() { hCenter(g.Atomic, row) })
		}
		nav := func(ic func() *ui.SVG, k string, fn func()) {
			caseModalIconButton(design.ButtonOutline, ic, 13, trd(k), fn == nil, rptFn(fn != nil, func() { fn(); notifyActiveView() }))
		}
		ttl := cmp.Or(item.CaseID, ariaTitle)
		topRow := rptDo(func() { truncTextMiddle(ttl, ty.CardTitle, 700, c.FgPrimary, true).Style(rptMaxW).Selectable() }, rptFn(item.StateLabel != "", func() {
			inlineBadge(item.StateLabel, item.StateKind, badgeOptions{Size: design.SizeSM, Style: pick(item.IsLiveStreaming, badgeDot, badgeSoft), Live: item.IsLiveStreaming})
		}), rptFn(item.QualityText != "" && (item.HasQualityBadge || item.QualityText != "—"), func() { rptSoft(item.QualityText, qKind) }))
		metaRow := rptDo(func() { meta(remixicon.Layers, item.Category, secondaryCaption) }, func() { meta(remixicon.Clock, item.DurationText, captionNum) }, rptFn(item.ErrorCategory != "", func() { rptSoft(item.ErrorCategory, rptSD) }))
		fillRow(g.Group, func() {
			vGrow(g.Tight, rptDo(func() { hWrap(g.Tight, topRow).Style(s.MinHeight(rowH)) }, func() { hWrap(g.Group, metaRow).Style(s.MinHeight(rowH)) }))
			ctl := ui.Row().Style(rptNS, s.Align(s.Center), s.Gap(g.Tight))
			rptWhen(anim, func() { design.PreviewControlsEntrance(ctl) })
			design.TooltipGroup(ctl, rptDo(rptFn(item.Total > 1, func() {
				cntW, cntS := tabularSampleWidth(rptFmt("%d / %d", item.Total, item.Total), ty.Caption, 400), rptFmt("%d / %d", item.Index+1, item.Total)
				hCenter(g.Tight, rptDo(func() { nav(remixicon.ArrowLeft, "prev_case", item.OnPrev) }, func() { ui.Box().Style(s.MinWidth(cntW), rptCenter).Children(func() { rptCap(cntS) }) }, func() { nav(remixicon.ArrowRight, "next_case", item.OnNext) }))
				ui.Box().Style(s.Width(1), s.Height(t.Space.Scale.S4), rptNS, s.Background(c.BorderSubtle))
			}), func() {
				caseModalIconButton(design.ButtonGhost, remixicon.X, 15, tr("common.close"), false, func() { rptWhen(st.openSig.Peek(), func() { st.openSig.Set(false) }); closeReset() })
			}))
		}).Style(rptNS, s.Padding(sIn, pIn), s.Background(c.Elevated))
		cardDivider().Style(rptNS)
		missMsg := trd(pick(item.IsReport, "prompt_unavailable", "prompt_missing"))
		miss := func(b, pd s.Attr) {
			ui.Column().Style(b, pd).Children(func() { infoBanner(missMsg) })
		}
		if !hasP && !hasR && !showE && len(item.RuleChecks) == 0 {
			miss(rptGrowBox, s.Padding(pIn))
			return
		}
		if len(item.RuleChecks) > 0 {
			ui.Box().Style(rptWFill, rptNS, s.Padding(sIn, pIn), s.Background(c.Surface)).Children(func() {
				renderRuleChecksPanel("drawer-rules-"+item.Key, item.RuleChecks, false)
			})
			cardDivider().Style(rptNS)
		}
		if hasP && (hasR || showE) && winW >= 860 {
			if showE {
				// Side-by-side 2-column Output vs Reference Answer diff below Prompt on wide screens.
				promptH := max(float32(104), min(float32(180), maxH*0.28))
				ui.Column().Style(rptGrowBox, s.Gap(0)).Children(func() {
					pane(0, true, rptWFill, s.MaxHeight(promptH), s.Shrink(0))
					cardDivider().Style(rptNS)
					ui.Row().Style(rptGrowBox, s.Align(s.Stretch), s.Gap(0)).Children(func() {
						pane(1, true, s.Grow(1), s.Basis(0), s.Height(s.Fill))
						cardVerticalDivider()
						pane(2, true, s.Grow(1), s.Basis(0), s.Height(s.Fill))
					})
				})
				return
			}
			row := ui.Row().Style(rptGrowBox, s.Align(s.Stretch), s.Gap(0))
			rCol, rA := rptDo(func() { pane(1, true, rptWFill, rptG1) }), []s.Attr{s.Grow(58), rptM0, s.Height(s.Fill), s.MinHeight(0), s.Background(c.Surface)}
			row.Children(rptDo(func() { pane(0, true, s.Grow(42), s.Height(s.Fill)); cardVerticalDivider() }, func() { ui.Column().Style(rA...).Children(rCol) }))
			return
		}
		body := rptDo(pick(hasP, func() { pane(0, false, rptWFill, s.MinHeight(124)) }, func() { miss(rptWFill, s.Padding(sIn, pIn)) }), rptFn(hasR || showE, func() { rptDiv(hasP); pane(1, false, rptWFill, s.MinHeight(124)) }), rptFn(showE, func() { cardDivider(); pane(2, false, rptWFill, s.MinHeight(104)) }))
		scrollPane("case-single-scroll-"+item.Key, respBuf, func() { vStack(0, body) })
	})
}

func rptShowCase(v *viewState, key string, open bool, it caseDetailItem, q *string, idx, total int, sel func(int), onClose func()) {
	rptWhen(open, func() {
		qRaw := emptyText(q)
		it.QualityKind, it.HasQualityBadge = reportQualityBadgeKind(q)
		it.ShowExpected, it.Index, it.Total, it.OnPrev, it.OnNext = qRaw == "fail" || qRaw == "failed", idx, total, rptFn(idx > 0, func() { sel(idx - 1) }), rptFn(idx+1 < total, func() { sel(idx + 1) })
	})
	v.caseDetailDrawer(key, open, it, onClose)
}
func (v *viewState) detailCaseDrawer(d *core.RunTaskDetail) {
	open, idx, item, q, cases := v.detailCaseID != "" && d != nil && d.Progress != nil, -1, caseDetailItem{}, (*string)(nil), []core.CaseProgress(nil)
	if open {
		cases = d.Progress.Cases
		if idx = slices.IndexFunc(cases, func(c core.CaseProgress) bool { return c.CaseId == v.detailCaseID }); idx < 0 {
			open, v.detailCaseID = false, ""
		} else {
			c := cases[idx]
			v.casesTable.selectedKey, q = c.CaseId, c.QualityState
			item = caseDetailItem{Key: rptFmt("detail-%s-%s", d.Task.TaskId, c.CaseId), CaseID: c.CaseId, Category: pick(emptyText(c.Category) != "", categoryLabelFor(emptyText(c.Category)), ""), StateLabel: stateLabel(c.State), StateKind: caseStateKind(c.State), QualityText: caseQualityFor(c), DurationText: pick(c.DurationMs != nil, formatDurationMs(c.DurationMs), pick(c.ElapsedMs != nil, formatCompactDurationMS(rptPtr(c.ElapsedMs)), "")), ErrorCategory: localizeCaseErrorCategory(emptyText(c.ErrorCategory)), Prompt: emptyText(c.Prompt), Response: emptyText(c.Response), ExpectedAnswer: emptyText(c.ReferenceAnswer), RuleChecks: c.RuleChecks, IsLiveStreaming: d.Task.State != "" && !terminal(d.Task.State) && (c.State == "running" || c.State == "starting")}
		}
	}
	rptShowCase(v, "detail-case-drawer", open, item, q, idx, len(cases), func(n int) {
		v.detailCaseID, v.casesTable.selectedKey, v.casesTablePage = cases[n].CaseId, cases[n].CaseId, n/50
	}, func() { v.detailCaseID = "" })
}
func (v *viewState) reportCaseDrawer(rep *reportViewState, run core.ReportRun) {
	open, idx, item, q := rep != nil && rep.detailCaseOpen && rep.detailCaseIndex >= 0 && rep.detailCaseIndex < len(run.Requests), -1, caseDetailItem{}, (*string)(nil)
	if open {
		idx = rep.detailCaseIndex
		req := run.Requests[idx]
		rep.requests.selectedKey, q = idx, req.Quality
		item = caseDetailItem{Key: rptFmt("report-%s-%d-%s", run.Source.RunID, idx, req.CaseID), CaseID: reportText(req.CaseID), Category: reportText(categoryLabelFor(req.CategoryLabel)), StateLabel: reportText(stateLabel(req.State)), StateKind: caseStateKind(req.State), QualityText: reportQualityFor(req.Quality), DurationText: pick(req.LatencyMS != nil, reportScaled(req.LatencyMS, 1000, "s"), ""), Prompt: emptyText(req.Prompt), Response: emptyText(req.Response), ExpectedAnswer: emptyText(req.ReferenceAnswer), RuleChecks: v.ruleChecksForRequest(rep, run, req), IsReport: true}
	}
	rptShowCase(v, "report-case-drawer", open, item, q, idx, len(run.Requests), func(n int) {
		rep.detailCaseIndex, rep.requests.selectedKey, rep.requestsPage = n, n, n/reportRequestPageSize
	}, func() { rptWhen(rep != nil, func() { rep.detailCaseOpen, rep.detailCaseIndex = false, -1 }) })
}
