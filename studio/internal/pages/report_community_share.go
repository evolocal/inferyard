package pages

import (
	"fmt"
	"math"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/community"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderCommunityShare(c *ui.Context, src *shareSource) {
	if src.manifest == "" {
		return
	}
	cardDivider(c)
	t, auth := tokens(c), s.ensureCommunityAuthLoaded()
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
	ui.Column(c.Key("community-share-" + key.manifest + "-" + key.userID)).FillWidth().MinWidth(0).Gap(t.Density.Row).
		Transition(sizeHeightTransition(c)).Children(func() {
		if share.result.Outcome != "" {
			renderShareReceipt(c, share.result, auth)
			return
		}
		row := ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Justify(ui.End).Gap(t.Density.Stack)
		compact := compactForWidth(c, containerWidth(c, row, 0), 548)
		row.Children(func() {
			renderShareSummary(c, src, auth, signedIn, share.visibility == "anonymous")
			ui.Row(c).Shrink(0).MaxWidthPercent(100).Wrap().AlignItems(ui.Center).Justify(ui.End).Gap(t.Density.Row).Children(func() {
				switch {
				case !signedIn, share.problem == "reports.community.error_auth":
					if secondaryActionButton(c, tr(c, "settings.community.sign_in"), s.community.signingIn).Disabled(s.community.signingIn).Clicked() && !s.community.signingIn {
						s.startCommunityGitHubSignIn(c)
					}
				case share.problem == "reports.community.error_withdrawn", share.problem == "reports.community.error_account":
					shareWorkspaceButton(c, auth.WorkspaceURL)
				case share.problem == "reports.community.error_changed", share.problem == "reports.community.error_suite", share.problem == "reports.community.error_size":
					return
				default:
					s.renderShareControls(c, src, key, share, compact)
				}
			})
		})
		collapseReveal(c, "community-share-note-"+key.manifest, signedIn && share.noteOpen && !share.busy, 0, func() {
			renderShareNote(c, share)
		})
		collapseReveal(c, "community-share-err-reveal-"+key.manifest, share.problem != "", 0, func() {
			if share.problem == "reports.community.error_response" {
				noticeBanner(c, noticeBannerOptions{
					Key: "community-share-err-" + key.manifest, Kind: stateWarning, Size: bannerCompact,
					Message: tr(c, share.problem), NoTransition: true,
					Actions: func() { shareWorkspaceButton(c, auth.WorkspaceURL) },
				})
				return
			}
			noticeBanner(c, noticeBannerOptions{
				Key: "community-share-err-" + key.manifest, Kind: stateDanger, Size: bannerCompact,
				Message: tr(c, share.problem), NoTransition: true,
			})
		})
	})
}

const shareIconWidth = 38

func shareIcon(c *ui.Context, icon func() *ui.SVG, color ui.Color) {
	ui.Box(c).Size(shareIconWidth, 32).AlignItems(ui.Center).Justify(ui.Center).Shrink(0).Children(func() {
		components.Icon(c, icon).Size(18, 18).TextColor(color)
	})
}

func renderShareSummary(c *ui.Context, src *shareSource, auth community.AuthStatus, signedIn, anonymous bool) {
	t := tokens(c)
	// Reserve space for the full handle in both modes so switching attribution keeps the controls in place.
	attribution := trf(c, "reports.community.public_attribution", "login", auth.GitHubLogin)
	nameWidth, _ := c.MeasureText(0, ui.Span{Text: attribution, Size: t.Type.Caption})
	width := max(c.Theme().Rem(18), nameWidth+shareIconWidth+t.Density.Stack)
	ui.Row(c).AlignItems(ui.Center).Gap(t.Density.Stack).Grow(1).Basis(width).MinWidth(0).MaxWidthPercent(100).Children(func() {
		shareIcon(c, remixicon.Globe, t.Color.FgSecondary)
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			hWrapCenter(c, t.Density.Row, func() {
				heading(c, tr(c, "reports.community.heading"), 3).Shrink(0)
				if signedIn && !anonymous {
					secondaryCaption(c, attribution).MaxWidthPercent(100)
				}
			}).FillWidth().MinWidth(0)
			switch {
			case src.svgCount > 0:
				secondaryCaption(c, trf(c, "reports.community.includes_svg", "count", src.svgCount))
			case src.svg:
				secondaryCaption(c, tr(c, "reports.community.svg_gallery"))
			case anonymous:
				secondaryCaption(c, tr(c, "reports.community.summary_anonymous"))
			default:
				secondaryCaption(c, tr(c, pick(signedIn, "reports.community.summary", "reports.community.signed_out")))
			}
		})
	})
}

