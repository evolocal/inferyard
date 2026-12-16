package pages

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/community"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderSpaceFeedbackList(c *ui.Context, sp *spaceUIState) {
	t := tokens(c)
	ui.Row(c.Key("space-feedback-toolbar")).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
		tertiaryCaption(c, trf(c, "community.space.feedback.count", "count", len(sp.tickets))).Grow(1).MinWidth(0).SingleLine()
		if leadingIconButton(c.Key("space-feedback-new"), components.ButtonSecondary, remixicon.MessageSquare, tr(c, "community.space.feedback.new")).Clicked() {
			s.openFeedbackDialogGeneral()
		}
	})
	if sp.ticketActionErr != "" {
		compactNotice(c, stateDanger, trf(c, "community.space.action_failed", "error", sp.ticketActionErr))
	}
	if len(sp.tickets) == 0 {
		emptyState(c, emptyStateOptions{
			Icon:        remixicon.MessageSquare,
			Title:       tr(c, "community.space.feedback.empty_title"),
			Description: tr(c, "community.space.feedback.empty_desc"),
			Surface:     emptyCard,
			Action: func() {
				if primaryButton(c, tr(c, "community.space.feedback.new")).Clicked() {
					s.openFeedbackDialogGeneral()
				}
			},
		})
		return
	}

	ui.Column(c.Key("space-feedback-list")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Children(func() {
		for _, ticket := range sp.tickets {
			s.renderMyFeedbackCard(c, sp, ticket)
		}
	})
}

func (s *viewState) renderMyFeedbackCard(c *ui.Context, sp *spaceUIState, ticket community.MyFeedbackTicket) {
	t := tokens(c)
	cardKey := fmt.Sprintf("my-fb-%d", ticket.ID)
	highlighted := sp.highlightTicketID != 0 && sp.highlightTicketID == ticket.ID
	busy := sp.busyTicketID == ticket.ID

	box := ui.Column(c.Key(cardKey)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Tight).
		Padding(t.Card.PaddingY, t.Card.PaddingX).
		Radius(t.Radius.Surface).
		Background(t.Color.Surface).
		Border(pick(highlighted, float32(1.5), t.Card.Edge), pick(highlighted, t.Color.Accent, t.Color.BorderSubtle))
	applyShadow(box, t.Elevation.XS)

	box.Children(func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			captionNum(c, fmt.Sprintf("#%d", ticket.ID)).TextColor(t.Color.FgTertiary).SingleLine()
			ui.Text(c, ticket.Title).FontSize(t.Type.Body).FontWeight(600).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(160)
			smBadge(c, feedbackCategoryLabel(c, ticket.Category), stateNeutral, badgeSoft)
			stLbl, stKind := feedbackStatusBadge(c, ticket.Status)
			smBadge(c, stLbl, stKind, badgeSoft)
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
			tertiaryCaption(c, strings.Join(metaParts, " · ")).MinWidth(0)
		}

		if strings.TrimSpace(ticket.Description) != "" {
			prettyText(c, strings.TrimSpace(ticket.Description)).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		}

		if strings.TrimSpace(ticket.AdminReply) != "" {
			sunkenColumn(c.Key(cardKey+"-reply"), t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
				hCenter(c, t.Space.Rel.Atomic, func() {
					ui.Text(c, tr(c, "community.space.feedback.admin_reply")).FontSize(t.Type.Caption).FontWeight(600).TextColor(t.Color.FgPrimary).SingleLine()
					if ticket.AdminRepliedBy != "" {
						tertiaryCaption(c, "@"+ticket.AdminRepliedBy).SingleLine()
					}
					if ticket.AdminRepliedAt != "" {
						tertiaryCaption(c, "· "+formatShortISODate(ticket.AdminRepliedAt)).SingleLine()
					}
				})
				prettyText(c, strings.TrimSpace(ticket.AdminReply)).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary)
			})
		}

		if diagText := formatPrettyJSON(ticket.Diagnostics); diagText != "" {
			if sp.expandedDiag == nil {
				sp.expandedDiag = map[int64]bool{}
			}
			expanded := sp.expandedDiag[ticket.ID]
			lbl := tr(c, pick(expanded, "community.space.feedback.hide_diag", "community.space.feedback.show_diag"))
			if inlineButton(c.Key(cardKey+"-diag-toggle"), components.ButtonGhost, lbl).Clicked() {
				sp.expandedDiag[ticket.ID] = !expanded
				expanded = !expanded
			}
			if expanded {
				diagnosticLogBlock(c, cardKey+"-diag-body", "", diagText, false)
			}
		}

		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			if strings.TrimSpace(ticket.GitHubIssueURL) != "" {
				issueLbl := tr(c, "community.space.feedback.github_issue")
				if ticket.GitHubIssueNumber != nil && *ticket.GitHubIssueNumber > 0 {
					issueLbl = fmt.Sprintf("%s #%d", issueLbl, *ticket.GitHubIssueNumber)
				}
				if trailingIconButton(c.Key(cardKey+"-issue"), components.ButtonGhost, issueLbl, remixicon.ExternalLink).Clicked() {
					c.OpenURLThen(ticket.GitHubIssueURL, nil)
				}
			}
			ui.Spacer(c)
			if ticket.Status != "closed" {
				if inlineButton(c.Key(cardKey+"-close"), components.ButtonSecondary, tr(c, "community.space.feedback.close")).Disabled(busy).Clicked() && !busy {
					s.executeCloseFeedbackTicket(c, ticket.ID)
				}
			}
			if quietDangerButton(c.Key(cardKey+"-delete"), tr(c, "community.space.feedback.delete")).Disabled(busy).Clicked() && !busy {
				sp.confirmKind = spaceConfirmDeleteFeedback
				sp.confirmID = ticket.ID
			}
		})
	})
}

func feedbackCategoryLabel(c *ui.Context, cat string) string {
	switch cat {
	case "bug":
		return tr(c, "feedback.category.bug")
	case "feature":
		return tr(c, "feedback.category.feature")
	case "model_request":
		return tr(c, "feedback.category.model_request")
	case "ux":
		return tr(c, "community.space.feedback.category.ux")
	case "benchmark":
		return tr(c, "community.space.feedback.category.benchmark")
	default:
		return tr(c, "feedback.category.other")
	}
}

func feedbackStatusBadge(c *ui.Context, status string) (string, stateKind) {
	switch status {
	case "open", "new":
		return tr(c, "community.space.feedback.status.open"), stateInfo
	case "triaged", "in_progress":
		return tr(c, "community.space.feedback.status.in_progress"), stateWarning
	case "resolved":
		return tr(c, "community.space.feedback.status.resolved"), stateSuccess
	case "closed":
		return tr(c, "community.space.feedback.status.closed"), stateNeutral
	default:
		return status, stateNeutral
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
