package pages

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) closeResumeDialog() {
	s.resumeSource, s.resumeDiscardConfirm, s.endpoint, s.pid = nil, false, "", ""
}

func (s *viewState) resumeDialog() {
	closeOrConfirm := func(keepOpen func()) {
		if strings.TrimSpace(s.endpoint) != "" || strings.TrimSpace(s.pid) != "" {
			s.resumeDiscardConfirm = true
			emitIf(keepOpen != nil, keepOpen)
		} else {
			s.closeResumeDialog()
		}
	}
	openSig := ui.NewSignal(s.resumeSource != nil)
	ui.Watch(openSig.Get, func(cur, prev bool) {
		emitIf(prev && !cur && s.resumeSource != nil, func() { closeOrConfirm(func() { openSig.Set(true) }); s.notify() })
	})
	studioDialogSig(openSig, design.DialogOptions{Key: "resume-dialog", Label: tr("dashboard.resume.dialog_label"), DisableBackdropClose: s.resumeDiscardConfirm, DisableEscapeClose: s.resumeDiscardConfirm}, currentTheme().Space(115), func(panel ui.Element) {
		if s.resumeSource == nil {
			return
		}
		t := design.TokensOf()
		panel.Key("resume-dialog").Style(style.MaxWidth(style.Percent(90)))
		design.DialogScrollScaffold("resume-dialog-scroll",
			func() { heading(trf("dashboard.resume.heading", "id", s.resumeSource.RunId), 2) },
			func() {
				p := s.resumeSource.Path
				tipTrunc(ui.Text(p).Style(singleMin0, style.TextColor(t.Color.FgSecondary)).TruncateMiddle().Selectable(), p, t.Type.Body, false)
				prettyText(tr("dashboard.resume.managed_default_desc")).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
				hasCustom := strings.TrimSpace(s.endpoint) != "" || strings.TrimSpace(s.pid) != ""
				design.FoldKeyedWith("resume-advanced-attach-"+s.resumeSource.RunId, tr("dashboard.resume.advanced_attach_fold"), true, hasCustom, func() {
					vStack(t.Space.Rel.Tight, func() {
						ee, pe := resumeErrors(s.endpoint, s.pid)
						monoField(tr("dashboard.resume.endpoint_label"), tr("dashboard.resume.endpoint_desc"), "", ee, &s.endpoint)
						monoField(tr("dashboard.resume.pid_label"), tr("dashboard.resume.pid_desc"), "", pe, &s.pid)
					})
				})
			},
			func() {
				outlineButton(tr("dashboard.resume.close_button")).OnClick(s.withNotify(func() { closeOrConfirm(nil) }))
				primaryActionButton(tr("dashboard.resume.confirm_button"), s.actionBusy("resume-run")).Disabled(s.busy || s.denied[s.resumeSource.Path]).OnClick(s.withNotify(s.resume))
			},
		)
	})
	confirmAlertDialog(&s.resumeDiscardConfirm, tr("dashboard.resume.discard_label"), tr("dashboard.resume.discard_title"), tr("dashboard.resume.discard_message"), tr("dashboard.resume.discard_confirm"), tr("dashboard.resume.discard_cancel"), false, s.withNotify(s.closeResumeDialog))
}

func (s *viewState) resume() {
	if ee, pe := resumeErrors(s.endpoint, s.pid); ee != "" || pe != "" {
		s.submissionFailed(&core.ApiError{Code: "invalid_request", Message: cmp.Or(pe, ee)})
		return
	}
	req := core.ResumeRunRequest{FromRun: s.resumeSource.Path}
	if ep, pid := strings.TrimSpace(s.endpoint), strings.TrimSpace(s.pid); pid != "" {
		v, _ := strconv.ParseInt(pid, 10, 64)
		req.EndpointUrl, req.ServerPid = &ep, &v
	}
	s.workAs("resume-run", func() (string, *core.ApiError) {
		task, e := s.service.Resume(req)
		s.updateViewIfActive(func() {
			if e != nil {
				emitIf(e.Details["reason"] == "not_resumable", func() { s.denied[req.FromRun] = true })
				return
			}
			s.closeResumeDialog()
			emitIf(s.task.stage == "done", func() { s.task.stage = "" })
			s.selected = "benchmarks"
			s.selectTask(task.TaskId)
		})
		return l10n.TR("dashboard.toast.resume_queued"), e
	})
}
