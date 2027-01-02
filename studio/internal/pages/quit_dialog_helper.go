package pages

import (
	sy "github.com/egoist/mygo/style"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) minimizeToTrayFromQuitDialog() {
	s.quitDialog.open, s.quitDialog.quitApp, s.quitDialog.appQuitting = false, false, false
	if s.minimizeToTrayNow != nil {
		if err := s.minimizeToTrayNow(); err != nil {
			s.trayUnavailable = true
			s.enqueueErrorToast(l10n.TR("settings.tray.unavailable"))
		}
		return
	}
	if s.win != nil {
		s.win.Hide()
	}
}

func (s *viewState) renderQuitServiceConfirmDialog() {
	setIf(&s.quitDialog.quitApp, !s.quitDialog.open, false)
	qBody := func() {
		act := s.localStandaloneServices()
		prettyText(pick(len(act) == 1, func() string { return trf("services.quit_dialog.message", "model", s.serviceModelTitle(act[0])) }, func() string { return trf("services.quit_dialog.message_multi", "count", max(1, len(act))) })()).Style(sy.TextColor(design.TokensOf().Color.FgSecondary))
		callIf(s.anyClientUsesGateway(), func() {
			prettyText(tr("services.clients.quit_hint")).Key("quit-clients-hint").Style(sy.TextColor(design.TokensOf().Color.FgSecondary))
		})
	}
	qActs := func() {
		svcLblBtn(true, button, "common.cancel", false, s.act(func() { s.quitDialog.open, s.quitDialog.quitApp, s.quitDialog.appQuitting = false, false, false }))
		callIf(!s.trayUnavailable, func() {
			svcLblBtn(true, outlineButton, "services.quit_dialog.minimize_to_tray", false, s.act(s.minimizeToTrayFromQuitDialog))
		})
		svcLblBtn(true, dangerButton, "services.quit_dialog.stop_all_and_quit", false, s.act(func() { s.confirmQuitWithServicePolicy(false) }))
		svcLblBtn(true, primaryButton, "services.quit_dialog.keep_and_quit", false, s.act(func() { s.confirmQuitWithServicePolicy(true) }))
	}
	alertDialogScaffold(&s.quitDialog.open, alertDialogSpec{Key: "quit-service-confirm-dialog", Title: tr("services.quit_dialog.title"), WidthSpaces: 135, Body: qBody, Actions: qActs})
}
