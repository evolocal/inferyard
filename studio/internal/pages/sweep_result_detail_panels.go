package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func sweepDetailSurfaceAttrs(onSurface bool) []style.Attr {
	t := design.TokensOf()
	attrs := []style.Attr{
		style.Radius(t.Radius.Control),
		style.Background(pick(onSurface, t.Color.Surface, t.Color.Sunken)),
	}
	if currentPreferences().HighContrast {
		attrs = append(attrs, style.BorderWidth(1), style.BorderColor(t.Color.BorderStrong))
	}
	return attrs
}

func sweepDetailToggleIconButton(icon func() *ui.SVG, tip, ariaLabel string, open bool, onClick func()) {
	t := design.TokensOf()
	if open {
		scale := design.StateScale(design.StateActive)
		btn := cardSquareIconButtonR(icon, tip, cardSquareButtonStyle{
			size:          squareIconButtonSize(),
			rad:           t.Radius.SM,
			iconSize:      14,
			bg:            scale.SubtleBg,
			hoverBg:       scale.SubtleBg.Mix(t.Color.SurfaceHover, .35),
			pressedBg:     scale.SubtleBg.Mix(t.Color.SurfacePressed, .5),
			border:        scale.Border,
			hoverBorder:   scale.Solid,
			pressedBorder: scale.Solid,
			fg:            scale.Fg,
			hoverFg:       scale.Fg,
		})
		btn.Label(ariaLabel).Expanded(true).OnClick(onClick)
		return
	}
	outlineIconButton(icon, tip).Label(ariaLabel).Expanded(false).OnClick(onClick)
}

func (s *viewState) renderSweepCollapsibleCommandBar(key, cmdLine string, expanded *bool) {
	t, isOpen := design.TokensOf(), expanded != nil && *expanded
	cardInsetWell(ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip))).Style(style.Radius(t.Radius.Control)).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			design.Icon(remixicon.Code).Style(style.Width(13), style.Height(13), style.TextColor(t.Color.FgTertiary), style.NoShrink(true)).Role(ui.RoleNone)
			cmdEl := captionNum(cmdLine).Style(style.SingleLine(true), style.Grow(1), style.MinWidth(0))
			design.TooltipIfTruncated(cmdEl, cmdLine, cmdLine, t.Type.Caption, false)
			design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				if expanded != nil {
					cardGhostIconButton(pick(isOpen, remixicon.ChevronUp, remixicon.ChevronDown), tr(pick(isOpen, "sweep.action.hide_command", "sweep.action.show_command"))).
						Expanded(isOpen).OnClick(func() { *expanded = !isOpen; s.notify() })
				}
				cardGhostIconButton(remixicon.Copy, tr("services.params.cmd_copy")).OnClick(func() { s.copyUsageText(cmdLine); s.notify() })
			})
		}).Style(style.MinWidth(0), style.PaddingY(t.Space.Inset.ControlY), style.PaddingStart(t.Space.Inset.NestedX), style.PaddingEnd(t.Space.Inset.ControlY))
		collapseReveal(key+"-full", isOpen, 0, func() {
			cardDivider()
			ui.Box().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Background(t.Color.Surface)).Children(func() {
				ui.Text(cmdLine).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary)).Selectable()
			})
		})
	})
}

func (s *viewState) renderSweepCommandBar(key, cmdLine string, onSurface bool) {
	t := design.TokensOf()
	attrs := append([]style.Attr{
		style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Tight),
		style.PaddingY(t.Space.Inset.NestedY), style.PaddingStart(t.Space.Inset.NestedX), style.PaddingEnd(t.Space.Inset.NestedY),
	}, sweepDetailSurfaceAttrs(onSurface)...)
	ui.Row().Key(key).Style(attrs...).Children(func() {
		ui.Box().Style(style.NoShrink(true)).Children(func() {
			design.Icon(remixicon.Code).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
		})
		ui.Text(cmdLine).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0)).Selectable()
		cardGhostIconButton(remixicon.Copy, tr("services.params.cmd_copy")).Style(style.NoShrink(true)).OnClick(func() { s.copyUsageText(cmdLine); s.notify() })
	})
}

