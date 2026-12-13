package pages

import (
	"cmp"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func updateDotSpec(c *ui.Context, st core.UpdateState) (dots.PatternName, float64, ui.Color, bool) {
	t := tokens(c)
	switch st.State {
	case core.UpdateChecking:
		return dots.PatternRadar, 0, t.Color.Active.Solid, true
	case core.UpdateDownloading:
		if v := progressValue(st.DownloadedBytes, st.TotalBytes); v >= 0 {
			return dots.PatternProgressRing, v, t.Color.Active.Solid, true
		}
		return dots.PatternOrbit, 0, t.Color.Active.Solid, true
	case core.UpdateVerifying:
		return dots.PatternScan, 0, t.Color.Active.Solid, true
	case core.UpdateApplying:
		return dots.PatternOrbit, 0, t.Color.Active.Solid, true
	case core.UpdateAvailable:
		return dots.PatternCheck, 0, t.Color.Active.Solid, true
	case core.UpdateReadyToApply, core.UpdateUpToDate:
		return dots.PatternCheck, 0, t.Color.Success.Solid, true
	case core.UpdateError:
		return dots.PatternCross, 0, t.Color.Danger.Solid, true
	default:
		return "", 0, ui.Color{}, false
	}
}

func (s *viewState) currentUpdateState() core.UpdateState {
	st := s.updateState
	st.CurrentVersion = cmp.Or(st.CurrentVersion, core.Version)
	st.State = cmp.Or(st.State, core.UpdateIdle)
	return st
}

func (s *viewState) effectiveUpdateWorkloads() core.UpdateActiveWorkloads {
	w := s.updateState.Workloads
	if q := s.queueActivity(); q.active() {
		w.ActiveRuns = max(w.ActiveRuns, q.running+q.waiting)
	}
	w.ActiveDownloads = max(w.ActiveDownloads, s.activeDownloadCount())
	return w
}

func (s *viewState) updateHeaderBadge(c *ui.Context) {
	s.updateHeaderBadgeCompact(c, false)
}

func (s *viewState) updateHeaderBadgeCompact(c *ui.Context, compact bool) {
	st := s.currentUpdateState()
	label, kind, icon, animated := updateBadgePresentationFor(contextLocale(c), st)
	if label == "" {
		return
	}
	t, color, iconSlot := tokens(c), stateColor(c, kind), c.Theme().Space(4)
	if compact {
		sz := headerControlSize(c)
		b := components.Button(c.Key("update-header-badge"), "", components.ButtonGhost).
			Size(sz, sz).Padding(0).Radius(max(t.Radius.SM, t.Radius.Control-1)).
			AlignItems(ui.Center).Justify(ui.Center).
			Transition(collapseTransition(c)).Label(label)
		b.Children(func() {
			if animated {
				if pat, val, dotCol, ok := updateDotSpec(c, st); ok {
					dotProgressMorph(c, "update-header-dots", pat, val, 14, dotCol, "")
				}
			} else {
				components.Icon(c, icon).Size(iconSlot, iconSlot).TextColor(color)
			}
		})
		studioTooltip(c, b, label)
		b.OnClick(func() { s.updateDialogOpen = true })
		return
	}
	var maxLabelW float32
	for _, sample := range []string{
		label,
		tr(c, "update.badge.downloading"),
		trf(c, "update.badge.downloading_pct", "pct", 100),
		tr(c, "update.badge.verifying"),
		tr(c, "update.badge.applying"),
		tr(c, "update.badge.ready"),
		trf(c, "update.badge.ready_version", "version", "0.0.00"),
	} {
		maxLabelW = max(maxLabelW, tabularSampleWidth(c, sample, t.Type.Caption, 400))
	}
	b := components.Button(c.Key("update-header-badge"), "", components.ButtonGhost).
		Height(headerControlSize(c)).Padding(0, t.Density.Row, 0, max(4, t.Density.Row-2)).Radius(max(t.Radius.SM, t.Radius.Control-1)).
		MinWidth(maxLabelW + iconSlot + t.Density.Tight + t.Density.Row*2).
		Transition(collapseTransition(c)).Label(label)
	b.Children(func() {
		hCenter(c, t.Density.Tight, func() {
			ui.Box(c).Size(iconSlot, iconSlot).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				if animated {
					if pat, val, dotCol, ok := updateDotSpec(c, st); ok {
						dotProgressMorph(c, "update-header-dots", pat, val, 14, dotCol, "")
					}
				} else {
					components.Icon(c, icon).Size(iconSlot, iconSlot).TextColor(color)
				}
			})
			ui.Text(c, label).FontSize(t.Type.Caption).FontFeatures("tnum").SingleLine().TextColor(color)
		})
	})
	b.OnClick(func() { s.updateDialogOpen = true })
}

