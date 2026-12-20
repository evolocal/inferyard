package pages

import (
	"cmp"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func updateDotSpec(st core.UpdateState) (dots.PatternName, float64, style.Color, bool) {
	t := design.TokensOf()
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
		return "", 0, style.Transparent, false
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

func (s *viewState) updateSettingCLIStatus() (string, design.StateKind, bool) {
	if ver := strings.TrimPrefix(strings.TrimSpace(emptyText(s.ready.CLI.Version)), "v"); ver != "" {
		outdated := s.ready.CLI.Status == "outdated"
		key := pick(!outdated && s.ready.CLI.Source == "builtin", "common.builtin_core_version", "common.cli_version")
		return trf(key, "version", ver), pick(outdated, design.StateWarning, design.StateNeutral), outdated
	}
	if s.ready.CLI.Status == "not_found" {
		return tr("update.cli_not_installed"), design.StateWarning, true
	}
	return "", design.StateNeutral, false
}

func (s *viewState) updateSettingRow() {
	st, t := s.currentUpdateState(), design.TokensOf()
	versionText := tr("update.current_version") + " v" + strings.TrimPrefix(st.CurrentVersion, "v")
	cliText, cliKind, cliHighlighted := s.updateSettingCLIStatus()
	statusText, statusKind := updateSettingsStatusFor(design.ContextLocale(), st)
	checkingOrBusy := s.updateRPCBusy || st.State == core.UpdateChecking || st.State == core.UpdateDownloading ||
		st.State == core.UpdateVerifying || st.State == core.UpdateApplying
	hasUpdateDetail := st.Release != nil || st.State == core.UpdateReadyToApply || st.State == core.UpdateError

	outerRow := ui.Row().Key("update-setting-row").Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Section), sizeHeightTransition())
	outerW := containerWidth(outerRow, 0)
	subFallback := pick(outerW >= 480, max(float32(180), outerW-260-t.Space.Rel.Section), outerW)
	outerRow.Children(func() {
		lineH := captionLineHeight()
		ui.Column().Style(style.Grow(1), style.MinWidth(180), style.MaxWidth(style.Percent(100)), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			balancedText(tr("update.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
			subRow := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
			sep := pick(compactForWidth(containerWidth(subRow, subFallback), 420), "", "· ")
			subRow.Children(func() {
				verEl := captionNum(versionText).Style(style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(verEl, versionText, versionText, t.Type.Caption, false)
				if cliText != "" {
					cliColor := pick(cliHighlighted, design.TokensOf().State.ForKind(cliKind), t.Color.FgSecondary)
					cliDisplay := sep + cliText
					cliEl := ui.Text(cliDisplay).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(cliColor), style.MinWidth(0), style.SingleLine(true))
					design.TooltipIfTruncated(cliEl, cliDisplay, cliText, t.Type.Caption, false)
				}
			})
			ui.Box().Key("update-setting-status-slot").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(lineH), style.Align(style.Start), style.Justify(style.Center)).Children(func() {
				if statusText != "" {
					stEl := ui.Text(statusText).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(design.TokensOf().State.ForKind(statusKind)), style.MinWidth(0), style.SingleLine(true))
					design.TooltipIfTruncated(stEl, statusText, statusText, t.Type.Caption, false)
				} else {
					ui.Box().Style(style.Height(lineH))
				}
			})
		})
		ui.Row().Key("update-setting-actions").Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).
			Children(func() {
				if hasUpdateDetail {
					ui.Box().Key("update-setting-view-btn").Style(style.NoShrink(true), collapseTransition()).Children(func() {
						outlineButton(tr("update.action.view")).OnClick(func() { s.updateDialogOpen = true; s.notify() })
					})
				}
				ui.Box().Key("update-setting-check-btn").Style(style.NoShrink(true)).Children(func() {
					button(tr("update.action.check")).Disabled(checkingOrBusy).OnClick(func() {
						s.updateDialogOpen = true
						s.triggerUpdateCheck()
						s.notify()
					})
				})
				ui.Box().Key("update-setting-changelog-btn").Style(style.NoShrink(true)).Children(func() {
					updateExternalButton(tr("update.prompt.view_changelog")).OnClick(func() { s.openUpdateURL(updateChangelogURL(st)) })
				})
			})
	})
}

func updateExternalButton(label string) ui.Element {
	return trailingIconButton(design.ButtonOutline, label, remixicon.ArrowUpRight).Style(style.Cursor(style.CursorPointer))
}

