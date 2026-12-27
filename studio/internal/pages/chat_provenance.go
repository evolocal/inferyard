package pages

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func chatSessionModelLabel(sess *chatSess) string {
	if sess == nil {
		return ""
	}
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		if m := sess.Messages[i]; m.Role == "assistant" && swpTrim(m.ModelLabel) != "" {
			return swpTrim(m.ModelLabel)
		}
	}
	return ""
}

func chatSessionEngineLabel(sess *chatSess) string {
	if sess == nil {
		return ""
	}
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		if m := sess.Messages[i]; m.Role == "assistant" && swpTrim(m.EngineLabel) != "" {
			return swpTrim(m.EngineLabel)
		}
	}
	return ""
}

func chatSessionOfflineModelLabel(sess *chatSess) string {
	if lbl := chatSessionModelLabel(sess); lbl != "" {
		return lbl
	}
	id := swpMap(sess, func(x *chatSess) string { return swpTrim(x.TargetID) })
	return pick(strings.HasPrefix(id, "svc-"), strings.TrimPrefix(id, "svc-"), id)
}

func chatSessionTargetPending(v *viewState, sess *chatSess) bool {
	if sess == nil {
		return false
	}
	return (strings.HasPrefix(sess.TargetID, "disc-") && (!v.discoveryLoaded || v.discovering)) || (strings.HasPrefix(sess.TargetID, "remote-") && (v.nodes.checkAllBusy || len(v.nodes.checking) > 0))
}

func (v *viewState) chatSessionTargetMissing(sess *chatSess) bool {
	return sess != nil && sess.ID != "" && len(sess.Messages) > 0 && sess.TargetID != "" && chatFindTarget(v.chatTargets(), sess.TargetID) == nil
}

func (v *viewState) chatSessionOffline(sess *chatSess) bool {
	return v.chatSessionTargetMissing(sess) && !chatSessionTargetPending(v, sess)
}

func (v *viewState) chatOfflineFallback(sess *chatSess) *chatTarget {
	ts := v.chatTargets()
	if len(ts) == 0 {
		return nil
	}
	ok := func(t chatTarget) bool { return sess == nil || t.ID != sess.TargetID }
	if i := swpIdx(ts, func(t chatTarget) bool { return ok(t) && t.ready() }); i >= 0 {
		return &ts[i]
	}
	if i := swpIdx(ts, ok); i >= 0 {
		return &ts[i]
	}
	return nil
}

func chatOfflineTargetLabel(t *chatTarget) string {
	if t == nil {
		return ""
	}
	return pick(t.Kind == chatTargetDiscovered, trf("chat.target.external_display", "model", t.ModelName), t.displayLabel())
}

func chatOfflineSwitchLabel(t *chatTarget) string {
	if t == nil {
		return ""
	}
	return pick(strings.TrimSpace(t.ModelName) != "", t.ModelName, t.displayLabel())
}

func chatModelNameKey(raw string) string {
	base := displayName(strings.ReplaceAll(swpTrim(raw), "\\", "/"))
	return strings.TrimSuffix(strings.ToLower(swpTrim(base)), ".gguf")
}

func chatModelNamesMatch(a, b string) bool {
	ka, kb := chatModelNameKey(a), chatModelNameKey(b)
	return ka != "" && kb != "" && ka == kb
}

func (v *viewState) chatOfflineRecentPresets() []core.ServicePreset {
	if v.remoteView() {
		return v.nodes.recentServices[v.activeNodeID()]
	}
	return v.recentServices
}

func (v *viewState) chatOfflineRestartPreset(sess *chatSess) (core.ServicePreset, bool) {
	if sess == nil {
		return core.ServicePreset{}, false
	}
	svcID, mdl := strings.TrimPrefix(sess.TargetID, "svc-"), chatSessionModelLabel(sess)
	hasSvc := strings.HasPrefix(sess.TargetID, "svc-") && svcID != ""
	return findFirstMatch(v.chatOfflineRecentPresets(), func(p core.ServicePreset) bool {
		return hasSvc && core.ServiceIDFor(p.Model, p.Engine) == svcID
	}, func(p core.ServicePreset) bool {
		return chatModelNamesMatch(p.Model, mdl)
	})
}