func (s *viewState) updateSettingCLIStatus(c *ui.Context) (string, stateKind, bool) {
	if ver := strings.TrimPrefix(strings.TrimSpace(emptyText(s.ready.CLI.Version)), "v"); ver != "" {
		outdated := s.ready.CLI.Status == "outdated"
		key := pick(!outdated && s.ready.CLI.Source == "builtin", "common.builtin_core_version", "common.cli_version")
		return trf(c, key, "version", ver), pick(outdated, stateWarning, stateNeutral), outdated
	}
	if s.ready.CLI.Status == "not_found" {
		return tr(c, "update.cli_not_installed"), stateWarning, true
	}
	return "", stateNeutral, false
}

func (s *viewState) updateSettingRow(c *ui.Context) {
	st, t := s.currentUpdateState(), tokens(c)
	versionText := tr(c, "update.current_version") + " v" + strings.TrimPrefix(st.CurrentVersion, "v")
	cliText, cliKind, cliHighlighted := s.updateSettingCLIStatus(c)
	statusText, statusKind := updateSettingsStatusFor(contextLocale(c), st)
	checkingOrBusy := s.updateRPCBusy || st.State == core.UpdateChecking || st.State == core.UpdateDownloading ||
		st.State == core.UpdateVerifying || st.State == core.UpdateApplying
	hasUpdateDetail := st.Release != nil || st.State == core.UpdateReadyToApply || st.State == core.UpdateError

	outerRow := ui.Row(c.Key("update-setting-row")).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Density.Section).
		Transition(sizeHeightTransition(c))
	outerW := containerWidth(c, outerRow, 0)
	subFallback := pick(outerW >= 480, max(float32(180), outerW-260-t.Density.Section), outerW)
	outerRow.Children(func() {
		lineH := captionLineHeight(c)
		ui.Column(c).Grow(1).MinWidth(180).MaxWidthPercent(100).Gap(t.Density.Hairline).Children(func() {
			balancedText(c, tr(c, "update.title")).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary)
			subRow := ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Density.Row)
			sep := pick(compactForWidth(c, containerWidth(c, subRow, subFallback), 420), "", "· ")
			subRow.Children(func() {
				verEl := captionNum(c, versionText).MinWidth(0).SingleLine()
				studioTooltipIfTruncated(c, verEl, versionText, versionText, t.Type.Caption, false)
				if cliText != "" {
					cliColor := pick(cliHighlighted, stateColor(c, cliKind), t.Color.FgSecondary)
					cliDisplay := sep + cliText
					cliEl := ui.Text(c, cliDisplay).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(cliColor).MinWidth(0).SingleLine()
					studioTooltipIfTruncated(c, cliEl, cliDisplay, cliText, t.Type.Caption, false)
				}
			})
			ui.Box(c.Key("update-setting-status-slot")).FillWidth().MinWidth(0).MinHeight(lineH).AlignItems(ui.Start).Justify(ui.Center).Children(func() {
				if statusText != "" {
					stEl := ui.Text(c, statusText).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(stateColor(c, statusKind)).MinWidth(0).SingleLine()
					studioTooltipIfTruncated(c, stEl, statusText, statusText, t.Type.Caption, false)
				} else {
					ui.Box(c).Height(lineH)
				}
			})
		})
		ui.Row(c.Key("update-setting-actions")).MaxWidthPercent(100).MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Density.Row).
			Transition(siblingPositionTransition(c)).Children(func() {
			if hasUpdateDetail {
				ui.Box(c.Key("update-setting-view-btn")).Shrink(0).Transition(collapseTransition(c)).Children(func() {
					outlineButton(c, tr(c, "update.action.view")).OnClick(func() { s.updateDialogOpen = true })
				})
			}
			ui.Box(c.Key("update-setting-check-btn")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
				button(c, tr(c, "update.action.check")).Disabled(checkingOrBusy).OnClick(func() {
					s.updateDialogOpen = true
					s.triggerUpdateCheck()
				})
			})
			ui.Box(c.Key("update-setting-changelog-btn")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
				updateExternalButton(c, tr(c, "update.prompt.view_changelog")).OnClick(func() { s.openUpdateURL(c, updateChangelogURL(st)) })
			})
		})
	})
}