func (s *viewState) updateChangelogCard(st core.UpdateState) {
	releaseURL := updateReleaseURL(st.Release)
	if releaseURL == "" {
		return
	}
	t := design.TokensOf()
	ver := strings.TrimPrefix(strings.TrimSpace(st.Release.Version), "v")
	title := tr("update.changelog.title")
	if ver != "" {
		title = trf("update.changelog.title_version", "version", ver)
	}
	subtitle := tr("update.changelog.subtitle")
	if published := formatReleasePublishedDate(st.Release.PublishedAt); published != "" {
		subtitle = trf("update.changelog.subtitle_dated", "date", published)
	}
	design.ApplyMaterial(ui.Row().Key("update-changelog-card").Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX)), design.MaterialSunken).Children(func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			design.Icon(remixicon.FileText).Style(style.Width(15), style.Height(15), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			vGrow(t.Space.Rel.Atomic, func() {
				balancedText(title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
				prettyText(subtitle).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			})
		})
		updateExternalButton(tr("update.action.open_release")).OnClick(func() { s.openUpdateURL(releaseURL) })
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

func (s *viewState) renderUpdateReadyApplyButton(stopAndInstall bool) {
	label := tr(pick(stopAndInstall, "update.action.stop_and_install", "update.action.update_and_restart"))
	variant := pick(stopAndInstall, design.ButtonGhost, design.ButtonPrimary)
	btn := morphingLabelButton("update-apply-btn", variant, design.SizeMD, label).Disabled(s.updateRPCBusy)
	if stopAndInstall {
		applyUpdateDangerFace(btn)
	}
	btn.OnClick(func() { s.triggerUpdateApply(stopAndInstall); s.notify() })
}

func (s *viewState) renderUpdateDialogFooter(st core.UpdateState, workloads core.UpdateActiveWorkloads) {
	t := design.TokensOf()
	switch st.State {
	case core.UpdateIdle, core.UpdateUpToDate, core.UpdateChecking, core.UpdateAvailable, core.UpdateDownloading, core.UpdateError:
		ui.Box().Key("update-footer-dismiss").Style(style.NoShrink(true)).Children(func() {
			button(tr("common.close")).OnClick(func() { s.updateDialogOpen = false; s.notify() })
		})
	case core.UpdateReadyToApply:
		ui.Box().Key("update-footer-dismiss").Style(style.NoShrink(true)).Children(func() {
			button(tr("update.action.later")).OnClick(func() { s.updateDialogOpen = false; s.notify() })
		})
	}
	ui.Box().Style(style.Grow(1), style.MinHeight(t.Control.MD))
	footerActionRow := func(children func()) {
		ui.Row().Key("update-footer-actions").Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), siblingPositionTransition()).Children(children)
	}
	switch st.State {
	case core.UpdateIdle, core.UpdateUpToDate:
		footerActionRow(func() {
			updateExternalButton(tr("update.prompt.view_changelog")).OnClick(func() { s.openUpdateURL(core.DefaultReleasesURL) })
			primaryButton(tr("update.action.check")).Disabled(s.updateRPCBusy).OnClick(func() { s.triggerUpdateCheck(); s.notify() })
		})
	case core.UpdateAvailable:
		if updateCanSelfUpdateRelease(st) {
			footerActionRow(func() {
				primaryButton(tr("update.action.update_now")).OnClick(func() { s.triggerUpdateStart(); s.notify() })
			})
		}
	case core.UpdateDownloading:
		footerActionRow(func() {
			button(tr("common.action.cancel_download")).OnClick(func() { s.triggerUpdateCancel(); s.notify() })
		})
	case core.UpdateVerifying:
		footerActionRow(func() {
			button(tr("common.cancel")).OnClick(func() { s.triggerUpdateCancel(); s.notify() })
		})
	case core.UpdateReadyToApply:
		footerActionRow(func() {
			s.renderUpdateReadyApplyButton(workloads.Any())
		})
	case core.UpdateError:
		footerActionRow(func() {
			if st.FallbackPath != "" {
				outlineButton(tr("update.action.open_package")).OnClick(func() { s.openUpdatePath(st.FallbackPath) })
			}
			primaryButton(tr("common.retry")).Disabled(s.updateRPCBusy).OnClick(func() { s.triggerUpdateRetry(); s.notify() })
		})
	}
}

func renderUpdateDialogHeader(st core.UpdateState, title string) {
	t := design.TokensOf()
	hRow(t.Space.Rel.Tight, func() {
		ui.Box().Style(style.Width(18), style.Height(18), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			if pat, val, dotCol, ok := updateDotSpec(st); ok {
				design.DotMatrix(design.DotMatrixOptions{
					Key: "update-dialog-status-dots", Pattern: pat, Lattice: dots.LatticeCircle,
					Size: 18, Grid: design.DotStatusGrid(18), Color: dotCol, Value: val,
					Enter: true, Morph: dots.MorphFly, Decorative: true,
				})
			}
		})
		titleEl := heading(title, 2).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true))
		design.TooltipIfTruncated(titleEl, title, title, t.Type.CardTitle, true)
		curVer := "v" + strings.TrimPrefix(st.CurrentVersion, "v")
		if st.Release != nil {
			smBadge(curVer+" → v"+st.Release.Version, design.StateActive, badgeSoft)
		} else {
			smBadge(curVer, design.StateNeutral, badgeSoft)
		}
	}).Style(style.MinWidth(0))
}

