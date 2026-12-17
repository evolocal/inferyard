package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type dirHoverPopoverState struct {
	open         *ui.Signal[bool]
	copied       *ui.Signal[bool]
	pinned       bool
	inAnchor     bool
	inPanel      bool
	closeCancel  func()
	copiedCancel func()
}

func (st *dirHoverPopoverState) cancelClose() {
	if st.closeCancel != nil {
		st.closeCancel()
		st.closeCancel = nil
	}
}

func (st *dirHoverPopoverState) cancelCopied() {
	if st.copiedCancel != nil {
		st.copiedCancel()
		st.copiedCancel = nil
	}
}

func (st *dirHoverPopoverState) scheduleClose(c *ui.Context) {
	if st.pinned || st.inAnchor || st.inPanel || c == nil {
		return
	}
	st.cancelClose()
	st.closeCancel = c.After(240*time.Millisecond, func() {
		st.closeCancel = nil
		if !st.pinned && !st.inAnchor && !st.inPanel {
			st.open.Set(false)
		}
	})
}

type dirHoverTarget struct {
	key, name, fullPath string
	isLocal             bool
}

func styleDirHoverAnchor(anchor ui.Element, openSig *ui.Signal[bool]) {
	c := ui.Current()
	t := tokens()
	restBorder := style.Transparent
	if c.Preferences().HighContrast {
		restBorder = t.Color.BorderDefault
	}
	anchor.Group().Style(style.Dynamic(func() style.Attr {
		if openSig.Get() {
			return style.Of(
				style.Background(t.Color.SurfaceHover),
				style.BorderWidth(1),
				style.BorderColor(t.Color.BorderDefault),
			)
		}
		return style.Of(
			style.Background(style.Transparent),
			style.BorderWidth(1),
			style.BorderColor(restBorder),
			style.Hover(style.Background(t.Color.SurfaceHover)),
			style.Pressed(style.Background(t.Color.SurfacePressed)),
		)
	}))
	anchor.Children(func() {
		ui.Dynamic(func() {
			if openSig.Get() {
				design.Icon(remixicon.FolderOpen).Style(style.Width(15), style.Height(15), style.TextColor(t.Color.FgPrimary))
				return
			}
			design.Icon(remixicon.Folder).Style(
				style.Width(15), style.Height(15), style.TextColor(t.Color.FgSecondary),
				style.GroupHover(style.TextColor(t.Color.FgPrimary)),
				style.GroupPressed(style.TextColor(t.Color.FgPrimary)),
			)
		})
	})
}

func (s *viewState) renderDirHoverPopover(anchor ui.Element, st *dirHoverPopoverState, target dirHoverTarget) {
	c := ui.Current()
	t := tokens()
	const popWidth float32 = 308
	outerR := t.Radius.Floating
	innerR := max(t.Radius.SM, outerR-4)
	studioPopoverSig(anchor, st.open, popoverMotion{kind: motionMenu, width: popWidth}, func(panel ui.Element) {
		panel.Style(
			style.Width(popWidth), style.MaxWidth(style.Percent(90)),
			style.Padding(t.Space.Inset.NestedX), style.Gap(t.Space.Rel.Tight), style.Radius(outerR),
		).OnHover(func(in bool) {
			st.inPanel = in
			if in {
				st.cancelClose()
			} else {
				st.scheduleClose(c)
			}
		})
		side := attachedSide(panel)
		panel.Children(func() {
			body := ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight))
			contentEntrance(body, motionMenu, 0, -side.DY*6)
			body.Children(func() {
				vStack(t.Space.Rel.Atomic, func() {
					ui.Text(tr("models.card.path_title")).Style(style.FontSize(t.Type.ShellDetail), style.FontWeight(style.Bold), style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
					applyMaterial(ui.Row().Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.NestedX)), materialSunken).
						Style(style.Radius(innerR), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle.Alpha(0.85))).Children(func() {
						ui.Text(cmp.Or(target.fullPath, tr("models.card.local_file"))).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0)).Selectable()
						copyBtn := ui.Box().Key("dir-copy-"+target.key).Style(style.Width(24), style.Height(24), style.Radius(max(4, innerR-2)), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Group().Role(ui.RoleButton).Focusable().
							Label(trf("models.card.copy_path_label", "name", target.name)).Disabled(target.fullPath == "")
						applyHoverPressBg(copyBtn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, target.fullPath == "")
						copyBtn.Children(func() {
							ui.Dynamic(func() {
								if st.copied.Get() {
									design.Icon(remixicon.Check).Style(style.Width(13), style.Height(13), style.TextColor(stateColor(stateSuccess)))
									return
								}
								design.Icon(remixicon.Copy).Style(
									style.Width(13), style.Height(13), style.TextColor(t.Color.FgSecondary),
									style.GroupHover(style.TextColor(t.Color.FgPrimary)),
								)
							})
						})
						studioTooltipVisual(copyBtn, tr("models.card.copy_path"))
						copyBtn.OnClick(func() {
							s.copyDownloadTextThen(tr("models.card.path_title"), target.fullPath, func() {
								st.cancelCopied()
								st.copied.Set(true)
								st.copiedCancel = c.After(1600*time.Millisecond, func() {
									st.copiedCancel = nil
									st.copied.Set(false)
								})
							})
						})
					})
				})
				if target.isLocal {
					s.renderDirHoverOpenRow(st, target.name, innerR)
				}
			})
		})
	})
}

