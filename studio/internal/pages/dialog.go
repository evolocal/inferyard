package pages

import (
	"cmp"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type drawerOptions struct {
	Key            string
	Label          string
	Title          string
	Subtitle       string
	ID             string
	CopyableID     bool
	HeaderTools    func()
	HeaderToolsKey any
	Footer         func()
	ScrollKey      string
	ScrollOptions  design.DrawerScrollOptions
	Width          float32
	GuardClose     bool
	SuspendDismiss bool
	OnCloseAttempt func()
}

func copyStudioTextAction(text string) func() {
	owner := activeFrameViewState()
	trimmed := strings.TrimSpace(text)
	return func() {
		if trimmed == "" {
			return
		}
		target := owner
		if target == nil {
			target = activeFrameViewState()
		}
		if target != nil {
			target.copyToClipboardKeys(trimmed, "common.copied", "common.copy_failed")
			return
		}
		if c := ui.Current(); c != nil {
			c.WriteClipboard(trimmed)
		}
	}
}

func renderDrawerIDBadge(id string, copyable bool) {
	t := design.TokensOf()
	if !copyable {
		truncTextMiddle(id, t.Type.ShellLabel, 400, t.Color.FgTertiary, true)
		return
	}
	btn := ui.ButtonBase().Style(
		s.MaxWidth(s.Percent(100)),
		s.MinWidth(0),
		s.Align(s.Center),
		s.Gap(t.Space.Rel.Atomic),
		s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX),
		s.Radius(t.Radius.XS),
		s.Background(t.Color.Sunken),
		s.Hover(s.Background(t.Color.SurfaceHover)),
		s.Pressed(s.Background(t.Color.SurfacePressed)),
	).Label(tr("common.copy") + " " + id).OnClick(copyStudioTextAction(id))
	btn.Children(func() {
		truncTextMiddleNoFocus(id, t.Type.ShellLabel, 400, t.Color.FgSecondary, true).Style(s.MinWidth(0))
		design.Icon(remixicon.Copy).Style(s.Width(12), s.Height(12), s.NoShrink(true), s.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
	})
	design.Tooltip(btn, tr("common.copy"))
}

func renderDrawerHeader(options drawerOptions, label string, requestClose func()) {
	t := design.TokensOf()
	hasMeta := options.Subtitle != "" || options.ID != ""
	rowAlign := pick(hasMeta, s.Start, s.Center)
	ui.Row().Style(s.Width(s.Fill), s.Align(rowAlign), s.Gap(t.Space.Rel.Tight)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			if options.Title != "" {
				heading(options.Title, 2).Style(s.MinWidth(0))
			}
			if hasMeta {
				ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
					if options.Subtitle != "" {
						truncText(options.Subtitle, t.Type.Caption, 400, t.Color.FgSecondary, false)
					}
					if options.ID != "" {
						renderDrawerIDBadge(options.ID, options.CopyableID)
					}
				})
			}
		})
		design.TooltipGroup(ui.Row().Style(s.NoShrink(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)), func() {
			if options.HeaderTools != nil {
				options.HeaderTools()
			}
			closeLabel := tr("common.close")
			if label != "" {
				closeLabel = trf("common.drawer.close_title", "title", label)
			}
			closeBtn := design.Button("", design.ButtonGhost).
				Style(s.Width(28), s.Height(28), s.NoShrink(true), s.Padding(0), s.Radius(t.Radius.Control)).
				Label(closeLabel).
				OnClick(requestClose)
			closeBtn.Children(func() {
				design.Icon(remixicon.X).Style(s.Width(16), s.Height(16), s.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			})
			design.Tooltip(closeBtn, tr("common.close"))
		})
	})
}

type drawerHeaderKey struct {
	title      string
	subtitle   string
	id         string
	label      string
	locale     string
	copyableID bool
	toolsKey   any
}

func drawer(open *bool, options drawerOptions, build func(panel ui.Element)) {
	drawerSig(bindSignal(open, true), options, build)
}

func drawerSig(sig *ui.Signal[bool], options drawerOptions, build func(panel ui.Element)) {
	owner := activeFrameViewState()
	label := cmp.Or(options.Label, options.Title)
	hasHeader := options.Title != "" || options.Subtitle != "" || options.ID != "" || options.HeaderTools != nil
	var headerFn func(requestClose func())
	var headerKey any
	if hasHeader {
		headerFn = func(requestClose func()) {
			if owner != nil {
				defer owner.bindFrameViewState()()
			}
			renderDrawerHeader(options, label, requestClose)
		}
		if options.HeaderTools == nil || options.HeaderToolsKey != nil {
			headerKey = drawerHeaderKey{
				title:      options.Title,
				subtitle:   options.Subtitle,
				id:         options.ID,
				label:      label,
				locale:     design.ContextLocale(),
				copyableID: options.CopyableID,
				toolsKey:   options.HeaderToolsKey,
			}
		}
	}
	design.DrawerFrame(sig, design.DrawerFrameOptions{
		Key:            cmp.Or(options.Key, options.ScrollKey),
		Label:          label,
		Width:          options.Width,
		GuardClose:     options.GuardClose,
		SuspendDismiss: options.SuspendDismiss,
		OnCloseAttempt: options.OnCloseAttempt,
		Header:         headerFn,
		HeaderKey:      headerKey,
	}, func(panel ui.Element) {
		if owner != nil {
			defer owner.bindFrameViewState()()
		}
		if options.Footer != nil {
			scrollKey := cmp.Or(options.ScrollKey, options.ID, label, "drawer")
			drawerScrollScaffoldWithOptions(scrollKey, options.ScrollOptions, func() {
				if build != nil {
					build(panel)
				}
			}, options.Footer)
			return
		}
		if build != nil {
			build(panel)
		}
	})
}

