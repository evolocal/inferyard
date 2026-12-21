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
	Key, Label, Title, Subtitle, ID, ScrollKey string
	CopyableID, GuardClose, SuspendDismiss     bool
	HeaderTools, Footer, OnCloseAttempt        func()
	HeaderToolsKey                             any
	ScrollOptions                              design.DrawerScrollOptions
	Width                                      float32
}

func copyStudioTextAction(text string) func() {
	owner, trimmed := activeFrameViewState(), strings.TrimSpace(text)
	return func() {
		if trimmed == "" {
			return
		}
		if target := cmp.Or(owner, activeFrameViewState()); target != nil {
			target.copyToClipboardKeys(trimmed, "common.copied", "common.copy_failed")
		} else if c := ui.Current(); c != nil {
			c.WriteClipboard(trimmed)
		}
	}
}
func drawer(open *bool, options drawerOptions, build func(panel ui.Element)) {
	drawerSig(bindSignal(open, true), options, build)
}
func drawerSig(sig *ui.Signal[bool], options drawerOptions, build func(panel ui.Element)) {
	owner, label := activeFrameViewState(), cmp.Or(options.Label, options.Title)
	var headerFn func(func())
	var hKey any
	if options.Title != "" || options.Subtitle != "" || options.ID != "" || options.HeaderTools != nil {
		headerFn = func(requestClose func()) {
			if owner != nil {
				defer owner.bindFrameViewState()()
			}
			t, hasMeta := design.TokensOf(), options.Subtitle != "" || options.ID != ""
			ui.Row().Style(wFill, s.Align(pick(hasMeta, s.Start, s.Center)), s.Gap(t.Space.Rel.Tight)).Children(func() {
				vGrow(t.Space.Rel.Atomic, func() {
					emitIf(options.Title != "", func() { heading(options.Title, 2).Style(s.MinWidth(0)) })
					emitIf(hasMeta, func() {
						hWrap(t.Space.Rel.Tight, func() {
							emitIf(options.Subtitle != "", func() { truncText(options.Subtitle, t.Type.Caption, 400, t.Color.FgSecondary, false) })
							emitIf(options.ID != "", func() {
								if !options.CopyableID {
									truncTextMiddle(options.ID, t.Type.ShellLabel, 400, t.Color.FgTertiary, true)
									return
								}
								btn := ui.ButtonBase().Style(maxFill, s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), s.Radius(t.Radius.XS),
									s.Background(t.Color.Sunken), s.Hover(s.Background(t.Color.SurfaceHover)), s.Pressed(s.Background(t.Color.SurfacePressed))).Label(tr("common.copy") + " " + options.ID).OnClick(copyStudioTextAction(options.ID))
								btn.Children(func() {
									truncTextMiddleNoFocus(options.ID, t.Type.ShellLabel, 400, t.Color.FgSecondary, true).Style(s.MinWidth(0))
									svgGlyph(remixicon.Copy, 12, t.Color.FgTertiary)
								})
								design.Tooltip(btn, tr("common.copy"))
							})
						}).Style(s.MinWidth(0))
					})
				})
				tipRow(t.Space.Rel.Atomic, func() {
					emitIf(options.HeaderTools != nil, options.HeaderTools)
					closeBtn := design.Button("", design.ButtonGhost).Style(s.Width(28), s.Height(28), noShrink, s.Padding(0), s.Radius(t.Radius.Control)).
						Label(pick(label != "", trf("common.drawer.close_title", "title", label), tr("common.close"))).OnClick(requestClose)
					closeBtn.Children(func() { svgGlyph(remixicon.X, 16, t.Color.FgSecondary) })
					design.Tooltip(closeBtn, tr("common.close"))
				}, noShrink)
			})
		}
		emitIf(options.HeaderTools == nil || options.HeaderToolsKey != nil, func() {
			hKey = [6]any{options.Title, options.Subtitle, options.ID, label, design.ContextLocale(), options.CopyableID}
			emitIf(options.HeaderToolsKey != nil, func() { hKey = [2]any{hKey, options.HeaderToolsKey} })
		})
	}
	design.DrawerFrame(sig, design.DrawerFrameOptions{
		Key: cmp.Or(options.Key, options.ScrollKey), Label: label, Width: options.Width,
		GuardClose: options.GuardClose, SuspendDismiss: options.SuspendDismiss, OnCloseAttempt: options.OnCloseAttempt, Header: headerFn, HeaderKey: hKey,
	}, func(panel ui.Element) {
		if owner != nil {
			defer owner.bindFrameViewState()()
		}
		if options.Footer != nil {
			drawerScrollScaffoldWithOptions(cmp.Or(options.ScrollKey, options.ID, label, "drawer"), options.ScrollOptions, func() { emitIf(build != nil, func() { build(panel) }) }, options.Footer)
		} else if build != nil {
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
	drag, owner, wrappedBuild := pick(options.WindowDragHeight > 0, options.WindowDragHeight, sidebar.HeaderHeight()), activeFrameViewState(), build
	emitIf(owner != nil && build != nil, func() { wrappedBuild = func(panel ui.Element) { defer owner.bindFrameViewState()(); build(panel) } })
	design.DialogFrame(open, design.DialogFrameOptions{
		Key: options.Key, Label: options.Label, Width: width, Inset: options.Inset, WindowDragHeight: drag,
		DisableWindowDrag: options.DisableWindowDrag, DisableBackdropClose: options.DisableBackdropClose, DisableEscapeClose: options.DisableEscapeClose,
	}, wrappedBuild)
}
func confirmAlertDialog(open *bool, label, title, msg, confirmLabel, cancelLabel string, destructive bool, onConfirm func(), onCancel ...func()) {
	studioAlertDialogStyledSig(bindSignal(open, true), design.AlertDialogOptions{DialogOptions: design.DialogOptions{Label: label}, Title: title, Message: msg, ConfirmLabel: confirmLabel, CancelLabel: cmp.Or(cancelLabel, tr("common.cancel"))}, destructive, onConfirm, onCancel...)
}
func studioAlertDialogStyledSig(open *ui.Signal[bool], options design.AlertDialogOptions, destructive bool, onConfirm func(), onCancel ...func()) {
	if open == nil {
		return
	}
	opts, resolvedByButton := options.DialogOptions, false
	opts.Label = cmp.Or(opts.Label, options.Title)
	var cancelFn func()
	emitIf(len(onCancel) > 0, func() { cancelFn = onCancel[0] })
	ui.Watch(open.Get, func(cur, prev bool) {
		if cur && !prev {
			resolvedByButton = false
		} else if prev && !cur && !resolvedByButton && cancelFn != nil {
			cancelFn()
		}
	})
	studioDialogSig(open, opts, 0, func(panel ui.Element) {
		panel.Role(ui.RoleAlertDialog)
		design.DialogScrollScaffold("alert-dlg-"+opts.Label,
			func() {
				emitIf(options.Title != "", func() { design.Text(options.Title).Style(s.FontWeight(s.Bold), s.Balance(true)) })
			},
			func() {
				emitIf(options.Message != "", func() {
					prettyText(options.Message).Style(s.TextColor(design.TokensOf().Color.FgSecondary), s.MinWidth(0))
				})
			},
			func() {
				resolve := func(fn func()) func() {
					return func() { resolvedByButton = true; open.Set(false); emitIf(fn != nil, fn) }
				}
				emitIf(!options.HideCancel, func() { button(options.CancelLabel).OnClick(resolve(cancelFn)) })
				pick(destructive, solidDangerButton, primaryButton)(options.ConfirmLabel).OnClick(resolve(onConfirm))
			},
		)
	})
}

type alertDialogSpec struct {
	Key, Title    string
	WidthSpaces   float32
	Body, Actions func()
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

func (v *viewState) syncPendingDestructive(req destructiveRequest, openSig *ui.Signal[bool]) {
	ui.Watch(v.revSig().Get, func(uint64, uint64) {
		emitIf(openSig.Peek() != (v.pendingDestructive == req), func() { openSig.Set(v.pendingDestructive == req) })
	})
}
func (v *viewState) confirmDestructive(option destructiveOption, req destructiveRequest, onConfirm func()) {
	v.pendingDestructive = destructiveRequest{}
	emitIf(!option.disabled && v.destructiveTargetValid(req) && onConfirm != nil, onConfirm)
	notifyActiveView()
}
func (v *viewState) destructiveAction(option destructiveOption, onConfirm func()) {
	v.destructiveActionWithTrigger(option, false, func(bool) ui.Element {
		return dangerButton(option.label).Style(s.AlignSelf(s.Start)).Disabled(option.disabled)
	}, onConfirm)
}
func (v *viewState) destructiveActionWithTrigger(option destructiveOption, alignRight bool, renderTrigger func(open bool) ui.Element, onConfirm func()) {
	t, request := design.TokensOf(), v.destructiveRequestFor(option)
	popW, openSig := ui.Untrack(func() float32 { return ui.Current().Theme().Space(78) }), ui.NewSignal(v.pendingDestructive == request)
	v.syncPendingDestructive(request, openSig)
	ui.Watch(openSig.Get, func(open, prev bool) {
		emitIf(prev && !open && v.pendingDestructive == request, func() { v.pendingDestructive = destructiveRequest{}; notifyActiveView() })
	})
	trigger := renderTrigger(openSig.Peek()).Key("popconfirm-" + string(option.kind) + "-" + option.id)
	trigger.OnClick(notifyClick(func() {
		next := v.pendingDestructive != request
		v.pendingDestructive = pick(next, request, destructiveRequest{})
		openSig.Set(next)
	}))
	place := pick[[]ui.Placement](alignRight, []ui.Placement{{Side: ui.SideBottom, Align: s.End, EdgeMargin: t.Space.Rel.Group}}, nil)
	studioPopoverSig(trigger, openSig, popoverMotion{kind: design.MotionMenu, width: popW}, func(panel ui.Element) {
		panel.Style(s.Width(popW), maxFill).Label(option.prompt)
		popoverBody(panel, func() {
			ui.Column().Style(fillMin0, s.Gap(t.Space.Rel.Tight)).Children(func() {
				prettyText(option.prompt).Style(s.MinWidth(0))
				dialogActionsRow(func() {
					button(cmp.Or(option.dismissLabel, tr("common.confirm.dismiss"))).Style(s.AlignSelf(s.Start)).OnClick(notifyClick(func() {
						openSig.Set(false)
						emitIf(v.pendingDestructive == request, func() { v.pendingDestructive = destructiveRequest{} })
					}))
					dangerButton(option.confirmLabel).Style(s.AlignSelf(s.Start)).OnClick(func() { openSig.Set(false); v.confirmDestructive(option, request, onConfirm) })
				})
			})
		})
	}, place...)
}
func (v *viewState) destructiveDialogWithTrigger(option destructiveOption, trigger func() ui.Element, onConfirm func()) {
	request := v.destructiveRequestFor(option)
	openSig := ui.NewSignal(v.pendingDestructive == request)
	trigger().Key("alertdialog-" + string(option.kind) + "-" + option.id).OnClick(notifyClick(func() { v.pendingDestructive = request; openSig.Set(true) }))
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
	s.destructiveDialogWithTrigger(option, func() ui.Element { return dangerIconButton(icon, option.label).Disabled(option.disabled) }, onConfirm)
}
func (s *viewState) destructiveRequestFor(option destructiveOption) destructiveRequest {
	req := destructiveRequest{kind: string(option.kind), id: option.id}
	emitIf(option.kind == destructiveStopEngine, func() { req.pid, req.startTicks = s.engineState.Pid, s.engineState.StartTicks; s.dropStaleStopPrompt() })
	return req
}
func (s *viewState) destructiveDialogModal(option destructiveOption, onConfirm func()) {
	req := s.destructiveRequestFor(option)
	s.destructiveDialogModalWithSig(option, req, ui.NewSignal(s.pendingDestructive == req), onConfirm)
}
func (s *viewState) destructiveDialogModalWithSig(option destructiveOption, req destructiveRequest, openSig *ui.Signal[bool], onConfirm func()) {
	s.syncPendingDestructive(req, openSig)
	studioAlertDialogStyledSig(openSig, design.AlertDialogOptions{
		DialogOptions: design.DialogOptions{Key: "destructive-" + req.kind + "-" + req.id, Label: option.label},
		Title:         option.label, Message: option.prompt, ConfirmLabel: option.confirmLabel, CancelLabel: cmp.Or(option.dismissLabel, tr("common.confirm.dismiss")),
	}, true, func() { s.confirmDestructive(option, req, onConfirm) }, func() {
		emitIf(s.pendingDestructive == req, func() { s.pendingDestructive = destructiveRequest{}; notifyActiveView() })
	})
}
func (s *viewState) dropStaleStopPrompt() {
	p := s.pendingDestructive
	switch destructiveKind(p.kind) {
	case destructiveStopEngine:
		emitIf(!((s.engineState.State == "starting" || s.engineState.State == "running") && p.pid == s.engineState.Pid && p.startTicks == s.engineState.StartTicks), func() { s.pendingDestructive = destructiveRequest{} })
	case destructiveStopService:
		svc, ok := s.findManagedServiceByID(p.id)
		emitIf(!ok || (svc.State != "starting" && svc.State != "running"), func() { s.pendingDestructive = destructiveRequest{} })
	}
}
func (s *viewState) destructiveTargetValid(req destructiveRequest) bool {
	idle := !s.busy && !s.newTaskPending && s.running() == nil
	switch destructiveKind(req.kind) {
	case destructiveCancelRun:
		return s.taskStillRunning(req.id) || (s.speed != nil && s.speed.current != nil && s.speed.current.id == req.id && s.speed.current.active())
	case destructiveStopEngine:
		return (s.engineState.State == "starting" || s.engineState.State == "running") && idle && req.pid == s.engineState.Pid && req.startTicks == s.engineState.StartTicks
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
		return idle && (s.engineState.State == "orphaned" || slices.ContainsFunc(s.effectiveManagedServices(), func(st core.EngineState) bool {
			return st.State == "orphaned" && (req.id == "" || st.ServiceID == req.id || serviceKey(st) == req.id)
		}))
	case destructiveCancelDownload:
		if nodeID, taskID, ok := strings.Cut(req.id, ":"); ok && nodeID != "" && taskID != "" {
			node, found := s.findNode(nodeID)
			return found && node.Online && !s.busy && slices.ContainsFunc(node.Downloads, func(dl core.RemoteDownloadTask) bool { return dl.TaskID == taskID && !terminal(dl.State) })
		}
		return !s.busy && slices.ContainsFunc(s.downloads, func(task core.DownloadTask) bool { return task.TaskId == req.id && task.State == "downloading" })
	case destructiveDeletePreset:
		return s.pendingDeletePreset != nil && recentPresetUniqueID(*s.pendingDeletePreset) == req.id
	}
	return true
}
func cancelRunPrompt(lastRound bool) string { return cancelRunPromptFor("", lastRound) }
func cancelRunPromptFor(locale string, lastRound bool) string {
	return l10n.T(locale, pick(lastRound, "common.confirm.cancel_run.round_prompt", "common.confirm.cancel_run.bundle_prompt"))
}
func (w *viewState) cancelRunGate(id, state string, onConfirm func()) {
	wholeRound := w.task.stage != ""
	pick(wholeRound, w.dangerIconDestructiveDialog, w.dangerIconDestructiveAction)(remixicon.Square, destructiveOption{
		destructiveCancelRun, id, tr("common.confirm.cancel_run.label"), tr("common.confirm.cancel_run.confirm"),
		tr("common.confirm.cancel_run.dismiss"), cancelRunPromptFor(design.ContextLocale(), wholeRound),
		(w.busy && w.task.stage == "") || state == "cancelling",
	}, onConfirm)
}
func (w *viewState) stopEngineGate(onConfirm func()) {
	w.dangerIconDestructiveDialog(remixicon.Square, destructiveOption{
		destructiveStopEngine, "", tr("common.confirm.stop_engine.label"), tr("common.confirm.stop_engine.confirm"),
		tr("common.confirm.stop_engine.dismiss"), tr("common.confirm.stop_engine.prompt"), w.busy || w.running() != nil,
	}, onConfirm)
}
func (s *viewState) stopEngineCall() (core.EngineState, *core.ApiError) {
	if s.stopEngineAPI != nil {
		return s.stopEngineAPI()
	}
	return pick(s.service != nil, func() (core.EngineState, *core.ApiError) { return s.service.StopEngine() }, func() (core.EngineState, *core.ApiError) { return core.EngineState{}, core.Err("internal_error") })()
}
func (s *viewState) cancelRunTask(id string) (core.RunTask, *core.ApiError) {
	if s.cancelRun != nil {
		return s.cancelRun(id)
	}
	return pick(s.service != nil, func() (core.RunTask, *core.ApiError) { return s.service.CancelRun(id) }, func() (core.RunTask, *core.ApiError) { return core.RunTask{}, core.Err("internal_error") })()
}
func (s *viewState) taskStillRunning(id string) bool {
	return (!s.remoteView() || s.activeNodeOnline()) && slices.ContainsFunc(s.activeBenchmarkTasks(), func(task core.RunTask) bool {
		return task.TaskId == id && !terminal(task.State) && task.State != "cancelling"
	})
}
func (s *viewState) clearPromptOnNavigation() {
	page := canonicalPageID(s.selected)
	emitIf(page == "benchmarks" && s.detailID != "", func() { page += "/" + s.detailID })
	emitIf(page != s.promptPage, func() { s.promptPage, s.pendingDestructive = page, destructiveRequest{} })
}

// --- Error Resolution & Recovery Banner ---

const internalErrorScopeKey = "ui_error_scope"

func l10nLookupPrefix(locale, prefix, code string) (string, bool) {
	if code == "" || strings.ContainsAny(code, ". ") || !l10n.HasMessage(l10n.LanguageEn, prefix+code) {
		return "", false
	}
	return l10n.T(locale, prefix+code), true
}

var knownErrorKeyAliases = map[string]string{
	"checksum_mismatch": "err.install_checksum_failed", "cli_upgrade_failed": "core.install.err.auto_upgrade_failed", "device_check_timeout": "sweep.err.device_check_timeout",
	"device_check_unavailable": "sweep.err.device_check_unavailable", "dirty_service_requires_bound_recovery": "err.dirty_service_recovery_required", "download_failed": "core.install.err.download_failed",
	"engine_environment_invalid": "err.engine_isolation_invalid", "engine_orphaned": "core.engine.err.handle_orphan_first", "engine_owner_write_failed": "core.engine.err.owner_write_failed",
	"engine_process_isolation_failed": "err.engine_isolation_invalid", "engine_stop_failed": "core.engine.err.orphan_stop_failed", "engine_stopping": "common.conflict.engine_stopping",
	"engine_working_directory_invalid": "err.engine_isolation_invalid", "install_failed": "core.install.err.auto_install_failed", "insufficient_disk_space": "err.polystrata.disk_insufficient",
	"invalid_model_source": "err.invalid_request", "local_engine_chat_template_unavailable": "err.chat_template_unavailable", "local_engine_installation_ineligible": "err.local.installation_invalid",
	"local_engine_installation_rejected": "err.local.installation_invalid", "local_engine_installation_unreadable": "err.local.installation_invalid", "local_engine_polystrata_engine_missing": "err.polystrata.runtime_invalid",
	"local_engine_requires_explicit_candidate": "err.local.context_speed_unsupported", "native_dirty_requires_bound_recovery": "err.dirty_service_recovery_required", "node_offline": "core.err.node_offline",
	"node_platform_unknown": "core.err.node_platform_unknown", "not_resumable": "common.conflict.not_resumable", "output_exists": "common.conflict.output_exists",
	"output_name_exhausted": "core.err.output_name_exhausted", "polystrata_config_required": "err.polystrata.config_missing", "polystrata_credentialed_env_url": "err.polystrata.plaintext_credential_rejected",
	"polystrata_gguf_architecture_unsupported": "err.polystrata.model_unsupported", "preflight_missing": "err.blocked", "previous_local_process_still_alive": "err.old_service_still_alive",
	"python_runtime_unavailable": "err.python_runtime_unavailable", "remote_rpc_failed": "core.err.remote_rpc_failed", "run_incomplete": "err.incomplete",
	"run_stop_timeout": "sweep.err.run_stop_timeout", "run_unreadable": "sweep.err.run_unreadable", "service_active": "common.conflict.run_or_engine_active",
	"startup_timeout": "err.engine_start_timeout", "sweep_corrupt": "sweep.err.corrupt", "sweep_engine_unsupported": "sweep.block.engine_unsupported",
	"sweep_nothing_to_run": "sweep.block.nothing_to_run", "sweep_too_large": "sweep.err.too_large", "unsupported_engine_build_requires_adapter_validation": "err.unsupported_engine_build",
	"unsupported_format": "core.report.err.unsupported_format", "unsupported_report_format": "core.report.err.unsupported_format", "xcode_clt_missing": "err.polystrata.xcode_clt_missing",
}

func humanKnownFor(locale, code string) (string, bool) {
	if code == "" || code == "unknown_code" || code == "model_context_unsupported_detail" {
		return "", false
	}
	if key, ok := knownErrorKeyAliases[code]; ok {
		return l10n.T(locale, key), true
	}
	for _, p := range [2][2]string{{"local_engine_", "err.local."}, {"polystrata_", "err.polystrata."}} {
		if rest, ok := strings.CutPrefix(code, p[0]); ok {
			return l10nLookupPrefix(locale, p[1], rest)
		}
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
		f, err := v.Float64()
		return int64(f), err == nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	}
	return 0, false
}
func isBoilerplateErrorMessage(code, rawMsg string, details map[string]any) bool {
	msg := strings.TrimSpace(rawMsg)
	if msg == "" || msg == code {
		return true
	}
	reason, scope, ver, det := strings.TrimSpace(stringDetail(details, "reason")), strings.TrimSpace(stringDetail(details, internalErrorScopeKey)), strings.TrimPrefix(core.Version, "v"), strings.TrimSpace(stringDetail(details, "detail"))
	for _, loc := range [3]string{"", l10n.LanguageEn, l10n.LanguageZhHans} {
		if known, ok := humanKnownFor(loc, code); (ok && msg == strings.TrimSpace(known)) || (code != "" && msg == strings.TrimSpace(l10n.T(loc, "core.err."+code))) {
			return true
		}
		if code == "conflict" && reason != "" {
			if lbl := strings.TrimSpace(conflictReasonLabelFor(loc, reason)); (lbl != "" && msg == lbl) || (reason == "output_exists" && msg == strings.TrimSpace(l10n.T(loc, "core.err.output_exists"))) {
				return true
			}
		}
		if key := nodeUpgradeErrorKeys[code]; scope == "node_upgrade" && key != "" {
			if base := strings.TrimSpace(l10n.Tf(loc, key, "version", ver)); msg == base || (det != "" && msg == strings.TrimSpace(l10n.Tf(loc, "nodes.lib.dl_error_detail", "reason", base, "detail", det))) {
				return true
			}
		}
	}
	return false
}
func resolveErrorHeadline(e *core.ApiError) (string, bool) {
	if e == nil {
		return "", false
	}
	if key := nodeUpgradeErrorKeys[e.Code]; stringDetail(e.Details, internalErrorScopeKey) == "node_upgrade" && key != "" {
		return l10n.TRf(key, "version", strings.TrimPrefix(core.Version, "v")), true
	}
	if label := conflictReasonLabel(strings.TrimSpace(stringDetail(e.Details, "reason"))); e.Code == "conflict" && label != "" {
		return label, true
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
		emitIf(line != "" && !seen[line], func() { seen[line], extraLines = true, append(extraLines, line) })
	}
	if reqCtx, okR := detailInt64(e.Details, "requested_context_size"); (e.Code == "model_context_unsupported" || slices.Contains(e.Limitations, "model_context_unsupported")) && okR && reqCtx > 0 {
		if maxCtx, okM := detailInt64(e.Details, "max_context_size"); okM && maxCtx > 0 {
			addExtra(l10n.TRf("err.model_context_unsupported_detail", "requested", strconv.FormatInt(reqCtx, 10), "max", strconv.FormatInt(maxCtx, 10)))
		}
	}
	if stop := strings.TrimSpace(stringDetail(e.Details, "stop_reason")); e.Code == "run_incomplete" && stop != "" {
		addExtra(l10n.TR("common.stop_reason") + ": " + stopReasonLabelFor(stop))
	}
	for _, v := range e.Limitations {
		if msg, ok := humanKnown(v); v != e.Code && ok {
			addExtra(msg)
		}
	}
	detailText, logTailText = strings.TrimSpace(stringDetail(e.Details, "detail")), strings.TrimSpace(stringDetail(e.Details, "log_tail"))
	if distinct := strings.TrimSpace(e.Message); matchedKnown && detailText == "" && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details) && distinct != "" && !seen[distinct] {
		detailText = distinct
	}
	return
}
func resolveErrorBannerCopy(e *core.ApiError) (string, []string) {
	if e == nil {
		return "", nil
	}
	headline, extraLines, detailText, _ := resolveErrorBannerParts(e)
	emitIf(strings.TrimSpace(stringDetail(e.Details, "detail")) == "" && detailText != "", func() { extraLines = append(extraLines, detailText) })
	return headline, extraLines
}
func formatSpeedErrorText(e *core.ApiError) string {
	if e == nil {
		return ""
	}
	headline, extraLines, detailText, _ := resolveErrorBannerParts(e)
	parts := append(appendNonEmpty(nil, headline), extraLines...)
	emitIf(detailText != "" && detailText != headline, func() { parts = append(parts, detailText) })
	return strings.Join(parts, l10n.TR("common.list_separator"))
}
func distinctErrorLimitations(e *core.ApiError) (out []string) {
	if e == nil || len(e.Limitations) == 0 {
		return nil
	}
	code, seen := strings.TrimSpace(e.Code), map[string]bool{}
	for _, item := range e.Limitations {
		v := strings.TrimSpace(item)
		emitIf(v != "" && v != code && !seen[v], func() { seen[v], out = true, append(out, v) })
	}
	return
}
func formatErrorDiagnostics(e *core.ApiError, customHeadline string) string {
	if e == nil {
		return ""
	}
	headline, extraLines, detailText, logTailText := resolveErrorBannerParts(e)
	headline = cmp.Or(strings.TrimSpace(customHeadline), headline)
	lims := distinctErrorLimitations(e)
	lines := appendNonEmpty(nil, headline, pick(e.Code != "", "code: "+e.Code, ""), pick(len(lims) > 0, "limitations: "+strings.Join(lims, ", "), ""))
	for _, line := range extraLines {
		emitIf(line != "" && line != headline, func() { lines = append(lines, line) })
	}
	return strings.Join(appendNonEmpty(lines, pick(detailText != "", "detail:\n"+detailText, ""), pick(logTailText != "", "log_tail:\n"+logTailText, "")), "\n")
}
func filterErrorRestDetails(details map[string]any) map[string]any {
	if len(details) == 0 {
		return nil
	}
	rest := make(map[string]any, len(details))
	for k, v := range details {
		emitIf(k != "detail" && k != "log_tail" && k != internalErrorScopeKey, func() { rest[k] = v })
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
					pick(err != nil, owner.enqueueErrorToast, owner.enqueueStatusToast)(pick(err != nil, failedMsg, copiedMsg))
					owner.flushToasts()
				} else if c := ui.Current(); c != nil {
					id, kind, msg, dur := pick(err != nil, "studio-error-toast", "studio-status-toast"), pick(err != nil, toastKindDanger, toastKindStatus), pick(err != nil, failedMsg, copiedMsg), pick(err != nil, 5*time.Second, statusToastDuration(copiedMsg))
					setToastRenderData(id, toastRenderData{ID: id, Kind: kind, Phase: 1, CreatedAt: design.FrameNow(), Duration: dur})
					c.AddToast(ui.Toast{ID: id, Title: msg, Timeout: dur, OnClose: func() { deleteToastRenderDataIfPhase(id, 1) }})
				}
			})
		})
	}
	emitIf(owner != nil, func() {
		outlineIconButton(remixicon.MessageSquare, tr("feedback.action.report_issue")).OnClick(notifyClick(func() {
			owner.openFeedbackDialogFromErrorForNode(targetNodeID, e, headline)
			owner.attachPendingFeedbackLog(pendingLogKey, targetNodeID, e, headline)
		}))
	})
}
func renderErrorDiagnosticBody(prefix string, e *core.ApiError, extraLines []string, detailText, logTailText string, restDetails map[string]any, onSunken, hasDiagMeta bool) {
	t, scale := design.TokensOf(), design.StateScale(design.StateDanger)
	emitIf(len(extraLines) > 0, func() {
		vStack(t.Space.Rel.Atomic, func() {
			for _, msg := range extraLines {
				capTxt(msg, scale.Fg, s.Pretty(true), s.LineHeight(1.45))
			}
		})
	})
	emitIf(detailText != "", func() {
		if strings.Contains(detailText, "\n") {
			diagnosticLogBlock(prefix+"-detail-"+e.Code, "", detailText, onSunken)
		} else {
			diagnosticCalloutLine(detailText, design.StateDanger)
		}
	})
	emitIf(logTailText != "", func() {
		diagnosticLogBlock(prefix+"-log-"+e.Code, tr("services.exited.log_tail"), logTailText, onSunken)
	})
	emitIf(hasDiagMeta, func() { diagnosticDetailsFold(e, restDetails) })
}
func renderErrorRecoveryBanner(spec errorRecoveryBannerSpec) {
	if spec.err == nil {
		return
	}
	e, owner := spec.err, activeFrameViewState()
	message, extraLines, detailText, logTailText := resolveErrorBannerParts(e)
	message, restDetails := cmp.Or(strings.TrimSpace(spec.customHeadline), message), filterErrorRestDetails(e.Details)
	hasDiagMeta := e.Code != "" || len(distinctErrorLimitations(e)) > 0 || len(restDetails) > 0
	var detailsFn func()
	emitIf(len(extraLines) > 0 || detailText != "" || logTailText != "" || hasDiagMeta, func() {
		detailsFn = func() {
			renderErrorDiagnosticBody("error", e, extraLines, detailText, logTailText, restDetails, false, hasDiagMeta)
		}
	})
	ui.Column().Key("error-banner-"+e.Code).Style(wFill, styleIf(spec.animate, collapseTransition())).Children(func() {
		noticeBanner(noticeBannerOptions{
			Key: "error-notice-" + e.Code + "-" + spec.title, Kind: design.StateDanger, Icon: remixicon.CircleAlert,
			Title: spec.title, Message: message, NoTransition: true, Details: detailsFn,
			Actions: func() {
				renderErrorFeedbackActions(owner, spec.targetNodeID, e, message)
				emitIf(spec.actions != nil, spec.actions)
			},
		})
	})
}
func diagnosticCalloutLine(text string, kind design.StateKind) {
	if text = strings.TrimSpace(text); text == "" {
		return
	}
	t, scale := design.TokensOf(), design.StateScale(kind)
	ui.Row().Style(wFill, s.Align(s.Stretch), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
		ui.Box().Style(s.Width(2), noShrink, s.Radius(t.Radius.Full), s.Background(pick(currentPreferences().HighContrast, scale.Solid, scale.Border)))
		capTxt(text, t.Color.FgPrimary, s.LineHeight(1.45), growMin0).Selectable()
	})
}
func diagnosticLogBlock(key, title, body string, onSunken bool) {
	if body = strings.TrimSpace(body); body == "" {
		return
	}
	c, t := ui.Current(), design.TokensOf()
	bg, bdr := pick(onSunken, t.Color.Surface, t.Color.Sunken), pick(c.Theme().Dark && !c.Preferences().HighContrast, t.Color.BorderSubtle, t.Color.BorderDefault)
	keyCol(key, 0, func() {
		emitIf(title != "", func() {
			rowOf(t.Space.Rel.Tight, func() {
				svgGlyph(remixicon.Code, 12, t.Color.FgTertiary)
				shellTxt(title, t.Color.FgSecondary, s.FontWeight(500), s.SingleLine(true))
			}, wFill, s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))
			cardDivider()
		})
		scrollHost, scrollSt := ui.Column().Key("err-diag-scroll-host-"+key).Style(wFill, s.MaxHeight(180)), ui.NewScrollState()
		scrollHost.Children(func() {
			sc := design.ScrollView(design.ScrollViewOptions{}).Key("err-diag-scroll-"+key).Style(wFill, s.MaxHeight(180)).TrackScroll(scrollSt).Scrollbars(false).Children(func() {
				boxOf(func() {
					txtOf(body, currentTheme().Rem(0.86), t.Color.FgPrimary, s.Font("monospace"), s.LineHeight(1.5)).Selectable()
				},
					wFill, s.Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedX))
			})
			design.RenderOverlayScrollbars(scrollHost, sc, design.OverlayScrollbarOptions{Key: "err-diag-" + key, Scroll: scrollSt, Vertical: true, HitZoneWidth: scrollbarGutter, SurfaceColor: bg})
		})
	}, s.Radius(t.Radius.Control), s.Background(bg), border1(bdr))
}
func diagnosticDetailsFold(e *core.ApiError, restDetails map[string]any) {
	t, bdr := design.TokensOf(), pick(currentTheme().Dark && !currentPreferences().HighContrast, design.TokensOf().Color.BorderSubtle, design.TokensOf().Color.BorderDefault)
	chip := func(code string) {
		boxOf(func() {
			txtOf(code, currentTheme().Rem(0.84), t.Color.FgPrimary, s.Font("monospace"), s.SingleLine(true)).Selectable()
		},
			noShrink, s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), s.Radius(t.Radius.XS), s.Background(t.Color.Sunken), border1(bdr))
	}
	labelMinW := max(float32(76), currentTheme().Rem(6.2))
	for _, key := range [2]string{"common.error.code_label", "common.error.limitations_label"} {
		labelMinW = max(labelMinW, float32(math.Ceil(float64(cachedMeasureTextWidth(tr(key), t.Type.Caption, 0, false))))+2)
	}
	metaRow := func(label string, fn func()) {
		hWrap(t.Space.Rel.Tight, func() {
			capTxt(label, t.Color.FgTertiary, s.MinWidth(labelMinW), s.SingleLine(true))
			rowOf(t.Space.Rel.Tight, fn, growMin0, s.Wrap(true))
		})
	}
	design.FoldKeyedWith("error-details-"+e.Code, tr("common.error.details"), true, true, func() {
		emitIf(e.Code != "", func() { metaRow(tr("common.error.code_label"), func() { chip(e.Code) }) })
		lims := distinctErrorLimitations(e)
		emitIf(len(lims) > 0, func() {
			metaRow(tr("common.error.limitations_label"), func() {
				for _, item := range lims {
					chip(item)
				}
			})
		})
		emitIf(len(restDetails) > 0, func() { kvview("kv-error-details", restDetails) })
	})
}