func renderSweepDetailLogPanel(key, title, body string) {
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	t := design.TokensOf()
	attrs := append([]style.Attr{style.Width(style.Fill), style.MinWidth(0), style.Overflow(style.Clip)}, sweepDetailSurfaceAttrs(true)...)
	ui.Column().Key(key).Style(attrs...).Children(func() {
		if title != "" {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
				design.Icon(remixicon.Code).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
				ui.Text(title).Style(style.FontSize(t.Type.ShellLabel), style.FontWeight(500), style.TextColor(t.Color.FgSecondary), style.SingleLine(true))
			})
			cardDivider()
		}
		scrollHost := ui.Column().Key("sweep-log-scroll-host-"+key).Style(style.Width(style.Fill), style.MaxHeight(180))
		scrollSt := ui.NewScrollState()
		scrollHost.Children(func() {
			sc := design.ScrollView(design.ScrollViewOptions{}).Key("sweep-log-scroll-"+key).
				Style(style.Width(style.Fill), style.MaxHeight(180)).TrackScroll(scrollSt).Scrollbars(false)
			sc.Children(func() {
				ui.Box().Style(style.Width(style.Fill), style.PaddingY(t.Space.Inset.NestedY), style.PaddingStart(t.Space.Inset.NestedX), style.PaddingEnd(max(t.Space.Inset.NestedX, scrollbarGutter))).Children(func() {
					ui.Text(body).
						Style(style.Font("monospace"), style.FontSize(currentTheme().Rem(0.86)), style.LineHeight(1.5), style.TextColor(t.Color.FgPrimary)).
						Selectable()
				})
			})
			design.RenderOverlayScrollbars(scrollHost, sc, design.OverlayScrollbarOptions{
				Key:          "sweep-log-" + key,
				Scroll:       scrollSt,
				Vertical:     true,
				HitZoneWidth: scrollbarGutter,
				SurfaceColor: t.Color.Surface,
			})
		})
	})
}

func renderSweepDetailError(item core.SweepItem) string {
	if (item.Status != core.SweepItemFailed && item.Status != core.SweepItemSmokeBlocked) || item.Error == nil {
		return ""
	}
	t := design.TokensOf()
	headline, extraLines, detailText, logTailText := resolveErrorBannerParts(item.Error)
	dangerFg := design.TokensOf().State.ForKind(design.StateDanger)
	if headline != "" {
		prettyText(headline).Style(style.FontWeight(500), style.FontSize(t.Type.Caption), style.TextColor(dangerFg))
	}
	for _, line := range extraLines {
		prettyText(line).Style(style.FontSize(t.Type.Caption), style.TextColor(dangerFg))
	}
	if detailText != "" {
		if strings.Contains(detailText, "\n") {
			renderSweepDetailLogPanel(fmt.Sprintf("sweep-detail-err-%d", item.Index), "", detailText)
		} else if trimmed := strings.TrimSpace(detailText); trimmed != "" {
			ui.Text(trimmed).Style(style.FontSize(t.Type.Caption), style.LineHeight(1.45), style.TextColor(t.Color.FgPrimary)).Selectable()
		}
	}
	return logTailText
}

func (s *viewState) renderSweepDetailPanels(rec core.SweepRecord, item core.SweepItem, r *sweepResultState, errorLogTail string) {
	isWin := strings.EqualFold(rec.Hardware.OS, "windows")
	hasCmd, hasLog := len(item.Command) > 0, len(item.LogTail) > 0
	cmdExpanded, logExpanded, saveOpen := r.expandedCmd[item.Index], r.expandedLog[item.Index], r.saveItemIndex == item.Index
	collapseReveal(fmt.Sprintf("sweep-cmd-wrap-%d", item.Index), hasCmd && cmdExpanded, 0, func() {
		s.renderSweepCommandBar(fmt.Sprintf("sweep-cmd-%d", item.Index), formatShellCommand(item.Command, isWin), true)
	})
	showLogBlock := (hasLog && logExpanded) || errorLogTail != ""
	collapseReveal(fmt.Sprintf("sweep-log-wrap-%d", item.Index), showLogBlock, 0, func() {
		logTitle, logBody := "", ""
		if hasLog && logExpanded {
			logBody = strings.Join(item.LogTail, "\n")
		} else if errorLogTail != "" {
			logTitle, logBody = tr("services.exited.log_tail"), errorLogTail
		}
		renderSweepDetailLogPanel(fmt.Sprintf("sweep-log-%d", item.Index), logTitle, logBody)
	})
	collapseReveal(fmt.Sprintf("sweep-save-wrap-%d", item.Index), saveOpen, 0, func() {
		s.renderSweepSavePresetForm(rec, item, r)
	})
}

