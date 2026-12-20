package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) spacePageHeader() pageHeaderSpec {
	c := ui.Current()
	if s.isViewingPublicUserFrom("space") {
		return s.publicUserPageHeader()
	}
	auth := s.ensureCommunityAuthLoaded()
	sp := &s.community.space
	return pageHeaderSpec{
		title: tr("community.space.title"),
		actions: func() {
			if auth.Authenticated {
				headerRefreshIconButton(tr("community.action.refresh"), sp.loading).OnClick(func() {
					if !sp.loading {
						s.ensureSpaceLoaded(true)
						s.notify()
					}
				})
			}
			headerPlainIconButton(remixicon.ExternalLink, tr("community.action.open_in_browser")).OnClick(func() {
				c.OpenURLThen(community.MySpaceWebURL(), nil)
			})
		},
	}
}

func (s *viewState) spaceView() {
	if s.isViewingPublicUserFrom("space") {
		s.publicUserView()
		return
	}
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated {
		s.renderSpaceSignedOut()
		return
	}
	s.ensureSpaceLoaded(false)
	sp := &s.community.space
	t := design.TokensOf()

	if sp.loadErr != "" {
		noticeBanner(noticeBannerOptions{
			Key:     "space-load-error",
			Kind:    design.StateDanger,
			Size:    bannerCompact,
			Message: trf("community.space.load_failed", "error", sp.loadErr),
			Actions: func() {
				inlineButton(design.ButtonSecondary, tr("common.retry")).OnClick(func() {
					s.ensureSpaceLoaded(true)
					s.notify()
				})
			},
		})
	}

	s.renderSpaceProfileCard(auth, sp)

	subTabLabel := trf("community.space.tab.submissions", "count", len(sp.submissions))
	fbTabLabel := trf("community.space.tab.feedback", "count", len(sp.tickets))
	s.pageUnderlineTabs(&sp.tab, subTabLabel, fbTabLabel)
	design.TabPanel("space", sp.tab, t.Space.Rel.Section, func() {
		if sp.loading && len(sp.submissions) == 0 && len(sp.tickets) == 0 {
			sunkenColumn(t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Rel.Tight, func() {
				hCenter(t.Space.Rel.Tight, func() {
					design.DotLoader(dots.PatternOrbit, 16, t.Color.Accent, tr("community.space.loading"))
					secondaryCaption(tr("community.space.loading"))
				})
				design.Skeleton(design.SkeletonOptions{Lines: 3, Label: tr("community.space.loading")})
			}).Key("space-loading")
			return
		}
		if sp.tab == spaceTabFeedback {
			s.renderSpaceFeedbackList(sp)
			return
		}
		s.renderSpaceSubmissionsList(sp)
	})
}

func (s *viewState) renderSpaceSignedOut() {
	emptyState(emptyStateOptions{
		Icon:        remixicon.Globe,
		Title:       tr("community.space.signed_out.title"),
		Description: tr("community.space.signed_out.desc"),
		Surface:     emptyCard,
		Action: func() {
			lbl := tr(pick(s.community.signingIn, "settings.community.signing_in", "settings.community.sign_in"))
			primaryActionButton(lbl, s.community.signingIn).Disabled(s.community.signingIn).OnClick(func() {
				if !s.community.signingIn {
					s.startCommunityGitHubSignIn()
				}
			})
		},
	})
}

func (s *viewState) renderSpaceProfileCard(auth community.AuthStatus, sp *spaceUIState) {
	t := design.TokensOf()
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

	cardColumn(t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Section)).Children(func() {
			s.renderLargeAvatar("space-avatar", avatarURL, login, 44)
			ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					ui.Text(displayName).Style(style.FontSize(t.Type.CardTitle), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
					secondaryCaption("@" + login).Style(style.SingleLine(true))
					if trustLevel != "" && trustLevel != "normal" {
						kind := design.StateNeutral
						if trustLevel == "trusted" {
							kind = design.StateSuccess
						} else if trustLevel == "blocked" {
							kind = design.StateDanger
						}
						smBadge(trustLevelLabel(trustLevel), kind, badgeSoft).Style(style.AlignSelf(style.Center))
					}
				})
				if bio != "" {
					prettyText(bio).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
				} else {
					tertiaryCaption(tr("community.space.profile.no_bio"))
				}
			})
			ui.Row().Style(style.NoShrink(true), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				if !sp.editingProfile {
					canEdit := sp.profile != nil && !sp.loading
					inlineButton(design.ButtonSecondary, tr("community.space.profile.edit")).Key("space-profile-edit").Disabled(!canEdit).OnClick(func() {
						if canEdit {
							sp.editingProfile = true
							sp.draftDisplayName = displayName
							sp.draftBio = bio
							sp.profileErr = ""
							s.notify()
						}
					})
				}
				if login != "" {
					inlineButton(design.ButtonGhost, tr("community.space.profile.public_view")).Key("space-profile-public-view").OnClick(func() {
						s.openPublicUserProfile(login, "space")
					})
				}
				inlineButton(design.ButtonGhost, tr("settings.community.sign_out")).Key("space-profile-sign-out").OnClick(func() {
					s.signOutCommunity()
				})
			})
		})

		if sp.editingProfile {
			cardDivider()
			s.renderSpaceProfileEditor(sp)
		}
	}).Key("space-profile-card")
}

