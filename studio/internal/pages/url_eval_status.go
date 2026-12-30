package pages

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type urlEvalStatusState struct {
	jobs              map[string]core.URLEvalJob
	toastedAutoAdjust map[string]bool
	notifiedFailed    map[string]bool
	dismissedLocal    map[string]bool
}

func (s *viewState) handleURLEvalStateEvent(ev core.Event) {
	p, ok := decodeEventData[struct {
		TaskID    string           `json:"task_id"`
		Dismissed bool             `json:"dismissed"`
		Job       *core.URLEvalJob `json:"job"`
	}](ev.Data)
	if !ok {
		return
	}
	st := &s.urlEvalStatus
	if p.Dismissed {
		tid := trim(p.TaskID)
		if tid == "" {
			for k, j := range st.jobs {
				if j.Stage == "done" || j.Stage == "failed" || j.Stage == "cancelled" {
					delete(st.jobs, k)
					s.dismissNotificationByKey("url_eval:failed:" + k)
				}
			}
			return
		}
		delete(st.jobs, tid)
		setMap(&st.dismissedLocal, tid, true)
		s.dismissNotificationByKey("url_eval:failed:" + tid)
		return
	}
	if p.Job == nil || trim(p.Job.TaskID) == "" {
		return
	}
	s.recordURLEvalJobState(*p.Job)
}

func (s *viewState) recordURLEvalJobState(job core.URLEvalJob) {
	tid := trim(job.TaskID)
	if tid == "" {
		return
	}
	st := &s.urlEvalStatus
	setMap(&st.jobs, tid, job)
	delete(st.dismissedLocal, tid)
	if job.AutoAdjustedContext > 0 && (job.Stage == "starting_service" || job.Stage == "done") && !st.toastedAutoAdjust[tid] {
		setMap(&st.toastedAutoAdjust, tid, true)
		s.enqueueStatusToast(l10n.TRf("downloads.url_eval.toast.auto_adjusted_context", "context", formatContextTokens(int64(job.AutoAdjustedContext))))
	}
	if job.Stage == "failed" && !st.notifiedFailed[tid] && !s.urlEvalJobsInlineVisible() {
		setMap(&st.notifiedFailed, tid, true)
		jCopy := job
		body := urlEvalJobErrorText(job)
		if job.Mode == "run" && trim(job.Model) != "" {
			s.pushActionNotification(
				"url_eval:failed:"+tid,
				l10n.TR("downloads.url_eval.notif.failed_title"),
				body,
				design.StateDanger,
				true,
				l10n.TR("downloads.url_eval.action.adjust_params_start"),
				func() { s.openURLEvalJobServiceParams(jCopy) },
			)
		} else {
			s.pushActionNotification(
				"url_eval:failed:"+tid,
				l10n.TR("downloads.url_eval.notif.failed_title"),
				body,
				design.StateDanger,
				true,
				l10n.TR("notif.action.view_details"),
				func() { s.navigateTo("models", "") },
			)
		}
	}
}

func (s *viewState) visibleURLEvalJobs(nodeFilter string, failedOnly bool) []core.URLEvalJob {
	merged := map[string]core.URLEvalJob{}
	for id, job := range s.urlEvalStatus.jobs {
		merged[id] = job
	}
	if s.service != nil {
		for _, job := range s.service.URLEvalJobs() {
			if s.urlEvalStatus.dismissedLocal[job.TaskID] {
				continue
			}
			if cur, exists := merged[job.TaskID]; !exists || job.UpdatedAt >= cur.UpdatedAt {
				merged[job.TaskID] = job
			}
		}
	}
	wantNode := ""
	if trim(nodeFilter) != "" {
		wantNode = core.CanonicalNodeID(nodeFilter)
	}
	out := make([]core.URLEvalJob, 0, len(merged))
	for _, job := range merged {
		if job.Stage == "cancelled" {
			continue
		}
		if failedOnly && job.Stage != "failed" {
			continue
		}
		if wantNode != "" && core.CanonicalNodeID(job.NodeID) != wantNode {
			continue
		}
		out = append(out, job)
	}
	slices.SortFunc(out, func(a, b core.URLEvalJob) int {
		if c := strings.Compare(b.UpdatedAt, a.UpdatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.TaskID, b.TaskID)
	})
	return out
}

