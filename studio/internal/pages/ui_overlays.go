package pages

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

// --- Drawers & Dialogs ---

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
	owner, trimmed := activeFrameViewState(), strings.TrimSpace(text)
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

func renderDrawerHeader(options drawerOptions, label string, requestClose func()) {
	t := design.TokensOf()
	hasMeta := options.Subtitle != "" || options.ID != ""
	ui.Row().Style(s.Width(s.Fill), s.Align(pick(hasMeta, s.Start, s.Center)), s.Gap(t.Space.Rel.Tight)).Children(func() {
		vGrow(t.Space.Rel.Atomic, func() {
			if options.Title != "" {
				heading(options.Title, 2).Style(s.MinWidth(0))
			}
			if hasMeta {
				ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
					if options.Subtitle != "" {
						truncText(options.Subtitle, t.Type.Caption, 400, t.Color.FgSecondary, false)
					}
					if options.ID != "" {
						if !options.CopyableID {
							truncTextMiddle(options.ID, t.Type.ShellLabel, 400, t.Color.FgTertiary, true)
						} else {
							btn := ui.ButtonBase().Style(
								s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic),
								s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), s.Radius(t.Radius.XS),
								s.Background(t.Color.Sunken), s.Hover(s.Background(t.Color.SurfaceHover)), s.Pressed(s.Background(t.Color.SurfacePressed)),
							).Label(tr("common.copy") + " " + options.ID).OnClick(copyStudioTextAction(options.ID))
							btn.Children(func() {
								truncTextMiddleNoFocus(options.ID, t.Type.ShellLabel, 400, t.Color.FgSecondary, true).Style(s.MinWidth(0))
								design.Icon(remixicon.Copy).Style(s.Width(12), s.Height(12), s.NoShrink(true), s.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
							})
							design.Tooltip(btn, tr("common.copy"))
						}
					}
				})
			}
		})
		design.TooltipGroup(ui.Row().Style(s.NoShrink(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)), func() {
			if options.HeaderTools != nil {
				options.HeaderTools()
			}
			closeLabel := pick(label != "", trf("common.drawer.close_title", "title", label), tr("common.close"))
			closeBtn := design.Button("", design.ButtonGhost).Style(s.Width(28), s.Height(28), s.NoShrink(true), s.Padding(0), s.Radius(t.Radius.Control)).Label(closeLabel).OnClick(requestClose)
			closeBtn.Children(func() {
				design.Icon(remixicon.X).Style(s.Width(16), s.Height(16), s.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			})
			design.Tooltip(closeBtn, tr("common.close"))
		})
	})
}

func drawer(open *bool, options drawerOptions, build func(panel ui.Element)) {
	drawerSig(bindSignal(open, true), options, build)
}

