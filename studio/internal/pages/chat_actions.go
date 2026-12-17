package pages

import (
	"strings"

	"inferyard/studio/internal/core"
)

func (s *viewState) chatScrollToBottom() {
	s.chat.autoFollow = true
}

func (s *viewState) chatStartEdit(msgID string) {
	if s.chatIsStreaming() {
		return
	}
	sess := s.activeChatSession()
	if sess == nil {
		return
	}
	for _, m := range sess.Messages {
		if m.ID == msgID && m.Role == "user" {
			s.chat.editingMsgID = msgID
			s.chat.editingDraft = m.Content
			return
		}
	}
}

func (s *viewState) chatCancelEdit() {
	s.chat.editingMsgID = ""
	s.chat.editingDraft = ""
}

func (s *viewState) buildChatSendRequest(sess *core.ChatSession, target chatTarget, prompt string) core.ChatSendRequest {
	params := core.DefaultChatParams()
	sessID := ""
	if sess != nil {
		sessID = sess.ID
		params = sess.Params
	}
	return core.ChatSendRequest{
		SessionID:    sessID,
		TargetID:     target.ID,
		Endpoint:     target.Endpoint,
		Model:        target.wireModel(),
		ModelLabel:   target.ModelName,
		EngineLabel:  target.EngineName,
		EngineFamily: target.EngineFamily,
		Prompt:       prompt,
		Params:       params,
	}
}

func (s *viewState) chatCommitEdit() {
	sess, target := s.activeChatSession(), s.activeChatTarget()
	text := strings.TrimSpace(s.chat.editingDraft)
	editID := s.chat.editingMsgID
	if sess == nil || target == nil || !target.ready() || s.chatIsStreaming() || editID == "" || text == "" {
		return
	}
	s.chat.editingMsgID, s.chat.editingDraft = "", ""
	s.chat.autoFollow = true
	if s.service == nil {
		return
	}
	req := s.buildChatSendRequest(sess, *target, text)
	snap, err := s.service.EditAndResendChatMessage(sess.ID, editID, req)
	if err != nil {
		s.enqueueErrorToast(apiErrorSummary(err))
		return
	}
	s.applyChatSnapshot(snap)
}

func (s *viewState) chatSelectTarget(targetID string) {
	s.chat.selectedTargetID = targetID
	sess := s.activeChatSession()
	if sess == nil {
		return
	}
	sess.TargetID = targetID
	if s.service != nil && sess.ID != "" {
		_, _ = s.service.UpdateChatSessionTarget(sess.ID, targetID)
	}
}

func (s *viewState) chatStartBlankForTarget(targetID string) {
	params := core.DefaultChatParams()
	if s.chat.blankActive && s.chat.blankSession.Params.MaxTokens > 0 {
		params = s.chat.blankSession.Params
	}
	s.chat.editingMsgID, s.chat.editingDraft = "", ""
	s.chat.historyOpen, s.chat.paramsOpen = false, false
	s.chat.selectedTargetID = targetID
	s.chat.activeSessionID = ""
	s.chat.blankActive = true
	s.chat.blankSession = core.ChatSession{TargetID: targetID, Params: params}
	s.chat.autoFollow = true
	s.syncChatParamInputs()
}

func (s *viewState) chatStreamingTargetID() string {
	if !s.chatIsStreaming() {
		return ""
	}
	for i := range s.chat.sessions {
		if s.chat.sessions[i].ID == s.chat.streamingSessionID {
			if s.chat.sessions[i].TargetID != "" {
				return s.chat.sessions[i].TargetID
			}
			break
		}
	}
	if cur := s.activeChatTarget(); cur != nil {
		return cur.ID
	}
	return ""
}

func (s *viewState) chatTargetSwitchBlocked(targetID string) bool {
	streamTarget := s.chatStreamingTargetID()
	return streamTarget != "" && streamTarget != targetID
}

func (s *viewState) chatTargetPendingDiscovery(targetID string) bool {
	if strings.HasPrefix(targetID, "disc-") {
		return !s.discoveryLoaded || s.discovering
	}
	if strings.HasPrefix(targetID, "remote-") {
		return s.nodes.checkAllBusy || len(s.nodes.checking) > 0
	}
	return false
}

func (s *viewState) openChatForTargetID(targetID string) {
	if s.chatTargetSwitchBlocked(targetID) {
		return
	}
	s.chat.selectedTargetID = targetID
	if s.chatIsStreaming() {
		if s.chat.streamingSessionID != "" {
			s.chat.blankActive = false
			s.chat.activeSessionID = s.chat.streamingSessionID
		}
	} else {
		cur := s.activeChatSession()
		alreadyBlankForTarget := cur != nil && len(cur.Messages) == 0 && (cur.TargetID == "" || cur.TargetID == targetID)
		if alreadyBlankForTarget {
			cur.TargetID = targetID
		} else {
			s.chatStartBlankForTarget(targetID)
		}
	}
	s.navigateTo("chat", "")
}

func (s *viewState) chatServiceTargetID(state core.EngineState) string {
	if s.remoteView() {
		return chatRemoteTargetID(s.activeNodeID(), state.ServiceID)
	}
	return chatManagedTargetID(state)
}