func leadingIconButtonMinWidth(c *ui.Context, labels ...string) float32 {
	m := tactileButtonMetricsFor(c, sizeMD)
	chrome := m.IconPaddingX + m.PaddingX + m.Border*2 + m.IconSize + m.IconGap + 2
	var maxW float32
	for _, lbl := range labels {
		w, _ := c.MeasureText(0, ui.Span{Text: lbl, Size: m.LabelSize, Weight: 600})
		if cand := float32(math.Ceil(float64(w))) + chrome; cand > maxW {
			maxW = cand
		}
	}
	return maxW
}

func buttonMinWidthForLabels(c *ui.Context, size controlSize, labels ...string) float32 {
	m := tactileButtonMetricsFor(c, size)
	chrome := tactileButtonHorizontalChrome(components.ButtonPrimary, m) + 2
	var maxW float32
	for _, lbl := range labels {
		w, _ := c.MeasureText(0, ui.Span{Text: lbl, Size: m.LabelSize, Weight: 600})
		if cand := float32(math.Ceil(float64(w))) + chrome; cand > maxW {
			maxW = cand
		}
	}
	return maxW
}

func (s *viewState) renderShareControls(c *ui.Context, src *shareSource, key shareKey, share *shareState, compact bool) {
	segmentedControl(c, tr(c, "reports.community.visibility_label"), &share.visibility, []components.NativeSelectOption[string]{
		{Value: "public", Label: tr(c, "reports.community.visibility_public"), Disabled: share.busy},
		{Value: "anonymous", Label: tr(c, "reports.community.visibility_anonymous"), Disabled: share.busy},
	})
	tooLong := community.NoteUnits(share.note) > community.MaxNoteUnits
	shareNoteToggle(c, share, compact, tooLong)
	s.renderShareSubmitButton(c, src, key, share, tooLong)
}

func (s *viewState) renderShareSubmitButton(c *ui.Context, src *shareSource, key shareKey, share *shareState, tooLong bool) {
	m := tactileButtonMetricsFor(c, sizeMD)
	idleLabel := tr(c, pick(share.problem != "", "reports.community.retry", "reports.community.share_button"))
	busyLabel := tr(c, "reports.community.submitting")
	submitMinW := leadingIconButtonMinWidth(c, tr(c, "reports.community.share_button"), tr(c, "reports.community.retry"))
	b := styleButtonSize(c, components.Button(c.Key("community-share-submit-"+key.manifest), "", components.ButtonPrimary), sizeMD).
		MinWidth(submitMinW)
	fg, _, _, _ := applyTactileButtonMaterial(c, b, tactileButtonTokensFor(components.ButtonPrimary, c.Theme().Dark), m)
	showSpinner := delayedVisible(c, b, "share-submit-spinner", share.busy)
	busyHold := share.busy || showSpinner
	b.Label(pick(busyHold, busyLabel, idleLabel)).Justify(ui.Center).AlignItems(ui.Center).Disabled(tooLong || busyHold)
	if showSpinner {
		applyButtonOpticalPaddingWithMetrics(b, m, buttonIconNone)
		b.Children(func() {
			dotLoader(c, dots.PatternSpinner, m.IconSize, fg, busyLabel)
		})
		return
	}
	applyButtonOpticalPaddingWithMetrics(b, m, buttonIconLeading)
	b.Children(func() {
		hCenter(c, m.IconGap, func() {
			remixicon.Icon(c, remixicon.CircleArrowUp, m.IconSize, fg, b)
			ui.Text(c, idleLabel).FontSize(m.LabelSize).FontWeight(600).SingleLine()
		})
	})
	if b.Clicked() && !tooLong && !busyHold {
		s.submitCommunityShare(src, key, share)
	}
}