func (s *viewState) renderSpaceProfileEditor(sp *spaceUIState) {
	t := design.TokensOf()
	ui.Column().Key("space-profile-editor").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight)).Children(func() {
		if sp.profileErr != "" {
			compactNotice(design.StateDanger, trf("community.space.profile.save_failed", "error", sp.profileErr))
		}
		nameRunes := utf8.RuneCountInString(strings.TrimSpace(sp.draftDisplayName))
		bioRunes := utf8.RuneCountInString(strings.TrimSpace(sp.draftBio))
		validatedField(validatedFieldOptions{
			Label:       tr("community.space.profile.display_name"),
			Description: fmt.Sprintf("%d / %d", nameRunes, community.MaxProfileDisplayRunes),
			Input: func() {
				bindSignal(&sp.draftDisplayName, true)
				studioTextBox(&sp.draftDisplayName, design.TextBoxOptions{
					Placeholder: tr("community.space.profile.display_name_placeholder"),
				}).Key("space-profile-display-name").
					Style(style.Width(style.Fill)).
					Label(tr("community.space.profile.display_name"))
			},
		})
		validatedField(validatedFieldOptions{
			Label:       tr("community.space.profile.bio"),
			Description: fmt.Sprintf("%d / %d", bioRunes, community.MaxProfileBioRunes),
			Input: func() {
				bindSignal(&sp.draftBio, true)
				studioTextBox(&sp.draftBio, design.TextBoxOptions{
					Multiline:   true,
					Placeholder: tr("community.space.profile.bio_placeholder"),
				}).Key("space-profile-bio").
					Style(style.Width(style.Fill), style.MinHeight(72), style.MaxHeight(140)).
					Label(tr("community.space.profile.bio"))
			},
		})
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			outlineButton(tr("common.cancel")).Key("space-profile-cancel").Disabled(sp.savingProfile).OnClick(func() {
				if !sp.savingProfile {
					sp.editingProfile = false
					sp.profileErr = ""
					s.notify()
				}
			})
			saveLbl := tr(pick(sp.savingProfile, "community.space.profile.saving", "community.space.profile.save"))
			tooLong := nameRunes > community.MaxProfileDisplayRunes || bioRunes > community.MaxProfileBioRunes
			canSave := !sp.savingProfile && !tooLong
			primaryActionButton(saveLbl, sp.savingProfile).Key("space-profile-save").Disabled(!canSave).OnClick(func() {
				if canSave {
					s.saveMyProfile()
					s.notify()
				}
			})
		})
	})
}

func (s *viewState) renderLargeAvatar(key, avatarURL, login string, size float32) {
	t := design.TokensOf()
	var bmp *ui.Bitmap
	if avatarURL == s.community.avatarURL || avatarURL == s.community.authStatus.AvatarURL {
		bmp = s.ensureAvatarLoaded(avatarURL)
	} else {
		bmp = s.ensurePublicAvatarLoaded(avatarURL)
	}
	if bmp != nil {
		ui.Box().Key(key+"-img").Style(style.Width(size), style.Height(size), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
			p.Clip(r, r.W/2, func() { p.Image(bmp, r, ui.Cover) })
		})
		return
	}
	ui.Box().Key(key+"-fallback").Style(style.Width(size), style.Height(size), style.Radius(t.Radius.Full), style.Background(t.Color.AccentSelection), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		ui.Text(accountInitial(login)).Style(style.FontSize(t.Type.CardTitle), style.FontWeight(700), style.TextColor(t.Color.Accent), style.SingleLine(true))
	})
}

func trustLevelLabel(level string) string {
	switch level {
	case "trusted":
		return tr("community.space.trust.trusted")
	case "blocked":
		return tr("community.space.trust.blocked")
	default:
		return level
	}
}

func (s *viewState) renderSpaceConfirmDialogs() {
	sp := &s.community.space
	if sp.confirmKind == spaceConfirmNone || sp.confirmID == 0 {
		return
	}
	kind, id := sp.confirmKind, sp.confirmID
	var title, msg, confirmLbl string
	switch kind {
	case spaceConfirmWithdrawSubmission:
		title = tr("community.space.confirm.withdraw_title")
		msg = tr("community.space.confirm.withdraw_desc")
		confirmLbl = tr("community.space.submissions.withdraw")
	case spaceConfirmDeleteSubmission:
		title = tr("community.space.confirm.delete_sub_title")
		msg = tr("community.space.confirm.delete_sub_desc")
		confirmLbl = tr("community.space.submissions.delete")
	case spaceConfirmDeleteFeedback:
		title = tr("community.space.confirm.delete_fb_title")
		msg = tr("community.space.confirm.delete_fb_desc")
		confirmLbl = tr("community.space.feedback.delete")
	}
	clearConfirm := func() {
		sp.confirmKind, sp.confirmID = spaceConfirmNone, 0
		s.notify()
	}
	studioAlertDialogStyledSig(ui.NewSignal(true), design.AlertDialogOptions{
		DialogOptions: design.DialogOptions{
			Key:   fmt.Sprintf("space-confirm-%d-%d", kind, id),
			Label: title,
		},
		Title:        title,
		Message:      msg,
		ConfirmLabel: confirmLbl,
		CancelLabel:  tr("common.cancel"),
	}, true, func() {
		sp.confirmKind, sp.confirmID = spaceConfirmNone, 0
		switch kind {
		case spaceConfirmWithdrawSubmission:
			s.executeWithdrawSubmission(id)
		case spaceConfirmDeleteSubmission:
			s.executeDeleteSubmission(id)
		case spaceConfirmDeleteFeedback:
			s.executeDeleteFeedbackTicket(id)
		}
		s.notify()
	}, clearConfirm)
}
