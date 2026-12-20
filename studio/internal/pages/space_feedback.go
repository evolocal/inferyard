package pages

import (
	"bytes"
	"encoding/json"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderSpaceFeedbackList(sp *spaceUIState) {
	t := design.TokensOf()
	ui.Row().Key("space-feedback-toolbar").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		tertiaryCaption(trf("community.space.feedback.count", "count", len(sp.tickets))).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true))
		leadingIconButton(design.ButtonSecondary, remixicon.MessageSquare, tr("community.space.feedback.new")).Key("space-feedback-new").OnClick(func() {
			s.openFeedbackDialogGeneral()
			s.notify()
		})
	})
	if sp.ticketActionErr != "" {
		compactNotice(design.StateDanger, trf("community.space.action_failed", "error", sp.ticketActionErr))
	}
	if len(sp.tickets) == 0 {
		emptyState(emptyStateOptions{
			Icon:        remixicon.MessageSquare,
			Title:       tr("community.space.feedback.empty_title"),
			Description: tr("community.space.feedback.empty_desc"),
			Surface:     emptyCard,
			Action: func() {
				primaryButton(tr("community.space.feedback.new")).OnClick(func() {
					s.openFeedbackDialogGeneral()
					s.notify()
				})
			},
		})
		return
	}

	design.ApplyMaterial(ui.Column().Key("space-feedback-list").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip)), design.MaterialCard).Children(func() {
		for i, ticket := range sp.tickets {
			if i > 0 {
				cardDivider()
			}
			s.renderMyFeedbackRow(sp, ticket, i)
		}
	})
}

