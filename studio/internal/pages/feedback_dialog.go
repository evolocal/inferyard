package pages

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/community"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderFeedbackDialog(c *ui.Context) {
	st := &s.feedbackDialog
	open := st.open
	dialogOpen := open
	title := tr(c, "feedback.dialog.title")
	c.Key("feedback-dialog")
	studioDialog(c, &dialogOpen, components.DialogOptions{
		Label:                title,
		DisableBackdropClose: st.submitting,
		DisableEscapeClose:   st.submitting,
	}, func(panel ui.Element) {
		if !st.open {
			return
		}
		auth := s.ensureCommunityAuthLoaded()
		signedIn := auth.Authenticated && auth.UserID != "" && strings.TrimSpace(auth.GitHubLogin) != ""
		if st.problem == "feedback.error.auth" && st.authStamp != s.community.authStamp {
			st.problem = ""
		}
		panel.Width(c.Theme().Space(135)).MaxWidthPercent(92).Children(func() {
			design.DialogScrollScaffold(c, "feedback-dialog-scroll",
				func() { renderFeedbackDialogHeader(c, st, auth, signedIn, title) },
				func() { s.renderFeedbackDialogBody(c, st, auth, signedIn) },
				func() { s.renderFeedbackDialogFooter(c, st, auth, signedIn, &dialogOpen) },
			)
		})
	})
	if open && !dialogOpen && !st.submitting {
		s.closeFeedbackDialog()
	}
}

func renderFeedbackDialogHeader(c *ui.Context, st *feedbackDialogState, auth community.AuthStatus, signedIn bool, title string) {
	t := tokens(c)
	hRow(c, t.Space.Rel.Tight, func() {
		heading(c, title, 2).Grow(1).MinWidth(0)
		if signedIn && st.result.TicketID == 0 {
			secondaryCaption(c, "@"+auth.GitHubLogin).Shrink(0).SingleLine()
		}
	})
}

func (s *viewState) renderFeedbackDialogBody(c *ui.Context, st *feedbackDialogState, auth community.AuthStatus, signedIn bool) {
	t := tokens(c)
	if st.result.TicketID > 0 {
		renderFeedbackReceiptBody(c, st)
		return
	}
	if !signedIn {
		vStack(c, t.Space.Rel.Group, func() {
			prettyText(c, tr(c, "feedback.auth.prompt")).FontSize(t.Type.Body).TextColor(t.Color.FgSecondary)
			hRow(c, t.Space.Rel.Tight, func() {
				lbl := tr(c, pick(s.community.signingIn, "settings.community.signing_in", "settings.community.sign_in"))
				btn := primaryActionButton(c, lbl, s.community.signingIn).Disabled(s.community.signingIn)
				if !s.community.signingIn && btn.Clicked() {
					s.startCommunityGitHubSignIn(c)
				}
			})
		})
		return
	}
	s.renderFeedbackFormBody(c, st)
}

func renderFeedbackReceiptBody(c *ui.Context, st *feedbackDialogState) {
	t := tokens(c)
	vStack(c, t.Space.Rel.Group, func() {
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			components.Icon(c, remixicon.CircleCheck).Size(18, 18).TextColor(stateScale(c, stateSuccess).Fg).Shrink(0)
			ui.Text(c, tr(c, "feedback.receipt.title")).FontSize(t.Type.CardTitle).FontWeight(600).TextColor(t.Color.FgPrimary)
			smBadge(c, fmt.Sprintf("#%d", st.result.TicketID), stateSuccess, badgeSoft)
		})
		prettyText(c, trf(c, "feedback.receipt.summary", "id", st.result.TicketID)).
			FontSize(t.Type.Body).TextColor(t.Color.FgSecondary)
	})
}

func (s *viewState) renderFeedbackFormBody(c *ui.Context, st *feedbackDialogState) {
	t := tokens(c)
	vStack(c, t.Space.Rel.Group, func() {
		renderFeedbackCategoryField(c, st)
		renderFeedbackTitleField(c, st)
		renderFeedbackDescriptionField(c, st)
		renderFeedbackDiagnosticsSection(c, st)
		s.renderFeedbackProblemBanner(c, st)
	})
}

func renderFeedbackCategoryField(c *ui.Context, st *feedbackDialogState) {
	t := tokens(c)
	vStack(c, t.Space.Rel.Atomic, func() {
		secondaryCaption(c, tr(c, "feedback.category.label")).FontWeight(600).SingleLine()
		segmentedControl(c, tr(c, "feedback.category.label"), &st.category, []components.NativeSelectOption[string]{
			{Value: community.FeedbackCategoryBug, Label: tr(c, "feedback.category.bug"), Disabled: st.submitting},
			{Value: community.FeedbackCategoryFeature, Label: tr(c, "feedback.category.feature"), Disabled: st.submitting},
			{Value: community.FeedbackCategoryModelRequest, Label: tr(c, "feedback.category.model_request"), Disabled: st.submitting},
			{Value: community.FeedbackCategoryOther, Label: tr(c, "feedback.category.other"), Disabled: st.submitting},
		})
	})
}

