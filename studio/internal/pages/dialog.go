package pages

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type drawerOptions struct {
	Label          string
	Title          string
	Width          float32
	GuardClose     bool
	SuspendDismiss bool
	OnCloseAttempt func()
}

func drawer(open *bool, options drawerOptions, build func(panel ui.Element)) {
	sig := bindSignal(open, true)
	owner := activeFrameViewState()
	label := options.Label
	if label == "" {
		label = options.Title
	}
	requestClose := func() {
		if options.GuardClose && options.OnCloseAttempt != nil {
			options.OnCloseAttempt()
			return
		}
		sig.Set(false)
	}
	design.DrawerFrame(sig, design.DrawerFrameOptions{
		Label:          label,
		Width:          options.Width,
		GuardClose:     options.GuardClose,
		SuspendDismiss: options.SuspendDismiss,
		OnCloseAttempt: options.OnCloseAttempt,
	}, func(panel ui.Element) {
		if owner != nil {
			defer owner.bindFrameViewState()()
		}
		t := tokens()
		if options.Title != "" {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
				heading(options.Title, 2).Style(s.Grow(1), s.MinWidth(0))
				closeBtn := design.Button("", design.ButtonGhost).
					Style(s.Width(28), s.Height(28), s.NoShrink(true), s.Padding(0), s.Radius(t.Radius.Control)).
					Label(trf("common.drawer.close_title", "title", options.Title)).
					OnClick(requestClose)
				closeBtn.Children(func() {
					design.Icon(remixicon.X).Style(s.Width(16), s.Height(16), s.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
				})
				studioTooltip(closeBtn, tr("common.close"))
			})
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
	t := tokens()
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
