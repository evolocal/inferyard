package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func updateHeaderRestartButtonTokens() tactileVariantTokens {
	t, scale, dark := tokens(), stateScale(stateSuccess), currentTheme().Dark
	if currentPreferences().HighContrast {
		return tactileLightTintedTokens(
			scale.SubtleBg, t.Color.SurfaceHover, t.Color.SurfacePressed,
			scale.Border, scale.Border, scale.Border,
			scale.Fg, dark,
		)
	}
	if dark {
		restBg := t.Color.Surface.Mix(scale.Solid, .18)
		hoverBg := t.Color.Surface.Mix(scale.Solid, .27)
		pressedBg := t.Color.Surface.Mix(scale.Solid, .35)
		fg := scale.Solid.Mix(t.Color.FgPrimary, .32)
		return tactileLightTintedTokens(
			restBg, hoverBg, pressedBg,
			scale.Solid.Alpha(.50), scale.Solid.Alpha(.68), scale.Solid.Alpha(.82),
			fg, true,
		)
	}
	restBg := t.Color.Surface.Mix(scale.Solid, .09)
	hoverBg := t.Color.Surface.Mix(scale.Solid, .16)
	pressedBg := t.Color.Surface.Mix(scale.Solid, .24)
	fg := scale.Solid.Mix(t.Color.FgPrimary, .22)
	return tactileLightTintedTokens(
		restBg, hoverBg, pressedBg,
		scale.Solid.Alpha(.36), scale.Solid.Alpha(.52), scale.Solid.Alpha(.66),
		fg, false,
	)
}

func (s *viewState) updateHeaderRestartButton(st core.UpdateState, compact, withDivider bool) {
	loc := contextLocale()
	label, tooltip := tr("update.action.restart_to_update"), updateRestartTooltipFor(loc, st)
	m, vt := tactileButtonMetricsFor(sizeMD), updateHeaderRestartButtonTokens()
	ui.Row().Key("update-header-slot").Style(style.NoShrink(true), style.Align(style.Center), style.Gap(tokens().Space.Rel.Atomic), collapseTransition()).Children(func() {
		if compact {
			b := ui.ButtonBase().Key("update-header-restart").
				Style(style.Width(m.Height), style.Height(m.Height), style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center)).
				Label(tooltip).Disabled(s.updateRPCBusy)
			fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
			b.Children(func() {
				remixicon.Icon(remixicon.RotateCw, m.IconSize, fg, b)
			})
			studioTooltip(b, tooltip)
			b.OnClick(func() { s.activateReadyUpdateRestart(); s.notify() })
		} else {
			b := ui.ButtonBase().Key("update-header-restart").
				Style(style.Height(m.Height), style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center)).
				Label(label).Disabled(s.updateRPCBusy)
			applyButtonOpticalPaddingWithMetrics(b, m, buttonIconLeading)
			fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
			b.Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(m.IconGap)).Children(func() {
					remixicon.Icon(remixicon.RotateCw, m.IconSize, fg, b)
					ui.Text(label).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.SingleLine(true), style.TextColor(fg)).Role(ui.RoleNone)
				})
			})
			studioTooltip(b, tooltip)
			b.OnClick(func() { s.activateReadyUpdateRestart(); s.notify() })
		}
		if withDivider {
			headerActionDivider()
		}
	})
}

func (s *viewState) updateHeaderBadgeCompact(compact, withDivider bool) {
	st := s.currentUpdateState()
	if st.State == core.UpdateReadyToApply {
		s.updateHeaderRestartButton(st, compact, withDivider)
		return
	}
	label, kind, icon, animated := updateBadgePresentationFor(contextLocale(), st)
	if label == "" {
		return
	}
	t, color, iconSlot := tokens(), stateColor(kind), currentTheme().Space(4)
	ui.Row().Key("update-header-slot").Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), collapseTransition()).Children(func() {
		if compact {
			sz := headerControlSize()
			b := design.Button("", design.ButtonGhost).Key("update-header-badge").
				Style(
					style.Width(sz), style.Height(sz), style.Padding(0),
					style.Radius(max(t.Radius.SM, t.Radius.Control-1)),
					style.Align(style.Center), style.Justify(style.Center),
				).Label(label)
			b.Children(func() {
				if animated {
					if pat, val, dotCol, ok := updateDotSpec(st); ok {
						dotProgressMorph("update-header-dots", pat, val, 14, dotCol, "")
					}
				} else {
					design.Icon(icon).Style(style.Width(iconSlot), style.Height(iconSlot), style.TextColor(color))
				}
			})
			studioTooltip(b, label)
			b.OnClick(func() { s.updateDialogOpen = true; s.notify() })
		} else {
			var maxLabelW float32
			for _, sample := range []string{
				label,
				tr("update.badge.downloading"),
				trf("update.badge.downloading_pct", "pct", 100),
				tr("update.badge.verifying"),
				tr("update.badge.applying"),
			} {
				maxLabelW = max(maxLabelW, tabularSampleWidth(sample, t.Type.Caption, 400))
			}
			b := design.Button("", design.ButtonGhost).Key("update-header-badge").
				Style(
					style.Height(headerControlSize()),
					style.Padding(0, t.Space.Inset.ControlCompact),
					style.Radius(max(t.Radius.SM, t.Radius.Control-1)),
					style.MinWidth(maxLabelW+iconSlot+t.Space.Rel.Atomic+t.Space.Inset.ControlCompact*2),
				).Label(label)
			b.Children(func() {
				hCenter(t.Space.Rel.Atomic, func() {
					ui.Box().Style(style.Width(iconSlot), style.Height(iconSlot), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						if animated {
							if pat, val, dotCol, ok := updateDotSpec(st); ok {
								dotProgressMorph("update-header-dots", pat, val, 14, dotCol, "")
							}
						} else {
							design.Icon(icon).Style(style.Width(iconSlot), style.Height(iconSlot), style.TextColor(color))
						}
					})
					ui.Text(label).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.SingleLine(true), style.TextColor(color))
				})
			})
			b.OnClick(func() { s.updateDialogOpen = true; s.notify() })
		}
		if withDivider {
			headerActionDivider()
		}
	})
}
