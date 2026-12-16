package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/community"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderSpaceSubmissionsList(c *ui.Context, sp *spaceUIState) {
	t := tokens(c)
	if sp.subActionErr != "" {
		compactNotice(c, stateDanger, trf(c, "community.space.action_failed", "error", sp.subActionErr))
	}
	if len(sp.submissions) == 0 {
		emptyState(c, emptyStateOptions{
			Icon:        remixicon.FileText,
			Title:       tr(c, "community.space.submissions.empty_title"),
			Description: tr(c, "community.space.submissions.empty_desc"),
			Surface:     emptyCard,
			Action: func() {
				if outlineButton(c, tr(c, "community.space.submissions.go_reports")).Clicked() {
					s.navigateTo("reports", "")
				}
			},
		})
		return
	}
	lb := s.ensureLeaderboardInited()
	ui.Column(c.Key("space-submissions-list")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Children(func() {
		for _, sub := range sp.submissions {
			s.renderMySubmissionCard(c, sp, sub, lb.metaIdx)
		}
	})
}

func (s *viewState) renderMySubmissionCard(
	c *ui.Context,
	sp *spaceUIState,
	sub community.MySubmission,
	metaIdx map[string]leaderboardArtifactMeta,
) {
	t := tokens(c)
	meta := metaIdx[sub.ArtifactID]
	title := strings.TrimSpace(meta.Title)
	if title == "" {
		title = sub.ArtifactID
	}
	hwLabel := strings.TrimSpace(sub.HardwareLabel)
	if hwLabel == "" {
		hwLabel = formatHardwareFallback(sub.HardwareClass)
	}
	rowProxy := leaderboardRow{
		PassRate:        sub.PassRate,
		Passed:          sub.Passed,
		Total:           sub.Total,
		SpeedTPS:        sub.SpeedTPS,
		PeakMemBytes:    sub.PeakMemBytes,
		PeakGPUMemBytes: sub.PeakGPUMemBytes,
		LatencyP50Ms:    sub.LatencyP50Ms,
	}
	cardKey := fmt.Sprintf("my-sub-%d", sub.ID)
	editing := sp.editSubID == sub.ID
	busy := sp.busySubID == sub.ID || sp.savingSubID == sub.ID

	cardColumn(c.Key(cardKey), t.Space.Rel.Tight, func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			ui.Column(c).Grow(1).MinWidth(220).Gap(t.Space.Rel.Atomic).Children(func() {
				ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
					ui.Text(c, title).FontSize(t.Type.Body).FontWeight(600).TextColor(t.Color.FgPrimary).SingleLine()
					if meta.Quantization != "" {
						smBadge(c, meta.Quantization, stateNeutral, badgeSoft)
					}
					statusLabel, statusKind := submissionStatusBadge(c, sub.Status)
					smBadge(c, statusLabel, statusKind, badgeSoft)
					visKey := pick(sub.Visibility == "anonymous", "reports.community.visibility_anonymous", "reports.community.visibility_public")
					smBadge(c, tr(c, visKey), stateNeutral, badgeSoft)
				})
				metaText := fmt.Sprintf("%s/%s · %s · %s@%s · %s",
					sub.Engine, sub.Backend, hwLabel, sub.Suite, sub.BundleVersion, formatShortISODate(sub.CreatedAt))
				tertiaryCaption(c, metaText).MinWidth(0).SingleLine().TruncateMiddle()
			})

			ui.Row(c).Shrink(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				renderLeaderboardMetricCell(c, tr(c, "community.leaderboard.col.pass_rate"), formatLeaderboardPassRate(rowProxy), 96)
				renderLeaderboardMetricCell(c, tr(c, "community.leaderboard.col.speed"), formatLeaderboardSpeed(rowProxy), 104)
				renderLeaderboardMetricCell(c, tr(c, "community.leaderboard.col.memory"), formatLeaderboardMem(rowProxy), 72)
			})
		})

		if sub.Status == "rejected" && strings.TrimSpace(sub.RejectReason) != "" {
			compactNotice(c, stateWarning, trf(c, "community.space.submissions.reject_reason", "reason", strings.TrimSpace(sub.RejectReason)))
		}
		if !editing && strings.TrimSpace(sub.Note) != "" {
			sunkenColumn(c.Key(cardKey+"-note"), t.Space.Inset.ControlY, t.Space.Inset.NestedY, 0, func() {
				secondaryCaption(c, strings.TrimSpace(sub.Note))
			})
		}

		if editing {
			s.renderMySubmissionEditor(c, sp, sub)
			return
		}

		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Justify(ui.End).Gap(t.Space.Rel.Atomic).Children(func() {
			if sub.Status != "withdrawn" {
				if inlineButton(c.Key(cardKey+"-edit"), components.ButtonSecondary, tr(c, "community.space.submissions.edit")).Disabled(busy).Clicked() && !busy {
					sp.editSubID = sub.ID
					sp.draftSubVis = sub.Visibility
					if sp.draftSubVis != "anonymous" {
						sp.draftSubVis = "public"
					}
					sp.draftSubNote = sub.Note
					sp.subActionErr = ""
				}
			}
			if sub.Status == "pending" || sub.Status == "approved" {
				if inlineButton(c.Key(cardKey+"-withdraw"), components.ButtonGhost, tr(c, "community.space.submissions.withdraw")).Disabled(busy).Clicked() && !busy {
					sp.confirmKind = spaceConfirmWithdrawSubmission
					sp.confirmID = sub.ID
				}
			}
			if sub.Status == "withdrawn" {
				if quietDangerButton(c.Key(cardKey+"-delete"), tr(c, "community.space.submissions.delete")).Disabled(busy).Clicked() && !busy {
					sp.confirmKind = spaceConfirmDeleteSubmission
					sp.confirmID = sub.ID
				}
			}
		})
	})
}

