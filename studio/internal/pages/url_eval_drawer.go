package pages

import (
	"cmp"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/preflight"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	urlEvalIntentRun  = "run"
	urlEvalIntentEval = "eval"
)

type urlEvalDrawerState struct {
	open bool
	mode string
}

func urlEvalNormalizeIntent(mode string) string {
	return pick(mode == urlEvalIntentRun, urlEvalIntentRun, urlEvalIntentEval)
}

func (s *viewState) openURLEvalDrawer(mode string) {
	st, norm := s.ensureDownloadsUI(), urlEvalNormalizeIntent(mode)
	st.modelDrawerOpen, st.engineDrawerOpen = false, false
	st.urlEvalDrawer.open, st.urlEvalDrawer.mode = true, norm
	if s.remoteView() {
		s.nodes.remoteURLEval.panel.intent = norm
		return
	}
	st.urlEval.intent = norm
}

func (s *viewState) headerURLEvalActionButton(mode string, primary, compact bool, icon func() *ui.SVG, disabled bool, disabledTip string) {
	lbl := tr(pick(mode == urlEvalIntentRun, "downloads.url_eval.entry.run", "downloads.url_eval.entry.eval"))
	mk := func() ui.Element {
		if compact {
			return headerPlainIconButton(icon, lbl).Disabled(disabled)
		}
		if primary {
			return headerPrimaryCTAButton(icon, lbl, "").Disabled(disabled)
		}
		return leadingIconButton(design.ButtonOutline, icon, lbl).Style(style.AlignSelf(style.Center)).Disabled(disabled)
	}
	design.WithDisabledTooltip(pick(disabled, disabledTip, ""), mk).Key("header-url-eval-" + mode).OnClick(s.withNotify(func() {
		emitIf(!disabled, func() { s.openURLEvalDrawer(mode) })
	}))
}

func (s *viewState) headerURLEvalCompact() bool {
	return compactForWidth(max(float32(320), s.shellContentAreaWidth()), 560)
}

func (s *viewState) headerBenchURLEvalButton() {
	isRemote, node := s.remoteView(), s.activeNode()
	dis := s.busy || (isRemote && !node.Online)
	s.headerURLEvalActionButton(urlEvalIntentEval, false, s.headerURLEvalCompact(), remixicon.Gauge, dis, tr("nodes.lib.offline_strip"))
}

func (s *viewState) headerBenchNewButton(label string) ui.Element {
	if compactForWidth(max(float32(320), s.shellContentAreaWidth()), 480) {
		return primaryIconButton(remixicon.Plus, label)
	}
	return headerPrimaryCTAButton(remixicon.Plus, label, "")
}

func (s *viewState) modelsPageHeader() pageHeaderSpec {
	isRemote, node, reg := s.remoteView(), s.activeNode(), s.activeRegistry()
	dis, compact := s.busy || (isRemote && !node.Online), s.headerURLEvalCompact()
	tip := tr("nodes.lib.offline_strip")
	if isRemote {
		return pageHeaderSpec{
			title:  tr("nav.models"),
			badges: s.remoteNodeHeaderBadges(node),
			actions: func() {
				checking := s.nodeChecking(node.Record.NodeID)
				headerRefreshIconButton(tr("nodes.lib.rescan"), checking).Disabled(checking || s.busy).OnClick(s.withNotify(func() { s.probeNodes(node.Record.NodeID, true) }))
				headerPlainIconButton(remixicon.Eye, tr("nodes.action.config")).OnClick(s.withNotify(func() { s.openNodeConfig(node.Record.NodeID) }))
				headerActionDivider()
				s.headerURLEvalActionButton(urlEvalIntentRun, true, compact, remixicon.Play, dis, tip)
			},
		}
	}
	return pageHeaderSpec{
		title: tr("nav.models"),
		actions: func() {
			headerRefreshIconButton(tr("models.action.rescan"), reg.Refreshing || s.refreshing).Disabled(s.busy || reg.Refreshing || s.refreshing).OnClick(s.withNotify(s.refreshAssetsAction))
			headerActionDivider()
			s.headerURLEvalActionButton(urlEvalIntentRun, true, compact, remixicon.Play, dis, "")
		},
	}
}

func urlEvalModeOptions() []design.NativeSelectOption[string] {
	return []design.NativeSelectOption[string]{
		{Value: urlEvalIntentRun, Label: tr("downloads.url_eval.mode_tab.run")},
		{Value: urlEvalIntentEval, Label: tr("downloads.url_eval.mode_tab.eval")},
	}
}

