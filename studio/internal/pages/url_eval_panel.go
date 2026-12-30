package pages

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/modelguard"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

var (
	urlEvalInspect = func(ctx context.Context, svc *core.Service, nodeID, rawURL, tokenEnv string, suites []string) (inferyard.ModelInspectResult, *core.ApiError) {
		if svc == nil {
			return inferyard.ModelInspectResult{}, core.Err("invalid_request")
		}
		return svc.InspectModelURLForNode(ctx, nodeID, rawURL, tokenEnv, suites)
	}
	urlEvalStart = func(ctx context.Context, svc *core.Service, req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
		if svc == nil {
			return core.URLEvalResult{}, core.Err("invalid_request")
		}
		return svc.StartURLEval(ctx, req)
	}
	urlEvalSuiteOrder = []string{inferyard.DefaultBundleCore, "zh-smoke", inferyard.DefaultBundleOSOps, inferyard.DefaultBundleVision, inferyard.DefaultBundlePelican}
	urlEvalFitKinds   = map[string]design.StateKind{"optimal": design.StateSuccess, "fits": design.StateInfo, "tight": design.StateWarning, "wont_fit": design.StateDanger, "unknown": design.StateNeutral}
)

type (
	urlEvalPanelState struct {
		source, tokenEnv, nodeID, variantID, note, intent string
		suiteSel                                          map[string]bool
		allowUnsafe, starting                             bool
		inspect                                           *inferyard.ModelInspectResult
		cancel                                            context.CancelFunc
	}
	urlEvalState struct {
		resolve modelResolveState
		panel   urlEvalPanelState
	}
)

