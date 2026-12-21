package pages

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type chatTargetKind string

const (
	chatTargetLocalManaged chatTargetKind = "local_managed"
	chatTargetDiscovered   chatTargetKind = "discovered"
	chatTargetRemote       chatTargetKind = "remote"
)

type chatTarget struct {
	ID, NodeID, ServiceID, MachineName, ModelName, ServedModel, EngineName, EngineFamily, Endpoint string
	Kind                                                                                           chatTargetKind
	ContextLength, TunnelLocalPort                                                                 int
	IsRemote, NeedsTunnel, TunnelOpened, WebUIUnavailable, SupportsDecodeTiming, BusyBenchmark     bool
}

func (t chatTarget) ready() bool {
	return t.ID != "" && (!t.IsRemote || !t.NeedsTunnel || t.TunnelOpened) && strings.TrimSpace(t.Endpoint) != ""
}
func (t chatTarget) wireModel() string {
	return cmp.Or(strings.TrimSpace(t.ServedModel), strings.TrimSpace(t.ModelName))
}
func (t chatTarget) displayLabel() string {
	base := t.ModelName + pick(t.EngineName != "", " · "+t.EngineName, "")
	if t.IsRemote {
		return fmt.Sprintf("%s · %s (%s)", t.MachineName, base, pick(t.TunnelOpened && t.TunnelLocalPort > 0, fmt.Sprintf(":%d", t.TunnelLocalPort), tr("chat.target.unmapped")))
	}
	return pick(t.Kind == chatTargetDiscovered, fmt.Sprintf("%s · %s", base, tr("chat.target.external")), base)
}

type chatViewState struct {
	sessions                                                                              []core.ChatSession
	blankSession                                                                          core.ChatSession
	blankActive, historyOpen, paramsOpen, autoFollow                                      bool
	activeSessionID, selectedTargetID, streamingSessionID, streamingMsgID                 string
	draft, editingMsgID, editingDraft, historyQuery, samplingPreset, tempInput, topPInput string
	maxTokensInput, lastTrackSessionID, lastStreamMsgID, copiedKey                        string
	appliedSeq, copyTimerSeq                                                              uint64
	expandedThinking                                                                      map[string]bool
	scroll                                                                                *ui.ScrollState
	followSettleUntil, copiedUntil                                                        time.Time
	lastScrollY, lastScrollMaxY                                                           float32
	lastStreamStatus                                                                      core.ChatMessageStatus
}

func (st *chatViewState) scrollState() *ui.ScrollState {
	emitIf(st.scroll == nil, func() { st.scroll = ui.NewScrollState() })
	return st.scroll
}
func (st *chatViewState) ensureBlankSession() {
	emitIf(st.blankSession.Params.MaxTokens <= 0, func() { st.blankSession.Params = core.DefaultChatParams() })
}
func (s *viewState) chatResetTransientUI() {
	s.chat.historyOpen, s.chat.paramsOpen, s.chat.historyQuery, s.chat.editingMsgID, s.chat.editingDraft, s.chat.autoFollow, s.chat.followSettleUntil = false, false, "", "", "", true, time.Time{}
}
func chatManagedTargetID(svc core.EngineState) string {
	return "svc-" + cmp.Or(svc.ServiceID, svc.ModelName, svc.Model)
}
func chatDiscoveredTargetID(ep string) string        { return "disc-" + ep }
func chatRemoteTargetID(nodeID, svcID string) string { return "remote-" + nodeID + "-" + svcID }
func (s *viewState) hasRunningChatTargets() bool     { return len(s.chatTargets()) > 0 }
func (s *viewState) chatIsStreaming() bool           { return s.chat.streamingMsgID != "" }
func (s *viewState) chatActiveSessionStreaming() bool {
	return s.chat.streamingMsgID != "" && s.chat.streamingSessionID == s.chat.activeSessionID
}
func (s *viewState) chatThinkingExpanded(id string) bool {
	return s.chat.expandedThinking != nil && s.chat.expandedThinking[id]
}
func (s *viewState) chatSessionTitle(sess core.ChatSession) string {
	return cmp.Or(strings.TrimSpace(sess.Title), tr("chat.new_session_title"))
}
func (s *viewState) chatTargets() []chatTarget {
	localName, seen, out := l10n.TR("chat.machine.local"), map[string]bool{}, []chatTarget(nil)
	decodeTiming := func(f string) bool { return f == "llama-cpp" || f == "polystrata" || f == "ninfer" }
	addSvc := func(kind chatTargetKind, id, nodeID, machine, ep string, port int, remote, tunOpen, busy bool, svc core.EngineState) {
		if seen[id] {
			return
		}
		seen[id] = true
		mdl := cmp.Or(svc.ModelName, displayName(svc.Model))
		out = append(out, chatTarget{
			ID: id, Kind: kind, NodeID: nodeID, ServiceID: svc.ServiceID, MachineName: machine, ModelName: mdl, ServedModel: cmp.Or(strings.TrimSpace(svc.ServedModel), mdl),
			EngineName: cmp.Or(svc.EngineName, svc.Family), EngineFamily: svc.Family, ContextLength: pick(svc.ContextSize > 0, int(svc.ContextSize), 32768), Endpoint: ep,
			IsRemote: remote, NeedsTunnel: remote, TunnelOpened: tunOpen, TunnelLocalPort: port, WebUIUnavailable: !remote && (svc.WebUIDisabled || svc.Family == "mlx-lm"),
			SupportsDecodeTiming: decodeTiming(svc.Family), BusyBenchmark: busy,
		})
	}
	localBusy := s.queueActivity().active() || (s.localSpeedCurrent() != nil && s.localSpeedCurrent().active())
	for _, svc := range s.managedServices {
		if ep, ok := serviceLocalURL(svc); svc.State == "running" && ok {
			addSvc(chatTargetLocalManaged, chatManagedTargetID(svc), "", localName, normalizeOpenAIBaseURL(ep), 0, false, false, localBusy, svc)
		}
	}
	for _, disc := range s.discovery.Services {
		for _, ep := range disc.Endpoints {
			id := chatDiscoveredTargetID(ep.URL)
			if strings.TrimSpace(ep.URL) == "" || len(ep.Models) == 0 || s.managedEndpoint(disc, ep) || seen[id] {
				continue
			}
			if model := strings.TrimSpace(ep.Models[0]); model != "" {
				seen[id] = true
				fam, ctxLen := strings.TrimSpace(emptyText(ep.EngineFamily)), 32768
				emitIf(ep.MaxContext != nil && *ep.MaxContext > 0, func() { ctxLen = int(*ep.MaxContext) })
				out = append(out, chatTarget{
					ID: id, Kind: chatTargetDiscovered, MachineName: localName, ModelName: model, ServedModel: model,
					EngineName: cmp.Or(disc.ProcessName, fam, "OpenAI API"), EngineFamily: fam, ContextLength: ctxLen,
					Endpoint: normalizeOpenAIBaseURL(ep.URL), SupportsDecodeTiming: decodeTiming(fam),
				})
			}
		}
	}
	for _, node := range s.nodes.snapshots {
		emitIf(node.Online, func() {
			busy := slices.ContainsFunc(node.Jobs, func(j core.RemoteNodeJob) bool { return !terminal(j.Task.State) })
			for _, svc := range node.Services {
				emitIf(svc.State == "running", func() {
					tun, ep, port := s.tunnelForService(node.Record.NodeID, svc.ServiceID), "", 0
					emitIf(tun != nil, func() { ep, port = normalizeOpenAIBaseURL(tun.LocalURL), tun.LocalPort })
					addSvc(chatTargetRemote, chatRemoteTargetID(node.Record.NodeID, svc.ServiceID), node.Record.NodeID, cmp.Or(node.Record.DisplayName, node.Record.NodeID), ep, port, true, tun != nil, busy, svc)
				})
			}
		})
	}
	return out
}
func findChatTargetByID(targets []chatTarget, id string) (*chatTarget, bool) {
	if i := slices.IndexFunc(targets, func(t chatTarget) bool { return id != "" && t.ID == id }); i >= 0 {
		cp := targets[i]
		return &cp, true
	}
	return nil, false
}
func (s *viewState) activeChatTarget() *chatTarget {
	targets := s.chatTargets()
	if len(targets) == 0 {
		return nil
	}
	sessID := ""
	emitIf(s.activeChatSession() != nil, func() { sessID = s.activeChatSession().TargetID })
	for _, id := range [2]string{sessID, s.chat.selectedTargetID} {
		if tgt, ok := findChatTargetByID(targets, id); ok {
			s.chat.selectedTargetID = tgt.ID
			return tgt
		}
	}
	s.chat.selectedTargetID = targets[0].ID
	cp := targets[0]
	return &cp
}
func (s *viewState) activeChatSession() *core.ChatSession {
	if !s.chat.blankActive {
		if i := slices.IndexFunc(s.chat.sessions, func(c core.ChatSession) bool { return c.ID == s.chat.activeSessionID }); i >= 0 {
			return &s.chat.sessions[i]
		}
		if len(s.chat.sessions) > 0 {
			s.chat.activeSessionID = s.chat.sessions[0].ID
			return &s.chat.sessions[0]
		}
	}
	s.chat.ensureBlankSession()
	return &s.chat.blankSession
}
func (s *viewState) chatEstimatedContextTokens() int {
	sess := s.activeChatSession()
	if sess == nil {
		return 0
	}
	total, startIdx := len([]rune(sess.Params.SystemPrompt))/2, 0
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		if m := sess.Messages[i].Metrics; m.PromptTokens > 0 || m.CompletionTokens > 0 {
			total, startIdx = m.PromptTokens+m.CompletionTokens, i+1
			break
		}
	}
	for i := startIdx; i < len(sess.Messages); i++ {
		total += max(12, (len([]rune(sess.Messages[i].Content))+len([]rune(sess.Messages[i].Thinking)))/2)
	}
	return total
}
func (s *viewState) syncChatParamInputs() {
	if sess := s.activeChatSession(); sess != nil {
		s.chat.tempInput, s.chat.topPInput, s.chat.maxTokensInput = fmt.Sprintf("%.2g", sess.Params.Temperature), fmt.Sprintf("%.2g", sess.Params.TopP), fmt.Sprintf("%d", sess.Params.MaxTokens)
	}
}
func (s *viewState) commitChatStream(seq uint64, streamSessID, streamMsgID string, apply func()) {
	emitIf(seq > 0, func() { s.chat.appliedSeq = seq })
	wasS, wasAS := s.chat.streamingMsgID != "", s.chatActiveSessionStreaming()
	s.chat.streamingSessionID, s.chat.streamingMsgID = streamSessID, streamMsgID
	apply()
	sc := s.chat.scrollState()
	curY, curMaxY := ui.Untrack(sc.Y), ui.Untrack(sc.MaxY)
	emitIf((s.chatActiveSessionStreaming() || wasAS) && (s.chat.autoFollow || !wasS || (!wasAS && (curMaxY <= 4 || curMaxY-curY <= 4))), func() { s.chat.autoFollow, s.chat.followSettleUntil = true, time.Time{} })
	s.bumpUIRev()
}
func (s *viewState) applyChatSessionDelta(sess core.ChatSession, streamSessID, streamMsgID string, seq uint64) bool {
	if seq > 0 && seq < s.chat.appliedSeq {
		return true
	}
	idx := slices.IndexFunc(s.chat.sessions, func(c core.ChatSession) bool { return c.ID == sess.ID })
	if idx < 0 {
		return false
	}
	s.commitChatStream(seq, streamSessID, streamMsgID, func() { s.chat.sessions[idx] = sess })
	return true
}
func (s *viewState) applyChatSnapshot(snap core.ChatSnapshot) {
	if snap.Seq > 0 && snap.Seq < s.chat.appliedSeq {
		return
	}
	s.commitChatStream(snap.Seq, snap.StreamingSessionID, snap.StreamingMessageID, func() {
		s.chat.sessions = snap.Sessions
		if len(s.chat.sessions) == 0 || s.chat.blankActive {
			s.chat.activeSessionID = ""
			s.chat.ensureBlankSession()
		} else if !slices.ContainsFunc(s.chat.sessions, func(c core.ChatSession) bool { return c.ID == s.chat.activeSessionID }) {
			s.chat.activeSessionID = s.chat.sessions[0].ID
			if tid := s.chat.sessions[0].TargetID; tid != "" {
				_, ok := findChatTargetByID(s.chatTargets(), tid)
				emitIf(ok, func() { s.chat.selectedTargetID = tid })
			}
			emitIf(!s.chat.paramsOpen, s.syncChatParamInputs)
		}
	})
}
func formatContextK(tokens int) string {
	return pick(tokens >= 1024, pick(tokens%1024 == 0, fmt.Sprintf("%dK", tokens/1024), fmt.Sprintf("%.1fK", float64(tokens)/1024.0)), fmt.Sprintf("%d", tokens))
}
func (s *viewState) chatStartEdit(msgID string) {
	emitIf(!s.chatIsStreaming(), func() {
		if sess := s.activeChatSession(); sess != nil {
			if i := slices.IndexFunc(sess.Messages, func(m core.ChatMessage) bool { return m.ID == msgID && m.Role == "user" }); i >= 0 {
				s.chat.editingMsgID, s.chat.editingDraft = msgID, sess.Messages[i].Content
			}
		}
	})
}
func (s *viewState) chatSubmitTurn(sess *core.ChatSession, prompt string, send func(core.ChatSendRequest) (core.ChatSnapshot, *core.ApiError)) bool {
	target := s.activeChatTarget()
	if target == nil || !target.ready() || s.chatIsStreaming() {
		return false
	}
	s.chat.autoFollow = true
	if s.service == nil {
		return true
	}
	params, sessID := core.DefaultChatParams(), ""
	emitIf(sess != nil, func() { sessID, params = sess.ID, sess.Params })
	snap, err := send(core.ChatSendRequest{
		SessionID: sessID, TargetID: target.ID, Endpoint: target.Endpoint, Model: target.wireModel(),
		ModelLabel: target.ModelName, EngineLabel: target.EngineName, EngineFamily: target.EngineFamily, Prompt: prompt, Params: params,
	})
	if err != nil {
		s.enqueueErrorToast(apiErrorSummary(err))
		return true
	}
	emitIf(len(snap.Sessions) > 0 && sess != nil && sess.ID == "", func() { s.chat.blankActive, s.chat.activeSessionID = false, snap.Sessions[0].ID })
	s.applyChatSnapshot(snap)
	return true
}
func (s *viewState) chatCommitEdit() {
	if sess, text, editID := s.activeChatSession(), strings.TrimSpace(s.chat.editingDraft), s.chat.editingMsgID; sess != nil && editID != "" && text != "" {
		emitIf(s.chatSubmitTurn(sess, text, func(req core.ChatSendRequest) (core.ChatSnapshot, *core.ApiError) {
			return s.service.EditAndResendChatMessage(sess.ID, editID, req)
		}), func() { s.chat.editingMsgID, s.chat.editingDraft = "", "" })
	}
}
func (s *viewState) chatSendPrompt(prompt string) {
	if text := strings.TrimSpace(prompt); text != "" && s.chatSubmitTurn(s.activeChatSession(), text, func(req core.ChatSendRequest) (core.ChatSnapshot, *core.ApiError) {
		return s.service.SendChatMessage(req)
	}) {
		s.chat.draft = ""
	}
}
func (s *viewState) chatRegenerateLast() {
	if sess := s.activeChatSession(); sess != nil && len(sess.Messages) > 0 && sess.ID != "" {
		s.chatSubmitTurn(sess, "", func(req core.ChatSendRequest) (core.ChatSnapshot, *core.ApiError) {
			return s.service.RegenerateChatMessage(sess.ID, req)
		})
	}
}
func (s *viewState) chatStartBlankForTarget(targetID string) {
	params := pick(s.chat.blankActive && s.chat.blankSession.Params.MaxTokens > 0, s.chat.blankSession.Params, core.DefaultChatParams())
	s.chat.editingMsgID, s.chat.editingDraft, s.chat.historyOpen, s.chat.paramsOpen = "", "", false, false
	s.chat.selectedTargetID, s.chat.activeSessionID, s.chat.blankActive, s.chat.autoFollow = targetID, "", true, true
	s.chat.blankSession = core.ChatSession{TargetID: targetID, Params: params}
	s.syncChatParamInputs()
}
func (s *viewState) chatTargetSwitchBlocked(targetID string) bool {
	if !s.chatIsStreaming() {
		return false
	}
	streamTarget := ""
	if i := slices.IndexFunc(s.chat.sessions, func(c core.ChatSession) bool { return c.ID == s.chat.streamingSessionID }); i >= 0 {
		streamTarget = s.chat.sessions[i].TargetID
	} else if cur := s.activeChatTarget(); cur != nil {
		streamTarget = cur.ID
	}
	return streamTarget != "" && streamTarget != targetID
}
func (s *viewState) openChatForTargetID(targetID string) {
	if s.chatTargetSwitchBlocked(targetID) {
		return
	}
	s.chat.selectedTargetID = targetID
	if s.chatIsStreaming() {
		emitIf(s.chat.streamingSessionID != "", func() { s.chat.blankActive, s.chat.activeSessionID = false, s.chat.streamingSessionID })
	} else if cur := s.activeChatSession(); cur != nil && len(cur.Messages) == 0 && (cur.TargetID == "" || cur.TargetID == targetID) {
		cur.TargetID = targetID
	} else {
		s.chatStartBlankForTarget(targetID)
	}
	s.navigateTo("chat", "")
}
func (s *viewState) chatServiceTargetID(st core.EngineState) string {
	return pick(s.remoteView(), chatRemoteTargetID(s.activeNodeID(), st.ServiceID), chatManagedTargetID(st))
}
func (s *viewState) openChatForService(st core.EngineState) {
	s.openChatForTargetID(s.chatServiceTargetID(st))
}
func (s *viewState) chatNewSession() {
	s.chat.editingMsgID, s.chat.editingDraft, s.chat.historyOpen, s.chat.autoFollow = "", "", false, true
	params := core.DefaultChatParams()
	emitIf(s.activeChatSession() != nil, func() { params = s.activeChatSession().Params })
	if s.service == nil {
		s.chat.blankActive, s.chat.activeSessionID, s.chat.blankSession = true, "", core.ChatSession{TargetID: s.chat.selectedTargetID, Params: params}
	} else {
		s.chat.blankActive, s.chat.activeSessionID = false, s.service.CreateChatSession(s.chat.selectedTargetID, params).ID
		s.applyChatSnapshot(s.service.ChatSnapshot())
	}
	s.syncChatParamInputs()
}
func (s *viewState) chatSaveParams() {
	if sess := s.activeChatSession(); sess != nil && s.service != nil && sess.ID != "" {
		_, _ = s.service.UpdateChatSessionParams(sess.ID, sess.Params)
	}
}
func chatSquareGhostBtn(icon func() *ui.SVG, tip string, size, iconSize, rad float32, fg, hoverFg style.Color, disabled bool) ui.Element {
	t, trp := design.TokensOf(), style.Transparent
	return cardSquareIconButtonR(icon, tip, cardSquareButtonStyle{
		size: size, rad: rad, iconSize: iconSize, bg: trp, hoverBg: pick(disabled, trp, t.Color.SurfaceHover), pressedBg: pick(disabled, trp, t.Color.SurfacePressed),
		border: trp, hoverBorder: trp, pressedBorder: trp, fg: fg, hoverFg: hoverFg,
	}).Disabled(disabled)
}

