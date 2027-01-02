package pages

import (
	"cmp"
	"math"
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

var (
	chatSamplingPresets = [3]struct {
		id, key string
		temp, p float64
	}{{"precise", "chat.params.preset.precise", 0.2, 0.85}, {"balanced", "chat.params.preset.balanced", 0.7, 0.9}, {"creative", "chat.params.preset.creative", 1.0, 0.95}}
	chatStarterKeys = [4][3]string{
		{"chat.starter.summary_title", "chat.starter.summary_prompt", "chat.starter.tag.everyday"},
		{"chat.starter.table_title", "chat.starter.table_prompt", "chat.starter.tag.everyday"},
		{"chat.starter.code_title", "chat.starter.code_prompt", "chat.starter.tag.capability"},
		{"chat.starter.json_title", "chat.starter.json_prompt", "chat.starter.tag.capability"},
	}
)

func (v *viewState) chatWide3Col() bool {
	return safeCurrentContext() != nil && v.shellContentAreaWidth() >= 1280
}

func (v *viewState) chatView() {
	if !v.chatWide3Col() {
		v.chatMessagesStage()
		v.chatComposer()
		return
	}
	t, clr, in, rel := swpTok()
	showHist, showParams := !v.chat.wideHistoryCollapsed, !v.chat.wideParamsCollapsed
	dividerV := func() { ui.Box().Style(s.Width(1), s.Height(s.Fill), swpNoShr, s.Background(clr.BorderSubtle)) }
	ui.Row().Key("chat-wide-shell").Style(s.Grow(1), s.MinHeight(0), s.Height(s.Fill), s.Align(s.Stretch), swpWFill, s.Justify(s.Center)).Children(func() {
		ui.Row().Key("chat-wide-canvas").Style(s.Grow(1), s.MinHeight(0), s.Height(s.Fill), s.Align(s.Stretch), swpWFill, s.MaxWidth(layoutMaxSplitInspector), s.MinWidth(0)).Children(func() {
			if showHist {
				ui.Column().Key("chat-wide-history-rail").Style(s.Width(268), s.Height(s.Fill), s.MinHeight(0), swpNoShr, s.Padding(in.NestedX, in.NestedX), s.Gap(rel.Tight), s.Overflow(s.Clip)).Children(func() {
					hRow(rel.Tight, func() {
						heading(tr("chat.history.title"), 3).Style(swpGrow0)
					}).Style(swpWFill, s.MinHeight(t.Control.XS))
					v.renderChatHistoryContent(true)
				})
				dividerV()
			}
			ui.Column().Key("chat-wide-center").Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Height(s.Fill)).Children(func() {
				v.chatMessagesStage()
				v.chatComposer()
			})
			if showParams {
				dividerV()
				ui.Column().Key("chat-wide-params-rail").Style(s.Width(320), s.Height(s.Fill), s.MinHeight(0), swpNoShr, s.Padding(in.NestedX, in.NestedX), s.Gap(rel.Tight), s.Overflow(s.Clip)).Children(func() {
					sess := v.activeChatSession()
					hRow(rel.Tight, func() {
						heading(tr("chat.params.title"), 3).Style(swpGrow0)
						emitIf(sess != nil, func() {
							onRst := v.withNotify(func() { sess.Params = core.DefaultChatParams(); v.chatSyncParamInputs(); v.chatSaveParams() })
							sizedButton(design.ButtonGhost, design.SizeSM, tr("chat.params.reset")).Key("chat-wide-params-reset").Style(swpNoShr).OnClick(onRst)
						})
					}).Style(swpWFill, s.MinHeight(t.Control.XS))
					ui.ScrollView().Key("chat-wide-params-scroll").Style(s.Grow(1), s.MinHeight(0), swpWFill).Children(func() {
						withContainerWidthHint(320-in.NestedX*2, func() {
							v.renderChatParamsBody()
						})
					})
				})
			}
		})
	})
}

func (v *viewState) renderChatDrawers() {
	if v.chatWide3Col() {
		return
	}
	v.chatHistoryDrawer()
	v.chatParamsDrawer()
}

