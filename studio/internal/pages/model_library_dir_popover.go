package pages

import (
	"cmp"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type dirHoverPopoverState struct {
	open, pinned         bool
	panelBounds          ui.Rect
	leaveAt, copiedUntil time.Time
}

func expandRect(r ui.Rect, pad float32) ui.Rect {
	if r.W <= 0 || r.H <= 0 {
		return r
	}
	return ui.Rect{X: r.X - pad, Y: r.Y - pad, W: r.W + pad*2, H: r.H + pad*2}
}

type dirHoverTarget struct {
	key, name, fullPath string
	isLocal             bool
}

func stepDirHoverCloseGrace(c *ui.Context, st *dirHoverPopoverState, inPanel bool, now time.Time) {
	if inPanel {
		st.leaveAt = time.Time{}
		return
	}
	if st.leaveAt.IsZero() {
		st.leaveAt = now
	}
	const closeGrace = 240 * time.Millisecond
	if elapsed := now.Sub(st.leaveAt); elapsed >= closeGrace {
		st.open, st.leaveAt = false, time.Time{}
	} else {
		c.After(closeGrace - elapsed)
	}
}

func updateDirHoverPopoverState(c *ui.Context, anchor ui.Element, st *dirHoverPopoverState, now time.Time) bool {
	coord := syncHoverCoordinator(c)
	inAnchor := anchor.Hovered() || coord.PointerInRect(expandRect(anchor.Bounds(), 6))
	inPanel := st.open && coord.PointerInRect(expandRect(st.panelBounds, 12))
	switch {
	case anchor.Clicked():
		st.open, st.pinned, st.leaveAt = !(st.open && st.pinned), !(st.open && st.pinned), time.Time{}
	case inAnchor:
		st.open, st.leaveAt = true, time.Time{}
	case st.open && !st.pinned:
		stepDirHoverCloseGrace(c, st, inPanel, now)
	}
	if !st.open {
		st.pinned, st.panelBounds = false, ui.Rect{}
	}
	copiedActive := !st.copiedUntil.IsZero() && now.Before(st.copiedUntil)
	if copiedActive {
		c.After(st.copiedUntil.Sub(now))
	} else {
		st.copiedUntil = time.Time{}
	}
	return copiedActive
}

func styleDirHoverAnchor(c *ui.Context, anchor ui.Element, open bool) {
	t := tokens(c)
	fg, iconFn := t.Color.FgSecondary, remixicon.Folder
	border := ui.Color{}
	if c.Preferences().HighContrast {
		border = t.Color.BorderDefault
	}
	switch {
	case open:
		iconFn, fg, border = remixicon.FolderOpen, t.Color.FgPrimary, t.Color.BorderDefault
		anchor.Background(t.Color.SurfaceHover)
	case anchor.Pressed():
		fg = t.Color.FgPrimary
		anchor.Background(t.Color.SurfacePressed)
	case anchor.Hovered():
		iconFn, fg = remixicon.FolderOpen, t.Color.FgPrimary
		anchor.Background(t.Color.SurfaceHover)
	}
	anchor.Border(1, border)
	anchor.Children(func() { components.Icon(c, iconFn).Size(15, 15).TextColor(fg) })
}

func (s *viewState) renderDirHoverPopover(c *ui.Context, anchor ui.Element, st *dirHoverPopoverState, target dirHoverTarget, copiedActive bool) {
	t := tokens(c)
	const popWidth float32 = 308
	outerR := t.Radius.Floating
	innerR := max(t.Radius.SM, outerR-4)
	studioPopover(c, anchor, &st.open, popoverMotion{kind: motionMenu, width: popWidth}, func(panel ui.Element) {
		panel.Width(popWidth).MaxWidthPercent(90).Padding(t.Space.Inset.NestedX).Gap(t.Space.Rel.Tight).Radius(outerR)
		st.panelBounds = panel.Bounds()
		side := attachedSide(panel)
		panel.Children(func() {
			body := ui.Column(c).FillWidth().Gap(t.Space.Rel.Tight)
			contentEntrance(c, body, motionMenu, 0, -side.DY*6)
			body.Children(func() {
				vStack(c, t.Space.Rel.Atomic, func() {
					ui.Text(c, tr(c, "models.card.path_title")).FontSize(t.Type.ShellDetail).Bold().TextColor(t.Color.FgTertiary).SingleLine()
					applyMaterial(c, ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.NestedX), materialSunken).
						Radius(innerR).Border(1, t.Color.BorderSubtle.Alpha(0.85)).Children(func() {
						ui.Text(c, cmp.Or(target.fullPath, tr(c, "models.card.local_file"))).FontSize(t.Type.ShellLabel).FontFeatures("tnum").
							TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).Selectable()
						copyIcon := pick(copiedActive, remixicon.Check, remixicon.Copy)
						copyTint := pick(copiedActive, stateColor(c, stateSuccess), t.Color.FgSecondary)
						copyBtn := ui.Box(c.Key("dir-copy-"+target.key)).Size(24, 24).Radius(max(4, innerR-2)).Shrink(0).
							AlignItems(ui.Center).Justify(ui.Center).Role(ui.RoleButton).Focusable().
							Label(trf(c, "models.card.copy_path_label", "name", target.name)).Disabled(target.fullPath == "")
						applyHoverPressBg(copyBtn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, target.fullPath == "")
						if !copiedActive && copyBtn.Hovered() && !copyBtn.Pressed() {
							copyTint = t.Color.FgPrimary
						}
						copyBtn.Children(func() { components.Icon(c, copyIcon).Size(13, 13).TextColor(copyTint) })
						studioTooltipVisual(c, copyBtn, tr(c, "models.card.copy_path"))
						if copyBtn.Clicked() {
							s.copyDownloadTextThen(c, tr(c, "models.card.path_title"), target.fullPath, func() {
								st.copiedUntil = frameNow(c).Add(1600 * time.Millisecond)
							})
						}
					})
				})
				if target.isLocal {
					s.renderDirHoverOpenRow(c, st, target.name, innerR)
				}
			})
		})
	})
}