func (p *urlEvalPanelState) reset(source, tokenEnv, nodeID string) {
	cancel, suites, intent := p.cancel, p.suiteSel, p.intent
	*p = urlEvalPanelState{source: source, tokenEnv: tokenEnv, nodeID: nodeID, intent: intent, suiteSel: suites}
	callIf(cancel != nil, cancel)
}
func (p *urlEvalPanelState) suiteOn(name string) bool {
	return pick(p.suiteSel == nil, name == inferyard.DefaultBundleCore, p.suiteSel[name])
}
func (p *urlEvalPanelState) setSuite(name string, on bool) {
	callIf(p.suiteSel == nil, func() { p.suiteSel = map[string]bool{inferyard.DefaultBundleCore: true} })
	if on {
		p.suiteSel[name] = true
		return
	}
	delete(p.suiteSel, name)
}
func (p *urlEvalPanelState) suites() []string {
	out := make([]string, 0, len(urlEvalSuiteOrder))
	for _, name := range urlEvalSuiteOrder {
		callIf(p.suiteOn(name), func() { out = append(out, name) })
	}
	return out
}
func (v *viewState) urlEvalSync(res *modelResolveState, panel *urlEvalPanelState, urlPtr, tokPtr *string, raw, tok, nodeID string) (string, string) {
	*urlPtr, *tokPtr = raw, tok
	trm, applied := trim(raw), false
	callIf(res.source != trm || res.tokenEnv != tok, func() { res.invalidate(trm, tok) })
	callIf(panel.source != trm || panel.tokenEnv != tok || panel.nodeID != nodeID, func() { panel.reset(trm, tok, nodeID) })
	mb := res.mailbox
	if mb == nil {
		return trm, tok
	}
	mb.mu.Lock()
	p := mb.pending
	mb.pending = nil
	mb.mu.Unlock()
	callIf(p != nil && p.reqID == res.reqID && p.source == trm && p.tokenEnv == tok, func() {
		res.resolving, res.resolved, res.errText, panel.inspect = false, p.resolved, p.errText, p.inspect
		callIf(p.inspect != nil, func() { panel.variantID = urlEvalDefaultVariant(*p.inspect) })
		applied = true
	})
	callIf(applied, v.bumpUIRev)
	return trm, tok
}
func urlEvalIsSingleFileURL(raw string) bool {
	u, err := url.Parse(trim(raw))
	if err != nil {
		return false
	}
	low := strings.ToLower(u.Path)
	return strings.HasSuffix(low, ".gguf") || strings.HasSuffix(low, ".ninfer")
}
func urlEvalErrText(err *core.ApiError) string {
	if err == nil {
		return ""
	}
	msg, cause := cmp.Or(err.Message, human(err.Code)), stringDetail(err.Details, "failure_cause")
	return pick(cause != "", dlTRf("downloads.resolve.error_with_cause", "message", msg, "cause", human(cause)), dlTRf("downloads.url_eval.inspect_failed", "message", msg))
}
func urlEvalDefaultVariant(ins inferyard.ModelInspectResult) string {
	if len(ins.Variants) == 0 {
		return ""
	}
	for _, v := range ins.Variants {
		if (ins.RecommendedVariant != "" && v.ID == ins.RecommendedVariant) || v.Recommended {
			return v.ID
		}
	}
	return ins.Variants[0].ID
}
func urlEvalSelectedVariant(ins *inferyard.ModelInspectResult, want string) (inferyard.ModelInspectVariant, bool) {
	if ins == nil || len(ins.Variants) == 0 {
		return inferyard.ModelInspectVariant{}, false
	}
	want = cmp.Or(want, urlEvalDefaultVariant(*ins))
	for _, v := range ins.Variants {
		if v.ID == want {
			return v, true
		}
	}
	return ins.Variants[0], true
}
func urlEvalFitLabel(fit string) string {
	if _, ok := urlEvalFitKinds[fit]; !ok {
		fit = "unknown"
	}
	return tr("downloads.url_eval.fit." + fit)
}
func urlEvalFitKind(fit string) design.StateKind { return urlEvalFitKinds[fit] }
func urlEvalCanonicalHost(h string) string {
	h = dlLow(h)
	return strings.TrimPrefix(pick(h == "hf.co", "huggingface.co", h), "www.")
}
func urlEvalSecurityLocked(sec modelguard.Report) bool {
	return sec.Blocked() && (!sec.CanOverride || sec.HasAdvisoryBlock())
}
func urlEvalStartable(sec modelguard.Report, allow bool) bool {
	return !sec.Blocked() || (sec.CanOverride && !sec.HasAdvisoryBlock() && allow)
}
func urlEvalSecurityBadge(sec modelguard.Report) (string, design.StateKind) {
	switch {
	case urlEvalSecurityLocked(sec):
		return tr("downloads.url_eval.security.block_locked"), design.StateDanger
	case sec.Blocked():
		return tr("downloads.url_eval.security.block_override"), design.StateDanger
	case sec.Warned():
		return tr("downloads.url_eval.security.warn"), design.StateWarning
	default:
		return tr("downloads.url_eval.security.pass"), design.StateSuccess
	}
}
func urlEvalSecuritySummary(sec modelguard.Report) string {
	switch {
	case urlEvalSecurityLocked(sec):
		return tr("downloads.url_eval.security.override_locked")
	case sec.Blocked():
		return tr("downloads.url_eval.security.override_allowed")
	case sec.Warned():
		return tr("downloads.url_eval.security.warn_hint")
	default:
		return ""
	}
}
func urlEvalReady(panel *urlEvalPanelState, trm, tok, nodeID string) (inferyard.ModelInspectResult, inferyard.ModelInspectVariant, bool) {
	if panel.inspect == nil || panel.source != trm || panel.tokenEnv != tok || panel.nodeID != nodeID {
		return inferyard.ModelInspectResult{}, inferyard.ModelInspectVariant{}, false
	}
	variant, ok := urlEvalSelectedVariant(panel.inspect, panel.variantID)
	return *panel.inspect, variant, ok
}
func urlEvalStartBlockedNote(ok bool, variant inferyard.ModelInspectVariant, sec modelguard.Report, allow bool) string {
	switch {
	case !ok:
		return tr("downloads.url_eval.need_preflight")
	case !variant.DiskOK:
		return tr("downloads.url_eval.hw_disk_low")
	case urlEvalSecurityLocked(sec):
		return tr("downloads.url_eval.security.override_locked")
	case sec.Blocked() && !allow:
		return tr("downloads.url_eval.security.need_confirm")
	default:
		return ""
	}
}
func (v *viewState) startURLResolve(res *modelResolveState, trm, tok string) {
	callIf(res.mailbox == nil, func() { res.mailbox = &modelResolveMailbox{} })
	res.invalidate(trm, tok)
	reqCtx, cancel := context.WithCancel(v.nodeContext())
	res.cancel, res.resolving = cancel, true
	reqID, mb := res.reqID, res.mailbox
	go func() {
		defer cancel()
		resolved, err := v.service.ResolveModelURL(reqCtx, trm, tok)
		msg, cause := "", ""
		callIf(err != nil, func() { msg, cause = cmp.Or(err.Message, human(err.Code)), stringDetail(err.Details, "failure_cause") })
		out := &modelResolveOutcome{reqID: reqID, source: trm, tokenEnv: tok, resolved: pick(err == nil, &resolved, (*inferyard.ModelResolve)(nil)), errText: pick(err == nil, "", pick(cause != "", dlTRf("downloads.resolve.error_with_cause", "message", msg, "cause", human(cause)), msg))}
		mb.mu.Lock()
		stale := mb.latest != reqID
		setIf(&mb.pending, !stale, out)
		mb.mu.Unlock()
		callIf(!stale && reqCtx.Err() == nil, func() { v.updateViewIfActive(ndNoop) })
	}()
}
func (v *viewState) startURLInspect(res *modelResolveState, panel *urlEvalPanelState, trm, tok, nodeID string, suites []string) {
	callIf(res.mailbox == nil, func() { res.mailbox = &modelResolveMailbox{} })
	panel.inspect, panel.note, panel.starting = nil, "", false
	res.invalidate(trm, tok)
	reqCtx, cancel := context.WithCancel(v.nodeContext())
	res.cancel, res.resolving = cancel, true
	reqID, mb, keys := res.reqID, res.mailbox, slices.Clone(suites)
	go func() {
		defer cancel()
		ins, err := urlEvalInspect(reqCtx, v.service, nodeID, trm, tok, keys)
		out := &modelResolveOutcome{reqID: reqID, source: trm, tokenEnv: tok, errText: urlEvalErrText(err)}
		if err == nil {
			resolved := ins.ToModelResolve()
			out.resolved, out.inspect = &resolved, &ins
		}
		mb.mu.Lock()
		stale := mb.latest != reqID
		setIf(&mb.pending, !stale, out)
		mb.mu.Unlock()
		callIf(!stale && reqCtx.Err() == nil, func() { v.updateViewIfActive(ndNoop) })
	}()
}
func (v *viewState) urlEvalPreflightAction(res *modelResolveState, panel *urlEvalPanelState, nodeID string, singleResolve bool, sync func(bool) (string, string)) func() {
	return v.act(func() {
		trm, tok := sync(true)
		if trm == "" || !core.IsSupportedModelURL(trm) || tokenNameError(tok) != "" || res.resolving {
			return
		}
		if v.service == nil {
			res.errText = dlTR("downloads.resolve.service_not_ready")
			return
		}
		if singleResolve && urlEvalIsSingleFileURL(trm) {
			v.startURLResolve(res, trm, tok)
			return
		}
		v.startURLInspect(res, panel, trm, tok, nodeID, panel.suites())
	})
}
func (v *viewState) urlEvalStartAction(res *modelResolveState, panel *urlEvalPanelState, nodeID, mode string, sync func(bool) (string, string)) func() {
	return v.act(func() {
		trm, tok := sync(true)
		ins, variant, ok := urlEvalReady(panel, trm, tok, nodeID)
		if !ok || v.busy || panel.starting || res.resolving || tokenNameError(tok) != "" || !core.IsSupportedModelURL(trm) || !variant.DiskOK || !urlEvalStartable(ins.Security, panel.allowUnsafe) {
			panel.note = urlEvalStartBlockedNote(ok, variant, ins.Security, panel.allowUnsafe)
			return
		}
		panel.starting, panel.note = true, ""
		req := core.URLEvalRequest{NodeID: nodeID, SourceURL: trm, Variant: variant.ID, Mode: mode, Suites: panel.suites(), TokenEnv: tok, AllowUnsafeModel: panel.allowUnsafe}
		reqCtx, cancel := context.WithCancel(v.nodeContext())
		p := panel
		panel.cancel = cancel
		go func() {
			defer cancel()
			out, err := urlEvalStart(reqCtx, v.service, req)
			v.updateViewIfActive(func() {
				p.starting, p.cancel = false, nil
				if err != nil {
					p.note = urlEvalErrText(err)
					return
				}
				p.note = dlTRf("downloads.url_eval.started", "mode", tr("downloads.url_eval.mode."+mode), "task", cmp.Or(out.DownloadTask.TaskId, out.SelectedVariant.Filename))
			})
		}()
	})
}
func (v *viewState) urlEvalSuitesPicker(panel *urlEvalPanelState) {
	t := design.TokensOf()
	ui.Field(tr("downloads.url_eval.suites_label"), func() {
		hWrap(t.Space.Rel.Tight, func() {
			for _, name := range urlEvalSuiteOrder {
				name := name
				cbSig := ui.NewSignal(panel.suiteOn(name))
				ui.Watch(cbSig.Get, func(next, _ bool) {
					emitIf(panel.suiteOn(name) != next, func() { panel.setSuite(name, next); v.notify() })
				})
				tile := ui.Row().Key("url-eval-suite-"+name).Style(style.Padding(t.Space.Inset.MicroY, t.Space.Inset.ControlCompact), style.Radius(t.Radius.Control),
					style.Background(pick(panel.suiteOn(name), t.Color.AccentSubtleBg, t.Color.Surface)), border1(pick(panel.suiteOn(name), t.Color.Accent, t.Color.BorderSubtle)))
				tile.OnClick(v.withNotify(func() { next := !panel.suiteOn(name); panel.setSuite(name, next); cbSig.Set(next) })).Children(func() { design.Checkbox(cbSig, name) })
			}
		})
	})
}
func (v *viewState) renderURLEvalResolved(r *inferyard.ModelResolve) {
	t := design.TokensOf()
	cpPin, pT, cT, rvT, fT := v.act(func() { v.copyDownloadText(tr("downloads.copy_subject.pinned_url"), r.PinnedURL) }), trf("downloads.models.resolved_pinned_url", "url", r.PinnedURL), tr("downloads.models.copy_pinned_url"), trf("downloads.models.resolved_revision", "revision", r.Revision), trf("downloads.models.resolved_file", "filename", r.Filename, "size", catalogHumanSize(derefOr(r.Bytes)))
	hR := dlDo(func() { secondaryCaption(pT).Style(dlGrow, dlMin0).Selectable() }, func() { outlineIconButton(remixicon.Copy, cT).Style(dlNoSh).OnClick(cpPin) })
	insetColumn("custom-model-resolved-inset", dlDo(func() { ui.Text(rvT).Selectable().Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum")) }, func() { captionNum(fT) }, func() { hRow(t.Space.Rel.Atomic, hR) }))
}
func (v *viewState) renderURLEvalPreflight(panel *urlEvalPanelState, res *modelResolveState, nodeID string, sync func(bool) (string, string), extraDis, showActions bool) {
	t, c, g := design.TokensOf(), design.TokensOf().Color, design.TokensOf().Space.Rel
	ins := *panel.inspect
	sec := ins.Security
	callIf(panel.variantID == "", func() { panel.variantID = urlEvalDefaultVariant(ins) })
	variant, hasVariant := urlEvalSelectedVariant(&ins, panel.variantID)
	callIf(hasVariant, func() { panel.variantID = variant.ID })
	locked := urlEvalSecurityLocked(sec)
	mode := urlEvalNormalizeIntent(panel.intent)
	panel.intent = mode
	dis := v.busy || panel.starting || extraDis || !hasVariant || !variant.DiskOK || !urlEvalStartable(sec, panel.allowUnsafe)
	secLbl, secKind := urlEvalSecurityBadge(sec)
	rev, pinnedURL := trim(ins.Revision), trim(cmp.Or(variant.PinnedURL, ins.PinnedURL))
	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, g.Tight, func() {
		hRow(g.Tight, func() {
			hWrapCenter(g.Tight, func() {
				smBadge(secLbl, secKind, badgeSoft)
				emitIf(hasVariant && !locked && len(ins.Variants) <= 1, func() {
					secondaryCaption(cmp.Or(variant.Filename, ins.Filename)+" · "+catalogHumanSize(variant.Bytes)).Style(dlMin0, style.FontFeatures("tnum"))
				})
			}).Style(dlGrow, dlMin0)
			emitIf(rev != "" || pinnedURL != "", func() {
				cpURL := v.act(func() { v.copyDownloadText(tr("downloads.copy_subject.pinned_url"), pinnedURL) })
				ui.Row().Style(dlNoSh, style.Align(style.Center), style.Gap(g.Atomic)).Children(dlDo(
					func() {
						emitIf(rev != "", func() {
							ui.Text(rev[:min(8, len(rev))]).Selectable().Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(c.FgTertiary))
						})
					},
					func() {
						emitIf(pinnedURL != "", func() { cardGhostIconButton(remixicon.Copy, tr("downloads.models.copy_pinned_url")).OnClick(cpURL) })
					},
				))
			})
		}).Style(style.Align(style.Center))
		callIf(urlEvalSecuritySummary(sec) != "", func() { mutedCaption(urlEvalSecuritySummary(sec)) })
		callIf(len(sec.Findings) > 0, func() {
			vStack(g.Atomic, func() {
				for _, f := range sec.Findings[:min(3, len(sec.Findings))] {
					kind := pick(f.Severity == modelguard.VerdictBlock, design.StateDanger, pick(f.Severity == modelguard.VerdictWarn, design.StateWarning, design.StateNeutral))
					hRow(g.Tight, func() {
						colorDot(6, stateCol(kind))
						bodyTxt(securityFindingSummaryText(f), c.FgSecondary, dlGrow, dlMin0)
					}).Style(style.Align(style.Center))
				}
			})
		})
		emitIf(sec.Blocked() && !locked, func() {
			design.Checkbox(bindSignal(&panel.allowUnsafe, true), tr("downloads.url_eval.security.override_checkbox"))
		})
		emitIf(!locked, func() {
			emitIf(showActions, func() {
				segmentedControl(tr("downloads.url_eval.mode_label"), &panel.intent, urlEvalModeOptions())
			})
			emitIf(len(ins.Variants) > 1, func() {
				opts := make([]design.NativeSelectOption[string], 0, len(ins.Variants))
				for _, vr := range ins.Variants {
					opts = append(opts, design.NativeSelectOption[string]{Value: vr.ID, Label: cmp.Or(vr.Label, vr.Filename, vr.ID) + " · " + catalogHumanSize(vr.Bytes) + " · " + urlEvalFitLabel(vr.Fit)})
				}
				selectField(tr("downloads.url_eval.variant_label"), "", &panel.variantID, opts)
			})
			emitIf(hasVariant, func() {
				eng := trim(cmp.Or(ins.Engine.Family, variant.EngineFamily) + " " + ins.Engine.Version)
				hWrapCenter(g.Tight, func() {
					emitIf(eng != "", func() { captionNum(trf("downloads.url_eval.engine_line", "engine", eng)) })
					emitIf(ins.Engine.ManualOnly, func() { capTxt(tr("downloads.url_eval.engine_manual"), stateCol(design.StateWarning)) })
					emitIf(eng != "" && variant.EstimatedMemBytes > 0, func() { mutedCaption("·") })
					emitIf(variant.EstimatedMemBytes > 0, func() {
						captionNum(trf("downloads.url_eval.hw_fit_memory", "memory", catalogHumanSize(variant.EstimatedMemBytes)))
					})
					ui.Row().Style(dlNoSh, style.Align(style.Center), style.Gap(g.Tight)).Children(func() {
						smBadge(urlEvalFitLabel(variant.Fit), urlEvalFitKind(variant.Fit), badgeSoft)
						smBadge(pick(variant.DiskOK, tr("downloads.url_eval.hw_disk_ok"), tr("downloads.url_eval.hw_disk_low")), pick(variant.DiskOK, design.StateSuccess, design.StateDanger), badgeSoft)
					})
				})
			})
			emitIf(mode == urlEvalIntentEval, func() { v.urlEvalSuitesPicker(panel) })
		})
		emitIf(showActions, func() {
			cardDivider()
			priIcon := pick(mode == urlEvalIntentRun, remixicon.Play, remixicon.Gauge)
			dialogActionsRow(dlDo(func() {
				outlineButton(tr("downloads.url_eval.action.download_only")).Disabled(dis).OnClick(v.urlEvalStartAction(res, panel, nodeID, "download", sync))
			}, func() {
				leadingIconButton(design.ButtonPrimary, priIcon, urlEvalPrimaryModeLabel(mode)).Disabled(dis).OnClick(v.urlEvalStartAction(res, panel, nodeID, mode, sync))
			}))
		})
		emitIf(panel.starting, func() {
			hCenter(g.Tight, func() {
				design.DotLoader(dots.PatternOrbit, 12, t.Color.Active.Solid, "")
				mutedCaption(tr("downloads.url_eval.starting"))
			})
		})
		dlCapIf(panel.note != "", panel.note, pick(locked, design.StateScale(design.StateDanger).Fg, c.FgSecondary))
	})
}
func (v *viewState) renderURLEvalResult(key string, res *modelResolveState, panel *urlEvalPanelState, nodeID string, sync func(bool) (string, string), extraDis, showActions bool) {
	t := design.TokensOf()
	ndCol(key, t.Space.Rel.Tight, dlDo(func() {
		callIf(res.resolving, func() {
			hCenter(t.Space.Rel.Tight, func() {
				design.DotLoader(dots.PatternOrbit, 12, t.Color.Active.Solid, "")
				mutedCaption(tr("downloads.models.resolving"))
			})
		})
	}, func() {
		dlCapIf(!res.resolving && res.errText != "", res.errText, design.StateScale(design.StateDanger).Fg)
	}, func() {
		callIf(!res.resolving && res.errText == "" && panel.inspect == nil && res.resolved != nil && (res.resolved.Revision != "" || res.resolved.PinnedURL != ""), func() { v.renderURLEvalResolved(res.resolved) })
	}, func() {
		callIf(panel.inspect != nil && !res.resolving, func() { v.renderURLEvalPreflight(panel, res, nodeID, sync, extraDis, showActions) })
	}), sizeHeightTransition())
}
func (v *viewState) renderLocalURLEvalFold(key, title string, st *downloadsUIState) {
	callIf(st.customModelResolve == nil, func() { st.customModelResolve = &modelResolveState{} })
	callIf(st.customModelResolve.mailbox == nil, func() { st.customModelResolve.mailbox = &modelResolveMailbox{} })
	res, panel := st.customModelResolve, &st.urlEval
	urlSig, tokSig := bindSignal(&st.customModelURL, false), bindSignal(&v.tokenEnv, false)
	syncIn := func(peek bool) (string, string) {
		return v.urlEvalSync(res, panel, &st.customModelURL, &v.tokenEnv, pick(peek, urlSig.Peek(), urlSig.Get()), pick(peek, tokSig.Peek(), tokSig.Get()), "")
	}
	urlEvalCard(key, title, func() {
		submit := v.act(func() {
			trm, tok := syncIn(true)
			if panel.inspect != nil {
				return
			}
			in := localCustomModelDownloadIntent(cmp.Or(pick(res.resolved != nil, derefOr(res.resolved).PinnedURL, ""), trm), tok, res.resolved)
			callIf(!v.busy && trm != "" && customModelURLError(trm) == "" && tokenNameError(tok) == "", func() { v.requestModelDownload(in) })
		})
		monoFieldWithSubmit(tr("downloads.models.custom_url_label"), tr("downloads.models.custom_url_desc"), "", customModelURLError(st.customModelURL), &st.customModelURL, submit)
		aL, aD := tr("downloads.models.token_env_label"), tr("downloads.models.token_env_desc")
		design.FoldKeyed("downloads-custom-model-auth", tr("downloads.models.auth_fold"), func() { monoFieldWithSubmit(aL, aD, "", tokenNameError(v.tokenEnv), &v.tokenEnv, submit) })
		ui.Dynamic(func() {
			trm, tok := syncIn(false)
			tokOK := tokenNameError(tok) == ""
			resD, dlD := v.busy || res.resolving || trm == "" || !core.IsSupportedModelURL(trm) || !tokOK, v.busy || trm == "" || customModelURLError(trm) != "" || !tokOK
			rL, dL, dA := tr("downloads.models.resolve_url"), tr("common.action.download_model"), tr("downloads.models.download_custom_label")
			dialogActionsRow(dlDo(func() {
				outlineButton(rL).Disabled(resD).OnClick(v.urlEvalPreflightAction(res, panel, "", true, syncIn))
			}, func() {
				emitIf(urlEvalIsSingleFileURL(trm) && panel.inspect == nil, func() {
					outlineButton(tr("downloads.url_eval.preflight_action")).Disabled(resD).OnClick(v.urlEvalPreflightAction(res, panel, "", false, syncIn))
				})
			}, func() { dlActBtn(panel.inspect == nil, primaryButton, dL, dA, dlD, submit) }))
		})
		ui.DynamicOn(func() bool {
			syncIn(false)
			return res.resolving || res.errText != "" || res.resolved != nil || panel.inspect != nil || panel.starting || panel.note != ""
		}, func(show bool) {
			dlRev("custom-model-resolution-reveal", show, func() {
				ui.Dynamic(func() {
					syncIn(false)
					v.renderURLEvalResult("custom-model-resolution-body", res, panel, "", syncIn, false, true)
				})
			})
		})
	})
}
func (v *viewState) renderRemoteURLEvalFold(node core.NodeSnapshot) {
	name, nd := v.nodeName(node), &v.nodes
	es := &nd.remoteURLEval
	callIf(es.resolve.mailbox == nil, func() { es.resolve.mailbox = &modelResolveMailbox{} })
	res, panel, nid := &es.resolve, &es.panel, node.Record.NodeID
	urlSig := bindSignal(&nd.remoteCustomURL, false)
	syncIn := func(peek bool) (string, string) {
		return v.urlEvalSync(res, panel, &nd.remoteCustomURL, &panel.tokenEnv, pick(peek, urlSig.Peek(), urlSig.Get()), panel.tokenEnv, nid)
	}
	urlEvalCard("remote-custom-model-url-"+nid, trf("nodes.lib.custom_url_fold", "node", name), func() {
		ui.Dynamic(func() {
			trm, tok := syncIn(false)
			req, valid := remoteCustomModelRequest(trm, nd.remoteModelSource)
			can := node.Online && !v.busy && valid && !remoteDownloadInFlight(node, req.Title, req.SourceURL)
			bL, uL, uErr, clr := trf("nodes.lib.custom_url_submit", "node", name), tr("nodes.lib.custom_url_label"), pick(trm != "" && !valid, tr("nodes.lib.model_url_invalid"), ""), func() { setIf(&nd.remoteCustomURL, nd.remoteCustomURL == trm, "") }
			submit := v.act(func() {
				callIf(can && panel.inspect == nil, func() { v.requestModelDownload(remoteCustomModelDownloadIntent(node, req, clr)) })
			})
			monoFieldWithSubmit(uL, "", "", uErr, &nd.remoteCustomURL, submit)
			resD := v.busy || res.resolving || trm == "" || !valid || !node.Online || tokenNameError(tok) != ""
			dialogActionsRow(dlDo(func() {
				outlineButton(tr("downloads.url_eval.preflight_action")).Disabled(resD).OnClick(v.urlEvalPreflightAction(res, panel, nid, false, syncIn))
			}, func() { emitIf(panel.inspect == nil, func() { ndBtn(primaryButton, bL, !can, submit) }) }))
		})
		ui.DynamicOn(func() bool {
			syncIn(false)
			return res.resolving || res.errText != "" || res.resolved != nil || panel.inspect != nil || panel.starting || panel.note != ""
		}, func(show bool) {
			dlRev("remote-model-resolution-reveal-"+nid, show, func() {
				ui.Dynamic(func() {
					syncIn(false)
					v.renderURLEvalResult("remote-model-resolution-body-"+nid, res, panel, nid, syncIn, !node.Online, true)
				})
			})
		})
	})
}
