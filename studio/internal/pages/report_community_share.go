package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderCommunityShare(src *shareSource) {
	if src.manifest == "" {
		return
	}
	cardDivider()
	t, auth := design.TokensOf(), s.ensureCommunityAuthLoaded()
	key := shareKey{project: community.SupabaseURL(), userID: auth.UserID, manifest: src.manifest}
	share := s.community.shares[key]
	if share == nil {
		share = &shareState{visibility: "public"}
		setMap(&s.community.shares, key, share)
	}
	if share.problem == "reports.community.error_auth" && share.authStamp != s.community.authStamp {
		share.problem = ""
	}
	signedIn := auth.Authenticated && key.userID != "" && strings.TrimSpace(auth.GitHubLogin) != ""
	ui.Column().Key("community-share-"+key.manifest+"-"+key.userID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), sizeHeightTransition()).Children(func() {
		if share.result.Outcome != "" {
			s.renderShareReceipt(share.result, auth)
			return
		}
		row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Group))
		compact := compactForWidth(containerWidth(row, 0), 548)
		row.Children(func() {
			renderShareSummary(src, auth, signedIn, share.visibility == "anonymous")
			ui.Row().Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
				switch {
				case !signedIn, share.problem == "reports.community.error_auth":
					secondaryActionButton(tr("settings.community.sign_in"), s.community.signingIn).Disabled(s.community.signingIn).OnClick(func() {
						if !s.community.signingIn {
							s.startCommunityGitHubSignIn()
							notifyActiveView()
						}
					})
				case share.problem == "reports.community.error_withdrawn", share.problem == "reports.community.error_account":
					s.shareWorkspaceButton()
				case share.problem == "reports.community.error_changed", share.problem == "reports.community.error_suite", share.problem == "reports.community.error_size":
					return
				default:
					s.renderShareControls(src, key, share, compact)
				}
			})
		})
		collapseReveal("community-share-note-"+key.manifest, signedIn && share.noteOpen && !share.busy, 0, func() {
			renderShareNote(share)
		})
		collapseReveal("community-share-err-reveal-"+key.manifest, share.problem != "", 0, func() {
			if share.problem == "reports.community.error_response" {
				noticeBanner(noticeBannerOptions{
					Key: "community-share-err-" + key.manifest, Kind: design.StateWarning, Size: bannerCompact,
					Message: tr(share.problem), NoTransition: true,
					Actions: func() { s.shareWorkspaceButton() },
				})
				return
			}
			noticeBanner(noticeBannerOptions{
				Key: "community-share-err-" + key.manifest, Kind: design.StateDanger, Size: bannerCompact,
				Message: tr(share.problem), NoTransition: true,
			})
		})
	})
}

const shareIconWidth = 38

func shareIcon(icon func() *ui.SVG, color style.Color) {
	ui.Box().Style(style.Width(shareIconWidth), style.Height(32), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		design.Icon(icon).Style(style.Width(18), style.Height(18), style.TextColor(color))
	})
}

func renderShareSummary(src *shareSource, auth community.AuthStatus, signedIn, anonymous bool) {
	t := design.TokensOf()
	// Reserve space for the full handle in both modes so switching attribution keeps the controls in place.
	attribution := trf("reports.community.public_attribution", "login", auth.GitHubLogin)
	nameWidth := cachedMeasureTextWidth(attribution, t.Type.Caption, 0, false)
	width := max(currentTheme().Rem(18), nameWidth+shareIconWidth+t.Space.Rel.Group)
	ui.Row().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Grow(1), style.Basis(width), style.MinWidth(0), style.MaxWidth(style.Percent(100))).Children(func() {
		shareIcon(remixicon.Globe, t.Color.FgSecondary)
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				heading(tr("reports.community.heading"), 3).Style(style.NoShrink(true))
				if signedIn && !anonymous {
					secondaryCaption(attribution).Style(style.MaxWidth(style.Percent(100)))
				}
			}).Style(style.Width(style.Fill), style.MinWidth(0))
			switch {
			case src.svgCount > 0:
				secondaryCaption(trf("reports.community.includes_svg", "count", src.svgCount))
			case src.svg:
				secondaryCaption(tr("reports.community.svg_gallery"))
			case anonymous:
				secondaryCaption(tr("reports.community.summary_anonymous"))
			default:
				secondaryCaption(tr(pick(signedIn, "reports.community.summary", "reports.community.signed_out")))
			}
		})
	})
}

func leadingIconButtonMinWidth(labels ...string) float32 {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	chrome := m.IconPaddingX + m.PaddingX + m.Border*2 + m.IconSize + m.IconGap + 2
	var maxW float32
	for _, lbl := range labels {
		w := cachedMeasureTextWidth(lbl, m.LabelSize, 600, false)
		if cand := float32(math.Ceil(float64(w))) + chrome; cand > maxW {
			maxW = cand
		}
	}
	return maxW
}

func buttonMinWidthForLabels(size design.ControlSize, labels ...string) float32 {
	m := design.TactileButtonMetricsFor(size)
	chrome := tactileButtonHorizontalChrome(design.ButtonPrimary, m) + 2
	var maxW float32
	for _, lbl := range labels {
		w := cachedMeasureTextWidth(lbl, m.LabelSize, 600, false)
		if cand := float32(math.Ceil(float64(w))) + chrome; cand > maxW {
			maxW = cand
		}
	}
	return maxW
}

func (s *viewState) renderShareControls(src *shareSource, key shareKey, share *shareState, compact bool) {
	segmentedControl(tr("reports.community.visibility_label"), &share.visibility, []design.NativeSelectOption[string]{
		{Value: "public", Label: tr("reports.community.visibility_public"), Disabled: share.busy},
		{Value: "anonymous", Label: tr("reports.community.visibility_anonymous"), Disabled: share.busy},
	})
	tooLong := community.NoteUnits(share.note) > community.MaxNoteUnits
	shareNoteToggle(share, compact, tooLong)
	s.renderShareSubmitButton(src, key, share, tooLong)
}