func renderUpdateDialogStateBody(st core.UpdateState) {
	t := design.TokensOf()
	switch st.State {
	case core.UpdateIdle, core.UpdateUpToDate:
		prettyText(tr(pick(st.State == core.UpdateUpToDate, "update.dialog.up_to_date_msg", "update.dialog.idle_msg"))).Style(style.TextColor(t.Color.FgSecondary))
	case core.UpdateChecking:
		progressBar(-1, tr("update.progress.checking"))
		prettyText(tr("update.dialog.checking_msg")).Style(style.TextColor(t.Color.FgSecondary))
	case core.UpdateAvailable:
		if !st.CanSelfUpdate && st.SelfUpdateBlock != "" {
			compactNotice(design.StateInfo, st.SelfUpdateBlock)
		}
	case core.UpdateDownloading:
		progressBar(progressValue(st.DownloadedBytes, st.TotalBytes), tr("update.progress.downloading"))
		captionNum(formatUpdateProgress(st))
	case core.UpdateVerifying:
		progressBar(-1, tr("update.progress.verifying"))
		secondaryCaption(tr("update.dialog.verifying_msg"))
	case core.UpdateReadyToApply:
		progressBar(1, tr("update.progress.downloading"))
		if statusText, statusKind := updateSettingsStatusFor(design.ContextLocale(), st); statusText != "" {
			ui.Text(statusText).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(design.TokensOf().State.ForKind(statusKind)))
		}
	case core.UpdateApplying:
		progressBar(-1, tr("update.progress.applying"))
		secondaryCaption(tr("update.status.applying"))
	case core.UpdateError:
		compactNotice(design.StateDanger, cmp.Or(st.ErrorMessage, tr("update.dialog.error_fallback")))
	}
}

func (s *viewState) updateDialog() {
	st, loc := s.currentUpdateState(), design.ContextLocale()
	title := tr("update.title")
	studioDialogWidth(&s.updateDialogOpen, design.DialogOptions{
		Label:                title,
		DisableBackdropClose: st.State == core.UpdateApplying,
		DisableEscapeClose:   st.State == core.UpdateApplying,
	}, currentTheme().Space(125), func(panel ui.Element) {
		panel.Key("update-dialog")
		workloads := s.effectiveUpdateWorkloads()
		t := design.TokensOf()
		design.DialogScrollScaffold("update-dialog-scroll",
			func() { renderUpdateDialogHeader(st, title) },
			func() {
				collapseReveal("update-changelog-wrap", updateReleaseURL(st.Release) != "", 0, func() {
					s.updateChangelogCard(st)
				})
				compactNoticeReveal("update-workloads-wrap", updateStateShowsWorkloads(st, workloads), 0, design.StateWarning, formatUpdateWorkloadWarningFor(loc, workloads))
				ui.Column().Key("update-dialog-state-body").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(max(float32(80), captionLineHeight()*4)), style.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
					renderUpdateDialogStateBody(st)
				})
			},
			func() { s.renderUpdateDialogFooter(st, workloads) },
		)
	})
}

func applyUpdateDangerFace(b ui.Element) {
	c := ui.Current()
	theme, t := c.Theme(), design.TokensOf()
	danger := t.State.Danger
	if bp := design.PaletteFor(theme.Dark).Buttons; bp.DangerBg.A > 0 && !c.Preferences().HighContrast {
		b.Style(style.Background(bp.DangerBg), style.TextColor(bp.DangerFg), style.BorderWidth(1), style.BorderColor(bp.DangerBorder))
		design.ApplyDeferredButtonFace(b, t.Radius.Control, bp.DangerHover, bp.DangerPressed, bp.DangerBorder, bp.DangerBorder)
		return
	}
	bdr := danger.Alpha(.7)
	b.Style(style.Background(theme.Surface.Mix(danger, .10)), style.TextColor(danger.Mix(theme.Text, .2)), style.BorderWidth(1), style.BorderColor(bdr))
	design.ApplyDeferredButtonFace(b, t.Radius.Control, theme.Surface.Mix(danger, .18), theme.Surface.Mix(danger, .28), bdr, bdr)
}