func (s *viewState) openChatForService(state core.EngineState) {
	s.openChatForTargetID(s.chatServiceTargetID(state))
}

func (s *viewState) openChatFromSidebar() {
	if !s.chatIsStreaming() && !s.chat.blankActive && len(s.chat.sessions) > 0 {
		targets := s.chatTargets()
		cur := s.activeChatSession()
		if len(targets) > 0 && cur != nil && len(cur.Messages) > 0 && !s.chatTargetPendingDiscovery(cur.TargetID) {
			if _, ok := findChatTargetByID(targets, cur.TargetID); !ok {
				s.chatStartBlankForTarget(targets[0].ID)
			}
		}
	}
	s.selectPage("chat")
}

func (s *viewState) chatSelectSession(sessionID string) {
	s.chat.blankActive = false
	s.chat.activeSessionID = sessionID
	s.chat.historyOpen = false
	s.chat.editingMsgID, s.chat.editingDraft = "", ""
	if sess := s.activeChatSession(); sess != nil {
		s.syncChatTargetForSession(sess)
		s.syncChatParamInputs()
	}
	s.chat.autoFollow = true
}

func (s *viewState) chatNewSession() {
	s.chat.editingMsgID, s.chat.editingDraft = "", ""
	params := core.DefaultChatParams()
	if cur := s.activeChatSession(); cur != nil {
		params = cur.Params
	}
	if s.service == nil {
		s.chat.blankActive = true
		s.chat.blankSession = core.ChatSession{TargetID: s.chat.selectedTargetID, Params: params}
		s.chat.activeSessionID = ""
		s.chat.historyOpen = false
		s.chat.autoFollow = true
		s.syncChatParamInputs()
		return
	}
	s.chat.blankActive = false
	created := s.service.CreateChatSession(s.chat.selectedTargetID, params)
	s.chat.activeSessionID = created.ID
	s.applyChatSnapshot(s.service.ChatSnapshot())
	s.chat.historyOpen = false
	s.chat.autoFollow = true
	s.syncChatParamInputs()
}

func (s *viewState) chatDeleteSession(sessionID string) {
	if s.service == nil {
		return
	}
	if s.service.DeleteChatSession(sessionID) {
		s.applyChatSnapshot(s.service.ChatSnapshot())
		s.syncChatParamInputs()
	}
}

func (s *viewState) chatClearActiveSession() {
	s.chat.editingMsgID, s.chat.editingDraft = "", ""
	sess := s.activeChatSession()
	if sess == nil {
		return
	}
	if s.service == nil || sess.ID == "" {
		sess.Messages = nil
		sess.Title = ""
		return
	}
	if s.service.ClearChatSession(sess.ID) {
		s.applyChatSnapshot(s.service.ChatSnapshot())
	}
}

func (s *viewState) chatSaveParams() {
	sess := s.activeChatSession()
	if sess == nil || s.service == nil || sess.ID == "" {
		return
	}
	_, _ = s.service.UpdateChatSessionParams(sess.ID, sess.Params)
}

func (s *viewState) chatOpenRemoteTunnel() {
	target := s.activeChatTarget()
	if target == nil || !target.IsRemote || target.TunnelOpened {
		return
	}
	node, ok := s.findNode(target.NodeID)
	if !ok {
		return
	}
	for _, svc := range node.Services {
		if svc.ServiceID == target.ServiceID {
			s.openServiceTunnel(node, svc)
			return
		}
	}
}

func (s *viewState) chatSendPrompt(prompt string) {
	text := strings.TrimSpace(prompt)
	target := s.activeChatTarget()
	if text == "" || target == nil || !target.ready() || s.chatIsStreaming() {
		return
	}
	sess := s.activeChatSession()
	s.chat.draft = ""
	s.chat.autoFollow = true
	if s.service == nil {
		return
	}
	req := s.buildChatSendRequest(sess, *target, text)
	snap, err := s.service.SendChatMessage(req)
	if err != nil {
		s.enqueueErrorToast(apiErrorSummary(err))
		return
	}
	if len(snap.Sessions) > 0 && sess.ID == "" {
		s.chat.blankActive = false
		s.chat.activeSessionID = snap.Sessions[0].ID
	}
	s.applyChatSnapshot(snap)
}

func (s *viewState) chatRegenerateLast() {
	sess, target := s.activeChatSession(), s.activeChatTarget()
	if sess == nil || target == nil || !target.ready() || s.chatIsStreaming() || len(sess.Messages) == 0 {
		return
	}
	s.chat.autoFollow = true
	if s.service == nil || sess.ID == "" {
		return
	}
	req := s.buildChatSendRequest(sess, *target, "")
	snap, err := s.service.RegenerateChatMessage(sess.ID, req)
	if err != nil {
		s.enqueueErrorToast(apiErrorSummary(err))
		return
	}
	s.applyChatSnapshot(snap)
}

func (s *viewState) chatStopStream() {
	if !s.chatIsStreaming() {
		return
	}
	if s.service != nil && s.service.StopChatStream() {
		s.applyChatSnapshot(s.service.ChatSnapshot())
	}
}