func (s *viewState) dismissURLEvalJob(taskID string) {
	tid := trim(taskID)
	if tid == "" {
		return
	}
	if s.service != nil {
		s.service.DismissURLEvalJob(tid)
	}
	delete(s.urlEvalStatus.jobs, tid)
	setMap(&s.urlEvalStatus.dismissedLocal, tid, true)
	s.dismissNotificationByKey("url_eval:failed:" + tid)
}

func (s *viewState) openURLEvalJobServiceParams(job core.URLEvalJob) {
	if s.downloadsUI != nil {
		s.downloadsUI.urlEvalDrawer.open = false
	}
	targetNode := core.CanonicalNodeID(job.NodeID)
	if targetNode != s.activeNodeID() {
		if targetNode == core.LocalNodeID {
			s.switchToLocalNode()
		} else {
			s.selectViewNode(targetNode)
		}
	}
	modelName := trim(job.Model)
	m, ok := s.findModelAsset(modelName)
	if !ok && trim(job.OutDir) != "" {
		cleanDir := cleanMatchPath(job.OutDir)
		for _, cand := range s.activeRegistry().Models {
			if cleanMatchPath(cand.Path) == cleanDir {
				m, ok = cand, true
				break
			}
		}
	}
	if !ok {
		m = core.ModelAsset{Name: modelName, Path: trim(job.OutDir), Available: true}
	}
	s.openServiceParamsDrawerForModelEngine(m, trim(job.Engine))
}

func urlEvalJobStageLabel(job core.URLEvalJob) (string, design.StateKind, bool) {
	switch job.Stage {
	case "downloading":
		return tr("downloads.url_eval.stage.downloading"), design.StateActive, true
	case "installing_engine":
		return tr("downloads.url_eval.stage.installing_engine"), design.StateActive, true
	case "starting_service":
		return tr("downloads.url_eval.stage.starting_service"), design.StateActive, true
	case "starting_benchmark":
		return tr("downloads.url_eval.stage.starting_benchmark"), design.StateActive, true
	case "done":
		key := pick(job.Mode == "run", "downloads.url_eval.stage.done_run", "downloads.url_eval.stage.done_eval")
		return tr(key), design.StateSuccess, false
	case "failed":
		return tr("downloads.url_eval.stage.failed"), design.StateDanger, false
	default:
		return job.Stage, design.StateNeutral, false
	}
}

func urlEvalJobStageTrail(job core.URLEvalJob) string {
	lastStep := pick(job.Mode == "run", tr("downloads.url_eval.stage.starting_service"), tr("downloads.url_eval.stage.starting_benchmark"))
	return tr("downloads.url_eval.stage.downloading") + " → " + tr("downloads.url_eval.stage.installing_engine") + " → " + lastStep
}

func urlEvalJobErrorText(job core.URLEvalJob) string {
	if job.Error == nil {
		return tr("downloads.url_eval.stage.failed")
	}
	if strings.Contains(strings.ToLower(stringDetail(job.Error.Details, "detail")), "no compatible engine") {
		return tr("downloads.url_eval.err.engine_missing")
	}
	if msg := trim(job.Error.Message); msg != "" {
		return msg
	}
	if h := trim(resolveErrorHeadlineText(job.Error)); h != "" {
		return h
	}
	return human(job.Error.Code)
}

