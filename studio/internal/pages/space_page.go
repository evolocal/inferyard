package pages

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/community"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) spacePageHeader(c *ui.Context) pageHeaderSpec {
	if s.isViewingPublicUserFrom("space") {
		return s.publicUserPageHeader(c)
	}
	auth := s.ensureCommunityAuthLoaded()
	sp := &s.community.space
	return pageHeaderSpec{
		title: tr(c, "community.space.title"),
		actions: func() {
			if auth.Authenticated {
				if headerRefreshIconButton(c, tr(c, "community.action.refresh"), sp.loading).Clicked() && !sp.loading {
					s.ensureSpaceLoaded(true)
				}
			}
			if headerPlainIconButton(c, remixicon.ExternalLink, tr(c, "community.action.open_in_browser")).Clicked() {
				c.OpenURLThen(community.MySpaceWebURL(), nil)
			}
		},
	}
}

func (s *viewState) spaceView(c *ui.Context) {
	if s.isViewingPublicUserFrom("space") {
		s.publicUserView(c)
		return
	}
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated {
		s.renderSpaceSignedOut(c)
		return
	}
	s.ensureSpaceLoaded(false)
	sp := &s.community.space
	t := tokens(c)

	if sp.loadErr != "" {
		noticeBanner(c, noticeBannerOptions{
			Key:     "space-load-error",
			Kind:    stateDanger,
			Size:    bannerCompact,
			Message: trf(c, "community.space.load_failed", "error", sp.loadErr),
			Actions: func() {
				if inlineButton(c, components.ButtonSecondary, tr(c, "common.retry")).Clicked() {
					s.ensureSpaceLoaded(true)
				}
			},
		})
	}

	s.renderSpaceProfileCard(c, auth, sp)

	subTabLabel := trf(c, "community.space.tab.submissions", "count", len(sp.submissions))
	fbTabLabel := trf(c, "community.space.tab.feedback", "count", len(sp.tickets))
	s.pageUnderlineTabs(c, &sp.tab, subTabLabel, fbTabLabel)
	tabPanel(c, "space", sp.tab, t.Space.Rel.Section, func() {
		if sp.loading && len(sp.submissions) == 0 && len(sp.tickets) == 0 {
			sunkenColumn(c.Key("space-loading"), t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Rel.Tight, func() {
				hCenter(c, t.Space.Rel.Tight, func() {
					dotLoader(c, dots.PatternOrbit, 16, t.Color.Accent, tr(c, "community.space.loading"))
					secondaryCaption(c, tr(c, "community.space.loading"))
				})
				components.Skeleton(c, components.SkeletonOptions{Lines: 3, Label: tr(c, "community.space.loading")})
			})
			return
		}
		if sp.tab == spaceTabFeedback {
			s.renderSpaceFeedbackList(c, sp)
			return
		}
		s.renderSpaceSubmissionsList(c, sp)
	})
}

func (s *viewState) renderSpaceSignedOut(c *ui.Context) {
	emptyState(c, emptyStateOptions{
		Icon:        remixicon.Globe,
		Title:       tr(c, "community.space.signed_out.title"),
		Description: tr(c, "community.space.signed_out.desc"),
		Surface:     emptyCard,
		Action: func() {
			lbl := tr(c, pick(s.community.signingIn, "settings.community.signing_in", "settings.community.sign_in"))
			btn := primaryActionButton(c, lbl, s.community.signingIn).Disabled(s.community.signingIn)
			if !s.community.signingIn && btn.Clicked() {
				s.startCommunityGitHubSignIn(c)
			}
		},
	})
}