func (v *viewState) urlEvalDrawerRefs() (*modelResolveState, *urlEvalPanelState, *string, string, bool) {
	st := v.ensureDownloadsUI()
	if v.remoteView() {
		node := v.activeNode()
		es := &v.nodes.remoteURLEval
		callIf(es.resolve.mailbox == nil, func() { es.resolve.mailbox = &modelResolveMailbox{} })
		return &es.resolve, &es.panel, &v.nodes.remoteCustomURL, node.Record.NodeID, !node.Online
	}
	callIf(st.customModelResolve == nil, func() { st.customModelResolve = &modelResolveState{} })
	callIf(st.customModelResolve.mailbox == nil, func() { st.customModelResolve.mailbox = &modelResolveMailbox{} })
	return st.customModelResolve, &st.urlEval, &st.customModelURL, "", false
}

func (v *viewState) renderURLEvalDrawer() {
	st := v.ensureDownloadsUI()
	st.urlEvalDrawer.mode = urlEvalNormalizeIntent(st.urlEvalDrawer.mode)
	mode := st.urlEvalDrawer.mode
	isRemote, node := v.remoteView(), v.activeNode()
	title := tr(pick(mode == urlEvalIntentRun, "downloads.url_eval.drawer.title_run", "downloads.url_eval.drawer.title_eval"))
	subtitle := tr(pick(mode == urlEvalIntentRun, "downloads.url_eval.drawer.subtitle_run", "downloads.url_eval.drawer.subtitle_eval"))
	if isRemote {
		subtitle = trf(pick(mode == urlEvalIntentRun, "downloads.url_eval.drawer.subtitle_run_remote", "downloads.url_eval.drawer.subtitle_eval_remote"), "node", v.nodeName(node))
	}
	res, panel, urlPtr, nid, offline := v.urlEvalDrawerRefs()
	panel.intent = mode
	urlSig := bindSignal(urlPtr, false)
	tokPtr := pick(isRemote, &panel.tokenEnv, &v.tokenEnv)
	tokSig := bindSignal(tokPtr, false)
	syncIn := func(peek bool) (string, string) {
		raw := pick(peek, urlSig.Peek(), urlSig.Get())
		tok := pick(peek, tokSig.Peek(), tokSig.Get())
		return v.urlEvalSync(res, panel, urlPtr, tokPtr, raw, tok, nid)
	}
	modeSig := bindSignal(&st.urlEvalDrawer.mode, true)
	footer := func() {
		ui.Dynamic(func() {
			trm, tok := syncIn(false)
			curMode := urlEvalNormalizeIntent(modeSig.Get())
			panel.intent = curMode
			ins, variant, ok := urlEvalReady(panel, trm, tok, nid)
			callIf(ok && panel.variantID == "", func() { panel.variantID = variant.ID })
			panel.syncMemoryOverrideKey(nid, curMode)
			verdict := pick(ok, func() preflight.Verdict { return v.evaluateURLEvalVerdict(nid, ins, variant, curMode, panel.allowUnsafe, panel.allowMemoryOverride) }, func() preflight.Verdict { return preflight.Verdict{} })()
			downloadDis := v.busy || panel.starting || res.resolving || offline || !ok || !variant.DiskOK || !urlEvalStartable(ins.Security, panel.allowUnsafe)
			primaryDis := downloadDis || verdict.Blocked()
			priIcon := pick(curMode == urlEvalIntentRun, remixicon.Play, remixicon.Gauge)
			priLbl := tr(pick(curMode == urlEvalIntentRun, "downloads.url_eval.action.one_click_run", "downloads.url_eval.action.one_click_eval"))
			hRow(design.TokensOf().Space.Rel.Tight, func() {
				outlineButton(tr("common.cancel")).OnClick(v.withNotify(func() { st.urlEvalDrawer.open = false }))
				ui.Box().Style(dlGrow)
				outlineButton(tr("downloads.url_eval.action.download_only")).Disabled(downloadDis).OnClick(v.urlEvalStartAction(res, panel, nid, "download", syncIn))
				leadingIconButton(design.ButtonPrimary, priIcon, priLbl).Disabled(primaryDis).OnClick(v.urlEvalStartAction(res, panel, nid, curMode, syncIn))
			}).Style(style.Align(style.Center))
		})
	}
	drawer(&st.urlEvalDrawer.open, drawerOptions{
		Key: "url-eval-drawer", Label: title, Title: title, Subtitle: subtitle,
		ScrollKey: "url-eval-drawer-scroll", Width: 560, Footer: footer,
	}, func(ui.Element) {
		t := design.TokensOf()
		vStack(t.Space.Rel.Group, func() {
			ui.Field(tr("downloads.url_eval.mode_label"), func() {
				segmentedControlWith(tr("downloads.url_eval.mode_label"), modeSig, urlEvalModeOptions())
			})
			inspectSubmit := v.urlEvalPreflightAction(res, panel, nid, false, syncIn)
			urlErrFn := func(raw string) string {
				if isRemote {
					if trim(raw) == "" {
						return ""
					}
					if _, valid := remoteCustomModelRequest(trim(raw), v.nodes.remoteModelSource); !valid {
						return tr("nodes.lib.model_url_invalid")
					}
					return ""
				}
				return customModelURLError(raw)
			}
			reactiveMonoFieldWithSubmit(tr("downloads.models.custom_url_label"), tr("downloads.models.custom_url_desc"), "", urlPtr, urlSig, urlErrFn, inspectSubmit)
			emitIf(!isRemote, func() {
				aL, aD := tr("downloads.models.token_env_label"), tr("downloads.models.token_env_desc")
				design.FoldKeyed("url-eval-drawer-auth", tr("downloads.models.auth_fold"), func() {
					reactiveMonoFieldWithSubmit(aL, aD, "", &v.tokenEnv, tokSig, tokenNameError, inspectSubmit)
				})
			})
			ui.Dynamic(func() {
				trm, tok := syncIn(false)
				validURL := core.IsSupportedModelURL(trm)
				if isRemote {
					_, validURL = remoteCustomModelRequest(trm, v.nodes.remoteModelSource)
				}
				resD := v.busy || res.resolving || offline || trm == "" || !validURL || tokenNameError(tok) != ""
				btnLbl := tr(pick(panel.inspect != nil, "downloads.url_eval.recheck_action", "downloads.url_eval.preflight_action"))
				btnFn := pick(panel.inspect != nil, outlineButton, primaryButton)
				dialogActionsRow(func() { btnFn(btnLbl).Disabled(resD).OnClick(inspectSubmit) })
			})
			ui.Dynamic(func() {
				syncIn(false)
				panel.intent = urlEvalNormalizeIntent(modeSig.Get())
				show := res.resolving || res.errText != "" || panel.inspect != nil || panel.starting || panel.note != ""
				emitIf(show, func() {
					v.renderURLEvalResult("url-eval-drawer-result", res, panel, nid, syncIn, offline, false)
				})
			})
			v.renderURLEvalJobsCard(cmp.Or(nid, core.LocalNodeID), true)
		})
	})
}