func (s *viewState) renderChatNavRow() {
	if !s.hasRunningChatTargets() {
		return
	}
	t, active, label := design.TokensOf(), canonicalPageID(s.selected) == "chat", tr("chat.nav.label")
	var txt ui.Element
	row := ui.Row().Key("nav-chat").Group().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight),
		style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control), collapseTransition(), hoverSelStyle(active)).Role(ui.RoleButton).Focusable().AccessSelected(active).Label(label).OnClick(s.withNotify(func() {
		s.pendingDestructive = destructiveRequest{}
		if !s.chatIsStreaming() && !s.chat.blankActive && len(s.chat.sessions) > 0 {
			targets, cur := s.chatTargets(), s.activeChatSession()
			pending := cur != nil && ((strings.HasPrefix(cur.TargetID, "disc-") && (!s.discoveryLoaded || s.discovering)) || (strings.HasPrefix(cur.TargetID, "remote-") && (s.nodes.checkAllBusy || len(s.nodes.checking) > 0)))
			if len(targets) > 0 && cur != nil && len(cur.Messages) > 0 && !pending {
				_, ok := findChatTargetByID(targets, cur.TargetID)
				emitIf(!ok, func() { s.chatStartBlankForTarget(targets[0].ID) })
			}
		}
		s.selectPage("chat")
	})).Children(func() {
		sidebarIconSlot(func() { svgGlyph(remixicon.MessageSquare, 15, pick(active, t.Color.Accent, t.Color.FgSecondary)) })
		txt = bodyTxt(label, pick(active, t.Color.FgPrimary, t.Color.FgSecondary), style.Grow(1), style.MinWidth(0), style.SingleLine(true), pick(active, style.FontWeight(style.Bold), style.GroupHover(style.TextColor(t.Color.FgPrimary))))
		emitIf(s.chatIsStreaming() || len(s.chat.sessions) > 0, func() {
			ui.Box().Key("nav-chat-trail").Style(style.NoShrink(true), style.MinWidth(max(float32(28), tabularSampleWidth("99+", currentTheme().Rem(.78), 700)+12)), style.MinHeight(16), centerXY).Children(func() {
				if s.chatIsStreaming() {
					design.DotLoader(dots.PatternTyping, 12, t.Color.Accent, "")
				} else {
					renderSidebarCountPill(fmt.Sprintf("%d", len(s.chat.sessions)), false)
				}
			})
		})
	})
	tooltipOnParentIfTruncated(row, txt, label, t.Type.Body, pick(active, 700, 400))
}
func (s *viewState) chatPageHeader() pageHeaderSpec {
	targets, target, tight := s.chatTargets(), s.activeChatTarget(), compactForWidth(estimatedContentWidth(), 680)
	badge := func(key, text string, kind design.StateKind, live bool) {
		ui.Row().Key(key).Style(style.NoShrink(true), style.Align(style.Center), collapseTransition()).Children(func() {
			adaptiveStatusBadge(text, kind, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: live}, tight)
		})
	}
	return pageHeaderSpec{
		title: tr("chat.nav.label"),
		badges: func() {
			s.renderChatHeaderModelPicker(targets, target)
			if s.chatActiveSessionStreaming() {
				badge("chat-header-status-streaming", tr("chat.status.streaming"), design.StateActive, true)
			} else if target != nil && target.IsRemote && target.NeedsTunnel && !target.TunnelOpened {
				badge("chat-header-status-unmapped", tr("chat.badge.unmapped"), design.StateWarning, false)
			}
		},
		actions: func() {
			emitIf(target != nil && target.ContextLength > 0, func() { s.renderChatContextPill(target.ContextLength) })
			headerPlainIconButton(remixicon.History, tr("chat.action.history")).OnClick(s.flagClick(&s.chat.historyOpen, true))
			headerPlainIconButton(remixicon.SlidersHorizontal, tr("chat.action.params")).OnClick(s.withNotify(func() { s.syncChatParamInputs(); s.chat.paramsOpen = true }))
			ui.Box().Style(style.Width(1), style.Height(16), style.NoShrink(true), style.Background(design.TokensOf().Color.BorderSubtle))
			headerPrimaryCTAButton(remixicon.Plus, tr("chat.action.new_chat"), "").OnClick(s.withNotify(s.chatNewSession))
		},
	}
}
func (s *viewState) renderChatHeaderModelPicker(targets []chatTarget, target *chatTarget) {
	if len(targets) == 0 || target == nil {
		return
	}
	c, t, currentLabel, pickerLabel := ui.Current(), design.TokensOf(), target.displayLabel(), tr("chat.target.label")
	pickerMaxW := max(float32(160), min(float32(380), estimatedContentWidth()*0.42))
	bindSignal(&s.chat.selectedTargetID, true, func(next string) {
		s.chat.selectedTargetID = next
		if sess := s.activeChatSession(); sess != nil {
			sess.TargetID = next
			emitIf(s.service != nil && sess.ID != "", func() { _, _ = s.service.UpdateChatSessionTarget(sess.ID, next) })
		}
	})
	sel, triggerTxt := studioSelect(&s.chat.selectedTargetID), ui.Element{}
	sel.Trigger.Key("chat-target-picker").Style(style.MinHeight(t.Control.SM), style.MinWidth(0), style.MaxWidth(pickerMaxW),
		style.Padding(t.Space.Inset.ControlY, t.Space.Scale.S7, t.Space.Inset.ControlY, t.Space.Inset.ControlX), style.Radius(t.Radius.Control), siblingPositionTransition()).Label(pickerLabel).Value(currentLabel).Children(func() {
		triggerTxt = capTxt(currentLabel, t.Color.FgPrimary, style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
	})
	tooltipOnParentIfTruncated(sel.Trigger, triggerTxt, currentLabel, t.Type.Caption, 400)
	sel.Popup(func(panel ui.Element) {
		winSize := c.Size()
		maxPopupW := func() float32 { return max(float32(220), min(float32(420), winSize.Get().Width-32)) }
		panel.Style(style.MinWidth(func() float32 { return min(pickerMaxW, maxPopupW()) }), style.MaxWidth(maxPopupW))
		verticalFadeScroll("chat-target-list", 280, pickerLabel, func() {
			for _, cand := range targets {
				lbl, active := cand.displayLabel(), cand.ID == s.chat.selectedTargetID
				item, overflowed := sel.Item(cand.ID).Label(lbl), false
				item.Children(func() {
					hRow(t.Space.Rel.Tight, func() {
						_, overflowed = fadedMenuText(lbl, t.Type.Caption, pick(active, 500, 400), t.Color.FgPrimary)
						centeredSlot(13, 13, func() { emitIf(active, func() { svgGlyph(remixicon.Check, 13, t.Color.Accent) }) })
					}).Style(style.MinWidth(0))
				})
				emitIf(overflowed, func() { design.Tooltip(item, lbl) })
			}
		})
	})
}
func (s *viewState) renderChatContextPill(limit int) {
	t, used := design.TokensOf(), s.chatEstimatedContextTokens()
	ratio := min(1.0, float64(used)/float64(max(1, limit)))
	bg, border, fg := t.Color.Sunken, t.Color.BorderSubtle, t.Color.FgSecondary
	emitIf(ratio >= 0.75, func() {
		sc := design.StateScale(pick(ratio >= 0.9, design.StateDanger, design.StateWarning))
		bg, border, fg = sc.SubtleBg, sc.Border, sc.Fg
	})
	text := fmt.Sprintf("%s / %s", formatContextK(used), formatContextK(limit))
	meter := ui.Row().Key("chat-context-meter").Style(style.NoShrink(true), style.Height(24), style.MinWidth(tabularSampleWidth(fmt.Sprintf("999.9K / %s", formatContextK(limit)), t.Type.ShellDetail, 400)+18),
		centerXY, style.Padding(0, t.Space.Inset.MicroX), style.Radius(t.Radius.Full), style.Background(bg), border1(border))
	meter.Children(func() {
		ui.Text(text).Style(style.FontSize(t.Type.ShellDetail), style.FontFeatures("tnum"), style.TextColor(fg), style.SingleLine(true))
	})
	design.Tooltip(meter, fmt.Sprintf("%s · %s (%.0f%%)", tr("chat.context.label"), text, ratio*100))
}

func (s *viewState) renderChatUserMessage(msg *core.ChatMessage, idx int, target *ui.Element) {
	t, k := design.TokensOf(), design.MotionAccordion
	col := ui.Column().Key("chat-msg-"+msg.ID).Style(fillMin0, style.Padding(pick(idx > 0, t.Space.Inset.Surface, float32(0)), 0, 0, 0),
		styleIf(design.MotionAnimated(), ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: max(k.Dur(k.Tokens().Duration), time.Millisecond), Ease: design.MotionEaseOut}, Height: true, Position: true})))
	emitIf(target != nil, func() { col.Ref(target) })
	col.Children(func() {
		if s.chat.editingMsgID == msg.ID {
			editSig := bindSignal(&s.chat.editingDraft, false)
			card := ui.Column().Key("chat-edit-"+msg.ID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.NestedX), style.Radius(16), style.Background(t.Color.Surface), border1(t.Color.Accent.Alpha(.55)))
			design.ApplyShadow(card, t.Elevation.XS)
			card.Children(func() {
				studioTextBox(&s.chat.editingDraft, design.TextBoxOptions{Multiline: true}).Key("chat-edit-input-"+msg.ID).Style(style.Width(style.Fill), style.MinHeight(48), style.MaxHeight(140), style.Background(style.Transparent), style.BorderWidth(0), style.BorderColor(style.Transparent)).FocusRing(false).Label(tr("chat.action.edit"))
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
					outlineButton(tr("common.cancel")).OnClick(s.withNotify(func() { s.chat.editingMsgID, s.chat.editingDraft = "", "" }))
					primaryButton(tr("chat.action.save_send")).Disabled(func() bool { return strings.TrimSpace(editSig.Get()) == "" }).OnClick(s.withNotify(s.chatCommitEdit))
				})
			})
			return
		}
		design.TooltipGroup(ui.Row().Key("chat-user-row-"+msg.ID).Group().Style(fillMin0, style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)), func() {
			actions := ui.Row().Key("chat-user-actions-"+msg.ID).Style(style.Width(52), style.MinHeight(24), style.NoShrink(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Atomic), style.Opacity(0))
			if s.chatIsStreaming() {
				actions.PassThrough(true)
			} else {
				actions.Style(style.GroupHover(style.Opacity(1))).Children(func() {
					s.renderChatCopyAction("user-"+msg.ID, tr("chat.action.copy"), msg.Content, true)
					chatSquareGhostBtn(remixicon.SlidersHorizontal, tr("chat.action.edit"), 24, 12, t.Radius.SM, t.Color.FgTertiary, t.Color.FgPrimary, false).OnClick(s.withNotify(func() { s.chatStartEdit(msg.ID) }))
				})
			}
			ui.Column().Style(style.MinWidth(0), style.Shrink(1), style.MaxWidth(560), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Radius(18), style.Background(pick(currentTheme().Dark, t.Color.SurfaceHover, t.Color.Sunken))).Children(func() {
				bodyTxt(msg.Content, t.Color.FgPrimary, style.LineHeight(1.55), style.MinWidth(0)).Selectable()
			})
		})
	})
}