func (s *viewState) renderMySubmissionEditor(c *ui.Context, sp *spaceUIState, sub community.MySubmission) {
	t := tokens(c)
	key := fmt.Sprintf("my-sub-edit-%d", sub.ID)
	saving := sp.savingSubID == sub.ID
	units := community.NoteUnits(sp.draftSubNote)
	tooLong := units > community.MaxNoteUnits

	sunkenColumn(c.Key(key), t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			secondaryCaption(c, tr(c, "community.space.submissions.visibility_label"))
			segmentedControl(c.Key(key+"-vis"), tr(c, "community.space.submissions.visibility_label"), &sp.draftSubVis, []components.NativeSelectOption[string]{
				{Value: "public", Label: tr(c, "reports.community.visibility_public")},
				{Value: "anonymous", Label: tr(c, "reports.community.visibility_anonymous")},
			})
		})
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			studioTextBox(c.Key(key+"-note"), &sp.draftSubNote).
				Grow(1).MinWidth(0).
				Placeholder(tr(c, "reports.community.note_placeholder")).
				Label(tr(c, "reports.community.note_label"))
			cnt := captionNum(c, fmt.Sprintf("%d / %d", units, community.MaxNoteUnits)).SingleLine()
			if tooLong {
				cnt.TextColor(stateScale(c, stateDanger).Fg)
			}
		})
		ui.Row(c).FillWidth().Justify(ui.End).Gap(t.Space.Rel.Atomic).Children(func() {
			if outlineButton(c.Key(key+"-cancel"), tr(c, "common.cancel")).Disabled(saving).Clicked() && !saving {
				sp.editSubID = 0
			}
			saveLbl := tr(c, pick(saving, "community.space.profile.saving", "community.space.profile.save"))
			canSave := !saving && !tooLong
			if primaryActionButton(c.Key(key+"-save"), saveLbl, saving).Disabled(!canSave).Clicked() && canSave {
				s.saveMySubmissionEdit(c)
			}
		})
	})
}

func submissionStatusBadge(c *ui.Context, status string) (string, stateKind) {
	switch status {
	case "approved":
		return tr(c, "reports.community.approved"), stateSuccess
	case "pending":
		return tr(c, "reports.community.pending"), stateInfo
	case "rejected":
		return tr(c, "reports.community.rejected"), stateWarning
	case "withdrawn":
		return tr(c, "community.space.submissions.status_withdrawn"), stateNeutral
	default:
		return status, stateNeutral
	}
}