func shareNoteToggle(c *ui.Context, share *shareState, compact, tooLong bool) {
	label := tr(c, "reports.community.add_note")
	if share.noteOpen {
		label = tr(c, "reports.community.hide_note")
	} else if strings.TrimSpace(share.note) != "" {
		label = tr(c, "reports.community.edit_note")
	}
	var btn ui.Element
	if compact {
		btn = cardGhostIconButton(c, remixicon.MessageSquare, label)
	} else {
		minW := leadingIconButtonMinWidth(c, tr(c, "reports.community.add_note"), tr(c, "reports.community.hide_note"), tr(c, "reports.community.edit_note"))
		btn = leadingIconButton(c, components.ButtonGhost, remixicon.MessageSquare, label).MinWidth(minW)
	}
	disabled := tooLong || share.busy
	if btn.Expanded(share.noteOpen).Disabled(disabled).Clicked() && !disabled {
		share.noteOpen = !share.noteOpen
	}
}

func renderShareNote(c *ui.Context, share *shareState) {
	t := tokens(c)
	counterMinW := tabularSampleWidth(c, fmt.Sprintf("%d / %d", community.MaxNoteUnits, community.MaxNoteUnits), t.Type.Caption, 400)
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Density.Stack).Children(func() {
		field := studioTextBox(c, &share.note).Label(tr(c, "reports.community.note_label")).
			Placeholder(tr(c, "reports.community.note_placeholder")).Grow(1).MinWidth(0).AutoFocus()
		units := community.NoteUnits(share.note)
		var counter ui.Element
		ui.Row(c).MinWidth(counterMinW).Shrink(0).Justify(ui.End).Children(func() {
			counter = captionNum(c, fmt.Sprintf("%d / %d", units, community.MaxNoteUnits)).SingleLine()
			if units > community.MaxNoteUnits {
				counter.TextColor(stateScale(c, stateDanger).Fg)
			}
		})
		field.DescribedBy(counter)
	})
}

func renderShareReceipt(c *ui.Context, res community.SubmitResult, auth community.AuthStatus) {
	t := tokens(c)
	title := tr(c, pick(res.Outcome == "duplicate", "reports.community.status_duplicate", "reports.community.status_created"))
	kind, icon := stateSuccess, remixicon.CircleCheck
	var status string
	switch res.Status {
	case "pending":
		status = tr(c, "reports.community.pending")
	case "approved":
		status = tr(c, "reports.community.approved")
	case "rejected":
		status, kind, icon = tr(c, "reports.community.rejected"), stateWarning, remixicon.CircleAlert
	}
	hWrapCenter(c, t.Density.Row, func() {
		hCenter(c, t.Density.Stack, func() {
			shareIcon(c, icon, stateScale(c, kind).Fg)
			ui.Text(c, title).FontWeight(600).TextColor(t.Color.FgPrimary)
		})
		if status != "" {
			smBadge(c, status, pick(res.Status == "pending", stateNeutral, kind), badgeSoft)
		}
		if res.Visibility == "anonymous" {
			secondaryCaption(c, tr(c, "reports.community.visibility_anonymous"))
		} else if res.Visibility == "public" && auth.GitHubLogin != "" {
			secondaryCaption(c, "@"+auth.GitHubLogin)
		}
		ui.Box(c).Grow(1)
		shareWorkspaceButton(c, auth.WorkspaceURL)
	}).FillWidth()
}

func shareWorkspaceButton(c *ui.Context, url string) {
	if trailingIconButton(c, components.ButtonSecondary, tr(c, "reports.community.open_me"), remixicon.ArrowUpRight).Clicked() {
		c.OpenURLThen(url, nil)
	}
}