func (s *viewState) renderChatAssistantMessage(msg *core.ChatMessage, isLast bool, target *ui.Element) {
	c, t, isThinking, isStreamingBody, reduced := ui.Current(), design.TokensOf(), msg.Status == core.ChatStatusThinking, msg.Status == core.ChatStatusStreaming, !design.MotionAnimated()
	isActive := isThinking || isStreamingBody
	syncBuf := func(key, text string, active bool) *design.StreamBuffer {
		if !active && !s.streams.Has(key) {
			return nil
		}
		if text != "" || active {
			return s.streams.Sync(key, text, active)
		}
		return s.streams.FinishIfExists(key)
	}
	thinkText, bodyText := strings.TrimLeft(msg.Thinking, " \t\r\n"), pick(strings.TrimSpace(msg.Content) != "", msg.Content, "")
	thinkBuf, bodyBuf := syncBuf("chat-think-"+msg.ID, thinkText, isThinking), syncBuf("chat-body-"+msg.ID, bodyText, isStreamingBody)
	emitIf(msg.Status == core.ChatStatusDone && bodyBuf != nil && bodyBuf.ConsumeCompletionAnnouncement(), func() { c.Announce(tr("chat.status.response_ready")) })
	visibleBody := bodyText
	emitIf(bodyBuf != nil, func() { visibleBody = bodyBuf.VisibleText() })
	hasVisibleBody, hasThinkBlock, waitBuf, waitKey := strings.TrimSpace(visibleBody) != "", thinkText != "" && (thinkBuf != nil || !isThinking), (*design.StreamBuffer)(nil), ""
	if now := c.Now(); thinkBuf != nil && thinkBuf.WaitActive(now) {
		waitBuf, waitKey = thinkBuf, "chat-think-"+msg.ID
	} else if bodyBuf != nil && bodyBuf.WaitActive(now) && !isThinking {
		waitBuf, waitKey = bodyBuf, "chat-body-"+msg.ID
	}
	col := ui.Column().Key("chat-msg-"+msg.ID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group)).Busy(isActive || (thinkBuf != nil && !thinkBuf.Settled()) || (bodyBuf != nil && !bodyBuf.Settled()))
	emitIf(target != nil, func() { col.Ref(target) })
	col.Children(func() {
		emitIf(msg.Status == core.ChatStatusStopped, func() {
			hRow(t.Space.Rel.Tight, func() { smBadge(tr("chat.status.stopped"), design.StateNeutral, badgeSoft) }).Style(style.MinHeight(badgeRowMinHeight()))
		})
		if hasAny := hasThinkBlock || hasVisibleBody; hasAny || waitBuf != nil {
			ui.Box().Key("chat-stage-" + msg.ID).Style(fillMin0).Children(func() {
				emitIf(hasAny, func() {
					vStack(t.Space.Rel.Group, func() {
						emitIf(hasThinkBlock, func() { s.renderChatThinkingBlock(msg, thinkBuf, reduced) })
						emitIf(hasVisibleBody, func() {
							vStack(t.Space.Rel.Group, func() { s.renderChatMarkdownBlocks(msg.ID, visibleBody, bodyBuf) }).Key("chat-content-" + msg.ID).Style(style.MinWidth(0))
						})
					}).Style(style.MinWidth(0))
				})
				emitIf(waitBuf != nil, func() {
					opts := design.StreamWaitOptions{
						Key: waitKey, Label: tr(pick(isThinking, "chat.wait.thinking", "chat.wait.generating")),
						Font: ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 500, Lang: uiLang()},
						Ink:  t.Color.FgPrimary, Dark: currentTheme().Dark, Reduced: reduced, Buffer: waitBuf, Overlayed: hasAny,
					}
					if hasAny {
						ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0)).PassThrough(true).Children(func() { design.StreamWaitIndicator(opts) })
					} else {
						design.StreamWaitIndicator(opts)
					}
				})
			})
		}
		collapseReveal("chat-err-reveal-"+msg.ID, msg.Status == core.ChatStatusError, 0, func() {
			sc := design.StateScale(design.StateDanger)
			hWrap(t.Space.Rel.Tight, func() {
				svgGlyph(remixicon.CircleAlert, 15, sc.Fg)
				capTxt(msg.ErrorText, sc.Fg, style.LineHeight(1.5), style.Grow(1), style.MinWidth(160)).Selectable()
				emitIf(isLast && !s.chatIsStreaming(), func() {
					inlineButton(design.ButtonSecondary, tr("chat.action.retry")).OnClick(s.withNotify(s.chatRegenerateLast))
				})
			}).Key("chat-err-"+msg.ID).Style(style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(10), style.Background(sc.SubtleBg), border1(sc.Border))
		})
		emitIf(msg.Status != core.ChatStatusError, func() { s.renderChatMessageFooter(msg, isLast, isActive) })
	})
}

