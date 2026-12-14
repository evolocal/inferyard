package pages

import (
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func updateHeaderRestartButtonTokens(c *ui.Context) tactileVariantTokens {
	t, scale, dark := tokens(c), stateScale(c, stateSuccess), c.Theme().Dark
	if c.Preferences().HighContrast {
		return tactileLightTintedTokens(
			scale.SubtleBg, t.Color.SurfaceHover, t.Color.SurfacePressed,
			scale.Border, scale.Border, scale.Border,
			scale.Fg, dark,
		)
	}
	hoverBg := t.Color.Surface.Mix(scale.Solid, pick(dark, float32(.20), float32(.14)))
	pressedBg := t.Color.Surface.Mix(scale.Solid, pick(dark, float32(.28), float32(.22)))
	hoverEdge := scale.Solid.Alpha(pick(dark, float32(.58), float32(.48)))
	pressedEdge := scale.Solid.Alpha(pick(dark, float32(.72), float32(.62)))
	return tactileLightTintedTokens(
		scale.SubtleBg, hoverBg, pressedBg,
		scale.Border, hoverEdge, pressedEdge,
		scale.Fg, dark,
	)
}

func (s *viewState) updateHeaderRestartButton(c *ui.Context, st core.UpdateState, compact bool) {
	loc := contextLocale(c)
	label, tooltip := tr(c, "update.action.restart_to_update"), updateRestartTooltipFor(loc, st)
	m, vt := tactileButtonMetricsFor(c, sizeMD), updateHeaderRestartButtonTokens(c)
	ui.Box(c.Key("update-header-slot")).Shrink(0).Transition(collapseTransition(c)).Children(func() {
		if compact {
			b := ui.ButtonBase(c.Key("update-header-restart")).
				Size(m.Height, m.Height).Shrink(0).
				AlignSelf(ui.Center).AlignItems(ui.Center).Justify(ui.Center).
				Label(tooltip).Disabled(s.updateRPCBusy)
			fg, _, _, _ := applyTactileButtonMaterial(c, b, vt, m)
			b.Children(func() {
				remixicon.Icon(c, remixicon.RotateCw, m.IconSize, fg, b)
			})
			studioTooltip(c, b, tooltip)
			b.OnClick(s.activateReadyUpdateRestart)
			return
		}
		b := ui.ButtonBase(c.Key("update-header-restart")).
			Height(m.Height).Shrink(0).
			AlignSelf(ui.Center).AlignItems(ui.Center).Justify(ui.Center).
			Label(label).Disabled(s.updateRPCBusy)
		applyButtonOpticalPaddingWithMetrics(b, m, buttonIconLeading)
		fg, _, _, _ := applyTactileButtonMaterial(c, b, vt, m)
		b.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(m.IconGap).Children(func() {
				remixicon.Icon(c, remixicon.RotateCw, m.IconSize, fg, b)
				ui.Text(c, label).FontSize(m.LabelSize).FontWeight(600).SingleLine().TextColor(fg).Role(ui.RoleNone)
			})
		})
		studioTooltip(c, b, tooltip)
		b.OnClick(s.activateReadyUpdateRestart)
	})
}

func (s *viewState) updateHeaderBadgeCompact(c *ui.Context, compact bool) {
	st := s.currentUpdateState()
	if st.State == core.UpdateReadyToApply {
		s.updateHeaderRestartButton(c, st, compact)
		return
	}
	label, kind, icon, animated := updateBadgePresentationFor(contextLocale(c), st)
	if label == "" {
		return
	}
	t, color, iconSlot := tokens(c), stateColor(c, kind), c.Theme().Space(4)
	ui.Box(c.Key("update-header-slot")).Shrink(0).Transition(collapseTransition(c)).Children(func() {
		if compact {
			sz := headerControlSize(c)
			b := components.Button(c.Key("update-header-badge"), "", components.ButtonGhost).
				Size(sz, sz).Padding(0).Radius(max(t.Radius.SM, t.Radius.Control-1)).
				AlignItems(ui.Center).Justify(ui.Center).Label(label)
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
		} {
			maxLabelW = max(maxLabelW, tabularSampleWidth(c, sample, t.Type.Caption, 400))
		}
		b := components.Button(c.Key("update-header-badge"), "", components.ButtonGhost).
			Height(headerControlSize(c)).Padding(0, t.Density.Row, 0, max(4, t.Density.Row-2)).Radius(max(t.Radius.SM, t.Radius.Control-1)).
			MinWidth(maxLabelW + iconSlot + t.Density.Tight + t.Density.Row*2).Label(label)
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
	})
}