func (s *viewState) renderShareSubmitButton(src *shareSource, key shareKey, share *shareState, tooLong bool) {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	idleLabel := tr(pick(share.problem != "", "reports.community.retry", "reports.community.share_button"))
	busyLabel := tr("reports.community.submitting")
	submitMinW := leadingIconButtonMinWidth(tr("reports.community.share_button"), tr("reports.community.retry"))
	b := styleButtonSize(design.Button("", design.ButtonPrimary).Key("community-share-submit-"+key.manifest), design.SizeMD).
		Style(style.MinWidth(submitMinW), style.Justify(style.Center), style.Align(style.Center))
	fg, _, _, _ := applyTactileButtonMaterial(b, design.TactileButtonTokensFor(design.ButtonPrimary, currentTheme().Dark), m)
	showSpinner := delayedVisible(b, "share-submit-spinner", share.busy)
	busyHold := share.busy || showSpinner
	b.Label(pick(busyHold, busyLabel, idleLabel)).Disabled(tooLong || busyHold)
	if showSpinner {
		applyButtonOpticalPaddingWithMetrics(b, m, buttonIconNone)
		b.Children(func() {
			design.DotLoader(dots.PatternSpinner, m.IconSize, fg, busyLabel)
		})
		return
	}
	applyButtonOpticalPaddingWithMetrics(b, m, buttonIconLeading)
	b.Children(func() {
		hCenter(m.IconGap, func() {
			design.Icon(remixicon.CircleArrowUp).Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
			ui.Text(idleLabel).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.SingleLine(true))
		})
	})
	if !tooLong && !busyHold {
		b.OnClick(func() {
			s.submitCommunityShare(src, key, share)
			notifyActiveView()
		})
	}
}

func shareNoteToggle(share *shareState, compact, tooLong bool) {
	label := tr("reports.community.add_note")
	if share.noteOpen {
		label = tr("reports.community.hide_note")
	} else if strings.TrimSpace(share.note) != "" {
		label = tr("reports.community.edit_note")
	}
	var btn ui.Element
	if compact {
		btn = cardGhostIconButton(remixicon.MessageSquare, label)
	} else {
		minW := leadingIconButtonMinWidth(tr("reports.community.add_note"), tr("reports.community.hide_note"), tr("reports.community.edit_note"))
		btn = leadingIconButton(design.ButtonGhost, remixicon.MessageSquare, label).Style(style.MinWidth(minW))
	}
	disabled := tooLong || share.busy
	btn.Expanded(share.noteOpen).Disabled(disabled).OnClick(func() {
		if !disabled {
			share.noteOpen = !share.noteOpen
			notifyActiveView()
		}
	})
}

func renderShareNote(share *shareState) {
	t := design.TokensOf()
	_ = bindSignal(&share.note, true)
	counterMinW := tabularSampleWidth(fmt.Sprintf("%d / %d", community.MaxNoteUnits, community.MaxNoteUnits), t.Type.Caption, 400)
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Children(func() {
		field := studioTextBox(&share.note, design.TextBoxOptions{
			Placeholder: tr("reports.community.note_placeholder"),
		}).Label(tr("reports.community.note_label")).Style(style.Grow(1), style.MinWidth(0)).AutoFocus()
		units := community.NoteUnits(share.note)
		var counter ui.Element
		ui.Row().Style(style.MinWidth(counterMinW), style.NoShrink(true), style.Justify(style.End)).Children(func() {
			counterAttrs := []style.Attr{style.SingleLine(true)}
			if units > community.MaxNoteUnits {
				counterAttrs = append(counterAttrs, style.TextColor(design.StateScale(design.StateDanger).Fg))
			}
			counter = captionNum(fmt.Sprintf("%d / %d", units, community.MaxNoteUnits)).Style(counterAttrs...)
		})
		field.DescribedBy(counter)
	})
}

func (s *viewState) renderShareReceipt(res community.SubmitResult, auth community.AuthStatus) {
	t := design.TokensOf()
	title := tr(pick(res.Outcome == "duplicate", "reports.community.status_duplicate", "reports.community.status_created"))
	kind, icon := design.StateSuccess, remixicon.CircleCheck
	var status string
	switch res.Status {
	case "pending":
		status = tr("reports.community.pending")
	case "approved":
		status = tr("reports.community.approved")
	case "rejected":
		status, kind, icon = tr("reports.community.rejected"), design.StateWarning, remixicon.CircleAlert
	}
	hWrapCenter(t.Space.Rel.Tight, func() {
		hCenter(t.Space.Rel.Group, func() {
			shareIcon(icon, design.StateScale(kind).Fg)
			ui.Text(title).Style(style.FontWeight(600), style.TextColor(t.Color.FgPrimary))
		})
		if status != "" {
			smBadge(status, pick(res.Status == "pending", design.StateNeutral, kind), badgeSoft)
		}
		if res.Visibility == "anonymous" {
			secondaryCaption(tr("reports.community.visibility_anonymous"))
		} else if res.Visibility == "public" && auth.GitHubLogin != "" {
			secondaryCaption("@" + auth.GitHubLogin)
		}
		ui.Box().Style(style.Grow(1))
		s.shareWorkspaceButton()
	}).Style(style.Width(style.Fill))
}

func (s *viewState) shareWorkspaceButton() {
	inlineButton(design.ButtonSecondary, tr("reports.community.open_me")).OnClick(func() {
		s.openMySpace(spaceTabSubmissions, 0)
		notifyActiveView()
	})
}