func (s *viewState) renderURLEvalJobItem(job core.URLEvalJob, compact bool) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	stLbl, stKind, isLive := urlEvalJobStageLabel(job)
	sc := design.StateScale(stKind)
	title := cmp.Or(trim(job.Model), trim(job.TaskID))
	canAdjust := job.Stage == "failed" && job.Mode == "run" && trim(job.Model) != ""
	canDismiss := job.Stage == "failed" || job.Stage == "done"
	jCopy := job

	box := ui.Column().Key("url-eval-job-"+job.TaskID).Style(
		fillMin0, sy.Gap(g.Atomic), sy.Padding(in.NestedY, in.NestedX), sy.Radius(t.Radius.Control),
	)
	if job.Stage == "failed" {
		hcBorderOr(box, t.Radius.Control, sc.Solid, sc.SubtleBg, sc.Border)
	} else {
		box.Style(sy.Background(c.Sunken), border1(c.BorderSubtle))
	}
	box.Children(func() {
		hWrapCenter(g.Tight, func() {
			emitIf(isLive, func() {
				design.DotLoader(dots.PatternOrbit, 12, t.Color.Active.Solid, "")
			})
			emitIf(job.Stage == "failed", func() {
				svgGlyph(remixicon.CircleAlert, 14, semanticAccentColor(sc))
			})
			emitIf(job.Stage == "done", func() {
				svgGlyph(remixicon.CircleCheck, 14, semanticAccentColor(sc))
			})
			txtOf(title, ty.Caption, c.FgPrimary, sy.FontWeight(600), growMin0, sy.SingleLine(true)).TruncateMiddle()
			smBadge(stLbl, stKind, badgeSoft)
			emitIf(job.AutoAdjustedContext > 0, func() {
				smBadge(trf("downloads.url_eval.badge.auto_adjusted_context", "context", formatContextTokens(int64(job.AutoAdjustedContext))), design.StateInfo, badgeSoft)
			})
			emitIf(canAdjust, func() {
				sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.SlidersHorizontal, tr("downloads.url_eval.action.adjust_params_start")).
					Key("url-eval-job-adjust-" + job.TaskID).
					OnClick(s.act(func() { s.openURLEvalJobServiceParams(jCopy) }))
			})
			emitIf(canDismiss, func() {
				cardGhostIconButton(remixicon.X, tr("dashboard.feedback.close")).
					Key("url-eval-job-dismiss-" + job.TaskID).
					OnClick(s.act(func() { s.dismissURLEvalJob(jCopy.TaskID) }))
			})
		}).Style(fillMin0)
		emitIf(isLive && !compact, func() {
			mutedCaption(urlEvalJobStageTrail(job))
		})
		emitIf(job.Stage == "failed", func() {
			capTxt(urlEvalJobErrorText(job), sc.Fg, sy.Pretty(true))
		})
	})
}

func (s *viewState) renderURLEvalJobsCard(nodeFilter string, compact bool) {
	jobs := s.visibleURLEvalJobs(nodeFilter, false)
	if len(jobs) == 0 {
		return
	}
	t := design.TokensOf()
	key := pick(compact, "url-eval-jobs-inline-"+core.CanonicalNodeID(nodeFilter), "url-eval-jobs-card-"+core.CanonicalNodeID(nodeFilter))
	if compact {
		keyCol(key, t.Space.Rel.Atomic, func() {
			for _, job := range jobs {
				s.renderURLEvalJobItem(job, true)
			}
		})
		return
	}
	cardColumn(t.Space.Rel.Tight, func() {
		hRow(t.Space.Rel.Atomic, func() {
			txtOf(tr("downloads.url_eval.status.heading"), t.Type.Section, t.Color.FgPrimary, sy.FontWeight(sy.Bold))
			smBadge(strconv.Itoa(len(jobs)), design.StateNeutral, badgeSoft)
		})
		vStack(t.Space.Rel.Atomic, func() {
			for _, job := range jobs {
				s.renderURLEvalJobItem(job, false)
			}
		})
	}).Key(key)
}

func (s *viewState) urlEvalJobsInlineVisible() bool {
	page := canonicalPageID(s.selected)
	return page == "models" || (page == "benchmarks" && !s.benchFlowOpen && s.detailID == "" && s.benchmarksTab == benchmarksTabTasks)
}

func (s *viewState) renderGlobalURLEvalFailureBanner() {
	if s.urlEvalJobsInlineVisible() {
		return
	}
	failed := s.visibleURLEvalJobs(s.activeNodeID(), true)
	collapseReveal("feedback-url-eval-failures", len(failed) > 0, design.TokensOf().Space.Rel.Atomic, func() {
		vStack(design.TokensOf().Space.Rel.Atomic, func() {
			for _, job := range failed {
				s.renderURLEvalJobItem(job, true)
			}
		})
	})
}