func drawerSig(sig *ui.Signal[bool], options drawerOptions, build func(panel ui.Element)) {
	type headerKey struct {
		title, subtitle, id, label, locale string
		copyableID                         bool
		toolsKey                           any
	}
	owner, label := activeFrameViewState(), cmp.Or(options.Label, options.Title)
	var headerFn func(func())
	var hKey any
	if options.Title != "" || options.Subtitle != "" || options.ID != "" || options.HeaderTools != nil {
		headerFn = func(requestClose func()) {
			if owner != nil {
				defer owner.bindFrameViewState()()
			}
			renderDrawerHeader(options, label, requestClose)
		}
		if options.HeaderTools == nil || options.HeaderToolsKey != nil {
			hKey = headerKey{options.Title, options.Subtitle, options.ID, label, design.ContextLocale(), options.CopyableID, options.HeaderToolsKey}
		}
	}
	design.DrawerFrame(sig, design.DrawerFrameOptions{
		Key: cmp.Or(options.Key, options.ScrollKey), Label: label, Width: options.Width,
		GuardClose: options.GuardClose, SuspendDismiss: options.SuspendDismiss, OnCloseAttempt: options.OnCloseAttempt,
		Header: headerFn, HeaderKey: hKey,
	}, func(panel ui.Element) {
		if owner != nil {
			defer owner.bindFrameViewState()()
		}
		if options.Footer != nil {
			drawerScrollScaffoldWithOptions(cmp.Or(options.ScrollKey, options.ID, label, "drawer"), options.ScrollOptions, func() {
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
		wrappedBuild = func(panel ui.Element) {
			defer owner.bindFrameViewState()()
			build(panel)
		}
	}
	design.DialogFrame(open, design.DialogFrameOptions{
		Key: options.Key, Label: options.Label, Width: width, Inset: options.Inset, WindowDragHeight: drag,
		DisableWindowDrag: options.DisableWindowDrag, DisableBackdropClose: options.DisableBackdropClose, DisableEscapeClose: options.DisableEscapeClose,
	}, wrappedBuild)
}

func confirmAlertDialog(open *bool, label, title, msg, confirmLabel, cancelLabel string, destructive bool, onConfirm func(), onCancel ...func()) {
	confirmAlertDialogSig(bindSignal(open, true), label, title, msg, confirmLabel, cancelLabel, destructive, onConfirm, onCancel...)
}

func confirmAlertDialogSig(open *ui.Signal[bool], label, title, msg, confirmLabel, cancelLabel string, destructive bool, onConfirm func(), onCancel ...func()) {
	studioAlertDialogStyledSig(open, design.AlertDialogOptions{
		DialogOptions: design.DialogOptions{Label: label}, Title: title, Message: msg,
		ConfirmLabel: confirmLabel, CancelLabel: cmp.Or(cancelLabel, tr("common.cancel")),
	}, destructive, onConfirm, onCancel...)
}

func studioAlertDialogStyledSig(open *ui.Signal[bool], options design.AlertDialogOptions, destructive bool, onConfirm func(), onCancel ...func()) {
	if open == nil {
		return
	}
	opts := options.DialogOptions
	opts.Label = cmp.Or(opts.Label, options.Title)
	var cancelFn func()
	if len(onCancel) > 0 {
		cancelFn = onCancel[0]
	}
	resolvedByButton := false
	ui.Watch(open.Get, func(cur, prev bool) {
		if cur && !prev {
			resolvedByButton = false
		} else if prev && !cur && !resolvedByButton && cancelFn != nil {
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
				pick(destructive, solidDangerButton, primaryButton)(options.ConfirmLabel).OnClick(func() {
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
	width := ui.Untrack(func() float32 { return ui.Current().Theme().Space(spec.WidthSpaces) })
	studioDialogWidth(open, design.DialogOptions{Label: spec.Title}, width, func(panel ui.Element) {
		panel.Key("alert-dlg-" + spec.Key).Role(ui.RoleAlertDialog)
		design.DialogScrollScaffold("dlg-scroll-"+spec.Key, func() { heading(spec.Title, 2) }, spec.Body, spec.Actions)
	})
}

// --- Destructive Confirmation Actions & Guards ---

type destructiveKind string

const (
	destructiveCancelRun      destructiveKind = "cancel_run"
	destructiveStopEngine     destructiveKind = "stop_engine"
	destructiveStopService    destructiveKind = "stop_service"
	destructiveStopStandalone destructiveKind = "stop_standalone"
	destructiveStopOrphan     destructiveKind = "stop_orphan"
	destructiveDiscardOrphan  destructiveKind = "discard_orphan"
	destructiveCancelDownload destructiveKind = "cancel_download"
	destructiveDeletePreset   destructiveKind = "delete_preset"
)

type destructiveRequest struct {
	kind, id        string
	pid, startTicks int64
}

type destructiveOption struct {
	kind                                          destructiveKind
	id, label, confirmLabel, dismissLabel, prompt string
	disabled                                      bool
}

func destructiveDismissLabel(o destructiveOption) string {
	return cmp.Or(o.dismissLabel, tr("common.confirm.dismiss"))
}

func (v *viewState) destructiveAction(option destructiveOption, onConfirm func()) {
	v.destructiveActionWithTrigger(option, false, func(bool) ui.Element {
		return dangerButton(option.label).Style(s.AlignSelf(s.Start)).Disabled(option.disabled)
	}, onConfirm)
}

func (v *viewState) destructiveActionWithTrigger(option destructiveOption, alignRight bool, renderTrigger func(open bool) ui.Element, onConfirm func()) {
	t := design.TokensOf()
	request := v.destructiveRequestFor(option)
	popW := ui.Untrack(func() float32 { return ui.Current().Theme().Space(78) })
	openSig := ui.NewSignal(v.pendingDestructive == request)
	ui.Watch(v.revSig().Get, func(uint64, uint64) {
		if want := v.pendingDestructive == request; openSig.Peek() != want {
			openSig.Set(want)
		}
	})
	ui.Watch(openSig.Get, func(open, prev bool) {
		if prev && !open && v.pendingDestructive == request {
			v.pendingDestructive = destructiveRequest{}
			notifyActiveView()
		}
	})
	trigger := renderTrigger(openSig.Peek()).Key("popconfirm-" + string(option.kind) + "-" + option.id)
	trigger.OnClick(func() {
		if v.pendingDestructive == request {
			v.pendingDestructive = destructiveRequest{}
			openSig.Set(false)
		} else {
			v.pendingDestructive = request
			openSig.Set(true)
		}
		notifyActiveView()
	})
	var place []ui.Placement
	if alignRight {
		place = []ui.Placement{{Side: ui.SideBottom, Align: s.End, EdgeMargin: t.Space.Rel.Group}}
	}
	studioPopoverSig(trigger, openSig, popoverMotion{kind: design.MotionMenu, width: popW}, func(panel ui.Element) {
		panel.Style(s.Width(popW), s.MaxWidth(s.Percent(100))).Label(option.prompt)
		popoverBody(panel, func() {
			ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Tight)).Children(func() {
				prettyText(option.prompt).Style(s.MinWidth(0))
				dialogActionsRow(func() {
					button(destructiveDismissLabel(option)).Style(s.AlignSelf(s.Start)).OnClick(func() {
						openSig.Set(false)
						if v.pendingDestructive == request {
							v.pendingDestructive = destructiveRequest{}
						}
						notifyActiveView()
					})
					dangerButton(option.confirmLabel).Style(s.AlignSelf(s.Start)).OnClick(func() {
						openSig.Set(false)
						v.pendingDestructive = destructiveRequest{}
						if !option.disabled && v.destructiveTargetValid(request) && onConfirm != nil {
							onConfirm()
						}
						notifyActiveView()
					})
				})
			})
		})
	}, place...)
}

func (v *viewState) destructiveDialogWithTrigger(option destructiveOption, trigger func() ui.Element, onConfirm func()) {
	request := v.destructiveRequestFor(option)
	openSig := ui.NewSignal(v.pendingDestructive == request)
	trigger().Key("alertdialog-" + string(option.kind) + "-" + option.id).OnClick(func() {
		v.pendingDestructive = request
		openSig.Set(true)
		notifyActiveView()
	})
	v.destructiveDialogModalWithSig(option, request, openSig, onConfirm)
}

func (v *viewState) destructiveDialog(option destructiveOption, onConfirm func()) {
	v.destructiveDialogWithTrigger(option, func() ui.Element {
		return dangerButton(option.label).Style(s.AlignSelf(s.Start)).Disabled(option.disabled)
	}, onConfirm)
}
func (s *viewState) dangerIconDestructiveAction(icon func() *ui.SVG, option destructiveOption, onConfirm func()) {
	s.destructiveActionWithTrigger(option, true, func(open bool) ui.Element {
		return dangerIconButton(icon, pick(open, "", option.label)).Label(option.label).Disabled(option.disabled)
	}, onConfirm)
}
func (s *viewState) dangerIconDestructiveDialog(icon func() *ui.SVG, option destructiveOption, onConfirm func()) {
	s.destructiveDialogWithTrigger(option, func() ui.Element {
		return dangerIconButton(icon, option.label).Disabled(option.disabled)
	}, onConfirm)
}

func (s *viewState) destructiveRequestFor(option destructiveOption) destructiveRequest {
	req := destructiveRequest{kind: string(option.kind), id: option.id}
	if option.kind == destructiveStopEngine {
		req.pid, req.startTicks = s.engineState.Pid, s.engineState.StartTicks
		s.dropStaleStopPrompt()
	}
	return req
}

func (s *viewState) destructiveDialogModal(option destructiveOption, onConfirm func()) {
	req := s.destructiveRequestFor(option)
	s.destructiveDialogModalWithSig(option, req, ui.NewSignal(s.pendingDestructive == req), onConfirm)
}

func (s *viewState) destructiveDialogModalWithSig(option destructiveOption, req destructiveRequest, openSig *ui.Signal[bool], onConfirm func()) {
	ui.Watch(s.revSig().Get, func(uint64, uint64) {
		if want := s.pendingDestructive == req; openSig.Peek() != want {
			openSig.Set(want)
		}
	})
	studioAlertDialogStyledSig(openSig, design.AlertDialogOptions{
		DialogOptions: design.DialogOptions{Key: "destructive-" + req.kind + "-" + req.id, Label: option.label},
		Title:         option.label, Message: option.prompt, ConfirmLabel: option.confirmLabel, CancelLabel: destructiveDismissLabel(option),
	}, true, func() {
		s.pendingDestructive = destructiveRequest{}
		if !option.disabled && s.destructiveTargetValid(req) && onConfirm != nil {
			onConfirm()
		}
		notifyActiveView()
	}, func() {
		if s.pendingDestructive == req {
			s.pendingDestructive = destructiveRequest{}
			notifyActiveView()
		}
	})
}

func (s *viewState) dropStaleStopPrompt() {
	p := s.pendingDestructive
	switch destructiveKind(p.kind) {
	case destructiveStopEngine:
		if !((s.engineState.State == "starting" || s.engineState.State == "running") && p.pid == s.engineState.Pid && p.startTicks == s.engineState.StartTicks) {
			s.pendingDestructive = destructiveRequest{}
		}
	case destructiveStopService:
		if svc, ok := s.findManagedServiceByID(p.id); !ok || (svc.State != "starting" && svc.State != "running") {
			s.pendingDestructive = destructiveRequest{}
		}
	}
}

func (s *viewState) destructiveTargetValid(req destructiveRequest) bool {
	switch destructiveKind(req.kind) {
	case destructiveCancelRun:
		return s.cancelTargetActive(req.id)
	case destructiveStopEngine:
		return s.engineStoppable() && req.pid == s.engineState.Pid && req.startTicks == s.engineState.StartTicks
	case destructiveStopService:
		svc, ok := s.findManagedServiceByID(req.id)
		return ok && s.serviceStopEnabled(svc, s.activeQueueActivity().active())
	case destructiveStopStandalone:
		m, ok := s.findModelAsset(req.id)
		if !ok {
			return false
		}
		rowState, _, _, _, _ := s.standaloneRowState(m)
		return s.serviceStopEnabled(core.EngineState{State: rowState}, s.activeQueueActivity().active())
	case destructiveStopOrphan, destructiveDiscardOrphan:
		return (s.engineState.State == "orphaned" || s.hasOrphanService(req.id)) && s.idleForEngineStop()
	case destructiveCancelDownload:
		if nodeID, taskID, ok := strings.Cut(req.id, ":"); ok && nodeID != "" && taskID != "" {
			node, found := s.findNode(nodeID)
			return found && node.Online && !s.busy && slices.ContainsFunc(node.Downloads, func(dl core.RemoteDownloadTask) bool {
				return dl.TaskID == taskID && !terminal(dl.State)
			})
		}
		return s.downloadDownloading(req.id) && !s.busy
	case destructiveDeletePreset:
		return s.pendingDeletePreset != nil && recentPresetUniqueID(*s.pendingDeletePreset) == req.id
	}
	return true
}

func (s *viewState) hasOrphanService(id string) bool {
	return slices.ContainsFunc(s.effectiveManagedServices(), func(st core.EngineState) bool {
		return st.State == "orphaned" && (id == "" || st.ServiceID == id || serviceKey(st) == id)
	})
}
func (s *viewState) cancelTargetActive(id string) bool {
	return s.taskStillRunning(id) || (s.speed != nil && s.speed.current != nil && s.speed.current.id == id && s.speed.current.active())
}
func (s *viewState) idleForEngineStop() bool {
	return !s.busy && !s.newTaskPending && s.running() == nil
}
func (s *viewState) engineStoppable() bool {
	return (s.engineState.State == "starting" || s.engineState.State == "running") && s.idleForEngineStop()
}
func cancelRunPrompt(lastRound bool) string { return cancelRunPromptFor("", lastRound) }
func cancelRunPromptFor(locale string, lastRound bool) string {
	return l10n.T(locale, pick(lastRound, "common.confirm.cancel_run.round_prompt", "common.confirm.cancel_run.bundle_prompt"))
}

func (w *viewState) cancelRunGate(id, state string, onConfirm func()) {
	wholeRound := w.task.stage != ""
	opt := destructiveOption{
		kind: destructiveCancelRun, id: id, label: tr("common.confirm.cancel_run.label"), confirmLabel: tr("common.confirm.cancel_run.confirm"),
		dismissLabel: tr("common.confirm.cancel_run.dismiss"), prompt: cancelRunPromptFor(design.ContextLocale(), wholeRound),
		disabled: (w.busy && w.task.stage == "") || state == "cancelling",
	}
	if wholeRound {
		w.dangerIconDestructiveDialog(remixicon.Square, opt, onConfirm)
	} else {
		w.dangerIconDestructiveAction(remixicon.Square, opt, onConfirm)
	}
}

func (w *viewState) stopEngineGate(onConfirm func()) {
	w.dangerIconDestructiveDialog(remixicon.Square, destructiveOption{
		kind: destructiveStopEngine, label: tr("common.confirm.stop_engine.label"), confirmLabel: tr("common.confirm.stop_engine.confirm"),
		dismissLabel: tr("common.confirm.stop_engine.dismiss"), prompt: tr("common.confirm.stop_engine.prompt"),
		disabled: w.busy || w.running() != nil,
	}, onConfirm)
}

func (s *viewState) stopEngineCall() (core.EngineState, *core.ApiError) {
	if s.stopEngineAPI != nil {
		return s.stopEngineAPI()
	}
	if s.service == nil {
		return core.EngineState{}, core.Err("internal_error")
	}
	return s.service.StopEngine()
}

func (s *viewState) cancelRunTask(id string) (core.RunTask, *core.ApiError) {
	if s.cancelRun != nil {
		return s.cancelRun(id)
	}
	if s.service == nil {
		return core.RunTask{}, core.Err("internal_error")
	}
	return s.service.CancelRun(id)
}

func (s *viewState) taskStillRunning(id string) bool {
	if s.remoteView() && !s.activeNodeOnline() {
		return false
	}
	return slices.ContainsFunc(s.activeBenchmarkTasks(), func(task core.RunTask) bool {
		return task.TaskId == id && !terminal(task.State) && task.State != "cancelling"
	})
}

func (s *viewState) downloadDownloading(id string) bool {
	return slices.ContainsFunc(s.downloads, func(task core.DownloadTask) bool { return task.TaskId == id && task.State == "downloading" })
}

func (s *viewState) clearPromptOnNavigation() {
	page := canonicalPageID(s.selected)
	if page == "benchmarks" && s.detailID != "" {
		page += "/" + s.detailID
	}
	if page != s.promptPage {
		s.promptPage, s.pendingDestructive = page, destructiveRequest{}
	}
}

// --- Error Resolution & Recovery Banner ---

const internalErrorScopeKey = "ui_error_scope"

func l10nHasKey(key string) bool { return l10n.HasMessage(l10n.LanguageEn, key) }

func l10nLookupPrefix(locale, prefix, code string) (string, bool) {
	if code == "" || strings.ContainsAny(code, ". ") || !l10nHasKey(prefix+code) {
		return "", false
	}
	return l10n.T(locale, prefix+code), true
}

var knownErrorKeyAliases = map[string]string{
	"checksum_mismatch":                                    "err.install_checksum_failed",
	"cli_upgrade_failed":                                   "core.install.err.auto_upgrade_failed",
	"device_check_timeout":                                 "sweep.err.device_check_timeout",
	"device_check_unavailable":                             "sweep.err.device_check_unavailable",
	"dirty_service_requires_bound_recovery":                "err.dirty_service_recovery_required",
	"download_failed":                                      "core.install.err.download_failed",
	"engine_environment_invalid":                           "err.engine_isolation_invalid",
	"engine_orphaned":                                      "core.engine.err.handle_orphan_first",
	"engine_owner_write_failed":                            "core.engine.err.owner_write_failed",
	"engine_process_isolation_failed":                      "err.engine_isolation_invalid",
	"engine_stop_failed":                                   "core.engine.err.orphan_stop_failed",
	"engine_stopping":                                      "common.conflict.engine_stopping",
	"engine_working_directory_invalid":                     "err.engine_isolation_invalid",
	"install_failed":                                       "core.install.err.auto_install_failed",
	"insufficient_disk_space":                              "err.polystrata.disk_insufficient",
	"invalid_model_source":                                 "err.invalid_request",
	"local_engine_chat_template_unavailable":               "err.chat_template_unavailable",
	"local_engine_installation_ineligible":                 "err.local.installation_invalid",
	"local_engine_installation_rejected":                   "err.local.installation_invalid",
	"local_engine_installation_unreadable":                 "err.local.installation_invalid",
	"local_engine_polystrata_engine_missing":               "err.polystrata.runtime_invalid",
	"local_engine_requires_explicit_candidate":             "err.local.context_speed_unsupported",
	"native_dirty_requires_bound_recovery":                 "err.dirty_service_recovery_required",
	"node_offline":                                         "core.err.node_offline",
	"node_platform_unknown":                                "core.err.node_platform_unknown",
	"not_resumable":                                        "common.conflict.not_resumable",
	"output_exists":                                        "common.conflict.output_exists",
	"output_name_exhausted":                                "core.err.output_name_exhausted",
	"polystrata_config_required":                           "err.polystrata.config_missing",
	"polystrata_credentialed_env_url":                      "err.polystrata.plaintext_credential_rejected",
	"polystrata_gguf_architecture_unsupported":             "err.polystrata.model_unsupported",
	"preflight_missing":                                    "err.blocked",
	"previous_local_process_still_alive":                   "err.old_service_still_alive",
	"python_runtime_unavailable":                           "err.python_runtime_unavailable",
	"remote_rpc_failed":                                    "core.err.remote_rpc_failed",
	"run_incomplete":                                       "err.incomplete",
	"run_stop_timeout":                                     "sweep.err.run_stop_timeout",
	"run_unreadable":                                       "sweep.err.run_unreadable",
	"service_active":                                       "common.conflict.run_or_engine_active",
	"startup_timeout":                                      "err.engine_start_timeout",
	"sweep_corrupt":                                        "sweep.err.corrupt",
	"sweep_engine_unsupported":                             "sweep.block.engine_unsupported",
	"sweep_nothing_to_run":                                 "sweep.block.nothing_to_run",
	"sweep_too_large":                                      "sweep.err.too_large",
	"unsupported_engine_build_requires_adapter_validation": "err.unsupported_engine_build",
	"unsupported_format":                                   "core.report.err.unsupported_format",
	"unsupported_report_format":                            "core.report.err.unsupported_format",
	"xcode_clt_missing":                                    "err.polystrata.xcode_clt_missing",
}

func humanKnownFor(locale, code string) (string, bool) {
	if code == "" || code == "unknown_code" || code == "model_context_unsupported_detail" {
		return "", false
	}
	if key, ok := knownErrorKeyAliases[code]; ok {
		return l10n.T(locale, key), true
	}
	if rest, ok := strings.CutPrefix(code, "local_engine_"); ok {
		return l10nLookupPrefix(locale, "err.local.", rest)
	}
	if rest, ok := strings.CutPrefix(code, "polystrata_"); ok {
		return l10nLookupPrefix(locale, "err.polystrata.", rest)
	}
	return l10nLookupPrefix(locale, "err.", code)
}

func stringDetail(details map[string]any, key string) string { v, _ := details[key].(string); return v }

func detailInt64(details map[string]any, key string) (int64, bool) {
	switch v := details[key].(type) {
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		return int64(v), true
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n, true
		}
		if f, err := v.Float64(); err == nil {
			return int64(f), true
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

func contextLimitLine(e *core.ApiError) string {
	if e == nil || (e.Code != "model_context_unsupported" && !slices.Contains(e.Limitations, "model_context_unsupported")) {
		return ""
	}
	reqCtx, okReq := detailInt64(e.Details, "requested_context_size")
	maxCtx, okMax := detailInt64(e.Details, "max_context_size")
	if !okReq || !okMax || reqCtx <= 0 || maxCtx <= 0 {
		return ""
	}
	return l10n.TRf("err.model_context_unsupported_detail", "requested", strconv.FormatInt(reqCtx, 10), "max", strconv.FormatInt(maxCtx, 10))
}

func isBoilerplateErrorMessage(code, rawMsg string, details map[string]any) bool {
	msg := strings.TrimSpace(rawMsg)
	if msg == "" || msg == code {
		return true
	}
	reason, scope, ver := strings.TrimSpace(stringDetail(details, "reason")), strings.TrimSpace(stringDetail(details, internalErrorScopeKey)), strings.TrimPrefix(core.Version, "v")
	for _, loc := range []string{"", l10n.LanguageEn, l10n.LanguageZhHans} {
		if known, ok := humanKnownFor(loc, code); ok && msg == strings.TrimSpace(known) {
			return true
		}
		if code != "" && msg == strings.TrimSpace(l10n.T(loc, "core.err."+code)) {
			return true
		}
		if code == "conflict" && reason != "" {
			if lbl := strings.TrimSpace(conflictReasonLabelFor(loc, reason)); lbl != "" && msg == lbl {
				return true
			}
			if reason == "output_exists" && msg == strings.TrimSpace(l10n.T(loc, "core.err.output_exists")) {
				return true
			}
		}
		if scope == "node_upgrade" {
			if key, ok := nodeUpgradeErrorKeys[code]; ok {
				base := strings.TrimSpace(l10n.Tf(loc, key, "version", ver))
				if msg == base {
					return true
				}
				if d := strings.TrimSpace(stringDetail(details, "detail")); d != "" && msg == strings.TrimSpace(l10n.Tf(loc, "nodes.lib.dl_error_detail", "reason", base, "detail", d)) {
					return true
				}
			}
		}
	}
	return false
}

func resolveErrorHeadline(e *core.ApiError) (string, bool) {
	if e == nil {
		return "", false
	}
	if stringDetail(e.Details, internalErrorScopeKey) == "node_upgrade" {
		if key, ok := nodeUpgradeErrorKeys[e.Code]; ok {
			return l10n.TRf(key, "version", strings.TrimPrefix(core.Version, "v")), true
		}
	}
	if e.Code == "conflict" {
		if label := conflictReasonLabel(strings.TrimSpace(stringDetail(e.Details, "reason"))); label != "" {
			return label, true
		}
	}
	if msg, ok := humanKnown(e.Code); ok {
		return msg, true
	}
	if trimmed := strings.TrimSpace(e.Message); trimmed != "" && trimmed != e.Code {
		return trimmed, false
	}
	return human(e.Code), false
}

func resolveErrorHeadlineText(e *core.ApiError) string { h, _ := resolveErrorHeadline(e); return h }

func resolveErrorBannerParts(e *core.ApiError) (headline string, extraLines []string, detailText, logTailText string) {
	if e == nil {
		return "", nil, "", ""
	}
	var matchedKnown bool
	headline, matchedKnown = resolveErrorHeadline(e)
	seen := map[string]bool{headline: true}
	addExtra := func(line string) {
		if line != "" && !seen[line] {
			seen[line], extraLines = true, append(extraLines, line)
		}
	}
	addExtra(contextLimitLine(e))
	if e.Code == "run_incomplete" {
		if stop := strings.TrimSpace(stringDetail(e.Details, "stop_reason")); stop != "" {
			addExtra(l10n.TR("common.stop_reason") + ": " + stopReasonLabelFor(stop))
		}
	}
	for _, v := range e.Limitations {
		if v != e.Code {
			if msg, ok := humanKnown(v); ok {
				addExtra(msg)
			}
		}
	}
	detailText, logTailText = strings.TrimSpace(stringDetail(e.Details, "detail")), strings.TrimSpace(stringDetail(e.Details, "log_tail"))
	if matchedKnown && detailText == "" && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details) {
		if distinct := strings.TrimSpace(e.Message); distinct != "" && !seen[distinct] {
			detailText = distinct
		}
	}
	return headline, extraLines, detailText, logTailText
}

func resolveErrorBannerCopy(e *core.ApiError) (string, []string) {
	if e == nil {
		return "", nil
	}
	headline, extraLines, detailText, _ := resolveErrorBannerParts(e)
	if strings.TrimSpace(stringDetail(e.Details, "detail")) == "" && detailText != "" {
		extraLines = append(extraLines, detailText)
	}
	return headline, extraLines
}

func formatSpeedErrorText(e *core.ApiError) string {
	if e == nil {
		return ""
	}
	headline, extraLines, detailText, _ := resolveErrorBannerParts(e)
	parts := append(appendNonEmpty(nil, headline), extraLines...)
	if detailText != "" && detailText != headline {
		parts = append(parts, detailText)
	}
	return strings.Join(parts, l10n.TR("common.list_separator"))
}

func distinctErrorLimitations(e *core.ApiError) []string {
	if e == nil || len(e.Limitations) == 0 {
		return nil
	}
	code, seen := strings.TrimSpace(e.Code), map[string]bool{}
	var out []string
	for _, item := range e.Limitations {
		if v := strings.TrimSpace(item); v != "" && v != code && !seen[v] {
			seen[v], out = true, append(out, v)
		}
	}
	return out
}

func formatErrorDiagnostics(e *core.ApiError, customHeadline string) string {
	if e == nil {
		return ""
	}
	headline, extraLines, detailText, logTailText := resolveErrorBannerParts(e)
	headline = cmp.Or(strings.TrimSpace(customHeadline), headline)
	lines := appendNonEmpty(nil, headline)
	if e.Code != "" {
		lines = append(lines, "code: "+e.Code)
	}
	if lims := distinctErrorLimitations(e); len(lims) > 0 {
		lines = append(lines, "limitations: "+strings.Join(lims, ", "))
	}
	for _, line := range extraLines {
		if line != "" && line != headline {
			lines = append(lines, line)
		}
	}
	if detailText != "" {
		lines = append(lines, "detail:\n"+detailText)
	}
	if logTailText != "" {
		lines = append(lines, "log_tail:\n"+logTailText)
	}
	return strings.Join(lines, "\n")
}

func filterErrorRestDetails(details map[string]any) map[string]any {
	if len(details) == 0 {
		return nil
	}
	rest := make(map[string]any, len(details))
	for k, v := range details {
		if k != "detail" && k != "log_tail" && k != internalErrorScopeKey {
			rest[k] = v
		}
	}
	return rest
}

type errorRecoveryBannerSpec struct {
	title, customHeadline, targetNodeID string
	err                                 *core.ApiError
	actions                             func()
	animate                             bool
}

func errorRecoveryBanner(e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(errorRecoveryBannerSpec{err: e, actions: actions, animate: true})
}
func errorRecoveryBannerForNode(nodeID string, e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(errorRecoveryBannerSpec{targetNodeID: nodeID, err: e, actions: actions, animate: true})
}
func errorRecoveryBannerInReveal(e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(errorRecoveryBannerSpec{err: e, actions: actions, animate: false})
}
func errorRecoveryBannerWithHeadline(title, customHeadline string, e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(errorRecoveryBannerSpec{title: title, customHeadline: customHeadline, err: e, actions: actions, animate: true})
}
func renderErrorFeedbackActions(owner *viewState, targetNodeID string, e *core.ApiError, headline string) {
	renderErrorFeedbackActionsWithLogKey(owner, targetNodeID, e, headline, "")
}

func renderErrorFeedbackActionsWithLogKey(owner *viewState, targetNodeID string, e *core.ApiError, headline, pendingLogKey string) {
	if e == nil {
		return
	}
	if diagText := formatErrorDiagnostics(e, headline); diagText != "" {
		outlineIconButton(remixicon.Copy, tr("common.error.copy_diagnostics")).OnClick(func() {
			copiedMsg, failedMsg := tr("common.error.diagnostics_copied"), tr("common.error.diagnostics_copy_failed")
			ui.Current().WriteClipboardThen(diagText, func(err error) {
				if owner != nil {
					if err != nil {
						owner.enqueueErrorToast(failedMsg)
					} else {
						owner.enqueueStatusToast(copiedMsg)
					}
					owner.flushToasts()
					return
				}
				if c := ui.Current(); c != nil {
					id, kind, msg, dur := "studio-status-toast", toastKindStatus, copiedMsg, statusToastDuration(copiedMsg)
					if err != nil {
						id, kind, msg, dur = "studio-error-toast", toastKindDanger, failedMsg, 5*time.Second
					}
					setToastRenderData(id, toastRenderData{ID: id, Kind: kind, Phase: 1, CreatedAt: design.FrameNow(), Duration: dur})
					c.AddToast(ui.Toast{ID: id, Title: msg, Timeout: dur, OnClose: func() { deleteToastRenderDataIfPhase(id, 1) }})
				}
			})
		})
	}
	if owner != nil {
		outlineIconButton(remixicon.MessageSquare, tr("feedback.action.report_issue")).OnClick(func() {
			owner.openFeedbackDialogFromErrorForNode(targetNodeID, e, headline)
			owner.attachPendingFeedbackLog(pendingLogKey, targetNodeID, e, headline)
			notifyActiveView()
		})
	}
}

func renderErrorRecoveryBanner(spec errorRecoveryBannerSpec) {
	if spec.err == nil {
		return
	}
	e := spec.err
	message, extraLines, detailText, logTailText := resolveErrorBannerParts(e)
	message = cmp.Or(strings.TrimSpace(spec.customHeadline), message)
	restDetails := filterErrorRestDetails(e.Details)
	hasDiagMeta := e.Code != "" || len(distinctErrorLimitations(e)) > 0 || len(restDetails) > 0
	var detailsFn func()
	if len(extraLines) > 0 || detailText != "" || logTailText != "" || hasDiagMeta {
		detailsFn = func() {
			t, scale := design.TokensOf(), design.StateScale(design.StateDanger)
			if len(extraLines) > 0 {
				vStack(t.Space.Rel.Atomic, func() {
					for _, msg := range extraLines {
						prettyText(msg).Style(s.FontSize(t.Type.Caption), s.LineHeight(1.45), s.TextColor(scale.Fg))
					}
				})
			}
			if detailText != "" {
				if strings.Contains(detailText, "\n") {
					diagnosticLogBlock("error-detail-"+e.Code, "", detailText, false)
				} else {
					diagnosticCalloutLine(detailText, design.StateDanger)
				}
			}
			if logTailText != "" {
				diagnosticLogBlock("error-log-"+e.Code, tr("services.exited.log_tail"), logTailText, false)
			}
			if hasDiagMeta {
				diagnosticDetailsFold(e, restDetails)
			}
		}
	}
	host := ui.Column().Key("error-banner-" + e.Code).Style(s.Width(s.Fill))
	if spec.animate {
		host.Style(collapseTransition())
	}
	owner := activeFrameViewState()
	host.Children(func() {
		noticeBanner(noticeBannerOptions{
			Key: "error-notice-" + e.Code + "-" + spec.title, Kind: design.StateDanger, Icon: remixicon.CircleAlert,
			Title: spec.title, Message: message, NoTransition: true, Details: detailsFn,
			Actions: func() {
				renderErrorFeedbackActions(owner, spec.targetNodeID, e, message)
				if spec.actions != nil {
					spec.actions()
				}
			},
		})
	})
}

func diagnosticCalloutLine(text string, kind design.StateKind) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	t, scale := design.TokensOf(), design.StateScale(kind)
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Stretch), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
		ui.Box().Style(s.Width(2), s.NoShrink(true), s.Radius(t.Radius.Full), s.Background(pick(currentPreferences().HighContrast, scale.Solid, scale.Border)))
		ui.Text(text).Style(s.FontSize(t.Type.Caption), s.LineHeight(1.45), s.TextColor(t.Color.FgPrimary), s.Grow(1), s.MinWidth(0)).Selectable()
	})
}

func diagnosticLogBlock(key, title, body string, onSunken bool) {
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	c, t := ui.Current(), design.TokensOf()
	bg := pick(onSunken, t.Color.Surface, t.Color.Sunken)
	border := pick(c.Theme().Dark && !c.Preferences().HighContrast, t.Color.BorderSubtle, t.Color.BorderDefault)
	ui.Column().Key(key).Style(s.Width(s.Fill), s.MinWidth(0), s.Radius(t.Radius.Control), s.Background(bg), s.BorderWidth(1), s.BorderColor(border)).Children(func() {
		if title != "" {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
				design.Icon(remixicon.Code).Style(s.Width(12), s.Height(12), s.NoShrink(true), s.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
				ui.Text(title).Style(s.FontSize(t.Type.ShellLabel), s.FontWeight(500), s.TextColor(t.Color.FgSecondary), s.SingleLine(true))
			})
			cardDivider()
		}
		scrollHost, scrollSt := ui.Column().Key("err-diag-scroll-host-"+key).Style(s.Width(s.Fill), s.MaxHeight(180)), ui.NewScrollState()
		scrollHost.Children(func() {
			sc := design.ScrollView(design.ScrollViewOptions{}).Key("err-diag-scroll-"+key).Style(s.Width(s.Fill), s.MaxHeight(180)).TrackScroll(scrollSt).Scrollbars(false)
			sc.Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
					ui.Text(body).Style(s.Font("monospace"), s.FontSize(currentTheme().Rem(0.86)), s.LineHeight(1.5), s.TextColor(t.Color.FgPrimary)).Selectable()
				})
			})
			design.RenderOverlayScrollbars(scrollHost, sc, design.OverlayScrollbarOptions{Key: "err-diag-" + key, Scroll: scrollSt, Vertical: true, HitZoneWidth: scrollbarGutter, SurfaceColor: bg})
		})
	})
}