func (s *viewState) renderDirHoverOpenRow(st *dirHoverPopoverState, name string, innerR float32) {
	t := tokens()
	openLabel := tr("models.card.open_dir_action")
	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(t.Color.BorderSubtle.Alpha(0.75)))
	openRow := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(30), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Radius(innerR)).
		Group().Role(ui.RoleButton).Focusable().Label(trf("models.action.open_dir_label", "name", name)).Disabled(s.busy)
	var txtEl ui.Element
	applyHoverPressBg(openRow, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, s.busy).Children(func() {
		design.Icon(remixicon.FolderOpen).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.Accent))
		txtEl = ui.Text(openLabel).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Bold), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
		arrowAttrs := []style.Attr{style.Width(13), style.Height(13), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)}
		if !s.busy && !currentPreferences().ReduceMotion {
			arrowAttrs = append(arrowAttrs, style.GroupHover(style.Translate(1.5, -1.5)))
		}
		design.Icon(remixicon.ArrowUpRight).Style(arrowAttrs...)
	})
	tooltipOnParentIfTruncated(openRow, txtEl, openLabel, t.Type.Caption, 700)
	openRow.OnClick(func() {
		st.pinned = false
		st.open.Set(false)
		s.revealAsset("model", name)
		s.notify()
	})
}

func (s *viewState) modelCardDirHoverButton(key, name, fullPath string, isLocal bool) {
	if fullPath == "" {
		return
	}
	c := ui.Current()
	t, sz := tokens(), squareIconButtonSize()
	anchor := ui.Box().Key("dir-trigger-"+key).Style(style.Width(sz), style.Height(sz), style.Radius(max(t.Radius.SM, t.Radius.Control-2)), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Role(ui.RoleButton).Focusable().
		Label(trf("models.card.dir_popover_label", "name", name))
	st := pageWindowState("dir-hover-popover-"+key, func() dirHoverPopoverState {
		return dirHoverPopoverState{
			open:   ui.NewSignal(false),
			copied: ui.NewSignal(false),
		}
	})
	ui.Watch(st.open.Get, func(open, _ bool) {
		if !open {
			st.pinned = false
			st.inPanel = false
			st.cancelClose()
		}
	})
	ui.OnCleanup(func() {
		st.cancelClose()
		st.cancelCopied()
	})
	anchor.OnHover(func(in bool) {
		st.inAnchor = in
		if in {
			st.cancelClose()
			st.open.Set(true)
		} else {
			st.scheduleClose(c)
		}
	})
	anchor.OnClick(func() {
		st.cancelClose()
		next := !(st.open.Peek() && st.pinned)
		st.pinned = next
		st.open.Set(next)
	})
	styleDirHoverAnchor(anchor, st.open)
	s.renderDirHoverPopover(anchor, st, dirHoverTarget{key: key, name: name, fullPath: fullPath, isLocal: isLocal})
}