func (s *viewState) renderMyFeedbackRow(sp *spaceUIState, ticket community.MyFeedbackTicket, ticketIdx int) {
	c := ui.Current()
	t := design.TokensOf()
	cardKey := fmt.Sprintf("my-fb-%d", ticket.ID)
	highlighted := sp.highlightTicketID != 0 && sp.highlightTicketID == ticket.ID
	busy := sp.busyTicketID == ticket.ID

	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight),
		style.Padding(t.Card.PaddingY, t.Card.PaddingX),
	}
	if highlighted {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection))
	}
	box := ui.Column().Key(cardKey).Style(rowAttrs...)

	box.Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			captionNum(fmt.Sprintf("#%d", ticket.ID)).Style(style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
			ui.Text(ticket.Title).Style(style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(160))
			smBadge(feedbackCategoryLabel(ticket.Category), design.StateNeutral, badgeSoft)
			stLbl, stKind := feedbackStatusBadge(ticket.Status)
			smBadge(stLbl, stKind, badgeSoft)
		})

		metaParts := make([]string, 0, 5)
		if ticket.Source != "" {
			metaParts = append(metaParts, ticket.Source)
		}
		if ticket.AppVersion != "" {
			metaParts = append(metaParts, "v"+strings.TrimPrefix(ticket.AppVersion, "v"))
		}
		if ticket.OSPlatform != "" {
			metaParts = append(metaParts, ticket.OSPlatform)
		}
		if ticket.HardwareLabel != "" {
			metaParts = append(metaParts, ticket.HardwareLabel)
		}
		if ticket.ErrorCode != "" {
			metaParts = append(metaParts, ticket.ErrorCode)
		}
		if ticket.CreatedAt != "" {
			metaParts = append(metaParts, formatShortISODate(ticket.CreatedAt))
		}
		if len(metaParts) > 0 {
			tertiaryCaption(strings.Join(metaParts, " · ")).Style(style.MinWidth(0))
		}

		if strings.TrimSpace(ticket.Description) != "" {
			prettyText(strings.TrimSpace(ticket.Description)).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		}

		if len(ticket.Attachments) > 0 {
			autoLoad := ticketIdx < spaceAttachmentAutoLoadTicketLimit ||
				(sp.highlightTicketID != 0 && sp.highlightTicketID == ticket.ID) ||
				(sp.loadedAttachments != nil && sp.loadedAttachments[ticket.ID])
			if autoLoad {
				s.renderSpaceFeedbackAttachments(sp, cardKey, ticket.Attachments)
			} else {
				lbl := trf("community.space.feedback.show_attachments", "count", len(ticket.Attachments))
				if len(ticket.Attachments) == 1 {
					lbl = tr("community.space.feedback.show_attachment_one")
				}
				inlineButton(design.ButtonSecondary, lbl).Key(cardKey + "-attachments-load").Style(style.AlignSelf(style.Start)).OnClick(func() {
					markSpaceTicketAttachmentsLoaded(sp, ticket.ID)
					s.notify()
				})
			}
		}

		if strings.TrimSpace(ticket.AdminReply) != "" {
			sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
				hCenter(t.Space.Rel.Atomic, func() {
					ui.Text(tr("community.space.feedback.admin_reply")).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
					if ticket.AdminRepliedBy != "" {
						tertiaryCaption("@" + ticket.AdminRepliedBy).Style(style.SingleLine(true))
					}
					if ticket.AdminRepliedAt != "" {
						tertiaryCaption("· " + formatShortISODate(ticket.AdminRepliedAt)).Style(style.SingleLine(true))
					}
				})
				prettyText(strings.TrimSpace(ticket.AdminReply)).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary))
			}).Key(cardKey + "-admin-reply")
		}

		if diagText := formatPrettyJSON(ticket.Diagnostics); diagText != "" {
			if sp.expandedDiag == nil {
				sp.expandedDiag = map[int64]bool{}
			}
			expanded := sp.expandedDiag[ticket.ID]
			lbl := tr(pick(expanded, "community.space.feedback.hide_diag", "community.space.feedback.show_diag"))
			inlineButton(design.ButtonGhost, lbl).Key(cardKey + "-diag-toggle").OnClick(func() {
				sp.expandedDiag[ticket.ID] = !expanded
				s.notify()
			})
			if expanded {
				diagnosticLogBlock(cardKey+"-diag-body", "", diagText, false)
			}
		}

		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			if strings.TrimSpace(ticket.GitHubIssueURL) != "" {
				issueLbl := tr("community.space.feedback.github_issue")
				if ticket.GitHubIssueNumber != nil && *ticket.GitHubIssueNumber > 0 {
					issueLbl = fmt.Sprintf("%s #%d", issueLbl, *ticket.GitHubIssueNumber)
				}
				trailingIconButton(design.ButtonGhost, issueLbl, remixicon.ExternalLink).Key(cardKey + "-github-issue").OnClick(func() {
					c.OpenURLThen(ticket.GitHubIssueURL, nil)
				})
			}
			ui.Spacer()
			if ticket.Status != "closed" {
				inlineButton(design.ButtonSecondary, tr("community.space.feedback.close")).Key(cardKey + "-close").Disabled(busy).OnClick(func() {
					if !busy {
						s.executeCloseFeedbackTicket(ticket.ID)
						s.notify()
					}
				})
			}
			quietDangerButton(tr("community.space.feedback.delete")).Key(cardKey + "-delete").Disabled(busy).OnClick(func() {
				if !busy {
					sp.confirmKind = spaceConfirmDeleteFeedback
					sp.confirmID = ticket.ID
					s.notify()
				}
			})
		})
	})
}

func feedbackCategoryLabel(cat string) string {
	switch cat {
	case "bug":
		return tr("feedback.category.bug")
	case "feature":
		return tr("feedback.category.feature")
	case "model_request":
		return tr("feedback.category.model_request")
	case "ux":
		return tr("community.space.feedback.category.ux")
	case "benchmark":
		return tr("community.space.feedback.category.benchmark")
	default:
		return tr("feedback.category.other")
	}
}

func feedbackStatusBadge(status string) (string, design.StateKind) {
	switch status {
	case "open", "new":
		return tr("community.space.feedback.status.open"), design.StateInfo
	case "triaged", "in_progress":
		return tr("community.space.feedback.status.in_progress"), design.StateWarning
	case "resolved":
		return tr("community.space.feedback.status.resolved"), design.StateSuccess
	case "closed":
		return tr("community.space.feedback.status.closed"), design.StateNeutral
	default:
		return status, design.StateNeutral
	}
}

func formatPrettyJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return ""
	}
	var out bytes.Buffer
	if err := json.Indent(&out, trimmed, "", "  "); err != nil {
		return string(trimmed)
	}
	return out.String()
}
