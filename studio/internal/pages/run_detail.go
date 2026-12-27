package pages

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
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
		Key, CaseID, Category, StateLabel, QualityText, DurationText, ErrorCategory, Prompt, Reasoning, Response, ExpectedAnswer string
		ReasoningChars                                                                                                           int
		StartedAt                                                                                                                *string
		StateKind, QualityKind                                                                                                   design.StateKind
		HasQualityBadge, ShowExpected, IsReport, IsLiveStreaming                                                                 bool
		Index, Total                                                                                                             int
		RuleChecks                                                                                                               []core.RuleCheck
		OnPrev, OnNext                                                                                                           func()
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
	rptWhen(tip != "", func() {
		pick(tip != txt, func() { design.Tooltip(el, tip) }, func() { design.TooltipIfTruncated(el, txt, tip, pick(sz > 0, sz, design.TokensOf().Type.Body), bold) })()
	})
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
func (v *viewState) detailRunPathRow(key, raw string) {
	collapseReveal(key, raw != "", 0, func() {
		renderCompactPathChip(key+"-chip", tr("dashboard.history.run_path_label"), raw, 2, func() {
			v.copyToClipboardKeys(raw, "common.copied", "common.copy_failed")
		})
	})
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
	dotB := func() { scLine(lbl, rm, 500, scale.Fg, true) }
	opt := destructiveOption{kind: destructiveCancelRun, id: t.TaskId, label: tr("common.confirm.cancel_run.label"), confirmLabel: tr("common.confirm.cancel_run.confirm"), prompt: cancelRunPrompt(whole), disabled: (v.remoteView() && !v.activeNodeOnline()) || (v.busy && v.task.stage == "") || terminal(t.State) || t.State == "cancelling"}
	pillA := []s.Attr{s.AlignSelf(s.Center), s.Justify(s.Center), s.Padding(in.ControlY, in.ControlCompact), s.Radius(tok.Radius.SM), s.Background(pick(hc, c.Surface, scale.SubtleBg)), s.BorderWidth(1), s.BorderColor(pick(hc, scale.Border, scale.Border.Alpha(.65)))}
	midCol := rptDo(func() {
		hWrapCenter(g.Tight, rptDo(func() { heading(benchmarkTaskTitle(t), 2) }, func() { hShrink(g.Atomic, dotB).Style(pillA...).Label(lbl) }))
	}, func() { rptCell(t.TaskId, ty.Caption, c.FgSecondary, false, true, true, true, t.TaskId) })
	hdr := rptDo(func() { rptBox(20, 20, badgeIcon) }, func() { ui.Column().Style(rptG1, s.MinWidth(180), s.Gap(g.Atomic)).Children(midCol) }, func() {
		pick(whole, v.dangerIconDestructiveDialog, v.dangerIconDestructiveAction)(remixicon.Square, opt, onCancel)
	})
	cardColumn(g.Group, rptDo(func() { hWrap(g.Group, hdr) }, func() { v.detailRunPathRow("detail-run-path-"+t.TaskId, emptyText(t.RunPath)) }, func() {
		collapseReveal("detail-task-error-"+t.TaskId, t.Error != nil, 0, func() { errorView(t.Error) })
	})).Key("detail-task-card")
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
				pill := rptDo(func() { rptIcon(remixicon.Clock, 12, c.FgSecondary) }, elTxt)
				hCenter(g.Atomic, pill).Style(s.MinWidth(ew+12+g.Atomic), s.Justify(s.End))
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
	hasP, hasResp := rptTrim(item.Prompt) != "", rptTrim(item.Response) != ""
	hasThink := rptTrim(item.Reasoning) != "" || item.ReasoningChars > 0
	isLiveThinking := item.IsLiveStreaming && !hasResp && hasThink
	hasR, showE := hasResp || hasThink || item.IsLiveStreaming, item.ShowExpected && rptTrim(item.ExpectedAnswer) != ""
	modalW, maxH := pick(winW >= 860, min(float32(940), max(float32(720), winW-80)), min(float32(640), max(float32(360), winW-80))), min(float32(680), max(float32(340), winH-96))
	var respBuf, thinkBuf *design.StreamBuffer
	rptWhen(open && !item.IsReport && hasThink, func() {
		thinkBuf = v.streams.Sync("case-think-"+item.Key, item.Reasoning, isLiveThinking)
	})
	rptWhen(open && (hasR || showE) && !isLiveThinking, func() { respBuf = v.syncCaseResponseBuffer(item) })
	ariaTitle, respLive, pIn, sIn := trd("title"), hasResp || item.IsLiveStreaming || (respBuf != nil && respBuf.Streaming()), in.Page, in.Surface
	scrollPane := func(k string, b *design.StreamBuffer, fn func()) {
		sv := func() { ui.ScrollView().Key(k).Style(rptGrowBox).TrackScroll(st.scrollState(k)).Children(fn) }
		pick(k == "", fn, pick(b != nil, func() { renderStreamedScrollWrap(k, b, fn) }, sv))()
	}
	pane1Buf := pick(isLiveThinking, thinkBuf, pick(respLive, respBuf, (*design.StreamBuffer)(nil)))
	panes := [3]rptCasePane{
		{remixicon.FileText, c.FgTertiary, "prompt_title", "copy_prompt", item.Prompt, "case-prompt-scroll-", "", false, nil},
		{pick(item.HasQualityBadge && item.QualityKind == rptSD, remixicon.CircleAlert, remixicon.CircleCheck), semanticAccentColor(design.StateScale(pick(item.HasQualityBadge, item.QualityKind, rptSA))), "response_title", "copy_response", pick(respLive, item.Response, trd("response_empty")), "case-response-scroll-", item.Key, !respLive, pane1Buf},
		{remixicon.CircleCheck, semanticAccentColor(design.StateScale(rptSS)), "expected_title", "copy_expected", item.ExpectedAnswer, "case-expected-scroll-", "", false, nil},
	}
	pane := func(idx int, sc bool, pS, pE float32, extra ...s.Attr) {
		p, sKey, bg := panes[idx], pick(sc, panes[idx].scPfx+item.Key, ""), pick(idx != 1, c.Sunken, pick(!sc, c.Surface, s.Color{}))
		pB := pick(sc, sIn, pIn)
		ui.Column().Style(append(rptPushIf([]s.Attr{rptM0, s.MinHeight(0)}, bg != (s.Color{}), s.Background(bg)), extra...)...).Children(func() {
			dis, cp := p.muted || rptTrim(p.body) == "" || (p.buf != nil && p.buf.Streaming()), func() {
				v.copyToClipboardKeys(p.body, "detail.case_drawer.copied", "detail.case_drawer.copy_failed")
				notifyActiveView()
			}
			hdr := rptDo(func() { truncText(trd(p.title), ty.Caption, 700, c.FgSecondary, false).Style(rptG1) }, func() { caseModalIconButton(design.ButtonGhost, remixicon.Copy, 14, trd(p.copyK), dis, cp) })
			hRow(g.Tight, hdr).Style(s.PaddingTop(sIn), s.PaddingBottom(in.NestedX), s.PaddingStart(pS), s.PaddingEnd(pE))
			scrollPane(sKey, p.buf, func() {
				col, fg, fnt, wait := ui.Column().Style(rptWFill, s.Gap(g.Tight), s.PaddingStart(pS), s.PaddingEnd(pE), s.PaddingBottom(pB)), pick(p.muted, c.FgTertiary, c.FgPrimary), ui.Font{Family: geistFontFamily, Size: ty.Body, Lang: uiLang()}, tr("chat.wait.thinking")
				rptWhen(p.buf != nil, func() { col.Busy(p.buf.Streaming() || !p.buf.Settled()) })
				sK := "case-resp-" + cmp.Or(p.sKey, sKey)
				col.Children(func() {
					if idx == 1 && hasThink {
						v.renderCaseReasoningBlock("drawer-think-"+item.Key, item.Reasoning, item.ReasoningChars, item.StartedAt, isLiveThinking, isLiveThinking || !hasResp, thinkBuf, 0)
						if isLiveThinking {
							return
						}
					}
					rBuf := pick(idx == 1, pick(respLive, respBuf, (*design.StreamBuffer)(nil)), p.buf)
					pick(rBuf == nil, func() { ui.Text(p.body).Style(s.FontSize(ty.Body), s.TextColor(fg)).Selectable() }, func() { renderStreamedBodyWithWait(sK, rBuf, fnt, c.FgPrimary, wait) })()
				})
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
		metaRow := rptDo(func() { meta(remixicon.Layers, item.Category, secondaryCaption) }, func() {
			if item.IsLiveStreaming && item.StartedAt != nil && rptTrim(*item.StartedAt) != "" {
				if dSig, dInit := liveElapsedSignal(safeCurrentContext(), *item.StartedAt, func(d time.Duration) string { return formatCompactDurationMS(d.Milliseconds()) }, nil); dSig != nil {
					hCenter(g.Atomic, rptDo(func() { rptIcon(remixicon.Clock, 12, c.FgTertiary).Role(ui.RoleNone) }, func() { captionNumSignal(dSig).Style(rpt1L) }))
					return
				} else if dInit != "" {
					meta(remixicon.Clock, dInit, captionNum)
					return
				}
			}
			meta(remixicon.Clock, item.DurationText, captionNum)
		}, rptFn(item.ErrorCategory != "", func() { rptSoft(item.ErrorCategory, rptSD) }))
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
				promptH := max(float32(104), min(float32(180), maxH*0.28))
				ui.Column().Style(rptGrowBox, s.Gap(0)).Children(func() {
					pane(0, true, pIn, pIn, rptWFill, s.MaxHeight(promptH), s.Shrink(0))
					cardDivider().Style(rptNS)
					ui.Row().Style(rptGrowBox, s.Align(s.Stretch), s.Gap(0)).Children(func() {
						pane(1, true, pIn, sIn, s.Grow(1), s.Basis(0), s.Height(s.Fill), s.Background(c.Surface))
						cardVerticalDivider()
						pane(2, true, sIn, pIn, s.Grow(1), s.Basis(0), s.Height(s.Fill))
					})
				})
				return
			}
			row := ui.Row().Style(rptGrowBox, s.Align(s.Stretch), s.Gap(0))
			rCol, rA := rptDo(func() { pane(1, true, sIn, pIn, rptWFill, rptG1) }), []s.Attr{s.Grow(58), s.Basis(0), rptM0, s.Height(s.Fill), s.MinHeight(0), s.Background(c.Surface)}
			row.Children(rptDo(func() { pane(0, true, pIn, sIn, s.Grow(42), s.Basis(0), s.Height(s.Fill)); cardVerticalDivider() }, func() { ui.Column().Style(rA...).Children(rCol) }))
			return
		}
		body := rptDo(pick(hasP, func() { pane(0, false, pIn, pIn, rptWFill, s.MinHeight(124)) }, func() { miss(rptWFill, s.Padding(sIn, pIn)) }), rptFn(hasR || showE, func() { rptDiv(hasP); pane(1, false, pIn, pIn, rptWFill, s.MinHeight(124)) }), rptFn(showE, func() { cardDivider(); pane(2, false, pIn, pIn, rptWFill, s.MinHeight(104)) }))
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
			reasonTxt := emptyText(c.ReasoningResponse)
			item = caseDetailItem{Key: rptFmt("detail-%s-%s", d.Task.TaskId, c.CaseId), CaseID: c.CaseId, Category: pick(emptyText(c.Category) != "", categoryLabelFor(emptyText(c.Category)), ""), StateLabel: stateLabel(c.State), StateKind: caseStateKind(c.State), QualityText: caseQualityFor(c), DurationText: pick(c.DurationMs != nil, formatDurationMs(c.DurationMs), pick(c.ElapsedMs != nil, formatCompactDurationMS(rptPtr(c.ElapsedMs)), "")), ErrorCategory: localizeCaseErrorCategory(emptyText(c.ErrorCategory)), Prompt: emptyText(c.Prompt), Reasoning: reasonTxt, ReasoningChars: max(c.ReasoningChars, utf8.RuneCountInString(reasonTxt)), StartedAt: c.StartedAt, Response: emptyText(c.Response), ExpectedAnswer: emptyText(c.ReferenceAnswer), RuleChecks: c.RuleChecks, IsLiveStreaming: d.Task.State != "" && !terminal(d.Task.State) && (c.State == "running" || c.State == "starting")}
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