func (v *viewState) chatOfflineCompatibleEngine(m core.ModelAsset, sess *chatSess) string {
	usable := func(e core.EngineAsset) bool {
		return v.isBenchmarkEngineUsable(e.Name) && v.compatibleBenchmarkEngineForView(m, e)
	}
	if hist := chatSessionEngineLabel(sess); hist != "" {
		if e, ok := findOne(v.activeRegistry().Engines, func(e core.EngineAsset) bool { return e.Name == hist && usable(e) }); ok {
			return e.Name
		}
	}
	if e, ok := findOne(orderEnginesWithinTracks(v.activeRegistry().Engines), usable); ok {
		return e.Name
	}
	return ""
}

func (v *viewState) chatOfflineRestartModel(sess *chatSess) (core.ModelAsset, string, bool) {
	mdl := chatSessionModelLabel(sess)
	m, ok := findOne(v.activeRegistry().Models, func(m core.ModelAsset) bool { return m.Available && chatModelNamesMatch(m.Name, mdl) })
	if !ok {
		return core.ModelAsset{}, "", false
	}
	eng := v.chatOfflineCompatibleEngine(m, sess)
	if eng == "" {
		return core.ModelAsset{}, "", false
	}
	return m, eng, true
}

func (v *viewState) chatOfflineCanRestartInView(sess *chatSess) bool {
	if sess == nil || sess.TargetID == "" {
		return false
	}
	if strings.HasPrefix(sess.TargetID, "svc-") {
		return !v.remoteView()
	}
	if strings.HasPrefix(sess.TargetID, "remote-") {
		nodeID := v.activeNodeID()
		return v.remoteView() && nodeID != "" && v.activeNode().Online && strings.HasPrefix(sess.TargetID, "remote-"+nodeID+"-")
	}
	return false
}

func (v *viewState) chatOfflineRestartRequest(sess *chatSess) (core.StandaloneStartRequest, bool) {
	if !v.chatOfflineCanRestartInView(sess) {
		return core.StandaloneStartRequest{}, false
	}
	if p, ok := v.chatOfflineRestartPreset(sess); ok {
		return v.startRequestFromPreset(p), true
	}
	if m, eng, ok := v.chatOfflineRestartModel(sess); ok {
		return v.startRequestFromPreset(core.ServicePreset{Model: m.Name, Engine: eng}), true
	}
	return core.StandaloneStartRequest{}, false
}

func (v *viewState) chatOfflineRestart(sess *chatSess) bool {
	req, ok := v.chatOfflineRestartRequest(sess)
	if !ok {
		return false
	}
	v.launchOrRestartService(req, "")
	return true
}

func (v *viewState) chatOfflineApplyTarget(sess *chatSess, targetID string) {
	if sess == nil || targetID == "" {
		return
	}
	sess.TargetID, v.chat.selectedTargetID = targetID, targetID
	if v.service != nil && sess.ID != "" {
		_, _ = v.service.UpdateChatSessionTarget(sess.ID, targetID)
	}
}

func (v *viewState) chatHistoryTargetLabel(targets []chatTarget, sess *chatSess) string {
	if t := chatFindTarget(targets, swpMap(sess, func(x *chatSess) string { return x.TargetID })); t != nil {
		return t.ModelName
	}
	if !v.chatSessionOffline(sess) {
		return ""
	}
	return chatSessionOfflineModelLabel(sess) + " · " + tr("chat.target.stopped")
}

func (v *viewState) chatOfflinePickerLabel(sess *chatSess) string {
	return chatSessionOfflineModelLabel(sess) + " · " + tr("chat.target.stopped")
}

func (v *viewState) chatParamsTargetMeta(target *chatTarget) (string, string) {
	sess := v.activeChatSession()
	if v.chatSessionOffline(sess) {
		return chatSessionOfflineModelLabel(sess), tr("chat.target.stopped")
	}
	if target == nil {
		return "", ""
	}
	return target.ModelName, target.EngineName + " · " + chatFormatK(target.ContextLength)
}

