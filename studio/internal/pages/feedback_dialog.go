package pages

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderFeedbackDialog() {
	st := &s.feedbackDialog
	if st.capturingWindow {
		return
	}
	if st.open {
		s.ensureCommunityAuthLoaded()
	}
	title := tr("feedback.dialog.title")
	openSig := bindSignal(&st.open, true, func(cur bool) {
		if !cur && !st.submitting {
			s.closeFeedbackDialog()
		}
	})
	blockDismiss := st.submitting || s.imageLightbox.open
	studioDialogSig(openSig, design.DialogOptions{
		Key:                  "feedback-dialog",
		Label:                title,
		DisableBackdropClose: blockDismiss,
		DisableEscapeClose:   blockDismiss,
	}, currentTheme().Space(135), func(panel ui.Element) {
		if !st.open {
			return
		}
		auth := s.ensureCommunityAuthLoaded()
		signedIn := auth.Authenticated && auth.UserID != "" && strings.TrimSpace(auth.GitHubLogin) != ""
		if st.problem == "feedback.error.auth" && st.authStamp != s.community.authStamp {
			st.problem = ""
		}
		panel.Key("feedback-dialog").Style(style.MaxWidth(style.Percent(92)))
		canAttach := signedIn && st.result.TicketID == 0 && !st.submitting && !st.capturingWindow && !s.imageLightbox.open
		s.bindFeedbackDropHandlers(panel, canAttach)
		titleSig := bindSignal(&st.title, false)
		descSig := bindSignal(&st.description, false)
		design.DialogScrollScaffold("feedback-dialog-scroll",
			func() { renderFeedbackDialogHeader(st, auth, signedIn, title) },
			func() { s.renderFeedbackDialogBody(st, auth, signedIn, titleSig, descSig) },
			func() { s.renderFeedbackDialogFooter(st, auth, signedIn, openSig, titleSig, descSig) },
		)
	})
}

func renderFeedbackDialogHeader(st *feedbackDialogState, auth community.AuthStatus, signedIn bool, title string) {
	t := design.TokensOf()
	hRow(t.Space.Rel.Tight, func() {
		heading(title, 2).Style(style.Grow(1), style.MinWidth(0))
		if signedIn && st.result.TicketID == 0 {
			secondaryCaption("@"+auth.GitHubLogin).Style(style.NoShrink(true), style.SingleLine(true))
		}
	})
}

func (s *viewState) renderFeedbackDialogBody(st *feedbackDialogState, auth community.AuthStatus, signedIn bool, titleSig, descSig *ui.Signal[string]) {
	t := design.TokensOf()
	if st.result.TicketID > 0 {
		renderFeedbackReceiptBody(st)
		return
	}
	if !signedIn {
		vStack(t.Space.Rel.Group, func() {
			prettyText(tr("feedback.auth.prompt")).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
			hRow(t.Space.Rel.Tight, func() {
				lbl := tr(pick(s.community.signingIn, "settings.community.signing_in", "settings.community.sign_in"))
				primaryActionButton(lbl, s.community.signingIn).Disabled(s.community.signingIn).OnClick(func() {
					if !s.community.signingIn {
						s.startCommunityGitHubSignIn()
						s.notify()
					}
				})
			})
		})
		return
	}
	s.renderFeedbackFormBody(st, titleSig, descSig)
}

func renderFeedbackReceiptBody(st *feedbackDialogState) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Group, func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			design.Icon(remixicon.CircleCheck).Style(style.Width(18), style.Height(18), style.NoShrink(true), style.TextColor(design.StateScale(design.StateSuccess).Fg)).Role(ui.RoleNone)
			ui.Text(tr("feedback.receipt.title")).Style(style.FontSize(t.Type.CardTitle), style.FontWeight(600), style.TextColor(t.Color.FgPrimary))
			smBadge(fmt.Sprintf("#%d", st.result.TicketID), design.StateSuccess, badgeSoft)
		})
		prettyText(trf("feedback.receipt.summary", "id", st.result.TicketID)).
			Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
	})
}

func (s *viewState) renderFeedbackFormBody(st *feedbackDialogState, titleSig, descSig *ui.Signal[string]) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Group, func() {
		renderFeedbackCategoryField(st)
		s.renderFeedbackTitleField(st, titleSig)
		s.renderFeedbackDescriptionField(st, descSig)
		s.renderFeedbackAttachmentsSection(st)
		renderFeedbackDiagnosticsSection(st, descSig)
		s.renderFeedbackProblemBanner(st)
	})
}

func renderFeedbackCategoryField(st *feedbackDialogState) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Atomic, func() {
		secondaryCaption(tr("feedback.category.label")).Style(style.FontWeight(600), style.SingleLine(true))
		segmentedControl(tr("feedback.category.label"), &st.category, []design.NativeSelectOption[string]{
			{Value: community.FeedbackCategoryBug, Label: tr("feedback.category.bug"), Disabled: st.submitting},
			{Value: community.FeedbackCategoryFeature, Label: tr("feedback.category.feature"), Disabled: st.submitting},
			{Value: community.FeedbackCategoryModelRequest, Label: tr("feedback.category.model_request"), Disabled: st.submitting},
			{Value: community.FeedbackCategoryOther, Label: tr("feedback.category.other"), Disabled: st.submitting},
		})
	})
}