func (s *viewState) renderChatThinkingBlock(msg *core.ChatMessage, thinkBuf *design.StreamBuffer, reduced bool) {
	t, isThinking := design.TokensOf(), msg.Status == core.ChatStatusThinking
	visibleThink, settled := strings.TrimLeft(msg.Thinking, " \t\r\n"), true
	emitIf(thinkBuf != nil, func() { visibleThink, settled = thinkBuf.VisibleText(), thinkBuf.Settled() })
	expanded := s.chatThinkingExpanded(msg.ID) || isThinking || !settled
	sec := fmt.Sprintf("%.1f", float64(msg.Metrics.ThinkingMs)/1000.0)
	title := pick(isThinking, pick(msg.Metrics.ThinkingMs >= 100, trf("chat.thinking.active_timed", "sec", sec), tr("chat.status.thinking")), pick(msg.Metrics.ThinkingMs > 0, trf("chat.thinking.header_timed", "sec", sec), tr("chat.thinking.header")))
	vStack(t.Space.Rel.Atomic, func() {
		fgStyle := style.Of(style.TextColor(t.Color.FgSecondary), styleIf(!isThinking, style.GroupHover(style.TextColor(t.Color.FgPrimary))))
		toggle := ui.Row().Key("chat-think-toggle-"+msg.ID).Group().Style(style.AlignSelf(style.Start), style.MinHeight(26), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic),
			style.Padding(0, t.Space.Inset.ControlCompact, 0, t.Space.Inset.ControlY), style.Radius(t.Radius.SM), styleIf(!isThinking, style.Hover(style.Background(t.Color.SurfaceHover)))).Role(ui.RoleButton).Focusable().Label(title)
		emitIf(!isThinking, func() {
			toggle.OnClick(s.withNotify(func() { setMap(&s.chat.expandedThinking, msg.ID, !s.chatThinkingExpanded(msg.ID)) }))
		})
		toggle.Children(func() {
			centeredSlot(14, 14, func() {
				design.Icon(pick(expanded, remixicon.ChevronDown, remixicon.ChevronRight)).Style(style.Width(13), style.Height(13), style.NoShrink(true), fgStyle).Role(ui.RoleNone)
			})
			ui.Text(title).Style(style.FontWeight(500), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), fgStyle, style.SingleLine(true))
			emitIf(isThinking, func() { design.DotLoader(dots.PatternTyping, 12, t.Color.Accent, "") })
		})
		collapseReveal("chat-think-body-"+msg.ID, expanded && strings.TrimSpace(visibleThink) != "", t.Space.Rel.Atomic, func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.NestedY)).Children(func() {
				ui.Box().Style(style.Width(2), style.Height(style.Fill), style.NoShrink(true), style.Radius(1), style.Background(pick(isThinking, t.Color.Accent, t.Color.BorderDefault)))
				ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
					design.StreamText(visibleThink, design.StreamTextOptions{
						Key: "think-" + msg.ID, Font: ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Lang: uiLang()},
						LineHeight: 1.6, Color: t.Color.FgSecondary, Dark: currentTheme().Dark, Reduced: reduced, Selectable: true, Buffer: thinkBuf,
					})
				})
			})
		})
	}).Key("chat-think-" + msg.ID)
}

func (s *viewState) renderChatCopyAction(copyKey, label, text string, compact bool) {
	t := design.TokensOf()
	copied := s.chat.copiedKey == copyKey && !s.chat.copiedUntil.IsZero() && time.Now().Before(s.chat.copiedUntil)
	icon, tip, fg := pick(copied, remixicon.Check, remixicon.Copy), pick(copied, tr("chat.action.copied"), label), pick(copied, design.StateScale(design.StateSuccess).Fg, t.Color.FgTertiary)
	var btn ui.Element
	if compact {
		btn = chatSquareGhostBtn(icon, tip, 24, 13, t.Radius.SM, fg, pick(copied, fg, t.Color.FgPrimary), false)
	} else {
		btn = cardGhostIconButton(icon, tip).Style(styleIf(copied, style.TextColor(fg)))
	}
	btn.OnClick(s.withNotify(func() {
		s.copyToClipboard(text, tr("chat.toast.copied"), tr("chat.toast.copy_failed"), func() {
			s.chat.copiedKey, s.chat.copiedUntil = copyKey, time.Now().Add(1500*time.Millisecond)
			s.chat.copyTimerSeq++
			seq := s.chat.copyTimerSeq
			time.AfterFunc(1500*time.Millisecond, func() {
				s.updateViewIfActive(func() {
					emitIf(s.chat.copyTimerSeq == seq && s.chat.copiedKey == copyKey, func() { s.chat.copiedKey, s.chat.copiedUntil = "", time.Time{} })
				})
			})
		})
	}))
}
func (s *viewState) renderChatMessageFooter(msg *core.ChatMessage, isLast, isActive bool) {
	t, parts := design.TokensOf(), make([]string, 0, 3)
	emitIf(msg.Metrics.TTFTMs != nil, func() {
		parts = append(parts, trf("chat.metric.ttft", "sec", fmt.Sprintf("%.2f", float64(*msg.Metrics.TTFTMs)/1000.0)))
	})
	if msg.Metrics.DecodeTokPerSec != nil {
		parts = append(parts, trf("chat.metric.decode", "rate", fmt.Sprintf("%.1f", *msg.Metrics.DecodeTokPerSec)))
	} else if msg.Metrics.OutputThroughputTokPerSec != nil {
		parts = append(parts, trf("chat.metric.throughput", "rate", fmt.Sprintf("%.1f", *msg.Metrics.OutputThroughputTokPerSec)))
	}
	emitIf(msg.Metrics.CompletionTokens > 0, func() { parts = append(parts, trf("chat.metric.tokens", "count", msg.Metrics.CompletionTokens)) })
	design.TooltipGroup(ui.Row().Key("chat-footer-"+msg.ID).Style(fillMin0, style.MinHeight(26), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.ControlY, 0, 0, 0)), func() {
		emitIf(!isActive && !s.chatIsStreaming() && (msg.Content != "" || isLast), func() {
			ui.Row().Key("chat-footer-actions-"+msg.ID).Style(style.Align(style.Center), style.Gap(t.Space.Rel.Atomic),
				styleIf(design.MotionAnimated(), style.Enter(style.Opacity(0)), ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut}, Opacity: true}))).Children(func() {
				emitIf(msg.Content != "", func() { s.renderChatCopyAction("msg-"+msg.ID, tr("chat.action.copy"), msg.Content, true) })
				emitIf(isLast, func() {
					chatSquareGhostBtn(remixicon.RotateCw, tr("chat.action.regenerate"), 24, 13, t.Radius.SM, t.Color.FgTertiary, t.Color.FgPrimary, false).OnClick(s.withNotify(s.chatRegenerateLast))
				})
			})
		})
		ui.Spacer()
		emitIf(len(parts) > 0, func() {
			mText := strings.Join(parts, " · ")
			tipTrunc(shellTxt(mText, t.Color.FgTertiary, style.FontFeatures("tnum"), style.Shrink(1), style.MinWidth(0), style.SingleLine(true)), mText, t.Type.ShellLabel, false)
		})
	})
}

func (s *viewState) renderChatComposer() {
	target := s.activeChatTarget()
	if target == nil {
		return
	}
	c, t, sess, targetReady, draftSig := ui.Current(), design.TokensOf(), s.activeChatSession(), target.ready(), bindSignal(&s.chat.draft, false)
	ui.Box().Style(style.Width(style.Fill), style.NoShrink(true), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.Page, t.Space.Inset.Surface, t.Space.Inset.Page)).Children(func() {
		var composer ui.Element
		composer = ui.Column().Key("chat-composer").Style(
			style.Width(style.Fill), style.MaxWidth(760), style.AlignSelf(style.Center), style.Gap(t.Space.Rel.Tight),
			style.Padding(t.Space.Inset.NestedX, t.Space.Inset.NestedX, t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Radius(20), style.Background(t.Color.Surface), style.BorderWidth(1),
			style.BorderColor(func() style.Color {
				focused := targetReady && composer.Valid() && composer.FocusWithin()
				return pick(c.Preferences().HighContrast, pick(focused, t.Color.Accent, t.Color.BorderStrong), pick(focused, t.Color.Accent.Alpha(.58), t.Color.BorderDefault))
			}),
		)
		design.ApplyShadow(composer, t.Elevation.XS)
		composer.Children(func() {
			ph := tr("chat.composer.placeholder")
			studioTextBox(&s.chat.draft, design.TextBoxOptions{
				Multiline: true, Placeholder: ph,
				OnTextKey: func(k ui.TextKey) bool {
					if k.Key != ui.KeyEnter || (k.Mods != 0 && k.Mods != ui.Cmd) {
						return false
					}
					draft := k.Text()
					emitIf(targetReady && strings.TrimSpace(draft) != "" && !s.chatIsStreaming(), func() { s.chatSendPrompt(draft); k.SetText(""); s.notify() })
					return true
				},
			}).Key("chat-composer-input").Style(style.Width(style.Fill), style.MinHeight(36), style.MaxHeight(160), style.Background(style.Transparent), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Padding(0, scrollbarGutter, 0, 0)).Disabled(!targetReady).FocusRing(false).Label(ph)
			design.TooltipGroup(ui.Row().Key("chat-composer-toolbar").Style(fillMin0, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
				emitIf(sess != nil, func() {
					design.Switch(bindSignal(&sess.Params.ThinkingMode, true, func(bool) { s.chatSaveParams() }), tr("chat.thinking.label")).Key("chat-thinking-switch")
					ui.Box().Style(style.Width(1), style.Height(14), style.NoShrink(true), style.Background(t.Color.BorderSubtle))
					summary := trf("chat.composer.params_chip", "temp", fmt.Sprintf("%.2g", sess.Params.Temperature), "max", sess.Params.MaxTokens)
					chip := ui.Row().Key("chat-composer-params").Group().Style(style.MinHeight(26), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic),
						style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Radius(t.Radius.Full), style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed))).Role(ui.RoleButton).Focusable().Label(tr("chat.action.params")).OnClick(s.withNotify(func() { s.syncChatParamInputs(); s.chat.paramsOpen = true })).Children(func() {
						fg := style.Of(style.TextColor(t.Color.FgSecondary), style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary)))
						design.Icon(remixicon.SlidersHorizontal).Style(style.Width(12), style.Height(12), style.NoShrink(true), fg).Role(ui.RoleNone)
						ui.Text(summary).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), fg, style.MinWidth(0), style.SingleLine(true))
					})
					design.Tooltip(chip, tr("chat.action.params")+" · "+summary)
					emitIf(len(sess.Messages) > 0, func() {
						st := s.chatIsStreaming()
						clearBtn := chatSquareGhostBtn(remixicon.Trash, tr("chat.action.clear"), 26, 13, t.Radius.Full, pick(st, t.Color.FgDisabled, t.Color.FgTertiary), pick(st, t.Color.FgDisabled, t.Color.FgPrimary), st)
						emitIf(!st, func() {
							clearBtn.OnClick(s.withNotify(func() {
								s.chat.editingMsgID, s.chat.editingDraft = "", ""
								if s.service == nil || sess.ID == "" {
									sess.Messages, sess.Title = nil, ""
								} else if s.service.ClearChatSession(sess.ID) {
									s.applyChatSnapshot(s.service.ChatSnapshot())
								}
							}))
						})
					})
				})
				ui.Spacer()
				circleBtn := func(key, label, tip string, icon func() *ui.SVG, iconSize float32, enabled bool, onClick func()) {
					btn := ui.ButtonBase().Key(key).Style(style.Width(32), style.Height(32), style.NoShrink(true), style.Radius(t.Radius.Full), centerXY, style.Background(pick(enabled, t.Color.FgPrimary, t.Color.Sunken)), styleIf(enabled, style.Hover(style.Opacity(0.86)))).Disabled(!enabled).Label(label).Children(func() {
						svgGlyph(icon, iconSize, pick(enabled, t.Color.Surface, t.Color.FgTertiary))
					})
					emitIf(enabled, func() { btn.OnClick(onClick) })
					design.Tooltip(btn, tip)
				}
				if !s.chatIsStreaming() {
					shellTxt(trf("chat.composer.shortcut_hint", "send", ui.ShortcutText(0, ui.KeyEnter), "newline", ui.ShortcutText(ui.Shift, ui.KeyEnter)), t.Color.FgTertiary, style.NoShrink(true), style.SingleLine(true)).Key("chat-composer-shortcut-hint")
					sendTip := tr("chat.action.send") + " (" + ui.ShortcutText(0, ui.KeyEnter) + ")"
					ui.Dynamic(func() {
						circleBtn("chat-send-circle", tr("chat.action.send"), sendTip, remixicon.ArrowUp, 15, targetReady && strings.TrimSpace(draftSig.Get()) != "" && !s.chatIsStreaming(), s.withNotify(func() { s.chatSendPrompt(draftSig.Peek()) }))
					})
				} else {
					circleBtn("chat-stop-circle", tr("chat.action.stop"), tr("chat.action.stop"), remixicon.Square, 12, true, s.withNotify(func() {
						emitIf(s.service != nil && s.service.StopChatStream(), func() { s.applyChatSnapshot(s.service.ChatSnapshot()) })
					}))
				}
			})
		})
	})
}