func (v *viewState) chatOfflineBanner() {
	sess := v.activeChatSession()
	if !v.chatSessionOffline(sess) {
		return
	}
	t, clr, in, rel := swpTok()
	sc, mdl, fb, sid := design.StateScale(swpSW), chatSessionOfflineModelLabel(sess), v.chatOfflineFallback(sess), sess.ID
	msg := trf("chat.notice.target_stopped", "model", mdl)
	emitIf(fb != nil, func() {
		msg = trf("chat.notice.target_stopped_online_full", "origin", mdl, "target", chatOfflineTargetLabel(fb))
	})
	_, canRestart := v.chatOfflineRestartRequest(sess)
	ui.Column().Key("chat-offline-banner-host").Style(swpWFill, s.MaxWidth(780+in.Page*2), s.AlignSelf(s.Center), s.Padding(in.ControlY, in.Page, 0, in.Page)).Children(func() {
		hcBorderOr(ui.Column().Key("chat-target-offline-banner").Style(s.Gap(rel.Tight), s.Padding(in.NestedY, in.NestedX), s.Radius(t.Radius.Surface)), t.Radius.Surface, sc.Solid, sc.SubtleBg, sc.Border).Children(func() {
			hCenter(rel.Tight, func() {
				svgGlyph(remixicon.CircleAlert, 15, sc.Fg)
				prettyText(msg).Style(s.FontSize(t.Type.Caption), s.TextColor(clr.FgPrimary), s.Grow(1), s.MinWidth(180))
			}).Style(swpWFill)
			hWrap(rel.Tight, func() {
				emitIf(canRestart, func() {
					b := tactileLabeledButton(labeledActionPrimary, remixicon.RotateCw, tr("chat.action.restart_model"))
					b.OnClick(v.withNotify(func() {
						if cur := v.activeChatSession(); cur != nil && cur.ID == sid {
							v.chatOfflineRestart(cur)
						}
					}))
				})
				emitIf(fb != nil, func() {
					lbl, tid := trf("chat.action.switch_target", "target", chatOfflineSwitchLabel(fb)), fb.ID
					b := tactileLabeledButton(labeledActionSecondary, remixicon.ArrowRight, lbl)
					b.OnClick(v.withNotify(func() {
						if cur := v.activeChatSession(); cur != nil && cur.ID == sid {
							v.chatOfflineApplyTarget(cur, tid)
						}
					}))
				})
			}).Style(s.PaddingStart(15 + rel.Tight))
		})
	})
}

func (v *viewState) renderChatHeaderModelPicker(targets []chatTarget, target *chatTarget) {
	sess, offline := v.activeChatSession(), v.chatSessionOffline(v.activeChatSession())
	if len(targets) > 0 && target != nil {
		ch, curLbl, pLbl := &v.chat, pick(offline, v.chatOfflinePickerLabel(sess), target.displayLabel()), tr("chat.target.label")
		t, clr, in, rel := swpTok()
		cw := estimatedContentWidth()
		maxW := pick(cw < 460, max(float32(96), cw*0.32), max(float32(160), min(float32(460), cw*0.48)))
		bindSignal(&ch.selectedTargetID, true, func(next string) {
			ch.selectedTargetID = next
			if sess := v.activeChatSession(); sess != nil {
				sess.TargetID = next
				emitIf(v.service != nil && sess.ID != "", func() { _, _ = v.service.UpdateChatSessionTarget(sess.ID, next) })
			}
		})
		sel, trigTxt := studioSelect(&ch.selectedTargetID), ui.Element{}
		sel.Trigger.Key("chat-target-picker").Style(s.MinHeight(t.Control.SM), s.Shrink(1), swpMin0, s.MaxWidth(maxW), s.Padding(in.ControlY, t.Space.Scale.S7, in.ControlY, in.ControlX), s.Radius(t.Radius.Control), siblingPositionTransition()).Label(pLbl).Value(curLbl).Children(func() { trigTxt = capTxt(curLbl, clr.FgPrimary, s.FontFeatures("tnum"), swpGrow1L).TruncateMiddle() })
		tooltipOnParentIfTruncated(sel.Trigger, trigTxt, curLbl, t.Type.Caption, 400)
		sel.Popup(func(panel ui.Element) {
			panel.Style(selectPopupWidthAttrs(sel.Trigger, min(maxW, 240), 420))
			menuVerticalFadeScroll("chat-target-list", 280, pLbl, func() {
				for _, cand := range targets {
					lbl, active, ov := cand.displayLabel(), !offline && cand.ID == ch.selectedTargetID, false
					r1, r2 := func() {
						var txt ui.Element
						txt, ov = fadedMenuText(lbl, t.Type.Caption, pick(active, 600, 400), clr.FgPrimary)
						txt.Style(s.FontFeatures("tnum"))
					}, func() {
						centeredSlot(14, 14, func() { emitIf(active, func() { svgGlyph(remixicon.Check, 14, clr.Accent) }) })
					}
					item := sel.Item(cand.ID).Label(lbl).Children(func() { fillRow(rel.Tight, swpDo(r1, r2)) })
					emitIf(ov, func() { design.Tooltip(item, lbl) })
				}
			})
		})
	}
}