func (v *viewState) chatOpenParams() func() {
	return v.withNotify(func() {
		if v.chatWide3Col() {
			v.chat.wideParamsCollapsed = !v.chat.wideParamsCollapsed
			if !v.chat.wideParamsCollapsed {
				v.chatSyncParamInputs()
			}
			return
		}
		next := !v.chat.paramsOpen
		v.chat.historyOpen = false
		if next {
			v.chatSyncParamInputs()
		}
		v.chat.paramsOpen = next
	})
}

func (v *viewState) renderChatEmptyReady(target *chatTarget) {
	t, clr, _, rel := swpTok()
	if target == nil {
		isRemote, hasModels := v.remoteView(), len(v.activeRegistry().Models) > 0
		title := tr(pick(isRemote, pick(hasModels, "chat.empty.remote_no_running_title", "chat.empty.remote_no_model_title"), pick(hasModels, "chat.empty.no_running_title", "chat.empty.no_model_title")))
		desc := tr(pick(isRemote, pick(hasModels, "chat.empty.remote_no_running_desc", "chat.empty.remote_no_model_desc"), pick(hasModels, "chat.empty.no_running_desc", "chat.empty.no_model_desc")))
		startLbl := tr(pick(isRemote, "common.action.start_model", "chat.empty.action_start"))
		ui.Column().Key("chat-empty-no-target").Style(fillMin0, s.Padding(t.Space.Scale.S12, 0, 0, 0)).Children(func() {
			emptyGuideCard(emptyGuideOptions{
				Icon: remixicon.MessageSquare, Title: title, Description: desc, Surface: emptyCard,
				Action: func() {
					hWrapCenter(rel.Tight, func() {
						if hasModels {
							primaryButton(startLbl).OnClick(v.withNotify(func() { v.navigateTo("services", ""); v.openServiceParamsDrawerForNew() }))
							outlineButton(tr("chat.empty.action_browse")).OnClick(v.withNotify(func() { v.markModelsTabManual(modelsTabRecommended); v.navigateTo("models", "") }))
						} else {
							primaryButton(tr("chat.empty.action_browse")).OnClick(v.withNotify(func() { v.markModelsTabManual(modelsTabRecommended); v.navigateTo("models", "") }))
							outlineButton(tr("models.catalog.browse_all")).OnClick(v.withNotify(func() { v.browseModels("all", "") }))
						}
					})
				},
			})
		})
		return
	}
	dis, host := !target.ready() || v.chatIsStreaming(), ui.Column().Key("chat-empty-ready").Style(fillMin0, s.Gap(rel.Chapter), s.Padding(t.Space.Scale.S12, 0, 0, 0))
	cols, cSt := gridColumnsForWidth(containerWidth(host, 0), 240, rel.Group, 2), s.Of(fillMin0, s.Gap(rel.Tight), s.Padding(t.Card.PaddingY, t.Card.PaddingX), s.Radius(t.Radius.Surface), s.Background(clr.Surface), border1(clr.BorderSubtle), styleIf(!dis, s.Hover(s.Background(clr.SurfaceHover), s.BorderColor(clr.Accent.Alpha(0.45))), s.Pressed(s.Background(clr.SurfacePressed), s.BorderColor(clr.Accent)), design.ButtonTransition(false)))
	host.Children(func() {
		hT, mT := trf(pick(target.ready(), "chat.empty.ready_heading", "chat.empty.pending_heading"), "model", target.ModelName), trf("chat.empty.ready_meta", "engine", target.EngineName, "ctx", chatFormatK(target.ContextLength))
		vStack(rel.Tight, swpDo(func() { swpTxt(hT, t.Type.PageTitle, 600, clr.FgPrimary, false, swpMin0) }, func() { bodyTxt(mT, clr.FgSecondary, s.FontFeatures("tnum"), swpMin0) }))
		gridCols(cols, rel.Group).Children(func() {
			for i, item := range chatStarterKeys {
				title, prompt, tag, titleEl := tr(item[0]), tr(item[1]), tr(item[2]), ui.Element{}
				tagKind := pick(item[2] == "chat.starter.tag.everyday", design.StateInfo, design.StateActive)
				card := ui.Column().Key(swpFmt("chat-starter-%d", i)).Style(cSt).Role(ui.RoleButton).Focusable().Disabled(dis).Label(title)
				emitIf(!dis, func() { card.OnClick(v.withNotify(func() { v.chatSendPrompt(prompt) })) })
				card.Children(swpDo(
					func() {
						hWrapCenter(rel.Tight, func() {
							titleEl = capTxt(title, clr.FgPrimary, s.FontWeight(600), swpGrow0, s.MaxLines(2))
							capTxt(tag, design.StateScale(tagKind).Fg, s.FontWeight(500), swpNoShr)
						}).Style(fillMin0)
					},
					func() { capTxt(prompt, clr.FgSecondary, s.LineHeight(1.45), swpMin0) },
				))
				tooltipOnParentIfTruncated(card, titleEl, title, t.Type.Caption, 600)
			}
		})
	})
}