func (s *viewState) renderChatDrawers() { s.renderChatHistoryDrawer(); s.renderChatParamsDrawer() }
func (s *viewState) renderChatHistoryDrawer() {
	targets := s.chatTargets()
	drawer(&s.chat.historyOpen, drawerOptions{Title: tr("chat.history.title"), Width: currentTheme().Space(94)}, func(_ ui.Element) {
		t, querySig, searchPH := design.TokensOf(), bindSignal(&s.chat.historyQuery, false), tr("chat.history.search_placeholder")
		hWrap(t.Space.Rel.Tight, func() {
			studioTextBox(&s.chat.historyQuery, design.TextBoxOptions{LeadingIcon: remixicon.Search(), Placeholder: searchPH}).Key("chat-history-search").Style(style.Grow(1), style.MinWidth(140)).Label(searchPH)
			tactileLabeledButton(labeledActionPrimary, remixicon.Plus, tr("chat.action.new_chat")).OnClick(s.withNotify(s.chatNewSession))
		}).Style(style.MinWidth(0))
		var groupFn func(float32) string
		drawerScrollScaffoldWithOptions("chat-history-list", design.DrawerScrollOptions{
			GroupLabel: func(y float32) string {
				if groupFn != nil {
					return groupFn(y)
				}
				return ""
			},
		}, func() {
			ui.Dynamic(func() {
				query, shown, now, anchors := strings.ToLower(strings.TrimSpace(querySig.Get())), 0, time.Now(), make([]scrollGroupAnchor, 0, len(s.chat.sessions))
				design.TooltipGroup(ui.Column().Key("chat-history-rows-host").Style(style.Width(style.Fill)), func() {
					staggerColumn("chat-history-rows", t.Space.Rel.Atomic, func(items *design.StaggerList) {
						for _, sess := range s.chat.sessions {
							if query != "" && !strings.Contains(strings.ToLower(s.chatSessionTitle(sess)), query) {
								continue
							}
							shown++
							var rowEl ui.Element
							items.Item("chat-sess-"+sess.ID, func() { rowEl = s.renderChatHistoryRow(sess, targets, now) })
							emitIf(recencyGroupLabel(now, sess.UpdatedAt) != "", func() {
								anchors = append(anchors, scrollGroupAnchor{label: recencyGroupLabel(now, sess.UpdatedAt), target: rowEl})
							})
						}
					})
					collapseReveal("chat-history-empty", shown == 0, 0, func() {
						sunkenColumn(t.Space.Inset.Surface, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() { capTxt(tr("chat.history.empty"), t.Color.FgSecondary) })
					})
				})
				groupFn = buildGroupLabelLookupFromParent(anchors)
			})
		}, nil)
	})
}
func (s *viewState) renderChatHistoryRow(sess core.ChatSession, targets []chatTarget, now time.Time) ui.Element {
	t, title, active, targetModel := design.TokensOf(), s.chatSessionTitle(sess), sess.ID == s.chat.activeSessionID, ""
	if tgt, ok := findChatTargetByID(targets, sess.TargetID); ok {
		targetModel = tgt.ModelName
	}
	turnsAndTime := trf("chat.history.turns", "count", len(sess.Messages))
	emitIf(!sess.UpdatedAt.IsZero(), func() {
		diff := max(0, now.Sub(sess.UpdatedAt))
		turnsAndTime += " · " + pick(diff >= time.Hour, trf("chat.time.hours_ago", "count", int(diff/time.Hour)), pick(diff >= time.Minute, trf("chat.time.minutes_ago", "count", int(diff/time.Minute)), tr("chat.time.just_now")))
	})
	fullMeta := pick(targetModel != "", targetModel+" · "+turnsAndTime, turnsAndTime)
	row := ui.Row().Key("chat-sess-row-"+sess.ID).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control), hoverSelStyle(active))
	row.Children(func() {
		selectBtn := ui.Column().Key("chat-sess-open-"+sess.ID).Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Role(ui.RoleButton).Focusable().AccessSelected(active).Label(title + " · " + fullMeta).OnClick(s.withNotify(func() {
			s.chat.blankActive, s.chat.activeSessionID, s.chat.historyOpen, s.chat.autoFollow, s.chat.editingMsgID, s.chat.editingDraft = false, sess.ID, false, true, "", ""
			if cur := s.activeChatSession(); cur != nil {
				_, ok := findChatTargetByID(s.chatTargets(), cur.TargetID)
				emitIf(ok && cur.TargetID != "", func() { s.chat.selectedTargetID = cur.TargetID })
				s.syncChatParamInputs()
			}
		})).Children(func() {
			bodyTxt(title, t.Color.FgPrimary, style.MinWidth(0), style.SingleLine(true), styleIf(active, style.FontWeight(600))).TruncateMiddle()
			hRow(t.Space.Rel.Atomic, func() {
				emitIf(targetModel != "", func() {
					shellTxt(targetModel, t.Color.FgTertiary, style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				})
				shellTxt(turnsAndTime, t.Color.FgTertiary, style.FontFeatures("tnum"), style.NoShrink(true), style.SingleLine(true))
			}).Style(style.MinWidth(0))
		})
		cut, fullTip := selectBtn.Truncated(), title+"\n"+fullMeta
		selectBtn.Description(func() string { return pick(cut.Get(), fullTip, "") })
		design.TooltipOnParentIfTruncated(selectBtn, selectBtn, fullTip, fullTip, design.TooltipStyleOptions{FontSize: t.Type.Caption})
		centeredSlot(12, 12, func() {
			emitIf(s.chat.streamingSessionID == sess.ID && s.chatIsStreaming(), func() { design.DotLoader(dots.PatternTyping, 12, t.Color.Accent, tr("chat.status.streaming")) })
		}).Key("chat-sess-stream-" + sess.ID)
		cardGhostIconButton(remixicon.Trash, tr("chat.history.delete")).Label(tr("chat.history.delete") + " · " + title).OnClick(s.withNotify(func() {
			emitIf(s.service != nil && s.service.DeleteChatSession(sess.ID), func() { s.applyChatSnapshot(s.service.ChatSnapshot()); s.syncChatParamInputs() })
		}))
	})
	return row
}
func (s *viewState) renderChatParamsDrawer() {
	sess := s.activeChatSession()
	if sess == nil {
		return
	}
	target := s.activeChatTarget()
	drawer(&s.chat.paramsOpen, drawerOptions{Title: tr("chat.params.title"), Width: currentTheme().Space(108)}, func(_ ui.Element) {
		drawerScrollScaffold("chat-params-scroll", func() {
			t := design.TokensOf()
			emitIf(target != nil, func() {
				sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
					shellTxt(tr("chat.params.active_target"), t.Color.FgTertiary, style.SingleLine(true))
					hWrap(t.Space.Rel.Tight, func() {
						ui.Box().Style(style.Grow(1), style.MinWidth(120), style.MaxWidth(style.Percent(100))).Children(func() {
							truncTextMiddle(target.ModelName, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.Width(style.Fill))
						})
						truncTextMiddle(target.EngineName+" · "+formatContextK(target.ContextLength), t.Type.Caption, 400, t.Color.FgSecondary, true).Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)))
					}).Style(style.MinWidth(0))
				}).Key("chat-params-target")
			})
			vStack(t.Space.Rel.Atomic, func() {
				capTxt(tr("chat.params.system_title"), t.Color.FgSecondary, style.FontWeight(600), style.SingleLine(true))
				bindSignal(&sess.Params.SystemPrompt, false, func(string) { s.chatSaveParams() })
				studioTextBox(&sess.Params.SystemPrompt, design.TextBoxOptions{Multiline: true, Placeholder: tr("chat.params.system_placeholder")}).Key("chat-params-system").Style(style.Width(style.Fill), style.MinHeight(88), style.MaxHeight(168)).Label(tr("chat.params.system_title"))
			})
			cardDivider()
			cardSettingRow(tr("chat.thinking.label"), tr("chat.params.thinking_desc"), func() {
				design.Switch(bindSignal(&sess.Params.ThinkingMode, true, func(bool) { s.chatSaveParams() }), tr("chat.thinking.label"), design.SwitchOptions{HideLabel: true}).Key("chat-params-thinking-switch")
			})
			cardDivider()
			presets := map[string][2]float64{"precise": {0.2, 0.85}, "balanced": {0.7, 0.9}, "creative": {1.0, 0.95}}
			s.chat.samplingPreset = cmp.Or(map[string]string{"0.2/0.85": "precise", "0.7/0.9": "balanced", "1/0.95": "creative"}[fmt.Sprintf("%.2g/%.2g", sess.Params.Temperature, sess.Params.TopP)], "custom")
			bindSignal(&s.chat.samplingPreset, true, func(next string) {
				if p, ok := presets[next]; ok {
					sess.Params.Temperature, sess.Params.TopP = p[0], p[1]
					s.syncChatParamInputs()
					s.chatSaveParams()
				}
			})
			vStack(t.Space.Rel.Atomic, func() {
				hRow(t.Space.Rel.Tight, func() {
					secondaryCaption(tr("chat.params.preset_label")).Style(style.FontWeight(600), style.NoShrink(true), style.SingleLine(true))
					emitIf(s.chat.samplingPreset == "custom", func() { smBadge(tr("chat.params.custom"), design.StateNeutral, badgeSoft) })
				}).Style(style.MinHeight(badgeRowMinHeight()))
				segmentedControlNoClamp("chat-sampling-preset", tr("chat.params.preset_label"), &s.chat.samplingPreset, []design.NativeSelectOption[string]{
					{Value: "precise", Label: tr("chat.params.preset.precise")}, {Value: "balanced", Label: tr("chat.params.preset.balanced")}, {Value: "creative", Label: tr("chat.params.preset.creative")},
				}).Style(style.AlignSelf(style.Start))
			})
			host := ui.Box().Key("chat-param-numeric-host").Style(fillMin0)
			cols := gridColumnsForWidth(containerWidth(host, 0), 136, t.Space.Rel.Tight, 3)
			numField := func(labelKey, key string, ptr *string, onVal func(string)) {
				lbl := tr(labelKey)
				ui.Field(lbl, func() {
					bindSignal(ptr, false, onVal)
					studioTextBox(ptr).Key(key).Style(style.Width(style.Fill)).Label(lbl)
				})
			}
			floatField := func(labelKey, key string, ptr *string, lo, hi float64, exclLo bool, dst *float64) {
				numField(labelKey, key, ptr, func(val string) {
					v, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
					emitIf(err == nil && (v > lo || (!exclLo && v >= lo)) && v <= hi, func() { *dst = v; s.chatSaveParams() })
				})
			}
			host.Children(func() {
				gridCols(cols, t.Space.Rel.Tight, style.Align(style.End)).Children(func() {
					floatField("chat.params.temperature", "chat-params-temp", &s.chat.tempInput, 0, 2, false, &sess.Params.Temperature)
					floatField("chat.params.top_p", "chat-params-top-p", &s.chat.topPInput, 0, 1, true, &sess.Params.TopP)
					numField("chat.params.max_tokens", "chat-params-max-tokens", &s.chat.maxTokensInput, func(val string) {
						v, err := strconv.Atoi(strings.TrimSpace(val))
						emitIf(err == nil && v >= 64 && v <= 65536, func() { sess.Params.MaxTokens = v; s.chatSaveParams() })
					})
				})
			})
		}, func() {
			outlineButton(tr("chat.params.reset")).OnClick(s.withNotify(func() { sess.Params = core.DefaultChatParams(); s.syncChatParamInputs(); s.chatSaveParams() }))
			ui.Spacer()
			primaryButton(tr("chat.action.done")).OnClick(s.flagClick(&s.chat.paramsOpen, false))
		})
	})
}