func updateExternalButton(c *ui.Context, label string) ui.Element {
	return trailingIconButton(c, components.ButtonOutline, label, remixicon.ArrowUpRight).Cursor(ui.CursorPointer)
}

func (s *viewState) updateChangelogCard(c *ui.Context, st core.UpdateState) {
	releaseURL := updateReleaseURL(st.Release)
	if releaseURL == "" {
		return
	}
	t := tokens(c)
	ver := strings.TrimPrefix(strings.TrimSpace(st.Release.Version), "v")
	title := tr(c, "update.changelog.title")
	if ver != "" {
		title = trf(c, "update.changelog.title_version", "version", ver)
	}
	subtitle := tr(c, "update.changelog.subtitle")
	if published := formatReleasePublishedDate(st.Release.PublishedAt); published != "" {
		subtitle = trf(c, "update.changelog.subtitle_dated", "date", published)
	}
	applyMaterial(c, ui.Row(c.Key("update-changelog-card")).FillWidth().Wrap().
		AlignItems(ui.Center).Gap(t.Density.Row).Padding(t.Density.Stack), materialSunken).Children(func() {
		ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Density.Row).Children(func() {
			components.Icon(c, remixicon.FileText).Size(15, 15).TextColor(t.Color.FgSecondary).Role(ui.RoleNone)
			vGrow(c, t.Density.Hairline, func() {
				balancedText(c, title).Bold().FontSize(t.Type.Body).TextColor(t.Color.FgPrimary)
				prettyText(c, subtitle).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
			})
		})
		updateExternalButton(c, tr(c, "update.action.open_release")).OnClick(func() { s.openUpdateURL(c, releaseURL) })
	})
}

func updateCanSelfUpdateRelease(st core.UpdateState) bool {
	return st.CanSelfUpdate && st.Release != nil && st.Release.AssetURL != "" && st.Release.ChecksumsURL != ""
}

func updateStateShowsWorkloads(st core.UpdateState, workloads core.UpdateActiveWorkloads) bool {
	if !workloads.Any() {
		return false
	}
	switch st.State {
	case core.UpdateAvailable, core.UpdateDownloading, core.UpdateVerifying, core.UpdateReadyToApply:
		return true
	default:
		return false
	}
}

func (s *viewState) renderUpdateReadyApplyButton(c *ui.Context, stopAndInstall bool) {
	label := tr(c, pick(stopAndInstall, "update.action.stop_and_install", "update.action.update_and_restart"))
	variant := pick(stopAndInstall, components.ButtonGhost, components.ButtonPrimary)
	btn := morphingLabelButton(c, "update-apply-btn", variant, sizeMD, label).Disabled(s.updateRPCBusy)
	if stopAndInstall {
		applyUpdateDangerFace(c, btn)
	}
	btn.OnClick(func() { s.triggerUpdateApply(stopAndInstall) })
}