func renderFeedbackTitleField(c *ui.Context, st *feedbackDialogState) {
	t := tokens(c)
	titleRunes := utf8.RuneCountInString(strings.TrimSpace(st.title))
	vStack(c, t.Space.Rel.Atomic, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			secondaryCaption(c, tr(c, "feedback.field.title")).FontWeight(600).Grow(1).SingleLine()
			counter := captionNum(c, fmt.Sprintf("%d / %d", titleRunes, community.MaxFeedbackTitleRunes)).Shrink(0)
			if titleRunes > community.MaxFeedbackTitleRunes {
				counter.TextColor(stateScale(c, stateDanger).Fg)
			}
		})
		studioTextBox(c.Key("feedback-title-input"), &st.title).
			FillWidth().
			Placeholder(tr(c, "feedback.field.title_placeholder")).
			Label(tr(c, "feedback.field.title")).
			Disabled(st.submitting)
	})
}

func renderFeedbackDescriptionField(c *ui.Context, st *feedbackDialogState) {
	t := tokens(c)
	descRunes := utf8.RuneCountInString(strings.TrimSpace(st.description))
	vStack(c, t.Space.Rel.Atomic, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			secondaryCaption(c, tr(c, "feedback.field.description")).FontWeight(600).Grow(1).SingleLine()
			counter := captionNum(c, fmt.Sprintf("%d / %d", descRunes, community.MaxFeedbackDescriptionRunes)).Shrink(0)
			if descRunes > community.MaxFeedbackDescriptionRunes {
				counter.TextColor(stateScale(c, stateDanger).Fg)
			}
		})
		studioTextBox(c.Key("feedback-description-input"), &st.description, components.TextBoxOptions{
			Multiline: true,
		}).FillWidth().MinHeight(96).MaxHeight(180).
			Placeholder(tr(c, "feedback.field.description_placeholder")).
			Label(tr(c, "feedback.field.description")).
			Disabled(st.submitting)
	})
}

func renderFeedbackDiagnosticsSection(c *ui.Context, st *feedbackDialogState) {
	t := tokens(c)
	vStack(c, t.Space.Rel.Tight, func() {
		components.Checkbox(c.Key("feedback-include-diagnostics"), &st.includeDiagnostics, tr(c, "feedback.field.include_diagnostics")).
			Disabled(st.submitting)
		if !st.includeDiagnostics || st.diagnostics == nil {
			return
		}
		previewJSON := st.diagnosticsJSON
		if len(st.description) > 16*1024 {
			previewJSON = formatFeedbackDiagnosticsJSON(st.buildPayload().Diagnostics)
		}
		if previewJSON != "" {
			foldKeyedWith(c, "feedback-diag-preview", tr(c, "feedback.preview.toggle"), true, false, func() {
				diagnosticLogBlock(c, "feedback-diag-json", "", previewJSON, false)
			})
		}
	})
}

func (s *viewState) renderFeedbackProblemBanner(c *ui.Context, st *feedbackDialogState) {
	if st.problem == "feedback.error.auth" {
		noticeBanner(c, noticeBannerOptions{
			Key:          "feedback-auth-error",
			Kind:         stateDanger,
			Size:         bannerCompact,
			Message:      tr(c, st.problem),
			NoTransition: true,
			Actions: func() {
				lbl := tr(c, pick(s.community.signingIn, "settings.community.signing_in", "feedback.action.sign_in_again"))
				btn := secondaryActionButton(c, lbl, s.community.signingIn).Disabled(s.community.signingIn)
				if !s.community.signingIn && btn.Clicked() {
					s.startCommunityGitHubSignIn(c)
				}
			},
		})
	} else if st.problem != "" {
		compactNotice(c, stateDanger, tr(c, st.problem))
	}
}

func (s *viewState) renderFeedbackDialogFooter(c *ui.Context, st *feedbackDialogState, auth community.AuthStatus, signedIn bool, dialogOpen *bool) {
	if st.result.TicketID > 0 {
		if outlineButton(c, tr(c, "common.close")).Clicked() {
			*dialogOpen = false
		}
		if primaryButton(c, tr(c, "feedback.receipt.open_space")).Clicked() {
			ticketID := st.result.TicketID
			*dialogOpen = false
			s.openMySpace(spaceTabFeedback, ticketID)
		}
		return
	}
	if !signedIn {
		if outlineButton(c, tr(c, "common.close")).Clicked() {
			*dialogOpen = false
		}
		return
	}
	if outlineButton(c, tr(c, "common.cancel")).Disabled(st.submitting).Clicked() && !st.submitting {
		*dialogOpen = false
	}
	canSubmit := st.canSubmit(signedIn)
	lbl := tr(c, pick(st.submitting, "feedback.action.submitting", "feedback.action.submit"))
	if primaryActionButton(c, lbl, st.submitting).Disabled(!canSubmit).Clicked() && canSubmit {
		s.submitFeedbackDialog(auth)
	}
}