func (s *viewState) chatView() { s.renderChatMessagesStage(); s.renderChatComposer() }
func (s *viewState) chatActiveSessionAnimating(sess *core.ChatSession) bool {
	if sess == nil || len(sess.Messages) == 0 {
		return false
	}
	id := sess.Messages[len(sess.Messages)-1].ID
	return s.streams.IsActive("chat-body-"+id) || s.streams.IsActive("chat-think-"+id)
}
func (s *viewState) trackChatScroll(activeStreaming bool, curY, curMaxY float32) bool {
	if curY < s.chat.lastScrollY-1 && curY < curMaxY-1 {
		s.chat.autoFollow, s.chat.followSettleUntil = false, time.Time{}
	} else if activeStreaming && curY > s.chat.lastScrollY+1 && curMaxY-curY <= 4 {
		s.chat.autoFollow = true
	}
	changed := curMaxY != s.chat.lastScrollMaxY
	s.chat.lastScrollY, s.chat.lastScrollMaxY = curY, curMaxY
	return changed
}
func (s *viewState) syncChatAutoFollow(sess *core.ChatSession) {
	emitIf(s.chat.lastTrackSessionID != s.chat.activeSessionID, func() {
		s.chat.lastTrackSessionID, s.chat.lastScrollY, s.chat.lastScrollMaxY, s.chat.followSettleUntil, s.chat.lastStreamMsgID, s.chat.lastStreamStatus = s.chat.activeSessionID, 0, 0, time.Time{}, "", ""
	})
	scSt, activeStreaming := s.chat.scrollState(), s.chatActiveSessionStreaming() || s.chatActiveSessionAnimating(sess)
	maxYChanged := s.trackChatScroll(activeStreaming, ui.Untrack(scSt.Y), ui.Untrack(scSt.MaxY))
	lastMsgID, lastStatus := "", core.ChatMessageStatus("")
	emitIf(sess != nil && len(sess.Messages) > 0, func() { last := sess.Messages[len(sess.Messages)-1]; lastMsgID, lastStatus = last.ID, last.Status })
	changed := (lastMsgID != "" && (lastMsgID != s.chat.lastStreamMsgID || lastStatus != s.chat.lastStreamStatus)) || maxYChanged
	s.chat.lastStreamMsgID, s.chat.lastStreamStatus = lastMsgID, lastStatus
	if !s.chat.autoFollow {
		return
	}
	stop := func() { s.chat.autoFollow, s.chat.followSettleUntil = false, time.Time{} }
	now, settleDur := ui.Current().Now(), design.MotionAccordion.Dur(design.MotionAccordion.Tokens().Duration)+40*time.Millisecond
	emitIf(activeStreaming || changed, func() {
		s.chat.followSettleUntil = pick(design.MotionAnimated(), now.Add(settleDur), pick(changed, now, s.chat.followSettleUntil))
	})
	scSt.ScrollTo(0, math.MaxFloat32, ui.Animation{})
	if activeStreaming {
		return
	}
	if !design.MotionAnimated() {
		emitIf(!changed, stop)
		return
	}
	emitIf(s.chat.followSettleUntil.IsZero(), func() { s.chat.followSettleUntil = now.Add(settleDur) })
	if !now.Before(s.chat.followSettleUntil) {
		stop()
		return
	}
	ui.OnCleanup(ui.OnFrame(func(f ui.Frame) bool {
		if !s.chat.autoFollow || s.chat.followSettleUntil.IsZero() {
			return false
		}
		scSt.ScrollTo(0, math.MaxFloat32, ui.Animation{})
		if !f.Now.Before(s.chat.followSettleUntil) {
			stop()
			return false
		}
		return true
	}).Stop)
}

func (s *viewState) renderChatMessagesStage() {
	t, sess, target, scSt := design.TokensOf(), s.activeChatSession(), s.activeChatTarget(), s.chat.scrollState()
	s.syncChatAutoFollow(sess)
	stageHost, msgTargets := ui.Column().Key("chat-messages-stage").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)), map[string]ui.Element{}
	ui.Watch(func() [2]float32 { return [2]float32{scSt.Y(), scSt.MaxY()} }, func(cur, _ [2]float32) {
		activeStreaming := s.chatActiveSessionStreaming() || s.chatActiveSessionAnimating(sess)
		s.trackChatScroll(activeStreaming, cur[0], cur[1])
		emitIf((activeStreaming || (s.chat.autoFollow && !s.chat.followSettleUntil.IsZero())) && s.chat.autoFollow && cur[1] > cur[0]+1, func() { scSt.ScrollTo(0, math.MaxFloat32, ui.Animation{}) })
	})
	stageHost.Children(func() {
		sc := ui.ScrollView().Key("chat-messages-scroll-"+s.chat.activeSessionID).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).TrackScroll(scSt).Scrollbars(false)
		scRect := sc.Bounds()
		emitIf(scRect.W <= 0 || scRect.H <= 0, func() { scRect = sc.LayoutBounds() })
		sc.Children(func() {
			design.WithParentScrollViewport(scRect, ui.Untrack(scSt.Y), func() {
				chatCol := ui.Column().Style(style.Width(style.Fill), style.MaxWidth(760), style.AlignSelf(style.Center), style.Padding(t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Scale.S7, t.Space.Inset.Page), style.Gap(t.Space.Rel.Group))
				chatInnerW := max(float32(220), containerWidth(chatCol, min(float32(760), s.shellContentAreaWidth()))-t.Space.Inset.Page*2)
				chatCol.Children(func() {
					withContainerWidthHint(chatInnerW, func() {
						s.feedback()
						collapseReveal("chat-remote-tunnel-reveal", target != nil && target.IsRemote && target.NeedsTunnel && !target.TunnelOpened, t.Space.Rel.Atomic, func() {
							emitIf(target != nil, func() {
								scW := design.StateScale(design.StateWarning)
								hWrap(t.Space.Rel.Tight, func() {
									svgGlyph(remixicon.Link, 15, scW.Fg)
									prettyText(trf("chat.notice.remote_unmapped", "machine", target.MachineName)).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(180))
									tactileLabeledButton(labeledActionPrimary, remixicon.Link, tr("chat.action.open_tunnel")).OnClick(s.withNotify(func() {
										if node, ok := s.findNode(target.NodeID); ok {
											if i := slices.IndexFunc(node.Services, func(svc core.EngineState) bool { return svc.ServiceID == target.ServiceID }); i >= 0 {
												s.openServiceTunnel(node, node.Services[i])
											}
										}
									}))
								}).Key("chat-remote-tunnel-banner").Style(style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(12), style.Background(scW.SubtleBg), border1(scW.Border))
							})
						})
						compactNoticeReveal("chat-bench-busy-reveal", target != nil && target.BusyBenchmark, t.Space.Rel.Atomic, design.StateWarning, tr("chat.notice.benchmark_busy"))
						if sess == nil || len(sess.Messages) == 0 {
							s.renderChatReadyEmpty(target)
							return
						}
						for idx := range sess.Messages {
							msg, el := &sess.Messages[idx], ui.Element{}
							if msg.Role == "user" {
								s.renderChatUserMessage(msg, idx, &el)
							} else {
								s.renderChatAssistantMessage(msg, idx == len(sess.Messages)-1, &el)
							}
							msgTargets[msg.ID] = el
						}
					})
				})
			})
		})
		ui.Show(func() bool { return scSt.Y() > 4 }, func() {
			ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(16), style.Height(18), ui.GradientFill(ui.LinearGradient{From: t.Color.Canvas, To: t.Color.Canvas.Alpha(0), Angle: 180})).PassThrough(true)
		})
		var landmarks []design.ScrollbarLandmark
		emitIf(sess != nil && len(sess.Messages) > 0, func() { landmarks = buildChatTurnLandmarks(sess.Messages, msgTargets) })
		design.RenderOverlayScrollbars(stageHost, sc, design.OverlayScrollbarOptions{Key: "chat-" + s.chat.activeSessionID, Scroll: scSt, Vertical: true, SurfaceColor: t.Color.Canvas, Landmarks: landmarks, OnUserScroll: s.flagClick(&s.chat.autoFollow, false)})
		ui.Show(func() bool { return !s.chat.autoFollow && scSt.MaxY() > 72 && (scSt.MaxY()-scSt.Y()) > 72 }, func() {
			jumpLabel := tr("chat.action.scroll_bottom")
			ui.Row().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(10), style.Justify(style.Center)).PassThrough(true).Children(func() {
				btn := ui.ButtonBase().Key("chat-scroll-bottom").Style(style.MinHeight(30), style.Padding(0, t.Space.Inset.ControlX, 0, t.Space.Inset.ControlCompact), centerXY, style.Radius(t.Radius.Full),
					style.Background(t.Color.Elevated), border1(t.Color.BorderDefault), style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong))).Label(jumpLabel).OnClick(s.flagClick(&s.chat.autoFollow, true)).Children(func() {
					hCenter(t.Space.Rel.Atomic, func() {
						svgGlyph(remixicon.ChevronDown, 14, t.Color.FgPrimary)
						capTxt(jumpLabel, t.Color.FgPrimary, style.FontWeight(500), style.SingleLine(true))
					})
				})
				design.ApplyShadow(btn, t.Elevation.XS)
			})
		})
	})
}
func (s *viewState) renderChatReadyEmpty(target *chatTarget) {
	t := design.TokensOf()
	host := ui.Column().Key("chat-empty-ready").Style(fillMin0, style.Gap(t.Space.Rel.Chapter), style.Padding(t.Space.Scale.S12, 0, 0, 0))
	cols := gridColumnsForWidth(containerWidth(host, 0), 240, t.Space.Rel.Group, 2)
	host.Children(func() {
		emitIf(target != nil, func() {
			vStack(t.Space.Rel.Tight, func() {
				ui.Text(trf(pick(target.ready(), "chat.empty.ready_heading", "chat.empty.pending_heading"), "model", target.ModelName)).Style(style.FontWeight(600), style.FontSize(t.Type.PageTitle), style.TextColor(t.Color.FgPrimary), style.MinWidth(0))
				bodyTxt(trf("chat.empty.ready_meta", "engine", target.EngineName, "ctx", formatContextK(target.ContextLength)), t.Color.FgSecondary, style.FontFeatures("tnum"), style.MinWidth(0))
			})
		})
		disabled := target == nil || !target.ready() || s.chatIsStreaming()
		gridCols(cols, t.Space.Rel.Group).Children(func() {
			for i, item := range [4][2]string{
				{"chat.starter.code_title", "chat.starter.code_prompt"}, {"chat.starter.table_title", "chat.starter.table_prompt"},
				{"chat.starter.json_title", "chat.starter.json_prompt"}, {"chat.starter.summary_title", "chat.starter.summary_prompt"},
			} {
				title, prompt := tr(item[0]), tr(item[1])
				card := ui.Column().Key(fmt.Sprintf("chat-starter-%d", i)).Style(fillMin0, style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Radius(14), style.Background(t.Color.Surface), border1(t.Color.BorderSubtle),
					styleIf(!disabled, style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderDefault)), style.Pressed(style.Background(t.Color.SurfacePressed), style.BorderColor(t.Color.BorderStrong)))).Role(ui.RoleButton).Focusable().Disabled(disabled).Label(title)
				emitIf(!disabled, func() { card.OnClick(s.withNotify(func() { s.chatSendPrompt(prompt) })) })
				var titleEl ui.Element
				card.Children(func() {
					titleEl = capTxt(title, t.Color.FgPrimary, style.FontWeight(600), style.MinWidth(0), style.MaxLines(2))
					capTxt(prompt, t.Color.FgSecondary, style.LineHeight(1.45), style.MinWidth(0))
				})
				tooltipOnParentIfTruncated(card, titleEl, title, t.Type.Caption, 600)
			}
		})
	})
}

type mdBlockKind int

const (
	mdParagraph mdBlockKind = iota
	mdHeading
	mdCode
	mdBulletList
	mdOrderedList
	mdQuote
	mdTable
	mdRule
)