func renderFeedbackRuneCounter(sig *ui.Signal[string], maxRunes int) {
	t := design.TokensOf()
	normalFg := t.Color.FgSecondary
	dangerFg := design.StateScale(design.StateDanger).Fg
	ui.Text(func() string {
		return fmt.Sprintf("%d / %d", utf8.RuneCountInString(strings.TrimSpace(sig.Get())), maxRunes)
	}).Style(
		style.FontSize(t.Type.Caption),
		style.FontFeatures("tnum"),
		style.NoShrink(true),
		style.TextColor(func() style.Color {
			if utf8.RuneCountInString(strings.TrimSpace(sig.Get())) > maxRunes {
				return dangerFg
			}
			return normalFg
		}),
	)
}

func (s *viewState) renderFeedbackTitleField(st *feedbackDialogState, titleSig *ui.Signal[string]) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Tight, func() {
			secondaryCaption(tr("feedback.field.title")).Style(style.FontWeight(600), style.Grow(1), style.SingleLine(true))
			renderFeedbackRuneCounter(titleSig, community.MaxFeedbackTitleRunes)
		})
		studioTextBox(&st.title, design.TextBoxOptions{
			Placeholder: tr("feedback.field.title_placeholder"),
			OnPaste:     s.handleFeedbackTextPaste,
		}).Key("feedback-title").
			Style(style.Width(style.Fill)).
			Label(tr("feedback.field.title")).
			Disabled(st.submitting)
	})
}

func (s *viewState) renderFeedbackDescriptionField(st *feedbackDialogState, descSig *ui.Signal[string]) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Tight, func() {
			secondaryCaption(tr("feedback.field.description")).Style(style.FontWeight(600), style.Grow(1), style.SingleLine(true))
			renderFeedbackRuneCounter(descSig, community.MaxFeedbackDescriptionRunes)
		})
		studioTextBox(&st.description, design.TextBoxOptions{
			Multiline:   true,
			Placeholder: tr("feedback.field.description_placeholder"),
			OnPaste:     s.handleFeedbackTextPaste,
		}).Key("feedback-description").
			Style(style.Width(style.Fill), style.MinHeight(96), style.MaxHeight(180)).
			Label(tr("feedback.field.description")).
			Disabled(st.submitting)
	})
}

func renderFeedbackDiagnosticsSection(st *feedbackDialogState, descSig *ui.Signal[string]) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Tight, func() {
		studioCheckbox(&st.includeDiagnostics, tr("feedback.field.include_diagnostics")).
			Key("feedback-include-diagnostics").
			Disabled(st.submitting)
		activeDiag, basePreviewJSON, _ := st.activeDiagnostics()
		if !st.includeDiagnostics || activeDiag == nil {
			return
		}
		ui.DynamicOn(func() int {
			n := len(descSig.Get())
			if n <= 16*1024 {
				return 0
			}
			return n
		}, func(overLen int) {
			previewJSON := basePreviewJSON
			if overLen > 0 {
				st.description = descSig.Peek()
				previewJSON = formatFeedbackDiagnosticsJSON(st.buildPayload().Diagnostics)
			}
			if previewJSON != "" {
				design.FoldKeyedWith("feedback-diag-preview", tr("feedback.preview.toggle"), true, false, func() {
					diagnosticLogBlock("feedback-diag-json", "", previewJSON, false)
				})
			}
		})
	})
}

func (s *viewState) renderFeedbackProblemBanner(st *feedbackDialogState) {
	if st.problem == "feedback.error.auth" {
		noticeBanner(noticeBannerOptions{
			Key:          "feedback-auth-error",
			Kind:         design.StateDanger,
			Size:         bannerCompact,
			Message:      tr(st.problem),
			NoTransition: true,
			Actions: func() {
				lbl := tr(pick(s.community.signingIn, "settings.community.signing_in", "feedback.action.sign_in_again"))
				secondaryActionButton(lbl, s.community.signingIn).Disabled(s.community.signingIn).OnClick(func() {
					if !s.community.signingIn {
						s.startCommunityGitHubSignIn()
						s.notify()
					}
				})
			},
		})
	} else if st.problem != "" {
		compactNotice(design.StateDanger, tr(st.problem))
	}
}

func (s *viewState) renderFeedbackDialogFooter(st *feedbackDialogState, auth community.AuthStatus, signedIn bool, openSig *ui.Signal[bool], titleSig, descSig *ui.Signal[string]) {
	closeDialog := func() {
		openSig.Set(false)
		s.closeFeedbackDialog()
		s.notify()
	}
	if st.result.TicketID > 0 {
		outlineButton(tr("common.close")).OnClick(closeDialog)
		primaryButton(tr("feedback.receipt.open_space")).OnClick(func() {
			ticketID := st.result.TicketID
			openSig.Set(false)
			s.closeFeedbackDialog()
			s.openMySpace(spaceTabFeedback, ticketID)
			s.notify()
		})
		return
	}
	if !signedIn {
		outlineButton(tr("common.close")).OnClick(closeDialog)
		return
	}
	outlineButton(tr("common.cancel")).Disabled(st.submitting).OnClick(func() {
		if !st.submitting {
			closeDialog()
		}
	})
	lbl := tr(pick(st.submitting, "feedback.action.submitting", "feedback.action.submit"))
	ui.DynamicOn(func() bool {
		return st.canSubmitWith(signedIn, titleSig.Get(), descSig.Get())
	}, func(canSubmit bool) {
		primaryActionButton(lbl, st.submitting).Disabled(!canSubmit).OnClick(func() {
			st.title = titleSig.Peek()
			st.description = descSig.Peek()
			if st.canSubmit(signedIn) {
				s.submitFeedbackDialog(auth)
				s.notify()
			}
		})
	})
}