func diagnosticDetailsFold(e *core.ApiError, restDetails map[string]any) {
	t := design.TokensOf()
	chip := func(code string) {
		bdr := pick(currentTheme().Dark && !currentPreferences().HighContrast, t.Color.BorderSubtle, t.Color.BorderDefault)
		ui.Box().Style(s.NoShrink(true), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), s.Radius(t.Radius.XS), s.Background(t.Color.Sunken), s.BorderWidth(1), s.BorderColor(bdr)).Children(func() {
			ui.Text(code).Style(s.Font("monospace"), s.FontSize(currentTheme().Rem(0.84)), s.TextColor(t.Color.FgPrimary), s.SingleLine(true)).Selectable()
		})
	}
	labelMinW := max(float32(76), currentTheme().Rem(6.2))
	for _, key := range []string{"common.error.code_label", "common.error.limitations_label"} {
		if w := float32(math.Ceil(float64(cachedMeasureTextWidth(tr(key), t.Type.Caption, 0, false)))) + 2; w > labelMinW {
			labelMinW = w
		}
	}
	metaRow := func(label string, fn func()) {
		hWrap(t.Space.Rel.Tight, func() {
			ui.Text(label).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgTertiary), s.MinWidth(labelMinW), s.SingleLine(true))
			ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(fn)
		})
	}
	design.FoldKeyedWith("error-details-"+e.Code, tr("common.error.details"), true, true, func() {
		if e.Code != "" {
			metaRow(tr("common.error.code_label"), func() { chip(e.Code) })
		}
		if lims := distinctErrorLimitations(e); len(lims) > 0 {
			metaRow(tr("common.error.limitations_label"), func() {
				for _, item := range lims {
					chip(item)
				}
			})
		}
		if len(restDetails) > 0 {
			kvview("kv-error-details", restDetails)
		}
	})
}