type mdBlock struct {
	kind           mdBlockKind
	level          int
	lang, text     string
	items, headers []string
	rows           [][]string
}

func mdHeadingMatch(s string) int {
	n := 0
	for n < len(s) && n < 3 && s[n] == '#' {
		n++
	}
	return pick(n > 0 && n < len(s) && s[n] == ' ', n, 0)
}
func mdListItem(s string, ordered bool) string {
	j := 0
	if ordered {
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
	}
	if (!ordered && len(s) > 2 && (s[0] == '-' || s[0] == '*') && s[1] == ' ') || (ordered && j > 0 && j+1 < len(s) && s[j] == '.' && s[j+1] == ' ') {
		return strings.TrimSpace(s[pick(ordered, j+2, 2):])
	}
	return ""
}
func splitTableRow(line string) []string {
	parts := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}
func isTableSeparatorLine(line string) bool {
	s := strings.TrimSpace(line)
	if !strings.Contains(s, "|") || !strings.Contains(s, "-") || strings.Trim(s, "|-: \t") != "" {
		return false
	}
	cells := splitTableRow(s)
	return len(cells) > 0 && !slices.ContainsFunc(cells, func(c string) bool { return !strings.Contains(c, "-") })
}
func isBlockBoundary(s string) bool {
	return s == "" || strings.HasPrefix(s, "```") || s == "---" || s == "***" || strings.HasPrefix(s, ">") || mdHeadingMatch(s) > 0 || mdListItem(s, false) != "" || mdListItem(s, true) != ""
}