func (s *viewState) renderUpdateDialogFooter(c *ui.Context, st core.UpdateState, workloads core.UpdateActiveWorkloads) {
	t := tokens(c)
	switch st.State {
	case core.UpdateIdle, core.UpdateUpToDate, core.UpdateChecking, core.UpdateAvailable, core.UpdateDownloading, core.UpdateError:
		ui.Box(c.Key("update-footer-dismiss")).Shrink(0).Children(func() {
			button(c, tr(c, "common.close")).OnClick(func() { s.updateDialogOpen = false })
		})
	case core.UpdateReadyToApply:
		ui.Box(c.Key("update-footer-dismiss")).Shrink(0).Children(func() {
			button(c, tr(c, "update.action.later")).OnClick(func() { s.dismissUpdateReadyPrompt(st) })
		})
	}
	ui.Box(c).Grow(1).MinHeight(t.Control.MD)
	switch st.State {
	case core.UpdateIdle, core.UpdateUpToDate:
		ui.Row(c.Key("update-footer-actions")).Shrink(0).AlignItems(ui.Center).Gap(t.Density.Row).
			Transition(siblingPositionTransition(c)).Children(func() {
			updateExternalButton(c, tr(c, "update.prompt.view_changelog")).OnClick(func() { s.openUpdateURL(c, core.DefaultReleasesURL) })
			primaryButton(c, tr(c, "update.action.check")).Disabled(s.updateRPCBusy).OnClick(s.triggerUpdateCheck)
		})
	case core.UpdateAvailable:
		if updateCanSelfUpdateRelease(st) {
			ui.Row(c.Key("update-footer-actions")).Shrink(0).AlignItems(ui.Center).Gap(t.Density.Row).
				Transition(siblingPositionTransition(c)).Children(func() {
				primaryButton(c, tr(c, "update.action.update_now")).OnClick(s.triggerUpdateStart)
			})
		}
	case core.UpdateDownloading:
		ui.Row(c.Key("update-footer-actions")).Shrink(0).AlignItems(ui.Center).Gap(t.Density.Row).
			Transition(siblingPositionTransition(c)).Children(func() {
			button(c, tr(c, "common.action.cancel_download")).OnClick(s.triggerUpdateCancel)
		})
	case core.UpdateVerifying:
		ui.Row(c.Key("update-footer-actions")).Shrink(0).AlignItems(ui.Center).Gap(t.Density.Row).
			Transition(siblingPositionTransition(c)).Children(func() {
			button(c, tr(c, "common.cancel")).OnClick(s.triggerUpdateCancel)
		})
	case core.UpdateReadyToApply:
		ui.Row(c.Key("update-footer-actions")).Shrink(0).AlignItems(ui.Center).Gap(t.Density.Row).
			Transition(siblingPositionTransition(c)).Children(func() {
			s.renderUpdateReadyApplyButton(c, workloads.Any())
		})
	case core.UpdateError:
		ui.Row(c.Key("update-footer-actions")).Shrink(0).AlignItems(ui.Center).Gap(t.Density.Row).
			Transition(siblingPositionTransition(c)).Children(func() {
			if st.FallbackPath != "" {
				outlineButton(c, tr(c, "update.action.open_package")).OnClick(func() { s.openUpdatePath(st.FallbackPath) })
			}
			primaryButton(c, tr(c, "common.retry")).Disabled(s.updateRPCBusy).OnClick(s.triggerUpdateRetry)
		})
	}
}

func renderUpdateDialogHeader(c *ui.Context, st core.UpdateState, title string) {
	t := tokens(c)
	hRow(c, t.Density.Row, func() {
		ui.Box(c).Size(18, 18).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if pat, val, dotCol, ok := updateDotSpec(c, st); ok {
				dotMatrix(c, dotMatrixOptions{
					Key: "update-dialog-status-dots", Pattern: pat, Lattice: dots.LatticeCircle,
					Size: 18, Grid: dotStatusGrid(18), Color: dotCol, Value: val,
					Enter: true, Morph: dots.MorphFly, Decorative: true,
				})
			}
		})
		titleEl := heading(c, title, 2).Grow(1).MinWidth(0).SingleLine()
		studioTooltipIfTruncated(c, titleEl, title, title, t.Type.CardTitle, true)
		curVer := "v" + strings.TrimPrefix(st.CurrentVersion, "v")
		if st.Release != nil {
			smBadge(c, curVer+" → v"+st.Release.Version, stateActive, badgeSoft)
		} else {
			smBadge(c, curVer, stateNeutral, badgeSoft)
		}
	}).MinWidth(0)
}

