package pages

import (
	"context"
	"inferyard/studio/internal/design"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type pendingProcessCloseState struct {
	open    bool
	name    string
	detail  string
	targets []platforms.ProcessCloseTarget
}

func (s *viewState) requestCloseInterferenceProcess(item interferenceProcessItem, detail string) {
	if !item.Closable || len(item.Targets) == 0 || s.busy || s.remoteView() {
		return
	}
	s.libraryHwExpanded = false
	s.pendingProcessClose = pendingProcessCloseState{
		open:    true,
		name:    item.Name,
		detail:  strings.TrimSpace(detail),
		targets: slices.Clone(item.Targets),
	}
}

func (s *viewState) processCloseDialog() {
	d := s.pendingProcessClose
	title := trf("device.interference.close.dialog_title", "name", d.name)
	msg := trf("device.interference.close.dialog_message_plain", "name", d.name)
	if d.detail != "" {
		msg = trf("device.interference.close.dialog_message", "name", d.name, "detail", d.detail)
	}
	alertDialogScaffold(&s.pendingProcessClose.open, alertDialogSpec{
		Key:         "process-interference-close-dialog",
		Title:       title,
		WidthSpaces: 120,
		Body: func() {
			prettyText(msg).Style(style.TextColor(design.TokensOf().Color.FgSecondary))
		},
		Actions: func() {
			button(tr("common.cancel")).OnClick(func() {
				s.pendingProcessClose = pendingProcessCloseState{}
				s.notify()
			})
			dangerButton(tr("device.interference.close.confirm")).Disabled(s.busy).OnClick(func() {
				s.confirmCloseInterferenceProcess()
				s.notify()
			})
		},
	})
}

func (s *viewState) confirmCloseInterferenceProcess() {
	d := s.pendingProcessClose
	if !d.open || len(d.targets) == 0 || s.busy || s.remoteView() {
		return
	}
	closeFn := s.closeInterferenceProcessFn
	if closeFn == nil {
		if s.service == nil {
			return
		}
		closeFn = s.service.CloseInterferenceProcess
	}
	req := platforms.ProcessCloseRequest{
		Name:    d.name,
		Targets: slices.Clone(d.targets),
	}
	s.pendingProcessClose = pendingProcessCloseState{}

	if s.win == nil && s.updateWindow == nil {
		res, apiErr := closeFn(s.ctx, req)
		s.applyProcessCloseOutcome(req.Name, res, apiErr)
		return
	}

	s.workAs("close-interference-process", func() (string, *core.ApiError) {
		ctx := s.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		res, apiErr := closeFn(ctx, req)
		s.updateView(func() {
			s.applyProcessCloseOutcome(req.Name, res, apiErr)
		})
		return "", nil
	})
}

func (s *viewState) applyProcessCloseOutcome(name string, res platforms.ProcessCloseResult, apiErr *core.ApiError) {
	toastID := "interference-close-" + strings.ToLower(strings.TrimSpace(name))
	if apiErr != nil || len(res.SkippedReasons) > 0 {
		s.enqueueErrorToast(l10n.TRf("device.interference.close.toast_blocked", "name", name))
		return
	}
	switch res.Status {
	case "closed", "already_exited":
		s.enqueueStatusToast(l10n.TRf("device.interference.close.toast_closed", "name", name))
	case "requested":
		s.enqueueSimpleToast(toastID, toastKindWarning, l10n.TRf("device.interference.close.toast_requested", "name", name), 5*time.Second)
	default:
		s.enqueueErrorToast(l10n.TRf("device.interference.close.toast_blocked", "name", name))
	}
}