func parseMarkdownBlocks(raw string) []mdBlock {
	lines, out := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n"), []mdBlock(nil)
	isTbl := func(i int, tr string) bool {
		return strings.Contains(tr, "|") && i+1 < len(lines) && isTableSeparatorLine(lines[i+1])
	}
	scanList := func(i int, ordered bool) int {
		var items []string
		for ; i < len(lines); i++ {
			if item := mdListItem(strings.TrimSpace(lines[i]), ordered); item != "" {
				items = append(items, item)
			} else {
				break
			}
		}
		out = append(out, mdBlock{kind: pick(ordered, mdOrderedList, mdBulletList), items: items})
		return i
	}
	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(lines[i])
		switch {
		case trimmed == "":
			i++
		case strings.HasPrefix(trimmed, "```"):
			lang, buf := strings.TrimSpace(strings.TrimPrefix(trimmed, "```")), []string(nil)
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```"); i++ {
				buf = append(buf, lines[i])
			}
			emitIf(i < len(lines), func() { i++ })
			out = append(out, mdBlock{kind: mdCode, lang: lang, text: strings.TrimRight(strings.Join(buf, "\n"), "\n")})
		case trimmed == "---" || trimmed == "***":
			out, i = append(out, mdBlock{kind: mdRule}), i+1
		case mdHeadingMatch(trimmed) > 0:
			lvl := mdHeadingMatch(trimmed)
			out, i = append(out, mdBlock{kind: mdHeading, level: lvl, text: strings.TrimSpace(trimmed[lvl+1:])}), i+1
		case isTbl(i, trimmed):
			headers, rows := splitTableRow(lines[i]), [][]string(nil)
			for i += 2; i < len(lines); i++ {
				if t := strings.TrimSpace(lines[i]); !strings.Contains(t, "|") || isBlockBoundary(t) {
					break
				}
				rows = append(rows, splitTableRow(lines[i]))
			}
			out = append(out, mdBlock{kind: mdTable, headers: headers, rows: rows})
		case strings.HasPrefix(trimmed, ">"):
			var q []string
			for ; i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">"); i++ {
				q = append(q, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), ">")))
			}
			out = append(out, mdBlock{kind: mdQuote, text: strings.Join(q, "\n")})
		case mdListItem(trimmed, false) != "":
			i = scanList(i, false)
		case mdListItem(trimmed, true) != "":
			i = scanList(i, true)
		default:
			var para []string
			for ; i < len(lines); i++ {
				if t := strings.TrimSpace(lines[i]); (t != "***" && isBlockBoundary(t)) || isTbl(i, t) {
					break
				}
				para = append(para, lines[i])
			}
			text := strings.TrimSpace(strings.Join(para, "\n"))
			emitIf(text != "", func() { out = append(out, mdBlock{kind: mdParagraph, text: text}) })
		}
	}
	return out
}

func (s *viewState) renderChatMarkdownBlocks(msgID, raw string, buf *design.StreamBuffer) {
	t, streaming := design.TokensOf(), buf != nil && buf.Streaming()
	cur, bodyFont := &mdStreamCursor{buf: buf, visible: raw, streaming: streaming}, ui.Font{Family: geistFontFamily, Size: t.Type.Body}
	for idx, blk := range parseMarkdownBlocks(normalizeStreamingMarkdown(raw, streaming)) {
		key := fmt.Sprintf("%s-%d", msgID, idx)
		ui.Column().Key(fmt.Sprintf("md-blk-%s-%d-%d", msgID, idx, blk.kind)).Style(fillMin0).Children(func() {
			switch blk.kind {
			case mdHeading:
				sz := pick(blk.level <= 2, t.Type.Section*1.12, t.Type.Body*1.04)
				ui.Box().Key("md-h-"+key).Style(style.Width(style.Fill), style.Padding(pick(idx == 0, float32(0), t.Space.Rel.Tight), 0, 0, 0)).Children(func() {
					cur.renderInline("h-"+key, blk.text, ui.Font{Family: geistFontFamily, Size: sz, Weight: 600}, 1.4, t.Color.FgPrimary)
				})
			case mdParagraph:
				cur.renderInline("p-"+key, blk.text, bodyFont, 1.65, t.Color.FgPrimary)
			case mdBulletList, mdOrderedList:
				ordered, prefix := blk.kind == mdOrderedList, pick(blk.kind == mdOrderedList, "ol", "ul")
				vStack(t.Space.Rel.Atomic, func() {
					for j, item := range blk.items {
						ui.Row().Key(fmt.Sprintf("%s-%d", prefix, j)).Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(t.Space.Rel.Tight), styleIf(!ordered, style.Padding(0, 0, 0, t.Space.Inset.ControlY))).Children(func() {
							if ordered {
								ui.Textf("%d.", j+1).Style(style.FontSize(t.Type.Body), style.LineHeight(1.6), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.MinWidth(20), style.NoShrink(true), style.SingleLine(true))
							} else {
								ui.Box().Style(style.Width(14), style.NoShrink(true), style.Padding(t.Space.Inset.NestedY, 0, 0, t.Space.Inset.ControlY)).Children(func() {
									ui.Box().Style(style.Width(4.5), style.Height(4.5), style.Radius(t.Radius.Full), style.Background(t.Color.FgTertiary))
								})
							}
							cur.renderInline(fmt.Sprintf("%s-%s-%d", prefix, key, j), item, bodyFont, 1.6, t.Color.FgPrimary).Style(style.Grow(1), style.MinWidth(0))
						})
					}
				}).Key("md-" + prefix + "-" + key)
			case mdQuote:
				ui.Row().Key("md-q-"+key).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.ControlY)).Children(func() {
					ui.Box().Style(style.Width(2.5), style.Height(style.Fill), style.NoShrink(true), style.Radius(2), style.Background(t.Color.BorderStrong))
					cur.renderInline("q-"+key, blk.text, bodyFont, 1.6, t.Color.FgSecondary).Style(style.Grow(1), style.MinWidth(0))
				})
			case mdTable:
				s.renderChatMarkdownTable(key, blk.headers, blk.rows, cur)
			case mdRule:
				ui.Box().Key("md-hr-"+key).Style(style.Width(style.Fill), style.Padding(t.Space.Inset.ControlY, 0)).Children(func() { cardDivider() })
			case mdCode:
				s.renderChatMarkdownCodeBlock(key, blk.lang, blk.text, cur)
			}
		})
	}
}
func (s *viewState) renderChatMarkdownTable(key string, headers []string, rows [][]string, cur *mdStreamCursor) {
	t, cols := design.TokensOf(), len(headers)
	if cols == 0 {
		return
	}
	outer := ui.Column().Key("md-tbl-"+key).Style(fillMin0, style.Radius(t.Radius.Control), style.Overflow(style.Clip), style.Background(t.Color.Surface), border1(t.Color.BorderSubtle))
	tableW := max(max(float32(220), containerWidth(outer, 0)-2), float32(cols)*max(float32(110), 110*fontScaleFactor()))
	cell := func(ck, text string, font ui.Font, lh float32, fg style.Color) {
		ui.Box().Style(fillMin0, style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() { cur.renderInline(ck, text, font, lh, fg).Style(style.MinWidth(0)) })
	}
	outer.Children(func() {
		studioHorizontalOverlayScroll("md-tbl-"+key, horizontalOverlayOptions{SurfaceColor: t.Color.Surface, StickyHorizontal: true, ReserveBottomPad: true}, func() {
			ui.Column().Style(style.Width(tableW), style.NoShrink(true)).Children(func() {
				gridCols(cols, 0, style.Background(t.Color.Sunken)).Children(func() {
					for hi, h := range headers {
						cell(fmt.Sprintf("th-%s-%d", key, hi), h, ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 600}, 0, t.Color.FgSecondary)
					}
				})
				for rIdx, row := range rows {
					cardDivider()
					gridCols(cols, 0).Key(fmt.Sprintf("r-%d", rIdx)).Children(func() {
						for ci := range cols {
							txt := ""
							emitIf(ci < len(row), func() { txt = row[ci] })
							cell(fmt.Sprintf("td-%s-%d-%d", key, rIdx, ci), txt, ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Features: "tnum"}, 1.45, t.Color.FgPrimary)
						}
					})
				}
			})
		})
	})
}
func (s *viewState) renderChatMarkdownCodeBlock(key, rawLang, rawCode string, cur *mdStreamCursor) {
	t, lang, dark := design.TokensOf(), strings.TrimSpace(rawLang), currentTheme().Dark
	disp, codeBg, headBg := pick(lang != "", lang, tr("chat.code.plain")), pick(dark, t.Color.Sunken, t.Color.Surface), pick(dark, t.Color.Surface, t.Color.Sunken)
	ui.Column().Key("chat-code-"+key).Style(fillMin0, style.Radius(10), style.Overflow(style.Clip), style.Background(codeBg), border1(t.Color.BorderSubtle)).Children(func() {
		ui.Row().Style(fillMin0, style.MinHeight(32), style.Align(style.Center), style.Background(headBg), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedX), style.Gap(t.Space.Rel.Tight)).Children(func() {
			tipTrunc(shellTxt(disp, t.Color.FgSecondary, style.Font("monospace"), style.FontWeight(500), style.Grow(1), style.MinWidth(0), style.SingleLine(true)), disp, t.Type.ShellLabel, false)
			s.renderChatCopyAction("code-"+key, tr("chat.action.copy_code"), rawCode, true)
		})
		cardDivider()
		studioHorizontalOverlayScroll("md-code-"+key, horizontalOverlayOptions{SurfaceColor: codeBg, StickyHorizontal: true, ReserveBottomPad: true}, func() {
			ui.Box().Style(style.NoShrink(true), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)).Children(func() {
				spans, off, spanOffs := highlightCodeSpans(strings.ReplaceAll(rawCode, "\t", "    "), lang, dark, t.Color.FgPrimary), 0, []int(nil)
				emitIf(cur.buf != nil && !cur.buf.Settled(), func() { off = cur.nextBlockOffset(rawCode); spanOffs = mapCodeSpanOffsets(rawCode, spans, off) })
				cur.renderRich("code-"+key, spans, off, spanOffs, ui.Font{Family: "monospace", Size: t.Type.Caption, Lang: uiLang()}, 1.58, t.Color.FgPrimary, true)
			})
		})
	})
}

type mdStreamCursor struct {
	buf                    *design.StreamBuffer
	visible                string
	searchByte, runeCursor int
	streaming              bool
}

func (m *mdStreamCursor) nextBlockOffset(rawText string) int {
	if m.buf == nil || m.buf.Settled() || rawText == "" {
		return 0
	}
	s, _, _ := strings.Cut(strings.TrimSpace(rawText), "\n")
	s = strings.TrimLeft(strings.TrimSpace(s), "*`~#> ")
	if idx := strings.IndexAny(s, "*`~"); idx > 0 {
		s = s[:idx]
	}
	if r := []rune(s); len(r) > 16 {
		s = string(r[:16])
	}
	if s != "" {
		if idx := strings.Index(m.visible[m.searchByte:], s); idx >= 0 {
			m.runeCursor += utf8.RuneCountInString(m.visible[m.searchByte : m.searchByte+idx])
			m.searchByte += idx
			off, adv := m.runeCursor, min(len(rawText), len(m.visible)-m.searchByte)
			m.runeCursor += utf8.RuneCountInString(m.visible[m.searchByte : m.searchByte+adv])
			m.searchByte += adv
			return off
		}
	}
	return m.runeCursor
}
func (m *mdStreamCursor) renderRich(key string, spans []ui.Span, off int, spanOffs []int, font ui.Font, lh float32, color style.Color, noWrap bool) ui.Element {
	return design.StreamRichText(design.StreamTextOptions{
		Key: key, Spans: spans, RuneOffset: off, SpanRuneOffsets: spanOffs, Font: font, LineHeight: lh,
		Color: color, Dark: currentTheme().Dark, Reduced: !design.MotionAnimated(), NoWrap: noWrap, Selectable: true, Buffer: m.buf,
	})
}
func (m *mdStreamCursor) renderInline(key, raw string, font ui.Font, lh float32, color style.Color) ui.Element {
	emitIf(font.Lang == "", func() { font.Lang = uiLang() })
	off := m.nextBlockOffset(raw)
	spans, spanOffsets := parseChatInlineSpansWithOffsets(raw, m.streaming, off)
	return m.renderRich("md-"+key, spans, off, spanOffsets, font, lh, color, false)
}
func mapCodeSpanOffsets(rawCode string, spans []ui.Span, baseRuneOff int) []int {
	if len(spans) == 0 {
		return nil
	}
	rawRunes := []rune(strings.TrimRight(rawCode, "\n"))
	rawForFmt := make([]int, 0, len(rawRunes)+16)
	for ri, r := range rawRunes {
		if r == '\t' {
			rawForFmt = append(rawForFmt, ri, ri, ri, ri)
		} else {
			rawForFmt = append(rawForFmt, ri)
		}
	}
	offs, fmtIdx := make([]int, len(spans)), 0
	for i, sp := range spans {
		offs[i] = baseRuneOff + len(rawRunes)
		emitIf(fmtIdx < len(rawForFmt), func() { offs[i] = baseRuneOff + rawForFmt[fmtIdx] })
		fmtIdx += len([]rune(sp.Text))
	}
	return offs
}

func normalizeStreamingMarkdown(raw string, streaming bool) string {
	if !streaming || raw == "" {
		return raw
	}
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	endsNL := strings.HasSuffix(text, "\n")
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	out, inCode, inTable, codeStart, codeLines := make([]string, 0, len(lines)+1), false, false, -1, 0
	for i := 0; i < len(lines); i++ {
		line, trimmed, incomplete := lines[i], strings.TrimSpace(lines[i]), i == len(lines)-1 && !endsNL
		if inCode {
			if strings.HasPrefix(trimmed, "```") {
				out, inCode, codeStart, codeLines = append(out, line), false, -1, 0
			} else if !incomplete || (trimmed != "`" && trimmed != "``") {
				out = append(out, line)
				emitIf(!incomplete, func() { codeLines++ })
			}
			continue
		}
		if inTable {
			if strings.Contains(trimmed, "|") && !isBlockBoundary(trimmed) {
				out = append(out, line)
				continue
			}
			inTable = false
		}
		if strings.HasPrefix(trimmed, "```") {
			inCode, codeStart, codeLines, out = true, len(out), 0, append(out, line)
			continue
		}
		if incomplete {
			if strings.HasPrefix(trimmed, "|") || slices.Contains([]string{"`", "``", "#", "##", "###", "-", "--", "*", "**", ">"}, trimmed) {
				continue
			}
		} else if !isTableSeparatorLine(trimmed) && strings.Count(trimmed, "|") >= 2 {
			if cells := splitTableRow(trimmed); len(cells) >= 2 && strings.TrimSpace(strings.Join(cells, "")) != "" {
				synth := "| " + strings.Repeat("--- | ", len(cells)-1) + "--- |"
				if i == len(lines)-1 {
					out, inTable = append(out, line, synth), true
					continue
				}
				if next := lines[i+1]; isTableSeparatorLine(next) || (i+1 == len(lines)-1 && !endsNL && strings.Trim(strings.TrimSpace(next), "|-: \t") == "") {
					out, inTable, i = append(out, line, pick(isTableSeparatorLine(next), next, synth)), true, i+1
					continue
				}
			}
		}
		out = append(out, line)
	}
	emitIf(inCode && codeStart >= 0 && codeLines == 0, func() { out = out[:codeStart] })
	return strings.Join(out, "\n")
}

func parseChatInlineSpansStreaming(raw string, streaming bool) []ui.Span {
	spans, _ := parseChatInlineSpansWithOffsets(raw, streaming, 0)
	return spans
}
func parseChatInlineSpansWithOffsets(raw string, streaming bool, baseRuneOff int) ([]ui.Span, []int) {
	t, dark := design.TokensOf(), ui.Current() != nil && ui.Current().Theme().Dark
	codeSt := style.Of(style.Font("monospace"), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Background(pick(dark, t.Color.SurfaceHover, t.Color.Sunken)), style.Radius(t.Radius.XS), style.Padding(t.Space.Scale.Zero, t.Space.Rel.Atomic))
	strikeSt := style.Of(style.Strikethrough(true), style.TextColor(t.Color.FgSecondary))
	rules := [4]struct {
		d string
		s style.Attr
	}{{"`", codeSt}, {"**", style.FontWeight(600)}, {"~~", strikeSt}, {"*", style.Italic(true)}}
	spans, offs, plainStart, pos := []ui.Span(nil), []int(nil), -1, baseRuneOff
	var plain strings.Builder
	flush := func() {
		emitIf(plain.Len() > 0, func() {
			spans, offs, plainStart = append(spans, ui.Span{Text: plain.String()}), append(offs, plainStart), -1
			plain.Reset()
		})
	}
	for i := 0; i < len(raw); {
		matched := false
		for _, r := range rules {
			if (r.d == "*" && i+1 < len(raw) && raw[i+1] == '*') || !strings.HasPrefix(raw[i:], r.d) {
				continue
			}
			if st := i + len(r.d); st < len(raw) {
				if end := strings.Index(raw[st:], r.d); end > 0 && !strings.ContainsRune(raw[st:st+end], '\n') {
					next := st + end + len(r.d)
					flush()
					spans, offs, pos, i, matched = append(spans, ui.Span{Text: raw[st : st+end], Style: r.s}), append(offs, pos+len(r.d)), pos+utf8.RuneCountInString(raw[i:next]), next, true
					break
				}
			}
		}
		if matched {
			continue
		}
		if rest := raw[i:]; streaming && !strings.ContainsRune(rest, '\n') && !strings.HasPrefix(rest, "```") {
			sp, mark, ok := ui.Span{}, 0, true
			switch {
			case rest == "``", rest == "~":
				mark = len(rest)
			case strings.HasPrefix(rest, "**"), strings.HasPrefix(rest, "~~"):
				bold := rest[0] == '*'
				sp, mark = ui.Span{Text: strings.TrimSuffix(rest[2:], rest[:1]), Style: pick(bold, style.FontWeight(600), strikeSt)}, 2
			case strings.HasPrefix(rest, "`"):
				sp, mark = ui.Span{Text: rest[1:], Style: codeSt}, 1
			case strings.HasPrefix(rest, "*") && (len(rest) == 1 || (rest[1] != '*' && rest[1] != ' ')):
				sp, mark = ui.Span{Text: rest[1:], Style: style.Italic(true)}, 1
			default:
				ok = false
			}
			if ok {
				flush()
				emitIf(sp.Text != "", func() { spans, offs = append(spans, sp), append(offs, pos+mark) })
				break
			}
		}
		_, sz := utf8.DecodeRuneInString(raw[i:])
		emitIf(plainStart < 0, func() { plainStart = pos })
		plain.WriteString(raw[i : i+sz])
		pos, i = pos+1, i+sz
	}
	flush()
	if len(spans) == 0 && !streaming {
		return []ui.Span{{Text: raw}}, []int{baseRuneOff}
	}
	return spans, offs
}

const (
	syntaxKWSet   = " func type struct interface return if else for range defer go select case switch package import var const map chan default def class async await from as with let export function fn pub impl match true false nil null None True False "
	syntaxTypeSet = " string int int64 int32 uint64 float64 float32 bool byte rune error any context Context number boolean void Promise String "
)

func highlightCodeSpans(code, lang string, dark bool, baseFg style.Color) []ui.Span {
	pal := pick(dark,
		[6]style.Color{style.Hex("#c4b5fd"), style.Hex("#6ee7b7"), style.Hex("#fcd34d"), style.Hex("#93c5fd"), style.Hex("#6c7789"), style.Hex("#93c5fd")},
		[6]style.Color{style.Hex("#6d28d9"), style.Hex("#0f766e"), style.Hex("#b45309"), style.Hex("#1d4ed8"), style.Hex("#64748b"), style.Hex("#1d4ed8")})
	l := strings.ToLower(strings.TrimSpace(lang))
	isJSON, isHash := l == "json", slices.Contains([]string{"python", "py", "bash", "sh", "yaml"}, l)
	isStart := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' }
	isIdent := func(b byte) bool { return isStart(b) || (b >= '0' && b <= '9') }
	spans := []ui.Span(nil)
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			spans = append(spans, ui.Span{Text: plain.String(), Style: style.TextColor(baseFg)})
			plain.Reset()
		}
	}
	emit := func(text string, st style.Attr, next int) int {
		flush()
		spans = append(spans, ui.Span{Text: text, Style: st})
		return next
	}
	for i := 0; i < len(code); {
		b := code[i]
		if (!isJSON && i+1 < len(code) && b == '/' && code[i+1] == '/') || (isHash && b == '#') {
			end := strings.IndexByte(code[i:], '\n')
			emitIf(end < 0, func() { end = len(code) - i })
			i = emit(code[i:i+end], style.Of(style.TextColor(pal[4]), style.Italic(true)), i+end)
		} else if b == '"' || b == '\'' || b == '`' {
			j := i + 1
			for j < len(code) && (code[j] != '\n' || b == '`') {
				if code[j] == '\\' && b != '`' && j+1 < len(code) {
					j += 2
				} else if j++; code[j-1] == b {
					break
				}
			}
			i = emit(code[i:j], style.TextColor(pick(isJSON && b == '"' && strings.HasPrefix(strings.TrimLeft(code[j:], " \t"), ":"), pal[5], pal[1])), j)
		} else if b >= '0' && b <= '9' && (i == 0 || !isIdent(code[i-1])) {
			j := i + 1
			for j < len(code) && ((code[j] >= '0' && code[j] <= '9') || code[j] == '.' || code[j] == '_') {
				j++
			}
			i = emit(code[i:j], style.TextColor(pal[2]), j)
		} else if isStart(b) {
			j := i + 1
			for j < len(code) && isIdent(code[j]) {
				j++
			}
			if word := code[i:j]; strings.Contains(syntaxKWSet, " "+word+" ") {
				i = emit(word, style.Of(style.TextColor(pal[0]), style.FontWeight(500)), j)
			} else if strings.Contains(syntaxTypeSet, " "+word+" ") || (len(word) > 1 && unicode.IsUpper(rune(word[0])) && !isJSON) {
				i = emit(word, style.TextColor(pal[3]), j)
			} else {
				plain.WriteString(word)
				i = j
			}
		} else {
			plain.WriteByte(b)
			i++
		}
	}
	flush()
	return pick(len(spans) > 0, spans, []ui.Span{{Text: code, Style: style.TextColor(baseFg)}})
}