func (s *viewState) renderSpaceProfileCard(c *ui.Context, auth community.AuthStatus, sp *spaceUIState) {
	t := tokens(c)
	login := auth.GitHubLogin
	displayName := ""
	bio := ""
	avatarURL := auth.AvatarURL
	trustLevel := ""
	if sp.profile != nil {
		if strings.TrimSpace(sp.profile.GitHubLogin) != "" {
			login = strings.TrimSpace(sp.profile.GitHubLogin)
		}
		displayName = strings.TrimSpace(sp.profile.DisplayName)
		bio = strings.TrimSpace(sp.profile.Bio)
		if strings.TrimSpace(sp.profile.AvatarURL) != "" {
			avatarURL = strings.TrimSpace(sp.profile.AvatarURL)
		}
		trustLevel = strings.TrimSpace(sp.profile.TrustLevel)
	}
	if displayName == "" {
		displayName = login
	}

	cardColumn(c.Key("space-profile-card"), t.Space.Rel.Tight, func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Section).Children(func() {
			s.renderLargeAvatar(c, "space-avatar", avatarURL, login, 44)
			ui.Column(c).Grow(1).MinWidth(180).Gap(t.Space.Rel.Atomic).Children(func() {
				ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
					ui.Text(c, displayName).FontSize(t.Type.CardTitle).FontWeight(600).TextColor(t.Color.FgPrimary).SingleLine()
					secondaryCaption(c, "@"+login).SingleLine()
					if trustLevel != "" && trustLevel != "normal" {
						kind := stateNeutral
						if trustLevel == "trusted" {
							kind = stateSuccess
						} else if trustLevel == "blocked" {
							kind = stateDanger
						}
						smBadge(c, trustLevelLabel(c, trustLevel), kind, badgeSoft)
					}
				})
				if bio != "" {
					prettyText(c, bio).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
				} else {
					tertiaryCaption(c, tr(c, "community.space.profile.no_bio"))
				}
			})
			ui.Row(c).Shrink(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
				if !sp.editingProfile {
					canEdit := sp.profile != nil && !sp.loading
					if inlineButton(c.Key("space-edit-profile"), components.ButtonSecondary, tr(c, "community.space.profile.edit")).Disabled(!canEdit).Clicked() && canEdit {
						sp.editingProfile = true
						sp.draftDisplayName = displayName
						sp.draftBio = bio
						sp.profileErr = ""
					}
				}
				if login != "" {
					if inlineButton(c.Key("space-view-public"), components.ButtonGhost, tr(c, "community.space.profile.public_view")).Clicked() {
						s.openPublicUserProfile(login, "space")
					}
				}
				if inlineButton(c.Key("space-sign-out"), components.ButtonGhost, tr(c, "settings.community.sign_out")).Clicked() {
					s.signOutCommunity(c)
				}
			})
		})

		if sp.editingProfile {
			cardDivider(c)
			s.renderSpaceProfileEditor(c, sp)
		}
	})
}

func (s *viewState) renderSpaceProfileEditor(c *ui.Context, sp *spaceUIState) {
	t := tokens(c)
	ui.Column(c.Key("space-profile-editor")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Tight).Children(func() {
		if sp.profileErr != "" {
			compactNotice(c, stateDanger, trf(c, "community.space.profile.save_failed", "error", sp.profileErr))
		}
		nameRunes := utf8.RuneCountInString(strings.TrimSpace(sp.draftDisplayName))
		bioRunes := utf8.RuneCountInString(strings.TrimSpace(sp.draftBio))
		validatedField(c, validatedFieldOptions{
			Label:       tr(c, "community.space.profile.display_name"),
			Description: fmt.Sprintf("%d / %d", nameRunes, community.MaxProfileDisplayRunes),
			Input: func() {
				studioTextBox(c.Key("space-profile-name-input"), &sp.draftDisplayName).
					FillWidth().Placeholder(tr(c, "community.space.profile.display_name_placeholder")).
					Label(tr(c, "community.space.profile.display_name"))
			},
		})
		validatedField(c, validatedFieldOptions{
			Label:       tr(c, "community.space.profile.bio"),
			Description: fmt.Sprintf("%d / %d", bioRunes, community.MaxProfileBioRunes),
			Input: func() {
				studioTextBox(c.Key("space-profile-bio-input"), &sp.draftBio, components.TextBoxOptions{Multiline: true}).
					FillWidth().MinHeight(72).MaxHeight(140).
					Placeholder(tr(c, "community.space.profile.bio_placeholder")).
					Label(tr(c, "community.space.profile.bio"))
			},
		})
		ui.Row(c).FillWidth().Justify(ui.End).Gap(t.Space.Rel.Atomic).Children(func() {
			if outlineButton(c.Key("space-profile-cancel"), tr(c, "common.cancel")).Disabled(sp.savingProfile).Clicked() && !sp.savingProfile {
				sp.editingProfile = false
				sp.profileErr = ""
			}
			saveLbl := tr(c, pick(sp.savingProfile, "community.space.profile.saving", "community.space.profile.save"))
			tooLong := nameRunes > community.MaxProfileDisplayRunes || bioRunes > community.MaxProfileBioRunes
			canSave := !sp.savingProfile && !tooLong
			if primaryActionButton(c.Key("space-profile-save"), saveLbl, sp.savingProfile).Disabled(!canSave).Clicked() && canSave {
				s.saveMyProfile(c)
			}
		})
	})
}