func (s *viewState) renderDirHoverOpenRow(c *ui.Context, st *dirHoverPopoverState, name string, innerR float32) {
	t := tokens(c)
	openLabel := tr(c, "models.card.open_dir_action")
	ui.Box(c).FillWidth().Height(1).Background(t.Color.BorderSubtle.Alpha(0.75))
	openRow := ui.Row(c).FillWidth().MinWidth(0).MinHeight(30).Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Radius(innerR).
		Role(ui.RoleButton).Focusable().Label(trf(c, "models.action.open_dir_label", "name", name)).Disabled(s.busy)
	hovered := !s.busy && openRow.Hovered()
	var txtEl ui.Element
	applyHoverPressBg(openRow, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, s.busy).Children(func() {
		components.Icon(c, remixicon.FolderOpen).Size(14, 14).Shrink(0).TextColor(t.Color.Accent)
		txtEl = ui.Text(c, openLabel).FontSize(t.Type.Caption).Bold().TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine()
		arrow := components.Icon(c, remixicon.ArrowUpRight).Size(13, 13).Shrink(0).TextColor(t.Color.FgTertiary)
		if hovered && !c.Preferences().ReduceMotion {
			arrow.Translate(1.5, -1.5)
		}
	})
	tooltipOnParentIfTruncated(c, openRow, txtEl, openLabel, t.Type.Caption, 700)
	if openRow.Clicked() {
		st.open, st.pinned = false, false
		s.revealAsset("model", name)
	}
}

func (s *viewState) modelCardDirHoverButton(c *ui.Context, key, name, fullPath string, isLocal bool) {
	if fullPath == "" {
		return
	}
	t, now, sz := tokens(c), frameNow(c), squareIconButtonSize(c)
	anchor := ui.Box(c.Key("dir-trigger-"+key)).Size(sz, sz).Radius(max(t.Radius.SM, t.Radius.Control-2)).Shrink(0).
		AlignItems(ui.Center).Justify(ui.Center).Role(ui.RoleButton).Focusable().
		Label(trf(c, "models.card.dir_popover_label", "name", name))
	st := ui.Local(anchor, "dir-hover-popover", func() dirHoverPopoverState { return dirHoverPopoverState{} })
	copiedActive := updateDirHoverPopoverState(c, anchor, st, now)
	styleDirHoverAnchor(c, anchor, st.open)
	if st.open {
		s.renderDirHoverPopover(c, anchor, st, dirHoverTarget{key: key, name: name, fullPath: fullPath, isLocal: isLocal}, copiedActive)
	}
}
