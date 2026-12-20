package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderSpaceSubmissionsList(sp *spaceUIState) {
	if sp.subActionErr != "" {
		compactNotice(design.StateDanger, trf("community.space.action_failed", "error", sp.subActionErr))
	}
	if len(sp.submissions) == 0 {
		emptyState(emptyStateOptions{
			Icon:        remixicon.FileText,
			Title:       tr("community.space.submissions.empty_title"),
			Description: tr("community.space.submissions.empty_desc"),
			Surface:     emptyCard,
			Action: func() {
				outlineButton(tr("community.space.submissions.go_reports")).OnClick(func() {
					s.navigateTo("reports", "")
					s.notify()
				})
			},
		})
		return
	}
	lb := s.ensureLeaderboardInited()
	design.ApplyMaterial(ui.Column().Key("space-submissions-list").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip)), design.MaterialCard).Children(func() {
		for i, sub := range sp.submissions {
			if i > 0 {
				cardDivider()
			}
			s.renderMySubmissionRow(sp, sub, lb.metaIdx)
		}
	})
}

func (s *viewState) renderMySubmissionRow(
	sp *spaceUIState,
	sub community.MySubmission,
	metaIdx map[string]leaderboardArtifactMeta,
) {
	t := design.TokensOf()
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

	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight),
		style.Padding(t.Card.PaddingY, t.Card.PaddingX),
	}
	if editing {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection))
	}
	ui.Column().Key(cardKey).Style(rowAttrs...).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					ui.Text(title).Style(style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
					if meta.Quantization != "" {
						smBadge(meta.Quantization, design.StateNeutral, badgeSoft)
					}
					statusLabel, statusKind := submissionStatusBadge(sub.Status)
					smBadge(statusLabel, statusKind, badgeSoft)
					visKey := pick(sub.Visibility == "anonymous", "reports.community.visibility_anonymous", "reports.community.visibility_public")
					smBadge(tr(visKey), design.StateNeutral, badgeSoft)
				})
				metaText := fmt.Sprintf("%s/%s · %s · %s@%s · %s",
					sub.Engine, sub.Backend, hwLabel, sub.Suite, sub.BundleVersion, formatShortISODate(sub.CreatedAt))
				tertiaryCaption(metaText).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				if osOps := osOpsBreakdownFromCategoryScores(sub.CategoryScores); osOps.Any {
					renderOSOpsInlineStrip(osOps, false)
				}
			})

			ui.Row().Style(style.NoShrink(true), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				renderSpaceSubmissionMetricCell(tr("community.leaderboard.col.pass_rate"), formatLeaderboardPassRate(rowProxy), 96)
				renderSpaceSubmissionMetricCell(tr("community.leaderboard.col.speed"), formatLeaderboardSpeed(rowProxy), 104)
				renderSpaceSubmissionMetricCell(tr("community.leaderboard.col.memory"), formatLeaderboardMem(rowProxy), 72)
			})
		})

		if sub.Status == "rejected" && strings.TrimSpace(sub.RejectReason) != "" {
			compactNotice(design.StateWarning, trf("community.space.submissions.reject_reason", "reason", strings.TrimSpace(sub.RejectReason)))
		}
		if !editing && strings.TrimSpace(sub.Note) != "" {
			sunkenColumn(t.Space.Inset.ControlY, t.Space.Inset.NestedY, 0, func() {
				secondaryCaption(strings.TrimSpace(sub.Note))
			}).Key(cardKey + "-note")
		}

		if editing {
			s.renderMySubmissionEditor(sp, sub)
			return
		}

		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			if sub.Status != "withdrawn" {
				inlineButton(design.ButtonSecondary, tr("community.space.submissions.edit")).Key(cardKey + "-edit").Disabled(busy).OnClick(func() {
					if !busy {
						sp.editSubID = sub.ID
						sp.draftSubVis = sub.Visibility
						if sp.draftSubVis != "anonymous" {
							sp.draftSubVis = "public"
						}
						sp.draftSubNote = sub.Note
						sp.subActionErr = ""
						s.notify()
					}
				})
			}
			if sub.Status == "pending" || sub.Status == "approved" {
				inlineButton(design.ButtonGhost, tr("community.space.submissions.withdraw")).Key(cardKey + "-withdraw").Disabled(busy).OnClick(func() {
					if !busy {
						sp.confirmKind = spaceConfirmWithdrawSubmission
						sp.confirmID = sub.ID
						s.notify()
					}
				})
			}
			if sub.Status == "withdrawn" {
				quietDangerButton(tr("community.space.submissions.delete")).Key(cardKey + "-delete").Disabled(busy).OnClick(func() {
					if !busy {
						sp.confirmKind = spaceConfirmDeleteSubmission
						sp.confirmID = sub.ID
						s.notify()
					}
				})
			}
		})
	})
}

func renderSpaceSubmissionMetricCell(label, value string, minW float32) {
	t := design.TokensOf()
	ui.Column().Style(style.MinWidth(minW), style.Align(style.End), style.Gap(t.Space.Rel.Atomic), style.NoShrink(true)).Children(func() {
		ui.Text(label).Style(style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
		ui.Text(value).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(pick(value == "—", t.Color.FgTertiary, t.Color.FgPrimary)), style.SingleLine(true))
	})
}

func (s *viewState) renderMySubmissionEditor(sp *spaceUIState, sub community.MySubmission) {
	t := design.TokensOf()
	key := fmt.Sprintf("my-sub-edit-%d", sub.ID)
	saving := sp.savingSubID == sub.ID
	units := community.NoteUnits(sp.draftSubNote)
	tooLong := units > community.MaxNoteUnits

	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			secondaryCaption(tr("community.space.submissions.visibility_label"))
			segmentedControl(tr("community.space.submissions.visibility_label"), &sp.draftSubVis, []design.NativeSelectOption[string]{
				{Value: "public", Label: tr("reports.community.visibility_public")},
				{Value: "anonymous", Label: tr("reports.community.visibility_anonymous")},
			}).Key(key + "-vis")
		})
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			bindSignal(&sp.draftSubNote, true)
			studioTextBox(&sp.draftSubNote, design.TextBoxOptions{
				Placeholder: tr("reports.community.note_placeholder"),
			}).Key(key+"-note").
				Style(style.Grow(1), style.MinWidth(0)).
				Label(tr("reports.community.note_label"))
			cnt := captionNum(fmt.Sprintf("%d / %d", units, community.MaxNoteUnits)).Style(style.SingleLine(true))
			if tooLong {
				cnt.Style(style.TextColor(design.StateScale(design.StateDanger).Fg))
			}
		})
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			outlineButton(tr("common.cancel")).Key(key + "-cancel").Disabled(saving).OnClick(func() {
				if !saving {
					sp.editSubID = 0
					s.notify()
				}
			})
			saveLbl := tr(pick(saving, "community.space.profile.saving", "community.space.profile.save"))
			canSave := !saving && !tooLong
			primaryActionButton(saveLbl, saving).Key(key + "-save").Disabled(!canSave).OnClick(func() {
				if canSave {
					s.saveMySubmissionEdit()
					s.notify()
				}
			})
		})
	}).Key(key)
}

func submissionStatusBadge(status string) (string, design.StateKind) {
	switch status {
	case "approved":
		return tr("reports.community.approved"), design.StateSuccess
	case "pending":
		return tr("reports.community.pending"), design.StateInfo
	case "rejected":
		return tr("reports.community.rejected"), design.StateWarning
	case "withdrawn":
		return tr("community.space.submissions.status_withdrawn"), design.StateNeutral
	default:
		return status, design.StateNeutral
	}
}
