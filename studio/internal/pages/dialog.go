package pages

import (
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"github.com/oneo-me/onevra/source/shells/sidebar"
	"inferyard/studio/internal/design"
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

func drawer(c *ui.Context, open *bool, options drawerOptions, build func(panel ui.Element)) ui.Element {
	label := options.Label
	if label == "" {
		label = options.Title
	}
	return design.DrawerFrame(c, open, design.DrawerFrameOptions{
		Label:          label,
		Width:          options.Width,
		GuardClose:     options.GuardClose,
		SuspendDismiss: options.SuspendDismiss,
		OnCloseAttempt: options.OnCloseAttempt,
	}, func(panel ui.Element, requestClose func()) {
		t := tokens(c)
		if options.Title != "" {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				heading(c, options.Title, 2).Grow(1).MinWidth(0)
				closeBtn := components.Button(c, "", components.ButtonGhost).
					Size(28, 28).Shrink(0).Padding(0).Radius(t.Radius.Control).
					Label(trf(c, "common.drawer.close_title", "title", options.Title))
				closeBtn.Children(func() {
					components.Icon(c, remixicon.X).Size(16, 16).TextColor(t.Color.FgSecondary).Role(ui.RoleNone)
				})
				studioTooltip(c, closeBtn, tr(c, "common.close"))
				if closeBtn.Clicked() {
					requestClose()
				}
			})
		}
		if build != nil {
			build(panel)
		}
	})
}

func drawerScrollScaffold(c *ui.Context, scrollKey string, body func(), footer func()) {
	design.DrawerScrollScaffold(c, scrollKey, body, footer)
}

func drawerScrollScaffoldWithOptions(c *ui.Context, scrollKey string, opts design.DrawerScrollOptions, body func(), footer func()) {
	design.DrawerScrollScaffoldWithOptions(c, scrollKey, opts, body, footer)
}

func studioDialog(c *ui.Context, open *bool, options components.DialogOptions, build func(panel ui.Element)) ui.Element {
	return studioDialogWidth(c, open, options, 0, build)
}

func studioDialogWidth(c *ui.Context, open *bool, options components.DialogOptions, width float32, build func(panel ui.Element)) ui.Element {
	drag := options.WindowDragHeight
	if drag <= 0 {
		drag = sidebar.HeaderHeight(c)
	}
	return design.DialogFrame(c, open, design.DialogFrameOptions{
		Label:                options.Label,
		Width:                width,
		Inset:                options.Inset,
		WindowDragHeight:     drag,
		DisableWindowDrag:    options.DisableWindowDrag,
		DisableBackdropClose: options.DisableBackdropClose,
		DisableEscapeClose:   options.DisableEscapeClose,
	}, build)
}

func confirmAlertDialog(c *ui.Context, open *bool, label, title, msg, confirmLabel, cancelLabel string, destructive bool) components.DialogResult {
	if cancelLabel == "" {
		cancelLabel = tr(c, "common.cancel")
	}
	return studioAlertDialogStyled(c, open, components.AlertDialogOptions{
		DialogOptions: components.DialogOptions{Label: label},
		Title:         title,
		Message:       msg,
		ConfirmLabel:  confirmLabel,
		CancelLabel:   cancelLabel,
	}, destructive)
}

func studioAlertDialogStyled(c *ui.Context, open *bool, options components.AlertDialogOptions, destructive bool) components.DialogResult {
	result := components.DialogNone
	wasOpen := *open
	opts := options.DialogOptions
	if opts.Label == "" {
		opts.Label = options.Title
	}
	t := tokens(c)
	studioDialog(c, open, opts, func(panel ui.Element) {
		panel.Role(ui.RoleAlertDialog)
		design.DialogScrollScaffold(c, "alert-dlg-"+opts.Label,
			func() {
				if options.Title != "" {
					components.Text(c, options.Title).Bold().Balance()
				}
			},
			func() {
				if options.Message != "" {
					prettyText(c, options.Message).TextColor(t.Color.FgSecondary).MinWidth(0)
				}
			},
			func() {
				if !options.HideCancel && button(c, options.CancelLabel).Clicked() {
					result = components.DialogCancelled
					*open = false
				}
				confirmBtn := primaryButton
				if destructive {
					confirmBtn = solidDangerButton
				}
				if confirmBtn(c, options.ConfirmLabel).Clicked() {
					result = components.DialogConfirmed
					*open = false
				}
			},
		)
	})
	if wasOpen && !*open && result == components.DialogNone {
		result = components.DialogCancelled
	}
	return result
}

type alertDialogSpec struct {
	Key         string
	Title       string
	WidthSpaces float32
	Body        func()
	Actions     func()
}

func alertDialogScaffold(c *ui.Context, open *bool, spec alertDialogSpec) {
	if !*open {
		studioDialog(c, open, components.DialogOptions{Label: spec.Title}, nil)
		return
	}
	studioDialogWidth(c.Key(spec.Key), open, components.DialogOptions{Label: spec.Title}, c.Theme().Space(spec.WidthSpaces), func(panel ui.Element) {
		panel.Role(ui.RoleAlertDialog).Children(func() {
			design.DialogScrollScaffold(c, "dlg-scroll-"+spec.Key,
				func() { heading(c, spec.Title, 2) },
				spec.Body,
				spec.Actions,
			)
		})
	})
}