func (s *viewState) renderSweepSavePresetForm(rec core.SweepRecord, item core.SweepItem, r *sweepResultState) {
	t := design.TokensOf()
	attrs := append([]style.Attr{
		style.Width(style.Fill), style.Gap(t.Space.Rel.Tight),
		style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
	}, sweepDetailSurfaceAttrs(true)...)
	ui.Column().Key(fmt.Sprintf("sweep-save-preset-%d", item.Index)).Style(attrs...).Children(func() {
		draftSig := bindSignal(&r.saveNameDraft, false, func(string) {
			if r.saveConfirmOverwrite || r.saveError != "" {
				r.saveConfirmOverwrite, r.saveError = false, ""
				s.notify()
			}
		})
		validatedField(validatedFieldOptions{
			Label: tr("common.preset_name"), Error: r.saveError,
			Input: func() {
				studioTextBox(&r.saveNameDraft, design.TextBoxOptions{Placeholder: sweepDefaultPresetName(rec.ID)}).Style(style.Width(style.Fill)).Ref(&r.saveInputFocus)
			},
		})
		overwriteVisible := func() bool {
			trimmed := strings.TrimSpace(draftSig.Get())
			return trimmed != "" && r.saveConfirmOverwrite && s.sweepPresetExists(rec.NodeID, item.Request.Model, item.Request.Engine, trimmed)
		}
		ui.DynamicOn(overwriteVisible, func(show bool) {
			collapseReveal(fmt.Sprintf("sweep-save-overwrite-%d", item.Index), show, 0, func() {
				ui.Dynamic(func() {
					trimmed := strings.TrimSpace(draftSig.Get())
					noticeBanner(noticeBannerOptions{
						Key:          fmt.Sprintf("sweep-save-overwrite-%d-notice", item.Index),
						Kind:         design.StateWarning,
						Size:         bannerCompact,
						Message:      trf("sweep.preset.overwrite_prompt", "name", trimmed),
						NoTransition: true,
					})
				})
			})
		})
		ui.Dynamic(func() {
			trimmed := strings.TrimSpace(draftSig.Get())
			confirmOverwrite := trimmed != "" && r.saveConfirmOverwrite && s.sweepPresetExists(rec.NodeID, item.Request.Model, item.Request.Engine, trimmed)
			dialogActionsRow(func() {
				outlineButton(tr("common.cancel")).OnClick(func() { r.saveItemIndex, r.saveConfirmOverwrite, r.saveError = -1, false, ""; s.notify() })
				btnLabel := tr(pick(confirmOverwrite, "sweep.preset.confirm_overwrite", "sweep.preset.save_button"))
				morphingLabelButton(fmt.Sprintf("sweep-save-btn-%d", item.Index), design.ButtonPrimary, design.SizeMD, btnLabel).Disabled(trimmed == "").OnClick(func() {
					saved, needConfirm, errMsg := s.saveSweepItemAsPreset(rec, item, r.saveNameDraft, r.saveConfirmOverwrite)
					switch {
					case saved:
						r.saveItemIndex, r.saveConfirmOverwrite, r.saveError = -1, false, ""
					case needConfirm:
						r.saveConfirmOverwrite, r.saveError = true, ""
					default:
						r.saveError = errMsg
					}
					s.notify()
				})
			})
		})
	})
}