func reactiveMonoFieldWithSubmit(label, description, placeholder string, value *string, sig *ui.Signal[string], errFn func(string) string, onSubmit func()) ui.Element {
	t := design.TokensOf()
	var msgEl ui.Element
	var applyA11y func(string)
	field := ui.Field(label, func() {
		vStack(t.Space.Rel.Atomic, func() {
			studioTextBox(value, design.TextBoxOptions{Placeholder: placeholder, OnSubmit: onSubmit}).Style(wFill)
			ui.Dynamic(func() {
				errMsg := errFn(sig.Get())
				msgEl = stableFieldMessageSlot(description, errMsg)
				if applyA11y != nil {
					applyA11y(errMsg)
				}
			})
		})
	})
	applyA11y = func(errMsg string) {
		field.Invalid(errMsg != "")
		if errMsg != "" {
			emitIf(msgEl.Valid(), func() { field.ErrorMessage(msgEl) })
		} else if description != "" && msgEl.Valid() {
			field.DescribedBy(msgEl)
		}
	}
	field.Style(sizeHeightTransition())
	applyA11y(errFn(sig.Peek()))
	return field.Element
}

func urlEvalCard(key, title string, body func()) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Column().Style(dlFill, style.Padding(t.Space.Inset.NestedY, t.Card.PaddingX)), design.MaterialCard).Children(func() {
		design.FoldKeyedWith(key, title, false, false, func() {
			vStack(t.Space.Rel.Tight, func() {
				cardDivider()
				body()
			}).Style(style.Padding(0, t.Space.Inset.ControlY, 0, 0))
		})
	})
}

func urlEvalPrimaryModeLabel(intent string) string {
	return tr(pick(cmp.Or(intent, urlEvalIntentEval) == urlEvalIntentRun, "downloads.url_eval.action.one_click_run", "downloads.url_eval.action.one_click_eval"))
}