func (v *viewState) renderChatParamsBody() {
	sess, c := v.activeChatSession(), &v.chat
	if sess == nil {
		return
	}
	if curKey := cmp.Or(sess.ID, "blank"); c.syncedParamsSessionID != curKey {
		v.chatSyncParamInputs()
	}
	target := v.activeChatTarget()
	t, clr, in, rel := swpTok()
	vStack(rel.Section, func() {
		mdl, meta := v.chatParamsTargetMeta(target)
		if mdl != "" {
			t2 := func() { truncTextMiddle(mdl, t.Type.Body, 600, clr.FgPrimary, false).Style(swpWFill) }
			mIn := swpDo(func() { swpBox(t2, s.Grow(1), s.MinWidth(120), swpMax100) }, func() { truncTextMiddle(meta, t.Type.Caption, 400, clr.FgSecondary, true).Style(swpNoShr, swpMax100) })
			ui.Column().Key("chat-params-target").Style(fillMin0, s.Gap(rel.Atomic), s.Padding(in.NestedY, 0)).Children(swpDo(func() { shellTxt(tr("chat.params.active_target"), clr.FgTertiary, swp1L) }, func() { hWrap(rel.Tight, mIn).Style(swpMin0) }))
		}
		sysL, sK := tr("chat.params.system_title"), "chat-params-system"
		sysO, sysSt := design.TextBoxOptions{Multiline: true, Placeholder: tr("chat.params.system_placeholder")}, s.Of(swpWFill, s.MinHeight(88), s.MaxHeight(168))
		bindSignal(&sess.Params.SystemPrompt, false, func(string) { v.chatSaveParams() })
		vStack(rel.Atomic, swpDo(func() { bodyTxt(sysL, clr.FgPrimary, s.FontWeight(600), swp1L) }, func() { studioTextBox(&sess.Params.SystemPrompt, sysO).Key(sK).Style(sysSt).Label(sysL) }))
		sp, curPair, presetOpts := &sess.Params, swpFmt("%.2g/%.2g", sess.Params.Temperature, sess.Params.TopP), make([]swpOpt, len(chatSamplingPresets))
		c.samplingPreset = "custom"
		for i, p := range chatSamplingPresets {
			presetOpts[i] = swpOpt{Value: p.id, Label: tr(p.key)}
			swpSet(&c.samplingPreset, curPair == swpFmt("%.2g/%.2g", p.temp, p.p), p.id)
		}
		bindSignal(&c.samplingPreset, true, func(next string) {
			for _, p := range chatSamplingPresets {
				emitIf(p.id == next, func() { sp.Temperature, sp.TopP = p.temp, p.p; v.chatSyncParamInputs(); v.chatSaveParams() })
			}
		})
		pLbl, bH, segK, aS := tr("chat.params.preset_label"), s.MinHeight(badgeRowMinHeight()), "chat-sampling-preset", s.AlignSelf(s.Start)
		pIn := func() {
			bodyTxt(pLbl, clr.FgPrimary, s.FontWeight(600), swpFix1L)
			emitIf(c.samplingPreset == "custom", func() { tertiaryCaption(tr("chat.params.custom")).Style(swpFix1L) })
		}
		vStack(rel.Atomic, swpDo(func() { hRow(rel.Tight, pIn).Style(bH) }, func() { segmentedControlNoClamp(segK, pLbl, &c.samplingPreset, presetOpts).Style(aS) }))
		host := ui.Column().Key("chat-param-numeric-host").Style(fillMin0, s.Gap(rel.Tight))
		nf := func(lk, ek, k string, p *string, lo, hi float64, ex bool, df *float64, di *int) {
			lbl := tr(lk)
			validVal := func(raw string) bool {
				trimmed := swpTrim(raw)
				if di != nil {
					n, err := strconv.Atoi(trimmed)
					return err == nil && n >= int(lo) && n <= int(hi)
				}
				n, err := strconv.ParseFloat(trimmed, 64)
				return err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) && (n > lo || (!ex && n >= lo)) && n <= hi
			}
			ui.Field(lbl, func() {
				sig := bindSignal(p, true, func(val string) {
					if di != nil {
						n, err := strconv.Atoi(swpTrim(val))
						emitIf(err == nil && n >= int(lo) && n <= int(hi), func() { *di = n; v.chatSaveParams() })
					} else if n, err := strconv.ParseFloat(swpTrim(val), 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) && (n > lo || (!ex && n >= lo)) && n <= hi {
						*df = n
						v.chatSaveParams()
					}
				})
				clampOnSubmit := func() {
					trimmed := swpTrim(cmp.Or(sig.Peek(), *p))
					if di != nil {
						if n, err := strconv.Atoi(trimmed); err == nil {
							clamped := min(int(hi), max(int(lo), n))
							*di = clamped
							*p = strconv.Itoa(clamped)
						} else {
							*p = strconv.Itoa(*di)
						}
						sig.Set(*p)
						v.chatSaveParams()
						v.notify()
						return
					}
					if n, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
						clamped := n
						if ex && clamped <= lo {
							clamped = 0.01
						} else if !ex && clamped < lo {
							clamped = lo
						}
						if clamped > hi {
							clamped = hi
						}
						*df = clamped
						*p = strconv.FormatFloat(clamped, 'g', 6, 64)
					} else {
						*p = strconv.FormatFloat(*df, 'g', 6, 64)
					}
					sig.Set(*p)
					v.chatSaveParams()
					v.notify()
				}
				studioTextBox(p, design.TextBoxOptions{OnSubmit: clampOnSubmit}).Key(k).Style(swpWFill, s.FontFeatures("tnum")).Label(lbl)
				ui.Dynamic(func() {
					if !validVal(sig.Get()) {
						prettyText(tr(ek)).Key(k + "-err").Role(ui.RoleAlert).Style(s.FontSize(t.Type.Caption), s.TextColor(clr.Danger.Fg))
					}
				})
			})
		}
		host.Children(func() {
			gridCols(2, rel.Tight, s.Align(s.Start)).Children(func() {
				nf("chat.params.temperature", "chat.params.err.temperature", "chat-params-temp", &c.tempInput, 0, 2, false, &sp.Temperature, nil)
				nf("chat.params.top_p", "chat.params.err.top_p", "chat-params-top-p", &c.topPInput, 0, 1, true, &sp.TopP, nil)
			})
			nf("chat.params.max_tokens", "chat.params.err.max_tokens", "chat-params-max-tokens", &c.maxTokensInput, 64, 65536, false, nil, &sp.MaxTokens)
		})
	})
}

func (v *viewState) chatParamsDrawer() {
	if sess, c := v.activeChatSession(), &v.chat; sess != nil {
		drawer(&c.paramsOpen, drawerOptions{Title: tr("chat.params.title"), Width: currentTheme().Space(108)}, func(_ ui.Element) {
			drawerScrollScaffold("chat-params-scroll", v.renderChatParamsBody, func() {
				onRst := v.withNotify(func() { sess.Params = core.DefaultChatParams(); v.chatSyncParamInputs(); v.chatSaveParams() })
				outlineButton(tr("chat.params.reset")).OnClick(onRst)
				primaryButton(tr("chat.action.done")).OnClick(v.flagClick(&c.paramsOpen, false))
			})
		})
	}
}