func renderUpdateDialogStateBody(c *ui.Context, st core.UpdateState) {
	t := tokens(c)
	switch st.State {
	case core.UpdateIdle, core.UpdateUpToDate:
		prettyText(c, tr(c, pick(st.State == core.UpdateUpToDate, "update.dialog.up_to_date_msg", "update.dialog.idle_msg"))).TextColor(t.Color.FgSecondary)
	case core.UpdateChecking:
		progressBar(c, -1, tr(c, "update.progress.checking"))
		prettyText(c, tr(c, "update.dialog.checking_msg")).TextColor(t.Color.FgSecondary)
	case core.UpdateAvailable:
		if !st.CanSelfUpdate && st.SelfUpdateBlock != "" {
			compactNotice(c, stateInfo, st.SelfUpdateBlock)
		}
	case core.UpdateDownloading:
		progressBar(c, progressValue(st.DownloadedBytes, st.TotalBytes), tr(c, "update.progress.downloading"))
		captionNum(c, formatUpdateProgress(st))
	case core.UpdateVerifying:
		progressBar(c, -1, tr(c, "update.progress.verifying"))
		secondaryCaption(c, tr(c, "update.dialog.verifying_msg"))
	case core.UpdateApplying:
		progressBar(c, -1, tr(c, "update.progress.applying"))
		secondaryCaption(c, tr(c, "update.status.applying"))
	case core.UpdateError:
		compactNotice(c, stateDanger, cmp.Or(st.ErrorMessage, tr(c, "update.dialog.error_fallback")))
	}
}

func (s *viewState) updateDialog(c *ui.Context) {
	st, loc := s.currentUpdateState(), contextLocale(c)
	title := tr(c, "update.title")
	c.Key("update-dialog")
	studioDialog(c, &s.updateDialogOpen, components.DialogOptions{
		Label:                title,
		DisableBackdropClose: st.State == core.UpdateApplying,
		DisableEscapeClose:   st.State == core.UpdateApplying,
	}, func(panel ui.Element) {
		panel.Width(c.Theme().Space(125)).MaxWidthPercent(92)
		workloads := s.effectiveUpdateWorkloads()
		t := tokens(c)
		design.DialogScrollScaffold(c, "update-dialog-scroll",
			func() { renderUpdateDialogHeader(c, st, title) },
			func() {
				collapseReveal(c, "update-changelog-wrap", updateReleaseURL(st.Release) != "", 0, func() {
					s.updateChangelogCard(c, st)
				})
				compactNoticeReveal(c, "update-workloads-wrap", updateStateShowsWorkloads(st, workloads), 0, stateWarning, formatUpdateWorkloadWarningFor(loc, workloads))
				ui.Column(c.Key("update-dialog-state-body")).FillWidth().MinWidth(0).
					MinHeight(max(float32(80), captionLineHeight(c)*4)).Gap(t.Density.Stack).
					Transition(sizeHeightTransition(c)).Children(func() {
					renderUpdateDialogStateBody(c, st)
				})
			},
			func() { s.renderUpdateDialogFooter(c, st, workloads) },
		)
	})
}

func applyUpdateDangerFace(c *ui.Context, b ui.Element) {
	theme, t := c.Theme(), tokens(c)
	danger := t.State.Danger
	if bp := paletteFor(c, theme.Dark).Buttons; bp.DangerBg.A > 0 && !c.Preferences().HighContrast {
		b.Background(bp.DangerBg).TextColor(bp.DangerFg).Border(1, bp.DangerBorder)
		applyDeferredButtonFace(b, t.Radius.Control, bp.DangerHover, bp.DangerPressed, bp.DangerBorder, bp.DangerBorder)
		return
	}
	bdr := danger.Alpha(.7)
	b.Background(theme.Surface.Mix(danger, .10)).TextColor(danger.Mix(theme.Text, .2)).Border(1, bdr)
	applyDeferredButtonFace(b, t.Radius.Control, theme.Surface.Mix(danger, .18), theme.Surface.Mix(danger, .28), bdr, bdr)
}