func (s *viewState) renderLargeAvatar(c *ui.Context, key, avatarURL, login string, size float32) {
	t := tokens(c)
	var bmp *ui.Bitmap
	if avatarURL == s.community.avatarURL || avatarURL == s.community.authStatus.AvatarURL {
		bmp = s.ensureAvatarLoaded(avatarURL)
	} else {
		bmp = s.ensurePublicAvatarLoaded(avatarURL)
	}
	if bmp != nil {
		ui.Box(c.Key(key + "-img")).Size(size, size).Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
			p.Clip(r, r.W/2, func() { p.Image(bmp, r, ui.Cover) })
		})
		return
	}
	ui.Box(c.Key(key+"-fallback")).Size(size, size).Radius(t.Radius.Full).Background(t.Color.AccentSelection).
		AlignItems(ui.Center).Justify(ui.Center).Shrink(0).Children(func() {
		ui.Text(c, accountInitial(login)).FontSize(t.Type.CardTitle).FontWeight(700).TextColor(t.Color.Accent).SingleLine()
	})
}

func trustLevelLabel(c *ui.Context, level string) string {
	switch level {
	case "trusted":
		return tr(c, "community.space.trust.trusted")
	case "blocked":
		return tr(c, "community.space.trust.blocked")
	default:
		return level
	}
}

func (s *viewState) renderSpaceConfirmDialogs(c *ui.Context) {
	sp := &s.community.space
	if sp.confirmKind == spaceConfirmNone || sp.confirmID == 0 {
		return
	}
	open := true
	var title, msg, confirmLbl string
	switch sp.confirmKind {
	case spaceConfirmWithdrawSubmission:
		title = tr(c, "community.space.confirm.withdraw_title")
		msg = tr(c, "community.space.confirm.withdraw_desc")
		confirmLbl = tr(c, "community.space.submissions.withdraw")
	case spaceConfirmDeleteSubmission:
		title = tr(c, "community.space.confirm.delete_sub_title")
		msg = tr(c, "community.space.confirm.delete_sub_desc")
		confirmLbl = tr(c, "community.space.submissions.delete")
	case spaceConfirmDeleteFeedback:
		title = tr(c, "community.space.confirm.delete_fb_title")
		msg = tr(c, "community.space.confirm.delete_fb_desc")
		confirmLbl = tr(c, "community.space.feedback.delete")
	}
	res := confirmAlertDialog(c.Key("space-confirm-dialog"), &open, title, title, msg, confirmLbl, tr(c, "common.cancel"), true)
	if res == components.DialogConfirmed {
		kind, id := sp.confirmKind, sp.confirmID
		sp.confirmKind, sp.confirmID = spaceConfirmNone, 0
		switch kind {
		case spaceConfirmWithdrawSubmission:
			s.executeWithdrawSubmission(c, id)
		case spaceConfirmDeleteSubmission:
			s.executeDeleteSubmission(c, id)
		case spaceConfirmDeleteFeedback:
			s.executeDeleteFeedbackTicket(c, id)
		}
		return
	}
	if !open {
		sp.confirmKind, sp.confirmID = spaceConfirmNone, 0
	}
}