func drawerScrollScaffold(scrollKey string, body func(), footer func()) {
	design.DrawerScrollScaffold(scrollKey, body, footer)
}

func drawerScrollScaffoldWithOptions(scrollKey string, opts design.DrawerScrollOptions, body func(), footer func()) {
	design.DrawerScrollScaffoldWithOptions(scrollKey, opts, body, footer)
}

func studioDialog(open *bool, options design.DialogOptions, build func(panel ui.Element)) {
	studioDialogWidth(open, options, 0, build)
}

func studioDialogWidth(open *bool, options design.DialogOptions, width float32, build func(panel ui.Element)) {
	studioDialogSig(bindSignal(open, true), options, width, build)
}

func studioDialogSig(open *ui.Signal[bool], options design.DialogOptions, width float32, build func(panel ui.Element)) {
	drag := options.WindowDragHeight
	if drag <= 0 {
		drag = sidebar.HeaderHeight()
	}
	owner := activeFrameViewState()
	wrappedBuild := build
	if owner != nil && build != nil {
		orig := build
		wrappedBuild = func(panel ui.Element) {
			defer owner.bindFrameViewState()()
			orig(panel)
		}
	}
	design.DialogFrame(open, design.DialogFrameOptions{
		Key:                  options.Key,
		Label:                options.Label,
		Width:                width,
		Inset:                options.Inset,
		WindowDragHeight:     drag,
		DisableWindowDrag:    options.DisableWindowDrag,
		DisableBackdropClose: options.DisableBackdropClose,
		DisableEscapeClose:   options.DisableEscapeClose,
	}, wrappedBuild)
}

func confirmAlertDialog(open *bool, label, title, msg, confirmLabel, cancelLabel string, destructive bool, onConfirm func(), onCancel ...func()) {
	confirmAlertDialogSig(bindSignal(open, true), label, title, msg, confirmLabel, cancelLabel, destructive, onConfirm, onCancel...)
}

func confirmAlertDialogSig(open *ui.Signal[bool], label, title, msg, confirmLabel, cancelLabel string, destructive bool, onConfirm func(), onCancel ...func()) {
	if cancelLabel == "" {
		cancelLabel = tr("common.cancel")
	}
	studioAlertDialogStyledSig(open, design.AlertDialogOptions{
		DialogOptions: design.DialogOptions{Label: label},
		Title:         title,
		Message:       msg,
		ConfirmLabel:  confirmLabel,
		CancelLabel:   cancelLabel,
	}, destructive, onConfirm, onCancel...)
}

func studioAlertDialogStyled(open *bool, options design.AlertDialogOptions, destructive bool, onConfirm func(), onCancel ...func()) {
	studioAlertDialogStyledSig(bindSignal(open, true), options, destructive, onConfirm, onCancel...)
}

func studioAlertDialogStyledSig(open *ui.Signal[bool], options design.AlertDialogOptions, destructive bool, onConfirm func(), onCancel ...func()) {
	if open == nil {
		return
	}
	opts := options.DialogOptions
	if opts.Label == "" {
		opts.Label = options.Title
	}
	var cancelFn func()
	if len(onCancel) > 0 {
		cancelFn = onCancel[0]
	}
	resolvedByButton := false
	ui.Watch(open.Get, func(cur, prev bool) {
		if cur && !prev {
			resolvedByButton = false
			return
		}
		if prev && !cur && !resolvedByButton && cancelFn != nil {
			cancelFn()
		}
	})
	t := design.TokensOf()
	studioDialogSig(open, opts, 0, func(panel ui.Element) {
		panel.Role(ui.RoleAlertDialog)
		design.DialogScrollScaffold("alert-dlg-"+opts.Label,
			func() {
				if options.Title != "" {
					design.Text(options.Title).Style(s.FontWeight(s.Bold), s.Balance(true))
				}
			},
			func() {
				if options.Message != "" {
					prettyText(options.Message).Style(s.TextColor(t.Color.FgSecondary), s.MinWidth(0))
				}
			},
			func() {
				if !options.HideCancel {
					button(options.CancelLabel).OnClick(func() {
						resolvedByButton = true
						open.Set(false)
						if cancelFn != nil {
							cancelFn()
						}
					})
				}
				confirmBtn := primaryButton
				if destructive {
					confirmBtn = solidDangerButton
				}
				confirmBtn(options.ConfirmLabel).OnClick(func() {
					resolvedByButton = true
					open.Set(false)
					if onConfirm != nil {
						onConfirm()
					}
				})
			},
		)
	})
}

type alertDialogSpec struct {
	Key         string
	Title       string
	WidthSpaces float32
	Body        func()
	Actions     func()
}

func alertDialogScaffold(open *bool, spec alertDialogSpec) {
	c := ui.Current()
	width := ui.Untrack(func() float32 { return c.Theme().Space(spec.WidthSpaces) })
	studioDialogWidth(open, design.DialogOptions{Label: spec.Title}, width, func(panel ui.Element) {
		panel.Key("alert-dlg-" + spec.Key).Role(ui.RoleAlertDialog)
		design.DialogScrollScaffold("dlg-scroll-"+spec.Key,
			func() { heading(spec.Title, 2) },
			spec.Body,
			spec.Actions,
		)
	})
}
